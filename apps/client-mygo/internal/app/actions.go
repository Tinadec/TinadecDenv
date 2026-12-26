package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func (m *AppModel) openThread(ctx context.Context, async bool, msg protocol.MessageDto) error {
	if msg.ConversationID != m.ActiveConvID || sdk.IsGlobalDMID(msg.ConversationID) {
		return nil
	}
	root := msg.ID
	if msg.ThreadRootID != nil {
		root = *msg.ThreadRootID
	}
	m.threadRequest++
	m.threadPage.busy = false
	ticket := m.threadRequest
	return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
		res, err := client.GetThread(ctx, msg.ConversationID, root, 100)
		m.onClient(client, func() {
			if ticket != m.threadRequest || msg.ConversationID != m.ActiveConvID {
				return
			}
			if err != nil || res.RootMessage.ID != root || res.RootMessage.ConversationID != msg.ConversationID {
				m.ShowToast("话题不存在或暂时无法加载")
				return
			}
			if m.ActiveThreadRoot == nil || m.ActiveThreadRoot.ID != root {
				m.saveThreadDraft()
				m.ThreadReplyInput.Set(m.localStore.LoadThreadDraft(msg.ConversationID, root))
			}
			m.ActiveThreadRoot, m.ThreadReplies = &res.RootMessage, res.Replies
			m.threadPage = nextReplyPage(res)
			m.threadTarget = ""
			m.reconcileThreadPage(res.Replies)
			if msg.ThreadRootID != nil {
				m.threadTarget = msg.ID
				// GetThread returns the first page. Keep the selected reply reachable
				// even if the inbox/search result is beyond that page.
				if res.HasMore && (len(res.Replies) == 0 || res.Replies[len(res.Replies)-1].Seq < msg.Seq) {
					if current := m.MessageByID(msg.ID); current != nil {
						msg = *current
					}
					m.ThreadReplies = mergeReply(m.ThreadReplies, msg)
				}
			}
			if !m.MobileMode {
				m.ShellState.OpenInspector()
			}
			m.bumpLocked()
		})
		return err
	})
}

func (m *AppModel) OpenThreadSync(ctx context.Context, msg protocol.MessageDto) error {
	return m.openThread(ctx, false, msg)
}
func (m *AppModel) OpenThreadAsync(msg protocol.MessageDto) { _ = m.openThread(nil, true, msg) }

func (m *AppModel) saveThreadDraft() {
	if root := m.ActiveThreadRoot; root != nil {
		m.localStore.SaveDraft(core.ThreadDraftKey(root.ConversationID, root.ID), m.ThreadReplyInput.Peek())
	}
}

func (m *AppModel) closeThread() {
	m.threadRequest++
	m.saveThreadDraft()
	m.ActiveThreadRoot, m.ThreadReplies = nil, nil
	m.threadPage = replyPage{}
	m.threadTarget = ""
	m.ThreadReplyInput.Set("")
}

func (m *AppModel) CloseThread() {
	m.closeThread()
	if m.MobileMode && m.contextView.target != "" && len(m.contextView.items) != 0 {
		m.contextView.anchor = m.contextView.target
	}
	m.bumpLocked()
}

func (m *AppModel) sendThreadReply(ctx context.Context, async bool) error {
	root := m.ActiveThreadRoot
	text := strings.TrimSpace(m.ThreadReplyInput.Peek())
	if m.channelReadOnly || root == nil || root.ConversationID != m.ActiveConvID || text == "" || m.SelfUser == nil {
		return nil
	}
	return m.queueText(ctx, async, text, root.ID, root.ID)
}

func (m *AppModel) SendThreadReplySync(ctx context.Context) error {
	return m.sendThreadReply(ctx, false)
}
func (m *AppModel) SendThreadReplyAsync() { _ = m.sendThreadReply(nil, true) }

