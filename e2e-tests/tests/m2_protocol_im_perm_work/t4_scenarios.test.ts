import { sha256Hex } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { ChannelId, FrameFlags } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  genClientId,
  M2WsClient,
  resolveM2Target,
  sendImMessage,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // 6 Tier 4 Real-World Scenarios matching TEST_INFRA.md §5
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T4-001',
      featureId: 4,
      tier: 4,
      name: 'Multi-Device Gap-Free Reconnect & Dedup (#4, #5)',
      tags: ['t4', 'scenario', 'reconnect', 'dedup'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;

        const devA = await M2WsClient.connect(ctx, target.wsUrl);
        const devB = await M2WsClient.connect(ctx, target.wsUrl);
        await devA.hello({ token: target.ownerToken, deviceId: 'dev_t4_A' });
        await devB.hello({ token: target.ownerToken, deviceId: 'dev_t4_B' });

        const dupClientMsgId = genClientId('cmsg_');
        let seq3MsgId = '';
        for (let i = 1; i <= 3; i++) {
          const cid = i === 3 ? dupClientMsgId : genClientId('cmsg_');
          const r = devA.sendJson(
            ChannelId.IM,
            'im.send',
            { client_msg_id: cid, conversation_id: convId, kind: 'text', body: `batch1-${i}` },
            { flags: FrameFlags.EXPECT_ACK },
          );
          const ack = await devA.waitAck(r);
          if (i === 3) seq3MsgId = String(ack.envelope?.data.message_id);
          await devB.waitOp('im.event');
        }

        // Device B goes offline while Device A sends seq 4..6
        devB.close();
        for (let i = 4; i <= 6; i++) {
          const r = devA.sendJson(
            ChannelId.IM,
            'im.send',
            { client_msg_id: genClientId('cmsg_'), conversation_id: convId, kind: 'text', body: `batch2-${i}` },
            { flags: FrameFlags.EXPECT_ACK },
          );
          await devA.waitAck(r);
        }

        // Device B reconnects with after_seq=3 + exec_cursor=0
        const devB2 = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await devB2.hello({
          token: target.ownerToken,
          deviceId: 'dev_t4_B',
          subscriptions: [{ conversation_id: convId, after_seq: 3 }],
          execCursor: 0,
        });
        const gaps = payload.gaps as Array<{ has_gap: boolean; server_last_seq: number }>;
        assertEqual(gaps[0]!.has_gap, true, 'Gap detected from seq 3 -> 6');
        assertEqual(gaps[0]!.server_last_seq, 6, 'server_last_seq=6');

        const replayed: number[] = [];
        for (let i = 0; i < 3; i++) {
          replayed.push(Number((await devB2.waitOp('im.event')).envelope?.data.seq));
        }
        assertEqual(replayed.join(','), '4,5,6', 'Exact gap 4,5,6 replayed without loss');

        // Replay duplicate client_msg_id from Device B
        const dupReq = devB2.sendJson(
          ChannelId.IM,
          'im.send',
          { client_msg_id: dupClientMsgId, conversation_id: convId, kind: 'text', body: 'batch1-3' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const dupAck = await devB2.waitAck(dupReq);
        assertEqual(dupAck.envelope?.data.deduplicated, true, 'Duplicate client_msg_id deduplicated');
        assertEqual(dupAck.envelope?.data.message_id, seq3MsgId, 'Original msg_id returned');

        // Read receipt synced back to Device A
        await devB2.waitAck(
          devB2.sendJson(
            ChannelId.IM,
            'im.read_ack',
            { conversation_id: convId, read_seq: 6 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        const synced = await devA.waitOp('im.read_ack');
        assertEqual(synced.envelope?.data.read_seq, 6, 'Device A received synced read_seq=6');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T4-002',
      featureId: 6,
      tier: 4,
      name: 'Chat-to-Task -> A2A Lease -> Approval Gate -> Completion (#6, #21, #22)',
      tags: ['t4', 'scenario', 'exec', 'work', 'approval'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'T4Worker', os_platform: 'windows' },
        })).body.id;
        const agt = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: { worker_device_id: dev, core_agent_slug: 'coder', handle: 't4_coder', display_name: 'T4 Coder' },
        })).body.id;

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_t4_o2' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev, deviceRole: 'worker' });

        // 1. Chat message -> Work Item with start_at/due_at
        const rootMsg = (await sendImMessage(ctx, target, {
          ws: ownerWs,
          conversationId: target.generalConversationId,
          body: 'Patch auth token TTL',
        })).messageId;

        const now = Date.now();
        const wrk = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Patch auth token TTL',
            start_at: now,
            due_at: now + 86_400_000,
            source_conversation_id: target.generalConversationId,
            source_message_ids: [rootMsg],
            assignee_kind: 'agent',
            assignee_id: agt,
          },
        })).body.id;

        // 2. Worker receives 45s lease, renews at 15s step, streams delta
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);
        assertEqual(assign.envelope?.data.expires_in_sec, 45, '45s initial lease');

        await ownerWs.waitAck(
          ownerWs.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        await workerWs.waitAck(
          workerWs.sendJson(
            ChannelId.EXEC,
            'exec.lease_renew',
            {
              execution_id: execId,
              lease_id: assign.envelope?.data.lease_id,
              lease_token: assign.envelope?.data.lease_token,
              phase: 'executing',
              progress_pct: 40,
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
          execution_id: execId,
          seq: 1,
          kind: 'answer.delta',
          delta: 'Editing auth/ttl.go...',
          progress_pct: 40,
          occurred_at: Date.now(),
        });
        await ownerWs.waitOp('stream.delta');

        // 3. Approval gate -> human approves -> completion
        const aprAck = await workerWs.waitAck(
          workerWs.sendJson(
            ChannelId.EXEC,
            'exec.approval_requested',
            {
              execution_id: execId,
              channel_id: target.channelId,
              conversation_id: target.generalConversationId,
              work_item_id: wrk,
              core_permission_req_id: 'perm_t4_write',
              tool_name: 'fs.write',
              params_summary: { path: 'auth/ttl.go' },
              risk_level: 'high',
              eligible_approver_ids: [target.ownerUserId],
              created_at: Date.now(),
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        await ownerWs.waitAck(
          ownerWs.sendJson(
            ChannelId.EXEC,
            'exec.approval_decided',
            {
              approval_id: aprAck.envelope?.data.approval_id,
              execution_id: execId,
              core_permission_req_id: 'perm_t4_write',
              decision: 'approved',
              scope: 'once',
              idempotency_key: genClientId('idemp_'),
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        await workerWs.waitOp('exec.approval_decided');

        await workerWs.waitAck(
          workerWs.sendJson(
            ChannelId.EXEC,
            'exec.task_finished',
            {
              execution_id: execId,
              channel_id: target.channelId,
              work_item_id: wrk,
              conversation_id: target.generalConversationId,
              status: 'completed',
              result_summary_md: 'Updated TTL to 300s and verified tests',
              artifacts: [{ kind: 'diff', title: 'auth/ttl.go', path: 'auth/ttl.go' }],
              finished_at: Date.now(),
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        const thread = await target.ownerClient.request<{
          replies: Array<{ kind: string }>;
          linked_work_items: Array<{ id: string; status: string; progress_pct: number }>;
        }>('GET', `/api/v1/conversations/${target.generalConversationId}/threads/${rootMsg}`);
        assert(thread.body.replies.some((r) => r.kind === 'work_card'), 'work_card in thread');
        assert(thread.body.replies.some((r) => r.kind === 'approval_card'), 'approval_card in thread');
        assert(thread.body.replies.some((r) => r.kind === 'agent_report'), 'agent_report in thread');
        assertEqual(thread.body.linked_work_items[0]!.status, 'in_review', 'Work item completed to in_review');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T4-003',
      featureId: 18,
      tier: 4,
      name: 'Multi-Agent LoopGuard & Anti-Cycle Protection (#18, #20)',
      tags: ['t4', 'scenario', 'loopguard', 'agents'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'T4LoopDev', os_platform: 'windows' },
        })).body.id;
        const agtA = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev,
            core_agent_slug: 'coder',
            handle: 't4_coder_lg',
            display_name: 'Coder',
            default_reply_mode: 'autonomous_observe',
          },
        })).body.id;
        const agtB = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev,
            core_agent_slug: 'reviewer',
            handle: 't4_reviewer_lg',
            display_name: 'Reviewer',
            default_reply_mode: 'autonomous_observe',
          },
        })).body.id;

        await target.ownerClient.request('PATCH', `/api/v1/agents/${agtA}/card`, {
          body: { trusted_peer_ids: [agtB] },
        });
        await target.ownerClient.request('PATCH', `/api/v1/agents/${agtB}/card`, {
          body: { trusted_peer_ids: [agtA] },
        });

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_t4_lg_o' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev, deviceRole: 'worker' });

        await sendImMessage(ctx, target, {
          ws: ownerWs,
          body: '@t4_coder_lg Implement PR',
          mentions: [{ kind: 'agent', id: agtA }],
        });
        const eA = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        await sendImMessage(ctx, target, {
          ws: ownerWs,
          body: '@t4_reviewer_lg Review PR',
          mentions: [{ kind: 'agent', id: agtB }],
          payloadJson: { parent_execution_id: eA },
        });
        const eB = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);
        assert(eB.startsWith('exc_'), 'A -> B succeeds');

        const eCycle = await sendImMessage(ctx, target, {
          ws: ownerWs,
          body: '@t4_coder_lg Fix back to A',
          mentions: [{ kind: 'agent', id: agtA }],
          payloadJson: { parent_execution_id: eB },
          expectError: true,
        });
        assertEqual(eCycle.errorCode, 'loop_guard_cycle_detected', 'LoopGuard blocks A->B->A cycle');

        const conv = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'T4 Autonomous', autonomous_agent_ids: [agtA, agtB] },
        })).body.id;
        await sendImMessage(ctx, target, {
          ws: ownerWs,
          conversationId: conv,
          body: 'Check status',
        });
        for (let i = 0; i < 2; i++) {
          await ownerWs.waitFrame(
            (m) =>
              m.envelope?.op === 'im.event' &&
              m.envelope?.data.conversation_id === conv &&
              (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
          );
        }
        await ownerWs.expectNoFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.sender_kind === 'agent',
          120,
        );
        const msgs = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${conv}/messages`,
        );
        assertEqual(msgs.body.items.length, 3, 'Human msg -> single autonomous pass without infinite loop');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T4-004',
      featureId: 19,
      tier: 4,
      name: 'Zero-Visibility Guest Collaboration (#19)',
      tags: ['t4', 'scenario', 'guest', 'zero_vis'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_t4_contractor', 'guest');

        const engConv = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'engineering' },
        })).body.id;
        const secConv = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'security', visibility: 'private' },
        })).body.id;
        const portalConv = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'client-portal' },
        })).body.id;

        await sendImMessage(ctx, target, {
          conversationId: engConv,
          body: 'Internal engineering roadmap',
        });
        const internalAtt = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'keys.txt',
            mime_type: 'text/plain',
            scope_kind: 'conversation',
            scope_id: secConv,
            content_b64: Buffer.from('secret-keys').toString('base64'),
          },
        })).body.id;

        const sharedWork = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'External UI deliverables' },
        })).body.id;
        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Internal security audit' },
        });

        // Initially guest sees 0 conversations & 0 work items
        assertEqual((await guest.client.request<{ items: unknown[] }>('GET', '/api/v1/conversations')).body.items.length, 0, '0 initial convs');
        assertEqual((await guest.client.request<{ items: unknown[] }>('GET', '/api/v1/work/views/query')).body.items.length, 0, '0 initial work');

        // Admin grants whitelist to client-portal + sharedWork
        await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [portalConv], work_item_ids: [sharedWork], milestone_ids: [] },
        });

        const gPost = await sendImMessage(ctx, target, {
          conversationId: portalConv,
          body: 'Deliverable uploaded',
          token: guest.token,
          deviceId: 'dev_t4_guest',
        });
        assert(gPost.ok, 'Guest can chat in #client-portal');

        const gWork = await guest.client.request<{ items: Array<{ id: string }> }>('GET', '/api/v1/work/views/query');
        assertEqual(gWork.body.items.length, 1, 'Guest sees only sharedWork');
        assertEqual(gWork.body.items[0]!.id, sharedWork, 'Matches sharedWork');

        const gSearch = await guest.client.request<{ messages?: unknown[] }>('GET', '/api/v1/search', {
          query: { q: 'roadmap', scope: 'messages' },
        });
        assertEqual(gSearch.body.messages?.length ?? 0, 0, 'Zero leakage in search');

        assertEqual((await guest.client.request('GET', `/api/v1/conversations/${engConv}/messages`)).status, 403, '#engineering blocked');
        assertEqual((await guest.client.request('GET', `/api/v1/conversations/${secConv}/messages`)).status, 403, '#security blocked');
        assertEqual((await guest.client.request('GET', `/api/v1/attachments/${internalAtt}`)).status, 403, 'Internal attachment blocked');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T4-005',
      featureId: 16,
      tier: 4,
      name: 'Thread Discussion, FTS5/GIN Search & SelfHost Attachment (#16, #17)',
      tags: ['t4', 'scenario', 'thread', 'search', 'attachments'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { hostMode: 'selfhost' });
        const convId = target.generalConversationId;
        const binData = Buffer.from('BinaryArchitectureDiagram-v2', 'utf8');
        const expectedSha = sha256Hex(binData);

        const att1 = await target.ownerClient.request<{ id: string; sha256_hex: string }>(
          'POST',
          '/api/v1/attachments/upload',
          {
            body: {
              file_name: 'arch_diagram_v2.bin',
              mime_type: 'application/octet-stream',
              scope_kind: 'conversation',
              scope_id: convId,
              content_b64: binData.toString('base64'),
            },
          },
        );
        assertEqual(att1.status, 201, 'Upload 1 failed');
        assertEqual(att1.body.sha256_hex, expectedSha, 'SHA-256 verified');

        // Re-upload deduplicated
        const att2 = await target.ownerClient.request<{ id: string; sha256_hex: string }>(
          'POST',
          '/api/v1/attachments/upload',
          {
            body: {
              file_name: 'arch_diagram_v2_copy.bin',
              mime_type: 'application/octet-stream',
              scope_kind: 'conversation',
              scope_id: convId,
              content_b64: binData.toString('base64'),
            },
          },
        );
        assertEqual(att2.status, 201, 'Deduplicated upload succeeded');
        if (target.mock) {
          assertEqual(target.mock.getBlobCount(), 1, 'Storage deduplicated to 1 physical blob');
        }

        const root = (await sendImMessage(ctx, target, {
          conversationId: convId,
          kind: 'file',
          body: 'See attached arch_diagram_v2 for shard layout',
          payloadJson: { attachment_id: att1.body.id },
          attachments: [att1.body.id],
        })).messageId;

        for (let i = 1; i <= 3; i++) {
          await sendImMessage(ctx, target, {
            conversationId: convId,
            body: `Shard feedback point ${i}: partitioning verified`,
            threadRootId: root,
            replyToId: root,
          });
        }

        const wrk = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Implement shard layout v2',
            source_conversation_id: convId,
            source_message_ids: [root],
          },
        })).body.id;

        const thread = await target.ownerClient.request<{
          root_message: { id: string };
          replies: unknown[];
          linked_work_items: Array<{ id: string }>;
        }>('GET', `/api/v1/conversations/${convId}/threads/${root}`);
        assertEqual(thread.body.root_message.id, root, 'Thread root matches');
        assert(thread.body.replies.length >= 4, '3 thread replies + linked work_card');
        assert(thread.body.linked_work_items.some((w) => w.id === wrk), 'Work item linked in thread');

        const sMsg = await target.ownerClient.request<{ messages?: Array<{ body_text: string }> }>('GET', '/api/v1/search', {
          query: { q: 'partitioning', scope: 'messages' },
        });
        assertEqual(sMsg.body.messages?.length, 3, 'FTS locates all 3 thread replies');
        const sWork = await target.ownerClient.request<{ work_items?: Array<{ id: string }> }>('GET', '/api/v1/search', {
          query: { q: 'shard', scope: 'work' },
        });
        assertEqual(sWork.body.work_items?.[0]?.id, wrk, 'Work search locates task');
        const sFiles = await target.ownerClient.request<{ files?: Array<{ id: string }> }>('GET', '/api/v1/search', {
          query: { q: 'arch_diagram_v2', scope: 'files' },
        });
        assert((sFiles.body.files?.length ?? 0) >= 1, 'Files search locates attachment');

        const dl = await target.ownerClient.request<string>('GET', `/api/v1/attachments/${att1.body.id}`);
        assertEqual(dl.rawText, binData.toString('utf8'), 'Downloaded content identical');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T4-006',
      featureId: 21,
      tier: 4,
      name: 'Gantt Milestone Dependencies & Critical Path Edit (#21)',
      tags: ['t4', 'scenario', 'work', 'gantt', 'dag'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_t4_gantt' });

        const day = 86_400_000;
        const base = Date.now();
        const mls = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/milestones', {
          body: { title: 'GA Launch', target_date: base + 14 * day },
        })).body.id;

        const t1 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'T1 Schema', milestone_id: mls, start_at: base, due_at: base + 2 * day, board_order: 100 },
        })).body.id;
        const t2 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'T2 Server', milestone_id: mls, start_at: base + 2 * day, due_at: base + 5 * day, board_order: 200 },
        })).body.id;
        const t3 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'T3 UI', milestone_id: mls, start_at: base + 3 * day, due_at: base + 7 * day, board_order: 300 },
        })).body.id;

        assertEqual((await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: t1, successor_id: t2, relation_type: 'finish_to_start' },
        })).status, 201, 'T1 -> T2 (FS)');
        assertEqual((await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: t2, successor_id: t3, relation_type: 'start_to_start' },
        })).status, 201, 'T2 -> T3 (SS)');

        // Cycle T3 -> T1 must be rejected
        const cyc = await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: t3, successor_id: t1, relation_type: 'finish_to_start' },
        });
        assertProblemDetails(cyc.status, cyc.body, 409, 'dependency_cycle_detected');

        // Reschedule T2 & update Kanban status + board_order
        const newStart = base + 3 * day;
        const newDue = base + 6 * day;
        const patch = await target.ownerClient.request('PATCH', `/api/v1/work/items/${t2}`, {
          body: { status: 'in_progress', board_order: 150, start_at: newStart, due_at: newDue, progress_pct: 35 },
        });
        assertEqual(patch.status, 200, 'Reschedule T2 succeeded');

        const ev = await ws.waitFrame(
          (m) => m.envelope?.op === 'exec.work_updated' && m.envelope?.data.change_kind === 'item.updated' && m.envelope?.data.work_item_id === t2,
        );
        assertEqual((ev.envelope?.data.work_item as Record<string, unknown>).start_at, newStart, 'WS broadcast updated start_at');

        const query = await target.ownerClient.request<{
          items: Array<{ id: string; status: string; board_order: number; start_at: number; due_at: number }>;
          milestones: Array<{ id: string }>;
          dependencies: Array<{ predecessor_id: string; successor_id: string }>;
        }>('GET', '/api/v1/work/views/query', { query: { milestone_id: mls } });
        assertEqual(query.body.items.length, 3, 'All 3 items in unified query');
        assertEqual(query.body.milestones.length, 1, '1 milestone in unified query');
        assertEqual(query.body.dependencies.length, 2, '2 valid DAG dependencies');
        const qT2 = query.body.items.find((i) => i.id === t2)!;
        assertEqual(qT2.status, 'in_progress', 'Kanban status synced');
        assertEqual(qT2.board_order, 150, 'Kanban board_order synced');
        assertEqual(qT2.start_at, newStart, 'Gantt start_at synced');
        assertEqual(qT2.due_at, newDue, 'Gantt due_at synced');
      },
    }),
  );
}
