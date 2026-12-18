package auth_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(t time.Time) *fakeClock {
	return &fakeClock{now: t}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func openTestSQLiteStore(t *testing.T) *sqlitestore.SQLiteStore {
	t.Helper()
	st, err := sqlitestore.Open(filepath.Join(t.TempDir(), "auth_test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		_ = st.Close()
		t.Fatalf("migrate sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestPasswordArgon2idAndValidation(t *testing.T) {
	hash, err := auth.HashPassword("StrongPass123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected PHC format: %s", hash)
	}
	ok, err := auth.VerifyPassword("StrongPass123!", hash)
	if err != nil || !ok {
		t.Fatalf("expected VerifyPassword true, got ok=%v err=%v", ok, err)
	}
	ok, err = auth.VerifyPassword("WrongPass123!", hash)
	if err != nil || ok {
		t.Fatalf("expected VerifyPassword false on wrong password, got ok=%v err=%v", ok, err)
	}

	if err := auth.ValidateHandle("a"); !errors.Is(err, auth.ErrValidation) {
		t.Fatalf("expected ErrValidation for short handle, got %v", err)
	}
	if err := auth.ValidateHandle("bad handle!"); !errors.Is(err, auth.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid chars handle, got %v", err)
	}
	if err := auth.ValidateHandle("alice_01.dev-1"); err != nil {
		t.Fatalf("expected valid handle, got %v", err)
	}
	if _, err := auth.NormalizeAndValidateEmail("not-an-email"); !errors.Is(err, auth.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid email, got %v", err)
	}
	em, err := auth.NormalizeAndValidateEmail("  Alice@Example.COM ")
	if err != nil || em != "alice@example.com" {
		t.Fatalf("expected normalized email, got %q err=%v", em, err)
	}
	if err := auth.ValidatePassword("short"); !errors.Is(err, auth.ErrValidation) {
		t.Fatalf("expected ErrValidation for short password, got %v", err)
	}
}

func TestBuiltInAuthRegisterLoginRefreshLogoutAndTicket(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	clk := newFakeClock(time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC))

	key, err := auth.GenerateSigningKey("kid_test_1")
	if err != nil {
		t.Fatalf("GenerateSigningKey: %v", err)
	}
	prov, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
		Issuer:    "https://official.tinadec.dev",
		AccessTTL: 1 * time.Hour,
		TicketTTL: 5 * time.Minute,
		Clock:     clk.Now,
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	// Register omitting DisplayName -> defaults to Handle
	regResp, err := prov.Register(ctx, protocol.RegisterRequest{
		Handle:   "Alice_01",
		Email:    "ALICE@example.com",
		Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !strings.HasPrefix(regResp.User.ID, "usr_") {
		t.Fatalf("expected usr_ prefix, got %s", regResp.User.ID)
	}
	if regResp.User.DisplayName != "Alice_01" {
		t.Fatalf("expected DisplayName default to Handle, got %q", regResp.User.DisplayName)
	}
	if regResp.User.Email != "alice@example.com" {
		t.Fatalf("expected lowercased email, got %q", regResp.User.Email)
	}

	// Ensure password_hash is never exposed in AuthResponse JSON
	rawResp, _ := json.Marshal(regResp)
	if strings.Contains(string(rawResp), "password_hash") || strings.Contains(string(rawResp), "$argon2id$") {
		t.Fatalf("password hash leaked in AuthResponse: %s", rawResp)
	}

	// Case-insensitive duplicate handle / email -> 409 conflict
	_, err = prov.Register(ctx, protocol.RegisterRequest{
		Handle:   "alice_01",
		Email:    "other@example.com",
		Password: "Password123!",
	})
	if !errors.Is(err, auth.ErrDuplicateUser) {
		t.Fatalf("expected ErrDuplicateUser on case-insensitive handle, got %v", err)
	}

	// Login anti-enumeration: unknown user vs wrong password produce identical invalid_credentials
	_, errUnknown := prov.Login(ctx, protocol.LoginRequest{
		Identifier: "nobody@example.com",
		Password:   ptrStr("Password123!"),
		DeviceID:   "dev_1",
		DeviceName: "WinPC",
		ClientKind: protocol.ClientKindDesktopAot,
	})
	_, errWrongPw := prov.Login(ctx, protocol.LoginRequest{
		Identifier: "ALICE@EXAMPLE.COM",
		Password:   ptrStr("WrongPass123!"),
		DeviceID:   "dev_1",
		DeviceName: "WinPC",
		ClientKind: protocol.ClientKindDesktopAot,
	})
	if !errors.Is(errUnknown, auth.ErrInvalidCredentials) || !errors.Is(errWrongPw, auth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for both, got unknown=%v wrongPw=%v", errUnknown, errWrongPw)
	}

	// Valid login by handle (case-insensitive)
	loginResp, err := prov.Login(ctx, protocol.LoginRequest{
		Identifier: "alice_01",
		Password:   ptrStr("Password123!"),
		DeviceID:   "dev_1",
		DeviceName: "WinPC",
		ClientKind: protocol.ClientKindDesktopAot,
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	// JWKS + AccessToken verification
	jwksResp, err := prov.JWKS(ctx)
	if err != nil || len(jwksResp.Keys) != 1 {
		t.Fatalf("JWKS: %v keys=%d", err, len(jwksResp.Keys))
	}
	if jwksResp.Keys[0].Kty != "OKP" || jwksResp.Keys[0].Crv != "Ed25519" || jwksResp.Keys[0].Alg != "EdDSA" {
		t.Fatalf("unexpected JWK: %+v", jwksResp.Keys[0])
	}
	principal, err := prov.AuthenticateAccessToken(ctx, loginResp.AccessToken)
	if err != nil || principal.UserID != regResp.User.ID {
		t.Fatalf("AuthenticateAccessToken failed: principal=%+v err=%v", principal, err)
	}

	// Refresh rotation R1 -> R2, then replay R1 revokes family so R2 fails
	r1 := loginResp.RefreshToken
	refResp, err := prov.Refresh(ctx, protocol.RefreshRequest{RefreshToken: r1, DeviceID: "dev_1"})
	if err != nil {
		t.Fatalf("Refresh R1->R2: %v", err)
	}
	r2 := refResp.RefreshToken
	if r2 == r1 {
		t.Fatalf("expected rotated refresh token != old")
	}
	if _, err := prov.AuthenticateAccessToken(ctx, refResp.AccessToken); err != nil {
		t.Fatalf("new access token after refresh failed: %v", err)
	}

	// Replay R1
	if _, err := prov.Refresh(ctx, protocol.RefreshRequest{RefreshToken: r1, DeviceID: "dev_1"}); !errors.Is(err, auth.ErrRefreshTokenReused) {
		t.Fatalf("expected ErrRefreshTokenReused on R1 replay, got %v", err)
	}
	// R2 must now also be revoked!
	if _, err := prov.Refresh(ctx, protocol.RefreshRequest{RefreshToken: r2, DeviceID: "dev_1"}); !errors.Is(err, auth.ErrRefreshTokenReused) {
		t.Fatalf("expected R2 revoked after R1 replay, got %v", err)
	}

	// ChannelTicket strict aud isolation
	ticketResp, err := prov.MintChannelTicket(ctx, principal, protocol.ChannelTicketRequest{ChannelID: "chn_01ALPHA"})
	if err != nil {
		t.Fatalf("MintChannelTicket: %v", err)
	}
	if _, err := prov.AuthenticateChannelTicket(ctx, ticketResp.TicketJWT, "chn_01ALPHA"); err != nil {
		t.Fatalf("AuthenticateChannelTicket on chn_01ALPHA failed: %v", err)
	}
	if _, err := prov.AuthenticateChannelTicket(ctx, ticketResp.TicketJWT, "chn_01BETA"); !errors.Is(err, auth.ErrInvalidTicketAudience) {
		t.Fatalf("expected ErrInvalidTicketAudience on chn_01BETA, got %v", err)
	}

	// Logout with empty LogoutRequest falls back to Bearer Principal.SessionID & invalidates access token
	freshLogin, err := prov.Login(ctx, protocol.LoginRequest{
		Identifier: "alice@example.com",
		Password:   ptrStr("Password123!"),
		DeviceID:   "dev_2",
		DeviceName: "Browser",
		ClientKind: protocol.ClientKindPwaWasm,
	})
	if err != nil {
		t.Fatalf("freshLogin: %v", err)
	}
	freshPrincipal, err := prov.AuthenticateAccessToken(ctx, freshLogin.AccessToken)
	if err != nil {
		t.Fatalf("AuthenticateAccessToken fresh: %v", err)
	}
	out, err := prov.Logout(ctx, &freshPrincipal, protocol.LogoutRequest{})
	if err != nil || !out.Revoked {
		t.Fatalf("Logout failed: out=%+v err=%v", out, err)
	}
	if _, err := prov.AuthenticateAccessToken(ctx, freshLogin.AccessToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after logout, got %v", err)
	}

	// Expiry boundary: exp == nowSec is valid, nowSec == exp + 1 is invalid
	expLogin, err := prov.Login(ctx, protocol.LoginRequest{
		Identifier: "alice@example.com",
		Password:   ptrStr("Password123!"),
		DeviceID:   "dev_3",
		DeviceName: "Browser",
		ClientKind: protocol.ClientKindPwaWasm,
	})
	if err != nil {
		t.Fatalf("expLogin: %v", err)
	}
	clk.Advance(1 * time.Hour)
	if _, err := prov.AuthenticateAccessToken(ctx, expLogin.AccessToken); err != nil {
		t.Fatalf("expected token valid at exact exp boundary, got %v", err)
	}
	clk.Advance(1 * time.Second)
	if _, err := prov.AuthenticateAccessToken(ctx, expLogin.AccessToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized at exp+1s, got %v", err)
	}
}

type mockEnterpriseGate struct {
	allow     bool
	channelID string
	maxMem    int32
}

func (g *mockEnterpriseGate) AllowLocalAuth(context.Context) bool   { return g.allow }
func (g *mockEnterpriseGate) BoundChannelID(context.Context) string { return g.channelID }
func (g *mockEnterpriseGate) MaxMembers(context.Context) int32      { return g.maxMem }

func TestEnterpriseLocalAuthGateAndEnrollment(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	nowMs := time.Now().UnixMilli()
	chnID := "chn_01ENTERPRISE"

	// Create singleton channel with 0 members? CreateChannelSingleton inserts owner_user_id,
	// so with maxMembers=2, 1 additional registered user succeeds and 2nd additional hits quota.
	_, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:               chnID,
			SingletonLock:    1,
			Name:             "Corp",
			DefaultChatStyle: protocol.ChatStyleBubble,
			OwnerUserID:      "usr_seed_owner",
			CreatedAt:        nowMs,
			UpdatedAt:        nowMs,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID:   chnID,
			UserID:      "usr_seed_owner",
			Handle:      "seed_owner",
			DisplayName: "Seed Owner",
			BaseRole:    protocol.BaseRoleOwner,
			JoinedAt:    nowMs,
			UpdatedAt:   nowMs,
		},
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton: %v", err)
	}

	gate := &mockEnterpriseGate{allow: false, channelID: chnID, maxMem: 2}
	key, _ := auth.GenerateSigningKey("kid_ent")
	prov, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
		Issuer:          "https://selfhost.corp.local",
		EnrollInChannel: true,
	}, gate)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	// Disabled -> 403 local_auth_disabled on register/login/refresh/JWKS
	if _, err := prov.Register(ctx, protocol.RegisterRequest{Handle: "bob1", Email: "bob1@corp.local", Password: "Password123!"}); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled on register, got %v", err)
	}
	if _, err := prov.JWKS(ctx); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled on JWKS, got %v", err)
	}

	// Unlock Enterprise local auth
	gate.allow = true
	resp, err := prov.Register(ctx, protocol.RegisterRequest{Handle: "bob1", Email: "bob1@corp.local", Password: "Password123!"})
	if err != nil {
		t.Fatalf("Enterprise Register: %v", err)
	}
	// Verify aud == chnID
	jwksResp, _ := prov.JWKS(ctx)
	claims, err := auth.VerifyJWTWithDtos(resp.AccessToken, jwksResp.Keys, auth.VerifyJWTOpts{
		ExpectedIss: "https://selfhost.corp.local",
		ExpectedAud: chnID,
		RequireExp:  true,
	})
	if err != nil || claims.Aud != chnID {
		t.Fatalf("expected aud=%s, got claims=%+v err=%v", chnID, claims, err)
	}
	// Verify enrolled in channel_members
	mem, err := st.GetChannelMember(ctx, chnID, resp.User.ID)
	if err != nil || mem.BaseRole != protocol.BaseRoleMember {
		t.Fatalf("expected channel member enrolled, got mem=%+v err=%v", mem, err)
	}

	// Next registration exceeds maxMem=2
	if _, err := prov.Register(ctx, protocol.RegisterRequest{Handle: "bob2", Email: "bob2@corp.local", Password: "Password123!"}); !errors.Is(err, auth.ErrMemberQuotaExceeded) {
		t.Fatalf("expected ErrMemberQuotaExceeded, got %v", err)
	}
}

