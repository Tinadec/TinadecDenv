package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func (m *AppModel) queueText(ctx context.Context, async bool, text, reply, root string) error {
	key := m.ActiveConvID
	if root != "" {
		key = core.ThreadDraftKey(m.ActiveConvID, root)
	}
	item, err := m.localStore.QueueDraft(key, core.OutboxItem{
		ConvID: m.ActiveConvID, SenderID: m.SelfUser.ID, Body: text, ReplyToID: reply, ThreadRootID: root,
	})
	if err != nil {
		m.ShowToast("无法保存待发消息，已保留输入内容")
		return err
	}
	m.Messages = m.localStore.GetMessages(item.ConvID)
	if root != "" {
		m.ThreadReplyInput.Set("")
		m.threadTarget = item.LocalID
		m.InspectorRev.Set(m.InspectorRev.Peek() + 1)
	} else {
		m.ComposerInput.Set("")
		m.ReplyToMessage = nil
		m.followNewSend()
	}
	m.ErrorMessage = ""
	m.bumpTimelineLocked()
	return m.sendOutbox(ctx, async, item)
}

func (m *AppModel) RetryOutboxMessageAsync(localID string) {
	item, ok := m.localStore.FindOutbox(m.ActiveConvID, localID)
	if !ok || m.conversationReadOnly(item.ConvID) || m.conversation(item.ConvID) == nil || item.Status != core.OutboxFailed || m.SelfUser == nil || item.SenderID != m.SelfUser.ID {
		return
	}
	item.Status, item.Error = core.OutboxSending, ""
	m.Messages = m.localStore.EnqueueOutbox(item)
	m.bumpLocked()
	if item.Attachment.Name != "" {
		go m.deliverOutbox(m.fileContext(item.ConvID), m.activeClient, item)
		return
	}
	_ = m.sendOutbox(nil, true, item)
}

func (m *AppModel) followNewSend() {
	if m.contextView.historical() || m.contextView.paging {
		m.timelineRequest++
		m.contextView = messageContext{}
	}
	m.scrollToEnd()
}

func (m *AppModel) sendOutbox(ctx context.Context, async bool, item core.OutboxItem) error {
	return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
		return m.deliverOutbox(ctx, client, item)
	})
}

func (m *AppModel) deliverOutbox(parent context.Context, client *sdk.Client, item core.OutboxItem) error {
	ctx := parent
	opts := sdk.SendMessageOptions{ClientMsgID: item.ClientMsgID, BodyText: item.Body, ReplyToID: item.ReplyToID, ThreadRootID: item.ThreadRootID}
	var msg *protocol.MessageDto
	var err error
	if item.Attachment.Name != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, 45*time.Second)
		defer cancel()
		opts.PayloadJSON, err = m.attachmentPayload(ctx, client, item)
	}
	if err == nil {
		msg, err = client.SendMessageWithOptions(ctx, item.ConvID, opts)
	}
	if err == nil && ((msg.SenderID != "" && msg.SenderID != item.SenderID) ||
		(msg.SenderKind != "" && msg.SenderKind != protocol.MessageSenderKindUser) ||
		(msg.ChannelID != "" && msg.ChannelID != client.ChannelID())) {
		err = errors.New("server returned a receipt for another sender or channel")
	}
	m.onClient(client, func() {
		retired := item.Attachment.Name != "" && parent.Err() != nil
		if err != nil {
			// Pausing a file already failed the old attempt. A rejoin may have retried it.
			if retired {
				return
			}
			if item.Attachment.Name != "" && isReadonlyExpired(err) {
				m.setChannelReadOnly(true)
				m.bumpLocked()
				return
			}
			// A push or a REST page can win the race with a timed-out POST.
			if !m.localStore.MarkOutboxFailed(item.ConvID, item.LocalID, err.Error()) {
				return
			}
			if !m.readable(item.ConvID) && (m.ActiveThreadRoot == nil || m.ActiveThreadRoot.ID != item.ThreadRootID) {
				if conv := m.conversation(item.ConvID); conv != nil {
					m.ShowToast(conv.Title + "：消息未确认，请返回会话重试")
				}
			}
		} else {
			msg.SenderID = item.SenderID
			if retired && item.ConvID == m.ActiveConvID {
				if m.reconcileHistory([]protocol.MessageDto{*msg}) {
					m.bumpLocked()
				}
				return
			}
			if m.conversation(item.ConvID) == nil || retired {
				m.localStore.ConfirmHiddenSend(msg)
				return
			}
			if _, pending := m.localStore.FindOutbox(item.ConvID, item.LocalID); !pending {
				return
			}
			m.upsertMessageLocked(*msg)
		}
		m.bumpLocked()
	})
	return err
}

