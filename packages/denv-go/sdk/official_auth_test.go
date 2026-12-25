package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOfficialGitHubDesktopLoginAndSelfHostHandoff(t *testing.T) {
	// 1. Mock Official Hub server
	officialSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/official/handoff/exchange":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "ohc_desktop_123" || body["intent"] != "desktop_login" {
				http.Error(w, "bad handoff exchange", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "off_jwt_abc",
				"refresh_token": "off_ref_xyz",
				"user": map[string]any{
					"id":           "usr_official_1",
					"handle":       "lincu",
					"display_name": "LinCube",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/official/my-channels":
			if r.Header.Get("Authorization") != "Bearer off_jwt_abc" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"channels": []OfficialChannelSummary{
					{ID: "chn_cloud_1", Name: "Tinadec Cloud Workspace", HostMode: "official"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/official/handoff/create":
			if r.Header.Get("Authorization") != "Bearer off_jwt_abc" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(OfficialHandoffCreateResponse{
				Code:   "ohc_selfhost_789",
				Intent: "channel_login",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer officialSrv.Close()

	// 2. Mock Self-Hosted server accepting ONLY official handoff exchange
	selfHostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/setup/status":
			_ = json.NewEncoder(w).Encode(SetupStatus{
				Initialized: true,
				HostMode:    "selfhost",
				ChannelID:   "chn_sh_1",
				ChannelName: "Team Self-Host",
				SpaceID:     "spc_sh_1",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/official/exchange":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "ohc_selfhost_789" {
				http.Error(w, "invalid official code", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "sh_jwt_999",
				"refresh_token": "sh_ref_999",
				"channel": map[string]any{
					"id":   "chn_sh_1",
					"name": "Team Self-Host",
				},
				"space_id": "spc_sh_1",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer selfHostSrv.Close()

	// Step A: Start loopback callback & simulate GitHub OAuth redirect
	sess, err := StartDesktopGitHubLogin(officialSrv.URL)
	if err != nil {
		t.Fatalf("StartDesktopGitHubLogin failed: %v", err)
	}
	if !strings.Contains(sess.StartURL, "/api/v1/auth/github/start?intent=desktop_login") {
		t.Fatalf("unexpected StartURL: %s", sess.StartURL)
	}

	defer sess.Close()
	for _, callback := range []struct {
		query  string
		status int
	}{
		{"?official_code=ohc_wrong&official_intent=channel_login", http.StatusBadRequest},
		{"?official_code=ohc_desktop_123&official_intent=desktop_login", http.StatusOK},
	} {
		resp, err := http.Get(sess.CallbackURL + callback.query)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != callback.status {
			t.Fatalf("unexpected callback status: %d", resp.StatusCode)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	code, err := sess.WaitForCode(ctx)
	if err != nil || code != "ohc_desktop_123" {
		t.Fatalf("WaitForCode failed: code=%q err=%v", code, err)
	}

	// Step B: Exchange desktop_login code for Official JWT
	officialClient := NewClient(officialSrv.URL)
	ex, err := officialClient.ExchangeDesktopLoginCode(ctx, code)
	if err != nil || ex.AccessToken != "off_jwt_abc" || ex.User == nil || ex.User.Handle != "lincu" {
		t.Fatalf("ExchangeDesktopLoginCode failed: err=%v ex=%+v", err, ex)
	}

	// Step C: Fetch Official Cloud channels
	channels, err := officialClient.ListOfficialMyChannels(ctx)
	if err != nil || len(channels) != 1 || channels[0].ID != "chn_cloud_1" {
		t.Fatalf("ListOfficialMyChannels failed: err=%v channels=%+v", err, channels)
	}

	// Step D: Enter a self-hosted channel STRICTLY via Official Hub handoff
	joined, err := officialClient.JoinSelfHostViaOfficial(ctx, officialClient, selfHostSrv.URL, "")
	if err != nil {
		t.Fatalf("JoinSelfHostViaOfficial failed: %v", err)
	}
	if joined.ChannelID != "chn_sh_1" || joined.AccessToken != "sh_jwt_999" || joined.ChannelName != "Team Self-Host" {
		t.Fatalf("unexpected joined selfhost channel: %+v", joined)
	}
}

func TestLateDesktopExchangeCannotOverwriteNewLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Code string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || r.Header.Get("Authorization") != "" || r.Header.Get("X-Channel-Id") != "" {
			t.Errorf("login carried old credentials: %v", r.Header)
		}
		if body.Code == "old" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		_ = json.NewEncoder(w).Encode(OfficialAuthExchangeResponse{AccessToken: body.Code, RefreshToken: "r-" + body.Code})
	}))
	defer srv.Close()
	defer cancel()
	c := NewClient(srv.URL)
	c.SetAuth("initial", "r-initial", "chn_initial")
	result := make(chan error, 1)
	go func() {
		_, err := c.ExchangeDesktopLoginCode(ctx, "old")
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := c.ExchangeDesktopLoginCode(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-result; !errors.Is(err, context.Canceled) || c.AccessToken() != "new" || c.RefreshToken() != "r-new" {
		t.Fatalf("late handoff replaced current login: %v", err)
	}
}

func TestOfficialDirectoryPinsCloudHosts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Channel-Id") != "" || r.Header.Get("Authorization") != "Bearer hub" {
			t.Errorf("registry expected Hub scope: %v", r.Header)
		}
		io.WriteString(w, `{"channels":[{"id":"chn_owned","host_mode":"official_cloud","reported_members":7,"server_url":"https://other.invalid"},{"id":"chn_local","host_mode":"selfhost"}],"member_channels":[{"id":"chn_owned","host_mode":"official_cloud"},{"id":"chn_joined","host_mode":"official_cloud","endpoint_url":"https://other.invalid"}]}`)
	}))
	defer srv.Close()
	c := NewClient(srv.URL)
	c.SetAuth("hub", "refresh", "chn_active")
	items, err := c.ListOfficialMyChannels(t.Context())
	if err != nil || len(items) != 2 || items[0].ID != "chn_owned" || items[0].MemberCount != 7 || items[1].ID != "chn_joined" || items[0].ServerURL != srv.URL || items[1].ServerURL != srv.URL {
		t.Fatalf("unexpected cloud registry: %+v %v", items, err)
	}
}

func TestHandoffPinsLoginAcrossProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var grants atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grants.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer hub.Close()
	c := NewClient(hub.URL)
	c.SetAuth("A", "rA", "")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The next user signs in before the discovery response arrives.
		c.SetAuth("B", "rB", "")
		io.WriteString(w, `{"initialized":true,"host_mode":"selfhost","channel_id":"chn_A"}`)
	}))
	defer target.Close()
	defer cancel()
	if _, err := c.JoinSelfHostViaOfficial(ctx, c, target.URL, "invite"); !errors.Is(err, context.Canceled) || grants.Load() != 0 {
		t.Fatalf("new account used for previous join: grants=%d err=%v", grants.Load(), err)
	}
}

