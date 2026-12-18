package canvas

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func strPtr(s string) *string    { return &s }
func f64Ptr(v float64) *float64  { return &v }
func boolPtr(b bool) *bool       { return &b }

func newTestCoordinator(t *testing.T) (*Coordinator, *Store, *PresenceHub) {
	t.Helper()
	store, err := OpenSQLiteStore(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hub := NewPresenceHub(nil)
	coord := NewCoordinator(store, hub, nil)
	return coord, store, hub
}

func TestBoardKeyedByBoardIDAndDualSQLitePGDDL(t *testing.T) {
	ctx := context.Background()
	coord, store, _ := newTestCoordinator(t)

	ver, err := store.SchemaVersion(ctx)
	if err != nil || ver != latestCanvasSchemaVersion {
		t.Fatalf("SchemaVersion = (%d, %v), want %d", ver, err, latestCanvasSchemaVersion)
	}

	// Verify PG DDL & placeholder conversion helper
	pgStmts := BuildPGSchemaSQL()
	if len(pgStmts) < 4 {
		t.Fatalf("expected PG DDL statements, got %d", len(pgStmts))
	}
	joined := strings.Join(pgStmts, "\n")
	for _, table := range []string{"canvas_boards", "canvas_objects", "canvas_comments", "canvas_ops"} {
		if !strings.Contains(joined, table) {
			t.Fatalf("PG DDL missing table %s", table)
		}
	}
	if got := convertPlaceholdersToPG("SELECT * FROM canvas_objects WHERE board_id = ? AND object_id = ?"); got != "SELECT * FROM canvas_objects WHERE board_id = $1 AND object_id = $2" {
		t.Fatalf("unexpected PG placeholder conversion: %s", got)
	}

	// Create board owned by space_id + project_id (decoupled from any session_id),
	// docking multiple `work` cards pointing to different sessions/work_items.
	board, err := coord.CreateBoard(ctx, CreateBoardRequest{
		BoardID:     "brd_project_alpha",
		SpaceID:     "spc_core",
		ProjectID:   "prj_alpha",
		ChannelID:   "chn_core",
		Title:       "Alpha Architecture Board",
		OwnerUserID: "usr_alice",
	})
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}
	if board.BoardID != "brd_project_alpha" || board.ProjectID != "prj_alpha" || board.OwnerKind != OwnerKindProject {
		t.Fatalf("unexpected board record: %+v", board)
	}

	resp, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID: "usr_alice",
		Ops: []PropertyOp{
			{
				ClientOpID: "op-w1",
				ObjectID:   "work-1",
				Kind:       strPtr(KindWork),
				X:          f64Ptr(100),
				Y:          f64Ptr(120),
				Props: map[string]json.RawMessage{
					"session_id":   json.RawMessage(`"ses_001"`),
					"work_item_id": json.RawMessage(`"wrk_101"`),
				},
			},
			{
				ClientOpID: "op-w2",
				ObjectID:   "work-2",
				Kind:       strPtr(KindWork),
				X:          f64Ptr(480),
				Y:          f64Ptr(120),
				Props: map[string]json.RawMessage{
					"session_id":   json.RawMessage(`"ses_002"`),
					"work_item_id": json.RawMessage(`"wrk_102"`),
				},
			},
		},
	}, "")
	if err != nil {
		t.Fatalf("ApplyOps work cards: %v", err)
	}
	if resp.Seq != 1 || len(resp.AcceptedOpIDs) != 2 {
		t.Fatalf("unexpected ops response: %+v", resp)
	}
	// Default dimensions for work kind: 320 x 180
	if resp.Objects["work-1"].Width != 320 || resp.Objects["work-1"].Height != 180 {
		t.Fatalf("expected work default dimensions 320x180, got %.0fx%.0f", resp.Objects["work-1"].Width, resp.Objects["work-1"].Height)
	}

	// Reload from fresh Coordinator sharing the same SQLite store to verify persistence
	coord2 := NewCoordinator(store, NewPresenceHub(nil), nil)
	snap, err := coord2.GetSnapshot(ctx, board.BoardID, false)
	if err != nil {
		t.Fatalf("GetSnapshot from reloaded coordinator: %v", err)
	}
	if snap.Seq != 1 || len(snap.Objects) != 2 {
		t.Fatalf("expected persisted seq=1 and 2 objects, got seq=%d count=%d", snap.Seq, len(snap.Objects))
	}
	boards, err := coord2.ListBoards(ctx, "spc_core", "prj_alpha", false)
	if err != nil || len(boards) != 1 || boards[0].BoardID != "brd_project_alpha" {
		t.Fatalf("ListBoards failed: %+v err=%v", boards, err)
	}
}

