import { session } from './client'

async function fetchJSON<T = unknown>(path: string, init: RequestInit = {}): Promise<T> {
  const base = (session.baseUrl || '').replace(/\/$/, '')
  const bearer = session.accessToken
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
    ...(init.headers as Record<string, string> | undefined),
  }
  if (bearer) headers.Authorization = `Bearer ${bearer}`
  const resp = await fetch(`${base}${path}`, { ...init, headers })
  if (!resp.ok) {
    const text = await resp.text().catch(() => '')
    throw new Error(text || `HTTP ${resp.status}`)
  }
  return resp.json() as Promise<T>
}

export type AccessTier = 'none' | 'view' | 'comment' | 'suggest' | 'edit' | 'admin'

export interface PolicyTraceStep {
  layer: string
  matched: boolean
  effect?: string
  detail: string
  rule_id?: string
}

export interface PolicyDecision {
  allowed: boolean
  effect: 'allow' | 'deny'
  access_level: AccessTier
  requires_approval: boolean
  approver_count?: number
  reason_code: string
  matched_layer: string
  matched_rule_id?: string
  explanation: string
  trace: PolicyTraceStep[]
}

export interface ResourcePolicyDto {
  channel_id: string
  resource_kind: string
  resource_id: string
  parent_kind: string
  parent_id: string
  inherit_parent: boolean
  is_private: boolean
  is_locked: boolean
  security_level: string
  default_access_level: AccessTier
  protected_content: boolean
  watermark_enabled: boolean
  allow_export: boolean
  slowmode_seconds: number
  allow_everyone_mention: boolean
  owner_user_id: string
  updated_at: number
}

export interface ResourceOverrideDto {
  id: string
  resource_kind: string
  resource_id: string
  subject_kind: string
  subject_id: string
  action: string
  effect: 'allow' | 'deny' | 'inherit'
  access_level: string
  expires_at: number
  updated_at: number
}

export interface AgentPolicyDto {
  channel_id: string
  agent_id: string
  visibility_scope: 'private_owner' | 'specific_subjects' | 'workspace'
  allowed_user_ids: string[]
  allowed_role_tag_ids: string[]
  allowed_department_ids: string[]
  enforce_dual_boundary: boolean
  memory_scope_mode: 'project_isolated' | 'agent_private' | 'shared_space'
  allowed_project_ids: string[]
  allowed_tools: string[]
  denied_tools: string[]
  require_approval_tools: string[]
  worktree_isolated: boolean
  secret_rotation_only_owner: boolean
  daily_budget_tokens: number
  monthly_budget_cents: number
  tokens_used_today: number
  spend_used_month_cents: number
}

export interface WorkflowGuardDto {
  id: string
  project_id: string
  guard_kind: 'transition' | 'field_edit'
  from_state: string
  to_state: string
  field_name: string
  allowed_roles: string[]
  allowed_role_tag_ids: string[]
  allowed_user_ids: string[]
  require_approval: boolean
  approver_count: number
  required_fields: string[]
  enabled: boolean
}

export interface CategoryDto {
  id: string
  channel_id: string
  name: string
  sort_order: number
  is_private: boolean
  member_ids: string[]
  role_tag_ids: string[]
  created_at: number
}

export interface MemberSanctionDto {
  id: string
  user_id: string
  scope_kind: string
  scope_id: string
  kind: 'mute' | 'ban' | 'readonly' | 'slowmode'
  reason: string
  expires_at: number
  created_at: number
}

export interface ShareLinkDto {
  id: string
  resource_kind: string
  resource_id: string
  label: string
  access_level: string
  has_password: boolean
  allow_download: boolean
  watermark_enabled: boolean
  no_index: boolean
  max_uses: number
  use_count: number
  expires_at: number
  revoked_at: number
}

export interface ServicePrincipalDto {
  id: string
  name: string
  kind: string
  token_prefix: string
  scopes: string[]
  allowed_project_ids: string[]
  rate_limit_per_min: number
  budget_cap_tokens: number
  expires_at: number
  revoked_at: number
}

export interface ApiTokenDto {
  id: string
  name: string
  token_prefix: string
  scopes: string[]
  allowed_project_ids: string[]
  expires_at: number
  revoked_at: number
}

export interface AccessReviewItem {
  id: string
  subject_kind: string
  subject_id: string
  resource_kind: string
  resource_id: string
  detail: string
  decision: 'pending' | 'keep' | 'revoke'
}

export interface AccessReviewDto {
  id: string
  title: string
  status: 'open' | 'completed'
  scope_kind: string
  items: AccessReviewItem[]
  due_at: number
  created_at: number
}

