package app

import (
	"fmt"
	"runtime"
	"strings"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// Render mounts the entire reactive TinadecDenv Native UI inside a MyGo ui.View,
// wrapped in our custom frameless in-window titlebar & monochrome window controls.
func (m *AppModel) Render() {
	c := ui.Current()
	// Global Slack/Feishu/Discord keyboard shortcuts (mounted once at root).
	openQuickSwitch := func() {
		if !m.Authenticated {
			return
		}
		m.QuickSwitcherQuery.Set("")
		m.QuickSwitcherOpen.Set(!m.QuickSwitcherOpen.Peek())
	}
	toggleSearch := func() {
		if !m.Authenticated {
			return
		}
		m.SearchOpen = !m.SearchOpen
		m.bumpLocked()
	}
	ui.Shortcut(ui.Cmd, ui.KeyK, openQuickSwitch)
	ui.Shortcut(ui.Ctrl, ui.KeyK, openQuickSwitch)
	ui.Shortcut(ui.Cmd, ui.KeyF, toggleSearch)
	ui.Shortcut(ui.Ctrl, ui.KeyF, toggleSearch)

	// Key ONLY on ShellKeySig (Authenticated | MobileMode | ThemeMode) so tinadecui.Shell,
	// NavRail Match capsules, SpringPanel sidebar/inspector slides, and Composer focus NEVER tear down!
	ui.DynamicOn(m.ShellKeySig.Get, func(string) {
		tokens := tinadecui.TokensFor(m.ThemeMode, tinadecui.AccentZinc)
		tinadecui.ApplyTheme(c, tokens)

		ui.Column().Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Background(tokens.Canvas),
			ui.Animate(&tinadecui.MotionColors),
		).Children(func() {
			// Custom frameless in-window TitleBar on desktop (never OS native chrome)
			if runtime.GOOS != "ios" && runtime.GOOS != "android" {
				m.renderCustomWindowTitleBar(c, tokens)
			}

			ui.Column().Style(
				style.Width(style.Fill),
				style.Grow(1),
				style.MinHeight(0),
			).Children(func() {
				if !m.Authenticated {
					ui.DynamicOn(m.Rev.Get, func(int) {
						m.renderOfficialLanding(c, tokens)
					})
					return
				}
				if m.MobileMode {
					ui.DynamicOn(m.Rev.Get, func(int) {
						m.renderMobileShell(c, tokens)
					})
					return
				}
				m.renderDesktopShell(c, tokens)
			})
		})

		// Global Animated Overlays (Ctrl+K Quick Switcher, Apple-style Lightbox, Floating Toast)
		m.renderOverlaysPlanA(c, tokens)
	})
}

// renderBrandMark draws the official Tinadec Glasses SVG + TinadecCalligraphy SVG + Denv pill.
func renderBrandMark(c *ui.Context, t tinadecui.Tokens, height float32, showBadge bool) {
	glassesW := height * (453.04 / 350.0)
	wordmarkH := height * 0.88
	wordmarkW := wordmarkH * (1383.75 / 300.0)

	ui.Row().Style(
		style.Align(style.Center),
		style.Gap(tinadecui.Space(2)),
		style.Shrink(0),
	).Children(func() {
		ui.Icon(BrandGlassesSVG).Style(
			style.Width(glassesW),
			style.Height(height),
			style.TextColor(t.TextPrimary),
			style.Shrink(0),
		)
		ui.Icon(BrandCalligraphySVG).Style(
			style.Width(wordmarkW),
			style.Height(wordmarkH),
			style.TextColor(t.TextPrimary),
			style.Shrink(0),
		)
		if showBadge {
			ui.Box().Style(
				style.Padding(2, 7),
				style.Radius(tinadecui.RadiusPill),
				style.Background(t.Raised),
				style.BorderWidth(1),
				style.BorderColor(t.BorderCard),
			).Children(func() {
				ui.Text("Denv").Style(
					style.FontSize(10.5),
					style.FontWeight(style.Semibold),
					style.TextColor(t.TextSecondary),
				)
			})
		}
	})
}

// renderCustomWindowTitleBar renders an immersive in-window monochrome titlebar
// with native drag region + brand identity + custom Minimize / Maximize / Close controls.
func (m *AppModel) renderCustomWindowTitleBar(c *ui.Context, t tinadecui.Tokens) {
	bar := ui.Row().Style(
		style.Width(style.Fill),
		style.Height(40),
		style.Padding(0, tinadecui.Space(2), 0, tinadecui.Space(3)),
		style.Align(style.Center),
		style.Gap(tinadecui.Space(2)),
		style.Background(t.Canvas),
		style.Shrink(0),
	)

	bar.Children(func() {
		// Left brand identity (draggable)
		ui.Row().Style(
			style.Align(style.Center),
			style.Gap(tinadecui.Space(2)),
			style.Height(style.Fill),
		).DragWindow().Children(func() {
			renderBrandMark(c, t, 17, true)
			if m.Authenticated {
				ui.Box().Style(
					style.Padding(2, 8),
					style.Radius(tinadecui.RadiusPill),
					style.Background(t.Panel),
					style.BorderWidth(1),
					style.BorderColor(t.BorderCard),
				).Children(func() {
					ui.Text(m.ActiveChannelName()).Style(
						style.FontSize(11),
						style.FontWeight(style.Medium),
						style.TextColor(t.TextSecondary),
						style.MaxLines(1),
					)
				})
			}
		})

		// Flexible drag area + centered Slack/Feishu Quick Switcher floating pill (Ctrl+K)
		ui.Box().Style(style.Grow(1), style.Height(style.Fill)).DragWindow()
		if m.Authenticated {
			ui.Row().
				Style(
					style.Width(284),
					style.Height(28),
					style.Padding(0, 11),
					style.Align(style.Center),
					style.Gap(tinadecui.Space(2)),
					style.Radius(tinadecui.RadiusPill),
					style.Background(t.Panel),
					style.Shadow(style.BoxShadow{Y: 1, Blur: 4, Color: style.RGBA(0, 0, 0, 0.05)}),
					style.Cursor(style.CursorPointer),
					style.Hover(style.Background(t.Hover)),
					style.Pressed(style.Scale(0.985)),
					ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
				).
				Role(ui.RoleButton).
				Focusable().
				OnClick(func() {
					m.QuickSwitcherQuery.Set("")
					m.QuickSwitcherOpen.Set(true)
				}).
				Children(func() {
					ui.Icon(tinadecui.IconSearch).Style(style.Width(12), style.Height(12), style.TextColor(t.TextMuted))
					ui.Text("搜索或跳转…").Style(style.FontSize(11.5), style.TextColor(t.TextMuted), style.Grow(1))
					ui.Text("Ctrl+K").Style(style.FontSize(10.5), style.TextColor(t.TextMuted))
				})
		}
		ui.Box().Style(style.Grow(1), style.Height(style.Fill)).DragWindow()

		// Subtle utility toggles
		themeIcon := tinadecui.IconMoon
		if m.ThemeMode.IsDark() {
			themeIcon = tinadecui.IconSun
		}
		m.renderTitleBarBtn(c, t, themeIcon, "切换浅色/深色主题", false, m.ToggleTheme)
		m.renderTitleBarBtn(c, t, iconPhone, "切换手机/桌面布局预览", false, m.ToggleMobilePreview)

		// Custom in-window window controls (Minimize / Maximize-Restore / Close)
		if m.windowControls != nil {
			ui.Box().Style(
				style.Width(1),
				style.Height(14),
				style.Background(t.BorderMuted),
				style.Margin(0, 4),
			)
			m.renderTitleBarBtn(c, t, iconWinMinimize, "最小化", false, func() {
				if m.windowControls.Minimize != nil {
					m.windowControls.Minimize()
				}
			})
			maxIcon := iconWinMaximize
			maxTip := "最大化"
			if m.windowControls.IsMaximized != nil && m.windowControls.IsMaximized() {
				maxIcon = iconWinRestore
				maxTip = "还原窗口"
			}
			m.renderTitleBarBtn(c, t, maxIcon, maxTip, false, func() {
				if m.windowControls.ToggleMax != nil {
					m.windowControls.ToggleMax()
					m.bumpLocked()
				}
			})
			m.renderTitleBarBtn(c, t, iconWinClose, "关闭", true, func() {
				if m.windowControls.Close != nil {
					m.windowControls.Close()
				}
			})
		}
	})
}

