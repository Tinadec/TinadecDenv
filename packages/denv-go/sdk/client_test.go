package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"tinadec.dev/denv/go-sdk/protocol"
)

func TestClientEndToEndMockServer(t *testing.T) {
	var seenAuth string
	var seenChannelID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/setup/status":
			_ = json.NewEncoder(w).Encode(SetupStatus{
				Initialized:    true,
				HostMode:       "official_cloud",
				WorkspaceName:  "Tinadec Cloud",
				AllowLocalAuth: true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok_access_123",
				"refresh_token": "tok_refresh_456",
				"user": map[string]any{
					"id":           "usr_1",
					"handle":       "ada",
					"display_name": "Ada Lovelace",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations":
			seenAuth = r.Header.Get("Authorization")
			seenChannelID = r.Header.Get("X-Channel-Id")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "cnv_1", "title": "Core Engineering", "kind": "group"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/conversations/cnv_1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]any{
					"id":              "msg_99",
					"conversation_id": "cnv_1",
					"body_text":       "Hello MyGo!",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/directory/members":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []DirectoryMember{
					{UserID: "usr_1", Handle: "ada", DisplayName: "Ada Lovelace", Online: true},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/work/items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":     "wi_1",
				"title":  "Ship MyGo client",
				"status": protocol.WorkItemStatusTodo,
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/work/items/wi_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":     "wi_1",
				"title":  "Ship MyGo client",
				"status": protocol.WorkItemStatusInProgress,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	client := NewClient(srv.URL)

	probe := client.ProbeServer(ctx, srv.URL)
	if !probe.OK || probe.Status == nil || probe.Status.WorkspaceName != "Tinadec Cloud" {
		t.Fatalf("ProbeServer failed: %+v", probe)
	}

	auth, err := client.Login(ctx, "ada", "secret")
	if err != nil || auth.AccessToken != "tok_access_123" {
		t.Fatalf("Login failed: err=%v auth=%+v", err, auth)
	}
	client.SetChannelID("chn_demo")

	convs, err := client.ListConversations(ctx)
	if err != nil || len(convs) != 1 || convs[0].Title != "Core Engineering" {
		t.Fatalf("ListConversations failed: err=%v convs=%+v", err, convs)
	}
	if seenAuth != "Bearer tok_access_123" || seenChannelID != "chn_demo" {
		t.Fatalf("expected auth+channel headers, got auth=%q cid=%q", seenAuth, seenChannelID)
	}

	msg, err := client.SendMessage(ctx, "cnv_1", "Hello MyGo!")
	if err != nil || msg.ID != "msg_99" {
		t.Fatalf("SendMessage failed: err=%v msg=%+v", err, msg)
	}

	members, err := client.ListDirectoryMembers(ctx, "")
	if err != nil || len(members) != 1 || !members[0].Online {
		t.Fatalf("ListDirectoryMembers failed: err=%v members=%+v", err, members)
	}

	wi, err := client.CreateWorkItem(ctx, "Ship MyGo client", "cnv_1")
	if err != nil || wi.ID != "wi_1" {
		t.Fatalf("CreateWorkItem failed: err=%v wi=%+v", err, wi)
	}
	patched, err := client.PatchWorkItemStatus(ctx, "wi_1", protocol.WorkItemStatusInProgress)
	if err != nil || patched.Status != protocol.WorkItemStatusInProgress {
		t.Fatalf("PatchWorkItemStatus failed: err=%v patched=%+v", err, patched)
	}
}

func TestPersistentStateRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	in := PersistentState{
		ServerURL:    "https://denv.lincube.top",
		AccessToken:  "tok_1",
		DeviceID:     "device_1",
		RefreshToken: "ref_1",
		ChannelID:    "chn_1",
		DisplayName:  "Ada",
		ThemeMode:    "dark",
	}
	if err := SaveState(p, in); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}
	out := LoadState(p)
	if out.ServerURL != in.ServerURL || out.AccessToken != in.AccessToken || out.ThemeMode != "dark" || out.DeviceID != in.DeviceID {
		t.Fatalf("LoadState mismatch: got %+v want %+v", out, in)
	}
	if err := os.WriteFile(p, []byte(`{"access_token":"old-user","channels":"invalid"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if LoadState(p).AccessToken != "" {
		t.Fatal("loaded credentials from a corrupted session")
	}
}

func TestRetargetingViewRetiresInflightResponse(t *testing.T) {
	for _, changeLogin := range []bool{false, true} {
		started, finish := make(chan struct{}), make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-finish:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"channel_id": "first"})
		}))
		owner := NewClient(srv.URL)
		owner.SetAuth("owner", "refresh", "")
		view := owner.ForChannel("first")
		done := make(chan error, 1)
		go func() { _, err := view.GetMe(t.Context()); done <- err }()
		<-started
		if changeLogin {
			view.SetAuth("other", "refresh2", "second")
		} else {
			view.SetChannelID("second")
			view.SetChannelID("first")
		}
		close(finish)
		err := <-done
		srv.Close()
		if !errors.Is(err, context.Canceled) || owner.AccessToken() != "owner" {
			t.Fatalf("retired response escaped or parent invalidated (login=%v): %v", changeLogin, err)
		}
	}
}