func TestJWTAlgorithmsEdDSA_ES256_RS256_AndRejectNone(t *testing.T) {
	nowSec := time.Now().Unix()

	// ES256 (ECDSA P-256 raw 64B r||s)
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P256: %v", err)
	}
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	ecPriv.X.FillBytes(xBytes)
	ecPriv.Y.FillBytes(yBytes)
	yStr := base64.RawURLEncoding.EncodeToString(yBytes)
	ecJWK := auth.JWK{
		Kty: "EC", Crv: "P-256", Kid: "ec_1", Use: "sig", Alg: "ES256",
		X: base64.RawURLEncoding.EncodeToString(xBytes), Y: &yStr,
	}
	esTok := signTestES256(t, ecPriv, "ec_1", map[string]any{
		"iss": "https://idp.example", "sub": "u1", "aud": "client_1", "iat": nowSec, "exp": nowSec + 300,
	})
	if _, err := auth.VerifyJWT(esTok, []auth.JWK{ecJWK}, auth.VerifyJWTOpts{
		ExpectedIss: "https://idp.example", ExpectedAud: "client_1", NowSec: nowSec, RequireExp: true,
	}); err != nil {
		t.Fatalf("ES256 VerifyJWT failed: %v", err)
	}

	// RS256 (RSA PKCS1v15 SHA-256)
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA: %v", err)
	}
	rsaJWK := auth.JWK{
		Kty: "RSA", Kid: "rsa_1", Use: "sig", Alg: "RS256",
		N: base64.RawURLEncoding.EncodeToString(rsaPriv.N.Bytes()),
		E: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaPriv.E)).Bytes()),
	}
	rsTok := signTestRS256(t, rsaPriv, "rsa_1", map[string]any{
		"iss": "https://idp.example", "sub": "u2", "aud": []string{"client_1"}, "iat": nowSec, "exp": nowSec + 300,
	})
	if _, err := auth.VerifyJWT(rsTok, []auth.JWK{rsaJWK}, auth.VerifyJWTOpts{
		ExpectedIss: "https://idp.example", ExpectedAud: "client_1", NowSec: nowSec, RequireExp: true,
	}); err != nil {
		t.Fatalf("RS256 VerifyJWT failed: %v", err)
	}

	// Reject alg=none
	noneHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	nonePay := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://idp.example","sub":"u1","exp":9999999999}`))
	if _, err := auth.VerifyJWT(noneHdr+"."+nonePay+".", []auth.JWK{ecJWK}, auth.VerifyJWTOpts{}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for alg=none, got %v", err)
	}
}

