package license_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func openTestSQLiteStore(t *testing.T) *sqlitestore.SQLiteStore {
	t.Helper()
	st, err := sqlitestore.Open(filepath.Join(t.TempDir(), "license_test.db"))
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

func TestOfflineLicenseCanonicalParityTamperBindingExpiry(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	instPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate instance key: %v", err)
	}
	instHex := hex.EncodeToString(instPub)
	nowMs := int64(1_795_762_800_000)
	expMs := nowMs + 10_000

	pol, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         "chn_01TESTLIC",
		InstancePubkeyHex: strings.ToUpper(instHex),
		PlanTier:          protocol.PlanTierEnterpriseCustom,
		MaxMembers:        50,
		MaxWorkerDevices:  10,
		RelayEnabled:      true,
		AllowLocalAuth:    true,
		GraceDays:         30,
		IssuedAt:          nowMs,
		ExpiresAt:         &expMs,
	}, priv, "official_license_1")
	if err != nil {
		t.Fatalf("SignLicensePayload: %v", err)
	}

	// Verify exact match including case-insensitive instance_pubkey_hex & nowMs == expires_at
	if err := license.VerifyOfflineLicense(pol, pub, license.VerifyOpts{
		ExpectedChannelID:         "chn_01TESTLIC",
		ExpectedInstancePubkeyHex: strings.ToLower(instHex),
		NowMs:                     expMs,
	}); err != nil {
		t.Fatalf("VerifyOfflineLicense at exact expires_at failed: %v", err)
	}

	// nowMs == expires_at + 1 -> license_expired
	if err := license.VerifyOfflineLicense(pol, pub, license.VerifyOpts{
		ExpectedChannelID:         "chn_01TESTLIC",
		ExpectedInstancePubkeyHex: instHex,
		NowMs:                     expMs + 1,
	}); !errors.Is(err, license.ErrLicenseExpired) {
		t.Fatalf("expected ErrLicenseExpired at expires_at+1, got %v", err)
	}

	// Tamper max_members -> invalid_license_signature
	tampered := pol
	tampered.Payload.MaxMembers = 999
	if err := license.VerifyOfflineLicense(tampered, pub, license.VerifyOpts{NowMs: nowMs}); !errors.Is(err, license.ErrInvalidLicenseSignature) {
		t.Fatalf("expected ErrInvalidLicenseSignature on tampered max_members, got %v", err)
	}

	// Tamper signature_b64 -> invalid_license_signature
	badSig := pol
	sigBytes, _ := base64.StdEncoding.DecodeString(pol.SignatureB64)
	sigBytes[0] ^= 0xff
	badSig.SignatureB64 = base64.StdEncoding.EncodeToString(sigBytes)
	if err := license.VerifyOfflineLicense(badSig, pub, license.VerifyOpts{NowMs: nowMs}); !errors.Is(err, license.ErrInvalidLicenseSignature) {
		t.Fatalf("expected ErrInvalidLicenseSignature on corrupted sig, got %v", err)
	}

	// Channel / pubkey binding mismatch -> license_binding_mismatch
	if err := license.VerifyOfflineLicense(pol, pub, license.VerifyOpts{
		ExpectedChannelID: "chn_WRONG",
		NowMs:             nowMs,
	}); !errors.Is(err, license.ErrLicenseBindingMismatch) {
		t.Fatalf("expected ErrLicenseBindingMismatch on wrong channel_id, got %v", err)
	}
	if err := license.VerifyOfflineLicense(pol, pub, license.VerifyOpts{
		ExpectedChannelID:         "chn_01TESTLIC",
		ExpectedInstancePubkeyHex: strings.Repeat("aa", 32),
		NowMs:                     nowMs,
	}); !errors.Is(err, license.ErrLicenseBindingMismatch) {
		t.Fatalf("expected ErrLicenseBindingMismatch on wrong instance pubkey, got %v", err)
	}

	// Missing or null expires_at in raw JSON -> malformed_license_envelope
	missingExp := `{"payload":{"channel_id":"chn_01","instance_pubkey_hex":"` + instHex + `"},"signature_b64":"AAAA"}`
	if _, err := license.VerifyOfflineLicenseBytes([]byte(missingExp), pub, license.VerifyOpts{NowMs: nowMs}); !errors.Is(err, license.ErrMalformedLicenseEnvelope) {
		t.Fatalf("expected ErrMalformedLicenseEnvelope for missing expires_at, got %v", err)
	}
	nullExp := `{"payload":{"channel_id":"chn_01","instance_pubkey_hex":"` + instHex + `","expires_at":null},"signature_b64":"AAAA"}`
	if _, err := license.VerifyOfflineLicenseBytes([]byte(nullExp), pub, license.VerifyOpts{NowMs: nowMs}); !errors.Is(err, license.ErrMalformedLicenseEnvelope) {
		t.Fatalf("expected ErrMalformedLicenseEnvelope for null expires_at, got %v", err)
	}

	// Perpetual expires_at = 0 never expires
	zero := int64(0)
	perp, _ := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         "chn_01TESTLIC",
		InstancePubkeyHex: instHex,
		PlanTier:          protocol.PlanTierProExpanded,
		MaxMembers:        100,
		MaxWorkerDevices:  20,
		GraceDays:         30,
		IssuedAt:          nowMs,
		ExpiresAt:         &zero,
	}, priv, "k1")
	if err := license.VerifyOfflineLicense(perp, pub, license.VerifyOpts{NowMs: nowMs + 100*365*license.DayMillis}); err != nil {
		t.Fatalf("expected perpetual license to remain valid, got %v", err)
	}
}

