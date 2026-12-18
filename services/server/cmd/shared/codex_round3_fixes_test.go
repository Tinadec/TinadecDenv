package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestCodexRound3_P2_2_CORSAllowlist(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "cors_allowlist.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{OfficialLicensePubkey: pub})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8096",
		DataDir:     tmpDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doOriginReq := func(method, origin string) *http.Response {
		req, err := http.NewRequest(method, ts.URL+"/api/v1/channel/preview", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	// 1. Strict allowlist configured via DENV_CORS_ALLOWLIST
	t.Setenv("DENV_CORS_ALLOWLIST", "https://trusted.example.com, http://127.0.0.1:5174/")

	respOK := doOriginReq(http.MethodOptions, "https://trusted.example.com")
	if respOK.StatusCode != http.StatusNoContent || respOK.Header.Get("Access-Control-Allow-Origin") != "https://trusted.example.com" {
		t.Fatalf("expected allowed origin reflected on OPTIONS, status=%d acao=%q", respOK.StatusCode, respOK.Header.Get("Access-Control-Allow-Origin"))
	}

	respSlashNorm := doOriginReq(http.MethodGet, "http://127.0.0.1:5174")
	if respSlashNorm.StatusCode != http.StatusOK || respSlashNorm.Header.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:5174" {
		t.Fatalf("expected normalized allowlist origin reflected on GET, status=%d acao=%q", respSlashNorm.StatusCode, respSlashNorm.Header.Get("Access-Control-Allow-Origin"))
	}

	respBlockedOpt := doOriginReq(http.MethodOptions, "https://evil.example.com")
	if got := respBlockedOpt.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected blocked origin to omit ACAO on OPTIONS, got %q", got)
	}
	if got := respBlockedOpt.Header.Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("expected blocked origin to omit ACAC on OPTIONS, got %q", got)
	}

	respBlockedGet := doOriginReq(http.MethodGet, "https://evil.example.com")
	if got := respBlockedGet.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected blocked origin to omit ACAO on GET, got %q", got)
	}
	if !strings.Contains(respBlockedGet.Header.Get("Vary"), "Origin") {
		t.Fatalf("expected Vary: Origin even on rejected origin, got %q", respBlockedGet.Header.Get("Vary"))
	}

	// 2. Unset DENV_CORS_ALLOWLIST restores multi-server valid origin reflection
	t.Setenv("DENV_CORS_ALLOWLIST", "")
	respCompat := doOriginReq(http.MethodGet, "http://192.168.1.42:8090")
	if respCompat.Header.Get("Access-Control-Allow-Origin") != "http://192.168.1.42:8090" {
		t.Fatalf("expected valid LAN origin reflected when DENV_CORS_ALLOWLIST unset, got %q", respCompat.Header.Get("Access-Control-Allow-Origin"))
	}
}

type genericReadbackFailStore struct {
	store.Store
	raw         *sqlitestore.SQLiteStore
	adminUserID string
}

func (g *genericReadbackFailStore) GetChannelMember(ctx context.Context, channelID, userID string) (store.ChannelMemberRecord, error) {
	if userID != g.adminUserID {
		return store.ChannelMemberRecord{}, errors.New("simulated readback unavailable on generic store")
	}
	return g.Store.GetChannelMember(ctx, channelID, userID)
}

func (g *genericReadbackFailStore) DeleteUser(ctx context.Context, userID string) error {
	_, err := g.raw.DB().ExecContext(ctx, `DELETE FROM local_users WHERE id = ?`, userID)
	return err
}

func (g *genericReadbackFailStore) DeleteChannelMember(ctx context.Context, channelID, userID string) error {
	_, err := g.raw.DB().ExecContext(ctx, `DELETE FROM channel_members WHERE channel_id = ? AND user_id = ?`, channelID, userID)
	return err
}

func TestCodexRound3_P2_1_GenericStoreAdminMemberFallbackDTO(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	rawSQLite, err := sqlitestore.Open(filepath.Join(tmpDir, "generic_dto.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rawSQLite.Close() })
	if err := rawSQLite.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	nowMs := int64(1735689600000)
	signKey, err := auth.LoadOrCreateSigningKey(ctx, rawSQLite, "auth_signing_key", "", nowMs)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, rawSQLite, rawSQLite, rawSQLite, license.GateConfig{OfficialLicensePubkey: pub})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       rawSQLite,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8098",
		SigningKey:  signKey,
		DataDir:     tmpDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	postJSON := func(path, bearer string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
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

	code, body := postJSON("/api/v1/setup/init", "", map[string]any{
		"channel_name": "GenericDTO",
		"admin_handle": "rootadmin",
		"admin_email":  "rootadmin@example.com",
		"password":     "AdminPass#2026",
		"display_name": "Root Admin",
	})
	if code != http.StatusCreated {
		t.Fatalf("setup/init failed (%d): %s", code, string(body))
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(body, &initResp)

	wrapped := &genericReadbackFailStore{
		Store:       rawSQLite,
		raw:         rawSQLite,
		adminUserID: initResp.User.ID,
	}
	srv.store = wrapped
	srv.authMW.store = wrapped
	srv.permSvc = perm.NewService(wrapped, wrapped, wrapped, gate, srv.clock)

	code, body = postJSON("/api/v1/admin/members", initResp.AccessToken, map[string]any{
		"handle":       "generic_member",
		"email":        "generic_member@example.com",
		"password":     "MemberPass#2026",
		"display_name": "Generic Member",
		"base_role":    "member",
	})
	if code != http.StatusCreated {
		t.Fatalf("expected 201 with fallback DTO when readback fails on generic store, got %d: %s", code, string(body))
	}
	var dto AdminMemberDTO
	if err := json.Unmarshal(body, &dto); err != nil {
		t.Fatalf("unmarshal AdminMemberDTO: %v", err)
	}
	if dto.UserID == "" || dto.Handle != "generic_member" || dto.Email != "generic_member@example.com" || dto.DisplayName != "Generic Member" || dto.BaseRole != protocol.BaseRoleMember || dto.Status != "active" {
		t.Fatalf("incomplete fallback AdminMemberDTO: %+v", dto)
	}
}
