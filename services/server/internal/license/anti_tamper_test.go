package license_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func TestProductionBuildForbidsPubkeyEnvAndRuntimeOverride(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)

	pinnedPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate pinned key: %v", err)
	}
	overridePub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate override key: %v", err)
	}
	pinnedHex := hex.EncodeToString(pinnedPub)
	overrideHex := hex.EncodeToString(overridePub)

	spki, err := x509.MarshalPKIXPublicKey(overridePub)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	overridePEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki}))

	origProd := license.ProductionBuild
	origPinned := license.PinnedOfficialLicensePubkeyHex
	t.Cleanup(func() {
		license.ProductionBuild = origProd
		license.PinnedOfficialLicensePubkeyHex = origPinned
	})

	license.PinnedOfficialLicensePubkeyHex = pinnedHex

	// 1. Dev build allows env-var override (hex and PEM)
	license.ProductionBuild = "false"
	t.Setenv("DENV_LICENSE_PUBKEY_HEX", overrideHex)
	t.Setenv("DENV_LICENSE_PUBKEY_PEM", "")
	gotDevHex, err := license.OfficialLicensePublicKeyFromEnv()
	if err != nil || hex.EncodeToString(gotDevHex) != overrideHex {
		t.Fatalf("dev build should allow DENV_LICENSE_PUBKEY_HEX override, got %x err=%v", gotDevHex, err)
	}

	t.Setenv("DENV_LICENSE_PUBKEY_HEX", "")
	t.Setenv("DENV_LICENSE_PUBKEY_PEM", overridePEM)
	gotDevPEM, err := license.OfficialLicensePublicKeyFromEnv()
	if err != nil || hex.EncodeToString(gotDevPEM) != overrideHex {
		t.Fatalf("dev build should allow DENV_LICENSE_PUBKEY_PEM override, got %x err=%v", gotDevPEM, err)
	}

	// 2. Production build FORBIDS DENV_LICENSE_PUBKEY_HEX and DENV_LICENSE_PUBKEY_PEM
	license.ProductionBuild = "true"
	if !license.IsProductionBuild() {
		t.Fatalf("expected IsProductionBuild() == true")
	}

	t.Setenv("DENV_LICENSE_PUBKEY_HEX", overrideHex)
	t.Setenv("DENV_LICENSE_PUBKEY_PEM", "")
	if _, err := license.OfficialLicensePublicKeyFromEnv(); !errors.Is(err, license.ErrPubkeyOverrideForbidden) {
		t.Fatalf("expected ErrPubkeyOverrideForbidden for HEX env in prod, got %v", err)
	}
	if _, err := license.NewGate(ctx, st, st, st, license.GateConfig{}); !errors.Is(err, license.ErrPubkeyOverrideForbidden) {
		t.Fatalf("expected NewGate ErrPubkeyOverrideForbidden when HEX env set in prod, got %v", err)
	}

	t.Setenv("DENV_LICENSE_PUBKEY_HEX", "")
	t.Setenv("DENV_LICENSE_PUBKEY_PEM", overridePEM)
	if _, err := license.OfficialLicensePublicKeyFromEnv(); !errors.Is(err, license.ErrPubkeyOverrideForbidden) {
		t.Fatalf("expected ErrPubkeyOverrideForbidden for PEM env in prod, got %v", err)
	}

	// 3. Production build FORBIDS passing a different runtime pubkey via GateConfig
	t.Setenv("DENV_LICENSE_PUBKEY_HEX", "")
	t.Setenv("DENV_LICENSE_PUBKEY_PEM", "")
	if _, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: overridePub,
	}); !errors.Is(err, license.ErrPubkeyOverrideForbidden) {
		t.Fatalf("expected NewGate ErrPubkeyOverrideForbidden on mismatched GateConfig pubkey in prod, got %v", err)
	}

	// 4. Production build succeeds with pinned pubkey (either omitted or matching)
	gotProd, err := license.OfficialLicensePublicKeyFromEnv()
	if err != nil || hex.EncodeToString(gotProd) != pinnedHex {
		t.Fatalf("expected pinned pubkey in prod, got %x err=%v", gotProd, err)
	}
	if _, err := license.NewGate(ctx, st, st, st, license.GateConfig{}); err != nil {
		t.Fatalf("expected NewGate to succeed with pinned pubkey in prod, got %v", err)
	}
	if _, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pinnedPub,
	}); err != nil {
		t.Fatalf("expected NewGate to succeed with matching pinned pubkey in prod, got %v", err)
	}
}

