import { DenvApiError } from './adapter/rest'
import type {
  AuthResponse,
  BaseRole,
  ChannelDto,
  ChannelMemberDto,
  ClientKind,
  CompileNlPermissionsRequest,
  CompileNlPermissionsResponse,
  ConversationDto,
  ConversationKind,
  ConversationVisibility,
  CreateRoleRequest,
  DeleteResult,
  DmConversationDto,
  DmKind,
  DmListResponse,
  DmMessageDto,
  DmMessagesPageResponse,
  EffectivePolicy,
  FriendRequestAction,
  FriendRequestDto,
  FriendsListResponse,
  GuestVisibilityDto,
  MessageDto,
  MessagesPageResponse,
  PatchRoleRequest,
  PermissionGrantDto,
  PermissionTargetType,
  ProblemDetails,
  RoleListResponse,
  RolePermissions,
  RoleTagDto,
  UserDto,
} from './generated/contracts.gen'

export type RegistrationPolicy = 'open' | 'invite_only' | 'approval_required'
export type CompanionPolicy = 'all' | 'allowlist' | 'none'
export type InviteStatus = 'active' | 'expired' | 'revoked' | 'exhausted'
export type AdmissionStatus = 'pending' | 'approved' | 'rejected'

export interface ExtendedSetupStatusResponse {
  initialized: boolean
  host_mode: string
  channel_id?: string
  workspace_name?: string
  registration_policy: RegistrationPolicy
  instance_pubkey_hex: string
  policy?: EffectivePolicy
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
  client_kind?: ClientKind
}

export interface SetupInitResponse {
  access_token: string
  refresh_token: string
  expires_in: number
  user: UserDto
  channel: ChannelDto
  space: SpaceDto
  policy: EffectivePolicy
  registration_policy: RegistrationPolicy
}

export interface AuthMeResponse {
  user: UserDto
  channel_id: string
  base_role: BaseRole
  role_tag_ids: string[]
  status: string
  channel?: ChannelDto | null
}

export interface DirectoryMemberDto {
  user_id: string
  channel_id: string
  handle: string
  email: string
  display_name: string
  avatar_url: string
  status_text: string
  base_role: BaseRole
  role_tag_ids: string[]
  status: string
  online: boolean
  starred: boolean
  friend_group: string
  note: string
  is_friend: boolean
  dm_conversation_id?: string
  joined_at: number
}

export interface DirectoryMembersResponse {
  items: DirectoryMemberDto[]
  groups: string[]
}

export interface UpdateDirectoryPrefsRequest {
  starred?: boolean
  friend_group?: string
  note?: string
}

export interface InviteRedemptionDto {
  id: string
  invite_id: string
  channel_id: string
  user_id: string
  user_handle: string
  user_display_name: string
  status: 'joined' | 'pending_approval' | 'approved' | 'rejected'
  admission_id?: string
  redeemed_at: number
}

export interface SocialInviteDto {
  id: string
  channel_id: string
  space_id: string
  space_name: string
  token: string
  code: string
  invite_url: string
  default_role: 'member' | 'guest' | 'admin'
  max_uses?: number
  uses_count: number
  expires_at?: number
  require_approval: boolean
  status: InviteStatus
  revoked_at?: number
  label: string
  created_by: string
  created_by_name: string
  created_at: number
  redemptions: InviteRedemptionDto[]
}

export interface CreateSocialInviteRequest {
  space_id?: string
  expires_in_hours?: number
  max_uses?: number
  default_role?: 'member' | 'guest' | 'admin'
  require_approval?: boolean
  label?: string
}

export interface InvitePreviewResponse {
  valid: boolean
  reason?: string
  invite_id: string
  code: string
  token: string
  space_id: string
  space_name: string
  channel_name: string
  inviter_name: string
  inviter_handle: string
  default_role: string
  require_approval: boolean
  expires_at?: number
  max_uses?: number
  uses_count: number
  registration_policy: RegistrationPolicy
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
  client_kind?: ClientKind
}

export interface RedeemInviteResponse {
  status: 'joined' | 'pending_approval'
  pending_approval: boolean
  access_token?: string
  refresh_token?: string
  expires_in?: number
  user?: UserDto
  member?: ChannelMemberDto
  channel?: ChannelDto
  space_id?: string
  admission?: AdmissionDto
}