func (m *AppModel) changeMessage(ctx context.Context, async bool, msg protocol.MessageDto, recall bool) error {
	if m.channelReadOnly || msg.ConversationID != m.ActiveConvID || sdk.IsGlobalDMID(msg.ConversationID) {
		return nil
	}
	action := "置顶操作"
	if recall {
		action = "撤回"
	}
	return m.request(ctx, async, action, func(ctx context.Context, client *sdk.Client) error {
		var updated *protocol.MessageDto
		var err error
		switch {
		case recall:
			updated, err = client.RecallMessage(ctx, msg.ConversationID, msg.ID)
		case IsMessagePinned(msg):
			updated, err = client.UnpinMessage(ctx, msg.ID)
		default:
			updated, err = client.PinMessage(ctx, msg.ID)
		}
		if err == nil {
			m.onClient(client, func() { m.upsertMessageLocked(*updated); m.bumpLocked() })
		}
		return err
	})
}
func (m *AppModel) RecallMessageSync(ctx context.Context, msg protocol.MessageDto) error {
	return m.changeMessage(ctx, false, msg, true)
}
func (m *AppModel) RecallMessageAsync(msg protocol.MessageDto) {
	_ = m.changeMessage(nil, true, msg, true)
}
func (m *AppModel) TogglePinMessageSync(ctx context.Context, msg protocol.MessageDto) error {
	return m.changeMessage(ctx, false, msg, false)
}
func (m *AppModel) TogglePinMessageAsync(msg protocol.MessageDto) {
	_ = m.changeMessage(nil, true, msg, false)
}

func (m *AppModel) react(ctx context.Context, async bool, id, emoji string) error {
	convID := m.ActiveConvID
	if m.channelReadOnly || sdk.IsGlobalDMID(convID) || m.MessageByID(id) == nil {
		return nil
	}
	key := id + ":" + emoji
	if m.reacting[key] {
		return nil
	}
	m.reacting[key] = true
	return m.request(ctx, async, "表情回应", func(ctx context.Context, client *sdk.Client) error {
		delta, err := client.ToggleReaction(ctx, id, emoji)
		m.onClient(client, func() {
			delete(m.reacting, key)
			if err == nil {
				m.applyReaction(convID, *delta)
			}
		})
		return err
	})
}
func (m *AppModel) ToggleReactionSync(ctx context.Context, id, emoji string) error {
	return m.react(ctx, false, id, emoji)
}
func (m *AppModel) ToggleReactionAsync(id, emoji string) { _ = m.react(nil, true, id, emoji) }

func (m *AppModel) startConversation(group *groupDraft, peer string) {
	if m.creatingConversation || (group == nil && peer == "") || m.SelfUser == nil ||
		(group != nil && (m.newGroup.Peek() != group || group.id != "")) {
		return
	}
	self := m.SelfUser.ID
	var req protocol.CreateConversationRequest
	if group != nil {
		var err error
		req, err = m.groupRequest(group)
		if err != nil {
			group.problem.Set(err.Error())
			return
		}
		group.problem.Set("")
		group.busy.Set(true)
	}
	m.creatingConversation = true
	stage := m.computeStageKeyLocked()
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		var conv *protocol.ConversationDto
		var err error
		if group != nil {
			conv, err = client.CreateConversation(ctx, req)
		} else {
			conv, err = client.CreateDirectDM(ctx, peer, self)
		}
		m.onClient(client, func() {
			m.creatingConversation = false
			if group != nil {
				group.busy.Set(false)
			}
			if err != nil {
				if group != nil && m.newGroup.Peek() == group {
					group.problem.Set("建群失败：" + err.Error())
				} else {
					m.ShowToast("打开会话失败：" + err.Error())
				}
				return
			}
			if m.deletedConversations[conv.ID] {
				if group != nil && m.newGroup.Peek() == group {
					group.problem.Set("该群聊已解散")
				}
				return
			}
			if m.conversation(conv.ID) == nil {
				m.Conversations = append(m.Conversations, *conv)
				m.sortConversations()
			}
			m.noteConversationChange(conv.ID, conversationCreated)
			m.localStore.SaveConversations(m.Conversations)
			if m.newGroup.Peek() != group || (group == nil && stage != m.computeStageKeyLocked()) {
				m.bumpLocked()
				return
			}
			m.newGroup.Set(nil)
			m.SearchInput.Set("")
			m.SelectConversation(conv.ID)
		})
		return err
	})
}

