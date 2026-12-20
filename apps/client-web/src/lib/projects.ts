import { computed, ref, watch } from 'vue'
import type {
  AgentInvokeScope,
  ApplyAgentConfigRequest,
  ApplyAgentConfigResponse,
  AutopilotTriggerKind,
  BootstrapRepoWikiRequest,
  BootstrapRepoWikiResponse,
  CompanionOwnershipKind,
  CompanionPoliciesListResponse,
  CompanionPresetKind,
  CompanionProfilePolicyDto,
  CompanionTopologyMode,
  CompileAgentConfigRequest,
  CompileAgentConfigResponse,
  CreateProjectAssetRequest,
  CreateProjectAutopilotRuleRequest,
  CreateProjectKnowledgeCardRequest,
  CreateProjectRequest,
  CreateProjectScmBindingRequest,
  CreateProjectScmBindingResponse,
  CreateProjectSquadRequest,
  CreateWorkItemWakeupRequest,
  DispatchContextPackResponse,
  IssueTrackerConnectorInfoDto,
  IssueTrackerConnectorsResponse,
  KnowledgeCardKind,
  MemorySharePolicy,
  PatchProjectAssistantConfigRequest,
  PatchProjectAutopilotRuleRequest,
  PatchProjectKnowledgeCardRequest,
  PatchProjectRequest,
  PostAssistantDigestResponse,
  ProjectAssetDto,
  ProjectAssetsListResponse,
  ProjectAssistantConfigDto,
  ProjectAssistantDigestResponse,
  ProjectAutopilotRuleDto,
  ProjectAutopilotRulesListResponse,
  ProjectDto,
  ProjectKnowledgeCardDto,
  ProjectKnowledgeCardsListResponse,
  ProjectScmBindingDto,
  ProjectScmBindingsListResponse,
  ProjectSquadDto,
  ProjectSquadsListResponse,
  ProjectsListResponse,
  ScmProvider,
  TriggerSquadDispatchRequest,
  TriggerSquadDispatchResponse,
  UpsertCompanionPolicyRequest,
  WorkItemAcceptanceRequest,
  WorkItemAcceptanceResponse,
  WorkItemWakeupDto,
  WorkItemWakeupsListResponse,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, channelBearer, session } from './client'
import { activeChannelEntryId, getActiveBaseUrl } from './channelRegistry'
import { workItems } from './work'

export interface ProjectSquadMember {
  id: string
  name: string
  role: 'human' | 'companion' | 'mode' | 'external_cli'
  badge?: string
}

export interface ProjectSquad {
  id: string
  project_id: string
  name: string
  description: string
  members: ProjectSquadMember[]
}

export const projects = ref<ProjectDto[]>([])
export const activeProjectId = ref<string>('all')
export const scmBindingsByProjectId = ref<Record<string, ProjectScmBindingDto[]>>({})
export const autopilotRulesByProjectId = ref<Record<string, ProjectAutopilotRuleDto[]>>({})
export const projectSquadsByProjectId = ref<Record<string, ProjectSquad[]>>({})
export const persistedSquadsByProjectId = ref<Record<string, ProjectSquadDto[]>>({})
export const knowledgeCardsByProjectId = ref<Record<string, ProjectKnowledgeCardDto[]>>({})
export const assetsByProjectId = ref<Record<string, ProjectAssetDto[]>>({})
export const assistantDigestByProjectId = ref<Record<string, ProjectAssistantDigestResponse>>({})
export const wakeupsByWorkItemId = ref<Record<string, WorkItemWakeupDto[]>>({})
export const contextPackByWorkItemId = ref<Record<string, DispatchContextPackResponse>>({})
export const issueTrackerConnectors = ref<IssueTrackerConnectorInfoDto[]>([])
export const companionPolicies = ref<CompanionProfilePolicyDto[]>([])
export const assistantConfigByProjectId = ref<Record<string, ProjectAssistantConfigDto>>({})
export const lastCompiledConfigPlan = ref<CompileAgentConfigResponse | null>(null)
export const projectsLoading = ref(false)
export const projectsError = ref<string | null>(null)

let projectsLoadGeneration = 0
let projectsScopeBaseUrl = getActiveBaseUrl()
let projectsScopeSpaceId: string | undefined
let projectsScopeChannelEntryId = activeChannelEntryId.value

function resetProjectWorkspaceState(): void {
  projectsLoadGeneration += 1
  projectsScopeBaseUrl = getActiveBaseUrl()
  projectsScopeChannelEntryId = activeChannelEntryId.value
  projectsScopeSpaceId = undefined
  projects.value = []
  activeProjectId.value = 'all'
  scmBindingsByProjectId.value = {}
  autopilotRulesByProjectId.value = {}
  projectSquadsByProjectId.value = {}
  persistedSquadsByProjectId.value = {}
  knowledgeCardsByProjectId.value = {}
  assetsByProjectId.value = {}
  assistantDigestByProjectId.value = {}
  wakeupsByWorkItemId.value = {}
  contextPackByWorkItemId.value = {}
  assistantConfigByProjectId.value = {}
  projectsError.value = null
  projectsLoading.value = false
}

watch([activeChannelEntryId, () => getActiveBaseUrl(), () => session.userId], resetProjectWorkspaceState, {
  flush: 'sync',
})

export const activeProject = computed<ProjectDto | null>(() => {
  if (activeProjectId.value === 'all') return null
  return projects.value.find((p) => p.id === activeProjectId.value) ?? null
})

export const allAutopilotRules = computed<ProjectAutopilotRuleDto[]>(() =>
  Object.values(autopilotRulesByProjectId.value).flat(),
)

export const allScmBindings = computed<ProjectScmBindingDto[]>(() =>
  Object.values(scmBindingsByProjectId.value).flat(),
)

export function scmProviderLabel(provider: ScmProvider): string {
  switch (provider) {
    case 'cnb':
      return 'CNB'
    case 'github':
      return 'GitHub'
    case 'gitee':
      return 'Gitee'
    case 'gitlab':
      return 'GitLab'
  }
}

