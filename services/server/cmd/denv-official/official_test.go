package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func doTestJSON(t *testing.T, method, targetURL, bearer string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, targetURL, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func TestOfficialHubAndSelfhostMandatoryUnifiedIdentity(t *testing.T) {
	t.Setenv("DENV_RTC_LOOPBACK_ONLY", "1")
	ctx := context.Background()

	// 1. Start real denv-official server
	offDir := t.TempDir()
	var officialTS *httptest.Server
	offSrv, offStore, licPub, err := NewOfficialServer(ctx, OfficialConfig{
		ListenAddr: "127.0.0.1:0",
		PublicURL:  "https://official.tinadec.test",
		DataDir:    offDir,
	}, shared.NewM3Extensions(shared.WithM3Config(shared.M3Config{
		DisableDefaultSTUN: true, IncludeLoopback: true, LoopbackOnly: true,
	})))
	if err != nil {
		t.Fatalf("NewOfficialServer: %v", err)
	}
	t.Cleanup(func() {
		_ = offSrv.Close()
		_ = offStore.Close()
	})
	officialTS = httptest.NewServer(offSrv.Handler())
	t.Cleanup(officialTS.Close)

	// Verify discovery endpoint exposes license pubkey hex
	code, discBody := doTestJSON(t, http.MethodGet, officialTS.URL+"/api/v1/official/discovery", "", nil)
	if code != http.StatusOK {
		t.Fatalf("discovery status=%d body=%s", code, string(discBody))
	}
	var disc struct {
		LicensePubkeyHex string `json:"license_pubkey_hex"`
		IssuerURL        string `json:"issuer_url"`
	}
	if err := json.Unmarshal(discBody, &disc); err != nil {
		t.Fatal(err)
	}
	if disc.LicensePubkeyHex != hex.EncodeToString(licPub) {
		t.Fatalf("discovery pubkey mismatch: got %q want %q", disc.LicensePubkeyHex, hex.EncodeToString(licPub))
	}

	// 2. Start real denv-selfhost pointing to denv-official with EnforceOfficialAuth=true
	shDir := t.TempDir()
	shStore, err := sqlitestore.Open(filepath.Join(shDir, "denv-selfhost.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shStore.Close() })
	if err := shStore.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	shGate, err := license.NewGate(ctx, shStore, shStore, shStore, license.GateConfig{
		OfficialLicensePubkey: licPub,
		OfficialURL:           officialTS.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	shSrv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName:         "denv-selfhost",
		Mode:                protocol.HostModeSelfhost,
		Store:               shStore,
		Gate:                shGate,
		IssuerURL:           "http://127.0.0.1:8090",
		OfficialURL:         officialTS.URL,
		OfficialIssuer:      "https://official.tinadec.test",
		EnforceOfficialAuth: true,
		DataDir:             shDir,
		Extensions: shared.NewM3Extensions(shared.WithM3Config(shared.M3Config{
			DisableDefaultSTUN: true, IncludeLoopback: true, LoopbackOnly: true,
		})),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shSrv.Close() })
	selfhostTS := httptest.NewServer(shSrv.Handler())
	t.Cleanup(selfhostTS.Close)

	// 3. Setup status reports official_auth_required=true and allow_local_auth=false
	code, statusBody := doTestJSON(t, http.MethodGet, selfhostTS.URL+"/api/v1/setup/status", "", nil)
	if code != http.StatusOK {
		t.Fatalf("setup/status failed: %d %s", code, string(statusBody))
	}
	var stResp struct {
		Initialized          bool   `json:"initialized"`
		OfficialAuthRequired bool   `json:"official_auth_required"`
		AllowLocalAuth       bool   `json:"allow_local_auth"`
		OfficialURL          string `json:"official_url"`
	}
	if err := json.Unmarshal(statusBody, &stResp); err != nil {
		t.Fatal(err)
	}
	if stResp.Initialized || !stResp.OfficialAuthRequired || stResp.AllowLocalAuth || stResp.OfficialURL != officialTS.URL {
		t.Fatalf("unexpected setup/status: %+v", stResp)
	}

	// 4. Local password setup/init MUST be rejected
	code, initReject := doTestJSON(t, http.MethodPost, selfhostTS.URL+"/api/v1/setup/init", "", map[string]any{
		"workspace_name": "Unauthorized Local",
		"admin_handle":   "localadmin",
		"admin_email":    "local@example.com",
		"admin_password": "Password123!",
	})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 from setup/init when official auth enforced, got %d %s", code, string(initReject))
	}

	// 5. Alice registers Official account on denv-official
	code, aliceRegBody := doTestJSON(t, http.MethodPost, officialTS.URL+"/api/v1/auth/register", "", map[string]any{
		"handle":       "alice",
		"email":        "alice@tinadec.dev",
		"password":     "Password123!",
		"display_name": "Alice Official",
	})
	if code != http.StatusCreated {
		t.Fatalf("official register alice failed: %d %s", code, string(aliceRegBody))
	}
	var aliceOffAuth protocol.AuthResponse
	if err := json.Unmarshal(aliceRegBody, &aliceOffAuth); err != nil {
		t.Fatal(err)
	}

	// 6. Alice creates setup_bind handoff code on denv-official and binds denv-selfhost
	code, handoffBody := doTestJSON(t, http.MethodPost, officialTS.URL+"/api/v1/official/handoff/create", aliceOffAuth.AccessToken, map[string]any{
		"intent":              "setup_bind",
		"return_to":           selfhostTS.URL,
		"instance_pubkey_hex": shGate.InstancePubkeyHex(),
	})
	if code != http.StatusCreated {
		t.Fatalf("handoff create failed: %d %s", code, string(handoffBody))
	}
	var handoffResp struct {
		Code      string `json:"code"`
		ReturnURL string `json:"return_url"`
	}
	if err := json.Unmarshal(handoffBody, &handoffResp); err != nil {
		t.Fatal(err)
	}

	code, bindBody := doTestJSON(t, http.MethodPost, selfhostTS.URL+"/api/v1/setup/official-bind", "", map[string]any{
		"code":                handoffResp.Code,
		"workspace_name":      "Acme SelfHost",
		"description":         "Bound to Tinadec Official",
		"registration_policy": "open",
	})
	if code != http.StatusCreated {
		t.Fatalf("official-bind failed: %d %s", code, string(bindBody))
	}
	var bindResp struct {
		AccessToken  string                   `json:"access_token"`
		RefreshToken string                   `json:"refresh_token"`
		User         protocol.UserDto         `json:"user"`
		Channel      protocol.ChannelDto      `json:"channel"`
		Policy       protocol.EffectivePolicy `json:"policy"`
	}
	if err := json.Unmarshal(bindBody, &bindResp); err != nil {
		t.Fatal(err)
	}
	if bindResp.User.ID != aliceOffAuth.User.ID {
		t.Fatalf("expected global unified Official user ID %q, got %q", aliceOffAuth.User.ID, bindResp.User.ID)
	}
	if bindResp.Policy.AllowLocalAuth {
		t.Fatalf("expected AllowLocalAuth=false on free official-bound selfhost, got policy=%+v", bindResp.Policy)
	}
	if bindResp.Policy.Source != protocol.LicenseSourceOfficialQuotaToken {
		t.Fatalf("expected OfficialQuotaToken source, got %s", bindResp.Policy.Source)
	}

	// Replaying the same handoff code MUST fail
	code, _ = doTestJSON(t, http.MethodPost, officialTS.URL+"/api/v1/official/handoff/exchange", "", map[string]any{
		"code":   handoffResp.Code,
		"intent": "setup_bind",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected replay handoff exchange 401, got %d", code)
	}

	// 7. Local password register & login on bound selfhost MUST be rejected
	code, localRegReject := doTestJSON(t, http.MethodPost, selfhostTS.URL+"/api/v1/auth/register", "", map[string]any{
		"handle":   "rogue",
		"email":    "rogue@example.com",
		"password": "Password123!",
	})
	if code != http.StatusForbidden {
		t.Fatalf("expected local register 403 on official-bound selfhost, got %d %s", code, string(localRegReject))
	}

	// 8. Bob registers Official account and joins selfhost via unified channel_login handoff
	code, bobRegBody := doTestJSON(t, http.MethodPost, officialTS.URL+"/api/v1/auth/register", "", map[string]any{
		"handle":       "bob",
		"email":        "bob@tinadec.dev",
		"password":     "Password123!",
		"display_name": "Bob Official",
	})
	if code != http.StatusCreated {
		t.Fatalf("official register bob failed: %d %s", code, string(bobRegBody))
	}
	var bobOffAuth protocol.AuthResponse
	if err := json.Unmarshal(bobRegBody, &bobOffAuth); err != nil {
		t.Fatal(err)
	}

	code, bobHandoffBody := doTestJSON(t, http.MethodPost, officialTS.URL+"/api/v1/official/handoff/create", bobOffAuth.AccessToken, map[string]any{
		"intent":     "channel_login",
		"return_to":  selfhostTS.URL,
		"channel_id": bindResp.Channel.ID,
	})
	if code != http.StatusCreated {
		t.Fatalf("bob handoff create failed: %d %s", code, string(bobHandoffBody))
	}
	var bobHandoff struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(bobHandoffBody, &bobHandoff); err != nil {
		t.Fatal(err)
	}

	code, bobExBody := doTestJSON(t, http.MethodPost, selfhostTS.URL+"/api/v1/auth/official/exchange", "", map[string]any{
		"code": bobHandoff.Code,
	})
	if code != http.StatusOK {
		t.Fatalf("bob selfhost official exchange failed: %d %s", code, string(bobExBody))
	}
	var bobSelfAuth struct {
		AccessToken  string           `json:"access_token"`
		RefreshToken string           `json:"refresh_token"`
		User         protocol.UserDto `json:"user"`
	}
	if err := json.Unmarshal(bobExBody, &bobSelfAuth); err != nil {
		t.Fatal(err)
	}
	if bobSelfAuth.User.ID != bobOffAuth.User.ID {
		t.Fatalf("expected Bob unified Official user ID %q, got %q", bobOffAuth.User.ID, bobSelfAuth.User.ID)
	}

	// Verify Bob's /api/v1/auth/me AND /api/v1/auth/refresh succeed even though AllowLocalAuth=false
	code, meBody := doTestJSON(t, http.MethodGet, selfhostTS.URL+"/api/v1/auth/me", bobSelfAuth.AccessToken, nil)
	if code != http.StatusOK {
		t.Fatalf("bob /auth/me failed: %d %s", code, string(meBody))
	}
	code, refBody := doTestJSON(t, http.MethodPost, selfhostTS.URL+"/api/v1/auth/refresh", "", map[string]any{
		"refresh_token": bobSelfAuth.RefreshToken,
	})
	if code != http.StatusOK {
		t.Fatalf("bob /auth/refresh failed on fam_sso_ session: %d %s", code, string(refBody))
	}

	// 9. Verify SelfHost HeartbeatSync against denv-official refreshes SignedQuotaToken
	pol, err := shGate.HeartbeatSync(ctx)
	if err != nil {
		t.Fatalf("HeartbeatSync failed: %v", err)
	}
	if pol.State != protocol.LicenseStateActive || pol.AllowLocalAuth {
		t.Fatalf("unexpected post-heartbeat policy: %+v", pol)
	}
}