// The local store appends pending sends after the ordered server messages.
// They are visible in both views but never participate in reply pagination.
func (m *AppModel) pendingMessages() []protocol.MessageDto {
	i := len(m.Messages)
	for i > 0 && strings.HasPrefix(m.Messages[i-1].ID, "local_") {
		i--
	}
	return m.Messages[i:]
}

// A historical receipt removes the optimistic row, not the gap between this
// window and the live tail. Do not update the preview or read cursor here.
func (m *AppModel) reconcileHistory(page []protocol.MessageDto) bool {
	if m.SelfUser == nil || m.SelfUser.ID == "" || !m.localStore.ConfirmPageReceipts(m.ActiveConvID, page) {
		return false
	}
	m.reconcileThreadTail(page)
	pending := m.pendingMessages()
	kept := slices.DeleteFunc(pending, func(msg protocol.MessageDto) bool {
		_, ok := m.localStore.FindOutbox(m.ActiveConvID, msg.ID)
		return !ok
	})
	m.Messages = m.Messages[:len(m.Messages)-len(pending)+len(kept)]
	return true
}

func (m *AppModel) ownReceipt(msg *protocol.MessageDto) bool {
	return m.SelfUser != nil && m.SelfUser.ID != "" && msg.SenderID == m.SelfUser.ID &&
		msg.ID != "" && !strings.HasPrefix(msg.ID, "local_") && msg.ClientMsgID != "" &&
		(msg.SenderKind == "" || msg.SenderKind == protocol.MessageSenderKindUser) &&
		(msg.ChannelID == "" || msg.ChannelID == m.activeClient.ChannelID())
}

// A reply may first be confirmed on either timeline, including after restart.
// Only bridge receipts for our pending sends, not gaps between unrelated pages.
func (m *AppModel) matchingThreadReceipts(page []protocol.MessageDto, accept func(protocol.MessageDto)) {
	if m.ActiveThreadRoot == nil || m.ActiveThreadRoot.ConversationID != m.ActiveConvID ||
		(m.ActiveThreadRoot.ChannelID != "" && m.ActiveThreadRoot.ChannelID != m.activeClient.ChannelID()) {
		return
	}
	root := m.ActiveThreadRoot.ID
	for _, local := range m.pendingMessages() {
		if local.ThreadRootID == nil || *local.ThreadRootID != root {
			continue
		}
		for i := range page {
			msg := &page[i]
			if core.SameDelivery(&local, msg) && m.ownReceipt(msg) {
				if m.threadTarget == local.ID {
					m.threadTarget = msg.ID
				}
				accept(*msg)
				break
			}
		}
	}
}

func (m *AppModel) reconcileThreadPage(replies []protocol.MessageDto) {
	m.matchingThreadReceipts(replies, func(msg protocol.MessageDto) {
		if m.contextView.historical() {
			m.localStore.ConfirmHiddenSend(&msg)
			m.Messages = m.localStore.GetMessages(m.ActiveConvID)
			return
		}
		m.Messages = m.localStore.MergeMessages(m.ActiveConvID, []protocol.MessageDto{msg}, false)
		m.updatePreview(msg)
	})
}

func (m *AppModel) reconcileThreadTail(tail []protocol.MessageDto) {
	m.matchingThreadReceipts(tail, func(msg protocol.MessageDto) {
		m.ThreadReplies = mergeReply(m.ThreadReplies, msg)
	})
}
