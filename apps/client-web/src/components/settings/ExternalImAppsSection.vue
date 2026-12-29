<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { ExternalLink, RefreshCw, Trash2 } from '@lucide/vue'
import { UiBadge, UiButton, UiInput, UiSwitch } from '@denv/tinadec-ui/ui'
import { requestJson } from '../../lib/realApi'
import { settingsFailed, settingsSaved } from '../../lib/settings'

interface AppCatalogItem {
  id: string
  platform: string
  display_name: string
  install_mode: 'official_app' | 'isv_store' | 'self_built_ws' | 'webhook'
  status: 'available' | 'pending_qualification' | 'missing_server_config'
  status_label: string
  supports_self_built_ws: boolean
  fallback_mode?: string
  qualification_note?: string
}

interface AppInstallation {
  id: string
  platform: string
  install_mode: string
  external_tenant_id: string
  space_id: string
  channel_id: string
  status: string
  created_at: number
}

interface ChannelSubscription {
  id: string
  installation_id: string
  conversation_id: string
  external_channel_id: string
  events: string[]
  allow_companion_mention: boolean
  deep_link_enabled: boolean
}

interface InstallInitResult {
  platform: string
  status: string
  authorize_url?: string
  bind_token?: string
  bot_command?: string
  message?: string
}

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

const loading = ref(false)
const catalog = ref<AppCatalogItem[]>([])
const installations = ref<AppInstallation[]>([])
const subscriptions = ref<ChannelSubscription[]>([])
const activeSelfBuilt = ref<string | null>(null)
const pendingInstall = ref<InstallInitResult | null>(null)

const selfBuiltForm = ref({
  conversation_id: '',
  external_channel_id: '',
  app_id: '',
  app_secret: '',
  bot_token: '',
  webhook_url: '',
})

const subForm = ref({
  installation_id: '',
  conversation_id: '',
  external_channel_id: '',
  events: ['work_item', 'approval', 'companion_reply'] as string[],
  allow_companion_mention: true,
  deep_link_enabled: true,
})

const eventOptions = [
  { key: 'work_item', zh: '看板任务变更', en: 'Work item updates' },
  { key: 'approval', zh: '审批与 Diff 请求', en: 'Approvals & Diff gates' },
  { key: 'companion_reply', zh: 'AI 伙伴回复', en: 'Companion replies' },
  { key: 'scm_pr', zh: 'PR 与 CI 动态', en: 'PR & CI events' },
  { key: 'alert', zh: '系统告警', en: 'System alerts' },
]

async function loadAll(): Promise<void> {
  loading.value = true
  try {
    const [catRes, instRes, subRes] = await Promise.all([
      requestJson<{ items: AppCatalogItem[] }>('/api/v1/connectors/apps/catalog'),
      requestJson<{ items: AppInstallation[] }>('/api/v1/connectors/apps/installations'),
      requestJson<{ items: ChannelSubscription[] }>('/api/v1/connectors/apps/subscriptions'),
    ])
    catalog.value = catRes.items ?? []
    installations.value = instRes.items ?? []
    subscriptions.value = subRes.items ?? []
    if (!subForm.value.installation_id && installations.value.length > 0) {
      subForm.value.installation_id = installations.value[0].id
    }
  } catch (err) {
    settingsFailed(err)
  } finally {
    loading.value = false
  }
}

async function beginInstall(item: AppCatalogItem): Promise<void> {
  if (item.status === 'pending_qualification') {
    activeSelfBuilt.value = item.platform
    return
  }
  try {
    const res = await requestJson<InstallInitResult>(
      `/api/v1/connectors/apps/${encodeURIComponent(item.platform)}/install`,
    )
    pendingInstall.value = res
    if (res.authorize_url && res.authorize_url.startsWith('http')) {
      settingsSaved(isZh.value ? '已生成安装链接，请前往平台完成授权' : 'Install link ready')
    }
  } catch (err) {
    settingsFailed(err)
  }
}

async function saveSelfBuilt(platform: string): Promise<void> {
  const f = selfBuiltForm.value
  const creds: Record<string, string> = {}
  if (platform === 'lark') {
    creds.app_id = f.app_id
    creds.app_secret = f.app_secret
    creds.long_conn = 'true'
  } else if (platform === 'dingtalk') {
    creds.client_id = f.app_id
    creds.client_secret = f.app_secret
    creds.stream_mode = 'true'
    if (f.webhook_url) creds.webhook_url = f.webhook_url
  } else if (platform === 'wecom') {
    creds.bot_id = f.app_id
    creds.bot_secret = f.app_secret
    creds.openws = 'true'
    if (f.webhook_url) creds.webhook_url = f.webhook_url
  } else if (platform === 'discord') {
    creds.bot_token = f.bot_token
    creds.gateway_ws = 'true'
  } else if (platform === 'telegram') {
    creds.bot_token = f.bot_token
    creds.poll = 'true'
  } else if (platform === 'slack') {
    creds.bot_token = f.bot_token
    creds.app_token = f.app_secret
    creds.socket_mode = 'true'
  }
  try {
    await requestJson(`/api/v1/connectors/${encodeURIComponent(platform)}`, {
      method: 'POST',
      body: {
        conversation_id: f.conversation_id.trim(),
        external_channel_id: f.external_channel_id.trim(),
        credentials: creds,
        sync_mode: 'bidirectional',
        enabled: true,
      },
    })
    activeSelfBuilt.value = null
    settingsSaved(isZh.value ? '已保存自建长连接配置' : 'Self-built long-connection saved')
    await loadAll()
  } catch (err) {
    settingsFailed(err)
  }
}

