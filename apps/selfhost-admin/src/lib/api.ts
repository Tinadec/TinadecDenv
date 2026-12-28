import { createRestClient, DenvApiError } from '@denv/ui-core/adapter'
import { confirmConversationPatch, confirmGuestVisibility, type ConversationDetailDto, type PatchConversationRequest } from '@denv/ui-core/socialAdminClient'
import type {
  AgentProfilesListResponse,
  AuthResponse,
  BaseRole,
  ChannelGetResponse,
  ChannelPatchRequest,
  ChannelPatchResponse,
  CompileNlPermissionsRequest,
  CompileNlPermissionsResponse,
  ConversationsListResponse,
  CreateInviteRequest,
  CreateRoleRequest,
  DeleteResult,
  EffectivePolicy,
  EmailInboundMode,
  EmailSettingsRequest,
  EmailSettingsResponse,
  GuestVisibilityDto,
  HostMode,
  ImportLicenseRequest,
  ImportLicenseResponse,
  InviteResponse,
  JwksResponse,
  LoginRequest,
  PatchRoleRequest,
  PermissionGrantDto,
  PermissionGrantsResponse,
  PermissionTargetType,
  ProblemDetails,
  PutPermissionGrantsRequest,
  RoleListResponse,
  RolePermissions,
  RoleTagDto,
  SetupActivateRequest,
  SetupActivateResponse,
  SetupStatusResponse,
  WorkerDevicesListResponse,
  WorkMilestonesListResponse,
  WorkViewsQueryResponse,
} from '@denv/ui-core/generated/contracts.gen'

export { DenvApiError }

export type RegistrationPolicyMode = 'open' | 'invite_only' | 'approval_required'
export type MemberAccountStatus = 'active' | 'suspended'
export type CompanionPolicyMode = 'all' | 'allowlist' | 'none'
export type RecruitmentMode = 'auto_notify' | 'require_approval' | 'disabled'
export type StorageBackendKind = 'local' | 's3' | 'custom_http'
export type StorageTransferMode = 'server_only' | 'auto' | 'direct_prefer'
export type S3ReadMode = 'proxy' | 'presigned' | 'public'
export type CustomHttpMethod = 'POST' | 'PUT'

export interface AdminStorageLocalConfig {
  root_dir: string
  max_upload_mb: number
}

export interface AdminStorageS3Config {
  provider_preset: string
  endpoint: string
  region: string
  bucket: string
  access_key: string
  has_access_key?: boolean
  secret_key?: string
  has_secret_key?: boolean
  secret_key_masked?: string
  force_path_style: boolean
  key_prefix: string
  public_base_url: string
  read_mode: S3ReadMode
  presign_ttl_seconds: number
}

export interface AdminStorageCustomHttpConfig {
  upload_url: string
  method: CustomHttpMethod
  file_field: string
  auth_header_name: string
  auth_header_value?: string
  has_auth_header_value?: boolean
  auth_header_value_masked?: string
  extra_fields: Record<string, string>
  response_url_path: string
  timeout_seconds: number
}

export interface AdminStorageConfig {
  backend: StorageBackendKind
  transfer_mode?: StorageTransferMode
  direct_threshold_mb?: number
  local: AdminStorageLocalConfig
  s3: AdminStorageS3Config
  custom_http: AdminStorageCustomHttpConfig
  updated_at?: number
}

export type StorageConfigResponse = AdminStorageConfig
export type StorageConfigUpdateRequest = AdminStorageConfig

export interface AdminStorageTestResponse {
  ok: boolean
  backend: StorageBackendKind
  latency_ms?: number
  message?: string
  error?: string
}

export interface AdminOidcProviderItem {
  name: string
  display_name: string
  issuer: string
  authorize_url?: string
  token_url?: string
  jwks_url?: string
  discovery_url?: string
  client_id: string
  client_secret?: string
  has_client_secret?: boolean
  client_secret_masked?: string
  redirect_uri?: string
  scopes?: string[]
  token_format?: string
  enabled: boolean
}

export interface AdminConnectorBindingItem {
  id: string
  kind?: string
  conversation_id: string
  external_channel_id: string
  sync_mode?: string
  enabled: boolean
  has_credentials?: boolean
  credentials_masked?: Record<string, string>
  webhook_url?: string
  updated_at?: number
}

export interface AdminConnectorGroupItem {
  kind: string
  label: string
  enabled: boolean
  configured: boolean
  bindings_count: number
  bindings: AdminConnectorBindingItem[]
}

export interface AdminScmConnectionItem {
  id: string
  provider: string
  base_url?: string
  repo_full_name: string
  has_access_token?: boolean
  access_token_masked?: string
  has_webhook_secret?: boolean
  webhook_secret_masked?: string
  webhook_url?: string
  sync_issues: boolean
  sync_prs: boolean
  updated_at?: number
}

export interface AdminIntegrationsSummary {
  oidc: {
    enabled: boolean
    providers: AdminOidcProviderItem[]
  }
  connectors: AdminConnectorGroupItem[]
  scm: {
    enabled: boolean
    connections: AdminScmConnectionItem[]
  }
}