export interface SpaceDto {
  id: string
  channel_id: string
  name: string
  description: string
  icon: string
  owner_user_id: string
  owner_name?: string
  member_count?: number
  conversation_count?: number
  archived: boolean
  archived_at?: number
  created_at: number
  updated_at: number
}

export interface ConversationMemberDetailDto {
  conversation_id: string
  member_kind: 'user' | 'agent' | 'companion'
  member_id: string
  role: string
  handle?: string
  display_name?: string
  avatar_url?: string
  online: boolean
  joined_at: number
}

export interface ConversationDetailDto extends ConversationDto {
  space_id: string
  topic: string
  description: string
  allowed_companion_ids: string[]
  companion_policy: CompanionPolicy
  archived: boolean
  members: ConversationMemberDetailDto[]
}

export interface PatchConversationRequest {
  title?: string
  topic?: string
  description?: string
  avatar_url?: string
  visibility?: ConversationVisibility
  space_id?: string
  allowed_companion_ids?: string[]
  companion_policy?: CompanionPolicy
  archived?: boolean
}

export function confirmGuestVisibility(userId: string, saved: GuestVisibilityDto, expected?: GuestVisibilityDto): GuestVisibilityDto {
  if (saved?.user_id !== userId) throw new Error('访客身份不匹配，请刷新后重试。')
  for (const field of ['conversation_ids', 'work_item_ids', 'milestone_ids'] as const) {
    const ids = saved[field]
    if (!Array.isArray(ids) || ids.some((id) => typeof id !== 'string' || !id.trim())) {
      throw new Error('未收到完整的访客授权列表。')
    }
    if (!expected) continue
    const wanted = new Set(expected[field])
    if (ids.length !== wanted.size || ids.some((id) => !wanted.delete(id))) {
      throw new Error('访客授权变更未获确认，请刷新后核对。')
    }
  }
  return saved
}

export interface ConversationRemovalReceipt {
  removed: boolean
  conversation_id: string
  member_id: string
  member_kind: ConversationMemberDetailDto['member_kind']
}

// An absent topic/description is not confirmation of an explicit clear. Empty
// avatars, by contrast, are omitted by the generated conversation DTO.
export function confirmConversationPatch<T extends PatchConversationRequest & {
  id: string
  channel_id: string
  kind: string
}>(id: string, patch: PatchConversationRequest, updated: T): T {
  if (!id || updated?.id !== id || !updated.channel_id ||
      (updated.kind !== 'group' && updated.kind !== 'announcement') ||
      (patch.title !== undefined && updated.title !== patch.title.trim()) ||
      (patch.topic !== undefined && updated.topic !== patch.topic.trim()) ||
      (patch.description !== undefined && updated.description !== patch.description.trim()) ||
      (patch.avatar_url !== undefined && (updated.avatar_url ?? '') !== patch.avatar_url.trim()) ||
      (patch.visibility !== undefined && updated.visibility !== patch.visibility) ||
      (patch.space_id !== undefined && updated.space_id !== patch.space_id.trim()) ||
      (patch.companion_policy !== undefined && updated.companion_policy !== patch.companion_policy) ||
      (patch.archived !== undefined && updated.archived !== patch.archived)) {
    throw new Error('Invalid conversation update receipt')
  }
  if (patch.allowed_companion_ids !== undefined) {
    const expected = new Set(patch.allowed_companion_ids.map((value) => value.trim()).filter(Boolean))
    const ids = updated.allowed_companion_ids
    if (!Array.isArray(ids) || ids.length !== expected.size || ids.some((value) => !expected.delete(value))) {
      throw new Error('Invalid conversation companion policy receipt')
    }
  }
  if (patch.avatar_url === '' && updated.avatar_url === undefined) updated.avatar_url = ''
  return updated
}

export interface BatchAddConversationMembersRequest {
  user_ids?: string[]
  companion_ids?: string[]
  agent_ids?: string[]
  members?: Array<{ kind: 'user' | 'agent' | 'companion'; id: string; role?: string }>
}

