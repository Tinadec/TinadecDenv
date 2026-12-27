package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
	"tinadec.dev/denv/go-sdk/testutil"
)

// Deliver each network completion on the test thread, so navigation can happen
// before the response is applied without sleeping or racing the model.
func newChatTestModel(t *testing.T, serverURL string) (*AppModel, func()) {
	t.Helper()
	posted := make(chan func(), 2)
	m := NewAppModel(Options{
		StatePath: "memory", CacheDir: testutil.CacheDir(t), OfficialURL: serverURL,
		PostToUI: func(fn func()) { posted <- fn },
	})
	t.Cleanup(m.Close)
	m.SelfUser = &protocol.UserDto{ID: "usr_ada"}
	m.hydrateWorkspace()
	m.Conversations = []protocol.ConversationDto{{ID: "cnv_eng"}, {ID: "cnv_other"}}
	m.showConversation("cnv_eng")
	return m, func() {
		t.Helper()
		select {
		case fn := <-posted:
			fn()
		case <-time.After(3 * time.Second):
			t.Fatal("missing chat response")
		}
	}
}

func TestReadCursorFollowsOnlyOurConsecutiveReceipts(t *testing.T) {
	m, _ := newChatTestModel(t, "https://chat.example")
	m.contextView = messageContext{target: "history"}
	wire := func(op, body string) {
		m.handleWireEvent(sdk.WireEvent{Op: op, Data: json.RawMessage(body)})
	}
	send := func(id string, seq int64, sender string) {
		wire(protocol.WireOpIMEvent, fmt.Sprintf(`{"conversation_id":"cnv_eng","message":{"conversation_id":"cnv_eng","id":%q,"seq":%d,"sender_kind":"user","sender_id":%q,"body_text":%q}}`, id, seq, sender, id))
	}
	send("two", 2, "usr_ada")
	if c := m.conversation("cnv_eng"); c.ReadSeq != 0 || c.LastSeq != 2 {
		t.Fatalf("skipped a missing sequence: %+v", c)
	}
	send("one", 1, "usr_ada")
	if c := m.conversation("cnv_eng"); c.ReadSeq != 2 || c.LastPreviewText == nil || *c.LastPreviewText != "two" {
		t.Fatalf("late receipt lost a confirmed send or rolled back preview: %+v", c)
	}
	send("three", 3, "peer")
	send("four", 4, "usr_ada")
	m.conversation("cnv_eng").MentionUnread = 1
	wire(protocol.WireOpIMReadACK, `{"conversation_id":"cnv_eng","user_id":"peer","read_seq":4}`)
	wire(protocol.WireOpIMReadACK, `{"conversation_id":"cnv_eng","read_seq":4}`)
	if c := m.conversation("cnv_eng"); c.ReadSeq != 2 || c.MentionUnread != 1 || len(m.queuedReads) != 0 {
		t.Fatalf("history, own send or foreign acknowledgement consumed the mention: %+v", c)
	}
	wire(protocol.WireOpReadACKSync, `{"conversation_id":"cnv_eng","last_read_seq":3}`)
	wire(protocol.WireOpIMReadACK, `{"conversation_id":"cnv_eng","user_id":"usr_ada","read_seq":1}`)
	if c := m.conversation("cnv_eng"); c.ReadSeq != 4 || c.MentionUnread != 0 || !m.contextView.historical() {
		t.Fatalf("cross-device acknowledgement did not close the gap: %+v", c)
	}
	m.Conversations = append(m.Conversations, protocol.ConversationDto{ID: "dmc_personal", LastSeq: 3})
	wire(protocol.WireOpIMReadACK, `{"conversation_id":"dmc_personal","user_id":"usr_ada","scope":"dm","read_seq":2}`)
	if c := m.conversation("dmc_personal"); c.ReadSeq != 2 || m.ActiveConvID != "cnv_eng" {
		t.Fatalf("DM acknowledgement went to the open conversation: %+v", c)
	}
}