func TestPropertyLevelLWWConvergenceAndTieBreaking(t *testing.T) {
	ctx := context.Background()
	coord, _, _ := newTestCoordinator(t)
	board, err := coord.CreateBoard(ctx, CreateBoardRequest{SpaceID: "spc_1", Title: "LWW Board"})
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}

	// Initial write at lamport=5 by writer-a
	_, err = coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID: "writer-a",
		Ops: []PropertyOp{{
			ClientOpID: "op-1",
			ObjectID:   "card-1",
			Kind:       strPtr(KindSticky),
			X:          f64Ptr(10),
			Y:          f64Ptr(20),
			Props: map[string]json.RawMessage{
				"text":  json.RawMessage(`"initial"`),
				"color": json.RawMessage(`"yellow"`),
			},
			Timestamps: map[string]LwwTimestamp{
				"*": {Lamport: 5, WriterID: "writer-a"},
			},
		}},
	}, "")
	if err != nil {
		t.Fatalf("initial op: %v", err)
	}

	// Concurrent stale write on x (lamport=4) loses, while newer prop color (lamport=6) wins,
	// and equal lamport=5 on y with lexicographically higher writer_id ("writer-z" > "writer-a") wins!
	resp, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID: "writer-z",
		Ops: []PropertyOp{{
			ClientOpID: "op-2",
			ObjectID:   "card-1",
			X:          f64Ptr(999), // stale lamport 4 -> must lose
			Y:          f64Ptr(77),  // tie lamport 5, writer-z > writer-a -> must win
			Props: map[string]json.RawMessage{
				"text":  json.RawMessage(`"stale-text"`), // lamport 5, writer-0 < writer-a -> must lose
				"color": json.RawMessage(`"blue"`),       // lamport 6 -> must win
			},
			Timestamps: map[string]LwwTimestamp{
				"x":           {Lamport: 4, WriterID: "writer-z"},
				"y":           {Lamport: 5, WriterID: "writer-z"},
				"props.text":  {Lamport: 5, WriterID: "writer-0"},
				"props.color": {Lamport: 6, WriterID: "writer-b"},
			},
		}},
	}, "")
	if err != nil {
		t.Fatalf("second op: %v", err)
	}

	obj := resp.Objects["card-1"]
	if obj.X != 10 {
		t.Fatalf("expected stale X=999 to lose to X=10, got %v", obj.X)
	}
	if obj.Y != 77 {
		t.Fatalf("expected writer-z tie-break Y=77 to win, got %v", obj.Y)
	}
	if string(obj.Props["text"]) != `"initial"` {
		t.Fatalf("expected writer-0 tie-break text to lose, got %s", string(obj.Props["text"]))
	}
	if string(obj.Props["color"]) != `"blue"` {
		t.Fatalf("expected lamport=6 color=blue to win, got %s", string(obj.Props["color"]))
	}
}

