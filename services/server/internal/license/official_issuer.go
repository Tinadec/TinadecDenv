package license

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// IssueQuotaToken mints a SignedQuotaToken JWT and corresponding EffectivePolicy
// for denv-official channel registration and heartbeat responses.
func IssueQuotaToken(
	reg store.RegisteredChannelRecord,
	nowMs int64,
	issuerURL string,
	priv ed25519.PrivateKey,
	kid string,
) (string, protocol.EffectivePolicy, error) {
	graceDays := reg.GraceDays
	if graceDays <= 0 {
		graceDays = DefaultGraceDays
	}
	maxMembers := reg.MaxMembers
	if maxMembers <= 0 {
		maxMembers = DefaultFreeMaxMembers
	}
	maxWorkers := reg.MaxWorkerDevices
	if maxWorkers <= 0 {
		maxWorkers = DefaultFreeMaxWorkerDevices
	}
	planTier := reg.PlanTier
	if !planTier.Valid() {
		planTier = protocol.PlanTierFree
	}
	graceUntil := nowMs + int64(graceDays)*DayMillis
	if reg.LicenseExpiresAt != nil && *reg.LicenseExpiresAt > 0 {
		if *reg.LicenseExpiresAt <= nowMs {
			return "", protocol.EffectivePolicy{}, ErrLicenseExpired
		}
		graceUntil = min(graceUntil, *reg.LicenseExpiresAt)
	}
	expSec := graceUntil / 1000

	claims := protocol.SignedQuotaToken{
		Sub:               reg.ID,
		Iss:               issuerURL,
		InstancePubkeyHex: reg.InstancePubkeyHex,
		PlanTier:          planTier,
		MaxMembers:        maxMembers,
		MaxWorkerDevices:  maxWorkers,
		RelayEnabled:      reg.RelayEnabled,
		AllowLocalAuth:    reg.AllowLocalAuth,
		GraceDays:         graceDays,
		IssuedAt:          nowMs,
		GraceUntil:        graceUntil,
		Exp:               expSec,
	}
	jwtStr, err := SignQuotaToken(claims, priv, kid)
	if err != nil {
		return "", protocol.EffectivePolicy{}, err
	}

	gu := graceUntil
	policy := protocol.EffectivePolicy{
		ChannelID:        reg.ID,
		State:            protocol.LicenseStateActive,
		Source:           protocol.LicenseSourceOfficialQuotaToken,
		PlanTier:         planTier,
		SingletonLock:    reg.HostMode == protocol.HostModeSelfhost,
		MaxMembers:       maxMembers,
		MaxWorkerDevices: maxWorkers,
		CurrentMembers:   reg.ReportedMembers,
		CurrentWorkers:   reg.ReportedWorkers,
		RelayEnabled:     reg.RelayEnabled,
		AllowLocalAuth:   reg.AllowLocalAuth,
		GraceUntil:       &gu,
		ExpiresAt:        reg.LicenseExpiresAt,
	}
	return jwtStr, policy, nil
}

// IssueOfflineLicenseFile mints a signed .denv-license LicensePolicy for an entitled
// (non-free) registered channel bound to instancePubkeyHex.
func IssueOfflineLicenseFile(
	reg store.RegisteredChannelRecord,
	instancePubkeyHex string,
	nowMs int64,
	priv ed25519.PrivateKey,
	kid string,
) (protocol.LicensePolicy, error) {
	if reg.PlanTier == "" || reg.PlanTier == protocol.PlanTierFree {
		return protocol.LicensePolicy{}, ErrLicenseNotEntitled
	}
	pubHex := strings.ToLower(strings.TrimSpace(instancePubkeyHex))
	if pubHex != "" && reg.InstancePubkeyHex != "" && !strings.EqualFold(pubHex, reg.InstancePubkeyHex) {
		return protocol.LicensePolicy{}, ErrLicenseBindingMismatch
	}
	if reg.LicenseExpiresAt != nil && *reg.LicenseExpiresAt > 0 && *reg.LicenseExpiresAt <= nowMs {
		return protocol.LicensePolicy{}, ErrLicenseExpired
	}
	if pubHex == "" {
		pubHex = strings.ToLower(strings.TrimSpace(reg.InstancePubkeyHex))
	}
	if b, err := hex.DecodeString(pubHex); err != nil || len(b) != ed25519.PublicKeySize {
		return protocol.LicensePolicy{}, newLicenseError(ErrValidation.HTTPStatus, ErrValidation.Code, "valid 64-char instance_pubkey_hex is required", nil)
	}

	graceDays := reg.GraceDays
	if graceDays <= 0 {
		graceDays = 30
	}
	maxMembers := reg.MaxMembers
	if maxMembers <= 0 {
		maxMembers = DefaultFreeMaxMembers
	}
	maxWorkers := reg.MaxWorkerDevices
	if maxWorkers <= 0 {
		maxWorkers = DefaultFreeMaxWorkerDevices
	}
	var expiresAt int64
	if reg.LicenseExpiresAt != nil {
		expiresAt = *reg.LicenseExpiresAt
	}

	payload := protocol.LicensePayload{
		ChannelID:         reg.ID,
		InstancePubkeyHex: pubHex,
		PlanTier:          reg.PlanTier,
		MaxMembers:        maxMembers,
		MaxWorkerDevices:  maxWorkers,
		RelayEnabled:      reg.RelayEnabled,
		AllowLocalAuth:    reg.AllowLocalAuth,
		GraceDays:         graceDays,
		IssuedAt:          nowMs,
		ExpiresAt:         &expiresAt,
	}
	return SignLicensePayload(payload, priv, kid)
}
