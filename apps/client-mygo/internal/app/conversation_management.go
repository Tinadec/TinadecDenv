package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func groupConversation(conv protocol.ConversationDto) bool {
	return conv.Kind == protocol.ConversationKindGroup || conv.Kind == protocol.ConversationKindAnnouncement
}

func (m *AppModel) openGroupMembers(id string) {
	conv := m.conversation(id)
	if conv == nil || !groupConversation(*conv) || m.SelfUser == nil {
		return
	}
	group := newGroupDraft()
	group.id = id
	group.title.Set(conv.Title)
	group.mode.Set("members")
	m.newGroup.Set(group)
	m.conversationOptions.Set("")
	m.loadGroupMembers(group)
}

// Keep a membership change received during a request, but coalesce bursts.
func (m *AppModel) onGroupResult(client *sdk.Client, g *groupDraft, apply func()) {
	m.onClient(client, func() {
		if m.newGroup.Peek() != g {
			return
		}
		g.busy.Set(false)
		apply()
		if g.refreshPending && m.newGroup.Peek() == g {
			g.refreshPending = false
			m.loadGroupMembers(g)
		}
	})
}

func (m *AppModel) loadGroupMembers(group *groupDraft) {
	if group.busy.Peek() {
		group.refreshPending = true
		return
	}
	group.busy.Set(true)
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		detail, err := client.GetConversationDetail(ctx, group.id)
		m.onGroupResult(client, group, func() {
			if err != nil {
				group.problem.Set("读取群成员失败：" + err.Error())
				return
			}
			if detail.Archived || !groupConversation(detail.ConversationDto) {
				m.newGroup.Set(nil)
				m.RefreshWorkspaceAsync()
				return
			}
			if current := m.conversation(group.id); current != nil && detail.UpdatedAt >= current.UpdatedAt {
				group.setProfile(detail.Title, detail.Topic)
			}
			group.setMembers(detail.Members, m.SelfUser.ID)
			m.reconcileGroupRole()
		})
		return err
	})
}

func (g *groupDraft) setMembers(members []sdk.ConversationMember, self string) {
	g.members = members
	if g.existing == nil {
		g.existing = make(map[string]bool, len(members))
	} else {
		clear(g.existing)
	}
	g.role = ""
	for _, member := range members {
		if member.Kind != protocol.PrincipalKindUser {
			continue
		}
		g.existing[member.ID] = true
		delete(g.selected, member.ID)
		if member.ID == self {
			g.role = member.Role
		}
	}
	g.count.Set(len(g.selected))
	g.rev.Set(g.rev.Peek() + 1)
}

func (m *AppModel) managesGroup(g *groupDraft) bool {
	return m.BaseRole != "guest" && (m.IsChannelAdmin() || g.role == "owner" || g.role == "admin")
}

func (g *groupDraft) setProfile(title, topic string) {
	// Merge live changes into untouched fields without replacing a draft.
	if g.mode.Peek() == "settings" {
		if g.editTitle.Peek() == g.title.Peek() {
			g.editTitle.Set(title)
		}
		if g.editTopic.Peek() == g.topic {
			g.editTopic.Set(topic)
		}
	}
	g.topic = topic
	g.title.Set(title)
}

func (g *groupDraft) editProfile() {
	g.editTitle = ui.NewSignal(g.title.Peek())
	g.editTopic = ui.NewSignal(g.topic)
	g.problem.Set("")
	g.mode.Set("settings")
}

func (m *AppModel) editingGroup(g *groupDraft) bool {
	return !m.channelReadOnly && m.newGroup.Peek() == g && g.mode.Peek() == "settings" && !g.busy.Peek() && m.managesGroup(g)
}

