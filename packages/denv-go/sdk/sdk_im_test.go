package sdk

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"tinadec.dev/denv/go-sdk/protocol"
)

func TestBinaryWireCodecAndZstdDecompression(t *testing.T) {
	// 1. Standard JSON frame roundtrip
	raw, err := EncodeWireJSONFrame(
		protocol.WireChannelIM,
		protocol.WireFrameKindJSONEvent,
		42,
		protocol.WireFlagExpectACK,
		protocol.WireOpIMEvent,
		map[string]any{"hello": "world"},
	)
	if err != nil {
		t.Fatalf("EncodeWireJSONFrame: %v", err)
	}
	ev, err := DecodeWireFrame(raw)
	if err != nil {
		t.Fatalf("DecodeWireFrame: %v", err)
	}
	if ev.ChannelID != protocol.WireChannelIM || ev.ReqID != 42 || ev.Op != protocol.WireOpIMEvent {
		t.Fatalf("unexpected decoded wire event: %+v", ev)
	}

	// 2. Zstd-compressed frame decoding (>2KB server push simulation)
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	defer enc.Close()
	bigText := strings.Repeat("TinadecDenv-Realtime-IM-Payload-", 100)
	envBytes, _ := json.Marshal(wireJSONEnvelope{
		Op:   "channel.updated",
		Data: json.RawMessage(`{"note":"` + bigText + `"}`),
	})
	compressed := enc.EncodeAll(envBytes, nil)
	frame := make([]byte, int(protocol.WireProtocolHeaderSize)+len(compressed))
	frame[0] = uint8(protocol.WireProtocolMagic)
	frame[1] = uint8(protocol.WireProtocolVersion)
	frame[2] = protocol.WireChannelSignal
	frame[3] = protocol.WireFrameKindJSONEvent
	binary.BigEndian.PutUint16(frame[4:6], protocol.WireFlagCompressedZstd)
	binary.BigEndian.PutUint16(frame[6:8], 0)
	binary.BigEndian.PutUint32(frame[8:12], 7)
	binary.BigEndian.PutUint32(frame[12:16], uint32(len(compressed)))
	copy(frame[int(protocol.WireProtocolHeaderSize):], compressed)

	decoded, err := DecodeWireFrame(frame)
	if err != nil {
		t.Fatalf("DecodeWireFrame zstd: %v", err)
	}
	if decoded.Op != "channel.updated" || !strings.Contains(string(decoded.Data), bigText) {
		t.Fatalf("unexpected zstd decoded payload: op=%q len=%d", decoded.Op, len(decoded.Data))
	}

	// 3. Ping/Pong control frames
	pingRaw := EncodeWireControlFrame(protocol.WireChannelCtrl, protocol.WireFrameKindPing, 99)
	pingEv, err := DecodeWireFrame(pingRaw)
	if err != nil || pingEv.FrameType != protocol.WireFrameKindPing || pingEv.ReqID != 99 {
		t.Fatalf("unexpected ping decode: ev=%+v err=%v", pingEv, err)
	}
}

func TestSendReceiptMatchesRequestIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, conv, response string
		bad                  bool
	}{
		{"wrapped", "cnv_room", `{"message":{"id":"msg_1","seq":1}}`, false},
		{"other conversation", "cnv_room", `{"id":"msg_1","conversation_id":"cnv_else"}`, true},
		{"other send", "cnv_room", `{"message":{"id":"msg_1","client_msg_id":"else"}}`, true},
		{"other root", "cnv_room", `{"id":"msg_1","thread_root_id":"other"}`, true},
		{"other quote", "cnv_room", `{"id":"msg_1","reply_to_id":"other"}`, true},
		{"dm", "dmc_room", `{"id":"dmm_1","dm_id":"dmc_room","body_json":{"text":"payload"}}`, false},
		{"other dm", "dmc_room", `{"id":"dmm_1","dm_id":"dmc_else","body_json":{"text":"payload"}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.response))
			}))
			defer srv.Close()
			opts := SendMessageOptions{ClientMsgID: "same", ReplyToID: "quote", BodyText: "payload"}
			if !IsGlobalDMID(tc.conv) {
				opts.ThreadRootID = "root"
			}
			msg, err := NewClient(srv.URL).SendMessageWithOptions(t.Context(), tc.conv, opts)
			if tc.bad {
				if err == nil || msg != nil {
					t.Fatalf("accepted unrelated receipt: %+v", msg)
				}
				return
			}
			if err != nil || msg.ConversationID != tc.conv || msg.ClientMsgID != "same" || msg.ReplyToID == nil || *msg.ReplyToID != "quote" ||
				(opts.ThreadRootID != "" && (msg.ThreadRootID == nil || *msg.ThreadRootID != "root")) {
				t.Fatalf("incomplete receipt: %+v, %v", msg, err)
			}
		})
	}
}

func TestMessagePageZeroCursor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/dms/dmc_peer/messages" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("after_seq") {
		case "":
			_, _ = w.Write([]byte(`{"items":[{"id":"last","seq":9}]}`))
		case "0":
			_, _ = w.Write([]byte(`{"items":[{"id":"first","seq":1}],"has_more":true}`))
		default:
			http.Error(w, "unexpected cursor", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL)
	tail, err := c.MessagePage(t.Context(), "dmc_peer", 0, 0, 1)
	if err != nil || len(tail.Items) != 1 || tail.Items[0].ID != "last" {
		t.Fatalf("unexpected latest page: %+v, %v", tail, err)
	}
	first, err := c.MessagePageAfter(t.Context(), "dmc_peer", 0, 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].ID != "first" || !first.HasMore {
		t.Fatalf("unexpected initial forward page: %+v, %v", first, err)
	}
}

func TestClientFullIMOperationsAndDMRouting(t *testing.T) {
	var hitDMPost, hitDMList, hitDMReadAck, hitChannelAvatar atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/conversations/cnv_1/messages":
			// Real server returns top-level MessageDto directly!
			_ = json.NewEncoder(w).Encode(protocol.MessageDto{
				ID:             "msg_101",
				ConversationID: "cnv_1",
				Seq:            5,
				SenderID:       "usr_1",
				BodyText:       "hello channel",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/dms/dmc_1/messages":
			hitDMPost.Store(true)
			// Real server returns DmMessageDto (dm_id + body_json.text)!
			_ = json.NewEncoder(w).Encode(protocol.DmMessageDto{
				ID:       "dmm_1",
				DMID:     "dmc_1",
				Seq:      2,
				SenderID: "usr_1",
				Kind:     protocol.DmMessageKindText,
				BodyJSON: map[string]json.RawMessage{"text": json.RawMessage(`"hello dm"`)},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/dms/dmc_1/messages":
			hitDMList.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []protocol.DmMessageDto{
					{
						ID:       "dmm_1",
						DMID:     "dmc_1",
						Seq:      2,
						SenderID: "usr_1",
						Kind:     protocol.DmMessageKindText,
						BodyJSON: map[string]json.RawMessage{"text": json.RawMessage(`"hello dm"`)},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/dms":
			_ = json.NewEncoder(w).Encode(protocol.DmListResponse{
				Items: []protocol.DmConversationDto{
					{
						ID:      "dmc_1",
						Kind:    protocol.DmKindDirect,
						LastSeq: 2,
						Members: []protocol.DmMemberDto{
							{UserID: "usr_1", ReadSeq: 1},
							{UserID: "usr_2", User: &protocol.UserSummaryDto{ID: "usr_2", Handle: "bob", DisplayName: "Bob Dev"}},
						},
						LastMessage: &protocol.DmMessageDto{
							ID:       "dmm_1",
							DMID:     "dmc_1",
							BodyJSON: map[string]json.RawMessage{"text": json.RawMessage(`"hello dm"`)},
						},
					},
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/conversations/cnv_1":
			_ = json.NewEncoder(w).Encode(protocol.ConversationDto{
				ID:        "cnv_1",
				ChannelID: "chn_1",
				Title:     "Renamed Group",
				Kind:      protocol.ConversationKindGroup,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/conversations/cnv_1/avatar":
			av := "/api/v1/media/avatars/conv123456789012"
			_ = json.NewEncoder(w).Encode(ConversationAvatarUploadResponse{AvatarURL: av, Conversation: &protocol.ConversationDto{
				ID: "cnv_1", ChannelID: "chn_1", Kind: protocol.ConversationKindGroup, AvatarURL: &av,
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/exec/approvals/apr_1/decision":
			_ = json.NewEncoder(w).Encode(map[string]any{"approval_id": "apr_1", "decision": "approved"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/inbox":
			_ = json.NewEncoder(w).Encode(InboxResponse{
				UnreadCount: 1,
				Items: []InboxItem{
					{ItemID: "inb_1", Category: "mentions", ConversationID: "cnv_1", Title: "@你", Preview: "请看 PR"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/inbox/read":
			_ = json.NewEncoder(w).Encode(map[string]any{"marked_count": 1, "unread_count": 0})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/dms/dmc_1/read-ack":
			hitDMReadAck.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"dm_id": "dmc_1", "read_seq": 2})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/conversations/cnv_1/messages/msg_101":
			_ = json.NewEncoder(w).Encode(protocol.MessageDto{
				ID:             "msg_101",
				ConversationID: "cnv_1",
				Seq:            5,
				BodyText:       "edited body",
				PayloadJSON:    map[string]json.RawMessage{"edited_at": json.RawMessage(`123456`)},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/conversations/cnv_1/messages/msg_101":
			_ = json.NewEncoder(w).Encode(protocol.MessageDto{
				ID:             "msg_101",
				ConversationID: "cnv_1",
				Seq:            5,
				BodyText:       "",
				PayloadJSON:    map[string]json.RawMessage{"recalled": json.RawMessage(`true`)},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/messages/msg_101/reactions":
			_ = json.NewEncoder(w).Encode(protocol.ReactionToggleDto{
				MessageID: "msg_101", UserID: "usr_1", Emoji: "👍", Added: true, Counts: map[string]int32{"👍": 1},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/messages/msg_101/pin":
			_ = json.NewEncoder(w).Encode(protocol.MessageDto{
				ID:             "msg_101",
				ConversationID: "cnv_1",
				PayloadJSON:    map[string]json.RawMessage{"pinned": json.RawMessage(`true`)},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/search":
			_ = json.NewEncoder(w).Encode(protocol.SearchResponse{
				Messages: []protocol.MessageDto{{ID: "msg_101", ConversationID: "cnv_1", BodyText: "hello channel"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channel/avatar":
			hitChannelAvatar.Store(true)
			av := "/api/v1/media/avatars/abc1234567890123"
			_ = json.NewEncoder(w).Encode(ChannelAvatarUploadResponse{
				AvatarURL: av,
				Channel:   &protocol.ChannelDto{ID: "chn_1", Name: "HQ", AvatarURL: &av},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.SetAuth("tok_1", "ref_1", "chn_1")
	ctx := context.Background()

	// Channel send (top-level MessageDto!)
	msg, err := c.SendMessage(ctx, "cnv_1", "hello channel")
	if err != nil || msg.ID != "msg_101" || msg.Seq != 5 {
		t.Fatalf("SendMessage cnv_1 failed: msg=%+v err=%v", msg, err)
	}

	// Global DM routing (dmc_* canonical prefix!) + real DmMessageDto & DmConversationDto decoding
	dmMsg, err := c.SendMessage(ctx, "dmc_1", "hello dm")
	if err != nil || dmMsg.ID != "dmm_1" || dmMsg.BodyText != "hello dm" || dmMsg.ConversationID != "dmc_1" || !hitDMPost.Load() {
		t.Fatalf("SendMessage dmc_1 failed: msg=%+v err=%v hit=%v", dmMsg, err, hitDMPost.Load())
	}
	dmMsgs, err := c.ListMessages(ctx, "dmc_1", 20)
	if err != nil || len(dmMsgs) != 1 || dmMsgs[0].BodyText != "hello dm" || !hitDMList.Load() {
		t.Fatalf("ListMessages dmc_1 failed: msgs=%+v err=%v hit=%v", dmMsgs, err, hitDMList.Load())
	}
	dms, err := c.ListGlobalDMs(ctx, "usr_1")
	if err != nil || len(dms) != 1 || dms[0].ID != "dmc_1" || dms[0].Title != "Bob Dev" || dms[0].ReadSeq != 1 || dms[0].LastPreviewText == nil || *dms[0].LastPreviewText != "hello dm" {
		t.Fatalf("ListGlobalDMs failed: dms=%+v err=%v", dms, err)
	}
	if saved, err := c.MarkReadAck(ctx, "dmc_1", 999); err != nil || !hitDMReadAck.Load() || saved != 2 {
		t.Fatalf("MarkReadAck dmc_1 failed: saved=%d err=%v hit=%v", saved, err, hitDMReadAck.Load())
	}
	if grpAv, err := c.UploadConversationAvatar(ctx, "cnv_1", []byte{0x89, 0x50, 0x4E, 0x47}, "image/png"); err != nil || grpAv.AvatarURL == "" {
		t.Fatalf("UploadConversationAvatar failed: %+v %v", grpAv, err)
	}
	if err := c.DecideApproval(ctx, "apr_1", protocol.ApprovalDecisionValueApproved, "LGTM"); err != nil {
		t.Fatalf("DecideApproval failed: %v", err)
	}
	newTitle := "Renamed Group"
	if patched, err := c.PatchConversation(ctx, "cnv_1", ConversationPatch{Title: &newTitle}); err != nil || patched.Title != "Renamed Group" {
		t.Fatalf("PatchConversation failed: %+v %v", patched, err)
	}
	if inbox, err := c.ListInbox(ctx, "all", false, 20, ""); err != nil || inbox.UnreadCount != 1 || len(inbox.Items) != 1 {
		t.Fatalf("ListInbox failed: %+v %v", inbox, err)
	}
	if _, err := c.MarkInboxRead(ctx, nil, true); err != nil {
		t.Fatalf("MarkInboxRead failed: %v", err)
	}

	// Edit, Reaction, Pin, Recall, Search, Channel Avatar
	if edited, err := c.EditMessage(ctx, "cnv_1", "msg_101", "edited body"); err != nil || edited.BodyText != "edited body" {
		t.Fatalf("EditMessage failed: %+v %v", edited, err)
	}
	if reacted, err := c.ToggleReaction(ctx, "msg_101", "👍"); err != nil || !reacted.Added || reacted.MessageID != "msg_101" || reacted.Counts["👍"] != 1 {
		t.Fatalf("ToggleReaction failed: %+v %v", reacted, err)
	}
	if pinned, err := c.PinMessage(ctx, "msg_101"); err != nil || string(pinned.PayloadJSON["pinned"]) != "true" {
		t.Fatalf("PinMessage failed: %+v %v", pinned, err)
	}
	if recalled, err := c.RecallMessage(ctx, "cnv_1", "msg_101"); err != nil || string(recalled.PayloadJSON["recalled"]) != "true" {
		t.Fatalf("RecallMessage failed: %+v %v", recalled, err)
	}
	if searchRes, err := c.SearchMessages(ctx, "hello", "", 10); err != nil || len(searchRes.Messages) != 1 {
		t.Fatalf("SearchMessages failed: %+v %v", searchRes, err)
	}
	if avRes, err := c.UploadChannelAvatar(ctx, []byte{0x89, 0x50, 0x4E, 0x47}, "image/png"); err != nil || !hitChannelAvatar.Load() || avRes.AvatarURL == "" {
		t.Fatalf("UploadChannelAvatar failed: %+v %v", avRes, err)
	}
}

func TestWireClientTicketHelloAndRealtimePush(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ws/ticket":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(WSTicketResponse{Ticket: "wst_test_123", ExpiresInSeconds: 30})
		case r.Method == http.MethodGet && r.URL.Path == "/ws/v1":
			if r.URL.Query().Get("ws_ticket") != "wst_test_123" {
				http.Error(w, "bad ticket", http.StatusUnauthorized)
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "done")

			// Read client ctrl.hello binary frame
			mt, raw, err := conn.Read(r.Context())
			if err != nil || mt != websocket.MessageBinary {
				return
			}
			ev, err := DecodeWireFrame(raw)
			if err != nil || ev.Op != protocol.WireOpCtrlHello {
				return
			}
			// Send ctrl.hello_ok
			ackRaw, _ := EncodeWireJSONFrame(protocol.WireChannelCtrl, protocol.WireFrameKindACK, ev.ReqID, protocol.WireFlagNone, protocol.WireOpCtrlHelloOk, map[string]any{"server_time": time.Now().UnixMilli()})
			_ = conn.Write(r.Context(), websocket.MessageBinary, ackRaw)

			// Push a live im.event binary frame
			imRaw, _ := EncodeWireJSONFrame(protocol.WireChannelIM, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpIMEvent, map[string]any{
				"message": protocol.MessageDto{ID: "msg_live_1", ConversationID: "cnv_1", Seq: 10, BodyText: "realtime push works"},
			})
			_ = conn.Write(r.Context(), websocket.MessageBinary, imRaw)

			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.SetAuth("tok_live", "ref_live", "chn_1")

	connectedCh := make(chan bool, 4)
	eventCh := make(chan WireEvent, 4)
	wire := NewWireClient(
		c,
		func(ev WireEvent) { eventCh <- ev },
		func(ok bool) {
			if ok {
				connectedCh <- true
			}
		},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wire.Start(ctx)
	defer wire.Stop()

	select {
	case <-connectedCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for WireClient ctrl.hello_ok connected status")
	}

	gotIM := false
	for !gotIM {
		select {
		case ev := <-eventCh:
			if ev.Op == protocol.WireOpIMEvent && strings.Contains(string(ev.Data), "msg_live_1") {
				gotIM = true
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for live im.event over binary /ws/v1")
		}
	}
}
