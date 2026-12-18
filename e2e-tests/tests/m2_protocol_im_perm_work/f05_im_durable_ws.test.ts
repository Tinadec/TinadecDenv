import { ChannelId, FrameFlags, FrameType } from '../../src/helpers/ws_frame.ts';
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
      id: 'E2E-M2-F05-T1-001',
      featureId: 5,
      tier: 1,
      name: 'im.send persists messages with monotonic seq 1..3 and msg_* ACK',
      tags: ['ws', 'im', 'send'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_im_1' });

        for (let expectedSeq = 1; expectedSeq <= 3; expectedSeq++) {
          const reqId = ws.sendJson(
            ChannelId.IM,
            'im.send',
            {
              client_msg_id: genClientId('cmsg_'),
              conversation_id: target.generalConversationId,
              kind: 'text',
              body: `hello ${expectedSeq}`,
            },
            { flags: FrameFlags.EXPECT_ACK },
          );
          const ack = await ws.waitAck(reqId);
          assertEqual(ack.frame.flags & FrameFlags.ERROR, 0, 'im.send ACK error flag must be 0');
          const d = ack.envelope?.data ?? {};
          assert(String(d.message_id).startsWith('msg_'), 'message_id must have msg_ prefix');
          assertEqual(d.seq, expectedSeq, 'seq must increment monotonically');
          assertEqual(d.conversation_id, target.generalConversationId, 'conversation_id matches');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T1-002',
      featureId: 5,
      tier: 1,
      name: 'Connected peer receives im.event (message.created) matching persisted MessageDto',
      tags: ['ws', 'im', 'fanout'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const peer = await target.seedMember('usr_f05_peer', 'member');

        const wsOwner = await M2WsClient.connect(ctx, target.wsUrl);
        const wsPeer = await M2WsClient.connect(ctx, target.wsUrl);
        await wsOwner.hello({ token: target.ownerToken, deviceId: 'dev_im_owner' });
        await wsPeer.hello({ token: peer.token, deviceId: 'dev_im_peer' });

        const clientMsgId = genClientId('cmsg_');
        const reqId = wsOwner.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: clientMsgId,
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'broadcast hello',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await wsOwner.waitAck(reqId);
        const ev = await wsPeer.waitOp('im.event');
        assertEqual(ev.envelope?.data.event_kind, 'message.created', 'event_kind must be message.created');
        assertEqual(ev.envelope?.data.seq, ack.envelope?.data.seq, 'seq matches ACK');
        const msg = ev.envelope?.data.message as Record<string, unknown>;
        assertEqual(msg.id, ack.envelope?.data.message_id, 'message.id matches ACK');
        assertEqual(msg.body_text, 'broadcast hello', 'body_text matches');
        assertEqual(msg.client_msg_id, clientMsgId, 'client_msg_id matches');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T1-003',
      featureId: 5,
      tier: 1,
      name: 'Duplicate im.send with identical client_msg_id deduplicates idempotently without incrementing seq',
      tags: ['ws', 'im', 'idempotency'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_im_dedup' });

        const cmsgId = genClientId('cmsg_');
        const req1 = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: cmsgId,
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'idempotent payload',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack1 = await ws.waitAck(req1);

        const req2 = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: cmsgId,
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'idempotent payload',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack2 = await ws.waitAck(req2);

        assertEqual(ack2.envelope?.data.message_id, ack1.envelope?.data.message_id, 'Same message_id');
        assertEqual(ack2.envelope?.data.seq, ack1.envelope?.data.seq, 'Same seq');
        assertEqual(ack2.envelope?.data.deduplicated, true, 'deduplicated=true on retry');

        const hist = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assertEqual(hist.body.items.length, 1, 'Only 1 message stored in history');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T1-004',
      featureId: 5,
      tier: 1,
      name: 'im.read_ack updates read_seq monotonically and syncs across active user devices',
      tags: ['ws', 'im', 'read_ack', 'sync'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const wsA = await M2WsClient.connect(ctx, target.wsUrl);
        const wsB = await M2WsClient.connect(ctx, target.wsUrl);
        await wsA.hello({ token: target.ownerToken, deviceId: 'dev_sync_A' });
        await wsB.hello({ token: target.ownerToken, deviceId: 'dev_sync_B' });

        for (let i = 0; i < 3; i++) {
          const r = wsA.sendJson(
            ChannelId.IM,
            'im.send',
            {
              client_msg_id: genClientId('cmsg_'),
              conversation_id: target.generalConversationId,
              kind: 'text',
              body: `m${i}`,
            },
            { flags: FrameFlags.EXPECT_ACK },
          );
          await wsA.waitAck(r);
        }

        const ackReq = wsA.sendJson(
          ChannelId.IM,
          'im.read_ack',
          { conversation_id: target.generalConversationId, read_seq: 3 },
          { flags: FrameFlags.EXPECT_ACK },
        );
        await wsA.waitAck(ackReq);

        const synced = await wsB.waitOp('im.read_ack');
        assertEqual(synced.envelope?.data.read_seq, 3, 'Device B receives synced read_seq=3');

        // Sending lower read_seq=1 must not regress read_seq
        const regReq = wsA.sendJson(
          ChannelId.IM,
          'im.read_ack',
          { conversation_id: target.generalConversationId, read_seq: 1 },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const regAck = await wsA.waitAck(regReq);
        assertEqual(regAck.envelope?.data.read_seq, 3, 'read_seq must remain monotonic (>=3)');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T1-005',
      featureId: 5,
      tier: 1,
      name: 'Message edit, recall, and reaction toggle emit im.event updates to peers',
      tags: ['im', 'edit', 'recall', 'reaction'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const peer = await target.seedMember('usr_f05_obs', 'member');
        const wsPeer = await M2WsClient.connect(ctx, target.wsUrl);
        await wsPeer.hello({ token: peer.token, deviceId: 'dev_obs' });

        const post = await sendImMessage(ctx, target, { body: 'original' });
        const msgId = post.messageId;
        await wsPeer.waitOp('im.event'); // message.created

        const edit = await target.ownerClient.request('PATCH', `/api/v1/messages/${msgId}`, {
          body: { body_text: 'edited text' },
        });
        assertEqual(edit.status, 200, 'Edit failed');
        const evEdit = await wsPeer.waitOp('im.event');
        assertEqual(evEdit.envelope?.data.event_kind, 'message.updated', 'message.updated event');
        assertEqual((evEdit.envelope?.data.message as Record<string, unknown>).body_text, 'edited text', 'Edited body');

        const react = await peer.client.request('POST', `/api/v1/messages/${msgId}/reactions`, {
          body: { emoji: '👍' },
        });
        assertEqual(react.status, 200, 'Reaction failed');
        const evReact = await wsPeer.waitOp('im.event');
        assertEqual(evReact.envelope?.data.event_kind, 'reaction.toggled', 'reaction.toggled event');
        const reaction = evReact.envelope?.data.reaction as { added: boolean; counts: Record<string, number> };
        assertEqual(reaction.added, true, 'Reaction added');
        assertEqual(reaction.counts['👍'], 1, 'Reaction count=1');

        const recall = await target.ownerClient.request('POST', `/api/v1/messages/${msgId}/recall`, {
          body: {},
        });
        assertEqual(recall.status, 200, 'Recall failed');
        const evRecall = await wsPeer.waitOp('im.event');
        assertEqual(evRecall.envelope?.data.event_kind, 'message.recalled', 'message.recalled event');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T2-001',
      featureId: 5,
      tier: 2,
      name: 'im.send targeting non-existent conversation_id returns ERROR ACK',
      tags: ['ws', 'im', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_im_missing_conv' });

        const reqId = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: 'cnv_does_not_exist',
            kind: 'text',
            body: 'hello nowhere',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Missing conversation must return ERROR ACK');
        assertEqual(ack.envelope?.data.code, 'conversation_not_found', 'Error code matches');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T2-002',
      featureId: 5,
      tier: 2,
      name: 'im.send with empty client_msg_id or invalid message kind returns ERROR ACK',
      tags: ['ws', 'im', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_im_bad_msg' });

        const r1 = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: '',
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'empty id',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a1 = await ws.waitAck(r1);
        assert((a1.frame.flags & FrameFlags.ERROR) !== 0, 'Empty client_msg_id must error');

        const r2 = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'bogus_kind',
            body: 'bad kind',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const a2 = await ws.waitAck(r2);
        assert((a2.frame.flags & FrameFlags.ERROR) !== 0, 'Invalid MessageKind must error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T2-003',
      featureId: 5,
      tier: 2,
      name: 'Unauthorized guest without conversation visibility rejected on im.send and im.read_ack',
      tags: ['ws', 'im', 'guest', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f05_guest', 'guest');
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: guest.token, deviceId: 'dev_guest_im' });

        const rSend = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'unauthorized send',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const aSend = await ws.waitAck(rSend);
        assert((aSend.frame.flags & FrameFlags.ERROR) !== 0, 'Guest send must error');
        assertEqual(aSend.envelope?.data.code, 'forbidden', 'Code must be forbidden');

        const rRead = ws.sendJson(
          ChannelId.IM,
          'im.read_ack',
          { conversation_id: target.generalConversationId, read_seq: 1 },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const aRead = await ws.waitAck(rRead);
        assert((aRead.frame.flags & FrameFlags.ERROR) !== 0, 'Guest read_ack must error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T2-004',
      featureId: 5,
      tier: 2,
      name: 'Plain member cannot edit or recall another user message (403 forbidden)',
      tags: ['im', 'permissions', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f05_m2', 'member');
        const post = await sendImMessage(ctx, target, { body: 'owner msg' });

        const editRes = await member.client.request('PATCH', `/api/v1/messages/${post.messageId}`, {
          body: { body_text: 'hijacked' },
        });
        assertEqual(editRes.status, 403, 'Member editing owner message must return 403');

        const recallRes = await member.client.request('POST', `/api/v1/messages/${post.messageId}/recall`, {
          body: {},
        });
        assertEqual(recallRes.status, 403, 'Member recalling owner message must return 403');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F05-T2-005',
      featureId: 5,
      tier: 2,
      name: 'im.send in READONLY_EXPIRED state returns readonly_expired ERROR ACK while reads remain open',
      tags: ['ws', 'im', 'readonly_expired', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        assert(target.mock, 'mock required to toggle readonly_expired');
        await sendImMessage(ctx, target, { body: 'before expiry' });

        target.mock.setReadonlyExpired(true);

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_ro' });
        const reqId = ws.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'blocked write',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Must set ERROR flag');
        assertEqual(ack.envelope?.data.code, 'readonly_expired', 'Must return readonly_expired');

        const readRes = await target.ownerClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assertEqual(readRes.status, 200, 'Reads must continue working in readonly_expired');
        assertEqual(readRes.body.items.length, 1, 'Existing message readable');
      },
    }),
  );
}