func TestExternalOIDCProviderPKCEAndFaultModes(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	clk := newFakeClock(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC))

	localKey, _ := auth.GenerateSigningKey("kid_local")
	builtIn, err := auth.NewBuiltInAuthProvider(st, nil, st, localKey, auth.BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
		Clock:  clk.Now,
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	idpKey, _ := auth.GenerateSigningKey("kid_idp_1")
	var srvURL string
	var nextMode string
	var useJSONTokenOnly = true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 srvURL,
				"authorization_endpoint": srvURL + "/authorize",
				"token_endpoint":         srvURL + "/token",
				"jwks_uri":               srvURL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{idpKey.JWK()}})
		case "/token":
			if useJSONTokenOnly && !strings.Contains(r.Header.Get("Content-Type"), "application/json") {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request"})
				return
			}
			if nextMode == "token_500" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			nowSec := clk.Now().Unix()
			claims := map[string]any{
				"iss":                srvURL,
				"sub":                "monaca_user_42",
				"aud":                "denv_client",
				"preferred_username": "monaca_alice",
				"email":              "monaca_alice@example.com",
				"name":               "Monaca Alice",
				"iat":                nowSec,
				"exp":                nowSec + 300,
			}
			switch nextMode {
			case "expired_id":
				claims["exp"] = nowSec - 10
			case "wrong_iss":
				claims["iss"] = "https://evil.example"
			case "wrong_aud":
				claims["aud"] = "other_client"
			}
			idTok, _ := auth.SignJWT(idpKey, claims)
			if nextMode == "bad_sig" {
				parts := strings.Split(idTok, ".")
				idTok = parts[0] + "." + parts[1] + ".AAAA"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "idp_acc",
				"id_token":     idTok,
				"token_type":   "Bearer",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	oidcProv, err := auth.NewExternalOIDCProvider(st, builtIn, []auth.OIDCProviderConfig{
		{
			Name:     "monaca",
			Issuer:   srvURL,
			ClientID: "denv_client",
		},
	}, srv.Client(), clk.Now)
	if err != nil {
		t.Fatalf("NewExternalOIDCProvider: %v", err)
	}

	// Unknown provider -> 404
	if _, err := oidcProv.Authorize(ctx, "unknown", "st1", "ch1", "S256", "https://app/cb"); !errors.Is(err, auth.ErrSSOProviderNotFound) {
		t.Fatalf("expected ErrSSOProviderNotFound, got %v", err)
	}
	// Non-S256 rejected
	if _, err := oidcProv.Authorize(ctx, "monaca", "st1", "ch1", "plain", "https://app/cb"); !errors.Is(err, auth.ErrValidation) {
		t.Fatalf("expected ErrValidation for plain PKCE, got %v", err)
	}

	verifier := "super_secret_pkce_verifier_1234567890"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	// Happy path (including auto fallback from form -> JSON on mock IdP!)
	authRes, err := oidcProv.Authorize(ctx, "monaca", "state_1", challenge, "S256", "https://app/cb")
	if err != nil || !strings.Contains(authRes.AuthorizeURL, "code_challenge_method=S256") {
		t.Fatalf("Authorize failed: res=%+v err=%v", authRes, err)
	}
	cb1, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code:         "code_1",
		State:        "state_1",
		CodeVerifier: verifier,
		RedirectURI:  "https://app/cb",
		DeviceID:     "dev_sso_1",
		DeviceName:   "Desktop",
		ClientKind:   protocol.ClientKindDesktopAot,
	})
	if err != nil {
		t.Fatalf("Callback 1 failed: %v", err)
	}

	// Replay same state -> invalid_state
	if _, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "code_1", State: "state_1", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "dev_sso_1", DeviceName: "Desktop", ClientKind: protocol.ClientKindDesktopAot,
	}); !errors.Is(err, auth.ErrInvalidState) {
		t.Fatalf("expected ErrInvalidState on state replay, got %v", err)
	}

	// Repeat login with same (provider, subject) resolves to exact same usr_*
	if _, err := oidcProv.Authorize(ctx, "monaca", "state_2", challenge, "S256", "https://app/cb"); err != nil {
		t.Fatalf("Authorize 2: %v", err)
	}
	cb2, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "code_2", State: "state_2", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "dev_sso_2", DeviceName: "Desktop", ClientKind: protocol.ClientKindDesktopAot,
	})
	if err != nil || cb2.User.ID != cb1.User.ID {
		t.Fatalf("expected idempotent SSO user ID %s, got %s err=%v", cb1.User.ID, cb2.User.ID, err)
	}

	// Bad PKCE verifier -> invalid_pkce_verifier
	_, _ = oidcProv.Authorize(ctx, "monaca", "state_pkce", challenge, "S256", "https://app/cb")
	if _, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c", State: "state_pkce", CodeVerifier: "wrong_verifier", RedirectURI: "https://app/cb",
		DeviceID: "d", DeviceName: "d", ClientKind: protocol.ClientKindPwaWasm,
	}); !errors.Is(err, auth.ErrInvalidPKCEVerifier) {
		t.Fatalf("expected ErrInvalidPKCEVerifier, got %v", err)
	}

	// Fault modes: token 500, expired id_token, wrong_iss, wrong_aud, bad_sig
	faultCases := []struct {
		mode string
		want error
	}{
		{"token_500", auth.ErrOIDCTokenExchangeFailed},
		{"expired_id", auth.ErrInvalidIDToken},
		{"wrong_iss", auth.ErrInvalidIDToken},
		{"wrong_aud", auth.ErrInvalidIDToken},
		{"bad_sig", auth.ErrInvalidIDToken},
	}
	for _, fc := range faultCases {
		nextMode = fc.mode
		stKey := "state_" + fc.mode
		_, _ = oidcProv.Authorize(ctx, "monaca", stKey, challenge, "S256", "https://app/cb")
		_, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
			Code: "c", State: stKey, CodeVerifier: verifier, RedirectURI: "https://app/cb",
			DeviceID: "d", DeviceName: "d", ClientKind: protocol.ClientKindPwaWasm,
		})
		if !errors.Is(err, fc.want) {
			t.Fatalf("fault %s: expected %v, got %v", fc.mode, fc.want, err)
		}
	}
}

