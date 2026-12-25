package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// Prepare actions on the UI thread before starting I/O. A selection change cannot
// redirect a queued send, and a retired client cannot write into the new workspace.
func (m *AppModel) request(ctx context.Context, async bool, action string, run func(context.Context, *sdk.Client) error) error {
	client := m.activeClient
	do := func(ctx context.Context) error {
		err := run(ctx, client)
		if action != "" && err != nil && !errors.Is(err, context.Canceled) {
			m.onClient(client, func() {
				m.ErrorMessage = action + "失败: " + err.Error()
				m.bumpLocked()
			})
		}
		return err
	}
	if !async {
		return do(ctx)
	}
	ctx, cancel := context.WithTimeout(m.workspaceCtx, 25*time.Second)
	go func() { defer cancel(); _ = do(ctx) }()
	return nil
}

type messageContext struct {
	target, anchor   string
	items            []protocol.MessageDto
	locating, paging bool
	atStart, atEnd   bool
}

func (v *messageContext) historical() bool { return v.target != "" || len(v.items) != 0 }

func (m *AppModel) saveDraft() {
	if m.ActiveConvID != "" && m.EditingMessage == nil {
		m.localStore.SaveDraft(m.ActiveConvID, m.ComposerInput.Peek())
	}
}

func (m *AppModel) resetConversation() {
	m.timelineRequest++
	m.closeSearch()
	m.closeThread()
	m.ActiveConvID = ""
	m.Messages, m.liveStart = nil, 0
	m.draftReply, m.ReplyToMessage, m.EditingMessage = nil, nil, nil
	m.contextView = messageContext{}
	m.board.detail = nil
	m.SendBusy = false
	m.DragOverChat.Set(false)
	m.ComposerInput.Set("")
	m.GroupTitleInput.Set("")
	m.GroupTopicInput.Set("")
	m.HoveredMsgID.Set("")
}

func (m *AppModel) loadConversation(id string) {
	m.ActiveConvID = id
	m.Messages = m.localStore.GetMessages(id)
	m.ComposerInput.Set(m.localStore.Draft(id))
	if c := m.conversation(id); c != nil {
		m.GroupTitleInput.Set(c.Title)
	}
	m.scrollToEnd()
}

func (m *AppModel) scrollToEnd() { m.chatScroll.ScrollTo(0, math.MaxFloat32) }

func (m *AppModel) sortConversations() {
	sort.SliceStable(m.Conversations, func(i, j int) bool {
		a, b := m.Conversations[i], m.Conversations[j]
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		x, y := a.CreatedAt, b.CreatedAt
		if a.LastMessageAt != nil {
			x = *a.LastMessageAt
		}
		if b.LastMessageAt != nil {
			y = *b.LastMessageAt
		}
		return x > y
	})
}

func (m *AppModel) showConversation(id string) bool {
	if m.conversation(id) == nil {
		m.ShowToast("会话不存在或已无权访问")
		return false
	}
	if id != m.ActiveConvID {
		m.saveDraft()
		m.resetConversation()
		m.loadConversation(id)
	} else {
		// Retire both requests immediately, before an asynchronous tail refresh starts.
		m.timelineRequest++
		m.contextView = messageContext{}
		m.closeSearch()
		m.closeThread()
	}
	m.ShellState.SelectSection("messages")
	m.MobileTab, m.MobileInChat, m.StageMode = "messages", m.MobileMode, "chat"
	m.ErrorMessage = ""
	m.board.detail = nil
	m.saveStateLocked()
	return true
}

func (m *AppModel) SelectConversation(id string) {
	if !m.showConversation(id) {
		return
	}
	m.bumpLocked()
	m.scrollToEnd()
	m.RefreshActiveMessagesAsync()
}

func (m *AppModel) readable(id string) bool {
	return m.ActiveConvID == id && m.ShellState.ActiveSection == "messages" && m.StageMode == "chat" && !m.SearchOpen &&
		(!m.MobileMode || (m.MobileInChat && m.ActiveThreadRoot == nil)) && !m.contextView.historical() &&
		!m.contextView.paging && m.chatScroll.MaxY()-m.chatScroll.Y() < 48
}

func (m *AppModel) advanceRead(id string, seq int64) {
	c := m.conversation(id)
	if c == nil || seq <= c.ReadSeq {
		return
	}
	c.ReadSeq = seq
	if c.ReadSeq >= c.LastSeq {
		c.MentionUnread = 0
	}
	m.localStore.SaveConversations(m.Conversations)
	m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
}

