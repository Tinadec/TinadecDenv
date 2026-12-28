package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/rtc"
)

func doSelfhostJSON(t *testing.T, method, url, bearer string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func signSelfhostTestLicense(t *testing.T, priv ed25519.PrivateKey, chnID, instPubHex string, expiresAt int64) json.RawMessage {
	t.Helper()
	payloadMap := map[string]any{
		"channel_id":          chnID,
		"instance_pubkey_hex": instPubHex,
		"plan_tier":           "pro_expanded",
		"max_members":         50,
		"max_worker_devices":  10,
		"relay_enabled":       true,
		"allow_local_auth":    true,
		"grace_days":          30,
		"issued_at":           int64(1795762800000),
		"expires_at":          expiresAt,
	}
	canonical, err := protocol.CanonicalJSON(payloadMap)
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, canonical)
	envBytes, err := json.Marshal(map[string]any{
		"payload":       payloadMap,
		"signature_b64": base64.StdEncoding.EncodeToString(sig),
		"key_id":        "official_license_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return envBytes
}

func TestSelfhostBinary_DefaultM3Wiring_No501_And_SFU(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	licPub, licPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("DENV_TURN_URLS", "turn:selfhost-turn.local:3478?transport=udp")
	t.Setenv("DENV_RTC_LOOPBACK_ONLY", "1")
	t.Setenv("DENV_TURN_SHARED_SECRET", "selfhost_turn_secret")

	srv, st, err := NewSelfhostServer(ctx, SelfhostConfig{
		ListenAddr:       "127.0.0.1:0",
		DataDir:          t.TempDir(),
		LicensePubkeyHex: hex.EncodeToString(licPub),
		IssuerURL:        "http://localhost:8090",
	}, shared.Extensions{})
	if err != nil {
		t.Fatalf("NewSelfhostServer failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("srv.Close failed: %v", err)
		}
	})
	srv.StartBackgroundWorkers(ctx)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	const chnID = "chn_01JSELFHOSTM3INT1"
	rawLic := signSelfhostTestLicense(t, licPriv, chnID, srv.Gate().InstancePubkeyHex(), time.Now().Add(30*24*time.Hour).UnixMilli())
	code, body := doSelfhostJSON(t, http.MethodPost, ts.URL+"/api/v1/setup/activate", "", map[string]any{
		"mode":            "offline_license",
		"channel_id":      chnID,
		"name":            "Selfhost M3 Integration",
		"offline_license": json.RawMessage(rawLic),
	})
	if code != http.StatusOK {
		t.Fatalf("activate failed: %d %s", code, string(body))
	}

	code, body = doSelfhostJSON(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", map[string]any{
		"handle": "owner_sh_m3", "email": "owner@sh.local", "password": "Password123!", "display_name": "Owner SH",
	})
	if code != http.StatusCreated {
		t.Fatalf("register owner failed: %d %s", code, string(body))
	}
	var ownerAuth protocol.AuthResponse
	_ = json.Unmarshal(body, &ownerAuth)
	tok := ownerAuth.AccessToken

	// 1. None of the M3 prefixes may return 501 not_implemented
	for _, ep := range []struct{ m, p string }{
		{http.MethodPost, "/api/v1/rtc/rooms"},
		{http.MethodGet, "/api/v1/rtc/turn-credentials"},
		{http.MethodPost, "/api/v1/notify/webpush/subscribe"},
		{http.MethodPut, "/api/v1/settings/email"},
		{http.MethodPost, "/api/v1/webhooks/email/inbound"},
		{http.MethodPost, "/api/v1/scm/connections"},
		{http.MethodPost, "/api/v1/webhooks/scm/github/scm_none"},
		{http.MethodGet, "/api/v1/connectors"},
		{http.MethodPost, "/api/v1/connectors/slack"},
		{http.MethodGet, "/api/v1/webhooks/connectors/wecom/con_none"},
		{http.MethodPost, "/api/v1/webhooks/connectors/slack/con_none"},
	} {
		c, b := doSelfhostJSON(t, ep.m, ts.URL+ep.p, tok, map[string]any{})
		if c == http.StatusNotImplemented || strings.Contains(string(b), `"not_implemented"`) {
			t.Fatalf("SelfHost M3 route %s %s returned 501: %d %s", ep.m, ep.p, c, string(b))
		}
	}

	// 2. TURN credentials & RTC room + live WS SFU sfu_join -> offer via Hub.SendRtcSignal
	code, body = doSelfhostJSON(t, http.MethodGet, ts.URL+"/api/v1/rtc/turn-credentials", tok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"turn:selfhost-turn.local:3478?transport=udp"`) {
		t.Fatalf("turn-credentials failed: %d %s", code, string(body))
	}

	code, body = doSelfhostJSON(t, http.MethodGet, ts.URL+"/api/v1/conversations", tok, nil)
	if code != http.StatusOK {
		t.Fatal(code)
	}
	var convs protocol.ConversationsListResponse
	_ = json.Unmarshal(body, &convs)
	convID := convs.Items[0].ID

	code, body = doSelfhostJSON(t, http.MethodPost, ts.URL+"/api/v1/rtc/rooms", tok, map[string]any{"conversation_id": convID, "media_kind": "audio_screen"})
	if code != http.StatusOK {
		t.Fatalf("POST /rtc/rooms failed: %d %s", code, string(body))
	}
	var room protocol.RtcRoomResponse
	_ = json.Unmarshal(body, &room)

	wsCtx, wsCancel := context.WithTimeout(ctx, 5*time.Second)
	defer wsCancel()
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "/ws/v1?channel_id=" + chnID
	wsConn, _, err := websocket.Dial(wsCtx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "done")

	helloRaw, _ := protocol.EncodeJSONFrame(protocol.WireChannelCtrl, protocol.WireFrameKindJSONEvent, 1, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token:         tok,
		ClientKind:    protocol.ClientKindMygoDesktop,
		DeviceID:      "dev_sh_sfu_1",
		DeviceRole:    protocol.DeviceRoleViewer,
		Subscriptions: []protocol.ConversationSyncCursor{},
	}, false)
	if err := wsConn.Write(wsCtx, websocket.MessageBinary, helloRaw); err != nil {
		t.Fatal(err)
	}
	if _, _, err := wsConn.Read(wsCtx); err != nil {
		t.Fatal(err)
	}

	sfuRaw, _ := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 2, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindSFUJoin, SessionRef: "sh_sfu_sess", RoomID: &room.RoomID,
	}, true)
	if err := wsConn.Write(wsCtx, websocket.MessageBinary, sfuRaw); err != nil {
		t.Fatal(err)
	}
	for {
		_, raw, err := wsConn.Read(wsCtx)
		if err != nil {
			t.Fatalf("WS read sfu_join failed: %v", err)
		}
		f, err := protocol.DecodeFrame(raw)
		if err != nil {
			t.Fatal(err)
		}
		if f.FrameType == protocol.WireFrameKindACK && f.ReqID == 2 {
			if f.HasFlag(protocol.WireFlagError) {
				t.Fatalf("sfu_join returned error ACK")
			}
			break
		}
	}

	peerAPI := webrtc.NewAPI(webrtc.WithSettingEngine(rtc.LoopbackSettingEngine()))
	pc, err := peerAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	offerRaw, _ := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 3, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "sh_sfu_sess", RoomID: &room.RoomID, SDP: &offer.SDP,
	}, true)
	if err := wsConn.Write(wsCtx, websocket.MessageBinary, offerRaw); err != nil {
		t.Fatal(err)
	}
	var gotAck, gotAnswer bool
	for !gotAck || !gotAnswer {
		_, raw, err := wsConn.Read(wsCtx)
		if err != nil {
			t.Fatalf("WS read failed (ack=%v answer=%v): %v", gotAck, gotAnswer, err)
		}
		f, err := protocol.DecodeFrame(raw)
		if err != nil {
			t.Fatal(err)
		}
		env, err := protocol.DecodeEnvelope(f.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if f.FrameType == protocol.WireFrameKindACK && f.ReqID == 3 && !f.HasFlag(protocol.WireFlagError) {
			gotAck = true
		}
		if f.FrameType == protocol.WireFrameKindJSONEvent && env.Op == protocol.WireOpRTCSignal {
			var p protocol.RtcSignalPayload
			_ = protocol.DecodeEnvelopeData(env, &p)
			if p.Kind == protocol.RtcSignalKindAnswer && p.SDP != nil && strings.Contains(*p.SDP, "v=0") {
				gotAnswer = true
			}
		}
	}

	// 3. Connectors upsert + redacted GET
	code, body = doSelfhostJSON(t, http.MethodPost, ts.URL+"/api/v1/connectors/telegram", tok, map[string]any{
		"conversation_id":     convID,
		"external_channel_id": "-10012345",
		"sync_mode":           "inbound_only",
		"enabled":             false,
		"credentials": map[string]string{
			"bot_token":      "12345:tg_secret_token",
			"webhook_secret": "tg_wh_sec",
		},
	})
	if code != http.StatusOK {
		t.Fatalf("upsert telegram connector failed: %d %s", code, string(body))
	}
	code, body = doSelfhostJSON(t, http.MethodGet, ts.URL+"/api/v1/connectors", tok, nil)
	if code != http.StatusOK || strings.Contains(string(body), "12345:tg_secret_token") || strings.Contains(string(body), "tg_wh_sec") {
		t.Fatalf("GET /connectors failed or leaked secret: %d %s", code, string(body))
	}
}