export function defaultBaseUrlForScmProvider(provider: ScmProvider): string {
  switch (provider) {
    case 'cnb':
      return 'https://cnb.cool'
    case 'github':
      return 'https://github.com'
    case 'gitee':
      return 'https://gitee.com'
    case 'gitlab':
      return 'https://gitlab.com'
  }
}

export async function loadProjects(spaceId?: string): Promise<ProjectDto[]> {
  const baseUrl = getActiveBaseUrl()
  const channelEntryId = activeChannelEntryId.value
  if (
    baseUrl !== projectsScopeBaseUrl ||
    channelEntryId !== projectsScopeChannelEntryId ||
    (spaceId !== undefined && projectsScopeSpaceId !== undefined && spaceId !== projectsScopeSpaceId)
  ) {
    resetProjectWorkspaceState()
    projectsScopeBaseUrl = baseUrl
    projectsScopeChannelEntryId = channelEntryId
    projectsScopeSpaceId = spaceId
  } else if (spaceId !== undefined) {
    projectsScopeSpaceId = spaceId
  }
  if (!channelBearer.value && !session.accessToken) {
    return projects.value
  }
  const generation = ++projectsLoadGeneration
  projectsLoading.value = true
  try {
    const res = await adapter.rest.call<ProjectsListResponse>('ProjectsList', {
      query: spaceId ? { space_id: spaceId } : undefined,
    })
    if (generation !== projectsLoadGeneration) return projects.value
    projects.value = res.items ?? []
    if (activeProjectId.value !== 'all' && !projects.value.some((p) => p.id === activeProjectId.value)) {
      activeProjectId.value = 'all'
    }
    projectsError.value = null
    return projects.value
  } catch (err: unknown) {
    if (generation !== projectsLoadGeneration) return projects.value
    projectsError.value = err instanceof Error ? err.message : String(err)
    return projects.value
  } finally {
    if (generation === projectsLoadGeneration) projectsLoading.value = false
  }
}

export async function createProject(input: CreateProjectRequest): Promise<ProjectDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const local: ProjectDto = {
      id: `prj_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      channel_id: 'chn_local',
      space_id: input.space_id || 'spc_local',
      slug: input.slug,
      name: input.name,
      description_md: input.description_md ?? '',
      default_node_id: input.default_node_id,
      default_mode_slug: input.default_mode_slug ?? 'team',
      governance_mode: input.governance_mode ?? 'lightweight',
      require_spec_review: input.require_spec_review ?? false,
      department_id: input.department_id,
      permission_scheme_id: input.permission_scheme_id,
      workflow_config_json: input.workflow_config_json ?? {},
      archived: false,
      created_at: now,
      updated_at: now,
    }
    projects.value = [local, ...projects.value]
    activeProjectId.value = local.id
    return local
  }

  const created = await adapter.rest.call<ProjectDto, CreateProjectRequest>('ProjectsCreate', {
    body: input,
  })
  projects.value = [created, ...projects.value.filter((p) => p.id !== created.id)]
  activeProjectId.value = created.id
  return created
}

export async function patchProject(projectId: string, patch: PatchProjectRequest): Promise<ProjectDto | null> {
  const existing = projects.value.find((p) => p.id === projectId)
  if (!channelBearer.value && !session.accessToken) {
    if (!existing) return null
    const updated: ProjectDto = {
      ...existing,
      ...patch,
      default_node_id: patch.default_node_id === null ? undefined : (patch.default_node_id ?? existing.default_node_id),
      department_id: patch.department_id === null ? undefined : (patch.department_id ?? existing.department_id),
      permission_scheme_id:
        patch.permission_scheme_id === null ? undefined : (patch.permission_scheme_id ?? existing.permission_scheme_id),
      updated_at: Date.now(),
    }
    projects.value = projects.value.map((p) => (p.id === projectId ? updated : p))
    return updated
  }
  const updated = await adapter.rest.call<ProjectDto, PatchProjectRequest>('ProjectPatch', {
    path: { projectId },
    body: patch,
  })
  projects.value = projects.value.map((p) => (p.id === projectId ? updated : p))
  return updated
}

export async function loadProjectScmBindings(projectId: string): Promise<ProjectScmBindingDto[]> {
  if (!projectId || projectId === 'all') return []
  if (!channelBearer.value && !session.accessToken) {
    return scmBindingsByProjectId.value[projectId] ?? []
  }
  try {
    const res = await adapter.rest.call<ProjectScmBindingsListResponse>('ProjectScmBindingsList', {
      path: { projectId },
    })
    scmBindingsByProjectId.value = {
      ...scmBindingsByProjectId.value,
      [projectId]: res.items ?? [],
    }
    return res.items ?? []
  } catch {
    return scmBindingsByProjectId.value[projectId] ?? []
  }
}

export async function createProjectScmBinding(
  projectId: string,
  input: CreateProjectScmBindingRequest,
): Promise<CreateProjectScmBindingResponse> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const binding: ProjectScmBindingDto = {
      id: `psb_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      project_id: projectId,
      provider: input.provider,
      base_url: input.base_url || defaultBaseUrlForScmProvider(input.provider),
      repo_full_name: input.repo_full_name,
      credential_ref: 'cred_local_masked',
      sync_issues: input.sync_issues ?? true,
      sync_prs: input.sync_prs ?? true,
      sync_ci: input.sync_ci ?? true,
      created_at: now,
    }
    const prev = scmBindingsByProjectId.value[projectId] ?? []
    scmBindingsByProjectId.value = {
      ...scmBindingsByProjectId.value,
      [projectId]: [...prev, binding],
    }
    return {
      binding,
      webhook_url: `/api/v1/webhooks/scm/${input.provider}/${binding.id}`,
    }
  }

  const res = await adapter.rest.call<CreateProjectScmBindingResponse, CreateProjectScmBindingRequest>(
    'ProjectScmBindingsCreate',
    { path: { projectId }, body: input },
  )
  const prev = scmBindingsByProjectId.value[projectId] ?? []
  scmBindingsByProjectId.value = {
    ...scmBindingsByProjectId.value,
    [projectId]: [...prev, res.binding],
  }
  return res
}

