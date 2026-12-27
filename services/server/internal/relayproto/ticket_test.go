package relayproto

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTicketSignVerifyAndRejectInvalidCases(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 2: %v", err)
	}

	now := time.Unix(1798387200, 0)
	keys := map[string]ed25519.PublicKey{
		"rly_key_2026_01": pub,
		"rly_key_2026_02": pub2,
	}

	payload := TicketPayload{
		KeyID:       "rly_key_2026_01",
		TicketID:    "tkt_001",
		Purpose:     PurposeLink,
		UserID:      "usr_alice",
		Tier:        "free",
		NodeID:      "rly_us_cap_01",
		SrcDeviceID: "dev_mobile_1",
		DstDeviceID: "dev_office_1",
		SrcFP256:    strings.Repeat("a", 64),
		DstFP256:    strings.Repeat("b", 64),
		Proto:       ProtoTLSMTLS,
		Limits:      DefaultFreeLimits(),
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(60 * time.Second).Unix(),
	}

	token, err := SignTicket(priv, payload)
	if err != nil {
		t.Fatalf("SignTicket: %v", err)
	}

	verified, err := VerifyTicket(token, keys, now.Add(10*time.Second))
	if err != nil {
		t.Fatalf("VerifyTicket valid: %v", err)
	}
	if verified.UserID != "usr_alice" || verified.Limits.RateKbps != 2048 || verified.Limits.MaxConcurrentLinks != 3 {
		t.Fatalf("unexpected verified payload: %+v", verified)
	}

	// Missing ticket
	if _, err := VerifyTicket("", keys, now); !errors.Is(err, ErrMissingTicket) {
		t.Fatalf("expected ErrMissingTicket, got %v", err)
	}

	// Expired ticket beyond clock skew
	if _, err := VerifyTicket(token, keys, now.Add(3*time.Minute)); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("expected ErrTicketExpired, got %v", err)
	}

	// Tampered payload
	parts := strings.Split(token, ".")
	tamperedPayload := parts[0] + "." + parts[1][:len(parts[1])-2] + "AA." + parts[2]
	if _, err := VerifyTicket(tamperedPayload, keys, now); err == nil {
		t.Fatal("expected error for tampered payload")
	}

	// Tampered signature
	sigBytes := []byte(parts[2])
	if sigBytes[0] == 'A' {
		sigBytes[0] = 'B'
	} else {
		sigBytes[0] = 'A'
	}
	tamperedSig := parts[0] + "." + parts[1] + "." + string(sigBytes)
	if _, err := VerifyTicket(tamperedSig, keys, now); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature, got %v", err)
	}

	// Unknown kid
	if _, err := VerifyTicket(token, map[string]ed25519.PublicKey{"other": pub2}, now); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("expected ErrUnknownKeyID, got %v", err)
	}

	// ParsePubkeyMap supports kid:hex and wildcard hex
	parsed, err := ParsePubkeyMap("rly_key_2026_01:" + hex.EncodeToString(pub) + "," + hex.EncodeToString(pub2))
	if err != nil || len(parsed) != 2 {
		t.Fatalf("ParsePubkeyMap failed: %v %+v", err, parsed)
	}
}
