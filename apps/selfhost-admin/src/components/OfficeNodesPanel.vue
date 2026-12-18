<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  Bot,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  KeyRound,
  Link2,
  Pause,
  Play,
  QrCode,
  Radio,
  RefreshCw,
  Server,
  Unlink,
  X,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiInput,
  UiSelectField,
  UiSwitch,
} from '@denv/tinadec-ui/ui'
import QrCodeModal from '@/components/QrCodeModal.vue'
import {
  formatApiError,
  type AdminSpaceItem,
  type OfficeNodeDto,
  type OfficePairingCodeResponse,
  type SyncedCompanionDto,
} from '@/lib/api'
import { settlePanelLoads, shouldShowEmptyState } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const nodesLoaded = ref(false)
const nodesLoadFailed = ref(false)
const generatingCode = ref(false)
const togglingNodeId = ref<string | null>(null)
const togglingCompanionKey = ref<string | null>(null)
const unbindingNodeId = ref<string | null>(null)
const pendingUnbindNode = ref<OfficeNodeDto | null>(null)

const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const nodes = ref<OfficeNodeDto[]>([])
const spaces = ref<AdminSpaceItem[]>([])
const expandedNodeIds = ref<Record<string, boolean>>({})

// Pairing code form
const pairingSpaceId = ref('')
const pairingLabel = ref('')
const pairingTtl = ref('600')
const latestPairing = ref<OfficePairingCodeResponse | null>(null)
const copiedField = ref<'code' | 'config' | null>(null)
const qrModalOpen = ref(false)

// Live SSE status (Authorization header via fetch SSE, zero query-string tokens)
const sseConnected = ref(false)
let unsubscribeEvents: (() => void) | null = null

const ttlOptions = [
  { value: '300', label: '5 分钟 (300s)' },
  { value: '600', label: '10 分钟 (默认 600s)' },
  { value: '1800', label: '30 分钟 (1800s)' },
  { value: '3600', label: '1 小时 (3600s)' },
] as const

const spaceOptions = computed(() => [
  { value: '', label: '默认主空间 (自动)' },
  ...spaces.value
    .filter((s) => !s.archived)
    .map((s) => ({
      value: s.id,
      label: s.name,
    })),
])

const onlineNodeCount = computed(() => nodes.value.filter((n) => n.online).length)
const totalCompanionCount = computed(() =>
  nodes.value.reduce((acc, n) => acc + (n.companions?.length ?? n.synced_companion_count ?? 0), 0),
)
const onlineCompanionCount = computed(() =>
  nodes.value.reduce(
    (acc, n) => acc + (n.companions ?? []).filter((c) => c.online && !c.paused && !n.paused).length,
    0,
  ),
)

const pairingConfigJson = computed(() => {
  if (!latestPairing.value) return ''
  return JSON.stringify(
    {
      server_url: latestPairing.value.server_url,
      ws_url: latestPairing.value.ws_url,
      code: latestPairing.value.code,
      space_id: latestPairing.value.space_id || undefined,
      expires_at: latestPairing.value.expires_at,
    },
    null,
    2,
  )
})

const pairingQrPayload = computed(() => {
  if (!latestPairing.value) return ''
  const server = latestPairing.value.server_url || (typeof window !== 'undefined' ? window.location.origin : '')
  return `tinadec-office://pair?server=${encodeURIComponent(server)}&code=${encodeURIComponent(latestPairing.value.code)}`
})

function setStatus(ok: string | null, err: string | null): void {
  feedbackOk.value = ok
  feedbackError.value = err
}