func (m *AppModel) renderTitleBarBtn(
	c *ui.Context,
	t tinadecui.Tokens,
	icon *ui.SVG,
	tip string,
	danger bool,
	onClick func(),
) {
	hoverBG := t.Hover
	hoverFG := t.TextPrimary
	if danger {
		hoverBG = t.Danger
		hoverFG = t.DangerText
	}
	ui.Box().
		Style(
			style.Width(30),
			style.Height(28),
			style.Radius(tinadecui.RadiusControl),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Cursor(style.CursorPointer),
			style.TextColor(t.TextSecondary),
			style.Hover(style.Background(hoverBG), style.TextColor(hoverFG)),
		).
		Role(ui.RoleButton).
		Label(tip).
		Tooltip(tip).
		Focusable().
		OnClick(onClick).
		Children(func() {
			ui.Icon(icon).Style(style.Width(13), style.Height(13))
		})
}

// renderOfficialLanding mirrors web OfficialLandingPage.vue:
// Pure Tinadec brand identity + GitHub-only Official Hub sign-in.
// Self-hosted servers are NEVER entered here; they are entered strictly after
// Official GitHub login through the Official Hub unified identity handoff.
func (m *AppModel) renderOfficialLanding(c *ui.Context, t tinadecui.Tokens) {
	ui.ScrollView().Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Background(t.Canvas),
	).Children(func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.Align(style.Center),
			style.Padding(tinadecui.Space(8), tinadecui.Space(5), tinadecui.Space(10)),
			style.Gap(tinadecui.Space(6)),
		).Children(func() {
			// Hero block (mirrors OfficialLandingPage.vue)
			ui.Column().Style(
				style.Width(720),
				style.MaxWidth(style.Fill),
				style.Align(style.Center),
				style.Gap(tinadecui.Space(4)),
			).Children(func() {
				// Ecosystem eyebrow badge
				ui.Row().Style(
					style.Align(style.Center),
					style.Gap(tinadecui.Space(2)),
					style.Padding(5, 14),
					style.Radius(tinadecui.RadiusPill),
					style.Background(t.Panel),
					style.BorderWidth(1),
					style.BorderColor(t.BorderCard),
				).Children(func() {
					tinadecui.StatusDot(c, tinadecui.ToneSuccess)
					ui.Text("TinadecDenv / TinadecOffice / TinadecTerminal 一体化协作生态").Style(
						style.FontSize(12),
						style.FontWeight(style.Medium),
						style.TextColor(t.TextSecondary),
					)
				})

				// Large official brand emblem
				ui.Box().Style(style.Padding(tinadecui.Space(2), 0, 0)).Children(func() {
					renderBrandMark(c, t, 34, true)
				})

				// Editorial Hero Title
				titleSize := float32(34)
				if m.MobileMode {
					titleSize = 24
				}
				ui.Text("人机协同的新一代工作空间").Style(
					style.FontSize(titleSize),
					style.FontWeight(style.Bold),
					style.TextColor(t.TextPrimary),
					style.TextAlign(style.Center),
				)

				ui.Text("面向人类团队与 AI 伙伴的统一原生客户端。使用 GitHub 登录 Tinadec 官方账号即可进入云工作区，并通过官方通道安全授权接入你的所有自部署实例。").Style(
					style.FontSize(14),
					style.TextColor(t.TextSecondary),
					style.TextAlign(style.Center),
					style.MaxWidth(580),
				)

				// Primary GitHub Sign-In Action Area (Official GitHub Only)
				ui.Column().Style(
					style.Align(style.Center),
					style.Gap(tinadecui.Space(3)),
					style.Padding(tinadecui.Space(2), 0),
				).Children(func() {
					if m.AuthPending {
						ui.Column().Style(
							style.Width(420),
							style.MaxWidth(style.Fill),
							style.Padding(tinadecui.Space(4)),
							style.Gap(tinadecui.Space(3)),
							style.Align(style.Center),
							style.Radius(tinadecui.RadiusIsland),
							style.Background(t.Panel),
							style.BorderWidth(1),
							style.BorderColor(t.BorderCard),
						).Children(func() {
							tinadecui.Badge(c, "等待浏览器完成 GitHub 授权", tinadecui.ToneInfo)
							ui.Text("请在刚刚打开的浏览器窗口中完成 GitHub 授权，客户端将自动接收官方凭证并进入工作区。").Style(
								style.FontSize(12.5),
								style.TextColor(t.TextSecondary),
								style.TextAlign(style.Center),
							)
							ui.Row().Style(style.Gap(tinadecui.Space(2))).Children(func() {
								tinadecui.ButtonWith(c, "重新打开浏览器", tinadecui.ButtonOptions{
									Variant: tinadecui.ButtonPrimary,
									Size:    tinadecui.SizeSM,
									Icon:    tinadecui.IconExternalLink,
									OnClick: func() { m.openExternalURL(c, m.AuthPendingURL) },
								})
								tinadecui.ButtonWith(c, "取消", tinadecui.ButtonOptions{
									Variant: tinadecui.ButtonGhost,
									Size:    tinadecui.SizeSM,
									OnClick: m.CancelGitHubLogin,
								})
							})
						})
					} else {
						tinadecui.ButtonWith(c, "使用 GitHub 登录 Tinadec", tinadecui.ButtonOptions{
							Variant: tinadecui.ButtonPrimary,
							Size:    tinadecui.SizeLG,
							Icon:    GitHubMarkSVG,
							OnClick: func() { m.StartOfficialGitHubLogin(c) },
						})
						ui.Text("官方统一认证通道：" + m.officialURL + " · 自部署实例请在登录后由官方通道一键接入").Style(
							style.FontSize(11.5),
							style.TextColor(t.TextMuted),
							style.TextAlign(style.Center),
						)
					}

					if m.StatusMessage != "" && !m.AuthPending {
						tinadecui.Badge(c, m.StatusMessage, tinadecui.ToneSuccess)
					}
					if typingLabel := m.ActiveTypingLabel(); typingLabel != "" {
					ui.Row().Style(
						style.Width(style.Fill),
						style.Padding(tinadecui.Space(1), tinadecui.Space(3), 0),
						style.Align(style.Center),
					).Children(func() {
						ui.Text(typingLabel).Style(
							style.FontSize(11.5),
							style.TextColor(t.TextMuted),
						)
					})
				}
				if m.ErrorMessage != "" {
						tinadecui.Badge(c, m.ErrorMessage, tinadecui.ToneDanger)
					}
				})
			})

			// 3 Feature Pillars matching OfficialLandingPage.vue monochrome card language
			if m.MobileMode {
				ui.Column().Style(
					style.Width(style.Fill),
					style.MaxWidth(420),
					style.Gap(tinadecui.Space(3)),
				).Children(func() {
					m.renderLandingCard(c, t, tinadecui.IconShield, "官方统一身份认证", "仅通过 GitHub 绑定 Tinadec 官方身份，接入任意自部署实例均签发一次性官方凭证，零密码泄露。")
					m.renderLandingCard(c, t, iconKanban, "每频道 Agent 任务看板", "聊天流与 Agent 实时执行看板一键切换，审批门禁卡片直接拍板，进度全透明。")
					m.renderLandingCard(c, t, iconPhone, "桌面浮岛与手机底部 Tab", "纯 Go GPU 原生直绘，零 Electron 冗余内存，桌面沉浸无边框、手机单手底部导航。")
				})
			} else {
				ui.Row().Style(
					style.Width(860),
					style.MaxWidth(style.Fill),
					style.Gap(tinadecui.Space(3)),
				).Children(func() {
					m.renderLandingCard(c, t, tinadecui.IconShield, "官方统一身份认证", "仅通过 GitHub 绑定 Tinadec 官方身份，接入任意自部署实例均签发一次性官方凭证，零密码泄露。")
					m.renderLandingCard(c, t, iconKanban, "每频道 Agent 任务看板", "聊天流与 Agent 实时执行看板一键切换，审批门禁卡片直接拍板，进度全透明。")
					m.renderLandingCard(c, t, iconPhone, "桌面浮岛与手机底部 Tab", "纯 Go GPU 原生直绘，零 Electron 冗余内存，桌面沉浸无边框、手机单手底部导航。")
				})
			}
		})
	})
}

func (m *AppModel) renderLandingCard(c *ui.Context, t tinadecui.Tokens, icon *ui.SVG, title, desc string) {
	ui.Column().Style(
		style.Grow(1),
		style.Basis(0),
		style.MinWidth(0),
		style.Padding(tinadecui.Space(4)),
		style.Gap(tinadecui.Space(2)),
		style.Radius(tinadecui.RadiusIsland),
		style.Background(t.Panel),
		style.BorderWidth(1),
		style.BorderColor(t.BorderCard),
	).Children(func() {
		ui.Box().Style(
			style.Width(32),
			style.Height(32),
			style.Radius(tinadecui.RadiusControlMD),
			style.Background(t.Raised),
			style.Align(style.Center),
			style.Justify(style.Center),
		).Children(func() {
			ui.Icon(icon).Style(style.Width(16), style.Height(16), style.TextColor(t.TextPrimary))
		})
		ui.Text(title).Style(
			style.FontSize(14),
			style.FontWeight(style.Semibold),
			style.TextColor(t.TextPrimary),
		)
		ui.Text(desc).Style(
			style.FontSize(12.5),
			style.TextColor(t.TextSecondary),
		)
	})
}

