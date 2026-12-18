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
  defineE2ETest,
  MissingLiveCapabilityError,
  type TestContext,
  type TestRegistry,
} from '../../src/types.ts';
import {
  assert,
  assertEqual,
  CORE_RUN_STREAM_KINDS,
  requireMock,
  resolveCoreTarget,
  resolveDaemonTarget,
  resolveElectronTarget,
  resolvePwaUiTarget,
  runPlaywrightScript,
} from './_mock_harness.ts';

async function ensureSelfhost(ctx: TestContext): Promise<{ url: string; client: HttpTestClient }> {
  if (ctx.mode === 'mock') {
    const sh = await ctx.mocks.startMockSelfhostServer();
    return { url: sh.url, client: new HttpTestClient(sh.url) };
  }
  if (ctx.config.selfhostUrl) {
    return { url: ctx.config.selfhostUrl, client: new HttpTestClient(ctx.config.selfhostUrl) };
  }
  if (ctx.config.selfhostBin && fs.existsSync(ctx.config.selfhostBin)) {
    const port = await allocateEphemeralPort();
    const url = `http://127.0.0.1:${port}`;
    const proc = spawnManaged({
      cmd: [ctx.config.selfhostBin],
      cwd: ctx.tempDir,
      env: { DENV_LISTEN_ADDR: `127.0.0.1:${port}`, DENV_DATA_DIR: ctx.tempDir },
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });
    return { url, client: new HttpTestClient(url) };
  }
  throw new MissingLiveCapabilityError('selfhost', 'denv-selfhost binary/URL not configured');
}