func ptrStr(s string) *string { return &s }

func signTestES256(t *testing.T, priv *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]string{"alg": "ES256", "typ": "JWT", "kid": kid})
	pay, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func signTestRS256(t *testing.T, priv *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	pay, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("rsa sign: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// Verify ed25519 key type compatibility
var _ ed25519.PublicKey

func TestLogoutCrossUserIDORRejected(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	key, _ := auth.GenerateSigningKey("kid_idor")
	prov, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	aliceReg, err := prov.Register(ctx, protocol.RegisterRequest{
		Handle: "alice_idor", Email: "alice_idor@example.com", Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("Register alice: %v", err)
	}
	bobReg, err := prov.Register(ctx, protocol.RegisterRequest{
		Handle: "bob_idor", Email: "bob_idor@example.com", Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("Register bob: %v", err)
	}

	alicePrincipal, err := prov.AuthenticateAccessToken(ctx, aliceReg.AccessToken)
	if err != nil {
		t.Fatalf("Auth alice: %v", err)
	}
	bobPrincipal, err := prov.AuthenticateAccessToken(ctx, bobReg.AccessToken)
	if err != nil {
		t.Fatalf("Auth bob: %v", err)
	}

	// Nil principal attempting SessionID logout -> ErrUnauthorized
	if _, err := prov.Logout(ctx, nil, protocol.LogoutRequest{SessionID: &bobPrincipal.SessionID}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for nil principal SessionID logout, got %v", err)
	}

	// Alice attempting to revoke Bob's SessionID -> ErrUnauthorized
	if _, err := prov.Logout(ctx, &alicePrincipal, protocol.LogoutRequest{SessionID: &bobPrincipal.SessionID}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for cross-user SessionID logout, got %v", err)
	}

	// Bob's session must remain active
	if _, err := prov.AuthenticateAccessToken(ctx, bobReg.AccessToken); err != nil {
		t.Fatalf("Bob access token should still be valid after Alice IDOR attempt: %v", err)
	}

	// Alice revoking her own SessionID succeeds
	if out, err := prov.Logout(ctx, &alicePrincipal, protocol.LogoutRequest{SessionID: &alicePrincipal.SessionID}); err != nil || !out.Revoked {
		t.Fatalf("expected Alice own-session logout to succeed, got out=%+v err=%v", out, err)
	}
	if _, err := prov.AuthenticateAccessToken(ctx, aliceReg.AccessToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected Alice token invalid after self-logout, got %v", err)
	}
}

func TestEnterpriseOIDCAllowedWhenLocalAuthDisabled(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	clk := newFakeClock(time.Date(2026, 11, 27, 13, 0, 0, 0, time.UTC))
	nowMs := clk.Now().UnixMilli()
	chnID := "chn_01ENT_OIDC"

	_, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID: chnID, SingletonLock: 1, Name: "EntOIDC",
			DefaultChatStyle: protocol.ChatStyleBubble, OwnerUserID: "usr_seed",
			CreatedAt: nowMs, UpdatedAt: nowMs,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID: chnID, UserID: "usr_seed", Handle: "seed", DisplayName: "Seed",
			BaseRole: protocol.BaseRoleOwner, JoinedAt: nowMs, UpdatedAt: nowMs,
		},
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton: %v", err)
	}

	gate := &mockEnterpriseGate{allow: true, channelID: chnID, maxMem: 10}
	localKey, _ := auth.GenerateSigningKey("kid_ent_oidc")
	builtIn, err := auth.NewBuiltInAuthProvider(st, st, st, localKey, auth.BuiltInConfig{
		Issuer:          "https://selfhost.corp.local",
		EnrollInChannel: true,
		Clock:           clk.Now,
	}, gate)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	// Register a local user while allow=true, then disable local auth
	localUserResp, err := builtIn.Register(ctx, protocol.RegisterRequest{
		Handle: "local_emp", Email: "local_emp@corp.local", Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("Register local user: %v", err)
	}
	gate.allow = false

	// Local Register/Login/JWKS/Authenticate/Refresh/Logout must all fail with ErrLocalAuthDisabled
	if _, err := builtIn.Register(ctx, protocol.RegisterRequest{
		Handle: "local2", Email: "local2@corp.local", Password: "Password123!",
	}); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled on Register, got %v", err)
	}
	if _, err := builtIn.Login(ctx, protocol.LoginRequest{
		Identifier: "local_emp", Password: ptrStr("Password123!"),
		DeviceID: "d1", DeviceName: "PC", ClientKind: protocol.ClientKindDesktopAot,
	}); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled on Login, got %v", err)
	}
	if _, err := builtIn.JWKS(ctx); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled on JWKS, got %v", err)
	}
	if _, err := builtIn.AuthenticateAccessToken(ctx, localUserResp.AccessToken); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled on local AuthenticateAccessToken, got %v", err)
	}
	if _, err := builtIn.Refresh(ctx, protocol.RefreshRequest{RefreshToken: localUserResp.RefreshToken, DeviceID: "d1"}); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled on local Refresh, got %v", err)
	}

	// Configure ExternalOIDCProvider against mock IdP
	idpKey, _ := auth.GenerateSigningKey("kid_idp_ent")
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{idpKey.JWK()}})
		case "/token":
			nowSec := clk.Now().Unix()
			idTok, _ := auth.SignJWT(idpKey, map[string]any{
				"iss":                srvURL,
				"sub":                "sso_emp_1",
				"aud":                "denv_ent",
				"preferred_username": "sso_emp",
				"email":              "sso_emp@corp.local",
				"name":               "SSO Emp",
				"iat":                nowSec,
				"exp":                nowSec + 300,
			})
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "acc", "id_token": idTok, "token_type": "Bearer"})
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	oidcProv, err := auth.NewExternalOIDCProvider(st, builtIn, []auth.OIDCProviderConfig{
		{
			Name:         "monaca",
			Issuer:       srvURL,
			AuthorizeURL: srvURL + "/authorize",
			TokenURL:     srvURL + "/token",
			JWKSURL:      srvURL + "/jwks.json",
			ClientID:     "denv_ent",
		},
	}, srv.Client(), clk.Now)
	if err != nil {
		t.Fatalf("NewExternalOIDCProvider: %v", err)
	}

	verifier := "oidc_enterprise_pkce_verifier_123456789"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	if _, err := oidcProv.Authorize(ctx, "monaca", "st_ent_1", challenge, "S256", "https://corp.local/cb"); err != nil {
		t.Fatalf("OIDC Authorize: %v", err)
	}
	ssoResp, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "code_ent", State: "st_ent_1", CodeVerifier: verifier, RedirectURI: "https://corp.local/cb",
		DeviceID: "dev_sso_ent", DeviceName: "Corp Laptop", ClientKind: protocol.ClientKindDesktopAot,
	})
	if err != nil {
		t.Fatalf("OIDC Callback: %v", err)
	}

	// OIDC user MUST be able to AuthenticateAccessToken, Refresh, and Logout even with allow_local_auth=false
	ssoPrincipal, err := builtIn.AuthenticateAccessToken(ctx, ssoResp.AccessToken)
	if err != nil || ssoPrincipal.UserID != ssoResp.User.ID {
		t.Fatalf("expected OIDC AuthenticateAccessToken to succeed, got principal=%+v err=%v", ssoPrincipal, err)
	}
	refResp, err := builtIn.Refresh(ctx, protocol.RefreshRequest{RefreshToken: ssoResp.RefreshToken, DeviceID: ""})
	if err != nil {
		t.Fatalf("expected OIDC Refresh to succeed, got err=%v", err)
	}
	refPrincipal, err := builtIn.AuthenticateAccessToken(ctx, refResp.AccessToken)
	if err != nil {
		t.Fatalf("expected refreshed OIDC access token to authenticate, got %v", err)
	}
	if out, err := builtIn.Logout(ctx, &refPrincipal, protocol.LogoutRequest{}); err != nil || !out.Revoked {
		t.Fatalf("expected OIDC Logout to succeed, got out=%+v err=%v", out, err)
	}
	if _, err := builtIn.AuthenticateAccessToken(ctx, refResp.AccessToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after OIDC logout, got %v", err)
	}
}