func (m *AppModel) renderDesktopShell(c *ui.Context, t tinadecui.Tokens) {
	// Authentic Tinadec 3-Column Floating Island Shell:
	// - Pure Canvas backdrop with floating 12px rounded islands separated by Space(2) gaps (ZERO hard divider lines!)
	// - Reactive SpringPanel (300ms GPU spring) for Sidebar collapse/expand & Inspector slide-in/out
	// - Built-in invisible edge ResizeHandles for silky 0ms island resizing
	tinadecui.Shell(c, tinadecui.ShellProps{
		Gap:                 tinadecui.Space(2),
		Padding:             tinadecui.Space(2),
		SidebarCollapsedFn:  m.SidebarCollapsedSig.Get,
		SidebarWidthFn:      m.SidebarWidth.Get,
		SidebarMinWidth:     212,
		SidebarMaxWidth:     360,
		SidebarDefaultWidth: 252,
		OnSidebarResize:     func(w float32) { m.SidebarWidth.Set(w) },
		OnSidebarReset:      func() { m.SidebarWidth.Set(252) },
		InspectorOpenFn:     m.InspectorOpenSig.Get,
		InspectorWidthFn:    m.InspectorWidth.Get,
		InspectorMinWidth:   268,
		InspectorMaxWidth:   420,
		InspectorDefaultWidth: 312,
		OnInspectorResize:   func(w float32) { m.InspectorWidth.Set(w) },
		OnInspectorReset:    func() { m.InspectorWidth.Set(312) },
		Rail: func() {
			// Floating Island NavRail with Match-morphed sliding selection capsule (ActiveIDFn!)
			tinadecui.NavRail(c, tinadecui.NavRailProps{
				BrandIcon:    BrandGlassesSVG,
				BrandTooltip: "TinadecDenv 官方客户端",
				ActiveIDFn:   m.ActiveSectionSig.Get,
				Items: []tinadecui.NavRailItem{
					{ID: "messages", Label: "消息", Icon: tinadecui.IconMessage, Shortcut: "Ctrl+1"},
					{ID: "inbox", Label: "收件箱与 @我", Icon: tinadecui.IconSparkles, Shortcut: "Ctrl+2"},
					{ID: "board", Label: "Agent 看板", Icon: iconKanban, Shortcut: "Ctrl+3"},
					{ID: "contacts", Label: "通讯录与伙伴", Icon: iconContacts, Shortcut: "Ctrl+4"},
					{ID: "channels", Label: "官方频道与自部署", Icon: tinadecui.IconCloud, Shortcut: "Ctrl+5"},
				},
				OnSelect: func(id string) {
					m.ShellState.SelectSection(id)
					if id == "board" {
						m.RefreshBoardAsync()
					} else if id == "inbox" {
						m.RefreshInboxAsync()
					}
					m.bumpLocked()
				},
				Bottom: func() {
					// Real Channel Icons inside the floating Rail island with spring hover + right-click menu
					ui.DynamicOn(m.SidebarRev.Get, func(int) {
						ui.Column().Style(style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
							for _, ch := range m.JoinedChannels {
								ch := ch
								isActive := ch.ID == m.ActiveEntryID
								avURL := ch.AvatarURL
								if isActive && m.ActiveChannelAvatarURL() != "" {
									avURL = m.ActiveChannelAvatarURL()
								}
								ringW := float32(0)
								if isActive {
									ringW = 2
								}
								btn := ui.Box().
									Style(
										style.Width(38),
										style.Height(38),
										style.Align(style.Center),
										style.Justify(style.Center),
										style.Radius(tinadecui.RadiusControlMD),
										style.BorderWidth(ringW),
										style.BorderColor(t.TextPrimary),
										style.Cursor(style.CursorPointer),
										style.Hover(style.Scale(1.06), style.Y(-1)),
										style.Pressed(style.Scale(0.94)),
										ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
									).
									Role(ui.RoleButton).
									Tooltip(ch.Name + "（右键换图标）").
									Focusable().
									OnClick(func() { m.SwitchChannelEntry(ch) }).
									ContextMenu(func(menu *ui.Menu) {
										menu.Item("进入频道: " + ch.Name).OnClick(func() { m.SwitchChannelEntry(ch) })
										menu.Item("更换频道图标…").OnClick(func() {
											if !isActive {
												m.SwitchChannelEntry(ch)
											}
											m.PickAndUploadChannelAvatarAsync()
										})
										menu.Separator()
										menu.Item("打开频道看板").OnClick(func() {
											if !isActive {
												m.SwitchChannelEntry(ch)
											}
											m.ShellState.SelectSection("board")
											m.RefreshBoardAsync()
											m.bumpLocked()
										})
										menu.Item("频道成员与设置").OnClick(func() {
											if !isActive {
												m.SwitchChannelEntry(ch)
											}
											m.ShellState.SelectSection("channels")
											m.bumpLocked()
										})
									})
								btn.Children(func() {
									m.renderRealAvatar(c, t, avURL, ch.Name, 32, false)
								})
							}
							if m.SelfUser != nil {
								ui.Box().Style(style.Height(4))
								m.renderRealAvatar(c, t, m.SelfUser.AvatarURL, m.SelfUser.DisplayName, 32, true)
							}
						})
					})
				},
			})
		},
		Sidebar: func() {
			m.renderDesktopSidebar(c, t)
		},
		Main: func() {
			// Smooth 260ms SpringStage crossfade & micro-glide when switching sections or conversations!
			ui.DynamicOn(m.StageKeySig.Get, func(stageKey string) {
				tinadecui.StageTransition(c, stageKey, func() {
					m.renderMainStage(c, t, false)
				})
			})
		},
		Inspector: func() {
			m.renderInspector(c, t)
		},
	})
}