func TestSelfHostQuotasGraceBoundaryAndHotUnlock(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)

	offPub, offPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate official key: %v", err)
	}

	t0 := int64(1_795_762_800_000)
	var nowMs atomic.Int64
	nowMs.Store(t0)

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		Clock:                 func() int64 { return nowMs.Load() },
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	// Before activation: SetupStatus initialized=false, EffectivePolicy -> ErrNotActivated
	status0, err := gate.SetupStatus(ctx)
	if err != nil || status0.Initialized || len(status0.InstancePubkeyHex) != 64 {
		t.Fatalf("unexpected pre-activate status: %+v err=%v", status0, err)
	}
	if _, err := gate.EffectivePolicy(ctx); !errors.Is(err, license.ErrNotActivated) {
		t.Fatalf("expected ErrNotActivated, got %v", err)
	}

	// Activate singleton channel
	actResp, err := gate.SetupActivate(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
	})
	if err != nil {
		t.Fatalf("SetupActivate: %v", err)
	}
	chnID := actResp.Channel.ID
	if actResp.Policy.State != protocol.LicenseStateActive || actResp.Policy.MaxMembers != 0 || actResp.Policy.MaxWorkerDevices != 0 {
		t.Fatalf("unexpected initial policy (expected unlimited free self-host 0/0): %+v", actResp.Policy)
	}

	// Second activation -> ErrSingletonChannelLocked (409)
	if _, err := gate.SetupActivate(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
	}); !errors.Is(err, license.ErrSingletonChannelLocked) {
		t.Fatalf("expected ErrSingletonChannelLocked on 2nd activate, got %v", err)
	}

	// Explicit positive member quota (10): 1 owner already present, add 9 more -> 10th succeeds, 11th rejected when max=10,
	// while free self-host unlimited (max=0) allows 11th member without cap.
	for i := 2; i <= 10; i++ {
		role := protocol.BaseRoleMember
		if i%2 == 0 {
			role = protocol.BaseRoleGuest
		}
		_, _, err := st.JoinChannelWithQuotaCheck(ctx, chnID, "", store.ChannelMemberRecord{
			UserID:      protocol.NewID(protocol.IdPrefixUser),
			Handle:      "mem_" + string(rune('a'+i)),
			DisplayName: "Member",
			BaseRole:    role,
		}, 10, nowMs.Load())
		if err != nil {
			t.Fatalf("member #%d join failed: %v", i, err)
		}
	}
	_, _, err = st.JoinChannelWithQuotaCheck(ctx, chnID, "", store.ChannelMemberRecord{
		UserID:      protocol.NewID(protocol.IdPrefixUser),
		Handle:      "mem_11_capped",
		DisplayName: "Member 11",
		BaseRole:    protocol.BaseRoleGuest,
	}, 10, nowMs.Load())
	if !errors.Is(err, store.ErrMemberQuotaExceeded) {
		t.Fatalf("expected ErrMemberQuotaExceeded on 11th member with explicit cap=10, got %v", err)
	}
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chnID, "", store.ChannelMemberRecord{
		UserID:      protocol.NewID(protocol.IdPrefixUser),
		Handle:      "mem_11_free",
		DisplayName: "Member 11 Free",
		BaseRole:    protocol.BaseRoleMember,
	}, actResp.Policy.MaxMembers, nowMs.Load()); err != nil {
		t.Fatalf("expected unlimited free self-host (max=0) to allow 11th member, got %v", err)
	}

	// Explicit positive worker quota (3): 3 allowed, 4th rejected when max=3, delete 1 frees slot;
	// free self-host unlimited (max=0) allows 4th worker without cap.
	var devIDs []string
	for i := 1; i <= 3; i++ {
		id := protocol.NewID(protocol.IdPrefixWorkerDevice)
		devIDs = append(devIDs, id)
		_, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
			ID: id, ChannelID: chnID, OwnerUserID: "usr_owner", DisplayName: "Dev", OSPlatform: "windows", CreatedAt: nowMs.Load(),
		}, 3)
		if err != nil {
			t.Fatalf("worker #%d register failed: %v", i, err)
		}
	}
	if _, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkerDevice), ChannelID: chnID, OwnerUserID: "usr_owner", DisplayName: "Dev4", OSPlatform: "linux", CreatedAt: nowMs.Load(),
	}, 3); !errors.Is(err, store.ErrWorkerQuotaExceeded) {
		t.Fatalf("expected ErrWorkerQuotaExceeded on 4th worker with explicit cap=3, got %v", err)
	}
	if err := st.DeleteWorkerDevice(ctx, chnID, devIDs[0]); err != nil {
		t.Fatalf("DeleteWorkerDevice: %v", err)
	}
	if _, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkerDevice), ChannelID: chnID, OwnerUserID: "usr_owner", DisplayName: "DevReplacement", OSPlatform: "linux", CreatedAt: nowMs.Load(),
	}, 3); err != nil {
		t.Fatalf("expected replacement worker to succeed after delete, got %v", err)
	}
	if _, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkerDevice), ChannelID: chnID, OwnerUserID: "usr_owner", DisplayName: "Dev4Free", OSPlatform: "linux", CreatedAt: nowMs.Load(),
	}, actResp.Policy.MaxWorkerDevices); err != nil {
		t.Fatalf("expected unlimited free self-host (max=0) to allow 4th worker, got %v", err)
	}

	// Exact 7-day grace boundary: now == grace_until -> active + AllowWrite nil; now == grace_until + 1 -> readonly_expired
	graceUntil := *actResp.Policy.GraceUntil
	nowMs.Store(graceUntil)
	polAtGrace, err := gate.EffectivePolicy(ctx)
	if err != nil || polAtGrace.State != protocol.LicenseStateActive {
		t.Fatalf("expected active at exact grace_until, got %+v err=%v", polAtGrace, err)
	}
	if err := gate.AllowWrite(ctx); err != nil {
		t.Fatalf("expected AllowWrite nil at exact grace_until, got %v", err)
	}

	nowMs.Store(graceUntil + 1)
	polExpired, err := gate.EffectivePolicy(ctx)
	if err != nil || polExpired.State != protocol.LicenseStateReadonlyExpired {
		t.Fatalf("expected readonly_expired at grace_until+1, got %+v err=%v", polExpired, err)
	}
	if err := gate.AllowWrite(ctx); !errors.Is(err, license.ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired at grace_until+1, got %v", err)
	}

	// Import offline .denv-license hot-unlocks quotas, allow_local_auth, and clears readonly_expired
	licExp := nowMs.Load() + 30*license.DayMillis
	lic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         chnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierEnterpriseCustom,
		MaxMembers:        100,
		MaxWorkerDevices:  20,
		RelayEnabled:      true,
		AllowLocalAuth:    true,
		GraceDays:         30,
		IssuedAt:          nowMs.Load(),
		ExpiresAt:         &licExp,
	}, offPriv, "off_1")
	if err != nil {
		t.Fatalf("SignLicensePayload: %v", err)
	}
	impResp, err := gate.ImportOfflineLicense(ctx, lic)
	if err != nil {
		t.Fatalf("ImportOfflineLicense: %v", err)
	}
	if impResp.Policy.State != protocol.LicenseStateActive || impResp.Policy.MaxMembers != 100 || !impResp.Policy.AllowLocalAuth {
		t.Fatalf("expected unlocked enterprise policy, got %+v", impResp.Policy)
	}
	if !gate.AllowLocalAuth(ctx) {
		t.Fatalf("expected gate.AllowLocalAuth == true after enterprise license import")
	}
	if err := gate.AllowWrite(ctx); err != nil {
		t.Fatalf("expected AllowWrite nil after hot unlock, got %v", err)
	}
}