// At most one read request per conversation. Coalesce messages received during
// the request and only acknowledge what actually reached the foreground view.
func (m *AppModel) queueRead(id string, seq int64) {
	c := m.conversation(id)
	if c == nil || seq <= c.ReadSeq || seq <= m.queuedReads[id] {
		return
	}
	pending := m.queuedReads[id] != 0
	m.queuedReads[id] = seq
	if pending {
		return
	}
	client, parent := m.activeClient, m.workspaceCtx
	go func() {
		ctx, cancel := context.WithTimeout(parent, 8*time.Second)
		defer cancel()
		err := client.MarkReadAck(ctx, id, seq)
		m.onClient(client, func() {
			next := m.queuedReads[id]
			delete(m.queuedReads, id)
			if err == nil {
				m.advanceRead(id, seq)
			}
			if next > seq {
				m.queueRead(id, next)
			}
		})
	}()
}

func (m *AppModel) RefreshActiveMessagesAsync() {
	client, id, parent := m.activeClient, m.ActiveConvID, m.workspaceCtx
	if id == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(parent, 12*time.Second)
		defer cancel()
		m.refreshMessages(ctx, client, id)
	}()
}

func (m *AppModel) refreshMessages(ctx context.Context, client *sdk.Client, id string) {
	var ticket uint64
	m.onClient(client, func() {
		if id != m.ActiveConvID || m.contextView.historical() || m.contextView.paging {
			return
		}
		m.timelineRequest++
		ticket = m.timelineRequest
	})
	if ticket == 0 {
		return
	}
	page, err := client.MessagePage(ctx, id, 0, 0, 100)
	var readSeq int64
	m.onClient(client, func() {
		if m.timelineRequest != ticket || id != m.ActiveConvID {
			return
		}
		if err != nil {
			m.ErrorMessage = "同步消息失败: " + err.Error()
			m.bumpTimelineLocked()
			return
		}
		follow := m.readable(id)
		m.Messages = m.localStore.MergeMessages(id, page.Items, true)
		// Cached history may be separated from this page by an offline gap.
		// Page back from the server boundary, not the oldest cached message.
		m.liveStart = 0
		if page.HasMore && len(page.Items) > 0 {
			m.liveStart = page.Items[0].Seq
		}
		if len(m.Messages) > 0 {
			for i := len(m.Messages) - 1; i >= 0; i-- {
				if msg := m.Messages[i]; msg.Seq > 0 {
					m.updatePreview(msg)
					if follow && msg.Seq > m.conversation(id).ReadSeq {
						readSeq = msg.Seq
					}
					break
				}
			}
		}
		m.bumpLocked()
		if follow {
			m.scrollToEnd()
		}
	})
	if readSeq > 0 && client.MarkReadAck(ctx, id, readSeq) == nil {
		m.onClient(client, func() { m.advanceRead(id, readSeq) })
	}
}

func (m *AppModel) visibleMessages() []protocol.MessageDto {
	if m.contextView.historical() {
		return m.contextView.items
	}
	items := m.Messages
	for len(items) != 0 && items[0].Seq > 0 && items[0].Seq < m.liveStart {
		items = items[1:]
	}
	return items
}

// Historical search/inbox windows are not the live tail. Don't drop cached
// messages, mark later messages read, or jump to the end on a live event.
func (m *AppModel) locateMessage(convID, id string, seq int64) {
	if seq <= 0 || id == "" || sdk.IsGlobalDMID(convID) {
		m.SelectConversation(convID)
		return
	}
	if !m.showConversation(convID) {
		return
	}
	ticket := m.timelineRequest
	m.contextView = messageContext{target: id, locating: true}
	m.bumpLocked()
	_ = m.request(nil, true, "定位消息", func(ctx context.Context, client *sdk.Client) error {
		page, err := client.MessagesAround(ctx, convID, seq)
		m.onClient(client, func() {
			if ticket != m.timelineRequest {
				return
			}
			m.contextView.locating = false
			if err == nil {
				for _, msg := range page.Items {
					if msg.ID == id && msg.Seq == seq && msg.ConversationID == convID {
						m.contextView.items = page.Items
						m.contextView.anchor = id
						m.contextView.atStart = page.HasMoreBefore != nil && !*page.HasMoreBefore
						m.contextView.atEnd = page.HasMoreAfter != nil && !*page.HasMoreAfter
						if msg.ThreadRootID != nil && !m.SearchOpen && m.ShellState.ActiveSection == "messages" && (!m.MobileMode || m.MobileInChat) {
							m.OpenThreadAsync(msg)
						}
						break
					}
				}
			}
			if err != nil {
				m.ErrorMessage = "定位消息失败: " + err.Error()
			} else if len(m.contextView.items) == 0 {
				m.ErrorMessage = "消息已删除或无法定位"
			}
			m.bumpLocked()
		})
		return nil
	})
}

