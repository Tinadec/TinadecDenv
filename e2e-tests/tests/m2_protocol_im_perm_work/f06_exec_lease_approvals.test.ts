import { ChannelId, FrameFlags } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  genClientId,
  M2WsClient,
  type M2Target,
  resolveM2Target,
} from './_helpers.ts';

async function provisionAgentAndWorker(
  target: M2Target,
  tag: string,
  approvalTarget: 'owner' | 'requester' = 'owner',
): Promise<{ deviceId: string; agentId: string }> {
  const devRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
    body: { display_name: `Worker-${tag}`, os_platform: 'windows' },
  });
  assertEqual(devRes.status, 201, `Device create failed: ${devRes.rawText}`);
  const agtRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
    body: {
      worker_device_id: devRes.body.id,
      core_agent_slug: `coder_${tag}`,
      handle: `coder_${tag}`,
      display_name: `Coder ${tag}`,
      approval_target: approvalTarget,
    },
  });
  assertEqual(agtRes.status, 201, `Agent create failed: ${agtRes.rawText}`);
  return { deviceId: devRes.body.id, agentId: agtRes.body.id };
}

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T1-001',
      featureId: 6,
      tier: 1,
      name: 'Assigning work item to agt_* dispatches exec.task_assign with 45s lease to worker WS',
      tags: ['exec', 'a2a', 'lease'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't1001');

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({
          token: target.ownerToken,
          deviceId,
          deviceRole: 'worker',
        });

        const workRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Implement auth middleware',
            assignee_kind: 'agent',
            assignee_id: agentId,
          },
        });
        assertEqual(workRes.status, 201, 'Work item creation failed');

        const assign = await workerWs.waitOp('exec.task_assign');
        const d = assign.envelope?.data ?? {};
        assert(String(d.execution_id).startsWith('exc_'), 'execution_id starts with exc_');
        assert(String(d.lease_id).startsWith('lse_'), 'lease_id starts with lse_');
        assert(typeof d.lease_token === 'string' && d.lease_token.length >= 16, 'lease_token present');
        assertEqual(d.expires_in_sec, 45, 'Default lease is 45s');
        assertEqual(d.agent_id, agentId, 'agent_id matches');
        assertEqual(d.work_item_id, workRes.body.id, 'work_item_id matches');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T1-002',
      featureId: 6,
      tier: 1,
      name: 'Worker renews lease via exec.lease_renew transitioning planning -> executing',
      tags: ['exec', 'lease_renew'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't1002');
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Lease renew task', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const d = assign.envelope?.data ?? {};

        const reqId = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.lease_renew',
          {
            execution_id: d.execution_id,
            lease_id: d.lease_id,
            lease_token: d.lease_token,
            phase: 'executing',
            core_session_id: 'ses_core_1',
            core_run_id: 'run_core_1',
            progress_pct: 50,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await workerWs.waitAck(reqId);
        assertEqual(ack.frame.flags & FrameFlags.ERROR, 0, 'lease_renew must succeed');
        assertEqual(ack.envelope?.data.phase, 'executing', 'phase updated to executing');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T1-003',
      featureId: 6,
      tier: 1,
      name: 'Worker exec.approval_requested creates apr_*, posts approval_card, and notifies approver',
      tags: ['exec', 'approval'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't1003', 'owner');

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_owner_viewer' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Write config file', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        const reqId = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_requested',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            core_permission_req_id: 'perm_req_001',
            tool_name: 'fs.write',
            params_summary: { path: 'config.json' },
            risk_level: 'high',
            eligible_approver_ids: [target.ownerUserId],
            created_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await workerWs.waitAck(reqId);
        assert(String(ack.envelope?.data.approval_id).startsWith('apr_'), 'approval_id has apr_ prefix');
        assert(String(ack.envelope?.data.card_message_id).startsWith('msg_'), 'card_message_id posted');

        const pushed = await ownerWs.waitOp('exec.approval_requested');
        assertEqual(pushed.envelope?.data.approval_id, ack.envelope?.data.approval_id, 'Owner receives approval request');
        const cardMsg = await ownerWs.waitOp('im.event');
        assertEqual((cardMsg.envelope?.data.message as Record<string, unknown>).kind, 'approval_card', 'approval_card posted to chat');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T1-004',
      featureId: 6,
      tier: 1,
      name: 'Eligible human approves via exec.approval_decided and worker completes with agent_report',
      tags: ['exec', 'approval', 'completion'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't1004');
        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_owner_t1004' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Approve & finish', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        const rApr = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_requested',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            core_permission_req_id: 'perm_req_004',
            tool_name: 'fs.write',
            params_summary: { path: 'src/a.ts' },
            risk_level: 'medium',
            eligible_approver_ids: [target.ownerUserId],
            created_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const aprAck = await workerWs.waitAck(rApr);
        const approvalId = String(aprAck.envelope?.data.approval_id);

        const rDec = ownerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_decided',
          {
            approval_id: approvalId,
            execution_id: execId,
            core_permission_req_id: 'perm_req_004',
            decision: 'approved',
            scope: 'once',
            idempotency_key: genClientId('idemp_'),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await ownerWs.waitAck(rDec);

        const workerDec = await workerWs.waitOp('exec.approval_decided');
        assertEqual(workerDec.envelope?.data.decision, 'approved', 'Worker notified of approval');

        const rFin = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.task_finished',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            status: 'completed',
            result_summary_md: 'Updated src/a.ts cleanly',
            artifacts: [{ kind: 'file', title: 'src/a.ts', path: 'src/a.ts' }],
            finished_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const finAck = await workerWs.waitAck(rFin);
        assertEqual(finAck.envelope?.data.status, 'completed', 'Task completed');

        const reportEv = await ownerWs.waitFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
        );
        const reportMsg = reportEv.envelope?.data.message as Record<string, unknown>;
        assertEqual(reportMsg.body_text, 'Updated src/a.ts cleanly', 'agent_report emitted over WS');

        const msgs = await target.ownerClient.request<{
          items: Array<{ kind: string; body_text: string }>;
        }>('GET', `/api/v1/conversations/${target.generalConversationId}/messages`);
        assertEqual(msgs.status, 200, 'GET /messages succeeded');
        assert(
          msgs.body.items.some((m) => m.kind === 'agent_report' && m.body_text === 'Updated src/a.ts cleanly'),
          'agent_report persisted in conversation history',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T1-005',
      featureId: 6,
      tier: 1,
      name: 'Offline worker reconnects with exec_cursor and receives queued exec.approval_decided from outbox',
      tags: ['exec', 'outbox', 'reconnect'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't1005');
        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_owner_t1005' });

        const workerWs1 = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs1.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Outbox test', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs1.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        const rApr = workerWs1.sendJson(
          ChannelId.EXEC,
          'exec.approval_requested',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            core_permission_req_id: 'perm_outbox',
            tool_name: 'git_push',
            params_summary: {},
            risk_level: 'high',
            eligible_approver_ids: [target.ownerUserId],
            created_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const aprAck = await workerWs1.waitAck(rApr);
        const approvalId = String(aprAck.envelope?.data.approval_id);

        // Worker goes offline before approval decision arrives
        workerWs1.close();
        await new Promise((r) => setTimeout(r, 40));

        const rDec = ownerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_decided',
          {
            approval_id: approvalId,
            execution_id: execId,
            core_permission_req_id: 'perm_outbox',
            decision: 'approved',
            idempotency_key: genClientId('idemp_'),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await ownerWs.waitAck(rDec);

        // Worker reconnects with exec_cursor=0
        const workerWs2 = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await workerWs2.hello({
          token: target.ownerToken,
          deviceId,
          deviceRole: 'worker',
          execCursor: 0,
        });
        assert(Number(payload.pending_exec_events) >= 1, 'Pending exec events reported');
        const replayed = await workerWs2.waitOp('exec.approval_decided');
        assertEqual(replayed.envelope?.data.approval_id, approvalId, 'Outbox replayed approval decision');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T2-001',
      featureId: 6,
      tier: 2,
      name: 'exec.lease_renew after 45s lease expiration returns lease_expired ERROR ACK',
      tags: ['exec', 'lease', 'timeout', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { leaseTimeoutSec: 45 });
        assert(target.mock, 'mock required for clock advance');
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't2001');
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Expiring lease', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const d = assign.envelope?.data ?? {};

        // Advance simulated clock past 45s
        target.mock.setSimulatedNowMs(target.mock.getNowMs() + 46_000);

        const reqId = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.lease_renew',
          {
            execution_id: d.execution_id,
            lease_id: d.lease_id,
            lease_token: d.lease_token,
            phase: 'executing',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await workerWs.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Expired lease must return ERROR ACK');
        assertEqual(ack.envelope?.data.code, 'lease_expired', 'Code must be lease_expired');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T2-002',
      featureId: 6,
      tier: 2,
      name: 'exec.lease_renew with wrong lease_token or from non-owning worker is rejected',
      tags: ['exec', 'lease', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const w1 = await provisionAgentAndWorker(target, 't2002a');
        const w2 = await provisionAgentAndWorker(target, 't2002b');

        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws1.hello({ token: target.ownerToken, deviceId: w1.deviceId, deviceRole: 'worker' });
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws2.hello({ token: target.ownerToken, deviceId: w2.deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Lease steal test', assignee_kind: 'agent', assignee_id: w1.agentId },
        });
        const assign = await ws1.waitOp('exec.task_assign');
        const d = assign.envelope?.data ?? {};

        // Wrong token from owning worker
        const badTokReq = ws1.sendJson(
          ChannelId.EXEC,
          'exec.lease_renew',
          {
            execution_id: d.execution_id,
            lease_id: d.lease_id,
            lease_token: 'wrong_token_000',
            phase: 'executing',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const badTokAck = await ws1.waitAck(badTokReq);
        assert((badTokAck.frame.flags & FrameFlags.ERROR) !== 0, 'Wrong lease_token rejected');

        // Valid token used by non-owning worker
        const stealReq = ws2.sendJson(
          ChannelId.EXEC,
          'exec.lease_renew',
          {
            execution_id: d.execution_id,
            lease_id: d.lease_id,
            lease_token: d.lease_token,
            phase: 'executing',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const stealAck = await ws2.waitAck(stealReq);
        assert((stealAck.frame.flags & FrameFlags.ERROR) !== 0, 'Non-owning worker rejected');

        // Complete execution, then verify post-terminal lease_renew and approval_requested are rejected (NEW-A4)
        const finAck = await ws1.waitAck(
          ws1.sendJson(
            ChannelId.EXEC,
            'exec.task_finished',
            {
              execution_id: d.execution_id,
              channel_id: target.channelId,
              conversation_id: target.generalConversationId,
              status: 'completed',
              result_summary_md: 'Done cleanly',
              finished_at: Date.now(),
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assertEqual(finAck.frame.flags & FrameFlags.ERROR, 0, 'Initial completion succeeds');

        const postLeaseAck = await ws1.waitAck(
          ws1.sendJson(
            ChannelId.EXEC,
            'exec.lease_renew',
            {
              execution_id: d.execution_id,
              lease_id: d.lease_id,
              lease_token: d.lease_token,
              phase: 'executing',
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assert((postLeaseAck.frame.flags & FrameFlags.ERROR) !== 0, 'Post-terminal lease_renew must fail');
        assertEqual(postLeaseAck.envelope?.data.code, 'conflict', 'Post-terminal lease_renew code=conflict');

        const postAprAck = await ws1.waitAck(
          ws1.sendJson(
            ChannelId.EXEC,
            'exec.approval_requested',
            {
              execution_id: d.execution_id,
              channel_id: target.channelId,
              conversation_id: target.generalConversationId,
              core_permission_req_id: 'perm_post_term',
              tool_name: 'fs.write',
              params_summary: { path: 'x.ts' },
              risk_level: 'high',
              eligible_approver_ids: [target.ownerUserId],
              created_at: Date.now(),
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assert((postAprAck.frame.flags & FrameFlags.ERROR) !== 0, 'Post-terminal approval_requested must fail');
        assertEqual(postAprAck.envelope?.data.code, 'conflict', 'Post-terminal approval_requested code=conflict');

        if (target.mock) {
          const rec = target.mock.getExecutions().find((e) => e.id === d.execution_id);
          assertEqual(rec?.status, 'completed', 'Terminal status must remain completed');
        }
        const msgs = await target.ownerClient.request<{ items: Array<{ kind: string }> }>(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assert(
          !msgs.body.items.some((m) => m.kind === 'approval_card'),
          'Post-terminal approval_requested must not emit approval_card',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T2-003',
      featureId: 6,
      tier: 2,
      name: 'Non-eligible member attempting exec.approval_decided is rejected with forbidden',
      tags: ['exec', 'approval', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const bystander = await target.seedMember('usr_f06_bystander', 'member');
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't2003', 'owner');

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });
        const bystanderWs = await M2WsClient.connect(ctx, target.wsUrl);
        await bystanderWs.hello({ token: bystander.token, deviceId: 'dev_bystander' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Restricted approval', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        const rApr = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_requested',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            core_permission_req_id: 'perm_2003',
            tool_name: 'rm',
            params_summary: {},
            risk_level: 'critical',
            eligible_approver_ids: [target.ownerUserId],
            created_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const aprAck = await workerWs.waitAck(rApr);
        const approvalId = String(aprAck.envelope?.data.approval_id);

        const rHack = bystanderWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_decided',
          {
            approval_id: approvalId,
            execution_id: execId,
            core_permission_req_id: 'perm_2003',
            decision: 'approved',
            idempotency_key: genClientId('idemp_'),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ackHack = await bystanderWs.waitAck(rHack);
        assert((ackHack.frame.flags & FrameFlags.ERROR) !== 0, 'Non-eligible user cannot approve');
        assertEqual(ackHack.envelope?.data.code, 'forbidden', 'Code must be forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T2-004',
      featureId: 6,
      tier: 2,
      name: 'Duplicate idempotency_key replays safely while conflicting decision returns approval_already_decided',
      tags: ['exec', 'approval', 'idempotency', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't2004', 'owner');

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_owner_2004' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Approval conflict', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        const rApr = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_requested',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            core_permission_req_id: 'perm_2004',
            tool_name: 'fs.write',
            params_summary: {},
            risk_level: 'medium',
            eligible_approver_ids: [target.ownerUserId],
            created_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const aprAck = await workerWs.waitAck(rApr);
        const approvalId = String(aprAck.envelope?.data.approval_id);

        const key1 = genClientId('idemp_');
        const d1 = ownerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_decided',
          {
            approval_id: approvalId,
            execution_id: execId,
            core_permission_req_id: 'perm_2004',
            decision: 'approved',
            idempotency_key: key1,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a1 = await ownerWs.waitAck(d1);
        assertEqual(a1.frame.flags & FrameFlags.ERROR, 0, 'First decision succeeds');

        // Replay with identical idempotency_key
        const d2 = ownerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_decided',
          {
            approval_id: approvalId,
            execution_id: execId,
            core_permission_req_id: 'perm_2004',
            decision: 'approved',
            idempotency_key: key1,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a2 = await ownerWs.waitAck(d2);
        assertEqual(a2.frame.flags & FrameFlags.ERROR, 0, 'Replay with same idempotency_key succeeds');
        assertEqual(a2.envelope?.data.deduplicated, true, 'Marked deduplicated');

        // Conflicting second decision with new key
        const d3 = ownerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_decided',
          {
            approval_id: approvalId,
            execution_id: execId,
            core_permission_req_id: 'perm_2004',
            decision: 'rejected',
            idempotency_key: genClientId('idemp_'),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a3 = await ownerWs.waitAck(d3);
        assert((a3.frame.flags & FrameFlags.ERROR) !== 0, 'Conflicting decision must fail');
        assertEqual(a3.envelope?.data.code, 'approval_already_decided', 'Code approval_already_decided');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F06-T2-005',
      featureId: 6,
      tier: 2,
      name: 'Rejecting approval notifies worker and blocks exec.task_finished status=completed',
      tags: ['exec', 'approval', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await provisionAgentAndWorker(target, 't2005', 'owner');

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_owner_2005' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Rejected action', assignee_kind: 'agent', assignee_id: agentId },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        const rApr = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_requested',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            core_permission_req_id: 'perm_2005',
            tool_name: 'rm',
            params_summary: { path: '/' },
            risk_level: 'critical',
            eligible_approver_ids: [target.ownerUserId],
            created_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const aprAck = await workerWs.waitAck(rApr);
        const approvalId = String(aprAck.envelope?.data.approval_id);

        // Attempting to finish as 'completed' while approval is still pending must also be refused
        const rFinPending = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.task_finished',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            status: 'completed',
            result_summary_md: 'Tried to bypass pending approval',
            finished_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const finPendingAck = await workerWs.waitAck(rFinPending);
        assert((finPendingAck.frame.flags & FrameFlags.ERROR) !== 0, 'Cannot complete while approval is pending');

        const rDec = ownerWs.sendJson(
          ChannelId.EXEC,
          'exec.approval_decided',
          {
            approval_id: approvalId,
            execution_id: execId,
            core_permission_req_id: 'perm_2005',
            decision: 'rejected',
            reason: 'Too dangerous',
            idempotency_key: genClientId('idemp_'),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await ownerWs.waitAck(rDec);
        const wDec = await workerWs.waitOp('exec.approval_decided');
        assertEqual(wDec.envelope?.data.decision, 'rejected', 'Worker receives rejected decision');

        // Attempting to finish as 'completed' after rejection must be refused
        const rFin = workerWs.sendJson(
          ChannelId.EXEC,
          'exec.task_finished',
          {
            execution_id: execId,
            channel_id: target.channelId,
            conversation_id: target.generalConversationId,
            status: 'completed',
            result_summary_md: 'Tried to bypass rejection',
            finished_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const finAck = await workerWs.waitAck(rFin);
        assert((finAck.frame.flags & FrameFlags.ERROR) !== 0, 'Cannot complete after rejected approval');
      },
    }),
  );
}
