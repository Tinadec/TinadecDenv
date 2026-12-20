import type {
  AgentDispatchList,
  AgentProfilesListResponse,
  AuthResponse,
  ChannelDto,
  ChatStyle,
  ConversationDto,
  ConversationKind,
  ConversationVisibility,
  EffectivePolicy,
  MessageDto,
  ThreadResponse,
  UserDto,
} from '@denv/ui-core/generated/contracts.gen'
import { activeChannelEntry, getActiveBaseUrl, normalizeServerBaseUrl } from './channelRegistry'
import { deviceId, session } from './client'

export type RegistrationPolicy = 'open' | 'invite_only' | 'approval_required'
export type CompanionPolicy = 'all' | 'allowlist' | 'none'

export interface SetupStatusDto {
  initialized: boolean
  host_mode?: string
  channel_id?: string
  channel_name?: string
  workspace_name?: string
  description?: string
  member_count?: number
  require_approval?: boolean
  space_id?: string
  server_url?: string
  registration_policy?: RegistrationPolicy
  instance_pubkey_hex?: string
  policy?: EffectivePolicy
  official_url?: string
  official_auth_required?: boolean
  allow_local_auth?: boolean
  official_auth_mode?: string
  auth_methods?: string[]
  github_auth_enabled?: boolean
  avatar_locked?: boolean
}

export interface ChannelPreviewDto {
  host_mode?: string
  initialized: boolean
  channel_id?: string
  channel_name?: string
  description?: string
  member_count?: number
  registration_policy?: RegistrationPolicy
  require_approval?: boolean
  space_id?: string
  server_url?: string
}

export interface SetupInitRequest {
  workspace_name: string
  description?: string
  admin_handle: string
  admin_email: string
  admin_password: string
  admin_display_name?: string
  registration_policy?: RegistrationPolicy
  device_id?: string
  device_name?: string
  client_kind?: 'pwa_wasm' | 'desktop_aot'
}

export interface SetupInitResponse {
  access_token: string
  refresh_token: string
  expires_in?: number
  user: UserDto
  channel: ChannelDto
  space?: SpaceDto
  policy?: EffectivePolicy
}

export interface AuthMeResponse {
  user: UserDto
  channel_id: string
  base_role: string
  role_tag_ids?: string[]
  status?: string
  channel?: ChannelDto
  is_ops_admin?: boolean
  avatar_locked?: boolean
}

export interface RegisterRequestPayload {
  handle: string
  email: string
  password: string
  display_name: string
  invite_code?: string
  device_id?: string
  device_name?: string
  client_kind?: 'pwa_wasm' | 'desktop_aot'
}

export interface RegisterResponse {
  access_token?: string
  refresh_token?: string
  expires_in?: number
  user?: UserDto
  pending_approval?: boolean
  admission?: { id: string; status: string }
}

export interface DirectoryMemberDto {
  user_id: string
  channel_id: string
  handle: string
  email?: string
  display_name: string
  avatar_url?: string
  status_text?: string
  base_role: string
  role_tag_ids?: string[]
  status: string
  online: boolean
  starred: boolean
  friend_group?: string
  note?: string
  is_friend?: boolean
  dm_conversation_id?: string
  joined_at?: number
}

export interface DirectoryMembersResponse {
  items: DirectoryMemberDto[]
  groups: string[]
}

export interface InviteRedemptionDto {
  id: string
  invite_id: string
  user_id: string
  handle?: string
  display_name?: string
  status: string
  created_at: number
}

export interface SocialInviteDto {
  id: string
  channel_id: string
  space_id?: string
  space_name?: string
  token: string
  code: string
  invite_url: string
  default_role: string
  max_uses?: number | null
  uses_count: number
  expires_at?: number | null
  require_approval: boolean
  status: 'active' | 'expired' | 'revoked' | 'exhausted'
  revoked_at?: number | null
  label?: string
  created_by?: string
  created_by_name?: string
  created_at: number
  redemptions?: InviteRedemptionDto[]
}

export interface InvitePreviewDto {
  valid: boolean
  reason?: string
  host_mode?: string
  invite_id?: string
  code?: string
  token?: string
  channel_id?: string
  space_id?: string
  space_name?: string
  channel_name?: string
  description?: string
  member_count?: number
  inviter_name?: string
  inviter_handle?: string
  default_role?: string
  require_approval?: boolean
  expires_at?: number | null
  max_uses?: number | null
  uses_count?: number
  registration_policy?: RegistrationPolicy
  server_url?: string
}

export interface RedeemInviteRequest {
  code_or_token: string
  handle?: string
  email?: string
  password?: string
  display_name?: string
  note?: string
  device_id?: string
  device_name?: string
  client_kind?: 'pwa_wasm' | 'desktop_aot'
}

export interface RedeemInviteResponse {
  status: 'joined' | 'pending_approval'
  pending_approval: boolean
  access_token?: string
  refresh_token?: string
  expires_in?: number
  user?: UserDto
  channel?: ChannelDto
  space_id?: string
  admission?: { id: string; status: string }
}

export interface SpaceDto {
  id: string
  channel_id: string
  name: string
  description?: string
  icon?: string
  archived?: boolean
  created_at?: number
  updated_at?: number
}

export interface ConversationMemberDetailDto {
  kind?: 'user' | 'agent' | 'companion'
  member_kind?: 'user' | 'agent' | 'companion'
  id?: string
  member_id?: string
  user_id?: string
  companion_id?: string
  handle?: string
  display_name: string
  avatar_url?: string
  role?: string
  online?: boolean
}

export type ConversationNotificationPref = 'all' | 'mentions' | 'muted'

export interface ConversationDetailDto extends ConversationDto {
  space_id?: string
  topic?: string
  description?: string
  allowed_companion_ids?: string[]
  companion_policy?: CompanionPolicy
  notification_pref?: ConversationNotificationPref
  archived?: boolean
  members?: ConversationMemberDetailDto[]
}

export interface RequestTargetOpts {
  baseUrl?: string
  token?: string | null
  channelId?: string
  signal?: AbortSignal
}

export class ApiRequestError extends Error {
  readonly status: number
  readonly code: string
  readonly isNetworkError: boolean

  constructor(message: string, status: number, code = 'request_failed', isNetworkError = false) {
    super(message)
    this.name = 'ApiRequestError'
    this.status = status
    this.code = code
    this.isNetworkError = isNetworkError
  }
}

const DEVICE_NAME = 'TinadecDenv Web'

function resolveApiUrl(path: string, baseUrl?: string): string {
  const base = baseUrl !== undefined ? normalizeServerBaseUrl(baseUrl) : getActiveBaseUrl()
  if (!base) return path
  return `${base.replace(/\/+$/, '')}${path}`
}

function isDifferentServerOrigin(explicitBaseUrl: string | undefined): boolean {
  if (explicitBaseUrl === undefined) return false
  const target = normalizeServerBaseUrl(explicitBaseUrl)
  const active = getActiveBaseUrl()
  if (target === active) return false
  if (typeof window !== 'undefined' && window.location?.origin) {
    const origin = normalizeServerBaseUrl(window.location.origin)
    const resolvedTarget = target || origin
    const resolvedActive = active || origin
    return resolvedTarget !== resolvedActive
  }
  return true
}

