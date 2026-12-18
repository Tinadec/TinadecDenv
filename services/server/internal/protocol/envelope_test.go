package protocol

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestCanonicalJSONParity(t *testing.T) {
	// 1. LicensePayload without ExpiresAt (nil -> omitted)
	pNil := LicensePayload{
		ChannelID:         "chn_01test",
		InstancePubkeyHex: "abcdef",
		PlanTier:          PlanTierProExpanded,
		MaxMembers:        50,
		MaxWorkerDevices:  10,
		RelayEnabled:      true,
		AllowLocalAuth:    false,
		GraceDays:         30,
		IssuedAt:          1795762800000,
	}
	gotNil, err := CanonicalJSON(pNil)
	if err != nil {
		t.Fatalf("CanonicalJSON(pNil) failed: %v", err)
	}
	wantNil := `{"allow_local_auth":false,"channel_id":"chn_01test","grace_days":30,"instance_pubkey_hex":"abcdef","issued_at":1795762800000,"max_members":50,"max_worker_devices":10,"plan_tier":"pro_expanded","relay_enabled":true}`
	if string(gotNil) != wantNil {
		t.Fatalf("CanonicalJSON(nil expires_at) mismatch:\ngot:  %s\nwant: %s", gotNil, wantNil)
	}

	// 2. LicensePayload with ExpiresAt set (large int64 epoch ms must NOT turn into scientific notation)
	exp := int64(1827298800000)
	pSet := pNil
	pSet.ExpiresAt = &exp
	gotSet, err := CanonicalJSON(pSet)
	if err != nil {
		t.Fatalf("CanonicalJSON(pSet) failed: %v", err)
	}
	wantSet := `{"allow_local_auth":false,"channel_id":"chn_01test","expires_at":1827298800000,"grace_days":30,"instance_pubkey_hex":"abcdef","issued_at":1795762800000,"max_members":50,"max_worker_devices":10,"plan_tier":"pro_expanded","relay_enabled":true}`
	if string(gotSet) != wantSet {
		t.Fatalf("CanonicalJSON(set expires_at) mismatch:\ngot:  %s\nwant: %s", gotSet, wantSet)
	}

	// 3. Unescaped HTML (<, >, &), nested maps/arrays, json.RawMessage, and Ed25519 signature verification
	nested := map[string]any{
		"z_html": "a<b&c>d",
		"a_arr": []any{
			map[string]any{"b": 2, "a": 1},
			nil,
			true,
		},
		"m_raw": json.RawMessage(`{"z": "last", "a": "first"}`),
	}
	gotNested, err := CanonicalJSON(nested)
	if err != nil {
		t.Fatalf("CanonicalJSON(nested) failed: %v", err)
	}
	wantNested := `{"a_arr":[{"a":1,"b":2},null,true],"m_raw":{"a":"first","z":"last"},"z_html":"a<b&c>d"}`
	if string(gotNested) != wantNested {
		t.Fatalf("CanonicalJSON(nested) mismatch:\ngot:  %s\nwant: %s", gotNested, wantNested)
	}

	// 4. Sign & verify canonical JSON using Ed25519 (matching ed25519.ts signLicenseFile)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey failed: %v", err)
	}
	sig := ed25519.Sign(priv, gotSet)
	sigB64 := base64.StdEncoding.EncodeToString(sig)
	decodedSig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || !ed25519.Verify(pub, gotSet, decodedSig) {
		t.Fatalf("Ed25519 canonical JSON verification failed")
	}
}

func TestNewIDUUIDv7AllPrefixesAndMonotonicity(t *testing.T) {
	prefixes := []string{
		IdPrefixUser, IdPrefixSession, IdPrefixDMConversation, IdPrefixDMMessage,
		IdPrefixChannel, IdPrefixRoleTag, IdPrefixWorkerDevice, IdPrefixAgentProfile,
		IdPrefixPermissionGrant, IdPrefixConversation, IdPrefixMessage, IdPrefixMilestone,
		IdPrefixWorkItem, IdPrefixWorkDependency, IdPrefixSCMConnection, IdPrefixSCMWorkLink,
		IdPrefixTaskExecution, IdPrefixApprovalRequest, IdPrefixAttachment, IdPrefixConnectorBinding,
		IdPrefixInvite, IdPrefixRequest, IdPrefixLease, IdPrefixRTCRoom,
	}

	suffixPattern := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	nowMs := time.Now().UnixMilli()

	for _, p := range prefixes {
		id := NewID(p)
		if !strings.HasPrefix(id, p) {
			t.Fatalf("id %q does not start with %q", id, p)
		}
		suffix := strings.TrimPrefix(id, p)
		if !suffixPattern.MatchString(suffix) {
			t.Fatalf("id %q suffix %q is not RFC 9562 UUIDv7", id, suffix)
		}
	}

	const count = 10000
	seen := make(map[string]struct{}, count)
	prev := ""
	for i := 0; i < count; i++ {
		id := NewID(IdPrefixMessage)
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate ID generated at %d: %s", i, id)
		}
		seen[id] = struct{}{}
		if prev != "" && !(prev < id) {
			t.Fatalf("IDs not strictly monotonic at %d: prev=%s curr=%s", i, prev, id)
		}
		prev = id
	}
	_ = nowMs
}
