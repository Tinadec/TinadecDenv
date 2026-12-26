package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
)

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
