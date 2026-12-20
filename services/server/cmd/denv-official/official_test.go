package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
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

	// Verify Bob's /api/v1/auth/me, /api/v1/conversations, /api/v1/ws/ticket, AND /api/v1/auth/refresh
	// all succeed on an official-bound selfhost even though AllowLocalAuth=false.
	code, meBody := doTestJSON(t, http.MethodGet, selfhostTS.URL+"/api/v1/auth/me", bobSelfAuth.AccessToken, nil)
	if code != http.StatusOK {
		t.Fatalf("bob /auth/me failed: %d %s", code, string(meBody))
	}
	code, convBody := doTestJSON(t, http.MethodGet, selfhostTS.URL+"/api/v1/conversations", bobSelfAuth.AccessToken, nil)
	if code != http.StatusOK || !strings.Contains(string(convBody), "General") {
		t.Fatalf("bob /conversations failed on fam_sso_ session: %d %s", code, string(convBody))
	}
	code, wsBody := doTestJSON(t, http.MethodPost, selfhostTS.URL+"/api/v1/ws/ticket", bobSelfAuth.AccessToken, nil)
	if code != http.StatusOK {
		t.Fatalf("bob /ws/ticket failed on fam_sso_ session: %d %s", code, string(wsBody))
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

func TestOfficialGitHubOnlyAuthAndDesktopLoopbackFlow(t *testing.T) {
	t.Setenv("DENV_RTC_LOOPBACK_ONLY", "1")
	ctx := context.Background()

	// Mock GitHub OAuth + REST API server
	currentLogin := "octocat"
	currentAvatar := "https://avatars.githubusercontent.com/u/424242?v=1"
	ghMux := http.NewServeMux()
	ghMux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("client_id") != "gh_client_test" || r.FormValue("client_secret") != "gh_secret_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		shared.WriteJSON(w, http.StatusOK, map[string]any{
			"access_token": "ghu_mock_secret_token",
			"token_type":   "bearer",
		})
	})
	ghMux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_mock_secret_token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		shared.WriteJSON(w, http.StatusOK, map[string]any{
			"id":         424242,
			"login":      currentLogin,
			"name":       "Octo Cat",
			"email":      "",
			"avatar_url": currentAvatar,
			"html_url":   "https://github.com/" + currentLogin,
		})
	})
	ghMux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
		shared.WriteJSON(w, http.StatusOK, []map[string]any{
			{"email": "octo@tinadec.dev", "primary": true, "verified": true},
		})
	})
	ghTS := httptest.NewServer(ghMux)
	t.Cleanup(ghTS.Close)

	offSrv, offStore, _, err := NewOfficialServer(ctx, OfficialConfig{
		ListenAddr:       "127.0.0.1:0",
		PublicURL:        "https://official.tinadec.test",
		DataDir:          t.TempDir(),
		OfficialAuthMode: "github_only",
		GitHubAuth: shared.GitHubAuthConfig{
			ClientID:     "gh_client_test",
			ClientSecret: "gh_secret_test",
			AuthorizeURL: ghTS.URL + "/login/oauth/authorize",
			TokenURL:     ghTS.URL + "/login/oauth/access_token",
			APIBaseURL:   ghTS.URL,
		},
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
	offTS := httptest.NewServer(offSrv.Handler())
	t.Cleanup(offTS.Close)

	// 1. Password registration and login MUST be rejected in github_only mode
	code, regReject := doTestJSON(t, http.MethodPost, offTS.URL+"/api/v1/auth/register", "", map[string]any{
		"handle": "bypass", "email": "bypass@example.com", "password": "Password123!",
	})
	if code != http.StatusForbidden || !strings.Contains(string(regReject), "github_auth_required") {
		t.Fatalf("expected 403 github_auth_required on register, got %d %s", code, string(regReject))
	}
	code, loginReject := doTestJSON(t, http.MethodPost, offTS.URL+"/api/v1/auth/login", "", map[string]any{
		"identifier": "bypass", "password": "Password123!",
	})
	if code != http.StatusForbidden || !strings.Contains(string(loginReject), "github_auth_required") {
		t.Fatalf("expected 403 github_auth_required on login, got %d %s", code, string(loginReject))
	}

	// 2. Setup status advertises github_only and auth_methods=["github"]
	code, stBody := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/setup/status", "", nil)
	if code != http.StatusOK || !strings.Contains(string(stBody), `"github_auth_enabled":true`) || !strings.Contains(string(stBody), `"official_auth_mode":"github_only"`) {
		t.Fatalf("unexpected setup/status: %d %s", code, string(stBody))
	}

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	runGitHubDesktopLogin := func() (string, protocol.UserDto) {
		startURL := offTS.URL + "/api/v1/auth/github/start?intent=desktop_login&return_to=" + url.QueryEscape("http://127.0.0.1:45678/auth/callback")
		resp, err := noRedirect.Get(startURL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 from github/start, got %d", resp.StatusCode)
		}
		locU, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		state := locU.Query().Get("state")
		if state == "" {
			t.Fatalf("missing state in redirect: %s", locU.String())
		}

		cbResp, err := noRedirect.Get(offTS.URL + "/api/v1/auth/github/callback?code=gh_code_1&state=" + url.QueryEscape(state))
		if err != nil {
			t.Fatal(err)
		}
		_ = cbResp.Body.Close()
		if cbResp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 from github/callback, got %d", cbResp.StatusCode)
		}
		retU, err := url.Parse(cbResp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		ohc := retU.Query().Get("official_code")
		if !strings.HasPrefix(ohc, "ohc_") || retU.Query().Get("official_intent") != "desktop_login" {
			t.Fatalf("unexpected loopback callback redirect: %s", retU.String())
		}

		exCode, exBody := doTestJSON(t, http.MethodPost, offTS.URL+"/api/v1/official/handoff/exchange", "", map[string]any{
			"code":        ohc,
			"intent":      "desktop_login",
			"device_id":   "dev_office_1",
			"device_name": "TinadecOffice Windows",
		})
		if exCode != http.StatusOK {
			t.Fatalf("desktop_login handoff exchange failed: %d %s", exCode, string(exBody))
		}
		var exResp struct {
			AccessToken  string           `json:"access_token"`
			RefreshToken string           `json:"refresh_token"`
			User         protocol.UserDto `json:"user"`
		}
		if err := json.Unmarshal(exBody, &exResp); err != nil {
			t.Fatal(err)
		}
		if exResp.AccessToken == "" || exResp.RefreshToken == "" {
			t.Fatalf("expected official access & refresh tokens: %s", string(exBody))
		}
		if strings.Contains(string(exBody), "ghu_mock_secret_token") {
			t.Fatalf("GitHub access token MUST NEVER leak into official exchange response")
		}
		return exResp.AccessToken, exResp.User
	}

	// 3. First GitHub login creates Tinadec usr_* with raw GitHub avatar_url
	tok1, user1 := runGitHubDesktopLogin()
	if user1.AvatarURL != "https://avatars.githubusercontent.com/u/424242?v=1" || user1.Email != "octo@tinadec.dev" {
		t.Fatalf("unexpected GitHub-synced user1: %+v", user1)
	}
	code, meBody := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/auth/me", tok1, nil)
	if code != http.StatusOK {
		t.Fatalf("official /auth/me failed: %d %s", code, string(meBody))
	}

	// 4. Second GitHub login after renaming handle & changing avatar hits SAME usr_* and refreshes avatar_url
	currentLogin = "octocat_renamed"
	currentAvatar = "https://avatars.githubusercontent.com/u/424242?v=2"
	_, user2 := runGitHubDesktopLogin()
	if user2.ID != user1.ID {
		t.Fatalf("permanent GitHub numeric ID must map to same usr_*: got %q want %q", user2.ID, user1.ID)
	}
	if user2.AvatarURL != currentAvatar {
		t.Fatalf("expected synced raw GitHub avatar_url %q, got %q", currentAvatar, user2.AvatarURL)
	}
}

func TestOfficialAvatarLockedAndSuperAdminOps(t *testing.T) {
	t.Setenv("DENV_RTC_LOOPBACK_ONLY", "1")
	ctx := context.Background()

	activeUser := "admin"
	ghMux := http.NewServeMux()
	ghMux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		shared.WriteJSON(w, http.StatusOK, map[string]any{
			"access_token": "ghu_tok_" + activeUser,
			"token_type":   "bearer",
		})
	})
	ghMux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if activeUser == "admin" {
			shared.WriteJSON(w, http.StatusOK, map[string]any{
				"id":         1001,
				"login":      "wwiinnddyy",
				"name":       "Lincube",
				"email":      "lincube3@hotmail.com",
				"avatar_url": "https://avatars.githubusercontent.com/u/1001?v=4",
			})
			return
		}
		shared.WriteJSON(w, http.StatusOK, map[string]any{
			"id":         2002,
			"login":      "member_dev",
			"name":       "Member Dev",
			"email":      "member@tinadec.dev",
			"avatar_url": "https://avatars.githubusercontent.com/u/2002?v=4",
		})
	})
	ghMux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
		email := "lincube3@hotmail.com"
		if activeUser != "admin" {
			email = "member@tinadec.dev"
		}
		shared.WriteJSON(w, http.StatusOK, []map[string]any{
			{"email": email, "primary": true, "verified": true},
		})
	})
	ghTS := httptest.NewServer(ghMux)
	t.Cleanup(ghTS.Close)

	offSrv, offStore, _, err := NewOfficialServer(ctx, OfficialConfig{
		ListenAddr:          "127.0.0.1:0",
		PublicURL:           "https://denv.lincube.top",
		DataDir:             t.TempDir(),
		OfficialAuthMode:    "github_only",
		OpsAdminIdentifiers: []string{"lincube3@hotmail.com", "wwiinnddyy"},
		GitHubAuth: shared.GitHubAuthConfig{
			ClientID:     "gh_client_test",
			ClientSecret: "gh_secret_test",
			AuthorizeURL: ghTS.URL + "/login/oauth/authorize",
			TokenURL:     ghTS.URL + "/login/oauth/access_token",
			APIBaseURL:   ghTS.URL,
		},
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
	offTS := httptest.NewServer(offSrv.Handler())
	t.Cleanup(offTS.Close)

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	signIn := func(which string) (string, protocol.UserDto) {
		activeUser = which
		startURL := offTS.URL + "/api/v1/auth/github/start?intent=web_login&return_to=" + url.QueryEscape(offTS.URL+"/")
		resp, err := noRedirect.Get(startURL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		locU, _ := url.Parse(resp.Header.Get("Location"))
		state := locU.Query().Get("state")

		cbResp, err := noRedirect.Get(offTS.URL + "/api/v1/auth/github/callback?code=gh_code&state=" + url.QueryEscape(state))
		if err != nil {
			t.Fatal(err)
		}
		_ = cbResp.Body.Close()
		retU, _ := url.Parse(cbResp.Header.Get("Location"))
		ohc := retU.Query().Get("official_code")

		exCode, exBody := doTestJSON(t, http.MethodPost, offTS.URL+"/api/v1/official/handoff/exchange", "", map[string]any{
			"code":   ohc,
			"intent": "web_login",
		})
		if exCode != http.StatusOK {
			t.Fatalf("exchange failed (%s): %d %s", which, exCode, string(exBody))
		}
		var exResp struct {
			AccessToken string           `json:"access_token"`
			User        protocol.UserDto `json:"user"`
		}
		if err := json.Unmarshal(exBody, &exResp); err != nil {
			t.Fatal(err)
		}
		return exResp.AccessToken, exResp.User
	}

	adminTok, adminUser := signIn("admin")
	memberTok, memberUser := signIn("member")

	// 1. /auth/me reports is_ops_admin and avatar_locked accurately
	code, adminMe := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/auth/me", adminTok, nil)
	if code != http.StatusOK || !strings.Contains(string(adminMe), `"is_ops_admin":true`) || !strings.Contains(string(adminMe), `"avatar_locked":true`) {
		t.Fatalf("unexpected admin /auth/me: %d %s", code, string(adminMe))
	}
	code, memberMe := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/auth/me", memberTok, nil)
	if code != http.StatusOK || !strings.Contains(string(memberMe), `"is_ops_admin":false`) || !strings.Contains(string(memberMe), `"avatar_locked":true`) {
		t.Fatalf("unexpected member /auth/me: %d %s", code, string(memberMe))
	}

	// 2. Avatar modification via PATCH profile or POST /media/avatars is blocked with 403 avatar_managed_by_github
	code, patchReject := doTestJSON(t, http.MethodPatch, offTS.URL+"/api/v1/auth/me/profile", adminTok, map[string]any{
		"avatar_url": "https://evil.example/custom.png",
	})
	if code != http.StatusForbidden || !strings.Contains(string(patchReject), "avatar_managed_by_github") {
		t.Fatalf("expected 403 avatar_managed_by_github on PATCH avatar_url, got %d %s", code, string(patchReject))
	}
	code, uploadReject := doTestJSON(t, http.MethodPost, offTS.URL+"/api/v1/auth/me/avatar", adminTok, map[string]any{})
	if code != http.StatusForbidden || !strings.Contains(string(uploadReject), "avatar_managed_by_github") {
		t.Fatalf("expected 403 avatar_managed_by_github on POST /auth/me/avatar, got %d %s", code, string(uploadReject))
	}

	// Display name / status text update still succeeds without changing avatar
	code, patchOK := doTestJSON(t, http.MethodPatch, offTS.URL+"/api/v1/auth/me/profile", adminTok, map[string]any{
		"display_name": "Lincube Admin",
		"status_text":  "Building Tinadec",
	})
	if code != http.StatusOK || !strings.Contains(string(patchOK), "Lincube Admin") {
		t.Fatalf("expected display_name update to succeed, got %d %s", code, string(patchOK))
	}

	// 3. Non-admin gets 403 ops_admin_required on /api/v1/ops/*
	code, opsDeny := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/ops/overview", memberTok, nil)
	if code != http.StatusForbidden || !strings.Contains(string(opsDeny), "ops_admin_required") {
		t.Fatalf("expected 403 ops_admin_required for member, got %d %s", code, string(opsDeny))
	}

	// 4. Register a selfhost channel as member so ops can inspect, entitle, and mint offline license
	instPubHex := strings.Repeat("ab", 32)
	code, regBody := doTestJSON(t, http.MethodPost, offTS.URL+"/api/v1/registry/channels", memberTok, map[string]any{
		"name":                "Member Lab",
		"description":         "Team workspace",
		"host_mode":           "selfhost",
		"endpoint_url":        "https://lab.example.com",
		"instance_pubkey_hex": instPubHex,
	})
	if code != http.StatusCreated {
		t.Fatalf("register channel failed: %d %s", code, string(regBody))
	}
	var regResp struct {
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	if err := json.Unmarshal(regBody, &regResp); err != nil || regResp.Channel.ID == "" {
		t.Fatalf("parse register channel resp: %v %s", err, string(regBody))
	}
	regChannelID := regResp.Channel.ID

	// Member sees own channel in /api/v1/official/my-channels
	code, myChBody := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/official/my-channels", memberTok, nil)
	if code != http.StatusOK || !strings.Contains(string(myChBody), regChannelID) {
		t.Fatalf("my-channels failed: %d %s", code, string(myChBody))
	}

	// 5. Super Admin overview, users list, suspend/reactivate, channel entitlement, and offline license
	code, ovBody := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/ops/overview", adminTok, nil)
	if code != http.StatusOK || !strings.Contains(string(ovBody), `"total_users":2`) || !strings.Contains(string(ovBody), `"total_channels":1`) {
		t.Fatalf("ops/overview failed: %d %s", code, string(ovBody))
	}

	code, usersBody := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/ops/users", adminTok, nil)
	if code != http.StatusOK || !strings.Contains(string(usersBody), adminUser.ID) || !strings.Contains(string(usersBody), memberUser.ID) {
		t.Fatalf("ops/users failed: %d %s", code, string(usersBody))
	}

	// Cannot suspend self
	code, selfSuspend := doTestJSON(t, http.MethodPatch, offTS.URL+"/api/v1/ops/users/"+adminUser.ID+"/state", adminTok, map[string]any{"state": "suspended"})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 cannot_suspend_self, got %d %s", code, string(selfSuspend))
	}

	// Suspend then reactivate member
	code, suspBody := doTestJSON(t, http.MethodPatch, offTS.URL+"/api/v1/ops/users/"+memberUser.ID+"/state", adminTok, map[string]any{"state": "suspended"})
	if code != http.StatusOK || !strings.Contains(string(suspBody), `"state":"suspended"`) {
		t.Fatalf("suspend member failed: %d %s", code, string(suspBody))
	}
	code, actBody := doTestJSON(t, http.MethodPatch, offTS.URL+"/api/v1/ops/users/"+memberUser.ID+"/state", adminTok, map[string]any{"state": "active"})
	if code != http.StatusOK || !strings.Contains(string(actBody), `"state":"active"`) {
		t.Fatalf("reactivate member failed: %d %s", code, string(actBody))
	}

	// List channels & upgrade entitlement to Pro, then issue signed offline license
	code, chListBody := doTestJSON(t, http.MethodGet, offTS.URL+"/api/v1/ops/channels", adminTok, nil)
	if code != http.StatusOK || !strings.Contains(string(chListBody), "Member Lab") {
		t.Fatalf("ops/channels failed: %d %s", code, string(chListBody))
	}
	code, entBody := doTestJSON(t, http.MethodPut, offTS.URL+"/api/v1/ops/channels/"+regChannelID+"/entitlement", adminTok, map[string]any{
		"plan_tier":          "pro_expanded",
		"max_members":        100,
		"max_worker_devices": 25,
		"relay_enabled":      true,
		"allow_local_auth":   false,
		"grace_days":         30,
	})
	if code != http.StatusOK || !strings.Contains(string(entBody), `"plan_tier":"pro_expanded"`) {
		t.Fatalf("entitlement update failed: %d %s", code, string(entBody))
	}
	code, licBody := doTestJSON(t, http.MethodPost, offTS.URL+"/api/v1/ops/channels/"+regChannelID+"/license-file", adminTok, map[string]any{
		"instance_pubkey_hex": instPubHex,
	})
	if code != http.StatusOK || !strings.Contains(string(licBody), `"signature_b64"`) {
		t.Fatalf("license file mint failed: %d %s", code, string(licBody))
	}
}