func (m *AppModel) StartDirectDMAsync(peer string) { m.startConversation(nil, peer) }

func (m *AppModel) saveChannel(ctx context.Context, async bool) error {
	if m.channelReadOnly {
		return nil
	}
	name, avatar := strings.TrimSpace(m.ChannelNameInput.Peek()), strings.TrimSpace(m.ChannelAvatarInput.Peek())
	patch := protocol.ChannelPatchRequest{}
	if name != "" {
		patch.Name = &name
	}
	if avatar != "" && avatar != m.ActiveChannelAvatarURL() {
		patch.AvatarURL = &avatar
	}
	if patch.Name == nil && patch.AvatarURL == nil {
		return nil
	}
	return m.request(ctx, async, "更新频道资料", func(ctx context.Context, client *sdk.Client) error {
		res, err := client.PatchChannel(ctx, patch)
		if err == nil {
			m.onClient(client, func() {
				m.applyChannelUpdateLocked(res.Channel)
				m.saveStateLocked()
				m.StatusMessage = "频道资料已保存"
				m.bumpLocked()
			})
		}
		return err
	})
}
func (m *AppModel) SaveChannelProfileSync(ctx context.Context) error {
	return m.saveChannel(ctx, false)
}
func (m *AppModel) SaveChannelProfileAsync() { _ = m.saveChannel(nil, true) }

type inboxFilter struct {
	tab    int
	unread bool
}

var inboxCategories = [...]string{"all", "mentions", "replies", "tasks", "approvals"}
var inboxLabels = [...]string{"全部", "提及", "回复", "任务", "审批"}

func (f inboxFilter) category() string { return inboxCategories[f.tab] }

func (m *AppModel) changeInboxFilter(next inboxFilter) {
	if next == m.inboxFilter {
		return
	}
	m.inboxFilter = next
	m.InboxItems, m.inboxCursor, m.inboxErr = nil, "", ""
	m.inboxPaged, m.inboxChanged = false, false
	m.invalidateInbox()
	m.bumpLocked()
}

func (m *AppModel) applyInboxPage(res *sdk.InboxResponse, more, background bool) {
	m.InboxUnreadCount, m.inboxCounts = res.UnreadCount, res.CountsByCategory
	if background && m.inboxPaged {
		// Keep the user's continuation cursor and scroll position until explicit refresh.
		m.inboxChanged = true
		return
	}
	if more {
		seen := make(map[string]bool, len(m.InboxItems)+len(res.Items))
		for _, item := range m.InboxItems {
			seen[item.ItemID] = true
		}
		for _, item := range res.Items {
			if !seen[item.ItemID] {
				m.InboxItems = append(m.InboxItems, item)
				seen[item.ItemID] = true
			}
		}
		m.inboxPaged = true
	} else {
		m.InboxItems = res.Items
		m.inboxPaged, m.inboxChanged = false, false
	}
	m.inboxCursor, m.inboxErr = res.NextCursor, ""
}

// Coalesce events and filter changes racing an in-flight list or read request.
func (m *AppModel) invalidateInbox() {
	if m.inboxBusy {
		m.inboxRev++
		return
	}
	_ = m.fetchInbox(nil, true, "", true)
}

func (m *AppModel) fetchInbox(ctx context.Context, async bool, cursor string, background bool) error {
	if m.activeClient.ChannelID() == "" || m.inboxBusy {
		return nil
	}
	m.inboxRev++
	ticket, filter := m.inboxRev, m.inboxFilter
	m.inboxBusy = true
	m.inboxErr = ""
	m.bumpLocked()
	return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
		res, err := client.ListInbox(ctx, filter.category(), filter.unread, 50, cursor)
		m.onClient(client, func() {
			m.inboxBusy = false
			if filter == m.inboxFilter {
				if err != nil {
					m.inboxErr = "加载收件箱失败：" + err.Error()
				} else if ticket == m.inboxRev || cursor != "" {
					m.applyInboxPage(res, cursor != "", background)
				}
			}
			if ticket != m.inboxRev {
				m.invalidateInbox()
				return
			}
			m.bumpLocked()
		})
		return err
	})
}
func (m *AppModel) RefreshInboxSync(ctx context.Context) error {
	return m.fetchInbox(ctx, false, "", false)
}
func (m *AppModel) RefreshInboxAsync() { _ = m.fetchInbox(nil, true, "", false) }