func TestEnterpriseConcurrentRegisterQuotaBlocksOrphanLogin(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	nowMs := time.Now().UnixMilli()
	chnID := "chn_01RACE"

	_, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID: chnID, SingletonLock: 1, Name: "RaceCorp",
			DefaultChatStyle: protocol.ChatStyleBubble, OwnerUserID: "usr_seed",
			CreatedAt: nowMs, UpdatedAt: nowMs,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID: chnID, UserID: "usr_seed", Handle: "seed", DisplayName: "Seed",
			BaseRole: protocol.BaseRoleOwner, JoinedAt: nowMs, UpdatedAt: nowMs,
		},
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton: %v", err)
	}

	gate := &mockEnterpriseGate{allow: true, channelID: chnID, maxMem: 3}
	key, _ := auth.GenerateSigningKey("kid_race")
	prov, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
		Issuer:          "https://selfhost.corp.local",
		EnrollInChannel: true,
	}, gate)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	// Launch 6 concurrent registrations against maxMembers=3 (1 seed + 2 open slots)
	const n = 6
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = prov.Register(ctx, protocol.RegisterRequest{
				Handle:   fmt.Sprintf("racer_%d", idx),
				Email:    fmt.Sprintf("racer_%d@corp.local", idx),
				Password: "Password123!",
			})
		}(i)
	}
	wg.Wait()

	var okCount, quotaCount int
	for i := 0; i < n; i++ {
		if errs[i] == nil {
			okCount++
		} else if errors.Is(errs[i], auth.ErrMemberQuotaExceeded) {
			quotaCount++
		} else {
			t.Fatalf("unexpected error for racer_%d: %v", i, errs[i])
		}
	}
	if okCount != 2 || quotaCount != 4 {
		t.Fatalf("expected 2 successes and 4 quota rejections, got ok=%d quota=%d", okCount, quotaCount)
	}

	// Verify none of the 4 rejected users can login as orphans past max_members
	var loginSuccess int
	for i := 0; i < n; i++ {
		_, lErr := prov.Login(ctx, protocol.LoginRequest{
			Identifier: fmt.Sprintf("racer_%d", i),
			Password:   ptrStr("Password123!"),
			DeviceID:   "dev_racer",
			DeviceName: "Win",
			ClientKind: protocol.ClientKindDesktopAot,
		})
		if lErr == nil {
			loginSuccess++
		} else if !errors.Is(lErr, auth.ErrMemberQuotaExceeded) && !errors.Is(lErr, auth.ErrInvalidCredentials) {
			t.Fatalf("expected ErrMemberQuotaExceeded or ErrInvalidCredentials for rejected orphan racer_%d, got %v", i, lErr)
		}
	}
	if loginSuccess != 2 {
		t.Fatalf("expected only 2 enrolled users to login, got %d", loginSuccess)
	}
	cnt, _ := st.CountChannelMembers(ctx, chnID)
	if cnt != 3 {
		t.Fatalf("expected final member count == 3, got %d", cnt)
	}
}

