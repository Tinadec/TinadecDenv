package gateway_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/license"
)

func dialWithOrigin(t *testing.T, urlStr string, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	opts := &websocket.DialOptions{}
	if origin != "" {
		opts.HTTPHeader = http.Header{"Origin": []string{origin}}
	}
	return websocket.Dial(ctx, urlStr, opts)
}

func TestGatewayWSOriginHardeningAndOneTimeTicket(t *testing.T) {
	fx := newGatewayFixture(t, 5*time.Second)

	// 1. Native client (no Origin header) is allowed
	cNative, _, err := dialWithOrigin(t, fx.wsURL, "")
	if err != nil {
		t.Fatalf("expected native WS client without Origin to succeed, got %v", err)
	}
	_ = cNative.Close(websocket.StatusNormalClosure, "ok")

	// 2. Same-host browser Origin is allowed
	sameOrigin := fx.srv.URL
	cSame, _, err := dialWithOrigin(t, fx.wsURL, sameOrigin)
	if err != nil {
		t.Fatalf("expected same-host Origin %q to succeed, got %v", sameOrigin, err)
	}
	_ = cSame.Close(websocket.StatusNormalClosure, "ok")

	// 3. Untrusted cross-origin MUST be rejected even when OriginPatterns is empty (NO InsecureSkipVerify default!)
	_, respEvil, err := dialWithOrigin(t, fx.wsURL, "https://evil.attacker.example")
	if err == nil {
		t.Fatalf("expected untrusted cross-origin WS upgrade to fail")
	}
	if respEvil == nil || respEvil.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for untrusted Origin, got resp=%v err=%v", respEvil, err)
	}

	// 4. Malformed / non-http(s) Origin MUST be rejected
	_, respBad, err := dialWithOrigin(t, fx.wsURL, "javascript:alert(1)")
	if err == nil || respBad == nil || respBad.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for invalid Origin, got resp=%v err=%v", respBad, err)
	}

	// 5. Production mode: loopback desktop origin blocked by default unless explicitly enabled
	origProd := license.ProductionBuild
	license.ProductionBuild = "true"
	t.Cleanup(func() { license.ProductionBuild = origProd })

	t.Setenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS", "")
	t.Setenv("DENV_WS_ORIGIN_PATTERNS", "")
	t.Setenv("DENV_CORS_ALLOWLIST", "")

	_, respLoopBlocked, err := dialWithOrigin(t, fx.wsURL, "http://127.0.0.1:49152")
	if err == nil || respLoopBlocked == nil || respLoopBlocked.StatusCode != http.StatusForbidden {
		t.Fatalf("expected loopback origin blocked in production by default, got resp=%v err=%v", respLoopBlocked, err)
	}

	// Wildcard "*" in DENV_WS_ORIGIN_PATTERNS MUST NOT bypass production origin check
	t.Setenv("DENV_WS_ORIGIN_PATTERNS", "*")
	_, respWild, err := dialWithOrigin(t, fx.wsURL, "https://evil.attacker.example")
	if err == nil || respWild == nil || respWild.StatusCode != http.StatusForbidden {
		t.Fatalf("expected wildcard * ignored in production mode, got resp=%v err=%v", respWild, err)
	}
	t.Setenv("DENV_WS_ORIGIN_PATTERNS", "")

	// Enabling DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS=true permits controlled desktop loopback origin
	t.Setenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS", "true")
	cLoop, _, err := dialWithOrigin(t, fx.wsURL, "http://127.0.0.1:49152")
	if err != nil {
		t.Fatalf("expected loopback origin allowed when DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS=true, got %v", err)
	}
	_ = cLoop.Close(websocket.StatusNormalClosure, "ok")
	t.Setenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS", "")

	// 6. Explicit OriginPatterns allows listed origin and blocks others
	hubExplicit, err := gateway.NewHub(gateway.Config{
		Store:          fx.st,
		AuthProvider:   fx.authProv,
		LicenseGate:    fx.gate,
		OriginPatterns: []string{"https://app.tinadec.dev", "*.corp.tinadec.dev"},
		Clock:          fx.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewHub explicit: %v", err)
	}
	tsExplicit := httptest.NewServer(http.HandlerFunc(hubExplicit.ServeWS))
	t.Cleanup(tsExplicit.Close)
	wsExplicit := "ws" + strings.TrimPrefix(tsExplicit.URL, "http")

	cAllow1, _, err := dialWithOrigin(t, wsExplicit, "https://app.tinadec.dev")
	if err != nil {
		t.Fatalf("expected explicit OriginPattern match to succeed, got %v", err)
	}
	_ = cAllow1.Close(websocket.StatusNormalClosure, "ok")

	cAllow2, _, err := dialWithOrigin(t, wsExplicit, "https://chat.corp.tinadec.dev")
	if err != nil {
		t.Fatalf("expected subdomain host pattern match to succeed, got %v", err)
	}
	_ = cAllow2.Close(websocket.StatusNormalClosure, "ok")

	_, respDeny, err := dialWithOrigin(t, wsExplicit, "https://other.example.com")
	if err == nil || respDeny == nil || respDeny.StatusCode != http.StatusForbidden {
		t.Fatalf("expected non-matching origin rejected with 403, got resp=%v err=%v", respDeny, err)
	}

	// 7. One-time WS ticket allows a single cross-origin upgrade and rejects replay / expiry
	ticket, err := fx.hub.IssueWSTicket(fx.channelID, "usr_owner", 5*time.Second)
	if err != nil || !strings.HasPrefix(ticket, "wst_") {
		t.Fatalf("IssueWSTicket failed: ticket=%q err=%v", ticket, err)
	}
	cTicket, _, err := dialWithOrigin(t, fx.wsURL+"?ws_ticket="+ticket, "http://127.0.0.1:51234")
	if err != nil {
		t.Fatalf("expected valid one-time ws_ticket to succeed, got %v", err)
	}
	_ = cTicket.Close(websocket.StatusNormalClosure, "ok")

	// Reusing the same ticket MUST fail with 401 Unauthorized
	_, respReplay, err := dialWithOrigin(t, fx.wsURL+"?ws_ticket="+ticket, "http://127.0.0.1:51234")
	if err == nil || respReplay == nil || respReplay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed ws_ticket, got resp=%v err=%v", respReplay, err)
	}

	// Expired ticket MUST fail with 401 Unauthorized
	expTicket, err := fx.hub.IssueWSTicket(fx.channelID, "usr_owner", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("IssueWSTicket exp: %v", err)
	}
	fx.nowMs.Add(200)
	_, respExp, err := dialWithOrigin(t, fx.wsURL+"?ws_ticket="+expTicket, "http://127.0.0.1:51234")
	if err == nil || respExp == nil || respExp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on expired ws_ticket, got resp=%v err=%v", respExp, err)
	}
}
