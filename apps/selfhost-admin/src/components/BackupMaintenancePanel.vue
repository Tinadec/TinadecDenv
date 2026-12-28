<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  Archive,
  CheckCircle2,
  DatabaseBackup,
  Download,
  Link2,
  Play,
  RefreshCw,
  ShieldCheck,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiSwitch,
} from '@denv/tinadec-ui/ui'
import { formatApiError, type AdminBackupItem } from '@/lib/api'
import BackupP1Bar from './BackupP1Bar.vue'
import { settlePanelLoads, shouldShowEmptyState } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const backupsLoaded = ref(false)
const backupsLoadFailed = ref(false)
const runningBackup = ref(false)
const downloadingName = ref<string | null>(null)
const savingUnfurl = ref(false)

const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const backups = ref<AdminBackupItem[]>([])
const retention = ref(7)
const latestRunBackup = ref<AdminBackupItem | null>(null)

// Pillar 3.2: Link Unfurl Master Toggle
const linkUnfurlEnabled = ref(true)
const linkUnfurlUpdatedAt = ref<number | undefined>(undefined)

const showBackupsEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: backupsLoaded.value,
    hasError: backupsLoadFailed.value,
    itemCount: backups.value.length,
  }),
)

const totalBackupSizeBytes = computed(() =>
  backups.value.reduce((acc, b) => acc + (b.size_bytes || 0), 0),
)

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val >= 10 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`
}

function formatTime(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

function shortSha(sha?: string): string {
  if (!sha) return '—'
  return sha.length > 16 ? `${sha.slice(0, 14)}…` : sha
}

async function loadAll(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  let backupsOk = false
  try {
    const outcome = await settlePanelLoads([
      {
        label: '热备份归档列表',
        run: () => store.api.listBackups(),
        onSuccess: (res) => {
          backups.value = res.backups ?? []
          retention.value = res.retention ?? 7
          backupsLoaded.value = true
          backupsOk = true
        },
      },
      {
        label: '链接预览主开关',
        run: () => store.api.getLinkUnfurlConfig(),
        onSuccess: (res) => {
          linkUnfurlEnabled.value = res.enabled
          linkUnfurlUpdatedAt.value = res.updated_at
        },
      },
    ])
    backupsLoadFailed.value = !backupsOk
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
  } finally {
    loading.value = false
  }
}

async function handleToggleLinkUnfurl(nextVal: boolean): Promise<void> {
  savingUnfurl.value = true
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const res = await store.api.putLinkUnfurlConfig(nextVal)
    linkUnfurlEnabled.value = res.enabled
    linkUnfurlUpdatedAt.value = res.updated_at
    feedbackOk.value = res.enabled
      ? '已开启全站链接预览 (OpenGraph Unfurl)，所有抓取均经 SSRF 防护与同源图片重编码代理。'
      : '已关闭全站链接预览 (OpenGraph Unfurl)，服务端将立即停止所有外部 URL 抓取。'
  } catch (err) {
    feedbackError.value = `更新链接预览开关失败：${formatApiError(err)}`
  } finally {
    savingUnfurl.value = false
  }
}

async function handleRunBackup(): Promise<void> {
  runningBackup.value = true
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const res = await store.api.runBackup()
    latestRunBackup.value = res.backup
    backups.value = [res.backup, ...backups.value.filter((b) => b.name !== res.backup.name)]
    backupsLoaded.value = true
    backupsLoadFailed.value = false
    feedbackOk.value = `已完成一致性热备份「${res.backup.name}」（${formatBytes(res.backup.size_bytes)} · ${res.backup.blob_count} 个 Blob 对象）。`
  } catch (err) {
    feedbackError.value = `执行热备份失败：${formatApiError(err)}`
  } finally {
    runningBackup.value = false
  }
}

async function handleDownload(backup: AdminBackupItem): Promise<void> {
  downloadingName.value = backup.name
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const { blob, filename } = await store.api.downloadBackupArchive(backup.name)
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
    feedbackOk.value = `已开始下载备份归档「${filename}」（SHA-256: ${shortSha(backup.db_sha256)}），下载记录已写入审计日志。`
  } catch (err) {
    feedbackError.value = `下载备份失败：${formatApiError(err)}`
  } finally {
    downloadingName.value = null
  }
}

onMounted(() => {
  void loadAll()
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-backups">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="backups-error-banner">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <AlertTriangle :size="15" class="shrink-0" />
              <span>{{ feedbackError }}</span>
            </div>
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
        <UiAlert data-testid="backups-ok-banner">
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Card 1: Link Unfurl Master Toggle (Pillar 3.2) -->
    <BackupP1Bar />
    <section class="settings-group-card" data-testid="admin-link-unfurl-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Link2 :size="15" />
            <span>链接预览安全总开关 (OpenGraph Link Unfurl)</span>
          </h2>
          <p class="settings-group-desc">
            控制服务端是否解析聊天消息中的外部网页摘要；开启时内置 SSRF 内网封锁、DNS Rebinding 钉选与同源缩略图去 EXIF 重编码代理。
          </p>
        </div>
        <div class="flex items-center gap-3 shrink-0">
          <span
            class="status-pill"
            :class="linkUnfurlEnabled ? 'status-pill--ok' : 'status-pill--neutral'"
          >
            <span>{{ linkUnfurlEnabled ? '已开启' : '已关闭' }}</span>
          </span>
          <UiSwitch
            :model-value="linkUnfurlEnabled"
            :disabled="savingUnfurl"
            aria-label="全站链接预览总开关"
            data-testid="admin-link-unfurl-switch"
            @update:model-value="handleToggleLinkUnfurl"
          />
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          调用 <code>GET / PUT /api/v1/admin/link-unfurl</code>
        </span>
        <span v-if="linkUnfurlUpdatedAt" class="text-[11px] text-[var(--text-muted)]">
          最近修改：{{ formatTime(linkUnfurlUpdatedAt) }}
        </span>
      </div>
    </section>

    <!-- KPI Tiles for Backups -->
    <div class="field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">当前归档快照数</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">{{ backups.length }}</span>
          <UiBadge variant="secondary">保留最近 {{ retention }} 份</UiBadge>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">累计归档体积</span>
        <div class="flex items-baseline justify-between mt-1">
          <span class="metric-value">{{ formatBytes(totalBackupSizeBytes) }}</span>
          <UiBadge variant="outline">DB + Blobs + Manifest</UiBadge>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">最新一致性快照</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value text-[14px]">
            {{ backups[0] ? formatTime(backups[0].created_at) : '尚未备份' }}
          </span>
          <span
            class="status-pill"
            :class="backups.length > 0 ? 'status-pill--ok' : 'status-pill--neutral'"
          >
            <ShieldCheck :size="11" />
            <span>{{ backups.length > 0 ? '原子快照' : '待执行' }}</span>
          </span>
        </div>
      </div>
    </div>

    <!-- Card 2: Consistent SQLite + Blob Hot Backup -->
    <section class="settings-group-card" data-testid="admin-backups-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <DatabaseBackup :size="15" />
            <span>一致性热备份与归档下载 (SQLite VACUUM INTO + Blob Manifest)</span>
          </h2>
          <p class="settings-group-desc">
            单次快照同时打包一致性 SQLite 数据库、所有被引用的本地附件/头像 Blob 及 SHA-256 校验 <code>manifest.json</code>，支持不停机原子落盘。
          </p>
        </div>
        <div class="flex flex-wrap items-center gap-2 shrink-0">
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
            <RefreshCw :size="13" />
            <span>刷新</span>
          </UiButton>
          <UiButton
            size="sm"
            :disabled="runningBackup"
            data-testid="admin-backup-run-btn"
            @click="handleRunBackup"
          >
            <Play :size="13" />
            <span>{{ runningBackup ? '正在生成快照...' : '立即执行热备份' }}</span>
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <Transition name="console-card">
          <div
            v-if="latestRunBackup"
            class="rounded-[var(--radius-control-md)] border border-[var(--border-default)] bg-[var(--surface-section)] p-3.5 flex flex-wrap items-center justify-between gap-3"
            data-testid="admin-backup-latest-banner"
          >
            <div class="min-w-0">
              <div class="text-xs font-semibold text-[var(--text-primary)]">
                最新热备份已完成：{{ latestRunBackup.name }}
              </div>
              <div class="text-[11px] text-[var(--text-muted)] mono-code mt-0.5">
                DB SHA-256: {{ shortSha(latestRunBackup.db_sha256) }} · max_seq #{{ latestRunBackup.max_message_seq }} · {{ latestRunBackup.blob_count }} blobs
              </div>
            </div>
            <UiButton
              variant="outline"
              size="xs"
              :disabled="downloadingName === latestRunBackup.name"
              @click="handleDownload(latestRunBackup)"
            >
              <Download :size="12" />
              <span>下载此快照</span>
            </UiButton>
          </div>
        </Transition>

        <div
          v-if="showBackupsEmpty"
          class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
          data-testid="backups-empty"
        >
          <Archive :size="20" class="text-[var(--text-muted)]" />
          <div class="text-[13px] font-semibold text-[var(--text-primary)]">
            尚无历史热备份归档
          </div>
          <p class="text-xs text-[var(--text-secondary)]">
            点击上方「立即执行热备份」生成首份包含 SQLite + 本地 Blob + Manifest 的一致性归档包。
          </p>
        </div>

        <div
          v-else-if="backupsLoadFailed && backups.length === 0"
          class="text-xs text-[var(--text-secondary)] py-6 text-center flex flex-col items-center gap-2"
          data-testid="backups-error-state"
        >
          <span>无法加载热备份列表，请检查服务端状态后重试。</span>
          <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
            <RefreshCw :size="12" />
            <span>重试</span>
          </UiButton>
        </div>

        <div v-else-if="backups.length > 0" class="console-table-wrap">
          <table class="console-table" data-testid="backups-table">
            <thead>
              <tr>
                <th>归档文件名 / Backup ID</th>
                <th>创建时间</th>
                <th>体积 / 版本</th>
                <th>DB SHA-256 / Seq</th>
                <th>Blob 清单状态</th>
                <th class="text-right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="b in backups"
                :key="b.name"
                :data-testid="`backup-row-${b.name}`"
              >
                <td>
                  <div class="font-semibold text-xs text-[var(--text-primary)] mono-code">
                    {{ b.name }}
                  </div>
                  <div class="text-[10px] text-[var(--text-muted)] mono-code">
                    {{ b.backup_id }}
                  </div>
                </td>
                <td class="text-xs text-[var(--text-secondary)] whitespace-nowrap">
                  {{ formatTime(b.created_at) }}
                </td>
                <td>
                  <div class="text-xs font-medium text-[var(--text-primary)]">
                    {{ formatBytes(b.size_bytes) }}
                  </div>
                  <div class="text-[10px] text-[var(--text-muted)] mono-code">
                    schema {{ b.schema_version ?? '—' }} · {{ b.app_version || 'selfhost' }}
                  </div>
                </td>
                <td>
                  <div class="mono-code text-[11px] text-[var(--text-secondary)]" :title="b.db_sha256">
                    {{ shortSha(b.db_sha256) }}
                  </div>
                  <div class="text-[10px] text-[var(--text-muted)] mono-code">
                    max_seq #{{ b.max_message_seq }}
                  </div>
                </td>
                <td>
                  <div class="flex flex-wrap items-center gap-1.5">
                    <UiBadge variant="secondary">{{ b.blob_count }} blobs</UiBadge>
                    <span
                      v-if="b.missing_blobs_count > 0 || (b.warnings && b.warnings.length > 0)"
                      class="status-pill status-pill--warn"
                      :title="(b.warnings ?? []).join('; ')"
                    >
                      <span>{{ b.missing_blobs_count }} 缺失告警</span>
                    </span>
                    <span v-else class="status-pill status-pill--ok">
                      <span>完整</span>
                    </span>
                  </div>
                </td>
                <td class="text-right">
                  <UiButton
                    variant="outline"
                    size="xs"
                    :disabled="downloadingName === b.name"
                    :data-testid="`backup-download-btn-${b.name}`"
                    @click="handleDownload(b)"
                  >
                    <Download :size="12" />
                    <span>{{ downloadingName === b.name ? '下载中...' : '下载归档' }}</span>
                  </UiButton>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          下载使用 Bearer 鉴权流式获取（URL 绝不携带 Token）· 兼容 <code>denv-migrate</code> SQLite → PostgreSQL 迁移工具
        </span>
      </div>
    </section>
  </div>
</template>
