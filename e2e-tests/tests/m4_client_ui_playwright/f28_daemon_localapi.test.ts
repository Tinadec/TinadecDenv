import { runNative } from './_current_client.ts';
import crypto from 'node:crypto';
import path from 'node:path';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import {
  defineE2ETest,
  type TestRegistry,
} from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapLiveSelfhost,
  requireMock,
  resolveDaemonTarget,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T1-001',
      featureId: 28,
      tier: 1,
      name: 'LocalApi binds loopback 127.0.0.1 and authenticates Bearer token on proxy & /local/v1/*',
      tags: ['daemon', 'localapi', 'auth'],
      requires: ['daemon', 'selfhost'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const u = new URL(daemon.url);
        assertEqual(u.hostname, '127.0.0.1', 'LocalApi must bind strictly to 127.0.0.1');

        const healthRes = await daemon.authedClient.request<{ status: string }>(
          'GET',
          '/local/v1/health',
        );
        assertEqual(healthRes.status, 200, 'Authenticated /local/v1/health failed');
        assertEqual(healthRes.body.status, 'ok', 'Expected /local/v1/health status=ok');

        const statusRes = await daemon.authedClient.request<{ core_url: string }>(
          'GET',
          '/local/v1/office/status',
        );
        assertEqual(statusRes.status, 200, 'Authenticated /local/v1/office/status failed');

        if (!daemon.mock) {
          const sh = await bootstrapLiveSelfhost(ctx);
          const reg = await daemon.authedClient.request('PUT', '/local/v1/channels/chn_alpha/endpoint', {
            body: {
              channel_id: 'chn_alpha',
              kind: 'selfhost',
              endpoint_url: sh.url,
              channel_ticket_jwt: sh.channelTicketJwt,
              ticket_expires_at_ms: sh.ticketExpiresAtMs,
            },
          });
          assertEqual(reg.status, 200, 'Register selfhost endpoint failed');
        }

        const proxyRes = await daemon.authedClient.request<{ id?: string; channel?: { id: string } }>(
          'GET',
          '/api/v1/channels/chn_alpha/channel',
        );
        assertEqual(proxyRes.status, 200, 'Authenticated /api/v1/channels/{id}/channel failed');
        const resolvedId = proxyRes.body.channel?.id ?? proxyRes.body.id;
        assertEqual(resolvedId, 'chn_alpha', 'Channel ID mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T1-002',
      featureId: 28,
      tier: 1,
      name: '/local/ws pushes outbox.updated and channel.wire_event JSON envelopes to subscribers',
      tags: ['daemon', 'ws', 'localapi'],
      requires: ['daemon', 'selfhost'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const events: Array<{ event_type: string; channel_id?: string; payload: unknown }> = [];

        const ws = new WebSocket(`${daemon.wsUrl}?token=${encodeURIComponent(daemon.bearerToken)}`);
        ctx.onCleanup(() => ws.close());
        await new Promise<void>((resolve, reject) => {
          ws.onopen = () => resolve();
          ws.onerror = (e) => reject(new Error(`WS error: ${String(e)}`));
        });
        ws.onmessage = (ev) => {
          events.push(JSON.parse(String(ev.data)) as { event_type: string; channel_id?: string; payload: unknown });
        };
        await daemon.authedClient.request('GET', '/local/v1/health');
        await Bun.sleep(50);

        if (daemon.mock) {
          const sendRes = await daemon.authedClient.request(
            'POST',
            '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
            { body: { client_msg_id: `cmsg_${crypto.randomUUID()}`, body_text: 'WS push test' } },
          );
          assertEqual(sendRes.status, 201, 'Message send failed');
        } else {
          const sh = await bootstrapLiveSelfhost(ctx);
          const reg = await daemon.authedClient.request('PUT', '/local/v1/channels/chn_alpha/endpoint', {
            body: {
              channel_id: 'chn_alpha',
              kind: 'selfhost',
              endpoint_url: sh.url,
              channel_ticket_jwt: sh.channelTicketJwt,
              ticket_expires_at_ms: sh.ticketExpiresAtMs,
            },
          });
          assertEqual(reg.status, 200, 'Register selfhost endpoint failed');
          ws.send(
            JSON.stringify({
              command: 'im.send',
              channel_id: 'chn_alpha',
              payload: {
                client_msg_id: `cmsg_${crypto.randomUUID()}`,
                conversation_id: 'cnv_general',
                kind: 'text',
                body: 'WS push test',
              },
            }),
          );
        }

        const startWait = Date.now();
        while (
          (!events.some((e) => e.event_type === 'outbox.updated') ||
            !events.some((e) => e.event_type === 'channel.wire_event')) &&
          Date.now() - startWait < 10_000
        ) {
          await Bun.sleep(50);
        }
        assert(events.some((e) => e.event_type === 'outbox.updated'), 'Expected outbox.updated on /local/ws');
        assert(events.some((e) => e.event_type === 'channel.wire_event'), 'Expected channel.wire_event on /local/ws');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T1-003',
      featureId: 28,
      tier: 1,
      name: 'Multi-channel local cache stores official + selfhost endpoints and serves reads while offline',
      tags: ['daemon', 'sqlite', 'offline', 'cache'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(
          daemon.mock,
          ctx,
          'Multi-channel mock cache and offline toggle require mock daemon',
        );
        const chA = await daemon.authedClient.request<{ host_mode: string }>('GET', '/api/v1/channels/chn_alpha/channel');
        const chB = await daemon.authedClient.request<{ host_mode: string }>('GET', '/api/v1/channels/chn_beta/channel');
        assertEqual(chA.body.host_mode, 'selfhost', 'chn_alpha must be selfhost');
        assertEqual(chB.body.host_mode, 'official', 'chn_beta must be official');

        daemonMock.setUpstreamOnline(false);

        const cachedMsgs = await daemon.authedClient.request<{ items: unknown[]; cached_offline: boolean }>(
          'GET',
          '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
        );
        assertEqual(cachedMsgs.status, 200, 'Offline cached read must return 200');
        assertEqual(cachedMsgs.body.cached_offline, true, 'Expected cached_offline=true');
        assert(cachedMsgs.body.items.length >= 3, 'Expected cached seed messages');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T1-004',
      featureId: 28,
      tier: 1,
      name: 'Offline outbox queues im.send (uncertain) and replays deterministically on reconnect',
      tags: ['daemon', 'outbox', 'replay'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'Outbox replay requires mock daemon');
        daemonMock.setUpstreamOnline(false);

        const id1 = `cmsg_${crypto.randomUUID()}`;
        const id2 = `cmsg_${crypto.randomUUID()}`;
        await daemon.authedClient.request('POST', '/api/v1/channels/chn_alpha/conversations/cnv_general/messages', {
          body: { client_msg_id: id1, body_text: 'Queued #1' },
        });
        await daemon.authedClient.request('POST', '/api/v1/channels/chn_alpha/conversations/cnv_general/messages', {
          body: { client_msg_id: id2, body_text: 'Queued #2' },
        });

        daemonMock.setUpstreamOnline(true);
        const replayed = await daemonMock.replayOutbox();
        assertEqual(replayed.length, 2, 'Expected 2 replayed entries');
        assertEqual(replayed[0]!.client_msg_id, id1, 'FIFO order #1');
        assertEqual(replayed[1]!.client_msg_id, id2, 'FIFO order #2');
        assert(replayed.every((e) => e.state === 'sent'), 'All replayed messages must be sent');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T1-005',
      featureId: 28,
      tier: 1,
      name: 'The native Go client builds and starts its desktop and mobile command line',
      tags: ['mygo', 'go', 'build'],
      requires: ['build_artifacts'],
      timeoutMs: 360_000,
      async run(ctx) {
        const exe = path.resolve(ctx.tempDir, process.platform === 'win32' ? 'denv-mygo.exe' : 'denv-mygo');
        await runNative(ctx, ['go', 'build', '-mod=readonly', '-o', exe, '.']);
        const info = await runNative(ctx, ['go', 'version', '-m', exe]);
        assert(info.includes('tinadec.dev/denv/client-mygo'), 'Unexpected binary module');
        assert(info.includes('CGO_ENABLED=0'), 'Unexpected CGO build');
        const usage = await runNative(ctx, [exe, '-h']);
        assert(usage.includes('-mobile') && usage.includes('-official-url'), 'Expected mobile and Official flags');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T2-001',
      featureId: 28,
      tier: 2,
      name: 'Missing or wrong LocalApi Bearer token rejected with 401 RFC 9457 ProblemDetails on HTTP & WS',
      tags: ['daemon', 'security', 'auth', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const noAuth = await daemon.unauthedClient.request('GET', '/local/v1/today-inbox');
        assertProblemDetails(noAuth.status, noAuth.body, 401, 'unauthorized');

        const badAuth = await daemon.unauthedClient
          .withBearer('wrong_token_xyz')
          .request('GET', '/api/v1/channels/chn_alpha/channel');
        assertProblemDetails(badAuth.status, badAuth.body, 401, 'unauthorized');

        const wsRes = await fetch(daemon.wsUrl.replace(/^ws/, 'http'), {
          headers: { Connection: 'Upgrade', Upgrade: 'websocket' },
        });
        assertEqual(wsRes.status, 401, 'Unauthenticated /local/ws upgrade must return 401');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T2-002',
      featureId: 28,
      tier: 2,
      name: 'Timeout without ACK marks outbox uncertain (never falsely rejected) preserving client_msg_id',
      tags: ['daemon', 'outbox', 'timeout', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'ACK timeout simulation requires mock daemon');
        daemonMock.setAckMode('timeout');

        const cmsgId = `cmsg_${crypto.randomUUID()}`;
        const res = await daemon.authedClient.request<{
          outbox: { state: string; client_msg_id: string };
        }>('POST', '/api/v1/channels/chn_alpha/conversations/cnv_general/messages', {
          body: { client_msg_id: cmsgId, body_text: 'ACK timeout test' },
        });
        assertEqual(res.status, 202, 'ACK timeout must queue as 202');
        assertEqual(res.body.outbox.state, 'uncertain', 'Must transition to uncertain, never rejected');
        assertEqual(res.body.outbox.client_msg_id, cmsgId, 'Must preserve immutable client_msg_id');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T2-003',
      featureId: 28,
      tier: 2,
      name: 'Channel-scoped proxy isolation: unknown channel returns 404 and traversal path returns 400',
      tags: ['daemon', 'isolation', 'security', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        if (daemon.mock) {
          const crossRead = await daemon.authedClient
            .withHeaders({ 'x-channel-ticket-aud': 'chn_alpha' })
            .request('GET', '/api/v1/channels/chn_beta/conversations/cnv_release/messages');
          assertProblemDetails(crossRead.status, crossRead.body, 403, 'channel_scope_mismatch');
        } else {
          const traversal = await daemon.authedClient.request(
            'GET',
            '/api/v1/channels/chn_alpha/conversations/..%2f..%2fetc/messages',
          );
          assertProblemDetails(traversal.status, traversal.body, 400, 'invalid_proxy_path');
        }

        const missing = await daemon.authedClient.request('GET', '/api/v1/channels/chn_nonexistent/channel');
        assertProblemDetails(
          missing.status,
          missing.body,
          404,
          ctx.mode === 'mock' ? 'channel_not_found' : 'channel_not_joined',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T2-004',
      featureId: 28,
      tier: 2,
      name: 'Malformed LocalApi JSON payload returns 400 RFC 9457 ProblemDetails',
      tags: ['daemon', 'validation', 'rfc9457', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const badJson = await daemon.authedClient.request(
          'POST',
          '/local/v1/p2p/send-file',
          {
            headers: { 'Content-Type': 'application/json' },
            rawBody: '{not valid json',
          },
        );
        assertProblemDetails(
          badJson.status,
          badJson.body,
          400,
          ctx.mode === 'mock' ? 'invalid_json' : 'invalid_request',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F28-T2-005',
      featureId: 28,
      tier: 2,
      name: 'Stale channel_ticket_jwt propagates explicit re-auth 401 instead of silently dropping requests',
      tags: ['daemon', 'auth', 'ticket', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'Stale ticket simulation requires mock daemon');
        daemonMock.setChannelTicketStale('chn_alpha', true);

        const res = await daemon.authedClient.request(
          'POST',
          '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
          { body: { body_text: 'Should require re-auth' } },
        );
        assertProblemDetails(res.status, res.body, 401, 'ticket_expired');
      },
    }),
  );
}
