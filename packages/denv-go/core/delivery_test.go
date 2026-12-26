package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
)

func TestQueueDraftSurvivesRestartWithoutDuplicatingText(t *testing.T) {
	dir := t.TempDir()
	s := NewLocalStore(dir)
	s.SwitchScope("workspace")
	s.SaveDraft("thread:root", "first")
	s.SaveDraft("room", "unrelated")
	item, err := s.QueueDraft("thread:root", OutboxItem{ConvID: "room", SenderID: "me", ThreadRootID: "root", ReplyToID: "root", Body: "first"})
	if err != nil {
		t.Fatal(err)
	}
	s = NewLocalStore(dir)
	cold := s.SwitchScope("workspace")
	if s.Draft("thread:root") != "" || s.Draft("room") != "unrelated" || len(cold.Outbox) != 1 || s.FailedOutboxPreviews()["room"] != "first" {
		t.Fatalf("incorrect recovered state: %+v", cold)
	}
	got := cold.Outbox[0]
	if got.Status != OutboxFailed || got.ThreadRootID != "root" || got.ReplyToID != "root" || got.ClientMsgID == "" || got.ClientMsgID != item.ClientMsgID {
		t.Fatalf("lost delivery identity: %+v", got)
	}
	s.SaveDraft("thread:root", "next")
	s.EnqueueOutbox(item)
	if s.Draft("thread:root") != "next" || len(s.FailedOutboxPreviews()) != 0 || len(s.GetMessages("room")) != 1 {
		t.Fatal("retry consumed a new draft or duplicated the original")
	}
}

func TestQueueDraftWriteFailureLeavesComposerIntact(t *testing.T) {
	dir := t.TempDir()
	s := NewLocalStore(dir)
	s.SwitchScope("workspace")
	if err := os.WriteFile(filepath.Join(dir, "scopes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.SaveDraft("room", "keep me")
	_, err := s.QueueDraft("room", OutboxItem{ConvID: "room", Body: "keep me"})
	if err == nil || s.Draft("room") != "keep me" || len(s.GetMessages("room")) != 0 {
		t.Fatalf("failed write consumed the draft or staged an untracked send: %v", err)
	}
}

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

func TestOutboxScopedReceiptsAndRetryIdentity(t *testing.T) {
	dir := t.TempDir()
	const scope = "server|channel|me"
	s := NewLocalStore(dir)
	s.SwitchScope(scope)
	item := OutboxItem{ConvID: "room", SenderID: "me", ClientMsgID: "shared", LocalID: "local_a", ThreadRootID: "a", Status: OutboxFailed}
	other := item
	other.LocalID, other.ThreadRootID = "local_b", "b"
	s.EnqueueOutbox(item)
	s.EnqueueOutbox(other)
	mine := item.ToOptimisticMessage()
	mine.ID, mine.ChannelID, mine.Seq = "mine", "channel", 6
	agent, peer, different, foreign := mine, mine, mine, mine
	agent.ID, agent.Seq, agent.SenderKind = "agent", 1, protocol.MessageSenderKindAgent
	peer.ID, peer.Seq, peer.SenderID = "peer", 2, "peer"
	different.ID, different.Seq, different.ThreadRootID = "main", 3, nil
	foreign.ID, foreign.Seq, foreign.ChannelID = "foreign", 4, "other"
	bad := []protocol.MessageDto{agent, peer, different, foreign, item.ToOptimisticMessage()}
	for i := range bad {
		s.ConfirmHiddenSend(&bad[i])
	}
	if s.ConfirmPageReceipts("room", bad) || len(s.OutboxMapForConv("room")) != 2 {
		t.Fatal("hidden or historical receipt consumed a different send")
	}
	s.MergeMessages("room", bad, true)
	if !s.MarkOutboxFailed("room", item.LocalID, "timeout") {
		t.Fatal("latest page confirmed an unrelated send")
	}
	s.DiscardOutbox("room", item.LocalID)
	if got := s.EnqueueOutbox(item); len(got) != 5 || got[0].ID != agent.ID || got[1].ID != peer.ID || got[2].ID != different.ID {
		t.Fatalf("wrong delivery suppressed a retry or crossed channels: %+v", got)
	}
	legacy := mine
	legacy.ChannelID, legacy.SenderKind = "", ""
	s.MergeMessages("room", []protocol.MessageDto{legacy}, true)
	s.EnqueueOutbox(item)
	cold := NewLocalStore(dir).SwitchScope(scope)
	rows := cold.MessagesByConv["room"]
	if len(cold.Outbox) != 1 || cold.Outbox[0].LocalID != other.LocalID || len(rows) != 4 || rows[3].ID != mine.ID {
		t.Fatalf("legacy confirmation replaced a different delivery: %+v %+v", cold.Outbox, rows)
	}
}

func TestOutboxHTTPOnlyCompletesUniqueNonConflictingReceipt(t *testing.T) {
	s := NewLocalStore(t.TempDir())
	s.SwitchScope("server|channel|me")
	item := OutboxItem{ConvID: "room", SenderID: "me", ClientMsgID: "client", LocalID: "local_one", ThreadRootID: "topic"}
	s.EnqueueOutbox(item)
	wrong := "other"
	for _, msg := range []protocol.MessageDto{
		{ID: "agent", SenderKind: protocol.MessageSenderKindAgent}, {ID: "channel", ChannelID: wrong},
		{ID: "topic", ThreadRootID: &wrong}, {ID: "peer", SenderID: wrong},
		{ID: "conversation", ConversationID: wrong}, {ID: "client", ClientMsgID: wrong},
	} {
		s.AckOutbox(item.LocalID, msg)
		if _, ok := s.FindOutbox(item.ConvID, item.LocalID); !ok {
			t.Fatalf("conflicting HTTP receipt consumed send: %+v", msg)
		}
	}
	got := s.AckOutbox(item.LocalID, protocol.MessageDto{ID: "accepted", Seq: 8})
	if len(got) != 1 || got[0].ID != "accepted" || got[0].SenderID != item.SenderID || got[0].ConversationID != item.ConvID ||
		got[0].ClientMsgID != item.ClientMsgID || got[0].ThreadRootID == nil || *got[0].ThreadRootID != item.ThreadRootID {
		t.Fatalf("lost unique request identity: %+v", got)
	}
}

func TestReadThroughOwnStopsAtMissingPeerAndAgentSequences(t *testing.T) {
	s := NewLocalStore(t.TempDir())
	s.SwitchScope("workspace")
	s.MergeMessages("chat", []protocol.MessageDto{
		{ID: "second", SenderID: "me", Seq: 2},
		{ID: "other", SenderID: "peer", Seq: 3},
		{ID: "agent", SenderID: "me", SenderKind: protocol.MessageSenderKindAgent, Seq: 4},
		{ID: "fifth", SenderID: "me", Seq: 5},
	}, false)
	if got := s.ReadThroughOwn("chat", "me", 0); got != 0 {
		t.Fatalf("skipped a missing receipt: %d", got)
	}
	s.MergeMessages("chat", []protocol.MessageDto{{ID: "first", SenderID: "me", Seq: 1}}, false)
	if got := s.ReadThroughOwn("chat", "me", 0); got != 2 {
		t.Fatalf("out-of-order sends must stop before a peer: %d", got)
	}
	if got := s.ReadThroughOwn("chat", "me", 3); got != 3 {
		t.Fatalf("agent was treated as the user: %d", got)
	}
	if got := s.ReadThroughOwn("chat", "me", 4); got != 5 {
		t.Fatalf("confirmed tail after a gap: %d", got)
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