function formatTime(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

function recruitmentModeLabel(mode?: string): string {
  if (mode === 'require_approval') return '需人工审批'
  if (mode === 'disabled') return '禁止自主招募'
  return '自动通知'
}

function isExpanded(nodeId: string): boolean {
  return expandedNodeIds.value[nodeId] !== false
}

function toggleExpand(nodeId: string): void {
  expandedNodeIds.value = {
    ...expandedNodeIds.value,
    [nodeId]: !isExpanded(nodeId),
  }
}

function spaceNameOf(spaceId?: string): string {
  if (!spaceId) return '默认空间'
  return spaces.value.find((s) => s.id === spaceId)?.name ?? spaceId
}

async function loadAll(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  let nodesOk = false
  try {
    const outcome = await settlePanelLoads([
      {
        label: 'Office 节点列表',
        run: () => store.api.listAdminOfficeNodes(),
        onSuccess: (res) => {
          nodes.value = res.items ?? []
          nodesLoaded.value = true
          nodesOk = true
        },
      },
      {
        label: '协作空间列表',
        run: () => store.api.listAdminSpaces(),
        onSuccess: (res) => {
          spaces.value = res.items ?? []
        },
      },
    ])
    nodesLoadFailed.value = !nodesOk
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
  } finally {
    loading.value = false
  }
}

const showNodesEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: nodesLoaded.value,
    hasError: nodesLoadFailed.value,
    itemCount: nodes.value.length,
  }),
)

