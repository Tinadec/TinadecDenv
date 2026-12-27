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
//   - tinadecui.SpringMicro to smoothly glide in the floating island action pill at 120fps!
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
		convID := conv.ID
		chatStage.
			OnFileDragOver(func(over bool) {
				m.DragOverChat.Set(over && !m.channelReadOnly)
			}).
			OnFileDrop(func(files []string) {
				m.DragOverChat.Set(false)
				if m.ActiveConvID == convID {
					m.UploadFilesFromPathsAsync(files)
				}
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
		ui.DynamicOn(m.TimelineRev.Get, func(int) {
			if m.contextView.historical() {
				ui.Row().Style(style.Width(style.Fill), style.Padding(6, 12), style.Align(style.Center)).Children(func() {
					label := "历史消息"
					if len(m.contextView.items) == 0 {
						label = "未能定位消息"
						if m.contextView.locating {
							label = "正在定位消息…"
						}
					}
					tinadecui.Badge(c, label, tinadecui.ToneInfo)
					ui.Spacer()
					m.renderMiniMsgAction(c, t, "回到最新消息", func() { m.SelectConversation(m.ActiveConvID) })
				})
			}
		})
		if conv != nil {
			id := conv.ID
			wasAway := false
			ui.Effect(func() {
				covered := m.newGroup.Get() != nil || m.conversationOptions.Get() != "" || m.QuickSwitcherOpen.Get() || m.LightboxURL.Get() != ""
				away := covered || m.chatScroll.MaxY()-m.chatScroll.Y() >= 48
				returned := wasAway && !away
				wasAway = away
				if returned && m.readable(id) {
					if sdk.IsGlobalDMID(id) {
						m.reconcileDM()
						return
					}
					// The sidebar and the cached history can extend beyond the rendered page.
					items := m.visibleMessages()
					for i := len(items) - 1; i >= 0; i-- {
						if msg := &items[i]; msg.Seq > 0 {
							m.queueRead(id, msg.Seq)
							break
						}
					}
				}
			})
		}
		ui.ScrollView().TrackScroll(m.chatScroll).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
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
					items := m.visibleMessages()
					if m.contextView.historical() && len(items) == 0 {
						return
					}
					if len(items) == 0 {
						tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
							Icon:        tinadecui.IconSparkles,
							Title:       "开始新对话",
							Description: "Enter 发送、Shift+Enter 换行；可直接拖拽文件或图片到此处上传。",
						})
						return
					}

					if !m.contextView.atStart && items[0].Seq > 1 {
						m.renderPageButton(c, false)
					}
					var prevDay string
					for idx, msg := range items {
						curDay := calendarDayKey(msg.CreatedAt)
						if curDay != "" && curDay != prevDay {
							m.renderDateDividerPlanA(c, t, formatDateDividerLabel(msg.CreatedAt))
							prevDay = curDay
						}
						grouped := idx > 0 && shouldGroupWithPrev(items[idx-1], msg)
						m.renderMessageRowPlanA(c, t, msg, grouped, isMobile)
					}
					if m.contextView.historical() && !m.contextView.atEnd {
						m.renderPageButton(c, true)
					}
				})
			})
		})

		// Floating Island Multiline Composer (stays mounted while messages stream in!)
		if conv != nil {
			ui.DynamicOn(func() bool {
				return !sdk.IsGlobalDMID(conv.ID) && m.watchChannelReadOnly()
			}, func(locked bool) {
				m.renderComposerPlanA(c, t, conv, locked)
			})
		}
	})
}

// A stage switch and a rows refresh may both mount the target before layout.
// Only the row still mounted on the next frame can consume the scroll request.
func revealMessageRow(row ui.Element, id string, pending *string) {
	if id == "" || id != *pending {
		return
	}
	ui.OnFrame(func(ui.Frame) bool {
		if id == *pending {
			row.ScrollIntoView(ui.ScrollIntoViewOptions{Align: style.Center, NearestContainer: true})
			*pending = ""
		}
		return false
	})
}