export interface AdminMemberDto {
  channel_id: string
  user_id: string
  handle: string
  email: string
  display_name: string
  avatar_url: string
  base_role: BaseRole
  role_tag_ids: string[]
  status: 'active' | 'suspended'
  online: boolean
  active_sessions: number
  joined_at: number
  updated_at: number
}

export interface AdminCreateMemberRequest {
  handle: string
  email: string
  password: string
  display_name?: string
  base_role?: BaseRole
  role_tag_ids?: string[]
}

export interface AdminPatchMemberRequest {
  base_role?: BaseRole
  status?: 'active' | 'suspended'
  disabled?: boolean
  display_name?: string
  role_tag_ids?: string[]
}

export interface KickDevicesResponse {
  user_id: string
  revoked_sessions: number
  disconnected_ws: number
}

export interface AdmissionDto {
  id: string
  channel_id: string
  space_id: string
  user_id: string
  handle: string
  email: string
  display_name: string
  invite_id?: string
  invite_code?: string
  requested_role: string
  note: string
  status: AdmissionStatus
  decided_by?: string
  decision_reason?: string
  decided_at?: number
  created_at: number
}

export interface AdminConversationDto {
  id: string
  channel_id: string
  space_id: string
  kind: string
  title: string
  avatar_url?: string
  topic: string
  description: string
  visibility: string
  member_count: number
  companion_count: number
  allowed_companion_ids: string[]
  companion_policy: CompanionPolicy
  archived: boolean
  last_seq: number
  last_message_at?: number
  created_by: string
  created_at: number
  updated_at: number
}

export interface RbacCatalogEntry {
  branch: 'space_admin' | 'chat_access' | 'work_scm' | 'agent_device'
  key: string
  label: string
}

export interface RbacMatrixResponse {
  roles: RoleTagDto[]
  catalog: RbacCatalogEntry[]
  grants: PermissionGrantDto[]
}

export interface PutRbacMatrixRequest {
  roles: Array<{
    id?: string
    name?: string
    color_hex?: string
    sort_order?: number
    permissions: RolePermissions
  }>
}

export interface CompileNlApplyRequest {
  target_type: PermissionTargetType
  target_id: string
  instruction: string
  proposed_grants?: PermissionGrantDto[]
}

export interface CompileNlApplyResponse {
  compiled: CompileNlPermissionsResponse
  applied_grants: PermissionGrantDto[]
}

export interface SocialAdminClientConfig {
  baseUrl?: string
  getAccessToken?: () => string | null
  onUnauthorized?: (error: DenvApiError) => void
  fetchImpl?: typeof fetch
}

export class SocialAdminClient {
  private readonly baseUrl: string
  private readonly getAccessToken?: () => string | null
  private readonly onUnauthorized?: (error: DenvApiError) => void
  private readonly fetchImpl: typeof fetch

  constructor(config: SocialAdminClientConfig = {}) {
    this.baseUrl = (config.baseUrl ?? '').replace(/\/$/, '')
    this.getAccessToken = config.getAccessToken
    this.onUnauthorized = config.onUnauthorized
    this.fetchImpl = config.fetchImpl ?? globalThis.fetch
  }

  private async request<T>(
    method: string,
    path: string,
    options: {
      query?: Record<string, string | number | boolean | undefined>
      body?: unknown
      auth?: boolean
      signal?: AbortSignal
    } = {},
  ): Promise<T> {
    let url = `${this.baseUrl}${path}`
    if (options.query) {
      const sp = new URLSearchParams()
      for (const [k, v] of Object.entries(options.query)) {
        if (v !== undefined && v !== '') sp.set(k, String(v))
      }
      const qs = sp.toString()
      if (qs) url += `?${qs}`
    }

    const headers: Record<string, string> = { Accept: 'application/json' }
    if (options.auth !== false) {
      const tok = this.getAccessToken?.()
      if (tok) headers.Authorization = `Bearer ${tok}`
    }
    if (options.body !== undefined) {
      headers['Content-Type'] = 'application/json'
    }

    const res = await this.fetchImpl(url, {
      method,
      headers,
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
      signal: options.signal,
    })

    if (!res.ok) {
      let problem: ProblemDetails | null = null
      try {
        problem = (await res.json()) as ProblemDetails
      } catch {
        problem = null
      }
      const err = new DenvApiError(
        problem?.message ?? `${method} ${path} failed with ${res.status}`,
        res.status,
        problem,
      )
      if (res.status === 401) this.onUnauthorized?.(err)
      throw err
    }

    if (res.status === 204) return undefined as T
    const text = await res.text()
    return (text === '' ? undefined : JSON.parse(text)) as T
  }

