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
// and multiline composer:
//   - Unified left-aligned high-density message stream with 5-minute same-author grouping
//   - Calendar date dividers ("今天" / "昨天" / "12月20日")
//   - Zero permanent button clutter: Hover floating action pill + native Right-Click ContextMenu
//   - Real ui.Image avatars & inline image thumbnails (click -> Lightbox)
//   - Inline Hifox HITL approval cards (Approve / Deny right in the stream)
//   - Inline optimistic delivery state ("发送中…" / "发送失败 [重试] [删除]")
//   - Drag-and-drop file upload + native OS file picker + multiline ui.TextArea (Enter send, Shift+Enter newline)
func (m *AppModel) renderChatStagePlanA(c *ui.Context, t tinadecui.Tokens, conv *protocol.ConversationDto, isMobile bool) {
	chatStage := ui.Column().
		Style(
			style.Width(style.Fill),
			style.Grow(1),
			style.MinHeight(0),
			style.Position(style.Relative),
		)

	// Whole chat area accepts native drag-and-drop files from Explorer/Finder.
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
		// Drag-and-drop visual overlay cue
		ui.DynamicOn(m.DragOverChat.Get, func(over bool) {
			if !over {
				return
			}
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(tinadecui.Space(2), tinadecui.Space(4)),
				style.Justify(style.Center),
				style.Align(style.Center),
				style.Background(t.Raised),
				style.BorderWidth(0, 0, 1, 0),
				style.BorderColor(t.TextPrimary),
				style.Shrink(0),
			).Children(func() {
				ui.Text("松开鼠标即可上传图片或文件到当前会话").Style(
					style.FontSize(12.5),
					style.FontWeight(style.Semibold),
					style.TextColor(t.TextPrimary),
				)
			})
		})

		// Region-scoped message timeline (rebuilds ONLY when TimelineRev changes — composer stays focused!)
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.DynamicOn(m.TimelineRev.Get, func(int) {
				ui.Column().Style(
					style.Width(style.Fill),
					style.Padding(tinadecui.Space(3), tinadecui.Space(2), tinadecui.Space(4)),
					style.Gap(1),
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
							m.renderDateDividerPlanA(t, formatDateDividerLabel(msg.CreatedAt))
							prevDay = curDay
						}
						grouped := idx > 0 && shouldGroupWithPrev(m.Messages[idx-1], msg)
						m.renderMessageRowPlanA(c, t, msg, grouped, isMobile)
					}
				})
			})
		})

		// Professional Multiline Composer Bar (stays mounted while messages stream in!)
		if conv != nil {
			m.renderComposerPlanA(c, t, conv)
		}
	})
}

