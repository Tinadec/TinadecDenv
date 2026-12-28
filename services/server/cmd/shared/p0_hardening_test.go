package shared_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/protocol"
)

func TestP0HardeningSecuritySanctionsAuditOwnershipAndInvites(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "p0.db")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, st, ts := buildFreshSelfhost(t, dbPath, tmp, pub)
	defer ts.Close()
	defer st.Close()

	// Initialize channel with owner
	code, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name":     "P0 Lab",
		"description":        "Security checks",
		"admin_handle":       "owner",
		"admin_email":        "owner@p0.local",
		"admin_password":     "Password123!",
		"admin_display_name": "Owner",
	})
	if code != http.StatusCreated {
		t.Fatalf("setup/init failed: %d %s", code, string(body))
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	if err := json.Unmarshal(body, &initResp); err != nil {
		t.Fatal(err)
	}
	ownerTok := initResp.AccessToken
	chID := initResp.Channel.ID
	ownerID := initResp.User.ID

	// Create admin, member, and guest accounts
	createUser := func(handle, role string) (id string, tok string) {
		c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", ownerTok, nil, map[string]any{
			"handle":       handle,
			"email":        handle + "@p0.local",
			"password":     "Password123!",
			"display_name": handle,
			"base_role":    role,
		})
		if c != http.StatusCreated {
			t.Fatalf("create %s failed: %d %s", handle, c, string(b))
		}
		var u struct {
			UserID string `json:"user_id"`
		}
		_ = json.Unmarshal(b, &u)
		lc, lb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", map[string]string{
			"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/120.0.0.0",
		}, map[string]any{
			"identifier":  handle,
			"password":    "Password123!",
			"device_name": "TinadecDenv Web",
		})
		if lc != http.StatusOK {
			t.Fatalf("login %s failed: %d %s", handle, lc, string(lb))
		}
		var lr struct {
			AccessToken string `json:"access_token"`
		}
		_ = json.Unmarshal(lb, &lr)
		return u.UserID, lr.AccessToken
	}

	adminID, adminTok := createUser("admin1", "admin")
	memberID, memberTok := createUser("alice", "member")
	_, guestTok := createUser("bobguest", "guest")

	// 1. UA device name replaces generic "TinadecDenv Web"
	sc, sb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/auth/me/sessions", memberTok, nil, nil)
	if sc != http.StatusOK || !strings.Contains(string(sb), "Windows · Chrome") {
		t.Fatalf("expected detected device name Windows · Chrome, got %d %s", sc, string(sb))
	}

	// 2. Non-owner admin CANNOT escalate self or member to owner
	ec, eb, _ := doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/admin/members/"+adminID, adminTok, nil, map[string]any{
		"base_role": "owner",
	})
	if ec != http.StatusForbidden || !strings.Contains(string(eb), "only_owner_can_grant_owner") {
		t.Fatalf("expected 403 only_owner_can_grant_owner, got %d %s", ec, string(eb))
	}

	// 3. GET /api/v1/invites blocks guests and hides other members' invites/redemptions
	ic, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites", ownerTok, nil, map[string]any{
		"space_id":     chID,
		"default_role": "member",
		"label":        "owner-secret-invite",
	})
	if ic != http.StatusCreated {
		t.Fatalf("owner create invite failed: %d", ic)
	}
	gc, _, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/invites", guestTok, nil, nil)
	if gc != http.StatusForbidden {
		t.Fatalf("expected guest GET /invites 403, got %d", gc)
	}
	mc, mb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/invites", memberTok, nil, nil)
	if mc != http.StatusOK || strings.Contains(string(mb), "owner-secret-invite") {
		t.Fatalf("member should not see owner invite, got %d %s", mc, string(mb))
	}

	// 4. IM sanctions (mute / ban / slowmode) & resource policy (is_locked / @everyone) actually enforce
	cc, cb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", ownerTok, nil, map[string]any{
		"kind":       "group",
		"title":      "Policy Test",
		"visibility": "members",
		"user_ids":   []string{memberID},
	})
	if cc != http.StatusCreated {
		t.Fatalf("create conv failed: %d %s", cc, string(cb))
	}
	var conv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cb, &conv)

	// Mute member in conv -> send blocked
	sc, sb, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/permissions/sanctions", ownerTok, nil, map[string]any{
		"user_id":    memberID,
		"scope_kind": "conversation",
		"scope_id":   conv.ID,
		"kind":       "mute",
		"reason":     "spam test",
	})
	if sc != http.StatusCreated {
		t.Fatalf("create mute sanction failed: %d %s", sc, string(sb))
	}
	var snc struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(sb, &snc)
	msgC, msgB, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/messages", memberTok, nil, map[string]any{
		"client_msg_id": "cmsg_muted_1",
		"body_text":     "should be muted",
	})
	if msgC != http.StatusForbidden || !strings.Contains(string(msgB), "member_sanctioned_mute") {
		t.Fatalf("expected mute 403, got %d %s", msgC, string(msgB))
	}
	// Revoke mute -> send allowed
	_, _, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/permissions/sanctions/"+snc.ID, ownerTok, nil, nil)
	// Ban -> read blocked
	sc, sb, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/permissions/sanctions", ownerTok, nil, map[string]any{
		"user_id":    memberID,
		"scope_kind": "conversation",
		"scope_id":   conv.ID,
		"kind":       "ban",
		"reason":     "ban test",
	})
	_ = json.Unmarshal(sb, &snc)
	rc, rb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations/"+conv.ID+"/messages", memberTok, nil, nil)
	if rc != http.StatusForbidden || !strings.Contains(string(rb), "member_sanctioned_ban") {
		t.Fatalf("expected ban read 403, got %d %s", rc, string(rb))
	}
	_, _, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/permissions/sanctions/"+snc.ID, ownerTok, nil, nil)

	// Slowmode + @everyone + is_locked policy enforcement
	pc, pb, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/permissions/resources/conversation/"+conv.ID+"/policy", ownerTok, nil, map[string]any{
		"slowmode_seconds":       60,
		"allow_everyone_mention": false,
		"is_locked":              false,
	})
	if pc != http.StatusOK {
		t.Fatalf("put policy failed: %d %s", pc, string(pb))
	}
	evC, evB, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/messages", memberTok, nil, map[string]any{
		"client_msg_id": "cmsg_ev_1",
		"body_text":     "hello @everyone",
	})
	if evC != http.StatusForbidden || !strings.Contains(string(evB), "everyone_mention_forbidden") {
		t.Fatalf("expected @everyone block 403, got %d %s", evC, string(evB))
	}
	firstC, firstB, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/messages", memberTok, nil, map[string]any{
		"client_msg_id": "cmsg_first_1",
		"body_text":     "first ok",
	})
	if firstC != http.StatusCreated {
		t.Fatalf("expected first message 201, got %d %s", firstC, string(firstB))
	}
	slowC, slowB, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/messages", memberTok, nil, map[string]any{
		"client_msg_id": "cmsg_slow_1",
		"body_text":     "too fast",
	})
	if slowC != http.StatusTooManyRequests || !strings.Contains(string(slowB), "slowmode_active") {
		t.Fatalf("expected slowmode 429, got %d %s", slowC, string(slowB))
	}

	// 5. Audit log actually captured mutations (invite.created, member.sanction.created, policy.resource.updated)
	ac, ab, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/admin/audit-logs?limit=100", ownerTok, nil, nil)
	if ac != http.StatusOK {
		t.Fatalf("audit logs failed: %d %s", ac, string(ab))
	}
	for _, expected := range []string{"invite.created", "member.sanction.created", "policy.resource.updated"} {
		if !strings.Contains(string(ab), expected) {
			t.Fatalf("expected audit action %q in logs, got %s", expected, string(ab))
		}
	}

	// 6. Ownership transfer demotes old owner to admin and updates owner_user_id
	tc, tb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/transfer-ownership", ownerTok, nil, map[string]any{
		"new_owner_user_id": adminID,
	})
	if tc != http.StatusOK {
		t.Fatalf("transfer ownership failed: %d %s", tc, string(tb))
	}
	oldMem, err := st.GetChannelMember(t.Context(), chID, ownerID)
	if err != nil || oldMem.BaseRole != protocol.BaseRoleAdmin {
		t.Fatalf("expected old owner demoted to admin, got %+v err=%v", oldMem, err)
	}
	newMem, err := st.GetChannelMember(t.Context(), chID, adminID)
	if err != nil || newMem.BaseRole != protocol.BaseRoleOwner {
		t.Fatalf("expected new owner promoted to owner, got %+v err=%v", newMem, err)
	}
}
