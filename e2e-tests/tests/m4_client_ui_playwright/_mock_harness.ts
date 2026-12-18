import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import {
  generateEd25519KeyPair,
  sha256Hex,
  signJwtEdDsa,
} from '../../src/helpers/ed25519.ts';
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
  encodeFrame,
  encodeJsonFrame,
  FrameFlags,
  FrameType,
  HEADER_LEN,
  MAX_PAYLOAD_BYTES,
} from '../../src/helpers/ws_frame.ts';
import { MissingLiveCapabilityError, type TestContext } from '../../src/types.ts';

export const P2P_CHUNK_SIZE_BYTES = 262_144; // 256 KiB

export const CORE_RUN_STREAM_KINDS = [
  'started',
  'delta',
  'answer.started',
  'answer.delta',
  'answer.failed',
  'ack',
  'queued',
  'assigned',
  'steering',
  'context_conflict',
  'control',
  'done',
  'error',
] as const;

export type CoreRunStreamKindValue = (typeof CORE_RUN_STREAM_KINDS)[number];

const WINDOWS_RESERVED_NAMES = new Set([
  'CON',
  'PRN',
  'AUX',
  'NUL',
  'COM1',
  'COM2',
  'COM3',
  'COM4',
  'COM5',
  'COM6',
  'COM7',
  'COM8',
  'COM9',
  'LPT1',
  'LPT2',
  'LPT3',
  'LPT4',
  'LPT5',
  'LPT6',
  'LPT7',
  'LPT8',
  'LPT9',
]);

export function assert(condition: unknown, message: string): asserts condition {
  if (!condition) {
    throw new Error(`Assertion failed: ${message}`);
  }
}

export function assertEqual<T>(actual: T, expected: T, message: string): void {
  if (actual !== expected) {
    throw new Error(`${message}: expected ${JSON.stringify(expected)}, got ${JSON.stringify(actual)}`);
  }
}

export function requireMock<T>(value: T | undefined, ctx: TestContext, detail: string): T {
  if (!value) {
    if (ctx.mode === 'live') {
      throw new MissingLiveCapabilityError('mock_only', detail);
    }
    throw new Error(`Mock handle unavailable in mock mode: ${detail}`);
  }
  return value;
}

export function hasWindowsProtocolHandler(scheme: string): boolean {
  if (process.platform !== 'win32') {
    return true;
  }
  const cleanScheme = scheme.replace(/:\/\/$/, '').replace(/:$/, '');
  const keys = [
    `HKCU\\Software\\Classes\\${cleanScheme}\\shell\\open\\command`,
    `HKCR\\${cleanScheme}\\shell\\open\\command`,
  ];
  for (const key of keys) {
    const res = Bun.spawnSync(['reg', 'query', key, '/ve'], {
      stdout: 'ignore',
      stderr: 'ignore',
    });
    if (res.exitCode === 0) {
      return true;
    }
  }
  return false;
}

export function resolveInstalledOfficeExecutable(): string | null {
  if (process.platform !== 'win32') {
    return null;
  }
  const candidates: string[] = ['C:\\Program Files\\TinadecOffice\\TinadecOffice.exe'];
  if (process.env.LOCALAPPDATA) {
    candidates.push(path.join(process.env.LOCALAPPDATA, 'Programs', 'TinadecOffice', 'TinadecOffice.exe'));
  }
  for (const candidate of candidates) {
    if (fs.existsSync(candidate)) {
      return candidate;
    }
  }
  return null;
}

export function listWindowsProcessesByName(processName: string): Set<number> {
  if (process.platform !== 'win32') {
    return new Set();
  }
  const cleanName = processName.replace(/\.exe$/i, '');
  const res = Bun.spawnSync(
    [
      'powershell',
      '-NoProfile',
      '-Command',
      `Get-Process -Name '${cleanName}' -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Id`,
    ],
    { stdout: 'pipe', stderr: 'ignore' },
  );
  if (res.exitCode !== 0) {
    return new Set();
  }
  const text = new TextDecoder().decode(res.stdout).trim();
  const pids = new Set<number>();
  for (const line of text.split(/\r?\n/)) {
    const pid = Number.parseInt(line.trim(), 10);
    if (Number.isInteger(pid) && pid > 0) {
      pids.add(pid);
    }
  }
  return pids;
}

export function killNewWindowsProcessesByName(processName: string, beforePids: Set<number>): void {
  if (process.platform !== 'win32') {
    return;
  }
  for (let pass = 0; pass < 2; pass++) {
    const afterPids = listWindowsProcessesByName(processName);
    let killedAny = false;
    for (const pid of afterPids) {
      if (!beforePids.has(pid)) {
        Bun.spawnSync(['taskkill', '/PID', String(pid), '/T', '/F'], {
          stdout: 'ignore',
          stderr: 'ignore',
        });
        killedAny = true;
      }
    }
    if (!killedAny) {
      break;
    }
  }
}

export function requireOfficeDeepLinkCapability(ctx: TestContext): void {
  if (ctx.mode !== 'live') {
    return;
  }
  if (!hasWindowsProtocolHandler('tinadec-office') && resolveInstalledOfficeExecutable() === null) {
    throw new MissingLiveCapabilityError(
      'core',
      "Windows URL protocol 'tinadec-office://' is not registered in HKCU/HKCR and TinadecOffice.exe was not found in standard install paths; live POST /local/v1/office/open-session cannot confirm launched=true",
    );
  }
}

export function sanitizeP2pFileName(fileName: string): { ok: true; sanitized: string } | { ok: false; error: string } {
  if (!fileName || fileName.trim().length === 0) {
    return { ok: false, error: 'Filename cannot be empty or whitespace.' };
  }
  if (fileName.length > 255) {
    return { ok: false, error: 'Filename exceeds 255 characters.' };
  }
  for (let i = 0; i < fileName.length; i++) {
    const code = fileName.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return { ok: false, error: 'Filename contains forbidden control characters.' };
    }
  }
  if (/[<>:"/\\|?*]/.test(fileName)) {
    return { ok: false, error: 'Filename contains path separators or forbidden characters.' };
  }
  if (fileName === '.' || fileName === '..' || fileName.includes('..')) {
    return { ok: false, error: 'Filename contains path traversal sequence.' };
  }
  const trimmed = fileName.replace(/[ .]+$/, '');
  if (trimmed.length === 0 || trimmed !== fileName) {
    return { ok: false, error: 'Filename cannot end with spaces or dots.' };
  }
  const dotIdx = trimmed.indexOf('.');
  const stem = dotIdx >= 0 ? trimmed.slice(0, dotIdx) : trimmed;
  if (
    WINDOWS_RESERVED_NAMES.has(trimmed.toUpperCase()) ||
    WINDOWS_RESERVED_NAMES.has(stem.toUpperCase())
  ) {
    return { ok: false, error: `Filename '${fileName}' uses a reserved OS device name.` };
  }
  return { ok: true, sanitized: trimmed };
}

function problemJson(status: number, code: string, message: string, details?: Record<string, unknown>): Response {
  return new Response(
    JSON.stringify({
      status,
      code,
      message,
      ...(details ? { details } : {}),
      request_id: `req_${crypto.randomBytes(6).toString('hex')}`,
    }),
    {
      status,
      headers: { 'Content-Type': 'application/problem+json; charset=utf-8' },
    },
  );
}

function jsonResp(status: number, data: unknown): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json; charset=utf-8' },
  });
}

async function readJsonBody(req: Request): Promise<Record<string, unknown> | null> {
  try {
    const text = await req.text();
    if (!text) return {};
    const parsed = JSON.parse(text);
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>;
    }
    return null;
  } catch {
    return null;
  }
}

// ============================================================================
// MockCoreBridgeServer (Finalized contracts/rest/core_bridge.ts)
// ============================================================================

export interface MockCoreBridgeServer {
  url: string;
  client: HttpTestClient;
  setReadinessStatus(status: 'ready' | 'degraded' | 'blocked'): void;
  setStreamKinds(kinds: CoreRunStreamKindValue[]): void;
  getRecordedDecisions(): Array<{ kind: 'permission' | 'approval'; id: string; body: Record<string, unknown> }>;
  stop(): Promise<void>;
}

export async function startMockCoreBridgeServer(
  ctx: TestContext,
  opts: {
    readinessStatus?: 'ready' | 'degraded' | 'blocked';
    streamKinds?: CoreRunStreamKindValue[];
    strictUnknownIds?: boolean;
  } = {},
): Promise<MockCoreBridgeServer> {
  const strictUnknownIds = opts.strictUnknownIds ?? true;
  let readinessStatus: 'ready' | 'degraded' | 'blocked' = opts.readinessStatus ?? 'ready';
  let streamKinds: CoreRunStreamKindValue[] = opts.streamKinds ?? [
    'started',
    'ack',
    'delta',
    'answer.started',
    'answer.delta',
    'done',
  ];

  const sessions = new Map<string, Record<string, unknown>>();
  const permRequests = new Map<string, Record<string, unknown>>();
  const approvals = new Map<string, Record<string, unknown>>();
  const recordedDecisions: Array<{ kind: 'permission' | 'approval'; id: string; body: Record<string, unknown> }> = [];

  const defaultPermId = '11111111-1111-4111-8111-111111111111';
  const defaultApprovalId = '22222222-2222-4222-8222-222222222222';
  const nowIso = new Date().toISOString();

  permRequests.set(defaultPermId, {
    id: defaultPermId,
    capability: 'fs.write',
    action: 'write',
    resource: 'src/config.ts',
    risk: 'high',
    status: 'pending',
    created_at: nowIso,
    updated_at: nowIso,
  });

  // CoreApprovalDto: has `arguments` (redacted bounded string) and NO `revision` field
  approvals.set(defaultApprovalId, {
    id: defaultApprovalId,
    kind: 'tool',
    tool_id: 'fs.write',
    risk: 'high',
    summary: 'Write src/config.ts (128 bytes)',
    arguments: '{"path":"src/config.ts","content":"[REDACTED_128B]"}',
    command: 'write_file',
    cwd: 'C:\\git\\agent\\TinadecDenv',
    resource_path: 'src/config.ts',
    status: 'pending',
    created_at: nowIso,
    updated_at: nowIso,
  });

  const ALLOWED_INTERACTION_KEYS = new Set([
    'content',
    'client_message_id',
    'client_request_id',
    'mode_version_id',
    'permission_mode',
    'dispatch_mode',
    'target_run_id',
    'expected_context_revision',
    'expected_settings_revision',
    'meeting_model_override',
    'clear_meeting_model_override',
    'space_options',
    'attachment_ids',
    'staged_attachment_ids',
    'interrupt',
    'interface_locale',
  ]);

  const server = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req) {
      const url = new URL(req.url);
      const p = url.pathname;

      if (req.method === 'GET' && p === '/api/v1/health') {
        return jsonResp(200, {
          name: 'tinadec-core',
          status: 'ok',
          version: '1.0.0',
          time: new Date().toISOString(),
        });
      }

      if (req.method === 'GET' && p === '/api/v1/readiness') {
        return jsonResp(200, {
          status: readinessStatus,
          checked_at: new Date().toISOString(),
          items: [
            {
              id: 'storage',
              status: readinessStatus === 'blocked' ? 'blocked' : 'ready',
              reason_code: readinessStatus === 'blocked' ? 'storage_locked' : 'ok',
              reason: readinessStatus === 'blocked' ? 'Storage locked' : 'SQLite storage ready',
              action: 'none',
              checked_at: new Date().toISOString(),
              data: {},
            },
          ],
        });
      }

      if (req.method === 'GET' && p === '/api/v1/agents') {
        return jsonResp(200, [
          {
            id: '33333333-3333-4333-8333-333333333333',
            slug: 'default-coder',
            display_name: 'Default Coder',
            layer: 'builtin',
            role: 'coder',
            source_kind: 'builtin',
            source_key: 'default-coder',
            managed: true,
            writable: false,
            enabled: true,
            status: 'active',
            revision: 5_000_000_001, // Int64 > Int32.MaxValue
            version: 1,
            updated_at: new Date().toISOString(),
            pack_managed: false,
            pack_disabled: false,
          },
          {
            id: '44444444-4444-4444-8444-444444444444',
            slug: 'qa-verifier',
            display_name: 'QA Verifier',
            layer: 'workspace',
            role: 'reviewer',
            source_kind: 'pack',
            source_key: 'qa-pack',
            managed: true,
            writable: true,
            enabled: true,
            status: 'active',
            revision: 5_000_000_042,
            version: 2,
            updated_at: new Date().toISOString(),
            pack_id: 'pack_qa_01',
            pack_managed: true,
            pack_disabled: false,
          },
        ]);
      }

      if (req.method === 'GET' && p === '/api/v1/agent-packs') {
        return jsonResp(200, [
          {
            pack_id: 'pack_qa_01',
            owner: 'Lincube',
            product_id: 'TinadecOffice',
            name: 'QA Automation Pack',
            status: 'installed',
            active_version: '1.2.0',
            revision: 5_000_000_099, // Int64 > Int32.MaxValue
            installed_at: new Date().toISOString(),
            updated_at: new Date().toISOString(),
          },
        ]);
      }

      if (req.method === 'POST' && p === '/api/v1/sessions') {
        const body = await readJsonBody(req);
        if (!body) return problemJson(400, 'invalid_request', 'Malformed JSON body');
        const id = crypto.randomUUID();
        const session = {
          id,
          project_id: typeof body.project_id === 'string' ? body.project_id : null,
          title: typeof body.title === 'string' ? body.title : 'Denv Task Session',
          status: 'active',
          view_mode: typeof body.view_mode === 'string' ? body.view_mode : 'flat',
          mode_version_id: typeof body.mode_version_id === 'string' ? body.mode_version_id : crypto.randomUUID(),
          permission_mode: typeof body.permission_mode === 'string' ? body.permission_mode : 'default',
          settings_revision: 1,
          has_update: false,
          history_revision: 1,
          context_revision: 1,
          created_at: new Date().toISOString(),
          updated_at: new Date().toISOString(),
          lifecycle_status: 'active',
        };
        sessions.set(id, session);
        return jsonResp(201, session);
      }

      const interMatch = p.match(/^\/api\/v1\/sessions\/([^/]+)\/interactions$/);
      if (req.method === 'POST' && interMatch) {
        const sid = interMatch[1]!;
        const session = sessions.get(sid);
        if (!session) {
          return problemJson(404, 'session_not_found', `Session '${sid}' not found`);
        }
        const body = await readJsonBody(req);
        if (!body) return problemJson(400, 'invalid_request', 'Malformed JSON body');
        for (const key of Object.keys(body)) {
          if (!ALLOWED_INTERACTION_KEYS.has(key)) {
            return problemJson(400, 'unknown_field', `Unknown interaction field '${key}'`);
          }
        }
        const runId = crypto.randomUUID();
        const prevRev = Number(session.context_revision ?? 1);
        session.context_revision = prevRev + 1;
        return jsonResp(201, {
          interaction_id: crypto.randomUUID(),
          session_id: sid,
          run_id: runId,
          turn_id: crypto.randomUUID(),
          message_id: crypto.randomUUID(),
          dispatch_mode: typeof body.dispatch_mode === 'string' ? body.dispatch_mode : 'queued',
          status: 'queued',
          client_message_id: typeof body.client_message_id === 'string' ? body.client_message_id : `cmsg_${crypto.randomBytes(4).toString('hex')}`,
          context_revision: session.context_revision,
          stream_cursor: 0,
          correlation_id: crypto.randomUUID(),
        });
      }

      const runStreamMatch = p.match(/^\/api\/v1\/runs\/([^/]+)\/stream$/);
      if (req.method === 'GET' && runStreamMatch) {
        const runId = runStreamMatch[1]!;
        if (!/^[a-zA-Z0-9_-]{4,128}$/.test(runId)) {
          return problemJson(400, 'INVALID_RUN_ID', `Invalid runId '${runId}'`);
        }
        const afterSeqParam = url.searchParams.get('after_seq');
        if (afterSeqParam !== null && (!/^\d+$/.test(afterSeqParam) || Number(afterSeqParam) < 0)) {
          return problemJson(400, 'INVALID_STREAM_CURSOR', `Invalid stream cursor '${afterSeqParam}'`);
        }
        const turnId = crypto.randomUUID();
        const lines: string[] = [': heartbeat\n\n'];
        let seq = 1;
        for (const kind of streamKinds) {
          const payload = JSON.stringify({
            run_id: runId,
            turn_id: turnId,
            seq,
            purpose: 'dual_layer',
            kind,
            occurred_at: new Date().toISOString(),
            ...(kind === 'delta' || kind === 'answer.delta' ? { delta: `chunk-${seq}` } : {}),
            ...(kind === 'done' ? { finish_reason: 'stop' } : {}),
            ...(kind === 'error' || kind === 'answer.failed'
              ? { error_category: 'tool_error', safe_error_message: 'Execution interrupted' }
              : {}),
          });
          lines.push(`id: ${seq}\nevent: ${kind}\ndata: ${payload}\n\n`);
          seq += 1;
        }
        return new Response(lines.join(''), {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream; charset=utf-8' },
        });
      }

      if (req.method === 'GET' && p === '/api/v1/events') {
        const sessionId = url.searchParams.get('session_id');
        if (!sessionId) {
          return problemJson(400, 'SESSION_REQUIRED', 'Query parameter session_id is required');
        }
        const cursor = url.searchParams.get('cursor') ?? req.headers.get('last-event-id');
        if (cursor !== null && cursor !== '' && !/^[a-zA-Z0-9_-]+:\d+$/.test(cursor) && !/^\d+$/.test(cursor)) {
          return problemJson(400, 'INVALID_EVENT_CURSOR', `Invalid event cursor '${cursor}'`);
        }
        const afterSeq = url.searchParams.get('after_seq');
        if (afterSeq !== null && afterSeq !== '' && !/^\d+$/.test(afterSeq)) {
          return problemJson(400, 'INVALID_EVENT_CURSOR', `Invalid after_seq '${afterSeq}'`);
        }
        const evt = JSON.stringify({
          version: '1.0',
          event_id: crypto.randomUUID(),
          event_type: 'approval.requested',
          timestamp: new Date().toISOString(),
          session_id: sessionId,
          run_id: crypto.randomUUID(),
          payload: {
            approval_id: defaultApprovalId,
            permission_request_id: defaultPermId,
            tool_id: 'fs.write',
            risk: 'high',
            arguments: '{"path":"src/config.ts","content":"[REDACTED_128B]"}',
          },
        });
        const sse = `id: run1:1\nevent: approval.requested\ndata: ${evt}\n\nevent: heartbeat\ndata: {"after_seq":1,"cursor":"run1:1"}\n\n`;
        return new Response(sse, {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream; charset=utf-8' },
        });
      }

      if (req.method === 'GET' && p === '/api/v1/governance/permission-requests') {
        return jsonResp(200, [...permRequests.values()]);
      }

      const permDecMatch = p.match(/^\/api\/v1\/governance\/permission-requests\/([^/]+)\/decision$/);
      if (req.method === 'POST' && permDecMatch) {
        if (req.headers.get('x-peer-role') === 'observer') {
          return problemJson(403, 'policy_denied', 'Observer peer cannot decide governance permission requests');
        }
        const id = permDecMatch[1]!;
        if (strictUnknownIds && !permRequests.has(id)) {
          return problemJson(404, 'permission_request_not_found', `Permission request '${id}' not found`);
        }
        const body = await readJsonBody(req);
        if (!body || typeof body.approve !== 'boolean') {
          return problemJson(400, 'invalid_request', 'Field "approve" (boolean) is required');
        }
        const rec = permRequests.get(id) ?? {
          id,
          capability: 'fs.write',
          action: 'write',
          resource: 'src/config.ts',
          risk: 'high',
          status: 'pending',
          created_at: new Date().toISOString(),
          updated_at: new Date().toISOString(),
        };
        rec.status = body.approve ? 'approved' : 'denied';
        rec.updated_at = new Date().toISOString();
        permRequests.set(id, rec);
        recordedDecisions.push({ kind: 'permission', id, body });
        return jsonResp(200, {
          request: rec,
          decision: {
            id: crypto.randomUUID(),
            outcome: body.approve ? 'approved' : 'denied',
            reason_code: body.approve ? 'user_approved' : 'user_denied',
            reason: typeof body.reason === 'string' ? body.reason : '',
          },
        });
      }

      if (req.method === 'GET' && p === '/api/v1/approvals') {
        return jsonResp(200, [...approvals.values()]);
      }

      const aprGetMatch = p.match(/^\/api\/v1\/approvals\/([^/]+)$/);
      if (req.method === 'GET' && aprGetMatch) {
        const id = aprGetMatch[1]!;
        const rec = approvals.get(id);
        if (!rec) {
          return problemJson(404, 'approval_not_found', `Approval '${id}' not found`);
        }
        return jsonResp(200, rec);
      }

      const aprDecMatch = p.match(/^\/api\/v1\/approvals\/([^/]+)\/decision$/);
      if (req.method === 'POST' && aprDecMatch) {
        if (req.headers.get('x-peer-role') === 'observer') {
          return problemJson(403, 'policy_denied', 'Observer peer cannot approve execution gates');
        }
        const id = aprDecMatch[1]!;
        if (strictUnknownIds && !approvals.has(id)) {
          return problemJson(404, 'approval_not_found', `Approval '${id}' not found`);
        }
        const body = await readJsonBody(req);
        if (!body || (body.decision !== 'approved' && body.decision !== 'rejected')) {
          return problemJson(400, 'invalid_request', 'Field "decision" ("approved" | "rejected") is required');
        }
        const decision = body.decision;
        const decidedAt = new Date().toISOString();
        const reason = typeof body.reason === 'string' ? body.reason : '';
        const existing = approvals.get(id);
        approvals.set(id, {
          id,
          kind: existing?.kind ?? 'tool',
          tool_id: existing?.tool_id ?? 'fs.write',
          risk: existing?.risk ?? 'high',
          arguments: existing?.arguments ?? '{"path":"src/config.ts"}',
          status: decision,
          decision,
          decision_reason: reason,
          decided_by_device_id: 'dev_local_01',
          decided_by_device_name: 'TinadecDenv',
          decided_at: decidedAt,
          created_at: existing?.created_at ?? decidedAt,
          updated_at: decidedAt,
        });
        recordedDecisions.push({ kind: 'approval', id, body });
        return jsonResp(200, {
          id,
          status: decision,
          decided_at: decidedAt,
          scope: typeof body.scope === 'string' ? body.scope : 'once',
          run_scope_released: decision === 'approved',
          decision_reason: reason,
          decided_by_device_id: 'dev_local_01',
          decided_by_device_name: 'TinadecDenv',
        });
      }

      // Explicitly never implement /decide -> 404
      return problemJson(404, 'not_found', `Unknown TinadecCore route ${p}`);
    },
  });

  const url = `http://127.0.0.1:${server.port}`;
  const handle: MockCoreBridgeServer = {
    url,
    client: new HttpTestClient(url),
    setReadinessStatus(s) {
      readinessStatus = s;
    },
    setStreamKinds(k) {
      streamKinds = [...k];
    },
    getRecordedDecisions() {
      return [...recordedDecisions];
    },
    async stop() {
      server.stop(true);
    },
  };
  ctx.onCleanup(() => handle.stop());
  return handle;
}

