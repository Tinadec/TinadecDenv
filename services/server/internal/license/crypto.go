package license

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// DefaultOfficialLicensePubkeyHex is the built-in Ed25519 public key used by denv-selfhost
// to verify Official .denv-license files and SignedQuotaTokens when no override env var is set.
// Override in dev/test builds with DENV_LICENSE_PUBKEY_HEX or DENV_LICENSE_PUBKEY_PEM.
const DefaultOfficialLicensePubkeyHex = "f5a48b8e01f21ccdcbd7692cc795b7e57dfa887be735b7364f7f0e7edc95b4e6"

// ProductionBuild is set to "true" at compile time via -ldflags in release builds.
// When true, environment-variable or runtime overrides of the pinned Official Ed25519
// license public key are strictly forbidden.
var ProductionBuild = "false"

// PinnedOfficialLicensePubkeyHex is the compile-time pinned Official Ed25519 public key (64-char hex).
// Release builds inject the official key via -ldflags "-X tinadec.dev/denv/server/internal/license.PinnedOfficialLicensePubkeyHex=<hex>".
var PinnedOfficialLicensePubkeyHex = DefaultOfficialLicensePubkeyHex

const kvKeyInstanceKeypair = "selfhost_instance_ed25519"

type persistedInstanceKeypair struct {
	SeedHex   string `json:"seed_hex"`
	PubkeyHex string `json:"pubkey_hex"`
}

// IsProductionBuild reports whether this binary was built with compile-time ProductionBuild="true".
func IsProductionBuild() bool {
	v := strings.TrimSpace(ProductionBuild)
	return strings.EqualFold(v, "true") || v == "1"
}

// PinnedOfficialLicensePublicKey returns the compile-time pinned Official Ed25519 public key.
func PinnedOfficialLicensePublicKey() (ed25519.PublicKey, error) {
	return ParseEd25519PublicKeyHexOrPEM(PinnedOfficialLicensePubkeyHex)
}

// OfficialLicensePublicKeyFromEnv resolves the Official Ed25519 license public key.
// In production builds (ProductionBuild="true"), env-var overrides (DENV_LICENSE_PUBKEY_PEM /
// DENV_LICENSE_PUBKEY_HEX) are strictly forbidden and return ErrPubkeyOverrideForbidden.
// In non-production dev/test builds, env-var overrides remain permitted for local testing.
func OfficialLicensePublicKeyFromEnv() (ed25519.PublicKey, error) {
	pemStr := strings.TrimSpace(os.Getenv("DENV_LICENSE_PUBKEY_PEM"))
	hexStr := strings.TrimSpace(os.Getenv("DENV_LICENSE_PUBKEY_HEX"))
	if IsProductionBuild() {
		if pemStr != "" || hexStr != "" {
			return nil, ErrPubkeyOverrideForbidden
		}
		return PinnedOfficialLicensePublicKey()
	}
	if pemStr != "" {
		return ParseEd25519PublicKeyHexOrPEM(pemStr)
	}
	if hexStr != "" {
		return ParseEd25519PublicKeyHexOrPEM(hexStr)
	}
	return PinnedOfficialLicensePublicKey()
}

// ParseEd25519PublicKeyHexOrPEM parses a 64-char hex raw Ed25519 public key or SPKI PEM.
func ParseEd25519PublicKeyHexOrPEM(raw string) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("license: empty Ed25519 public key")
	}
	if strings.Contains(trimmed, "BEGIN") {
		block, _ := pem.Decode([]byte(trimmed))
		if block == nil {
			return nil, errors.New("license: invalid Ed25519 public key PEM")
		}
		pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("license: parse PKIX public key: %w", err)
		}
		pub, ok := pubAny.(ed25519.PublicKey)
		if !ok || len(pub) != ed25519.PublicKeySize {
			return nil, errors.New("license: PEM public key is not Ed25519")
		}
		return pub, nil
	}
	b, err := hex.DecodeString(trimmed)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("license: invalid 32-byte Ed25519 public key hex")
	}
	return ed25519.PublicKey(b), nil
}

// ParseEd25519PrivateKeyPEM parses a PKCS8 Ed25519 private key PEM.
func ParseEd25519PrivateKeyPEM(pemStr string) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(pemStr)))
	if block == nil {
		return nil, errors.New("license: invalid private key PEM")
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("license: parse PKCS8 private key: %w", err)
	}
	priv, ok := keyAny.(ed25519.PrivateKey)
	if !ok || len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("license: private key is not Ed25519")
	}
	return priv, nil
}

