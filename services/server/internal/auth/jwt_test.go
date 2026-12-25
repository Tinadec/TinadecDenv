package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

type spyLifecycleHook struct {
	mu            sync.Mutex
	created       []string
	rotatedOld    []string
	rotatedNew    []string
	revoked       []string
	reusedHashes  []string
	versions      map[string]int
	revokedSet    map[string]bool
}

func newSpyLifecycleHook() *spyLifecycleHook {
	return &spyLifecycleHook{
		versions:   make(map[string]int),
		revokedSet: make(map[string]bool),
	}
}

func (h *spyLifecycleHook) OnSessionCreated(_ context.Context, sess store.AuthSessionRecord, ver int) {
	h.mu.Lock()
	h.created = append(h.created, sess.ID)
	h.versions[sess.ID] = ver
	h.mu.Unlock()
}

func (h *spyLifecycleHook) OnSessionRotated(_ context.Context, oldID string, newSess store.AuthSessionRecord, ver int) {
	h.mu.Lock()
	h.rotatedOld = append(h.rotatedOld, oldID)
	h.rotatedNew = append(h.rotatedNew, newSess.ID)
	h.revokedSet[oldID] = true
	h.versions[newSess.ID] = ver
	h.mu.Unlock()
}

func (h *spyLifecycleHook) OnSessionRevoked(_ context.Context, sessionID, _ string) {
	h.mu.Lock()
	h.revoked = append(h.revoked, sessionID)
	h.revokedSet[sessionID] = true
	h.mu.Unlock()
}

func (h *spyLifecycleHook) OnRefreshTokenReused(_ context.Context, rtHash string) {
	h.mu.Lock()
	h.reusedHashes = append(h.reusedHashes, rtHash)
	h.mu.Unlock()
}

func (h *spyLifecycleHook) validate(_ context.Context, sessionID string, sessionVersion int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.revokedSet[sessionID] {
		return ErrUnauthorized
	}
	v, ok := h.versions[sessionID]
	if !ok {
		return ErrUnauthorized
	}
	if sessionVersion > 0 && v != sessionVersion {
		return ErrUnauthorized
	}
	if v > 1 && sessionVersion <= 0 {
		return ErrUnauthorized
	}
	return nil
}

func TestJWT_SessionBoundClaims_ShortTTL_AndVersionRevocation(t *testing.T) {
	if DefaultAccessTTL != 15*time.Minute {
		t.Fatalf("expected DefaultAccessTTL=15m, got %v", DefaultAccessTTL)
	}

	ctx := context.Background()
	st, err := sqlitestore.Open(t.TempDir() + "/auth_jwt.sqlite")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	now := time.Unix(1_700_000_000, 0).UTC()
	prov, err := NewBuiltInAuthProvider(st, st, st, nil, BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
		Clock:  func() time.Time { return now },
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	hook := newSpyLifecycleHook()
	prov.SetSessionLifecycleHook(hook)
	prov.SetSessionValidator(hook.validate)

	regResp, err := prov.RegisterWithDevice(ctx, protocol.RegisterRequest{
		Handle:      "alice_sec",
		Email:       "alice_sec@example.com",
		Password:    "StrongPass!2026",
		DisplayName: "Alice Sec",
	}, "dev_laptop_1", "MacBook Pro", protocol.ClientKindDesktopAot)
	if err != nil {
		t.Fatalf("RegisterWithDevice: %v", err)
	}
	if regResp.ExpiresIn != 900 {
		t.Fatalf("expected 15m ExpiresIn=900, got %d", regResp.ExpiresIn)
	}

	// Verify embedded immutable sid, device_id, session_version claims.
	claims, err := VerifyJWT(regResp.AccessToken, []JWK{prov.SigningKey().ExtendedJWK()}, VerifyJWTOpts{
		ExpectedIss: "https://official.tinadec.dev",
		NowSec:      now.Unix(),
		RequireExp:  true,
	})
	if err != nil {
		t.Fatalf("VerifyJWT: %v", err)
	}
	if claims.SID == "" || claims.DeviceID != "dev_laptop_1" || claims.SessionVersion != 1 {
		t.Fatalf("expected sid/device_id/session_version=1 in JWT, got %+v", claims)
	}
	if claims.Exp-claims.IAT != 900 {
		t.Fatalf("expected 900s JWT TTL, got %d", claims.Exp-claims.IAT)
	}

	// Live authentication returns Principal with SessionID, DeviceID, SessionVersion.
	p, err := prov.AuthenticateAccessToken(ctx, regResp.AccessToken)
	if err != nil {
		t.Fatalf("AuthenticateAccessToken: %v", err)
	}
	if p.SessionID != claims.SID || p.DeviceID != "dev_laptop_1" || p.SessionVersion != 1 {
		t.Fatalf("unexpected principal: %+v", p)
	}

	// Negative: bumping session_version immediately rejects previously issued unexpired JWT.
	hook.mu.Lock()
	hook.versions[claims.SID] = 2
	hook.mu.Unlock()
	if _, err := prov.AuthenticateAccessToken(ctx, regResp.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after session_version bump, got %v", err)
	}
	if err := prov.ValidateSession(ctx, claims.SID, 1); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ValidateSession to reject stale version 1, got %v", err)
	}
	if err := prov.ValidateSession(ctx, claims.SID, 2); err != nil {
		t.Fatalf("expected ValidateSession to accept current version 2, got %v", err)
	}

	// Restore version 1 and verify expiry rejects token.
	hook.mu.Lock()
	hook.versions[claims.SID] = 1
	hook.mu.Unlock()
	now = now.Add(16 * time.Minute)
	if _, err := prov.AuthenticateAccessToken(ctx, regResp.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after 16m TTL expiry, got %v", err)
	}
}