// ============================================================================
// MockDaemonServer (denv-clientd 127.0.0.1:48740 test double)
// ============================================================================

export interface DaemonMessage {
  id: string;
  channel_id: string;
  conversation_id: string;
  seq: number;
  client_msg_id: string;
  kind: string;
  author_id: string;
  author_name: string;
  author_kind: 'user' | 'agent' | 'system';
  body_text: string;
  body_json?: Record<string, unknown>;
  created_at: number;
  reply_count?: number;
}

export interface DaemonWorkItem {
  id: string;
  channel_id: string;
  title: string;
  status: 'todo' | 'in_progress' | 'blocked' | 'done';
  priority: 'low' | 'medium' | 'high';
  start_at: number;
  due_at: number;
  assignee_id?: string;
  dependencies?: Array<{ predecessor_id: string; type: 'FS' | 'SS' | 'FF' | 'SF' }>;
  scm_badge?: string;
}

export interface DaemonChannelConfig {
  id: string;
  name: string;
  host_mode: 'official' | 'selfhost';
  default_chat_style: 'bubble' | 'compact';
  local_chat_style_override?: 'bubble' | 'compact' | null;
  readonly_expired?: boolean;
  ticket_stale?: boolean;
  online?: boolean;
  role?: 'owner' | 'admin' | 'member' | 'guest';
  guest_whitelist?: string[];
  conversations?: Array<{ id: string; name: string; kind: string; visibility: 'public' | 'private'; unread_count?: number; mention_count?: number }>;
  messages?: DaemonMessage[];
  work_items?: DaemonWorkItem[];
  agents?: Array<{ id: string; slug: string; display_name: string; status: string; revision: number }>;
}

export interface OutboxRecord {
  local_id: string;
  channel_id: string;
  conversation_id: string;
  client_msg_id: string;
  body_text: string;
  kind: string;
  state: 'sending' | 'uncertain' | 'sent' | 'rejected';
  retry_count: number;
  last_request_id: number;
  created_at_ms: number;
  updated_at_ms: number;
  server_message_id?: string;
  server_seq?: number;
  error_code?: string;
  error_message?: string;
}

export interface P2pTransferRecord {
  transfer_id: string;
  channel_id?: string;
  conversation_id: string;
  target_user_id: string;
  file_name: string;
  source_path: string;
  size_bytes: number;
  chunk_count: number;
  sha256_hex: string;
  chunk_hashes: string[];
  bitmap: Uint8Array;
  part_path: string;
  meta_path: string;
  saved_path?: string;
  status: 'offering' | 'transferring' | 'accepted' | 'rejected' | 'completed' | 'failed';
  transferred_chunks: number[];
}

export interface MockDaemonServer {
  url: string;
  wsUrl: string;
  bearerToken: string;
  authedClient: HttpTestClient;
  unauthedClient: HttpTestClient;
  setUpstreamOnline(online: boolean): void;
  setChannelOnline(channelId: string, online: boolean): void;
  setChannelReadonlyExpired(channelId: string, readonly: boolean): void;
  setChannelRole(channelId: string, role: 'owner' | 'admin' | 'member' | 'guest', guestWhitelist?: string[]): void;
  setChannelTicketStale(channelId: string, stale: boolean): void;
  setAckMode(mode: 'normal' | 'timeout' | 'reject'): void;
  replayOutbox(): Promise<OutboxRecord[]>;
  getOutboxEntries(): OutboxRecord[];
  injectCorruptChunk(transferId: string, chunkIndex: number, badChunk: Uint8Array): { verified: boolean; missingChunks: number[] };
  getTransfer(transferId: string): P2pTransferRecord | undefined;
  getP2pInboxDir(): string;
  pushWsEvent(eventType: string, channelId: string | undefined, payload: unknown): void;
  setCoreBridgeTarget(opts: { coreUrl?: string; discoveryPath?: string; executablePath?: string }): void;
  stop(): Promise<void>;
}

