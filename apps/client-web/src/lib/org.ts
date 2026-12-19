import { computed, ref } from 'vue'
import type {
  ApplyOrgDelegationRequest,
  ApplyOrgDelegationResponse,
  AssignDepartmentMemberRequest,
  CompileOrgDelegationRequest,
  CompileOrgDelegationResponse,
  CreateDelegatedAdminRoleRequest,
  CreateDepartmentRequest,
  CreatePermissionSchemeRequest,
  DelegatedAdminRoleDto,
  DelegatedAdminRolesListResponse,
  DelegatedCapability,
  DepartmentDto,
  DepartmentsListResponse,
  EffectivePermissionsSummaryResponse,
  PatchDepartmentRequest,
  PermissionSchemeDto,
  PermissionSchemesListResponse,
  ProjectPermissionBindingDto,
  PutProjectPermissionBindingRequest,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, channelBearer, session } from './client'

export interface DepartmentTreeRow {
  dept: DepartmentDto
  depth: number
}

export const departments = ref<DepartmentDto[]>([])
export const activeDepartmentId = ref<string>('')
export const delegatedRoles = ref<DelegatedAdminRoleDto[]>([])
export const permissionSchemes = ref<PermissionSchemeDto[]>([])
export const projectPermissionBindingsByProjectId = ref<Record<string, ProjectPermissionBindingDto>>({})
export const effectivePermissions = ref<EffectivePermissionsSummaryResponse | null>(null)
export const lastOrgDelegationPlan = ref<CompileOrgDelegationResponse | null>(null)

export const activeDepartment = computed<DepartmentDto | null>(
  () => departments.value.find((d) => d.id === activeDepartmentId.value) ?? null,
)

export const departmentTreeRows = computed<DepartmentTreeRow[]>(() => {
  const byParent = new Map<string, DepartmentDto[]>()
  const idSet = new Set(departments.value.map((d) => d.id))
  for (const d of departments.value) {
    const p = d.parent_id && idSet.has(d.parent_id) ? d.parent_id : ''
    const list = byParent.get(p) ?? []
    list.push(d)
    byParent.set(p, list)
  }
  const rows: DepartmentTreeRow[] = []
  const visited = new Set<string>()
  const walk = (parentId: string, depth: number) => {
    const children = (byParent.get(parentId) ?? []).slice().sort((a, b) => a.sort_order - b.sort_order)
    for (const child of children) {
      if (visited.has(child.id)) continue
      visited.add(child.id)
      rows.push({ dept: child, depth })
      walk(child.id, depth + 1)
    }
  }
  walk('', 0)
  return rows
})

function ensureLocalSchemes(): PermissionSchemeDto[] {
  if (permissionSchemes.value.length > 0) return permissionSchemes.value
  const now = Date.now()
  permissionSchemes.value = [
    {
      id: 'psc_standard_internal',
      channel_id: 'chn_local',
      key: 'standard_internal',
      name: 'Standard Internal Collaboration',
      description: 'Open to department and internal teammates; project admins manage roles.',
      is_builtin: true,
      role_rules: [
        { role_key: 'project_admin', actions: ['project.admin', 'project.write', 'project.read', 'issue.accept', 'preview.publish'] },
        { role_key: 'developer', actions: ['project.read', 'issue.write', 'agent.dispatch'] },
        { role_key: 'viewer', actions: ['project.read'] },
      ],
      created_at: now,
      updated_at: now,
    },
    {
      id: 'psc_confidential_dept',
      channel_id: 'chn_local',
      key: 'confidential_dept',
      name: 'Confidential Department Isolation',
      description: 'Strict department boundary: only explicit role bindings can view or operate.',
      is_builtin: true,
      role_rules: [
        { role_key: 'project_admin', actions: ['project.admin', 'project.write', 'project.read', 'issue.accept'] },
        { role_key: 'developer', actions: ['project.read', 'issue.write', 'agent.dispatch'] },
        { role_key: 'viewer', actions: ['project.read'] },
      ],
      created_at: now,
      updated_at: now,
    },
    {
      id: 'psc_external_guest',
      channel_id: 'chn_local',
      key: 'external_guest_collab',
      name: 'External Guest Collaboration',
      description: 'Project-scoped guests with read/comment visibility and draft-first preview review.',
      is_builtin: true,
      role_rules: [
        { role_key: 'project_admin', actions: ['project.admin', 'project.write', 'project.read', 'preview.publish'] },
        { role_key: 'developer', actions: ['project.read', 'issue.write', 'agent.dispatch'] },
        { role_key: 'viewer', actions: ['project.read', 'issue.comment'] },
      ],
      created_at: now,
      updated_at: now,
    },
  ]
  return permissionSchemes.value
}

