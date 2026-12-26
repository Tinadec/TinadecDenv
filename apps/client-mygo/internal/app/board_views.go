package app

import (
	"fmt"
	"strings"
	"time"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
)

type boardColumn struct {
	key   string
	name  string
	tone  tinadecui.Tone
	items []*protocol.WorkItemDto
}

func boardColumnKey(status protocol.WorkItemStatus) string {
	switch status {
	case protocol.WorkItemStatusInProgress:
		return "running"
	case protocol.WorkItemStatusInReview:
		return "review"
	case protocol.WorkItemStatusDone, protocol.WorkItemStatusCancelled:
		return "done"
	default:
		return "queue"
	}
}

// These are status actions, not direct agent dispatch or acceptance decisions.
func boardStep(status protocol.WorkItemStatus) (label, action string, next protocol.WorkItemStatus) {
	switch status {
	case protocol.WorkItemStatusBacklog:
		return "储备", "列入待办", protocol.WorkItemStatusTodo
	case protocol.WorkItemStatusTodo:
		return "待办", "开始处理", protocol.WorkItemStatusInProgress
	case protocol.WorkItemStatusInProgress:
		return "进行中", "提交审核", protocol.WorkItemStatusInReview
	case protocol.WorkItemStatusInReview:
		return "待审核", "标记完成", protocol.WorkItemStatusDone
	case protocol.WorkItemStatusDone:
		return "已完成", "重新打开", protocol.WorkItemStatusTodo
	case protocol.WorkItemStatusCancelled:
		return "已取消", "恢复待办", protocol.WorkItemStatusTodo
	default:
		return string(status), "", ""
	}
}

func boardPriority(p protocol.WorkItemPriority) string {
	switch p {
	case protocol.WorkItemPriorityUrgent:
		return "紧急"
	case protocol.WorkItemPriorityHigh:
		return "高优先级"
	case protocol.WorkItemPriorityMedium:
		return "普通"
	case protocol.WorkItemPriorityLow:
		return "低优先级"
	default:
		return string(p)
	}
}

func (m *AppModel) renderBoardMessageCard(c *ui.Context, t tinadecui.Tokens, msg protocol.MessageDto, id string) {
	title, label := msg.BodyText, "看板任务"
	if item := m.boardItem(id); item != nil {
		title = item.Title
		label, _, _ = boardStep(item.Status)
	}
	m.renderQuickSwitchRow(c, t, label, title, "查看详情", func() { m.openBoardItem(id) })
}

func (m *AppModel) renderBoardView(c *ui.Context, t tinadecui.Tokens, mobile bool) {
	m.renderBoard(c, t, mobile, true)
}

func (m *AppModel) renderBoardBody(c *ui.Context, t tinadecui.Tokens, mobile bool) {
	m.renderBoard(c, t, mobile, false)
}