export async function loadProjectAutopilotRules(projectId: string): Promise<ProjectAutopilotRuleDto[]> {
  if (!projectId || projectId === 'all') return []
  if (!channelBearer.value && !session.accessToken) {
    return autopilotRulesByProjectId.value[projectId] ?? []
  }
  try {
    const res = await adapter.rest.call<ProjectAutopilotRulesListResponse>(
      'ProjectAutopilotRulesList',
      { path: { projectId } },
    )
    autopilotRulesByProjectId.value = {
      ...autopilotRulesByProjectId.value,
      [projectId]: res.items ?? [],
    }
    return res.items ?? []
  } catch {
    return autopilotRulesByProjectId.value[projectId] ?? []
  }
}

export async function createProjectAutopilotRule(
  projectId: string,
  input: CreateProjectAutopilotRuleRequest,
): Promise<ProjectAutopilotRuleDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const rule: ProjectAutopilotRuleDto = {
      id: `par_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      project_id: projectId,
      name: input.name,
      trigger_kind: input.trigger_kind,
      trigger_config_json: input.trigger_config_json,
      target_node_id: input.target_node_id,
      target_mode_slug: input.target_mode_slug ?? 'team',
      target_squad_id: input.target_squad_id,
      enabled: input.enabled ?? true,
      created_at: now,
    }
    const prev = autopilotRulesByProjectId.value[projectId] ?? []
    autopilotRulesByProjectId.value = {
      ...autopilotRulesByProjectId.value,
      [projectId]: [rule, ...prev],
    }
    return rule
  }

  const created = await adapter.rest.call<ProjectAutopilotRuleDto, CreateProjectAutopilotRuleRequest>(
    'ProjectAutopilotRulesCreate',
    { path: { projectId }, body: input },
  )
  const prev = autopilotRulesByProjectId.value[projectId] ?? []
  autopilotRulesByProjectId.value = {
    ...autopilotRulesByProjectId.value,
    [projectId]: [created, ...prev],
  }
  return created
}

export async function toggleProjectAutopilotRule(
  projectId: string,
  ruleId: string,
  enabled: boolean,
): Promise<ProjectAutopilotRuleDto | null> {
  const list = autopilotRulesByProjectId.value[projectId] ?? []
  const existing = list.find((r) => r.id === ruleId)
  if (!existing) return null
  if (!channelBearer.value && !session.accessToken) {
    const updated = { ...existing, enabled }
    autopilotRulesByProjectId.value = {
      ...autopilotRulesByProjectId.value,
      [projectId]: list.map((r) => (r.id === ruleId ? updated : r)),
    }
    return updated
  }
  const updated = await adapter.rest.call<ProjectAutopilotRuleDto, PatchProjectAutopilotRuleRequest>(
    'ProjectAutopilotRulePatch',
    { path: { projectId, ruleId }, body: { enabled } },
  )
  autopilotRulesByProjectId.value = {
    ...autopilotRulesByProjectId.value,
    [projectId]: list.map((r) => (r.id === ruleId ? updated : r)),
  }
  return updated
}

export function createProjectSquad(
  projectId: string,
  input: { name: string; description?: string; members: ProjectSquadMember[] },
): ProjectSquad {
  const squad: ProjectSquad = {
    id: `sqd_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
    project_id: projectId,
    name: input.name.trim(),
    description: input.description?.trim() ?? '',
    members: input.members,
  }
  const prev = projectSquadsByProjectId.value[projectId] ?? []
  projectSquadsByProjectId.value = {
    ...projectSquadsByProjectId.value,
    [projectId]: [squad, ...prev],
  }
  return squad
}

export function triggerKindLabel(kind: AutopilotTriggerKind, isZh: boolean): string {
  switch (kind) {
    case 'cron':
      return isZh ? '定时 Cron' : 'Cron Schedule'
    case 'scm_issue':
      return isZh ? '新 Issue 触发' : 'SCM Issue'
    case 'scm_pr_comment':
      return isZh ? 'PR 评论触发' : 'PR Review Comment'
    case 'scm_ci_failed':
      return isZh ? 'CI 失败自动修复' : 'CI Failed Auto-Fix'
  }
}

// --- Doc 07: Knowledge Cards (Repo Wiki / Living Memory), Assets, Persisted Squads, Digest, Wakeups & Acceptance ---

export async function loadProjectKnowledgeCards(projectId: string): Promise<ProjectKnowledgeCardDto[]> {
  if (!projectId || projectId === 'all') return []
  if (!channelBearer.value && !session.accessToken) {
    return knowledgeCardsByProjectId.value[projectId] ?? []
  }
  try {
    const res = await adapter.rest.call<ProjectKnowledgeCardsListResponse>('ProjectKnowledgeCardsList', {
      path: { projectId },
    })
    knowledgeCardsByProjectId.value = {
      ...knowledgeCardsByProjectId.value,
      [projectId]: res.items ?? [],
    }
    return res.items ?? []
  } catch {
    return knowledgeCardsByProjectId.value[projectId] ?? []
  }
}