async function handleGeneratePairingCode(): Promise<void> {
  generatingCode.value = true
  setStatus(null, null)
  try {
    const ttlSeconds = Number.parseInt(pairingTtl.value, 10)
    const res = await store.api.createOfficePairingCode({
      space_id: pairingSpaceId.value || undefined,
      label: pairingLabel.value.trim() || undefined,
      ttl_seconds: Number.isFinite(ttlSeconds) && ttlSeconds > 0 ? ttlSeconds : 600,
    })
    latestPairing.value = res
    setStatus(`已生成 Office 节点配对码：${res.code}，请在 TinadecOffice 中输入完成绑定。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    generatingCode.value = false
  }
}

async function copyText(text: string, field: 'code' | 'config'): Promise<void> {
  if (!text || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(text)
    copiedField.value = field
    window.setTimeout(() => {
      if (copiedField.value === field) copiedField.value = null
    }, 1800)
  } catch {
    // ignore clipboard errors
  }
}

async function handleToggleNodePause(node: OfficeNodeDto): Promise<void> {
  togglingNodeId.value = node.node_id
  setStatus(null, null)
  try {
    const nextPaused = !node.paused
    const res = await store.api.pauseOfficeNode(node.node_id, nextPaused)
    nodes.value = nodes.value.map((n) =>
      n.node_id === node.node_id
        ? { ...n, ...res.node, companions: res.node.companions ?? n.companions }
        : n,
    )
    setStatus(
      nextPaused
        ? `已暂停 Office 节点「${node.node_name}」的 AI 路由响应。`
        : `已恢复 Office 节点「${node.node_name}」的 AI 路由响应。`,
      null,
    )
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    togglingNodeId.value = null
  }
}

async function handleToggleCompanionPause(
  node: OfficeNodeDto,
  companion: SyncedCompanionDto,
  nextActive: boolean,
): Promise<void> {
  const key = `${node.node_id}:${companion.companion_id}`
  togglingCompanionKey.value = key
  setStatus(null, null)
  try {
    const nextPaused = !nextActive
    const res = await store.api.pauseOfficeCompanion(node.node_id, companion.companion_id, nextPaused)
    nodes.value = nodes.value.map((n) => {
      if (n.node_id !== node.node_id) return n
      return {
        ...n,
        companions: (n.companions ?? []).map((c) =>
          c.companion_id === companion.companion_id ? { ...c, ...res.companion } : c,
        ),
      }
    })
    setStatus(
      nextPaused
        ? `已暂停伙伴「${companion.name}」的响应路由。`
        : `已恢复伙伴「${companion.name}」的响应路由。`,
      null,
    )
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    togglingCompanionKey.value = null
  }
}

function requestUnbindNode(node: OfficeNodeDto): void {
  pendingUnbindNode.value = node
}

function closeUnbindModal(): void {
  if (unbindingNodeId.value) return
  pendingUnbindNode.value = null
}

async function confirmUnbindNode(): Promise<void> {
  const target = pendingUnbindNode.value
  if (!target) return
  unbindingNodeId.value = target.node_id
  setStatus(null, null)
  try {
    await store.api.unbindOfficeNode(target.node_id)
    nodes.value = nodes.value.filter((n) => n.node_id !== target.node_id)
    pendingUnbindNode.value = null
    setStatus(`已解绑 Office 节点「${target.node_name}」并下线其同步伙伴。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    unbindingNodeId.value = null
  }
}

function connectEvents(): void {
  if (typeof window === 'undefined' || !store.token) return
  disconnectEvents()
  unsubscribeEvents = store.api.subscribeOfficeEvents({
    onOpen: () => {
      sseConnected.value = true
    },
    onEvent: (ev) => {
      if (ev.event === 'office.node_status' || ev.event === 'office.roster_sync') {
        void loadAll()
      }
    },
    onError: () => {
      sseConnected.value = false
    },
    onClose: () => {
      sseConnected.value = false
    },
  })
}

function disconnectEvents(): void {
  if (unsubscribeEvents) {
    unsubscribeEvents()
    unsubscribeEvents = null
  }
  sseConnected.value = false
}

function handleKeydown(e: KeyboardEvent): void {
  if (e.key === 'Escape' && pendingUnbindNode.value) {
    closeUnbindModal()
  }
}

onMounted(() => {
  void loadAll()
  connectEvents()
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  disconnectEvents()
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-office">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="office-error-banner">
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

    <!-- KPI Overview Tiles -->
    <div class="field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">已绑定 Office 节点</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value">{{ onlineNodeCount }} / {{ nodes.length }}</span>
          <span
            class="status-pill"
            :class="onlineNodeCount > 0 ? 'status-pill--ok' : 'status-pill--neutral'"
          >
            {{ onlineNodeCount > 0 ? '心跳在线' : '暂无在线节点' }}
          </span>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">已同步 AI 伙伴（可响应 / 总数）</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value">{{ onlineCompanionCount }} / {{ totalCompanionCount }}</span>
          <UiBadge variant="secondary">零云端 LLM</UiBadge>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">实时心跳事件流</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value text-[16px]">
            {{ sseConnected ? 'SSE 已连接' : '轮询/手动刷新' }}
          </span>
          <span
            class="status-pill"
            :class="sseConnected ? 'status-pill--ok' : 'status-pill--neutral'"
          >
            <Radio :size="11" />
            <span>{{ sseConnected ? 'Live' : 'Standby' }}</span>
          </span>
        </div>
      </div>
    </div>

    <!-- Card 1: 1-Click Pairing Code Generator -->
    <section class="settings-group-card" data-testid="office-pairing-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <KeyRound :size="15" />
            <span>一键生成 Office 节点配对码</span>
          </h2>
          <p class="settings-group-desc">
            TinadecDenv 不提供云端 LLM 服务；所有 AI 伙伴均由您绑定的 TinadecOffice 本地节点实时驱动。
          </p>
        </div>
        <UiBadge variant="outline">Persistent WS Bridge</UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-3">
          <div class="field-stack">
            <span class="field-label">目标协作空间</span>
            <UiSelectField
              v-model="pairingSpaceId"
              :options="spaceOptions"
              aria-label="目标协作空间"
              :disabled="generatingCode"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">节点备注标签（可选）</span>
            <UiInput
              v-model="pairingLabel"
              placeholder="例如：研发部主力工作站"
              :disabled="generatingCode"
              data-testid="office-pairing-label-input"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">配对码有效期</span>
            <UiSelectField
              v-model="pairingTtl"
              :options="ttlOptions"
              aria-label="配对码有效期"
              :disabled="generatingCode"
            />
          </div>
        </div>

        <Transition name="console-card">
          <div
            v-if="latestPairing"
            :key="latestPairing.code"
            class="rounded-[var(--radius-control-md)] border border-[var(--border-default)] bg-[var(--surface-section)] p-4 flex flex-col gap-3"
            data-testid="office-pairing-result"
          >
            <div class="flex flex-wrap items-center justify-between gap-3">
              <div class="flex items-center gap-3 min-w-0">
                <span class="code-badge-6" data-testid="office-pairing-code">
                  {{ latestPairing.code }}
                </span>
                <div class="min-w-0">
                  <div class="text-xs font-semibold text-[var(--text-primary)]">
                    配对码已签发 · 过期时间 {{ formatTime(latestPairing.expires_at) }}
                  </div>
                  <div class="text-[11px] text-[var(--text-muted)] mono-code truncate">
                    {{ latestPairing.server_url }} · {{ latestPairing.ws_url }}
                  </div>
                </div>
              </div>

              <div class="flex flex-wrap items-center gap-2">
                <UiButton
                  variant="outline"
                  size="sm"
                  @click="copyText(latestPairing.code, 'code')"
                >
                  <Check v-if="copiedField === 'code'" :size="13" />
                  <Copy v-else :size="13" />
                  <span>{{ copiedField === 'code' ? '已复制配对码' : '复制配对码' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="sm"
                  @click="copyText(pairingConfigJson, 'config')"
                >
                  <Check v-if="copiedField === 'config'" :size="13" />
                  <Copy v-else :size="13" />
                  <span>{{ copiedField === 'config' ? '已复制配置' : '复制配置 JSON' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="sm"
                  @click="qrModalOpen = true"
                >
                  <QrCode :size="13" />
                  <span>二维码</span>
                </UiButton>
              </div>
            </div>
          </div>
        </Transition>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          调用 <code>POST /api/v1/admin/office-bridge/pairing-codes</code>
        </span>
        <UiButton
          size="sm"
          :disabled="generatingCode"
          data-testid="office-generate-pairing-btn"
          @click="handleGeneratePairingCode"
        >
          <Link2 :size="13" />
          <span>{{ generatingCode ? '正在生成...' : '一键生成配对码' }}</span>
        </UiButton>
      </div>
    </section>

    <!-- Card 2: Bound Office Nodes & Synced Companions -->
    <section class="settings-group-card" data-testid="office-nodes-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Server :size="15" />
            <span>已绑定的 TinadecOffice 节点与同步伙伴</span>
          </h2>
          <p class="settings-group-desc">
            实时监控每个节点的长连接心跳状态，支持按节点或单个 AI 伙伴一键暂停/恢复响应及安全解绑。
          </p>
        </div>
        <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
          <RefreshCw :size="13" />
          <span>刷新节点</span>
        </UiButton>
      </div>

      <div class="settings-group-body">
        <div
          v-if="showNodesEmpty"
          class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
          data-testid="office-nodes-empty"
        >
          <Server :size="22" class="text-[var(--text-muted)]" />
          <div class="text-[13px] font-semibold text-[var(--text-primary)]">
            尚未绑定任何 TinadecOffice 节点
          </div>
          <p class="text-xs text-[var(--text-secondary)] max-w-md">
            请先在上方点击「一键生成配对码」，然后在桌面端 TinadecOffice 设置中粘贴服务器地址与配对码，节点及其 AI 伙伴将自动上线并同步至此。
          </p>
        </div>

        <div
          v-else-if="nodesLoadFailed && nodes.length === 0"
          class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
          data-testid="office-nodes-error-state"
        >
          <AlertTriangle :size="20" class="text-[var(--accent-danger)]" />
          <div class="text-[13px] font-semibold text-[var(--text-primary)]">
            无法加载 Office 节点列表
          </div>
          <p class="text-xs text-[var(--text-secondary)] max-w-md">
            请检查网络连接或管理员会话权限后点击重试。
          </p>
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
            <RefreshCw :size="13" />
            <span>重试加载</span>
          </UiButton>
        </div>

        <div v-else-if="nodes.length > 0" class="flex flex-col gap-3" data-testid="office-nodes-list">
          <div
            v-for="node in nodes"
            :key="node.node_id"
            class="rounded-[var(--radius-card,10px)] border border-[var(--border-card)] bg-[var(--bg-primary)] overflow-hidden"
            :data-testid="`office-node-card-${node.node_id}`"
          >
            <!-- Node Header Row -->
            <div class="p-4 flex flex-wrap items-center justify-between gap-3">
              <div class="flex items-start gap-2.5 min-w-0 flex-1">
                <UiButton
                  variant="ghost"
                  size="xs"
                  :aria-label="isExpanded(node.node_id) ? '折叠伙伴列表' : '展开伙伴列表'"
                  @click="toggleExpand(node.node_id)"
                >
                  <ChevronDown v-if="isExpanded(node.node_id)" :size="14" />
                  <ChevronRight v-else :size="14" />
                </UiButton>

                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="text-[14px] font-semibold text-[var(--text-primary)]">
                      {{ node.node_name }}
                    </span>
                    <UiBadge v-if="node.host_label" variant="outline">
                      {{ node.host_label }}
                    </UiBadge>
                    <span
                      class="status-pill"
                      :class="node.online ? 'status-pill--ok' : 'status-pill--neutral'"
                    >
                      <span>{{ node.online ? '在线' : '离线' }}</span>
                    </span>
                    <span v-if="node.paused" class="status-pill status-pill--warn">
                      <span>已暂停响应</span>
                    </span>
                    <UiBadge variant="secondary">
                      {{ node.companions?.length ?? node.synced_companion_count }} 位伙伴
                    </UiBadge>
                  </div>

                  <div class="text-[11px] text-[var(--text-muted)] mono-code mt-1 flex flex-wrap gap-x-3 gap-y-0.5">
                    <span>ID: {{ node.node_id }}</span>
                    <span v-if="node.gateway_url">Gateway: {{ node.gateway_url }}</span>
                    <span>空间: {{ spaceNameOf(node.space_id) }}</span>
                    <span v-if="node.version">v{{ node.version }}</span>
                    <span>最近心跳: {{ formatTime(node.last_seen_at) }}</span>
                  </div>
                </div>
              </div>

              <div class="flex flex-wrap items-center gap-2 shrink-0">
                <UiButton
                  variant="outline"
                  size="sm"
                  :disabled="togglingNodeId === node.node_id"
                  :data-testid="`office-node-pause-${node.node_id}`"
                  @click="handleToggleNodePause(node)"
                >
                  <Play v-if="node.paused" :size="13" />
                  <Pause v-else :size="13" />
                  <span>{{ node.paused ? '恢复响应' : '暂停响应' }}</span>
                </UiButton>
                <UiButton
                  variant="destructive"
                  size="sm"
                  :disabled="unbindingNodeId === node.node_id"
                  :data-testid="`office-node-unbind-${node.node_id}`"
                  @click="requestUnbindNode(node)"
                >
                  <Unlink :size="13" />
                  <span>解绑节点</span>
                </UiButton>
              </div>
            </div>

            <!-- Nested Synced Companions Roster -->
            <div v-if="isExpanded(node.node_id)" class="console-expand-panel">
              <div class="flex items-center justify-between mb-2.5">
                <span class="text-xs font-semibold text-[var(--text-secondary)] flex items-center gap-1.5">
                  <Bot :size="13" class="shrink-0" />
                  <span>同步伙伴花名册 ({{ (node.companions ?? []).length }})</span>
                </span>
                <span class="text-[11px] text-[var(--text-muted)]">
                  可独立暂停或恢复单个伙伴的对话路由
                </span>
              </div>

              <div
                v-if="!node.companions || node.companions.length === 0"
                class="text-xs text-[var(--text-muted)] py-3 text-center rounded-[var(--radius-control)] border border-dashed border-[var(--border-muted)]"
              >
                该节点暂未同步任何启用中的 AI 伙伴。
              </div>

              <div v-else class="console-table-wrap">
                <table class="console-table">
                  <thead>
                    <tr>
                      <th>AI 伙伴</th>
                      <th>角色定位与能力</th>
                      <th>招募模式</th>
                      <th>实时状态</th>
                      <th class="text-right">路由响应</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr
                      v-for="comp in node.companions"
                      :key="comp.companion_id"
                      :data-testid="`office-companion-row-${comp.companion_id}`"
                    >
                      <td>
                        <div class="flex items-center gap-2.5 min-w-0">
                          <div
                            class="h-8 w-8 rounded-lg border border-[var(--border-default)] bg-[var(--surface-raised)] grid place-items-center text-xs font-bold shrink-0 text-[var(--text-primary)]"
                          >
                            {{ (comp.name || 'A').slice(0, 1).toUpperCase() }}
                          </div>
                          <div class="min-w-0">
                            <div class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
                              {{ comp.name }}
                            </div>
                            <div class="text-[10px] text-[var(--text-muted)] mono-code truncate">
                              {{ comp.companion_id }}
                            </div>
                          </div>
                        </div>
                      </td>

                      <td>
                        <div class="text-xs text-[var(--text-secondary)] max-w-xs truncate">
                          {{ comp.role_summary || '未填写岗位定位' }}
                        </div>
                        <div v-if="comp.capabilities?.length" class="flex flex-wrap gap-1 mt-1">
                          <UiBadge
                            v-for="cap in comp.capabilities.slice(0, 4)"
                            :key="cap"
                            variant="outline"
                          >
                            {{ cap }}
                          </UiBadge>
                        </div>
                      </td>

                      <td>
                        <UiBadge variant="secondary">
                          {{ recruitmentModeLabel(comp.recruitment_mode) }}
                        </UiBadge>
                      </td>

                      <td>
                        <div class="flex items-center gap-1.5">
                          <span
                            class="status-pill"
                            :class="
                              comp.online && node.online && !comp.paused && !node.paused
                                ? 'status-pill--ok'
                                : comp.paused || node.paused
                                  ? 'status-pill--warn'
                                  : 'status-pill--neutral'
                            "
                          >
                            <span>
                              {{
                                !node.online || !comp.online
                                  ? '离线'
                                  : node.paused
                                    ? '节点暂停'
                                    : comp.paused
                                      ? '已暂停'
                                      : '在线就绪'
                              }}
                            </span>
                          </span>
                          <UiBadge v-if="!comp.sync_enabled" variant="outline">未同步</UiBadge>
                        </div>
                      </td>

                      <td>
                        <div class="flex items-center justify-end gap-2">
                          <span class="text-[11px] text-[var(--text-muted)] whitespace-nowrap">
                            {{ comp.paused ? '已暂停' : '响应中' }}
                          </span>
                          <UiSwitch
                            :model-value="!comp.paused"
                            :disabled="togglingCompanionKey === `${node.node_id}:${comp.companion_id}`"
                            :aria-label="`切换伙伴 ${comp.name} 响应状态`"
                            :data-testid="`office-companion-switch-${comp.companion_id}`"
                            @update:model-value="(val) => handleToggleCompanionPause(node, comp, val)"
                          />
                        </div>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Unbind Node Confirmation Modal -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="pendingUnbindNode"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-labelledby="office-unbind-modal-title"
          data-testid="office-unbind-modal"
          @click.self="closeUnbindModal"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div class="min-w-0">
                <h3 id="office-unbind-modal-title" class="settings-group-title">
                  <AlertTriangle :size="15" class="text-[var(--accent-danger)]" />
                  <span>确认解绑 Office 节点</span>
                </h3>
                <p class="settings-group-desc">
                  解绑后该节点的长连接令牌将立即失效，所有关联 AI 伙伴将停止响应。
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭弹窗"
                :disabled="Boolean(unbindingNodeId)"
                @click="closeUnbindModal"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <div class="settings-group-body">
              <div class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] p-3 flex flex-col gap-1">
                <div class="text-[13px] font-semibold text-[var(--text-primary)]">
                  {{ pendingUnbindNode.node_name }}
                </div>
                <div class="text-[11px] text-[var(--text-muted)] mono-code">
                  {{ pendingUnbindNode.node_id }}
                  <span v-if="pendingUnbindNode.gateway_url"> · {{ pendingUnbindNode.gateway_url }}</span>
                </div>
              </div>
            </div>
            <div class="settings-group-footer">
              <UiButton
                variant="outline"
                size="sm"
                :disabled="Boolean(unbindingNodeId)"
                @click="closeUnbindModal"
              >
                <span>取消</span>
              </UiButton>
              <UiButton
                variant="destructive"
                size="sm"
                :disabled="Boolean(unbindingNodeId)"
                data-testid="office-unbind-confirm-btn"
                @click="confirmUnbindNode"
              >
                <Unlink :size="13" />
                <span>{{ unbindingNodeId ? '解绑中...' : '确认解绑节点' }}</span>
              </UiButton>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Pairing QR Modal -->
    <QrCodeModal
      :open="qrModalOpen"
      title="TinadecOffice 节点配对二维码"
      subtitle="使用桌面端 TinadecOffice 扫描或直接复制一次性配对码"
      :value="pairingQrPayload"
      :code="latestPairing?.code"
      code-label="一次性配对码"
      badge="Office Bridge"
      footnote="配对码为一次性高熵凭证，过期后可重新生成。"
      @close="qrModalOpen = false"
    />
  </div>
</template>