func (m *AppModel) renderBoard(c *ui.Context, t tinadecui.Tokens, mobile, standalone bool) {
	render := func(int) {
		if d := m.board.detail; d != nil {
			m.renderBoardDetail(c, t, d, mobile)
			return
		}
		if standalone {
			tinadecui.HeaderBar(c, tinadecui.HeaderBarProps{
				Title:    "频道任务看板",
				Subtitle: fmt.Sprintf("%s · %d 项任务", m.ActiveChannelName(), len(m.WorkItems)),
				Trailing: func() { tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新看板", m.RefreshBoardAsync) },
			})
		}
		ui.Row().Style(style.Width(style.Fill), style.Padding(8, 12), style.Gap(8), style.Align(style.Center), style.Shrink(0)).Children(func() {
			if m.channelReadOnly {
				boardMeta(t, "仅可查看任务和评论")
			} else if m.BaseRole == string(protocol.BaseRoleGuest) {
				boardMeta(t, "访客仅可查看任务和评论")
			} else {
				placeholder := "新建频道任务"
				if m.boardConversation() != "" {
					placeholder = "新建任务并分享至当前会话"
				}
				ui.TextInput(m.QuickTaskInput).Placeholder(placeholder).OnSubmit(m.CreateQuickTaskAsync).
					Style(style.Grow(1), style.MinWidth(0), style.Height(36))
				tinadecui.ButtonWith(c, "新建", tinadecui.ButtonOptions{
					Variant: tinadecui.ButtonPrimary, Size: tinadecui.SizeSM, Icon: tinadecui.IconPlus,
					Disabled: m.board.saving("new"), OnClick: m.CreateQuickTaskAsync,
				})
			}
			if !standalone {
				tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新看板", m.RefreshBoardAsync)
			}
		})
		if m.board.loading {
			boardMeta(t, "正在刷新看板…")
		} else if m.board.loadErr != "" {
			boardError(c, t, m.board.loadErr, m.RefreshBoardAsync)
		}
		if w := m.board.writes["new"]; w != nil && w.err != "" {
			boardError(c, t, "新建失败："+w.err, nil)
		}
		if m.board.query == nil {
			m.board.query = ui.NewSignal("")
		}
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, 12, 8), style.Gap(6), style.Align(style.Center), style.Shrink(0)).Children(func() {
			ui.TextInput(m.board.query).Placeholder("搜索任务、标签或负责人").
				Style(style.Grow(1), style.MinWidth(0), style.Height(32))
			variant := tinadecui.ButtonOutline
			if m.board.mine {
				variant = tinadecui.ButtonPrimary
			}
			tinadecui.ButtonWith(c, "我的", tinadecui.ButtonOptions{Variant: variant, Size: tinadecui.SizeSM, OnClick: func() {
				m.board.mine = !m.board.mine
				m.bumpLocked()
			}})
			tinadecui.ButtonWith(c, "清除", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, Size: tinadecui.SizeSM, OnClick: m.clearBoardFilter})
		})
		// Keep the editor mounted while typing; only the results depend on its text.
		ui.DynamicOn(m.board.query.Get, func(raw string) { m.renderBoardColumns(c, t, mobile, raw) })
	}
	ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.DynamicOn(m.Rev.Get, render)
	})
}

func (m *AppModel) boardColumns(raw string) ([]boardColumn, int) {
	q := strings.ToLower(strings.TrimSpace(raw))
	cols := []boardColumn{
		{key: "queue", name: "待办", tone: tinadecui.ToneNeutral},
		{key: "running", name: "进行", tone: tinadecui.ToneInfo},
		{key: "review", name: "审核", tone: tinadecui.ToneWarning},
		{key: "done", name: "结束", tone: tinadecui.ToneSuccess},
	}
	for i := range m.WorkItems {
		item := &m.WorkItems[i]
		if !m.matchesBoardItem(item, q) {
			continue
		}
		key := boardColumnKey(item.Status)
		for j := range cols {
			if cols[j].key == key {
				cols[j].items = append(cols[j].items, item)
				break
			}
		}
	}
	// A filter may leave the selected mobile tab empty. Show the first hit
	// without changing the user's unfiltered selection.
	active := -1
	for i, col := range cols {
		if len(col.items) == 0 && (q != "" || m.board.mine) {
			continue
		}
		if active < 0 || col.key == m.BoardColMobile {
			active = i
		}
	}
	return cols, active
}

func (m *AppModel) renderBoardColumns(c *ui.Context, t tinadecui.Tokens, mobile bool, raw string) {
	cols, active := m.boardColumns(raw)
	if active < 0 {
		if !m.board.loading && m.board.loadErr == "" {
			tinadecui.EmptyState(c, tinadecui.EmptyStateProps{
				Icon: tinadecui.IconSearch, Title: "没有匹配的任务", ActionLabel: "清除筛选", OnAction: m.clearBoardFilter,
			})
		}
		return
	}
	if mobile {
		labels := make([]string, len(cols))
		for i, col := range cols {
			labels[i] = fmt.Sprintf("%s %d", col.name, len(col.items))
		}
		tinadecui.SegmentedTabsControlled(c, active, labels, func(idx int) {
			m.board.follow = nil
			m.BoardColMobile = cols[idx].key
			m.bumpLocked()
		})
		m.renderBoardCards(c, t, cols[active])
		return
	}
	ui.Row().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Gap(8), style.Padding(8, 12, 12)).Children(func() {
		for _, col := range cols {
			ui.Column().Style(style.Basis(0), style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(t.Panel), style.Radius(tinadecui.RadiusIsland)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Padding(10, 8, 2)).Children(func() {
					tinadecui.StatusDot(c, col.tone)
					ui.Text(col.name).Style(style.FontSize(t.Type.Compact), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
					ui.Spacer()
					tinadecui.CountBadge(c, len(col.items))
				})
				m.renderBoardCards(c, t, col)
			})
		}
	})
}

