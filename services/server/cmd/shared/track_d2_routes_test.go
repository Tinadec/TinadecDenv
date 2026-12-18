package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/canvas"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/netbridge"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/protocol"
)

func doAuthedJSON(t *testing.T, method, url, token string, body any) *http.Response {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s: %v", method, url, err)
	}
	return resp
}

func TestTrackD2_AllRESTRoutesEndToEnd(t *testing.T) {
	ts, srv, tok, chID, dbStore := newSelfhostOfficeBridgeTestEnv(t)

	// 1. Space catalog endpoint
	resp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/office-bridge/spaces/"+chID+"/catalog", tok, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET space catalog: expected 200, got %d", resp.StatusCode)
	}
	var catalog protocol.SpaceCatalogResponse
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil || catalog.SpaceID != chID {
		t.Fatalf("decode space catalog: err=%v catalog=%+v", err, catalog)
	}

	// 2. Pending Interaction Gate surfaced in GET /api/v1/inbox and decidable via POST /api/v1/office-bridge/gates/{gateId}/decide
	nowMs := time.Now().UnixMilli()
	_, err := dbStore.DB().ExecContext(context.Background(), `
		INSERT INTO office_interaction_gates (
			gate_id, space_id, conversation_id, thread_id, dispatch_id, node_id, office_session_id,
			gate_kind, title, summary, payload_json, nonce, expires_at, decision,
			decision_payload_json, decided_by_user_id, decision_idempotency_key, created_at, decided_at
		) VALUES ('gat_e2e_1', ?, 'cnv_general', 'wth_e2e_1', 'disp_e2e_1', 'ofn_1', 'osess_1',
			'spec_confirm', 'Approve Spec', 'Review v4 spec', '{}', 'nonce_e2e', ?, 'pending', '{}', '', '', ?, 0)`,
		chID, nowMs+300_000, nowMs,
	)
	if err != nil {
		t.Fatalf("seed interaction gate: %v", err)
	}

	inboxResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/inbox?filter=approvals", tok, nil)
	defer inboxResp.Body.Close()
	if inboxResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox: expected 200, got %d", inboxResp.StatusCode)
	}
	var inbox im.InboxResponse
	if err := json.NewDecoder(inboxResp.Body).Decode(&inbox); err != nil {
		t.Fatalf("decode inbox: %v", err)
	}
	foundGate := false
	for _, it := range inbox.Items {
		if it.SourceType == "interaction_gate" && it.SourceID == "gat_e2e_1" && it.ThreadID == "wth_e2e_1" {
			foundGate = true
		}
	}
	if !foundGate {
		t.Fatalf("expected pending interaction_gate gat_e2e_1 in inbox, got %+v", inbox.Items)
	}

	decideResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/office-bridge/gates/gat_e2e_1/decide", tok, protocol.DecideInteractionGateRequest{
		Decision:       protocol.InteractionGateDecisionApproved,
		Nonce:          "nonce_e2e",
		IdempotencyKey: "idem_e2e_1",
	})
	defer decideResp.Body.Close()
	if decideResp.StatusCode != http.StatusOK {
		t.Fatalf("POST gates/decide: expected 200, got %d", decideResp.StatusCode)
	}
	var decOut protocol.DecideInteractionGateResponse
	if err := json.NewDecoder(decideResp.Body).Decode(&decOut); err != nil || !decOut.Ok || decOut.Gate.Decision != protocol.InteractionGateDecisionApproved {
		t.Fatalf("unexpected gate decide response: err=%v out=%+v", err, decOut)
	}

	// 3. Work Threads list/archive/unarchive routes
	wtResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/conversations/cnv_general/work-threads?archived=false", tok, nil)
	defer wtResp.Body.Close()
	if wtResp.StatusCode != http.StatusOK {
		t.Fatalf("GET work-threads: expected 200, got %d", wtResp.StatusCode)
	}

	// 4. First-class Projects, SCM Bindings (CNB), Autopilot Rules, Dispatch Queue & Runtime Panel routes
	pCreateResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects", tok, protocol.CreateProjectRequest{
		SpaceID: chID,
		Slug:    "platform-api",
		Name:    "Platform API",
	})
	defer pCreateResp.Body.Close()
	if pCreateResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/projects: expected 201, got %d", pCreateResp.StatusCode)
	}
	var proj protocol.ProjectDto
	_ = json.NewDecoder(pCreateResp.Body).Decode(&proj)

	bCreateResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/scm-bindings", tok, protocol.CreateProjectScmBindingRequest{
		Provider:     protocol.ScmProviderCnb,
		BaseURL:      "https://cnb.cool",
		RepoFullName: "tinadec/core/platform-api",
		AccessToken:  "cnb_secret_token",
	})
	defer bCreateResp.Body.Close()
	if bCreateResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST scm-bindings: expected 201, got %d", bCreateResp.StatusCode)
	}

	rCreateResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/projects/"+proj.ID+"/autopilot-rules", tok, protocol.CreateProjectAutopilotRuleRequest{
		Name:              "Auto Fix CI",
		TriggerKind:       protocol.AutopilotTriggerKindSCMCIFailed,
		TriggerConfigJSON: map[string]json.RawMessage{"branches": json.RawMessage(`["main"]`)},
	})
	defer rCreateResp.Body.Close()
	if rCreateResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST autopilot-rules: expected 201, got %d", rCreateResp.StatusCode)
	}

	rtResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/runtime/panel", tok, nil)
	defer rtResp.Body.Close()
	if rtResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/runtime/panel: expected 200, got %d", rtResp.StatusCode)
	}

	// 5. Spatial Canvas board, ops & presence routes
	cCreateResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/canvas/boards", tok, canvas.CreateBoardRequest{
		BoardID:   "brd_e2e_1",
		SpaceID:   chID,
		ProjectID: proj.ID,
		Title:     "Architecture Board",
	})
	defer cCreateResp.Body.Close()
	if cCreateResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/canvas/boards: expected 201, got %d", cCreateResp.StatusCode)
	}

	cGetResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/canvas/boards/brd_e2e_1", tok, nil)
	defer cGetResp.Body.Close()
	if cGetResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/canvas/boards/{boardId}: expected 200, got %d", cGetResp.StatusCode)
	}

	kindSticky := "sticky"
	xVal, yVal := 120.0, 240.0
	opsResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/canvas/boards/brd_e2e_1/ops", tok, canvas.OpsRequest{
		ClientID: "usr_owner",
		BaseSeq:  0,
		Ops: []canvas.PropertyOp{
			{ClientOpID: "op_1", ObjectID: "obj_1", Kind: &kindSticky, X: &xVal, Y: &yVal},
		},
	})
	defer opsResp.Body.Close()
	if opsResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/canvas/boards/{boardId}/ops: expected 200, got %d", opsResp.StatusCode)
	}

	presResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/canvas/boards/brd_e2e_1/presence", tok, canvas.PresencePatch{
		DraggingObjectIDs:    []string{"obj_1"},
		HasDraggingObjectIDs: true,
	})
	defer presResp.Body.Close()
	if presResp.StatusCode != http.StatusOK {
		t.Fatalf("POST canvas presence: expected 200, got %d", presResp.StatusCode)
	}

	// 6. NetBridge status & Setup Wizard routes
	nbStatusResp := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/netbridge/status", tok, nil)
	defer nbStatusResp.Body.Close()
	if nbStatusResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/netbridge/status: expected 200, got %d", nbStatusResp.StatusCode)
	}

	wizGoalResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/netbridge/wizard/goal", tok, map[string]any{
		"goal": netbridge.GoalLocalOnly,
	})
	defer wizGoalResp.Body.Close()
	if wizGoalResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/netbridge/wizard/goal: expected 200, got %d", wizGoalResp.StatusCode)
	}
	wizCfgResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/netbridge/wizard/config", tok, netbridge.WizardConfigSubmission{
		ProviderConfigs: map[string]netbridge.ProviderConfig{
			netbridge.ProviderIDLANMDNS: {Enabled: true, Settings: map[string]string{"address": "192.168.1.50:48700"}},
		},
	})
	defer wizCfgResp.Body.Close()
	if wizCfgResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/netbridge/wizard/config: expected 200, got %d", wizCfgResp.StatusCode)
	}
	wizVerResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/netbridge/wizard/verify", tok, nil)
	defer wizVerResp.Body.Close()
	if wizVerResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/netbridge/wizard/verify: expected 200, got %d", wizVerResp.StatusCode)
	}

	_ = srv
	_ = officebridge.FrameTypeNodeManifestSync
}
