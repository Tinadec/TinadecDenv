package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
)

func TestLocalStoreColdStartAndOptimisticReconciliation(t *testing.T) {
	dir := t.TempDir()
	st := NewLocalStore(dir)
	scope := "https://denv.lincube.top|chn_1|usr_1"
	st.SwitchScope(scope)

	st.SaveConversations([]protocol.ConversationDto{
		{ID: "cnv_1", Title: "General", Kind: protocol.ConversationKindGroup},
	})

	// 1. Optimistic send appears immediately at 0ms
	timeline := st.EnqueueOutbox(OutboxItem{
		LocalID:     "local_1",
		ClientMsgID: "cmsg_1",
		ConvID:      "cnv_1",
		SenderID:    "usr_1",
		Body:        "hello local-first",
		Status:      OutboxSending,
		CreatedAt:   1000,
	})
	if len(timeline) != 1 || timeline[0].ID != "local_1" {
		t.Fatalf("expected optimistic message in timeline, got %+v", timeline)
	}

	// 2. Simulate cold restart before server ack -> mid-flight item survives as retryable failed
	st2 := NewLocalStore(dir)
	snap := st2.SwitchScope(scope)
	if len(snap.Conversations) != 1 || snap.Conversations[0].ID != "cnv_1" {
		t.Fatalf("expected cached conversation on cold start, got %+v", snap.Conversations)
	}
	if len(snap.Outbox) != 1 || snap.Outbox[0].Status != OutboxFailed {
		t.Fatalf("expected mid-flight outbox item downgraded to failed on restart, got %+v", snap.Outbox)
	}

	// 3. Server confirms message with matching ClientMsgID -> outbox cleared, seq message kept
	reconciled := st2.AckOutbox("local_1", protocol.MessageDto{
		ID:             "msg_srv_1",
		ConversationID: "cnv_1",
		Seq:            42,
		ClientMsgID:    "cmsg_1",
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       "usr_1",
		Kind:           protocol.MessageKindText,
		BodyText:       "hello local-first",
		CreatedAt:      1001,
	})
	if len(reconciled) != 1 || reconciled[0].ID != "msg_srv_1" || reconciled[0].Seq != 42 {
		t.Fatalf("expected reconciled server message, got %+v", reconciled)
	}
	if len(st2.OutboxMapForConv("cnv_1")) != 0 {
		t.Fatalf("expected outbox empty after ack")
	}
}

func TestMediaCacheSingleflightAndDiskCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(30 * time.Millisecond)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	}))
	defer srv.Close()

	dir := t.TempDir()
	mc := NewMediaCache(dir)
	done := make(chan []byte, 4)
	for i := 0; i < 4; i++ {
		mc.FetchAsync(context.Background(), "/avatar.png", srv.URL, "tok_123", func(_ string, b []byte) {
			done <- b
		})
	}
	for i := 0; i < 4; i++ {
		select {
		case b := <-done:
			if len(b) != 8 {
				t.Fatalf("unexpected bytes len %d", len(b))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for media cache")
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("expected singleflight 1 HTTP hit, got %d", hits.Load())
	}

	// Second cache instance should hit disk with zero HTTP requests
	mc2 := NewMediaCache(dir)
	if b, ok := mc2.Get(srv.URL + "/avatar.png"); !ok || len(b) != 8 {
		t.Fatalf("expected warm disk hit, got ok=%v len=%d", ok, len(b))
	}
}
