package app

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

type groupDraft struct {
	title, filter, problem *ui.Signal[string]
	channelWide, busy      *ui.Signal[bool]
	topic                  string
	editTitle, editTopic   *ui.Signal[string]
	selected               map[string]bool
	count                  *ui.Signal[int]
	id, role               string
	mode                   *ui.Signal[string]
	rev                    *ui.Signal[int]
	members                []sdk.ConversationMember
	existing               map[string]bool
	removing               protocol.PrincipalRef
	refreshPending         bool
}

func (m *AppModel) openGroup() {
	if m.channelReadOnly {
		return
	}
	if m.activeClient.ChannelID() == "" {
		m.ShowToast("请先选择频道")
		return
	}
	if m.BaseRole == "guest" {
		m.ShowToast("访客不能创建群聊")
		return
	}
	if m.creatingConversation {
		m.ShowToast("正在打开会话，请稍候")
		return
	}
	m.newGroup.Set(newGroupDraft())
}

func newGroupDraft() *groupDraft {
	return &groupDraft{
		title: ui.NewSignal(""), filter: ui.NewSignal(""), problem: ui.NewSignal(""),
		channelWide: ui.NewSignal(false), busy: ui.NewSignal(false),
		selected: make(map[string]bool), count: ui.NewSignal(0),
		mode: ui.NewSignal("create"), rev: ui.NewSignal(0),
	}
}

func (m *AppModel) canInvite(group *groupDraft, member sdk.DirectoryMember) bool {
	return member.UserID != "" && m.SelfUser != nil && member.UserID != m.SelfUser.ID &&
		member.ChannelID == m.activeClient.ChannelID() && (member.Status == "" || member.Status == "active") &&
		member.BaseRole != "guest" && !group.existing[member.UserID]
}

func (m *AppModel) groupRequest(group *groupDraft) (protocol.CreateConversationRequest, error) {
	visibility := protocol.ConversationVisibilityPrivate
	req := protocol.CreateConversationRequest{Kind: protocol.ConversationKindGroup, Title: strings.TrimSpace(group.title.Peek()), Visibility: &visibility}
	if m.channelReadOnly {
		return req, errors.New(readonlyNotice)
	}
	if m.BaseRole == "guest" || m.activeClient.ChannelID() == "" {
		return req, errors.New("当前频道身份无权管理群聊")
	}
	if req.Title == "" {
		return req, errors.New("请输入群聊名称")
	}
	if group.channelWide.Peek() {
		visibility = protocol.ConversationVisibilityMembers
		return req, nil
	}
	for _, member := range m.Members {
		if group.selected[member.UserID] && m.canInvite(group, member) {
			req.MemberRefs = append(req.MemberRefs, protocol.PrincipalRef{Kind: protocol.PrincipalKindUser, ID: member.UserID})
		}
	}
	if len(req.MemberRefs) != len(group.selected) {
		return req, errors.New("已选成员有变动，请清空后重新选择")
	}
	return req, nil
}

// A list fetched before a write may arrive after it. Retain only the affected
// fields until the next authoritative fetch, without discarding unrelated data.
type conversationChange uint8

const (
	conversationPin conversationChange = 1 << iota
	conversationNotifications
	conversationMetadata
	conversationCreated
	conversationHidden
)

func (m *AppModel) noteConversationChange(id string, change conversationChange) {
	if m.listEdits == nil {
		m.listEdits = make(map[string]conversationChange)
	}
	m.listEdits[id] |= change
}

func notificationLevel(conv protocol.ConversationDto) string {
	if conv.Muted || (conv.NotificationPref != nil && *conv.NotificationPref == "muted") {
		return "muted"
	}
	if conv.NotificationPref != nil && *conv.NotificationPref == "mentions" {
		return "mentions"
	}
	return "all"
}

type preferenceRequest struct {
	ticket    uint64
	field     conversationChange
	signalled bool
}

func (m *AppModel) applyPreference(id string, change conversationChange, pin bool, level string) {
	current := m.conversation(id)
	if current == nil || sdk.IsGlobalDMID(id) {
		return
	}
	if pending, ok := m.preferenceBusy[id]; ok && pending.field == change {
		pending.signalled = true
		m.preferenceBusy[id] = pending
	}
	if change == conversationPin {
		current.Pinned = pin
		m.sortConversations()
	} else {
		current.NotificationPref, current.Muted = &level, level == "muted"
		if current.Muted {
			current.MentionUnread = 0
		}
		m.invalidateInbox()
	}
	m.noteConversationChange(id, change)
	m.localStore.SaveConversations(m.Conversations)
	m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
}

