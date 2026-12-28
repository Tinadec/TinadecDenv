package shared_test

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testTOTP(secret string, unixSec int64) string {
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(unixSec/30))
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[off]&0x7f) << 24) | (uint32(sum[off+1]) << 16) | (uint32(sum[off+2]) << 8) | uint32(sum[off+3])
	return fmt.Sprintf("%06d", code%1000000)
}

func TestP2EnterpriseAllDomains(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "p2.db")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, st, ts := buildFreshSelfhost(t, dbPath, tmp, pub)
	defer ts.Close()
	defer st.Close()

	// Setup init
	code, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name":     "P2 Space",
		"description":        "Full P2 suite",
		"admin_handle":       "owner",
		"admin_email":        "owner@p2.local",
		"admin_password":     "Password123!",
		"admin_display_name": "Owner",
	})
	if code != http.StatusCreated {
		t.Fatalf("setup/init failed: %d %s", code, string(body))
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(body, &initResp)
	ownerTok := initResp.AccessToken
	ownerID := initResp.User.ID

	// Add bob
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", ownerTok, nil, map[string]any{
		"handle": "bob", "email": "bob@p2.local", "password": "Password123!", "display_name": "Bob", "base_role": "member",
	})
	if code != http.StatusCreated {
		t.Fatalf("add bob failed: %d %s", code, string(body))
	}
	var bobMem struct {
		UserID string `json:"user_id"`
		User   struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(body, &bobMem)
	bobID := bobMem.UserID
	if bobID == "" {
		bobID = bobMem.User.ID
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "bob", "password": "Password123!",
	})
	if code != http.StatusOK {
		t.Fatalf("bob login failed: %d %s", code, string(body))
	}
	var bobAuth struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(body, &bobAuth)
	bobTok := bobAuth.AccessToken

	// 1. Unified permission explain (delegates to PolicyEngine with real trace[])
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/channel/permissions/explain?action=im.send_message", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"allowed":true`) || !strings.Contains(string(body), `"trace"`) {
		t.Fatalf("perm explain GET %d: %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/permissions/explain", ownerTok, nil, map[string]any{
		"resource_kind": "space", "action": "im.send_message",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"allowed":true`) || !strings.Contains(string(body), `"matched_layer"`) {
		t.Fatalf("perm explain POST %d: %s", code, string(body))
	}

	// 2. Welcome config
	code, body, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/admin/welcome-config", ownerTok, nil, map[string]any{
		"welcome_message": "Welcome aboard!", "default_conversation_ids": []string{"cnv_general"},
	})
	if code != http.StatusOK || !strings.Contains(string(body), "Welcome aboard!") {
		t.Fatalf("welcome config %d: %s", code, string(body))
	}

	// 3. Conversation P2 policy (history_visibility + TTL)
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", ownerTok, nil, map[string]any{
		"kind": "group", "title": "P2 Group",
	})
	if code != http.StatusCreated {
		t.Fatalf("create group %d: %s", code, string(body))
	}
	var grp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &grp)
	code, body, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/conversations/"+grp.ID+"/p2-policy", ownerTok, nil, map[string]any{
		"history_visibility": "since_join", "message_ttl_seconds": 3600,
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"history_visibility":"since_join"`) {
		t.Fatalf("put p2 policy %d: %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+grp.ID+"/ttl/purge", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"message_ttl_seconds":3600`) {
		t.Fatalf("ttl purge %d: %s", code, string(body))
	}

	// 4. Read receipt privacy & DM policy/blocklist enforcement
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/auth/me/preferences", bobTok, nil, map[string]any{
		"sendReadReceipts": false, "dmPolicy": "friends_only",
	})
	if code != http.StatusOK {
		t.Fatalf("bob prefs %d: %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", ownerTok, nil, map[string]any{
		"kind": "member_dm", "title": "DM",
		"member_refs": []map[string]any{{"kind": "user", "id": bobID}},
	})
	if code != http.StatusForbidden || !strings.Contains(string(body), "dm_policy_restricted") {
		t.Fatalf("expected dm_policy_restricted 403, got %d: %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/me/blocks", bobTok, nil, map[string]any{"blocked_user_id": ownerID})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("bob block %d: %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", ownerTok, nil, map[string]any{
		"kind": "member_dm", "title": "DM",
		"member_refs": []map[string]any{{"kind": "user", "id": bobID}},
	})
	if code != http.StatusForbidden || !strings.Contains(string(body), "user_blocked") {
		t.Fatalf("expected user_blocked 403, got %d: %s", code, string(body))
	}
	_, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+grp.ID+"/members", ownerTok, nil, map[string]any{"user_ids": []string{bobID}})
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+grp.ID+"/read-ack", bobTok, nil, map[string]any{"read_seq": 0})
	if code != http.StatusOK || !strings.Contains(string(body), `"receipt_shared":false`) {
		t.Fatalf("expected receipt_shared:false, got %d: %s", code, string(body))
	}

	// 5. Prometheus /metrics auth & exposition
	t.Setenv("DENV_METRICS_TOKEN", "secret-scrape-tok")
	if c, _, _ := doJSONReq(t, http.MethodGet, ts.URL+"/metrics", "", nil, nil); c != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthed /metrics, got %d", c)
	}
	if c, b, _ := doJSONReq(t, http.MethodGet, ts.URL+"/metrics", "secret-scrape-tok", nil, nil); c != http.StatusOK || !strings.Contains(string(b), "denv_db_up 1") {
		t.Fatalf("expected 200 metrics with denv_db_up 1, got %d: %s", c, string(b))
	}

	// 6. Alert Webhook SSRF protection
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/alerts/webhooks", ownerTok, nil, map[string]any{
		"name": "evil", "target_url": "http://127.0.0.1:9999/hook", "format": "generic",
	})
	if code != http.StatusBadRequest || !strings.Contains(string(body), "ssrf_blocked") {
		t.Fatalf("expected ssrf_blocked 400, got %d: %s", code, string(body))
	}

	// 7. Sanitized Diagnostics Bundle
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/admin/diagnostics/bundle", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"database"`) || strings.Contains(string(body), "secret-scrape-tok") {
		t.Fatalf("bundle %d: %s", code, string(body))
	}

	// 8. Personal Data Export
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/auth/me/export", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"two_fa_enabled": false`) {
		t.Fatalf("export %d: %s", code, string(body))
	}

	// 9. TOTP 2FA full lifecycle + login enforcement + single-use recovery code
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/me/2fa/setup", ownerTok, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("2fa setup %d: %s", code, string(body))
	}
	var setupResp struct {
		Secret        string   `json:"secret"`
		RecoveryCodes []string `json:"recovery_codes"`
	}
	_ = json.Unmarshal(body, &setupResp)
	validCode := testTOTP(setupResp.Secret, time.Now().Unix())
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/me/2fa/verify", ownerTok, nil, map[string]any{"code": validCode})
	if code != http.StatusOK {
		t.Fatalf("2fa verify %d: %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "owner", "password": "Password123!",
	})
	if code != http.StatusUnauthorized || !strings.Contains(string(body), "totp_required") {
		t.Fatalf("expected totp_required 401, got %d: %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "owner", "password": "Password123!", "totp_code": validCode,
	})
	if code != http.StatusOK {
		t.Fatalf("login with totp %d: %s", code, string(body))
	}
	rc0 := setupResp.RecoveryCodes[0]
	if c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{"identifier": "owner", "password": "Password123!", "totp_code": rc0}); c != http.StatusOK {
		t.Fatalf("login with recovery code %d: %s", c, string(b))
	}
	if c, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{"identifier": "owner", "password": "Password123!", "totp_code": rc0}); c != http.StatusUnauthorized {
		t.Fatalf("expected reused recovery code rejected 401, got %d", c)
	}
	if c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/me/2fa/disable", ownerTok, nil, map[string]any{"code": validCode}); c != http.StatusOK {
		t.Fatalf("2fa disable %d: %s", c, string(b))
	}

	// 10. Granular per-admin capabilities enforcement (perm_admin_capabilities)
	c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", ownerTok, nil, map[string]any{
		"handle": "mod1", "email": "mod1@p2.local", "password": "Password123!", "display_name": "Mod1", "base_role": "admin",
	})
	if c != http.StatusCreated {
		t.Fatalf("add mod1 failed: %d %s", c, string(b))
	}
	var modMem struct {
		UserID string `json:"user_id"`
		User   struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(b, &modMem)
	modID := modMem.UserID
	if modID == "" {
		modID = modMem.User.ID
	}
	c, b, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "mod1", "password": "Password123!",
	})
	var modAuth struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(b, &modAuth)
	// Restrict mod1 to manage_members only (no ban_users)
	if c, b, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/permissions/admin-caps/"+modID, ownerTok, nil, map[string]any{
		"capabilities": []string{"manage_members"},
	}); c != http.StatusOK {
		t.Fatalf("put admin caps %d: %s", c, string(b))
	}
	if c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/bans", modAuth.AccessToken, nil, map[string]any{
		"user_id": bobID, "reason": "nope",
	}); c != http.StatusForbidden || !strings.Contains(string(b), "admin_capability_required") {
		t.Fatalf("expected 403 admin_capability_required, got %d: %s", c, string(b))
	}
}