export async function loadOrgDepartments(): Promise<DepartmentDto[]> {
  if (!channelBearer.value && !session.accessToken) {
    return departments.value
  }
  try {
    const res = await adapter.rest.call<DepartmentsListResponse>('OrgDepartmentsList')
    departments.value = res.items ?? []
    if (!activeDepartmentId.value && departments.value.length > 0) {
      activeDepartmentId.value = departments.value[0].id
    }
    return departments.value
  } catch {
    return departments.value
  }
}

export async function createOrgDepartment(input: CreateDepartmentRequest): Promise<DepartmentDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const id = `dpt_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`
    const local: DepartmentDto = {
      id,
      channel_id: 'chn_local',
      parent_id: input.parent_id,
      name: input.name.trim(),
      slug: input.slug?.trim() || id,
      description: input.description?.trim() ?? '',
      visibility_mode: input.visibility_mode ?? 'standard',
      allow_parent_lead_inherit: input.allow_parent_lead_inherit ?? true,
      sort_order: input.sort_order ?? departments.value.length,
      head_user_ids: [],
      members: [],
      created_at: now,
      updated_at: now,
    }
    departments.value = [...departments.value, local]
    activeDepartmentId.value = local.id
    return local
  }
  const created = await adapter.rest.call<DepartmentDto, CreateDepartmentRequest>('OrgDepartmentsCreate', {
    body: input,
  })
  departments.value = [...departments.value, created]
  activeDepartmentId.value = created.id
  return created
}

export async function patchOrgDepartment(departmentId: string, patch: PatchDepartmentRequest): Promise<DepartmentDto | null> {
  if (!channelBearer.value && !session.accessToken) {
    const existing = departments.value.find((d) => d.id === departmentId)
    if (!existing) return null
    const updated: DepartmentDto = {
      ...existing,
      ...patch,
      parent_id: patch.parent_id === null ? undefined : (patch.parent_id ?? existing.parent_id),
      updated_at: Date.now(),
    }
    departments.value = departments.value.map((d) => (d.id === departmentId ? updated : d))
    return updated
  }
  const updated = await adapter.rest.call<DepartmentDto, PatchDepartmentRequest>('OrgDepartmentPatch', {
    path: { departmentId },
    body: patch,
  })
  departments.value = departments.value.map((d) => (d.id === departmentId ? updated : d))
  return updated
}

export async function deleteOrgDepartment(departmentId: string): Promise<void> {
  if (channelBearer.value || session.accessToken) {
    await adapter.rest.call('OrgDepartmentDelete', { path: { departmentId } })
  }
  departments.value = departments.value.filter((d) => d.id !== departmentId)
  if (activeDepartmentId.value === departmentId) {
    activeDepartmentId.value = departments.value[0]?.id ?? ''
  }
}

