package core

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/testutil"
)

const fileScope = "server|channel|alice"

func fileSend(conv string) OutboxItem {
	return OutboxItem{ConvID: conv, SenderID: "alice", Attachment: OutboxAttachment{Name: "a.txt", Size: 3, MimeType: "text/plain"}}
}

func queueFileSend(t *testing.T, s *LocalStore, conv string) OutboxItem {
	t.Helper()
	item, err := s.QueueAttachment(t.Context(), fileScope, fileSend(conv), strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func checkFileSend(t *testing.T, s *LocalStore, item OutboxItem) {
	t.Helper()
	f, err := s.OpenQueuedAttachment(item)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if data, err := io.ReadAll(f); err != nil || string(data) != "abc" {
		t.Fatalf("staged bytes %q: %v", data, err)
	}
}

func checkStagedCount(t *testing.T, s *LocalStore, want int) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.dir, scopeFilename(fileScope)+".files"))
	if (err != nil && !errors.Is(err, os.ErrNotExist)) || len(entries) != want {
		t.Fatalf("want %d staged files, got %v: %v", want, entries, err)
	}
}

func TestAttachmentRestartAndUpload(t *testing.T) {
	dir := testutil.CacheDir(t)
	s := NewLocalStore(dir)
	s.SwitchScope(fileScope)
	s.SaveDraft("chat", "still composing")
	item := queueFileSend(t, s, "chat")
	if item.Body != "a.txt" || item.Status != OutboxSending || item.ClientMsgID == "" || item.LocalID == "" {
		t.Fatal(item)
	}
	s.SwitchScope("other|channel|alice")
	if _, err := s.ConfirmAttachmentUpload(t.Context(), item, "wrong"); err == nil {
		t.Fatal("accepted a different workspace's upload")
	}
	for _, id := range []string{"", "uploaded"} {
		s = NewLocalStore(dir)
		snap := s.SwitchScope(fileScope)
		if len(snap.Outbox) != 1 || snap.Outbox[0].Status != OutboxFailed || snap.Drafts["chat"] != "still composing" {
			t.Fatalf("restart: %v, drafts %v", snap.Outbox, snap.Drafts)
		}
		if _, err := s.ConfirmAttachmentUpload(t.Context(), item, "late"); err == nil {
			t.Fatal("accepted upload for failed send")
		}
		retry := snap.Outbox[0]
		retry.Status, retry.Error = OutboxSending, ""
		if retry != item || retry.Attachment.ID != id {
			t.Fatalf("lost retry identity or proof: %+v", retry)
		}
		s.EnqueueOutbox(retry)
		if id != "" {
			if _, err := s.ConfirmAttachmentUpload(t.Context(), retry, "replacement"); err == nil {
				t.Fatal("replaced a saved proof")
			}
			continue
		}
		checkFileSend(t, s, retry)
		var err error
		item, err = s.ConfirmAttachmentUpload(t.Context(), retry, "uploaded")
		if err != nil || retry.Attachment.ID != "" {
			t.Fatalf("confirmation mutated the input or failed: %v", err)
		}
		checkStagedCount(t, s, 0)
	}
}

type duringFileRead func()

func (fn duringFileRead) Read(p []byte) (int, error) {
	fn()
	return copy(p, "abc"), io.EOF
}

