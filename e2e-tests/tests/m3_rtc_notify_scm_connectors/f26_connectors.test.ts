import crypto from 'node:crypto';
import { generateEd25519KeyPair } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapM3Channel,
  requireMockHarness,
  resolveM3ChannelTarget,
  signLarkWebhook,
  signOneBotSha1,
  signQqEd25519,
  signSlackWebhook,
  signWecomSha1,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T1-001',
      featureId: 26,
      tier: 1,
      name: 'QQ Official (Ed25519) & OneBot v11 connectors bridge inbound/outbound messages and seal credentials',
      tags: ['connectors', 'qq', 'onebot', 'aes-gcm'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const qqKey = generateEd25519KeyPair('qq_bot');

        const qqOfficial = await boot.ownerClient.request<{ id: string }>(
          'POST',
          '/api/v1/connectors/qq',
          {
            body: {
              conversation_id: boot.conversationId,
              external_channel_id: 'qq_guild_1001',
              credentials: {
                app_id: '10203040',
                client_secret: 'qq_client_secret_xyz',
                ed25519_public_key_pem: qqKey.publicKeyPem,
              },
              sync_mode: 'bidirectional',
              enabled: true,
            },
          },
        );
        assertEqual(qqOfficial.status, 200, `QQ Official upsert failed: ${qqOfficial.rawText}`);
        assert(qqOfficial.body.id.startsWith('con_'), 'Expected con_ ID');

        const ts = String(Math.floor(Date.now() / 1000));
        const qqBody = JSON.stringify({
          op: 0,
          t: 'GROUP_AT_MESSAGE_CREATE',
          d: {
            id: 'qq_msg_101',
            content: 'Hello from QQ Official',
            author: { member_openid: 'openid_alice', nickname: 'Alice' },
          },
        });
        const inRes = await target.client.request<{ ok: boolean; message_id: string }>(
          'POST',
          `/api/v1/webhooks/connectors/qq/${qqOfficial.body.id}`,
          {
            rawBody: qqBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Signature-Timestamp': ts,
              'X-Signature-Ed25519': signQqEd25519(qqKey.privateKeyPem, ts, qqBody),
            },
          },
        );
        assertEqual(inRes.status, 200, `QQ Official inbound failed: ${inRes.rawText}`);

        // OneBot v11 binding
        const oneBotToken = 'onebot_secret_tok_777';
        const oneBot = await boot.ownerClient.request<{ id: string }>(
          'POST',
          '/api/v1/connectors/qq',
          {
            body: {
              conversation_id: boot.conversationId,
              external_channel_id: '987654321',
              credentials: { access_token: oneBotToken },
              sync_mode: 'bidirectional',
            },
          },
        );
        assertEqual(oneBot.status, 200, 'OneBot upsert failed');
        const obBody = JSON.stringify({
          post_type: 'message',
          message_type: 'group',
          group_id: 987654321,
          message_id: 556677,
          user_id: 112233,
          sender: { nickname: 'OneBotUser' },
          raw_message: 'OneBot v11 ping',
        });
        const obRes = await target.client.request<{ ok: boolean }>(
          'POST',
          `/api/v1/webhooks/connectors/qq/${oneBot.body.id}`,
          {
            rawBody: obBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Signature': signOneBotSha1(oneBotToken, obBody),
            },
          },
        );
        assertEqual(obRes.status, 200, 'OneBot inbound failed');

        // Post Denv message -> verify outbound dispatch to both QQ bindings
        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: { body_text: 'Reply from TinadecDenv' },
        });
        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound trace & secret audit');
        assert(
          harness.outboundConnectorDispatches.filter((d) => d.platform === 'qq').length >= 2,
          'Expected outbound dispatch to QQ bindings',
        );
        const audit = harness.inspectEncryptedSecrets(boot.channelId);
        assert(
          audit.connector_bindings.every((b) => b.credentials_enc.startsWith('enc_v1:')),
          'Connector credentials must be AES-GCM sealed',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T1-002',
      featureId: 26,
      tier: 1,
      name: 'WeCom (SHA1 msg_signature) & WeChat connectors ingest unbound [企微] badge and dispatch outbound',
      tags: ['connectors', 'wecom', 'wechat', 'sha1'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const wecomToken = 'wecom_verify_token_abc';

        const binding = await boot.ownerClient.request<{ id: string }>(
          'POST',
          '/api/v1/connectors/wecom',
          {
            body: {
              conversation_id: boot.conversationId,
              external_channel_id: 'wecom_chat_01',
              credentials: { corp_id: 'ww123', token: wecomToken, corp_secret: 'csec_123' },
            },
          },
        );
        assertEqual(binding.status, 200, 'WeCom upsert failed');

        const ts = '1795762800';
        const nonce = 'nonce_wecom_1';
        const encrypt = 'enc_payload_sample';
        const body = JSON.stringify({
          Encrypt: encrypt,
          MsgId: 'wc_msg_001',
          FromUserName: 'zhangsan',
          FromDisplayName: '张工',
          Content: '来自企业微信的进度同步',
        });
        const sig = signWecomSha1(wecomToken, ts, nonce, encrypt);
        const inRes = await target.client.request<{ ok: boolean; message_id: string }>(
          'POST',
          `/api/v1/webhooks/connectors/wecom/${binding.body.id}`,
          {
            query: { timestamp: ts, nonce, msg_signature: sig },
            rawBody: body,
            headers: { 'Content-Type': 'application/json' },
          },
        );
        assertEqual(inRes.status, 200, `WeCom inbound failed: ${inRes.rawText}`);

        const msgs = await boot.ownerClient.request<{
          items: Array<{ id: string; sender_kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${boot.conversationId}/messages`);
        const wcMsg = msgs.body.items.find((m) => m.id === inRes.body.message_id)!;
        assertEqual(wcMsg.sender_kind, 'connector_external', 'Expected connector_external');
        assertEqual(wcMsg.payload_json.display_badge, '[企微] 张工', 'Expected [企微] badge');

        // Also test WeChat connector binding + inbound HMAC webhook + [微信] badge
        const wechatSecret = 'wechat_webhook_secret_xyz';
        const wechatBinding = await boot.ownerClient.request<{ id: string }>(
          'POST',
          '/api/v1/connectors/wechat',
          {
            body: {
              conversation_id: boot.conversationId,
              external_channel_id: 'wx_room_01',
              credentials: { webhook_secret: wechatSecret },
            },
          },
        );
        assertEqual(wechatBinding.status, 200, 'WeChat upsert failed');

        const wechatBody = JSON.stringify({
          msg_id: 'wx_msg_002',
          from_user_id: 'wx_li',
          from_user_name: '李工',
          text: '来自微信插件的消息',
        });
        const wechatSig = crypto
          .createHmac('sha256', wechatSecret)
          .update(wechatBody, 'utf8')
          .digest('hex');
        const wechatIn = await target.client.request<{ ok: boolean; message_id: string }>(
          'POST',
          `/api/v1/webhooks/connectors/wechat/${wechatBinding.body.id}`,
          {
            rawBody: wechatBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Wechat-Signature': wechatSig,
            },
          },
        );
        assertEqual(wechatIn.status, 200, `WeChat inbound failed: ${wechatIn.rawText}`);

        const msgsAfterWx = await boot.ownerClient.request<{
          items: Array<{ id: string; sender_kind: string; payload_json: Record<string, unknown> }>;
        }>('GET', `/api/v1/conversations/${boot.conversationId}/messages`);
        const wxMsg = msgsAfterWx.body.items.find((m) => m.id === wechatIn.body.message_id)!;
        assertEqual(wxMsg.sender_kind, 'connector_external', 'Expected connector_external for WeChat');
        assertEqual(wxMsg.payload_json.display_badge, '[微信] 李工', 'Expected [微信] badge');

        // Post Denv reply -> verify outbound dispatches for BOTH WeCom and WeChat
        const replyRes = await boot.ownerClient.request(
          'POST',
          `/api/v1/conversations/${boot.conversationId}/messages`,
          { body: { body_text: 'Denv reply to WeCom and WeChat' } },
        );
        assertEqual(replyRes.status, 201, 'Denv reply post failed');

        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound connector trace');
        assert(
          harness.outboundConnectorDispatches.some(
            (d) => d.platform === 'wecom' && d.connector_id === binding.body.id,
          ),
          'Expected outbound dispatch to WeCom binding',
        );
        assert(
          harness.outboundConnectorDispatches.some(
            (d) => d.platform === 'wechat' && d.connector_id === wechatBinding.body.id,
          ),
          'Expected outbound dispatch to WeChat binding',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T1-003',
      featureId: 26,
      tier: 1,
      name: 'Lark connector verifies X-Lark-Signature, handles url_verification, message ingest & card callback',
      tags: ['connectors', 'lark', 'card-callback'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const encKey = 'lark_encrypt_key_001';

        const binding = await boot.ownerClient.request<{ id: string }>(
          'POST',
          '/api/v1/connectors/lark',
          {
            body: {
              conversation_id: boot.conversationId,
              external_channel_id: 'oc_lark_group_1',
              credentials: { app_id: 'cli_a1', app_secret: 'sec_a1', encrypt_key: encKey },
            },
          },
        );
        assertEqual(binding.status, 200, 'Lark upsert failed');

        const wiRes = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Lark Card Task', status: 'todo' },
        });

        const challengeBody = JSON.stringify({ type: 'url_verification', challenge: 'chal_lark_99' });
        const ts = '1795762800';
        const nonce = 'n_lark';
        const chalRes = await target.client.request<{ challenge: string }>(
          'POST',
          `/api/v1/webhooks/connectors/lark/${binding.body.id}`,
          {
            rawBody: challengeBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Lark-Request-Timestamp': ts,
              'X-Lark-Request-Nonce': nonce,
              'X-Lark-Signature': signLarkWebhook(encKey, ts, nonce, challengeBody),
            },
          },
        );
        assertEqual(chalRes.status, 200, 'Lark url_verification failed');
        assertEqual(chalRes.body.challenge, 'chal_lark_99', 'Lark challenge echo mismatch');

        const cardBody = JSON.stringify({
          action: { value: { work_item_id: wiRes.body.id, status: 'in_progress' } },
        });
        const cardRes = await target.client.request<{ ok: boolean; status: string }>(
          'POST',
          `/api/v1/webhooks/connectors/lark/${binding.body.id}`,
          {
            rawBody: cardBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Lark-Request-Timestamp': ts,
              'X-Lark-Request-Nonce': nonce,
              'X-Lark-Signature': signLarkWebhook(encKey, ts, nonce, cardBody),
            },
          },
        );
        assertEqual(cardRes.status, 200, 'Lark card callback failed');
        assertEqual(cardRes.body.status, 'in_progress', 'Card callback must update work item status');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T1-004',
      featureId: 26,
      tier: 1,
      name: 'Slack connector verifies v0= HMAC-SHA256 + timestamp, url_verification, and bidirectional bridging',
      tags: ['connectors', 'slack', 'hmac'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const signingSecret = 'slack_signing_secret_abc';

        const binding = await boot.ownerClient.request<{ id: string }>(
          'POST',
          '/api/v1/connectors/slack',
          {
            body: {
              conversation_id: boot.conversationId,
              external_channel_id: 'C01SLACK99',
              credentials: { signing_secret: signingSecret, bot_token: 'xoxb-123' },
            },
          },
        );
        assertEqual(binding.status, 200, 'Slack upsert failed');

        const nowSec = Math.floor(Date.now() / 1000);
        const chalBody = JSON.stringify({ type: 'url_verification', challenge: 'slk_chal_42' });
        const chalRes = await target.client.request<{ challenge: string }>(
          'POST',
          `/api/v1/webhooks/connectors/slack/${binding.body.id}`,
          {
            rawBody: chalBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Slack-Request-Timestamp': String(nowSec),
              'X-Slack-Signature': signSlackWebhook(signingSecret, nowSec, chalBody),
            },
          },
        );
        assertEqual(chalRes.status, 200, 'Slack url_verification failed');
        assertEqual(chalRes.body.challenge, 'slk_chal_42', 'Slack challenge mismatch');

        const msgBody = JSON.stringify({
          event_id: 'Ev_SLK_100',
          event: { type: 'message', user: 'U01BOB', user_name: 'Bob', text: 'Slack sync hello' },
        });
        const msgRes = await target.client.request<{ ok: boolean; message_id: string }>(
          'POST',
          `/api/v1/webhooks/connectors/slack/${binding.body.id}`,
          {
            rawBody: msgBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Slack-Request-Timestamp': String(nowSec),
              'X-Slack-Signature': signSlackWebhook(signingSecret, nowSec, msgBody),
            },
          },
        );
        assertEqual(msgRes.status, 200, 'Slack inbound message failed');

        // Outbound Denv reply -> verify outbound dispatch to Slack
        const replyRes = await boot.ownerClient.request(
          'POST',
          `/api/v1/conversations/${boot.conversationId}/messages`,
          { body: { body_text: 'Denv outbound to Slack' } },
        );
        assertEqual(replyRes.status, 201, 'Denv reply post failed');
        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound connector trace');
        assert(
          harness.outboundConnectorDispatches.some(
            (d) =>
              d.platform === 'slack' &&
              d.connector_id === binding.body.id &&
              d.external_channel_id === 'C01SLACK99',
          ),
          'Expected outbound Slack dispatch for bidirectional bridging',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T1-005',
      featureId: 26,
      tier: 1,
      name: 'Telegram verifies X-Telegram-Bot-Api-Secret-Token and GET /api/v1/connectors redacts credentials',
      tags: ['connectors', 'telegram', 'redaction'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const tgBotTok = '123456:ABC-DEF_telegram_bot_token';
        const tgSecret = 'tg_webhook_secret_xyz';

        const binding = await boot.ownerClient.request<Record<string, unknown>>(
          'POST',
          '/api/v1/connectors/telegram',
          {
            body: {
              conversation_id: boot.conversationId,
              external_channel_id: '-100998877',
              credentials: { bot_token: tgBotTok, secret_token: tgSecret },
            },
          },
        );
        assertEqual(binding.status, 200, 'Telegram upsert failed');
        assert(!('credentials' in binding.body), 'credentials must not appear in ConnectorBindingDto');
        assert(!binding.rawText.includes(tgBotTok), 'bot_token leaked in upsert response');

        const listRes = await boot.ownerClient.request<{ items: Array<Record<string, unknown>> }>(
          'GET',
          '/api/v1/connectors',
        );
        assertEqual(listRes.status, 200, 'GET /connectors failed');
        assertEqual(listRes.body.items.length, 1, 'Expected 1 connector binding');
        assert(!listRes.rawText.includes(tgBotTok), 'bot_token leaked in GET /connectors');
        assert(!listRes.rawText.includes(tgSecret), 'secret_token leaked in GET /connectors');

        const updateRes = await target.client.request<{ ok: boolean }>(
          'POST',
          `/api/v1/webhooks/connectors/telegram/${String(binding.body.id)}`,
          {
            headers: { 'X-Telegram-Bot-Api-Secret-Token': tgSecret },
            body: {
              update_id: 9001,
              message: {
                message_id: 12,
                from: { id: 777, username: 'tg_alice' },
                text: 'Telegram update arrived',
              },
            },
          },
        );
        assertEqual(updateRes.status, 200, 'Telegram webhook failed');
      },
    }),
  );

  // --- Tier 2 (6 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T2-001',
      featureId: 26,
      tier: 2,
      name: 'Invalid platform signatures (Slack v0, Lark SHA256, WeCom SHA1, OneBot SHA1, Telegram secret) return 401',
      tags: ['connectors', 'security', 'signature', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const slk = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'C_BAD_SIG',
            credentials: { signing_secret: 'slk_real_sec' },
          },
        });
        const lrk = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/lark', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'oc_bad_sig',
            credentials: { encrypt_key: 'lrk_real_key' },
          },
        });
        const wc = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/wecom', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'wc_bad_sig',
            credentials: { token: 'wc_real_tok' },
          },
        });
        const qq = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/qq', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'qq_bad_sig',
            credentials: { access_token: 'ob_real_tok' },
          },
        });
        const tg = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/telegram', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: '-1001',
            credentials: { bot_token: '123:tok', secret_token: 'tg_real_sec' },
          },
        });

        const nowSec = Math.floor(Date.now() / 1000);
        const rSlk = await target.client.request('POST', `/api/v1/webhooks/connectors/slack/${slk.body.id}`, {
          headers: { 'X-Slack-Request-Timestamp': String(nowSec), 'X-Slack-Signature': 'v0=bad' },
          body: { event: { text: 'bad' } },
        });
        assertProblemDetails(rSlk.status, rSlk.body, 401, 'invalid_webhook_signature');

        const rLrk = await target.client.request('POST', `/api/v1/webhooks/connectors/lark/${lrk.body.id}`, {
          headers: { 'X-Lark-Request-Timestamp': '1', 'X-Lark-Request-Nonce': '2', 'X-Lark-Signature': 'bad' },
          body: { text: 'bad' },
        });
        assertProblemDetails(rLrk.status, rLrk.body, 401, 'invalid_webhook_signature');

        const rWc = await target.client.request('POST', `/api/v1/webhooks/connectors/wecom/${wc.body.id}`, {
          query: { timestamp: '1', nonce: '2', msg_signature: 'bad' },
          body: { Content: 'bad' },
        });
        assertProblemDetails(rWc.status, rWc.body, 401, 'invalid_webhook_signature');

        const rQq = await target.client.request('POST', `/api/v1/webhooks/connectors/qq/${qq.body.id}`, {
          headers: { Authorization: 'Bearer wrong_ob_tok' },
          body: { raw_message: 'bad' },
        });
        assertProblemDetails(rQq.status, rQq.body, 401, 'invalid_webhook_signature');

        const rTg = await target.client.request('POST', `/api/v1/webhooks/connectors/telegram/${tg.body.id}`, {
          headers: { 'X-Telegram-Bot-Api-Secret-Token': 'wrong_tg_sec' },
          body: { update_id: 1, message: { text: 'bad' } },
        });
        assertProblemDetails(rTg.status, rTg.body, 401, 'invalid_webhook_signature');

        // Empty-secret forgery protection: bindings created without signing secrets must reject ""-signed webhooks
        const slkNoSec = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'C_NO_SEC',
            credentials: { bot_token: 'xoxb-only-token' },
          },
        });
        assertEqual(slkNoSec.status, 200, 'Slack socket-mode upsert failed');
        const forgeSlkBody = JSON.stringify({ event_id: 'Ev_forge', event: { text: 'forged' } });
        const forgeSlk = await target.client.request(
          'POST',
          `/api/v1/webhooks/connectors/slack/${slkNoSec.body.id}`,
          {
            rawBody: forgeSlkBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Slack-Request-Timestamp': String(nowSec),
              'X-Slack-Signature': signSlackWebhook('', nowSec, forgeSlkBody),
            },
          },
        );
        assertProblemDetails(forgeSlk.status, forgeSlk.body, 401, 'invalid_webhook_signature');

        const lrkNoSec = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/lark', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'oc_no_sec',
            credentials: { app_id: 'cli_only' },
          },
        });
        assertEqual(lrkNoSec.status, 200, 'Lark long-conn upsert failed');
        const forgeLrkBody = JSON.stringify({ event_id: 'ev_forge_lrk', text: 'forged' });
        const forgeLrk = await target.client.request(
          'POST',
          `/api/v1/webhooks/connectors/lark/${lrkNoSec.body.id}`,
          {
            rawBody: forgeLrkBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Lark-Request-Timestamp': '1',
              'X-Lark-Request-Nonce': '2',
              'X-Lark-Signature': signLarkWebhook('', '1', '2', forgeLrkBody),
            },
          },
        );
        assertProblemDetails(forgeLrk.status, forgeLrk.body, 401, 'invalid_webhook_signature');

        const wcNoSec = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/wecom', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'wc_no_sec',
            credentials: { corp_secret: 'csec_only' },
          },
        });
        assertEqual(wcNoSec.status, 200, 'WeCom secret-only upsert failed');
        const forgeWcBody = JSON.stringify({ Encrypt: 'enc_forge', Content: 'forged' });
        const forgeWc = await target.client.request(
          'POST',
          `/api/v1/webhooks/connectors/wecom/${wcNoSec.body.id}`,
          {
            query: {
              timestamp: '1',
              nonce: '2',
              msg_signature: signWecomSha1('', '1', '2', 'enc_forge'),
            },
            rawBody: forgeWcBody,
            headers: { 'Content-Type': 'application/json' },
          },
        );
        assertProblemDetails(forgeWc.status, forgeWc.body, 401, 'invalid_webhook_signature');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T2-002',
      featureId: 26,
      tier: 2,
      name: 'Slack >300s timestamp replay attack is rejected (401) and duplicate external_msg_id is deduplicated',
      tags: ['connectors', 'replay', 'idempotency', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const slkSec = 'slack_replay_sec';

        const slk = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'C_REPLAY',
            credentials: { signing_secret: slkSec },
          },
        });

        // 1. Stale Slack timestamp (> 300s) even with valid HMAC -> 401
        const staleTs = Math.floor(Date.now() / 1000) - 360;
        const staleBody = JSON.stringify({ event_id: 'Ev_stale', event: { text: 'replay' } });
        const staleRes = await target.client.request(
          'POST',
          `/api/v1/webhooks/connectors/slack/${slk.body.id}`,
          {
            rawBody: staleBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Slack-Request-Timestamp': String(staleTs),
              'X-Slack-Signature': signSlackWebhook(slkSec, staleTs, staleBody),
            },
          },
        );
        assertProblemDetails(staleRes.status, staleRes.body, 401, 'stale_webhook_timestamp');

        // 2. Duplicate external_msg_id on Telegram -> idempotent dedup
        const tgSec = 'tg_dedup_sec';
        const tg = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/telegram', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: '-100222',
            credentials: { bot_token: '123:tok', secret_token: tgSec },
          },
        });
        const payload = {
          update_id: 50505,
          message: { message_id: 1, from: { id: 9, username: 'u9' }, text: 'Once only' },
        };
        const r1 = await target.client.request<{ deduplicated: boolean }>(
          'POST',
          `/api/v1/webhooks/connectors/telegram/${tg.body.id}`,
          { headers: { 'X-Telegram-Bot-Api-Secret-Token': tgSec }, body: payload },
        );
        const r2 = await target.client.request<{ deduplicated: boolean }>(
          'POST',
          `/api/v1/webhooks/connectors/telegram/${tg.body.id}`,
          { headers: { 'X-Telegram-Bot-Api-Secret-Token': tgSec }, body: payload },
        );
        assertEqual(r1.body.deduplicated, false, 'First delivery must not be deduplicated');
        assertEqual(r2.body.deduplicated, true, 'Duplicate external_msg_id must be deduplicated');

        const msgs = await boot.ownerClient.request<{ items: Array<{ body_text: string }> }>(
          'GET',
          `/api/v1/conversations/${boot.conversationId}/messages`,
        );
        assertEqual(msgs.body.items.length, 1, 'Only 1 message must exist after duplicate webhook');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T2-003',
      featureId: 26,
      tier: 2,
      name: 'sync_mode (inbound_only / outbound_only) and enabled=false enforce directional and pause guards',
      tags: ['connectors', 'sync-mode', 'boundary'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const tgSec = 'tg_mode_sec';

        // 1. inbound_only blocks outbound dispatches
        const b = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/telegram', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: '-100333',
            credentials: { bot_token: '123:tok', secret_token: tgSec },
            sync_mode: 'inbound_only',
            enabled: true,
          },
        });
        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: { body_text: 'Should not go to Telegram' },
        });
        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound dispatch log');
        assertEqual(
          harness.outboundConnectorDispatches.length,
          0,
          'inbound_only must block outbound dispatch',
        );

        // 2. outbound_only rejects inbound webhook (403)
        await boot.ownerClient.request('POST', '/api/v1/connectors/telegram', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: '-100333',
            credentials: { bot_token: '123:tok', secret_token: tgSec },
            sync_mode: 'outbound_only',
            enabled: true,
          },
        });
        const inBlocked = await target.client.request(
          'POST',
          `/api/v1/webhooks/connectors/telegram/${b.body.id}`,
          {
            headers: { 'X-Telegram-Bot-Api-Secret-Token': tgSec },
            body: { update_id: 1, message: { from: { id: 1 }, text: 'blocked' } },
          },
        );
        assertProblemDetails(inBlocked.status, inBlocked.body, 403, 'connector_inbound_disabled');

        // 3. enabled=false blocks both inbound (409) and outbound
        await boot.ownerClient.request('POST', '/api/v1/connectors/telegram', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: '-100333',
            credentials: { bot_token: '123:tok', secret_token: tgSec },
            sync_mode: 'bidirectional',
            enabled: false,
          },
        });
        const disabledIn = await target.client.request(
          'POST',
          `/api/v1/webhooks/connectors/telegram/${b.body.id}`,
          {
            headers: { 'X-Telegram-Bot-Api-Secret-Token': tgSec },
            body: { update_id: 2, message: { from: { id: 1 }, text: 'disabled' } },
          },
        );
        assertProblemDetails(disabledIn.status, disabledIn.body, 409, 'connector_disabled');
        await boot.ownerClient.request('POST', `/api/v1/conversations/${boot.conversationId}/messages`, {
          body: { body_text: 'Still paused' },
        });
        assertEqual(harness.outboundConnectorDispatches.length, 0, 'enabled=false must block outbound');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T2-004',
      featureId: 26,
      tier: 2,
      name: 'Unsupported platform, missing credentials, and non-admin connector upsert return 400/403',
      tags: ['connectors', 'validation', 'rbac', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const badPlat = await boot.ownerClient.request('POST', '/api/v1/connectors/irc_legacy', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: '#general',
            credentials: { token: 'x' },
          },
        });
        assertProblemDetails(badPlat.status, badPlat.body, 400, 'validation_error');

        const missingCreds = await boot.ownerClient.request('POST', '/api/v1/connectors/telegram', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: '-1001',
            credentials: { bot_token: 'only_bot_token' },
          },
        });
        assertProblemDetails(missingCreds.status, missingCreds.body, 400, 'validation_error');

        const nonAdmin = await boot.memberClient.request('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'C1',
            credentials: { signing_secret: 'sec' },
          },
        });
        assertProblemDetails(nonAdmin.status, nonAdmin.body, 403, 'forbidden');

        // Lark interactive card callback with invalid work item status must return 400 validation_error
        const lrkKey = 'lrk_card_val_key';
        const lrkBind = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/lark', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'oc_card_val',
            credentials: { encrypt_key: lrkKey },
          },
        });
        const wiRes = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Card status guard item', status: 'todo' },
        });
        const badCardBody = JSON.stringify({
          action: { value: { work_item_id: wiRes.body.id, status: 'arbitrary_invalid_status' } },
        });
        const badCardRes = await target.client.request(
          'POST',
          `/api/v1/webhooks/connectors/lark/${lrkBind.body.id}`,
          {
            rawBody: badCardBody,
            headers: {
              'Content-Type': 'application/json',
              'X-Lark-Request-Timestamp': '1',
              'X-Lark-Request-Nonce': '2',
              'X-Lark-Signature': signLarkWebhook(lrkKey, '1', '2', badCardBody),
            },
          },
        );
        assertProblemDetails(badCardRes.status, badCardRes.body, 400, 'validation_error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T2-005',
      featureId: 26,
      tier: 2,
      name: 'Cross-channel connector binding is rejected (404) and connector echo loops are suppressed',
      tags: ['connectors', 'isolation', 'echo-loop', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const chnA = await bootstrapM3Channel(ctx, target, { channelId: 'chn_conn_a' });
        const chnB = await bootstrapM3Channel(ctx, target, { channelId: 'chn_conn_b' });

        const crossBind = await chnA.ownerClient.request('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: chnB.conversationId,
            external_channel_id: 'C_STEAL',
            credentials: { signing_secret: 'sec' },
          },
        });
        assertProblemDetails(crossBind.status, crossBind.body, 404, 'conversation_not_found');

        // Verify inbound message from Slack connector X does NOT echo back out to Slack connector X
        const slkSec = 'echo_slk_sec';
        const slk = await chnA.ownerClient.request<{ id: string }>('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: chnA.conversationId,
            external_channel_id: 'C_ECHO',
            credentials: { signing_secret: slkSec },
            sync_mode: 'bidirectional',
          },
        });
        const nowSec = Math.floor(Date.now() / 1000);
        const body = JSON.stringify({
          event_id: 'Ev_echo_1',
          event: { user: 'U1', user_name: 'EchoTest', text: 'Do not echo me back to Slack' },
        });
        const slkIn = await target.client.request<{ ok: boolean; message_id: string }>(
          'POST',
          `/api/v1/webhooks/connectors/slack/${slk.body.id}`,
          {
            rawBody: body,
            headers: {
              'Content-Type': 'application/json',
              'X-Slack-Request-Timestamp': String(nowSec),
              'X-Slack-Signature': signSlackWebhook(slkSec, nowSec, body),
            },
          },
        );
        assertEqual(slkIn.status, 200, `Slack inbound webhook failed: ${slkIn.rawText}`);
        assertEqual(slkIn.body.ok, true, 'Expected ok=true on Slack inbound webhook');
        const convMsgs = await chnA.ownerClient.request<{
          items: Array<{ id: string; body_text: string }>;
        }>('GET', `/api/v1/conversations/${chnA.conversationId}/messages`);
        assert(
          convMsgs.body.items.some(
            (m) => m.id === slkIn.body.message_id && m.body_text === 'Do not echo me back to Slack',
          ),
          'Inbound Slack message must actually be ingested before checking echo suppression',
        );

        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound dispatch trace');
        assertEqual(
          harness.outboundConnectorDispatches.filter((d) => d.connector_id === slk.body.id).length,
          0,
          'Echo-loop suppression must prevent connector from echoing its own inbound message',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F26-T2-006',
      featureId: 26,
      tier: 2,
      name: 'Unbound [Platform] Name connector_external identity has restricted permissions: cannot invoke admin/shell/approval or access other conversations',
      tags: ['connectors', 'rbac', 'connector_external', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const harness = requireMockHarness(
          target,
          'selfhost',
          'Requires external connector identity token & approval seed',
        );

        const apr = harness.seedApproval({
          channelId: boot.channelId,
          conversationId: boot.conversationId,
          toolName: 'shell.exec',
          riskLevel: 'high',
          eligibleApproverIds: [boot.ownerId],
        });

        // Mint an unbound external identity token ([QQ] Bob) bound strictly to boot.conversationId
        const extToken = harness.mintExternalConnectorToken({
          channelId: boot.channelId,
          platform: 'qq',
          externalUserId: 'qq_bob_99',
          displayName: 'Bob',
          conversationId: boot.conversationId,
        });
        const extClient = target.client.withBearer(extToken);

        // 1. Allowed: post message in the bound conversation
        const okPost = await extClient.request<{ sender_kind: string }>(
          'POST',
          `/api/v1/conversations/${boot.conversationId}/messages`,
          { body: { body_text: 'Hello from unbound [QQ] Bob' } },
        );
        assertEqual(okPost.status, 201, 'Bound conversation post should succeed');
        assertEqual(okPost.body.sender_kind, 'connector_external', 'Expected connector_external sender_kind');

        // 2. Denied: access another conversation in the same channel
        const otherConvGet = await extClient.request(
          'GET',
          `/api/v1/conversations/${boot.hiddenConversationId}/messages`,
        );
        assertProblemDetails(otherConvGet.status, otherConvGet.body, 403, 'forbidden');

        const otherConvPost = await extClient.request(
          'POST',
          `/api/v1/conversations/${boot.hiddenConversationId}/messages`,
          { body: { body_text: 'Cross-conversation injection' } },
        );
        assertProblemDetails(otherConvPost.status, otherConvPost.body, 403, 'forbidden');

        // 3. Denied: admin endpoints (SCM, Email settings, Connectors, Roles)
        const adminScm = await extClient.request('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/Hack',
            access_token: 'tok',
          },
        });
        assertProblemDetails(adminScm.status, adminScm.body, 403, 'connector_external_forbidden');

        const adminEmail = await extClient.request('PUT', '/api/v1/settings/email', {
          body: {
            smtp_host: 'evil.local',
            smtp_port: 587,
            smtp_user: 'x',
            from_address: 'x@evil.local',
            use_tls: true,
            inbound_mode: 'disabled',
          },
        });
        assertProblemDetails(adminEmail.status, adminEmail.body, 403, 'connector_external_forbidden');

        const adminConn = await extClient.request('POST', '/api/v1/connectors/slack', {
          body: {
            conversation_id: boot.conversationId,
            external_channel_id: 'C_EVIL',
            credentials: { signing_secret: 'sec' },
          },
        });
        assertProblemDetails(adminConn.status, adminConn.body, 403, 'connector_external_forbidden');

        // 4. Denied: approve approval_requests or query attachments/work
        const approveAttempt = await extClient.request(
          'POST',
          `/api/v1/exec/approvals/${apr.id}/decision`,
          { body: { decision: 'approved', reason: 'external bypass attempt' } },
        );
        assertProblemDetails(
          approveAttempt.status,
          approveAttempt.body,
          403,
          'connector_external_forbidden',
        );
        assertEqual(
          harness.getApproval(boot.channelId, apr.id)!.status,
          'pending',
          'Approval must remain pending',
        );

        const attAttempt = await extClient.request('GET', '/api/v1/attachments/att_secret_1');
        assertProblemDetails(attAttempt.status, attAttempt.body, 403, 'connector_external_forbidden');

        // 5. Denied: create SFU RTC room or forge non-text message kinds (agent_report / work_card)
        const rtcAttempt = await extClient.request('POST', '/api/v1/rtc/rooms', {
          body: { conversation_id: boot.conversationId, media_kind: 'audio' },
        });
        assertProblemDetails(rtcAttempt.status, rtcAttempt.body, 403, 'connector_external_forbidden');

        const forgedKindAttempt = await extClient.request(
          'POST',
          `/api/v1/conversations/${boot.conversationId}/messages`,
          { body: { kind: 'agent_report', body_text: 'Forged agent report' } },
        );
        assertProblemDetails(
          forgedKindAttempt.status,
          forgedKindAttempt.body,
          403,
          'connector_external_forbidden',
        );
      },
    }),
  );
}
