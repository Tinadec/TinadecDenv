import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  M2WsClient,
  type M2Target,
  resolveM2Target,
  sendImMessage,
} from './_helpers.ts';

async function seedWorkerDevice(target: M2Target, label: string): Promise<string> {
  const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
    body: { display_name: label, os_platform: 'windows' },
  });
  assertEqual(dev.status, 201, `Device ${label} failed`);
  return dev.body.id;
}

async function seedAgentOnDevice(
  target: M2Target,
  deviceId: string,
  handle: string,
  replyMode: 'mention_only' | 'autonomous_observe' = 'mention_only',
): Promise<string> {
  const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
    body: {
      worker_device_id: deviceId,
      core_agent_slug: handle,
      handle,
      display_name: handle,
      default_reply_mode: replyMode,
    },
  });
  assertEqual(agt.status, 201, `Agent ${handle} failed`);
  return agt.body.id;
}

async function setTrustedPeers(target: M2Target, agentId: string, peerIds: string[]): Promise<void> {
  const res = await target.ownerClient.request('PATCH', `/api/v1/agents/${agentId}/card`, {
    body: { trusted_peer_ids: peerIds },
  });
  assertEqual(res.status, 200, `PATCH trusted_peer_ids failed for ${agentId}`);
}

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T1-001',
      featureId: 18,
      tier: 1,
      name: 'Direct human @agent delegation (parent_execution_id: null) succeeds with exc_*',
      tags: ['loopguard', 'a2a', 'delegation'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-lg_a1');
        const agtA = await seedAgentOnDevice(target, devId, 'lg_a1');

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: devId, deviceRole: 'worker' });

        await sendImMessage(ctx, target, {
          body: '@lg_a1 Analyze module',
          mentions: [{ kind: 'agent', id: agtA }],
        });

        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id ?? '');
        assert(execId.startsWith('exc_'), 'Execution ID must start with exc_');
        assertEqual(assign.envelope?.data.agent_id, agtA, 'Assigned to agtA');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T1-002',
      featureId: 18,
      tier: 1,
      name: 'Acyclic A2A delegation chain Agent A -> Agent B -> Agent C succeeds cleanly',
      tags: ['loopguard', 'a2a', 'dag'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-chain');
        const agtA = await seedAgentOnDevice(target, devId, 'chain_a');
        const agtB = await seedAgentOnDevice(target, devId, 'chain_b');
        const agtC = await seedAgentOnDevice(target, devId, 'chain_c');
        await setTrustedPeers(target, agtA, [agtB]);
        await setTrustedPeers(target, agtB, [agtC]);

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: devId, deviceRole: 'worker' });

        await sendImMessage(ctx, target, {
          body: '@chain_a Step 1',
          mentions: [{ kind: 'agent', id: agtA }],
        });
        const eA = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);
        assert(eA.startsWith('exc_'), 'Step A assigned');

        await sendImMessage(ctx, target, {
          body: '@chain_b Step 2',
          mentions: [{ kind: 'agent', id: agtB }],
          payloadJson: { parent_execution_id: eA },
        });
        const eB = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);
        assert(eB.startsWith('exc_'), 'Step B assigned');

        await sendImMessage(ctx, target, {
          body: '@chain_c Step 3',
          mentions: [{ kind: 'agent', id: agtC }],
          payloadJson: { parent_execution_id: eB },
        });
        const eC = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);
        assert(eC.startsWith('exc_'), 'Step C assigned');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T1-003',
      featureId: 18,
      tier: 1,
      name: 'Human message in autonomous_observe conversation triggers authorized autonomous observation',
      tags: ['loopguard', 'autonomous_observe'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-obs_bot');
        const observerId = await seedAgentOnDevice(target, devId, 'obs_bot', 'autonomous_observe');

        const conv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: {
            kind: 'group',
            title: 'Auto Observe Room',
            autonomous_agent_ids: [observerId],
          },
        });
        assertEqual(conv.status, 201, 'Conv creation failed');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_lg_obs_viewer' });
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'Please summarize our release blockers',
        });

        await ws.waitFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
        );

        const msgs = await target.ownerClient.request<{
          items: Array<{ sender_kind: string; kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${conv.body.id}/messages`);
        assertEqual(msgs.body.items.length, 2, 'Human message + 1 autonomous agent_report');
        assertEqual(msgs.body.items[1]!.sender_kind, 'agent', 'Second message from agent');
        assertEqual(msgs.body.items[1]!.kind, 'agent_report', 'Kind is agent_report');
        assertEqual(msgs.body.items[1]!.payload_json.is_autonomous_output, true, 'Marked is_autonomous_output=true');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T1-004',
      featureId: 18,
      tier: 1,
      name: 'Autonomous agent_report with is_autonomous_output=true never triggers peer autonomous agents',
      tags: ['loopguard', 'autonomous_observe', 'suppression'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-auto-pair');
        const agt1 = await seedAgentOnDevice(target, devId, 'auto_1', 'autonomous_observe');
        const agt2 = await seedAgentOnDevice(target, devId, 'auto_2', 'autonomous_observe');

        const conv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: {
            kind: 'group',
            title: 'Two Auto Agents',
            autonomous_agent_ids: [agt1, agt2],
          },
        });
        assertEqual(conv.status, 201, 'Conv create failed');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_lg_auto_pair' });

        // Trigger genuine human message via WS im.send; agt1 and agt2 each emit once (is_autonomous_output=true)
        // and neither autonomous output re-triggers the peer agent.
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'Summarize sprint risks',
        });

        for (let i = 0; i < 2; i++) {
          const ev = await ws.waitFrame(
            (m) =>
              m.envelope?.op === 'im.event' &&
              m.envelope?.data.conversation_id === conv.body.id &&
              (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
          );
          const msgObj = ev.envelope?.data.message as { payload_json?: Record<string, unknown> };
          assertEqual(msgObj.payload_json?.is_autonomous_output, true, 'Autonomous report tagged is_autonomous_output=true');
        }
        await ws.expectNoFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.sender_kind === 'agent',
          150,
        );

        const msgs = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${conv.body.id}/messages`,
        );
        assertEqual(msgs.body.items.length, 3, 'is_autonomous_output=true must not trigger cascading peer wakeups');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T1-005',
      featureId: 18,
      tier: 1,
      name: 'New human message or explicit @agent mention permits fresh agent response after suppression',
      tags: ['loopguard', 'cooldown_reset'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-reset_bot');
        const agtId = await seedAgentOnDevice(target, devId, 'reset_bot', 'autonomous_observe');
        const conv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Reset Room', autonomous_agent_ids: [agtId] },
        });
        assertEqual(conv.status, 201, 'Conv create failed');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_lg_reset' });

        // 1. Human post triggers autonomous report (which does not self-loop)
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'Initial status check',
        });
        await ws.waitFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
        );
        await ws.expectNoFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.sender_kind === 'agent',
          120,
        );

        // 2. Second human message via WS resets cooldown & triggers fresh agent_report
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'Human follow-up question',
        });
        await ws.waitFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
        );

        const msgs = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${conv.body.id}/messages`,
        );
        assertEqual(msgs.body.items.length, 4, 'Human follow-up triggered fresh autonomous report (2 human + 2 autonomous)');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T2-001',
      featureId: 18,
      tier: 2,
      name: 'Self-delegation cycle Agent A -> Agent A intercepted by LoopGuard',
      tags: ['loopguard', 'cycle', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-self_cyc');
        const agtA = await seedAgentOnDevice(target, devId, 'self_cyc_a');

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: devId, deviceRole: 'worker' });

        await sendImMessage(ctx, target, {
          body: '@self_cyc_a root',
          mentions: [{ kind: 'agent', id: agtA }],
        });
        const e1 = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        const eSelf = await sendImMessage(ctx, target, {
          body: '@self_cyc_a self loop',
          mentions: [{ kind: 'agent', id: agtA }],
          payloadJson: { parent_execution_id: e1 },
          expectError: true,
        });
        assertEqual(eSelf.errorCode, 'loop_guard_cycle_detected', 'Self-cycle rejected with loop_guard_cycle_detected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T2-002',
      featureId: 18,
      tier: 2,
      name: '2-hop cycle Agent A -> Agent B -> Agent A intercepted by LoopGuard',
      tags: ['loopguard', 'cycle', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-cyc2');
        const agtA = await seedAgentOnDevice(target, devId, 'cyc2_a');
        const agtB = await seedAgentOnDevice(target, devId, 'cyc2_b');
        await setTrustedPeers(target, agtA, [agtB]);
        await setTrustedPeers(target, agtB, [agtA]);

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: devId, deviceRole: 'worker' });

        await sendImMessage(ctx, target, {
          body: '@cyc2_a A',
          mentions: [{ kind: 'agent', id: agtA }],
        });
        const eA = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        await sendImMessage(ctx, target, {
          body: '@cyc2_b B',
          mentions: [{ kind: 'agent', id: agtB }],
          payloadJson: { parent_execution_id: eA },
        });
        const eB = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        const eLoop = await sendImMessage(ctx, target, {
          body: '@cyc2_a B -> A cycle',
          mentions: [{ kind: 'agent', id: agtA }],
          payloadJson: { parent_execution_id: eB },
          expectError: true,
        });
        assertEqual(eLoop.errorCode, 'loop_guard_cycle_detected', '2-hop cycle rejected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T2-003',
      featureId: 18,
      tier: 2,
      name: '3-hop cycle Agent A -> Agent B -> Agent C -> Agent A intercepted by LoopGuard',
      tags: ['loopguard', 'cycle', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-cyc3');
        const agtA = await seedAgentOnDevice(target, devId, 'cyc3_a');
        const agtB = await seedAgentOnDevice(target, devId, 'cyc3_b');
        const agtC = await seedAgentOnDevice(target, devId, 'cyc3_c');
        await setTrustedPeers(target, agtA, [agtB]);
        await setTrustedPeers(target, agtB, [agtC]);
        await setTrustedPeers(target, agtC, [agtA]);

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: devId, deviceRole: 'worker' });

        await sendImMessage(ctx, target, {
          body: '@cyc3_a A',
          mentions: [{ kind: 'agent', id: agtA }],
        });
        const eA = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        await sendImMessage(ctx, target, {
          body: '@cyc3_b B',
          mentions: [{ kind: 'agent', id: agtB }],
          payloadJson: { parent_execution_id: eA },
        });
        const eB = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        await sendImMessage(ctx, target, {
          body: '@cyc3_c C',
          mentions: [{ kind: 'agent', id: agtC }],
          payloadJson: { parent_execution_id: eB },
        });
        const eC = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        const eLoop = await sendImMessage(ctx, target, {
          body: '@cyc3_a C -> A cycle',
          mentions: [{ kind: 'agent', id: agtA }],
          payloadJson: { parent_execution_id: eC },
          expectError: true,
        });
        assertEqual(eLoop.errorCode, 'loop_guard_cycle_detected', '3-hop cycle rejected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T2-004',
      featureId: 18,
      tier: 2,
      name: 'Human message wakes autonomous agents exactly once without cascading agent-to-agent storm',
      tags: ['loopguard', 'storm', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devId = await seedWorkerDevice(target, 'Dev-storm');
        const a1 = await seedAgentOnDevice(target, devId, 'storm_1', 'autonomous_observe');
        const a2 = await seedAgentOnDevice(target, devId, 'storm_2', 'autonomous_observe');

        const conv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'No Storm Room', autonomous_agent_ids: [a1, a2] },
        });
        assertEqual(conv.status, 201, 'Conv creation failed');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_lg_storm' });
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'Human prompt',
        });

        for (let i = 0; i < 2; i++) {
          await ws.waitFrame(
            (m) =>
              m.envelope?.op === 'im.event' &&
              m.envelope?.data.conversation_id === conv.body.id &&
              (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
          );
        }
        await ws.expectNoFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.sender_kind === 'agent',
          150,
        );

        const msgs = await target.ownerClient.request<{ items: Array<{ sender_kind: string }> }>(
          'GET',
          `/api/v1/conversations/${conv.body.id}/messages`,
        );
        // 1 human + 2 autonomous reports (one from a1, one from a2) = 3, NOT infinite loop
        assertEqual(msgs.body.items.length, 3, 'Bounded 1 human + 2 single-shot agent reports');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F18-T2-005',
      featureId: 18,
      tier: 2,
      name: 'Exceeding max delegation depth (>5) rejected by LoopGuard (loop_guard_max_depth)',
      tags: ['loopguard', 'depth', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { maxWorkerDevices: 10 });
        const devId = await seedWorkerDevice(target, 'DeepWorker');
        const agentIds: string[] = [];
        for (let i = 0; i < 7; i++) {
          agentIds.push(await seedAgentOnDevice(target, devId, `deep_${i}`));
        }
        for (let i = 0; i < 6; i++) {
          await setTrustedPeers(target, agentIds[i]!, [agentIds[i + 1]!]);
        }

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: devId, deviceRole: 'worker' });

        let parentExecId: string | null = null;
        for (let depth = 0; depth <= 5; depth++) {
          await sendImMessage(ctx, target, {
            body: `@deep_${depth} depth ${depth}`,
            mentions: [{ kind: 'agent', id: agentIds[depth]! }],
            ...(parentExecId ? { payloadJson: { parent_execution_id: parentExecId } } : {}),
          });
          const assign = await workerWs.waitOp('exec.task_assign');
          parentExecId = String(assign.envelope?.data.execution_id);
        }

        const rTooDeep = await sendImMessage(ctx, target, {
          body: '@deep_6 depth 6 too deep',
          mentions: [{ kind: 'agent', id: agentIds[6]! }],
          payloadJson: { parent_execution_id: parentExecId },
          expectError: true,
        });
        assertEqual(rTooDeep.errorCode, 'loop_guard_max_depth', 'Depth > 5 rejected with loop_guard_max_depth');
      },
    }),
  );
}
