package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func doAvatarJSONReq(
	t *testing.T,
	method, url, token string,
	body any,
) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do req %s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func TestChannelAvatarUploadPermissionsRetrievalAndWSBroadcast(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "channel_avatar.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{OfficialLicensePubkey: pub})
	if err != nil {
		t.Fatalf("license gate: %v", err)
	}
	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8098",
		DataDir:     tmpDir,
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Activate selfhost channel & register Owner (first user) + regular Member
	chnID := protocol.NewID(protocol.IdPrefixChannel)
	nowMs := time.Now().UnixMilli()
	exp := nowMs + 30*license.DayMillis
	lic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         chnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierEnterpriseCustom,
		MaxMembers:        10,
		MaxWorkerDevices:  5,
		RelayEnabled:      true,
		AllowLocalAuth:    true,
		GraceDays:         30,
		IssuedAt:          nowMs,
		ExpiresAt:         &exp,
	}, priv, "off_k1")
	if err != nil {
		t.Fatalf("sign license: %v", err)
	}
	code, body := doAvatarJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/activate", "", map[string]any{
		"mode":            "offline_license",
		"channel_id":      chnID,
		"name":            "Icon Sync Space",
		"offline_license": lic,
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("setup/activate failed: status=%d body=%s", code, string(body))
	}

	code, ownerBody := doAvatarJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", map[string]any{
		"handle":       "owner_icon",
		"email":        "owner_icon@example.com",
		"display_name": "Owner Icon",
		"password":     "SuperSecret123!",
		"device_id":    "dev_owner_icon",
		"client_kind":  "mygo_desktop",
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("register owner failed: status=%d body=%s", code, string(ownerBody))
	}
	var ownerAuth struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(ownerBody, &ownerAuth); err != nil || ownerAuth.AccessToken == "" {
		t.Fatalf("decode owner auth resp: err=%v body=%s", err, string(ownerBody))
	}
	ownerTok := ownerAuth.AccessToken

	// Create invite & join regular member
	code, invBody := doAvatarJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/invites", ownerTok, map[string]any{
		"base_role": "member",
		"max_uses":  5,
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create invite failed: %d %s", code, string(invBody))
	}
	var invResp struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(invBody, &invResp)

	code, regBody := doAvatarJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", map[string]any{
		"handle":       "member_icon",
		"email":        "member_icon@example.com",
		"display_name": "Member Icon",
		"password":     "MemberPass123!",
		"invite_code":  invResp.Code,
		"device_id":    "dev_member_icon",
		"client_kind":  "mygo_desktop",
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("register member failed: %d %s", code, string(regBody))
	}
	var memAuth struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(regBody, &memAuth)
	memberTok := memAuth.AccessToken

	// 2. Connect member over real /api/v1/ws/ticket -> /ws/v1 + ctrl.hello
	code, tktBody := doAvatarJSONReq(t, http.MethodPost, ts.URL+"/api/v1/ws/ticket", memberTok, nil)
	if code != http.StatusOK {
		t.Fatalf("ws/ticket failed: %d %s", code, string(tktBody))
	}
	var tktResp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(tktBody, &tktResp)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1?ws_ticket=" + tktResp.Ticket
	wsCtx, wsCancel := context.WithTimeout(ctx, 10*time.Second)
	defer wsCancel()
	wsConn, _, err := websocket.Dial(wsCtx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "done")

	helloRaw, err := protocol.EncodeJSONFrame(
		protocol.WireChannelCtrl,
		protocol.WireFrameKindJSONEvent,
		1,
		protocol.WireFlagExpectACK,
		protocol.WireOpCtrlHello,
		protocol.CtrlHelloPayload{
			Token:         memberTok,
			ClientKind:    protocol.ClientKindMygoDesktop,
			DeviceID:      "dev_member_icon",
			DeviceRole:    protocol.DeviceRoleViewer,
			Subscriptions: []protocol.ConversationSyncCursor{},
		},
		false,
	)
	if err != nil {
		t.Fatalf("encode ctrl.hello: %v", err)
	}
	if err := wsConn.Write(wsCtx, websocket.MessageBinary, helloRaw); err != nil {
		t.Fatalf("write ctrl.hello: %v", err)
	}

	// Wait for ctrl.hello_ok
	_, ackBytes, err := wsConn.Read(wsCtx)
	if err != nil {
		t.Fatalf("read hello_ok: %v", err)
	}
	ackFrame, err := protocol.DecodeFrame(ackBytes)
	if err != nil {
		t.Fatalf("decode hello_ok frame: %v", err)
	}
	ackEnv, err := protocol.DecodeEnvelope(ackFrame.Payload)
	if err != nil || ackEnv.Op != protocol.WireOpCtrlHelloOk {
		t.Fatalf("expected ctrl.hello_ok, got op=%q err=%v", ackEnv.Op, err)
	}

	// 3. Regular member MUST be rejected (403) when trying to upload channel avatar
	pngBytes := makeTestPNG(t, 64, 64, color.RGBA{R: 30, G: 144, B: 255, A: 255})
	reqMem, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/channel/avatar", bytes.NewReader(pngBytes))
	reqMem.Header.Set("Authorization", "Bearer "+memberTok)
	reqMem.Header.Set("Content-Type", "image/png")
	respMem, err := http.DefaultClient.Do(reqMem)
	if err != nil {
		t.Fatalf("member avatar upload req: %v", err)
	}
	respMem.Body.Close()
	if respMem.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for member channel avatar upload, got %d", respMem.StatusCode)
	}

	// 4. SVG/XSS payload MUST be rejected even for owner
	reqSVG, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/channel/avatar", strings.NewReader(`<svg onload="alert(1)"></svg>`))
	reqSVG.Header.Set("Authorization", "Bearer "+ownerTok)
	reqSVG.Header.Set("Content-Type", "image/svg+xml")
	respSVG, err := http.DefaultClient.Do(reqSVG)
	if err != nil {
		t.Fatalf("svg avatar req: %v", err)
	}
	respSVG.Body.Close()
	if respSVG.StatusCode != http.StatusBadRequest && respSVG.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 400/415 for SVG channel avatar, got %d", respSVG.StatusCode)
	}

	// 5. Owner uploads valid PNG channel icon -> 200 OK + stored + served + WS broadcast
	reqOwn, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/channel/avatar", bytes.NewReader(pngBytes))
	reqOwn.Header.Set("Authorization", "Bearer "+ownerTok)
	reqOwn.Header.Set("Content-Type", "image/png")
	respOwn, err := http.DefaultClient.Do(reqOwn)
	if err != nil {
		t.Fatalf("owner avatar upload req: %v", err)
	}
	ownBody, _ := io.ReadAll(respOwn.Body)
	respOwn.Body.Close()
	if respOwn.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for owner channel avatar upload, got %d: %s", respOwn.StatusCode, string(ownBody))
	}
	var upResp struct {
		AvatarURL string              `json:"avatar_url"`
		Channel   protocol.ChannelDto `json:"channel"`
	}
	if err := json.Unmarshal(ownBody, &upResp); err != nil {
		t.Fatalf("decode upload resp: %v", err)
	}
	if !strings.HasPrefix(upResp.AvatarURL, "/api/v1/media/avatars/") {
		t.Fatalf("expected /api/v1/media/avatars/... url, got %q", upResp.AvatarURL)
	}
	if upResp.Channel.AvatarURL == nil || *upResp.Channel.AvatarURL != upResp.AvatarURL {
		t.Fatalf("expected channel.avatar_url=%q, got %v", upResp.AvatarURL, upResp.Channel.AvatarURL)
	}

	// 6. Verify GET /api/v1/channel persists avatar_url
	code, chBody := doAvatarJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channel", memberTok, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/channel failed: %d %s", code, string(chBody))
	}
	var chResp protocol.ChannelGetResponse
	if err := json.Unmarshal(chBody, &chResp); err != nil {
		t.Fatalf("decode channel resp: %v", err)
	}
	if chResp.Channel.AvatarURL == nil || *chResp.Channel.AvatarURL != upResp.AvatarURL {
		t.Fatalf("expected persisted channel.avatar_url=%q, got %v", upResp.AvatarURL, chResp.Channel.AvatarURL)
	}

	// 7. Verify media endpoint serves the uploaded channel icon bytes
	imgResp, err := http.Get(ts.URL + upResp.AvatarURL)
	if err != nil {
		t.Fatalf("GET avatar media: %v", err)
	}
	imgBytes, _ := io.ReadAll(imgResp.Body)
	imgResp.Body.Close()
	if imgResp.StatusCode != http.StatusOK || len(imgBytes) == 0 {
		t.Fatalf("expected 200 non-empty avatar media, got %d len=%d", imgResp.StatusCode, len(imgBytes))
	}

	// 8. Verify online member receives real-time WS channel.updated event with the new avatar_url
	gotChannelUpdated := false
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		rCtx, rCancel := context.WithDeadline(ctx, deadline)
		_, msgBytes, rErr := wsConn.Read(rCtx)
		rCancel()
		if rErr != nil {
			t.Fatalf("reading WS for channel.updated: %v", rErr)
		}
		f, dErr := protocol.DecodeFrame(msgBytes)
		if dErr != nil {
			continue
		}
		env, eErr := protocol.DecodeEnvelope(f.Payload)
		if eErr != nil {
			continue
		}
		if env.Op == "channel.updated" {
			var payload struct {
				Channel protocol.ChannelDto `json:"channel"`
			}
			if json.Unmarshal(env.Data, &payload) == nil &&
				payload.Channel.AvatarURL != nil &&
				*payload.Channel.AvatarURL == upResp.AvatarURL {
				gotChannelUpdated = true
				break
			}
		}
	}
	if !gotChannelUpdated {
		t.Fatal("did not receive real-time WS channel.updated event with new avatar_url")
	}

	// 9. Verify PATCH /api/v1/conversations/{id} broadcasts real-time conversation.updated to online member
	code, convsBody := doAvatarJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", ownerTok, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/conversations failed: %d %s", code, string(convsBody))
	}
	var convsResp struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	_ = json.Unmarshal(convsBody, &convsResp)
	if len(convsResp.Items) == 0 {
		t.Fatal("expected at least 1 default conversation")
	}
	convID := convsResp.Items[0].ID
	for path, body := range map[string]map[string]any{
		"pin": {"pinned": true}, "notification-pref": {"preference": "muted"},
	} {
		status, data := doAvatarJSONReq(t, http.MethodPut, ts.URL+"/api/v1/conversations/"+convID+"/"+path, ownerTok, body)
		if status != http.StatusOK {
			t.Fatalf("set owner %s: %d %s", path, status, data)
		}
	}
	code, patchConvBody := doAvatarJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/"+convID, ownerTok, map[string]any{
		"title": "核心协作主群",
		"topic": "全端实时同步公告",
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/conversations/%s failed: %d %s", convID, code, string(patchConvBody))
	}

	var ownerView protocol.ConversationDto
	if err := json.Unmarshal(patchConvBody, &ownerView); err != nil || !ownerView.Pinned || !ownerView.Muted {
		t.Fatalf("owner preferences missing from HTTP response: %s", patchConvBody)
	}
	gotConvUpdated := false
	deadline2 := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline2) {
		rCtx, rCancel := context.WithDeadline(ctx, deadline2)
		_, msgBytes, rErr := wsConn.Read(rCtx)
		rCancel()
		if rErr != nil {
			t.Fatalf("reading WS for conversation.updated: %v", rErr)
		}
		f, dErr := protocol.DecodeFrame(msgBytes)
		if dErr != nil {
			continue
		}
		env, eErr := protocol.DecodeEnvelope(f.Payload)
		if eErr != nil {
			continue
		}
		if env.Op == "conversation.updated" {
			var payload struct {
				Conversation struct {
					protocol.ConversationDto
					Topic string `json:"topic"`
				} `json:"conversation"`
			}
			if json.Unmarshal(env.Data, &payload) == nil &&
				payload.Conversation.ID == convID &&
				payload.Conversation.Title == "核心协作主群" {
				c := payload.Conversation
				if c.Pinned || c.Muted || c.NotificationPref != nil || c.ReadSeq != 0 || c.MentionUnread != 0 {
					t.Fatalf("received owner's private state: %+v", c)
				}
				gotConvUpdated = true
				break
			}
		}
	}
	if !gotConvUpdated {
		t.Fatal("did not receive real-time WS conversation.updated event after PATCH /api/v1/conversations/{id}")
	}

	// 10. Verify POST /api/v1/conversations/{id}/avatar uploads group icon and serves it
	reqGrpAv, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/avatar", bytes.NewReader(pngBytes))
	reqGrpAv.Header.Set("Authorization", "Bearer "+ownerTok)
	reqGrpAv.Header.Set("Content-Type", "image/png")
	respGrpAv, err := http.DefaultClient.Do(reqGrpAv)
	if err != nil {
		t.Fatalf("POST conversation avatar: %v", err)
	}
	grpAvBody, _ := io.ReadAll(respGrpAv.Body)
	respGrpAv.Body.Close()
	if respGrpAv.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for conversation avatar upload, got %d: %s", respGrpAv.StatusCode, string(grpAvBody))
	}
	var grpAvResp struct {
		AvatarURL    string                   `json:"avatar_url"`
		Conversation protocol.ConversationDto `json:"conversation"`
	}
	if err := json.Unmarshal(grpAvBody, &grpAvResp); err != nil || !strings.HasPrefix(grpAvResp.AvatarURL, "/api/v1/media/avatars/") ||
		grpAvResp.Conversation.ID != convID || grpAvResp.Conversation.AvatarURL == nil || *grpAvResp.Conversation.AvatarURL != grpAvResp.AvatarURL || grpAvResp.Conversation.UpdatedAt <= ownerView.UpdatedAt {
		t.Fatalf("avatar and conversation revision diverged: %+v, %v", grpAvResp, err)
	}

	upload := func(want int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, reqGrpAv.URL.String(), bytes.NewReader(pngBytes))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = reqGrpAv.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("upload: got %d, want %d", resp.StatusCode, want)
		}
	}
	upload(http.StatusOK)
	avatars, err := st.ListMediaAvatarsByUser(ctx, "conv:"+convID)
	if err != nil || len(avatars) != 1 || grpAvResp.AvatarURL == "/api/v1/media/avatars/"+avatars[0].ID {
		t.Fatalf("expected only replacement avatar: %v, %v", avatars, err)
	}
	if code, _ := doAvatarJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/"+convID, ownerTok, map[string]any{"archived": true}); code != http.StatusOK {
		t.Fatalf("archive: %d", code)
	}
	upload(http.StatusForbidden)
	remaining, err := st.ListMediaAvatarsByUser(ctx, "conv:"+convID)
	if err != nil || len(remaining) != 1 || remaining[0].ID != avatars[0].ID {
		t.Fatalf("denied avatar upload changed storage: %v, %v", remaining, err)
	}
}