func TestAttachmentInterruptedStaging(t *testing.T) {
	s := NewLocalStore(testutil.CacheDir(t))
	s.SwitchScope(fileScope)
	item := fileSend("chat")
	for _, size := range []int64{0, 2, 4, (64 << 20) + 1} {
		bad := item
		bad.Attachment.Size = size
		if _, err := s.QueueAttachment(t.Context(), fileScope, bad, strings.NewReader("abc")); err == nil {
			t.Fatalf("accepted size %d", size)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := s.QueueAttachment(ctx, fileScope, item, duringFileRead(cancel)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	switchUser := duringFileRead(func() { s.SwitchScope("server|channel|bob") })
	if _, err := s.QueueAttachment(t.Context(), fileScope, item, switchUser); err == nil || len(s.OutboxMapForConv("chat")) != 0 {
		t.Fatal("send crossed users")
	}
	if snap := s.SwitchScope(fileScope); len(snap.Outbox) != 0 {
		t.Fatal(snap.Outbox)
	}
	checkStagedCount(t, s, 0)
}

func TestAttachmentCancelledAttemptCannotConfirmRetry(t *testing.T) {
	s := NewLocalStore(testutil.CacheDir(t))
	s.SwitchScope(fileScope)
	item := queueFileSend(t, s, "chat")
	other := queueFileSend(t, s, "other")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.PauseAttachmentSends(item.ConvID)
	s.EnqueueOutbox(item)
	if _, err := s.ConfirmAttachmentUpload(ctx, item, "old"); !errors.Is(err, context.Canceled) {
		t.Fatalf("late attempt replaced the retry: %v", err)
	}
	checkFileSend(t, s, item)
	checkFileSend(t, s, other)
	if got, err := s.ConfirmAttachmentUpload(t.Context(), item, "new"); err != nil || got.Attachment.ID != "new" {
		t.Fatalf("retry did not keep its own receipt: %+v %v", got, err)
	}
	checkStagedCount(t, s, 1)
}

func TestAttachmentSnapshotFailure(t *testing.T) {
	s := NewLocalStore(testutil.CacheDir(t))
	s.SwitchScope(fileScope)
	item := queueFileSend(t, s, "chat")
	path := filepath.Join(s.dir, scopeFilename(fileScope))
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueAttachment(t.Context(), fileScope, fileSend("chat"), strings.NewReader("abc")); err == nil {
		t.Fatal("queued without a snapshot")
	}
	if _, err := s.ConfirmAttachmentUpload(t.Context(), item, "not-saved"); err == nil {
		t.Fatal("confirmed without a snapshot")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.SaveDraft("chat", "later")
	if got := s.OutboxMapForConv("chat"); len(got) != 1 || got[item.LocalID] != item {
		t.Fatal(got)
	}
	checkStagedCount(t, s, 1)
	checkFileSend(t, s, item)
	path = filepath.Join(path+".files", stagedFilename(item.LocalID))
	if err := os.Truncate(path, 1); err != nil {
		t.Fatal(err)
	}
	if f, err := s.OpenQueuedAttachment(item); err == nil {
		f.Close()
		t.Fatal("opened truncated file")
	}
}

func TestAttachmentRetirement(t *testing.T) {
	s := NewLocalStore(testutil.CacheDir(t))
	s.SwitchScope(fileScope)
	keep := queueFileSend(t, s, "keep")
	for _, action := range []string{"ack", "push", "history", "hidden", "discard", "forget"} {
		item := queueFileSend(t, s, action)
		m := protocol.MessageDto{ID: "server-" + action, ConversationID: action, SenderID: item.SenderID, ClientMsgID: item.ClientMsgID}
		switch action {
		case "ack":
			s.AckOutbox(item.LocalID, m)
		case "push":
			s.MergeMessages(action, []protocol.MessageDto{m}, false)
		case "history":
			s.ConfirmPageReceipts(action, []protocol.MessageDto{m})
		case "hidden":
			s.ConfirmHiddenSend(&m)
		case "discard":
			s.MarkOutboxFailed(action, item.LocalID, "offline")
			s.DiscardOutbox(action, item.LocalID)
		case "forget":
			if err := s.ForgetConversation(action, ""); err != nil {
				t.Fatal(err)
			}
		}
		s.EnqueueOutbox(item)
		if _, err := s.ConfirmAttachmentUpload(t.Context(), item, "late"); err == nil || len(s.OutboxMapForConv(action)) != 0 {
			t.Fatalf("%s resurrected a send", action)
		}
		checkStagedCount(t, s, 1)
		checkFileSend(t, s, keep)
	}
}