func openTestDM(t *testing.T, url string, read int64) (*AppModel, func()) {
	t.Helper()
	m, deliver := newChatTestModel(t, url)
	m.Authenticated = true
	m.Conversations = append(m.Conversations, protocol.ConversationDto{ID: "dmc_peer", Title: "Meadow", LastSeq: read, ReadSeq: read})
	m.showConversation("dmc_peer")
	m.bumpLocked()
	return m, deliver
}

func pushTestDM(m *AppModel, seq int64) {
	body := fmt.Sprintf(`{"conversation_id":"dmc_peer","message":{"id":"dm_%d","conversation_id":"dmc_peer","seq":%d,"sender_id":"peer","body_text":"live %d"}}`, seq, seq, seq)
	m.handleWireEvent(sdk.WireEvent{Op: protocol.WireOpIMEvent, Data: json.RawMessage(body)})
}

func TestDMGapRetryAndLiveTail(t *testing.T) {
	for _, width := range []int{1220, 360} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			requests := make(chan string, 8)
			retry := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/dms/dmc_peer/messages":
					after := r.URL.Query().Get("after_seq")
					requests <- "page " + after
					lo, hi := 1, 100
					switch after {
					case "0":
					case "100":
						select {
						case <-retry:
							lo, hi = 101, 102
						default:
							http.Error(w, "offline", http.StatusServiceUnavailable)
							return
						}
					default:
						t.Errorf("unexpected page: %s", r.URL)
						return
					}
					page := protocol.DmMessagesPageResponse{HasMore: hi == 100}
					for n := lo; n <= hi; n++ {
						page.Items = append(page.Items, protocol.DmMessageDto{ID: fmt.Sprintf("dm_%d", n), DMID: "dmc_peer", Seq: int64(n), SenderID: "peer", BodyJSON: map[string]json.RawMessage{"text": json.RawMessage(`"from server"`)}})
					}
					_ = json.NewEncoder(w).Encode(page)
				case "/api/v1/dms/dmc_peer/read-ack":
					var body struct {
						Seq int64 `json:"read_seq"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					requests <- fmt.Sprint("read ", body.Seq)
					fmt.Fprintf(w, `{"dm_id":"dmc_peer","read_seq":%d}`, body.Seq)
				default:
					t.Errorf("unexpected request: %s", r.URL)
				}
			}))
			t.Cleanup(srv.Close)
			m, deliver := openTestDM(t, srv.URL, 0)
			screen, click := groupUI(t, m, width)
			m.ComposerInput.Set("keep draft")
			pushTestDM(m, 103)
			pushTestDM(m, 104)
			deliver()
			deliver()
			screen.Advance(time.Second)
			if !screen.HasText("私信同步失败") || m.ActiveConversation().ReadSeq != 0 || len(m.queuedReads) != 0 {
				t.Fatalf("incomplete page was acknowledged or not retryable: %v", screen.Texts())
			}
			close(retry)
			click("重试同步")
			pushTestDM(m, 105)
			if len(m.queuedReads) != 0 {
				t.Fatal("newer live message crossed the missing page")
			}
			deliver()
			deliver()
			screen.Advance(time.Second)
			if screen.HasText("私信同步失败") || !screen.HasText("live 105") || m.ActiveConversation().ReadSeq != 105 || m.ComposerInput.Peek() != "keep draft" {
				t.Fatalf("wrong restored chat: read=%d draft=%q", m.ActiveConversation().ReadSeq, m.ComposerInput.Peek())
			}
			if len(m.Messages) != 105 {
				t.Fatalf("message count=%d", len(m.Messages))
			}
			for i := range m.Messages {
				if m.Messages[i].Seq != int64(i+1) || m.Messages[i].ID != fmt.Sprintf("dm_%d", i+1) {
					t.Fatalf("missing or duplicate message at %d: %+v", i, m.Messages[i])
				}
			}
			for _, want := range []string{"page 0", "page 100", "page 100", "read 105"} {
				select {
				case got := <-requests:
					if got != want {
						t.Fatalf("got %s, want %s", got, want)
					}
				default:
					t.Fatalf("missing %s", want)
				}
			}
		})
	}
}

func TestDMGapInvalidPageAndManualRead(t *testing.T) {
	for name, body := range map[string]string{
		"empty":   `{"items":[],"has_more":true}`,
		"gap":     `{"items":[{"id":"bad","seq":7}]}`,
		"foreign": `{"items":[{"id":"bad","seq":6,"dm_id":"dmc_other"}]}`,
		"channel": `{"items":[{"id":"bad","seq":6,"channel_id":"chn_elsewhere"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/dms/dmc_peer/messages":
					if r.URL.Query().Get("after_seq") != "5" {
						t.Errorf("wrong resume point: %s", r.URL)
					}
					fmt.Fprint(w, body)
				case "/api/v1/dms/dmc_peer/read-ack":
					fmt.Fprint(w, `{"dm_id":"dmc_peer","read_seq":8}`)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			m, deliver := openTestDM(t, srv.URL, 5)
			pushTestDM(m, 8)
			deliver()
			if !m.dm.failed || m.MessageByID("bad") != nil || len(m.queuedReads) != 0 || m.ActiveConversation().ReadSeq != 5 {
				t.Fatal("invalid page changed the conversation or acknowledged a missing message")
			}
			m.markConversationRead("dmc_peer")
			deliver()
			if m.ActiveConversation().ReadSeq != 8 {
				t.Fatal("explicit mark as read was blocked by the gap")
			}
		})
	}
}

func TestDMGapLatePage(t *testing.T) {
	for _, destination := range []string{"another chat", "history", "covered", "different device"} {
		t.Run(destination, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/dms/dmc_peer/messages" {
					t.Errorf("unexpected request: %s", r.URL)
					return
				}
				if r.URL.Query().Get("before_seq") == "3" {
					fmt.Fprint(w, `{"items":[{"id":"older","seq":2,"body_text":"earlier"}]}`)
					return
				}
				fmt.Fprint(w, `{"items":[{"id":"first","seq":1},{"id":"second","seq":2}]}`)
			}))
			t.Cleanup(srv.Close)
			m, deliver := openTestDM(t, srv.URL, 0)
			pushTestDM(m, 3)
			switch destination {
			case "another chat":
				m.showConversation("cnv_other")
			case "history":
				m.loadHistory(false)
			case "covered":
				m.QuickSwitcherOpen.Set(true)
			case "different device":
				m.advanceRead("dmc_peer", 3)
			}
			deliver()
			if destination == "history" {
				deliver()
				if !m.contextView.historical() || m.visibleMessages()[0].ID != "older" {
					t.Fatal("late page replaced the selected history")
				}
			}
			if len(m.queuedReads) != 0 || (destination != "different device" && m.conversation("dmc_peer").ReadSeq != 0) {
				t.Fatal("late page acknowledged a hidden chat")
			}
			if destination == "another chat" || destination == "history" {
				if m.MessageByID("first") != nil || m.dm.failed {
					t.Fatal("retired page changed the active timeline")
				}
			} else if m.MessageByID("first") == nil || m.MessageByID("second") == nil {
				t.Fatal("missing messages were skipped")
			}
		})
	}
}

func TestDMGapBeyondCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/dms/dmc_peer/read-ack" {
			var ack protocol.ImReadAckPayload
			if json.NewDecoder(r.Body).Decode(&ack) != nil || ack.ReadSeq != 505 {
				t.Errorf("premature read receipt: %d", ack.ReadSeq)
			}
			fmt.Fprint(w, `{"dm_id":"dmc_peer","read_seq":505}`)
			return
		}
		var after int
		if _, err := fmt.Sscan(r.URL.Query().Get("after_seq"), &after); err != nil || after%100 != 0 || after > 500 {
			t.Errorf("invalid resume point: %s", r.URL)
			return
		}
		page := protocol.DmMessagesPageResponse{HasMore: after < 500}
		for i := after + 1; i <= min(after+100, 504); i++ {
			page.Items = append(page.Items, protocol.DmMessageDto{ID: fmt.Sprintf("dm_%d", i), DMID: "dmc_peer", Seq: int64(i), SenderID: "peer"})
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	m, deliver := openTestDM(t, srv.URL, 0)
	pushTestDM(m, 505)
	for range 7 {
		deliver()
	}
	if m.ActiveConversation().ReadSeq != 505 || m.MessageByID("dm_504") == nil || m.MessageByID("dm_505") == nil {
		t.Fatal("eviction interrupted forward recovery or lost the live tail")
	}
}

