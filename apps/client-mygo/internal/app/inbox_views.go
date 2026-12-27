package app

import (
	"fmt"
	"slices"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
)

func (m *AppModel) renderInboxView(c *ui.Context, t tinadecui.Tokens, mobile bool) {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.DynamicOn(m.Rev.Get, func(int) {
			filter := m.inboxFilter
			count, mark := m.InboxUnreadCount, "全部已读"
			if filter.tab != 0 {
				count, mark = m.inboxCounts[filter.category()], "本类已读"
			}
			tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
				Title: "收件箱", Subtitle: fmt.Sprintf("%d 条未读", count),
				Trailing: func() {
					if count > 0 {
						tinadecui.ButtonWith(c, mark, tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, Disabled: m.inboxBusy, OnClick: m.MarkAllInboxReadAsync})
					}
					tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新收件箱", m.RefreshInboxAsync)
				},
			})
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, 12, 6), style.Gap(6), style.Shrink(0)).Children(func() {
				tinadecui.SegmentedTabsControlled(c, filter.tab, inboxLabels[:], func(idx int) {
					m.changeInboxFilter(inboxFilter{tab: idx, unread: filter.unread})
				})
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					variant := tinadecui.ButtonOutline
					if filter.unread {
						variant = tinadecui.ButtonPrimary
					}
					tinadecui.ButtonWith(c, "仅看未读", tinadecui.ButtonOptions{Variant: variant, Size: tinadecui.SizeSM, OnClick: func() {
						m.changeInboxFilter(inboxFilter{tab: filter.tab, unread: !filter.unread})
					}})
					if m.inboxChanged {
						tinadecui.ButtonWith(c, "通知有更新，刷新", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, Size: tinadecui.SizeSM, Disabled: m.inboxBusy, OnClick: m.RefreshInboxAsync})
					}
				})
			})
		})
		padding := tinadecui.Space(4)
		if mobile {
			padding = tinadecui.Space(2)
		}
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.DynamicOn(m.Rev.Get, func(int) {
				ui.Column().Style(style.Width(style.Fill), style.Padding(padding), style.Gap(tinadecui.Space(2))).Children(func() {
					if m.inboxErr != "" {
						ui.Text(m.inboxErr).Style(style.TextColor(t.TextSecondary))
					}
					if m.inboxBusy {
						ui.Text("正在更新收件箱…").Style(style.TextColor(t.TextMuted))
					}
					if len(m.InboxItems) == 0 && !m.inboxBusy && m.inboxErr == "" && m.inboxCursor == "" {
						if m.inboxFilter != (inboxFilter{}) {
							tinadecui.EmptyState(c, tinadecui.EmptyStateProps{Icon: tinadecui.IconSparkles, Title: "没有匹配的通知", ActionLabel: "查看全部", OnAction: func() { m.changeInboxFilter(inboxFilter{}) }})
						} else {
							tinadecui.EmptyState(c, tinadecui.EmptyStateProps{Icon: tinadecui.IconSparkles, Title: "暂无通知", Description: "提及、回复、任务与审批将显示在这里。", ActionLabel: "刷新收件箱", OnAction: m.RefreshInboxAsync})
						}
					}
					for _, item := range m.InboxItems {
						tone := tinadecui.ToneNeutral
						if !item.Read {
							tone = tinadecui.ToneInfo
						}
						tinadecui.IslandWith(c, tinadecui.IslandOptions{Padding: tinadecui.Space(3), Gap: tinadecui.Space(2), Radius: tinadecui.RadiusCard, Background: t.Panel}, func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
								label := "通知"
								if i := slices.Index(inboxCategories[:], item.Category); i > 0 {
									label = inboxLabels[i]
								}
								tinadecui.Badge(c, label, tone)
								title := item.Title
								if title == "" {
									title = item.ConversationTitle
								}
								ui.Text(title).Style(style.Grow(1), style.MinWidth(0), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary), style.MaxLines(2))
								if !item.Read {
									tinadecui.StatusDot(c, tinadecui.ToneInfo)
								}
							})
							if item.Preview != "" {
								ui.Text(item.Preview).Style(style.FontSize(12), style.TextColor(t.TextSecondary), style.MaxLines(3))
							}
							ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
								if item.WorkItemID != "" || item.ConversationID != "" {
									tinadecui.ButtonWith(c, "查看来源", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, OnClick: func() { m.openInboxItem(item) }})
								}
								if !item.Read {
									tinadecui.ButtonWith(c, "标为已读", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, Size: tinadecui.SizeSM, Disabled: m.inboxBusy, OnClick: func() { _ = m.markInbox(nil, true, item.ItemID) }})
								}
							})
							// Read status is not a decision. Only execution approvals use /exec/approvals.
							if item.SourceType == "approval" && item.ApprovalID != "" {
								m.renderApprovalActions(c, item.ApprovalID)
							} else if m.mayReview(item) {
								tinadecui.ButtonWith(c, "查看申请", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, OnClick: func() { m.openReview(item) }})
							} else if item.ApprovalID != "" {
								ui.Text("当前身份或会话无法处理此申请").Style(style.TextColor(t.TextMuted), style.FontSize(12))
							}
						}).Style(style.Width(style.Fill))
					}
					if m.inboxCursor != "" {
						tinadecui.ButtonWith(c, "加载更多", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, Disabled: m.inboxBusy, OnClick: func() { _ = m.fetchInbox(nil, true, m.inboxCursor, false) }})
					}
				})
			})
		})
	})
}