func (m *AppModel) renderDesktopSidebar(c *ui.Context, t tinadecui.Tokens) {
	// Floating Island Conversation Sidebar (12px radius, soft GPU shadow, ZERO 1px hard divider lines!)
	tinadecui.IslandWith(c, tinadecui.IslandOptions{
		Radius:     tinadecui.RadiusIsland,
		Background: t.Sidebar,
	}, func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
		).Children(func() {
			// Island Header (Channel Name + New Group +)
			ui.DynamicOn(m.SidebarRev.Get, func(int) {
				ui.Row().Style(
					style.Width(style.Fill),
					style.Padding(tinadecui.Space(3), tinadecui.Space(3), tinadecui.Space(2)),
					style.Align(style.Center),
					style.Gap(tinadecui.Space(2)),
					style.Shrink(0),
				).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
						ui.Text(m.ActiveChannelName()).Style(
							style.FontSize(13.5),
							style.FontWeight(style.Semibold),
							style.TextColor(t.TextPrimary),
							style.MaxLines(1),
						)
						ui.Text(m.ActiveChannelBadge()).Style(
							style.FontSize(11),
							style.TextColor(t.TextMuted),
							style.MaxLines(1),
						)
					})
					tinadecui.IconButton(c, tinadecui.IconPlus, "新建群聊", func() {
						m.NewGroupOpen = !m.NewGroupOpen
						m.ShellState.SelectSection("messages")
						m.StageMode = "chat"
						m.bumpLocked()
					})
				})
			})

			// Filter input (stays mounted so typing never loses focus!)
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, tinadecui.Space(3), tinadecui.Space(2)), style.Shrink(0)).Children(func() {
				ui.TextInput(m.SearchInput).
					Placeholder("筛选会话…").
					Style(style.Width(style.Fill), style.Height(32))
			})

			// Scrollable Conversation List (tactile floating pills with SpringMicro hover/press)
			ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.DynamicOn(m.SidebarRev.Get, func(int) {
					convs := m.FilteredConversations()
					ui.Column().Style(
						style.Width(style.Fill),
						style.Padding(0, tinadecui.Space(2), tinadecui.Space(3)),
						style.Gap(3),
					).Children(func() {
						if len(convs) == 0 {
							ui.Text("暂无会话").Style(
								style.FontSize(12),
								style.TextColor(t.TextMuted),
								style.Padding(tinadecui.Space(3)),
							)
							return
						}
						for _, conv := range convs {
							conv := conv
							active := conv.ID == m.ActiveConvID
							bg := style.Transparent
							if active {
								bg = t.Selected
							}
							unread := ConversationUnreadCount(conv)
							isCircle := conv.Kind == protocol.ConversationKindMemberDM
							row := ui.Row().
								Key("conv-" + conv.ID).
								Style(
									style.Width(style.Fill),
									style.Padding(8, 10),
									style.Gap(tinadecui.Space(2)+2),
									style.Align(style.Center),
									style.Radius(tinadecui.RadiusControlMD),
									style.Background(bg),
									style.Cursor(style.CursorPointer),
									style.Hover(style.Background(t.Hover)),
									style.Pressed(style.Scale(0.985)),
									ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
								).
								Role(ui.RoleButton).
								Focusable().
								OnClick(func() { m.SelectConversation(conv.ID) }).
								ContextMenu(func(menu *ui.Menu) {
									menu.Item("打开会话").OnClick(func() { m.SelectConversation(conv.ID) })
									if !sdk.IsGlobalDMID(conv.ID) {
										menu.Item("群设置与头像…").OnClick(func() {
											m.SelectConversation(conv.ID)
											m.ShellState.OpenInspector()
											m.bumpLocked()
										})
										menu.Item("更换群头像…").OnClick(func() {
											m.SelectConversation(conv.ID)
											m.PickAndUploadGroupAvatarAsync()
										})
									}
								})
							row.Children(func() {
								m.renderRealAvatar(c, t, m.ConversationAvatarURL(conv), conv.Title, 34, isCircle)
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
									ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(4)).Children(func() {
										ui.Text(conv.Title).Style(
											style.FontSize(13),
											style.FontWeight(style.Medium),
											style.TextColor(t.TextPrimary),
											style.MaxLines(1),
											style.Grow(1),
										)
										if unread > 0 {
											tinadecui.Badge(c, fmt.Sprintf("%d", unread), tinadecui.ToneInfo)
										}
									})
									preview := ""
									if conv.LastPreviewText != nil {
										preview = strings.TrimSpace(*conv.LastPreviewText)
									}
									if preview == "" {
										preview = "点击开始对话"
									}
									ui.Text(preview).Style(
										style.FontSize(11.5),
										style.TextColor(t.TextMuted),
										style.MaxLines(1),
									)
								})
							})
						}
					})
				})
			})
		})
	}).Style(style.Width(style.Fill), style.Height(style.Fill))
}

func (m *AppModel) renderMobileShell(c *ui.Context, t tinadecui.Tokens) {
	ui.Column().Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Background(t.Canvas),
	).Children(func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.Grow(1),
			style.MinHeight(0),
		).Children(func() {
			if m.MobileInChat {
				m.renderMainStage(c, t, true)
			} else {
				switch m.MobileTab {
				case "board":
					m.renderBoardView(c, t, true)
				case "contacts":
					m.renderContactsView(c, t, true)
				case "me":
					m.renderChannelsAndAccountView(c, t, true)
				default:
					m.renderMobileConversationList(c, t)
				}
			}
		})

		// Native-feel 4-Tab Bottom Navigation Bar (hidden during full-screen chat)
		if !m.MobileInChat {
			m.renderMobileBottomTabBar(c, t)
		}
	})
}

func (m *AppModel) renderMobileConversationList(c *ui.Context, t tinadecui.Tokens) {
	tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
		Title:    m.ActiveChannelName(),
		Subtitle: m.ActiveChannelBadge(),
		Trailing: func() {
			tinadecui.IconButton(c, tinadecui.IconCloud, "切换官方频道或接入自部署", func() {
				m.SelectMobileTab("me")
			})
			tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新", m.RefreshWorkspaceAsync)
		},
	})

	ui.Column().Style(
		style.Width(style.Fill),
		style.Padding(0, tinadecui.Space(3), tinadecui.Space(2)),
	).Children(func() {
		ui.TextInput(m.SearchInput).
			Placeholder("搜索会话…").
			Style(style.Width(style.Fill), style.Height(36))
	})

	ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.Padding(tinadecui.Space(2), tinadecui.Space(3)),
			style.Gap(tinadecui.Space(2)),
		).Children(func() {
			convs := m.FilteredConversations()
			if len(convs) == 0 {
				tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
					Icon:        tinadecui.IconMessage,
					Title:       "暂无会话",
					Description: "前往「通讯录」向成员或 AI 伙伴发起对话，或在「我」页切换官方云 / 接入自部署频道。",
					ActionLabel: "刷新会话",
					OnAction:    m.RefreshWorkspaceAsync,
				})
				return
			}
			for _, conv := range convs {
				conv := conv
				isCircle := conv.Kind == protocol.ConversationKindMemberDM
				tinadecui.IslandWith(c, tinadecui.IslandOptions{
					Radius:     tinadecui.RadiusIsland,
					Background: t.Panel,
				}, func() {
					ui.Row().
						Style(
							style.Width(style.Fill),
							style.MinHeight(58),
							style.Padding(tinadecui.Space(2)+2, tinadecui.Space(3)),
							style.Gap(tinadecui.Space(3)),
							style.Align(style.Center),
						).
						Children(func() {
							m.renderRealAvatar(c, t, m.ConversationAvatarURL(conv), conv.Title, 38, isCircle)
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Text(conv.Title).Style(
									style.FontSize(t.Type.Body+1),
									style.FontWeight(style.Semibold),
									style.TextColor(t.TextPrimary),
									style.MaxLines(1),
								)
								preview := ""
								if conv.LastPreviewText != nil {
									preview = strings.TrimSpace(*conv.LastPreviewText)
								}
								if preview == "" {
									preview = "点击进入实时会话与 Agent 看板"
								}
								ui.Text(preview).Style(
									style.FontSize(t.Type.Meta),
									style.TextColor(t.TextMuted),
									style.MaxLines(1),
								)
							})
							if unread := ConversationUnreadCount(conv); unread > 0 {
								tinadecui.CountBadge(c, unread)
							}
						})
				}).
					Style(
						style.Width(style.Fill),
						style.Cursor(style.CursorPointer),
						style.Hover(style.Y(-1)),
						style.Pressed(style.Scale(0.985)),
						ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
					).
					Role(ui.RoleButton).
					Focusable().
					OnClick(func() { m.SelectConversation(conv.ID) })
			}
		})
	})
}

func (m *AppModel) renderMobileBottomTabBar(c *ui.Context, t tinadecui.Tokens) {
	type tabDef struct {
		id    string
		label string
		icon  *ui.SVG
	}
	tabs := []tabDef{
		{id: "messages", label: "消息", icon: tinadecui.IconMessage},
		{id: "board", label: "看板", icon: iconKanban},
		{id: "contacts", label: "通讯录", icon: iconContacts},
		{id: "me", label: "我", icon: tinadecui.IconUser},
	}

	// Floating Mobile Bottom Island Dock (zero hard divider line)
	ui.Column().Style(
		style.Width(style.Fill),
		style.Padding(tinadecui.Space(1)+2, tinadecui.Space(3), tinadecui.Space(2)+2),
		style.Shrink(0),
	).Children(func() {
		tinadecui.IslandWith(c, tinadecui.IslandOptions{
			Radius:     tinadecui.RadiusIsland,
			Background: t.Panel,
		}, func() {
			ui.Row().Style(
				style.Width(style.Fill),
				style.MinHeight(54),
				style.Padding(tinadecui.Space(1), tinadecui.Space(1)+2),
				style.Align(style.Center),
			).Children(func() {
				for _, tb := range tabs {
					tb := tb
					active := m.MobileTab == tb.id
					fg := t.TextMuted
					bg := style.Transparent
					weight := style.Medium
					if active {
						fg = t.TextPrimary
						bg = t.Selected
						weight = style.Semibold
					}
					ui.Column().
						Style(
							style.Grow(1),
							style.Basis(0),
							style.MinHeight(44),
							style.Align(style.Center),
							style.Justify(style.Center),
							style.Gap(3),
							style.Radius(tinadecui.RadiusControlMD),
							style.Background(bg),
							style.Cursor(style.CursorPointer),
							style.Hover(style.Background(t.Hover)),
							style.Pressed(style.Scale(0.95)),
							ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
						).
						Role(ui.RoleButton).
						Label(tb.label).
						Focusable().
						OnClick(func() { m.SelectMobileTab(tb.id) }).
						Children(func() {
							ui.Icon(tb.icon).Style(style.Width(20), style.Height(20), style.TextColor(fg))
							ui.Text(tb.label).Style(
								style.FontSize(11),
								style.FontWeight(weight),
								style.TextColor(fg),
							)
						})
				}
			})
		}).Style(style.Width(style.Fill))
	})
}