func TestRefreshPreservesDeviceMetadataAndRejectsSuspendedUser(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	key, _ := auth.GenerateSigningKey("kid_meta")
	prov, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	reg, err := prov.RegisterWithDevice(ctx, protocol.RegisterRequest{
		Handle: "pwa_user", Email: "pwa@example.com", Password: "Password123!",
	}, "dev_pwa", "Edge PWA", protocol.ClientKindPwaWasm)
	if err != nil {
		t.Fatalf("RegisterWithDevice: %v", err)
	}

	// Refresh with empty DeviceID -> must preserve DeviceID, DeviceName, and ClientKind
	ref1, err := prov.Refresh(ctx, protocol.RefreshRequest{RefreshToken: reg.RefreshToken, DeviceID: ""})
	if err != nil {
		t.Fatalf("Refresh with empty DeviceID: %v", err)
	}
	p1, err := prov.AuthenticateAccessToken(ctx, ref1.AccessToken)
	if err != nil {
		t.Fatalf("AuthenticateAccessToken after refresh: %v", err)
	}
	sess1, err := st.GetAuthSessionByID(ctx, p1.SessionID)
	if err != nil {
		t.Fatalf("GetAuthSessionByID: %v", err)
	}
	if sess1.DeviceID != "dev_pwa" || sess1.DeviceName != "Edge PWA" || sess1.ClientKind != protocol.ClientKindPwaWasm {
		t.Fatalf("expected preserved metadata (dev_pwa, Edge PWA, pwa_wasm), got (%q, %q, %q)", sess1.DeviceID, sess1.DeviceName, sess1.ClientKind)
	}

	// Suspend user directly in DB -> Refresh must reject with ErrUnauthorized
	if _, err := st.DB().ExecContext(ctx, `UPDATE local_users SET state = 'suspended' WHERE id = ?`, reg.User.ID); err != nil {
		t.Fatalf("suspend user: %v", err)
	}
	if _, err := prov.Refresh(ctx, protocol.RefreshRequest{RefreshToken: ref1.RefreshToken, DeviceID: ""}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for suspended user Refresh, got %v", err)
	}
}

func TestJWTArrayAudSetsExpectedAud(t *testing.T) {
	key, err := auth.GenerateSigningKey("kid_aud_arr")
	if err != nil {
		t.Fatalf("GenerateSigningKey: %v", err)
	}
	nowSec := time.Now().Unix()
	tok, err := auth.SignJWT(key, map[string]any{
		"iss": "https://official.tinadec.dev",
		"sub": "usr_123",
		"aud": []string{"other_aud", "chn_target"},
		"iat": nowSec,
		"exp": nowSec + 300,
	})
	if err != nil {
		t.Fatalf("SignJWT: %v", err)
	}
	claims, err := auth.VerifyJWT(tok, []auth.JWK{key.ExtendedJWK()}, auth.VerifyJWTOpts{
		ExpectedIss: "https://official.tinadec.dev",
		ExpectedAud: "chn_target",
		NowSec:      nowSec,
		RequireExp:  true,
	})
	if err != nil {
		t.Fatalf("VerifyJWT: %v", err)
	}
	if claims.Aud != "chn_target" {
		t.Fatalf("expected claims.Aud == chn_target, got %q", claims.Aud)
	}
}

