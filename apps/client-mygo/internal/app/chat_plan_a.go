package app

import (
	"fmt"
	"strings"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// renderChatStagePlanA renders the Plan A (Feishu / Slack / Discord / Hifox) chat stream
// inside Tinadec's authentic Floating Island + Borderless Tonal Card + 120fps GPU Spring Motion system:
//   - Immersive Canvas message stream with 5-minute same-author grouping & floating Date Pills
//   - Zero permanent button clutter & zero signal rebuilds on hover: uses native MyGo Group() + GroupHover()
//     + tinadecui.SpringMicro to smoothly glide in the floating island action pill at 120fps!
//   - Native Right-Click ContextMenu on every message row
//   - Real ui.Image avatars & rounded hover-lifting inline image cards (click -> Apple-style LightboxOverlay)
//   - Borderless tonal Island cards for inline Hifox HITL approvals & floating Island multiline Composer
func (m *AppModel) renderChatStagePlanA(c *ui.Context, t tinadecui.Tokens, conv *protocol.ConversationDto, isMobile bool) {
	chatStage := ui.Column().
		Style(
			style.Width(style.Fill),
			style.Grow(1),
			style.MinHeight(0),
			style.Position(style.Relative),
		)

	if conv != nil && !sdk.IsGlobalDMID(conv.ID) {
		chatStage.
			OnFileDragOver(func(over bool) {
				m.DragOverChat.Set(over)
			}).
			OnFileDrop(func(files []string) {
				m.DragOverChat.Set(false)
				m.UploadFilesFromPathsAsync(files)
			})
	}

	chatStage.Children(func() {
		// Animated Floating Drag-and-Drop Dropzone Island
		ui.DynamicOn(m.DragOverChat.Get, func(over bool) {
			if !over {
				return
			}
			ui.Column().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(2), tinadecui.Space(4), 0),
				style.Shrink(0),
				style.Enter(style.Opacity(0), style.Y(-8), style.Scale(0.97)),
				style.Exit(style.Opacity(0), style.Y(-6), style.Scale(0.98)),
				ui.Animate(&ui.Transition{Animation: tinadecui.SpringSnappy, Opacity: true, Pose: true}),
			).Children(func() {
				tinadecui.IslandWith(c, tinadecui.IslandOptions{
					Padding:    tinadecui.Space(2) + 2,
					Radius:     tinadecui.RadiusIsland,
					Background: t.Panel,
				}, func() {
					ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Align(style.Center)).Children(func() {
						ui.Text("松开鼠标即可上传图片或文件到当前会话").Style(
							style.FontSize(12.5),
							style.FontWeight(style.Semibold),
							style.TextColor(t.TextPrimary),
						)
					})
				}).Style(style.Width(style.Fill))
			})
		})

		// Region-scoped message timeline (rebuilds ONLY when TimelineRev changes — composer stays focused!)
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.DynamicOn(m.TimelineRev.Get, func(int) {
				ui.Column().Style(
					style.Width(style.Fill),
					style.Padding(tinadecui.Space(3), tinadecui.Space(3), tinadecui.Space(4)),
					style.Gap(2),
				).Children(func() {
					if conv == nil {
						tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
							Icon:        tinadecui.IconMessage,
							Title:       "选择一个会话开始协作",
							Description: "按 Ctrl+K 极速搜索并跳转任意频道、会话、成员或看板任务。",
						})
						return
					}
					if len(m.Messages) == 0 {
						tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
							Icon:        tinadecui.IconSparkles,
							Title:       "开始新对话",
							Description: "Enter 发送、Shift+Enter 换行；可直接拖拽文件或图片到此处上传。",
						})
						return
					}

					var prevDay string
					for idx, msg := range m.Messages {
						curDay := calendarDayKey(msg.CreatedAt)
						if curDay != "" && curDay != prevDay {
							m.renderDateDividerPlanA(c, t, formatDateDividerLabel(msg.CreatedAt))
							prevDay = curDay
						}
						grouped := idx > 0 && shouldGroupWithPrev(m.Messages[idx-1], msg)
						m.renderMessageRowPlanA(c, t, msg, grouped, isMobile)
					}
				})
			})
		})

		// Floating Island Multiline Composer (stays mounted while messages stream in!)
		if conv != nil {
			m.renderComposerPlanA(c, t, conv)
		}
	})
}

