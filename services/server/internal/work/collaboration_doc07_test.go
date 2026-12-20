package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/work"
)

func doc07BoolPtr(v bool) *bool    { return &v }
func doc07Int64Ptr(v int64) *int64 { return &v }

func TestWorkItemCommentDelivery(t *testing.T) {
	ctx := context.Background()
	st, _, svc, _, _, _, cid := setupWorkFixture(t)
	const author = "usr_owner"
	item, err := svc.CreateWorkItem(ctx, cid, author, protocol.CreateWorkItemRequest{Title: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"  ", strings.Repeat("a", 16385)} {
		if _, err := svc.AddWorkItemComment(ctx, cid, author, item.ID, "msg-1", body); err == nil {
			t.Fatal("invalid comment accepted")
		}
	}
	first, err := svc.AddWorkItemComment(ctx, cid, author, item.ID, "msg-1", "  final decision  ")
	if err != nil {
		t.Fatal(err)
	}
	second, err := work.NewService(work.ServiceConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	retry, err := second.AddWorkItemComment(ctx, cid, author, item.ID, "msg-1", "final decision")
	if err != nil || retry != first {
		t.Fatalf("retry did not return original comment: %+v, %v", retry, err)
	}
	if _, err := second.AddWorkItemComment(ctx, cid, author, item.ID, "msg-1", "different"); err == nil {
		t.Fatal("same reference accepted for different content")
	}
	items, err := second.ListWorkItemComments(ctx, cid, author, item.ID)
	if err != nil || len(items) != 1 || items[0].Body != "final decision" || items[0].AuthorID != author {
		t.Fatalf("unexpected stored comments: %+v, %v", items, err)
	}
	if _, err := second.ListWorkItemComments(ctx, cid, "usr_not_a_member", item.ID); err == nil {
		t.Fatal("non-member could read task comments")
	}
}

func TestDoc07_TeamPM_And_HumanAICollab_FullLoop(t *testing.T) {
	ctx := context.Background()
	st, _, svc, _, _, nowMs, chID := setupWorkFixture(t)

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

	// Verify PG DDL contains all Doc 07 tables and columns.
	pgSQL := strings.Join(work.BuildPGProjectSchemaSQL(), "\n")
	for _, want := range []string{
		"project_knowledge_cards",
		"project_assets",
		"project_squads",
		"work_item_wakeups",
		"governance_mode",
		"require_spec_review",
		"issue_kind",
		"parent_id",
		"preview_url",
		"invoke_scope",
	} {
		if !strings.Contains(pgSQL, want) {
			t.Fatalf("BuildPGProjectSchemaSQL missing %q", want)
		}
	}

	// 1. Structured Project with Spec Review Gate + auto_dispatch_on_in_progress workflow hook
	govStructured := protocol.ProjectGovernanceModeStructured
	proj, err := svc.CreateProject(ctx, chID, ownerID, protocol.CreateProjectRequest{
		SpaceID:           chID,
		Slug:              "collab-v2",
		Name:              "Collab Platform V2",
		GovernanceMode:    &govStructured,
		RequireSpecReview: doc07BoolPtr(true),
		WorkflowConfigJSON: map[string]json.RawMessage{
			"auto_dispatch_on_in_progress": json.RawMessage(`true`),
		},
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if proj.GovernanceMode == nil || *proj.GovernanceMode != protocol.ProjectGovernanceModeStructured {
		t.Fatalf("expected structured governance_mode, got %+v", proj.GovernanceMode)
	}
	if proj.RequireSpecReview == nil || !*proj.RequireSpecReview {
		t.Fatalf("expected require_spec_review=true, got %+v", proj.RequireSpecReview)
	}

	// 2. Issue Hierarchy (Epic -> Story -> Subtask) + Parent Cycle Guard + Preview URL Validation
	kindEpic := protocol.WorkItemKindEpic
	kindTask := protocol.WorkItemKindTask
	kindSubtask := protocol.WorkItemKindSubtask
	scopeTeam := protocol.AgentInvokeScopeAuthorizedTeammates

	epic, err := svc.CreateWorkItem(ctx, chID, ownerID, protocol.CreateWorkItemRequest{
		Title:       "Epic: Team PM Workbench",
		ProjectID:   &proj.ID,
		IssueKind:   &kindEpic,
		InvokeScope: &scopeTeam,
	})
	if err != nil {
		t.Fatalf("CreateWorkItem(epic): %v", err)
	}
	if epic.IssueKind == nil || *epic.IssueKind != protocol.WorkItemKindEpic {
		t.Fatalf("expected issue_kind=epic, got %+v", epic.IssueKind)
	}
	if epic.InvokeScope == nil || *epic.InvokeScope != protocol.AgentInvokeScopeAuthorizedTeammates {
		t.Fatalf("expected invoke_scope=authorized_teammates, got %+v", epic.InvokeScope)
	}

	// Reject invalid non-http preview_url
	badPreview := "javascript:alert(1)"
	if _, err := svc.CreateWorkItem(ctx, chID, ownerID, protocol.CreateWorkItemRequest{
		Title:      "Bad preview",
		ProjectID:  &proj.ID,
		PreviewURL: &badPreview,
	}); err == nil {
		t.Fatalf("expected validation error for javascript: preview_url")
	}

	previewURL := "https://preview.collab.tinadec.dev/pr-99"
	prURL := "https://github.com/Tinadec/TinadecDenv/pull/99"
	branch := "feat/doc07-collab"
	threadID := "wth_doc07_1"
	task, err := svc.CreateWorkItem(ctx, chID, ownerID, protocol.CreateWorkItemRequest{
		Title:          "Implement Acceptance Loop",
		DescriptionMD:  strPtr("Build preview URL and acceptance review loop."),
		ProjectID:      &proj.ID,
		IssueKind:      &kindTask,
		ParentID:       &epic.ID,
		LinkedThreadID: &threadID,
		GitBranch:      &branch,
		PRURL:          &prURL,
		PreviewURL:     &previewURL,
	})
	if err != nil {
		t.Fatalf("CreateWorkItem(task): %v", err)
	}

	subtask, err := svc.CreateWorkItem(ctx, chID, ownerID, protocol.CreateWorkItemRequest{
		Title:     "Wire acceptance buttons",
		ProjectID: &proj.ID,
		IssueKind: &kindSubtask,
		ParentID:  &task.ID,
	})
	if err != nil {
		t.Fatalf("CreateWorkItem(subtask): %v", err)
	}

	// Cycle guard: epic.parent_id = subtask.ID must fail with ErrDependencyCycle
	if _, err := svc.PatchWorkItem(ctx, chID, ownerID, epic.ID, protocol.PatchWorkItemRequest{
		ParentID: &subtask.ID,
	}); !errors.Is(err, work.ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle for ancestor cycle, got %v", err)
	}

	// 3. Auto-recorded Project Assets (PR + Preview) + manual asset CRUD
	assetsResp, err := svc.ListProjectAssets(ctx, chID, ownerID, proj.ID)
	if err != nil {
		t.Fatalf("ListProjectAssets: %v", err)
	}
	if len(assetsResp.Items) < 2 {
		t.Fatalf("expected >=2 auto-recorded assets (pr & preview), got %+v", assetsResp.Items)
	}
	manualAsset, err := svc.CreateProjectAsset(ctx, chID, ownerID, proj.ID, protocol.CreateProjectAssetRequest{
		Kind:        protocol.ProjectAssetKindSpec,
		Title:       "Doc 07 Spec",
		Summary:     strPtr("Benchmark synthesis"),
		URIOrBlobID: "https://docs.tinadec.dev/specs/doc07",
		WorkItemID:  &task.ID,
	})
	if err != nil || manualAsset.ID == "" {
		t.Fatalf("CreateProjectAsset: err=%v asset=%+v", err, manualAsset)
	}

	// 4. Qoder Repo Wiki & Teamily Living Memory Knowledge Cards + Context Pack
	wikiCard, err := svc.CreateProjectKnowledgeCard(ctx, chID, ownerID, proj.ID, protocol.CreateProjectKnowledgeCardRequest{
		Kind:       protocol.KnowledgeCardKindRepoWiki,
		Title:      "Architecture Map",
		ContentMD:  "Server uses SQLite + PG dual SQL via workDBHandle.q().",
		AutoInject: doc07BoolPtr(true),
	})
	if err != nil {
		t.Fatalf("CreateProjectKnowledgeCard(wiki): %v", err)
	}
	_, err = svc.CreateProjectKnowledgeCard(ctx, chID, ownerID, proj.ID, protocol.CreateProjectKnowledgeCardRequest{
		Kind:       protocol.KnowledgeCardKindLivingMemory,
		Title:      "Manual-only Notes",
		ContentMD:  "Should NOT be auto-injected.",
		AutoInject: doc07BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateProjectKnowledgeCard(manual): %v", err)
	}

	pack, err := svc.BuildDispatchContextPack(ctx, chID, ownerID, task.ID)
	if err != nil {
		t.Fatalf("BuildDispatchContextPack: %v", err)
	}
	if !pack.RequireSpecReview || len(pack.KnowledgeCards) != 1 || pack.KnowledgeCards[0].ID != wikiCard.ID {
		t.Fatalf("unexpected context pack knowledge cards: %+v", pack)
	}
	if len(pack.SubtaskTitles) != 1 || pack.SubtaskTitles[0] != "Wire acceptance buttons" {
		t.Fatalf("expected subtask title in context pack, got %+v", pack.SubtaskTitles)
	}
	if !strings.Contains(pack.AssembledPromptMD, "Architecture Map") || !strings.Contains(pack.AssembledPromptMD, "Spec Gate Required") {
		t.Fatalf("expected assembled prompt to include wiki card and spec gate, got:\n%s", pack.AssembledPromptMD)
	}

	// 5. Multica Per-Issue Wakeups (scheduled_at, dependency_resolved, ci_finished)
	wSched, err := svc.CreateWorkItemWakeup(ctx, chID, ownerID, subtask.ID, protocol.CreateWorkItemWakeupRequest{
		TriggerKind: protocol.WakeupTriggerKindScheduledAt,
		TriggerAt:   doc07Int64Ptr(nowMs.Load() + 60_000),
		PromptMD:    "Check deployment status after 1 minute",
	})
	if err != nil || wSched.Status != protocol.WakeupStatusPending {
		t.Fatalf("CreateWorkItemWakeup(scheduled): err=%v w=%+v", err, wSched)
	}

	wDep, err := svc.CreateWorkItemWakeup(ctx, chID, ownerID, subtask.ID, protocol.CreateWorkItemWakeupRequest{
		TriggerKind:     protocol.WakeupTriggerKindDependencyResolved,
		WatchWorkItemID: &task.ID,
		PromptMD:        "Start subtask verification once parent task finishes",
	})
	if err != nil {
		t.Fatalf("CreateWorkItemWakeup(dependency): %v", err)
	}

	wCI, err := svc.CreateWorkItemWakeup(ctx, chID, ownerID, task.ID, protocol.CreateWorkItemWakeupRequest{
		TriggerKind: protocol.WakeupTriggerKindCIFinished,
		PromptMD:    "Summarize CI failure and fix failing tests",
	})
	if err != nil {
		t.Fatalf("CreateWorkItemWakeup(ci): %v", err)
	}

	// Firing scheduled wakeup once clock passes trigger_at
	firedSched, err := svc.EvaluateScheduledWakeups(ctx, chID, nowMs.Load()+120_000)
	if err != nil || len(firedSched) != 1 || firedSched[0].ID != wSched.ID || firedSched[0].FiredDispatchID == nil {
		t.Fatalf("EvaluateScheduledWakeups: err=%v fired=%+v", err, firedSched)
	}

	// Patch CI status -> failed should fire ci_finished wakeup
	ciFailed := protocol.WorkItemCiStatusFailed
	if _, err := svc.PatchWorkItem(ctx, chID, ownerID, task.ID, protocol.PatchWorkItemRequest{
		CIStatus: &ciFailed,
	}); err != nil {
		t.Fatalf("PatchWorkItem(ci_failed): %v", err)
	}
	wListTask, err := svc.ListWorkItemWakeups(ctx, chID, ownerID, task.ID)
	if err != nil || len(wListTask.Items) != 1 || wListTask.Items[0].ID != wCI.ID || wListTask.Items[0].Status != protocol.WakeupStatusFired {
		t.Fatalf("expected ci_finished wakeup to fire, got err=%v list=%+v", err, wListTask)
	}

	// 6. HiFox Acceptance Loop: changes_requested -> same-thread rerun, then approved -> archive thread + fire dependency wakeup
	var archivedThreads []string
	svc.SetWorkThreadArchiver(func(_ context.Context, _, tid string, archived bool) error {
		if archived {
			archivedThreads = append(archivedThreads, tid)
		}
		return nil
	})

	rejResp, err := svc.SubmitWorkItemAcceptance(ctx, chID, ownerID, task.ID, protocol.WorkItemAcceptanceRequest{
		Decision:  protocol.WorkItemAcceptanceStatusChangesRequested,
		CommentMD: strPtr("Please fix dark mode border contrast on preview."),
	})
	if err != nil {
		t.Fatalf("SubmitWorkItemAcceptance(reject): %v", err)
	}
	if rejResp.Item.Status != protocol.WorkItemStatusInProgress || rejResp.RerunDispatchID == nil {
		t.Fatalf("expected in_progress + rerun_dispatch_id, got %+v", rejResp)
	}
	rerunRec, err := svc.GetDispatch(ctx, chID, *rejResp.RerunDispatchID)
	if err != nil || rerunRec.ThreadID != threadID || rerunRec.GitBranch != branch {
		t.Fatalf("expected rerun dispatch to preserve thread_id=%s & git_branch=%s, got %+v (err=%v)", threadID, branch, rerunRec, err)
	}

	appResp, err := svc.SubmitWorkItemAcceptance(ctx, chID, ownerID, task.ID, protocol.WorkItemAcceptanceRequest{
		Decision:          protocol.WorkItemAcceptanceStatusApproved,
		CommentMD:         strPtr("Looks crisp on preview!"),
		AutoArchiveThread: doc07BoolPtr(true),
	})
	if err != nil {
		t.Fatalf("SubmitWorkItemAcceptance(approve): %v", err)
	}
	if appResp.Item.Status != protocol.WorkItemStatusDone || appResp.ArchivedThreadID == nil || *appResp.ArchivedThreadID != threadID {
		t.Fatalf("expected done + archived thread %s, got %+v", threadID, appResp)
	}
	if len(archivedThreads) != 1 || archivedThreads[0] != threadID {
		t.Fatalf("expected WorkThreadArchiverFunc called with %s, got %+v", threadID, archivedThreads)
	}

	// Approving task -> done must have fired the dependency_resolved wakeup on subtask
	wListSub, err := svc.ListWorkItemWakeups(ctx, chID, ownerID, subtask.ID)
	if err != nil {
		t.Fatalf("ListWorkItemWakeups(subtask): %v", err)
	}
	depFired := false
	for _, w := range wListSub.Items {
		if w.ID == wDep.ID && w.Status == protocol.WakeupStatusFired {
			depFired = true
		}
	}
	if !depFired {
		t.Fatalf("expected dependency_resolved wakeup %s to fire on task approval, got %+v", wDep.ID, wListSub.Items)
	}

	// 7. Persisted Squads & Project Assistant Digest
	roleAssistant := protocol.SquadRoleKindProjectAssistant
	squad, err := svc.CreateProjectSquad(ctx, chID, ownerID, proj.ID, protocol.CreateProjectSquadRequest{
		Name:          "Release Assistant Squad",
		RoleKind:      &roleAssistant,
		LeaderID:      "agt_pm_lead",
		MemberRefs:    []string{"agt_qa", "usr_owner"},
		InvokeScope:   &scopeTeam,
		DescriptionMD: strPtr("Maintains sprint health digest"),
	})
	if err != nil || squad.ID == "" || squad.RoleKind != protocol.SquadRoleKindProjectAssistant {
		t.Fatalf("CreateProjectSquad: err=%v squad=%+v", err, squad)
	}
	digest, err := svc.GetProjectAssistantDigest(ctx, chID, ownerID, proj.ID)
	if err != nil {
		t.Fatalf("GetProjectAssistantDigest: %v", err)
	}
	if digest.TotalItems != 3 || digest.FailingCICount != 1 || !strings.Contains(digest.SummaryMD, "Collab Platform V2") {
		t.Fatalf("unexpected project assistant digest: %+v", digest)
	}

	// 8. Plugin-ready IssueTrackerConnector Registry (Jira + Linear)
	trackers, err := svc.ListIssueTrackerConnectors(ctx, chID, ownerID)
	if err != nil || len(trackers.Items) < 2 {
		t.Fatalf("ListIssueTrackerConnectors: err=%v items=%+v", err, trackers.Items)
	}
	jiraConn, ok := svc.IssueTrackers().Get("jira")
	if !ok || jiraConn.MapExternalStatus("In Review") != protocol.WorkItemStatusInReview {
		t.Fatalf("expected built-in jira connector with status mapping")
	}
	jiraEvt, err := jiraConn.ParseWebhookEvent(nil, []byte(`{"webhookEvent":"jira:issue_updated","issue":{"id":"101","key":"ENG-42","fields":{"summary":"Fix login","status":{"name":"Done"}}}}`))
	if err != nil || jiraEvt.ExternalKey != "ENG-42" || jiraEvt.MappedStatus != protocol.WorkItemStatusDone {
		t.Fatalf("jira ParseWebhookEvent: err=%v evt=%+v", err, jiraEvt)
	}
	linConn, ok := svc.IssueTrackers().Get("linear")
	if !ok || linConn.MapExternalStatus("In Progress") != protocol.WorkItemStatusInProgress {
		t.Fatalf("expected built-in linear connector with status mapping")
	}

	// 9. Guest zero-visibility check
	if _, err := svc.ListProjectKnowledgeCards(ctx, chID, guestID, proj.ID); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("expected guest ErrForbidden on knowledge cards, got %v", err)
	}
	if _, err := svc.GetProjectAssistantDigest(ctx, chID, guestID, proj.ID); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("expected guest ErrForbidden on assistant digest, got %v", err)
	}
}