async function requestJson<T>(
  path: string,
  options: {
    method?: string
    body?: unknown
    auth?: boolean
    token?: string | null
    baseUrl?: string
    channelId?: string
    signal?: AbortSignal
  } = {},
): Promise<T> {
  const method = options.method ?? 'GET'
  const headers: Record<string, string> = { Accept: 'application/json' }
  const useAuth = options.auth !== false
  // Cross-origin credential guard (IA-2): NEVER implicitly attach active server's
  // session.accessToken to a request targeting a different server origin.
  const crossOriginImplicit = options.token === undefined && isDifferentServerOrigin(options.baseUrl)
  const bearer =
    options.token !== undefined
      ? options.token
      : useAuth && !crossOriginImplicit
        ? session.accessToken
        : null
  if (bearer) {
    headers.Authorization = `Bearer ${bearer}`
  }
  const activeEntry = activeChannelEntry.value
  const resolvedCid =
    options.channelId ??
    (!crossOriginImplicit && activeEntry?.hostMode === 'official' && activeEntry.channelId
      ? activeEntry.channelId
      : '')
  if (resolvedCid && !path.startsWith('/api/v1/channels/chn_')) {
    headers['X-Channel-Id'] = resolvedCid
  }
  if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
  }

  const url = resolveApiUrl(path, options.baseUrl)
  let response: Response
  try {
    response = await fetch(url, {
      method,
      headers,
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
      signal: options.signal,
    })
  } catch (err: unknown) {
    const msg = err instanceof Error ? err.message : 'Network error'
    throw new ApiRequestError(msg, 0, 'network_error', true)
  }

  const rawText = await response.text()
  const contentType = (response.headers?.get('content-type') ?? '').toLowerCase()
  const hasJsonContentType = contentType.includes('json')
  let parsed: unknown = null
  let jsonParseFailed = false
  if (rawText.trim() !== '') {
    try {
      parsed = JSON.parse(rawText)
    } catch {
      parsed = null
      jsonParseFailed = true
    }
  }

  if (!response.ok) {
    const prob = parsed as { message?: string; detail?: string; error?: string; code?: string; title?: string } | null
    const message =
      prob?.message || prob?.detail || prob?.error || prob?.title || `${method} ${path} failed (${response.status})`
    const code = prob?.code ?? `http_${response.status}`
    throw new ApiRequestError(message, response.status, code, false)
  }

  if (response.status === 204) {
    return undefined as T
  }

  // B1 strict JSON contract: 200 HTML, empty body, non-JSON Content-Type, or invalid JSON
  // MUST throw `invalid_json_response` — NEVER silently return `null`!
  if (!hasJsonContentType || rawText.trim() === '' || jsonParseFailed || parsed === null) {
    throw new ApiRequestError(
      `Expected JSON response from ${method} ${path} (content-type: ${contentType || 'none'})`,
      response.status,
      'invalid_json_response',
      false,
    )
  }

  return parsed as T
}

// ---- Setup, Channel Preview & Auth ----

export function getSetupStatus(opts: { baseUrl?: string; signal?: AbortSignal } = {}): Promise<SetupStatusDto> {
  return requestJson<SetupStatusDto>('/api/v1/setup/status', {
    auth: false,
    baseUrl: opts.baseUrl ?? '',
    signal: opts.signal,
  })
}

export function getChannelPreview(baseUrl?: string, signal?: AbortSignal): Promise<ChannelPreviewDto> {
  return requestJson<ChannelPreviewDto>('/api/v1/channel/preview', {
    auth: false,
    baseUrl: baseUrl ?? '',
    signal,
  })
}

export function postSetupInit(payload: SetupInitRequest, baseUrl?: string): Promise<SetupInitResponse> {
  return requestJson<SetupInitResponse>('/api/v1/setup/init', {
    method: 'POST',
    auth: false,
    baseUrl: baseUrl ?? '',
    body: {
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'pwa_wasm',
      ...payload,
    },
  })
}

export interface OfficialHandoffCreateRequest {
  intent: 'setup_bind' | 'channel_login'
  return_to: string
  channel_id?: string
  instance_pubkey_hex?: string
  invite_code?: string
}

export interface OfficialHandoffCreateResponse {
  code: string
  intent: 'setup_bind' | 'channel_login'
  expires_at: number
  return_url: string
}

export function postOfficialHandoffCreate(
  payload: OfficialHandoffCreateRequest,
  baseUrl?: string,
): Promise<OfficialHandoffCreateResponse> {
  return requestJson<OfficialHandoffCreateResponse>('/api/v1/official/handoff/create', {
    method: 'POST',
    baseUrl: baseUrl ?? '',
    body: payload,
  })
}

export interface SetupOfficialBindRequest {
  code: string
  workspace_name: string
  description?: string
  registration_policy?: RegistrationPolicy
}

export function postSetupOfficialBind(
  payload: SetupOfficialBindRequest,
  baseUrl?: string,
): Promise<SetupInitResponse> {
  return requestJson<SetupInitResponse>('/api/v1/setup/official-bind', {
    method: 'POST',
    auth: false,
    baseUrl: baseUrl ?? '',
    body: {
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'pwa_wasm',
      ...payload,
    },
  })
}

export interface OfficialAuthExchangeRequest {
  code: string
  invite_code?: string
  note?: string
}

export interface OfficialAuthExchangeResponse {
  status?: 'pending_approval'
  access_token?: string
  refresh_token?: string
  expires_in?: number
  user?: UserDto
  channel?: ChannelDto
  space_id?: string
  official_url?: string
  admission?: { id: string; status: string }
}

export function postAuthOfficialExchange(
  payload: OfficialAuthExchangeRequest,
  baseUrl?: string,
): Promise<OfficialAuthExchangeResponse> {
  return requestJson<OfficialAuthExchangeResponse>('/api/v1/auth/official/exchange', {
    method: 'POST',
    auth: false,
    baseUrl: baseUrl ?? '',
    body: {
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'pwa_wasm',
      ...payload,
    },
  })
}

export function postOfficialWebHandoffExchange(
  code: string,
  baseUrl?: string,
): Promise<OfficialAuthExchangeResponse> {
  return requestJson<OfficialAuthExchangeResponse>('/api/v1/official/handoff/exchange', {
    method: 'POST',
    auth: false,
    baseUrl: baseUrl ?? '',
    body: {
      code,
      intent: 'web_login',
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'pwa_wasm',
    },
  })
}

export interface PatchProfileRequest {
  display_name?: string
  avatar_url?: string
  status_text?: string
}

export interface PatchProfileResponse {
  user: UserDto & { status_text?: string }
}

export function getAuthMe(token?: string | null, baseUrl?: string): Promise<AuthMeResponse> {
  return requestJson<AuthMeResponse>('/api/v1/auth/me', { token, baseUrl })
}

