<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Archive,
  ArchiveRestore,
  ArrowRightLeft,
  Bot,
  CheckCircle2,
  FolderKanban,
  MessageSquare,
  Plus,
  RefreshCw,
  Save,
  Settings2,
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
import {
  formatApiError,
  type AdminConversationItem,
  type AdminMemberItem,
  type AdminSpaceItem,
  type CompanionPolicyMode,
  type SyncedCompanionDto,
} from '@/lib/api'
import {
  adminSessionScopeKey,
  changedGroupFields,
  filterAdminManagedConversations,
  isManageableConversationKind,
} from '@/lib/adminConversationScope'
import { createKeyedRequestGate, createPanelDataGate, settlePanelLoads, shouldShowEmptyState } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const spacesLoaded = ref(false)
const spacesLoadFailed = ref(false)
const convsLoaded = ref(false)
const convsLoadFailed = ref(false)
const creatingSpace = ref(false)
const archivingSpaceId = ref<string | null>(null)
const archivingConvId = ref<string | null>(null)
const transferringOwner = ref(false)
const savingConv = ref(false)
const dataGate = createPanelDataGate()
const spaceWriteGate = createKeyedRequestGate()
const convWriteGate = createKeyedRequestGate()

const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const spaces = ref<AdminSpaceItem[]>([])
const conversations = ref<AdminConversationItem[]>([])
const members = ref<AdminMemberItem[]>([])
const companions = ref<SyncedCompanionDto[]>([])

// Filters
const convSearch = ref('')
const convSpaceFilter = ref('all')
const convKindFilter = ref('all')

// Create space modal
const createSpaceOpen = ref(false)
const newSpaceName = ref('')
const newSpaceDesc = ref('')

// Transfer owner modal
const transferSpace = ref<AdminSpaceItem | null>(null)
const transferNewOwnerId = ref('')

// Edit conversation / AI companion policy modal
const editingConv = ref<AdminConversationItem | null>(null)
const editConvTitle = ref('')
const editConvTopic = ref('')
const editConvDesc = ref('')
const editConvPolicy = ref<CompanionPolicyMode>('all')
const editConvAllowedCompanions = ref<string[]>([])

const activeSpacesCount = computed(() => spaces.value.filter((s) => !s.archived).length)
const archivedSpacesCount = computed(() => spaces.value.filter((s) => s.archived).length)

const spaceFilterOptions = computed(() => [
  { value: 'all', label: '全部空间' },
  ...spaces.value.map((s) => ({
    value: s.id,
    label: s.archived ? `${s.name} (已归档)` : s.name,
  })),
])

const kindFilterOptions = [
  { value: 'all', label: '全部群聊 / 公告' },
  { value: 'group', label: '群聊 (group)' },
  { value: 'announcement', label: '公告 (announcement)' },
] as const

const companionPolicyOptions = [
  { value: 'all', label: '允许所有已同步 AI 伙伴 (all)' },
  { value: 'allowlist', label: '仅允许白名单指定伙伴 (allowlist)' },
  { value: 'none', label: '禁止 AI 伙伴介入此会话 (none)' },
] as const

const transferMemberOptions = computed(() =>
  members.value
    .filter((m) => m.status !== 'suspended' && m.base_role !== 'guest')
    .map((m) => ({
      value: m.user_id,
      label: `${m.display_name || m.handle} (@${m.handle} · ${m.base_role})`,
    })),
)

const filteredConversations = computed(() => {
  const q = convSearch.value.trim().toLowerCase()
  return conversations.value.filter((c) => {
    if (convSpaceFilter.value !== 'all' && (c.space_id ?? '') !== convSpaceFilter.value) {
      return false
    }
    if (convKindFilter.value !== 'all' && c.kind !== convKindFilter.value) {
      return false
    }
    if (!q) return true
    return (
      c.title.toLowerCase().includes(q) ||
      (c.topic ?? '').toLowerCase().includes(q) ||
      c.id.toLowerCase().includes(q)
    )
  })
})

function currentScope(): string {
  return adminSessionScopeKey(store.session)
}

function setStatus(ok: string | null, err: string | null): void {
  feedbackOk.value = ok
  feedbackError.value = err
}

function stillCurrent(scopeAtStart: string, latest: boolean): boolean {
  return latest && currentScope() === scopeAtStart
}

