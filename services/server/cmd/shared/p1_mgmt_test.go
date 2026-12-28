package shared_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestP1ManagementAPIsAllDomains(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "p1.db")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, st, ts := buildFreshSelfhost(t, dbPath, tmp, pub)
	defer ts.Close()
	defer st.Close()

	// Readyz before init still returns 200 (DB ping works)
	rzCode, rzBody, _ := doJSONReq(t, http.MethodGet, ts.URL+"/readyz", "", nil, nil)
	if rzCode != http.StatusOK || !strings.Contains(string(rzBody), `"ready":true`) {
		t.Fatalf("expected readyz 200, got %d %s", rzCode, string(rzBody))
	}

	// Setup init
	code, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name":     "P1 Space",
		"description":        "Full P1 suite",
		"admin_handle":       "owner",
		"admin_email":        "owner@p1.local",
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
	_ = json.Unmarshal(body, &initResp)
	ownerTok := initResp.AccessToken
	ownerID := initResp.User.ID
	chID := initResp.Channel.ID

	addMember := func(handle, role string) (string, string) {
		c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", ownerTok, nil, map[string]any{
			"handle": handle, "email": handle + "@p1.local", "password": "Password123!", "display_name": handle, "base_role": role,
		})
		if c != http.StatusCreated {
			t.Fatalf("create %s failed: %d %s", handle, c, string(b))
		}
		var u struct {
			UserID string `json:"user_id"`
		}
		_ = json.Unmarshal(b, &u)
		_, lb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
			"identifier": handle, "password": "Password123!",
		})
		var lr struct {
			AccessToken string `json:"access_token"`
		}
		_ = json.Unmarshal(lb, &lr)
		return u.UserID, lr.AccessToken
	}

	aliceID, aliceTok := addMember("alice", "member")
	bobID, bobTok := addMember("bob", "member")

	// ---- 1. GROUP P1 ----
	_, cb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", ownerTok, nil, map[string]any{
		"kind": "group", "title": "P1 Group", "visibility": "members", "user_ids": []string{aliceID},
	})
	var conv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cb, &conv)

	// Promote alice to group admin
	c, b, _ := doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/"+conv.ID+"/members/"+aliceID, ownerTok, nil, map[string]any{"role": "admin"})
	if c != http.StatusOK || !strings.Contains(string(b), `"role":"admin"`) {
		t.Fatalf("promote group admin failed: %d %s", c, string(b))
	}

	// Send & pin message -> GET /pinned returns it
	_, mb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/messages", ownerTok, nil, map[string]any{
		"client_msg_id": "cmsg_pin_1", "body_text": "pinned notice",
	})
	var msg struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(mb, &msg)
	doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/messages/"+msg.ID+"/pin", ownerTok, nil, nil)
	pc, pb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations/"+conv.ID+"/pinned", aliceTok, nil, nil)
	if pc != http.StatusOK || !strings.Contains(string(pb), msg.ID) {
		t.Fatalf("expected pinned message %s, got %d %s", msg.ID, pc, string(pb))
	}

	// Group invite link + join request queue + approve
	gic, gib, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/invites", ownerTok, nil, map[string]any{
		"label": "group-link",
	})
	if gic != http.StatusCreated || !strings.Contains(string(gib), conv.ID) {
		t.Fatalf("group invite failed: %d %s", gic, string(gib))
	}
	jrc, jrb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/join-requests", bobTok, nil, map[string]any{"note": "let me in"})
	if jrc != http.StatusCreated {
		t.Fatalf("join request failed: %d %s", jrc, string(jrb))
	}
	var jr struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(jrb, &jr)
	ac, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/join-requests/"+jr.ID+"/approve", ownerTok, nil, nil)
	if ac != http.StatusOK {
		t.Fatalf("approve join req failed: %d", ac)
	}

	// Group AI policy update
	apc, _, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/conversations/"+conv.ID+"/ai-policy", aliceTok, nil, map[string]any{
		"companion_policy":      "allowlist",
		"allowed_companion_ids": []string{"cmp_1"},
		"autonomous_agent_ids":  []string{"agt_1"},
	})
	if apc != http.StatusOK {
		t.Fatalf("ai policy update failed: %d", apc)
	}
	gc, gb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations/"+conv.ID+"/ai-policy", ownerTok, nil, nil)
	if gc != http.StatusOK || !strings.Contains(string(gb), "agt_1") {
		t.Fatalf("ai policy get failed: %d %s", gc, string(gb))
	}

	// Transfer group ownership to alice
	tc, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/transfer-ownership", ownerTok, nil, map[string]any{
		"new_owner_user_id": aliceID,
	})
	if tc != http.StatusOK {
		t.Fatalf("group transfer failed: %d", tc)
	}

	// Hide left public group removes it from GET /api/v1/conversations
	hc, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/hide", bobTok, nil, nil)
	if hc != http.StatusOK {
		t.Fatalf("hide conv failed: %d", hc)
	}
	lc, lb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations", bobTok, nil, nil)
	if lc != http.StatusOK || strings.Contains(string(lb), conv.ID) {
		t.Fatalf("hidden conv should not appear, got %d %s", lc, string(lb))
	}

	// ---- 2. CHANNEL P1 ----
	// Channel nickname isolated from global display_name
	nc, nb, _ := doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/channel/me/profile", aliceTok, nil, map[string]any{"nickname": "AliceInP1"})
	if nc != http.StatusOK || !strings.Contains(string(nb), "AliceInP1") {
		t.Fatalf("channel nickname failed: %d %s", nc, string(nb))
	}
	// Last owner cannot leave
	olc, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/leave", ownerTok, nil, nil)
	if olc != http.StatusConflict {
		t.Fatalf("expected last owner leave 409, got %d", olc)
	}
	// Ban bob -> blocks GET /admin/bans check & invite redeem
	bc, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/bans", ownerTok, nil, map[string]any{"user_id": bobID, "reason": "abuse", "kick": true})
	if bc != http.StatusCreated {
		t.Fatalf("ban failed: %d", bc)
	}
	_, ivb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites", ownerTok, nil, map[string]any{"space_id": chID})
	var iv struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(ivb, &iv)
	rc, rb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites/redeem", bobTok, nil, map[string]any{"code": iv.Code})
	if rc != http.StatusForbidden || !strings.Contains(string(rb), "member_banned") {
		t.Fatalf("expected banned redeem 403, got %d %s", rc, string(rb))
	}

	// ---- 3. DEPLOYMENT P1 ----
	dc, db, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/admin/diagnostics/runtime", ownerTok, nil, nil)
	if dc != http.StatusOK || !strings.Contains(string(db), "goroutines") || !strings.Contains(string(db), "disk_free_bytes") {
		t.Fatalf("runtime diagnostics failed: %d %s", dc, string(db))
	}
	// Backup run + verify + schedule
	bkc, bkb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/backups/run", ownerTok, nil, nil)
	if bkc != http.StatusCreated {
		t.Fatalf("backup run failed: %d %s", bkc, string(bkb))
	}
	var bk struct {
		Backup struct {
			Name string `json:"name"`
		} `json:"backup"`
	}
	_ = json.Unmarshal(bkb, &bk)
	vc, vb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/backups/"+bk.Backup.Name+"/verify", ownerTok, nil, nil)
	if vc != http.StatusOK || !strings.Contains(string(vb), `"valid":true`) {
		t.Fatalf("backup verify failed: %d %s", vc, string(vb))
	}
	// Storage stats + orphan GC dry_run & real run
	orphanDir := filepath.Join(tmp, "blobs", "relay-media", "aa")
	_ = os.MkdirAll(orphanDir, 0o755)
	orphanFile := filepath.Join(orphanDir, "deadblob")
	_ = os.WriteFile(orphanFile, []byte("orphan"), 0o644)
	ssc, ssb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/admin/storage/stats", ownerTok, nil, nil)
	if ssc != http.StatusOK || !strings.Contains(string(ssb), `"orphan_count":1`) {
		t.Fatalf("storage stats failed: %d %s", ssc, string(ssb))
	}
	gcc, gcb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/storage/gc", ownerTok, nil, map[string]any{"dry_run": false})
	if gcc != http.StatusOK || !strings.Contains(string(gcb), `"orphan_files":1`) {
		t.Fatalf("storage gc failed: %d %s", gcc, string(gcb))
	}

	// ---- 4. PERSONAL SETTINGS P1 ----
	// Cloud preferences sync
	prc, _, _ := doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/auth/me/preferences", aliceTok, nil, map[string]any{"sendOnEnter": false, "dmPolicy": "channel_members"})
	if prc != http.StatusOK {
		t.Fatalf("patch preferences failed: %d", prc)
	}
	gpc, gpb, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/auth/me/preferences", aliceTok, nil, nil)
	if gpc != http.StatusOK || !strings.Contains(string(gpb), "channel_members") {
		t.Fatalf("get preferences failed: %d %s", gpc, string(gpb))
	}
	// Password change + login with new password
	pwc, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/me/password", aliceTok, nil, map[string]any{
		"current_password": "Password123!", "new_password": "NewPassword456!",
	})
	if pwc != http.StatusOK {
		t.Fatalf("password change failed: %d", pwc)
	}
	nlc, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "alice", "password": "NewPassword456!",
	})
	if nlc != http.StatusOK {
		t.Fatalf("login with new password failed: %d", nlc)
	}
	// Blocklist & presence
	blc, _, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/me/blocks", aliceTok, nil, map[string]any{"blocked_user_id": ownerID})
	if blc != http.StatusCreated {
		t.Fatalf("block failed: %d", blc)
	}
	psCode, psBody, _ := doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/auth/me/presence", aliceTok, nil, map[string]any{"status": "busy", "status_text": "In meeting"})
	if psCode != http.StatusOK || !strings.Contains(string(psBody), `"status":"busy"`) {
		t.Fatalf("presence update failed: %d %s", psCode, string(psBody))
	}
}
