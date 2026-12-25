package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
)

func TestOutboxReceiptBelongsToAuthorAndConversation(t *testing.T) {
	s := NewLocalStore(t.TempDir())
	s.SwitchScope("test|channel|me")
	pending := OutboxItem{LocalID: "local_one", ClientMsgID: "same", SenderID: "me", ConvID: "A", Body: "mine", Status: OutboxSending}
	s.EnqueueOutbox(pending)
	pending.ConvID = "B"
	s.EnqueueOutbox(pending)
	peer := protocol.MessageDto{ID: "peer", ConversationID: "A", SenderID: "peer", ClientMsgID: "same", BodyText: "theirs", Seq: 1}
	mine := protocol.MessageDto{ID: "mine", ConversationID: "A", SenderID: "me", ClientMsgID: "same", BodyText: "mine", Seq: 2}
	got := s.MergeMessages("A", []protocol.MessageDto{peer, peer}, true)
	if len(got) != 2 || got[0].ID != "peer" || got[1].ID != "local_one" {
		t.Fatalf("peer echo swallowed pending send: %+v", got)
	}
	if s.AckOutbox("local_one", protocol.MessageDto{ID: "missing_scope", ClientMsgID: "same"}) != nil {
		t.Fatal("ambiguous receipt picked a conversation")
	}
	got = s.MergeMessages("A", []protocol.MessageDto{mine, peer, mine}, true)
	if len(got) != 2 || got[0].ID != "peer" || got[1].ID != "mine" || s.MarkOutboxFailed("A", "local_one", "late timeout") {
		t.Fatalf("late failure or replay corrupted delivery: %+v", got)
	}
	if other, ok := s.FindOutbox("B", "local_one"); !ok || other.Status != OutboxSending {
		t.Fatalf("wrong conversation acknowledged: %+v", other)
	}
	if !s.MarkOutboxFailed("B", "local_one", "timeout") {
		t.Fatal("expected B failure")
	}
	if got = s.DiscardOutbox("B", "local_one"); len(got) != 0 {
		t.Fatalf("discarded B still visible: %+v", got)
	}
	if got = s.GetMessages("A"); len(got) != 2 {
		t.Fatalf("discard changed A: %+v", got)
	}
}

func TestRESTWindowCannotResurrectRecalledOrLosePush(t *testing.T) {
	s := NewLocalStore(t.TempDir())
	s.SwitchScope("test|channel|user")
	stamp := int64(14)
	prior := []protocol.MessageDto{{ID: "early", Seq: 1}, {ID: "old", Seq: 3, RecalledAt: &stamp}, {ID: "changed", Seq: 4, EditedAt: &stamp, BodyText: "new"}, {ID: "push", Seq: 6}}
	s.MergeMessages("A", prior, false)
	stale := []protocol.MessageDto{{ID: "old", Seq: 3, BodyText: "hidden"}, {ID: "changed", Seq: 4, BodyText: "stale"}, {ID: "foreign", ConversationID: "B", Seq: 6}}
	got := s.MergeMessages("A", stale, true)
	if len(got) != 4 || got[0].ID != "early" || got[1].RecalledAt == nil || got[1].BodyText != "" || got[2].BodyText != "new" || got[3].ID != "push" {
		t.Fatalf("stale page changed history: %+v", got)
	}
}

func TestScopedMediaDoesNotForwardCredentials(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Channel-Id") != "" {
			t.Error("cross-origin media included workspace credentials")
		}
		fmt.Fprint(w, "cdn")
	}))
	defer cdn.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Channel-Id") != "A" {
			t.Error("private media lacked workspace credentials")
		}
		http.Redirect(w, r, cdn.URL+"/redirected", http.StatusFound)
	}))
	defer origin.Close()
	dir := t.TempDir()
	a, b := NewScopedMediaCache(dir, "first", "A"), NewScopedMediaCache(dir, "second", "B")
	for _, path := range []string{"/avatar", cdn.URL + "/direct"} {
		done := make(chan string, 1)
		a.FetchAsync(t.Context(), path, origin.URL, "test", func(url string, data []byte) {
			if string(data) != "cdn" {
				t.Error("wrong response")
			}
			done <- url
		})
		select {
		case url := <-done:
			if _, ok := b.Get(url); ok {
				t.Fatal("media crossed login scope")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("asset did not arrive")
		}
	}
}
