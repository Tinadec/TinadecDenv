<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Download,
  FileSearch,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiInput,
  UiSelectField,
} from '@denv/tinadec-ui/ui'
import { formatApiError, type AdminAuditLogItem } from '@/lib/api'
import { createLatestRequestGate, shouldShowEmptyState } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const loaded = ref(false)
const loadFailed = ref(false)
const exporting = ref(false)
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const items = ref<AdminAuditLogItem[]>([])
const total = ref(0)
const limit = ref(50)
const offset = ref(0)
const chainValid = ref(true)
const chainCheckedCount = ref(0)
const chainBrokenAtSeq = ref<number | null>(null)
const expandedIds = ref<Record<string, boolean>>({})
const loadedOffset = ref(0)
const logsGate = createLatestRequestGate()

// Filters
const filterAction = ref('')
const filterActorId = ref('')
const filterResourceType = ref('all')

const resourceTypeOptions = [
  { value: 'all', label: '全部资源类型' },
  { value: 'channel', label: '频道设置 (channel)' },
  { value: 'conversation', label: '群聊与会话 (conversation)' },
  { value: 'auth', label: '认证与会话 (auth)' },
  { value: 'session_family', label: '会话族安全 (session_family)' },
  { value: 'member', label: '组织成员 (member)' },
  { value: 'role', label: '角色与权限 (role)' },
  { value: 'invite', label: '邀请管理 (invite)' },
  { value: 'space', label: '空间 (space)' },
  { value: 'storage', label: '存储配置 (storage)' },
  { value: 'rtc', label: 'RTC 与 AI 纪要 (rtc)' },
  { value: 'integration', label: '企业集成 (integration)' },
  { value: 'backup', label: '备份归档 (backup)' },
  { value: 'audit_log', label: '审计导出 (audit_log)' },
  { value: 'link_unfurl', label: '链接预览 (link_unfurl)' },
] as const

const currentPage = computed(() => Math.floor(loadedOffset.value / limit.value) + 1)
const totalPages = computed(() => Math.max(1, Math.ceil(total.value / limit.value)))

const showEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: loaded.value,
    hasError: loadFailed.value,
    itemCount: items.value.length,
  }),
)

function buildFilters(forExport = false) {
  return {
    action: filterAction.value.trim() || undefined,
    actor_user_id: filterActorId.value.trim() || undefined,
    resource_type: filterResourceType.value !== 'all' ? filterResourceType.value : undefined,
    limit: forExport ? undefined : limit.value,
    offset: forExport ? undefined : offset.value,
  }
}

async function loadLogs(): Promise<void> {
  const token = logsGate.begin()
  loading.value = true
  feedbackError.value = null
  try {
    const res = await store.api.listAuditLogs(buildFilters(false))
    if (!logsGate.isLatest(token)) return
    items.value = res.items ?? []
    total.value = res.total ?? items.value.length
    limit.value = res.limit || 50
    offset.value = res.offset ?? 0
    loadedOffset.value = offset.value
    chainValid.value = res.chain_valid !== false
    chainCheckedCount.value = res.chain_checked_count ?? items.value.length
    chainBrokenAtSeq.value = res.chain_broken_at_seq ?? null
    loaded.value = true
    loadFailed.value = false
  } catch (err) {
    if (!logsGate.isLatest(token)) return
    loadFailed.value = true
    feedbackError.value = `审计日志加载失败：${formatApiError(err)}`
  } finally {
    if (logsGate.isLatest(token)) loading.value = false
  }
}

function applyFilters(): void {
  offset.value = 0
  void loadLogs()
}

function goPrevPage(): void {
  if (offset.value <= 0) return
  offset.value = Math.max(0, offset.value - limit.value)
  void loadLogs()
}

function goNextPage(): void {
  if (offset.value + limit.value >= total.value) return
  offset.value = offset.value + limit.value
  void loadLogs()
}

function toggleExpand(id: string): void {
  expandedIds.value = {
    ...expandedIds.value,
    [id]: !expandedIds.value[id],
  }
}

function formatTime(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

function formatMetadata(raw?: string): string {
  if (!raw || raw === '{}') return '{}'
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw
  }
}