func (m *AppModel) updatePreference(id string, change conversationChange, level string) {
	conv := m.conversation(id)
	if _, busy := m.preferenceBusy[id]; conv == nil || sdk.IsGlobalDMID(id) || busy {
		return
	}
	if change == conversationNotifications && notificationLevel(*conv) == level {
		return
	}
	pin := !conv.Pinned
	m.conversationRequest++
	ticket := m.conversationRequest
	m.preferenceBusy[id] = preferenceRequest{ticket: ticket, field: change}
	m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		var err error
		if change == conversationPin {
			err = client.SetConversationPinned(ctx, id, pin)
		} else {
			err = client.SetConversationNotificationPref(ctx, id, level)
		}
		m.onClient(client, func() {
			pending := m.preferenceBusy[id]
			if pending.ticket != ticket {
				return
			}
			delete(m.preferenceBusy, id)
			current := m.conversation(id)
			if current == nil {
				return
			}
			if err != nil {
				m.ShowToast("保存会话偏好失败：" + err.Error())
				m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
				return
			}
			if pending.signalled {
				// The same account can write on another device before this HTTP response.
				if (change == conversationPin && current.Pinned != pin) || (change == conversationNotifications && notificationLevel(*current) != level) {
					m.RefreshWorkspaceAsync()
				}
				m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
				return
			}
			m.applyPreference(id, change, pin, level)
		})
		return err
	})
}

func (m *AppModel) clearConversationSession(id string) {
	m.pauseFileTransfers(id)
	if d := m.review.Peek(); d != nil && d.item.ConversationID == id {
		m.closeReview()
	}
	if g := m.newGroup.Peek(); g != nil && g.id == id {
		g.busy.Set(false)
		m.newGroup.Set(nil)
	}
	delete(m.preferenceBusy, id)
	delete(m.queuedReads, id)
	delete(m.TypingByConv, id)
	if m.conversationOptions.Peek() == id {
		m.conversationOptions.Set("")
	}
	if search := m.msgSearch; search != nil {
		search.results = slices.DeleteFunc(search.results, func(hit protocol.MessageDto) bool {
			if hit.ConversationID != id {
				return false
			}
			delete(search.snippets, hit.ID)
			return true
		})
	}
}

// Only dissolution is permanent. A later authorized list may restore an archived
// conversation or a group we have rejoined.
func (m *AppModel) removeConversation(id string, deleted, purge bool) {
	if id == "" || sdk.IsGlobalDMID(id) || m.deletedConversations[id] {
		return
	}
	if deleted {
		if m.deletedConversations == nil {
			m.deletedConversations = make(map[string]bool)
		}
		m.deletedConversations[id] = true
	}
	delete(m.listEdits, id)
	m.noteConversationChange(id, conversationHidden)
	m.clearConversationSession(id)
	m.Conversations = slices.DeleteFunc(m.Conversations, func(c protocol.ConversationDto) bool { return c.ID == id })
	active := m.ActiveConvID == id
	var root string
	if active {
		if !purge {
			m.saveDraft()
			m.saveThreadDraft()
		}
		if m.ActiveThreadRoot != nil {
			root = m.ActiveThreadRoot.ID
			m.ActiveThreadRoot = nil
		}
		m.resetConversation()
		m.MobileInChat = false
		m.CloseLightbox()
		m.ShellState.CloseInspector()
		if len(m.Conversations) != 0 {
			m.loadConversation(m.Conversations[0].ID)
		}
		m.saveStateLocked()
	}
	if purge {
		if err := m.localStore.ForgetConversation(id, root); err != nil {
			m.ShowToast("无法清理群聊的本地缓存")
		}
	} else {
		m.localStore.SaveConversations(m.Conversations)
	}
	m.bumpLocked()
	if active && !m.MobileMode && m.ActiveConvID != "" && m.ShellState.ActiveSection == "messages" {
		m.RefreshActiveMessagesAsync()
	}
}

func (m *AppModel) markConversationRead(id string) {
	conv := m.conversation(id)
	if conv == nil || conv.LastSeq <= conv.ReadSeq {
		return
	}
	m.queueRead(id, conv.LastSeq)
	pending := m.queuedReads[id]
	pending.manual = conv.LastSeq
	m.queuedReads[id] = pending
	m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
}