export interface PutAdminOidcRequest {
  enabled: boolean
  providers: AdminOidcProviderItem[]
}

export interface PutAdminConnectorRequest {
  id?: string
  conversation_id: string
  external_channel_id: string
  sync_mode?: string
  enabled: boolean
  credentials?: Record<string, string>
  delete?: boolean
}

export type RtcProviderKind = 'builtin_pion' | 'livekit' | 'external_sfu'
export type RtcTestTarget = 'all' | 'provider' | 'livekit' | 'external_sfu' | 'turn' | 'llm' | 'stt'

export interface AdminDerpServerConfig {
  region_id: number
  region_code: string
  region_name: string
  host_name: string
  port: number
  stun_port: number
  url: string
}

export interface AdminRtcAiNotesConfig {
  enabled: boolean
  llm_base_url: string
  llm_api_key?: string
  has_llm_api_key?: boolean
  llm_api_key_masked?: string
  llm_model: string
  llm_timeout_seconds: number
  office_bridge_enabled: boolean
  office_companion_id: string
  stt_base_url: string
  stt_api_key?: string
  has_stt_api_key?: boolean
  stt_api_key_masked?: string
  stt_model: string
  stt_timeout_seconds: number
  stt_max_audio_mb: number
}

export interface AdminRtcConfig {
  provider: RtcProviderKind
  stun_servers: string[]
  turn_urls: string[]
  turn_shared_secret?: string
  has_turn_shared_secret?: boolean
  turn_shared_secret_masked?: string
  turn_credential_ttl_seconds: number
  nat_1to1_ips: string[]
  derp_servers: AdminDerpServerConfig[]
  livekit_url: string
  livekit_api_key: string
  livekit_api_secret?: string
  has_livekit_api_secret?: boolean
  livekit_api_secret_masked?: string
  livekit_token_ttl_seconds: number
  external_sfu_url: string
  external_sfu_api_key: string
  external_sfu_signing_secret?: string
  has_external_sfu_signing_secret?: boolean
  external_sfu_signing_secret_masked?: string
  external_sfu_token_ttl_seconds: number
  ai_notes: AdminRtcAiNotesConfig
  clear_secrets?: string[]
  updated_at?: number
}

export interface AdminRtcTestCheck {
  target: string
  ok: boolean
  latency_ms: number
  message: string
  error?: string
}

export interface AdminRtcTestResponse {
  ok: boolean
  provider: string
  checks: AdminRtcTestCheck[]
}

export interface AdminAuditLogItem {
  id: string
  seq: number
  service_instance_id?: string
  channel_id?: string
  actor_user_id?: string
  actor_handle?: string
  actor_ip?: string
  action: string
  resource_type?: string
  resource_id?: string
  status: string
  request_id?: string
  metadata_json?: string
  prev_hash?: string
  entry_hash: string
  created_at: number
}

export interface AdminAuditLogsResponse {
  items: AdminAuditLogItem[]
  total: number
  limit: number
  offset: number
  chain_valid: boolean
  chain_checked_count: number
  chain_broken_at_seq?: number | null
}

export interface AdminAuditLogFilters {
  action?: string
  actor_user_id?: string
  resource_type?: string
  from?: number
  to?: number
  limit?: number
  offset?: number
}

export interface AdminBackupItem {
  name: string
  backup_id: string
  created_at: number
  size_bytes: number
  schema_version?: string | number
  app_version?: string
  db_sha256: string
  max_message_seq: number
  blob_count: number
  missing_blobs_count: number
  warnings?: string[]
}

export interface AdminBackupsListResponse {
  retention: number
  backups: AdminBackupItem[]
}

export interface AdminBackupRunResponse {
  backup: AdminBackupItem
  manifest?: Record<string, unknown>
}

export interface AdminLinkUnfurlConfig {
  enabled: boolean
  updated_at?: number
}

export interface BinaryDownloadResult {
  blob: Blob
  filename: string
  contentType: string
}

export interface PutAdminScmRequest {
  id?: string
  provider: string
  base_url?: string
  repo_full_name: string
  access_token?: string
  webhook_secret?: string
  sync_issues: boolean
  sync_prs: boolean
  delete?: boolean
}

export interface HealthResponse {
  status: string
  service: string
  mode: HostMode
  time: number
  server_version?: string
  protocol_version?: string | number
}

export interface ExtendedSetupStatusResponse extends SetupStatusResponse {
  workspace_name?: string
  registration_policy?: RegistrationPolicyMode
}

export interface SetupInitRequest {
  workspace_name: string
  description?: string
  admin_handle: string
  admin_email: string
  admin_password: string
  admin_display_name?: string
  registration_policy?: RegistrationPolicyMode
  device_id?: string
  device_name?: string
  client_kind?: string
}

export interface SetupInitResponse {
  access_token: string
  refresh_token: string
  expires_in: number
  user: {
    id: string
    handle: string
    email?: string
    display_name: string
  }
  channel: {
    id: string
    name: string
    description?: string
  }
  space?: AdminSpaceItem
  policy?: EffectivePolicy
}

export interface AuthMeResponse {
  user: {
    id: string
    handle: string
    email?: string
    display_name: string
    avatar_url?: string
  }
  channel_id: string
  base_role: BaseRole
  role_tag_ids: string[]
  status?: MemberAccountStatus
  channel?: {
    id: string
    name: string
  }
}

