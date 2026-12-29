import { generatedGoContracts } from './_current_client.ts';
import { ApiRoute, CoreBridgeConstants, IdPrefix, WireOp } from '../../../packages/ui-core/src/generated/contracts.gen.ts';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { sha256Hex } from '../../src/helpers/ed25519.ts';
import { HttpTestClient } from '../../src/helpers/http.ts';
import {
  allocateEphemeralPort,
  spawnManaged,
  waitForHttpReady,
} from '../../src/helpers/process.ts';
import {
  ChannelId,
  decodeFrame,
  decodeJsonPayload,
  encodeJsonFrame,
  FrameFlags,
  FrameType,
} from '../../src/helpers/ws_frame.ts';
import {
  defineE2ETest,
  MissingLiveCapabilityError,
  type TestContext,
  type TestRegistry,
} from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapLiveSelfhost,
  CORE_RUN_STREAM_KINDS,
  requireMock,
  resolveCoreTarget,
  resolveDaemonTarget,
  resolvePwaUiTarget,
  runPlaywrightScript,
} from './_mock_harness.ts';

async function resolveSelfhost(
  ctx: TestContext,
): Promise<{ url: string; client: HttpTestClient; channelTicketJwt?: string; ticketExpiresAtMs?: number }> {
  if (ctx.mode === 'mock') {
    const sh = await ctx.mocks.startMockSelfhostServer();
    return { url: sh.url, client: new HttpTestClient(sh.url) };
  }
  return await bootstrapLiveSelfhost(ctx, { seedMessages: 3 });
}

async function resolveOfficial(ctx: TestContext): Promise<{ url: string; client: HttpTestClient }> {
  if (ctx.mode === 'mock') {
    const hub = await ctx.mocks.startMockOfficialHub();
    return { url: hub.url, client: new HttpTestClient(hub.url) };
  }
  if (ctx.config.officialUrl) {
    return { url: ctx.config.officialUrl, client: new HttpTestClient(ctx.config.officialUrl) };
  }
  if (ctx.config.officialBin && fs.existsSync(ctx.config.officialBin)) {
    if (!ctx.config.pgDsn) {
      throw new MissingLiveCapabilityError(
        'postgres',
        'denv-official requires DENV_PG_DSN in live mode (PostgreSQL cluster not configured)',
      );
    }
    const port = await allocateEphemeralPort();
    const url = `http://127.0.0.1:${port}`;
    const proc = spawnManaged({
      cmd: [ctx.config.officialBin],
      cwd: ctx.tempDir,
      env: { DENV_LISTEN_ADDR: `127.0.0.1:${port}`, DENV_PG_DSN: ctx.config.pgDsn },
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });
    return { url, client: new HttpTestClient(url) };
  }
  throw new MissingLiveCapabilityError('official', 'denv-official binary/URL not configured');
}