func TestOIDCRedirectURIMismatchNonceAndLongSubHandleRetry(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	clk := newFakeClock(time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC))

	localKey, _ := auth.GenerateSigningKey("kid_loc_oidc")
	builtIn, err := auth.NewBuiltInAuthProvider(st, nil, st, localKey, auth.BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
		Clock:  clk.Now,
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	idpKey, _ := auth.GenerateSigningKey("kid_idp_sec")
	var srvURL string
	var nextSub = "long_sub_user_1"
	var nextNonce = ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{idpKey.JWK()}})
		case "/token":
			nowSec := clk.Now().Unix()
			claims := map[string]any{
				"iss": srvURL,
				"sub": nextSub,
				"aud": "denv_client",
				"iat": nowSec,
				"exp": nowSec + 300,
			}
			if nextNonce != "" {
				claims["nonce"] = nextNonce
			}
			idTok, _ := auth.SignJWT(idpKey, claims)
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "a", "id_token": idTok, "token_type": "Bearer"})
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	oidcProv, err := auth.NewExternalOIDCProvider(st, builtIn, []auth.OIDCProviderConfig{
		{
			Name:         "monaca",
			Issuer:       srvURL,
			AuthorizeURL: srvURL + "/authorize",
			TokenURL:     srvURL + "/token",
			JWKSURL:      srvURL + "/jwks.json",
			ClientID:     "denv_client",
		},
	}, srv.Client(), clk.Now)
	if err != nil {
		t.Fatalf("NewExternalOIDCProvider: %v", err)
	}

	verifier := "pkce_verifier_oidc_regression_test_12345"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	// 1. RedirectURI mismatch -> ErrInvalidState
	_, _ = oidcProv.Authorize(ctx, "monaca", "st_redir", challenge, "S256", "https://app/cb")
	if _, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c", State: "st_redir", CodeVerifier: verifier, RedirectURI: "https://evil.attacker/cb",
		DeviceID: "d", DeviceName: "d", ClientKind: protocol.ClientKindPwaWasm,
	}); !errors.Is(err, auth.ErrInvalidState) {
		t.Fatalf("expected ErrInvalidState on redirect_uri mismatch, got %v", err)
	}

	// 2. Unexpected nonce in id_token when Authorize had no nonce -> ErrInvalidIDToken
	nextNonce = "wrong_nonce_from_attacker"
	_, _ = oidcProv.Authorize(ctx, "monaca", "st_nonce_unexp", challenge, "S256", "https://app/cb")
	if _, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c", State: "st_nonce_unexp", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "d", DeviceName: "d", ClientKind: protocol.ClientKindPwaWasm,
	}); !errors.Is(err, auth.ErrInvalidIDToken) {
		t.Fatalf("expected ErrInvalidIDToken on unexpected nonce, got %v", err)
	}

	// 3. AuthorizeWithNonce: wrong nonce fails, matching nonce succeeds
	authURLRes, err := oidcProv.AuthorizeWithNonce(ctx, "monaca", "st_nonce_bad", challenge, "S256", "https://app/cb", "expected_nonce_abc")
	if err != nil || !strings.Contains(authURLRes.AuthorizeURL, "nonce=expected_nonce_abc") {
		t.Fatalf("AuthorizeWithNonce failed: res=%+v err=%v", authURLRes, err)
	}
	nextNonce = "different_nonce"
	if _, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c", State: "st_nonce_bad", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "d", DeviceName: "d", ClientKind: protocol.ClientKindPwaWasm,
	}); !errors.Is(err, auth.ErrInvalidIDToken) {
		t.Fatalf("expected ErrInvalidIDToken on nonce mismatch, got %v", err)
	}

	_, _ = oidcProv.AuthorizeWithNonce(ctx, "monaca", "st_nonce_ok", challenge, "S256", "https://app/cb", "expected_nonce_abc")
	nextNonce = "expected_nonce_abc"
	if _, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c", State: "st_nonce_ok", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "d", DeviceName: "d", ClientKind: protocol.ClientKindPwaWasm,
	}); err != nil {
		t.Fatalf("expected matching nonce to succeed, got %v", err)
	}

	// 4. Long claims.Sub collision (>28 bytes) -> retry appends suffix after <=20 chars
	nextNonce = ""
	longSub := "very_long_subject_identifier_exceeding_28_chars_12345"
	// Seed existing user with exact 28-char sanitized handle "monaca_very_long_subject_ide"
	if _, err := st.CreateUser(ctx, store.UserRecord{
		ID:           protocol.NewID(protocol.IdPrefixUser),
		Handle:       "monaca_very_long_subject_ide",
		Email:        "blocker@example.com",
		PasswordHash: "x",
		DisplayName:  "Blocker",
		State:        protocol.UserStateActive,
		CreatedAt:    1000,
		UpdatedAt:    1000,
	}); err != nil {
		t.Fatalf("seed colliding user: %v", err)
	}
	nextSub = longSub
	_, _ = oidcProv.Authorize(ctx, "monaca", "st_long_sub", challenge, "S256", "https://app/cb")
	cbLong, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c", State: "st_long_sub", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "d", DeviceName: "d", ClientKind: protocol.ClientKindPwaWasm,
	})
	if err != nil {
		t.Fatalf("expected long-sub handle collision retry to succeed, got %v", err)
	}
	if len(cbLong.User.Handle) > 32 || cbLong.User.Handle == "monaca_very_long_subject_ide" {
		t.Fatalf("unexpected retry handle: %q", cbLong.User.Handle)
	}
}

