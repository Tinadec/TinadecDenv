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
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T1-001',
      featureId: 25,
      tier: 1,
      name: 'POST /api/v1/notify/webpush/subscribe persists VAPID subscription for member',
      tags: ['notify', 'webpush', 'vapid'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const res = await boot.memberClient.request<{ subscribed: boolean }>(
          'POST',
          '/api/v1/notify/webpush/subscribe',
          {
            body: {
              endpoint: 'https://push.example.com/v2/sub_abc',
              keys: {
                p256dh: 'BOr7wQ_test_p256dh_key_value_123456',
                auth: 'auth_secret_1234',
              },
              device_id: 'dev_pwa_1',
            },
          },
        );
        assertEqual(res.status, 200, `WebPush subscribe failed: ${res.rawText}`);
        assertEqual(res.body.subscribed, true, 'Expected subscribed=true');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T1-002',
      featureId: 25,
      tier: 1,
      name: 'PUT /api/v1/settings/email seals SMTP/IMAP secrets with AES-GCM and sends test email',
      tags: ['notify', 'email', 'smtp', 'aes-gcm'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const res = await boot.ownerClient.request<{ configured: boolean; test_sent?: boolean }>(
          'PUT',
          '/api/v1/settings/email',
          {
            body: {
              smtp_host: 'smtp.tinadec.local',
              smtp_port: 587,
              smtp_user: 'denv-bot@tinadec.local',
              smtp_password: 'smtp_plain_password_999',
              from_address: 'denv@tinadec.local',
              use_tls: true,
              inbound_mode: 'imap',
              imap_host: 'imap.tinadec.local',
              imap_port: 993,
              imap_user: 'reply@tinadec.local',
              imap_password: 'imap_plain_password_888',
              test_recipient: 'owner@tinadec.local',
            },
          },
        );
        assertEqual(res.status, 200, `Email settings failed: ${res.rawText}`);
        assertEqual(res.body.configured, true, 'Expected configured=true');
        assertEqual(res.body.test_sent, true, 'Expected test_sent=true');
        assert(!res.rawText.includes('smtp_plain_password_999'), 'Response leaked SMTP password');

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock SMTP & DB audit');
        assertEqual(harness.mockSmtpOutbox.length, 1, 'Expected 1 test email in SMTP outbox');
        assertEqual(harness.mockSmtpOutbox[0]!.to, 'owner@tinadec.local', 'Test recipient mismatch');
        const audit = harness.inspectEncryptedSecrets(boot.channelId);
        assertEqual(audit.email_settings.length, 1, 'Expected 1 stored email_settings row');
        assert(
          audit.email_settings[0]!.smtp_password_enc.startsWith('enc_v1:'),
          'SMTP password must be sealed with enc_v1 AES-GCM',
        );
        assertEqual(
          harness.openSecretForTest(audit.email_settings[0]!.smtp_password_enc),
          'smtp_plain_password_999',
          'SMTP password decryption mismatch',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T1-003',
      featureId: 25,
      tier: 1,
      name: 'Tier 1 Focus Suppression suppresses Web Push and SMTP when mentioned user is focused on conversation',
      tags: ['notify', 'focus', 'suppression'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        await boot.memberClient.request('POST', '/api/v1/notify/webpush/subscribe', {
          body: {
            endpoint: 'https://push.example.com/sub_focus',
            keys: { p256dh: 'BOr7wQ_p256dh_key_focus_01', auth: 'auth_focus_01' },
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
            inbound_mode: 'disabled',
          },
        });

        const wsMember = await openM3WsClient(ctx, target.wsUrl);
        await wsMember.hello({ token: boot.memberToken, deviceId: 'dev_focus_1' });
        wsMember.sendJson(ChannelId.CTRL, 'ctrl.focus', {
          conversation_id: boot.conversationId,
          focused: true,
        });
        await Bun.sleep(20);

        const postMsg = await boot.ownerClient.request(
          'POST',
          `/api/v1/conversations/${boot.conversationId}/messages`,
          {
            body: {
              body_text: 'Hey @member please check this',
              mentions: [{ kind: 'user', id: boot.memberId }],
            },
          },
        );
        assertEqual(postMsg.status, 201, 'Post mention message failed');

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock push/SMTP log');
        harness.advanceClockMs(200_000);
        harness.flushEscalations();

        assertEqual(harness.dispatchedWebPushes.length, 0, 'Focused user must receive 0 Web Pushes');
        assertEqual(harness.mockSmtpOutbox.length, 0, 'Focused user must receive 0 SMTP emails');
        assert(
          harness.notificationLogs.some(
            (l) => l.user_id === boot.memberId && l.tier === 'suppressed_focused',
          ),
          'Expected suppressed_focused log entry',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T1-004',
      featureId: 25,
      tier: 1,
      name: 'Unfocused user gets immediate VAPID Web Push and delayed SMTP (180s mention / 30s approval) with HMAC Reply-To',
      tags: ['notify', 'webpush', 'smtp', 'escalation'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        await boot.memberClient.request('POST', '/api/v1/notify/webpush/subscribe', {
          body: {
            endpoint: 'https://push.example.com/sub_unfocused',
            keys: { p256dh: 'BOr7wQ_p256dh_key_unfocus_01', auth: 'auth_unfocus_01' },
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

        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: {
            body_text: 'Ping @member offline check',
            mentions: [{ kind: 'user', id: boot.memberId }],
          },
        });

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock clock & outbox');
        assertEqual(harness.dispatchedWebPushes.length, 1, 'Expected immediate Tier 2 Web Push');
        assert(
          harness.dispatchedWebPushes[0]!.authorization_header.startsWith('vapid t='),
          'Expected VAPID Authorization header',
        );
        assertEqual(harness.mockSmtpOutbox.length, 0, 'SMTP must not send before 180s threshold');

        harness.advanceClockMs(179_000);
        assertEqual(harness.flushEscalations(), 0, 'SMTP must not send at 179s');
        harness.advanceClockMs(1_500);
        assertEqual(harness.flushEscalations(), 1, 'SMTP must send at >=180s for mention');

        const mentionMail = harness.mockSmtpOutbox[0]!;
        assert(mentionMail.message_id.startsWith(`<denv.${boot.conversationId}.`), 'Invalid Message-ID');
        assert(
          /^reply\+tok_[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+@/i.test(mentionMail.reply_to),
          `Invalid HMAC Reply-To header: ${mentionMail.reply_to}`,
        );

        // Also check 30s approval threshold
        harness.seedApproval({
          channelId: boot.channelId,
          conversationId: boot.conversationId,
          toolName: 'fs.read',
          riskLevel: 'low',
          eligibleApproverIds: [boot.memberId],
        });
        harness.advanceClockMs(31_000);
        const aprSent = harness.flushEscalations();
        assertEqual(aprSent, 1, 'Approval escalation must fire at >=30s');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T1-005',
      featureId: 25,
      tier: 1,
      name: 'Bidirectional IMAP & Webhook email reply verifies HMAC Reply-To, strips > quotes, and posts clean MessageDto',
      tags: ['notify', 'email', 'imap', 'webhook', 'reply'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target, { memberEmail: 'alice@tinadec.local' });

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

        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: {
            body_text: 'Review the design doc please',
            mentions: [{ kind: 'user', id: boot.memberId }],
          },
        });

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock SMTP/IMAP');
        harness.advanceClockMs(185_000);
        harness.flushEscalations();
        const outboundMail = harness.mockSmtpOutbox[0]!;

        // 1. IMAP poll reply with quoted history & signature
        harness.injectImapReply({
          channel_id: boot.channelId,
          from: 'Alice <alice@tinadec.local>',
          to: outboundMail.reply_to,
          subject: `Re: ${outboundMail.subject}`,
          message_id: '<reply-imap-001@mail.example.com>',
          in_reply_to: outboundMail.message_id,
          text: 'Looks good from email!\n\nOn Fri, Nov 27 wrote:\n> Review the design doc please\n--\nSent from phone',
        });
        const pollRes = harness.pollImapInbox();
        assertEqual(pollRes.length, 1, 'Expected 1 IMAP reply processed');
        assertEqual(pollRes[0]!.accepted, true, 'Valid IMAP reply must be accepted');

        // Duplicate IMAP Message-ID deduplication
        harness.injectImapReply({
          channel_id: boot.channelId,
          from: 'alice@tinadec.local',
          to: outboundMail.reply_to,
          subject: `Re: ${outboundMail.subject}`,
          message_id: '<reply-imap-001@mail.example.com>',
          text: 'Duplicate delivery',
        });
        const dupPoll = harness.pollImapInbox();
        assertEqual(dupPoll[0]!.accepted, true, 'Duplicate Message-ID returns idempotent ok');

        // 2. Switch to inbound_mode=webhook and deliver second reply via HTTP webhook
        await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            smtp_password: 'pw',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'webhook',
            inbound_webhook_secret: 'whsec_mail_inbound_1',
          },
        });
        const whRes = await target.client.request<{ accepted: boolean; message_id: string }>(
          'POST',
          '/api/v1/webhooks/email/inbound',
          {
            headers: { 'X-Inbound-Secret': 'whsec_mail_inbound_1' },
            body: {
              from: 'alice@tinadec.local',
              to: outboundMail.reply_to,
              message_id: '<reply-wh-002@mail.example.com>',
              text: 'Follow-up via inbound webhook\n> quoted line',
            },
          },
        );
        assertEqual(whRes.status, 200, `Email webhook failed: ${whRes.rawText}`);

        const msgs = await boot.ownerClient.request<{
          items: Array<{ body_text: string; sender_id: string }>;
        }>('GET', `/api/v1/conversations/${boot.conversationId}/messages`);
        const memberReplies = msgs.body.items.filter((m) => m.sender_id === boot.memberId);
        assertEqual(memberReplies.length, 2, 'Expected exactly 2 deduplicated email replies');
        assertEqual(memberReplies[0]!.body_text, 'Looks good from email!', 'Quotes must be stripped');
        assertEqual(memberReplies[1]!.body_text, 'Follow-up via inbound webhook', 'Quotes must be stripped');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T2-001',
      featureId: 25,
      tier: 2,
      name: 'MANDATORY High-Risk Approval Gate: email reply attempting to approve high/critical shell/delete approval is blocked',
      tags: ['notify', 'email', 'security', 'approval-gate', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target, { ownerEmail: 'owner@tinadec.local' });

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

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock approval & IMAP');
        const apr = harness.seedApproval({
          channelId: boot.channelId,
          conversationId: boot.conversationId,
          toolName: 'shell.exec',
          riskLevel: 'critical',
          eligibleApproverIds: [boot.ownerId],
        });

        harness.advanceClockMs(35_000);
        harness.flushEscalations();
        const aprMail = harness.mockSmtpOutbox[0]!;

        harness.injectImapReply({
          channel_id: boot.channelId,
          from: 'owner@tinadec.local',
          to: aprMail.reply_to,
          subject: `Re: ${aprMail.subject}`,
          message_id: '<evil-approve-001@mail.example.com>',
          text: '/approve',
        });
        const poll = harness.pollImapInbox();
        assertEqual(poll[0]!.accepted, false, 'High-risk email approval must be rejected');
        assertEqual(poll[0]!.status, 403, 'Expected 403 status');
        assertEqual(poll[0]!.code, 'email_approval_forbidden', 'Expected email_approval_forbidden');

        const stored = harness.getApproval(boot.channelId, apr.id)!;
        assertEqual(stored.status, 'pending', 'Approval status MUST remain pending');
        assertEqual(stored.decision, undefined, 'Approval decision MUST remain unset');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T2-002',
      featureId: 25,
      tier: 2,
      name: 'Tampered HMAC Reply-To token or spoofed From email is rejected (403) with zero message insertion',
      tags: ['notify', 'email', 'hmac', 'anti-spoof', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target, { memberEmail: 'real@tinadec.local' });

        await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            smtp_password: 'pw',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'webhook',
            inbound_webhook_secret: 'whsec_test_1',
          },
        });
        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: {
            body_text: 'Check @member',
            mentions: [{ kind: 'user', id: boot.memberId }],
          },
        });

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock outbox');
        harness.advanceClockMs(185_000);
        harness.flushEscalations();
        const validReplyTo = harness.mockSmtpOutbox[0]!.reply_to;
        const tamperedReplyTo = validReplyTo.replace(/\.[A-Za-z0-9_-]+@/, '.AAAAAAAAAAAAAAAAAAAAAA@');

        const forgedRes = await target.client.request('POST', '/api/v1/webhooks/email/inbound', {
          headers: { 'X-Inbound-Secret': 'whsec_test_1' },
          body: {
            from: 'real@tinadec.local',
            to: tamperedReplyTo,
            message_id: '<forged-tok-1@mail.example.com>',
            text: 'Forged token attempt',
          },
        });
        assertProblemDetails(forgedRes.status, forgedRes.body, 403, 'invalid_reply_token');

        const spoofedSenderRes = await target.client.request('POST', '/api/v1/webhooks/email/inbound', {
          headers: { 'X-Inbound-Secret': 'whsec_test_1' },
          body: {
            from: 'attacker@evil.example.com',
            to: validReplyTo,
            message_id: '<spoof-from-1@mail.example.com>',
            text: 'Spoofed sender attempt',
          },
        });
        assertProblemDetails(spoofedSenderRes.status, spoofedSenderRes.body, 403, 'sender_mismatch');

        const msgs = await boot.ownerClient.request<{ items: Array<{ body_text: string }> }>(
          'GET',
          `/api/v1/conversations/${boot.conversationId}/messages`,
        );
        assertEqual(msgs.body.items.length, 1, 'Rejected inbound emails must not insert messages');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T2-003',
      featureId: 25,
      tier: 2,
      name: 'im.read_ack before 180s threshold cancels pending delayed SMTP escalation',
      tags: ['notify', 'smtp', 'read-ack', 'cancellation'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            smtp_password: 'pw',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'disabled',
          },
        });

        const subRes = await boot.memberClient.request('POST', '/api/v1/notify/webpush/subscribe', {
          body: {
            endpoint: 'https://push.example.com/sub_read_ack_cancel',
            keys: { p256dh: 'BOr7wQ_p256dh_key_ack_001', auth: 'auth_ack_01' },
          },
        });
        assertEqual(subRes.status, 200, 'WebPush subscribe failed');

        const wsMember = await openM3WsClient(ctx, target.wsUrl);
        await wsMember.hello({ token: boot.memberToken, deviceId: 'dev_ack_1' });

        const postRes = await boot.ownerClient.request<{ seq: number }>(
          'POST',
          `/api/v1/conversations/${boot.conversationId}/messages`,
          {
            body: {
              body_text: 'Read me before 180s @member',
              mentions: [{ kind: 'user', id: boot.memberId }],
            },
          },
        );
        assertEqual(postRes.status, 201, `Mention post failed: ${postRes.rawText}`);
        const harness = requireMockHarness(target, 'selfhost', 'Requires mock clock & outbox');
        assertEqual(
          harness.dispatchedWebPushes.length,
          1,
          'Unfocused mention must dispatch immediate WebPush before read_ack cancellation',
        );

        harness.advanceClockMs(60_000);
        wsMember.sendJson(ChannelId.IM, 'im.read_ack', {
          conversation_id: boot.conversationId,
          read_seq: postRes.body.seq,
        });
        await Bun.sleep(20);

        harness.advanceClockMs(150_000);
        const sent = harness.flushEscalations();
        assertEqual(sent, 0, 'read_ack before 180s must cancel SMTP escalation');
        assertEqual(harness.mockSmtpOutbox.length, 0, 'Expected 0 emails in outbox');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T2-004',
      featureId: 25,
      tier: 2,
      name: 'Invalid WebPush endpoint/keys and non-admin PUT /settings/email return 400/403 ProblemDetails',
      tags: ['notify', 'validation', 'rbac', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const badPush = await boot.memberClient.request('POST', '/api/v1/notify/webpush/subscribe', {
          body: {
            endpoint: 'ftp://invalid-scheme.example/sub',
            keys: { p256dh: 'short', auth: 'short' },
          },
        });
        assertProblemDetails(badPush.status, badPush.body, 400, 'validation_error');

        const nonAdminEmail = await boot.memberClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'disabled',
          },
        });
        assertProblemDetails(nonAdminEmail.status, nonAdminEmail.body, 403, 'forbidden');

        const badPort = await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 99999,
            smtp_user: 'bot',
            from_address: 'not-an-email',
            use_tls: true,
            inbound_mode: 'imap',
          },
        });
        assertProblemDetails(badPort.status, badPort.body, 400, 'validation_error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F25-T2-005',
      featureId: 25,
      tier: 2,
      name: 'Invalid X-Inbound-Secret, inbound_mode=disabled, and zero-vis guest email reply are rejected',
      tags: ['notify', 'email', 'guest', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const subGuestRes = await boot.guestClient.request('POST', '/api/v1/notify/webpush/subscribe', {
          body: {
            endpoint: 'https://push.example.com/sub_guest_hidden_check',
            keys: { p256dh: 'BOr7wQ_p256dh_key_guest_01', auth: 'auth_guest_01' },
          },
        });
        assertEqual(subGuestRes.status, 200, 'Guest WebPush subscribe failed');

        await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            smtp_password: 'pw',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'webhook',
            inbound_webhook_secret: 'real_secret_abc',
          },
        });
        const hiddenMentionRes = await boot.ownerClient.request(
          'POST',
          `/api/v1/conversations/${boot.hiddenConversationId}/messages`,
          {
            body: {
              body_text: 'TOP SECRET DATA @guest',
              mentions: [{ kind: 'user', id: boot.guestId }],
            },
          },
        );
        assertEqual(hiddenMentionRes.status, 201, 'Hidden mention post failed');

        const harness = requireMockHarness(target, 'selfhost', 'Requires mock clock & outbox');
        harness.advanceClockMs(185_000);
        harness.flushEscalations();

        // Zero-visibility guest must receive ZERO WebPush and ZERO SMTP leaks from hiddenConversationId
        assertEqual(
          harness.dispatchedWebPushes.length,
          0,
          'Zero-visibility guest must receive 0 WebPush notifications for hiddenConversationId',
        );
        assertEqual(
          harness.mockSmtpOutbox.length,
          0,
          'Zero-visibility guest must receive 0 SMTP emails for hiddenConversationId',
        );

        // Mint a valid HMAC Reply-To token targeting hiddenConversationId for guest
        const guestReplyTo = harness.mintReplyToAddress({
          channelId: boot.channelId,
          conversationId: boot.hiddenConversationId,
          userId: boot.guestId,
        });

        // 1. Bad webhook secret -> 401
        const badSecret = await target.client.request('POST', '/api/v1/webhooks/email/inbound', {
          headers: { 'X-Inbound-Secret': 'wrong_secret' },
          body: {
            from: 'guest@tinadec.local',
            to: guestReplyTo,
            message_id: '<g1@mail>',
            text: 'hi',
          },
        });
        assertProblemDetails(badSecret.status, badSecret.body, 401, 'unauthorized');

        // 2. Zero-vis guest trying to reply to hiddenConversationId -> 403 and 0 messages inserted
        const guestReply = await target.client.request('POST', '/api/v1/webhooks/email/inbound', {
          headers: { 'X-Inbound-Secret': 'real_secret_abc' },
          body: {
            from: 'guest@tinadec.local',
            to: guestReplyTo,
            message_id: '<g2@mail>',
            text: 'sneaking into hidden conv',
          },
        });
        assertProblemDetails(guestReply.status, guestReply.body, 403, 'forbidden');
        assertEqual(
          harness.getMessages(boot.channelId, boot.hiddenConversationId).filter(
            (m) => m.sender_id === boot.guestId,
          ).length,
          0,
          'Rejected guest email reply must insert 0 messages',
        );

        // 3. inbound_mode=imap must reject /api/v1/webhooks/email/inbound with 409 (even without X-Inbound-Secret)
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
        const imapModeWebhookRes = await target.client.request(
          'POST',
          '/api/v1/webhooks/email/inbound',
          {
            body: {
              from: 'owner@tinadec.local',
              to: harness.mintReplyToAddress({
                channelId: boot.channelId,
                conversationId: boot.conversationId,
                userId: boot.ownerId,
              }),
              message_id: '<imap-mode-wh@mail>',
              text: 'unauthenticated bypass attempt',
            },
          },
        );
        assertProblemDetails(
          imapModeWebhookRes.status,
          imapModeWebhookRes.body,
          409,
          'email_inbound_disabled',
        );

        // Cross-channel pollImapInbox must reject token targeting another channel
        const otherChannelBoot = await bootstrapM3Channel(ctx, target, { channelId: 'chn_imap_disabled' });
        harness.injectImapReply({
          channel_id: boot.channelId,
          from: 'owner@tinadec.local',
          to: harness.mintReplyToAddress({
            channelId: otherChannelBoot.channelId,
            conversationId: otherChannelBoot.conversationId,
            userId: otherChannelBoot.ownerId,
          }),
          subject: 'Cross channel',
          message_id: '<cross-imap@mail>',
          text: 'cross channel attempt',
        });
        const crossPoll = harness.pollImapInbox();
        assertEqual(crossPoll[0]!.accepted, false, 'Cross-channel IMAP reply must be rejected');

        // 4. inbound_mode=disabled -> 409
        await boot.ownerClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'smtp.tinadec.local',
            smtp_port: 587,
            smtp_user: 'bot',
            smtp_password: 'pw',
            from_address: 'denv@tinadec.local',
            use_tls: true,
            inbound_mode: 'disabled',
          },
        });
        const disabledRes = await target.client.request('POST', '/api/v1/webhooks/email/inbound', {
          body: {
            from: 'guest@tinadec.local',
            to: guestReplyTo,
            message_id: '<g3@mail>',
            text: 'disabled',
          },
        });
        assertProblemDetails(disabledRes.status, disabledRes.body, 409, 'email_inbound_disabled');
      },
    }),
  );
}
