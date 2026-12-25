package work_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/auth"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/work"
)

type recordingNodeDispatcher struct {
	mu       sync.Mutex
	calls    []work.NodeDispatchRequest
	runs     []string
	activeID string
	onSend   func(work.NodeDispatchRequest, string, string)
}

func (r *recordingNodeDispatcher) IsWorkSessionActive(_ context.Context, threadID, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activeID != "" && (id == "" || id == r.activeID), nil
}

func (r *recordingNodeDispatcher) DispatchWorkSession(_ context.Context, req work.NodeDispatchRequest) (work.NodeDispatchResult, error) {
	r.mu.Lock()
	n := len(r.calls) + 1
	tid := req.ThreadID
	if tid == "" {
		tid = fmt.Sprintf("wth_live_%d", n)
	}
	run := fmt.Sprintf("wdisp_live_%d", n)
	if err := req.BeforeSend(tid, run); err != nil {
		r.mu.Unlock()
		return work.NodeDispatchResult{}, err
	}
	r.calls = append(r.calls, req)
	r.runs = append(r.runs, run)
	r.activeID = run
	r.mu.Unlock()
	if r.onSend != nil {
		r.onSend(req, tid, run)
	}
	return work.NodeDispatchResult{ThreadID: tid, DispatchID: run, NodeID: req.NodeID}, nil
}

type multiNodeRuntime struct {
	nodes []work.RuntimeNodeSummary
}

func (m multiNodeRuntime) ListRuntimeNodes(_ context.Context, _, _ string) ([]work.RuntimeNodeSummary, error) {
	return m.nodes, nil
}

func (m multiNodeRuntime) ListRuntimeActiveThreads(_ context.Context, _, _ string) ([]work.RuntimeThreadSummary, error) {
	return nil, nil
}

