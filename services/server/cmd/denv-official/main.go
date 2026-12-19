package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/pgstore"
)

// OfficialConfig configures the denv-official control-plane and unified identity server.
type OfficialConfig struct {
	ListenAddr           string
	PublicURL            string
	DataDir              string
	PGDSN                string
	LicensePrivkeyHex    string
	LicensePrivkeyPEM    string
	LicensePrivkeyFile   string
	LicenseKeyID         string
	OfficialAuthMode     string
	GitHubAuth           shared.GitHubAuthConfig
	TLSCertFile          string
	TLSKeyFile           string
	OriginPatterns       []string
	OpsAdminIdentifiers  []string
	OpsBootstrapHandle   string
	OpsBootstrapEmail    string
	OpsBootstrapPassword string
}

func loadOfficialConfigFromEnvAndFlags(args []string) (OfficialConfig, error) {
	cfg := OfficialConfig{
		ListenAddr:           envOrDefault("DENV_LISTEN_ADDR", ":8091"),
		PublicURL:            envOrDefault("DENV_PUBLIC_URL", "https://official.tinadec.dev"),
		DataDir:              envOrDefault("DENV_DATA_DIR", "./official-data"),
		PGDSN:                strings.TrimSpace(os.Getenv("DENV_PG_DSN")),
		LicensePrivkeyHex:    strings.TrimSpace(os.Getenv("DENV_LICENSE_PRIVATE_KEY_HEX")),
		LicensePrivkeyPEM:    strings.TrimSpace(os.Getenv("DENV_LICENSE_PRIVATE_KEY_PEM")),
		LicensePrivkeyFile:   strings.TrimSpace(os.Getenv("DENV_LICENSE_PRIVATE_KEY_FILE")),
		LicenseKeyID:         envOrDefault("DENV_LICENSE_KEY_ID", "official_license_1"),
		OfficialAuthMode:     strings.TrimSpace(os.Getenv("DENV_OFFICIAL_AUTH_MODE")),
		GitHubAuth: shared.GitHubAuthConfig{
			ClientID:     strings.TrimSpace(os.Getenv("DENV_GITHUB_CLIENT_ID")),
			ClientSecret: strings.TrimSpace(os.Getenv("DENV_GITHUB_CLIENT_SECRET")),
			CallbackURL:  strings.TrimSpace(os.Getenv("DENV_GITHUB_CALLBACK_URL")),
		},
		TLSCertFile:          strings.TrimSpace(os.Getenv("DENV_TLS_CERT_FILE")),
		TLSKeyFile:           strings.TrimSpace(os.Getenv("DENV_TLS_KEY_FILE")),
		OriginPatterns:       splitCSV(os.Getenv("DENV_CORS_ORIGINS")),
		OpsAdminIdentifiers:  splitCSV(os.Getenv("DENV_OPS_ADMIN_IDENTIFIERS")),
		OpsBootstrapHandle:   strings.TrimSpace(os.Getenv("DENV_OPS_BOOTSTRAP_HANDLE")),
		OpsBootstrapEmail:    strings.TrimSpace(os.Getenv("DENV_OPS_BOOTSTRAP_EMAIL")),
		OpsBootstrapPassword: strings.TrimSpace(os.Getenv("DENV_OPS_BOOTSTRAP_PASSWORD")),
	}

	var corsCSV string
	fs := flag.NewFlagSet("denv-official", flag.ContinueOnError)
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	fs.StringVar(&cfg.PublicURL, "public-url", cfg.PublicURL, "Official Hub public base URL and JWT issuer")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Data directory for blobs, keys, and optional SQLite DB")
	fs.StringVar(&cfg.PGDSN, "pg-dsn", cfg.PGDSN, "PostgreSQL DSN for production multi-tenant Official Hub (empty uses SQLite fallback)")
	fs.StringVar(&cfg.LicensePrivkeyHex, "license-privkey-hex", cfg.LicensePrivkeyHex, "Official Ed25519 license signing private key (hex)")
	fs.StringVar(&cfg.LicensePrivkeyPEM, "license-privkey-pem", cfg.LicensePrivkeyPEM, "Official Ed25519 license signing private key (PEM)")
	fs.StringVar(&cfg.LicensePrivkeyFile, "license-privkey-file", cfg.LicensePrivkeyFile, "Path to Official Ed25519 license signing private key file")
	fs.StringVar(&cfg.LicenseKeyID, "license-key-id", cfg.LicenseKeyID, "Official Ed25519 license signing key id (kid)")
	fs.StringVar(&cfg.OfficialAuthMode, "auth-mode", cfg.OfficialAuthMode, "Official auth mode: github_only (default when GitHub configured), hybrid, or password")
	fs.StringVar(&cfg.GitHubAuth.ClientID, "github-client-id", cfg.GitHubAuth.ClientID, "GitHub App / OAuth App Client ID")
	fs.StringVar(&cfg.GitHubAuth.ClientSecret, "github-client-secret", cfg.GitHubAuth.ClientSecret, "GitHub App / OAuth App Client Secret")
	fs.StringVar(&cfg.GitHubAuth.CallbackURL, "github-callback-url", cfg.GitHubAuth.CallbackURL, "Optional explicit GitHub OAuth callback URL")
	fs.StringVar(&cfg.TLSCertFile, "tls-cert-file", cfg.TLSCertFile, "TLS certificate PEM file")
	fs.StringVar(&cfg.TLSKeyFile, "tls-key-file", cfg.TLSKeyFile, "TLS private key PEM file")
	fs.StringVar(&corsCSV, "cors-origins", strings.Join(cfg.OriginPatterns, ","), "Comma-separated CORS origin patterns")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if corsCSV != "" {
		cfg.OriginPatterns = splitCSV(corsCSV)
	}
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return cfg, errors.New("-tls-cert-file and -tls-key-file must be set together")
	}
	return cfg, nil
}