export async function createProjectKnowledgeCard(
  projectId: string,
  input: CreateProjectKnowledgeCardRequest,
): Promise<ProjectKnowledgeCardDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const card: ProjectKnowledgeCardDto = {
      id: `pkc_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      project_id: projectId,
      channel_id: 'chn_local',
      kind: input.kind,
      title: input.title.trim(),
      content_md: input.content_md,
      source_ref: input.source_ref,
      auto_inject: input.auto_inject ?? true,
      created_by: 'usr_local',
      created_at: now,
      updated_at: now,
    }
    const prev = knowledgeCardsByProjectId.value[projectId] ?? []
    knowledgeCardsByProjectId.value = {
      ...knowledgeCardsByProjectId.value,
      [projectId]: [card, ...prev],
    }
    return card
  }
  const created = await adapter.rest.call<ProjectKnowledgeCardDto, CreateProjectKnowledgeCardRequest>(
    'ProjectKnowledgeCardsCreate',
    { path: { projectId }, body: input },
  )
  const prev = knowledgeCardsByProjectId.value[projectId] ?? []
  knowledgeCardsByProjectId.value = {
    ...knowledgeCardsByProjectId.value,
    [projectId]: [created, ...prev],
  }
  return created
}

export async function patchProjectKnowledgeCard(
  projectId: string,
  cardId: string,
  patch: PatchProjectKnowledgeCardRequest,
): Promise<ProjectKnowledgeCardDto | null> {
  const list = knowledgeCardsByProjectId.value[projectId] ?? []
  const existing = list.find((c) => c.id === cardId)
  if (!existing) return null
  if (!channelBearer.value && !session.accessToken) {
    const updated: ProjectKnowledgeCardDto = {
      ...existing,
      ...patch,
      source_ref: patch.source_ref === null ? undefined : (patch.source_ref ?? existing.source_ref),
      updated_at: Date.now(),
    }
    knowledgeCardsByProjectId.value = {
      ...knowledgeCardsByProjectId.value,
      [projectId]: list.map((c) => (c.id === cardId ? updated : c)),
    }
    return updated
  }
  const updated = await adapter.rest.call<ProjectKnowledgeCardDto, PatchProjectKnowledgeCardRequest>(
    'ProjectKnowledgeCardPatch',
    { path: { projectId, cardId }, body: patch },
  )
  knowledgeCardsByProjectId.value = {
    ...knowledgeCardsByProjectId.value,
    [projectId]: list.map((c) => (c.id === cardId ? updated : c)),
  }
  return updated
}

export async function deleteProjectKnowledgeCard(projectId: string, cardId: string): Promise<void> {
  if (channelBearer.value || session.accessToken) {
    await adapter.rest.call('ProjectKnowledgeCardDelete', { path: { projectId, cardId } })
  }
  const list = knowledgeCardsByProjectId.value[projectId] ?? []
  knowledgeCardsByProjectId.value = {
    ...knowledgeCardsByProjectId.value,
    [projectId]: list.filter((c) => c.id !== cardId),
  }
}

export async function loadProjectAssets(projectId: string): Promise<ProjectAssetDto[]> {
  if (!projectId || projectId === 'all') return []
  if (!channelBearer.value && !session.accessToken) {
    return assetsByProjectId.value[projectId] ?? []
  }
  try {
    const res = await adapter.rest.call<ProjectAssetsListResponse>('ProjectAssetsList', {
      path: { projectId },
    })
    assetsByProjectId.value = {
      ...assetsByProjectId.value,
      [projectId]: res.items ?? [],
    }
    return res.items ?? []
  } catch {
    return assetsByProjectId.value[projectId] ?? []
  }
}

export async function createProjectAsset(
  projectId: string,
  input: CreateProjectAssetRequest,
): Promise<ProjectAssetDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const asset: ProjectAssetDto = {
      id: `pas_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      project_id: projectId,
      channel_id: 'chn_local',
      kind: input.kind,
      title: input.title.trim(),
      summary: input.summary?.trim() ?? '',
      uri_or_blob_id: input.uri_or_blob_id.trim(),
      work_item_id: input.work_item_id,
      thread_id: input.thread_id,
      created_by: 'usr_local',
      created_at: now,
    }
    const prev = assetsByProjectId.value[projectId] ?? []
    assetsByProjectId.value = {
      ...assetsByProjectId.value,
      [projectId]: [asset, ...prev],
    }
    return asset
  }
  const created = await adapter.rest.call<ProjectAssetDto, CreateProjectAssetRequest>('ProjectAssetsCreate', {
    path: { projectId },
    body: input,
  })
  const prev = assetsByProjectId.value[projectId] ?? []
  assetsByProjectId.value = {
    ...assetsByProjectId.value,
    [projectId]: [created, ...prev],
  }
  return created
}

export async function deleteProjectAsset(projectId: string, assetId: string): Promise<void> {
  if (channelBearer.value || session.accessToken) {
    await adapter.rest.call('ProjectAssetDelete', { path: { projectId, assetId } })
  }
  const list = assetsByProjectId.value[projectId] ?? []
  assetsByProjectId.value = {
    ...assetsByProjectId.value,
    [projectId]: list.filter((a) => a.id !== assetId),
  }
}

export async function loadProjectSquads(projectId: string): Promise<ProjectSquadDto[]> {
  if (!projectId || projectId === 'all') return []
  if (!channelBearer.value && !session.accessToken) {
    return persistedSquadsByProjectId.value[projectId] ?? []
  }
  try {
    const res = await adapter.rest.call<ProjectSquadsListResponse>('ProjectSquadsList', {
      path: { projectId },
    })
    persistedSquadsByProjectId.value = {
      ...persistedSquadsByProjectId.value,
      [projectId]: res.items ?? [],
    }
    return res.items ?? []
  } catch {
    return persistedSquadsByProjectId.value[projectId] ?? []
  }
}

