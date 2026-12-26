package app

import (
	"fmt"
	"strings"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/sdk"
)

func (m *AppModel) renderConversationDialogs(c *ui.Context, t tinadecui.Tokens) {
	ui.Watch(m.newGroup.Get, func(current, prev *groupDraft) {
		if current == nil && prev != nil && prev.busy.Peek() {
			m.newGroup.Set(prev)
		}
	})
	ui.DialogFor(m.newGroup, func(group *groupDraft, panel ui.Element) {
		panel.Style(style.Width(style.Fill), style.MinWidth(0), style.MaxWidth(440), style.MaxHeight(530), style.Height(style.Fill),
			style.Padding(16), style.Gap(10), style.Background(t.Panel), style.Radius(tinadecui.RadiusIsland))
		ui.DynamicOn(group.problem.Get, func(problem string) {
			if problem != "" {
				ui.Text(problem).Style(style.TextColor(t.Danger), style.MaxLines(2), style.FontSize(t.Type.Meta))
			}
		})
		ui.DynamicOn(func() string {
			if m.watchChannelReadOnly() {
				if group.id == "" {
					return "readonly"
				}
				return "members"
			}
			return group.mode.Get()
		}, func(mode string) {
			switch mode {
			case "readonly":
				ui.Text(readonlyNotice).Style(style.TextColor(t.TextSecondary))
				tinadecui.ButtonWith(c, "取消", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, OnClick: func() { m.newGroup.Set(nil) }}).Disabled(group.busy.Get)
			case "settings":
				m.renderGroupSettings(c, t, group)
			case "members", "leave", "dissolve", "remove":
				m.renderGroupMembers(c, t, group, mode)
			default:
				m.renderGroupPicker(c, t, group)
			}
		})
	})
	m.renderConversationOptions(c, t)
}

func (m *AppModel) renderGroupPicker(c *ui.Context, t tinadecui.Tokens, group *groupDraft) {
	if group.id == "" {
		ui.Text("新建群聊").Style(style.FontSize(17), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
		ui.TextInput(group.title).Placeholder("群聊名称").ReadOnly(group.busy.Get).
			OnSubmit(func() { m.startConversation(group, "") }).Label("群聊名称").AutoFocus().Style(style.Width(style.Fill), style.Height(36))
		selected := 0
		if group.channelWide.Peek() {
			selected = 1
		}
		tinadecui.SegmentedTabsControlled(c, selected, []string{"仅邀请", "全频道"}, func(idx int) {
			group.channelWide.Set(idx == 1)
			group.problem.Set("")
		}).Disabled(group.busy.Get)
	} else {
		ui.Text("邀请加入 "+group.title.Peek()).Style(style.FontSize(17), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary), style.MaxLines(1))
	}
	ui.DynamicOn(group.channelWide.Get, func(wide bool) {
		if wide {
			ui.Text("频道内所有非访客成员都能查看群聊和消息。").Style(style.TextColor(t.TextSecondary), style.FontSize(t.Type.Body))
			ui.Spacer()
			return
		}
		if group.id == "" {
			ui.Text("你、受邀成员及频道管理员可见").Style(style.TextColor(t.TextSecondary), style.FontSize(t.Type.Meta))
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.TextInput(group.filter).Placeholder("搜索姓名或 @用户名").Label("搜索群成员").Style(style.Grow(1), style.MinWidth(0), style.Height(32))
			tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新群成员", m.RefreshWorkspaceAsync)
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				m.SidebarRev.Get()
				group.count.Get()
				group.rev.Get()
				q := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(group.filter.Get())), "@")
				shown := 0
				for _, member := range m.Members {
					if !m.canInvite(group, member) || (q != "" && !strings.Contains(strings.ToLower(member.DisplayName+" "+member.Handle), q)) {
						continue
					}
					shown++
					m.renderInviteRow(c, t, group, member)
				}
				if shown == 0 {
					ui.Text("没有匹配的可邀请成员").Style(style.TextColor(t.TextMuted), style.Padding(10), style.FontSize(t.Type.Body))
				}
			})
		})
	})

	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Dynamic(func() {
			if n := group.count.Get(); n > 0 && !group.channelWide.Get() {
				m.renderMiniMsgAction(c, t, fmt.Sprintf("清空 (%d)", n), func() {
					if group.busy.Peek() {
						return
					}
					clear(group.selected)
					group.count.Set(0)
					group.problem.Set("")
				})
			}
		})
		ui.Spacer()
		tinadecui.ButtonWith(c, "取消", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, Size: tinadecui.SizeSM, OnClick: func() {
			if !group.busy.Peek() {
				m.newGroup.Set(nil)
			}
		}}).Disabled(group.busy.Get)
		ui.Dynamic(func() {
			label := "创建群聊"
			disabled := strings.TrimSpace(group.title.Get()) == ""
			if group.id != "" {
				label, disabled = "确认邀请", group.count.Get() == 0
			}
			tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{Variant: tinadecui.ButtonPrimary, Size: tinadecui.SizeSM, Disabled: disabled || group.busy.Get(), OnClick: func() {
				if group.id != "" {
					m.submitInvitation(group)
				} else {
					m.startConversation(group, "")
				}
			}})
		})
	})
}