func (m *AppModel) finishGroupUpdate(g *groupDraft, updated *protocol.ConversationDto, err error) bool {
	if err != nil {
		g.problem.Set("保存失败：" + err.Error())
		return false
	}
	conv := m.conversation(g.id)
	if conv == nil || updated.UpdatedAt < conv.UpdatedAt {
		g.problem.Set("群资料已变更，请核对后再保存")
		return false
	}
	conv.Title, conv.AvatarURL, conv.UpdatedAt = updated.Title, updated.AvatarURL, updated.UpdatedAt
	g.setProfile(updated.Title, g.topic)
	m.noteConversationChange(g.id, conversationMetadata)
	m.localStore.SaveConversations(m.Conversations)
	m.bumpLocked()
	return true
}

func (m *AppModel) saveGroup(ctx context.Context, async bool, g *groupDraft) error {
	if !m.editingGroup(g) {
		return nil
	}
	title, topic := strings.TrimSpace(g.editTitle.Peek()), strings.TrimSpace(g.editTopic.Peek())
	if title == "" {
		g.problem.Set("请输入群聊名称")
		return nil
	}
	var patch sdk.ConversationPatch
	if title != g.title.Peek() {
		patch.Title = &title
	}
	if topic != g.topic {
		patch.Topic = &topic
	}
	if patch.Title == nil && patch.Topic == nil {
		g.problem.Set("")
		g.mode.Set("members")
		return nil
	}
	g.busy.Set(true)
	g.problem.Set("")
	return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
		updated, err := client.PatchConversation(ctx, g.id, patch)
		m.onGroupResult(client, g, func() {
			if m.finishGroupUpdate(g, updated, err) {
				if patch.Topic != nil {
					g.topic = topic
				}
				g.mode.Set("members")
			}
		})
		return err
	})
}

func (m *AppModel) submitInvitation(g *groupDraft) {
	if m.newGroup.Peek() != g || g.busy.Peek() || !m.managesGroup(g) || len(g.selected) == 0 {
		return
	}
	req, err := m.groupRequest(g)
	if err != nil {
		g.problem.Set(err.Error())
		return
	}
	g.problem.Set("")
	g.busy.Set(true)
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		members, err := client.AddConversationMembers(ctx, g.id, req.MemberRefs)
		m.onGroupResult(client, g, func() {
			if err != nil {
				g.problem.Set("邀请失败：" + err.Error())
				return
			}
			g.setMembers(members, m.SelfUser.ID)
			clear(g.selected)
			g.count.Set(0)
			g.filter.Set("")
			g.mode.Set("members")
		})
		return err
	})
}

func (m *AppModel) mayRemoveMember(g *groupDraft, member *sdk.ConversationMember) bool {
	return member != nil && member.Role != "owner" && member.Role != "guest" && m.managesGroup(g) &&
		(member.Kind != protocol.PrincipalKindUser || member.ID != m.SelfUser.ID)
}

func (g *groupDraft) removalTarget() *sdk.ConversationMember {
	for i := range g.members {
		member := &g.members[i]
		if member.Kind == g.removing.Kind && member.ID == g.removing.ID {
			return member
		}
	}
	return nil
}

func (m *AppModel) reconcileGroupRole() {
	g := m.newGroup.Peek()
	if g == nil || g.id == "" {
		return
	}
	switch g.mode.Peek() {
	case "members":
		return
	case "leave":
		if g.role != "" && g.role != "owner" {
			return
		}
	case "remove":
		if m.mayRemoveMember(g, g.removalTarget()) {
			return
		}
	default:
		if m.managesGroup(g) {
			return
		}
	}
	g.mode.Set("members")
	g.problem.Set("群成员或管理权限已变更，请重新选择")
}

