package app

import (
	"fmt"
	"strings"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

var (
	iconKanban   = tinadecui.ParseIcon(`<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M8 7v7"/><path d="M12 7v4"/><path d="M16 7v9"/>`)
	iconContacts = tinadecui.ParseIcon(`<path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/>`)
	iconBot      = tinadecui.ParseIcon(`<path d="M12 8V4H8"/><rect width="16" height="12" x="4" y="8" rx="2"/><path d="M2 14h2"/><path d="M20 14h2"/><path d="M15 13v2"/><path d="M9 13v2"/>`)
	iconPhone    = tinadecui.ParseIcon(`<rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/>`)
)

// Render mounts the entire reactive TinadecDenv Native UI inside a MyGo ui.View.
func (m *AppModel) Render() {
	c := ui.Current()
	ui.DynamicOn(m.Rev.Get, func(int) {
		tokens := tinadecui.TokensFor(m.ThemeMode, tinadecui.AccentZinc)
		tinadecui.ApplyTheme(c, tokens)

		if !m.Authenticated {
			m.renderAuthGate(c, tokens)
			return
		}
		if m.MobileMode {
			m.renderMobileShell(c, tokens)
			return
		}
		m.renderDesktopShell(c, tokens)
	})
}

func (m *AppModel) renderAuthGate(c *ui.Context, t tinadecui.Tokens) {
	ui.Column().Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Background(t.Canvas),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Padding(tinadecui.Space(5)),
	).Children(func() {
		ui.ScrollView().Style(
			style.Width(460),
			style.MaxWidth(style.Fill),
		).Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(6)),
				style.Gap(tinadecui.Space(4)),
				style.Radius(tinadecui.RadiusIsland),
				style.Background(t.Panel),
				style.BorderWidth(1),
				style.BorderColor(t.BorderCard),
			).Children(func() {
				// Header row
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(3))).Children(func() {
					tinadecui.AvatarWith(c, tinadecui.AvatarProps{Name: "TD", Size: 38, Solid: true})
					ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
						ui.Text("TinadecDenv").Style(
							style.FontSize(t.Type.PageTitle-4),
							style.FontWeight(style.Bold),
							style.TextColor(t.TextPrimary),
						)
						ui.Text("纯 Go MyGo 原生全平台客户端").Style(
							style.FontSize(t.Type.Meta),
							style.TextColor(t.TextMuted),
						)
					})
					tinadecui.IconButton(c, tinadecui.IconMoon, "切换浅色/深色主题", m.ToggleTheme)
					tinadecui.IconButton(c, iconPhone, "切换桌面/手机布局预览", m.ToggleMobilePreview)
				})

				// Preset server entries
				ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
					ui.Text("1. 选择预设服务器入口").Style(
						style.FontSize(t.Type.Compact),
						style.FontWeight(style.Semibold),
						style.TextColor(t.TextSecondary),
					)
					ui.Row().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
						for _, p := range sdk.DefaultPresets() {
							p := p
							active := strings.TrimRight(m.ServerInput.Peek(), "/") == p.URL
							variant := tinadecui.ButtonSecondary
							if active {
								variant = tinadecui.ButtonPrimary
							}
							icon := tinadecui.IconCloud
							if p.ID == "local" {
								icon = tinadecui.IconTerminal
							}
							tinadecui.ButtonWith(c, p.Label, tinadecui.ButtonOptions{
								Variant: variant,
								Size:    tinadecui.SizeSM,
								Icon:    icon,
								OnClick: func() { m.SelectPreset(p.URL) },
							})
						}
					})
				})

				// Server URL + Probe
				ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
					ui.Text("2. 服务端地址").Style(
						style.FontSize(t.Type.Compact),
						style.FontWeight(style.Semibold),
						style.TextColor(t.TextSecondary),
					)
					ui.Row().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2)), style.Align(style.Center)).Children(func() {
						ui.TextInput(m.ServerInput).
							Placeholder("https://denv.lincube.top 或 http://127.0.0.1:8090").
							Style(style.Grow(1), style.Height(36))
						tinadecui.ButtonWith(c, "检测连通性", tinadecui.ButtonOptions{
							Variant: tinadecui.ButtonOutline,
							Size:    tinadecui.SizeSM,
							Icon:    tinadecui.IconActivity,
							OnClick: func() { m.ProbeServerAsync(m.ServerInput.Peek()) },
						})
					})
					if m.StatusMessage != "" {
						tinadecui.Badge(c, m.StatusMessage, tinadecui.ToneSuccess)
					}
					if m.ErrorMessage != "" {
						tinadecui.Badge(c, m.ErrorMessage, tinadecui.ToneDanger)
					}
				})

				// Credentials
				ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
					ui.Text("3. 登录账号").Style(
						style.FontSize(t.Type.Compact),
						style.FontWeight(style.Semibold),
						style.TextColor(t.TextSecondary),
					)
					ui.TextInput(m.IdentInput).
						Placeholder("用户名或邮箱").
						Style(style.Width(style.Fill), style.Height(36))
					ui.TextInput(m.PasswordInput).
						Password(true).
						Placeholder("密码").
						OnSubmit(m.SignInAsync).
						Style(style.Width(style.Fill), style.Height(36))
				})

				// Submit CTA
				label := "登录并进入协作空间"
				if m.Busy {
					label = "正在登录…"
				}
				tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{
					Variant:   tinadecui.ButtonPrimary,
					Size:      tinadecui.SizeLG,
					FullWidth: true,
					Disabled:  m.Busy,
					OnClick:   m.SignInAsync,
				})
			})
		})
	})
}

