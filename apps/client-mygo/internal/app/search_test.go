package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
)

func TestMessageSearchScopeAndPageRetry(t *testing.T) {
	const token = "next +/&=页"
	var continuations atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/v1/search" || q.Get("scope") != "messages" || q.Get("q") != "评审 + 演示" {
			t.Errorf("wrong search: %s", r.URL)
		}
		var res protocol.SearchResponse
		switch q.Get("conversation_id") {
		case "":
			res.Messages = []protocol.MessageDto{{ID: "outside", ConversationID: "cnv_other"}}
		case "cnv_eng":
			switch q.Get("cursor") {
			case "":
				next := token
				res.NextCursor = &next
				res.Messages = []protocol.MessageDto{{ID: "first", ConversationID: "cnv_eng"}}
			case token:
				if continuations.Add(1) == 1 {
					http.Error(w, "temporary outage", http.StatusServiceUnavailable)
					return
				}
				res.Messages = []protocol.MessageDto{{ID: "second", ConversationID: "cnv_eng"}}
			default:
				t.Errorf("wrong cursor: %s", r.URL)
			}
		default:
			t.Errorf("wrong scope: %s", r.URL)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.toggleSearch()
	m.MsgSearchInput.Set(" 评审 + 演示 ")
	m.SearchMessagesAsync()
	deliver()
	assertHit := func(id string) {
		t.Helper()
		if got := m.msgSearch.results; len(got) != 1 || got[0].ID != id {
			t.Fatalf("want %s, got %+v", id, got)
		}
	}
	assertHit("outside")
	m.selectSearchScope(1)
	deliver()
	assertHit("first")
	m.nextSearchPage()
	m.nextSearchPage()
	deliver()
	assertHit("first")
	s := m.msgSearch
	if len(s.retry) != 2 || s.retry[1] != token || len(s.pages) != 1 {
		t.Fatalf("failed page consumed cursor: %+v", s)
	}
	_ = m.loadSearchPage(nil, true, s.retry)
	deliver()
	assertHit("second")
	if s.next != "" || len(s.pages) != 2 || continuations.Load() != 2 {
		t.Fatalf("continuation state: %+v", s)
	}
	m.previousSearchPage()
	deliver()
	assertHit("first")
	m.selectSearchScope(0)
	deliver()
	assertHit("outside")
}

