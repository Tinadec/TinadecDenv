import { sha256Hex } from '../../src/helpers/ed25519.ts';
import { ChannelId, FrameFlags } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  M2WsClient,
  resolveM2Target,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T1-001',
      featureId: 8,
      tier: 1,
      name: 'signal.typing broadcasts server-stamped user_id and 5s default TTL without DB persistence',
      tags: ['signal', 'typing', 'volatile'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const peer = await target.seedMember('usr_f08_p1', 'member');
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws1.hello({ token: target.ownerToken, deviceId: 'dev_sig1' });
        await ws2.hello({ token: peer.token, deviceId: 'dev_sig2' });

        ws1.sendJson(ChannelId.SIGNAL, 'signal.typing', {
          conversation_id: target.generalConversationId,
          user_id: 'usr_spoofed_attempt', // server must overwrite with ownerUserId
          is_typing: true,
        });

        const ev = await ws2.waitOp('signal.typing');
        assertEqual(ev.envelope?.data.user_id, target.ownerUserId, 'Server stamps authenticated user_id');
        assertEqual(ev.envelope?.data.is_typing, true, 'is_typing=true');
        assertEqual(ev.envelope?.data.ttl_ms, 5000, 'Default TTL is 5000ms');

        const hist = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assertEqual(hist.body.items.length, 0, 'Typing signal never persisted in DB');

        if (target.mock) {
          assertEqual(target.mock.getActiveTypingCount(target.generalConversationId), 1, 'Typing state active');
          target.mock.setSimulatedNowMs(target.mock.getNowMs() + 5001);
          assertEqual(target.mock.getActiveTypingCount(target.generalConversationId), 0, 'Typing state expired after 5s TTL');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T1-002',
      featureId: 8,
      tier: 1,
      name: 'signal.presence broadcasts user, device, and agent status updates across channel peers',
      tags: ['signal', 'presence'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const peer = await target.seedMember('usr_f08_p2', 'member');
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'PresDev', os_platform: 'windows' },
        });
        const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'pres_agent',
            handle: 'pres_agent',
            display_name: 'PresAgent',
          },
        });

        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws1.hello({ token: target.ownerToken, deviceId: dev.body.id, deviceRole: 'worker' });
        await ws2.hello({ token: peer.token, deviceId: 'dev_peer_pres' });

        ws1.sendJson(ChannelId.SIGNAL, 'signal.presence', {
          subject_kind: 'user',
          subject_id: target.ownerUserId,
          status: 'busy',
          status_text: 'In deep review',
        });
        const pUser = await ws2.waitOp('signal.presence');
        assertEqual(pUser.envelope?.data.subject_kind, 'user', 'user presence');
        assertEqual(pUser.envelope?.data.status, 'busy', 'status=busy');

        ws1.sendJson(ChannelId.SIGNAL, 'signal.presence', {
          subject_kind: 'agent',
          subject_id: agt.body.id,
          status: 'online',
        });
        const pAgent = await ws2.waitOp('signal.presence');
        assertEqual(pAgent.envelope?.data.subject_kind, 'agent', 'agent presence');
        assertEqual(pAgent.envelope?.data.subject_id, agt.body.id, 'agent_id matches');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T1-003',
      featureId: 8,
      tier: 1,
      name: 'rtc.signal forwards offer -> answer -> ice_candidate -> hangup between peers',
      tags: ['signal', 'rtc', 'webrtc'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const callee = await target.seedMember('usr_f08_callee', 'member');
        const wsCaller = await M2WsClient.connect(ctx, target.wsUrl);
        const wsCallee = await M2WsClient.connect(ctx, target.wsUrl);
        await wsCaller.hello({ token: target.ownerToken, deviceId: 'dev_caller' });
        await wsCallee.hello({ token: callee.token, deviceId: 'dev_callee' });

        const sessionRef = 'rtc_ses_001';
        wsCaller.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: sessionRef,
          to_user_id: callee.userId,
          sdp: 'v=0\r\no=- 123 2 IN IP4 127.0.0.1\r\n',
        });
        const offer = await wsCallee.waitOp('rtc.signal');
        assertEqual(offer.envelope?.data.kind, 'offer', 'Offer received');
        assertEqual(offer.envelope?.data.from_user_id, target.ownerUserId, 'Server stamped from_user_id');

        wsCallee.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'answer',
          session_ref: sessionRef,
          to_user_id: target.ownerUserId,
          sdp: 'v=0\r\no=- 456 2 IN IP4 127.0.0.1\r\n',
        });
        const answer = await wsCaller.waitOp('rtc.signal');
        assertEqual(answer.envelope?.data.kind, 'answer', 'Answer received');

        wsCaller.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'ice_candidate',
          session_ref: sessionRef,
          to_user_id: callee.userId,
          candidate: { candidate: 'candidate:1 1 UDP 2122252543 127.0.0.1 50000 typ host', sdp_mid: '0', sdp_mline_index: 0 },
        });
        const ice = await wsCallee.waitOp('rtc.signal');
        assertEqual(ice.envelope?.data.kind, 'ice_candidate', 'ICE candidate received');

        wsCaller.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'hangup',
          session_ref: sessionRef,
          to_user_id: callee.userId,
        });
        const hangup = await wsCallee.waitOp('rtc.signal');
        assertEqual(hangup.envelope?.data.kind, 'hangup', 'Hangup received');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T1-004',
      featureId: 8,
      tier: 1,
      name: 'rtc.signal forwards p2p_file_offer and p2p_file_accept with 256 KiB chunk metadata',
      tags: ['signal', 'rtc', 'p2p'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const peer = await target.seedMember('usr_f08_p2p', 'member');
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws1.hello({ token: target.ownerToken, deviceId: 'dev_p2p_1' });
        await ws2.hello({ token: peer.token, deviceId: 'dev_p2p_2' });

        const hash = sha256Hex('artifact-bytes');
        ws1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'p2p_file_offer',
          session_ref: 'p2p_ref_1',
          to_user_id: peer.userId,
          to_device_id: 'dev_p2p_2',
          file_offer: {
            transfer_id: 'xfer_001',
            file_name: 'release.zip',
            mime_type: 'application/zip',
            size_bytes: 524288,
            sha256_hex: hash,
            chunk_size_bytes: 262144,
            chunk_count: 2,
          },
        });
        const offer = await ws2.waitOp('rtc.signal');
        assertEqual(offer.envelope?.data.kind, 'p2p_file_offer', 'p2p_file_offer forwarded');
        const fo = offer.envelope?.data.file_offer as Record<string, unknown>;
        assertEqual(fo.chunk_size_bytes, 262144, '256 KiB chunk size preserved');

        ws2.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'p2p_file_accept',
          session_ref: 'p2p_ref_1',
          to_user_id: target.ownerUserId,
          to_device_id: 'dev_p2p_1',
        });
        const accept = await ws1.waitOp('rtc.signal');
        assertEqual(accept.envelope?.data.kind, 'p2p_file_accept', 'p2p_file_accept forwarded');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T1-005',
      featureId: 8,
      tier: 1,
      name: 'Closing WS client emits volatile offline signal.presence notification to peers',
      tags: ['signal', 'presence', 'disconnect'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const peer = await target.seedMember('usr_f08_disc', 'member');
        const wsObserver = await M2WsClient.connect(ctx, target.wsUrl);
        await wsObserver.hello({ token: target.ownerToken, deviceId: 'dev_obs_disc' });

        const wsPeer = await M2WsClient.connect(ctx, target.wsUrl);
        await wsPeer.hello({ token: peer.token, deviceId: 'dev_peer_disc' });

        wsPeer.close();
        const ev = await wsObserver.waitFrame(
          (m) =>
            m.envelope?.op === 'signal.presence' &&
            m.envelope?.data.subject_id === peer.userId &&
            m.envelope?.data.status === 'offline',
        );
        assertEqual(ev.envelope?.data.status, 'offline', 'Peer disconnect emits offline presence');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T2-001',
      featureId: 8,
      tier: 2,
      name: 'signal.typing to unauthorized conversation rejected and not broadcast',
      tags: ['signal', 'typing', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f08_g1', 'guest');
        const wsOwner = await M2WsClient.connect(ctx, target.wsUrl);
        const wsGuest = await M2WsClient.connect(ctx, target.wsUrl);
        await wsOwner.hello({ token: target.ownerToken, deviceId: 'dev_o_sig' });
        await wsGuest.hello({ token: guest.token, deviceId: 'dev_g_sig' });

        const reqId = wsGuest.sendJson(
          ChannelId.SIGNAL,
          'signal.typing',
          { conversation_id: target.generalConversationId, is_typing: true },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await wsGuest.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Unauthorized guest typing rejected');
        await wsOwner.expectNoFrame((m) => m.envelope?.op === 'signal.typing', 150);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T2-002',
      featureId: 8,
      tier: 2,
      name: 'signal.presence with invalid status or spoofed subject_id is rejected',
      tags: ['signal', 'presence', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f08_spoofer', 'member');
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: member.token, deviceId: 'dev_spoofer' });

        const r1 = ws.sendJson(
          ChannelId.SIGNAL,
          'signal.presence',
          { subject_kind: 'user', subject_id: member.userId, status: 'invisible_invalid' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a1 = await ws.waitAck(r1);
        assert((a1.frame.flags & FrameFlags.ERROR) !== 0, 'Invalid presence status rejected');

        const r2 = ws.sendJson(
          ChannelId.SIGNAL,
          'signal.presence',
          { subject_kind: 'user', subject_id: target.ownerUserId, status: 'offline' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a2 = await ws.waitAck(r2);
        assert((a2.frame.flags & FrameFlags.ERROR) !== 0, 'Spoofing owner presence rejected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T2-003',
      featureId: 8,
      tier: 2,
      name: 'rtc.signal with unknown kind or missing session_ref rejected',
      tags: ['signal', 'rtc', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_bad_rtc' });

        const r1 = ws.sendJson(
          ChannelId.SIGNAL,
          'rtc.signal',
          { kind: 'bad_kind', session_ref: 's1' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a1 = await ws.waitAck(r1);
        assert((a1.frame.flags & FrameFlags.ERROR) !== 0, 'Unknown rtc.signal kind rejected');

        const r2 = ws.sendJson(
          ChannelId.SIGNAL,
          'rtc.signal',
          { kind: 'offer', session_ref: '' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a2 = await ws.waitAck(r2);
        assert((a2.frame.flags & FrameFlags.ERROR) !== 0, 'Empty session_ref rejected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T2-004',
      featureId: 8,
      tier: 2,
      name: 'rtc.signal targeting external/non-member user or unauthorized conversation is blocked',
      tags: ['signal', 'rtc', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f08_g2', 'guest');
        const wsGuest = await M2WsClient.connect(ctx, target.wsUrl);
        await wsGuest.hello({ token: guest.token, deviceId: 'dev_g2_rtc' });

        const r1 = wsGuest.sendJson(
          ChannelId.SIGNAL,
          'rtc.signal',
          {
            kind: 'offer',
            session_ref: 's_unauth',
            conversation_id: target.generalConversationId,
            to_user_id: target.ownerUserId,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a1 = await wsGuest.waitAck(r1);
        assert((a1.frame.flags & FrameFlags.ERROR) !== 0, 'Guest signaling in restricted conv blocked');

        const wsOwner = await M2WsClient.connect(ctx, target.wsUrl);
        await wsOwner.hello({ token: target.ownerToken, deviceId: 'dev_o_ext' });
        const r2 = wsOwner.sendJson(
          ChannelId.SIGNAL,
          'rtc.signal',
          { kind: 'offer', session_ref: 's_ext', to_user_id: 'usr_nonmember_external' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a2 = await wsOwner.waitAck(r2);
        assert((a2.frame.flags & FrameFlags.ERROR) !== 0, 'Signaling non-member target blocked');

        // Member signaling zero-visibility guest by to_device_id without conversation_id must be blocked (NEW-A5)
        const r3 = wsOwner.sendJson(
          ChannelId.SIGNAL,
          'rtc.signal',
          { kind: 'offer', session_ref: 's_guest_dev_bypass', to_device_id: 'dev_g2_rtc', sdp: 'v=0' },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a3 = await wsOwner.waitAck(r3);
        assert((a3.frame.flags & FrameFlags.ERROR) !== 0, 'Signaling guest by to_device_id without conv blocked');
        assertEqual(a3.envelope?.data.code, 'forbidden', 'to_device_id guest block code=forbidden');
        await wsGuest.expectNoFrame((m) => m.envelope?.op === 'rtc.signal', 150);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F08-T2-005',
      featureId: 8,
      tier: 2,
      name: 'signal.* events are never replayed during ctrl.hello after_seq or exec_cursor catch-up',
      tags: ['signal', 'reconnect', 'volatile'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws1.hello({ token: target.ownerToken, deviceId: 'dev_sig_emit' });
        ws1.sendJson(ChannelId.SIGNAL, 'signal.typing', {
          conversation_id: target.generalConversationId,
          is_typing: true,
        });
        ws1.sendJson(ChannelId.SIGNAL, 'signal.presence', {
          subject_kind: 'user',
          subject_id: target.ownerUserId,
          status: 'away',
        });

        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        await ws2.hello({
          token: target.ownerToken,
          deviceId: 'dev_sig_reconn',
          subscriptions: [{ conversation_id: target.generalConversationId, after_seq: 0 }],
          execCursor: 0,
        });
        await ws2.expectNoFrame(
          (m) =>
            m.envelope?.op === 'signal.typing' ||
            m.envelope?.op === 'signal.presence' ||
            m.envelope?.op === 'rtc.signal',
          180,
        );
      },
    }),
  );
}
