import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { sha256Hex } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import {
  ChannelId,
  decodeFrame,
  decodeJsonPayload,
  encodeFrame,
  encodeJsonFrame,
  FrameFlags,
  FrameType,
} from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  P2P_CHUNK_SIZE_BYTES,
  requireMock,
  resolveDaemonTarget,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T1-001',
      featureId: 30,
      tier: 1,
      name: 'POST /local/v1/p2p/send-file computes SHA-256 and exact 256 KiB (262,144B) chunk count',
      tags: ['p2p', 'chunking', 'sha256'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const srcFile = path.join(ctx.tempDir, 'sample-700k.bin');
        const buf = crypto.randomBytes(700 * 1024); // 716,800 B -> ceil(716800 / 262144) = 3 chunks
        fs.writeFileSync(srcFile, buf);

        const res = await daemon.authedClient.request<{
          transfer_id: string;
          sha256_hex: string;
          size_bytes: number;
          chunk_count: number;
          status: string;
        }>('POST', '/local/v1/p2p/send-file', {
          body: {
            target_user_id: 'usr_peer_1',
            conversation_id: 'dmc_peer_1',
            scope: 'dm',
            file_path: srcFile,
          },
        });
        assertEqual(res.status, 200, 'p2p/send-file failed');
        assertEqual(res.body.size_bytes, buf.byteLength, 'size_bytes mismatch');
        assertEqual(res.body.chunk_count, 3, '700 KiB must split into 3 chunks of 256 KiB');
        assertEqual(res.body.sha256_hex, sha256Hex(buf), 'SHA-256 mismatch');
        assertEqual(res.body.status, 'offering', 'Initial status must be offering');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T1-002',
      featureId: 30,
      tier: 1,
      name: 'Full P2P offer -> accept -> chunk transfer yields byte-identical file in isolated inbox',
      tags: ['p2p', 'transfer', 'inbox'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const srcFile = path.join(ctx.tempDir, 'release-bundle.tar.zst');
        const data = crypto.randomBytes(600 * 1024);
        fs.writeFileSync(srcFile, data);

        const offer = await daemon.authedClient.request<{ transfer_id: string; sha256_hex: string }>(
          'POST',
          '/local/v1/p2p/send-file',
          {
            body: {
              target_user_id: 'usr_peer_1',
              conversation_id: 'dmc_peer_1',
              scope: 'dm',
              file_path: srcFile,
            },
          },
        );
        assertEqual(offer.status, 200, 'send-file failed');
        requireMock(
          daemon.mock,
          ctx,
          'Single-daemon self-accept P2P shortcut requires mock daemon (live daemon requires incoming RtcSignal offer)',
        );

        const accept = await daemon.authedClient.request<{
          transfer_id: string;
          status: string;
          saved_path: string;
        }>('POST', '/local/v1/p2p/accept-file', {
          body: { transfer_id: offer.body.transfer_id, accept: true },
        });
        assertEqual(accept.status, 200, 'accept-file failed');
        assertEqual(accept.body.status, 'completed', 'Transfer must complete');
        assert(fs.existsSync(accept.body.saved_path), 'Saved file missing in isolated inbox');
        const received = fs.readFileSync(accept.body.saved_path);
        assertEqual(sha256Hex(received), offer.body.sha256_hex, 'Received file SHA-256 must match source');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T1-003',
      featureId: 30,
      tier: 1,
      name: '.part bitmap resume interrupts mid-transfer and resumes ONLY missing chunk indices',
      tags: ['p2p', 'resume', 'bitmap'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(
          daemon.mock,
          ctx,
          'P2P mid-transfer interrupt and .part bitmap inspection require mock daemon',
        );
        const srcFile = path.join(ctx.tempDir, 'resume-4chunks.bin');
        const data = crypto.randomBytes(900 * 1024); // 4 chunks
        fs.writeFileSync(srcFile, data);

        const offer = await daemon.authedClient.request<{ transfer_id: string; chunk_count: number }>(
          'POST',
          '/local/v1/p2p/send-file',
          {
            body: {
              target_user_id: 'usr_peer_1',
              conversation_id: 'dmc_peer_1',
              scope: 'dm',
              file_path: srcFile,
            },
          },
        );
        assertEqual(offer.body.chunk_count, 4, 'Expected 4 chunks');

        const partial = await daemon.authedClient.request<{ status: string; completed_chunks: number }>(
          'POST',
          '/local/v1/p2p/accept-file',
          {
            body: {
              transfer_id: offer.body.transfer_id,
              accept: true,
              interrupt_after_chunk: 2,
            },
          },
        );
        assertEqual(partial.status, 200, 'Partial accept failed');
        assertEqual(partial.body.status, 'transferring', 'Interrupted transfer must stay transferring');
        assertEqual(partial.body.completed_chunks, 2, 'Expected 2 completed chunks before interrupt');

        const rec = daemonMock.getTransfer(offer.body.transfer_id)!;
        assert(fs.existsSync(rec.part_path) && fs.existsSync(rec.meta_path), '.part and .part.meta must exist');
        // Bitmap byte 0 low bits 0,1 set (0b00000011 = 3)
        assertEqual(rec.bitmap[0], 0b0000_0011, 'Bitmap must record chunks [0,1] only');

        const resumed = await daemon.authedClient.request<{
          status: string;
          resumed_chunks: number[];
          saved_path: string;
        }>('POST', `/local/v1/p2p/transfers/${offer.body.transfer_id}/resume`);
        assertEqual(resumed.status, 200, 'Resume failed');
        assertEqual(resumed.body.status, 'completed', 'Resumed transfer must complete');
        assertEqual(JSON.stringify(resumed.body.resumed_chunks), JSON.stringify([2, 3]), 'Must resume ONLY [2,3]');
        assertEqual(sha256Hex(fs.readFileSync(resumed.body.saved_path)), sha256Hex(data), 'Final SHA-256 mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T1-004',
      featureId: 30,
      tier: 1,
      name: 'P2P progress events (offering -> transferring -> completed) broadcast over /local/ws',
      tags: ['p2p', 'ws', 'progress'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const statuses: string[] = [];
        const progressEvents: Array<{ transfer_id?: string; status?: string }> = [];
        const ws = new WebSocket(`${daemon.wsUrl}?token=${encodeURIComponent(daemon.bearerToken)}`);
        ctx.onCleanup(() => ws.close());
        await new Promise<void>((resolve, reject) => {
          ws.onopen = () => resolve();
          ws.onerror = (e) => reject(new Error(String(e)));
        });
        ws.onmessage = (ev) => {
          const parsed = JSON.parse(String(ev.data)) as {
            event_type: string;
            payload?: { transfer_id?: string; status?: string };
          };
          if (parsed.event_type === 'p2p.progress' && parsed.payload?.status) {
            statuses.push(parsed.payload.status);
            progressEvents.push(parsed.payload);
          }
        };

        await daemon.authedClient.request('GET', '/local/v1/health');
        await Bun.sleep(50);

        const srcFile = path.join(ctx.tempDir, 'ws-progress.bin');
        fs.writeFileSync(srcFile, crypto.randomBytes(300 * 1024));
        let offer!: { status: number; body: { transfer_id: string } };
        let sawOffering = false;
        for (let attempt = 1; attempt <= 3; attempt++) {
          offer = await daemon.authedClient.request<{ transfer_id: string }>('POST', '/local/v1/p2p/send-file', {
            body: { target_user_id: 'usr_peer_1', conversation_id: 'dmc_peer_1', scope: 'dm', file_path: srcFile },
          });
          assertEqual(offer.status, 200, 'send-file failed');
          const waitOfferStart = Date.now();
          while (Date.now() - waitOfferStart < 1500) {
            if (
              progressEvents.some(
                (e) => e.transfer_id === offer.body.transfer_id && e.status === 'offering',
              )
            ) {
              sawOffering = true;
              break;
            }
            await Bun.sleep(25);
          }
          if (sawOffering) break;
          if (attempt < 3) await Bun.sleep(100);
        }
        assert(sawOffering, `Expected offering in ${JSON.stringify(statuses)}`);

        requireMock(
          daemon.mock,
          ctx,
          'Single-daemon P2P transferring/completed self-accept shortcut requires mock daemon',
        );

        await daemon.authedClient.request('POST', '/local/v1/p2p/accept-file', {
          body: { transfer_id: offer.body.transfer_id, accept: true },
        });
        await Bun.sleep(100);

        assert(statuses.includes('transferring'), `Expected transferring in ${JSON.stringify(statuses)}`);
        assert(statuses.includes('completed'), `Expected completed in ${JSON.stringify(statuses)}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T1-005',
      featureId: 30,
      tier: 1,
      name: 'Executable artifact (.ps1/.exe) lands in isolated non-executable inbox without auto-execution',
      tags: ['p2p', 'security', 'inbox'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const markerPath = path.join(ctx.tempDir, 'pwned.marker');
        const scriptFile = path.join(ctx.tempDir, 'deploy-check.ps1');
        fs.writeFileSync(scriptFile, `Set-Content -Path '${markerPath}' -Value 'executed'\n`, 'utf8');

        const offer = await daemon.authedClient.request<{ transfer_id: string }>('POST', '/local/v1/p2p/send-file', {
          body: {
            channel_id: 'chn_alpha',
            target_user_id: 'usr_runner',
            conversation_id: 'cnv_general',
            scope: 'channel',
            file_path: scriptFile,
          },
        });
        assertEqual(offer.status, 200, 'send-file failed');
        requireMock(daemon.mock, ctx, 'Single-daemon self-accept P2P inbox test requires mock daemon');

        const accept = await daemon.authedClient.request<{ saved_path: string }>('POST', '/local/v1/p2p/accept-file', {
          body: { transfer_id: offer.body.transfer_id, accept: true },
        });
        assertEqual(accept.status, 200, 'Accept failed');
        assert(fs.existsSync(accept.body.saved_path), 'Saved artifact must exist at saved_path');
        assert(
          path.dirname(accept.body.saved_path) !== path.dirname(scriptFile),
          'Artifact must be isolated outside source directory',
        );
        assert(
          path.basename(path.dirname(accept.body.saved_path)).toLowerCase().includes('inbox'),
          `Expected isolated inbox directory, got ${accept.body.saved_path}`,
        );
        if (daemon.mock) {
          assertEqual(
            path.dirname(accept.body.saved_path),
            daemon.mock.getP2pInboxDir(),
            'Artifact must land strictly inside isolated p2p-inbox directory',
          );
        }
        assert(!fs.existsSync(markerPath), 'Received payload must NEVER auto-execute');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T2-001',
      featureId: 30,
      tier: 2,
      name: 'Exact chunk boundary BVA: 262,144B = 1 chunk, 262,145B = 2 chunks, 0B = 0 chunks',
      tags: ['p2p', 'boundary'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const f0 = path.join(ctx.tempDir, 'empty.bin');
        const f1 = path.join(ctx.tempDir, 'exact-256k.bin');
        const f2 = path.join(ctx.tempDir, 'plus1-256k.bin');
        fs.writeFileSync(f0, Buffer.alloc(0));
        fs.writeFileSync(f1, crypto.randomBytes(P2P_CHUNK_SIZE_BYTES));
        fs.writeFileSync(f2, crypto.randomBytes(P2P_CHUNK_SIZE_BYTES + 1));

        const r0 = await daemon.authedClient.request<{ chunk_count: number }>('POST', '/local/v1/p2p/send-file', {
          body: { target_user_id: 'u', conversation_id: 'd', scope: 'dm', file_path: f0 },
        });
        const r1 = await daemon.authedClient.request<{ chunk_count: number }>('POST', '/local/v1/p2p/send-file', {
          body: { target_user_id: 'u', conversation_id: 'd', scope: 'dm', file_path: f1 },
        });
        const r2 = await daemon.authedClient.request<{ chunk_count: number }>('POST', '/local/v1/p2p/send-file', {
          body: { target_user_id: 'u', conversation_id: 'd', scope: 'dm', file_path: f2 },
        });
        assertEqual(r0.body.chunk_count, 0, '0B file must yield 0 chunks');
        assertEqual(r1.body.chunk_count, 1, '262,144B file must yield 1 chunk');
        assertEqual(r2.body.chunk_count, 2, '262,145B file must yield 2 chunks');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T2-002',
      featureId: 30,
      tier: 2,
      name: 'Corrupted chunk SHA-256 mismatch rejected and .part bitmap bit stays 0',
      tags: ['p2p', 'integrity', 'sha256', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'Chunk corruption injection requires mock daemon');
        const f = path.join(ctx.tempDir, 'corrupt-test.bin');
        const buf = crypto.randomBytes(3 * P2P_CHUNK_SIZE_BYTES);
        fs.writeFileSync(f, buf);

        const offer = await daemon.authedClient.request<{ transfer_id: string }>('POST', '/local/v1/p2p/send-file', {
          body: { target_user_id: 'u', conversation_id: 'd', scope: 'dm', file_path: f },
        });
        await daemon.authedClient.request('POST', '/local/v1/p2p/accept-file', {
          body: { transfer_id: offer.body.transfer_id, accept: true, interrupt_after_chunk: 1 },
        });

        // Inject 1 flipped byte in chunk 1
        const badChunk = Buffer.from(buf.subarray(P2P_CHUNK_SIZE_BYTES, 2 * P2P_CHUNK_SIZE_BYTES));
        badChunk[0] = (badChunk[0]! ^ 0xff) & 0xff;
        const check = daemonMock.injectCorruptChunk(offer.body.transfer_id, 1, badChunk);
        assertEqual(check.verified, false, 'Corrupt chunk must fail SHA-256 check');
        assert(check.missingChunks.includes(1), 'Corrupt chunk 1 must remain missing (bitmap bit 0)');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T2-003',
      featureId: 30,
      tier: 2,
      name: 'Malicious file_name (../../evil.ps1, C:\\Windows\\foo, CON.txt) rejected before .part write',
      tags: ['p2p', 'security', 'traversal', 'negative'],
      requires: ['daemon'],
      timeoutMs: 60_000,
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const nestedDir = path.join(ctx.tempDir, 'sub', 'nested');
        fs.mkdirSync(nestedDir, { recursive: true });
        const f = path.join(nestedDir, 'payload.bin');
        fs.writeFileSync(f, Buffer.from('safe-bytes'));

        // Verify send-file strips parent directories to safe leaf name via /local/ws p2p.progress
        const progressEvents: Array<{
          channel_id?: string;
          payload?: {
            transfer_id?: string;
            status?: string;
            file_name?: string;
            error?: string;
          };
        }> = [];
        const ws = new WebSocket(`${daemon.wsUrl}?token=${encodeURIComponent(daemon.bearerToken)}`);
        ctx.onCleanup(() => ws.close());
        await new Promise<void>((resolve, reject) => {
          ws.onopen = () => resolve();
          ws.onerror = (e) => reject(new Error(String(e)));
        });
        ws.onmessage = (ev) => {
          const parsed = JSON.parse(String(ev.data)) as {
            event_type?: string;
            channel_id?: string;
            payload?: {
              transfer_id?: string;
              status?: string;
              file_name?: string;
              error?: string;
            };
          };
          if (parsed.event_type === 'p2p.progress') {
            progressEvents.push(parsed);
          }
        };

        await daemon.authedClient.request('GET', '/local/v1/health');
        await Bun.sleep(50);

        let stripEvt: (typeof progressEvents)[number] | undefined;
        for (let attempt = 1; attempt <= 3; attempt++) {
          const stripRes = await daemon.authedClient.request<{ transfer_id: string }>(
            'POST',
            '/local/v1/p2p/send-file',
            { body: { target_user_id: 'u', conversation_id: 'd', scope: 'dm', file_path: f } },
          );
          assertEqual(stripRes.status, 200, 'send-file with nested path must succeed');
          const transferId = stripRes.body.transfer_id;
          const waitFnStart = Date.now();
          while (Date.now() - waitFnStart < 1500) {
            stripEvt = progressEvents.find(
              (e) => e.payload?.transfer_id === transferId && typeof e.payload?.file_name === 'string',
            );
            if (stripEvt) break;
            await Bun.sleep(25);
          }
          if (stripEvt) break;
          if (attempt < 3) await Bun.sleep(100);
        }
        assert(stripEvt !== undefined, 'Expected p2p.progress event with file_name on /local/ws');
        assertEqual(stripEvt.payload?.file_name, 'payload.bin', 'Parent directories must strip to safe leaf name');

        if (daemon.mock) {
          for (const badName of ['../../evil.ps1', 'C:\\Windows\\System32\\cmd.exe', 'CON.txt', 'bad\0.bin']) {
            const res = await daemon.authedClient.request('POST', '/local/v1/p2p/send-file', {
              body: {
                target_user_id: 'u',
                conversation_id: 'd',
                scope: 'dm',
                file_path: f,
                file_name: badName,
              },
            });
            assertProblemDetails(res.status, res.body, 400, 'invalid_file_name');
          }
        } else {
          let activeWs: { send(data: Uint8Array): number } | undefined;
          let wsAuthedResolve: (() => void) | undefined;
          const wsAuthedPromise = new Promise<void>((resolve) => {
            wsAuthedResolve = resolve;
          });

          const upstream = Bun.serve({
            port: 0,
            hostname: '127.0.0.1',
            fetch(req, srv) {
              const u = new URL(req.url);
              if (u.pathname === '/ws/v1') {
                if (srv.upgrade(req)) return undefined;
                return new Response('upgrade failed', { status: 400 });
              }
              return new Response('not found', { status: 404 });
            },
            websocket: {
              open(sock) {
                activeWs = sock;
              },
              message(sock, raw) {
                const bytes =
                  typeof raw === 'string'
                    ? new TextEncoder().encode(raw)
                    : new Uint8Array(raw);
                try {
                  const { frame } = decodeFrame(bytes);
                  if (frame.channelId === ChannelId.CTRL && frame.frameType === FrameType.JSON_EVENT) {
                    const env = decodeJsonPayload<{ op: string }>(frame);
                    if (env.op === 'ctrl.hello') {
                      const helloOkPayload = new TextEncoder().encode(
                        JSON.stringify({
                          user: {
                            id: 'usr_self',
                            handle: 'self',
                            display_name: 'Self',
                            avatar_url: 'https://example.invalid/avatar.png',
                          },
                          channel_id: 'chn_p2p_sec',
                          effective_role: 'member',
                          effective_device_role: 'worker',
                          quota_state: {
                            channel_id: 'chn_p2p_sec',
                            state: 'active',
                            source: 'free_default',
                            plan_tier: 'free',
                            singleton_lock: true,
                            max_members: 10,
                            max_worker_devices: 3,
                            current_members: 1,
                            current_workers: 1,
                            relay_enabled: false,
                            allow_local_auth: false,
                          },
                          server_time: Date.now(),
                          gaps: [],
                          pending_exec_events: 0,
                        }),
                      );
                      sock.send(
                        encodeFrame({
                          channelId: ChannelId.CTRL,
                          frameType: FrameType.ACK,
                          flags: FrameFlags.NONE,
                          reqId: frame.reqId,
                          payload: helloOkPayload,
                        }),
                      );
                      wsAuthedResolve?.();
                    }
                  }
                } catch {
                  // ignore test frame parse errors
                }
              },
            },
          });
          let upstreamStopped = false;
          ctx.onCleanup(() => {
            if (!upstreamStopped) upstream.stop(true);
          });

          const reg = await daemon.authedClient.request('PUT', '/local/v1/channels/chn_p2p_sec/endpoint', {
            body: {
              channel_id: 'chn_p2p_sec',
              kind: 'selfhost',
              endpoint_url: `http://127.0.0.1:${upstream.port}`,
              channel_ticket_jwt: 'jwt_p2p_sec',
            },
          });
          assertEqual(reg.status, 200, 'Register chn_p2p_sec endpoint failed');

          await Promise.race([
            wsAuthedPromise,
            new Promise<never>((_, rej) => setTimeout(() => rej(new Error('ctrl.hello timeout on fake upstream')), 10_000)),
          ]);
          assert(activeWs !== undefined, 'Fake upstream WS must be connected');

          const dummySha = sha256Hex(Buffer.from('safe-bytes'));
          const makeOfferSignalFrame = (transferId: string, fileName: string): Uint8Array =>
            encodeJsonFrame(ChannelId.SIGNAL, 'rtc.signal', {
              kind: 'p2p_file_offer',
              session_ref: transferId,
              conversation_id: 'dmc_p2p_sec',
              from_user_id: 'usr_attacker',
              from_device_id: 'dev_attacker',
              sdp: JSON.stringify({
                transfer_id: transferId,
                host: '127.0.0.1',
                tcp_port: 49111,
                session_token: 'tok_p2p_sec',
                chunk_sha256_hexes: [dummySha],
              }),
              file_offer: {
                transfer_id: transferId,
                file_name: fileName,
                mime_type: 'application/octet-stream',
                size_bytes: 10,
                sha256_hex: dummySha,
                chunk_size_bytes: P2P_CHUNK_SIZE_BYTES,
                chunk_count: 1,
              },
            });

          const waitForProgress = async (transferId: string, expectedStatus?: string) => {
            const deadline = Date.now() + 5_000;
            while (Date.now() < deadline) {
              const match = progressEvents.find(
                (e) =>
                  e.payload?.transfer_id === transferId &&
                  (expectedStatus === undefined || e.payload?.status === expectedStatus),
              );
              if (match) return match;
              await Bun.sleep(20);
            }
            return undefined;
          };

          const badNames = ['../../evil.ps1', 'C:\\Windows\\System32\\cmd.exe', 'CON.txt', 'bad\0.bin'];
          for (let i = 0; i < badNames.length; i++) {
            const badName = badNames[i]!;
            const transferId = `xfr_bad_${i}_${crypto.randomBytes(4).toString('hex')}`;
            activeWs.send(makeOfferSignalFrame(transferId, badName));

            const evt = await waitForProgress(transferId);
            assert(evt !== undefined, `Expected p2p.progress failure event for malicious filename ${JSON.stringify(badName)}`);
            assertEqual(evt.payload?.status, 'failed', `Malicious filename ${JSON.stringify(badName)} must fail`);
            assert(
              (evt.payload?.error ?? '').includes('Rejected unsafe P2P filename'),
              `Expected 'Rejected unsafe P2P filename' error, got: ${evt.payload?.error}`,
            );

            const acc = await daemon.authedClient.request('POST', '/local/v1/p2p/accept-file', {
              body: { transfer_id: transferId, accept: true },
            });
            assertProblemDetails(acc.status, acc.body, 404, 'transfer_not_found');
          }

          // Verify zero .part files were created in p2p-staging
          const collectFiles = (dir: string): string[] => {
            if (!fs.existsSync(dir)) return [];
            const out: string[] = [];
            for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
              const full = path.join(dir, entry.name);
              if (entry.isDirectory()) out.push(...collectFiles(full));
              else out.push(full);
            }
            return out;
          };
          const daemonDataDirs = fs
            .readdirSync(ctx.tempDir, { withFileTypes: true })
            .filter((d) => d.isDirectory() && d.name.startsWith('daemon_data_'))
            .map((d) => path.join(ctx.tempDir, d.name, 'p2p-staging'));
          for (const stagingDir of daemonDataDirs) {
            const partFiles = collectFiles(stagingDir).filter((p) => p.endsWith('.part'));
            assertEqual(partFiles.length, 0, `Expected 0 .part files in ${stagingDir}, found: ${partFiles.join(', ')}`);
          }

          // Push one valid p2p_file_offer (safe.bin) and verify save_dir traversal returns 400 invalid_save_dir
          const safeTransferId = `xfr_safe_${crypto.randomBytes(4).toString('hex')}`;
          activeWs.send(makeOfferSignalFrame(safeTransferId, 'safe.bin'));
          const safeEvt = await waitForProgress(safeTransferId, 'offering');
          assert(safeEvt !== undefined, 'Expected p2p.progress offering event for safe.bin');

          const badSaveDir = await daemon.authedClient.request('POST', '/local/v1/p2p/accept-file', {
            body: { transfer_id: safeTransferId, accept: true, save_dir: '../../evil-dir' },
          });
          assertProblemDetails(badSaveDir.status, badSaveDir.body, 400, 'invalid_save_dir');

          upstreamStopped = true;
          upstream.stop(true);
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T2-004',
      featureId: 30,
      tier: 2,
      name: 'Receiver rejection (accept=false) transitions transfer to rejected and writes zero bytes to inbox',
      tags: ['p2p', 'reject', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const f = path.join(ctx.tempDir, 'declined.bin');
        fs.writeFileSync(f, crypto.randomBytes(64 * 1024));

        const offer = await daemon.authedClient.request<{ transfer_id: string }>('POST', '/local/v1/p2p/send-file', {
          body: { target_user_id: 'u', conversation_id: 'd', scope: 'dm', file_path: f },
        });
        assertEqual(offer.status, 200, 'send-file failed');
        requireMock(daemon.mock, ctx, 'Single-daemon self-reject P2P shortcut requires mock daemon');

        const reject = await daemon.authedClient.request<{ status: string; saved_path?: string | null }>(
          'POST',
          '/local/v1/p2p/accept-file',
          {
            body: { transfer_id: offer.body.transfer_id, accept: false },
          },
        );
        assertEqual(reject.status, 200, 'Decline must return 200');
        assertEqual(reject.body.status, 'rejected', 'Status must be rejected');
        assert(!reject.body.saved_path, 'Rejected transfer must not yield a saved_path');
        if (daemon.mock) {
          assertEqual(fs.readdirSync(daemon.mock.getP2pInboxDir()).length, 0, 'Inbox must contain 0 files');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F30-T2-005',
      featureId: 30,
      tier: 2,
      name: 'Unknown transfer_id or missing source file_path returns RFC 9457 404 without panic',
      tags: ['p2p', 'validation', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const missingSrc = await daemon.authedClient.request('POST', '/local/v1/p2p/send-file', {
          body: {
            target_user_id: 'u',
            conversation_id: 'd',
            scope: 'dm',
            file_path: path.join(ctx.tempDir, 'does-not-exist.bin'),
          },
        });
        assertProblemDetails(missingSrc.status, missingSrc.body, 404, 'file_not_found');

        const missingXfer = await daemon.authedClient.request('POST', '/local/v1/p2p/accept-file', {
          body: { transfer_id: 'p2p_nonexistent', accept: true },
        });
        assertProblemDetails(missingXfer.status, missingXfer.body, 404, 'transfer_not_found');
      },
    }),
  );
}
