package relayproto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	TicketVersionPrefix = "v2."

	PurposeInbox = "inbox"
	PurposeLink  = "link"

	ProtoTLSMTLS  = "tls_mtls"
	ProtoE2EEWeb1 = "e2ee_web_v1"

	DefaultClockSkewTolerance = 60 * time.Second
)

var (
	ErrMissingTicket      = errors.New("relayproto: missing ticket")
	ErrMalformedTicket    = errors.New("relayproto: malformed ticket")
	ErrUnknownKeyID       = errors.New("relayproto: unknown signing key id")
	ErrInvalidSignature   = errors.New("relayproto: invalid ed25519 signature")
	ErrTicketExpired      = errors.New("relayproto: ticket expired")
	ErrTicketNotYetValid  = errors.New("relayproto: ticket issued in the future")
	ErrInvalidTicketField = errors.New("relayproto: invalid ticket claim")
)

// TicketLimits encodes stateless enforcement parameters signed by the control plane.
type TicketLimits struct {
	RateKbps           int `json:"rate_kbps"`
	BurstKB            int `json:"burst_kb"`
	MaxConcurrentLinks int `json:"max_concurrent_links"`
	MaxFrameBytes      int `json:"max_frame_bytes"`
	IdleTimeoutSec     int `json:"idle_timeout_sec"`
	MaxSessionSec      int `json:"max_session_sec"`
}

// TicketPayload is the canonical signed payload for stateless denv-relayd v2 auth.
type TicketPayload struct {
	KeyID       string       `json:"kid"`
	TicketID    string       `json:"tid"`
	Purpose     string       `json:"purpose"` // inbox | link
	UserID      string       `json:"user_id"`
	Tier        string       `json:"tier,omitempty"`
	NodeID      string       `json:"node_id"`
	SrcDeviceID string       `json:"src_device_id,omitempty"`
	DstDeviceID string       `json:"dst_device_id,omitempty"`
	SrcFP256    string       `json:"src_fp256,omitempty"`
	DstFP256    string       `json:"dst_fp256,omitempty"`
	Proto       string       `json:"proto,omitempty"` // tls_mtls | e2ee_web_v1
	Limits      TicketLimits `json:"limits"`
	IssuedAt    int64        `json:"iat"` // Unix seconds
	ExpiresAt   int64        `json:"exp"` // Unix seconds
}

// Validate checks structural invariants of TicketPayload.
func (p TicketPayload) Validate() error {
	if strings.TrimSpace(p.KeyID) == "" {
		return fmt.Errorf("%w: kid required", ErrInvalidTicketField)
	}
	if strings.TrimSpace(p.TicketID) == "" {
		return fmt.Errorf("%w: tid required", ErrInvalidTicketField)
	}
	if p.Purpose != PurposeInbox && p.Purpose != PurposeLink {
		return fmt.Errorf("%w: invalid purpose %q", ErrInvalidTicketField, p.Purpose)
	}
	if strings.TrimSpace(p.UserID) == "" {
		return fmt.Errorf("%w: user_id required", ErrInvalidTicketField)
	}
	if strings.TrimSpace(p.NodeID) == "" {
		return fmt.Errorf("%w: node_id required", ErrInvalidTicketField)
	}
	if p.Purpose == PurposeInbox && strings.TrimSpace(p.DstDeviceID) == "" {
		return fmt.Errorf("%w: dst_device_id required for inbox ticket", ErrInvalidTicketField)
	}
	if p.Purpose == PurposeLink {
		if strings.TrimSpace(p.SrcDeviceID) == "" || strings.TrimSpace(p.DstDeviceID) == "" {
			return fmt.Errorf("%w: src_device_id and dst_device_id required for link ticket", ErrInvalidTicketField)
		}
		if p.Proto != "" && p.Proto != ProtoTLSMTLS && p.Proto != ProtoE2EEWeb1 {
			return fmt.Errorf("%w: unsupported proto %q", ErrInvalidTicketField, p.Proto)
		}
	}
	if p.IssuedAt <= 0 || p.ExpiresAt <= p.IssuedAt {
		return fmt.Errorf("%w: invalid iat/exp window", ErrInvalidTicketField)
	}
	if p.Limits.RateKbps < 0 || p.Limits.BurstKB < 0 || p.Limits.MaxConcurrentLinks < 0 ||
		p.Limits.MaxFrameBytes < 0 || p.Limits.IdleTimeoutSec < 0 || p.Limits.MaxSessionSec < 0 {
		return fmt.Errorf("%w: limits cannot be negative", ErrInvalidTicketField)
	}
	return nil
}