func TestLogoutRefreshTokenIDORAndLocalGateAndSuspendedOIDC(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	clk := newFakeClock(time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC))
	key, _ := auth.GenerateSigningKey("kid_r3_reg")

	gate := &mockEnterpriseGate{allow: true}
	prov, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
		Clock:  clk.Now,
	}, gate)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	aliceReg, err := prov.Register(ctx, protocol.RegisterRequest{
		Handle: "alice_rt", Email: "alice_rt@example.com", Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("Register alice: %v", err)
	}
	bobReg, err := prov.Register(ctx, protocol.RegisterRequest{
		Handle: "bob_rt", Email: "bob_rt@example.com", Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("Register bob: %v", err)
	}

	alicePrincipal, err := prov.AuthenticateAccessToken(ctx, aliceReg.AccessToken)
	if err != nil {
		t.Fatalf("Auth alice: %v", err)
	}

	// 1. Cross-user Logout via RefreshToken -> ErrUnauthorized; neither Bob nor Alice is revoked
	if _, err := prov.Logout(ctx, &alicePrincipal, protocol.LogoutRequest{RefreshToken: &bobReg.RefreshToken}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for cross-user RefreshToken logout, got %v", err)
	}
	if _, err := prov.AuthenticateAccessToken(ctx, bobReg.AccessToken); err != nil {
		t.Fatalf("Bob access token must remain valid after cross-user RefreshToken logout attempt: %v", err)
	}
	if _, err := prov.AuthenticateAccessToken(ctx, aliceReg.AccessToken); err != nil {
		t.Fatalf("Alice access token must remain valid after failed logout attempt: %v", err)
	}

	// 2. Nil principal with RefreshToken when local auth is allowed -> ErrUnauthorized & does not revoke
	if _, err := prov.Logout(ctx, nil, protocol.LogoutRequest{RefreshToken: &bobReg.RefreshToken}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for nil principal RefreshToken logout, got %v", err)
	}
	if _, err := prov.AuthenticateAccessToken(ctx, bobReg.AccessToken); err != nil {
		t.Fatalf("Bob access token must remain valid after nil-principal logout attempt: %v", err)
	}

	// 3. Nil principal with RefreshToken when local auth is disabled -> ErrLocalAuthDisabled & does not revoke
	gate.allow = false
	if _, err := prov.Logout(ctx, nil, protocol.LogoutRequest{RefreshToken: &aliceReg.RefreshToken}); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled for nil principal RefreshToken logout when local auth disabled, got %v", err)
	}
	gate.allow = true
	if _, err := prov.AuthenticateAccessToken(ctx, aliceReg.AccessToken); err != nil {
		t.Fatalf("Alice session must NOT be revoked when local auth was disabled: %v", err)
	}

	// 4. Alice logging out with her own RefreshToken + matching principal succeeds
	if out, err := prov.Logout(ctx, &alicePrincipal, protocol.LogoutRequest{RefreshToken: &aliceReg.RefreshToken}); err != nil || !out.Revoked {
		t.Fatalf("expected Alice own RefreshToken logout to succeed, got out=%+v err=%v", out, err)
	}
	if _, err := prov.AuthenticateAccessToken(ctx, aliceReg.AccessToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected Alice token invalid after RefreshToken logout, got %v", err)
	}

	// 5. OIDC Callback rejects suspended user & OIDC RefreshToken logout works when local auth is disabled
	idpKey, _ := auth.GenerateSigningKey("kid_idp_susp")
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{idpKey.JWK()}})
		case "/token":
			nowSec := clk.Now().Unix()
			idTok, _ := auth.SignJWT(idpKey, map[string]any{
				"iss":                srvURL,
				"sub":                "sso_susp_user",
				"aud":                "denv_client",
				"preferred_username": "sso_susp",
				"email":              "sso_susp@example.com",
				"iat":                nowSec,
				"exp":                nowSec + 300,
			})
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "a", "id_token": idTok, "token_type": "Bearer"})
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	oidcProv, err := auth.NewExternalOIDCProvider(st, prov, []auth.OIDCProviderConfig{
		{
			Name:         "monaca",
			Issuer:       srvURL,
			AuthorizeURL: srvURL + "/authorize",
			TokenURL:     srvURL + "/token",
			JWKSURL:      srvURL + "/jwks.json",
			ClientID:     "denv_client",
		},
	}, srv.Client(), clk.Now)
	if err != nil {
		t.Fatalf("NewExternalOIDCProvider: %v", err)
	}

	verifier := "pkce_verifier_suspended_oidc_test_12345"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	gate.allow = false
	_, _ = oidcProv.Authorize(ctx, "monaca", "st_sso_1", challenge, "S256", "https://app/cb")
	ssoResp, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c1", State: "st_sso_1", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "d1", DeviceName: "PC", ClientKind: protocol.ClientKindDesktopAot,
	})
	if err != nil {
		t.Fatalf("initial OIDC Callback: %v", err)
	}

	// SSO RefreshToken logout succeeds while allow_local_auth=false
	ssoPrincipal, err := prov.AuthenticateAccessToken(ctx, ssoResp.AccessToken)
	if err != nil {
		t.Fatalf("AuthenticateAccessToken SSO: %v", err)
	}
	if out, err := prov.Logout(ctx, &ssoPrincipal, protocol.LogoutRequest{RefreshToken: &ssoResp.RefreshToken}); err != nil || !out.Revoked {
		t.Fatalf("expected SSO RefreshToken logout to succeed, got out=%+v err=%v", out, err)
	}

	// Suspend SSO user in DB -> subsequent OIDC Callback MUST fail with ErrUnauthorized
	if _, err := st.DB().ExecContext(ctx, `UPDATE local_users SET state = 'suspended' WHERE id = ?`, ssoResp.User.ID); err != nil {
		t.Fatalf("suspend SSO user: %v", err)
	}
	_, _ = oidcProv.Authorize(ctx, "monaca", "st_sso_2", challenge, "S256", "https://app/cb")
	if _, err := oidcProv.Callback(ctx, "monaca", protocol.SsoCallbackRequest{
		Code: "c2", State: "st_sso_2", CodeVerifier: verifier, RedirectURI: "https://app/cb",
		DeviceID: "d2", DeviceName: "PC", ClientKind: protocol.ClientKindDesktopAot,
	}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on suspended SSO Callback, got %v", err)
	}
}