export function registerTests(registry: TestRegistry): void {
  // T3-001: #27 + #28
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-001',
      featureId: 27,
      tier: 3,
      name: 'Pairwise (#27+#28): 16B wire codec + SeqGapSync catch-up via denv-clientd proxy & SelfHost',
      tags: ['pairwise', 'protocol', 'daemon', 'selfhost'],
      requires: ['daemon', 'selfhost'],
      async run(ctx) {
        const sh = await resolveSelfhost(ctx);
        const daemon = await resolveDaemonTarget(ctx);
        if (!daemon.mock) {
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
        const pwa = await resolvePwaUiTarget(ctx, { daemon: daemon.mock });

        const ws = new WebSocket(pwa.wsUrl);
        ws.binaryType = 'arraybuffer';
        ctx.onCleanup(() => ws.close());
        await new Promise<void>((resolve, reject) => {
          ws.onopen = () => resolve();
          ws.onerror = (e) => reject(new Error(String(e)));
        });

        const helloOkPromise = new Promise<{ op: string }>((resolve) => {
          ws.onmessage = (ev) => {
            const { frame } = decodeFrame(new Uint8Array(ev.data as ArrayBuffer));
            const payload = decodeJsonPayload<{ op: string }>(frame);
            if (payload.op === 'ctrl.hello_ok') resolve(payload);
          };
        });
        ws.send(
          encodeJsonFrame(
            ChannelId.CTRL,
            'ctrl.hello',
            {
              token: 'valid',
              after_seq: 1,
            },
            { frameType: FrameType.JSON_EVENT, flags: FrameFlags.EXPECT_ACK, reqId: 1 },
          ),
        );
        const helloOk = await helloOkPromise;
        assertEqual(helloOk.op, 'ctrl.hello_ok', 'Expected ctrl.hello_ok');

        const catchUp = await daemon.authedClient.request<{ items: Array<{ seq: number }> }>(
          'GET',
          '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
          { query: { after_seq: 1 } },
        );
        assertEqual(catchUp.status, 200, 'REST catch-up failed');
        assert(catchUp.body.items.every((m) => m.seq > 1), 'Catch-up must return seq > after_seq');
      },
    }),
  );

  // T3-002: #28 + #29
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-002',
      featureId: 28,
      tier: 3,
      name: 'Pairwise (#28+#29): Channel task -> denv-clientd wakes TinadecCore -> SSE -> /local/v1/today-inbox pending approval',
      tags: ['pairwise', 'daemon', 'core-bridge', 'today-inbox'],
      requires: ['daemon', 'core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx, { streamKinds: [...CORE_RUN_STREAM_KINDS] });
        const daemon = await resolveDaemonTarget(ctx, { emptyToday: true, coreUrl: core.url });
        daemon.mock?.setCoreBridgeTarget({ coreUrl: core.url });

        const officeStatus = await daemon.authedClient.request('GET', '/local/v1/office/status');
        assertEqual(officeStatus.status, 200, 'office/status failed');
        const initialInbox = await daemon.authedClient.request<{
          mentions: unknown[];
          pending_approvals: unknown[];
          due_today_tasks: unknown[];
        }>('GET', '/local/v1/today-inbox');
        assertEqual(initialInbox.status, 200, 'today-inbox failed');
        assert(Array.isArray(initialInbox.body.pending_approvals), 'pending_approvals must be array');
        const readiness = await core.client.request('GET', '/api/v1/readiness');
        assertEqual(readiness.status, 200, 'Core /api/v1/readiness failed');
        const approvals = await core.client.request('GET', '/api/v1/approvals');
        assertEqual(approvals.status, 200, 'Core /api/v1/approvals failed');

        requireMock(
          daemon.mock,
          ctx,
          'Mock /local/v1/office/execute -> /local/v1/today-inbox shortcut requires mock daemon',
        );

        const execRes = await daemon.authedClient.request<{ approval_requested: boolean }>(
          'POST',
          '/local/v1/office/execute',
          { body: { channel_id: 'chn_alpha', title: 'Task #28+#29', prompt: 'Modify config' } },
        );
        assertEqual(execRes.status, 200, 'office/execute failed');
        assertEqual(execRes.body.approval_requested, true, 'Expected approval_requested=true from Core events');

        const inbox = await daemon.authedClient.request<{ pending_approvals: Array<{ channel_id: string }> }>(
          'GET',
          '/local/v1/today-inbox',
        );
        assertEqual(inbox.status, 200, 'today-inbox failed');
        assert(inbox.body.pending_approvals.length >= 1, 'Pending approval must appear in /local/v1/today-inbox');
      },
    }),
  );

  // T3-003: #28 + #30 + #12
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-003',
      featureId: 30,
      tier: 3,
      name: 'Pairwise (#28+#30+#12): Official Hub 1v1 DM p2p_file_receipt + P2P 256 KiB chunk transfer & SHA-256 verification',
      tags: ['pairwise', 'p2p', 'official', 'dm'],
      requires: ['daemon', 'official'],
      async run(ctx) {
        const official = await resolveOfficial(ctx);
        const nonce = crypto.randomBytes(4).toString('hex');
        const u1Email = `p2p_u1_${nonce}@tinadec.local`;
        const u2Email = `p2p_u2_${nonce}@tinadec.local`;

        await official.client.request('POST', '/api/v1/auth/register', {
          body: { email: u1Email, handle: `u1_${nonce}`, password: 'Password123!', display_name: 'U1' },
        });
        await official.client.request('POST', '/api/v1/auth/register', {
          body: { email: u2Email, handle: `u2_${nonce}`, password: 'Password123!', display_name: 'U2' },
        });
        const l1 = await official.client.request<{ access_token: string; user: { id: string } }>(
          'POST',
          '/api/v1/auth/login',
          { body: { identifier: u1Email, password: 'Password123!', device_id: 'dev_1', device_name: 'pc1', client_kind: 'desktop_aot' } },
        );
        const l2 = await official.client.request<{ access_token: string; user: { id: string } }>(
          'POST',
          '/api/v1/auth/login',
          { body: { identifier: u2Email, password: 'Password123!', device_id: 'dev_2', device_name: 'pc2', client_kind: 'desktop_aot' } },
        );
        const c1 = official.client.withBearer(l1.body.access_token);
        const c2 = official.client.withBearer(l2.body.access_token);

        const fr = await c1.request<{ id: string }>('POST', '/api/v1/friends/requests', {
          body: { target_identifier: l2.body.user.id },
        });
        await c2.request('PUT', `/api/v1/friends/requests/${fr.body.id}`, { body: { action: 'accept' } });
        const dm = await c1.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [l2.body.user.id] },
        });

        const daemon = await resolveDaemonTarget(ctx);
        const srcFile = path.join(ctx.tempDir, 'dm-artifact.bin');
        const data = crypto.randomBytes(520 * 1024);
        fs.writeFileSync(srcFile, data);

        const offer = await daemon.authedClient.request<{ transfer_id: string; sha256_hex: string; size_bytes: number }>(
          'POST',
          '/local/v1/p2p/send-file',
          { body: { target_user_id: l2.body.user.id, conversation_id: dm.body.id, scope: 'dm', file_path: srcFile } },
        );
        assertEqual(offer.status, 200, 'send-file failed');
        requireMock(
          daemon.mock,
          ctx,
          'Single-daemon self-accept P2P shortcut requires mock daemon (live mode requires two-peer RtcSignal offer)',
        );
        const accept = await daemon.authedClient.request<{ status: string; saved_path: string }>(
          'POST',
          '/local/v1/p2p/accept-file',
          { body: { transfer_id: offer.body.transfer_id, accept: true } },
        );
        assertEqual(accept.body.status, 'completed', 'P2P transfer must complete');

        const dmMsg = await c1.request('POST', `/api/v1/dms/${dm.body.id}/messages`, {
          body: {
            client_msg_id: crypto.randomUUID(),
            kind: 'p2p_file_receipt',
            body_json: {
              file_name: 'dm-artifact.bin',
              size_bytes: offer.body.size_bytes,
              sha256_hex: offer.body.sha256_hex,
            },
          },
        });
        assertEqual(dmMsg.status, 201, 'DM p2p_file_receipt failed');
        assertEqual(sha256Hex(fs.readFileSync(accept.body.saved_path)), sha256Hex(data), 'SHA-256 mismatch');
      },
    }),
  );

  // T3-004: #29 + #32
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-004',
      featureId: 29,
      tier: 3,
      name: 'Pairwise (#29+#32): Playwright UI approval card click -> denv-clientd -> TinadecCore /decision -> approved',
      tags: ['pairwise', 'core-bridge', 'ui', 'approval', 'playwright'],
      requires: ['daemon', 'core', 'playwright'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx);
        const discDir = path.join(ctx.tempDir, 'disc');
        fs.mkdirSync(discDir, { recursive: true });
        const discPath = path.join(discDir, 'office.json');
        fs.writeFileSync(
          discPath,
          JSON.stringify({
            schema: 'tinadec.discovery/v1',
            product: 'TinadecOffice',
            version: '1.0.0',
            core_default_url: core.url,
            deep_link_scheme: 'tinadec-office://',
            updated_at: Date.now(),
          }),
          'utf8',
        );
        const daemon = await resolveDaemonTarget(ctx, { discoveryPath: discPath });
        daemon.mock?.setCoreBridgeTarget({ discoveryPath: discPath, coreUrl: core.url });
        const pwa = await resolvePwaUiTarget(ctx, { daemon: daemon.mock });
        requireMock(
          daemon.mock,
          ctx,
          'Mock-seeded approval card 22222222-... in PWA UI requires mock daemon/PWA',
        );

        const aprStatus = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            const cardSel = '[data-testid="approval-card-22222222-2222-4222-8222-222222222222"]';
            await page.waitForSelector(cardSel);
            await page.click('[data-testid="approve-btn-22222222-2222-4222-8222-222222222222"]');
            await page.waitForFunction(
              (sel) => document.querySelector(sel).getAttribute('data-approval-status') === 'approved',
              cardSel
            );
            return await page.evaluate((sel) => document.querySelector(sel).getAttribute('data-approval-status'), cardSel);
          `,
        });
        assertEqual(aprStatus, 'approved', 'Approval card must transition to approved');
        if (core.mock) {
          const decs = core.mock.getRecordedDecisions();
          assert(
            decs.some((d) => d.kind === 'approval' && d.body.decision === 'approved'),
            'TinadecCore /decision endpoint must record approval',
          );
        }
      },
    }),
  );

  // T3-005: #31 + #35
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-005',
      featureId: 31,
      tier: 3,
      name: 'Pairwise (#31+#35): SelfHost embedded PWA served via HTTP -> Chrome WASM Worker connects /ws/v1',
      tags: ['pairwise', 'wasm', 'selfhost', 'pwa', 'playwright'],
      requires: ['selfhost', 'playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const sh = await resolveSelfhost(ctx);
        const manifest = await sh.client.request('GET', '/manifest.webmanifest');
        assertEqual(manifest.status, 200, 'SelfHost embedded PWA manifest missing');

        const pwa = await resolvePwaUiTarget(ctx);
        const status = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.hello_ok'),
              null,
              { timeout: 10000 }
            );
            return await page.locator('[data-testid="worker-status"]').textContent();
          `,
        });
        assertEqual(status, 'worker:ws_connected', 'WASM worker must connect over /ws/v1');
      },
    }),
  );

  // T3-006: #32 + #33
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-006',
      featureId: 32,
      tier: 3,
      name: 'Pairwise (#32+#33): SpaceRail switch + Bubble <-> Compact style + data-panel-effect="blur" + dark tokens',
      tags: ['pairwise', 'ui', 'chat-style', 'panel-effect', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          alphaStyle: string;
          betaStyle: string;
          panelEffect: string;
          darkBg: string;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="msg-row"]');
            await page.selectOption('[data-testid="panel-effect-select"]', 'blur');
            await page.click('[data-testid="theme-toggle"]');
            const alphaStyle = await page.evaluate(() => document.getElementById('message-stream-view').getAttribute('data-chat-style'));
            await page.click('[data-testid="space-channel-chn_beta"]');
            await page.waitForFunction(() => window.__state.channelMeta && window.__state.channelMeta.id === 'chn_beta');
            return await page.evaluate((aStyle) => ({
              alphaStyle: aStyle,
              betaStyle: document.getElementById('message-stream-view').getAttribute('data-chat-style'),
              panelEffect: document.documentElement.getAttribute('data-global-panel-effect'),
              darkBg: getComputedStyle(document.documentElement).getPropertyValue('--bg-primary').trim()
            }), alphaStyle);
          `,
        });
        assertEqual(res.alphaStyle, 'bubble', 'chn_alpha default bubble');
        assertEqual(res.betaStyle, 'compact', 'chn_beta default compact');
        assertEqual(res.panelEffect, 'blur', 'Panel effect must be blur');
        assertEqual(res.darkBg, '#09090b', 'Dark theme background token mismatch');
      },
    }),
  );

  // T3-007: #28 + #34
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-007',
      featureId: 34,
      tier: 3,
      name: 'Pairwise (#28+#34): /local/v1/today-inbox + /local/ws today_inbox.updated updates Home badge in Chrome',
      tags: ['pairwise', 'daemon', 'home', 'today-inbox', 'playwright'],
      requires: ['daemon', 'playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(
          daemon.mock,
          ctx,
          'Simulated today_inbox.updated WS push requires mock daemon',
        );
        const pwa = await resolvePwaUiTarget(ctx, { daemon: daemonMock });

        const ws = new WebSocket(`${daemon.wsUrl}?token=${encodeURIComponent(daemon.bearerToken)}`);
        ctx.onCleanup(() => ws.close());
        await new Promise<void>((resolve, reject) => {
          ws.onopen = () => resolve();
          ws.onerror = (e) => reject(new Error(String(e)));
        });
        const wsPromise = new Promise<string>((resolve) => {
          ws.onmessage = (ev) => {
            const parsed = JSON.parse(String(ev.data)) as { event_type: string };
            if (parsed.event_type === 'today_inbox.updated') resolve(parsed.event_type);
          };
        });
        daemonMock.pushWsEvent('today_inbox.updated', 'chn_alpha', { reason: 'new_mention' });
        assertEqual(await wsPromise, 'today_inbox.updated', 'Expected today_inbox.updated over /local/ws');

        const badge = await runPlaywrightScript<number>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(() => Number(document.querySelector('[data-testid="home-badge"]').textContent) > 0);
            return await page.evaluate(() => Number(document.querySelector('[data-testid="home-badge"]').textContent));
          `,
        });
        assert(badge >= 3, `Expected Home badge >= 3 from /local/v1/today-inbox, got ${badge}`);
      },
    }),
  );

  // T3-008: #32 + #1
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T3-008',
      featureId: 32,
      tier: 3,
      name: 'Pairwise (#32+#1): contracts.gen.ts IdPrefix/WireOp/ApiRoute parity with Go SDK and server + NL permission Diff commit',
      tags: ['pairwise', 'contracts', 'ui', 'permissions', 'playwright'],
      requires: ['playwright', 'build_artifacts'],
      timeoutMs: 60_000,
      async run(ctx) {
        for (const go of generatedGoContracts(ctx.config.repoRoot)) {
          for (const [name, value] of Object.entries({
            IdPrefixMessage: IdPrefix.Message,
            WireOpIMSend: WireOp.ImSend,
            WireOpExecApprovalRequested: WireOp.ExecApprovalRequested,
            ApiRouteCoreApprovalDecision: ApiRoute.CoreApprovalDecision,
            ApiRouteLocalTodayInbox: ApiRoute.LocalTodayInbox,
            CoreBridgeConstantsDiscoverySchema: CoreBridgeConstants.DiscoverySchema,
          })) {
            const constant = go.match(new RegExp('^\\s*' + name + '\\s+string\\s*=\\s*"([^"]+)"', 'm'));
            assertEqual(constant?.[1], value, name + ' must match the generated Go contract');
          }
        }

        const pwa = await resolvePwaUiTarget(ctx);
        const grantState = await runPlaywrightScript<{
          putCount: number;
          putStatus: number;
          grants: { denied_actions?: string[]; require_approval_on?: string[] };
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            let putCount = 0;
            let putStatus = 0;
            page.on('response', res => {
              if (res.request().method() === 'PUT' && res.url().includes('/permissions/grants')) {
                putCount += 1;
                putStatus = res.status();
              }
            });
            await page.fill('[data-testid="nl-perm-input"]', 'Allow run_test and deny git_push');
            await page.click('[data-testid="nl-perm-compile-btn"]');
            await page.waitForSelector('[data-testid="perm-confirm-btn"]');
            await page.click('[data-testid="perm-confirm-btn"]');
            await page.waitForFunction(() => document.querySelectorAll('[data-testid="perm-diff-entry"]').length === 0);
            const grantsRes = await page.evaluate(async () => {
              const r = await fetch('/api/v1/channels/chn_alpha/permissions/grants');
              return await r.json();
            });
            return { putCount, putStatus, grants: grantsRes.grants || grantsRes };
          `,
        });
        assertEqual(grantState.putCount, 1, 'NL permission commit must call PUT /permissions/grants once');
        assertEqual(grantState.putStatus, 200, 'PUT /permissions/grants must return 200');
        assert(
          Array.isArray(grantState.grants?.denied_actions) && grantState.grants.denied_actions.includes('git_push'),
          `GET /permissions/grants must reflect committed grants, got ${JSON.stringify(grantState.grants)}`,
        );
        if (pwa.mock) {
          assertEqual(pwa.mock.getGrantPutCount(), 1, 'NL permission commit must call PUT /permissions/grants');
        }
      },
    }),
  );
}