export async function createPersistedProjectSquad(
  projectId: string,
  input: CreateProjectSquadRequest,
): Promise<ProjectSquadDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const squad: ProjectSquadDto = {
      id: `sqd_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      project_id: projectId,
      channel_id: 'chn_local',
      name: input.name.trim(),
      role_kind: input.role_kind ?? 'delivery',
      leader_id: input.leader_id.trim(),
      member_refs: input.member_refs ?? [],
      invoke_scope: input.invoke_scope ?? 'project_shared',
      description_md: input.description_md?.trim() ?? '',
      created_at: now,
      updated_at: now,
    }
    const prev = persistedSquadsByProjectId.value[projectId] ?? []
    persistedSquadsByProjectId.value = {
      ...persistedSquadsByProjectId.value,
      [projectId]: [squad, ...prev],
    }
    return squad
  }
  const created = await adapter.rest.call<ProjectSquadDto, CreateProjectSquadRequest>('ProjectSquadsCreate', {
    path: { projectId },
    body: input,
  })
  const prev = persistedSquadsByProjectId.value[projectId] ?? []
  persistedSquadsByProjectId.value = {
    ...persistedSquadsByProjectId.value,
    [projectId]: [created, ...prev],
  }
  return created
}

export async function deletePersistedProjectSquad(projectId: string, squadId: string): Promise<void> {
  if (channelBearer.value || session.accessToken) {
    await adapter.rest.call('ProjectSquadDelete', { path: { projectId, squadId } })
  }
  const list = persistedSquadsByProjectId.value[projectId] ?? []
  persistedSquadsByProjectId.value = {
    ...persistedSquadsByProjectId.value,
    [projectId]: list.filter((s) => s.id !== squadId),
  }
}

export async function loadProjectAssistantDigest(projectId: string): Promise<ProjectAssistantDigestResponse | null> {
  if (!projectId || projectId === 'all') return null
  if (!channelBearer.value && !session.accessToken) {
    const scoped = workItems.value.filter((i) => i.project_id === projectId)
    const inProgress = scoped.filter((i) => i.status === 'in_progress').length
    const inReview = scoped.filter((i) => i.status === 'in_review').length
    const pendingAcc = scoped.filter((i) => i.acceptance_status === 'pending').length
    const failingCi = scoped.filter((i) => i.ci_status === 'failed').length
    const digest: ProjectAssistantDigestResponse = {
      project_id: projectId,
      generated_at: Date.now(),
      summary_md: `Total: ${scoped.length}, In Progress: ${inProgress}, In Review: ${inReview}, Pending Acceptance: ${pendingAcc}, Failing CI: ${failingCi}`,
      total_items: scoped.length,
      in_progress_count: inProgress,
      in_review_count: inReview,
      blocked_count: 0,
      pending_acceptance_count: pendingAcc,
      failing_ci_count: failingCi,
      highlights: [],
    }
    assistantDigestByProjectId.value = {
      ...assistantDigestByProjectId.value,
      [projectId]: digest,
    }
    return digest
  }
  try {
    const res = await adapter.rest.call<ProjectAssistantDigestResponse>('ProjectAssistantDigest', {
      path: { projectId },
    })
    assistantDigestByProjectId.value = {
      ...assistantDigestByProjectId.value,
      [projectId]: res,
    }
    return res
  } catch {
    return assistantDigestByProjectId.value[projectId] ?? null
  }
}

export async function loadIssueTrackerConnectors(): Promise<IssueTrackerConnectorInfoDto[]> {
  if (!channelBearer.value && !session.accessToken) {
    if (issueTrackerConnectors.value.length === 0) {
      issueTrackerConnectors.value = [
        { id: 'jira', name: 'Jira', capabilities: ['status_mapping', 'issue_hierarchy', 'webhook_inbound'] },
        { id: 'linear', name: 'Linear', capabilities: ['status_mapping', 'sub_issues', 'webhook_inbound'] },
      ]
    }
    return issueTrackerConnectors.value
  }
  try {
    const res = await adapter.rest.call<IssueTrackerConnectorsResponse>('IssueTrackerConnectorsList')
    issueTrackerConnectors.value = res.items ?? []
    return issueTrackerConnectors.value
  } catch {
    return issueTrackerConnectors.value
  }
}

export async function loadWorkItemWakeups(itemId: string): Promise<WorkItemWakeupDto[]> {
  if (!itemId) return []
  if (!channelBearer.value && !session.accessToken) {
    return wakeupsByWorkItemId.value[itemId] ?? []
  }
  try {
    const res = await adapter.rest.call<WorkItemWakeupsListResponse>('WorkItemWakeupsList', {
      path: { id: itemId },
    })
    wakeupsByWorkItemId.value = {
      ...wakeupsByWorkItemId.value,
      [itemId]: res.items ?? [],
    }
    return res.items ?? []
  } catch {
    return wakeupsByWorkItemId.value[itemId] ?? []
  }
}

export async function createWorkItemWakeup(
  itemId: string,
  input: CreateWorkItemWakeupRequest,
): Promise<WorkItemWakeupDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const wakeup: WorkItemWakeupDto = {
      id: `wkp_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      channel_id: 'chn_local',
      work_item_id: itemId,
      trigger_kind: input.trigger_kind,
      trigger_at: input.trigger_at,
      watch_work_item_id: input.watch_work_item_id,
      prompt_md: input.prompt_md.trim(),
      target_node_id: input.target_node_id,
      target_mode_slug: input.target_mode_slug ?? 'team',
      status: 'pending',
      created_by_user_id: 'usr_local',
      created_at: now,
    }
    const prev = wakeupsByWorkItemId.value[itemId] ?? []
    wakeupsByWorkItemId.value = {
      ...wakeupsByWorkItemId.value,
      [itemId]: [wakeup, ...prev],
    }
    return wakeup
  }
  const created = await adapter.rest.call<WorkItemWakeupDto, CreateWorkItemWakeupRequest>('WorkItemWakeupsCreate', {
    path: { id: itemId },
    body: input,
  })
  const prev = wakeupsByWorkItemId.value[itemId] ?? []
  wakeupsByWorkItemId.value = {
    ...wakeupsByWorkItemId.value,
    [itemId]: [created, ...prev],
  }
  return created
}

export async function cancelWorkItemWakeup(itemId: string, wakeupId: string): Promise<void> {
  if (channelBearer.value || session.accessToken) {
    await adapter.rest.call('WorkItemWakeupCancel', { path: { id: itemId, wakeupId } })
  }
  const list = wakeupsByWorkItemId.value[itemId] ?? []
  wakeupsByWorkItemId.value = {
    ...wakeupsByWorkItemId.value,
    [itemId]: list.map((w) => (w.id === wakeupId ? { ...w, status: 'cancelled' as const } : w)),
  }
}