func TestDoc08_AllFiveFullClosureLoops(t *testing.T) {
	ctx := context.Background()
	_, _, svc, _, _, nowMs, chID := setupWorkFixture(t)
	ownerID := "usr_owner"

	rt := multiNodeRuntime{
		nodes: []work.RuntimeNodeSummary{
			{NodeID: "node_home_pc", NodeName: "Home PC", SpaceID: chID, Ring: "office", Online: false},
			{NodeID: "node_laptop", NodeName: "Work Laptop", SpaceID: chID, Ring: "office", Online: true},
		},
	}
	svc.SetRuntimeNodeSource(rt)
	dispRec := &recordingNodeDispatcher{}
	svc.SetNodeSessionDispatcher(dispRec)

	// Verify PG DDL includes new Doc 08 tables & tracker columns
	pgSQL := strings.Join(work.BuildPGProjectSchemaSQL(), "\n")
	for _, want := range []string{"companion_policies", "project_assistant_configs", "external_tracker_provider", "external_tracker_key"} {
		if !strings.Contains(pgSQL, want) {
			t.Fatalf("BuildPGProjectSchemaSQL missing %q", want)
		}
	}

	// Create project
	proj, err := svc.CreateProject(ctx, chID, ownerID, protocol.CreateProjectRequest{
		SpaceID: chID,
		Slug:    "closure-v8",
		Name:    "Closure Platform",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// --- LOOP 3: Companion Policies (Unified Soul vs Per-Device Clone) + NL Agent Self-Config Diff & Apply ---
	plan, err := svc.CompileAgentConfig(ctx, chID, ownerID, protocol.CompileAgentConfigRequest{
		ProjectID:       &proj.ID,
		CompanionID:     strPtr("cmp_lead"),
		InstructionText: "设为统一灵魂，支持 Team 和 ArtEx 以及 Claude Code，把项目笔记共享给项目；同时给这个项目开严谨模式、先评审方案 Spec，并在 CI 失败时提醒我",
	})
	if err != nil {
		t.Fatalf("CompileAgentConfig: %v", err)
	}
	if len(plan.Diffs) < 4 || plan.CompiledCompanionPolicy == nil || plan.CompiledProjectPatch == nil || plan.CompiledAssistantConfig == nil {
		t.Fatalf("expected multi-target compiled diffs, got %+v", plan)
	}

	applied, err := svc.ApplyAgentConfig(ctx, chID, ownerID, protocol.ApplyAgentConfigRequest{
		PlanID:                  plan.PlanID,
		CompanionID:             plan.CompanionID,
		ProjectID:               plan.ProjectID,
		CompiledCompanionPolicy: plan.CompiledCompanionPolicy,
		CompiledProjectPatch:    plan.CompiledProjectPatch,
		CompiledAssistantConfig: plan.CompiledAssistantConfig,
	})
	if err != nil || !applied.Ok || applied.CompanionPolicy == nil || applied.Project == nil || applied.AssistantConfig == nil {
		t.Fatalf("ApplyAgentConfig: err=%v applied=%+v", err, applied)
	}
	if applied.CompanionPolicy.TopologyMode != protocol.CompanionTopologyModeUnifiedSoul {
		t.Fatalf("expected unified_soul, got %s", applied.CompanionPolicy.TopologyMode)
	}
	if applied.Project.GovernanceMode == nil || *applied.Project.GovernanceMode != protocol.ProjectGovernanceModeStructured {
		t.Fatalf("expected structured project governance after apply, got %+v", applied.Project.GovernanceMode)
	}

	// Verify multi-device topology selection: unified_soul falls back from offline home PC to online laptop
	_, err = svc.UpsertCompanionPolicy(ctx, chID, ownerID, "cmp_lead", protocol.UpsertCompanionPolicyRequest{
		PreferredNodeIds: []string{"node_home_pc"},
	})
	if err != nil {
		t.Fatalf("UpsertCompanionPolicy: %v", err)
	}
	picked := svc.SelectOnlineNodeForDispatch(ctx, chID, chID, "", "cmp_lead")
	if picked != "node_laptop" {
		t.Fatalf("expected unified_soul fallback to node_laptop, got %q", picked)
	}

	// Verify per_device_clone pinned to offline machine does NOT silently jump to laptop
	presetClone := protocol.CompanionPresetKindDeviceDedicatedClone
	_, err = svc.UpsertCompanionPolicy(ctx, chID, ownerID, "cmp_gpu_only", protocol.UpsertCompanionPolicyRequest{
		PresetKind:       &presetClone,
		PreferredNodeIds: []string{"node_home_pc"},
	})
	if err != nil {
		t.Fatalf("UpsertCompanionPolicy(clone): %v", err)
	}
	if got := svc.SelectOnlineNodeForDispatch(ctx, chID, chID, "", "cmp_gpu_only"); got != "" {
		t.Fatalf("expected per_device_clone pinned to offline node to return empty, got %q", got)
	}

	// --- LOOP 1 + LOOP 2: Repo Wiki Bootstrap + Real Queue Pump + Artifact Preview Backfill + Session Complete Living Memory ---
	wikiResp, err := svc.BootstrapProjectRepoWiki(ctx, chID, ownerID, proj.ID, protocol.BootstrapRepoWikiRequest{
		FocusPaths: []string{"services/server", "apps/client-web"},
	})
	if err != nil || !wikiResp.DispatchedLive || wikiResp.ThreadID == nil {
		t.Fatalf("BootstrapProjectRepoWiki: err=%v resp=%+v", err, wikiResp)
	}

	// Seed a Repo Wiki card and a WorkItem, then enqueue + RunSchedulerTick -> live Node Bus dispatch!
	_, _ = svc.CreateProjectKnowledgeCard(ctx, chID, ownerID, proj.ID, protocol.CreateProjectKnowledgeCardRequest{
		Kind:       protocol.KnowledgeCardKindRepoWiki,
		Title:      "Core Build Rule",
		ContentMD:  "Always run go test -count=1 ./...",
		AutoInject: doc07BoolPtr(true),
	})
	wi, err := svc.CreateWorkItem(ctx, chID, ownerID, protocol.CreateWorkItemRequest{
		Title:     "Ship Live Preview Acceptance",
		ProjectID: &proj.ID,
	})
	if err != nil {
		t.Fatalf("CreateWorkItem: %v", err)
	}
	_, err = svc.EnqueueDispatch(ctx, chID, ownerID, work.EnqueueDispatchRequest{
		ProjectID:  proj.ID,
		WorkItemID: wi.ID,
		ModeSlug:   "artex",
	})
	if err != nil {
		t.Fatalf("EnqueueDispatch: %v", err)
	}

	// Scheduler tick pumps queued dispatch to live online node with Context Pack!
	svc.RunSchedulerTick(ctx)
	var liveCall *work.NodeDispatchRequest
	var runID string
	for i := range dispRec.calls {
		if dispRec.calls[i].WorkItemID == wi.ID {
			liveCall = &dispRec.calls[i]
			runID = dispRec.runs[i]
			break
		}
	}
	if liveCall == nil || !strings.Contains(liveCall.PromptMD, "Core Build Rule") || !strings.Contains(liveCall.PromptMD, "Spec Gate Required") {
		t.Fatalf("expected live dispatch with pruned Context Pack, got calls=%+v", dispRec.calls)
	}

	// Node emits session.artifact with PR + meta.preview_url -> auto-backfills WorkItem + Project Assets!
	wiAfterPump, err := svc.GetWorkItem(ctx, chID, ownerID, wi.ID)
	if err != nil || wiAfterPump.LinkedThreadID == nil || *wiAfterPump.LinkedThreadID == "" {
		t.Fatalf("expected linked_thread_id synced back after PumpDispatchQueue, got err=%v wi=%+v", err, wiAfterPump)
	}
	threadID := *wiAfterPump.LinkedThreadID
	svc.OnNodeSessionArtifact(ctx, chID, threadID, runID, protocol.SessionArtifactPayload{
		DispatchID:  runID,
		ThreadID:    threadID,
		ArtifactID:  "art_pr_88",
		Kind:        protocol.SessionArtifactKindPR,
		Title:       "PR #88 Live Preview",
		URIOrBlobID: "https://github.com/Tinadec/TinadecDenv/pull/88",
		Meta: map[string]json.RawMessage{
			"preview_url": json.RawMessage(`"https://preview.tinadec.dev/pr-88"`),
		},
	})
	// Node completes session -> WorkItem moves to in_review/pending + Living Memory auto-distilled!
	svc.OnNodeSessionComplete(ctx, chID, threadID, runID, "Implemented preview sandbox and verified all unit tests.", nil)

	updatedWI, err := svc.GetWorkItem(ctx, chID, ownerID, wi.ID)
	if err != nil {
		t.Fatalf("GetWorkItem: %v", err)
	}
	if updatedWI.PRURL == nil || *updatedWI.PRURL != "https://github.com/Tinadec/TinadecDenv/pull/88" {
		t.Fatalf("expected auto-backfilled pr_url, got %+v", updatedWI.PRURL)
	}
	if updatedWI.PreviewURL == nil || *updatedWI.PreviewURL != "https://preview.tinadec.dev/pr-88" {
		t.Fatalf("expected auto-backfilled preview_url, got %+v", updatedWI.PreviewURL)
	}
	if updatedWI.Status != protocol.WorkItemStatusInReview || updatedWI.AcceptanceStatus == nil || *updatedWI.AcceptanceStatus != protocol.WorkItemAcceptanceStatusPending {
		t.Fatalf("expected in_review/pending after session.complete, got status=%s acc=%+v", updatedWI.Status, updatedWI.AcceptanceStatus)
	}

	// Human submits changes_requested -> auto-distills feedback into Living Memory AND immediately live-pumps same-thread rerun!
	callsBeforeReject := len(dispRec.calls)
	rejected, err := svc.SubmitWorkItemAcceptance(ctx, chID, ownerID, wi.ID, protocol.WorkItemAcceptanceRequest{
		Decision:  protocol.WorkItemAcceptanceStatusChangesRequested,
		CommentMD: strPtr("Please keep iframe sandbox strict and add dark mode border."),
	})
	if err != nil {
		t.Fatalf("SubmitWorkItemAcceptance(reject): %v", err)
	}
	if len(dispRec.calls) <= callsBeforeReject {
		t.Fatalf("expected immediate live dispatch rerun on acceptance reject")
	}
	rerunCall := dispRec.calls[len(dispRec.calls)-1]
	if rerunCall.ThreadID != threadID {
		t.Fatalf("expected rerun to reuse thread %q, got %q", threadID, rerunCall.ThreadID)
	}

	if rejected.RerunDispatchID == nil || !strings.Contains(rerunCall.PromptMD, "iframe sandbox strict") || rerunCall.ModeSlug != "" || rerunCall.ExecutorKind != "" {
		t.Fatalf("rerun lost feedback or replaced the thread's executor: %+v", rerunCall)
	}
	for _, late := range []string{"", runID} {
		svc.OnNodeSessionFailed(ctx, chID, threadID, late, "old failure")
		svc.OnNodeSessionComplete(ctx, chID, threadID, late, "old summary", nil)
		svc.OnNodeSessionArtifact(ctx, chID, threadID, late, protocol.SessionArtifactPayload{Kind: protocol.SessionArtifactKindPR, URIOrBlobID: "https://example.org/stale"})
	}
	running, err := svc.GetDispatch(ctx, chID, *rejected.RerunDispatchID)
	if err != nil || running.Status != protocol.DispatchLifecycleStatusRunning {
		t.Fatalf("late callback replaced rerun: %+v %v", running, err)
	}
	stillLinked, err := svc.GetWorkItem(ctx, chID, ownerID, wi.ID)
	if err != nil || stillLinked.PRURL == nil || *stillLinked.PRURL != *updatedWI.PRURL {
		t.Fatalf("late PR applied: %+v %v", stillLinked, err)
	}
	nowMs.Add(work.DefaultLeaseDurationMs + 1)
	if _, err := svc.SweepExpiredDispatches(ctx, chID); err != nil {
		t.Fatal(err)
	}
	renewed, err := svc.GetDispatch(ctx, chID, running.DispatchID)
	if err != nil || renewed.Status != protocol.DispatchLifecycleStatusRunning || renewed.LeaseExpiresAt <= nowMs.Load() {
		t.Fatalf("active lease expired: %+v %v", renewed, err)
	}
	svc.OnNodeSessionFailed(ctx, chID, threadID, dispRec.runs[len(dispRec.runs)-1], "disconnected")
	failed, err := svc.GetDispatch(ctx, chID, running.DispatchID)
	if err != nil || failed.Status != protocol.DispatchLifecycleStatusFailed || failed.LastError != "disconnected" {
		t.Fatalf("lost failure: %+v %v", failed, err)
	}

	// Confirm Living Memory cards were automatically distilled (session + acceptance feedback)
	cardsResp, err := svc.ListProjectKnowledgeCards(ctx, chID, ownerID, proj.ID)
	if err != nil {
		t.Fatalf("ListProjectKnowledgeCards: %v", err)
	}
	livingCount := 0
	for _, c := range cardsResp.Items {
		if c.Kind == protocol.KnowledgeCardKindLivingMemory {
			livingCount++
		}
	}
	if livingCount < 2 {
		t.Fatalf("expected >=2 auto-distilled living_memory cards, got %d (%+v)", livingCount, cardsResp.Items)
	}

	// --- LOOP 4: Live Squad Dispatch + Proactive Project Assistant Digest Post ---
	squad, err := svc.CreateProjectSquad(ctx, chID, ownerID, proj.ID, protocol.CreateProjectSquadRequest{
		Name:       "Alpha Delivery Squad",
		LeaderID:   "cmp_lead",
		MemberRefs: []string{"agt_coder", "cli_codex"},
	})
	if err != nil {
		t.Fatalf("CreateProjectSquad: %v", err)
	}
	sqDisp, err := svc.TriggerProjectSquadDispatch(ctx, chID, ownerID, proj.ID, squad.ID, protocol.TriggerSquadDispatchRequest{
		WorkItemID: &wi.ID,
		PromptMD:   "Coordinate backend & UI fixes for PR #88",
	})
	if err != nil || !sqDisp.DispatchedLive || sqDisp.LeaderID != "cmp_lead" {
		t.Fatalf("TriggerProjectSquadDispatch: err=%v resp=%+v", err, sqDisp)
	}

	postResp, err := svc.PostProjectAssistantDigest(ctx, chID, ownerID, proj.ID)
	if err != nil || postResp.Digest.ProjectID != proj.ID {
		t.Fatalf("PostProjectAssistantDigest: err=%v resp=%+v", err, postResp)
	}

	// --- LOOP 5: Real External Issue Tracker Inbound Webhook Sync (Jira create -> idempotent update) ---
	jiraCreateBody := []byte(`{"webhookEvent":"jira:issue_created","issue":{"id":"2001","key":"TD-77","self":"https://jira.example.com/browse/TD-77","fields":{"summary":"Fix OAuth redirect","description":"Callback URL mismatch","status":{"name":"In Progress"}}}}`)
	sync1, err := svc.HandleIssueTrackerWebhook(ctx, chID, ownerID, "jira", proj.ID, nil, jiraCreateBody)
	if err != nil || !sync1.Created || sync1.WorkItem.Status != protocol.WorkItemStatusInProgress {
		t.Fatalf("HandleIssueTrackerWebhook(create): err=%v resp=%+v", err, sync1)
	}
	jiraUpdateBody := []byte(`{"webhookEvent":"jira:issue_updated","issue":{"id":"2001","key":"TD-77","self":"https://jira.example.com/browse/TD-77","fields":{"summary":"Fix OAuth redirect","description":"Verified in staging","status":{"name":"Done"}}}}`)
	sync2, err := svc.HandleIssueTrackerWebhook(ctx, chID, ownerID, "jira", proj.ID, nil, jiraUpdateBody)
	if err != nil || sync2.Created || sync2.WorkItem.ID != sync1.WorkItem.ID || sync2.WorkItem.Status != protocol.WorkItemStatusDone {
		t.Fatalf("HandleIssueTrackerWebhook(update): err=%v resp=%+v", err, sync2)
	}
}

type competingNodes struct {
	multiNodeRuntime
	arrived chan struct{}
	start   chan struct{}
}

func (n competingNodes) ListRuntimeNodes(ctx context.Context, _, _ string) ([]work.RuntimeNodeSummary, error) {
	n.arrived <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-n.start:
		return n.nodes, nil
	}
}

func TestDispatchExpiredRunRespectsRetryLimitAndNewRun(t *testing.T) {
	ctx := context.Background()
	_, _, svc, _, _, clock, cid := setupWorkFixture(t)
	const owner = "usr_owner"
	proj, err := svc.CreateProject(ctx, cid, owner, protocol.CreateProjectRequest{SpaceID: cid, Slug: "recovery", Name: "Recovery"})
	if err != nil {
		t.Fatal(err)
	}
	d := &recordingNodeDispatcher{}
	svc.SetNodeSessionDispatcher(d)
	svc.SetRuntimeNodeSource(multiNodeRuntime{nodes: []work.RuntimeNodeSummary{{NodeID: "node", Online: true}}})
	rec, err := svc.EnqueueDispatch(ctx, cid, owner, work.EnqueueDispatchRequest{ProjectID: proj.ID, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.PumpDispatchQueue(ctx, cid)
	if err != nil || len(first) != 1 {
		t.Fatalf("initial dispatch: %+v %v", first, err)
	}
	d.activeID = ""
	clock.Add(work.DefaultLeaseDurationMs)
	expired, err := svc.SweepExpiredDispatches(ctx, cid)
	if err != nil || len(expired) != 1 || expired[0].Status != protocol.DispatchLifecycleStatusBlocked {
		t.Fatalf("exhausted job not blocked: %+v %v", expired, err)
	}
	if _, err := svc.RetryDispatch(ctx, cid, owner, rec.DispatchID); err != nil {
		t.Fatal(err)
	}
	retry, err := svc.PumpDispatchQueue(ctx, cid)
	if err != nil || len(retry) != 1 || retry[0].ThreadID != first[0].ThreadID || retry[0].Attempts != 2 {
		t.Fatalf("manual retry: %+v %v", retry, err)
	}
	svc.OnNodeSessionComplete(ctx, cid, first[0].ThreadID, d.runs[0], "obsolete", nil)
	svc.OnNodeSessionFailed(ctx, cid, first[0].ThreadID, d.runs[0], "obsolete")
	got, err := svc.GetDispatch(ctx, cid, rec.DispatchID)
	if err != nil || got.Status != protocol.DispatchLifecycleStatusRunning || got.Evidence.Summary != "" {
		t.Fatalf("old run ended the retry: %+v %v", got, err)
	}
}

func TestDispatchConcurrentClaimAndImmediateCompletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, imSvc, svc, _, _, _, cid := setupWorkFixture(t)
	const owner, member = "usr_owner", "usr_runner"
	invite, err := imSvc.CreateInvite(ctx, cid, owner, protocol.CreateInviteRequest{BaseRole: protocol.InviteRoleMember})
	if err != nil {
		t.Fatal(err)
	}
	_, err = imSvc.JoinChannel(ctx, cid, auth.Principal{UserID: member, Handle: "runner", DisplayName: "Runner"}, protocol.JoinChannelRequest{InviteCode: invite.InviteCode})
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.CreateProject(ctx, cid, owner, protocol.CreateProjectRequest{SpaceID: cid, Slug: "race", Name: "Race"})
	if err != nil {
		t.Fatal(err)
	}
	item, err := svc.CreateWorkItem(ctx, cid, owner, protocol.CreateWorkItemRequest{ProjectID: &p.ID, Title: "Owner's job"})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := svc.EnqueueDispatch(ctx, cid, member, work.EnqueueDispatchRequest{ProjectID: p.ID, WorkItemID: item.ID})
	if err != nil {
		t.Fatal(err)
	}
	rt := competingNodes{multiNodeRuntime: multiNodeRuntime{nodes: []work.RuntimeNodeSummary{{NodeID: "node_1", Online: true}}}, arrived: make(chan struct{}, 2), start: make(chan struct{})}
	svc.SetRuntimeNodeSource(rt)
	d := &recordingNodeDispatcher{onSend: func(req work.NodeDispatchRequest, tid, run string) {
		svc.OnNodeSessionComplete(ctx, cid, tid, run, "already finished", nil)
	}}
	svc.SetNodeSessionDispatcher(d)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := svc.PumpDispatchQueue(ctx, cid); err != nil {
				t.Error(err)
			}
		})
	}
	for range 2 {
		select {
		case <-rt.arrived:
		case <-ctx.Done():
			wg.Wait()
			t.Fatal("pumps did not reach the claim together")
		}
	}
	close(rt.start)
	wg.Wait()
	if len(d.calls) != 1 || d.calls[0].ActorUserID != member {
		t.Fatalf("expected exactly one member dispatch: %+v", d.calls)
	}
	latest, err := svc.GetDispatch(ctx, cid, rec.DispatchID)
	if err != nil || latest.Attempts != 1 || latest.Status != protocol.DispatchLifecycleStatusInReview || latest.Evidence.Summary != "already finished" {
		t.Fatalf("completion overwritten: %+v %v", latest, err)
	}
}