func (m *AppModel) renderBoardCards(c *ui.Context, t tinadecui.Tokens, col boardColumn) {
	ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(8)).Children(func() {
			if len(col.items) == 0 && !m.board.loading && m.board.loadErr == "" {
				boardMeta(t, "暂无任务")
			}
			for _, item := range col.items {
				id := item.ID
				label, _, _ := boardStep(item.Status)
				ui.Column().Style(style.Width(style.Fill), style.Background(t.Canvas), style.BorderWidth(1), style.BorderColor(t.BorderCard), style.Radius(tinadecui.RadiusCard), style.Padding(8), style.Gap(6)).Children(func() {
					ui.Text(item.Title).Style(style.Width(style.Fill), style.FontSize(t.Type.Body), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary), style.MaxLines(3))
					boardMeta(t, label+" · "+boardPriority(item.Priority))
					if item.AssigneeID != nil && *item.AssigneeID != "" {
						boardMeta(t, m.AuthorDisplayName(*item.AssigneeID))
					}
					tinadecui.ButtonWith(c, "详情与评论", tinadecui.ButtonOptions{Variant: tinadecui.ButtonGhost, Size: tinadecui.SizeSM, OnClick: func() { m.showBoardItem(id) }})
					if col.key != "done" {
						m.renderBoardAction(c, item)
					}
					if w := m.board.writes[id]; w != nil && w.err != "" {
						boardError(c, t, "更新失败："+w.err, nil)
					}
				})
			}
		})
	})
}

func (m *AppModel) renderBoardAction(c *ui.Context, item *protocol.WorkItemDto) {
	_, action, next := boardStep(item.Status)
	if m.channelReadOnly || next == "" || m.BaseRole == string(protocol.BaseRoleGuest) {
		return
	}
	id := item.ID
	busy := m.board.saving(id)
	if busy {
		action = "更新中…"
	}
	tinadecui.ButtonWith(c, action, tinadecui.ButtonOptions{
		Variant: tinadecui.ButtonOutline, Size: tinadecui.SizeSM, Disabled: busy,
		OnClick: func() { m.AdvanceWorkItemAsync(id, next) },
	})
}

func boardMeta(t tinadecui.Tokens, text string) {
	ui.Text(text).Style(style.FontSize(t.Type.Meta), style.TextColor(t.TextSecondary))
}

func boardError(c *ui.Context, t tinadecui.Tokens, text string, retry func()) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(6, 10), style.Gap(6), style.Align(style.Center)).Children(func() {
		tinadecui.Badge(c, "失败", tinadecui.ToneDanger)
		ui.Text(text).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Meta), style.TextColor(t.TextPrimary))
		if retry != nil {
			tinadecui.ButtonWith(c, "重试", tinadecui.ButtonOptions{Variant: tinadecui.ButtonOutline, Size: tinadecui.SizeSM, OnClick: retry})
		}
	})
}