func (m *AppModel) renderMainStage(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	if !isMobile {
		switch m.ShellState.ActiveSection {
		case "inbox":
			m.renderInboxView(c, t, false)
			return
		case "board":
			m.renderBoardView(c, t, false)
			return
		case "contacts":
			m.renderContactsView(c, t, false)
			return
		case "channels":
			m.renderChannelsAndAccountView(c, t, false)
			return
		}
	}

	conv := m.ActiveConversation()
	title := m.ActiveChannelName()
	if conv != nil {
		title = conv.Title
	}
	sub := m.ActiveChannelBadge()
	if m.WSConnected {
		sub = sub + " · 实时已连接"
	}

	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
			Title:             title,
			Subtitle:          sub,
			ShowSidebarToggle: !isMobile,
			SidebarCollapsed:  m.ShellState.SidebarCollapsed,
			OnToggleSidebar: func() {
				m.ShellState.ToggleSidebar()
				m.bumpLocked()
			},
			Leading: func() {
				if isMobile {
					tinadecui.IconButton(c, tinadecui.IconArrowLeft, "返回会话列表", func() {
						m.MobileInChat = false
						m.bumpLocked()
					})
				}
			},
			Trailing: func() {
				tinadecui.IconButton(c, tinadecui.IconSearch, "全文搜索消息", func() {
					m.SearchOpen = !m.SearchOpen
					m.bumpLocked()
				})
				activeIdx := 0
				if m.StageMode == "board" {
					activeIdx = 1
				}
				tinadecui.SegmentedTabsControlled(c, activeIdx, []string{"对话", "看板"}, func(idx int) {
					if idx == 1 {
						m.StageMode = "board"
						m.RefreshBoardAsync()
					} else {
						m.StageMode = "chat"
					}
					m.bumpLocked()
				})
				if !isMobile {
					tinadecui.IconButton(c, tinadecui.IconPanelRight, "切换右侧检查器", func() {
						m.ShellState.ToggleInspector()
						m.bumpLocked()
					})
				}
			},
		})

		if m.StageMode == "board" {
			m.renderBoardBody(c, t, isMobile)
			return
		}

		// Floating Island Create Group / Search / Pinned Cards (reactive & spring-animated, zero hard divider bars!)
		ui.DynamicOn(m.Rev.Get, func(int) {
			if m.NewGroupOpen {
				ui.Column().Style(
					style.Width(style.Fill),
					style.Padding(tinadecui.Space(1), tinadecui.Space(4), tinadecui.Space(1)),
					style.Shrink(0),
					style.Enter(style.Opacity(0), style.Y(-8), style.Scale(0.98)),
					style.Exit(style.Opacity(0), style.Y(-6)),
					ui.Animate(&ui.Transition{Animation: tinadecui.SpringSnappy, Opacity: true, Pose: true}),
				).Children(func() {
					tinadecui.IslandWith(c, tinadecui.IslandOptions{
						Padding:    tinadecui.Space(2) + 2,
						Radius:     tinadecui.RadiusIsland,
						Background: t.Panel,
					}, func() {
						ui.Row().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2)), style.Align(style.Center)).Children(func() {
							ui.TextInput(m.NewGroupTitleInput).
								Placeholder("输入新群聊名称，回车创建…").
								OnSubmit(m.CreateGroupAsync).
								Style(style.Grow(1), style.Height(34))
							tinadecui.ButtonWith(c, "创建", tinadecui.ButtonOptions{
								Variant: tinadecui.ButtonPrimary,
								Size:    tinadecui.SizeSM,
								OnClick: m.CreateGroupAsync,
							})
							tinadecui.ButtonWith(c, "取消", tinadecui.ButtonOptions{
								Variant: tinadecui.ButtonGhost,
								Size:    tinadecui.SizeSM,
								OnClick: func() {
									m.NewGroupOpen = false
									m.bumpLocked()
								},
							})
						})
					}).Style(style.Width(style.Fill))
				})
			}

			if m.SearchOpen {
				ui.Column().Style(
					style.Width(style.Fill),
					style.Padding(tinadecui.Space(1), tinadecui.Space(4), tinadecui.Space(1)),
					style.Shrink(0),
					style.Enter(style.Opacity(0), style.Y(-8), style.Scale(0.98)),
					style.Exit(style.Opacity(0), style.Y(-6)),
					ui.Animate(&ui.Transition{Animation: tinadecui.SpringSnappy, Opacity: true, Pose: true}),
				).Children(func() {
					tinadecui.IslandWith(c, tinadecui.IslandOptions{
						Padding:    tinadecui.Space(2) + 2,
						Gap:        tinadecui.Space(2),
						Radius:     tinadecui.RadiusIsland,
						Background: t.Panel,
					}, func() {
						ui.Row().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2)), style.Align(style.Center)).Children(func() {
							ui.TextInput(m.MsgSearchInput).
								Placeholder("全文搜索频道消息关键词，回车搜索…").
								OnSubmit(m.SearchMessagesAsync).
								Style(style.Grow(1), style.Height(34))
							tinadecui.ButtonWith(c, "搜索", tinadecui.ButtonOptions{
								Variant: tinadecui.ButtonPrimary,
								Size:    tinadecui.SizeSM,
								Icon:    tinadecui.IconSearch,
								OnClick: m.SearchMessagesAsync,
							})
							tinadecui.ButtonWith(c, "关闭", tinadecui.ButtonOptions{
								Variant: tinadecui.ButtonGhost,
								Size:    tinadecui.SizeSM,
								OnClick: func() {
									m.SearchOpen = false
									m.SearchResults = nil
									m.bumpLocked()
								},
							})
						})
						if len(m.SearchResults) > 0 {
							ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(1))).Children(func() {
								maxShow := len(m.SearchResults)
								if maxShow > 5 {
									maxShow = 5
								}
								for _, hit := range m.SearchResults[:maxShow] {
									hit := hit
									ui.Row().
										Style(
											style.Width(style.Fill),
											style.Padding(tinadecui.Space(1)+2, tinadecui.Space(2)),
											style.Gap(tinadecui.Space(2)),
											style.Align(style.Center),
											style.Radius(tinadecui.RadiusControl),
											style.Background(t.Canvas),
											style.Cursor(style.CursorPointer),
											style.Hover(style.Background(t.Hover)),
											ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
										).
										Role(ui.RoleButton).
										Focusable().
										OnClick(func() {
											m.SearchOpen = false
											m.SelectConversation(hit.ConversationID)
										}).
										Children(func() {
											ui.Text(m.AuthorDisplayName(hit.SenderID)+":").Style(
												style.FontSize(11.5),
												style.FontWeight(style.Semibold),
												style.TextColor(t.TextPrimary),
											)
											ui.Text(hit.BodyText).Style(
												style.FontSize(11.5),
												style.TextColor(t.TextSecondary),
												style.MaxLines(1),
												style.Grow(1),
											)
										})
								}
							})
						}
					}).Style(style.Width(style.Fill))
				})
			}

			if pinned := m.PinnedMessages(); len(pinned) > 0 {
				latestPin := pinned[len(pinned)-1]
				ui.Column().Style(
					style.Width(style.Fill),
					style.Padding(tinadecui.Space(1), tinadecui.Space(4), 0),
					style.Shrink(0),
				).Children(func() {
					tinadecui.IslandWith(c, tinadecui.IslandOptions{
						Radius:     tinadecui.RadiusControlMD,
						Background: t.Panel,
					}, func() {
						ui.Row().Style(
							style.Width(style.Fill),
							style.Padding(6, 10),
							style.Gap(tinadecui.Space(2)),
							style.Align(style.Center),
						).Children(func() {
							tinadecui.Badge(c, fmt.Sprintf("置顶 %d", len(pinned)), tinadecui.ToneInfo)
							ui.Text(m.AuthorDisplayName(latestPin.SenderID)+": "+latestPin.BodyText).Style(
								style.FontSize(12),
								style.TextColor(t.TextSecondary),
								style.MaxLines(1),
								style.Grow(1),
							)
						})
					}).Style(style.Width(style.Fill))
				})
			}
		})

		// Plan A (Feishu / Slack / Discord / Hifox) Message Stream & Multiline Composer
		m.renderChatStagePlanA(c, t, conv, isMobile)
	})
}