  // --- Setup & Auth ---
  getSetupStatus(signal?: AbortSignal): Promise<ExtendedSetupStatusResponse> {
    return this.request('GET', '/api/v1/setup/status', { auth: false, signal })
  }

  setupInit(req: SetupInitRequest): Promise<SetupInitResponse> {
    return this.request('POST', '/api/v1/setup/init', { auth: false, body: req })
  }

  login(req: {
    identifier: string
    password: string
    device_id?: string
    device_name?: string
    client_kind?: ClientKind
  }): Promise<AuthResponse> {
    return this.request('POST', '/api/v1/auth/login', { auth: false, body: req })
  }

  register(req: {
    handle: string
    email: string
    password: string
    display_name: string
    invite_code?: string
    note?: string
  }): Promise<AuthResponse | RedeemInviteResponse> {
    return this.request('POST', '/api/v1/auth/register', { auth: false, body: req })
  }

  getMe(signal?: AbortSignal): Promise<AuthMeResponse> {
    return this.request('GET', '/api/v1/auth/me', { signal })
  }

  // --- Directory, Friends & DMs ---
  listDirectoryMembers(params: { q?: string; starred?: boolean; group?: string } = {}): Promise<DirectoryMembersResponse> {
    return this.request('GET', '/api/v1/directory/members', { query: params })
  }

  updateDirectoryMemberPrefs(userId: string, req: UpdateDirectoryPrefsRequest): Promise<DirectoryMemberDto> {
    return this.request('PUT', `/api/v1/directory/members/${encodeURIComponent(userId)}/prefs`, { body: req })
  }

  listFriends(): Promise<FriendsListResponse> {
    return this.request('GET', '/api/v1/friends')
  }

  createFriendRequest(targetIdentifier: string): Promise<FriendRequestDto> {
    return this.request('POST', '/api/v1/friends/requests', { body: { target_identifier: targetIdentifier } })
  }

  updateFriendRequest(id: string, action: FriendRequestAction): Promise<FriendRequestDto> {
    return this.request('PUT', `/api/v1/friends/requests/${encodeURIComponent(id)}`, { body: { action } })
  }

  listDms(): Promise<DmListResponse> {
    return this.request('GET', '/api/v1/dms')
  }

  createDm(req: { kind?: DmKind; member_user_ids?: string[]; target_user_id?: string }): Promise<DmConversationDto> {
    return this.request('POST', '/api/v1/dms', { body: req })
  }

  listDmMessages(dmId: string, params: { after_seq?: number; before_seq?: number; limit?: number } = {}): Promise<DmMessagesPageResponse> {
    return this.request('GET', `/api/v1/dms/${encodeURIComponent(dmId)}/messages`, { query: params })
  }

  sendDmMessage(dmId: string, req: { client_msg_id?: string; body?: string; body_json?: Record<string, unknown> }): Promise<DmMessageDto> {
    return this.request('POST', `/api/v1/dms/${encodeURIComponent(dmId)}/messages`, { body: req })
  }

  ackDmRead(dmId: string, readSeq: number): Promise<{ dm_id: string; read_seq: number }> {
    return this.request('POST', `/api/v1/dms/${encodeURIComponent(dmId)}/read-ack`, { body: { read_seq: readSeq } })
  }

  // --- Invites ---
  createInvite(req: CreateSocialInviteRequest): Promise<SocialInviteDto> {
    return this.request('POST', '/api/v1/invites', { body: req })
  }

  listInvites(spaceId?: string): Promise<{ items: SocialInviteDto[] }> {
    return this.request('GET', '/api/v1/invites', { query: { space_id: spaceId } })
  }

  revokeInvite(inviteId: string): Promise<{ revoked: boolean; id: string; revoked_at: number }> {
    return this.request('DELETE', `/api/v1/invites/${encodeURIComponent(inviteId)}`)
  }

  previewInvite(codeOrToken: string): Promise<InvitePreviewResponse> {
    return this.request('GET', `/api/v1/invites/preview/${encodeURIComponent(codeOrToken)}`, { auth: false })
  }