func TestHandoffChecksTargetAndPendingApproval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		probe  string
		ex     string
		grants int32
	}{
		{"cloud", `{"initialized":true,"host_mode":"official_cloud","channel_id":"chn_A"}`, "", 0},
		{"unbound", `{"initialized":false,"host_mode":"selfhost"}`, "", 0},
		{"other issuer", `{"initialized":true,"host_mode":"selfhost","channel_id":"chn_A","official_url":"https://other.invalid"}`, "", 0},
		{"channel mismatch", `{"initialized":true,"host_mode":"selfhost","channel_id":"chn_A"}`, `{"channel":{"id":"chn_B"},"access_token":"B","refresh_token":"rB"}`, 1},
		{"pending", `{"initialized":true,"host_mode":"selfhost","channel_id":"chn_A"}`, `{"status":"pending_approval","admission":{"channel_id":"chn_A"}}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var grants atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Header.Get("X-Channel-Id") != "" {
					t.Errorf("Hub credentials sent to self-host: %v", r.Header)
				}
				if r.URL.Path == "/api/v1/setup/status" {
					io.WriteString(w, tc.probe)
					return
				}
				var body map[string]string
				if r.URL.Path != "/api/v1/auth/official/exchange" || json.NewDecoder(r.Body).Decode(&body) != nil || body["code"] != "ohc_one" || body["invite_code"] != "invite" || body["device_id"] != "dev" {
					t.Errorf("incorrect self-host exchange: %s %+v", r.URL, body)
				}
				if tc.name == "pending" {
					w.WriteHeader(http.StatusAccepted)
				}
				io.WriteString(w, tc.ex)
			}))
			defer target.Close()
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				grants.Add(1)
				var body map[string]string
				if r.Header.Get("Authorization") != "Bearer hub" || r.Header.Get("X-Channel-Id") != "" || json.NewDecoder(r.Body).Decode(&body) != nil || body["channel_id"] != "chn_A" || body["return_to"] != target.URL || body["intent"] != "channel_login" || body["invite_code"] != "" {
					t.Errorf("incorrect Hub scope: %v %+v", r.Header, body)
				}
				w.WriteHeader(http.StatusCreated)
				io.WriteString(w, `{"code":"ohc_one","intent":"channel_login"}`)
			}))
			defer hub.Close()
			c := NewClient(hub.URL)
			c.SetDeviceID("dev")
			c.SetAuth("hub", "rh", "chn_unrelated")
			joined, err := c.JoinSelfHostViaOfficial(t.Context(), c, target.URL, " invite ")
			if grants.Load() != tc.grants {
				t.Fatalf("wrong number of handoff grants: %d", grants.Load())
			}
			if tc.name == "pending" {
				if err != nil || !joined.Pending || joined.ChannelID != "chn_A" || joined.AccessToken != "" || joined.RefreshToken != "" {
					t.Fatalf("unexpected approval result: %+v %v", joined, err)
				}
			} else if err == nil || joined != nil {
				t.Fatalf("accepted wrong target: %+v", joined)
			}
		})
	}
}
