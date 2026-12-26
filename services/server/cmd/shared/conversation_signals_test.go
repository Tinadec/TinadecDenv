package shared_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"

	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/cmd/shared"
	"tinadec.dev/denv/server/internal/protocol"
)

type conversationSignalsUser struct {
	ID string `json:"id"`
}

type conversationSignalsAccount struct {
	AccessToken string                  `json:"access_token"`
	User        conversationSignalsUser `json:"user"`
}

type conversationSignalsWorkspace struct {
	db        *sql.DB
	baseURL   string
	channelID string
	owner     conversationSignalsAccount
}

type conversationSignalsEvent struct {
	frame protocol.Frame
	env   protocol.WireEnvelope
}

type conversationSignalsPreference struct {
	ChannelID      string `json:"channel_id"`
	ConversationID string `json:"conversation_id"`
	UserID         string `json:"user_id"`
	Pinned         *bool  `json:"pinned"`
	Preference     string `json:"preference"`
}

type conversationSignalsDeleted struct {
	ChannelID      string `json:"channel_id"`
	ConversationID string `json:"conversation_id"`
}

func setupConversationSignals(t *testing.T) conversationSignalsWorkspace {
	t.Helper()
	dir := t.TempDir()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv, st, ts := buildFreshSelfhost(t, filepath.Join(dir, "conversation_signals.db"), dir, pub)
	t.Cleanup(func() {
		ts.Close()
		_ = srv.Close()
		_ = st.Close()

	})
	var initResp struct {
		AccessToken string                  `json:"access_token"`
		User        conversationSignalsUser `json:"user"`
		Channel     struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	conversationSignalsRequest(t, http.MethodPost, ts.URL+"/api/v1/setup/init", "", map[string]any{
		"workspace_name":      "Conversation Signals",
		"admin_handle":        "owner",
		"admin_email":         "owner@signals.test",
		"admin_password":      "Password123!",
		"admin_display_name":  "Signals Owner",
		"registration_policy": "open",
	}, http.StatusCreated, &initResp)
	if initResp.AccessToken == "" || initResp.User.ID == "" || initResp.Channel.ID == "" {
		t.Fatal("setup/init returned incomplete owner state")
	}
	return conversationSignalsWorkspace{
		db:        st.DB(),
		baseURL:   ts.URL,
		channelID: initResp.Channel.ID,
		owner: conversationSignalsAccount{
			AccessToken: initResp.AccessToken,
			User:        initResp.User,
		},
	}
}

// conversationSignalsRequest never logs response bodies or credentials.
func conversationSignalsRequest(t *testing.T, method, url, token string, payload any, wantStatus int, dst any) {
	t.Helper()
	status, body, _ := doJSONReq(t, method, url, token, nil, payload)
	if status != wantStatus {
		t.Fatalf("%s %s: want status %d, got %d", method, url, wantStatus, status)
	}
	if dst != nil {
		if err := json.Unmarshal(body, dst); err != nil {
			t.Fatalf("%s %s: decode response: %v", method, url, err)
		}
	}
}

func conversationSignalsRegister(t *testing.T, baseURL, handle string) conversationSignalsAccount {
	t.Helper()
	var acct conversationSignalsAccount
	conversationSignalsRequest(t, http.MethodPost, baseURL+"/api/v1/auth/register", "", map[string]any{
		"handle":       handle,
		"email":        handle + "@signals.test",
		"display_name": handle,
		"password":     "Password123!",
	}, http.StatusCreated, &acct)
	if acct.AccessToken == "" || acct.User.ID == "" {
		t.Fatal("auth/register returned incomplete account")
	}
	return acct
}

func conversationSignalsLogin(t *testing.T, baseURL, handle string) conversationSignalsAccount {
	t.Helper()
	var acct conversationSignalsAccount
	conversationSignalsRequest(t, http.MethodPost, baseURL+"/api/v1/auth/login", "", map[string]any{
		"identifier": handle,
		"password":   "Password123!",
	}, http.StatusOK, &acct)
	if acct.AccessToken == "" || acct.User.ID == "" {
		t.Fatal("auth/login returned incomplete account")
	}
	return acct
}

func conversationSignalsCreateConversation(t *testing.T, ws conversationSignalsWorkspace, token string, payload map[string]any) shared.ConversationDetailDTO {
	t.Helper()
	var detail shared.ConversationDetailDTO
	conversationSignalsRequest(t, http.MethodPost, ws.baseURL+"/api/v1/conversations", token, payload, http.StatusCreated, &detail)
	if detail.ID == "" {
		t.Fatal("created conversation has empty id")
	}
	return detail
}

func conversationSignalsConnect(t *testing.T, ws conversationSignalsWorkspace, acct conversationSignalsAccount, deviceID string) *websocket.Conn {
	t.Helper()
	conn, _ := dialWSAndHello(t, ws.baseURL, acct.AccessToken, ws.channelID, deviceID, protocol.DeviceRoleViewer)
	return conn
}

func conversationSignalsReadUntil(t *testing.T, conn *websocket.Conn, what string, match func(conversationSignalsEvent) bool) []conversationSignalsEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var seen []conversationSignalsEvent
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			ops := make([]string, 0, len(seen))
			for _, ev := range seen {
				ops = append(ops, ev.env.Op)
			}
			t.Fatalf("waiting for %s: %v (ops seen: %s)", what, err, strings.Join(ops, ","))
		}
		frame, env, err := decodeEnvelopeFrame(raw)
		if err != nil {
			continue
		}
		ev := conversationSignalsEvent{frame: frame, env: env}
		seen = append(seen, ev)
		if match(ev) {
			return seen
		}
	}
}

