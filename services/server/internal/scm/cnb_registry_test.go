package scm

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"tinadec.dev/denv/server/internal/protocol"
)

func TestScmProviderRegistryAndCapabilities(t *testing.T) {
	reg := DefaultRegistry()
	providers := reg.List()
	if len(providers) != 4 {
		t.Fatalf("expected 4 built-in providers (cnb, gitee, github, gitlab), got %d", len(providers))
	}
	for _, id := range []protocol.ScmProvider{
		protocol.ScmProviderCnb,
		protocol.ScmProviderGithub,
		protocol.ScmProviderGitee,
		protocol.ScmProviderGitlab,
	} {
		if _, ok := reg.Get(id); !ok {
			t.Fatalf("expected provider %q registered in DefaultRegistry", id)
		}
	}

	cwProvs := reg.FindCloudWorkspaceProviders()
	if len(cwProvs) != 1 || cwProvs[0].ID() != protocol.ScmProviderCnb {
		t.Fatalf("expected CNB to implement CloudWorkspaceProvider, got %+v", cwProvs)
	}
	pipeProvs := reg.FindPipelineTriggerProviders()
	if len(pipeProvs) < 3 {
		t.Fatalf("expected github/cnb/gitlab to implement PipelineTriggerProvider, got %d", len(pipeProvs))
	}

	// Verify CNB multi-segment repo path validation (`group/sub-group/repo`) and traversal rejection
	cnbProv, _ := reg.Get(protocol.ScmProviderCnb)
	base, repo, err := cnbProv.ValidateRepo("https://cnb.cool", "tinadec/platform/denv-server")
	if err != nil || base != "https://cnb.cool" || repo != "tinadec/platform/denv-server" {
		t.Fatalf("expected valid CNB multi-segment repo, got base=%q repo=%q err=%v", base, repo, err)
	}
	if _, _, err := cnbProv.ValidateRepo("https://cnb.cool", "tinadec/../evil"); err == nil {
		t.Fatalf("expected path traversal rejection in CNB repo_full_name")
	}
}

