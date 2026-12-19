package main

import (
	"strings"
	"testing"
)

func TestLoadSelfhostConfigTLSFromFlags(t *testing.T) {
	t.Setenv("DENV_TLS_CERT_FILE", "")
	t.Setenv("DENV_TLS_KEY_FILE", "")
	cfg, err := loadSelfhostConfigFromEnvAndFlags([]string{"-tls-cert-file", "c.pem", "-tls-key-file", "k.pem"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLSCertFile != "c.pem" || cfg.TLSKeyFile != "k.pem" {
		t.Fatalf("unexpected tls config: cert=%q key=%q", cfg.TLSCertFile, cfg.TLSKeyFile)
	}
}

func TestLoadSelfhostConfigTLSDefaultsToPlainHTTP(t *testing.T) {
	t.Setenv("DENV_TLS_CERT_FILE", "")
	t.Setenv("DENV_TLS_KEY_FILE", "")
	cfg, err := loadSelfhostConfigFromEnvAndFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLSCertFile != "" || cfg.TLSKeyFile != "" {
		t.Fatalf("tls must stay disabled by default: cert=%q key=%q", cfg.TLSCertFile, cfg.TLSKeyFile)
	}
}

func TestLoadSelfhostConfigTLSRequiresBothFiles(t *testing.T) {
	t.Setenv("DENV_TLS_CERT_FILE", "")
	t.Setenv("DENV_TLS_KEY_FILE", "")
	_, err := loadSelfhostConfigFromEnvAndFlags([]string{"-tls-cert-file", "c.pem"})
	if err == nil || !strings.Contains(err.Error(), "must be set together") {
		t.Fatalf("expected the paired-file error, got %v", err)
	}
}

func TestLoadSelfhostConfigDefaultsToOfficialAccountEnforcement(t *testing.T) {
	t.Setenv("DENV_OFFICIAL_URL", "")
	t.Setenv("DENV_DEV_ALLOW_LOCAL_AUTH", "")
	cfg, err := loadSelfhostConfigFromEnvAndFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OfficialURL != DefaultOfficialURL {
		t.Fatalf("expected default official url %q, got %q", DefaultOfficialURL, cfg.OfficialURL)
	}
	if cfg.DevLocalAuth {
		t.Fatalf("expected DevLocalAuth=false by default")
	}
}