func TestHeartbeatSyncAndOfficialIssuers(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
	nowMs := int64(1_795_762_800_000)

	regRec := store.RegisteredChannelRecord{
		ID:               "chn_01HBSYNC",
		OwnerUserID:      "usr_1",
		HostMode:         protocol.HostModeSelfhost,
		Name:             "SyncChannel",
		PlanTier:         protocol.PlanTierProExpanded,
		MaxMembers:       50,
		MaxWorkerDevices: 10,
		RelayEnabled:     true,
		AllowLocalAuth:   false,
		GraceDays:        7,
		ReportedMembers:  1,
		ReportedWorkers:  0,
	}

	// Verify IssueOfflineLicenseFile denies free tier
	freeReg := regRec
	freeReg.PlanTier = protocol.PlanTierFree
	if _, err := license.IssueOfflineLicenseFile(freeReg, strings.Repeat("11", 32), nowMs, offPriv, "k1"); !errors.Is(err, license.ErrLicenseNotEntitled) {
		t.Fatalf("expected ErrLicenseNotEntitled for free tier, got %v", err)
	}

	var hbStatus = http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hbStatus != http.StatusOK {
			w.WriteHeader(hbStatus)
			return
		}
		if r.Header.Get("X-Channel-Secret") != "sec_123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		jwtStr, pol, err := license.IssueQuotaToken(regRec, nowMs, "https://official.tinadec.dev", offPriv, "off_k1")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.ChannelHeartbeatResponse{
			QuotaTokenJWT: jwtStr,
			Policy:        pol,
		})
	}))
	defer srv.Close()

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		HTTPClient:            srv.Client(),
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	// Activate without official_url/secret -> HeartbeatSync returns official_sync_unavailable
	chnID := regRec.ID
	_, err = gate.SetupActivate(ctx, "usr_1", protocol.SetupActivateRequest{
		Mode:      protocol.SetupActivateModeOfficialBind,
		ChannelID: &chnID,
	})
	if err != nil {
		t.Fatalf("SetupActivate: %v", err)
	}
	if _, err := gate.HeartbeatSync(ctx); !errors.Is(err, license.ErrOfficialSyncUnavailable) {
		t.Fatalf("expected ErrOfficialSyncUnavailable, got %v", err)
	}

	// Store official URL and secret, test 502 error then 200 sync
	_ = st.SetInstanceKV(ctx, "selfhost_official_url", srv.URL, nowMs)
	_ = st.SetInstanceKV(ctx, "selfhost_channel_secret", "sec_123", nowMs)

	hbStatus = http.StatusInternalServerError
	if _, err := gate.HeartbeatSync(ctx); !errors.Is(err, license.ErrOfficialHeartbeatFailed) {
		t.Fatalf("expected ErrOfficialHeartbeatFailed on 500, got %v", err)
	}

	hbStatus = http.StatusOK
	pol, err := gate.HeartbeatSync(ctx)
	if err != nil {
		t.Fatalf("HeartbeatSync failed: %v", err)
	}
	if pol.Source != protocol.LicenseSourceOfficialQuotaToken || pol.MaxMembers != 50 || pol.PlanTier != protocol.PlanTierProExpanded {
		t.Fatalf("unexpected policy after heartbeat: %+v", pol)
	}
}

