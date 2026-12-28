<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  Shield,
  Sparkles,
  Trash2,
  X,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiCheckbox,
  UiInput,
  UiSelectField,
  UiTextarea,
} from '@denv/tinadec-ui/ui'
import type {
  AgentProfileDto,
  CompileNlPermissionsResponse,
  PermissionGrantDto,
  PermissionTargetType,
  RolePermissions,
  RoleTagDto,
} from '@denv/ui-core/generated/contracts.gen'
import {
  formatApiError,
  type RbacCatalogEntry,
  type RolePermissionBranch,
} from '@/lib/api'
import { settlePanelLoads, shouldShowEmptyState } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const DEFAULT_CATALOG: readonly RbacCatalogEntry[] = [
  { branch: 'space_admin', key: 'manage_channel', label: '管理频道与空间' },
  { branch: 'space_admin', key: 'manage_roles', label: '管理角色与权限' },
  { branch: 'space_admin', key: 'manage_invites', label: '管理邀请链接与码' },
  { branch: 'space_admin', key: 'manage_members', label: '管理组织成员' },
  { branch: 'chat_access', key: 'create_conversation', label: '创建群组与频道' },
  { branch: 'chat_access', key: 'send_message', label: '发送消息与回复' },
  { branch: 'chat_access', key: 'manage_messages', label: '管理/撤回消息' },
  { branch: 'work_scm', key: 'manage_work', label: '管理工作项与里程碑' },
  { branch: 'work_scm', key: 'manage_scm', label: '管理代码仓集成' },
  { branch: 'agent_device', key: 'invoke_agent', label: '调用 AI 伙伴' },
  { branch: 'agent_device', key: 'manage_devices', label: '管理 Office 节点设备' },
]

const BRANCH_LABELS: Record<RolePermissionBranch, string> = {
  space_admin: '空间与组织治理',
  chat_access: '会话与消息沟通',
  work_scm: '协作与代码集成',
  agent_device: 'AI 伙伴与设备',
}

const NL_PRESETS = [
  '允许所有成员查看代码和跑测试，严禁 git_push 和删除文件，修改代码必须人工审批',
  '允许查看工作区和对话调用，严禁访问生产配置和终端命令',
  '仅允许只读查看，禁止修改代码与删除操作',
] as const

const loading = ref(false)
const matrixLoaded = ref(false)
const matrixLoadFailed = ref(false)
const grantsLoaded = ref(false)
const grantsError = ref<string | null>(null)
const savingMatrix = ref(false)
const savingRoleModal = ref(false)
const deletingRoleId = ref<string | null>(null)
const compilingNl = ref(false)
const applyingNl = ref(false)
const loadingGrants = ref(false)

const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const roles = ref<RoleTagDto[]>([])
const catalog = ref<RbacCatalogEntry[]>([...DEFAULT_CATALOG])
const agents = ref<AgentProfileDto[]>([])

// Editable matrix draft: roleId -> RolePermissions
const matrixDraft = ref<Record<string, RolePermissions>>({})
const dirty = ref(false)

// Role create/edit modal
const roleModalOpen = ref(false)
const editingRoleId = ref<string | null>(null)
const roleFormName = ref('')
const roleFormColor = ref('#52525b')

// Delete role confirm modal
const pendingDeleteRole = ref<RoleTagDto | null>(null)

// NL Permission Compiler state
const nlTargetType = ref<PermissionTargetType>('role_tag')
const nlTargetId = ref('')
const nlInstruction = ref('')
const nlPreview = ref<CompileNlPermissionsResponse | null>(null)
const activeGrants = ref<PermissionGrantDto[]>([])

const targetTypeOptions = [
  { value: 'role_tag', label: '角色标签 (role_tag)' },
  { value: 'agent', label: 'Agent 档案 (agent)' },
] as const

const targetIdOptions = computed(() => {
  if (nlTargetType.value === 'agent') {
    return agents.value.map((a) => ({
      value: a.id,
      label: `${a.display_name} (@${a.handle})`,
    }))
  }
  return roles.value.map((r) => ({
    value: r.id,
    label: `${r.name} (${r.id.slice(0, 10)})`,
  }))
})

const groupedCatalog = computed(() => {
  const order: RolePermissionBranch[] = ['space_admin', 'chat_access', 'work_scm', 'agent_device']
  return order
    .map((branch) => ({
      branch,
      label: BRANCH_LABELS[branch],
      entries: catalog.value.filter((c) => c.branch === branch),
    }))
    .filter((g) => g.entries.length > 0)
})