func TestStrictDAGParentCycleRejectionAndFractionalSortKeys(t *testing.T) {
	ctx := context.Background()
	coord, _, _ := newTestCoordinator(t)
	board, err := coord.CreateBoard(ctx, CreateBoardRequest{SpaceID: "spc_1", Title: "DAG Board"})
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}

	// Build chain A -> B -> C (C's parent is B, B's parent is A)
	resp, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID: "alice",
		Ops: []PropertyOp{
			{ClientOpID: "c1", ObjectID: "A", Kind: strPtr(KindSection)},
			{ClientOpID: "c2", ObjectID: "B", Kind: strPtr(KindSection), ParentID: strPtr("A"), HasParentID: true},
			{ClientOpID: "c3", ObjectID: "C", Kind: strPtr(KindSticky), ParentID: strPtr("B"), HasParentID: true},
			// Self-cycle on A -> rejected
			{ClientOpID: "c4", ObjectID: "A", ParentID: strPtr("A"), HasParentID: true},
			// Transitive cycle A -> C -> B -> A -> rejected
			{ClientOpID: "c5", ObjectID: "A", ParentID: strPtr("C"), HasParentID: true},
		},
	}, "")
	if err != nil {
		t.Fatalf("ApplyOps DAG: %v", err)
	}
	if len(resp.AcceptedOpIDs) != 3 {
		t.Fatalf("expected 3 accepted ops, got %d (%v)", len(resp.AcceptedOpIDs), resp.AcceptedOpIDs)
	}
	if len(resp.RejectedOps) != 2 {
		t.Fatalf("expected 2 rejected cycle ops, got %+v", resp.RejectedOps)
	}
	for _, r := range resp.RejectedOps {
		if r.Code != CodeParentCycleDetected {
			t.Fatalf("expected code %s, got %s", CodeParentCycleDetected, r.Code)
		}
	}

	// Verify deterministic fractional sort_key strictly increasing for siblings
	if NextFractionalKeyAfter("") != "V" {
		t.Fatalf("expected first key V, got %s", NextFractionalKeyAfter(""))
	}
	k1 := NextFractionalKeyAfter("V")
	k2 := NextFractionalKeyAfter(k1)
	k3 := NextFractionalKeyAfter("zzz")
	if !(k1 > "V" && k2 > k1 && k3 == "zzzV") {
		t.Fatalf("unexpected fractional sort keys: V < %s < %s, zzz -> %s", k1, k2, k3)
	}

	// Sibling sort keys auto-assigned strictly increasing
	sibResp, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID: "alice",
		Ops: []PropertyOp{
			{ClientOpID: "s1", ObjectID: "child-1", Kind: strPtr(KindSticky), ParentID: strPtr("A"), HasParentID: true},
			{ClientOpID: "s2", ObjectID: "child-2", Kind: strPtr(KindSticky), ParentID: strPtr("A"), HasParentID: true},
			{ClientOpID: "s3", ObjectID: "child-3", Kind: strPtr(KindSticky), ParentID: strPtr("A"), HasParentID: true},
		},
	}, "")
	if err != nil {
		t.Fatalf("siblings ops: %v", err)
	}
	sk1, sk2, sk3 := sibResp.Objects["child-1"].SortKey, sibResp.Objects["child-2"].SortKey, sibResp.Objects["child-3"].SortKey
	if !(sk1 < sk2 && sk2 < sk3) {
		t.Fatalf("expected strictly increasing sibling sort keys, got %q, %q, %q", sk1, sk2, sk3)
	}
}

