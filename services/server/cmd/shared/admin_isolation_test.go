package shared_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestAdminMountDisabledWhenServeAdminUIFalse(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
	})
	if err != nil {
		t.Fatal(err)
	}

	// ServeWebUI=true, ServeAdminUI=false: /admin MUST NOT fall back to webui index.html
	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName:  "denv-no-admin",
		Mode:         protocol.HostModeSelfhost,
		Store:        st,
		Gate:         gate,
		IssuerURL:    "http://localhost:8090",
		DataDir:      tmp,
		ServeWebUI:   true,
		ServeAdminUI: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	for _, p := range []string{"/admin", "/admin/", "/admin/mail"} {
		code, _, _ := doJSONReq(t, http.MethodGet, ts.URL+p, "", nil, nil)
		if code != http.StatusNotFound {
			t.Fatalf("ServeAdminUI=false GET %s status=%d, want 404", p, code)
		}
	}

	// Root / still serves webui
	rootCode, _, _ := doJSONReq(t, http.MethodGet, ts.URL+"/", "", nil, nil)
	if rootCode != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200", rootCode)
	}
}
