package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func refreshedGroupModel(t *testing.T, handler http.HandlerFunc) *AppModel {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/official/my-channels":
			fmt.Fprint(w, `{"member_channels":[{"id":"chn_one","host_mode":"official"}]}`)
		case "/api/v1/conversations", "/api/v1/conversation-deletions", "/api/v1/conversations/cnv_eng/pin",
			"/api/v1/conversations/cnv_eng/notification-pref", "/api/v1/conversations/cnv_eng/read-ack", "/api/v1/directory/members":
			handler(w, r)
		default:
			fmt.Fprint(w, `{"items":[]}`)
		}
	}))
	t.Cleanup(server.Close)
	m, _ := groupModel(t, server.URL)
	m.postToUI = func(fn func()) { fn() }
	m.showConversation("cnv_other")
	return m
}

func TestWorkspaceRejoinRetiresPendingRequestsOnlyOnSuccessfulOmission(t *testing.T) {
	for _, pref := range []conversationChange{conversationPin, conversationNotifications} {
		t.Run(fmt.Sprint(pref), func(t *testing.T) {
			var phase atomic.Int32
			m := refreshedGroupModel(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/conversations/cnv_eng/pin":
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","pinned":true}`)
				case "/api/v1/conversations/cnv_eng/notification-pref":
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","preference":"muted","muted":true}`)
				case "/api/v1/conversations/cnv_eng/read-ack":
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","read_seq":7}`)
				case "/api/v1/conversations":
					switch phase.Add(1) {
					case 1:
						http.Error(w, "offline", http.StatusServiceUnavailable)
					case 2:
						fmt.Fprint(w, `{"items":[{"id":"cnv_other"}]}`)
					default:
						fmt.Fprint(w, `{"items":[{"id":"cnv_other"},{"id":"cnv_eng","kind":"group","last_seq":9,"read_seq":3,"notification_pref":"mentions"}]}`)
					}
				case "/api/v1/conversation-deletions":
					http.NotFound(w, r)
				default:
					fmt.Fprint(w, `{"items":[]}`)
				}
			})
			const id = "cnv_eng"
			if _, err := m.localStore.QueueDraft(id, core.OutboxItem{ConvID: id, SenderID: m.SelfUser.ID, Body: "unsent"}); err != nil {
				t.Fatal(err)
			}
			m.localStore.SaveDraft(id, "draft")
			pending := make(chan func(), 2)
			post := m.postToUI
			m.postToUI = func(fn func()) { pending <- fn }
			m.updatePreference(id, pref, "muted")
			m.markConversationRead(id)
			var late [2]func()
			for i := range late {
				select {
				case late[i] = <-pending:
				case <-time.After(3 * time.Second):
					t.Fatal("missing preference or read callback")
				}
			}
			m.postToUI = post
			m.RefreshWorkspaceSync(t.Context())
			if m.conversation(id) == nil || len(m.queuedReads) == 0 || len(m.preferenceBusy) == 0 {
				t.Fatal("a failed list invalidated the current membership")
			}
			m.RefreshWorkspaceSync(t.Context())
			if m.conversation(id) != nil || m.localStore.Draft(id) != "draft" {
				t.Fatal("missing group stayed visible or lost a draft")
			}
			m.RefreshWorkspaceSync(t.Context())
			for _, ack := range late {
				ack()
			}
			check := func(c *protocol.ConversationDto) {
				t.Helper()
				if c == nil || c.Pinned || c.Muted || notificationLevel(*c) != "mentions" || c.ReadSeq != 3 {
					t.Fatalf("stale response replaced rejoined state: %+v", c)
				}
			}
			check(m.conversation(id))
			cold := core.NewLocalStore(m.cacheDir).SwitchScope(m.scopeKeyLocked())
			if cold.Drafts[id] != "draft" || len(cold.Outbox) != 1 || cold.Outbox[0].Body != "unsent" {
				t.Fatal("temporary omission discarded unsent data")
			}
			idx := slices.IndexFunc(cold.Conversations, func(c protocol.ConversationDto) bool { return c.ID == id })
			if idx < 0 {
				t.Fatal("rejoined conversation missing after restart")
			}
			check(&cold.Conversations[idx])
		})
	}
}