func TestDMGapSendReceiptAndOverlay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/dms/dmc_peer/read-ack":
			fmt.Fprint(w, `{"dm_id":"dmc_peer","read_seq":3}`)
		case r.Method == http.MethodPost:
			fmt.Fprint(w, `{"id":"sent","seq":3,"body_text":"reply"}`)
		case r.URL.Query().Get("after_seq") == "1":
			fmt.Fprint(w, `{"items":[{"id":"missing","seq":2,"sender_id":"peer","body_text":"unread"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, deliver := openTestDM(t, srv.URL, 1)
	screen, click := groupUI(t, m, 1220)
	m.ComposerInput.Set("reply")
	if err := m.SendMessageSync(t.Context()); err != nil {
		t.Fatal(err)
	}
	deliver()
	if m.ActiveConversation().ReadSeq != 1 || len(m.queuedReads) != 0 {
		t.Fatal("send receipt advanced over missing peer message")
	}
	click("当前会话选项")
	deliver()
	screen.Advance(time.Second)
	if m.MessageByID("missing") == nil || m.ActiveConversation().ReadSeq != 1 || len(m.queuedReads) != 0 {
		t.Fatal("covered DM was dropped or marked read")
	}
	click("完成")
	deliver()
	if m.ActiveConversation().ReadSeq != 3 || !screen.HasText("unread") || !screen.HasText("reply") {
		t.Fatal("return to DM did not acknowledge the visible timeline")
	}
}

func TestReturningToBottomAcknowledgesOnlyRenderedTail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Seq int64 `json:"read_seq"`
		}
		if r.URL.Path != "/api/v1/conversations/cnv_eng/read-ack" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Seq != 26 {
			t.Errorf("acknowledged unseen sidebar snapshot: %s seq=%d", r.URL, body.Seq)
		}
		fmt.Fprint(w, `{"conversation_id":"cnv_eng","read_seq":25}`)
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.Authenticated = true
	for i := int64(1); i <= 25; i++ {
		m.Messages = append(m.Messages, protocol.MessageDto{ID: fmt.Sprint(i), ConversationID: "cnv_eng", SenderID: "peer", Seq: i, BodyText: "scroll back through earlier messages"})
	}
	m.localStore.MergeMessages("cnv_eng", m.Messages, false)
	c := m.conversation("cnv_eng")
	c.LastSeq, c.ReadSeq = 25, 24
	m.bumpLocked()
	tt := ui.NewTester(m.Render, 1220, 760)
	defer tt.Close()
	tt.Frame()
	tt.Advance(time.Second)
	m.chatScroll.ScrollTo(0, 0)
	tt.Advance(300 * time.Millisecond)
	m.handleWireEvent(sdk.WireEvent{Op: protocol.WireOpIMEvent, Data: json.RawMessage(`{"conversation_id":"cnv_eng","message":{"id":"incoming","conversation_id":"cnv_eng","sender_id":"peer","seq":26,"body_text":"new"}}`)})
	tt.Advance(300 * time.Millisecond)
	if m.readable("cnv_eng") || len(m.queuedReads) != 0 || m.conversation("cnv_eng").LastSeq != 26 {
		t.Fatal("incoming message dragged a reader to the bottom or was marked prematurely")
	}
	m.conversation("cnv_eng").LastSeq = 27
	m.scrollToEnd()
	tt.Advance(300 * time.Millisecond)
	deliver()
	if got := m.conversation("cnv_eng").ReadSeq; got != 25 {
		t.Fatalf("expected server-confirmed cursor 25, got %d", got)
	}
}
func TestEditCompletionDoesNotReplaceAnotherDraft(t *testing.T) {
	official, selfHost := startMockOfficialAndSelfHost(t)
	defer official.Close()
	defer selfHost.Close()
	m, deliver := newChatTestModel(t, official.URL)
	quote := protocol.MessageDto{ID: "msg_1", ConversationID: "cnv_eng", SenderID: "usr_other"}
	own := protocol.MessageDto{ID: "msg_2", ConversationID: "cnv_eng", SenderID: "usr_ada", BodyText: "original"}
	m.BeginReply(quote)
	m.ComposerInput.Set("unsent reply")
	m.BeginEdit(own)
	m.ComposerInput.Set("first edit")
	// Finish the first HTTP request, but leave its UI callback queued until the
	// second edit starts. The two responses cannot arrive in the opposite order.
	if err := m.SendMessageSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.CancelEdit()
	if m.ComposerInput.Peek() != "unsent reply" || m.ReplyToMessage == nil || m.ReplyToMessage.ID != quote.ID {
		t.Fatal("cancelling the edit lost the original reply")
	}
	m.BeginEdit(own)
	m.ComposerInput.Set("second edit")
	m.SendMessageAsync()
	deliver()
	if !m.SendBusy || m.ComposerInput.Peek() != "second edit" || m.EditingMessage == nil {
		t.Fatal("the first completion unlocked or replaced the second edit")
	}
	deliver()
	if m.SendBusy || m.EditingMessage != nil || m.ComposerInput.Peek() != "unsent reply" || m.ReplyToMessage == nil || m.ReplyToMessage.ID != quote.ID {
		t.Fatal("saving the edit lost the original reply")
	}
	m.BeginEdit(own)
	m.ComposerInput.Set("unfinished edit")
	m.showConversation("cnv_other")
	if m.ComposerInput.Peek() != "" || m.EditingMessage != nil || m.ReplyToMessage != nil {
		t.Fatal("composer state leaked into the other conversation")
	}
	m.showConversation("cnv_eng")
	if m.ComposerInput.Peek() != "unsent reply" || m.EditingMessage != nil || m.ReplyToMessage != nil {
		t.Fatal("conversation switch should restore only the unsent text")
	}
}

func TestInboxReplyBeyondFirstThreadPage(t *testing.T) {
	root := protocol.MessageDto{ID: "msg_root", ConversationID: "cnv_eng", Seq: 1}
	target := protocol.MessageDto{ID: "msg_target", ConversationID: "cnv_eng", ThreadRootID: &root.ID, Seq: 150}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/conversations/cnv_eng/messages":
			if r.URL.Query().Get("around_seq") != "150" {
				t.Error("opening an inbox item fetched the live tail instead of its context")
			}
			_ = json.NewEncoder(w).Encode(protocol.MessagesPageResponse{Items: []protocol.MessageDto{target}})
		case "/api/v1/conversations/cnv_eng/threads/msg_root":
			if cursor := r.URL.Query().Get("after_seq"); cursor != "" {
				if cursor != "2" {
					t.Errorf("skipped intervening replies using cursor %q", cursor)
				}
				middle := protocol.MessageDto{ID: "msg_middle", ConversationID: "cnv_eng", ThreadRootID: &root.ID, Seq: 90}
				_ = json.NewEncoder(w).Encode(protocol.ThreadResponse{RootMessage: root, Replies: []protocol.MessageDto{middle, target}})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.ThreadResponse{
				RootMessage: root, HasMore: true,
				Replies: []protocol.MessageDto{{ID: "msg_old", ConversationID: "cnv_eng", ThreadRootID: &root.ID, Seq: 2}},
			})
		default:
			t.Errorf("unexpected request while viewing history: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	m, deliver := newChatTestModel(t, server.URL)
	m.MobileMode = true
	m.Messages = []protocol.MessageDto{{ID: "msg_latest", ConversationID: "cnv_eng", Seq: 300}}
	item := sdk.InboxItem{ConversationID: root.ConversationID, MessageID: target.ID, MessageSeq: target.Seq}
	m.openInboxItem(item)
	deliver()
	m.showConversation(root.ConversationID)
	deliver()
	if m.ActiveThreadRoot != nil || m.visibleMessages()[0].ID != "msg_latest" {
		t.Fatal("a late thread response reopened history after returning to the live chat")
	}
	m.openInboxItem(item)
	deliver()
	deliver()
	if m.ActiveThreadRoot == nil || len(m.ThreadReplies) != 2 || m.ThreadReplies[1].ID != target.ID {
		t.Fatal("the mobile thread did not contain the selected inbox reply")
	}
	if m.Messages[0].ID != "msg_latest" || m.readable(root.ConversationID) {
		t.Fatal("historical navigation replaced or marked the live tail readable")
	}
	m.ThreadReplyInput.Set("unfinished thread reply")
	m.loadMoreReplies()
	m.showConversation("cnv_other")
	deliver()
	if len(m.ThreadReplies) != 0 || m.ActiveThreadRoot != nil {
		t.Fatal("late replies reopened a closed thread")
	}
	if m.ThreadReplyInput.Peek() != "" || m.ComposerInput.Peek() != "" {
		t.Fatal("thread draft leaked into another conversation")
	}
	m.openInboxItem(item)
	deliver()
	deliver()
	if m.ThreadReplyInput.Peek() != "unfinished thread reply" || m.ComposerInput.Peek() != "" {
		t.Fatal("reopening the same thread lost or misplaced its draft")
	}
	m.upsertMessageLocked(protocol.MessageDto{ID: "pushed", ConversationID: root.ConversationID, ThreadRootID: &root.ID, Seq: 350})
	m.loadMoreReplies()
	deliver()
	if len(m.ThreadReplies) != 4 || m.ThreadReplies[1].ID != "msg_middle" || m.ThreadReplies[2].ID != target.ID || m.ThreadReplies[3].ID != "pushed" || m.threadPage.after != 0 || m.ThreadReplyInput.Peek() != "unfinished thread reply" {
		t.Fatalf("pagination skipped replies, duplicated the selected result, or discarded live updates: %+v", m.ThreadReplies)
	}
}

func TestHistoryReceiptsOnlyAfterTargetAndCursorValidation(t *testing.T) {
	const room = "cnv_eng"
	send := func(id, root string) core.OutboxItem {
		return core.OutboxItem{LocalID: "local_" + id, ClientMsgID: id, ConvID: room, SenderID: "usr_ada", ThreadRootID: root, Body: id, Status: core.OutboxFailed}
	}
	older, around, newer, keep := send("older", "topic"), send("around", ""), send("newer", ""), send("keep", "topic")
	receipt := func(item core.OutboxItem, seq int64) protocol.MessageDto {
		msg := item.ToOptimisticMessage()
		msg.ID, msg.ChannelID, msg.Seq = item.Body, "chn_one", seq
		return msg
	}
	target := protocol.MessageDto{ID: "hit", ConversationID: room, Seq: 10, SenderID: "peer"}
	legacy := receipt(around, 9)
	legacy.SenderKind, legacy.ChannelID = "", ""
	agent, peer, wrongRoot, foreign, wrongRoom := receipt(keep, 3), receipt(keep, 4), receipt(keep, 5), receipt(keep, 6), receipt(keep, 7)
	agent.ID, agent.SenderKind = "agent", protocol.MessageSenderKindAgent
	peer.ID, peer.SenderID = "peer", "someone"
	wrongRoot.ID, wrongRoot.ThreadRootID = "wrong-root", nil
	foreign.ID, foreign.ChannelID = "foreign", "chn_two"
	wrongRoom.ID, wrongRoom.ConversationID = "wrong-room", "cnv_other"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var items []protocol.MessageDto
		switch {
		case r.Method != http.MethodGet || r.URL.Path != "/api/v1/conversations/cnv_eng/messages":
			t.Errorf("unexpected history side effect: %s %s", r.Method, r.URL)
		case q.Get("around_seq") == "10":
			items = []protocol.MessageDto{legacy, target}
		case q.Get("before_seq") == "9":
			items = []protocol.MessageDto{agent, peer, wrongRoot, foreign, wrongRoom, receipt(older, 8), receipt(newer, 11)}
		case q.Get("after_seq") == "10":
			items = []protocol.MessageDto{receipt(keep, 10), receipt(newer, 11)}
		default:
			t.Errorf("unexpected cursor: %s", r.URL)
		}
		_ = json.NewEncoder(w).Encode(protocol.MessagesPageResponse{Items: items, HasMore: true})
	}))
	defer srv.Close()
	m, deliver := groupModel(t, srv.URL)
	m.MobileMode = true
	preview := "live preview"
	c := m.conversation(room)
	c.LastSeq, c.ReadSeq, c.MentionUnread, c.LastPreviewText = 100, 7, 1, &preview
	m.localStore.SaveConversations(m.Conversations)
	m.localStore.MergeMessages(room, []protocol.MessageDto{{ID: "live", ConversationID: room, Seq: 100}}, false)
	for _, item := range []core.OutboxItem{older, around, newer, keep} {
		m.localStore.EnqueueOutbox(item)
	}
	scope := m.scopeKeyLocked()
	m.localStore = core.NewLocalStore(m.cacheDir)
	m.localStore.SwitchScope(scope)
	m.loadConversation(room)
	check := func(want ...core.OutboxItem) {
		t.Helper()
		cold := core.NewLocalStore(m.cacheDir).SwitchScope(scope)
		pending := m.pendingMessages()
		if len(pending) != len(want) || len(cold.Outbox) != len(want) {
			t.Fatalf("pending in memory / after restart: %+v / %+v, want %+v", pending, cold.Outbox, want)
		}
		for i, item := range want {
			if pending[i].ID != item.LocalID || cold.Outbox[i].LocalID != item.LocalID {
				t.Fatalf("wrong pending delivery: %s / %s, want %s", pending[i].ID, cold.Outbox[i].LocalID, item.LocalID)
			}
		}
		if rows := cold.MessagesByConv[room]; len(rows) != 1 || rows[0].ID != "live" || len(m.Messages) != 1+len(want) || m.Messages[0].ID != "live" {
			t.Fatalf("history leaked into live cache: %+v / %+v", rows, m.Messages)
		}
		for _, conv := range []protocol.ConversationDto{*m.conversation(room), cold.Conversations[0]} {
			if conv.ID != room || conv.LastSeq != 100 || conv.ReadSeq != 7 || conv.MentionUnread != 1 || conv.LastPreviewText == nil || *conv.LastPreviewText != preview || len(m.queuedReads) != 0 {
				t.Fatalf("history changed preview or read state: %+v", conv)
			}
		}
	}
	m.locateMessage(room, "missing", 10)
	deliver()
	check(older, around, newer, keep)
	m.locateMessage(room, target.ID, 10)
	m.showConversation(room)
	deliver()
	check(older, around, newer, keep)
	m.locateMessage(room, target.ID, 10)
	deliver()
	check(older, newer, keep)
	m.loadHistory(false)
	deliver()
	check(newer, keep)
	m.loadHistory(true)
	deliver()
	check(keep)
	if got := m.visibleMessages(); len(got) != 7 || got[3].ID != older.Body || got[4].ID != around.Body || got[6].ID != newer.Body {
		t.Fatalf("wrong mobile history window: %+v", got)
	}
}

func TestHistoryWindowFollowsServerCursorWithoutTouchingLiveTail(t *testing.T) {
	messages := func(start, end int64) []protocol.MessageDto {
		var result []protocol.MessageDto
		for i := start; i <= end; i++ {
			result = append(result, protocol.MessageDto{ID: fmt.Sprint("msg_", i), ConversationID: "cnv_eng", Seq: i, BodyText: fmt.Sprint("message ", i)})
		}
		return result
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var page protocol.MessagesPageResponse
		switch {
		case r.URL.Path == "/api/v1/dms/dmc_direct/messages" && q.Get("before_seq") == "2":
			fmt.Fprint(w, `{"items":[{"id":"dmm_1","dm_id":"dmc_direct","seq":1,"body_json":{"text":"private history"}}],"has_more":false}`)
			return
		case r.URL.Path != "/api/v1/conversations/cnv_eng/messages":
			t.Errorf("history caused unrelated request: %s", r.URL)
		case q.Get("before_seq") == "151":
			page.Items = messages(101, 150)
			page.HasMore = true
		case q.Get("before_seq") == "101":
			page.Items = messages(51, 100)
			page.HasMore = true
		case q.Get("after_seq") == "150":
			page.Items = messages(151, 200)
			page.HasMore = true
		default:
			t.Errorf("wrong history boundary: %s", r.URL)
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	m, deliver := newChatTestModel(t, srv.URL)
	m.Messages = m.localStore.MergeMessages("cnv_eng", append(messages(1, 10), messages(151, 250)...), false)
	m.liveStart = 151
	m.ComposerInput.Set("draft in progress")
	m.loadHistory(false)
	m.loadHistory(false)
	stamp := int64(99)
	m.upsertMessageLocked(protocol.MessageDto{ID: "msg_152", ConversationID: "cnv_eng", Seq: 152, RecalledAt: &stamp})
	m.upsertMessageLocked(messages(251, 251)[0])
	deliver()
	if got := m.visibleMessages(); len(got) != 100 || got[0].Seq != 101 || got[51].RecalledAt == nil || got[99].Seq != 200 || m.readable("cnv_eng") {
		t.Fatalf("wrong older window or recall resurrected: first=%v last=%v", got[0], got[len(got)-1])
	}
	m.loadHistory(false)
	deliver()
	if got := m.visibleMessages(); len(got) != 100 || got[0].Seq != 51 || got[99].Seq != 150 {
		t.Fatal("did not advance to bounded older page")
	}
	m.loadHistory(true)
	deliver()
	if got := m.visibleMessages(); len(got) != 100 || got[0].Seq != 101 || got[51].RecalledAt == nil || got[99].Seq != 200 {
		t.Fatal("returning to newer history lost an in-flight recall")
	}
	m.showConversation("cnv_eng")
	if got := m.visibleMessages(); got[len(got)-1].Seq != 251 || m.ComposerInput.Peek() != "draft in progress" || m.conversation("cnv_eng").ReadSeq != 0 {
		t.Fatal("history replaced a push, dropped a draft or advanced the read cursor")
	}
	m.loadHistory(false)
	m.Conversations = append(m.Conversations, protocol.ConversationDto{ID: "dmc_direct"})
	m.showConversation("dmc_direct")
	deliver()
	if m.contextView.historical() || m.contextView.paging {
		t.Fatal("old page crossed conversation boundary")
	}
	m.Messages = []protocol.MessageDto{{ID: "dmm_2", ConversationID: "dmc_direct", Seq: 2}}
	m.loadHistory(false)
	deliver()
	if got := m.visibleMessages(); len(got) != 2 || got[0].BodyText != "private history" || !m.contextView.atStart {
		t.Fatal("private history did not use the DM cursor or body")
	}
}
