import type {
  AgentDispatchList,
  AgentProfilesListResponse,
  AuthResponse,
  ChannelDto,
  ChatStyle,
  ConversationDeletionsResponse,
  ConversationDto,
  ConversationKind,
  ConversationVisibility,
  DmConversationDto,
  EffectivePolicy,
  GuestVisibilityDto,
  MessageDto,
  ReactionToggleDto,
  ThreadResponse,
  UserDto,
} from '@denv/ui-core/generated/contracts.gen'
import { confirmConversationPatch, confirmGuestVisibility, type ConversationRemovalReceipt, type PatchConversationRequest } from '@denv/ui-core/socialAdminClient'
import { isSafeMediaUrl, triggerBlobDownload } from '@denv/chat-kit/media'
import { activeChannelEntry, channelWriteScope, getActiveBaseUrl, normalizeServerBaseUrl, resolveShareOrigin, setChannelExpired } from './channelRegistry'
import { deviceId, fetchWithSession, officialAccount, session } from './client'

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
  avatar_upload_enabled?: boolean
  avatar_max_bytes?: number
  attachment_max_bytes?: number
  attachment_retention_days?: number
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
  client_kind?: 'web' | 'mygo_desktop' | 'mygo_mobile'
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
  client_kind?: 'web' | 'mygo_desktop' | 'mygo_mobile'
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
  client_kind?: 'web' | 'mygo_desktop' | 'mygo_mobile'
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