func TestRealLicenseGateSatisfiesAuthEnterpriseGate(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
	nowMs := int64(1_795_762_800_000)

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	var _ auth.LocalAuthGate = gate
	var _ auth.EnterprisePolicyGate = gate

	chnID := "chn_01REALGATE"
	_, err = gate.SetupActivate(ctx, "usr_setup", protocol.SetupActivateRequest{
		Mode:      protocol.SetupActivateModeOfficialBind,
		ChannelID: &chnID,
	})
	if err != nil {
		t.Fatalf("SetupActivate: %v", err)
	}

	key, _ := auth.GenerateSigningKey("kid_real")
	authProv, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
		Issuer:          "https://selfhost.local",
		EnrollInChannel: true,
	}, gate)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	// Initially allow_local_auth == false -> 403 local_auth_disabled
	if _, err := authProv.Register(ctx, protocol.RegisterRequest{
		Handle: "entuser", Email: "ent@local.test", Password: "Password123!",
	}); !errors.Is(err, auth.ErrLocalAuthDisabled) {
		t.Fatalf("expected ErrLocalAuthDisabled, got %v", err)
	}

	// Import enterprise license -> local auth unlocks with dynamic channel_id aud
	exp := nowMs + 30*license.DayMillis
	lic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         chnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierEnterpriseCustom,
		MaxMembers:        50,
		MaxWorkerDevices:  10,
		AllowLocalAuth:    true,
		GraceDays:         30,
		IssuedAt:          nowMs,
		ExpiresAt:         &exp,
	}, offPriv, "off_k1")
	if err != nil {
		t.Fatalf("SignLicensePayload: %v", err)
	}
	if _, err := gate.ImportOfflineLicense(ctx, lic); err != nil {
		t.Fatalf("ImportOfflineLicense: %v", err)
	}

	regResp, err := authProv.Register(ctx, protocol.RegisterRequest{
		Handle: "entuser", Email: "ent@local.test", Password: "Password123!",
	})
	if err != nil {
		t.Fatalf("Register after unlock: %v", err)
	}
	jwks, err := authProv.JWKS(ctx)
	if err != nil {
		t.Fatalf("JWKS after unlock: %v", err)
	}
	claims, err := auth.VerifyJWTWithDtos(regResp.AccessToken, jwks.Keys, auth.VerifyJWTOpts{
		ExpectedIss: "https://selfhost.local",
		ExpectedAud: chnID,
		RequireExp:  true,
	})
	if err != nil || claims.Aud != chnID {
		t.Fatalf("expected JWT aud=%s, got %+v err=%v", chnID, claims, err)
	}
}

