import { computed, ref } from 'vue'
import type {
  AutopilotTriggerKind,
  CreateProjectAutopilotRuleRequest,
  CreateProjectRequest,
  CreateProjectScmBindingRequest,
  CreateProjectScmBindingResponse,
  PatchProjectAutopilotRuleRequest,
  PatchProjectRequest,
  ProjectAutopilotRuleDto,
  ProjectAutopilotRulesListResponse,
  ProjectDto,
  ProjectScmBindingDto,
  ProjectScmBindingsListResponse,
  ProjectsListResponse,
  ScmProvider,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, channelBearer, session } from './client'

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

export interface WorkItemComment {
  id: string
  work_item_id: string
  author_id: string
  author_name: string
  author_kind: 'human' | 'ai'
  body: string
  dispatched_target?: string
  created_at: number
}

export const projects = ref<ProjectDto[]>([])
export const activeProjectId = ref<string>('all')
export const scmBindingsByProjectId = ref<Record<string, ProjectScmBindingDto[]>>({})
export const autopilotRulesByProjectId = ref<Record<string, ProjectAutopilotRuleDto[]>>({})
export const projectSquadsByProjectId = ref<Record<string, ProjectSquad[]>>({})
export const commentsByWorkItemId = ref<Record<string, WorkItemComment[]>>({})
export const projectsLoading = ref(false)
export const projectsError = ref<string | null>(null)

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
  if (!channelBearer.value && !session.accessToken) {
    return projects.value
  }
  projectsLoading.value = true
  try {
    const res = await adapter.rest.call<ProjectsListResponse>('ProjectsList', {
      query: spaceId ? { space_id: spaceId } : undefined,
    })
    projects.value = res.items ?? []
    projectsError.value = null
    return projects.value
  } catch (err: unknown) {
    projectsError.value = err instanceof Error ? err.message : String(err)
    return projects.value
  } finally {
    projectsLoading.value = false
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

export function addWorkItemComment(
  workItemId: string,
  input: {
    authorId: string
    authorName: string
    authorKind: 'human' | 'ai'
    body: string
    dispatchedTarget?: string
  },
): WorkItemComment {
  const comment: WorkItemComment = {
    id: `cmt_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
    work_item_id: workItemId,
    author_id: input.authorId,
    author_name: input.authorName,
    author_kind: input.authorKind,
    body: input.body.trim(),
    dispatched_target: input.dispatchedTarget,
    created_at: Date.now(),
  }
  const prev = commentsByWorkItemId.value[workItemId] ?? []
  commentsByWorkItemId.value = {
    ...commentsByWorkItemId.value,
    [workItemId]: [...prev, comment],
  }
  return comment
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

export function resetProjectsStateForTest(): void {
  projects.value = []
  activeProjectId.value = 'all'
  scmBindingsByProjectId.value = {}
  autopilotRulesByProjectId.value = {}
  projectSquadsByProjectId.value = {}
  commentsByWorkItemId.value = {}
  projectsError.value = null
}