func TestMessageSearchCloseReopenAndWithdraw(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 1 {
			http.Error(w, "old failure", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.SearchResponse{
			Messages:   []protocol.MessageDto{{ID: "recalled", ConversationID: "cnv_other", Seq: 9, BodyText: "old"}, {ID: "changed", ConversationID: "cnv_eng", Seq: 2, BodyText: "old"}},
			Highlights: []protocol.SearchMessageHighlightDto{{MessageID: "changed", Snippet: "old snippet"}},
		})
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.toggleSearch()
	m.MsgSearchInput.Set("old")
	m.SearchMessagesAsync()
	m.toggleSearch()
	m.toggleSearch()
	deliver()
	if m.msgSearch != nil || m.ErrorMessage != "" {
		t.Fatalf("closed search leaked to reopened view: %v %s", m.msgSearch, m.ErrorMessage)
	}
	m.SearchMessagesAsync()
	now := int64(100)
	m.upsertMessageLocked(protocol.MessageDto{ID: "recalled", ConversationID: "cnv_other", Seq: 9, RecalledAt: &now})
	deliver()
	if hits := m.msgSearch.results; len(hits) != 1 || hits[0].ID != "changed" || m.msgSearch.snippets["changed"] != "old snippet" {
		t.Fatalf("late snapshot resurrected recalled text: %+v", hits)
	}
	m.upsertMessageLocked(protocol.MessageDto{ID: "changed", ConversationID: "cnv_eng", Seq: 2, BodyText: "replacement", EditedAt: &now})
	if len(m.msgSearch.results) != 0 || m.msgSearch.snippets["changed"] != "" {
		t.Fatal("stale result after live edit")
	}
	m.SearchMessagesAsync()
	m.showConversation("cnv_other")
	deliver()
	if m.SearchOpen || m.msgSearch != nil {
		t.Fatal("old search survived navigation")
	}
}

func TestSearchReplyViewportSurvivesRefreshAndReturn(t *testing.T) {
	root := protocol.MessageDto{ConversationID: "cnv_eng", ID: "root", Seq: 1, SenderID: "Ada", BodyText: "Review"}
	var replies []protocol.MessageDto
	for i := range 35 {
		replies = append(replies, protocol.MessageDto{
			ConversationID: root.ConversationID, ID: fmt.Sprintf("m_%d", i), Seq: int64(i + 2),
			ThreadRootID: &root.ID, SenderID: "Ada", BodyText: fmt.Sprintf("Review item %02d", i),
		})
	}
	hit := replies[19]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/conversations/cnv_eng/messages":
			if r.Method == http.MethodPost {
				var req struct {
					Thread string `json:"thread_root_id"`
					Body   string `json:"body_text"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Thread != root.ID || req.Body != "draft continues" {
					t.Errorf("wrong thread reply: %+v", req)
				}
				_ = json.NewEncoder(w).Encode(protocol.MessageDto{ID: "sent", Seq: 57, ConversationID: root.ConversationID, ThreadRootID: &req.Thread, BodyText: req.Body, SenderID: "usr_ada"})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.MessagesPageResponse{Items: replies})
		case "/api/v1/conversations/cnv_eng/threads/root":
			_ = json.NewEncoder(w).Encode(protocol.ThreadResponse{RootMessage: root, Replies: replies})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.Authenticated = true
	m.bumpLocked()
	tt := ui.NewTester(m.Render, 390, 760)
	defer tt.Close()
	tt.Frame()
	m.locateMessage(hit.ConversationID, hit.ID, hit.Seq)
	deliver()
	deliver()
	tt.Advance(time.Second)
	visible := func(text string) float32 {
		t.Helper()
		box, found := tt.Find(text)
		if !found || box.Y < 100 || box.Y+box.H > 650 {
			t.Fatalf("%q not visible: found=%t bounds=%v", text, found, box)
		}
		return box.Y
	}
	before := visible(hit.BodyText)
	if err := tt.Click("话题回复输入框"); err != nil {
		t.Fatal(err)
	}
	tt.Type("draft")
	tt.Scroll(ui.Point{X: 150, Y: 360}, 0, 124)
	tt.Advance(time.Second)
	position := visible(hit.BodyText)
	if position >= before {
		t.Fatal("reply list did not scroll")
	}
	m.upsertMessageLocked(protocol.MessageDto{ConversationID: root.ConversationID, ID: "new", Seq: 56, SenderID: "Ben", ThreadRootID: &root.ID, BodyText: "New comment"})
	m.bumpLocked()
	tt.Advance(time.Second)
	tt.Type(" continues")
	if y := visible(hit.BodyText); y != position || m.ThreadReplyInput.Peek() != "draft continues" {
		t.Fatalf("live reply moved the reader or stole focus: %.1f -> %.1f, %q", position, y, m.ThreadReplyInput.Peek())
	}
	if err := tt.Click("返回对话"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	visible(hit.BodyText)
	if m.ActiveThreadRoot != nil || !tt.HasText("回到最新消息") {
		t.Fatal("return left the historical conversation")
	}
	m.OpenThreadAsync(hit)
	deliver()
	tt.Advance(time.Second)
	if err := tt.Click("发送回复"); err != nil {
		t.Fatal(err)
	}
	deliver()
	tt.Advance(time.Second)
	if b, ok := tt.Find("draft continues"); !ok || b.Y < 100 || b.Y+b.H > 710 || m.ThreadReplyInput.Peek() != "" {
		t.Fatalf("accepted reply not visible above the composer: %+v", b)
	}
	if err := tt.Click("话题回复输入框"); err != nil {
		t.Fatal(err)
	}
	tt.Type("another draft")
	tt.Key(ui.Ctrl, ui.KeyF)
	tt.Advance(time.Second)
	tt.Type("next")
	if m.MsgSearchInput.Peek() != "next" || m.localStore.LoadThreadDraft(root.ConversationID, root.ID) != "another draft" {
		t.Fatal("search remained hidden behind the thread or lost the reply draft")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	if m.SearchOpen || !tt.HasText("回到最新消息") {
		t.Fatal("escape did not return to history")
	}
}
