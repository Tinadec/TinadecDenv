package license

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	// Open-source self-host imposes no free member or worker device cap (0 = unlimited),
	// while retaining mandatory official unified authentication and 7-day sync grace checks.
	DefaultFreeMaxMembers       int32 = 0
	DefaultFreeMaxWorkerDevices int32 = 0
	DefaultGraceDays            int32 = 7
	DayMillis                   int64 = 86_400_000
	ClockRollbackToleranceMs    int64 = 24 * 60 * 60 * 1000
	DefaultHeartbeatInterval          = 6 * time.Hour

	kvKeyChannelSecret    = "selfhost_channel_secret"
	kvKeyOfficialURL      = "selfhost_official_url"
	kvKeyLocalInit        = "selfhost_local_init"
	kvKeyClockHighWaterMs = "license_clock_high_water_ms"
)

// LicenseGate governs single-channel activation, member/worker quotas, 6-hour Official
// heartbeat sync, 7-day offline grace boundary enforcement, READONLY_EXPIRED write blocking,
// and Ed25519 .denv-license hot unlock.
type LicenseGate interface {
	EffectivePolicy(ctx context.Context) (protocol.EffectivePolicy, error)
	AllowWrite(ctx context.Context) error
	AllowLocalAuth(ctx context.Context) bool
	SetupStatus(ctx context.Context) (protocol.SetupStatusResponse, error)
	SetupActivate(ctx context.Context, ownerUserID string, req protocol.SetupActivateRequest) (protocol.SetupActivateResponse, error)
	SetupActivateOfflineBytes(ctx context.Context, ownerUserID, channelName string, rawLicense []byte) (protocol.SetupActivateResponse, error)
	ImportOfflineLicense(ctx context.Context, policy protocol.LicensePolicy) (protocol.ImportLicenseResponse, error)
	ImportOfflineLicenseBytes(ctx context.Context, rawJSON []byte) (protocol.ImportLicenseResponse, error)
	HeartbeatSync(ctx context.Context) (protocol.EffectivePolicy, error)
	StartHeartbeatLoop(ctx context.Context)
	BoundChannelID(ctx context.Context) string
	MaxMembers(ctx context.Context) int32
	InstancePubkeyHex() string
}

// GateConfig configures a SelfHost LicenseGate instance.
type GateConfig struct {
	OfficialLicensePubkey ed25519.PublicKey
	OfficialURL           string
	InstanceVersion       string
	HeartbeatInterval     time.Duration
	HTTPClient            *http.Client
	Clock                 func() int64 // UTC epoch ms
}

// Gate implements LicenseGate backed by store.ChannelStore, store.PermStore, and store.InstanceStateStore.
type Gate struct {
	channels store.ChannelStore
	perms    store.PermStore
	kv       store.InstanceStateStore
	cfg      GateConfig

	instancePub       ed25519.PublicKey
	instancePriv      ed25519.PrivateKey
	instancePubkeyHex string

	mu                    sync.RWMutex
	cachedPolicy          *protocol.EffectivePolicy
	clockHighWaterMs      int64
	clockRollbackDetected bool
	clockRollbackWarning  string
}