export async function loadWorkItemContextPack(itemId: string): Promise<DispatchContextPackResponse | null> {
  if (!itemId) return null
  if (!channelBearer.value && !session.accessToken) {
    const item = workItems.value.find((i) => i.id === itemId)
    if (!item) return null
    const projId = item.project_id
    const cards = projId ? (knowledgeCardsByProjectId.value[projId] ?? []).filter((c) => c.auto_inject) : []
    const assets = projId ? assetsByProjectId.value[projId] ?? [] : []
    const subtasks = workItems.value.filter((i) => i.parent_id === itemId).map((i) => i.title)
    const proj = projId ? projects.value.find((p) => p.id === projId) : null
    const requireSpec = Boolean(proj?.require_spec_review)
    const pack: DispatchContextPackResponse = {
      project_id: projId ?? undefined,
      work_item_id: itemId,
      require_spec_review: requireSpec,
      knowledge_cards: cards,
      recent_assets: assets.slice(0, 8),
      subtask_titles: subtasks,
      assembled_prompt_md: `# Work Item: ${item.title}\n${requireSpec ? '> Spec Gate Required\n' : ''}${cards.map((c) => `## ${c.title}\n${c.content_md}`).join('\n\n')}`,
    }
    contextPackByWorkItemId.value = {
      ...contextPackByWorkItemId.value,
      [itemId]: pack,
    }
    return pack
  }
  try {
    const res = await adapter.rest.call<DispatchContextPackResponse>('WorkItemContextPack', {
      path: { id: itemId },
    })
    contextPackByWorkItemId.value = {
      ...contextPackByWorkItemId.value,
      [itemId]: res,
    }
    return res
  } catch {
    return contextPackByWorkItemId.value[itemId] ?? null
  }
}

export async function submitWorkItemAcceptance(
  itemId: string,
  req: WorkItemAcceptanceRequest,
): Promise<WorkItemAcceptanceResponse> {
  if (!channelBearer.value && !session.accessToken) {
    const existing = workItems.value.find((i) => i.id === itemId)
    if (!existing) {
      throw new Error(`Work item ${itemId} not found`)
    }
    const nextStatus =
      req.decision === 'approved'
        ? 'done'
        : req.decision === 'changes_requested'
          ? 'in_progress'
          : 'in_review'
    const updated = {
      ...existing,
      status: nextStatus as typeof existing.status,
      progress_pct: req.decision === 'approved' ? 100 : existing.progress_pct,
      acceptance_status: req.decision,
      updated_at: Date.now(),
    }
    workItems.value = workItems.value.map((i) => (i.id === itemId ? updated : i))
    return {
      item: updated,
      rerun_dispatch_id: req.decision === 'changes_requested' ? `dsp_local_${Date.now().toString(36)}` : undefined,
      archived_thread_id:
        req.decision === 'approved' && req.auto_archive_thread && updated.linked_thread_id
          ? updated.linked_thread_id
          : undefined,
      recorded_comment_md: req.comment_md ?? undefined,
    }
  }
  const res = await adapter.rest.call<WorkItemAcceptanceResponse, WorkItemAcceptanceRequest>('WorkItemAcceptance', {
    path: { id: itemId },
    body: req,
  })
  workItems.value = workItems.value.map((i) => (i.id === itemId ? res.item : i))
  return res
}

export function knowledgeCardKindLabel(kind: KnowledgeCardKind, isZh: boolean): string {
  switch (kind) {
    case 'repo_wiki':
      return isZh ? '代码仓 Wiki' : 'Repo Wiki'
    case 'architecture':
      return isZh ? '架构文档' : 'Architecture'
    case 'rule':
      return isZh ? '团队规范' : 'Team Rule'
    case 'decision':
      return isZh ? '架构决策' : 'Decision'
    case 'living_memory':
      return isZh ? '活体记忆' : 'Living Memory'
  }
}

export function invokeScopeLabel(scope: AgentInvokeScope | undefined, isZh: boolean): string {
  switch (scope) {
    case 'owner_only':
      return isZh ? '仅所有者可调用' : 'Owner only'
    case 'authorized_teammates':
      return isZh ? '授权成员可调用' : 'Authorized teammates'
    case 'project_shared':
      return isZh ? '项目内共享调用' : 'Project shared'
    default:
      return isZh ? '项目内共享调用' : 'Project shared'
  }
}

// --- Doc 08: Companion Policies (3-Tier Config), Agent Self-Config Diff, Squad Dispatch, Repo Wiki & Assistant Config ---

export async function loadCompanionPolicies(projectId?: string): Promise<CompanionProfilePolicyDto[]> {
  if (!channelBearer.value && !session.accessToken) {
    return projectId
      ? companionPolicies.value.filter((p) => !p.project_id || p.project_id === projectId)
      : companionPolicies.value
  }
  try {
    const res = await adapter.rest.call<CompanionPoliciesListResponse>('CompanionPoliciesList', {
      query: projectId ? { project_id: projectId } : undefined,
    })
    companionPolicies.value = res.items ?? []
    return companionPolicies.value
  } catch {
    return companionPolicies.value
  }
}

