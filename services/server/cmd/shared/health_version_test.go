package shared

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestHealthEndpointExposesStaticServerAndProtocolVersion(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "health_version.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{OfficialLicensePubkey: pub})
	if err != nil {
		t.Fatal(err)
	}

	fixedNow := int64(1735689600123)
	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8099",
		DataDir:     tmpDir,
		Clock:       func() int64 { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Default compile-time ServerVersion & ProtocolVersion
	resp, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET /api/v1/health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	var got protocol.ServerHealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode ServerHealthResponse: %v", err)
	}
	if got.Status != "ok" || got.Service != "denv-selfhost" || got.Mode != protocol.HostModeSelfhost || got.Time != fixedNow {
		t.Fatalf("existing health fields changed unexpectedly: %+v", got)
	}
	if got.ServerVersion != "0.1.0-dev" {
		t.Fatalf("expected default server_version '0.1.0-dev', got %q", got.ServerVersion)
	}
	if got.ProtocolVersion != int32(protocol.WireProtocolVersion) {
		t.Fatalf("expected protocol_version=%d, got %d", protocol.WireProtocolVersion, got.ProtocolVersion)
	}

	// 2. Simulate -ldflags override of ServerVersion
	orig := ServerVersion
	ServerVersion = "1.4.2-rc.1"
	t.Cleanup(func() { ServerVersion = orig })

	resp2, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET /api/v1/health (overridden): %v", err)
	}
	defer resp2.Body.Close()
	var got2 protocol.ServerHealthResponse
	if err := json.NewDecoder(resp2.Body).Decode(&got2); err != nil {
		t.Fatalf("decode overridden ServerHealthResponse: %v", err)
	}
	if got2.ServerVersion != "1.4.2-rc.1" || got2.ProtocolVersion != int32(protocol.WireProtocolVersion) {
		t.Fatalf("expected overridden server_version '1.4.2-rc.1' & protocol_version %d, got %+v", protocol.WireProtocolVersion, got2)
	}
}
