package app

import (
	"fmt"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func (m *AppModel) renderMessageSearch(c *ui.Context, t tinadecui.Tokens) {
	ui.Column().Style(style.Width(style.Fill), style.Padding(6, 12), style.Shrink(0)).Children(func() {
		tinadecui.IslandWith(c, tinadecui.IslandOptions{Padding: 8, Gap: 6, Radius: tinadecui.RadiusIsland, Background: t.Panel}, func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.TextInput(m.MsgSearchInput).Placeholder("搜索消息").OnChange(func() {
					if m.msgSearch != nil {
						m.msgSearch = nil
						m.Rev.Set(m.Rev.Peek() + 1)
					}
				}).OnTextKey(func(k ui.TextKey) bool {
					if k.Key != ui.KeyEscape {
						return false
					}
					m.toggleSearch()
					return true
				}).OnSubmit(m.SearchMessagesAsync).Style(style.MinWidth(0), style.Grow(1), style.Height(34)).AutoFocus()
				tinadecui.ButtonWith(c, "搜索", tinadecui.ButtonOptions{Variant: tinadecui.ButtonPrimary, Size: tinadecui.SizeSM, OnClick: m.SearchMessagesAsync})
				tinadecui.IconButton(c, tinadecui.IconClose, "关闭搜索", m.toggleSearch)
			})
			ui.DynamicOn(m.Rev.Get, func(int) { m.renderSearchControls(c, t) })
			type resultPage struct {
				search *messageSearch
				page   int
			}
			// Reset the scroll position on a different page, not on a chat update.
			ui.DynamicOn(func() resultPage {
				m.Rev.Get()
				if s := m.msgSearch; s != nil && len(s.results) > 0 {
					return resultPage{s, len(s.pages)}
				}
				return resultPage{}
			}, func(page resultPage) {
				if s := page.search; s != nil {
					ui.ScrollView().Style(style.MaxHeight(158), style.Width(style.Fill)).Children(func() {
						ui.DynamicOn(m.Rev.Get, func(int) {
							for i := range s.results {
								m.renderSearchHit(t, &s.results[i], s.snippets[s.results[i].ID])
							}
						})
					})
				}
			})
		}).Style(style.Width(style.Fill))
	})
}

func (m *AppModel) renderSearchControls(c *ui.Context, t tinadecui.Tokens) {
	s := m.msgSearch
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(4)).Children(func() {
		if m.ActiveConvID != "" && !sdk.IsGlobalDMID(m.ActiveConvID) {
			index := 0
			if m.searchScope != "" {
				index = 1
			}
			tinadecui.SegmentedTabsControlled(c, index, []string{"频道", "当前会话"}, m.selectSearchScope)
		} else {
			ui.Text("频道消息").Style(style.TextColor(t.TextSecondary), style.FontSize(12))
		}
		ui.Spacer()
		switch {
		case s == nil:
			return
		case s.loading:
			ui.Text("搜索中…").Style(style.TextColor(t.TextSecondary), style.FontSize(12))
		case len(s.retry) > 0:
			ui.Text("搜索失败").Style(style.TextColor(t.TextSecondary), style.FontSize(12))
			tinadecui.ButtonWith(c, "重试", tinadecui.ButtonOptions{Size: tinadecui.SizeSM, Variant: tinadecui.ButtonOutline, OnClick: func() { _ = m.loadSearchPage(nil, true, s.retry) }})
		case len(s.pages) > 1 || s.next != "":
			tinadecui.ButtonWith(c, "上一页", tinadecui.ButtonOptions{Size: tinadecui.SizeSM, Variant: tinadecui.ButtonGhost, Disabled: len(s.pages) <= 1, OnClick: m.previousSearchPage})
			ui.Text(fmt.Sprintf("%d", len(s.pages))).Style(style.TextColor(t.TextSecondary), style.FontSize(12))
			tinadecui.ButtonWith(c, "下一页", tinadecui.ButtonOptions{Size: tinadecui.SizeSM, Variant: tinadecui.ButtonGhost, Disabled: s.next == "", OnClick: m.nextSearchPage})
		}
	})
	if s != nil && len(s.results) == 0 && !s.loading && s.retry == nil {
		ui.Text("没有匹配的消息").Style(style.FontSize(12), style.TextColor(t.TextSecondary))
	}
}

func (m *AppModel) renderSearchHit(t tinadecui.Tokens, hit *protocol.MessageDto, snippet string) {
	convID, id, seq := hit.ConversationID, hit.ID, hit.Seq
	source := m.AuthorDisplayName(hit.SenderID)
	if conv := m.conversation(convID); conv != nil && m.searchScope == "" {
		source = conv.Title + " · " + source
	}
	if snippet == "" {
		snippet = hit.BodyText
	}
	ui.Column().Style(style.Width(style.Fill), style.Padding(5, 8), style.Gap(3), style.Radius(tinadecui.RadiusControl), style.Cursor(style.CursorPointer), style.Hover(style.Background(t.Hover))).Role(ui.RoleButton).Focusable().OnClick(func() {
		m.locateMessage(convID, id, seq)
	}).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text(source).Style(style.FontSize(11), style.TextColor(t.TextSecondary), style.Grow(1), style.MinWidth(0), style.MaxLines(1))
			ui.Text(formatDateDividerLabel(hit.CreatedAt)+" "+formatMessageClock(hit.CreatedAt)).Style(style.FontSize(11), style.TextColor(t.TextSecondary), style.Shrink(0))
		})
		ui.Text(snippet).Style(style.Width(style.Fill), style.MaxLines(1), style.FontSize(13), style.TextColor(t.TextPrimary))
	})
}