const SHELL_INJECTION_RE = /[;&|`$><\r\n]/;

export async function startMockDaemonServer(
  ctx: TestContext,
  opts: {
    channels?: DaemonChannelConfig[];
    coreUrl?: string;
    discoveryPath?: string;
    executablePath?: string;
    emptyToday?: boolean;
  } = {},
): Promise<MockDaemonServer> {
  const bearerToken = `dtok_${crypto.randomBytes(16).toString('hex')}`;
  let upstreamOnline = true;
  let ackMode: 'normal' | 'timeout' | 'reject' = 'normal';
  let nextRequestId = 2;
  let lastOutboxTs = 0;
  let coreUrl = opts.coreUrl ?? '';
  let discoveryPath = opts.discoveryPath;
  let executablePath = opts.executablePath;

  const p2pPartDir = path.join(ctx.tempDir, 'p2p-part');
  const p2pInboxDir = path.join(ctx.tempDir, 'p2p-inbox');
  fs.mkdirSync(p2pPartDir, { recursive: true });
  fs.mkdirSync(p2pInboxDir, { recursive: true });

  const now = Date.now();
  const defaultChannels: DaemonChannelConfig[] = opts.channels ?? [
    {
      id: 'chn_alpha',
      name: 'Alpha Engineering',
      host_mode: 'selfhost',
      default_chat_style: 'bubble',
      online: true,
      role: 'owner',
      conversations: [
        { id: 'cnv_general', name: 'general', kind: 'group', visibility: 'public', unread_count: 1, mention_count: 1 },
        { id: 'cnv_internal', name: 'internal-ops', kind: 'group', visibility: 'private', unread_count: 2 },
      ],
      messages: [
        {
          id: 'msg_a1',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 1,
          client_msg_id: 'cmsg_seed_a1',
          kind: 'text',
          author_id: 'usr_peer_1',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: '@me Please review the AOT build status',
          created_at: now - 120_000,
          reply_count: 1,
        },
        {
          id: 'msg_a2',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 2,
          client_msg_id: 'cmsg_seed_a2',
          kind: 'text',
          author_id: 'usr_peer_1',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: 'Following up within 2 minutes',
          created_at: now - 30_000,
        },
        {
          id: 'msg_a3',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 3,
          client_msg_id: 'cmsg_seed_a3',
          kind: 'text',
          author_id: 'usr_self',
          author_name: 'Me',
          author_kind: 'user',
          body_text: 'On it, checking denv-clientd now.',
          created_at: now - 10_000,
        },
      ],
      work_items: [
        {
          id: 'wrk_a1',
          channel_id: 'chn_alpha',
          title: 'Wire NativeAOT LocalApi',
          status: 'in_progress',
          priority: 'high',
          start_at: now - 3_600_000,
          due_at: now + 3_600_000, // due today
          assignee_id: 'agt_coder',
          scm_badge: 'PR #42 CI:pass',
        },
        {
          id: 'wrk_a2',
          channel_id: 'chn_alpha',
          title: 'Future Milestone Task',
          status: 'todo',
          priority: 'medium',
          start_at: now + 24 * 3_600_000,
          due_at: now + 36 * 3_600_000, // due tomorrow -> excluded from due_today_tasks
        },
        {
          id: 'wrk_a3',
          channel_id: 'chn_alpha',
          title: 'Completed Setup Task',
          status: 'done',
          priority: 'low',
          start_at: now - 7_200_000,
          due_at: now + 1_800_000, // done -> excluded from due_today_tasks
        },
      ],
      agents: [
        { id: 'agt_coder', slug: 'default-coder', display_name: 'Default Coder', status: 'online', revision: 5_000_000_001 },
      ],
    },
    {
      id: 'chn_beta',
      name: 'Beta Release Ops',
      host_mode: 'official',
      default_chat_style: 'compact',
      online: true,
      role: 'member',
      conversations: [
        { id: 'cnv_release', name: 'release-gate', kind: 'group', visibility: 'public', unread_count: 1, mention_count: 1 },
      ],
      messages: [
        {
          id: 'msg_b1',
          channel_id: 'chn_beta',
          conversation_id: 'cnv_release',
          seq: 1,
          client_msg_id: 'cmsg_seed_b1',
          kind: 'text',
          author_id: 'usr_bob',
          author_name: 'Bob',
          author_kind: 'user',
          body_text: '@me Beta verification scheduled today',
          created_at: now - 60_000,
        },
      ],
      work_items: [
        {
          id: 'wrk_b1',
          channel_id: 'chn_beta',
          title: 'Verify PWA Manifest',
          status: 'todo',
          priority: 'high',
          start_at: now - 1_800_000,
          due_at: now + 7_200_000, // due today
        },
      ],
      agents: [],
    },
  ];

  const channels = new Map<string, DaemonChannelConfig>();
  const grantsByChannel = new Map<string, { denied_actions: string[]; require_approval_on: string[]; require_owner_approval_on: string[] }>();
  const threadsByRoot = new Map<string, DaemonMessage[]>();

  for (const ch of defaultChannels) {
    channels.set(ch.id, {
      ...ch,
      conversations: [...(ch.conversations ?? [])],
      messages: [...(ch.messages ?? [])],
      work_items: [...(ch.work_items ?? [])],
      agents: [...(ch.agents ?? [])],
    });
    grantsByChannel.set(ch.id, {
      denied_actions: [],
      require_approval_on: ['edit_code'],
      require_owner_approval_on: ['git_push', 'delete_files'],
    });
  }
  threadsByRoot.set('msg_a1', [
    {
      id: 'msg_a1_r1',
      channel_id: 'chn_alpha',
      conversation_id: 'cnv_general',
      seq: 1,
      client_msg_id: 'cmsg_seed_a1_r1',
      kind: 'text',
      author_id: 'usr_self',
      author_name: 'Me',
      author_kind: 'user',
      body_text: 'Initial thread note on AOT build.',
      created_at: now - 90_000,
    },
  ]);

  const outbox = new Map<string, OutboxRecord>();
  const transfers = new Map<string, P2pTransferRecord>();
  const pendingCoreApprovals = new Map<
    string,
    { id: string; channel_id: string; title: string; session_id: string; run_id: string; approval_id: string; perm_request_id?: string; created_at: number }
  >();
  if (!opts.emptyToday) {
    pendingCoreApprovals.set('apr_today_1', {
      id: 'apr_today_1',
      channel_id: 'chn_alpha',
      title: 'Approve fs.write on src/config.ts',
      session_id: 'ses_default_01',
      run_id: 'run_default_01',
      approval_id: '22222222-2222-4222-8222-222222222222',
      created_at: now - 15_000,
    });
  }

  const wsClients = new Set<{ send(data: string | Uint8Array): number }>();

  function broadcastWs(eventType: string, channelId: string | undefined, payload: unknown): void {
    const frame = JSON.stringify({
      event_type: eventType,
      ...(channelId ? { channel_id: channelId } : {}),
      payload,
      occurred_at: Date.now(),
    });
    for (const c of wsClients) {
      try {
        c.send(frame);
      } catch {
        wsClients.delete(c);
      }
    }
  }

  function isAuthorized(req: Request, url: URL): boolean {
    const auth = req.headers.get('authorization');
    if (auth === `Bearer ${bearerToken}`) return true;
    const qTok = url.searchParams.get('token');
    if (qTok === bearerToken) return true;
    return false;
  }

  function readOfficeManifest(): { valid: boolean; manifest?: Record<string, unknown>; error?: string; pathUsed?: string } {
    if (!discoveryPath || !fs.existsSync(discoveryPath)) {
      return { valid: false, error: 'discovery_manifest_missing' };
    }
    try {
      const raw = JSON.parse(fs.readFileSync(discoveryPath, 'utf8')) as Record<string, unknown>;
      if (raw.schema !== 'tinadec.discovery/v1' || raw.product !== 'TinadecOffice') {
        return { valid: false, error: 'invalid_discovery_schema', pathUsed: discoveryPath };
      }
      if (typeof raw.core_executable === 'string' && SHELL_INJECTION_RE.test(raw.core_executable)) {
        return { valid: false, error: 'unsafe_executable_path', pathUsed: discoveryPath };
      }
      return { valid: true, manifest: raw, pathUsed: discoveryPath };
    } catch {
      return { valid: false, error: 'malformed_discovery_manifest', pathUsed: discoveryPath };
    }
  }

  function resolveEffectiveCoreUrl(): string {
    const disc = readOfficeManifest();
    if (disc.valid && typeof disc.manifest?.core_default_url === 'string' && disc.manifest.core_default_url) {
      return disc.manifest.core_default_url.replace(/\/+$/, '');
    }
    return coreUrl.replace(/\/+$/, '');
  }

  let serverPort = 0;
  const server = Bun.serve<{ authed: boolean }>({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req, srv) {
      const url = new URL(req.url);
      const p = url.pathname;

      if (p === '/local/ws') {
        if (!isAuthorized(req, url)) {
          return problemJson(401, 'unauthorized', 'Missing or invalid LocalApi Bearer token');
        }
        const upgraded = srv.upgrade(req, { data: { authed: true } });
        if (upgraded) return undefined;
        return problemJson(400, 'ws_upgrade_failed', 'WebSocket upgrade failed');
      }

      if (!isAuthorized(req, url)) {
        return problemJson(401, 'unauthorized', 'Missing or invalid LocalApi Bearer token');
      }

      // GET /local/v1/health
      if (req.method === 'GET' && p === '/local/v1/health') {
        return jsonResp(200, {
          status: 'ok',
          version: '0.1.0',
          port: serverPort,
          pid: process.pid,
          user_id: 'usr_self',
          channels_count: channels.size,
        });
      }

      // GET /local/v1/today-inbox
      if (req.method === 'GET' && p === '/local/v1/today-inbox') {
        const mentions: Array<Record<string, unknown>> = [];
        const dueTodayTasks: Array<Record<string, unknown>> = [];
        const degradedChannels: string[] = [];
        const endOfDay = now + 18 * 3_600_000;

        if (!opts.emptyToday) {
          for (const ch of channels.values()) {
            if (ch.online === false) {
              degradedChannels.push(ch.id);
            }
            for (const m of ch.messages ?? []) {
              if (m.body_text.includes('@me')) {
                mentions.push({
                  id: `m_${m.id}`,
                  channel_id: ch.id,
                  channel_name: ch.name,
                  kind: 'mention',
                  title: `Mention in ${ch.name}`,
                  preview_text: m.body_text,
                  conversation_id: m.conversation_id,
                  message_id: m.id,
                  created_at: m.created_at,
                  ...(ch.online === false ? { cached_offline: true } : {}),
                });
              }
            }
            for (const w of ch.work_items ?? []) {
              if (w.status !== 'done' && w.due_at <= endOfDay) {
                dueTodayTasks.push({
                  id: `w_${w.id}`,
                  channel_id: ch.id,
                  channel_name: ch.name,
                  kind: 'work_item',
                  title: w.title,
                  preview_text: `Status: ${w.status}`,
                  work_item_id: w.id,
                  due_at: w.due_at,
                  created_at: w.start_at,
                });
              }
            }
          }
        }

        const pendingApprovals = [...pendingCoreApprovals.values()].map((a) => ({
          id: a.id,
          channel_id: a.channel_id,
          channel_name: channels.get(a.channel_id)?.name ?? a.channel_id,
          kind: 'approval',
          title: a.title,
          preview_text: `Session ${a.session_id}`,
          approval_id: a.approval_id,
          core_session_id: a.session_id,
          core_run_id: a.run_id,
          created_at: a.created_at,
        }));

        return jsonResp(200, {
          mentions,
          pending_approvals: pendingApprovals,
          due_today_tasks: dueTodayTasks,
          updated_at: Date.now(),
          degraded_channels: degradedChannels,
        });
      }

      // POST /local/v1/p2p/send-file
      if (req.method === 'POST' && p === '/local/v1/p2p/send-file') {
        const body = await readJsonBody(req);
        if (!body) return problemJson(400, 'invalid_json', 'Malformed JSON body');
        const filePath = typeof body.file_path === 'string' ? body.file_path : '';
        if (!filePath || !fs.existsSync(filePath) || !fs.statSync(filePath).isFile()) {
          return problemJson(404, 'file_not_found', `Source file not readable: '${filePath}'`);
        }
        const requestedName =
          typeof body.file_name === 'string' && body.file_name.length > 0
            ? body.file_name
            : path.basename(filePath);
        const sanitized = sanitizeP2pFileName(requestedName);
        if (!sanitized.ok) {
          return problemJson(400, 'invalid_file_name', sanitized.error);
        }
        const bytes = fs.readFileSync(filePath);
        const sizeBytes = bytes.byteLength;
        const chunkCount = sizeBytes === 0 ? 0 : Math.ceil(sizeBytes / P2P_CHUNK_SIZE_BYTES);
        const wholeHash = sha256Hex(bytes);
        const chunkHashes: string[] = [];
        for (let i = 0; i < chunkCount; i++) {
          const slice = bytes.subarray(i * P2P_CHUNK_SIZE_BYTES, (i + 1) * P2P_CHUNK_SIZE_BYTES);
          chunkHashes.push(sha256Hex(slice));
        }

        const transferId = `p2p_${crypto.randomBytes(6).toString('hex')}`;
        const bitmapBytes = Math.ceil(chunkCount / 8);
        const rec: P2pTransferRecord = {
          transfer_id: transferId,
          channel_id: typeof body.channel_id === 'string' ? body.channel_id : undefined,
          conversation_id: typeof body.conversation_id === 'string' ? body.conversation_id : 'dmc_default',
          target_user_id: typeof body.target_user_id === 'string' ? body.target_user_id : 'usr_peer',
          file_name: sanitized.sanitized,
          source_path: filePath,
          size_bytes: sizeBytes,
          chunk_count: chunkCount,
          sha256_hex: wholeHash,
          chunk_hashes: chunkHashes,
          bitmap: new Uint8Array(bitmapBytes),
          part_path: path.join(p2pPartDir, `${transferId}.part`),
          meta_path: path.join(p2pPartDir, `${transferId}.part.meta`),
          status: 'offering',
          transferred_chunks: [],
        };
        transfers.set(transferId, rec);
        broadcastWs('p2p.progress', rec.channel_id, {
          transfer_id: transferId,
          status: 'offering',
          file_name: sanitized.sanitized,
          completed_chunks: 0,
          chunk_count: chunkCount,
        });
        return jsonResp(200, {
          transfer_id: transferId,
          sha256_hex: wholeHash,
          size_bytes: sizeBytes,
          chunk_count: chunkCount,
          status: 'offering',
        });
      }

      // POST /local/v1/p2p/accept-file
      if (req.method === 'POST' && p === '/local/v1/p2p/accept-file') {
        const body = await readJsonBody(req);
        if (!body) return problemJson(400, 'invalid_json', 'Malformed JSON body');
        const transferId = typeof body.transfer_id === 'string' ? body.transfer_id : '';
        const rec = transfers.get(transferId);
        if (!rec) {
          return problemJson(404, 'transfer_not_found', `Unknown transfer '${transferId}'`);
        }
        if (body.accept === false) {
          rec.status = 'rejected';
          broadcastWs('p2p.progress', rec.channel_id, { transfer_id: transferId, status: 'rejected' });
          return jsonResp(200, { transfer_id: transferId, status: 'rejected' });
        }

        const interruptAfter =
          typeof body.interrupt_after_chunk === 'number' ? body.interrupt_after_chunk : undefined;

        const srcBytes = fs.readFileSync(rec.source_path);
        fs.writeFileSync(rec.part_path, Buffer.alloc(rec.size_bytes));
        rec.status = 'transferring';

        const fd = fs.openSync(rec.part_path, 'r+');
        try {
          for (let i = 0; i < rec.chunk_count; i++) {
            const chunk = srcBytes.subarray(i * P2P_CHUNK_SIZE_BYTES, (i + 1) * P2P_CHUNK_SIZE_BYTES);
            const actualHash = sha256Hex(chunk);
            if (actualHash !== rec.chunk_hashes[i]) {
              rec.status = 'failed';
              return problemJson(422, 'chunk_hash_mismatch', `Chunk ${i} SHA-256 verification failed`);
            }
            fs.writeSync(fd, chunk, 0, chunk.byteLength, i * P2P_CHUNK_SIZE_BYTES);
            rec.bitmap[i >> 3]! |= 1 << (i & 7);
            rec.transferred_chunks.push(i);
            broadcastWs('p2p.progress', rec.channel_id, {
              transfer_id: transferId,
              status: 'transferring',
              chunk_index: i,
              completed_chunks: rec.transferred_chunks.length,
              chunk_count: rec.chunk_count,
            });
            if (interruptAfter !== undefined && i + 1 >= interruptAfter && i + 1 < rec.chunk_count) {
              fs.writeFileSync(
                rec.meta_path,
                JSON.stringify({
                  transfer_id: transferId,
                  file_name: rec.file_name,
                  size_bytes: rec.size_bytes,
                  chunk_count: rec.chunk_count,
                  sha256_hex: rec.sha256_hex,
                  bitmap_hex: Buffer.from(rec.bitmap).toString('hex'),
                }),
              );
              return jsonResp(200, {
                transfer_id: transferId,
                status: 'transferring',
                completed_chunks: rec.transferred_chunks.length,
                chunk_count: rec.chunk_count,
              });
            }
          }
        } finally {
          fs.closeSync(fd);
        }

        const inboxTarget = path.join(p2pInboxDir, rec.file_name);
        fs.renameSync(rec.part_path, inboxTarget);
        rec.saved_path = inboxTarget;
        rec.status = 'completed';
        broadcastWs('p2p.progress', rec.channel_id, {
          transfer_id: transferId,
          status: 'completed',
          completed_chunks: rec.chunk_count,
          chunk_count: rec.chunk_count,
          saved_path: inboxTarget,
        });
        return jsonResp(200, {
          transfer_id: transferId,
          status: 'completed',
          saved_path: inboxTarget,
        });
      }

      // POST /local/v1/p2p/transfers/{id}/resume
      const p2pResumeMatch = p.match(/^\/local\/v1\/p2p\/transfers\/([^/]+)\/resume$/);
      if (req.method === 'POST' && p2pResumeMatch) {
        const transferId = p2pResumeMatch[1]!;
        const rec = transfers.get(transferId);
        if (!rec) return problemJson(404, 'transfer_not_found', `Unknown transfer '${transferId}'`);
        const missing: number[] = [];
        for (let i = 0; i < rec.chunk_count; i++) {
          const isSet = ((rec.bitmap[i >> 3] ?? 0) & (1 << (i & 7))) !== 0;
          if (!isSet) missing.push(i);
        }
        const srcBytes = fs.readFileSync(rec.source_path);
        const resumedChunks: number[] = [];
        const fd = fs.openSync(rec.part_path, 'r+');
        try {
          for (const i of missing) {
            const chunk = srcBytes.subarray(i * P2P_CHUNK_SIZE_BYTES, (i + 1) * P2P_CHUNK_SIZE_BYTES);
            if (sha256Hex(chunk) !== rec.chunk_hashes[i]) {
              return problemJson(422, 'chunk_hash_mismatch', `Chunk ${i} SHA-256 mismatch on resume`);
            }
            fs.writeSync(fd, chunk, 0, chunk.byteLength, i * P2P_CHUNK_SIZE_BYTES);
            rec.bitmap[i >> 3]! |= 1 << (i & 7);
            rec.transferred_chunks.push(i);
            resumedChunks.push(i);
          }
        } finally {
          fs.closeSync(fd);
        }
        const finalBytes = fs.readFileSync(rec.part_path);
        if (sha256Hex(finalBytes) !== rec.sha256_hex) {
          rec.status = 'failed';
          return problemJson(422, 'file_hash_mismatch', 'Final whole-file SHA-256 mismatch');
        }
        const inboxTarget = path.join(p2pInboxDir, rec.file_name);
        fs.renameSync(rec.part_path, inboxTarget);
        rec.saved_path = inboxTarget;
        rec.status = 'completed';
        broadcastWs('p2p.progress', rec.channel_id, {
          transfer_id: transferId,
          status: 'completed',
          resumed_chunks: resumedChunks,
          saved_path: inboxTarget,
        });
        return jsonResp(200, {
          transfer_id: transferId,
          status: 'completed',
          resumed_chunks: resumedChunks,
          saved_path: inboxTarget,
        });
      }

      // GET /local/v1/office/status
      if (req.method === 'GET' && p === '/local/v1/office/status') {
        const disc = readOfficeManifest();
        if (disc.error === 'invalid_discovery_schema' || disc.error === 'unsafe_executable_path' || disc.error === 'malformed_discovery_manifest') {
          return problemJson(400, disc.error, `Discovery manifest rejected: ${disc.error}`);
        }
        const effectiveCoreUrl = resolveEffectiveCoreUrl();
        let coreRunning = false;
        let readiness: string | undefined;
        let agentCount: number | undefined;
        let version: string | undefined = typeof disc.manifest?.version === 'string' ? disc.manifest.version : undefined;

        if (effectiveCoreUrl) {
          try {
            const h = await fetch(`${effectiveCoreUrl}/api/v1/health`, { signal: AbortSignal.timeout(1500) });
            if (h.ok) {
              const hJson = (await h.json()) as { version?: string };
              coreRunning = true;
              version = version ?? hJson.version;
              const r = await fetch(`${effectiveCoreUrl}/api/v1/readiness`, { signal: AbortSignal.timeout(1500) });
              if (r.ok) {
                const rJson = (await r.json()) as { status?: string };
                readiness = rJson.status;
              }
              const ag = await fetch(`${effectiveCoreUrl}/api/v1/agents`, { signal: AbortSignal.timeout(1500) });
              if (ag.ok) {
                const agJson = (await ag.json()) as unknown[];
                agentCount = agJson.length;
              }
            }
          } catch {
            coreRunning = false;
          }
        }

        const exeFromDisc = typeof disc.manifest?.core_executable === 'string' ? disc.manifest.core_executable : executablePath;
        const installed = Boolean(disc.valid || (exeFromDisc && fs.existsSync(exeFromDisc)) || coreRunning);
        return jsonResp(200, {
          installed,
          core_running: coreRunning,
          core_url: effectiveCoreUrl || 'http://127.0.0.1:48731',
          ...(disc.pathUsed ? { discovery_path: disc.pathUsed } : {}),
          ...(exeFromDisc ? { executable_path: exeFromDisc } : {}),
          ...(version ? { version } : {}),
          ...(readiness ? { readiness_status: readiness } : {}),
          ...(agentCount !== undefined ? { agent_count: agentCount } : {}),
        });
      }

      // POST /local/v1/office/open-session
      if (req.method === 'POST' && p === '/local/v1/office/open-session') {
        const body = await readJsonBody(req);
        if (!body) return problemJson(400, 'invalid_json', 'Malformed JSON body');
        const sessionId = typeof body.session_id === 'string' ? body.session_id : undefined;
        const runId = typeof body.run_id === 'string' ? body.run_id : undefined;
        if (sessionId && !/^[A-Za-z0-9_-]{1,128}$/.test(sessionId)) {
          return problemJson(400, 'invalid_session_id', 'session_id contains unsafe characters');
        }
        if (runId && !/^[A-Za-z0-9_-]{1,128}$/.test(runId)) {
          return problemJson(400, 'invalid_run_id', 'run_id contains unsafe characters');
        }
        const params = new URLSearchParams();
        if (sessionId) params.set('sessionId', sessionId);
        if (runId) params.set('runId', runId);
        const qs = params.toString();
        const deepLinkUrl = qs ? `tinadec-office://open?${qs}` : 'tinadec-office://open';
        return jsonResp(200, { launched: true, deep_link_url: deepLinkUrl });
      }

      // POST /local/v1/office/wake (simulated silent wake + readiness poll)
      if (req.method === 'POST' && p === '/local/v1/office/wake') {
        const effectiveCoreUrl = resolveEffectiveCoreUrl();
        const disc = readOfficeManifest();
        if (disc.error && disc.error !== 'discovery_manifest_missing') {
          return problemJson(400, disc.error, `Invalid office.json: ${disc.error}`);
        }
        const exe = typeof disc.manifest?.core_executable === 'string' ? disc.manifest.core_executable : executablePath;
        if (!effectiveCoreUrl) {
          return problemJson(503, 'worker_boot_failed', 'TinadecCore URL unreachable and no executable configured');
        }
        try {
          const r = await fetch(`${effectiveCoreUrl}/api/v1/readiness`, { signal: AbortSignal.timeout(1500) });
          if (!r.ok) {
            return problemJson(503, 'worker_boot_failed', `TinadecCore readiness returned ${r.status}`);
          }
          const rJson = (await r.json()) as { status: string };
          if (rJson.status === 'blocked') {
            return problemJson(503, 'worker_boot_failed', 'TinadecCore readiness is blocked');
          }
          return jsonResp(200, { woken: true, core_url: effectiveCoreUrl, readiness_status: rJson.status });
        } catch {
          if (!exe || !fs.existsSync(exe)) {
            return problemJson(503, 'worker_boot_failed', 'TinadecCore unreachable and executable missing');
          }
          return problemJson(503, 'worker_boot_failed', 'TinadecCore failed readiness probe within timeout');
        }
      }

      // POST /local/v1/office/execute (end-to-end CoreBridge session -> interaction -> SSE stream -> events -> today_inbox)
      if (req.method === 'POST' && p === '/local/v1/office/execute') {
        const body = await readJsonBody(req);
        if (!body) return problemJson(400, 'invalid_json', 'Malformed JSON body');
        const effectiveCoreUrl = resolveEffectiveCoreUrl();
        if (!effectiveCoreUrl) {
          return problemJson(503, 'worker_boot_failed', 'Core URL unavailable');
        }
        try {
          const sRes = await fetch(`${effectiveCoreUrl}/api/v1/sessions`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ title: String(body.title ?? 'Denv Task'), origin: 'denv' }),
          });
          const session = (await sRes.json()) as { id: string };
          const iRes = await fetch(`${effectiveCoreUrl}/api/v1/sessions/${session.id}/interactions`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ content: String(body.prompt ?? 'Execute task'), dispatch_mode: 'queued' }),
          });
          const inter = (await iRes.json()) as { run_id: string };
          const stRes = await fetch(`${effectiveCoreUrl}/api/v1/runs/${inter.run_id}/stream`);
          const streamRaw = await stRes.text();
          const streamEvents = [...streamRaw.matchAll(/^data:\s*(.+)$/gm)].map((m) => JSON.parse(m[1]!) as { kind: string; delta?: string });
          const evRes = await fetch(`${effectiveCoreUrl}/api/v1/events?session_id=${session.id}`);
          const evRaw = await evRes.text();
          const hasApprovalReq = evRaw.includes('approval.requested');

          if (hasApprovalReq) {
            const aprId = `apr_${crypto.randomBytes(4).toString('hex')}`;
            pendingCoreApprovals.set(aprId, {
              id: aprId,
              channel_id: String(body.channel_id ?? 'chn_alpha'),
              title: 'CoreBridge Approval Required',
              session_id: session.id,
              run_id: inter.run_id,
              approval_id: '22222222-2222-4222-8222-222222222222',
              perm_request_id: '11111111-1111-4111-8111-111111111111',
              created_at: Date.now(),
            });
            broadcastWs('today_inbox.updated', String(body.channel_id ?? 'chn_alpha'), { reason: 'approval_requested', id: aprId });
          }

          return jsonResp(200, {
            session_id: session.id,
            run_id: inter.run_id,
            stream_events: streamEvents,
            approval_requested: hasApprovalReq,
          });
        } catch (err) {
          return problemJson(503, 'worker_boot_failed', String(err));
        }
      }

      // POST /local/v1/office/approval-decision
      if (req.method === 'POST' && p === '/local/v1/office/approval-decision') {
        const body = await readJsonBody(req);
        if (!body) return problemJson(400, 'invalid_json', 'Malformed JSON body');
        const effectiveCoreUrl = resolveEffectiveCoreUrl();
        const approvalId = String(body.approval_id ?? '22222222-2222-4222-8222-222222222222');
        const permId = typeof body.permission_request_id === 'string' ? body.permission_request_id : undefined;
        const decision = body.decision === 'rejected' ? 'rejected' : 'approved';

        if (permId) {
          await fetch(`${effectiveCoreUrl}/api/v1/governance/permission-requests/${permId}/decision`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ approve: decision === 'approved', reason: String(body.reason ?? '') }),
          });
        }
        const aprRes = await fetch(`${effectiveCoreUrl}/api/v1/approvals/${approvalId}/decision`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            decision,
            reason: String(body.reason ?? ''),
            scope: typeof body.scope === 'string' ? body.scope : 'once',
          }),
        });
        const aprJson = await aprRes.json();
        for (const [k, v] of pendingCoreApprovals.entries()) {
          if (v.approval_id === approvalId) pendingCoreApprovals.delete(k);
        }
        broadcastWs('today_inbox.updated', undefined, { reason: 'approval_decided', approval_id: approvalId, decision });
        return jsonResp(aprRes.status, aprJson);
      }

      // Isomorphic Channel Proxy: /api/v1/channels/{channelId}/{rest}
      const chMatch = p.match(/^\/api\/v1\/channels\/([^/]+)(\/.*)?$/);
      if (chMatch) {
        const channelId = chMatch[1]!;
        const rest = chMatch[2] || '/channel';
        const ch = channels.get(channelId);
        if (!ch) {
          return problemJson(404, 'channel_not_found', `Channel '${channelId}' is not joined`);
        }
        const ticketAud = req.headers.get('x-channel-ticket-aud');
        if (ticketAud && ticketAud !== channelId) {
          return problemJson(403, 'channel_scope_mismatch', `Ticket audience '${ticketAud}' cannot access '${channelId}'`);
        }
        if (ch.ticket_stale) {
          return problemJson(401, 'ticket_expired', `ChannelTicket for '${channelId}' expired; re-auth required`);
        }

        const isGuest = ch.role === 'guest';
        const whitelist = new Set(ch.guest_whitelist ?? []);

        if (req.method === 'GET' && rest === '/channel') {
          return jsonResp(200, {
            id: ch.id,
            name: ch.name,
            host_mode: ch.host_mode,
            default_chat_style: ch.default_chat_style,
            local_chat_style_override: ch.local_chat_style_override ?? null,
            readonly_expired: Boolean(ch.readonly_expired),
            online: upstreamOnline && ch.online !== false,
            role: ch.role ?? 'member',
          });
        }

        if (req.method === 'PATCH' && rest === '/channel') {
          const body = await readJsonBody(req);
          if (!body) return problemJson(400, 'invalid_json', 'Malformed JSON body');
          if (body.local_chat_style_override === 'bubble' || body.local_chat_style_override === 'compact' || body.local_chat_style_override === null) {
            ch.local_chat_style_override = body.local_chat_style_override;
          }
          return jsonResp(200, {
            id: ch.id,
            default_chat_style: ch.default_chat_style,
            local_chat_style_override: ch.local_chat_style_override ?? null,
          });
        }

        if (req.method === 'GET' && rest === '/conversations') {
          const convs = (ch.conversations ?? []).filter((c) => !isGuest || whitelist.has(c.id));
          return jsonResp(200, { items: convs });
        }

        const msgMatch = rest.match(/^\/conversations\/([^/]+)\/messages$/);
        if (msgMatch) {
          const convId = msgMatch[1]!;
          if (isGuest && !whitelist.has(convId)) {
            return problemJson(403, 'guest_visibility_denied', `Guest cannot view conversation '${convId}'`);
          }
          if (req.method === 'GET') {
            let items = (ch.messages ?? []).filter((m) => m.conversation_id === convId);
            const afterSeqRaw = url.searchParams.get('after_seq');
            const beforeSeqRaw = url.searchParams.get('before_seq');
            const limitRaw = url.searchParams.get('limit');
            if (afterSeqRaw !== null) {
              const afterSeq = Number(afterSeqRaw);
              items = items.filter((m) => m.seq > afterSeq);
            }
            if (beforeSeqRaw !== null) {
              const beforeSeq = Number(beforeSeqRaw);
              items = items.filter((m) => m.seq < beforeSeq);
            }
            const limit = limitRaw ? Math.max(1, Number(limitRaw)) : 50;
            const sliced = items.slice(0, limit);
            const lastSeq = sliced.length > 0 ? sliced[sliced.length - 1]!.seq : 0;
            const firstSeq = sliced.length > 0 ? sliced[0]!.seq : 0;
            return jsonResp(200, {
              items: sliced,
              next_after_seq: items.length > sliced.length ? lastSeq : null,
              next_before_seq: firstSeq > 1 ? firstSeq : null,
              cached_offline: !upstreamOnline || ch.online === false,
            });
          }

          if (req.method === 'POST') {
            if (ch.readonly_expired) {
              return problemJson(403, 'readonly_expired', 'Channel grace period expired; writes are blocked');
            }
            const body = await readJsonBody(req);
            if (!body || typeof body.body_text !== 'string') {
              return problemJson(400, 'invalid_json', 'Field "body_text" is required');
            }
            const clientMsgId =
              typeof body.client_msg_id === 'string' && body.client_msg_id.length > 0
                ? body.client_msg_id
                : `cmsg_${crypto.randomUUID()}`;
            const kind = typeof body.kind === 'string' ? body.kind : 'text';

            // Dedup if already sent with same client_msg_id
            const existingMsg = (ch.messages ?? []).find(
              (m) => m.conversation_id === convId && m.client_msg_id === clientMsgId,
            );
            if (existingMsg) {
              return jsonResp(200, { message: existingMsg, deduplicated: true });
            }

            const reqId = nextRequestId++;
            const localId = `out_${crypto.randomBytes(6).toString('hex')}`;
            const nowMs = Math.max(Date.now(), lastOutboxTs + 1);
            lastOutboxTs = nowMs;
            const record: OutboxRecord = {
              local_id: localId,
              channel_id: channelId,
              conversation_id: convId,
              client_msg_id: clientMsgId,
              body_text: body.body_text,
              kind,
              state: 'sending',
              retry_count: 0,
              last_request_id: reqId,
              created_at_ms: nowMs,
              updated_at_ms: nowMs,
            };
            outbox.set(localId, record);
            broadcastWs('outbox.updated', channelId, record);

            if (!upstreamOnline || ch.online === false || ackMode === 'timeout') {
              record.state = 'uncertain';
              record.updated_at_ms = Date.now();
              broadcastWs('outbox.updated', channelId, record);
              return jsonResp(202, { outbox: record, queued: true });
            }
            if (ackMode === 'reject') {
              record.state = 'rejected';
              record.error_code = 'message_rejected';
              record.error_message = 'Server rejected message';
              record.updated_at_ms = Date.now();
              broadcastWs('outbox.updated', channelId, record);
              return problemJson(422, 'message_rejected', 'Server rejected message');
            }

            const convMsgs = (ch.messages ?? []).filter((m) => m.conversation_id === convId);
            const nextSeq = convMsgs.reduce((acc, m) => Math.max(acc, m.seq), 0) + 1;
            const msg: DaemonMessage = {
              id: `msg_${crypto.randomBytes(6).toString('hex')}`,
              channel_id: channelId,
              conversation_id: convId,
              seq: nextSeq,
              client_msg_id: clientMsgId,
              kind,
              author_id: 'usr_self',
              author_name: 'Me',
              author_kind: 'user',
              body_text: body.body_text,
              created_at: nowMs,
            };
            ch.messages!.push(msg);
            record.state = 'sent';
            record.server_message_id = msg.id;
            record.server_seq = msg.seq;
            record.updated_at_ms = Date.now();
            broadcastWs('outbox.updated', channelId, record);
            broadcastWs('channel.wire_event', channelId, { op: 'im.event', message: msg });
            return jsonResp(201, { message: msg, outbox: record });
          }
        }

        const threadMatch = rest.match(/^\/conversations\/([^/]+)\/threads\/([^/]+)$/);
        if (threadMatch) {
          const convId = threadMatch[1]!;
          const rootMsgId = threadMatch[2]!;
          if (isGuest && !whitelist.has(convId)) {
            return problemJson(403, 'guest_visibility_denied', 'Guest cannot access thread');
          }
          if (req.method === 'GET') {
            const root = (ch.messages ?? []).find((m) => m.id === rootMsgId);
            return jsonResp(200, {
              root,
              replies: threadsByRoot.get(rootMsgId) ?? [],
            });
          }
          if (req.method === 'POST') {
            if (ch.readonly_expired) {
              return problemJson(403, 'readonly_expired', 'Channel is read-only expired');
            }
            const body = await readJsonBody(req);
            if (!body || typeof body.body_text !== 'string') {
              return problemJson(400, 'invalid_json', 'body_text required');
            }
            const list = threadsByRoot.get(rootMsgId) ?? [];
            const clientMsgId =
              typeof body.client_msg_id === 'string' && body.client_msg_id.length > 0
                ? body.client_msg_id
                : `cmsg_${crypto.randomUUID()}`;
            const existingReply = list.find((r) => r.client_msg_id === clientMsgId);
            if (existingReply) {
              return jsonResp(200, { reply: existingReply, reply_count: list.length, deduplicated: true });
            }
            const reply: DaemonMessage = {
              id: `msg_${crypto.randomBytes(6).toString('hex')}`,
              channel_id: channelId,
              conversation_id: convId,
              seq: list.length + 1,
              client_msg_id: clientMsgId,
              kind: 'text',
              author_id: 'usr_self',
              author_name: 'Me',
              author_kind: 'user',
              body_text: body.body_text,
              created_at: Date.now(),
            };
            list.push(reply);
            threadsByRoot.set(rootMsgId, list);
            const root = (ch.messages ?? []).find((m) => m.id === rootMsgId);
            if (root) root.reply_count = list.length;
            return jsonResp(201, { reply, reply_count: list.length });
          }
        }

        if (req.method === 'GET' && rest === '/work/views/query') {
          if (isGuest) {
            return jsonResp(200, { items: [] });
          }
          const statusFilter = url.searchParams.get('status');
          let items = ch.work_items ?? [];
          if (statusFilter) {
            items = items.filter((w) => w.status === statusFilter);
          }
          return jsonResp(200, { items });
        }

        if (req.method === 'POST' && rest === '/work/items') {
          if (ch.readonly_expired) {
            return problemJson(403, 'readonly_expired', 'Channel grace period expired; work mutations blocked');
          }
          if (isGuest) {
            return problemJson(403, 'forbidden', 'Guest cannot create work items');
          }
          const body = await readJsonBody(req);
          if (!body || typeof body.title !== 'string') {
            return problemJson(400, 'invalid_json', 'title required');
          }
          const item: DaemonWorkItem = {
            id: `wrk_${crypto.randomBytes(5).toString('hex')}`,
            channel_id: channelId,
            title: body.title,
            status: 'todo',
            priority: 'medium',
            start_at: typeof body.start_at === 'number' ? body.start_at : Date.now(),
            due_at: typeof body.due_at === 'number' ? body.due_at : Date.now() + 7200_000,
          };
          ch.work_items!.push(item);
          return jsonResp(201, item);
        }

        if (req.method === 'GET' && rest === '/agents') {
          if (isGuest) {
            return problemJson(403, 'guest_visibility_denied', 'Guest cannot enumerate channel agents');
          }
          return jsonResp(200, { items: ch.agents ?? [] });
        }

        if (req.method === 'POST' && rest === '/permissions/compile-nl') {
          if (isGuest) {
            return problemJson(403, 'forbidden', 'Guest cannot compile channel permissions');
          }
          const body = await readJsonBody(req);
          if (!body || typeof body.instruction !== 'string') {
            return problemJson(400, 'invalid_json', 'instruction required');
          }
          const instr = body.instruction;
          const denyPush = /deny\s+git_push|forbid\s+git\s+push|禁止.*push/i.test(instr);
          const allowTests = /allow\s+run_test|允许.*test/i.test(instr);
          return jsonResp(200, {
            agent_id: typeof body.agent_id === 'string' ? body.agent_id : 'agt_coder',
            diff_entries: [
              ...(allowTests ? [{ kind: 'add_allow', action: 'run_test', label: '+ ALLOW run_test' }] : []),
              ...(denyPush ? [{ kind: 'add_deny', action: 'git_push', label: '- DENY git_push' }] : []),
              { kind: 'require_approval', action: 'edit_code', label: '~ REQUIRE_APPROVAL edit_code' },
            ],
            proposed_grants: {
              denied_actions: denyPush ? ['git_push'] : [],
              require_approval_on: ['edit_code'],
              require_owner_approval_on: ['delete_files'],
            },
          });
        }

        if (req.method === 'PUT' && rest === '/permissions/grants') {
          if (isGuest) {
            return problemJson(403, 'forbidden', 'Guest cannot modify permission grants');
          }
          const body = await readJsonBody(req);
          if (!body) return problemJson(400, 'invalid_json', 'Malformed JSON');
          const next = {
            denied_actions: Array.isArray(body.denied_actions) ? body.denied_actions.map(String) : [],
            require_approval_on: Array.isArray(body.require_approval_on) ? body.require_approval_on.map(String) : [],
            require_owner_approval_on: Array.isArray(body.require_owner_approval_on)
              ? body.require_owner_approval_on.map(String)
              : [],
          };
          grantsByChannel.set(channelId, next);
          return jsonResp(200, { channel_id: channelId, grants: next });
        }

        if (req.method === 'GET' && rest === '/permissions/grants') {
          return jsonResp(200, { channel_id: channelId, grants: grantsByChannel.get(channelId) });
        }
      }

      return problemJson(404, 'not_found', `Unknown LocalApi route ${p}`);
    },
    websocket: {
      open(ws) {
        wsClients.add(ws);
      },
      message() {
        // read-only event stream
      },
      close(ws) {
        wsClients.delete(ws);
      },
    },
  });

  serverPort = server.port ?? 0;
  const url = `http://127.0.0.1:${server.port}`;
  const wsUrl = `ws://127.0.0.1:${server.port}/local/ws`;

  const handle: MockDaemonServer = {
    url,
    wsUrl,
    bearerToken,
    authedClient: new HttpTestClient(url).withBearer(bearerToken),
    unauthedClient: new HttpTestClient(url),
    setUpstreamOnline(online) {
      upstreamOnline = online;
    },
    setChannelOnline(channelId, online) {
      const c = channels.get(channelId);
      if (c) c.online = online;
    },
    setChannelReadonlyExpired(channelId, readonly) {
      const c = channels.get(channelId);
      if (c) c.readonly_expired = readonly;
    },
    setChannelRole(channelId, role, guestWhitelist) {
      const c = channels.get(channelId);
      if (c) {
        c.role = role;
        c.guest_whitelist = guestWhitelist ?? [];
      }
    },
    setChannelTicketStale(channelId, stale) {
      const c = channels.get(channelId);
      if (c) c.ticket_stale = stale;
    },
    setAckMode(mode) {
      ackMode = mode;
    },
    async replayOutbox() {
      const candidates = [...outbox.values()]
        .filter((e) => e.state === 'uncertain' || e.state === 'sending')
        .sort((a, b) => a.created_at_ms - b.created_at_ms || a.local_id.localeCompare(b.local_id));
      const replayed: OutboxRecord[] = [];
      for (const rec of candidates) {
        rec.state = 'sending';
        rec.retry_count += 1;
        rec.last_request_id = nextRequestId++;
        rec.updated_at_ms = Date.now();
        if (!upstreamOnline || ackMode === 'timeout') {
          rec.state = 'uncertain';
          broadcastWs('outbox.updated', rec.channel_id, rec);
          replayed.push({ ...rec });
          continue;
        }
        if (ackMode === 'reject') {
          rec.state = 'rejected';
          rec.error_code = 'message_rejected';
          rec.error_message = 'Rejected on replay';
          broadcastWs('outbox.updated', rec.channel_id, rec);
          replayed.push({ ...rec });
          continue;
        }
        const ch = channels.get(rec.channel_id);
        if (ch) {
          const existing = (ch.messages ?? []).find(
            (m) => m.conversation_id === rec.conversation_id && m.client_msg_id === rec.client_msg_id,
          );
          if (existing) {
            rec.state = 'sent';
            rec.server_message_id = existing.id;
            rec.server_seq = existing.seq;
          } else {
            const nextSeq =
              (ch.messages ?? [])
                .filter((m) => m.conversation_id === rec.conversation_id)
                .reduce((acc, m) => Math.max(acc, m.seq), 0) + 1;
            const msg: DaemonMessage = {
              id: `msg_${crypto.randomBytes(6).toString('hex')}`,
              channel_id: rec.channel_id,
              conversation_id: rec.conversation_id,
              seq: nextSeq,
              client_msg_id: rec.client_msg_id,
              kind: rec.kind,
              author_id: 'usr_self',
              author_name: 'Me',
              author_kind: 'user',
              body_text: rec.body_text,
              created_at: rec.created_at_ms,
            };
            ch.messages!.push(msg);
            rec.state = 'sent';
            rec.server_message_id = msg.id;
            rec.server_seq = msg.seq;
            broadcastWs('channel.wire_event', rec.channel_id, { op: 'im.event', message: msg });
          }
          broadcastWs('outbox.updated', rec.channel_id, rec);
        }
        replayed.push({ ...rec });
      }
      return replayed;
    },
    getOutboxEntries() {
      return [...outbox.values()].map((e) => ({ ...e }));
    },
    injectCorruptChunk(transferId, chunkIndex, badChunk) {
      const rec = transfers.get(transferId);
      if (!rec) throw new Error(`Unknown transfer ${transferId}`);
      const verified = sha256Hex(badChunk) === rec.chunk_hashes[chunkIndex];
      if (!verified) {
        // Bitmap bit MUST stay 0
        rec.bitmap[chunkIndex >> 3]! &= ~(1 << (chunkIndex & 7));
      }
      const missingChunks: number[] = [];
      for (let i = 0; i < rec.chunk_count; i++) {
        if (((rec.bitmap[i >> 3] ?? 0) & (1 << (i & 7))) === 0) missingChunks.push(i);
      }
      return { verified, missingChunks };
    },
    getTransfer(transferId) {
      return transfers.get(transferId);
    },
    getP2pInboxDir() {
      return p2pInboxDir;
    },
    pushWsEvent(eventType, channelId, payload) {
      broadcastWs(eventType, channelId, payload);
    },
    setCoreBridgeTarget(t) {
      if (t.coreUrl !== undefined) coreUrl = t.coreUrl;
      if (t.discoveryPath !== undefined) discoveryPath = t.discoveryPath;
      if (t.executablePath !== undefined) executablePath = t.executablePath;
    },
    async stop() {
      server.stop(true);
    },
  };
  ctx.onCleanup(() => handle.stop());
  return handle;
}