// Keep worker callbacks off MyGO's frame stack. As with RunOnMain, a
// worker can use the result of its callback as soon as post returns.
func testUIQueue(ctx context.Context) (func(func()), <-chan func()) {
	calls := make(chan func())
	post := func(fn func()) {
		done := make(chan struct{})
		select {
		case calls <- func() { fn(); close(done) }:
		case <-ctx.Done():
			return
		}
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return post, calls
}

func TestWorkspaceInvitationDuringReconnectRefreshesOnce(t *testing.T) {
	var lists atomic.Int32
	m := refreshedGroupModel(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/conversations" {
			if lists.Add(1) == 1 {
				fmt.Fprint(w, `{"items":[{"id":"cnv_other"}]}`)
			} else {
				fmt.Fprint(w, `{"items":[{"id":"cnv_other"},{"id":"cnv_eng","title":"Rejoined"}]}`)
			}
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	})
	if _, err := m.localStore.QueueDraft("cnv_eng", core.OutboxItem{ConvID: "cnv_eng", SenderID: m.SelfUser.ID, Body: "send later"}); err != nil {
		t.Fatal(err)
	}
	post, calls := testUIQueue(m.bgCtx)
	m.postToUI = post
	m.handleWireStatus(false)
	m.handleWireStatus(true)
	injected := false
	deadline := time.After(5 * time.Second)
	for {
		select {
		case fn := <-calls:
			if !injected && m.listLoading && lists.Load() == 1 {
				if m.conversation("cnv_eng") == nil {
					t.Fatal("old list was already applied")
				}
				for range 3 {
					m.handleWireEvent(sdk.WireEvent{Op: "conversation.members_changed", Data: json.RawMessage(`{"channel_id":"chn_one","conversation_id":"cnv_eng"}`)})
				}
				injected = true
			}
			fn()
			if c := m.conversation("cnv_eng"); c != nil && c.Title == "Rejoined" {
				if !injected || lists.Load() != 2 || len(m.localStore.OutboxMapForConv(c.ID)) != 1 {
					t.Fatalf("invitation not coalesced, or pending send lost: %d lists", lists.Load())
				}
				return
			}
		case <-deadline:
			t.Fatalf("did not recover on first connection, lists=%d injected=%v", lists.Load(), injected)
		}
	}
}

