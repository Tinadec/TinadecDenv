/**
 * Typed client for the TinadecDenv ↔ TinadecOffice Deep Office Node Bridge.
 *
 * Architectural invariant: TinadecDenv provides ZERO cloud LLM service. Every AI reply,
 * thinking step, tool call, work-session card, and autonomous recruitment card streams
 * from a user-bound TinadecOffice node over the persistent bridge.
 */

import type {
  ArchiveWorkThreadResponse,
  BoardDocument,
  CanvasOpsRequest,
  CanvasOpsResponse,
  CreateWorkThreadRequest,
  CreateWorkThreadResponse,
  DecideInteractionGateRequest,
  DecideInteractionGateResponse,
  SpaceCatalogResponse,
  WorkThreadsListResponse,
} from './generated/contracts.gen'

export type CompanionRecruitmentMode = 'auto_notify' | 'require_approval' | 'disabled';

export interface OfficePairingCodeDto {
  code: string;
  space_id: string;
  server_url: string;
  ws_url: string;
  expires_at: number;
  created_at: number;
}

export interface SyncedCompanionDto {
  companion_id: string;
  node_id: string;
  node_name?: string;
  host_label?: string;
  space_id: string;
  name: string;
  avatar: string;
  role_summary: string;
  capabilities: string[];
  online: boolean;
  paused: boolean;
  recruitment_mode: CompanionRecruitmentMode;
  sync_enabled: boolean;
  updated_at: number;
}

export interface OfficeNodeDto {
  node_id: string;
  node_name: string;
  host_label: string;
  gateway_url: string;
  space_id: string;
  online: boolean;
  paused: boolean;
  version: string;
  last_seen_at: number;
  created_at: number;
  synced_companion_count: number;
  companions?: SyncedCompanionDto[];
}

export interface RemoteCreateCompanionInput {
  name: string;
  role_summary?: string;
  persona?: string;
  avatar?: string;
  model?: string;
  recruitment_mode?: CompanionRecruitmentMode;
}

export interface DispatchHistoryItem {
  sender_name: string;
  sender_kind: string;
  text: string;
  created_at: number;
}

export interface DispatchToCompanionInput {
  space_id?: string;
  conversation_id: string;
  conversation_kind?: 'dm' | 'group' | 'channel' | 'topic';
  topic_id?: string;
  companion_id: string;
  message_id?: string;
  text: string;
  history?: DispatchHistoryItem[];
}

export interface DispatchResultDto {
  dispatch_id: string;
  node_id: string;
  companion_id: string;
  status: string;
}

export interface WorkSessionCardDto {
  session_id: string;
  title?: string;
  status: string;
  summary?: string;
  payload?: unknown;
}

export interface RecruitmentCardDto {
  event_id: string;
  kind: 'pull' | 'recruit';
  status: 'applied' | 'pending_approval' | 'approved' | 'rejected' | 'undone';
  actor_companion_id: string;
  target_companion_id?: string;
  target_name: string;
  target_avatar?: string;
  role_summary?: string;
  conversation_id?: string;
  topic_id?: string;
  can_undo: boolean;
  created_at?: string;
}

export interface RecruitmentDecisionInput {
  node_id: string;
  companion_id?: string;
  conversation_id?: string;
  action: 'approve' | 'reject' | 'undo';
}

export interface OfficeBridgeEventsTicketDto {
  ticket: string;
  space_id: string;
  expires_at: number;
  events_url: string;
}

export interface LocalOfficeDiscoverDto {
  service: 'tinadec-office';
  version: string;
  host_label: string;
  gateway_url: string;
  companion_count: number;
  bindings_count: number;
  bridge_ready: boolean;
  store_status?: 'ok' | 'binding_store_corrupt' | string;
  store_error?: string | null;
}

export interface OfficeBridgeSSEEvent<T = Record<string, unknown>> {
  event:
    | 'office.node_status'
    | 'office.roster_sync'
    | 'office.chat_thinking'
    | 'office.chat_delta'
    | 'office.chat_work_session'
    | 'office.chat_recruitment'
    | 'office.chat_complete'
    | 'office.chat_error'
    | 'office.group_add_companion'
    | string;
  data: T;
}

export class OfficeBridgeError extends Error {
  readonly status: number;
  readonly code: string;
  readonly details?: Record<string, unknown>;