// ============================================================================
// MockPwaUiServer (Playwright Chrome UI + Real Web Worker + 16B Binary WS)
// ============================================================================

export interface MockPwaUiServer {
  url: string;
  wsUrl: string;
  getGrantPutCount(): number;
  getLastGrants(): Record<string, unknown> | undefined;
  setChannelReadonly(channelId: string, readonly: boolean): void;
  setChannelRole(channelId: string, role: 'owner' | 'admin' | 'member' | 'guest', guestWhitelist?: string[]): void;
  setChannelOnline(channelId: string, online: boolean): void;
  pushLiveWireMessage(msg: DaemonMessage): void;
  pushBadMagicFrame(): void;
  pushTruncatedFrame(): void;
  dropAllWsClients(): void;
  setWsAuthReject(reject: boolean): void;
  stop(): Promise<void>;
}

export async function startMockPwaUiServer(
  ctx: TestContext,
  opts: {
    missingFramework?: boolean;
    emptyToday?: boolean;
    initialRole?: 'owner' | 'guest';
    guestWhitelist?: string[];
    readonlyExpired?: boolean;
    includeUnknownKind?: boolean;
    groupingTestMessages?: boolean;
    compactDefault?: boolean;
    daemon?: MockDaemonServer;
  } = {},
): Promise<MockPwaUiServer> {
  const now = Date.now();
  let wsAuthReject = false;
  let grantPutCount = 0;
  let lastGrants: Record<string, unknown> | undefined;

  const chAlphaOnline = { val: true };
  const chBetaOnline = { val: true };
  const chAlphaReadonly = { val: Boolean(opts.readonlyExpired) };
  const chAlphaRole: { val: 'owner' | 'admin' | 'member' | 'guest'; whitelist: string[] } = {
    val: opts.initialRole ?? 'owner',
    whitelist: opts.guestWhitelist ?? ['cnv_general'],
  };

  const chAlphaMsgs: DaemonMessage[] = opts.groupingTestMessages
    ? [
        {
          id: 'msg_g1',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 1,
          client_msg_id: 'cmsg_g1',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: 'Base message t=0',
          created_at: 1_700_000_000_000,
        },
        {
          id: 'msg_g2',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 2,
          client_msg_id: 'cmsg_g2',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: 'Within 5 min (+299,999ms)',
          created_at: 1_700_000_299_999,
        },
        {
          id: 'msg_g2_exact',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 3,
          client_msg_id: 'cmsg_g2_exact',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: 'Exact 5 min (+300,000ms from g2)',
          created_at: 1_700_000_599_999,
        },
        {
          id: 'msg_g3',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 4,
          client_msg_id: 'cmsg_g3',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: 'Over 5 min (+300,001ms from g2_exact)',
          created_at: 1_700_000_900_000,
        },
        {
          id: 'msg_g4',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 5,
          client_msg_id: 'cmsg_g4',
          kind: 'text',
          author_id: 'usr_alice_2',
          author_name: 'Alice', // same display name, different author_id!
          author_kind: 'user',
          body_text: 'Different author ID within 5s',
          created_at: 1_700_000_905_000,
        },
        {
          id: 'msg_g5',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 6,
          client_msg_id: 'cmsg_g5',
          kind: 'system',
          author_id: 'usr_system',
          author_name: 'System',
          author_kind: 'system',
          body_text: 'Approval divider card',
          created_at: 1_700_000_906_000,
        },
        {
          id: 'msg_g6',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 7,
          client_msg_id: 'cmsg_g6',
          kind: 'text',
          author_id: 'usr_alice_2',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: 'Message right after system divider',
          created_at: 1_700_000_907_000,
        },
      ]
    : [
        {
          id: 'msg_u1',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 1,
          client_msg_id: 'cmsg_u1',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: '@me Check the Kanban board and PR #42',
          created_at: now - 120_000,
          reply_count: 1,
        },
        {
          id: 'msg_u2',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 2,
          client_msg_id: 'cmsg_u2',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user',
          body_text: 'Also review the agent approval card below.',
          created_at: now - 60_000,
        },
        {
          id: 'msg_u3',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 3,
          client_msg_id: 'cmsg_u3',
          kind: 'approval_card',
          author_id: 'agt_coder',
          author_name: 'Default Coder',
          author_kind: 'agent',
          body_text: 'Approval requested: fs.write src/config.ts',
          body_json: { approval_id: '22222222-2222-4222-8222-222222222222', status: 'pending' },
          created_at: now - 30_000,
        },
        {
          id: 'msg_u4',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 4,
          client_msg_id: 'cmsg_u4',
          kind: 'text',
          author_id: 'usr_self',
          author_name: 'Me',
          author_kind: 'user',
          body_text: 'Reviewing right now.',
          created_at: now - 10_000,
        },
        ...(opts.includeUnknownKind
          ? [
              {
                id: 'msg_u5',
                channel_id: 'chn_alpha',
                conversation_id: 'cnv_general',
                seq: 5,
                client_msg_id: 'cmsg_u5',
                kind: 'future_widget_v99',
                author_id: 'agt_coder',
                author_name: 'Default Coder',
                author_kind: 'agent' as const,
                body_text: 'Unsupported future payload',
                created_at: now - 5_000,
              },
            ]
          : []),
      ];

  const threadReplies = new Map<string, DaemonMessage[]>([
    [
      'msg_u1',
      [
        {
          id: 'msg_u1_r1',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 1,
          client_msg_id: 'cmsg_u1_r1',
          kind: 'text',
          author_id: 'usr_self',
          author_name: 'Me',
          author_kind: 'user',
          body_text: 'Initial thread reply',
          created_at: now - 80_000,
        },
      ],
    ],
  ]);

  const friendsState = {
    pendingRequests: [
      { id: 'fr_pending_1', from_user_id: 'usr_claire', display_name: 'Claire', status: 'pending' },
    ],
    friends: [
      { user_id: 'usr_alice', display_name: 'Alice', status: 'accepted' },
    ],
    blocked: ['usr_mallory'],
    dmMessages: [
      {
        id: 'dmm_1',
        dm_id: 'dmc_alice',
        seq: 1,
        client_msg_id: 'cmsg_dmm_1',
        kind: 'p2p_file_receipt',
        author_id: 'usr_alice',
        author_name: 'Alice',
        body_text: 'P2P File: build-drop.zip (512 KiB, SHA-256 verified)',
        created_at: now - 40_000,
      },
    ] as Array<{
      id: string;
      dm_id: string;
      seq: number;
      client_msg_id?: string;
      kind: string;
      author_id: string;
      author_name: string;
      body_text: string;
      created_at: number;
    }>,
  };

  const publicChannels = [
    { id: 'chn_pub_1', name: 'Open Engineering Guild', description: 'Public dev channel', is_public_listed: true },
    { id: 'chn_priv_secret', name: 'Hidden Executive Channel', description: 'Unlisted', is_public_listed: false },
  ];
  const publicAgents = [
    { id: 'agt_pub_1', slug: 'rust-reviewer', display_name: 'Rust Reviewer', summary: 'AOT & safety checks' },
  ];

  const wsClients = new Set<{ send(data: Uint8Array): number; close(code?: number, reason?: string): void }>();

  const workerJs = `
const MAGIC = 0x44;
const VERSION = 0x01;
const HEADER_LEN = 16;
const MAX_PAYLOAD = 4 * 1024 * 1024;

let ws = null;
let wsUrl = '';
let token = '';
let defaultAfterSeq = 0;
const localSeqByConv = new Map();
let reconnectAttempt = 0;
const seenIds = new Set();

function getConvKey(msg) {
  const convId = msg && msg.conversation_id ? String(msg.conversation_id) : 'cnv_general';
  return msg && msg.channel_id ? (String(msg.channel_id) + ':' + convId) : convId;
}

function getMaxLocalSeq() {
  let max = defaultAfterSeq;
  for (const v of localSeqByConv.values()) {
    if (v > max) max = v;
  }
  return max;
}

function encodeFrame(channelId, frameType, flags, reqId, payloadBytes) {
  if (payloadBytes.byteLength > MAX_PAYLOAD) {
    throw new Error('PAYLOAD_TOO_LARGE: ' + payloadBytes.byteLength);
  }
  const out = new Uint8Array(HEADER_LEN + payloadBytes.byteLength);
  const view = new DataView(out.buffer);
  view.setUint8(0, MAGIC);
  view.setUint8(1, VERSION);
  view.setUint8(2, channelId);
  view.setUint8(3, frameType);
  view.setUint16(4, flags, false);
  view.setUint16(6, 0, false);
  view.setUint32(8, reqId >>> 0, false);
  view.setUint32(12, payloadBytes.byteLength >>> 0, false);
  out.set(payloadBytes, HEADER_LEN);
  return out;
}

function decodeFrame(buf) {
  const bytes = new Uint8Array(buf);
  if (bytes.byteLength < HEADER_LEN) {
    throw { code: 'truncated_frame', message: 'Header < 16 bytes' };
  }
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const magic = view.getUint8(0);
  if (magic !== MAGIC) {
    throw { code: 'bad_magic', message: 'Invalid magic byte 0x' + magic.toString(16) };
  }
  const ver = view.getUint8(1);
  if (ver !== VERSION) {
    throw { code: 'unsupported_version', message: 'Unsupported version ' + ver };
  }
  const channelId = view.getUint8(2);
  const frameType = view.getUint8(3);
  const len = view.getUint32(12, false);
  if (len > MAX_PAYLOAD) {
    throw { code: 'payload_too_large', message: 'Payload exceeds 4 MiB' };
  }
  if (bytes.byteLength < HEADER_LEN + len) {
    throw { code: 'truncated_payload', message: 'Truncated payload' };
  }
  const payloadText = new TextDecoder().decode(bytes.subarray(HEADER_LEN, HEADER_LEN + len));
  return { channelId, frameType, payload: JSON.parse(payloadText) };
}

function openDb() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open('tinadec_denv_wasm_db', 1);
    req.onupgradeneeded = () => {
      const db = req.result;
      if (!db.objectStoreNames.contains('outbox')) {
        db.createObjectStore('outbox', { keyPath: 'client_msg_id' });
      }
      if (!db.objectStoreNames.contains('meta')) {
        db.createObjectStore('meta', { keyPath: 'key' });
      }
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

async function idbPutOutbox(item) {
  const db = await openDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction('outbox', 'readwrite');
    tx.objectStore('outbox').put(item);
    tx.oncomplete = () => resolve();
    tx.onerror = () => reject(tx.error);
  });
}

async function idbGetAllOutbox() {
  const db = await openDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction('outbox', 'readonly');
    const req = tx.objectStore('outbox').getAll();
    req.onsuccess = () => resolve(req.result || []);
    req.onerror = () => reject(req.error);
  });
}

async function idbDeleteOutbox(clientMsgId) {
  const db = await openDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction('outbox', 'readwrite');
    tx.objectStore('outbox').delete(clientMsgId);
    tx.oncomplete = () => resolve();
    tx.onerror = () => reject(tx.error);
  });
}

function connectWs() {
  if (!wsUrl) return;
  ws = new WebSocket(wsUrl);
  ws.binaryType = 'arraybuffer';
  ws.onopen = async () => {
    reconnectAttempt = 0;
    const hello = new TextEncoder().encode(JSON.stringify({
      op: 'ctrl.hello',
      data: { token, after_seq: getMaxLocalSeq(), client_kind: 'pwa_wasm' }
    }));
    ws.send(encodeFrame(0x00, 0x01, 0x01, 1, hello));
    // Drain persisted offline outbox
    const pending = await idbGetAllOutbox();
    for (const item of pending) {
      const bytes = new TextEncoder().encode(JSON.stringify({ op: 'im.send', data: item }));
      ws.send(encodeFrame(0x01, 0x01, 0x01, 2, bytes));
      await idbDeleteOutbox(item.client_msg_id);
      self.postMessage({ type: 'outbox.drained', client_msg_id: item.client_msg_id });
    }
  };
  ws.onmessage = (ev) => {
    try {
      const { payload } = decodeFrame(ev.data);
      if (payload.op === 'ctrl.hello_ok') {
        self.postMessage({ type: 'ws.hello_ok', data: payload.data });
      } else if (payload.op === 'ctrl.error') {
        self.postMessage({ type: 'ws.auth_error', data: payload.data });
      } else if (payload.op === 'im.event') {
        const msg = payload.data.message;
        const convKey = getConvKey(msg);
        const convLocalSeq = localSeqByConv.get(convKey) || 0;
        if (msg.seq <= convLocalSeq || seenIds.has(msg.client_msg_id)) {
          self.postMessage({ type: 'ws.duplicate_ignored', seq: msg.seq, client_msg_id: msg.client_msg_id, conversation_id: msg.conversation_id });
          return;
        }
        localSeqByConv.set(convKey, msg.seq);
        seenIds.add(msg.client_msg_id);
        self.postMessage({ type: 'im.event', message: msg });
      }
    } catch (err) {
      self.postMessage({ type: 'worker.error', code: err.code || 'decode_error', message: err.message || String(err) });
    }
  };
  ws.onclose = () => {
    const delay = Math.min(5000, 100 * Math.pow(2, reconnectAttempt++));
    self.postMessage({ type: 'ws.reconnecting', delay, after_seq: getMaxLocalSeq() });
    setTimeout(connectWs, delay);
  };
}

self.onmessage = async (ev) => {
  const cmd = ev.data || {};
  if (cmd.type === 'init') {
    wsUrl = cmd.wsUrl;
    token = cmd.token || 'valid';
    defaultAfterSeq = cmd.localSeq || 0;
    localSeqByConv.clear();
    let opfsSupported = false;
    try {
      opfsSupported = Boolean(navigator.storage && typeof navigator.storage.getDirectory === 'function');
    } catch {}
    self.postMessage({ type: 'worker.ready', opfsSupported, aot: true });
    if (wsUrl) connectWs();
  } else if (cmd.type === 'decode_raw_frame') {
    try {
      const decoded = decodeFrame(cmd.buffer);
      self.postMessage({ type: 'worker.decoded_frame', ok: true, ...decoded });
    } catch (err) {
      self.postMessage({ type: 'worker.error', code: err.code || 'decode_error', message: err.message || String(err) });
    }
  } else if (cmd.type === 'send_im') {
    try {
      const payloadObj = {
        conversation_id: cmd.conversation_id || 'cnv_general',
        client_msg_id: cmd.client_msg_id,
        body_text: cmd.body_text
      };
      const bytes = new TextEncoder().encode(JSON.stringify({ op: 'im.send', data: payloadObj }));
      const frame = encodeFrame(0x01, 0x01, 0x01, cmd.reqId || 10, bytes);
      if (ws && ws.readyState === WebSocket.OPEN && !cmd.forceOffline) {
        ws.send(frame);
        self.postMessage({ type: 'im.sent_wire', client_msg_id: cmd.client_msg_id });
      } else {
        await idbPutOutbox(payloadObj);
        self.postMessage({ type: 'outbox.queued', client_msg_id: cmd.client_msg_id });
      }
    } catch (err) {
      self.postMessage({ type: 'worker.error', code: 'payload_too_large', message: err.message || String(err) });
    }
  } else if (cmd.type === 'get_outbox') {
    const items = await idbGetAllOutbox();
    self.postMessage({ type: 'outbox.list', items });
  } else if (cmd.type === 'spawn_core') {
    // WASM Worker in browser MUST refuse local TinadecCore process spawn and delegate to desktop worker via Go server
    self.postMessage({
      type: 'core.delegated',
      ok: false,
      error_code: 'wasm_worker_cannot_spawn_core',
      delegated_to: 'desktop_worker'
    });
  }
};
`;

  const indexHtml = `<!DOCTYPE html>
<html lang="en" data-global-panel-effect="opaque" data-panel-preset="solid">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<title>TinadecDenv</title>
<link rel="icon" href="data:," />
<link rel="manifest" href="/manifest.webmanifest" />
<style>
:root {
  --bg-primary: #ffffff;
  --background: #ffffff;
  --foreground: #09090b;
  --accent-primary: #18181b;
  --primary: #18181b;
  --surface-canvas: #ffffff;
  --surface-chrome: #f4f4f5;
  --surface-section: #fafafa;
  --surface-raised: #ffffff;
  --surface-input: #ffffff;
  --surface-button: #f4f4f5;
  --border-subtle: #e4e4e7;
}
.dark, [data-theme="dark"] {
  --bg-primary: #09090b;
  --background: #09090b;
  --foreground: #fafafa;
  --accent-primary: #fafafa;
  --primary: #fafafa;
  --surface-canvas: #09090b;
  --surface-chrome: #18181b;
  --surface-section: #111113;
  --surface-raised: #18181b;
  --surface-input: #09090b;
  --surface-button: #18181b;
  --border-subtle: #27272a;
}
[data-panel-effect="translucent"] {
  --surface-chrome: rgba(244, 244, 245, 0.72);
  --surface-section: rgba(250, 250, 250, 0.70);
  --surface-raised: rgba(255, 255, 255, 0.80);
}
[data-panel-effect="blur"] {
  --surface-chrome: rgba(244, 244, 245, 0.58);
  --surface-section: rgba(250, 250, 250, 0.52);
  --surface-raised: rgba(255, 255, 255, 0.65);
  backdrop-filter: blur(18px) saturate(160%);
}
.dark [data-panel-effect="blur"], [data-theme="dark"] [data-panel-effect="blur"] {
  --surface-chrome: rgba(24, 24, 27, 0.62);
  --surface-section: rgba(17, 17, 19, 0.56);
  --surface-raised: rgba(24, 24, 27, 0.68);
}
* { box-sizing: border-box; }
html, body { margin: 0; padding: 0; height: 100%; background: var(--bg-primary); color: var(--foreground); font-family: system-ui, sans-serif; }
.shell-root { display: grid; grid-template-columns: 64px 240px 1fr 300px; height: 100vh; width: 100vw; overflow-x: hidden; }
.space-rail { background: var(--surface-chrome); border-right: 1px solid var(--border-subtle); display: flex; flex-direction: column; align-items: center; padding: 8px; gap: 8px; }
.conv-list { background: var(--surface-section); border-right: 1px solid var(--border-subtle); padding: 10px; display: flex; flex-direction: column; gap: 8px; overflow-y: auto; }
.main-stage { background: var(--surface-canvas); display: flex; flex-direction: column; min-width: 0; height: 100vh; }
.inspector-drawer { background: var(--surface-raised); border-left: 1px solid var(--border-subtle); padding: 12px; overflow-y: auto; }
.toolbar { display: flex; gap: 8px; align-items: center; padding: 8px 12px; border-bottom: 1px solid var(--border-subtle); background: var(--surface-chrome); flex-wrap: wrap; }
.message-list { flex: 1; overflow-y: auto; padding: 12px; display: flex; flex-direction: column; gap: 8px; }
.msg-row { display: flex; flex-direction: column; max-width: 100%; }
[data-chat-style="bubble"] .msg-row[data-align="end"] { align-self: flex-end; align-items: flex-end; }
[data-chat-style="bubble"] .msg-row[data-align="start"] { align-self: flex-start; align-items: flex-start; }
[data-chat-style="bubble"] .cn-bubble { background: var(--surface-raised); border: 1px solid var(--border-subtle); border-radius: 10px; padding: 8px 12px; }
[data-chat-style="bubble"] .msg-row[data-align="end"] .cn-bubble { background: var(--accent-primary); color: #fff; }
[data-chat-style="compact"] .msg-row { align-self: flex-start; align-items: flex-start; }
[data-chat-style="compact"] .cn-bubble { background: transparent; border: none; padding: 2px 4px; border-radius: 0; }
.msg-row[data-grouped="true"] .msg-author-header { display: none; }
.composer { display: flex; gap: 8px; padding: 10px 12px; border-top: 1px solid var(--border-subtle); background: var(--surface-chrome); }
.badge { display: inline-block; padding: 2px 6px; border-radius: 999px; font-size: 11px; background: var(--accent-primary); color: #fff; }
.banner { padding: 6px 12px; background: #fef3c7; color: #92400e; font-size: 12px; }
.perm-diff-add { color: #16a34a; font-family: monospace; }
.perm-diff-deny { color: #dc2626; font-family: monospace; }
@media (max-width: 768px) {
  .shell-root { grid-template-columns: 48px 1fr; }
  .conv-list, .inspector-drawer { display: none; }
}
</style>
</head>
<body>
<div class="shell-root" data-testid="shell-root" data-panel-effect="opaque">
  <nav class="space-rail" data-testid="space-rail" data-panel-effect="opaque">
    <button data-testid="space-home" onclick="switchSpace('home')">Home <span class="badge" data-testid="home-badge">0</span></button>
    <button data-testid="space-channel-chn_alpha" onclick="switchSpace('chn_alpha')">A</button>
    <button data-testid="space-channel-chn_beta" onclick="switchSpace('chn_beta')">B</button>
    <button data-testid="add-channel-btn">+</button>
  </nav>
  <aside class="conv-list" data-testid="conv-list" data-panel-effect="opaque">
    <input data-testid="conv-search" placeholder="Filter conversations..." />
    <button id="work-center-entry" data-testid="work-center-entry" onclick="switchMainView('work')">Work Center (Kanban & Gantt)</button>
    <div id="conv-items"></div>
  </aside>
  <main class="main-stage" data-testid="main-stage">
    <div id="readonly-banner" class="banner" data-testid="readonly-banner" style="display:none">Channel is in READ-ONLY expired grace state. Writes disabled.</div>
    <div id="offline-cache-badge" class="banner" data-testid="offline-cache-badge" style="display:none">Offline Cached Mode</div>
    <div id="auth-error-banner" class="banner" data-testid="auth-error-banner" style="display:none">Authentication required (401)</div>
    <div id="worker-status" data-testid="worker-status" style="font-size:11px;padding:4px 12px;border-bottom:1px solid var(--border-subtle)">worker:booting</div>
    <div id="message-stream-view" data-testid="message-stream" data-chat-style="bubble" style="display:flex;flex-direction:column;flex:1;min-height:0;">
      <div class="toolbar">
        <strong id="stream-title">general</strong>
        <button data-testid="chat-style-toggle" onclick="toggleChatStyle()">Style: <span id="style-label">bubble</span></button>
        <select data-testid="panel-effect-select" onchange="setPanelEffect(this.value)">
          <option value="opaque">opaque</option>
          <option value="translucent">translucent</option>
          <option value="blur">blur</option>
        </select>
        <button data-testid="theme-toggle" onclick="toggleTheme()">Theme</button>
        <span class="badge" data-testid="outbox-pending-badge" style="display:none">0 pending</span>
      </div>
      <div class="message-list" id="message-list" data-testid="message-list"></div>
      <div class="composer">
        <input id="composer-input" data-testid="composer-input" placeholder="Send message..." style="flex:1" />
        <button id="composer-send" data-testid="composer-send" onclick="sendComposerMessage()">Send</button>
      </div>
    </div>
    <div id="work-center-view" data-testid="work-center" style="display:none;padding:12px;overflow:auto;">
      <div style="display:flex;gap:8px;margin-bottom:10px;">
        <button data-testid="work-tab-kanban" onclick="setWorkTab('kanban')">Kanban</button>
        <button data-testid="work-tab-gantt" onclick="setWorkTab('gantt')">Gantt</button>
        <button data-testid="work-tab-table" onclick="setWorkTab('table')">Table</button>
        <input data-testid="work-filter-input" placeholder="Filter e.g. status:in_progress" oninput="renderWorkCenter()" />
        <button id="work-create-btn" data-testid="work-create-btn" onclick="createWorkItem()">+ Task</button>
      </div>
      <div id="work-content" data-testid="work-content"></div>
    </div>
    <div id="home-view" data-testid="home-view" style="display:none;padding:12px;overflow:auto;">
      <div style="display:flex;gap:8px;margin-bottom:10px;">
        <button data-testid="home-tab-today" onclick="setHomeTab('today')">My Today</button>
        <button data-testid="home-tab-friends" onclick="setHomeTab('friends')">Friends & DMs</button>
        <button data-testid="home-tab-discovery" onclick="setHomeTab('discovery')">Discovery</button>
      </div>
      <div id="degraded-channels-banner" class="banner" data-testid="degraded-channels-banner" style="display:none"></div>
      <div id="home-content" data-testid="home-content"></div>
    </div>
  </main>
  <aside class="inspector-drawer" data-testid="inspector-drawer" data-panel-effect="opaque">
    <div id="agent-profile-drawer" data-testid="agent-profile-drawer">
      <h4>AgentProfileDrawer</h4>
      <div id="agent-card-summary">Default Coder (online)</div>
      <input id="nl-perm-input" data-testid="nl-perm-input" placeholder="Describe permissions..." style="width:100%;margin:6px 0;" />
      <div style="display:flex;gap:6px;">
        <button data-testid="nl-perm-compile-btn" onclick="compileNlPerms()">Preview Diff</button>
        <button data-testid="perm-confirm-btn" onclick="confirmNlPerms()" style="display:none">Confirm</button>
        <button data-testid="perm-cancel-btn" onclick="cancelNlPerms()" style="display:none">Cancel</button>
      </div>
      <div id="perm-diff-list" data-testid="perm-diff-list"></div>
    </div>
    <hr />
    <div id="thread-drawer" data-testid="thread-drawer" style="display:none;">
      <h4>ThreadDrawer</h4>
      <div id="thread-replies" data-testid="thread-replies"></div>
      <input id="thread-reply-input" data-testid="thread-reply-input" placeholder="Reply in thread..." />
      <button data-testid="thread-reply-send" onclick="sendThreadReply()">Reply</button>
    </div>
  </aside>
</div>
<script>
window.__state = {
  space: 'chn_alpha',
  convId: 'cnv_general',
  mainView: 'chat',
  workTab: 'kanban',
  homeTab: 'today',
  channelMeta: null,
  messages: [],
  workItems: [],
  todayInbox: null,
  proposedGrants: null,
  activeThreadRootId: null,
  outboxPendingCount: 0,
  workerErrors: [],
  workerEvents: [],
  workerReady: false,
  opfsSupported: false,
  discoveryQuery: '',
  discoveryKind: 'all',
  discoveryCursor: null
};

const COMPACT_WINDOW_MS = 300000;
let worker = null;

function getChannelStyleStorageKey(cid) {
  return 'denv_chat_style_' + cid;
}

function getEffectiveStyle(cid, serverDefault) {
  const raw = localStorage.getItem(getChannelStyleStorageKey(cid));
  if (raw === 'bubble' || raw === 'compact') return raw;
  return serverDefault === 'compact' ? 'compact' : 'bubble';
}

function applyStyleToDom(style) {
  const stream = document.getElementById('message-stream-view');
  stream.setAttribute('data-chat-style', style);
  document.getElementById('style-label').textContent = style;
  renderMessages();
}

function toggleChatStyle() {
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  const cur = document.getElementById('message-stream-view').getAttribute('data-chat-style');
  const next = cur === 'bubble' ? 'compact' : 'bubble';
  localStorage.setItem(getChannelStyleStorageKey(cid), next);
  fetch('/api/v1/channels/' + cid + '/channel', {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ local_chat_style_override: next })
  }).catch(() => {});
  applyStyleToDom(next);
}

function setPanelEffect(effect) {
  document.documentElement.setAttribute('data-global-panel-effect', effect);
  document.documentElement.setAttribute('data-panel-preset', effect === 'blur' ? 'frosted' : effect === 'translucent' ? 'translucent' : 'solid');
  for (const el of document.querySelectorAll('[data-panel-effect]')) {
    el.setAttribute('data-panel-effect', effect);
  }
}

function toggleTheme() {
  const root = document.documentElement;
  if (root.classList.contains('dark')) {
    root.classList.remove('dark');
    root.removeAttribute('data-theme');
  } else {
    root.classList.add('dark');
    root.setAttribute('data-theme', 'dark');
  }
}

function renderMessages() {
  const list = document.getElementById('message-list');
  const prevScroll = list.scrollTop;
  const style = document.getElementById('message-stream-view').getAttribute('data-chat-style') || 'bubble';
  list.innerHTML = '';
  const msgs = window.__state.messages;
  for (let i = 0; i < msgs.length; i++) {
    const m = msgs[i];
    const prev = i > 0 ? msgs[i - 1] : null;
    const isBreakKind = (k) => k === 'system' || k === 'approval_card' || k === 'call_record';
    const canGroup = style === 'compact' && prev && !isBreakKind(m.kind) && !isBreakKind(prev.kind) &&
      prev.author_id === m.author_id && prev.author_kind === m.author_kind &&
      (m.created_at - prev.created_at) >= 0 && (m.created_at - prev.created_at) <= COMPACT_WINDOW_MS;

    const row = document.createElement('div');
    row.className = 'msg-row';
    row.setAttribute('data-testid', 'msg-row');
    row.setAttribute('data-msg-id', m.id);
    row.setAttribute('data-client-msg-id', m.client_msg_id || '');
    row.setAttribute('data-seq', String(m.seq));
    row.setAttribute('data-kind', m.kind);
    row.setAttribute('data-grouped', canGroup ? 'true' : 'false');
    row.setAttribute('data-align', style === 'bubble' && m.author_id === 'usr_self' ? 'end' : 'start');

    const header = document.createElement('div');
    header.className = 'msg-author-header';
    header.style.fontSize = '12px';
    header.style.fontWeight = '600';
    header.textContent = m.author_name + ' (' + m.author_kind + ')';
    row.appendChild(header);

    const bubble = document.createElement('div');
    bubble.className = 'cn-bubble';
    bubble.setAttribute('data-variant', style === 'compact' ? 'ghost' : 'default');

    if (m.kind === 'approval_card') {
      const aprId = (m.body_json && m.body_json.approval_id) || '22222222-2222-4222-8222-222222222222';
      const aprStatus = (m.body_json && m.body_json.status) || 'pending';
      const card = document.createElement('div');
      card.setAttribute('data-testid', 'approval-card-' + aprId);
      card.setAttribute('data-approval-status', aprStatus);
      const txt = document.createElement('span');
      txt.textContent = m.body_text + ' [' + aprStatus + '] ';
      card.appendChild(txt);
      const btn = document.createElement('button');
      btn.setAttribute('data-testid', 'approve-btn-' + aprId);
      btn.textContent = 'Approve';
      btn.onclick = () => approveCard(aprId, m);
      card.appendChild(btn);
      bubble.appendChild(card);
    } else if (m.kind !== 'text' && m.kind !== 'system' && m.kind !== 'work_card' && m.kind !== 'agent_report' && m.kind !== 'p2p_file_receipt') {
      const fb = document.createElement('div');
      fb.setAttribute('data-testid', 'unknown-kind-fallback');
      fb.textContent = '[Unsupported message kind: ' + m.kind + '] ' + (m.body_text || '');
      bubble.appendChild(fb);
    } else {
      const p = document.createElement('span');
      p.textContent = m.body_text;
      bubble.appendChild(p);
    }

    const threadBtn = document.createElement('button');
    threadBtn.setAttribute('data-testid', 'open-thread-' + m.id);
    threadBtn.style.marginLeft = '8px';
    threadBtn.style.fontSize = '11px';
    threadBtn.textContent = 'Thread (' + (m.reply_count || 0) + ')';
    threadBtn.onclick = () => openThread(m.id);
    bubble.appendChild(threadBtn);

    row.appendChild(bubble);
    list.appendChild(row);
  }
  list.scrollTop = prevScroll;
}

async function approveCard(aprId, msg) {
  const res = await fetch('/api/v1/approvals/' + aprId + '/decision', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ decision: 'approved', scope: 'once', reason: 'Approved in UI' })
  });
  if (res.ok) {
    msg.body_json = Object.assign({}, msg.body_json || {}, { status: 'approved' });
    renderMessages();
  }
}

async function loadChannel(cid, targetConvId) {
  const chRes = await fetch('/api/v1/channels/' + cid + '/channel');
  const ch = await chRes.json();

  const readonlyBanner = document.getElementById('readonly-banner');
  readonlyBanner.style.display = ch.readonly_expired ? 'block' : 'none';
  document.getElementById('composer-input').disabled = Boolean(ch.readonly_expired);
  document.getElementById('composer-send').disabled = Boolean(ch.readonly_expired);
  document.getElementById('work-create-btn').disabled = Boolean(ch.readonly_expired);
  document.getElementById('offline-cache-badge').style.display = ch.online === false ? 'block' : 'none';

  const convRes = await fetch('/api/v1/channels/' + cid + '/conversations');
  const convData = await convRes.json();
  const convBox = document.getElementById('conv-items');
  convBox.innerHTML = '';
  for (const c of convData.items || []) {
    const b = document.createElement('button');
    b.setAttribute('data-testid', 'conv-item-' + c.id);
    b.textContent = c.name + (c.unread_count ? ' (' + c.unread_count + ')' : '');
    b.onclick = () => loadConversation(cid, c.id);
    convBox.appendChild(b);
  }
  const workEntry = document.getElementById('work-center-entry');
  const agentDrawer = document.getElementById('agent-profile-drawer');
  if (ch.role === 'guest') {
    if (workEntry.dataset.origHtml === undefined) workEntry.dataset.origHtml = workEntry.innerHTML;
    if (agentDrawer.dataset.origHtml === undefined) agentDrawer.dataset.origHtml = agentDrawer.innerHTML;
    workEntry.innerHTML = '';
    workEntry.style.display = 'none';
    agentDrawer.innerHTML = '';
    agentDrawer.style.display = 'none';
  } else {
    if (workEntry.dataset.origHtml !== undefined) workEntry.innerHTML = workEntry.dataset.origHtml;
    if (agentDrawer.dataset.origHtml !== undefined) agentDrawer.innerHTML = agentDrawer.dataset.origHtml;
    workEntry.style.display = 'block';
    agentDrawer.style.display = 'block';
  }

  const firstConv = targetConvId || (convData.items && convData.items[0] && convData.items[0].id) || 'cnv_general';
  const style = getEffectiveStyle(cid, ch.local_chat_style_override || ch.default_chat_style);
  document.getElementById('message-stream-view').setAttribute('data-chat-style', style);
  document.getElementById('style-label').textContent = style;
  await loadConversation(cid, firstConv);
  window.__state.channelMeta = ch;
  window.__state.space = cid;
}

async function loadConversation(cid, convId) {
  window.__state.convId = convId;
  document.getElementById('stream-title').textContent = convId;
  const res = await fetch('/api/v1/channels/' + cid + '/conversations/' + convId + '/messages');
  const data = await res.json();
  const seenSeq = new Set();
  const seenCmsg = new Set();
  const deduped = [];
  for (const m of data.items || []) {
    if (seenSeq.has(m.seq)) continue;
    if (m.client_msg_id && seenCmsg.has(m.client_msg_id)) continue;
    seenSeq.add(m.seq);
    if (m.client_msg_id) seenCmsg.add(m.client_msg_id);
    deduped.push(m);
  }
  window.__state.messages = deduped;
  renderMessages();
}

async function switchSpace(space, targetConvId) {
  window.__state.channelMeta = null;
  if (space === 'home') {
    switchMainView('home');
    await loadHome();
    window.__state.space = space;
  } else {
    switchMainView('chat');
    await loadChannel(space, targetConvId);
  }
}

function switchMainView(view) {
  window.__state.mainView = view;
  document.getElementById('message-stream-view').style.display = view === 'chat' ? 'flex' : 'none';
  document.getElementById('work-center-view').style.display = view === 'work' ? 'block' : 'none';
  document.getElementById('home-view').style.display = view === 'home' ? 'block' : 'none';
  if (view === 'work') loadWorkCenter();
}

function setWorkTab(tab) {
  window.__state.workTab = tab;
  renderWorkCenter();
}

async function loadWorkCenter() {
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  const res = await fetch('/api/v1/channels/' + cid + '/work/views/query');
  const data = await res.json();
  window.__state.workItems = data.items || [];
  renderWorkCenter();
}

function renderWorkCenter() {
  const box = document.getElementById('work-content');
  const filter = (document.querySelector('[data-testid="work-filter-input"]').value || '').trim();
  let items = window.__state.workItems;
  if (filter.startsWith('status:')) {
    const st = filter.slice(7).trim();
    items = items.filter((w) => w.status === st);
  }
  box.innerHTML = '';
  const tab = window.__state.workTab;
  if (tab === 'kanban') {
    const wrap = document.createElement('div');
    wrap.setAttribute('data-testid', 'kanban-board');
    wrap.style.display = 'flex';
    wrap.style.gap = '12px';
    for (const col of ['todo', 'in_progress', 'done']) {
      const cDiv = document.createElement('div');
      cDiv.setAttribute('data-testid', 'kanban-col-' + col);
      cDiv.style.border = '1px solid var(--border-subtle)';
      cDiv.style.padding = '8px';
      cDiv.style.minWidth = '160px';
      const h = document.createElement('h5');
      h.textContent = col;
      cDiv.appendChild(h);
      for (const w of items.filter((x) => x.status === col)) {
        const card = document.createElement('div');
        card.setAttribute('data-testid', 'work-card-' + w.id);
        card.textContent = w.title + (w.scm_badge ? ' [' + w.scm_badge + ']' : '');
        cDiv.appendChild(card);
      }
      wrap.appendChild(cDiv);
    }
    box.appendChild(wrap);
  } else if (tab === 'gantt') {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('data-testid', 'gantt-svg');
    svg.setAttribute('width', '500');
    svg.setAttribute('height', String(Math.max(80, items.length * 40)));
    items.forEach((w, idx) => {
      const rect = document.createElementNS('http://www.w3.org/2000/svg', 'rect');
      rect.setAttribute('data-testid', 'gantt-bar-' + w.id);
      rect.setAttribute('x', String(20 + idx * 40));
      rect.setAttribute('y', String(10 + idx * 35));
      rect.setAttribute('width', '120');
      rect.setAttribute('height', '20');
      rect.setAttribute('fill', '#18181b');
      svg.appendChild(rect);
    });
    const pathEl = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    pathEl.setAttribute('data-testid', 'gantt-dep-edge');
    pathEl.setAttribute('d', 'M140 20 L180 55');
    pathEl.setAttribute('stroke', '#888');
    svg.appendChild(pathEl);
    box.appendChild(svg);
  } else {
    const tbl = document.createElement('table');
    tbl.setAttribute('data-testid', 'work-table');
    for (const w of items) {
      const tr = document.createElement('tr');
      tr.setAttribute('data-testid', 'work-row-' + w.id);
      const td1 = document.createElement('td');
      td1.textContent = w.title;
      const td2 = document.createElement('td');
      td2.textContent = w.status;
      tr.appendChild(td1);
      tr.appendChild(td2);
      tbl.appendChild(tr);
    }
    box.appendChild(tbl);
  }
}

async function createWorkItem() {
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  await fetch('/api/v1/channels/' + cid + '/work/items', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ title: 'UI Created Task' })
  });
  await loadWorkCenter();
}

async function sendComposerMessage() {
  const input = document.getElementById('composer-input');
  const text = input.value;
  if (!text) return;
  input.value = '';
  const cmsgId = 'cmsg_' + Math.random().toString(36).slice(2, 10);
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  const chMeta = window.__state.channelMeta;
  const canWsSend = worker && (!chMeta || (chMeta.online !== false && !chMeta.readonly_expired));
  if (canWsSend) {
    worker.postMessage({ type: 'send_im', conversation_id: window.__state.convId, client_msg_id: cmsgId, body_text: text });
  }
  const res = await fetch('/api/v1/channels/' + cid + '/conversations/' + window.__state.convId + '/messages', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ client_msg_id: cmsgId, body_text: text })
  });
  if (res.status === 202) {
    window.__state.outboxPendingCount += 1;
    const badge = document.querySelector('[data-testid="outbox-pending-badge"]');
    badge.style.display = 'inline-block';
    badge.textContent = window.__state.outboxPendingCount + ' pending';
  }
  await loadConversation(cid, window.__state.convId);
}

async function compileNlPerms() {
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  const instruction = document.getElementById('nl-perm-input').value;
  const res = await fetch('/api/v1/channels/' + cid + '/permissions/compile-nl', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ instruction })
  });
  const data = await res.json();
  window.__state.proposedGrants = data.proposed_grants;
  const box = document.getElementById('perm-diff-list');
  box.innerHTML = '';
  for (const d of data.diff_entries || []) {
    const div = document.createElement('div');
    div.setAttribute('data-testid', 'perm-diff-entry');
    div.className = d.kind === 'add_deny' ? 'perm-diff-deny' : 'perm-diff-add';
    div.textContent = d.label;
    box.appendChild(div);
  }
  document.querySelector('[data-testid="perm-confirm-btn"]').style.display = 'inline-block';
  document.querySelector('[data-testid="perm-cancel-btn"]').style.display = 'inline-block';
}

async function confirmNlPerms() {
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  await fetch('/api/v1/channels/' + cid + '/permissions/grants', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(window.__state.proposedGrants || {})
  });
  cancelNlPerms();
}

function cancelNlPerms() {
  window.__state.proposedGrants = null;
  document.getElementById('perm-diff-list').innerHTML = '';
  document.querySelector('[data-testid="perm-confirm-btn"]').style.display = 'none';
  document.querySelector('[data-testid="perm-cancel-btn"]').style.display = 'none';
}

async function openThread(rootMsgId) {
  window.__state.activeThreadRootId = rootMsgId;
  document.getElementById('thread-drawer').style.display = 'block';
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  const res = await fetch('/api/v1/channels/' + cid + '/conversations/' + window.__state.convId + '/threads/' + rootMsgId);
  const data = await res.json();
  const box = document.getElementById('thread-replies');
  box.innerHTML = '';
  for (const r of data.replies || []) {
    const div = document.createElement('div');
    div.setAttribute('data-testid', 'thread-reply-item');
    div.textContent = r.author_name + ': ' + r.body_text;
    box.appendChild(div);
  }
}

async function sendThreadReply() {
  const rootMsgId = window.__state.activeThreadRootId;
  if (!rootMsgId) return;
  const input = document.getElementById('thread-reply-input');
  const cid = window.__state.space === 'home' ? 'chn_alpha' : window.__state.space;
  await fetch('/api/v1/channels/' + cid + '/conversations/' + window.__state.convId + '/threads/' + rootMsgId, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ body_text: input.value })
  });
  input.value = '';
  // Refresh the message list FIRST: the row's "Thread (N)" counter lives there and is
  // rebuilt by renderMessages(). Re-rendering the drawer first would expose a window
  // where the drawer already shows the new reply while the row counter is still stale.
  await loadConversation(cid, window.__state.convId);
  await openThread(rootMsgId);
}

function setHomeTab(tab) {
  window.__state.homeTab = tab;
  loadHome();
}

async function loadHome() {
  const inboxRes = await fetch('/local/v1/today-inbox');
  const inbox = await inboxRes.json();
  window.__state.todayInbox = inbox;
  const totalCount = (inbox.mentions || []).length + (inbox.pending_approvals || []).length + (inbox.due_today_tasks || []).length;
  document.querySelector('[data-testid="home-badge"]').textContent = String(totalCount);

  const deg = document.getElementById('degraded-channels-banner');
  if ((inbox.degraded_channels || []).length > 0) {
    deg.style.display = 'block';
    deg.textContent = 'Reconnecting offline channels: ' + inbox.degraded_channels.join(', ');
  } else {
    deg.style.display = 'none';
  }

  const box = document.getElementById('home-content');
  box.innerHTML = '';
  if (window.__state.homeTab === 'today') {
    const allItems = [
      ...(inbox.mentions || []),
      ...(inbox.pending_approvals || []),
      ...(inbox.due_today_tasks || [])
    ];
    if (allItems.length === 0) {
      const empty = document.createElement('div');
      empty.setAttribute('data-testid', 'today-empty');
      empty.textContent = 'All caught up! 0 mentions, 0 approvals, 0 due tasks.';
      box.appendChild(empty);
      return;
    }
    for (const item of allItems) {
      const btn = document.createElement('button');
      btn.setAttribute('data-testid', 'today-item-' + item.id);
      btn.style.display = 'block';
      btn.style.marginBottom = '6px';
      btn.textContent = '[' + item.kind + '] ' + item.channel_id + ': ' + item.title + ' - ' + item.preview_text;
      btn.onclick = () => jumpFromToday(item);
      box.appendChild(btn);
    }
  } else if (window.__state.homeTab === 'friends') {
    const fRes = await fetch('/api/v1/friends');
    const fData = await fRes.json();
    if ((fData.pending_requests || []).length === 0 && (fData.friends || []).length === 0) {
      const empty = document.createElement('div');
      empty.setAttribute('data-testid', 'friends-empty');
      empty.textContent = 'No friends yet.';
      box.appendChild(empty);
    }
    for (const req of fData.pending_requests || []) {
      const row = document.createElement('div');
      row.textContent = 'Pending request: ' + req.display_name + ' ';
      const acc = document.createElement('button');
      acc.setAttribute('data-testid', 'accept-friend-' + req.id);
      acc.textContent = 'Accept';
      acc.onclick = async () => {
        await fetch('/api/v1/friends/requests/' + req.id, {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ action: 'accept' })
        });
        await loadHome();
      };
      row.appendChild(acc);
      box.appendChild(row);
    }
    for (const fr of fData.friends || []) {
      const div = document.createElement('div');
      div.setAttribute('data-testid', 'friend-row-' + fr.user_id);
      div.textContent = 'Friend: ' + fr.display_name;
      box.appendChild(div);
    }
    const dmList = document.createElement('div');
    dmList.setAttribute('data-testid', 'dm-messages');
    const dmRes = await fetch('/api/v1/dms/dmc_alice/messages');
    const dmData = await dmRes.json();
    for (const dm of dmData.items || []) {
      const p = document.createElement('div');
      p.setAttribute('data-testid', 'dm-msg-' + dm.kind);
      p.textContent = dm.author_name + ': ' + dm.body_text;
      dmList.appendChild(p);
    }
    box.appendChild(dmList);
    const dmIn = document.createElement('input');
    dmIn.setAttribute('data-testid', 'dm-input');
    const dmSend = document.createElement('button');
    dmSend.setAttribute('data-testid', 'dm-send-btn');
    dmSend.textContent = 'Send DM';
    dmSend.onclick = async () => {
      await fetch('/api/v1/dms/dmc_alice/messages', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ body_text: dmIn.value })
      });
      await loadHome();
    };
    box.appendChild(dmIn);
    box.appendChild(dmSend);
  } else {
    const searchRow = document.createElement('div');
    const qIn = document.createElement('input');
    qIn.setAttribute('data-testid', 'discovery-search-input');
    qIn.value = window.__state.discoveryQuery;
    const qBtn = document.createElement('button');
    qBtn.setAttribute('data-testid', 'discovery-search-btn');
    qBtn.textContent = 'Search';
    qBtn.onclick = () => {
      window.__state.discoveryQuery = qIn.value;
      window.__state.discoveryCursor = null;
      loadHome();
    };
    searchRow.appendChild(qIn);
    searchRow.appendChild(qBtn);
    box.appendChild(searchRow);

    const url = '/api/v1/directory/public?q=' + encodeURIComponent(window.__state.discoveryQuery) + '&kind=' + encodeURIComponent(window.__state.discoveryKind) + (window.__state.discoveryCursor ? '&cursor=' + encodeURIComponent(window.__state.discoveryCursor) : '');
    const dRes = await fetch(url);
    const dData = await dRes.json();
    const channels = dData.channels || [];
    const agents = dData.agents || [];
    if (channels.length === 0 && agents.length === 0) {
      const empty = document.createElement('div');
      empty.setAttribute('data-testid', 'discovery-empty');
      empty.textContent = 'No matching channels or agents found.';
      box.appendChild(empty);
    }
    for (const ch of channels) {
      const card = document.createElement('div');
      card.setAttribute('data-testid', 'discovery-channel-card');
      card.textContent = ch.name + ' - ' + ch.description;
      box.appendChild(card);
    }
    for (const ag of agents) {
      const card = document.createElement('div');
      card.setAttribute('data-testid', 'discovery-agent-card');
      card.textContent = ag.display_name + ' (' + ag.slug + ')';
      box.appendChild(card);
    }
  }
}

async function jumpFromToday(item) {
  await switchSpace(item.channel_id, item.kind === 'work_item' ? undefined : item.conversation_id);
  if (item.kind === 'work_item') {
    switchMainView('work');
  }
}

function initWasmWorker() {
  fetch('/_framework/dotnet.js').then(r => {
    if (!r.ok) throw new Error('missing_framework_boot');
    const proto = location.protocol === 'https:' ? 'wss://' : 'ws://';
    worker = new Worker('/_framework/denv-wasm-worker.mjs', { type: 'module' });
    worker.onmessage = (ev) => {
      const msg = ev.data || {};
      window.__state.workerEvents.push(msg);
      if (msg.type === 'worker.ready') {
        window.__state.workerReady = true;
        window.__state.opfsSupported = Boolean(msg.opfsSupported);
        document.getElementById('worker-status').textContent = 'worker:ready';
      } else if (msg.type === 'ws.hello_ok') {
        document.getElementById('worker-status').textContent = 'worker:ws_connected';
      } else if (msg.type === 'ws.auth_error') {
        document.getElementById('auth-error-banner').style.display = 'block';
      } else if (msg.type === 'worker.error') {
        window.__state.workerErrors.push(msg);
      } else if (msg.type === 'im.event') {
        const exists = window.__state.messages.some(
          (x) => x.seq === msg.message.seq || (x.client_msg_id && x.client_msg_id === msg.message.client_msg_id)
        );
        if (!exists) {
          window.__state.messages.push(msg.message);
          renderMessages();
        }
      }
    };
    const token = new URLSearchParams(location.search).get('token') || 'valid';
    worker.postMessage({ type: 'init', wsUrl: proto + location.host + '/ws/v1', token, localSeq: 0 });
  }).catch((err) => {
    window.__state.workerErrors.push({ code: 'missing_framework', message: String(err) });
    document.getElementById('worker-status').textContent = 'worker:missing_framework';
  });
}

(async () => {
  initWasmWorker();
  await loadChannel('chn_alpha');
  const inboxRes = await fetch('/local/v1/today-inbox');
  if (inboxRes.ok) {
    const inbox = await inboxRes.json();
    const total = (inbox.mentions || []).length + (inbox.pending_approvals || []).length + (inbox.due_today_tasks || []).length;
    document.querySelector('[data-testid="home-badge"]').textContent = String(total);
  }
})();
</script>
</body>
</html>`;

  const upsertAlphaMessage = (
    convId: string,
    clientMsgId: string,
    bodyText: string,
  ): { msg: DaemonMessage; deduplicated: boolean } => {
    const existing = chAlphaMsgs.find(
      (m) => m.conversation_id === convId && m.client_msg_id === clientMsgId,
    );
    if (existing) {
      return { msg: existing, deduplicated: true };
    }
    const nextSeq = chAlphaMsgs.reduce((acc, m) => Math.max(acc, m.seq), 0) + 1;
    const msg: DaemonMessage = {
      id: `msg_${crypto.randomBytes(4).toString('hex')}`,
      channel_id: 'chn_alpha',
      conversation_id: convId,
      seq: nextSeq,
      client_msg_id: clientMsgId,
      kind: 'text',
      author_id: 'usr_self',
      author_name: 'Me',
      author_kind: 'user',
      body_text: bodyText,
      created_at: Date.now(),
    };
    chAlphaMsgs.push(msg);
    return { msg, deduplicated: false };
  };

  const server = Bun.serve<{ clientSeq: number }>({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req, srv) {
      const url = new URL(req.url);
      const p = url.pathname;

      if (p === '/ws/v1') {
        const upgraded = srv.upgrade(req, { data: { clientSeq: 0 } });
        if (upgraded) return undefined;
        return problemJson(400, 'ws_upgrade_failed', 'Upgrade failed');
      }
      if (req.method === 'GET' && p === '/') {
        return new Response(indexHtml, { status: 200, headers: { 'Content-Type': 'text/html; charset=utf-8' } });
      }
      if (req.method === 'GET' && p === '/favicon.ico') {
        return new Response(null, { status: 204 });
      }
      if (req.method === 'POST' && p === '/__test/push-bad-frames-and-drop') {
        handle.pushBadMagicFrame();
        handle.pushTruncatedFrame();
        handle.dropAllWsClients();
        return jsonResp(200, { ok: true });
      }
      if (req.method === 'POST' && p === '/__test/push-live-msg') {
        const body = (await readJsonBody(req)) as unknown as DaemonMessage | null;
        if (body) handle.pushLiveWireMessage(body);
        return jsonResp(200, { ok: true });
      }
      if (req.method === 'POST' && p === '/__test/drop-ws') {
        handle.dropAllWsClients();
        return jsonResp(200, { ok: true });
      }
      if (req.method === 'GET' && p === '/manifest.webmanifest') {
        return jsonResp(200, {
          name: 'TinadecDenv',
          short_name: 'TinadecDenv',
          start_url: '/',
          display: 'standalone',
        });
      }
      if (req.method === 'GET' && p === '/_framework/dotnet.js') {
        if (opts.missingFramework) {
          return problemJson(404, 'missing_framework', '_framework/dotnet.js not built');
        }
        const mockDotnetConfig = {
          mainAssemblyName: 'TinadecDenv.WasmWorker',
          resources: {
            wasmNative: [{ name: 'dotnet.native.wasm' }],
            jsModuleNative: [{ name: 'dotnet.native.js' }],
            jsModuleRuntime: [{ name: 'dotnet.runtime.js' }],
            coreAssembly: [{ name: 'TinadecDenv.WasmWorker.wasm' }],
          },
        };
        return new Response(
          `/*json-start*/${JSON.stringify(mockDotnetConfig)}/*json-end*/\nexport const dotnet = { mock: true };\n`,
          {
            status: 200,
            headers: { 'Content-Type': 'application/javascript; charset=utf-8' },
          },
        );
      }
      if (req.method === 'GET' && p === '/_framework/denv-wasm-worker.mjs') {
        if (opts.missingFramework) {
          return problemJson(404, 'missing_framework', 'denv-wasm-worker.mjs missing');
        }
        return new Response(workerJs, {
          status: 200,
          headers: { 'Content-Type': 'application/javascript; charset=utf-8' },
        });
      }

      // Proxy /local/v1/today-inbox
      if (req.method === 'GET' && p === '/local/v1/today-inbox') {
        if (opts.daemon) {
          const r = await opts.daemon.authedClient.request('GET', '/local/v1/today-inbox');
          return jsonResp(r.status, r.body);
        }
        if (opts.emptyToday) {
          return jsonResp(200, { mentions: [], pending_approvals: [], due_today_tasks: [], updated_at: Date.now(), degraded_channels: [] });
        }
        const degraded: string[] = [];
        if (!chBetaOnline.val) degraded.push('chn_beta');
        return jsonResp(200, {
          mentions: [
            {
              id: 'm_a1',
              channel_id: 'chn_alpha',
              channel_name: 'Alpha Engineering',
              kind: 'mention',
              title: 'Mention in Alpha',
              preview_text: '@me Check the Kanban board',
              conversation_id: 'cnv_general',
              message_id: 'msg_u1',
              created_at: now - 120_000,
            },
            ...(chBetaOnline.val
              ? [
                  {
                    id: 'm_b1',
                    channel_id: 'chn_beta',
                    channel_name: 'Beta Release Ops',
                    kind: 'mention',
                    title: 'Mention in Beta',
                    preview_text: '@me Beta verification scheduled today',
                    conversation_id: 'cnv_release',
                    message_id: 'msg_b1',
                    created_at: now - 60_000,
                  },
                ]
              : [
                  {
                    id: 'm_b1_cached',
                    channel_id: 'chn_beta',
                    channel_name: 'Beta Release Ops',
                    kind: 'mention',
                    title: 'Cached Mention in Beta',
                    preview_text: '@me Cached offline preview',
                    conversation_id: 'cnv_release',
                    created_at: now - 60_000,
                  },
                ]),
          ],
          pending_approvals: [
            {
              id: 'apr_today_1',
              channel_id: 'chn_alpha',
              channel_name: 'Alpha Engineering',
              kind: 'approval',
              title: 'Approve fs.write',
              preview_text: 'src/config.ts',
              approval_id: '22222222-2222-4222-8222-222222222222',
              created_at: now - 30_000,
            },
          ],
          due_today_tasks: [
            {
              id: 'wrk_today_1',
              channel_id: 'chn_alpha',
              channel_name: 'Alpha Engineering',
              kind: 'work_item',
              title: 'Wire NativeAOT LocalApi',
              preview_text: 'in_progress',
              work_item_id: 'wrk_a1',
              due_at: now + 3_600_000,
              created_at: now - 3_600_000,
            },
          ],
          updated_at: Date.now(),
          degraded_channels: degraded,
        });
      }

      // Friends / DMs / Directory
      if (req.method === 'GET' && p === '/api/v1/friends') {
        if (opts.emptyToday) return jsonResp(200, { pending_requests: [], friends: [] });
        return jsonResp(200, {
          pending_requests: friendsState.pendingRequests,
          friends: friendsState.friends.filter((f) => !friendsState.blocked.includes(f.user_id)),
        });
      }

      const frPutMatch = p.match(/^\/api\/v1\/friends\/requests\/([^/]+)$/);
      if (req.method === 'PUT' && frPutMatch) {
        const id = frPutMatch[1]!;
        const idx = friendsState.pendingRequests.findIndex((x) => x.id === id);
        if (idx >= 0) {
          const [reqItem] = friendsState.pendingRequests.splice(idx, 1);
          if (reqItem) {
            friendsState.friends.push({ user_id: reqItem.from_user_id, display_name: reqItem.display_name, status: 'accepted' });
          }
        }
        return jsonResp(200, { id, status: 'accepted' });
      }

      const dmMsgMatch = p.match(/^\/api\/v1\/dms\/([^/]+)\/messages$/);
      if (dmMsgMatch) {
        const dmId = dmMsgMatch[1]!;
        if (dmId.includes('mallory')) {
          return problemJson(403, 'user_blocked', 'Cannot DM blocked user');
        }
        if (req.method === 'GET') {
          return jsonResp(200, { items: friendsState.dmMessages });
        }
        if (req.method === 'POST') {
          const body = await readJsonBody(req);
          const cmsgId =
            typeof body?.client_msg_id === 'string' && body.client_msg_id.length > 0
              ? body.client_msg_id
              : `cmsg_${crypto.randomUUID()}`;
          const existingDm = friendsState.dmMessages.find(
            (m) => m.dm_id === dmId && m.client_msg_id === cmsgId,
          );
          if (existingDm) {
            return jsonResp(200, { ...existingDm, deduplicated: true });
          }
          const msg = {
            id: `dmm_${crypto.randomBytes(4).toString('hex')}`,
            dm_id: dmId,
            seq: friendsState.dmMessages.length + 1,
            client_msg_id: cmsgId,
            kind: 'text',
            author_id: 'usr_self',
            author_name: 'Me',
            body_text: String(body?.body_text ?? ''),
            created_at: Date.now(),
          };
          friendsState.dmMessages.push(msg);
          return jsonResp(201, msg);
        }
      }

      if (req.method === 'GET' && p === '/api/v1/directory/public') {
        const q = (url.searchParams.get('q') || '').toLowerCase();
        const kind = url.searchParams.get('kind') || 'all';
        const matchedChannels =
          kind === 'agent'
            ? []
            : publicChannels.filter(
                (c) => c.is_public_listed && (!q || c.name.toLowerCase().includes(q) || c.description.toLowerCase().includes(q)),
              );
        const matchedAgents =
          kind === 'channel'
            ? []
            : publicAgents.filter((a) => !q || a.display_name.toLowerCase().includes(q) || a.slug.toLowerCase().includes(q));
        return jsonResp(200, {
          channels: matchedChannels,
          agents: matchedAgents,
          next_cursor: null,
        });
      }

      // Channel routes
      const chMatch = p.match(/^\/api\/v1\/channels\/([^/]+)(\/.*)?$/);
      if (chMatch) {
        const cid = chMatch[1]!;
        const rest = chMatch[2] || '/channel';
        const isAlpha = cid === 'chn_alpha';
        const isGuest = isAlpha && chAlphaRole.val === 'guest';
        const whitelist = new Set(chAlphaRole.whitelist);

        if (req.method === 'GET' && rest === '/channel') {
          return jsonResp(200, {
            id: cid,
            name: isAlpha ? 'Alpha Engineering' : 'Beta Release Ops',
            default_chat_style: opts.compactDefault ? 'compact' : isAlpha ? 'bubble' : 'compact',
            readonly_expired: isAlpha ? chAlphaReadonly.val : false,
            online: isAlpha ? chAlphaOnline.val : chBetaOnline.val,
            role: isAlpha ? chAlphaRole.val : 'member',
          });
        }
        if (req.method === 'PATCH' && rest === '/channel') {
          return jsonResp(200, { ok: true });
        }
        if (req.method === 'GET' && rest === '/conversations') {
          const allConvs = isAlpha
            ? [
                { id: 'cnv_general', name: 'general', unread_count: 1 },
                { id: 'cnv_internal', name: 'internal-ops', unread_count: 2 },
              ]
            : [{ id: 'cnv_release', name: 'release-gate', unread_count: 1 }];
          return jsonResp(200, { items: allConvs.filter((c) => !isGuest || whitelist.has(c.id)) });
        }
        const msgMatch = rest.match(/^\/conversations\/([^/]+)\/messages$/);
        if (msgMatch) {
          const convId = msgMatch[1]!;
          if (isGuest && !whitelist.has(convId)) {
            return problemJson(403, 'guest_visibility_denied', 'Guest cannot access unlisted conversation');
          }
          if (req.method === 'GET') {
            if (!isAlpha) {
              return jsonResp(200, {
                items: [
                  {
                    id: 'msg_b1',
                    channel_id: 'chn_beta',
                    conversation_id: 'cnv_release',
                    seq: 1,
                    client_msg_id: 'cmsg_b1',
                    kind: 'text',
                    author_id: 'usr_bob',
                    author_name: 'Bob',
                    author_kind: 'user',
                    body_text: '@me Beta verification scheduled today',
                    created_at: now - 60_000,
                  },
                ],
              });
            }
            return jsonResp(200, { items: chAlphaMsgs.filter((m) => m.conversation_id === convId) });
          }
          if (req.method === 'POST') {
            if (isAlpha && chAlphaReadonly.val) {
              return problemJson(403, 'readonly_expired', 'Channel is read-only expired');
            }
            const body = await readJsonBody(req);
            if (isAlpha && !chAlphaOnline.val) {
              return jsonResp(202, { queued: true, outbox: { state: 'uncertain' } });
            }
            const cmsgId =
              typeof body?.client_msg_id === 'string' && body.client_msg_id.length > 0
                ? body.client_msg_id
                : `cmsg_${crypto.randomUUID()}`;
            if (isAlpha) {
              const { msg, deduplicated } = upsertAlphaMessage(convId, cmsgId, String(body?.body_text ?? ''));
              return jsonResp(deduplicated ? 200 : 201, {
                message: msg,
                ...(deduplicated ? { deduplicated: true } : {}),
              });
            }
            const msg: DaemonMessage = {
              id: `msg_${crypto.randomBytes(4).toString('hex')}`,
              channel_id: cid,
              conversation_id: convId,
              seq: 2,
              client_msg_id: cmsgId,
              kind: 'text',
              author_id: 'usr_self',
              author_name: 'Me',
              author_kind: 'user',
              body_text: String(body?.body_text ?? ''),
              created_at: Date.now(),
            };
            return jsonResp(201, { message: msg });
          }
        }
        const thMatch = rest.match(/^\/conversations\/([^/]+)\/threads\/([^/]+)$/);
        if (thMatch) {
          const convId = thMatch[1]!;
          const rootId = thMatch[2]!;
          if (isGuest && !whitelist.has(convId)) {
            return problemJson(403, 'guest_visibility_denied', 'Guest cannot access unlisted conversation thread');
          }
          if (req.method === 'GET') {
            return jsonResp(200, { replies: threadReplies.get(rootId) ?? [] });
          }
          if (req.method === 'POST') {
            const body = await readJsonBody(req);
            const list = threadReplies.get(rootId) ?? [];
            const cmsgId =
              typeof body?.client_msg_id === 'string' && body.client_msg_id.length > 0
                ? body.client_msg_id
                : `cmsg_${crypto.randomUUID()}`;
            const existingReply = list.find((r) => r.client_msg_id === cmsgId);
            if (existingReply) {
              return jsonResp(200, { reply: existingReply, reply_count: list.length, deduplicated: true });
            }
            list.push({
              id: `msg_${crypto.randomBytes(4).toString('hex')}`,
              channel_id: cid,
              conversation_id: convId,
              seq: list.length + 1,
              client_msg_id: cmsgId,
              kind: 'text',
              author_id: 'usr_self',
              author_name: 'Me',
              author_kind: 'user',
              body_text: String(body?.body_text ?? ''),
              created_at: Date.now(),
            });
            threadReplies.set(rootId, list);
            const root = chAlphaMsgs.find((m) => m.id === rootId);
            if (root) root.reply_count = list.length;
            return jsonResp(201, { reply_count: list.length });
          }
        }
        if (req.method === 'GET' && rest === '/work/views/query') {
          if (isGuest) return jsonResp(200, { items: [] });
          return jsonResp(200, {
            items: [
              { id: 'wrk_1', title: 'Wire NativeAOT LocalApi', status: 'in_progress', scm_badge: 'PR #42 CI:pass' },
              { id: 'wrk_2', title: 'Build Electron Shell', status: 'todo' },
              { id: 'wrk_3', title: 'Generate Contracts', status: 'done' },
            ],
          });
        }
        if (req.method === 'POST' && rest === '/permissions/compile-nl') {
          if (isGuest) {
            return problemJson(403, 'forbidden', 'Guest cannot compile channel permissions');
          }
          const body = await readJsonBody(req);
          const instr = String(body?.instruction ?? '');
          return jsonResp(200, {
            diff_entries: [
              { kind: 'add_allow', action: 'run_test', label: '+ ALLOW run_test' },
              ...(instr.toLowerCase().includes('deny') || instr.includes('禁止')
                ? [{ kind: 'add_deny', action: 'git_push', label: '- DENY git_push' }]
                : []),
            ],
            proposed_grants: {
              denied_actions: instr.toLowerCase().includes('deny') || instr.includes('禁止') ? ['git_push'] : [],
              require_approval_on: ['edit_code'],
            },
          });
        }
        if (req.method === 'PUT' && rest === '/permissions/grants') {
          if (isGuest) {
            return problemJson(403, 'forbidden', 'Guest cannot modify permission grants');
          }
          grantPutCount += 1;
          lastGrants = (await readJsonBody(req)) ?? {};
          return jsonResp(200, { ok: true, grants: lastGrants });
        }
        if (req.method === 'GET' && rest === '/permissions/grants') {
          return jsonResp(200, {
            channel_id: cid,
            grants: lastGrants ?? {
              denied_actions: [],
              require_approval_on: ['edit_code'],
              require_owner_approval_on: ['git_push', 'delete_files'],
            },
          });
        }
      }

      const aprDecMatch = p.match(/^\/api\/v1\/approvals\/([^/]+)\/decision$/);
      if (req.method === 'POST' && aprDecMatch) {
        const aprId = aprDecMatch[1]!;
        if (opts.daemon) {
          const r = await opts.daemon.authedClient.request('POST', '/local/v1/office/approval-decision', {
            body: { approval_id: aprId, decision: 'approved', scope: 'once' },
          });
          return jsonResp(r.status, r.body);
        }
        return jsonResp(200, { id: aprId, status: 'approved', run_scope_released: true });
      }

      return problemJson(404, 'not_found', `Unknown PWA route ${p}`);
    },
    websocket: {
      open(ws) {
        wsClients.add(ws);
      },
      message(ws, message) {
        const bytes =
          typeof message === 'string'
            ? new TextEncoder().encode(message)
            : new Uint8Array(message);
        try {
          const { frame } = decodeFrame(bytes);
          const json = decodeJsonPayload<{ op: string; data: Record<string, unknown> }>(frame);
          if (json.op === 'ctrl.hello') {
            if (wsAuthReject || json.data.token === 'expired' || json.data.token === 'invalid') {
              ws.send(
                encodeJsonFrame(
                  ChannelId.CTRL,
                  'ctrl.error',
                  {
                    code: 'unauthorized',
                    message: 'Expired or invalid token',
                  },
                  { frameType: FrameType.JSON_EVENT, flags: FrameFlags.ERROR, reqId: frame.reqId },
                ),
              );
              return;
            }
            const afterSeq = Number(json.data.after_seq ?? 0);
            ws.data.clientSeq = afterSeq;
            ws.send(
              encodeJsonFrame(
                ChannelId.CTRL,
                'ctrl.hello_ok',
                {
                  user_id: 'usr_self',
                  after_seq: afterSeq,
                },
                { frameType: FrameType.JSON_EVENT, flags: FrameFlags.NONE, reqId: frame.reqId },
              ),
            );
          } else if (json.op === 'im.send') {
            if (chAlphaReadonly.val || !chAlphaOnline.val) {
              if (chAlphaReadonly.val) {
                ws.send(
                  encodeJsonFrame(
                    ChannelId.CTRL,
                    'ctrl.error',
                    {
                      code: 'readonly_expired',
                      message: 'Channel is read-only expired',
                    },
                    { frameType: FrameType.JSON_EVENT, flags: FrameFlags.ERROR, reqId: frame.reqId },
                  ),
                );
              }
              return;
            }
            const convId = String(json.data.conversation_id ?? 'cnv_general');
            const cmsgId =
              typeof json.data.client_msg_id === 'string' && json.data.client_msg_id.length > 0
                ? json.data.client_msg_id
                : `cmsg_${crypto.randomUUID()}`;
            const { msg: newMsg, deduplicated } = upsertAlphaMessage(
              convId,
              cmsgId,
              String(json.data.body_text ?? ''),
            );
            if (!deduplicated) {
              const evFrame = encodeJsonFrame(
                ChannelId.IM,
                'im.event',
                {
                  conversation_id: newMsg.conversation_id,
                  message: newMsg,
                },
                { frameType: FrameType.JSON_EVENT, flags: FrameFlags.NONE, reqId: frame.reqId },
              );
              for (const c of wsClients) {
                c.send(evFrame);
              }
            }
          }
        } catch {
          // ignore invalid test frame
        }
      },
      close(ws) {
        wsClients.delete(ws);
      },
    },
  });

  const url = `http://127.0.0.1:${server.port}`;
  const wsUrl = `ws://127.0.0.1:${server.port}/ws/v1`;

  const handle: MockPwaUiServer = {
    url,
    wsUrl,
    getGrantPutCount: () => grantPutCount,
    getLastGrants: () => lastGrants,
    setChannelReadonly(_cid, readonly) {
      chAlphaReadonly.val = readonly;
    },
    setChannelRole(_cid, role, guestWhitelist) {
      chAlphaRole.val = role;
      if (guestWhitelist) chAlphaRole.whitelist = guestWhitelist;
    },
    setChannelOnline(cid, online) {
      if (cid === 'chn_alpha') chAlphaOnline.val = online;
      else chBetaOnline.val = online;
    },
    pushLiveWireMessage(msg) {
      const exists = chAlphaMsgs.some(
        (m) =>
          m.conversation_id === msg.conversation_id &&
          (m.seq === msg.seq || (Boolean(msg.client_msg_id) && m.client_msg_id === msg.client_msg_id)),
      );
      if (!exists) {
        chAlphaMsgs.push(msg);
      }
      const evFrame = encodeJsonFrame(
        ChannelId.IM,
        'im.event',
        {
          conversation_id: msg.conversation_id,
          message: msg,
        },
        { frameType: FrameType.JSON_EVENT, flags: FrameFlags.NONE, reqId: 0 },
      );
      for (const c of wsClients) {
        c.send(evFrame);
      }
    },
    pushBadMagicFrame() {
      const bad = encodeFrame({
        magic: 0x45, // wrong magic byte!
        channelId: ChannelId.IM,
        frameType: FrameType.JSON_EVENT,
        flags: FrameFlags.NONE,
        reqId: 99,
        payload: new TextEncoder().encode('{}'),
      });
      for (const c of wsClients) c.send(bad);
    },
    pushTruncatedFrame() {
      const trunc = new Uint8Array([0x44, 0x01, 0x01, 0x01, 0x00]); // < 16B
      for (const c of wsClients) c.send(trunc);
    },
    dropAllWsClients() {
      for (const c of wsClients) {
        c.close(1012, 'simulated drop');
      }
      wsClients.clear();
    },
    setWsAuthReject(reject) {
      wsAuthReject = reject;
    },
    async stop() {
      server.stop(true);
    },
  };
  ctx.onCleanup(() => handle.stop());
  return handle;
}