func (m *AppModel) confirmGroupRemoval(g *groupDraft, mode string) {
	if m.channelReadOnly || m.newGroup.Peek() != g || g.mode.Peek() != mode || g.busy.Peek() || m.SelfUser == nil || m.conversation(g.id) == nil {
		return
	}
	target := g.removing
	switch mode {
	case "remove":
		if !m.mayRemoveMember(g, g.removalTarget()) {
			return
		}
	case "leave":
		if g.role == "" || g.role == "owner" {
			return
		}
		target = protocol.PrincipalRef{Kind: protocol.PrincipalKindUser, ID: m.SelfUser.ID}
	case "dissolve":
		if !m.managesGroup(g) {
			return
		}
	default:
		return
	}
	g.problem.Set("")
	g.busy.Set(true)
	_ = m.request(nil, true, "", func(ctx context.Context, client *sdk.Client) error {
		var err error
		if mode == "dissolve" {
			err = client.DissolveConversation(ctx, g.id)
		} else {
			err = client.RemoveConversationMember(ctx, g.id, target)
		}
		if err == nil && mode != "remove" {
			m.onClient(client, func() {
				// A push or snapshot may already have closed the dialog. Do not
				// apply an old leave receipt to a new membership in the same group.
				if mode == "dissolve" || m.newGroup.Peek() == g || m.conversation(g.id) == nil {
					m.removeConversation(g.id, mode == "dissolve", true)
				}
			})
			return nil
		}
		m.onGroupResult(client, g, func() {
			if err != nil {
				g.problem.Set("操作未确认：" + err.Error())
				return
			}
			g.mode.Set("members")
			g.setMembers(slices.DeleteFunc(g.members, func(member sdk.ConversationMember) bool {
				return member.Kind == target.Kind && member.ID == target.ID
			}), m.SelfUser.ID)
		})
		return err
	})
}

func memberLabel(member *sdk.ConversationMember) string {
	name := strings.TrimSpace(member.DisplayName)
	if name == "" {
		name = member.ID
	}
	if member.Handle != "" {
		name += "  @" + member.Handle
	}
	switch member.Kind {
	case protocol.PrincipalKindAgent:
		return name + " · Worker"
	case "companion":
		return name + " · 伙伴"
	}
	return name
}

func (m *AppModel) renderGroupSettings(c *ui.Context, t tinadecui.Tokens, g *groupDraft) {
	ui.Text("群资料").Style(style.FontSize(17), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
	ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
		ui.DynamicOn(m.SidebarRev.Get, func(int) {
			if conv := m.conversation(g.id); conv != nil {
				m.renderRealAvatar(c, t, m.ConversationAvatarURL(*conv), conv.Title, 40, false)
			}
		})
		tinadecui.ButtonWith(c, "更换群头像", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM,
			OnClick: func() { m.pickGroupAvatar(g) },
		}).Disabled(g.busy.Get)
	})
	ui.Text("群聊名称").Style(style.TextColor(t.TextSecondary))
	ui.TextInput(g.editTitle).ReadOnly(g.busy.Get).Label("编辑群名").Style(style.Width(style.Fill), style.Height(36))
	ui.Text("群公告").Style(style.TextColor(t.TextSecondary))
	save := func() { _ = m.saveGroup(nil, true, g) }
	ui.TextInput(g.editTopic).Placeholder("留空可清除公告").ReadOnly(g.busy.Get).OnSubmit(save).Label("编辑公告").
		Style(style.Width(style.Fill), style.Height(36))
	ui.Spacer()
	tinadecui.ButtonWith(c, "保存群名称与公告", tinadecui.ButtonOptions{Variant: tinadecui.ButtonPrimary, FullWidth: true, OnClick: save}).Disabled(g.busy.Get)
	tinadecui.ButtonWith(c, "返回", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, FullWidth: true, OnClick: func() {
		g.problem.Set("")
		g.mode.Set("members")
	}}).Disabled(g.busy.Get)
}

