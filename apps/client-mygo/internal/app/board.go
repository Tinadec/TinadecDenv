package app

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// All board state, including request revisions, is owned by the UI thread.
type boardState struct {
	revision uint64
	loading  bool
	loadErr  string
	query    *ui.Signal[string]
	mine     bool
	writes   map[string]*boardWrite
	follow   *boardWrite
	detail   *boardDetail
	drafts   map[string]*boardDraft
}

// A write owns both the busy state and any subsequent error for its action.
// Resetting the workspace retires all outstanding write identities.
type boardWrite struct {
	policyRev uint64
	key       string
	err       string
}

type boardDetail struct {
	id        string
	revision  uint64
	loading   bool
	loadErr   string
	locating  string
	sourceErr string
	comments  []sdk.WorkItemComment
	confirmed *sdk.WorkItemComment
	draft     *boardDraft
}

type boardDraft struct {
	input    *ui.Signal[string]
	sending  bool
	clientID string
	body     string
	err      string
}

func (m *AppModel) resetBoardLocked() {
	m.board = boardState{revision: m.board.revision + 1}
	m.WorkItems = nil
	m.QuickTaskInput.Set("")
	m.BoardColMobile = "queue"
}

// A newer list request or a successful local write invalidates older snapshots.
func (m *AppModel) boardRevision() uint64 {
	m.board.revision++
	return m.board.revision
}

func (m *AppModel) applyBoardSnapshotLocked(client *sdk.Client, rev uint64, views *protocol.WorkViewsQueryResponse, err error) {
	if client != m.activeClient || m.board.revision != rev {
		return
	}
	m.board.loading = false
	if err != nil {
		m.board.loadErr = "看板加载失败：" + err.Error()
		return
	}
	m.board.loadErr = ""
	m.WorkItems = views.Items
	if d := m.board.detail; d != nil && (!d.loading || rev > d.revision) && m.boardItem(d.id) == nil {
		// A newer list can revoke access while the detail or status write is in flight.
		d.loading, d.comments, d.confirmed = false, nil, nil
		d.loadErr = "任务已移除或你不再有访问权限"
		delete(m.board.writes, d.id)
	}
}

func (m *AppModel) clearBoardFilter() {
	m.board.query.Set("")
	if m.board.mine {
		m.board.mine = false
		m.bumpLocked()
	}
}

func (m *AppModel) matchesBoardItem(item *protocol.WorkItemDto, q string) bool {
	if m.board.mine && (m.SelfUser == nil || item.AssigneeID == nil || *item.AssigneeID != m.SelfUser.ID) {
		return false
	}
	if q == "" {
		return true
	}
	contains := func(s string) bool { return strings.Contains(strings.ToLower(s), q) }
	label, _, _ := boardStep(item.Status)
	if contains(item.Title) || contains(item.ID) || contains(label) || contains(boardPriority(item.Priority)) || slices.ContainsFunc(item.Labels, contains) {
		return true
	}
	if item.AssigneeID != nil && (contains(*item.AssigneeID) || contains(m.AuthorDisplayName(*item.AssigneeID))) {
		return true
	}
	return contains(item.DescriptionMD)
}

func (m *AppModel) boardItem(id string) *protocol.WorkItemDto {
	for i := range m.WorkItems {
		if m.WorkItems[i].ID == id {
			return &m.WorkItems[i]
		}
	}
	return nil
}

func (m *AppModel) mergeBoardItem(item *protocol.WorkItemDto) *protocol.WorkItemDto {
	if old := m.boardItem(item.ID); old != nil {
		if item.UpdatedAt >= old.UpdatedAt {
			*old = *item
		}
		return old
	}
	m.WorkItems = slices.Insert(m.WorkItems, 0, *item)
	return &m.WorkItems[0]
}

func (m *AppModel) runBoardRequest(fn func(context.Context)) {
	ctx, cancel := context.WithTimeout(m.workspaceCtx, 12*time.Second)
	go func() {
		defer cancel()
		fn(ctx)
	}()
}