// ============================================================================
// Node.js Playwright Bridge (_playwright_worker.mjs)
// ============================================================================

export async function runPlaywrightScript<T = unknown>(
  ctx: TestContext,
  opts: {
    mode: 'browser' | 'electron';
    url?: string;
    electronBin?: string;
    electronArgs?: string[];
    env?: Record<string, string>;
    viewport?: { width: number; height: number };
    payload?: Record<string, unknown>;
    timeoutMs?: number;
    allowConsoleErrors?: boolean;
    script: string;
  },
): Promise<T> {
  const workerPath = path.resolve(import.meta.dir, '_playwright_worker.mjs');
  const payloadPath = path.join(ctx.tempDir, `pw_req_${crypto.randomBytes(4).toString('hex')}.json`);
  const timeoutMs = opts.timeoutMs ?? 30_000;

  fs.writeFileSync(
    payloadPath,
    JSON.stringify({
      mode: opts.mode,
      url: opts.url,
      electronBin: opts.electronBin,
      electronArgs: opts.electronArgs,
      env: opts.env,
      viewport: opts.viewport,
      payload: opts.payload,
      timeoutMs,
      channel: ctx.config.playwrightChannel || 'chrome',
      executablePath: ctx.config.playwrightExecutable,
      script: opts.script,
    }),
    'utf8',
  );

  const proc = spawnManaged({
    cmd: ['node', workerPath, payloadPath],
    cwd: path.resolve(ctx.config.repoRoot, 'e2e-tests'),
    sanitizeDotnet: true,
  });
  ctx.onCleanup(() => proc.killTree());

  const exitCode = await proc.exitCode;
  const stdout = proc.stdoutText();
  const stderr = proc.stderrText();

  const marker = '__PW_RESULT__:';
  const markerIdx = stdout.lastIndexOf(marker);
  if (markerIdx < 0) {
    throw new Error(
      `Playwright worker exited (${exitCode}) without result marker.\nSTDOUT:\n${stdout}\nSTDERR:\n${stderr}`,
    );
  }
  const jsonLine = stdout.slice(markerIdx + marker.length).trim().split(/\r?\n/)[0]!;
  const parsed = JSON.parse(jsonLine) as {
    ok: boolean;
    result?: T;
    error?: string;
    stack?: string;
    consoleErrors?: string[];
    pageErrors?: string[];
  };

  if (!parsed.ok) {
    throw new Error(`Playwright script failed: ${parsed.error}\n${parsed.stack || ''}`);
  }
  if (!opts.allowConsoleErrors) {
    if ((parsed.consoleErrors?.length ?? 0) > 0) {
      throw new Error(`Unexpected browser console errors: ${JSON.stringify(parsed.consoleErrors)}`);
    }
    if ((parsed.pageErrors?.length ?? 0) > 0) {
      throw new Error(`Unexpected browser page errors: ${JSON.stringify(parsed.pageErrors)}`);
    }
  }
  return parsed.result as T;
}

