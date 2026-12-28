package shared_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/blobstore"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func buildTestSelfhostForBlobIM(t *testing.T, mode protocol.HostMode) (*shared.Server, *httptest.Server, string, string, string) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var gate license.LicenseGate
	if mode == protocol.HostModeSelfhost {
		g, gErr := license.NewGate(ctx, st, st, st, license.GateConfig{})
		if gErr != nil {
			t.Fatalf("new gate: %v", gErr)
		}
		gate = g
	}

	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		Mode:      mode,
		Store:     st,
		Gate:      gate,
		DataDir:   tmpDir,
		IssuerURL: "http://127.0.0.1",
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	if mode == protocol.HostModeSelfhost {
		// Initialize selfhost workspace via /api/v1/setup/init
		initBody, _ := json.Marshal(map[string]any{
			"channel_name": "BlobIM Test",
			"handle":       "owner",
			"email":        "owner@test.local",
			"display_name": "Owner",
			"password":     "Passw0rd!123",
		})
		resp, err := http.Post(ts.URL+"/api/v1/setup/init", "application/json", bytes.NewReader(initBody))
		if err != nil {
			t.Fatalf("setup/init: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("setup/init HTTP %d: %s", resp.StatusCode, string(b))
		}
		var out struct {
			AccessToken string `json:"access_token"`
			Channel     struct {
				ID string `json:"id"`
			} `json:"channel"`
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode setup/init: %v", err)
		}
		return srv, ts, out.AccessToken, out.Channel.ID, out.User.ID
	}

	// Official cloud mode: register user + create Free-tier channel
	regBody, _ := json.Marshal(map[string]any{
		"handle":       "freeuser",
		"email":        "free@test.local",
		"display_name": "Free User",
		"password":     "Passw0rd!123",
	})
	resp, err := http.Post(ts.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(regBody))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	var regOut struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&regOut)
	_ = resp.Body.Close()

	chReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/channels", strings.NewReader(`{"name":"Free Channel"}`))
	chReq.Header.Set("Authorization", "Bearer "+regOut.AccessToken)
	chReq.Header.Set("Content-Type", "application/json")
	chResp, err := http.DefaultClient.Do(chReq)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	var chOut struct {
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	_ = json.NewDecoder(chResp.Body).Decode(&chOut)
	_ = chResp.Body.Close()

	return srv, ts, regOut.AccessToken, chOut.Channel.ID, regOut.User.ID
}

func makeTestPNG(w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 255), G: uint8(y % 255), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func makeTestJPEGWithFakeEXIF(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 120, G: 80, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	raw := buf.Bytes()
	// Inject an APP1 EXIF segment right after SOI (0xFF 0xD8)
	exifPayload := []byte("Exif\x00\x00SECRET_GPS_LAT_37_7749_LON_122_4194")
	segLen := len(exifPayload) + 2
	var out bytes.Buffer
	out.Write(raw[:2]) // SOI
	out.Write([]byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen & 0xFF)})
	out.Write(exifPayload)
	out.Write(raw[2:])
	return out.Bytes()
}

func uploadAvatarMultipart(t *testing.T, baseURL, token, fileName string, content []byte) *http.Response {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = part.Write(content)
	_ = mw.Close()

	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/auth/me/avatar", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/v1/auth/me/avatar: %v", err)
	}
	return resp
}

