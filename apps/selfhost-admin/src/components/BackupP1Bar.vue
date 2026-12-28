<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { CheckCircle2, Clock, Trash2, ShieldAlert } from '@lucide/vue'
import { UiBadge, UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { useAdminSessionStore } from '@/stores/adminSession'
import { formatApiError } from '@/lib/api'

const store = useAdminSessionStore()

const intervalHours = ref('0')
const retention = ref('7')
const supported = ref(true)
const lastAutoAt = ref(0)
const lastAutoErr = ref('')
const verifyTarget = ref('')
const statusMsg = ref('')
const errMsg = ref('')
const busy = ref(false)

async function authedJson<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (store.token) headers.Authorization = `Bearer ${store.token}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const res = await fetch(path, {
    method,
    headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error((data as { message?: string; detail?: string }).detail || (data as { message?: string }).message || `HTTP ${res.status}`)
  return data as T
}

async function loadSchedule(): Promise<void> {
  try {
    const res = await authedJson<{ supported: boolean; interval_hours: number; retention: number; last_auto_at: number; last_auto_err: string }>('GET', '/api/v1/admin/backups/schedule')
    supported.value = res.supported
    intervalHours.value = String(res.interval_hours ?? 0)
    retention.value = String(res.retention ?? 7)
    lastAutoAt.value = res.last_auto_at ?? 0
    lastAutoErr.value = res.last_auto_err ?? ''
  } catch (err) {
    errMsg.value = formatApiError(err)
  }
}

async function saveSchedule(): Promise<void> {
  busy.value = true
  statusMsg.value = ''
  errMsg.value = ''
  try {
    await authedJson('PUT', '/api/v1/admin/backups/schedule', {
      interval_hours: Math.max(0, Number.parseInt(intervalHours.value, 10) || 0),
      retention: Math.max(1, Number.parseInt(retention.value, 10) || 7),
    })
    statusMsg.value = '自动备份调度已保存（设 0 小时可关闭自动备份）'
  } catch (err) {
    errMsg.value = formatApiError(err)
  } finally {
    busy.value = false
  }
}

async function verifyArchive(): Promise<void> {
  const name = verifyTarget.value.trim()
  if (!name) return
  busy.value = true
  statusMsg.value = ''
  errMsg.value = ''
  try {
    const res = await authedJson<{ valid: boolean; error?: string }>('POST', `/api/v1/admin/backups/${encodeURIComponent(name)}/verify`)
    statusMsg.value = res.valid ? `归档校验通过：${name}` : ''
    if (!res.valid) errMsg.value = `校验失败：${res.error || name}`
  } catch (err) {
    errMsg.value = formatApiError(err)
  } finally {
    busy.value = false
  }
}

async function deleteArchive(): Promise<void> {
  const name = verifyTarget.value.trim()
  if (!name) return
  if (typeof window !== 'undefined' && !window.confirm(`确认删除备份归档「${name}」？（系统至少保留最近 1 份）`)) return
  busy.value = true
  statusMsg.value = ''
  errMsg.value = ''
  try {
    await authedJson('DELETE', `/api/v1/admin/backups/${encodeURIComponent(name)}`)
    statusMsg.value = `已删除归档：${name}`
    verifyTarget.value = ''
  } catch (err) {
    errMsg.value = formatApiError(err)
  } finally {
    busy.value = false
  }
}

onMounted(() => { void loadSchedule() })
</script>

<template>
  <section class="settings-group-card" data-testid="backup-p1-bar">
    <div class="settings-group-header">
      <div>
        <h2 class="settings-group-title flex items-center gap-2">
          <Clock :size="15" />
          <span>定时备份调度、归档校验与灾备说明</span>
        </h2>
        <p class="settings-group-desc">
          自动按间隔执行 SQLite 热备份并按保留份数清理旧快照；支持 SHA-256 完整性校验与旧归档删除。
        </p>
      </div>
      <UiBadge :variant="supported ? 'secondary' : 'outline'">
        {{ supported ? 'SQLite 热备份可用' : 'PG 部署请使用 pg_dump' }}
      </UiBadge>
    </div>
    <div class="settings-group-body space-y-3">
      <div class="rounded-md border border-[var(--border-subtle)] p-2.5 text-xs text-[var(--text-secondary)] flex items-start gap-2">
        <ShieldAlert :size="14" class="shrink-0 mt-0.5" />
        <span>风险提示：切换到 S3 / R2 / 外部图床后，远端对象<strong>不会</strong>被包含在本地备份压缩包内，请单独配置存储桶版本控制或 rclone 异地同步。</span>
      </div>
      <p v-if="errMsg" class="text-xs text-red-500" role="alert">{{ errMsg }}</p>
      <p v-if="statusMsg" class="text-xs text-blue-500" role="status">{{ statusMsg }}</p>
      <div class="flex flex-wrap items-end gap-3">
        <div>
          <label class="field-label">自动备份间隔 (小时，0=关闭)</label>
          <UiInput v-model="intervalHours" type="number" class="w-32" />
        </div>
        <div>
          <label class="field-label">保留份数</label>
          <UiInput v-model="retention" type="number" class="w-24" />
        </div>
        <UiButton size="sm" :disabled="busy" @click="saveSchedule">保存调度</UiButton>
        <span v-if="lastAutoAt" class="text-xs text-[var(--text-muted)]">
          上次自动：{{ new Date(lastAutoAt).toLocaleString() }}
          <template v-if="lastAutoErr">（失败：{{ lastAutoErr }}）</template>
        </span>
      </div>
      <div class="flex flex-wrap items-center gap-2 pt-2 border-t border-[var(--border-subtle)]">
        <UiInput v-model="verifyTarget" placeholder="输入备份文件名（如 denv-backup-xxx.tar.gz）" class="flex-1 min-w-[240px]" />
        <UiButton variant="outline" size="sm" :disabled="busy || !verifyTarget.trim()" @click="verifyArchive">
          <CheckCircle2 :size="13" /> 校验完整性
        </UiButton>
        <UiButton variant="destructive" size="sm" :disabled="busy || !verifyTarget.trim()" @click="deleteArchive">
          <Trash2 :size="13" /> 删除归档
        </UiButton>
      </div>
    </div>
  </section>
</template>