export function conversationMemberKey(member: ConversationMemberDetailDto): string {
  const kind = member.member_kind ?? member.kind ?? (member.user_id ? 'user' : member.companion_id ? 'companion' : undefined)
  return `${kind}:${member.member_id ?? member.user_id ?? member.companion_id ?? member.id}`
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

export function detectClientDeviceName(): string {
  if (typeof window === 'undefined' || typeof navigator === 'undefined') {
    return 'TinadecDenv Web'
  }
  const win = window as unknown as { denvDesktop?: unknown }
  if (win.denvDesktop) {
    return 'TinadecDenv Desktop'
  }
  const ua = navigator.userAgent || ''
  const maxTouch = typeof navigator.maxTouchPoints === 'number' ? navigator.maxTouchPoints : 0

  let browser = 'Browser'
  if (/EdgA|EdgiOS|Edg\//i.test(ua)) browser = 'Edge'
  else if (/CriOS|Chrome\//i.test(ua) && !/OPR|Opera|Edg/i.test(ua)) browser = 'Chrome'
  else if (/FxiOS|Firefox\//i.test(ua)) browser = 'Firefox'
  else if (/Safari\//i.test(ua) && !/Chrome|Chromium|CriOS/i.test(ua)) browser = 'Safari'
  else if (/MicroMessenger/i.test(ua)) browser = 'WeChat'

  if (/iPhone/i.test(ua)) return `iPhone · ${browser}`
  if (/iPad/i.test(ua) || (/Macintosh/i.test(ua) && maxTouch > 1)) return `iPad · ${browser}`
  if (/Android/i.test(ua)) {
    return /Mobile/i.test(ua) ? `Android 手机 · ${browser}` : `Android 平板 · ${browser}`
  }
  if (/Windows NT/i.test(ua)) return `Windows · ${browser}`
  if (/Macintosh|Mac OS X/i.test(ua)) return `macOS · ${browser}`
  if (/Linux/i.test(ua)) return `Linux · ${browser}`
  return `Web · ${browser}`
}

function resolveApiUrl(path: string, baseUrl?: string): string {
  const base = baseUrl !== undefined ? normalizeServerBaseUrl(baseUrl) : getActiveBaseUrl()
  if (!base) return path
  return `${base.replace(/\/+$/, '')}${path}`
}

function writeScopeFor(baseUrl: string, channelId?: string) {
  const scope = channelWriteScope.value
  return scope.key && baseUrl === scope.baseUrl && (channelId === undefined || channelId === scope.channelId)
    ? scope : null
}

export async function requestJson<T>(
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
  const baseUrl = options.baseUrl === undefined ? getActiveBaseUrl() : normalizeServerBaseUrl(options.baseUrl)
  const crossOriginImplicit = baseUrl !== session.baseUrl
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
    (useAuth && activeEntry?.baseUrl === baseUrl && activeEntry.hostMode === 'official' && activeEntry.channelId
      ? activeEntry.channelId
      : '')
  if (resolvedCid && !path.startsWith('/api/v1/channels/chn_')) {
    headers['X-Channel-Id'] = resolvedCid
  }
  if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
  }

  const url = resolveApiUrl(path, options.baseUrl)
  const write = useAuth && method !== 'GET' && options.token === undefined
    ? writeScopeFor(baseUrl, options.channelId) : null
  let response: Response
  try {
    response = await fetchWithSession(url, {
      method,
      headers,
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
      signal: options.signal,
    }, baseUrl, path === '/api/v1/auth/logout' ? null : bearer)
  } catch (err: unknown) {
    if (err instanceof ApiRequestError) throw err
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
    if (write && !options.signal?.aborted && response.status === 403 && code === 'readonly_expired') setChannelExpired(write, true)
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

export function postSetupInit(payload: SetupInitRequest, baseUrl?: string): Promise<SetupInitResponse> {
  return requestJson<SetupInitResponse>('/api/v1/setup/init', {
    method: 'POST',
    auth: false,
    baseUrl: baseUrl ?? '',
    body: {
      device_id: deviceId(),
      device_name: DEVICE_NAME,
      client_kind: 'web',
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
  token?: string,
): Promise<OfficialHandoffCreateResponse> {
  return requestJson<OfficialHandoffCreateResponse>('/api/v1/official/handoff/create', {
    method: 'POST',
    token,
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
      client_kind: 'web',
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
      client_kind: 'web',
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
      client_kind: 'web',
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
      client_kind: 'web',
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
      client_kind: 'web',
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

export async function getGuestVisibility(userId: string, signal?: AbortSignal): Promise<GuestVisibilityDto> {
  const saved = await requestJson<GuestVisibilityDto>(`/api/v1/guests/${encodeURIComponent(userId)}/visibility`, { signal })
  return confirmGuestVisibility(userId, saved)
}

export async function putGuestVisibility(userId: string, body: GuestVisibilityDto): Promise<GuestVisibilityDto> {
  const saved = await requestJson<GuestVisibilityDto>(`/api/v1/guests/${encodeURIComponent(userId)}/visibility`, { method: 'PUT', body })
  return confirmGuestVisibility(userId, saved, body)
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
    { ...opts, method: 'PUT', body: patch },
  )
}

export async function createDirectDm(
  payload: {
    kind?: 'direct' | 'small_group'
    member_user_ids: string[]
    target_user_id?: string
  },
  opts: RequestTargetOpts = {},
): Promise<ConversationDetailDto> {
  const selfId = dmViewerId(opts)
  const dm = await requestJson<DmConversationDto>('/api/v1/dms', {
    ...opts, method: 'POST', body: payload, channelId: '',
  })
  return normalizeDmConversation(dm, selfId)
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
  const baseUrl = opts.baseUrl === undefined ? getActiveBaseUrl() : normalizeServerBaseUrl(opts.baseUrl)
  const crossOriginImplicit = baseUrl !== session.baseUrl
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
      client_kind: 'web',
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

export async function listConversations(opts: RequestTargetOpts = {}): Promise<{ items: ConversationDetailDto[] }> {
  const page = await requestJson<{ items: ConversationDetailDto[] }>('/api/v1/conversations', opts)
  if (!page || !Array.isArray(page.items)) {
    throw new ApiRequestError('Conversations response is missing an items array', 200, 'invalid_response')
  }
  return page
}

const CONVERSATION_DELETION_BATCH_SIZE = 64

function confirmedDeletionIds(
  proof: ConversationDeletionsResponse, userId: string, channelId: string, batch: readonly string[],
): string[] {
  if (proof?.user_id !== userId || proof.channel_id !== channelId || !Array.isArray(proof.conversation_ids)) {
    throw new ApiRequestError('Invalid conversation deletion proof', 200, 'response_mismatch')
  }
  const requested = new Set(batch)
  for (const id of proof.conversation_ids) {
    if (!requested.delete(id)) throw new ApiRequestError('Unexpected or duplicate conversation ID', 200, 'response_mismatch')
  }
  return proof.conversation_ids
}

/**
 * Only a receipt scoped to this user and channel may turn a listed omission into a deletion.
 * Global direct messages live outside the channel list and have no deletion proof.
 */
export async function confirmedConversationDeletions(
  userId: string,
  channelId: string,
  ids: string[],
  opts: RequestTargetOpts = {},
): Promise<string[]> {
  if (!ids.length) return []
  if (!userId.trim() || !channelId.trim() || (opts.channelId && opts.channelId !== channelId) ||
      ids.some((id) => !id || id.trim() !== id || isGlobalDmConversationId(id))) {
    throw new ApiRequestError('Invalid conversation deletion scope', 0, 'invalid_request')
  }
  const unique = [...new Set(ids)]
  const baseUrl = opts.baseUrl ?? getActiveBaseUrl()
  const token = opts.token !== undefined ? opts.token : baseUrl === session.baseUrl ? session.accessToken : null
  const target: RequestTargetOpts = { baseUrl, token, channelId, signal: opts.signal }
  const confirmed: string[] = []
  for (let offset = 0; offset < unique.length; offset += CONVERSATION_DELETION_BATCH_SIZE) {
    const batch = unique.slice(offset, offset + CONVERSATION_DELETION_BATCH_SIZE)
    const qs = new URLSearchParams()
    for (const id of batch) qs.append('conversation_id', id)
    const proof = await requestJson<ConversationDeletionsResponse>(
      `/api/v1/conversation-deletions?${qs.toString()}`,
      target,
    )
    confirmed.push(...confirmedDeletionIds(proof, userId, channelId, batch))
  }
  return confirmed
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

export function isGlobalDmConversationId(conversationId: string): boolean {
  return conversationId.startsWith('dmc_') || conversationId.startsWith('dm_')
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
    client_msg_id: raw.client_msg_id ?? '',
    kind: (raw.kind as MessageDto['kind']) || 'text',
    body_text: extractDmBodyText(raw),
    payload_json: payload,
    created_at: raw.created_at,
    edited_at: raw.edited_at ?? null,
    recalled_at: raw.recalled_at ?? null,
  }
}

function dmViewerId(opts: RequestTargetOpts): string {
  const hub = officialAccount.value
  if (hub && opts.baseUrl === hub.baseUrl && opts.token === hub.accessToken) return hub.user.id
  return session.userId ?? ''
}

function normalizeDmConversation(dm: DmConversationDto, selfId: string): ConversationDetailDto {
  const members = dm.members ?? []
  const viewer = members.find((m) => m.user_id === selfId)
  const title = members.filter((m) => m.user_id !== selfId)
    .map((m) => m.user?.display_name || m.user?.handle || m.user_id).join(', ')
  return {
    id: dm.id,
    kind: 'member_dm',
    channel_id: '',
    title,
    visibility: 'private',
    last_seq: dm.last_seq,
    read_seq: Math.min(viewer?.read_seq ?? 0, dm.last_seq),
    mention_unread: 0,
    pinned: false,
    muted: false,
    updated_at: dm.updated_at,
    created_at: dm.created_at,
    last_message_at: dm.last_message?.created_at,
    last_preview_text: dm.last_message && extractDmBodyText(dm.last_message),
    members: members.map((m) => ({
      member_kind: 'user', member_id: m.user_id, user_id: m.user_id, role: 'member',
      handle: m.user?.handle,
      display_name: m.user?.display_name || m.user?.handle || m.user_id,
      avatar_url: m.user?.avatar_url,
    })),
  }
}

export async function getConversationDetail(
  conversationId: string,
  opts: RequestTargetOpts = {},
): Promise<ConversationDetailDto> {
  if (isGlobalDmConversationId(conversationId)) {
    const selfId = dmViewerId(opts)
    const list = await requestJson<{ items?: DmConversationDto[] }>('/api/v1/dms', { ...opts, channelId: '' })
    const dm = list.items?.find((item) => item.id === conversationId)
    if (!dm) throw new ApiRequestError('Direct message not found', 404, 'not_found')
    return normalizeDmConversation(dm, selfId)
  }
  return requestJson<ConversationDetailDto>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}`,
    { baseUrl: opts.baseUrl, token: opts.token },
  )
}

export async function patchConversation(
  conversationId: string,
  patch: PatchConversationRequest,
  opts: RequestTargetOpts = {},
): Promise<ConversationDetailDto> {
  const updated = await requestJson<ConversationDetailDto>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}`,
    { method: 'PATCH', body: patch, baseUrl: opts.baseUrl, token: opts.token },
  )
  return confirmConversationPatch(conversationId, patch, updated)
}

export function deleteConversation(conversationId: string): Promise<{ deleted: boolean; conversation_id: string }> {
  return requestJson(`/api/v1/conversations/${encodeURIComponent(conversationId)}`, { method: 'DELETE' })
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
  opts: RequestTargetOpts & { kind: ConversationRemovalReceipt['member_kind'] },
): Promise<ConversationRemovalReceipt> {
  return requestJson(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/members/${encodeURIComponent(memberId)}?kind=${opts.kind}`,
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
      { ...opts, channelId: '' },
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
        ...opts,
        channelId: '',
      },
    )
    return normalizeDmMessageToMessageDto(raw, conversationId)
  }
  return requestJson<MessageDto>(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/messages`,
    { method: 'POST', body: payload, ...opts },
  )
}

export async function postConversationReadAck(
  conversationId: string,
  readSeq: number,
  opts: RequestTargetOpts = {},
): Promise<{ conversation_id: string; read_seq: number }> {
  if (isGlobalDmConversationId(conversationId)) {
    const ack = await requestJson<{ dm_id: string; read_seq: number }>(
      `/api/v1/dms/${encodeURIComponent(conversationId)}/read-ack`,
      {
        method: 'POST',
        body: { read_seq: readSeq },
        ...opts,
        channelId: '',
      },
    )
    return { conversation_id: ack.dm_id, read_seq: ack.read_seq }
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

export function putConversationPinned(
  conversationId: string,
  pinned: boolean,
  opts: RequestTargetOpts = {},
): Promise<{ conversation_id: string; pinned: boolean }> {
  return requestJson(
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/pin`,
    {
      method: 'PUT',
      body: { pinned },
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
  source_type: 'mention' | 'reply' | 'approval' | 'diff_approval' | 'admission' | 'task' | 'interaction_gate'
  thread_id?: string
  gate_kind?: string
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

export async function getActionInboxApi(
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
  const page = await requestJson<ActionInboxResponseDto>(`/api/v1/inbox${suffix}`, opts)
  if (opts.channelId && page.items?.some((item) => item.channel_id !== opts.channelId)) {
    throw new ApiRequestError('Inbox response belongs to another channel', 200, 'channel_mismatch')
  }
  return page
}

export function markInboxReadApi(
  payload: {
    item_ids?: string[]
    mark_all?: boolean
    category?: ActionInboxCategory
  },
  opts: RequestTargetOpts = {},
): Promise<{ marked_count: number; unread_count: number }> {
  return requestJson('/api/v1/inbox/read', { ...opts, method: 'POST', body: payload })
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
): Promise<ReactionToggleDto> {
  return requestJson<ReactionToggleDto>(`/api/v1/messages/${encodeURIComponent(messageId)}/reactions`, {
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
  const baseUrl = opts.baseUrl === undefined ? getActiveBaseUrl() : normalizeServerBaseUrl(opts.baseUrl)
  const crossOriginImplicit = baseUrl !== session.baseUrl
  const bearer =
    opts.token !== undefined
      ? opts.token
      : !crossOriginImplicit
        ? session.accessToken
        : null
  if (bearer) {
    headers.Authorization = `Bearer ${bearer}`
  }

  const active = activeChannelEntry.value
  const cid = opts.channelId ?? (active?.baseUrl === baseUrl && active.hostMode === 'official' ? active.channelId : '')
  if (cid) headers['X-Channel-Id'] = cid
  const url = resolveApiUrl(path, opts.baseUrl)
  const write = opts.token === undefined ? writeScopeFor(baseUrl, opts.channelId) : null
  let response: Response
  try {
    response = await fetchWithSession(url, {
      method: 'POST',
      headers,
      body: form,
      signal: opts.signal,
    }, baseUrl, bearer)
  } catch (err: unknown) {
    if (err instanceof ApiRequestError) throw err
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
    if (write && !opts.signal?.aborted && response.status === 403 && prob?.code === 'readonly_expired') setChannelExpired(write, true)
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
  conversation: ConversationDetailDto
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

export function patchAgentCard(
  agentId: string,
  payload: { display_name?: string; avatar_pet_key?: string },
  opts: RequestTargetOpts = {},
): Promise<Record<string, unknown>> {
  return requestJson<Record<string, unknown>>(
    `/api/v1/agents/${encodeURIComponent(agentId)}/card`,
    {
      method: 'PATCH',
      body: payload,
      baseUrl: opts.baseUrl,
      token: opts.token,
      channelId: opts.channelId,
    },
  )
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
    { method: 'POST', baseUrl: opts.baseUrl, token: opts.token },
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

function attachmentScope(id?: string): string {
  return JSON.stringify([getActiveBaseUrl(), session.userId, activeChannelEntry.value?.channelId ?? session.channelId, id])
}

export async function resolveAuthenticatedAttachmentUrl(
  att: { id?: string; url?: string | null; previewUrl?: string | null },
  forDownload = false,
): Promise<string> {
  const direct = (att.url || att.previewUrl || '').trim()
  const mediaPath = att.id && `/api/v1/media/attachments/${encodeURIComponent(att.id)}`
  if (att.id && session.accessToken && (direct === mediaPath || (att.id.startsWith('att_') &&
      (!direct || direct.includes('/api/v1/media/attachments/') || direct.includes('/api/v1/attachments/'))))) {
    const key = attachmentScope(att.id)
    const cached = mediaTokenUrlCache.get(key)
    if (cached && cached.expiresAt > Date.now() + 30_000) {
      return resolveMediaAssetUrl(forDownload ? cached.downloadUrl : cached.mediaUrl)
    }
    try {
      const res = await requestAttachmentMediaToken(att.id)
      if (key !== attachmentScope(att.id) || res.attachment_id !== att.id) return ''
      if (res.media_url) {
        const downloadUrl = res.download_url || `${res.media_url}${res.media_url.includes('?') ? '&' : '?'}download=1`
        mediaTokenUrlCache.set(key, { mediaUrl: res.media_url, downloadUrl,
          expiresAt: res.expires_at > 1e12 ? res.expires_at : res.expires_at * 1000 })
        return resolveMediaAssetUrl(forDownload ? downloadUrl : res.media_url)
      }
    } catch {
      if (key !== attachmentScope(att.id)) return ''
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
  if (typeof document === 'undefined') return
  const key = attachmentScope(att.id)
  const resolved = await resolveAuthenticatedAttachmentUrl(att, true)
  if (key !== attachmentScope(att.id) || !isSafeMediaUrl(resolved)) return

  const fileName = att.name || 'download'
  if (resolved.startsWith('blob:') || resolved.startsWith('data:')) {
    triggerBlobDownload(resolved, fileName)
    return
  }

  // A message may point at an external file. Only the active server's media route can use our session.
  const target = new URL(resolved, document.baseURI)
  const server = resolveShareOrigin(getActiveBaseUrl())
  const headers: Record<string, string> = {}
  if (session.accessToken && target.origin === server && !target.searchParams.has('mt') &&
      target.pathname.startsWith('/api/v1/media/attachments/')) {
    headers.Authorization = 'Bearer ' + session.accessToken
  }
  let response: Response
  try {
    response = await fetch(target.href, { headers })
  } catch {
    // A signed external download may not permit CORS reads. Never forward a session to the link.
    if (target.origin !== server && key === attachmentScope(att.id)) triggerBlobDownload(target.href, fileName)
    return
  }
  if (!response.ok) return
  const blob = await response.blob()
  if (key === attachmentScope(att.id)) triggerBlobDownload(blob, fileName)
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


export interface OfficialChannelSummaryDto {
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

export function getOfficialMyChannels(
  opts: RequestTargetOpts = {},
): Promise<{ channels: OfficialChannelSummaryDto[]; cloud_quota?: CloudWorkspaceQuotaDto }> {
  return requestJson<{ channels: OfficialChannelSummaryDto[]; cloud_quota?: CloudWorkspaceQuotaDto }>(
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
): Promise<{ channel: ChannelDto; registered_channel: OfficialChannelSummaryDto }> {
  return requestJson<{ channel: ChannelDto; registered_channel: OfficialChannelSummaryDto }>(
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