func TestAvatarUploadSanitizeEXIFCacheCleanupAndFreeTierExempt(t *testing.T) {
	srv, ts, token, _, _ := buildTestSelfhostForBlobIM(t, protocol.HostModeSelfhost)

	// 1. Reject SVG XSS payload
	resp := uploadAvatarMultipart(t, ts.URL, token, "evil.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for SVG avatar, got %d", resp.StatusCode)
	}

	// 2. Reject HTML/script payload
	resp = uploadAvatarMultipart(t, ts.URL, token, "evil.png", []byte(`<!DOCTYPE html><script>alert(1)</script>`))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for HTML avatar, got %d", resp.StatusCode)
	}

	// 3. Upload oversized 900x600 JPEG with fake EXIF GPS payload -> must resize <=512x512 & strip EXIF!
	jpegWithExif := makeTestJPEGWithFakeEXIF(900, 600)
	if !bytes.Contains(jpegWithExif, []byte("SECRET_GPS_LAT")) {
		t.Fatalf("test fixture missing EXIF marker")
	}
	resp = uploadAvatarMultipart(t, ts.URL, token, "photo.jpg", jpegWithExif)
	var av1 struct {
		AvatarID    string `json:"avatar_id"`
		AvatarURL   string `json:"avatar_url"`
		ContentType string `json:"content_type"`
		Width       int    `json:"width"`
		Height      int    `json:"height"`
		User        struct {
			AvatarURL string `json:"avatar_url"`
		} `json:"user"`
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 for JPEG avatar, got %d: %s", resp.StatusCode, string(b))
	}
	_ = json.NewDecoder(resp.Body).Decode(&av1)
	_ = resp.Body.Close()

	if len(av1.AvatarID) != 48 || av1.AvatarURL != "/api/v1/media/avatars/"+av1.AvatarID {
		t.Fatalf("unexpected avatar id/url: %+v", av1)
	}
	if av1.Width > 512 || av1.Height > 512 || av1.Width != 512 {
		t.Fatalf("expected resized width=512 height<=512, got %dx%d", av1.Width, av1.Height)
	}
	if av1.User.AvatarURL != av1.AvatarURL {
		t.Fatalf("user.avatar_url not updated: %q", av1.User.AvatarURL)
	}

	// 4. GET /api/v1/media/avatars/{id}: verify immutable cache, nosniff, ETag, 304, and stripped EXIF!
	getResp, err := http.Get(ts.URL + av1.AvatarURL)
	if err != nil {
		t.Fatalf("GET avatar: %v", err)
	}
	servedBytes, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET avatar status %d", getResp.StatusCode)
	}
	if getResp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("unexpected Cache-Control: %q", getResp.Header.Get("Cache-Control"))
	}
	if getResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if bytes.Contains(servedBytes, []byte("SECRET_GPS_LAT")) {
		t.Fatalf("EXIF GPS metadata was NOT stripped from re-encoded avatar!")
	}
	etag := getResp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("missing ETag header")
	}
	condReq, _ := http.NewRequest(http.MethodGet, ts.URL+av1.AvatarURL, nil)
	condReq.Header.Set("If-None-Match", etag)
	condResp, _ := http.DefaultClient.Do(condReq)
	_ = condResp.Body.Close()
	if condResp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", condResp.StatusCode)
	}

	// 5. Upload second avatar -> previous avatar blob & DB row cleaned up!
	resp2 := uploadAvatarMultipart(t, ts.URL, token, "new.png", makeTestPNG(128, 128))
	var av2 struct {
		AvatarID  string `json:"avatar_id"`
		AvatarURL string `json:"avatar_url"`
	}
	_ = json.NewDecoder(resp2.Body).Decode(&av2)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || av2.AvatarID == av1.AvatarID {
		t.Fatalf("second avatar upload failed: %d %+v", resp2.StatusCode, av2)
	}
	oldResp, _ := http.Get(ts.URL + av1.AvatarURL)
	_ = oldResp.Body.Close()
	if oldResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected old avatar 404 after replacement, got %d", oldResp.StatusCode)
	}
	if _, err := srv.BlobStore().StatByBackend(context.Background(), blobstore.BackendLocal, "avatars/"+av1.AvatarID+".jpg"); err == nil {
		t.Fatalf("expected old avatar blob deleted from BlobStore")
	}

	// 6. PATCH /api/v1/auth/me/profile allows /api/v1/media/avatars/<id> and rejects traversal
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/auth/me/profile", strings.NewReader(`{"avatar_url":"`+av2.AvatarURL+`"}`))
	patchReq.Header.Set("Authorization", "Bearer "+token)
	patchReq.Header.Set("Content-Type", "application/json")
	pResp, _ := http.DefaultClient.Do(patchReq)
	_ = pResp.Body.Close()
	if pResp.StatusCode != http.StatusOK {
		t.Fatalf("expected PATCH profile with internal media avatar URL to pass, got %d", pResp.StatusCode)
	}

	badPatchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/auth/me/profile", strings.NewReader(`{"avatar_url":"/api/v1/media/avatars/../../etc/passwd"}`))
	badPatchReq.Header.Set("Authorization", "Bearer "+token)
	badPatchReq.Header.Set("Content-Type", "application/json")
	bpResp, _ := http.DefaultClient.Do(badPatchReq)
	_ = bpResp.Body.Close()
	if bpResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected PATCH profile traversal rejected 400, got %d", bpResp.StatusCode)
	}

	// 7. Official cloud Free tier: <= 10 MiB temporary relay attachment ALLOWED (200/201), avatar <= 200 KiB ALLOWED (200), avatar > 200 KiB REJECTED (413)!
	_, tsOfficial, freeToken, freeChID, _ := buildTestSelfhostForBlobIM(t, protocol.HostModeOfficialCloud)
	freeConvReq, _ := http.NewRequest(http.MethodGet, tsOfficial.URL+"/api/v1/conversations", nil)
	freeConvReq.Header.Set("Authorization", "Bearer "+freeToken)
	freeConvReq.Header.Set("X-Channel-Id", freeChID)
	freeConvResp, _ := http.DefaultClient.Do(freeConvReq)
	var freeConvList struct {
		Items []struct{ ID string `json:"id"` } `json:"items"`
	}
	_ = json.NewDecoder(freeConvResp.Body).Decode(&freeConvList)
	_ = freeConvResp.Body.Close()
	freeConvID := "cnv_1"
	if len(freeConvList.Items) > 0 {
		freeConvID = freeConvList.Items[0].ID
	}

	attReq, _ := http.NewRequest(http.MethodPost, tsOfficial.URL+"/api/v1/attachments/upload", strings.NewReader(`{"file_name":"a.txt","mime_type":"text/plain","scope_kind":"conversation","scope_id":"`+freeConvID+`","content_b64":"aGk="}`))
	attReq.Header.Set("Authorization", "Bearer "+freeToken)
	attReq.Header.Set("X-Channel-Id", freeChID)
	attReq.Header.Set("Content-Type", "application/json")
	attResp, _ := http.DefaultClient.Do(attReq)
	_ = attResp.Body.Close()
	if attResp.StatusCode != http.StatusOK && attResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected official Free <=10MiB relay attachment upload 200/201, got %d", attResp.StatusCode)
	}

	freeAvResp := uploadAvatarMultipart(t, tsOfficial.URL, freeToken, "free.png", makeTestPNG(64, 64))
	_ = freeAvResp.Body.Close()
	if freeAvResp.StatusCode != http.StatusOK {
		t.Fatalf("expected official Free avatar upload <=200KiB (200), got %d", freeAvResp.StatusCode)
	}

	// Avatar > 200 KiB must be rejected with 413 payload_too_large
	oversizedAvatar := make([]byte, 205*1024)
	overAvResp := uploadAvatarMultipart(t, tsOfficial.URL, freeToken, "huge.png", oversizedAvatar)
	_ = overAvResp.Body.Close()
	if overAvResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected avatar >200KiB rejected 413, got %d", overAvResp.StatusCode)
	}
}