export async function assignDepartmentMember(
  departmentId: string,
  input: AssignDepartmentMemberRequest,
): Promise<DepartmentDto | null> {
  if (!channelBearer.value && !session.accessToken) {
    const dept = departments.value.find((d) => d.id === departmentId)
    if (!dept) return null
    const member = {
      department_id: departmentId,
      user_id: input.user_id.trim(),
      role: input.role ?? ('member' as const),
      is_primary: input.is_primary ?? false,
      title: input.title?.trim() ?? '',
      joined_at: Date.now(),
    }
    const nextMembers = [...dept.members.filter((m) => m.user_id !== member.user_id), member]
    const updated: DepartmentDto = {
      ...dept,
      members: nextMembers,
      head_user_ids: nextMembers.filter((m) => m.role === 'head').map((m) => m.user_id),
      updated_at: Date.now(),
    }
    departments.value = departments.value.map((d) => (d.id === departmentId ? updated : d))
    return updated
  }
  const updated = await adapter.rest.call<DepartmentDto, AssignDepartmentMemberRequest>('OrgDepartmentMemberPut', {
    path: { departmentId },
    body: input,
  })
  departments.value = departments.value.map((d) => (d.id === departmentId ? updated : d))
  return updated
}

export async function removeDepartmentMember(departmentId: string, userId: string): Promise<DepartmentDto | null> {
  if (!channelBearer.value && !session.accessToken) {
    const dept = departments.value.find((d) => d.id === departmentId)
    if (!dept) return null
    const nextMembers = dept.members.filter((m) => m.user_id !== userId)
    const updated: DepartmentDto = {
      ...dept,
      members: nextMembers,
      head_user_ids: nextMembers.filter((m) => m.role === 'head').map((m) => m.user_id),
      updated_at: Date.now(),
    }
    departments.value = departments.value.map((d) => (d.id === departmentId ? updated : d))
    return updated
  }
  const updated = await adapter.rest.call<DepartmentDto>('OrgDepartmentMemberDelete', {
    path: { departmentId, userId },
  })
  departments.value = departments.value.map((d) => (d.id === departmentId ? updated : d))
  return updated
}

export async function loadDelegatedRoles(): Promise<DelegatedAdminRoleDto[]> {
  if (!channelBearer.value && !session.accessToken) {
    return delegatedRoles.value
  }
  try {
    const res = await adapter.rest.call<DelegatedAdminRolesListResponse>('OrgDelegatedRolesList')
    delegatedRoles.value = res.items ?? []
    return delegatedRoles.value
  } catch {
    return delegatedRoles.value
  }
}