// NewOfficialServer opens PostgreSQL (if PGDSN set) or OfficialSQLiteStore, loads/generates
// the Official Ed25519 license signing key, and builds the HostModeOfficialCloud server.
func NewOfficialServer(ctx context.Context, cfg OfficialConfig, exts shared.Extensions) (*shared.Server, store.Store, ed25519.PublicKey, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = "./official-data"
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, nil, nil, err
	}

	licPriv, err := loadOrCreateLicensePrivateKey(cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	licPub := licPriv.Public().(ed25519.PublicKey)

	var st store.Store
	if strings.TrimSpace(cfg.PGDSN) != "" {
		pg, pgErr := pgstore.Open(ctx, cfg.PGDSN)
		if pgErr != nil {
			return nil, nil, nil, pgErr
		}
		if mErr := pg.Migrate(ctx); mErr != nil {
			_ = pg.Close()
			return nil, nil, nil, mErr
		}
		st = pg
	} else {
		sq, sqErr := OpenOfficialSQLiteStore(ctx, filepath.Join(cfg.DataDir, "denv-official.db"))
		if sqErr != nil {
			return nil, nil, nil, sqErr
		}
		st = sq
	}

	if shared.IsZeroExtensions(exts) {
		exts = shared.DefaultM3Extensions()
	}

	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName:          "denv-official",
		Mode:                 protocol.HostModeOfficialCloud,
		Store:                st,
		Gate:                 nil,
		IssuerURL:            strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/"),
		LicensePrivateKey:    licPriv,
		LicenseKeyID:         cfg.LicenseKeyID,
		OfficialAuthMode:     cfg.OfficialAuthMode,
		GitHubAuth:           cfg.GitHubAuth,
		DataDir:              cfg.DataDir,
		ServeWebUI:           true,
		ServeAdminUI:         false,
		ServeOpsUI:           true,
		OpsAdminIdentifiers:  cfg.OpsAdminIdentifiers,
		OpsBootstrapHandle:   cfg.OpsBootstrapHandle,
		OpsBootstrapEmail:    cfg.OpsBootstrapEmail,
		OpsBootstrapPassword: cfg.OpsBootstrapPassword,
		OriginPatterns:       cfg.OriginPatterns,
		Extensions:           exts,
	})
	if err != nil {
		_ = st.Close()
		return nil, nil, nil, err
	}
	return srv, st, licPub, nil
}

func loadOrCreateLicensePrivateKey(cfg OfficialConfig) (ed25519.PrivateKey, error) {
	if raw := strings.TrimSpace(cfg.LicensePrivkeyHex); raw != "" {
		return parseEd25519PrivateKey(raw)
	}
	if raw := strings.TrimSpace(cfg.LicensePrivkeyPEM); raw != "" {
		return parseEd25519PrivateKey(raw)
	}
	keyFile := strings.TrimSpace(cfg.LicensePrivkeyFile)
	if keyFile == "" {
		keyFile = filepath.Join(cfg.DataDir, "official-license-ed25519.key")
	}
	if b, err := os.ReadFile(keyFile); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return parseEd25519PrivateKey(string(b))
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(keyFile, []byte(hex.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("persist official license private key: %w", err)
	}
	return priv, nil
}

func parseEd25519PrivateKey(raw string) (ed25519.PrivateKey, error) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "BEGIN ") {
		block, _ := pem.Decode([]byte(s))
		if block == nil {
			return nil, errors.New("invalid PEM license private key")
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse PKCS8 license private key: %w", err)
		}
		edPriv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("PEM key is not an Ed25519 private key")
		}
		return edPriv, nil
	}
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil {
		return nil, fmt.Errorf("decode hex license private key: %w", err)
	}
	switch len(b) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(b), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(b), nil
	default:
		return nil, fmt.Errorf("invalid Ed25519 private key length %d (want 32 seed or 64 private key bytes)", len(b))
	}
}

func main() {
	cfg, err := loadOfficialConfigFromEnvAndFlags(os.Args[1:])
	if err != nil {
		log.Fatalf("denv-official config error: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, st, licPub, err := NewOfficialServer(ctx, cfg, shared.DefaultM3Extensions())
	if err != nil {
		log.Fatalf("denv-official startup error: %v", err)
	}
	defer func() { _ = st.Close() }()
	defer func() { _ = srv.Close() }()

	srv.StartBackgroundWorkers(ctx)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	storeBackend := "sqlite"
	if strings.TrimSpace(cfg.PGDSN) != "" {
		storeBackend = "postgres"
	}

	errCh := make(chan error, 1)
	go func() {
		scheme, serve := "http", func() error { return httpSrv.ListenAndServe() }
		if cfg.TLSCertFile != "" {
			scheme = "https"
			serve = func() error { return httpSrv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile) }
		}
		log.Printf(
			"denv-official listening on %s://%s (public_url=%s store=%s license_pubkey_hex=%s)",
			scheme, cfg.ListenAddr, cfg.PublicURL, storeBackend, hex.EncodeToString(licPub),
		)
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
			log.Printf("denv-official shutdown warning: %v", err)
		}
	case err := <-errCh:
		if err != nil {
			log.Fatalf("denv-official server error: %v", err)
		}
	}
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
