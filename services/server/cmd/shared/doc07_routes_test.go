package shared

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

func TestDoc07_AllRESTRoutesEndToEnd(t *testing.T) {
	ts, _, tok, chID, _ := newSelfhostOfficeBridgeTestEnv(t)

	// 1. Create Structured project with require_spec_review=true
	gov := protocol.ProjectGovernanceModeStructured
	reqSpec := true
	pResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects", tok, protocol.CreateProjectRequest{
		SpaceID:           chID,
		Slug:              "doc07-e2e",
		Name:              "Doc07 E2E",
		GovernanceMode:    &gov,
		RequireSpecReview: &reqSpec,
	})
	defer pResp.Body.Close()
	if pResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/projects: expected 201, got %d", pResp.StatusCode)
	}
	var proj protocol.ProjectDto
	if err := json.NewDecoder(pResp.Body).Decode(&proj); err != nil {
		t.Fatalf("decode project: %v", err)
	}

	// 2. Create WorkItem with issue_kind, preview_url, invoke_scope
	kind := protocol.WorkItemKindStory
	scope := protocol.AgentInvokeScopeProjectShared
	preview := "https://preview.example.com/pr-12"
	branch := "feat/e2e-doc07"
	wResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/work/items", tok, protocol.CreateWorkItemRequest{
		Title:       "E2E Acceptance Item",
		ProjectID:   &proj.ID,
		IssueKind:   &kind,
		InvokeScope: &scope,
		PreviewURL:  &preview,
		GitBranch:   &branch,
	})
	defer wResp.Body.Close()
	if wResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/work/items: expected 201, got %d", wResp.StatusCode)
	}
	var item protocol.WorkItemDto
	if err := json.NewDecoder(wResp.Body).Decode(&item); err != nil {
		t.Fatalf("decode work item: %v", err)
	}

	// 3. Knowledge Cards CRUD
	autoInject := true
	kcResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/knowledge-cards", tok, protocol.CreateProjectKnowledgeCardRequest{
		Kind:       protocol.KnowledgeCardKindRepoWiki,
		Title:      "API Conventions",
		ContentMD:  "Always return RFC 9457 ProblemDetails.",
		AutoInject: &autoInject,
	})
	defer kcResp.Body.Close()
	if kcResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST knowledge-cards: expected 201, got %d", kcResp.StatusCode)
	}
	var card protocol.ProjectKnowledgeCardDto
	if err := json.NewDecoder(kcResp.Body).Decode(&card); err != nil {
		t.Fatalf("decode knowledge card: %v", err)
	}

	kcList := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/projects/"+proj.ID+"/knowledge-cards", tok, nil)
	defer kcList.Body.Close()
	if kcList.StatusCode != http.StatusOK {
		t.Fatalf("GET knowledge-cards: expected 200, got %d", kcList.StatusCode)
	}

	// 4. Context Pack
	cpResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/work/items/"+item.ID+"/context-pack", tok, nil)
	defer cpResp.Body.Close()
	if cpResp.StatusCode != http.StatusOK {
		t.Fatalf("GET context-pack: expected 200, got %d", cpResp.StatusCode)
	}
	var pack protocol.DispatchContextPackResponse
	if err := json.NewDecoder(cpResp.Body).Decode(&pack); err != nil || !pack.RequireSpecReview || len(pack.KnowledgeCards) != 1 {
		t.Fatalf("unexpected context-pack: err=%v pack=%+v", err, pack)
	}

	// 5. Project Assets list/create/delete
	asList := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/projects/"+proj.ID+"/assets", tok, nil)
	defer asList.Body.Close()
	if asList.StatusCode != http.StatusOK {
		t.Fatalf("GET assets: expected 200, got %d", asList.StatusCode)
	}
	var assets protocol.ProjectAssetsListResponse
	if err := json.NewDecoder(asList.Body).Decode(&assets); err != nil || len(assets.Items) < 1 {
		t.Fatalf("expected auto-recorded preview asset, got err=%v assets=%+v", err, assets)
	}

	// 6. Wakeups create/list/cancel
	trigAt := time.Now().Add(time.Hour).UnixMilli()
	wkResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/work/items/"+item.ID+"/wakeups", tok, protocol.CreateWorkItemWakeupRequest{
		TriggerKind: protocol.WakeupTriggerKindScheduledAt,
		TriggerAt:   &trigAt,
		PromptMD:    "Remind me to review",
	})
	defer wkResp.Body.Close()
	if wkResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST wakeups: expected 201, got %d", wkResp.StatusCode)
	}
	var wakeup protocol.WorkItemWakeupDto
	if err := json.NewDecoder(wkResp.Body).Decode(&wakeup); err != nil {
		t.Fatalf("decode wakeup: %v", err)
	}
	wkDel := doAuthedJSON(t, http.MethodDelete, ts.URL+"/api/v1/work/items/"+item.ID+"/wakeups/"+wakeup.ID, tok, nil)
	defer wkDel.Body.Close()
	if wkDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE wakeup: expected 200, got %d", wkDel.StatusCode)
	}

	// 7. Acceptance Loop (changes_requested -> approved)
	note := "Tighten header spacing"
	accRej := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/work/items/"+item.ID+"/acceptance", tok, protocol.WorkItemAcceptanceRequest{
		Decision:  protocol.WorkItemAcceptanceStatusChangesRequested,
		CommentMD: &note,
	})
	defer accRej.Body.Close()
	if accRej.StatusCode != http.StatusOK {
		t.Fatalf("POST acceptance (reject): expected 200, got %d", accRej.StatusCode)
	}
	var accRejOut protocol.WorkItemAcceptanceResponse
	if err := json.NewDecoder(accRej.Body).Decode(&accRejOut); err != nil || accRejOut.RerunDispatchID == nil {
		t.Fatalf("expected rerun_dispatch_id on reject, got err=%v out=%+v", err, accRejOut)
	}

	accOk := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/work/items/"+item.ID+"/acceptance", tok, protocol.WorkItemAcceptanceRequest{
		Decision: protocol.WorkItemAcceptanceStatusApproved,
	})
	defer accOk.Body.Close()
	if accOk.StatusCode != http.StatusOK {
		t.Fatalf("POST acceptance (approve): expected 200, got %d", accOk.StatusCode)
	}

	// 8. Squads CRUD + Project Assistant Digest + Issue Trackers list
	sqResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/squads", tok, protocol.CreateProjectSquadRequest{
		Name:       "Core Delivery Squad",
		LeaderID:   "agt_lead",
		MemberRefs: []string{"agt_worker_1"},
	})
	defer sqResp.Body.Close()
	if sqResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST squads: expected 201, got %d", sqResp.StatusCode)
	}
	var squad protocol.ProjectSquadDto
	if err := json.NewDecoder(sqResp.Body).Decode(&squad); err != nil {
		t.Fatalf("decode squad: %v", err)
	}
	sqDel := doAuthedJSON(t, http.MethodDelete, ts.URL+"/api/v1/projects/"+proj.ID+"/squads/"+squad.ID, tok, nil)
	defer sqDel.Body.Close()
	if sqDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE squad: expected 200, got %d", sqDel.StatusCode)
	}

	digResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/projects/"+proj.ID+"/assistant-digest", tok, nil)
	defer digResp.Body.Close()
	if digResp.StatusCode != http.StatusOK {
		t.Fatalf("GET assistant-digest: expected 200, got %d", digResp.StatusCode)
	}
	var digest protocol.ProjectAssistantDigestResponse
	if err := json.NewDecoder(digResp.Body).Decode(&digest); err != nil || digest.TotalItems != 1 {
		t.Fatalf("unexpected assistant-digest: err=%v digest=%+v", err, digest)
	}

	trkResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/work/issue-trackers", tok, nil)
	defer trkResp.Body.Close()
	if trkResp.StatusCode != http.StatusOK {
		t.Fatalf("GET issue-trackers: expected 200, got %d", trkResp.StatusCode)
	}
	var trackers protocol.IssueTrackerConnectorsResponse
	if err := json.NewDecoder(trkResp.Body).Decode(&trackers); err != nil || len(trackers.Items) < 2 {
		t.Fatalf("expected >=2 built-in issue tracker connectors, got err=%v resp=%+v", err, trackers)
	}
}