func TestWakeupAndOfflineDispatchKeepIntent(t *testing.T) {
	ctx := context.Background()
	_, _, svc, _, _, now, cid := setupWorkFixture(t)
	const owner = "usr_owner"
	p, err := svc.CreateProject(ctx, cid, owner, protocol.CreateProjectRequest{SpaceID: cid, Slug: "offline", Name: "Offline"})
	if err != nil {
		t.Fatal(err)
	}
	d := &recordingNodeDispatcher{}
	svc.SetNodeSessionDispatcher(d)
	svc.SetRuntimeNodeSource(multiNodeRuntime{})
	conv := "cnv_general"
	wiki, err := svc.BootstrapProjectRepoWiki(ctx, cid, owner, p.ID, protocol.BootstrapRepoWikiRequest{ConversationID: &conv, FocusPaths: []string{"src/widget", "src/ui"}})
	if err != nil || wiki.DispatchedLive {
		t.Fatalf("wiki: %+v %v", wiki, err)
	}
	sq, err := svc.CreateProjectSquad(ctx, cid, owner, p.ID, protocol.CreateProjectSquadRequest{Name: "Builders", LeaderID: "cmp_lead", MemberRefs: []string{"agt_coder"}})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.TriggerProjectSquadDispatch(ctx, cid, owner, p.ID, sq.ID, protocol.TriggerSquadDispatchRequest{ConversationID: &conv, PromptMD: "Reconcile release checklist"})
	if err != nil || team.DispatchedLive {
		t.Fatalf("squad: %+v %v", team, err)
	}
	item, err := svc.CreateWorkItem(ctx, cid, owner, protocol.CreateWorkItemRequest{Title: "Follow up", ProjectID: &p.ID})
	if err != nil {
		t.Fatal(err)
	}
	due := now.Load() + 1000
	_, err = svc.CreateWorkItemWakeup(ctx, cid, owner, item.ID, protocol.CreateWorkItemWakeupRequest{TriggerKind: protocol.WakeupTriggerKindScheduledAt, TriggerAt: &due, PromptMD: "Check build number 83"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := svc.EvaluateScheduledWakeups(ctx, cid, due+1); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	queued, err := svc.ListDispatches(ctx, cid, owner, p.ID, nil)
	if err != nil || len(queued) != 3 || len(d.calls) != 0 {
		t.Fatalf("offline wakeup enqueued more than once: %+v %v", queued, err)
	}
	svc.SetRuntimeNodeSource(multiNodeRuntime{nodes: []work.RuntimeNodeSummary{{NodeID: "node_1", Online: true}}})
	if _, err := svc.PumpDispatchQueue(ctx, cid); err != nil {
		t.Fatal(err)
	}
	var wikiOK, teamOK, wakeOK bool
	for _, req := range d.calls {
		if req.ActorUserID != owner || req.ConversationID != conv {
			t.Fatalf("lost origin: %+v", req)
		}
		switch {
		case req.ActorCompanionID == sq.LeaderID:
			teamOK = strings.Contains(req.PromptMD, "Reconcile release checklist")
		case req.WorkItemID == item.ID:
			wakeOK = strings.Contains(req.PromptMD, "Check build number 83")
		case req.ModeSlug == "plan":
			wikiOK = strings.Contains(req.PromptMD, "src/widget, src/ui")
		}
	}
	if !wikiOK || !teamOK || !wakeOK || len(d.calls) != 3 {
		t.Fatalf("missing dispatch input: %+v", d.calls)
	}
}