func (m *AppModel) markInbox(ctx context.Context, async bool, id string) error {
	if m.inboxBusy || m.activeClient.ChannelID() == "" {
		return nil
	}
	m.inboxRev++
	ticket, filter := m.inboxRev, m.inboxFilter
	m.inboxBusy = true
	m.bumpLocked()
	return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
		var unread int
		var err error
		switch {
		case id != "":
			unread, err = client.MarkInboxRead(ctx, []string{id}, false)
		case filter.tab != 0:
			unread, err = client.MarkInboxCategoryRead(ctx, filter.category())
		default:
			unread, err = client.MarkInboxRead(ctx, nil, true)
		}
		m.onClient(client, func() {
			m.inboxBusy = false
			if filter == m.inboxFilter {
				m.inboxErr = ""
				if err != nil {
					m.inboxErr = "标记已读失败：" + err.Error()
				} else {
					for i := range m.InboxItems {
						item := &m.InboxItems[i]
						if !item.Read && (id == "" || item.ItemID == id) {
							item.Read = true
							if m.inboxCounts[item.Category] > 0 {
								m.inboxCounts[item.Category]--
							}
						}
					}
					if filter.unread {
						m.InboxItems = slices.DeleteFunc(m.InboxItems, func(i sdk.InboxItem) bool { return i.Read })
					}
					if id == "" {
						if filter.tab == 0 {
							clear(m.inboxCounts)
						} else {
							delete(m.inboxCounts, filter.category())
						}
						if filter.unread {
							m.inboxCursor = ""
						}
					}
					m.InboxUnreadCount = unread
				}
			}
			if ticket != m.inboxRev {
				m.invalidateInbox()
				return
			}
			m.bumpLocked()
		})
		return err
	})
}
func (m *AppModel) MarkAllInboxReadSync(ctx context.Context) error {
	return m.markInbox(ctx, false, "")
}
func (m *AppModel) MarkAllInboxReadAsync() { _ = m.markInbox(nil, true, "") }

func (m *AppModel) openInboxItem(item sdk.InboxItem) {
	switch {
	case item.WorkItemID != "":
		m.openBoardItem(item.WorkItemID)
	case item.ConversationID != "":
		m.locateMessage(item.ConversationID, item.MessageID, item.MessageSeq)
	default:
		m.ShowToast("请在 Web 收件箱查看此审批的完整详情")
	}
}

func (m *AppModel) DecideInlineApprovalAsync(id string, approve bool) {
	if m.channelReadOnly || id == "" || m.approvalBusy[id] || m.decisions[id] != "" {
		return
	}
	decision, label := protocol.ApprovalDecisionValueRejected, "已拒绝"
	if approve {
		decision, label = protocol.ApprovalDecisionValueApproved, "已批准"
	}
	m.approvalBusy[id] = true
	m.bumpLocked()
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		err := client.DecideApproval(ctx, id, decision, "")
		m.onClient(client, func() {
			delete(m.approvalBusy, id)
			var problem *sdk.APIError
			if errors.As(err, &problem) && problem.Code == "approval_already_decided" {
				label = "审批已处理"
			} else if err != nil {
				m.ShowToast(fmt.Sprintf("审批失败: %v", err))
				m.bumpLocked()
				return
			}
			m.decisions[id] = label
			m.ShowToast(label)
			m.invalidateInbox()
			m.bumpLocked()
		})
		return err
	})
}

func (m *AppModel) expireTyping(id, user string, until time.Time) {
	client := m.activeClient
	time.AfterFunc(time.Until(until), func() {
		m.onClient(client, func() {
			if users := m.TypingByConv[id]; users[user] == until {
				delete(users, user)
				if len(users) == 0 {
					delete(m.TypingByConv, id)
				}
				if m.ActiveConvID == id {
					m.bumpTimelineLocked()
				}
			}
		})
	})
}
