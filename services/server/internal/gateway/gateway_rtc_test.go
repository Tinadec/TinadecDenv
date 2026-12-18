package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type customProblemErr struct {
	status int
	code   string
	msg    string
	nilDet bool
	emptyR bool
}

func (e *customProblemErr) Error() string { return e.code + ": " + e.msg }

func (e *customProblemErr) ToProblemDetails(requestID string) protocol.ProblemDetails {
	st := int32(e.status)
	rid := requestID
	if e.emptyR {
		rid = ""
	}
	var det map[string]json.RawMessage
	if !e.nilDet {
		det = map[string]json.RawMessage{"extra": json.RawMessage(`"ok"`)}
	}
	return protocol.ProblemDetails{
		Code:      e.code,
		Message:   e.msg,
		Details:   det,
		RequestID: rid,
		Status:    &st,
	}
}

func TestGateway_SendRtcSignal_DeliveryIsolationValidationAndSlowConsumer(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)

	bobTok := fx.joinMember("usr_bob", "bob", protocol.InviteRoleMember, nil)
	carolTok := fx.joinMember("usr_carol", "carol", protocol.InviteRoleMember, nil)

	wsOwner := fx.dialWS()
	wsOwner.hello(fx.ownerToken, "dev_owner_1", protocol.DeviceRoleViewer, nil, 0)

	wsBob1 := fx.dialWS()
	wsBob1.hello(bobTok, "dev_bob_1", protocol.DeviceRoleViewer, nil, 0)

	wsBob2 := fx.dialWS()
	wsBob2.hello(bobTok, "dev_bob_2", protocol.DeviceRoleViewer, nil, 0)

	wsCarol := fx.dialWS()
	wsCarol.hello(carolTok, "dev_carol_1", protocol.DeviceRoleViewer, nil, 0)

	// 1. Empty targets -> 400 validation_error
	err := fx.hub.SendRtcSignal(fx.channelID, "  ", "", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: "sess_bad",
	})
	var ge *gateway.GatewayError
	if !errors.As(err, &ge) || ge.HTTPStatus != http.StatusBadRequest || ge.Code != "validation_error" {
		t.Fatalf("expected 400 validation_error on empty targets, got %v", err)
	}

	// 2. Offline / non-matching target -> ErrNotFound
	err = fx.hub.SendRtcSignal(fx.channelID, "usr_offline", "", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: "sess_off",
	})
	if !errors.Is(err, gateway.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for offline user, got %v", err)
	}

	// 3. Target specific device (usr_bob, dev_bob_2) preserves nil FromUserID/FromDeviceID
	roomID := "room_sfu_1"
	sdp := "v=0\r\n"
	if err := fx.hub.SendRtcSignal(fx.channelID, "usr_bob", "dev_bob_2", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: "sess_1",
		RoomID:     &roomID,
		SDP:        &sdp,
	}); err != nil {
		t.Fatalf("SendRtcSignal specific device failed: %v", err)
	}

	f, env := wsBob2.waitOp(protocol.WireOpRTCSignal, 2*time.Second)
	if f.ChannelID != protocol.WireChannelSignal || f.FrameType != protocol.WireFrameKindJSONEvent {
		t.Fatalf("unexpected frame header: channel=%d type=%d", f.ChannelID, f.FrameType)
	}
	var got protocol.RtcSignalPayload
	if err := protocol.DecodeEnvelopeData(env, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != protocol.RtcSignalKindOffer || got.SessionRef != "sess_1" || got.FromUserID != nil || got.FromDeviceID != nil {
		t.Fatalf("unexpected payload or overwritten From fields: %+v", got)
	}

	// wsBob1 and wsCarol must NOT have received that signal (use PING/PONG barrier so Read never times out)
	assertNoRTCSignal(t, wsBob1, 9101)
	assertNoRTCSignal(t, wsCarol, 9102)

	// 4. Multi-device broadcast when targetDeviceID == "" and explicit FromUserID/FromDeviceID preserved
	fromUID := "usr_owner"
	fromDID := "dev_owner_1"
	if err := fx.hub.SendRtcSignal(fx.channelID, "usr_bob", "", protocol.RtcSignalPayload{
		Kind:         protocol.RtcSignalKindSFUJoin,
		SessionRef:   "sess_join",
		RoomID:       &roomID,
		FromUserID:   &fromUID,
		FromDeviceID: &fromDID,
	}); err != nil {
		t.Fatalf("SendRtcSignal multi-device failed: %v", err)
	}

	for _, c := range []*testWSClient{wsBob1, wsBob2} {
		_, env := c.waitOp(protocol.WireOpRTCSignal, 2*time.Second)
		var p protocol.RtcSignalPayload
		if err := protocol.DecodeEnvelopeData(env, &p); err != nil {
			t.Fatal(err)
		}
		if p.FromUserID == nil || *p.FromUserID != fromUID || p.FromDeviceID == nil || *p.FromDeviceID != fromDID {
			t.Fatalf("FromUserID/FromDeviceID should be preserved, got %+v", p)
		}
	}
	assertNoRTCSignal(t, wsCarol, 9103)

	// 5. Slow-consumer non-blocking check: flood a client that isn't reading
	wsSlow := fx.dialWS()
	wsSlow.hello(carolTok, "dev_carol_slow", protocol.DeviceRoleViewer, nil, 0)
	start := time.Now()
	for i := 0; i < 400; i++ {
		_ = fx.hub.SendRtcSignal(fx.channelID, "usr_carol", "dev_carol_slow", protocol.RtcSignalPayload{
			Kind:       protocol.RtcSignalKindICECandidate,
			SessionRef: "sess_flood",
			RoomID:     &roomID,
		})
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("SendRtcSignal blocked on slow consumer (%v)", elapsed)
	}
	_ = wsOwner
}

