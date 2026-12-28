<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  Activity,
  AlertTriangle,
  Bot,
  Cpu,
  KeyRound,
  RefreshCw,
  Server,
  Trash2,
  X,
} from '@lucide/vue'
import { UiAlert, UiBadge, UiButton, UiProgress } from '@denv/tinadec-ui/ui'
import type {
  AgentProfileDto,
  JwkDto,
  WorkerDeviceDto,
} from '@denv/ui-core/generated/contracts.gen'
import { formatApiError, type AdminDiagnosticsResponse } from '@/lib/api'
import RuntimeMetricsBar from './RuntimeMetricsBar.vue'
import ObservabilityP2Bar from './ObservabilityP2Bar.vue'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const evictingId = ref<string | null>(null)
const pendingEvictDevice = ref<WorkerDeviceDto | null>(null)
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const diagnostics = ref<AdminDiagnosticsResponse | null>(null)
const devices = ref<WorkerDeviceDto[]>([])
const maxWorkers = ref(0)
const agents = ref<AgentProfileDto[]>([])
const jwksKeys = ref<JwkDto[]>([])

const onlineWorkerPct = computed(() => {
  if (devices.value.length === 0) return 0
  const online = devices.value.filter((d) => d.is_online).length
  return Math.round((online / devices.value.length) * 100)
})

async function loadDiagnostics(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  try {
    const [diagRes, devRes, agentRes, jwksRes] = await Promise.all([
      store.api.getDiagnostics(),
      store.api.listDevices(),
      store.api.listAgents(),
      store.api.getJwks(),
    ])
    diagnostics.value = diagRes
    devices.value = devRes.items ?? []
    maxWorkers.value = devRes.max_worker_devices
    agents.value = agentRes.items ?? []
    jwksKeys.value = jwksRes.keys ?? []
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    loading.value = false
  }
}

function requestEvictDevice(dev: WorkerDeviceDto): void {
  pendingEvictDevice.value = dev
}

function closeEvictModal(): void {
  if (evictingId.value) return
  pendingEvictDevice.value = null
}

async function confirmEvictDevice(): Promise<void> {
  const dev = pendingEvictDevice.value
  if (!dev) return
  evictingId.value = dev.id
  feedbackError.value = null
  feedbackOk.value = null
  try {
    await store.api.deleteDevice(dev.id)
    devices.value = devices.value.filter((d) => d.id !== dev.id)
    feedbackOk.value = `已移除并断开 Worker 设备 "${dev.display_name}" (${dev.id})。`
    pendingEvictDevice.value = null
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    evictingId.value = null
  }
}

function handleKeydown(e: KeyboardEvent): void {
  if (e.key === 'Escape' && pendingEvictDevice.value) {
    closeEvictModal()
  }
}