// RefreshBoardAsync also runs in response to wire events, outside the UI thread.
func (m *AppModel) RefreshBoardAsync() {
	m.post(func() {
		client := m.activeClient
		if !m.Authenticated || client.ChannelID() == "" {
			return
		}
		rev := m.boardRevision()
		m.board.loading = true
		m.bumpLocked()
		m.runBoardRequest(func(ctx context.Context) {
			views, err := client.QueryWorkViews(ctx)
			m.post(func() {
				if client == m.activeClient {
					m.applyBoardSnapshotLocked(client, rev, views, err)
					m.bumpLocked()
				}
			})
		})
	})
}

// Only the embedded conversation board links a quick task to the current chat.
// A channel-level quick task must not post into a previously visited conversation.
func (m *AppModel) boardConversation() string {
	if m.StageMode != "board" || m.ShellState.ActiveSection != "messages" || (m.MobileMode && !m.MobileInChat) {
		return ""
	}
	if c := m.ActiveConversation(); c != nil && !sdk.IsGlobalDMID(c.ID) {
		return c.ID
	}
	return ""
}

func (b *boardState) saving(key string) bool {
	w := b.writes[key]
	return w != nil && w.err == ""
}

// Prepare the operation on the UI thread: the worker must not read live signals,
// selection, or credentials after a channel switch.
func (m *AppModel) beginBoardWrite(key string) *boardWrite {
	if m.channelReadOnly || m.board.saving(key) {
		return nil
	}
	if m.board.writes == nil {
		m.board.writes = make(map[string]*boardWrite)
	}
	w := &boardWrite{key: key, policyRev: m.policyRev}
	m.board.writes[key], m.board.follow = w, w
	m.bumpLocked()
	return w
}

func (m *AppModel) finishBoardWrite(client *sdk.Client, w *boardWrite, item *protocol.WorkItemDto, err error, async bool) bool {
	if client != m.activeClient || m.board.writes[w.key] != w {
		return false
	}
	if err != nil {
		m.noteWriteFailure(w.policyRev, err)
		w.err = err.Error()
	} else {
		delete(m.board.writes, w.key)
		m.boardRevision()
		m.board.loading = false
		current := m.mergeBoardItem(item)
		if m.board.follow == w && (m.board.detail == nil || m.board.detail.id == item.ID) {
			m.BoardColMobile = boardColumnKey(current.Status)
		}
	}
	m.bumpLocked()
	if async {
		// A response may have been lost after commit, or a full list request may
		// have overlapped this write. Reconcile without replaying a create.
		m.RefreshBoardAsync()
	}
	return true
}

func (m *AppModel) createQuickTask(ctx context.Context, async bool) error {
	title := strings.TrimSpace(m.QuickTaskInput.Peek())
	if title == "" {
		return nil
	}
	w := m.beginBoardWrite("new")
	if w == nil {
		return nil
	}
	client, conv := m.activeClient, m.boardConversation()
	create := func(ctx context.Context) error {
		item, err := client.CreateWorkItem(ctx, title, conv)
		m.post(func() {
			if m.finishBoardWrite(client, w, item, err, async) && err == nil && strings.TrimSpace(m.QuickTaskInput.Peek()) == title {
				m.QuickTaskInput.Set("")
			}
		})
		return err
	}
	if !async {
		return create(ctx)
	}
	m.runBoardRequest(func(ctx context.Context) { _ = create(ctx) })
	return nil
}

func (m *AppModel) CreateQuickTaskSync(ctx context.Context) error {
	return m.createQuickTask(ctx, false)
}

func (m *AppModel) CreateQuickTaskAsync() {
	_ = m.createQuickTask(m.bgCtx, true)
}