func TestExpiredOfflineLicenseDoesNotFallbackToQuotaToken(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
	t0 := int64(1_795_762_800_000)
	var nowMs atomic.Int64
	nowMs.Store(t0)

	regRec := store.RegisteredChannelRecord{
		ID:               "chn_01EXP_NOFB",
		OwnerUserID:      "usr_owner",
		HostMode:         protocol.HostModeSelfhost,
		Name:             "NoFallback",
		PlanTier:         protocol.PlanTierFree,
		MaxMembers:       10,
		MaxWorkerDevices: 3,
		GraceDays:        7,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwtStr, pol, err := license.IssueQuotaToken(regRec, nowMs.Load(), "https://official.tinadec.dev", offPriv, "off_k1")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.ChannelHeartbeatResponse{
			QuotaTokenJWT: jwtStr,
			Policy:        pol,
		})
	}))
	defer srv.Close()

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		OfficialURL:           srv.URL,
		HTTPClient:            srv.Client(),
		Clock:                 func() int64 { return nowMs.Load() },
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	chnID := regRec.ID
	sec := "sec_nofb"
	if _, err := gate.SetupActivate(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode:          protocol.SetupActivateModeOfficialBind,
		ChannelID:     &chnID,
		ChannelSecret: &sec,
	}); err != nil {
		t.Fatalf("SetupActivate: %v", err)
	}

	// Import a 1-second pro_expanded offline license
	exp := t0 + 1000
	lic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         chnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierProExpanded,
		MaxMembers:        50,
		MaxWorkerDevices:  10,
		GraceDays:         30,
		IssuedAt:          t0,
		ExpiresAt:         &exp,
	}, offPriv, "off_k1")
	if err != nil {
		t.Fatalf("SignLicensePayload: %v", err)
	}
	if _, err := gate.ImportOfflineLicense(ctx, lic); err != nil {
		t.Fatalf("ImportOfflineLicense: %v", err)
	}

	// Advance 1ms past offline license expires_at (while 7-day QuotaTokenJWT is still active!)
	nowMs.Store(exp + 1)
	pol, err := gate.EffectivePolicy(ctx)
	if err != nil {
		t.Fatalf("EffectivePolicy: %v", err)
	}
	if pol.State != protocol.LicenseStateReadonlyExpired || pol.Source != protocol.LicenseSourceOfflineLicense {
		t.Fatalf("expired offline license must NOT fall back to QuotaTokenJWT; got state=%s source=%s plan=%s", pol.State, pol.Source, pol.PlanTier)
	}
	if err := gate.AllowWrite(ctx); !errors.Is(err, license.ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired, got %v", err)
	}
}

func TestHeartbeatSyncAndImportOfflineLicenseConcurrency(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
	nowMs := int64(1_795_762_800_000)

	regRec := store.RegisteredChannelRecord{
		ID:               "chn_01HBRACE",
		OwnerUserID:      "usr_owner",
		HostMode:         protocol.HostModeSelfhost,
		Name:             "RaceChannel",
		PlanTier:         protocol.PlanTierFree,
		MaxMembers:       10,
		MaxWorkerDevices: 3,
		GraceDays:        7,
	}

	hbStarted := make(chan struct{})
	hbContinue := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(hbStarted)
		<-hbContinue
		jwtStr, pol, err := license.IssueQuotaToken(regRec, nowMs, "https://official.tinadec.dev", offPriv, "off_k1")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.ChannelHeartbeatResponse{
			QuotaTokenJWT: jwtStr,
			Policy:        pol,
		})
	}))
	defer srv.Close()

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		OfficialURL:           srv.URL,
		HTTPClient:            srv.Client(),
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	chnID := regRec.ID
	if _, err := gate.SetupActivate(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode:      protocol.SetupActivateModeOfficialBind,
		ChannelID: &chnID,
	}); err != nil {
		t.Fatalf("SetupActivate: %v", err)
	}
	_ = st.SetInstanceKV(ctx, "selfhost_channel_secret", "sec_race", nowMs)

	exp := nowMs + 30*license.DayMillis
	entLic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         chnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierEnterpriseCustom,
		MaxMembers:        100,
		MaxWorkerDevices:  25,
		AllowLocalAuth:    true,
		GraceDays:         30,
		IssuedAt:          nowMs,
		ExpiresAt:         &exp,
	}, offPriv, "off_k1")
	if err != nil {
		t.Fatalf("SignLicensePayload: %v", err)
	}
	rawEntBytes, _ := json.Marshal(entLic)

	var wg sync.WaitGroup
	var hbErr, impErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, hbErr = gate.HeartbeatSync(ctx)
	}()

	<-hbStarted
	// Import offline enterprise license while HeartbeatSync HTTP request is in-flight
	_, impErr = gate.ImportOfflineLicenseBytes(ctx, rawEntBytes)
	time.Sleep(5 * time.Millisecond)
	close(hbContinue)
	wg.Wait()

	if hbErr != nil {
		t.Fatalf("HeartbeatSync failed: %v", hbErr)
	}
	if impErr != nil {
		t.Fatalf("ImportOfflineLicenseBytes failed: %v", impErr)
	}

	// OfflineLicenseBlob must NOT have been clobbered by HeartbeatSync
	pol, err := gate.EffectivePolicy(ctx)
	if err != nil {
		t.Fatalf("EffectivePolicy: %v", err)
	}
	if pol.Source != protocol.LicenseSourceOfflineLicense || pol.PlanTier != protocol.PlanTierEnterpriseCustom || pol.MaxMembers != 100 {
		t.Fatalf("expected Enterprise offline license preserved after concurrent HeartbeatSync, got %+v", pol)
	}
	ch, err := st.GetSingletonChannel(ctx)
	if err != nil || ch.QuotaTokenJWT == "" || ch.OfflineLicenseBlob == "" {
		t.Fatalf("expected both QuotaTokenJWT and OfflineLicenseBlob persisted, got ch=%+v err=%v", ch, err)
	}
}

