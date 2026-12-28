<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { Activity, RefreshCw } from '@lucide/vue'
import { UiBadge, UiButton } from '@denv/tinadec-ui/ui'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()
interface RuntimeMetrics {
  service: string
  version: string
  uptime_seconds: number
  db_backend: string
  db_ok: boolean
  db_latency_ms: number
  goroutines: number
  heap_alloc_mb: number
  disk_free_bytes: number
  disk_total_bytes: number
}
const metrics = ref<RuntimeMetrics | null>(null)
const loading = ref(false)

function fmtUptime(sec = 0): string {
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  return h > 0 ? `${h}h ${m}m` : `${m}m ${sec % 60}s`
}

function fmtGb(bytes = 0): string {
  return `${(bytes / 1024 / 1024 / 1024).toFixed(1)} GiB`
}

async function load(): Promise<void> {
  loading.value = true
  try {
    const headers: Record<string, string> = { Accept: 'application/json' }
    if (store.token) headers.Authorization = `Bearer ${store.token}`
    const res = await fetch('/api/v1/admin/diagnostics/runtime', { headers })
    if (res.ok) metrics.value = await res.json()
  } finally {
    loading.value = false
  }
}

onMounted(() => { void load() })
</script>

<template>
  <section class="settings-group-card" data-testid="runtime-metrics-bar">
    <div class="settings-group-header">
      <div>
        <h2 class="settings-group-title flex items-center gap-2">
          <Activity :size="15" />
          <span>运行时健康与资源遥测</span>
        </h2>
        <p class="settings-group-desc">对应无鉴权探活端点 <code>GET /readyz</code>（供 Docker / K8s / LB 探针使用）。</p>
      </div>
      <UiButton variant="outline" size="xs" :disabled="loading" @click="load"><RefreshCw :size="12" /> 刷新</UiButton>
    </div>
    <div v-if="metrics" class="settings-group-body field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">数据库 ({{ metrics.db_backend }})</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value text-[15px]">{{ metrics.db_latency_ms }} ms</span>
          <UiBadge :variant="metrics.db_ok ? 'secondary' : 'destructive'">{{ metrics.db_ok ? 'OK' : 'ERR' }}</UiBadge>
        </div>
      </div>
      <div class="metric-tile">
        <span class="metric-label">Goroutines / 堆内存</span>
        <div class="metric-value text-[15px] mt-1">{{ metrics.goroutines }} / {{ metrics.heap_alloc_mb.toFixed(1) }} MB</div>
      </div>
      <div class="metric-tile">
        <span class="metric-label">运行时长 / 媒体盘可用</span>
        <div class="metric-value text-[15px] mt-1">{{ fmtUptime(metrics.uptime_seconds) }} · {{ fmtGb(metrics.disk_free_bytes) }}</div>
      </div>
    </div>
  </section>
</template>
