package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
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

func TestCORSProductionDefaultsLoopbackAllowlistAndWSTicket(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "cors_prod.db"))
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
		IssuerURL:   "http://127.0.0.1:8097",
		DataDir:     tmpDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doOriginReq := func(method, path, origin string) *http.Response {
		req, err := http.NewRequest(method, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	// Enable production mode via DENV_ENV=production
	t.Setenv("DENV_ENV", "production")
	t.Setenv("DENV_CORS_ALLOWLIST", "")
	t.Setenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS", "")

	// 1. Arbitrary cross-origin MUST NOT get ACAO or ACAC in production, and MUST still emit Vary: Origin
	respEvil := doOriginReq(http.MethodGet, "/api/v1/channel/preview", "https://evil.example.com")
	if got := respEvil.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("prod CORS must block arbitrary origin, got ACAO=%q", got)
	}
	if got := respEvil.Header.Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("prod CORS must omit ACAC for blocked origin, got %q", got)
	}
	if !strings.Contains(respEvil.Header.Get("Vary"), "Origin") {
		t.Fatalf("expected Vary: Origin even on rejected prod origin, got %q", respEvil.Header.Get("Vary"))
	}

	// Same-host origin is allowed cleanly
	respSame := doOriginReq(http.MethodGet, "/api/v1/channel/preview", ts.URL)
	if got := respSame.Header.Get("Access-Control-Allow-Origin"); got != ts.URL {
		t.Fatalf("expected same-host origin %q allowed in prod, got %q", ts.URL, got)
	}

	// Random desktop loopback port blocked by default in production
	respLoopOff := doOriginReq(http.MethodGet, "/api/v1/channel/preview", "http://127.0.0.1:49152")
	if got := respLoopOff.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected loopback origin blocked in prod when not enabled, got %q", got)
	}

	// Controlled desktop loopback allowed when DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS=true
	t.Setenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS", "true")
	respLoopOn := doOriginReq(http.MethodOptions, "/api/v1/channel/preview", "http://127.0.0.1:49152")
	if respLoopOn.StatusCode != http.StatusNoContent || respLoopOn.Header.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:49152" {
		t.Fatalf("expected desktop loopback allowed when enabled, status=%d acao=%q", respLoopOn.StatusCode, respLoopOn.Header.Get("Access-Control-Allow-Origin"))
	}
	// Still blocks arbitrary non-loopback origins!
	respNonLoop := doOriginReq(http.MethodGet, "/api/v1/channel/preview", "https://attacker.example.com")
	if got := respNonLoop.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected non-loopback origin still blocked in prod, got %q", got)
	}

	// 2. Wildcard "*" in DENV_CORS_ALLOWLIST MUST NOT reflect arbitrary origin + credentials in production
	t.Setenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS", "")
	t.Setenv("DENV_CORS_ALLOWLIST", "*, https://allowed.tinadec.dev")
	respStarBlocked := doOriginReq(http.MethodGet, "/api/v1/channel/preview", "https://evil.example.com")
	if got := respStarBlocked.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("prod CORS must ignore wildcard * with credentials, got ACAO=%q", got)
	}
	respExplicitOK := doOriginReq(http.MethodGet, "/api/v1/channel/preview", "https://allowed.tinadec.dev")
	if got := respExplicitOK.Header.Get("Access-Control-Allow-Origin"); got != "https://allowed.tinadec.dev" {
		t.Fatalf("expected explicit allowlist entry allowed in prod, got %q", got)
	}

	// 3. /ws/v1 skips CORS headers completely
	respWS := doOriginReq(http.MethodGet, "/ws/v1", "https://allowed.tinadec.dev")
	if got := respWS.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected /ws/v1 to skip CORS middleware headers, got %q", got)
	}

	// 4. End-to-end POST /api/v1/ws/ticket -> single-use /ws/v1 upgrade from cross-origin desktop client
	t.Setenv("DENV_CORS_ALLOWLIST", "")
	t.Setenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS", "")
	initBody, _ := json.Marshal(map[string]any{
		"workspace_name": "TicketTest",
		"admin_handle":   "owner",
		"admin_email":    "owner@ticket.local",
		"password":       "Password123!",
	})
	respInit, err := http.Post(ts.URL+"/api/v1/setup/init", "application/json", bytes.NewReader(initBody))
	if err != nil || respInit.StatusCode != http.StatusCreated {
		t.Fatalf("setup/init failed: resp=%v err=%v", respInit, err)
	}
	var initPayload struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(respInit.Body).Decode(&initPayload)
	respInit.Body.Close()

	reqTkt, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/ws/ticket", nil)
	reqTkt.Header.Set("Authorization", "Bearer "+initPayload.AccessToken)
	respTkt, err := http.DefaultClient.Do(reqTkt)
	if err != nil || respTkt.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/ws/ticket failed: resp=%v err=%v", respTkt, err)
	}
	var tktPayload struct {
		Ticket           string `json:"ticket"`
		ExpiresInSeconds int    `json:"expires_in_seconds"`
	}
	_ = json.NewDecoder(respTkt.Body).Decode(&tktPayload)
	respTkt.Body.Close()
	if !strings.HasPrefix(tktPayload.Ticket, "wst_") || tktPayload.ExpiresInSeconds <= 0 {
		t.Fatalf("unexpected ws ticket payload: %+v", tktPayload)
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1?ws_ticket=" + tktPayload.Ticket
	dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	wsConn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://127.0.0.1:54321"}},
	})
	if err != nil {
		t.Fatalf("expected /ws/v1 with valid ws_ticket to succeed in prod, got %v", err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "ok")
}
