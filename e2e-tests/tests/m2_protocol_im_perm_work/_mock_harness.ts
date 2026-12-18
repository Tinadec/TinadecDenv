import crypto from 'node:crypto';
import zlib from 'node:zlib';
import type { ServerWebSocket } from 'bun';
import {
  type Ed25519KeyPair,
  generateEd25519KeyPair,
  sha256Hex,
  signJwtEdDsa,
  verifyJwtEdDsa,
} from '../../src/helpers/ed25519.ts';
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

function decompressZstdStrict(payload: Uint8Array): Uint8Array {
  if (payload.byteLength < 4) {
    throw new Error(`Invalid zstd frame: length ${payload.byteLength} < 4 bytes`);
  }
  const isStandardZstd =
    payload[0] === 0x28 &&
    payload[1] === 0xb5 &&
    payload[2] === 0x2f &&
    payload[3] === 0xfd;
  const isSkippableZstd =
    (payload[0]! & 0xf0) === 0x50 &&
    payload[1] === 0x2a &&
    payload[2] === 0x4d &&
    payload[3] === 0x18;
  if (!isStandardZstd && !isSkippableZstd) {
    throw new Error('Invalid zstd frame magic header');
  }
  const zstdOut = zlib.zstdDecompressSync(payload, {
    maxOutputLength: MAX_PAYLOAD_BYTES,
  });
  if (zstdOut.byteLength > MAX_PAYLOAD_BYTES) {
    throw new Error(`Zstd decompressed size ${zstdOut.byteLength} exceeds 4 MiB`);
  }
  const strictOut = Bun.zstdDecompressSync(payload);
  if (strictOut.byteLength > MAX_PAYLOAD_BYTES) {
    throw new Error(`Zstd decompressed size ${strictOut.byteLength} exceeds 4 MiB`);
  }
  if (strictOut.byteLength !== zstdOut.byteLength) {
    throw new Error(
      `Zstd decompression mismatch (zlib=${zstdOut.byteLength}, strict=${strictOut.byteLength})`,
    );
  }
  return new Uint8Array(strictOut);
}

export type M2HostMode = 'selfhost' | 'official_cloud' | 'official_free';
export type BaseRole = 'owner' | 'admin' | 'member' | 'guest';

export interface M2MockOptions {
  hostMode?: M2HostMode;
  authTimeoutMs?: number;
  maxWorkerDevices?: number;
  maxMembers?: number;
  leaseTimeoutSec?: number;
  maxDelegationDepth?: number;
  nowProvider?: () => number;
}

interface MemberRecord {
  user_id: string;
  handle: string;
  display_name: string;
  avatar_url: string;
  base_role: BaseRole;
  role_tag_ids: string[];
  joined_at: number;
}

interface RoleTagRecord {
  id: string;
  channel_id: string;
  name: string;
  color_hex: string;
  permissions: {
    space_admin: string[];
    chat_access: string[];
    work_scm: string[];
    agent_device: string[];
  };
  sort_order: number;
  created_at: number;
}

interface GuestVisibilityRecord {
  user_id: string;
  conversation_ids: string[];
  work_item_ids: string[];
  milestone_ids: string[];
}

interface WorkerDeviceRecord {
  id: string;
  channel_id: string;
  owner_user_id: string;
  display_name: string;
  os_platform: string;
  role_labels: string[];
  capabilities: Record<string, unknown>;
  buddy_agent_id?: string;
  last_seen_at: number | null;
  is_online: boolean;
  created_at: number;
}

interface AgentProfileRecord {
  id: string;
  channel_id: string;
  owner_user_id: string;
  worker_device_id: string;
  core_agent_slug: string;
  handle: string;
  display_name: string;
  avatar_pet_key: string;
  bio_card: Record<string, unknown>;
  default_reply_mode: 'mention_only' | 'autonomous_observe';
  approval_target: 'owner' | 'requester';
  state: 'active' | 'disabled';
  trusted_peer_ids: string[];
  created_at: number;
  updated_at: number;
}

interface PermissionGrantRecord {
  id: string;
  channel_id: string;
  subject_kind: 'user' | 'role_tag' | 'agent' | 'everyone_member';
  subject_id: string;
  resource_kind: 'agent' | 'conversation' | 'work_item' | 'milestone' | 'repo_workspace';
  resource_id: string;
  actions: string[];
  constraints: Record<string, unknown>;
  source_prompt?: string;
  created_by: string;
  created_at: number;
}

interface ConversationRecord {
  id: string;
  channel_id: string;
  kind: 'group' | 'announcement' | 'agent_dm' | 'member_dm';
  title: string;
  avatar_url?: string;
  visibility: 'members' | 'private';
  member_ids: string[];
  autonomous_agent_ids: string[];
  autonomous_wakes_since_human: number;
  last_seq: number;
  read_seq_by_user: Map<string, number>;
  mention_unread_by_user: Map<string, number>;
  last_preview_text?: string;
  last_message_at: number | null;
  pinned: boolean;
  muted: boolean;
  created_at: number;
  updated_at: number;
}

interface MessageRecord {
  id: string;
  channel_id: string;
  conversation_id: string;
  seq: number;
  sender_kind: 'user' | 'agent' | 'connector_external' | 'system';
  sender_id: string;
  client_msg_id: string;
  thread_root_id: string | null;
  reply_to_id: string | null;
  kind: string;
  body_text: string;
  payload_json: Record<string, unknown>;
  reactions: Map<string, Set<string>>;
  created_at: number;
  edited_at: number | null;
  recalled_at: number | null;
}

interface AttachmentRecord {
  id: string;
  channel_id: string;
  uploader_id: string;
  file_name: string;
  mime_type: string;
  size_bytes: number;
  sha256_hex: string;
  scope_kind: 'conversation' | 'work_item';
  scope_id: string;
  created_at: number;
}

interface WorkItemRecord {
  id: string;
  channel_id: string;
  title: string;
  description_md: string;
  status: 'backlog' | 'todo' | 'in_progress' | 'in_review' | 'done' | 'cancelled';
  priority: 'low' | 'medium' | 'high' | 'urgent';
  assignee_kind: 'user' | 'agent' | null;
  assignee_id: string | null;
  reviewer_user_id: string | null;
  milestone_id: string | null;
  start_at: number | null;
  due_at: number | null;
  progress_pct: number;
  board_order: number;
  labels: string[];
  source_conversation_id: string | null;
  source_message_ids: string[];
  created_by: string;
  created_at: number;
  updated_at: number;
}

interface WorkMilestoneRecord {
  id: string;
  channel_id: string;
  title: string;
  target_date: number;
  state: 'open' | 'closed';
  created_at: number;
}

interface WorkDependencyRecord {
  id: string;
  channel_id: string;
  predecessor_id: string;
  successor_id: string;
  relation_type: 'finish_to_start' | 'start_to_start' | 'finish_to_finish' | 'start_to_finish';
  created_at: number;
}

export interface TaskExecutionRecord {
  id: string;
  channel_id: string;
  work_item_id: string | null;
  conversation_id: string;
  trigger_message_id: string | null;
  agent_id: string;
  worker_device_id: string;
  worker_owner_user_id: string;
  requester_user_id: string;
  approval_target: 'owner' | 'requester';
  lease_id: string;
  lease_token: string;
  phase: 'planning' | 'executing' | 'awaiting_approval';
  status: 'queued' | 'running' | 'awaiting_approval' | 'status_uncertain' | 'completed' | 'failed' | 'cancelled';
  core_session_id?: string;
  core_run_id?: string;
  progress_pct: number;
  result_summary_md?: string;
  lease_expires_at: number;
  parent_execution_id: string | null;
  ancestor_agent_ids: string[];
  delegation_depth: number;
  created_at: number;
  updated_at: number;
}

export interface ApprovalRecord {
  id: string;
  channel_id: string;
  execution_id: string;
  conversation_id: string;
  work_item_id: string | null;
  core_permission_req_id: string;
  core_approval_id?: string;
  tool_name: string;
  params_summary: Record<string, unknown>;
  risk_level: string;
  eligible_approver_ids: string[];
  status: 'pending' | 'approved' | 'rejected' | 'expired';
  decision?: 'approved' | 'rejected';
  scope?: 'once' | 'run';
  decided_by_user_id?: string;
  decision_reason?: string;
  decided_at: number | null;
  idempotency_keys: Map<string, { decision: 'approved' | 'rejected'; scope: 'once' | 'run' }>;
  created_at: number;
}

interface ExecOutboxEvent {
  execSeq: number;
  op: string;
  data: Record<string, unknown>;
  targetUserIds?: string[];
  targetDeviceIds?: string[];
  targetOwnerUserId?: string;
  invalidated?: boolean;
  deliveredToWorkerAt: number | null;
}

interface WsConnState {
  connId: string;
  ws: ServerWebSocket<WsConnData>;
  authenticated: boolean;
  userId: string;
  deviceId: string;
  deviceRole: 'worker' | 'viewer';
  baseRole: BaseRole;
  authTimer?: ReturnType<typeof setTimeout>;
  subscribedExecIds: Set<string>;
  presenceStatus?: 'online' | 'busy' | 'away' | 'offline';
}

interface WsConnData {
  connId: string;
}

export interface M2MockServer {
  url: string;
  wsUrl: string;
  channelId: string;
  ownerUserId: string;
  generalConversationId: string;
  jwksKeyPair: Ed25519KeyPair;
  setSimulatedNowMs(ms: number | null): void;
  getNowMs(): number;
  setReadonlyExpired(expired: boolean): void;
  setHostMode(mode: M2HostMode): void;
  mintChannelTicket(
    userId: string,
    opts?: { aud?: string; expOffsetSec?: number; privateKeyPem?: string; kid?: string },
  ): string;
  seedMember(
    userId: string,
    baseRole: BaseRole,
    opts?: { handle?: string; displayName?: string; roleTagIds?: string[] },
  ): void;
  seedWorkerDevice(
    deviceId: string,
    ownerUserId: string,
    opts?: { displayName?: string; osPlatform?: string },
  ): WorkerDeviceRecord;
  getDbMessageCount(conversationId?: string): number;
  getExecutions(): TaskExecutionRecord[];
  getApprovals(): ApprovalRecord[];
  getBlobCount(): number;
  getActiveTypingCount(conversationId: string): number;
  stop(): Promise<void>;
}

const VALID_MESSAGE_KINDS = new Set([
  'text',
  'work_card',
  'approval_card',
  'agent_report',
  'file',
  'rtc_event',
  'p2p_file_receipt',
  'call_record',
  'system',
]);

const VALID_WORK_STATUSES = new Set([
  'backlog',
  'todo',
  'in_progress',
  'in_review',
  'done',
  'cancelled',
]);

const VALID_WORK_PRIORITIES = new Set(['low', 'medium', 'high', 'urgent']);

const VALID_DEPENDENCY_RELATIONS = new Set([
  'finish_to_start',
  'start_to_start',
  'finish_to_finish',
  'start_to_finish',
]);

const VALID_RTC_KINDS = new Set([
  'offer',
  'answer',
  'ice_candidate',
  'hangup',
  'p2p_file_offer',
  'p2p_file_accept',
  'p2p_file_reject',
  'sfu_join',
  'sfu_leave',
]);

const VALID_PRESENCE_STATUSES = new Set(['online', 'busy', 'away', 'offline']);
const VALID_PRESENCE_SUBJECTS = new Set(['user', 'device', 'agent']);

function genId(prefix: string): string {
  return `${prefix}${crypto.randomBytes(12).toString('hex')}`;
}

function problemResponse(
  status: number,
  code: string,
  message: string,
  details?: Record<string, unknown>,
): Response {
  return new Response(
    JSON.stringify({
      type: `https://tinadec.dev/errors/${code}`,
      title: code,
      status,
      code,
      message,
      details,
      request_id: genId('req_'),
    }),
    {
      status,
      headers: { 'Content-Type': 'application/problem+json; charset=utf-8' },
    },
  );
}

