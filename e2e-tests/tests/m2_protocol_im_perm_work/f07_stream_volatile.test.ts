import { ChannelId, encodeFrame, FrameFlags, FrameType } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  M2WsClient,
  type M2Target,
  resolveM2Target,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  async function setupExec(ctx: Parameters<Parameters<typeof defineE2ETest>[0]['run']>[0], target: M2Target, tag: string) {
    const devRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
      body: { display_name: `StreamWorker-${tag}`, os_platform: 'windows' },
    });
    assertEqual(devRes.status, 201, 'Device failed');
    const agtRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
      body: {
        worker_device_id: devRes.body.id,
        core_agent_slug: `stream_${tag}`,
        handle: `stream_${tag}`,
        display_name: `Streamer ${tag}`,
      },
    });
    assertEqual(agtRes.status, 201, 'Agent failed');

    const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
    await workerWs.hello({ token: target.ownerToken, deviceId: devRes.body.id, deviceRole: 'worker' });

    await target.ownerClient.request('POST', '/api/v1/work/items', {
      body: { title: `Stream Task ${tag}`, assignee_kind: 'agent', assignee_id: agtRes.body.id },
    });
    const assign = await workerWs.waitOp('exec.task_assign');
    return {
      deviceId: devRes.body.id,
      agentId: agtRes.body.id,
      execId: String(assign.envelope?.data.execution_id),
      workerWs,
    };
  }

  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T1-001',
      featureId: 7,
      tier: 1,
      name: 'stream.subscribe delivers volatile stream.delta tokens (started, answer.delta, progress)',
      tags: ['stream', 'ws', 'volatile'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { execId, workerWs } = await setupExec(ctx, target, 't1001');

        const viewerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await viewerWs.hello({ token: target.ownerToken, deviceId: 'dev_viewer_stream1' });

        const subReq = viewerWs.sendJson(
          ChannelId.STREAM,
          'stream.subscribe',
          { execution_id: execId },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const subAck = await viewerWs.waitAck(subReq);
        assertEqual(subAck.frame.flags & FrameFlags.ERROR, 0, 'stream.subscribe succeeded');

        workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
          execution_id: execId,
          seq: 1,
          kind: 'answer.delta',
          channel: 'answer',
          delta: 'Hello ',
          progress_pct: 25,
          occurred_at: Date.now(),
        });

        const delta = await viewerWs.waitOp('stream.delta');
        assertEqual(delta.envelope?.data.execution_id, execId, 'execution_id matches');
        assertEqual(delta.envelope?.data.delta, 'Hello ', 'delta token delivered');
        assertEqual(delta.envelope?.data.progress_pct, 25, 'progress_pct delivered');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T1-002',
      featureId: 7,
      tier: 1,
      name: 'FrameType.BINARY_CHUNK on ChannelId.STREAM forwards raw terminal bytes intact',
      tags: ['stream', 'binary_chunk'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { execId, workerWs } = await setupExec(ctx, target, 't1002');

        const viewerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await viewerWs.hello({ token: target.ownerToken, deviceId: 'dev_viewer_bin' });

        const streamId = 4401;
        const subReq = viewerWs.sendJson(
          ChannelId.STREAM,
          'stream.subscribe',
          { execution_id: execId, stream_id: streamId },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await viewerWs.waitAck(subReq);

        const rawChunk = new TextEncoder().encode('\x1b[32mPASS\x1b[0m 12 tests\n');
        workerWs.sendRaw(
          encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: streamId,
            payload: rawChunk,
          }),
        );

        const recv = await viewerWs.waitFrame(
          (m) => m.frame.channelId === ChannelId.STREAM && m.frame.frameType === FrameType.BINARY_CHUNK,
        );
        assertEqual(recv.frame.reqId, streamId, 'streamId/reqId preserved');
        assertEqual(
          new TextDecoder().decode(recv.frame.payload),
          '\x1b[32mPASS\x1b[0m 12 tests\n',
          'Terminal chunk bytes delivered verbatim',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T1-003',
      featureId: 7,
      tier: 1,
      name: 'stream.unsubscribe immediately halts subsequent stream.delta forwarding to client',
      tags: ['stream', 'unsubscribe'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { execId, workerWs } = await setupExec(ctx, target, 't1003');

        const viewerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await viewerWs.hello({ token: target.ownerToken, deviceId: 'dev_unsub' });

        const sReq = viewerWs.sendJson(
          ChannelId.STREAM,
          'stream.subscribe',
          { execution_id: execId },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await viewerWs.waitAck(sReq);

        const uReq = viewerWs.sendJson(
          ChannelId.STREAM,
          'stream.unsubscribe',
          { execution_id: execId },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await viewerWs.waitAck(uReq);

        workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
          execution_id: execId,
          seq: 1,
          kind: 'answer.delta',
          delta: 'should not arrive',
          occurred_at: Date.now(),
        });

        await viewerWs.expectNoFrame((m) => m.envelope?.op === 'stream.delta', 180);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T1-004',
      featureId: 7,
      tier: 1,
      name: 'Volatile stream.delta tokens are NEVER persisted in conversation history',
      tags: ['stream', 'volatile', 'persistence'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { execId, workerWs } = await setupExec(ctx, target, 't1004');
        const viewerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await viewerWs.hello({ token: target.ownerToken, deviceId: 'dev_vol_hist' });

        const sReq = viewerWs.sendJson(
          ChannelId.STREAM,
          'stream.subscribe',
          { execution_id: execId },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await viewerWs.waitAck(sReq);

        for (let i = 1; i <= 5; i++) {
          workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
            execution_id: execId,
            seq: i,
            kind: 'answer.delta',
            delta: `tok_${i}`,
            occurred_at: Date.now(),
          });
          await viewerWs.waitOp('stream.delta');
        }

        const msgs = await target.ownerClient.request<{ items: Array<{ body_text: string }> }>(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assertEqual(msgs.status, 200, 'GET /messages succeeded');
        assertEqual(msgs.body.items.length, 0, '0 stream tokens persisted in DB messages');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T1-005',
      featureId: 7,
      tier: 1,
      name: 'Multiple subscribers on the same execution_id all receive live stream.delta events',
      tags: ['stream', 'fanout'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const peer = await target.seedMember('usr_f07_peer', 'member');
        const { execId, workerWs } = await setupExec(ctx, target, 't1005');

        const v1 = await M2WsClient.connect(ctx, target.wsUrl);
        const v2 = await M2WsClient.connect(ctx, target.wsUrl);
        await v1.hello({ token: target.ownerToken, deviceId: 'dev_v1' });
        await v2.hello({ token: peer.token, deviceId: 'dev_v2' });

        const s1 = v1.sendJson(ChannelId.STREAM, 'stream.subscribe', { execution_id: execId }, { flags: FrameFlags.EXPECT_ACK });
        const s2 = v2.sendJson(ChannelId.STREAM, 'stream.subscribe', { execution_id: execId }, { flags: FrameFlags.EXPECT_ACK });
        await v1.waitAck(s1);
        await v2.waitAck(s2);

        workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
          execution_id: execId,
          seq: 1,
          kind: 'progress',
          progress_pct: 80,
          occurred_at: Date.now(),
        });

        const d1 = await v1.waitOp('stream.delta');
        const d2 = await v2.waitOp('stream.delta');
        assertEqual(d1.envelope?.data.progress_pct, 80, 'Subscriber 1 got progress=80');
        assertEqual(d2.envelope?.data.progress_pct, 80, 'Subscriber 2 got progress=80');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T2-001',
      featureId: 7,
      tier: 2,
      name: 'Unsubscribed client does NOT receive stream.delta frames',
      tags: ['stream', 'isolation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { execId, workerWs } = await setupExec(ctx, target, 't2001');
        const bystander = await M2WsClient.connect(ctx, target.wsUrl);
        await bystander.hello({ token: target.ownerToken, deviceId: 'dev_not_sub' });

        workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
          execution_id: execId,
          seq: 1,
          kind: 'answer.delta',
          delta: 'private stream token',
          occurred_at: Date.now(),
        });
        await bystander.expectNoFrame((m) => m.envelope?.op === 'stream.delta', 180);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T2-002',
      featureId: 7,
      tier: 2,
      name: 'stream.subscribe for non-existent execution_id returns not_found ERROR ACK',
      tags: ['stream', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_bad_exec' });

        const reqId = ws.sendJson(
          ChannelId.STREAM,
          'stream.subscribe',
          { execution_id: 'exc_nonexistent' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Must return ERROR ACK');
        assertEqual(ack.envelope?.data.code, 'not_found', 'Code must be not_found');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T2-003',
      featureId: 7,
      tier: 2,
      name: 'Zero-visibility guest without conversation access rejected on stream.subscribe',
      tags: ['stream', 'guest', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { execId } = await setupExec(ctx, target, 't2003');
        const guest = await target.seedMember('usr_f07_guest', 'guest');

        const guestWs = await M2WsClient.connect(ctx, target.wsUrl);
        await guestWs.hello({ token: guest.token, deviceId: 'dev_guest_stream' });

        const reqId = guestWs.sendJson(
          ChannelId.STREAM,
          'stream.subscribe',
          { execution_id: execId },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await guestWs.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Guest stream subscribe must error');
        assertEqual(ack.envelope?.data.code, 'forbidden', 'Code must be forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T2-004',
      featureId: 7,
      tier: 2,
      name: 'Non-owning worker sending stream.delta for another worker execution is rejected',
      tags: ['stream', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { deviceId, execId, workerWs } = await setupExec(ctx, target, 't2004');
        const rogueDev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'RogueWorker', os_platform: 'linux' },
        });
        const rogueWs = await M2WsClient.connect(ctx, target.wsUrl);
        await rogueWs.hello({ token: target.ownerToken, deviceId: rogueDev.body.id, deviceRole: 'worker' });

        const reqId = rogueWs.sendJson(
          ChannelId.STREAM,
          'stream.delta',
          {
            execution_id: execId,
            seq: 1,
            kind: 'answer.delta',
            delta: 'spoofed stream',
            occurred_at: Date.now(),
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await rogueWs.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Non-owning worker rejected');
        assertEqual(ack.envelope?.data.code, 'forbidden', 'Code must be forbidden');

        // Same-worker concurrent executions: unsubscribed stream_id BINARY_CHUNK must NOT leak to sibling execution (NEW-A1)
        const agt2Res = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: deviceId,
            core_agent_slug: 'stream_t2004b',
            handle: 'stream_t2004b',
            display_name: 'Streamer t2004b',
          },
        });
        assertEqual(agt2Res.status, 201, 'Second agent on same worker failed');
        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Concurrent Stream Task', assignee_kind: 'agent', assignee_id: agt2Res.body.id },
        });
        const assign2 = await workerWs.waitOp('exec.task_assign');
        const exec2Id = String(assign2.envelope?.data.execution_id);

        const viewer1 = await M2WsClient.connect(ctx, target.wsUrl);
        const viewer2 = await M2WsClient.connect(ctx, target.wsUrl);
        await viewer1.hello({ token: target.ownerToken, deviceId: 'dev_f07_v1' });
        await viewer2.hello({ token: target.ownerToken, deviceId: 'dev_f07_v2' });

        await viewer1.waitAck(
          viewer1.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId, stream_id: 7777 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        await viewer2.waitAck(
          viewer2.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: exec2Id, stream_id: 8888 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        await viewer1.waitAck(
          viewer1.sendJson(
            ChannelId.STREAM,
            'stream.unsubscribe',
            { execution_id: execId },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        // Worker emits stale BINARY_CHUNK on unsubscribed stream_id 7777 -> must NOT reach viewer2 (stream_id 8888)
        workerWs.sendRaw(
          encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 7777,
            payload: new TextEncoder().encode('STALE_EXEC1_SECRET'),
          }),
        );
        await viewer2.expectNoFrame((m) => m.frame.frameType === FrameType.BINARY_CHUNK, 180);

        // Live stream_id 8888 continues working normally
        workerWs.sendRaw(
          encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 8888,
            payload: new TextEncoder().encode('EXEC2_LIVE_DATA'),
          }),
        );
        const liveBin = await viewer2.waitFrame((m) => m.frame.frameType === FrameType.BINARY_CHUNK);
        assertEqual(new TextDecoder().decode(liveBin.frame.payload), 'EXEC2_LIVE_DATA', 'Sibling stream remains intact');

        // stream_id: 0 is rejected (validation_error) so reqId=0 stays unambiguously reserved for unkeyed streams (NEW-B2)
        const zeroSubAck = await viewer1.waitAck(
          viewer1.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId, stream_id: 0 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assert((zeroSubAck.frame.flags & FrameFlags.ERROR) !== 0, 'stream_id: 0 must return ERROR ACK');
        assertEqual(zeroSubAck.envelope?.data.code, 'validation_error', 'stream_id: 0 code=validation_error');

        // Mixed keyed (9999) + unkeyed subscribers on same execId: unkeyed unsubscribe isolates reqId=0 from keyed viewer1 (NEW-B2)
        await viewer1.waitAck(
          viewer1.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId, stream_id: 9999 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        const viewerUnkeyed = await M2WsClient.connect(ctx, target.wsUrl);
        await viewerUnkeyed.hello({ token: target.ownerToken, deviceId: 'dev_f07_unkeyed' });
        await viewerUnkeyed.waitAck(
          viewerUnkeyed.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        await viewerUnkeyed.waitAck(
          viewerUnkeyed.sendJson(
            ChannelId.STREAM,
            'stream.unsubscribe',
            { execution_id: execId },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        workerWs.sendRaw(
          encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 0,
            payload: new TextEncoder().encode('ORPHAN_UNKEYED_ZERO'),
          }),
        );
        await viewer1.expectNoFrame((m) => m.frame.frameType === FrameType.BINARY_CHUNK, 180);

        workerWs.sendRaw(
          encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 9999,
            payload: new TextEncoder().encode('KEYED_9999_ALIVE'),
          }),
        );
        const keyedBin = await viewer1.waitFrame((m) => m.frame.frameType === FrameType.BINARY_CHUNK);
        assertEqual(new TextDecoder().decode(keyedBin.frame.payload), 'KEYED_9999_ALIVE', 'Keyed 9999 stream remains alive');

        // Finished execution stream.unsubscribe must NOT clobber active sibling execution sharing stream_id (NEW-C2)
        const finAck = await workerWs.waitAck(
          workerWs.sendJson(
            ChannelId.EXEC,
            'exec.task_finished',
            {
              execution_id: execId,
              status: 'completed',
              result_summary_md: 'exec1 completed',
            },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assertEqual(finAck.frame.flags & FrameFlags.ERROR, 0, 'exec.task_finished on exec1 succeeded');

        const sub1Ack = await viewer1.waitAck(
          viewer1.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId, stream_id: 5555 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assertEqual(sub1Ack.frame.flags & FrameFlags.ERROR, 0, 'v1 subscribe to completed exec1 with 5555 succeeded');

        const sub2Ack = await viewer2.waitAck(
          viewer2.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: exec2Id, stream_id: 5555 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assertEqual(sub2Ack.frame.flags & FrameFlags.ERROR, 0, 'v2 subscribe to active exec2 with 5555 succeeded');

        const unsub1Ack = await viewer1.waitAck(
          viewer1.sendJson(
            ChannelId.STREAM,
            'stream.unsubscribe',
            { execution_id: execId },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assertEqual(unsub1Ack.frame.flags & FrameFlags.ERROR, 0, 'v1 unsubscribe from completed exec1 succeeded');

        workerWs.sendRaw(
          encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 5555,
            payload: new TextEncoder().encode('EXEC2_LIVE_5555'),
          }),
        );
        const live5555 = await viewer2.waitFrame(
          (m) =>
            m.frame.channelId === ChannelId.STREAM &&
            m.frame.frameType === FrameType.BINARY_CHUNK &&
            m.frame.reqId === 5555,
        );
        assertEqual(
          new TextDecoder().decode(live5555.frame.payload),
          'EXEC2_LIVE_5555',
          'Unsubscribing finished exec1 with stream_id 5555 must not clobber live exec2 stream_id 5555',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F07-T2-005',
      featureId: 7,
      tier: 2,
      name: 'Reconnecting with after_seq=0 and exec_cursor=0 never replays volatile stream.delta events',
      tags: ['stream', 'reconnect', 'volatile'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const { execId, workerWs } = await setupExec(ctx, target, 't2005');

        workerWs.sendJson(ChannelId.STREAM, 'stream.delta', {
          execution_id: execId,
          seq: 1,
          kind: 'answer.delta',
          delta: 'ephemeral chunk',
          occurred_at: Date.now(),
        });

        const reconnectWs = await M2WsClient.connect(ctx, target.wsUrl);
        await reconnectWs.hello({
          token: target.ownerToken,
          deviceId: 'dev_reconn_stream',
          subscriptions: [{ conversation_id: target.generalConversationId, after_seq: 0 }],
          execCursor: 0,
        });
        await reconnectWs.expectNoFrame((m) => m.envelope?.op === 'stream.delta', 180);
      },
    }),
  );
}
