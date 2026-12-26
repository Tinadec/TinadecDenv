package shared_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/protocol"
)

func TestConversationAdmissionScopeAndRollback(t *testing.T) {
	dir := t.TempDir()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv, st, ts := buildFreshSelfhost(t, filepath.Join(dir, "admission.db"), dir, pub)
	defer st.Close()
	defer srv.Close()
	defer ts.Close()
	request := func(method, path, token string, payload any, status int, dst any) {
		t.Helper()
		code, body, _ := doJSONReq(t, method, ts.URL+"/api/v1/"+path, token, nil, payload)
		if code != status {
			t.Fatalf("%s %s: want %d got %d %s", method, path, status, code, body)
		}
		if dst != nil {
			if err := json.Unmarshal(body, dst); err != nil {
				t.Fatal(err)
			}
		}
	}
	type login struct {
		Token   string              `json:"access_token"`
		User    struct{ ID string } `json:"user"`
		Channel struct{ ID string } `json:"channel"`
	}
	var owner login
	request(http.MethodPost, "setup/init", "", map[string]any{
		"workspace_name": "Admission", "admin_handle": "owner", "admin_email": "owner@test.local",
		"admin_password": "Password123!", "admin_display_name": "Owner", "registration_policy": "open",
	}, http.StatusCreated, &owner)
	register := func(handle string) login {
		t.Helper()
		var result login
		request(http.MethodPost, "auth/register", "", map[string]any{
			"handle": handle, "email": handle + "@test.local", "display_name": handle, "password": "Password123!",
		}, http.StatusCreated, &result)
		return result
	}
	bob, eve := register("bob"), register("eve")
	channel := owner.Channel.ID
	db := st.DB()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO channel_members (channel_id, user_id, handle, display_name, base_role, joined_at, updated_at) VALUES
		('chn_other', 'usr_other', 'other', 'Other', 'member', 1, 1),
		(?, 'usr_guest', 'guest', 'Guest', 'guest', 1, 1),
		(?, 'usr_blocked', 'blocked', 'Blocked', 'member', 1, 1)`, channel, channel)
	exec(`INSERT INTO local_users (id, handle, email, display_name, state, created_at, updated_at)
		VALUES ('usr_blocked', 'blocked', 'blocked@test.local', 'Blocked', 'suspended', 1, 1)`)
	exec(`INSERT INTO agent_profiles (id, channel_id, owner_user_id, worker_device_id, core_agent_slug, handle, display_name, created_at, updated_at) VALUES
		('agt_worker', ?, ?, 'dev_1', 'worker', 'worker', 'Worker', 1, 1),
		('agt_other', 'chn_other', 'usr_other', 'dev_2', 'worker', 'worker', 'Worker', 1, 1)`, channel, owner.User.ID)
	exec(`INSERT INTO spaces (id, channel_id, name, owner_user_id, created_at, updated_at)
		VALUES ('spc_other', ?, 'Other', ?, 1, 1)`, channel, owner.User.ID)
	shared.SeedConversationCompanions(t, db, channel, "cmp_office", "cmp_fail")
	shared.SeedConversationCompanions(t, db, "spc_other", "cmp_other")

	var group shared.ConversationDetailDTO
	request(http.MethodPost, "conversations", owner.Token, map[string]any{
		"kind": "group", "title": "Private", "visibility": "private",
		"member_refs": []map[string]string{{"kind": "user", "id": bob.User.ID}},
	}, http.StatusCreated, &group)
	if group.ID == "" || group.Visibility != "private" || len(group.Members) != 2 {
		t.Fatalf("unexpected private membership: %+v", group)
	}
	path := "conversations/" + group.ID
	request(http.MethodGet, path, bob.Token, nil, http.StatusOK, nil)
	request(http.MethodGet, path, eve.Token, nil, http.StatusForbidden, nil)
	request(http.MethodGet, path+"/members", eve.Token, nil, http.StatusForbidden, nil)
	request(http.MethodPost, path+"/members", bob.Token, map[string]any{"user_ids": []string{eve.User.ID}}, http.StatusForbidden, nil)
	request(http.MethodPost, path+"/members", owner.Token, map[string]any{
		"members": []map[string]string{{"kind": "user", "id": eve.User.ID, "role": "owner"}},
	}, http.StatusBadRequest, nil)

	for _, ref := range []map[string]string{
		{"kind": "user", "id": "usr_other"}, {"kind": "user", "id": "usr_missing"},
		{"kind": "user", "id": "usr_guest"}, {"kind": "user", "id": "usr_blocked"},
		{"kind": "agent", "id": "agt_other"}, {"kind": "companion", "id": "cmp_other"},
	} {
		request(http.MethodPost, "conversations", owner.Token, map[string]any{
			"title": "Rejected", "visibility": "private", "member_refs": []map[string]string{ref},
		}, http.StatusForbidden, nil)
		request(http.MethodPost, path+"/members", owner.Token, map[string]any{
			"user_ids": []string{eve.User.ID}, "members": []map[string]string{ref}, "emit_notice": true,
		}, http.StatusForbidden, nil)
	}
	// A real SQL failure after the owner and selected humans must roll everything back.
	exec(`CREATE TRIGGER reject_companion BEFORE INSERT ON conversation_members WHEN NEW.member_id = 'cmp_fail'
		BEGIN SELECT RAISE(ABORT, 'companion rejected'); END`)
	request(http.MethodPost, "conversations", owner.Token, map[string]any{
		"title": "Rejected", "visibility": "private", "member_user_ids": []string{eve.User.ID}, "companion_ids": []string{"cmp_fail"},
	}, http.StatusInternalServerError, nil)
	request(http.MethodPost, path+"/members", owner.Token, map[string]any{
		"user_ids": []string{eve.User.ID}, "companion_ids": []string{"cmp_fail"}, "emit_notice": true,
	}, http.StatusInternalServerError, nil)
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM conversations WHERE title = 'Rejected'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed creation persisted: count=%d err=%v", count, err)
	}
	request(http.MethodGet, path, owner.Token, nil, http.StatusOK, &group)
	if group.LastSeq != 0 || len(group.Members) != 2 {
		t.Fatalf("failed batch persisted members or notice: %+v", group)
	}
	request(http.MethodGet, path, eve.Token, nil, http.StatusForbidden, nil)
	exec(`INSERT INTO permission_grants (id, channel_id, subject_kind, subject_id, resource_kind, resource_id,
		actions_json, created_by, created_at) VALUES ('grant_guest', ?, 'user', 'usr_guest', 'conversation', ?, '[]', ?, 1)`, channel, group.ID, owner.User.ID)
	var batch struct {
		Added   int                                  `json:"added"`
		Members []shared.ConversationMemberDetailDTO `json:"members"`
	}
	for _, want := range []int{4, 0} {
		request(http.MethodPost, path+"/members", owner.Token, map[string]any{
			"user_ids": []string{eve.User.ID, "usr_guest"}, "member_user_ids": []string{eve.User.ID},
			"agent_ids": []string{"agt_worker"}, "companion_ids": []string{"cmp_office"},
		}, http.StatusOK, &batch)
		if batch.Added != want || len(batch.Members) != 6 {
			t.Fatalf("want added=%d got %+v", want, batch)
		}
	}
	request(http.MethodGet, path, eve.Token, nil, http.StatusOK, nil)
	var mixed shared.ConversationDetailDTO
	request(http.MethodPost, "conversations", owner.Token, map[string]any{
		"title": "Mixed", "visibility": "private", "topic": "Demo", "companion_policy": "allowlist",
		"member_user_ids": []string{bob.User.ID, owner.User.ID}, "user_ids": []string{" " + bob.User.ID + " "},
		"member_refs": []map[string]string{{"kind": "agent", "id": "agt_worker"}}, "companion_ids": []string{"cmp_office"},
		"allowed_companion_ids": []string{"cmp_office", "agt_worker", "cmp_fail"},
	}, http.StatusCreated, &mixed)
	roles := map[string]string{}
	for _, m := range mixed.Members {
		roles[m.MemberKind+":"+m.MemberID] = m.Role
	}
	if mixed.Topic != "Demo" || mixed.CompanionPolicy != "allowlist" || len(mixed.AllowedCompanionIDs) != 3 || len(mixed.Members) != 4 ||
		roles["user:"+owner.User.ID] != "owner" || roles["user:"+bob.User.ID] != "member" || roles["agent:agt_worker"] == "" || roles["companion:cmp_office"] == "" {
		t.Fatalf("mixed membership/policy mismatch: %+v", mixed)
	}
	var public shared.ConversationDetailDTO
	request(http.MethodPost, "conversations", owner.Token, map[string]any{
		"title": "Public", "visibility": "members", "member_user_ids": []string{bob.User.ID},
	}, http.StatusCreated, &public)
	if len(public.Members) != 3 || public.Visibility != "members" {
		t.Fatalf("public should seed all active non-guests: %+v", public)
	}
	request(http.MethodGet, "conversations/"+public.ID, eve.Token, nil, http.StatusOK, nil)

	for _, malformed := range []map[string]any{
		{"kind": "member_dm"},
		{"kind": "member_dm", "member_ids": []string{bob.User.ID}},
		{"kind": "member_dm", "visibility": "members", "user_ids": []string{eve.User.ID}},
		{"kind": "member_dm", "companion_ids": []string{"cmp_office"}},
		{"kind": "member_dm", "member_ids": []string{eve.User.ID, owner.User.ID}},
		{"kind": "agent_dm", "member_ids": []string{eve.User.ID}},
		{"kind": "agent_dm", "visibility": "members", "agent_ids": []string{"agt_worker"}},
	} {
		malformed["title"] = "Direct"
		request(http.MethodPost, "conversations", bob.Token, malformed, http.StatusBadRequest, nil)
	}
	var dm shared.ConversationDetailDTO
	request(http.MethodPost, "conversations", bob.Token, map[string]any{
		"kind": "member_dm", "title": "Direct", "member_ids": []string{eve.User.ID},
	}, http.StatusCreated, &dm)
	if dm.Visibility != "private" || len(dm.Members) != 2 {
		t.Fatalf("unexpected direct audience: %+v", dm)
	}
	direct := "conversations/" + dm.ID
	request(http.MethodGet, direct, eve.Token, nil, http.StatusOK, nil)
	request(http.MethodGet, direct, owner.Token, nil, http.StatusForbidden, nil)
	var visible struct {
		Items []shared.ConversationListItemDTO `json:"items"`
	}
	request(http.MethodGet, "conversations", owner.Token, nil, http.StatusOK, &visible)
	for _, c := range visible.Items {
		if c.ID == dm.ID {
			t.Fatal("direct message included in nonparticipant list")
		}
	}
	t.Run("admin group targets", func(t *testing.T) {
		const connector = "admin/integrations/connectors/lark"
		binding := map[string]any{"conversation_id": dm.ID, "external_channel_id": "test-room", "enabled": false}
		request(http.MethodPut, connector, owner.Token, binding, http.StatusBadRequest, nil)
		request(http.MethodPut, "guests/usr_guest/visibility", owner.Token, map[string]any{"conversation_ids": []string{dm.ID}}, http.StatusBadRequest, nil)
		binding["conversation_id"] = public.ID
		binding["enabled"] = true
		var result struct {
			Binding struct {
				ID      string
				Enabled bool
			}
		}
		request(http.MethodPut, connector, owner.Token, binding, http.StatusOK, &result)
		id := result.Binding.ID
		if id == "" || !result.Binding.Enabled {
			t.Fatal("missing active binding")
		}
		target := "conversations/" + public.ID
		const icon = "/api/v1/media/avatars/0011223344556677"
		request(http.MethodPatch, target, owner.Token, map[string]string{"avatar_url": icon}, http.StatusOK, nil)
		request(http.MethodPatch, target, owner.Token, map[string]bool{"archived": true}, http.StatusOK, nil)
		var inventory struct{ Items []shared.AdminConversationDTO }
		request(http.MethodGet, "admin/conversations", owner.Token, nil, http.StatusOK, &inventory)
		found := false
		for _, item := range inventory.Items {
			if item.ID == dm.ID {
				t.Fatal("direct conversation in admin inventory")
			}
			if item.ID == public.ID && item.Archived && item.AvatarURL == icon {
				found = true
			}
		}
		if !found {
			t.Fatal("archived group unavailable for restore")
		}
		request(http.MethodPost, target+"/members", owner.Token, map[string]any{"user_ids": []string{bob.User.ID}}, http.StatusForbidden, nil)
		request(http.MethodPut, connector, owner.Token, binding, http.StatusBadRequest, nil)
		binding["id"] = id
		binding["enabled"] = false
		request(http.MethodPut, connector, owner.Token, binding, http.StatusOK, &result)
		if result.Binding.ID != id || result.Binding.Enabled {
			t.Fatal("could not disable existing archived binding")
		}
		binding["enabled"] = true
		request(http.MethodPut, connector, owner.Token, binding, http.StatusBadRequest, nil)
		binding["delete"] = true
		request(http.MethodPut, connector, owner.Token, binding, http.StatusOK, nil)
		delete(binding, "delete")
		request(http.MethodPatch, target, owner.Token, map[string]bool{"archived": false}, http.StatusOK, nil)
		request(http.MethodPut, connector, owner.Token, binding, http.StatusNotFound, nil)
	})
	request(http.MethodPatch, direct, bob.Token, map[string]any{"visibility": "members"}, http.StatusForbidden, nil)
	request(http.MethodPost, direct+"/members", bob.Token, map[string]any{"user_ids": []string{owner.User.ID}}, http.StatusForbidden, nil)
	request(http.MethodDelete, direct+"/members/"+bob.User.ID, bob.Token, nil, http.StatusBadRequest, nil)
	for _, missing := range []map[string]any{{}, {"pinned": nil}} {
		request(http.MethodPut, path+"/pin", bob.Token, missing, http.StatusBadRequest, nil)
	}
	request(http.MethodPut, path+"/pin", bob.Token, map[string]bool{"pinned": true}, http.StatusOK, nil)
	request(http.MethodPut, path+"/notification-pref", bob.Token, map[string]string{"preference": "mentions"}, http.StatusOK, nil)
	request(http.MethodGet, path, owner.Token, nil, http.StatusOK, &group)
	if group.Pinned || group.Muted || (group.NotificationPref != nil && *group.NotificationPref == "mentions") {
		t.Fatal("other account inherited preferences")
	}
	request(http.MethodDelete, path+"/members/"+owner.User.ID, owner.Token, nil, http.StatusForbidden, nil)
	exec(`INSERT INTO conversation_members (conversation_id, member_kind, member_id, role, joined_at) VALUES (?, 'agent', ?, 'agent', 1)`, group.ID, bob.User.ID)
	request(http.MethodDelete, path+"/members/"+bob.User.ID, owner.Token, nil, http.StatusBadRequest, nil)
	var receipt struct {
		Kind   string `json:"member_kind"`
		Member string `json:"member_id"`
		Group  string `json:"conversation_id"`
	}
	request(http.MethodDelete, path+"/members/"+bob.User.ID, bob.Token, nil, http.StatusOK, &receipt)
	if receipt.Kind != "user" || receipt.Member != bob.User.ID || receipt.Group != group.ID {
		t.Fatalf("wrong leave receipt: %+v", receipt)
	}
	for _, err := range []error{
		st.UpdateReadAck(t.Context(), group.ID, protocol.PrincipalKindUser, bob.User.ID, 1),
		st.SetConversationPinned(t.Context(), group.ID, protocol.PrincipalKindUser, bob.User.ID, true, 2),
		st.SetConversationNotificationPref(t.Context(), group.ID, protocol.PrincipalKindUser, bob.User.ID, "all", 3),
	} {
		if err == nil {
			t.Fatal("late personal state write recreated a removed member")
		}
	}
	request(http.MethodGet, path, bob.Token, nil, http.StatusForbidden, nil)
	request(http.MethodGet, path, owner.Token, nil, http.StatusOK, &group)
	hasAgent := false
	for _, member := range group.Members {
		if member.MemberID == bob.User.ID {
			if member.MemberKind == "user" {
				t.Fatal("removed member returned")
			}
			hasAgent = member.MemberKind == "agent"
		}
	}
	if !hasAgent {
		t.Fatal("self-removal also deleted the same-ID agent")
	}
	request(http.MethodDelete, path+"/members/"+bob.User.ID+"?kind=agent", eve.Token, nil, http.StatusForbidden, nil)
	request(http.MethodDelete, path+"/members/"+bob.User.ID+"?kind=agent", owner.Token, nil, http.StatusOK, &receipt)
	if receipt.Kind != "agent" || receipt.Member != bob.User.ID || receipt.Group != group.ID {
		t.Fatalf("wrong removal receipt: %+v", receipt)
	}
	request(http.MethodDelete, path+"/members/"+bob.User.ID+"?kind=agent", owner.Token, nil, http.StatusNotFound, nil)
	request(http.MethodDelete, path, owner.Token, nil, http.StatusOK, nil)
	request(http.MethodDelete, path, owner.Token, nil, http.StatusNotFound, nil)
}
