import { assertProblemDetails } from '../../src/helpers/http.ts';
import { ChannelId } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapM3Channel,
  openM3WsClient,
  requireMockHarness,
  resolveM3ChannelTarget,
  signGithubWebhook,
  signLarkWebhook,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T3-001',
      featureId: 23,
      tier: 3,
      name: 'Pairwise (#23 + Work/Exec): Work item -> SCM issue -> GitHub PR/CI webhooks emit exec.work_updated (scm.synced)',
      tags: ['pairwise', 'scm', 'work', 'ws'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const ws = await openM3WsClient(ctx, target.wsUrl);
        await ws.hello({ token: boot.ownerToken, deviceId: 'dev_exec_watch' });

        const connRes = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: `${target.url}/mock-ext/scm/github`,
            repo_full_name: 'Tinadec/PairwiseRepo',
            access_token: 'ghp_pw_1',
          },
        });
        const scmId = connRes.body.connection.id;
        const secret = connRes.body.webhook_secret;

        const wiRes = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Pairwise SCM Work Item',
            create_scm_issue: true,
            scm_connection_id: scmId,
            source_conversation_id: boot.conversationId,
          },
        });
        assertEqual(wiRes.status, 201, 'Work item create failed');

        const prBody = JSON.stringify({
          action: 'opened',
          pull_request: {
            number: 51,
            title: `Fix ${wiRes.body.id}`,
            html_url: 'https://github.com/Tinadec/PairwiseRepo/pull/51',
            merged: false,
          },
        });
        await target.client.request('POST', `/api/v1/webhooks/scm/github/${scmId}`, {
          rawBody: prBody,
          headers: {
            'Content-Type': 'application/json',
            'X-GitHub-Event': 'pull_request',
            'X-Hub-Signature-256': signGithubWebhook(secret, prBody),
          },
        });

        const wsEv = await ws.waitFor(
          (m) =>
            m.frame.channelId === ChannelId.EXEC &&
            m.envelope?.op === 'exec.work_updated' &&
            m.envelope.data.change_kind === 'scm.synced',
        );
        assertEqual(wsEv.envelope?.data.work_item_id, wiRes.body.id, 'exec.work_updated work_item_id mismatch');

        const views = await boot.ownerClient.request<{
          scm_links: Array<{ work_item_id: string; link_kind: string; external_number: number }>;
        }>('GET', '/api/v1/work/views/query');
        assert(
          views.body.scm_links.some(
            (l) => l.work_item_id === wiRes.body.id && l.link_kind === 'pull_request' && l.external_number === 51,
          ),
          'Expected linked PR #51 in work views query',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T3-002',
      featureId: 24,
      tier: 3,
      name: 'Pairwise (#24 + Wire): Entitled TURN creds + P2P file offer/accept + SFU unexpected WS disconnect cleanup',
      tags: ['pairwise', 'rtc', 'p2p-file', 'sfu'],
      requires: ['official', 'selfhost', 'rtc'],
      async run(ctx) {
        const officialTarget = await resolveM3ChannelTarget(ctx, {
          target: 'official',
          defaultTurnEntitled: true,
        });
        const offBoot = await bootstrapM3Channel(ctx, officialTarget, { turnEntitled: true });
        const turnRes = await offBoot.ownerClient.request<{
          ice_servers: Array<{ username?: string }>;
        }>('GET', '/api/v1/rtc/turn-credentials');
        assertEqual(turnRes.status, 200, 'TURN fetch failed');
        assert(turnRes.body.ice_servers.some((s) => Boolean(s.username)), 'Expected TURN creds');

        const shTarget = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const shBoot = await bootstrapM3Channel(ctx, shTarget);

        const ws1 = await openM3WsClient(ctx, shTarget.wsUrl);
        const ws2 = await openM3WsClient(ctx, shTarget.wsUrl);
        await ws1.hello({ token: shBoot.ownerToken, deviceId: 'dev_p2p_1' });
        await ws2.hello({ token: shBoot.memberToken, deviceId: 'dev_p2p_2' });

        // P2P file offer & accept over ChannelId.SIGNAL
        ws1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'p2p_file_offer',
          session_ref: 'file_xfer_1',
          to_user_id: shBoot.memberId,
          file_offer: {
            transfer_id: 'xfer_01',
            file_name: 'build.zip',
            mime_type: 'application/zip',
            size_bytes: 524288,
            sha256_hex: 'a'.repeat(64),
            chunk_size_bytes: 262144,
            chunk_count: 2,
          },
        });
        const gotOffer = await ws2.waitFor(
          (m) => m.envelope?.op === 'rtc.signal' && m.envelope.data.kind === 'p2p_file_offer',
        );
        assertEqual(gotOffer.envelope?.data.from_user_id, shBoot.ownerId, 'Expected stamped sender');

        ws2.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'p2p_file_accept',
          session_ref: 'file_xfer_1',
          to_user_id: shBoot.ownerId,
        });
        await ws1.waitFor((m) => m.envelope?.data.kind === 'p2p_file_accept');

        // SFU room join -> unexpected ws2 disconnect -> ws1 notified of sfu_leave & room cleaned up
        const roomRes = await shBoot.ownerClient.request<{ room_id: string }>(
          'POST',
          '/api/v1/rtc/rooms',
          { body: { conversation_id: shBoot.conversationId, media_kind: 'audio' } },
        );
        const roomId = roomRes.body.room_id;

        ws1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: roomId,
          room_id: roomId,
          sdp: 'v=0\r\nm=audio 9',
        });
        await ws1.waitFor((m) => m.envelope?.data.kind === 'answer');

        ws2.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: roomId,
          room_id: roomId,
          sdp: 'v=0\r\nm=audio 9',
        });
        await ws2.waitFor((m) => m.envelope?.data.kind === 'answer');

        // Closing an unrelated idle WS device for owner must NOT evict owner's active SFU device
        const ws1Idle = await openM3WsClient(ctx, shTarget.wsUrl);
        await ws1Idle.hello({ token: shBoot.ownerToken, deviceId: 'dev_p2p_idle' });
        ws1Idle.close();
        await Bun.sleep(25);

        const harness = requireMockHarness(shTarget, 'selfhost', 'Requires room participant state check');
        const roomBeforeLeave = harness.getRtcRoom(shBoot.channelId, roomId)!;
        assert(
          roomBeforeLeave.participants.has(shBoot.ownerId),
          'Closing an unrelated idle WS device must NOT evict active SFU participant',
        );

        ws2.close();
        const leaveNotice = await ws1.waitFor(
          (m) => m.envelope?.data.kind === 'sfu_leave' && m.envelope.data.from_user_id === shBoot.memberId,
        );
        assertEqual(leaveNotice.envelope?.data.room_id, roomId, 'Expected sfu_leave on WS drop');

        const room = harness.getRtcRoom(shBoot.channelId, roomId)!;
        assert(!room.participants.has(shBoot.memberId), 'Disconnected member must be removed from room');

        // Unexpected WS disconnect of last SFU participant must close room and emit call_record
        ws1.close();
        await Bun.sleep(30);
        assert(room.closed_at !== null, 'Room must be closed when last participant disconnects');
        const msgs = await shBoot.ownerClient.request<{
          items: Array<{ kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${shBoot.conversationId}/messages`);
        assert(
          msgs.body.items.some((m) => m.kind === 'call_record' && m.payload_json.room_id === roomId),
          'Unexpected WS disconnect of last SFU participant must emit call_record',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T3-003',
      featureId: 25,
      tier: 3,
      name: 'Pairwise (#25 + Exec): High-risk approval triggers 30s SMTP -> email approve blocked -> UI approve emits exec.approval_decided',
      tags: ['pairwise', 'notify', 'email', 'approval'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target, { ownerEmail: 'approver@tinadec.local' });

        await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            smtp_password: 'pw',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'webhook',
            inbound_webhook_secret: 'whsec_apr_pw',
          },
        });

        const wsOwner = await openM3WsClient(ctx, target.wsUrl);
        await wsOwner.hello({ token: boot.ownerToken, deviceId: 'dev_approver_ui' });

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock approval & clock');
        const apr = harness.seedApproval({
          channelId: boot.channelId,
          conversationId: boot.conversationId,
          toolName: 'fs.write',
          riskLevel: 'high',
          eligibleApproverIds: [boot.ownerId],
        });

        harness.advanceClockMs(31_000);
        assertEqual(harness.flushEscalations(), 1, '30s approval SMTP should fire');
        const mail = harness.mockSmtpOutbox[0]!;

        // Attempt email approval -> blocked
        const blocked = await target.client.request('POST', '/api/v1/webhooks/email/inbound', {
          headers: { 'X-Inbound-Secret': 'whsec_apr_pw' },
          body: {
            from: 'approver@tinadec.local',
            to: mail.reply_to,
            message_id: '<apr-block-pw@mail>',
            text: 'approve',
          },
        });
        assertProblemDetails(blocked.status, blocked.body, 403, 'email_approval_forbidden');
        assertEqual(harness.getApproval(boot.channelId, apr.id)!.status, 'pending', 'Must stay pending');

        // Authenticated owner approves via API -> exec.approval_decided delivered over WS
        const okApprove = await boot.ownerClient.request<{ decision: string }>(
          'POST',
          `/api/v1/exec/approvals/${apr.id}/decision`,
          { body: { decision: 'approved', scope: 'once', reason: 'Verified in desktop UI' } },
        );
        assertEqual(okApprove.status, 200, 'UI approval failed');
        assertEqual(okApprove.body.decision, 'approved', 'Decision mismatch');

        const ev = await wsOwner.waitFor(
          (m) => m.frame.channelId === ChannelId.EXEC && m.envelope?.op === 'exec.approval_decided',
        );
        assertEqual(ev.envelope?.data.approval_id, apr.id, 'approval_id mismatch');
        assertEqual(ev.envelope?.data.decision, 'approved', 'WS decision mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T3-004',
      featureId: 26,
      tier: 3,
      name: 'Pairwise (#26 + Work): Unbound [飞书] message -> work item -> agent_report pushed back to Lark & Slack outboxes',
      tags: ['pairwise', 'connectors', 'lark', 'slack', 'work'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const larkKey = 'lark_pw_key';

        const larkConn = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/lark', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'oc_pw_lark',
            credentials: { encrypt_key: larkKey, app_id: 'cli_pw' },
          },
        });
        await boot.ownerClient.request('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'C_PW_SLACK',
            credentials: { signing_secret: 'slk_pw_sec' },
          },
        });

        const body = JSON.stringify({
          event_id: 'ev_pw_lark_1',
          event: {
            sender: { sender_id: { open_id: 'ou_wang' }, display_name: '王工' },
            message: { message_id: 'om_pw_1', content: '请帮忙修复 Windows 安装包签名问题' },
          },
        });
        const ts = '1795762800';
        const nonce = 'n_pw';
        const inRes = await target.client.request<{ message_id: string }>(
          'POST',
          `/api/v1/webhooks/connectors/lark/${larkConn.body.id}`,
          {
            rawBody: body,
            headers: {
              'Content-Type': 'application/json',
              'X-Lark-Request-Timestamp': ts,
              'X-Lark-Request-Nonce': nonce,
              'X-Lark-Signature': signLarkWebhook(larkKey, ts, nonce, body),
            },
          },
        );
        assertEqual(inRes.status, 200, 'Lark inbound failed');

        const msgs = await boot.ownerClient.request<{
          items: Array<{ id: string; sender_kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${boot.conversationId}/messages`);
        const larkMsg = msgs.body.items.find((m) => m.id === inRes.body.message_id)!;
        assertEqual(larkMsg.sender_kind, 'connector_external', 'Expected connector_external');
        assertEqual(larkMsg.payload_json.display_badge, '[飞书] 王工', 'Expected [飞书] 王工 badge');

        // Member converts inbound external message to work item and posts agent_report summary
        const wiRes = await boot.memberClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Fix Windows installer signing',
            source_conversation_id: boot.conversationId,
            source_message_ids: [larkMsg.id],
          },
        });
        assertEqual(wiRes.status, 201, 'Work item from connector message failed');

        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: {
            kind: 'agent_report',
            body_text: `Task ${wiRes.body.id} completed: installer signature verified.`,
          },
        });

        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound connector trace');
        const reportDispatches = harness.outboundConnectorDispatches.filter(
          (d) => d.kind === 'agent_report',
        );
        assertEqual(reportDispatches.length, 2, 'agent_report must dispatch to both Lark and Slack');
        assert(reportDispatches.some((d) => d.platform === 'lark'), 'Missing Lark outbound dispatch');
        assert(reportDispatches.some((d) => d.platform === 'slack'), 'Missing Slack outbound dispatch');
      },
    }),
  );
}