func (m *AppModel) renderOutboxStatus(c *ui.Context, t tinadecui.Tokens, item core.OutboxItem) {
	if item.Status == core.OutboxSending {
		ui.Text("发送中…").Style(style.FontSize(11), style.TextColor(t.TextMuted))
		return
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(tinadecui.Space(2))).Children(func() {
		label := "发送未确认"
		if item.ThreadRootID != "" {
			label = "回复未确认"
		}
		tinadecui.Badge(c, label, tinadecui.ToneDanger)
		if !m.conversationReadOnly(item.ConvID) {
			m.renderMiniMsgAction(c, t, "重试", func() { m.RetryOutboxMessageAsync(item.LocalID) })
		}
		m.renderMiniMsgAction(c, t, "移除", func() { m.DiscardOutboxMessage(item.LocalID) })
	})
}

func (m *AppModel) renderPageButton(c *ui.Context, newer bool) {
	label := "加载更早消息"
	if newer {
		label = "加载更新消息"
	}
	if m.contextView.paging {
		label = "加载消息中…"
	}
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center)).Children(func() {
		tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, Size: tinadecui.SizeSM, Disabled: m.contextView.paging, OnClick: func() { m.loadHistory(newer) }})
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

	revealMessageRow(row, msg.ID, &m.contextView.anchor)
	if msg.ID == m.contextView.target {
		row.Style(style.Background(t.Selected))
	}

	// Native Right-Click Context Menu on EVERY non-recalled message
	if !recalled && !isOutbox {
		msgCopy := msg
		row.ContextMenu(func(menu *ui.Menu) {
			if !sdk.IsGlobalDMID(msgCopy.ConversationID) {
				if m.channelReadOnly {
					menu.Item("查看话题").OnClick(func() { m.OpenThreadAsync(msgCopy) })
					return
				}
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
				})
			}
			if isOutbox {
				m.renderOutboxStatus(c, t, outbox)
			}

			// Quoted reply subtle tonal pill
			if !recalled && msg.ReplyToID != nil && strings.TrimSpace(*msg.ReplyToID) != "" {
				quoteText := "引用消息"
				if parent := m.MessageByID(*msg.ReplyToID); parent != nil {
					quoteText = m.AuthorDisplayName(parent.SenderID) + ": " + quotedText(*parent)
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
			} else if id := boardCardID(msg); id != "" {
				m.renderBoardMessageCard(c, t, msg, id)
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

			if isMobile && !recalled && !isOutbox {
				ui.Row().Style(style.Gap(8)).Children(func() {
					if m.conversationReadOnly(msg.ConversationID) {
						m.renderMiniMsgAction(c, t, "话题", func() { m.OpenThreadAsync(msg) })
						return
					}
					m.renderMiniMsgAction(c, t, "引用", func() { m.BeginReply(msg) })
					if !sdk.IsGlobalDMID(msg.ConversationID) {
						m.renderMiniMsgAction(c, t, "话题", func() { m.OpenThreadAsync(msg) })
						m.renderMiniMsgAction(c, t, "转任务", func() { m.CreateTaskFromMessageAsync(msg) })
						if isOwn {
							m.renderMiniMsgAction(c, t, "编辑", func() { m.BeginEdit(msg) })
						}
					}
				})
			}
			// Compact Emoji Reaction Pills
			if !recalled && len(reactions) > 0 {
				ui.Row().Style(style.Gap(5), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
					for _, r := range reactions {
						r := r
						if m.channelReadOnly || sdk.IsGlobalDMID(msg.ConversationID) {
							ui.Text(fmt.Sprintf("%s %d", r.Emoji, r.Count)).Style(style.TextColor(t.TextSecondary), style.FontSize(t.Type.Meta))
							continue
						}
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
					if m.channelReadOnly {
						m.renderMiniMsgAction(c, t, "话题", func() { m.OpenThreadAsync(msgCopy) })
						return
					}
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
				if att.ID != "" {
					m.renderMiniMsgAction(c, t, "下载 · "+att.Name, func() { m.downloadAttachment(c, att) })
				} else {
					tinadecui.Badge(c, "附件: "+att.Name, tinadecui.ToneNeutral)
				}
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
		if card.ParamsSummary != "" {
			ui.Text(card.ParamsSummary).Style(style.FontSize(12), style.TextColor(t.TextSecondary))
		}
		if card.canDecide(m.SelfUser) {
			m.renderApprovalActions(c, card.ApprovalID)
		} else if card.Decision == "" || card.Decision == "pending" {
			ui.Text("仅指定审批人可处理").Style(style.FontSize(12), style.TextColor(t.TextMuted))
		}
	}).Style(
		style.Width(style.Fill),
		style.MaxWidth(480),
		style.Hover(style.Y(-1)),
		ui.Animate(&ui.Transition{Animation: tinadecui.SpringMicro}),
	)
}

func quotedText(msg protocol.MessageDto) string {
	if IsMessageRecalled(msg) {
		return "此消息已撤回"
	}
	return msg.BodyText
}

func (m *AppModel) renderComposerPlanA(c *ui.Context, t tinadecui.Tokens, conv *protocol.ConversationDto, locked bool) {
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
			if m.dm.failed && !m.contextView.historical() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					tinadecui.Badge(c, "私信同步失败", tinadecui.ToneDanger)
					ui.Spacer()
					m.renderMiniMsgAction(c, t, "重试同步", func() {
						m.dm.failed = false
						m.reconcileDM()
						m.bumpTimelineLocked()
					})
				})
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
						ui.Text(quotedText(*m.ReplyToMessage)).Style(style.FontSize(11.5), style.TextColor(t.TextMuted), style.MaxLines(1), style.Grow(1))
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
			placeholder := "频道只读"
			if !locked {
				placeholder = "发消息到 " + conv.Title
				if !sdk.IsGlobalDMID(conv.ID) && !m.MobileMode {
					placeholder += "（Enter 发送，Shift+Enter 换行，拖入文件上传）"
				}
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
					if k.Key == ui.KeyUp && strings.TrimSpace(k.Text()) == "" && m.EditingMessage == nil && m.ReplyToMessage == nil {
						items := m.visibleMessages()
						for i := len(items) - 1; i >= 0; i-- {
							if m.canEdit(items[i]) {
								m.BeginEdit(items[i])
								return true
							}
						}
					}
					return false
				})
			ta.ReadOnly(locked).Label("消息输入框").Style(
				style.Width(style.Fill),
				style.MinHeight(26),
				style.Background(style.Transparent),
				style.BorderWidth(0),
				style.Padding(2, 0),
			)

			// Composer bottom utility bar
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(tinadecui.Space(1)+2)).Children(func() {
				if !locked {
					if !sdk.IsGlobalDMID(conv.ID) {
						tinadecui.IconButton(c, tinadecui.IconPlus, "选择本机图片或文件发送", m.PickAndUploadAttachmentAsync)
					}
					m.renderMiniMsgAction(c, t, "@伙伴", func() {
						cur := m.ComposerInput.Peek()
						m.ComposerInput.Set(cur + "@")
					})
				}
				m.renderMiniMsgAction(c, t, "Ctrl+K 跳转", func() {
					m.QuickSwitcherQuery.Set("")
					m.QuickSwitcherOpen.Set(true)
				})
				ui.Spacer()
				ui.DynamicOn(m.TimelineRev.Get, func(int) {
					cta := "发送"
					if m.EditingMessage != nil {
						cta = "保存"
					}
					tinadecui.ButtonWith(c, cta, tinadecui.ButtonOptions{Variant: tinadecui.ButtonPrimary, Size: tinadecui.SizeSM, Icon: tinadecui.IconSend, Disabled: locked || m.SendBusy, OnClick: m.SendMessageAsync})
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
