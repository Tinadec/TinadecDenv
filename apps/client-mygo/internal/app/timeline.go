package app

import (
	"context"
	"encoding/json"
	"errors"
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
	client, policyRev := m.activeClient, m.policyRev
	do := func(ctx context.Context) error {
		err := run(ctx, client)
		if err != nil && !errors.Is(err, context.Canceled) && (action != "" || isReadonlyExpired(err)) {
			m.onClient(client, func() {
				m.noteWriteFailure(policyRev, err)
				if action != "" {
					m.ErrorMessage = action + "失败: " + err.Error()
				}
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
	m.dm.stop()
	m.dm = dmRecovery{}
	m.draftReply, m.ReplyToMessage, m.EditingMessage = nil, nil, nil
	m.contextView = messageContext{}
	m.board.detail = nil
	m.SendBusy = false
	m.DragOverChat.Set(false)
	m.ComposerInput.Set("")
	m.HoveredMsgID.Set("")
}

func (m *AppModel) loadConversation(id string) {
	m.ActiveConvID = id
	if sdk.IsGlobalDMID(id) {
		if c := m.conversation(id); c != nil {
			m.dm.through = c.ReadSeq
		}
	}
	m.Messages = m.localStore.GetMessages(id)
	m.ComposerInput.Set(m.localStore.Draft(id))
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
		m.dm.stop()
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
		m.review.Peek() == nil && m.newGroup.Peek() == nil && m.conversationOptions.Peek() == "" && !m.QuickSwitcherOpen.Peek() && m.LightboxURL.Peek() == "" &&
		(!m.MobileMode || (m.MobileInChat && m.ActiveThreadRoot == nil)) && !m.contextView.historical() &&
		!m.contextView.paging && m.chatScroll.MaxY()-m.chatScroll.Y() < 48
}

func (m *AppModel) includeConfirmedSends(c *protocol.ConversationDto) {
	if m.SelfUser != nil && c.ReadSeq < c.LastSeq {
		c.ReadSeq = m.localStore.ReadThroughOwn(c.ID, m.SelfUser.ID, c.ReadSeq)
	}
	if c.ReadSeq >= c.LastSeq {
		c.MentionUnread = 0
	}
}

func (m *AppModel) advanceRead(id string, seq int64) {
	c := m.conversation(id)
	if c == nil || seq <= c.ReadSeq {
		return
	}
	c.ReadSeq = seq
	m.includeConfirmedSends(c)
	m.localStore.SaveConversations(m.Conversations)
	m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
}

type readRequest struct {
	ticket          uint64
	through, manual int64
}

// At most one read request per conversation. Coalesce messages received during
// the request and only acknowledge what actually reached the foreground view.
func (m *AppModel) queueRead(id string, seq int64) {
	c := m.conversation(id)
	pending := m.queuedReads[id]
	if c == nil || seq <= c.ReadSeq || seq <= pending.through {
		return
	}
	pending.through = seq
	if pending.ticket != 0 {
		m.queuedReads[id] = pending
		return
	}
	m.conversationRequest++
	ticket := m.conversationRequest
	pending.ticket = ticket
	m.queuedReads[id] = pending
	client, parent := m.activeClient, m.workspaceCtx
	go func() {
		ctx, cancel := context.WithTimeout(parent, 8*time.Second)
		defer cancel()
		saved, err := client.MarkReadAck(ctx, id, seq)
		m.onClient(client, func() {
			next := m.queuedReads[id]
			if next.ticket != ticket {
				return
			}
			conv := m.conversation(id)
			if conv == nil {
				delete(m.queuedReads, id)
				return
			}
			if err == nil {
				m.advanceRead(id, saved)
			}
			if next.manual > 0 && (conv.ReadSeq >= next.manual || next.through <= seq) {
				if conv.ReadSeq < next.manual {
					m.ShowToast("未能标为已读，请重试")
				}
				next.manual = 0
			}
			if next.through > seq && next.through > conv.ReadSeq {
				m.queuedReads[id] = readRequest{manual: next.manual}
				m.queueRead(id, next.through)
			} else {
				delete(m.queuedReads, id)
			}
			m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
		})
	}()
}

// The sidebar and live pushes can run ahead of an interrupted DM page.
// Track the confirmed prefix separately from the bounded message cache.
type dmRecovery struct {
	through int64
	more    bool
	cancel  context.CancelFunc
	failed  bool
}

func (d *dmRecovery) stop() {
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
}

func (m *AppModel) reconcileDM() {
	id := m.ActiveConvID
	if m.contextView.historical() || m.contextView.paging {
		return
	}
	c := m.conversation(id)
	if c == nil {
		return
	}
	d := &m.dm
	items := m.visibleMessages()
	for len(items) > 0 && items[len(items)-1].Seq == 0 {
		items = items[:len(items)-1]
	}
	// Confirmed rows are ordered. Usually only the last row is new.
	i := len(items)
	for i > 0 && items[i-1].Seq > d.through {
		i--
	}
	for i < len(items) && items[i].Seq == d.through+1 {
		d.through++
		i++
	}
	if i == len(items) && d.through >= c.LastSeq && !d.more {
		d.failed = false
		if len(items) > 0 && m.readable(id) {
			m.queueRead(id, items[len(items)-1].Seq)
		}
		return
	}
	if d.cancel != nil || d.failed {
		return
	}
	m.fetchDMGap(id, d.through)
}

func (m *AppModel) fetchDMGap(id string, after int64) {
	client, ticket := m.activeClient, m.timelineRequest
	ctx, cancel := context.WithTimeout(m.workspaceCtx, 12*time.Second)
	m.dm.cancel = cancel
	go func() {
		defer cancel()
		page, err := client.MessagePageAfter(ctx, id, after, 100)
		m.onClient(client, func() {
			if ticket != m.timelineRequest || id != m.ActiveConvID {
				return
			}
			m.dm.cancel = nil
			c := m.conversation(id)
			if c == nil {
				return
			}
			if err != nil || !validDMPage(page.Items, id, after) {
				// A late live frame can close the gap while the page is in flight.
				m.dm.failed = m.dm.more || m.dm.through < c.LastSeq
				m.bumpTimelineLocked()
				return
			}
			follow := m.readable(id)
			m.Messages = m.localStore.MergeMessages(id, page.Items, true)
			last := page.Items[len(page.Items)-1]
			m.dm.through = max(m.dm.through, last.Seq)
			m.dm.more = page.HasMore && last.Seq >= c.LastSeq
			m.updatePreview(last)
			m.reconcileDM()
			m.bumpLocked()
			if follow {
				m.scrollToEnd()
			}
		})
	}()
}

func validDMPage(items []protocol.MessageDto, id string, after int64) bool {
	for i := range items {
		msg := &items[i]
		if msg.ConversationID != id || msg.ChannelID != "" || msg.Seq != after+int64(i)+1 ||
			msg.ID == "" || strings.HasPrefix(msg.ID, "local_") {
			return false
		}
	}
	return len(items) > 0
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
		m.dm.stop()
		m.timelineRequest++
		ticket = m.timelineRequest
	})
	if ticket == 0 {
		return
	}
	page, err := client.MessagePage(ctx, id, 0, 0, 100)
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
		page.Items = scopedPage(page.Items, id, client.ChannelID(), 0, 0)
		m.reconcileThreadTail(page.Items)
		m.Messages = m.localStore.MergeMessages(id, page.Items, true)
		// Cached history may be separated from this page by an offline gap.
		// Page back from the server boundary, not the oldest cached message.
		m.liveStart = 0
		if page.HasMore && len(page.Items) > 0 {
			m.liveStart = page.Items[0].Seq
			if sdk.IsGlobalDMID(id) {
				m.liveStart = min(m.liveStart, m.dm.through+1)
			}
		}
		if len(m.Messages) > 0 {
			for i := len(m.Messages) - 1; i >= 0; i-- {
				if msg := m.Messages[i]; msg.Seq > 0 {
					m.updatePreview(msg)
					if follow && !sdk.IsGlobalDMID(id) {
						m.queueRead(id, msg.Seq)
					}
					break
				}
			}
		}
		if sdk.IsGlobalDMID(id) {
			m.dm.failed = false
			m.reconcileDM()
		}
		m.bumpLocked()
		if follow {
			m.scrollToEnd()
		}
	})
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
				page.Items = scopedPage(page.Items, convID, client.ChannelID(), 0, 0)
				for _, msg := range page.Items {
					if msg.ID == id && msg.Seq == seq {
						m.reconcileHistory(page.Items)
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
	if c == nil || msg.Seq <= 0 {
		return
	}
	if msg.Seq < c.LastSeq {
		// A late confirmation can close a gap without replacing a newer preview.
		previous := c.ReadSeq
		m.includeConfirmedSends(c)
		if c.ReadSeq != previous {
			m.localStore.SaveConversations(m.Conversations)
		}
		return
	}
	preview := strings.TrimSpace(msg.BodyText)
	if IsMessageRecalled(msg) {
		preview = "消息已撤回"
	}
	c.LastSeq, c.LastPreviewText = msg.Seq, &preview
	m.includeConfirmedSends(c)
	if msg.CreatedAt > 0 {
		c.LastMessageAt = &msg.CreatedAt
	}
	m.sortConversations()
	m.localStore.SaveConversations(m.Conversations)
}

func mergeReply(bucket []protocol.MessageDto, msg protocol.MessageDto) []protocol.MessageDto {
	for i, old := range bucket {
		if old.ID == msg.ID || core.SameDelivery(&old, &msg) {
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
	if msg.ID == "" || (msg.ChannelID != "" && msg.ChannelID != m.activeClient.ChannelID()) || m.conversation(id) == nil {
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
				if local, ok := m.OutboxStatusFor(m.threadTarget); ok && m.ownReceipt(&msg) &&
					local.SenderID == msg.SenderID && local.ClientMsgID == msg.ClientMsgID && local.ThreadRootID == *msg.ThreadRootID {
					m.threadTarget = msg.ID
				}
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
	if id == m.ActiveConvID && sdk.IsGlobalDMID(id) {
		m.reconcileDM()
	}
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
	if m.conversationReadOnly(id) || text == "" || id == "" || m.SendBusy || m.SelfUser == nil {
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
	var reply string
	if m.ReplyToMessage != nil {
		reply = m.ReplyToMessage.ID
	}
	return m.queueText(ctx, async, text, reply, "")
}

func (m *AppModel) SendMessageSync(ctx context.Context) error { return m.send(ctx, false) }
func (m *AppModel) SendMessageAsync()                         { _ = m.send(nil, true) }
