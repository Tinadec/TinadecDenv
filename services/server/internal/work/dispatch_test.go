package work_test

import (
	"errors"
	"testing"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func TestDurableWorkerDispatchIsolation(t *testing.T) {
	ctx := t.Context()
	st, svc, _, broadcast, _, clock, ch := setupWorkFixture(t)
	const owner = "usr_owner"
	_, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_1", ChannelID: ch, OwnerUserID: owner, DisplayName: "Worker", OSPlatform: "windows", CreatedAt: clock.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob"} {
		_, err = st.CreateAgentProfile(ctx, store.AgentProfileRecord{
			ID: "agt_" + name, ChannelID: ch, OwnerUserID: owner, WorkerDeviceID: "dev_1", CoreAgentSlug: name,
			Handle: name, DisplayName: name, State: protocol.AgentStateActive, ApprovalTarget: protocol.ApprovalTargetOwner,
			DefaultReplyMode: protocol.AgentReplyModeMentionOnly, CreatedAt: clock.Load(), UpdatedAt: clock.Load(),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(stmt string) {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	input := im.SendMessageInput{ClientMsgID: "multi", BodyText: "@alice @bob"}
	send := func() (protocol.MessageDto, bool, error) {
		return svc.SendClientMessage(ctx, ch, "cnv_general", owner, input)
	}
	exec(`CREATE TRIGGER reject_intent BEFORE INSERT ON agent_dispatches WHEN NEW.target_id='agt_bob' BEGIN SELECT RAISE(ABORT,'reject intent'); END`)
	if _, _, err := send(); err == nil {
		t.Fatal("expected rollback")
	}
	exec(`DROP TRIGGER reject_intent`)
	exec(`CREATE TRIGGER reject_task BEFORE INSERT ON task_executions WHEN NEW.agent_id='agt_bob' BEGIN SELECT RAISE(ABORT,'reject execution'); END`)
	msg, dedup, err := send()
	if err != nil || dedup || len(msg.Dispatches) != 2 || len(broadcast.taskAssigns) != 1 {
		t.Fatalf("send: %+v %v %v", msg, dedup, err)
	}
	var failed, queued protocol.AgentDispatchDto
	for _, d := range msg.Dispatches {
		if d.TargetID == "agt_bob" {
			failed = d
		} else {
			queued = d
		}
	}
	replay, dedup, err := send()
	if err != nil || !dedup || replay.ID != msg.ID || len(broadcast.taskAssigns) != 1 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	q := st.Dispatches()
	items, err := q.List(ctx, ch, msg.ID)
	if err != nil || len(items) != 2 {
		t.Fatalf("list: %+v %v", items, err)
	}
	for _, d := range items {
		if d.ID == failed.ID && (d.Status != "retrying" || d.NextRetryAt <= clock.Load()) {
			t.Fatalf("automatic retry: %+v", d)
		}
	}
	exec(`DROP TRIGGER reject_task`)
	exec(`UPDATE agent_dispatches SET status='failed' WHERE target_id='agt_bob'`)
	result, err := svc.MessageDispatches(ctx, ch, owner, msg.ID, failed.ID)
	if err != nil || len(broadcast.taskAssigns) != 2 {
		t.Fatalf("retry: %+v %v", result, err)
	}
	for _, d := range result.Items {
		if d.Status != "queued" || (d.ID == queued.ID && d.ExecutionID != queued.ExecutionID) || (d.ID == failed.ID && d.ExecutionID == failed.ExecutionID) {
			t.Fatalf("target isolation: %+v", d)
		}
	}
	exec(`UPDATE conversations SET companion_policy='none' WHERE id='cnv_general'`)
	if _, dedup, err := send(); err != nil || !dedup {
		t.Fatalf("dedup after permission change: %v", err)
	}
	input.ClientMsgID = "denied"
	if _, _, err := send(); !errors.Is(err, im.ErrForbidden) {
		t.Fatalf("preflight: %v", err)
	}
	dm, err := svc.CreateConversation(ctx, ch, owner, protocol.CreateConversationRequest{Kind: protocol.ConversationKindAgentDM, Title: "bob", MemberRefs: []protocol.PrincipalRef{{Kind: protocol.PrincipalKindAgent, ID: "agt_bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	direct, _, err := svc.SendClientMessage(ctx, ch, dm.ID, owner, im.SendMessageInput{ClientMsgID: "direct", BodyText: "hello"})
	if err != nil || len(direct.Dispatches) != 1 || direct.Dispatches[0].TargetID != "agt_bob" {
		t.Fatalf("worker DM: %+v %v", direct, err)
	}
}
