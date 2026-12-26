package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
)

func TestAttachmentBatchStagedBeforeUploadAndBoundToOriginalRoom(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	var uploads, posts atomic.Int32
	names := []string{"first.txt", "second.txt"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/attachments/upload":
			i := int(uploads.Add(1)) - 1
			if i == 0 {
				close(started)
				<-resume
			}
			data, err := io.ReadAll(r.Body)
			if i >= len(names) || err != nil || string(data) != names[i] || r.URL.Query().Get("file_name") != names[i] || r.URL.Query().Get("scope_id") != "cnv_eng" {
				t.Errorf("wrong file, order or conversation on upload %d: %v", i, err)
				http.Error(w, "wrong upload", 400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "att_" + names[i], "uploader_id": "usr_ada"})
		case "/api/v1/conversations/cnv_eng/messages":
			i := int(posts.Add(1)) - 1
			var msg protocol.MessageDto
			if i >= len(names) || json.NewDecoder(r.Body).Decode(&msg) != nil || msg.BodyText != names[i] {
				t.Errorf("wrong message on post %d", i)
				http.Error(w, "wrong post", 400)
				return
			}
			msg.ID, msg.Seq = "msg_"+names[i], int64(i+1)
			_ = json.NewEncoder(w).Encode(msg)
		default:
			t.Errorf("wrong room: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer release()
	m, deliver := newChatTestModel(t, srv.URL)
	m.BeginReply(protocol.MessageDto{ID: "quoted", ConversationID: "cnv_eng"})
	m.ComposerInput.Set("still composing")
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, names[0]), filepath.Join(dir, names[1])}
	for i, p := range paths {
		if err := os.WriteFile(p, []byte(names[i]), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m.UploadFilesFromPathsAsync(paths)
	paths[1] = paths[0]
	deliver()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first upload did not start")
	}
	if len(m.pendingMessages()) != 2 || m.ReplyToMessage == nil || m.ReplyToMessage.ID != "quoted" || m.ComposerInput.Peek() != "still composing" {
		t.Fatal("a blocked upload lost the batch, draft or quote")
	}
	if err := os.Remove(filepath.Join(dir, names[1])); err != nil {
		t.Fatal(err)
	}
	m.showConversation("cnv_other")
	m.ComposerInput.Set("other draft")
	release()
	deliver()
	deliver()
	sent := m.localStore.GetMessages("cnv_eng")
	if len(m.Messages) != 0 || m.ComposerInput.Peek() != "other draft" || uploads.Load() != 2 || posts.Load() != 2 || len(sent) != 2 || len(m.localStore.OutboxMapForConv("cnv_eng")) != 0 {
		t.Fatalf("batch crossed rooms or did not finish: %d uploads, %d posts", uploads.Load(), posts.Load())
	}
	for i, msg := range sent {
		a := MessageAttachments(msg)
		if msg.ID != "msg_"+names[i] || len(a) != 1 || a[0].ID != "att_"+names[i] {
			t.Fatalf("wrong delivered attachment at %d", i)
		}
	}
}

func TestAttachmentForeignUploaderKeepsOriginalForRetry(t *testing.T) {
	var uploads, posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/attachments/upload" {
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != "kept" {
				t.Errorf("wrong retry data: %v", err)
			}
			if uploads.Add(1) == 1 {
				io.WriteString(w, `{"id":"foreign","uploader_id":"other"}`)
				return
			}
			io.WriteString(w, `{"id":"ours","uploader_id":"usr_ada"}`)
			return
		}
		posts.Add(1)
		var msg protocol.MessageDto
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
		}
		msg.ID, msg.Seq = "confirmed", 1
		_ = json.NewEncoder(w).Encode(msg)
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	path := filepath.Join(t.TempDir(), "draft.txt")
	if err := os.WriteFile(path, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	m.UploadFilesFromPathsAsync([]string{path})
	deliver()
	deliver()
	if len(m.pendingMessages()) != 1 || posts.Load() != 0 {
		t.Fatal("foreign upload produced a message")
	}
	item, ok := m.OutboxStatusFor(m.pendingMessages()[0].ID)
	if !ok || item.Attachment.ID != "" || item.Status != core.OutboxFailed {
		t.Fatal("foreign receipt consumed the local file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	m.RetryOutboxMessageAsync(item.LocalID)
	deliver()
	if len(m.Messages) != 1 || uploads.Load() != 2 || posts.Load() != 1 || m.Messages[0].ClientMsgID != item.ClientMsgID {
		t.Fatal("retry did not reuse the queued bytes and identity")
	}
	if a := MessageAttachments(m.Messages[0]); len(a) != 1 || a[0].ID != "ours" {
		t.Fatal("message referenced a foreign attachment")
	}
}

func TestAttachmentPickerCannotFollowSelection(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.NotFound(w, r) }))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "selected.txt")
	if err := os.WriteFile(path, []byte("picked"), 0600); err != nil {
		t.Fatal(err)
	}
	var picks atomic.Int32
	m.SetFilePicker(func(string, bool) ([]string, error) { picks.Add(1); return []string{path}, nil })
	m.PickAndUploadAttachmentAsync()
	m.showConversation("cnv_other")
	deliver()
	if _, started := m.fileTransfers["cnv_other"]; started || len(m.localStore.OutboxMapForConv("cnv_other")) != 0 {
		t.Fatal("the file picker targeted the newly selected conversation")
	}
	m.Conversations = append(m.Conversations, protocol.ConversationDto{ID: "dmc_personal"})
	m.showConversation("dmc_personal")
	m.PickAndUploadAttachmentAsync()
	m.UploadFilesFromPathsAsync([]string{path})
	if _, started := m.fileTransfers["dmc_personal"]; started || requests.Load() != 0 || picks.Load() != 1 || len(m.pendingMessages()) != 0 {
		t.Fatal("global DM opened the picker or began sending a file")
	}
}

