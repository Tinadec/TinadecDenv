import crypto from 'node:crypto';
import {
  base64UrlDecode,
  base64UrlEncode,
  generateEd25519KeyPair,
  signJwtEdDsa,
  verifyJwtEdDsa,
  type Ed25519KeyPair,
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
import type { TestContext } from '../../src/types.ts';

export type HostMode = 'selfhost' | 'official_cloud';
export type BaseRole = 'owner' | 'admin' | 'member' | 'guest';
export type ScmProvider = 'github' | 'gitee' | 'gitlab';
export type ScmLinkKind = 'issue' | 'pull_request';
export type RtcMediaKind = 'audio' | 'audio_screen';
export type EmailInboundMode = 'imap' | 'webhook' | 'disabled';
export type ConnectorPlatform =
  | 'email'
  | 'qq'
  | 'wechat'
  | 'wecom'
  | 'lark'
  | 'slack'
  | 'telegram';
export type ConnectorSyncMode = 'bidirectional' | 'inbound_only' | 'outbound_only';

export const RTC_SIGNAL_KINDS = [
  'offer',
  'answer',
  'ice_candidate',
  'hangup',
  'p2p_file_offer',
  'p2p_file_accept',
  'p2p_file_reject',
  'sfu_join',
  'sfu_leave',
] as const;

export type RtcSignalKind = (typeof RTC_SIGNAL_KINDS)[number];

export interface M3HarnessOptions {
  hostMode?: HostMode;
  turnEntitledByChannel?: Record<string, boolean>;
  defaultTurnEntitled?: boolean;
  turnSharedSecret?: string;
  authWindowMs?: number;
  mentionEmailDelayMs?: number;
  approvalEmailDelayMs?: number;
  initialClockMs?: number;
  readonlyExpiredChannels?: string[];
}

export interface ChannelRecord {
  id: string;
  name: string;
  owner_user_id: string;
  turn_entitled: boolean;
  readonly_expired: boolean;
  created_at: number;
}

export interface MemberRecord {
  channel_id: string;
  user_id: string;
  email: string;
  display_name: string;
  base_role: BaseRole;
  guest_visible_conversations: Set<string>;
  guest_visible_work_items: Set<string>;
}

export interface ConversationRecord {
  id: string;
  channel_id: string;
  kind: 'group' | 'announcement' | 'agent_dm' | 'member_dm';
  title: string;
  last_seq: number;
  read_seq_by_user: Map<string, number>;
  created_at: number;
}

export interface MessageRecord {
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
  created_at: number;
}

export interface WorkItemRecord {
  id: string;
  channel_id: string;
  title: string;
  description_md: string;
  status: 'backlog' | 'todo' | 'in_progress' | 'in_review' | 'done' | 'cancelled';
  priority: 'low' | 'medium' | 'high' | 'urgent';
  assignee_kind: string | null;
  assignee_id: string | null;
  progress_pct: number;
  board_order: number;
  labels: string[];
  source_conversation_id: string | null;
  source_message_ids: string[];
  created_by: string;
  created_at: number;
  updated_at: number;
}

export interface ScmConnectionRecord {
  id: string;
  channel_id: string;
  provider: ScmProvider;
  base_url: string;
  repo_full_name: string;
  access_token_enc: string;
  webhook_secret: string;
  sync_issues: boolean;
  sync_prs: boolean;
  created_at: number;
}

export interface ScmWorkLinkRecord {
  id: string;
  channel_id: string;
  work_item_id: string;
  scm_connection_id: string;
  provider: ScmProvider;
  link_kind: ScmLinkKind;
  external_number: number;
  external_url: string;
  external_state: string;
  ci_status: string;
  updated_at: number;
}

export interface OutboundScmCall {
  provider: ScmProvider;
  method: string;
  path: string;
  authHeader: string;
  body: Record<string, unknown>;
  timestamp: number;
}

export interface RtcRoomRecord {
  room_id: string;
  channel_id: string;
  conversation_id: string;
  media_kind: RtcMediaKind;
  created_by: string;
  participants: Set<string>;
  participant_devices: Map<string, string>;
  created_at: number;
  closed_at: number | null;
}

export interface WebPushSubRecord {
  id: string;
  channel_id: string;
  user_id: string;
  device_id?: string;
  endpoint: string;
  p256dh: string;
  auth: string;
  created_at: number;
}

export interface EmailSettingsRecord {
  channel_id: string;
  smtp_host: string;
  smtp_port: number;
  smtp_user: string;
  smtp_password_enc: string;
  from_address: string;
  use_tls: boolean;
  inbound_mode: EmailInboundMode;
  imap_host?: string;
  imap_port?: number;
  imap_user?: string;
  imap_password_enc?: string;
  inbound_webhook_secret_enc?: string;
  updated_at: number;
}

export interface ApprovalRecord {
  id: string;
  channel_id: string;
  execution_id: string;
  conversation_id: string;
  work_item_id: string | null;
  core_permission_req_id: string;
  tool_name: string;
  params_summary: Record<string, unknown>;
  risk_level: 'low' | 'medium' | 'high' | 'elevated' | 'critical';
  eligible_approver_ids: string[];
  status: 'pending' | 'approved' | 'rejected' | 'expired';
  decision?: 'approved' | 'rejected';
  decided_by_user_id?: string;
  decision_reason?: string;
  decided_at: number | null;
  created_at: number;
}

export interface PendingSmtpEscalation {
  id: string;
  channel_id: string;
  conversation_id: string;
  target_user_id: string;
  target_email: string;
  kind: 'mention' | 'approval_requested';
  message_id?: string;
  message_seq?: number;
  thread_root_id?: string;
  work_item_id?: string;
  approval_id?: string;
  body_preview: string;
  due_at_ms: number;
  cancelled: boolean;
  sent: boolean;
}

export interface MockWebPushDispatch {
  subscription_id: string;
  channel_id: string;
  user_id: string;
  endpoint: string;
  authorization_header: string;
  payload: Record<string, unknown>;
  sent_at: number;
}

export interface MockSmtpEmail {
  channel_id: string;
  to: string;
  from: string;
  subject: string;
  message_id: string;
  reply_to: string;
  text: string;
  url?: string;
  kind: 'test' | 'mention' | 'approval_requested';
  sent_at: number;
}

export interface ConnectorBindingRecord {
  id: string;
  channel_id: string;
  platform: ConnectorPlatform;
  conversation_id: string;
  external_channel_id: string;
  credentials_enc: string;
  sync_mode: ConnectorSyncMode;
  enabled: boolean;
  created_at: number;
}

export interface OutboundConnectorDispatch {
  connector_id: string;
  channel_id: string;
  platform: ConnectorPlatform;
  external_channel_id: string;
  message_id: string;
  body_text: string;
  kind: string;
  payload: Record<string, unknown>;
  sent_at: number;
}

export interface InboundImapSeed {
  channel_id: string;
  from: string;
  to: string;
  subject: string;
  message_id: string;
  in_reply_to?: string;
  text: string;
}

export interface EncryptedSecretAudit {
  scm_connections: Array<{ id: string; channel_id: string; access_token_enc: string }>;
  connector_bindings: Array<{ id: string; channel_id: string; credentials_enc: string }>;
  email_settings: Array<{
    channel_id: string;
    smtp_password_enc: string;
    imap_password_enc?: string;
    inbound_webhook_secret_enc?: string;
  }>;
}

export interface AuditEntry {
  kind: string;
  channel_id?: string;
  detail: Record<string, unknown>;
  created_at: number;
}

interface WsClientState {
  ws: ServerWebSocketLike;
  authenticated: boolean;
  userId?: string;
  channelId?: string;
  deviceId?: string;
  deviceRole?: 'worker' | 'viewer';
  focusedConversationId?: string;
  authTimer?: ReturnType<typeof setTimeout>;
}

interface ServerWebSocketLike {
  data: { connId: string };
  send(data: string | Uint8Array | ArrayBuffer): number;
  close(code?: number, reason?: string): void;
  readyState: number;
}

function makeId(prefix: string): string {
  const tsHex = Date.now().toString(16).padStart(12, '0');
  const randHex = crypto.randomBytes(6).toString('hex');
  return `${prefix}${tsHex}${randHex}`;
}

function timingSafeEqualUtf8(a: string, b: string): boolean {
  const ba = Buffer.from(a, 'utf8');
  const bb = Buffer.from(b, 'utf8');
  if (ba.length !== bb.length) return false;
  return crypto.timingSafeEqual(ba, bb);
}

function stripEmailQuotes(rawText: string): string {
  const lines = rawText.replace(/\r\n/g, '\n').split('\n');
  const kept: string[] = [];
  for (const line of lines) {
    const trimmed = line.trim();
    if (/^On .+ wrote:$/i.test(trimmed)) break;
    if (/^-----Original Message-----/i.test(trimmed)) break;
    if (trimmed === '--') break;
    if (trimmed.startsWith('>')) continue;
    kept.push(line);
  }
  return kept.join('\n').trim();
}

function isHighRiskApproval(approval: ApprovalRecord): boolean {
  if (['high', 'elevated', 'critical'].includes(approval.risk_level)) return true;
  const tool = approval.tool_name.toLowerCase();
  return (
    tool.includes('shell') ||
    tool.includes('exec') ||
    tool.includes('delete') ||
    tool.includes('rm') ||
    tool.includes('fs.write') ||
    tool.includes('git_push') ||
    tool.includes('perm')
  );
}

function isValidHttpUrl(raw: string): boolean {
  try {
    const u = new URL(raw);
    return u.protocol === 'http:' || u.protocol === 'https:';
  } catch {
    return false;
  }
}

const VALID_WORK_STATUSES: ReadonlySet<WorkItemRecord['status']> = new Set([
  'backlog',
  'todo',
  'in_progress',
  'in_review',
  'done',
  'cancelled',
]);

const PLATFORM_BADGES: Record<ConnectorPlatform, string> = {
  email: '[Email]',
  qq: '[QQ]',
  wechat: '[微信]',
  wecom: '[企微]',
  lark: '[飞书]',
  slack: '[Slack]',
  telegram: '[Telegram]',
};

export interface M3MockHarness {
  readonly url: string;
  readonly wsUrl: string;
  readonly keyPair: Ed25519KeyPair;
  readonly hostMode: HostMode;
  readonly outboundScmCalls: OutboundScmCall[];
  readonly dispatchedWebPushes: MockWebPushDispatch[];
  readonly mockSmtpOutbox: MockSmtpEmail[];
  readonly notificationLogs: Array<{
    channel_id: string;
    user_id: string;
    conversation_id: string;
    tier: 'suppressed_focused' | 'webpush' | 'smtp';
    created_at: number;
  }>;
  readonly outboundConnectorDispatches: OutboundConnectorDispatch[];
  readonly auditLogs: AuditEntry[];

  nowMs(): number;
  advanceClockMs(deltaMs: number): number;
  flushEscalations(): number;
  stop(): Promise<void>;

  seedChannel(opts: {
    channelId: string;
    name?: string;
    ownerUserId: string;
    ownerEmail?: string;
    ownerName?: string;
    turnEntitled?: boolean;
    readonlyExpired?: boolean;
  }): ChannelRecord;
  seedMember(opts: {
    channelId: string;
    userId: string;
    email?: string;
    displayName?: string;
    baseRole: BaseRole;
    guestVisibleConversations?: string[];
    guestVisibleWorkItems?: string[];
  }): MemberRecord;
  seedConversation(opts: {
    channelId: string;
    conversationId?: string;
    kind?: ConversationRecord['kind'];
    title: string;
  }): ConversationRecord;
  seedWorkItem(opts: {
    channelId: string;
    workItemId?: string;
    title: string;
    status?: WorkItemRecord['status'];
    sourceConversationId?: string | null;
    createdBy: string;
  }): WorkItemRecord;
  seedApproval(opts: {
    channelId: string;
    conversationId: string;
    workItemId?: string | null;
    toolName: string;
    riskLevel: ApprovalRecord['risk_level'];
    eligibleApproverIds: string[];
    executionId?: string;
  }): ApprovalRecord;
  bindConnectorUser(opts: {
    channelId: string;
    platform: ConnectorPlatform;
    externalUserId: string;
    userId: string;
  }): void;
  mintToken(opts: {
    userId: string;
    channelId: string;
    baseRole?: BaseRole;
    expSec?: number;
  }): string;
  mintExternalConnectorToken(opts: {
    channelId: string;
    platform: ConnectorPlatform;
    externalUserId: string;
    displayName: string;
    conversationId: string;
  }): string;
  mintReplyToAddress(opts: {
    channelId: string;
    conversationId: string;
    userId: string;
    threadRootId?: string;
    workItemId?: string;
    approvalId?: string;
    expMs?: number;
  }): string;

  setTurnEntitled(channelId: string, entitled: boolean): void;
  setChannelReadonlyExpired(channelId: string, expired: boolean): void;
  inspectEncryptedSecrets(channelId: string): EncryptedSecretAudit;
  openSecretForTest(sealed: string): string;
  getMessages(channelId: string, conversationId: string): MessageRecord[];
  getWorkItems(channelId: string): WorkItemRecord[];
  getScmWorkLinks(channelId: string): ScmWorkLinkRecord[];
  getApproval(channelId: string, approvalId: string): ApprovalRecord | undefined;
  getRtcRoom(channelId: string, roomId: string): RtcRoomRecord | undefined;
  injectImapReply(seed: InboundImapSeed): void;
  pollImapInbox(): Array<{ accepted: boolean; status: number; code?: string; message_id?: string }>;
  injectConnectorSocketEvent(opts: {
    bindingId: string;
    platform: ConnectorPlatform;
    externalMsgId: string;
    externalUserId: string;
    externalUserName: string;
    text: string;
    rawPayload?: Record<string, unknown>;
  }): { status: number; body: unknown };
}

export async function startM3MockHarness(
  ctx: TestContext,
  opts: M3HarnessOptions = {},
): Promise<M3MockHarness> {
  const hostMode: HostMode = opts.hostMode ?? 'selfhost';
  const defaultTurnEntitled = opts.defaultTurnEntitled ?? hostMode === 'selfhost';
  const turnSharedSecret = opts.turnSharedSecret ?? 'denv_turn_secret_e2e_m3';
  const authWindowMs = opts.authWindowMs ?? 5_000;
  const mentionEmailDelayMs = opts.mentionEmailDelayMs ?? 180_000;
  const approvalEmailDelayMs = opts.approvalEmailDelayMs ?? 30_000;

  let currentClockMs = opts.initialClockMs ?? Date.now();
  const nowMs = () => currentClockMs;

  const keyPair = generateEd25519KeyPair('m3_mock_jwks');
  const masterKey = crypto.randomBytes(32);
  const emailHmacKey = crypto.randomBytes(32);

  function sealSecret(plaintext: string): string {
    const iv = crypto.randomBytes(12);
    const cipher = crypto.createCipheriv('aes-256-gcm', masterKey, iv);
    const encrypted = Buffer.concat([cipher.update(plaintext, 'utf8'), cipher.final()]);
    const tag = cipher.getAuthTag();
    return `enc_v1:${iv.toString('base64')}:${tag.toString('base64')}:${encrypted.toString('base64')}`;
  }

  function openSecret(sealed: string): string {
    const parts = sealed.split(':');
    if (parts.length !== 4 || parts[0] !== 'enc_v1') {
      throw new Error(`Invalid sealed secret format: ${sealed}`);
    }
    const iv = Buffer.from(parts[1]!, 'base64');
    const tag = Buffer.from(parts[2]!, 'base64');
    const ct = Buffer.from(parts[3]!, 'base64');
    const decipher = crypto.createDecipheriv('aes-256-gcm', masterKey, iv);
    decipher.setAuthTag(tag);
    return Buffer.concat([decipher.update(ct), decipher.final()]).toString('utf8');
  }

  const channels = new Map<string, ChannelRecord>();
  const membersByChannel = new Map<string, Map<string, MemberRecord>>();
  const conversationsByChannel = new Map<string, Map<string, ConversationRecord>>();
  const messagesByConv = new Map<string, MessageRecord[]>();
  const workItemsByChannel = new Map<string, Map<string, WorkItemRecord>>();
  const scmConnectionsByChannel = new Map<string, Map<string, ScmConnectionRecord>>();
  const scmConnectionIndex = new Map<string, ScmConnectionRecord>();
  const scmWorkLinksByChannel = new Map<string, Map<string, ScmWorkLinkRecord>>();
  const processedWebhookDeliveries = new Set<string>();
  const rtcRoomsByChannel = new Map<string, Map<string, RtcRoomRecord>>();
  const roomDevicesByRoom = new Map<string, Map<string, Set<string>>>(); // roomId -> (userId -> Set<deviceId>)
  const webpushSubsByChannel = new Map<string, WebPushSubRecord[]>();
  const emailSettingsByChannel = new Map<string, EmailSettingsRecord>();
  const approvalsByChannel = new Map<string, Map<string, ApprovalRecord>>();
  const connectorBindingsByChannel = new Map<string, Map<string, ConnectorBindingRecord>>();
  const connectorBindingIndex = new Map<string, ConnectorBindingRecord>();
  const connectorMessageLinks = new Set<string>(); // `${connectorId}:${externalMsgId}`
  const connectorUserLinks = new Map<string, string>(); // `${channelId}:${platform}:${externalUserId}` -> userId

  const pendingEscalations: PendingSmtpEscalation[] = [];
  const imapQueue: InboundImapSeed[] = [];
  const outboundScmCalls: OutboundScmCall[] = [];
  const dispatchedWebPushes: MockWebPushDispatch[] = [];
  const mockSmtpOutbox: MockSmtpEmail[] = [];
  const notificationLogs: M3MockHarness['notificationLogs'] = [];
  const outboundConnectorDispatches: OutboundConnectorDispatch[] = [];
  const auditLogs: AuditEntry[] = [];

  const timers = new Set<ReturnType<typeof setTimeout>>();
  const wsClients = new Map<string, WsClientState>();
  const execCounter = { seq: 0 };

  function ensureChannelMaps(channelId: string) {
    if (!membersByChannel.has(channelId)) membersByChannel.set(channelId, new Map());
    if (!conversationsByChannel.has(channelId)) conversationsByChannel.set(channelId, new Map());
    if (!workItemsByChannel.has(channelId)) workItemsByChannel.set(channelId, new Map());
    if (!scmConnectionsByChannel.has(channelId)) scmConnectionsByChannel.set(channelId, new Map());
    if (!scmWorkLinksByChannel.has(channelId)) scmWorkLinksByChannel.set(channelId, new Map());
    if (!rtcRoomsByChannel.has(channelId)) rtcRoomsByChannel.set(channelId, new Map());
    if (!webpushSubsByChannel.has(channelId)) webpushSubsByChannel.set(channelId, []);
    if (!approvalsByChannel.has(channelId)) approvalsByChannel.set(channelId, new Map());
    if (!connectorBindingsByChannel.has(channelId)) {
      connectorBindingsByChannel.set(channelId, new Map());
    }
  }

  function problemResponse(
    status: number,
    code: string,
    message: string,
    details?: Record<string, unknown>,
  ): Response {
    const payload = {
      type: `https://denv.tinadec.local/errors/${code}`,
      title: code,
      status,
      code,
      message,
      detail: message,
      request_id: makeId('req_'),
      ...(details ? { details } : {}),
    };
    return new Response(JSON.stringify(payload), {
      status,
      headers: { 'Content-Type': 'application/problem+json; charset=utf-8' },
    });
  }

  function jsonResponse(status: number, body: unknown): Response {
    return new Response(JSON.stringify(body), {
      status,
      headers: { 'Content-Type': 'application/json; charset=utf-8' },
    });
  }

  function sanitizeScmConnection(conn: ScmConnectionRecord) {
    return {
      id: conn.id,
      channel_id: conn.channel_id,
      provider: conn.provider,
      base_url: conn.base_url,
      repo_full_name: conn.repo_full_name,
      sync_issues: conn.sync_issues,
      sync_prs: conn.sync_prs,
      created_at: conn.created_at,
    };
  }

  function sanitizeConnectorBinding(b: ConnectorBindingRecord) {
    return {
      id: b.id,
      channel_id: b.channel_id,
      platform: b.platform,
      conversation_id: b.conversation_id,
      external_channel_id: b.external_channel_id,
      sync_mode: b.sync_mode,
      enabled: b.enabled,
      created_at: b.created_at,
    };
  }

  interface AuthIdentity {
    kind: 'member' | 'connector_external';
    userId: string;
    channelId: string;
    baseRole: BaseRole;
    member?: MemberRecord;
    restrictedConversationId?: string;
    platform?: ConnectorPlatform;
  }

  function authenticateRequest(req: Request): { ok: true; auth: AuthIdentity } | { ok: false; res: Response } {
    const authHeader = req.headers.get('authorization') || '';
    if (!authHeader.startsWith('Bearer ')) {
      return { ok: false, res: problemResponse(401, 'unauthorized', 'Missing Bearer token') };
    }
    const token = authHeader.slice('Bearer '.length).trim();
    const verified = verifyJwtEdDsa(token, keyPair.publicKeyPem, {
      nowSec: Math.floor(nowMs() / 1000),
    });
    if (!verified.valid) {
      return {
        ok: false,
        res: problemResponse(401, 'unauthorized', `Invalid token: ${verified.reason ?? 'invalid'}`),
      };
    }

    const tokenSub = String(verified.payload.sub ?? '');
    const tokenAud = typeof verified.payload.aud === 'string' ? verified.payload.aud : '';
    const requestedChannelId = req.headers.get('x-channel-id') || tokenAud;
    if (!requestedChannelId || !channels.has(requestedChannelId)) {
      return { ok: false, res: problemResponse(403, 'channel_access_denied', 'Unknown channel') };
    }
    if (tokenAud && req.headers.get('x-channel-id') && req.headers.get('x-channel-id') !== tokenAud) {
      return {
        ok: false,
        res: problemResponse(403, 'channel_access_denied', 'Token audience does not match X-Channel-Id'),
      };
    }

    if (verified.payload.actor_kind === 'connector_external') {
      return {
        ok: true,
        auth: {
          kind: 'connector_external',
          userId: tokenSub,
          channelId: requestedChannelId,
          baseRole: 'guest',
          restrictedConversationId: String(verified.payload.bound_conversation_id ?? ''),
          platform: verified.payload.platform as ConnectorPlatform,
        },
      };
    }

    const members = membersByChannel.get(requestedChannelId);
    const member = members?.get(tokenSub);
    if (!member) {
      return {
        ok: false,
        res: problemResponse(403, 'channel_access_denied', 'User is not a member of this channel'),
      };
    }
    return {
      ok: true,
      auth: {
        kind: 'member',
        userId: tokenSub,
        channelId: requestedChannelId,
        baseRole: member.base_role,
        member,
      },
    };
  }

  function requireAdmin(auth: AuthIdentity): Response | null {
    if (auth.kind === 'connector_external') {
      return problemResponse(
        403,
        'connector_external_forbidden',
        'Unbound external connector identities cannot perform admin operations',
      );
    }
    if (auth.baseRole !== 'owner' && auth.baseRole !== 'admin') {
      return problemResponse(403, 'forbidden', 'Admin or owner role required');
    }
    return null;
  }

  function canAccessConversation(auth: AuthIdentity, conversationId: string): boolean {
    const convs = conversationsByChannel.get(auth.channelId);
    if (!convs?.has(conversationId)) return false;
    if (auth.kind === 'connector_external') {
      return auth.restrictedConversationId === conversationId;
    }
    if (auth.baseRole === 'guest') {
      return auth.member?.guest_visible_conversations.has(conversationId) ?? false;
    }
    return true;
  }

  function broadcastFrameToChannel(
    channelId: string,
    wireChannelId: number,
    op: string,
    data: unknown,
    filter?: (client: WsClientState) => boolean,
  ): boolean {
    const payloadBytes = Buffer.byteLength(JSON.stringify({ op, data }), 'utf8');
    if (payloadBytes > MAX_PAYLOAD_BYTES) {
      return false;
    }
    const frame = encodeJsonFrame(wireChannelId, op, data, { reqId: ++execCounter.seq });
    for (const client of wsClients.values()) {
      if (!client.authenticated || client.channelId !== channelId) continue;
      if (filter && !filter(client)) continue;
      try {
        client.ws.send(frame);
      } catch {
        // ignore closed sockets
      }
    }
    return true;
  }

  function appendMessage(optsMsg: {
    channelId: string;
    conversationId: string;
    senderKind: MessageRecord['sender_kind'];
    senderId: string;
    clientMsgId?: string;
    threadRootId?: string | null;
    replyToId?: string | null;
    kind: string;
    bodyText: string;
    payloadJson?: Record<string, unknown>;
    mentions?: Array<{ kind: string; id: string }>;
    originConnectorId?: string;
  }): MessageRecord {
    const conv = conversationsByChannel.get(optsMsg.channelId)?.get(optsMsg.conversationId);
    if (!conv) {
      throw new Error(`Conversation ${optsMsg.conversationId} not found in ${optsMsg.channelId}`);
    }
    const seq = ++conv.last_seq;
    const msg: MessageRecord = {
      id: makeId('msg_'),
      channel_id: optsMsg.channelId,
      conversation_id: optsMsg.conversationId,
      seq,
      sender_kind: optsMsg.senderKind,
      sender_id: optsMsg.senderId,
      client_msg_id: optsMsg.clientMsgId ?? makeId('cmsg_'),
      thread_root_id: optsMsg.threadRootId ?? null,
      reply_to_id: optsMsg.replyToId ?? null,
      kind: optsMsg.kind,
      body_text: optsMsg.bodyText,
      payload_json: optsMsg.payloadJson ?? {},
      created_at: nowMs(),
    };
    const key = `${optsMsg.channelId}:${optsMsg.conversationId}`;
    const list = messagesByConv.get(key) ?? [];
    list.push(msg);
    messagesByConv.set(key, list);

    broadcastFrameToChannel(optsMsg.channelId, ChannelId.IM, 'im.event', {
      event_kind: 'message.created',
      channel_id: optsMsg.channelId,
      conversation_id: optsMsg.conversationId,
      seq,
      message: msg,
    });

    // Outbound connector bridge (with echo-loop suppression)
    const bindings = connectorBindingsByChannel.get(optsMsg.channelId);
    if (bindings && ['text', 'agent_report', 'work_card'].includes(optsMsg.kind)) {
      for (const b of bindings.values()) {
        if (!b.enabled) continue;
        if (b.conversation_id !== optsMsg.conversationId) continue;
        if (b.sync_mode === 'inbound_only') continue;
        if (optsMsg.originConnectorId && b.id === optsMsg.originConnectorId) continue;
        const extMsgId = makeId('ext_out_');
        connectorMessageLinks.add(`${b.id}:${extMsgId}`);
        outboundConnectorDispatches.push({
          connector_id: b.id,
          channel_id: b.channel_id,
          platform: b.platform,
          external_channel_id: b.external_channel_id,
          message_id: msg.id,
          body_text: msg.body_text,
          kind: msg.kind,
          payload: msg.payload_json,
          sent_at: nowMs(),
        });
      }
    }

    // 3-Tier Notification Triggers for @mentions
    if (optsMsg.mentions && optsMsg.mentions.length > 0) {
      for (const m of optsMsg.mentions) {
        if (m.kind === 'user' && m.id !== optsMsg.senderId) {
          triggerThreeTierNotification({
            channelId: optsMsg.channelId,
            conversationId: optsMsg.conversationId,
            targetUserId: m.id,
            kind: 'mention',
            messageId: msg.id,
            messageSeq: msg.seq,
            threadRootId: msg.thread_root_id ?? msg.id,
            bodyPreview: msg.body_text,
          });
        }
      }
    }

    return msg;
  }

  function isUserFocusedOnConversation(
    channelId: string,
    userId: string,
    conversationId: string,
  ): boolean {
    for (const client of wsClients.values()) {
      if (
        client.authenticated &&
        client.channelId === channelId &&
        client.userId === userId &&
        client.focusedConversationId === conversationId
      ) {
        return true;
      }
    }
    return false;
  }

  function buildReplyToAddress(payload: {
    channel_id: string;
    conversation_id: string;
    thread_root_id?: string;
    work_item_id?: string;
    approval_id?: string;
    user_id: string;
    exp: number;
  }): string {
    const payloadB64u = base64UrlEncode(JSON.stringify(payload));
    const sig = crypto.createHmac('sha256', emailHmacKey).update(payloadB64u).digest();
    const sigB64u = base64UrlEncode(sig);
    return `reply+tok_${payloadB64u}.${sigB64u}@mail.denv.local`;
  }

  function parseAndVerifyReplyToAddress(address: string): {
    valid: boolean;
    reason?: string;
    payload?: {
      channel_id: string;
      conversation_id: string;
      thread_root_id?: string;
      work_item_id?: string;
      approval_id?: string;
      user_id: string;
      exp: number;
    };
  } {
    const cleanAddr = address.trim().replace(/^.*<([^>]+)>.*$/, '$1');
    const m = cleanAddr.match(/^reply\+tok_([A-Za-z0-9_-]+)\.([A-Za-z0-9_-]+)@/i);
    if (!m) {
      return { valid: false, reason: 'malformed_reply_token' };
    }
    const payloadB64u = m[1]!;
    const sigB64u = m[2]!;
    const expectedSig = base64UrlEncode(
      crypto.createHmac('sha256', emailHmacKey).update(payloadB64u).digest(),
    );
    if (!timingSafeEqualUtf8(sigB64u, expectedSig)) {
      return { valid: false, reason: 'invalid_reply_token_hmac' };
    }
    let parsed: {
      channel_id: string;
      conversation_id: string;
      thread_root_id?: string;
      work_item_id?: string;
      approval_id?: string;
      user_id: string;
      exp: number;
    };
    try {
      parsed = JSON.parse(base64UrlDecode(payloadB64u).toString('utf8'));
    } catch {
      return { valid: false, reason: 'invalid_reply_token_json' };
    }
    if (typeof parsed.exp !== 'number' || nowMs() > parsed.exp) {
      return { valid: false, reason: 'expired_reply_token' };
    }
    return { valid: true, payload: parsed };
  }

  function dispatchPendingEscalation(esc: PendingSmtpEscalation): boolean {
    if (esc.cancelled || esc.sent) return false;
    const conv = conversationsByChannel.get(esc.channel_id)?.get(esc.conversation_id);
    if (esc.kind === 'mention' && esc.message_seq !== undefined && conv) {
      const readSeq = conv.read_seq_by_user.get(esc.target_user_id) ?? 0;
      if (readSeq >= esc.message_seq) {
        esc.cancelled = true;
        return false;
      }
    }
    if (esc.kind === 'approval_requested' && esc.approval_id) {
      const approval = approvalsByChannel.get(esc.channel_id)?.get(esc.approval_id);
      if (approval && approval.status !== 'pending') {
        esc.cancelled = true;
        return false;
      }
    }

    const emailCfg = emailSettingsByChannel.get(esc.channel_id);
    if (!emailCfg) return false;

    const replyTo = buildReplyToAddress({
      channel_id: esc.channel_id,
      conversation_id: esc.conversation_id,
      thread_root_id: esc.thread_root_id,
      work_item_id: esc.work_item_id,
      approval_id: esc.approval_id,
      user_id: esc.target_user_id,
      exp: nowMs() + 7 * 86_400_000,
    });
    const messageId = `<denv.${esc.conversation_id}.${esc.message_id ?? esc.approval_id ?? esc.id}@mail.denv.local>`;
    const url = `https://denv.local/channels/${esc.channel_id}/c/${esc.conversation_id}${esc.message_id ? `?msg=${esc.message_id}` : ''}`;

    mockSmtpOutbox.push({
      channel_id: esc.channel_id,
      to: esc.target_email,
      from: emailCfg.from_address,
      subject:
        esc.kind === 'approval_requested'
          ? `[TinadecDenv] Approval Required: ${esc.approval_id}`
          : `[TinadecDenv] You were mentioned in ${conv?.title ?? esc.conversation_id}`,
      message_id: messageId,
      reply_to: replyTo,
      text: `${esc.body_preview}\n\nOpen in TinadecDenv: ${url}`,
      url,
      kind: esc.kind,
      sent_at: nowMs(),
    });
    notificationLogs.push({
      channel_id: esc.channel_id,
      user_id: esc.target_user_id,
      conversation_id: esc.conversation_id,
      tier: 'smtp',
      created_at: nowMs(),
    });
    esc.sent = true;
    return true;
  }

  function triggerThreeTierNotification(input: {
    channelId: string;
    conversationId: string;
    targetUserId: string;
    kind: 'mention' | 'approval_requested';
    messageId?: string;
    messageSeq?: number;
    threadRootId?: string;
    workItemId?: string;
    approvalId?: string;
    bodyPreview: string;
  }): void {
    const member = membersByChannel.get(input.channelId)?.get(input.targetUserId);
    const conv = conversationsByChannel.get(input.channelId)?.get(input.conversationId);
    if (!member || !conv) return;
    if (member.base_role === 'guest' && !member.guest_visible_conversations.has(input.conversationId)) {
      return;
    }

    // Tier 1: Focus suppression
    if (isUserFocusedOnConversation(input.channelId, input.targetUserId, input.conversationId)) {
      notificationLogs.push({
        channel_id: input.channelId,
        user_id: input.targetUserId,
        conversation_id: input.conversationId,
        tier: 'suppressed_focused',
        created_at: nowMs(),
      });
      return;
    }

    // Tier 2: Immediate VAPID Web Push
    const subs = (webpushSubsByChannel.get(input.channelId) ?? []).filter(
      (s) => s.user_id === input.targetUserId,
    );
    for (const sub of subs) {
      const vapidJwt = signJwtEdDsa(
        {
          aud: new URL(sub.endpoint).origin,
          exp: Math.floor(nowMs() / 1000) + 43200,
          sub: 'mailto:notify@denv.local',
        },
        keyPair.privateKeyPem,
        keyPair.kid,
      );
      dispatchedWebPushes.push({
        subscription_id: sub.id,
        channel_id: input.channelId,
        user_id: input.targetUserId,
        endpoint: sub.endpoint,
        authorization_header: `vapid t=${vapidJwt}, k=${keyPair.publicKeyRawHex}`,
        payload: {
          title:
            input.kind === 'approval_requested'
              ? 'Approval Requested'
              : 'New Mention in TinadecDenv',
          body: input.bodyPreview,
          channel_id: input.channelId,
          conversation_id: input.conversationId,
          message_id: input.messageId,
          approval_id: input.approvalId,
          work_item_id: input.workItemId,
          url: `/channels/${input.channelId}/c/${input.conversationId}`,
        },
        sent_at: nowMs(),
      });
      notificationLogs.push({
        channel_id: input.channelId,
        user_id: input.targetUserId,
        conversation_id: input.conversationId,
        tier: 'webpush',
        created_at: nowMs(),
      });
    }

    // Tier 3: Delayed SMTP Escalation (180s mention / 30s approval)
    const emailCfg = emailSettingsByChannel.get(input.channelId);
    if (member.email && emailCfg) {
      const delayMs = input.kind === 'approval_requested' ? approvalEmailDelayMs : mentionEmailDelayMs;
      const esc: PendingSmtpEscalation = {
        id: makeId('esc_'),
        channel_id: input.channelId,
        conversation_id: input.conversationId,
        target_user_id: input.targetUserId,
        target_email: member.email,
        kind: input.kind,
        message_id: input.messageId,
        message_seq: input.messageSeq,
        thread_root_id: input.threadRootId,
        work_item_id: input.workItemId,
        approval_id: input.approvalId,
        body_preview: input.bodyPreview,
        due_at_ms: nowMs() + delayMs,
        cancelled: false,
        sent: false,
      };
      pendingEscalations.push(esc);
    }
  }

  function processInboundEmailReply(input: {
    from: string;
    to: string;
    subject?: string;
    messageId: string;
    inReplyTo?: string;
    text: string;
  }): { status: number; body: Record<string, unknown> } {
    const verified = parseAndVerifyReplyToAddress(input.to);
    if (!verified.valid || !verified.payload) {
      auditLogs.push({
        kind: 'email_inbound_rejected',
        detail: { reason: verified.reason, to: input.to, from: input.from },
        created_at: nowMs(),
      });
      return {
        status: 403,
        body: { code: 'invalid_reply_token', message: `Invalid reply token: ${verified.reason}` },
      };
    }

    const { channel_id, conversation_id, thread_root_id, approval_id, user_id } = verified.payload;
    const members = membersByChannel.get(channel_id);
    const member = members?.get(user_id);
    const fromEmail = input.from.trim().replace(/^.*<([^>]+)>.*$/, '$1').toLowerCase();
    if (!member || member.email.toLowerCase() !== fromEmail) {
      auditLogs.push({
        kind: 'email_sender_mismatch',
        channel_id,
        detail: { expected_user_id: user_id, from: fromEmail },
        created_at: nowMs(),
      });
      return {
        status: 403,
        body: { code: 'sender_mismatch', message: 'From email does not match authorized channel member' },
      };
    }

    if (member.base_role === 'guest' && !member.guest_visible_conversations.has(conversation_id)) {
      return {
        status: 403,
        body: { code: 'forbidden', message: 'Guest does not have access to target conversation' },
      };
    }

    // Dedup via connector_message_links
    const dedupKey = `email:${channel_id}:${input.messageId}`;
    if (connectorMessageLinks.has(dedupKey)) {
      return { status: 200, body: { accepted: true, deduplicated: true } };
    }

    const cleanBody = stripEmailQuotes(input.text);

    // Mandatory High-Risk Approval Gate Block
    const approval = approval_id ? approvalsByChannel.get(channel_id)?.get(approval_id) : undefined;
    const isApprovalAttempt = /^\s*(\/?approve|yes|lgtm|ok\s+approve)\b/i.test(cleanBody);
    if (approval && isApprovalAttempt && isHighRiskApproval(approval)) {
      auditLogs.push({
        kind: 'email_high_risk_approval_blocked',
        channel_id,
        detail: {
          approval_id: approval.id,
          tool_name: approval.tool_name,
          risk_level: approval.risk_level,
          from: fromEmail,
        },
        created_at: nowMs(),
      });
      return {
        status: 403,
        body: {
          code: 'email_approval_forbidden',
          message:
            'High-risk tool approvals cannot be approved via email; confirm in TinadecDenv UI',
        },
      };
    }

    connectorMessageLinks.add(dedupKey);
    const msg = appendMessage({
      channelId: channel_id,
      conversationId: conversation_id,
      senderKind: 'user',
      senderId: member.user_id,
      threadRootId: thread_root_id ?? null,
      kind: 'text',
      bodyText: cleanBody,
      payloadJson: { source: 'email', email_message_id: input.messageId },
    });

    return { status: 200, body: { accepted: true, deduplicated: false, message_id: msg.id } };
  }

  function validatePlatformCredentials(
    platform: ConnectorPlatform,
    creds: Record<string, string>,
  ): string | null {
    if (!creds || typeof creds !== 'object' || Object.keys(creds).length === 0) {
      return 'credentials map must not be empty';
    }
    const has = (k: string) => typeof creds[k] === 'string' && creds[k]!.trim().length > 0;
    switch (platform) {
      case 'qq':
        if (!(has('app_id') && has('client_secret')) && !has('access_token')) {
          return 'qq requires (app_id + client_secret) or OneBot access_token';
        }
        return null;
      case 'wecom':
        if (!has('token') && !has('corp_secret')) {
          return 'wecom requires token or corp_secret';
        }
        return null;
      case 'wechat':
        if (!has('webhook_secret') && !has('access_token')) {
          return 'wechat requires webhook_secret or access_token';
        }
        return null;
      case 'lark':
        if (!has('app_id') && !has('encrypt_key') && !has('verification_token')) {
          return 'lark requires app_id, encrypt_key, or verification_token';
        }
        return null;
      case 'slack':
        if (!has('signing_secret') && !has('bot_token')) {
          return 'slack requires signing_secret or bot_token';
        }
        return null;
      case 'telegram':
        if (!has('bot_token') || !has('secret_token')) {
          return 'telegram requires bot_token and secret_token';
        }
        return null;
      case 'email':
        return null;
    }
  }

  function applyWorkSyncFromScm(optsSync: {
    conn: ScmConnectionRecord;
    linkKind: ScmLinkKind;
    externalNumber: number;
    externalUrl: string;
    externalState: string;
    ciOnly?: boolean;
    ciStatus?: string;
    title?: string;
    body?: string;
    workItemIdHint?: string;
    sourceConversationId?: string | null;
  }): WorkItemRecord | null {
    const channelId = optsSync.conn.channel_id;
    const links = scmWorkLinksByChannel.get(channelId)!;
    const workItems = workItemsByChannel.get(channelId)!;

    let existingLink: ScmWorkLinkRecord | undefined;
    for (const l of links.values()) {
      if (
        l.scm_connection_id === optsSync.conn.id &&
        l.link_kind === optsSync.linkKind &&
        l.external_number === optsSync.externalNumber
      ) {
        existingLink = l;
        break;
      }
      if (
        optsSync.workItemIdHint &&
        l.scm_connection_id === optsSync.conn.id &&
        l.work_item_id === optsSync.workItemIdHint
      ) {
        existingLink = l;
        break;
      }
    }

    let workItem: WorkItemRecord | undefined = existingLink
      ? workItems.get(existingLink.work_item_id)
      : undefined;

    if (!workItem && optsSync.workItemIdHint) {
      workItem = workItems.get(optsSync.workItemIdHint);
    }

    if (!workItem) {
      const refText = `${optsSync.title ?? ''} ${optsSync.body ?? ''}`;
      const m = refText.match(/\b(wrk_[A-Za-z0-9_]+)\b/);
      if (m?.[1]) {
        workItem = workItems.get(m[1]);
      }
    }

    let createdWorkItem = false;
    if (!workItem) {
      const convMap = conversationsByChannel.get(channelId);
      const fallbackConvId =
        optsSync.sourceConversationId ?? convMap?.keys().next().value ?? null;
      const ch = channels.get(channelId);
      workItem = {
        id: makeId('wrk_'),
        channel_id: channelId,
        title: optsSync.title ?? `${optsSync.conn.provider} #${optsSync.externalNumber}`,
        description_md: optsSync.body ?? '',
        status: 'todo',
        priority: 'medium',
        assignee_kind: null,
        assignee_id: null,
        progress_pct: 0,
        board_order: workItems.size,
        labels: [optsSync.conn.provider],
        source_conversation_id: fallbackConvId,
        source_message_ids: [],
        created_by: ch?.owner_user_id ?? 'usr_system',
        created_at: nowMs(),
        updated_at: nowMs(),
      };
      workItems.set(workItem.id, workItem);
      createdWorkItem = true;
    }

    if (optsSync.ciOnly) {
      // CI-only webhooks (check_run / check_suite / Pipeline Hook) must preserve terminal PR/work-item state
      if (createdWorkItem) {
        workItem.status = 'in_review';
      }
    } else if (optsSync.linkKind === 'pull_request') {
      if (optsSync.externalState === 'merged') {
        workItem.status = 'done';
        workItem.progress_pct = 100;
      } else if (
        optsSync.externalState === 'open' &&
        existingLink?.external_state !== 'merged' &&
        workItem.status !== 'done'
      ) {
        workItem.status = 'in_review';
      }
    } else if (optsSync.linkKind === 'issue') {
      if (optsSync.externalState === 'closed') {
        workItem.status = 'done';
        workItem.progress_pct = 100;
      } else if (optsSync.externalState === 'open' && workItem.status === 'done') {
        workItem.status = 'todo';
      }
    }
    workItem.updated_at = nowMs();

    if (!existingLink) {
      existingLink = {
        id: makeId('swl_'),
        channel_id: channelId,
        work_item_id: workItem.id,
        scm_connection_id: optsSync.conn.id,
        provider: optsSync.conn.provider,
        link_kind: optsSync.linkKind,
        external_number: optsSync.externalNumber,
        external_url: optsSync.externalUrl,
        external_state: optsSync.externalState,
        ci_status: optsSync.ciStatus ?? 'unknown',
        updated_at: nowMs(),
      };
      links.set(existingLink.id, existingLink);
    } else {
      if (!optsSync.ciOnly) {
        existingLink.external_state = optsSync.externalState;
      }
      if (optsSync.ciStatus) existingLink.ci_status = optsSync.ciStatus;
      existingLink.updated_at = nowMs();
    }

    broadcastFrameToChannel(channelId, ChannelId.EXEC, 'exec.work_updated', {
      channel_id: channelId,
      change_kind: 'scm.synced',
      work_item: workItem,
      work_item_id: workItem.id,
    });

    if (workItem.source_conversation_id) {
      appendMessage({
        channelId,
        conversationId: workItem.source_conversation_id,
        senderKind: 'system',
        senderId: 'system_scm',
        kind: 'work_card',
        bodyText: `[SCM ${optsSync.conn.provider}] ${optsSync.linkKind} #${optsSync.externalNumber} -> state=${existingLink.external_state}, ci=${existingLink.ci_status}`,
        payloadJson: {
          work_item_id: workItem.id,
          scm_work_link_id: existingLink.id,
          provider: optsSync.conn.provider,
          external_state: existingLink.external_state,
          ci_status: existingLink.ci_status,
        },
      });
    }

    return workItem;
  }

  function ingestConnectorMessage(optsIn: {
    binding: ConnectorBindingRecord;
    externalMsgId: string;
    externalUserId: string;
    externalUserName: string;
    text: string;
    rawPayload?: Record<string, unknown>;
  }): { deduplicated: boolean; message?: MessageRecord } {
    const dedupKey = `${optsIn.binding.id}:${optsIn.externalMsgId}`;
    if (connectorMessageLinks.has(dedupKey)) {
      return { deduplicated: true };
    }
    connectorMessageLinks.add(dedupKey);

    const boundUserId = connectorUserLinks.get(
      `${optsIn.binding.channel_id}:${optsIn.binding.platform}:${optsIn.externalUserId}`,
    );
    const badge = PLATFORM_BADGES[optsIn.binding.platform];
    const msg = appendMessage({
      channelId: optsIn.binding.channel_id,
      conversationId: optsIn.binding.conversation_id,
      senderKind: boundUserId ? 'user' : 'connector_external',
      senderId: boundUserId ?? `ext_${optsIn.binding.platform}_${optsIn.externalUserId}`,
      kind: 'text',
      bodyText: optsIn.text,
      payloadJson: {
        platform: optsIn.binding.platform,
        external_channel_id: optsIn.binding.external_channel_id,
        external_msg_id: optsIn.externalMsgId,
        external_user_id: optsIn.externalUserId,
        external_display_name: optsIn.externalUserName,
        platform_badge: badge,
        display_badge: `${badge} ${optsIn.externalUserName}`,
        ...(optsIn.rawPayload ? { raw: optsIn.rawPayload } : {}),
      },
      originConnectorId: optsIn.binding.id,
    });
    return { deduplicated: false, message: msg };
  }

  function handleWsBinaryFrame(state: WsClientState, rawBuf: Uint8Array): void {
    if (rawBuf.byteLength > 16 + MAX_PAYLOAD_BYTES) {
      state.ws.close(4002, 'frame_too_large');
      return;
    }

    let frame;
    try {
      frame = decodeFrame(rawBuf).frame;
    } catch {
      state.ws.close(4002, 'malformed_frame');
      return;
    }

    if (!state.authenticated && frame.channelId !== ChannelId.CTRL) {
      state.ws.close(4002, 'unauthenticated_non_ctrl');
      return;
    }

    if (frame.frameType === FrameType.PING) {
      if (frame.channelId !== ChannelId.CTRL) {
        state.ws.close(4002, 'ping_must_use_ctrl');
        return;
      }
      const pong = encodeFrame({
        channelId: ChannelId.CTRL,
        frameType: FrameType.PONG,
        flags: FrameFlags.NONE,
        reqId: frame.reqId,
        payload: new Uint8Array(0),
      });
      state.ws.send(pong);
      return;
    }

    if (!state.authenticated) {
      let env: { op?: string; data?: Record<string, unknown> };
      try {
        env = decodeJsonPayload(frame);
      } catch {
        state.ws.close(4002, 'invalid_hello_json');
        return;
      }
      if (env.op !== 'ctrl.hello' || !env.data) {
        state.ws.close(4002, 'expected_ctrl_hello');
        return;
      }
      const token = String(env.data.token ?? '');
      const verified = verifyJwtEdDsa(token, keyPair.publicKeyPem, {
        nowSec: Math.floor(nowMs() / 1000),
      });
      if (!verified.valid) {
        const errFrame = encodeJsonFrame(
          ChannelId.CTRL,
          'ctrl.error',
          { code: 'unauthorized', message: `Invalid token: ${verified.reason}` },
          { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
        );
        state.ws.send(errFrame);
        state.ws.close(4001, 'unauthorized');
        return;
      }

      const userId = String(verified.payload.sub ?? '');
      const channelId = String(verified.payload.aud ?? '');
      const member = membersByChannel.get(channelId)?.get(userId);
      if (!member) {
        state.ws.close(4001, 'channel_access_denied');
        return;
      }

      if (state.authTimer) {
        clearTimeout(state.authTimer);
        timers.delete(state.authTimer);
        state.authTimer = undefined;
      }

      state.authenticated = true;
      state.userId = userId;
      state.channelId = channelId;
      state.deviceId = String(env.data.device_id ?? 'dev_ws');
      state.deviceRole = env.data.device_role === 'worker' ? 'worker' : 'viewer';

      const helloOk = encodeJsonFrame(
        ChannelId.CTRL,
        'ctrl.hello_ok',
        {
          user: {
            id: member.user_id,
            handle: member.user_id,
            display_name: member.display_name,
            avatar_url: '',
          },
          channel_id: channelId,
          effective_role: member.base_role,
          effective_device_role: state.deviceRole,
          quota_state: {
            channel_id: channelId,
            state: channels.get(channelId)?.readonly_expired ? 'readonly_expired' : 'active',
            source: 'free_default',
            plan_tier: 'free',
            singleton_lock: hostMode === 'selfhost',
            max_members: 10,
            max_worker_devices: 3,
            current_members: membersByChannel.get(channelId)?.size ?? 1,
            current_workers: 1,
            relay_enabled: channels.get(channelId)?.turn_entitled ?? false,
            allow_local_auth: false,
          },
          server_time: nowMs(),
          gaps: [],
          pending_exec_events: 0,
        },
        { reqId: frame.reqId, frameType: FrameType.ACK },
      );
      state.ws.send(helloOk);
      return;
    }

    // Authenticated frame routing
    let env: { op?: string; data?: Record<string, unknown> };
    try {
      env = decodeJsonPayload(frame);
    } catch {
      state.ws.send(
        encodeJsonFrame(
          ChannelId.CTRL,
          'ctrl.error',
          { code: 'malformed_json', message: 'Invalid JSON frame payload' },
          { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
        ),
      );
      return;
    }

    const chId = state.channelId!;
    const uId = state.userId!;
    const dId = state.deviceId!;

    if (frame.channelId === ChannelId.CTRL && env.op === 'ctrl.focus') {
      const focused = Boolean(env.data?.focused);
      const targetConvId = String(env.data?.conversation_id ?? '');
      const member = membersByChannel.get(chId)?.get(uId);
      if (
        focused &&
        (!conversationsByChannel.get(chId)?.has(targetConvId) ||
          (member?.base_role === 'guest' && !member.guest_visible_conversations.has(targetConvId)))
      ) {
        state.focusedConversationId = undefined;
        return;
      }
      state.focusedConversationId = focused ? targetConvId : undefined;
      return;
    }

    if (frame.channelId === ChannelId.IM && env.op === 'im.read_ack') {
      const convId = String(env.data?.conversation_id ?? '');
      const readSeq = Number(env.data?.read_seq ?? 0);
      const conv = conversationsByChannel.get(chId)?.get(convId);
      const member = membersByChannel.get(chId)?.get(uId);
      if (
        conv &&
        member &&
        (member.base_role !== 'guest' || member.guest_visible_conversations.has(convId))
      ) {
        const prev = conv.read_seq_by_user.get(uId) ?? 0;
        if (readSeq > prev) conv.read_seq_by_user.set(uId, readSeq);
        for (const esc of pendingEscalations) {
          if (
            esc.channel_id === chId &&
            esc.conversation_id === convId &&
            esc.target_user_id === uId &&
            esc.message_seq !== undefined &&
            esc.message_seq <= readSeq
          ) {
            esc.cancelled = true;
          }
        }
      }
      return;
    }

    if (frame.channelId === ChannelId.IM && env.op === 'im.send') {
      const convId = String(env.data?.conversation_id ?? '');
      if (!conversationsByChannel.get(chId)?.has(convId)) {
        state.ws.send(
          encodeJsonFrame(
            ChannelId.CTRL,
            'ctrl.error',
            { code: 'conversation_not_found', message: 'Conversation not found in channel' },
            { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
          ),
        );
        return;
      }
      const member = membersByChannel.get(chId)?.get(uId);
      if (!member || (member.base_role === 'guest' && !member.guest_visible_conversations.has(convId))) {
        state.ws.send(
          encodeJsonFrame(
            ChannelId.CTRL,
            'ctrl.error',
            { code: 'forbidden', message: 'Guest does not have access to target conversation' },
            { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
          ),
        );
        return;
      }
      const msg = appendMessage({
        channelId: chId,
        conversationId: convId,
        senderKind: 'user',
        senderId: uId,
        clientMsgId: String(env.data?.client_msg_id ?? makeId('cmsg_')),
        threadRootId: (env.data?.thread_root_id as string | null | undefined) ?? null,
        replyToId: (env.data?.reply_to_id as string | null | undefined) ?? null,
        kind: String(env.data?.kind ?? 'text'),
        bodyText: String(env.data?.body ?? ''),
        payloadJson: (env.data?.payload_json as Record<string, unknown> | undefined) ?? {},
        mentions: (env.data?.mentions as Array<{ kind: string; id: string }> | undefined) ?? [],
      });
      state.ws.send(
        encodeJsonFrame(
          ChannelId.IM,
          'im.send_ack',
          {
            message_id: msg.id,
            conversation_id: convId,
            seq: msg.seq,
            created_at: msg.created_at,
            deduplicated: false,
          },
          { reqId: frame.reqId, frameType: FrameType.ACK },
        ),
      );
      return;
    }

    if (frame.channelId === ChannelId.SIGNAL && env.op === 'rtc.signal') {
      const data = env.data ?? {};
      const kind = String(data.kind ?? '');
      if (!(RTC_SIGNAL_KINDS as readonly string[]).includes(kind)) {
        state.ws.send(
          encodeJsonFrame(
            ChannelId.CTRL,
            'ctrl.error',
            { code: 'invalid_rtc_signal_kind', message: `Unsupported rtc.signal kind '${kind}'` },
            { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
          ),
        );
        return;
      }

      // Server-side anti-spoofing identity stamping
      const stamped: Record<string, unknown> = {
        ...data,
        kind,
        from_user_id: uId,
        from_device_id: dId,
      };

      // Guard against stamped outbound frame exceeding MAX_PAYLOAD_BYTES (4 MiB)
      const stampedPayloadBytes = Buffer.byteLength(
        JSON.stringify({ op: 'rtc.signal', data: stamped }),
        'utf8',
      );
      if (stampedPayloadBytes > MAX_PAYLOAD_BYTES) {
        state.ws.send(
          encodeJsonFrame(
            ChannelId.CTRL,
            'ctrl.error',
            {
              code: 'frame_too_large',
              message: `Stamped rtc.signal payload (${stampedPayloadBytes} bytes) exceeds MAX_PAYLOAD_BYTES (${MAX_PAYLOAD_BYTES})`,
            },
            { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
          ),
        );
        return;
      }

      const senderMember = membersByChannel.get(chId)?.get(uId);
      // Enforce room_id / conversation_id visibility even when to_user_id is present
      if (typeof data.room_id === 'string' && data.room_id.length > 0) {
        const targetRoom = rtcRoomsByChannel.get(chId)?.get(data.room_id);
        if (!targetRoom) {
          state.ws.send(
            encodeJsonFrame(
              ChannelId.CTRL,
              'ctrl.error',
              { code: 'rtc_room_not_found', message: `Room ${data.room_id} not found in channel` },
              { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
            ),
          );
          return;
        }
        if (
          senderMember?.base_role === 'guest' &&
          !senderMember.guest_visible_conversations.has(targetRoom.conversation_id)
        ) {
          state.ws.send(
            encodeJsonFrame(
              ChannelId.CTRL,
              'ctrl.error',
              { code: 'forbidden', message: 'Guest cannot signal in unwhitelisted room' },
              { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
            ),
          );
          return;
        }
      }
      if (typeof data.conversation_id === 'string' && data.conversation_id.length > 0) {
        if (
          !conversationsByChannel.get(chId)?.has(data.conversation_id) ||
          (senderMember?.base_role === 'guest' &&
            !senderMember.guest_visible_conversations.has(data.conversation_id))
        ) {
          state.ws.send(
            encodeJsonFrame(
              ChannelId.CTRL,
              'ctrl.error',
              { code: 'forbidden', message: 'Forbidden conversation target in rtc.signal' },
              { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
            ),
          );
          return;
        }
      }

      // SFU Room Signaling
      if (kind === 'sfu_join' || kind === 'sfu_leave' || (data.room_id && !data.to_user_id)) {
        const roomId = String(data.room_id ?? '');
        const room = rtcRoomsByChannel.get(chId)?.get(roomId);
        if (!room) {
          state.ws.send(
            encodeJsonFrame(
              ChannelId.CTRL,
              'ctrl.error',
              { code: 'rtc_room_not_found', message: `Room ${roomId} not found in channel` },
              { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
            ),
          );
          return;
        }
        if (
          senderMember?.base_role === 'guest' &&
          !senderMember.guest_visible_conversations.has(room.conversation_id)
        ) {
          state.ws.send(
            encodeJsonFrame(
              ChannelId.CTRL,
              'ctrl.error',
              { code: 'forbidden', message: 'Guest cannot join unwhitelisted room' },
              { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
            ),
          );
          return;
        }

        if (kind === 'sfu_join') {
          room.participants.add(uId);
          room.participant_devices.set(uId, dId);
          let roomDevs = roomDevicesByRoom.get(roomId);
          if (!roomDevs) {
            roomDevs = new Map();
            roomDevicesByRoom.set(roomId, roomDevs);
          }
          let userDevs = roomDevs.get(uId);
          if (!userDevs) {
            userDevs = new Set();
            roomDevs.set(uId, userDevs);
          }
          userDevs.add(dId);
          const sdp = typeof data.sdp === 'string' ? data.sdp : '';
          if (sdp) {
            if (!sdp.includes('m=audio')) {
              state.ws.send(
                encodeJsonFrame(
                  ChannelId.CTRL,
                  'ctrl.error',
                  { code: 'invalid_sdp', message: 'SFU offer SDP must include m=audio' },
                  { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
                ),
              );
              return;
            }
            const hasScreen = room.media_kind === 'audio_screen' && sdp.includes('m=video');
            const sfuAnswerSdp = [
              'v=0',
              'o=denv-pion-sfu 1 1 IN IP4 127.0.0.1',
              's=TinadecDenv SFU',
              't=0 0',
              'm=audio 9 UDP/TLS/RTP/SAVPF 111',
              'a=rtpmap:111 opus/48000/2',
              ...(hasScreen
                ? ['m=video 9 UDP/TLS/RTP/SAVPF 96', 'a=rtpmap:96 VP8/90000', 'a=content:slides']
                : []),
            ].join('\r\n');
            state.ws.send(
              encodeJsonFrame(
                ChannelId.SIGNAL,
                'rtc.signal',
                {
                  kind: 'answer',
                  session_ref: data.session_ref ?? roomId,
                  room_id: roomId,
                  conversation_id: room.conversation_id,
                  from_user_id: 'sfu_pion_router',
                  from_device_id: 'dev_sfu',
                  to_user_id: uId,
                  to_device_id: dId,
                  sdp: sfuAnswerSdp,
                },
                { reqId: ++execCounter.seq },
              ),
            );
          }
          // Notify other participants of join
          broadcastFrameToChannel(
            chId,
            ChannelId.SIGNAL,
            'rtc.signal',
            stamped,
            (c) => c.userId !== uId && room.participants.has(c.userId ?? ''),
          );
          return;
        }

        if (kind === 'sfu_leave') {
          const roomDevs = roomDevicesByRoom.get(roomId);
          const userDevs = roomDevs?.get(uId);
          if (userDevs) {
            userDevs.delete(dId);
            if (userDevs.size === 0) {
              roomDevs!.delete(uId);
              room.participants.delete(uId);
              room.participant_devices.delete(uId);
            } else {
              room.participant_devices.set(uId, userDevs.values().next().value!);
            }
          } else {
            room.participants.delete(uId);
            room.participant_devices.delete(uId);
          }
          if (!room.participants.has(uId)) {
            broadcastFrameToChannel(
              chId,
              ChannelId.SIGNAL,
              'rtc.signal',
              stamped,
              (c) => c.userId !== uId && room.participants.has(c.userId ?? ''),
            );
          }
          if (room.participants.size === 0 && room.closed_at === null) {
            room.closed_at = nowMs();
            appendMessage({
              channelId: chId,
              conversationId: room.conversation_id,
              senderKind: 'system',
              senderId: 'system_rtc',
              kind: 'call_record',
              bodyText: `Call ended (${room.media_kind})`,
              payloadJson: { room_id: room.room_id, media_kind: room.media_kind },
            });
          }
          return;
        }

        if (kind === 'offer' || kind === 'answer' || kind === 'ice_candidate') {
          if (kind === 'offer' && typeof data.sdp === 'string') {
            const hasScreen = room.media_kind === 'audio_screen' && data.sdp.includes('m=video');
            const sfuAnswerSdp = [
              'v=0',
              'o=denv-pion-sfu 2 2 IN IP4 127.0.0.1',
              's=TinadecDenv SFU Renegotiation',
              't=0 0',
              'm=audio 9 UDP/TLS/RTP/SAVPF 111',
              ...(hasScreen
                ? ['m=video 9 UDP/TLS/RTP/SAVPF 96', 'a=rtpmap:96 VP8/90000']
                : []),
            ].join('\r\n');
            state.ws.send(
              encodeJsonFrame(
                ChannelId.SIGNAL,
                'rtc.signal',
                {
                  kind: 'answer',
                  session_ref: data.session_ref ?? roomId,
                  room_id: roomId,
                  conversation_id: room.conversation_id,
                  from_user_id: 'sfu_pion_router',
                  from_device_id: 'dev_sfu',
                  to_user_id: uId,
                  to_device_id: dId,
                  sdp: sfuAnswerSdp,
                },
                { reqId: ++execCounter.seq },
              ),
            );
          } else {
            broadcastFrameToChannel(
              chId,
              ChannelId.SIGNAL,
              'rtc.signal',
              stamped,
              (c) => c.userId !== uId && room.participants.has(c.userId ?? ''),
            );
          }
          return;
        }
      }

      // 1v1 P2P Signaling Relay
      const toUserId = typeof data.to_user_id === 'string' ? data.to_user_id : '';
      if (!toUserId) {
        state.ws.send(
          encodeJsonFrame(
            ChannelId.CTRL,
            'ctrl.error',
            { code: 'missing_target', message: '1v1 rtc.signal requires to_user_id or room_id' },
            { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
          ),
        );
        return;
      }

      const targetMember = membersByChannel.get(chId)?.get(toUserId);
      if (!targetMember) {
        state.ws.send(
          encodeJsonFrame(
            ChannelId.CTRL,
            'ctrl.error',
            {
              code: 'forbidden_signal_target',
              message: `Target user ${toUserId} is not in channel ${chId}`,
            },
            { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
          ),
        );
        return;
      }

      const toDeviceId = typeof data.to_device_id === 'string' ? data.to_device_id : undefined;
      broadcastFrameToChannel(chId, ChannelId.SIGNAL, 'rtc.signal', stamped, (c) => {
        if (c.userId !== toUserId) return false;
        if (toDeviceId && c.deviceId !== toDeviceId) return false;
        return true;
      });
    }
  }

  const server = Bun.serve<{ connId: string }>({
    hostname: '127.0.0.1',
    port: ctx.config.mockPortBase || 0,
    async fetch(req, srv) {
      const url = new URL(req.url);
      const pathname = url.pathname;
      const method = req.method.toUpperCase();

      if (pathname === '/ws/v1') {
        const connId = makeId('ws_');
        if (srv.upgrade(req, { data: { connId } })) {
          return undefined;
        }
        return problemResponse(400, 'upgrade_failed', 'WebSocket upgrade failed');
      }

      if (method === 'GET' && pathname === '/api/v1/health') {
        return jsonResponse(200, { ok: true, host_mode: hostMode });
      }

      if (method === 'GET' && pathname === '/.well-known/jwks.json') {
        return jsonResponse(200, { keys: [keyPair.jwk] });
      }

      // Mock External SCM API endpoints (used by outbound SCM issue/state sync)
      const extScmMatch = pathname.match(/^\/mock-ext\/scm\/(github|gitee|gitlab)\/(.+)$/);
      if (extScmMatch) {
        const provider = extScmMatch[1] as ScmProvider;
        const restPath = extScmMatch[2]!;
        const authHeader =
          req.headers.get('authorization') || req.headers.get('private-token') || '';
        let bodyObj: Record<string, unknown> = {};
        try {
          bodyObj = (await req.json()) as Record<string, unknown>;
        } catch {
          bodyObj = {};
        }
        outboundScmCalls.push({
          provider,
          method,
          path: restPath,
          authHeader,
          body: bodyObj,
          timestamp: nowMs(),
        });
        const extNum = 100 + outboundScmCalls.length;
        return jsonResponse(method === 'POST' ? 201 : 200, {
          number: extNum,
          iid: extNum,
          html_url: `https://mock.${provider}.local/${restPath}/${extNum}`,
          web_url: `https://mock.${provider}.local/${restPath}/${extNum}`,
          state: bodyObj.state ?? 'open',
        });
      }

      // Public SCM Webhooks (no Bearer JWT)
      const scmWebhookMatch = pathname.match(
        /^\/api\/v1\/webhooks\/scm\/([a-z0-9_-]+)\/([a-zA-Z0-9_-]+)$/,
      );
      if (method === 'POST' && scmWebhookMatch) {
        const provider = scmWebhookMatch[1]!;
        const bindingId = scmWebhookMatch[2]!;
        if (!['github', 'gitee', 'gitlab'].includes(provider)) {
          return problemResponse(400, 'validation_error', `Unsupported SCM provider '${provider}'`);
        }
        const conn = scmConnectionIndex.get(bindingId);
        if (!conn) {
          return problemResponse(404, 'scm_connection_not_found', `SCM connection '${bindingId}' not found`);
        }
        if (conn.provider !== provider) {
          return problemResponse(
            400,
            'validation_error',
            `Provider mismatch: expected '${conn.provider}', got '${provider}'`,
          );
        }

        const rawBody = await req.text();

        // Constant-time provider signature verification
        if (provider === 'github') {
          const sigHeader = req.headers.get('x-hub-signature-256') ?? '';
          const expected =
            'sha256=' +
            crypto.createHmac('sha256', conn.webhook_secret).update(rawBody, 'utf8').digest('hex');
          if (!sigHeader.startsWith('sha256=') || !timingSafeEqualUtf8(sigHeader, expected)) {
            return problemResponse(
              401,
              'invalid_webhook_signature',
              'Invalid or missing X-Hub-Signature-256',
            );
          }
        } else if (provider === 'gitlab') {
          const tokenHeader = req.headers.get('x-gitlab-token') ?? '';
          if (!tokenHeader || !timingSafeEqualUtf8(tokenHeader, conn.webhook_secret)) {
            return problemResponse(401, 'invalid_webhook_signature', 'Invalid X-Gitlab-Token');
          }
        } else if (provider === 'gitee') {
          const tokenHeader = req.headers.get('x-gitee-token') ?? '';
          const tsHeader = req.headers.get('x-gitee-timestamp');
          let validGitee = false;
          if (tsHeader) {
            const tsNum = Number(tsHeader);
            if (!Number.isFinite(tsNum) || Math.abs(nowMs() - tsNum) > 3_600_000) {
              return problemResponse(401, 'invalid_webhook_signature', 'Expired X-Gitee-Timestamp');
            }
            const expectedHmac = crypto
              .createHmac('sha256', conn.webhook_secret)
              .update(`${tsHeader}\n${conn.webhook_secret}`, 'utf8')
              .digest('base64');
            validGitee =
              timingSafeEqualUtf8(tokenHeader, expectedHmac) ||
              timingSafeEqualUtf8(tokenHeader, conn.webhook_secret);
          } else {
            validGitee = Boolean(tokenHeader) && timingSafeEqualUtf8(tokenHeader, conn.webhook_secret);
          }
          if (!validGitee) {
            return problemResponse(401, 'invalid_webhook_signature', 'Invalid X-Gitee-Token');
          }
        }

        let payload: Record<string, unknown>;
        try {
          payload = JSON.parse(rawBody) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON webhook body');
        }

        const deliveryId =
          req.headers.get('x-github-delivery') ||
          req.headers.get('x-gitlab-event-uuid') ||
          req.headers.get('x-gitee-event-uuid');
        if (deliveryId) {
          const dKey = `${conn.id}:${deliveryId}`;
          if (processedWebhookDeliveries.has(dKey)) {
            return jsonResponse(200, { accepted: true, processed_events: 0 });
          }
          processedWebhookDeliveries.add(dKey);
        }

        let processedEvents = 0;
        if (provider === 'github') {
          const ev = req.headers.get('x-github-event') ?? '';
          if (ev === 'issues' && conn.sync_issues) {
            const issue = (payload.issue ?? {}) as Record<string, unknown>;
            const action = String(payload.action ?? '');
            const extState = action === 'closed' ? 'closed' : 'open';
            applyWorkSyncFromScm({
              conn,
              linkKind: 'issue',
              externalNumber: Number(issue.number ?? 1),
              externalUrl: String(issue.html_url ?? ''),
              externalState: extState,
              title: String(issue.title ?? 'GitHub Issue'),
              body: String(issue.body ?? ''),
            });
            processedEvents = 1;
          } else if (ev === 'pull_request' && conn.sync_prs) {
            const pr = (payload.pull_request ?? {}) as Record<string, unknown>;
            const action = String(payload.action ?? '');
            const merged = Boolean(pr.merged);
            const extState =
              action === 'closed' ? (merged ? 'merged' : 'closed') : 'open';
            applyWorkSyncFromScm({
              conn,
              linkKind: 'pull_request',
              externalNumber: Number(pr.number ?? 1),
              externalUrl: String(pr.html_url ?? ''),
              externalState: extState,
              title: String(pr.title ?? 'GitHub PR'),
              body: String(pr.body ?? ''),
            });
            processedEvents = 1;
          } else if ((ev === 'check_run' || ev === 'check_suite') && conn.sync_prs) {
            const cr = ((payload.check_run ?? payload.check_suite) ?? {}) as Record<string, unknown>;
            const status = String(cr.status ?? '');
            const conclusion = String(cr.conclusion ?? '');
            let ciStatus = 'pending';
            if (status === 'completed' || conclusion) {
              if (conclusion === 'success') ciStatus = 'success';
              else if (['failure', 'timed_out', 'cancelled'].includes(conclusion)) {
                ciStatus = 'failure';
              } else ciStatus = 'unknown';
            }
            const prs = (cr.pull_requests as Array<Record<string, unknown>> | undefined) ?? [];
            const prNum = Number(prs[0]?.number ?? payload.pr_number ?? 1);
            applyWorkSyncFromScm({
              conn,
              linkKind: 'pull_request',
              externalNumber: prNum,
              externalUrl: String(cr.html_url ?? ''),
              externalState: 'open',
              ciOnly: true,
              ciStatus,
              workItemIdHint: typeof payload.work_item_id === 'string' ? payload.work_item_id : undefined,
            });
            processedEvents = 1;
          }
        } else if (provider === 'gitlab') {
          const ev = req.headers.get('x-gitlab-event') ?? '';
          const attrs = (payload.object_attributes ?? {}) as Record<string, unknown>;
          if (ev === 'Issue Hook' && conn.sync_issues) {
            const state = String(attrs.state ?? attrs.action ?? 'opened');
            applyWorkSyncFromScm({
              conn,
              linkKind: 'issue',
              externalNumber: Number(attrs.iid ?? 1),
              externalUrl: String(attrs.url ?? ''),
              externalState: state === 'closed' || state === 'close' ? 'closed' : 'open',
              title: String(attrs.title ?? 'GitLab Issue'),
              body: String(attrs.description ?? ''),
            });
            processedEvents = 1;
          } else if (ev === 'Merge Request Hook' && conn.sync_prs) {
            const state = String(attrs.state ?? attrs.action ?? 'opened');
            const extState =
              state === 'merged' || state === 'merge'
                ? 'merged'
                : state === 'closed' || state === 'close'
                  ? 'closed'
                  : 'open';
            applyWorkSyncFromScm({
              conn,
              linkKind: 'pull_request',
              externalNumber: Number(attrs.iid ?? 1),
              externalUrl: String(attrs.url ?? ''),
              externalState: extState,
              title: String(attrs.title ?? 'GitLab MR'),
              body: String(attrs.description ?? ''),
            });
            processedEvents = 1;
          } else if (ev === 'Pipeline Hook' && conn.sync_prs) {
            const rawStatus = String(attrs.status ?? '');
            const ciStatus =
              rawStatus === 'success'
                ? 'success'
                : rawStatus === 'failed' || rawStatus === 'canceled'
                  ? 'failure'
                  : rawStatus === 'running' || rawStatus === 'pending'
                    ? 'pending'
                    : 'unknown';
            const mr = (payload.merge_request ?? {}) as Record<string, unknown>;
            const mrIid = Number(mr.iid ?? payload.mr_iid ?? 1);
            applyWorkSyncFromScm({
              conn,
              linkKind: 'pull_request',
              externalNumber: mrIid,
              externalUrl: String(mr.url ?? ''),
              externalState: 'open',
              ciOnly: true,
              ciStatus,
              workItemIdHint: typeof payload.work_item_id === 'string' ? payload.work_item_id : undefined,
            });
            processedEvents = 1;
          }
        } else if (provider === 'gitee') {
          const ev = req.headers.get('x-gitee-event') ?? '';
          if (ev === 'Issue Hook' && conn.sync_issues) {
            const issue = (payload.issue ?? {}) as Record<string, unknown>;
            const action = String(payload.action ?? '');
            applyWorkSyncFromScm({
              conn,
              linkKind: 'issue',
              externalNumber: Number(issue.number ?? 1),
              externalUrl: String(issue.html_url ?? ''),
              externalState: action === 'close' || action === 'closed' ? 'closed' : 'open',
              title: String(issue.title ?? 'Gitee Issue'),
              body: String(issue.body ?? ''),
            });
            processedEvents = 1;
          } else if (ev === 'Merge Request Hook' && conn.sync_prs) {
            const pr = (payload.pull_request ?? {}) as Record<string, unknown>;
            const action = String(payload.action ?? '');
            const merged = Boolean(pr.merged) || action === 'merge';
            const extState =
              merged ? 'merged' : action === 'close' || action === 'closed' ? 'closed' : 'open';
            applyWorkSyncFromScm({
              conn,
              linkKind: 'pull_request',
              externalNumber: Number(pr.number ?? 1),
              externalUrl: String(pr.html_url ?? ''),
              externalState: extState,
              title: String(pr.title ?? 'Gitee PR'),
              body: String(pr.body ?? ''),
            });
            processedEvents = 1;
          }
        }

        return jsonResponse(200, { accepted: true, processed_events: processedEvents });
      }

      // Public Inbound Email Webhook
      if (method === 'POST' && pathname === '/api/v1/webhooks/email/inbound') {
        let body: Record<string, unknown>;
        try {
          body = (await req.json()) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON body');
        }
        const to = String(body.to ?? '');
        const parsedToken = parseAndVerifyReplyToAddress(to);
        if (!parsedToken.valid || !parsedToken.payload) {
          return problemResponse(403, 'invalid_reply_token', `Invalid reply token: ${parsedToken.reason}`);
        }
        const emailCfg = emailSettingsByChannel.get(parsedToken.payload.channel_id);
        if (!emailCfg || emailCfg.inbound_mode !== 'webhook') {
          return problemResponse(
            409,
            'email_inbound_disabled',
            `Email inbound webhook requires inbound_mode='webhook'`,
          );
        }
        const expectedSecret = emailCfg.inbound_webhook_secret_enc
          ? openSecret(emailCfg.inbound_webhook_secret_enc).trim()
          : '';
        const gotSecret = req.headers.get('x-inbound-secret') ?? '';
        if (!expectedSecret || !timingSafeEqualUtf8(gotSecret, expectedSecret)) {
          return problemResponse(401, 'unauthorized', 'Invalid X-Inbound-Secret');
        }
        const result = processInboundEmailReply({
          from: String(body.from ?? ''),
          to,
          subject: typeof body.subject === 'string' ? body.subject : undefined,
          messageId: String(body.message_id ?? makeId('eml_')),
          inReplyTo: typeof body.in_reply_to === 'string' ? body.in_reply_to : undefined,
          text: String(body.text ?? ''),
        });
        if (result.status >= 400) {
          return problemResponse(
            result.status,
            String(result.body.code ?? 'error'),
            String(result.body.message ?? 'Email inbound rejected'),
          );
        }
        return jsonResponse(200, result.body);
      }

      // Public Connector Inbound Webhooks
      const connWebhookMatch = pathname.match(
        /^\/api\/v1\/webhooks\/connectors\/([a-z0-9_-]+)\/([a-zA-Z0-9_-]+)$/,
      );
      if (method === 'POST' && connWebhookMatch) {
        const platform = connWebhookMatch[1] as ConnectorPlatform;
        const bindingId = connWebhookMatch[2]!;
        const binding = connectorBindingIndex.get(bindingId);
        if (!binding || binding.platform !== platform) {
          return problemResponse(404, 'connector_not_found', 'Connector binding not found');
        }
        if (!binding.enabled) {
          return problemResponse(409, 'connector_disabled', 'Connector binding is disabled');
        }
        if (binding.sync_mode === 'outbound_only') {
          return problemResponse(
            403,
            'connector_inbound_disabled',
            'Connector sync_mode is outbound_only',
          );
        }

        const rawBody = await req.text();
        const creds = JSON.parse(openSecret(binding.credentials_enc)) as Record<string, string>;
        let payload: Record<string, unknown>;
        try {
          payload = JSON.parse(rawBody) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON connector webhook');
        }

        if (platform === 'slack') {
          const signingSecret = (creds.signing_secret ?? '').trim();
          if (!signingSecret) {
            return problemResponse(
              401,
              'invalid_webhook_signature',
              'Slack signing_secret is not configured',
            );
          }
          const tsHeader = req.headers.get('x-slack-request-timestamp') ?? '';
          const sigHeader = req.headers.get('x-slack-signature') ?? '';
          const tsSec = Number(tsHeader);
          const nowSec = Math.floor(nowMs() / 1000);
          if (!Number.isFinite(tsSec) || Math.abs(nowSec - tsSec) > 300) {
            return problemResponse(
              401,
              'stale_webhook_timestamp',
              'Slack timestamp outside 300s replay window',
            );
          }
          const base = `v0:${tsHeader}:${rawBody}`;
          const expected =
            'v0=' +
            crypto
              .createHmac('sha256', signingSecret)
              .update(base, 'utf8')
              .digest('hex');
          if (!sigHeader.startsWith('v0=') || !timingSafeEqualUtf8(sigHeader, expected)) {
            return problemResponse(401, 'invalid_webhook_signature', 'Invalid X-Slack-Signature');
          }
          if (payload.type === 'url_verification') {
            return jsonResponse(200, { challenge: payload.challenge });
          }
          const ev = (payload.event ?? {}) as Record<string, unknown>;
          const res = ingestConnectorMessage({
            binding,
            externalMsgId: String(payload.event_id ?? ev.client_msg_id ?? ev.ts ?? makeId('slk_')),
            externalUserId: String(ev.user ?? 'U_UNKNOWN'),
            externalUserName: String(ev.user_name ?? ev.user ?? 'Slack User'),
            text: String(ev.text ?? ''),
            rawPayload: payload,
          });
          return jsonResponse(200, { ok: true, deduplicated: res.deduplicated, message_id: res.message?.id });
        }

        if (platform === 'lark') {
          const ts = req.headers.get('x-lark-request-timestamp') ?? '';
          const nonce = req.headers.get('x-lark-request-nonce') ?? '';
          const sig = req.headers.get('x-lark-signature') ?? '';
          const encKey =
            (typeof creds.encrypt_key === 'string' && creds.encrypt_key.trim()) ||
            (typeof creds.verification_token === 'string' && creds.verification_token.trim()) ||
            '';
          if (!encKey) {
            return problemResponse(
              401,
              'invalid_webhook_signature',
              'Lark encrypt_key or verification_token is not configured',
            );
          }
          const expected = crypto
            .createHash('sha256')
            .update(`${ts}${nonce}${encKey}${rawBody}`, 'utf8')
            .digest('hex');
          if (!sig || !timingSafeEqualUtf8(sig, expected)) {
            return problemResponse(401, 'invalid_webhook_signature', 'Invalid X-Lark-Signature');
          }
          if (payload.type === 'url_verification') {
            return jsonResponse(200, { challenge: payload.challenge });
          }
          // Interactive card callback updating work item
          if (payload.action && typeof payload.action === 'object') {
            const actionObj = payload.action as Record<string, unknown>;
            const val = (actionObj.value ?? {}) as Record<string, unknown>;
            const workItemId = String(val.work_item_id ?? '');
            const nextStatusRaw = String(val.status ?? 'in_progress');
            if (!VALID_WORK_STATUSES.has(nextStatusRaw as WorkItemRecord['status'])) {
              return problemResponse(
                400,
                'validation_error',
                `Invalid work item status '${nextStatusRaw}' in Lark card callback`,
              );
            }
            const nextStatus = nextStatusRaw as WorkItemRecord['status'];
            const wi = workItemsByChannel.get(binding.channel_id)?.get(workItemId);
            if (wi) {
              wi.status = nextStatus;
              wi.updated_at = nowMs();
              return jsonResponse(200, { ok: true, updated_work_item_id: wi.id, status: wi.status });
            }
          }
          const ev = ((payload.event as Record<string, unknown> | undefined) ?? payload) as Record<
            string,
            unknown
          >;
          const msgObj = (ev.message ?? {}) as Record<string, unknown>;
          const senderObj = (ev.sender ?? {}) as Record<string, unknown>;
          const senderIdObj = (senderObj.sender_id ?? {}) as Record<string, unknown>;
          const res = ingestConnectorMessage({
            binding,
            externalMsgId: String(msgObj.message_id ?? payload.event_id ?? makeId('lrk_')),
            externalUserId: String(senderIdObj.open_id ?? senderObj.open_id ?? 'ou_lark'),
            externalUserName: String(senderObj.display_name ?? '飞书成员'),
            text: String(msgObj.content ?? ev.text ?? ''),
            rawPayload: payload,
          });
          return jsonResponse(200, { ok: true, deduplicated: res.deduplicated, message_id: res.message?.id });
        }

        if (platform === 'wecom' || platform === 'wechat') {
          if (platform === 'wecom') {
            const wecomToken = (creds.token ?? '').trim();
            if (!wecomToken) {
              return problemResponse(
                401,
                'invalid_webhook_signature',
                'WeCom token is not configured',
              );
            }
            const ts = url.searchParams.get('timestamp') ?? req.headers.get('x-wecom-timestamp') ?? '';
            const nonce = url.searchParams.get('nonce') ?? req.headers.get('x-wecom-nonce') ?? '';
            const msgSig =
              url.searchParams.get('msg_signature') ?? req.headers.get('x-wecom-signature') ?? '';
            const encryptField = String(payload.Encrypt ?? rawBody);
            const sorted = [wecomToken, ts, nonce, encryptField].sort().join('');
            const expectedSha1 = crypto.createHash('sha1').update(sorted, 'utf8').digest('hex');
            if (!msgSig || !timingSafeEqualUtf8(msgSig, expectedSha1)) {
              return problemResponse(401, 'invalid_webhook_signature', 'Invalid WeCom msg_signature');
            }
          } else {
            const token = req.headers.get('x-wechat-token') ?? '';
            const sig = req.headers.get('x-wechat-signature') ?? '';
            const wcAccessTok = (creds.access_token ?? '').trim();
            const wcHookSec = (creds.webhook_secret ?? '').trim();
            const expectedHmac = wcHookSec
              ? crypto.createHmac('sha256', wcHookSec).update(rawBody, 'utf8').digest('hex')
              : '';
            const ok =
              (token && wcAccessTok && timingSafeEqualUtf8(token, wcAccessTok)) ||
              (sig && wcHookSec && timingSafeEqualUtf8(sig, expectedHmac));
            if (!ok) {
              return problemResponse(401, 'invalid_webhook_signature', 'Invalid WeChat webhook auth');
            }
          }
          const res = ingestConnectorMessage({
            binding,
            externalMsgId: String(payload.MsgId ?? payload.msg_id ?? makeId('wc_')),
            externalUserId: String(payload.FromUserName ?? payload.from_user_id ?? 'wx_user'),
            externalUserName: String(payload.FromDisplayName ?? payload.from_user_name ?? '企微同事'),
            text: String(payload.Content ?? payload.text ?? ''),
            rawPayload: payload,
          });
          return jsonResponse(200, { ok: true, deduplicated: res.deduplicated, message_id: res.message?.id });
        }

        if (platform === 'qq') {
          if (creds.access_token && !creds.client_secret) {
            // OneBot v11 webhook / callback check
            const auth = req.headers.get('authorization') ?? '';
            const sig = req.headers.get('x-signature') ?? '';
            const expectedSha1 =
              'sha1=' +
              crypto.createHmac('sha1', creds.access_token).update(rawBody, 'utf8').digest('hex');
            const bearerOk = timingSafeEqualUtf8(auth, `Bearer ${creds.access_token}`);
            const hmacOk = sig.startsWith('sha1=') && timingSafeEqualUtf8(sig, expectedSha1);
            if (!bearerOk && !hmacOk) {
              return problemResponse(401, 'invalid_webhook_signature', 'Invalid OneBot v11 auth');
            }
          } else {
            // QQ Official Bot Ed25519 or HMAC-SHA256
            const ts = req.headers.get('x-signature-timestamp') ?? '';
            const sigHex = req.headers.get('x-signature-ed25519') ?? '';
            const edPubPem = creds.ed25519_public_key_pem;
            let verifiedQq = false;
            if (edPubPem && sigHex) {
              try {
                verifiedQq = crypto.verify(
                  null,
                  Buffer.from(`${ts}${rawBody}`, 'utf8'),
                  edPubPem,
                  Buffer.from(sigHex, 'hex'),
                );
              } catch {
                verifiedQq = false;
              }
            } else if (creds.client_secret && sigHex) {
              const expectedHmac = crypto
                .createHmac('sha256', creds.client_secret)
                .update(`${ts}${rawBody}`, 'utf8')
                .digest('hex');
              verifiedQq = timingSafeEqualUtf8(sigHex, expectedHmac);
            }
            if (!verifiedQq) {
              return problemResponse(401, 'invalid_webhook_signature', 'Invalid QQ Official signature');
            }
            if (payload.op === 13) {
              const d = (payload.d ?? {}) as Record<string, unknown>;
              const plainToken = String(d.plain_token ?? '');
              const eventTs = String(d.event_ts ?? ts);
              const respSig = crypto
                .createHmac('sha256', creds.client_secret ?? '')
                .update(`${eventTs}${plainToken}`, 'utf8')
                .digest('hex');
              return jsonResponse(200, { plain_token: plainToken, signature: respSig });
            }
          }

          const d = (payload.d ?? payload) as Record<string, unknown>;
          const author = (d.author ?? payload.sender ?? {}) as Record<string, unknown>;
          const res = ingestConnectorMessage({
            binding,
            externalMsgId: String(d.id ?? payload.message_id ?? makeId('qq_')),
            externalUserId: String(author.member_openid ?? author.user_id ?? payload.user_id ?? 'qq_u'),
            externalUserName: String(author.nickname ?? author.username ?? 'QQ User'),
            text: String(d.content ?? payload.raw_message ?? payload.text ?? ''),
            rawPayload: payload,
          });
          return jsonResponse(200, { ok: true, deduplicated: res.deduplicated, message_id: res.message?.id });
        }

        if (platform === 'telegram') {
          const gotSecret = req.headers.get('x-telegram-bot-api-secret-token') ?? '';
          const expectedTgSecret = (creds.secret_token ?? '').trim();
          if (!expectedTgSecret || !gotSecret || !timingSafeEqualUtf8(gotSecret, expectedTgSecret)) {
            return problemResponse(
              401,
              'invalid_webhook_signature',
              'Invalid X-Telegram-Bot-Api-Secret-Token',
            );
          }
          const msgObj = (payload.message ?? {}) as Record<string, unknown>;
          const fromObj = (msgObj.from ?? {}) as Record<string, unknown>;
          const res = ingestConnectorMessage({
            binding,
            externalMsgId: String(payload.update_id ?? msgObj.message_id ?? makeId('tg_')),
            externalUserId: String(fromObj.id ?? 'tg_user'),
            externalUserName: String(fromObj.username ?? fromObj.first_name ?? 'Telegram User'),
            text: String(msgObj.text ?? ''),
            rawPayload: payload,
          });
          return jsonResponse(200, { ok: true, deduplicated: res.deduplicated, message_id: res.message?.id });
        }

        return problemResponse(400, 'validation_error', `Unsupported connector platform '${platform}'`);
      }

      // All remaining endpoints require Bearer JWT auth
      const authRes = authenticateRequest(req);
      if (!authRes.ok) return authRes.res;
      const auth = authRes.auth;
      const channel = channels.get(auth.channelId)!;

      const isWrite = method !== 'GET' && method !== 'HEAD';
      if (isWrite && channel.readonly_expired) {
        return problemResponse(403, 'readonly_expired', 'Channel license grace period expired');
      }

      // Conversations messages list & create (for verification & unbound external user checks)
      const convMsgsMatch = pathname.match(/^\/api\/v1\/conversations\/([a-zA-Z0-9_-]+)\/messages$/);
      if (convMsgsMatch) {
        const convId = convMsgsMatch[1]!;
        if (!canAccessConversation(auth, convId)) {
          return problemResponse(403, 'forbidden', 'No access to target conversation');
        }
        if (method === 'GET') {
          const items = messagesByConv.get(`${auth.channelId}:${convId}`) ?? [];
          return jsonResponse(200, { items, has_more: false });
        }
        if (method === 'POST') {
          let body: Record<string, unknown>;
          try {
            body = (await req.json()) as Record<string, unknown>;
          } catch {
            return problemResponse(400, 'validation_error', 'Malformed JSON body');
          }
          const msgKind = String(body.kind ?? 'text');
          if (auth.kind === 'connector_external' && msgKind !== 'text') {
            return problemResponse(
              403,
              'connector_external_forbidden',
              `Unbound external connector identity cannot send message kind '${msgKind}'`,
            );
          }
          const msg = appendMessage({
            channelId: auth.channelId,
            conversationId: convId,
            senderKind: auth.kind === 'connector_external' ? 'connector_external' : 'user',
            senderId: auth.userId,
            kind: msgKind,
            bodyText: String(body.body_text ?? body.body ?? ''),
            payloadJson: (body.payload_json as Record<string, unknown> | undefined) ?? {},
            mentions: (body.mentions as Array<{ kind: string; id: string }> | undefined) ?? [],
          });
          return jsonResponse(201, msg);
        }
      }

      // Attachments route check (for unbound external restriction test)
      if (method === 'GET' && pathname.startsWith('/api/v1/attachments/')) {
        if (auth.kind === 'connector_external') {
          return problemResponse(
            403,
            'connector_external_forbidden',
            'Unbound external connector identity cannot access channel attachments',
          );
        }
        return problemResponse(404, 'not_found', 'Attachment not found');
      }

      // Roles route check (for unbound external restriction test)
      if (pathname === '/api/v1/roles') {
        const admErr = requireAdmin(auth);
        if (admErr) return admErr;
        return jsonResponse(200, { items: [] });
      }

      // Feature #23: SCM Connections
      if (method === 'POST' && pathname === '/api/v1/scm/connections') {
        const admErr = requireAdmin(auth);
        if (admErr) return admErr;
        let body: Record<string, unknown>;
        try {
          body = (await req.json()) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON body');
        }
        const provider = String(body.provider ?? '') as ScmProvider;
        const baseUrl = String(body.base_url ?? '');
        const repoFullName = String(body.repo_full_name ?? '').trim();
        const accessToken = String(body.access_token ?? '').trim();
        if (!['github', 'gitee', 'gitlab'].includes(provider)) {
          return problemResponse(400, 'validation_error', `Invalid SCM provider '${provider}'`);
        }
        if (!isValidHttpUrl(baseUrl) || !repoFullName || !accessToken) {
          return problemResponse(
            400,
            'validation_error',
            'base_url (http/https), repo_full_name, and access_token are required',
          );
        }
        const id = makeId('scm_');
        if (body.webhook_secret !== undefined) {
          if (typeof body.webhook_secret !== 'string' || body.webhook_secret.trim().length === 0) {
            return problemResponse(
              400,
              'validation_error',
              'webhook_secret must not be empty or whitespace',
            );
          }
        }
        const webhookSecret =
          typeof body.webhook_secret === 'string' && body.webhook_secret.trim().length > 0
            ? body.webhook_secret.trim()
            : `whsec_${crypto.randomBytes(16).toString('hex')}`;
        const conn: ScmConnectionRecord = {
          id,
          channel_id: auth.channelId,
          provider,
          base_url: baseUrl.replace(/\/+$/, ''),
          repo_full_name: repoFullName,
          access_token_enc: sealSecret(accessToken),
          webhook_secret: webhookSecret,
          sync_issues: body.sync_issues !== false,
          sync_prs: body.sync_prs !== false,
          created_at: nowMs(),
        };
        scmConnectionsByChannel.get(auth.channelId)!.set(id, conn);
        scmConnectionIndex.set(id, conn);
        return jsonResponse(201, {
          connection: sanitizeScmConnection(conn),
          webhook_url: `${srv.url.toString().replace(/\/+$/, '')}/api/v1/webhooks/scm/${provider}/${id}`,
          webhook_secret: webhookSecret,
        });
      }

      // Feature #23: Work Items & Views Query
      if (method === 'GET' && pathname === '/api/v1/work/views/query') {
        if (auth.kind === 'connector_external') {
          return problemResponse(
            403,
            'connector_external_forbidden',
            'Unbound external connector identity cannot query channel work views',
          );
        }
        let items = Array.from(workItemsByChannel.get(auth.channelId)?.values() ?? []);
        let scmLinks = Array.from(scmWorkLinksByChannel.get(auth.channelId)?.values() ?? []);
        if (auth.baseRole === 'guest' && auth.member) {
          items = items.filter((w) => auth.member!.guest_visible_work_items.has(w.id));
          const allowedWorkIds = new Set(items.map((w) => w.id));
          scmLinks = scmLinks.filter((l) => allowedWorkIds.has(l.work_item_id));
        }
        return jsonResponse(200, {
          items,
          milestones: [],
          dependencies: [],
          scm_links: scmLinks,
        });
      }

      if (method === 'POST' && pathname === '/api/v1/work/items') {
        if (auth.kind === 'connector_external') {
          return problemResponse(
            403,
            'connector_external_forbidden',
            'Unbound external connector identity cannot create work items directly',
          );
        }
        if (auth.baseRole === 'guest') {
          return problemResponse(403, 'forbidden', 'Guests cannot create work items');
        }
        let body: Record<string, unknown>;
        try {
          body = (await req.json()) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON body');
        }
        const title = String(body.title ?? '').trim();
        if (!title) {
          return problemResponse(400, 'validation_error', 'title is required');
        }
        const wiStatus = (body.status ?? 'todo') as WorkItemRecord['status'];
        if (!VALID_WORK_STATUSES.has(wiStatus)) {
          return problemResponse(400, 'validation_error', `Invalid work item status '${String(body.status)}'`);
        }
        const sourceConvId =
          typeof body.source_conversation_id === 'string' && body.source_conversation_id.trim().length > 0
            ? body.source_conversation_id
            : null;
        if (sourceConvId && !conversationsByChannel.get(auth.channelId)?.has(sourceConvId)) {
          return problemResponse(
            404,
            'conversation_not_found',
            'source_conversation_id not found in current channel',
          );
        }

        const createScmIssue = Boolean(body.create_scm_issue);
        const scmConnId =
          typeof body.scm_connection_id === 'string' ? body.scm_connection_id : undefined;
        let conn: ScmConnectionRecord | undefined;
        if (createScmIssue) {
          if (!scmConnId) {
            return problemResponse(
              400,
              'validation_error',
              'scm_connection_id is required when create_scm_issue=true',
            );
          }
          conn = scmConnectionsByChannel.get(auth.channelId)?.get(scmConnId);
          if (!conn) {
            return problemResponse(
              404,
              'scm_connection_not_found',
              'SCM connection not found in current channel',
            );
          }
        }

        const workItem: WorkItemRecord = {
          id: makeId('wrk_'),
          channel_id: auth.channelId,
          title,
          description_md: String(body.description_md ?? ''),
          status: wiStatus,
          priority: (body.priority as WorkItemRecord['priority']) ?? 'medium',
          assignee_kind: (body.assignee_kind as string | undefined) ?? null,
          assignee_id: (body.assignee_id as string | undefined) ?? null,
          progress_pct: Number(body.progress_pct ?? 0),
          board_order: Number(body.board_order ?? 0),
          labels: Array.isArray(body.labels) ? (body.labels as string[]) : [],
          source_conversation_id: sourceConvId,
          source_message_ids: Array.isArray(body.source_message_ids)
            ? (body.source_message_ids as string[])
            : [],
          created_by: auth.userId,
          created_at: nowMs(),
          updated_at: nowMs(),
        };
        workItemsByChannel.get(auth.channelId)!.set(workItem.id, workItem);

        if (conn) {
          const decryptedToken = openSecret(conn.access_token_enc);
          const srvBase = srv.url.toString().replace(/\/+$/, '');
          const apiBase =
            conn.base_url.startsWith(srvBase)
              ? `${conn.base_url}/repos/${conn.repo_full_name}/issues`
              : `${srvBase}/mock-ext/scm/${conn.provider}/repos/${conn.repo_full_name}/issues`;
          const extRes = await fetch(apiBase, {
            method: 'POST',
            headers: {
              'Content-Type': 'application/json',
              Authorization: `Bearer ${decryptedToken}`,
            },
            body: JSON.stringify({ title: workItem.title, body: workItem.description_md }),
          });
          const extData = (await extRes.json()) as Record<string, unknown>;
          const extNum = Number(extData.number ?? extData.iid ?? 1);
          const link: ScmWorkLinkRecord = {
            id: makeId('swl_'),
            channel_id: auth.channelId,
            work_item_id: workItem.id,
            scm_connection_id: conn.id,
            provider: conn.provider,
            link_kind: 'issue',
            external_number: extNum,
            external_url: String(extData.html_url ?? extData.web_url ?? ''),
            external_state: 'open',
            ci_status: 'unknown',
            updated_at: nowMs(),
          };
          scmWorkLinksByChannel.get(auth.channelId)!.set(link.id, link);
        }

        return jsonResponse(201, workItem);
      }

      const patchWorkMatch = pathname.match(/^\/api\/v1\/work\/items\/([a-zA-Z0-9_-]+)$/);
      if (method === 'PATCH' && patchWorkMatch) {
        if (auth.kind === 'connector_external') {
          return problemResponse(403, 'connector_external_forbidden', 'Forbidden for external user');
        }
        const wiId = patchWorkMatch[1]!;
        const wi = workItemsByChannel.get(auth.channelId)?.get(wiId);
        if (!wi) {
          return problemResponse(404, 'work_item_not_found', 'Work item not found in channel');
        }
        if (auth.baseRole === 'guest' && !auth.member?.guest_visible_work_items.has(wiId)) {
          return problemResponse(
            403,
            'forbidden',
            'Guest cannot mutate unwhitelisted work item',
          );
        }
        const body = (await req.json()) as Record<string, unknown>;
        if (typeof body.status === 'string') {
          if (!VALID_WORK_STATUSES.has(body.status as WorkItemRecord['status'])) {
            return problemResponse(400, 'validation_error', `Invalid work item status '${body.status}'`);
          }
          wi.status = body.status as WorkItemRecord['status'];
        }
        if (typeof body.progress_pct === 'number') {
          wi.progress_pct = body.progress_pct;
        }
        wi.updated_at = nowMs();

        // Outbound SCM issue close sync
        if (wi.status === 'done' || wi.status === 'cancelled') {
          for (const link of scmWorkLinksByChannel.get(auth.channelId)?.values() ?? []) {
            if (link.work_item_id === wi.id && link.link_kind === 'issue' && link.external_state === 'open') {
              const conn = scmConnectionsByChannel.get(auth.channelId)?.get(link.scm_connection_id);
              if (conn) {
                const decryptedToken = openSecret(conn.access_token_enc);
                const srvBase = srv.url.toString().replace(/\/+$/, '');
                const apiBase =
                  conn.base_url.startsWith(srvBase)
                    ? `${conn.base_url}/repos/${conn.repo_full_name}/issues/${link.external_number}`
                    : `${srvBase}/mock-ext/scm/${conn.provider}/repos/${conn.repo_full_name}/issues/${link.external_number}`;
                await fetch(apiBase, {
                  method: 'PATCH',
                  headers: {
                    'Content-Type': 'application/json',
                    Authorization: `Bearer ${decryptedToken}`,
                  },
                  body: JSON.stringify({ state: 'closed' }),
                });
                link.external_state = 'closed';
                link.updated_at = nowMs();
              }
            }
          }
        }
        return jsonResponse(200, wi);
      }

      // Feature #24: RTC Rooms & TURN Credentials
      if (method === 'POST' && pathname === '/api/v1/rtc/rooms') {
        if (auth.kind === 'connector_external') {
          return problemResponse(
            403,
            'connector_external_forbidden',
            'Unbound external connector identity cannot create SFU rooms',
          );
        }
        if (hostMode === 'official_cloud') {
          return problemResponse(
            403,
            'rtc_sfu_unavailable',
            'SFU media rooms are only hosted by denv-selfhost; use 1v1 P2P signaling on Official Hub',
          );
        }
        let body: Record<string, unknown>;
        try {
          body = (await req.json()) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON body');
        }
        const convId = String(body.conversation_id ?? '');
        const mediaKind = String(body.media_kind ?? '') as RtcMediaKind;
        if (!convId || !['audio', 'audio_screen'].includes(mediaKind)) {
          return problemResponse(
            400,
            'validation_error',
            'conversation_id and media_kind (audio | audio_screen) are required',
          );
        }
        if (!conversationsByChannel.get(auth.channelId)?.has(convId)) {
          return problemResponse(404, 'conversation_not_found', 'Conversation not found in channel');
        }
        if (!canAccessConversation(auth, convId)) {
          return problemResponse(403, 'forbidden', 'Guest cannot access this conversation');
        }

        const room: RtcRoomRecord = {
          room_id: makeId('rtc_'),
          channel_id: auth.channelId,
          conversation_id: convId,
          media_kind: mediaKind,
          created_by: auth.userId,
          participants: new Set<string>([auth.userId]),
          participant_devices: new Map<string, string>(),
          created_at: nowMs(),
          closed_at: null,
        };
        rtcRoomsByChannel.get(auth.channelId)!.set(room.room_id, room);

        const iceServers: Array<{ urls: string[]; username?: string; credential?: string }> = [
          { urls: ['stun:stun.l.google.com:19302'] },
        ];
        if (channel.turn_entitled) {
          const expSec = Math.floor(nowMs() / 1000) + 3600;
          const username = `${expSec}:${auth.userId}`;
          const credential = crypto
            .createHmac('sha1', turnSharedSecret)
            .update(username)
            .digest('base64');
          iceServers.push({
            urls: ['turn:127.0.0.1:3478?transport=udp'],
            username,
            credential,
          });
        }

        return jsonResponse(201, {
          room_id: room.room_id,
          conversation_id: convId,
          ice_servers: iceServers,
          participants: Array.from(room.participants),
        });
      }

      if (method === 'GET' && pathname === '/api/v1/rtc/turn-credentials') {
        if (auth.kind === 'connector_external') {
          return problemResponse(403, 'connector_external_forbidden', 'Forbidden for external user');
        }
        if (!channel.turn_entitled) {
          return problemResponse(
            403,
            'turn_not_entitled',
            'TURN relay requires paid subscription or SelfHost relay_enabled=true',
          );
        }
        const expSec = Math.floor(nowMs() / 1000) + 3600;
        const username = `${expSec}:${auth.userId}`;
        const credential = crypto
          .createHmac('sha1', turnSharedSecret)
          .update(username)
          .digest('base64');
        return jsonResponse(200, {
          ice_servers: [
            { urls: ['stun:stun.l.google.com:19302'] },
            {
              urls: ['turn:127.0.0.1:3478?transport=udp'],
              username,
              credential,
            },
          ],
          expires_at: expSec * 1000,
        });
      }

      // Feature #25: Web Push Subscribe & Email Settings
      if (method === 'POST' && pathname === '/api/v1/notify/webpush/subscribe') {
        if (auth.kind === 'connector_external') {
          return problemResponse(403, 'connector_external_forbidden', 'Forbidden for external user');
        }
        let body: Record<string, unknown>;
        try {
          body = (await req.json()) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON body');
        }
        const endpoint = String(body.endpoint ?? '');
        const keys = (body.keys ?? {}) as Record<string, unknown>;
        const p256dh = String(keys.p256dh ?? '');
        const authKey = String(keys.auth ?? '');
        let validEndpoint = false;
        try {
          const u = new URL(endpoint);
          validEndpoint = u.protocol === 'https:' || (u.protocol === 'http:' && u.hostname === '127.0.0.1');
        } catch {
          validEndpoint = false;
        }
        if (!validEndpoint || p256dh.length < 16 || authKey.length < 8) {
          return problemResponse(
            400,
            'validation_error',
            'Valid push endpoint and p256dh (>=16) / auth (>=8) keys are required',
          );
        }

        const list = webpushSubsByChannel.get(auth.channelId)!;
        const existingIdx = list.findIndex(
          (s) => s.user_id === auth.userId && s.endpoint === endpoint,
        );
        const rec: WebPushSubRecord = {
          id: existingIdx >= 0 ? list[existingIdx]!.id : makeId('wps_'),
          channel_id: auth.channelId,
          user_id: auth.userId,
          device_id: typeof body.device_id === 'string' ? body.device_id : undefined,
          endpoint,
          p256dh,
          auth: authKey,
          created_at: nowMs(),
        };
        if (existingIdx >= 0) list[existingIdx] = rec;
        else list.push(rec);
        return jsonResponse(200, { subscribed: true });
      }

      if (method === 'PUT' && pathname === '/api/v1/settings/email') {
        const admErr = requireAdmin(auth);
        if (admErr) return admErr;
        let body: Record<string, unknown>;
        try {
          body = (await req.json()) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON body');
        }
        const smtpHost = String(body.smtp_host ?? '').trim();
        const smtpPort = Number(body.smtp_port ?? 0);
        const smtpUser = String(body.smtp_user ?? '').trim();
        const fromAddress = String(body.from_address ?? '').trim();
        const inboundMode = String(body.inbound_mode ?? '') as EmailInboundMode;
        if (
          !smtpHost ||
          !Number.isInteger(smtpPort) ||
          smtpPort < 1 ||
          smtpPort > 65535 ||
          !smtpUser ||
          !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(fromAddress) ||
          !['imap', 'webhook', 'disabled'].includes(inboundMode)
        ) {
          return problemResponse(400, 'validation_error', 'Invalid SMTP or inbound_mode fields');
        }
        if (inboundMode === 'imap' && (typeof body.imap_host !== 'string' || !body.imap_host.trim())) {
          return problemResponse(400, 'validation_error', 'imap_host is required when inbound_mode=imap');
        }
        if (
          inboundMode === 'webhook' &&
          (typeof body.inbound_webhook_secret !== 'string' || !body.inbound_webhook_secret.trim())
        ) {
          return problemResponse(
            400,
            'validation_error',
            'inbound_webhook_secret is required when inbound_mode=webhook',
          );
        }

        const rec: EmailSettingsRecord = {
          channel_id: auth.channelId,
          smtp_host: smtpHost,
          smtp_port: smtpPort,
          smtp_user: smtpUser,
          smtp_password_enc: sealSecret(String(body.smtp_password ?? '')),
          from_address: fromAddress,
          use_tls: Boolean(body.use_tls),
          inbound_mode: inboundMode,
          imap_host: typeof body.imap_host === 'string' ? body.imap_host : undefined,
          imap_port: typeof body.imap_port === 'number' ? body.imap_port : undefined,
          imap_user: typeof body.imap_user === 'string' ? body.imap_user : undefined,
          imap_password_enc:
            typeof body.imap_password === 'string' ? sealSecret(body.imap_password) : undefined,
          inbound_webhook_secret_enc:
            typeof body.inbound_webhook_secret === 'string'
              ? sealSecret(body.inbound_webhook_secret)
              : undefined,
          updated_at: nowMs(),
        };
        emailSettingsByChannel.set(auth.channelId, rec);

        let testSent = false;
        if (typeof body.test_recipient === 'string' && body.test_recipient.includes('@')) {
          mockSmtpOutbox.push({
            channel_id: auth.channelId,
            to: body.test_recipient,
            from: rec.from_address,
            subject: '[TinadecDenv] SMTP Configuration Test',
            message_id: `<denv.test.${makeId('eml_')}@mail.denv.local>`,
            reply_to: rec.from_address,
            text: 'TinadecDenv SMTP configuration test succeeded.',
            kind: 'test',
            sent_at: nowMs(),
          });
          testSent = true;
        }
        return jsonResponse(200, { configured: true, test_sent: testSent });
      }

      // Approval Decision Endpoint (for T3-003 / T4-003 & Unbound External Permission Test)
      const approvalDecideMatch = pathname.match(
        /^\/api\/v1\/exec\/approvals\/([a-zA-Z0-9_-]+)\/decision$/,
      );
      if (method === 'POST' && approvalDecideMatch) {
        if (auth.kind === 'connector_external') {
          return problemResponse(
            403,
            'connector_external_forbidden',
            'Unbound external connector identity cannot decide approval requests',
          );
        }
        const aprId = approvalDecideMatch[1]!;
        const approval = approvalsByChannel.get(auth.channelId)?.get(aprId);
        if (!approval) {
          return problemResponse(404, 'approval_not_found', 'Approval request not found');
        }
        if (!approval.eligible_approver_ids.includes(auth.userId)) {
          return problemResponse(403, 'forbidden', 'User is not an eligible approver');
        }
        const body = (await req.json()) as Record<string, unknown>;
        const decision = body.decision === 'approved' ? 'approved' : 'rejected';
        approval.status = decision;
        approval.decision = decision;
        approval.decided_by_user_id = auth.userId;
        approval.decision_reason = typeof body.reason === 'string' ? body.reason : undefined;
        approval.decided_at = nowMs();

        for (const esc of pendingEscalations) {
          if (esc.channel_id === auth.channelId && esc.approval_id === approval.id) {
            esc.cancelled = true;
          }
        }

        const payload = {
          approval_id: approval.id,
          execution_id: approval.execution_id,
          core_permission_req_id: approval.core_permission_req_id,
          decision,
          scope: body.scope ?? 'once',
          reason: approval.decision_reason,
          idempotency_key: makeId('idem_'),
          decided_by_user_id: auth.userId,
          decided_at: approval.decided_at,
        };
        broadcastFrameToChannel(auth.channelId, ChannelId.EXEC, 'exec.approval_decided', payload);
        return jsonResponse(200, payload);
      }

      // Feature #26: Omni-Channel Connectors
      if (method === 'GET' && pathname === '/api/v1/connectors') {
        if (auth.kind === 'connector_external') {
          return problemResponse(
            403,
            'connector_external_forbidden',
            'Unbound external connector identity cannot list channel connectors',
          );
        }
        const items = Array.from(connectorBindingsByChannel.get(auth.channelId)?.values() ?? []).map(
          sanitizeConnectorBinding,
        );
        return jsonResponse(200, { items });
      }

      const connUpsertMatch = pathname.match(/^\/api\/v1\/connectors\/([a-z0-9_-]+)$/);
      if (method === 'POST' && connUpsertMatch) {
        const admErr = requireAdmin(auth);
        if (admErr) return admErr;
        const platform = connUpsertMatch[1] as ConnectorPlatform;
        if (
          !['email', 'qq', 'wechat', 'wecom', 'lark', 'slack', 'telegram'].includes(platform)
        ) {
          return problemResponse(400, 'validation_error', `Unsupported platform '${platform}'`);
        }

        let body: Record<string, unknown>;
        try {
          body = (await req.json()) as Record<string, unknown>;
        } catch {
          return problemResponse(400, 'validation_error', 'Malformed JSON body');
        }
        const conversationId = String(body.conversation_id ?? '');
        const externalChannelId = String(body.external_channel_id ?? '').trim();
        const credentials = (body.credentials ?? {}) as Record<string, string>;
        const syncMode = String(body.sync_mode ?? 'bidirectional') as ConnectorSyncMode;
        const enabled = body.enabled !== false;

        if (!['bidirectional', 'inbound_only', 'outbound_only'].includes(syncMode)) {
          return problemResponse(400, 'validation_error', `Invalid sync_mode '${syncMode}'`);
        }
        if (!externalChannelId) {
          return problemResponse(400, 'validation_error', 'external_channel_id is required');
        }
        if (!conversationsByChannel.get(auth.channelId)?.has(conversationId)) {
          return problemResponse(
            404,
            'conversation_not_found',
            'conversation_id not found in current channel',
          );
        }
        const credErr = validatePlatformCredentials(platform, credentials);
        if (credErr) {
          return problemResponse(400, 'validation_error', credErr);
        }

        const channelBindings = connectorBindingsByChannel.get(auth.channelId)!;
        let existing: ConnectorBindingRecord | undefined;
        for (const b of channelBindings.values()) {
          if (
            b.platform === platform &&
            b.conversation_id === conversationId &&
            b.external_channel_id === externalChannelId
          ) {
            existing = b;
            break;
          }
        }

        const rec: ConnectorBindingRecord = {
          id: existing?.id ?? makeId('con_'),
          channel_id: auth.channelId,
          platform,
          conversation_id: conversationId,
          external_channel_id: externalChannelId,
          credentials_enc: sealSecret(JSON.stringify(credentials)),
          sync_mode: syncMode,
          enabled,
          created_at: existing?.created_at ?? nowMs(),
        };
        channelBindings.set(rec.id, rec);
        connectorBindingIndex.set(rec.id, rec);
        return jsonResponse(200, sanitizeConnectorBinding(rec));
      }

      return problemResponse(404, 'not_found', `Route not found: ${method} ${pathname}`);
    },
    websocket: {
      open(ws) {
        const connId = ws.data.connId;
        const state: WsClientState = { ws, authenticated: false };
        state.authTimer = setTimeout(() => {
          if (state.authTimer) timers.delete(state.authTimer);
          if (!state.authenticated) {
            try {
              ws.close(4001, 'auth_timeout');
            } catch {
              // ignore
            }
          }
        }, authWindowMs);
        timers.add(state.authTimer);
        wsClients.set(connId, state);
      },
      message(ws, msg) {
        const state = wsClients.get(ws.data.connId);
        if (!state) return;
        const bytes =
          typeof msg === 'string'
            ? new TextEncoder().encode(msg)
            : msg instanceof Uint8Array
              ? msg
              : new Uint8Array(msg);
        try {
          handleWsBinaryFrame(state, bytes);
        } catch (err) {
          try {
            ws.send(
              encodeJsonFrame(
                ChannelId.CTRL,
                'ctrl.error',
                {
                  code: 'internal_error',
                  message: err instanceof Error ? err.message : String(err),
                },
                { reqId: 0, frameType: FrameType.ACK, flags: FrameFlags.ERROR },
              ),
            );
          } catch {
            // ignore closed socket
          }
        }
      },
      close(ws) {
        const state = wsClients.get(ws.data.connId);
        if (!state) return;
        if (state.authTimer) {
          clearTimeout(state.authTimer);
          timers.delete(state.authTimer);
        }
        if (state.authenticated && state.channelId && state.userId) {
          const chId = state.channelId;
          const uId = state.userId;
          const dId = state.deviceId;
          for (const room of rtcRoomsByChannel.get(chId)?.values() ?? []) {
            const roomDevs = roomDevicesByRoom.get(room.room_id);
            const userDevs = roomDevs?.get(uId);
            if (!userDevs || !dId || !userDevs.has(dId)) {
              // Closing an unrelated idle WS device must not evict another active device of uId
              continue;
            }
            userDevs.delete(dId);
            if (userDevs.size === 0) {
              roomDevs!.delete(uId);
              if (room.participants.delete(uId)) {
                room.participant_devices.delete(uId);
                broadcastFrameToChannel(
                  chId,
                  ChannelId.SIGNAL,
                  'rtc.signal',
                  {
                    kind: 'sfu_leave',
                    session_ref: room.room_id,
                    room_id: room.room_id,
                    conversation_id: room.conversation_id,
                    from_user_id: uId,
                    from_device_id: dId,
                  },
                  (c) => room.participants.has(c.userId ?? ''),
                );
                if (room.participants.size === 0 && room.closed_at === null) {
                  room.closed_at = nowMs();
                  appendMessage({
                    channelId: chId,
                    conversationId: room.conversation_id,
                    senderKind: 'system',
                    senderId: 'system_rtc',
                    kind: 'call_record',
                    bodyText: `Call ended (${room.media_kind})`,
                    payloadJson: { room_id: room.room_id, media_kind: room.media_kind },
                  });
                }
              }
            } else {
              room.participant_devices.set(uId, userDevs.values().next().value!);
            }
          }
        }
        wsClients.delete(ws.data.connId);
      },
    },
  });

  const baseUrl = server.url.toString().replace(/\/+$/, '');
  const wsUrl = baseUrl.replace(/^http/, 'ws') + '/ws/v1';

  const harness: M3MockHarness = {
    url: baseUrl,
    wsUrl,
    keyPair,
    hostMode,
    outboundScmCalls,
    dispatchedWebPushes,
    mockSmtpOutbox,
    notificationLogs,
    outboundConnectorDispatches,
    auditLogs,
    nowMs,
    advanceClockMs(deltaMs: number): number {
      currentClockMs += deltaMs;
      return currentClockMs;
    },
    flushEscalations(): number {
      let sentCount = 0;
      for (const esc of pendingEscalations) {
        if (!esc.cancelled && !esc.sent && currentClockMs >= esc.due_at_ms) {
          if (dispatchPendingEscalation(esc)) sentCount++;
        }
      }
      return sentCount;
    },
    async stop(): Promise<void> {
      for (const t of timers) {
        clearTimeout(t);
      }
      timers.clear();
      for (const client of wsClients.values()) {
        try {
          client.ws.close(1001, 'harness_shutdown');
        } catch {
          // ignore
        }
      }
      wsClients.clear();
      server.stop(true);
    },
    seedChannel(seed) {
      ensureChannelMaps(seed.channelId);
      const ch: ChannelRecord = {
        id: seed.channelId,
        name: seed.name ?? `Channel ${seed.channelId}`,
        owner_user_id: seed.ownerUserId,
        turn_entitled:
          seed.turnEntitled ??
          opts.turnEntitledByChannel?.[seed.channelId] ??
          defaultTurnEntitled,
        readonly_expired:
          seed.readonlyExpired ??
          (opts.readonlyExpiredChannels?.includes(seed.channelId) ?? false),
        created_at: nowMs(),
      };
      channels.set(ch.id, ch);
      membersByChannel.get(ch.id)!.set(seed.ownerUserId, {
        channel_id: ch.id,
        user_id: seed.ownerUserId,
        email: seed.ownerEmail ?? `${seed.ownerUserId}@tinadec.local`,
        display_name: seed.ownerName ?? seed.ownerUserId,
        base_role: 'owner',
        guest_visible_conversations: new Set(),
        guest_visible_work_items: new Set(),
      });
      return ch;
    },
    seedMember(seed) {
      ensureChannelMaps(seed.channelId);
      const rec: MemberRecord = {
        channel_id: seed.channelId,
        user_id: seed.userId,
        email: seed.email ?? `${seed.userId}@tinadec.local`,
        display_name: seed.displayName ?? seed.userId,
        base_role: seed.baseRole,
        guest_visible_conversations: new Set(seed.guestVisibleConversations ?? []),
        guest_visible_work_items: new Set(seed.guestVisibleWorkItems ?? []),
      };
      membersByChannel.get(seed.channelId)!.set(seed.userId, rec);
      return rec;
    },
    seedConversation(seed) {
      ensureChannelMaps(seed.channelId);
      const rec: ConversationRecord = {
        id: seed.conversationId ?? makeId('cnv_'),
        channel_id: seed.channelId,
        kind: seed.kind ?? 'group',
        title: seed.title,
        last_seq: 0,
        read_seq_by_user: new Map(),
        created_at: nowMs(),
      };
      conversationsByChannel.get(seed.channelId)!.set(rec.id, rec);
      return rec;
    },
    seedWorkItem(seed) {
      ensureChannelMaps(seed.channelId);
      const rec: WorkItemRecord = {
        id: seed.workItemId ?? makeId('wrk_'),
        channel_id: seed.channelId,
        title: seed.title,
        description_md: '',
        status: seed.status ?? 'todo',
        priority: 'medium',
        assignee_kind: null,
        assignee_id: null,
        progress_pct: 0,
        board_order: 0,
        labels: [],
        source_conversation_id: seed.sourceConversationId ?? null,
        source_message_ids: [],
        created_by: seed.createdBy,
        created_at: nowMs(),
        updated_at: nowMs(),
      };
      workItemsByChannel.get(seed.channelId)!.set(rec.id, rec);
      return rec;
    },
    seedApproval(seed) {
      ensureChannelMaps(seed.channelId);
      const rec: ApprovalRecord = {
        id: makeId('apr_'),
        channel_id: seed.channelId,
        execution_id: seed.executionId ?? makeId('exc_'),
        conversation_id: seed.conversationId,
        work_item_id: seed.workItemId ?? null,
        core_permission_req_id: makeId('cpr_'),
        tool_name: seed.toolName,
        params_summary: { command: 'rm -rf /tmp/demo' },
        risk_level: seed.riskLevel,
        eligible_approver_ids: seed.eligibleApproverIds,
        status: 'pending',
        decided_at: null,
        created_at: nowMs(),
      };
      approvalsByChannel.get(seed.channelId)!.set(rec.id, rec);

      for (const approverId of seed.eligibleApproverIds) {
        triggerThreeTierNotification({
          channelId: seed.channelId,
          conversationId: seed.conversationId,
          targetUserId: approverId,
          kind: 'approval_requested',
          approvalId: rec.id,
          workItemId: rec.work_item_id ?? undefined,
          bodyPreview: `Approval requested for tool '${rec.tool_name}' (risk=${rec.risk_level})`,
        });
      }

      return rec;
    },
    bindConnectorUser(seed) {
      connectorUserLinks.set(
        `${seed.channelId}:${seed.platform}:${seed.externalUserId}`,
        seed.userId,
      );
    },
    mintToken(tOpts) {
      const nowSec = Math.floor(nowMs() / 1000);
      return signJwtEdDsa(
        {
          sub: tOpts.userId,
          aud: tOpts.channelId,
          role: tOpts.baseRole ?? 'member',
          iat: nowSec,
          exp: nowSec + (tOpts.expSec ?? 3600),
        },
        keyPair.privateKeyPem,
        keyPair.kid,
      );
    },
    mintExternalConnectorToken(tOpts) {
      const nowSec = Math.floor(nowMs() / 1000);
      return signJwtEdDsa(
        {
          sub: `ext_${tOpts.platform}_${tOpts.externalUserId}`,
          aud: tOpts.channelId,
          actor_kind: 'connector_external',
          platform: tOpts.platform,
          display_name: tOpts.displayName,
          bound_conversation_id: tOpts.conversationId,
          iat: nowSec,
          exp: nowSec + 3600,
        },
        keyPair.privateKeyPem,
        keyPair.kid,
      );
    },
    mintReplyToAddress(rOpts) {
      return buildReplyToAddress({
        channel_id: rOpts.channelId,
        conversation_id: rOpts.conversationId,
        thread_root_id: rOpts.threadRootId,
        work_item_id: rOpts.workItemId,
        approval_id: rOpts.approvalId,
        user_id: rOpts.userId,
        exp: rOpts.expMs ?? nowMs() + 7 * 86_400_000,
      });
    },
    setTurnEntitled(channelId, entitled) {
      const ch = channels.get(channelId);
      if (ch) ch.turn_entitled = entitled;
    },
    setChannelReadonlyExpired(channelId, expired) {
      const ch = channels.get(channelId);
      if (ch) ch.readonly_expired = expired;
    },
    inspectEncryptedSecrets(channelId) {
      const scm_connections = Array.from(scmConnectionsByChannel.get(channelId)?.values() ?? []).map(
        (c) => ({ id: c.id, channel_id: c.channel_id, access_token_enc: c.access_token_enc }),
      );
      const connector_bindings = Array.from(
        connectorBindingsByChannel.get(channelId)?.values() ?? [],
      ).map((b) => ({ id: b.id, channel_id: b.channel_id, credentials_enc: b.credentials_enc }));
      const emailCfg = emailSettingsByChannel.get(channelId);
      const email_settings = emailCfg
        ? [
            {
              channel_id: emailCfg.channel_id,
              smtp_password_enc: emailCfg.smtp_password_enc,
              imap_password_enc: emailCfg.imap_password_enc,
              inbound_webhook_secret_enc: emailCfg.inbound_webhook_secret_enc,
            },
          ]
        : [];
      return { scm_connections, connector_bindings, email_settings };
    },
    openSecretForTest(sealed) {
      return openSecret(sealed);
    },
    getMessages(channelId, conversationId) {
      return [...(messagesByConv.get(`${channelId}:${conversationId}`) ?? [])];
    },
    getWorkItems(channelId) {
      return Array.from(workItemsByChannel.get(channelId)?.values() ?? []);
    },
    getScmWorkLinks(channelId) {
      return Array.from(scmWorkLinksByChannel.get(channelId)?.values() ?? []);
    },
    getApproval(channelId, approvalId) {
      return approvalsByChannel.get(channelId)?.get(approvalId);
    },
    getRtcRoom(channelId, roomId) {
      return rtcRoomsByChannel.get(channelId)?.get(roomId);
    },
    injectImapReply(seed) {
      imapQueue.push(seed);
    },
    pollImapInbox() {
      const results: Array<{
        accepted: boolean;
        status: number;
        code?: string;
        message_id?: string;
      }> = [];
      while (imapQueue.length > 0) {
        const item = imapQueue.shift()!;
        const verified = parseAndVerifyReplyToAddress(item.to);
        if (!verified.valid || !verified.payload) {
          results.push({ accepted: false, status: 403, code: 'invalid_reply_token' });
          continue;
        }
        const targetChannelId = verified.payload.channel_id;
        if (targetChannelId !== item.channel_id) {
          results.push({ accepted: false, status: 403, code: 'channel_mismatch' });
          continue;
        }
        const emailCfg = emailSettingsByChannel.get(targetChannelId);
        if (!emailCfg || emailCfg.inbound_mode !== 'imap') {
          results.push({ accepted: false, status: 409, code: 'imap_disabled' });
          continue;
        }
        const res = processInboundEmailReply({
          from: item.from,
          to: item.to,
          subject: item.subject,
          messageId: item.message_id,
          inReplyTo: item.in_reply_to,
          text: item.text,
        });
        results.push({
          accepted: res.status === 200,
          status: res.status,
          code: typeof res.body.code === 'string' ? res.body.code : undefined,
          message_id: typeof res.body.message_id === 'string' ? res.body.message_id : undefined,
        });
      }
      return results;
    },
    injectConnectorSocketEvent(ev) {
      const binding = connectorBindingIndex.get(ev.bindingId);
      if (!binding || binding.platform !== ev.platform) {
        return { status: 404, body: { code: 'connector_not_found' } };
      }
      if (!binding.enabled) {
        return { status: 409, body: { code: 'connector_disabled' } };
      }
      if (binding.sync_mode === 'outbound_only') {
        return { status: 403, body: { code: 'connector_inbound_disabled' } };
      }
      const res = ingestConnectorMessage({
        binding,
        externalMsgId: ev.externalMsgId,
        externalUserId: ev.externalUserId,
        externalUserName: ev.externalUserName,
        text: ev.text,
        rawPayload: ev.rawPayload,
      });
      return {
        status: 200,
        body: { ok: true, deduplicated: res.deduplicated, message_id: res.message?.id },
      };
    },
  };

  ctx.onCleanup(() => harness.stop());
  return harness;
}