func TestNativeCNBProvider_OpenAPI_Capabilities_And_Webhooks(t *testing.T) {
	env := setupSCMTestEnv(t)

	var mu sync.Mutex
	var recordedPaths []string
	var lastAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		recordedPaths = append(recordedPaths, r.Method+" "+r.URL.Path)
		lastAuth = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/-/issues"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":  77,
				"web_url": "https://cnb.cool/org/sub/repo/-/issues/77",
				"state":   "open",
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/-/issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 77, "title": "CNB Issue", "body": "Details", "state": "open", "web_url": "https://cnb.cool/org/sub/repo/-/issues/77"},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/-/pulls"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 12, "title": "Fix PR", "state": "open", "head": map[string]any{"ref": "feat/cnb"}, "base": map[string]any{"ref": "main"}},
			})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/-/build/status/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "passed", "build_url": "https://cnb.cool/org/sub/repo/-/build/logs/1"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/-/workspace/start"):
			_ = json.NewEncoder(w).Encode(map[string]any{"sn": "cnb_ws_001", "status": "running", "web_url": "https://cnb.cool/ws/001"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/-/build/start"):
			_ = json.NewEncoder(w).Encode(map[string]any{"sn": "cnb_build_009", "status": "queued", "build_url": "https://cnb.cool/build/009"})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer upstream.Close()

	var hookEvents []InboundEventSummary
	scmSvc, err := NewService(env.ctx, Config{
		Store:                 env.store,
		Gate:                  env.gate,
		IM:                    env.imSvc,
		Broadcaster:           env.bcast,
		DataDir:               t.TempDir(),
		PublicURL:             "https://denv.example.com",
		HTTPClient:            upstream.Client(),
		RegisterRemoteWebhook: true,
		EventHook: func(_ context.Context, evt InboundEventSummary) {
			hookEvents = append(hookEvents, evt)
		},
		Clock: func() int64 { return env.nowMs.Add(10) },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	secret := "cnb-webhook-secret-xyz"
	connResp, err := scmSvc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider:      protocol.ScmProviderCnb,
		BaseURL:       upstream.URL,
		RepoFullName:  "org/sub/repo",
		AccessToken:   "cnb_pat_token_123",
		WebhookSecret: &secret,
	})
	if err != nil {
		t.Fatalf("CreateConnection(cnb): %v", err)
	}
	if lastAuth != "Bearer cnb_pat_token_123" {
		t.Fatalf("expected Bearer auth header, got %q", lastAuth)
	}

	// Test SyncIssues, ListPullRequests, GetCIStatus, CreateCloudWorkspace, TriggerPipeline
	issues, err := scmSvc.SyncIssues(env.ctx, env.channelID, connResp.Connection.ID, SyncOptions{State: "open"})
	if err != nil || len(issues) != 1 || issues[0].Number != 77 {
		t.Fatalf("SyncIssues(cnb): err=%v issues=%+v", err, issues)
	}
	prs, err := scmSvc.ListPullRequests(env.ctx, env.channelID, connResp.Connection.ID, SyncOptions{State: "open"})
	if err != nil || len(prs) != 1 || prs[0].HeadBranch != "feat/cnb" {
		t.Fatalf("ListPullRequests(cnb): err=%v prs=%+v", err, prs)
	}
	ci, err := scmSvc.GetCIStatus(env.ctx, env.channelID, connResp.Connection.ID, "feat/cnb")
	if err != nil || ci.Status != "success" {
		t.Fatalf("GetCIStatus(cnb): err=%v ci=%+v", err, ci)
	}
	wsInfo, err := scmSvc.CreateCloudWorkspace(env.ctx, env.channelID, connResp.Connection.ID, CloudWorkspaceRequest{Branch: "feat/cnb"})
	if err != nil || wsInfo.WorkspaceID != "cnb_ws_001" {
		t.Fatalf("CreateCloudWorkspace(cnb): err=%v ws=%+v", err, wsInfo)
	}
	pipeInfo, err := scmSvc.TriggerPipeline(env.ctx, env.channelID, connResp.Connection.ID, PipelineTriggerRequest{Ref: "feat/cnb", Event: "api_trigger"})
	if err != nil || pipeInfo.RunID != "cnb_build_009" {
		t.Fatalf("TriggerPipeline(cnb): err=%v pipe=%+v", err, pipeInfo)
	}

	// Test inbound CNB webhooks with HMAC-SHA256 signature verification
	signCNB := func(body []byte) http.Header {
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		h := http.Header{}
		h.Set("X-CNB-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		return h
	}

	// 1) Invalid signature rejected
	badHdr := http.Header{}
	badHdr.Set("X-CNB-Signature-256", "sha256=deadbeef")
	if _, err := scmSvc.HandleWebhook(env.ctx, "cnb", connResp.Connection.ID, badHdr, []byte(`{}`)); err == nil {
		t.Fatalf("expected invalid CNB webhook signature rejection")
	}

	// 2) CNB pull_request.merged event + pull_request.comment + build.status failure
	prBody := []byte(`{"event":"pull_request.merged","action":"merged","pull_request":{"number":12,"title":"Fix #77","body":"Closes #77","state":"closed","merged":true,"head":{"ref":"feat/cnb"}}}`)
	prHdr := signCNB(prBody)
	prHdr.Set("X-CNB-Event", "pull_request.merged")
	whResp, err := scmSvc.HandleWebhook(env.ctx, "cnb", connResp.Connection.ID, prHdr, prBody)
	if err != nil || !whResp.Accepted || whResp.ProcessedEvents != 1 {
		t.Fatalf("HandleWebhook(cnb pull_request.merged): err=%v resp=%+v", err, whResp)
	}

	cmtBody := []byte(`{"event":"pull_request.comment","action":"created","pull_request":{"number":12,"title":"Fix #77","head":{"ref":"feat/cnb"}},"comment":{"body":"@ai please add tests"}}`)
	cmtHdr := http.Header{}
	cmtHdr.Set("X-CNB-Token", secret)
	cmtHdr.Set("X-CNB-Event", "pull_request.comment")
	if _, err := scmSvc.HandleWebhook(env.ctx, "cnb", connResp.Connection.ID, cmtHdr, cmtBody); err != nil {
		t.Fatalf("HandleWebhook(cnb pull_request.comment): %v", err)
	}

	ciBody := []byte(`{"event":"build.status","build":{"status":"failed","branch":"feat/cnb","pr_number":12}}`)
	ciHdr := signCNB(ciBody)
	ciHdr.Set("X-CNB-Event", "build.status")
	if _, err := scmSvc.HandleWebhook(env.ctx, "cnb", connResp.Connection.ID, ciHdr, ciBody); err != nil {
		t.Fatalf("HandleWebhook(cnb build.status): %v", err)
	}

	if len(hookEvents) < 3 {
		t.Fatalf("expected >= 3 autopilot EventHook callbacks (pr, pr_comment, ci_status), got %d: %+v", len(hookEvents), hookEvents)
	}
}