func TestAttachmentInvalidSourceAndUnwritableCache(t *testing.T) {
	m, _ := newChatTestModel(t, "https://chat.example")
	m.ComposerInput.Set("keep this")
	dir := t.TempDir()
	path := filepath.Join(dir, "selected.txt")
	reject := func(p string) {
		t.Helper()
		if _, err := stageAttachment(t.Context(), m.localStore, m.scopeKeyLocked(), m.ActiveConvID, m.SelfUser.ID, p); err == nil {
			t.Fatalf("staged an unavailable file: %s", p)
		}
	}
	reject(dir)
	reject(path)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	reject(path)
	if err := os.Truncate(path, (64<<20)+1); err != nil {
		t.Fatal(err)
	}
	reject(path)
	if err := os.WriteFile(path, []byte("selected"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.cacheDir, "scopes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	reject(path)
	if len(m.localStore.OutboxMapForConv("cnv_eng")) != 0 || m.ComposerInput.Peek() != "keep this" {
		t.Fatal("failed staging queued a send or lost the draft")
	}
}

func TestAttachmentOutboxRetriesOriginalFileAndReusesUpload(t *testing.T) {
	const content = "original attachment"
	var uploads, posts atomic.Int32
	ids := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/attachments/upload":
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != content || r.URL.Query().Get("scope_id") != "cnv_eng" || r.URL.Query().Get("file_name") != "release.txt" {
				t.Errorf("unexpected upload: %q, %v", data, err)
			}
			if uploads.Add(1) == 1 {
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.AttachmentDto{ID: "att_release", UploaderID: "usr_ada", SizeBytes: int64(len(data)), ScopeKind: protocol.AttachmentScopeKindConversation, ScopeID: "cnv_eng", FileName: "release.txt"})
		case "/api/v1/conversations/cnv_eng/messages":
			var req protocol.MessageDto
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				http.Error(w, "bad body", 400)
				return
			}
			a := MessageAttachments(req)
			if req.ClientMsgID == "" || req.BodyText != "release.txt" || len(a) != 1 || a[0].ID != "att_release" || a[0].Name != "release.txt" || !strings.HasPrefix(a[0].Mime, "text/plain") {
				t.Errorf("unexpected attachment: %+v", req)
			}
			ids <- req.ClientMsgID
			if posts.Add(1) == 1 {
				http.Error(w, "timeout", http.StatusGatewayTimeout)
				return
			}
			req.ID, req.SenderID, req.Seq = "accepted", "usr_ada", 1
			_ = json.NewEncoder(w).Encode(req)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.localStore.SaveConversations(m.Conversations)
	m.ComposerInput.Set("unsent note")
	m.saveDraft()
	name := filepath.Join(t.TempDir(), "release.txt")
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	m.UploadFilesFromPathsAsync([]string{name})
	deliver() // staged
	deliver() // upload unavailable
	if len(m.pendingMessages()) != 1 || m.ComposerInput.Peek() != "unsent note" || posts.Load() != 0 {
		t.Fatal("lost draft or posted text without its file")
	}
	original := m.pendingMessages()[0]
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	reopen := func() {
		t.Helper()
		m.resetWorkspace()
		m.hydrateWorkspace()
		if !m.showConversation("cnv_eng") || m.ComposerInput.Peek() != "unsent note" {
			t.Fatal("draft or group lost after restart")
		}
	}
	reopen()
	m.RetryOutboxMessageAsync(original.ID)
	m.RetryOutboxMessageAsync(original.ID)
	deliver()
	pending, ok := m.OutboxStatusFor(original.ID)
	if !ok || pending.Status != core.OutboxFailed || pending.Attachment.ID != "att_release" || posts.Load() != 1 {
		t.Fatalf("no durable upload receipt after POST failure: %+v", pending)
	}
	reopen()
	m.RetryOutboxMessageAsync(original.ID)
	deliver()
	if len(m.Messages) != 1 || m.Messages[0].ID != "accepted" || len(MessageAttachments(m.Messages[0])) != 1 || uploads.Load() != 2 || posts.Load() != 2 || len(ids) != 2 || <-ids != original.ClientMsgID || <-ids != original.ClientMsgID {
		t.Fatalf("retry lost identity or reuploaded: uploads=%d posts=%d messages=%+v", uploads.Load(), posts.Load(), m.Messages)
	}
}

func TestAttachmentUploadCannotPostAfterMembershipEnds(t *testing.T) {
	for _, action := range []string{"deleted", "left", "hidden", "rejoined", "reactivated", "expired"} {
		t.Run(action, func(t *testing.T) {
			purge := action == "deleted" || action == "left"
			started, release := make(chan struct{}), make(chan struct{})
			var attempts atomic.Int32
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/attachments/upload" {
					posts.Add(1)
					http.NotFound(w, r)
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				if attempts.Add(1) != 1 {
					http.Error(w, "new attempt unavailable", http.StatusServiceUnavailable)
					return
				}
				close(started)
				<-release
				_ = json.NewEncoder(w).Encode(protocol.AttachmentDto{ID: "att_late", UploaderID: "usr_ada", SizeBytes: 4, ScopeKind: protocol.AttachmentScopeKindConversation, ScopeID: "cnv_eng"})
			}))
			defer srv.Close()
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			m, deliver := newChatTestModel(t, srv.URL)
			name := filepath.Join(t.TempDir(), "staged.txt")
			if err := os.WriteFile(name, []byte("data"), 0600); err != nil {
				t.Fatal(err)
			}
			m.UploadFilesFromPathsAsync([]string{name})
			deliver()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("upload never started")
			}
			if len(m.pendingMessages()) != 1 {
				t.Fatal("missing staged item")
			}
			localID := m.pendingMessages()[0].ID
			group := *m.ActiveConversation()
			m.showConversation("cnv_other")
			if action == "expired" {
				m.setChannelReadOnly(true)
			} else if action == "reactivated" {
				m.localStore.SaveConversations(m.Conversations)
				m.resetWorkspace()
				m.hydrateWorkspace()
				m.showConversation("cnv_other")
			} else {
				m.removeConversation(group.ID, action == "deleted", purge)
				if action == "rejoined" {
					m.Conversations = append(m.Conversations, group)
				}
			}
			before, exists := m.localStore.FindOutbox(group.ID, localID)
			if exists == purge || (exists && (before.Status != core.OutboxFailed || before.Attachment.ID != "")) {
				t.Fatalf("unusable send after membership change: %+v", before)
			}
			if action == "rejoined" {
				m.showConversation(group.ID)
				m.RetryOutboxMessageAsync(localID)
			}
			unblock()
			deliver()
			item, found := m.localStore.FindOutbox("cnv_eng", localID)
			if action == "rejoined" {
				deliver()
				item, found = m.localStore.FindOutbox(group.ID, localID)
				if posts.Load() != 0 || !found || item.Status != core.OutboxFailed || !strings.Contains(item.Error, "new attempt unavailable") || item.Attachment.ID != "" || attempts.Load() != 2 {
					t.Fatalf("old upload replaced the retry: %+v", item)
				}
				return
			}
			if posts.Load() != 0 || item != before || found == purge || (found && item.Status != core.OutboxFailed) || len(m.Messages) != 0 {
				t.Fatalf("late upload escaped its membership: posts=%d found=%t item=%+v", posts.Load(), found, item)
			}
		})
	}
}

