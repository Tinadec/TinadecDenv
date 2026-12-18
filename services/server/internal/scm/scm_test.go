package scm

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
	"tinadec.dev/denv/server/internal/work"
)

type stubBroadcaster struct {
	mu     sync.Mutex
	events []protocol.ExecWorkUpdatedPayload
}

func (b *stubBroadcaster) BroadcastWorkUpdated(_ string, payload protocol.ExecWorkUpdatedPayload) {
	b.mu.Lock()
	b.events = append(b.events, payload)
	b.mu.Unlock()
}

func (b *stubBroadcaster) SendTaskAssignToWorker(string, string, string, protocol.ExecTaskAssignPayload) bool {
	return false
}
func (b *stubBroadcaster) SendApprovalRequested(string, []string, protocol.ExecApprovalRequestedPayload) {
}
func (b *stubBroadcaster) SendApprovalDecidedToWorker(string, string, string, protocol.ExecApprovalDecidedPayload) bool {
	return false
}
func (b *stubBroadcaster) BroadcastTaskFinished(string, protocol.ExecTaskFinishedPayload) {}
func (b *stubBroadcaster) CloseExecutionStreams(string)                                   {}

func (b *stubBroadcaster) Events() []protocol.ExecWorkUpdatedPayload {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]protocol.ExecWorkUpdatedPayload, len(b.events))
	copy(out, b.events)
	return out
}

type stubWriteGate struct {
	license.LicenseGate
	readonly atomic.Bool
}

func (g *stubWriteGate) AllowWrite(context.Context) error {
	if g.readonly.Load() {
		return license.ErrReadonlyExpired
	}
	return nil
}

type scmTestEnv struct {
	ctx       context.Context
	store     *sqlitestore.SQLiteStore
	imSvc     *im.Service
	workSvc   *work.Service
	bcast     *stubBroadcaster
	gate      *stubWriteGate
	channelID string
	convID    string
	ownerID   string
	memberID  string
	nowMs     atomic.Int64
}