func NewGate(
	ctx context.Context,
	channels store.ChannelStore,
	perms store.PermStore,
	kv store.InstanceStateStore,
	cfg GateConfig,
) (*Gate, error) {
	if channels == nil {
		return nil, errors.New("license: ChannelStore is required")
	}
	if perms == nil {
		return nil, errors.New("license: PermStore is required")
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.InstanceVersion == "" {
		cfg.InstanceVersion = "1.0.0"
	}
	if IsProductionBuild() {
		if strings.TrimSpace(os.Getenv("DENV_LICENSE_PUBKEY_PEM")) != "" ||
			strings.TrimSpace(os.Getenv("DENV_LICENSE_PUBKEY_HEX")) != "" {
			return nil, ErrPubkeyOverrideForbidden
		}
		pinnedPub, err := PinnedOfficialLicensePublicKey()
		if err != nil {
			return nil, err
		}
		if len(cfg.OfficialLicensePubkey) > 0 && !bytes.Equal(cfg.OfficialLicensePubkey, pinnedPub) {
			return nil, ErrPubkeyOverrideForbidden
		}
		cfg.OfficialLicensePubkey = pinnedPub
	} else if len(cfg.OfficialLicensePubkey) == 0 {
		pub, err := OfficialLicensePublicKeyFromEnv()
		if err != nil {
			return nil, err
		}
		cfg.OfficialLicensePubkey = pub
	}

	rawNowMs := cfg.Clock()
	pub, priv, pubHex, err := LoadOrCreateInstanceKeypair(ctx, kv, rawNowMs)
	if err != nil {
		return nil, err
	}

	g := &Gate{
		channels:          channels,
		perms:             perms,
		kv:                kv,
		cfg:               cfg,
		instancePub:       pub,
		instancePriv:      priv,
		instancePubkeyHex: pubHex,
	}
	g.observeClock(ctx, rawNowMs)
	return g, nil
}

// ClockHighWaterMs returns the highest observed monotonic clock timestamp (UTC epoch ms).
func (g *Gate) ClockHighWaterMs() int64 {
	g.mu.RLock()
	hw := g.clockHighWaterMs
	g.mu.RUnlock()
	return hw
}

// IsClockRollbackDetected reports whether the most recent clock observation detected a >24h rollback.
func (g *Gate) IsClockRollbackDetected() bool {
	g.mu.RLock()
	rb := g.clockRollbackDetected
	g.mu.RUnlock()
	return rb
}

// ClockRollbackWarning returns a human-readable warning when a >24h system clock rollback is active.
func (g *Gate) ClockRollbackWarning() string {
	g.mu.RLock()
	w := g.clockRollbackWarning
	g.mu.RUnlock()
	return w
}

func (g *Gate) observeClock(ctx context.Context, rawNowMs int64) (int64, bool) {
	return g.observeClockWithAuthoritative(ctx, rawNowMs, 0)
}

func (g *Gate) observeClockWithAuthoritative(ctx context.Context, rawNowMs int64, authoritativeMs int64) (int64, bool) {
	var persistedHigh int64
	if g.kv != nil {
		if raw, err := g.kv.GetInstanceKV(ctx, kvKeyClockHighWaterMs); err == nil {
			if parsed, pErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); pErr == nil && parsed > 0 {
				persistedHigh = parsed
			}
		}
	}

	g.mu.Lock()
	highWater := g.clockHighWaterMs
	if persistedHigh > highWater {
		highWater = persistedHigh
	}
	if authoritativeMs > highWater {
		highWater = authoritativeMs
	}

	rollback := false
	effectiveNow := rawNowMs
	if highWater > 0 && rawNowMs < highWater-ClockRollbackToleranceMs {
		rollback = true
		effectiveNow = highWater
		deltaHours := float64(highWater-rawNowMs) / float64(time.Hour/time.Millisecond)
		g.clockRollbackDetected = true
		g.clockRollbackWarning = fmt.Sprintf(
			"system clock rolled back %.1fh behind monotonic high-water mark (%d < %d); grace period extension refused",
			deltaHours, rawNowMs, highWater,
		)
	} else {
		if rawNowMs > highWater {
			highWater = rawNowMs
		}
		if highWater > effectiveNow {
			effectiveNow = highWater
		}
		g.clockRollbackDetected = false
		g.clockRollbackWarning = ""
	}
	g.clockHighWaterMs = highWater
	shouldPersist := g.kv != nil && highWater > persistedHigh
	g.mu.Unlock()

	if shouldPersist {
		_ = g.kv.SetInstanceKV(ctx, kvKeyClockHighWaterMs, strconv.FormatInt(highWater, 10), highWater)
	}
	return effectiveNow, rollback
}

func (g *Gate) InstancePubkeyHex() string {
	return g.instancePubkeyHex
}

func (g *Gate) BoundChannelID(ctx context.Context) string {
	pol, err := g.EffectivePolicy(ctx)
	if err != nil {
		return ""
	}
	return pol.ChannelID
}

func (g *Gate) MaxMembers(ctx context.Context) int32 {
	pol, err := g.EffectivePolicy(ctx)
	if err != nil {
		return DefaultFreeMaxMembers
	}
	return pol.MaxMembers
}

func (g *Gate) AllowLocalAuth(ctx context.Context) bool {
	pol, err := g.EffectivePolicy(ctx)
	if err != nil {
		return false
	}
	return pol.AllowLocalAuth
}