// LoadOrCreateInstanceKeypair loads or creates the persistent Ed25519 instance identity keypair
// in InstanceStateStore, returning (pub, priv, 64-char hex, err).
func LoadOrCreateInstanceKeypair(ctx context.Context, kv store.InstanceStateStore, nowMs int64) (ed25519.PublicKey, ed25519.PrivateKey, string, error) {
	if kv != nil {
		raw, err := kv.GetInstanceKV(ctx, kvKeyInstanceKeypair)
		if err == nil && strings.TrimSpace(raw) != "" {
			var p persistedInstanceKeypair
			if jErr := json.Unmarshal([]byte(raw), &p); jErr == nil && p.SeedHex != "" {
				seed, hErr := hex.DecodeString(p.SeedHex)
				if hErr == nil && len(seed) == ed25519.SeedSize {
					priv := ed25519.NewKeyFromSeed(seed)
					pub := priv.Public().(ed25519.PublicKey)
					return pub, priv, hex.EncodeToString(pub), nil
				}
			}
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, "", err
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, "", fmt.Errorf("license: generate instance keypair: %w", err)
	}
	pubHex := hex.EncodeToString(pub)
	if kv != nil {
		blob, err := json.Marshal(persistedInstanceKeypair{
			SeedHex:   hex.EncodeToString(priv.Seed()),
			PubkeyHex: pubHex,
		})
		if err != nil {
			return nil, nil, "", err
		}
		if err := kv.SetInstanceKV(ctx, kvKeyInstanceKeypair, string(blob), nowMs); err != nil {
			return nil, nil, "", err
		}
	}
	return pub, priv, pubHex, nil
}

// SignLicensePayload canonicalizes payload via protocol.CanonicalJSON and signs it with Ed25519,
// producing a LicensePolicy envelope with standard Base64 signature_b64.
func SignLicensePayload(payload protocol.LicensePayload, priv ed25519.PrivateKey, keyID string) (protocol.LicensePolicy, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return protocol.LicensePolicy{}, errors.New("license: invalid Ed25519 private key")
	}
	if payload.ExpiresAt == nil {
		zero := int64(0)
		payload.ExpiresAt = &zero
	}
	canonical, err := protocol.CanonicalJSON(payload)
	if err != nil {
		return protocol.LicensePolicy{}, fmt.Errorf("license: canonicalize payload: %w", err)
	}
	sig := ed25519.Sign(priv, canonical)
	var kidPtr *string
	if keyID != "" {
		k := keyID
		kidPtr = &k
	}
	return protocol.LicensePolicy{
		Payload:      payload,
		SignatureB64: base64.StdEncoding.EncodeToString(sig),
		KeyID:        kidPtr,
	}, nil
}

// VerifyOpts specifies binding and time constraints for verifying a .denv-license policy.
type VerifyOpts struct {
	ExpectedChannelID         string
	ExpectedInstancePubkeyHex string
	NowMs                     int64
}

// VerifyOfflineLicense verifies an in-memory protocol.LicensePolicy.
func VerifyOfflineLicense(policy protocol.LicensePolicy, pub ed25519.PublicKey, opts VerifyOpts) error {
	if policy.Payload.ChannelID == "" || policy.Payload.InstancePubkeyHex == "" ||
		policy.Payload.ExpiresAt == nil || policy.SignatureB64 == "" {
		return ErrMalformedLicenseEnvelope
	}
	canonical, err := protocol.CanonicalJSON(policy.Payload)
	if err != nil {
		return ErrMalformedLicenseEnvelope
	}
	return verifyCanonicalLicense(canonical, policy.SignatureB64, policy.Payload, pub, opts)
}

type rawLicenseEnvelope struct {
	Payload      json.RawMessage `json:"payload"`
	SignatureB64 *string         `json:"signature_b64"`
	KeyID        *string         `json:"key_id,omitempty"`
}

// VerifyOfflineLicenseBytes verifies raw .denv-license JSON bytes by canonicalizing
// the raw payload JSON directly (matching e2e-tests/src/helpers/ed25519.ts) and explicitly
// rejecting missing/null expires_at as malformed_license_envelope.
func VerifyOfflineLicenseBytes(raw []byte, pub ed25519.PublicKey, opts VerifyOpts) (protocol.LicensePolicy, error) {
	var env rawLicenseEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}
	if len(env.Payload) == 0 || env.SignatureB64 == nil || *env.SignatureB64 == "" {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}

	dec := json.NewDecoder(bytes.NewReader(env.Payload))
	dec.UseNumber()
	var payloadMap map[string]any
	if err := dec.Decode(&payloadMap); err != nil || payloadMap == nil {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}

	chStr, ok := payloadMap["channel_id"].(string)
	if !ok || chStr == "" {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}
	pubStr, ok := payloadMap["instance_pubkey_hex"].(string)
	if !ok || pubStr == "" {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}
	expNum, ok := payloadMap["expires_at"].(json.Number)
	if !ok {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}
	if _, err := expNum.Int64(); err != nil {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}

	canonical, err := protocol.CanonicalJSON(env.Payload)
	if err != nil {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}

	var payload protocol.LicensePayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return protocol.LicensePolicy{}, ErrMalformedLicenseEnvelope
	}

	if err := verifyCanonicalLicense(canonical, *env.SignatureB64, payload, pub, opts); err != nil {
		return protocol.LicensePolicy{}, err
	}

	return protocol.LicensePolicy{
		Payload:      payload,
		SignatureB64: *env.SignatureB64,
		KeyID:        env.KeyID,
	}, nil
}

