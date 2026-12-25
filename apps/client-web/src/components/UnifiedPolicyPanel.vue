<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  Activity,
  AlertTriangle,
  Bot,
  Check,
  CheckCircle2,
  Copy,
  KeyRound,
  Link2,
  Lock,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  UserX,
  X,
  XCircle,
} from '@lucide/vue'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import {
  policyApi,
  type AccessReviewDto,
  type AccessTier,
  type ApiTokenDto,
  type MemberSanctionDto,
  type PolicyDecision,
  type ResourceOverrideDto,
  type ResourcePolicyDto,
  type ServicePrincipalDto,
  type ShareLinkDto,
  type WorkflowGuardDto,
} from '../lib/policy'
import { departments } from '../lib/org'
import { agents as permAgents, loadAgents, loadRoles, roles as roleTags } from '../lib/perm'
import { loadProjects, projects } from '../lib/projects'
import { useWorkspaceStore } from '../stores/workspace'

const props = withDefaults(defineProps<{ locale?: string }>(), { locale: 'zh-CN' })
const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const workspace = useWorkspaceStore()

type TabKey = 'explain' | 'resource' | 'agent' | 'workflow' | 'governance'
const activeTab = ref<TabKey>('explain')
const loading = ref(false)
const notice = ref('')
const errMsg = ref('')

// One-time secret banner (copyable, never auto-dismissed)
const createdToken = ref<{ label: string; value: string } | null>(null)
const tokenCopied = ref(false)

// Two-step destructive confirmation (replaces native window.confirm)
const pendingConfirm = ref<{
  id: string
  title: string
  detail: string
  confirmLabel: string
  run: () => Promise<void>
} | null>(null)

// Live entity pickers (no blind ID guessing)
const memberOptions = computed(() => {
  const seen = new Set<string>()
  const list: Array<{ value: string; label: string }> = []
  for (const m of workspace.directoryMembers) {
    if (!m.user_id || seen.has(m.user_id)) continue
    seen.add(m.user_id)
    const display = m.display_name || m.handle || m.user_id
    list.push({ value: m.user_id, label: m.handle && m.display_name ? `${display} (@${m.handle})` : display })
  }
  return list
})

const explainActorOptions = computed(() => [
  { value: '', label: copy('当前登录用户（自己）', 'Current user (self)') },
  ...memberOptions.value,
])

const projectOptions = computed(() =>
  projects.value.map((p) => ({ value: p.id, label: p.name || p.id })),
)

const conversationOptions = computed(() =>
  workspace.visibleConversations
    .filter((c) => !c.archived)
    .map((c) => ({ value: c.id, label: c.title || c.id })),
)

const agentOptions = computed(() => {
  const seen = new Set<string>()
  const list: Array<{ value: string; label: string }> = []
  for (const a of permAgents.value) {
    if (!a.id || seen.has(a.id)) continue
    seen.add(a.id)
    list.push({ value: a.id, label: a.display_name || a.handle || a.id })
  }
  for (const c of workspace.chatAgents) {
    if (!c.companion_id || seen.has(c.companion_id)) continue
    seen.add(c.companion_id)
    list.push({ value: c.companion_id, label: c.name || c.companion_id })
  }
  return list
})

const roleTagOptions = computed(() =>
  roleTags.value.map((r) => ({ value: r.id, label: r.name })),
)

const deptOptions = computed(() =>
  departments.value.map((d) => ({ value: d.id, label: d.name })),
)

const resourceKindOptions = computed(() => [
  { value: 'project', label: copy('项目容器 (Project)', 'Project') },
  { value: 'conversation', label: copy('群聊/频道 (Conversation)', 'Conversation') },
  { value: 'knowledge_card', label: copy('知识文档 (Knowledge Card)', 'Knowledge Card') },
  { value: 'work_item', label: copy('工作项 (Work Item)', 'Work Item') },
  { value: 'canvas_board', label: copy('画板 (Canvas Board)', 'Canvas Board') },
  { value: 'asset', label: copy('资产附件 (Asset)', 'Asset') },
])

function resourceIdOptionsFor(kind: string): Array<{ value: string; label: string }> {
  if (kind === 'project') return projectOptions.value
  if (kind === 'conversation') return conversationOptions.value
  return []
}

const actionOptions = computed(() => [
  { value: 'project.read', label: copy('查看项目 (project.read)', 'Read project') },
  { value: 'project.write', label: copy('管理项目 (project.write)', 'Manage project') },
  { value: 'issue.read', label: copy('查看工作项 (issue.read)', 'Read issue') },
  { value: 'issue.write', label: copy('编辑工作项 (issue.write)', 'Edit issue') },
  { value: 'doc.read', label: copy('浏览文档 (doc.read)', 'Read doc') },
  { value: 'doc.write', label: copy('编辑文档 (doc.write)', 'Edit doc') },
  { value: 'doc.delete', label: copy('删除文档 (doc.delete)', 'Delete doc') },
  { value: 'asset.read', label: copy('查看资产 (asset.read)', 'Read asset') },
  { value: 'asset.write', label: copy('上传资产 (asset.write)', 'Write asset') },
  { value: 'canvas.read', label: copy('查看画板 (canvas.read)', 'Read canvas') },
  { value: 'canvas.write', label: copy('编辑画板 (canvas.write)', 'Edit canvas') },
  { value: 'agent.invoke', label: copy('调用 Agent (agent.invoke)', 'Invoke agent') },
])

const securityLevelOptions = computed(() => [
  { value: 'public', label: copy('公开（工作区内可见）', 'Public (workspace)') },
  { value: 'internal', label: copy('内部（默认成员可见）', 'Internal (members)') },
  { value: 'restricted', label: copy('受限（需明确授权）', 'Restricted (explicit ACL)') },
  { value: 'confidential', label: copy('机密（最小授权隔离）', 'Confidential (strict)') },
])

const accessTierOptions = computed<Array<{ value: AccessTier; label: string }>>(() => [
  { value: 'view', label: copy('仅浏览 (View)', 'Can view') },
  { value: 'comment', label: copy('可评论 (Comment)', 'Can comment') },
  { value: 'suggest', label: copy('可建议 (Suggest)', 'Can suggest') },
  { value: 'edit', label: copy('可编辑 (Edit)', 'Can edit') },
  { value: 'admin', label: copy('完全管理 (Admin)', 'Full access') },
])

const sanctionKindOptions = computed(() => [
  { value: 'mute', label: copy('禁言（不可发言）', 'Mute (cannot post)') },
  { value: 'readonly', label: copy('只读（仅可浏览）', 'Read-only') },
  { value: 'slowmode', label: copy('慢速限制（限频发言）', 'Slowmode') },
  { value: 'ban', label: copy('封禁（完全禁止访问）', 'Ban (block access)') },
])

const agentVisOptions = computed(() => [
  { value: 'workspace', label: copy('工作区全员可用', 'Workspace-wide') },
  { value: 'specific_subjects', label: copy('仅授权主体可用', 'Specific subjects only') },
  { value: 'private_owner', label: copy('仅 Owner 个人可用', 'Owner private only') },
])

const agentMemoryOptions = computed(() => [
  { value: 'project_isolated', label: copy('按项目隔离记忆', 'Project isolated') },
  { value: 'agent_private', label: copy('仅 Agent 私有记忆', 'Agent private only') },
  { value: 'shared_space', label: copy('空间内共享记忆', 'Shared across space') },
])

const subjectKindOptions = computed(() => [
  { value: 'user', label: copy('成员', 'Member') },
  { value: 'role_tag', label: copy('角色标签', 'Role tag') },
  { value: 'department', label: copy('部门', 'Department') },
  { value: 'everyone_member', label: copy('全体正式成员', 'All members') },
])

const tabs = computed(() => [
  { key: 'explain' as TabKey, label: copy('溯源与预演', 'Explain & Preview'), icon: Activity },
  { key: 'resource' as TabKey, label: copy('资源与覆写', 'Resource ACL'), icon: Lock },
  { key: 'agent' as TabKey, label: copy('Agent 安全', 'Agent Safety'), icon: Bot },
  { key: 'workflow' as TabKey, label: copy('流转与处罚', 'Guards & Sanctions'), icon: ShieldAlert },
  { key: 'governance' as TabKey, label: copy('外链/令牌/离职', 'Links, Tokens & Audit'), icon: KeyRound },
])

function clearMsgs() {
  notice.value = ''
  errMsg.value = ''
}

function flashNotice(msg: string) {
  notice.value = msg
  errMsg.value = ''
  window.setTimeout(() => {
    if (notice.value === msg) notice.value = ''
  }, 3200)
}

function subjectLabel(kind: string, id: string): string {
  if (kind === 'everyone_member') return copy('全体正式成员', 'All members')
  if (kind === 'user') return memberOptions.value.find((m) => m.value === id)?.label ?? id
  if (kind === 'role_tag') return roleTagOptions.value.find((r) => r.value === id)?.label ?? id
  if (kind === 'department') return deptOptions.value.find((d) => d.value === id)?.label ?? id
  return id
}

function accessTierLabel(tier: string): string {
  if (tier === 'none') return copy('无权限 (None)', 'No access')
  return accessTierOptions.value.find((t) => t.value === tier)?.label ?? tier
}

function resourceLabel(kind: string, id: string): string {
  if (kind === 'project') return projectOptions.value.find((p) => p.value === id)?.label ?? id
  if (kind === 'conversation') return conversationOptions.value.find((c) => c.value === id)?.label ?? id
  const kindMap: Record<string, string> = {
    knowledge_card: copy('文档', 'Doc'),
    work_item: copy('工作项', 'Issue'),
    canvas_board: copy('画板', 'Canvas'),
    asset: copy('资产', 'Asset'),
  }
  return `${kindMap[kind] ?? kind}: ${id}`
}