export interface AdminSessionInfo {
  authenticated: boolean
  service: string
  mode: HostMode
  channel_id: string
  user_id: string
  handle: string
  display_name: string
  base_role: BaseRole
  policy: EffectivePolicy
}

export interface AdminMemberItem {
  channel_id: string
  user_id: string
  handle: string
  email?: string
  display_name: string
  avatar_url: string
  base_role: BaseRole
  role_tag_ids: string[]
  status?: MemberAccountStatus
  online?: boolean
  active_sessions?: number
  joined_at: number
  updated_at?: number
}

export interface AdminMembersResponse {
  items: AdminMemberItem[]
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
  status?: MemberAccountStatus
  disabled?: boolean
  display_name?: string
  role_tag_ids?: string[]
}

export interface KickDevicesResponse {
  user_id: string
  revoked_sessions: number
  disconnected_ws: number
}

export interface RegistrationPolicyResponse {
  policy: RegistrationPolicyMode
  updated_at?: number
}

export interface AdmissionItem {
  id: string
  channel_id?: string
  space_id?: string
  space_name?: string
  user_id?: string
  handle: string
  email?: string
  display_name?: string
  invite_id?: string | null
  invite_code?: string | null
  requested_role?: BaseRole
  note?: string
  status: 'pending' | 'approved' | 'rejected'
  decided_by?: string | null
  decision_reason?: string | null
  decided_at?: number | null
  created_at: number
}

export interface AdmissionsListResponse {
  items: AdmissionItem[]
}

export interface InviteRedemptionItem {
  id?: string
  invite_id?: string
  channel_id?: string
  user_id?: string
  user_handle?: string
  user_display_name?: string
  status?: 'joined' | 'pending_approval' | 'approved' | 'rejected' | string
  admission_id?: string | null
  redeemed_at?: number
}

export interface SocialInviteItem {
  id: string
  channel_id: string
  space_id?: string
  space_name?: string
  token: string
  code: string
  invite_url: string
  default_role: BaseRole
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
  redemptions?: InviteRedemptionItem[]
}

export interface CreateSocialInviteRequest {
  space_id?: string
  expires_in_hours?: number
  max_uses?: number
  default_role?: 'member' | 'guest' | 'admin'
  require_approval?: boolean
  label?: string
}

export interface SocialInvitesListResponse {
  items: SocialInviteItem[]
}

export interface AdminSpaceItem {
  id: string
  channel_id: string
  name: string
  description?: string
  icon?: string
  owner_user_id: string
  owner_name?: string
  member_count: number
  conversation_count: number
  archived: boolean
  archived_at?: number | null
  created_at: number
  updated_at?: number
}

export interface AdminSpacesListResponse {
  items: AdminSpaceItem[]
}

export interface AdminConversationItem {
  id: string
  channel_id: string
  space_id?: string
  kind: string
  title: string
  avatar_url?: string
  topic?: string
  description?: string
  visibility: string
  member_count: number
  companion_count: number
  allowed_companion_ids?: string[]
  companion_policy?: CompanionPolicyMode
  archived?: boolean
  last_seq?: number
  last_message_at?: number | null
  created_by?: string
  created_at: number
  updated_at?: number
}

export interface AdminConversationsListResponse {
  items: AdminConversationItem[]
}



export type RolePermissionBranch = keyof RolePermissions

export interface RbacCatalogEntry {
  branch: RolePermissionBranch
  key: string
  label: string
}

export interface RbacMatrixResponse {
  roles: RoleTagDto[]
  catalog: RbacCatalogEntry[]
  grants?: PermissionGrantDto[]
}