func (m *AppModel) renderDateDividerPlanA(t tinadecui.Tokens, label string) {
	ui.Row().Style(
		style.Width(style.Fill),
		style.Padding(tinadecui.Space(2)+2, tinadecui.Space(4), tinadecui.Space(1)+2),
		style.Align(style.Center),
		style.Gap(tinadecui.Space(3)),
	).Children(func() {
		ui.Box().Style(style.Grow(1), style.Height(1), style.Background(t.BorderMuted))
		ui.Box().Style(
			style.Padding(2, 10),
			style.Radius(tinadecui.RadiusPill),
			style.Background(t.Panel),
			style.BorderWidth(1),
			style.BorderColor(t.BorderCard),
		).Children(func() {
			ui.Text(label).Style(
				style.FontSize(11),
				style.FontWeight(style.Medium),
				style.TextColor(t.TextMuted),
			)
		})
		ui.Box().Style(style.Grow(1), style.Height(1), style.Background(t.BorderMuted))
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

	topPad := float32(6)
	if grouped {
		topPad = 2
	}

	row := ui.Row().
		Style(
			style.Width(style.Fill),
			style.Padding(topPad, tinadecui.Space(4), 4, tinadecui.Space(4)),
			style.Gap(tinadecui.Space(3)),
			style.Align(style.Start),
			style.Radius(tinadecui.RadiusControl),
			style.Position(style.Relative),
		)

	// Hover detection drives the Feishu / Slack / Discord floating action pill
	row.OnHover(func(in bool) {
		if in {
			m.HoveredMsgID.Set(msg.ID)
		} else if m.HoveredMsgID.Peek() == msg.ID {
			m.HoveredMsgID.Set("")
		}
	})

	// Native Right-Click Context Menu on EVERY non-recalled message (Feishu / Discord / Slack)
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
		// Left 34px Avatar Gutter (avatar on first message, subtle hover clock on grouped rows)
		ui.Column().Style(
			style.Width(34),
			style.Align(style.Center),
			style.Padding(2, 0, 0, 0),
			style.Shrink(0),
		).Children(func() {
			if !grouped {
				m.renderRealAvatar(c, t, avatarURL, author, 32, !isAgent)
			} else if clockStr != "" {
				ui.DynamicOn(m.HoveredMsgID.Get, func(hovered string) {
					if hovered == msg.ID {
						ui.Text(clockStr).Style(
							style.FontSize(10),
							style.TextColor(t.TextMuted),
						)
					}
				})
			}
		})

		// Right Content Column (unified left-aligned Plan A)
		ui.Column().Style(
			style.Grow(1),
			style.MinWidth(0),
			style.Gap(3),
		).Children(func() {
			// Author header (hidden on grouped consecutive messages)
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
					// Inline Optimistic Delivery Status (QQ / Feishu / Slack standard)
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

			// Quoted reply preview strip
			if !recalled && msg.ReplyToID != nil && strings.TrimSpace(*msg.ReplyToID) != "" {
				quoteText := "引用消息"
				if parent := m.MessageByID(*msg.ReplyToID); parent != nil {
					quoteText = m.AuthorDisplayName(parent.SenderID) + ": " + parent.BodyText
				}
				ui.Row().Style(
					style.Padding(3, 8),
					style.Radius(tinadecui.RadiusControl),
					style.Background(t.Panel),
					style.BorderWidth(0, 0, 0, 2),
					style.BorderColor(t.BorderDefault),
				).Children(func() {
					ui.Text(quoteText).Style(
						style.FontSize(11.5),
						style.TextColor(t.TextMuted),
						style.MaxLines(1),
					)
				})
			}

			// Message body / Recalled / Inline Hifox HITL Approval Card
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
				// Inline Image Thumbnails (click -> Lightbox) & File Pills
				if atts := MessageAttachments(msg); len(atts) > 0 {
					m.renderAttachmentsPlanA(c, t, atts)
				}
			}

			// Compact Emoji Reaction Pills
			if !recalled && len(reactions) > 0 {
				ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
					for _, r := range reactions {
						r := r
						tinadecui.TagPill(c, fmt.Sprintf("%s %d", r.Emoji, r.Count), false, func() {
							m.ToggleReactionAsync(msg.ID, r.Emoji)
						})
					}
				})
			}
		})

		// Feishu / Slack / Discord Hover Floating Mini-Toolbar (ZERO clutter at rest!)
		if !recalled && !isOutbox && !isMobile && !sdk.IsGlobalDMID(msg.ConversationID) {
			msgCopy := msg
			ui.DynamicOn(m.HoveredMsgID.Get, func(hovered string) {
				if hovered != msgCopy.ID {
					return
				}
				ui.Row().Style(
					style.Position(style.Absolute),
					style.Top(-10),
					style.Right(16),
					style.Padding(2, 5),
					style.Gap(2),
					style.Align(style.Center),
					style.Radius(tinadecui.RadiusControl),
					style.Background(t.Panel),
					style.BorderWidth(1),
					style.BorderColor(t.BorderDefault),
					style.Shadow(style.BoxShadow{Y: 4, Blur: 12, Color: style.RGBA(0, 0, 0, 0.14)}),
				).Children(func() {
					m.renderMiniMsgAction(c, t, "👍", func() { m.ToggleReactionAsync(msgCopy.ID, "👍") })
					m.renderMiniMsgAction(c, t, "❤️", func() { m.ToggleReactionAsync(msgCopy.ID, "❤️") })
					m.renderMiniMsgAction(c, t, "🚀", func() { m.ToggleReactionAsync(msgCopy.ID, "🚀") })
					ui.Box().Style(style.Width(1), style.Height(12), style.Background(t.BorderCard), style.Margin(0, 2))
					m.renderMiniMsgAction(c, t, "引用", func() { m.BeginReply(msgCopy) })
					m.renderMiniMsgAction(c, t, "话题", func() { m.OpenThreadAsync(msgCopy) })
					m.renderMiniMsgAction(c, t, "转任务", func() { m.CreateTaskFromMessageAsync(msgCopy) })
					if isOwn {
						m.renderMiniMsgAction(c, t, "编辑", func() { m.BeginEdit(msgCopy) })
						m.renderMiniMsgAction(c, t, "撤回", func() { m.RecallMessageAsync(msgCopy) })
					}
				})
			})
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
						ui.Box().
							Style(
								style.Radius(tinadecui.RadiusCard),
								style.BorderWidth(1),
								style.BorderColor(t.BorderCard),
								style.Cursor(style.CursorPointer),
							).
							Role(ui.RoleButton).
							OnClick(func() { m.OpenLightbox(att.URL, att.Name) }).
							Children(func() {
								ui.Image(bmp).
									Fit(ui.Cover).
									Style(style.Width(220), style.Height(148), style.Radius(tinadecui.RadiusCard))
							})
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
	ui.Column().Style(
		style.Width(style.Fill),
		style.MaxWidth(480),
		style.Padding(tinadecui.Space(3)),
		style.Gap(tinadecui.Space(2)),
		style.Radius(tinadecui.RadiusCard),
		style.Background(t.Panel),
		style.BorderWidth(1),
		style.BorderColor(t.BorderDefault),
	).Children(func() {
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
	})
}