func setupSCMTestEnv(t *testing.T) *scmTestEnv {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "scm_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ownerID := protocol.NewID(protocol.IdPrefixUser)
	memberID := protocol.NewID(protocol.IdPrefixUser)
	channelID := protocol.NewID(protocol.IdPrefixChannel)
	convID := protocol.NewID(protocol.IdPrefixConversation)
	now := int64(1730000000000)

	_, err = st.CreateUser(ctx, store.UserRecord{
		ID: ownerID, Handle: "owner", DisplayName: "Owner", Email: "owner@test.dev",
		PasswordHash: "x", State: protocol.UserStateActive, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	_, err = st.CreateUser(ctx, store.UserRecord{
		ID: memberID, Handle: "member", DisplayName: "Member", Email: "member@test.dev",
		PasswordHash: "x", State: protocol.UserStateActive, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	_, err = st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID: channelID, Name: "TestChannel", OwnerUserID: ownerID,
			DefaultChatStyle: protocol.ChatStyleBubble, CreatedAt: now, UpdatedAt: now,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID: channelID, UserID: ownerID, Handle: "owner", DisplayName: "Owner",
			BaseRole: protocol.BaseRoleOwner, JoinedAt: now, UpdatedAt: now,
		},
		DefaultConversationID: convID,
		DefaultConversation:   "general",
	})
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	inv, err := st.CreateInvite(ctx, store.ChannelInviteRecord{
		ID: protocol.NewID("inv_"), ChannelID: channelID, Code: "JOINME",
		BaseRole: protocol.InviteRoleMember, CreatedBy: ownerID, CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, channelID, inv.Code, store.ChannelMemberRecord{
		ChannelID: channelID, UserID: memberID, Handle: "member", DisplayName: "Member",
		BaseRole: protocol.BaseRoleMember, JoinedAt: now, UpdatedAt: now,
	}, 10, now); err != nil {
		t.Fatalf("join member: %v", err)
	}

	gate := &stubWriteGate{}
	bcast := &stubBroadcaster{}
	imSvc, err := im.NewService(im.ServiceConfig{
		Store:   st,
		Gate:    gate,
		DataDir: t.TempDir(),
		Clock:   func() int64 { return now },
	})
	if err != nil {
		t.Fatalf("im.NewService: %v", err)
	}
	workSvc, err := work.NewService(work.ServiceConfig{
		Store: st,
		Gate:  gate,
		IM:    imSvc,
		Clock: func() int64 { return now },
	})
	if err != nil {
		t.Fatalf("work.NewService: %v", err)
	}
	workSvc.SetBroadcaster(bcast)

	env := &scmTestEnv{
		ctx: ctx, store: st, imSvc: imSvc, workSvc: workSvc,
		bcast: bcast, gate: gate, channelID: channelID, convID: convID,
		ownerID: ownerID, memberID: memberID,
	}
	env.nowMs.Store(now)
	return env
}

func signGitHub(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func signGitee(secret, ts string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "\n" + secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestSCMCreateConnectionEncryptionAndAuthGates(t *testing.T) {
	env := setupSCMTestEnv(t)

	var hookRegCalled atomic.Bool
	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/hooks" {
			hookRegCalled.Store(true)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id": 101}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockGitHub.Close()

	svc, err := NewService(env.ctx, Config{
		Store:                 env.store,
		Gate:                  env.gate,
		IM:                    env.imSvc,
		Broadcaster:           env.bcast,
		PublicURL:             "https://denv.example.com",
		RegisterRemoteWebhook: true,
		RequireRemoteWebhook:  true,
		Clock:                 env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Non-admin rejected (403 forbidden)
	_, err = svc.CreateConnection(env.ctx, env.channelID, env.memberID, protocol.CreateScmConnectionRequest{
		Provider:     protocol.ScmProviderGithub,
		BaseURL:      mockGitHub.URL,
		RepoFullName: "acme/app",
		AccessToken:  "ghp_super_secret_token",
	})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-admin, got %v", err)
	}

	// Readonly expired rejected (403 readonly_expired)
	env.gate.readonly.Store(true)
	_, err = svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider:     protocol.ScmProviderGithub,
		BaseURL:      mockGitHub.URL,
		RepoFullName: "acme/app",
		AccessToken:  "ghp_super_secret_token",
	})
	if !errors.Is(err, ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired, got %v", err)
	}
	env.gate.readonly.Store(false)

	// Valid HTTP ServeCreateConnection -> 201 Created
	reqBody, _ := json.Marshal(protocol.CreateScmConnectionRequest{
		Provider:     protocol.ScmProviderGithub,
		BaseURL:      mockGitHub.URL,
		RepoFullName: "acme/app",
		AccessToken:  "ghp_super_secret_token",
	})
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/scm/connections", bytes.NewReader(reqBody))
	rec := httptest.NewRecorder()
	svc.ServeCreateConnection(rec, httpReq, env.channelID, env.ownerID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !hookRegCalled.Load() {
		t.Fatalf("expected remote webhook registration POST")
	}

	var resp protocol.CreateScmConnectionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.HasPrefix(resp.Connection.ID, protocol.IdPrefixSCMConnection) {
		t.Fatalf("unexpected conn id: %s", resp.Connection.ID)
	}
	if !strings.HasPrefix(resp.WebhookSecret, "whsec_") {
		t.Fatalf("expected generated webhook secret, got %q", resp.WebhookSecret)
	}
	if !strings.Contains(resp.WebhookURL, "/api/v1/webhooks/scm/github/"+resp.Connection.ID) {
		t.Fatalf("unexpected webhook url: %s", resp.WebhookURL)
	}
	if strings.Contains(rec.Body.String(), "ghp_super_secret_token") {
		t.Fatalf("access_token leaked in CreateScmConnectionResponse")
	}

	// Verify AES-256-GCM sealing in SQLite + channel AAD binding
	stored, err := env.store.DB().Query(`SELECT access_token_enc FROM scm_connections WHERE id = ?`, resp.Connection.ID)
	if err != nil {
		t.Fatalf("query db: %v", err)
	}
	defer stored.Close()
	if !stored.Next() {
		t.Fatalf("expected row in scm_connections")
	}
	var enc string
	_ = stored.Scan(&enc)
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "ghp_super_secret_token") {
		t.Fatalf("expected encrypted v1: token, got %q", enc)
	}
	dec, err := svc.decryptSecret(env.channelID, enc)
	if err != nil || dec != "ghp_super_secret_token" {
		t.Fatalf("decrypt failed: %v dec=%q", err, dec)
	}
	if _, err := svc.decryptSecret("chn_wrong", enc); err == nil {
		t.Fatalf("expected AAD mismatch error for wrong channel")
	}
}

func TestSCMWebhookSignatureVerification(t *testing.T) {
	env := setupSCMTestEnv(t)
	svc, err := NewService(env.ctx, Config{
		Store: env.store,
		Gate:  env.gate,
		Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	ghSecret := "gh_sec_123"
	ghConn, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGithub, BaseURL: "https://github.com", RepoFullName: "org/gh",
		AccessToken: "tok", WebhookSecret: &ghSecret,
	})
	if err != nil {
		t.Fatalf("create gh conn: %v", err)
	}

	giteeSecret := "gitee_sec_456"
	giteeConn, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGitee, BaseURL: "https://gitee.com", RepoFullName: "org/ge",
		AccessToken: "tok", WebhookSecret: &giteeSecret,
	})
	if err != nil {
		t.Fatalf("create gitee conn: %v", err)
	}

	gitlabSecret := "gl_sec_789"
	gitlabConn, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGitlab, BaseURL: "https://gitlab.com", RepoFullName: "org/gl",
		AccessToken: "tok", WebhookSecret: &gitlabSecret,
	})
	if err != nil {
		t.Fatalf("create gitlab conn: %v", err)
	}

	pingBody := []byte(`{"zen":"keep it logically awesome"}`)

	// GitHub missing/tampered -> 401
	_, err = svc.HandleWebhook(env.ctx, "github", ghConn.Connection.ID, http.Header{"X-Hub-Signature-256": []string{"sha256=" + strings.Repeat("00", 32)}}, pingBody)
	if !errors.Is(err, ErrInvalidWebhookSignature) {
		t.Fatalf("expected ErrInvalidWebhookSignature on bad github sig, got %v", err)
	}
	// GitHub valid -> 200
	res, err := svc.HandleWebhook(env.ctx, "github", ghConn.Connection.ID, http.Header{
		"X-GitHub-Event":      []string{"ping"},
		"X-Hub-Signature-256": []string{signGitHub(ghSecret, pingBody)},
	}, pingBody)
	if err != nil || !res.Accepted {
		t.Fatalf("expected valid github ping, got res=%+v err=%v", res, err)
	}

	// Gitee plain token
	res, err = svc.HandleWebhook(env.ctx, "gitee", giteeConn.Connection.ID, http.Header{
		"X-Gitee-Token": []string{giteeSecret},
	}, []byte(`{}`))
	if err != nil || !res.Accepted {
		t.Fatalf("expected valid gitee plain token, got err=%v", err)
	}

	// Gitee signed timestamp valid
	ts := "1730000000000"
	res, err = svc.HandleWebhook(env.ctx, "gitee", giteeConn.Connection.ID, http.Header{
		"X-Gitee-Timestamp": []string{ts},
		"X-Gitee-Token":     []string{signGitee(giteeSecret, ts)},
	}, []byte(`{}`))
	if err != nil || !res.Accepted {
		t.Fatalf("expected valid gitee signed token, got err=%v", err)
	}

	// Gitee stale timestamp rejected (> 1h)
	staleTs := "1720000000000"
	_, err = svc.HandleWebhook(env.ctx, "gitee", giteeConn.Connection.ID, http.Header{
		"X-Gitee-Timestamp": []string{staleTs},
		"X-Gitee-Token":     []string{signGitee(giteeSecret, staleTs)},
	}, []byte(`{}`))
	if !errors.Is(err, ErrInvalidWebhookSignature) {
		t.Fatalf("expected ErrInvalidWebhookSignature for stale gitee timestamp, got %v", err)
	}

	// GitLab valid vs invalid vs provider mismatch
	_, err = svc.HandleWebhook(env.ctx, "gitlab", gitlabConn.Connection.ID, http.Header{"X-Gitlab-Token": []string{"wrong"}}, []byte(`{}`))
	if !errors.Is(err, ErrInvalidWebhookSignature) {
		t.Fatalf("expected ErrInvalidWebhookSignature on bad gitlab token, got %v", err)
	}
	_, err = svc.HandleWebhook(env.ctx, "github", gitlabConn.Connection.ID, http.Header{"X-Hub-Signature-256": []string{signGitHub(gitlabSecret, []byte(`{}`))}}, []byte(`{}`))
	if !errors.Is(err, ErrConnectionNotFound) {
		t.Fatalf("expected ErrConnectionNotFound on provider mismatch, got %v", err)
	}
	res, err = svc.HandleWebhook(env.ctx, "gitlab", gitlabConn.Connection.ID, http.Header{"X-Gitlab-Token": []string{gitlabSecret}}, []byte(`{}`))
	if err != nil || !res.Accepted {
		t.Fatalf("expected valid gitlab ping, got err=%v", err)
	}

	// WriteGate readonly_expired enforcement on webhook
	env.gate.readonly.Store(true)
	_, err = svc.HandleWebhook(env.ctx, "gitlab", gitlabConn.Connection.ID, http.Header{"X-Gitlab-Token": []string{gitlabSecret}}, []byte(`{}`))
	if !errors.Is(err, ErrReadonlyExpired) {
		t.Fatalf("expected ErrReadonlyExpired on webhook under expired grace, got %v", err)
	}
}