func TestWorkspaceOfflineDissolutionNeedsScopedProof(t *testing.T) {
	var lookup atomic.Int32
	m := refreshedGroupModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/conversations":
			fmt.Fprint(w, `{"items":[{"id":"cnv_other"},{"id":"archived","archived":true}]}`)
		case "/api/v1/conversation-deletions":
			ids := r.URL.Query()["conversation_id"]
			slices.Sort(ids)
			if !slices.Equal(ids, []string{"archived", "cnv_eng", "dissolved", "topic_only"}) {
				t.Errorf("unexpected deletion candidates: %v", ids)
			}
			if lookup.Add(1) == 1 {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"channel_id":"chn_one","user_id":"usr_ada","conversation_ids":["dissolved","topic_only"]}`)
		default:
			fmt.Fprint(w, `{"items":[]}`)
		}
	})
	for _, id := range []string{"cnv_eng", "archived", "dissolved", "dmc_friend"} {
		m.localStore.MergeMessages(id, []protocol.MessageDto{{ID: "cached", ConversationID: id, Seq: 1}}, false)
		if _, err := m.localStore.QueueDraft(id, core.OutboxItem{ConvID: id, SenderID: m.SelfUser.ID, Body: "unsent"}); err != nil {
			t.Fatal(err)
		}
		m.localStore.SaveDraft(id, "text")
		m.localStore.SaveDraft(core.ThreadDraftKey(id, "root"), "topic")
	}
	topic := core.ThreadDraftKey("topic_only", "unloaded")
	m.localStore.SaveDraft(topic, "topic")
	m.RefreshWorkspaceSync(t.Context())
	if lookup.Load() != 1 || m.localStore.Draft("dissolved") != "text" || len(m.localStore.OutboxMapForConv("dissolved")) != 1 {
		t.Fatal("missing endpoint discarded unconfirmed content")
	}
	m.hydrateWorkspace()
	m.RefreshWorkspaceSync(t.Context())
	cold := core.NewLocalStore(m.cacheDir).SwitchScope(m.scopeKeyLocked())
	if lookup.Load() != 2 || cold.Drafts["dissolved"] != "" || cold.Drafts[topic] != "" ||
		cold.Drafts[core.ThreadDraftKey("dissolved", "root")] != "" || len(cold.MessagesByConv["dissolved"]) != 0 || len(cold.Outbox) != 3 {
		t.Fatal("offline dissolution did not clear only its own local state")
	}
	for _, id := range []string{"cnv_eng", "archived", "dmc_friend"} {
		if cold.Drafts[id] != "text" || cold.Drafts[core.ThreadDraftKey(id, "root")] != "topic" ||
			len(cold.MessagesByConv[id]) != 1 || !slices.ContainsFunc(cold.Outbox, func(o core.OutboxItem) bool { return o.ConvID == id }) {
			t.Fatalf("unrelated or temporarily hidden data lost for %s", id)
		}
	}
}

func TestDesktopLoginRequiresAuthenticatedIdentity(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/official/handoff/exchange":
					fmt.Fprint(w, `{"user":{"id":"ada"},"access_token":"new-access","refresh_token":"new-refresh"}`)
				case "/api/v1/auth/me":
					w.WriteHeader(status)
					fmt.Fprint(w, `{"user":{"id":"different"}}`)
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer hub.Close()
			m := NewAppModel(Options{StatePath: "memory", CacheDir: t.TempDir(), OfficialURL: hub.URL})
			defer m.Close()
			if err := m.CompleteOfficialGitHubCodeSync(context.Background(), "one-time"); err == nil || m.Authenticated || m.SelfUser != nil || m.officialClient.AccessToken() != "" {
				t.Fatalf("unverified identity activated: err=%v auth=%v", err, m.Authenticated)
			}
		})
	}
}

func TestWorkspaceRolesAreScopedAndWireDowngradeWins(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/official/my-channels":
			fmt.Fprint(w, `{"member_channels":[{"id":"cloud","host_mode":"official"}]}`)
		case "/api/v1/auth/me":
			fmt.Fprint(w, `{"user":{"id":"ada"}}`)
		case "/api/v1/directory/members":
			fmt.Fprint(w, `{"items":[{"user_id":"ada","channel_id":"cloud","base_role":"owner"}]}`)
		default:
			fmt.Fprint(w, `{"items":[]}`)
		}
	}))
	defer hub.Close()
	m := NewAppModel(Options{StatePath: "memory", CacheDir: t.TempDir(), OfficialURL: hub.URL})
	defer m.Close()
	m.Authenticated, m.SelfUser = true, &protocol.UserDto{ID: "ada"}
	m.officialClient.SetAuth("access", "refresh", "")
	m.activateChannelEntryLocked(sdk.SavedChannelEntry{ID: "official:cloud", ChannelID: "cloud"})
	m.RefreshWorkspaceSync(context.Background())
	if !m.IsChannelAdmin() {
		t.Fatalf("missing channel membership: %q", m.BaseRole)
	}
	hello := func(user, cid string) {
		data, err := json.Marshal(protocol.CtrlHelloOkPayload{User: protocol.UserSummaryDto{ID: user}, ChannelID: &cid, EffectiveRole: protocol.BaseRoleGuest})
		if err != nil {
			t.Fatal(err)
		}
		m.handleWireEvent(sdk.WireEvent{Op: protocol.WireOpCtrlHelloOk, Data: data})
	}
	hello("ada", "previous")
	hello("other", "cloud")
	if !m.IsChannelAdmin() {
		t.Fatal("foreign handshake changed privileges")
	}
	hello("ada", "cloud")
	m.RefreshWorkspaceSync(context.Background())
	if m.BaseRole != "guest" || m.IsChannelAdmin() {
		t.Fatalf("directory replaced effective role: %q", m.BaseRole)
	}
}

func TestSelfHostRestoreWithoutHubAndWorkspaceDraftIsolation(t *testing.T) {
	var hubCalls atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hubCalls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer hub.Close()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Channel-Id") != "same" || r.Header.Get("Authorization") != "Bearer local-access" {
			t.Error("wrong self-host credentials or channel")
		}
		if r.URL.Path == "/api/v1/conversations" {
			fmt.Fprint(w, `{"items":[{"id":"common","title":"Local room"}]}`)
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	}))
	defer local.Close()
	dir := t.TempDir()
	state := filepath.Join(dir, "client.json")
	entry := sdk.SavedChannelEntry{ID: "local", HostMode: "selfhost", ChannelID: "same", ServerURL: local.URL, AccessToken: "local-access", RefreshToken: "local-refresh"}
	if err := sdk.SaveState(state, sdk.PersistentState{OfficialURL: hub.URL, OfficialAccessToken: "cloud-access", OfficialRefreshToken: "cloud-refresh", ActiveEntryID: entry.ID, Channels: []sdk.SavedChannelEntry{entry}, ServerURL: local.URL, ChannelID: entry.ChannelID, UserID: "ada", DeviceID: "desktop"}); err != nil {
		t.Fatal(err)
	}
	m := NewAppModel(Options{StatePath: state, CacheDir: dir, OfficialURL: hub.URL})
	defer m.Close()
	m.Authenticated = true
	m.hydrateWorkspace()
	m.RefreshWorkspaceSync(context.Background())
	if m.ActiveConvID != "common" || hubCalls.Load() != 0 {
		t.Fatalf("local refresh required cloud: conv=%q calls=%d", m.ActiveConvID, hubCalls.Load())
	}
	m.ComposerInput.Set("local draft")
	old := m.activeClient
	m.activateChannelEntryLocked(sdk.SavedChannelEntry{ID: "official:same", ChannelID: "same"})
	m.loadConversation("common")
	if m.ComposerInput.Peek() != "" {
		t.Fatal("draft crossed servers")
	}
	m.ComposerInput.Set("cloud draft")
	m.activateChannelEntryLocked(entry)
	m.loadConversation("common")
	m.onClient(old, func() { m.ComposerInput.Set("stale update") })
	if m.ComposerInput.Peek() != "local draft" {
		t.Fatal("draft lost on return to self-host")
	}
	localView, hubView := m.activeClient, m.officialClient.ForChannel("same")
	m.SignOut()
	saved := sdk.LoadState(state)
	if localView.AccessToken() != "" || hubView.AccessToken() != "" || saved.AccessToken != "" || saved.OfficialRefreshToken != "" || len(saved.Channels) != 0 || saved.DeviceID != "desktop" {
		t.Fatal("logout did not revoke both sessions and preserve the device")
	}
}