func (g *Gate) AllowWrite(ctx context.Context) error {
	pol, err := g.EffectivePolicy(ctx)
	if err != nil {
		return err
	}
	if pol.State == protocol.LicenseStateReadonlyExpired {
		if g.IsClockRollbackDetected() {
			return newLicenseError(
				ErrReadonlyExpired.HTTPStatus,
				ErrReadonlyExpired.Code,
				g.ClockRollbackWarning(),
				ErrClockRollbackDetected,
			)
		}
		return ErrReadonlyExpired
	}
	return nil
}

func (g *Gate) EffectivePolicy(ctx context.Context) (protocol.EffectivePolicy, error) {
	ch, err := g.channels.GetSingletonChannel(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.EffectivePolicy{}, ErrNotActivated
		}
		return protocol.EffectivePolicy{}, err
	}

	curMembers, err := g.channels.CountChannelMembers(ctx, ch.ID)
	if err != nil {
		return protocol.EffectivePolicy{}, err
	}
	curWorkers, err := g.perms.CountWorkerDevices(ctx, ch.ID)
	if err != nil {
		return protocol.EffectivePolicy{}, err
	}

	nowMs, rollbackDetected := g.observeClock(ctx, g.cfg.Clock())
	localInit := false
	if g.kv != nil {
		if v, kvErr := g.kv.GetInstanceKV(ctx, kvKeyLocalInit); kvErr == nil && v == "true" {
			localInit = true
		}
	}
	pol := g.evaluateChannelPolicy(ch, curMembers, curWorkers, nowMs, localInit, rollbackDetected)

	g.mu.Lock()
	cp := pol
	g.cachedPolicy = &cp
	g.mu.Unlock()

	return pol, nil
}

func (g *Gate) evaluateChannelPolicy(ch store.ChannelRecord, curMembers, curWorkers int32, nowMs int64, localInit bool, rollbackDetected bool) protocol.EffectivePolicy {
	// 1. Check persisted offline .denv-license first (non-Free paid/Enterprise tiers only)
	if strings.TrimSpace(ch.OfflineLicenseBlob) != "" {
		lic, err := VerifyOfflineLicenseBytes([]byte(ch.OfflineLicenseBlob), g.cfg.OfficialLicensePubkey, VerifyOpts{
			ExpectedChannelID:         ch.ID,
			ExpectedInstancePubkeyHex: g.instancePubkeyHex,
			NowMs:                     nowMs,
		})
		if err == nil {
			state := protocol.LicenseStateActive
			if rollbackDetected && lic.Payload.ExpiresAt != nil && *lic.Payload.ExpiresAt > 0 {
				state = protocol.LicenseStateReadonlyExpired
			}
			return protocol.EffectivePolicy{
				ChannelID:        ch.ID,
				State:            state,
				Source:           protocol.LicenseSourceOfflineLicense,
				PlanTier:         lic.Payload.PlanTier,
				SingletonLock:    true,
				MaxMembers:       lic.Payload.MaxMembers,
				MaxWorkerDevices: lic.Payload.MaxWorkerDevices,
				CurrentMembers:   curMembers,
				CurrentWorkers:   curWorkers,
				RelayEnabled:     lic.Payload.RelayEnabled,
				AllowLocalAuth:   lic.Payload.AllowLocalAuth,
				ExpiresAt:        lic.Payload.ExpiresAt,
			}
		}
		if errors.Is(err, ErrLicenseExpired) {
			// Offline license expired: enforce readonly_expired and do NOT fall back to older QuotaTokenJWT.
			var unmarshaled protocol.LicensePolicy
			_ = json.Unmarshal([]byte(ch.OfflineLicenseBlob), &unmarshaled)
			return protocol.EffectivePolicy{
				ChannelID:        ch.ID,
				State:            protocol.LicenseStateReadonlyExpired,
				Source:           protocol.LicenseSourceOfflineLicense,
				PlanTier:         unmarshaled.Payload.PlanTier,
				SingletonLock:    true,
				MaxMembers:       unmarshaled.Payload.MaxMembers,
				MaxWorkerDevices: unmarshaled.Payload.MaxWorkerDevices,
				CurrentMembers:   curMembers,
				CurrentWorkers:   curWorkers,
				RelayEnabled:     unmarshaled.Payload.RelayEnabled,
				AllowLocalAuth:   unmarshaled.Payload.AllowLocalAuth,
				ExpiresAt:        unmarshaled.Payload.ExpiresAt,
			}
		}
	}

	// 2. Check Official SignedQuotaToken JWT
	if strings.TrimSpace(ch.QuotaTokenJWT) != "" {
		tok, err := VerifyQuotaTokenSignature(ch.QuotaTokenJWT, g.cfg.OfficialLicensePubkey)
		if err == nil && tok.Sub == ch.ID && (tok.InstancePubkeyHex == "" || strings.EqualFold(tok.InstancePubkeyHex, g.instancePubkeyHex)) {
			state := protocol.LicenseStateActive
			if rollbackDetected || nowMs > tok.GraceUntil {
				state = protocol.LicenseStateReadonlyExpired
			}
			gu := tok.GraceUntil
			return protocol.EffectivePolicy{
				ChannelID:        ch.ID,
				State:            state,
				Source:           protocol.LicenseSourceOfficialQuotaToken,
				PlanTier:         tok.PlanTier,
				SingletonLock:    true,
				MaxMembers:       tok.MaxMembers,
				MaxWorkerDevices: tok.MaxWorkerDevices,
				CurrentMembers:   curMembers,
				CurrentWorkers:   curWorkers,
				RelayEnabled:     tok.RelayEnabled,
				AllowLocalAuth:   tok.AllowLocalAuth,
				GraceUntil:       &gu,
			}
		}
	}

	// 3. Free default (including local standalone selfhost init):
	// Commercial rule: Free self-host MUST connect periodically to denv-official cloud
	// (6h heartbeat + 7-day grace, degrading to READONLY_EXPIRED when overdue — no pure offline Free mode).
	baseMs := ch.CreatedAt
	if ch.LastOfficialSyncAt > baseMs {
		baseMs = ch.LastOfficialSyncAt
	}
	graceUntil := baseMs + int64(DefaultGraceDays)*DayMillis
	state := protocol.LicenseStateActive
	if rollbackDetected || nowMs > graceUntil {
		state = protocol.LicenseStateReadonlyExpired
	}
	return protocol.EffectivePolicy{
		ChannelID:        ch.ID,
		State:            state,
		Source:           protocol.LicenseSourceFreeDefault,
		PlanTier:         protocol.PlanTierFree,
		SingletonLock:    true,
		MaxMembers:       DefaultFreeMaxMembers,
		MaxWorkerDevices: DefaultFreeMaxWorkerDevices,
		CurrentMembers:   curMembers,
		CurrentWorkers:   curWorkers,
		RelayEnabled:     false,
		AllowLocalAuth:   localInit && state != protocol.LicenseStateReadonlyExpired,
		GraceUntil:       &graceUntil,
	}
}

