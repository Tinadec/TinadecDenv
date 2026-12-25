package shared_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestConversationRBACAndOwnershipTransfer(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "rbac.db")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, st, ts := buildFreshSelfhost(t, dbPath, tmp, pub)
	defer ts.Close()
	defer func() { _ = st.Close() }()

	// Bootstrap owner
	code, body, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name":     "RBAC Lab",
		"description":        "RBAC verification workspace",
		"admin_handle":       "owner",
		"admin_email":        "owner@rbac.local",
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
	}
	if err := json.Unmarshal(body, &initResp); err != nil {
		t.Fatal(err)
	}
	ownerTok := initResp.AccessToken
	ownerID := initResp.User.ID

	// Create admin, alice (creator), bob (member), charlie (member)
	createUser := func(handle, role string) (string, string) {
		t.Helper()
		c, b, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/admin/members", ownerTok, nil, map[string]any{
			"handle":       handle,
			"email":        handle + "@rbac.local",
			"password":     "Password123!",
			"display_name": handle,
			"base_role":    role,
		})
		if c != http.StatusCreated && c != http.StatusOK {
			t.Fatalf("create user %s failed: %d %s", handle, c, string(b))
		}
		var login struct {
			AccessToken string `json:"access_token"`
			User        struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		lc, lb, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, map[string]any{
			"identifier": handle,
			"password":   "Password123!",
		})
		if lc != http.StatusOK {
			t.Fatalf("login %s failed: %d %s", handle, lc, string(lb))
		}
		if err := json.Unmarshal(lb, &login); err != nil {
			t.Fatal(err)
		}
		return login.AccessToken, login.User.ID
	}

	adminTok, adminID := createUser("admin1", "admin")
	aliceTok, aliceID := createUser("alice", "member")
	bobTok, bobID := createUser("bob", "member")
	_, charlieID := createUser("charlie", "member")

	// List spaces to get a valid space_id
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/spaces", aliceTok, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list spaces failed: %d %s", code, string(body))
	}
	var spacesResp struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &spacesResp); err != nil || len(spacesResp.Items) == 0 {
		t.Fatalf("no spaces found: %s", string(body))
	}
	spaceID := spacesResp.Items[0].ID

	// Alice (regular member) creates a group with Bob and Charlie
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", aliceTok, nil, map[string]any{
		"space_id":   spaceID,
		"kind":       "group",
		"title":      "Alice Group",
		"visibility": "members",
		"member_ids": []string{bobID, charlieID},
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create conversation failed: %d %s", code, string(body))
	}
	var convResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &convResp); err != nil || convResp.ID == "" {
		t.Fatalf("bad conversation resp: %s", string(body))
	}
	convID := convResp.ID

	// 1. Ordinary member (Bob) gets 403 on patch, add member, kick other, delete, avatar upload
	if code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/"+convID, bobTok, nil, map[string]any{
		"title": "Hacked Title",
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for member PATCH conversation, got %d %s", code, string(body))
	}

	if code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/members", bobTok, nil, map[string]any{
		"user_ids": []string{adminID},
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for member ADD conversation member, got %d %s", code, string(body))
	}

	if code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/conversations/"+convID+"/members/"+charlieID, bobTok, nil, nil); code != http.StatusForbidden {
		t.Fatalf("expected 403 for member removing another member, got %d %s", code, string(body))
	}

	if code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/conversations/"+convID, bobTok, nil, nil); code != http.StatusForbidden {
		t.Fatalf("expected 403 for member deleting conversation, got %d %s", code, string(body))
	}

	if code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/avatar", bobTok, nil, map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for member updating conversation avatar, got %d %s", code, string(body))
	}

	// 2. Ordinary member (Bob) CAN leave themselves
	if code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/conversations/"+convID+"/members/"+bobID, bobTok, nil, nil); code != http.StatusOK {
		t.Fatalf("expected 200 for member self-leave, got %d %s", code, string(body))
	}

	// 3. Group creator (Alice) CAN patch, add/remove members
	if code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/"+convID, aliceTok, nil, map[string]any{
		"title": "Alice Renamed",
	}); code != http.StatusOK {
		t.Fatalf("expected 200 for creator PATCH conversation, got %d %s", code, string(body))
	}

	if code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations/"+convID+"/members", aliceTok, nil, map[string]any{
		"user_ids": []string{bobID},
	}); code != http.StatusOK {
		t.Fatalf("expected 200 for creator re-adding member, got %d %s", code, string(body))
	}

	if code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/conversations/"+convID+"/members/"+bobID, aliceTok, nil, nil); code != http.StatusOK {
		t.Fatalf("expected 200 for creator removing member, got %d %s", code, string(body))
	}

	// 4. Channel admin CAN manage & delete group
	if code, body, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/v1/conversations/"+convID, adminTok, nil, map[string]any{
		"title": "Admin Renamed",
	}); code != http.StatusOK {
		t.Fatalf("expected 200 for channel admin PATCH conversation, got %d %s", code, string(body))
	}

	if code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/conversations/"+convID, adminTok, nil, nil); code != http.StatusOK {
		t.Fatalf("expected 200 for channel admin DELETE conversation, got %d %s", code, string(body))
	}

	// Also verify creator can delete their own group
	code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/conversations", aliceTok, nil, map[string]any{
		"space_id":   spaceID,
		"kind":       "group",
		"title":      "Alice Disposable",
		"visibility": "members",
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create second conversation failed: %d %s", code, string(body))
	}
	var conv2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &conv2)
	if code, body, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/v1/conversations/"+conv2.ID, aliceTok, nil, nil); code != http.StatusOK {
		t.Fatalf("expected 200 for creator DELETE own conversation, got %d %s", code, string(body))
	}

	// 5. Ownership transfer RBAC: member/admin -> 403, owner -> 200 (target=owner, actor=admin)
	if code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/transfer-ownership", aliceTok, nil, map[string]any{
		"new_owner_user_id": aliceID,
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for member transfer-ownership, got %d %s", code, string(body))
	}
	if code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/transfer-ownership", adminTok, nil, map[string]any{
		"new_owner_user_id": aliceID,
	}); code != http.StatusForbidden {
		t.Fatalf("expected 403 for admin transfer-ownership, got %d %s", code, string(body))
	}
	if code, body, _ = doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/channel/transfer-ownership", ownerTok, nil, map[string]any{
		"new_owner_user_id": adminID,
	}); code != http.StatusOK {
		t.Fatalf("expected 200 for owner transfer-ownership, got %d %s", code, string(body))
	}

	// Verify roles flipped
	code, body, _ = doJSONReq(t, http.MethodGet, ts.URL+"/api/v1/admin/members", adminTok, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list admin members after transfer failed: %d %s", code, string(body))
	}
	var memResp struct {
		Items []struct {
			UserID   string `json:"user_id"`
			BaseRole string `json:"base_role"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &memResp); err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, m := range memResp.Items {
		roles[m.UserID] = m.BaseRole
	}
	if roles[adminID] != "owner" || roles[ownerID] != "admin" {
		t.Fatalf("expected roles flipped (new=%s old=%s), got %+v", roles[adminID], roles[ownerID], roles)
	}
}
