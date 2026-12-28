<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { HardDrive, Trash2, RefreshCw } from '@lucide/vue'
import { UiBadge, UiButton } from '@denv/tinadec-ui/ui'
import { useAdminSessionStore } from '@/stores/adminSession'
import { formatApiError } from '@/lib/api'

const store = useAdminSessionStore()
interface StorageStats {
  blob_root_dir: string
  disk_free_bytes: number
  disk_total_bytes: number
  disk_used_bytes: number
  categories: Record<string, { count: number; bytes: number }>
  orphan_count: number
  orphan_bytes: number
}
const stats = ref<StorageStats | null>(null)
const msg = ref('')
const err = ref('')
const busy = ref(false)

function fmt(bytes?: number): string {
  const b = bytes ?? 0
  if (b < 1024) return `${b} B`
  if (b < 1024 * 1024) return `${(b / 1024).toFixed(1)} KiB`
  if (b < 1024 * 1024 * 1024) return `${(b / 1024 / 1024).toFixed(1)} MiB`
  return `${(b / 1024 / 1024 / 1024).toFixed(2)} GiB`
}

async function req<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (store.token) headers.Authorization = `Bearer ${store.token}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const res = await fetch(path, { method, headers, body: body !== undefined ? JSON.stringify(body) : undefined })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error((data as { message?: string; detail?: string }).detail || (data as { message?: string }).message || `HTTP ${res.status}`)
  return data as T
}

async function load(): Promise<void> {
  busy.value = true
  err.value = ''
  try {
    stats.value = await req<StorageStats>('GET', '/api/v1/admin/storage/stats')
  } catch (e) {
    err.value = formatApiError(e)
  } finally {
    busy.value = false
  }
}

async function runGc(dryRun: boolean): Promise<void> {
  if (!dryRun && typeof window !== 'undefined' && !window.confirm('确认永久删除未被任何数据库记录引用的本地孤儿 Blob 文件？')) return
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    const res = await req<{ dry_run: boolean; orphan_files: number; reclaimed_bytes: number }>('POST', '/api/v1/admin/storage/gc', { dry_run: dryRun })
    msg.value = dryRun
      ? `预演扫描发现 ${res.orphan_files} 个孤儿文件（可回收 ${fmt(res.reclaimed_bytes)}）`
      : `已清理 ${res.orphan_files} 个孤儿文件（释放 ${fmt(res.reclaimed_bytes)}）`
    if (!dryRun) await load()
  } catch (e) {
    err.value = formatApiError(e)
  } finally {
    busy.value = false
  }
}

onMounted(() => { void load() })
</script>

<template>
  <section class="settings-group-card" data-testid="storage-stats-bar">
    <div class="settings-group-header">
      <div>
        <h2 class="settings-group-title flex items-center gap-2">
          <HardDrive :size="15" />
          <span>媒体目录用量与孤儿 Blob 清理</span>
        </h2>
        <p class="settings-group-desc">
          路径：<code>{{ stats?.blob_root_dir || '—' }}</code>（按 <code>avatars/</code> · <code>relay-media/</code> · <code>attachments/</code> 同构 S3 前缀分目录，便于后续 rsync 或 rclone 迁移）。
        </p>
      </div>
      <div class="flex items-center gap-2">
        <UiButton variant="outline" size="xs" :disabled="busy" @click="load"><RefreshCw :size="12" /> 刷新</UiButton>
        <UiButton variant="outline" size="xs" :disabled="busy" @click="runGc(true)">GC 预演</UiButton>
        <UiButton variant="destructive" size="xs" :disabled="busy || !stats?.orphan_count" @click="runGc(false)"><Trash2 :size="12" /> 清理孤儿文件</UiButton>
      </div>
    </div>
    <div class="settings-group-body">
      <p v-if="err" class="text-xs text-red-500 mb-2">{{ err }}</p>
      <p v-if="msg" class="text-xs text-blue-500 mb-2">{{ msg }}</p>
      <div v-if="stats" class="field-grid-3">
        <div class="metric-tile">
          <span class="metric-label">磁盘可用 / 总量</span>
          <div class="metric-value text-[15px] mt-1">{{ fmt(stats.disk_free_bytes) }} / {{ fmt(stats.disk_total_bytes) }}</div>
        </div>
        <div class="metric-tile">
          <span class="metric-label">头像 / 7天中继 / 持久附件</span>
          <div class="text-xs mt-1 space-y-0.5 text-[var(--text-secondary)]">
            <div>avatars: {{ stats.categories.avatars?.count ?? 0 }} ({{ fmt(stats.categories.avatars?.bytes) }})</div>
            <div>relay-media: {{ stats.categories['relay-media']?.count ?? 0 }} ({{ fmt(stats.categories['relay-media']?.bytes) }})</div>
            <div>attachments: {{ stats.categories.attachments?.count ?? 0 }} ({{ fmt(stats.categories.attachments?.bytes) }})</div>
          </div>
        </div>
        <div class="metric-tile">
          <span class="metric-label">本地孤儿 Blob</span>
          <div class="flex items-baseline justify-between mt-1">
            <span class="metric-value text-[15px]">{{ stats.orphan_count }}</span>
            <UiBadge variant="outline">{{ fmt(stats.orphan_bytes) }}</UiBadge>
          </div>
        </div>
      </div>
    </div>
  </section>
</template>