export async function createDelegatedRole(input: CreateDelegatedAdminRoleRequest): Promise<DelegatedAdminRoleDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const local: DelegatedAdminRoleDto = {
      id: `dar_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      channel_id: 'chn_local',
      name: input.name.trim(),
      description: input.description?.trim() ?? '',
      parent_role_id: input.parent_role_id,
      capabilities: input.capabilities,
      scope_department_ids: input.scope_department_ids,
      include_sub_departments: input.include_sub_departments ?? true,
      member_user_ids: input.member_user_ids ?? [],
      created_by: 'usr_local',
      created_at: now,
      updated_at: now,
    }
    delegatedRoles.value = [local, ...delegatedRoles.value]
    return local
  }
  const created = await adapter.rest.call<DelegatedAdminRoleDto, CreateDelegatedAdminRoleRequest>(
    'OrgDelegatedRolesCreate',
    { body: input },
  )
  delegatedRoles.value = [created, ...delegatedRoles.value]
  return created
}

export async function deleteDelegatedRole(roleId: string): Promise<void> {
  if (channelBearer.value || session.accessToken) {
    await adapter.rest.call('OrgDelegatedRoleDelete', { path: { roleId } })
  }
  delegatedRoles.value = delegatedRoles.value.filter((r) => r.id !== roleId)
}

export async function loadPermissionSchemes(): Promise<PermissionSchemeDto[]> {
  if (!channelBearer.value && !session.accessToken) {
    return ensureLocalSchemes()
  }
  try {
    const res = await adapter.rest.call<PermissionSchemesListResponse>('OrgPermissionSchemesList')
    permissionSchemes.value = res.items ?? []
    return permissionSchemes.value
  } catch {
    return ensureLocalSchemes()
  }
}

export async function createPermissionScheme(input: CreatePermissionSchemeRequest): Promise<PermissionSchemeDto> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const local: PermissionSchemeDto = {
      id: `psc_${now.toString(36)}`,
      channel_id: 'chn_local',
      key: input.key.trim().toLowerCase(),
      name: input.name.trim(),
      description: input.description?.trim() ?? '',
      is_builtin: false,
      role_rules: input.role_rules,
      created_at: now,
      updated_at: now,
    }
    permissionSchemes.value = [...ensureLocalSchemes(), local]
    return local
  }
  const created = await adapter.rest.call<PermissionSchemeDto, CreatePermissionSchemeRequest>(
    'OrgPermissionSchemesCreate',
    { body: input },
  )
  permissionSchemes.value = [...permissionSchemes.value, created]
  return created
}

export async function putProjectPermissionBinding(
  projectId: string,
  input: PutProjectPermissionBindingRequest,
): Promise<ProjectPermissionBindingDto> {
  if (!channelBearer.value && !session.accessToken) {
    const local: ProjectPermissionBindingDto = {
      project_id: projectId,
      channel_id: 'chn_local',
      department_id: input.department_id ?? undefined,
      scheme_id: input.scheme_id,
      role_bindings: input.role_bindings,
      updated_at: Date.now(),
    }
    projectPermissionBindingsByProjectId.value = {
      ...projectPermissionBindingsByProjectId.value,
      [projectId]: local,
    }
    return local
  }
  const saved = await adapter.rest.call<ProjectPermissionBindingDto, PutProjectPermissionBindingRequest>(
    'ProjectPermissionBindingPut',
    { path: { projectId }, body: input },
  )
  projectPermissionBindingsByProjectId.value = {
    ...projectPermissionBindingsByProjectId.value,
    [projectId]: saved,
  }
  return saved
}

export async function loadEffectivePermissions(userId?: string): Promise<EffectivePermissionsSummaryResponse | null> {
  if (!channelBearer.value && !session.accessToken) {
    const uid = userId || 'usr_local'
    const eff: EffectivePermissionsSummaryResponse = {
      user_id: uid,
      base_role: 'owner',
      is_org_admin: true,
      member_department_ids: departments.value.filter((d) => d.members.some((m) => m.user_id === uid)).map((d) => d.id),
      head_department_ids: departments.value.filter((d) => d.head_user_ids.includes(uid)).map((d) => d.id),
      governed_department_ids: departments.value.map((d) => d.id),
      effective_capabilities: [
        'dept.manage_members',
        'dept.manage_structure',
        'dept.delegate_permissions',
        'dept.manage_projects',
        'dept.manage_agents_nodes',
        'dept.approve_gates',
        'dept.publish_preview',
      ],
      delegated_grants: delegatedRoles.value
        .filter((r) => r.member_user_ids.includes(uid))
        .map((r) => ({
          source_role_id: r.id,
          source_role_name: r.name,
          capabilities: r.capabilities,
          governed_department_ids: r.scope_department_ids,
        })),
    }
    effectivePermissions.value = eff
    return eff
  }
  try {
    const res = await adapter.rest.call<EffectivePermissionsSummaryResponse>('OrgEffectivePermissionsGet', {
      query: userId ? { user_id: userId } : undefined,
    })
    effectivePermissions.value = res
    return res
  } catch {
    return effectivePermissions.value
  }
}

export async function compileOrgDelegation(input: CompileOrgDelegationRequest): Promise<CompileOrgDelegationResponse> {
  if (!channelBearer.value && !session.accessToken) {
    const lower = input.instruction.toLowerCase()
    const matched = departments.value.filter(
      (d) => lower.includes(d.name.toLowerCase()) || lower.includes(d.slug.toLowerCase()),
    )
    const caps: DelegatedCapability[] = []
    if (lower.includes('成员') || lower.includes('member')) caps.push('dept.manage_members')
    if (lower.includes('子部门') || lower.includes('structure')) caps.push('dept.manage_structure')
    if (lower.includes('分权') || lower.includes('delegate')) caps.push('dept.delegate_permissions')
    if (lower.includes('项目') || lower.includes('project')) caps.push('dept.manage_projects')
    if (lower.includes('节点') || lower.includes('伙伴') || lower.includes('node')) caps.push('dept.manage_agents_nodes')
    if (lower.includes('审批') || lower.includes('gate')) caps.push('dept.approve_gates')
    if (lower.includes('预览') || lower.includes('发布') || lower.includes('preview')) caps.push('dept.publish_preview')
    const isConf = lower.includes('机密') || lower.includes('保密') || lower.includes('confidential')
    const scopeIds = matched.map((d) => d.id)
    const proposed =
      caps.length > 0 && scopeIds.length > 0
        ? {
            name: `${matched[0].name} Delegated Admin`,
            capabilities: caps,
            scope_department_ids: scopeIds,
            include_sub_departments: true,
            member_user_ids: [],
          }
        : undefined
    const plan: CompileOrgDelegationResponse = {
      plan_id: `cfg_${Date.now().toString(36)}`,
      summary_md: `Compiled ${caps.length} capabilities across ${scopeIds.length} department(s).`,
      diff_summary: proposed
        ? [
            {
              op: 'add',
              subject_kind: 'department_subtree',
              subject_id: scopeIds.join(','),
              resource_kind: 'department',
              resource_id: scopeIds.join(','),
              after_actions: caps,
              summary: `Create delegated role ${proposed.name}`,
            },
          ]
        : [],
      warnings: matched.length === 0 ? ['No matching department found'] : [],
      proposed_role: proposed,
      confidential_department_ids: isConf && scopeIds.length > 0 ? [scopeIds[0]] : [],
    }
    lastOrgDelegationPlan.value = plan
    return plan
  }
  const res = await adapter.rest.call<CompileOrgDelegationResponse, CompileOrgDelegationRequest>(
    'OrgDelegationCompile',
    { body: input },
  )
  lastOrgDelegationPlan.value = res
  return res
}

export async function applyOrgDelegation(input: ApplyOrgDelegationRequest): Promise<ApplyOrgDelegationResponse> {
  if (!channelBearer.value && !session.accessToken) {
    let created: DelegatedAdminRoleDto | undefined
    if (input.proposed_role) {
      created = await createDelegatedRole(input.proposed_role)
    }
    const updatedConf: string[] = []
    for (const did of input.confidential_department_ids ?? []) {
      await patchOrgDepartment(did, { visibility_mode: 'confidential' })
      updatedConf.push(did)
    }
    lastOrgDelegationPlan.value = null
    return { ok: true, created_role: created, updated_confidential_department_ids: updatedConf }
  }
  const res = await adapter.rest.call<ApplyOrgDelegationResponse, ApplyOrgDelegationRequest>('OrgDelegationApply', {
    body: input,
  })
  await Promise.all([loadOrgDepartments(), loadDelegatedRoles(), loadEffectivePermissions()])
  lastOrgDelegationPlan.value = null
  return res
}

export function delegatedCapabilityLabel(cap: DelegatedCapability, isZh: boolean): string {
  switch (cap) {
    case 'dept.manage_members':
      return isZh ? '管理部门成员' : 'Manage Members'
    case 'dept.manage_structure':
      return isZh ? '维护子部门架构' : 'Manage Sub-Depts'
    case 'dept.delegate_permissions':
      return isZh ? '向下逐级再分权' : 'Re-Delegate (Attenuated)'
    case 'dept.manage_projects':
      return isZh ? '管理部门项目' : 'Manage Projects'
    case 'dept.manage_agents_nodes':
      return isZh ? '管理共享伙伴与节点池' : 'Manage Agents & Nodes'
    case 'dept.approve_gates':
      return isZh ? '审批高危门控' : 'Approve Gates'
    case 'dept.publish_preview':
      return isZh ? '对外发布预览' : 'Publish Previews'
  }
}

export function resetOrgStateForTest(): void {
  departments.value = []
  activeDepartmentId.value = ''
  delegatedRoles.value = []
  permissionSchemes.value = []
  projectPermissionBindingsByProjectId.value = {}
  effectivePermissions.value = null
  lastOrgDelegationPlan.value = null
}
