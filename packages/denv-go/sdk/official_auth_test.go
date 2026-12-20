package sdk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

	go func() {
		time.Sleep(20 * time.Millisecond)
		resp, err := http.Get(sess.CallbackURL + "?official_code=ohc_desktop_123&official_intent=desktop_login")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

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
