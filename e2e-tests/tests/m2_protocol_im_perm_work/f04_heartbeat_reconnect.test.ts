import { assertProblemDetails } from '../../src/helpers/http.ts';
import { ChannelId, encodeFrame, FrameFlags, FrameType } from '../../src/helpers/ws_frame.ts';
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
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T1-001',
      featureId: 4,
      tier: 1,
      name: 'PING frame receives PONG on CTRL preserving exact reqId and 8-byte timestamp payload',
      tags: ['ws', 'heartbeat', 'ping'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_ping_1' });

        const tsPayload = new Uint8Array(8);
        new DataView(tsPayload.buffer).setBigUint64(0, BigInt(Date.now()), false);
        const reqId = 9001;
        ws.sendRaw(
          encodeFrame({
            channelId: ChannelId.CTRL,
            frameType: FrameType.PING,
            flags: FrameFlags.NONE,
            reqId,
            payload: tsPayload,
          }),
        );
        const pong = await ws.waitFrame(
          (m) => m.frame.frameType === FrameType.PONG && m.frame.reqId === reqId,
        );
        assertEqual(pong.frame.channelId, ChannelId.CTRL, 'PONG on CTRL channel');
        assertEqual(pong.frame.payload.byteLength, 8, 'PONG preserves 8-byte timestamp');
        assertEqual(
          Buffer.from(pong.frame.payload).toString('hex'),
          Buffer.from(tsPayload).toString('hex'),
          'PONG payload echoes PING payload',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T1-002',
      featureId: 4,
      tier: 1,
      name: 'Reconnect with after_seq reports has_gap=true and replays missed im.event in monotonic order',
      tags: ['ws', 'reconnect', 'gap'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;
        for (let i = 1; i <= 5; i++) {
          await sendImMessage(ctx, target, { conversationId: convId, body: `msg_${i}` });
        }

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_gap_replay',
          subscriptions: [{ conversation_id: convId, after_seq: 2 }],
        });

        const gaps = payload.gaps as Array<{ conversation_id: string; server_last_seq: number; has_gap: boolean }>;
        assertEqual(gaps[0]!.server_last_seq, 5, 'server_last_seq=5');
        assertEqual(gaps[0]!.has_gap, true, 'has_gap=true when after_seq=2');

        const replayedSeqs: number[] = [];
        for (let i = 0; i < 3; i++) {
          const ev = await ws.waitOp('im.event');
          replayedSeqs.push(Number(ev.envelope?.data.seq));
        }
        assertEqual(replayedSeqs.join(','), '3,4,5', 'Missed messages replayed in exact order 3,4,5');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T1-003',
      featureId: 4,
      tier: 1,
      name: 'Reconnect with caught-up after_seq reports has_gap=false and emits zero duplicates',
      tags: ['ws', 'reconnect', 'dedup'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;
        await sendImMessage(ctx, target, { conversationId: convId, body: 'msg 1' });
        await sendImMessage(ctx, target, { conversationId: convId, body: 'msg 2' });

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_caught_up',
          subscriptions: [{ conversation_id: convId, after_seq: 2 }],
        });
        const gaps = payload.gaps as Array<{ has_gap: boolean; server_last_seq: number }>;
        assertEqual(gaps[0]!.has_gap, false, 'has_gap=false when caught up');
        assertEqual(gaps[0]!.server_last_seq, 2, 'server_last_seq=2');
        await ws.expectNoFrame((m) => m.envelope?.op === 'im.event', 150);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T1-004',
      featureId: 4,
      tier: 1,
      name: 'Reconnect with stale exec_cursor replays missed exec.* events in order',
      tags: ['ws', 'reconnect', 'exec_cursor'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const mls = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/milestones', {
          body: { title: 'M1', target_date: Date.now() + 86_400_000 },
        });
        assertEqual(mls.status, 201, 'Create milestone failed');
        const wrk = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Missed Work Event', milestone_id: mls.body.id },
        });
        assertEqual(wrk.status, 201, 'Create work item failed');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_exec_cursor',
          execCursor: 0,
        });
        assert(
          Number(payload.pending_exec_events) >= 2,
          `Expected >= 2 pending exec events, got ${String(payload.pending_exec_events)}`,
        );
        const ev1 = await ws.waitOp('exec.work_updated');
        assertEqual(ev1.envelope?.data.change_kind, 'milestone.created', 'First exec event');
        const ev2 = await ws.waitOp('exec.work_updated');
        assertEqual(ev2.envelope?.data.change_kind, 'item.created', 'Second exec event');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T1-005',
      featureId: 4,
      tier: 1,
      name: 'REST fallback GET /messages?after_seq and before_seq paginate with has_more and cursors',
      tags: ['rest', 'pagination', 'reconnect'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;
        for (let i = 1; i <= 5; i++) {
          await sendImMessage(ctx, target, { conversationId: convId, body: `page_${i}` });
        }

        const p1 = await target.ownerClient.request<{
          items: Array<{ seq: number; body_text: string }>;
          has_more: boolean;
          next_after_seq?: number;
        }>('GET', `/api/v1/conversations/${convId}/messages`, {
          query: { after_seq: 1, limit: 2 },
        });
        assertEqual(p1.status, 200, 'Page 1 failed');
        assertEqual(p1.body.items.length, 2, 'Page 1 length=2');
        assertEqual(p1.body.items[0]!.seq, 2, 'First item seq=2');
        assertEqual(p1.body.items[1]!.seq, 3, 'Second item seq=3');
        assertEqual(p1.body.has_more, true, 'Page 1 has_more=true');
        assertEqual(p1.body.next_after_seq, 3, 'next_after_seq=3');

        const p2 = await target.ownerClient.request<{
          items: Array<{ seq: number }>;
          has_more: boolean;
          next_after_seq?: number;
        }>('GET', `/api/v1/conversations/${convId}/messages`, {
          query: { after_seq: p1.body.next_after_seq, limit: 2 },
        });
        assertEqual(p2.status, 200, 'Page 2 failed');
        assertEqual(p2.body.items.map((x) => x.seq).join(','), '4,5', 'Page 2 seqs=4,5');
        assertEqual(p2.body.has_more, false, 'Page 2 has_more=false');
        assert(p2.body.next_after_seq === undefined, 'next_after_seq omitted when no more pages');

        // Backward scroll pagination via before_seq
        const b1 = await target.ownerClient.request<{
          items: Array<{ seq: number }>;
          has_more: boolean;
          next_before_seq?: number;
        }>('GET', `/api/v1/conversations/${convId}/messages`, {
          query: { before_seq: 5, limit: 2 },
        });
        assertEqual(b1.status, 200, 'Backward page 1 failed');
        assertEqual(b1.body.items.map((x) => x.seq).join(','), '3,4', 'Backward page 1 seqs=3,4 (newest prior to 5)');
        assertEqual(b1.body.has_more, true, 'Backward page 1 has_more=true');
        assertEqual(b1.body.next_before_seq, 3, 'next_before_seq=3');

        const b2 = await target.ownerClient.request<{
          items: Array<{ seq: number }>;
          has_more: boolean;
          next_before_seq?: number;
        }>('GET', `/api/v1/conversations/${convId}/messages`, {
          query: { before_seq: b1.body.next_before_seq, limit: 2 },
        });
        assertEqual(b2.status, 200, 'Backward page 2 failed');
        assertEqual(b2.body.items.map((x) => x.seq).join(','), '1,2', 'Backward page 2 seqs=1,2');
        assertEqual(b2.body.has_more, false, 'Backward page 2 has_more=false');
        assert(b2.body.next_before_seq === undefined, 'next_before_seq omitted when at start');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T2-001',
      featureId: 4,
      tier: 2,
      name: 'Negative after_seq (-1) rejected in GET /messages and ctrl.hello',
      tags: ['validation', 'negative', 'pagination'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const res = await target.ownerClient.request(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
          { query: { after_seq: -1 } },
        );
        assertProblemDetails(res.status, res.body, 400, 'validation_error');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const reqId = ws.sendJson(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: target.ownerToken,
            client_kind: 'desktop_aot',
            device_id: 'dev_neg_seq',
            device_role: 'viewer',
            subscriptions: [{ conversation_id: target.generalConversationId, after_seq: -1 }],
            exec_cursor: 0,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Negative after_seq in ctrl.hello must fail');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T2-002',
      featureId: 4,
      tier: 2,
      name: 'after_seq ahead of server_last_seq returns empty page without false gap',
      tags: ['pagination', 'boundary'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;
        const page = await target.ownerClient.request<{
          items: unknown[];
          has_more: boolean;
          next_after_seq?: number;
        }>('GET', `/api/v1/conversations/${convId}/messages`, {
          query: { after_seq: 999 },
        });
        assertEqual(page.status, 200, 'Should return 200 empty page');
        assertEqual(page.body.items.length, 0, 'Empty items');
        assertEqual(page.body.has_more, false, 'has_more=false');
        assert(page.body.next_after_seq === undefined, 'No next_after_seq');

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_ahead',
          subscriptions: [{ conversation_id: convId, after_seq: 999 }],
        });
        const gaps = payload.gaps as Array<{ has_gap: boolean }>;
        assertEqual(gaps[0]!.has_gap, false, 'has_gap must be false when client after_seq > server_last_seq');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T2-003',
      featureId: 4,
      tier: 2,
      name: 'Subscribing in ctrl.hello to non-existent or unauthorized conversation does not leak messages',
      tags: ['ws', 'security', 'guest'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        await sendImMessage(ctx, target, { body: 'top secret' });
        const guest = await target.seedMember('usr_f04_guest', 'guest');
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: guest.token,
          deviceId: 'dev_guest_sub',
          subscriptions: [
            { conversation_id: target.generalConversationId, after_seq: 0 },
            { conversation_id: 'cnv_nonexistent', after_seq: 0 },
          ],
        });
        const gaps = payload.gaps as Array<{ server_last_seq: number; has_gap: boolean }>;
        assertEqual(gaps[0]!.has_gap, false, 'Guest must not see gap on unwhitelisted conv');
        assertEqual(gaps[0]!.server_last_seq, 0, 'Guest must not see real server_last_seq');
        assertEqual(gaps[1]!.has_gap, false, 'Non-existent conv has_gap=false');
        await ws.expectNoFrame((m) => m.envelope?.op === 'im.event', 150);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T2-004',
      featureId: 4,
      tier: 2,
      name: 'GET /messages with limit=0 or limit=5000 rejected with RFC 9457 validation_error',
      tags: ['validation', 'bva', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        for (const badLimit of [0, -5, 5000]) {
          const res = await target.ownerClient.request(
            'GET',
            `/api/v1/conversations/${target.generalConversationId}/messages`,
            { query: { limit: badLimit } },
          );
          assertProblemDetails(res.status, res.body, 400, 'validation_error');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F04-T2-005',
      featureId: 4,
      tier: 2,
      name: 'Rapid disconnect and immediate reconnect cleans up old session without duplicate delivery',
      tags: ['ws', 'reconnect', 'concurrency'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;

        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws1.hello({ token: target.ownerToken, deviceId: 'dev_rapid_1' });
        ws1.close();

        // Post 1 message right after ws1 closes
        await sendImMessage(ctx, target, { conversationId: convId, body: 'during flap' });

        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws2.hello({
          token: target.ownerToken,
          deviceId: 'dev_rapid_1',
          subscriptions: [{ conversation_id: convId, after_seq: 0 }],
        });
        const ev = await ws2.waitOp('im.event');
        assertEqual(ev.envelope?.data.seq, 1, 'Received seq=1 once');
        await ws2.expectNoFrame((m) => m.envelope?.op === 'im.event', 150);
      },
    }),
  );
}