func TestForbiddenBoardPropKeysAndObjectKindValidation(t *testing.T) {
	ctx := context.Background()
	coord, _, _ := newTestCoordinator(t)
	board, err := coord.CreateBoard(ctx, CreateBoardRequest{SpaceID: "spc_1", Title: "Guard Board"})
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}

	// Creating a `board` object with forbidden prop key (case-insensitive) fails atomically
	for _, forbidden := range []string{"tasks", "ITEMS", "Cards", "columns_data", "ColumnsData", "task_list", "TaskList"} {
		_, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
			ClientID: "alice",
			Ops: []PropertyOp{{
				ClientOpID: "bad-" + forbidden,
				ObjectID:   "proj-board-1",
				Kind:       strPtr(KindBoard),
				Props:      map[string]json.RawMessage{forbidden: json.RawMessage(`[]`)},
			}},
		}, "")
		ve, ok := AsValidationError(err)
		if !ok || ve.Code != CodeBoardPropsInvalid {
			t.Fatalf("expected board_props_invalid for key %q, got %v", forbidden, err)
		}
	}

	// Create sticky with "tasks" prop (allowed on sticky), then attempt to convert it to kind "board" -> rejected!
	if _, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID: "alice",
		Ops: []PropertyOp{{
			ClientOpID: "ok-sticky",
			ObjectID:   "obj-convert",
			Kind:       strPtr(KindSticky),
			Props:      map[string]json.RawMessage{"tasks": json.RawMessage(`["a"]`)},
		}},
	}, ""); err != nil {
		t.Fatalf("sticky with tasks should be allowed: %v", err)
	}

	_, err = coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID: "alice",
		Ops: []PropertyOp{{
			ClientOpID: "bad-convert",
			ObjectID:   "obj-convert",
			Kind:       strPtr(KindBoard),
		}},
	}, "")
	if ve, ok := AsValidationError(err); !ok || ve.Code != CodeBoardPropsInvalid {
		t.Fatalf("expected board_props_invalid on conversion to board, got %v", err)
	}

	// All 8 allowed kinds succeed; unknown kind and empty object_id are rejected individually
	ops := make([]PropertyOp, 0, 10)
	for _, k := range []string{KindWork, KindSection, KindSticky, KindText, KindDrawing, KindMedia, KindConnector, KindBoard} {
		kindCopy := k
		ops = append(ops, PropertyOp{ClientOpID: "k-" + k, ObjectID: "obj-" + k, Kind: &kindCopy})
	}
	ops = append(ops,
		PropertyOp{ClientOpID: "bad-kind", ObjectID: "obj-unknown", Kind: strPtr("spreadsheet")},
		PropertyOp{ClientOpID: "bad-id", ObjectID: "   ", Kind: strPtr(KindSticky)},
	)
	resp, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{ClientID: "alice", Ops: ops}, "")
	if err != nil {
		t.Fatalf("8 kinds batch failed: %v", err)
	}
	if len(resp.AcceptedOpIDs) != 8 || len(resp.RejectedOps) != 2 {
		t.Fatalf("expected 8 accepted and 2 rejected, got acc=%d rej=%+v", len(resp.AcceptedOpIDs), resp.RejectedOps)
	}
}

