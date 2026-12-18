import fs from 'node:fs';
import path from 'node:path';
import {
  defineE2ETest,
  MissingLiveCapabilityError,
  type TestRegistry,
} from '../../src/types.ts';
import {
  assert,
  assertEqual,
  inspectBuiltDotnetFramework,
  requireMock,
  resolvePwaUiTarget,
  resolveWasmWorkerTarget,
  runPlaywrightScript,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T1-001',
      featureId: 31,
      tier: 1,
      name: 'Playwright Chrome loads PWA, verifies /_framework/dotnet.js, boots Web Worker, and receives worker.ready',
      tags: ['wasm', 'worker', 'playwright', 'pwa'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{ bootOk: boolean; status: string; workerReady: boolean }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            const boot = await page.evaluate(() =>
              fetch('/_framework/dotnet.js').then(async (r) => r.ok && (await r.text()).includes('TinadecDenv.WasmWorker'))
            );
            await page.waitForFunction(() => window.__state && window.__state.workerReady === true, null, { timeout: 10000 });
            const status = await page.locator('[data-testid="worker-status"]').textContent();
            return { bootOk: boot, status, workerReady: await page.evaluate(() => window.__state.workerReady) };
          `,
        });
        assertEqual(res.bootOk, true, '/_framework/dotnet.js must return 200 OK with TinadecDenv.WasmWorker config');
        assertEqual(res.workerReady, true, 'Web Worker must emit worker.ready');
        assert(
          res.status === 'worker:ready' || res.status === 'worker:ws_connected',
          `Unexpected worker status: ${res.status}`,
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T1-002',
      featureId: 31,
      tier: 1,
      name: 'WASM Worker connects /ws/v1 using 16B Big-Endian ctrl.hello and receives ctrl.hello_ok',
      tags: ['wasm', 'ws', 'wire-frame', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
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
        assertEqual(status, 'worker:ws_connected', 'Worker must reach ws_connected via 16B ctrl.hello');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T1-003',
      featureId: 31,
      tier: 1,
      name: 'WASM Worker sends im.send 16B binary frame and renders im.event broadcast in Chrome DOM',
      tags: ['wasm', 'im', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const bodyText = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.hello_ok'),
              null,
              { timeout: 10000 }
            );
            await page.fill('[data-testid="composer-input"]', 'Hello from WASM 16B Worker');
            await page.click('[data-testid="composer-send"]');
            await page.waitForFunction(
              () => document.body.innerText.includes('Hello from WASM 16B Worker'),
              null,
              { timeout: 10000 }
            );
            return await page.locator('[data-testid="message-list"]').innerText();
          `,
        });
        assert(bodyText.includes('Hello from WASM 16B Worker'), 'Sent message must appear in DOM stream');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T1-004',
      featureId: 31,
      tier: 1,
      name: 'IndexedDB offline outbox persists queued message across page.reload() and drains on reconnect',
      tags: ['wasm', 'indexeddb', 'offline', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{ queuedOk: boolean; drainedClientMsgId: string | null }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(() => window.__state && window.__state.workerReady === true);
            const cmsgId = 'cmsg_idb_' + Date.now();
            await page.evaluate((id) => {
              return new Promise((resolve) => {
                const w = new Worker('/_framework/denv-wasm-worker.mjs', { type: 'module' });
                w.onmessage = (ev) => {
                  if (ev.data.type === 'worker.ready') {
                    w.postMessage({ type: 'send_im', client_msg_id: id, body_text: 'Persisted IDB msg', forceOffline: true });
                  } else if (ev.data.type === 'outbox.queued') {
                    w.terminate();
                    resolve(true);
                  }
                };
                w.postMessage({ type: 'init', wsUrl: '', token: 'valid' });
              });
            }, cmsgId);

            await page.reload({ waitUntil: 'domcontentloaded' });
            await page.waitForFunction(
              (id) => window.__state && window.__state.workerEvents.some(e => e.type === 'outbox.drained' && e.client_msg_id === id),
              cmsgId,
              { timeout: 10000 }
            );
            const drained = await page.evaluate((id) => {
              const ev = window.__state.workerEvents.find(e => e.type === 'outbox.drained' && e.client_msg_id === id);
              return ev ? ev.client_msg_id : null;
            }, cmsgId);
            return { queuedOk: true, drainedClientMsgId: drained };
          `,
        });
        assertEqual(res.queuedOk, true, 'Offline outbox queue failed');
        assert(res.drainedClientMsgId !== null && res.drainedClientMsgId.startsWith('cmsg_idb_'), 'Persisted IDB outbox must drain after reload');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T1-005',
      featureId: 31,
      tier: 1,
      name: 'WASM Worker refuses local TinadecCore spawn (delegates to desktop worker) and verifies built _framework bundle',
      tags: ['wasm', 'core-delegation', 'aot', 'playwright'],
      requires: ['playwright', 'build_artifacts'],
      timeoutMs: 90_000,
      async run(ctx) {
        const bootstrapScript = path.join(ctx.config.repoRoot, 'scripts', 'bootstrap-dotnet-wasm.mjs');
        assert(fs.existsSync(bootstrapScript), 'scripts/bootstrap-dotnet-wasm.mjs must exist');

        if (ctx.mode === 'live') {
          const inspection = inspectBuiltDotnetFramework(ctx.config.repoRoot);
          if (!inspection.ok) {
            throw new MissingLiveCapabilityError('build_artifacts', inspection.reason);
          }
          assertEqual(
            inspection.mainAssemblyName,
            'TinadecDenv.WasmWorker',
            'Built .NET 11 dotnet.js mainAssemblyName mismatch',
          );
        }

        const pwa = await resolveWasmWorkerTarget(ctx);
        const delegated = await runPlaywrightScript<{ ready: boolean; ok: boolean; error_code: string; delegated_to: string }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 60_000,
          script: `
            return await page.evaluate(() => new Promise((resolve, reject) => {
              const w = new Worker('/_framework/denv-wasm-worker.mjs', { type: 'module' });
              let ready = false;
              w.onerror = (err) => {
                w.terminate();
                reject(new Error('Worker error: ' + (err.message || String(err))));
              };
              w.onmessage = (ev) => {
                const msg = ev.data || {};
                if (msg.type === 'worker.ready') {
                  ready = true;
                  w.postMessage({ type: 'spawn_core' });
                } else if (msg.type === 'core.delegated') {
                  w.terminate();
                  resolve({
                    ready,
                    ok: msg.ok,
                    error_code: msg.error_code,
                    delegated_to: msg.delegated_to,
                  });
                } else if (msg.type === 'worker.error') {
                  w.terminate();
                  reject(new Error('Unexpected worker.error: ' + JSON.stringify(msg)));
                }
              };
              w.postMessage({
                type: 'init',
                user_id: 'usr_e2e',
                device_id: 'dev_e2e',
                channel_id: 'chn_e2e',
                wsUrl: '',
                token: 'valid',
              });
            }));
          `,
        });
        assertEqual(delegated.ready, true, 'WASM worker must emit worker.ready');
        assertEqual(delegated.ok, false, 'WASM worker must refuse local TinadecCore spawn');
        assertEqual(delegated.error_code, 'wasm_worker_cannot_spawn_core', 'Expected wasm_worker_cannot_spawn_core');
        assertEqual(delegated.delegated_to, 'desktop_worker', 'Must delegate execution to desktop_worker');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T2-001',
      featureId: 31,
      tier: 2,
      name: 'Malformed binary frame (bad magic 0x45 and <16B truncated header) emits worker.error without crashing Worker',
      tags: ['wasm', 'wire-frame', 'negative', 'playwright'],
      requires: ['playwright', 'build_artifacts'],
      timeoutMs: 90_000,
      async run(ctx) {
        const target = await resolveWasmWorkerTarget(ctx);

        const workerFaultRes = await runPlaywrightScript<{
          hasBadMagic: boolean;
          hasTruncated: boolean;
          aliveAfter: boolean;
          errorCodes: string[];
        }>(ctx, {
          mode: 'browser',
          url: target.url,
          timeoutMs: 60_000,
          script: `
            return await page.evaluate(async () => {
              const w = new Worker('/_framework/denv-wasm-worker.mjs', { type: 'module' });
              const events = [];
              let resolveDone;
              let rejectDone;
              const donePromise = new Promise((resolve, reject) => {
                resolveDone = resolve;
                rejectDone = reject;
              });
              w.onerror = (err) => {
                rejectDone(new Error('Worker error: ' + (err.message || String(err))));
              };
              w.onmessage = (ev) => {
                events.push(ev.data);
                if (ev.data.type === 'worker.ready') {
                  // 1. Bad magic byte 0x45 with valid 16B header + '{}' payload
                  const badMagic = new Uint8Array(18);
                  const mv = new DataView(badMagic.buffer);
                  mv.setUint8(0, 0x45);
                  mv.setUint8(1, 0x01);
                  mv.setUint8(2, 0x01);
                  mv.setUint8(3, 0x01);
                  mv.setUint32(12, 2, false);
                  badMagic[16] = 0x7b;
                  badMagic[17] = 0x7d;
                  w.postMessage({ type: 'decode_raw_frame', buffer: badMagic.buffer }, [badMagic.buffer]);

                  // 2. Truncated <16B header (8 bytes)
                  const truncated = new Uint8Array([0x44, 0x01, 0x01, 0x01, 0x00, 0x00, 0x00, 0x00]);
                  w.postMessage({ type: 'decode_raw_frame', buffer: truncated.buffer }, [truncated.buffer]);

                  // 3. Verify worker remains alive and handles subsequent commands
                  w.postMessage({ type: 'spawn_core' });
                } else if (ev.data.type === 'core.delegated') {
                  resolveDone();
                }
              };
              w.postMessage({
                type: 'init',
                user_id: 'usr_e2e',
                device_id: 'dev_e2e',
                channel_id: 'chn_e2e',
                wsUrl: '',
                token: 'valid',
              });
              await donePromise;
              w.terminate();
              const errorCodes = events.filter(e => e.type === 'worker.error').map(e => e.code);
              return {
                hasBadMagic: errorCodes.includes('bad_magic'),
                hasTruncated: errorCodes.includes('truncated_frame'),
                aliveAfter: events.some(e => e.type === 'core.delegated'),
                errorCodes
              };
            });
          `,
        });
        assertEqual(
          workerFaultRes.hasBadMagic,
          true,
          `Expected bad_magic worker.error, got ${JSON.stringify(workerFaultRes.errorCodes)}`,
        );
        assertEqual(
          workerFaultRes.hasTruncated,
          true,
          `Expected truncated_frame worker.error, got ${JSON.stringify(workerFaultRes.errorCodes)}`,
        );
        assertEqual(workerFaultRes.aliveAfter, true, 'Worker must stay alive and responsive after decode errors');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T2-002',
      featureId: 31,
      tier: 2,
      name: 'Oversized payload (> 4 MiB) rejected by WASM Worker encoder before WS transmission',
      tags: ['wasm', 'boundary', 'wire-frame', 'negative', 'playwright'],
      requires: ['playwright', 'build_artifacts'],
      timeoutMs: 90_000,
      async run(ctx) {
        const target = await resolveWasmWorkerTarget(ctx);
        const err = await runPlaywrightScript<{ code: string; message: string } | null>(ctx, {
          mode: 'browser',
          url: target.url,
          timeoutMs: 60_000,
          script: `
            return await page.evaluate(() => new Promise((resolve, reject) => {
              const w = new Worker('/_framework/denv-wasm-worker.mjs', { type: 'module' });
              w.onerror = (e) => {
                w.terminate();
                reject(new Error('Worker error: ' + (e.message || String(e))));
              };
              w.onmessage = (ev) => {
                if (ev.data.type === 'worker.ready') {
                  w.postMessage({ type: 'send_im', client_msg_id: 'c_big', body_text: 'A'.repeat(4194305) });
                } else if (ev.data.type === 'worker.error') {
                  w.terminate();
                  resolve(ev.data);
                }
              };
              w.postMessage({
                type: 'init',
                user_id: 'usr_e2e',
                device_id: 'dev_e2e',
                channel_id: 'chn_e2e',
                wsUrl: '',
                token: 'valid',
              });
            }));
          `,
        });
        assert(err !== null, 'Expected worker.error for >4 MiB payload');
        assertEqual(err.code, 'payload_too_large', 'Expected payload_too_large error code');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T2-003',
      featureId: 31,
      tier: 2,
      name: 'Server push of malformed 0x45 magic & truncated <16B frames over /ws/v1 handled without crashing Worker',
      tags: ['wasm', 'ws', 'reconnect', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        requireMock(pwa.mock, ctx, 'Malformed WS frame injection requires mock PWA server');

        // Start a Node Playwright session polling state while server injects bad magic + truncated + WS drop
        const outcome = await runPlaywrightScript<{
          hasBadMagic: boolean;
          hasTruncated: boolean;
          reconnectedHelloCount: number;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.hello_ok'),
              null,
              { timeout: 10000 }
            );
            await page.evaluate(() => fetch('/__test/push-bad-frames-and-drop', { method: 'POST' }));
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.filter(e => e.type === 'ws.hello_ok').length >= 2,
              null,
              { timeout: 12000 }
            );
            return await page.evaluate(() => ({
              hasBadMagic: window.__state.workerErrors.some(e => e.code === 'bad_magic'),
              hasTruncated: window.__state.workerErrors.some(e => e.code === 'truncated_frame'),
              reconnectedHelloCount: window.__state.workerEvents.filter(e => e.type === 'ws.hello_ok').length
            }));
          `,
        });
        assert(outcome.hasBadMagic, 'Worker must report bad_magic');
        assert(outcome.hasTruncated, 'Worker must report truncated_frame');
        assert(outcome.reconnectedHelloCount >= 2, 'Worker must reconnect after WS drop');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T2-004',
      featureId: 31,
      tier: 2,
      name: 'Duplicate im.event with seq <= local_seq ignored by WASM Worker (zero duplicate DOM rows)',
      tags: ['wasm', 'seq', 'dedup', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        requireMock(pwa.mock, ctx, 'Duplicate WS seq push injection requires mock PWA server');
        const dupMsg = {
          id: 'msg_dup_seq10',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 10,
          client_msg_id: 'cmsg_dup_seq10',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user' as const,
          body_text: 'Unique Seq 10 Broadcast',
          created_at: Date.now(),
        };

        const res = await runPlaywrightScript<{ domMatches: number; dupIgnored: boolean }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          payload: { dupMsg },
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.hello_ok'),
              null,
              { timeout: 10000 }
            );
            await page.evaluate(async (m) => {
              await fetch('/__test/push-live-msg', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(m) });
              await fetch('/__test/push-live-msg', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(m) });
            }, payload.dupMsg);
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.duplicate_ignored'),
              null,
              { timeout: 10000 }
            );
            return await page.evaluate(() => ({
              domMatches: document.querySelectorAll('[data-msg-id="msg_dup_seq10"]').length,
              dupIgnored: window.__state.workerEvents.some(e => e.type === 'ws.duplicate_ignored' && e.seq === 10)
            }));
          `,
        });
        assertEqual(res.domMatches, 1, 'Duplicate seq=10 must render exactly 1 DOM row');
        assertEqual(res.dupIgnored, true, 'Worker must report ws.duplicate_ignored');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F31-T2-005',
      featureId: 31,
      tier: 2,
      name: 'Expired WS token surfaces ctrl.error auth banner and missing _framework detected cleanly',
      tags: ['wasm', 'auth', 'missing-framework', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        // 1. Expired auth token on WS handshake
        const pwaAuth = await resolvePwaUiTarget(ctx);
        const bannerVisible = await runPlaywrightScript<boolean>(ctx, {
          mode: 'browser',
          url: `${pwaAuth.url}/?token=expired`,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.auth_error'),
              null,
              { timeout: 10000 }
            );
            return await page.locator('[data-testid="auth-error-banner"]').isVisible();
          `,
        });
        assertEqual(bannerVisible, true, 'Auth error banner must become visible on ctrl.error');

        // 2. Missing _framework/dotnet.js detection
        if (ctx.mode === 'mock') {
          const pwaMissing = await resolvePwaUiTarget(ctx, { missingFramework: true });
          const missingState = await runPlaywrightScript<{ statusText: string; hasErr: boolean }>(ctx, {
            mode: 'browser',
            url: pwaMissing.url,
            timeoutMs: 45_000,
            allowConsoleErrors: true, // fetch 404 logs console error in browser
            script: `
              await page.waitForFunction(
                () => window.__state && window.__state.workerErrors.some(e => e.code === 'missing_framework'),
                null,
                { timeout: 10000 }
              );
              return {
                statusText: await page.locator('[data-testid="worker-status"]').textContent(),
                hasErr: await page.evaluate(() => window.__state.workerErrors.some(e => e.code === 'missing_framework'))
              };
            `,
          });
          assertEqual(missingState.statusText, 'worker:missing_framework', 'Missing _framework must be detected');
          assertEqual(missingState.hasErr, true, 'missing_framework error must be recorded');
        }
      },
    }),
  );
}
