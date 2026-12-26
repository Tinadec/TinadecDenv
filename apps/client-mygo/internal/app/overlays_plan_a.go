package app

import (
	"strings"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// renderOverlaysPlanA mounts global animated Tinadec Floating Island overlays:
//   - Ctrl+K / Cmd+K Quick Switcher Floating Island Dialog (SpringSnappy enter/exit)
//   - Apple-style tinadecui.LightboxOverlay (dimmed backdrop fade + spring scale/fade)
//   - Floating Island Toast Pill (SpringSnappy enter/exit)
func (m *AppModel) renderOverlaysPlanA(c *ui.Context, t tinadecui.Tokens) {
	// 1. Slack-style Ctrl+K Quick Switcher Floating Island Dialog
	ui.Dialog(m.QuickSwitcherOpen, func(panel ui.Element) {
		panel.Style(
			style.Width(style.Fill),
			style.MinWidth(0),
			style.MaxWidth(536),
			style.MaxHeight(style.Fill),
			style.Padding(tinadecui.Space(4)),
			style.Gap(tinadecui.Space(3)),
			style.Radius(tinadecui.RadiusIsland),
			style.Background(t.Panel),
			style.Shadow(
				style.BoxShadow{X: 0, Y: 14, Blur: 36, Color: style.RGBA(0, 0, 0, 0.22)},
				style.BoxShadow{X: 0, Y: 2, Blur: 8, Color: style.RGBA(0, 0, 0, 0.08)},
			),
			style.Enter(style.Opacity(0), style.Y(14), style.Scale(0.96)),
			style.Exit(style.Opacity(0), style.Y(6), style.Scale(0.98)),
			ui.Animate(&ui.Transition{
				Animation: tinadecui.SpringSnappy,
				Opacity:   true,
				Pose:      true,
			}),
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
				ui.Column().Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
					shown := 0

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

					for _, mem := range m.Members {
						if m.SelfUser != nil && mem.UserID == m.SelfUser.ID {
							continue
						}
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

					for _, item := range m.WorkItems {
						item := item
						if q != "" && !strings.Contains(strings.ToLower(item.Title), q) {
							continue
						}
						shown++
						m.renderQuickSwitchRow(c, t, "任务", item.Title, string(item.Status), func() {
							m.QuickSwitcherOpen.Set(false)
							m.openBoardItem(item.ID)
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

	// 2. Authentic Apple-style TinadecUI LightboxOverlay (dimmed backdrop fade + spring scale/fade)
	ui.DynamicOn(m.LightboxURL.Get, func(url string) {
		if strings.TrimSpace(url) == "" {
			return
		}
		ui.DynamicOn(m.MediaRev.Get, func(int) {
			bmp := m.GetOrFetchBitmap(url)
			title := m.LightboxTitle.Peek()
			if title == "" {
				title = "图片预览"
			}
			tinadecui.LightboxOverlay(c, tinadecui.LightboxOverlayProps{
				Open: true,
				Items: []tinadecui.ScreenshotItem{
					{
						ID:       url,
						Image:    bmp,
						Title:    title,
						Fallback: t.Panel,
					},
				},
				Index:   0,
				OnClose: m.CloseLightbox,
			})
		})
	})

	// 3. Spring-Animated Floating Toast Pill
	ui.Show(func() bool { return m.ToastText.Get() != "" }, func() {
		ui.Overlay(func() {
			ui.Row().Style(
				style.Position(style.Absolute),
				style.Bottom(26),
				style.Left(0),
				style.Right(0),
				style.Justify(style.Center),
			).Children(func() {
				ui.Box().Style(
					style.Padding(8, 16),
					style.Radius(tinadecui.RadiusPill),
					style.Background(t.TextPrimary),
					style.Shadow(style.BoxShadow{Y: 8, Blur: 22, Color: style.RGBA(0, 0, 0, 0.24)}),
					style.Enter(style.Opacity(0), style.Y(14), style.Scale(0.94)),
					style.Exit(style.Opacity(0), style.Y(8), style.Scale(0.96)),
					ui.Animate(&ui.Transition{
						Animation: tinadecui.SpringSnappy,
						Opacity:   true,
						Pose:      true,
					}),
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
			style.Padding(8, 10),
			style.Gap(tinadecui.Space(2)),
			style.Align(style.Center),
			style.Radius(tinadecui.RadiusControlMD),
			style.Background(style.Transparent),
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(t.Hover), style.Y(-1)),
			style.Pressed(style.Scale(0.985)),
			ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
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
