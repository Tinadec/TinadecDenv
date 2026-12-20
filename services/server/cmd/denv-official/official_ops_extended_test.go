package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"tinadec.dev/denv/server/cmd/shared"
)

func TestOfficialHubCloudWorkspacesAndExtendedOpsConsole(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	srv, st, _, err := NewOfficialServer(ctx, OfficialConfig{
		PublicURL:           "https://denv.lincube.top",
		DataDir:             tmpDir,
		OfficialAuthMode:    "password",
		OpsAdminIdentifiers: []string{"rootops"},
	}, shared.Extensions{})
	if err != nil {
		t.Fatalf("NewOfficialServer: %v", err)
	}
	defer func() { _ = st.Close() }()
	defer func() { _ = srv.Close() }()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(method, path, token string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req, err := http.NewRequest(method, ts.URL+path, &buf)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	registerUser := func(handle, email string) (string, string) {
		resp := doReq(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
			"handle":       handle,
			"email":        email,
			"display_name": handle,
			"password":     "Str0ngPass!2026",
		})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
			t.Fatalf("register %s status=%d", handle, resp.StatusCode)
		}
		var out struct {
			AccessToken string `json:"access_token"`
			User        struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode register: %v", err)
		}
		return out.AccessToken, out.User.ID
	}

	rootTok, _ := registerUser("rootops", "rootops@example.com")
	devTok, devUID := registerUser("alice_dev", "alice@example.com")
	auditorTok, auditorUID := registerUser("bob_audit", "bob@example.com")

	// 1. Developer provisions two Official Cloud Workspaces (multi-tenant SQLite + PG parity)
	for _, name := range []string{"Alpha Cloud", "Beta Cloud"} {
		resp := doReq(http.MethodPost, "/api/v1/official/cloud-workspaces", devTok, map[string]any{
			"name":               name,
			"description":        "Hosted workspace " + name,
			"is_public_listed":   true,
			"default_chat_style": "compact",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create cloud workspace %s status=%d", name, resp.StatusCode)
		}
		_ = resp.Body.Close()
	}

	// Verify my-channels returns cloud_quota & both cloud workspaces
	myResp := doReq(http.MethodGet, "/api/v1/official/my-channels", devTok, nil)
	if myResp.StatusCode != http.StatusOK {
		t.Fatalf("my-channels status=%d", myResp.StatusCode)
	}
	var myOut struct {
		Channels []struct {
			ID       string `json:"id"`
			HostMode string `json:"host_mode"`
			Status   string `json:"status"`
		} `json:"channels"`
		CloudQuota struct {
			Used  int `json:"used"`
			Limit int `json:"limit"`
		} `json:"cloud_quota"`
	}
	_ = json.NewDecoder(myResp.Body).Decode(&myOut)
	_ = myResp.Body.Close()
	if len(myOut.Channels) != 2 || myOut.CloudQuota.Used != 2 {
		t.Fatalf("expected 2 cloud channels & used=2, got channels=%d used=%d", len(myOut.Channels), myOut.CloudQuota.Used)
	}

	// Pause workspace & verify PAT CRUD
	chID := myOut.Channels[0].ID
	patchResp := doReq(http.MethodPatch, "/api/v1/official/my-channels/"+chID, devTok, map[string]any{
		"status": "paused",
	})
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("patch my-channel status=%d", patchResp.StatusCode)
	}
	_ = patchResp.Body.Close()

	patCreate := doReq(http.MethodPost, "/api/v1/official/me/tokens", devTok, map[string]any{
		"name":            "CLI Laptop",
		"expires_in_days": 30,
	})
	if patCreate.StatusCode != http.StatusCreated {
		t.Fatalf("create PAT status=%d", patCreate.StatusCode)
	}
	var patOut struct {
		Token struct {
			ID string `json:"id"`
		} `json:"token"`
		Plaintext string `json:"plaintext"`
	}
	_ = json.NewDecoder(patCreate.Body).Decode(&patOut)
	_ = patCreate.Body.Close()
	if patOut.Token.ID == "" || patOut.Plaintext == "" {
		t.Fatalf("expected PAT id and plaintext")
	}

	patDel := doReq(http.MethodDelete, "/api/v1/official/me/tokens/"+patOut.Token.ID, devTok, nil)
	if patDel.StatusCode != http.StatusOK {
		t.Fatalf("delete PAT status=%d", patDel.StatusCode)
	}
	_ = patDel.Body.Close()

	// 2. Root Ops assigns readonly_auditor to Bob via RBAC API
	rbacResp := doReq(http.MethodPut, "/api/v1/ops/rbac/"+auditorUID, rootTok, map[string]any{
		"role": "readonly_auditor",
	})
	if rbacResp.StatusCode != http.StatusOK {
		t.Fatalf("assign readonly_auditor status=%d", rbacResp.StatusCode)
	}
	_ = rbacResp.Body.Close()

	// Readonly auditor can read overview & diagnostics, but is blocked (403) on mutating ops
	audOv := doReq(http.MethodGet, "/api/v1/ops/overview", auditorTok, nil)
	if audOv.StatusCode != http.StatusOK {
		t.Fatalf("auditor overview status=%d", audOv.StatusCode)
	}
	_ = audOv.Body.Close()

	audMut := doReq(http.MethodPost, "/api/v1/ops/users/"+devUID+"/revoke-sessions", auditorTok, nil)
	if audMut.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for readonly_auditor mutation, got %d", audMut.StatusCode)
	}
	_ = audMut.Body.Close()

	// 3. Root Ops updates settings, issues license, kicks sessions, checks audit logs & diagnostics
	netSave := doReq(http.MethodPut, "/api/v1/ops/settings/network", rootTok, map[string]any{
		"relay_enabled":            true,
		"relay_url":                "https://relay.lincube.top",
		"turn_urls":                []string{"stun:stun.cloudflare.com:3478"},
		"sfu_provider":             "livekit",
		"cloudflare_tunnel_preset": "cloudflared tunnel run",
		"tailscale_preset":         "DENV_TSNET_ENABLED=true ./denv-selfhost",
	})
	if netSave.StatusCode != http.StatusOK {
		t.Fatalf("save network settings status=%d", netSave.StatusCode)
	}
	_ = netSave.Body.Close()

	entResp := doReq(http.MethodPut, "/api/v1/ops/channels/"+chID+"/entitlement", rootTok, map[string]any{
		"plan_tier":          "pro_expanded",
		"max_members":        100,
		"max_worker_devices": 25,
		"relay_enabled":      true,
		"allow_local_auth":   false,
		"grace_days":         14,
	})
	if entResp.StatusCode != http.StatusOK {
		t.Fatalf("entitle channel status=%d", entResp.StatusCode)
	}
	_ = entResp.Body.Close()

	licResp := doReq(http.MethodPost, "/api/v1/ops/channels/"+chID+"/license-file", rootTok, map[string]any{
		"instance_pubkey_hex": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if licResp.StatusCode != http.StatusOK {
		t.Fatalf("issue license status=%d", licResp.StatusCode)
	}
	_ = licResp.Body.Close()

	histResp := doReq(http.MethodGet, "/api/v1/ops/licenses/history", rootTok, nil)
	if histResp.StatusCode != http.StatusOK {
		t.Fatalf("license history status=%d", histResp.StatusCode)
	}
	var histOut struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(histResp.Body).Decode(&histOut)
	_ = histResp.Body.Close()
	if len(histOut.Items) != 1 {
		t.Fatalf("expected 1 license issuance record, got %d", len(histOut.Items))
	}

	kickResp := doReq(http.MethodPost, "/api/v1/ops/users/"+devUID+"/revoke-sessions", rootTok, nil)
	if kickResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke sessions status=%d", kickResp.StatusCode)
	}
	_ = kickResp.Body.Close()

	auditResp := doReq(http.MethodGet, "/api/v1/ops/audit-logs", rootTok, nil)
	if auditResp.StatusCode != http.StatusOK {
		t.Fatalf("audit logs status=%d", auditResp.StatusCode)
	}
	var auditOut struct {
		Logs []map[string]any `json:"logs"`
	}
	_ = json.NewDecoder(auditResp.Body).Decode(&auditOut)
	_ = auditResp.Body.Close()
	if len(auditOut.Logs) < 3 {
		t.Fatalf("expected >= 3 ops audit logs, got %d", len(auditOut.Logs))
	}

	diagResp := doReq(http.MethodGet, "/api/v1/ops/diagnostics", rootTok, nil)
	if diagResp.StatusCode != http.StatusOK {
		t.Fatalf("diagnostics status=%d", diagResp.StatusCode)
	}
	_ = diagResp.Body.Close()
}