func TestSetupActivateOfflineBytesWithUnknownExtraField(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
	nowMs := int64(1_795_762_800_000)

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	exp := nowMs + 30*license.DayMillis
	payloadMap := map[string]any{
		"channel_id":          "chn_01RAWACT",
		"instance_pubkey_hex": gate.InstancePubkeyHex(),
		"plan_tier":           "enterprise_custom",
		"max_members":         75,
		"max_worker_devices":  15,
		"relay_enabled":       true,
		"allow_local_auth":    true,
		"grace_days":          30,
		"issued_at":           nowMs,
		"expires_at":          exp,
		"extra_unknown":       "hello",
	}
	canon, err := protocol.CanonicalJSON(payloadMap)
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	sig := ed25519.Sign(offPriv, canon)
	rawLic, _ := json.Marshal(map[string]any{
		"payload":       payloadMap,
		"signature_b64": base64.StdEncoding.EncodeToString(sig),
		"key_id":        "off_k1",
	})

	resp, err := gate.SetupActivateOfflineBytes(ctx, "usr_owner", "Offline Ent Channel", rawLic)
	if err != nil {
		t.Fatalf("SetupActivateOfflineBytes: %v", err)
	}
	if resp.Channel.ID != "chn_01RAWACT" || resp.Channel.Name != "Offline Ent Channel" {
		t.Fatalf("unexpected channel dto: %+v", resp.Channel)
	}
	if resp.Policy.Source != protocol.LicenseSourceOfflineLicense || resp.Policy.PlanTier != protocol.PlanTierEnterpriseCustom || !resp.Policy.AllowLocalAuth || resp.Policy.MaxMembers != 75 {
		t.Fatalf("unexpected policy: %+v", resp.Policy)
	}
}

