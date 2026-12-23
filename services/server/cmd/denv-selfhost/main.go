package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

// DefaultOfficialURL is the canonical Tinadec Official Identity & Registry Hub URL.
const DefaultOfficialURL = "https://denv.lincube.top"

// SelfhostConfig configures the denv-selfhost binary.
type SelfhostConfig struct {
	ListenAddr       string
	DataDir          string
	OfficialURL      string
	OfficialIssuer   string
	LicensePubkeyHex string
	LicensePubkeyPEM string
	IssuerURL        string
	TLSCertFile      string
	TLSKeyFile       string
	DevLocalAuth     bool
	OriginPatterns   []string
}

func loadSelfhostConfigFromEnvAndFlags(args []string) (SelfhostConfig, error) {
	devLocalAuth, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("DENV_DEV_ALLOW_LOCAL_AUTH")))
	cfg := SelfhostConfig{
		ListenAddr:       envOrDefault("DENV_LISTEN_ADDR", ":8090"),
		DataDir:          envOrDefault("DENV_DATA_DIR", "./data"),
		OfficialURL:      envOrDefault("DENV_OFFICIAL_URL", DefaultOfficialURL),
		OfficialIssuer:   strings.TrimSpace(os.Getenv("DENV_OFFICIAL_ISSUER")),
		LicensePubkeyHex: strings.TrimSpace(os.Getenv("DENV_LICENSE_PUBKEY_HEX")),
		LicensePubkeyPEM: strings.TrimSpace(os.Getenv("DENV_LICENSE_PUBKEY_PEM")),
		IssuerURL:        envOrDefault("DENV_PUBLIC_URL", "http://localhost:8090"),
		TLSCertFile:      envOrDefault("DENV_TLS_CERT_FILE", ""),
		TLSKeyFile:       envOrDefault("DENV_TLS_KEY_FILE", ""),
		DevLocalAuth:     devLocalAuth,
	}

	fs := flag.NewFlagSet("denv-selfhost", flag.ContinueOnError)
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Data directory for SQLite DB and attachment blobs")
	fs.StringVar(&cfg.OfficialURL, "official-url", cfg.OfficialURL, "Official Hub base URL (required for unified official accounts)")
	fs.StringVar(&cfg.OfficialIssuer, "official-issuer", cfg.OfficialIssuer, "Optional Official JWT issuer claim")
	fs.StringVar(&cfg.LicensePubkeyHex, "license-pubkey-hex", cfg.LicensePubkeyHex, "Override Official Ed25519 license pubkey hex")
	fs.StringVar(&cfg.LicensePubkeyPEM, "license-pubkey-pem", cfg.LicensePubkeyPEM, "Override Official Ed25519 license pubkey PEM")
	fs.StringVar(&cfg.IssuerURL, "public-url", cfg.IssuerURL, "Public base URL of this selfhost server")
	fs.StringVar(&cfg.TLSCertFile, "tls-cert-file", cfg.TLSCertFile, "TLS certificate PEM file; enables HTTPS when set together with -tls-key-file")
	fs.StringVar(&cfg.TLSKeyFile, "tls-key-file", cfg.TLSKeyFile, "TLS private key PEM file")
	fs.BoolVar(&cfg.DevLocalAuth, "dev-local-auth", cfg.DevLocalAuth, "Development escape hatch: allow standalone local password init without Official account")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return cfg, errors.New("-tls-cert-file and -tls-key-file must be set together")
	}
	if strings.TrimSpace(cfg.OfficialURL) == "" && !cfg.DevLocalAuth {
		cfg.OfficialURL = DefaultOfficialURL
	}
	return cfg, nil
}