func (m *AppModel) renderApprovalActions(c *ui.Context, id string) {
	if label := m.decisions[id]; label != "" {
		tinadecui.Badge(c, label, tinadecui.ToneInfo)
		return
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		tinadecui.ButtonWith(c, "批准执行", tinadecui.ButtonOptions{Variant: tinadecui.ButtonPrimary, Size: tinadecui.SizeSM, Disabled: m.channelReadOnly || m.approvalBusy[id], OnClick: func() { m.DecideInlineApprovalAsync(id, true) }})
		tinadecui.ButtonWith(c, "拒绝", tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, Disabled: m.channelReadOnly || m.approvalBusy[id], OnClick: func() { m.DecideInlineApprovalAsync(id, false) }})
	})
}

func (m *AppModel) renderThread(c *ui.Context, t tinadecui.Tokens) {
	root := *m.ActiveThreadRoot
	body := func(msg protocol.MessageDto) {
		if IsMessageRecalled(msg) {
			ui.Text("此消息已撤回").Style(style.TextColor(t.TextMuted))
			return
		}
		if id := boardCardID(msg); id != "" {
			m.renderBoardMessageCard(c, t, msg, id)
			return
		}
		if card := extractInlineApprovalCard(msg); card != nil {
			m.renderInlineApprovalCardPlanA(c, t, card)
			return
		}
		tinadecui.RichMarkdown(c, msg.BodyText)
		if atts := MessageAttachments(msg); len(atts) > 0 {
			m.renderAttachmentsPlanA(c, t, atts)
		}
		if !m.channelReadOnly {
			m.renderMiniMsgAction(c, t, "转为任务", func() { m.CreateTaskFromMessageAsync(msg) })
		}
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(tinadecui.Space(3)), style.Padding(8)).Children(func() {
		tinadecui.SectionCard(c, m.AuthorDisplayName(root.SenderID), fmt.Sprintf("话题主消息 · 已加载 %d 条回复", len(m.ThreadReplies)), nil, func() { body(root) })
		for _, rep := range m.ThreadReplies {
			background := t.Canvas
			if rep.ID == m.contextView.target {
				background = t.Selected
			}
			row := tinadecui.IslandWith(c, tinadecui.IslandOptions{Padding: 10, Gap: 4, Radius: tinadecui.RadiusControlMD, Background: background}, func() {
				ui.Text(m.AuthorDisplayName(rep.SenderID)).Style(style.FontSize(12), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
				body(rep)
			}).Style(style.Width(style.Fill))
			revealMessageRow(row, rep.ID, &m.threadTarget)
			if m.threadPage.after > 0 && rep.Seq == m.threadPage.after {
				label := "加载更多回复"
				if m.threadPage.busy {
					label = "加载回复中…"
				}
				tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{Variant: tinadecui.ButtonSecondary, Size: tinadecui.SizeSM, Disabled: m.threadPage.busy, OnClick: m.loadMoreReplies})
			}
		}
		for _, pending := range m.pendingMessages() {
			if pending.ThreadRootID == nil || *pending.ThreadRootID != root.ID {
				continue
			}
			item, ok := m.OutboxStatusFor(pending.ID)
			if !ok {
				continue
			}
			row := tinadecui.IslandWith(c, tinadecui.IslandOptions{Padding: 10, Gap: 4, Radius: tinadecui.RadiusControlMD, Background: t.Canvas}, func() {
				m.renderOutboxStatus(c, t, item)
				tinadecui.RichMarkdown(c, pending.BodyText)
			}).Style(style.Width(style.Fill))
			revealMessageRow(row, pending.ID, &m.threadTarget)
		}
	})
}

func (m *AppModel) renderThreadComposer(c *ui.Context) {
	ui.DynamicOn(func() string {
		m.InspectorRev.Get()
		if m.ActiveThreadRoot == nil {
			return ""
		}
		return m.ActiveThreadRoot.ID
	}, func(root string) {
		if root == "" {
			return
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.TextInput(m.ThreadReplyInput).ReadOnly(m.watchChannelReadOnly).Placeholder("回复此话题…").OnSubmit(m.SendThreadReplyAsync).Label("话题回复输入框").Style(style.MinWidth(0), style.Grow(1), style.Height(34))
			tinadecui.ButtonWith(c, "发送回复", tinadecui.ButtonOptions{Variant: tinadecui.ButtonPrimary, Size: tinadecui.SizeSM, OnClick: m.SendThreadReplyAsync}).Disabled(m.watchChannelReadOnly)
			if !m.MobileMode {
				tinadecui.IconButton(c, tinadecui.IconClose, "关闭话题", m.CloseThread)
			}
		})
	})
}