export async function upsertCompanionPolicy(
  companionId: string,
  input: UpsertCompanionPolicyRequest,
): Promise<CompanionProfilePolicyDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const existing = companionPolicies.value.find((c) => c.companion_id === companionId)
    let ownership: CompanionOwnershipKind = existing?.ownership_kind ?? 'personal_mounted'
    let topology: CompanionTopologyMode = existing?.topology_mode ?? 'unified_soul'
    let memory: MemorySharePolicy = existing?.memory_policy ?? 'project_shared_read'
    let invoke: AgentInvokeScope = existing?.invoke_scope ?? 'owner_only'
    let fallback = existing?.fallback_to_online_pool ?? true
    if (input.preset_kind === 'personal_companion') {
      ownership = 'personal_mounted'
      topology = 'unified_soul'
      memory = 'private_only'
      invoke = 'owner_only'
      fallback = true
    } else if (input.preset_kind === 'team_collab_companion') {
      ownership = 'personal_mounted'
      topology = 'unified_soul'
      memory = 'project_shared_read'
      invoke = 'authorized_teammates'
      fallback = true
    } else if (input.preset_kind === 'project_shared_assistant') {
      ownership = 'project_shared'
      topology = 'unified_soul'
      memory = 'bidirectional_project_sync'
      invoke = 'project_shared'
      fallback = true
    } else if (input.preset_kind === 'device_dedicated_clone') {
      ownership = 'personal_mounted'
      topology = 'per_device_clone'
      memory = 'private_only'
      invoke = 'owner_only'
      fallback = false
    }
    const next: CompanionProfilePolicyDto = {
      id: existing?.id ?? `cpl_${now.toString(36)}`,
      channel_id: 'chn_local',
      companion_id: companionId,
      display_name: input.display_name ?? existing?.display_name ?? companionId,
      project_id: input.project_id ?? existing?.project_id,
      owner_user_id: existing?.owner_user_id ?? 'usr_local',
      ownership_kind: input.ownership_kind ?? ownership,
      topology_mode: input.topology_mode ?? topology,
      memory_policy: input.memory_policy ?? memory,
      shared_memory_tags: input.shared_memory_tags ?? existing?.shared_memory_tags ?? [],
      invoke_scope: input.invoke_scope ?? invoke,
      authorized_user_ids: input.authorized_user_ids ?? existing?.authorized_user_ids ?? [],
      default_mode_slug: input.default_mode_slug ?? existing?.default_mode_slug ?? 'team',
      allowed_modes: input.allowed_modes ?? existing?.allowed_modes ?? ['solo', 'plan', 'team', 'spec', 'review', 'correction', 'artex'],
      allowed_external_agents: input.allowed_external_agents ?? existing?.allowed_external_agents ?? [],
      preferred_node_ids: input.preferred_node_ids ?? existing?.preferred_node_ids ?? [],
      fallback_to_online_pool: input.fallback_to_online_pool ?? fallback,
      preset_kind: input.preset_kind ?? existing?.preset_kind,
      persona_summary: input.persona_summary ?? existing?.persona_summary ?? '',
      created_at: existing?.created_at ?? now,
      updated_at: now,
    }
    companionPolicies.value = [next, ...companionPolicies.value.filter((c) => c.companion_id !== companionId)]
    return next
  }
  const saved = await adapter.rest.call<CompanionProfilePolicyDto, UpsertCompanionPolicyRequest>(
    'CompanionPolicyUpsert',
    { path: { companionId }, body: input },
  )
  companionPolicies.value = [saved, ...companionPolicies.value.filter((c) => c.companion_id !== companionId)]
  return saved
}

export async function deleteCompanionPolicy(companionId: string): Promise<void> {
  if (channelBearer.value || session.accessToken) {
    await adapter.rest.call('CompanionPolicyDelete', { path: { companionId } })
  }
  companionPolicies.value = companionPolicies.value.filter((c) => c.companion_id !== companionId)
}

export async function compileAgentConfig(input: CompileAgentConfigRequest): Promise<CompileAgentConfigResponse> {
  if (!channelBearer.value && !session.accessToken) {
    const lower = input.instruction_text.toLowerCase()
    const diffs: CompileAgentConfigResponse['diffs'] = []
    const compPatch: UpsertCompanionPolicyRequest = {}
    const projPatch: PatchProjectRequest = {}
    const asstPatch: PatchProjectAssistantConfigRequest = {}
    if (lower.includes('artex')) {
      compPatch.allowed_modes = ['team', 'artex']
      compPatch.default_mode_slug = 'artex'
      diffs.push({ target: 'companion', field: 'allowed_modes', before_value: 'team', after_value: 'team,artex', reason: 'Enabled ArtEx autonomous exploration' })
    }
    if (lower.includes('项目共享') || lower.includes('shared')) {
      compPatch.ownership_kind = 'project_shared'
      compPatch.invoke_scope = 'project_shared'
      diffs.push({ target: 'companion', field: 'ownership_kind', before_value: 'personal_mounted', after_value: 'project_shared', reason: 'Project shared companion' })
    }
    if (lower.includes('严谨') || lower.includes('structured')) {
      projPatch.governance_mode = 'structured'
      diffs.push({ target: 'project', field: 'governance_mode', before_value: 'lightweight', after_value: 'structured', reason: 'Structured governance enabled' })
    }
    if (lower.includes('ci') || lower.includes('提醒')) {
      asstPatch.enabled = true
      asstPatch.alert_on_ci_failed = true
      diffs.push({ target: 'assistant', field: 'alert_on_ci_failed', before_value: 'false', after_value: 'true', reason: 'CI failure alerts enabled' })
    }
    if (diffs.length === 0) {
      compPatch.preset_kind = 'team_collab_companion'
      diffs.push({ target: 'companion', field: 'preset_kind', before_value: 'custom', after_value: 'team_collab_companion', reason: 'Default team collaboration preset' })
    }
    const plan: CompileAgentConfigResponse = {
      plan_id: `cfg_${Date.now().toString(36)}`,
      summary_md: diffs.map((d) => `- ${d.target}.${d.field}: ${d.before_value} -> ${d.after_value}`).join('\n'),
      diffs,
      companion_id: input.companion_id ?? 'cmp_default',
      project_id: input.project_id,
      compiled_companion_policy: Object.keys(compPatch).length > 0 ? compPatch : undefined,
      compiled_project_patch: Object.keys(projPatch).length > 0 ? projPatch : undefined,
      compiled_assistant_config: Object.keys(asstPatch).length > 0 ? asstPatch : undefined,
    }
    lastCompiledConfigPlan.value = plan
    return plan
  }
  const res = await adapter.rest.call<CompileAgentConfigResponse, CompileAgentConfigRequest>('AgentConfigCompile', {
    body: input,
  })
  lastCompiledConfigPlan.value = res
  return res
}

