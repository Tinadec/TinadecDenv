package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/work"
)

type stubRuntimeNodes struct{}

func (stubRuntimeNodes) ListRuntimeNodes(_ context.Context, _, spaceID string) ([]work.RuntimeNodeSummary, error) {
	return []work.RuntimeNodeSummary{
		{NodeID: "ofn_1", NodeName: "Workstation", SpaceID: spaceID, Ring: "office", Online: true, ProviderProxyEnabled: true},
	}, nil
}

func (stubRuntimeNodes) ListRuntimeActiveThreads(_ context.Context, _, spaceID string) ([]work.RuntimeThreadSummary, error) {
	return []work.RuntimeThreadSummary{
		{ThreadID: "wth_1", SpaceID: spaceID, ParentConversationID: "cnv_general", Title: "Fix Bug", NodeID: "ofn_1", ProjectID: "prj_1", Status: "running"},
	}, nil
}

func TestProjects_DeliveryFields_DispatchQueue_Autopilot_RuntimePanel(t *testing.T) {
	ctx := context.Background()
	st, _, svc, _, _, nowMs, chID := setupWorkFixture(t)
	svc.SetRuntimeNodeSource(stubRuntimeNodes{})

	ownerID := "usr_owner"
	guestID := "usr_guest"
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{
		ChannelID:   chID,
		UserID:      guestID,
		Handle:      "guest",
		DisplayName: "Guest",
		BaseRole:    protocol.BaseRoleGuest,
		JoinedAt:    nowMs.Load(),
		UpdatedAt:   nowMs.Load(),
	}, 20, nowMs.Load()); err != nil {
		t.Fatalf("JoinChannelWithQuotaCheck(guest): %v", err)
	}

	// Verify PG DDL export contains all required tables & columns
	pgSQL := strings.Join(work.BuildPGProjectSchemaSQL(), "\n")
	for _, want := range []string{"projects", "project_scm_bindings", "project_autopilot_rules", "work_dispatch_queue", "project_id", "linked_thread_id", "git_branch", "pr_url", "ci_status", "acceptance_status"} {
		if !strings.Contains(pgSQL, want) {
			t.Fatalf("BuildPGProjectSchemaSQL missing %q", want)
		}
	}

	// 1. First-class Project CRUD + Guest zero-visibility
	proj, err := svc.CreateProject(ctx, chID, ownerID, protocol.CreateProjectRequest{
		SpaceID: chID,
		Slug:    "denv-core",
		Name:    "Denv Core",
	})
	if err != nil || proj.ID == "" || proj.Slug != "denv-core" {
		t.Fatalf("CreateProject: err=%v proj=%+v", err, proj)
	}
	if _, err := svc.ListProjects(ctx, chID, guestID, "", false); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("expected guest ErrForbidden on ListProjects, got %v", err)
	}

	// 2. Project SCM Binding (native CNB multi-segment repo, encrypted credential_ref only)
	bindResp, err := svc.CreateProjectScmBinding(ctx, chID, ownerID, proj.ID, protocol.CreateProjectScmBindingRequest{
		Provider:     protocol.ScmProviderCnb,
		BaseURL:      "https://cnb.cool",
		RepoFullName: "tinadec/platform/denv",
		AccessToken:  "super-secret-cnb-token",
	})
	if err != nil || bindResp.Binding.CredentialRef == "" || strings.Contains(bindResp.Binding.CredentialRef, "super-secret") {
		t.Fatalf("CreateProjectScmBinding(cnb): err=%v resp=%+v", err, bindResp)
	}

	// 3. WorkItem owned by Project with delivery fields
	branch := "feat/project-v4"
	prURL := "https://cnb.cool/tinadec/platform/denv/-/pulls/42"
	ciPending := protocol.WorkItemCiStatusPending
	accPending := protocol.WorkItemAcceptanceStatusPending
	wi, err := svc.CreateWorkItem(ctx, chID, ownerID, protocol.CreateWorkItemRequest{
		Title:            "Implement Unified Node Bus",
		ProjectID:        &proj.ID,
		GitBranch:        &branch,
		PRURL:            &prURL,
		CIStatus:         &ciPending,
		AcceptanceStatus: &accPending,
	})
	if err != nil {
		t.Fatalf("CreateWorkItem: %v", err)
	}
	if wi.ProjectID == nil || *wi.ProjectID != proj.ID || wi.GitBranch == nil || *wi.GitBranch != branch {
		t.Fatalf("expected hydrated delivery fields on WorkItemDto, got %+v", wi)
	}
	views, err := svc.QueryViews(ctx, chID, ownerID, work.QueryViewsParams{ProjectID: &proj.ID})
	if err != nil || len(views.Items) != 1 || views.Items[0].ID != wi.ID {
		t.Fatalf("QueryViews(ProjectID): err=%v items=%+v", err, views.Items)
	}

	// 4. Explicit Dispatch Queue Lifecycle + Lease Expiry Requeue/Blocked
	disp, err := svc.EnqueueDispatch(ctx, chID, ownerID, work.EnqueueDispatchRequest{
		ProjectID:   proj.ID,
		WorkItemID:  wi.ID,
		ModeSlug:    "team",
		MaxAttempts: 2,
	})
	if err != nil || disp.Status != protocol.DispatchLifecycleStatusQueued {
		t.Fatalf("EnqueueDispatch: err=%v disp=%+v", err, disp)
	}
	// Invalid jump queued -> running MUST fail with ErrConflict
	if _, err := svc.TransitionDispatch(ctx, chID, disp.DispatchID, work.TransitionDispatchRequest{
		TargetStatus: protocol.DispatchLifecycleStatusRunning,
	}); !errors.Is(err, work.ErrConflict) {
		t.Fatalf("expected ErrConflict for queued->running skip, got %v", err)
	}
	// Valid lifecycle: queued -> claimed -> worktree_ready -> running -> in_review -> done
	disp, err = svc.TransitionDispatch(ctx, chID, disp.DispatchID, work.TransitionDispatchRequest{
		TargetStatus: protocol.DispatchLifecycleStatusClaimed,
		LeaseOwner:   "ofn_1",
		LeaseTTLMs:   60_000,
	})
	if err != nil || disp.Attempts != 1 {
		t.Fatalf("claim failed: %v", err)
	}
	disp, err = svc.TransitionDispatch(ctx, chID, disp.DispatchID, work.TransitionDispatchRequest{
		TargetStatus: protocol.DispatchLifecycleStatusWorktreeReady,
		WorktreePath: "worktrees/dsp_1",
		GitBranch:    "feat/dsp-1",
	})
	if err != nil {
		t.Fatalf("worktree_ready failed: %v", err)
	}
	disp, err = svc.TransitionDispatch(ctx, chID, disp.DispatchID, work.TransitionDispatchRequest{
		TargetStatus: protocol.DispatchLifecycleStatusRunning,
		ThreadID:     "wth_run_1",
	})
	if err != nil {
		t.Fatalf("running failed: %v", err)
	}
	exitZero := 0
	disp, err = svc.TransitionDispatch(ctx, chID, disp.DispatchID, work.TransitionDispatchRequest{
		TargetStatus: protocol.DispatchLifecycleStatusInReview,
		PRURL:        "https://cnb.cool/tinadec/platform/denv/-/pulls/99",
		CIStatus:     "passed",
		Evidence:     &work.DispatchEvidence{Summary: "All tests pass", TestExitCode: &exitZero},
	})
	if err != nil {
		t.Fatalf("in_review failed: %v", err)
	}
	disp, err = svc.TransitionDispatch(ctx, chID, disp.DispatchID, work.TransitionDispatchRequest{
		TargetStatus: protocol.DispatchLifecycleStatusDone,
	})
	if err != nil || disp.Status != protocol.DispatchLifecycleStatusDone {
		t.Fatalf("done failed: err=%v status=%s", err, disp.Status)
	}
	// Verify WorkItem was hydrated with updated PRURL / CIStatus / AcceptanceStatus=approved
	refreshedWI, err := svc.GetWorkItem(ctx, chID, ownerID, wi.ID)
	if err != nil || refreshedWI.AcceptanceStatus == nil || *refreshedWI.AcceptanceStatus != protocol.WorkItemAcceptanceStatusApproved {
		t.Fatalf("expected work item acceptance_status=approved, got %+v err=%v", refreshedWI, err)
	}

	// Test lease expiry sweep: requeues attempt 1 (< max 2), blocks attempt 2 (== max 2)
	d2, _ := svc.EnqueueDispatch(ctx, chID, ownerID, work.EnqueueDispatchRequest{ProjectID: proj.ID, MaxAttempts: 2})
	_, _ = svc.TransitionDispatch(ctx, chID, d2.DispatchID, work.TransitionDispatchRequest{TargetStatus: protocol.DispatchLifecycleStatusClaimed, LeaseTTLMs: 1000})
	nowMs.Add(2000)
	swept, err := svc.SweepExpiredDispatches(ctx, chID)
	if err != nil || len(swept) != 1 || swept[0].Status != protocol.DispatchLifecycleStatusQueued {
		t.Fatalf("expected first expiry to requeue, got %+v err=%v", swept, err)
	}
	_, _ = svc.TransitionDispatch(ctx, chID, d2.DispatchID, work.TransitionDispatchRequest{TargetStatus: protocol.DispatchLifecycleStatusClaimed, LeaseTTLMs: 1000})
	nowMs.Add(2000)
	swept, err = svc.SweepExpiredDispatches(ctx, chID)
	if err != nil || len(swept) != 1 || swept[0].Status != protocol.DispatchLifecycleStatusBlocked {
		t.Fatalf("expected second expiry to mark blocked, got %+v err=%v", swept, err)
	}
	retried, err := svc.RetryDispatch(ctx, chID, ownerID, d2.DispatchID)
	if err != nil || retried.Status != protocol.DispatchLifecycleStatusQueued {
		t.Fatalf("RetryDispatch failed: err=%v status=%s", err, retried.Status)
	}

	// 5. Autopilot Rule Evaluator (all 4 trigger kinds: cron, scm_issue, scm_pr_comment, scm_ci_failed)
	_, err = svc.CreateProjectAutopilotRule(ctx, chID, ownerID, proj.ID, protocol.CreateProjectAutopilotRuleRequest{
		Name:              "Daily Cron Audit",
		TriggerKind:       protocol.AutopilotTriggerKindCron,
		TriggerConfigJSON: map[string]json.RawMessage{"expression": json.RawMessage(`"30 9 * * *"`)},
	})
	if err != nil {
		t.Fatalf("create cron rule: %v", err)
	}
	_, err = svc.CreateProjectAutopilotRule(ctx, chID, ownerID, proj.ID, protocol.CreateProjectAutopilotRuleRequest{
		Name:              "AI Fix Label",
		TriggerKind:       protocol.AutopilotTriggerKindSCMIssue,
		TriggerConfigJSON: map[string]json.RawMessage{"labels": json.RawMessage(`["ai-fix"]`)},
	})
	if err != nil {
		t.Fatalf("create scm_issue rule: %v", err)
	}
	_, err = svc.CreateProjectAutopilotRule(ctx, chID, ownerID, proj.ID, protocol.CreateProjectAutopilotRuleRequest{
		Name:              "PR Comment Command",
		TriggerKind:       protocol.AutopilotTriggerKindSCMPRComment,
		TriggerConfigJSON: map[string]json.RawMessage{"contains": json.RawMessage(`"@ai"`)},
	})
	if err != nil {
		t.Fatalf("create scm_pr_comment rule: %v", err)
	}
	_, err = svc.CreateProjectAutopilotRule(ctx, chID, ownerID, proj.ID, protocol.CreateProjectAutopilotRuleRequest{
		Name:              "CI Failure Auto-Repair",
		TriggerKind:       protocol.AutopilotTriggerKindSCMCIFailed,
		TriggerConfigJSON: map[string]json.RawMessage{"branches": json.RawMessage(`["main","feat/cnb"]`)},
	})
	if err != nil {
		t.Fatalf("create scm_ci_failed rule: %v", err)
	}

	cronTime := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	resCron, err := svc.EvaluateAutopilotRules(ctx, work.AutopilotEvent{Kind: protocol.AutopilotTriggerKindCron, ChannelID: chID, ProjectID: proj.ID, Now: cronTime})
	if err != nil || len(resCron) != 1 {
		t.Fatalf("expected 1 cron match, got %d err=%v", len(resCron), err)
	}
	// Same minute dedup
	resCronDup, _ := svc.EvaluateAutopilotRules(ctx, work.AutopilotEvent{Kind: protocol.AutopilotTriggerKindCron, ChannelID: chID, ProjectID: proj.ID, Now: cronTime})
	if len(resCronDup) != 0 {
		t.Fatalf("expected cron minute deduplication, got %d", len(resCronDup))
	}
	resIssue, _ := svc.EvaluateAutopilotRules(ctx, work.AutopilotEvent{Kind: protocol.AutopilotTriggerKindSCMIssue, ChannelID: chID, RepoFullName: "tinadec/platform/denv", Labels: []string{"ai-fix"}})
	if len(resIssue) != 1 {
		t.Fatalf("expected 1 scm_issue match via repo binding lookup, got %d", len(resIssue))
	}
	resPR, _ := svc.EvaluateAutopilotRules(ctx, work.AutopilotEvent{Kind: protocol.AutopilotTriggerKindSCMPRComment, ChannelID: chID, ProjectID: proj.ID, CommentBody: "Hey @ai please fix lint"})
	if len(resPR) != 1 {
		t.Fatalf("expected 1 scm_pr_comment match, got %d", len(resPR))
	}
	resCI, _ := svc.EvaluateAutopilotRules(ctx, work.AutopilotEvent{Kind: protocol.AutopilotTriggerKindSCMCIFailed, ChannelID: chID, ProjectID: proj.ID, Branch: "feat/cnb"})
	if len(resCI) != 1 {
		t.Fatalf("expected 1 scm_ci_failed match, got %d", len(resCI))
	}

	// 6. Unified Runtime Panel aggregation
	panel, err := svc.GetRuntimePanel(ctx, chID, ownerID, chID)
	if err != nil {
		t.Fatalf("GetRuntimePanel: %v", err)
	}
	if panel.OnlineNodeCount != 1 || len(panel.ActiveThreads) != 1 || panel.ProjectCount != 1 || panel.ActiveAutopilotRules != 4 {
		t.Fatalf("unexpected RuntimePanelSnapshot: %+v", panel)
	}
}
