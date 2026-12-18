import crypto from 'node:crypto';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { ChannelId, encodeFrame, FrameFlags, FrameType, MAX_PAYLOAD_BYTES } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapM3Channel,
  openM3WsClient,
  resolveM3ChannelTarget,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T1-001',
      featureId: 24,
      tier: 1,
      name: 'POST /api/v1/rtc/rooms with media_kind=audio initializes SFU room with rtc_* ID and ICE servers',
      tags: ['rtc', 'sfu', 'audio'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const boot = await bootstrapM3Channel(ctx, target);

        const res = await boot.ownerClient.request<{
          room_id: string;
          conversation_id: string;
          ice_servers: Array<{ urls: string[]; username?: string; credential?: string }>;
          participants: string[];
        }>('POST', '/api/v1/rtc/rooms', {
          body: { conversation_id: boot.conversationId, media_kind: 'audio' },
        });
        assertEqual(res.status, 201, `Create RTC room failed: ${res.rawText}`);
        assert(res.body.room_id.startsWith('rtc_'), `Expected rtc_ prefix, got ${res.body.room_id}`);
        assertEqual(res.body.conversation_id, boot.conversationId, 'conversation_id mismatch');
        assert(res.body.ice_servers.length >= 1, 'Expected at least 1 ICE server');
        assert(res.body.participants.includes(boot.ownerId), 'Creator must be in participants');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T1-002',
      featureId: 24,
      tier: 1,
      name: 'POST /api/v1/rtc/rooms with media_kind=audio_screen negotiates audio + screen video m-lines',
      tags: ['rtc', 'sfu', 'screen-share'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const boot = await bootstrapM3Channel(ctx, target);

        const roomRes = await boot.ownerClient.request<{ room_id: string }>(
          'POST',
          '/api/v1/rtc/rooms',
          { body: { conversation_id: boot.conversationId, media_kind: 'audio_screen' } },
        );
        assertEqual(roomRes.status, 201, 'Create audio_screen room failed');

        const ws = await openM3WsClient(ctx, target.wsUrl);
        await ws.hello({ token: boot.ownerToken, deviceId: 'dev_screen_1' });

        const offerSdp = [
          'v=0',
          'o=- 1 1 IN IP4 127.0.0.1',
          's=-',
          't=0 0',
          'm=audio 9 UDP/TLS/RTP/SAVPF 111',
          'm=video 9 UDP/TLS/RTP/SAVPF 96',
          'a=content:slides',
        ].join('\r\n');
        ws.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: 'sess_screen_1',
          room_id: roomRes.body.room_id,
          conversation_id: boot.conversationId,
          sdp: offerSdp,
        });

        const ans = await ws.waitFor(
          (m) => m.envelope?.op === 'rtc.signal' && m.envelope.data.kind === 'answer',
        );
        const answerSdp = String(ans.envelope?.data.sdp ?? '');
        assert(answerSdp.includes('m=audio'), 'SFU answer missing audio m-line');
        assert(answerSdp.includes('m=video'), 'SFU answer missing screen-share video m-line');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T1-003',
      featureId: 24,
      tier: 1,
      name: 'GET /api/v1/rtc/turn-credentials returns valid RFC 5389 HMAC-SHA1 TURN credentials for entitled user',
      tags: ['rtc', 'turn', 'hmac'],
      requires: ['official', 'rtc'],
      async run(ctx) {
        const turnSecret = 'test_coturn_secret_xyz';
        const target = await resolveM3ChannelTarget(ctx, {
          target: 'official',
          defaultTurnEntitled: true,
          turnSharedSecret: turnSecret,
        });
        const boot = await bootstrapM3Channel(ctx, target, { turnEntitled: true });

        const res = await boot.ownerClient.request<{
          ice_servers: Array<{ urls: string[]; username?: string; credential?: string }>;
          expires_at: number;
        }>('GET', '/api/v1/rtc/turn-credentials');
        assertEqual(res.status, 200, `TURN credentials failed: ${res.rawText}`);
        assert(res.body.expires_at > Date.now(), 'expires_at must be in the future');
        const turnSrv = res.body.ice_servers.find((s) => s.urls.some((u) => u.startsWith('turn:')));
        assert(turnSrv && turnSrv.username && turnSrv.credential, 'Missing TURN username/credential');
        assert(turnSrv.username.endsWith(`:${boot.ownerId}`), 'TURN username must embed user_id');

        if (target.mode === 'mock') {
          const expectedCred = crypto
            .createHmac('sha1', turnSecret)
            .update(turnSrv.username)
            .digest('base64');
          assertEqual(turnSrv.credential, expectedCred, 'RFC 5389 HMAC-SHA1 TURN credential mismatch');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T1-004',
      featureId: 24,
      tier: 1,
      name: '1v1 P2P rtc.signal (offer, answer, ice_candidate, hangup) relays via 16B SIGNAL frames with server-stamped identity',
      tags: ['rtc', 'p2p', 'ws', 'signal'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const boot = await bootstrapM3Channel(ctx, target);

        const wsOwner = await openM3WsClient(ctx, target.wsUrl);
        const wsMember = await openM3WsClient(ctx, target.wsUrl);
        await wsOwner.hello({ token: boot.ownerToken, deviceId: 'dev_owner_rtc' });
        await wsMember.hello({ token: boot.memberToken, deviceId: 'dev_member_rtc' });

        wsOwner.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: 'p2p_call_1',
          to_user_id: boot.memberId,
          to_device_id: 'dev_member_rtc',
          sdp: 'v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111',
        });
        const gotOffer = await wsMember.waitFor(
          (m) => m.frame.channelId === ChannelId.SIGNAL && m.envelope?.data.kind === 'offer',
        );
        assertEqual(gotOffer.envelope?.data.from_user_id, boot.ownerId, 'Server must stamp from_user_id');
        assertEqual(
          gotOffer.envelope?.data.from_device_id,
          'dev_owner_rtc',
          'Server must stamp from_device_id',
        );

        wsMember.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'answer',
          session_ref: 'p2p_call_1',
          to_user_id: boot.ownerId,
          sdp: 'v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111',
        });
        await wsOwner.waitFor((m) => m.envelope?.data.kind === 'answer');

        wsOwner.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'ice_candidate',
          session_ref: 'p2p_call_1',
          to_user_id: boot.memberId,
          candidate: { candidate: 'candidate:1 1 UDP 2122252543 127.0.0.1 54321 typ host', sdp_mid: '0', sdp_mline_index: 0 },
        });
        await wsMember.waitFor((m) => m.envelope?.data.kind === 'ice_candidate');

        wsMember.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'hangup',
          session_ref: 'p2p_call_1',
          to_user_id: boot.ownerId,
        });
        await wsOwner.waitFor((m) => m.envelope?.data.kind === 'hangup');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T1-005',
      featureId: 24,
      tier: 1,
      name: 'Multi-party SFU join, ice_candidate, and sfu_leave track participants and emit call_record on close',
      tags: ['rtc', 'sfu', 'call-record'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const boot = await bootstrapM3Channel(ctx, target);
        const roomRes = await boot.ownerClient.request<{ room_id: string }>(
          'POST',
          '/api/v1/rtc/rooms',
          { body: { conversation_id: boot.conversationId, media_kind: 'audio' } },
        );
        const roomId = roomRes.body.room_id;

        const ws1 = await openM3WsClient(ctx, target.wsUrl);
        const ws2 = await openM3WsClient(ctx, target.wsUrl);
        await ws1.hello({ token: boot.ownerToken, deviceId: 'dev_1' });
        await ws2.hello({ token: boot.memberToken, deviceId: 'dev_2' });

        ws1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: roomId,
          room_id: roomId,
          sdp: 'v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111',
        });
        await ws1.waitFor((m) => m.envelope?.data.kind === 'answer');

        ws2.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: roomId,
          room_id: roomId,
          sdp: 'v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111',
        });
        await ws2.waitFor((m) => m.envelope?.data.kind === 'answer');
        await ws1.waitFor(
          (m) => m.envelope?.data.kind === 'sfu_join' && m.envelope.data.from_user_id === boot.memberId,
        );

        ws2.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_leave',
          session_ref: roomId,
          room_id: roomId,
        });
        await ws1.waitFor(
          (m) => m.envelope?.data.kind === 'sfu_leave' && m.envelope.data.from_user_id === boot.memberId,
        );

        ws1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_leave',
          session_ref: roomId,
          room_id: roomId,
        });
        await Bun.sleep(30);

        const msgs = await boot.ownerClient.request<{
          items: Array<{ kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${boot.conversationId}/messages`);
        assert(
          msgs.body.items.some((m) => m.kind === 'call_record' && m.payload_json.room_id === roomId),
          'Expected call_record message persisted after SFU room closes',
        );
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T2-001',
      featureId: 24,
      tier: 2,
      name: 'Unauthenticated WS sending SIGNAL rtc.signal before ctrl.hello is closed immediately (4002/4003)',
      tags: ['rtc', 'ws', 'auth', 'negative'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost', authWindowMs: 300 });
        const ws = await openM3WsClient(ctx, target.wsUrl);
        ws.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: 'unauth_1',
          to_user_id: 'usr_any',
        });
        const closed = await ws.waitForClose(3000);
        assert(
          closed.code === 4002 || closed.code === 4003,
          `Unauthenticated non-CTRL traffic must close with 4002/4003, got ${closed.code}`,
        );

        // Unauthenticated non-JSON binary frame on SIGNAL must also be rejected with 4002/4003
        const wsBin = await openM3WsClient(ctx, target.wsUrl);
        wsBin.sendRaw(
          encodeFrame({
            channelId: ChannelId.SIGNAL,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 2,
            payload: new Uint8Array([1, 2, 3, 4]),
          }),
        );
        const closedBin = await wsBin.waitForClose(3000);
        assert(
          closedBin.code === 4002 || closedBin.code === 4003,
          `Unauthenticated BINARY_CHUNK on SIGNAL must close with 4002/4003, got ${closedBin.code}`,
        );

        // In mock mode, unauthenticated PING on non-CTRL channel is also rejected immediately (4002)
        if (ctx.mode === 'mock') {
          const wsPing = await openM3WsClient(ctx, target.wsUrl);
          wsPing.sendRaw(
            encodeFrame({
              channelId: ChannelId.SIGNAL,
              frameType: FrameType.PING,
              flags: FrameFlags.NONE,
              reqId: 3,
              payload: new Uint8Array(0),
            }),
          );
          const closedPing = await wsPing.waitForClose(3000);
          assert(
            closedPing.code === 4002 || closedPing.code === 4003,
            `Unauthenticated PING on SIGNAL must close with 4002/4003, got ${closedPing.code}`,
          );
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T2-002',
      featureId: 24,
      tier: 2,
      name: 'Zero-visibility guest cannot create SFU room or sfu_join unwhitelisted conversation',
      tags: ['rtc', 'guest', 'rbac', 'negative'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const boot = await bootstrapM3Channel(ctx, target);

        const guestRoomAttempt = await boot.guestClient.request('POST', '/api/v1/rtc/rooms', {
          body: { conversation_id: boot.hiddenConversationId, media_kind: 'audio' },
        });
        assertProblemDetails(guestRoomAttempt.status, guestRoomAttempt.body, 403, 'forbidden');

        const hiddenRoom = await boot.ownerClient.request<{ room_id: string }>(
          'POST',
          '/api/v1/rtc/rooms',
          { body: { conversation_id: boot.hiddenConversationId, media_kind: 'audio' } },
        );
        assertEqual(hiddenRoom.status, 201, 'Owner room create failed');

        const wsGuest = await openM3WsClient(ctx, target.wsUrl);
        await wsGuest.hello({ token: boot.guestToken, deviceId: 'dev_guest_1' });
        wsGuest.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: 'guest_sneak',
          room_id: hiddenRoom.body.room_id,
          sdp: 'v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111',
        });
        const err = await wsGuest.waitFor((m) => m.envelope?.op === 'ctrl.error');
        assertEqual(err.envelope?.data.code, 'forbidden', 'Guest sfu_join to hidden conv must return forbidden');

        // Guest sending rtc.signal with room_id + to_user_id targeting hidden room must be blocked
        wsGuest.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: 'guest_directed_sneak',
          room_id: hiddenRoom.body.room_id,
          conversation_id: boot.hiddenConversationId,
          to_user_id: boot.ownerId,
          sdp: 'v=0\r\nm=audio 9',
        });
        const errDirected = await wsGuest.waitFor(
          (m) =>
            m.envelope?.op === 'ctrl.error' &&
            String(m.envelope.data.message ?? '').includes('unwhitelisted room'),
        );
        assertEqual(errDirected.envelope?.data.code, 'forbidden', 'Guest directed room signal must return forbidden');

        // Guest sending WS im.send to hiddenConversationId must also be rejected
        wsGuest.sendJson(ChannelId.IM, 'im.send', {
          conversation_id: boot.hiddenConversationId,
          client_msg_id: 'cmsg_guest_sneak',
          body: 'Sneaking via WS im.send',
        });
        const errIm = await wsGuest.waitFor(
          (m) =>
            m.envelope?.op === 'ctrl.error' &&
            String(m.envelope.data.message ?? '').includes('target conversation'),
        );
        assertEqual(errIm.envelope?.data.code, 'forbidden', 'Guest WS im.send to hidden conv must return forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T2-003',
      featureId: 24,
      tier: 2,
      name: 'Unentitled free-tier channel and unauthenticated callers are rejected on GET /rtc/turn-credentials',
      tags: ['rtc', 'turn', 'entitlement', 'negative'],
      requires: ['official', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, {
          target: 'official',
          defaultTurnEntitled: false,
        });
        const boot = await bootstrapM3Channel(ctx, target, { turnEntitled: false });

        const unauth = await target.client.request('GET', '/api/v1/rtc/turn-credentials');
        assertProblemDetails(unauth.status, unauth.body, 401, 'unauthorized');

        const freeTier = await boot.ownerClient.request('GET', '/api/v1/rtc/turn-credentials');
        assertProblemDetails(freeTier.status, freeTier.body, 403, 'turn_not_entitled');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T2-004',
      featureId: 24,
      tier: 2,
      name: 'Cross-channel rtc.signal is blocked and spoofed from_user_id is overwritten server-side',
      tags: ['rtc', 'isolation', 'anti-spoof', 'negative'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'official_cloud' });
        const chnA = await bootstrapM3Channel(ctx, target, { channelId: 'chn_rtc_a' });
        const chnB = await bootstrapM3Channel(ctx, target, { channelId: 'chn_rtc_b' });

        const wsA1 = await openM3WsClient(ctx, target.wsUrl);
        const wsA2 = await openM3WsClient(ctx, target.wsUrl);
        const wsB = await openM3WsClient(ctx, target.wsUrl);
        await wsA1.hello({ token: chnA.memberToken, deviceId: 'dev_a1' });
        await wsA2.hello({ token: chnA.ownerToken, deviceId: 'dev_a2' });
        await wsB.hello({ token: chnB.ownerToken, deviceId: 'dev_b1' });

        // 1. Spoofed from_user_id inside same channel must be overwritten by server
        wsA1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: 'spoof_test',
          from_user_id: 'usr_fake_admin',
          from_device_id: 'dev_fake',
          to_user_id: chnA.ownerId,
          sdp: 'v=0\r\nm=audio 9',
        });
        const relayed = await wsA2.waitFor(
          (m) => m.envelope?.op === 'rtc.signal' && m.envelope.data.session_ref === 'spoof_test',
        );
        assertEqual(
          relayed.envelope?.data.from_user_id,
          chnA.memberId,
          'Server must overwrite spoofed from_user_id',
        );
        assertEqual(
          relayed.envelope?.data.from_device_id,
          'dev_a1',
          'Server must overwrite spoofed from_device_id',
        );

        // 2. Cross-channel target rejected with ctrl.error
        wsA1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: 'cross_test',
          to_user_id: chnB.ownerId,
          sdp: 'v=0\r\nm=audio 9',
        });
        const err = await wsA1.waitFor((m) => m.envelope?.op === 'ctrl.error');
        assertEqual(
          err.envelope?.data.code,
          'forbidden_signal_target',
          'Cross-channel rtc.signal must return forbidden_signal_target',
        );
        await Bun.sleep(30);
        assert(
          !wsB.received.some((m) => m.envelope?.data.session_ref === 'cross_test'),
          'Cross-channel signal leaked to chn_B socket',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F24-T2-005',
      featureId: 24,
      tier: 2,
      name: 'Invalid media_kind, invalid RtcSignalKind, and oversized >4 MiB 16B wire frame are rejected',
      tags: ['rtc', 'boundary', 'wire', 'negative'],
      requires: ['selfhost', 'rtc'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const boot = await bootstrapM3Channel(ctx, target);

        const badKind = await boot.ownerClient.request('POST', '/api/v1/rtc/rooms', {
          body: { conversation_id: boot.conversationId, media_kind: '4k_dolby' },
        });
        assertProblemDetails(badKind.status, badKind.body, 400, 'validation_error');

        const ws = await openM3WsClient(ctx, target.wsUrl);
        await ws.hello({ token: boot.ownerToken, deviceId: 'dev_bva' });

        // Invalid enum kind ("ice" instead of "ice_candidate")
        ws.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'ice',
          session_ref: 'bad_kind',
          to_user_id: boot.memberId,
        });
        const err = await ws.waitFor((m) => m.envelope?.op === 'ctrl.error');
        assertEqual(err.envelope?.data.code, 'invalid_rtc_signal_kind', 'Expected invalid_rtc_signal_kind');

        // Real 16 + 4_194_305 byte (> 4 MiB) frame -> 4002 close with reason 'frame_too_large'
        const oversizedFrame = new Uint8Array(16 + MAX_PAYLOAD_BYTES + 1);
        const view = new DataView(oversizedFrame.buffer);
        view.setUint8(0, 0x44);
        view.setUint8(1, 0x01);
        view.setUint8(2, ChannelId.SIGNAL);
        view.setUint8(3, FrameType.JSON_EVENT);
        view.setUint16(4, FrameFlags.NONE, false);
        view.setUint16(6, 0, false);
        view.setUint32(8, 99, false);
        view.setUint32(12, MAX_PAYLOAD_BYTES + 1, false);
        ws.sendRaw(oversizedFrame);

        const closed = await ws.waitForClose(3000);
        assertEqual(closed.code, 4002, 'Oversized >4 MiB frame must trigger 4002 close');
        assertEqual(closed.reason, 'frame_too_large', 'Expected frame_too_large close reason');

        // Exact 4 MiB (4_194_304 byte) rtc.signal payload -> handled cleanly (ctrl.error frame_too_large after stamping, no server crash)
        const wsExact = await openM3WsClient(ctx, target.wsUrl);
        const wsPeer = await openM3WsClient(ctx, target.wsUrl);
        await wsExact.hello({ token: boot.ownerToken, deviceId: 'dev_exact_1' });
        await wsPeer.hello({ token: boot.memberToken, deviceId: 'dev_exact_2' });

        const exactEnvelopePrefix = `{"op":"rtc.signal","data":{"kind":"ice_candidate","session_ref":"exact_4m","to_user_id":"${boot.memberId}","sdp":"`;
        const exactSuffix = '"}}';
        const exactPadLen =
          MAX_PAYLOAD_BYTES - Buffer.byteLength(exactEnvelopePrefix + exactSuffix, 'utf8');
        const exactPayload = Buffer.from(
          exactEnvelopePrefix + 'a'.repeat(exactPadLen) + exactSuffix,
          'utf8',
        );
        assertEqual(exactPayload.byteLength, MAX_PAYLOAD_BYTES, 'Exact 4 MiB payload length mismatch');
        wsExact.sendRaw(
          encodeFrame({
            channelId: ChannelId.SIGNAL,
            frameType: FrameType.JSON_EVENT,
            flags: FrameFlags.NONE,
            reqId: 100,
            payload: exactPayload,
          }),
        );
        const exactErr = await wsExact.waitFor((m) => m.envelope?.op === 'ctrl.error');
        assertEqual(
          exactErr.envelope?.data.code,
          'frame_too_large',
          'Exact 4 MiB rtc.signal overflowing on server stamp must return ctrl.error frame_too_large cleanly',
        );

        // Near-4 MiB payload within outbound stamped cap relays cleanly to peer
        wsExact.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'ice_candidate',
          session_ref: 'near_4m_ok',
          to_user_id: boot.memberId,
          sdp: 'b'.repeat(MAX_PAYLOAD_BYTES - 512),
        });
        const relayed = await wsPeer.waitFor(
          (m) => m.envelope?.op === 'rtc.signal' && m.envelope.data.session_ref === 'near_4m_ok',
        );
        assertEqual(relayed.envelope?.data.from_user_id, boot.ownerId, 'Near-4 MiB relay must stamp sender');

        // Verify server remains healthy after malformed/oversized client frame
        const health = await target.client.request('GET', '/api/v1/health');
        assertEqual(health.status, 200, 'Server must remain healthy after rejecting oversized frame');

        // Also test invalid magic byte frame
        const ws2 = await openM3WsClient(ctx, target.wsUrl);
        ws2.sendRaw(encodeFrame({ magic: 0x99, channelId: ChannelId.CTRL, frameType: FrameType.PING, flags: 0, reqId: 1, payload: new Uint8Array(0) }));
        const closed2 = await ws2.waitForClose(3000);
        assertEqual(closed2.code, 4002, 'Bad magic byte must close with 4002');
      },
    }),
  );
}