// SignTicket serializes and signs p with priv, producing "v2.<b64url(payload)>.<b64url(sig)>".
func SignTicket(priv ed25519.PrivateKey, p TicketPayload) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("relayproto: invalid ed25519 private key length")
	}
	if p.Proto == "" && p.Purpose == PurposeLink {
		p.Proto = ProtoTLSMTLS
	}
	if err := p.Validate(); err != nil {
		return "", err
	}
	rawJSON, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(rawJSON)
	signingInput := TicketVersionPrefix + payloadB64
	sig := ed25519.Sign(priv, []byte(signingInput))
	sigB64 := base64.RawURLEncoding.EncodeToString(sig)
	return signingInput + "." + sigB64, nil
}

// VerifyTicket validates the format, Ed25519 signature, expiration, and claims of a v2 ticket.
func VerifyTicket(token string, pubkeys map[string]ed25519.PublicKey, now time.Time) (TicketPayload, error) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return TicketPayload{}, ErrMissingTicket
	}
	if !strings.HasPrefix(trimmed, TicketVersionPrefix) {
		return TicketPayload{}, ErrMalformedTicket
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) != 3 || parts[0] != "v2" || parts[1] == "" || parts[2] == "" {
		return TicketPayload{}, ErrMalformedTicket
	}

	rawJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return TicketPayload{}, fmt.Errorf("%w: payload decode failed", ErrMalformedTicket)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != ed25519.SignatureSize {
		return TicketPayload{}, fmt.Errorf("%w: signature decode failed", ErrMalformedTicket)
	}

	var payload TicketPayload
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		return TicketPayload{}, fmt.Errorf("%w: payload json failed", ErrMalformedTicket)
	}
	if err := payload.Validate(); err != nil {
		return TicketPayload{}, err
	}

	pub, ok := pubkeys[payload.KeyID]
	if !ok {
		if fallback, hasWildcard := pubkeys["*"]; hasWildcard {
			pub = fallback
		} else {
			return TicketPayload{}, ErrUnknownKeyID
		}
	}
	if len(pub) != ed25519.PublicKeySize {
		return TicketPayload{}, ErrUnknownKeyID
	}

	signingInput := TicketVersionPrefix + parts[1]
	if !ed25519.Verify(pub, []byte(signingInput), sig) {
		return TicketPayload{}, ErrInvalidSignature
	}

	if now.IsZero() {
		now = time.Now()
	}
	nowSec := now.Unix()
	skewSec := int64(DefaultClockSkewTolerance.Seconds())
	if nowSec > payload.ExpiresAt+skewSec {
		return TicketPayload{}, ErrTicketExpired
	}
	if payload.IssuedAt > nowSec+skewSec {
		return TicketPayload{}, ErrTicketNotYetValid
	}
	return payload, nil
}

// ParsePubkeyMap parses comma-separated "kid:hex64" or bare "hex64" entries.
func ParsePubkeyMap(raw string) (map[string]ed25519.PublicKey, error) {
	out := make(map[string]ed25519.PublicKey)
	for _, entry := range strings.Split(raw, ",") {
		item := strings.TrimSpace(entry)
		if item == "" {
			continue
		}
		kid := "*"
		hexStr := item
		if idx := strings.IndexByte(item, ':'); idx > 0 {
			kid = strings.TrimSpace(item[:idx])
			hexStr = strings.TrimSpace(item[idx+1:])
		}
		b, err := hex.DecodeString(hexStr)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("relayproto: invalid ed25519 pubkey for kid %q", kid)
		}
		out[kid] = ed25519.PublicKey(b)
	}
	if len(out) == 0 {
		return nil, errors.New("relayproto: at least one verification pubkey is required")
	}
	return out, nil
}

// DefaultFreeLimits returns the canonical free-tier rate-limited (unlimited monthly bytes) policy.
func DefaultFreeLimits() TicketLimits {
	return TicketLimits{
		RateKbps:           2048,
		BurstKB:            512,
		MaxConcurrentLinks: 3,
		MaxFrameBytes:      4 * 1024 * 1024,
		IdleTimeoutSec:     90,
		MaxSessionSec:      4 * 3600,
	}
}

// DefaultProLimits returns higher throughput and concurrency limits for paid / owned nodes.
func DefaultProLimits() TicketLimits {
	return TicketLimits{
		RateKbps:           20480,
		BurstKB:            2048,
		MaxConcurrentLinks: 16,
		MaxFrameBytes:      32 * 1024 * 1024,
		IdleTimeoutSec:     180,
		MaxSessionSec:      12 * 3600,
	}
}