export interface PutRbacMatrixRequest {
  roles: Array<{
    id: string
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

export interface SyncedCompanionDto {
  companion_id: string
  node_id: string
  node_name?: string
  host_label?: string
  space_id?: string
  name: string
  avatar?: string
  role_summary?: string
  capabilities: string[]
  online: boolean
  paused: boolean
  recruitment_mode: RecruitmentMode
  sync_enabled: boolean
  updated_at: number
}

export interface OfficeNodeDto {
  node_id: string
  node_name: string
  host_label?: string
  gateway_url?: string
  space_id?: string
  online: boolean
  paused: boolean
  version?: string
  last_seen_at?: number | null
  created_at: number
  synced_companion_count: number
  companions?: SyncedCompanionDto[]
}

export interface OfficeNodesListResponse {
  items: OfficeNodeDto[]
}

export interface SyncedCompanionsListResponse {
  items: SyncedCompanionDto[]
}

export interface CreateOfficePairingCodeRequest {
  space_id?: string
  label?: string
  ttl_seconds?: number
}

export interface OfficePairingCodeResponse {
  code: string
  space_id?: string
  server_url: string
  ws_url: string
  expires_at: number
  created_at: number
}

export interface AdminDiagnosticsResponse {
  status: string
  service: string
  mode: HostMode
  issuer_url: string
  server_time: number
  channel_id: string
  instance_pubkey_hex: string
  ticket_auth: {
    official_jwks_enabled: boolean
    cached_key_count: number
    allow_local_auth: boolean
  }
  policy: EffectivePolicy
  counts: {
    members: number
    members_by_role: Record<string, number>
    workers_total: number
    workers_online: number
    agents: number
    conversations: number
  }
}

export interface EmailSettingsSummary {
  configured: boolean
  smtp_host?: string
  smtp_port?: number
  smtp_user?: string
  has_smtp_password: boolean
  from_address?: string
  use_tls: boolean
  inbound_mode: EmailInboundMode
  imap_host?: string
  imap_port?: number
  imap_user?: string
  has_imap_password: boolean
  has_webhook_secret: boolean
  updated_at?: number
}

export interface HeartbeatSyncResponse {
  synced: boolean
  policy: EffectivePolicy
}

export interface OfficeBridgeSseEvent {
  event: string
  data: unknown
}

export interface OfficeEventsTicketResponse {
  ticket: string
  expires_at?: number
}

export interface SubscribeOfficeEventsOptions {
  spaceId?: string
  onEvent: (ev: OfficeBridgeSseEvent) => void
  onOpen?: () => void
  onError?: (err: unknown) => void
  onClose?: () => void
}


export interface SelfhostAdminApiConfig {
  baseUrl?: string
  getAccessToken: () => string | null
  onUnauthorized?: (error: DenvApiError) => void
  fetchImpl?: typeof fetch
}

export function createSelfhostAdminApi(config: SelfhostAdminApiConfig) {
  const baseUrl = (config.baseUrl ?? '').replace(/\/$/, '')
  const doFetch = config.fetchImpl ?? globalThis.fetch

  const rest = createRestClient({
    baseUrl,
    getAccessToken: config.getAccessToken,
    onUnauthorized: config.onUnauthorized,
    fetchImpl: doFetch,
  })

  async function requestRaw<TResponse>(
    method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE',
    path: string,
    opts: { body?: unknown; tokenOverride?: string } = {},
  ): Promise<TResponse> {
    const headers: Record<string, string> = { Accept: 'application/json' }
    const token = opts.tokenOverride ?? config.getAccessToken()
    if (token) headers.Authorization = `Bearer ${token}`
    if (opts.body !== undefined) headers['Content-Type'] = 'application/json'

    const response = await doFetch(`${baseUrl}${path}`, {
      method,
      headers,
      body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
    })

    if (!response.ok) {
      let problem: ProblemDetails | null = null
      try {
        problem = (await response.json()) as ProblemDetails
      } catch {
        problem = null
      }
      const err = new DenvApiError(
        problem?.message ?? `${method} ${path} failed with ${response.status}`,
        response.status,
        problem,
      )
      if (response.status === 401 && opts.tokenOverride === undefined) {
        config.onUnauthorized?.(err)
      }
      throw err
    }

    if (response.status === 204) return undefined as TResponse
    const text = await response.text()
    return (text === '' ? undefined : JSON.parse(text)) as TResponse
  }

  function qs(params: Record<string, string | boolean | undefined>): string {
    const sp = new URLSearchParams()
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== '') sp.set(k, String(v))
    }
    const out = sp.toString()
    return out ? `?${out}` : ''
  }

  async function patchConversation(id: string, body: PatchConversationRequest) {
    const updated = await requestRaw<ConversationDetailDto>(
      'PATCH', `/api/v1/conversations/${encodeURIComponent(id)}`, { body },
    )
    return confirmConversationPatch(id, body, updated)
  }