func TestDoc08_AllClosureRESTRoutesEndToEnd(t *testing.T) {
	ts, _, tok, chID, _ := newSelfhostOfficeBridgeTestEnv(t)

	// 1. Create Project
	pResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects", tok, protocol.CreateProjectRequest{
		SpaceID: chID,
		Slug:    "doc08-closure",
		Name:    "Doc08 Closure",
	})
	defer pResp.Body.Close()
	if pResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/projects: expected 201, got %d", pResp.StatusCode)
	}
	var proj protocol.ProjectDto
	if err := json.NewDecoder(pResp.Body).Decode(&proj); err != nil {
		t.Fatalf("decode project: %v", err)
	}

	// 2. Companion Policy Upsert + List
	preset := protocol.CompanionPresetKindTeamCollabCompanion
	upResp := doAuthedJSON(t, http.MethodPut, ts.URL+"/api/v1/companions/cmp_e2e/policy", tok, protocol.UpsertCompanionPolicyRequest{
		DisplayName: func() *string { s := "Lead Partner"; return &s }(),
		ProjectID:   &proj.ID,
		PresetKind:  &preset,
	})
	defer upResp.Body.Close()
	if upResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT companion policy: expected 200, got %d", upResp.StatusCode)
	}
	listResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/companions/policies?project_id="+proj.ID, tok, nil)
	defer listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET companion policies: expected 200, got %d", listResp.StatusCode)
	}

	// 3. Natural-language Agent Config Compile + Apply
	compID := "cmp_e2e"
	cmpResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/config/agent-compile", tok, protocol.CompileAgentConfigRequest{
		ProjectID:       &proj.ID,
		CompanionID:     &compID,
		InstructionText: "Enable ArtEx and Codex, structured governance with Spec review, and CI fail alerts",
	})
	defer cmpResp.Body.Close()
	if cmpResp.StatusCode != http.StatusOK {
		t.Fatalf("POST agent-compile: expected 200, got %d", cmpResp.StatusCode)
	}
	var plan protocol.CompileAgentConfigResponse
	if err := json.NewDecoder(cmpResp.Body).Decode(&plan); err != nil || len(plan.Diffs) < 3 {
		t.Fatalf("decode compile plan: err=%v plan=%+v", err, plan)
	}

	appResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/config/agent-apply", tok, protocol.ApplyAgentConfigRequest{
		PlanID:                  plan.PlanID,
		CompanionID:             plan.CompanionID,
		ProjectID:               plan.ProjectID,
		CompiledCompanionPolicy: plan.CompiledCompanionPolicy,
		CompiledProjectPatch:    plan.CompiledProjectPatch,
		CompiledAssistantConfig: plan.CompiledAssistantConfig,
	})
	defer appResp.Body.Close()
	if appResp.StatusCode != http.StatusOK {
		t.Fatalf("POST agent-apply: expected 200, got %d", appResp.StatusCode)
	}

	// 4. Squad Dispatch + Repo Wiki Bootstrap + Assistant Config & Digest Post
	sqCreate := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/squads", tok, protocol.CreateProjectSquadRequest{
		Name:       "Closure Squad",
		LeaderID:   "cmp_e2e",
		MemberRefs: []string{"cli_codex"},
	})
	defer sqCreate.Body.Close()
	var sq protocol.ProjectSquadDto
	_ = json.NewDecoder(sqCreate.Body).Decode(&sq)

	sqDisp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/squads/"+sq.ID+"/dispatch", tok, protocol.TriggerSquadDispatchRequest{
		PromptMD: "Implement automated release checklist",
	})
	defer sqDisp.Body.Close()
	if sqDisp.StatusCode != http.StatusCreated {
		t.Fatalf("POST squad dispatch: expected 201, got %d", sqDisp.StatusCode)
	}

	wikiResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/repo-wiki/bootstrap", tok, protocol.BootstrapRepoWikiRequest{
		FocusPaths: []string{"services/server"},
	})
	defer wikiResp.Body.Close()
	if wikiResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST repo-wiki bootstrap: expected 201, got %d", wikiResp.StatusCode)
	}

	acGet := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/projects/"+proj.ID+"/assistant-config", tok, nil)
	defer acGet.Body.Close()
	if acGet.StatusCode != http.StatusOK {
		t.Fatalf("GET assistant-config: expected 200, got %d", acGet.StatusCode)
	}

	postDig := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/assistant-digest/post", tok, nil)
	defer postDig.Body.Close()
	if postDig.StatusCode != http.StatusOK {
		t.Fatalf("POST assistant-digest/post: expected 200, got %d", postDig.StatusCode)
	}

	// 5. Real Inbound Linear Webhook Sync
	linResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/webhooks/issue-trackers/linear/"+proj.ID, tok, map[string]any{
		"action": "create",
		"type":   "Issue",
		"url":    "https://linear.app/tinadec/issue/TIN-101",
		"data": map[string]any{
			"id":          "lin_101",
			"identifier":  "TIN-101",
			"title":       "Wire real preview sandbox",
			"description": "Add sandboxed iframe toggle in WorkItemDetailPanel",
			"state":       map[string]any{"name": "In Review", "type": "started"},
		},
	})
	defer linResp.Body.Close()
	if linResp.StatusCode != http.StatusOK {
		t.Fatalf("POST linear webhook sync: expected 200, got %d", linResp.StatusCode)
	}
	var syncOut protocol.IssueTrackerWebhookSyncResponse
	if err := json.NewDecoder(linResp.Body).Decode(&syncOut); err != nil || !syncOut.Created || syncOut.WorkItem.Status != protocol.WorkItemStatusInReview {
		t.Fatalf("unexpected linear webhook sync response: err=%v out=%+v", err, syncOut)
	}

	// Delete companion policy cleanup
	delResp := doAuthedJSON(t, http.MethodDelete, ts.URL+"/api/v1/companions/cmp_e2e/policy", tok, nil)
	defer delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE companion policy: expected 200, got %d", delResp.StatusCode)
	}
}