func TestAirGappedEnterpriseOwnerBootstrapAndOfficialBindFlows(t *testing.T) {
	ctx := context.Background()

	signEntLic := func(t *testing.T, priv ed25519.PrivateKey, chnID, instPubHex string, maxMembers int32, allowLocal bool, nowMs int64) []byte {
		t.Helper()
		exp := nowMs + 30*license.DayMillis
		lic, err := license.SignLicensePayload(protocol.LicensePayload{
			ChannelID:         chnID,
			InstancePubkeyHex: instPubHex,
			PlanTier:          protocol.PlanTierEnterpriseCustom,
			MaxMembers:        maxMembers,
			MaxWorkerDevices:  10,
			RelayEnabled:      true,
			AllowLocalAuth:    allowLocal,
			GraceDays:         30,
			IssuedAt:          nowMs,
			ExpiresAt:         &exp,
		}, priv, "off_k1")
		if err != nil {
			t.Fatalf("SignLicensePayload: %v", err)
		}
		b, _ := json.Marshal(lic)
		return b
	}

	// Case 1: Unauthenticated offline_license (allow_local_auth=true, max_members=10)
	t.Run("unauthenticated_offline_license", func(t *testing.T) {
		st := openTestSQLiteStore(t)
		offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
		nowMs := int64(1_795_762_800_000)

		gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
			OfficialLicensePubkey: offPub,
			Clock:                 func() int64 { return nowMs },
		})
		if err != nil {
			t.Fatalf("NewGate: %v", err)
		}

		chnID := "chn_01AIRGAP"
		rawLic := signEntLic(t, offPriv, chnID, gate.InstancePubkeyHex(), 10, true, nowMs)
		resp, err := gate.SetupActivateOfflineBytes(ctx, "", "AirGap Corp", rawLic)
		if err != nil {
			t.Fatalf("SetupActivateOfflineBytes: %v", err)
		}
		if resp.Channel.OwnerUserID != "" {
			t.Fatalf("expected empty OwnerUserID before first local user, got %q", resp.Channel.OwnerUserID)
		}
		if cnt, err := st.CountChannelMembers(ctx, chnID); err != nil || cnt != 0 {
			t.Fatalf("expected 0 channel_members before first user, got cnt=%d err=%v", cnt, err)
		}

		key, _ := auth.GenerateSigningKey("kid_airgap")
		prov, err := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
			Issuer:          "https://airgap.local",
			EnrollInChannel: true,
			Clock:           func() time.Time { return time.UnixMilli(nowMs) },
		}, gate)
		if err != nil {
			t.Fatalf("NewBuiltInAuthProvider: %v", err)
		}

		alice, err := prov.Register(ctx, protocol.RegisterRequest{
			Handle: "alice", Email: "alice@airgap.local", Password: "Password123!", DisplayName: "Alice",
		})
		if err != nil {
			t.Fatalf("register alice: %v", err)
		}
		aliceMem, err := st.GetChannelMember(ctx, chnID, alice.User.ID)
		if err != nil || aliceMem.BaseRole != protocol.BaseRoleOwner {
			t.Fatalf("expected alice to claim BaseRoleOwner, got mem=%+v err=%v", aliceMem, err)
		}
		ch, err := st.GetChannel(ctx, chnID)
		if err != nil || ch.OwnerUserID != alice.User.ID {
			t.Fatalf("expected channel OwnerUserID=%s, got ch=%+v err=%v", alice.User.ID, ch, err)
		}
		if cnt, _ := st.CountChannelMembers(ctx, chnID); cnt != 1 {
			t.Fatalf("expected CountChannelMembers==1, got %d", cnt)
		}

		bob, err := prov.Register(ctx, protocol.RegisterRequest{
			Handle: "bob", Email: "bob@airgap.local", Password: "Password123!", DisplayName: "Bob",
		})
		if err != nil {
			t.Fatalf("register bob: %v", err)
		}
		bobMem, err := st.GetChannelMember(ctx, chnID, bob.User.ID)
		if err != nil || bobMem.BaseRole != protocol.BaseRoleMember {
			t.Fatalf("expected bob to be BaseRoleMember, got mem=%+v err=%v", bobMem, err)
		}

		for i := 3; i <= 10; i++ {
			if _, err := prov.Register(ctx, protocol.RegisterRequest{
				Handle: fmt.Sprintf("user_%d", i), Email: fmt.Sprintf("user_%d@airgap.local", i), Password: "Password123!",
			}); err != nil {
				t.Fatalf("register user_%d failed: %v", i, err)
			}
		}
		if _, err := prov.Register(ctx, protocol.RegisterRequest{
			Handle: "user_11", Email: "user_11@airgap.local", Password: "Password123!",
		}); !errors.Is(err, auth.ErrMemberQuotaExceeded) {
			t.Fatalf("expected 11th user to hit ErrMemberQuotaExceeded, got %v", err)
		}
	})

	// Case 2: Unauthenticated official_bind -> ImportOfflineLicense -> 1st local user gets BaseRoleOwner
	t.Run("unauthenticated_official_bind_then_import", func(t *testing.T) {
		st := openTestSQLiteStore(t)
		offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
		nowMs := int64(1_795_762_800_000)

		gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
			OfficialLicensePubkey: offPub,
			Clock:                 func() int64 { return nowMs },
		})
		if err != nil {
			t.Fatalf("NewGate: %v", err)
		}
		chnID := "chn_01UNAUTH"
		if _, err := gate.SetupActivate(ctx, "", protocol.SetupActivateRequest{
			Mode:      protocol.SetupActivateModeOfficialBind,
			ChannelID: &chnID,
		}); err != nil {
			t.Fatalf("SetupActivate: %v", err)
		}
		rawLic := signEntLic(t, offPriv, chnID, gate.InstancePubkeyHex(), 10, true, nowMs)
		if _, err := gate.ImportOfflineLicenseBytes(ctx, rawLic); err != nil {
			t.Fatalf("ImportOfflineLicenseBytes: %v", err)
		}

		key, _ := auth.GenerateSigningKey("kid_unauth")
		prov, _ := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
			Issuer:          "https://unauth.local",
			EnrollInChannel: true,
			Clock:           func() time.Time { return time.UnixMilli(nowMs) },
		}, gate)

		alice, err := prov.Register(ctx, protocol.RegisterRequest{
			Handle: "alice", Email: "alice@unauth.local", Password: "Password123!",
		})
		if err != nil {
			t.Fatalf("register alice: %v", err)
		}
		mem, err := st.GetChannelMember(ctx, chnID, alice.User.ID)
		if err != nil || mem.BaseRole != protocol.BaseRoleOwner {
			t.Fatalf("expected alice to claim BaseRoleOwner after unauthenticated official_bind + import, got mem=%+v err=%v", mem, err)
		}
	})

	// Case 3: Authenticated official_bind (ownerUserID != "") -> ImportOfflineLicense -> 1st local user stays BaseRoleMember
	t.Run("authenticated_official_bind_preserves_owner", func(t *testing.T) {
		st := openTestSQLiteStore(t)
		offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
		nowMs := int64(1_795_762_800_000)

		gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
			OfficialLicensePubkey: offPub,
			Clock:                 func() int64 { return nowMs },
		})
		if err != nil {
			t.Fatalf("NewGate: %v", err)
		}
		chnID := "chn_01AUTH"
		if _, err := gate.SetupActivate(ctx, "usr_official_owner", protocol.SetupActivateRequest{
			Mode:      protocol.SetupActivateModeOfficialBind,
			ChannelID: &chnID,
		}); err != nil {
			t.Fatalf("SetupActivate: %v", err)
		}
		rawLic := signEntLic(t, offPriv, chnID, gate.InstancePubkeyHex(), 10, true, nowMs)
		if _, err := gate.ImportOfflineLicenseBytes(ctx, rawLic); err != nil {
			t.Fatalf("ImportOfflineLicenseBytes: %v", err)
		}

		key, _ := auth.GenerateSigningKey("kid_auth")
		prov, _ := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
			Issuer:          "https://auth.local",
			EnrollInChannel: true,
			Clock:           func() time.Time { return time.UnixMilli(nowMs) },
		}, gate)

		alice, err := prov.Register(ctx, protocol.RegisterRequest{
			Handle: "alice", Email: "alice@auth.local", Password: "Password123!",
		})
		if err != nil {
			t.Fatalf("register alice: %v", err)
		}
		mem, err := st.GetChannelMember(ctx, chnID, alice.User.ID)
		if err != nil || mem.BaseRole != protocol.BaseRoleMember {
			t.Fatalf("expected alice to stay BaseRoleMember when official owner exists, got mem=%+v err=%v", mem, err)
		}
		ch, _ := st.GetChannel(ctx, chnID)
		if ch.OwnerUserID != "usr_official_owner" {
			t.Fatalf("expected OwnerUserID preserved as usr_official_owner, got %q", ch.OwnerUserID)
		}
	})

	// Case 4: Concurrent registration race on unclaimed channel -> exactly 1 BaseRoleOwner matching channels.owner_user_id
	t.Run("concurrent_registration_race_single_owner", func(t *testing.T) {
		st := openTestSQLiteStore(t)
		offPub, offPriv, _ := ed25519.GenerateKey(rand.Reader)
		nowMs := int64(1_795_762_800_000)

		gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
			OfficialLicensePubkey: offPub,
			Clock:                 func() int64 { return nowMs },
		})
		if err != nil {
			t.Fatalf("NewGate: %v", err)
		}
		chnID := "chn_01RACEOWN"
		rawLic := signEntLic(t, offPriv, chnID, gate.InstancePubkeyHex(), 10, true, nowMs)
		if _, err := gate.SetupActivateOfflineBytes(ctx, "", "Race Owner", rawLic); err != nil {
			t.Fatalf("SetupActivateOfflineBytes: %v", err)
		}

		key, _ := auth.GenerateSigningKey("kid_race_own")
		prov, _ := auth.NewBuiltInAuthProvider(st, st, st, key, auth.BuiltInConfig{
			Issuer:          "https://race.local",
			EnrollInChannel: true,
			Clock:           func() time.Time { return time.UnixMilli(nowMs) },
		}, gate)

		const n = 6
		resps := make([]protocol.AuthResponse, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				resps[idx], errs[idx] = prov.Register(ctx, protocol.RegisterRequest{
					Handle:   fmt.Sprintf("racer_%d", idx),
					Email:    fmt.Sprintf("racer_%d@race.local", idx),
					Password: "Password123!",
				})
			}(i)
		}
		wg.Wait()

		for i, e := range errs {
			if e != nil {
				t.Fatalf("racer_%d failed: %v", i, e)
			}
		}

		ch, err := st.GetChannel(ctx, chnID)
		if err != nil || ch.OwnerUserID == "" {
			t.Fatalf("expected non-empty OwnerUserID, got ch=%+v err=%v", ch, err)
		}
		members, err := st.ListChannelMembers(ctx, chnID)
		if err != nil || len(members) != n {
			t.Fatalf("expected %d members, got %d err=%v", n, len(members), err)
		}
		ownerCount := 0
		for _, m := range members {
			if m.BaseRole == protocol.BaseRoleOwner {
				ownerCount++
				if m.UserID != ch.OwnerUserID {
					t.Fatalf("owner member UserID=%s does not match channel OwnerUserID=%s", m.UserID, ch.OwnerUserID)
				}
			} else if m.BaseRole != protocol.BaseRoleMember {
				t.Fatalf("unexpected role %s for %s", m.BaseRole, m.UserID)
			}
		}
		if ownerCount != 1 {
			t.Fatalf("expected exactly 1 BaseRoleOwner, got %d", ownerCount)
		}
	})
}