func TestAIPoliteProposalLayerAndHumanDragLockProtection(t *testing.T) {
	ctx := context.Background()
	coord, _, hub := newTestCoordinator(t)
	board, err := coord.CreateBoard(ctx, CreateBoardRequest{SpaceID: "spc_1", Title: "Human+AI Board"})
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}

	// Human creates a normal sticky, an authorized AI section, and a proposal section.
	_, err = coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID:  "human-alice",
		ActorKind: ActorHuman,
		Ops: []PropertyOp{
			{ClientOpID: "h1", ObjectID: "human-card", Kind: strPtr(KindSticky), X: f64Ptr(100), Y: f64Ptr(100)},
			{ClientOpID: "h2", ObjectID: "ai-work-section", Kind: strPtr(KindSection), X: f64Ptr(600), Y: f64Ptr(100)},
			{ClientOpID: "h3", ObjectID: "ai-section-child", Kind: strPtr(KindSticky), ParentID: strPtr("ai-work-section"), HasParentID: true, X: f64Ptr(620), Y: f64Ptr(140)},
			{ClientOpID: "h4", ObjectID: "ai-proposal-section", Kind: strPtr(KindSection), X: f64Ptr(1200), Y: f64Ptr(100)},
		},
	}, "")
	if err != nil {
		t.Fatalf("human setup ops: %v", err)
	}

	// Register human peer and AI peer in PresenceHub
	humanPeer := hub.RegisterPeer(board.BoardID, "human-alice", "Alice", ActorHuman, "", nil)
	agentID := "agt_xiaoya"
	aiPeer := hub.RegisterPeer(board.BoardID, "ai-xiaoya", "Xiaoya", ActorAI, "", &agentID)
	defer hub.UnregisterPeer(board.BoardID, humanPeer.ConnectionID)
	defer hub.UnregisterPeer(board.BoardID, aiPeer.ConnectionID)

	// Human begins dragging "ai-section-child" (even inside an authorized AI section!)
	_, ok := hub.UpdatePresence(board.BoardID, humanPeer.ConnectionID, PresencePatch{
		CursorX:              f64Ptr(630),
		CursorY:              f64Ptr(150),
		DraggingObjectIDs:    []string{"ai-section-child"},
		HasDraggingObjectIDs: true,
		ActiveTool:           "drag",
		Viewport:             &Viewport{X: 0, Y: 0, Zoom: 1.0},
	})
	if !ok {
		t.Fatalf("UpdatePresence failed")
	}

	// AI attempts:
	// 1) Overwrite human-card outside authorized section -> rejected (ai_proposal_required)
	// 2) Mutate ai-section-child while Alice is dragging it -> rejected (human_drag_conflict) even though section is authorized!
	// 3) Create a brand new idea without target section -> accepted & auto-tagged as proposal sticky docked in ai-proposal-section!
	aiResp, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID:  "ai-xiaoya",
		ActorKind: ActorAI,
		AIWritePolicy: &AIWritePolicy{
			ProposalSectionID:       "ai-proposal-section",
			AllowedTargetSectionIDs: []string{"ai-work-section"},
		},
		Ops: []PropertyOp{
			{ClientOpID: "ai-1", ObjectID: "human-card", X: f64Ptr(999)},
			{ClientOpID: "ai-2", ObjectID: "ai-section-child", X: f64Ptr(700)},
			{
				ClientOpID: "ai-3",
				ObjectID:   "ai-idea-1",
				X:          f64Ptr(1220),
				Y:          f64Ptr(160),
				Props:      map[string]json.RawMessage{"text": json.RawMessage(`"Consider adding cache layer"`)},
			},
		},
	}, aiPeer.ConnectionID)
	if err != nil {
		t.Fatalf("AI ApplyOps failed: %v", err)
	}
	if len(aiResp.AcceptedOpIDs) != 1 || aiResp.AcceptedOpIDs[0] != "ai-3" {
		t.Fatalf("expected only ai-3 accepted, got acc=%v rej=%+v", aiResp.AcceptedOpIDs, aiResp.RejectedOps)
	}
	if len(aiResp.RejectedOps) != 2 {
		t.Fatalf("expected 2 rejected AI ops, got %+v", aiResp.RejectedOps)
	}
	rejCodes := map[string]string{}
	for _, r := range aiResp.RejectedOps {
		rejCodes[r.ClientOpID] = r.Code
	}
	if rejCodes["ai-1"] != CodeAIProposalRequired {
		t.Fatalf("expected ai-1 rejected with %s, got %s", CodeAIProposalRequired, rejCodes["ai-1"])
	}
	if rejCodes["ai-2"] != CodeHumanDragConflict {
		t.Fatalf("expected ai-2 rejected with %s, got %s", CodeHumanDragConflict, rejCodes["ai-2"])
	}

	// Verify auto-tagged proposal metadata & proposal section docking
	idea := aiResp.Objects["ai-idea-1"]
	if idea.Kind != KindSticky {
		t.Fatalf("expected default AI proposal kind sticky, got %s", idea.Kind)
	}
	if string(idea.Props["proposal"]) != "true" || string(idea.Props["proposal_status"]) != `"pending"` {
		t.Fatalf("expected proposal=true & proposal_status=pending, got props=%+v", idea.Props)
	}
	if idea.ParentID == nil || *idea.ParentID != "ai-proposal-section" {
		t.Fatalf("expected AI proposal docked under ai-proposal-section, got %v", idea.ParentID)
	}

	// Once human releases drag lock, AI CAN organize ai-section-child inside the authorized section!
	hub.UpdatePresence(board.BoardID, humanPeer.ConnectionID, PresencePatch{
		DraggingObjectIDs:    []string{},
		HasDraggingObjectIDs: true,
		ActiveTool:           "select",
	})
	aiResp2, err := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
		ClientID:  "ai-xiaoya",
		ActorKind: ActorAI,
		AIWritePolicy: &AIWritePolicy{
			AllowedTargetSectionIDs: []string{"ai-work-section"},
		},
		Ops: []PropertyOp{
			{ClientOpID: "ai-2-retry", ObjectID: "ai-section-child", X: f64Ptr(700)},
		},
	}, "")
	if err != nil || len(aiResp2.AcceptedOpIDs) != 1 || aiResp2.Objects["ai-section-child"].X != 700 {
		t.Fatalf("expected AI write in authorized section to succeed after human releases drag, resp=%+v err=%v", aiResp2, err)
	}

	// Human promotes AI proposal -> proposal=false, proposal_status="accepted"
	promResp, err := coord.PromoteProposal(ctx, board.BoardID, "ai-idea-1", "human-alice", true)
	if err != nil {
		t.Fatalf("PromoteProposal: %v", err)
	}
	if string(promResp.Objects["ai-idea-1"].Props["proposal"]) != "false" || string(promResp.Objects["ai-idea-1"].Props["proposal_status"]) != `"accepted"` {
		t.Fatalf("expected promoted proposal props, got %+v", promResp.Objects["ai-idea-1"].Props)
	}

	// Verify humanPeer received real-time broadcast frames from AI ops
	select {
	case frame := <-humanPeer.Send:
		if !strings.Contains(string(frame), `"ops_broadcast"`) {
			t.Fatalf("expected ops_broadcast frame, got %s", string(frame))
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for ops_broadcast on humanPeer")
	}

	// Verify collaborators list includes both human and AI
	collabs := hub.GetCollaborators(board.BoardID)
	if len(collabs) != 2 || collabs[0].Role != ActorHuman || collabs[1].Role != ActorAI {
		t.Fatalf("expected [human, ai] collaborators, got %+v", collabs)
	}
}

