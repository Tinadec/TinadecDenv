package adminui_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/adminui"
	"tinadec.dev/denv/server/internal/webui"
)

func newAdminTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/admin", adminui.Handler())
	mux.Handle("/admin/", adminui.Handler())
	mux.Handle("/", webui.Handler())
	srv := httptest.NewServer(webui.PathTraversalGuard(mux))
	t.Cleanup(srv.Close)
	return srv
}

func TestAdminUIRedirectSPAFallbackAndIsolation(t *testing.T) {
	srv := newAdminTestServer(t)
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. /admin redirects cleanly to /admin/
	resp, err := noRedirectClient.Get(srv.URL + "/admin?tab=mail")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("GET /admin status=%d, want 301", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/admin/?tab=mail" {
		t.Fatalf("GET /admin Location=%q, want /admin/?tab=mail", loc)
	}

	// 2. /admin/ serves selfhost-admin HTML
	// Compare the mux's HTML directly: a proxy can rewrite responses per URL.
	getHTML := func(path string) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("GET %s: status=%d Content-Type=%q, want 200 text/html", path, w.Code, w.Header().Get("Content-Type"))
		}
		return w.Body.Bytes()
	}
	adminHTML := getHTML("/admin/")
	if !bytes.Contains(adminHTML, []byte("Admin")) {
		t.Fatalf("GET /admin/ expected selfhost-admin HTML, got: %s", adminHTML)
	}

	// 3. Extensionless SPA route under /admin/* falls back to admin index.html
	if !bytes.Equal(getHTML("/admin/diagnostics"), adminHTML) {
		t.Fatalf("GET /admin/diagnostics did not match /admin/ index.html")
	}

	// 4. Missing extensioned asset under /admin/ returns 404 (not SPA fallback)
	for _, missing := range []string{"/admin/assets/nonexistent.js", "/admin/missing.css"} {
		resp, err = http.Get(srv.URL + missing)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status=%d (body=%s), want 404", missing, resp.StatusCode, string(b))
		}
		var pd map[string]any
		if err := json.Unmarshal(b, &pd); err != nil || pd["code"] != "not_found" {
			t.Fatalf("GET %s expected not_found ProblemDetails, got %s", missing, string(b))
		}
	}

	// 5. Path traversal under /admin/ is blocked with 403
	for _, bad := range []string{"/admin/../../etc/passwd", "/admin/%2e%2e/secret.txt"} {
		resp, err = noRedirectClient.Get(srv.URL + bad)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s status=%d, want 403", bad, resp.StatusCode)
		}
	}

	// 6. POST /admin/ returns 405 Method Not Allowed
	resp, err = http.Post(srv.URL+"/admin/", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /admin/ status=%d, want 405", resp.StatusCode)
	}

	// 7. Root / still serves client-web (isolated from /admin/)
	if bytes.Equal(getHTML("/"), adminHTML) {
		t.Fatalf("GET / and GET /admin/ must serve distinct SPA bundles")
	}
}
