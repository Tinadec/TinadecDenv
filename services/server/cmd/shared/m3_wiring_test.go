package shared_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/rtc"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func signSelfhostLicense(t *testing.T, priv ed25519.PrivateKey, chnID, instPubHex string, relayEnabled, allowLocal bool, expiresAt int64) json.RawMessage {
	t.Helper()
	payloadMap := map[string]any{
		"channel_id":          chnID,
		"instance_pubkey_hex": instPubHex,
		"plan_tier":           "pro_expanded",
		"max_members":         50,
		"max_worker_devices":  10,
		"relay_enabled":       relayEnabled,
		"allow_local_auth":    allowLocal,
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

func signGitHubHMAC(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func signSlackV0(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("v0:" + ts + ":" + string(body)))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func wecomSignature(token, ts, nonce, enc string) string {
	parts := []string{token, ts, nonce, enc}
	sort.Strings(parts)
	h := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(h[:])
}

func encryptWeComTestPayload(encodingAESKey, corpID string, plain []byte) string {
	key, _ := base64.RawStdEncoding.DecodeString(encodingAESKey)
	var msg bytes.Buffer
	msg.WriteString("0123456789abcdef")
	_ = binary.Write(&msg, binary.BigEndian, uint32(len(plain)))
	msg.Write(plain)
	msg.WriteString(corpID)
	padLen := 32 - msg.Len()%32
	msg.Write(bytes.Repeat([]byte{byte(padLen)}, padLen))

	block, _ := aes.NewCipher(key)
	iv := key[:16]
	out := make([]byte, msg.Len())
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, msg.Bytes())
	return base64.StdEncoding.EncodeToString(out)
}

func TestM3Wiring_Selfhost_FullEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	nowMs := new(atomic.Int64)
	nowMs.Store(time.Now().UnixMilli())

	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "m3_selfhost.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	licPub, licPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: licPub,
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var scmOutbound []string
	var slackOutbound []string

	mockExt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/acme/app/issues"):
			mu.Lock()
			scmOutbound = append(scmOutbound, r.Method+" "+r.URL.Path+" "+string(body))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"state":"closed"}`))
		case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
			mu.Lock()
			slackOutbound = append(slackOutbound, string(body))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"ts":"1730000001.0002"}`))
		case strings.HasSuffix(r.URL.Path, "/users.info"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"user":{"id":"U_SL_1","real_name":"Slack Alice","profile":{"display_name":"SlackAlice"}}}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(mockExt.Close)

	exts := shared.NewM3Extensions(shared.WithM3Config(shared.M3Config{
		DisableDefaultSTUN: true,
		IncludeLoopback:    true,
		LoopbackOnly:       true,
		TURNURLs:           []string{"turn:turn.local:3478?transport=udp"},
		TURNSharedSecret:   "turn_shared_secret_test",
		MentionEmailDelay:  20 * time.Millisecond,
		ApprovalEmailDelay: 20 * time.Millisecond,
		SlackAPIBaseURL:    mockExt.URL,
		WeComAPIBaseURL:    mockExt.URL,
	}))

	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName: "denv-selfhost-m3",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8090",
		DataDir:     tmpDir,
		ServeWebUI:  false,
		Clock:       nowMs.Load,
		Extensions:  exts,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.StartBackgroundWorkers(ctx)
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("srv.Close failed: %v", err)
		}
		if err := srv.Close(); err != nil {
			t.Errorf("idempotent srv.Close failed: %v", err)
		}
	})

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Activate with relay_enabled=false first so we verify 403 turn_not_entitled, then unlock relay_enabled=true.
	chnID := "chn_01JM3SELFHOST0001"
	licNoRelay := signSelfhostLicense(t, licPriv, chnID, gate.InstancePubkeyHex(), false, true, nowMs.Load()+30*86400_000)
	code, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/activate", "", nil, map[string]any{
		"mode":            "offline_license",
		"channel_id":      chnID,
		"name":            "M3 Full Channel",
		"offline_license": json.RawMessage(licNoRelay),
	})
	if code != http.StatusOK {
		t.Fatalf("activate failed: %d %s", code, string(body))
	}

	// Register Owner (Alice) + Member (Bob)
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
		"handle": "alice_m3", "email": "alice@m3.local", "password": "Password123!", "display_name": "Alice M3",
	})
	if code != http.StatusCreated {
		t.Fatalf("register alice failed: %d %s", code, string(body))
	}
	var aliceAuth protocol.AuthResponse
	_ = json.Unmarshal(body, &aliceAuth)
	aliceTok := aliceAuth.AccessToken

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/invites", aliceTok, nil, map[string]any{
		"base_role": "member",
	})
	if code != http.StatusCreated {
		t.Fatalf("create invite failed: %d %s", code, string(body))
	}
	var inv protocol.InviteResponse
	_ = json.Unmarshal(body, &inv)

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
		"handle": "bob_m3", "email": "bob@m3.local", "password": "Password123!", "display_name": "Bob M3",
	})
	if code != http.StatusCreated {
		t.Fatalf("register bob failed: %d %s", code, string(body))
	}
	var bobAuth protocol.AuthResponse
	_ = json.Unmarshal(body, &bobAuth)
	bobTok := bobAuth.AccessToken

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/join", bobTok, nil, map[string]any{
		"invite_code": inv.InviteCode,
	})
	if code != http.StatusCreated {
		t.Fatalf("bob join failed: %d %s", code, string(body))
	}

	// List default conversation
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", aliceTok, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list convs failed: %d %s", code, string(body))
	}
	var convList protocol.ConversationsListResponse
	_ = json.Unmarshal(body, &convList)
	if len(convList.Items) == 0 {
		t.Fatal("expected default conversation")
	}
	convID := convList.Items[0].ID

	// 1. Verify NO M3 prefix returns 501 not_implemented
	m3Probes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/rtc/rooms"},
		{http.MethodGet, "/api/v1/rtc/turn-credentials"},
		{http.MethodPost, "/api/v1/notify/webpush/subscribe"},
		{http.MethodPut, "/api/v1/settings/email"},
		{http.MethodPost, "/api/v1/webhooks/email/inbound"},
		{http.MethodPost, "/api/v1/scm/connections"},
		{http.MethodPost, "/api/v1/webhooks/scm/github/scm_missing"},
		{http.MethodGet, "/api/v1/connectors"},
		{http.MethodPost, "/api/v1/connectors/slack"},
		{http.MethodGet, "/api/v1/webhooks/connectors/wecom/con_missing"},
		{http.MethodPost, "/api/v1/webhooks/connectors/slack/con_missing"},
	}
	for _, probe := range m3Probes {
		c, b, _ := doJSONReq(t, probe.method, ts.URL+probe.path, aliceTok, nil, map[string]any{})
		if c == http.StatusNotImplemented || strings.Contains(string(b), `"not_implemented"`) {
			t.Fatalf("M3 route %s %s unexpectedly returned 501 not_implemented: %d %s", probe.method, probe.path, c, string(b))
		}
	}

	// 2. RTC: turn-credentials 403 -> unlock relay -> 200; create room -> 200; WS SFU sfu_join -> offer via Hub.SendRtcSignal!
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/rtc/turn-credentials", aliceTok, nil, nil)
	if code != http.StatusForbidden || !strings.Contains(string(body), `"turn_not_entitled"`) {
		t.Fatalf("expected 403 turn_not_entitled, got %d %s", code, string(body))
	}

	licWithRelay := signSelfhostLicense(t, licPriv, chnID, gate.InstancePubkeyHex(), true, true, nowMs.Load()+30*86400_000)
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/license", aliceTok, nil, map[string]any{
		"offline_license": json.RawMessage(licWithRelay),
	})
	if code != http.StatusOK {
		t.Fatalf("import relay license failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/rtc/turn-credentials", aliceTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"turn:turn.local:3478?transport=udp"`) {
		t.Fatalf("expected 200 TURN credentials, got %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/rtc/rooms", aliceTok, nil, map[string]any{
		"conversation_id": convID,
		"media_kind":      "audio_screen",
	})
	if code != http.StatusOK {
		t.Fatalf("POST /rtc/rooms failed: %d %s", code, string(body))
	}
	var roomResp protocol.RtcRoomResponse
	_ = json.Unmarshal(body, &roomResp)
	if roomResp.RoomID == "" {
		t.Fatalf("expected non-empty room_id: %s", string(body))
	}

	wsAlice, _ := dialWSAndHello(t, ts.URL, aliceTok, chnID, "dev_alice_sfu", protocol.DeviceRoleViewer)
	sfuJoinRaw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 42, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: "sfu_sess_1",
		RoomID:     &roomResp.RoomID,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	wsCtx, wsCancel := context.WithTimeout(ctx, 8*time.Second)
	defer wsCancel()
	if err := wsAlice.Write(wsCtx, websocket.MessageBinary, sfuJoinRaw); err != nil {
		t.Fatal(err)
	}
	for {
		_, msg, err := wsAlice.Read(wsCtx)
		if err != nil {
			t.Fatalf("WS read during SFU join failed: %v", err)
		}
		f, env, err := decodeEnvelopeFrame(msg)
		if err != nil {
			t.Fatal(err)
		}
		if f.FrameType == protocol.WireFrameKindACK && f.ReqID == 42 {
			if f.HasFlag(protocol.WireFlagError) {
				t.Fatalf("sfu_join returned error ACK: %s", string(env.Data))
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
	offerRaw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 43, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: "sfu_sess_1",
		RoomID:     &roomResp.RoomID,
		SDP:        &offer.SDP,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := wsAlice.Write(wsCtx, websocket.MessageBinary, offerRaw); err != nil {
		t.Fatal(err)
	}
	var gotOfferAck, gotSFUAnswer bool
	for !gotOfferAck || !gotSFUAnswer {
		_, msg, err := wsAlice.Read(wsCtx)
		if err != nil {
			t.Fatalf("WS read during SFU offer/answer failed (ack=%v answer=%v): %v", gotOfferAck, gotSFUAnswer, err)
		}
		f, env, err := decodeEnvelopeFrame(msg)
		if err != nil {
			t.Fatal(err)
		}
		if f.FrameType == protocol.WireFrameKindACK && f.ReqID == 43 {
			if f.HasFlag(protocol.WireFlagError) {
				t.Fatalf("sfu offer returned error ACK: %s", string(env.Data))
			}
			gotOfferAck = true
		}
		if f.FrameType == protocol.WireFrameKindJSONEvent && env.Op == protocol.WireOpRTCSignal {
			var sig protocol.RtcSignalPayload
			if err := protocol.DecodeEnvelopeData(env, &sig); err != nil {
				t.Fatal(err)
			}
			if sig.Kind == protocol.RtcSignalKindAnswer && sig.SDP != nil && strings.Contains(*sig.SDP, "v=0") {
				gotSFUAnswer = true
			}
		}
	}

	// 3. Notify: webpush subscribe + email settings + inbound webhook reply + approval block
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/notify/webpush/subscribe", bobTok, nil, map[string]any{
		"endpoint": "https://push.example.invalid/sub/1",
		"keys": map[string]any{
			"p256dh": base64.RawURLEncoding.EncodeToString(make([]byte, 65)),
			"auth":   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		},
		"user_agent": "M3Test/1.0",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"subscribed":true`) {
		t.Fatalf("webpush subscribe failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/settings/email", aliceTok, nil, map[string]any{
		"enabled":                true,
		"smtp_host":              "127.0.0.1",
		"smtp_port":              2525,
		"smtp_username":          "bot@m3.local",
		"smtp_password":          "pw",
		"from_address":           "bot@m3.local",
		"inbound_mode":           "webhook",
		"inbound_webhook_secret": "email_hook_sec_1",
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /settings/email failed: %d %s", code, string(body))
	}

	// Post a base IM message so email reply threads under it
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", aliceTok, nil, map[string]any{
		"client_msg_id": "m3_base_msg_1",
		"kind":          "text",
		"body_text":     "Hello @bob_m3 please review",
	})
	if code != http.StatusCreated {
		t.Fatalf("post IM message failed: %d %s", code, string(body))
	}
	var baseMsg protocol.MessageDto
	_ = json.Unmarshal(body, &baseMsg)

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/webhooks/email/inbound", "", map[string]string{
		"X-Webhook-Secret": "email_hook_sec_1",
	}, map[string]any{
		"channel_id":  chnID,
		"from":        "bob@m3.local",
		"to":          "reply@m3.local",
		"in_reply_to": fmt.Sprintf("<denv.%s.%s@m3.local>", convID, baseMsg.ID),
		"message_id":  "<bob_reply_1@mail.local>",
		"text":        "Email reply body\n\nOn Mon, Alice wrote:\n> old text",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"posted":true`) {
		t.Fatalf("email inbound webhook failed: %d %s", code, string(body))
	}

	// Approval decision via email MUST be blocked with 403
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/webhooks/email/inbound", "", map[string]string{
		"X-Webhook-Secret": "email_hook_sec_1",
	}, map[string]any{
		"channel_id":  chnID,
		"from":        "bob@m3.local",
		"to":          "reply@m3.local",
		"in_reply_to": fmt.Sprintf("<denv.%s.apr_01JBLOCKEMAIL01@m3.local>", convID),
		"message_id":  "<bob_apr_1@mail.local>",
		"text":        "APPROVED",
	})
	if code != http.StatusForbidden || !strings.Contains(string(body), `"email_approval_blocked"`) {
		t.Fatalf("expected 403 email_approval_blocked, got %d %s", code, string(body))
	}

	// 4. SCM: create connection, inbound GitHub webhook -> creates work item, outbound WorkHooks -> hits mockExt
	ghSecret := "gh_m3_secret"
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/scm/connections", aliceTok, nil, map[string]any{
		"provider":       "github",
		"base_url":       mockExt.URL,
		"repo_full_name": "acme/app",
		"access_token":   "ghp_secret_m3",
		"webhook_secret": ghSecret,
		"sync_issues":    true,
		"sync_prs":       true,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /scm/connections failed: %d %s", code, string(body))
	}
	var scmResp protocol.CreateScmConnectionResponse
	_ = json.Unmarshal(body, &scmResp)

	ghPayload := []byte(`{"action":"opened","issue":{"number":42,"title":"Fix M3 wiring","body":"From GitHub","state":"open","html_url":"https://github.com/acme/app/issues/42"}}`)
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/webhooks/scm/github/"+scmResp.Connection.ID, "", map[string]string{
		"X-GitHub-Event":      "issues",
		"X-Hub-Signature-256": signGitHubHMAC(ghSecret, ghPayload),
	}, ghPayload)
	if code != http.StatusOK {
		t.Fatalf("SCM webhook failed: %d %s", code, string(body))
	}
	var scmWhResp protocol.ScmWebhookResponse
	_ = json.Unmarshal(body, &scmWhResp)
	if !scmWhResp.Accepted || scmWhResp.ProcessedEvents == 0 {
		t.Fatalf("expected SCM webhook to process issue event, got %s", string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/work/views/query", aliceTok, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /work/views/query failed: %d %s", code, string(body))
	}
	var wv protocol.WorkViewsQueryResponse
	_ = json.Unmarshal(body, &wv)
	var createdWorkItemID string
	for _, it := range wv.Items {
		if strings.Contains(it.Title, "Fix M3 wiring") {
			createdWorkItemID = it.ID
			break
		}
	}
	if createdWorkItemID == "" || len(wv.SCMLinks) == 0 {
		t.Fatalf("expected work item & scm link from SCM webhook, got items=%d links=%d", len(wv.Items), len(wv.SCMLinks))
	}

	// Patch work item to done -> outbound WorkHooks.OnWorkItemChanged -> PATCH /repos/acme/app/issues/42
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/work/items/"+createdWorkItemID, aliceTok, nil, map[string]any{
		"status": "done",
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH /work/items failed: %d %s", code, string(body))
	}
	mu.Lock()
	scmCalls := append([]string(nil), scmOutbound...)
	mu.Unlock()
	if len(scmCalls) == 0 || !strings.Contains(scmCalls[0], "PATCH /repos/acme/app/issues/42") {
		t.Fatalf("expected outbound SCM PATCH to mock server, got %v", scmCalls)
	}

	// 5. Connectors: Slack upsert, redacted GET, inbound webhook ([Slack] identity + echo suppression), outbound Denv->Slack, WeCom GET echostr, OneBot Reverse WS
	slackSignSec := "sl_m3_sign_secret"
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/connectors/slack", aliceTok, nil, map[string]any{
		"conversation_id":     convID,
		"external_channel_id": "C_M3_1",
		"sync_mode":           "bidirectional",
		"enabled":             true,
		"credentials": map[string]string{
			"signing_secret": slackSignSec,
			"bot_token":      "xoxb-super-secret",
		},
	})
	if code != http.StatusOK {
		t.Fatalf("POST /connectors/slack failed: %d %s", code, string(body))
	}
	var slBinding protocol.ConnectorBindingDto
	_ = json.Unmarshal(body, &slBinding)

	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/connectors", aliceTok, nil, nil)
	if code != http.StatusOK || strings.Contains(string(body), "xoxb-super-secret") || strings.Contains(string(body), slackSignSec) {
		t.Fatalf("GET /connectors failed or leaked secret: %d %s", code, string(body))
	}

	slEventBody := []byte(`{"type":"event_callback","event":{"type":"message","client_msg_id":"sl_cmsg_1","ts":"1730000001.0001","channel":"C_M3_1","user":"U_SL_1","username":"SlackAlice","text":"hello from slack"}}`)
	slTS := strconv.FormatInt(nowMs.Load()/1000, 10)
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/webhooks/connectors/slack/"+slBinding.ID, "", map[string]string{
		"X-Slack-Request-Timestamp": slTS,
		"X-Slack-Signature":         signSlackV0(slackSignSec, slTS, slEventBody),
	}, slEventBody)
	if code != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("Slack inbound webhook failed: %d %s", code, string(body))
	}
	var slWhRes struct {
		OK        bool   `json:"ok"`
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(body, &slWhRes)
	extMsg, err := st.GetMessageByID(ctx, chnID, slWhRes.MessageID)
	if err != nil || extMsg.SenderKind != protocol.MessageSenderKindConnectorExternal {
		t.Fatalf("expected connector_external message, got %+v err=%v", extMsg, err)
	}
	var badge string
	_ = json.Unmarshal(extMsg.PayloadJSON["display_badge"], &badge)
	if badge != "[Slack] SlackAlice" {
		t.Fatalf("expected [Slack] SlackAlice badge, got %q", badge)
	}

	// Echo suppression: inbound Slack message must NOT trigger chat.postMessage
	mu.Lock()
	slCountBefore := len(slackOutbound)
	mu.Unlock()
	if slCountBefore != 0 {
		t.Fatalf("expected 0 outbound Slack calls on inbound echo, got %d", slCountBefore)
	}

	// Outbound Denv -> Slack via IMHooks.OnMessageCreated
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", aliceTok, nil, map[string]any{
		"client_msg_id": "m3_outbound_slack_1",
		"kind":          "text",
		"body_text":     "Hello Slack from Denv!",
	})
	if code != http.StatusCreated {
		t.Fatalf("post Denv->Slack message failed: %d %s", code, string(body))
	}
	mu.Lock()
	slOut := append([]string(nil), slackOutbound...)
	mu.Unlock()
	if len(slOut) == 0 || !strings.Contains(slOut[0], "Hello Slack from Denv!") {
		t.Fatalf("expected outbound Slack chat.postMessage, got %v", slOut)
	}

	// WeCom GET echostr verification
	wcToken := "wc_tok_m3"
	wcAESKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	wcCorp := "ww_m3_corp"
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/connectors/wecom", aliceTok, nil, map[string]any{
		"conversation_id":     convID,
		"external_channel_id": "1",
		"sync_mode":           "bidirectional",
		"enabled":             true,
		"credentials": map[string]string{
			"corp_id": wcCorp, "corp_secret": "sec", "agent_id": "1000001",
			"token": wcToken, "encoding_aes_key": wcAESKey,
		},
	})
	if code != http.StatusOK {
		t.Fatalf("POST /connectors/wecom failed: %d %s", code, string(body))
	}
	var wcBinding protocol.ConnectorBindingDto
	_ = json.Unmarshal(body, &wcBinding)

	echoEnc := encryptWeComTestPayload(wcAESKey, wcCorp, []byte("m3_wecom_echo_ok"))
	echoSig := wecomSignature(wcToken, "1730000", "n1", echoEnc)
	code, body, _ = doJSONReq(t, http.MethodGet, fmt.Sprintf("%s/api/v1/webhooks/connectors/wecom/%s?msg_signature=%s&timestamp=1730000&nonce=n1&echostr=%s", ts.URL, wcBinding.ID, echoSig, url.QueryEscape(echoEnc)), "", nil, nil)
	if code != http.StatusOK || string(body) != "m3_wecom_echo_ok" {
		t.Fatalf("WeCom GET echostr failed: %d %q", code, string(body))
	}

	// OneBot v11 Reverse WS GET upgrade
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/connectors/qq", aliceTok, nil, map[string]any{
		"conversation_id":     convID,
		"external_channel_id": "987654",
		"sync_mode":           "bidirectional",
		"enabled":             true,
		"credentials": map[string]string{
			"mode":         "onebot_v11",
			"access_token": "ob_tok_123",
		},
	})
	if code != http.StatusOK {
		t.Fatalf("POST /connectors/qq failed: %d %s", code, string(body))
	}
	var qqBinding protocol.ConnectorBindingDto
	_ = json.Unmarshal(body, &qqBinding)

	obWSURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "/api/v1/webhooks/connectors/qq/" + qqBinding.ID
	obCtx, obCancel := context.WithTimeout(ctx, 5*time.Second)
	defer obCancel()
	obConn, _, err := websocket.Dial(obCtx, obWSURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer ob_tok_123"},
			"X-Self-ID":     []string{"10001"},
		},
	})
	if err != nil {
		t.Fatalf("OneBot Reverse WS dial failed: %v", err)
	}
	_ = obConn.Write(obCtx, websocket.MessageText, []byte(`{"post_type":"message","message_type":"group","group_id":987654,"user_id":555,"message_id":888,"sender":{"nickname":"QQTester"},"raw_message":"hi from onebot"}`))
	_ = obConn.Close(websocket.StatusNormalClosure, "done")
}

type officialRegChannelMockStore struct {
	*sqlitestore.SQLiteStore
	mu          sync.Mutex
	regChannels map[string]store.RegisteredChannelRecord
}

func (o *officialRegChannelMockStore) Mode() protocol.HostMode {
	return protocol.HostModeOfficialCloud
}

func (o *officialRegChannelMockStore) GetRegisteredChannel(_ context.Context, channelID string) (store.RegisteredChannelRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if rec, ok := o.regChannels[channelID]; ok {
		return rec, nil
	}
	return store.RegisteredChannelRecord{}, store.ErrNotFound
}

func TestM3Wiring_OfficialMode_SFUUnsupportedAndP2PAndTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	nowMs := new(atomic.Int64)
	nowMs.Store(time.Now().UnixMilli())

	tmpDir := t.TempDir()
	rawSt, err := sqlitestore.Open(filepath.Join(tmpDir, "m3_official_mode.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rawSt.Close() })
	if err := rawSt.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	st := &officialRegChannelMockStore{
		SQLiteStore: rawSt,
		regChannels: make(map[string]store.RegisteredChannelRecord),
	}

	t.Setenv("DENV_TURN_URLS", "turn:official-turn.local:3478?transport=udp")
	t.Setenv("DENV_TURN_SHARED_SECRET", "official_turn_secret")

	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName: "denv-official-test",
		Mode:        protocol.HostModeOfficialCloud,
		Store:       st,
		Gate:        nil,
		IssuerURL:   "https://official.tinadec.dev",
		DataDir:     tmpDir,
		Clock:       nowMs.Load,
		Extensions: shared.NewM3Extensions(shared.WithM3Config(shared.M3Config{
			DisableDefaultSTUN: true, IncludeLoopback: true, LoopbackOnly: true,
		})),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.StartBackgroundWorkers(ctx)
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Register Alice & Bob
	reg := func(handle, email string) (string, string) {
		c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
			"handle": handle, "email": email, "password": "Password123!", "display_name": handle,
		})
		if c != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", handle, c, string(b))
		}
		var ar protocol.AuthResponse
		_ = json.Unmarshal(b, &ar)
		return ar.User.ID, ar.AccessToken
	}
	_, aliceTok := reg("alice_off", "alice@off.test")
	bobID, bobTok := reg("bob_off", "bob@off.test")

	// Create cloud channel + invite Bob
	code, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channels", aliceTok, nil, map[string]any{"name": "OfficialCloud"})
	if code != http.StatusCreated {
		t.Fatalf("create cloud channel failed: %d %s", code, string(body))
	}
	var chResp protocol.SetupActivateResponse
	_ = json.Unmarshal(body, &chResp)
	chID := chResp.Channel.ID

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channels/"+chID+"/channel/invites", aliceTok, nil, map[string]any{"base_role": "member"})
	if code != http.StatusCreated {
		t.Fatalf("create invite failed: %d %s", code, string(body))
	}
	var inv protocol.InviteResponse
	_ = json.Unmarshal(body, &inv)

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channels/"+chID+"/channel/join", bobTok, nil, map[string]any{"invite_code": inv.InviteCode})
	if code != http.StatusCreated {
		t.Fatalf("bob join failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channels/"+chID+"/conversations", aliceTok, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list convs failed: %d %s", code, string(body))
	}
	var convs protocol.ConversationsListResponse
	_ = json.Unmarshal(body, &convs)
	convID := convs.Items[0].ID

	// POST /rtc/rooms succeeds on Official
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channels/"+chID+"/rtc/rooms", aliceTok, nil, map[string]any{"conversation_id": convID, "media_kind": "audio_screen"})
	if code != http.StatusOK {
		t.Fatalf("POST /rtc/rooms on Official failed: %d %s", code, string(body))
	}
	var room protocol.RtcRoomResponse
	_ = json.Unmarshal(body, &room)

	// GET /rtc/turn-credentials -> 403 turn_not_entitled on free tier, then 200 once entitled
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channels/"+chID+"/rtc/turn-credentials", aliceTok, nil, nil)
	if code != http.StatusForbidden || !strings.Contains(string(body), `"turn_not_entitled"`) {
		t.Fatalf("expected 403 turn_not_entitled on free official channel, got %d %s", code, string(body))
	}

	st.mu.Lock()
	st.regChannels[chID] = store.RegisteredChannelRecord{ID: chID, RelayEnabled: true}
	st.mu.Unlock()
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channels/"+chID+"/rtc/turn-credentials", aliceTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"turn:official-turn.local:3478?transport=udp"`) {
		t.Fatalf("expected 200 TURN credentials on entitled official channel, got %d %s", code, string(body))
	}

	// WS sfu_join rejected with 403 rtc_sfu_unsupported while 1v1 P2P offer forwards!
	wsAlice, _ := dialWSAndHello(t, ts.URL, aliceTok, chID, "dev_alice_off", protocol.DeviceRoleViewer)
	wsBob, _ := dialWSAndHello(t, ts.URL, bobTok, chID, "dev_bob_off", protocol.DeviceRoleViewer)

	sfuRaw, _ := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 10, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindSFUJoin, SessionRef: "off_sfu_1", RoomID: &room.RoomID,
	}, true)
	wsCtx, wsCancel := context.WithTimeout(ctx, 5*time.Second)
	defer wsCancel()
	if err := wsAlice.Write(wsCtx, websocket.MessageBinary, sfuRaw); err != nil {
		t.Fatal(err)
	}
	for {
		_, raw, err := wsAlice.Read(wsCtx)
		if err != nil {
			t.Fatal(err)
		}
		f, env, err := decodeEnvelopeFrame(raw)
		if err != nil {
			t.Fatal(err)
		}
		if f.ReqID == 10 {
			if !f.HasFlag(protocol.WireFlagError) || env.Op != protocol.WireOpCtrlError {
				t.Fatalf("expected ctrl.error ACK for sfu_join on official, got flags=%d op=%s", f.Flags, env.Op)
			}
			var pd protocol.ProblemDetails
			_ = protocol.DecodeEnvelopeData(env, &pd)
			if pd.Status == nil || *pd.Status != http.StatusForbidden || pd.Code != "rtc_sfu_unsupported" {
				t.Fatalf("expected 403 rtc_sfu_unsupported, got %+v", pd)
			}
			break
		}
	}

	sdp := "v=0\r\n"
	p2pRaw, _ := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 11, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "off_p2p_1", ConversationID: &convID, ToUserID: &bobID, SDP: &sdp,
	}, true)
	if err := wsAlice.Write(wsCtx, websocket.MessageBinary, p2pRaw); err != nil {
		t.Fatal(err)
	}
	for {
		_, raw, err := wsBob.Read(wsCtx)
		if err != nil {
			t.Fatal(err)
		}
		_, env, err := decodeEnvelopeFrame(raw)
		if err != nil {
			t.Fatal(err)
		}
		if env.Op == protocol.WireOpRTCSignal {
			var got protocol.RtcSignalPayload
			_ = protocol.DecodeEnvelopeData(env, &got)
			if got.Kind == protocol.RtcSignalKindOffer && got.SessionRef == "off_p2p_1" {
				break
			}
		}
	}
}