async function removeInstallation(id: string): Promise<void> {
  try {
    await requestJson(`/api/v1/connectors/apps/installations/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    })
    settingsSaved(isZh.value ? '已卸载应用' : 'App uninstalled')
    await loadAll()
  } catch (err) {
    settingsFailed(err)
  }
}

function toggleEvent(evKey: string): void {
  const set = new Set(subForm.value.events)
  if (set.has(evKey)) set.delete(evKey)
  else set.add(evKey)
  subForm.value.events = Array.from(set)
}

async function saveSubscription(): Promise<void> {
  try {
    await requestJson('/api/v1/connectors/apps/subscriptions', {
      method: 'PUT',
      body: { ...subForm.value },
    })
    settingsSaved(isZh.value ? '频道推送订阅已保存' : 'Channel subscription saved')
    await loadAll()
  } catch (err) {
    settingsFailed(err)
  }
}

function statusVariant(status: AppCatalogItem['status']): 'default' | 'secondary' | 'outline' {
  if (status === 'available') return 'default'
  if (status === 'pending_qualification') return 'outline'
  return 'secondary'
}

onMounted(() => {
  void loadAll()
})
</script>

<template>
  <section class="settings-section" data-testid="external-im-apps-section">
    <div class="settings-section-head">
      <div>
        <h2>{{ isZh ? '外部 IM 应用与项目推送' : 'External IM Apps & Push' }}</h2>
        <p class="settings-muted">
          {{
            isZh
              ? '将 Denv 作为应用接入常用 IM，推送任务进度与审批卡片，并在 IM 内直接唤醒本地 Office 伙伴。'
              : 'Connect Denv into your daily IM tools to push work items, approval cards, and route companion commands.'
          }}
        </p>
      </div>
      <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
        <RefreshCw :size="14" />
        <span>{{ isZh ? '刷新' : 'Refresh' }}</span>
      </UiButton>
    </div>

    <div class="settings-notice" role="note" data-testid="im-apps-boundary-notice">
      <strong>{{ isZh ? '定位与安全说明：' : 'Scope & Security:' }}</strong>
      <span>
        {{
          isZh
            ? '此处为团队/云端中枢通道（支持多人 @伙伴、审批卡、24h 离线队列与深链），服务端需处理频道明文消息（与 denv-relayd v2 端到端密文盲转发相互独立）。个人微信 iLink 扫码及零云端私有直连请改用 Office 本机面板；同一 Bot Token 请勿同时填入 Denv 与 Office 本机，以免抢消息或双倍回复。'
            : 'Denv Connectors handle team @companion, approvals, 24h offline queue, and deep links; the server processes plaintext channel messages (separate from blind-forwarding denv-relayd v2). Use Office local mode for personal WeChat iLink or private BYO tokens. Do NOT enter the same Bot Token in both Denv and Office.'
        }}
      </span>
    </div>

    <div class="settings-card-grid">
      <article v-for="item in catalog" :key="item.id" class="settings-card" :data-testid="`im-app-card-${item.id}`">
        <header class="settings-card-head">
          <strong>{{ item.display_name }}</strong>
          <UiBadge :variant="statusVariant(item.status)">
            {{
              item.status === 'pending_qualification'
                ? isZh ? '资质筹备中' : 'Pending ISV'
                : item.status === 'available'
                  ? isZh ? '可一键安装' : 'Ready'
                  : isZh ? '待配置环境变量' : 'Setup Needed'
            }}
          </UiBadge>
        </header>
        <p class="settings-muted">
          {{ item.qualification_note || item.status_label }}
        </p>
        <div class="settings-card-actions">
          <UiButton
            v-if="item.status !== 'pending_qualification'"
            size="sm"
            @click="beginInstall(item)"
          >
            <ExternalLink :size="13" />
            <span>{{ isZh ? '一键安装' : 'Install' }}</span>
          </UiButton>
          <UiButton
            v-if="item.supports_self_built_ws"
            variant="outline"
            size="sm"
            @click="activeSelfBuilt = activeSelfBuilt === item.platform ? null : item.platform"
          >
            <span>{{ isZh ? '自建长连接 / 卡片' : 'Self-built WS / Card' }}</span>
          </UiButton>
        </div>

        <div v-if="activeSelfBuilt === item.platform" class="settings-inline-form">
          <UiInput
            v-model="selfBuiltForm.conversation_id"
            :placeholder="isZh ? 'Denv 会话 ID' : 'Denv Conversation ID'"
          />
          <UiInput
            v-model="selfBuiltForm.external_channel_id"
            :placeholder="isZh ? '外部群 ID / Chat ID' : 'External Channel / Chat ID'"
          />
          <UiInput
            v-if="item.platform === 'lark' || item.platform === 'dingtalk' || item.platform === 'wecom'"
            v-model="selfBuiltForm.app_id"
            :placeholder="isZh ? 'App ID / Client ID / Bot ID' : 'App ID / Client ID / Bot ID'"
          />
          <UiInput
            v-if="item.platform === 'lark' || item.platform === 'dingtalk' || item.platform === 'wecom' || item.platform === 'slack'"
            v-model="selfBuiltForm.app_secret"
            type="password"
            :placeholder="isZh ? 'App Secret / Bot Secret / App Token' : 'Secret / App Token'"
          />
          <UiInput
            v-if="item.platform === 'telegram' || item.platform === 'discord' || item.platform === 'slack'"
            v-model="selfBuiltForm.bot_token"
            type="password"
            :placeholder="isZh ? 'Bot Token' : 'Bot Token'"
          />
          <UiInput
            v-if="item.platform === 'dingtalk' || item.platform === 'wecom'"
            v-model="selfBuiltForm.webhook_url"
            :placeholder="isZh ? '可选群机器人 Webhook URL' : 'Optional Webhook URL'"
          />
          <UiButton size="sm" @click="saveSelfBuilt(item.platform)">
            {{ isZh ? '保存并启用长连接' : 'Save & Connect' }}
          </UiButton>
        </div>
      </article>
    </div>

    <div v-if="pendingInstall" class="settings-card">
      <strong>{{ isZh ? '完成授权绑定' : 'Complete Authorization' }}</strong>
      <p v-if="pendingInstall.bot_command" class="settings-muted">
        {{ isZh ? '在聊天中发送指令：' : 'Send command in chat: ' }}
        <code>{{ pendingInstall.bot_command }}</code>
      </p>
      <a
        v-if="pendingInstall.authorize_url"
        :href="pendingInstall.authorize_url"
        target="_blank"
        rel="noopener noreferrer"
        class="settings-admin-link"
      >
        <ExternalLink :size="14" />
        <span>{{ pendingInstall.authorize_url }}</span>
      </a>
    </div>

    <div v-if="installations.length > 0" class="settings-card">
      <h3>{{ isZh ? '已安装应用' : 'Installed Apps' }}</h3>
      <div v-for="inst in installations" :key="inst.id" class="settings-row">
        <span>{{ inst.platform }} ({{ inst.external_tenant_id || inst.id }})</span>
        <UiButton variant="ghost" size="icon" @click="removeInstallation(inst.id)">
          <Trash2 :size="14" />
        </UiButton>
      </div>
    </div>

    <div class="settings-card">
      <h3>{{ isZh ? '频道推送事件订阅' : 'Channel Push Subscriptions' }}</h3>
      <div class="settings-inline-form">
        <UiInput
          v-model="subForm.installation_id"
          :placeholder="isZh ? '应用安装 ID' : 'Installation ID'"
        />
        <UiInput
          v-model="subForm.conversation_id"
          :placeholder="isZh ? 'Denv 会话 ID' : 'Denv Conversation ID'"
        />
        <UiInput
          v-model="subForm.external_channel_id"
          :placeholder="isZh ? '目标外部群 ID' : 'Target External Channel ID'"
        />
        <div class="settings-event-pills">
          <UiButton
            v-for="ev in eventOptions"
            :key="ev.key"
            size="xs"
            :variant="subForm.events.includes(ev.key) ? 'default' : 'outline'"
            @click="toggleEvent(ev.key)"
          >
            {{ isZh ? ev.zh : ev.en }}
          </UiButton>
        </div>
        <label class="settings-toggle-row">
          <UiSwitch v-model="subForm.allow_companion_mention" />
          <span>{{ isZh ? '允许已绑定成员 @伙伴 调度本地 Office' : 'Allow linked members to @companion' }}</span>
        </label>
        <label class="settings-toggle-row">
          <UiSwitch v-model="subForm.deep_link_enabled" />
          <span>{{ isZh ? '卡片附带在 Denv 中查看深链' : 'Attach Denv deep links on cards' }}</span>
        </label>
        <UiButton size="sm" @click="saveSubscription">
          {{ isZh ? '保存订阅规则' : 'Save Subscription' }}
        </UiButton>
      </div>
      <div v-if="subscriptions.length > 0" class="settings-muted">
        {{ isZh ? `已保存 ${subscriptions.length} 条订阅规则` : `${subscriptions.length} subscriptions active` }}
      </div>
    </div>
  </section>
</template>

<style scoped>
.settings-notice {
  font-size: 12px;
  line-height: 1.5;
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: rgba(127, 127, 127, 0.08);
  margin-bottom: 12px;
}
.settings-card-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
  gap: 12px;
  margin-bottom: 16px;
}
.settings-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.settings-card-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 8px;
}
.settings-inline-form {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 10px;
}
.settings-event-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.settings-toggle-row {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
}
.settings-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 6px 0;
}
</style>