  redeemInvite(req: RedeemInviteRequest): Promise<RedeemInviteResponse> {
    return this.request('POST', '/api/v1/invites/redeem', { body: req })
  }

  // --- Spaces & Conversations ---
  listSpaces(): Promise<{ items: SpaceDto[] }> {
    return this.request('GET', '/api/v1/spaces')
  }

  createSpace(req: { name: string; description?: string; icon?: string }): Promise<SpaceDto> {
    return this.request('POST', '/api/v1/spaces', { body: req })
  }

  patchSpace(spaceId: string, req: { name?: string; description?: string; icon?: string }): Promise<SpaceDto> {
    return this.request('PATCH', `/api/v1/spaces/${encodeURIComponent(spaceId)}`, { body: req })
  }

  createConversation(req: {
    kind?: ConversationKind
    title: string
    visibility?: ConversationVisibility
    space_id?: string
    topic?: string
    description?: string
    user_ids?: string[]
    companion_ids?: string[]
    allowed_companion_ids?: string[]
    companion_policy?: CompanionPolicy
  }): Promise<ConversationDto> {
    return this.request('POST', '/api/v1/conversations', { body: req })
  }

  getConversation(convId: string): Promise<ConversationDetailDto> {
    return this.request('GET', `/api/v1/conversations/${encodeURIComponent(convId)}`)
  }

  async patchConversation(convId: string, req: PatchConversationRequest): Promise<ConversationDetailDto> {
    const updated = await this.request<ConversationDetailDto>('PATCH', `/api/v1/conversations/${encodeURIComponent(convId)}`, { body: req })
    return confirmConversationPatch(convId, req, updated)
  }

  listConversationMembers(convId: string): Promise<{ items: ConversationMemberDetailDto[] }> {
    return this.request('GET', `/api/v1/conversations/${encodeURIComponent(convId)}/members`)
  }

  addConversationMembers(
    convId: string,
    req: BatchAddConversationMembersRequest,
  ): Promise<{ conversation_id: string; added: number; members: ConversationMemberDetailDto[] }> {
    return this.request('POST', `/api/v1/conversations/${encodeURIComponent(convId)}/members`, { body: req })
  }

  async removeConversationMember(
    convId: string,
    memberId: string,
    kind: ConversationMemberDetailDto['member_kind'],
  ): Promise<ConversationRemovalReceipt> {
    const ack = await this.request<ConversationRemovalReceipt>(
      'DELETE',
      `/api/v1/conversations/${encodeURIComponent(convId)}/members/${encodeURIComponent(memberId)}`,
      { query: { kind } },
    )
    if (!ack?.removed || ack.conversation_id !== convId || ack.member_id !== memberId || ack.member_kind !== kind) {
      throw new Error('Invalid membership removal receipt')
    }
    return ack
  }

  listConversationMessages(
    convId: string,
    params: { after_seq?: number; before_seq?: number; limit?: number } = {},
  ): Promise<MessagesPageResponse> {
    return this.request('GET', `/api/v1/conversations/${encodeURIComponent(convId)}/messages`, { query: params })
  }

  sendConversationMessage(
    convId: string,
    req: { body_text: string; client_msg_id?: string; thread_root_id?: string; reply_to_id?: string },
  ): Promise<MessageDto> {
    return this.request('POST', `/api/v1/conversations/${encodeURIComponent(convId)}/messages`, { body: req })
  }

  ackConversationRead(convId: string, readSeq: number): Promise<{ conversation_id: string; read_seq: number }> {
    return this.request('POST', `/api/v1/conversations/${encodeURIComponent(convId)}/read-ack`, {
      body: { read_seq: readSeq },
    })
  }

  // --- Admin Members, Policy & Admissions ---
  listAdminMembers(params: { q?: string; status?: string; role?: string } = {}): Promise<{ items: AdminMemberDto[] }> {
    return this.request('GET', '/api/v1/admin/members', { query: params })
  }

  createAdminMember(req: AdminCreateMemberRequest): Promise<AdminMemberDto> {
    return this.request('POST', '/api/v1/admin/members', { body: req })
  }