  return {
    // Health & Auth
    getHealth: () => requestRaw<HealthResponse>('GET', '/api/v1/health'),
    getJwks: () => rest.call<JwksResponse>('AuthJwks'),
    login: (body: LoginRequest) => rest.call<AuthResponse, LoginRequest>('AuthLogin', { body }),
    refreshAuthToken: (refreshToken: string) =>
      requestRaw<AuthResponse>('POST', '/api/v1/auth/refresh', {
        body: { refresh_token: refreshToken },
        tokenOverride: '',
      }),
    logout: (opts?: { refreshToken?: string | null; tokenOverride?: string }) =>
      requestRaw<{ revoked?: boolean }>('POST', '/api/v1/auth/logout', {
        body: opts?.refreshToken ? { refresh_token: opts.refreshToken } : {},
        tokenOverride: opts?.tokenOverride,
      }),
    getAuthMe: (tokenOverride?: string) =>
      requestRaw<AuthMeResponse>('GET', '/api/v1/auth/me', { tokenOverride }),
    getAdminSession: (tokenOverride?: string) =>
      requestRaw<AdminSessionInfo>('GET', '/api/v1/admin/session', { tokenOverride }),

    // Setup Wizard
    getSetupStatus: () => requestRaw<ExtendedSetupStatusResponse>('GET', '/api/v1/setup/status'),
    initSelfhostSetup: (body: SetupInitRequest) =>
      requestRaw<SetupInitResponse>('POST', '/api/v1/setup/init', { body }),
    activateSetup: (body: SetupActivateRequest, ownerToken?: string) =>
      ownerToken
        ? requestRaw<SetupActivateResponse>('POST', '/api/v1/setup/activate', {
            body,
            tokenOverride: ownerToken,
          })
        : rest.call<SetupActivateResponse, SetupActivateRequest>('SetupActivate', { body }),

    // Channel & License
    getChannel: () => rest.call<ChannelGetResponse>('ChannelGet'),
    patchChannel: (body: ChannelPatchRequest) =>
      rest.call<ChannelPatchResponse, ChannelPatchRequest>('ChannelPatch', { body }),
    importLicense: (body: ImportLicenseRequest) =>
      rest.call<ImportLicenseResponse, ImportLicenseRequest>('ChannelLicenseImport', { body }),
    heartbeatSync: () => requestRaw<HeartbeatSyncResponse>('POST', '/api/v1/license/heartbeat-sync'),
    createInvite: (body: CreateInviteRequest) =>
      rest.call<InviteResponse, CreateInviteRequest>('ChannelInvitesCreate', { body }),

    // Module 1: Members & Admissions
    listMembers: (filters?: { q?: string; status?: string; role?: string }) =>
      requestRaw<AdminMembersResponse>(
        'GET',
        `/api/v1/admin/members${qs({ q: filters?.q, status: filters?.status, role: filters?.role })}`,
      ),
    createMember: (body: AdminCreateMemberRequest) =>
      requestRaw<AdminMemberItem>('POST', '/api/v1/admin/members', { body }),
    patchMember: (userId: string, body: AdminPatchMemberRequest) =>
      requestRaw<AdminMemberItem>('PATCH', `/api/v1/admin/members/${encodeURIComponent(userId)}`, {
        body,
      }),
    kickMemberDevices: (userId: string) =>
      requestRaw<KickDevicesResponse>(
        'POST',
        `/api/v1/admin/members/${encodeURIComponent(userId)}/kick-devices`,
      ),
    assignMemberRoles: (userId: string, roleIds: string[]) =>
      requestRaw<{ user_id: string; role_ids: string[] }>(
        'PUT',
        `/api/v1/members/${encodeURIComponent(userId)}/roles`,
        { body: { role_ids: roleIds } },
      ),
    getRegistrationPolicy: () =>
      requestRaw<RegistrationPolicyResponse>('GET', '/api/v1/admin/registration-policy'),
    putRegistrationPolicy: (policy: RegistrationPolicyMode) =>
      requestRaw<RegistrationPolicyResponse>('PUT', '/api/v1/admin/registration-policy', {
        body: { policy },
      }),
    listAdmissions: (status?: string) =>
      requestRaw<AdmissionsListResponse>('GET', `/api/v1/admin/admissions${qs({ status })}`),
    approveAdmission: (id: string, body?: { role?: BaseRole; reason?: string }) =>
      requestRaw<AdmissionItem>(
        'POST',
        `/api/v1/admin/admissions/${encodeURIComponent(id)}/approve`,
        { body: body ?? {} },
      ),
    rejectAdmission: (id: string, body?: { reason?: string }) =>
      requestRaw<AdmissionItem>(
        'POST',
        `/api/v1/admin/admissions/${encodeURIComponent(id)}/reject`,
        { body: body ?? {} },
      ),

    // Module 2: Invites & 6-Digit Codes
    listSocialInvites: (spaceId?: string) =>
      requestRaw<SocialInvitesListResponse>('GET', `/api/v1/invites${qs({ space_id: spaceId })}`),
    createSocialInvite: (body: CreateSocialInviteRequest) =>
      requestRaw<SocialInviteItem>('POST', '/api/v1/invites', { body }),
    revokeSocialInvite: (id: string) =>
      requestRaw<{ revoked: boolean; id: string; revoked_at?: number }>(
        'DELETE',
        `/api/v1/invites/${encodeURIComponent(id)}`,
      ),

    // Module 3: Spaces & Groups
    listAdminSpaces: () => requestRaw<AdminSpacesListResponse>('GET', '/api/v1/admin/spaces'),
    createSpace: (body: { name: string; description?: string; icon?: string }) =>
      requestRaw<AdminSpaceItem>('POST', '/api/v1/spaces', { body }),
    archiveSpace: (id: string, archived = true) =>
      requestRaw<AdminSpaceItem>('POST', `/api/v1/admin/spaces/${encodeURIComponent(id)}/archive`, {
        body: { archived },
      }),
    transferSpaceOwner: (id: string, newOwnerUserId: string) =>
      requestRaw<AdminSpaceItem>(
        'POST',
        `/api/v1/admin/spaces/${encodeURIComponent(id)}/transfer`,
        { body: { new_owner_user_id: newOwnerUserId } },
      ),
    listAdminConversations: () =>
      requestRaw<AdminConversationsListResponse>('GET', '/api/v1/admin/conversations'),
    patchConversation,
    archiveConversation: (id: string, archived: boolean) => patchConversation(id, { archived }),

    // Module 4: Roles, RBAC Matrix & NL Permission Compiler
    listRoles: () => rest.call<RoleListResponse>('RolesList'),
    createRole: (body: CreateRoleRequest) =>
      rest.call<RoleTagDto, CreateRoleRequest>('RolesCreate', { body }),
    patchRole: (id: string, body: PatchRoleRequest) =>
      rest.call<RoleTagDto, PatchRoleRequest>('RolesPatch', { path: { id }, body }),
    deleteRole: (id: string) =>
      requestRaw<{ deleted?: boolean; ok?: boolean; id?: string }>(
        'DELETE',
        `/api/v1/roles/${encodeURIComponent(id)}`,
      ),
    getRbacMatrix: () => requestRaw<RbacMatrixResponse>('GET', '/api/v1/admin/rbac/matrix'),
    putRbacMatrix: (body: PutRbacMatrixRequest) =>
      requestRaw<RbacMatrixResponse>('PUT', '/api/v1/admin/rbac/matrix', { body }),
    compileNlPermissions: (body: CompileNlPermissionsRequest) =>
      requestRaw<CompileNlPermissionsResponse>('POST', '/api/v1/permissions/compile-nl', { body }),
    applyNlPermissions: (body: CompileNlApplyRequest) =>
      requestRaw<CompileNlApplyResponse>('POST', '/api/v1/permissions/compile-nl/apply', { body }),
    listPermissionGrants: (targetType?: PermissionTargetType, targetId?: string) =>
      requestRaw<PermissionGrantsResponse>(
        'GET',
        `/api/v1/permissions/grants${qs({ target_type: targetType, target_id: targetId })}`,
      ),
    putPermissionGrants: (body: PutPermissionGrantsRequest) =>
      requestRaw<PermissionGrantsResponse>('PUT', '/api/v1/permissions/grants', { body }),

    // Module 5: Bound Office Nodes & Synced Companions
    createOfficePairingCode: (body?: CreateOfficePairingCodeRequest) =>
      requestRaw<OfficePairingCodeResponse>('POST', '/api/v1/admin/office-bridge/pairing-codes', {
        body: body ?? {},
      }),
    listAdminOfficeNodes: () =>
      requestRaw<OfficeNodesListResponse>('GET', '/api/v1/admin/office-bridge/nodes'),
    listSyncedCompanions: (filters?: {
      space_id?: string
      node_id?: string
      include_offline?: boolean
      include_disabled?: boolean
    }) =>
      requestRaw<SyncedCompanionsListResponse>(
        'GET',
        `/api/v1/office-bridge/companions${qs({
          space_id: filters?.space_id,
          node_id: filters?.node_id,
          include_offline: filters?.include_offline,
          include_disabled: filters?.include_disabled,
        })}`,
      ),
    pauseOfficeNode: (nodeId: string, paused: boolean) =>
      requestRaw<{ node: OfficeNodeDto }>(
        'POST',
        `/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}/pause`,
        { body: { paused } },
      ),
    unbindOfficeNode: (nodeId: string) =>
      requestRaw<{ ok: boolean; node_id: string }>(
        'DELETE',
        `/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}`,
      ),
    pauseOfficeCompanion: (nodeId: string, companionId: string, paused: boolean) =>
      requestRaw<{ companion: SyncedCompanionDto }>(
        'POST',
        `/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}/companions/${encodeURIComponent(companionId)}/pause`,
        { body: { paused } },
      ),
    createOfficeEventsTicket: () =>
      requestRaw<OfficeEventsTicketResponse>('POST', '/api/v1/office-bridge/events/ticket'),
    subscribeOfficeEvents: (opts: SubscribeOfficeEventsOptions): (() => void) => {
      const controller = new AbortController()
      const url = `${baseUrl}/api/v1/office-bridge/events${qs({ space_id: opts.spaceId })}`

      const headers: Record<string, string> = {
        Accept: 'text/event-stream',
      }
      const token = config.getAccessToken()
      if (token) {
        headers.Authorization = `Bearer ${token}`
      }

      void (async () => {
        try {
          const response = await doFetch(url, {
            method: 'GET',
            headers,
            signal: controller.signal,
          })

          if (!response.ok) {
            let problem: ProblemDetails | null = null
            try {
              problem = (await response.json()) as ProblemDetails
            } catch {
              problem = null
            }
            const err = new DenvApiError(
              problem?.message ?? `GET /api/v1/office-bridge/events failed with ${response.status}`,
              response.status,
              problem,
            )
            if (response.status === 401) {
              config.onUnauthorized?.(err)
            }
            opts.onError?.(err)
            return
          }

          opts.onOpen?.()
          const reader = response.body?.getReader()
          if (!reader) {
            opts.onClose?.()
            return
          }

          const decoder = new TextDecoder()
          let buffer = ''

          while (!controller.signal.aborted) {
            const { value, done } = await reader.read()
            if (done) break
            buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n')

            let sepIdx = buffer.indexOf('\n\n')
            while (sepIdx !== -1) {
              const block = buffer.slice(0, sepIdx)
              buffer = buffer.slice(sepIdx + 2)
              sepIdx = buffer.indexOf('\n\n')

              if (!block.trim()) continue
              let eventName = 'message'
              const dataLines: string[] = []
              for (const rawLine of block.split('\n')) {
                if (rawLine.startsWith(':')) continue
                if (rawLine.startsWith('event:')) {
                  eventName = rawLine.slice(6).trim() || 'message'
                } else if (rawLine.startsWith('data:')) {
                  dataLines.push(rawLine.slice(5).trimStart())
                }
              }
              if (dataLines.length === 0) continue
              const rawData = dataLines.join('\n')
              let parsed: unknown = rawData
              try {
                parsed = JSON.parse(rawData)
              } catch {
                // Keep raw string payload when not JSON
              }
              opts.onEvent({ event: eventName, data: parsed })
            }
          }
          opts.onClose?.()
        } catch (err) {
          if (controller.signal.aborted) return
          opts.onError?.(err)
        }
      })()

      return () => {
        controller.abort()
      }
    },

    // Guest Visibility (Visual Picker)
    listConversations: () => rest.call<ConversationsListResponse>('ConversationsList'),
    queryWorkViews: () => rest.call<WorkViewsQueryResponse>('WorkViewsQuery'),
    listMilestones: () => rest.call<WorkMilestonesListResponse>('WorkMilestonesList'),
    getGuestVisibility: async (userId: string) => {
      const saved = await requestRaw<GuestVisibilityDto>('GET', `/api/v1/guests/${encodeURIComponent(userId)}/visibility`)
      return confirmGuestVisibility(userId, saved)
    },
    putGuestVisibility: async (userId: string, body: GuestVisibilityDto) => {
      const saved = await rest.call<GuestVisibilityDto, GuestVisibilityDto>('GuestVisibilityPut', { path: { userId }, body })
      return confirmGuestVisibility(userId, saved, body)
    },

    // Mail Gateway
    getEmailSettings: () => requestRaw<EmailSettingsSummary>('GET', '/api/v1/admin/email-settings'),
    putEmailSettings: (body: EmailSettingsRequest) =>
      rest.call<EmailSettingsResponse, EmailSettingsRequest>('SettingsEmailPut', { body }),

    // Storage Backend (Local / S3 / Custom HTTP Image Host)
    getStorageConfig: () => requestRaw<AdminStorageConfig>('GET', '/api/v1/admin/storage'),
    putStorageConfig: (body: AdminStorageConfig) =>
      requestRaw<AdminStorageConfig>('PUT', '/api/v1/admin/storage', { body }),
    testStorageConfig: (body?: Partial<AdminStorageConfig>) =>
      requestRaw<AdminStorageTestResponse>('POST', '/api/v1/admin/storage/test', {
        body: body ?? {},
      }),

    // RTC Provider, STUN/TURN/DERP Relay & AI Meeting Notes
    getRtcConfig: () => requestRaw<AdminRtcConfig>('GET', '/api/v1/admin/rtc'),
    putRtcConfig: (body: AdminRtcConfig) =>
      requestRaw<AdminRtcConfig>('PUT', '/api/v1/admin/rtc', { body }),
    testRtcConfig: (body?: { target?: RtcTestTarget; config?: Partial<AdminRtcConfig> }) =>
      requestRaw<AdminRtcTestResponse>('POST', '/api/v1/admin/rtc/test', {
        body: body ?? {},
      }),

    // Enterprise Integrations (OIDC / IM Connectors / SCM)
    getIntegrationsSummary: () =>
      requestRaw<AdminIntegrationsSummary>('GET', '/api/v1/admin/integrations/summary'),
    putIntegrationsOidc: (body: PutAdminOidcRequest) =>
      requestRaw<AdminIntegrationsSummary['oidc']>('PUT', '/api/v1/admin/integrations/oidc', {
        body,
      }),
    putIntegrationsConnector: async (kind: string, body: PutAdminConnectorRequest) => {
      const { binding, connector } = await requestRaw<{
        binding: AdminConnectorBindingItem | null
        connector: AdminConnectorGroupItem
      }>('PUT', `/api/v1/admin/integrations/connectors/${encodeURIComponent(kind)}`, { body })
      if (connector?.kind !== kind || !Array.isArray(connector.bindings)) {
        throw new Error('未收到对应平台的绑定列表，请刷新后核对。')
      }
      const row = connector.bindings.find((item) => item.id === (body.id ?? binding?.id))
      if (body.delete ? !body.id || binding !== null || row :
        !binding?.id || !row || binding.id !== row.id || row.conversation_id !== body.conversation_id ||
        row.external_channel_id !== body.external_channel_id || row.enabled !== body.enabled ||
        (body.sync_mode !== undefined && row.sync_mode !== body.sync_mode)) {
        throw new Error('未能确认该频道绑定的变更，请刷新后核对。')
      }
      return connector
    },
    putIntegrationsScm: async (body: PutAdminScmRequest) => {
      const { connection, scm } = await requestRaw<{
        connection: AdminScmConnectionItem | null
        scm: AdminIntegrationsSummary['scm']
      }>('PUT', '/api/v1/admin/integrations/scm', { body })
      if (!Array.isArray(scm?.connections)) throw new Error('未收到代码仓连接列表，请刷新后核对。')
      const row = scm.connections.find((item) => item.id === (body.id ?? connection?.id))
      if (body.delete ? !body.id || connection !== null || row :
        !connection?.id || !row || connection.id !== row.id || row.provider !== body.provider ||
        row.repo_full_name !== body.repo_full_name || (body.base_url && row.base_url !== body.base_url) ||
        row.sync_issues !== body.sync_issues || row.sync_prs !== body.sync_prs) {
        throw new Error('未能确认该代码仓连接的变更，请刷新后核对。')
      }
      return scm
    },

    // Diagnostics & Workers
    getDiagnostics: () => requestRaw<AdminDiagnosticsResponse>('GET', '/api/v1/admin/diagnostics'),
    listDevices: () => rest.call<WorkerDevicesListResponse>('DevicesList'),
    deleteDevice: (id: string) => rest.call<DeleteResult>('DevicesDelete', { path: { id } }),
    listAgents: () => rest.call<AgentProfilesListResponse>('AgentsList'),

    // Pillar 3.2: Link Unfurl Admin Master Toggle
    getLinkUnfurlConfig: () => requestRaw<AdminLinkUnfurlConfig>('GET', '/api/v1/admin/link-unfurl'),
    putLinkUnfurlConfig: (enabled: boolean) =>
      requestRaw<AdminLinkUnfurlConfig>('PUT', '/api/v1/admin/link-unfurl', {
        body: { enabled },
      }),

    // Pillar 7.3: Hash-Chained Selfhost Audit Logs & Formula-Safe CSV Export
    listAuditLogs: (filters?: AdminAuditLogFilters) =>
      requestRaw<AdminAuditLogsResponse>(
        'GET',
        `/api/v1/admin/audit-logs${qs({
          action: filters?.action,
          actor_user_id: filters?.actor_user_id,
          resource_type: filters?.resource_type,
          from: filters?.from !== undefined ? String(filters.from) : undefined,
          to: filters?.to !== undefined ? String(filters.to) : undefined,
          limit: filters?.limit !== undefined ? String(filters.limit) : undefined,
          offset: filters?.offset !== undefined ? String(filters.offset) : undefined,
          format: 'json',
        })}`,
      ),
    exportAuditLogsCsv: async (filters?: AdminAuditLogFilters): Promise<BinaryDownloadResult> => {
      const url = `${baseUrl}/api/v1/admin/audit-logs/export${qs({
        action: filters?.action,
        actor_user_id: filters?.actor_user_id,
        resource_type: filters?.resource_type,
        from: filters?.from !== undefined ? String(filters.from) : undefined,
        to: filters?.to !== undefined ? String(filters.to) : undefined,
      })}`
      const headers: Record<string, string> = { Accept: 'text/csv, application/octet-stream' }
      const token = config.getAccessToken()
      if (token) headers.Authorization = `Bearer ${token}`

      const response = await doFetch(url, { method: 'GET', headers })
      if (!response.ok) {
        let problem: ProblemDetails | null = null
        try {
          problem = (await response.json()) as ProblemDetails
        } catch {
          problem = null
        }
        const err = new DenvApiError(
          problem?.message ?? `GET /api/v1/admin/audit-logs/export failed with ${response.status}`,
          response.status,
          problem,
        )
        if (response.status === 401) config.onUnauthorized?.(err)
        throw err
      }
      const disp = response.headers.get('Content-Disposition') ?? ''
      const match = disp.match(/filename="?([^";]+)"?/i)
      const blob = await response.blob()
      return {
        blob,
        filename: match?.[1] || `denv-audit-logs-${Date.now()}.csv`,
        contentType: response.headers.get('Content-Type') || 'text/csv; charset=utf-8',
      }
    },