func (g *Gate) SetupStatus(ctx context.Context) (protocol.SetupStatusResponse, error) {
	ch, err := g.channels.GetSingletonChannel(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SetupStatusResponse{
				Initialized:       false,
				HostMode:          protocol.HostModeSelfhost,
				InstancePubkeyHex: g.instancePubkeyHex,
			}, nil
		}
		return protocol.SetupStatusResponse{}, err
	}
	pol, err := g.EffectivePolicy(ctx)
	if err != nil {
		return protocol.SetupStatusResponse{}, err
	}
	cid := ch.ID
	return protocol.SetupStatusResponse{
		Initialized:       true,
		HostMode:          protocol.HostModeSelfhost,
		ChannelID:         &cid,
		InstancePubkeyHex: g.instancePubkeyHex,
		Policy:            &pol,
	}, nil
}

func (g *Gate) SetupActivate(ctx context.Context, ownerUserID string, req protocol.SetupActivateRequest) (protocol.SetupActivateResponse, error) {
	var rawLicense []byte
	if req.Mode == protocol.SetupActivateModeOfflineLicense {
		if req.OfflineLicense == nil {
			return protocol.SetupActivateResponse{}, ErrMalformedLicenseEnvelope
		}
		var err error
		rawLicense, err = json.Marshal(req.OfflineLicense)
		if err != nil {
			return protocol.SetupActivateResponse{}, ErrMalformedLicenseEnvelope
		}
	}
	return g.setupActivateInternal(ctx, ownerUserID, req, rawLicense)
}

// SetupActivateOfflineBytes activates the singleton channel using raw .denv-license JSON bytes,
// preserving any unknown payload fields for CanonicalJSON Ed25519 verification.
func (g *Gate) SetupActivateOfflineBytes(ctx context.Context, ownerUserID, channelName string, rawLicense []byte) (protocol.SetupActivateResponse, error) {
	var namePtr *string
	if strings.TrimSpace(channelName) != "" {
		n := strings.TrimSpace(channelName)
		namePtr = &n
	}
	return g.setupActivateInternal(ctx, ownerUserID, protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfflineLicense,
		Name: namePtr,
	}, rawLicense)
}

