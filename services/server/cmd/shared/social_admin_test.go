package shared_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func buildFreshSelfhost(t *testing.T, dbPath, dataDir string, pub ed25519.PublicKey) (*shared.Server, *sqlitestore.SQLiteStore, *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("Open sqlite: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("Migrate: %v", err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("NewGate: %v", err)
	}
	srv, err := shared.BuildServer(ctx, shared.ServerConfig{
		ServiceName:  "denv-selfhost",
		Mode:         protocol.HostModeSelfhost,
		Store:        st,
		Gate:         gate,
		IssuerURL:    "http://127.0.0.1:8090",
		DataDir:      dataDir,
		ServeWebUI:   true,
		ServeAdminUI: true,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("BuildServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	return srv, st, ts
}

func TestSelfhostSocialDirectoryInvitesAdmissionsKickGroupsRBACAndPersistence(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "selfhost.db")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	srv, st, ts := buildFreshSelfhost(t, dbPath, tmp, pub)

	// 1. Setup status before init
	code, body, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/setup/status", "", nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"initialized":false`) {
		t.Fatalf("expected uninitialized setup status, got %d %s", code, string(body))
	}

	// 2. Setup init creates real admin, space, General conv, and returns live JWT
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name":     "Tinadec Lab",
		"description":        "Real Selfhost Org",
		"admin_handle":       "owner",
		"admin_email":        "owner@lab.local",
		"admin_password":     "Password123!",
		"admin_display_name": "Lab Owner",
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
		Space struct {
			ID string `json:"id"`
		} `json:"space"`
	}
	if err := json.Unmarshal(body, &initResp); err != nil || initResp.AccessToken == "" || initResp.Channel.ID == "" {
		t.Fatalf("unexpected setup/init payload: %s", string(body))
	}
	ownerTok := initResp.AccessToken
	ownerID := initResp.User.ID
	defaultSpaceID := initResp.Space.ID

	// Duplicate setup/init must fail with 409
	code, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name": "Second",
		"admin_handle":   "owner2",
		"admin_email":    "owner2@lab.local",
		"admin_password": "Password123!",
	})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 on second setup/init, got %d", code)
	}

	// 3. GET /api/v1/auth/me works
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/auth/me", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"base_role":"owner"`) {
		t.Fatalf("auth/me failed: %d %s", code, string(body))
	}

	// 4. Create invite (6-digit code + token) & public preview & redeem by new user Bob
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites", ownerTok, nil, map[string]any{
		"space_id":         defaultSpaceID,
		"expires_in_hours": 24,
		"max_uses":         5,
		"default_role":     "member",
		"require_approval": false,
		"label":            "Team Invite",
	})
	if code != http.StatusCreated {
		t.Fatalf("create invite failed: %d %s", code, string(body))
	}
	var inv1 struct {
		ID    string `json:"id"`
		Code  string `json:"code"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &inv1); err != nil || len(inv1.Code) != 6 || inv1.Token == "" {
		t.Fatalf("expected 6-digit code & token, got %s", string(body))
	}

	// Public preview by 6-digit code (no auth!)
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/invites/preview/"+inv1.Code, "", nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"valid":true`) || !strings.Contains(string(body), `"Tinadec Lab"`) {
		t.Fatalf("preview invite failed: %d %s", code, string(body))
	}

	// Redeem invite for brand new user Bob
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites/redeem", "", nil, map[string]any{
		"code_or_token": inv1.Code,
		"handle":        "bob",
		"email":         "bob@lab.local",
		"password":      "Password123!",
		"display_name":  "Bob Engineer",
	})
	if code != http.StatusCreated {
		t.Fatalf("redeem invite failed: %d %s", code, string(body))
	}
	var bobRedeem struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &bobRedeem); err != nil || bobRedeem.AccessToken == "" {
		t.Fatalf("unexpected redeem payload: %s", string(body))
	}
	bobTok := bobRedeem.AccessToken
	bobID := bobRedeem.User.ID

	// 5. Org Member Directory + Starred / Friend Group + Selfhost Friends & DMs
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/directory/members?q=bob", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"bob@lab.local"`) {
		t.Fatalf("directory search failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/directory/members/"+bobID+"/prefs", ownerTok, nil, map[string]any{
		"starred":      true,
		"friend_group": "Core Engineering",
		"note":         "Backend lead",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"starred":true`) || !strings.Contains(string(body), `"Core Engineering"`) {
		t.Fatalf("directory prefs update failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/directory/members?starred=true", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), bobID) || strings.Contains(string(body), ownerID) {
		t.Fatalf("directory starred filter failed: %d %s", code, string(body))
	}

	// Selfhost Friends request + accept
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/friends/requests", ownerTok, nil, map[string]any{
		"target_identifier": "bob",
	})
	if code != http.StatusCreated {
		t.Fatalf("selfhost friend request failed: %d %s", code, string(body))
	}
	var frReq struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &frReq)
	code, body, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/friends/requests/"+frReq.ID, bobTok, nil, map[string]any{
		"action": "accept",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"accepted"`) {
		t.Fatalf("selfhost accept friend failed: %d %s", code, string(body))
	}

	// Selfhost 1-click DM creation + send message + read messages
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/dms", ownerTok, nil, map[string]any{
		"target_user_id": bobID,
	})
	if code != http.StatusCreated {
		t.Fatalf("selfhost create DM failed: %d %s", code, string(body))
	}
	var dmResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &dmResp)

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/dms/"+dmResp.ID+"/messages", ownerTok, nil, map[string]any{
		"body": "Hello Bob on Selfhost DM!",
	})
	if code != http.StatusCreated {
		t.Fatalf("selfhost send DM message failed: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/dms/"+dmResp.ID+"/messages", bobTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), "Hello Bob on Selfhost DM!") {
		t.Fatalf("selfhost list DM messages failed: %d %s", code, string(body))
	}

	ackDM := func(token string, requested, want int64) {
		t.Helper()
		status, raw, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/dms/"+dmResp.ID+"/read-ack", token, nil, map[string]any{"read_seq": requested})
		var ack struct {
			ReadSeq *int64 `json:"read_seq"`
		}
		if status != http.StatusOK || json.Unmarshal(raw, &ack) != nil || ack.ReadSeq == nil || *ack.ReadSeq != want {
			t.Fatalf("read-ack(%d): want %d, got %d %s", requested, want, status, raw)
		}
	}
	ackDM(ownerTok, 0, 1)
	ackDM(bobTok, 0, 0)
	for _, want := range []int{http.StatusCreated, http.StatusOK} {
		code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/dms/"+dmResp.ID+"/messages", bobTok, nil, map[string]any{
			"body": "reply before reading", "client_msg_id": "reply_once",
		})
		if code != want {
			t.Fatalf("send or replay DM: %d %s", code, body)
		}
		ackDM(bobTok, 0, 0)
	}
	ackDM(bobTok, 999, 2)
	ackDM(bobTok, 1, 2)
	ackDM(ownerTok, 0, 1)

	// 6. Invite with require_approval=true -> pending admission -> approve
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites", ownerTok, nil, map[string]any{
		"space_id":         defaultSpaceID,
		"default_role":     "member",
		"require_approval": true,
		"label":            "Moderated Invite",
	})
	if code != http.StatusCreated {
		t.Fatalf("create approval invite failed: %d %s", code, string(body))
	}
	var invAppr struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &invAppr)

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites/redeem", "", nil, map[string]any{
		"code_or_token": invAppr.Code,
		"handle":        "carol",
		"email":         "carol@lab.local",
		"password":      "Password123!",
		"display_name":  "Carol Pending",
		"note":          "Please approve me",
	})
	if code != http.StatusAccepted || !strings.Contains(string(body), `"pending_approval":true`) {
		t.Fatalf("expected 202 pending_approval, got %d %s", code, string(body))
	}
	var pendingResp struct {
		Admission struct {
			ID string `json:"id"`
		} `json:"admission"`
	}
	_ = json.Unmarshal(body, &pendingResp)

	// Carol cannot log in while pending
	code, _, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "carol",
		"password":   "Password123!",
	})
	if code == http.StatusOK {
		t.Fatalf("pending user carol should not be able to login before approval")
	}

	// Admin lists admissions and approves Carol
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/admin/admissions?status=pending", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), pendingResp.Admission.ID) {
		t.Fatalf("list admissions failed: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/admissions/"+pendingResp.Admission.ID+"/approve", ownerTok, nil, map[string]any{
		"reason": "Welcome aboard",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"status":"approved"`) {
		t.Fatalf("approve admission failed: %d %s", code, string(body))
	}

	// Carol can now log in!
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "carol",
		"password":   "Password123!",
	})
	if code != http.StatusOK {
		t.Fatalf("approved user carol login failed: %d %s", code, string(body))
	}

	// Revoke invite
	code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/invites/"+invAppr.ID, ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"revoked":true`) {
		t.Fatalf("revoke invite failed: %d %s", code, string(body))
	}

	// 7. Registration Policy enforcement (invite_only)
	code, body, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/admin/registration-policy", ownerTok, nil, map[string]any{
		"policy": "invite_only",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"invite_only"`) {
		t.Fatalf("set registration policy failed: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/register", "", nil, map[string]any{
		"handle":       "uninvited",
		"email":        "uninvited@lab.local",
		"password":     "Password123!",
		"display_name": "Uninvited",
	})
	if code != http.StatusForbidden || !strings.Contains(string(body), `"invite_required"`) {
		t.Fatalf("expected 403 invite_required, got %d %s", code, string(body))
	}

	// 8. Admin member create, patch, and kick-devices (revokes JWT immediately!)
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", ownerTok, nil, map[string]any{
		"handle":       "dave",
		"email":        "dave@lab.local",
		"password":     "Password123!",
		"display_name": "Dave Ops",
		"base_role":    "member",
	})
	if code != http.StatusCreated || !strings.Contains(string(body), `"dave@lab.local"`) {
		t.Fatalf("admin create member failed: %d %s", code, string(body))
	}

	// Kick all devices for Bob -> Bob's existing JWT must immediately return 401!
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members/"+bobID+"/kick-devices", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"revoked_sessions":1`) {
		t.Fatalf("kick-devices failed: %d %s", code, string(body))
	}
	code, _, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/auth/me", bobTok, nil, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after kick-devices, got %d", code)
	}

	// 9. Spaces + Group Conversation batch add/remove humans & AI companions + PATCH metadata
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/spaces", ownerTok, nil, map[string]any{
		"name":        "AI Research",
		"description": "Research space",
	})
	if code != http.StatusCreated {
		t.Fatalf("create space failed: %d %s", code, string(body))
	}
	var sp2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &sp2)
	shared.SeedConversationCompanions(t, st.DB(), sp2.ID, "cmp_nova", "cmp_atlas")

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", ownerTok, nil, map[string]any{
		"kind":            "group",
		"title":           "Design Sync",
		"space_id":        sp2.ID,
		"topic":           "Sprint 1",
		"description":     "Group desc",
		"member_user_ids": []string{bobID},
		"companion_ids":   []string{"cmp_nova"},
	})
	if code != http.StatusCreated || !strings.Contains(string(body), sp2.ID) || !strings.Contains(string(body), `"Sprint 1"`) {
		t.Fatalf("create group conversation failed or omitted space_id/topic: %d %s", code, string(body))
	}
	var grp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &grp)

	// Verify GET /api/v1/conversations includes space_id, topic, description, allowed_companion_ids, companion_policy (Bug E2E-1)
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/conversations?space_id="+sp2.ID, ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), sp2.ID) || !strings.Contains(string(body), `"Sprint 1"`) || !strings.Contains(string(body), `"cmp_nova"`) {
		t.Fatalf("list conversations failed to return enriched space_id/topic/companions: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+grp.ID+"/members", ownerTok, nil, map[string]any{
		"companion_ids": []string{"cmp_atlas"},
	})
	if code != http.StatusOK || !strings.Contains(string(body), "cmp_atlas") || !strings.Contains(string(body), "cmp_nova") {
		t.Fatalf("batch add members failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/"+grp.ID, ownerTok, nil, map[string]any{
		"title":                 "Design & AI Sync",
		"topic":                 "Q4 Roadmap",
		"companion_policy":      "allowlist",
		"allowed_companion_ids": []string{"cmp_nova"},
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"Design & AI Sync"`) || !strings.Contains(string(body), `"allowlist"`) {
		t.Fatalf("patch conversation failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/conversations/"+grp.ID+"/members/cmp_atlas", ownerTok, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"removed":true`) {
		t.Fatalf("remove conversation member failed: %d %s", code, string(body))
	}

	// Admin archive & transfer space
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/spaces/"+sp2.ID+"/transfer", ownerTok, nil, map[string]any{
		"new_owner_user_id": bobID,
	})
	if code != http.StatusOK || !strings.Contains(string(body), bobID) {
		t.Fatalf("transfer space failed: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/spaces/"+sp2.ID+"/archive", ownerTok, nil, map[string]any{
		"archived": true,
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"archived":true`) {
		t.Fatalf("archive space failed: %d %s", code, string(body))
	}

	// 10. RBAC Matrix + NL Permission Compiler (preview + apply persisted!)
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/roles", ownerTok, nil, map[string]any{
		"name":      "Reviewer",
		"color_hex": "#27272a",
		"permissions": map[string]any{
			"space_admin":  []string{},
			"chat_access":  []string{"send_message"},
			"work_scm":     []string{"manage_work"},
			"agent_device": []string{},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("create role failed: %d %s", code, string(body))
	}
	var roleDto struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &roleDto)

	code, body, _ = doJSONReq(t, http.MethodPut, ts.URL+"/api/v1/admin/rbac/matrix", ownerTok, nil, map[string]any{
		"roles": []map[string]any{{
			"id": roleDto.ID,
			"permissions": map[string]any{
				"space_admin":  []string{"manage_invites"},
				"chat_access":  []string{"send_message", "create_conversation"},
				"work_scm":     []string{"manage_work"},
				"agent_device": []string{"invoke_agent"},
			},
		}},
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"manage_invites"`) || !strings.Contains(string(body), `"invoke_agent"`) {
		t.Fatalf("save RBAC matrix failed: %d %s", code, string(body))
	}

	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/permissions/compile-nl/apply", ownerTok, nil, map[string]any{
		"target_type": "role_tag",
		"target_id":   roleDto.ID,
		"instruction": "Allow Reviewer to read_workspace and run_test, forbid git_push",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"applied_grants"`) || !strings.Contains(string(body), `"run_test"`) {
		t.Fatalf("compile-nl/apply failed: %d %s", code, string(body))
	}

	// 11. FULL SERVER RESTART PERSISTENCE CHECK (close server & SQLite, reopen from same DB file!)
	ts.Close()
	_ = srv.Close()
	_ = st.Close()

	srv2, st2, ts2 := buildFreshSelfhost(t, dbPath, tmp, pub)
	defer func() {
		ts2.Close()
		_ = srv2.Close()
		_ = st2.Close()
	}()

	// Re-login as owner after restart (proves local_init_enabled persisted!)
	code, body, _ = doJSONReq(t, http.MethodPost, ts2.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "owner",
		"password":   "Password123!",
	})
	if code != http.StatusOK {
		t.Fatalf("owner login after restart failed: %d %s", code, string(body))
	}
	var relogin struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(body, &relogin)

	// Verify invites, registration policy, DMs, directory prefs, spaces, and RBAC matrix all survived restart!
	code, body, _ = doJSONReq(t, http.MethodGet, ts2.URL+"/api/v1/admin/registration-policy", relogin.AccessToken, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"invite_only"`) {
		t.Fatalf("registration policy did not persist: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodGet, ts2.URL+"/api/v1/dms/"+dmResp.ID+"/messages", relogin.AccessToken, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), "Hello Bob on Selfhost DM!") {
		t.Fatalf("DM messages did not persist: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodGet, ts2.URL+"/api/v1/directory/members?starred=true", relogin.AccessToken, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"Core Engineering"`) {
		t.Fatalf("directory prefs did not persist: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodGet, ts2.URL+"/api/v1/admin/rbac/matrix", relogin.AccessToken, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"manage_invites"`) || !strings.Contains(string(body), `"run_test"`) {
		t.Fatalf("RBAC matrix & NL grants did not persist: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodGet, ts2.URL+"/api/v1/admin/conversations", relogin.AccessToken, nil, nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"Design & AI Sync"`) {
		t.Fatalf("admin conversations did not persist: %d %s", code, string(body))
	}
}

func TestSelfhostCodexP1_5_P2_13_P2_14(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "codex_remediation.db")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	srv, st, ts := buildFreshSelfhost(t, dbPath, tmp, pub)
	defer func() {
		ts.Close()
		_ = srv.Close()
		_ = st.Close()
	}()

	// Setup init -> creates sole owner + default space
	code, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name":     "Codex Guard Lab",
		"admin_handle":       "owner1",
		"admin_email":        "owner1@guard.local",
		"admin_password":     "Password123!",
		"admin_display_name": "Owner One",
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
	owner1Tok := initResp.AccessToken
	owner1ID := initResp.User.ID

	// Seed a foreign-channel space directly in DB to simulate cross-channel space_id attack
	foreignSpaceID := "spc_foreign_channel_999"
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO spaces (id, channel_id, name, description, icon, owner_user_id, archived, created_at, updated_at)
		VALUES (?, 'chn_other_tenant', 'Foreign Space', '', '', 'usr_foreign', 0, 1000, 1000)`, foreignSpaceID); err != nil {
		t.Fatalf("seed foreign space failed: %v", err)
	}

	// --- Denv P1-5: Validate space_id on invite creation & conversation space assignment ---
	// 1) Non-existent space_id on invite -> 400
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites", owner1Tok, nil, map[string]any{
		"space_id":     "spc_does_not_exist",
		"default_role": "member",
	})
	if code != http.StatusBadRequest || !strings.Contains(string(body), `"invalid_space"`) {
		t.Fatalf("expected 400 invalid_space for nonexistent invite space_id, got %d %s", code, string(body))
	}

	// 2) Cross-channel space_id on invite -> 403
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/invites", owner1Tok, nil, map[string]any{
		"space_id":     foreignSpaceID,
		"default_role": "member",
	})
	if code != http.StatusForbidden || !strings.Contains(string(body), `"space_access_denied"`) {
		t.Fatalf("expected 403 space_access_denied for cross-channel invite space_id, got %d %s", code, string(body))
	}

	// 3) Cross-channel space_id on POST /conversations -> 403
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", owner1Tok, nil, map[string]any{
		"kind":     "group",
		"title":    "Bad Space Group",
		"space_id": foreignSpaceID,
	})
	if code != http.StatusForbidden || !strings.Contains(string(body), `"space_access_denied"`) {
		t.Fatalf("expected 403 space_access_denied for cross-channel conversation creation, got %d %s", code, string(body))
	}

	// 4) PATCH /conversations/{id} with nonexistent or cross-channel space_id -> 400 / 403
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/cnv_general", owner1Tok, nil, map[string]any{
		"space_id": "spc_missing_404",
	})
	if code != http.StatusBadRequest || !strings.Contains(string(body), `"invalid_space"`) {
		t.Fatalf("expected 400 invalid_space on conversation PATCH, got %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/cnv_general", owner1Tok, nil, map[string]any{
		"space_id": foreignSpaceID,
	})
	if code != http.StatusForbidden || !strings.Contains(string(body), `"space_access_denied"`) {
		t.Fatalf("expected 403 space_access_denied on conversation PATCH, got %d %s", code, string(body))
	}
	var convSpaceAfter string
	_ = st.DB().QueryRowContext(ctx, `SELECT space_id FROM conversations WHERE id = 'cnv_general'`).Scan(&convSpaceAfter)
	if convSpaceAfter == foreignSpaceID {
		t.Fatalf("cnv_general space_id must not have been reassigned to foreign space")
	}

	// --- Denv P2-13: Refuse to demote or disable the last active Owner (409 last_owner_cannot_be_demoted) ---
	// Create a regular admin to also test cross-admin disable attempt on sole owner
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", owner1Tok, nil, map[string]any{
		"handle":       "admin1",
		"email":        "admin1@guard.local",
		"password":     "Password123!",
		"display_name": "Admin One",
		"base_role":    "admin",
	})
	if code != http.StatusCreated {
		t.Fatalf("create admin1 failed: %d %s", code, string(body))
	}
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
		"identifier": "admin1",
		"password":   "Password123!",
	})
	var admin1Login struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(body, &admin1Login)

	// Sole owner cannot demote themselves
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/admin/members/"+owner1ID, owner1Tok, nil, map[string]any{
		"base_role": "admin",
	})
	if code != http.StatusConflict || !strings.Contains(string(body), `"last_owner_cannot_be_demoted"`) {
		t.Fatalf("expected 409 last_owner_cannot_be_demoted when demoting sole owner, got %d %s", code, string(body))
	}

	// Admin cannot disable the sole owner -> 409 last_owner_cannot_be_demoted
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/admin/members/"+owner1ID, admin1Login.AccessToken, nil, map[string]any{
		"status": "suspended",
	})
	if code != http.StatusConflict || !strings.Contains(string(body), `"last_owner_cannot_be_demoted"`) {
		t.Fatalf("expected 409 last_owner_cannot_be_demoted when disabling sole owner, got %d %s", code, string(body))
	}

	// Add a second active Owner -> now owner1 CAN be demoted, and afterwards owner2 becomes the protected last owner!
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", owner1Tok, nil, map[string]any{
		"handle":       "owner2",
		"email":        "owner2@guard.local",
		"password":     "Password123!",
		"display_name": "Owner Two",
		"base_role":    "owner",
	})
	if code != http.StatusCreated {
		t.Fatalf("create owner2 failed: %d %s", code, string(body))
	}
	var owner2Dto struct {
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(body, &owner2Dto)

	// Demote owner1 while owner2 is active -> succeeds (200)
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/admin/members/"+owner1ID, owner1Tok, nil, map[string]any{
		"base_role": "admin",
	})
	if code != http.StatusOK || !strings.Contains(string(body), `"base_role":"admin"`) {
		t.Fatalf("expected owner1 demotion to succeed when owner2 is active, got %d %s", code, string(body))
	}

	// Now owner2 is the last active owner -> attempting to disable owner2 fails with 409
	code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/admin/members/"+owner2Dto.UserID, admin1Login.AccessToken, nil, map[string]any{
		"disabled": true,
	})
	if code != http.StatusConflict || !strings.Contains(string(body), `"last_owner_cannot_be_demoted"`) {
		t.Fatalf("expected 409 last_owner_cannot_be_demoted for remaining owner2, got %d %s", code, string(body))
	}

	// --- Denv P2-14: Atomic POST /api/v1/admin/members (zero orphan users on failure) ---
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", admin1Login.AccessToken, nil, map[string]any{
		"handle":       "orphan_candidate",
		"email":        "orphan@guard.local",
		"password":     "Password123!",
		"display_name": "Should Rollback",
		"base_role":    "member",
		"role_tag_ids": []string{"rol_nonexistent_id"},
	})
	if code != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent role_tag_id, got %d %s", code, string(body))
	}
	var orphanCount int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM local_users WHERE handle = 'orphan_candidate'`).Scan(&orphanCount); err != nil {
		t.Fatalf("query local_users failed: %v", err)
	}
	if orphanCount != 0 {
		t.Fatalf("expected 0 orphan users in local_users after failed admin/members creation, got %d", orphanCount)
	}

	// Retrying with the SAME handle & email and valid payload must succeed cleanly!
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", admin1Login.AccessToken, nil, map[string]any{
		"handle":       "orphan_candidate",
		"email":        "orphan@guard.local",
		"password":     "Password123!",
		"display_name": "Clean Retry",
		"base_role":    "member",
	})
	if code != http.StatusCreated || !strings.Contains(string(body), `"orphan_candidate"`) {
		t.Fatalf("retry after atomic rollback should succeed, got %d %s", code, string(body))
	}
}