// ============================================================================
// Live-Mode Target Resolvers (NEVER silently fall back to mocks)
// ============================================================================

export async function resolveDaemonTarget(
  ctx: TestContext,
  opts: Parameters<typeof startMockDaemonServer>[1] = {},
): Promise<{
  url: string;
  wsUrl: string;
  bearerToken: string;
  authedClient: HttpTestClient;
  unauthedClient: HttpTestClient;
  mock?: MockDaemonServer;
}> {
  if (ctx.mode === 'mock') {
    const mock = await startMockDaemonServer(ctx, opts);
    return {
      url: mock.url,
      wsUrl: mock.wsUrl,
      bearerToken: mock.bearerToken,
      authedClient: mock.authedClient,
      unauthedClient: mock.unauthedClient,
      mock,
    };
  }

  // Live mode: check configured daemonUrl first if token provided
  if (ctx.config.daemonToken) {
    try {
      const res = await fetch(`${ctx.config.daemonUrl}/local/v1/office/status`, {
        headers: { Authorization: `Bearer ${ctx.config.daemonToken}` },
        signal: AbortSignal.timeout(1500),
      });
      if (res.ok) {
        const wsUrl = ctx.config.daemonUrl.replace(/^http/, 'ws') + '/local/ws';
        return {
          url: ctx.config.daemonUrl,
          wsUrl,
          bearerToken: ctx.config.daemonToken,
          authedClient: new HttpTestClient(ctx.config.daemonUrl).withBearer(ctx.config.daemonToken),
          unauthedClient: new HttpTestClient(ctx.config.daemonUrl),
        };
      }
    } catch {
      // fall through to binary spawn
    }
  }

  if (ctx.config.daemonBin && fs.existsSync(ctx.config.daemonBin)) {
    const port = await allocateEphemeralPort();
    const token = `live_dtok_${crypto.randomBytes(12).toString('hex')}`;
    const url = `http://127.0.0.1:${port}`;
    const dataDir = fs.mkdtempSync(path.join(ctx.tempDir, 'daemon_data_'));
    const inboxDir = path.join(dataDir, 'inbox');
    fs.mkdirSync(inboxDir, { recursive: true });
    const cmd = [
      ctx.config.daemonBin,
      '--headless',
      '--port',
      String(port),
      '--data-dir',
      dataDir,
      '--inbox-dir',
      inboxDir,
      '--token',
      token,
    ];
    if (opts.discoveryPath) {
      cmd.push('--discovery-dir', path.dirname(opts.discoveryPath));
    }
    if (opts.coreUrl) {
      cmd.push('--core-url', opts.coreUrl);
    }
    const proc = spawnManaged({
      cmd,
      cwd: dataDir,
      env: {
        DENV_DATA_DIR: dataDir,
        DENV_LOCAL_API_TOKEN: token,
      },
      sanitizeDotnet: true,
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${url}/local/v1/health`, { timeoutMs: 15_000, expectedStatuses: [200, 401] });
    return {
      url,
      wsUrl: `ws://127.0.0.1:${port}/local/ws`,
      bearerToken: token,
      authedClient: new HttpTestClient(url).withBearer(token),
      unauthedClient: new HttpTestClient(url),
    };
  }

  throw new MissingLiveCapabilityError(
    'daemon',
    'denv-clientd binary not built and DENV_DAEMON_URL/DENV_DAEMON_TOKEN not responding',
  );
}

export async function bootstrapLiveSelfhost(
  ctx: TestContext,
  opts: { seedMessages?: number; channelId?: string; channelName?: string } = {},
): Promise<{
  url: string;
  client: HttpTestClient;
  authedClient: HttpTestClient;
  channelTicketJwt: string;
  ticketExpiresAtMs: number;
}> {
  if (ctx.config.selfhostUrl && (!ctx.config.selfhostBin || !fs.existsSync(ctx.config.selfhostBin))) {
    throw new MissingLiveCapabilityError(
      'selfhost',
      'External DENV_SELFHOST_URL cannot be dynamically activated/seeded with ephemeral Official JWKS',
    );
  }
  if (!ctx.config.selfhostBin || !fs.existsSync(ctx.config.selfhostBin)) {
    throw new MissingLiveCapabilityError('selfhost', 'denv-selfhost binary not configured or missing');
  }

  const channelId = opts.channelId ?? 'chn_alpha';
  const channelName = opts.channelName ?? 'Alpha Channel';
  const jwksKey = generateEd25519KeyPair('official_jwks');
  const port = await allocateEphemeralPort();
  const url = `http://127.0.0.1:${port}`;
  const dataDir = fs.mkdtempSync(path.join(ctx.tempDir, 'selfhost_data_'));
  const proc = spawnManaged({
    cmd: [ctx.config.selfhostBin],
    cwd: dataDir,
    env: {
      DENV_LISTEN_ADDR: `127.0.0.1:${port}`,
      DENV_DATA_DIR: dataDir,
      DENV_OFFICIAL_JWKS: JSON.stringify([jwksKey.jwk]),
    },
  });
  ctx.onCleanup(() => proc.killTree());
  await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });

  const nowSec = Math.floor(Date.now() / 1000);
  const expSec = nowSec + 3600;
  const channelTicketJwt = signJwtEdDsa(
    {
      sub: 'usr_owner_01',
      aud: channelId,
      name: 'Owner',
      iat: nowSec,
      exp: expSec,
    },
    jwksKey.privateKeyPem,
    jwksKey.kid,
  );
  const client = new HttpTestClient(url);
  const authedClient = client.withBearer(channelTicketJwt);

  const act = await authedClient.request('POST', '/api/v1/setup/activate', {
    body: {
      mode: 'official_bind',
      channel_id: channelId,
      name: channelName,
    },
  });
  assertEqual(act.status, 200, `Live selfhost setup/activate failed: ${act.rawText}`);

  const seedCount = opts.seedMessages ?? 0;
  for (let i = 1; i <= seedCount; i++) {
    const seedRes = await authedClient.request(
      'POST',
      '/api/v1/conversations/cnv_general/messages',
      {
        body: {
          client_msg_id: `cmsg_seed_${i}_${crypto.randomUUID()}`,
          body_text: `Seed message #${i}`,
        },
      },
    );
    assertEqual(seedRes.status, 201, `Seed message #${i} failed: ${seedRes.rawText}`);
  }

  return {
    url,
    client,
    authedClient,
    channelTicketJwt,
    ticketExpiresAtMs: expSec * 1000,
  };
}