func (m *AppModel) renderDateDividerPlanA(c *ui.Context, t tinadecui.Tokens, label string) {
	ui.Row().Style(
		style.Width(style.Fill),
		style.Padding(tinadecui.Space(3), tinadecui.Space(4), tinadecui.Space(2)),
		style.Align(style.Center),
		style.Justify(style.Center),
	).Children(func() {
		tinadecui.IslandWith(c, tinadecui.IslandOptions{
			Radius:     tinadecui.RadiusPill,
			Background: t.Panel,
		}, func() {
			ui.Text(label).Style(
				style.Padding(3, 12),
				style.FontSize(11),
				style.FontWeight(style.Medium),
				style.TextColor(t.TextMuted),
			)
		})
	})
}

func (m *AppModel) renderMessageRowPlanA(c *ui.Context, t tinadecui.Tokens, msg protocol.MessageDto, grouped bool, isMobile bool) {
	author := m.AuthorDisplayName(msg.SenderID)
	avatarURL := m.AuthorAvatarURL(msg.SenderID)
	isOwn := m.SelfUser != nil && msg.SenderID == m.SelfUser.ID
	isAgent := msg.SenderKind == protocol.MessageSenderKindAgent
	recalled := IsMessageRecalled(msg)
	pinned := IsMessagePinned(msg)
	edited := IsMessageEdited(msg)
	reactions := MessageReactions(msg)
	outbox, isOutbox := m.OutboxStatusFor(msg.ID)
	clockStr := formatMessageClock(msg.CreatedAt)
	approvalCard := extractInlineApprovalCard(msg)

	topPad := float32(8)
	if grouped {
		topPad = 3
	}

	// Native MyGo Group() + Hover + Enter micro-animation (ZERO Go signal rebuilds on hover!)
	row := ui.Row().
		Key("msg-"+msg.ID).
		Group().
		Style(
			style.Width(style.Fill),
			style.Padding(topPad, tinadecui.Space(3), 5, tinadecui.Space(3)),
			style.Gap(tinadecui.Space(3)),
			style.Align(style.Start),
			style.Radius(tinadecui.RadiusCard),
			style.Background(style.Transparent),
			style.Position(style.Relative),
			style.Hover(style.Background(t.Panel)),
			style.Enter(style.Opacity(0), style.Y(6)),
			ui.Animate(&ui.Transition{
				Animation: tinadecui.SpringMicro,
				Colors:    true,
				Opacity:   true,
				Pose:      true,
			}),
		)

	// Native Right-Click Context Menu on EVERY non-recalled message
	if !recalled && !isOutbox {
		msgCopy := msg
		row.ContextMenu(func(menu *ui.Menu) {
			if !sdk.IsGlobalDMID(msgCopy.ConversationID) {
				menu.Submenu("快捷表态", func(sub *ui.Menu) {
					for _, em := range []string{"👍", "❤️", "😂", "🎉", "🚀", "👀"} {
						em := em
						sub.Item(em).OnClick(func() { m.ToggleReactionAsync(msgCopy.ID, em) })
					}
				})
				menu.Item("引用回复").OnClick(func() { m.BeginReply(msgCopy) })
				menu.Item("在话题中回复").OnClick(func() { m.OpenThreadAsync(msgCopy) })
				menu.Item("转为看板任务").OnClick(func() { m.CreateTaskFromMessageAsync(msgCopy) })
				menu.Separator()
				pinText := "置顶消息"
				if pinned {
					pinText = "取消置顶"
				}
				menu.Item(pinText).OnClick(func() { m.TogglePinMessageAsync(msgCopy) })
				if isOwn {
					menu.Separator()
					menu.Item("编辑消息").OnClick(func() { m.BeginEdit(msgCopy) })
					menu.Item("撤回 / 删除").Danger().OnClick(func() { m.RecallMessageAsync(msgCopy) })
				}
			} else {
				menu.Item("引用回复").OnClick(func() { m.BeginReply(msgCopy) })
			}
		})
	}

	row.Children(func() {
		// Left 34px Avatar Gutter (avatar on first message, GPU-animated GroupHover clock on grouped rows)
		ui.Column().Style(
			style.Width(34),
			style.Align(style.Center),
			style.Padding(2, 0, 0, 0),
			style.Shrink(0),
		).Children(func() {
			if !grouped {
				m.renderRealAvatar(c, t, avatarURL, author, 32, !isAgent)
			} else if clockStr != "" {
				ui.Text(clockStr).Style(
					style.FontSize(10),
					style.TextColor(t.TextMuted),
					style.Opacity(0),
					style.GroupHover(style.Opacity(0.85)),
					ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro, Opacity: true}),
				)
			}
		})

		// Right Content Column (unified left-aligned Plan A)
		ui.Column().Style(
			style.Grow(1),
			style.MinWidth(0),
			style.Gap(4),
		).Children(func() {
			if !grouped {
				ui.Row().Style(
					style.Width(style.Fill),
					style.Align(style.Center),
					style.Gap(tinadecui.Space(2)),
				).Children(func() {
					ui.Text(author).Style(
						style.FontSize(13),
						style.FontWeight(style.Semibold),
						style.TextColor(t.TextPrimary),
					)
					if isAgent {
						tinadecui.Badge(c, "AI", tinadecui.ToneInfo)
					}
					if clockStr != "" {
						ui.Text(clockStr).Style(
							style.FontSize(11),
							style.TextColor(t.TextMuted),
						)
					}
					if edited && !recalled {
						ui.Text("已编辑").Style(
							style.FontSize(10.5),
							style.TextColor(t.TextMuted),
						)
					}
					if pinned && !recalled {
						tinadecui.Badge(c, "置顶", tinadecui.ToneWarning)
					}
					if isOutbox {
						if outbox.Status == core.OutboxSending {
							ui.Text("发送中…").Style(
								style.FontSize(11),
								style.TextColor(t.TextMuted),
							)
						} else if outbox.Status == core.OutboxFailed {
							tinadecui.Badge(c, "发送失败", tinadecui.ToneDanger)
							localID := outbox.LocalID
							m.renderMiniMsgAction(c, t, "重试", func() { m.RetryOutboxMessageAsync(localID) })
							m.renderMiniMsgAction(c, t, "删除", func() { m.DiscardOutboxMessage(localID) })
						}
					}
				})
			} else if isOutbox && outbox.Status == core.OutboxFailed {
				ui.Row().Style(style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
					tinadecui.Badge(c, "发送失败", tinadecui.ToneDanger)
					localID := outbox.LocalID
					m.renderMiniMsgAction(c, t, "重试", func() { m.RetryOutboxMessageAsync(localID) })
					m.renderMiniMsgAction(c, t, "删除", func() { m.DiscardOutboxMessage(localID) })
				})
			}

			// Quoted reply subtle tonal pill
			if !recalled && msg.ReplyToID != nil && strings.TrimSpace(*msg.ReplyToID) != "" {
				quoteText := "引用消息"
				if parent := m.MessageByID(*msg.ReplyToID); parent != nil {
					quoteText = m.AuthorDisplayName(parent.SenderID) + ": " + parent.BodyText
				}
				ui.Row().Style(
					style.Padding(4, 10),
					style.Radius(tinadecui.RadiusControl),
					style.Background(t.Raised),
				).Children(func() {
					ui.Text("↳ "+quoteText).Style(
						style.FontSize(11.5),
						style.TextColor(t.TextMuted),
						style.MaxLines(1),
					)
				})
			}

			// Message body / Recalled / Inline Hifox HITL Approval Island Card
			if recalled {
				ui.Text("此消息已撤回").Style(
					style.FontSize(12.5),
					style.TextColor(t.TextMuted),
				)
			} else if approvalCard != nil {
				m.renderInlineApprovalCardPlanA(c, t, approvalCard)
			} else {
				if strings.TrimSpace(msg.BodyText) != "" {
					tinadecui.RichMarkdown(c, msg.BodyText)
				}
				if atts := MessageAttachments(msg); len(atts) > 0 {
					m.renderAttachmentsPlanA(c, t, atts)
				}
			}

			// Compact Emoji Reaction Pills
			if !recalled && len(reactions) > 0 {
				ui.Row().Style(style.Gap(5), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
					for _, r := range reactions {
						r := r
						tinadecui.TagPill(c, fmt.Sprintf("%s %d", r.Emoji, r.Count), false, func() {
							m.ToggleReactionAsync(msg.ID, r.Emoji)
						})
					}
				})
			}
		})

		// 120fps GPU-Animated Feishu/Slack/Discord Floating Island Action Pill (GroupHover -> smooth spring glide!)
		if !recalled && !isOutbox && !isMobile && !sdk.IsGlobalDMID(msg.ConversationID) {
			msgCopy := msg
			tinadecui.IslandWith(c, tinadecui.IslandOptions{
				Radius:     tinadecui.RadiusControlMD,
				Background: t.Panel,
			}, func() {
				ui.Row().Style(
					style.Padding(3, 5),
					style.Gap(2),
					style.Align(style.Center),
				).Children(func() {
					m.renderMiniMsgAction(c, t, "👍", func() { m.ToggleReactionAsync(msgCopy.ID, "👍") })
					m.renderMiniMsgAction(c, t, "❤️", func() { m.ToggleReactionAsync(msgCopy.ID, "❤️") })
					m.renderMiniMsgAction(c, t, "🚀", func() { m.ToggleReactionAsync(msgCopy.ID, "🚀") })
					ui.Box().Style(style.Width(1), style.Height(12), style.Background(t.BorderMuted), style.Margin(0, 2))
					m.renderMiniMsgAction(c, t, "引用", func() { m.BeginReply(msgCopy) })
					m.renderMiniMsgAction(c, t, "话题", func() { m.OpenThreadAsync(msgCopy) })
					m.renderMiniMsgAction(c, t, "转任务", func() { m.CreateTaskFromMessageAsync(msgCopy) })
					if isOwn {
						m.renderMiniMsgAction(c, t, "编辑", func() { m.BeginEdit(msgCopy) })
						m.renderMiniMsgAction(c, t, "撤回", func() { m.RecallMessageAsync(msgCopy) })
					}
				})
			}).Style(
				style.Position(style.Absolute),
				style.Top(-12),
				style.Right(12),
				style.Opacity(0),
				style.Y(4),
				style.Scale(0.96),
				style.GroupHover(style.Opacity(1), style.Y(0), style.Scale(1)),
				ui.Animate(&ui.Transition{
					Animation: tinadecui.SpringMicro,
					Opacity:   true,
					Pose:      true,
				}),
			)
		}
	})
}