func TestFailedReplyReappearsInThreadWithOriginalIdentity(t *testing.T) {
	root := protocol.MessageDto{ID: "msg_root", ConversationID: "cnv_eng", Seq: 1, SenderID: "Ben", BodyText: "Review"}
	var attempts atomic.Int32
	ids := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/conversations/cnv_eng/threads/msg_root":
			_ = json.NewEncoder(w).Encode(protocol.ThreadResponse{RootMessage: root})
		case "/api/v1/conversations/cnv_eng/messages":
			var req map[string]string
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req["thread_root_id"] != root.ID || req["reply_to_id"] != root.ID || req["body_text"] != "reviewed" {
				t.Errorf("wrong reply: %s %+v", r.Method, req)
			}
			ids <- req["client_msg_id"]
			if attempts.Add(1) == 1 {
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"message": protocol.MessageDto{ID: "accepted", Seq: 2, BodyText: "reviewed"}})
		default:
			t.Errorf("unexpected route %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.Authenticated = true
	m.Conversations[0].Title = "Engineering"
	m.localStore.SaveConversations(m.Conversations)
	m.OpenThreadAsync(root)
	deliver()
	m.ThreadReplyInput.Set("reviewed")
	m.saveThreadDraft()
	m.SendThreadReplyAsync()
	if m.ThreadReplyInput.Peek() != "" || len(m.pendingMessages()) != 1 {
		t.Fatal("pending reply not visible before the server responded")
	}
	m.ThreadReplyInput.Set("next idea")
	deliver()
	m.resetWorkspace()
	m.hydrateWorkspace()
	m.bumpLocked()
	tt := ui.NewTester(m.Render, 390, 760)
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)
	if !tt.HasText("待重试 · reviewed") {
		t.Fatal("cannot discover the unsent reply after reopening the workspace")
	}
	if !m.showConversation(root.ConversationID) {
		t.Fatal("missing conversation")
	}
	m.OpenThreadAsync(root)
	deliver()
	tt.Advance(time.Second)
	if !tt.HasText("回复未确认") || m.ThreadReplyInput.Peek() != "next idea" || len(m.ThreadReplies) != 0 {
		t.Fatal("reply missing, counted as delivered or in the wrong draft")
	}
	localID := m.pendingMessages()[0].ID
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	m.RetryOutboxMessageAsync(localID)
	m.DiscardOutboxMessage(localID)
	if item, ok := m.OutboxStatusFor(localID); !ok || item.Status != core.OutboxSending {
		t.Fatal("second click removed an in-flight reply")
	}
	deliver()
	tt.Advance(time.Second)
	if attempts.Load() != 2 || len(ids) != 2 {
		t.Fatalf("unexpected sends: %d", attempts.Load())
	}
	first, second := <-ids, <-ids
	if c := m.conversation(root.ConversationID); c.LastSeq != 2 || c.ReadSeq != 0 {
		t.Fatalf("retry skipped an unread root: %+v", c)
	}
	if first == "" || first != second || len(m.pendingMessages()) != 0 || len(m.ThreadReplies) != 1 || m.ThreadReplies[0].ID != "accepted" || m.ThreadReplyInput.Peek() != "next idea" || tt.HasText("回复未确认") {
		t.Fatalf("retry lost its identity, duplicated a reply or clobbered new text: %q %q %+v", first, second, m.ThreadReplies)
	}
}

