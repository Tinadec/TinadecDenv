package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func TestThreadReplyIdentityIncludesSender(t *testing.T) {
	a := protocol.MessageDto{ID: "one", SenderID: "A", ClientMsgID: "same", Seq: 2}
	b := protocol.MessageDto{ID: "two", SenderID: "B", ClientMsgID: "same", Seq: 3}
	replies := mergeReply(mergeReply(nil, b), a)
	a.BodyText = "edited"
	replies = mergeReply(replies, a)
	if len(replies) != 2 || replies[0].BodyText != "edited" || replies[1].ID != "two" {
		t.Fatalf("reply overwritten by another author: %+v", replies)
	}
}

func TestNarrowWindowRetainsControlsAndSection(t *testing.T) {
	m, _ := newChatTestModel(t, "https://client.example")
	m.Authenticated = true
	minimized, maximized, closed := false, false, false
	m.SetWindowControls(&WindowControls{Minimize: func() { minimized = true }, ToggleMax: func() { maximized = !maximized }, IsMaximized: func() bool { return maximized }, Close: func() { closed = true }})
	m.ShellState.SelectSection("inbox")
	m.bumpLocked()
	tt := ui.NewTester(m.Render, 1220, 800)
	defer tt.Close()
	tt.Frame()
	tt.Resize(360, 640)
	tt.Advance(time.Second)
	if !m.MobileMode || m.MobileTab != "inbox" || !tt.HasText("仅看未读") {
		t.Fatalf("narrow layout dropped inbox: %v", tt.Texts())
	}
	for _, label := range []string{"最小化", "最大化", "还原窗口", "关闭"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(200 * time.Millisecond)
	}
	if !minimized || maximized || !closed {
		t.Fatal("title bar actions clipped or covered")
	}
	tt.Resize(1200, 800)
	tt.Advance(time.Second)
	if m.MobileMode || !tt.HasText("仅看未读") {
		t.Fatal("widening the window lost the active section")
	}
}

func TestChatResizeFollowsOnlyLiveTail(t *testing.T) {
	m, _ := newChatTestModel(t, "https://chat.example")
	m.Authenticated = true
	m.conversation("cnv_eng").Title = "Engineering"
	for i := range 25 {
		m.Messages = append(m.Messages, protocol.MessageDto{ID: time.Unix(int64(i), 0).UTC().String(), ConversationID: "cnv_eng", SenderID: "user", Seq: int64(i + 1), BodyText: "窗口缩窄后现有内容会换行，阅读到末尾的用户应当继续看到最后一条消息。"})
	}
	m.bumpLocked()
	tt := ui.NewTester(m.Render, 1220, 760)
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)
	m.WSConnected = true
	m.bumpLocked()
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("实时已连接") {
		t.Fatal("header missed websocket handshake")
	}
	tt.Resize(390, 760)
	tt.Advance(time.Second)
	if m.chatScroll.MaxY() <= 0 || m.chatScroll.MaxY()-m.chatScroll.Y() > 2 {
		t.Fatalf("live tail lost on resize: %.0f / %.0f", m.chatScroll.Y(), m.chatScroll.MaxY())
	}
	m.chatScroll.ScrollTo(0, 0)
	tt.Advance(300 * time.Millisecond)
	tt.Resize(1220, 760)
	tt.Advance(time.Second)
	if m.chatScroll.MaxY() <= 0 || m.chatScroll.Y() > 2 {
		t.Fatal("resize dragged a reader away from earlier messages")
	}
}

func TestInboxFilterDuringFetchAndPagedRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path == "/api/v1/inbox/read" {
			var body struct {
				Category string   `json:"category"`
				All      bool     `json:"mark_all"`
				IDs      []string `json:"item_ids"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Category != "mentions" || !body.All || len(body.IDs) != 0 {
				t.Errorf("wrong bulk scope: %+v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]int{"unread_count": 3})
			return
		}
		if q.Get("filter") == "all" {
			_ = json.NewEncoder(w).Encode(sdk.InboxResponse{Items: []sdk.InboxItem{{ItemID: "old"}}, UnreadCount: 10})
			return
		}
		if q.Get("filter") != "mentions" || q.Get("unread_only") != "1" {
			t.Errorf("lost filter: %s", r.URL.RawQuery)
		}
		page := sdk.InboxResponse{Items: []sdk.InboxItem{{ItemID: "first", Category: "mentions"}}, UnreadCount: 5, CountsByCategory: map[string]int{"mentions": 2, "tasks": 3}, NextCursor: "page2"}
		if q.Get("cursor") == "page2" {
			page.Items = append(page.Items, sdk.InboxItem{ItemID: "second", Category: "mentions"})
			page.NextCursor = ""
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.activeClient.SetAuth("token", "refresh", "channel")
	m.RefreshInboxAsync()
	m.changeInboxFilter(inboxFilter{tab: 1, unread: true})
	deliver()
	deliver()
	if len(m.InboxItems) != 1 || m.InboxItems[0].ItemID != "first" || m.inboxCursor != "page2" {
		t.Fatalf("old response replaced filter: %+v", m.InboxItems)
	}
	if err := m.fetchInbox(t.Context(), false, m.inboxCursor, false); err != nil {
		t.Fatal(err)
	}
	deliver()
	m.invalidateInbox()
	deliver()
	if len(m.InboxItems) != 2 || m.InboxItems[1].ItemID != "second" || !m.inboxChanged {
		t.Fatalf("live update discarded or duplicated page: %+v", m.InboxItems)
	}
	if err := m.MarkAllInboxReadSync(t.Context()); err != nil {
		t.Fatal(err)
	}
	deliver()
	if len(m.InboxItems) != 0 || m.InboxUnreadCount != 3 || m.inboxCounts["tasks"] != 3 || m.inboxCounts["mentions"] != 0 {
		t.Fatal("marking one category changed another")
	}
	m.resetWorkspace()
	if m.inboxFilter != (inboxFilter{}) || m.inboxChanged || m.inboxCursor != "" {
		t.Fatal("filter leaked to next workspace")
	}
}
