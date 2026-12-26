package connectors

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
	"tinadec.dev/denv/server/internal/work"
)

type stubWriteGate struct {
	license.LicenseGate
	readonly atomic.Bool
}

func (g *stubWriteGate) AllowWrite(context.Context) error {
	if g.readonly.Load() {
		return license.ErrReadonlyExpired
	}
	return nil
}

type stubBroadcaster struct {
	work.ExecBroadcaster
	mu     sync.Mutex
	events []protocol.ExecWorkUpdatedPayload
}

func (b *stubBroadcaster) BroadcastWorkUpdated(_ string, payload protocol.ExecWorkUpdatedPayload) {
	b.mu.Lock()
	b.events = append(b.events, payload)
	b.mu.Unlock()
}

func (b *stubBroadcaster) Events() []protocol.ExecWorkUpdatedPayload {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]protocol.ExecWorkUpdatedPayload, len(b.events))
	copy(out, b.events)
	return out
}

type stubAgentTrigger struct {
	mentions atomic.Int32
	observes atomic.Int32
}

func (a *stubAgentTrigger) DispatchMentionedAgent(context.Context, im.MentionDispatchParams) error {
	a.mentions.Add(1)
	return nil
}

func (a *stubAgentTrigger) DispatchAutonomousObserve(context.Context, im.ObserveDispatchParams) error {
	a.observes.Add(1)
	return nil
}

type connTestEnv struct {
	ctx       context.Context
	store     *sqlitestore.SQLiteStore
	imSvc     *im.Service
	gate      *stubWriteGate
	bcast     *stubBroadcaster
	trig      *stubAgentTrigger
	channelID string
	convID    string
	otherConv string
	ownerID   string
	memberID  string
	nowMs     atomic.Int64
}

func setupConnTestEnv(t *testing.T) *connTestEnv {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "connectors_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ownerID := protocol.NewID(protocol.IdPrefixUser)
	memberID := protocol.NewID(protocol.IdPrefixUser)
	channelID := protocol.NewID(protocol.IdPrefixChannel)
	convID := protocol.NewID(protocol.IdPrefixConversation)
	otherConvID := protocol.NewID(protocol.IdPrefixConversation)
	now := int64(1730000000000)

	for _, u := range []store.UserRecord{
		{ID: ownerID, Handle: "owner", DisplayName: "Owner", Email: "owner@conn.dev", PasswordHash: "x", State: protocol.UserStateActive, CreatedAt: now, UpdatedAt: now},
		{ID: memberID, Handle: "member", DisplayName: "Member", Email: "member@conn.dev", PasswordHash: "x", State: protocol.UserStateActive, CreatedAt: now, UpdatedAt: now},
	} {
		if _, err := st.CreateUser(ctx, u); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}
	if _, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID: channelID, Name: "ConnChan", OwnerUserID: ownerID,
			DefaultChatStyle: protocol.ChatStyleBubble, CreatedAt: now, UpdatedAt: now,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID: channelID, UserID: ownerID, Handle: "owner", DisplayName: "Owner",
			BaseRole: protocol.BaseRoleOwner, JoinedAt: now, UpdatedAt: now,
		},
		DefaultConversationID: convID,
		DefaultConversation:   "general",
	}); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	inv, err := st.CreateInvite(ctx, store.ChannelInviteRecord{
		ID: protocol.NewID("inv_"), ChannelID: channelID, Code: "JOINCONN",
		BaseRole: protocol.InviteRoleMember, CreatedBy: ownerID, CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, channelID, inv.Code, store.ChannelMemberRecord{
		ChannelID: channelID, UserID: memberID, Handle: "member", DisplayName: "Member",
		BaseRole: protocol.BaseRoleMember, JoinedAt: now, UpdatedAt: now,
	}, 10, now); err != nil {
		t.Fatalf("join member: %v", err)
	}

	// Second conversation in a different channel to test cross-channel rejection
	if _, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID: otherConvID, ChannelID: "chn_other_tenant", Kind: protocol.ConversationKindGroup,
		Title: "other", Visibility: protocol.ConversationVisibilityMembers,
		CreatedBy: ownerID, CreatedAt: now, UpdatedAt: now,
	}, nil); err != nil {
		t.Fatalf("create other conv: %v", err)
	}

	gate := &stubWriteGate{}
	bcast := &stubBroadcaster{}
	trig := &stubAgentTrigger{}
	imSvc, err := im.NewService(im.ServiceConfig{
		Store:   st,
		Gate:    gate,
		DataDir: t.TempDir(),
		Clock:   func() int64 { return now },
	})
	if err != nil {
		t.Fatalf("im.NewService: %v", err)
	}
	imSvc.SetAgentTrigger(trig)

	env := &connTestEnv{
		ctx: ctx, store: st, imSvc: imSvc, gate: gate, bcast: bcast, trig: trig,
		channelID: channelID, convID: convID, otherConv: otherConvID,
		ownerID: ownerID, memberID: memberID,
	}
	env.nowMs.Store(now)
	return env
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

func encryptWeComPayload(encodingAESKey, corpID string, plain []byte) string {
	key, _ := decodeWeComAESKey(encodingAESKey)
	rand16 := []byte("0123456789abcdef")
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(plain)))
	raw := make([]byte, 0, 16+4+len(plain)+len(corpID))
	raw = append(raw, rand16...)
	raw = append(raw, lenBuf[:]...)
	raw = append(raw, plain...)
	raw = append(raw, []byte(corpID)...)
	padded := pkcs7Pad(raw, aes.BlockSize)
	block, _ := aes.NewCipher(key)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, key[:aes.BlockSize]).CryptBlocks(ct, padded)
	return base64.StdEncoding.EncodeToString(ct)
}

func wecomSig(token, ts, nonce, enc string) string {
	parts := []string{token, ts, nonce, enc}
	sort.Strings(parts)
	h := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(h[:])
}

func encryptLarkPayload(encryptKey string, plain []byte) string {
	keySum := sha256.Sum256([]byte(encryptKey))
	iv := []byte("1234567890abcdef")
	padded := pkcs7Pad(plain, aes.BlockSize)
	block, _ := aes.NewCipher(keySum[:])
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	out := append(append([]byte(nil), iv...), ct...)
	return base64.StdEncoding.EncodeToString(out)
}