func TestOfficePublishBidirectionalSyncAndComments(t *testing.T) {
	ctx := context.Background()
	coord, _, _ := newTestCoordinator(t)

	// Publish personal Office board to Denv with bidirectional sync
	snap, err := coord.PublishFromOffice(ctx, PublishBoardRequest{
		SpaceID:             "spc_team",
		ProjectID:           "prj_unified",
		Title:               "Sprint Planning",
		OwnerUserID:         "usr_bob",
		SourceNodeID:        "node_macbook",
		SourceOfficeBoardID: "office_brd_42",
		Bidirectional:       true,
		Objects: []BoardObject{
			{
				ID:      "sec-1",
				Kind:    KindSection,
				SortKey: "V",
				X:       0, Y: 0, Width: 640, Height: 420,
				Props: map[string]json.RawMessage{"title": json.RawMessage(`"Backlog"`)},
				PropTimestamps: map[string]LwwTimestamp{
					"*": {Lamport: 10, WriterID: "office-mac"},
				},
			},
			{
				ID:       "note-1",
				Kind:     KindSticky,
				ParentID: strPtr("sec-1"),
				SortKey:  "k",
				X:        40, Y: 60, Width: 220, Height: 220,
				Props: map[string]json.RawMessage{"text": json.RawMessage(`"From Office"`)},
				PropTimestamps: map[string]LwwTimestamp{
					"*": {Lamport: 10, WriterID: "office-mac"},
				},
			},
		},
		Comments: []CommentPin{
			{
				PinID:      "pin-1",
				ObjectID:   strPtr("note-1"),
				X:          50, Y: 70,
				AuthorID:   "usr_bob",
				AuthorName: "Bob",
				AuthorKind: ActorHuman,
				Body:       "Initial thought",
				Mentions:   []string{"alice", "ALICE"},
				Replies: []CommentReply{{
					ReplyID:    "rep-1",
					AuthorID:   "ai_bot",
					AuthorName: "Bot",
					AuthorKind: ActorAI,
					Body:       "Noted!",
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("PublishFromOffice: %v", err)
	}
	if snap.SyncMode != SyncModeBidirectional || len(snap.Objects) != 2 || len(snap.Comments) != 1 {
		t.Fatalf("unexpected published snapshot: %+v", snap)
	}
	if len(snap.Comments[0].Mentions) != 1 || len(snap.Comments[0].Replies) != 1 {
		t.Fatalf("expected deduplicated mentions & 1 reply, got %+v", snap.Comments[0])
	}

	headAfterPublish := snap.Seq

	// Denv web collaborator edits note-1 while Office is offline (lamport 12)
	pushResp, err := coord.SyncPush(ctx, snap.BoardID, OpsRequest{
		ClientID: "web-alice",
		Ops: []PropertyOp{{
			ClientOpID: "web-1",
			ObjectID:   "note-1",
			Props:      map[string]json.RawMessage{"text": json.RawMessage(`"Edited on Denv Web"`)},
			Timestamps: map[string]LwwTimestamp{"props.text": {Lamport: 12, WriterID: "web-alice"}},
		}},
	}, "")
	if err != nil {
		t.Fatalf("SyncPush: %v", err)
	}
	if pushResp.Seq != headAfterPublish+1 {
		t.Fatalf("expected monotonic seq %d, got %d", headAfterPublish+1, pushResp.Seq)
	}

	// Re-publish older Office snapshot (lamport 10) -> must NOT overwrite lamport 12 web edit!
	snap2, err := coord.PublishFromOffice(ctx, PublishBoardRequest{
		SpaceID:             "spc_team",
		SourceNodeID:        "node_macbook",
		SourceOfficeBoardID: "office_brd_42",
		Bidirectional:       true,
		Objects: []BoardObject{{
			ID:      "note-1",
			Kind:    KindSticky,
			SortKey: "k",
			Props:   map[string]json.RawMessage{"text": json.RawMessage(`"Stale Office Text"`)},
			PropTimestamps: map[string]LwwTimestamp{
				"*": {Lamport: 10, WriterID: "office-mac"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("second PublishFromOffice: %v", err)
	}
	if snap2.BoardID != snap.BoardID {
		t.Fatalf("expected re-publish to bind to existing board %s, got %s", snap.BoardID, snap2.BoardID)
	}
	if string(snap2.Objects["note-1"].Props["text"]) != `"Edited on Denv Web"` {
		t.Fatalf("expected lamport 12 web edit to survive stale Office re-publish, got %s", string(snap2.Objects["note-1"].Props["text"]))
	}

	// SyncPull since headAfterPublish returns incremental op-log entries
	pull, err := coord.SyncPull(ctx, snap.BoardID, headAfterPublish, 100)
	if err != nil {
		t.Fatalf("SyncPull: %v", err)
	}
	if len(pull.Entries) < 1 || pull.HeadSeq != snap2.Seq {
		t.Fatalf("unexpected SyncPull response: %+v", pull)
	}

	// Comment Patch + Delete lifecycle
	patched, err := coord.PatchComment(ctx, snap.BoardID, "pin-1", PatchCommentRequest{
		Resolved: boolPtr(true),
		Body:     strPtr("Resolved thought"),
	})
	if err != nil || !patched.Resolved || patched.Body != "Resolved thought" {
		t.Fatalf("PatchComment failed: %+v err=%v", patched, err)
	}
	deleted, _, err := coord.DeleteComment(ctx, snap.BoardID, "pin-1")
	if err != nil || !deleted {
		t.Fatalf("DeleteComment failed: deleted=%v err=%v", deleted, err)
	}
}

func TestConcurrentMultiWriterLWWAndPresenceRaceSafety(t *testing.T) {
	ctx := context.Background()
	coord, _, hub := newTestCoordinator(t)
	board, err := coord.CreateBoard(ctx, CreateBoardRequest{SpaceID: "spc_race", Title: "Concurrency Board"})
	if err != nil {
		t.Fatalf("CreateBoard: %v", err)
	}

	const writers = 12
	const opsPerWriter = 10
	var wg sync.WaitGroup
	errs := make(chan error, writers*opsPerWriter)

	for w := 0; w < writers; w++ {
		writerID := fmt.Sprintf("writer-%02d", w)
		wg.Add(1)
		go func(wIdx int, wID string) {
			defer wg.Done()
			peer := hub.RegisterPeer(board.BoardID, wID, wID, ActorHuman, "", nil)
			defer hub.UnregisterPeer(board.BoardID, peer.ConnectionID)

			for step := 1; step <= opsPerWriter; step++ {
				hub.UpdatePresence(board.BoardID, peer.ConnectionID, PresencePatch{
					CursorX: f64Ptr(float64(wIdx*10 + step)),
					CursorY: f64Ptr(float64(step * 5)),
				})
				lamport := int64(step)
				_, aerr := coord.ApplyOps(ctx, board.BoardID, OpsRequest{
					ClientID:  wID,
					ActorKind: ActorHuman,
					Ops: []PropertyOp{
						{
							ClientOpID: fmt.Sprintf("%s-shared-%d", wID, step),
							ObjectID:   "shared-card",
							Kind:       strPtr(KindSticky),
							X:          f64Ptr(float64(wIdx*100 + step)),
							Props: map[string]json.RawMessage{
								"winner": json.RawMessage(fmt.Sprintf("%q", wID)),
							},
							Timestamps: map[string]LwwTimestamp{
								"x":            {Lamport: lamport, WriterID: wID},
								"props.winner": {Lamport: lamport, WriterID: wID},
							},
						},
						{
							ClientOpID: fmt.Sprintf("%s-own-%d", wID, step),
							ObjectID:   fmt.Sprintf("card-%s", wID),
							Kind:       strPtr(KindSticky),
							X:          f64Ptr(float64(step)),
						},
					},
				}, peer.ConnectionID)
				if aerr != nil {
					errs <- aerr
					return
				}
			}
		}(w, writerID)
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent op failed: %v", err)
	}

	snap, err := coord.GetSnapshot(ctx, board.BoardID, false)
	if err != nil {
		t.Fatalf("GetSnapshot after concurrency: %v", err)
	}
	if snap.Seq != int64(writers*opsPerWriter) {
		t.Fatalf("expected monotonic seq %d, got %d", writers*opsPerWriter, snap.Seq)
	}
	// Deterministic LWW convergence: highest (lamport=10, writer_id="writer-11") MUST win regardless of goroutine schedule!
	shared := snap.Objects["shared-card"]
	if string(shared.Props["winner"]) != `"writer-11"` {
		t.Fatalf("expected deterministic LWW winner writer-11 at lamport=10, got %s", string(shared.Props["winner"]))
	}
	if shared.X != float64(11*100+10) {
		t.Fatalf("expected deterministic X=%v, got %v", float64(11*100+10), shared.X)
	}
	if len(snap.Objects) != writers+1 {
		t.Fatalf("expected %d total objects, got %d", writers+1, len(snap.Objects))
	}
}