func (m *AppModel) updatePreview(msg protocol.MessageDto) {
	c := m.conversation(msg.ConversationID)
	if c == nil || msg.Seq < c.LastSeq || msg.Seq == 0 {
		return
	}
	preview := strings.TrimSpace(msg.BodyText)
	if IsMessageRecalled(msg) {
		preview = "消息已撤回"
	}
	c.LastSeq, c.LastPreviewText = msg.Seq, &preview
	if msg.CreatedAt > 0 {
		c.LastMessageAt = &msg.CreatedAt
	}
	m.sortConversations()
	m.localStore.SaveConversations(m.Conversations)
}

func mergeReply(bucket []protocol.MessageDto, msg protocol.MessageDto) []protocol.MessageDto {
	for i, old := range bucket {
		if old.ID == msg.ID || (msg.SenderID != "" && msg.ClientMsgID != "" && old.SenderID == msg.SenderID && old.ClientMsgID == msg.ClientMsgID) {
			if !core.StaleRevision(&old, &msg) {
				bucket[i] = msg
			}
			return bucket
		}
	}
	i, _ := slices.BinarySearchFunc(bucket, msg.Seq, func(a protocol.MessageDto, seq int64) int {
		if a.Seq < seq {
			return -1
		}
		if a.Seq > seq {
			return 1
		}
		return 0
	})
	return slices.Insert(bucket, i, msg)
}

func (m *AppModel) upsertMessageLocked(msg protocol.MessageDto) {
	id := msg.ConversationID
	if msg.ID == "" || m.conversation(id) == nil {
		return
	}
	if m.msgSearch != nil && (IsMessageRecalled(msg) || IsMessageEdited(msg)) {
		m.msgSearch.applyUpdate(msg)
	}
	follow := m.readable(id)
	if id == m.ActiveConvID {
		if prev := m.MessageByID(msg.ID); prev != nil && !IsMessageRecalled(msg) {
			if core.StaleRevision(prev, &msg) {
				return
			}
			// Pin/edit events carry message fields, not the separately stored reactions.
			if raw := prev.PayloadJSON["reactions"]; len(raw) > 0 && msg.PayloadJSON["reactions"] == nil {
				if msg.PayloadJSON == nil {
					msg.PayloadJSON = make(map[string]json.RawMessage)
				}
				msg.PayloadJSON["reactions"] = raw
			}
		}
		if m.EditingMessage != nil && m.EditingMessage.ID == msg.ID && IsMessageRecalled(msg) {
			m.restoreDraft()
		}
		if m.ReplyToMessage != nil && m.ReplyToMessage.ID == msg.ID {
			m.ReplyToMessage = &msg
		}
		if m.draftReply != nil && m.draftReply.ID == msg.ID {
			m.draftReply = &msg
		}
		if m.ActiveThreadRoot != nil {
			if msg.ID == m.ActiveThreadRoot.ID {
				m.ActiveThreadRoot = &msg
			} else if msg.ThreadRootID != nil && *msg.ThreadRootID == m.ActiveThreadRoot.ID {
				m.ThreadReplies = mergeReply(m.ThreadReplies, msg)
			}
		}
		if items := m.contextView.items; len(items) > 0 && msg.Seq > items[len(items)-1].Seq {
			m.contextView.atEnd = false
		}
		for i, existing := range m.contextView.items {
			if existing.ID == msg.ID {
				m.contextView.items[i] = msg
				break
			}
		}
	}
	timeline := m.localStore.MergeMessages(id, []protocol.MessageDto{msg}, false)
	if id == m.ActiveConvID {
		m.Messages = timeline
		if follow {
			m.scrollToEnd()
		}
	}
	m.updatePreview(msg)
}