func (m *AppModel) renderMiniMsgAction(c *ui.Context, t tinadecui.Tokens, label string, onClick func()) {
	ui.Box().
		Style(
			style.Padding(3, 8),
			style.Radius(tinadecui.RadiusControl),
			style.Background(style.Transparent),
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(t.Hover), style.Y(-1)),
			style.Pressed(style.Scale(0.94)),
			ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
		).
		Role(ui.RoleButton).
		Label(label).
		Focusable().
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(
				style.FontSize(11),
				style.FontWeight(style.Medium),
				style.TextColor(t.TextSecondary),
			)
		})
}

func (m *AppModel) renderBoardView(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
			Title:    "频道 Agent 任务看板",
			Subtitle: fmt.Sprintf("%s · 共 %d 项任务", m.ActiveChannelName(), len(m.WorkItems)),
			Trailing: func() {
				tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新看板", m.RefreshBoardAsync)
			},
		})
		m.renderBoardBody(c, t, isMobile)
	})
}

func (m *AppModel) renderBoardBody(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	ui.Row().Style(
		style.Width(style.Fill),
		style.Padding(tinadecui.Space(2), tinadecui.Space(4)),
		style.Gap(tinadecui.Space(2)),
		style.Align(style.Center),
		style.Shrink(0),
	).Children(func() {
		ui.TextInput(m.QuickTaskInput).
			Placeholder("输入新任务或 Agent 执行目标，回车创建…").
			OnSubmit(m.CreateQuickTaskAsync).
			Style(style.Grow(1), style.Height(36))
		tinadecui.ButtonWith(c, "新建任务", tinadecui.ButtonOptions{
			Variant: tinadecui.ButtonPrimary,
			Size:    tinadecui.SizeSM,
			Icon:    tinadecui.IconPlus,
			OnClick: m.CreateQuickTaskAsync,
		})
	})

	queue, running, review, done := m.partitionBoardItems()

	if isMobile {
		ui.Row().Style(
			style.Width(style.Fill),
			style.Padding(0, tinadecui.Space(3), tinadecui.Space(2)),
			style.Gap(tinadecui.Space(2)),
			style.Shrink(0),
		).Children(func() {
			tinadecui.TagPill(c, fmt.Sprintf("执行中 %d", len(running)+len(m.WorkThreads)), m.BoardColMobile == "running", func() {
				m.BoardColMobile = "running"
				m.bumpLocked()
			})
			tinadecui.TagPill(c, fmt.Sprintf("待确认 %d", len(review)), m.BoardColMobile == "review", func() {
				m.BoardColMobile = "review"
				m.bumpLocked()
			})
			tinadecui.TagPill(c, fmt.Sprintf("待派发 %d", len(queue)), m.BoardColMobile == "queue", func() {
				m.BoardColMobile = "queue"
				m.bumpLocked()
			})
			tinadecui.TagPill(c, fmt.Sprintf("已完成 %d", len(done)), m.BoardColMobile == "done", func() {
				m.BoardColMobile = "done"
				m.bumpLocked()
			})
		})

		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(tinadecui.Space(2), tinadecui.Space(3)), style.Gap(tinadecui.Space(2))).Children(func() {
				switch m.BoardColMobile {
				case "queue":
					m.renderBoardColumnCards(c, t, queue, protocol.WorkItemStatusInProgress, "开始执行")
				case "review":
					m.renderBoardColumnCards(c, t, review, protocol.WorkItemStatusDone, "确认完成")
				case "done":
					m.renderBoardColumnCards(c, t, done, "", "")
				default:
					m.renderBoardColumnCards(c, t, running, protocol.WorkItemStatusInReview, "送人工确认")
				}
			})
		})
		return
	}

	ui.Row().Style(
		style.Width(style.Fill),
		style.Grow(1),
		style.MinHeight(0),
		style.Padding(tinadecui.Space(2), tinadecui.Space(4), tinadecui.Space(4)),
		style.Gap(tinadecui.Space(3)),
	).Children(func() {
		m.renderDesktopBoardColumn(c, t, "待派发", tinadecui.ToneNeutral, queue, protocol.WorkItemStatusInProgress, "开始执行")
		m.renderDesktopBoardColumn(c, t, "Agent 执行中", tinadecui.ToneInfo, running, protocol.WorkItemStatusInReview, "送人工确认")
		m.renderDesktopBoardColumn(c, t, "待人确认", tinadecui.ToneWarning, review, protocol.WorkItemStatusDone, "确认完成")
		m.renderDesktopBoardColumn(c, t, "已完成", tinadecui.ToneSuccess, done, "", "")
	})
}

func (m *AppModel) partitionBoardItems() (queue, running, review, done []protocol.WorkItemDto) {
	for _, item := range m.WorkItems {
		switch item.Status {
		case protocol.WorkItemStatusBacklog, protocol.WorkItemStatusTodo:
			queue = append(queue, item)
		case protocol.WorkItemStatusInProgress:
			running = append(running, item)
		case protocol.WorkItemStatusInReview:
			review = append(review, item)
		default:
			done = append(done, item)
		}
	}
	return queue, running, review, done
}

func (m *AppModel) renderDesktopBoardColumn(
	c *ui.Context,
	t tinadecui.Tokens,
	title string,
	tone tinadecui.Tone,
	items []protocol.WorkItemDto,
	nextStatus protocol.WorkItemStatus,
	actionLabel string,
) {
	ui.Column().Style(
		style.Grow(1),
		style.Basis(0),
		style.Height(style.Fill),
		style.MinWidth(0),
		style.Padding(tinadecui.Space(3)),
		style.Gap(tinadecui.Space(2)),
		style.Radius(tinadecui.RadiusIsland),
		style.Background(t.Panel),
		style.BorderWidth(1),
		style.BorderColor(t.BorderCard),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
			tinadecui.StatusDot(c, tone)
			ui.Text(title).Style(
				style.FontSize(t.Type.Compact),
				style.FontWeight(style.Semibold),
				style.TextColor(t.TextPrimary),
			)
			ui.Spacer()
			tinadecui.CountBadge(c, len(items))
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
				m.renderBoardColumnCards(c, t, items, nextStatus, actionLabel)
			})
		})
	})
}

func (m *AppModel) renderBoardColumnCards(
	c *ui.Context,
	t tinadecui.Tokens,
	items []protocol.WorkItemDto,
	nextStatus protocol.WorkItemStatus,
	actionLabel string,
) {
	if len(items) == 0 {
		ui.Text("暂无任务").Style(
			style.FontSize(t.Type.Meta),
			style.TextColor(t.TextMuted),
			style.Padding(tinadecui.Space(3), 0),
		)
		return
	}
	for _, item := range items {
		item := item
		ui.Column().Style(
			style.Width(style.Fill),
			style.Padding(tinadecui.Space(3)),
			style.Gap(tinadecui.Space(2)),
			style.Radius(tinadecui.RadiusCard),
			style.Background(t.Canvas),
			style.BorderWidth(1),
			style.BorderColor(t.BorderCard),
		).Children(func() {
			ui.Text(item.Title).Style(
				style.FontSize(t.Type.Body),
				style.FontWeight(style.Semibold),
				style.TextColor(t.TextPrimary),
			)
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
				tinadecui.Badge(c, string(item.Priority), tinadecui.ToneNeutral)
				ui.Spacer()
				if nextStatus != "" && actionLabel != "" {
					tinadecui.ButtonWith(c, actionLabel, tinadecui.ButtonOptions{
						Variant: tinadecui.ButtonOutline,
						Size:    tinadecui.SizeSM,
						OnClick: func() { m.AdvanceWorkItemAsync(item.ID, nextStatus) },
					})
				}
			})
		})
	}
}

func (m *AppModel) renderContactsView(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
			Title:    "通讯录与 AI 伙伴",
			Subtitle: fmt.Sprintf("%d 位成员 / %d 位 AI 伙伴", len(m.Members), len(m.Agents)),
			Trailing: func() {
				tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新通讯录", m.RefreshWorkspaceAsync)
			},
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(3), tinadecui.Space(4)),
				style.Gap(tinadecui.Space(4)),
			).Children(func() {
				tinadecui.SectionCard(c, "团队成员", "点击发起一对一私聊", nil, func() {
					if len(m.Members) == 0 {
						ui.Text("暂无成员数据").Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextMuted))
						return
					}
					ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
						for _, mem := range m.Members {
							mem := mem
							name := mem.DisplayName
							if name == "" {
								name = mem.Handle
							}
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(3))).Children(func() {
								tinadecui.Avatar(c, name, 34)
								ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
									ui.Text(name).Style(style.FontSize(t.Type.Body), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
									ui.Text("@"+mem.Handle).Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextMuted))
								})
								if mem.Online {
									tinadecui.Badge(c, "在线", tinadecui.ToneSuccess)
								}
								tinadecui.ButtonWith(c, "私聊", tinadecui.ButtonOptions{
									Variant: tinadecui.ButtonSecondary,
									Size:    tinadecui.SizeSM,
									OnClick: func() { m.StartDirectDMAsync(mem.UserID) },
								})
							})
						}
					})
				})

				tinadecui.SectionCard(c, "AI 伙伴", "当前频道已接入的智能体伙伴", nil, func() {
					if len(m.Agents) == 0 {
						ui.Text("暂无在线 AI 伙伴").Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextMuted))
						return
					}
					ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
						for _, ag := range m.Agents {
							ag := ag
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(3))).Children(func() {
								ui.Icon(iconBot).Style(style.Width(22), style.Height(22), style.TextColor(t.TextPrimary))
								ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
									agName := ag.DisplayName
									if agName == "" {
										agName = ag.Handle
									}
									ui.Text(agName).Style(style.FontSize(t.Type.Body), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
									if ag.Handle != "" {
										ui.Text("@"+ag.Handle).Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextMuted), style.MaxLines(1))
									}
								})
								tinadecui.Badge(c, "AI 伙伴", tinadecui.ToneInfo)
							})
						}
					})
				})
			})
		})
	})
}