func (m *AppModel) renderConversationOptions(c *ui.Context, t tinadecui.Tokens) {
	ui.DialogFor(m.conversationOptions, func(id string, panel ui.Element) {
		panel.Style(style.Width(style.Fill), style.MinWidth(0), style.MaxWidth(370), style.Padding(16), style.Gap(12), style.Background(t.Panel))
		ui.DynamicOn(m.SidebarRev.Get, func(int) {
			conv := m.conversation(id)
			if conv == nil {
				return
			}
			ui.Text(conv.Title).Style(style.FontSize(16), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary), style.MaxLines(1))
			unread := ConversationUnreadCount(*conv)
			readLabel := "已全部读完"
			if unread > 0 {
				readLabel = fmt.Sprintf("标为已读 (%d)", unread)
			}
			tinadecui.ButtonWith(c, readLabel, tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, FullWidth: true,
				Disabled: unread == 0 || m.queuedReads[id].manual != 0, OnClick: func() { m.markConversationRead(id) }})
			if !sdk.IsGlobalDMID(id) {
				pin := "置顶会话"
				if conv.Pinned {
					pin = "取消置顶"
				}
				_, busy := m.preferenceBusy[id]
				tinadecui.ButtonWith(c, pin, tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, FullWidth: true, Disabled: busy,
					OnClick: func() { m.updatePreference(id, conversationPin, "") }})
				ui.Text("消息通知").Style(style.TextColor(t.TextSecondary), style.FontSize(t.Type.Meta))
				ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					for _, item := range []struct{ value, label string }{{"all", "全部"}, {"mentions", "仅提及"}, {"muted", "免打扰"}} {
						variant := tinadecui.ButtonOutline
						if notificationLevel(*conv) == item.value {
							variant = tinadecui.ButtonPrimary
						}
						tinadecui.ButtonWith(c, item.label, tinadecui.ButtonOptions{Variant: variant, Size: tinadecui.SizeSM, Disabled: busy,
							OnClick: func() { m.updatePreference(id, conversationNotifications, item.value) }}).Style(style.Grow(1))
					}
				})
				if groupConversation(*conv) {
					tinadecui.ButtonWith(c, "群成员与管理", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, FullWidth: true, OnClick: func() { m.openGroupMembers(id) }})
				}
			}
		})
		tinadecui.ButtonWith(c, "完成", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, FullWidth: true, OnClick: func() { m.conversationOptions.Set("") }})
	})
}

func (m *AppModel) renderInviteRow(c *ui.Context, t tinadecui.Tokens, group *groupDraft, member sdk.DirectoryMember) {
	id, name := member.UserID, member.DisplayName
	if name == "" {
		name = member.Handle
	}
	selected := group.selected[id]
	bg := style.Transparent
	if selected {
		bg = t.Selected
	}
	ui.Row().Key(id).Role(ui.RoleButton).Label("邀请 "+name).Focusable().Disabled(group.busy.Get).
		Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Padding(7, 8), style.Radius(8), style.Background(bg), style.Hover(style.Background(t.Hover)), style.Cursor(style.CursorPointer)).
		OnClick(func() {
			if group.selected[id] {
				delete(group.selected, id)
			} else {
				group.selected[id] = true
			}
			group.count.Set(len(group.selected))
			group.problem.Set("")
		}).Children(func() {
		m.renderRealAvatar(c, t, member.AvatarURL, name, 30, true)
		ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
			ui.Text(name).Style(style.FontSize(t.Type.Body), style.TextColor(t.TextPrimary), style.MaxLines(1))
			ui.Text("@"+member.Handle).Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextMuted), style.MaxLines(1))
		})
		if selected {
			ui.Icon(tinadecui.IconCheck).Style(style.Size(16), style.TextColor(t.TextPrimary))
		}
	})
}
