package shared_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func doJSONReq(t *testing.T, method, url, bearer string, headers map[string]string, body any) (int, []byte, http.Header) {
	t.Helper()
	var bodyReader io.Reader
	if body != nil {
		switch b := body.(type) {
		case []byte:
			bodyReader = bytes.NewReader(b)
		case string:
			bodyReader = strings.NewReader(b)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			bodyReader = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		t.Fatalf("NewRequest %s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do %s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll %s %s: %v", method, url, err)
	}
	return resp.StatusCode, respBytes, resp.Header
}

func decodeEnvelopeFrame(raw []byte) (protocol.Frame, protocol.WireEnvelope, error) {
	f, err := protocol.DecodeFrame(raw)
	if err != nil {
		return protocol.Frame{}, protocol.WireEnvelope{}, err
	}
	env, err := protocol.DecodeEnvelope(f.Payload)
	if err != nil {
		return f, protocol.WireEnvelope{}, err
	}
	return f, env, nil
}

func dialWSAndHello(t *testing.T, httpURL, token, channelID, deviceID string, role protocol.DeviceRole) (*websocket.Conn, protocol.CtrlHelloOkPayload) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := strings.Replace(httpURL, "http://", "ws://", 1) + "/ws/v1"
	if channelID != "" {
		wsURL += "?channel_id=" + channelID
	}
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial failed: %v", err)
	}
	t.Cleanup(func() { _ = ws.Close(websocket.StatusNormalClosure, "cleanup") })

	hello := protocol.CtrlHelloPayload{
		Token:         token,
		ClientKind:    protocol.ClientKindMygoDesktop,
		DeviceID:      deviceID,
		DeviceRole:    role,
		Subscriptions: []protocol.ConversationSyncCursor{},
		ExecCursor:    0,
	}
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelCtrl, protocol.WireFrameKindJSONEvent, 1, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, hello, false)
	if err != nil {
		t.Fatalf("encode ctrl.hello: %v", err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, raw); err != nil {
		t.Fatalf("write ctrl.hello: %v", err)
	}

	_, msg, err := ws.Read(ctx)
	if err != nil {
		t.Fatalf("read ctrl.hello_ok: %v", err)
	}
	frame, env, err := decodeEnvelopeFrame(msg)
	if err != nil {
		t.Fatalf("decode ctrl.hello_ok: %v", err)
	}
	if frame.Flags&protocol.WireFlagError != 0 {
		t.Fatalf("ctrl.hello returned error ACK: %s", string(env.Data))
	}
	var okPayload protocol.CtrlHelloOkPayload
	if err := protocol.DecodeEnvelopeData(env, &okPayload); err != nil {
		t.Fatalf("decode CtrlHelloOkPayload: %v", err)
	}
	return ws, okPayload
}