func (m *AppModel) renderAttachmentsPlanA(c *ui.Context, t tinadecui.Tokens, atts []AttachmentSummary) {
	ui.Row().Style(style.Gap(tinadecui.Space(2)), style.Align(style.Center), style.Padding(4, 0, 2, 0)).Children(func() {
		for _, att := range atts {
			att := att
			if isImageAttachment(att) && strings.TrimSpace(att.URL) != "" {
				ui.DynamicOn(m.MediaRev.Get, func(int) {
					if bmp := m.GetOrFetchBitmap(att.URL); bmp != nil {
						tinadecui.IslandWith(c, tinadecui.IslandOptions{
							Radius:     tinadecui.RadiusIsland,
							Background: t.Panel,
						}, func() {
							ui.Image(bmp).
								Fit(ui.Cover).
								Style(style.Width(232), style.Height(152), style.Radius(tinadecui.RadiusIsland))
						}).
							Style(
								style.Cursor(style.CursorPointer),
								style.Hover(style.Y(-2), style.Scale(1.015)),
								style.Pressed(style.Scale(0.985)),
								ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
							).
							Role(ui.RoleButton).
							OnClick(func() { m.OpenLightbox(att.URL, att.Name) })
						return
					}
					tinadecui.Badge(c, "图片: "+att.Name, tinadecui.ToneNeutral)
				})
			} else {
				tinadecui.Badge(c, "附件: "+att.Name, tinadecui.ToneNeutral)
			}
		}
	})
}