func (m *AppModel) AdvanceWorkItemAsync(id string, status protocol.WorkItemStatus) {
	w := m.beginBoardWrite(id)
	if w == nil {
		return
	}
	client := m.activeClient
	m.runBoardRequest(func(ctx context.Context) {
		item, err := client.PatchWorkItemStatus(ctx, id, status)
		m.post(func() { m.finishBoardWrite(client, w, item, err, true) })
	})
}

func boardCardID(msg protocol.MessageDto) string {
	if msg.Kind != protocol.MessageKindWorkCard {
		return ""
	}
	var id string
	if json.Unmarshal(msg.PayloadJSON["work_item_id"], &id) != nil || !strings.HasPrefix(id, protocol.IdPrefixWorkItem) {
		return ""
	}
	return id
}

func (m *AppModel) CreateTaskFromMessageAsync(msg protocol.MessageDto) {
	if id := boardCardID(msg); id != "" {
		m.openBoardItem(id)
		return
	}
	title, _, _ := strings.Cut(strings.TrimSpace(msg.BodyText), "\n")
	if title == "" || IsMessageRecalled(msg) || msg.RecalledAt != nil {
		m.ShowToast("请选择含有文字的有效消息")
		return
	}
	var count int
	for i := range title {
		if count == 64 {
			title = title[:i] + "…"
			break
		}
		count++
	}
	w := m.beginBoardWrite(msg.ID)
	if w == nil {
		return
	}
	client := m.activeClient
	m.runBoardRequest(func(ctx context.Context) {
		item, err := client.CreateWorkItemFromMessage(ctx, title, msg.ConversationID, msg.ID)
		m.post(func() {
			if !m.finishBoardWrite(client, w, item, err, true) {
				return
			}
			if err != nil {
				delete(m.board.writes, msg.ID)
				m.ShowToast("转为看板任务失败：" + err.Error())
			} else {
				m.ShowToast("已转为看板任务：" + title)
			}
		})
	})
}

func (m *AppModel) openBoardItem(id string) {
	m.ShellState.SelectSection("board")
	m.MobileTab, m.MobileInChat = "board", false
	m.showBoardItem(id)
}

func (m *AppModel) closeBoardItem() {
	if d := m.board.detail; d != nil && !d.draft.sending && d.draft.input.Peek() == "" {
		delete(m.board.drafts, d.id)
	}
	m.board.detail = nil
	m.bumpLocked()
}

func (m *AppModel) showBoardItem(id string) {
	if m.board.drafts == nil {
		m.board.drafts = make(map[string]*boardDraft)
	}
	draft := m.board.drafts[id]
	if draft == nil {
		draft = &boardDraft{input: ui.NewSignal("")}
		m.board.drafts[id] = draft
	}
	d := &boardDetail{id: id, revision: m.board.revision, draft: draft, loading: true}
	if prev := m.board.detail; prev != nil {
		if prev.id == id {
			d.comments = prev.comments
		} else if !prev.draft.sending && prev.draft.input.Peek() == "" {
			delete(m.board.drafts, prev.id)
		}
	}
	m.board.detail = d
	m.board.follow = m.board.writes[id]
	m.bumpLocked()
	client := m.activeClient
	m.runBoardRequest(func(ctx context.Context) {
		item, err := client.GetWorkItem(ctx, id)
		var comments []sdk.WorkItemComment
		if err == nil {
			comments, err = client.ListWorkItemComments(ctx, id)
		}
		m.post(func() {
			if client != m.activeClient || m.board.detail != d || !d.loading {
				return
			}
			d.loading = false
			var apiErr *sdk.APIError
			if errors.As(err, &apiErr) && (apiErr.StatusCode == 403 || apiErr.StatusCode == 404) {
				// A policy may have changed since the last successful detail read.
				m.boardRevision()
				m.board.loading = false
				m.WorkItems = slices.DeleteFunc(m.WorkItems, func(w protocol.WorkItemDto) bool { return w.ID == id })
				delete(m.board.writes, id)
				d.comments, d.confirmed = nil, nil
			} else if item != nil {
				current := m.mergeBoardItem(item)
				m.BoardColMobile = boardColumnKey(current.Status)
			}
			if err != nil {
				d.loadErr = "任务详情加载失败：" + err.Error()
				if item != nil {
					d.loadErr = "评论加载失败：" + err.Error()
				}
			} else {
				d.comments = comments
			}
			// Reopening a task during a send can yield a list taken before its ACK.
			if d.confirmed != nil {
				d.addComment(*d.confirmed)
				d.confirmed = nil
			}
			m.bumpLocked()
		})
	})
}