func conversationSignalsUpdatedMatcher(convID, title string) func(conversationSignalsEvent) bool {
	return func(ev conversationSignalsEvent) bool {
		if ev.env.Op != "conversation.updated" || ev.frame.ChannelID != protocol.WireChannelSignal {
			return false
		}
		var payload struct {
			Conversation struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"conversation"`
		}
		if err := json.Unmarshal(ev.env.Data, &payload); err != nil {
			return false
		}
		return payload.Conversation.ID == convID && payload.Conversation.Title == title
	}
}

func TestConversationSignalsPreferenceCrossSessionAndUserIsolation(t *testing.T) {
	env := setupConversationSignals(t)
	bob := conversationSignalsRegister(t, env.baseURL, "signals_bob_pref")
	ownerSecond := conversationSignalsLogin(t, env.baseURL, "owner")
	conv := conversationSignalsCreateConversation(t, env, env.owner.AccessToken, map[string]any{
		"title":      "Preference Signals",
		"visibility": "members",
	})

	ownerOtherWS := conversationSignalsConnect(t, env, ownerSecond, "dev_signals_owner_second")
	bobWS := conversationSignalsConnect(t, env, bob, "dev_signals_bob_pref")

	conversationSignalsRequest(t, http.MethodPut, env.baseURL+"/api/v1/conversations/"+conv.ID+"/pin", env.owner.AccessToken, map[string]any{"pinned": true}, http.StatusOK, nil)
	conversationSignalsRequest(t, http.MethodPut, env.baseURL+"/api/v1/conversations/"+conv.ID+"/notification-pref", env.owner.AccessToken, map[string]any{"preference": "muted"}, http.StatusOK, nil)

	// A subsequent shared conversation update is a deterministic barrier: every
	// member receives it only after both preference writes were processed.
	barrierTitle := "Preference Barrier"
	conversationSignalsRequest(t, http.MethodPatch, env.baseURL+"/api/v1/conversations/"+conv.ID, env.owner.AccessToken, map[string]any{"title": barrierTitle}, http.StatusOK, nil)

	ownerSeen := conversationSignalsReadUntil(t, ownerOtherWS, "same-account conversation.preference", conversationSignalsUpdatedMatcher(conv.ID, barrierTitle))
	pinSignals, prefSignals := 0, 0
	for _, ev := range ownerSeen {
		if ev.env.Op != "conversation.preference" {
			continue
		}
		if ev.frame.ChannelID != protocol.WireChannelSignal {
			t.Fatalf("conversation.preference arrived on wire channel %d", ev.frame.ChannelID)
		}
		var payload conversationSignalsPreference
		if err := json.Unmarshal(ev.env.Data, &payload); err != nil {
			t.Fatalf("decode conversation.preference: %v", err)
		}
		if payload.ChannelID != env.channelID || payload.ConversationID != conv.ID || payload.UserID != env.owner.User.ID {
			t.Fatalf("conversation.preference routed incorrectly: channel=%q conversation=%q user=%q", payload.ChannelID, payload.ConversationID, payload.UserID)
		}
		switch {
		case payload.Pinned != nil:
			if !*payload.Pinned || payload.Preference != "" {
				t.Fatalf("unexpected pin preference payload: pinned=%v preference=%q", *payload.Pinned, payload.Preference)
			}
			pinSignals++
		case payload.Preference != "":
			if payload.Preference != "muted" {
				t.Fatalf("unexpected notification preference: %q", payload.Preference)
			}
			prefSignals++
		}
	}
	if pinSignals != 1 || prefSignals != 1 {
		t.Fatalf("same-account other session expected one pin and one notification preference signal, got pin=%d preference=%d", pinSignals, prefSignals)
	}

	bobSeen := conversationSignalsReadUntil(t, bobWS, "public conversation update barrier", conversationSignalsUpdatedMatcher(conv.ID, barrierTitle))
	for _, ev := range bobSeen {
		if ev.env.Op == "conversation.preference" {
			t.Fatal("other user's session received personal conversation.preference")
		}
	}
}

func TestConversationDeletionsHTTP(t *testing.T) {
	env := setupConversationSignals(t)
	base := env.baseURL + "/api/v1/"
	endpoint := base + "conversation-deletions"
	owner := env.owner.AccessToken
	reader := conversationSignalsRegister(t, env.baseURL, "deletion_reader")
	guest := conversationSignalsRegister(t, env.baseURL, "deletion_guest")
	conversationSignalsRequest(t, http.MethodPatch, base+"admin/members/"+guest.User.ID, owner, map[string]string{"base_role": "guest"}, http.StatusOK, nil)
	private := conversationSignalsCreateConversation(t, env, owner, map[string]any{
		"title": "Private", "kind": "group", "visibility": "private",
		"member_refs": []map[string]string{{"kind": "user", "id": reader.User.ID}},
	}).ID
	public := conversationSignalsCreateConversation(t, env, owner, map[string]any{
		"title": "Channel", "kind": "group", "visibility": "members",
	}).ID
	outsider := conversationSignalsRegister(t, env.baseURL, "deletion_outsider")
	policy := base + "guests/" + guest.User.ID + "/visibility"
	grant := func(ids ...string) {
		t.Helper()
		conversationSignalsRequest(t, http.MethodPut, policy, owner, map[string]any{"conversation_ids": ids}, http.StatusOK, nil)
	}
	check := func(account conversationSignalsAccount, query string, want ...string) {
		t.Helper()
		var got struct {
			ChannelID string   `json:"channel_id"`
			UserID    string   `json:"user_id"`
			IDs       []string `json:"conversation_ids"`
		}
		conversationSignalsRequest(t, http.MethodGet, endpoint+query, account.AccessToken, nil, http.StatusOK, &got)
		slices.Sort(want)
		slices.Sort(got.IDs)
		if got.ChannelID != env.channelID || got.UserID != account.User.ID || got.IDs == nil || !slices.Equal(got.IDs, want) {
			t.Fatalf("deletions for %s: got %+v, want %v in %s", account.User.ID, got, want, env.channelID)
		}
	}
	one := "?conversation_id=" + private
	both := one + "&conversation_id=" + public
	limit := one + strings.Repeat("&conversation_id=missing", 63)
	conversationSignalsRequest(t, http.MethodGet, endpoint+one, "", nil, http.StatusUnauthorized, nil)
	for _, query := range []string{"", "?conversation_id=", one + "&conversation_id=%20", limit + "&conversation_id=missing"} {
		conversationSignalsRequest(t, http.MethodGet, endpoint+query, owner, nil, http.StatusBadRequest, nil)
	}
	grant(private, public)
	conversationSignalsRequest(t, http.MethodPut, base+"conversations/"+public+"/pin", guest.AccessToken, map[string]bool{"pinned": true}, http.StatusOK, nil)
	grant(private)
	conversationSignalsRequest(t, http.MethodPatch, base+"conversations/"+private, owner, map[string]bool{"archived": true}, http.StatusOK, nil)
	check(guest, both)
	check(reader, both)
	var count int
	if err := env.db.QueryRow(`SELECT count(*) FROM conversation_deletions`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("archive or revocation created evidence: %d, err=%v", count, err)
	}
	for _, id := range []string{private, public} {
		conversationSignalsRequest(t, http.MethodDelete, base+"conversations/"+id, owner, nil, http.StatusOK, nil)
	}
	if _, err := env.db.Exec(`INSERT INTO conversation_deletions (channel_id,user_id,conversation_id) VALUES ('other',?,'foreign')`, reader.User.ID); err != nil {
		t.Fatal(err)
	}
	check(env.owner, both, private, public)
	check(reader, both+"&conversation_id=foreign&conversation_id="+private, private, public)
	check(reader, limit, private)
	check(guest, both, private)
	check(outsider, both+"&user_id="+reader.User.ID, public)
	check(outsider, one)
	if _, err := env.db.Exec(`INSERT INTO conversations (id,channel_id,kind,title,visibility,created_by,created_at,updated_at)
		VALUES (?,?,'group','Reused','private',?,1,1)`, private, env.channelID, env.owner.User.ID); err != nil {
		t.Fatal(err)
	}
	check(reader, both, public)
}

func TestConversationDeletionsRollback(t *testing.T) {
	env := setupConversationSignals(t)
	base := env.baseURL + "/api/v1/"
	owner := env.owner.AccessToken
	guest := conversationSignalsRegister(t, env.baseURL, "rollback_guest")
	conversationSignalsRequest(t, http.MethodPatch, base+"admin/members/"+guest.User.ID, owner, map[string]string{"base_role": "guest"}, http.StatusOK, nil)
	id := conversationSignalsCreateConversation(t, env, owner, map[string]any{"title": "Rollback", "kind": "group", "visibility": "private"}).ID
	conversationSignalsRequest(t, http.MethodPut, base+"guests/"+guest.User.ID+"/visibility", owner, map[string]any{"conversation_ids": []string{id}}, http.StatusOK, nil)
	ownerWS := conversationSignalsConnect(t, env, env.owner, "dev_rollback_owner")
	for _, event := range []string{"INSERT ON conversation_deletions", "DELETE ON conversations"} {
		if _, err := env.db.Exec(`CREATE TRIGGER fail_dissolve BEFORE ` + event + ` BEGIN SELECT RAISE(ABORT, 'failed dissolve'); END`); err != nil {
			t.Fatal(err)
		}
		conversationSignalsRequest(t, http.MethodDelete, base+"conversations/"+id, owner, nil, http.StatusInternalServerError, nil)
		if _, err := env.db.Exec(`DROP TRIGGER fail_dissolve`); err != nil {
			t.Fatal(err)
		}
		conversationSignalsRequest(t, http.MethodGet, base+"conversations/"+id, guest.AccessToken, nil, http.StatusOK, nil)
		var count int
		if err := env.db.QueryRow(`SELECT count(*) FROM conversation_deletions WHERE conversation_id=?`, id).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s left deletion evidence: %d, err=%v", event, count, err)
		}
		conversationSignalsRequest(t, http.MethodPatch, base+"conversations/"+id, owner, map[string]string{"title": event}, http.StatusOK, nil)
		for _, ev := range conversationSignalsReadUntil(t, ownerWS, "rollback barrier", conversationSignalsUpdatedMatcher(id, event)) {
			if ev.env.Op == "conversation.deleted" {
				t.Fatalf("%s notified online readers despite rollback", event)
			}
		}
	}
}

func TestConversationSignalsPrivateGroupDissolveNotifiesMembers(t *testing.T) {
	env := setupConversationSignals(t)
	bob := conversationSignalsRegister(t, env.baseURL, "signals_bob_del")
	eve := conversationSignalsRegister(t, env.baseURL, "signals_eve_del")
	publicConv := conversationSignalsCreateConversation(t, env, env.owner.AccessToken, map[string]any{
		"title":      "Dissolve Barrier",
		"visibility": "members",
	})
	group := conversationSignalsCreateConversation(t, env, env.owner.AccessToken, map[string]any{
		"kind":        "group",
		"title":       "Private Signals Group",
		"visibility":  "private",
		"member_refs": []map[string]string{{"kind": "user", "id": bob.User.ID}},
	})
	if group.Visibility != protocol.ConversationVisibilityPrivate {
		t.Fatalf("expected private group, got visibility=%q", group.Visibility)
	}
	memberIDs := map[string]bool{}
	for _, m := range group.Members {
		if m.MemberKind == "user" {
			memberIDs[m.MemberID] = true
		}
	}
	if len(memberIDs) != 2 || !memberIDs[env.owner.User.ID] || !memberIDs[bob.User.ID] || memberIDs[eve.User.ID] {
		t.Fatalf("unexpected private group membership: %+v", group.Members)
	}

	guest := conversationSignalsRegister(t, env.baseURL, "signals_revoked_del")
	base := env.baseURL + "/api/v1/"
	conversationSignalsRequest(t, http.MethodPatch, base+"admin/members/"+guest.User.ID, env.owner.AccessToken, map[string]string{"base_role": "guest"}, http.StatusOK, nil)
	for _, ids := range [][]string{{publicConv.ID, group.ID}, {publicConv.ID}} {
		conversationSignalsRequest(t, http.MethodPut, base+"guests/"+guest.User.ID+"/visibility", env.owner.AccessToken, map[string]any{"conversation_ids": ids}, http.StatusOK, nil)
	}
	guestWS := conversationSignalsConnect(t, env, guest, "dev_signals_revoked_del")
	ownerWS := conversationSignalsConnect(t, env, env.owner, "dev_signals_owner_del")
	bobWS := conversationSignalsConnect(t, env, bob, "dev_signals_bob_del")
	eveWS := conversationSignalsConnect(t, env, eve, "dev_signals_eve_del")

	conversationSignalsRequest(t, http.MethodDelete, env.baseURL+"/api/v1/conversations/"+group.ID, env.owner.AccessToken, nil, http.StatusOK, nil)

	// Every connection can see the barrier, including the revoked guest.
	barrierTitle := "Dissolve Barrier Updated"
	conversationSignalsRequest(t, http.MethodPatch, env.baseURL+"/api/v1/conversations/"+publicConv.ID, env.owner.AccessToken, map[string]any{"title": barrierTitle}, http.StatusOK, nil)

	for _, tc := range []struct {
		name string
		conn *websocket.Conn
	}{
		{"owner", ownerWS},
		{"member", bobWS},
	} {
		seen := conversationSignalsReadUntil(t, tc.conn, "conversation.deleted for "+tc.name, conversationSignalsUpdatedMatcher(publicConv.ID, barrierTitle))
		deleted := 0
		for _, ev := range seen {
			if ev.env.Op != "conversation.deleted" {
				continue
			}
			if ev.frame.ChannelID != protocol.WireChannelSignal {
				t.Fatalf("conversation.deleted arrived on wire channel %d", ev.frame.ChannelID)
			}
			var payload conversationSignalsDeleted
			if err := json.Unmarshal(ev.env.Data, &payload); err != nil {
				t.Fatalf("decode conversation.deleted: %v", err)
			}
			if payload.ChannelID != env.channelID || payload.ConversationID != group.ID {
				t.Fatalf("conversation.deleted routed incorrectly: channel=%q conversation=%q", payload.ChannelID, payload.ConversationID)
			}
			deleted++
		}
		if deleted != 1 {
			t.Fatalf("%s expected exactly one conversation.deleted before barrier, got %d", tc.name, deleted)
		}
	}

	for name, conn := range map[string]*websocket.Conn{"non-member": eveWS, "revoked guest": guestWS} {
		seen := conversationSignalsReadUntil(t, conn, "public update barrier for "+name, conversationSignalsUpdatedMatcher(publicConv.ID, barrierTitle))
		for _, ev := range seen {
			if ev.env.Op == "conversation.deleted" {
				t.Fatalf("%s received private group conversation.deleted", name)
			}
		}
	}
}

func TestConversationSignalsGuestVisibilityAndLeave(t *testing.T) {
	env := setupConversationSignals(t)
	guest := conversationSignalsRegister(t, env.baseURL, "signals_visitor")
	base := env.baseURL + "/api/v1/"
	owner := env.owner.AccessToken
	conversationSignalsRequest(t, http.MethodPatch, base+"admin/members/"+guest.User.ID, owner, map[string]string{"base_role": "guest"}, http.StatusOK, nil)
	group := conversationSignalsCreateConversation(t, env, owner, map[string]any{
		"title": "Guest Changes", "kind": "group", "visibility": "private",
	})
	url := base + "conversations/" + group.ID
	policy := base + "guests/" + guest.User.ID + "/visibility"
	ownerWS := conversationSignalsConnect(t, env, env.owner, "dev_owner_guest_updates")
	guestWS := conversationSignalsConnect(t, env, guest, "dev_visitor_updates")
	expect := func(conn *websocket.Conn, op string) {
		t.Helper()
		conversationSignalsReadUntil(t, conn, op, func(ev conversationSignalsEvent) bool {
			if ev.env.Op != op || ev.frame.ChannelID != protocol.WireChannelSignal {
				return false
			}
			var data conversationSignalsPreference
			return json.Unmarshal(ev.env.Data, &data) == nil && data.ChannelID == env.channelID && data.ConversationID == group.ID &&
				(op != "conversation.membership_removed" || data.UserID == guest.User.ID)
		})
	}
	roster := func(want int) {
		t.Helper()
		var detail shared.ConversationDetailDTO
		conversationSignalsRequest(t, http.MethodGet, url, owner, nil, http.StatusOK, &detail)
		seen := false
		for _, member := range detail.Members {
			if member.MemberKind == "user" && member.MemberID == guest.User.ID && member.Role == "guest" {
				seen = true
			}
		}
		if seen != (want == 2) || len(detail.Members) != want {
			t.Fatalf("guest in roster: %t, count: %d, want %d", seen, len(detail.Members), want)
		}
		var directory struct{ Items []shared.AdminConversationDTO }
		conversationSignalsRequest(t, http.MethodGet, base+"admin/conversations", owner, nil, http.StatusOK, &directory)
		for _, c := range directory.Items {
			if c.ID == group.ID && c.MemberCount == want {
				return
			}
		}
		t.Fatalf("admin count disagrees with roster: want %d", want)
	}
	grant := func(ids ...string) {
		t.Helper()
		conversationSignalsRequest(t, http.MethodPut, policy, owner, map[string]any{"conversation_ids": ids}, http.StatusOK, nil)
		expect(ownerWS, "conversation.members_changed")
		if len(ids) == 0 {
			expect(guestWS, "conversation.membership_removed")
		} else {
			expect(guestWS, "conversation.members_changed")
		}
	}
	grant(group.ID)
	roster(2)
	target := url + "/members/" + guest.User.ID + "?kind=user"
	conversationSignalsRequest(t, http.MethodDelete, target, owner, nil, http.StatusConflict, nil)
	conversationSignalsRequest(t, http.MethodPut, url+"/pin", guest.AccessToken, map[string]bool{"pinned": true}, http.StatusOK, nil)
	grant()
	roster(1)
	conversationSignalsRequest(t, http.MethodGet, url, guest.AccessToken, nil, http.StatusForbidden, nil)
	grant(group.ID)
	var restored shared.ConversationDetailDTO
	conversationSignalsRequest(t, http.MethodGet, url, guest.AccessToken, nil, http.StatusOK, &restored)
	if !restored.Pinned {
		t.Fatal("temporary revocation lost the guest's personal state")
	}
	conversationSignalsRequest(t, http.MethodDelete, target, guest.AccessToken, nil, http.StatusOK, nil)
	expect(ownerWS, "conversation.members_changed")
	expect(guestWS, "conversation.membership_removed")
	roster(1)
	var saved protocol.GuestVisibilityDto
	conversationSignalsRequest(t, http.MethodGet, policy, owner, nil, http.StatusOK, &saved)
	if len(saved.ConversationIds) != 0 {
		t.Fatal("guest leave retained access via their whitelist")
	}
	grant(group.ID)
	conversationSignalsRequest(t, http.MethodDelete, url, owner, nil, http.StatusOK, nil)
	expect(guestWS, "conversation.deleted")
	saved = protocol.GuestVisibilityDto{}
	conversationSignalsRequest(t, http.MethodGet, policy, owner, nil, http.StatusOK, &saved)
	if len(saved.ConversationIds) != 0 {
		t.Fatal("dissolved group retained an orphan grant")
	}
}

func TestConversationSignalsSharedMetadataOmitsInitiatorPersonalState(t *testing.T) {
	env := setupConversationSignals(t)
	bob := conversationSignalsRegister(t, env.baseURL, "signals_bob_meta")
	conv := conversationSignalsCreateConversation(t, env, env.owner.AccessToken, map[string]any{
		"title":      "Shared Metadata",
		"visibility": "members",
	})

	var msg protocol.MessageDto
	conversationSignalsRequest(t, http.MethodPost, env.baseURL+"/api/v1/conversations/"+conv.ID+"/messages", env.owner.AccessToken, map[string]any{
		"client_msg_id": "signals_meta_seq_1",
		"body_text":     "shared metadata seq",
	}, http.StatusCreated, &msg)
	if msg.Seq <= 0 {
		t.Fatalf("expected positive message seq, got %d", msg.Seq)
	}
	conversationSignalsRequest(t, http.MethodPost, env.baseURL+"/api/v1/conversations/"+conv.ID+"/read-ack", env.owner.AccessToken, map[string]any{"read_seq": msg.Seq}, http.StatusOK, nil)
	conversationSignalsRequest(t, http.MethodPut, env.baseURL+"/api/v1/conversations/"+conv.ID+"/pin", env.owner.AccessToken, map[string]any{"pinned": true}, http.StatusOK, nil)
	conversationSignalsRequest(t, http.MethodPut, env.baseURL+"/api/v1/conversations/"+conv.ID+"/notification-pref", env.owner.AccessToken, map[string]any{"preference": "muted"}, http.StatusOK, nil)

	var ownerView shared.ConversationDetailDTO
	conversationSignalsRequest(t, http.MethodGet, env.baseURL+"/api/v1/conversations/"+conv.ID, env.owner.AccessToken, nil, http.StatusOK, &ownerView)
	if ownerView.ReadSeq != msg.Seq || !ownerView.Pinned || !ownerView.Muted || ownerView.NotificationPref == nil || *ownerView.NotificationPref != "muted" {
		t.Fatalf("initiator state was not established: read_seq=%d pinned=%v muted=%v has_pref=%v", ownerView.ReadSeq, ownerView.Pinned, ownerView.Muted, ownerView.NotificationPref != nil)
	}

	bobWS := conversationSignalsConnect(t, env, bob, "dev_signals_bob_meta")
	newTitle := "Shared Metadata Updated"
	var actorView shared.ConversationDetailDTO
	conversationSignalsRequest(t, http.MethodPatch, env.baseURL+"/api/v1/conversations/"+conv.ID, env.owner.AccessToken, map[string]any{"title": newTitle}, http.StatusOK, &actorView)
	if actorView.ReadSeq != msg.Seq || !actorView.Pinned || !actorView.Muted || actorView.NotificationPref == nil || *actorView.NotificationPref != "muted" {
		t.Fatalf("PATCH actor response lost personal state: read_seq=%d pinned=%v muted=%v has_pref=%v", actorView.ReadSeq, actorView.Pinned, actorView.Muted, actorView.NotificationPref != nil)
	}

	seen := conversationSignalsReadUntil(t, bobWS, "shared conversation.updated", conversationSignalsUpdatedMatcher(conv.ID, newTitle))
	var sharedEvent *conversationSignalsEvent
	for i := range seen {
		if conversationSignalsUpdatedMatcher(conv.ID, newTitle)(seen[i]) {
			sharedEvent = &seen[i]
		}
	}
	if sharedEvent == nil {
		t.Fatal("shared conversation.updated event not observed")
	}
	if sharedEvent.frame.ChannelID != protocol.WireChannelSignal {
		t.Fatalf("conversation.updated arrived on wire channel %d", sharedEvent.frame.ChannelID)
	}
	var payload struct {
		Conversation map[string]json.RawMessage `json:"conversation"`
	}
	if err := json.Unmarshal(sharedEvent.env.Data, &payload); err != nil {
		t.Fatalf("decode conversation.updated payload: %v", err)
	}
	convRaw := payload.Conversation
	var gotID, gotTitle string
	if err := json.Unmarshal(convRaw["id"], &gotID); err != nil || gotID != conv.ID {
		t.Fatalf("shared conversation id mismatch: got %q want %q", gotID, conv.ID)
	}
	if err := json.Unmarshal(convRaw["title"], &gotTitle); err != nil || gotTitle != newTitle {
		t.Fatalf("shared conversation title mismatch: got %q want %q", gotTitle, newTitle)
	}
	for _, field := range []string{"pinned", "muted"} {
		raw, ok := convRaw[field]
		if !ok {
			continue
		}
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil || value {
			t.Fatalf("shared metadata exposed initiator %s: %s", field, string(raw))
		}
	}
	for _, field := range []string{"read_seq", "mention_unread"} {
		raw, ok := convRaw[field]
		if !ok {
			continue
		}
		var value int64
		if err := json.Unmarshal(raw, &value); err != nil || value != 0 {
			t.Fatalf("shared metadata exposed initiator %s: %s", field, string(raw))
		}
	}
	if raw, ok := convRaw["notification_pref"]; ok && string(raw) != "null" {
		t.Fatalf("shared metadata exposed initiator notification_pref: %s", string(raw))
	}
}