func larkSig(ts, nonce, key string, body []byte) string {
	sum := sha256.Sum256(append([]byte(ts+nonce+key), body...))
	return hex.EncodeToString(sum[:])
}

func slackSig(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("v0:" + ts + ":" + string(body)))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func TestConnectorsUpsertListCryptoAndAuthGates(t *testing.T) {
	env := setupConnTestEnv(t)
	svc, err := NewService(env.ctx, Config{
		Store: env.store, Gate: env.gate, IM: env.imSvc, Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Non-admin rejected -> 403 forbidden
	_, err = svc.UpsertConnector(env.ctx, env.channelID, env.memberID, protocol.ConnectorPlatformTelegram, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "-1001", Credentials: map[string]string{"bot_token": "tok"},
	})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for member, got %v", err)
	}

	// Readonly expired -> 403 readonly_expired
	env.gate.readonly.Store(true)
	_, err = svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformTelegram, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "-1001", Credentials: map[string]string{"bot_token": "tok"},
	})
	if !errors.Is(err, ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired, got %v", err)
	}
	env.gate.readonly.Store(false)

	// Cross-channel conversation rejected -> 404 conversation_not_found
	_, err = svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformTelegram, protocol.UpsertConnectorRequest{
		ConversationID: env.otherConv, ExternalChannelID: "-1001", Credentials: map[string]string{"bot_token": "tok"},
	})
	if !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("expected ErrConversationNotFound, got %v", err)
	}

	// Invalid platform ("email" / "irc_legacy") & missing creds -> 400 validation_error
	for _, plat := range []protocol.ConnectorPlatform{protocol.ConnectorPlatformEmail, "irc_legacy"} {
		_, err = svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, plat, protocol.UpsertConnectorRequest{
			ConversationID: env.convID, ExternalChannelID: "ext1", Credentials: map[string]string{"bot_token": "tok"},
		})
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation for platform %s, got %v", plat, err)
		}
	}
	_, err = svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformTelegram, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "-1001", Credentials: map[string]string{},
	})
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for empty credentials, got %v", err)
	}

	// Valid upsert via HTTP + redacted GET /api/v1/connectors
	reqBytes, _ := json.Marshal(protocol.UpsertConnectorRequest{
		ConversationID:    env.convID,
		ExternalChannelID: "-100999",
		Credentials:       map[string]string{"bot_token": "123:super_secret_tg_tok", "secret_token": "tg_wh_sec"},
	})
	rec := httptest.NewRecorder()
	svc.ServeUpsertConnector(rec, httptest.NewRequest(http.MethodPost, "/api/v1/connectors/telegram", bytes.NewReader(reqBytes)), env.channelID, env.ownerID, "telegram")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "super_secret_tg_tok") || strings.Contains(rec.Body.String(), "tg_wh_sec") {
		t.Fatalf("credentials leaked in POST response: %s", rec.Body.String())
	}

	listRec := httptest.NewRecorder()
	svc.ServeListConnectors(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/connectors", nil), env.channelID, env.memberID)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 list, got %d", listRec.Code)
	}
	if strings.Contains(listRec.Body.String(), "super_secret_tg_tok") || strings.Contains(listRec.Body.String(), "tg_wh_sec") {
		t.Fatalf("credentials leaked in GET /api/v1/connectors: %s", listRec.Body.String())
	}

	// Verify AES-256-GCM sealing at rest + AAD channel binding
	var enc string
	if err := env.store.DB().QueryRow(`SELECT credentials_enc FROM connector_bindings LIMIT 1`).Scan(&enc); err != nil {
		t.Fatalf("scan credentials_enc: %v", err)
	}
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "super_secret_tg_tok") {
		t.Fatalf("expected v1: ciphertext, got %q", enc)
	}
	if _, err := svc.decryptCredentials("chn_wrong", enc); err == nil {
		t.Fatalf("expected AAD mismatch failure for wrong channel")
	}
	var id string
	if err := env.store.DB().QueryRow(`SELECT id FROM connector_bindings WHERE conversation_id = ?`, env.convID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, update := range []string{"archived = 1", "archived = 0, kind = 'agent_dm'"} {
		if _, err := env.store.DB().Exec("UPDATE conversations SET "+update+" WHERE id = ?", env.convID); err != nil {
			t.Fatal(err)
		}
		var req protocol.UpsertConnectorRequest
		if err := json.Unmarshal(reqBytes, &req); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformTelegram, req); !errors.Is(err, ErrConversationNotFound) {
			t.Fatalf("saved unavailable destination %s: %v", update, err)
		}
		if _, err := svc.getBindingByID(env.ctx, id); !errors.Is(err, ErrConnectorNotFound) {
			t.Fatalf("inbound target still active: %v", err)
		}
		if rows, err := svc.listActiveBindingsForConversation(env.ctx, env.channelID, env.convID); err != nil || len(rows) != 0 {
			t.Fatalf("outbound targets = %d, err = %v", len(rows), err)
		}
		if rows, err := svc.listAllEnabledBindings(env.ctx); err != nil || len(rows) != 0 {
			t.Fatalf("startup targets = %d, err = %v", len(rows), err)
		}
	}
}