func (m *AppModel) renderDesktopShell(c *ui.Context, t tinadecui.Tokens) {
	tinadecui.Shell(c, tinadecui.ShellProps{
		SidebarCollapsed: m.ShellState.SidebarCollapsed,
		InspectorOpen:    m.ShellState.InspectorOpen,
		Rail: func() {
			tinadecui.NavRail(c, tinadecui.NavRailProps{
				BrandText:    "TD",
				BrandTooltip: "TinadecDenv",
				ActiveID:     m.ShellState.ActiveSection,
				Items: []tinadecui.NavRailItem{
					{ID: "messages", Label: "消息", Icon: tinadecui.IconMessage, Shortcut: "Ctrl+1"},
					{ID: "board", Label: "Agent 看板", Icon: iconKanban, Shortcut: "Ctrl+2"},
					{ID: "contacts", Label: "通讯录与伙伴", Icon: iconContacts, Shortcut: "Ctrl+3"},
					{ID: "settings", Label: "设置", Icon: tinadecui.IconSettings, Shortcut: "Ctrl+4"},
				},
				OnSelect: func(id string) {
					m.ShellState.SelectSection(id)
					if id == "board" {
						m.RefreshBoardAsync()
					}
					m.bumpLocked()
				},
				Bottom: func() {
					tinadecui.RailActionButton(c, iconPhone, "预览手机底部 Tab 模式", m.MobileMode, m.ToggleMobilePreview)
					tinadecui.RailActionButton(c, tinadecui.IconMoon, "切换浅色/深色主题", m.ThemeMode.IsDark(), m.ToggleTheme)
				},
			})
		},
		Sidebar: func() {
			m.renderDesktopSidebar(c, t)
		},
		Main: func() {
			m.renderMainStage(c, t, false)
		},
		Inspector: func() {
			m.renderInspector(c, t)
		},
	})
}