func (m *AppModel) renderComposerPlanA(c *ui.Context, t tinadecui.Tokens, conv *protocol.ConversationDto) {
	ui.Column().Style(
		style.Width(style.Fill),
		style.Padding(tinadecui.Space(2), tinadecui.Space(4), tinadecui.Space(3)),
		style.Gap(tinadecui.Space(1)+2),
		style.Shrink(0),
	).Children(func() {
		// Live typing + Error + Quote/Edit context strip (region-scoped so textarea never loses focus!)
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
				ui.Row().Style(
					style.Width(style.Fill),
					style.Padding(4, 10),
					style.Align(style.Center),
					style.Gap(tinadecui.Space(2)),
					style.Radius(tinadecui.RadiusControl),
					style.Background(t.Panel),
					style.BorderWidth(1),
					style.BorderColor(t.BorderCard),
				).Children(func() {
					tinadecui.Badge(c, "正在编辑", tinadecui.ToneInfo)
					ui.Text(m.EditingMessage.BodyText).Style(style.FontSize(11.5), style.TextColor(t.TextMuted), style.MaxLines(1), style.Grow(1))
					m.renderMiniMsgAction(c, t, "取消", m.CancelEdit)
				})
			} else if m.ReplyToMessage != nil {
				ui.Row().Style(
					style.Width(style.Fill),
					style.Padding(4, 10),
					style.Align(style.Center),
					style.Gap(tinadecui.Space(2)),
					style.Radius(tinadecui.RadiusControl),
					style.Background(t.Panel),
					style.BorderWidth(1),
					style.BorderColor(t.BorderCard),
				).Children(func() {
					tinadecui.Badge(c, "回复 "+m.AuthorDisplayName(m.ReplyToMessage.SenderID), tinadecui.ToneNeutral)
					ui.Text(m.ReplyToMessage.BodyText).Style(style.FontSize(11.5), style.TextColor(t.TextMuted), style.MaxLines(1), style.Grow(1))
					m.renderMiniMsgAction(c, t, "取消", m.CancelReply)
				})
			}
		})

		// Unified Feishu / Slack Rounded Multiline Composer Box
		ui.Column().Style(
			style.Width(style.Fill),
			style.Padding(tinadecui.Space(2), tinadecui.Space(3)),
			style.Gap(tinadecui.Space(1)+2),
			style.Radius(tinadecui.RadiusCard),
			style.Background(t.Panel),
			style.BorderWidth(1),
			style.BorderColor(t.BorderDefault),
		).Children(func() {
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

			// Composer bottom utility bar (+ native file picker, quick @, send button)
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
		})
	})
}