  constructor(status: number, code: string, message: string, details?: Record<string, unknown>) {
    super(message);
    this.name = 'OfficeBridgeError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

export interface OfficeBridgeClientOptions {
  baseUrl?: string;
  getToken?: () => string | null | undefined;
  getChannelId?: () => string | null | undefined;
  fetchImpl?: typeof fetch;
}

export interface OfficeBridgeClient {
  generatePairingCode(
    input?: { space_id?: string; label?: string; ttl_seconds?: number },
    options?: { admin?: boolean },
  ): Promise<OfficePairingCodeDto>;
  listNodes(options?: {
    space_id?: string;
    include_companions?: boolean;
    admin?: boolean;
  }): Promise<OfficeNodeDto[]>;
  listCompanions(options?: {
    space_id?: string;
    node_id?: string;
    include_offline?: boolean;
    include_disabled?: boolean;
  }): Promise<SyncedCompanionDto[]>;
  createCompanionRemote(
    nodeId: string,
    input: RemoteCreateCompanionInput,
  ): Promise<SyncedCompanionDto>;
  dispatchMessage(input: DispatchToCompanionInput): Promise<DispatchResultDto>;
  decideRecruitment(
    eventId: string,
    input: RecruitmentDecisionInput,
  ): Promise<RecruitmentCardDto>;
  pauseNode(nodeId: string, paused: boolean): Promise<OfficeNodeDto>;
  unbindNode(nodeId: string): Promise<{ ok: boolean; node_id: string }>;
  pauseCompanion(
    nodeId: string,
    companionId: string,
    paused: boolean,
  ): Promise<SyncedCompanionDto>;
  issueEventsTicket(options?: { space_id?: string }): Promise<OfficeBridgeEventsTicketDto>;
  getSpaceCatalog(spaceId: string): Promise<SpaceCatalogResponse>;
  listWorkThreads(
    convId: string,
    options?: { archived?: boolean },
  ): Promise<WorkThreadsListResponse>;
  createWorkThread(
    convId: string,
    input: CreateWorkThreadRequest,
  ): Promise<CreateWorkThreadResponse>;
  archiveWorkThread(convId: string, threadId: string): Promise<ArchiveWorkThreadResponse>;
  unarchiveWorkThread(convId: string, threadId: string): Promise<ArchiveWorkThreadResponse>;
  decideInteractionGate(
    gateId: string,
    input: DecideInteractionGateRequest,
  ): Promise<DecideInteractionGateResponse>;
  getCanvasBoard(boardId: string): Promise<BoardDocument>;
  applyCanvasOps(boardId: string, input: CanvasOpsRequest): Promise<CanvasOpsResponse>;
  subscribeEvents(options: {
    space_id?: string;
    onEvent: (ev: OfficeBridgeSSEEvent) => void;
    onError?: (err: unknown) => void;
    onOpen?: () => void;
  }): () => void;
}

function normalizeBase(baseUrl?: string): string {
  if (!baseUrl) return '';
  return baseUrl.replace(/\/+$/, '');
}

async function parseErrorResponse(resp: Response): Promise<OfficeBridgeError> {
  let code = `http_${resp.status}`;
  let message = resp.statusText || `Request failed (${resp.status})`;
  let details: Record<string, unknown> | undefined;
  try {
    const body = (await resp.json()) as Record<string, unknown>;
    if (typeof body.code === 'string' && body.code) code = body.code;
    if (typeof body.message === 'string' && body.message) message = body.message;
    else if (typeof body.detail === 'string' && body.detail) message = body.detail;
    if (body.details && typeof body.details === 'object') {
      details = body.details as Record<string, unknown>;
    }
  } catch {
    // Non-JSON error body
  }
  return new OfficeBridgeError(resp.status, code, message, details);
}

export function createOfficeBridgeClient(options: OfficeBridgeClientOptions = {}): OfficeBridgeClient {
  const base = normalizeBase(options.baseUrl);
  const fetcher: typeof fetch = options.fetchImpl ?? globalThis.fetch.bind(globalThis);

  function buildHeaders(hasBody: boolean): Record<string, string> {
    const headers: Record<string, string> = {
      Accept: 'application/json',
    };
    if (hasBody) {
      headers['Content-Type'] = 'application/json';
    }
    const token = options.getToken?.();
    if (token) {
      headers['Authorization'] = `Bearer ${token}`;
    }
    const channelId = options.getChannelId?.();
    if (channelId) {
      headers['X-Channel-Id'] = channelId;
    }
    return headers;
  }

  async function requestJSON<T>(method: string, path: string, body?: unknown): Promise<T> {
    const hasBody = body !== undefined;
    const resp = await fetcher(`${base}${path}`, {
      method,
      headers: buildHeaders(hasBody),
      body: hasBody ? JSON.stringify(body) : undefined,
    });
    if (!resp.ok) {
      throw await parseErrorResponse(resp);
    }
    return (await resp.json()) as T;
  }

  return {
    async generatePairingCode(input = {}, opts = {}) {
      const path = opts.admin
        ? '/api/v1/admin/office-bridge/pairing-codes'
        : '/api/v1/office-bridge/pairing-codes';
      return requestJSON<OfficePairingCodeDto>('POST', path, input);
    },

    async listNodes(opts = {}) {
      const params = new URLSearchParams();
      if (opts.space_id) params.set('space_id', opts.space_id);
      if (opts.include_companions) params.set('include_companions', 'true');
      const qs = params.toString() ? `?${params.toString()}` : '';
      const path = opts.admin
        ? `/api/v1/admin/office-bridge/nodes${qs}`
        : `/api/v1/office-bridge/nodes${qs}`;
      const res = await requestJSON<{ items: OfficeNodeDto[] }>('GET', path);
      return Array.isArray(res.items) ? res.items : [];
    },

    async listCompanions(opts = {}) {
      const params = new URLSearchParams();
      if (opts.space_id) params.set('space_id', opts.space_id);
      if (opts.node_id) params.set('node_id', opts.node_id);
      if (opts.include_offline === false) params.set('include_offline', 'false');
      if (opts.include_disabled) params.set('include_disabled', 'true');
      const qs = params.toString() ? `?${params.toString()}` : '';
      const res = await requestJSON<{ items: SyncedCompanionDto[] }>(
        'GET',
        `/api/v1/office-bridge/companions${qs}`,
      );
      return Array.isArray(res.items) ? res.items : [];
    },

    async createCompanionRemote(nodeId, input) {
      const res = await requestJSON<{ companion: SyncedCompanionDto }>(
        'POST',
        `/api/v1/office-bridge/nodes/${encodeURIComponent(nodeId)}/companions`,
        input,
      );
      return res.companion;
    },

    async dispatchMessage(input) {
      return requestJSON<DispatchResultDto>('POST', '/api/v1/office-bridge/dispatch', input);
    },

    async decideRecruitment(eventId, input) {
      const res = await requestJSON<{ ok: boolean; event: RecruitmentCardDto }>(
        'POST',
        `/api/v1/office-bridge/recruitment-events/${encodeURIComponent(eventId)}/decision`,
        input,
      );
      return res.event;
    },

    async pauseNode(nodeId, paused) {
      const res = await requestJSON<{ node: OfficeNodeDto }>(
        'POST',
        `/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}/pause`,
        { paused },
      );
      return res.node;
    },

    async unbindNode(nodeId) {
      return requestJSON<{ ok: boolean; node_id: string }>(
        'DELETE',
        `/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}`,
      );
    },

    async pauseCompanion(nodeId, companionId, paused) {
      const res = await requestJSON<{ companion: SyncedCompanionDto }>(
        'POST',
        `/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}/companions/${encodeURIComponent(companionId)}/pause`,
        { paused },
      );
      return res.companion;
    },

    async issueEventsTicket(opts = {}) {
      return requestJSON<OfficeBridgeEventsTicketDto>(
        'POST',
        '/api/v1/office-bridge/events/ticket',
        opts.space_id ? { space_id: opts.space_id } : {},
      );
    },

    async getSpaceCatalog(spaceId) {
      return requestJSON<SpaceCatalogResponse>(
        'GET',
        `/api/v1/office-bridge/spaces/${encodeURIComponent(spaceId)}/catalog`,
      );
    },

    async listWorkThreads(convId, opts = {}) {
      const qs =
        opts.archived !== undefined ? `?archived=${opts.archived ? 'true' : 'false'}` : '';
      return requestJSON<WorkThreadsListResponse>(
        'GET',
        `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads${qs}`,
      );
    },

    async createWorkThread(convId, input) {
      return requestJSON<CreateWorkThreadResponse>(
        'POST',
        `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads`,
        input,
      );
    },

    async archiveWorkThread(convId, threadId) {
      return requestJSON<ArchiveWorkThreadResponse>(
        'POST',
        `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads/${encodeURIComponent(threadId)}/archive`,
      );
    },

    async unarchiveWorkThread(convId, threadId) {
      return requestJSON<ArchiveWorkThreadResponse>(
        'POST',
        `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads/${encodeURIComponent(threadId)}/unarchive`,
      );
    },

    async decideInteractionGate(gateId, input) {
      return requestJSON<DecideInteractionGateResponse>(
        'POST',
        `/api/v1/office-bridge/gates/${encodeURIComponent(gateId)}/decide`,
        input,
      );
    },

    async getCanvasBoard(boardId) {
      return requestJSON<BoardDocument>(
        'GET',
        `/api/v1/canvas/boards/${encodeURIComponent(boardId)}`,
      );
    },

    async applyCanvasOps(boardId, input) {
      return requestJSON<CanvasOpsResponse>(
        'POST',
        `/api/v1/canvas/boards/${encodeURIComponent(boardId)}/ops`,
        input,
      );
    },

    subscribeEvents(subOpts) {
      let stopped = false;
      let controller: AbortController | null = null;
      let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
      let attempt = 0;

      const connect = async () => {
        if (stopped) return;
        controller = new AbortController();
        const params = new URLSearchParams();
        if (subOpts.space_id) params.set('space_id', subOpts.space_id);
        const qs = params.toString() ? `?${params.toString()}` : '';
        const headers = buildHeaders(false);
        headers['Accept'] = 'text/event-stream';

        try {
          const resp = await fetcher(`${base}/api/v1/office-bridge/events${qs}`, {
            method: 'GET',
            headers,
            signal: controller.signal,
          });
          if (!resp.ok || !resp.body) {
            throw await parseErrorResponse(resp);
          }
          attempt = 0;
          subOpts.onOpen?.();

          const reader = resp.body.getReader();
          const decoder = new TextDecoder();
          let buffer = '';

          while (!stopped) {
            const { value, done } = await reader.read();
            if (done) break;
            buffer += decoder.decode(value, { stream: true });
            const blocks = buffer.split(/\r?\n\r?\n/);
            buffer = blocks.pop() ?? '';
            for (const block of blocks) {
              if (!block.trim()) continue;
              let eventName = 'message';
              const dataLines: string[] = [];
              for (const line of block.split(/\r?\n/)) {
                if (line.startsWith(':')) continue;
                if (line.startsWith('event:')) {
                  eventName = line.slice(6).trim();
                } else if (line.startsWith('data:')) {
                  dataLines.push(line.slice(5).trim());
                }
              }
              if (dataLines.length === 0) continue;
              const raw = dataLines.join('\n');
              try {
                subOpts.onEvent({ event: eventName, data: JSON.parse(raw) });
              } catch {
                subOpts.onEvent({ event: eventName, data: { raw } });
              }
            }
          }
        } catch (err) {
          if (!stopped && (err as { name?: string })?.name !== 'AbortError') {
            subOpts.onError?.(err);
          }
        }

        if (!stopped) {
          attempt += 1;
          const delayMs = Math.min(30_000, 1_000 * Math.pow(2, Math.min(attempt - 1, 5)));
          reconnectTimer = setTimeout(() => {
            void connect();
          }, delayMs);
        }
      };

      void connect();

      return () => {
        stopped = true;
        if (reconnectTimer) {
          clearTimeout(reconnectTimer);
          reconnectTimer = null;
        }
        controller?.abort();
      };
    },
  };
}

/**
 * Probes a local TinadecOffice Gateway (default `http://127.0.0.1:48730`) using its CORS-enabled
 * discovery endpoint so Denv Web can offer 1-click Office node binding.
 */
export async function discoverLocalOfficeGateway(
  gatewayUrl = 'http://127.0.0.1:48730',
  timeoutMs = 2500,
  fetchImpl: typeof fetch = globalThis.fetch.bind(globalThis),
): Promise<LocalOfficeDiscoverDto | null> {
  const base = normalizeBase(gatewayUrl);
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const resp = await fetchImpl(`${base}/api/companions/denv-bridge/discover`, {
      method: 'GET',
      headers: { Accept: 'application/json' },
      signal: controller.signal,
    });
    if (!resp.ok) return null;
    const data = (await resp.json()) as Partial<LocalOfficeDiscoverDto>;
    if (data.service !== 'tinadec-office' || !data.bridge_ready) return null;
    return {
      service: 'tinadec-office',
      version: data.version ?? '0.5.0',
      host_label: data.host_label ?? 'TinadecOffice',
      gateway_url: data.gateway_url ?? base,
      companion_count: typeof data.companion_count === 'number' ? data.companion_count : 0,
      bindings_count: typeof data.bindings_count === 'number' ? data.bindings_count : 0,
      bridge_ready: true,
    };
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Triggers 1-click pairing directly on a discovered local TinadecOffice Gateway.
 */
export async function pairLocalOfficeGateway(
  gatewayUrl: string,
  input: { server_url: string; code: string; node_name?: string; host_label?: string },
  fetchImpl: typeof fetch = globalThis.fetch.bind(globalThis),
): Promise<{ binding: Record<string, unknown> }> {
  const base = normalizeBase(gatewayUrl);
  const resp = await fetchImpl(`${base}/api/companions/denv-bridge/pair`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify(input),
  });
  if (!resp.ok) {
    throw await parseErrorResponse(resp);
  }
  return (await resp.json()) as { binding: Record<string, unknown> };
}