func TestMonotonicClockHighWaterMarkDetectsRollbackAndRefusesGraceExtension(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	offPub, offPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	t0 := int64(1_800_000_000_000)
	var nowMs atomic.Int64
	nowMs.Store(t0)

	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	actResp, err := gate.SetupActivate(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
	})
	if err != nil {
		t.Fatalf("SetupActivate: %v", err)
	}
	chnID := actResp.Channel.ID

	// Advance clock by 4 days (still inside 7-day grace)
	tDay4 := t0 + 4*license.DayMillis
	nowMs.Store(tDay4)
	pol4, err := gate.EffectivePolicy(ctx)
	if err != nil || pol4.State != protocol.LicenseStateActive {
		t.Fatalf("expected active at day 4, got %+v err=%v", pol4, err)
	}

	// Verify license_clock_high_water_ms is persisted in instance_kv
	rawHW, err := st.GetInstanceKV(ctx, "license_clock_high_water_ms")
	if err != nil {
		t.Fatalf("expected license_clock_high_water_ms persisted in instance_kv, got err=%v", err)
	}
	persistedHW, err := strconv.ParseInt(strings.TrimSpace(rawHW), 10, 64)
	if err != nil || persistedHW != tDay4 {
		t.Fatalf("expected persisted high-water mark %d, got %q (err=%v)", tDay4, rawHW, err)
	}

	// Small drift (<= 24h, e.g. 2 hours behind) does NOT degrade state, and high-water mark never decreases
	nowMs.Store(tDay4 - 2*int64(time.Hour/time.Millisecond))
	polDrift, err := gate.EffectivePolicy(ctx)
	if err != nil || polDrift.State != protocol.LicenseStateActive {
		t.Fatalf("expected active on 2h drift, got %+v err=%v", polDrift, err)
	}
	if gate.IsClockRollbackDetected() || gate.ClockHighWaterMs() != tDay4 {
		t.Fatalf("unexpected rollback/high-water on 2h drift: rb=%v hw=%d", gate.IsClockRollbackDetected(), gate.ClockHighWaterMs())
	}

	// Roll back system clock by > 24h (e.g. 36h behind high-water mark) across a fresh Gate restart!
	nowMs.Store(tDay4 - 36*int64(time.Hour/time.Millisecond))
	restartedGate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: offPub,
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatalf("restarted NewGate: %v", err)
	}
	polRB, err := restartedGate.EffectivePolicy(ctx)
	if err != nil {
		t.Fatalf("EffectivePolicy after rollback: %v", err)
	}
	if polRB.State != protocol.LicenseStateReadonlyExpired {
		t.Fatalf("expected READONLY_EXPIRED on >24h clock rollback, got %s", polRB.State)
	}
	if !restartedGate.IsClockRollbackDetected() || restartedGate.ClockRollbackWarning() == "" {
		t.Fatalf("expected clock rollback warning surfaced, got detected=%v warning=%q", restartedGate.IsClockRollbackDetected(), restartedGate.ClockRollbackWarning())
	}
	if err := restartedGate.AllowWrite(ctx); !errors.Is(err, license.ErrReadonlyExpired) || !errors.Is(err, license.ErrClockRollbackDetected) {
		t.Fatalf("expected AllowWrite to fail with ErrReadonlyExpired wrapping ErrClockRollbackDetected, got %v", err)
	}

	// Attacker CANNOT import an offline license that already expired before high-water mark by rolling clock back!
	expiredBeforeHW := tDay4 - 1000
	expiredLic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         chnID,
		InstancePubkeyHex: restartedGate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierProExpanded,
		MaxMembers:        50,
		MaxWorkerDevices:  10,
		GraceDays:         30,
		IssuedAt:          t0,
		ExpiresAt:         &expiredBeforeHW,
	}, offPriv, "off_1")
	if err != nil {
		t.Fatalf("SignLicensePayload: %v", err)
	}
	if _, err := restartedGate.ImportOfflineLicense(ctx, expiredLic); !errors.Is(err, license.ErrLicenseExpired) {
		t.Fatalf("expected ErrLicenseExpired against monotonic high-water mark, got %v", err)
	}

	// Restoring system clock to >= high-water mark clears rollback warning; advancing past day 7 still expires!
	nowMs.Store(tDay4 + 1000)
	polRecovered, err := restartedGate.EffectivePolicy(ctx)
	if err != nil || polRecovered.State != protocol.LicenseStateActive || restartedGate.IsClockRollbackDetected() {
		t.Fatalf("expected recovery when clock restored, got state=%s rb=%v err=%v", polRecovered.State, restartedGate.IsClockRollbackDetected(), err)
	}
}

