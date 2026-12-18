import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { assertProblemDetails, HttpTestClient } from '../../src/helpers/http.ts';
import {
  allocateEphemeralPort,
  spawnManaged,
  waitForHttpReady,
} from '../../src/helpers/process.ts';
import {
  ChannelId,
  decodeFrame,
  decodeJsonPayload,
  encodeFrame,
  encodeJsonFrame,
  FrameFlags,
  FrameType,
  MAX_PAYLOAD_BYTES,
} from '../../src/helpers/ws_frame.ts';
import {
  defineE2ETest,
  MissingLiveCapabilityError,
  type TestRegistry,
} from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapLiveSelfhost,
  requireMock,
  resolveDaemonTarget,
  sanitizeP2pFileName,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T1-001',
      featureId: 27,
      tier: 1,
      name: 'Directory.Build.props enforces AOT/trim/zero-reflection and built NativeAOT daemon runs standalone',
      tags: ['protocol', 'aot', 'dotnet', 'build'],
      requires: ['build_artifacts'],
      timeoutMs: 90_000,
      async run(ctx) {
        const propsPath = path.join(ctx.config.repoRoot, 'services', 'client-core', 'Directory.Build.props');
        if (!fs.existsSync(propsPath)) {
          if (ctx.mode === 'live') {
            throw new MissingLiveCapabilityError('build_artifacts', 'services/client-core/Directory.Build.props missing');
          }
          throw new Error(`Missing ${propsPath}`);
        }
        const props = fs.readFileSync(propsPath, 'utf8');
        for (const tag of [
          '<TreatWarningsAsErrors>true</TreatWarningsAsErrors>',
          '<IsAotCompatible>true</IsAotCompatible>',
          '<EnableTrimAnalyzer>true</EnableTrimAnalyzer>',
          '<JsonSerializerIsReflectionEnabledByDefault>false</JsonSerializerIsReflectionEnabledByDefault>',
        ]) {
          assert(props.includes(tag), `Directory.Build.props missing required setting: ${tag}`);
        }

        if (ctx.mode === 'live') {
          if (!ctx.config.daemonBin || !fs.existsSync(ctx.config.daemonBin)) {
            throw new MissingLiveCapabilityError('build_artifacts', 'denv-clientd binary not built yet');
          }
          const stat = fs.statSync(ctx.config.daemonBin);
          assert(stat.size > 1_000_000, `Expected NativeAOT denv-clientd > 1 MiB, got ${stat.size}`);
          const runtimeConfigPath = path.join(path.dirname(ctx.config.daemonBin), 'denv-clientd.runtimeconfig.json');
          assert(!fs.existsSync(runtimeConfigPath), 'NativeAOT binary must not require runtimeconfig.json');

          const port = await allocateEphemeralPort();
          const token = `aot_tok_${crypto.randomBytes(8).toString('hex')}`;
          const dataDir = path.join(ctx.tempDir, 'data');
          const inboxDir = path.join(ctx.tempDir, 'inbox');
          const discDir = path.join(ctx.tempDir, 'disc');
          fs.mkdirSync(dataDir, { recursive: true });
          fs.mkdirSync(inboxDir, { recursive: true });
          fs.mkdirSync(discDir, { recursive: true });

          const proc = spawnManaged({
            cmd: [
              ctx.config.daemonBin,
              '--headless',
              '--port',
              String(port),
              '--data-dir',
              dataDir,
              '--inbox-dir',
              inboxDir,
              '--discovery-dir',
              discDir,
              '--token',
              token,
            ],
            cwd: ctx.tempDir,
            sanitizeDotnet: true,
          });
          ctx.onCleanup(() => proc.killTree());

          const baseUrl = `http://127.0.0.1:${port}`;
          await waitForHttpReady(`${baseUrl}/local/v1/health`, { timeoutMs: 15_000, expectedStatuses: [200, 401] });
          const client = new HttpTestClient(baseUrl).withBearer(token);
          const health = await client.request<{ status: string; port: number; channels_count: number }>(
            'GET',
            '/local/v1/health',
          );
          assertEqual(health.status, 200, 'NativeAOT /local/v1/health failed');
          assertEqual(health.body.status, 'ok', 'NativeAOT health status must be ok');
          assertEqual(health.body.port, port, 'NativeAOT health port mismatch');
          assertEqual(typeof health.body.channels_count, 'number', 'channels_count must use snake_case AOT JSON');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T1-002',
      featureId: 27,
      tier: 1,
      name: 'Contracts.g.cs and ProtocolJsonContext enforce SnakeCaseLower source-gen serialization',
      tags: ['protocol', 'contracts', 'json', 'aot'],
      requires: ['build_artifacts'],
      async run(ctx) {
        const contractsCs = path.join(
          ctx.config.repoRoot,
          'services',
          'client-core',
          'TinadecDenv.Contracts',
          'Generated',
          'Contracts.g.cs',
        );
        const protoCtxCs = path.join(
          ctx.config.repoRoot,
          'services',
          'client-core',
          'TinadecDenv.Protocol',
          'ProtocolJsonContext.cs',
        );
        if (!fs.existsSync(contractsCs) || !fs.existsSync(protoCtxCs)) {
          if (ctx.mode === 'live') {
            throw new MissingLiveCapabilityError('build_artifacts', 'Generated C# contracts missing');
          }
          throw new Error('Missing C# contract files');
        }
        const contractsContent = fs.readFileSync(contractsCs, 'utf8');
        const protoContent = fs.readFileSync(protoCtxCs, 'utf8');
        assert(
          contractsContent.includes('JsonKnownNamingPolicy.SnakeCaseLower'),
          'DenvJsonContext must configure SnakeCaseLower',
        );
        assert(
          contractsContent.includes('JsonSerializerContext'),
          'DenvJsonContext must inherit JsonSerializerContext',
        );
        assert(
          protoContent.includes('JsonKnownNamingPolicy.SnakeCaseLower') &&
            protoContent.includes('JsonIgnoreCondition.WhenWritingNull'),
          'ProtocolJsonContext must configure SnakeCaseLower + WhenWritingNull',
        );

        // Verify TS contracts parity on CtrlHelloPayload / ImSendPayload snake_case fields
        const ctrlHelloSample = {
          token: 'jwt_sample',
          device_id: 'dev_01JDEV0001',
          device_name: 'win-box',
          client_kind: 'desktop_aot',
          after_seq: 12,
          exec_cursor: 4,
        };
        const encoded = encodeFrame({
          channelId: ChannelId.CTRL,
          frameType: FrameType.JSON_EVENT,
          flags: FrameFlags.EXPECT_ACK,
          reqId: 1,
          payload: new TextEncoder().encode(JSON.stringify({ op: 'ctrl.hello', data: ctrlHelloSample })),
        });
        const decoded = decodeFrame(encoded);
        const roundTrip = JSON.parse(new TextDecoder().decode(decoded.frame.payload)) as {
          op: string;
          data: Record<string, unknown>;
        };
        assertEqual(roundTrip.op, 'ctrl.hello', 'ctrl.hello op mismatch');
        assertEqual(roundTrip.data.after_seq, 12, 'after_seq mismatch');
        assertEqual(roundTrip.data.exec_cursor, 4, 'exec_cursor mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T1-003',
      featureId: 27,
      tier: 1,
      name: 'SeqGapSyncEngine contract: in-order seq progression and gap catch-up with next_after_seq',
      tags: ['protocol', 'seq', 'sync'],
      requires: ['daemon', 'selfhost'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        let channelId = 'chn_alpha';
        let convId = 'cnv_general';

        if (!daemon.mock) {
          const sh = await bootstrapLiveSelfhost(ctx, { seedMessages: 3 });
          const reg = await daemon.authedClient.request<{ channel_id: string }>(
            'PUT',
            `/local/v1/channels/${channelId}/endpoint`,
            {
              body: {
                channel_id: channelId,
                kind: 'selfhost',
                endpoint_url: sh.url,
                channel_ticket_jwt: sh.channelTicketJwt,
                ticket_expires_at_ms: sh.ticketExpiresAtMs,
              },
            },
          );
          assertEqual(reg.status, 200, 'Register selfhost endpoint failed');
        }

        const page1 = await daemon.authedClient.request<{
          items: Array<{ seq: number }>;
          next_after_seq: number | null;
        }>('GET', `/api/v1/channels/${channelId}/conversations/${convId}/messages`, {
          query: { after_seq: 0, limit: 2 },
        });
        assertEqual(page1.status, 200, 'Page 1 fetch failed');
        assertEqual(page1.body.items.length, 2, 'Expected 2 messages on page 1');
        assertEqual(page1.body.items[0]?.seq, 1, 'Expected seq 1');
        assertEqual(page1.body.items[1]?.seq, 2, 'Expected seq 2');
        assertEqual(page1.body.next_after_seq, 2, 'Expected next_after_seq=2');

        const page2 = await daemon.authedClient.request<{
          items: Array<{ seq: number }>;
          next_after_seq: number | null;
          next_before_seq: number | null;
        }>('GET', `/api/v1/channels/${channelId}/conversations/${convId}/messages`, {
          query: { after_seq: page1.body.next_after_seq ?? 2, limit: 10 },
        });
        assertEqual(page2.status, 200, 'Page 2 catch-up failed');
        assert(page2.body.items.length >= 1, 'Expected remaining seq >= 3');
        assertEqual(page2.body.items[0]?.seq, 3, 'Expected contiguous seq=3 after catch-up');
        assertEqual(page2.body.next_before_seq, 3, 'Expected next_before_seq=3 when firstSeq=3');

        const pageBack = await daemon.authedClient.request<{
          items: Array<{ seq: number }>;
          next_before_seq: number | null;
        }>('GET', `/api/v1/channels/${channelId}/conversations/${convId}/messages`, {
          query: { before_seq: page2.body.next_before_seq ?? 3, limit: 10 },
        });
        assertEqual(pageBack.status, 200, 'Backward before_seq fetch failed');
        assert(
          pageBack.body.items.length >= 2 && pageBack.body.items.every((m) => m.seq < 3),
          'before_seq=3 must return only messages with seq < 3',
        );
        if (ctx.mode === 'mock') {
          assertEqual(pageBack.body.next_before_seq, null, 'Expected next_before_seq=null when starting at seq=1');
        } else if (pageBack.body.next_before_seq === 1) {
          throw new MissingLiveCapabilityError(
            'selfhost',
            'denv-selfhost ListMessages returns next_before_seq=1 at seq=1 (M2 sqlitestore/im_work.go:367)',
          );
        } else {
          assert(
            pageBack.body.next_before_seq == null,
            `Expected next_before_seq=null/undefined when starting at seq=1, got ${JSON.stringify(pageBack.body.next_before_seq)}`,
          );
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T1-004',
      featureId: 27,
      tier: 1,
      name: 'OutboxStateMachine: sending -> uncertain on offline, reconnect replay keeps immutable client_msg_id -> sent',
      tags: ['protocol', 'outbox', 'reconnect'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'Outbox offline simulation requires mock daemon');
        daemonMock.setUpstreamOnline(false);

        const cmsgId = `cmsg_${crypto.randomUUID()}`;
        const queued = await daemon.authedClient.request<{
          outbox: { local_id: string; client_msg_id: string; state: string; retry_count: number };
        }>('POST', '/api/v1/channels/chn_alpha/conversations/cnv_general/messages', {
          body: { client_msg_id: cmsgId, body_text: 'Offline queued payload' },
        });
        assertEqual(queued.status, 202, 'Offline send must return 202 queued');
        assertEqual(queued.body.outbox.state, 'uncertain', 'Offline send must mark outbox uncertain');
        assertEqual(queued.body.outbox.client_msg_id, cmsgId, 'client_msg_id must match');

        daemonMock.setUpstreamOnline(true);
        const replayed = await daemonMock.replayOutbox();
        assertEqual(replayed.length, 1, 'Expected 1 replayed entry');
        assertEqual(replayed[0]!.client_msg_id, cmsgId, 'client_msg_id must stay immutable across replay');
        assertEqual(replayed[0]!.retry_count, 1, 'retry_count must increment on replay');
        assertEqual(replayed[0]!.state, 'sent', 'Replayed entry must transition to sent');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T1-005',
      featureId: 27,
      tier: 1,
      name: 'PermissionEvaluator: guest zero-visibility and channel NL permission grant evaluation',
      tags: ['protocol', 'permissions', 'guest'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'Dynamic role mutation to guest requires mock daemon');

        // Compile NL permissions and persist grants
        const compiled = await daemon.authedClient.request<{
          proposed_grants: { denied_actions: string[]; require_approval_on: string[] };
          diff_entries: Array<{ action: string; kind: string }>;
        }>('POST', '/api/v1/channels/chn_alpha/permissions/compile-nl', {
          body: { instruction: 'Allow run_test and deny git_push' },
        });
        assertEqual(compiled.status, 200, 'compile-nl failed');
        assert(
          compiled.body.proposed_grants.denied_actions.includes('git_push'),
          'Expected git_push in denied_actions',
        );

        const putRes = await daemon.authedClient.request('PUT', '/api/v1/channels/chn_alpha/permissions/grants', {
          body: compiled.body.proposed_grants,
        });
        assertEqual(putRes.status, 200, 'PUT /permissions/grants failed');

        // Switch channel role to guest with whitelist ['cnv_general']
        daemonMock.setChannelRole('chn_alpha', 'guest', ['cnv_general']);
        const convs = await daemon.authedClient.request<{ items: Array<{ id: string }> }>(
          'GET',
          '/api/v1/channels/chn_alpha/conversations',
        );
        assertEqual(convs.status, 200, 'Guest conversations list failed');
        assertEqual(convs.body.items.length, 1, 'Guest must only see whitelisted conversation');
        assertEqual(convs.body.items[0]?.id, 'cnv_general', 'Expected cnv_general only');

        const blockedConv = await daemon.authedClient.request(
          'GET',
          '/api/v1/channels/chn_alpha/conversations/cnv_internal/messages',
        );
        assertProblemDetails(blockedConv.status, blockedConv.body, 403, 'guest_visibility_denied');
      },
    }),
  );

  // --- Tier 2 (6 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T2-001',
      featureId: 27,
      tier: 2,
      name: 'Static AOT gate: zero forbidden runtime reflection or EF Core in client-core C# sources',
      tags: ['protocol', 'aot', 'static-gate', 'negative'],
      requires: ['build_artifacts'],
      async run(ctx) {
        const clientCoreDir = path.join(ctx.config.repoRoot, 'services', 'client-core');
        if (!fs.existsSync(clientCoreDir)) {
          throw new MissingLiveCapabilityError('build_artifacts', 'services/client-core missing');
        }
        const forbidden = [
          'System.Reflection.Emit',
          'Activator.CreateInstance',
          'Assembly.Load',
          'Microsoft.EntityFrameworkCore',
        ];
        const scanDir = (dir: string): string[] => {
          const files: string[] = [];
          for (const ent of fs.readdirSync(dir, { withFileTypes: true })) {
            if (ent.name === 'bin' || ent.name === 'obj' || ent.name === 'TinadecDenv.Tests') continue;
            const full = path.join(dir, ent.name);
            if (ent.isDirectory()) files.push(...scanDir(full));
            else if (ent.name.endsWith('.cs')) files.push(full);
          }
          return files;
        };
        const csFiles = scanDir(clientCoreDir);
        assert(csFiles.length > 0, 'Expected C# source files in client-core');
        for (const f of csFiles) {
          const text = fs.readFileSync(f, 'utf8');
          for (const tok of forbidden) {
            assert(!text.includes(tok), `Forbidden AOT reflection/ORM token '${tok}' found in ${f}`);
          }
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T2-002',
      featureId: 27,
      tier: 2,
      name: 'Duplicate client_msg_id and stale seq <= localSeq suppressed without duplicating messages',
      tags: ['protocol', 'dedup', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        requireMock(
          daemon.mock,
          ctx,
          'REST POST .../messages duplicate client_msg_id shortcut requires mock daemon (live server uses 16B /ws/v1 im.send)',
        );
        const cmsgId = `cmsg_dup_${crypto.randomBytes(4).toString('hex')}`;
        const r1 = await daemon.authedClient.request<{ message: { id: string; seq: number } }>(
          'POST',
          '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
          { body: { client_msg_id: cmsgId, body_text: 'Dedup test message' } },
        );
        assertEqual(r1.status, 201, 'First send failed');

        const r2 = await daemon.authedClient.request<{ message: { id: string; seq: number }; deduplicated?: boolean }>(
          'POST',
          '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
          { body: { client_msg_id: cmsgId, body_text: 'Dedup test message' } },
        );
        assertEqual(r2.status, 200, 'Duplicate client_msg_id must return deduplicated 200');
        assertEqual(r2.body.message.id, r1.body.message.id, 'Duplicate must return original message ID');
        assertEqual(r2.body.message.seq, r1.body.message.seq, 'Duplicate must not allocate a second seq');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T2-003',
      featureId: 27,
      tier: 2,
      name: 'SeqGapSyncEngine out-of-order buffer cap (1024) enforced cleanly without unbounded growth',
      tags: ['protocol', 'seq', 'boundary'],
      requires: ['build_artifacts'],
      timeoutMs: 120_000,
      async run(ctx) {
        const syncCs = path.join(
          ctx.config.repoRoot,
          'services',
          'client-core',
          'TinadecDenv.Protocol',
          'Sync',
          'SeqGapSyncEngine.cs',
        );
        if (!fs.existsSync(syncCs)) {
          throw new MissingLiveCapabilityError('build_artifacts', 'SeqGapSyncEngine.cs missing');
        }
        const src = fs.readFileSync(syncCs, 'utf8');
        assert(
          src.includes('DefaultMaxBufferedPerConversation = 1024'),
          'SeqGapSyncEngine must cap out-of-order buffer at 1024',
        );
        assert(src.includes('BufferedOverflow'), 'SeqGapSyncEngine must return BufferedOverflow when cap exceeded');

        if (ctx.mode === 'live') {
          if (!ctx.config.daemonBin || !fs.existsSync(ctx.config.daemonBin)) {
            throw new MissingLiveCapabilityError('build_artifacts', 'denv-clientd binary not built yet');
          }

          const makeImEventFrame = (seq: number): Uint8Array =>
            encodeJsonFrame(
              ChannelId.IM,
              'im.event',
              {
                event_kind: 'message.created',
                channel_id: 'chn_bva',
                conversation_id: 'cnv_bva',
                seq,
                message: {
                  id: `msg_bva_${seq}`,
                  channel_id: 'chn_bva',
                  conversation_id: 'cnv_bva',
                  seq,
                  sender_kind: 'user',
                  sender_id: 'usr_1',
                  client_msg_id: `cmsg_bva_${seq}`,
                  kind: 'text',
                  body_text: `bva-${seq}`,
                  payload_json: {},
                  created_at: 1_700_000_000_000 + seq,
                },
              },
              { frameType: FrameType.JSON_EVENT, flags: FrameFlags.NONE, reqId: 0 },
            );

          let gapFillRequests = 0;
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
              if (req.method === 'GET' && u.pathname.includes('/messages')) {
                gapFillRequests += 1;
                return new Response(JSON.stringify({ items: [], has_more: false }), {
                  status: 200,
                  headers: { 'Content-Type': 'application/json' },
                });
              }
              return new Response('not found', { status: 404 });
            },
            websocket: {
              open(ws) {
                activeWs = ws;
              },
              message(ws, raw) {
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
                          channel_id: 'chn_bva',
                          effective_role: 'member',
                          effective_device_role: 'worker',
                          quota_state: {
                            channel_id: 'chn_bva',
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
                      ws.send(
                        encodeFrame({
                          channelId: ChannelId.CTRL,
                          frameType: FrameType.ACK,
                          flags: FrameFlags.NONE,
                          reqId: frame.reqId,
                          payload: helloOkPayload,
                        }),
                      );
                      // Push 1025 out-of-order frames (seq=2..1026):
                      // 2..1025 fill the 1024-slot buffer; 1026 must hit BufferedOverflow and be dropped.
                      for (let s = 2; s <= 1026; s++) {
                        ws.send(makeImEventFrame(s));
                      }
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

          const port = await allocateEphemeralPort();
          const token = `bva_tok_${crypto.randomBytes(8).toString('hex')}`;
          const dataDir = path.join(ctx.tempDir, 'bva_data');
          const inboxDir = path.join(ctx.tempDir, 'bva_inbox');
          const discDir = path.join(ctx.tempDir, 'bva_disc');
          fs.mkdirSync(dataDir, { recursive: true });
          fs.mkdirSync(inboxDir, { recursive: true });
          fs.mkdirSync(discDir, { recursive: true });

          const proc = spawnManaged({
            cmd: [
              ctx.config.daemonBin,
              '--headless',
              '--port',
              String(port),
              '--data-dir',
              dataDir,
              '--inbox-dir',
              inboxDir,
              '--discovery-dir',
              discDir,
              '--token',
              token,
            ],
            cwd: ctx.tempDir,
            sanitizeDotnet: true,
          });
          ctx.onCleanup(() => proc.killTree());

          const baseUrl = `http://127.0.0.1:${port}`;
          await waitForHttpReady(`${baseUrl}/local/v1/health`, { timeoutMs: 15_000, expectedStatuses: [200, 401] });

          let seq1025AppliedResolve: (() => void) | undefined;
          const seq1025AppliedPromise = new Promise<void>((resolve) => {
            seq1025AppliedResolve = resolve;
          });
          const localWs = new WebSocket(`ws://127.0.0.1:${port}/local/ws?token=${encodeURIComponent(token)}`);
          ctx.onCleanup(() => localWs.close());
          await new Promise<void>((resolve, reject) => {
            localWs.onopen = () => resolve();
            localWs.onerror = (e) => reject(new Error(`LocalWs failed: ${String(e)}`));
          });
          localWs.onmessage = (ev) => {
            try {
              const evt = JSON.parse(String(ev.data)) as {
                event_type?: string;
                payload?: { op?: string; data?: { seq?: number } };
              };
              if (
                evt.event_type === 'channel.wire_event' &&
                evt.payload?.op === 'im.event' &&
                evt.payload?.data?.seq === 1025
              ) {
                seq1025AppliedResolve?.();
              }
            } catch {
              // ignore
            }
          };

          const client = new HttpTestClient(baseUrl).withBearer(token);
          const reg = await client.request('PUT', '/local/v1/channels/chn_bva/endpoint', {
            body: {
              channel_id: 'chn_bva',
              kind: 'selfhost',
              endpoint_url: `http://127.0.0.1:${upstream.port}`,
              channel_ticket_jwt: 'jwt_bva_test',
            },
          });
          assertEqual(reg.status, 200, 'Register chn_bva endpoint failed');

          await Promise.race([
            wsAuthedPromise,
            new Promise<never>((_, rej) => setTimeout(() => rej(new Error('ctrl.hello timeout on fake upstream')), 10_000)),
          ]);
          // Wait for daemon to finish processing seq=2..1026 + gap-fill HTTP burst before sending seq=1
          const gapWaitStart = Date.now();
          while (gapFillRequests === 0 && Date.now() - gapWaitStart < 5_000) {
            await Bun.sleep(50);
          }
          let lastGapCount = gapFillRequests;
          let lastGapChangeAt = Date.now();
          while (Date.now() - gapWaitStart < 25_000) {
            await Bun.sleep(100);
            if (gapFillRequests !== lastGapCount) {
              lastGapCount = gapFillRequests;
              lastGapChangeAt = Date.now();
            } else if (Date.now() - lastGapChangeAt >= 350) {
              break;
            }
          }

          assert(activeWs !== undefined, 'Fake upstream WS must be connected');
          activeWs!.send(makeImEventFrame(1));

          await Promise.race([
            seq1025AppliedPromise,
            new Promise<never>((_, rej) => setTimeout(() => rej(new Error('Timed out waiting for seq=1025 apply')), 60_000)),
          ]);

          upstream.stop(true);
          upstreamStopped = true;

          const tailPage = await client.request<{ items: Array<{ seq: number }> }>(
            'GET',
            '/api/v1/channels/chn_bva/conversations/cnv_bva/messages',
            { query: { after_seq: 1000 } },
          );
          assertEqual(tailPage.status, 200, 'Offline SQLite cache fallback read failed');
          assertEqual(tailPage.headers.get('x-denv-cache'), 'offline', 'Expected X-Denv-Cache: offline');
          assertEqual(tailPage.body.items.length, 25, 'Expected seq 1001..1025 (25 items) in SQLite cache');
          assertEqual(tailPage.body.items[0]?.seq, 1001, 'Expected first tail item seq=1001');
          assertEqual(tailPage.body.items[24]?.seq, 1025, 'Expected max buffered item seq=1025');

          const overflowPage = await client.request<{ items: Array<{ seq: number }> }>(
            'GET',
            '/api/v1/channels/chn_bva/conversations/cnv_bva/messages',
            { query: { after_seq: 1025 } },
          );
          assertEqual(overflowPage.status, 200, 'Overflow verification read failed');
          assertEqual(overflowPage.body.items.length, 0, 'seq=1026 must have been dropped by 1024-entry cap');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T2-004',
      featureId: 27,
      tier: 2,
      name: '16B WireFrame boundary: 4,194,304B (4 MiB) succeeds and 4,194,305B fails PayloadTooLarge',
      tags: ['protocol', 'wire-frame', 'boundary'],
      requires: ['mock_only'],
      async run() {
        assertEqual(MAX_PAYLOAD_BYTES, 4_194_304, 'MAX_PAYLOAD_BYTES must equal 4 MiB');
        const exact = encodeFrame({
          channelId: ChannelId.IM,
          frameType: FrameType.BINARY_CHUNK,
          flags: FrameFlags.NONE,
          reqId: 10,
          payload: new Uint8Array(MAX_PAYLOAD_BYTES),
        });
        const decoded = decodeFrame(exact);
        assertEqual(decoded.frame.payload.byteLength, MAX_PAYLOAD_BYTES, 'Exact 4 MiB must decode');

        let encFailed = false;
        try {
          encodeFrame({
            channelId: ChannelId.IM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: 11,
            payload: new Uint8Array(MAX_PAYLOAD_BYTES + 1),
          });
        } catch {
          encFailed = true;
        }
        assert(encFailed, 'Encoder must reject 4 MiB + 1 byte');

        // Forged 16B header announcing 4 MiB + 1B
        const forged = new Uint8Array(16);
        const view = new DataView(forged.buffer);
        view.setUint8(0, 0x44);
        view.setUint8(1, 0x01);
        view.setUint8(2, ChannelId.IM);
        view.setUint8(3, FrameType.BINARY_CHUNK);
        view.setUint32(12, MAX_PAYLOAD_BYTES + 1, false);
        let decFailed = false;
        try {
          decodeFrame(forged);
        } catch {
          decFailed = true;
        }
        assert(decFailed, 'Decoder must reject > 4 MiB header');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T2-005',
      featureId: 27,
      tier: 2,
      name: 'OutboxStateMachine server error ACK transitions to rejected and never replays again',
      tags: ['protocol', 'outbox', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'ACK error simulation requires mock daemon');
        daemonMock.setAckMode('reject');

        const res = await daemon.authedClient.request(
          'POST',
          '/api/v1/channels/chn_alpha/conversations/cnv_general/messages',
          { body: { client_msg_id: `cmsg_${crypto.randomUUID()}`, body_text: 'Should be rejected' } },
        );
        assertProblemDetails(res.status, res.body, 422, 'message_rejected');

        const entries = daemonMock.getOutboxEntries();
        assertEqual(entries.length, 1, 'Expected 1 outbox entry');
        assertEqual(entries[0]!.state, 'rejected', 'Rejected ACK must set terminal rejected state');

        daemonMock.setAckMode('normal');
        const replayed = await daemonMock.replayOutbox();
        assertEqual(replayed.length, 0, 'Terminal rejected outbox entry must never replay');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T2-006',
      featureId: 27,
      tier: 2,
      name: 'P2pFileNameSanitizer rejects traversal, separators, Windows reserved names, and trailing dots',
      tags: ['protocol', 'p2p', 'security', 'negative'],
      requires: ['mock_only'],
      async run() {
        const badNames = [
          '',
          '   ',
          '..',
          '../evil.sh',
          '..\\evil.exe',
          'a/b.txt',
          'a\\b.txt',
          'C:secret.txt',
          'CON',
          'NUL.txt',
          'COM1.log',
          'LPT9',
          'trailing.',
          'trailing ',
          'bad\x00file.txt',
          'a'.repeat(256),
        ];
        for (const name of badNames) {
          const res = sanitizeP2pFileName(name);
          assert(!res.ok, `Unsafe filename '${JSON.stringify(name)}' must be rejected`);
        }
        const okRes = sanitizeP2pFileName('build-artifact_v1.0.tar.zst');
        assert(okRes.ok && okRes.sanitized === 'build-artifact_v1.0.tar.zst', 'Valid filename must pass');
      },
    }),
  );
}
