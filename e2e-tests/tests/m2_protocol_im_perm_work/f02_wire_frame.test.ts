import zlib from 'node:zlib';
import {
  ChannelId,
  decodeFrame,
  encodeFrame,
  FrameFlags,
  FrameType,
  HEADER_LEN,
  MAGIC,
  MAX_PAYLOAD_BYTES,
  VERSION,
  ZSTD_COMPRESS_THRESHOLD_BYTES,
} from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  decodeAnyWireFrame,
  encodeWireFrame,
  encodeZstdJsonFrame,
  genClientId,
  M2WsClient,
  resolveM2Target,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T1-001',
      featureId: 2,
      tier: 1,
      name: '16-byte Big-Endian header layout across all 5 channels and 5 frame types',
      tags: ['wire', 'frame', 'header'],
      requires: ['mock_only'],
      async run(ctx) {
        const channels = [
          ChannelId.CTRL,
          ChannelId.IM,
          ChannelId.EXEC,
          ChannelId.STREAM,
          ChannelId.SIGNAL,
        ];
        const frameTypes = [
          FrameType.JSON_EVENT,
          FrameType.ACK,
          FrameType.BINARY_CHUNK,
          FrameType.PING,
          FrameType.PONG,
        ];
        const payload = new TextEncoder().encode('{"ok":true}');

        for (const ch of channels) {
          for (const ft of frameTypes) {
            const reqId = 0x12345678;
            const raw = encodeWireFrame({
              channelId: ch,
              frameType: ft,
              flags: FrameFlags.EXPECT_ACK,
              reqId,
              reserved: 0xffff, // wire helper must zero Reserved to 0x0000
              payload,
            });
            assertEqual(raw.byteLength, HEADER_LEN + payload.byteLength, 'Total frame length');
            const view = new DataView(raw.buffer, raw.byteOffset, raw.byteLength);
            assertEqual(view.getUint8(0), MAGIC, 'Magic byte 0x44');
            assertEqual(view.getUint8(1), VERSION, 'Version byte 0x01');
            assertEqual(view.getUint8(2), ch, 'ChannelId byte');
            assertEqual(view.getUint8(3), ft, 'FrameType byte');
            assertEqual(view.getUint16(4, false), FrameFlags.EXPECT_ACK, 'Big-endian flags');
            assertEqual(view.getUint16(6, false), 0x0000, 'Big-endian Reserved zeroed to 0x0000');
            assertEqual(view.getUint32(8, false), reqId, 'Big-endian reqId');
            assertEqual(view.getUint32(12, false), payload.byteLength, 'Big-endian payload length');

            const decoded = decodeFrame(raw);
            assertEqual(decoded.bytesRead, raw.byteLength, 'bytesRead must equal frame size');
            assertEqual(decoded.frame.channelId, ch, 'Decoded channelId');
            assertEqual(decoded.frame.frameType, ft, 'Decoded frameType');
            assertEqual(decoded.frame.reserved, 0x0000, 'Decoded Reserved is 0x0000');
            assertEqual(decoded.frame.reqId, reqId, 'Decoded reqId');
          }
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T1-002',
      featureId: 2,
      tier: 1,
      name: 'WS round-trip with EXPECT_ACK preserves 32-bit reqId boundary values',
      tags: ['wire', 'ws', 'ack'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const maxUint32ReqId = 0xffffffff;
        const reqId = ws.sendJson(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: target.ownerToken,
            client_kind: 'desktop_aot',
            device_id: 'dev_f02_002',
            device_role: 'viewer',
            subscriptions: [],
            exec_cursor: 0,
          },
          { reqId: maxUint32ReqId, flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws.waitAck(reqId);
        assertEqual(ack.frame.frameType, FrameType.ACK, 'Must respond with ACK');
        assertEqual(ack.frame.reqId, maxUint32ReqId, 'Must preserve 0xFFFFFFFF reqId');
        assertEqual(ack.envelope?.op, 'ctrl.hello_ok', 'ACK op must be ctrl.hello_ok');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T1-003',
      featureId: 2,
      tier: 1,
      name: 'COMPRESSED_ZSTD flag (>2048B) compresses payload and completes WS im.send round-trip',
      tags: ['wire', 'zstd', 'im'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_f02_zstd' });

        const largeBody = 'tinadec-zstd-payload-'.repeat(200); // > 2048 bytes
        assert(largeBody.length > ZSTD_COMPRESS_THRESHOLD_BYTES, 'Body must exceed 2048B');

        const wireBytes = encodeZstdJsonFrame(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: largeBody,
          },
          { reqId: 77, flags: FrameFlags.EXPECT_ACK },
        );
        const { frame } = decodeFrame(wireBytes);
        assert(
          (frame.flags & FrameFlags.COMPRESSED_ZSTD) !== 0,
          'COMPRESSED_ZSTD bitflag must be set for >2048B compressible payload',
        );
        assert(frame.payload.byteLength < largeBody.length, 'Compressed payload must be smaller');

        ws.sendRaw(wireBytes);
        const ack = await ws.waitAck(77);
        assertEqual(ack.frame.flags & FrameFlags.ERROR, 0, 'Zstd im.send ACK must not error');
        assertEqual(ack.envelope?.data.seq, 1, 'Message persisted with seq=1');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T1-004',
      featureId: 2,
      tier: 1,
      name: 'Multiplexing interleaved ctrl/im/signal frames on single WS preserves channel isolation',
      tags: ['wire', 'multiplex'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        const peer = await target.seedMember('usr_f02_peer', 'member');

        await ws1.hello({ token: target.ownerToken, deviceId: 'dev_f02_mux1' });
        await ws2.hello({ token: peer.token, deviceId: 'dev_f02_mux2' });

        // Send interleaved PING (ctrl), signal.typing (signal), im.send (im)
        const pingReqId = 501;
        ws1.sendRaw(
          encodeFrame({
            channelId: ChannelId.CTRL,
            frameType: FrameType.PING,
            flags: FrameFlags.NONE,
            reqId: pingReqId,
            payload: new Uint8Array([1, 2, 3, 4]),
          }),
        );
        const typingReqId = ws1.sendJson(
          ChannelId.SIGNAL,
          'signal.typing',
          { conversation_id: target.generalConversationId, is_typing: true },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const imReqId = ws1.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'mux message',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );

        const pong = await ws1.waitFrame(
          (m) => m.frame.frameType === FrameType.PONG && m.frame.reqId === pingReqId,
        );
        assertEqual(pong.frame.channelId, ChannelId.CTRL, 'PONG must arrive on CTRL');
        const typingAck = await ws1.waitAck(typingReqId);
        assertEqual(typingAck.frame.channelId, ChannelId.SIGNAL, 'Typing ACK on SIGNAL');
        const imAck = await ws1.waitAck(imReqId);
        assertEqual(imAck.frame.channelId, ChannelId.IM, 'IM ACK on IM');

        const peerTyping = await ws2.waitOp('signal.typing');
        assertEqual(peerTyping.frame.channelId, ChannelId.SIGNAL, 'Peer typing on SIGNAL');
        const peerIm = await ws2.waitOp('im.event');
        assertEqual(peerIm.frame.channelId, ChannelId.IM, 'Peer message on IM');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T1-005',
      featureId: 2,
      tier: 1,
      name: 'Boundary MAX_PAYLOAD_BYTES (exact 4 MiB = 4,194,304B) encodes, decodes, and transfers over /ws/v1',
      tags: ['wire', 'boundary', 'bva'],
      requires: ['selfhost'],
      async run(ctx) {
        const exactMax = new Uint8Array(MAX_PAYLOAD_BYTES);
        exactMax[0] = 0xaa;
        exactMax[MAX_PAYLOAD_BYTES - 1] = 0x55;
        const encoded = encodeWireFrame({
          channelId: ChannelId.STREAM,
          frameType: FrameType.BINARY_CHUNK,
          flags: FrameFlags.NONE,
          reqId: 42,
          payload: exactMax,
        });
        assertEqual(
          encoded.byteLength,
          HEADER_LEN + MAX_PAYLOAD_BYTES,
          'Encoded 4 MiB frame length',
        );
        const { frame } = decodeAnyWireFrame(encoded);
        assertEqual(frame.payload.byteLength, MAX_PAYLOAD_BYTES, 'Decoded exact 4 MiB payload');
        assertEqual(frame.payload[0], 0xaa, 'First byte preserved');
        assertEqual(frame.payload[MAX_PAYLOAD_BYTES - 1], 0x55, 'Last byte preserved');

        // Also verify exact 4 MiB frame over live /ws/v1 transport
        const target = await resolveM2Target(ctx);
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'MaxFrameWorker', os_platform: 'windows' },
        });
        assertEqual(dev.status, 201, 'Device creation failed');
        const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'max_frame_bot',
            handle: 'max_frame_bot',
            display_name: 'MaxFrame',
          },
        });
        assertEqual(agt.status, 201, 'Agent creation failed');

        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev.body.id, deviceRole: 'worker' });
        const viewerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await viewerWs.hello({ token: target.ownerToken, deviceId: 'dev_max_viewer' });

        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: '4 MiB Binary Frame Task', assignee_kind: 'agent', assignee_id: agt.body.id },
        });
        const assign = await workerWs.waitOp('exec.task_assign');
        const execId = String(assign.envelope?.data.execution_id);

        await viewerWs.waitAck(
          viewerWs.sendJson(
            ChannelId.STREAM,
            'stream.subscribe',
            { execution_id: execId, stream_id: 42 },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );

        workerWs.sendRaw(encoded);
        const recv = await viewerWs.waitFrame(
          (m) => m.frame.channelId === ChannelId.STREAM && m.frame.frameType === FrameType.BINARY_CHUNK,
        );
        assertEqual(recv.frame.payload.byteLength, MAX_PAYLOAD_BYTES, 'WS transferred exact 4 MiB payload');
        assertEqual(recv.frame.payload[0], 0xaa, 'WS first byte preserved');
        assertEqual(recv.frame.payload[MAX_PAYLOAD_BYTES - 1], 0x55, 'WS last byte preserved');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T2-001',
      featureId: 2,
      tier: 2,
      name: 'Invalid Magic byte (0x45) sent over WS is rejected and connection closes',
      tags: ['wire', 'negative', 'magic'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const bad = encodeFrame({
          magic: 0x45,
          channelId: ChannelId.CTRL,
          frameType: FrameType.PING,
          flags: FrameFlags.NONE,
          reqId: 1,
          payload: new Uint8Array(0),
        });
        ws.sendRaw(bad);
        const closed = await ws.waitClose(3000);
        assert(
          closed.code === 4002 || closed.code === 1002 || closed.code === 1008,
          `Expected error close on invalid magic (4002/1002/1008), got ${closed.code}`,
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T2-002',
      featureId: 2,
      tier: 2,
      name: 'Unsupported Version (0x02), ChannelId (0x05), and FrameType (0x06) rejected',
      tags: ['wire', 'negative', 'header'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        for (const mutation of [
          { offset: 1, val: 0x02, label: 'Version=0x02' },
          { offset: 2, val: 0x05, label: 'ChannelId=0x05' },
          { offset: 3, val: 0x06, label: 'FrameType=0x06' },
        ]) {
          const ws = await M2WsClient.connect(ctx, target.wsUrl);
          const raw = new Uint8Array(16);
          raw[0] = MAGIC;
          raw[1] = VERSION;
          raw[2] = ChannelId.CTRL;
          raw[3] = FrameType.PING;
          raw[mutation.offset] = mutation.val;
          ws.sendRaw(raw);
          const closed = await ws.waitClose(3000);
          assert(closed.code >= 4000 || closed.code === 1002 || closed.code === 1008, `Expected error close for ${mutation.label}, got ${closed.code}`);
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T2-003',
      featureId: 2,
      tier: 2,
      name: 'Oversized PayloadLength header (4 MiB + 1 byte) rejected without OOM',
      tags: ['wire', 'negative', 'bva', 'dos'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        // Codec check
        let codecThrew = false;
        try {
          encodeFrame({
            channelId: ChannelId.IM,
            frameType: FrameType.JSON_EVENT,
            flags: FrameFlags.NONE,
            reqId: 1,
            payload: new Uint8Array(MAX_PAYLOAD_BYTES + 1),
          });
        } catch {
          codecThrew = true;
        }
        assert(codecThrew, 'encodeFrame must reject 4 MiB + 1B payload');

        // Gateway header check without allocating 4 MiB body
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const headerOnly = new Uint8Array(16);
        const view = new DataView(headerOnly.buffer);
        view.setUint8(0, MAGIC);
        view.setUint8(1, VERSION);
        view.setUint8(2, ChannelId.IM);
        view.setUint8(3, FrameType.JSON_EVENT);
        view.setUint32(12, MAX_PAYLOAD_BYTES + 1, false);
        ws.sendRaw(headerOnly);
        const closed = await ws.waitClose(3000);
        assert(closed.code >= 1002, `Expected close on 4 MiB + 1B header, got ${closed.code}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T2-004',
      featureId: 2,
      tier: 2,
      name: 'Short frame (<16B) and truncated payload rejected over WS',
      tags: ['wire', 'negative', 'truncated'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);

        // 15-byte short frame
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const shortBuf = new Uint8Array(15);
        shortBuf[0] = MAGIC;
        shortBuf[1] = VERSION;
        ws1.sendRaw(shortBuf);
        const c1 = await ws1.waitClose(3000);
        assert(c1.code >= 1002, `Short 15B frame must close connection (got ${c1.code})`);

        // Header declares 10 bytes, buffer only provides 4
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        const truncBuf = new Uint8Array(20);
        const view = new DataView(truncBuf.buffer);
        view.setUint8(0, MAGIC);
        view.setUint8(1, VERSION);
        view.setUint8(2, ChannelId.CTRL);
        view.setUint8(3, FrameType.JSON_EVENT);
        view.setUint32(12, 10, false);
        ws2.sendRaw(truncBuf);
        const c2 = await ws2.waitClose(3000);
        assert(c2.code >= 1002, `Truncated frame must close connection (got ${c2.code})`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F02-T2-005',
      featureId: 2,
      tier: 2,
      name: 'Corrupt COMPRESSED_ZSTD payload and 4 MiB+1 zstd zip bomb rejected safely',
      tags: ['wire', 'negative', 'zstd', 'security'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const garbageZstd = encodeFrame({
          channelId: ChannelId.CTRL,
          frameType: FrameType.JSON_EVENT,
          flags: FrameFlags.COMPRESSED_ZSTD,
          reqId: 1,
          payload: new Uint8Array([0xde, 0xad, 0xbe, 0xef, 0x00, 0x11]),
        });
        ws1.sendRaw(garbageZstd);
        const c1 = await ws1.waitClose(3000);
        assert(c1.code >= 1002, `Corrupt zstd must close WS (got ${c1.code})`);

        // Zstd zip-bomb: small compressed payload expanding to 4 MiB + 1 byte
        const bombRaw = new Uint8Array(MAX_PAYLOAD_BYTES + 1);
        const bombCompressed = new Uint8Array(zlib.zstdCompressSync(bombRaw));
        assert(bombCompressed.byteLength < 64_000, 'Zero-filled 4 MiB+1 compresses tightly');

        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        const bombFrame = encodeFrame({
          channelId: ChannelId.CTRL,
          frameType: FrameType.JSON_EVENT,
          flags: FrameFlags.COMPRESSED_ZSTD,
          reqId: 2,
          payload: bombCompressed,
        });
        ws2.sendRaw(bombFrame);
        const c2 = await ws2.waitClose(3000);
        assert(c2.code >= 1002, `Zip bomb must be rejected without OOM (got ${c2.code})`);

        // Truncated zstd BINARY_CHUNK must throw in decodeAnyWireFrame and close WS with 4002 (never forward 0B)
        const validBinPayload = new TextEncoder().encode('stream-chunk-data-'.repeat(40));
        const fullCompressedBin = new Uint8Array(zlib.zstdCompressSync(validBinPayload));
        const truncCompressedBin = fullCompressedBin.subarray(0, fullCompressedBin.byteLength - 4);
        const truncBinFrame = encodeWireFrame({
          channelId: ChannelId.STREAM,
          frameType: FrameType.BINARY_CHUNK,
          flags: FrameFlags.COMPRESSED_ZSTD,
          reqId: 88,
          payload: truncCompressedBin,
        });
        let codecRejectedTruncZstd = false;
        try {
          decodeAnyWireFrame(truncBinFrame);
        } catch {
          codecRejectedTruncZstd = true;
        }
        assert(codecRejectedTruncZstd, 'decodeAnyWireFrame must reject truncated zstd BINARY_CHUNK');

        const ws3 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws3.hello({ token: target.ownerToken, deviceId: 'dev_trunc_zstd' });
        ws3.sendRaw(truncBinFrame);
        const c3 = await ws3.waitClose(3000);
        assert(
          c3.code === 4002 || c3.code === 1002 || c3.code === 1008,
          `Truncated zstd BINARY_CHUNK must close WS (got ${c3.code})`,
        );

        // Empty 0-byte COMPRESSED_ZSTD payload must throw in decodeAnyWireFrame and close WS (NEW-A6)
        const emptyZstdFrame = encodeWireFrame({
          channelId: ChannelId.STREAM,
          frameType: FrameType.BINARY_CHUNK,
          flags: FrameFlags.COMPRESSED_ZSTD,
          reqId: 89,
          payload: new Uint8Array(0),
        });
        let codecRejectedEmptyZstd = false;
        try {
          decodeAnyWireFrame(emptyZstdFrame);
        } catch {
          codecRejectedEmptyZstd = true;
        }
        assert(codecRejectedEmptyZstd, 'decodeAnyWireFrame must reject 0-byte COMPRESSED_ZSTD payload');

        const ws4 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws4.hello({ token: target.ownerToken, deviceId: 'dev_empty_zstd' });
        ws4.sendRaw(emptyZstdFrame);
        const c4 = await ws4.waitClose(3000);
        assert(
          c4.code === 4002 || c4.code === 1002 || c4.code === 1008,
          `Empty 0-byte COMPRESSED_ZSTD frame must close WS (got ${c4.code})`,
        );
      },
    }),
  );
}