func TestOutboxWrongSenderThenPushBeforeTimeout(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			_ = json.NewEncoder(w).Encode(protocol.MessageDto{ID: "foreign", SenderID: "other", Seq: 1})
			return
		}
		http.Error(w, "timeout", http.StatusGatewayTimeout)
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.ComposerInput.Set("preserve me")
	m.SendMessageAsync()
	deliver()
	if len(m.Messages) != 1 || m.localStore.FailedOutboxPreviews()["cnv_eng"] != "preserve me" {
		t.Fatalf("foreign receipt replaced the original: %+v", m.Messages)
	}
	local := m.Messages[0]
	m.RetryOutboxMessageAsync(local.ID)
	if m.conversation(local.ConversationID).ReadSeq != 0 || !m.showConversation("cnv_other") {
		t.Fatal("pending retry moved the read cursor or prevented navigation")
	}
	m.upsertMessageLocked(protocol.MessageDto{ID: "real", ConversationID: local.ConversationID, SenderID: local.SenderID, ClientMsgID: local.ClientMsgID, Seq: 1, BodyText: local.BodyText})
	deliver()
	if len(m.Messages) != 0 || m.conversation("cnv_other").ReadSeq != 0 || m.conversation(local.ConversationID).ReadSeq != 1 {
		t.Fatalf("background confirmation changed the wrong room: %+v", m.Conversations)
	}
	m.showConversation(local.ConversationID)
	if len(m.Messages) != 1 || m.Messages[0].ID != "real" || len(m.localStore.FailedOutboxPreviews()) != 0 || m.ErrorMessage != "" {
		t.Fatalf("late failure undid the push: %+v, %s", m.Messages, m.ErrorMessage)
	}
}