function spaceNameOf(spaceId?: string): string {
  if (!spaceId) return '默认空间'
  return spaces.value.find((s) => s.id === spaceId)?.name ?? spaceId
}

function companionPolicyLabel(policy?: CompanionPolicyMode): string {
  if (policy === 'allowlist') return '白名单指定'
  if (policy === 'none') return '禁止 AI 伙伴'
  return '允许全部伙伴'
}

function formatTime(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

async function loadAll(): Promise<void> {
  if (loading.value || archivingConvId.value || savingConv.value) return
  const snapshot = dataGate.beginLoad()
  const scope = currentScope()
  loading.value = true
  feedbackError.value = null
  let spacesOk = false
  let convsOk = false
  try {
    const outcome = await settlePanelLoads([
      {
        label: '协作空间列表',
        run: () => store.api.listAdminSpaces(),
        onSuccess: (res) => {
          if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
          spaces.value = res.items ?? []
          spacesLoaded.value = true
          spacesOk = true
        },
      },
      {
        label: '会话与群组列表',
        run: () => store.api.listAdminConversations(),
        onSuccess: (res) => {
          if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
          conversations.value = filterAdminManagedConversations(res.items ?? [])
          convsLoaded.value = true
          convsOk = true
        },
      },
      {
        label: '组织成员列表',
        run: () => store.api.listMembers(),
        onSuccess: (res) => {
          if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
          members.value = res.items ?? []
        },
      },
      {
        label: '已同步 AI 伙伴列表',
        run: () => store.api.listSyncedCompanions({ include_offline: true }),
        onSuccess: (res) => {
          if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
          companions.value = res.items ?? []
        },
      },
    ])
    if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
    spacesLoadFailed.value = !spacesOk
    convsLoadFailed.value = !convsOk
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
  } finally {
    if (dataGate.isCurrentLoad(snapshot) && currentScope() === scope) {
      loading.value = false
    }
  }
}

const showSpacesEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: spacesLoaded.value,
    hasError: spacesLoadFailed.value,
    itemCount: spaces.value.length,
  }),
)

const showConvsEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: convsLoaded.value,
    hasError: convsLoadFailed.value,
    itemCount: filteredConversations.value.length,
  }),
)