function shortHash(h?: string): string {
  if (!h) return '—'
  return h.length > 14 ? `${h.slice(0, 12)}…` : h
}

async function handleExportCsv(): Promise<void> {
  exporting.value = true
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const { blob, filename } = await store.api.exportAuditLogsCsv(buildFilters(true))
    if (typeof window !== 'undefined' && typeof document !== 'undefined') {
      const url = URL.createObjectURL(blob)
      try {
        const a = document.createElement('a')
        a.href = url
        a.download = filename
        a.style.display = 'none'
        document.body.appendChild(a)
        a.click()
        document.body.removeChild(a)
      } finally {
        URL.revokeObjectURL(url)
      }
    }
    feedbackOk.value = `已导出公式注入防护 CSV 审计文件「${filename}」，本次导出操作已自动记入审计链。`
    void loadLogs()
  } catch (err) {
    feedbackError.value = `导出审计 CSV 失败：${formatApiError(err)}`
  } finally {
    exporting.value = false
  }
}

onMounted(() => {
  void loadLogs()
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-audit-logs">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="audit-error-banner">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <AlertTriangle :size="15" class="shrink-0" />
              <span>{{ feedbackError }}</span>
            </div>
            <UiButton variant="outline" size="xs" :disabled="loading" @click="loadLogs">
              <RefreshCw :size="12" />
              <span>重试</span>
            </UiButton>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert data-testid="audit-ok-banner">
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- KPI & Hash-Chain Integrity Tiles -->
    <div class="field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">SHA-256 哈希链防篡改状态</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value text-[16px]" data-testid="audit-chain-status-text">
            {{ chainValid ? '完整无篡改' : `断链 (seq #${chainBrokenAtSeq ?? '?'})` }}
          </span>
          <span
            class="status-pill"
            :class="chainValid ? 'status-pill--ok' : 'status-pill--danger'"
            data-testid="audit-chain-pill"
          >
            <ShieldCheck v-if="chainValid" :size="12" />
            <ShieldAlert v-else :size="12" />
            <span>{{ chainValid ? 'Verified' : 'Broken' }}</span>
          </span>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">已校验链路条目 / 匹配总数</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">{{ chainCheckedCount }} / {{ total }}</span>
          <UiBadge variant="secondary">只追加 Append-Only</UiBadge>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">敏感字段脱敏策略</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value text-[15px]">默认拒绝白名单</span>
          <UiBadge variant="outline">CSV 公式防注入</UiBadge>
        </div>
      </div>
    </div>

    <!-- Main Audit Log Viewer Card -->
    <section class="settings-group-card" data-testid="audit-logs-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <FileSearch :size="15" />
            <span>管理员安全审计日志 (Tamper-Evident Audit Log)</span>
          </h2>
          <p class="settings-group-desc">
            每条管理操作自动链接 <code>prev_hash → entry_hash</code>；禁止写入密码、Token、Cookie 与原始凭据。
          </p>
        </div>
        <div class="flex flex-wrap items-center gap-2 shrink-0">
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadLogs">
            <RefreshCw :size="13" />
            <span>刷新</span>
          </UiButton>
          <UiButton
            size="sm"
            :disabled="exporting"
            data-testid="audit-export-csv-btn"
            @click="handleExportCsv"
          >
            <Download :size="13" />
            <span>{{ exporting ? '导出中...' : '导出安全 CSV' }}</span>
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <form class="console-toolbar" @submit.prevent="applyFilters">
          <div class="console-toolbar-search">
            <UiInput
              v-model="filterAction"
              placeholder="按操作名筛选，例如 backup.run / member.kick..."
              data-testid="audit-filter-action"
            />
          </div>
          <div class="console-toolbar-filter">
            <UiInput
              v-model="filterActorId"
              placeholder="操作者 User ID"
              data-testid="audit-filter-actor"
            />
          </div>
          <div class="console-toolbar-filter">
            <UiSelectField
              v-model="filterResourceType"
              :options="resourceTypeOptions"
              aria-label="按资源类型筛选"
            />
          </div>
          <UiButton type="submit" variant="outline" size="sm" :disabled="loading">
            <span>筛选</span>
          </UiButton>
        </form>

        <div
          v-if="showEmpty"
          class="text-xs text-[var(--text-muted)] py-8 text-center"
          data-testid="audit-empty"
        >
          当前筛选条件下暂无审计日志记录。
        </div>

        <div
          v-else-if="loadFailed && items.length === 0"
          class="text-xs text-[var(--text-secondary)] py-8 text-center flex flex-col items-center gap-2"
          data-testid="audit-error-state"
        >
          <span>无法加载审计日志，请检查管理员权限后重试。</span>
          <UiButton variant="outline" size="xs" :disabled="loading" @click="loadLogs">
            <RefreshCw :size="12" />
            <span>重试</span>
          </UiButton>
        </div>

        <div v-else-if="items.length > 0" class="console-table-wrap">
          <table class="console-table" data-testid="audit-logs-table">
            <thead>
              <tr>
                <th>Seq</th>
                <th>时间</th>
                <th>操作者 / IP</th>
                <th>动作 (Action)</th>
                <th>目标资源</th>
                <th>状态</th>
                <th>Entry Hash</th>
                <th class="text-right">详情</th>
              </tr>
            </thead>
            <tbody>
              <template v-for="row in items" :key="row.id">
                <tr :data-testid="`audit-row-${row.id}`">
                  <td class="mono-code text-xs text-[var(--text-muted)]">#{{ row.seq }}</td>
                  <td class="text-xs text-[var(--text-secondary)] whitespace-nowrap">
                    {{ formatTime(row.created_at) }}
                  </td>
                  <td>
                    <div class="text-xs font-medium text-[var(--text-primary)]">
                      {{ row.actor_handle ? `@${row.actor_handle}` : row.actor_user_id || 'system' }}
                    </div>
                    <div v-if="row.actor_ip" class="text-[10px] text-[var(--text-muted)] mono-code">
                      {{ row.actor_ip }}
                    </div>
                  </td>
                  <td>
                    <UiBadge variant="secondary">{{ row.action }}</UiBadge>
                  </td>
                  <td class="mono-code text-xs text-[var(--text-secondary)]">
                    {{ row.resource_type || '—' }}<span v-if="row.resource_id">:{{ row.resource_id }}</span>
                  </td>
                  <td>
                    <span
                      class="status-pill"
                      :class="row.status === 'ok' ? 'status-pill--ok' : 'status-pill--danger'"
                    >
                      <span>{{ row.status }}</span>
                    </span>
                  </td>
                  <td class="mono-code text-[11px] text-[var(--text-muted)]" :title="row.entry_hash">
                    {{ shortHash(row.entry_hash) }}
                  </td>
                  <td class="text-right">
                    <UiButton variant="ghost" size="xs" @click="toggleExpand(row.id)">
                      <ChevronDown v-if="expandedIds[row.id]" :size="12" />
                      <ChevronRight v-else :size="12" />
                      <span>元数据</span>
                    </UiButton>
                  </td>
                </tr>
                <tr v-if="expandedIds[row.id]">
                  <td colspan="8" class="bg-[var(--surface-section)]">
                    <div class="flex flex-col gap-2 py-1 text-xs">
                      <div class="flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-[var(--text-muted)] mono-code">
                        <span>ID: {{ row.id }}</span>
                        <span v-if="row.request_id">Request: {{ row.request_id }}</span>
                        <span>PrevHash: {{ shortHash(row.prev_hash) }}</span>
                        <span>EntryHash: {{ row.entry_hash }}</span>
                      </div>
                      <pre class="server-upgrade-cmd-box mono-code"><code>{{ formatMetadata(row.metadata_json) }}</code></pre>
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
          第 {{ currentPage }} / {{ totalPages }} 页 · 共 {{ total }} 条审计记录
        </span>
        <div class="flex items-center gap-2">
          <UiButton
            variant="outline"
            size="xs"
            :disabled="loading || offset <= 0"
            @click="goPrevPage"
          >
            <ChevronLeft :size="12" />
            <span>上一页</span>
          </UiButton>
          <UiButton
            variant="outline"
            size="xs"
            :disabled="loading || offset + limit >= total"
            @click="goNextPage"
          >
            <span>下一页</span>
            <ChevronRight :size="12" />
          </UiButton>
        </div>
      </div>
    </section>
  </div>
</template>