func TestCommercialRuleNoPureOfflineFreeAndRejectFreeOfflineLicense(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t)
	offPub, offPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	t0 := int64(1_800_100_000_000)
	var nowMs atomic.Int64
	nowMs.Store(t0)

	// Official heartbeat server issuing Free SignedQuotaToken with 7-day grace
	var hbCount atomic.Int32
	var boundChnID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hbCount.Add(1)
		reg := store.RegisteredChannelRecord{
			ID:               boundChnID,
			OwnerUserID:      "usr_owner",
			HostMode:         protocol.HostModeSelfhost,
			Name:             "Free Selfhost",
			PlanTier:         protocol.PlanTierFree,
			MaxMembers:       license.DefaultFreeMaxMembers,
			MaxWorkerDevices: license.DefaultFreeMaxWorkerDevices,
			GraceDays:        license.DefaultGraceDays,
		}
		jwtStr, pol, err := license.IssueQuotaToken(reg, nowMs.Load(), "https://official.tinadec.dev", offPriv, "off_k1")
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
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}

	// Default heartbeat interval must be 6h and grace days must be 7
	if license.DefaultHeartbeatInterval != 6*time.Hour || license.DefaultGraceDays != 7 {
		t.Fatalf("expected 6h heartbeat and 7-day grace, got %v / %d", license.DefaultHeartbeatInterval, license.DefaultGraceDays)
	}

	// 1. Free-tier offline .denv-license MUST be rejected even if validly signed with official key!
	exp := t0 + 365*license.DayMillis
	freeOfflineLic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         "chn_01FREE_OFFLINE",
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierFree,
		MaxMembers:        10,
		MaxWorkerDevices:  3,
		GraceDays:         365,
		IssuedAt:          t0,
		ExpiresAt:         &exp,
	}, offPriv, "off_k1")
	if err != nil {
		t.Fatalf("SignLicensePayload: %v", err)
	}
	if err := license.VerifyOfflineLicense(freeOfflineLic, offPub, license.VerifyOpts{
		ExpectedChannelID:         "chn_01FREE_OFFLINE",
		ExpectedInstancePubkeyHex: gate.InstancePubkeyHex(),
		NowMs:                     t0,
	}); !errors.Is(err, license.ErrLicenseNotEntitled) {
		t.Fatalf("expected ErrLicenseNotEntitled for free-tier offline license, got %v", err)
	}
	rawFreeLic, _ := json.Marshal(freeOfflineLic)
	if _, err := gate.SetupActivateOfflineBytes(ctx, "usr_owner", "No Free Offline", rawFreeLic); !errors.Is(err, license.ErrLicenseNotEntitled) {
		t.Fatalf("expected SetupActivateOfflineBytes to reject free-tier offline license with ErrLicenseNotEntitled, got %v", err)
	}

	// 2. Local standalone init (selfhost_local_init="true") MUST NOT grant perpetual offline Free/Enterprise mode!
	actResp, err := gate.SetupActivate(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
	})
	if err != nil {
		t.Fatalf("SetupActivate: %v", err)
	}
	boundChnID = actResp.Channel.ID
	if err := st.SetInstanceKV(ctx, "selfhost_local_init", "true", t0); err != nil {
		t.Fatalf("SetInstanceKV selfhost_local_init: %v", err)
	}
	if err := st.SetInstanceKV(ctx, "selfhost_channel_secret", "sec_free_hb", t0); err != nil {
		t.Fatalf("SetInstanceKV channel secret: %v", err)
	}

	polInit, err := gate.EffectivePolicy(ctx)
	if err != nil {
		t.Fatalf("EffectivePolicy after local init: %v", err)
	}
	if polInit.PlanTier != protocol.PlanTierFree || polInit.MaxMembers != license.DefaultFreeMaxMembers || polInit.GraceUntil == nil {
		t.Fatalf("local init must remain Free tier with 7-day grace, got %+v", polInit)
	}

	// Importing a Free-tier offline license on an existing channel MUST ALSO be rejected
	freeOfflineLic2, _ := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         boundChnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierFree,
		MaxMembers:        10,
		MaxWorkerDevices:  3,
		GraceDays:         365,
		IssuedAt:          t0,
		ExpiresAt:         &exp,
	}, offPriv, "off_k1")
	if _, err := gate.ImportOfflineLicense(ctx, freeOfflineLic2); !errors.Is(err, license.ErrLicenseNotEntitled) {
		t.Fatalf("expected ImportOfflineLicense to reject free tier with ErrLicenseNotEntitled, got %v", err)
	}

	// After 7-day grace without connecting to denv-official -> MUST degrade to READONLY_EXPIRED!
	nowMs.Store(*polInit.GraceUntil + 1)
	polOverdue, err := gate.EffectivePolicy(ctx)
	if err != nil {
		t.Fatalf("EffectivePolicy overdue: %v", err)
	}
	if polOverdue.State != protocol.LicenseStateReadonlyExpired {
		t.Fatalf("expected Free selfhost (even with localInit) to degrade to READONLY_EXPIRED after 7 days, got %+v", polOverdue)
	}
	if err := gate.AllowWrite(ctx); !errors.Is(err, license.ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired when overdue, got %v", err)
	}

	// Reconnecting via denv-official HeartbeatSync restores Active for another 7-day grace window!
	polRefreshed, err := gate.HeartbeatSync(ctx)
	if err != nil {
		t.Fatalf("HeartbeatSync recovery failed: %v", err)
	}
	if polRefreshed.State != protocol.LicenseStateActive || polRefreshed.Source != protocol.LicenseSourceOfficialQuotaToken || hbCount.Load() != 1 {
		t.Fatalf("expected Active via official quota token after heartbeat, got %+v hb=%d", polRefreshed, hbCount.Load())
	}
	if err := gate.AllowWrite(ctx); err != nil {
		t.Fatalf("expected AllowWrite nil after heartbeat refresh, got %v", err)
	}

	// Paid Pro/Enterprise offline .denv-license STILL accepted cleanly!
	paidExp := nowMs.Load() + 90*license.DayMillis
	paidLic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         boundChnID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierProExpanded,
		MaxMembers:        100,
		MaxWorkerDevices:  20,
		RelayEnabled:      true,
		AllowLocalAuth:    true,
		GraceDays:         30,
		IssuedAt:          nowMs.Load(),
		ExpiresAt:         &paidExp,
	}, offPriv, "off_k1")
	if err != nil {
		t.Fatalf("SignLicensePayload paid: %v", err)
	}
	impPaid, err := gate.ImportOfflineLicense(ctx, paidLic)
	if err != nil || impPaid.Policy.Source != protocol.LicenseSourceOfflineLicense || impPaid.Policy.PlanTier != protocol.PlanTierProExpanded {
		t.Fatalf("expected paid offline license accepted, got %+v err=%v", impPaid, err)
	}
}