export async function resolveCoreTarget(
  ctx: TestContext,
  opts: Parameters<typeof startMockCoreBridgeServer>[1] = {},
): Promise<{ url: string; client: HttpTestClient; mock?: MockCoreBridgeServer }> {
  if (ctx.mode === 'mock') {
    const mock = await startMockCoreBridgeServer(ctx, opts);
    return { url: mock.url, client: mock.client, mock };
  }

  const hostControlToken = process.env.TINADEC_HOST_CONTROL_TOKEN;
  try {
    const res = await fetch(`${ctx.config.coreUrl}/api/v1/readiness`, {
      headers: hostControlToken ? { 'X-Tinadec-Host-Control': hostControlToken } : undefined,
      signal: AbortSignal.timeout(3000),
    });
    if (res.ok) {
      return {
        url: ctx.config.coreUrl,
        client: hostControlToken
          ? new HttpTestClient(ctx.config.coreUrl).withHeaders({
              'X-Tinadec-Host-Control': hostControlToken,
            })
          : new HttpTestClient(ctx.config.coreUrl),
      };
    }
  } catch {
    // not already running
  }

  if (ctx.config.coreBin && fs.existsSync(ctx.config.coreBin)) {
    const port = await allocateEphemeralPort();
    const url = `http://127.0.0.1:${port}`;
    const coreDataDir = path.join(ctx.tempDir, 'core_data');
    const coreDbPath = path.join(ctx.tempDir, 'core.db');
    fs.mkdirSync(coreDataDir, { recursive: true });
    const proc = spawnManaged({
      cmd: [
        ctx.config.coreBin,
        '--urls',
        url,
        '--TinadecStorage:Enabled=false',
        `--TinadecPersistence:DataRoot=${coreDataDir}`,
        `--TinadecPersistence:Sqlite:DatabasePath=${coreDbPath}`,
      ],
      cwd: ctx.tempDir,
      sanitizeDotnet: true,
    });
    ctx.onCleanup(() => proc.killTree());

    let exitedCode: number | null = null;
    void proc.exitCode.then((code) => {
      exitedCode = code;
    });
    const deadline = Date.now() + 60_000;
    let lastErr: unknown;
    let ready = false;
    while (Date.now() < deadline) {
      if (exitedCode !== null) {
        throw new Error(
          `TinadecCore exited prematurely (code=${exitedCode}) before ${url}/api/v1/readiness became ready: ${proc.stderrText() || proc.stdoutText()}`,
        );
      }
      try {
        const res = await fetch(`${url}/api/v1/readiness`, { signal: AbortSignal.timeout(5000) });
        if (res.status === 200 || res.status === 204) {
          ready = true;
          break;
        }
        lastErr = new Error(`Unexpected status ${res.status} from ${url}/api/v1/readiness`);
      } catch (err) {
        lastErr = err;
      }
      await Bun.sleep(250);
    }
    if (!ready) {
      throw new Error(`Timed out waiting for HTTP readiness at ${url}/api/v1/readiness: ${String(lastErr)}`);
    }

    return { url, client: new HttpTestClient(url) };
  }

  throw new MissingLiveCapabilityError(
    'core',
    `TinadecCore not reachable at ${ctx.config.coreUrl} and binary missing at ${ctx.config.coreBin}`,
  );
}