// renderChannelsAndAccountView is the post-login Official Hub & Self-Host Handoff center.
// Self-hosted instances are authorized and entered STRICTLY from here via Official Hub.
func (m *AppModel) renderChannelsAndAccountView(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	name := "Tinadec User"
	handle := ""
	if m.SelfUser != nil {
		if m.SelfUser.DisplayName != "" {
			name = m.SelfUser.DisplayName
		}
		handle = "@" + m.SelfUser.Handle
	}

	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
			Title:    "官方频道与自部署接入",
			Subtitle: fmt.Sprintf("官方账号 %s", handle),
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(3), tinadecui.Space(4)),
				style.Gap(tinadecui.Space(4)),
			).Children(func() {
				// Official GitHub Account card
				tinadecui.SectionCard(c, name, "已通过 GitHub 绑定 Tinadec 官方统一身份 ("+m.officialURL+")", nil, func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
						tinadecui.Badge(c, "GitHub 官方身份", tinadecui.ToneSuccess)
						ui.Spacer()
						tinadecui.ButtonWith(c, "浅色/深色", tinadecui.ButtonOptions{
							Variant: tinadecui.ButtonSecondary,
							Size:    tinadecui.SizeSM,
							Icon:    tinadecui.IconMoon,
							OnClick: m.ToggleTheme,
						})
					})
				})

				// Official Cloud + Official-Authorized Self-Host Channels
				tinadecui.SectionCard(c, "我的官方云与自部署频道", "点击切换当前协作频道", nil, func() {
					if len(m.JoinedChannels) == 0 {
						ui.Text("暂无已绑定频道，点击右上角刷新或下方接入自部署频道。").Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextMuted))
						return
					}
					ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
						for _, ch := range m.JoinedChannels {
							ch := ch
							active := ch.ID == m.ActiveEntryID
							badgeText := "官方云"
							badgeTone := tinadecui.ToneInfo
							if ch.HostMode == "selfhost" {
								badgeText = "官方授权自部署"
								badgeTone = tinadecui.ToneSuccess
							}
							ui.Row().Style(
								style.Width(style.Fill),
								style.Align(style.Center),
								style.Gap(tinadecui.Space(3)),
								style.Padding(tinadecui.Space(2)),
								style.Radius(tinadecui.RadiusControlMD),
								style.Background(t.Canvas),
								style.BorderWidth(1),
								style.BorderColor(t.BorderCard),
							).Children(func() {
								tinadecui.Avatar(c, ch.Name, 32)
								ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
									ui.Text(ch.Name).Style(style.FontSize(t.Type.Body), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
									subLine := ch.ServerURL
									if strings.TrimSpace(ch.AvatarURL) != "" {
										subLine = subLine + " · 图标已同步"
									}
									ui.Text(subLine).Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextMuted), style.MaxLines(1))
								})
								tinadecui.Badge(c, badgeText, badgeTone)
								btnLabel := "进入"
								variant := tinadecui.ButtonOutline
								if active {
									btnLabel = "当前"
									variant = tinadecui.ButtonPrimary
								}
								tinadecui.ButtonWith(c, btnLabel, tinadecui.ButtonOptions{
									Variant: variant,
									Size:    tinadecui.SizeSM,
									OnClick: func() { m.SwitchChannelEntry(ch) },
								})
							})
						}
					})
				})

				// Active Channel Name & Icon Sync Card (Owner/Admin)
				if m.IsChannelAdmin() {
					tinadecui.SectionCard(
						c,
						"当前频道名称与图标（全端实时同步）",
						"点击下方按钮调用系统文件选择器上传图标，或右键左侧频道图标直接更换",
						nil,
						func() {
							ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(tinadecui.Space(3))).Children(func() {
									m.renderRealAvatar(c, t, m.ActiveChannelAvatarURL(), m.ActiveChannelName(), 44, false)
									tinadecui.ButtonWith(c, "选择本地图片上传图标…", tinadecui.ButtonOptions{
										Variant: tinadecui.ButtonSecondary,
										Size:    tinadecui.SizeSM,
										OnClick: m.PickAndUploadChannelAvatarAsync,
									})
								})
								ui.TextInput(m.ChannelNameInput).
									Placeholder("频道名称").
									OnSubmit(m.SaveChannelProfileAsync).
									Style(style.Width(style.Fill), style.Height(36))
								tinadecui.ButtonWith(c, "保存频道名称", tinadecui.ButtonOptions{
									Variant:   tinadecui.ButtonPrimary,
									Size:      tinadecui.SizeSM,
									FullWidth: isMobile,
									OnClick:   m.SaveChannelProfileAsync,
								})
							})
						},
					)
				}

				// Official-to-SelfHost Handoff Card (ONLY available post-login!)
				tinadecui.SectionCard(
					c,
					"通过官方通道接入自部署实例",
					"由 Tinadec 官方中心向目标自部署服务器签发一次性官方身份凭证，安全进入团队自部署频道",
					nil,
					func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
							ui.TextInput(m.JoinSelfHostURL).
								Placeholder("自部署实例地址（如 https://chat.your-team.com）").
								Style(style.Width(style.Fill), style.Height(36))
							ui.TextInput(m.JoinSelfHostInvite).
								Placeholder("成员邀请码（可选，仅受邀频道需要）").
								OnSubmit(m.JoinSelfHostViaOfficialAsync).
								Style(style.Width(style.Fill), style.Height(36))
							if m.StatusMessage != "" {
								tinadecui.Badge(c, m.StatusMessage, tinadecui.ToneSuccess)
							}
							if typingLabel := m.ActiveTypingLabel(); typingLabel != "" {
					ui.Row().Style(
						style.Width(style.Fill),
						style.Padding(tinadecui.Space(1), tinadecui.Space(3), 0),
						style.Align(style.Center),
					).Children(func() {
						ui.Text(typingLabel).Style(
							style.FontSize(11.5),
							style.TextColor(t.TextMuted),
						)
					})
				}
				if m.ErrorMessage != "" {
								tinadecui.Badge(c, m.ErrorMessage, tinadecui.ToneDanger)
							}
							cta := "通过官方身份授权接入"
							if m.JoinBusy {
								cta = "正在通过官方通道授权…"
							}
							tinadecui.ButtonWith(c, cta, tinadecui.ButtonOptions{
								Variant:   tinadecui.ButtonPrimary,
								Size:      tinadecui.SizeMD,
								Icon:      tinadecui.IconShield,
								Disabled:  m.JoinBusy,
								FullWidth: isMobile,
								OnClick:   m.JoinSelfHostViaOfficialAsync,
							})
						})
					},
				)

				tinadecui.ButtonWith(c, "退出 Tinadec 官方账号", tinadecui.ButtonOptions{
					Variant:   tinadecui.ButtonDanger,
					Size:      tinadecui.SizeMD,
					FullWidth: isMobile,
					OnClick:   m.SignOut,
				})
			})
		})
	})
}