func (m *AppModel) applyReaction(convID string, delta protocol.ReactionToggleDto) {
	if convID != m.ActiveConvID || delta.MessageID == "" {
		return
	}
	msg := m.MessageByID(delta.MessageID)
	if msg == nil || IsMessageRecalled(*msg) {
		return
	}
	var reactions map[string][]string
	_ = json.Unmarshal(msg.PayloadJSON["reactions"], &reactions)
	if reactions == nil {
		reactions = make(map[string][]string)
	}
	users := reactions[delta.Emoji]
	idx := slices.Index(users, delta.UserID)
	if delta.Added && idx < 0 {
		users = append(users, delta.UserID)
	} else if !delta.Added && idx >= 0 {
		users = slices.Delete(users, idx, idx+1)
	} else {
		return
	}
	if len(users) > 0 {
		reactions[delta.Emoji] = users
	} else {
		delete(reactions, delta.Emoji)
	}
	updated := *msg
	updated.PayloadJSON = maps.Clone(msg.PayloadJSON)
	if updated.PayloadJSON == nil {
		updated.PayloadJSON = make(map[string]json.RawMessage)
	}
	updated.PayloadJSON["reactions"], _ = json.Marshal(reactions)
	m.upsertMessageLocked(updated)
	m.bumpLocked()
}

func (m *AppModel) send(ctx context.Context, async bool) error {
	id, text := m.ActiveConvID, strings.TrimSpace(m.ComposerInput.Peek())
	if text == "" || id == "" || m.SendBusy || m.SelfUser == nil {
		return nil
	}
	if edit := m.EditingMessage; edit != nil {
		m.SendBusy = true
		m.ErrorMessage = ""
		m.bumpTimelineLocked()
		return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
			updated, err := client.EditMessage(ctx, id, edit.ID, text)
			m.onClient(client, func() {
				if err == nil {
					m.upsertMessageLocked(*updated)
				}
				// The user may have cancelled or started a different edit, even in this chat.
				if m.EditingMessage == edit {
					m.SendBusy = false
					if err != nil {
						m.ErrorMessage = "编辑消息失败: " + err.Error()
					} else if strings.TrimSpace(m.ComposerInput.Peek()) == text {
						m.restoreDraft()
					}
				}
				m.bumpLocked()
			})
			return err
		})
	}
	stamp := time.Now()
	key := fmt.Sprintf("mygo_%d", stamp.UnixNano())
	item := core.OutboxItem{LocalID: "local_" + key, ClientMsgID: key, ConvID: id, SenderID: m.SelfUser.ID, Body: text, CreatedAt: stamp.UnixMilli()}
	if m.ReplyToMessage != nil {
		item.ReplyToID = m.ReplyToMessage.ID
	}
	m.ComposerInput.Set("")
	m.ReplyToMessage = nil
	m.saveDraft()
	if m.contextView.historical() || m.contextView.paging {
		m.timelineRequest++
		m.contextView = messageContext{}
	}
	return m.sendOutbox(ctx, async, item)
}

func (m *AppModel) SendMessageSync(ctx context.Context) error { return m.send(ctx, false) }
func (m *AppModel) SendMessageAsync()                         { _ = m.send(nil, true) }

func (m *AppModel) RetryOutboxMessageAsync(localID string) {
	item, ok := m.localStore.FindOutbox(m.ActiveConvID, localID)
	if ok && item.Status == core.OutboxFailed {
		_ = m.sendOutbox(nil, true, item)
	}
}

func (m *AppModel) sendOutbox(ctx context.Context, async bool, item core.OutboxItem) error {
	item.Status, item.Error = core.OutboxSending, ""
	m.Messages = m.localStore.EnqueueOutbox(item)
	m.ErrorMessage = ""
	m.bumpTimelineLocked()
	m.scrollToEnd()
	return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
		msg, err := client.SendMessageWithOptions(ctx, item.ConvID, sdk.SendMessageOptions{ClientMsgID: item.ClientMsgID, BodyText: item.Body, ReplyToID: item.ReplyToID, ThreadRootID: item.ThreadRootID})
		m.onClient(client, func() {
			if err != nil {
				if !m.localStore.MarkOutboxFailed(item.ConvID, item.LocalID, err.Error()) {
					return
				}
				if item.ConvID == m.ActiveConvID {
					m.ErrorMessage = "发送消息失败: " + err.Error()
				} else if conv := m.conversation(item.ConvID); conv != nil {
					m.ShowToast(conv.Title + "：消息发送失败，请返回会话重试")
				}
			} else {
				if msg.ClientMsgID == "" {
					msg.ClientMsgID = item.ClientMsgID
				}
				if msg.SenderID == "" {
					msg.SenderID = item.SenderID
				}
				m.upsertMessageLocked(*msg)
			}
			m.bumpLocked()
		})
		return err
	})
}