// NewSelfhostServer opens SQLite, runs migrations, initializes LicenseGate, and builds the SelfHost server.
func NewSelfhostServer(ctx context.Context, cfg SelfhostConfig, exts shared.Extensions) (*shared.Server, *sqlitestore.SQLiteStore, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, nil, err
	}

	var officialPub ed25519.PublicKey
	var err error
	switch {
	case strings.TrimSpace(cfg.LicensePubkeyPEM) != "":
		officialPub, err = license.ParseEd25519PublicKeyHexOrPEM(cfg.LicensePubkeyPEM)
	case strings.TrimSpace(cfg.LicensePubkeyHex) != "":
		officialPub, err = license.ParseEd25519PublicKeyHexOrPEM(cfg.LicensePubkeyHex)
	default:
		if trimmedOff := strings.TrimRight(strings.TrimSpace(cfg.OfficialURL), "/"); trimmedOff != "" && trimmedOff != DefaultOfficialURL {
			if discPub, dErr := fetchOfficialDiscoveryPubkey(ctx, trimmedOff); dErr == nil && len(discPub) == ed25519.PublicKeySize {
				officialPub = discPub
				log.Printf("denv-selfhost discovered official license pubkey from %s", trimmedOff)
			}
		}
		if len(officialPub) != ed25519.PublicKeySize {
			officialPub, err = license.OfficialLicensePublicKeyFromEnv()
		}
	}
	if err != nil {
		return nil, nil, err
	}

	dbPath := filepath.Join(cfg.DataDir, "denv-selfhost.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		return nil, nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		return nil, nil, err
	}

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: officialPub,
		OfficialURL:           cfg.OfficialURL,
	})
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}

	if shared.IsZeroExtensions(exts) {
		exts = shared.DefaultM3Extensions()
	}

	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName:         "denv-selfhost",
		Mode:                protocol.HostModeSelfhost,
		Store:               st,
		Gate:                gate,
		IssuerURL:           cfg.IssuerURL,
		OfficialURL:         cfg.OfficialURL,
		OfficialIssuer:      cfg.OfficialIssuer,
		EnforceOfficialAuth: !cfg.DevLocalAuth,
		DataDir:             cfg.DataDir,
		ServeWebUI:          true,
		ServeAdminUI:        true,
		OriginPatterns:      cfg.OriginPatterns,
		Extensions:          exts,
	})
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	return srv, st, nil
}

func main() {
	cfg, err := loadSelfhostConfigFromEnvAndFlags(os.Args[1:])
	if err != nil {
		log.Fatalf("denv-selfhost config error: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, st, err := NewSelfhostServer(ctx, cfg, shared.DefaultM3Extensions())
	if err != nil {
		log.Fatalf("denv-selfhost startup error: %v", err)
	}
	defer func() { _ = st.Close() }()
	defer func() { _ = srv.Close() }()

	srv.StartBackgroundWorkers(ctx)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		// Plain HTTP unless a certificate and key are configured; both or neither is enforced above.
		scheme, serve := "http", func() error { return httpSrv.ListenAndServe() }
		if cfg.TLSCertFile != "" {
			scheme = "https"
			serve = func() error { return httpSrv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile) }
		}
		log.Printf("denv-selfhost listening on %s://%s (data_dir=%s)", scheme, cfg.ListenAddr, cfg.DataDir)
		if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			log.Printf("denv-selfhost shutdown warning: %v", err)
		}
	case err := <-errCh:
		if err != nil {
			log.Fatalf("denv-selfhost server error: %v", err)
		}
	}
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func fetchOfficialDiscoveryPubkey(ctx context.Context, officialURL string) (ed25519.PublicKey, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(officialURL, "/")+"/api/v1/official/discovery", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TinadecDenv-Selfhost")
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New("official discovery unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var doc struct {
		LicensePubkeyHex string `json:"license_pubkey_hex"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if strings.TrimSpace(doc.LicensePubkeyHex) == "" {
		return nil, errors.New("discovery missing license_pubkey_hex")
	}
	return license.ParseEd25519PublicKeyHexOrPEM(doc.LicensePubkeyHex)
}