func (m *AppModel) renderDesktopSidebar(c *ui.Context, t tinadecui.Tokens) {
	convs := m.FilteredConversations()
	items := make([]tinadecui.SubSidebarItem, 0, len(convs))
	for _, conv := range convs {
		icon := tinadecui.IconMessage
		if conv.Kind == protocol.ConversationKindMemberDM {
			icon = tinadecui.IconUser
		} else if conv.Kind == protocol.ConversationKindAgentDM {
			icon = iconBot
		}
		items = append(items, tinadecui.SubSidebarItem{
			ID:    conv.ID,
			Label: conv.Title,
			Icon:  icon,
			Count: ConversationUnreadCount(conv),
		})
	}
	if len(items) == 0 {
		items = append(items, tinadecui.SubSidebarItem{
			ID:       "_empty",
			Label:    "暂无会话（点击刷新）",
			Icon:     tinadecui.IconRefresh,
			Disabled: true,
		})
	}

	tinadecui.SubSidebar(c, tinadecui.SubSidebarProps{
		Title:     "TinadecDenv",
		Subtitle:  m.client.BaseURL(),
		Collapsed: m.ShellState.SidebarCollapsed,
		ActiveID:  m.ActiveConvID,
		OnToggle: func() {
			m.ShellState.ToggleSidebar()
			m.bumpLocked()
		},
		OnSelect: func(id string) {
			switch id {
			case "_empty":
				return
			case "_nav_contacts":
				m.ShellState.SelectSection("contacts")
				m.bumpLocked()
			case "_nav_board":
				m.ShellState.SelectSection("board")
				m.RefreshBoardAsync()
				m.bumpLocked()
			default:
				m.SelectConversation(id)
			}
		},
		Groups: []tinadecui.SubSidebarGroup{
			{
				Title: "快捷入口",
				Items: []tinadecui.SubSidebarItem{
					{ID: "_nav_contacts", Label: "通讯录与 AI 伙伴", Icon: iconContacts, Count: len(m.Members) + len(m.Agents)},
					{ID: "_nav_board", Label: "频道 Agent 看板", Icon: iconKanban, Count: len(m.WorkItems)},
				},
			},
			{
				Title: "会话列表",
				Items: items,
			},
		},
		Footer: func() {
			tinadecui.ButtonWith(c, "刷新工作区", tinadecui.ButtonOptions{
				Variant:   tinadecui.ButtonGhost,
				Size:      tinadecui.SizeSM,
				Icon:      tinadecui.IconRefresh,
				FullWidth: true,
				OnClick:   m.RefreshWorkspaceAsync,
			})
		},
	})
}