// SetupActivateFromJSON decodes a raw JSON SetupActivateRequest body while preserving
// raw offline_license JSON bytes (including arbitrary extra payload fields).
func (g *Gate) SetupActivateFromJSON(ctx context.Context, ownerUserID string, rawReqJSON []byte) (protocol.SetupActivateResponse, error) {
	var rawTop struct {
		OfflineLicense json.RawMessage `json:"offline_license"`
	}
	if err := json.Unmarshal(rawReqJSON, &rawTop); err != nil {
		return protocol.SetupActivateResponse{}, newLicenseError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid setup activate JSON", err)
	}
	var req protocol.SetupActivateRequest
	if err := json.Unmarshal(rawReqJSON, &req); err != nil {
		return protocol.SetupActivateResponse{}, newLicenseError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid setup activate request", err)
	}
	var rawLicense []byte
	if req.Mode == protocol.SetupActivateModeOfflineLicense {
		trimmed := bytes.TrimSpace(rawTop.OfflineLicense)
		if len(trimmed) == 0 || string(trimmed) == "null" {
			return protocol.SetupActivateResponse{}, ErrMalformedLicenseEnvelope
		}
		rawLicense = trimmed
	}
	return g.setupActivateInternal(ctx, ownerUserID, req, rawLicense)
}

func (g *Gate) setupActivateInternal(ctx context.Context, ownerUserID string, req protocol.SetupActivateRequest, rawLicense []byte) (protocol.SetupActivateResponse, error) {
	if _, err := g.channels.GetSingletonChannel(ctx); err == nil {
		return protocol.SetupActivateResponse{}, ErrSingletonChannelLocked
	} else if !errors.Is(err, store.ErrNotFound) {
		return protocol.SetupActivateResponse{}, err
	}

	if !req.Mode.Valid() {
		return protocol.SetupActivateResponse{}, newLicenseError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid setup activate mode", nil)
	}

	nowMs, _ := g.observeClock(ctx, g.cfg.Clock())
	channelID := ""
	if req.ChannelID != nil && strings.TrimSpace(*req.ChannelID) != "" {
		channelID = strings.TrimSpace(*req.ChannelID)
	}

	name := "Self-Hosted Channel"
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		name = strings.TrimSpace(*req.Name)
	}
	desc := ""
	if req.Description != nil {
		desc = *req.Description
	}
	ownerUserID = strings.TrimSpace(ownerUserID)

	var offlineBlob string
	if req.Mode == protocol.SetupActivateModeOfflineLicense {
		if len(bytes.TrimSpace(rawLicense)) == 0 {
			return protocol.SetupActivateResponse{}, ErrMalformedLicenseEnvelope
		}
		lic, err := VerifyOfflineLicenseBytes(rawLicense, g.cfg.OfficialLicensePubkey, VerifyOpts{
			ExpectedChannelID:         channelID,
			ExpectedInstancePubkeyHex: g.instancePubkeyHex,
			NowMs:                     nowMs,
		})
		if err != nil {
			return protocol.SetupActivateResponse{}, err
		}
		if channelID == "" {
			channelID = lic.Payload.ChannelID
		}
		offlineBlob = string(rawLicense)
	} else if channelID == "" {
		channelID = protocol.NewID(protocol.IdPrefixChannel)
	}

	var quotaJWT string
	if req.Mode == protocol.SetupActivateModeOfficialBind && (req.ChannelSecret != nil || req.OfficialURL != nil) {
		officialURL := g.cfg.OfficialURL
		if req.OfficialURL != nil {
			officialURL = strings.TrimSpace(*req.OfficialURL)
		}
		if req.ChannelSecret == nil || strings.TrimSpace(*req.ChannelSecret) == "" || officialURL == "" || req.ChannelID == nil {
			return protocol.SetupActivateResponse{}, ErrOfficialSyncUnavailable
		}
		var err error
		quotaJWT, err = g.fetchQuota(ctx, officialURL, strings.TrimSpace(*req.ChannelSecret), channelID, 0, 0)
		if err != nil {
			return protocol.SetupActivateResponse{}, err
		}
	}
	g.mu.Lock()
	if _, err := g.channels.GetSingletonChannel(ctx); err == nil {
		g.mu.Unlock()
		return protocol.SetupActivateResponse{}, ErrSingletonChannelLocked
	}
	if g.kv != nil {
		if req.ChannelSecret != nil && strings.TrimSpace(*req.ChannelSecret) != "" {
			if err := g.kv.SetInstanceKV(ctx, kvKeyChannelSecret, strings.TrimSpace(*req.ChannelSecret), nowMs); err != nil {
				g.mu.Unlock()
				return protocol.SetupActivateResponse{}, err
			}
		}
		if req.OfficialURL != nil && strings.TrimSpace(*req.OfficialURL) != "" {
			if err := g.kv.SetInstanceKV(ctx, kvKeyOfficialURL, strings.TrimSpace(*req.OfficialURL), nowMs); err != nil {
				g.mu.Unlock()
				return protocol.SetupActivateResponse{}, err
			}
		}
	}

	var ownerMember store.ChannelMemberRecord
	if ownerUserID != "" {
		ownerMember = store.ChannelMemberRecord{
			ChannelID:   channelID,
			UserID:      ownerUserID,
			Handle:      "owner",
			DisplayName: "Channel Owner",
			BaseRole:    protocol.BaseRoleOwner,
			JoinedAt:    nowMs,
			UpdatedAt:   nowMs,
		}
	}

	ch, err := g.channels.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:                 channelID,
			SingletonLock:      1,
			Name:               name,
			Description:        desc,
			DefaultChatStyle:   protocol.ChatStyleBubble,
			OwnerUserID:        ownerUserID,
			OfflineLicenseBlob: offlineBlob,
			QuotaTokenJWT:      quotaJWT,
			LastOfficialSyncAt: nowMs,
			CreatedAt:          nowMs,
			UpdatedAt:          nowMs,
		},
		OwnerMember:           ownerMember,
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	g.mu.Unlock()
	if err != nil {
		if errors.Is(err, store.ErrSingletonLocked) || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrDuplicate) {
			return protocol.SetupActivateResponse{}, ErrSingletonChannelLocked
		}
		return protocol.SetupActivateResponse{}, err
	}

	pol, err := g.EffectivePolicy(ctx)
	if err != nil {
		return protocol.SetupActivateResponse{}, err
	}
	return protocol.SetupActivateResponse{
		Channel: ch.ToDto(),
		Policy:  pol,
	}, nil
}