func (m *AppModel) renderInlineApprovalCardPlanA(c *ui.Context, t tinadecui.Tokens, card *InlineApprovalCardView) {
	// Borderless tonal floating card (authentic Tinadec Card design)
	tinadecui.IslandWith(c, tinadecui.IslandOptions{
		Padding:    tinadecui.Space(3) + 2,
		Gap:        tinadecui.Space(2),
		Radius:     tinadecui.RadiusIsland,
		Background: t.Panel,
	}, func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
			tinadecui.Badge(c, "AI 审批请求", tinadecui.ToneWarning)
			if card.RiskLevel != "" {
				tinadecui.Badge(c, card.RiskLevel, tinadecui.ToneDanger)
			}
			ui.Spacer()
			if card.Decision != "" && card.Decision != "pending" {
				tinadecui.Badge(c, card.Decision, tinadecui.ToneInfo)
			}
		})
		ui.Text(card.Title).Style(
			style.FontSize(13),
			style.FontWeight(style.Medium),
			style.TextColor(t.TextPrimary),
		)
		if card.Decision == "" || card.Decision == "pending" {
			ui.Row().Style(style.Gap(tinadecui.Space(2)), style.Align(style.Center)).Children(func() {
				tinadecui.ButtonWith(c, "批准执行", tinadecui.ButtonOptions{
					Variant: tinadecui.ButtonPrimary,
					Size:    tinadecui.SizeSM,
					OnClick: func() { m.DecideInlineApprovalAsync(card.ApprovalID, true) },
				})
				tinadecui.ButtonWith(c, "拒绝", tinadecui.ButtonOptions{
					Variant: tinadecui.ButtonSecondary,
					Size:    tinadecui.SizeSM,
					OnClick: func() { m.DecideInlineApprovalAsync(card.ApprovalID, false) },
				})
			})
		}
	}).Style(
		style.Width(style.Fill),
		style.MaxWidth(480),
		style.Hover(style.Y(-1)),
		ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
	)
}