func TestSCMBidirectionalSyncPRCIAndEchoSuppression(t *testing.T) {
	env := setupSCMTestEnv(t)

	var mu sync.Mutex
	var remoteCalls []string
	var nextIssueNum int64 = 77

	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		remoteCalls = append(remoteCalls, r.Method+" "+r.URL.Path+" "+string(b))
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/core/issues":
			num := atomic.AddInt64(&nextIssueNum, 1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   num,
				"html_url": "https://github.com/acme/core/issues/78",
				"state":    "open",
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/acme/core/issues/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"state":"closed"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer mockGitHub.Close()

	svc, err := NewService(env.ctx, Config{
		Store:       env.store,
		Gate:        env.gate,
		IM:          env.imSvc,
		Broadcaster: env.bcast,
		Clock:       env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	env.workSvc.SetHooks(svc)

	sec := "hub_secret"
	connResp, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGithub, BaseURL: mockGitHub.URL, RepoFullName: "acme/core",
		AccessToken: "ghp_real", WebhookSecret: &sec,
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}

	// 1) Inbound issue -> creates work_item + scm_work_link + exec.work_updated + chat badge
	issuePayload := []byte(`{"action":"opened","issue":{"number":12,"title":"Fix sync race","body":"details","html_url":"https://github.com/acme/core/issues/12","state":"open"}}`)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/webhooks/scm/{provider}/{bindingId}", svc.ServeWebhook)
	whReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/scm/github/"+connResp.Connection.ID, bytes.NewReader(issuePayload))
	whReq.Header.Set("X-GitHub-Event", "issues")
	whReq.Header.Set("X-Hub-Signature-256", signGitHub(sec, issuePayload))
	whRec := httptest.NewRecorder()
	mux.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusOK {
		t.Fatalf("webhook failed: %d %s", whRec.Code, whRec.Body.String())
	}

	// Verify NO outbound HTTP call happened from inbound webhook (echo suppression)
	mu.Lock()
	if len(remoteCalls) != 0 {
		t.Fatalf("inbound webhook must NOT trigger outbound SCM HTTP calls, got: %v", remoteCalls)
	}
	mu.Unlock()

	views, err := env.store.QueryWorkViews(env.ctx, env.channelID, store.WorkViewsFilter{})
	if err != nil || len(views.Items) != 1 || len(views.SCMLinks) != 1 {
		t.Fatalf("expected 1 work item & 1 scm link, got items=%d links=%d err=%v", len(views.Items), len(views.SCMLinks), err)
	}
	wi := views.Items[0]
	if wi.Title != "Fix sync race" || wi.Status != protocol.WorkItemStatusTodo {
		t.Fatalf("unexpected work item: %+v", wi)
	}

	// Verify exec.work_updated (scm.synced) broadcast & chat badge
	evts := env.bcast.Events()
	if len(evts) == 0 || evts[len(evts)-1].ChangeKind != protocol.ExecWorkChangeKindSCMSynced {
		t.Fatalf("expected scm.synced broadcast, got %+v", evts)
	}
	msgs, err := env.store.ListMessages(env.ctx, env.channelID, env.convID, nil, nil, 20)
	if err != nil || len(msgs.Items) != 1 {
		t.Fatalf("expected 1 chat badge message, got %d err=%v", len(msgs.Items), err)
	}
	if msgs.Items[0].Kind != protocol.MessageKindWorkCard || msgs.Items[0].SenderID != "system" {
		t.Fatalf("unexpected badge message: %+v", msgs.Items[0])
	}

	// Calling OnWorkItemChanged immediately with unchanged item must also suppress outbound HTTP call
	svc.OnWorkItemChanged(env.ctx, wi, false, nil)
	mu.Lock()
	if len(remoteCalls) != 0 {
		t.Fatalf("expected unchanged snapshot to suppress outbound call, got %v", remoteCalls)
	}
	mu.Unlock()

	// 2) Inbound PR referencing #12 -> transitions work item to in_review + adds PR link
	prOpen := []byte(`{"action":"opened","number":45,"pull_request":{"number":45,"title":"Fix #12 race","body":"closes #12","html_url":"https://github.com/acme/core/pull/45","state":"open","merged":false,"head":{"ref":"fix/race"}}}`)
	_, err = svc.HandleWebhook(env.ctx, "github", connResp.Connection.ID, http.Header{
		"X-GitHub-Event":      []string{"pull_request"},
		"X-Hub-Signature-256": []string{signGitHub(sec, prOpen)},
	}, prOpen)
	if err != nil {
		t.Fatalf("PR open webhook: %v", err)
	}
	wi, _ = env.store.GetWorkItem(env.ctx, env.channelID, wi.ID)
	if wi.Status != protocol.WorkItemStatusInReview {
		t.Fatalf("expected status in_review, got %s", wi.Status)
	}

	// 3) Inbound check_run pending -> success -> failure updates ci_status & edits chat badge in place
	for _, tc := range []struct {
		status     string
		conclusion string
		wantCI     string
	}{
		{"in_progress", "", "pending"},
		{"completed", "success", "success"},
		{"completed", "failure", "failure"},
	} {
		ciBody, _ := json.Marshal(map[string]any{
			"action": "completed",
			"check_run": map[string]any{
				"status":        tc.status,
				"conclusion":    tc.conclusion,
				"head_branch":   "fix/race",
				"pull_requests": []map[string]any{{"number": 45}},
			},
		})
		_, err = svc.HandleWebhook(env.ctx, "github", connResp.Connection.ID, http.Header{
			"X-GitHub-Event":      []string{"check_run"},
			"X-Hub-Signature-256": []string{signGitHub(sec, ciBody)},
		}, ciBody)
		if err != nil {
			t.Fatalf("check_run webhook (%s): %v", tc.wantCI, err)
		}
		prLink, err := svc.getSCMWorkLinkByExternal(env.ctx, connResp.Connection.ID, protocol.ScmLinkKindPullRequest, 45)
		if err != nil || prLink.CIStatus == nil || *prLink.CIStatus != tc.wantCI {
			t.Fatalf("expected ci_status=%s, got %+v err=%v", tc.wantCI, prLink.CIStatus, err)
		}
	}

	// Badge message should have been edited in-place (still 1 message, EditedAt != nil)
	msgs, _ = env.store.ListMessages(env.ctx, env.channelID, env.convID, nil, nil, 20)
	if len(msgs.Items) != 1 || msgs.Items[0].EditedAt == nil || !strings.Contains(msgs.Items[0].BodyText, "CI:failure") {
		t.Fatalf("expected single in-place edited badge with CI:failure, got count=%d msg=%+v", len(msgs.Items), msgs.Items)
	}

	// 4) Inbound PR merged -> marks work item done & 100%
	prMerged := []byte(`{"action":"closed","number":45,"pull_request":{"number":45,"title":"Fix #12 race","body":"","html_url":"https://github.com/acme/core/pull/45","state":"closed","merged":true,"head":{"ref":"fix/race"}}}`)
	_, err = svc.HandleWebhook(env.ctx, "github", connResp.Connection.ID, http.Header{
		"X-GitHub-Event":      []string{"pull_request"},
		"X-Hub-Signature-256": []string{signGitHub(sec, prMerged)},
	}, prMerged)
	if err != nil {
		t.Fatalf("PR merge webhook: %v", err)
	}
	wi, _ = env.store.GetWorkItem(env.ctx, env.channelID, wi.ID)
	if wi.Status != protocol.WorkItemStatusDone || wi.ProgressPct != 100 {
		t.Fatalf("expected done/100, got %s/%d", wi.Status, wi.ProgressPct)
	}

	// 5) Outbound: CreateWorkItem with CreateSCMIssue=true -> creates remote issue & PatchWorkItem closes it
	createSCM := true
	createdWI, err := env.workSvc.CreateWorkItem(env.ctx, env.channelID, env.ownerID, protocol.CreateWorkItemRequest{
		Title:           "Outbound task",
		CreateSCMIssue:  &createSCM,
		SCMConnectionID: &connResp.Connection.ID,
	})
	if err != nil {
		t.Fatalf("CreateWorkItem outbound: %v", err)
	}
	views, _ = env.store.QueryWorkViews(env.ctx, env.channelID, store.WorkViewsFilter{})
	var found78 bool
	for _, l := range views.SCMLinks {
		if l.WorkItemID == createdWI.ID && l.ExternalNumber == 78 {
			found78 = true
		}
	}
	if !found78 {
		t.Fatalf("expected scm_work_link #78 for created work item, got %+v", views.SCMLinks)
	}

	doneStatus := protocol.WorkItemStatusDone
	if _, err := env.workSvc.PatchWorkItem(env.ctx, env.channelID, env.ownerID, createdWI.ID, protocol.PatchWorkItemRequest{
		Status: &doneStatus,
	}); err != nil {
		t.Fatalf("PatchWorkItem: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(remoteCalls) != 2 {
		t.Fatalf("expected 2 outbound calls (create + patch), got %d: %v", len(remoteCalls), remoteCalls)
	}
	if !strings.HasPrefix(remoteCalls[0], "POST /repos/acme/core/issues") || !strings.HasPrefix(remoteCalls[1], "PATCH /repos/acme/core/issues/78") {
		t.Fatalf("unexpected outbound calls: %v", remoteCalls)
	}
}

func TestSCMGiteeAndGitLabOutboundAndPipelineSync(t *testing.T) {
	env := setupSCMTestEnv(t)

	var giteeIssueCreated, gitlabIssueCreated atomic.Bool
	var giteeUpdates atomic.Int32
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v5/repos/acme/issues":
			giteeIssueCreated.Store(true)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":901,"number":"I9ABC1","html_url":"https://gitee.com/acme/repo/issues/I9ABC1?from=hook","state":"open"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v5/repos/acme/issues/I9ABC1":
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil && payload["repo"] == "repo" && payload["body"] == "revised body" {
				giteeUpdates.Add(1)
			}
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/api/v4/projects/") && strings.HasSuffix(r.URL.Path, "/issues"):
			gitlabIssueCreated.Store(true)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"iid":55,"web_url":"https://gitlab.com/acme/repo/-/issues/55","state":"opened"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer mockSrv.Close()

	svc, err := NewService(env.ctx, Config{
		Store: env.store, Gate: env.gate, IM: env.imSvc, Broadcaster: env.bcast, Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	env.workSvc.SetHooks(svc)

	geSec := "ge_sec"
	geConn, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGitee, BaseURL: mockSrv.URL, RepoFullName: "acme/repo",
		AccessToken: "ge_tok", WebhookSecret: &geSec,
	})
	if err != nil {
		t.Fatalf("gitee CreateConnection: %v", err)
	}

	glSec := "gl_sec"
	glConn, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGitlab, BaseURL: mockSrv.URL, RepoFullName: "acme/repo",
		AccessToken: "gl_tok", WebhookSecret: &glSec,
	})
	if err != nil {
		t.Fatalf("gitlab CreateConnection: %v", err)
	}

	createSCM := true
	giteeItem, err := env.workSvc.CreateWorkItem(env.ctx, env.channelID, env.ownerID, protocol.CreateWorkItemRequest{
		Title: "Gitee task", CreateSCMIssue: &createSCM, SCMConnectionID: &geConn.Connection.ID,
	})
	if err != nil {
		t.Fatalf("CreateWorkItem gitee: %v", err)
	}
	if !giteeIssueCreated.Load() {
		t.Fatalf("expected Gitee issue creation call")
	}
	giteeItem.DescriptionMD = "revised body"
	svc.OnWorkItemChanged(env.ctx, giteeItem, false, nil)
	svc.OnWorkItemChanged(env.ctx, giteeItem, false, nil)
	if count := giteeUpdates.Load(); count != 1 {
		t.Fatalf("expected one Gitee body update at the short-code URL, got %d", count)
	}

	if _, err := env.workSvc.CreateWorkItem(env.ctx, env.channelID, env.ownerID, protocol.CreateWorkItemRequest{
		Title: "GitLab task", CreateSCMIssue: &createSCM, SCMConnectionID: &glConn.Connection.ID,
	}); err != nil {
		t.Fatalf("CreateWorkItem gitlab: %v", err)
	}
	if !gitlabIssueCreated.Load() {
		t.Fatalf("expected GitLab issue creation call")
	}

	// GitLab MR + Pipeline webhook sync
	mrBody := []byte(`{"object_kind":"merge_request","object_attributes":{"iid":9,"title":"feat: gitlab sync","description":"","url":"https://gitlab.com/acme/repo/-/merge_requests/9","state":"opened","action":"open","source_branch":"feat/gl"}}`)
	if _, err := svc.HandleWebhook(env.ctx, "gitlab", glConn.Connection.ID, http.Header{
		"X-Gitlab-Token": []string{glSec},
	}, mrBody); err != nil {
		t.Fatalf("gitlab MR webhook: %v", err)
	}
	pipeBody := []byte(`{"object_kind":"pipeline","object_attributes":{"status":"success","ref":"refs/heads/feat/gl"}}`)
	if _, err := svc.HandleWebhook(env.ctx, "gitlab", glConn.Connection.ID, http.Header{
		"X-Gitlab-Token": []string{glSec},
	}, pipeBody); err != nil {
		t.Fatalf("gitlab pipeline webhook: %v", err)
	}
	mrLink, err := svc.getSCMWorkLinkByExternal(env.ctx, glConn.Connection.ID, protocol.ScmLinkKindPullRequest, 9)
	if err != nil || mrLink.CIStatus == nil || *mrLink.CIStatus != "success" {
		t.Fatalf("expected gitlab MR CIStatus=success, got %+v err=%v", mrLink.CIStatus, err)
	}
}

func TestSCMConcurrentNewIssueAndBadgeSerialization(t *testing.T) {
	env := setupSCMTestEnv(t)
	svc, err := NewService(env.ctx, Config{
		Store:       env.store,
		Gate:        env.gate,
		IM:          env.imSvc,
		Broadcaster: env.bcast,
		Clock:       env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	sec := "conc_secret"
	connResp, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGithub, BaseURL: "https://github.com", RepoFullName: "acme/conc",
		AccessToken: "ghp_conc", WebhookSecret: &sec,
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}

	const workers = 16
	issueBody := []byte(`{"action":"opened","issue":{"number":500,"title":"Concurrent issue #500","body":"race test","html_url":"https://github.com/acme/conc/issues/500","state":"open"}}`)
	issueSig := signGitHub(sec, issueBody)

	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, hErr := svc.HandleWebhook(env.ctx, "github", connResp.Connection.ID, http.Header{
				"X-GitHub-Event":      []string{"issues"},
				"X-Hub-Signature-256": []string{issueSig},
			}, issueBody)
			errs <- hErr
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for hErr := range errs {
		if hErr != nil {
			t.Fatalf("concurrent issue webhook failed: %v", hErr)
		}
	}

	views, err := env.store.QueryWorkViews(env.ctx, env.channelID, store.WorkViewsFilter{})
	if err != nil {
		t.Fatalf("QueryWorkViews: %v", err)
	}
	if len(views.Items) != 1 || len(views.SCMLinks) != 1 {
		t.Fatalf("expected exactly 1 work_item and 1 scm_work_link, got items=%d links=%d", len(views.Items), len(views.SCMLinks))
	}
	msgs, err := env.store.ListMessages(env.ctx, env.channelID, env.convID, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	badgeCount := 0
	for _, m := range msgs.Items {
		if m.Kind == protocol.MessageKindWorkCard && strings.HasPrefix(m.ClientMsgID, "scm_badge_") {
			badgeCount++
		}
	}
	if badgeCount != 1 || len(msgs.Items) != 1 {
		t.Fatalf("expected exactly 1 badge message, got badgeCount=%d total=%d", badgeCount, len(msgs.Items))
	}

	// Also verify concurrent identical new-PR webhooks serialize cleanly
	prBody := []byte(`{"action":"opened","number":600,"pull_request":{"number":600,"title":"Concurrent PR #600","body":"pr race","html_url":"https://github.com/acme/conc/pull/600","state":"open","merged":false,"head":{"ref":"feat/conc"}}}`)
	prSig := signGitHub(sec, prBody)
	startPR := make(chan struct{})
	prErrs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startPR
			_, hErr := svc.HandleWebhook(env.ctx, "github", connResp.Connection.ID, http.Header{
				"X-GitHub-Event":      []string{"pull_request"},
				"X-Hub-Signature-256": []string{prSig},
			}, prBody)
			prErrs <- hErr
		}()
	}
	close(startPR)
	wg.Wait()
	close(prErrs)
	for hErr := range prErrs {
		if hErr != nil {
			t.Fatalf("concurrent PR webhook failed: %v", hErr)
		}
	}

	views, err = env.store.QueryWorkViews(env.ctx, env.channelID, store.WorkViewsFilter{})
	if err != nil {
		t.Fatalf("QueryWorkViews after PR: %v", err)
	}
	if len(views.Items) != 2 || len(views.SCMLinks) != 2 {
		t.Fatalf("expected 2 work_items and 2 scm_work_links after PR, got items=%d links=%d", len(views.Items), len(views.SCMLinks))
	}
	msgs, err = env.store.ListMessages(env.ctx, env.channelID, env.convID, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages after PR: %v", err)
	}
	if len(msgs.Items) != 2 {
		t.Fatalf("expected 2 badge messages (1 per item), got %d", len(msgs.Items))
	}
}

func TestSCMGiteeTimestampOverflowAndNegativeRejected(t *testing.T) {
	env := setupSCMTestEnv(t)
	env.nowMs.Store(1730000000808)

	svc, err := NewService(env.ctx, Config{
		Store: env.store,
		Gate:  env.gate,
		Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	giteeSecret := "gitee_overflow_sec"
	giteeConn, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider: protocol.ScmProviderGitee, BaseURL: "https://gitee.com", RepoFullName: "org/ge",
		AccessToken: "tok", WebhookSecret: &giteeSecret,
	})
	if err != nil {
		t.Fatalf("create gitee conn: %v", err)
	}

	// nowMs - (-9223370306854775 * 1000) == math.MinInt64; plus direct negative/min/max boundary values
	badTimestamps := []string{
		"-9223370306854775",
		strconv.FormatInt(math.MinInt64, 10),
		strconv.FormatInt(math.MinInt64/1000, 10),
		"-1",
		"0",
		strconv.FormatInt(math.MaxInt64, 10),
	}
	for _, ts := range badTimestamps {
		sig := signGitee(giteeSecret, ts)
		_, hErr := svc.HandleWebhook(env.ctx, "gitee", giteeConn.Connection.ID, http.Header{
			"X-Gitee-Timestamp": []string{ts},
			"X-Gitee-Token":     []string{sig},
		}, []byte(`{}`))
		if !errors.Is(hErr, ErrInvalidWebhookSignature) {
			t.Fatalf("expected ErrInvalidWebhookSignature for Gitee ts=%q, got %v", ts, hErr)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/scm/gitee/"+giteeConn.Connection.ID, bytes.NewReader([]byte(`{}`)))
		req.Header.Set("X-Gitee-Timestamp", ts)
		req.Header.Set("X-Gitee-Token", sig)
		req.SetPathValue("provider", "gitee")
		req.SetPathValue("bindingId", giteeConn.Connection.ID)
		rec := httptest.NewRecorder()
		svc.ServeWebhook(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected HTTP 401 for Gitee ts=%q, got %d body=%s", ts, rec.Code, rec.Body.String())
		}
	}
}

func TestSCMCreateConnectionBaseURLAndRepoValidation(t *testing.T) {
	env := setupSCMTestEnv(t)
	svc, err := NewService(env.ctx, Config{
		Store: env.store,
		Gate:  env.gate,
		Clock: env.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	invalidBaseURLs := []string{
		"http://:8080",
		"https://",
		"https://user:pass@example.com",
		"https://user@example.com",
		"https://example.com?foo=bar",
		"https://example.com#frag",
		"javascript:alert(1)",
		"file:///etc/passwd",
	}
	for _, u := range invalidBaseURLs {
		_, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
			Provider:     protocol.ScmProviderGithub,
			BaseURL:      u,
			RepoFullName: "owner/repo",
			AccessToken:  "tok",
		})
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation for invalid base_url %q, got %v", u, err)
		}
	}

	invalidRepos := []string{
		"../admin",
		"owner/repo?evil=1",
		"owner/repo#frag",
		"owner/../secret",
		"owner/./secret",
		"owner//repo",
		"/owner/repo",
		"owner/repo/",
		"owner/repo%2f..",
		`owner\repo`,
		"owner/my repo",
		"singleword",
	}
	for _, repo := range invalidRepos {
		for _, prov := range []protocol.ScmProvider{protocol.ScmProviderGithub, protocol.ScmProviderGitee, protocol.ScmProviderGitlab} {
			_, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
				Provider:     prov,
				BaseURL:      "https://example.com",
				RepoFullName: repo,
				AccessToken:  "tok",
			})
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("expected ErrValidation for provider=%s repo_full_name=%q, got %v", prov, repo, err)
			}
		}
	}

	// Extra segment rejected for GitHub/Gitee, allowed for GitLab subgroups
	for _, prov := range []protocol.ScmProvider{protocol.ScmProviderGithub, protocol.ScmProviderGitee} {
		_, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
			Provider:     prov,
			BaseURL:      "https://example.com",
			RepoFullName: "owner/sub/repo",
			AccessToken:  "tok",
		})
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation for 3-segment repo on %s, got %v", prov, err)
		}
	}
	if _, err := svc.CreateConnection(env.ctx, env.channelID, env.ownerID, protocol.CreateScmConnectionRequest{
		Provider:     protocol.ScmProviderGitlab,
		BaseURL:      "https://gitlab.example.com",
		RepoFullName: "org/sub.group/my-repo_1",
		AccessToken:  "tok",
	}); err != nil {
		t.Fatalf("expected valid GitLab subgroup repo_full_name to succeed, got %v", err)
	}
}