export const policyApi = {
  explain: (payload: {
    actor_user_id?: string
    agent_id?: string
    resource_kind: string
    resource_id: string
    action: string
    parent_kind?: string
    parent_id?: string
  }) => fetchJSON<PolicyDecision>('/api/v1/permissions/explain', { method: 'POST', body: JSON.stringify(payload) }),

  impactPreview: (payload: {
    resource_kind: string
    resource_id: string
    action?: string
    proposed_effect: string
  }) => fetchJSON<{ will_gain_access: string[]; will_lose_access: string[]; warnings: string[] }>(
    '/api/v1/permissions/impact-preview',
    { method: 'POST', body: JSON.stringify(payload) },
  ),

  getResourcePolicy: (kind: string, id: string) =>
    fetchJSON<ResourcePolicyDto>(`/api/v1/permissions/resources/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/policy`),
  putResourcePolicy: (kind: string, id: string, body: Partial<ResourcePolicyDto>) =>
    fetchJSON<ResourcePolicyDto>(`/api/v1/permissions/resources/${encodeURIComponent(kind)}/${encodeURIComponent(id)}/policy`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),

  listOverrides: (kind = '', id = '') =>
    fetchJSON<{ items: ResourceOverrideDto[] }>(`/api/v1/permissions/overrides?resource_kind=${encodeURIComponent(kind)}&resource_id=${encodeURIComponent(id)}`),
  putOverride: (body: Partial<ResourceOverrideDto>) =>
    fetchJSON<ResourceOverrideDto>('/api/v1/permissions/overrides', { method: 'PUT', body: JSON.stringify(body) }),
  deleteOverride: (id: string) =>
    fetchJSON(`/api/v1/permissions/overrides/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  getAgentPolicy: (agentId: string) =>
    fetchJSON<AgentPolicyDto>(`/api/v1/permissions/agents/${encodeURIComponent(agentId)}/policy`),
  putAgentPolicy: (agentId: string, body: Partial<AgentPolicyDto>) =>
    fetchJSON<AgentPolicyDto>(`/api/v1/permissions/agents/${encodeURIComponent(agentId)}/policy`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),

  listSanctions: () => fetchJSON<{ items: MemberSanctionDto[] }>('/api/v1/permissions/sanctions'),
  createSanction: (body: Partial<MemberSanctionDto>) =>
    fetchJSON<MemberSanctionDto>('/api/v1/permissions/sanctions', { method: 'POST', body: JSON.stringify(body) }),
  revokeSanction: (id: string) =>
    fetchJSON(`/api/v1/permissions/sanctions/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  listWorkflowGuards: (projectId = '') =>
    fetchJSON<{ items: WorkflowGuardDto[] }>(`/api/v1/permissions/workflow-guards?project_id=${encodeURIComponent(projectId)}`),
  saveWorkflowGuard: (body: Partial<WorkflowGuardDto>) =>
    fetchJSON<WorkflowGuardDto>('/api/v1/permissions/workflow-guards', { method: 'POST', body: JSON.stringify(body) }),
  deleteWorkflowGuard: (id: string) =>
    fetchJSON(`/api/v1/permissions/workflow-guards/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  listShareLinks: () => fetchJSON<{ items: ShareLinkDto[] }>('/api/v1/permissions/share-links'),
  createShareLink: (body: Partial<ShareLinkDto> & { password?: string }) =>
    fetchJSON<{ link: ShareLinkDto; token: string }>('/api/v1/permissions/share-links', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  revokeShareLink: (id: string) =>
    fetchJSON(`/api/v1/permissions/share-links/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  listServicePrincipals: () =>
    fetchJSON<{ items: ServicePrincipalDto[] }>('/api/v1/permissions/service-principals'),
  createServicePrincipal: (body: Partial<ServicePrincipalDto>) =>
    fetchJSON<{ principal: ServicePrincipalDto; token: string }>('/api/v1/permissions/service-principals', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  revokeServicePrincipal: (id: string) =>
    fetchJSON(`/api/v1/permissions/service-principals/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  listApiTokens: () => fetchJSON<{ items: ApiTokenDto[] }>('/api/v1/permissions/api-tokens'),
  createApiToken: (body: Partial<ApiTokenDto>) =>
    fetchJSON<{ api_token: ApiTokenDto; token: string }>('/api/v1/permissions/api-tokens', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  revokeApiToken: (id: string) =>
    fetchJSON(`/api/v1/permissions/api-tokens/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  executeOffboarding: (targetUserId: string, reassignToUserId = '') =>
    fetchJSON('/api/v1/org/offboard', {
      method: 'POST',
      body: JSON.stringify({ target_user_id: targetUserId, reassign_to_user_id: reassignToUserId }),
    }),
  listAccessReviews: () => fetchJSON<{ items: AccessReviewDto[] }>('/api/v1/org/access-reviews'),
  createAccessReview: (title: string, scopeKind = 'all') =>
    fetchJSON<AccessReviewDto>('/api/v1/org/access-reviews', {
      method: 'POST',
      body: JSON.stringify({ title, scope_kind: scopeKind }),
    }),
  decideReviewItem: (reviewId: string, itemId: string, decision: 'keep' | 'revoke') =>
    fetchJSON<AccessReviewDto>(`/api/v1/org/access-reviews/${encodeURIComponent(reviewId)}/items/${encodeURIComponent(itemId)}`, {
      method: 'POST',
      body: JSON.stringify({ decision }),
    }),
}