function clonePerms(p?: Partial<RolePermissions>): RolePermissions {
  return {
    space_admin: [...(p?.space_admin ?? [])],
    chat_access: [...(p?.chat_access ?? [])],
    work_scm: [...(p?.work_scm ?? [])],
    agent_device: [...(p?.agent_device ?? [])],
  }
}

function rebuildDraft(list: RoleTagDto[]): void {
  const next: Record<string, RolePermissions> = {}
  for (const r of list) {
    next[r.id] = clonePerms(r.permissions)
  }
  matrixDraft.value = next
  dirty.value = false
}

function setStatus(ok: string | null, err: string | null): void {
  feedbackOk.value = ok
  feedbackError.value = err
}

function hasPermission(roleId: string, branch: RolePermissionBranch, key: string): boolean {
  const list = matrixDraft.value[roleId]?.[branch] ?? []
  return list.includes(key) || list.includes('*')
}

function togglePermission(
  roleId: string,
  branch: RolePermissionBranch,
  key: string,
  checked: boolean,
): void {
  const cur = clonePerms(matrixDraft.value[roleId])
  const set = new Set(cur[branch].filter((k) => k !== '*'))
  if (checked) set.add(key)
  else set.delete(key)
  cur[branch] = [...set]
  matrixDraft.value = {
    ...matrixDraft.value,
    [roleId]: cur,
  }
  dirty.value = true
}

async function loadAll(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  let matrixOk = false
  try {
    const outcome = await settlePanelLoads([
      {
        label: 'RBAC 角色权限矩阵',
        run: () => store.api.getRbacMatrix(),
        onSuccess: (matrixRes) => {
          roles.value = matrixRes.roles ?? []
          catalog.value =
            matrixRes.catalog && matrixRes.catalog.length > 0
              ? matrixRes.catalog
              : [...DEFAULT_CATALOG]
          rebuildDraft(roles.value)
          matrixLoaded.value = true
          matrixOk = true
        },
      },
      {
        label: 'Agent 档案列表',
        run: () => store.api.listAgents(),
        onSuccess: (agentRes) => {
          agents.value = agentRes.items ?? []
        },
      },
    ])
    matrixLoadFailed.value = !matrixOk
    syncDefaultTarget()
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
    if (nlTargetId.value) {
      await loadActiveGrants()
    }
  } finally {
    loading.value = false
  }
}

const showRolesEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: matrixLoaded.value,
    hasError: matrixLoadFailed.value,
    itemCount: roles.value.length,
  }),
)

const showGrantsEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loadingGrants.value,
    loaded: grantsLoaded.value,
    hasError: Boolean(grantsError.value),
    itemCount: activeGrants.value.length,
  }),
)

function syncDefaultTarget(): void {
  const opts = targetIdOptions.value
  if (opts.length === 0) {
    nlTargetId.value = ''
    activeGrants.value = []
    grantsLoaded.value = false
    grantsError.value = null
    return
  }
  if (!opts.some((o) => o.value === nlTargetId.value)) {
    nlTargetId.value = opts[0].value
  }
}

async function loadActiveGrants(): Promise<void> {
  if (!nlTargetId.value) {
    activeGrants.value = []
    grantsLoaded.value = false
    grantsError.value = null
    return
  }
  loadingGrants.value = true
  grantsError.value = null
  try {
    const res = await store.api.listPermissionGrants(nlTargetType.value, nlTargetId.value)
    activeGrants.value = res.items ?? []
    grantsLoaded.value = true
  } catch (err) {
    // Preserve last valid activeGrants on error instead of silently resetting to []
    grantsError.value = `权限规则列表加载失败：${formatApiError(err)}`
  } finally {
    loadingGrants.value = false
  }
}

watch(nlTargetType, () => {
  nlPreview.value = null
  syncDefaultTarget()
})

watch(nlTargetId, (next) => {
  nlPreview.value = null
  if (next) {
    void loadActiveGrants()
  } else {
    activeGrants.value = []
  }
})