function traceLayerLabel(layer: string): string {
  const map: Record<string, [string, string]> = {
    state_gate: ['状态门禁', 'State Gate'],
    sanction: ['临时处罚', 'Sanction'],
    explicit_deny: ['显式拒绝', 'Explicit Deny'],
    lock_gate: ['锁定保护', 'Lock Gate'],
    agent_policy: ['Agent 策略', 'Agent Policy'],
    dual_boundary: ['双重边界', 'Dual Boundary'],
    budget_gate: ['预算熔断', 'Budget Gate'],
    resource_override: ['三态覆写', 'Override'],
    role_hierarchy: ['角色与分权', 'Role Hierarchy'],
    project_scheme: ['项目权限方案', 'Project Scheme'],
    delegated_admin: ['分级管理员', 'Delegated Admin'],
    ownership: ['资源归属权', 'Ownership'],
    parent_inherit: ['父级继承', 'Inheritance'],
    default: ['默认策略', 'Default'],
  }
  const hit = map[layer]
  return hit ? copy(hit[0], hit[1]) : layer
}

function reasonCodeLabel(code: string): string {
  const map: Record<string, [string, string]> = {
    space_admin_role: ['空间管理员身份', 'Space admin role'],
    explicit_deny_override: ['命中显式拒绝', 'Explicit deny override'],
    explicit_allow_override: ['命中显式允许', 'Explicit allow override'],
    private_container_denied: ['私有容器隔离拒绝', 'Private container'],
    active_sanction_ban: ['处于封禁处罚中', 'Active ban'],
    active_sanction_mute: ['处于禁言处罚中', 'Active mute'],
    active_sanction_readonly: ['处于只读处罚中', 'Active read-only'],
    resource_locked: ['资源已锁定', 'Resource locked'],
    dual_boundary_denied: ['双重边界校验拒绝', 'Dual boundary'],
    default_member_allow: ['成员默认允许', 'Default member allow'],
    guest_denied: ['访客默认拒绝', 'Guest default deny'],
  }
  const hit = map[code]
  return hit ? copy(hit[0], hit[1]) : code
}

function sanctionLabel(kind: string): string {
  return sanctionKindOptions.value.find((s) => s.value === kind)?.label ?? kind
}

function formatExpiry(ts?: number): string {
  if (!ts) return copy('永久', 'Never')
  const ms = ts > 1e12 ? ts : ts * 1000
  return new Date(ms).toLocaleDateString(isZh.value ? 'zh-CN' : 'en-US')
}

async function copySecret(text: string) {
  try {
    await navigator.clipboard.writeText(text)
    tokenCopied.value = true
    window.setTimeout(() => {
      tokenCopied.value = false
    }, 1800)
  } catch {
    errMsg.value = copy('复制失败，请手动选中复制', 'Copy failed, please copy manually')
  }
}

// --- Tab 1: Explain & Impact Preview ---
const exActor = ref('')
const exKind = ref('project')
const exId = ref('')
const exAction = ref('project.read')
const decision = ref<PolicyDecision | null>(null)
const impactResult = ref<{ will_gain_access: string[]; will_lose_access: string[]; warnings: string[] } | null>(null)