  patchAdminMember(userId: string, req: AdminPatchMemberRequest): Promise<AdminMemberDto> {
    return this.request('PATCH', `/api/v1/admin/members/${encodeURIComponent(userId)}`, { body: req })
  }

  kickMemberDevices(userId: string): Promise<KickDevicesResponse> {
    return this.request('POST', `/api/v1/admin/members/${encodeURIComponent(userId)}/kick-devices`)
  }

  getRegistrationPolicy(): Promise<{ policy: RegistrationPolicy; updated_at: number }> {
    return this.request('GET', '/api/v1/admin/registration-policy')
  }

  setRegistrationPolicy(policy: RegistrationPolicy): Promise<{ policy: RegistrationPolicy; updated_at: number }> {
    return this.request('PUT', '/api/v1/admin/registration-policy', { body: { policy } })
  }

  listAdmissions(status?: AdmissionStatus | 'all'): Promise<{ items: AdmissionDto[] }> {
    return this.request('GET', '/api/v1/admin/admissions', { query: { status } })
  }

  approveAdmission(id: string, req: { role?: string; reason?: string } = {}): Promise<AdmissionDto> {
    return this.request('POST', `/api/v1/admin/admissions/${encodeURIComponent(id)}/approve`, { body: req })
  }

  rejectAdmission(id: string, req: { reason?: string } = {}): Promise<AdmissionDto> {
    return this.request('POST', `/api/v1/admin/admissions/${encodeURIComponent(id)}/reject`, { body: req })
  }

  // --- Admin Spaces & Conversations ---
  listAdminSpaces(): Promise<{ items: SpaceDto[] }> {
    return this.request('GET', '/api/v1/admin/spaces')
  }

  archiveAdminSpace(spaceId: string, archived = true): Promise<SpaceDto> {
    return this.request('POST', `/api/v1/admin/spaces/${encodeURIComponent(spaceId)}/archive`, {
      body: { archived },
    })
  }

  transferAdminSpace(spaceId: string, newOwnerUserId: string): Promise<SpaceDto> {
    return this.request('POST', `/api/v1/admin/spaces/${encodeURIComponent(spaceId)}/transfer`, {
      body: { new_owner_user_id: newOwnerUserId },
    })
  }

  listAdminConversations(): Promise<{ items: AdminConversationDto[] }> {
    return this.request('GET', '/api/v1/admin/conversations')
  }

  // --- RBAC Matrix & NL Compiler ---
  listRoles(): Promise<RoleListResponse> {
    return this.request('GET', '/api/v1/roles')
  }

  createRole(req: CreateRoleRequest): Promise<RoleTagDto> {
    return this.request('POST', '/api/v1/roles', { body: req })
  }

  patchRole(roleId: string, req: PatchRoleRequest): Promise<RoleTagDto> {
    return this.request('PATCH', `/api/v1/roles/${encodeURIComponent(roleId)}`, { body: req })
  }

  deleteRole(roleId: string): Promise<DeleteResult> {
    return this.request('DELETE', `/api/v1/roles/${encodeURIComponent(roleId)}`)
  }

  assignMemberRoles(userId: string, roleIds: string[]): Promise<{ user_id: string; role_ids: string[] }> {
    return this.request('PUT', `/api/v1/members/${encodeURIComponent(userId)}/roles`, {
      body: { role_ids: roleIds },
    })
  }

  getRbacMatrix(): Promise<RbacMatrixResponse> {
    return this.request('GET', '/api/v1/admin/rbac/matrix')
  }

  saveRbacMatrix(req: PutRbacMatrixRequest): Promise<RbacMatrixResponse> {
    return this.request('PUT', '/api/v1/admin/rbac/matrix', { body: req })
  }

  compileNlPermissions(req: CompileNlPermissionsRequest): Promise<CompileNlPermissionsResponse> {
    return this.request('POST', '/api/v1/permissions/compile-nl', { body: req })
  }

  compileAndApplyNlPermissions(req: CompileNlApplyRequest): Promise<CompileNlApplyResponse> {
    return this.request('POST', '/api/v1/permissions/compile-nl/apply', { body: req })
  }
}

export function createSocialAdminClient(config: SocialAdminClientConfig = {}): SocialAdminClient {
  return new SocialAdminClient(config)
}