func (m *AppModel) renderBoardDetail(c *ui.Context, t tinadecui.Tokens, d *boardDetail, mobile bool) {
	item := m.boardItem(d.id)
	reload := func() {
		if !d.loading && !d.draft.sending && m.board.detail == d {
			m.showBoardItem(d.id)
		}
	}
	ui.Row().Style(style.Width(style.Fill), style.Padding(8, 12), style.Gap(8), style.Align(style.Center), style.Shrink(0)).Children(func() {
		tinadecui.IconButton(c, tinadecui.IconArrowLeft, "返回看板", m.closeBoardItem)
		ui.Text("任务详情").Style(style.FontSize(t.Type.Body), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
		ui.Spacer()
		if d.loading {
			boardMeta(t, "加载中…")
		} else if d.draft.sending {
			boardMeta(t, "发送中…")
		} else {
			tinadecui.IconButton(c, tinadecui.IconRefresh, "刷新任务和评论", reload)
		}
	})
	if d.loadErr != "" {
		boardError(c, t, d.loadErr, reload)
	}
	if w := m.board.writes[d.id]; w != nil && w.err != "" {
		boardError(c, t, "更新失败："+w.err, nil)
	}
	if item == nil {
		return
	}
	ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(12), style.Padding(8, 16, 16)).Children(func() {
			ui.Text(item.Title).Style(style.Width(style.Fill), style.FontSize(18), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
			label, _, _ := boardStep(item.Status)
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
				tinadecui.Badge(c, label, tinadecui.ToneNeutral)
				boardMeta(t, boardPriority(item.Priority))
				ui.Spacer()
				m.renderBoardAction(c, item)
			})
			owner := "未分配"
			if item.AssigneeID != nil && *item.AssigneeID != "" {
				owner = m.AuthorDisplayName(*item.AssigneeID)
			}
			boardMeta(t, fmt.Sprintf("负责人：%s · 进度 %d%%", owner, item.ProgressPct))
			if item.DueAt != nil {
				boardMeta(t, "截止时间："+time.UnixMilli(*item.DueAt).Local().Format("2006-01-02 15:04"))
			}
			if len(item.Labels) > 0 {
				boardMeta(t, strings.Join(item.Labels, " · "))
			}
			if item.DescriptionMD != "" {
				tinadecui.RichMarkdown(c, item.DescriptionMD)
			}
			if item.SourceConversationID != nil {
				m.renderBoardSource(c, t, d, *item.SourceConversationID, item.SourceMessageIds)
			}
			ui.Text(fmt.Sprintf("评论 · %d", len(d.comments))).Style(style.FontSize(t.Type.Body), style.FontWeight(style.Semibold), style.TextColor(t.TextPrimary))
			if !d.loading && d.loadErr == "" && len(d.comments) == 0 {
				boardMeta(t, "暂无评论")
			}
			// Newest first so the confirmed reply is visible without jumping to the end.
			for i := len(d.comments) - 1; i >= 0; i-- {
				comment := &d.comments[i]
				name := comment.AuthorName
				if name == "" {
					name = m.AuthorDisplayName(comment.AuthorID)
				}
				ui.Column().Style(style.Width(style.Fill), style.Padding(10), style.Gap(6), style.Radius(tinadecui.RadiusCard), style.Background(t.Panel)).Children(func() {
					boardMeta(t, name+" · "+formatDateDividerLabel(comment.CreatedAt)+" "+formatMessageClock(comment.CreatedAt))
					ui.Text(comment.Body).Style(style.Width(style.Fill), style.FontSize(t.Type.Body), style.TextColor(t.TextPrimary))
				})
			}
		})
	})
	if m.channelReadOnly || m.BaseRole == string(protocol.BaseRoleGuest) {
		return
	}
	if d.draft.err != "" {
		boardError(c, t, d.draft.err, nil)
	}
	ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Padding(10, 12), style.Align(style.Center), style.Shrink(0)).Children(func() {
		send := func() { m.sendBoardComment(d) }
		placeholder := "写评论，Enter 发送"
		if mobile {
			placeholder = "写评论"
		}
		ui.TextArea(d.draft.input).Lines(1, 4).Placeholder(placeholder).OnSubmit(send).
			Style(style.Grow(1), style.MinWidth(0))
		label := "发送"
		if d.draft.sending {
			label = "发送中"
		} else if d.draft.err != "" {
			label = "重试"
		}
		tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{
			Variant: tinadecui.ButtonPrimary, Size: tinadecui.SizeSM, Icon: tinadecui.IconSend,
			Disabled: d.loading || d.draft.sending, OnClick: send,
		})
	})
}

func (m *AppModel) renderBoardSource(c *ui.Context, t tinadecui.Tokens, d *boardDetail, convID string, ids []string) {
	conv := m.conversation(convID)
	if conv == nil {
		boardMeta(t, "来源会话不可用")
		return
	}
	m.renderQuickSwitchRow(c, t, "来源会话", conv.Title, "打开", func() {
		m.closeBoardItem()
		m.SelectConversation(convID)
	})
	for i, id := range ids {
		label := "定位原消息"
		if len(ids) > 1 {
			label = fmt.Sprintf("定位原消息 %d", i+1)
		}
		if d.locating == id {
			label = "正在定位…"
		}
		tinadecui.ButtonWith(c, label, tinadecui.ButtonOptions{
			Variant: tinadecui.ButtonOutline, Size: tinadecui.SizeSM, Disabled: d.locating != "",
			OnClick: func() { m.locateBoardSource(d, convID, id) },
		})
	}
	if d.sourceErr != "" {
		boardError(c, t, d.sourceErr, nil)
	}
}