async function runExplain() {
  if (!exId.value.trim()) {
    errMsg.value = copy('请先选择或填写资源 ID', 'Select or enter a resource ID first')
    return
  }
  clearMsgs()
  try {
    decision.value = await policyApi.explain({
      actor_user_id: exActor.value.trim() || undefined,
      resource_kind: exKind.value.trim(),
      resource_id: exId.value.trim(),
      action: exAction.value.trim(),
    })
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function runImpact() {
  if (!exId.value.trim()) {
    errMsg.value = copy('请先选择或填写资源 ID', 'Select or enter a resource ID first')
    return
  }
  clearMsgs()
  try {
    impactResult.value = await policyApi.impactPreview({
      resource_kind: exKind.value.trim(),
      resource_id: exId.value.trim(),
      action: exAction.value.trim(),
      proposed_effect: 'private',
    })
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

// --- Tab 2: Resource Policy (with auto-load & Discord-style unsaved changes bar) ---
const resKind = ref('project')
const resId = ref('')
const resBaseline = ref<ResourcePolicyDto | null>(null)
const resPrivate = ref(false)
const resLocked = ref(false)
const resProtected = ref(false)
const resInherit = ref(true)
const resSlowmode = ref('0')
const resSecLevel = ref('internal')
const resDefaultTier = ref<AccessTier>('edit')
const resOverrides = ref<ResourceOverrideDto[]>([])

const ovrSubjKind = ref('user')
const ovrSubjId = ref('')
const ovrEffect = ref<'allow' | 'deny' | 'inherit'>('allow')
const ovrTier = ref<AccessTier>('view')

const resDirty = computed(() => {
  if (!resId.value.trim() || !resBaseline.value) return false
  const b = resBaseline.value
  return (
    resPrivate.value !== Boolean(b.is_private) ||
    resLocked.value !== Boolean(b.is_locked) ||
    resProtected.value !== Boolean(b.protected_content) ||
    resInherit.value !== (b.inherit_parent !== false) ||
    (Number(resSlowmode.value) || 0) !== (b.slowmode_seconds || 0) ||
    resSecLevel.value !== (b.security_level || 'internal') ||
    resDefaultTier.value !== (b.default_access_level || 'edit')
  )
})

function applyResDto(dto: ResourcePolicyDto) {
  resBaseline.value = dto
  resPrivate.value = Boolean(dto.is_private)
  resLocked.value = Boolean(dto.is_locked)
  resProtected.value = Boolean(dto.protected_content)
  resInherit.value = dto.inherit_parent !== false
  resSlowmode.value = String(dto.slowmode_seconds || 0)
  resSecLevel.value = dto.security_level || 'internal'
  resDefaultTier.value = dto.default_access_level || 'edit'
}

function resetResourceDraft() {
  if (resBaseline.value) applyResDto(resBaseline.value)
}

async function loadResourcePolicy() {
  if (!resId.value.trim()) {
    resBaseline.value = null
    resOverrides.value = []
    return
  }
  try {
    const [dto, ovr] = await Promise.all([
      policyApi.getResourcePolicy(resKind.value.trim(), resId.value.trim()),
      policyApi.listOverrides(resKind.value.trim(), resId.value.trim()),
    ])
    applyResDto(dto)
    resOverrides.value = ovr.items || []
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

watch([resKind, resId], () => {
  void loadResourcePolicy()
})

watch(resKind, (k) => {
  const opts = resourceIdOptionsFor(k)
  if (opts.length > 0 && !opts.some((o) => o.value === resId.value)) {
    resId.value = opts[0].value
  }
})

watch(exKind, (k) => {
  const opts = resourceIdOptionsFor(k)
  if (opts.length > 0 && !opts.some((o) => o.value === exId.value)) {
    exId.value = opts[0].value
  }
})

async function saveResourcePolicy() {
  if (!resId.value.trim()) {
    errMsg.value = copy('请先选择资源', 'Select a resource first')
    return
  }
  clearMsgs()
  try {
    const saved = await policyApi.putResourcePolicy(resKind.value.trim(), resId.value.trim(), {
      is_private: resPrivate.value,
      is_locked: resLocked.value,
      protected_content: resProtected.value,
      inherit_parent: resInherit.value,
      slowmode_seconds: Number(resSlowmode.value) || 0,
      security_level: resSecLevel.value,
      default_access_level: resDefaultTier.value,
    })
    applyResDto(saved)
    flashNotice(copy('资源策略已保存并立即生效', 'Resource policy saved'))
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function saveOverride() {
  if (!resId.value.trim()) {
    errMsg.value = copy('请先选择目标资源', 'Select a target resource first')
    return
  }
  const targetSubj = ovrSubjKind.value === 'everyone_member' ? '*' : ovrSubjId.value.trim()
  if (!targetSubj) {
    errMsg.value = copy('请选择或输入覆写主体', 'Select or enter a subject')
    return
  }
  clearMsgs()
  try {
    await policyApi.putOverride({
      resource_kind: resKind.value.trim(),
      resource_id: resId.value.trim(),
      subject_kind: ovrSubjKind.value,
      subject_id: targetSubj,
      action: '*',
      effect: ovrEffect.value,
      access_level: ovrTier.value,
    })
    ovrSubjId.value = ''
    flashNotice(copy('三态覆写已应用', '3-state override applied'))
    await loadResourcePolicy()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

function requestDeleteOverride(ovr: ResourceOverrideDto) {
  pendingConfirm.value = {
    id: `ovr:${ovr.id}`,
    title: copy('移除此条覆写规则？', 'Remove this override?'),
    detail: `${subjectLabel(ovr.subject_kind, ovr.subject_id)} → ${ovr.effect} (${accessTierLabel(ovr.access_level)})`,
    confirmLabel: copy('移除规则', 'Remove'),
    run: async () => {
      await policyApi.deleteOverride(ovr.id)
      flashNotice(copy('覆写规则已移除', 'Override removed'))
      await loadResourcePolicy()
    },
  }
}

// --- Tab 3: Agent Policy (with auto-load & unsaved bar) ---
const agentId = ref('')
const agentBaseline = ref<{
  visibility_scope: 'private_owner' | 'specific_subjects' | 'workspace'
  enforce_dual_boundary: boolean
  memory_scope_mode: 'project_isolated' | 'agent_private' | 'shared_space'
  secret_rotation_only_owner: boolean
  daily_budget_tokens: number
  monthly_budget_cents: number
} | null>(null)
const agentVis = ref<'private_owner' | 'specific_subjects' | 'workspace'>('workspace')
const agentDual = ref(true)
const agentMemory = ref<'project_isolated' | 'agent_private' | 'shared_space'>('project_isolated')
const agentSecretLock = ref(true)
const agentDailyTokens = ref('0')
const agentMonthlyCents = ref('0')
const agentUsedTokens = ref(0)
const agentUsedCents = ref(0)

const agentDirty = computed(() => {
  if (!agentId.value.trim() || !agentBaseline.value) return false
  const b = agentBaseline.value
  return (
    agentVis.value !== b.visibility_scope ||
    agentDual.value !== b.enforce_dual_boundary ||
    agentMemory.value !== b.memory_scope_mode ||
    agentSecretLock.value !== b.secret_rotation_only_owner ||
    (Number(agentDailyTokens.value) || 0) !== b.daily_budget_tokens ||
    (Number(agentMonthlyCents.value) || 0) !== b.monthly_budget_cents
  )
})

function resetAgentDraft() {
  if (!agentBaseline.value) return
  const b = agentBaseline.value
  agentVis.value = b.visibility_scope
  agentDual.value = b.enforce_dual_boundary
  agentMemory.value = b.memory_scope_mode
  agentSecretLock.value = b.secret_rotation_only_owner
  agentDailyTokens.value = String(b.daily_budget_tokens)
  agentMonthlyCents.value = String(b.monthly_budget_cents)
}

async function loadAgentPolicy() {
  if (!agentId.value.trim()) {
    agentBaseline.value = null
    return
  }
  try {
    const p = await policyApi.getAgentPolicy(agentId.value.trim())
    agentBaseline.value = {
      visibility_scope: p.visibility_scope || 'workspace',
      enforce_dual_boundary: p.enforce_dual_boundary !== false,
      memory_scope_mode: p.memory_scope_mode || 'project_isolated',
      secret_rotation_only_owner: p.secret_rotation_only_owner !== false,
      daily_budget_tokens: p.daily_budget_tokens || 0,
      monthly_budget_cents: p.monthly_budget_cents || 0,
    }
    agentUsedTokens.value = p.tokens_used_today || 0
    agentUsedCents.value = p.spend_used_month_cents || 0
    resetAgentDraft()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

watch(agentId, () => {
  void loadAgentPolicy()
})

async function saveAgentPolicy() {
  if (!agentId.value.trim()) {
    errMsg.value = copy('请先选择 Agent', 'Select an agent first')
    return
  }
  clearMsgs()
  try {
    await policyApi.putAgentPolicy(agentId.value.trim(), {
      visibility_scope: agentVis.value,
      enforce_dual_boundary: agentDual.value,
      memory_scope_mode: agentMemory.value,
      secret_rotation_only_owner: agentSecretLock.value,
      daily_budget_tokens: Number(agentDailyTokens.value) || 0,
      monthly_budget_cents: Number(agentMonthlyCents.value) || 0,
    })
    agentBaseline.value = {
      visibility_scope: agentVis.value,
      enforce_dual_boundary: agentDual.value,
      memory_scope_mode: agentMemory.value,
      secret_rotation_only_owner: agentSecretLock.value,
      daily_budget_tokens: Number(agentDailyTokens.value) || 0,
      monthly_budget_cents: Number(agentMonthlyCents.value) || 0,
    }
    flashNotice(copy('Agent 安全策略已保存', 'Agent policy saved'))
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

// --- Tab 4: Workflow Guards & Sanctions ---
const guards = ref<WorkflowGuardDto[]>([])
const sanctions = ref<MemberSanctionDto[]>([])
const wfProjId = ref('')
const wfKind = ref<'transition' | 'field_edit'>('transition')
const wfFrom = ref('in_progress')
const wfTo = ref('done')
const wfField = ref('priority')
const wfRoles = ref('owner,admin')
const sncUserId = ref('')
const sncKind = ref<'mute' | 'ban' | 'readonly' | 'slowmode'>('mute')
const sncReason = ref('')

const stateOptions = computed(() => [
  { value: 'todo', label: copy('待处理 (todo)', 'To do') },
  { value: 'in_progress', label: copy('进行中 (in_progress)', 'In progress') },
  { value: 'in_review', label: copy('评审中 (in_review)', 'In review') },
  { value: 'done', label: copy('已完成 (done)', 'Done') },
  { value: 'blocked', label: copy('阻塞 (blocked)', 'Blocked') },
])

const fieldOptions = computed(() => [
  { value: 'priority', label: copy('优先级 (priority)', 'Priority') },
  { value: 'assignee_id', label: copy('负责人 (assignee_id)', 'Assignee') },
  { value: 'due_at', label: copy('截止日期 (due_at)', 'Due date') },
])

async function addGuard() {
  clearMsgs()
  try {
    await policyApi.saveWorkflowGuard({
      project_id: wfProjId.value.trim(),
      guard_kind: wfKind.value,
      from_state: wfKind.value === 'transition' ? wfFrom.value.trim() : '',
      to_state: wfKind.value === 'transition' ? wfTo.value.trim() : '',
      field_name: wfKind.value === 'field_edit' ? wfField.value.trim() : '',
      allowed_roles: wfRoles.value.split(',').map((x) => x.trim()).filter(Boolean),
      enabled: true,
    })
    flashNotice(copy('流转/字段守卫已创建', 'Guard created'))
    await loadTabLists()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

function requestDeleteGuard(g: WorkflowGuardDto) {
  pendingConfirm.value = {
    id: `guard:${g.id}`,
    title: copy('删除该流转守卫规则？', 'Delete this guard rule?'),
    detail: g.guard_kind === 'transition' ? `${g.from_state} → ${g.to_state}` : `${copy('字段', 'Field')}: ${g.field_name}`,
    confirmLabel: copy('删除守卫', 'Delete'),
    run: async () => {
      await policyApi.deleteWorkflowGuard(g.id)
      flashNotice(copy('守卫规则已删除', 'Guard deleted'))
      await loadTabLists()
    },
  }
}

async function addSanction() {
  if (!sncUserId.value.trim()) {
    errMsg.value = copy('请先选择目标成员', 'Select a member first')
    return
  }
  const apply = async () => {
    await policyApi.createSanction({
      user_id: sncUserId.value.trim(),
      scope_kind: 'space',
      kind: sncKind.value,
      reason: sncReason.value.trim(),
    })
    sncReason.value = ''
    flashNotice(copy('临时处罚已生效', 'Sanction applied'))
    await loadTabLists()
  }
  if (sncKind.value === 'ban') {
    const label = memberOptions.value.find((m) => m.value === sncUserId.value)?.label ?? sncUserId.value
    pendingConfirm.value = {
      id: `ban:${sncUserId.value}`,
      title: copy('确认封禁该成员？', 'Confirm member ban?'),
      detail: copy(
        `封禁「${label}」后将立即阻止其对空间的读写访问，直至人工解除或到期。`,
        `Banning ${label} immediately blocks workspace access until lifted or expired.`,
      ),
      confirmLabel: copy('确认封禁', 'Confirm Ban'),
      run: apply,
    }
    return
  }
  clearMsgs()
  try {
    await apply()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

function requestRevokeSanction(s: MemberSanctionDto) {
  const label = memberOptions.value.find((m) => m.value === s.user_id)?.label ?? s.user_id
  pendingConfirm.value = {
    id: `snc:${s.id}`,
    title: copy('解除该成员的临时处罚？', 'Lift this sanction?'),
    detail: `${label} · ${sanctionLabel(s.kind)}`,
    confirmLabel: copy('解除处罚', 'Lift'),
    run: async () => {
      await policyApi.revokeSanction(s.id)
      flashNotice(copy('临时处罚已解除', 'Sanction lifted'))
      await loadTabLists()
    },
  }
}

// --- Tab 5: Governance (Share links, Service principals, PATs, Offboarding, Reviews) ---
const shareLinks = ref<ShareLinkDto[]>([])
const servicePrincipals = ref<ServicePrincipalDto[]>([])
const apiTokens = ref<ApiTokenDto[]>([])
const reviews = ref<AccessReviewDto[]>([])
const lnkKind = ref('knowledge_card')
const lnkId = ref('')
const lnkPw = ref('')
const spName = ref('')
const spScopes = ref('work:read,work:comment')
const patName = ref('')
const patScopes = ref('work:read')
const offTarget = ref('')
const offReassign = ref('')
const revTitle = ref('')

async function createShare() {
  if (!lnkId.value.trim()) {
    errMsg.value = copy('请填写要分享的资源 ID', 'Enter the resource ID to share')
    return
  }
  clearMsgs()
  try {
    const res = await policyApi.createShareLink({
      resource_kind: lnkKind.value,
      resource_id: lnkId.value.trim(),
      access_level: 'view',
      watermark_enabled: true,
      no_index: true,
      password: lnkPw.value,
    })
    lnkPw.value = ''
    createdToken.value = { label: copy('外部加密分享令牌（仅展示一次）', 'External share token (shown once)'), value: res.token }
    tokenCopied.value = false
    await loadTabLists()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

function requestRevokeShare(l: ShareLinkDto) {
  pendingConfirm.value = {
    id: `lnk:${l.id}`,
    title: copy('吊销此外部链接？', 'Revoke this share link?'),
    detail: `${l.resource_kind}:${l.resource_id} (${copy('已访问', 'uses')}: ${l.use_count})`,
    confirmLabel: copy('立即吊销', 'Revoke'),
    run: async () => {
      await policyApi.revokeShareLink(l.id)
      flashNotice(copy('外部链接已吊销', 'Share link revoked'))
      await loadTabLists()
    },
  }
}

async function createSP() {
  if (!spName.value.trim()) {
    errMsg.value = copy('请输入服务身份名称', 'Enter a service principal name')
    return
  }
  clearMsgs()
  try {
    const res = await policyApi.createServicePrincipal({
      name: spName.value.trim(),
      kind: 'autopilot',
      scopes: spScopes.value.split(',').map((x) => x.trim()).filter(Boolean),
    })
    spName.value = ''
    createdToken.value = { label: copy('服务身份密钥（仅展示一次）', 'Service Principal token (shown once)'), value: res.token }
    tokenCopied.value = false
    await loadTabLists()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

function requestRevokeSP(sp: ServicePrincipalDto) {
  pendingConfirm.value = {
    id: `sp:${sp.id}`,
    title: copy('吊销服务身份？', 'Revoke service principal?'),
    detail: `${sp.name} (${sp.token_prefix}…)`,
    confirmLabel: copy('吊销密钥', 'Revoke'),
    run: async () => {
      await policyApi.revokeServicePrincipal(sp.id)
      flashNotice(copy('服务身份已吊销', 'Service principal revoked'))
      await loadTabLists()
    },
  }
}

async function createPAT() {
  if (!patName.value.trim()) {
    errMsg.value = copy('请输入令牌名称', 'Enter a PAT name')
    return
  }
  clearMsgs()
  try {
    const res = await policyApi.createApiToken({
      name: patName.value.trim(),
      scopes: patScopes.value.split(',').map((x) => x.trim()).filter(Boolean),
    })
    patName.value = ''
    createdToken.value = { label: copy('个人访问令牌 PAT（仅展示一次）', 'Personal Access Token (shown once)'), value: res.token }
    tokenCopied.value = false
    await loadTabLists()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

function requestRevokePAT(t: ApiTokenDto) {
  pendingConfirm.value = {
    id: `pat:${t.id}`,
    title: copy('吊销此个人访问令牌？', 'Revoke this PAT?'),
    detail: `${t.name} (${t.token_prefix}…)`,
    confirmLabel: copy('立即吊销', 'Revoke'),
    run: async () => {
      await policyApi.revokeApiToken(t.id)
      flashNotice(copy('PAT 已吊销', 'PAT revoked'))
      await loadTabLists()
    },
  }
}

function requestOffboard() {
  if (!offTarget.value.trim()) {
    errMsg.value = copy('请选择要离职交接的成员', 'Select the departing member')
    return
  }
  const targetName = memberOptions.value.find((m) => m.value === offTarget.value)?.label ?? offTarget.value
  const reassignName = offReassign.value
    ? (memberOptions.value.find((m) => m.value === offReassign.value)?.label ?? offReassign.value)
    : copy('未指定（仅吊销）', 'None (revoke only)')
  pendingConfirm.value = {
    id: `offboard:${offTarget.value}`,
    title: copy('确认执行一键离职交接？', 'Confirm atomic offboarding?'),
    detail: copy(
      `将立即移除「${targetName}」的所有角色授权与令牌，并将其资产与 Agent 移交给「${reassignName}」。此操作不可撤销。`,
      `Immediately strips all roles/tokens for ${targetName} and reassigns owned assets/agents to ${reassignName}. This cannot be undone.`,
    ),
    confirmLabel: copy('确认离职并交接', 'Confirm Offboard'),
    run: async () => {
      await policyApi.executeOffboarding(offTarget.value.trim(), offReassign.value.trim())
      offTarget.value = ''
      offReassign.value = ''
      flashNotice(copy('离职交接与全端吊销已执行', 'Offboarding completed'))
      await loadTabLists()
    },
  }
}

async function executePendingConfirm() {
  if (!pendingConfirm.value) return
  const action = pendingConfirm.value.run
  pendingConfirm.value = null
  clearMsgs()
  try {
    await action()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function startReview() {
  clearMsgs()
  try {
    await policyApi.createAccessReview(revTitle.value.trim() || copy('季度权限复核', 'Quarterly Access Review'))
    revTitle.value = ''
    flashNotice(copy('权限复核活动已发起', 'Access review created'))
    await loadTabLists()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function decideItem(reviewId: string, itemId: string, d: 'keep' | 'revoke') {
  clearMsgs()
  try {
    await policyApi.decideReviewItem(reviewId, itemId, d)
    await loadTabLists()
  } catch (e: unknown) {
    errMsg.value = e instanceof Error ? e.message : String(e)
  }
}

async function loadTabLists() {
  loading.value = true
  try {
    const [g, s, l, sp, t, r] = await Promise.all([
      policyApi.listWorkflowGuards().catch(() => ({ items: [] })),
      policyApi.listSanctions().catch(() => ({ items: [] })),
      policyApi.listShareLinks().catch(() => ({ items: [] })),
      policyApi.listServicePrincipals().catch(() => ({ items: [] })),
      policyApi.listApiTokens().catch(() => ({ items: [] })),
      policyApi.listAccessReviews().catch(() => ({ items: [] })),
    ])
    guards.value = g.items || []
    sanctions.value = s.items || []
    shareLinks.value = l.items || []
    servicePrincipals.value = sp.items || []
    apiTokens.value = t.items || []
    reviews.value = r.items || []
  } finally {
    loading.value = false
  }
}

async function hydrateEntities() {
  await Promise.allSettled([
    workspace.refreshDirectory(),
    loadProjects(workspace.activeBackendSpaceId),
    loadAgents(),
    loadRoles(),
  ])
  if (!resId.value && projectOptions.value.length > 0) {
    resId.value = projectOptions.value[0].value
  }
  if (!exId.value && projectOptions.value.length > 0) {
    exId.value = projectOptions.value[0].value
  }
  if (!agentId.value && agentOptions.value.length > 0) {
    agentId.value = agentOptions.value[0].value
  }
}

onMounted(() => {
  void Promise.all([hydrateEntities(), loadTabLists()])
})
</script>

<template>
  <section class="up-root" data-testid="unified-policy-panel">
    <header class="up-head">
      <div>
        <div class="up-title-row">
          <ShieldCheck :size="16" class="up-accent-icon" aria-hidden="true" />
          <h3>{{ copy('统一权限引擎（P0 · P1 · P2）', 'Unified Policy Engine (P0 · P1 · P2)') }}</h3>
        </div>
        <p class="up-subtitle">
          {{
            copy(
              '单一 9 层裁决链：融合三态覆写、临时处罚、五档文档 ACL、外链保护、流转守卫、Agent 双重边界与预算熔断、服务令牌与原子离职交接。',
              'Single 9-layer engine uniting 3-state ACL overrides, sanctions, 5-tier doc access, share links, workflow guards, AI agent dual boundaries, tokens, and offboarding.',
            )
          }}
        </p>
      </div>
      <UiButton variant="ghost" size="xs" :disabled="loading" :aria-label="copy('刷新数据', 'Refresh')" @click="loadTabLists">
        <RefreshCw :size="13" :class="{ 'up-spin': loading }" />
      </UiButton>
    </header>

    <nav class="up-tabs" role="tablist">
      <button
        v-for="tab in tabs"
        :key="tab.key"
        type="button"
        role="tab"
        :aria-selected="activeTab === tab.key"
        class="up-tab"
        :class="{ 'is-active': activeTab === tab.key }"
        @click="activeTab = tab.key"
      >
        <component :is="tab.icon" :size="13" aria-hidden="true" />
        <span>{{ tab.label }}</span>
      </button>
    </nav>

    <div v-if="notice" class="up-alert up-alert--ok" role="status">
      <CheckCircle2 :size="14" aria-hidden="true" />
      <span>{{ notice }}</span>
    </div>
    <div v-if="errMsg" class="up-alert up-alert--err" role="alert">
      <AlertTriangle :size="14" aria-hidden="true" />
      <span>{{ errMsg }}</span>
      <button type="button" class="up-icon-btn" :aria-label="copy('关闭', 'Dismiss')" @click="errMsg = ''">
        <X :size="13" />
      </button>
    </div>

    <!-- One-time secret banner -->
    <div v-if="createdToken" class="up-secret-banner" role="region" :aria-label="createdToken.label">
      <div class="up-secret-head">
        <strong><KeyRound :size="13" /> {{ createdToken.label }}</strong>
        <button type="button" class="up-icon-btn" :aria-label="copy('关闭提示', 'Dismiss')" @click="createdToken = null">
          <X :size="13" />
        </button>
      </div>
      <div class="up-secret-row">
        <code>{{ createdToken.value }}</code>
        <UiButton size="xs" variant="outline" @click="copySecret(createdToken.value)">
          <Check v-if="tokenCopied" :size="12" />
          <Copy v-else :size="12" />
          <span>{{ tokenCopied ? copy('已复制', 'Copied') : copy('复制', 'Copy') }}</span>
        </UiButton>
      </div>
      <span class="up-hint">{{ copy('关闭后出于安全原因无法再次查看明文，请立即妥善保存。', 'For security, this secret will not be shown again after dismissal.') }}</span>
    </div>

    <!-- Two-step destructive confirmation bar -->
    <div v-if="pendingConfirm" class="up-confirm-bar" role="alertdialog" aria-modal="false">
      <div class="up-confirm-text">
        <strong><AlertTriangle :size="14" /> {{ pendingConfirm.title }}</strong>
        <span>{{ pendingConfirm.detail }}</span>
      </div>
      <div class="up-actions">
        <UiButton size="xs" variant="ghost" @click="pendingConfirm = null">{{ copy('取消', 'Cancel') }}</UiButton>
        <UiButton size="xs" variant="destructive" @click="executePendingConfirm">{{ pendingConfirm.confirmLabel }}</UiButton>
      </div>
    </div>

    <!-- TAB 1: Explain & Impact Preview -->
    <div v-if="activeTab === 'explain'" class="up-grid">
      <div class="up-card">
        <div class="up-card-head">
          <h4>{{ copy('权限裁决溯源（为什么允许或拒绝？）', 'Decision Trace (Why allowed or denied?)') }}</h4>
          <span class="up-hint">{{ copy('模拟任意成员对资源的访问并展开 9 层命中路径', 'Simulate access and inspect all 9 evaluation layers') }}</span>
        </div>
        <div class="up-form-grid">
          <label class="up-field">
            <span>{{ copy('访问主体', 'Subject') }}</span>
            <UiSelectField v-model="exActor" :options="explainActorOptions" />
          </label>
          <label class="up-field">
            <span>{{ copy('资源类型', 'Resource Type') }}</span>
            <UiSelectField v-model="exKind" :options="resourceKindOptions" />
          </label>
          <label class="up-field">
            <span>{{ copy('目标资源', 'Resource') }}</span>
            <UiSelectField v-if="resourceIdOptionsFor(exKind).length > 0" v-model="exId" :options="resourceIdOptionsFor(exKind)" :placeholder="copy('选择资源…', 'Select resource…')" />
            <UiInput v-else v-model="exId" :placeholder="copy('输入资源 ID', 'Enter resource ID')" />
          </label>
          <label class="up-field">
            <span>{{ copy('操作能力', 'Action') }}</span>
            <UiSelectField v-model="exAction" :options="actionOptions" />
          </label>
        </div>
        <div class="up-actions">
          <UiButton size="sm" @click="runExplain">
            <Activity :size="13" />
            <span>{{ copy('执行溯源评估', 'Explain Decision') }}</span>
          </UiButton>
          <UiButton size="sm" variant="outline" @click="runImpact">
            <ShieldAlert :size="13" />
            <span>{{ copy('私有化影响预演', 'Preview Private Impact') }}</span>
          </UiButton>
        </div>

        <div v-if="decision" class="up-decision" :class="decision.allowed ? 'is-allow' : 'is-deny'">
          <div class="up-decision-head">
            <CheckCircle2 v-if="decision.allowed" :size="16" />
            <XCircle v-else :size="16" />
            <strong>{{ decision.allowed ? copy('允许访问', 'ALLOWED') : copy('拒绝访问', 'DENIED') }}</strong>
            <span class="up-pill">{{ traceLayerLabel(decision.matched_layer) }}</span>
            <span class="up-pill">{{ reasonCodeLabel(decision.reason_code) }}</span>
          </div>
          <p class="up-decision-msg">{{ decision.explanation }}</p>
          <ol class="up-trace">
            <li v-for="(s, idx) in decision.trace" :key="idx" :class="{ 'is-hit': s.matched }">
              <span class="up-trace-layer">{{ traceLayerLabel(s.layer) }}</span>
              <span v-if="s.matched" class="up-trace-badge" :class="s.effect === 'allow' ? 'is-allow' : 'is-deny'">
                {{ s.effect === 'allow' ? copy('命中 · 允许', 'HIT · ALLOW') : copy('命中 · 拒绝', 'HIT · DENY') }}
              </span>
              <span v-else class="up-trace-badge">{{ copy('跳过', 'pass') }}</span>
              <span class="up-trace-detail">{{ s.detail }}</span>
            </li>
          </ol>
        </div>

        <div v-if="impactResult" class="up-impact">
          <div class="up-impact-row">
            <span class="up-pill">{{ copy('将失去访问', 'Will lose access') }}: <strong>{{ impactResult.will_lose_access.length }}</strong></span>
            <span class="up-pill">{{ copy('将获得访问', 'Will gain access') }}: <strong>{{ impactResult.will_gain_access.length }}</strong></span>
          </div>
          <p v-if="impactResult.will_lose_access.length" class="up-hint">
            {{ impactResult.will_lose_access.map((uid) => subjectLabel('user', uid)).join(', ') }}
          </p>
          <p v-for="w in impactResult.warnings" :key="w" class="up-warn-line">
            <AlertTriangle :size="12" /> {{ w }}
          </p>
        </div>
      </div>
    </div>

    <!-- TAB 2: Resource Policy & 3-State Overrides -->
    <div v-else-if="activeTab === 'resource'" class="up-grid up-grid--split">
      <div class="up-card">
        <div class="up-card-head">
          <h4>{{ copy('资源基线策略', 'Resource Baseline Policy') }}</h4>
          <span class="up-hint">{{ copy('切换资源时自动读取当前生效配置', 'Automatically loads active settings on selection') }}</span>
        </div>
        <div class="up-form-grid up-form-grid--2">
          <label class="up-field">
            <span>{{ copy('资源类型', 'Type') }}</span>
            <UiSelectField v-model="resKind" :options="resourceKindOptions" />
          </label>
          <label class="up-field">
            <span>{{ copy('目标资源', 'Resource') }}</span>
            <UiSelectField v-if="resourceIdOptionsFor(resKind).length > 0" v-model="resId" :options="resourceIdOptionsFor(resKind)" :placeholder="copy('选择资源…', 'Select resource…')" />
            <UiInput v-else v-model="resId" :placeholder="copy('输入资源 ID', 'Enter resource ID')" />
          </label>
          <label class="up-field">
            <span>{{ copy('密级等级', 'Security Level') }}</span>
            <UiSelectField v-model="resSecLevel" :options="securityLevelOptions" />
          </label>
          <label class="up-field">
            <span>{{ copy('默认访问档位（Notion 5 档）', 'Default Access Tier') }}</span>
            <UiSelectField v-model="resDefaultTier" :options="accessTierOptions" />
          </label>
        </div>

        <div class="up-toggle-list">
          <div class="up-toggle-row">
            <div>
              <strong>{{ copy('私有容器隔离', 'Private container') }}</strong>
              <span>{{ copy('仅被明确授权的成员或角色可发现与访问', 'Only explicitly granted members can see or access') }}</span>
            </div>
            <UiSwitch v-model="resPrivate" :aria-label="copy('私有容器隔离', 'Private container')" />
          </div>
          <div class="up-toggle-row">
            <div>
              <strong>{{ copy('锁定内容防误改', 'Lock resource') }}</strong>
              <span>{{ copy('冻结写入操作，管理员仍可解锁', 'Freeze edits to prevent accidental changes') }}</span>
            </div>
            <UiSwitch v-model="resLocked" :aria-label="copy('锁定内容防误改', 'Lock resource')" />
          </div>
          <div class="up-toggle-row">
            <div>
              <strong>{{ copy('受保护内容（防转发/水印）', 'Protected content') }}</strong>
              <span>{{ copy('禁止转发、复制与未授权导出', 'Disable forwarding, copying, and exports') }}</span>
            </div>
            <UiSwitch v-model="resProtected" :aria-label="copy('受保护内容', 'Protected content')" />
          </div>
          <div class="up-toggle-row">
            <div>
              <strong>{{ copy('继承父容器权限', 'Inherit parent ACL') }}</strong>
              <span>{{ copy('关闭后形成独立权限边界（Notion 断链）', 'Turn off to break inheritance from parent') }}</span>
            </div>
            <UiSwitch v-model="resInherit" :aria-label="copy('继承父容器权限', 'Inherit parent ACL')" />
          </div>
        </div>

        <label class="up-field" style="max-width: 220px;">
          <span>{{ copy('慢速发言间隔（秒，0=关闭）', 'Slowmode interval (sec)') }}</span>
          <UiInput v-model="resSlowmode" type="number" min="0" />
        </label>

        <!-- Discord-style inline unsaved bar -->
        <div v-if="resDirty" class="up-unsaved-bar">
          <span>{{ copy('检测到未保存的策略变更', 'You have unsaved policy changes') }}</span>
          <div class="up-actions">
            <UiButton size="xs" variant="ghost" @click="resetResourceDraft">
              <RotateCcw :size="12" /><span>{{ copy('重置', 'Reset') }}</span>
            </UiButton>
            <UiButton size="xs" @click="saveResourcePolicy">{{ copy('保存更改', 'Save Changes') }}</UiButton>
          </div>
        </div>
        <div v-else class="up-actions">
          <UiButton size="sm" variant="outline" :disabled="!resId.trim()" @click="saveResourcePolicy">{{ copy('保存资源策略', 'Save Policy') }}</UiButton>
        </div>
      </div>

      <div class="up-card">
        <div class="up-card-head">
          <h4>{{ copy('三态权限覆写（允许 / 继承 / 拒绝）', '3-State ACL Overrides') }}</h4>
          <span class="up-hint">{{ copy('显式拒绝永远优先于任何允许与继承', 'Explicit Deny always beats Allow and Inherit') }}</span>
        </div>

        <div class="up-form-grid up-form-grid--2">
          <label class="up-field">
            <span>{{ copy('主体类型', 'Subject Type') }}</span>
            <UiSelectField v-model="ovrSubjKind" :options="subjectKindOptions" />
          </label>
          <label v-if="ovrSubjKind !== 'everyone_member'" class="up-field">
            <span>{{ copy('选择主体', 'Subject') }}</span>
            <UiSelectField v-if="ovrSubjKind === 'user' && memberOptions.length" v-model="ovrSubjId" :options="memberOptions" :placeholder="copy('选择成员…', 'Select member…')" />
            <UiSelectField v-else-if="ovrSubjKind === 'role_tag' && roleTagOptions.length" v-model="ovrSubjId" :options="roleTagOptions" :placeholder="copy('选择角色…', 'Select role…')" />
            <UiSelectField v-else-if="ovrSubjKind === 'department' && deptOptions.length" v-model="ovrSubjId" :options="deptOptions" :placeholder="copy('选择部门…', 'Select department…')" />
            <UiInput v-else v-model="ovrSubjId" :placeholder="copy('输入主体 ID', 'Enter subject ID')" />
          </label>
        </div>

        <div class="up-field">
          <span>{{ copy('裁决状态', 'Effect') }}</span>
          <div class="up-seg" role="group">
            <button type="button" class="up-seg-btn is-allow" :class="{ 'is-active': ovrEffect === 'allow' }" @click="ovrEffect = 'allow'">
              <Check :size="12" /><span>{{ copy('允许', 'Allow') }}</span>
            </button>
            <button type="button" class="up-seg-btn" :class="{ 'is-active': ovrEffect === 'inherit' }" @click="ovrEffect = 'inherit'">
              <span>{{ copy('继承', 'Inherit') }}</span>
            </button>
            <button type="button" class="up-seg-btn is-deny" :class="{ 'is-active': ovrEffect === 'deny' }" @click="ovrEffect = 'deny'">
              <X :size="12" /><span>{{ copy('拒绝', 'Deny') }}</span>
            </button>
          </div>
        </div>

        <label class="up-field" style="max-width: 240px;">
          <span>{{ copy('对应访问档位', 'Access Tier') }}</span>
          <UiSelectField v-model="ovrTier" :options="accessTierOptions" />
        </label>

        <UiButton size="sm" :disabled="!resId.trim()" @click="saveOverride">{{ copy('应用覆写规则', 'Apply Override') }}</UiButton>

        <div class="up-list">
          <div v-if="resOverrides.length === 0" class="up-empty">{{ copy('当前资源暂无显式覆写，完全继承父容器与默认角色策略。', 'No explicit overrides yet; inheriting parent and role defaults.') }}</div>
          <div v-for="o in resOverrides" :key="o.id" class="up-list-row">
            <div class="up-list-meta">
              <strong>{{ subjectLabel(o.subject_kind, o.subject_id) }}</strong>
              <span class="up-pill" :class="o.effect === 'allow' ? 'up-pill--ok' : o.effect === 'deny' ? 'up-pill--err' : ''">
                {{ o.effect === 'allow' ? copy('允许', 'Allow') : o.effect === 'deny' ? copy('拒绝', 'Deny') : copy('继承', 'Inherit') }}
              </span>
              <span class="up-pill">{{ accessTierLabel(o.access_level) }}</span>
            </div>
            <button type="button" class="up-icon-btn" :aria-label="copy('删除覆写', 'Remove override')" @click="requestDeleteOverride(o)">
              <Trash2 :size="13" />
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- TAB 3: Agent Safety & Budget -->
    <div v-else-if="activeTab === 'agent'" class="up-grid">
      <div class="up-card">
        <div class="up-card-head">
          <h4>{{ copy('AI Agent 可见范围、双重边界与预算熔断', 'Agent Governance, Dual Boundary & Budget Breaker') }}</h4>
          <span class="up-hint">{{ copy('在私有项目中运行 Agent 必须同时满足「调用人 ∈ 容器」且「Agent Owner ∈ 容器」', 'Running an agent inside a private container requires actor AND owner membership') }}</span>
        </div>
        <div v-if="agentOptions.length === 0" class="up-empty" style="text-align: left; display: flex; flex-direction: column; gap: 6px;">
          <strong>{{ copy('当前空间暂未接入 AI Agent / 伙伴', 'No AI Agents connected yet') }}</strong>
          <span>{{ copy('在 TinadecOffice 或 Terminal 节点完成绑定后，Agent 会自动出现在此下拉列表中，也可在下方手动输入 ID 预置策略。', 'Once an agent connects via TinadecOffice or Terminal, it appears here automatically. You can also enter an ID below to pre-configure.') }}</span>
        </div>
        <div class="up-form-grid">
          <label class="up-field">
            <span>{{ copy('选择 Agent', 'Agent') }}</span>
            <UiSelectField v-if="agentOptions.length" v-model="agentId" :options="agentOptions" :placeholder="copy('选择 Agent…', 'Select agent…')" />
            <UiInput v-else v-model="agentId" :placeholder="copy('输入 Agent ID', 'Agent ID')" />
          </label>
          <label class="up-field">
            <span>{{ copy('可见与调用范围', 'Visibility Scope') }}</span>
            <UiSelectField v-model="agentVis" :options="agentVisOptions" />
          </label>
          <label class="up-field">
            <span>{{ copy('记忆隔离策略', 'Memory Scope') }}</span>
            <UiSelectField v-model="agentMemory" :options="agentMemoryOptions" />
          </label>
        </div>

        <div class="up-form-grid up-form-grid--2">
          <label class="up-field">
            <span>{{ copy('每日 Token 配额（0=不限）', 'Daily token limit (0 = unlimited)') }}</span>
            <UiInput v-model="agentDailyTokens" type="number" min="0" />
            <span class="up-hint">{{ copy('今日已用：', 'Used today: ') }}{{ agentUsedTokens.toLocaleString() }} tokens</span>
          </label>
          <label class="up-field">
            <span>{{ copy('每月费用上限（分，0=不限）', 'Monthly spend cap (cents, 0 = unlimited)') }}</span>
            <UiInput v-model="agentMonthlyCents" type="number" min="0" />
            <span class="up-hint">{{ copy('本月已用：', 'Used this month: ') }}{{ (agentUsedCents / 100).toFixed(2) }}</span>
          </label>
        </div>

        <div class="up-toggle-list">
          <div class="up-toggle-row">
            <div>
              <strong>{{ copy('启用私有项目双重边界', 'Enforce dual boundary') }}</strong>
              <span>{{ copy('防止外部成员借助内部 Agent 或内部成员借助外部 Agent 越权读私有上下文', 'Prevents cross-boundary data leaks via delegated AI agents') }}</span>
            </div>
            <UiSwitch v-model="agentDual" :aria-label="copy('启用私有项目双重边界', 'Enforce dual boundary')" />
          </div>
          <div class="up-toggle-row">
            <div>
              <strong>{{ copy('密钥轮换锁定给 Owner', 'Owner-only secret rotation') }}</strong>
              <span>{{ copy('仅 Agent 拥有者可轮换凭证与连接器密钥', 'Only the agent owner may rotate credentials') }}</span>
            </div>
            <UiSwitch v-model="agentSecretLock" :aria-label="copy('密钥轮换锁定给 Owner', 'Owner-only secret rotation')" />
          </div>
        </div>

        <div v-if="agentDirty" class="up-unsaved-bar">
          <span>{{ copy('检测到未保存的 Agent 策略变更', 'You have unsaved agent policy changes') }}</span>
          <div class="up-actions">
            <UiButton size="xs" variant="ghost" @click="resetAgentDraft">
              <RotateCcw :size="12" /><span>{{ copy('重置', 'Reset') }}</span>
            </UiButton>
            <UiButton size="xs" @click="saveAgentPolicy">{{ copy('保存更改', 'Save Changes') }}</UiButton>
          </div>
        </div>
        <div v-else class="up-actions">
          <UiButton size="sm" variant="outline" :disabled="!agentId.trim()" @click="saveAgentPolicy">{{ copy('保存 Agent 策略', 'Save Agent Policy') }}</UiButton>
        </div>
      </div>
    </div>

    <!-- TAB 4: Workflow Guards & Sanctions -->
    <div v-else-if="activeTab === 'workflow'" class="up-grid up-grid--split">
      <div class="up-card">
        <div class="up-card-head">
          <h4>{{ copy('工作流状态守卫与字段锁', 'Workflow & Field Guards') }}</h4>
          <span class="up-hint">{{ copy('限制哪些角色可以推进状态或修改关键字段', 'Restrict who may transition states or edit critical fields') }}</span>
        </div>
        <div class="up-form-grid up-form-grid--2">
          <label class="up-field">
            <span>{{ copy('适用项目', 'Project') }}</span>
            <UiSelectField v-model="wfProjId" :options="[{ value: '', label: copy('全局所有项目', 'All projects') }, ...projectOptions]" />
          </label>
          <label class="up-field">
            <span>{{ copy('守卫类型', 'Guard Type') }}</span>
            <UiSelectField v-model="wfKind" :options="[{ value: 'transition', label: copy('状态流转限制', 'State transition') }, { value: 'field_edit', label: copy('字段编辑锁定', 'Field edit lock') }]" />
          </label>
          <template v-if="wfKind === 'transition'">
            <label class="up-field">
              <span>{{ copy('起始状态', 'From State') }}</span>
              <UiSelectField v-model="wfFrom" :options="stateOptions" />
            </label>
            <label class="up-field">
              <span>{{ copy('目标状态', 'To State') }}</span>
              <UiSelectField v-model="wfTo" :options="stateOptions" />
            </label>
          </template>
          <label v-else class="up-field">
            <span>{{ copy('锁定字段', 'Protected Field') }}</span>
            <UiSelectField v-model="wfField" :options="fieldOptions" />
          </label>
          <label class="up-field">
            <span>{{ copy('允许角色（逗号分隔）', 'Allowed roles (CSV)') }}</span>
            <UiInput v-model="wfRoles" placeholder="owner,admin" />
          </label>
        </div>
        <UiButton size="sm" @click="addGuard">{{ copy('添加守卫规则', 'Add Guard') }}</UiButton>

        <div class="up-list">
          <div v-if="guards.length === 0" class="up-empty">{{ copy('暂无流转守卫或字段锁规则。', 'No workflow or field guards configured.') }}</div>
          <div v-for="g in guards" :key="g.id" class="up-list-row">
            <div class="up-list-meta">
              <span class="up-pill">{{ g.guard_kind === 'transition' ? copy('流转', 'Transition') : copy('字段', 'Field') }}</span>
              <strong>{{ g.guard_kind === 'transition' ? `${g.from_state} → ${g.to_state}` : g.field_name }}</strong>
              <span class="up-hint">{{ copy('仅限：', 'Roles: ') }}{{ (g.allowed_roles || []).join(', ') || '-' }}</span>
            </div>
            <button type="button" class="up-icon-btn" :aria-label="copy('删除守卫', 'Delete guard')" @click="requestDeleteGuard(g)">
              <Trash2 :size="13" />
            </button>
          </div>
        </div>
      </div>

      <div class="up-card">
        <div class="up-card-head">
          <h4>{{ copy('临时处罚（按严重度裁决）', 'Member Sanctions') }}</h4>
          <span class="up-hint">{{ copy('同时命中多条处罚时自动按 封禁 > 只读 > 禁言 > 慢速 生效', 'Highest severity wins: Ban > Read-only > Mute > Slowmode') }}</span>
        </div>
        <div class="up-form-grid up-form-grid--2">
          <label class="up-field">
            <span>{{ copy('目标成员', 'Member') }}</span>
            <UiSelectField v-if="memberOptions.length" v-model="sncUserId" :options="memberOptions" :placeholder="copy('选择成员…', 'Select member…')" />
            <UiInput v-else v-model="sncUserId" :placeholder="copy('输入成员 ID', 'User ID')" />
          </label>
          <label class="up-field">
            <span>{{ copy('处罚级别', 'Severity') }}</span>
            <UiSelectField v-model="sncKind" :options="sanctionKindOptions" />
          </label>
        </div>
        <label class="up-field">
          <span>{{ copy('处罚原因（写入审计日志）', 'Reason (audit logged)') }}</span>
          <UiInput v-model="sncReason" :placeholder="copy('例如：刷屏预警 / 临时风控冻结', 'e.g. Spam cooldown / risk hold')" />
        </label>
        <UiButton size="sm" :variant="sncKind === 'ban' ? 'destructive' : 'outline'" :disabled="!sncUserId.trim()" @click="addSanction">
          {{ copy('执行临时处罚', 'Apply Sanction') }}
        </UiButton>

        <div class="up-list">
          <div v-if="sanctions.length === 0" class="up-empty">{{ copy('当前无生效中的临时处罚。', 'No active sanctions.') }}</div>
          <div v-for="s in sanctions" :key="s.id" class="up-list-row">
            <div class="up-list-meta">
              <strong>{{ subjectLabel('user', s.user_id) }}</strong>
              <span class="up-pill" :class="s.kind === 'ban' ? 'up-pill--err' : 'up-pill--warn'">{{ sanctionLabel(s.kind) }}</span>
              <span v-if="s.reason" class="up-hint">{{ s.reason }}</span>
              <span class="up-hint">{{ copy('到期：', 'Expires: ') }}{{ formatExpiry(s.expires_at) }}</span>
            </div>
            <button type="button" class="up-icon-btn" :aria-label="copy('解除处罚', 'Lift sanction')" @click="requestRevokeSanction(s)">
              <Trash2 :size="13" />
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- TAB 5: Share Links, Service Principals, PATs, Offboarding, Access Reviews -->
    <div v-else class="up-grid up-grid--split">
      <div class="up-card">
        <div class="up-card-head">
          <h4><Link2 :size="13" /> {{ copy('外部加密分享链接', 'External Share Links') }}</h4>
          <span class="up-hint">{{ copy('默认启用水印与禁止搜索引擎收录', 'Watermarked & no-index by default') }}</span>
        </div>
        <div class="up-form-grid up-form-grid--2">
          <label class="up-field">
            <span>{{ copy('资源类型', 'Type') }}</span>
            <UiSelectField v-model="lnkKind" :options="resourceKindOptions" />
          </label>
          <label class="up-field">
            <span>{{ copy('目标资源', 'Resource') }}</span>
            <UiSelectField v-if="resourceIdOptionsFor(lnkKind).length" v-model="lnkId" :options="resourceIdOptionsFor(lnkKind)" :placeholder="copy('选择资源…', 'Select resource…')" />
            <UiInput v-else v-model="lnkId" :placeholder="copy('输入资源 ID', 'Resource ID')" />
          </label>
        </div>
        <label class="up-field">
          <span>{{ copy('访问密码（可选，加盐哈希存储）', 'Password (optional, salted hash)') }}</span>
          <UiInput v-model="lnkPw" type="password" :placeholder="copy('留空则为免密令牌链接', 'Leave blank for token-only link')" />
        </label>
        <UiButton size="sm" :disabled="!lnkId.trim()" @click="createShare">{{ copy('生成外链', 'Create Link') }}</UiButton>
        <div class="up-list">
          <div v-if="shareLinks.length === 0" class="up-empty">{{ copy('暂无活跃外部链接。', 'No active share links.') }}</div>
          <div v-for="l in shareLinks" :key="l.id" class="up-list-row">
            <div class="up-list-meta">
              <strong>{{ resourceLabel(l.resource_kind, l.resource_id) }}</strong>
              <span class="up-pill">{{ accessTierLabel(l.access_level) }}</span>
              <span v-if="l.has_password" class="up-pill">{{ copy('密码保护', 'Password') }}</span>
              <span class="up-hint">{{ copy('访问', 'Uses') }}: {{ l.use_count }}</span>
            </div>
            <button v-if="!l.revoked_at" type="button" class="up-icon-btn" :aria-label="copy('吊销外链', 'Revoke link')" @click="requestRevokeShare(l)">
              <Trash2 :size="13" />
            </button>
          </div>
        </div>
      </div>

      <div class="up-card">
        <div class="up-card-head">
          <h4><KeyRound :size="13" /> {{ copy('服务身份与个人访问令牌', 'Service Principals & PATs') }}</h4>
          <span class="up-hint">{{ copy('遵循最小权限原则，明文仅创建时展示一次', 'Least-privilege scoped tokens stored as SHA-256 hashes') }}</span>
        </div>
        <div class="up-form-grid up-form-grid--2">
          <UiInput v-model="spName" :placeholder="copy('服务身份名（如 CI Bot）', 'SP name (e.g. CI Bot)')" />
          <UiInput v-model="spScopes" placeholder="work:read,work:comment" />
        </div>
        <UiButton size="sm" variant="outline" :disabled="!spName.trim()" @click="createSP">{{ copy('创建服务身份', 'Create Service Principal') }}</UiButton>

        <div class="up-form-grid up-form-grid--2" style="margin-top: 6px;">
          <UiInput v-model="patName" :placeholder="copy('PAT 名称（如 CLI 同步）', 'PAT name')" />
          <UiInput v-model="patScopes" placeholder="work:read" />
        </div>
        <UiButton size="sm" variant="outline" :disabled="!patName.trim()" @click="createPAT">{{ copy('创建 PAT', 'Create PAT') }}</UiButton>

        <div class="up-list">
          <div v-if="servicePrincipals.length === 0 && apiTokens.length === 0" class="up-empty">{{ copy('暂无已签发的服务身份或令牌。', 'No active service principals or PATs.') }}</div>
          <div v-for="sp in servicePrincipals" :key="sp.id" class="up-list-row">
            <div class="up-list-meta">
              <span class="up-pill">{{ copy('服务身份', 'SP') }}</span>
              <strong>{{ sp.name }}</strong>
              <code class="up-code">{{ sp.token_prefix }}…</code>
            </div>
            <button v-if="!sp.revoked_at" type="button" class="up-icon-btn" :aria-label="copy('吊销服务身份', 'Revoke SP')" @click="requestRevokeSP(sp)">
              <Trash2 :size="13" />
            </button>
          </div>
          <div v-for="t in apiTokens" :key="t.id" class="up-list-row">
            <div class="up-list-meta">
              <span class="up-pill">PAT</span>
              <strong>{{ t.name }}</strong>
              <code class="up-code">{{ t.token_prefix }}…</code>
            </div>
            <button v-if="!t.revoked_at" type="button" class="up-icon-btn" :aria-label="copy('吊销令牌', 'Revoke PAT')" @click="requestRevokePAT(t)">
              <Trash2 :size="13" />
            </button>
          </div>
        </div>
      </div>

      <div class="up-card up-card--danger">
        <div class="up-card-head">
          <h4><UserX :size="13" /> {{ copy('一键离职交接与全端吊销', 'Atomic Offboarding') }}</h4>
          <span class="up-hint">{{ copy('立即回收所有角色与令牌，并移交资产及 Agent 归属', 'Strip access immediately and reassign owned assets & agents') }}</span>
        </div>
        <div class="up-form-grid up-form-grid--2">
          <label class="up-field">
            <span>{{ copy('离职成员', 'Departing Member') }}</span>
            <UiSelectField v-if="memberOptions.length" v-model="offTarget" :options="memberOptions" :placeholder="copy('选择离职成员…', 'Select member…')" />
            <UiInput v-else v-model="offTarget" :placeholder="copy('离职成员 ID', 'User ID')" />
          </label>
          <label class="up-field">
            <span>{{ copy('交接接收人', 'Reassign To') }}</span>
            <UiSelectField v-if="memberOptions.length" v-model="offReassign" :options="[{ value: '', label: copy('暂不移交（仅吊销）', 'None (revoke only)') }, ...memberOptions]" />
            <UiInput v-else v-model="offReassign" :placeholder="copy('接收人 ID（可选）', 'Optional')" />
          </label>
        </div>
        <UiButton size="sm" variant="destructive" :disabled="!offTarget.trim()" @click="requestOffboard">
          {{ copy('发起离职交接', 'Offboard Member') }}
        </UiButton>
      </div>

      <div class="up-card">
        <div class="up-card-head">
          <h4><ShieldCheck :size="13" /> {{ copy('周期权限复核活动', 'Periodic Access Reviews') }}</h4>
          <span class="up-hint">{{ copy('按季度核验特权授予，防止权限腐化', 'Audit privileged grants to prevent permission creep') }}</span>
        </div>
        <div class="up-inline">
          <UiInput v-model="revTitle" :placeholder="copy('例如：2026 Q4 权限复核', 'e.g. 2026 Q4 Access Review')" />
          <UiButton size="sm" @click="startReview">{{ copy('发起复核', 'Start Review') }}</UiButton>
        </div>
        <div class="up-list">
          <div v-if="reviews.length === 0" class="up-empty">{{ copy('尚未发起过权限复核活动。', 'No access reviews created yet.') }}</div>
          <div v-for="rev in reviews" :key="rev.id" class="up-review">
            <div class="up-review-head">
              <strong>{{ rev.title }}</strong>
              <span class="up-pill">{{ rev.status === 'open' ? copy('进行中', 'Open') : copy('已完成', 'Completed') }} · {{ rev.items.length }}</span>
            </div>
            <div v-for="it in rev.items" :key="it.id" class="up-list-row">
              <div class="up-list-meta">
                <strong>{{ subjectLabel(it.subject_kind, it.subject_id) }}</strong>
                <span class="up-hint">→ {{ it.resource_kind }}:{{ it.resource_id }} ({{ it.detail }})</span>
              </div>
              <div v-if="it.decision === 'pending'" class="up-actions">
                <UiButton size="xs" variant="outline" @click="decideItem(rev.id, it.id, 'keep')">{{ copy('保留', 'Keep') }}</UiButton>
                <UiButton size="xs" variant="destructive" @click="decideItem(rev.id, it.id, 'revoke')">{{ copy('回收', 'Revoke') }}</UiButton>
              </div>
              <span v-else class="up-pill" :class="it.decision === 'keep' ? 'up-pill--ok' : 'up-pill--err'">
                {{ it.decision === 'keep' ? copy('已保留', 'Kept') : copy('已回收', 'Revoked') }}
              </span>
            </div>
          </div>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.up-root {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 14px 16px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  container-type: inline-size;
}

.up-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.up-title-row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.up-title-row h3 {
  margin: 0;
  font-size: 13.5px;
  font-weight: 650;
}

.up-accent-icon {
  color: var(--accent-primary);
}

.up-subtitle {
  margin: 4px 0 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.up-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  padding: 4px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.up-tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 11px;
  border-radius: 7px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.14s ease, color 0.14s ease;
}

.up-tab:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.up-tab.is-active {
  background: var(--surface-section);
  border-color: var(--border-card);
  color: var(--text-primary);
  font-weight: 600;
}

.up-alert {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border-radius: 8px;
  font-size: 12px;
  border: 1px solid var(--border-card);
}

.up-alert--ok {
  border-color: color-mix(in srgb, var(--accent-success, #16a34a) 40%, var(--border-card));
  background: color-mix(in srgb, var(--accent-success, #16a34a) 10%, transparent);
  color: var(--text-primary);
}

.up-alert--err {
  border-color: color-mix(in srgb, var(--accent-danger, #dc2626) 45%, var(--border-card));
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 10%, transparent);
  color: var(--text-primary);
}

.up-alert--err span {
  flex: 1;
}

.up-secret-banner {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid color-mix(in srgb, #d97706 48%, var(--border-card));
  background: color-mix(in srgb, #d97706 10%, var(--surface-raised));
  font-size: 12px;
}

.up-secret-head,
.up-secret-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.up-secret-head strong {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.up-secret-row code {
  flex: 1;
  padding: 6px 8px;
  border-radius: 6px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 12px;
  word-break: break-all;
}

.up-confirm-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid color-mix(in srgb, var(--accent-danger, #dc2626) 50%, var(--border-card));
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 9%, var(--surface-raised));
}

.up-confirm-text {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 12px;
}

.up-confirm-text strong {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.up-grid {
  display: grid;
  grid-template-columns: 1fr;
  gap: 12px;
}

.up-grid--split {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.up-card {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 14px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  min-width: 0;
}

.up-card--danger {
  border-color: color-mix(in srgb, var(--accent-danger, #dc2626) 35%, var(--border-card));
}

.up-card-head {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.up-card-head h4 {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  font-size: 13px;
  font-weight: 650;
}

.up-hint {
  font-size: 11.5px;
  color: var(--text-muted);
}

.up-form-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
  gap: 8px;
}

.up-form-grid--2 {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.up-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.up-inline {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 8px;
  align-items: center;
}

.up-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.up-toggle-list {
  display: flex;
  flex-direction: column;
  border: 1px solid var(--border-card);
  border-radius: 8px;
  background: var(--surface-section);
  overflow: hidden;
}

.up-toggle-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 9px 11px;
  border-bottom: 1px solid var(--border-card);
}

.up-toggle-row:last-child {
  border-bottom: 0;
}

.up-toggle-row strong {
  display: block;
  font-size: 12px;
  color: var(--text-primary);
}

.up-toggle-row span {
  display: block;
  font-size: 11px;
  color: var(--text-muted);
}

.up-seg {
  display: inline-flex;
  width: fit-content;
  padding: 2px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  gap: 2px;
}

.up-seg-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 5px 12px;
  border-radius: 6px;
  border: 0;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}

.up-seg-btn.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: var(--shadow-subtle);
}

.up-seg-btn.is-allow.is-active {
  background: color-mix(in srgb, var(--accent-success, #16a34a) 16%, var(--surface-raised));
  color: var(--accent-success, #16a34a);
}

.up-seg-btn.is-deny.is-active {
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 16%, var(--surface-raised));
  color: var(--accent-danger, #dc2626);
}

.up-unsaved-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 12px;
  border-radius: 9px;
  border: 1px solid var(--accent-primary);
  background: color-mix(in srgb, var(--accent-primary) 10%, var(--surface-section));
  font-size: 12px;
  font-weight: 500;
}

.up-decision {
  padding: 12px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.up-decision.is-allow {
  border-color: color-mix(in srgb, var(--accent-success, #16a34a) 45%, var(--border-card));
}

.up-decision.is-deny {
  border-color: color-mix(in srgb, var(--accent-danger, #dc2626) 45%, var(--border-card));
}

.up-decision-head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 13px;
}

.up-decision-msg {
  margin: 0;
  font-size: 12.5px;
  color: var(--text-secondary);
}

.up-trace {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.up-trace li {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 6px;
  padding: 5px 8px;
  border-radius: 6px;
  font-size: 11.5px;
  color: var(--text-muted);
}

.up-trace li.is-hit {
  background: var(--surface-raised);
  color: var(--text-primary);
  border: 1px solid var(--border-card);
}

.up-trace-layer {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 11px;
  min-width: 112px;
}

.up-trace-badge {
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 10.5px;
  background: var(--surface-hover);
}

.up-trace-badge.is-allow {
  background: color-mix(in srgb, var(--accent-success, #16a34a) 16%, transparent);
  color: var(--accent-success, #16a34a);
}

.up-trace-badge.is-deny {
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 16%, transparent);
  color: var(--accent-danger, #dc2626);
}

.up-impact {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.up-impact-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.up-warn-line {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  margin: 0;
  font-size: 11.5px;
  color: #d97706;
}

.up-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 2px;
}

.up-list-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 9px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 12px;
}

.up-list-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  min-width: 0;
}

.up-review {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.up-review-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12.5px;
}

.up-empty {
  padding: 10px;
  border-radius: 8px;
  border: 1px dashed var(--border-card);
  text-align: center;
  font-size: 11.5px;
  color: var(--text-muted);
}

.up-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 10.5px;
  color: var(--text-secondary);
}

.up-pill--ok {
  border-color: color-mix(in srgb, var(--accent-success, #16a34a) 40%, var(--border-card));
  color: var(--accent-success, #16a34a);
}

.up-pill--err {
  border-color: color-mix(in srgb, var(--accent-danger, #dc2626) 40%, var(--border-card));
  color: var(--accent-danger, #dc2626);
}

.up-pill--warn {
  border-color: color-mix(in srgb, #d97706 40%, var(--border-card));
  color: #d97706;
}

.up-code {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 11px;
  color: var(--text-muted);
}

.up-icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  flex-shrink: 0;
}

.up-icon-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.up-spin {
  animation: up-spin 0.9s linear infinite;
}

@keyframes up-spin {
  to { transform: rotate(360deg); }
}

@container (max-width: 780px) {
  .up-grid--split,
  .up-form-grid--2 {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 960px) {
  .up-grid--split,
  .up-form-grid--2 {
    grid-template-columns: 1fr;
  }
}
</style>
