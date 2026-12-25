package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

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

	// 2. Dispatch a real work thread: the gate belongs to this run and socket.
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
	if err := json.NewDecoder(pCreateResp.Body).Decode(&proj); err != nil || proj.ID == "" {
		t.Fatalf("decode project: err=%v project=%+v", err, proj)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	channel, err := dbStore.GetChannel(ctx, chID)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := srv.IM().CreateConversation(ctx, chID, channel.OwnerUserID, protocol.CreateConversationRequest{
		Title: "Spec review", Kind: protocol.ConversationKindGroup,
	})
	if err != nil {
		t.Fatal(err)
	}
	paired, err := srv.OfficeBridge().PairAuthorizedNode(ctx, chID, channel.OwnerUserID, officebridge.PairNodeRequest{NodeName: "Review"}, ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := websocket.Dial(ctx, paired.WSURL+"?node_id="+paired.NodeID, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + paired.NodeToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close(websocket.StatusNormalClosure, "done")
	readNode := func(want string, payload any) {
		t.Helper()
		var frame officebridge.WireEnvelope
		if err := wsjson.Read(ctx, node, &frame); err != nil || frame.Type != want {
			t.Fatalf("expected %s, got %s: %v", want, frame.Type, err)
		}
		if payload != nil {
			if err := json.Unmarshal(frame.Payload, payload); err != nil {
				t.Fatalf("decode %s: %v", want, err)
			}
		}
	}
	readNode(officebridge.FrameTypeNodeWelcome, nil)
	threadsURL := ts.URL + "/api/v1/conversations/" + conv.ID + "/work-threads"
	createResp := doAuthedJSON(t, http.MethodPost, threadsURL, tok, protocol.CreateWorkThreadRequest{
		NodeID: paired.NodeID, ProjectID: proj.ID, Text: "Review v4 spec",
	})
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST work-threads: expected 201, got %d", createResp.StatusCode)
	}
	var created protocol.CreateWorkThreadResponse
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	var run protocol.SessionDispatchPayload
	readNode(officebridge.FrameTypeSessionDispatch, &run)
	if run.DispatchID == "" || run.DispatchID != created.DispatchID || run.ThreadID == "" || run.ThreadID != created.Thread.ThreadID {
		t.Fatalf("dispatch does not match created thread: %+v vs %+v", run, created)
	}
	gate := protocol.InteractionGateRequestedPayload{
		GateID: "gat_e2e_1", ThreadID: &run.ThreadID, DispatchID: run.DispatchID,
		GateKind: protocol.InteractionGateKindSpecConfirm, Title: "Approve Spec",
		Nonce: "nonce_e2e", ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli(),
	}
	payload, err := json.Marshal(gate)
	if err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(ctx, node, officebridge.WireEnvelope{Type: officebridge.FrameTypeInteractionGateRequested, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	// Frames are handled in order; wait for the gate to persist before reading the inbox.
	if err := wsjson.Write(ctx, node, officebridge.WireEnvelope{Type: officebridge.FrameTypePing}); err != nil {
		t.Fatal(err)
	}
	readNode(officebridge.FrameTypePong, nil)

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
		if it.SourceType == "interaction_gate" && it.SourceID == gate.GateID && it.ThreadID == run.ThreadID && it.ConversationID == conv.ID {
			foundGate = true
		}
	}
	if !foundGate {
		t.Fatalf("expected pending interaction_gate gat_e2e_1 in inbox, got %+v", inbox.Items)
	}

	decideResp := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/office-bridge/gates/"+gate.GateID+"/decide", tok, protocol.DecideInteractionGateRequest{
		Decision:       protocol.InteractionGateDecisionApproved,
		Nonce:          gate.Nonce,
		IdempotencyKey: "idem_e2e_1",
	})
	defer decideResp.Body.Close()
	if decideResp.StatusCode != http.StatusOK {
		t.Fatalf("POST gates/decide: expected 200, got %d", decideResp.StatusCode)
	}
	var decOut protocol.DecideInteractionGateResponse
	if err := json.NewDecoder(decideResp.Body).Decode(&decOut); err != nil || !decOut.Ok || !decOut.NotifiedNode || decOut.AlreadyDecided ||
		decOut.Gate.DispatchID != run.DispatchID || decOut.Gate.Decision != protocol.InteractionGateDecisionApproved {
		t.Fatalf("unexpected gate decide response: err=%v out=%+v", err, decOut)
	}
	var decided protocol.InteractionGateDecidedPayload
	readNode(officebridge.FrameTypeInteractionGateDecided, &decided)
	if decided.GateID != gate.GateID || decided.Nonce != gate.Nonce || decided.Decision != decOut.Gate.Decision || decided.IdempotencyKey != "idem_e2e_1" {
		t.Fatalf("unexpected gate decision on node: %+v", decided)
	}

	// 3. The approved thread is running again.
	wtResp := doAuthedJSON(t, http.MethodGet, threadsURL+"?archived=false", tok, nil)
	defer wtResp.Body.Close()
	if wtResp.StatusCode != http.StatusOK {
		t.Fatalf("GET work-threads: expected 200, got %d", wtResp.StatusCode)
	}

	var threads protocol.WorkThreadsListResponse
	if err := json.NewDecoder(wtResp.Body).Decode(&threads); err != nil || len(threads.Items) != 1 ||
		threads.Items[0].ThreadID != run.ThreadID || threads.Items[0].Status != protocol.WorkThreadStatusRunning {
		t.Fatalf("expected resumed thread: err=%v threads=%+v", err, threads)
	}

	// 4. SCM Bindings (CNB), Autopilot Rules & Runtime Panel routes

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
}