func signRawLicenseWithExtraField(t *testing.T, priv ed25519.PrivateKey, chnID, instPubHex string, allowLocal bool, expiresAt int64) json.RawMessage {
	t.Helper()
	payloadMap := map[string]any{
		"channel_id":          chnID,
		"instance_pubkey_hex": instPubHex,
		"plan_tier":           "enterprise_custom",
		"max_members":         50,
		"max_worker_devices":  10,
		"relay_enabled":       true,
		"allow_local_auth":    allowLocal,
		"grace_days":          30,
		"issued_at":           int64(1795762800000),
		"expires_at":          expiresAt,
		"custom_extra_field":  "preserved-by-raw-json",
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

func TestSelfhostEndToEndRouterWSWebUIAndM3Hooks(t *testing.T) {
	ctx := context.Background()
	nowMs := new(atomic.Int64)
	nowMs.Store(1795762800000)

	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "selfhost.db"))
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

	var m3Mu sync.Mutex
	var m3RtcCalled bool
	var m3IMCreated int
	var m3Approvals int

	m3Registrar := func(mount *shared.RouteMount, deps shared.ServerDeps) {
		mount.HandleAuthed("POST /api/v1/rtc/rooms", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			m3Mu.Lock()
			m3RtcCalled = true
			m3Mu.Unlock()
			mount.Helpers.WriteJSON(w, http.StatusCreated, map[string]any{"room_id": "rtc_test_1"})
		}))
	}

	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName: "denv-selfhost-test",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://localhost:8090",
		DataDir:     tmpDir,
		ServeWebUI:  true,
		Clock:       nowMs.Load,
		Extensions: shared.Extensions{
			Registrars: []shared.RouteRegistrar{m3Registrar},
			IMHooks:    imHookFunc(func(_ context.Context, _ protocol.MessageDto) { m3Mu.Lock(); m3IMCreated++; m3Mu.Unlock() }),
			WorkHooks:  workHookFunc(func(_ context.Context, _ protocol.ApprovalRequestDto) { m3Mu.Lock(); m3Approvals++; m3Mu.Unlock() }),
			RtcSignalHandler: gateway.RtcSignalHandler(rtcSignalFunc(func(_ context.Context, _, _, _ string, _ protocol.RtcSignalPayload) error {
				return nil
			})),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Health + WebUI + PathTraversalGuard + 404/501 boundary
	status, body, hdr := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/health", "", nil, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("health failed: %d %s", status, string(body))
	}
	if hdr.Get("X-Request-Id") == "" {
		t.Fatalf("expected X-Request-Id header")
	}

	status, _, _ = doJSONReq(t, http.MethodGet, ts.URL+"/../../etc/passwd", "", nil, nil)
	if status != http.StatusForbidden {
		t.Fatalf("traversal expected 403, got %d", status)
	}
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/unknown-endpoint", "", nil, nil)
	if status != http.StatusNotFound || !strings.Contains(string(body), `"not_found"`) {
		t.Fatalf("unknown /api route expected 404 not_found, got %d %s", status, string(body))
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/scm/connections", "", nil, map[string]any{})
	if status != http.StatusNotImplemented || !strings.Contains(string(body), `"not_implemented"`) {
		t.Fatalf("unregistered M3 route expected 501 not_implemented, got %d %s", status, string(body))
	}

	// 2. Setup status & pre-activation 409 not_activated + local_auth_disabled
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channel", "", nil, nil)
	if status != http.StatusConflict || !strings.Contains(string(body), `"not_activated"`) {
		t.Fatalf("pre-activate GET /channel expected 409 not_activated, got %d %s", status, string(body))
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
		"handle": "early", "email": "early@local", "password": "Password123!", "display_name": "Early",
	})
	if status != http.StatusForbidden || !strings.Contains(string(body), `"local_auth_disabled"`) {
		t.Fatalf("expected 403 local_auth_disabled, got %d %s", status, string(body))
	}

	// 3. Activate via raw JSON offline_license containing an extra payload field
	chnID := "chn_01JM24TEST0000001"
	rawLic := signRawLicenseWithExtraField(t, licPriv, chnID, gate.InstancePubkeyHex(), true, nowMs.Load()+30*86400_000)
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/activate", "", nil, map[string]any{
		"mode":            "offline_license",
		"channel_id":      chnID,
		"name":            "M2.4 Selfhost",
		"offline_license": json.RawMessage(rawLic),
	})
	if status != http.StatusOK {
		t.Fatalf("setup/activate failed: %d %s", status, string(body))
	}
	var actResp protocol.SetupActivateResponse
	_ = json.Unmarshal(body, &actResp)

	// Duplicate activate & POST /api/v1/channels must reject 409 singleton_channel_locked
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channels", "", nil, map[string]any{"name": "Second"})
	if status != http.StatusConflict || !strings.Contains(string(body), `"singleton_channel_locked"`) {
		t.Fatalf("POST /channels on selfhost expected 409 singleton_channel_locked, got %d %s", status, string(body))
	}

	// Re-import license with raw wrapper
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/license", "", nil, map[string]any{
		"offline_license": json.RawMessage(rawLic),
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"allow_local_auth":true`) {
		t.Fatalf("channel/license failed: %d %s", status, string(body))
	}

	// 4. Local Enterprise Auth: 1st user claims owner, 2nd is member; JWKS, refresh, owner vs member permissions
	if actResp.Channel.OwnerUserID != "" || actResp.Policy.CurrentMembers != 0 {
		t.Fatalf("expected unclaimed channel before first user, got owner=%q members=%d", actResp.Channel.OwnerUserID, actResp.Policy.CurrentMembers)
	}
	regUser := func(handle, email string) (string, string, string) {
		stCode, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
			"handle": handle, "email": email, "password": "Password123!", "display_name": handle,
		})
		if stCode != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", handle, stCode, string(b))
		}
		var ar protocol.AuthResponse
		_ = json.Unmarshal(b, &ar)
		return ar.User.ID, ar.AccessToken, ar.RefreshToken
	}
	ownerID, ownerTok, _ := regUser("owner1", "owner1@local.dev")
	memberID, memberTok, memberRT := regUser("member1", "member1@local.dev")

	// Test refresh on local enterprise auth
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/refresh", "", nil, map[string]any{
		"refresh_token": memberRT, "device_id": "dev_web",
	})
	if status != http.StatusOK {
		t.Fatalf("local refresh failed: %d %s", status, string(body))
	}
	var refreshedMember protocol.AuthResponse
	_ = json.Unmarshal(body, &refreshedMember)
	memberTok = refreshedMember.AccessToken

	// Verify GET /api/v1/channel shows owner1 as owner_user_id and current_members == 2
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channel", ownerTok, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /channel failed: %d %s", status, string(body))
	}
	var chInfo protocol.ChannelGetResponse
	_ = json.Unmarshal(body, &chInfo)
	if chInfo.Channel.OwnerUserID != ownerID || chInfo.Policy.CurrentMembers != 2 {
		t.Fatalf("unexpected channel info: owner=%q (want %q), members=%d (want 2)", chInfo.Channel.OwnerUserID, ownerID, chInfo.Policy.CurrentMembers)
	}

	// Verify owner1 succeeds on PATCH /api/v1/channel while member1 gets 403 forbidden
	status, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/channel", ownerTok, nil, map[string]any{
		"name": "M2.4 Selfhost Updated",
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"M2.4 Selfhost Updated"`) {
		t.Fatalf("owner PATCH /channel failed: %d %s", status, string(body))
	}
	status, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/channel", memberTok, nil, map[string]any{
		"name": "Unauthorized Rename",
	})
	if status != http.StatusForbidden || !strings.Contains(string(body), `"forbidden"`) {
		t.Fatalf("member PATCH /channel expected 403 forbidden, got %d %s", status, string(body))
	}

	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/.well-known/jwks.json", "", nil, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"EdDSA"`) {
		t.Fatalf("JWKS failed: %d %s", status, string(body))
	}

	// Registered M3 route works!
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/rtc/rooms", ownerTok, nil, map[string]any{})
	if status != http.StatusCreated || !m3RtcCalled {
		t.Fatalf("M3 RouteRegistrar failed: %d %s", status, string(body))
	}

	// 5. Roles (strict DisallowUnknownFields), Member roles, Guest visibility
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/roles", ownerTok, nil, map[string]any{
		"name":        "BadRole",
		"permissions": map[string]any{"unknown_branch": []string{"x"}},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("unknown RolePermissions branch must return 400, got %d %s", status, string(body))
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/roles", ownerTok, nil, map[string]any{
		"name": "Dev",
		"permissions": map[string]any{
			"chat_access": []string{"send"},
			"work_scm":    []string{"create_item", "edit_item"},
		},
	})
	if status != http.StatusCreated {
		t.Fatalf("create role failed: %d %s", status, string(body))
	}
	var roleDto protocol.RoleTagDto
	_ = json.Unmarshal(body, &roleDto)

	status, _, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/members/"+memberID+"/roles", ownerTok, nil, map[string]any{
		"role_ids": []string{roleDto.ID},
	})
	if status != http.StatusOK {
		t.Fatalf("assign member roles failed: %d", status)
	}

	// 6. IM messages, edit, react, read-ack, thread, recall, search
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/cnv_general/messages", ownerTok, nil, map[string]any{
		"client_msg_id": "cmsg_e2e_1",
		"body_text":     "Hello M2.4 search_token_alpha",
	})
	if status != http.StatusCreated {
		t.Fatalf("send msg failed: %d %s", status, string(body))
	}
	var msgDto protocol.MessageDto
	_ = json.Unmarshal(body, &msgDto)

	// Duplicate client_msg_id -> 200
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/cnv_general/messages", ownerTok, nil, map[string]any{
		"client_msg_id": "cmsg_e2e_1",
		"body_text":     "Hello M2.4 search_token_alpha",
	})
	if status != http.StatusOK {
		t.Fatalf("duplicate client_msg_id expected 200, got %d", status)
	}

	status, _, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/messages/"+msgDto.ID, ownerTok, nil, map[string]any{
		"body_text": "Hello M2.4 search_token_alpha edited",
	})
	if status != http.StatusOK {
		t.Fatalf("edit msg failed: %d", status)
	}
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/messages/"+msgDto.ID+"/reactions", ownerTok, nil, map[string]any{"emoji": "👍"})
	if status != http.StatusOK {
		t.Fatalf("reaction failed: %d", status)
	}
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/cnv_general/read-ack", ownerTok, nil, map[string]any{"read_seq": msgDto.Seq})
	if status != http.StatusOK {
		t.Fatalf("read-ack failed: %d", status)
	}
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/search?q=search_token_alpha", ownerTok, nil, nil)
	if status != http.StatusOK || !strings.Contains(string(body), msgDto.ID) {
		t.Fatalf("search failed: %d %s", status, string(body))
	}

	// 7. Attachments: JSON, multipart/form-data, chunked, and Range 206 download
	rawContent := []byte("0123456789ABCDEF")
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/attachments/upload", ownerTok, nil, map[string]any{
		"file_name":   "spec.bin",
		"mime_type":   "application/octet-stream",
		"scope_kind":  "conversation",
		"scope_id":    "cnv_general",
		"content_b64": base64.StdEncoding.EncodeToString(rawContent),
	})
	if status != http.StatusCreated {
		t.Fatalf("JSON attachment upload failed: %d %s", status, string(body))
	}
	var attDto protocol.AttachmentDto
	_ = json.Unmarshal(body, &attDto)

	// Range 206 download
	status, body, hdr = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/attachments/"+attDto.ID, ownerTok, map[string]string{"Range": "bytes=0-3"}, nil)
	if status != http.StatusPartialContent || string(body) != "0123" {
		t.Fatalf("Range download expected 206 '0123', got %d %q (ct=%s)", status, string(body), hdr.Get("Content-Type"))
	}

	// Multipart upload
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("scope_kind", "conversation")
	_ = mw.WriteField("scope_id", "cnv_general")
	fw, _ := mw.CreateFormFile("file", "hello.txt")
	_, _ = fw.Write([]byte("multipart payload"))
	_ = mw.Close()
	mpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/attachments/upload", &mpBuf)
	mpReq.Header.Set("Authorization", "Bearer "+ownerTok)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	mpResp, err := http.DefaultClient.Do(mpReq)
	if err != nil || mpResp.StatusCode != http.StatusCreated {
		t.Fatalf("multipart upload failed: resp=%v err=%v", mpResp, err)
	}
	_ = mpResp.Body.Close()

	// 8. Devices, Agent, WS EvictDevice (4003), and Reclaim 409 device_not_registered
	const devID = "dev_evict_e2e"
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/devices", ownerTok, nil, map[string]any{
		"id": devID, "display_name": "OwnerWin", "os_platform": "windows",
	})
	if status != http.StatusCreated {
		t.Fatalf("register device failed: %d", status)
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/agents", ownerTok, nil, map[string]any{
		"worker_device_id": devID,
		"core_agent_slug":  "coder",
		"handle":           "coder_bot",
		"display_name":     "CoderBot",
	})
	if status != http.StatusCreated {
		t.Fatalf("create agent failed: %d %s", status, string(body))
	}
	var agDto protocol.AgentProfileDto
	_ = json.Unmarshal(body, &agDto)

	workerWS, helloOK := dialWSAndHello(t, ts.URL, ownerTok, chnID, devID, protocol.DeviceRoleWorker)
	if helloOK.EffectiveDeviceRole != protocol.DeviceRoleWorker {
		t.Fatalf("expected worker role, got %s", helloOK.EffectiveDeviceRole)
	}

	// DELETE /devices/{id} evicts WS with 4003!
	status, _, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/devices/"+devID, ownerTok, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("delete device failed: %d", status)
	}
	readCtx, readCancel := context.WithTimeout(context.Background(), 3*time.Second)
	for {
		_, _, rErr := workerWS.Read(readCtx)
		if rErr != nil {
			if cStatus := websocket.CloseStatus(rErr); cStatus != 4003 {
				t.Fatalf("expected WS close 4003 after DELETE /devices, got %d (%v)", cStatus, rErr)
			}
			break
		}
	}
	readCancel()

	// Member reclaims deleted device ID -> owner work item for agt must return 409 device_not_registered
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/devices", memberTok, nil, map[string]any{
		"id": devID, "display_name": "MemberHijack", "os_platform": "linux",
	})
	if status != http.StatusCreated {
		t.Fatalf("member reclaim device failed: %d", status)
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/items", ownerTok, nil, map[string]any{
		"title":         "Must reject reclaimed device",
		"assignee_kind": "agent",
		"assignee_id":   agDto.ID,
	})
	if status != http.StatusConflict || !strings.Contains(string(body), `"device_not_registered"`) {
		t.Fatalf("expected 409 device_not_registered, got %d %s", status, string(body))
	}

	// 9. Work DisallowUnknownFields + Approval Decision without idempotency_key
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/items", ownerTok, nil, map[string]any{
		"title":      "Legacy Field",
		"start_date": 123,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("legacy start_date must be rejected 400, got %d", status)
	}

	// Register fresh device & agent for approval flow
	const devID2 = "dev_live_exec"
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/devices", ownerTok, nil, map[string]any{
		"id": devID2, "display_name": "LiveWorker", "os_platform": "windows",
	})
	if status != http.StatusCreated {
		t.Fatalf("register devID2 failed: %d", status)
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/agents", ownerTok, nil, map[string]any{
		"worker_device_id": devID2, "core_agent_slug": "coder", "handle": "live_coder", "display_name": "LiveCoder",
	})
	if status != http.StatusCreated {
		t.Fatalf("create ag2 failed: %d %s", status, string(body))
	}
	var ag2 protocol.AgentProfileDto
	_ = json.Unmarshal(body, &ag2)

	ws2, _ := dialWSAndHello(t, ts.URL, ownerTok, chnID, devID2, protocol.DeviceRoleWorker)

	// Create work item assigned to ag2 -> worker WS receives exec.task_assign
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/items", ownerTok, nil, map[string]any{
		"title":         "Run task with approval",
		"assignee_kind": "agent",
		"assignee_id":   ag2.ID,
	})
	if status != http.StatusCreated {
		t.Fatalf("create work item failed: %d %s", status, string(body))
	}

	readUntilOp := func(ws *websocket.Conn, targetOp string) (protocol.Frame, protocol.WireEnvelope) {
		t.Helper()
		deadlineCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for {
			_, raw, rErr := ws.Read(deadlineCtx)
			if rErr != nil {
				t.Fatalf("expected op=%s, read err=%v", targetOp, rErr)
			}
			f, env, dErr := decodeEnvelopeFrame(raw)
			if dErr == nil && env.Op == targetOp {
				return f, env
			}
		}
	}

	_, assignEnv := readUntilOp(ws2, protocol.WireOpExecTaskAssign)
	var assignPayload protocol.ExecTaskAssignPayload
	_ = protocol.DecodeEnvelopeData(assignEnv, &assignPayload)

	// Worker sends exec.approval_requested
	aprReqFrame, _ := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 77, protocol.WireFlagExpectACK, protocol.WireOpExecApprovalRequested, protocol.ExecApprovalRequestedPayload{
		ExecutionID:         assignPayload.ExecutionID,
		ChannelID:           chnID,
		ConversationID:      assignPayload.ConversationID,
		CorePermissionReqID: "perm_req_1",
		ToolName:            "fs.write",
		ParamsSummary:       map[string]json.RawMessage{"path": json.RawMessage(`"README.md"`)},
		RiskLevel:           protocol.ApprovalRiskLevelMedium,
		CreatedAt:           nowMs.Load(),
	}, false)
	if err := ws2.Write(ctx, websocket.MessageBinary, aprReqFrame); err != nil {
		t.Fatal(err)
	}
	_, aprAckEnv := readUntilOp(ws2, protocol.WireOpExecApprovalRequested)
	var aprOut protocol.ExecApprovalRequestedPayload
	_ = protocol.DecodeEnvelopeData(aprAckEnv, &aprOut)
	if aprOut.ApprovalID == nil || *aprOut.ApprovalID == "" {
		t.Fatalf("expected ApprovalID in ACK: %+v", aprOut)
	}

	// The inbox must point to the actual approval card, not simply its conversation.
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/inbox?filter=approvals", ownerTok, nil, nil)
	var pendingApprovals im.InboxResponse
	if status != http.StatusOK || json.Unmarshal(body, &pendingApprovals) != nil {
		t.Fatalf("list pending approvals: %d %s", status, body)
	}
	foundApproval := false
	for _, item := range pendingApprovals.Items {
		if item.SourceType != "approval" || item.SourceID != *aprOut.ApprovalID {
			continue
		}
		if aprOut.CardMessageID == nil || item.MessageID != *aprOut.CardMessageID ||
			item.MessageSeq <= 0 || item.ConversationID != assignPayload.ConversationID {
			t.Fatalf("approval does not point to its card: %+v", item)
		}
		foundApproval = true
	}
	if !foundApproval {
		t.Fatalf("pending approval missing from inbox: %s", body)
	}

	// REST POST /api/v1/exec/approvals/{id}/decision without idempotency_key synthesizes idem_*
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/exec/approvals/"+*aprOut.ApprovalID+"/decision", ownerTok, nil, map[string]any{
		"execution_id":           assignPayload.ExecutionID,
		"core_permission_req_id": "perm_req_1",
		"decision":               "approved",
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"idem_`) {
		t.Fatalf("approval decision REST failed: %d %s", status, string(body))
	}

	// NL Compiler + Grants + Work Views/Milestones/Dependency DAG cycle check
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/permissions/compile-nl", ownerTok, nil, map[string]any{
		"target_type": "agent",
		"target_id":   ag2.ID,
		"instruction": "Allow @member1 to chat and run_test, forbid git_push",
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"proposed_grants"`) {
		t.Fatalf("compile-nl failed: %d %s", status, string(body))
	}

	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/milestones", ownerTok, nil, map[string]any{
		"title": "M2.4 Gate", "target_date": nowMs.Load() + 7*86400_000,
	})
	if status != http.StatusCreated {
		t.Fatalf("create milestone failed: %d %s", status, string(body))
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/items", ownerTok, nil, map[string]any{"title": "Task A"})
	if status != http.StatusCreated {
		t.Fatalf("Task A failed: %d %s", status, string(body))
	}
	var taskA protocol.WorkItemDto
	_ = json.Unmarshal(body, &taskA)
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/items", ownerTok, nil, map[string]any{"title": "Task B"})
	if status != http.StatusCreated {
		t.Fatalf("Task B failed: %d %s", status, string(body))
	}
	var taskB protocol.WorkItemDto
	_ = json.Unmarshal(body, &taskB)
	status, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/dependencies", ownerTok, nil, map[string]any{
		"predecessor_id": taskA.ID, "successor_id": taskB.ID,
	})
	if status != http.StatusCreated {
		t.Fatalf("create dep A->B failed: %d", status)
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/work/dependencies", ownerTok, nil, map[string]any{
		"predecessor_id": taskB.ID, "successor_id": taskA.ID,
	})
	if status != http.StatusConflict || !strings.Contains(string(body), `"dependency_cycle_detected"`) {
		t.Fatalf("cycle B->A expected 409 dependency_cycle_detected, got %d %s", status, string(body))
	}
	status, _, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/work/views/query", ownerTok, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("work views query failed: %d", status)
	}

	// Verify M3 domain hooks fired
	m3Mu.Lock()
	if m3IMCreated == 0 || m3Approvals == 0 {
		t.Fatalf("expected M3 hooks to fire (im=%d approvals=%d)", m3IMCreated, m3Approvals)
	}
	m3Mu.Unlock()

	// 10. Advance clock past license expiry -> READONLY_EXPIRED blocks writes, allows reads
	nowMs.Add(31 * 86400_000)
	expiredOwnerTkt, err := srv.AuthProvider().MintChannelTicket(ctx, auth.Principal{
		UserID:      ownerID,
		Handle:      "owner1",
		DisplayName: "owner1",
	}, protocol.ChannelTicketRequest{ChannelID: chnID})
	if err != nil {
		t.Fatal(err)
	}
	expiredOwnerTok := expiredOwnerTkt.TicketJWT
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/cnv_general/messages", expiredOwnerTok, nil, map[string]any{
		"body_text": "blocked by readonly_expired",
	})
	if status != http.StatusForbidden || !strings.Contains(string(body), `"readonly_expired"`) {
		t.Fatalf("expired write expected 403 readonly_expired, got %d %s", status, string(body))
	}
	status, _, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", expiredOwnerTok, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("expired read expected 200, got %d", status)
	}
	_ = hex.EncodeToString(licPub)
}

type imHookFunc func(ctx context.Context, msg protocol.MessageDto)

func (f imHookFunc) OnMessageCreated(ctx context.Context, msg protocol.MessageDto) { f(ctx, msg) }

type workHookFunc func(ctx context.Context, apr protocol.ApprovalRequestDto)

func (f workHookFunc) OnApprovalRequested(ctx context.Context, apr protocol.ApprovalRequestDto) {
	f(ctx, apr)
}
func (f workHookFunc) OnWorkItemChanged(context.Context, protocol.WorkItemDto, bool, *string) {}

type rtcSignalFunc func(ctx context.Context, channelID, userID, deviceID string, payload protocol.RtcSignalPayload) error

func (f rtcSignalFunc) HandleRtcSignal(ctx context.Context, channelID, userID, deviceID string, payload protocol.RtcSignalPayload) error {
	return f(ctx, channelID, userID, deviceID, payload)
}

func TestSelfhostAirGappedEnterpriseFirstUserOwnerAndQuota(t *testing.T) {
	ctx := context.Background()
	nowMs := int64(1795762800000)
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "airgap.db"))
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
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		Mode:    protocol.HostModeSelfhost,
		Store:   st,
		Gate:    gate,
		DataDir: tmpDir,
		Clock:   func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	chnID := "chn_01AIRGAPHTTP"
	exp := nowMs + 30*license.DayMillis
	lic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         chnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierEnterpriseCustom,
		MaxMembers:        3,
		MaxWorkerDevices:  5,
		RelayEnabled:      true,
		AllowLocalAuth:    true,
		GraceDays:         30,
		IssuedAt:          nowMs,
		ExpiresAt:         &exp,
	}, licPriv, "off_k1")
	if err != nil {
		t.Fatal(err)
	}

	status, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/activate", "", nil, map[string]any{
		"mode":            "offline_license",
		"channel_id":      chnID,
		"name":            "AirGap HTTP",
		"offline_license": lic,
	})
	if status != http.StatusOK {
		t.Fatalf("setup/activate failed: %d %s", status, string(body))
	}
	var actResp protocol.SetupActivateResponse
	_ = json.Unmarshal(body, &actResp)
	if actResp.Channel.OwnerUserID != "" || actResp.Policy.CurrentMembers != 0 {
		t.Fatalf("expected unclaimed channel with 0 members, got owner=%q members=%d", actResp.Channel.OwnerUserID, actResp.Policy.CurrentMembers)
	}

	reg := func(handle, email string) (int, protocol.AuthResponse, []byte) {
		stCode, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
			"handle": handle, "email": email, "password": "Password123!", "display_name": handle,
		})
		var ar protocol.AuthResponse
		_ = json.Unmarshal(b, &ar)
		return stCode, ar, b
	}

	stAlice, alice, _ := reg("alice", "alice@airgap.dev")
	if stAlice != http.StatusCreated {
		t.Fatalf("register alice failed: %d", stAlice)
	}
	status, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/channel", alice.AccessToken, nil, map[string]any{
		"name": "Alice Owned",
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"Alice Owned"`) {
		t.Fatalf("alice PATCH /channel expected 200, got %d %s", status, string(body))
	}
	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/roles", alice.AccessToken, nil, map[string]any{
		"name":        "Reviewer",
		"permissions": map[string]any{"chat_access": []string{"send"}},
	})
	if status != http.StatusCreated {
		t.Fatalf("alice POST /roles expected 201, got %d %s", status, string(body))
	}

	stBob, bob, _ := reg("bob", "bob@airgap.dev")
	if stBob != http.StatusCreated {
		t.Fatalf("register bob failed: %d", stBob)
	}
	status, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/channel", bob.AccessToken, nil, map[string]any{
		"name": "Bob Hijack",
	})
	if status != http.StatusForbidden {
		t.Fatalf("bob PATCH /channel expected 403, got %d %s", status, string(body))
	}

	stCarol, _, _ := reg("carol", "carol@airgap.dev")
	if stCarol != http.StatusCreated {
		t.Fatalf("register carol (3rd) expected 201, got %d", stCarol)
	}
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channel", alice.AccessToken, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /channel failed: %d %s", status, string(body))
	}
	var chInfo protocol.ChannelGetResponse
	_ = json.Unmarshal(body, &chInfo)
	if chInfo.Channel.OwnerUserID != alice.User.ID || chInfo.Policy.CurrentMembers != 3 {
		t.Fatalf("expected owner=%s members=3, got owner=%s members=%d", alice.User.ID, chInfo.Channel.OwnerUserID, chInfo.Policy.CurrentMembers)
	}

	stDave, _, daveBody := reg("dave", "dave@airgap.dev")
	if stDave != http.StatusForbidden || !strings.Contains(string(daveBody), `"member_quota_exceeded"`) {
		t.Fatalf("4th user dave expected 403 member_quota_exceeded, got %d %s", stDave, string(daveBody))
	}
}

