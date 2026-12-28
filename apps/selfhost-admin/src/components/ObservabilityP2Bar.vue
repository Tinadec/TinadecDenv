<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { Bell, Download, Plus, Send, Trash2 } from '@lucide/vue'
import { UiBadge, UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import { useAdminSessionStore } from '@/stores/adminSession'
import { formatApiError } from '@/lib/api'

const store = useAdminSessionStore()

interface AlertWebhook {
  id: string
  name: string
  target_url: string
  format: 'generic' | 'feishu' | 'slack' | 'discord'
  events: string[]
  enabled: boolean
}

const webhooks = ref<AlertWebhook[]>([])
const name = ref('')
const targetUrl = ref('')
const format = ref<'generic' | 'feishu' | 'slack' | 'discord'>('feishu')
const busy = ref(false)
const msg = ref('')
const err = ref('')

const formatOptions = [
  { value: 'feishu', label: '飞书机器人 Webhook' },
  { value: 'slack', label: 'Slack Webhook' },
  { value: 'discord', label: 'Discord Webhook' },
  { value: 'generic', label: '通用 JSON Webhook' },
]

async function req<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (store.token) headers.Authorization = `Bearer ${store.token}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const res = await fetch(path, {
    method,
    headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    throw new Error(
      (data as { detail?: string; message?: string }).detail ||
        (data as { message?: string }).message ||
        `HTTP ${res.status}`,
    )
  }
  return data as T
}

async function load(): Promise<void> {
  try {
    const res = await req<{ items: AlertWebhook[] }>('GET', '/api/v1/admin/alerts/webhooks')
    webhooks.value = res.items ?? []
  } catch (e) {
    err.value = formatApiError(e)
  }
}

async function addWebhook(): Promise<void> {
  if (!name.value.trim() || !targetUrl.value.trim()) return
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    await req('POST', '/api/v1/admin/alerts/webhooks', {
      name: name.value.trim(),
      target_url: targetUrl.value.trim(),
      format: format.value,
      events: ['backup_failed', 'security_alert'],
    })
    name.value = ''
    targetUrl.value = ''
    msg.value = '告警 Webhook 规则已添加'
    await load()
  } catch (e) {
    err.value = formatApiError(e)
  } finally {
    busy.value = false
  }
}

async function testWebhook(id: string): Promise<void> {
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    const res = await req<{ ok: boolean; status_code: number; error?: string }>(
      'POST',
      `/api/v1/admin/alerts/webhooks/${encodeURIComponent(id)}/test`,
    )
    msg.value = res.ok ? `测试告警发送成功（HTTP ${res.status_code}）` : ''
    if (!res.ok) err.value = res.error || '测试发送失败'
  } catch (e) {
    err.value = formatApiError(e)
  } finally {
    busy.value = false
  }
}

async function deleteWebhook(id: string): Promise<void> {
  if (typeof window !== 'undefined' && !window.confirm('确认删除此告警 Webhook 规则？')) return
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    await req('DELETE', `/api/v1/admin/alerts/webhooks/${encodeURIComponent(id)}`)
    webhooks.value = webhooks.value.filter((w) => w.id !== id)
    msg.value = '已删除告警规则'
  } catch (e) {
    err.value = formatApiError(e)
  } finally {
    busy.value = false
  }
}

async function downloadBundle(): Promise<void> {
  busy.value = true
  err.value = ''
  try {
    const headers: Record<string, string> = { Accept: 'application/json' }
    if (store.token) headers.Authorization = `Bearer ${store.token}`
    const res = await fetch('/api/v1/admin/diagnostics/bundle', { headers })
    if (!res.ok) throw new Error(`HTTP ${res.status}`)
    const blob = await res.blob()
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = 'denv-diagnostics-bundle.json'
    document.body.appendChild(a)
    a.click()
    a.remove()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
    msg.value = '已导出脱敏诊断支持包（不含任何密钥/Token）'
  } catch (e) {
    err.value = formatApiError(e)
  } finally {
    busy.value = false
  }
}

onMounted(() => { void load() })
</script>

<template>
  <section class="settings-group-card" data-testid="observability-p2-bar">
    <div class="settings-group-header">
      <div>
        <h2 class="settings-group-title flex items-center gap-2">
          <Bell :size="15" />
          <span>告警 Webhook 规则、Prometheus 与诊断支持包</span>
        </h2>
        <p class="settings-group-desc">
          指标端点：<code>GET /metrics</code>（支持 <code>DENV_METRICS_TOKEN</code>、管理员令牌或本机回环抓取）。
        </p>
      </div>
      <UiButton variant="outline" size="xs" :disabled="busy" @click="downloadBundle">
        <Download :size="12" /> 导出脱敏诊断包
      </UiButton>
    </div>
    <div class="settings-group-body space-y-3">
      <p v-if="err" class="text-xs text-red-500" role="alert">{{ err }}</p>
      <p v-if="msg" class="text-xs text-blue-500" role="status">{{ msg }}</p>
      <div class="flex flex-wrap items-center gap-2">
        <UiInput v-model="name" placeholder="规则名称（如 运维飞书群）" class="w-44" />
        <UiInput v-model="targetUrl" placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/..." class="flex-1 min-w-[240px]" />
        <UiSelectField v-model="format" :options="formatOptions" aria-label="Webhook 格式" class="w-44" />
        <UiButton size="sm" :disabled="busy || !name.trim() || !targetUrl.trim()" @click="addWebhook">
          <Plus :size="13" /> 添加
        </UiButton>
      </div>
      <div v-if="webhooks.length === 0" class="text-xs text-[var(--text-muted)]">尚未配置告警 Webhook 规则。</div>
      <div v-else class="flex flex-col divide-y divide-[var(--border-muted)]">
        <div v-for="w in webhooks" :key="w.id" class="py-2 flex items-center justify-between gap-2">
          <div class="min-w-0">
            <div class="flex items-center gap-2">
              <strong class="text-[13px]">{{ w.name }}</strong>
              <UiBadge variant="outline">{{ w.format }}</UiBadge>
            </div>
            <div class="text-[11px] text-[var(--text-muted)] truncate">{{ w.target_url }}</div>
          </div>
          <div class="flex items-center gap-1.5 shrink-0">
            <UiButton variant="outline" size="xs" :disabled="busy" @click="testWebhook(w.id)">
              <Send :size="12" /> 测试
            </UiButton>
            <UiButton variant="destructive" size="xs" :disabled="busy" @click="deleteWebhook(w.id)">
              <Trash2 :size="12" /> 删除
            </UiButton>
          </div>
        </div>
      </div>
    </div>
  </section>
</template>