function jsonResponse(status: number, data: unknown): Response {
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
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

function hasPathTraversal(rawName: string): boolean {
  if (!rawName || rawName.trim().length === 0) return true;
  if (rawName.includes('..') || rawName.includes('/') || rawName.includes('\\') || rawName.includes('\0')) {
    return true;
  }
  return false;
}

export async function startM2MockServer(opts: M2MockOptions = {}): Promise<M2MockServer> {
  let hostMode: M2HostMode = opts.hostMode ?? 'selfhost';
  const authTimeoutMs = opts.authTimeoutMs ?? 5000;
  const maxWorkerDevices = opts.maxWorkerDevices ?? 3;
  const maxMembers = opts.maxMembers ?? 10;
  const leaseTimeoutSec = opts.leaseTimeoutSec ?? 45;
  const maxDelegationDepth = opts.maxDelegationDepth ?? 5;

  let simulatedNowMs: number | null = null;
  const nowMs = (): number => simulatedNowMs ?? opts.nowProvider?.() ?? Date.now();
  let readonlyExpired = false;

  const jwksKeyPair = generateEd25519KeyPair('m2_jwks_1');
  const channelId = genId('chn_');
  const ownerUserId = 'usr_owner_01';
  const generalConvId = genId('cnv_');

  const members = new Map<string, MemberRecord>();
  const roles = new Map<string, RoleTagRecord>();
  const guestVisibility = new Map<string, GuestVisibilityRecord>();
  const workerDevices = new Map<string, WorkerDeviceRecord>();
  const agents = new Map<string, AgentProfileRecord>();
  const permissionGrants = new Map<string, PermissionGrantRecord[]>(); // key: `${target_type}:${target_id}`

  const conversations = new Map<string, ConversationRecord>();
  const messagesByConv = new Map<string, MessageRecord[]>();
  const messageById = new Map<string, MessageRecord>();
  const idempMessages = new Map<string, MessageRecord>(); // `${convId}:${senderId}:${clientMsgId}`

  const attachments = new Map<string, AttachmentRecord>();
  const blobStore = new Map<string, Uint8Array>(); // sha256_hex -> raw bytes

  const workItems = new Map<string, WorkItemRecord>();
  const milestones = new Map<string, WorkMilestoneRecord>();
  const dependencies = new Map<string, WorkDependencyRecord>();

  const executions = new Map<string, TaskExecutionRecord>();
  const approvals = new Map<string, ApprovalRecord>();
  const execOutbox: ExecOutboxEvent[] = [];
  let nextExecSeq = 1;

  const connections = new Map<string, WsConnState>();
  const streamSubscribers = new Map<string, Set<string>>(); // execution_id -> Set<connId>
  const workerStreamKeyToExec = new Map<string, string>(); // `${workerDeviceId}:${streamId}` -> execution_id
  const execIdToStreamKeys = new Map<string, Set<string>>(); // execution_id -> Set<`${workerDeviceId}:${streamId}`>
  const keyedStreamSubs = new Map<string, Set<string>>(); // `${execution_id}:${streamId}` -> Set<connId>
  const unkeyedStreamSubs = new Map<string, Set<string>>(); // execution_id -> Set<connId>
  const typingStates = new Map<string, { conversationId: string; userId: string; expiresAt: number }>();
  const activeTimers = new Set<ReturnType<typeof setTimeout>>();

  function pruneExpiredTypingStates(): void {
    const t = nowMs();
    for (const [key, entry] of typingStates.entries()) {
      if (entry.expiresAt <= t) {
        typingStates.delete(key);
      }
    }
  }

  function cleanupStreamsForExec(execId: string): void {
    const keys = execIdToStreamKeys.get(execId);
    if (keys) {
      for (const k of keys) {
        if (workerStreamKeyToExec.get(k) === execId) {
          workerStreamKeyToExec.delete(k);
        }
        const colonIdx = k.lastIndexOf(':');
        if (colonIdx !== -1) {
          keyedStreamSubs.delete(`${execId}:${k.slice(colonIdx + 1)}`);
        }
      }
      execIdToStreamKeys.delete(execId);
    }
    unkeyedStreamSubs.delete(execId);
    streamSubscribers.delete(execId);
  }

  function removeConnFromExecStream(connId: string, execId: string): void {
    const set = streamSubscribers.get(execId);
    set?.delete(connId);

    const unkeyed = unkeyedStreamSubs.get(execId);
    if (unkeyed) {
      unkeyed.delete(connId);
      if (unkeyed.size === 0) {
        unkeyedStreamSubs.delete(execId);
      }
    }

    const keys = execIdToStreamKeys.get(execId);
    if (keys) {
      for (const k of [...keys]) {
        const colonIdx = k.lastIndexOf(':');
        if (colonIdx === -1) continue;
        const streamIdStr = k.slice(colonIdx + 1);
        const keyedKey = `${execId}:${streamIdStr}`;
        const keyedSet = keyedStreamSubs.get(keyedKey);
        if (keyedSet) {
          keyedSet.delete(connId);
          if (keyedSet.size === 0) {
            keyedStreamSubs.delete(keyedKey);
            if (workerStreamKeyToExec.get(k) === execId) {
              workerStreamKeyToExec.delete(k);
            }
            keys.delete(k);
          }
        }
      }
      if (keys.size === 0) {
        execIdToStreamKeys.delete(execId);
      }
    }

    if (!set || set.size === 0) {
      cleanupStreamsForExec(execId);
    }
  }

  const t0 = nowMs();
  members.set(ownerUserId, {
    user_id: ownerUserId,
    handle: 'owner',
    display_name: 'Channel Owner',
    avatar_url: 'https://tinadec.local/avatars/owner.png',
    base_role: 'owner',
    role_tag_ids: [],
    joined_at: t0,
  });

  conversations.set(generalConvId, {
    id: generalConvId,
    channel_id: channelId,
    kind: 'group',
    title: 'general',
    visibility: 'members',
    member_ids: [ownerUserId],
    autonomous_agent_ids: [],
    autonomous_wakes_since_human: 0,
    last_seq: 0,
    read_seq_by_user: new Map([[ownerUserId, 0]]),
    mention_unread_by_user: new Map(),
    last_message_at: null,
    pinned: true,
    muted: false,
    created_at: t0,
    updated_at: t0,
  });
  messagesByConv.set(generalConvId, []);

  function sendWsBytes(ws: ServerWebSocket<WsConnData>, bytes: Uint8Array): void {
    try {
      ws.sendBinary(bytes);
    } catch {
      // ignore closed socket
    }
  }

  function sendWsJson(
    ws: ServerWebSocket<WsConnData>,
    channel: number,
    op: string,
    data: unknown,
    frameOpts: { reqId?: number; flags?: number; frameType?: number } = {},
  ): void {
    sendWsBytes(ws, encodeJsonFrame(channel, op, data, frameOpts));
  }

  function sendErrorAck(
    ws: ServerWebSocket<WsConnData>,
    channel: number,
    reqId: number,
    code: string,
    message: string,
    op = 'ctrl.error',
  ): void {
    sendWsJson(
      ws,
      channel,
      op,
      { code, message, request_id: genId('req_') },
      {
        reqId,
        frameType: FrameType.ACK,
        flags: FrameFlags.ERROR,
      },
    );
  }

  function serializeMessage(m: MessageRecord): Record<string, unknown> {
    return {
      id: m.id,
      channel_id: m.channel_id,
      conversation_id: m.conversation_id,
      seq: m.seq,
      sender_kind: m.sender_kind,
      sender_id: m.sender_id,
      client_msg_id: m.client_msg_id,
      thread_root_id: m.thread_root_id,
      reply_to_id: m.reply_to_id,
      kind: m.kind,
      body_text: m.body_text,
      payload_json: m.payload_json,
      created_at: m.created_at,
      edited_at: m.edited_at,
      recalled_at: m.recalled_at,
    };
  }

  function serializeConversation(c: ConversationRecord, viewerUserId: string): Record<string, unknown> {
    return {
      id: c.id,
      channel_id: c.channel_id,
      kind: c.kind,
      title: c.title,
      ...(c.avatar_url ? { avatar_url: c.avatar_url } : {}),
      visibility: c.visibility,
      last_seq: c.last_seq,
      read_seq: c.read_seq_by_user.get(viewerUserId) ?? 0,
      mention_unread: c.mention_unread_by_user.get(viewerUserId) ?? 0,
      ...(c.last_preview_text !== undefined ? { last_preview_text: c.last_preview_text } : {}),
      last_message_at: c.last_message_at,
      pinned: c.pinned,
      muted: c.muted,
      created_at: c.created_at,
      updated_at: c.updated_at,
    };
  }

  function serializeWorkItem(w: WorkItemRecord): Record<string, unknown> {
    return {
      id: w.id,
      channel_id: w.channel_id,
      title: w.title,
      description_md: w.description_md,
      status: w.status,
      priority: w.priority,
      assignee_kind: w.assignee_kind,
      assignee_id: w.assignee_id,
      reviewer_user_id: w.reviewer_user_id,
      milestone_id: w.milestone_id,
      start_at: w.start_at,
      due_at: w.due_at,
      progress_pct: w.progress_pct,
      board_order: w.board_order,
      labels: w.labels,
      source_conversation_id: w.source_conversation_id,
      source_message_ids: w.source_message_ids,
      created_by: w.created_by,
      created_at: w.created_at,
      updated_at: w.updated_at,
    };
  }

  function getMemberRoleTags(member: MemberRecord): RoleTagRecord[] {
    const out: RoleTagRecord[] = [];
    for (const rid of member.role_tag_ids) {
      const r = roles.get(rid);
      if (r) out.push(r);
    }
    return out;
  }

  function hasRolePermission(
    member: MemberRecord,
    branch: keyof RoleTagRecord['permissions'],
    perm: string,
  ): boolean {
    if (member.base_role === 'owner' || member.base_role === 'admin') return true;
    for (const tag of getMemberRoleTags(member)) {
      if (tag.permissions[branch].includes(perm) || tag.permissions[branch].includes('*')) {
        return true;
      }
    }
    return false;
  }

  function isAdminOrOwner(member: MemberRecord): boolean {
    return member.base_role === 'owner' || member.base_role === 'admin';
  }

  function isAuthorizedWorkerConn(conn: WsConnState): boolean {
    if (!conn.authenticated || conn.deviceRole !== 'worker' || conn.baseRole === 'guest') {
      return false;
    }
    const reg = workerDevices.get(conn.deviceId);
    return Boolean(reg && reg.owner_user_id === conn.userId);
  }

  function canAccessConversation(userId: string, conv: ConversationRecord): boolean {
    const m = members.get(userId);
    if (!m) return false;
    if (m.base_role === 'guest') {
      const vis = guestVisibility.get(userId);
      return vis ? vis.conversation_ids.includes(conv.id) : false;
    }
    if (conv.visibility === 'members') return true;
    return isAdminOrOwner(m) || conv.member_ids.includes(userId);
  }

  function canAccessWorkItem(userId: string, item: WorkItemRecord): boolean {
    const m = members.get(userId);
    if (!m) return false;
    if (m.base_role === 'guest') {
      const vis = guestVisibility.get(userId);
      return vis ? vis.work_item_ids.includes(item.id) : false;
    }
    return true;
  }

  function canAccessMilestone(userId: string, mls: WorkMilestoneRecord): boolean {
    const m = members.get(userId);
    if (!m) return false;
    if (m.base_role === 'guest') {
      const vis = guestVisibility.get(userId);
      return vis ? vis.milestone_ids.includes(mls.id) : false;
    }
    return true;
  }

  function canAccessAttachment(userId: string, att: AttachmentRecord): boolean {
    const m = members.get(userId);
    if (!m) return false;
    if (att.scope_kind === 'conversation') {
      const conv = conversations.get(att.scope_id);
      return conv ? canAccessConversation(userId, conv) : false;
    }
    const item = workItems.get(att.scope_id);
    return item ? canAccessWorkItem(userId, item) : false;
  }

  function getActiveGrantsForAgent(agentId: string): PermissionGrantRecord[] {
    return permissionGrants.get(`agent:${agentId}`) ?? [];
  }

  function checkUserCanInvokeAgent(
    userId: string,
    agent: AgentProfileRecord,
  ): { allowed: boolean; status?: number; code?: string; reason?: string } {
    const m = members.get(userId);
    if (!m) return { allowed: false, status: 403, code: 'forbidden', reason: 'Not a channel member' };
    if (agent.state === 'disabled') {
      return { allowed: false, status: 409, code: 'agent_disabled', reason: 'Target agent is disabled' };
    }
    if (isAdminOrOwner(m) || userId === agent.owner_user_id) {
      return { allowed: true };
    }
    if (m.base_role === 'guest') {
      // Guests require explicit user grant on the agent
      const grants = getActiveGrantsForAgent(agent.id);
      const granted = grants.some(
        (g) =>
          g.subject_kind === 'user' &&
          g.subject_id === userId &&
          g.resource_kind === 'agent' &&
          (g.actions.includes('invoke') || g.actions.includes('*')),
      );
      return granted
        ? { allowed: true }
        : { allowed: false, status: 403, code: 'forbidden', reason: 'Guest lacks agent invoke permission' };
    }
    // Member: check if there are restrictive grants or explicit grants
    const grants = getActiveGrantsForAgent(agent.id);
    const agentSpecificGrants = grants.filter((g) => g.resource_kind === 'agent');
    if (agentSpecificGrants.length === 0) {
      return { allowed: true };
    }
    const explicitUserOrEveryone = agentSpecificGrants.some(
      (g) =>
        ((g.subject_kind === 'user' && g.subject_id === userId) ||
          g.subject_kind === 'everyone_member' ||
          (g.subject_kind === 'role_tag' && m.role_tag_ids.includes(g.subject_id))) &&
        (g.actions.includes('invoke') || g.actions.includes('*')),
    );
    if (explicitUserOrEveryone) return { allowed: true };
    return { allowed: false, status: 403, code: 'forbidden', reason: 'Caller lacks invoke permission grant on agent' };
  }

  function checkAgentToolGrant(
    agentId: string,
    toolName: string,
  ): { allowed: boolean; requiresApproval: boolean; reason?: string } {
    const grants = getActiveGrantsForAgent(agentId);
    const toolGrants = grants.filter((g) => g.resource_kind !== 'agent');
    if (toolGrants.length === 0) {
      return { allowed: true, requiresApproval: false };
    }
    for (const g of toolGrants) {
      const denyTools = Array.isArray(g.constraints.deny_actions)
        ? (g.constraints.deny_actions as string[])
        : [];
      if (denyTools.includes(toolName) || denyTools.includes('*')) {
        return { allowed: false, requiresApproval: false, reason: `Tool '${toolName}' denied by grant` };
      }
    }
    for (const g of toolGrants) {
      const reqApproval = Array.isArray(g.constraints.require_owner_approval_on)
        ? (g.constraints.require_owner_approval_on as string[])
        : [];
      if (reqApproval.includes(toolName) || reqApproval.includes('*')) {
        return { allowed: true, requiresApproval: true };
      }
    }
    const explicitlyAllowed = toolGrants.some(
      (g) => g.actions.includes(toolName) || g.actions.includes('*'),
    );
    if (!explicitlyAllowed) {
      return {
        allowed: false,
        requiresApproval: false,
        reason: `Tool '${toolName}' is not permitted by agent grant actions allowlist`,
      };
    }
    return { allowed: true, requiresApproval: false };
  }

  function recordAndBroadcastExec(
    op: string,
    data: Record<string, unknown>,
    optsBroadcast: { targetUserIds?: string[]; targetDeviceIds?: string[]; targetOwnerUserId?: string } = {},
  ): ExecOutboxEvent {
    const ev: ExecOutboxEvent = {
      execSeq: nextExecSeq++,
      op,
      data,
      targetUserIds: optsBroadcast.targetUserIds,
      targetDeviceIds: optsBroadcast.targetDeviceIds,
      targetOwnerUserId: optsBroadcast.targetOwnerUserId,
      deliveredToWorkerAt: null,
    };
    execOutbox.push(ev);

    for (const conn of connections.values()) {
      if (!conn.authenticated) continue;
      if (optsBroadcast.targetDeviceIds && optsBroadcast.targetDeviceIds.length > 0) {
        const reg = workerDevices.get(conn.deviceId);
        const ownerOk =
          !optsBroadcast.targetOwnerUserId ||
          (reg !== undefined && reg.owner_user_id === optsBroadcast.targetOwnerUserId);
        if (
          isAuthorizedWorkerConn(conn) &&
          ownerOk &&
          optsBroadcast.targetDeviceIds.includes(conn.deviceId)
        ) {
          sendWsJson(conn.ws, ChannelId.EXEC, op, data);
          ev.deliveredToWorkerAt = nowMs();
        }
        continue;
      }
      if (optsBroadcast.targetUserIds && optsBroadcast.targetUserIds.length > 0) {
        if (optsBroadcast.targetUserIds.includes(conn.userId)) {
          sendWsJson(conn.ws, ChannelId.EXEC, op, data);
        }
        continue;
      }
      if (!optsBroadcast.targetDeviceIds || optsBroadcast.targetDeviceIds.length === 0) {
        // Channel-wide exec event (e.g. exec.work_updated, exec.task_finished): filter zero-vis guests
        const m = members.get(conn.userId);
        if (!m) continue;
        if (m.base_role === 'guest') {
          const convId = typeof data.conversation_id === 'string' ? data.conversation_id : '';
          const workId = typeof data.work_item_id === 'string' ? data.work_item_id : '';
          const vis = guestVisibility.get(conn.userId);
          const convOk = convId ? Boolean(vis?.conversation_ids.includes(convId)) : false;
          const workOk = workId ? Boolean(vis?.work_item_ids.includes(workId)) : false;
          if (!convOk && !workOk) continue;
        }
        sendWsJson(conn.ws, ChannelId.EXEC, op, data);
      }
    }
    return ev;
  }

  function persistAndFanoutMessage(input: {
    conversation: ConversationRecord;
    senderKind: 'user' | 'agent' | 'connector_external' | 'system';
    senderId: string;
    clientMsgId: string;
    threadRootId: string | null;
    replyToId: string | null;
    kind: string;
    bodyText: string;
    payloadJson: Record<string, unknown>;
    mentions?: Array<{ kind: 'user' | 'agent'; id: string }>;
  }): { message: MessageRecord; deduplicated: boolean } {
    const idempKey = `${input.conversation.id}:${input.senderId}:${input.clientMsgId}`;
    const existing = idempMessages.get(idempKey);
    if (existing) {
      return { message: existing, deduplicated: true };
    }

    const t = nowMs();
    const seq = ++input.conversation.last_seq;
    const msg: MessageRecord = {
      id: genId('msg_'),
      channel_id: channelId,
      conversation_id: input.conversation.id,
      seq,
      sender_kind: input.senderKind,
      sender_id: input.senderId,
      client_msg_id: input.clientMsgId,
      thread_root_id: input.threadRootId,
      reply_to_id: input.replyToId,
      kind: input.kind,
      body_text: input.bodyText,
      payload_json: input.payloadJson,
      reactions: new Map(),
      created_at: t,
      edited_at: null,
      recalled_at: null,
    };

    const list = messagesByConv.get(input.conversation.id) ?? [];
    list.push(msg);
    messagesByConv.set(input.conversation.id, list);
    messageById.set(msg.id, msg);
    idempMessages.set(idempKey, msg);

    input.conversation.last_preview_text = input.bodyText.slice(0, 120);
    input.conversation.last_message_at = t;
    input.conversation.updated_at = t;

    if (input.mentions) {
      for (const men of input.mentions) {
        if (men.kind === 'user') {
          const prev = input.conversation.mention_unread_by_user.get(men.id) ?? 0;
          input.conversation.mention_unread_by_user.set(men.id, prev + 1);
        }
      }
    }

    const serialized = serializeMessage(msg);
    for (const conn of connections.values()) {
      if (!conn.authenticated) continue;
      if (!canAccessConversation(conn.userId, input.conversation)) continue;
      sendWsJson(conn.ws, ChannelId.IM, 'im.event', {
        event_kind: 'message.created',
        channel_id: channelId,
        conversation_id: input.conversation.id,
        seq: msg.seq,
        message: serialized,
      });
    }

    return { message: msg, deduplicated: false };
  }

  function validateExecutionCreation(input: {
    agent: AgentProfileRecord;
    parentExecutionId: string | null;
    requestedToolName?: string;
  }):
    | { ok: true; ancestorAgentIds: string[]; delegationDepth: number }
    | { ok: false; status: number; code: string; message: string } {
    if (input.agent.state === 'disabled') {
      return { ok: false, status: 409, code: 'agent_disabled', message: 'Target agent is disabled' };
    }
    const dev = workerDevices.get(input.agent.worker_device_id);
    if (!dev || dev.owner_user_id !== input.agent.owner_user_id) {
      return {
        ok: false,
        status: 409,
        code: 'device_not_registered',
        message: `Worker device '${input.agent.worker_device_id}' is not registered or not owned by agent owner`,
      };
    }

    let ancestorAgentIds: string[] = [];
    let delegationDepth = 0;
    if (input.parentExecutionId) {
      const parentExec = executions.get(input.parentExecutionId);
      if (!parentExec) {
        return {
          ok: false,
          status: 404,
          code: 'not_found',
          message: `Parent execution '${input.parentExecutionId}' not found`,
        };
      }
      ancestorAgentIds = [...parentExec.ancestor_agent_ids, parentExec.agent_id];
      delegationDepth = parentExec.delegation_depth + 1;

      if (delegationDepth > maxDelegationDepth) {
        return {
          ok: false,
          status: 409,
          code: 'loop_guard_max_depth',
          message: `Delegation depth ${delegationDepth} exceeds max ${maxDelegationDepth}`,
        };
      }

      if (ancestorAgentIds.includes(input.agent.id)) {
        return {
          ok: false,
          status: 409,
          code: 'loop_guard_cycle_detected',
          message: `LoopGuard blocked delegation cycle to agent '${input.agent.id}'`,
        };
      }

      // Check trusted_peer_ids between parent agent and target agent
      const parentAgent = agents.get(parentExec.agent_id);
      if (
        parentAgent &&
        parentAgent.trusted_peer_ids.length > 0 &&
        !parentAgent.trusted_peer_ids.includes(input.agent.id)
      ) {
        return {
          ok: false,
          status: 403,
          code: 'forbidden',
          message: `Agent '${input.agent.id}' is not in trusted_peer_ids of '${parentAgent.id}'`,
        };
      }
    }

    if (input.requestedToolName) {
      const grantCheck = checkAgentToolGrant(input.agent.id, input.requestedToolName);
      if (!grantCheck.allowed) {
        return {
          ok: false,
          status: 403,
          code: 'forbidden',
          message: grantCheck.reason ?? 'Tool denied by permission grant',
        };
      }
    }

    return { ok: true, ancestorAgentIds, delegationDepth };
  }

  function createAndAssignExecution(input: {
    agent: AgentProfileRecord;
    conversation: ConversationRecord;
    requesterUserId: string;
    prompt: string;
    workItemId: string | null;
    triggerMessageId: string | null;
    parentExecutionId: string | null;
    requestedToolName?: string;
  }): { ok: true; execution: TaskExecutionRecord } | { ok: false; status: number; code: string; message: string } {
    const validated = validateExecutionCreation({
      agent: input.agent,
      parentExecutionId: input.parentExecutionId,
      requestedToolName: input.requestedToolName,
    });
    if (!validated.ok) return validated;
    const { ancestorAgentIds, delegationDepth } = validated;

    const dev = workerDevices.get(input.agent.worker_device_id)!;
    const t = nowMs();
    const exec: TaskExecutionRecord = {
      id: genId('exc_'),
      channel_id: channelId,
      work_item_id: input.workItemId,
      conversation_id: input.conversation.id,
      trigger_message_id: input.triggerMessageId,
      agent_id: input.agent.id,
      worker_device_id: input.agent.worker_device_id,
      worker_owner_user_id: dev.owner_user_id,
      requester_user_id: input.requesterUserId,
      approval_target: input.agent.approval_target,
      lease_id: genId('lse_'),
      lease_token: crypto.randomBytes(16).toString('hex'),
      phase: 'planning',
      status: 'running',
      progress_pct: 0,
      lease_expires_at: t + leaseTimeoutSec * 1000,
      parent_execution_id: input.parentExecutionId,
      ancestor_agent_ids: ancestorAgentIds,
      delegation_depth: delegationDepth,
      created_at: t,
      updated_at: t,
    };
    executions.set(exec.id, exec);

    recordAndBroadcastExec(
      'exec.task_assign',
      {
        execution_id: exec.id,
        channel_id: channelId,
        work_item_id: exec.work_item_id,
        conversation_id: exec.conversation_id,
        trigger_message_id: exec.trigger_message_id,
        agent_id: exec.agent_id,
        core_agent_slug: exec.agent_id.startsWith('agt_') ? input.agent.core_agent_slug : 'default',
        worker_device_id: exec.worker_device_id,
        requester_user_id: exec.requester_user_id,
        approval_target: exec.approval_target,
        prompt: input.prompt,
        lease_id: exec.lease_id,
        lease_token: exec.lease_token,
        expires_in_sec: leaseTimeoutSec,
      },
      { targetDeviceIds: [exec.worker_device_id], targetOwnerUserId: exec.worker_owner_user_id },
    );

    if (input.requestedToolName) {
      const grantCheck = checkAgentToolGrant(input.agent.id, input.requestedToolName);
      if (grantCheck.requiresApproval) {
        const approverIds =
          exec.approval_target === 'owner' ? [ownerUserId] : [exec.requester_user_id];
        const apr: ApprovalRecord = {
          id: genId('apr_'),
          channel_id: channelId,
          execution_id: exec.id,
          conversation_id: exec.conversation_id,
          work_item_id: exec.work_item_id,
          core_permission_req_id: `perm_${crypto.randomBytes(6).toString('hex')}`,
          tool_name: input.requestedToolName,
          params_summary: { tool: input.requestedToolName },
          risk_level: 'high',
          eligible_approver_ids: approverIds,
          status: 'pending',
          decided_at: null,
          idempotency_keys: new Map(),
          created_at: t,
        };
        approvals.set(apr.id, apr);
        exec.status = 'awaiting_approval';
        exec.phase = 'awaiting_approval';
        recordAndBroadcastExec(
          'exec.approval_requested',
          {
            approval_id: apr.id,
            execution_id: exec.id,
            channel_id: channelId,
            conversation_id: exec.conversation_id,
            work_item_id: exec.work_item_id,
            core_permission_req_id: apr.core_permission_req_id,
            tool_name: apr.tool_name,
            params_summary: apr.params_summary,
            risk_level: apr.risk_level,
            eligible_approver_ids: apr.eligible_approver_ids,
            created_at: apr.created_at,
          },
          { targetUserIds: approverIds },
        );
      }
    }

    return { ok: true, execution: exec };
  }

  function triggerAutonomousObservers(conv: ConversationRecord, triggerMsg: MessageRecord): void {
    // LoopGuard Rule: autonomous output NEVER triggers another autonomous agent!
    if (triggerMsg.sender_kind !== 'user') return;
    if (triggerMsg.payload_json?.is_autonomous_output === true) return;

    // Human message resets autonomous wake counter for this turn; cap max autonomous wakes per turn
    conv.autonomous_wakes_since_human = 0;
    const maxAutonomousWakesPerTurn = 5;

    for (const agtId of conv.autonomous_agent_ids) {
      if (conv.autonomous_wakes_since_human >= maxAutonomousWakesPerTurn) {
        break;
      }
      const agt = agents.get(agtId);
      if (!agt || agt.state !== 'active' || agt.default_reply_mode !== 'autonomous_observe') {
        continue;
      }
      conv.autonomous_wakes_since_human++;
      persistAndFanoutMessage({
        conversation: conv,
        senderKind: 'agent',
        senderId: agt.id,
        clientMsgId: genId('cmsg_'),
        threadRootId: triggerMsg.thread_root_id ?? triggerMsg.id,
        replyToId: triggerMsg.id,
        kind: 'agent_report',
        bodyText: `Autonomous summary for: ${triggerMsg.body_text.slice(0, 60)}`,
        payloadJson: {
          is_autonomous_output: true,
          source_message_id: triggerMsg.id,
          suggested_task_title: `Follow-up: ${triggerMsg.body_text.slice(0, 40)}`,
        },
      });
    }
  }

  function hasDependencyCycle(predecessorId: string, successorId: string): boolean {
    if (predecessorId === successorId) return true;
    // Check if there is already a path successorId ->* predecessorId
    const visited = new Set<string>();
    const queue = [successorId];
    while (queue.length > 0) {
      const cur = queue.shift()!;
      if (cur === predecessorId) return true;
      if (visited.has(cur)) continue;
      visited.add(cur);
      for (const dep of dependencies.values()) {
        if (dep.predecessor_id === cur && !visited.has(dep.successor_id)) {
          queue.push(dep.successor_id);
        }
      }
    }
    return false;
  }

  function authenticateHttp(req: Request): MemberRecord | null {
    const auth = req.headers.get('authorization') || '';
    if (!auth.startsWith('Bearer ')) return null;
    const token = auth.slice(7).trim();
    const verified = verifyJwtEdDsa(token, jwksKeyPair.publicKeyPem, {
      expectedAud: channelId,
      nowSec: Math.floor(nowMs() / 1000),
    });
    if (!verified.valid) return null;
    const uid = String(verified.payload.sub || '');
    return members.get(uid) ?? null;
  }

  const server = Bun.serve<WsConnData>({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req, srv) {
      const url = new URL(req.url);
      const p = url.pathname;

      if (p === '/ws/v1') {
        const connId = genId('ws_');
        const upgraded = srv.upgrade(req, { data: { connId } });
        if (upgraded) return undefined;
        return problemResponse(400, 'ws_upgrade_failed', 'WebSocket upgrade failed');
      }

      if (req.method === 'GET' && p === '/api/v1/health') {
        return jsonResponse(200, {
          status: 'ok',
          service: 'denv-m2-mock',
          host_mode: hostMode,
          channel_id: channelId,
          time: nowMs(),
        });
      }

      if (req.method === 'GET' && p === '/.well-known/jwks.json') {
        return jsonResponse(200, { keys: [jwksKeyPair.jwk] });
      }

      if (req.method === 'GET' && p === '/api/v1/setup/status') {
        return jsonResponse(200, {
          initialized: true,
          host_mode: hostMode === 'official_free' ? 'official_cloud' : hostMode,
          channel_id: channelId,
          instance_pubkey_hex: jwksKeyPair.publicKeyRawHex,
          policy: {
            channel_id: channelId,
            state: readonlyExpired ? 'readonly_expired' : 'active',
            source: 'free_default',
            plan_tier: 'free',
            singleton_lock: hostMode === 'selfhost',
            max_members: maxMembers,
            max_worker_devices: maxWorkerDevices,
            current_members: members.size,
            current_workers: workerDevices.size,
            relay_enabled: hostMode !== 'official_free',
            allow_local_auth: true,
          },
        });
      }

      // All remaining REST routes require valid ChannelTicket / Bearer JWT
      const member = authenticateHttp(req);
      if (!member) {
        return problemResponse(401, 'unauthorized', 'Valid Bearer ChannelTicket is required');
      }

      const isWriteMethod =
        req.method === 'POST' || req.method === 'PATCH' || req.method === 'PUT' || req.method === 'DELETE';
      if (isWriteMethod && readonlyExpired) {
        return problemResponse(
          403,
          'readonly_expired',
          'Instance is in READONLY_EXPIRED state (>7d offline grace)',
        );
      }

      // --- Conversations ---
      if (req.method === 'GET' && p === '/api/v1/conversations') {
        const items = [...conversations.values()]
          .filter((c) => canAccessConversation(member.user_id, c))
          .sort((a, b) => (b.last_message_at ?? b.created_at) - (a.last_message_at ?? a.created_at))
          .map((c) => serializeConversation(c, member.user_id));
        return jsonResponse(200, { items });
      }

      if (req.method === 'POST' && p === '/api/v1/conversations') {
        if (member.base_role === 'guest' && !hasRolePermission(member, 'chat_access', 'create_conversation')) {
          return problemResponse(403, 'forbidden', 'Guests cannot create channel conversations');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const kind = body.kind;
        const title = typeof body.title === 'string' ? body.title.trim() : '';
        if (
          (kind !== 'group' && kind !== 'announcement' && kind !== 'agent_dm' && kind !== 'member_dm') ||
          title.length === 0
        ) {
          return problemResponse(400, 'validation_error', 'Valid kind and non-empty title are required');
        }
        const visibility = body.visibility === 'private' ? 'private' : 'members';
        const memberIds = new Set<string>([member.user_id]);
        if (Array.isArray(body.member_refs)) {
          for (const ref of body.member_refs) {
            if (ref && typeof ref === 'object' && typeof (ref as Record<string, unknown>).id === 'string') {
              memberIds.add(String((ref as Record<string, unknown>).id));
            }
          }
        }
        const autoAgents = Array.isArray(body.autonomous_agent_ids)
          ? body.autonomous_agent_ids.filter((x): x is string => typeof x === 'string')
          : [];
        const t = nowMs();
        const conv: ConversationRecord = {
          id: genId('cnv_'),
          channel_id: channelId,
          kind,
          title,
          avatar_url: typeof body.avatar_url === 'string' ? body.avatar_url : undefined,
          visibility,
          member_ids: [...memberIds],
          autonomous_agent_ids: autoAgents,
          autonomous_wakes_since_human: 0,
          last_seq: 0,
          read_seq_by_user: new Map([[member.user_id, 0]]),
          mention_unread_by_user: new Map(),
          last_message_at: null,
          pinned: false,
          muted: false,
          created_at: t,
          updated_at: t,
        };
        conversations.set(conv.id, conv);
        messagesByConv.set(conv.id, []);
        return jsonResponse(201, serializeConversation(conv, member.user_id));
      }

      const convMsgsMatch = p.match(/^\/api\/v1\/conversations\/([^/]+)\/messages$/);
      if (convMsgsMatch) {
        const convId = convMsgsMatch[1]!;
        const conv = conversations.get(convId);
        if (!conv) return problemResponse(404, 'conversation_not_found', 'Conversation not found');
        if (!canAccessConversation(member.user_id, conv)) {
          return problemResponse(403, 'forbidden', 'Not authorized to access conversation');
        }

        if (req.method === 'GET') {
          const afterRaw = url.searchParams.get('after_seq');
          const beforeRaw = url.searchParams.get('before_seq');
          const limitRaw = url.searchParams.get('limit');

          let afterSeq: number | undefined;
          let beforeSeq: number | undefined;
          let limit = 50;

          if (afterRaw !== null) {
            afterSeq = Number(afterRaw);
            if (!Number.isInteger(afterSeq) || afterSeq < 0) {
              return problemResponse(400, 'validation_error', 'after_seq must be a non-negative integer');
            }
          }
          if (beforeRaw !== null) {
            beforeSeq = Number(beforeRaw);
            if (!Number.isInteger(beforeSeq) || beforeSeq < 0) {
              return problemResponse(400, 'validation_error', 'before_seq must be a non-negative integer');
            }
          }
          if (limitRaw !== null) {
            limit = Number(limitRaw);
            if (!Number.isInteger(limit) || limit <= 0 || limit > 200) {
              return problemResponse(400, 'validation_error', 'limit must be between 1 and 200');
            }
          }

          const all = messagesByConv.get(conv.id) ?? [];
          let filtered = all;
          if (afterSeq !== undefined) {
            filtered = filtered.filter((m) => m.seq > afterSeq);
          }
          if (beforeSeq !== undefined) {
            filtered = filtered.filter((m) => m.seq < beforeSeq);
          }

          const hasMore = filtered.length > limit;
          const backwardMode = beforeSeq !== undefined && afterSeq === undefined;
          const page = backwardMode ? filtered.slice(-limit) : filtered.slice(0, limit);
          const resp: Record<string, unknown> = {
            items: page.map(serializeMessage),
            has_more: hasMore,
          };
          if (afterSeq !== undefined && hasMore && page.length > 0) {
            resp.next_after_seq = page[page.length - 1]!.seq;
          }
          if (backwardMode && hasMore && page.length > 0) {
            resp.next_before_seq = page[0]!.seq;
          }
          return jsonResponse(200, resp);
        }
      }

      // Message edit / recall / reactions REST helpers
      const msgEditMatch = p.match(/^\/api\/v1\/messages\/([^/]+)$/);
      if (req.method === 'PATCH' && msgEditMatch) {
        const msg = messageById.get(msgEditMatch[1]!);
        if (!msg) return problemResponse(404, 'message_not_found', 'Message not found');
        if (msg.sender_id !== member.user_id) {
          return problemResponse(403, 'forbidden', 'Only the message author can edit a message');
        }
        const body = await readJsonBody(req);
        if (!body || typeof body.body_text !== 'string') {
          return problemResponse(400, 'validation_error', 'body_text is required');
        }
        msg.body_text = body.body_text;
        msg.edited_at = nowMs();
        const conv = conversations.get(msg.conversation_id)!;
        const serialized = serializeMessage(msg);
        for (const conn of connections.values()) {
          if (conn.authenticated && canAccessConversation(conn.userId, conv)) {
            sendWsJson(conn.ws, ChannelId.IM, 'im.event', {
              event_kind: 'message.updated',
              channel_id: channelId,
              conversation_id: conv.id,
              seq: msg.seq,
              message: serialized,
            });
          }
        }
        return jsonResponse(200, serialized);
      }

      const msgRecallMatch = p.match(/^\/api\/v1\/messages\/([^/]+)\/recall$/);
      if (req.method === 'POST' && msgRecallMatch) {
        const msg = messageById.get(msgRecallMatch[1]!);
        if (!msg) return problemResponse(404, 'message_not_found', 'Message not found');
        if (msg.sender_id !== member.user_id && !isAdminOrOwner(member)) {
          return problemResponse(403, 'forbidden', 'Cannot recall another user message');
        }
        msg.recalled_at = nowMs();
        msg.body_text = '[recalled]';
        const conv = conversations.get(msg.conversation_id)!;
        const serialized = serializeMessage(msg);
        for (const conn of connections.values()) {
          if (conn.authenticated && canAccessConversation(conn.userId, conv)) {
            sendWsJson(conn.ws, ChannelId.IM, 'im.event', {
              event_kind: 'message.recalled',
              channel_id: channelId,
              conversation_id: conv.id,
              seq: msg.seq,
              message: serialized,
            });
          }
        }
        return jsonResponse(200, serialized);
      }

      const msgReactMatch = p.match(/^\/api\/v1\/messages\/([^/]+)\/reactions$/);
      if (req.method === 'POST' && msgReactMatch) {
        const msg = messageById.get(msgReactMatch[1]!);
        if (!msg) return problemResponse(404, 'message_not_found', 'Message not found');
        const conv = conversations.get(msg.conversation_id)!;
        if (!canAccessConversation(member.user_id, conv)) {
          return problemResponse(403, 'forbidden', 'Not authorized');
        }
        const body = await readJsonBody(req);
        const emoji = typeof body?.emoji === 'string' ? body.emoji.trim() : '';
        if (!emoji) return problemResponse(400, 'validation_error', 'emoji is required');
        let usersSet = msg.reactions.get(emoji);
        if (!usersSet) {
          usersSet = new Set();
          msg.reactions.set(emoji, usersSet);
        }
        let added = true;
        if (usersSet.has(member.user_id)) {
          usersSet.delete(member.user_id);
          added = false;
        } else {
          usersSet.add(member.user_id);
        }
        const counts: Record<string, number> = {};
        for (const [k, s] of msg.reactions.entries()) {
          if (s.size > 0) counts[k] = s.size;
        }
        const reaction = {
          message_id: msg.id,
          emoji,
          user_id: member.user_id,
          added,
          counts,
        };
        for (const conn of connections.values()) {
          if (conn.authenticated && canAccessConversation(conn.userId, conv)) {
            sendWsJson(conn.ws, ChannelId.IM, 'im.event', {
              event_kind: 'reaction.toggled',
              channel_id: channelId,
              conversation_id: conv.id,
              seq: msg.seq,
              reaction,
            });
          }
        }
        return jsonResponse(200, reaction);
      }

      // --- Threads ---
      const threadMatch = p.match(/^\/api\/v1\/conversations\/([^/]+)\/threads\/([^/]+)$/);
      if (req.method === 'GET' && threadMatch) {
        const convId = threadMatch[1]!;
        const rootMsgId = threadMatch[2]!;
        const conv = conversations.get(convId);
        if (!conv) return problemResponse(404, 'conversation_not_found', 'Conversation not found');
        if (!canAccessConversation(member.user_id, conv)) {
          return problemResponse(403, 'forbidden', 'Not authorized to access thread');
        }
        const root = messageById.get(rootMsgId);
        if (!root || root.conversation_id !== conv.id) {
          return problemResponse(404, 'message_not_found', 'Thread root message not found');
        }
        const convMsgs = messagesByConv.get(conv.id) ?? [];
        const replies = convMsgs
          .filter((m) => m.thread_root_id === rootMsgId)
          .sort((a, b) => a.seq - b.seq)
          .map(serializeMessage);
        const linkedItems = [...workItems.values()]
          .filter(
            (w) =>
              w.source_conversation_id === conv.id &&
              (w.source_message_ids.includes(rootMsgId) ||
                replies.some((r) => w.source_message_ids.includes(String(r.id)))) &&
              canAccessWorkItem(member.user_id, w),
          )
          .map(serializeWorkItem);
        return jsonResponse(200, {
          root_message: serializeMessage(root),
          replies,
          linked_work_items: linkedItems,
          has_more: false,
        });
      }

      // --- Search ---
      if (req.method === 'GET' && p === '/api/v1/search') {
        const q = (url.searchParams.get('q') || '').trim().toLowerCase();
        const scope = url.searchParams.get('scope') || 'messages';
        if (!q) {
          return problemResponse(400, 'validation_error', 'Search query parameter q must be non-empty');
        }
        if (scope !== 'messages' && scope !== 'work' && scope !== 'files') {
          return problemResponse(400, 'validation_error', 'scope must be messages, work, or files');
        }
        if (scope === 'messages') {
          const hits: Record<string, unknown>[] = [];
          for (const conv of conversations.values()) {
            if (!canAccessConversation(member.user_id, conv)) continue;
            for (const m of messagesByConv.get(conv.id) ?? []) {
              if (m.recalled_at === null && m.body_text.toLowerCase().includes(q)) {
                hits.push(serializeMessage(m));
              }
            }
          }
          return jsonResponse(200, { messages: hits });
        }
        if (scope === 'work') {
          const hits = [...workItems.values()]
            .filter(
              (w) =>
                canAccessWorkItem(member.user_id, w) &&
                (w.title.toLowerCase().includes(q) || w.description_md.toLowerCase().includes(q)),
            )
            .map(serializeWorkItem);
          return jsonResponse(200, { work_items: hits });
        }
        const hits = [...attachments.values()].filter(
          (a) => canAccessAttachment(member.user_id, a) && a.file_name.toLowerCase().includes(q),
        );
        return jsonResponse(200, { files: hits });
      }

      // --- Attachments ---
      if (req.method === 'POST' && p === '/api/v1/attachments/upload') {
        if (hostMode === 'official_free') {
          return problemResponse(
            403,
            'free_tier_no_storage',
            'Official free tier does not provide cloud attachment storage',
          );
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON upload payload');
        const fileName = typeof body.file_name === 'string' ? body.file_name : '';
        const mimeType = typeof body.mime_type === 'string' && body.mime_type ? body.mime_type : 'application/octet-stream';
        const scopeKind = body.scope_kind;
        const scopeId = typeof body.scope_id === 'string' ? body.scope_id : '';
        const contentB64 = typeof body.content_b64 === 'string' ? body.content_b64 : '';

        if (hasPathTraversal(fileName)) {
          return problemResponse(400, 'validation_error', 'Invalid or unsafe attachment file_name');
        }
        if (scopeKind !== 'conversation' && scopeKind !== 'work_item') {
          return problemResponse(400, 'validation_error', 'Invalid scope_kind');
        }
        if (!scopeId) {
          return problemResponse(400, 'validation_error', 'scope_id is required');
        }
        if (!contentB64) {
          return problemResponse(400, 'validation_error', 'Attachment content cannot be empty');
        }
        const bytes = new Uint8Array(Buffer.from(contentB64, 'base64'));
        if (bytes.byteLength === 0) {
          return problemResponse(400, 'validation_error', 'Attachment content cannot be empty');
        }

        if (scopeKind === 'conversation') {
          const conv = conversations.get(scopeId);
          if (!conv) return problemResponse(404, 'conversation_not_found', 'Conversation not found');
          if (!canAccessConversation(member.user_id, conv)) {
            return problemResponse(403, 'forbidden', 'Not authorized to upload to this conversation');
          }
        } else {
          const item = workItems.get(scopeId);
          if (!item) return problemResponse(404, 'work_item_not_found', 'Work item not found');
          if (!canAccessWorkItem(member.user_id, item)) {
            return problemResponse(403, 'forbidden', 'Not authorized to upload to this work item');
          }
        }

        const hash = sha256Hex(bytes);
        if (!blobStore.has(hash)) {
          blobStore.set(hash, bytes);
        }
        const att: AttachmentRecord = {
          id: genId('att_'),
          channel_id: channelId,
          uploader_id: member.user_id,
          file_name: fileName,
          mime_type: mimeType,
          size_bytes: bytes.byteLength,
          sha256_hex: hash,
          scope_kind: scopeKind,
          scope_id: scopeId,
          created_at: nowMs(),
        };
        attachments.set(att.id, att);
        return jsonResponse(201, att);
      }

      const attDownloadMatch = p.match(/^\/api\/v1\/attachments\/([^/]+)$/);
      if (req.method === 'GET' && attDownloadMatch) {
        const att = attachments.get(attDownloadMatch[1]!);
        if (!att) return problemResponse(404, 'attachment_not_found', 'Attachment not found');
        if (!canAccessAttachment(member.user_id, att)) {
          return problemResponse(403, 'forbidden', 'Not authorized to download this attachment');
        }
        const bytes = blobStore.get(att.sha256_hex);
        if (!bytes) return problemResponse(404, 'attachment_not_found', 'Attachment blob missing');
        const safeName = att.file_name.replace(/[^a-zA-Z0-9._-]/g, '_');
        return new Response(Buffer.from(bytes), {
          status: 200,
          headers: {
            'Content-Type': att.mime_type,
            'Content-Disposition': `attachment; filename="${safeName}"`,
            ETag: `"${att.sha256_hex}"`,
          },
        });
      }

      // --- Roles & Guest Visibility ---
      if (req.method === 'GET' && p === '/api/v1/roles') {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot list channel role tags');
        }
        return jsonResponse(200, { items: [...roles.values()] });
      }

      if (req.method === 'POST' && p === '/api/v1/roles') {
        if (!isAdminOrOwner(member)) {
          return problemResponse(403, 'forbidden', 'Only owner or admin can create role tags');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const name = typeof body.name === 'string' ? body.name.trim() : '';
        const perms = body.permissions as Record<string, unknown> | undefined;
        if (
          !name ||
          !perms ||
          !Array.isArray(perms.space_admin) ||
          !Array.isArray(perms.chat_access) ||
          !Array.isArray(perms.work_scm) ||
          !Array.isArray(perms.agent_device)
        ) {
          return problemResponse(
            400,
            'validation_error',
            'name and 4-branch RolePermissions (space_admin, chat_access, work_scm, agent_device) are required',
          );
        }
        const allowedBranches = new Set(['space_admin', 'chat_access', 'work_scm', 'agent_device']);
        for (const k of Object.keys(perms)) {
          if (!allowedBranches.has(k)) {
            return problemResponse(400, 'validation_error', `Unknown permission branch '${k}'`);
          }
        }
        const role: RoleTagRecord = {
          id: genId('rol_'),
          channel_id: channelId,
          name,
          color_hex: typeof body.color_hex === 'string' ? body.color_hex : '#5865F2',
          permissions: {
            space_admin: perms.space_admin.map(String),
            chat_access: perms.chat_access.map(String),
            work_scm: perms.work_scm.map(String),
            agent_device: perms.agent_device.map(String),
          },
          sort_order: typeof body.sort_order === 'number' ? body.sort_order : roles.size,
          created_at: nowMs(),
        };
        roles.set(role.id, role);
        return jsonResponse(201, role);
      }

      const rolePatchMatch = p.match(/^\/api\/v1\/roles\/([^/]+)$/);
      if (req.method === 'PATCH' && rolePatchMatch) {
        if (!isAdminOrOwner(member)) {
          return problemResponse(403, 'forbidden', 'Only owner or admin can patch role tags');
        }
        const role = roles.get(rolePatchMatch[1]!);
        if (!role) return problemResponse(404, 'not_found', 'Role tag not found');
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        if (typeof body.name === 'string' && body.name.trim()) role.name = body.name.trim();
        if (typeof body.color_hex === 'string') role.color_hex = body.color_hex;
        if (typeof body.sort_order === 'number') role.sort_order = body.sort_order;
        if (body.permissions && typeof body.permissions === 'object') {
          const perms = body.permissions as Record<string, unknown>;
          const allowedBranches = new Set(['space_admin', 'chat_access', 'work_scm', 'agent_device']);
          for (const k of Object.keys(perms)) {
            if (!allowedBranches.has(k)) {
              return problemResponse(400, 'validation_error', `Unknown permission branch '${k}'`);
            }
          }
          if (Array.isArray(perms.space_admin)) role.permissions.space_admin = perms.space_admin.map(String);
          if (Array.isArray(perms.chat_access)) role.permissions.chat_access = perms.chat_access.map(String);
          if (Array.isArray(perms.work_scm)) role.permissions.work_scm = perms.work_scm.map(String);
          if (Array.isArray(perms.agent_device)) role.permissions.agent_device = perms.agent_device.map(String);
        }
        return jsonResponse(200, role);
      }

      const guestVisMatch = p.match(/^\/api\/v1\/guests\/([^/]+)\/visibility$/);
      if (req.method === 'PUT' && guestVisMatch) {
        if (!isAdminOrOwner(member)) {
          return problemResponse(403, 'forbidden', 'Only owner or admin can update guest visibility');
        }
        const targetUid = guestVisMatch[1]!;
        const target = members.get(targetUid);
        if (!target) return problemResponse(404, 'not_found', 'Target user not found');
        if (target.base_role !== 'guest') {
          return problemResponse(409, 'conflict', 'Visibility whitelist only applies to guest users');
        }
        const body = await readJsonBody(req);
        if (
          !body ||
          !Array.isArray(body.conversation_ids) ||
          !Array.isArray(body.work_item_ids) ||
          !Array.isArray(body.milestone_ids)
        ) {
          return problemResponse(
            400,
            'validation_error',
            'conversation_ids, work_item_ids, and milestone_ids arrays are required',
          );
        }
        const rec: GuestVisibilityRecord = {
          user_id: targetUid,
          conversation_ids: body.conversation_ids.map(String),
          work_item_ids: body.work_item_ids.map(String),
          milestone_ids: body.milestone_ids.map(String),
        };
        guestVisibility.set(targetUid, rec);
        return jsonResponse(200, rec);
      }

      // --- Worker Devices ---
      if (req.method === 'GET' && p === '/api/v1/devices') {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot list worker devices');
        }
        return jsonResponse(200, {
          items: [...workerDevices.values()],
          max_worker_devices: maxWorkerDevices,
        });
      }

      if (req.method === 'POST' && p === '/api/v1/devices') {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot register worker devices');
        }
        const body = await readJsonBody(req);
        if (!body || typeof body.display_name !== 'string' || typeof body.os_platform !== 'string') {
          return problemResponse(400, 'validation_error', 'display_name and os_platform are required');
        }
        let devId: string;
        if (body.id !== undefined) {
          if (typeof body.id !== 'string' || !body.id.startsWith('dev_') || body.id.length <= 4) {
            return problemResponse(400, 'validation_error', 'Worker device id must be a non-empty string starting with dev_');
          }
          devId = body.id;
          if (workerDevices.has(devId)) {
            return problemResponse(409, 'conflict', 'Worker device ID already registered');
          }
        } else {
          devId = genId('dev_');
          while (workerDevices.has(devId)) {
            devId = genId('dev_');
          }
        }
        if (workerDevices.size >= maxWorkerDevices) {
          return problemResponse(
            403,
            'worker_quota_exceeded',
            `Worker device quota (${maxWorkerDevices}) reached`,
          );
        }
        const dev: WorkerDeviceRecord = {
          id: devId,
          channel_id: channelId,
          owner_user_id: member.user_id,
          display_name: body.display_name,
          os_platform: body.os_platform,
          role_labels: Array.isArray(body.role_labels) ? body.role_labels.map(String) : [],
          capabilities:
            body.capabilities && typeof body.capabilities === 'object'
              ? (body.capabilities as Record<string, unknown>)
              : {},
          buddy_agent_id: typeof body.buddy_agent_id === 'string' ? body.buddy_agent_id : undefined,
          last_seen_at: nowMs(),
          is_online: true,
          created_at: nowMs(),
        };
        workerDevices.set(dev.id, dev);
        for (const conn of connections.values()) {
          if (conn.authenticated && conn.deviceId === dev.id && conn.userId !== member.user_id) {
            conn.deviceRole = 'viewer';
            conn.ws.close(4003, 'forbidden');
          }
        }
        return jsonResponse(201, dev);
      }

      const devDelMatch = p.match(/^\/api\/v1\/devices\/([^/]+)$/);
      if (req.method === 'DELETE' && devDelMatch) {
        const devId = devDelMatch[1]!;
        const dev = workerDevices.get(devId);
        if (!dev) {
          return problemResponse(404, 'not_found', 'Worker device not found');
        }
        if (!isAdminOrOwner(member) && dev.owner_user_id !== member.user_id) {
          return problemResponse(403, 'forbidden', 'Only owner, admin, or device owner can delete worker device');
        }
        workerDevices.delete(devId);
        for (const conn of connections.values()) {
          if (conn.authenticated && conn.deviceId === devId) {
            conn.deviceRole = 'viewer';
            conn.ws.close(4003, 'device_deleted');
          }
        }
        const delTs = nowMs();
        for (const exec of executions.values()) {
          if (
            exec.worker_device_id === devId &&
            exec.status !== 'completed' &&
            exec.status !== 'failed' &&
            exec.status !== 'cancelled'
          ) {
            exec.status = 'cancelled';
            exec.updated_at = delTs;
            cleanupStreamsForExec(exec.id);
          }
        }
        for (let i = execOutbox.length - 1; i >= 0; i--) {
          const ev = execOutbox[i]!;
          if (ev.targetDeviceIds && ev.targetDeviceIds.includes(devId)) {
            ev.targetDeviceIds = ev.targetDeviceIds.filter((id) => id !== devId);
            if (ev.targetDeviceIds.length === 0) {
              ev.invalidated = true;
              execOutbox.splice(i, 1);
            }
          }
        }
        return jsonResponse(200, { deleted: true, id: devId });
      }

      // --- Agents & NL Permissions Compiler ---
      if (req.method === 'GET' && p === '/api/v1/agents') {
        if (member.base_role === 'guest') {
          return jsonResponse(200, { items: [] });
        }
        return jsonResponse(200, { items: [...agents.values()] });
      }

      if (req.method === 'POST' && p === '/api/v1/agents') {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot register agents');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const devId = typeof body.worker_device_id === 'string' ? body.worker_device_id : '';
        const slug = typeof body.core_agent_slug === 'string' ? body.core_agent_slug.trim() : '';
        const handle = typeof body.handle === 'string' ? body.handle.trim() : '';
        const displayName = typeof body.display_name === 'string' ? body.display_name.trim() : '';
        if (!devId || !slug || !handle || !displayName) {
          return problemResponse(
            400,
            'validation_error',
            'worker_device_id, core_agent_slug, handle, and display_name are required',
          );
        }
        if (!workerDevices.has(devId)) {
          return problemResponse(404, 'not_found', `Worker device '${devId}' not found`);
        }
        for (const existing of agents.values()) {
          if (existing.handle.toLowerCase() === handle.toLowerCase()) {
            return problemResponse(409, 'conflict', `Agent handle '@${handle}' already exists in channel`);
          }
        }
        const t = nowMs();
        const agt: AgentProfileRecord = {
          id: genId('agt_'),
          channel_id: channelId,
          owner_user_id: member.user_id,
          worker_device_id: devId,
          core_agent_slug: slug,
          handle,
          display_name: displayName,
          avatar_pet_key: typeof body.avatar_pet_key === 'string' ? body.avatar_pet_key : 'pet_default',
          bio_card:
            body.bio_card && typeof body.bio_card === 'object'
              ? (body.bio_card as Record<string, unknown>)
              : {},
          default_reply_mode:
            body.default_reply_mode === 'autonomous_observe' ? 'autonomous_observe' : 'mention_only',
          approval_target: body.approval_target === 'requester' ? 'requester' : 'owner',
          state: 'active',
          trusted_peer_ids: [],
          created_at: t,
          updated_at: t,
        };
        agents.set(agt.id, agt);
        return jsonResponse(201, agt);
      }

      const agentPatchMatch = p.match(/^\/api\/v1\/agents\/([^/]+)\/card$/);
      if (req.method === 'PATCH' && agentPatchMatch) {
        const agt = agents.get(agentPatchMatch[1]!);
        if (!agt) return problemResponse(404, 'agent_not_found', 'Agent profile not found');
        if (!isAdminOrOwner(member) && agt.owner_user_id !== member.user_id) {
          return problemResponse(403, 'forbidden', 'Only agent owner or channel admin can edit agent card');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        if (typeof body.display_name === 'string') agt.display_name = body.display_name;
        if (typeof body.avatar_pet_key === 'string') agt.avatar_pet_key = body.avatar_pet_key;
        if (body.bio_card && typeof body.bio_card === 'object') {
          agt.bio_card = body.bio_card as Record<string, unknown>;
        }
        if (body.default_reply_mode === 'mention_only' || body.default_reply_mode === 'autonomous_observe') {
          agt.default_reply_mode = body.default_reply_mode;
        }
        if (body.approval_target === 'owner' || body.approval_target === 'requester') {
          agt.approval_target = body.approval_target;
        }
        if (Array.isArray(body.trusted_peer_ids)) {
          agt.trusted_peer_ids = body.trusted_peer_ids.map(String);
        }
        if (body.state === 'active' || body.state === 'disabled') {
          agt.state = body.state;
        }
        agt.updated_at = nowMs();
        return jsonResponse(200, agt);
      }

      if (req.method === 'POST' && p === '/api/v1/permissions/compile-nl') {
        if (!isAdminOrOwner(member)) {
          return problemResponse(403, 'forbidden', 'Only owner or admin can compile NL permissions');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const targetType = body.target_type;
        const targetId = typeof body.target_id === 'string' ? body.target_id : '';
        const instruction = typeof body.instruction === 'string' ? body.instruction.trim() : '';

        if ((targetType !== 'agent' && targetType !== 'role_tag') || !targetId || !instruction) {
          return problemResponse(
            400,
            'validation_error',
            'target_type (agent|role_tag), target_id, and non-empty instruction are required',
          );
        }
        if (targetType === 'agent' && !agents.has(targetId)) {
          return problemResponse(404, 'agent_not_found', `Agent '${targetId}' not found`);
        }
        if (targetType === 'role_tag' && !roles.has(targetId)) {
          return problemResponse(404, 'not_found', `RoleTag '${targetId}' not found`);
        }

        const lower = instruction.toLowerCase();
        const actions: string[] = [];
        const requireApprovalOn: string[] = [];
        const denyActions: string[] = [];

        if (lower.includes('run_test') || lower.includes('test')) actions.push('run_test');
        if (lower.includes('read') || lower.includes('view')) actions.push('read_workspace');
        if (lower.includes('edit') || lower.includes('write')) actions.push('edit_code');
        if (lower.includes('invoke')) actions.push('invoke');
        if (actions.length === 0) actions.push('run_test');

        if (lower.includes('approval') && lower.includes('git_push')) requireApprovalOn.push('git_push');
        if (lower.includes('approval') && lower.includes('rm')) requireApprovalOn.push('rm');
        if (lower.includes('approval') && lower.includes('fs.write')) requireApprovalOn.push('fs.write');
        if (lower.includes('deny') && lower.includes('delete')) denyActions.push('delete');

        const proposedGrants: Array<Record<string, unknown>> = [
          {
            subject_kind: targetType === 'agent' ? 'agent' : 'role_tag',
            subject_id: targetId,
            resource_kind: lower.includes('invoke') ? 'agent' : 'repo_workspace',
            resource_id: targetId,
            actions,
            constraints: {
              ...(requireApprovalOn.length > 0 ? { require_owner_approval_on: requireApprovalOn } : {}),
              ...(denyActions.length > 0 ? { deny_actions: denyActions } : {}),
            },
            source_prompt: instruction,
          },
        ];

        const existing = permissionGrants.get(`${targetType}:${targetId}`) ?? [];
        const diffSummary = proposedGrants.map((pg) => ({
          op: existing.length > 0 ? 'modify' : 'add',
          subject_kind: String(pg.subject_kind),
          subject_id: String(pg.subject_id),
          resource_kind: String(pg.resource_kind),
          resource_id: String(pg.resource_id),
          before_actions: existing[0]?.actions ?? [],
          after_actions: pg.actions as string[],
          constraints: pg.constraints as Record<string, unknown>,
          summary: `${existing.length > 0 ? 'Modify' : 'Add'} grants on ${String(pg.resource_kind)} (${(pg.actions as string[]).join(', ')})`,
        }));

        // IMPORTANT: compile-nl NEVER persists to permissionGrants!
        return jsonResponse(200, {
          proposed_grants: proposedGrants,
          diff_summary: diffSummary,
          warnings: requireApprovalOn.length === 0 && actions.includes('edit_code')
            ? ['Write actions enabled without explicit approval gate']
            : [],
          source_prompt: instruction,
        });
      }

      if (req.method === 'PUT' && p === '/api/v1/permissions/grants') {
        if (!isAdminOrOwner(member)) {
          return problemResponse(403, 'forbidden', 'Only owner or admin can update permission grants');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const targetType = body.target_type;
        const targetId = typeof body.target_id === 'string' ? body.target_id : '';
        const sourcePrompt = typeof body.source_prompt === 'string' ? body.source_prompt : undefined;
        const grantsRaw = Array.isArray(body.grants) ? body.grants : null;

        if ((targetType !== 'agent' && targetType !== 'role_tag') || !targetId || !grantsRaw) {
          return problemResponse(
            400,
            'validation_error',
            'target_type, target_id, and grants[] are required',
          );
        }
        if (targetType === 'agent' && !agents.has(targetId)) {
          return problemResponse(404, 'agent_not_found', `Agent '${targetId}' not found`);
        }
        if (targetType === 'role_tag' && !roles.has(targetId)) {
          return problemResponse(404, 'not_found', `RoleTag '${targetId}' not found`);
        }

        const t = nowMs();
        const stored: PermissionGrantRecord[] = grantsRaw.map((gRaw) => {
          const g = (gRaw ?? {}) as Record<string, unknown>;
          return {
            id: genId('grt_'),
            channel_id: channelId,
            subject_kind: (g.subject_kind as PermissionGrantRecord['subject_kind']) ?? 'agent',
            subject_id: typeof g.subject_id === 'string' ? g.subject_id : targetId,
            resource_kind: (g.resource_kind as PermissionGrantRecord['resource_kind']) ?? 'repo_workspace',
            resource_id: typeof g.resource_id === 'string' ? g.resource_id : targetId,
            actions: Array.isArray(g.actions) ? g.actions.map(String) : [],
            constraints:
              g.constraints && typeof g.constraints === 'object'
                ? (g.constraints as Record<string, unknown>)
                : {},
            source_prompt: typeof g.source_prompt === 'string' ? g.source_prompt : sourcePrompt,
            created_by: member.user_id,
            created_at: t,
          };
        });
        permissionGrants.set(`${targetType}:${targetId}`, stored);
        return jsonResponse(200, { items: stored });
      }

      // --- Work Center, Milestones, DAG ---
      if (req.method === 'GET' && p === '/api/v1/work/views/query') {
        const statusFilter = url.searchParams.get('status');
        const assigneeFilter = url.searchParams.get('assignee_id');
        const milestoneFilter = url.searchParams.get('milestone_id');
        const labelFilter = url.searchParams.get('label');
        const fromTsRaw = url.searchParams.get('from_ts');
        const toTsRaw = url.searchParams.get('to_ts');
        const fromTs = fromTsRaw !== null ? Number(fromTsRaw) : null;
        const toTs = toTsRaw !== null ? Number(toTsRaw) : null;

        const visibleItems = [...workItems.values()].filter((w) => {
          if (!canAccessWorkItem(member.user_id, w)) return false;
          if (statusFilter && w.status !== statusFilter) return false;
          if (assigneeFilter && w.assignee_id !== assigneeFilter) return false;
          if (milestoneFilter && w.milestone_id !== milestoneFilter) return false;
          if (labelFilter && !w.labels.includes(labelFilter)) return false;
          if (fromTs !== null && Number.isFinite(fromTs) && (w.due_at ?? w.start_at ?? 0) < fromTs) {
            return false;
          }
          if (toTs !== null && Number.isFinite(toTs) && (w.start_at ?? w.due_at ?? Infinity) > toTs) {
            return false;
          }
          return true;
        });

        const visibleItemIds = new Set(visibleItems.map((i) => i.id));
        const visibleMilestones = [...milestones.values()].filter((m) =>
          canAccessMilestone(member.user_id, m),
        );
        const visibleDeps = [...dependencies.values()].filter(
          (d) => visibleItemIds.has(d.predecessor_id) && visibleItemIds.has(d.successor_id),
        );

        return jsonResponse(200, {
          items: visibleItems.map(serializeWorkItem),
          milestones: visibleMilestones,
          dependencies: visibleDeps,
          scm_links: [],
        });
      }

      if (req.method === 'POST' && p === '/api/v1/work/items') {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot create work items');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        if ('start_date' in body || 'due_date' in body) {
          return problemResponse(
            400,
            'validation_error',
            'Use canonical start_at and due_at UTC epoch ms fields instead of start_date/due_date',
          );
        }
        const title = typeof body.title === 'string' ? body.title.trim() : '';
        if (!title) return problemResponse(400, 'validation_error', 'title is required');

        const status =
          typeof body.status === 'string' ? body.status : 'todo';
        if (!VALID_WORK_STATUSES.has(status)) {
          return problemResponse(400, 'validation_error', `Invalid work item status '${status}'`);
        }
        const priority =
          typeof body.priority === 'string' ? body.priority : 'medium';
        if (!VALID_WORK_PRIORITIES.has(priority)) {
          return problemResponse(400, 'validation_error', `Invalid work item priority '${priority}'`);
        }

        const startAt = typeof body.start_at === 'number' ? body.start_at : null;
        const dueAt = typeof body.due_at === 'number' ? body.due_at : null;
        if (startAt !== null && dueAt !== null && dueAt < startAt) {
          return problemResponse(400, 'validation_error', 'due_at must be >= start_at');
        }
        const progressPct = typeof body.progress_pct === 'number' ? body.progress_pct : 0;
        if (!Number.isInteger(progressPct) || progressPct < 0 || progressPct > 100) {
          return problemResponse(400, 'validation_error', 'progress_pct must be integer 0..100');
        }

        const sourceConvId =
          typeof body.source_conversation_id === 'string' ? body.source_conversation_id : null;
        const sourceMsgIds = Array.isArray(body.source_message_ids)
          ? body.source_message_ids.map(String)
          : [];
        if (sourceConvId) {
          const conv = conversations.get(sourceConvId);
          if (!conv) {
            return problemResponse(404, 'conversation_not_found', 'source_conversation_id not found');
          }
          if (!canAccessConversation(member.user_id, conv)) {
            return problemResponse(403, 'forbidden', 'Cannot access source conversation');
          }
          for (const mid of sourceMsgIds) {
            const msg = messageById.get(mid);
            if (!msg || msg.conversation_id !== sourceConvId) {
              return problemResponse(
                400,
                'validation_error',
                `Source message '${mid}' not found in conversation '${sourceConvId}'`,
              );
            }
          }
        } else if (sourceMsgIds.length > 0) {
          return problemResponse(
            400,
            'validation_error',
            'source_conversation_id is required when source_message_ids is provided',
          );
        }

        const assigneeKind =
          body.assignee_kind === 'user' || body.assignee_kind === 'agent' ? body.assignee_kind : null;
        const assigneeId = typeof body.assignee_id === 'string' ? body.assignee_id : null;
        let assignedAgent: AgentProfileRecord | undefined;
        if (assigneeKind === 'agent') {
          if (!assigneeId) {
            return problemResponse(400, 'validation_error', 'assignee_id required for agent assignee');
          }
          assignedAgent = agents.get(assigneeId);
          if (!assignedAgent) {
            return problemResponse(404, 'agent_not_found', `Agent '${assigneeId}' not found`);
          }
          if (assignedAgent.state === 'disabled') {
            return problemResponse(409, 'agent_disabled', 'Cannot assign work item to disabled agent');
          }
          const permCheck = checkUserCanInvokeAgent(member.user_id, assignedAgent);
          if (!permCheck.allowed) {
            return problemResponse(403, 'forbidden', permCheck.reason ?? 'Forbidden agent assignment');
          }
          const execCheck = validateExecutionCreation({
            agent: assignedAgent,
            parentExecutionId: null,
          });
          if (!execCheck.ok) {
            return problemResponse(execCheck.status, execCheck.code, execCheck.message);
          }
        }

        if (typeof body.milestone_id === 'string' && !milestones.has(body.milestone_id)) {
          return problemResponse(404, 'not_found', `Milestone '${body.milestone_id}' not found`);
        }

        const t = nowMs();
        const item: WorkItemRecord = {
          id: genId('wrk_'),
          channel_id: channelId,
          title,
          description_md: typeof body.description_md === 'string' ? body.description_md : '',
          status: status as WorkItemRecord['status'],
          priority: priority as WorkItemRecord['priority'],
          assignee_kind: assigneeKind,
          assignee_id: assigneeId,
          reviewer_user_id: typeof body.reviewer_user_id === 'string' ? body.reviewer_user_id : null,
          milestone_id: typeof body.milestone_id === 'string' ? body.milestone_id : null,
          start_at: startAt,
          due_at: dueAt,
          progress_pct: progressPct,
          board_order: typeof body.board_order === 'number' ? body.board_order : workItems.size * 1000,
          labels: Array.isArray(body.labels) ? body.labels.map(String) : [],
          source_conversation_id: sourceConvId,
          source_message_ids: sourceMsgIds,
          created_by: member.user_id,
          created_at: t,
          updated_at: t,
        };
        workItems.set(item.id, item);

        const serializedItem = serializeWorkItem(item);
        recordAndBroadcastExec('exec.work_updated', {
          channel_id: channelId,
          change_kind: 'item.created',
          work_item: serializedItem,
          work_item_id: item.id,
        });

        // Chat-to-Task Path 2: post work_card back to source conversation & dispatch if assigned to agent
        if (sourceConvId) {
          const conv = conversations.get(sourceConvId)!;
          persistAndFanoutMessage({
            conversation: conv,
            senderKind: 'system',
            senderId: member.user_id,
            clientMsgId: genId('cmsg_'),
            threadRootId: sourceMsgIds[0] ?? null,
            replyToId: sourceMsgIds[0] ?? null,
            kind: 'work_card',
            bodyText: `Work item created: ${item.title} (${item.id})`,
            payloadJson: {
              work_item_id: item.id,
              title: item.title,
              status: item.status,
            },
          });
        }

        if (assignedAgent) {
          const targetConv =
            (sourceConvId ? conversations.get(sourceConvId) : undefined) ??
            conversations.get(generalConvId)!;
          createAndAssignExecution({
            agent: assignedAgent,
            conversation: targetConv,
            requesterUserId: member.user_id,
            prompt: `${item.title}\n${item.description_md}`.trim(),
            workItemId: item.id,
            triggerMessageId: sourceMsgIds[0] ?? null,
            parentExecutionId: null,
          });
        }

        return jsonResponse(201, serializedItem);
      }

      const workPatchMatch = p.match(/^\/api\/v1\/work\/items\/([^/]+)$/);
      if (req.method === 'PATCH' && workPatchMatch) {
        const item = workItems.get(workPatchMatch[1]!);
        if (!item) return problemResponse(404, 'work_item_not_found', 'Work item not found');
        if (member.base_role === 'guest') {
          if (!canAccessWorkItem(member.user_id, item) || !hasRolePermission(member, 'work_scm', 'edit_work_item')) {
            return problemResponse(403, 'forbidden', 'Guest cannot edit work items');
          }
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        if ('start_date' in body || 'due_date' in body) {
          return problemResponse(400, 'validation_error', 'Use start_at and due_at instead of start_date/due_date');
        }
        const nextStart = body.start_at !== undefined ? (body.start_at as number | null) : item.start_at;
        const nextDue = body.due_at !== undefined ? (body.due_at as number | null) : item.due_at;
        if (nextStart !== null && nextDue !== null && nextDue < nextStart) {
          return problemResponse(400, 'validation_error', 'due_at must be >= start_at');
        }
        if (body.progress_pct !== undefined) {
          const pct = Number(body.progress_pct);
          if (!Number.isInteger(pct) || pct < 0 || pct > 100) {
            return problemResponse(400, 'validation_error', 'progress_pct must be integer 0..100');
          }
          item.progress_pct = pct;
        }
        if (typeof body.status === 'string') {
          if (!VALID_WORK_STATUSES.has(body.status)) {
            return problemResponse(400, 'validation_error', `Invalid status '${body.status}'`);
          }
          item.status = body.status as WorkItemRecord['status'];
        }
        if (typeof body.priority === 'string') {
          if (!VALID_WORK_PRIORITIES.has(body.priority)) {
            return problemResponse(400, 'validation_error', `Invalid priority '${body.priority}'`);
          }
          item.priority = body.priority as WorkItemRecord['priority'];
        }
        if (typeof body.title === 'string' && body.title.trim()) item.title = body.title.trim();
        if (typeof body.description_md === 'string') item.description_md = body.description_md;
        if (body.board_order !== undefined) item.board_order = Number(body.board_order);
        if (body.milestone_id !== undefined) item.milestone_id = body.milestone_id as string | null;
        if (body.assignee_kind !== undefined) {
          item.assignee_kind = body.assignee_kind as 'user' | 'agent' | null;
        }
        if (body.assignee_id !== undefined) item.assignee_id = body.assignee_id as string | null;
        if (Array.isArray(body.labels)) item.labels = body.labels.map(String);
        item.start_at = nextStart;
        item.due_at = nextDue;
        item.updated_at = nowMs();

        const serialized = serializeWorkItem(item);
        recordAndBroadcastExec('exec.work_updated', {
          channel_id: channelId,
          change_kind: 'item.updated',
          work_item: serialized,
          work_item_id: item.id,
        });
        return jsonResponse(200, serialized);
      }

      if (req.method === 'POST' && p === '/api/v1/work/dependencies') {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot create work dependencies');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const predId = typeof body.predecessor_id === 'string' ? body.predecessor_id : '';
        const succId = typeof body.successor_id === 'string' ? body.successor_id : '';
        const relType =
          typeof body.relation_type === 'string' ? body.relation_type : 'finish_to_start';
        if (!predId || !succId) {
          return problemResponse(400, 'validation_error', 'predecessor_id and successor_id are required');
        }
        if (!VALID_DEPENDENCY_RELATIONS.has(relType)) {
          return problemResponse(400, 'validation_error', `Invalid relation_type '${relType}'`);
        }
        if (!workItems.has(predId) || !workItems.has(succId)) {
          return problemResponse(404, 'work_item_not_found', 'Predecessor or successor work item not found');
        }
        for (const existing of dependencies.values()) {
          if (existing.predecessor_id === predId && existing.successor_id === succId) {
            return problemResponse(409, 'conflict', 'Dependency edge already exists');
          }
        }
        if (hasDependencyCycle(predId, succId)) {
          return problemResponse(
            409,
            'dependency_cycle_detected',
            `Adding edge ${predId} -> ${succId} creates a cycle in the work DAG`,
          );
        }
        const dep: WorkDependencyRecord = {
          id: genId('dep_'),
          channel_id: channelId,
          predecessor_id: predId,
          successor_id: succId,
          relation_type: relType as WorkDependencyRecord['relation_type'],
          created_at: nowMs(),
        };
        dependencies.set(dep.id, dep);
        recordAndBroadcastExec('exec.work_updated', {
          channel_id: channelId,
          change_kind: 'dependency.created',
          dependency: dep,
          dependency_id: dep.id,
        });
        return jsonResponse(201, dep);
      }

      const depDelMatch = p.match(/^\/api\/v1\/work\/dependencies\/([^/]+)$/);
      if (req.method === 'DELETE' && depDelMatch) {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot delete work dependencies');
        }
        const depId = depDelMatch[1]!;
        if (!dependencies.delete(depId)) {
          return problemResponse(404, 'not_found', 'Dependency not found');
        }
        recordAndBroadcastExec('exec.work_updated', {
          channel_id: channelId,
          change_kind: 'dependency.deleted',
          dependency_id: depId,
        });
        return jsonResponse(200, { deleted: true, id: depId });
      }

      if (req.method === 'GET' && p === '/api/v1/work/milestones') {
        const visible = [...milestones.values()].filter((m) => canAccessMilestone(member.user_id, m));
        return jsonResponse(200, { items: visible });
      }

      if (req.method === 'POST' && p === '/api/v1/work/milestones') {
        if (member.base_role === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot create milestones');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const title = typeof body.title === 'string' ? body.title.trim() : '';
        const targetDate = typeof body.target_date === 'number' ? body.target_date : NaN;
        if (!title || !Number.isFinite(targetDate)) {
          return problemResponse(400, 'validation_error', 'title and numeric target_date are required');
        }
        const mls: WorkMilestoneRecord = {
          id: genId('mls_'),
          channel_id: channelId,
          title,
          target_date: targetDate,
          state: body.state === 'closed' ? 'closed' : 'open',
          created_at: nowMs(),
        };
        milestones.set(mls.id, mls);
        recordAndBroadcastExec('exec.work_updated', {
          channel_id: channelId,
          change_kind: 'milestone.created',
          milestone: mls,
        });
        return jsonResponse(201, mls);
      }

      return problemResponse(404, 'not_found', `Unknown endpoint ${req.method} ${p}`);
    },
    websocket: {
      open(ws) {
        const connId = ws.data.connId;
        const state: WsConnState = {
          connId,
          ws,
          authenticated: false,
          userId: '',
          deviceId: '',
          deviceRole: 'viewer',
          baseRole: 'member',
          subscribedExecIds: new Set(),
        };
        state.authTimer = setTimeout(() => {
          activeTimers.delete(state.authTimer!);
          if (!state.authenticated) {
            try {
              ws.close(4001, 'ctrl.hello timeout');
            } catch {
              // ignore
            }
          }
        }, authTimeoutMs);
        activeTimers.add(state.authTimer);
        connections.set(connId, state);
      },
      message(ws, raw) {
        const conn = connections.get(ws.data.connId);
        if (!conn) return;
        if (typeof raw === 'string') {
          ws.close(4002, 'binary frame required');
          return;
        }
        const buf = raw instanceof Uint8Array ? raw : new Uint8Array(raw);

        // Strict pre-decode frame checks
        if (buf.byteLength < 16) {
          ws.close(4002, 'frame shorter than 16 bytes');
          return;
        }
        const view = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
        const magic = view.getUint8(0);
        const version = view.getUint8(1);
        const ch = view.getUint8(2);
        const ft = view.getUint8(3);
        const payloadLen = view.getUint32(12, false);

        if (magic !== 0x44 || version !== 0x01 || ch > 0x04 || ft < 0x01 || ft > 0x05) {
          ws.close(4002, 'invalid frame header');
          return;
        }
        if (payloadLen > MAX_PAYLOAD_BYTES) {
          ws.close(4002, 'payload exceeds 4 MiB limit');
          return;
        }
        if (buf.byteLength !== 16 + payloadLen) {
          ws.close(4002, 'truncated frame or trailing bytes');
          return;
        }

        let frame;
        try {
          frame = decodeFrame(buf).frame;
        } catch {
          ws.close(4002, 'malformed frame');
          return;
        }

        if ((frame.flags & FrameFlags.COMPRESSED_ZSTD) !== 0) {
          try {
            frame = {
              ...frame,
              payload: decompressZstdStrict(frame.payload),
            };
          } catch {
            ws.close(4002, 'zstd decompression failed');
            return;
          }
        }

        if (!conn.authenticated) {
          if (frame.channelId !== ChannelId.CTRL || frame.frameType !== FrameType.JSON_EVENT) {
            sendErrorAck(ws, frame.channelId, frame.reqId, 'unauthenticated', 'ctrl.hello must be the first packet');
            ws.close(4003, 'unauthenticated');
            return;
          }
          let env: { op: string; data: Record<string, unknown> };
          try {
            env = decodeJsonPayload<{ op: string; data: Record<string, unknown> }>(frame);
          } catch {
            sendErrorAck(ws, ChannelId.CTRL, frame.reqId, 'validation_error', 'Malformed JSON envelope');
            ws.close(4002, 'invalid json');
            return;
          }
          if (env.op !== 'ctrl.hello' || !env.data || typeof env.data !== 'object') {
            sendErrorAck(ws, ChannelId.CTRL, frame.reqId, 'unauthenticated', 'Expected ctrl.hello');
            ws.close(4003, 'unauthenticated');
            return;
          }

          const token = typeof env.data.token === 'string' ? env.data.token : '';
          const deviceId = typeof env.data.device_id === 'string' ? env.data.device_id.trim() : '';
          const clientKind = env.data.client_kind;
          const requestedDeviceRole = env.data.device_role;

          if (
            !token ||
            !deviceId ||
            (clientKind !== 'desktop_aot' && clientKind !== 'pwa_wasm') ||
            (requestedDeviceRole !== 'worker' && requestedDeviceRole !== 'viewer')
          ) {
            sendErrorAck(
              ws,
              ChannelId.CTRL,
              frame.reqId,
              'validation_error',
              'ctrl.hello missing token, device_id, client_kind, or device_role',
            );
            ws.close(4003, 'invalid ctrl.hello');
            return;
          }

          const verified = verifyJwtEdDsa(token, jwksKeyPair.publicKeyPem, {
            expectedAud: channelId,
            nowSec: Math.floor(nowMs() / 1000),
          });
          if (!verified.valid) {
            sendErrorAck(
              ws,
              ChannelId.CTRL,
              frame.reqId,
              'unauthorized',
              `Invalid ChannelTicket: ${verified.reason ?? 'unknown'}`,
            );
            ws.close(4003, verified.reason ?? 'unauthorized');
            return;
          }

          const uid = String(verified.payload.sub || '');
          const member = members.get(uid);
          if (!member) {
            sendErrorAck(ws, ChannelId.CTRL, frame.reqId, 'forbidden', 'User is not a member of this channel');
            ws.close(4003, 'forbidden');
            return;
          }

          const subs = Array.isArray(env.data.subscriptions) ? env.data.subscriptions : [];
          for (const subRaw of subs) {
            const sub = (subRaw ?? {}) as Record<string, unknown>;
            if (typeof sub.after_seq !== 'number' || !Number.isInteger(sub.after_seq) || sub.after_seq < 0) {
              sendErrorAck(ws, ChannelId.CTRL, frame.reqId, 'validation_error', 'after_seq must be >= 0');
              ws.close(4002, 'invalid after_seq');
              return;
            }
          }

          const registeredDev = workerDevices.get(deviceId);
          if (registeredDev && registeredDev.owner_user_id !== member.user_id) {
            sendErrorAck(
              ws,
              ChannelId.CTRL,
              frame.reqId,
              'forbidden',
              'Cannot authenticate as another user registered worker device',
            );
            ws.close(4003, 'forbidden');
            return;
          }

          let effectiveDeviceRole: 'worker' | 'viewer' = requestedDeviceRole;
          let downgradeReason: string | undefined;
          if (requestedDeviceRole === 'worker') {
            if (member.base_role === 'guest') {
              sendErrorAck(
                ws,
                ChannelId.CTRL,
                frame.reqId,
                'forbidden',
                'Guests cannot connect as worker devices',
              );
              ws.close(4003, 'forbidden');
              return;
            }
            if (!registeredDev && workerDevices.size >= maxWorkerDevices) {
              effectiveDeviceRole = 'viewer';
              downgradeReason = 'worker_quota_exceeded';
            }
          }

          conn.authenticated = true;
          conn.userId = member.user_id;
          conn.deviceId = deviceId;
          conn.deviceRole = effectiveDeviceRole;
          conn.baseRole = member.base_role;
          if (conn.authTimer) {
            clearTimeout(conn.authTimer);
            activeTimers.delete(conn.authTimer);
            conn.authTimer = undefined;
          }

          const gaps: Array<{ conversation_id: string; server_last_seq: number; has_gap: boolean }> = [];
          const replayMessages: Array<{ conv: ConversationRecord; msg: MessageRecord }> = [];

          for (const subRaw of subs) {
            const sub = subRaw as { conversation_id: string; after_seq: number };
            const conv = conversations.get(sub.conversation_id);
            if (!conv || !canAccessConversation(member.user_id, conv)) {
              gaps.push({
                conversation_id: sub.conversation_id,
                server_last_seq: 0,
                has_gap: false,
              });
              continue;
            }
            const hasGap = conv.last_seq > sub.after_seq;
            gaps.push({
              conversation_id: conv.id,
              server_last_seq: conv.last_seq,
              has_gap: hasGap,
            });
            if (hasGap) {
              const msgs = (messagesByConv.get(conv.id) ?? []).filter((m) => m.seq > sub.after_seq);
              for (const m of msgs) {
                replayMessages.push({ conv, msg: m });
              }
            }
          }

          const execCursor = typeof env.data.exec_cursor === 'number' ? env.data.exec_cursor : 0;
          const pendingExec = execOutbox.filter((ev) => {
            if (ev.invalidated || ev.execSeq <= execCursor) return false;
            if (ev.targetDeviceIds && ev.targetDeviceIds.length > 0) {
              if (!isAuthorizedWorkerConn(conn) || !ev.targetDeviceIds.includes(deviceId)) {
                return false;
              }
              const reg = workerDevices.get(deviceId);
              if (!reg || (ev.targetOwnerUserId && reg.owner_user_id !== ev.targetOwnerUserId)) {
                return false;
              }
              if (ev.targetOwnerUserId && ev.targetOwnerUserId !== conn.userId) {
                return false;
              }
              return true;
            }
            if (ev.targetUserIds && ev.targetUserIds.length > 0) {
              return ev.targetUserIds.includes(member.user_id);
            }
            if (member.base_role === 'guest') {
              const vis = guestVisibility.get(member.user_id);
              const cid = typeof ev.data.conversation_id === 'string' ? ev.data.conversation_id : '';
              const wid = typeof ev.data.work_item_id === 'string' ? ev.data.work_item_id : '';
              return Boolean((cid && vis?.conversation_ids.includes(cid)) || (wid && vis?.work_item_ids.includes(wid)));
            }
            return true;
          });

          sendWsJson(
            ws,
            ChannelId.CTRL,
            'ctrl.hello_ok',
            {
              user: {
                id: member.user_id,
                handle: member.handle,
                display_name: member.display_name,
                avatar_url: member.avatar_url,
                status_text: '',
              },
              channel_id: channelId,
              effective_role: member.base_role,
              effective_device_role: effectiveDeviceRole,
              ...(downgradeReason ? { downgrade_reason: downgradeReason } : {}),
              quota_state: {
                channel_id: channelId,
                state: readonlyExpired ? 'readonly_expired' : 'active',
                source: 'free_default',
                plan_tier: 'free',
                singleton_lock: hostMode === 'selfhost',
                max_members: maxMembers,
                max_worker_devices: maxWorkerDevices,
                current_members: members.size,
                current_workers: workerDevices.size,
                relay_enabled: hostMode !== 'official_free',
                allow_local_auth: true,
              },
              server_time: nowMs(),
              gaps,
              pending_exec_events: pendingExec.length,
            },
            {
              reqId: frame.reqId,
              frameType: FrameType.ACK,
            },
          );

          // Ordered replay of missed IM events
          for (const item of replayMessages) {
            sendWsJson(ws, ChannelId.IM, 'im.event', {
              event_kind: 'message.created',
              channel_id: channelId,
              conversation_id: item.conv.id,
              seq: item.msg.seq,
              message: serializeMessage(item.msg),
            });
          }

          // Ordered replay of pending exec events
          for (const ev of pendingExec) {
            sendWsJson(ws, ChannelId.EXEC, ev.op, { ...ev.data, exec_seq: ev.execSeq });
            if (isAuthorizedWorkerConn(conn) && ev.targetDeviceIds?.includes(deviceId)) {
              ev.deliveredToWorkerAt = nowMs();
            }
          }
          return;
        }

        // Authenticated frame handling
        if (frame.frameType === FrameType.PING) {
          sendWsBytes(
            ws,
            encodeFrame({
              channelId: ChannelId.CTRL,
              frameType: FrameType.PONG,
              flags: FrameFlags.NONE,
              reqId: frame.reqId,
              payload: frame.payload,
            }),
          );
          return;
        }

        if (frame.frameType === FrameType.BINARY_CHUNK) {
          if (frame.channelId !== ChannelId.STREAM) {
            sendErrorAck(ws, frame.channelId, frame.reqId, 'validation_error', 'BINARY_CHUNK only supported on stream channel');
            return;
          }
          if (!isAuthorizedWorkerConn(conn)) {
            sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'forbidden', 'Only owning worker device can emit BINARY_CHUNK');
            return;
          }
          const workerStreamKey = `${conn.deviceId}:${frame.reqId}`;
          let execId = frame.reqId !== 0 ? workerStreamKeyToExec.get(workerStreamKey) : undefined;
          let targetSubs: Set<string> | undefined;
          if (frame.reqId === 0) {
            const matchingUnkeyed = [...unkeyedStreamSubs.entries()].filter(([id, subSet]) => {
              if (subSet.size === 0) return false;
              const e = executions.get(id);
              const reg = workerDevices.get(conn.deviceId);
              return (
                e &&
                reg &&
                e.worker_device_id === conn.deviceId &&
                reg.owner_user_id === e.worker_owner_user_id &&
                (e.status === 'running' || e.status === 'queued' || e.status === 'awaiting_approval')
              );
            });
            if (matchingUnkeyed.length === 1) {
              execId = matchingUnkeyed[0]![0];
              targetSubs = matchingUnkeyed[0]![1];
            }
          } else if (execId) {
            targetSubs = keyedStreamSubs.get(`${execId}:${frame.reqId}`);
          }
          if (!execId) {
            sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'not_found', 'No active subscribed stream for stream_id');
            return;
          }
          const exec = executions.get(execId);
          const reg = workerDevices.get(conn.deviceId);
          if (
            !exec ||
            exec.worker_device_id !== conn.deviceId ||
            !reg ||
            reg.owner_user_id !== exec.worker_owner_user_id
          ) {
            sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'forbidden', 'Non-owning worker cannot emit BINARY_CHUNK');
            return;
          }
          if (!targetSubs || targetSubs.size === 0) return;
          const outBytes = encodeFrame({
            channelId: ChannelId.STREAM,
            frameType: FrameType.BINARY_CHUNK,
            flags: FrameFlags.NONE,
            reqId: frame.reqId,
            payload: frame.payload,
          });
          for (const subConnId of targetSubs) {
            const subConn = connections.get(subConnId);
            if (subConn && subConn.authenticated) {
              sendWsBytes(subConn.ws, outBytes);
            }
          }
          return;
        }

        if (frame.frameType !== FrameType.JSON_EVENT) {
          return;
        }

        let env: { op: string; data: Record<string, unknown> };
        try {
          env = decodeJsonPayload<{ op: string; data: Record<string, unknown> }>(frame);
        } catch {
          sendErrorAck(ws, frame.channelId, frame.reqId, 'validation_error', 'Invalid JSON envelope');
          return;
        }

        const data = (env.data ?? {}) as Record<string, unknown>;

        // --- IM Channel ---
        if (frame.channelId === ChannelId.IM) {
          if (env.op === 'im.send') {
            if (readonlyExpired) {
              sendErrorAck(ws, ChannelId.IM, frame.reqId, 'readonly_expired', 'Server is in readonly_expired mode');
              return;
            }
            const clientMsgId = typeof data.client_msg_id === 'string' ? data.client_msg_id.trim() : '';
            const convId = typeof data.conversation_id === 'string' ? data.conversation_id : '';
            const kind = typeof data.kind === 'string' ? data.kind : '';
            const body = typeof data.body === 'string' ? data.body : '';
            if (!clientMsgId || !VALID_MESSAGE_KINDS.has(kind)) {
              sendErrorAck(ws, ChannelId.IM, frame.reqId, 'validation_error', 'Valid client_msg_id and kind required');
              return;
            }
            const conv = conversations.get(convId);
            if (!conv) {
              sendErrorAck(ws, ChannelId.IM, frame.reqId, 'conversation_not_found', 'Conversation not found');
              return;
            }
            if (!canAccessConversation(conn.userId, conv)) {
              sendErrorAck(ws, ChannelId.IM, frame.reqId, 'forbidden', 'Not authorized to send to conversation');
              return;
            }

            // Validate attachments if provided
            let attachmentIds: string[] | undefined;
            if (data.attachments !== undefined) {
              if (!Array.isArray(data.attachments) || data.attachments.some((x) => typeof x !== 'string')) {
                sendErrorAck(ws, ChannelId.IM, frame.reqId, 'validation_error', 'attachments must be an array of string IDs');
                return;
              }
              attachmentIds = data.attachments as string[];
              for (const attId of attachmentIds) {
                const att = attachments.get(attId);
                if (!att) {
                  sendErrorAck(ws, ChannelId.IM, frame.reqId, 'attachment_not_found', `Attachment '${attId}' not found`);
                  return;
                }
                if (!canAccessAttachment(conn.userId, att)) {
                  sendErrorAck(ws, ChannelId.IM, frame.reqId, 'forbidden', `Not authorized to reference attachment '${attId}'`);
                  return;
                }
                if (att.scope_kind === 'conversation' && att.scope_id !== conv.id) {
                  sendErrorAck(ws, ChannelId.IM, frame.reqId, 'forbidden', `Attachment '${attId}' belongs to a different conversation`);
                  return;
                }
              }
            }

            const payloadJson =
              data.payload_json && typeof data.payload_json === 'object' && !Array.isArray(data.payload_json)
                ? { ...(data.payload_json as Record<string, unknown>) }
                : {};
            if (attachmentIds && attachmentIds.length > 0) {
              payloadJson.attachments = attachmentIds;
            }

            const parentExecId =
              typeof payloadJson.parent_execution_id === 'string'
                ? payloadJson.parent_execution_id
                : null;
            const requestedToolName =
              typeof payloadJson.requested_tool === 'string' ? payloadJson.requested_tool : undefined;

            const mentions = Array.isArray(data.mentions)
              ? (data.mentions as Array<{ kind: 'user' | 'agent'; id: string }>)
              : undefined;
            if (mentions) {
              for (const men of mentions) {
                if (men.kind === 'agent') {
                  const agt = agents.get(men.id);
                  if (!agt) {
                    sendErrorAck(ws, ChannelId.IM, frame.reqId, 'agent_not_found', `Agent '${men.id}' not found`);
                    return;
                  }
                  const permCheck = checkUserCanInvokeAgent(conn.userId, agt);
                  if (!permCheck.allowed) {
                    sendErrorAck(
                      ws,
                      ChannelId.IM,
                      frame.reqId,
                      permCheck.code ?? 'forbidden',
                      permCheck.reason ?? 'Forbidden',
                    );
                    return;
                  }
                  const execValidation = validateExecutionCreation({
                    agent: agt,
                    parentExecutionId: parentExecId,
                    requestedToolName,
                  });
                  if (!execValidation.ok) {
                    sendErrorAck(ws, ChannelId.IM, frame.reqId, execValidation.code, execValidation.message);
                    return;
                  }
                }
              }
            }

            const { message, deduplicated } = persistAndFanoutMessage({
              conversation: conv,
              senderKind: 'user',
              senderId: conn.userId,
              clientMsgId,
              threadRootId: typeof data.thread_root_id === 'string' ? data.thread_root_id : null,
              replyToId: typeof data.reply_to_id === 'string' ? data.reply_to_id : null,
              kind,
              bodyText: body,
              payloadJson,
              mentions,
            });

            sendWsJson(
              ws,
              ChannelId.IM,
              'im.send',
              {
                message_id: message.id,
                conversation_id: conv.id,
                seq: message.seq,
                created_at: message.created_at,
                deduplicated,
              },
              { reqId: frame.reqId, frameType: FrameType.ACK },
            );

            if (!deduplicated) {
              if (mentions) {
                for (const men of mentions) {
                  if (men.kind === 'agent') {
                    const agt = agents.get(men.id)!;
                    const execRes = createAndAssignExecution({
                      agent: agt,
                      conversation: conv,
                      requesterUserId: conn.userId,
                      prompt: body,
                      workItemId: null,
                      triggerMessageId: message.id,
                      parentExecutionId: parentExecId,
                      requestedToolName,
                    });
                    if (!execRes.ok) {
                      sendErrorAck(ws, ChannelId.IM, frame.reqId, execRes.code, execRes.message);
                      return;
                    }
                  }
                }
              }
              triggerAutonomousObservers(conv, message);
            }
            return;
          }

          if (env.op === 'im.read_ack') {
            const convId = typeof data.conversation_id === 'string' ? data.conversation_id : '';
            const readSeq = typeof data.read_seq === 'number' ? data.read_seq : -1;
            const conv = conversations.get(convId);
            if (!conv) {
              sendErrorAck(ws, ChannelId.IM, frame.reqId, 'conversation_not_found', 'Conversation not found');
              return;
            }
            if (!canAccessConversation(conn.userId, conv)) {
              sendErrorAck(ws, ChannelId.IM, frame.reqId, 'forbidden', 'Not authorized');
              return;
            }
            if (!Number.isInteger(readSeq) || readSeq < 0) {
              sendErrorAck(ws, ChannelId.IM, frame.reqId, 'validation_error', 'read_seq must be >= 0');
              return;
            }
            const prev = conv.read_seq_by_user.get(conn.userId) ?? 0;
            const nextRead = Math.max(prev, readSeq);
            conv.read_seq_by_user.set(conn.userId, nextRead);
            if (nextRead >= conv.last_seq) {
              conv.mention_unread_by_user.set(conn.userId, 0);
            }
            const t = nowMs();
            const ackPayload = {
              conversation_id: conv.id,
              scope: data.scope ?? 'channel',
              read_seq: nextRead,
              user_id: conn.userId,
              updated_at: t,
            };
            if ((frame.flags & FrameFlags.EXPECT_ACK) !== 0) {
              sendWsJson(ws, ChannelId.IM, 'im.read_ack', ackPayload, {
                reqId: frame.reqId,
                frameType: FrameType.ACK,
              });
            }
            for (const other of connections.values()) {
              if (other.authenticated && other.userId === conn.userId && other.connId !== conn.connId) {
                sendWsJson(other.ws, ChannelId.IM, 'im.read_ack', ackPayload);
              }
            }
            return;
          }
        }

        // --- EXEC Channel ---
        if (frame.channelId === ChannelId.EXEC) {
          if (env.op === 'exec.lease_renew') {
            if (!isAuthorizedWorkerConn(conn)) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'forbidden', 'Only worker connections can renew execution lease');
              return;
            }
            const execId = typeof data.execution_id === 'string' ? data.execution_id : '';
            const leaseId = typeof data.lease_id === 'string' ? data.lease_id : '';
            const leaseToken = typeof data.lease_token === 'string' ? data.lease_token : '';
            const exec = executions.get(execId);
            if (!exec) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'not_found', 'Execution not found');
              return;
            }
            const reg = workerDevices.get(conn.deviceId);
            if (!reg || reg.owner_user_id !== exec.worker_owner_user_id) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'forbidden', 'Non-owning worker cannot renew execution lease');
              return;
            }
            if (conn.deviceId !== exec.worker_device_id || exec.lease_id !== leaseId || exec.lease_token !== leaseToken) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'invalid_lease', 'Invalid lease credentials or worker');
              return;
            }
            if (exec.status === 'completed' || exec.status === 'failed' || exec.status === 'cancelled') {
              sendErrorAck(
                ws,
                ChannelId.EXEC,
                frame.reqId,
                'conflict',
                `Execution is already finished with status '${exec.status}'`,
              );
              return;
            }
            const t = nowMs();
            if (t > exec.lease_expires_at) {
              exec.status = 'status_uncertain';
              exec.updated_at = t;
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'lease_expired', 'Execution lease expired');
              return;
            }
            exec.lease_expires_at = t + leaseTimeoutSec * 1000;
            if (
              data.phase === 'planning' ||
              data.phase === 'executing' ||
              data.phase === 'awaiting_approval'
            ) {
              exec.phase = data.phase;
            }
            if (typeof data.core_session_id === 'string') exec.core_session_id = data.core_session_id;
            if (typeof data.core_run_id === 'string') exec.core_run_id = data.core_run_id;
            if (typeof data.progress_pct === 'number') exec.progress_pct = data.progress_pct;
            exec.updated_at = t;
            sendWsJson(
              ws,
              ChannelId.EXEC,
              'exec.lease_renew',
              {
                execution_id: exec.id,
                lease_id: exec.lease_id,
                phase: exec.phase,
                lease_expires_at: exec.lease_expires_at,
              },
              { reqId: frame.reqId, frameType: FrameType.ACK },
            );
            return;
          }

          if (env.op === 'exec.approval_requested') {
            if (!isAuthorizedWorkerConn(conn)) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'forbidden', 'Only worker connections can request approval');
              return;
            }
            const execId = typeof data.execution_id === 'string' ? data.execution_id : '';
            const exec = executions.get(execId);
            if (!exec) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'not_found', 'Execution not found');
              return;
            }
            const reg = workerDevices.get(conn.deviceId);
            if (
              conn.deviceId !== exec.worker_device_id ||
              !reg ||
              reg.owner_user_id !== exec.worker_owner_user_id
            ) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'forbidden', 'Non-owning worker cannot request approval');
              return;
            }
            if (exec.status === 'completed' || exec.status === 'failed' || exec.status === 'cancelled') {
              sendErrorAck(
                ws,
                ChannelId.EXEC,
                frame.reqId,
                'conflict',
                `Execution is already finished with status '${exec.status}'`,
              );
              return;
            }
            const t = nowMs();
            const eligible =
              exec.approval_target === 'owner' ? [ownerUserId] : [exec.requester_user_id];
            const conv = conversations.get(exec.conversation_id)!;
            const aprId = genId('apr_');
            const toolName = typeof data.tool_name === 'string' ? data.tool_name : 'unknown_tool';
            const corePermReqId =
              typeof data.core_permission_req_id === 'string' ? data.core_permission_req_id : genId('perm_');

            const { message: cardMsg } = persistAndFanoutMessage({
              conversation: conv,
              senderKind: 'agent',
              senderId: exec.agent_id,
              clientMsgId: genId('cmsg_'),
              threadRootId: exec.trigger_message_id,
              replyToId: exec.trigger_message_id,
              kind: 'approval_card',
              bodyText: `Approval requested for ${toolName}`,
              payloadJson: {
                approval_id: aprId,
                execution_id: exec.id,
                tool_name: toolName,
                risk_level: data.risk_level ?? 'high',
                eligible_approver_ids: eligible,
              },
            });

            const apr: ApprovalRecord = {
              id: aprId,
              channel_id: channelId,
              execution_id: exec.id,
              conversation_id: exec.conversation_id,
              work_item_id: exec.work_item_id,
              core_permission_req_id: corePermReqId,
              core_approval_id: typeof data.core_approval_id === 'string' ? data.core_approval_id : undefined,
              tool_name: toolName,
              params_summary:
                data.params_summary && typeof data.params_summary === 'object'
                  ? (data.params_summary as Record<string, unknown>)
                  : {},
              risk_level: typeof data.risk_level === 'string' ? data.risk_level : 'high',
              eligible_approver_ids: eligible,
              status: 'pending',
              decided_at: null,
              idempotency_keys: new Map(),
              created_at: t,
            };
            approvals.set(apr.id, apr);
            exec.status = 'awaiting_approval';
            exec.phase = 'awaiting_approval';
            exec.updated_at = t;

            const payload = {
              approval_id: apr.id,
              execution_id: exec.id,
              channel_id: channelId,
              conversation_id: exec.conversation_id,
              work_item_id: exec.work_item_id,
              core_permission_req_id: apr.core_permission_req_id,
              ...(apr.core_approval_id ? { core_approval_id: apr.core_approval_id } : {}),
              tool_name: apr.tool_name,
              params_summary: apr.params_summary,
              risk_level: apr.risk_level,
              eligible_approver_ids: apr.eligible_approver_ids,
              card_message_id: cardMsg.id,
              created_at: apr.created_at,
            };

            recordAndBroadcastExec('exec.approval_requested', payload, { targetUserIds: eligible });
            sendWsJson(ws, ChannelId.EXEC, 'exec.approval_requested', payload, {
              reqId: frame.reqId,
              frameType: FrameType.ACK,
            });
            return;
          }

          if (env.op === 'exec.approval_decided') {
            const approvalId = typeof data.approval_id === 'string' ? data.approval_id : '';
            const idempKey = typeof data.idempotency_key === 'string' ? data.idempotency_key.trim() : '';
            const decision = data.decision;
            const apr = approvals.get(approvalId);
            if (!apr) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'not_found', 'Approval request not found');
              return;
            }
            if ((decision !== 'approved' && decision !== 'rejected') || !idempKey) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'validation_error', 'Valid decision and idempotency_key required');
              return;
            }
            if (!apr.eligible_approver_ids.includes(conn.userId)) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'forbidden', 'User is not an eligible approver');
              return;
            }
            const reqScope: 'once' | 'run' = data.scope === 'run' ? 'run' : 'once';
            const priorIdemp = apr.idempotency_keys.get(idempKey);
            if (priorIdemp) {
              if (
                priorIdemp.decision !== decision ||
                (data.scope !== undefined && priorIdemp.scope !== reqScope)
              ) {
                sendErrorAck(
                  ws,
                  ChannelId.EXEC,
                  frame.reqId,
                  'approval_already_decided',
                  'Idempotency key replayed with conflicting decision or scope',
                );
                return;
              }
              sendWsJson(
                ws,
                ChannelId.EXEC,
                'exec.approval_decided',
                {
                  approval_id: apr.id,
                  execution_id: apr.execution_id,
                  core_permission_req_id: apr.core_permission_req_id,
                  decision: apr.decision,
                  scope: apr.scope,
                  idempotency_key: idempKey,
                  decided_by_user_id: apr.decided_by_user_id,
                  decided_at: apr.decided_at,
                  deduplicated: true,
                },
                { reqId: frame.reqId, frameType: FrameType.ACK },
              );
              return;
            }
            if (apr.status !== 'pending') {
              sendErrorAck(
                ws,
                ChannelId.EXEC,
                frame.reqId,
                'approval_already_decided',
                `Approval already decided as '${apr.status}'`,
              );
              return;
            }
            const exec = executions.get(apr.execution_id);
            if (!exec || exec.status === 'completed' || exec.status === 'failed' || exec.status === 'cancelled') {
              sendErrorAck(
                ws,
                ChannelId.EXEC,
                frame.reqId,
                'conflict',
                `Execution is already finished with status '${exec?.status ?? 'missing'}'`,
              );
              return;
            }

            const t = nowMs();
            apr.status = decision;
            apr.decision = decision;
            apr.scope = reqScope;
            apr.decision_reason = typeof data.reason === 'string' ? data.reason : undefined;
            apr.decided_by_user_id = conn.userId;
            apr.decided_at = t;
            apr.idempotency_keys.set(idempKey, { decision, scope: reqScope });

            if (decision === 'approved') {
              exec.status = 'running';
              exec.phase = 'executing';
            }
            exec.updated_at = t;

            const outPayload = {
              approval_id: apr.id,
              execution_id: apr.execution_id,
              core_permission_req_id: apr.core_permission_req_id,
              decision: apr.decision,
              scope: apr.scope,
              ...(apr.decision_reason ? { reason: apr.decision_reason } : {}),
              idempotency_key: idempKey,
              decided_by_user_id: apr.decided_by_user_id,
              decided_at: apr.decided_at,
            };

            recordAndBroadcastExec('exec.approval_decided', outPayload, {
              targetDeviceIds: [exec.worker_device_id],
              targetOwnerUserId: exec.worker_owner_user_id,
            });
            sendWsJson(ws, ChannelId.EXEC, 'exec.approval_decided', outPayload, {
              reqId: frame.reqId,
              frameType: FrameType.ACK,
            });
            return;
          }

          if (env.op === 'exec.task_finished') {
            if (!isAuthorizedWorkerConn(conn)) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'forbidden', 'Only worker connections can finish execution');
              return;
            }
            const execId = typeof data.execution_id === 'string' ? data.execution_id : '';
            const status = data.status;
            const exec = executions.get(execId);
            if (!exec) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'not_found', 'Execution not found');
              return;
            }
            const reg = workerDevices.get(conn.deviceId);
            if (
              conn.deviceId !== exec.worker_device_id ||
              !reg ||
              reg.owner_user_id !== exec.worker_owner_user_id
            ) {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'forbidden', 'Non-owning worker cannot finish task');
              return;
            }
            if (status !== 'completed' && status !== 'failed' && status !== 'cancelled') {
              sendErrorAck(ws, ChannelId.EXEC, frame.reqId, 'validation_error', 'Invalid terminal status');
              return;
            }
            if (exec.status === 'completed' || exec.status === 'failed' || exec.status === 'cancelled') {
              sendErrorAck(
                ws,
                ChannelId.EXEC,
                frame.reqId,
                'conflict',
                `Execution is already finished with status '${exec.status}'`,
              );
              return;
            }
            const hasRejectedApproval = [...approvals.values()].some(
              (a) => a.execution_id === exec.id && a.status === 'rejected',
            );
            if (status === 'completed' && hasRejectedApproval) {
              sendErrorAck(
                ws,
                ChannelId.EXEC,
                frame.reqId,
                'approval_rejected',
                'Cannot mark execution completed after approval was rejected',
              );
              return;
            }
            const hasPendingOrExpiredApproval = [...approvals.values()].some(
              (a) => a.execution_id === exec.id && (a.status === 'pending' || a.status === 'expired'),
            );
            if (status === 'completed' && hasPendingOrExpiredApproval) {
              sendErrorAck(
                ws,
                ChannelId.EXEC,
                frame.reqId,
                'approval_pending',
                'Cannot mark execution completed while an approval is still pending',
              );
              return;
            }

            const t = nowMs();
            exec.status = status;
            exec.result_summary_md =
              typeof data.result_summary_md === 'string' ? data.result_summary_md : '';
            exec.progress_pct = status === 'completed' ? 100 : exec.progress_pct;
            exec.updated_at = t;
            cleanupStreamsForExec(exec.id);

            const conv = conversations.get(exec.conversation_id)!;
            persistAndFanoutMessage({
              conversation: conv,
              senderKind: 'agent',
              senderId: exec.agent_id,
              clientMsgId: genId('cmsg_'),
              threadRootId: exec.trigger_message_id,
              replyToId: exec.trigger_message_id,
              kind: 'agent_report',
              bodyText: exec.result_summary_md || `Task ${status}`,
              payloadJson: {
                execution_id: exec.id,
                status,
                artifacts: Array.isArray(data.artifacts) ? data.artifacts : [],
              },
            });

            if (exec.work_item_id) {
              const item = workItems.get(exec.work_item_id);
              if (item) {
                item.status = status === 'completed' ? 'in_review' : item.status;
                item.progress_pct = status === 'completed' ? 100 : item.progress_pct;
                item.updated_at = t;
                recordAndBroadcastExec('exec.work_updated', {
                  channel_id: channelId,
                  change_kind: 'item.updated',
                  work_item: serializeWorkItem(item),
                  work_item_id: item.id,
                });
              }
            }

            const finPayload = {
              execution_id: exec.id,
              channel_id: channelId,
              work_item_id: exec.work_item_id,
              conversation_id: exec.conversation_id,
              status,
              result_summary_md: exec.result_summary_md,
              artifacts: Array.isArray(data.artifacts) ? data.artifacts : [],
              finished_at: t,
            };
            recordAndBroadcastExec('exec.task_finished', finPayload);
            sendWsJson(ws, ChannelId.EXEC, 'exec.task_finished', finPayload, {
              reqId: frame.reqId,
              frameType: FrameType.ACK,
            });
            return;
          }
        }

        // --- STREAM Channel (volatile, zero DB persistence) ---
        if (frame.channelId === ChannelId.STREAM) {
          if (env.op === 'stream.subscribe') {
            const execId = typeof data.execution_id === 'string' ? data.execution_id : '';
            const exec = executions.get(execId);
            if (!exec) {
              sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'not_found', 'Execution not found');
              return;
            }
            const conv = conversations.get(exec.conversation_id);
            const item = exec.work_item_id ? workItems.get(exec.work_item_id) : undefined;
            const convOk = conv ? canAccessConversation(conn.userId, conv) : false;
            const itemOk = item ? canAccessWorkItem(conn.userId, item) : false;
            if (conn.baseRole === 'guest' ? !convOk && !itemOk : !convOk) {
              sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'forbidden', 'Not authorized to subscribe to stream');
              return;
            }
            if (data.stream_id !== undefined) {
              if (
                typeof data.stream_id !== 'number' ||
                !Number.isInteger(data.stream_id) ||
                data.stream_id < 1 ||
                data.stream_id > 0xffffffff
              ) {
                sendErrorAck(
                  ws,
                  ChannelId.STREAM,
                  frame.reqId,
                  'validation_error',
                  'stream_id must be an integer between 1 and 4294967295',
                );
                return;
              }
              const streamKey = `${exec.worker_device_id}:${data.stream_id}`;
              const existingExec = workerStreamKeyToExec.get(streamKey);
              if (existingExec && existingExec !== execId) {
                const existingRecord = executions.get(existingExec);
                if (
                  existingRecord &&
                  existingRecord.status !== 'completed' &&
                  existingRecord.status !== 'failed' &&
                  existingRecord.status !== 'cancelled'
                ) {
                  sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'conflict', 'stream_id already bound to another active execution');
                  return;
                }
              }
              workerStreamKeyToExec.set(streamKey, execId);
              let keys = execIdToStreamKeys.get(execId);
              if (!keys) {
                keys = new Set();
                execIdToStreamKeys.set(execId, keys);
              }
              keys.add(streamKey);
              const keyedKey = `${execId}:${data.stream_id}`;
              let keyedSet = keyedStreamSubs.get(keyedKey);
              if (!keyedSet) {
                keyedSet = new Set();
                keyedStreamSubs.set(keyedKey, keyedSet);
              }
              keyedSet.add(conn.connId);
            } else {
              let unkeyed = unkeyedStreamSubs.get(execId);
              if (!unkeyed) {
                unkeyed = new Set();
                unkeyedStreamSubs.set(execId, unkeyed);
              }
              unkeyed.add(conn.connId);
            }
            let set = streamSubscribers.get(execId);
            if (!set) {
              set = new Set();
              streamSubscribers.set(execId, set);
            }
            set.add(conn.connId);
            conn.subscribedExecIds.add(execId);
            sendWsJson(
              ws,
              ChannelId.STREAM,
              'stream.subscribe',
              { subscribed: true, execution_id: execId },
              { reqId: frame.reqId, frameType: FrameType.ACK },
            );
            return;
          }

          if (env.op === 'stream.unsubscribe') {
            const execId = typeof data.execution_id === 'string' ? data.execution_id : '';
            conn.subscribedExecIds.delete(execId);
            removeConnFromExecStream(conn.connId, execId);
            sendWsJson(
              ws,
              ChannelId.STREAM,
              'stream.unsubscribe',
              { unsubscribed: true, execution_id: execId },
              { reqId: frame.reqId, frameType: FrameType.ACK },
            );
            return;
          }

          if (env.op === 'stream.delta') {
            if (!isAuthorizedWorkerConn(conn)) {
              sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'forbidden', 'Only worker connections can emit stream.delta');
              return;
            }
            const execId = typeof data.execution_id === 'string' ? data.execution_id : '';
            const exec = executions.get(execId);
            if (!exec) {
              sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'not_found', 'Execution not found');
              return;
            }
            const reg = workerDevices.get(conn.deviceId);
            if (
              conn.deviceId !== exec.worker_device_id ||
              !reg ||
              reg.owner_user_id !== exec.worker_owner_user_id
            ) {
              sendErrorAck(ws, ChannelId.STREAM, frame.reqId, 'forbidden', 'Non-owning worker cannot emit stream.delta');
              return;
            }
            const subs = streamSubscribers.get(execId);
            if (subs) {
              for (const subConnId of subs) {
                const subConn = connections.get(subConnId);
                if (subConn && subConn.authenticated) {
                  sendWsJson(subConn.ws, ChannelId.STREAM, 'stream.delta', data);
                }
              }
            }
            if ((frame.flags & FrameFlags.EXPECT_ACK) !== 0) {
              sendWsJson(
                ws,
                ChannelId.STREAM,
                'stream.delta',
                { accepted: true, execution_id: execId },
                { reqId: frame.reqId, frameType: FrameType.ACK },
              );
            }
            return;
          }
        }

        // --- SIGNAL Channel (volatile, zero persistence) ---
        if (frame.channelId === ChannelId.SIGNAL) {
          if (env.op === 'signal.typing') {
            const convId = typeof data.conversation_id === 'string' ? data.conversation_id : '';
            const conv = conversations.get(convId);
            if (!conv) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'conversation_not_found', 'Conversation not found');
              return;
            }
            if (!canAccessConversation(conn.userId, conv)) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Not authorized to type in conversation');
              return;
            }
            pruneExpiredTypingStates();
            const ttlMs = typeof data.ttl_ms === 'number' && data.ttl_ms > 0 ? Math.min(data.ttl_ms, 30_000) : 5000;
            const outPayload = {
              conversation_id: convId,
              scope: data.scope ?? 'channel',
              user_id: conn.userId, // server-stamped
              is_typing: Boolean(data.is_typing),
              ttl_ms: ttlMs,
            };
            const typingKey = `${convId}:${conn.userId}`;
            if (outPayload.is_typing) {
              const expiresAt = nowMs() + ttlMs;
              typingStates.set(typingKey, {
                conversationId: convId,
                userId: conn.userId,
                expiresAt,
              });
              const timer = setTimeout(() => {
                activeTimers.delete(timer);
                const cur = typingStates.get(typingKey);
                if (cur && cur.expiresAt <= nowMs()) {
                  typingStates.delete(typingKey);
                }
              }, ttlMs);
              activeTimers.add(timer);
            } else {
              typingStates.delete(typingKey);
            }
            for (const other of connections.values()) {
              if (
                other.authenticated &&
                other.connId !== conn.connId &&
                canAccessConversation(other.userId, conv)
              ) {
                sendWsJson(other.ws, ChannelId.SIGNAL, 'signal.typing', outPayload);
              }
            }
            if ((frame.flags & FrameFlags.EXPECT_ACK) !== 0) {
              sendWsJson(ws, ChannelId.SIGNAL, 'signal.typing', outPayload, {
                reqId: frame.reqId,
                frameType: FrameType.ACK,
              });
            }
            return;
          }

          if (env.op === 'signal.presence') {
            const subjectKind = String(data.subject_kind || '');
            const subjectId = typeof data.subject_id === 'string' ? data.subject_id : '';
            const status = String(data.status || '');
            if (!VALID_PRESENCE_SUBJECTS.has(subjectKind) || !VALID_PRESENCE_STATUSES.has(status) || !subjectId) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'validation_error', 'Invalid presence subject or status');
              return;
            }
            if (subjectKind === 'user' && subjectId !== conn.userId) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Cannot spoof another user presence');
              return;
            }
            if (subjectKind === 'device' && subjectId !== conn.deviceId) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Cannot spoof another device presence');
              return;
            }
            if (subjectKind === 'agent') {
              const agt = agents.get(subjectId);
              const dev = agt ? workerDevices.get(agt.worker_device_id) : undefined;
              const isAuthedDeviceOwner = Boolean(
                agt &&
                  dev &&
                  agt.worker_device_id === conn.deviceId &&
                  dev.owner_user_id === conn.userId &&
                  dev.owner_user_id === agt.owner_user_id,
              );
              if (!agt || (agt.owner_user_id !== conn.userId && !isAuthedDeviceOwner)) {
                sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Cannot spoof another agent presence');
                return;
              }
            }
            if (subjectKind === 'user') {
              conn.presenceStatus = status as WsConnState['presenceStatus'];
            }
            const outPayload = {
              subject_kind: subjectKind,
              subject_id: subjectId,
              status,
              ...(typeof data.status_text === 'string' ? { status_text: data.status_text } : {}),
              updated_at: nowMs(),
            };
            for (const other of connections.values()) {
              if (other.authenticated && other.baseRole !== 'guest') {
                sendWsJson(other.ws, ChannelId.SIGNAL, 'signal.presence', outPayload);
              }
            }
            if ((frame.flags & FrameFlags.EXPECT_ACK) !== 0) {
              sendWsJson(ws, ChannelId.SIGNAL, 'signal.presence', outPayload, {
                reqId: frame.reqId,
                frameType: FrameType.ACK,
              });
            }
            return;
          }

          if (env.op === 'rtc.signal') {
            const kind = String(data.kind || '');
            const sessionRef = typeof data.session_ref === 'string' ? data.session_ref.trim() : '';
            if (!VALID_RTC_KINDS.has(kind) || !sessionRef) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'validation_error', 'Valid rtc.signal kind and session_ref required');
              return;
            }
            const convId = typeof data.conversation_id === 'string' ? data.conversation_id : undefined;
            const conv = convId ? conversations.get(convId) : undefined;
            if (convId && !conv) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'conversation_not_found', 'Conversation not found');
              return;
            }
            if (conn.baseRole === 'guest' && !conv) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Guests must scope rtc.signal to a whitelisted conversation_id');
              return;
            }
            if (conv && !canAccessConversation(conn.userId, conv)) {
              sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Not authorized to signal in conversation');
              return;
            }
            const toUserId = typeof data.to_user_id === 'string' ? data.to_user_id : undefined;
            const toDeviceId = typeof data.to_device_id === 'string' ? data.to_device_id : undefined;
            if (toUserId) {
              const targetMember = members.get(toUserId);
              if (!targetMember) {
                sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Target user is not in this channel');
                return;
              }
              if (conv && !canAccessConversation(toUserId, conv)) {
                sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Target user cannot access conversation');
                return;
              }
              if (!conv && targetMember.base_role === 'guest') {
                sendErrorAck(ws, ChannelId.SIGNAL, frame.reqId, 'forbidden', 'Cannot signal guest without whitelisted conversation_id');
                return;
              }
            }

            if (toDeviceId && !conv) {
              for (const other of connections.values()) {
                if (other.authenticated && other.deviceId === toDeviceId && other.baseRole === 'guest') {
                  sendErrorAck(
                    ws,
                    ChannelId.SIGNAL,
                    frame.reqId,
                    'forbidden',
                    'Cannot signal guest device without whitelisted conversation_id',
                  );
                  return;
                }
              }
            }

            const outPayload = {
              ...data,
              kind,
              session_ref: sessionRef,
              from_user_id: conn.userId, // server-stamped
              from_device_id: conn.deviceId,
            };

            for (const other of connections.values()) {
              if (!other.authenticated || other.connId === conn.connId) continue;
              if (toDeviceId && other.deviceId !== toDeviceId) continue;
              if (toUserId && other.userId !== toUserId) continue;
              if (conv && !canAccessConversation(other.userId, conv)) continue;
              if (!conv && other.baseRole === 'guest') continue;
              sendWsJson(other.ws, ChannelId.SIGNAL, 'rtc.signal', outPayload);
            }
            if ((frame.flags & FrameFlags.EXPECT_ACK) !== 0) {
              sendWsJson(ws, ChannelId.SIGNAL, 'rtc.signal', { forwarded: true, session_ref: sessionRef }, {
                reqId: frame.reqId,
                frameType: FrameType.ACK,
              });
            }
            return;
          }
        }
      },
      close(ws) {
        const conn = connections.get(ws.data.connId);
        if (!conn) return;
        if (conn.authTimer) {
          clearTimeout(conn.authTimer);
          activeTimers.delete(conn.authTimer);
          conn.authTimer = undefined;
        }
        for (const execId of conn.subscribedExecIds) {
          removeConnFromExecStream(conn.connId, execId);
        }
        connections.delete(conn.connId);

        if (conn.authenticated && conn.userId) {
          const stillOnline = [...connections.values()].some(
            (c) => c.authenticated && c.userId === conn.userId,
          );
          if (!stillOnline) {
            const offlinePayload = {
              subject_kind: 'user',
              subject_id: conn.userId,
              status: 'offline',
              updated_at: nowMs(),
            };
            for (const other of connections.values()) {
              if (other.authenticated && other.baseRole !== 'guest') {
                sendWsJson(other.ws, ChannelId.SIGNAL, 'signal.presence', offlinePayload);
              }
            }
          }
        }
      },
    },
  });

  const url = `http://127.0.0.1:${server.port}`;
  const wsUrl = `ws://127.0.0.1:${server.port}/ws/v1`;

  return {
    url,
    wsUrl,
    channelId,
    ownerUserId,
    generalConversationId: generalConvId,
    jwksKeyPair,
    setSimulatedNowMs(ms) {
      simulatedNowMs = ms;
    },
    getNowMs() {
      return nowMs();
    },
    setReadonlyExpired(expired) {
      readonlyExpired = expired;
    },
    setHostMode(mode) {
      hostMode = mode;
    },
    mintChannelTicket(userId, ticketOpts = {}) {
      const nowSec = Math.floor(nowMs() / 1000);
      const expSec = nowSec + (ticketOpts.expOffsetSec ?? 300);
      return signJwtEdDsa(
        {
          iss: url,
          sub: userId,
          aud: ticketOpts.aud ?? channelId,
          iat: nowSec,
          exp: expSec,
        },
        ticketOpts.privateKeyPem ?? jwksKeyPair.privateKeyPem,
        ticketOpts.kid ?? jwksKeyPair.kid,
      );
    },
    seedMember(userId, baseRole, memberOpts = {}) {
      if (!members.has(userId) && members.size >= maxMembers) {
        throw new Error(`Member quota (${maxMembers}) reached`);
      }
      const handle = memberOpts.handle ?? userId;
      members.set(userId, {
        user_id: userId,
        handle,
        display_name: memberOpts.displayName ?? `User ${handle}`,
        avatar_url: `https://tinadec.local/avatars/${handle}.png`,
        base_role: baseRole,
        role_tag_ids: memberOpts.roleTagIds ?? [],
        joined_at: nowMs(),
      });
      if (baseRole !== 'guest') {
        const gen = conversations.get(generalConvId);
        if (gen && !gen.member_ids.includes(userId)) {
          gen.member_ids.push(userId);
        }
      }
    },
    seedWorkerDevice(deviceId, ownerUid, devOpts = {}) {
      if (!workerDevices.has(deviceId) && workerDevices.size >= maxWorkerDevices) {
        throw new Error(`Worker quota (${maxWorkerDevices}) reached`);
      }
      const dev: WorkerDeviceRecord = {
        id: deviceId,
        channel_id: channelId,
        owner_user_id: ownerUid,
        display_name: devOpts.displayName ?? `Worker ${deviceId}`,
        os_platform: devOpts.osPlatform ?? 'windows',
        role_labels: ['coder'],
        capabilities: { os: 'windows', arch: 'amd64', core_available: true },
        last_seen_at: nowMs(),
        is_online: true,
        created_at: nowMs(),
      };
      workerDevices.set(deviceId, dev);
      return dev;
    },
    getDbMessageCount(convId) {
      if (convId) {
        return messagesByConv.get(convId)?.length ?? 0;
      }
      return messageById.size;
    },
    getExecutions() {
      return [...executions.values()];
    },
    getApprovals() {
      return [...approvals.values()];
    },
    getBlobCount() {
      return blobStore.size;
    },
    getActiveTypingCount(convId: string) {
      pruneExpiredTypingStates();
      let count = 0;
      for (const entry of typingStates.values()) {
        if (entry.conversationId === convId) count++;
      }
      return count;
    },
    async stop() {
      for (const timer of activeTimers) {
        clearTimeout(timer);
      }
      activeTimers.clear();
      for (const conn of connections.values()) {
        try {
          conn.ws.close(1001, 'server stopping');
        } catch {
          // ignore
        }
      }
      connections.clear();
      server.stop(true);
    },
  };
}