export function patchAuthMeProfile(
  payload: PatchProfileRequest,
  opts: RequestTargetOpts = {},
): Promise<PatchProfileResponse> {
  return requestJson<PatchProfileResponse>('/api/v1/auth/me/profile', {
    method: 'PATCH',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function postAuthLogin(identifier: string, password: string, baseUrl?: string): Promise<AuthResponse> {
  return requestJson<AuthResponse>('/api/v1/auth/login', {
    method: 'POST',
    auth: false,
    baseUrl,
    body: {
      identifier,
      password,
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'pwa_wasm',
    },
  })
}

export function postAuthRegister(payload: RegisterRequestPayload, baseUrl?: string): Promise<RegisterResponse> {
  return requestJson<RegisterResponse>('/api/v1/auth/register', {
    method: 'POST',
    auth: false,
    baseUrl,
    body: {
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'pwa_wasm',
      ...payload,
    },
  })
}

export function postAuthRefresh(refreshToken: string, baseUrl?: string): Promise<AuthResponse> {
  return requestJson<AuthResponse>('/api/v1/auth/refresh', {
    method: 'POST',
    auth: false,
    baseUrl,
    body: {
      refresh_token: refreshToken,
      device_id: deviceId(),
    },
  })
}

export function postAuthLogout(refreshToken?: string | null, baseUrl?: string, token?: string | null): Promise<unknown> {
  return requestJson('/api/v1/auth/logout', {
    method: 'POST',
    baseUrl,
    token,
    body: {
      ...(refreshToken ? { refresh_token: refreshToken } : {}),
    },
  })
}

// ---- Official Cloud Channel Creation ----

export function createOfficialChannel(
  payload: { name: string; description?: string; default_chat_style?: ChatStyle },
  opts: RequestTargetOpts = {},
): Promise<{ channel: ChannelDto; policy?: EffectivePolicy }> {
  return requestJson('/api/v1/channels', {
    method: 'POST',
    baseUrl: opts.baseUrl,
    token: opts.token,
    body: payload,
  })
}

// ---- Directory & DMs ----

export function listDirectoryMembers(
  params: {
    q?: string
    starred?: boolean
    group?: string
  } = {},
  opts: RequestTargetOpts = {},
): Promise<DirectoryMembersResponse> {
  const qs = new URLSearchParams()
  if (params.q?.trim()) qs.set('q', params.q.trim())
  if (params.starred) qs.set('starred', 'true')
  if (params.group?.trim()) qs.set('group', params.group.trim())
  const suffix = qs.toString() ? `?${qs.toString()}` : ''
  return requestJson<DirectoryMembersResponse>(`/api/v1/directory/members${suffix}`, {
    baseUrl: opts.baseUrl,
    token: opts.token,
    channelId: opts.channelId,
    signal: opts.signal,
  })
}

export function updateDirectoryMemberPrefs(
  userId: string,
  patch: { starred?: boolean; friend_group?: string; note?: string },
  opts: RequestTargetOpts = {},
): Promise<DirectoryMemberDto> {
  return requestJson<DirectoryMemberDto>(
    `/api/v1/directory/members/${encodeURIComponent(userId)}/prefs`,
    { method: 'PUT', body: patch, baseUrl: opts.baseUrl, token: opts.token },
  )
}

export function createDirectDm(
  payload: {
    kind?: 'direct' | 'small_group'
    member_user_ids: string[]
    target_user_id?: string
  },
  opts: RequestTargetOpts = {},
): Promise<ConversationDetailDto> {
  return requestJson<ConversationDetailDto>('/api/v1/dms', {
    method: 'POST',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

// ---- Invites ----

export function createInvite(
  payload: {
    space_id?: string
    expires_in_hours?: number
    max_uses?: number
    default_role?: 'member' | 'guest' | 'admin'
    require_approval?: boolean
    label?: string
  },
  opts: RequestTargetOpts = {},
): Promise<SocialInviteDto> {
  return requestJson<SocialInviteDto>('/api/v1/invites', {
    method: 'POST',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function listInvites(spaceId?: string, opts: RequestTargetOpts = {}): Promise<{ items: SocialInviteDto[] }> {
  const q = spaceId && spaceId !== 'home' ? `?space_id=${encodeURIComponent(spaceId)}` : ''
  return requestJson<{ items: SocialInviteDto[] }>(`/api/v1/invites${q}`, {
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function revokeInvite(inviteId: string, opts: RequestTargetOpts = {}): Promise<{ revoked: boolean; id: string }> {
  return requestJson(`/api/v1/invites/${encodeURIComponent(inviteId)}`, {
    method: 'DELETE',
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function previewInvite(codeOrToken: string, baseUrl?: string): Promise<InvitePreviewDto> {
  return requestJson<InvitePreviewDto>(
    `/api/v1/invites/preview/${encodeURIComponent(codeOrToken.trim())}`,
    { auth: false, baseUrl },
  )
}

export function redeemInvite(
  payload: RedeemInviteRequest,
  opts: RequestTargetOpts = {},
): Promise<RedeemInviteResponse> {
  const isNewAccountRegistration = Boolean(payload.handle || payload.email || payload.password)
  const crossOriginImplicit = opts.token === undefined && isDifferentServerOrigin(opts.baseUrl)
  const token =
    opts.token !== undefined
      ? opts.token
      : isNewAccountRegistration || crossOriginImplicit
        ? null
        : session.accessToken
  return requestJson<RedeemInviteResponse>('/api/v1/invites/redeem', {
    method: 'POST',
    auth: Boolean(token),
    token,
    baseUrl: opts.baseUrl,
    body: {
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'pwa_wasm',
      ...payload,
    },
  })
}

// ---- Spaces, Channels, Conversations & Messages ----

export function getPrimaryChannel(opts: RequestTargetOpts = {}): Promise<{ channel: ChannelDto; policy?: EffectivePolicy }> {
  return requestJson<{ channel: ChannelDto; policy?: EffectivePolicy }>('/api/v1/channel', {
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function listSpaces(opts: RequestTargetOpts = {}): Promise<{ items: SpaceDto[] }> {
  return requestJson<{ items: SpaceDto[] }>('/api/v1/spaces', {
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function createSpace(
  payload: {
    name: string
    description?: string
    icon?: string
  },
  opts: RequestTargetOpts = {},
): Promise<SpaceDto> {
  return requestJson<SpaceDto>('/api/v1/spaces', {
    method: 'POST',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function listConversations(opts: RequestTargetOpts = {}): Promise<{ items: ConversationDetailDto[] }> {
  return requestJson<{ items: ConversationDetailDto[] }>('/api/v1/conversations', {
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function createConversation(
  payload: {
    kind: ConversationKind
    title: string
    visibility?: ConversationVisibility
    space_id?: string
    topic?: string
    description?: string
    member_user_ids?: string[]
    member_refs?: { kind: 'agent'; id: string }[]
    companion_ids?: string[]
    allowed_companion_ids?: string[]
    companion_policy?: CompanionPolicy
  },
  opts: RequestTargetOpts = {},
): Promise<ConversationDetailDto> {
  return requestJson<ConversationDetailDto>('/api/v1/conversations', {
    method: 'POST',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

function isGlobalDmConversationId(conversationId: string): boolean {
  return conversationId.startsWith('dmc_')
}

interface RawDmMessageDto {
  id: string
  dm_id?: string
  conversation_id?: string
  seq: number
  sender_id: string
  client_msg_id?: string
  kind?: string
  body_text?: string
  body_json?: Record<string, unknown>
  payload_json?: Record<string, unknown>
  created_at: number
  edited_at?: number | null
  recalled_at?: number | null
}

function extractDmBodyText(raw: RawDmMessageDto): string {
  if (typeof raw.body_text === 'string' && raw.body_text.length > 0) return raw.body_text
  const bj = raw.body_json ?? raw.payload_json
  if (bj && typeof bj === 'object') {
    if (typeof bj.text === 'string') return bj.text
    if (typeof bj.body === 'string') return bj.body
  }
  return ''
}

function normalizeDmMessageToMessageDto(raw: RawDmMessageDto, dmId: string): MessageDto {
  const payload = raw.body_json ?? raw.payload_json ?? {}
  return {
    id: raw.id,
    channel_id: '',
    conversation_id: raw.dm_id || raw.conversation_id || dmId,
    seq: raw.seq,
    sender_kind: 'user',
    sender_id: raw.sender_id,
    client_msg_id: raw.client_msg_id || raw.id,
    kind: (raw.kind as MessageDto['kind']) || 'text',
    body_text: extractDmBodyText(raw),
    payload_json: payload,
    created_at: raw.created_at,
    edited_at: raw.edited_at ?? null,
    recalled_at: raw.recalled_at ?? null,
  }
}

export async function getConversationDetail(
  conversationId: string,
  opts: RequestTargetOpts = {},
): Promise<ConversationDetailDto> {
  if (isGlobalDmConversationId(conversationId)) {
    const dmsRes = await requestJson<{ items?: Array<Record<string, unknown>> }>('/api/v1/dms', {
      baseUrl: opts.baseUrl,
      token: opts.token,
    }).catch(() => ({ items: [] }))
    const found = (dmsRes.items ?? []).find((d) => String(d.id || '') === conversationId)
    const rawMembers = Array.isArray(found?.members) ? (found.members as Array<Record<string, unknown>>) : []
    const members: ConversationMemberDetailDto[] = rawMembers.map((m) => ({
      conversation_id: conversationId,
      member_kind: 'user',
      member_id: String(m.user_id || m.member_id || ''),
      role: 'member',
      handle: typeof m.handle === 'string' ? m.handle : '',
      display_name:
        typeof m.display_name === 'string' && m.display_name
          ? m.display_name
          : String(m.handle || m.user_id || ''),
      avatar_url: typeof m.avatar_url === 'string' ? m.avatar_url : '',
      online: Boolean(m.online),
      joined_at: Number(m.joined_at || 0),
    }))
    return {
      id: conversationId,
      channel_id: '',
      kind: 'member_dm',
      title: typeof found?.title === 'string' && found.title ? found.title : 'Direct Message',
      visibility: 'private',
      last_seq: Number(found?.last_seq || 0),
      read_seq: 0,
      mention_unread: 0,
      pinned: false,
      muted: false,
      created_at: Number(found?.created_at || 0),
      updated_at: Number(found?.updated_at || 0),
      members,
    }
  }
  return requestJson<ConversationDetailDto>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}`,
    { baseUrl: opts.baseUrl, token: opts.token },
  )
}

export function patchConversation(
  conversationId: string,
  patch: {
    title?: string
    topic?: string
    description?: string
    avatar_url?: string
    visibility?: ConversationVisibility
    space_id?: string
    allowed_companion_ids?: string[]
    companion_policy?: CompanionPolicy
  },
  opts: RequestTargetOpts = {},
): Promise<ConversationDetailDto> {
  return requestJson<ConversationDetailDto>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}`,
    { method: 'PATCH', body: patch, baseUrl: opts.baseUrl, token: opts.token },
  )
}

export async function listConversationMembers(
  conversationId: string,
  opts: RequestTargetOpts = {},
): Promise<{ items: ConversationMemberDetailDto[] }> {
  if (isGlobalDmConversationId(conversationId)) {
    const detail = await getConversationDetail(conversationId, opts)
    return { items: detail.members ?? [] }
  }
  return requestJson<{ items: ConversationMemberDetailDto[] }>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/members`,
    { baseUrl: opts.baseUrl, token: opts.token },
  )
}

export function addConversationMembers(
  conversationId: string,
  payload: {
    user_ids?: string[]
    companion_ids?: string[]
    emit_notice?: boolean
    notice_text?: string
    members?: Array<{ kind: 'user' | 'agent' | 'companion'; id: string; role?: string }>
  },
  opts: RequestTargetOpts = {},
): Promise<{
  conversation_id: string
  added: number
  members: ConversationMemberDetailDto[]
  notice_message?: MessageDto
}> {
  return requestJson(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/members`,
    { method: 'POST', body: payload, baseUrl: opts.baseUrl, token: opts.token },
  )
}

export function removeConversationMember(
  conversationId: string,
  memberId: string,
  opts: RequestTargetOpts = {},
): Promise<{ removed: boolean; conversation_id: string; member_id: string }> {
  return requestJson(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/members/${encodeURIComponent(memberId)}`,
    { method: 'DELETE', baseUrl: opts.baseUrl, token: opts.token },
  )
}

export interface ConversationMessagesPageDto {
  items: MessageDto[]
  has_more?: boolean
  has_more_before?: boolean
  has_more_after?: boolean
  target_seq?: number
  target_status?: 'found' | 'recalled' | 'not_found'
}

export async function listConversationMessages(
  conversationId: string,
  params: { after_seq?: number; before_seq?: number; around_seq?: number; limit?: number } = {},
  opts: RequestTargetOpts = {},
): Promise<ConversationMessagesPageDto> {
  const qs = new URLSearchParams()
  if (params.around_seq !== undefined && params.around_seq > 0 && !isGlobalDmConversationId(conversationId)) {
    // Mutually exclusive with after_seq / before_seq per Pillar 1.1 contract
    qs.set('around_seq', String(params.around_seq))
  } else {
    if (params.after_seq !== undefined) qs.set('after_seq', String(params.after_seq))
    if (params.before_seq !== undefined) qs.set('before_seq', String(params.before_seq))
  }
  if (params.limit !== undefined) qs.set('limit', String(params.limit))
  const suffix = qs.toString() ? `?${qs.toString()}` : ''
  if (isGlobalDmConversationId(conversationId)) {
    const raw = await requestJson<{ items?: RawDmMessageDto[]; has_more?: boolean }>(
      `/api/v1/dms/${encodeURIComponent(conversationId)}/messages${suffix}`,
      { baseUrl: opts.baseUrl, token: opts.token, signal: opts.signal },
    )
    return {
      items: (raw.items ?? []).map((m) => normalizeDmMessageToMessageDto(m, conversationId)),
      has_more: Boolean(raw.has_more),
      has_more_before: Boolean(raw.has_more),
    }
  }
  return requestJson<ConversationMessagesPageDto>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/messages${suffix}`,
    { baseUrl: opts.baseUrl, token: opts.token, signal: opts.signal },
  )
}

export function listWorkerAgents(): Promise<AgentProfilesListResponse> {
  return requestJson('/api/v1/agents')
}

export function messageDispatches(messageId: string, signal: AbortSignal, retryId?: string): Promise<AgentDispatchList> {
  const url = `/api/v1/messages/${encodeURIComponent(messageId)}/dispatches`
  if (retryId) return requestJson(`${url}/${encodeURIComponent(retryId)}/retry`, { method: 'POST', signal })
  return requestJson(url, { signal })
}

export async function postConversationMessage(
  conversationId: string,
  payload: {
    client_msg_id?: string
    kind?: string
    body_text: string
    thread_root_id?: string
    reply_to_id?: string
    payload_json?: Record<string, unknown>
  },
  opts: RequestTargetOpts = {},
): Promise<MessageDto> {
  if (isGlobalDmConversationId(conversationId)) {
    const raw = await requestJson<RawDmMessageDto>(
      `/api/v1/dms/${encodeURIComponent(conversationId)}/messages`,
      {
        method: 'POST',
        body: {
          client_msg_id: payload.client_msg_id,
          kind: payload.kind || 'text',
          body_text: payload.body_text,
          body_json: { ...(payload.payload_json ?? {}), text: payload.body_text },
        },
        baseUrl: opts.baseUrl,
        token: opts.token,
      },
    )
    return normalizeDmMessageToMessageDto(raw, conversationId)
  }
  return requestJson<MessageDto>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/messages`,
    { method: 'POST', body: payload, baseUrl: opts.baseUrl, token: opts.token },
  )
}

export async function postConversationReadAck(
  conversationId: string,
  readSeq: number,
  opts: RequestTargetOpts = {},
): Promise<{ conversation_id: string; read_seq: number }> {
  if (isGlobalDmConversationId(conversationId)) {
    await requestJson(
      `/api/v1/dms/${encodeURIComponent(conversationId)}/read-ack`,
      {
        method: 'POST',
        body: { read_seq: readSeq },
        baseUrl: opts.baseUrl,
        token: opts.token,
      },
    )
    return { conversation_id: conversationId, read_seq: readSeq }
  }
  return requestJson(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/read-ack`,
    {
      method: 'POST',
      body: { read_seq: readSeq, source_device_id: deviceId() },
      baseUrl: opts.baseUrl,
      token: opts.token,
    },
  )
}

export function putConversationNotificationPref(
  conversationId: string,
  preference: ConversationNotificationPref,
  opts: RequestTargetOpts = {},
): Promise<{ conversation_id: string; preference: ConversationNotificationPref; muted: boolean }> {
  return requestJson(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/notification-pref`,
    {
      method: 'PUT',
      body: { preference },
      baseUrl: opts.baseUrl,
      token: opts.token,
    },
  )
}

// ---- Phase 2: Link Unfurl, Action Inbox & Auth Sessions ----

export interface LinkUnfurlDto {
  url: string
  canonical_url?: string
  domain?: string
  title?: string
  description?: string
  site_name?: string
  image_url?: string
  image_width?: number
  image_height?: number
  fetched_at?: number
}

export function unfurlLinkApi(
  targetUrl: string,
  opts: RequestTargetOpts = {},
): Promise<LinkUnfurlDto> {
  return requestJson<LinkUnfurlDto>(
    `/api/v1/links/unfurl?url=${encodeURIComponent(targetUrl)}`,
    { baseUrl: opts.baseUrl, token: opts.token, signal: opts.signal },
  )
}

export type ActionInboxCategory = 'mentions' | 'replies' | 'approvals' | 'tasks'

export interface ActionInboxItemDto {
  item_id: string
  source_type: 'mention' | 'reply' | 'approval' | 'diff_approval' | 'admission' | 'task'
  source_id: string
  category: ActionInboxCategory
  channel_id: string
  space_id?: string
  conversation_id?: string
  conversation_title?: string
  message_id?: string
  message_seq?: number
  work_item_id?: string
  approval_id?: string
  title: string
  preview: string
  actor_id?: string
  actor_name?: string
  read: boolean
  read_at?: number
  created_at: number
}

export interface ActionInboxResponseDto {
  items: ActionInboxItemDto[]
  unread_count: number
  counts_by_category: Record<ActionInboxCategory, number>
  next_cursor?: string
}

export function getActionInboxApi(
  params: {
    filter?: 'all' | ActionInboxCategory
    unread_only?: boolean
    cursor?: string
    limit?: number
  } = {},
  opts: RequestTargetOpts = {},
): Promise<ActionInboxResponseDto> {
  const qs = new URLSearchParams()
  if (params.filter) qs.set('filter', params.filter)
  if (params.unread_only) qs.set('unread_only', 'true')
  if (params.cursor) qs.set('cursor', params.cursor)
  if (params.limit !== undefined) qs.set('limit', String(params.limit))
  const suffix = qs.toString() ? `?${qs.toString()}` : ''
  return requestJson<ActionInboxResponseDto>(`/api/v1/inbox${suffix}`, {
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function markInboxReadApi(
  payload: {
    item_ids?: string[]
    mark_all?: boolean
    category?: ActionInboxCategory
  },
  opts: RequestTargetOpts = {},
): Promise<{ marked_count: number; unread_count: number }> {
  return requestJson('/api/v1/inbox/read', {
    method: 'POST',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export interface AuthSessionDto {
  id: string
  session_id?: string
  device_id?: string
  device_name?: string
  client_kind?: string
  session_version?: number
  ip_addr?: string
  ip_address?: string
  user_agent?: string
  created_at: number
  last_seen_at?: number
  expires_at?: number
  revoked_at?: number
  current?: boolean
  is_current?: boolean
}

export function listAuthSessions(
  opts: RequestTargetOpts = {},
): Promise<{ current_session_id?: string; sessions?: AuthSessionDto[]; items?: AuthSessionDto[] }> {
  return requestJson<{ current_session_id?: string; sessions?: AuthSessionDto[]; items?: AuthSessionDto[] }>(
    '/api/v1/auth/me/sessions',
    { baseUrl: opts.baseUrl, token: opts.token },
  )
}

export function revokeAuthSession(
  sessionId: string,
  opts: RequestTargetOpts = {},
): Promise<{ revoked: boolean; session_id?: string }> {
  return requestJson(`/api/v1/auth/me/sessions/${encodeURIComponent(sessionId)}`, {
    method: 'DELETE',
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function revokeOtherAuthSessions(
  opts: RequestTargetOpts = {},
): Promise<{ revoked_count: number }> {
  return requestJson('/api/v1/auth/me/sessions/revoke-others', {
    method: 'POST',
    body: {},
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function getConversationThread(
  conversationId: string,
  rootMsgId: string,
  opts: RequestTargetOpts = {},
): Promise<ThreadResponse> {
  return requestJson<ThreadResponse>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/threads/${encodeURIComponent(rootMsgId)}`,
    { baseUrl: opts.baseUrl, token: opts.token },
  )
}

export function patchMessage(
  messageId: string,
  payload: { body_text: string; payload_json?: Record<string, unknown> },
  opts: RequestTargetOpts = {},
): Promise<MessageDto> {
  return requestJson<MessageDto>(`/api/v1/messages/${encodeURIComponent(messageId)}`, {
    method: 'PATCH',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function recallMessage(messageId: string, opts: RequestTargetOpts = {}): Promise<MessageDto> {
  return requestJson<MessageDto>(`/api/v1/messages/${encodeURIComponent(messageId)}/recall`, {
    method: 'POST',
    body: {},
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function toggleMessageReaction(
  messageId: string,
  emoji: string,
  opts: RequestTargetOpts = {},
): Promise<MessageDto> {
  return requestJson<MessageDto>(`/api/v1/messages/${encodeURIComponent(messageId)}/reactions`, {
    method: 'POST',
    body: { emoji },
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function pinMessage(messageId: string, opts: RequestTargetOpts = {}): Promise<MessageDto> {
  return requestJson<MessageDto>(`/api/v1/messages/${encodeURIComponent(messageId)}/pin`, {
    method: 'POST',
    body: {},
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

export function unpinMessage(messageId: string, opts: RequestTargetOpts = {}): Promise<MessageDto> {
  return requestJson<MessageDto>(`/api/v1/messages/${encodeURIComponent(messageId)}/pin`, {
    method: 'DELETE',
    baseUrl: opts.baseUrl,
    token: opts.token,
  })
}

// ---- Search ----

export interface SearchHighlightDto {
  message_id: string
  conversation_id: string
  seq: number
  sender_id: string
  created_at: number
  snippet: string
  match_start: number
  match_end: number
}

export interface ChannelSearchResponseDto {
  messages?: MessageDto[]
  work_items?: unknown[]
  files?: unknown[]
  next_cursor?: string
  highlights?: SearchHighlightDto[]
}

export function searchChannelApi(
  params: {
    q: string
    conversation_id?: string
    scope?: string
    cursor?: string
    limit?: number
  },
  opts: RequestTargetOpts = {},
): Promise<ChannelSearchResponseDto> {
  const qs = new URLSearchParams()
  qs.set('q', params.q.trim())
  if (params.conversation_id) qs.set('conversation_id', params.conversation_id)
  if (params.scope) qs.set('scope', params.scope)
  if (params.cursor) qs.set('cursor', params.cursor)
  if (params.limit !== undefined) qs.set('limit', String(params.limit))
  return requestJson<ChannelSearchResponseDto>(`/api/v1/search?${qs.toString()}`, {
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

// ---- Avatar Upload, BlobStore Attachments & Authenticated Media ----

export interface AvatarUploadResponseDto {
  avatar_id: string
  avatar_url: string
  content_type?: string
  size_bytes?: number
  width?: number
  height?: number
  storage_backend?: string
  external_url?: string
  user?: UserDto & { status_text?: string }
}

export interface UploadedAttachmentDto {
  id: string
  channel_id?: string
  uploader_id?: string
  file_name: string
  mime_type: string
  size_bytes: number
  sha256_hex?: string
  scope_kind?: string
  scope_id?: string
  storage_backend?: string
  external_url?: string
  media_url?: string
  download_url?: string
  media_token?: string
  media_token_expires_at?: number
  created_at?: number
}

export interface AttachmentMediaTokenDto {
  attachment_id: string
  media_token: string
  media_url: string
  download_url: string
  expires_at: number
}

async function requestMultipartJson<T>(
  path: string,
  form: FormData,
  opts: RequestTargetOpts = {},
): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  const crossOriginImplicit = opts.token === undefined && isDifferentServerOrigin(opts.baseUrl)
  const bearer =
    opts.token !== undefined
      ? opts.token
      : !crossOriginImplicit
        ? session.accessToken
        : null
  if (bearer) {
    headers.Authorization = `Bearer ${bearer}`
  }

  const url = resolveApiUrl(path, opts.baseUrl)
  let response: Response
  try {
    response = await fetch(url, {
      method: 'POST',
      headers,
      body: form,
      signal: opts.signal,
    })
  } catch (err: unknown) {
    const msg = err instanceof Error ? err.message : 'Network error'
    throw new ApiRequestError(msg, 0, 'network_error', true)
  }

  const rawText = await response.text()
  const contentType = (response.headers?.get('content-type') ?? '').toLowerCase()
  let parsed: unknown = null
  let jsonParseFailed = false
  if (rawText.trim() !== '') {
    try {
      parsed = JSON.parse(rawText)
    } catch {
      jsonParseFailed = true
    }
  }
  if (!response.ok) {
    const prob = parsed as { message?: string; detail?: string; error?: string; code?: string; title?: string } | null
    const message =
      prob?.message || prob?.detail || prob?.error || prob?.title || `POST ${path} failed (${response.status})`
    throw new ApiRequestError(message, response.status, prob?.code ?? `http_${response.status}`, false)
  }
  if (!contentType.includes('json') || rawText.trim() === '' || jsonParseFailed || parsed === null) {
    throw new ApiRequestError(
      `Expected JSON response from POST ${path}`,
      response.status,
      'invalid_json_response',
      false,
    )
  }
  return parsed as T
}

export function uploadMyAvatar(
  blob: Blob,
  mimeType?: string,
  opts: RequestTargetOpts = {},
): Promise<AvatarUploadResponseDto> {
  const ct = (mimeType || blob.type || 'image/webp').toLowerCase()
  const ext = ct.includes('png') ? 'png' : ct.includes('jpeg') || ct.includes('jpg') ? 'jpg' : 'webp'
  const form = new FormData()
  form.append('file', blob, `avatar.${ext}`)
  return requestMultipartJson<AvatarUploadResponseDto>('/api/v1/auth/me/avatar', form, opts)
}

export interface ChannelAvatarUploadResponseDto {
  avatar_id: string
  avatar_url: string
  content_type: string
  size_bytes: number
  width: number
  height: number
  storage_backend?: string
  channel: ChannelDto
}

export function uploadChannelAvatar(
  blob: Blob,
  mimeType?: string,
  opts: RequestTargetOpts = {},
): Promise<ChannelAvatarUploadResponseDto> {
  const ct = (mimeType || blob.type || 'image/webp').toLowerCase()
  const ext = ct.includes('png') ? 'png' : ct.includes('jpeg') || ct.includes('jpg') ? 'jpg' : 'webp'
  const form = new FormData()
  form.append('file', blob, `channel-icon.${ext}`)
  return requestMultipartJson<ChannelAvatarUploadResponseDto>('/api/v1/channel/avatar', form, opts)
}

export interface ConversationAvatarUploadResponseDto {
  avatar_id: string
  avatar_url: string
  content_type: string
  size_bytes: number
  width: number
  height: number
  conversation?: ConversationDetailDto
}

export function uploadConversationAvatar(
  convId: string,
  blob: Blob,
  mimeType?: string,
  opts: RequestTargetOpts = {},
): Promise<ConversationAvatarUploadResponseDto> {
  const ct = (mimeType || blob.type || 'image/webp').toLowerCase()
  const ext = ct.includes('png') ? 'png' : ct.includes('jpeg') || ct.includes('jpg') ? 'jpg' : 'webp'
  const form = new FormData()
  form.append('file', blob, `group-avatar.${ext}`)
  return requestMultipartJson<ConversationAvatarUploadResponseDto>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/avatar`,
    form,
    opts,
  )
}

export function patchChannelProfile(
  payload: { name?: string; description?: string; avatar_url?: string; default_chat_style?: ChatStyle },
  opts: RequestTargetOpts = {},
): Promise<{ channel: ChannelDto }> {
  return requestJson<{ channel: ChannelDto }>('/api/v1/channel', {
    method: 'PATCH',
    body: payload,
    baseUrl: opts.baseUrl,
    token: opts.token,
    channelId: opts.channelId,
  })
}

export function uploadConversationAttachment(
  file: Blob,
  params: {
    conversationId: string
    fileName: string
    mimeType?: string
    sha256Hex?: string
  },
  opts: RequestTargetOpts = {},
): Promise<UploadedAttachmentDto> {
  const form = new FormData()
  form.append('file', file, params.fileName)
  form.append('file_name', params.fileName)
  form.append('mime_type', params.mimeType || file.type || 'application/octet-stream')
  form.append('scope_kind', 'conversation')
  form.append('scope_id', params.conversationId)
  if (params.sha256Hex) {
    form.append('sha256_hex', params.sha256Hex)
  }
  return requestMultipartJson<UploadedAttachmentDto>('/api/v1/attachments/upload', form, opts)
}

export function requestAttachmentMediaToken(
  attachmentId: string,
  opts: RequestTargetOpts = {},
): Promise<AttachmentMediaTokenDto> {
  return requestJson<AttachmentMediaTokenDto>(
    `/api/v1/attachments/${encodeURIComponent(attachmentId)}/media-token`,
    { method: 'POST', body: {}, baseUrl: opts.baseUrl, token: opts.token },
  )
}

export function resolveMediaAssetUrl(rawUrl: string | null | undefined, baseUrl?: string): string {
  const trimmed = (rawUrl ?? '').trim()
  if (!trimmed) return ''
  if (
    trimmed.startsWith('http://') ||
    trimmed.startsWith('https://') ||
    trimmed.startsWith('blob:') ||
    trimmed.startsWith('data:') ||
    trimmed.startsWith('vector:')
  ) {
    return trimmed
  }
  if (trimmed.startsWith('/')) {
    return resolveApiUrl(trimmed, baseUrl)
  }
  return trimmed
}

const mediaTokenUrlCache = new Map<string, { mediaUrl: string; downloadUrl: string; expiresAt: number }>()

export async function resolveAuthenticatedAttachmentUrl(
  att: { id?: string; url?: string | null; previewUrl?: string | null },
  forDownload = false,
): Promise<string> {
  const direct = (att.url || att.previewUrl || '').trim()
  // Refresh short-lived HMAC media tokens for persisted `att_*` attachments when signed in.
  if (att.id && att.id.startsWith('att_') && session.accessToken) {
    const cached = mediaTokenUrlCache.get(att.id)
    const now = Date.now()
    if (cached && cached.expiresAt > now + 30_000) {
      return resolveMediaAssetUrl(forDownload ? cached.downloadUrl : cached.mediaUrl)
    }
    if (!direct || direct.includes('/api/v1/media/attachments/') || direct.includes('/api/v1/attachments/')) {
      try {
        const res = await requestAttachmentMediaToken(att.id)
        if (res.media_url) {
          mediaTokenUrlCache.set(att.id, {
            mediaUrl: res.media_url,
            downloadUrl: res.download_url || `${res.media_url}${res.media_url.includes('?') ? '&' : '?'}download=1`,
            expiresAt: res.expires_at > 1e12 ? res.expires_at : res.expires_at * 1000,
          })
          return resolveMediaAssetUrl(forDownload ? res.download_url || res.media_url : res.media_url)
        }
      } catch {
        // Fall through to direct URL
      }
    }
  }
  return resolveMediaAssetUrl(direct)
}

export async function downloadAuthenticatedAttachment(att: {
  id?: string
  name?: string
  url?: string | null
  previewUrl?: string | null
}): Promise<void> {
  const resolved = await resolveAuthenticatedAttachmentUrl(att, true)
  if (!resolved || typeof document === 'undefined') return

  const fileName = att.name || 'download'
  // If data:/blob: URL, trigger direct download without fetch.
  if (resolved.startsWith('blob:') || resolved.startsWith('data:')) {
    const a = document.createElement('a')
    a.href = resolved
    a.download = fileName
    a.rel = 'noopener noreferrer'
    document.body.appendChild(a)
    a.click()
    a.remove()
    return
  }

  // Fetch with Bearer header if no `?mt=` token is present so private attachments never 401.
  const headers: Record<string, string> = {}
  if (session.accessToken && !resolved.includes('mt=')) {
    headers.Authorization = `Bearer ${session.accessToken}`
  }
  try {
    const res = await fetch(resolved, { headers })
    if (!res.ok) throw new Error(`Download failed (${res.status})`)
    const blob = await res.blob()
    const objUrl = URL.createObjectURL(blob)
    try {
      const a = document.createElement('a')
      a.href = objUrl
      a.download = fileName
      a.rel = 'noopener noreferrer'
      document.body.appendChild(a)
      a.click()
      a.remove()
    } finally {
      setTimeout(() => URL.revokeObjectURL(objUrl), 5000)
    }
  } catch {
    // Fallback to direct link click if cross-origin redirect disallows CORS blob read.
    const a = document.createElement('a')
    a.href = resolved
    a.download = fileName
    a.target = '_blank'
    a.rel = 'noopener noreferrer'
    document.body.appendChild(a)
    a.click()
    a.remove()
  }
}

export type StorageTransferMode = 'server_only' | 'auto' | 'direct_prefer'

export interface StorageTransferPolicyDto {
  transfer_mode: StorageTransferMode
  direct_threshold_mb: number
}

export function getStorageTransferPolicyApi(
  opts: RequestTargetOpts = {},
): Promise<StorageTransferPolicyDto> {
  return requestJson<StorageTransferPolicyDto>('/api/v1/storage/transfer-policy', {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export interface OpsUserDto {
  id: string
  handle: string
  email: string
  email_verified: boolean
  display_name: string
  avatar_url: string
  status_text: string
  state: 'active' | 'suspended' | string
  github_linked: boolean
  github_subject?: string
  is_ops_admin: boolean
  is_root_ops_admin?: boolean
  ops_role?: string
  active_sessions?: number
  owned_channels: number
  created_at: number
  updated_at: number
}

export interface OpsChannelDto {
  id: string
  owner_user_id: string
  owner_handle?: string
  owner_display_name?: string
  owner_email?: string
  owner_avatar_url?: string
  host_mode: string
  name: string
  description: string
  avatar_url?: string
  endpoint_url: string
  is_public_listed: boolean
  status?: 'active' | 'paused' | 'banned' | string
  default_chat_style?: 'bubble' | 'compact' | string
  instance_pubkey_hex: string
  plan_tier: 'free' | 'pro_expanded' | 'enterprise_custom' | string
  max_members: number
  max_worker_devices: number
  relay_enabled: boolean
  allow_local_auth: boolean
  grace_days: number
  license_expires_at?: number | null
  reported_members: number
  reported_workers: number
  last_heartbeat_at?: number | null
  online: boolean
  created_at: number
  updated_at: number
}

export interface CloudWorkspaceQuotaDto {
  used: number
  limit: number
  unlimited: boolean
  default_max_members: number
  default_max_workers: number
}

export interface OpsOverviewDto {
  service: string
  server_version?: string
  uptime_seconds?: number
  db_backend?: string
  db_healthy?: boolean
  db_latency_ms?: number
  issuer_url: string
  official_auth_mode: string
  github_auth_enabled: boolean
  avatar_locked: boolean
  license_pubkey_hex: string
  license_key_id: string
  ed25519_key_healthy?: boolean
  ops_admins_configured: number
  ops_role?: string
  current_admin: UserDto
  stats: {
    total_users: number
    active_users: number
    suspended_users: number
    ops_admin_users: number
    total_channels: number
    cloud_channels?: number
    selfhost_channels: number
    online_channels: number
    paid_channels: number
    recent_audit_count?: number
  }
}

export interface OpsChannelEntitlementPayload {
  plan_tier: 'free' | 'pro_expanded' | 'enterprise_custom'
  max_members: number
  max_worker_devices: number
  relay_enabled: boolean
  allow_local_auth: boolean
  grace_days: number
  license_expires_at?: number | null
}

export interface OfficialPersonalTokenDto {
  id: string
  name: string
  token_prefix: string
  scopes: string
  last_used_at?: number | null
  expires_at?: number | null
  revoked_at?: number | null
  created_at: number
}

export interface PublicDirectoryResponseDto {
  channels: Array<{
    id: string
    name: string
    description: string
    host_mode: string
    endpoint_url?: string | null
    member_count: number
  }>
  agents: Array<{
    id?: string
    handle?: string
    display_name?: string
    channel_id?: string
    description?: string
    avatar_url?: string
  }>
}

export interface OpsLicenseIssuanceDto {
  id: string
  channel_id: string
  channel_name: string
  issued_by_user_id: string
  issued_by_handle: string
  plan_tier: string
  max_members: number
  max_worker_devices: number
  expires_at?: number | null
  instance_pubkey_hex: string
  created_at: number
}

export interface OpsAuditLogDto {
  id: string
  actor_user_id: string
  actor_handle: string
  actor_ip: string
  action: string
  target_kind: string
  target_id: string
  before_json: string
  after_json: string
  created_at: number
}

export interface OpsRbacAssignmentDto {
  user_id: string
  handle: string
  display_name: string
  email: string
  avatar_url: string
  role: string
  source: 'env' | 'database' | string
  granted_by?: string
  updated_at: number
}

export interface OfficialReleaseArtifactDto {
  component: string
  version: string
  release_notes: string
  download_url: string
  published_at: number
}

export interface OfficialReleasesConfigDto {
  channel: string
  artifacts: OfficialReleaseArtifactDto[]
}

export function getOfficialMyChannels(
  opts: RequestTargetOpts = {},
): Promise<{ channels: OpsChannelDto[]; cloud_quota?: CloudWorkspaceQuotaDto }> {
  return requestJson<{ channels: OpsChannelDto[]; cloud_quota?: CloudWorkspaceQuotaDto }>(
    '/api/v1/official/my-channels',
    {
      method: 'GET',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function postOfficialCloudWorkspace(
  payload: {
    name: string
    description?: string
    is_public_listed?: boolean
    default_chat_style?: 'bubble' | 'compact'
  },
  opts: RequestTargetOpts = {},
): Promise<{ channel: ChannelDto; registered_channel: OpsChannelDto }> {
  return requestJson<{ channel: ChannelDto; registered_channel: OpsChannelDto }>(
    '/api/v1/official/cloud-workspaces',
    {
      method: 'POST',
      body: payload,
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function patchOfficialMyChannel(
  channelId: string,
  payload: {
    name?: string
    description?: string
    endpoint_url?: string
    is_public_listed?: boolean
    status?: 'active' | 'paused'
    default_chat_style?: 'bubble' | 'compact'
  },
  opts: RequestTargetOpts = {},
): Promise<{ channel: OpsChannelDto }> {
  return requestJson<{ channel: OpsChannelDto }>(
    `/api/v1/official/my-channels/${encodeURIComponent(channelId)}`,
    {
      method: 'PATCH',
      body: payload,
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function deleteOfficialMyChannel(
  channelId: string,
  opts: RequestTargetOpts = {},
): Promise<{ deleted: boolean; channel_id: string }> {
  return requestJson<{ deleted: boolean; channel_id: string }>(
    `/api/v1/official/my-channels/${encodeURIComponent(channelId)}`,
    {
      method: 'DELETE',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function postOfficialRotateChannelSecret(
  channelId: string,
  opts: RequestTargetOpts = {},
): Promise<{ channel_id: string; channel_secret: string; rotated_at: number }> {
  return requestJson<{ channel_id: string; channel_secret: string; rotated_at: number }>(
    `/api/v1/official/my-channels/${encodeURIComponent(channelId)}/rotate-secret`,
    {
      method: 'POST',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOfficialMyChannelLicense(
  channelId: string,
  instancePubkeyHex = '',
  opts: RequestTargetOpts = {},
): Promise<Record<string, unknown>> {
  const qs = instancePubkeyHex.trim()
    ? `?instance_pubkey_hex=${encodeURIComponent(instancePubkeyHex.trim())}`
    : ''
  return requestJson<Record<string, unknown>>(
    `/api/v1/official/my-channels/${encodeURIComponent(channelId)}/license-file${qs}`,
    {
      method: 'GET',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function postOfficialSyncGitHub(
  opts: RequestTargetOpts = {},
): Promise<{ synced: boolean; user: UserDto }> {
  return requestJson<{ synced: boolean; user: UserDto }>('/api/v1/official/me/sync-github', {
    method: 'POST',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function listOfficialPersonalTokens(
  opts: RequestTargetOpts = {},
): Promise<{ tokens: OfficialPersonalTokenDto[] }> {
  return requestJson<{ tokens: OfficialPersonalTokenDto[] }>('/api/v1/official/me/tokens', {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function createOfficialPersonalToken(
  payload: { name: string; scopes?: string; expires_in_days?: number },
  opts: RequestTargetOpts = {},
): Promise<{ token: OfficialPersonalTokenDto; plaintext: string }> {
  return requestJson<{ token: OfficialPersonalTokenDto; plaintext: string }>(
    '/api/v1/official/me/tokens',
    {
      method: 'POST',
      body: payload,
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function revokeOfficialPersonalToken(
  tokenId: string,
  opts: RequestTargetOpts = {},
): Promise<{ revoked: boolean; token_id: string }> {
  return requestJson<{ revoked: boolean; token_id: string }>(
    `/api/v1/official/me/tokens/${encodeURIComponent(tokenId)}`,
    {
      method: 'DELETE',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function listOfficialAuthorizedInstances(
  opts: RequestTargetOpts = {},
): Promise<{ instances: OpsChannelDto[] }> {
  return requestJson<{ instances: OpsChannelDto[] }>('/api/v1/official/me/authorized-instances', {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function revokeOfficialAuthorizedInstance(
  channelId: string,
  opts: RequestTargetOpts = {},
): Promise<{ revoked: boolean; channel_id: string }> {
  return requestJson<{ revoked: boolean; channel_id: string }>(
    `/api/v1/official/me/authorized-instances/${encodeURIComponent(channelId)}`,
    {
      method: 'DELETE',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOfficialReleases(
  opts: RequestTargetOpts = {},
): Promise<OfficialReleasesConfigDto> {
  return requestJson<OfficialReleasesConfigDto>('/api/v1/official/releases', {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function searchPublicDirectory(
  q = '',
  kind: 'all' | 'channel' | 'agent' = 'all',
  opts: RequestTargetOpts = {},
): Promise<PublicDirectoryResponseDto> {
  const params = new URLSearchParams()
  if (q.trim()) params.set('q', q.trim())
  if (kind !== 'all') params.set('kind', kind)
  const qs = params.toString() ? `?${params.toString()}` : ''
  return requestJson<PublicDirectoryResponseDto>(`/api/v1/directory/public${qs}`, {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function getOpsOverview(opts: RequestTargetOpts = {}): Promise<OpsOverviewDto> {
  return requestJson<OpsOverviewDto>('/api/v1/ops/overview', {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function getOpsUsers(
  q = '',
  opts: RequestTargetOpts = {},
): Promise<{ users: OpsUserDto[] }> {
  const qs = q.trim() ? `?q=${encodeURIComponent(q.trim())}` : ''
  return requestJson<{ users: OpsUserDto[] }>(`/api/v1/ops/users${qs}`, {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function patchOpsUserState(
  userId: string,
  state: 'active' | 'suspended',
  opts: RequestTargetOpts = {},
): Promise<{ user: OpsUserDto }> {
  return requestJson<{ user: OpsUserDto }>(
    `/api/v1/ops/users/${encodeURIComponent(userId)}/state`,
    {
      method: 'PATCH',
      body: { state },
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOpsUserSessions(
  userId: string,
  opts: RequestTargetOpts = {},
): Promise<{ sessions: AuthSessionDto[] }> {
  return requestJson<{ sessions: AuthSessionDto[] }>(
    `/api/v1/ops/users/${encodeURIComponent(userId)}/sessions`,
    {
      method: 'GET',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function postOpsRevokeUserSessions(
  userId: string,
  opts: RequestTargetOpts = {},
): Promise<{ user_id: string; revoked_sessions: number; evicted_connections: number }> {
  return requestJson<{ user_id: string; revoked_sessions: number; evicted_connections: number }>(
    `/api/v1/ops/users/${encodeURIComponent(userId)}/revoke-sessions`,
    {
      method: 'POST',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOpsRbac(
  opts: RequestTargetOpts = {},
): Promise<{ env_root_identifiers: string[]; assignments: OpsRbacAssignmentDto[] }> {
  return requestJson<{ env_root_identifiers: string[]; assignments: OpsRbacAssignmentDto[] }>(
    '/api/v1/ops/rbac',
    {
      method: 'GET',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function putOpsRbacRole(
  userId: string,
  role: 'super_admin' | 'readonly_auditor',
  opts: RequestTargetOpts = {},
): Promise<{ user_id: string; role: string }> {
  return requestJson<{ user_id: string; role: string }>(
    `/api/v1/ops/rbac/${encodeURIComponent(userId)}`,
    {
      method: 'PUT',
      body: { role },
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function deleteOpsRbacRole(
  userId: string,
  opts: RequestTargetOpts = {},
): Promise<{ deleted: boolean; user_id: string }> {
  return requestJson<{ deleted: boolean; user_id: string }>(
    `/api/v1/ops/rbac/${encodeURIComponent(userId)}`,
    {
      method: 'DELETE',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOpsChannels(
  filters: { host_mode?: string; plan_tier?: string; online?: string; q?: string } = {},
  opts: RequestTargetOpts = {},
): Promise<{ channels: OpsChannelDto[] }> {
  const params = new URLSearchParams()
  if (filters.host_mode) params.set('host_mode', filters.host_mode)
  if (filters.plan_tier) params.set('plan_tier', filters.plan_tier)
  if (filters.online) params.set('online', filters.online)
  if (filters.q?.trim()) params.set('q', filters.q.trim())
  const qs = params.toString() ? `?${params.toString()}` : ''
  return requestJson<{ channels: OpsChannelDto[] }>(`/api/v1/ops/channels${qs}`, {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function patchOpsChannel(
  channelId: string,
  payload: {
    name?: string
    description?: string
    endpoint_url?: string
    is_public_listed?: boolean
    status?: 'active' | 'paused' | 'banned'
  },
  opts: RequestTargetOpts = {},
): Promise<{ channel: OpsChannelDto }> {
  return requestJson<{ channel: OpsChannelDto }>(
    `/api/v1/ops/channels/${encodeURIComponent(channelId)}`,
    {
      method: 'PATCH',
      body: payload,
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function postOpsRotateChannelSecret(
  channelId: string,
  opts: RequestTargetOpts = {},
): Promise<{ channel_id: string; channel_secret: string; rotated_at: number }> {
  return requestJson<{ channel_id: string; channel_secret: string; rotated_at: number }>(
    `/api/v1/ops/channels/${encodeURIComponent(channelId)}/rotate-secret`,
    {
      method: 'POST',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function deleteOpsChannel(
  channelId: string,
  opts: RequestTargetOpts = {},
): Promise<{ deleted: boolean; channel_id: string }> {
  return requestJson<{ deleted: boolean; channel_id: string }>(
    `/api/v1/ops/channels/${encodeURIComponent(channelId)}`,
    {
      method: 'DELETE',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function putOpsChannelEntitlement(
  channelId: string,
  payload: OpsChannelEntitlementPayload,
  opts: RequestTargetOpts = {},
): Promise<{ channel: OpsChannelDto }> {
  return requestJson<{ channel: OpsChannelDto }>(
    `/api/v1/ops/channels/${encodeURIComponent(channelId)}/entitlement`,
    {
      method: 'PUT',
      body: payload,
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function postOpsIssueLicenseFile(
  channelId: string,
  instancePubkeyHex = '',
  opts: RequestTargetOpts = {},
): Promise<Record<string, unknown>> {
  return requestJson<Record<string, unknown>>(
    `/api/v1/ops/channels/${encodeURIComponent(channelId)}/license-file`,
    {
      method: 'POST',
      body: instancePubkeyHex.trim() ? { instance_pubkey_hex: instancePubkeyHex.trim() } : {},
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOpsLicenseHistory(
  limit = 100,
  opts: RequestTargetOpts = {},
): Promise<{ items: OpsLicenseIssuanceDto[] }> {
  return requestJson<{ items: OpsLicenseIssuanceDto[] }>(
    `/api/v1/ops/licenses/history?limit=${limit}`,
    {
      method: 'GET',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOpsSettings<T = Record<string, unknown>>(
  section: 'cloud-hosting' | 'auth' | 'network' | 'storage-mail' | 'releases' | 'billing',
  opts: RequestTargetOpts = {},
): Promise<T> {
  return requestJson<T>(`/api/v1/ops/settings/${section}`, {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function putOpsSettings<T = Record<string, unknown>>(
  section: 'cloud-hosting' | 'auth' | 'network' | 'storage-mail' | 'releases' | 'billing',
  body: unknown,
  opts: RequestTargetOpts = {},
): Promise<T> {
  return requestJson<T>(`/api/v1/ops/settings/${section}`, {
    method: 'PUT',
    body,
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function postOpsTestGitHub(
  opts: RequestTargetOpts = {},
): Promise<{ ok: boolean; status_code?: number; latency_ms?: number; message: string }> {
  return requestJson<{ ok: boolean; status_code?: number; latency_ms?: number; message: string }>(
    '/api/v1/ops/settings/auth/test-github',
    {
      method: 'POST',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function postOpsTestStorageMail(
  opts: RequestTargetOpts = {},
): Promise<{ checks: Array<{ name: string; ok: boolean; detail: string; driver?: string }> }> {
  return requestJson<{ checks: Array<{ name: string; ok: boolean; detail: string; driver?: string }> }>(
    '/api/v1/ops/settings/storage-mail/test',
    {
      method: 'POST',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOpsAuditLogs(
  q = '',
  action = '',
  limit = 100,
  opts: RequestTargetOpts = {},
): Promise<{ logs: OpsAuditLogDto[] }> {
  const params = new URLSearchParams()
  if (q.trim()) params.set('q', q.trim())
  if (action.trim()) params.set('action', action.trim())
  params.set('limit', String(limit))
  return requestJson<{ logs: OpsAuditLogDto[] }>(`/api/v1/ops/audit-logs?${params.toString()}`, {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}

export function postOpsPruneSessions(
  opts: RequestTargetOpts = {},
): Promise<{ pruned_count: number; executed_at: number }> {
  return requestJson<{ pruned_count: number; executed_at: number }>(
    '/api/v1/ops/maintenance/prune-sessions',
    {
      method: 'POST',
      baseUrl: opts.baseUrl,
      token: opts.token,
      signal: opts.signal,
    },
  )
}

export function getOpsDiagnostics(
  opts: RequestTargetOpts = {},
): Promise<Record<string, unknown>> {
  return requestJson<Record<string, unknown>>('/api/v1/ops/diagnostics', {
    method: 'GET',
    baseUrl: opts.baseUrl,
    token: opts.token,
    signal: opts.signal,
  })
}