func (m *AppModel) renderMobileShell(c *ui.Context, t tinadecui.Tokens) {
	ui.Column().Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Background(t.Canvas),
	).Children(func() {
		// Main content area fills viewport above bottom tab bar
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
					m.renderSettingsView(c, t, true)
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
		Title:    "消息",
		Subtitle: m.client.BaseURL(),
		Trailing: func() {
			tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新", m.RefreshWorkspaceAsync)
			tinadecui.IconButton(c, tinadecui.IconSidebar, "切回桌面三栏", m.ToggleMobilePreview)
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
					Description: "前往「通讯录」向成员或 AI 伙伴发起对话，或点击刷新同步服务端数据。",
					ActionLabel: "刷新会话",
					OnAction:    m.RefreshWorkspaceAsync,
				})
				return
			}
			for _, conv := range convs {
				conv := conv
				ui.Row().
					Style(
						style.Width(style.Fill),
						style.MinHeight(56),
						style.Padding(tinadecui.Space(2)+2, tinadecui.Space(3)),
						style.Gap(tinadecui.Space(3)),
						style.Align(style.Center),
						style.Radius(tinadecui.RadiusCard),
						style.Background(t.Panel),
						style.Cursor(style.CursorPointer),
					).
					Role(ui.RoleButton).
					Focusable().
					OnClick(func() { m.SelectConversation(conv.ID) }).
					Children(func() {
						tinadecui.Avatar(c, conv.Title, 38)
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

	ui.Row().Style(
		style.Width(style.Fill),
		style.MinHeight(58),
		style.Padding(tinadecui.Space(1)+2, tinadecui.Space(2)),
		style.Background(t.Panel),
		style.BorderWidth(1, 0, 0, 0),
		style.BorderColor(t.BorderCard),
		style.Align(style.Center),
		style.Shrink(0),
	).Children(func() {
		for _, tb := range tabs {
			tb := tb
			active := m.MobileTab == tb.id
			fg := t.TextMuted
			weight := style.Medium
			if active {
				fg = t.TextPrimary
				weight = style.Semibold
			}
			ui.Column().
				Style(
					style.Grow(1),
					style.Basis(0),
					style.MinHeight(46),
					style.Align(style.Center),
					style.Justify(style.Center),
					style.Gap(3),
					style.Radius(tinadecui.RadiusControlMD),
					style.Cursor(style.CursorPointer),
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
}

func (m *AppModel) renderMainStage(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	if !isMobile {
		switch m.ShellState.ActiveSection {
		case "board":
			m.renderBoardView(c, t, false)
			return
		case "contacts":
			m.renderContactsView(c, t, false)
			return
		case "settings":
			m.renderSettingsView(c, t, false)
			return
		}
	}

	conv := m.ActiveConversation()
	title := "TinadecDenv"
	if conv != nil {
		title = conv.Title
	}
	sub := "实时连接中"
	if m.WSConnected {
		sub = "WebSocket 已连接"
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

		// Message stream
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(3), tinadecui.Space(4)),
				style.Gap(tinadecui.Space(3)),
			).Children(func() {
				if conv == nil {
					tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
						Icon:        tinadecui.IconMessage,
						Title:       "选择一个会话开始协作",
						Description: "从左侧列表选择群聊或私聊，或点击顶部「看板」查看当前频道 Agent 任务进度。",
					})
					return
				}
				if len(m.Messages) == 0 {
					tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
						Icon:        tinadecui.IconSparkles,
						Title:       "暂无消息",
						Description: "在下方输入内容开始对话，或 @AI 伙伴派发任务。",
					})
					return
				}
				for _, msg := range m.Messages {
					msg := msg
					author := msg.SenderID
					if m.SelfUser != nil && msg.SenderID == m.SelfUser.ID {
						author = m.SelfUser.DisplayName
						if author == "" {
							author = "我"
						}
					}
					ui.Column().Style(
						style.Width(style.Fill),
						style.Padding(tinadecui.Space(3)),
						style.Gap(tinadecui.Space(1)+2),
						style.Radius(tinadecui.RadiusCard),
						style.Background(t.Panel),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
							tinadecui.Avatar(c, author, 24)
							ui.Text(author).Style(
								style.FontSize(t.Type.Compact),
								style.FontWeight(style.Semibold),
								style.TextColor(t.TextPrimary),
							)
						})
						tinadecui.RichMarkdown(c, msg.BodyText)
					})
				}
			})
		})

		// Composer bar
		if conv != nil {
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(2)+2, tinadecui.Space(3)),
				style.Gap(tinadecui.Space(2)),
				style.Align(style.Center),
				style.Background(t.Panel),
				style.BorderWidth(1, 0, 0, 0),
				style.BorderColor(t.BorderCard),
				style.Shrink(0),
			).Children(func() {
				ui.TextInput(m.ComposerInput).
					Placeholder("输入消息或 @AI 伙伴，回车发送…").
					OnSubmit(m.SendMessageAsync).
					Style(style.Grow(1), style.Height(38))
				tinadecui.ButtonWith(c, "发送", tinadecui.ButtonOptions{
					Variant: tinadecui.ButtonPrimary,
					Size:    tinadecui.SizeMD,
					Icon:    tinadecui.IconSend,
					OnClick: m.SendMessageAsync,
				})
			})
		}
	})
}

func (m *AppModel) renderBoardView(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
			Title:    "频道 Agent 任务看板",
			Subtitle: fmt.Sprintf("共 %d 项任务 / %d 条活跃线程", len(m.WorkItems), len(m.WorkThreads)),
			Trailing: func() {
				tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新看板", m.RefreshBoardAsync)
			},
		})
		m.renderBoardBody(c, t, isMobile)
	})
}