async function ensureOfficial(ctx: TestContext): Promise<{ url: string; client: HttpTestClient }> {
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
  // Scenario 16 (TEST_INFRA.md §5): denv-clientd NativeAOT LocalApi + Offline Outbox Replay
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T4-001',
      featureId: 28,
      tier: 4,
      name: 'Scenario: denv-clientd LocalApi + Offline Outbox Replay with immutable client_msg_id & /local/ws sync',
      tags: ['scenario', 'daemon', 'outbox', 'offline', 'ws'],
      requires: ['daemon', 'selfhost'],
      async run(ctx) {
        await ensureSelfhost(ctx);
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'Outbox network drop simulation requires mock daemon');

        const wsEvents: Array<{ event_type: string; payload: { state?: string; client_msg_id?: string } }> = [];
        const ws = new WebSocket(`${daemon.wsUrl}?token=${encodeURIComponent(daemon.bearerToken)}`);
        ctx.onCleanup(() => ws.close());
        await new Promise<void>((resolve, reject) => {
          ws.onopen = () => resolve();
          ws.onerror = (e) => reject(new Error(String(e)));
        });
        ws.onmessage = (ev) => {
          wsEvents.push(JSON.parse(String(ev.data)) as { event_type: string; payload: { state?: string; client_msg_id?: string } });
        };

        // Drop network, queue 3 messages
        daemonMock.setUpstreamOnline(false);
        const ids = [
          `cmsg_s1_${crypto.randomUUID()}`,
          `cmsg_s2_${crypto.randomUUID()}`,
          `cmsg_s3_${crypto.randomUUID()}`,
        ];
        for (let i = 0; i < ids.length; i++) {
          const r = await daemon.authedClient.request<{ outbox: { state: string } }>(
            'POST',
            '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
            { body: { client_msg_id: ids[i], body_text: `Offline batch #${i + 1}` } },
          );
          assertEqual(r.status, 202, `Offline message #${i + 1} must return 202`);
          assertEqual(r.body.outbox.state, 'uncertain', 'Offline message must enter uncertain');
        }

        // Restore network & replay deterministically
        daemonMock.setUpstreamOnline(true);
        const replayed = await daemonMock.replayOutbox();
        assertEqual(replayed.length, 3, 'All 3 offline messages must replay');
        for (let i = 0; i < ids.length; i++) {
          assertEqual(replayed[i]!.client_msg_id, ids[i], 'client_msg_id must stay immutable');
          assertEqual(replayed[i]!.state, 'sent', 'Replayed item must be sent');
        }

        // Verify zero duplicate messages in conversation
        const msgs = await daemon.authedClient.request<{ items: Array<{ client_msg_id: string }> }>(
          'GET',
          '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
        );
        for (const id of ids) {
          const matches = msgs.body.items.filter((m) => m.client_msg_id === id);
          assertEqual(matches.length, 1, `Expected exactly 1 persisted message for ${id}`);
        }
        await Bun.sleep(100);
        for (const id of ids) {
          assert(
            wsEvents.some((e) => e.event_type === 'outbox.updated' && e.payload?.client_msg_id === id && e.payload?.state === 'sent'),
            `Expected /local/ws outbox.updated->sent for ${id}`,
          );
        }
      },
    }),
  );

  // Scenario 17: CoreBridgeService Silent Wake of TinadecCore & File Approval (/decision) + Deep Link
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T4-002',
      featureId: 29,
      tier: 4,
      name: 'Scenario: CoreBridgeService Discovery, Silent Wake, SSE Stream, /decision Approval & tinadec-office:// Deep Link',
      tags: ['scenario', 'core-bridge', 'approval', 'deep-link'],
      requires: ['daemon', 'core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx, { streamKinds: [...CORE_RUN_STREAM_KINDS] });
        const discDir = path.join(ctx.tempDir, 'disc');
        fs.mkdirSync(discDir, { recursive: true });
        const discPath = path.join(discDir, 'office.json');
        const stubExe = path.join(ctx.tempDir, 'TinadecCore.Api.exe');
        fs.writeFileSync(stubExe, 'stub', 'utf8');
        const coreExe =
          ctx.mode === 'live' && ctx.config.coreBin && fs.existsSync(ctx.config.coreBin)
            ? ctx.config.coreBin
            : stubExe;
        fs.writeFileSync(
          discPath,
          JSON.stringify({
            schema: 'tinadec.discovery/v1',
            product: 'TinadecOffice',
            version: '1.0.0',
            install_dir: path.dirname(coreExe),
            core_executable: coreExe,
            core_default_url: core.url,
            deep_link_scheme: 'tinadec-office://',
            updated_at: Date.now(),
          }),
          'utf8',
        );
        const daemon = await resolveDaemonTarget(ctx, { discoveryPath: discPath });
        daemon.mock?.setCoreBridgeTarget({ discoveryPath: discPath, coreUrl: core.url });
        const status = await daemon.authedClient.request<{
          core_running: boolean;
          core_url: string;
          readiness_status: string;
        }>('GET', '/local/v1/office/status');
        assertEqual(status.status, 200, 'office/status failed');
        assertEqual(status.body.core_running, true, 'Core must report running');
        assertEqual(status.body.core_url, core.url, 'Core URL must match discovery');

        if (!daemon.mock) {
          assert(
            ['ready', 'degraded', 'blocked'].includes(status.body.readiness_status),
            `Unexpected Core readiness_status: ${status.body.readiness_status}`,
          );

          const ws = new WebSocket(`${daemon.wsUrl}?token=${encodeURIComponent(daemon.bearerToken)}`);
          ctx.onCleanup(() => ws.close());
          await new Promise<void>((resolve, reject) => {
            const timer = setTimeout(() => reject(new Error('LocalWs open timeout')), 5000);
            ws.onopen = () => {
              clearTimeout(timer);
              resolve();
            };
            ws.onerror = (e) => {
              clearTimeout(timer);
              reject(new Error(String(e)));
            };
          });

          const legacyDecide = await core.client.request(
            'POST',
            '/api/v1/approvals/22222222-2222-4222-8222-222222222222/decide',
            { body: { decision: 'approved' } },
          );
          assertEqual(legacyDecide.status, 404, 'Legacy /decide route must return 404');

          const realDecision = await core.client.request(
            'POST',
            '/api/v1/approvals/22222222-2222-4222-8222-222222222222/decision',
            { body: { decision: 'approved', scope: 'once', reason: 'route probe' } },
          );
          assert(
            realDecision.status === 404 || realDecision.status === 400,
            `Expected /decision route to return 404/400 on unseeded approval, got ${realDecision.status}`,
          );

          requireMock(
            daemon.mock,
            ctx,
            'Mock /local/v1/office/{wake,execute,approval-decision} workflow requires mock daemon',
          );
        }

        assertEqual(status.body.readiness_status, 'ready', 'Core readiness must be ready');

        const wake = await daemon.authedClient.request<{ woken: boolean }>('POST', '/local/v1/office/wake');
        assertEqual(wake.body.woken, true, 'Core wake failed');

        const exec = await daemon.authedClient.request<{
          session_id: string;
          run_id: string;
          stream_events: Array<{ kind: string }>;
          approval_requested: boolean;
        }>('POST', '/local/v1/office/execute', {
          body: { channel_id: 'chn_alpha', title: 'Write release notes', prompt: 'Update CHANGELOG.md' },
        });
        assertEqual(exec.status, 200, 'Core execute failed');
        assertEqual(exec.body.approval_requested, true, 'Expected approval.requested SSE event');
        assert(exec.body.stream_events.some((e) => e.kind === 'answer.delta'), 'Expected answer.delta stream event');

        const decision = await daemon.authedClient.request<{ status: string; run_scope_released: boolean }>(
          'POST',
          '/local/v1/office/approval-decision',
          {
            body: {
              approval_id: '22222222-2222-4222-8222-222222222222',
              permission_request_id: '11111111-1111-4111-8111-111111111111',
              decision: 'approved',
              scope: 'once',
              reason: 'Scenario approval',
            },
          },
        );
        assertEqual(decision.body.status, 'approved', 'Approval decision failed');
        assertEqual(decision.body.run_scope_released, true, 'Run scope must be released');

        const deep = await daemon.authedClient.request<{ launched: boolean; deep_link_url: string }>(
          'POST',
          '/local/v1/office/open-session',
          { body: { session_id: exec.body.session_id, run_id: exec.body.run_id } },
        );
        assertEqual(deep.body.launched, true, 'Deep link launch failed');
        assertEqual(
          deep.body.deep_link_url,
          `tinadec-office://open?sessionId=${exec.body.session_id}&runId=${exec.body.run_id}`,
          'Deep link URL mismatch',
        );
      },
    }),
  );

  // Scenario 18: Resumable 256 KiB P2P Artifact Transfer (1.1 MiB -> 5 chunks, interrupt after 2, resume [2,3,4])
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T4-003',
      featureId: 30,
      tier: 4,
      name: 'Scenario: Resumable 256 KiB P2P Artifact Transfer (5 chunks, .part bitmap resume, SHA-256 & isolated inbox)',
      tags: ['scenario', 'p2p', 'resume', 'sha256'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'P2P interrupt/.part bitmap inspection requires mock daemon');

        const artifactPath = path.join(ctx.tempDir, 'win-x64-artifact.zip');
        const payload = crypto.randomBytes(1_153_434); // ~1.1 MiB -> 5 chunks (4 * 262144 + 104858)
        fs.writeFileSync(artifactPath, payload);
        const expectedHash = sha256Hex(payload);

        const offer = await daemon.authedClient.request<{
          transfer_id: string;
          chunk_count: number;
          sha256_hex: string;
        }>('POST', '/local/v1/p2p/send-file', {
          body: {
            channel_id: 'chn_alpha',
            target_user_id: 'usr_runner',
            conversation_id: 'cnv_general',
            scope: 'channel',
            file_path: artifactPath,
          },
        });
        assertEqual(offer.body.chunk_count, 5, '1.1 MiB artifact must split into 5 chunks');
        assertEqual(offer.body.sha256_hex, expectedHash, 'Offer SHA-256 mismatch');

        // Sever transfer after chunk 2 (chunks 0,1 written)
        const partial = await daemon.authedClient.request<{ status: string; completed_chunks: number }>(
          'POST',
          '/local/v1/p2p/accept-file',
          {
            body: { transfer_id: offer.body.transfer_id, accept: true, interrupt_after_chunk: 2 },
          },
        );
        assertEqual(partial.body.status, 'transferring', 'Interrupted transfer must stay transferring');
        assertEqual(partial.body.completed_chunks, 2, 'Expected 2 chunks before sever');

        const rec = daemonMock.getTransfer(offer.body.transfer_id)!;
        assertEqual(rec.bitmap[0], 0b0000_0011, 'Bitmap must have chunks 0,1 set and 2,3,4 clear');

        const resumed = await daemon.authedClient.request<{
          status: string;
          resumed_chunks: number[];
          saved_path: string;
        }>('POST', `/local/v1/p2p/transfers/${offer.body.transfer_id}/resume`);
        assertEqual(resumed.body.status, 'completed', 'Resumed transfer must complete');
        assertEqual(JSON.stringify(resumed.body.resumed_chunks), JSON.stringify([2, 3, 4]), 'Must transfer ONLY [2,3,4]');
        assertEqual(path.dirname(resumed.body.saved_path), daemonMock.getP2pInboxDir(), 'Must save inside isolated inbox');
        assertEqual(sha256Hex(fs.readFileSync(resumed.body.saved_path)), expectedHash, 'Reassembled SHA-256 mismatch');
      },
    }),
  );

  // Scenario 19: Electron 4-Region Shell & Dual Chat Style Switcher + Agent NL Perm Diff (Playwright)
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T4-004',
      featureId: 32,
      tier: 4,
      name: 'Scenario: Electron 4-Region Shell, data-panel-effect, Dual Chat Style Switcher, Kanban/Gantt & NL Perm Diff',
      tags: ['scenario', 'electron', 'ui', 'chat-style', 'playwright'],
      requires: ['daemon', 'playwright'],
      timeoutMs: 90_000,
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);

        if (ctx.mode === 'live') {
          const { electronBin } = await resolveElectronTarget(ctx);
          const title = await runPlaywrightScript<string>(ctx, {
            mode: 'electron',
            electronBin,
            env: { DENV_LOCAL_API_URL: daemon.url, DENV_LOCAL_API_TOKEN: daemon.bearerToken },
            timeoutMs: 60_000,
            script: `
              await page.waitForSelector('[data-testid="shell-root"]', { timeout: 20000 });
              return await page.title();
            `,
          });
          assert(title.includes('TinadecDenv'), `Expected TinadecDenv Electron window, got '${title}'`);
          return;
        }

        const pwa = await resolvePwaUiTarget(ctx, { daemon: daemon.mock });
        const result = await runPlaywrightScript<{
          regionsCount: number;
          panelEffect: string;
          toggledStyle: string;
          groupedMsg: string;
          kanbanVisible: boolean;
          ganttVisible: boolean;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 60_000,
          script: `
            await page.waitForSelector('[data-testid="shell-root"]');
            const regionsCount = await page.evaluate(() =>
              ['space-rail', 'conv-list', 'main-stage', 'inspector-drawer']
                .filter(id => document.querySelector('[data-testid="' + id + '"]').getBoundingClientRect().width > 0)
                .length
            );
            await page.selectOption('[data-testid="panel-effect-select"]', 'translucent');
            await page.click('[data-testid="chat-style-toggle"]');
            const styleState = await page.evaluate(() => ({
              toggledStyle: document.getElementById('message-stream-view').getAttribute('data-chat-style'),
              groupedMsg: document.querySelector('[data-msg-id="msg_u2"]').getAttribute('data-grouped'),
              panelEffect: document.documentElement.getAttribute('data-global-panel-effect')
            }));
            await page.fill('[data-testid="nl-perm-input"]', 'Allow run_test and deny git_push');
            await page.click('[data-testid="nl-perm-compile-btn"]');
            await page.waitForSelector('[data-testid="perm-confirm-btn"]');
            await page.click('[data-testid="perm-confirm-btn"]');
            await page.click('[data-testid="work-center-entry"]');
            await page.waitForSelector('[data-testid="kanban-board"]');
            const kanbanVisible = await page.locator('[data-testid="kanban-board"]').isVisible();
            await page.click('[data-testid="work-tab-gantt"]');
            await page.waitForSelector('[data-testid="gantt-svg"]');
            return {
              regionsCount,
              panelEffect: styleState.panelEffect,
              toggledStyle: styleState.toggledStyle,
              groupedMsg: styleState.groupedMsg,
              kanbanVisible,
              ganttVisible: await page.locator('[data-testid="gantt-svg"]').isVisible()
            };
          `,
        });
        assertEqual(result.regionsCount, 4, 'All 4 shell regions must render');
        assertEqual(result.panelEffect, 'translucent', 'Panel effect must switch to translucent');
        assertEqual(result.toggledStyle, 'compact', 'Style must switch to compact');
        assertEqual(result.groupedMsg, 'true', '5-min compact grouping must collapse repeat author header');
        assertEqual(result.kanbanVisible && result.ganttVisible, true, 'Kanban & Gantt views must render');
        assertEqual(pwa.mock?.getGrantPutCount(), 1, 'NL perm diff must commit to PUT /permissions/grants');
      },
    }),
  );

  // Scenario 20: Embedded PWA WASM Worker & Home "My Today" Aggregation (Playwright)
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-T4-005',
      featureId: 31,
      tier: 4,
      name: 'Scenario: Embedded PWA WASM Worker 16B /ws/v1 + Home "My Today" Cross-Channel Aggregation & Friends DM',
      tags: ['scenario', 'wasm', 'pwa', 'home', 'today-inbox', 'playwright'],
      requires: ['selfhost', 'official', 'playwright'],
      timeoutMs: 90_000,
      async run(ctx) {
        await ensureOfficial(ctx);
        await ensureSelfhost(ctx);
        const daemon = ctx.mode === 'mock' ? await resolveDaemonTarget(ctx) : undefined;
        const pwa = await resolvePwaUiTarget(ctx, daemon ? { daemon: daemon.mock } : {});

        const res = await runPlaywrightScript<{
          workerStatus: string;
          todayItems: string[];
          claireVisible: boolean;
          dmSent: boolean;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 60_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.hello_ok'),
              null,
              { timeout: 10000 }
            );
            const workerStatus = await page.locator('[data-testid="worker-status"]').textContent();
            await page.click('[data-testid="space-home"]');
            await page.waitForSelector('[data-testid^="today-item-"]');
            const todayItems = await page.locator('[data-testid^="today-item-"]').allTextContents();
            await page.click('[data-testid="home-tab-friends"]');
            await page.waitForSelector('[data-testid="accept-friend-fr_pending_1"]');
            await page.click('[data-testid="accept-friend-fr_pending_1"]');
            await page.waitForSelector('[data-testid="friend-row-usr_claire"]');
            await page.fill('[data-testid="dm-input"]', 'Scenario 20 DM check');
            await page.click('[data-testid="dm-send-btn"]');
            await page.waitForFunction(() => document.body.innerText.includes('Scenario 20 DM check'));
            return {
              workerStatus,
              todayItems,
              claireVisible: await page.locator('[data-testid="friend-row-usr_claire"]').isVisible(),
              dmSent: await page.evaluate(() => document.body.innerText.includes('Scenario 20 DM check'))
            };
          `,
        });
        assertEqual(res.workerStatus, 'worker:ws_connected', 'WASM worker must connect over 16B /ws/v1');
        assert(res.todayItems.some((t) => t.includes('chn_alpha')), 'Today inbox must include chn_alpha');
        assert(res.todayItems.some((t) => t.includes('chn_beta')), 'Today inbox must include chn_beta');
        assert(res.todayItems.some((t) => t.includes('[approval]')), 'Today inbox must include pending approval');
        assertEqual(res.claireVisible && res.dmSent, true, 'Friends & 1v1 DM flow must succeed');
      },
    }),
  );
}
