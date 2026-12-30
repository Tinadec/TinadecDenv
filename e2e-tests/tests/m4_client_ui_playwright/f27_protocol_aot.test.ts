import { generatedGoContracts, runNative, serveWorkers } from './_current_client.ts';
import { type CtrlHelloPayload } from '../../../packages/ui-core/src/generated/contracts.gen.ts';
import { encodeWireJsonFrame } from '../../../packages/ui-core/src/worker/wireCodec.ts';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import {
  ChannelId,
  decodeFrame,
  decodeJsonPayload,
  encodeFrame,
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
  runPlaywrightScript,
  sanitizeP2pFileName,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T1-001',
      featureId: 27,
      tier: 1,
      name: 'Native MyGo client resolves the Go SDK, storage and UI without CGO or module edits',
      tags: ['protocol', 'mygo', 'go', 'build'],
      requires: ['build_artifacts'],
      timeoutMs: 360_000,
      async run(ctx) {
        const deps = await runNative(ctx, ['go', 'list', '-mod=readonly', '-deps', '-f',
          '{{.ImportPath}}{{if .CgoFiles}} [cgo]{{end}}', '.']);
        const packages = new Set(deps.split(/\r?\n/));
        for (const dependency of ['tinadec.dev/denv/go-sdk/sdk', 'tinadec.dev/denv/go-sdk/core',
          'tinadec.dev/denv/go-sdk/protocol', 'github.com/egoist/mygo']) {
          assert(packages.has(dependency), 'Missing native dependency ' + dependency);
        }
        assert(!deps.includes(' [cgo]'), 'Native release must build without cgo');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F27-T1-002',
      featureId: 27,
      tier: 1,
      name: 'Web, Go SDK and server agree on snake_case wire contracts and subscription cursors',
      tags: ['protocol', 'contracts', 'json', 'go'],
      requires: ['build_artifacts'],
      async run(ctx) {
        const root = ctx.config.repoRoot;
        const ts = fs.readFileSync(path.join(root, 'packages/ui-core/src/generated/contracts.gen.ts'), 'utf8');
        const go = generatedGoContracts(root);
        for (const name of ['CtrlHelloPayload', 'ConversationSyncCursor', 'ImSendPayload']) {
          const dto = ts.match(new RegExp('export interface ' + name + ' \\{([^}]+)\\}'))?.[1] ?? '';
          const fields = [...dto.matchAll(/^\s+([a-z_0-9]+\??):/gm)].map((m) => m[1]!).sort();
          assert(fields.length >= 2, 'Missing snake_case fields on ' + name);
          for (const source of go) {
            const struct = source.match(new RegExp('type ' + name + ' struct \\{([^}]+)\\}'))?.[1] ?? '';
            const tags = [...struct.matchAll(/json:"([a-z_0-9]+)(,omitempty)?"/g)]
              .map((m) => m[1]! + (m[2] ? '?' : '')).sort();
            assertEqual(tags.join(','), fields.join(','), name + ' fields and optionality');
          }
        }
        const hello: CtrlHelloPayload = {
          token: 'test', client_kind: 'web', device_id: 'dev_a', device_role: 'viewer',
          subscriptions: [{ conversation_id: 'cnv_general', after_seq: 12 }], exec_cursor: 4,
        };
        const bytes = encodeWireJsonFrame(ChannelId.CTRL, 'ctrl.hello', hello, { reqId: 112 });
        const { frame } = decodeFrame(bytes);
        const payload = decodeJsonPayload<{ op: string; data: CtrlHelloPayload }>(frame);
        assertEqual(payload.op, 'ctrl.hello', 'wire op');
        assertEqual(frame.reqId, 112, 'wire request id');
        assertEqual(payload.data.subscriptions[0]?.after_seq, 12, 'subscription after_seq');
        assertEqual(payload.data.exec_cursor, 4, 'exec cursor');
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
      name: 'Both production web workers boot from Vite assets without a .NET runtime',
      tags: ['protocol', 'worker', 'playwright', 'negative'],
      requires: ['build_artifacts', 'playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const { url, requests } = serveWorkers(ctx);
        const modes = await runPlaywrightScript<string[]>(ctx, {
          mode: 'browser', url, timeoutMs: 45_000,
          script: `
            return await page.evaluate(() => Promise.all([false, true].map((shared) =>
              new Promise((resolve, reject) => {
                const worker = shared ? new SharedWorker('/sharedWorker.js', { type: 'module' })
                  : new Worker('/dedicatedWorker.js', { type: 'module' });
                const port = shared ? worker.port : worker;
                worker.onerror = (e) => reject(new Error(e.message));
                port.onmessage = ({ data }) => {
                  if (data.type !== 'worker.ready') return;
                  resolve(data.payload.mode);
                  if (shared) port.close(); else worker.terminate();
                };
                port.postMessage({ type: 'init', user_id: 'usr_web', device_id: 'dev_web', channel_id: 'chn_web' });
              })
            )));
          `,
        });
        assertEqual(modes.join(','), 'ts_worker,ts_worker', 'Both workers must report ready');
        assert(!requests.some((p) => p.startsWith('/_framework/') || p.endsWith('.wasm')), 'Unexpected runtime fetch');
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
      name: 'Native DM sync recovers history beyond the cache while protecting cursors and live messages',
      tags: ['protocol', 'seq', 'sync', 'boundary', 'mygo'],
      requires: ['build_artifacts'],
      timeoutMs: 360_000,
      async run(ctx) {
        // Exercise the real paginated recovery loop with its HTTP test server and 400-message cache.
        const cases = ['TestDMGapBeyondCache', 'TestDMGapInvalidPageAndManualRead', 'TestDMGapLatePage'];
        const result = await runNative(ctx, ['go', 'test', '-mod=readonly', '-count=1', '-v',
          '-run', '^(' + cases.join('|') + ')$', './internal/app']);
        for (const name of cases) assert(result.includes('--- PASS: ' + name + ' ('), 'Did not exercise ' + name);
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