function formatTime(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

onMounted(() => {
  void loadDiagnostics()
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <div class="console-container" data-testid="module-diagnostics">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive">
          <div>{{ feedbackError }}</div>
        </UiAlert>
      </div>
    </Transition>
    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert>
          <div>{{ feedbackOk }}</div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Summary KPI Tiles -->
    <div class="field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">服务端运行状态</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value">{{ diagnostics?.status === 'ok' ? '健康' : '未知' }}</span>
          <span
            class="status-pill"
            :class="diagnostics?.status === 'ok' ? 'status-pill--ok' : 'status-pill--warn'"
          >
            {{ diagnostics?.service ?? 'denv-selfhost' }}
          </span>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">在线 Worker 设备</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">
            {{ diagnostics?.counts.workers_online ?? 0 }} / {{ diagnostics?.counts.workers_total ?? 0 }}
          </span>
          <span class="text-xs text-[var(--text-muted)]">{{ maxWorkers > 0 ? `上限 ${maxWorkers}` : '不限设备' }}</span>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">已注册 Agent / 频道会话</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">{{ diagnostics?.counts.agents ?? 0 }}</span>
          <span class="text-xs text-[var(--text-muted)]">
            {{ diagnostics?.counts.conversations ?? 0 }} 个会话
          </span>
        </div>
      </div>
    </div>

    <!-- Card 1: Server & Ticket Auth Diagnostics -->
    <RuntimeMetricsBar />
    <ObservabilityP2Bar />
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title flex items-center gap-2">
            <Server :size="15" />
            服务端与连接票据 (ChannelTicket) 诊断
          </h2>
          <p class="settings-group-desc">
            核验服务端实例签名、Official JWKS 缓存与本地认证边界状态。
          </p>
        </div>
        <UiButton variant="outline" size="sm" :disabled="loading" @click="loadDiagnostics">
          <RefreshCw :size="13" />
          重新检测
        </UiButton>
      </div>

      <div class="settings-group-body">
        <div class="settings-row">
          <div>
            <div class="field-label">Issuer URL / 服务端时钟</div>
            <div class="field-hint">
              {{ diagnostics?.issuer_url || '—' }} · {{ formatTime(diagnostics?.server_time) }}
            </div>
          </div>
          <UiBadge variant="secondary">{{ diagnostics?.mode ?? 'selfhost' }}</UiBadge>
        </div>

        <div class="settings-row">
          <div>
            <div class="field-label flex items-center gap-1.5">
              <KeyRound :size="13" />
              Official ChannelTicket JWKS 校验器
            </div>
            <div class="field-hint">
              已缓存官方公钥数：{{ diagnostics?.ticket_auth.cached_key_count ?? 0 }} ·
              本地账号认证：{{ diagnostics?.ticket_auth.allow_local_auth ? '已授权' : '已禁用' }}
            </div>
          </div>
          <span
            class="status-pill"
            :class="diagnostics?.ticket_auth.official_jwks_enabled ? 'status-pill--ok' : 'status-pill--warn'"
          >
            {{ diagnostics?.ticket_auth.official_jwks_enabled ? 'JWKS 已启用' : '未配置 Official JWKS' }}
          </span>
        </div>

        <div class="settings-row">
          <div class="min-w-0 flex-1">
            <div class="field-label">本机发布 JWKS 公钥列表 (<code>/.well-known/jwks.json</code>)</div>
            <div v-if="jwksKeys.length === 0" class="field-hint mt-1">暂无本地发布公钥</div>
            <div v-else class="flex flex-wrap gap-2 mt-1.5">
              <UiBadge v-for="k in jwksKeys" :key="k.kid" variant="outline">
                {{ k.kid }} ({{ k.alg }}/{{ k.crv }})
              </UiBadge>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Card 2: Worker Device Pool -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title flex items-center gap-2">
            <Cpu :size="15" />
            Worker 设备池健康状态
          </h2>
          <p class="settings-group-desc">
            查看连接到当前频道的桌面 NativeAOT Worker 节点，支持管理员实时踢下线并释放配额。
          </p>
        </div>
        <div class="w-36 flex flex-col items-end gap-1">
          <span class="text-[11px] text-[var(--text-muted)]">在线率 {{ onlineWorkerPct }}%</span>
          <UiProgress :model-value="onlineWorkerPct" />
        </div>
      </div>

      <div class="settings-group-body">
        <div v-if="devices.length === 0" class="text-xs text-[var(--text-muted)] py-4 text-center">
          当前尚无已注册的 Worker 设备节点。
        </div>
        <div v-else class="flex flex-col divide-y divide-[var(--border-muted)]">
          <div
            v-for="dev in devices"
            :key="dev.id"
            class="console-list-row flex items-center justify-between gap-3"
          >
            <div class="min-w-0">
              <div class="flex items-center gap-2">
                <span class="text-[13px] font-semibold text-[var(--text-primary)]">
                  {{ dev.display_name }}
                </span>
                <span
                  class="status-pill"
                  :class="dev.is_online ? 'status-pill--ok' : 'status-pill--neutral'"
                >
                  {{ dev.is_online ? '在线' : '离线' }}
                </span>
                <UiBadge variant="outline">{{ dev.os_platform }}</UiBadge>
              </div>
              <div class="text-[11px] text-[var(--text-muted)] mono-code mt-0.5">
                {{ dev.id }} · 最近心跳：{{ formatTime(dev.last_seen_at) }}
              </div>
            </div>

            <UiButton
              variant="destructive"
              size="xs"
              :disabled="evictingId === dev.id"
              @click="requestEvictDevice(dev)"
            >
              <Trash2 :size="12" />
              {{ evictingId === dev.id ? '移除中...' : '下线移除' }}
            </UiButton>
          </div>
        </div>
      </div>
    </section>

    <!-- Card 3: Registered Agents -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title flex items-center gap-2">
            <Bot :size="15" />
            已注册频道 Agent 概况
          </h2>
          <p class="settings-group-desc">监控绑定到各 Worker 节点的 Agent Profile 运行与响应策略。</p>
        </div>
        <UiBadge variant="secondary">{{ agents.length }} 个 Agent</UiBadge>
      </div>

      <div class="settings-group-body">
        <div v-if="agents.length === 0" class="text-xs text-[var(--text-muted)] py-4 text-center">
          当前频道尚未注册任何 Agent。
        </div>
        <div v-else class="flex flex-col divide-y divide-[var(--border-muted)]">
          <div
            v-for="agent in agents"
            :key="agent.id"
            class="console-list-row flex items-center justify-between gap-3"
          >
            <div class="min-w-0">
              <div class="flex items-center gap-2">
                <span class="text-[13px] font-semibold">{{ agent.display_name }}</span>
                <span class="text-xs text-[var(--text-muted)]">@{{ agent.handle }}</span>
              </div>
              <div class="text-[11px] text-[var(--text-muted)] mono-code">
                Worker: {{ agent.worker_device_id }} · Slug: {{ agent.core_agent_slug }}
              </div>
            </div>
            <div class="flex items-center gap-2">
              <UiBadge variant="outline">{{ agent.default_reply_mode }}</UiBadge>
              <span
                class="status-pill"
                :class="agent.state === 'active' ? 'status-pill--ok' : 'status-pill--neutral'"
              >
                <Activity :size="11" />
                {{ agent.state }}
              </span>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Confirmation Modal: Evict Worker Device -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="pendingEvictDevice"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-labelledby="evict-worker-modal-title"
          data-testid="admin-evict-modal"
          @click.self="closeEvictModal"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div class="min-w-0">
                <h3 id="evict-worker-modal-title" class="settings-group-title flex items-center gap-2">
                  <AlertTriangle :size="15" class="text-[var(--accent-danger)]" />
                  <span>确认下线移除 Worker 设备</span>
                </h3>
                <p class="settings-group-desc">
                  该操作将立即断开节点连接并释放一个 Worker 设备配额。
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭确认弹窗"
                :disabled="Boolean(evictingId)"
                @click="closeEvictModal"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <div class="settings-group-body">
              <div class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] p-3 flex flex-col gap-1">
                <div class="text-[13px] font-semibold text-[var(--text-primary)]">
                  {{ pendingEvictDevice.display_name }}
                </div>
                <div class="text-[11px] text-[var(--text-muted)] mono-code">
                  {{ pendingEvictDevice.id }} · {{ pendingEvictDevice.os_platform }}
                </div>
              </div>
            </div>
            <div class="settings-group-footer">
              <UiButton
                variant="outline"
                size="sm"
                :disabled="Boolean(evictingId)"
                @click="closeEvictModal"
              >
                取消
              </UiButton>
              <UiButton
                variant="destructive"
                size="sm"
                :disabled="Boolean(evictingId)"
                data-testid="admin-evict-confirm-btn"
                @click="confirmEvictDevice"
              >
                <Trash2 :size="13" />
                {{ evictingId ? '移除中...' : '确认下线移除' }}
              </UiButton>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