func TestOutboxReceiptWhileGroupHidden(t *testing.T) {
	for _, action := range []string{"archived", "deleted", "rejoined"} {
		t.Run(action, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/conversations/cnv_eng/messages" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				_ = json.NewEncoder(w).Encode(protocol.MessageDto{ID: "accepted", Seq: 1, BodyText: "sent"})
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			group := *m.ActiveConversation()
			m.ComposerInput.Set("sent")
			m.SendMessageAsync()
			local := m.pendingMessages()[0]
			m.showConversation("cnv_other")
			m.removeConversation(group.ID, action == "deleted", action != "archived")
			if action == "rejoined" {
				m.Conversations = append(m.Conversations, group)
			}
			deliver()
			if m.ActiveConvID != "cnv_other" || len(m.Messages) != 0 || (m.conversation(group.ID) != nil) != (action == "rejoined") {
				t.Fatal("receipt changed visible conversations")
			}
			if _, ok := m.localStore.FindOutbox(group.ID, local.ID); ok {
				t.Fatal("accepted message is still sending")
			}
			if action == "archived" {
				m.localStore.MergeMessages(group.ID, []protocol.MessageDto{{ConversationID: group.ID, ID: "newer", Seq: 120}}, true)
			}
			cold := core.NewLocalStore(m.cacheDir).SwitchScope(m.scopeKeyLocked())
			history := cold.MessagesByConv[group.ID]
			if len(cold.Outbox) != 0 || (action == "archived" && (len(history) != 1 || history[0].ID != "newer")) || (action != "archived" && len(history) != 0) {
				t.Fatal("late receipt resurrected content or left a retry after restart")
			}
		})
	}
}

func TestReplyPageConfirmsOnlyMatchingPendingSend(t *testing.T) {
	root := protocol.MessageDto{ID: "root", ConversationID: "cnv_eng", Seq: 1}
	var page protocol.ThreadResponse
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	item, err := m.localStore.QueueDraft(core.ThreadDraftKey(root.ConversationID, root.ID), core.OutboxItem{ConvID: root.ConversationID, SenderID: m.SelfUser.ID, ThreadRootID: root.ID, ReplyToID: root.ID, Body: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	m.Messages = m.localStore.GetMessages(item.ConvID)
	msg := protocol.MessageDto{ID: "peer", ConversationID: item.ConvID, SenderID: "other", ClientMsgID: item.ClientMsgID, Seq: 2, ThreadRootID: &root.ID}
	agent := msg
	agent.ID, agent.SenderID, agent.SenderKind, agent.Seq = "agent", item.SenderID, protocol.MessageSenderKindAgent, 3
	page = protocol.ThreadResponse{RootMessage: root, Replies: []protocol.MessageDto{msg, agent}}
	m.OpenThreadAsync(root)
	deliver()
	if len(m.pendingMessages()) != 1 {
		t.Fatal("a peer or agent consumed our send")
	}
	msg.ID, msg.SenderID, msg.Seq = "mine", item.SenderID, 4
	page.Replies = append(page.Replies, msg)
	m.OpenThreadAsync(root)
	deliver()
	if len(m.pendingMessages()) != 0 || len(m.Messages) != 1 || m.Messages[0].ID != msg.ID {
		t.Fatal("reply page did not confirm our send")
	}
	m.upsertMessageLocked(msg)
	if len(m.pendingMessages()) != 0 || len(m.ThreadReplies) != 3 || m.ThreadReplies[1].ID != agent.ID || len(m.Messages) != 1 || m.Messages[0].ID != msg.ID {
		t.Fatalf("thread and chat disagree about the receipt: %+v %+v", m.Messages, m.ThreadReplies)
	}
}

func TestUnwritableOutboxDoesNotSendOrClearQuote(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends.Add(1); http.Error(w, "unexpected send", 500) }))
	defer srv.Close()
	m, _ := newChatTestModel(t, srv.URL)
	if err := os.WriteFile(filepath.Join(m.cacheDir, "scopes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	m.BeginReply(protocol.MessageDto{ID: "quoted", ConversationID: m.ActiveConvID})
	m.ComposerInput.Set("keep this")
	if err := m.SendMessageSync(t.Context()); err == nil || sends.Load() != 0 || m.ReplyToMessage == nil || m.ComposerInput.Peek() != "keep this" || len(m.Messages) != 0 {
		t.Fatalf("untracked send or lost draft after disk failure: %v", err)
	}
}
