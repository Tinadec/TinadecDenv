package shared_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/protocol"
)

func TestCompanionRoutingAcrossHTTPAndWebSocket(t *testing.T) {
	srv, ts, token, channelID, userID := buildTestSelfhostForBlobIM(t, protocol.HostModeSelfhost)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	srv.IM().StartDispatchWorker(ctx)
	conv, err := srv.IM().CreateConversation(ctx, channelID, userID, protocol.CreateConversationRequest{
		Title: "Office", Kind: protocol.ConversationKindGroup,
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge := srv.OfficeBridge()
	code, err := bridge.GeneratePairingCode(ctx, channelID, userID, "test", 60, ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	paired, err := bridge.RedeemPairingCode(ctx, officebridge.PairNodeRequest{Code: code.Code}, ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := websocket.Dial(ctx, paired.WSURL+"?node_id="+paired.NodeID, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + paired.NodeToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer node.CloseNow()
	readNode := func(want string) json.RawMessage {
		t.Helper()
		var frame officebridge.WireEnvelope
		if err := wsjson.Read(ctx, node, &frame); err != nil {
			t.Fatalf("read %s: %v", want, err)
		}
		if frame.Type != want {
			t.Fatalf("expected %s, got %s: %s", want, frame.Type, frame.Payload)
		}
		return frame.Payload
	}
	// The node processes frames in order. A pong marks the end of pending work.
	flushNode := func() {
		t.Helper()
		if err := wsjson.Write(ctx, node, officebridge.WireEnvelope{Type: officebridge.FrameTypePing}); err != nil {
			t.Fatal(err)
		}
		readNode(officebridge.FrameTypePong)
	}
	readNode(officebridge.FrameTypeNodeWelcome)
	if err := wsjson.Write(ctx, node, officebridge.WireEnvelope{
		Type:    officebridge.FrameTypeRosterSync,
		Payload: json.RawMessage(`{"full":true,"companions":[{"companion_id":"cmp_test","name":"Helper","online":true}]}`),
	}); err != nil {
		t.Fatal(err)
	}
	flushNode()

	client, _ := dialWSAndHello(t, ts.URL, token, channelID, "dev_companion", protocol.DeviceRoleViewer)
	sendWS := func(reqID uint32, input protocol.ImSendPayload) protocol.ImSendAckPayload {
		t.Helper()
		raw, err := protocol.EncodeJSONFrame(protocol.WireChannelIM, protocol.WireFrameKindJSONEvent, reqID, protocol.WireFlagExpectACK, protocol.WireOpIMSend, input, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Write(ctx, websocket.MessageBinary, raw); err != nil {
			t.Fatal(err)
		}
		for {
			_, raw, err := client.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			frame, env, err := decodeEnvelopeFrame(raw)
			if err != nil {
				t.Fatal(err)
			}
			if frame.ReqID != reqID {
				continue
			}
			if frame.HasFlag(protocol.WireFlagError) {
				t.Fatalf("im.send failed: %s", env.Data)
			}
			var ack protocol.ImSendAckPayload
			if err := protocol.DecodeEnvelopeData(env, &ack); err != nil {
				t.Fatal(err)
			}
			return ack
		}
	}
	sendHTTP := func(input protocol.ImSendPayload, wantStatus int) protocol.MessageDto {
		t.Helper()
		status, raw, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+input.ConversationID+"/messages", token, nil, input)
		if status != wantStatus {
			t.Fatalf("HTTP %d: %s", status, raw)
		}
		var msg protocol.MessageDto
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	checkDispatch := func(msg protocol.MessageDto, kind, topic string) {
		t.Helper()
		var got officebridge.ChatDispatchPayload
		if err := json.Unmarshal(readNode(officebridge.FrameTypeChatDispatch), &got); err != nil {
			t.Fatal(err)
		}
		if got.MessageID != msg.ID || got.Text != msg.BodyText || got.CompanionID != "cmp_test" ||
			got.SenderUserID != userID || got.SenderName != "Owner" || got.SpaceID != channelID ||
			got.ConversationID != msg.ConversationID || got.ConversationKind != kind || got.TopicID != topic {
			t.Fatalf("unexpected dispatch: %+v", got)
		}
		flushNode()
	}

	root := protocol.ImSendPayload{ConversationID: conv.ID, ClientMsgID: "http-first", Body: "@Helper hello"}
	msg := sendHTTP(root, http.StatusCreated)
	if ack := sendWS(2, root); ack.MessageID != msg.ID || ack.Deduplicated == nil || !*ack.Deduplicated {
		t.Fatalf("expected WS retry to reuse HTTP message: %+v", ack)
	}
	checkDispatch(msg, "group", "")
	if len(msg.Dispatches) != 1 || msg.Dispatches[0].Runtime != "office" {
		t.Fatalf("missing intent: %+v", msg)
	}
	initial := msg.Dispatches[0]
	path := ts.URL + "/api/v1/messages/" + msg.ID + "/dispatches"
	load := func() protocol.AgentDispatchDto {
		t.Helper()
		status, raw, _ := doJSONReq(t, http.MethodGet, path, token, nil, nil)
		var body protocol.AgentDispatchList
		if status != 200 || json.Unmarshal(raw, &body) != nil || len(body.Items) != 1 {
			t.Fatalf("load: %d %s", status, raw)
		}
		return body.Items[0]
	}
	report := func(kind, executionID string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"conversation_id": conv.ID, "dispatch_id": executionID, "companion_id": "cmp_test", "code": "model_failed", "text": "response"})
		if err := wsjson.Write(ctx, node, officebridge.WireEnvelope{Type: kind, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		flushNode()
	}
	report(officebridge.FrameTypeChatError, initial.ExecutionID)
	if d := load(); d.Status != "failed" || d.ErrorCode != "model_failed" {
		t.Fatalf("failure: %+v", d)
	}
	if d := sendHTTP(root, http.StatusOK).Dispatches[0]; d.Status != "failed" || d.ExecutionID != initial.ExecutionID {
		t.Fatalf("replay: %+v", d)
	}
	retryPath := path + "/" + initial.ID + "/retry"
	status, raw, _ := doJSONReq(t, http.MethodPost, retryPath, token, nil, nil)
	if status != 200 {
		t.Fatalf("retry: %d %s", status, raw)
	}
	checkDispatch(msg, "group", "")
	second := load()
	if second.ID != initial.ID || second.ExecutionID == initial.ExecutionID || second.Status != "queued" {
		t.Fatalf("retry: %+v", second)
	}
	report(officebridge.FrameTypeChatComplete, second.ExecutionID)
	if d := load(); d.Status != "completed" {
		t.Fatalf("completion: %+v", d)
	}
	if status, _, _ := doJSONReq(t, http.MethodPost, retryPath, token, nil, nil); status != 409 {
		t.Fatalf("completed retry: %d", status)
	}
	if d := sendHTTP(protocol.ImSendPayload{ConversationID: conv.ID, ClientMsgID: "prefix", Body: "@Helper2"}, http.StatusCreated); len(d.Dispatches) != 0 {
		t.Fatal("prefix match")
	}

	reply := protocol.ImSendPayload{ConversationID: conv.ID, ClientMsgID: "ws-first", ThreadRootID: &msg.ID, Body: "@cmp_test reply"}
	ack := sendWS(3, reply)
	stored := sendHTTP(reply, http.StatusOK)
	if ack.MessageID != stored.ID {
		t.Fatalf("HTTP retry returned %s, expected %s", stored.ID, ack.MessageID)
	}
	checkDispatch(stored, "topic", msg.ID)

	sendWS(4, protocol.ImSendPayload{ConversationID: conv.ID, ClientMsgID: "ordinary", Body: "hello everyone"})
	if _, _, err := srv.IM().SendMessage(ctx, channelID, conv.ID, userID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "internal", BodyText: "notes about @Helper",
	}); err != nil {
		t.Fatal(err)
	}
	flushNode()

	dm, err := srv.IM().CreateConversation(ctx, channelID, userID, protocol.CreateConversationRequest{
		Title: "Helper", Kind: protocol.ConversationKindAgentDM,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.AddCompanionToConversation(ctx, channelID, channelID, dm.ID, "cmp_test"); err != nil {
		t.Fatal(err)
	}
	direct := protocol.ImSendPayload{ConversationID: dm.ID, ClientMsgID: "direct", Body: "hello"}
	sendWS(5, direct)
	checkDispatch(sendHTTP(direct, http.StatusOK), "dm", "")

	dev, err := srv.Perm().RegisterDevice(ctx, channelID, userID, protocol.RegisterWorkerDeviceRequest{DisplayName: "Remote", OSPlatform: "windows"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := srv.Perm().CreateAgent(ctx, channelID, userID, protocol.CreateAgentProfileRequest{
		WorkerDeviceID: dev.ID, CoreAgentSlug: "coder", Handle: "coder", DisplayName: "Coder",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := node.Close(websocket.StatusNormalClosure, "offline"); err != nil {
		t.Fatal(err)
	}
	for {
		list, err := bridge.ListCompanions(ctx, channelID, "", true, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 1 && !list[0].Online {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	mixed := protocol.ImSendPayload{ConversationID: conv.ID, ClientMsgID: "mixed", Body: "@Helper @Coder hello"}
	both := sendHTTP(mixed, http.StatusCreated)
	if len(both.Dispatches) != 2 {
		t.Fatalf("mixed: %+v", both)
	}
	var officeExec, workerExec string
	for {
		result, err := srv.IM().MessageDispatches(ctx, channelID, userID, both.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range result.Items {
			if d.TargetID == worker.ID && d.Status == "queued" {
				workerExec = d.ExecutionID
			}
			if d.TargetID == "cmp_test" && d.Status == "retrying" && d.ErrorCode == "office_node_offline" {
				officeExec = d.ExecutionID
			}
		}
		if workerExec != "" && officeExec != "" {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("mixed dispatch: %+v", result)
		}
		time.Sleep(10 * time.Millisecond)
	}
	node, _, err = websocket.Dial(ctx, paired.WSURL+"?node_id="+paired.NodeID, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + paired.NodeToken}}})
	if err != nil {
		t.Fatal(err)
	}
	defer node.CloseNow()
	readNode(officebridge.FrameTypeNodeWelcome)
	checkDispatch(both, "group", "")
	for _, d := range sendHTTP(mixed, http.StatusOK).Dispatches {
		if d.Status != "queued" || (d.Runtime == "worker" && d.ExecutionID != workerExec) || (d.Runtime == "office" && d.ExecutionID != officeExec) {
			t.Fatalf("reconnect: %+v", d)
		}
	}
	flushNode()
}