func (m *AppModel) renderComposerPlanA(c *ui.Context, t tinadecui.Tokens, conv *protocol.ConversationDto) {
	ui.Column().Style(
		style.Width(style.Fill),
		style.Padding(tinadecui.Space(2), tinadecui.Space(4), tinadecui.Space(3)),
		style.Gap(tinadecui.Space(2)),
		style.Shrink(0),
	).Children(func() {
		// Live typing + Error + Quote/Edit floating context pills
		ui.DynamicOn(m.TimelineRev.Get, func(int) {
			if typingLabel := m.ActiveTypingLabel(); typingLabel != "" {
				ui.Text(typingLabel).Style(style.FontSize(11.5), style.TextColor(t.TextMuted))
			}
			if m.ErrorMessage != "" {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
					tinadecui.Badge(c, m.ErrorMessage, tinadecui.ToneDanger)
					ui.Spacer()
					m.renderMiniMsgAction(c, t, "关闭", func() {
						m.ErrorMessage = ""
						m.bumpTimelineLocked()
					})
				})
			}
			if m.EditingMessage != nil {
				tinadecui.IslandWith(c, tinadecui.IslandOptions{
					Radius:     tinadecui.RadiusControlMD,
					Background: t.Panel,
				}, func() {
					ui.Row().Style(style.Width(style.Fill), style.Padding(5, 10), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
						tinadecui.Badge(c, "正在编辑", tinadecui.ToneInfo)
						ui.Text(m.EditingMessage.BodyText).Style(style.FontSize(11.5), style.TextColor(t.TextMuted), style.MaxLines(1), style.Grow(1))
						m.renderMiniMsgAction(c, t, "取消", m.CancelEdit)
					})
				}).Style(
					style.Width(style.Fill),
					style.Enter(style.Opacity(0), style.Y(6)),
					ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro, Opacity: true, Pose: true}),
				)
			} else if m.ReplyToMessage != nil {
				tinadecui.IslandWith(c, tinadecui.IslandOptions{
					Radius:     tinadecui.RadiusControlMD,
					Background: t.Panel,
				}, func() {
					ui.Row().Style(style.Width(style.Fill), style.Padding(5, 10), style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
						tinadecui.Badge(c, "回复 "+m.AuthorDisplayName(m.ReplyToMessage.SenderID), tinadecui.ToneNeutral)
						ui.Text(m.ReplyToMessage.BodyText).Style(style.FontSize(11.5), style.TextColor(t.TextMuted), style.MaxLines(1), style.Grow(1))
						m.renderMiniMsgAction(c, t, "取消", m.CancelReply)
					})
				}).Style(
					style.Width(style.Fill),
					style.Enter(style.Opacity(0), style.Y(6)),
					ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro, Opacity: true, Pose: true}),
				)
			}
		})

		// Floating Island Multiline Composer (Tinadec borderless island elevation, zero flat divider bar!)
		tinadecui.IslandWith(c, tinadecui.IslandOptions{
			Padding:    tinadecui.Space(3),
			Gap:        tinadecui.Space(2),
			Radius:     tinadecui.RadiusIsland,
			Background: t.Panel,
		}, func() {
			placeholder := fmt.Sprintf("发消息到 %s（Enter 发送，Shift+Enter 换行，拖入文件上传）", conv.Title)
			if m.EditingMessage != nil {
				placeholder = "修改消息内容，Enter 保存，Esc 取消…"
			}
			ta := ui.TextArea(m.ComposerInput).
				Lines(1, 6).
				Placeholder(placeholder).
				OnSubmit(m.SendMessageAsync).
				OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEnter && (k.Mods&ui.Shift) == 0 {
						if strings.TrimSpace(k.Text()) != "" {
							m.SendMessageAsync()
						}
						return true
					}
					if k.Key == ui.KeyEscape {
						if m.EditingMessage != nil {
							m.CancelEdit()
							return true
						}
						if m.ReplyToMessage != nil {
							m.CancelReply()
							return true
						}
					}
					if k.Key == ui.KeyUp && strings.TrimSpace(k.Text()) == "" && m.SelfUser != nil {
						for i := len(m.Messages) - 1; i >= 0; i-- {
							if m.Messages[i].SenderID == m.SelfUser.ID && !IsMessageRecalled(m.Messages[i]) {
								m.BeginEdit(m.Messages[i])
								return true
							}
						}
					}
					return false
				})
			ta.Style(
				style.Width(style.Fill),
				style.MinHeight(26),
				style.Background(style.Transparent),
				style.BorderWidth(0),
				style.Padding(2, 0),
			)

			// Composer bottom utility bar
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(1)+2)).Children(func() {
				if !sdk.IsGlobalDMID(conv.ID) {
					tinadecui.IconButton(c, tinadecui.IconPlus, "选择本机图片或文件发送", m.PickAndUploadAttachmentAsync)
				}
				m.renderMiniMsgAction(c, t, "@伙伴", func() {
					cur := m.ComposerInput.Peek()
					m.ComposerInput.Set(cur + "@")
				})
				m.renderMiniMsgAction(c, t, "Ctrl+K 跳转", func() {
					m.QuickSwitcherQuery.Set("")
					m.QuickSwitcherOpen.Set(true)
				})
				ui.Spacer()
				cta := "发送"
				if m.EditingMessage != nil {
					cta = "保存"
				}
				tinadecui.ButtonWith(c, cta, tinadecui.ButtonOptions{
					Variant: tinadecui.ButtonPrimary,
					Size:    tinadecui.SizeSM,
					Icon:    tinadecui.IconSend,
					OnClick: m.SendMessageAsync,
				})
			})
		}).Style(
			style.Width(style.Fill),
			style.FocusWithin(style.Shadow(
				style.BoxShadow{X: 0, Y: 2, Blur: 12, Color: style.RGBA(0, 0, 0, 0.08)},
				style.BoxShadow{X: 0, Y: 0, Blur: 0, Spread: 1, Color: t.BorderDefault, Inset: true},
			)),
			ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro, Shadow: true, Colors: true}),
		)
	})
}