func TestSelfhostChunkedAttachmentUploadAndValidation(t *testing.T) {
	ctx := context.Background()
	nowMs := int64(1795762800000)
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "chunked.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	licPub, licPriv, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: licPub,
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		Mode:    protocol.HostModeSelfhost,
		Store:   st,
		Gate:    gate,
		DataDir: tmpDir,
		Clock:   func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	chnID := "chn_01CHUNKED"
	rawLic := signRawLicenseWithExtraField(t, licPriv, chnID, gate.InstancePubkeyHex(), true, nowMs+30*86400_000)
	status, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/activate", "", nil, map[string]any{
		"mode":            "offline_license",
		"channel_id":      chnID,
		"name":            "Chunked Channel",
		"offline_license": json.RawMessage(rawLic),
	})
	if status != http.StatusOK {
		t.Fatalf("activate failed: %d %s", status, string(body))
	}

	status, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
		"handle": "uploader", "email": "uploader@local.dev", "password": "Password123!", "display_name": "Uploader",
	})
	if status != http.StatusCreated {
		t.Fatalf("register failed: %d %s", status, string(body))
	}
	var ar protocol.AuthResponse
	_ = json.Unmarshal(body, &ar)
	tok := ar.AccessToken

	doOctet := func(headers map[string]string, payload []byte) (int, []byte, http.Header) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/attachments/upload", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/octet-stream")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b, resp.Header
	}

	// Missing X-Upload-Id on complete/chunk and unknown X-Upload-Action must return 400 validation_error
	status, body, _ = doOctet(map[string]string{"X-Upload-Action": "complete"}, nil)
	if status != http.StatusBadRequest || !strings.Contains(string(body), `"validation_error"`) {
		t.Fatalf("complete without upload_id expected 400 validation_error, got %d %s", status, string(body))
	}
	status, body, _ = doOctet(map[string]string{"X-Upload-Action": "chunk"}, []byte("abc"))
	if status != http.StatusBadRequest || !strings.Contains(string(body), `"validation_error"`) {
		t.Fatalf("chunk without upload_id expected 400 validation_error, got %d %s", status, string(body))
	}
	status, body, _ = doOctet(map[string]string{"X-Upload-Action": "unknown_op"}, []byte("abc"))
	if status != http.StatusBadRequest || !strings.Contains(string(body), `"validation_error"`) {
		t.Fatalf("unknown X-Upload-Action expected 400 validation_error, got %d %s", status, string(body))
	}

	// 1) Explicit init -> 2 Content-Range chunks -> complete
	status, body, _ = doOctet(map[string]string{
		"X-Upload-Action": "init",
		"X-Total-Size":    "16",
		"X-Scope-Kind":    "conversation",
		"X-Scope-ID":      "cnv_general",
		"X-File-Name":     "chunked.bin",
		"X-Mime-Type":     "application/octet-stream",
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("init failed: %d %s", status, string(body))
	}
	var initOut struct {
		UploadID      string `json:"upload_id"`
		ReceivedBytes int64  `json:"received_bytes"`
		TotalSize     int64  `json:"total_size"`
	}
	_ = json.Unmarshal(body, &initOut)
	if initOut.UploadID == "" || initOut.TotalSize != 16 {
		t.Fatalf("unexpected init response: %+v", initOut)
	}

	status, body, _ = doOctet(map[string]string{
		"X-Upload-Action": "chunk",
		"X-Upload-Id":     initOut.UploadID,
		"Content-Range":   "bytes 0-7/16",
	}, []byte("01234567"))
	if status != http.StatusOK || !strings.Contains(string(body), `"received_bytes":8`) {
		t.Fatalf("chunk 1 failed: %d %s", status, string(body))
	}

	status, body, _ = doOctet(map[string]string{
		"X-Upload-Id":   initOut.UploadID,
		"Content-Range": "bytes 8-15/16",
	}, []byte("89ABCDEF"))
	if status != http.StatusOK || !strings.Contains(string(body), `"received_bytes":16`) {
		t.Fatalf("chunk 2 failed: %d %s", status, string(body))
	}

	status, body, _ = doOctet(map[string]string{
		"X-Upload-Action": "complete",
		"X-Upload-Id":     initOut.UploadID,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("complete failed: %d %s", status, string(body))
	}
	var att protocol.AttachmentDto
	_ = json.Unmarshal(body, &att)

	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/attachments/"+att.ID, tok, nil, nil)
	if status != http.StatusOK || string(body) != "0123456789ABCDEF" {
		t.Fatalf("full download mismatch: %d %q", status, string(body))
	}
	status, body, hdr := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/attachments/"+att.ID, tok, map[string]string{"Range": "bytes=4-11"}, nil)
	if status != http.StatusPartialContent || string(body) != "456789AB" || hdr.Get("Content-Range") != "bytes 4-11/16" {
		t.Fatalf("Range 206 mismatch: %d %q cr=%q", status, string(body), hdr.Get("Content-Range"))
	}

	// 2) Auto-complete on final chunk via X-Auto-Complete: true
	status, body, _ = doOctet(map[string]string{
		"X-Upload-Action": "init",
		"X-Total-Size":    "10",
		"X-Scope-Kind":    "conversation",
		"X-Scope-ID":      "cnv_general",
		"X-File-Name":     "auto.txt",
		"X-Mime-Type":     "text/plain",
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("auto init failed: %d %s", status, string(body))
	}
	_ = json.Unmarshal(body, &initOut)

	status, body, _ = doOctet(map[string]string{
		"X-Upload-Id":     initOut.UploadID,
		"Content-Range":   "bytes 0-9/10",
		"X-Auto-Complete": "true",
	}, []byte("AUTOCOMP10"))
	if status != http.StatusCreated {
		t.Fatalf("auto-complete chunk failed: %d %s", status, string(body))
	}
	var autoAtt protocol.AttachmentDto
	_ = json.Unmarshal(body, &autoAtt)
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/attachments/"+autoAtt.ID, tok, nil, nil)
	if status != http.StatusOK || string(body) != "AUTOCOMP10" {
		t.Fatalf("auto-complete download mismatch: %d %q", status, string(body))
	}
}

func TestRefreshingAuthProviderHonorsSyntheticClock(t *testing.T) {
	ctx := context.Background()
	// Use a synthetic timestamp in the past (year 2020) relative to wall clock,
	// so wall-clock time.Now() would erroneously reject the token as expired.
	nowMs := new(atomic.Int64)
	nowMs.Store(1600000000000)

	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "clock.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	offKey, err := auth.GenerateSigningKey("off_clock_kid")
	if err != nil {
		t.Fatal(err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		Clock: nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}

	const officialIss = "https://official.clock.test"
	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		Mode:           protocol.HostModeSelfhost,
		Store:          st,
		Gate:           gate,
		OfficialIssuer: officialIss,
		OfficialJWKS:   []auth.JWK{offKey.ExtendedJWK()},
		DataDir:        tmpDir,
		Clock:          nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	chnID := "chn_01CLOCK"
	status, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/activate", "", nil, map[string]any{
		"mode":       "official_bind",
		"channel_id": chnID,
		"name":       "Clock Channel",
	})
	if status != http.StatusOK {
		t.Fatalf("activate failed: %d %s", status, string(body))
	}

	// Mint an Official ChannelTicket valid for 60s at synthetic clock t0
	nowSec := nowMs.Load() / 1000
	tktJWT, err := auth.SignJWT(offKey, auth.TokenClaims{
		Iss: officialIss,
		Sub: "usr_clock_user",
		Aud: chnID,
		IAT: nowSec,
		Exp: nowSec + 60,
		JTI: "jti_clock_1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Valid at synthetic t0 (even though wall clock is years in the future)
	p, err := srv.AuthProvider().AuthenticateChannelTicket(ctx, tktJWT, chnID)
	if err != nil || p.UserID != "usr_clock_user" {
		t.Fatalf("expected ticket valid at synthetic clock t0, got p=%+v err=%v", p, err)
	}

	// Advance synthetic clock 61s past exp -> must fail with expired token
	nowMs.Store((nowSec + 61) * 1000)
	if _, err := srv.AuthProvider().AuthenticateChannelTicket(ctx, tktJWT, chnID); err == nil {
		t.Fatalf("expected ticket rejected after advancing synthetic clock past exp")
	}
	status, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", tktJWT, nil, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("expected HTTP 401 for expired ChannelTicket under synthetic clock, got %d %s", status, string(body))
	}
}
