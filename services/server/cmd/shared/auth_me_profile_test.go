package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestPatchAuthMeProfile_DualWriteValidationAndAtomicity(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "profile_sync.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	nowMs := int64(1735689600000)
	signKey, err := auth.LoadOrCreateSigningKey(ctx, st, "auth_signing_key", "", nowMs)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}

	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8094",
		SigningKey:  signKey,
		DataDir:     tmpDir,
		Clock:       func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doReq := func(method, path, bearer string, body any) (int, []byte) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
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
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	// 1. Unauthenticated request MUST return 401
	code, body := doReq(http.MethodPatch, "/api/v1/auth/me/profile", "", map[string]any{
		"display_name": "Anon",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated PATCH /api/v1/auth/me/profile, got %d: %s", code, string(body))
	}

	// Initialize selfhost workspace with Owner Alice
	code, body = doReq(http.MethodPost, "/api/v1/setup/init", "", map[string]any{
		"workspace_name": "Profile Test Lab",
		"admin_handle":   "alice",
		"admin_email":    "alice@example.com",
		"password":       "AlicePass#2026",
		"display_name":   "Alice Initial",
	})
	if code != http.StatusCreated {
		t.Fatalf("setup/init failed (%d): %s", code, string(body))
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	_ = json.Unmarshal(body, &initResp)
	tok := initResp.AccessToken
	aliceID := initResp.User.ID
	chID := initResp.Channel.ID

	// 2. Strict Validation Rejections (400)
	tinyPNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	oversizedPNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x41}, 260*1024))
	invalidCases := []struct {
		name string
		body map[string]any
	}{
		{"empty_display_name", map[string]any{"display_name": "   "}},
		{"too_long_display_name", map[string]any{"display_name": strings.Repeat("a", 81)}},
		{"too_long_status_text", map[string]any{"status_text": strings.Repeat("s", 201)}},
		{"javascript_avatar", map[string]any{"avatar_url": "javascript:alert(1)"}},
		{"svg_data_avatar", map[string]any{"avatar_url": "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte("<svg/>"))}},
		{"unknown_scheme_avatar", map[string]any{"avatar_url": "ftp://example.com/a.png"}},
		{"bad_vector_avatar", map[string]any{"avatar_url": "vector:bad<script>:ink"}},
		{"oversized_data_avatar", map[string]any{"avatar_url": oversizedPNG}},
	}
	for _, tc := range invalidCases {
		c, b := doReq(http.MethodPatch, "/api/v1/auth/me/profile", tok, tc.body)
		if c != http.StatusBadRequest {
			t.Fatalf("case %s: expected 400 validation_error, got %d: %s", tc.name, c, string(b))
		}
	}

	// 3. Valid Dual-Write Update (display_name + vector avatar + status_text)
	nowMs += 5000
	code, body = doReq(http.MethodPatch, "/api/v1/auth/me/profile", tok, map[string]any{
		"display_name": "  Alice Architect  ",
		"avatar_url":   "vector:glasses:zinc",
		"status_text":  "Designing unified identity",
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on valid profile update, got %d: %s", code, string(body))
	}
	var updResp protocol.UpdateMyProfileResponse
	if err := json.Unmarshal(body, &updResp); err != nil {
		t.Fatalf("decode UpdateMyProfileResponse: %v", err)
	}
	if updResp.User.DisplayName != "Alice Architect" || updResp.User.AvatarURL != "vector:glasses:zinc" || updResp.User.StatusText != "Designing unified identity" {
		t.Fatalf("unexpected updated user dto: %+v", updResp.User)
	}

	// Verify BOTH local_users AND channel_members were updated atomically, AND /api/v1/auth/me & /api/v1/directory/members reflect it!
	uRec, err := st.GetUserByID(ctx, aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if uRec.DisplayName != "Alice Architect" || uRec.AvatarURL != "vector:glasses:zinc" || uRec.StatusText != "Designing unified identity" {
		t.Fatalf("local_users not updated: %+v", uRec)
	}
	mRec, err := st.GetChannelMember(ctx, chID, aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if mRec.DisplayName != "Alice Architect" || mRec.AvatarURL != "vector:glasses:zinc" {
		t.Fatalf("channel_members not dual-written: %+v", mRec)
	}

	code, body = doReq(http.MethodGet, "/api/v1/auth/me", tok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"Alice Architect"`) || !strings.Contains(string(body), `"Designing unified identity"`) {
		t.Fatalf("GET /api/v1/auth/me missing updated profile (%d): %s", code, string(body))
	}
	code, body = doReq(http.MethodGet, "/api/v1/directory/members", tok, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"Alice Architect"`) || !strings.Contains(string(body), `"Designing unified identity"`) || !strings.Contains(string(body), `"vector:glasses:zinc"`) {
		t.Fatalf("GET /api/v1/directory/members missing updated profile (%d): %s", code, string(body))
	}

	// 4. Valid data:image/png;base64 and https:// avatar_url + partial patch (preserving display_name & status_text)
	for _, validAvatar := range []string{tinyPNG, "https://cdn.example.com/alice.webp", ""} {
		code, body = doReq(http.MethodPatch, "/api/v1/auth/me/profile", tok, map[string]any{
			"avatar_url": validAvatar,
		})
		if code != http.StatusOK {
			t.Fatalf("expected 200 for valid avatar %q, got %d: %s", validAvatar, code, string(body))
		}
		var r protocol.UpdateMyProfileResponse
		_ = json.Unmarshal(body, &r)
		if r.User.AvatarURL != validAvatar || r.User.DisplayName != "Alice Architect" || r.User.StatusText != "Designing unified identity" {
			t.Fatalf("partial patch broke fields for avatar %q: %+v", validAvatar, r.User)
		}
	}

	// 5. Transaction Atomicity: inject failure on channel_members UPDATE -> local_users MUST roll back!
	db := st.DB()
	if _, err := db.ExecContext(ctx, `
		CREATE TRIGGER fail_channel_member_update BEFORE UPDATE ON channel_members
		BEGIN SELECT RAISE(ABORT, 'injected_channel_members_update_failure'); END;`); err != nil {
		t.Fatal(err)
	}
	code, body = doReq(http.MethodPatch, "/api/v1/auth/me/profile", tok, map[string]any{
		"display_name": "Should Roll Back",
		"status_text":  "Rolled back status",
	})
	if code == http.StatusOK {
		t.Fatalf("expected failure when channel_members trigger aborts, got 200: %s", string(body))
	}
	uAfterFail, err := st.GetUserByID(ctx, aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if uAfterFail.DisplayName != "Alice Architect" || uAfterFail.StatusText != "Designing unified identity" {
		t.Fatalf("local_users was NOT rolled back on channel_members update failure: %+v", uAfterFail)
	}
}
