package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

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