func (g *Gate) ImportOfflineLicense(ctx context.Context, policy protocol.LicensePolicy) (protocol.ImportLicenseResponse, error) {
	raw, err := json.Marshal(policy)
	if err != nil {
		return protocol.ImportLicenseResponse{}, ErrMalformedLicenseEnvelope
	}
	return g.ImportOfflineLicenseBytes(ctx, raw)
}

func (g *Gate) ImportOfflineLicenseBytes(ctx context.Context, rawJSON []byte) (protocol.ImportLicenseResponse, error) {
	nowMs, _ := g.observeClock(ctx, g.cfg.Clock())

	g.mu.Lock()
	ch, err := g.channels.GetSingletonChannel(ctx)
	if err != nil {
		g.mu.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ImportLicenseResponse{}, ErrNotActivated
		}
		return protocol.ImportLicenseResponse{}, err
	}

	if _, err := VerifyOfflineLicenseBytes(rawJSON, g.cfg.OfficialLicensePubkey, VerifyOpts{
		ExpectedChannelID:         ch.ID,
		ExpectedInstancePubkeyHex: g.instancePubkeyHex,
		NowMs:                     nowMs,
	}); err != nil {
		g.mu.Unlock()
		return protocol.ImportLicenseResponse{}, err
	}

	if err := g.channels.UpdateChannelLicenseState(ctx, ch.ID, ch.QuotaTokenJWT, string(rawJSON), ch.LastOfficialSyncAt, nowMs); err != nil {
		g.mu.Unlock()
		return protocol.ImportLicenseResponse{}, err
	}
	g.mu.Unlock()

	pol, err := g.EffectivePolicy(ctx)
	if err != nil {
		return protocol.ImportLicenseResponse{}, err
	}
	return protocol.ImportLicenseResponse{Policy: pol}, nil
}