func (m *AppModel) renderGroupMembers(c *ui.Context, t tinadecui.Tokens, g *groupDraft, mode string) {
	ui.Dynamic(func() {
		g.rev.Get()
		m.SidebarRev.Get()
		busy := g.busy.Get()
		ui.Text(g.title.Get()).Style(style.TextColor(t.TextPrimary), style.FontWeight(style.Semibold), style.MaxLines(1))
		button := func(label string, action func()) {
			tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, FullWidth: true, Disabled: busy, OnClick: action})
		}
		switch mode {
		case "leave", "dissolve", "remove":
			label, warning := "确认退出", "退出群聊将清除本机该会话的草稿和待发消息。"
			switch mode {
			case "dissolve":
				label, warning = "确认解散", "此群聊将对所有人解散，无法撤销。"
			case "remove":
				target := g.removalTarget()
				if target == nil {
					return
				}
				label = "确认移除"
				warning = "将「" + memberLabel(target) + "」移出群聊？"
				ui.Text(target.ID).Style(style.TextColor(t.TextSecondary), style.MaxLines(1), style.FontSize(t.Type.Meta))
			}
			ui.Text(warning).Style(style.TextColor(t.Danger), style.FontSize(t.Type.Body), style.Width(style.Fill))
			if mode != "dissolve" {
				if conv := m.conversation(g.id); conv != nil && conv.Visibility == protocol.ConversationVisibilityMembers {
					ui.Text("全频道可见范围不变，频道成员仍可查看此群。").Style(style.Width(style.Fill), style.TextColor(t.TextSecondary), style.FontSize(t.Type.Body))
				}
			}
			ui.Spacer()
			tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{Variant: tinadecui.ButtonDanger, FullWidth: true, Disabled: busy, OnClick: func() { m.confirmGroupRemoval(g, mode) }})
			button("返回", func() { g.problem.Set(""); g.mode.Set("members") })
		default:
			if g.members != nil {
				if g.topic != "" {
					ui.Text("群公告："+g.topic).Style(style.Width(style.Fill), style.TextColor(t.TextSecondary), style.MaxLines(2))
				}
				ui.Text(fmt.Sprintf("群成员 (%d)", len(g.members))).Style(style.TextColor(t.TextSecondary))
				ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
					for i := range g.members {
						member := &g.members[i]
						name := memberLabel(member)
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Padding(4, 0)).Children(func() {
							ui.Text(name).Style(style.Grow(1), style.MinWidth(0), style.TextColor(t.TextPrimary), style.FontSize(t.Type.Body), style.MaxLines(1))
							if member.Role == "owner" {
								ui.Text("群主").Style(style.TextColor(t.TextSecondary), style.FontSize(t.Type.Meta))
							} else if member.Role == "admin" {
								ui.Text("管理员").Style(style.TextColor(t.TextSecondary), style.FontSize(t.Type.Meta))
							} else if member.Role == "guest" {
								ui.Text("访客").Style(style.TextColor(t.TextSecondary), style.FontSize(t.Type.Meta))
							}
							if !m.channelReadOnly && m.mayRemoveMember(g, member) {
								ref := protocol.PrincipalRef{Kind: member.Kind, ID: member.ID}
								tinadecui.ButtonWith(c, "移除", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, Size: tinadecui.SizeSM, Disabled: busy, OnClick: func() {
									g.removing = ref
									g.problem.Set("")
									g.mode.Set("remove")
								}}).Label("移除 " + name)
							}
						})
					}
				})
				if !m.channelReadOnly && m.managesGroup(g) {
					button("邀请成员", func() { g.mode.Set("invite") })
					button("编辑群资料", g.editProfile)
					button("解散群聊", func() { g.mode.Set("dissolve") })
				}
				if !m.channelReadOnly && g.role != "" && g.role != "owner" {
					button("退出群聊", func() { g.mode.Set("leave") })
				}
			} else if busy {
				ui.Text("正在读取群成员…").Style(style.TextColor(t.TextSecondary))
			}
			button("刷新成员列表", func() { g.problem.Set(""); m.loadGroupMembers(g) })
			button("完成", func() { m.newGroup.Set(nil) })
		}
	})
}