func TestJWT_RefreshRotation_ReplayRevokesEntireFamily(t *testing.T) {
	ctx := context.Background()
	st, err := sqlitestore.Open(t.TempDir() + "/auth_replay.sqlite")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	now := time.Unix(1_700_000_000, 0).UTC()
	prov, err := NewBuiltInAuthProvider(st, st, st, nil, BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
		Clock:  func() time.Time { return now },
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	hook := newSpyLifecycleHook()
	prov.SetSessionLifecycleHook(hook)
	prov.SetSessionValidator(hook.validate)

	reg, err := prov.RegisterWithDevice(ctx, protocol.RegisterRequest{
		Handle:   "bob_replay",
		Email:    "bob_replay@example.com",
		Password: "StrongPass!2026",
	}, "dev_phone", "iPhone", protocol.ClientKindPwaWasm)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	// Normal rotation succeeds and issues new session + refresh token.
	rot1, err := prov.Refresh(ctx, protocol.RefreshRequest{
		RefreshToken: reg.RefreshToken,
		DeviceID:     "dev_phone",
	})
	if err != nil {
		t.Fatalf("first refresh failed: %v", err)
	}
	if rot1.RefreshToken == reg.RefreshToken {
		t.Fatal("refresh token must rotate on use")
	}
	// Old access token must be rejected immediately after rotation.
	if _, err := prov.AuthenticateAccessToken(ctx, reg.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected old access token rejected after rotation, got %v", err)
	}
	// New access token works.
	p1, err := prov.AuthenticateAccessToken(ctx, rot1.AccessToken)
	if err != nil {
		t.Fatalf("rotated access token should work: %v", err)
	}
	if p1.DeviceID != "dev_phone" {
		t.Fatalf("expected preserved device_id=dev_phone, got %q", p1.DeviceID)
	}

	// Replay the already-used refresh token -> MUST return ErrRefreshTokenReused AND revoke entire family!
	if _, err := prov.Refresh(ctx, protocol.RefreshRequest{
		RefreshToken: reg.RefreshToken,
		DeviceID:     "dev_phone",
	}); !errors.Is(err, ErrRefreshTokenReused) {
		t.Fatalf("expected ErrRefreshTokenReused on replay, got %v", err)
	}
	hook.mu.Lock()
	reusedCount := len(hook.reusedHashes)
	hook.mu.Unlock()
	if reusedCount != 1 {
		t.Fatalf("expected OnRefreshTokenReused hook called once, got %d", reusedCount)
	}

	// The rotated child session (rot1) must now be revoked too!
	if _, err := prov.AuthenticateAccessToken(ctx, rot1.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected child access token revoked after family replay, got %v", err)
	}
	if _, err := prov.Refresh(ctx, protocol.RefreshRequest{
		RefreshToken: rot1.RefreshToken,
		DeviceID:     "dev_phone",
	}); !errors.Is(err, ErrRefreshTokenReused) {
		t.Fatalf("expected child refresh token rejected after family revocation, got %v", err)
	}
}

func TestVerifyJWT_ES384(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	pad48 := func(b []byte) []byte {
		out := make([]byte, 48)
		copy(out[48-len(b):], b)
		return out
	}
	yB64 := base64.RawURLEncoding.EncodeToString(pad48(priv.PublicKey.Y.Bytes()))
	jwk := JWK{
		Kty: "EC",
		Crv: "P-384",
		Use: "sig",
		Kid: "kid-es384-test",
		Alg: "ES384",
		X:   base64.RawURLEncoding.EncodeToString(pad48(priv.PublicKey.X.Bytes())),
		Y:   &yB64,
	}

	now := time.Unix(1_800_000_000, 0).Unix()
	hdrJSON, _ := json.Marshal(map[string]string{"alg": "ES384", "typ": "JWT", "kid": jwk.Kid})
	payloadJSON, _ := json.Marshal(map[string]any{
		"iss": "https://auth.lincube.top/oidc",
		"aud": "iid12qh4npljbx83zymsi",
		"sub": "usr_es384_demo",
		"iat": now,
		"exp": now + 3600,
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	digest := sha512.Sum384([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign ES384: %v", err)
	}
	sig := append(pad48(r.Bytes()), pad48(s.Bytes())...)
	token := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	claims, err := VerifyJWT(token, []JWK{jwk}, VerifyJWTOpts{
		ExpectedIss: "https://auth.lincube.top/oidc",
		ExpectedAud: "iid12qh4npljbx83zymsi",
		NowSec:      now + 10,
		RequireExp:  true,
	})
	if err != nil {
		t.Fatalf("expected ES384 token valid, got %v", err)
	}
	if claims.Sub != "usr_es384_demo" {
		t.Fatalf("unexpected sub: %q", claims.Sub)
	}

	// Tampered signature must fail.
	sig[0] ^= 0xff
	tampered := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	if _, err := VerifyJWT(tampered, []JWK{jwk}, VerifyJWTOpts{NowSec: now + 10}); err == nil {
		t.Fatal("expected tampered ES384 token rejected")
	}

	// Wrong curve must fail.
	wrongCrv := jwk
	wrongCrv.Crv = "P-256"
	if _, err := VerifyJWT(token, []JWK{wrongCrv}, VerifyJWTOpts{NowSec: now + 10}); err == nil {
		t.Fatal("expected wrong curve JWK rejected")
	}
}