func verifyCanonicalLicense(
	canonical []byte,
	sigB64 string,
	payload protocol.LicensePayload,
	pub ed25519.PublicKey,
	opts VerifyOpts,
) error {
	if len(pub) != ed25519.PublicKeySize {
		return ErrInvalidLicenseSignature
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return ErrInvalidLicenseSignature
	}
	if !ed25519.Verify(pub, canonical, sigBytes) {
		return ErrInvalidLicenseSignature
	}
	// Commercial rule: pure offline .denv-license is strictly restricted to non-Free paid/Enterprise tiers.
	if !payload.PlanTier.Valid() || payload.PlanTier == protocol.PlanTierFree {
		return ErrLicenseNotEntitled
	}
	if opts.ExpectedChannelID != "" && payload.ChannelID != opts.ExpectedChannelID {
		return ErrLicenseBindingMismatch
	}
	if opts.ExpectedInstancePubkeyHex != "" && !strings.EqualFold(payload.InstancePubkeyHex, opts.ExpectedInstancePubkeyHex) {
		return ErrLicenseBindingMismatch
	}
	if payload.ExpiresAt != nil && *payload.ExpiresAt > 0 && opts.NowMs > *payload.ExpiresAt {
		return ErrLicenseExpired
	}
	return nil
}

type quotaJWTHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ,omitempty"`
	Kid string `json:"kid,omitempty"`
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

// SignQuotaToken signs a SignedQuotaToken JWT using EdDSA (Ed25519) + base64url no-pad.
func SignQuotaToken(claims protocol.SignedQuotaToken, priv ed25519.PrivateKey, kid string) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("license: invalid Ed25519 private key")
	}
	if kid == "" {
		sum := sha256.Sum256(priv.Public().(ed25519.PublicKey))
		kid = "lic_" + hex.EncodeToString(sum[:6])
	}
	hdrBytes, err := marshalNoEscape(quotaJWTHeader{Alg: "EdDSA", Typ: "JWT", Kid: kid})
	if err != nil {
		return "", err
	}
	claimBytes, err := marshalNoEscape(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." +
		base64.RawURLEncoding.EncodeToString(claimBytes)
	sig := ed25519.Sign(priv, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyQuotaTokenSignature verifies the Ed25519 signature of a SignedQuotaToken JWT
// without enforcing exp, allowing Gate to inspect GraceUntil for grace vs readonly_expired.
func VerifyQuotaTokenSignature(jwtStr string, pub ed25519.PublicKey) (protocol.SignedQuotaToken, error) {
	parts := strings.Split(jwtStr, ".")
	if len(parts) != 3 {
		return protocol.SignedQuotaToken{}, ErrInvalidLicenseSignature
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return protocol.SignedQuotaToken{}, ErrInvalidLicenseSignature
	}
	var hdr quotaJWTHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "EdDSA" {
		return protocol.SignedQuotaToken{}, ErrInvalidLicenseSignature
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != ed25519.SignatureSize || len(pub) != ed25519.PublicKeySize {
		return protocol.SignedQuotaToken{}, ErrInvalidLicenseSignature
	}
	if !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sigBytes) {
		return protocol.SignedQuotaToken{}, ErrInvalidLicenseSignature
	}
	claimBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return protocol.SignedQuotaToken{}, ErrMalformedLicenseEnvelope
	}
	var claims protocol.SignedQuotaToken
	if err := json.Unmarshal(claimBytes, &claims); err != nil {
		return protocol.SignedQuotaToken{}, ErrMalformedLicenseEnvelope
	}
	return claims, nil
}

// VerifyQuotaToken verifies signature AND checks exp against nowMs/1000.
func VerifyQuotaToken(jwtStr string, pub ed25519.PublicKey, nowMs int64) (protocol.SignedQuotaToken, error) {
	claims, err := VerifyQuotaTokenSignature(jwtStr, pub)
	if err != nil {
		return protocol.SignedQuotaToken{}, err
	}
	nowSec := nowMs / 1000
	if claims.Exp > 0 && nowSec > claims.Exp {
		return protocol.SignedQuotaToken{}, ErrLicenseExpired
	}
	return claims, nil
}