func TestGateway_SendRtcSignal_OfficialHubEmptyChannelID(t *testing.T) {
	nowMs := new(atomic.Int64)
	nowMs.Store(time.Now().UnixMilli())

	hubStore := newOfficialHubGatewayTestStore(t)
	signingKey, err := auth.GenerateSigningKey("hub_rtc_send_key")
	if err != nil {
		t.Fatal(err)
	}
	hubAuth, err := auth.NewBuiltInAuthProvider(hubStore, hubStore, hubStore, signingKey, auth.BuiltInConfig{
		Issuer: "https://official.test",
		Clock:  func() time.Time { return time.UnixMilli(nowMs.Load()) },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	aliceResp, err := hubAuth.Register(context.Background(), protocol.RegisterRequest{
		Handle: "alice_hub", Email: "alice@hub.test", Password: "Password123!", DisplayName: "Alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	hubStore.SeedUser(store.UserRecord{
		ID: aliceResp.User.ID, Handle: aliceResp.User.Handle, Email: aliceResp.User.Email, DisplayName: aliceResp.User.DisplayName, State: protocol.UserStateActive,
	})

	officialHub, err := gateway.NewHub(gateway.Config{
		Store:        hubStore,
		AuthProvider: hubAuth,
		AuthTimeout:  2 * time.Second,
		Clock:        nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/v1", officialHub.ServeWS)
	hubSrv := httptest.NewServer(mux)
	t.Cleanup(hubSrv.Close)

	fx := newGatewayFixture(t, 2*time.Second)
	dCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	ws, _, err := websocket.Dial(dCtx, "ws"+strings.TrimPrefix(hubSrv.URL, "http")+"/ws/v1", nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow(); cancel() })

	client := &testWSClient{t: t, ws: ws, ctx: dCtx, cancel: cancel, fx: fx}
	client.hello(aliceResp.AccessToken, "dev_hub_alice", protocol.DeviceRoleViewer, nil, 0)

	if err := officialHub.SendRtcSignal("", aliceResp.User.ID, "dev_hub_alice", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindAnswer,
		SessionRef: "hub_sess_1",
	}); err != nil {
		t.Fatalf("Official Hub SendRtcSignal failed: %v", err)
	}
	_, env := client.waitOp(protocol.WireOpRTCSignal, 2*time.Second)
	var got protocol.RtcSignalPayload
	if err := protocol.DecodeEnvelopeData(env, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != protocol.RtcSignalKindAnswer || got.SessionRef != "hub_sess_1" {
		t.Fatalf("unexpected hub signal payload: %+v", got)
	}
}

func TestGateway_RtcSignalHandler_ProblemErrorACK(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)
	var nextErr atomic.Value
	fx.hub.SetRtcSignalHandler(rtcHandlerFunc(func(_ context.Context, _, _, _ string, _ protocol.RtcSignalPayload) error {
		if v := nextErr.Load(); v != nil {
			return v.(error)
		}
		return nil
	}))

	ws := fx.dialWS()
	ws.hello(fx.ownerToken, "dev_owner_err", protocol.DeviceRoleViewer, nil, 0)
	roomID := "room_missing"

	// 1. 403 rtc_sfu_unsupported (with nil Details and empty RequestID normalized)
	nextErr.Store(&customProblemErr{
		status: http.StatusForbidden,
		code:   "rtc_sfu_unsupported",
		msg:    "SFU requires selfhost mode",
		nilDet: true,
		emptyR: true,
	})
	req1 := ws.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: "sess_err_1",
		RoomID:     &roomID,
	})
	f1, env1 := ws.waitReq(req1, 2*time.Second)
	if !f1.HasFlag(protocol.WireFlagError) || env1.Op != protocol.WireOpCtrlError {
		t.Fatalf("expected error ACK with ctrl.error, got flags=%d op=%s", f1.Flags, env1.Op)
	}
	var pd1 protocol.ProblemDetails
	if err := protocol.DecodeEnvelopeData(env1, &pd1); err != nil {
		t.Fatal(err)
	}
	if pd1.Status == nil || *pd1.Status != http.StatusForbidden || pd1.Code != "rtc_sfu_unsupported" || pd1.RequestID == "" {
		t.Fatalf("unexpected problem details for 403: %+v", pd1)
	}

	// 2. 404 rtc_room_not_found
	nextErr.Store(&customProblemErr{
		status: http.StatusNotFound,
		code:   "rtc_room_not_found",
		msg:    "RTC room not found",
	})
	req2 := ws.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: "sess_err_2",
		RoomID:     &roomID,
	})
	f2, env2 := ws.waitReq(req2, 2*time.Second)
	if !f2.HasFlag(protocol.WireFlagError) || env2.Op != protocol.WireOpCtrlError {
		t.Fatalf("expected error ACK with ctrl.error, got flags=%d op=%s", f2.Flags, env2.Op)
	}
	var pd2 protocol.ProblemDetails
	if err := protocol.DecodeEnvelopeData(env2, &pd2); err != nil {
		t.Fatal(err)
	}
	if pd2.Status == nil || *pd2.Status != http.StatusNotFound || pd2.Code != "rtc_room_not_found" || string(pd2.Details["extra"]) != `"ok"` {
		t.Fatalf("unexpected problem details for 404: %+v", pd2)
	}
}

func assertNoRTCSignal(t *testing.T, c *testWSClient, pingReqID uint32) {
	t.Helper()
	pingRaw, err := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelCtrl,
		FrameType: protocol.WireFrameKindPing,
		ReqID:     pingReqID,
		Payload:   []byte("fence"),
	})
	if err != nil {
		t.Fatal(err)
	}
	c.sendRaw(pingRaw)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f, env, err := c.readFrame(time.Until(deadline))
		if err != nil {
			t.Fatalf("assertNoRTCSignal read error: %v", err)
		}
		if env != nil && env.Op == protocol.WireOpRTCSignal {
			t.Fatalf("unexpected rtc.signal frame received: %s", string(env.Data))
		}
		if f.FrameType == protocol.WireFrameKindPong && f.ReqID == pingReqID {
			return
		}
	}
	t.Fatalf("assertNoRTCSignal timed out waiting for PONG %d", pingReqID)
}