func (m *AppModel) locateBoardSource(d *boardDetail, convID, id string) {
	if m.board.detail != d || d.locating != "" {
		return
	}
	if msg := m.MessageByID(id); msg != nil && msg.ConversationID == convID && msg.Seq > 0 {
		m.closeBoardItem()
		m.locateMessage(convID, id, msg.Seq)
		return
	}
	// Work items carry IDs, not sequence numbers. The thread endpoint resolves
	// the exact message (including a reply), even outside the live chat window.
	client, stage := m.activeClient, m.computeStageKeyLocked()
	d.locating, d.sourceErr = id, ""
	m.bumpLocked()
	m.runBoardRequest(func(ctx context.Context) {
		thread, err := client.GetThread(ctx, convID, id, 1)
		m.post(func() {
			if client != m.activeClient || m.board.detail != d {
				return
			}
			d.locating = ""
			if stage != m.computeStageKeyLocked() || m.boardItem(d.id) == nil {
				return
			}
			if err != nil {
				d.sourceErr = "定位原消息失败：" + err.Error()
			} else if msg := thread.RootMessage; msg.ConversationID == convID && msg.ID == id && msg.Seq > 0 {
				m.closeBoardItem()
				m.locateMessage(convID, id, msg.Seq)
				return
			} else {
				d.sourceErr = "原消息已删除或无法定位"
			}
			m.bumpLocked()
		})
	})
}

func (d *boardDetail) addComment(comment sdk.WorkItemComment) {
	// The comments endpoint orders by (created_at, id), including retried writes.
	i, found := slices.BinarySearchFunc(d.comments, comment, func(a, b sdk.WorkItemComment) int {
		if order := cmp.Compare(a.CreatedAt, b.CreatedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if !found {
		d.comments = slices.Insert(d.comments, i, comment)
	}
}

func (m *AppModel) sendBoardComment(d *boardDetail) {
	if m.channelReadOnly || d != m.board.detail || d.loading || d.draft.sending || m.boardItem(d.id) == nil {
		return
	}
	draft := d.draft
	body := strings.TrimSpace(draft.input.Peek())
	if body == "" || len(body) > 16384 {
		draft.err = "请输入 1 至 16384 字节的评论"
		m.bumpLocked()
		return
	}
	// Keep the same key after timeouts, including when the task is reopened.
	if draft.body != body {
		draft.clientID, draft.body = rand.Text(), body
	}
	client, key := m.activeClient, draft.clientID
	policyRev := m.policyRev
	draft.sending, draft.err = true, ""
	m.bumpLocked()
	m.runBoardRequest(func(ctx context.Context) {
		comment, err := client.AddWorkItemComment(ctx, d.id, key, body)
		m.post(func() {
			if client != m.activeClient || m.board.drafts[d.id] != draft {
				return
			}
			draft.sending = false
			if err != nil {
				m.noteWriteFailure(policyRev, err)
				draft.err = "评论发送失败，可重试：" + err.Error()
			} else {
				draft.clientID, draft.body = "", ""
				if strings.TrimSpace(draft.input.Peek()) == body {
					draft.input.Set("")
				}
				if active := m.board.detail; active != nil && active.draft == draft {
					if active.loading {
						active.confirmed = comment
					} else if m.boardItem(d.id) != nil {
						active.addComment(*comment)
					}
				} else if draft.input.Peek() == "" {
					delete(m.board.drafts, d.id)
				}
			}
			m.bumpLocked()
		})
	})
}