func (g *Gate) HeartbeatSync(ctx context.Context) (protocol.EffectivePolicy, error) {
	ch, err := g.channels.GetSingletonChannel(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.EffectivePolicy{}, ErrNotActivated
		}
		return protocol.EffectivePolicy{}, err
	}

	officialURL := strings.TrimSpace(g.cfg.OfficialURL)
	var channelSecret string
	if g.kv != nil {
		if v, kvErr := g.kv.GetInstanceKV(ctx, kvKeyOfficialURL); kvErr == nil && strings.TrimSpace(v) != "" {
			officialURL = strings.TrimSpace(v)
		}
		if v, kvErr := g.kv.GetInstanceKV(ctx, kvKeyChannelSecret); kvErr == nil {
			channelSecret = strings.TrimSpace(v)
		}
	}
	if officialURL == "" || channelSecret == "" {
		return protocol.EffectivePolicy{}, ErrOfficialSyncUnavailable
	}

	curMembers, err := g.channels.CountChannelMembers(ctx, ch.ID)
	if err != nil {
		return protocol.EffectivePolicy{}, err
	}
	curWorkers, err := g.perms.CountWorkerDevices(ctx, ch.ID)
	if err != nil {
		return protocol.EffectivePolicy{}, err
	}

	jwt, err := g.fetchQuota(ctx, officialURL, channelSecret, ch.ID, curMembers, curWorkers)
	if err != nil {
		return protocol.EffectivePolicy{}, err
	}
	g.mu.Lock()
	latest, err := g.channels.GetSingletonChannel(ctx)
	if err == nil {
		now := g.cfg.Clock()
		err = g.channels.UpdateChannelLicenseState(ctx, ch.ID, jwt, latest.OfflineLicenseBlob, now, now)
	}
	g.mu.Unlock()
	if err != nil {
		return protocol.EffectivePolicy{}, err
	}
	return g.EffectivePolicy(ctx)
}

func (g *Gate) fetchQuota(ctx context.Context, officialURL, channelSecret, channelID string, curMembers, curWorkers int32) (string, error) {
	endpoint := strings.TrimRight(officialURL, "/") + "/api/v1/registry/channels/" + channelID + "/heartbeat"
	reqBody, err := json.Marshal(protocol.ChannelHeartbeatRequest{
		ChannelSecret:     &channelSecret,
		InstancePubkeyHex: g.instancePubkeyHex,
		InstanceVersion:   g.cfg.InstanceVersion,
		ReportedMembers:   curMembers,
		ReportedWorkers:   curWorkers,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TinadecDenv-Selfhost")
	req.Header.Set("X-Channel-Secret", channelSecret)

	resp, err := g.cfg.HTTPClient.Do(req)
	if err != nil {
		return "", newLicenseError(ErrOfficialHeartbeatFailed.HTTPStatus, ErrOfficialHeartbeatFailed.Code, "official heartbeat request failed", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", newLicenseError(ErrOfficialHeartbeatFailed.HTTPStatus, ErrOfficialHeartbeatFailed.Code, fmt.Sprintf("official heartbeat returned HTTP %d", resp.StatusCode), nil)
	}

	var hbResp protocol.ChannelHeartbeatResponse
	if err := json.Unmarshal(body, &hbResp); err != nil || strings.TrimSpace(hbResp.QuotaTokenJWT) == "" {
		return "", newLicenseError(ErrOfficialHeartbeatFailed.HTTPStatus, ErrOfficialHeartbeatFailed.Code, "invalid official heartbeat response", err)
	}

	nowMs, _ := g.observeClock(ctx, g.cfg.Clock())
	tok, err := VerifyQuotaToken(hbResp.QuotaTokenJWT, g.cfg.OfficialLicensePubkey, nowMs)
	if err != nil || tok.Sub != channelID || (tok.InstancePubkeyHex != "" && !strings.EqualFold(tok.InstancePubkeyHex, g.instancePubkeyHex)) {
		return "", newLicenseError(ErrOfficialHeartbeatFailed.HTTPStatus, ErrOfficialHeartbeatFailed.Code, "official returned invalid quota token", err)
	}
	if tok.IssuedAt > 0 {
		g.observeClockWithAuthoritative(ctx, g.cfg.Clock(), tok.IssuedAt)
	}
	return hbResp.QuotaTokenJWT, nil
}

// StartHeartbeatLoop runs a background 6-hour heartbeat ticker until ctx is cancelled.
func (g *Gate) StartHeartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(g.cfg.HeartbeatInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = g.HeartbeatSync(ctx)
			}
		}
	}()
}