export async function applyAgentConfig(input: ApplyAgentConfigRequest): Promise<ApplyAgentConfigResponse> {
  if (!channelBearer.value && !session.accessToken) {
    const appliedTargets: string[] = []
    let comp: CompanionProfilePolicyDto | undefined
    let proj: ProjectDto | undefined
    if (input.compiled_companion_policy) {
      comp = await upsertCompanionPolicy(input.companion_id ?? 'cmp_default', input.compiled_companion_policy)
      appliedTargets.push('companion')
    }
    if (input.compiled_project_patch && input.project_id) {
      proj = (await patchProject(input.project_id, input.compiled_project_patch)) ?? undefined
      appliedTargets.push('project')
    }
    if (input.compiled_assistant_config && input.project_id) {
      await patchProjectAssistantConfig(input.project_id, input.compiled_assistant_config)
      appliedTargets.push('assistant')
    }
    lastCompiledConfigPlan.value = null
    return { ok: true, applied_targets: appliedTargets, companion_policy: comp, project: proj }
  }
  const res = await adapter.rest.call<ApplyAgentConfigResponse, ApplyAgentConfigRequest>('AgentConfigApply', {
    body: input,
  })
  if (res.companion_policy) {
    companionPolicies.value = [
      res.companion_policy,
      ...companionPolicies.value.filter((c) => c.companion_id !== res.companion_policy!.companion_id),
    ]
  }
  if (res.project) {
    projects.value = projects.value.map((p) => (p.id === res.project!.id ? res.project! : p))
  }
  if (res.assistant_config) {
    assistantConfigByProjectId.value = {
      ...assistantConfigByProjectId.value,
      [res.assistant_config.project_id]: res.assistant_config,
    }
  }
  lastCompiledConfigPlan.value = null
  return res
}

export async function loadProjectAssistantConfig(projectId: string): Promise<ProjectAssistantConfigDto | null> {
  if (!projectId || projectId === 'all') return null
  if (!channelBearer.value && !session.accessToken) {
    const cur = assistantConfigByProjectId.value[projectId] ?? {
      project_id: projectId,
      channel_id: 'chn_local',
      enabled: true,
      alert_on_ci_failed: true,
      alert_on_blocked_minutes: 120,
      alert_on_pending_acceptance: 3,
      daily_digest_cron: '',
      last_notified_at: 0,
      updated_at: Date.now(),
    }
    assistantConfigByProjectId.value = { ...assistantConfigByProjectId.value, [projectId]: cur }
    return cur
  }
  try {
    const res = await adapter.rest.call<ProjectAssistantConfigDto>('ProjectAssistantConfigGet', {
      path: { projectId },
    })
    assistantConfigByProjectId.value = { ...assistantConfigByProjectId.value, [projectId]: res }
    return res
  } catch {
    return assistantConfigByProjectId.value[projectId] ?? null
  }
}

export async function patchProjectAssistantConfig(
  projectId: string,
  patch: PatchProjectAssistantConfigRequest,
): Promise<ProjectAssistantConfigDto | null> {
  if (!projectId || projectId === 'all') return null
  if (!channelBearer.value && !session.accessToken) {
    const base = (await loadProjectAssistantConfig(projectId))!
    const next: ProjectAssistantConfigDto = {
      ...base,
      ...patch,
      updated_at: Date.now(),
    }
    assistantConfigByProjectId.value = { ...assistantConfigByProjectId.value, [projectId]: next }
    return next
  }
  const updated = await adapter.rest.call<ProjectAssistantConfigDto, PatchProjectAssistantConfigRequest>(
    'ProjectAssistantConfigPatch',
    { path: { projectId }, body: patch },
  )
  assistantConfigByProjectId.value = { ...assistantConfigByProjectId.value, [projectId]: updated }
  return updated
}

export async function postProjectAssistantDigest(projectId: string): Promise<PostAssistantDigestResponse> {
  if (!channelBearer.value && !session.accessToken) {
    const digest = (await loadProjectAssistantDigest(projectId))!
    return { posted: true, conversation_id: 'cnv_general', message_id: `msg_local_${Date.now().toString(36)}`, digest }
  }
  return adapter.rest.call<PostAssistantDigestResponse>('ProjectAssistantDigestPost', {
    path: { projectId },
  })
}

export async function triggerProjectSquadDispatch(
  projectId: string,
  squadId: string,
  input: TriggerSquadDispatchRequest,
): Promise<TriggerSquadDispatchResponse> {
  if (!channelBearer.value && !session.accessToken) {
    const sq = (persistedSquadsByProjectId.value[projectId] ?? []).find((s) => s.id === squadId)
    return {
      dispatch_id: `dsp_sq_${Date.now().toString(36)}`,
      squad_id: squadId,
      leader_id: sq?.leader_id ?? 'cmp_lead',
      thread_id: `wth_sq_${Date.now().toString(36)}`,
      status: 'running',
      dispatched_live: true,
    }
  }
  return adapter.rest.call<TriggerSquadDispatchResponse, TriggerSquadDispatchRequest>('ProjectSquadDispatch', {
    path: { projectId, squadId },
    body: input,
  })
}

export async function bootstrapProjectRepoWiki(
  projectId: string,
  input: BootstrapRepoWikiRequest = {},
): Promise<BootstrapRepoWikiResponse> {
  if (!channelBearer.value && !session.accessToken) {
    return {
      dispatch_id: `dsp_wiki_${Date.now().toString(36)}`,
      thread_id: `wth_wiki_${Date.now().toString(36)}`,
      dispatched_live: true,
    }
  }
  return adapter.rest.call<BootstrapRepoWikiResponse, BootstrapRepoWikiRequest>('ProjectRepoWikiBootstrap', {
    path: { projectId },
    body: input,
  })
}

export function companionPresetLabel(preset: CompanionPresetKind, isZh: boolean): string {
  switch (preset) {
    case 'personal_companion':
      return isZh ? '私人随行助手' : 'Personal Companion'
    case 'team_collab_companion':
      return isZh ? '带进团队的协作伙伴' : 'Team Collab Companion'
    case 'project_shared_assistant':
      return isZh ? '项目共享伙伴 / 助理' : 'Project Shared Assistant'
    case 'device_dedicated_clone':
      return isZh ? '单机专职分身' : 'Device Dedicated Clone'
  }
}

export function resetProjectsStateForTest(): void {
  resetProjectWorkspaceState()
  issueTrackerConnectors.value = []
  companionPolicies.value = []
  lastCompiledConfigPlan.value = null
}
