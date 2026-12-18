import { assertProblemDetails } from '../../src/helpers/http.ts';
import { ChannelId, FrameFlags } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  genClientId,
  M2WsClient,
  type M2Target,
  resolveM2Target,
  sendImMessage,
} from './_helpers.ts';

async function createAgent(
  target: M2Target,
  tag: string,
  replyMode: 'mention_only' | 'autonomous_observe' = 'mention_only',
): Promise<{ deviceId: string; agentId: string }> {
  const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
    body: { display_name: `C2T-${tag}`, os_platform: 'windows' },
  });
  assertEqual(dev.status, 201, 'Device failed');
  const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
    body: {
      worker_device_id: dev.body.id,
      core_agent_slug: `c2t_${tag}`,
      handle: `c2t_${tag}`,
      display_name: `Agent ${tag}`,
      default_reply_mode: replyMode,
    },
  });
  assertEqual(agt.status, 201, 'Agent failed');
  return { deviceId: dev.body.id, agentId: agt.body.id };
}

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T1-001',
      featureId: 22,
      tier: 1,
      name: 'Path 1 (@Agent direct mention) in im.send creates exc_* and dispatches to worker WS',
      tags: ['chat_to_task', 'mention', 'exec'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await createAgent(target, 'p1');

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        const userWs = await M2WsClient.connect(ctx, target.wsUrl);
        await userWs.hello({ token: target.ownerToken, deviceId: 'dev_u_p1' });

        const reqId = userWs.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: '@c2t_p1 please fix the flaky unit test',
            mentions: [{ kind: 'agent', id: agentId }],
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await userWs.waitAck(reqId);
        const msgId = String(ack.envelope?.data.message_id);

        const assign = await workerWs.waitOp('exec.task_assign');
        assertEqual(assign.envelope?.data.agent_id, agentId, 'Dispatched to mentioned agent');
        assertEqual(assign.envelope?.data.trigger_message_id, msgId, 'Anchored to triggering msg_*');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T1-002',
      featureId: 22,
      tier: 1,
      name: 'Path 2 (Message-to-Task) links wrk_* to source_message_ids and posts work_card in thread',
      tags: ['chat_to_task', 'work_card', 'thread'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;
        const msg = await sendImMessage(ctx, target, {
          conversationId: convId,
          body: 'Need dark mode contrast audit',
        });

        const wrk = await target.ownerClient.request<{
          id: string;
          source_conversation_id: string;
          source_message_ids: string[];
        }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Dark mode contrast audit',
            source_conversation_id: convId,
            source_message_ids: [msg.messageId],
          },
        });
        assertEqual(wrk.status, 201, `Create message-to-task failed: ${wrk.rawText}`);
        assertEqual(wrk.body.source_conversation_id, convId, 'source_conversation_id saved');
        assertEqual(wrk.body.source_message_ids[0], msg.messageId, 'source_message_ids saved');

        const thread = await target.ownerClient.request<{
          replies: Array<{ kind: string; payload_json: Record<string, unknown> }>;
          linked_work_items: Array<{ id: string }>;
        }>('GET', `/api/v1/conversations/${convId}/threads/${msg.messageId}`);
        assertEqual(thread.status, 200, 'Thread query failed');
        assert(thread.body.linked_work_items.some((w) => w.id === wrk.body.id), 'Work item linked in thread');
        assert(thread.body.replies.some((r) => r.kind === 'work_card'), 'work_card posted back to thread');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T1-003',
      featureId: 22,
      tier: 1,
      name: 'Path 2 with assignee_kind=agent auto-dispatches exec.task_assign to worker device',
      tags: ['chat_to_task', 'exec', 'agent'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, agentId } = await createAgent(target, 'p2_auto');
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId, deviceRole: 'worker' });

        const msg = await sendImMessage(ctx, target, {
          conversationId: target.generalConversationId,
          body: 'Generate changelog',
        });

        const wrk = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Generate changelog',
            source_conversation_id: target.generalConversationId,
            source_message_ids: [msg.messageId],
            assignee_kind: 'agent',
            assignee_id: agentId,
          },
        });
        assertEqual(wrk.status, 201, 'Work item created');
        const assign = await workerWs.waitOp('exec.task_assign');
        assertEqual(assign.envelope?.data.work_item_id, wrk.body.id, 'exec.task_assign linked to work item');
        assertEqual(assign.envelope?.data.trigger_message_id, msg.messageId, 'Linked to source message');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T1-004',
      featureId: 22,
      tier: 1,
      name: 'Path 3 (autonomous_observe) emits non-intrusive agent_report summary card (is_autonomous_output=true)',
      tags: ['chat_to_task', 'autonomous_observe'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { agentId } = await createAgent(target, 'p3_obs', 'autonomous_observe');
        const conv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Observe Channel', autonomous_agent_ids: [agentId] },
        });
        assertEqual(conv.status, 201, 'Conv creation failed');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_f22_obs' });
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'Customer reported timeout on /checkout endpoint',
        });
        await ws.waitFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
        );

        const msgs = await target.ownerClient.request<{
          items: Array<{ kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${conv.body.id}/messages`);
        assertEqual(msgs.body.items.length, 2, 'Autonomous summary card emitted');
        assertEqual(msgs.body.items[1]!.kind, 'agent_report', 'Summary card kind=agent_report');
        assertEqual(msgs.body.items[1]!.payload_json.is_autonomous_output, true, 'is_autonomous_output=true');
        assert(typeof msgs.body.items[1]!.payload_json.suggested_task_title === 'string', 'Suggests task conversion');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T1-005',
      featureId: 22,
      tier: 1,
      name: 'Toggling default_reply_mode to mention_only or removing from autonomous_agent_ids stops summary cards',
      tags: ['chat_to_task', 'autonomous_observe', 'toggle'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { agentId } = await createAgent(target, 'p3_tog', 'autonomous_observe');
        const conv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Toggle Room', autonomous_agent_ids: [agentId] },
        });

        // First human message triggers autonomous card
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_f22_tog' });
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'Before toggle off',
        });
        await ws.waitFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
        );
        let msgs = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${conv.body.id}/messages`,
        );
        assertEqual(msgs.body.items.length, 2, '1 human + 1 autonomous report');

        // Toggle off via agent card reply mode
        await target.ownerClient.request('PATCH', `/api/v1/agents/${agentId}/card`, {
          body: { default_reply_mode: 'mention_only' },
        });
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv.body.id,
          body: 'After toggle off',
        });
        await ws.expectNoFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv.body.id &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
          100,
        );
        msgs = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${conv.body.id}/messages`,
        );
        assertEqual(msgs.body.items.length, 3, 'No autonomous card emitted after toggle off');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T2-001',
      featureId: 22,
      tier: 2,
      name: 'Message-to-task referencing non-existent source_conversation_id or mismatched message rejected',
      tags: ['chat_to_task', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const rMissingConv = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: {
            title: 'Bad source conv',
            source_conversation_id: 'cnv_does_not_exist',
            source_message_ids: ['msg_1'],
          },
        });
        assertProblemDetails(rMissingConv.status, rMissingConv.body, 404, 'conversation_not_found');

        const conv2 = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Conv 2' },
        });
        const msgGen = await sendImMessage(ctx, target, {
          conversationId: target.generalConversationId,
          body: 'In general',
        });
        const rMismatch = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: {
            title: 'Cross-conv msg',
            source_conversation_id: conv2.body.id,
            source_message_ids: [msgGen.messageId],
          },
        });
        assertProblemDetails(rMismatch.status, rMismatch.body, 400, 'validation_error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T2-002',
      featureId: 22,
      tier: 2,
      name: 'Unauthorized user or guest @Agent mention blocked by deterministic permissions',
      tags: ['chat_to_task', 'permissions', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f22_guest', 'guest');
        const { agentId } = await createAgent(target, 'p1_sec');

        await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [target.generalConversationId], work_item_ids: [], milestone_ids: [] },
        });

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: guest.token, deviceId: 'dev_guest_mention' });
        const reqId = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: '@c2t_p1_sec run command',
            mentions: [{ kind: 'agent', id: agentId }],
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Guest @Agent mention must fail');
        assertEqual(ack.envelope?.data.code, 'forbidden', 'Code must be forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T2-003',
      featureId: 22,
      tier: 2,
      name: 'mention_only agent ignores unmentioned conversation chatter (0 autonomous outputs)',
      tags: ['chat_to_task', 'mention_only', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { agentId } = await createAgent(target, 'p3_silent', 'mention_only');
        const conv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Mention Only Room', autonomous_agent_ids: [agentId] },
        });

        await sendImMessage(ctx, target, {
          conversationId: conv.body.id,
          body: 'Casual team chat',
        });

        const msgs = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${conv.body.id}/messages`,
        );
        assertEqual(msgs.body.items.length, 1, 'mention_only agent must stay silent');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T2-004',
      featureId: 22,
      tier: 2,
      name: 'Assigning work item to disabled or non-existent agent rejected (409/404 RFC 9457)',
      tags: ['chat_to_task', 'agent', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { agentId } = await createAgent(target, 'p2_dis');
        await target.ownerClient.request('PATCH', `/api/v1/agents/${agentId}/card`, {
          body: { state: 'disabled' },
        });

        const rDis = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Disabled assignee', assignee_kind: 'agent', assignee_id: agentId },
        });
        assertProblemDetails(rDis.status, rDis.body, 409, 'agent_disabled');

        const rMissing = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Missing assignee', assignee_kind: 'agent', assignee_id: 'agt_missing_999' },
        });
        assertProblemDetails(rMissing.status, rMissing.body, 404, 'agent_not_found');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F22-T2-005',
      featureId: 22,
      tier: 2,
      name: 'Guest cannot convert whitelisted conversation messages into work items (403 forbidden)',
      tags: ['chat_to_task', 'guest', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f22_g_c2t', 'guest');
        const msg = await sendImMessage(ctx, target, {
          conversationId: target.generalConversationId,
          body: 'Source msg',
        });
        await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [target.generalConversationId], work_item_ids: [], milestone_ids: [] },
        });

        const res = await guest.client.request('POST', '/api/v1/work/items', {
          body: {
            title: 'Guest conversion attempt',
            source_conversation_id: target.generalConversationId,
            source_message_ids: [msg.messageId],
          },
        });
        assertProblemDetails(res.status, res.body, 403, 'forbidden');
      },
    }),
  );
}