    // Pillar 7.4: Consistent SQLite + Blob Hot Backup & Maintenance
    listBackups: () => requestRaw<AdminBackupsListResponse>('GET', '/api/v1/admin/backups'),
    runBackup: () => requestRaw<AdminBackupRunResponse>('POST', '/api/v1/admin/backups/run'),
    downloadBackupArchive: async (name: string): Promise<BinaryDownloadResult> => {
      const url = `${baseUrl}/api/v1/admin/backups/${encodeURIComponent(name)}/download`
      const headers: Record<string, string> = { Accept: 'application/gzip, application/octet-stream' }
      const token = config.getAccessToken()
      if (token) headers.Authorization = `Bearer ${token}`

      const response = await doFetch(url, { method: 'GET', headers })
      if (!response.ok) {
        let problem: ProblemDetails | null = null
        try {
          problem = (await response.json()) as ProblemDetails
        } catch {
          problem = null
        }
        const err = new DenvApiError(
          problem?.message ?? `GET /api/v1/admin/backups/${name}/download failed with ${response.status}`,
          response.status,
          problem,
        )
        if (response.status === 401) config.onUnauthorized?.(err)
        throw err
      }
      const disp = response.headers.get('Content-Disposition') ?? ''
      const match = disp.match(/filename="?([^";]+)"?/i)
      const blob = await response.blob()
      return {
        blob,
        filename: match?.[1] || name,
        contentType: response.headers.get('Content-Type') || 'application/gzip',
      }
    },
  }
}

export type SelfhostAdminApi = ReturnType<typeof createSelfhostAdminApi>

export function formatApiError(err: unknown): string {
  if (err instanceof DenvApiError) {
    return `${err.message} (${err.code}, HTTP ${err.status})`
  }
  if (err instanceof Error) return err.message
  return String(err)
}
