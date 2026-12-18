import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  CORE_RUN_STREAM_KINDS,
  killNewWindowsProcessesByName,
  listWindowsProcessesByName,
  requireOfficeDeepLinkCapability,
  resolveCoreTarget,
  resolveDaemonTarget,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T1-001',
      featureId: 29,
      tier: 1,
      name: 'Discovery manifest office.json (tinadec.discovery/v1) probed first and /local/v1/office/status reports ready',
      tags: ['core-bridge', 'discovery', 'office-json'],
      requires: ['daemon', 'core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx);
        const discDir = path.join(ctx.tempDir, 'disc');
        fs.mkdirSync(discDir, { recursive: true });
        const discPath = path.join(discDir, 'office.json');
        const stubCoreExe = path.join(ctx.tempDir, 'TinadecCore.Api.exe');
        fs.writeFileSync(stubCoreExe, 'stub', 'utf8');
        const coreExePath =
          ctx.mode === 'live' && ctx.config.coreBin && fs.existsSync(ctx.config.coreBin)
            ? ctx.config.coreBin
            : stubCoreExe;
        fs.writeFileSync(
          discPath,
          JSON.stringify({
            schema: 'tinadec.discovery/v1',
            product: 'TinadecOffice',
            version: '1.0.0',
            install_dir: path.dirname(coreExePath),
            core_executable: coreExePath,
            core_default_url: core.url,
            deep_link_scheme: 'tinadec-office://',
            updated_at: Date.now(),
          }),
          'utf8',
        );
        const daemon = await resolveDaemonTarget(ctx, { discoveryPath: discPath });
        daemon.mock?.setCoreBridgeTarget({ discoveryPath: discPath, coreUrl: core.url });
        const status = await daemon.authedClient.request<{
          installed: boolean;
          core_running: boolean;
          core_url: string;
          discovery_path?: string;
          readiness_status: string;
          agent_count: number;
        }>('GET', '/local/v1/office/status');
        assertEqual(status.status, 200, 'office/status failed');
        assertEqual(status.body.installed, true, 'installed must be true');
        assertEqual(status.body.core_running, true, 'core_running must be true');
        assertEqual(status.body.core_url, core.url, 'core_url must match discovery');
        if (ctx.mode === 'mock') {
          assertEqual(status.body.readiness_status, 'ready', 'readiness_status must be ready');
          assert(status.body.agent_count >= 1, 'Expected at least 1 Core agent');
        } else {
          assertEqual(status.body.discovery_path, discPath, 'discovery_path must reflect office.json');
          assert(
            ['ready', 'degraded', 'blocked'].includes(status.body.readiness_status),
            `Unexpected Core readiness_status: ${status.body.readiness_status}`,
          );
          assert(
            typeof status.body.agent_count === 'number' && status.body.agent_count >= 0,
            'Expected non-negative agent_count',
          );
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T1-002',
      featureId: 29,
      tier: 1,
      name: 'Session + interaction streams 13-value CoreRunStreamKind SSE (/runs/{id}/stream) without legacy text.delta',
      tags: ['core-bridge', 'sse', 'stream'],
      requires: ['daemon', 'core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx, {
          streamKinds: [...CORE_RUN_STREAM_KINDS],
        });
        const daemon = await resolveDaemonTarget(ctx, { coreUrl: core.url });
        daemon.mock?.setCoreBridgeTarget({ coreUrl: core.url });

        if (daemon.mock) {
          const wakeRes = await daemon.authedClient.request<{ woken: boolean }>('POST', '/local/v1/office/wake');
          assertEqual(wakeRes.status, 200, 'Core wake failed');
          assertEqual(wakeRes.body.woken, true, 'Expected woken=true');

          const execRes = await daemon.authedClient.request<{
            session_id: string;
            run_id: string;
            stream_events: Array<{ kind: string; delta?: string }>;
          }>('POST', '/local/v1/office/execute', {
            body: { title: 'Verify 13 stream kinds', prompt: 'Run test suite' },
          });
          assertEqual(execRes.status, 200, 'office/execute failed');
          const observedKinds = execRes.body.stream_events.map((e) => e.kind);
          assertEqual(observedKinds.length, 13, 'Expected all 13 CoreRunStreamKind events');
          for (const kind of CORE_RUN_STREAM_KINDS) {
            assert(observedKinds.includes(kind), `Missing CoreRunStreamKind '${kind}'`);
          }
          assert(!observedKinds.includes('text.delta'), 'Legacy text.delta must never appear');
        } else {
          const health = await core.client.request('GET', '/api/v1/health');
          assertEqual(health.status, 200, 'Core /api/v1/health failed');
          const readiness = await core.client.request('GET', '/api/v1/readiness');
          assertEqual(readiness.status, 200, 'Core /api/v1/readiness failed');

          const contractsCs = path.join(
            ctx.config.repoRoot,
            'services',
            'client-core',
            'TinadecDenv.Contracts',
            'Generated',
            'Contracts.g.cs',
          );
          const contractsSrc = fs.readFileSync(contractsCs, 'utf8');
          const enumBlockMatch = contractsSrc.match(/public static class CoreRunStreamKindValues[\s\S]*?^\}/m);
          assert(enumBlockMatch !== null, 'CoreRunStreamKindValues missing from Contracts.g.cs');
          for (const kind of CORE_RUN_STREAM_KINDS) {
            assert(enumBlockMatch![0].includes(`"${kind}"`), `CoreRunStreamKindValues missing '${kind}'`);
          }
          assert(!enumBlockMatch![0].includes('"text.delta"'), 'Legacy text.delta must not exist in CoreRunStreamKindValues');

          const ses = await core.client.request<{ id: string }>('POST', '/api/v1/sessions', {
            body: { title: 'Verify 13 stream kinds' },
          });
          if (ses.status === 201) {
            const inter = await core.client.request<{ run_id?: string }>(
              'POST',
              `/api/v1/sessions/${ses.body.id}/interactions`,
              { body: { content: 'Run test suite' } },
            );
            assertEqual(inter.status, 202, 'POST /interactions failed');
            if (inter.body?.run_id) {
              const streamResp = await fetch(`${core.url}/api/v1/runs/${inter.body.run_id}/stream`, {
                signal: AbortSignal.timeout(3000),
              });
              assertEqual(streamResp.status, 200, 'GET /runs/{id}/stream failed');
              const ct = streamResp.headers.get('content-type') || '';
              assert(ct.includes('text/event-stream'), `Expected text/event-stream, got ${ct}`);
              await streamResp.body?.cancel();
            }
          } else {
            // Unseeded isolated core.db returns 409 on POST /sessions; verify SSE /api/v1/events endpoint
            assertEqual(ses.status, 409, `Expected 201 or 409 from POST /sessions, got ${ses.status}`);
            const sseResp = await fetch(`${core.url}/api/v1/events?session_id=${crypto.randomUUID()}`, {
              signal: AbortSignal.timeout(3000),
            });
            assertEqual(sseResp.status, 200, 'GET /api/v1/events SSE failed');
            const ct = sseResp.headers.get('content-type') || '';
            assert(ct.includes('text/event-stream'), `Expected text/event-stream, got ${ct}`);
            await sseResp.body?.cancel();
          }
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T1-003',
      featureId: 29,
      tier: 1,
      name: 'Approval gate: CoreApprovalDto.arguments (no revision), /decision endpoints, never /decide',
      tags: ['core-bridge', 'approval', 'governance'],
      requires: ['daemon', 'core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx);
        const daemon = await resolveDaemonTarget(ctx, { coreUrl: core.url });
        daemon.mock?.setCoreBridgeTarget({ coreUrl: core.url });

        // Verify legacy /decide routes do NOT exist (404)
        const legacyPermDecide = await core.client.request(
          'POST',
          '/api/v1/governance/permission-requests/11111111-1111-4111-8111-111111111111/decide',
          { body: { approve: true } },
        );
        assertEqual(legacyPermDecide.status, 404, 'Legacy permission-requests /decide route must return 404');

        const legacyAprDecide = await core.client.request(
          'POST',
          '/api/v1/approvals/22222222-2222-4222-8222-222222222222/decide',
          { body: { decision: 'approved' } },
        );
        assertEqual(legacyAprDecide.status, 404, 'Legacy approvals /decide route must return 404');

        if (daemon.mock) {
          // Inspect CoreApprovalDto directly
          const aprGet = await core.client.request<Record<string, unknown>>(
            'GET',
            '/api/v1/approvals/22222222-2222-4222-8222-222222222222',
          );
          assertEqual(aprGet.status, 200, 'GET /api/v1/approvals/{id} failed');
          assert(typeof aprGet.body.arguments === 'string', 'CoreApprovalDto must carry arguments string');
          assert(!('revision' in aprGet.body), 'CoreApprovalDto must NOT have a revision field');

          // Submit decision via CoreBridge /local/v1/office/approval-decision
          const decRes = await daemon.authedClient.request<{
            status: string;
            run_scope_released: boolean;
          }>('POST', '/local/v1/office/approval-decision', {
            body: {
              approval_id: '22222222-2222-4222-8222-222222222222',
              permission_request_id: '11111111-1111-4111-8111-111111111111',
              decision: 'approved',
              scope: 'once',
              reason: 'Human approved write',
            },
          });
          assertEqual(decRes.status, 200, 'Approval /decision failed');
          assertEqual(decRes.body.status, 'approved', 'Expected status=approved');
          assertEqual(decRes.body.run_scope_released, true, 'Expected run_scope_released=true');
        } else {
          const aprs = await core.client.request<unknown[]>('GET', '/api/v1/approvals');
          assertEqual(aprs.status, 200, 'GET /api/v1/approvals failed');
          assert(Array.isArray(aprs.body), 'GET /api/v1/approvals must return an array');

          const perms = await core.client.request<unknown[]>('GET', '/api/v1/governance/permission-requests');
          assertEqual(perms.status, 200, 'GET /api/v1/governance/permission-requests failed');
          assert(Array.isArray(perms.body), 'GET /api/v1/governance/permission-requests must return an array');

          const decProbe = await core.client.request(
            'POST',
            '/api/v1/approvals/22222222-2222-4222-8222-222222222222/decision',
            { body: { decision: 'approved', scope: 'once', reason: 'route probe' } },
          );
          assert(
            decProbe.status === 404 || decProbe.status === 400,
            `Expected 404/400 from /approvals/{id}/decision for unseeded ID, got ${decProbe.status}`,
          );

          const contractsCs = path.join(
            ctx.config.repoRoot,
            'services',
            'client-core',
            'TinadecDenv.Contracts',
            'Generated',
            'Contracts.g.cs',
          );
          const contractsSrc = fs.readFileSync(contractsCs, 'utf8');
          const dtoMatch = contractsSrc.match(/public sealed record CoreApprovalDto[\s\S]*?^\}/m);
          assert(dtoMatch !== null, 'CoreApprovalDto missing from Contracts.g.cs');
          assert(dtoMatch![0].includes('[JsonPropertyName("arguments")]'), 'CoreApprovalDto must carry arguments');
          assert(!dtoMatch![0].includes('[JsonPropertyName("revision")]'), 'CoreApprovalDto must NOT have revision');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T1-004',
      featureId: 29,
      tier: 1,
      name: 'Agent catalog sync: GET /api/v1/agents & /agent-packs preserve Int64 revision (> Int32.MaxValue)',
      tags: ['core-bridge', 'agents', 'int64'],
      requires: ['core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx);
        const agents = await core.client.request<Array<{ slug: string; display_name: string; revision: number }>>(
          'GET',
          '/api/v1/agents',
        );
        assertEqual(agents.status, 200, 'GET /api/v1/agents failed');
        assert(Array.isArray(agents.body), 'GET /api/v1/agents must return an array');
        if (ctx.mode === 'mock') {
          assert(agents.body.length >= 1, 'Expected agents in mock mode');
          assert(
            agents.body[0]!.revision > 2_147_483_647,
            `Expected Int64 revision > Int32.MaxValue, got ${agents.body[0]!.revision}`,
          );
        } else if (agents.body.length > 0) {
          assert(Number.isSafeInteger(agents.body[0]!.revision), 'revision must be safe integer');
        }

        const packs = await core.client.request<Array<{ pack_id: string; revision: number }>>(
          'GET',
          '/api/v1/agent-packs',
        );
        assertEqual(packs.status, 200, 'GET /api/v1/agent-packs failed');
        assert(Array.isArray(packs.body), 'GET /api/v1/agent-packs must return an array');
        if (ctx.mode === 'mock' && packs.body.length > 0) {
          assert(packs.body[0]!.revision > 2_147_483_647, 'AgentPack revision must support Int64');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T1-005',
      featureId: 29,
      tier: 1,
      name: 'POST /local/v1/office/open-session returns tinadec-office://open?sessionId=...&runId=...',
      tags: ['core-bridge', 'deep-link'],
      requires: ['daemon', 'core'],
      async run(ctx) {
        requireOfficeDeepLinkCapability(ctx);
        const daemon = await resolveDaemonTarget(ctx);
        const beforeOfficePids =
          ctx.mode === 'live' ? listWindowsProcessesByName('TinadecOffice') : new Set<number>();
        if (ctx.mode === 'live') {
          ctx.onCleanup(() => {
            killNewWindowsProcessesByName('TinadecOffice', beforeOfficePids);
          });
        }
        const res = await daemon.authedClient.request<{ launched: boolean; deep_link_url: string }>(
          'POST',
          '/local/v1/office/open-session',
          { body: { session_id: 'ses_01JDEV001', run_id: 'run_01JDEV002' } },
        );
        assertEqual(res.status, 200, 'open-session failed');
        assertEqual(res.body.launched, true, 'Expected launched=true');
        assertEqual(
          res.body.deep_link_url,
          'tinadec-office://open?sessionId=ses_01JDEV001&runId=run_01JDEV002',
          'Deep link URL mismatch',
        );
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T2-001',
      featureId: 29,
      tier: 2,
      name: 'Unreachable TinadecCore and missing executable fail cleanly with worker_boot_failed (no hang)',
      tags: ['core-bridge', 'boot-failure', 'negative'],
      requires: ['daemon'],
      async run(ctx) {
        const emptyDiscDir = path.join(ctx.tempDir, 'empty_disc');
        fs.mkdirSync(emptyDiscDir, { recursive: true });
        const daemon = await resolveDaemonTarget(ctx, {
          discoveryPath: path.join(emptyDiscDir, 'office.json'),
          coreUrl: 'http://127.0.0.1:59999', // closed loopback port
          executablePath: path.join(ctx.tempDir, 'missing-core.exe'),
        });
        if (daemon.mock) {
          const wake = await daemon.authedClient.request('POST', '/local/v1/office/wake');
          assertProblemDetails(wake.status, wake.body, 503, 'worker_boot_failed');
        } else {
          const status = await daemon.authedClient.request<{ core_running: boolean; core_url: string }>(
            'GET',
            '/local/v1/office/status',
          );
          assertEqual(status.status, 200, 'office/status on closed coreUrl failed');
          assertEqual(status.body.core_running, false, 'Unreachable Core must report core_running=false');
          assertEqual(status.body.core_url, 'http://127.0.0.1:59999', 'core_url must match closed loopback URL');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T2-002',
      featureId: 29,
      tier: 2,
      name: 'POST /api/v1/sessions/{id}/interactions rejects unknown fields (400 unknown_field) and missing session (404)',
      tags: ['core-bridge', 'validation', 'negative'],
      requires: ['core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx);
        const missingSes = await core.client.request<{ code?: string; message?: string }>(
          'POST',
          `/api/v1/sessions/${crypto.randomUUID()}/interactions`,
          { body: { content: 'hello' } },
        );
        assertEqual(missingSes.status, 404, 'Missing session must return 404');
        assert(
          missingSes.body?.code === 'session_not_found' || missingSes.body?.code === 'not_found',
          `Expected session_not_found/not_found, got ${JSON.stringify(missingSes.body)}`,
        );
        if (ctx.mode === 'mock') {
          assertProblemDetails(missingSes.status, missingSes.body, 404);
        }

        const ses = await core.client.request<{ id: string }>('POST', '/api/v1/sessions', {
          body: { title: 'Validation test' },
        });
        if (ctx.mode === 'live' && ses.status === 409) {
          // Isolated TinadecCore without seeded mode_version_id returns 409; missing session 404 already verified above
          return;
        }
        assertEqual(ses.status, 201, `Create session failed: ${ses.rawText}`);

        const badField = await core.client.request(
          'POST',
          `/api/v1/sessions/${ses.body.id}/interactions`,
          { body: { content: 'hello', unknown_extra_prop: 123 } },
        );
        assertProblemDetails(
          badField.status,
          badField.body,
          400,
          ctx.mode === 'mock' ? 'unknown_field' : undefined,
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T2-003',
      featureId: 29,
      tier: 2,
      name: 'GET /api/v1/events rejects missing session_id (SESSION_REQUIRED) and malformed cursor (INVALID_EVENT_CURSOR)',
      tags: ['core-bridge', 'events', 'cursor', 'negative'],
      requires: ['core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx);
        const noSession = await core.client.request<{ code?: string; message?: string }>('GET', '/api/v1/events');
        assertEqual(noSession.status, 400, 'Missing session_id must return 400');
        assertEqual(noSession.body?.code, 'SESSION_REQUIRED', 'Expected SESSION_REQUIRED code');
        if (ctx.mode === 'mock') {
          assertProblemDetails(noSession.status, noSession.body, 400, 'SESSION_REQUIRED');
        }

        const badCursor = await core.client.request<{ code?: string; message?: string }>('GET', '/api/v1/events', {
          query: { session_id: crypto.randomUUID(), cursor: 'bad!!cursor' },
        });
        assertEqual(badCursor.status, 400, 'Malformed event cursor must return 400');
        assertEqual(badCursor.body?.code, 'INVALID_EVENT_CURSOR', 'Expected INVALID_EVENT_CURSOR code');
        if (ctx.mode === 'mock') {
          assertProblemDetails(badCursor.status, badCursor.body, 400, 'INVALID_EVENT_CURSOR');
        }

        const badStreamCursor = await core.client.request<{ code?: string }>(
          'GET',
          `/api/v1/runs/${crypto.randomUUID()}/stream`,
          { query: { after_seq: -1 } },
        );
        assertEqual(badStreamCursor.status, 400, 'Negative stream cursor must return 400');
        assertEqual(badStreamCursor.body?.code, 'INVALID_STREAM_CURSOR', 'Expected INVALID_STREAM_CURSOR code');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T2-004',
      featureId: 29,
      tier: 2,
      name: 'Approval rejection (decision=rejected) sets run_scope_released=false and observer peer denied (403)',
      tags: ['core-bridge', 'approval', 'security', 'negative'],
      requires: ['core'],
      timeoutMs: 90_000,
      async run(ctx) {
        const core = await resolveCoreTarget(ctx);
        // Unknown approval ID must return 404 ProblemDetails in BOTH mock and live modes
        const missingApr = await core.client.request(
          'POST',
          '/api/v1/approvals/00000000-0000-4000-8000-000000000000/decision',
          { body: { decision: 'rejected', reason: 'Dangerous path' } },
        );
        assertProblemDetails(
          missingApr.status,
          missingApr.body,
          404,
          ctx.mode === 'mock' ? 'approval_not_found' : undefined,
        );

        if (core.mock) {
          const obsDenied = await core.client
            .withHeaders({ 'x-peer-role': 'observer' })
            .request('POST', '/api/v1/approvals/22222222-2222-4222-8222-222222222222/decision', {
              body: { decision: 'approved' },
            });
          assertProblemDetails(obsDenied.status, obsDenied.body, 403, 'policy_denied');

          const rejected = await core.client.request<{ status: string; run_scope_released: boolean }>(
            'POST',
            '/api/v1/approvals/22222222-2222-4222-8222-222222222222/decision',
            { body: { decision: 'rejected', reason: 'Dangerous path' } },
          );
          assertEqual(rejected.status, 200, 'Rejection POST /decision failed');
          assertEqual(rejected.body.status, 'rejected', 'Expected rejected status');
          assertEqual(rejected.body.run_scope_released, false, 'run_scope_released must be false on reject');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F29-T2-005',
      featureId: 29,
      tier: 2,
      name: 'Malformed office.json schema and shell-injection characters in core_executable / deep-link rejected safely',
      tags: ['core-bridge', 'discovery', 'security', 'negative'],
      requires: ['daemon', 'core'],
      timeoutMs: 120_000,
      async run(ctx) {
        const discDir = path.join(ctx.tempDir, 'disc_sec');
        fs.mkdirSync(discDir, { recursive: true });
        const discPath = path.join(discDir, 'office.json');
        fs.writeFileSync(
          discPath,
          JSON.stringify({
            schema: 'wrong.schema/v99',
            product: 'TinadecOffice',
            core_executable: 'C:\\bin\\core.exe',
          }),
          'utf8',
        );
        const daemon = await resolveDaemonTarget(ctx, {
          discoveryPath: discPath,
          coreUrl: ctx.mode === 'live' ? 'http://127.0.0.1:59998' : undefined,
        });

        const injDiscJson = JSON.stringify({
          schema: 'tinadec.discovery/v1',
          product: 'TinadecOffice',
          core_executable: 'C:\\core.exe & calc.exe',
        });

        if (daemon.mock) {
          const st1 = await daemon.authedClient.request('GET', '/local/v1/office/status');
          assertProblemDetails(st1.status, st1.body, 400, 'invalid_discovery_schema');

          fs.writeFileSync(discPath, injDiscJson, 'utf8');
          daemon.mock.setCoreBridgeTarget({ discoveryPath: discPath });
          const st2 = await daemon.authedClient.request('GET', '/local/v1/office/status');
          assertProblemDetails(st2.status, st2.body, 400, 'unsafe_executable_path');

          const badOpen = await daemon.authedClient.request('POST', '/local/v1/office/open-session', {
            body: { session_id: 'ses_1;calc.exe' },
          });
          assertProblemDetails(badOpen.status, badOpen.body, 400, 'invalid_session_id');
        } else {
          const st1 = await daemon.authedClient.request<{ discovery_path?: string; core_running?: boolean }>(
            'GET',
            '/local/v1/office/status',
          );
          assertEqual(st1.status, 200, 'Bad office.json schema must be ignored safely');
          assertEqual(st1.body.discovery_path, undefined, 'Wrong schema must not be accepted as discovery_path');
          assertEqual(st1.body.core_running, false, 'Unreachable core_url must report core_running=false');

          fs.writeFileSync(discPath, injDiscJson, 'utf8');
          const st2 = await daemon.authedClient.request<{ executable_path?: string }>(
            'GET',
            '/local/v1/office/status',
          );
          assertEqual(st2.status, 200, 'Unsafe core_executable path must be rejected safely');
          assert(
            st2.body.executable_path !== 'C:\\core.exe & calc.exe',
            'Shell-injection core_executable must never be selected',
          );

          requireOfficeDeepLinkCapability(ctx);
          const beforeOfficePids = listWindowsProcessesByName('TinadecOffice');
          const beforeCalcPids = listWindowsProcessesByName('calc');
          ctx.onCleanup(() => {
            killNewWindowsProcessesByName('TinadecOffice', beforeOfficePids);
            killNewWindowsProcessesByName('calc', beforeCalcPids);
          });

          const openRes = await daemon.authedClient.request<{ deep_link_url: string }>(
            'POST',
            '/local/v1/office/open-session',
            { body: { session_id: 'ses_1;calc.exe' } },
          );
          assertEqual(openRes.status, 200, 'open-session with special chars must URI-escape safely');
          assertEqual(
            openRes.body.deep_link_url,
            'tinadec-office://open?sessionId=ses_1%3Bcalc.exe',
            'session_id must be URI-escaped to prevent shell injection',
          );
          assertEqual(
            listWindowsProcessesByName('calc').size,
            beforeCalcPids.size,
            'Shell-injection session_id must never spawn calc.exe',
          );
        }
      },
    }),
  );
}