async function handleCreateSpace(): Promise<void> {
  if (creatingSpace.value) return
  if (!newSpaceName.value.trim()) {
    setStatus(null, '请输入空间名称。')
    return
  }
  const token = spaceWriteGate.begin('create')
  const scope = currentScope()
  dataGate.invalidate()
  creatingSpace.value = true
  setStatus(null, null)
  try {
    const created = await store.api.createSpace({
      name: newSpaceName.value.trim(),
      description: newSpaceDesc.value.trim() || undefined,
    })
    if (!stillCurrent(scope, spaceWriteGate.isLatest('create', token))) return
    spaces.value = [created, ...spaces.value]
    newSpaceName.value = ''
    newSpaceDesc.value = ''
    createSpaceOpen.value = false
    setStatus(`已创建协作空间「${created.name}」。`, null)
  } catch (err) {
    if (!stillCurrent(scope, spaceWriteGate.isLatest('create', token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, spaceWriteGate.isLatest('create', token))) {
      creatingSpace.value = false
    }
  }
}

async function handleToggleArchive(space: AdminSpaceItem): Promise<void> {
  if (archivingSpaceId.value) return
  const token = spaceWriteGate.begin(space.id)
  const scope = currentScope()
  dataGate.invalidate()
  archivingSpaceId.value = space.id
  setStatus(null, null)
  try {
    const nextArchived = !space.archived
    const updated = await store.api.archiveSpace(space.id, nextArchived)
    if (!stillCurrent(scope, spaceWriteGate.isLatest(space.id, token))) return
    spaces.value = spaces.value.map((s) => (s.id === space.id ? { ...s, ...updated } : s))
    setStatus(
      nextArchived
        ? `已归档空间「${space.name}」。`
        : `已恢复空间「${space.name}」为运行中状态。`,
      null,
    )
  } catch (err) {
    if (!stillCurrent(scope, spaceWriteGate.isLatest(space.id, token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, spaceWriteGate.isLatest(space.id, token))) {
      archivingSpaceId.value = null
    }
  }
}

function openTransferModal(space: AdminSpaceItem): void {
  transferSpace.value = space
  const candidate = transferMemberOptions.value.find((o) => o.value !== space.owner_user_id)
  transferNewOwnerId.value = candidate?.value ?? space.owner_user_id
}

async function handleTransferOwner(): Promise<void> {
  if (transferringOwner.value) return
  if (!transferSpace.value || !transferNewOwnerId.value) return
  const spaceId = transferSpace.value.id
  const spaceName = transferSpace.value.name
  const token = spaceWriteGate.begin(spaceId)
  const scope = currentScope()
  dataGate.invalidate()
  transferringOwner.value = true
  setStatus(null, null)
  try {
    const updated = await store.api.transferSpaceOwner(spaceId, transferNewOwnerId.value)
    if (!stillCurrent(scope, spaceWriteGate.isLatest(spaceId, token))) return
    spaces.value = spaces.value.map((s) => (s.id === spaceId ? { ...s, ...updated } : s))
    setStatus(`已将空间「${spaceName}」的所有者成功移交。`, null)
    transferSpace.value = null
  } catch (err) {
    if (!stillCurrent(scope, spaceWriteGate.isLatest(spaceId, token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, spaceWriteGate.isLatest(spaceId, token))) {
      transferringOwner.value = false
    }
  }
}

function openEditConvModal(conv: AdminConversationItem): void {
  if (loading.value || savingConv.value || archivingConvId.value || !isManageableConversationKind(conv.kind)) return
  setStatus(null, null)
  editingConv.value = conv
  editConvTitle.value = conv.title
  editConvTopic.value = conv.topic ?? ''
  editConvDesc.value = conv.description ?? ''
  editConvPolicy.value = conv.companion_policy ?? 'all'
  editConvAllowedCompanions.value = [...(conv.allowed_companion_ids ?? [])]
}

function toggleAllowedCompanion(companionId: string, checked: boolean): void {
  const set = new Set(editConvAllowedCompanions.value)
  if (checked) set.add(companionId)
  else set.delete(companionId)
  editConvAllowedCompanions.value = [...set]
}

async function handleToggleConversationArchive(conv: AdminConversationItem): Promise<void> {
  if (loading.value || savingConv.value || editingConv.value || archivingConvId.value || !isManageableConversationKind(conv.kind)) return
  const nextArchived = conv.archived !== true
  const token = convWriteGate.begin(conv.id)
  const scope = currentScope()
  dataGate.invalidate()
  archivingConvId.value = conv.id
  setStatus(null, null)
  try {
    const updated = await store.api.archiveConversation(conv.id, nextArchived)
    if (!stillCurrent(scope, convWriteGate.isLatest(conv.id, token))) return
    if (updated.channel_id !== conv.channel_id || updated.kind !== conv.kind) throw new Error('群组归档目标不匹配。')
    conversations.value = conversations.value.map((c) => c.id === conv.id ? { ...c, ...updated } : c)
    setStatus(
      nextArchived ? `已归档群组「${conv.title}」。` : `已恢复群组「${conv.title}」。`,
      null,
    )
  } catch (err) {
    if (!stillCurrent(scope, convWriteGate.isLatest(conv.id, token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, convWriteGate.isLatest(conv.id, token))) {
      archivingConvId.value = null
    }
  }
}

async function handleSaveConversation(): Promise<void> {
  const original = editingConv.value
  if (!original || loading.value || savingConv.value || archivingConvId.value) return
  if (!isManageableConversationKind(original.kind)) {
    setStatus(null, '只能管理群聊和公告，私聊不在此列表。')
    return
  }
  if (!editConvTitle.value.trim()) {
    setStatus(null, '会话/群组标题不能为空。')
    return
  }
  const convId = original.id
  const patch = changedGroupFields(original, {
    title: editConvTitle.value,
    topic: editConvTopic.value,
    description: editConvDesc.value,
    companion_policy: editConvPolicy.value,
    allowed_companion_ids: editConvAllowedCompanions.value,
  })
  if (!Object.keys(patch).length) {
    editingConv.value = null
    return
  }
  const token = convWriteGate.begin(convId)
  const scope = currentScope()
  dataGate.invalidate()
  savingConv.value = true
  setStatus(null, null)
  try {
    const updated = await store.api.patchConversation(convId, patch)
    if (!stillCurrent(scope, convWriteGate.isLatest(convId, token)) || editingConv.value !== original) return
    if (updated.channel_id !== original.channel_id || updated.kind !== original.kind) throw new Error('群组资料目标不匹配。')
    conversations.value = conversations.value.map((c) => (c.id === convId ? { ...c, ...updated } : c))
    setStatus(`已保存会话「${updated.title}」的资料与 AI 伙伴策略。`, null)
    editingConv.value = null
  } catch (err) {
    if (!stillCurrent(scope, convWriteGate.isLatest(convId, token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, convWriteGate.isLatest(convId, token))) {
      savingConv.value = false
    }
  }
}

function resetPanelData(): void {
  dataGate.invalidate()
  spaceWriteGate.invalidateAll()
  convWriteGate.invalidateAll()
  loading.value = false
  spacesLoaded.value = false
  spacesLoadFailed.value = false
  convsLoaded.value = false
  convsLoadFailed.value = false
  creatingSpace.value = false
  archivingSpaceId.value = null
  archivingConvId.value = null
  transferringOwner.value = false
  savingConv.value = false
  feedbackError.value = null
  feedbackOk.value = null
  spaces.value = []
  conversations.value = []
  members.value = []
  companions.value = []
  convSearch.value = ''
  convSpaceFilter.value = 'all'
  convKindFilter.value = 'all'
  createSpaceOpen.value = false
  newSpaceName.value = ''
  newSpaceDesc.value = ''
  transferSpace.value = null
  transferNewOwnerId.value = ''
  editingConv.value = null
  editConvTitle.value = ''
  editConvTopic.value = ''
  editConvDesc.value = ''
  editConvPolicy.value = 'all'
  editConvAllowedCompanions.value = []
}

watch(
  () => adminSessionScopeKey(store.session),
  (next, prev) => {
    if (next === prev) return
    resetPanelData()
    if (next) void loadAll()
  },
  { flush: 'sync' },
)

function handleKeydown(e: KeyboardEvent): void {
  if (e.key !== 'Escape') return
  if (createSpaceOpen.value && !creatingSpace.value) createSpaceOpen.value = false
  if (transferSpace.value && !transferringOwner.value) transferSpace.value = null
  if (editingConv.value && !savingConv.value) editingConv.value = null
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
  <div class="console-container console-container--wide" data-testid="module-spaces">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="spaces-error-banner">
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

    <!-- Summary KPI Tiles -->
    <div class="field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">协作空间（运行中 / 已归档）</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">{{ activeSpacesCount }} / {{ archivedSpacesCount }}</span>
          <span class="text-xs text-[var(--text-muted)]">共 {{ spaces.length }} 个</span>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">会话与群组总数</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">{{ conversations.length }}</span>
          <span class="text-xs text-[var(--text-muted)]">实时 SQLite 目录</span>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">可授权 AI 伙伴</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">{{ companions.length }}</span>
          <UiBadge variant="secondary">Office 同步</UiBadge>
        </div>
      </div>
    </div>

    <!-- Card 1: Spaces Overview -->
    <section class="settings-group-card" data-testid="admin-spaces-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <FolderKanban :size="15" />
            <span>协作空间总览 (Spaces)</span>
          </h2>
          <p class="settings-group-desc">
            管理全部业务协作空间、成员与会话统计，支持归档/恢复与空间所有者移交。
          </p>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
            <RefreshCw :size="13" />
            <span>刷新</span>
          </UiButton>
          <UiButton
            size="sm"
            data-testid="admin-create-space-btn"
            @click="createSpaceOpen = true"
          >
            <Plus :size="13" />
            <span>新建空间</span>
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <div
          v-if="showSpacesEmpty"
          class="text-xs text-[var(--text-muted)] py-6 text-center"
        >
          当前暂无协作空间记录。
        </div>
        <div
          v-else-if="spacesLoadFailed && spaces.length === 0"
          class="text-xs text-[var(--text-secondary)] py-6 text-center flex flex-col items-center gap-2"
        >
          <span>无法加载协作空间列表，请重试。</span>
          <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
            <RefreshCw :size="12" />
            <span>重试</span>
          </UiButton>
        </div>
        <div v-else-if="spaces.length > 0" class="console-table-wrap">
          <table class="console-table" data-testid="admin-spaces-table">
            <thead>
              <tr>
                <th>空间名称</th>
                <th>所有者</th>
                <th>成员 / 会话</th>
                <th>状态</th>
                <th>创建时间</th>
                <th class="text-right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="sp in spaces"
                :key="sp.id"
                :data-testid="`admin-space-row-${sp.id}`"
              >
                <td>
                  <div class="font-semibold text-[var(--text-primary)]">{{ sp.name }}</div>
                  <div class="text-[11px] text-[var(--text-muted)] truncate max-w-xs">
                    {{ sp.description || sp.id }}
                  </div>
                </td>
                <td>
                  <div class="text-xs font-medium text-[var(--text-primary)]">
                    {{ sp.owner_name || sp.owner_user_id }}
                  </div>
                  <div class="text-[10px] text-[var(--text-muted)] mono-code">
                    {{ sp.owner_user_id }}
                  </div>
                </td>
                <td>
                  <div class="flex items-center gap-1.5">
                    <UiBadge variant="secondary">{{ sp.member_count }} 成员</UiBadge>
                    <UiBadge variant="outline">{{ sp.conversation_count }} 会话</UiBadge>
                  </div>
                </td>
                <td>
                  <span
                    class="status-pill"
                    :class="sp.archived ? 'status-pill--neutral' : 'status-pill--ok'"
                  >
                    <span>{{ sp.archived ? '已归档' : '运行中' }}</span>
                  </span>
                </td>
                <td class="text-xs text-[var(--text-muted)] whitespace-nowrap">
                  {{ formatTime(sp.created_at) }}
                </td>
                <td>
                  <div class="flex items-center justify-end gap-1.5">
                    <UiButton
                      variant="outline"
                      size="xs"
                      :data-testid="`space-transfer-btn-${sp.id}`"
                      @click="openTransferModal(sp)"
                    >
                      <ArrowRightLeft :size="12" />
                      <span>移交所有者</span>
                    </UiButton>
                    <UiButton
                      variant="outline"
                      size="xs"
                      :disabled="archivingSpaceId === sp.id"
                      :data-testid="`space-archive-btn-${sp.id}`"
                      @click="handleToggleArchive(sp)"
                    >
                      <ArchiveRestore v-if="sp.archived" :size="12" />
                      <Archive v-else :size="12" />
                      <span>{{ sp.archived ? '取消归档' : '归档' }}</span>
                    </UiButton>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </section>

    <!-- Card 2: Conversations & Groups Overview -->
    <section class="settings-group-card" data-testid="admin-conversations-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <MessageSquare :size="15" />
            <span>会话与群组治理 (Conversations &amp; Groups)</span>
          </h2>
          <p class="settings-group-desc">
            仅管理群聊与公告，含已归档项；私聊不在此列表。归档和恢复是单独操作，不改资料与 AI 伙伴策略。
          </p>
        </div>
        <UiBadge variant="secondary">{{ filteredConversations.length }} 条匹配</UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="console-toolbar">
          <div class="console-toolbar-search">
            <UiInput
              v-model="convSearch"
              placeholder="搜索会话标题、话题或 ID..."
              data-testid="admin-conv-search"
            />
          </div>
          <div class="console-toolbar-filter">
            <UiSelectField
              v-model="convSpaceFilter"
              :options="spaceFilterOptions"
              aria-label="按空间筛选"
            />
          </div>
          <div class="console-toolbar-filter">
            <UiSelectField
              v-model="convKindFilter"
              :options="kindFilterOptions"
              aria-label="按会话类型筛选"
            />
          </div>
        </div>

        <div
          v-if="showConvsEmpty"
          class="text-xs text-[var(--text-muted)] py-6 text-center"
        >
          无匹配的会话或群组记录。
        </div>
        <div
          v-else-if="convsLoadFailed && conversations.length === 0"
          class="text-xs text-[var(--text-secondary)] py-6 text-center flex flex-col items-center gap-2"
        >
          <span>无法加载会话与群组列表，请重试。</span>
          <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
            <RefreshCw :size="12" />
            <span>重试</span>
          </UiButton>
        </div>
        <div v-else-if="filteredConversations.length > 0" class="console-table-wrap">
          <table class="console-table" data-testid="admin-conversations-table">
            <thead>
              <tr>
                <th>会话 / 群组</th>
                <th>所属空间</th>
                <th>类型与可见性</th>
                <th>成员 / AI 伙伴</th>
                <th>AI 伙伴策略</th>
                <th class="text-right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="conv in filteredConversations"
                :key="conv.id"
                :data-testid="`admin-conv-row-${conv.id}`"
              >
                <td>
                  <div class="font-semibold text-[var(--text-primary)]">{{ conv.title }}</div>
                  <div class="text-[11px] text-[var(--text-muted)] truncate max-w-xs">
                    {{ conv.topic || conv.description || conv.id }}
                  </div>
                </td>
                <td class="text-xs text-[var(--text-secondary)]">
                  {{ spaceNameOf(conv.space_id) }}
                </td>
                <td>
                  <div class="flex items-center gap-1.5">
                    <UiBadge variant="secondary">{{ conv.kind }}</UiBadge>
                    <UiBadge variant="outline">{{ conv.visibility }}</UiBadge>
                    <UiBadge v-if="conv.archived" variant="outline">已归档</UiBadge>
                  </div>
                </td>
                <td>
                  <div class="flex items-center gap-1.5 text-xs">
                    <span>{{ conv.member_count }} 人</span>
                    <span class="text-[var(--text-muted)]">·</span>
                    <span class="inline-flex items-center gap-1">
                      <Bot :size="12" class="shrink-0" />
                      {{ conv.companion_count }}
                    </span>
                  </div>
                </td>
                <td>
                  <span
                    class="status-pill"
                    :class="
                      conv.companion_policy === 'none'
                        ? 'status-pill--neutral'
                        : conv.companion_policy === 'allowlist'
                          ? 'status-pill--info'
                          : 'status-pill--ok'
                    "
                  >
                    <span>
                      {{ companionPolicyLabel(conv.companion_policy) }}
                      <template
                        v-if="conv.companion_policy === 'allowlist' && conv.allowed_companion_ids?.length"
                      >
                        ({{ conv.allowed_companion_ids.length }})
                      </template>
                    </span>
                  </span>
                </td>
                <td>
                  <div class="flex items-center justify-end gap-1.5">
                    <UiButton
                      variant="outline"
                      size="xs"
                      :disabled="loading || !!archivingConvId || savingConv"
                      :data-testid="`conv-archive-btn-${conv.id}`"
                      @click="handleToggleConversationArchive(conv)"
                    >
                      <ArchiveRestore v-if="conv.archived" :size="12" />
                      <Archive v-else :size="12" />
                      <span>{{ conv.archived ? '恢复' : '归档' }}</span>
                    </UiButton>
                    <UiButton
                      variant="outline"
                      size="xs"
                      :disabled="loading || !!archivingConvId || savingConv"
                      :data-testid="`conv-policy-btn-${conv.id}`"
                      @click="openEditConvModal(conv)"
                    >
                      <Settings2 :size="12" />
                      <span>策略与资料</span>
                    </UiButton>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </section>

    <!-- Modal 1: Create Space -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="createSpaceOpen"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="新建协作空间"
          @click.self="!creatingSpace && (createSpaceOpen = false)"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <Plus :size="15" />
                  <span>新建协作空间</span>
                </h3>
                <p class="settings-group-desc">创建新的团队或部门空间以组织频道与群组。</p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="creatingSpace"
                @click="createSpaceOpen = false"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <form @submit.prevent="handleCreateSpace">
              <div class="settings-group-body">
                <div class="field-stack">
                  <span class="field-label">空间名称 *</span>
                  <UiInput
                    v-model="newSpaceName"
                    placeholder="例如：产品研发中心"
                    :disabled="creatingSpace"
                  />
                </div>
                <div class="field-stack">
                  <span class="field-label">空间简介</span>
                  <UiTextarea
                    v-model="newSpaceDesc"
                    :rows="2"
                    placeholder="可选：说明空间负责的业务与目标"
                    :disabled="creatingSpace"
                  />
                </div>
              </div>
              <div class="settings-group-footer">
                <UiButton
                  variant="outline"
                  size="sm"
                  :disabled="creatingSpace"
                  @click="createSpaceOpen = false"
                >
                  <span>取消</span>
                </UiButton>
                <UiButton type="submit" size="sm" :disabled="creatingSpace || !newSpaceName.trim()">
                  <Plus :size="13" />
                  <span>{{ creatingSpace ? '创建中...' : '确认创建' }}</span>
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Modal 2: Transfer Space Owner -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="transferSpace"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="移交空间所有者"
          data-testid="space-transfer-modal"
          @click.self="!transferringOwner && (transferSpace = null)"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <ArrowRightLeft :size="15" />
                  <span>移交空间所有者</span>
                </h3>
                <p class="settings-group-desc">
                  将空间「{{ transferSpace.name }}」的管理所有权移交至其他正式成员。
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="transferringOwner"
                @click="transferSpace = null"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <div class="settings-group-body">
              <div class="field-stack">
                <span class="field-label">选择新所有者 *</span>
                <UiSelectField
                  v-model="transferNewOwnerId"
                  :options="transferMemberOptions"
                  aria-label="新所有者"
                  :disabled="transferringOwner"
                />
              </div>
            </div>
            <div class="settings-group-footer">
              <UiButton
                variant="outline"
                size="sm"
                :disabled="transferringOwner"
                @click="transferSpace = null"
              >
                <span>取消</span>
              </UiButton>
              <UiButton
                size="sm"
                :disabled="transferringOwner || !transferNewOwnerId"
                data-testid="space-transfer-confirm-btn"
                @click="handleTransferOwner"
              >
                <ArrowRightLeft :size="13" />
                <span>{{ transferringOwner ? '移交中...' : '确认移交' }}</span>
              </UiButton>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Modal 3: Edit Conversation & AI Companion Policy -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="editingConv"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="配置会话与 AI 伙伴策略"
          data-testid="conv-policy-modal"
          @click.self="!savingConv && (editingConv = null)"
        >
          <div class="console-modal-surface console-modal-surface--wide">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <Settings2 :size="15" />
                  <span>会话资料与 AI 伙伴策略</span>
                </h3>
                <p class="settings-group-desc">
                  {{ editingConv.title }} · <code class="mono-code">{{ editingConv.id }}</code>
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="savingConv"
                @click="editingConv = null"
              >
                <X :size="15" />
              </UiButton>
            </div>

            <div class="settings-group-body">
              <UiAlert v-if="feedbackError" variant="destructive" role="alert">{{ feedbackError }}</UiAlert>
              <div class="field-grid-2">
                <div class="field-stack">
                  <span class="field-label">会话名称 *</span>
                  <UiInput v-model="editConvTitle" :disabled="savingConv" />
                </div>
                <div class="field-stack">
                  <span class="field-label">群公告</span>
                  <UiInput v-model="editConvTopic" placeholder="留空可清除公告" :disabled="savingConv" />
                </div>
              </div>

              <div class="field-stack">
                <span class="field-label">群组描述</span>
                <UiTextarea v-model="editConvDesc" :rows="2" :disabled="savingConv" />
              </div>

              <div class="field-stack">
                <span class="field-label">AI 伙伴接入策略</span>
                <UiSelectField
                  v-model="editConvPolicy"
                  :options="companionPolicyOptions"
                  aria-label="AI 伙伴接入策略"
                  :disabled="savingConv"
                />
              </div>

              <div
                v-if="editConvPolicy === 'allowlist'"
                class="field-stack pt-2 border-t border-[var(--border-muted)]"
              >
                <span class="field-label">允许接入的 AI 伙伴白名单</span>
                <div
                  v-if="companions.length === 0"
                  class="text-xs text-[var(--text-muted)] py-2"
                >
                  暂无已绑定的 Office AI 伙伴，请先在「Office 节点与伙伴」中绑定节点。
                </div>
                <div v-else class="field-grid-2">
                  <label
                    v-for="comp in companions"
                    :key="comp.companion_id"
                    class="picker-item"
                    :class="{ 'is-selected': editConvAllowedCompanions.includes(comp.companion_id) }"
                  >
                    <UiCheckbox
                      :model-value="editConvAllowedCompanions.includes(comp.companion_id)"
                      :disabled="savingConv"
                      :aria-label="`允许伙伴 ${comp.name}`"
                      @update:model-value="(v) => toggleAllowedCompanion(comp.companion_id, v)"
                    />
                    <div class="min-w-0 flex-1">
                      <div class="text-xs font-semibold truncate">{{ comp.name }}</div>
                      <div class="text-[11px] text-[var(--text-muted)] truncate">
                        {{ comp.node_name || comp.node_id }}
                      </div>
                    </div>
                  </label>
                </div>
              </div>
            </div>

            <div class="settings-group-footer">
              <UiButton variant="outline" size="sm" :disabled="savingConv" @click="editingConv = null">
                <span>取消</span>
              </UiButton>
              <UiButton
                size="sm"
                :disabled="savingConv || !editConvTitle.trim()"
                data-testid="conv-policy-save-btn"
                @click="handleSaveConversation"
              >
                <Save :size="13" />
                <span>{{ savingConv ? '保存中...' : '保存策略' }}</span>
              </UiButton>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