func (m *AppModel) renderBoardBody(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	// Quick task create bar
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
		// Mobile status pill bar + single vertical list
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
					m.renderBoardColumnCards(c, t, queue, "in_progress", "开始执行")
				case "review":
					m.renderBoardColumnCards(c, t, review, "done", "确认完成")
				case "done":
					m.renderBoardColumnCards(c, t, done, "", "")
				default:
					m.renderBoardColumnCards(c, t, running, "in_review", "送人工确认")
				}
			})
		})
		return
	}

	// Desktop 4-column Agent Kanban board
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

				tinadecui.SectionCard(c, "AI 伙伴", "频道中已接入的智能体伙伴", nil, func() {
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

func (m *AppModel) renderSettingsView(c *ui.Context, t tinadecui.Tokens, isMobile bool) {
	name := "User"
	handle := ""
	if m.SelfUser != nil {
		if m.SelfUser.DisplayName != "" {
			name = m.SelfUser.DisplayName
		}
		handle = "@" + m.SelfUser.Handle
	}

	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
			Title:    "我与客户端设置",
			Subtitle: m.client.BaseURL(),
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(3), tinadecui.Space(4)),
				style.Gap(tinadecui.Space(3)),
			).Children(func() {
				tinadecui.SectionCard(c, name, handle, nil, func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
						tinadecui.ButtonWith(c, "切换浅色/深色主题", tinadecui.ButtonOptions{
							Variant: tinadecui.ButtonSecondary,
							Size:    tinadecui.SizeSM,
							Icon:    tinadecui.IconMoon,
							OnClick: m.ToggleTheme,
						})
						modeLabel := "切换手机布局预览"
						if m.MobileMode {
							modeLabel = "切回桌面三栏布局"
						}
						tinadecui.ButtonWith(c, modeLabel, tinadecui.ButtonOptions{
							Variant: tinadecui.ButtonSecondary,
							Size:    tinadecui.SizeSM,
							Icon:    iconPhone,
							OnClick: m.ToggleMobilePreview,
						})
					})
				})

				tinadecui.OverviewReceipt(c, []tinadecui.ReceiptItem{
					{Label: "后端服务", Value: m.client.BaseURL(), Tone: tinadecui.ToneNeutral, Icon: tinadecui.IconServer},
					{Label: "会话数", Value: fmt.Sprintf("%d", len(m.Conversations)), Tone: tinadecui.ToneNeutral, Icon: tinadecui.IconMessage},
					{Label: "看板任务", Value: fmt.Sprintf("%d", len(m.WorkItems)), Tone: tinadecui.ToneInfo, Icon: iconKanban},
				})

				tinadecui.ButtonWith(c, "退出登录并切换服务器", tinadecui.ButtonOptions{
					Variant:   tinadecui.ButtonDanger,
					Size:      tinadecui.SizeMD,
					FullWidth: isMobile,
					OnClick:   m.SignOut,
				})
			})
		})
	})
}

func (m *AppModel) renderInspector(c *ui.Context, t tinadecui.Tokens) {
	tinadecui.InspectorPanel(c, tinadecui.InspectorPanelProps{
		Title:    "频道概览",
		Subtitle: m.client.BaseURL(),
		Open:     m.ShellState.InspectorOpen,
		OnClose: func() {
			m.ShellState.CloseInspector()
			m.bumpLocked()
		},
		Body: func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(3))).Children(func() {
				tinadecui.SectionCard(c, "实时状态", "MyGo Native GPU 客户端", nil, func() {
					tone := tinadecui.ToneWarning
					label := "等待长连"
					if m.WSConnected {
						tone = tinadecui.ToneSuccess
						label = "WebSocket 已连接"
					}
					tinadecui.Badge(c, label, tone)
				})
				tinadecui.SectionCard(c, "快捷跳转", "", nil, func() {
					ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(2))).Children(func() {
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
					})
				})
			})
		},
	})
}