async function handleSaveMatrix(): Promise<void> {
  if (roles.value.length === 0) return
  savingMatrix.value = true
  setStatus(null, null)
  try {
    const res = await store.api.putRbacMatrix({
      roles: roles.value.map((r) => ({
        id: r.id,
        name: r.name,
        color_hex: r.color_hex,
        sort_order: r.sort_order,
        permissions: clonePerms(matrixDraft.value[r.id] ?? r.permissions),
      })),
    })
    roles.value = res.roles ?? roles.value
    rebuildDraft(roles.value)
    setStatus('RBAC 角色权限矩阵已保存并立即持久化生效。', null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    savingMatrix.value = false
  }
}

function openCreateRoleModal(): void {
  editingRoleId.value = null
  roleFormName.value = ''
  roleFormColor.value = '#52525b'
  roleModalOpen.value = true
}

function openEditRoleModal(role: RoleTagDto): void {
  editingRoleId.value = role.id
  roleFormName.value = role.name
  roleFormColor.value = role.color_hex || '#52525b'
  roleModalOpen.value = true
}

async function handleSubmitRoleModal(): Promise<void> {
  if (!roleFormName.value.trim()) {
    setStatus(null, '请输入角色名称。')
    return
  }
  savingRoleModal.value = true
  setStatus(null, null)
  try {
    if (editingRoleId.value) {
      const updated = await store.api.patchRole(editingRoleId.value, {
        name: roleFormName.value.trim(),
        color_hex: roleFormColor.value.trim() || '#52525b',
      })
      roles.value = roles.value.map((r) => (r.id === updated.id ? updated : r))
      setStatus(`已更新角色「${updated.name}」。`, null)
    } else {
      const created = await store.api.createRole({
        name: roleFormName.value.trim(),
        color_hex: roleFormColor.value.trim() || '#52525b',
        permissions: {
          space_admin: [],
          chat_access: ['send_message'],
          work_scm: ['manage_work'],
          agent_device: ['invoke_agent'],
        },
      })
      roles.value = [...roles.value, created]
      matrixDraft.value = {
        ...matrixDraft.value,
        [created.id]: clonePerms(created.permissions),
      }
      syncDefaultTarget()
      setStatus(`已创建角色「${created.name}」，请在矩阵中勾选所需权限后保存。`, null)
    }
    roleModalOpen.value = false
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    savingRoleModal.value = false
  }
}

async function confirmDeleteRole(): Promise<void> {
  const target = pendingDeleteRole.value
  if (!target) return
  deletingRoleId.value = target.id
  setStatus(null, null)
  try {
    await store.api.deleteRole(target.id)
    roles.value = roles.value.filter((r) => r.id !== target.id)
    const nextDraft = { ...matrixDraft.value }
    delete nextDraft[target.id]
    matrixDraft.value = nextDraft
    pendingDeleteRole.value = null
    syncDefaultTarget()
    setStatus(`已删除角色「${target.name}」。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    deletingRoleId.value = null
  }
}

async function handleCompileNl(): Promise<void> {
  if (!nlTargetId.value) {
    setStatus(null, '请先选择目标角色标签或 Agent（如尚无角色，请先在上方创建一个角色）。')
    return
  }
  if (!nlInstruction.value.trim()) {
    setStatus(null, '请输入自然语言权限策略描述。')
    return
  }
  compilingNl.value = true
  setStatus(null, null)
  try {
    nlPreview.value = await store.api.compileNlPermissions({
      target_type: nlTargetType.value,
      target_id: nlTargetId.value,
      instruction: nlInstruction.value.trim(),
    })
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    compilingNl.value = false
  }
}

async function handleApplyNl(): Promise<void> {
  if (!nlTargetId.value || !nlInstruction.value.trim()) return
  applyingNl.value = true
  setStatus(null, null)
  try {
    const res = await store.api.applyNlPermissions({
      target_type: nlTargetType.value,
      target_id: nlTargetId.value,
      instruction: nlInstruction.value.trim(),
      proposed_grants: nlPreview.value?.proposed_grants,
    })
    activeGrants.value = res.applied_grants ?? []
    nlPreview.value = null
    setStatus(`已将 ${activeGrants.value.length} 条自然语言编译权限规则持久化生效。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    applyingNl.value = false
  }
}

function diffOpBadgeClass(op: string): string {
  if (op === 'add') return 'status-pill--ok'
  if (op === 'remove') return 'status-pill--danger'
  return 'status-pill--info'
}

function formatConstraints(c?: Record<string, unknown>): string {
  if (!c || Object.keys(c).length === 0) return '无附加约束'
  return JSON.stringify(c)
}

function handleKeydown(e: KeyboardEvent): void {
  if (e.key !== 'Escape') return
  if (roleModalOpen.value && !savingRoleModal.value) roleModalOpen.value = false
  if (pendingDeleteRole.value && !deletingRoleId.value) pendingDeleteRole.value = null
}

onMounted(() => {
  void loadAll()
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-rbac">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="rbac-error-banner">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span>{{ feedbackError }}</span>
            <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
              <RefreshCw :size="12" />
              <span>重试</span>
            </UiButton>
          </div>
        </UiAlert>
      </div>
    </Transition>
    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert>
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Architectural boundary clarity banner -->
    <UiAlert data-testid="rbac-boundary-hint">
      <div class="text-xs leading-relaxed">
        <strong>职责边界提示：</strong>频道日常业务权限（成员角色、群内权限、临时制裁、资源策略、访问审查与决策链排查）已收口至 <strong>客户端内「频道管理 → 权限与策略 / 封禁与审计」</strong>；本管理台（<code>/admin/</code>）专注实例级部署运维（License、存储、备份、告警 Webhook、<code>/metrics</code>、RTC/邮件），此页仅保留供维护底层 <code>role_tags</code> 与历史矩阵。
      </div>
    </UiAlert>

    <!-- Card 1: Interactive Role × Permission Matrix -->
    <section class="settings-group-card" data-testid="rbac-matrix-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Shield :size="15" />
            <span>角色与权限矩阵 (RBAC Matrix)</span>
          </h2>
          <p class="settings-group-desc">
            创建、编辑业务角色标签，在 Role × Permission 交互式矩阵中精细勾选并一键保存。
          </p>
        </div>
        <div class="flex flex-wrap items-center gap-2 shrink-0">
          <UiBadge v-if="dirty" variant="default">有未保存修改</UiBadge>
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
            <RefreshCw :size="13" />
            <span>刷新</span>
          </UiButton>
          <UiButton
            variant="outline"
            size="sm"
            data-testid="rbac-create-role-btn"
            @click="openCreateRoleModal"
          >
            <Plus :size="13" />
            <span>新建角色</span>
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <div
          v-if="showRolesEmpty"
          class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
          data-testid="rbac-empty"
        >
          <Shield :size="20" class="text-[var(--text-muted)]" />
          <div class="text-[13px] font-semibold text-[var(--text-primary)]">
            尚未创建自定义角色标签
          </div>
          <p class="text-xs text-[var(--text-secondary)]">
            点击上方「新建角色」创建例如「核心研发」「内容审核」「安全管理员」等业务角色后即可在此配置权限矩阵。
          </p>
          <UiButton size="sm" class="mt-1" @click="openCreateRoleModal">
            <Plus :size="13" />
            <span>立即创建第一个角色</span>
          </UiButton>
        </div>

        <div
          v-else-if="matrixLoadFailed && roles.length === 0"
          class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
          data-testid="rbac-error-state"
        >
          <AlertTriangle :size="20" class="text-[var(--accent-danger)]" />
          <div class="text-[13px] font-semibold text-[var(--text-primary)]">
            无法加载 RBAC 角色权限矩阵
          </div>
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
            <RefreshCw :size="13" />
            <span>重试加载</span>
          </UiButton>
        </div>

        <div v-else-if="roles.length > 0" class="console-table-wrap">
          <table class="console-table console-matrix-table" data-testid="rbac-matrix-table">
            <thead>
              <tr>
                <th class="min-w-[220px]">权限项 (Branch / Key)</th>
                <th v-for="role in roles" :key="role.id" class="min-w-[136px]">
                  <div class="flex flex-col items-center gap-1">
                    <div class="inline-flex items-center gap-1.5">
                      <span
                        class="h-2.5 w-2.5 rounded-full shrink-0"
                        :style="{ backgroundColor: role.color_hex || '#71717a' }"
                      />
                      <span class="text-xs font-semibold text-[var(--text-primary)]">
                        {{ role.name }}
                      </span>
                    </div>
                    <div class="inline-flex items-center gap-1">
                      <UiButton
                        variant="ghost"
                        size="xs"
                        :aria-label="`编辑角色 ${role.name}`"
                        @click="openEditRoleModal(role)"
                      >
                        <Pencil :size="11" />
                      </UiButton>
                      <UiButton
                        variant="ghost"
                        size="xs"
                        :aria-label="`删除角色 ${role.name}`"
                        @click="pendingDeleteRole = role"
                      >
                        <Trash2 :size="11" />
                      </UiButton>
                    </div>
                  </div>
                </th>
              </tr>
            </thead>
            <tbody>
              <template v-for="group in groupedCatalog" :key="group.branch">
                <tr class="bg-[var(--surface-section)]">
                  <td
                    :colspan="roles.length + 1"
                    class="text-[11px] font-bold uppercase tracking-wide text-[var(--text-muted)] py-2"
                  >
                    {{ group.label }} ({{ group.branch }})
                  </td>
                </tr>
                <tr v-for="entry in group.entries" :key="`${entry.branch}:${entry.key}`">
                  <td>
                    <div class="text-xs font-medium text-[var(--text-primary)]">
                      {{ entry.label }}
                    </div>
                    <div class="text-[10px] text-[var(--text-muted)] mono-code">
                      {{ entry.branch }}.{{ entry.key }}
                    </div>
                  </td>
                  <td v-for="role in roles" :key="`${role.id}:${entry.branch}:${entry.key}`">
                    <div class="flex justify-center">
                      <UiCheckbox
                        :model-value="hasPermission(role.id, entry.branch, entry.key)"
                        :disabled="savingMatrix"
                        :aria-label="`${role.name} - ${entry.label}`"
                        :data-testid="`matrix-cell-${role.id}-${entry.key}`"
                        @update:model-value="
                          (val) => togglePermission(role.id, entry.branch, entry.key, val)
                        "
                      />
                    </div>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          调用 <code>PUT /api/v1/admin/rbac/matrix</code>
        </span>
        <div class="flex items-center gap-2">
          <UiButton
            variant="outline"
            size="sm"
            :disabled="!dirty || savingMatrix"
            @click="rebuildDraft(roles)"
          >
            <RotateCcw :size="13" />
            <span>重置更改</span>
          </UiButton>
          <UiButton
            size="sm"
            :disabled="savingMatrix || roles.length === 0"
            data-testid="rbac-matrix-save-btn"
            @click="handleSaveMatrix"
          >
            <Save :size="13" />
            <span>{{ savingMatrix ? '保存中...' : '保存权限矩阵' }}</span>
          </UiButton>
        </div>
      </div>
    </section>

    <!-- Card 2: Natural Language Permission Compiler -->
    <section class="settings-group-card" data-testid="nl-compiler-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Sparkles :size="15" />
            <span>自然语言权限编译器 (NL Permission Compiler)</span>
          </h2>
          <p class="settings-group-desc">
            输入中文或英文安全策略，先执行只读编译预览 Diff 与风险告警，确认后一键持久化生效。
          </p>
        </div>
        <UiBadge variant="secondary">Compile → Preview → Apply</UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-2">
          <div class="field-stack">
            <span class="field-label">策略作用对象类型</span>
            <UiSelectField
              v-model="nlTargetType"
              :options="targetTypeOptions"
              aria-label="策略作用对象类型"
              data-testid="nl-target-type"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">目标角色标签 / Agent</span>
            <UiSelectField
              v-model="nlTargetId"
              :options="targetIdOptions"
              :placeholder="nlTargetType === 'role_tag' ? '请先创建角色标签' : '暂无已注册 Agent'"
              aria-label="目标对象"
              data-testid="nl-target-id"
            />
          </div>
        </div>

        <div class="field-stack">
          <span class="field-label">自然语言权限策略指令</span>
          <UiTextarea
            v-model="nlInstruction"
            :rows="3"
            placeholder="例如：允许核心研发查看代码和跑测试，严禁 git_push 和删除文件，修改代码必须人工审批"
            :disabled="compilingNl || applyingNl"
            data-testid="nl-instruction-input"
          />
          <div class="flex flex-wrap items-center gap-1.5 pt-1">
            <span class="text-[11px] text-[var(--text-muted)]">快捷示例：</span>
            <UiButton
              v-for="(preset, idx) in NL_PRESETS"
              :key="idx"
              variant="outline"
              size="xs"
              @click="nlInstruction = preset"
            >
              <span>示例 {{ idx + 1 }}</span>
            </UiButton>
          </div>
        </div>

        <!-- Compiled Preview Panel -->
        <Transition name="console-card">
          <div
            v-if="nlPreview"
            class="rounded-[var(--radius-control-md)] border border-[var(--border-default)] bg-[var(--surface-section)] p-4 flex flex-col gap-3"
            data-testid="nl-preview-result"
          >
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="text-xs font-semibold text-[var(--text-primary)]">
                编译预览结果（只读演练，尚未写入数据库）
              </div>
              <UiBadge variant="secondary">
                {{ nlPreview.proposed_grants.length }} 条规则 · {{ nlPreview.diff_summary.length }} 项变更
              </UiBadge>
            </div>

            <UiAlert v-if="nlPreview.warnings.length > 0" variant="destructive">
              <div class="flex flex-col gap-1">
                <div class="font-semibold text-xs">编译器告警</div>
                <div v-for="(w, i) in nlPreview.warnings" :key="i" class="text-xs">
                  • {{ w }}
                </div>
              </div>
            </UiAlert>

            <div v-if="nlPreview.diff_summary.length > 0" class="flex flex-col gap-1.5">
              <div class="text-[11px] font-semibold text-[var(--text-secondary)]">变更摘要 (Diff)</div>
              <div
                v-for="(diff, i) in nlPreview.diff_summary"
                :key="i"
                class="flex items-center gap-2 text-xs rounded-[var(--radius-control)] border border-[var(--border-muted)] bg-[var(--bg-primary)] px-2.5 py-1.5"
              >
                <span class="status-pill" :class="diffOpBadgeClass(diff.op)">
                  <span>{{ diff.op.toUpperCase() }}</span>
                </span>
                <span class="mono-code text-[11px] text-[var(--text-primary)]">{{ diff.summary }}</span>
              </div>
            </div>

            <div v-if="nlPreview.proposed_grants.length > 0" class="console-table-wrap">
              <table class="console-table">
                <thead>
                  <tr>
                    <th>主体 (Subject)</th>
                    <th>资源 (Resource)</th>
                    <th>允许动作 (Actions)</th>
                    <th>约束条件 (Constraints)</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="(g, i) in nlPreview.proposed_grants" :key="i">
                    <td class="mono-code text-xs">{{ g.subject_kind }}:{{ g.subject_id }}</td>
                    <td class="mono-code text-xs">{{ g.resource_kind }}:{{ g.resource_id }}</td>
                    <td>
                      <div class="flex flex-wrap gap-1">
                        <UiBadge v-for="act in g.actions" :key="act" variant="secondary">
                          {{ act }}
                        </UiBadge>
                        <span v-if="g.actions.length === 0" class="text-xs text-[var(--text-muted)]">
                          无允许动作
                        </span>
                      </div>
                    </td>
                    <td class="mono-code text-[11px] text-[var(--text-secondary)]">
                      {{ formatConstraints(g.constraints) }}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div class="flex items-center justify-end gap-2 pt-1">
              <UiButton variant="outline" size="sm" :disabled="applyingNl" @click="nlPreview = null">
                <span>取消预览</span>
              </UiButton>
              <UiButton
                size="sm"
                :disabled="applyingNl"
                data-testid="nl-apply-btn"
                @click="handleApplyNl"
              >
                <Check :size="13" />
                <span>{{ applyingNl ? '应用中...' : '一键应用生效' }}</span>
              </UiButton>
            </div>
          </div>
        </Transition>

        <!-- Active Persisted Grants for Target -->
        <div class="pt-3 border-t border-[var(--border-muted)] flex flex-col gap-2">
          <div class="flex items-center justify-between">
            <span class="text-xs font-semibold text-[var(--text-primary)]">
              当前目标已生效的权限规则 ({{ activeGrants.length }})
            </span>
            <UiButton
              variant="ghost"
              size="xs"
              :disabled="loadingGrants || !nlTargetId"
              @click="loadActiveGrants"
            >
              <RefreshCw :size="12" />
              <span>刷新规则</span>
            </UiButton>
          </div>
          <UiAlert v-if="grantsError" variant="destructive">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span>{{ grantsError }}</span>
              <UiButton
                variant="outline"
                size="xs"
                :disabled="loadingGrants || !nlTargetId"
                @click="loadActiveGrants"
              >
                <RefreshCw :size="12" />
                <span>重试</span>
              </UiButton>
            </div>
          </UiAlert>
          <div
            v-if="showGrantsEmpty"
            class="text-xs text-[var(--text-muted)] py-2"
          >
            当前目标尚无已持久化的细粒度自然语言授权规则。
          </div>
          <div v-else-if="activeGrants.length > 0" class="console-table-wrap" data-testid="nl-active-grants-table">
            <table class="console-table">
              <thead>
                <tr>
                  <th>主体</th>
                  <th>资源</th>
                  <th>动作</th>
                  <th>约束</th>
                  <th>来源指令</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(g, i) in activeGrants" :key="g.id || i">
                  <td class="mono-code text-xs">{{ g.subject_kind }}:{{ g.subject_id }}</td>
                  <td class="mono-code text-xs">{{ g.resource_kind }}:{{ g.resource_id }}</td>
                  <td>
                    <div class="flex flex-wrap gap-1">
                      <UiBadge v-for="act in g.actions" :key="act" variant="outline">
                        {{ act }}
                      </UiBadge>
                    </div>
                  </td>
                  <td class="mono-code text-[11px] text-[var(--text-secondary)]">
                    {{ formatConstraints(g.constraints) }}
                  </td>
                  <td class="text-xs text-[var(--text-muted)] max-w-xs truncate">
                    {{ g.source_prompt || '—' }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          调用 <code>POST /api/v1/permissions/compile-nl</code> 与 <code>/apply</code>
        </span>
        <UiButton
          size="sm"
          :disabled="compilingNl || !nlTargetId || !nlInstruction.trim()"
          data-testid="nl-compile-btn"
          @click="handleCompileNl"
        >
          <Play :size="13" />
          <span>{{ compilingNl ? '编译中...' : '预览编译规则' }}</span>
        </UiButton>
      </div>
    </section>

    <!-- Modal 1: Create / Edit Role -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="roleModalOpen"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          :aria-label="editingRoleId ? '编辑角色' : '新建角色'"
          data-testid="rbac-role-modal"
          @click.self="!savingRoleModal && (roleModalOpen = false)"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <Shield :size="15" />
                  <span>{{ editingRoleId ? '编辑角色资料' : '新建业务角色标签' }}</span>
                </h3>
                <p class="settings-group-desc">设置角色名称与单色识别色点。</p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="savingRoleModal"
                @click="roleModalOpen = false"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <form @submit.prevent="handleSubmitRoleModal">
              <div class="settings-group-body">
                <div class="field-stack">
                  <span class="field-label">角色名称 *</span>
                  <UiInput
                    v-model="roleFormName"
                    placeholder="例如：核心研发 / 安全审计"
                    :disabled="savingRoleModal"
                    data-testid="rbac-role-name-input"
                  />
                </div>
                <div class="field-stack">
                  <span class="field-label">标签颜色 Hex</span>
                  <UiInput
                    v-model="roleFormColor"
                    placeholder="#52525b"
                    :disabled="savingRoleModal"
                  />
                </div>
              </div>
              <div class="settings-group-footer">
                <UiButton
                  variant="outline"
                  size="sm"
                  :disabled="savingRoleModal"
                  @click="roleModalOpen = false"
                >
                  <span>取消</span>
                </UiButton>
                <UiButton
                  type="submit"
                  size="sm"
                  :disabled="savingRoleModal || !roleFormName.trim()"
                  data-testid="rbac-role-submit-btn"
                >
                  <Check :size="13" />
                  <span>{{ savingRoleModal ? '提交中...' : editingRoleId ? '保存修改' : '创建角色' }}</span>
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Modal 2: Confirm Delete Role -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="pendingDeleteRole"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="确认删除角色"
          @click.self="!deletingRoleId && (pendingDeleteRole = null)"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <AlertTriangle :size="15" class="text-[var(--accent-danger)]" />
                  <span>确认删除角色标签</span>
                </h3>
                <p class="settings-group-desc">
                  删除后将从关联成员上移除「{{ pendingDeleteRole.name }}」角色标签。
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="Boolean(deletingRoleId)"
                @click="pendingDeleteRole = null"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <div class="settings-group-footer">
              <UiButton
                variant="outline"
                size="sm"
                :disabled="Boolean(deletingRoleId)"
                @click="pendingDeleteRole = null"
              >
                <span>取消</span>
              </UiButton>
              <UiButton
                variant="destructive"
                size="sm"
                :disabled="Boolean(deletingRoleId)"
                @click="confirmDeleteRole"
              >
                <Trash2 :size="13" />
                <span>{{ deletingRoleId ? '删除中...' : '确认删除' }}</span>
              </UiButton>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