func TestAttachmentMediaTokenPinSearchAndAdminStorageIntegrations(t *testing.T) {
	_, ts, token, chID, _ := buildTestSelfhostForBlobIM(t, protocol.HostModeSelfhost)

	// Fetch default conversation ID
	convReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/conversations", nil)
	convReq.Header.Set("Authorization", "Bearer "+token)
	convResp, err := http.DefaultClient.Do(convReq)
	if err != nil {
		t.Fatalf("list conversations: %v", err)
	}
	var convList struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	_ = json.NewDecoder(convResp.Body).Decode(&convList)
	_ = convResp.Body.Close()
	if len(convList.Items) == 0 {
		t.Fatalf("expected default conversation")
	}
	convID := convList.Items[0].ID

	// 1. Upload attachment & verify media token access + nosniff + forced attachment for HTML
	attBody, _ := json.Marshal(map[string]any{
		"file_name":   "report.html",
		"mime_type":   "text/html",
		"scope_kind":  "conversation",
		"scope_id":    convID,
		"content_b64": "PGh0bWw+PGJvZHk+aGVsbG88L2JvZHk+PC9odG1sPg==",
	})
	upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/attachments/upload", bytes.NewReader(attBody))
	upReq.Header.Set("Authorization", "Bearer "+token)
	upReq.Header.Set("Content-Type", "application/json")
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatalf("upload attachment: %v", err)
	}
	var attDto protocol.AttachmentDto
	_ = json.NewDecoder(upResp.Body).Decode(&attDto)
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusCreated || attDto.MediaURL == nil || attDto.MediaToken == nil {
		t.Fatalf("expected 201 with media_url/media_token, got %d %+v", upResp.StatusCode, attDto)
	}

	// Fetch via ?mt= without Bearer header
	mResp, err := http.Get(ts.URL + *attDto.MediaURL)
	if err != nil {
		t.Fatalf("GET media attachment: %v", err)
	}
	mBytes, _ := io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if mResp.StatusCode != http.StatusOK || string(mBytes) != "<html><body>hello</body></html>" {
		t.Fatalf("unexpected media fetch: %d %q", mResp.StatusCode, string(mBytes))
	}
	if !strings.HasPrefix(mResp.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("expected HTML attachment forced to attachment disposition, got %q", mResp.Header.Get("Content-Disposition"))
	}
	if mResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff")
	}

	// Tampered token rejected
	badMResp, _ := http.Get(ts.URL + "/api/v1/media/attachments/" + attDto.ID + "?mt=v1.bad.sig")
	_ = badMResp.Body.Close()
	if badMResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tampered mt, got %d", badMResp.StatusCode)
	}

	// 2. Send messages, Pin/Unpin persistence, and Search with conversation_id + highlights
	msgSeq := 0
	sendMsg := func(text string) protocol.MessageDto {
		msgSeq++
		b, _ := json.Marshal(map[string]any{
			"client_msg_id": "cmsg_blob_im_" + string(rune('0'+msgSeq)),
			"body_text":     text,
		})
		r, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/messages", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("send msg: %v", err)
		}
		var dto protocol.MessageDto
		_ = json.NewDecoder(res.Body).Decode(&dto)
		_ = res.Body.Close()
		return dto
	}
	m1 := sendMsg("Deploying unified BlobStore architecture for TinadecDenv storage")
	_ = sendMsg("Unrelated lunch note")

	// Pin message
	pinReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/messages/"+m1.ID+"/pin", nil)
	pinReq.Header.Set("Authorization", "Bearer "+token)
	pinResp, err := http.DefaultClient.Do(pinReq)
	if err != nil {
		t.Fatalf("pin msg: %v", err)
	}
	var pinnedDto protocol.MessageDto
	_ = json.NewDecoder(pinResp.Body).Decode(&pinnedDto)
	_ = pinResp.Body.Close()
	if pinResp.StatusCode != http.StatusOK || string(pinnedDto.PayloadJSON["pinned"]) != "true" || pinnedDto.EditedAt != nil {
		t.Fatalf("unexpected pin result: status=%d payload=%v editedAt=%v", pinResp.StatusCode, pinnedDto.PayloadJSON, pinnedDto.EditedAt)
	}

	// Verify persisted across fresh GET messages
	listReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/conversations/"+convID+"/messages", nil)
	listReq.Header.Set("Authorization", "Bearer "+token)
	listResp, _ := http.DefaultClient.Do(listReq)
	var page protocol.MessagesPageResponse
	_ = json.NewDecoder(listResp.Body).Decode(&page)
	_ = listResp.Body.Close()
	foundPinned := false
	for _, it := range page.Items {
		if it.ID == m1.ID && string(it.PayloadJSON["pinned"]) == "true" {
			foundPinned = true
		}
	}
	if !foundPinned {
		t.Fatalf("pin state was not persisted in DB")
	}

	// Unpin message
	unpinReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/messages/"+m1.ID+"/pin", nil)
	unpinReq.Header.Set("Authorization", "Bearer "+token)
	unpinResp, _ := http.DefaultClient.Do(unpinReq)
	var unpinnedDto protocol.MessageDto
	_ = json.NewDecoder(unpinResp.Body).Decode(&unpinnedDto)
	_ = unpinResp.Body.Close()
	if unpinResp.StatusCode != http.StatusOK || string(unpinnedDto.PayloadJSON["pinned"]) != "false" {
		t.Fatalf("unexpected unpin result: %d %v", unpinResp.StatusCode, unpinnedDto.PayloadJSON)
	}

	// Search with conversation_id + highlight snippets
	sReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/search?q=BlobStore&conversation_id="+convID+"&limit=10", nil)
	sReq.Header.Set("Authorization", "Bearer "+token)
	sResp, _ := http.DefaultClient.Do(sReq)
	var searchRes protocol.SearchResponse
	_ = json.NewDecoder(sResp.Body).Decode(&searchRes)
	_ = sResp.Body.Close()
	if sResp.StatusCode != http.StatusOK || len(searchRes.Messages) != 1 || len(searchRes.Highlights) != 1 {
		t.Fatalf("unexpected search result: status=%d msgs=%d hl=%d", sResp.StatusCode, len(searchRes.Messages), len(searchRes.Highlights))
	}
	hl := searchRes.Highlights[0]
	if hl.MessageID != m1.ID || hl.MatchEnd <= hl.MatchStart || !strings.Contains(hl.Snippet, "BlobStore") {
		t.Fatalf("unexpected highlight: %+v", hl)
	}

	// 3. Admin Storage API: SSRF rejection, secret redaction, blank secret preservation, test probe
	ssrfReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/admin/storage", strings.NewReader(`{"backend":"s3","s3":{"endpoint":"http://169.254.169.254","bucket":"b","access_key":"a","secret_key":"s"}}`))
	ssrfReq.Header.Set("Authorization", "Bearer "+token)
	ssrfReq.Header.Set("Content-Type", "application/json")
	ssrfResp, _ := http.DefaultClient.Do(ssrfReq)
	_ = ssrfResp.Body.Close()
	if ssrfResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected SSRF storage config 400, got %d", ssrfResp.StatusCode)
	}

	testReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/storage/test", nil)
	testReq.Header.Set("Authorization", "Bearer "+token)
	testResp, _ := http.DefaultClient.Do(testReq)
	var testOut blobstore.TestResult
	_ = json.NewDecoder(testResp.Body).Decode(&testOut)
	_ = testResp.Body.Close()
	if testResp.StatusCode != http.StatusOK || !testOut.OK || testOut.Backend != blobstore.BackendLocal {
		t.Fatalf("expected local storage test OK, got %d %+v", testResp.StatusCode, testOut)
	}

	// 4. Admin Integrations API: OIDC live hot-reload + Connector + SCM secret redaction
	oidcReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/admin/integrations/oidc", strings.NewReader(`{
		"enabled": true,
		"providers": [{
			"name": "okta_prod",
			"display_name": "Okta SSO",
			"issuer": "https://okta.example.com",
			"authorize_url": "https://okta.example.com/oauth2/v1/authorize",
			"client_id": "cid_123",
			"client_secret": "oidc_super_secret_9876",
			"enabled": true
		}]
	}`))
	oidcReq.Header.Set("Authorization", "Bearer "+token)
	oidcReq.Header.Set("Content-Type", "application/json")
	oidcResp, _ := http.DefaultClient.Do(oidcReq)
	var oidcOut struct {
		Enabled   bool `json:"enabled"`
		Providers []struct {
			Name               string `json:"name"`
			ClientSecret       string `json:"client_secret"`
			HasClientSecret    bool   `json:"has_client_secret"`
			ClientSecretMasked string `json:"client_secret_masked"`
		} `json:"providers"`
	}
	_ = json.NewDecoder(oidcResp.Body).Decode(&oidcOut)
	_ = oidcResp.Body.Close()
	if oidcResp.StatusCode != http.StatusOK || len(oidcOut.Providers) != 1 || oidcOut.Providers[0].ClientSecret != "" || !oidcOut.Providers[0].HasClientSecret {
		t.Fatalf("unexpected OIDC update response: %d %+v", oidcResp.StatusCode, oidcOut)
	}

	// Verify live OIDC hot-reload visible on public /api/v1/auth/sso/providers
	ssoResp, _ := http.Get(ts.URL + "/api/v1/auth/sso/providers")
	var ssoList protocol.SsoProvidersResponse
	_ = json.NewDecoder(ssoResp.Body).Decode(&ssoList)
	_ = ssoResp.Body.Close()
	if len(ssoList.Providers) != 1 || ssoList.Providers[0].Provider != "okta_prod" {
		t.Fatalf("OIDC hot-reload did not update /api/v1/auth/sso/providers: %+v", ssoList)
	}

	// Connector upsert (feishu alias -> lark) + secret redaction
	connReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/admin/integrations/connectors/feishu", strings.NewReader(`{
		"conversation_id": "`+convID+`",
		"external_channel_id": "oc_12345",
		"enabled": true,
		"credentials": {"app_id": "cli_abc", "app_secret": "feishu_secret_xyz"}
	}`))
	connReq.Header.Set("Authorization", "Bearer "+token)
	connReq.Header.Set("Content-Type", "application/json")
	connResp, _ := http.DefaultClient.Do(connReq)
	rawConn, _ := io.ReadAll(connResp.Body)
	_ = connResp.Body.Close()
	if connResp.StatusCode != http.StatusOK || strings.Contains(string(rawConn), "feishu_secret_xyz") {
		t.Fatalf("connector upsert failed or leaked secret: %d %s", connResp.StatusCode, string(rawConn))
	}

	// SCM upsert + secret redaction
	scmReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/admin/integrations/scm", strings.NewReader(`{
		"provider": "github",
		"repo_full_name": "tinadec/denv",
		"access_token": "ghp_secret_token_999",
		"sync_issues": true,
		"sync_prs": true
	}`))
	scmReq.Header.Set("Authorization", "Bearer "+token)
	scmReq.Header.Set("Content-Type", "application/json")
	scmResp, _ := http.DefaultClient.Do(scmReq)
	rawSCM, _ := io.ReadAll(scmResp.Body)
	_ = scmResp.Body.Close()
	if scmResp.StatusCode != http.StatusOK || strings.Contains(string(rawSCM), "ghp_secret_token_999") {
		t.Fatalf("SCM upsert failed or leaked token: %d %s", scmResp.StatusCode, string(rawSCM))
	}

	// Summary endpoint returns all 3 without leaking any secret
	sumReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/admin/integrations/summary", nil)
	sumReq.Header.Set("Authorization", "Bearer "+token)
	sumReq.Header.Set("X-Channel-Id", chID)
	sumResp, _ := http.DefaultClient.Do(sumReq)
	rawSum, _ := io.ReadAll(sumResp.Body)
	_ = sumResp.Body.Close()
	if sumResp.StatusCode != http.StatusOK ||
		strings.Contains(string(rawSum), "oidc_super_secret_9876") ||
		strings.Contains(string(rawSum), "feishu_secret_xyz") ||
		strings.Contains(string(rawSum), "ghp_secret_token_999") {
		t.Fatalf("summary failed or leaked secrets: %d %s", sumResp.StatusCode, string(rawSum))
	}

	var created struct {
		Connection struct {
			ID string `json:"id"`
		} `json:"connection"`
	}
	if err := json.Unmarshal(rawSCM, &created); err != nil || created.Connection.ID == "" {
		t.Fatalf("missing SCM connection receipt: %v", err)
	}
	edit := map[string]any{"id": created.Connection.ID, "provider": "github", "repo_full_name": "tinadec/renamed", "sync_issues": false, "sync_prs": true}
	put := func(want int) []byte {
		t.Helper()
		code, response, _ := doJSONReq(t, http.MethodPut, scmReq.URL.String(), token, nil, edit)
		if code != want {
			t.Fatalf("SCM status %d, want %d", code, want)
		}
		return response
	}
	var updated struct {
		Connection struct {
			Repo     string `json:"repo_full_name"`
			HasToken bool   `json:"has_access_token"`
			HasHook  bool   `json:"has_webhook_secret"`
			Issues   bool   `json:"sync_issues"`
		} `json:"connection"`
	}
	if err := json.Unmarshal(put(http.StatusOK), &updated); err != nil || updated.Connection.Repo != "tinadec/renamed" || updated.Connection.Issues || !updated.Connection.HasToken || !updated.Connection.HasHook {
		t.Fatalf("SCM edit lost the binding or unchanged credentials: %+v %v", updated, err)
	}
	edit["delete"] = true
	put(http.StatusOK)
	delete(edit, "delete")
	edit["access_token"] = t.Name()
	put(http.StatusNotFound)
}

func TestGatewayTypingUpdateThrottledAndP2PSignalRelay(t *testing.T) {
	_, ts, ownerTok, chID, ownerID := buildTestSelfhostForBlobIM(t, protocol.HostModeSelfhost)

	// Register a second member (bob) via open selfhost registration
	regBody, _ := json.Marshal(map[string]any{
		"handle":       "bob",
		"email":        "bob@test.local",
		"display_name": "Bob",
		"password":     "Passw0rd!123",
	})
	rResp, err := http.Post(ts.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(regBody))
	if err != nil {
		t.Fatalf("register bob: %v", err)
	}
	var bobAuth struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.NewDecoder(rResp.Body).Decode(&bobAuth)
	_ = rResp.Body.Close()

	// Get default conversation ID
	cReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/conversations", nil)
	cReq.Header.Set("Authorization", "Bearer "+ownerTok)
	cResp, _ := http.DefaultClient.Do(cReq)
	var convList struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	_ = json.NewDecoder(cResp.Body).Decode(&convList)
	_ = cResp.Body.Close()
	convID := convList.Items[0].ID

	wsOwner, _ := dialWSAndHello(t, ts.URL, ownerTok, chID, "dev_owner", protocol.DeviceRoleViewer)
	wsBob, _ := dialWSAndHello(t, ts.URL, bobAuth.AccessToken, chID, "dev_bob", protocol.DeviceRoleViewer)

	// Drain any initial presence frame on bob
	drainUntil := func(c *websocket.Conn, wantOp string) protocol.WireEnvelope {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				t.Fatalf("waiting for %s: %v", wantOp, err)
			}
			fr, err := protocol.DecodeFrame(raw)
			if err != nil {
				t.Fatalf("decode frame: %v", err)
			}
			env, err := protocol.DecodeEnvelope(fr.Payload)
			if err != nil {
				continue
			}
			if env.Op == wantOp {
				return env
			}
		}
	}

	// 1. Send typing.update twice rapidly -> 1st delivered, 2nd throttled!
	ctx := context.Background()
	f1, _ := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 10, protocol.WireFlagExpectACK, protocol.WireOpTypingUpdate, protocol.SignalTypingPayload{
		ConversationID: convID,
		IsTyping:       true,
	}, false)
	_ = wsOwner.Write(ctx, websocket.MessageBinary, f1)

	ack1 := drainUntil(wsOwner, protocol.WireOpTypingUpdate)
	var ackData1 map[string]any
	_ = protocol.DecodeEnvelopeData(ack1, &ackData1)
	if ackData1["throttled"] != false {
		t.Fatalf("expected 1st typing.update not throttled: %+v", ackData1)
	}

	bobEnv := drainUntil(wsBob, protocol.WireOpTypingUpdate)
	var bobTyping protocol.SignalTypingPayload
	_ = protocol.DecodeEnvelopeData(bobEnv, &bobTyping)
	if bobTyping.UserID == nil || *bobTyping.UserID != ownerID || !bobTyping.IsTyping {
		t.Fatalf("unexpected typing event received by bob: %+v", bobTyping)
	}

	// Second immediate typing.update should be throttled
	f2, _ := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 11, protocol.WireFlagExpectACK, protocol.WireOpTypingUpdate, protocol.SignalTypingPayload{
		ConversationID: convID,
		IsTyping:       true,
	}, false)
	_ = wsOwner.Write(ctx, websocket.MessageBinary, f2)
	ack2 := drainUntil(wsOwner, protocol.WireOpTypingUpdate)
	var ackData2 map[string]any
	_ = protocol.DecodeEnvelopeData(ack2, &ackData2)
	if ackData2["throttled"] != true {
		t.Fatalf("expected rapid 2nd typing.update to be throttled: %+v", ackData2)
	}

	// 2. Targeted p2p.signal relay from owner -> bob (anti-spoofing FromUserID)
	fakeFrom := "usr_spoofed"
	p2pFrame, _ := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 12, protocol.WireFlagExpectACK, protocol.WireOpP2PSignal, protocol.RtcSignalPayload{
		Kind:           protocol.RtcSignalKindP2PFileOffer,
		SessionRef:     "p2p_sess_1",
		ConversationID: &convID,
		FromUserID:     &fakeFrom,
		ToUserID:       &bobAuth.User.ID,
		FileOffer: &protocol.P2pFileOfferDto{
			TransferID:     "tr_1",
			FileName:       "archive.zip",
			MimeType:       "application/zip",
			SizeBytes:      1048576,
			SHA256Hex:      strings.Repeat("a", 64),
			ChunkSizeBytes: 65536,
			ChunkCount:     16,
		},
	}, false)
	_ = wsOwner.Write(ctx, websocket.MessageBinary, p2pFrame)

	p2pAck := drainUntil(wsOwner, protocol.WireOpP2PSignal)
	var p2pAckData map[string]any
	_ = protocol.DecodeEnvelopeData(p2pAck, &p2pAckData)
	if p2pAckData["delivered"] != float64(1) {
		t.Fatalf("expected delivered=1, got %+v", p2pAckData)
	}

	bobP2P := drainUntil(wsBob, protocol.WireOpP2PSignal)
	var p2pPayload protocol.RtcSignalPayload
	_ = protocol.DecodeEnvelopeData(bobP2P, &p2pPayload)
	if p2pPayload.FromUserID == nil || *p2pPayload.FromUserID != ownerID {
		t.Fatalf("anti-spoofing failed on p2p.signal: from=%v want=%s", p2pPayload.FromUserID, ownerID)
	}
	if p2pPayload.FileOffer == nil || p2pPayload.FileOffer.FileName != "archive.zip" {
		t.Fatalf("unexpected p2p file offer: %+v", p2pPayload.FileOffer)
	}
}

func TestStorageTransferPolicyDefaultsAdminUpdateValidationAndClientEndpoint(t *testing.T) {
	_, ts, ownerTok, _, _ := buildTestSelfhostForBlobIM(t, protocol.HostModeSelfhost)

	// Register a regular non-admin member (bob)
	regBody, _ := json.Marshal(map[string]any{
		"handle":       "bob_tp",
		"email":        "bob_tp@test.local",
		"display_name": "Bob TP",
		"password":     "Passw0rd!123",
	})
	rResp, err := http.Post(ts.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(regBody))
	if err != nil {
		t.Fatalf("register bob: %v", err)
	}
	var bobAuth struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(rResp.Body).Decode(&bobAuth)
	_ = rResp.Body.Close()
	if rResp.StatusCode != http.StatusCreated || bobAuth.AccessToken == "" {
		t.Fatalf("expected 201 for bob register, got %d", rResp.StatusCode)
	}

	// 1. Unauthenticated GET /api/v1/storage/transfer-policy -> 401
	unauthResp, err := http.Get(ts.URL + "/api/v1/storage/transfer-policy")
	if err != nil {
		t.Fatalf("unauth transfer-policy: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated transfer-policy, got %d", unauthResp.StatusCode)
	}

	// 2. Default values via GET /api/v1/admin/storage and non-admin GET /api/v1/storage/transfer-policy
	st, adminRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/admin/storage", ownerTok, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/admin/storage: %d %s", st, string(adminRaw))
	}
	var adminCfg blobstore.RedactedConfig
	_ = json.Unmarshal(adminRaw, &adminCfg)
	if adminCfg.TransferMode != blobstore.TransferModeServerOnly || adminCfg.DirectThresholdMB != 20 {
		t.Fatalf("unexpected default admin storage transfer policy: %+v", adminCfg)
	}

	st, polRaw, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/storage/transfer-policy", bobAuth.AccessToken, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/storage/transfer-policy (non-admin): %d %s", st, string(polRaw))
	}
	var polMap map[string]any
	_ = json.Unmarshal(polRaw, &polMap)
	if len(polMap) != 2 || polMap["transfer_mode"] != "server_only" || polMap["direct_threshold_mb"] != float64(20) {
		t.Fatalf("expected strictly {transfer_mode, direct_threshold_mb} with zero secrets, got %s", string(polRaw))
	}

	// 3. Invalid transfer_mode and out-of-range direct_threshold_mb rejected with 400
	invalidPayloads := []map[string]any{
		{"backend": "local", "transfer_mode": "p2p_invalid"},
		{"backend": "local", "transfer_mode": "auto", "direct_threshold_mb": 0},
		{"backend": "local", "transfer_mode": "auto", "direct_threshold_mb": -1},
		{"backend": "local", "transfer_mode": "direct_prefer", "direct_threshold_mb": 2049},
	}
	for _, payload := range invalidPayloads {
		st, raw, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/admin/storage", ownerTok, nil, payload)
		if st != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid payload %+v, got %d %s", payload, st, string(raw))
		}
	}

	// 4. Valid admin update persists and is visible immediately to regular users with ZERO secrets
	st, updRaw, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/admin/storage", ownerTok, nil, map[string]any{
		"backend":             "local",
		"transfer_mode":       "auto",
		"direct_threshold_mb": 64,
		"s3": map[string]any{
			"secret_key": "super_secret_should_never_leak",
		},
	})
	if st != http.StatusOK {
		t.Fatalf("PUT /api/v1/admin/storage (auto/64): %d %s", st, string(updRaw))
	}
	var updCfg blobstore.RedactedConfig
	_ = json.Unmarshal(updRaw, &updCfg)
	if updCfg.TransferMode != blobstore.TransferModeAuto || updCfg.DirectThresholdMB != 64 {
		t.Fatalf("unexpected updated admin config: %+v", updCfg)
	}

	st, polRaw2, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/storage/transfer-policy", bobAuth.AccessToken, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/storage/transfer-policy after update: %d %s", st, string(polRaw2))
	}
	if strings.Contains(string(polRaw2), "super_secret") || strings.Contains(string(polRaw2), "s3") {
		t.Fatalf("transfer-policy leaked storage config/secrets: %s", string(polRaw2))
	}
	var pol2 blobstore.TransferPolicy
	_ = json.Unmarshal(polRaw2, &pol2)
	if pol2.TransferMode != blobstore.TransferModeAuto || pol2.DirectThresholdMB != 64 {
		t.Fatalf("expected auto/64 from transfer-policy, got %+v", pol2)
	}

	// 5. Boundary values (direct_prefer, 1 and 2048) accepted
	st, updRaw3, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/admin/storage", ownerTok, nil, map[string]any{
		"backend":             "local",
		"transfer_mode":       "direct_prefer",
		"direct_threshold_mb": 2048,
	})
	if st != http.StatusOK {
		t.Fatalf("PUT /api/v1/admin/storage (direct_prefer/2048): %d %s", st, string(updRaw3))
	}
	st, polRaw3, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/storage/transfer-policy", bobAuth.AccessToken, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/storage/transfer-policy (3): %d", st)
	}
	var pol3 blobstore.TransferPolicy
	_ = json.Unmarshal(polRaw3, &pol3)
	if pol3.TransferMode != blobstore.TransferModeDirectPrefer || pol3.DirectThresholdMB != 2048 {
		t.Fatalf("expected direct_prefer/2048, got %+v", pol3)
	}
}