func TestConnectorsQQOfficialAndOneBotWS(t *testing.T) {
	env := setupConnTestEnv(t)

	var qqOutboundCalled atomic.Bool
	mockQQ := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "qq_tok_1", "expires_in": 7200})
		case "/v2/groups/grp_qq_1/messages":
			qqOutboundCalled.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "qq_out_1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockQQ.Close()

	svc, err := NewService(env.ctx, Config{
		Store: env.store, Gate: env.gate, IM: env.imSvc,
		QQAPIBaseURL: mockQQ.URL, QQTokenURL: mockQQ.URL + "/app/getAppAccessToken",
		Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	env.imSvc.SetHooks(svc)

	// 1) QQ Official Bot v2: op=13 Ed25519 validation + inbound message + outbound
	qqClientSecret := "qq_secret_key_for_ed25519_signing"
	qqPriv := ed25519.NewKeyFromSeed(repeatSeed32(qqClientSecret))
	qqBinding, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformQq, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "grp_qq_1",
		Credentials: map[string]string{"app_id": "1001", "client_secret": qqClientSecret},
	})
	if err != nil {
		t.Fatalf("upsert qq official: %v", err)
	}

	valBody := []byte(`{"op":13,"d":{"plain_token":"pt_hello","event_ts":"1730000000"}}`)
	ts := "1730000000"
	sig := hex.EncodeToString(ed25519.Sign(qqPriv, append([]byte(ts), valBody...)))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/qq/"+qqBinding.ID, bytes.NewReader(valBody))
	req.Header.Set("X-Signature-Timestamp", ts)
	req.Header.Set("X-Signature-Ed25519", sig)
	svc.ServeInboundWebhook(rec, req, "qq", qqBinding.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("QQ op=13 failed: %d %s", rec.Code, rec.Body.String())
	}
	var valResp WebhookResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &valResp)
	expectedOp13Sig := hex.EncodeToString(ed25519.Sign(qqPriv, []byte("1730000000pt_hello")))
	if valResp.PlainToken != "pt_hello" || valResp.Signature != expectedOp13Sig {
		t.Fatalf("unexpected op=13 response: %+v wantSig=%s", valResp, expectedOp13Sig)
	}

	// Bad Ed25519 signature -> 401 invalid_webhook_signature
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/qq/"+qqBinding.ID, bytes.NewReader(valBody))
	badReq.Header.Set("X-Signature-Timestamp", ts)
	badReq.Header.Set("X-Signature-Ed25519", strings.Repeat("aa", 64))
	svc.ServeInboundWebhook(badRec, badReq, "qq", qqBinding.ID)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad QQ sig, got %d", badRec.Code)
	}

	// Valid op=0 inbound message
	evtBody := []byte(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"qq_msg_1","content":"hello from QQ","group_openid":"grp_qq_1","author":{"member_openid":"u_qq_9","username":"小李"}}}`)
	evtSig := hex.EncodeToString(ed25519.Sign(qqPriv, append([]byte(ts), evtBody...)))
	evtRec := httptest.NewRecorder()
	evtReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/qq/"+qqBinding.ID, bytes.NewReader(evtBody))
	evtReq.Header.Set("X-Signature-Timestamp", ts)
	evtReq.Header.Set("X-Signature-Ed25519", evtSig)
	svc.ServeInboundWebhook(evtRec, evtReq, "qq", qqBinding.ID)
	if evtRec.Code != http.StatusOK {
		t.Fatalf("QQ op=0 failed: %d %s", evtRec.Code, evtRec.Body.String())
	}
	if qqOutboundCalled.Load() {
		t.Fatalf("inbound QQ message must NOT echo outbound!")
	}

	// Verify outbound Denv user message triggers QQ Official send
	_, _, err = env.imSvc.SendMessage(env.ctx, env.channelID, env.convID, env.ownerID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_qq_out_1", Kind: protocol.MessageKindText, BodyText: "reply to QQ",
	})
	if err != nil {
		t.Fatalf("im SendMessage: %v", err)
	}
	if !qqOutboundCalled.Load() {
		t.Fatalf("expected QQ Official outbound API call")
	}

	// 2) OneBot v11 Reverse WS via coder/websocket
	obToken := "onebot_secret_tok"
	obBinding, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformQq, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "987654",
		Credentials: map[string]string{"mode": "onebot", "access_token": obToken},
	})
	if err != nil {
		t.Fatalf("upsert onebot: %v", err)
	}

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc.ServeReverseWS(w, r, obBinding.ID)
	}))
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	wsConn, _, err := websocket.Dial(env.ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + obToken}},
	})
	if err != nil {
		t.Fatalf("dial OneBot reverse WS: %v", err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "done")

	// Send inbound OneBot message over Reverse WS
	obEvent := `{"post_type":"message","message_type":"group","message_id":555,"group_id":987654,"raw_message":"hi onebot","sender":{"user_id":1122,"nickname":"OneBotUser"}}`
	if err := wsConn.Write(env.ctx, websocket.MessageText, []byte(obEvent)); err != nil {
		t.Fatalf("ws write: %v", err)
	}

	// Wait briefly for async WS read -> DB insert
	deadline := time.Now().Add(2 * time.Second)
	var foundOB bool
	for time.Now().Before(deadline) {
		if _, gErr := svc.getMessageLink(env.ctx, obBinding.ID, "555"); gErr == nil {
			foundOB = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !foundOB {
		t.Fatalf("expected OneBot reverse WS inbound message 555 to be ingested")
	}

	// Test OneBot HTTP HMAC-SHA1 signature verification
	obHTTPBody := []byte(`{"post_type":"message","message_type":"group","message_id":556,"group_id":987654,"raw_message":"http sha1","sender":{"user_id":1122,"nickname":"OneBotUser"}}`)
	mac := hmac.New(sha1.New, []byte(obToken))
	_, _ = mac.Write(obHTTPBody)
	obReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/qq/"+obBinding.ID, bytes.NewReader(obHTTPBody))
	obReq.Header.Set("X-Signature", "sha1="+hex.EncodeToString(mac.Sum(nil)))
	obRec := httptest.NewRecorder()
	svc.ServeInboundWebhook(obRec, obReq, "qq", obBinding.ID)
	if obRec.Code != http.StatusOK {
		t.Fatalf("OneBot HMAC-SHA1 failed: %d %s", obRec.Code, obRec.Body.String())
	}
}

func TestConnectorsWeComWeChatLarkSlackTelegramAndEchoSuppression(t *testing.T) {
	env := setupConnTestEnv(t)

	var wecomSent, larkSent, slackSent, tgSent atomic.Int32
	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/cgi-bin/gettoken":
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "access_token": "wc_tok", "expires_in": 7200})
		case r.URL.Path == "/cgi-bin/message/send":
			wecomSent.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "msgid": "wc_out_1"})
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "lark_tok", "expire": 7200})
		case r.URL.Path == "/open-apis/im/v1/messages":
			larkSent.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_out_1"}})
		case r.URL.Path == "/chat.postMessage":
			slackSent.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "ts": "1730000001.0001"})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			tgSent.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 9001}})
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": []map[string]any{
					{
						"update_id": 100,
						"message": map[string]any{
							"message_id": 777,
							"chat":       map[string]any{"id": -1001},
							"from":       map[string]any{"id": 42, "first_name": "Pavel"},
							"text":       "from getUpdates",
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockAPI.Close()

	workSvc, err := work.NewService(work.ServiceConfig{Store: env.store, Gate: env.gate, Broadcaster: env.bcast, Clock: env.nowMs.Load})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(env.ctx, Config{
		Store: env.store, Gate: env.gate, IM: env.imSvc, WorkBroadcaster: env.bcast,
		WeComAPIBaseURL: mockAPI.URL, LarkAPIBaseURL: mockAPI.URL,
		WorkUpdater:     workSvc,
		SlackAPIBaseURL: mockAPI.URL, TelegramAPIBaseURL: mockAPI.URL,
		TelegramPollInterval: 30 * time.Millisecond,
		Clock:                env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	env.imSvc.SetHooks(svc)
	t.Cleanup(svc.Stop)

	// 1) WeCom AES-256-CBC GET echostr + encrypted POST XML + outbound
	wcToken := "wc_verify_tok"
	wcAESKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")) // 43 chars
	wcCorpID := "ww_corp_1"
	wcBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformWecom, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "1",
		Credentials: map[string]string{
			"corp_id": wcCorpID, "corp_secret": "sec", "agent_id": "1000001",
			"token": wcToken, "encoding_aes_key": wcAESKey,
		},
	})
	if err != nil {
		t.Fatalf("upsert wecom: %v", err)
	}

	echoEnc := encryptWeComPayload(wcAESKey, wcCorpID, []byte("echo_challenge_ok"))
	echoSig := wecomSig(wcToken, "1730000", "nonce1", echoEnc)
	echoRec := httptest.NewRecorder()
	echoReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/webhooks/connectors/wecom/%s?msg_signature=%s&timestamp=1730000&nonce=nonce1&echostr=%s", wcBind.ID, echoSig, url.QueryEscape(echoEnc)), nil)
	svc.ServeInboundWebhook(echoRec, echoReq, "wecom", wcBind.ID)
	if echoRec.Code != http.StatusOK || echoRec.Body.String() != "echo_challenge_ok" {
		t.Fatalf("WeCom GET echostr failed: code=%d body=%q", echoRec.Code, echoRec.Body.String())
	}

	innerXML := `<xml><ToUserName><![CDATA[ww_corp_1]]></ToUserName><FromUserName><![CDATA[zhangsan]]></FromUserName><SenderName><![CDATA[张工]]></SenderName><MsgId>wc_m_1</MsgId><Content><![CDATA[企微加密消息]]></Content></xml>`
	postEnc := encryptWeComPayload(wcAESKey, wcCorpID, []byte(innerXML))
	postBody := []byte(fmt.Sprintf(`<xml><Encrypt><![CDATA[%s]]></Encrypt></xml>`, postEnc))
	postSig := wecomSig(wcToken, "1730000", "nonce2", postEnc)
	wcRec := httptest.NewRecorder()
	wcReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/webhooks/connectors/wecom/%s?msg_signature=%s&timestamp=1730000&nonce=nonce2", wcBind.ID, postSig), bytes.NewReader(postBody))
	svc.ServeInboundWebhook(wcRec, wcReq, "wecom", wcBind.ID)
	if wcRec.Code != http.StatusOK {
		t.Fatalf("WeCom POST failed: %d %s", wcRec.Code, wcRec.Body.String())
	}
	var wcRes WebhookResponse
	_ = json.Unmarshal(wcRec.Body.Bytes(), &wcRes)
	if !wcRes.OK || wcRes.MessageID == "" {
		t.Fatalf("unexpected WeCom webhook response: %+v", wcRes)
	}
	mDto, err := env.store.GetMessageByID(env.ctx, env.channelID, wcRes.MessageID)
	if err != nil || mDto.SenderKind != protocol.MessageSenderKindConnectorExternal || mDto.SenderID != "ext_wecom_zhangsan" {
		t.Fatalf("unexpected WeCom stored message: %+v err=%v", mDto, err)
	}
	var dispBadge string
	_ = json.Unmarshal(mDto.PayloadJSON["display_badge"], &dispBadge)
	if dispBadge != "[企微] 张工" {
		t.Fatalf("expected [企微] 张工 badge, got %q", dispBadge)
	}
	// LoopGuard must NOT trigger autonomous_observe for connector_external
	if env.trig.observes.Load() != 0 {
		t.Fatalf("expected 0 autonomous_observe triggers for connector_external")
	}

	// Duplicate delivery -> deduplicated: true
	dupRec := httptest.NewRecorder()
	dupReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/webhooks/connectors/wecom/%s?msg_signature=%s&timestamp=1730000&nonce=nonce2", wcBind.ID, postSig), bytes.NewReader(postBody))
	svc.ServeInboundWebhook(dupRec, dupReq, "wecom", wcBind.ID)
	var dupRes WebhookResponse
	_ = json.Unmarshal(dupRec.Body.Bytes(), &dupRes)
	if !dupRes.Deduplicated || dupRes.MessageID != wcRes.MessageID {
		t.Fatalf("expected deduplicated=true, got %+v", dupRes)
	}

	// 2) Lark: encrypted event + url_verification + card action callback + Long-Conn WS
	larkKey := "lark_enc_key_1"
	larkBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformLark, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "oc_lark_1",
		Credentials: map[string]string{"app_id": "cli_1", "app_secret": "sec_1", "encrypt_key": larkKey},
	})
	if err != nil {
		t.Fatalf("upsert lark: %v", err)
	}
	wi, err := env.store.CreateWorkItemSequential(env.ctx, store.WorkItemRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkItem), ChannelID: env.channelID, Title: "Lark Card Task",
		Status: protocol.WorkItemStatusTodo, Priority: protocol.WorkItemPriorityMedium,
		CreatedBy: env.ownerID, CreatedAt: env.nowMs.Load(), UpdatedAt: env.nowMs.Load(),
	})
	if err != nil {
		t.Fatalf("create work item: %v", err)
	}

	if err := svc.SetUserLink(env.ctx, env.channelID, protocol.ConnectorPlatformLark, "ou_lark_owner", env.ownerID); err != nil {
		t.Fatal(err)
	}
	cardPayload, _ := json.Marshal(map[string]any{
		"open_id": "ou_lark_owner", "open_chat_id": "oc_lark_1",
		"action": map[string]any{"value": map[string]any{"work_item_id": wi.ID, "status": "done"}},
	})
	encLarkBody, _ := json.Marshal(map[string]string{"encrypt": encryptLarkPayload(larkKey, cardPayload)})
	lRec := httptest.NewRecorder()
	lReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/lark/"+larkBind.ID, bytes.NewReader(encLarkBody))
	lReq.Header.Set("X-Lark-Request-Timestamp", "1730000")
	lReq.Header.Set("X-Lark-Request-Nonce", "n1")
	lReq.Header.Set("X-Lark-Signature", larkSig("1730000", "n1", larkKey, encLarkBody))
	svc.ServeInboundWebhook(lRec, lReq, "lark", larkBind.ID)
	if lRec.Code != http.StatusOK {
		t.Fatalf("Lark card action failed: %d %s", lRec.Code, lRec.Body.String())
	}
	updatedWI, _ := env.store.GetWorkItem(env.ctx, env.channelID, wi.ID)
	if updatedWI.Status != protocol.WorkItemStatusDone {
		t.Fatalf("expected work item done from Lark card, got %s", updatedWI.Status)
	}
	if len(env.bcast.Events()) == 0 {
		t.Fatalf("expected exec.work_updated broadcast after Lark card action")
	}

	// Invalid card status -> 400 validation_error
	badCardBody := []byte(`{"action":{"value":{"work_item_id":"` + wi.ID + `","status":"bogus"}}}`)
	badCardRec := httptest.NewRecorder()
	badCardReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/lark/"+larkBind.ID, bytes.NewReader(badCardBody))
	badCardReq.Header.Set("X-Lark-Request-Timestamp", "1730000")
	badCardReq.Header.Set("X-Lark-Request-Nonce", "n1")
	badCardReq.Header.Set("X-Lark-Signature", larkSig("1730000", "n1", larkKey, badCardBody))
	svc.ServeInboundWebhook(badCardRec, badCardReq, "lark", larkBind.ID)
	if badCardRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid card status, got %d", badCardRec.Code)
	}

	// 3) Slack: stale timestamp -> 401 stale_webhook_timestamp, valid v0= + url_verification + Socket Mode WS
	slSecret := "slack_sign_sec"
	slBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformSlack, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "C12345",
		Credentials: map[string]string{"signing_secret": slSecret, "bot_token": "xoxb-1"},
	})
	if err != nil {
		t.Fatalf("upsert slack: %v", err)
	}
	slBody := []byte(`{"type":"url_verification","challenge":"chk_xyz"}`)
	staleTS := "1729990000" // 10000s old (> 300s)
	staleRec := httptest.NewRecorder()
	staleReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/slack/"+slBind.ID, bytes.NewReader(slBody))
	staleReq.Header.Set("X-Slack-Request-Timestamp", staleTS)
	staleReq.Header.Set("X-Slack-Signature", slackSig(slSecret, staleTS, slBody))
	svc.ServeInboundWebhook(staleRec, staleReq, "slack", slBind.ID)
	if staleRec.Code != http.StatusUnauthorized || !strings.Contains(staleRec.Body.String(), "stale_webhook_timestamp") {
		t.Fatalf("expected 401 stale_webhook_timestamp, got %d %s", staleRec.Code, staleRec.Body.String())
	}

	freshTS := "1730000000"
	freshRec := httptest.NewRecorder()
	freshReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/slack/"+slBind.ID, bytes.NewReader(slBody))
	freshReq.Header.Set("X-Slack-Request-Timestamp", freshTS)
	freshReq.Header.Set("X-Slack-Signature", slackSig(slSecret, freshTS, slBody))
	svc.ServeInboundWebhook(freshRec, freshReq, "slack", slBind.ID)
	if freshRec.Code != http.StatusOK || !strings.Contains(freshRec.Body.String(), "chk_xyz") {
		t.Fatalf("expected Slack url_verification challenge, got %d %s", freshRec.Code, freshRec.Body.String())
	}

	// Socket Mode WS test
	var acked atomic.Bool
	smWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "done")
		envMsg := `{"envelope_id":"env_1","type":"events_api","payload":{"type":"event_callback","event":{"type":"message","client_msg_id":"sl_ws_1","channel":"C99999","user":"U_SL_1","text":"hello socket mode"}}}`
		_ = c.Write(r.Context(), websocket.MessageText, []byte(envMsg))
		_, ackBytes, err := c.Read(r.Context())
		if err == nil && strings.Contains(string(ackBytes), "env_1") {
			acked.Store(true)
		}
		<-r.Context().Done()
	}))
	defer smWS.Close()
	slWSBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformSlack, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "C99999",
		Credentials: map[string]string{"signing_secret": slSecret, "bot_token": "xoxb-1", "app_token": "xapp-1", "ws_url": "ws" + strings.TrimPrefix(smWS.URL, "http")},
	})
	if err != nil {
		t.Fatalf("upsert slack socket mode: %v", err)
	}

	// 4) Telegram: secret token check + bound user mapping + getUpdates poller
	tgBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformTelegram, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "-1001",
		Credentials: map[string]string{"bot_token": "tg_bot_1", "secret_token": "tg_sec_1", "poll": "true"},
	})
	if err != nil {
		t.Fatalf("upsert telegram: %v", err)
	}
	if err := svc.SetUserLink(env.ctx, env.channelID, protocol.ConnectorPlatformTelegram, "888", env.memberID); err != nil {
		t.Fatalf("SetUserLink: %v", err)
	}
	tgBody := []byte(`{"update_id":1,"message":{"message_id":601,"chat":{"id":-1001},"from":{"id":888,"username":"mem"},"text":"bound user msg"}}`)
	tgRec := httptest.NewRecorder()
	tgReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/telegram/"+tgBind.ID, bytes.NewReader(tgBody))
	tgReq.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg_sec_1")
	svc.ServeInboundWebhook(tgRec, tgReq, "telegram", tgBind.ID)
	if tgRec.Code != http.StatusOK {
		t.Fatalf("Telegram webhook failed: %d %s", tgRec.Code, tgRec.Body.String())
	}
	var tgRes WebhookResponse
	_ = json.Unmarshal(tgRec.Body.Bytes(), &tgRes)
	boundMsg, _ := env.store.GetMessageByID(env.ctx, env.channelID, tgRes.MessageID)
	if boundMsg.SenderKind != protocol.MessageSenderKindUser || boundMsg.SenderID != env.memberID {
		t.Fatalf("expected bound Telegram message to post as user %s, got %+v", env.memberID, boundMsg)
	}
	// Note: because boundMsg originated from tgBind, OnMessageCreated must NOT echo back to tgBind (tgSent == 0)!
	// Wait: it WILL fan out to wecom/lark/slack (not tgBind)! Let's reset counters and test cleanly.
	wecomSent.Store(0)
	larkSent.Store(0)
	slackSent.Store(0)
	tgSent.Store(0)

	// Start runtimes (Slack Socket Mode + Telegram poller)
	if err := svc.Start(env.ctx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, err1 := svc.getMessageLink(env.ctx, slWSBind.ID, "sl_ws_1")
		_, err2 := svc.getMessageLink(env.ctx, tgBind.ID, "777")
		if acked.Load() && err1 == nil && err2 == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !acked.Load() {
		t.Fatalf("expected Slack Socket Mode envelope ACK")
	}
	if _, err := svc.getMessageLink(env.ctx, slWSBind.ID, "sl_ws_1"); err != nil {
		t.Fatalf("expected Slack Socket Mode event ingested: %v", err)
	}
	if _, err := svc.getMessageLink(env.ctx, tgBind.ID, "777"); err != nil {
		t.Fatalf("expected Telegram getUpdates event ingested: %v", err)
	}

	// Outbound Denv user message -> fans out to all enabled bidirectional connectors!
	wecomSent.Store(0)
	larkSent.Store(0)
	slackSent.Store(0)
	tgSent.Store(0)
	_, _, err = env.imSvc.SendMessage(env.ctx, env.channelID, env.convID, env.ownerID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_fanout_1", Kind: protocol.MessageKindText, BodyText: "hello all platforms",
	})
	if err != nil {
		t.Fatalf("fanout SendMessage: %v", err)
	}
	if wecomSent.Load() != 1 || larkSent.Load() != 1 || slackSent.Load() < 1 || tgSent.Load() != 1 {
		t.Fatalf("expected outbound fanout to all platforms, got wecom=%d lark=%d slack=%d tg=%d",
			wecomSent.Load(), larkSent.Load(), slackSent.Load(), tgSent.Load())
	}

	// SyncMode outbound_only -> 403 connector_inbound_disabled; enabled=false -> 409 connector_disabled
	outMode := protocol.ConnectorSyncModeOutboundOnly
	outBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformWechat, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "wx_1",
		Credentials: map[string]string{"webhook_secret": "wx_sec"},
		SyncMode:    &outMode,
	})
	if err != nil {
		t.Fatalf("upsert outbound_only wechat: %v", err)
	}
	wxRec := httptest.NewRecorder()
	svc.ServeInboundWebhook(wxRec, httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/wechat/"+outBind.ID, bytes.NewReader([]byte(`{}`))), "wechat", outBind.ID)
	if wxRec.Code != http.StatusForbidden || !strings.Contains(wxRec.Body.String(), "connector_inbound_disabled") {
		t.Fatalf("expected 403 connector_inbound_disabled, got %d %s", wxRec.Code, wxRec.Body.String())
	}

	disabled := false
	_, err = svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformWechat, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "wx_1",
		Credentials: map[string]string{"webhook_secret": "wx_sec"},
		Enabled:     &disabled,
	})
	if err != nil {
		t.Fatalf("disable wechat: %v", err)
	}
	disRec := httptest.NewRecorder()
	svc.ServeInboundWebhook(disRec, httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/wechat/"+outBind.ID, bytes.NewReader([]byte(`{}`))), "wechat", outBind.ID)
	if disRec.Code != http.StatusConflict || !strings.Contains(disRec.Body.String(), "connector_disabled") {
		t.Fatalf("expected 409 connector_disabled, got %d %s", disRec.Code, disRec.Body.String())
	}

	// 5) WeChat HMAC-SHA256 inbound + WriteGate readonly_expired + Lark Long-Conn WS + Telegram bad secret
	inMode := protocol.ConnectorSyncModeInboundOnly
	wxInBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformWechat, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "wx_room_1",
		Credentials: map[string]string{"webhook_secret": "wx_hmac_sec"},
		SyncMode:    &inMode,
	})
	if err != nil {
		t.Fatalf("upsert inbound wechat: %v", err)
	}
	wxBody := []byte(`{"msg_id":"wx_m_1","from_user":"u_wx_1","sender_name":"微信小王","content":"来自微信"}`)
	badWxRec := httptest.NewRecorder()
	badWxReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/wechat/"+wxInBind.ID, bytes.NewReader(wxBody))
	badWxReq.Header.Set("X-Wechat-Signature", "sha256="+strings.Repeat("00", 32))
	svc.ServeInboundWebhook(badWxRec, badWxReq, "wechat", wxInBind.ID)
	if badWxRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad WeChat sig, got %d", badWxRec.Code)
	}

	wxMac := hmac.New(sha256.New, []byte("wx_hmac_sec"))
	_, _ = wxMac.Write(wxBody)
	wxSigHex := "sha256=" + hex.EncodeToString(wxMac.Sum(nil))

	// Readonly expired blocks inbound ingest
	env.gate.readonly.Store(true)
	roWxRec := httptest.NewRecorder()
	roWxReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/wechat/"+wxInBind.ID, bytes.NewReader(wxBody))
	roWxReq.Header.Set("X-Wechat-Signature", wxSigHex)
	svc.ServeInboundWebhook(roWxRec, roWxReq, "wechat", wxInBind.ID)
	if roWxRec.Code != http.StatusForbidden || !strings.Contains(roWxRec.Body.String(), "readonly_expired") {
		t.Fatalf("expected 403 readonly_expired on inbound webhook, got %d %s", roWxRec.Code, roWxRec.Body.String())
	}
	env.gate.readonly.Store(false)

	okWxRec := httptest.NewRecorder()
	okWxReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/wechat/"+wxInBind.ID, bytes.NewReader(wxBody))
	okWxReq.Header.Set("X-Wechat-Signature", wxSigHex)
	svc.ServeInboundWebhook(okWxRec, okWxReq, "wechat", wxInBind.ID)
	if okWxRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid WeChat HMAC, got %d %s", okWxRec.Code, okWxRec.Body.String())
	}
	var wxRes WebhookResponse
	_ = json.Unmarshal(okWxRec.Body.Bytes(), &wxRes)
	wxStored, _ := env.store.GetMessageByID(env.ctx, env.channelID, wxRes.MessageID)
	var wxBadge string
	_ = json.Unmarshal(wxStored.PayloadJSON["display_badge"], &wxBadge)
	if wxBadge != "[微信] 微信小王" {
		t.Fatalf("expected [微信] 微信小王 badge, got %q", wxBadge)
	}

	// Telegram invalid secret -> 401
	badTgRec := httptest.NewRecorder()
	badTgReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/telegram/"+tgBind.ID, bytes.NewReader(tgBody))
	badTgReq.Header.Set("X-Telegram-Bot-Api-Secret-Token", "wrong_sec")
	svc.ServeInboundWebhook(badTgRec, badTgReq, "telegram", tgBind.ID)
	if badTgRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad Telegram secret, got %d", badTgRec.Code)
	}

	// Lark Long-Conn WS test
	var larkAcked atomic.Bool
	larkWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "done")
		frame := `{"frame_id":"lf_1","payload":{"schema":"2.0","header":{"event_type":"im.message.receive_v1"},"event":{"sender":{"sender_id":{"open_id":"ou_ws_1"},"sender_name":"飞书WS"},"message":{"message_id":"om_ws_1","chat_id":"oc_lark_ws","message_type":"text","content":"{\"text\":\"hello lark ws\"}"}}}}`
		_ = c.Write(r.Context(), websocket.MessageText, []byte(frame))
		_, ackBytes, err := c.Read(r.Context())
		if err == nil && strings.Contains(string(ackBytes), "lf_1") {
			larkAcked.Store(true)
		}
		<-r.Context().Done()
	}))
	defer larkWS.Close()
	svc.Stop()
	larkWSBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformLark, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "oc_lark_ws",
		Credentials: map[string]string{"app_id": "cli_ws", "app_secret": "sec_ws", "ws_url": "ws" + strings.TrimPrefix(larkWS.URL, "http")},
	})
	if err != nil {
		t.Fatalf("upsert lark ws: %v", err)
	}
	if err := svc.Start(env.ctx); err != nil {
		t.Fatalf("restart svc: %v", err)
	}
	dl2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl2) {
		if _, gErr := svc.getMessageLink(env.ctx, larkWSBind.ID, "om_ws_1"); gErr == nil && larkAcked.Load() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !larkAcked.Load() {
		t.Fatalf("expected Lark Long-Conn WS ACK")
	}
	if _, gErr := svc.getMessageLink(env.ctx, larkWSBind.ID, "om_ws_1"); gErr != nil {
		t.Fatalf("expected Lark Long-Conn WS event ingested: %v", gErr)
	}
}

func TestConnectorsOneBotReverseWSOutboundWithoutStartAndAfterStart(t *testing.T) {
	env := setupConnTestEnv(t)
	svc, err := NewService(env.ctx, Config{
		Store: env.store, Gate: env.gate, IM: env.imSvc, Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	env.imSvc.SetHooks(svc)
	t.Cleanup(svc.Stop)

	obToken := "onebot_rws_outbound_tok"
	obBinding, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformQq, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "7654321",
		Credentials: map[string]string{"mode": "onebot", "access_token": obToken},
	})
	if err != nil {
		t.Fatalf("upsert onebot: %v", err)
	}

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc.ServeInboundWebhook(w, r, "qq", obBinding.ID)
	}))
	defer wsSrv.Close()

	// Connect Reverse WS WITHOUT calling svc.Start() first
	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	wsConn, _, err := websocket.Dial(env.ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + obToken}},
	})
	if err != nil {
		t.Fatalf("dial OneBot reverse WS: %v", err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "done")

	// Inbound message over Reverse WS
	obEvent := `{"post_type":"message","message_type":"group","message_id":7001,"group_id":7654321,"raw_message":"inbound before start","sender":{"user_id":1002,"nickname":"Alice"}}`
	if err := wsConn.Write(env.ctx, websocket.MessageText, []byte(obEvent)); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var ingested bool
	for time.Now().Before(deadline) {
		if _, gErr := svc.getMessageLink(env.ctx, obBinding.ID, "7001"); gErr == nil {
			ingested = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ingested {
		t.Fatalf("expected OneBot inbound message 7001 to be ingested")
	}

	// Outbound SendMessage WITHOUT svc.Start() must deliver over the active Reverse WS connection
	if _, _, err := env.imSvc.SendMessage(env.ctx, env.channelID, env.convID, env.ownerID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_ob_no_start_1", Kind: protocol.MessageKindText, BodyText: "outbound without start",
	}); err != nil {
		t.Fatalf("SendMessage 1: %v", err)
	}

	readCtx1, cancel1 := context.WithTimeout(env.ctx, 2*time.Second)
	defer cancel1()
	_, frame1, err := wsConn.Read(readCtx1)
	if err != nil {
		t.Fatalf("expected outbound OneBot WS frame without Start(): %v", err)
	}
	if !strings.Contains(string(frame1), `"send_group_msg"`) || !strings.Contains(string(frame1), "outbound without start") {
		t.Fatalf("unexpected outbound OneBot WS frame 1: %s", string(frame1))
	}

	// Now call svc.Start() AFTER Reverse WS connected — must preserve the existing live Reverse WS connection
	if err := svc.Start(env.ctx); err != nil {
		t.Fatalf("svc.Start after Reverse WS connected: %v", err)
	}

	if _, _, err := env.imSvc.SendMessage(env.ctx, env.channelID, env.convID, env.ownerID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_ob_after_start_2", Kind: protocol.MessageKindText, BodyText: "outbound after start",
	}); err != nil {
		t.Fatalf("SendMessage 2: %v", err)
	}

	readCtx2, cancel2 := context.WithTimeout(env.ctx, 2*time.Second)
	defer cancel2()
	_, frame2, err := wsConn.Read(readCtx2)
	if err != nil {
		t.Fatalf("expected outbound OneBot WS frame after Start(): %v", err)
	}
	if !strings.Contains(string(frame2), `"send_group_msg"`) || !strings.Contains(string(frame2), "outbound after start") {
		t.Fatalf("unexpected outbound OneBot WS frame 2: %s", string(frame2))
	}
}

func TestConnectorsSlackReplayTimestampOverflowAndNegative(t *testing.T) {
	env := setupConnTestEnv(t)
	env.nowMs.Store(1730000000000)

	svc, err := NewService(env.ctx, Config{
		Store: env.store, Gate: env.gate, IM: env.imSvc, Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	slSecret := "slack_overflow_sec"
	slBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformSlack, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "C999",
		Credentials: map[string]string{"signing_secret": slSecret, "bot_token": "xoxb-overflow"},
	})
	if err != nil {
		t.Fatalf("upsert slack: %v", err)
	}

	slBody := []byte(`{"type":"url_verification","challenge":"ok"}`)
	badTimestamps := []string{
		"-9223372035124775808", // nowSec (1730000000) - ts == math.MinInt64
		strconv.FormatInt(math.MinInt64, 10),
		"-1",
		"0",
		strconv.FormatInt(math.MaxInt64, 10),
	}
	for _, ts := range badTimestamps {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/connectors/slack/"+slBind.ID, bytes.NewReader(slBody))
		req.Header.Set("X-Slack-Request-Timestamp", ts)
		req.Header.Set("X-Slack-Signature", slackSig(slSecret, ts, slBody))
		svc.ServeInboundWebhook(rec, req, "slack", slBind.ID)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "stale_webhook_timestamp") {
			t.Fatalf("expected 401 stale_webhook_timestamp for Slack ts=%q, got %d body=%s", ts, rec.Code, rec.Body.String())
		}
	}
}

func TestConnectorsReverseWSPlatformMismatchAndWeComPostReceiveID(t *testing.T) {
	env := setupConnTestEnv(t)
	svc, err := NewService(env.ctx, Config{
		Store: env.store, Gate: env.gate, IM: env.imSvc, Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// 1) ServeInboundWebhook with Upgrade: websocket must verify URL platform matches binding.Platform
	obToken := "ob_plat_check_tok"
	obBinding, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformQq, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "111222",
		Credentials: map[string]string{"mode": "onebot", "access_token": obToken},
	})
	if err != nil {
		t.Fatalf("upsert onebot: %v", err)
	}

	mismatchRec := httptest.NewRecorder()
	mismatchReq := httptest.NewRequest(http.MethodGet, "/api/v1/webhooks/connectors/slack/"+obBinding.ID, nil)
	mismatchReq.Header.Set("Connection", "Upgrade")
	mismatchReq.Header.Set("Upgrade", "websocket")
	mismatchReq.Header.Set("Authorization", "Bearer "+obToken)
	svc.ServeInboundWebhook(mismatchRec, mismatchReq, "slack", obBinding.ID)
	if mismatchRec.Code != http.StatusNotFound || !strings.Contains(mismatchRec.Body.String(), "connector_not_found") {
		t.Fatalf("expected 404 connector_not_found on Reverse WS platform mismatch, got %d body=%s", mismatchRec.Code, mismatchRec.Body.String())
	}

	// 2) WeCom POST with configured corp_id must reject empty receiveId (401), while GET echostr stays compatible
	wcToken := "wc_recv_tok"
	wcAESKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	wcCorpID := "ww_expected_corp"
	wcBind, err := svc.UpsertConnector(env.ctx, env.channelID, env.ownerID, protocol.ConnectorPlatformWecom, protocol.UpsertConnectorRequest{
		ConversationID: env.convID, ExternalChannelID: "1",
		Credentials: map[string]string{
			"corp_id": wcCorpID, "corp_secret": "sec", "agent_id": "1000001",
			"token": wcToken, "encoding_aes_key": wcAESKey,
		},
	})
	if err != nil {
		t.Fatalf("upsert wecom: %v", err)
	}

	echoEmptyEnc := encryptWeComPayload(wcAESKey, "", []byte("echo_no_corpid_ok"))
	echoEmptySig := wecomSig(wcToken, "1730000", "n1", echoEmptyEnc)
	echoRec := httptest.NewRecorder()
	echoReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/webhooks/connectors/wecom/%s?msg_signature=%s&timestamp=1730000&nonce=n1&echostr=%s", wcBind.ID, echoEmptySig, url.QueryEscape(echoEmptyEnc)), nil)
	svc.ServeInboundWebhook(echoRec, echoReq, "wecom", wcBind.ID)
	if echoRec.Code != http.StatusOK || echoRec.Body.String() != "echo_no_corpid_ok" {
		t.Fatalf("expected WeCom GET echostr with empty receiveId to pass, got %d body=%q", echoRec.Code, echoRec.Body.String())
	}

	innerXML := `<xml><ToUserName><![CDATA[ww_expected_corp]]></ToUserName><FromUserName><![CDATA[zhangsan]]></FromUserName><MsgId>wc_empty_rid</MsgId><Content><![CDATA[hello]]></Content></xml>`
	postEmptyEnc := encryptWeComPayload(wcAESKey, "", []byte(innerXML))
	postBody := []byte(fmt.Sprintf(`<xml><Encrypt><![CDATA[%s]]></Encrypt></xml>`, postEmptyEnc))
	postSig := wecomSig(wcToken, "1730000", "n2", postEmptyEnc)
	wcRec := httptest.NewRecorder()
	wcReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/webhooks/connectors/wecom/%s?msg_signature=%s&timestamp=1730000&nonce=n2", wcBind.ID, postSig), bytes.NewReader(postBody))
	svc.ServeInboundWebhook(wcRec, wcReq, "wecom", wcBind.ID)
	if wcRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on WeCom POST with empty receiveId when corp_id configured, got %d body=%s", wcRec.Code, wcRec.Body.String())
	}
}
