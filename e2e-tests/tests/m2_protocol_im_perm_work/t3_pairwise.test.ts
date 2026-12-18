import { sha256Hex } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import {
  ChannelId,
  encodeFrame,
  FrameFlags,
  FrameType,
} from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  encodeZstdJsonFrame,
  genClientId,
  M2WsClient,
  resolveM2Target,
  sendImMessage,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // 14 Pairwise Integration Tests covering Features #2..#8, #16..#22
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-001',
      featureId: 2,
      tier: 3,
      name: 'Pairwise #2+#3: Zstd-compressed binary frame + ctrl.hello auth + 3-worker quota downgrade',
      tags: ['pairwise', 'wire', 'ctrl_hello', 'zstd'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        for (let i = 1; i <= 3; i++) {
          await target.ownerClient.request('POST', '/api/v1/devices', {
            body: { display_name: `W${i}`, os_platform: 'windows' },
          });
        }
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const padding = 'z'.repeat(2200);
        const reqId = 301;
        const zstdHello = encodeZstdJsonFrame(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: target.ownerToken,
            client_kind: 'desktop_aot',
            device_id: `dev_4th_${padding.slice(0, 8)}`,
            device_role: 'worker',
            worker_capabilities: { os: 'windows', arch: 'amd64', core_available: true, labels: [padding], repos: [] },
            subscriptions: [],
            exec_cursor: 0,
          },
          { reqId, flags: FrameFlags.EXPECT_ACK },
        );
        ws.sendRaw(zstdHello);
        const ack = await ws.waitAck(reqId);
        assertEqual(ack.envelope?.op, 'ctrl.hello_ok', 'Zstd ctrl.hello accepted');
        assertEqual(ack.envelope?.data.effective_device_role, 'viewer', 'Downgraded to viewer');
        assertEqual(ack.envelope?.data.downgrade_reason, 'worker_quota_exceeded', 'Quota reason');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-002',
      featureId: 3,
      tier: 3,
      name: 'Pairwise #3+#4: ctrl.hello reconnect with after_seq + PING/PONG + monotonic im.event gap replay',
      tags: ['pairwise', 'ctrl_hello', 'reconnect'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        for (let i = 1; i <= 4; i++) {
          await sendImMessage(ctx, target, { body: `m${i}` });
        }

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_t3_002',
          subscriptions: [{ conversation_id: target.generalConversationId, after_seq: 1 }],
        });
        const gaps = payload.gaps as Array<{ has_gap: boolean; server_last_seq: number }>;
        assertEqual(gaps[0]!.has_gap, true, 'Gap reported');
        assertEqual(gaps[0]!.server_last_seq, 4, 'server_last_seq=4');

        const seqs: number[] = [];
        for (let i = 0; i < 3; i++) {
          seqs.push(Number((await ws.waitOp('im.event')).envelope?.data.seq));
        }
        assertEqual(seqs.join(','), '2,3,4', 'Ordered gap replay 2,3,4');

        ws.sendRaw(
          encodeFrame({
            channelId: ChannelId.CTRL,
            frameType: FrameType.PING,
            flags: FrameFlags.NONE,
            reqId: 88,
            payload: new Uint8Array([9, 8]),
          }),
        );
        const pong = await ws.waitFrame((m) => m.frame.frameType === FrameType.PONG && m.frame.reqId === 88);
        assertEqual(pong.frame.payload.byteLength, 2, 'PING/PONG works post-replay');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-003',
      featureId: 4,
      tier: 3,
      name: 'Pairwise #4+#5: Mid-stream drop + im.send retry with same client_msg_id deduplicates on reconnect',
      tags: ['pairwise', 'reconnect', 'im', 'dedup'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws1.hello({ token: target.ownerToken, deviceId: 'dev_t3_003' });

        const cmsgId = genClientId('cmsg_');
        const r1 = ws1.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: cmsgId,
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'flaky network send',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack1 = await ws1.waitAck(r1);
        ws1.close();

        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws2.hello({
          token: target.ownerToken,
          deviceId: 'dev_t3_003',
          subscriptions: [{ conversation_id: target.generalConversationId, after_seq: 0 }],
        });
        const replayed = await ws2.waitOp('im.event');
        assertEqual(replayed.envelope?.data.seq, 1, 'Missed event replayed');

        const r2 = ws2.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: cmsgId,
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'flaky network send',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack2 = await ws2.waitAck(r2);
        assertEqual(ack2.envelope?.data.message_id, ack1.envelope?.data.message_id, 'Deduplicated message_id');
        assertEqual(ack2.envelope?.data.deduplicated, true, 'deduplicated=true');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-004',
      featureId: 5,
      tier: 3,
      name: 'Pairwise #5+#16: WS im.send thread reply -> GET /threads/{rootMsgId} & GET /search FTS',
      tags: ['pairwise', 'im', 'threads', 'search'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_t3_004' });

        const rRoot = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'Root architecture review',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const rootId = String((await ws.waitAck(rRoot)).envelope?.data.message_id);

        const rReply = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            thread_root_id: rootId,
            reply_to_id: rootId,
            kind: 'text',
            body: 'Confirmed zero-reflection AOT parity',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await ws.waitAck(rReply);

        const thread = await target.ownerClient.request<{ root_message: { id: string }; replies: Array<{ body_text: string }> }>(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/threads/${rootId}`,
        );
        assertEqual(thread.status, 200, 'Thread loaded');
        assertEqual(thread.body.replies.length, 1, '1 thread reply');

        const search = await target.ownerClient.request<{ messages?: Array<{ body_text: string }> }>(
          'GET',
          '/api/v1/search',
          { query: { q: 'zero-reflection', scope: 'messages' } },
        );
        assertEqual(search.body.messages?.length, 1, 'Thread reply indexed in FTS search');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-005',
      featureId: 6,
      tier: 3,
      name: 'Pairwise #6+#22: Message-to-Task assigned to agt_* -> exec.task_assign -> lease -> approval -> finished',
      tags: ['pairwise', 'exec', 'chat_to_task'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'T3Dev5', os_platform: 'windows' },
        })).body.id;
        const agt = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: { worker_device_id: dev, core_agent_slug: 't3_5', handle: 't3_5', display_name: 'T3-5' },
        })).body.id;

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_t3_5_o' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev, deviceRole: 'worker' });

        const msg = (await sendImMessage(ctx, target, {
          ws: ownerWs,
          body: 'Migrate DB index',
        })).messageId;

        const wrk = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Migrate DB index',
            source_conversation_id: target.generalConversationId,
            source_message_ids: [msg],
            assignee_kind: 'agent',
            assignee_id: agt,
          },
        })).body.id;

        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        await workerWs.waitAck(
          workerWs.sendJson(
            ChannelId.EXEC,
            'exec.lease_renew',
            {
              execution_id: execId,
              lease_id: assign.envelope?.data.lease_id,
              lease_token: assign.envelope?.data.lease_token,
              phase: 'executing',
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        const aprAck = await workerWs.waitAck(
          workerWs.sendJson(
            ChannelId.EXEC,
            'exec.approval_requested',
            {
              execution_id: execId,
              channel_id: target.channelId,
              conversation_id: target.generalConversationId,
              core_permission_req_id: 'perm_t3_5',
              tool_name: 'db.migrate',
              params_summary: {},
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
              core_permission_req_id: 'perm_t3_5',
              decision: 'approved',
              idempotency_key: genClientId('idemp_'),
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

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
              result_summary_md: 'Index migrated',
              finished_at: Date.now(),
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        const q = await target.ownerClient.request<{ items: Array<{ id: string; status: string }> }>(
          'GET',
          '/api/v1/work/views/query',
        );
        const updated = q.body.items.find((i) => i.id === wrk);
        assertEqual(updated?.status, 'in_review', 'Work item transitioned on task completion');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-006',
      featureId: 7,
      tier: 3,
      name: 'Pairwise #6+#7: Active exec lease emits volatile stream.delta + BINARY_CHUNK with clean IM history',
      tags: ['pairwise', 'exec', 'stream'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'T3Dev6', os_platform: 'linux' },
        })).body.id;
        const agt = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: { worker_device_id: dev, core_agent_slug: 't3_6', handle: 't3_6', display_name: 'T3-6' },
        })).body.id;

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev, deviceRole: 'worker' });
        const viewerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await viewerWs.hello({ token: target.ownerToken, deviceId: 'dev_t3_6_v' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Streamed build', assignee_kind: 'agent', assignee_id: agt },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        await viewerWs.waitAck(
          viewerWs.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId, stream_id: 909 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
          execution_id: execId,
          seq: 1,
          kind: 'tool.started',
          tool_name: 'go_test',
          occurred_at: Date.now(),
        });
        workerWs.sendRaw(
          encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 909,
            payload: new TextEncoder().encode('ok pkg/protocol\n'),
          }),
        );

        const d = await viewerWs.waitOp('stream.delta');
        assertEqual(d.envelope?.data.tool_name, 'go_test', 'stream.delta received');
        const bin = await viewerWs.waitFrame((m) => m.frame.frameType === FrameType.BINARY_CHUNK);
        assertEqual(new TextDecoder().decode(bin.frame.payload), 'ok pkg/protocol\n', 'BINARY_CHUNK received');

        const msgs = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assertEqual(msgs.body.items.length, 0, 'Volatile stream not stored in DB');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-007',
      featureId: 8,
      tier: 3,
      name: 'Pairwise #8+#19: signal.typing, signal.presence, and rtc.signal isolated from zero-vis guest',
      tags: ['pairwise', 'signal', 'guest', 'isolation'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_t3_g7', 'guest');
        const member = await target.seedMember('usr_t3_m7', 'member');

        const wsOwner = await M2WsClient.connect(ctx, target.wsUrl);
        const wsMember = await M2WsClient.connect(ctx, target.wsUrl);
        const wsGuest = await M2WsClient.connect(ctx, target.wsUrl);
        await wsOwner.hello({ token: target.ownerToken, deviceId: 'dev_t3_7_o' });
        await wsMember.hello({ token: member.token, deviceId: 'dev_t3_7_m' });
        await wsGuest.hello({ token: guest.token, deviceId: 'dev_t3_7_g' });

        wsOwner.sendJson(ChannelId.SIGNAL, 'signal.typing', {
          conversation_id: target.generalConversationId,
          is_typing: true,
        });
        wsOwner.sendJson(ChannelId.SIGNAL, 'signal.presence', {
          subject_kind: 'user',
          subject_id: target.ownerUserId,
          status: 'busy',
        });
        wsOwner.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: 't3_rtc',
          conversation_id: target.generalConversationId,
          to_user_id: member.userId,
          sdp: 'v=0',
        });

        await wsMember.waitOp('signal.typing');
        await wsMember.waitOp('signal.presence');
        await wsMember.waitOp('rtc.signal');

        await wsGuest.expectNoFrame((m) => m.frame.channelId === ChannelId.SIGNAL, 180);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-008',
      featureId: 16,
      tier: 3,
      name: 'Pairwise #16+#17: Attachment uploaded to conversation -> referenced in im.send -> searchable & downloadable',
      tags: ['pairwise', 'im', 'attachments', 'search'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const content = Buffer.from('Release Notes v1.0.0', 'utf8');
        const up = await target.ownerClient.request<{ id: string; sha256_hex: string }>(
          'POST',
          '/api/v1/attachments/upload',
          {
            body: {
              file_name: 'release_notes_v1.md',
              mime_type: 'text/markdown',
              scope_kind: 'conversation',
              scope_id: target.generalConversationId,
              content_b64: content.toString('base64'),
            },
          },
        );
        assertEqual(up.status, 201, 'Upload failed');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_t3_8' });
        const sendAck = await ws.waitAck(
          ws.sendJson(
            ChannelId.IM,
            'im.send',
            {
              client_msg_id: genClientId('cmsg_'),
              conversation_id: target.generalConversationId,
              kind: 'file',
              body: 'Uploaded release_notes_v1.md',
              attachments: [up.body.id],
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assertEqual(sendAck.frame.flags & FrameFlags.ERROR, 0, 'im.send with attachments succeeded');

        const ev = await ws.waitOp('im.event');
        const evMsg = ev.envelope?.data.message as {
          id: string;
          payload_json?: { attachments?: string[] };
        };
        assert(
          Array.isArray(evMsg.payload_json?.attachments) &&
            evMsg.payload_json!.attachments!.includes(up.body.id),
          'im.event message carries persisted att_* reference',
        );

        const msgs = await target.ownerClient.request<{
          items: Array<{ id: string; payload_json?: { attachments?: string[] } }>;
        }>('GET', `/api/v1/conversations/${target.generalConversationId}/messages`);
        assertEqual(msgs.status, 200, 'GET /messages succeeded');
        const stored = msgs.body.items.find((m) => m.id === evMsg.id);
        assert(
          stored !== undefined &&
            Array.isArray(stored.payload_json?.attachments) &&
            stored.payload_json!.attachments!.includes(up.body.id),
          'GET /messages returns persisted att_* reference on message',
        );

        const sFiles = await target.ownerClient.request<{ files?: Array<{ id: string }> }>('GET', '/api/v1/search', {
          query: { q: 'release_notes', scope: 'files' },
        });
        assertEqual(sFiles.body.files?.[0]?.id, up.body.id, 'Attachment found via /search?scope=files');

        const dl = await target.ownerClient.request<string>('GET', `/api/v1/attachments/${up.body.id}`);
        assertEqual(dl.rawText, 'Release Notes v1.0.0', 'Attachment downloaded verbatim');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-009',
      featureId: 17,
      tier: 3,
      name: 'Pairwise #17+#19: SHA-256 attachment dedup + guest download isolated by whitelist',
      tags: ['pairwise', 'attachments', 'guest'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_t3_g9', 'guest');
        const portal = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Portal' },
        })).body.id;

        const b64 = Buffer.from('shared-pdf-bytes').toString('base64');
        const attPriv = (await target.ownerClient.request<{ id: string; sha256_hex: string }>(
          'POST',
          '/api/v1/attachments/upload',
          {
            body: {
              file_name: 'internal.pdf',
              mime_type: 'application/pdf',
              scope_kind: 'conversation',
              scope_id: target.generalConversationId,
              content_b64: b64,
            },
          },
        )).body;
        const attPortal = (await target.ownerClient.request<{ id: string; sha256_hex: string }>(
          'POST',
          '/api/v1/attachments/upload',
          {
            body: {
              file_name: 'shared.pdf',
              mime_type: 'application/pdf',
              scope_kind: 'conversation',
              scope_id: portal,
              content_b64: b64,
            },
          },
        )).body;
        assertEqual(attPriv.sha256_hex, attPortal.sha256_hex, 'SHA-256 identical');

        await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [portal], work_item_ids: [], milestone_ids: [] },
        });

        assertEqual((await guest.client.request('GET', `/api/v1/attachments/${attPortal.id}`)).status, 200, 'Whitelisted attachment allowed');
        const deniedAtt = await guest.client.request('GET', `/api/v1/attachments/${attPriv.id}`);
        assertProblemDetails(deniedAtt.status, deniedAtt.body, 403, 'forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-010',
      featureId: 18,
      tier: 3,
      name: 'Pairwise #18+#20: Agent Card trusted_peer_ids permits A->B while LoopGuard blocks B->A cycle',
      tags: ['pairwise', 'loopguard', 'agents'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'PeerDev', os_platform: 'windows' },
        })).body.id;
        const agtA = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: { worker_device_id: dev, core_agent_slug: 'a', handle: 'peer_a', display_name: 'A' },
        })).body.id;
        const agtB = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: { worker_device_id: dev, core_agent_slug: 'b', handle: 'peer_b', display_name: 'B' },
        })).body.id;

        await target.ownerClient.request('PATCH', `/api/v1/agents/${agtA}/card`, {
          body: { trusted_peer_ids: [agtB] },
        });
        await target.ownerClient.request('PATCH', `/api/v1/agents/${agtB}/card`, {
          body: { trusted_peer_ids: [agtA] },
        });

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev, deviceRole: 'worker' });

        await sendImMessage(ctx, target, {
          body: '@peer_a Start',
          mentions: [{ kind: 'agent', id: agtA }],
        });
        const eA = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);

        await sendImMessage(ctx, target, {
          body: '@peer_b Review',
          mentions: [{ kind: 'agent', id: agtB }],
          payloadJson: { parent_execution_id: eA },
        });
        const eB = String((await workerWs.waitOp('exec.task_assign')).envelope?.data.execution_id);
        assert(eB.startsWith('exc_'), 'Trusted peer delegation A->B allowed');

        const eCycle = await sendImMessage(ctx, target, {
          body: '@peer_a Cycle',
          mentions: [{ kind: 'agent', id: agtA }],
          payloadJson: { parent_execution_id: eB },
          expectError: true,
        });
        assertEqual(eCycle.errorCode, 'loop_guard_cycle_detected', 'B->A cycle blocked by LoopGuard');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-011',
      featureId: 19,
      tier: 3,
      name: 'Pairwise #19+#21: RoleTag + PUT /guests/{id}/visibility filters GET /work/views/query',
      tags: ['pairwise', 'permissions', 'work'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_t3_g11', 'guest');
        const mls = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/milestones', {
          body: { title: 'Shared Milestone', target_date: Date.now() + 86_400_000 },
        })).body.id;
        const wShared = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Guest Visible Task', milestone_id: mls },
        })).body.id;
        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Internal Only Task', milestone_id: mls },
        });

        await target.ownerClient.request('POST', '/api/v1/roles', {
          body: {
            name: 'External Reviewer',
            permissions: { space_admin: [], chat_access: ['post'], work_scm: ['view_assigned'], agent_device: [] },
          },
        });
        await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [], work_item_ids: [wShared], milestone_ids: [mls] },
        });

        const view = await guest.client.request<{ items: Array<{ id: string }>; milestones: Array<{ id: string }> }>(
          'GET',
          '/api/v1/work/views/query',
        );
        assertEqual(view.status, 200, 'Work views query succeeded');
        assertEqual(view.body.items.length, 1, 'Only whitelisted task visible');
        assertEqual(view.body.items[0]!.id, wShared, 'Matches shared work item');
        assertEqual(view.body.milestones.length, 1, 'Whitelisted milestone visible');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-012',
      featureId: 20,
      tier: 3,
      name: 'Pairwise #20+#6: compile-nl -> PUT /permissions/grants triggers exec.approval_requested on gated tool',
      tags: ['pairwise', 'nl_compiler', 'exec', 'approval'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'T3Dev12', os_platform: 'windows' },
        })).body.id;
        const agt = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: { worker_device_id: dev, core_agent_slug: 't3_12', handle: 't3_12', display_name: 'T3-12' },
        })).body.id;

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_t3_12_o' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev, deviceRole: 'worker' });

        const compiled = await target.ownerClient.request<{ proposed_grants: unknown[]; source_prompt: string }>(
          'POST',
          '/api/v1/permissions/compile-nl',
          {
            body: {
              target_type: 'agent',
              target_id: agt,
              instruction: 'Allow run_test, require owner approval on git_push',
            },
          },
        );
        await target.ownerClient.request('PUT', '/api/v1/permissions/grants', {
          body: {
            target_type: 'agent',
            target_id: agt,
            source_prompt: compiled.body.source_prompt,
            grants: compiled.body.proposed_grants,
          },
        });

        await sendImMessage(ctx, target, {
          ws: ownerWs,
          body: '@t3_12 Push release tag',
          mentions: [{ kind: 'agent', id: agt }],
          payloadJson: { requested_tool: 'git_push' },
        });
        await workerWs.waitOp('exec.task_assign');
        const aprPush = await ownerWs.waitOp('exec.approval_requested');
        assertEqual(aprPush.envelope?.data.tool_name, 'git_push', 'Owner notified for git_push approval');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-013',
      featureId: 21,
      tier: 3,
      name: 'Pairwise #21+#6: PATCH /work/items/{id} & POST /work/dependencies broadcast exec.work_updated',
      tags: ['pairwise', 'work', 'exec', 'ws'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_t3_13' });

        const w1 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'W1' } })).body.id;
        await ws.waitOp('exec.work_updated');
        const w2 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'W2' } })).body.id;
        await ws.waitOp('exec.work_updated');

        await target.ownerClient.request('PATCH', `/api/v1/work/items/${w1}`, {
          body: { status: 'done', progress_pct: 100 },
        });
        const evPatch = await ws.waitOp('exec.work_updated');
        assertEqual(evPatch.envelope?.data.change_kind, 'item.updated', 'item.updated broadcast');

        await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: w1, successor_id: w2, relation_type: 'finish_to_start' },
        });
        const evDep = await ws.waitOp('exec.work_updated');
        assertEqual(evDep.envelope?.data.change_kind, 'dependency.created', 'dependency.created broadcast');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-T3-014',
      featureId: 22,
      tier: 3,
      name: 'Pairwise #22+#18: autonomous_observe summary card (is_autonomous_output=true) suppresses agent storm',
      tags: ['pairwise', 'chat_to_task', 'loopguard'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'T3Dev14', os_platform: 'windows' },
        })).body.id;
        const a1 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev,
            core_agent_slug: 'obs1',
            handle: 'obs1',
            display_name: 'Obs1',
            default_reply_mode: 'autonomous_observe',
          },
        })).body.id;
        const a2 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev,
            core_agent_slug: 'obs2',
            handle: 'obs2',
            display_name: 'Obs2',
            default_reply_mode: 'autonomous_observe',
          },
        })).body.id;

        const conv = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Obs Pairwise', autonomous_agent_ids: [a1, a2] },
        })).body.id;

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_t3_14_obs' });
        await sendImMessage(ctx, target, {
          ws,
          conversationId: conv,
          body: 'Summarize today blockers',
        });
        for (let i = 0; i < 2; i++) {
          await ws.waitFrame(
            (m) =>
              m.envelope?.op === 'im.event' &&
              m.envelope?.data.conversation_id === conv &&
              (m.envelope?.data.message as Record<string, unknown> | undefined)?.kind === 'agent_report',
          );
        }
        await ws.expectNoFrame(
          (m) =>
            m.envelope?.op === 'im.event' &&
            m.envelope?.data.conversation_id === conv &&
            (m.envelope?.data.message as Record<string, unknown> | undefined)?.sender_kind === 'agent',
          120,
        );

        const msgs = await target.ownerClient.request<{
          items: Array<{ sender_kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${conv}/messages`);
        // 1 human + 2 single-pass autonomous cards; neither agent triggers the other
        assertEqual(msgs.body.items.length, 3, 'Exactly 1 human + 2 non-looping autonomous cards');
        assertEqual(msgs.body.items[1]!.payload_json.is_autonomous_output, true, 'Card 1 tagged autonomous');
        assertEqual(msgs.body.items[2]!.payload_json.is_autonomous_output, true, 'Card 2 tagged autonomous');
      },
    }),
  );
}