func (m *AppModel) renderInboxView(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
			Title:    "收件箱与 @我",
			Subtitle: fmt.Sprintf("%d 条未读通知（提及 / 回复 / 审批）", m.InboxUnreadCount),
			Trailing: func() {
				if m.InboxUnreadCount > 0 {
					tinadecui.ButtonWith(c, "全部已读", tinadecui.ButtonOptions{
						Variant: tinadecui.ButtonSecondary,
						Size:    tinadecui.SizeSM,
						OnClick: m.MarkAllInboxReadAsync,
					})
				}
				tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新收件箱", m.RefreshInboxAsync)
			},
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(3), tinadecui.Space(4)),
				style.Gap(tinadecui.Space(2)),
			).Children(func() {
				if len(m.InboxItems) == 0 {
					tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
						Icon:        tinadecui.IconSparkles,
						Title:       "收件箱已清空",
						Description: "所有 @提及、话题回复和 Agent 审批通知都会实时汇总在这里。",
						ActionLabel: "刷新收件箱",
						OnAction:    m.RefreshInboxAsync,
					})
					return
				}
				for _, item := range m.InboxItems {
					item := item
					tone := tinadecui.ToneNeutral
					if !item.Read {
						tone = tinadecui.ToneInfo
					}
					ui.Column().
						Style(
							style.Width(style.Fill),
							style.Padding(tinadecui.Space(3)),
							style.Gap(tinadecui.Space(1)+2),
							style.Radius(tinadecui.RadiusCard),
							style.Background(t.Panel),
							style.BorderWidth(1),
							style.BorderColor(t.BorderCard),
							style.Cursor(style.CursorPointer),
						).
						Role(ui.RoleButton).
						Focusable().
						OnClick(func() {
							if item.ConversationID != "" {
								m.SelectConversation(item.ConversationID)
							}
						}).
						Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
								tinadecui.Badge(c, item.Category, tone)
								title := item.Title
								if title == "" {
									title = item.ConversationTitle
								}
								ui.Text(title).Style(
									style.FontSize(t.Type.Compact),
									style.FontWeight(style.Semibold),
									style.TextColor(t.TextPrimary),
									style.Grow(1),
									style.MaxLines(1),
								)
								if !item.Read {
									tinadecui.StatusDot(c, tinadecui.ToneInfo)
								}
							})
							if item.Preview != "" {
								ui.Text(item.Preview).Style(
									style.FontSize(12),
									style.TextColor(t.TextSecondary),
									style.MaxLines(2),
								)
							}
							if !item.Read && (item.Category == "approvals" || item.SourceType == "approval" || item.ApprovalID != "") {
								ui.Row().Style(style.Gap(tinadecui.Space(2)), style.Align(style.Center)).Children(func() {
									tinadecui.ButtonWith(c, "批准执行", tinadecui.ButtonOptions{
										Variant: tinadecui.ButtonPrimary,
										Size:    tinadecui.SizeSM,
										OnClick: func() { m.DecideInboxApprovalAsync(item, true) },
									})
									tinadecui.ButtonWith(c, "拒绝", tinadecui.ButtonOptions{
										Variant: tinadecui.ButtonDanger,
										Size:    tinadecui.SizeSM,
										OnClick: func() { m.DecideInboxApprovalAsync(item, false) },
									})
								})
							}
						})
				}
			})
		})
	})
}

func (m *AppModel) renderInspector(c *ui.Context, t tinadecui.Tokens) {
	tinadecui.InspectorPanel(c, tinadecui.InspectorPanelProps{
		Title:    m.ActiveChannelName(),
		Subtitle: m.ActiveChannelBadge(),
		OpenFn:   m.InspectorOpenSig.Get,
		WidthFn:  m.InspectorWidth.Get,
		OnClose: func() {
			m.ActiveThreadRoot = nil
			m.ShellState.CloseInspector()
			m.bumpLocked()
		},
		Body: func() {
			ui.DynamicOn(m.InspectorRev.Get, func(int) {
				if m.ActiveThreadRoot != nil {
					root := *m.ActiveThreadRoot
					ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(3))).Children(func() {
						tinadecui.SectionCard(c, m.AuthorDisplayName(root.SenderID), fmt.Sprintf("话题主消息 · %d 条回复", len(m.ThreadReplies)), nil, func() {
							tinadecui.RichMarkdown(c, root.BodyText)
						})
						for _, rep := range m.ThreadReplies {
							rep := rep
							tinadecui.IslandWith(c, tinadecui.IslandOptions{
								Padding:    tinadecui.Space(2) + 2,
								Gap:        tinadecui.Space(1),
								Radius:     tinadecui.RadiusControlMD,
								Background: t.Canvas,
							}, func() {
								ui.Text(m.AuthorDisplayName(rep.SenderID)).Style(
									style.FontSize(11.5),
									style.FontWeight(style.Semibold),
									style.TextColor(t.TextPrimary),
								)
								tinadecui.RichMarkdown(c, rep.BodyText)
							}).Style(style.Width(style.Fill))
						}
						ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
							ui.TextInput(m.ThreadReplyInput).
								Placeholder("回复此话题，回车发送…").
								OnSubmit(m.SendThreadReplyAsync).
								Style(style.Width(style.Fill), style.Height(34))
							ui.Row().Style(style.Gap(tinadecui.Space(2))).Children(func() {
								tinadecui.ButtonWith(c, "发送回复", tinadecui.ButtonOptions{
									Variant: tinadecui.ButtonPrimary,
									Size:    tinadecui.SizeSM,
									OnClick: m.SendThreadReplyAsync,
								})
								tinadecui.ButtonWith(c, "返回面板", tinadecui.ButtonOptions{
									Variant: tinadecui.ButtonGhost,
									Size:    tinadecui.SizeSM,
									OnClick: m.CloseThread,
								})
							})
						})
					})
					return
				}

				ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(3))).Children(func() {
					tinadecui.SectionCard(c, "实时状态", "MyGo 原生客户端 · 官方统一认证", nil, func() {
						tone := tinadecui.ToneWarning
						label := "等待长连"
						if m.WSConnected {
							tone = tinadecui.ToneSuccess
							label = "WebSocket 已连接"
						}
						tinadecui.Badge(c, label, tone)
					})
					if conv := m.ActiveConversation(); conv != nil && !sdk.IsGlobalDMID(conv.ID) {
						tinadecui.SectionCard(c, "群名称、公告与群头像", "修改后实时同步至所有在线成员", nil, func() {
							ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
									m.renderRealAvatar(c, t, m.ConversationAvatarURL(*conv), conv.Title, 38, false)
									tinadecui.ButtonWith(c, "选择本地图片上传群头像…", tinadecui.ButtonOptions{
										Variant: tinadecui.ButtonSecondary,
										Size:    tinadecui.SizeSM,
										OnClick: m.PickAndUploadGroupAvatarAsync,
									})
								})
								ui.TextInput(m.GroupTitleInput).
									Placeholder("群聊名称").
									Style(style.Width(style.Fill), style.Height(34))
								ui.TextInput(m.GroupTopicInput).
									Placeholder("群公告 / 主题说明（可选）").
									OnSubmit(m.SaveGroupSettingsAsync).
									Style(style.Width(style.Fill), style.Height(34))
								tinadecui.ButtonWith(c, "保存群名称与公告", tinadecui.ButtonOptions{
									Variant:   tinadecui.ButtonPrimary,
									Size:      tinadecui.SizeSM,
									FullWidth: true,
									OnClick:   m.SaveGroupSettingsAsync,
								})
							})
						})
					}
					tinadecui.SectionCard(c, "快捷跳转", "", nil, func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
							tinadecui.ButtonWith(c, "打开收件箱与 @我", tinadecui.ButtonOptions{
								Variant:   tinadecui.ButtonSecondary,
								Size:      tinadecui.SizeSM,
								Icon:      tinadecui.IconSparkles,
								FullWidth: true,
								OnClick: func() {
									m.ShellState.SelectSection("inbox")
									m.RefreshInboxAsync()
									m.bumpLocked()
								},
							})
							tinadecui.ButtonWith(c, "打开 Agent 任务看板", tinadecui.ButtonOptions{
								Variant:   tinadecui.ButtonSecondary,
								Size:      tinadecui.SizeSM,
								Icon:      iconKanban,
								FullWidth: true,
								OnClick: func() {
									m.StageMode = "board"
									m.RefreshBoardAsync()
									m.bumpLocked()
								},
							})
							tinadecui.ButtonWith(c, "打开通讯录与 AI 伙伴", tinadecui.ButtonOptions{
								Variant:   tinadecui.ButtonSecondary,
								Size:      tinadecui.SizeSM,
								Icon:      iconContacts,
								FullWidth: true,
								OnClick: func() {
									m.ShellState.SelectSection("contacts")
									m.bumpLocked()
								},
							})
							tinadecui.ButtonWith(c, "官方频道 / 接入自部署", tinadecui.ButtonOptions{
								Variant:   tinadecui.ButtonSecondary,
								Size:      tinadecui.SizeSM,
								Icon:      tinadecui.IconCloud,
								FullWidth: true,
								OnClick: func() {
									m.ShellState.SelectSection("channels")
									m.bumpLocked()
								},
							})
						})
					})
				})
			})
		},
	})
}
