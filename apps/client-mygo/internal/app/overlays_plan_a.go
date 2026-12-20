package app

import (
	"strings"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// renderOverlaysPlanA mounts global Slack/Feishu/QQNT overlays once at the window root:
//   - Ctrl+K / Cmd+K Quick Switcher Dialog (fuzzy-search channels, conversations, members, agents, tasks)
//   - Immersive Image Lightbox Dialog
//   - Floating Toast Pill
func (m *AppModel) renderOverlaysPlanA(c *ui.Context, t tinadecui.Tokens) {
	// 1. Slack-style Ctrl+K Quick Switcher Dialog
	ui.Dialog(m.QuickSwitcherOpen, func(panel ui.Element) {
		panel.Style(
			style.Width(520),
			style.MaxWidth(560),
			style.Padding(tinadecui.Space(4)),
			style.Gap(tinadecui.Space(3)),
			style.Radius(tinadecui.RadiusCard),
			style.Background(t.Panel),
			style.BorderWidth(1),
			style.BorderColor(t.BorderDefault),
		)

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
			ui.Text("快速跳转").Style(
				style.FontSize(14),
				style.FontWeight(style.Semibold),
				style.TextColor(t.TextPrimary),
			)
			ui.Spacer()
			tinadecui.Badge(c, "Esc 关闭", tinadecui.ToneNeutral)
		})

		ui.TextInput(m.QuickSwitcherQuery).
			Placeholder("搜索会话、频道、成员、AI 伙伴或看板任务…").
			Style(style.Width(style.Fill), style.Height(36))

		ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(340)).Children(func() {
			ui.DynamicOn(m.QuickSwitcherQuery.Get, func(rawQ string) {
				q := strings.ToLower(strings.TrimSpace(rawQ))
				ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(1))).Children(func() {
					shown := 0

					// Conversations
					for _, conv := range m.Conversations {
						conv := conv
						if q != "" && !strings.Contains(strings.ToLower(conv.Title), q) {
							continue
						}
						shown++
						m.renderQuickSwitchRow(c, t, "会话", conv.Title, "", func() {
							m.QuickSwitcherOpen.Set(false)
							m.SelectConversation(conv.ID)
						})
						if shown >= 8 {
							break
						}
					}

					// Joined Channels
					for _, ch := range m.JoinedChannels {
						ch := ch
						if q != "" && !strings.Contains(strings.ToLower(ch.Name), q) {
							continue
						}
						shown++
						badge := "官方云"
						if ch.HostMode == "selfhost" {
							badge = "自部署"
						}
						m.renderQuickSwitchRow(c, t, "频道", ch.Name, badge, func() {
							m.QuickSwitcherOpen.Set(false)
							m.SwitchChannelEntry(ch)
						})
					}

					// Members & Direct DM
					for _, mem := range m.Members {
						mem := mem
						name := mem.DisplayName
						if name == "" {
							name = mem.Handle
						}
						if q != "" && !strings.Contains(strings.ToLower(name+" "+mem.Handle), q) {
							continue
						}
						shown++
						m.renderQuickSwitchRow(c, t, "私聊", name, "@"+mem.Handle, func() {
							m.QuickSwitcherOpen.Set(false)
							m.StartDirectDMAsync(mem.UserID)
						})
						if shown >= 16 {
							break
						}
					}

					// Work Items
					for _, item := range m.WorkItems {
						item := item
						if q != "" && !strings.Contains(strings.ToLower(item.Title), q) {
							continue
						}
						shown++
						m.renderQuickSwitchRow(c, t, "任务", item.Title, string(item.Status), func() {
							m.QuickSwitcherOpen.Set(false)
							m.ShellState.SelectSection("board")
							m.StageMode = "board"
							m.bumpLocked()
						})
						if shown >= 22 {
							break
						}
					}

					if shown == 0 {
						ui.Text("未找到匹配的会话、频道或任务").Style(
							style.FontSize(12.5),
							style.TextColor(t.TextMuted),
							style.Padding(tinadecui.Space(4), 0),
						)
					}
				})
			})
		})
	})

	// 2. Immersive Image Lightbox Dialog
	ui.DialogFor(m.LightboxURL, func(url string, panel ui.Element) {
		panel.Style(
			style.Padding(tinadecui.Space(3)),
			style.Gap(tinadecui.Space(2)),
			style.Radius(tinadecui.RadiusCard),
			style.Background(t.Panel),
			style.BorderWidth(1),
			style.BorderColor(t.BorderDefault),
			style.MaxWidth(920),
		)
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
			title := m.LightboxTitle.Peek()
			if title == "" {
				title = "图片预览"
			}
			ui.Text(title).Style(
				style.FontSize(13),
				style.FontWeight(style.Semibold),
				style.TextColor(t.TextPrimary),
				style.Grow(1),
				style.MaxLines(1),
			)
			tinadecui.ButtonWith(c, "关闭 (Esc)", tinadecui.ButtonOptions{
				Variant: tinadecui.ButtonGhost,
				Size:    tinadecui.SizeSM,
				OnClick: m.CloseLightbox,
			})
		})
		ui.DynamicOn(m.MediaRev.Get, func(int) {
			if bmp := m.GetOrFetchBitmap(url); bmp != nil {
				ui.Image(bmp).
					Fit(ui.Contain).
					Style(style.Width(760), style.Height(520), style.Radius(tinadecui.RadiusControl))
				return
			}
			ui.Text("正在加载原图…").Style(style.FontSize(12.5), style.TextColor(t.TextMuted), style.Padding(tinadecui.Space(6)))
		})
	})

	// 3. Floating Toast Pill
	ui.Show(func() bool { return m.ToastText.Get() != "" }, func() {
		ui.Overlay(func() {
			ui.Row().Style(
				style.Position(style.Absolute),
				style.Bottom(24),
				style.Left(0),
				style.Right(0),
				style.Justify(style.Center),
			).Children(func() {
				ui.Box().Style(
					style.Padding(8, 16),
					style.Radius(tinadecui.RadiusPill),
					style.Background(t.TextPrimary),
					style.Shadow(style.BoxShadow{Y: 6, Blur: 18, Color: style.RGBA(0, 0, 0, 0.22)}),
				).Children(func() {
					ui.Text(m.ToastText.Get()).Style(
						style.FontSize(12),
						style.FontWeight(style.Medium),
						style.TextColor(t.Canvas),
					)
				})
			})
		})
	})
}

func (m *AppModel) renderQuickSwitchRow(c *ui.Context, t tinadecui.Tokens, kind, title, meta string, onPick func()) {
	ui.Row().
		Style(
			style.Width(style.Fill),
			style.Padding(7, 10),
			style.Gap(tinadecui.Space(2)),
			style.Align(style.Center),
			style.Radius(tinadecui.RadiusControl),
			style.Background(t.Canvas),
			style.Cursor(style.CursorPointer),
		).
		Role(ui.RoleButton).
		Focusable().
		OnClick(onPick).
		Children(func() {
			tinadecui.Badge(c, kind, tinadecui.ToneNeutral)
			ui.Text(title).Style(
				style.FontSize(13),
				style.FontWeight(style.Medium),
				style.TextColor(t.TextPrimary),
				style.Grow(1),
				style.MaxLines(1),
			)
			if meta != "" {
				ui.Text(meta).Style(
					style.FontSize(11),
					style.TextColor(t.TextMuted),
				)
			}
		})
}