async function assertRealPwaServed(url: string, onFail?: () => Promise<void> | void): Promise<void> {
  let isPlaceholderOrIncomplete = false;
  let reason = '';
  try {
    const [rootRes, dotnetRes, workerRes] = await Promise.all([
      fetch(`${url}/`, { signal: AbortSignal.timeout(3000) }),
      fetch(`${url}/_framework/dotnet.js`, { signal: AbortSignal.timeout(3000) }),
      fetch(`${url}/_framework/denv-wasm-worker.mjs`, { signal: AbortSignal.timeout(3000) }),
    ]);
    const html = rootRes.ok ? await rootRes.text() : '';
    const hasPlaceholderHtml =
      !rootRes.ok ||
      html.includes('<div id="app">TinadecDenv WebUI</div>') ||
      !/<script\b/i.test(html);
    if (hasPlaceholderHtml) {
      isPlaceholderOrIncomplete = true;
      reason = 'root index.html is M2 placeholder without bundled <script> entry';
    } else if (!dotnetRes.ok || !workerRes.ok) {
      isPlaceholderOrIncomplete = true;
      reason = `missing real .NET 11 WASM worker assets (dotnet.js=${dotnetRes.status}, denv-wasm-worker.mjs=${workerRes.status})`;
    }
  } catch (err) {
    isPlaceholderOrIncomplete = true;
    reason = `PWA readiness probe failed: ${err instanceof Error ? err.message : String(err)}`;
  }
  if (isPlaceholderOrIncomplete) {
    await onFail?.();
    throw new MissingLiveCapabilityError(
      'playwright',
      `Embedded PWA / WASM assets not built yet at ${url} (${reason}; M5 pending)`,
    );
  }
}

export async function resolvePwaUiTarget(
  ctx: TestContext,
  opts: Parameters<typeof startMockPwaUiServer>[1] = {},
): Promise<{ url: string; wsUrl: string; mock?: MockPwaUiServer }> {
  if (ctx.mode === 'mock') {
    const mock = await startMockPwaUiServer(ctx, opts);
    return { url: mock.url, wsUrl: mock.wsUrl, mock };
  }

  if (ctx.config.pwaUrl) {
    await assertRealPwaServed(ctx.config.pwaUrl);
    return {
      url: ctx.config.pwaUrl,
      wsUrl: ctx.config.pwaUrl.replace(/^http/, 'ws') + '/ws/v1',
    };
  }
  if (ctx.config.selfhostUrl) {
    await assertRealPwaServed(ctx.config.selfhostUrl);
    return {
      url: ctx.config.selfhostUrl,
      wsUrl: ctx.config.selfhostUrl.replace(/^http/, 'ws') + '/ws/v1',
    };
  }
  if (ctx.config.selfhostBin && fs.existsSync(ctx.config.selfhostBin)) {
    const port = await allocateEphemeralPort();
    const url = `http://127.0.0.1:${port}`;
    const dataDir = fs.mkdtempSync(path.join(ctx.tempDir, 'pwa_selfhost_'));
    const proc = spawnManaged({
      cmd: [ctx.config.selfhostBin],
      cwd: dataDir,
      env: { DENV_LISTEN_ADDR: `127.0.0.1:${port}`, DENV_DATA_DIR: dataDir },
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });
    await assertRealPwaServed(url, () => proc.killTree());
    return { url, wsUrl: `ws://127.0.0.1:${port}/ws/v1` };
  }

  throw new MissingLiveCapabilityError(
    'playwright',
    'Set DENV_PWA_URL / DENV_SELFHOST_URL or build artifacts/server/denv-selfhost with embedded PWA',
  );
}

export function inspectBuiltDotnetFramework(
  repoRoot: string,
):
  | {
      ok: true;
      frameworkDir: string;
      dotnetJsPath: string;
      workerMjsPath: string;
      mainAssemblyName: string;
      assetNames: string[];
    }
  | { ok: false; reason: string } {
  const frameworkDir = path.join(repoRoot, 'apps', 'client-web', 'public', '_framework');
  const dotnetJsPath = path.join(frameworkDir, 'dotnet.js');
  const workerMjsPath = path.join(frameworkDir, 'denv-wasm-worker.mjs');

  if (!fs.existsSync(dotnetJsPath)) {
    return { ok: false, reason: `Built .NET 11 WASM loader missing: ${dotnetJsPath}` };
  }
  if (!fs.existsSync(workerMjsPath)) {
    return { ok: false, reason: `Built ES module WASM worker missing: ${workerMjsPath}` };
  }

  const dotnetText = fs.readFileSync(dotnetJsPath, 'utf8');
  const startMarker = '/*json-start*/';
  const endMarker = '/*json-end*/';
  const startIdx = dotnetText.indexOf(startMarker);
  const endIdx = dotnetText.indexOf(endMarker, startIdx + startMarker.length);
  if (startIdx < 0 || endIdx < 0) {
    return { ok: false, reason: `dotnet.js missing inline /*json-start*/.../*json-end*/ boot config` };
  }

  let parsed: {
    mainAssemblyName?: string;
    resources?: {
      wasmNative?: Array<{ name?: string }>;
      jsModuleNative?: Array<{ name?: string }>;
      jsModuleRuntime?: Array<{ name?: string }>;
      coreAssembly?: Array<{ name?: string }>;
    };
  };
  try {
    parsed = JSON.parse(dotnetText.slice(startIdx + startMarker.length, endIdx));
  } catch (err) {
    return {
      ok: false,
      reason: `Failed to parse dotnet.js boot config: ${err instanceof Error ? err.message : String(err)}`,
    };
  }

  if (parsed.mainAssemblyName !== 'TinadecDenv.WasmWorker') {
    return {
      ok: false,
      reason: `Expected dotnet.js mainAssemblyName='TinadecDenv.WasmWorker', got ${JSON.stringify(parsed.mainAssemblyName)}`,
    };
  }

  const resources = parsed.resources;
  if (!resources) {
    return { ok: false, reason: 'dotnet.js boot config missing resources block' };
  }

  const requiredGroups = ['wasmNative', 'jsModuleNative', 'jsModuleRuntime', 'coreAssembly'] as const;
  const assetNames: string[] = [];
  for (const group of requiredGroups) {
    const entries = resources[group];
    if (!Array.isArray(entries) || entries.length === 0) {
      return { ok: false, reason: `dotnet.js resources.${group} missing or empty` };
    }
    for (const entry of entries) {
      if (!entry || typeof entry.name !== 'string' || entry.name.length === 0) {
        return { ok: false, reason: `dotnet.js resources.${group} contains invalid entry` };
      }
      const assetPath = path.join(frameworkDir, entry.name);
      if (!fs.existsSync(assetPath)) {
        return { ok: false, reason: `dotnet.js referenced asset missing on disk: ${assetPath}` };
      }
      assetNames.push(entry.name);
    }
  }

  if (!assetNames.some((n) => /^TinadecDenv\.WasmWorker\..*\.wasm$/.test(n))) {
    return { ok: false, reason: 'dotnet.js coreAssembly missing TinadecDenv.WasmWorker.*.wasm' };
  }
  if (!assetNames.some((n) => /^TinadecDenv\.Protocol\..*\.wasm$/.test(n))) {
    return { ok: false, reason: 'dotnet.js coreAssembly missing TinadecDenv.Protocol.*.wasm' };
  }

  return {
    ok: true,
    frameworkDir,
    dotnetJsPath,
    workerMjsPath,
    mainAssemblyName: parsed.mainAssemblyName,
    assetNames,
  };
}

export async function resolveWasmWorkerTarget(
  ctx: TestContext,
): Promise<{ url: string; wsUrl: string; mock?: MockPwaUiServer }> {
  if (ctx.mode === 'mock') {
    return await resolvePwaUiTarget(ctx);
  }

  const inspection = inspectBuiltDotnetFramework(ctx.config.repoRoot);
  if (!inspection.ok) {
    throw new MissingLiveCapabilityError('build_artifacts', inspection.reason);
  }

  const resolvedFrameworkRoot = path.resolve(inspection.frameworkDir);
  const rootWithSep = resolvedFrameworkRoot.endsWith(path.sep)
    ? resolvedFrameworkRoot
    : resolvedFrameworkRoot + path.sep;

  const html =
    '<!doctype html><html><head><meta charset="utf-8"><link rel="icon" href="data:," /><title>TinadecDenv WASM Harness</title></head><body></body></html>';

  const server = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    fetch(req) {
      const url = new URL(req.url);
      if (req.method === 'GET' && url.pathname === '/') {
        return new Response(html, {
          status: 200,
          headers: { 'Content-Type': 'text/html; charset=utf-8' },
        });
      }
      if (req.method === 'GET' && url.pathname === '/favicon.ico') {
        return new Response(null, { status: 204 });
      }
      if (req.method === 'GET' && url.pathname.startsWith('/_framework/')) {
        const rel = decodeURIComponent(url.pathname.slice('/_framework/'.length));
        if (!rel || rel.includes('..') || rel.includes('/') || rel.includes('\\')) {
          return new Response('Forbidden', { status: 403 });
        }
        const filePath = path.resolve(resolvedFrameworkRoot, rel);
        if (!filePath.startsWith(rootWithSep) || !fs.existsSync(filePath)) {
          return new Response('Not Found', { status: 404 });
        }
        const stat = fs.statSync(filePath);
        if (!stat.isFile()) {
          return new Response('Not Found', { status: 404 });
        }
        let contentType = 'application/octet-stream';
        if (filePath.endsWith('.wasm')) {
          contentType = 'application/wasm';
        } else if (filePath.endsWith('.js') || filePath.endsWith('.mjs')) {
          contentType = 'application/javascript; charset=utf-8';
        } else if (filePath.endsWith('.json')) {
          contentType = 'application/json; charset=utf-8';
        }
        return new Response(Bun.file(filePath), {
          status: 200,
          headers: { 'Content-Type': contentType },
        });
      }
      return new Response('Not Found', { status: 404 });
    },
  });
  ctx.onCleanup(() => server.stop(true));

  return {
    url: `http://127.0.0.1:${server.port}`,
    wsUrl: `ws://127.0.0.1:${server.port}/ws/v1`,
  };
}

export async function resolveElectronTarget(ctx: TestContext): Promise<{ electronBin: string }> {
  if (ctx.config.electronBin && fs.existsSync(ctx.config.electronBin)) {
    return { electronBin: ctx.config.electronBin };
  }
  throw new MissingLiveCapabilityError(
    'playwright',
    `Electron binary not built (expected ${ctx.config.electronBin ?? 'apps/client-desktop/dist/win-unpacked/TinadecDenv.exe'})`,
  );
}
