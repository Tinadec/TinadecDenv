import { generateEd25519KeyPair } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { ChannelId } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapM3Channel,
  openM3WsClient,
  requireMockHarness,
  resolveLivePgCluster,
  resolveM3ChannelTarget,
  signGiteeWebhookHmac,
  signGithubWebhook,
  signLarkWebhook,
  signQqEd25519,
  signSlackWebhook,
  signWecomSha1,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // Scenario 12: E2E-M3-T4-001
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T4-001',
      featureId: 23,
      tier: 4,
      name: 'Scenario: GitHub/Gitee/GitLab PR/CI Bidirectional Work Sync Lifecycle',
      tags: ['scenario', 'scm', 'github', 'gitee', 'gitlab'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const gh = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: `${target.url}/mock-ext/scm/github`,
            repo_full_name: 'Tinadec/Core',
            access_token: 'ghp_t4_secret',
          },
        });
        const gt = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'gitee',
            base_url: `${target.url}/mock-ext/scm/gitee`,
            repo_full_name: 'Tinadec/Mirror',
            access_token: 'gitee_t4_secret',
          },
        });
        const gl = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'gitlab',
            base_url: `${target.url}/mock-ext/scm/gitlab`,
            repo_full_name: 'Tinadec/Enterprise',
            access_token: 'glpat_t4_secret',
          },
        });
        assertEqual(gh.status, 201, 'GitHub bind failed');
        assertEqual(gt.status, 201, 'Gitee bind failed');
        assertEqual(gl.status, 201, 'GitLab bind failed');

        // 1. Create work item with outbound GitHub issue creation
        const wi = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Implement multi-provider SCM sync',
            create_scm_issue: true,
            scm_connection_id: gh.body.connection.id,
            source_conversation_id: boot.conversationId,
          },
        });
        assertEqual(wi.status, 201, 'Work item creation failed');

        // 2. GitHub PR opened -> in_review, CI fails -> failure, CI fixed -> success, PR merged -> done
        const prOpen = JSON.stringify({
          action: 'opened',
          pull_request: { number: 301, title: `feat: ${wi.body.id}`, merged: false },
        });
        await target.client.request('POST', `/api/v1/webhooks/scm/github/${gh.body.connection.id}`, {
          rawBody: prOpen,
          headers: {
            'Content-Type': 'application/json',
            'X-GitHub-Event': 'pull_request',
            'X-Hub-Signature-256': signGithubWebhook(gh.body.webhook_secret, prOpen),
          },
        });

        const ciFail = JSON.stringify({
          action: 'completed',
          check_run: {
            status: 'completed',
            conclusion: 'failure',
            pull_requests: [{ number: 301 }],
          },
        });
        await target.client.request('POST', `/api/v1/webhooks/scm/github/${gh.body.connection.id}`, {
          rawBody: ciFail,
          headers: {
            'Content-Type': 'application/json',
            'X-GitHub-Event': 'check_run',
            'X-Hub-Signature-256': signGithubWebhook(gh.body.webhook_secret, ciFail),
          },
        });

        const ciPass = JSON.stringify({
          action: 'completed',
          check_run: {
            status: 'completed',
            conclusion: 'success',
            pull_requests: [{ number: 301 }],
          },
        });
        await target.client.request('POST', `/api/v1/webhooks/scm/github/${gh.body.connection.id}`, {
          rawBody: ciPass,
          headers: {
            'Content-Type': 'application/json',
            'X-GitHub-Event': 'check_run',
            'X-Hub-Signature-256': signGithubWebhook(gh.body.webhook_secret, ciPass),
          },
        });

        const prMerge = JSON.stringify({
          action: 'closed',
          pull_request: { number: 301, title: `feat: ${wi.body.id}`, merged: true },
        });
        await target.client.request('POST', `/api/v1/webhooks/scm/github/${gh.body.connection.id}`, {
          rawBody: prMerge,
          headers: {
            'Content-Type': 'application/json',
            'X-GitHub-Event': 'pull_request',
            'X-Hub-Signature-256': signGithubWebhook(gh.body.webhook_secret, prMerge),
          },
        });

        // 3. Gitee & GitLab webhooks also land cleanly in scm_work_links
        const tsMs = Date.now();
        const gtBody = JSON.stringify({
          action: 'merge',
          pull_request: { number: 11, title: 'Gitee hotfix', merged: true },
        });
        await target.client.request('POST', `/api/v1/webhooks/scm/gitee/${gt.body.connection.id}`, {
          rawBody: gtBody,
          headers: {
            'Content-Type': 'application/json',
            'X-Gitee-Event': 'Merge Request Hook',
            'X-Gitee-Timestamp': String(tsMs),
            'X-Gitee-Token': signGiteeWebhookHmac(gt.body.webhook_secret, tsMs),
          },
        });

        const glBody = JSON.stringify({
          object_attributes: { status: 'success' },
          merge_request: { iid: 22, url: 'https://gitlab.com/Tinadec/Enterprise/-/merge_requests/22' },
        });
        await target.client.request('POST', `/api/v1/webhooks/scm/gitlab/${gl.body.connection.id}`, {
          rawBody: glBody,
          headers: {
            'Content-Type': 'application/json',
            'X-Gitlab-Event': 'Pipeline Hook',
            'X-Gitlab-Token': gl.body.webhook_secret,
          },
        });

        const views = await boot.ownerClient.request<{
          items: Array<{ id: string; status: string }>;
          scm_links: Array<{ provider: string; external_state: string; ci_status: string }>;
        }>('GET', '/api/v1/work/views/query');

        assertEqual(views.body.items.find((i) => i.id === wi.body.id)?.status, 'done', 'GH task must be done');
        assert(
          views.body.scm_links.some(
            (l) => l.provider === 'github' && l.external_state === 'merged' && l.ci_status === 'success',
          ),
          'Missing merged+success GitHub link',
        );
        assert(
          views.body.scm_links.some((l) => l.provider === 'gitee' && l.external_state === 'merged'),
          'Missing merged Gitee link',
        );
        assert(
          views.body.scm_links.some((l) => l.provider === 'gitlab' && l.ci_status === 'success'),
          'Missing success GitLab link',
        );
      },
    }),
  );

  // Scenario 13: E2E-M3-T4-002
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T4-002',
      featureId: 24,
      tier: 4,
      name: 'Scenario: 1v1 P2P Call Signaling + 3-Party SelfHost pion/webrtc SFU Screen-Share Room',
      tags: ['scenario', 'rtc', 'p2p', 'sfu', 'screen-share'],
      requires: ['official', 'selfhost', 'rtc'],
      async run(ctx) {
        const official = await resolveM3ChannelTarget(ctx, {
          target: 'official',
          defaultTurnEntitled: true,
        });
        const offBoot = await bootstrapM3Channel(ctx, official, { turnEntitled: true });
        const turn = await offBoot.ownerClient.request<{ ice_servers: unknown[] }>(
          'GET',
          '/api/v1/rtc/turn-credentials',
        );
        assertEqual(turn.status, 200, 'Entitled TURN fetch failed');

        // 1v1 P2P signaling on Official Hub
        const wsOff1 = await openM3WsClient(ctx, official.wsUrl);
        const wsOff2 = await openM3WsClient(ctx, official.wsUrl);
        await wsOff1.hello({ token: offBoot.ownerToken, deviceId: 'dev_off_1' });
        await wsOff2.hello({ token: offBoot.memberToken, deviceId: 'dev_off_2' });

        wsOff1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'offer',
          session_ref: 'p2p_t4',
          to_user_id: offBoot.memberId,
          sdp: 'v=0\r\nm=audio 9',
        });
        await wsOff2.waitFor((m) => m.envelope?.data.kind === 'offer');
        wsOff2.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'answer',
          session_ref: 'p2p_t4',
          to_user_id: offBoot.ownerId,
          sdp: 'v=0\r\nm=audio 9',
        });
        await wsOff1.waitFor((m) => m.envelope?.data.kind === 'answer');
        wsOff1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'hangup',
          session_ref: 'p2p_t4',
          to_user_id: offBoot.memberId,
        });
        await wsOff2.waitFor((m) => m.envelope?.data.kind === 'hangup');

        // 3-party SelfHost SFU room with audio_screen
        const selfhost = await resolveM3ChannelTarget(ctx, { hostMode: 'selfhost' });
        const shBoot = await bootstrapM3Channel(ctx, selfhost);
        if (selfhost.mode === 'mock') {
          selfhost.harness.seedMember({
            channelId: shBoot.channelId,
            userId: 'usr_third_peer',
            email: 'third@tinadec.local',
            displayName: 'Third Peer',
            baseRole: 'member',
          });
        }
        const thirdToken =
          selfhost.mode === 'mock'
            ? selfhost.harness.mintToken({
                userId: 'usr_third_peer',
                channelId: shBoot.channelId,
                baseRole: 'member',
              })
            : shBoot.memberToken;

        const roomRes = await shBoot.ownerClient.request<{ room_id: string }>(
          'POST',
          '/api/v1/rtc/rooms',
          { body: { conversation_id: shBoot.conversationId, media_kind: 'audio_screen' } },
        );
        const roomId = roomRes.body.room_id;

        const sfu1 = await openM3WsClient(ctx, selfhost.wsUrl);
        const sfu2 = await openM3WsClient(ctx, selfhost.wsUrl);
        const sfu3 = await openM3WsClient(ctx, selfhost.wsUrl);
        await sfu1.hello({ token: shBoot.ownerToken, deviceId: 'dev_sfu_1' });
        await sfu2.hello({ token: shBoot.memberToken, deviceId: 'dev_sfu_2' });
        await sfu3.hello({ token: thirdToken, deviceId: 'dev_sfu_3' });

        const screenSdp = 'v=0\r\nm=audio 9\r\nm=video 9\r\na=content:slides';
        sfu1.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: roomId,
          room_id: roomId,
          sdp: screenSdp,
        });
        const ans1 = await sfu1.waitFor((m) => m.envelope?.data.kind === 'answer');
        assert(String(ans1.envelope?.data.sdp).includes('m=video'), 'SFU screen track missing');

        sfu2.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: roomId,
          room_id: roomId,
          sdp: 'v=0\r\nm=audio 9',
        });
        await sfu2.waitFor((m) => m.envelope?.data.kind === 'answer');

        sfu3.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
          kind: 'sfu_join',
          session_ref: roomId,
          room_id: roomId,
          sdp: 'v=0\r\nm=audio 9',
        });
        await sfu3.waitFor((m) => m.envelope?.data.kind === 'answer');

        for (const c of [sfu1, sfu2, sfu3]) {
          c.sendJson(ChannelId.SIGNAL, 'rtc.signal', {
            kind: 'sfu_leave',
            session_ref: roomId,
            room_id: roomId,
          });
        }
        await Bun.sleep(30);

        const msgs = await shBoot.ownerClient.request<{
          items: Array<{ kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${shBoot.conversationId}/messages`);
        assert(
          msgs.body.items.some((m) => m.kind === 'call_record' && m.payload_json.room_id === roomId),
          'Expected persisted call_record for SFU session',
        );
      },
    }),
  );

  // Scenario 14: E2E-M3-T4-003
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T4-003',
      featureId: 25,
      tier: 4,
      name: 'Scenario: Unfocused Mention -> Web Push -> Delayed Email -> Safe IMAP Reply + High-Risk Gate Block',
      tags: ['scenario', 'notify', 'webpush', 'smtp', 'imap', 'approval-gate'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target, {
          ownerEmail: 'owner@tinadec.local',
          memberEmail: 'eng@tinadec.local',
        });

        await boot.memberClient.request('POST', '/api/v1/notify/webpush/subscribe', {
          body: {
            endpoint: 'https://push.example.com/eng_sub',
            keys: { p256dh: 'BOr7wQ_eng_p256dh_key_1234', auth: 'auth_eng_12' },
          },
        });
        await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            smtp_password: 'pw',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'imap',
            imap_host: 'imap.tinadec.local',
          },
        });

        // 1. Unfocused mention -> Web Push -> 180s SMTP -> IMAP reply lands in thread
        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: {
            body_text: 'Please review PR #42 @eng',
            mentions: [{ kind: 'user', id: boot.memberId }],
          },
        });

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock escalation & IMAP');
        assertEqual(harness.dispatchedWebPushes.length, 1, 'Expected immediate VAPID Web Push');

        harness.advanceClockMs(181_000);
        assertEqual(harness.flushEscalations(), 1, 'Expected 180s delayed SMTP email');
        const mentionMail = harness.mockSmtpOutbox[0]!;

        harness.injectImapReply({
          channel_id: boot.channelId,
          from: 'eng@tinadec.local',
          to: mentionMail.reply_to,
          subject: `Re: ${mentionMail.subject}`,
          message_id: '<t4-safe-reply@mail>',
          text: 'Reviewed and left comments.\n> Please review PR #42',
        });
        const poll1 = harness.pollImapInbox();
        assertEqual(poll1[0]!.accepted, true, 'Safe IMAP discussion reply must land in thread');

        // 2. High-risk shell approval -> 30s SMTP -> email approve blocked -> UI approve succeeds
        const apr = harness.seedApproval({
          channelId: boot.channelId,
          conversationId: boot.conversationId,
          toolName: 'shell.exec',
          riskLevel: 'critical',
          eligibleApproverIds: [boot.ownerId],
        });
        harness.advanceClockMs(31_000);
        assertEqual(harness.flushEscalations(), 1, 'Expected 30s approval SMTP email');
        const aprMail = harness.mockSmtpOutbox[1]!;

        harness.injectImapReply({
          channel_id: boot.channelId,
          from: 'owner@tinadec.local',
          to: aprMail.reply_to,
          subject: `Re: ${aprMail.subject}`,
          message_id: '<t4-evil-apr@mail>',
          text: '/approve',
        });
        const poll2 = harness.pollImapInbox();
        assertEqual(poll2[0]!.accepted, false, 'Email approval of high-risk shell tool MUST be blocked');
        assertEqual(poll2[0]!.code, 'email_approval_forbidden', 'Expected email_approval_forbidden');
        assertEqual(harness.getApproval(boot.channelId, apr.id)!.status, 'pending', 'Must stay pending');

        const uiApprove = await boot.ownerClient.request<{ decision: string }>(
          'POST',
          `/api/v1/exec/approvals/${apr.id}/decision`,
          { body: { decision: 'approved', scope: 'once' } },
        );
        assertEqual(uiApprove.status, 200, 'Authenticated UI approval failed');
        assertEqual(harness.getApproval(boot.channelId, apr.id)!.status, 'approved', 'UI approval must succeed');
      },
    }),
  );

  // Scenario 15: E2E-M3-T4-004
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-T4-004',
      featureId: 26,
      tier: 4,
      timeoutMs: 60_000,
      name: 'Scenario: Omni-Channel 5-Platform Bridge + Multi-Channel PG Tenant Isolation (chn_A vs chn_B)',
      tags: ['scenario', 'connectors', 'postgres', 'isolation', 'multi-tenant'],
      requires: ['official', 'postgres'],
      async run(ctx) {
        let pgDsn: string | undefined;
        if (ctx.mode === 'live') {
          const pg = await resolveLivePgCluster(ctx);
          pgDsn = pg.dsn;
        }
        const target = await resolveM3ChannelTarget(ctx, { target: 'official', pgDsn });

        const chnA = await bootstrapM3Channel(ctx, target, { channelId: 'chn_t4_iso_a' });
        const chnB = await bootstrapM3Channel(ctx, target, { channelId: 'chn_t4_iso_b' });

        // Bind all 5 connector platforms in Channel A and Slack with same external_channel_id in Channel B
        const qqKey = generateEd25519KeyPair('t4_qq');
        const qqA = await chnA.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/qq', {
          body: {
            conversation_id: chnA.conversationId,
            external_channel_id: 'shared_ext_room_1',
            credentials: { app_id: 'qqA', client_secret: 'secA', ed25519_public_key_pem: qqKey.publicKeyPem },
          },
        });
        const wcA = await chnA.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/wecom', {
          body: {
            conversation_id: chnA.conversationId,
            external_channel_id: 'wc_room_A',
            credentials: { token: 'wcTokA' },
          },
        });
        const lrkA = await chnA.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/lark', {
          body: {
            conversation_id: chnA.conversationId,
            external_channel_id: 'lrk_room_A',
            credentials: { encrypt_key: 'lrkKeyA' },
          },
        });
        const slkA = await chnA.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: chnA.conversationId,
            external_channel_id: 'C_SHARED_EXT',
            credentials: { signing_secret: 'slkSecA' },
          },
        });
        const tgA = await chnA.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/telegram', {
          body: {
            conversation_id: chnA.conversationId,
            external_channel_id: '-100777',
            credentials: { bot_token: '123:tokA', secret_token: 'tgSecA' },
          },
        });
        const slkB = await chnB.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: chnB.conversationId,
            external_channel_id: 'C_SHARED_EXT',
            credentials: { signing_secret: 'slkSecB' },
          },
        });
        assertEqual(slkB.status, 200, 'Channel B must independently bind identical external_channel_id');

        // Deliver inbound messages across all 5 platforms into Channel A
        const nowSec = Math.floor(Date.now() / 1000);
        const qqBody = JSON.stringify({
          d: { id: 'qq_t4_1', content: 'Tenant A QQ', author: { member_openid: 'u_qq', nickname: 'Q1' } },
        });
        await target.client.request('POST', `/api/v1/webhooks/connectors/qq/${qqA.body.id}`, {
          rawBody: qqBody,
          headers: {
            'Content-Type': 'application/json',
            'X-Signature-Timestamp': String(nowSec),
            'X-Signature-Ed25519': signQqEd25519(qqKey.privateKeyPem, String(nowSec), qqBody),
          },
        });

        const wcBody = JSON.stringify({ Encrypt: 'eA', MsgId: 'wc_t4_1', FromUserName: 'u_wc', Content: 'Tenant A WeCom' });
        await target.client.request('POST', `/api/v1/webhooks/connectors/wecom/${wcA.body.id}`, {
          query: { timestamp: '1', nonce: '2', msg_signature: signWecomSha1('wcTokA', '1', '2', 'eA') },
          rawBody: wcBody,
          headers: { 'Content-Type': 'application/json' },
        });

        const lrkBody = JSON.stringify({
          event_id: 'lrk_t4_1',
          event: { sender: { sender_id: { open_id: 'u_lrk' }, display_name: 'L1' }, message: { message_id: 'm1', content: 'Tenant A Lark' } },
        });
        await target.client.request('POST', `/api/v1/webhooks/connectors/lark/${lrkA.body.id}`, {
          rawBody: lrkBody,
          headers: {
            'Content-Type': 'application/json',
            'X-Lark-Request-Timestamp': '1',
            'X-Lark-Request-Nonce': '2',
            'X-Lark-Signature': signLarkWebhook('lrkKeyA', '1', '2', lrkBody),
          },
        });

        const slkBodyA = JSON.stringify({ event_id: 'slk_t4_1', event: { user: 'u_slk', text: 'Tenant A Slack' } });
        await target.client.request('POST', `/api/v1/webhooks/connectors/slack/${slkA.body.id}`, {
          rawBody: slkBodyA,
          headers: {
            'Content-Type': 'application/json',
            'X-Slack-Request-Timestamp': String(nowSec),
            'X-Slack-Signature': signSlackWebhook('slkSecA', nowSec, slkBodyA),
          },
        });

        await target.client.request('POST', `/api/v1/webhooks/connectors/telegram/${tgA.body.id}`, {
          headers: { 'X-Telegram-Bot-Api-Secret-Token': 'tgSecA' },
          body: { update_id: 7771, message: { from: { id: 1, username: 'tg1' }, text: 'Tenant A Telegram' } },
        });

        // Verify strict tenant isolation between chn_A and chn_B
        const listA = await chnA.ownerClient.request<{ items: Array<{ id: string }> }>('GET', '/api/v1/connectors');
        const listB = await chnB.ownerClient.request<{ items: Array<{ id: string }> }>('GET', '/api/v1/connectors');
        assertEqual(listA.body.items.length, 5, 'Channel A must see all 5 of its connectors');
        assertEqual(listB.body.items.length, 1, 'Channel B must see ONLY its 1 connector');

        const msgsA = await chnA.ownerClient.request<{ items: Array<{ body_text: string }> }>(
          'GET',
          `/api/v1/conversations/${chnA.conversationId}/messages`,
        );
        const msgsB = await chnB.ownerClient.request<{ items: Array<{ body_text: string }> }>(
          'GET',
          `/api/v1/conversations/${chnB.conversationId}/messages`,
        );
        assertEqual(msgsA.body.items.length, 5, 'Channel A must receive all 5 platform messages');
        assertEqual(msgsB.body.items.length, 0, 'Channel B must receive 0 messages from Channel A');

        // Cross-tenant API access blocked
        const crossConvRead = await chnB.ownerClient.request(
          'GET',
          `/api/v1/conversations/${chnA.conversationId}/messages`,
        );
        assertProblemDetails(crossConvRead.status, crossConvRead.body, 403, 'forbidden');

        const crossHeaderAttempt = await chnA.ownerClient
          .withHeaders({ 'X-Channel-Id': chnB.channelId })
          .request('GET', '/api/v1/connectors');
        assertProblemDetails(crossHeaderAttempt.status, crossHeaderAttempt.body, 403, 'channel_access_denied');
      },
    }),
  );
}
