package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/protocol"
)

func TestSelfhostAdminMountAndAuthGuard(t *testing.T) {
	t.Setenv("DENV_RTC_LOOPBACK_ONLY", "1")
	ctx := context.Background()

	officialKey, err := auth.GenerateSigningKey("kid_admin_test")
	if err != nil {
		t.Fatal(err)
	}
	jwksMux := http.NewServeMux()
	jwksMux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		shared.WriteJSON(w, http.StatusOK, protocol.JwksResponse{Keys: []protocol.JwkDto{officialKey.JWK()}})
	})
	officialJWKS := httptest.NewServer(jwksMux)
	t.Cleanup(officialJWKS.Close)

	licPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	srv, st, err := NewSelfhostServer(ctx, SelfhostConfig{
		ListenAddr:       "127.0.0.1:0",
		DataDir:          t.TempDir(),
		OfficialURL:      officialJWKS.URL,
		LicensePubkeyHex: hex.EncodeToString(licPub),
		IssuerURL:        "http://localhost:8090",
	}, shared.Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(func() { _ = st.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. /admin redirects to /admin/
	rRedir, err := noRedirect.Get(ts.URL + "/admin")
	if err != nil {
		t.Fatal(err)
	}
	_ = rRedir.Body.Close()
	if rRedir.StatusCode != http.StatusMovedPermanently || rRedir.Header.Get("Location") != "/admin/" {
		t.Fatalf("GET /admin got status=%d loc=%q, want 301 /admin/", rRedir.StatusCode, rRedir.Header.Get("Location"))
	}

	// 2. /admin/ serves selfhost-admin SPA, completely isolated from / (client-web)
	rAdmin, err := http.Get(ts.URL + "/admin/")
	if err != nil {
		t.Fatal(err)
	}
	adminBody, _ := io.ReadAll(rAdmin.Body)
	_ = rAdmin.Body.Close()
	if rAdmin.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/ status=%d, want 200", rAdmin.StatusCode)
	}
	if !strings.Contains(string(adminBody), "Admin") {
		t.Fatalf("GET /admin/ expected selfhost-admin HTML, got: %s", string(adminBody))
	}

	rRoot, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	rootBody, _ := io.ReadAll(rRoot.Body)
	_ = rRoot.Body.Close()
	if rRoot.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200", rRoot.StatusCode)
	}
	if !strings.Contains(string(rootBody), "<title>Tinadec</title>") {
		t.Fatalf("GET / expected client-web HTML, got: %s", string(rootBody))
	}
	if string(rootBody) == string(adminBody) {
		t.Fatalf("GET / and GET /admin/ must serve distinct SPA bundles")
	}

	// 3. Activate channel with owner ticket
	const boundChn = "chn_01JADMINMOUNT001"
	nowSec := time.Now().Unix()
	ownerTicket, err := auth.SignJWT(officialKey, auth.TokenClaims{
		Iss:    officialJWKS.URL,
		Sub:    "usr_owner_admin",
		Aud:    boundChn,
		Handle: "owner",
		Name:   "Channel Owner",
		IAT:    nowSec,
		Exp:    nowSec + 600,
		JTI:    "jti_owner_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	actPayload, _ := json.Marshal(map[string]any{
		"mode":       "official_bind",
		"channel_id": boundChn,
		"name":       "Enterprise Ops Channel",
	})
	actReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/setup/activate", bytes.NewReader(actPayload))
	actReq.Header.Set("Content-Type", "application/json")
	actReq.Header.Set("Authorization", "Bearer "+ownerTicket)
	actResp, err := http.DefaultClient.Do(actReq)
	if err != nil {
		t.Fatal(err)
	}
	actBody, _ := io.ReadAll(actResp.Body)
	_ = actResp.Body.Close()
	if actResp.StatusCode != http.StatusOK {
		t.Fatalf("setup/activate failed: %d %s", actResp.StatusCode, string(actBody))
	}

	// 4. Unauthenticated access to admin APIs -> 401
	for _, endpoint := range []string{
		"/api/v1/admin/session",
		"/api/v1/admin/members",
		"/api/v1/admin/diagnostics",
		"/api/v1/admin/email-settings",
	} {
		resp, err := http.Get(ts.URL + endpoint)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET %s status=%d, want 401", endpoint, resp.StatusCode)
		}
	}

	// 5. Invite and join a regular member -> must receive 403 forbidden on admin endpoints
	invPayload, _ := json.Marshal(map[string]any{"base_role": "member"})
	invReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/channel/invites", bytes.NewReader(invPayload))
	invReq.Header.Set("Content-Type", "application/json")
	invReq.Header.Set("Authorization", "Bearer "+ownerTicket)
	invResp, err := http.DefaultClient.Do(invReq)
	if err != nil {
		t.Fatal(err)
	}
	var invOut protocol.InviteResponse
	_ = json.NewDecoder(invResp.Body).Decode(&invOut)
	_ = invResp.Body.Close()
	if invResp.StatusCode != http.StatusCreated || invOut.InviteCode == "" {
		t.Fatalf("create invite failed: status=%d", invResp.StatusCode)
	}

	memberTicket, err := auth.SignJWT(officialKey, auth.TokenClaims{
		Iss:    officialJWKS.URL,
		Sub:    "usr_regular_member",
		Aud:    boundChn,
		Handle: "bob",
		Name:   "Regular Bob",
		IAT:    nowSec,
		Exp:    nowSec + 600,
		JTI:    "jti_member_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	joinPayload, _ := json.Marshal(map[string]any{
		"invite_code":  invOut.InviteCode,
		"handle":       "bob",
		"display_name": "Regular Bob",
	})
	joinReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/channel/join", bytes.NewReader(joinPayload))
	joinReq.Header.Set("Content-Type", "application/json")
	joinReq.Header.Set("Authorization", "Bearer "+memberTicket)
	joinResp, err := http.DefaultClient.Do(joinReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = joinResp.Body.Close()
	if joinResp.StatusCode != http.StatusCreated {
		t.Fatalf("member join failed: %d", joinResp.StatusCode)
	}

	for _, endpoint := range []string{
		"/api/v1/admin/session",
		"/api/v1/admin/members",
		"/api/v1/admin/diagnostics",
		"/api/v1/admin/email-settings",
	} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+endpoint, nil)
		req.Header.Set("Authorization", "Bearer "+memberTicket)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("member GET %s status=%d (body=%s), want 403", endpoint, resp.StatusCode, string(b))
		}
	}

	// Non-admin PUT /api/v1/settings/email also rejected with 403
	mailReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/settings/email", strings.NewReader(`{"smtp_host":"smtp.example.com","smtp_port":587,"smtp_user":"bot","from_address":"bot@example.com","use_tls":true,"inbound_mode":"disabled"}`))
	mailReq.Header.Set("Content-Type", "application/json")
	mailReq.Header.Set("Authorization", "Bearer "+memberTicket)
	mailResp, err := http.DefaultClient.Do(mailReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = mailResp.Body.Close()
	if mailResp.StatusCode != http.StatusForbidden {
		t.Fatalf("member PUT /api/v1/settings/email status=%d, want 403", mailResp.StatusCode)
	}

	// 6. Owner access to admin endpoints succeeds (200)
	for _, endpoint := range []string{
		"/api/v1/admin/session",
		"/api/v1/admin/members",
		"/api/v1/admin/diagnostics",
		"/api/v1/admin/email-settings",
	} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+endpoint, nil)
		req.Header.Set("Authorization", "Bearer "+ownerTicket)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("owner GET %s status=%d (body=%s), want 200", endpoint, resp.StatusCode, string(b))
		}
	}
}
