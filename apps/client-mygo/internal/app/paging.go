package app

import (
	"context"
	"slices"
	"strings"

	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// Keep two pages around the reading position. Scrolling through history must
// never evict the live tail, change the preview or advance read state.
const historyPageSize = 50

func (m *AppModel) loadHistory(newer bool) {
	view := &m.contextView
	if view.paging || (newer && (!view.historical() || view.atEnd)) || (!newer && view.atStart) {
		return
	}
	visible := m.visibleMessages()
	for len(visible) > 0 && visible[len(visible)-1].Seq == 0 {
		visible = visible[:len(visible)-1]
	}
	if len(visible) == 0 {
		return
	}
	var before, after int64
	var boundary string
	if newer {
		last := visible[len(visible)-1]
		after, boundary = last.Seq, last.ID
	} else {
		before, boundary = visible[0].Seq, visible[0].ID
	}
	m.dm.stop()
	m.timelineRequest++
	ticket, id := m.timelineRequest, m.ActiveConvID
	view.paging = true
	m.bumpTimelineLocked()
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		page, err := client.MessagePage(ctx, id, before, after, historyPageSize)
		m.onClient(client, func() {
			if ticket != m.timelineRequest {
				return
			}
			view.paging = false
			defer m.bumpTimelineLocked()
			if sdk.IsGlobalDMID(id) {
				defer m.reconcileDM()
			}
			if err != nil {
				m.ShowToast("历史消息加载失败：" + err.Error())
				return
			}
			items := scopedPage(page.Items, id, client.ChannelID(), before, after)
			if len(items) == 0 {
				if newer {
					view.atEnd = true
				} else {
					view.atStart = true
				}
				return
			}
			if m.reconcileHistory(items) {
				m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
				m.InspectorRev.Set(m.InspectorRev.Peek() + 1)
			}
			keep := min(historyPageSize, len(visible))
			if newer {
				view.atStart = view.atStart && keep == len(visible)
				view.atEnd = !page.HasMore
				view.items = slices.Concat(visible[len(visible)-keep:], items)
			} else {
				view.atStart = !page.HasMore
				view.atEnd = (view.atEnd || !view.historical()) && keep == len(visible)
				view.items = slices.Concat(items, visible[:keep])
			}
			if c := m.conversation(id); c != nil && c.LastSeq > view.items[len(view.items)-1].Seq {
				view.atEnd = false
			}
			// A push may have edited or recalled either the incoming page or
			// the live rows retained at the boundary. Both slices are ordered.
			live := m.Messages
			for i := range view.items {
				msg := &view.items[i]
				for len(live) > 0 && live[0].Seq < msg.Seq {
					live = live[1:]
				}
				if len(live) == 0 {
					break
				}
				if live[0].ID == msg.ID && core.StaleRevision(&live[0], msg) {
					*msg = live[0]
				}
			}
			view.anchor, view.locating = boundary, false
		})
		return err
	})
}

func scopedPage(items []protocol.MessageDto, convID, channelID string, before, after int64) []protocol.MessageDto {
	if sdk.IsGlobalDMID(convID) {
		channelID = ""
	}
	return slices.DeleteFunc(items, func(msg protocol.MessageDto) bool {
		return msg.ID == "" || strings.HasPrefix(msg.ID, "local_") || msg.ConversationID != convID ||
			(msg.ChannelID != "" && msg.ChannelID != channelID) ||
			msg.Seq <= after || (before != 0 && msg.Seq >= before)
	})
}

type replyPage struct {
	after int64
	busy  bool
}

func nextReplyPage(page *protocol.ThreadResponse) replyPage {
	if !page.HasMore || len(page.Replies) == 0 {
		return replyPage{}
	}
	return replyPage{after: page.Replies[len(page.Replies)-1].Seq}
}

func (m *AppModel) loadMoreReplies() {
	if m.ActiveThreadRoot == nil || m.threadPage.busy || m.threadPage.after == 0 {
		return
	}
	ticket, after := m.threadRequest, m.threadPage.after
	conv, root := m.ActiveConvID, m.ActiveThreadRoot.ID
	m.threadPage.busy = true
	m.InspectorRev.Set(m.InspectorRev.Peek() + 1)
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		page, err := client.GetThreadAfterSeq(ctx, conv, root, after, 100)
		m.onClient(client, func() {
			if ticket != m.threadRequest || m.ActiveThreadRoot == nil || m.ActiveThreadRoot.ID != root {
				return
			}
			m.threadPage.busy = false
			defer m.bumpLocked()
			channel := client.ChannelID()
			if err != nil || page.RootMessage.ID != root || page.RootMessage.ConversationID != conv ||
				(page.RootMessage.ChannelID != "" && page.RootMessage.ChannelID != channel) {
				m.ShowToast("加载话题回复失败，请重试")
				return
			}
			// Live replies and deep links can sit beyond a gap. Only the
			// server's contiguous page may move the continuation cursor.
			page.Replies = scopedPage(page.Replies, conv, channel, 0, after)
			m.threadPage = nextReplyPage(page)
			m.reconcileThreadPage(page.Replies)
			if m.threadPage.after <= after {
				m.threadPage.after = 0
			}
			for i, reply := range page.Replies {
				if reply.ThreadRootID != nil && *reply.ThreadRootID == root {
					if i == 0 {
						m.threadTarget = reply.ID
					}
					m.ThreadReplies = mergeReply(m.ThreadReplies, reply)
				}
			}
		})
		return err
	})
}
