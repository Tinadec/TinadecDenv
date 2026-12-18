<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Cpu,
  Mic,
  Play,
  Plus,
  Radio,
  RefreshCw,
  Save,
  Server,
  Sparkles,
  Trash2,
  Video,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiInput,
  UiSelectField,
  UiSwitch,
  UiTextarea,
} from '@denv/tinadec-ui/ui'
import {
  formatApiError,
  type AdminDerpServerConfig,
  type AdminRtcConfig,
  type AdminRtcTestResponse,
  type RtcProviderKind,
  type RtcTestTarget,
  type SyncedCompanionDto,
} from '@/lib/api'
import { settlePanelLoads } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const saving = ref(false)
const testing = ref(false)
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)
const testResult = ref<AdminRtcTestResponse | null>(null)
const testTarget = ref<RtcTestTarget>('all')
const updatedAt = ref<number | undefined>(undefined)

// RTC Provider
const provider = ref<RtcProviderKind>('builtin_pion')

// LiveKit
const livekitUrl = ref('')
const livekitApiKey = ref('')
const livekitApiSecret = ref('')
const hasLivekitApiSecret = ref(false)
const livekitApiSecretMasked = ref('')
const livekitTokenTtl = ref('7200')

// External SFU
const externalSfuUrl = ref('')
const externalSfuApiKey = ref('')
const externalSfuSigningSecret = ref('')
const hasExternalSfuSigningSecret = ref(false)
const externalSfuSigningSecretMasked = ref('')
const externalSfuTokenTtl = ref('7200')

// STUN / TURN / NAT / DERP Relay
const stunServersText = ref('stun:stun.l.google.com:19302')
const turnUrlsText = ref('')
const turnSharedSecret = ref('')
const hasTurnSharedSecret = ref(false)
const turnSharedSecretMasked = ref('')
const turnCredentialTtl = ref('3600')
const nat1to1IpsText = ref('')
const derpServers = ref<AdminDerpServerConfig[]>([])

// AI Meeting Notes (LLM + Office Bridge + STT)
const aiNotesEnabled = ref(true)
const llmBaseUrl = ref('')
const llmApiKey = ref('')
const hasLlmApiKey = ref(false)
const llmApiKeyMasked = ref('')
const llmModel = ref('gpt-4o-mini')
const llmTimeoutSeconds = ref('45')
const officeBridgeEnabled = ref(true)
const officeCompanionId = ref('')
const sttBaseUrl = ref('')
const sttApiKey = ref('')
const hasSttApiKey = ref(false)
const sttApiKeyMasked = ref('')
const sttModel = ref('whisper-1')
const sttTimeoutSeconds = ref('45')
const sttMaxAudioMb = ref('25')

const syncedCompanions = ref<SyncedCompanionDto[]>([])

const PROVIDER_OPTIONS: ReadonlyArray<{
  value: RtcProviderKind
  title: string
  subtitle: string
  badge: string
}> = [
  {
    value: 'builtin_pion',
    title: '内置 Pion SFU / P2P',
    subtitle: '单二进制零配置开箱即用，支持 1v1 P2P Mesh 与轻量群聊 SFU，支持动态热加载 STUN/TURN/DERP。',
    badge: '默认轻量',
  },
  {
    value: 'livekit',
    title: 'LiveKit 企业集群',
    subtitle: '纯标准库签发标准 LiveKit HS256 AccessToken JWT，支持大规模多人音视频与高并发房间。',
    badge: '重型可插拔',
  },
  {
    value: 'external_sfu',
    title: '自定义外部 SFU',
    subtitle: '接入自研或第三方外部 SFU 媒体服务器，下发自定义签名房间访问令牌。',
    badge: '自定义扩展',
  },
]

const testTargetOptions = [
  { value: 'all', label: '全部模块探针 (all)' },
  { value: 'provider', label: '当前 RTC 引擎 (provider)' },
  { value: 'livekit', label: 'LiveKit 连通性 (livekit)' },
  { value: 'external_sfu', label: '外部 SFU (external_sfu)' },
  { value: 'turn', label: 'STUN / TURN 中继 (turn)' },
  { value: 'llm', label: 'AI 纪要 LLM (llm)' },
  { value: 'stt', label: '语音转写 STT (stt)' },
] as const

const companionSelectOptions = computed(() => [
  { value: '', label: '自动选择在线 Office 伙伴（默认）' },
  ...syncedCompanions.value.map((c) => ({
    value: c.companion_id,
    label: `${c.name}${c.online ? ' (在线)' : ' (离线)'}`,
  })),
])

const activeNotesTierLabel = computed(() => {
  if (!aiNotesEnabled.value) return '已关闭'
  if (llmBaseUrl.value.trim()) return '优先级 1：外接 OpenAI 兼容 LLM'
  if (officeBridgeEnabled.value) return '优先级 2：TinadecOffice 伙伴桥接（离线自动降级保底）'
  return '优先级 3：零 Key 内置结构化提炼器'
})

function splitLines(raw: string): string[] {
  return raw
    .split(/[\r\n,]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

function addDerpServer(): void {
  const nextId =
    derpServers.value.length > 0
      ? Math.max(...derpServers.value.map((d) => Number(d.region_id) || 900)) + 1
      : 900
  derpServers.value = [
    ...derpServers.value,
    {
      region_id: nextId,
      region_code: `derp-${nextId}`,
      region_name: 'SelfHost DERP',
      host_name: '',
      port: 443,
      stun_port: 3478,
      url: '',
    },
  ]
}

function removeDerpServer(idx: number): void {
  derpServers.value = derpServers.value.filter((_, i) => i !== idx)
}

function hydrateFromConfig(cfg: AdminRtcConfig): void {
  provider.value = cfg.provider || 'builtin_pion'
  updatedAt.value = cfg.updated_at

  livekitUrl.value = cfg.livekit_url ?? ''
  livekitApiKey.value = cfg.livekit_api_key ?? ''
  livekitApiSecret.value = ''
  hasLivekitApiSecret.value = Boolean(cfg.has_livekit_api_secret)
  livekitApiSecretMasked.value = cfg.livekit_api_secret_masked ?? ''
  livekitTokenTtl.value = String(cfg.livekit_token_ttl_seconds ?? 7200)

  externalSfuUrl.value = cfg.external_sfu_url ?? ''
  externalSfuApiKey.value = cfg.external_sfu_api_key ?? ''
  externalSfuSigningSecret.value = ''
  hasExternalSfuSigningSecret.value = Boolean(cfg.has_external_sfu_signing_secret)
  externalSfuSigningSecretMasked.value = cfg.external_sfu_signing_secret_masked ?? ''
  externalSfuTokenTtl.value = String(cfg.external_sfu_token_ttl_seconds ?? 7200)

  stunServersText.value = (cfg.stun_servers ?? []).join('\n')
  turnUrlsText.value = (cfg.turn_urls ?? []).join('\n')
  turnSharedSecret.value = ''
  hasTurnSharedSecret.value = Boolean(cfg.has_turn_shared_secret)
  turnSharedSecretMasked.value = cfg.turn_shared_secret_masked ?? ''
  turnCredentialTtl.value = String(cfg.turn_credential_ttl_seconds ?? 3600)
  nat1to1IpsText.value = (cfg.nat_1to1_ips ?? []).join(', ')
  derpServers.value = (cfg.derp_servers ?? []).map((d) => ({ ...d }))

  const ai = cfg.ai_notes
  aiNotesEnabled.value = ai?.enabled ?? true
  llmBaseUrl.value = ai?.llm_base_url ?? ''
  llmApiKey.value = ''
  hasLlmApiKey.value = Boolean(ai?.has_llm_api_key)
  llmApiKeyMasked.value = ai?.llm_api_key_masked ?? ''
  llmModel.value = ai?.llm_model || 'gpt-4o-mini'
  llmTimeoutSeconds.value = String(ai?.llm_timeout_seconds ?? 45)
  officeBridgeEnabled.value = ai?.office_bridge_enabled ?? true
  officeCompanionId.value = ai?.office_companion_id ?? ''
  sttBaseUrl.value = ai?.stt_base_url ?? ''
  sttApiKey.value = ''
  hasSttApiKey.value = Boolean(ai?.has_stt_api_key)
  sttApiKeyMasked.value = ai?.stt_api_key_masked ?? ''
  sttModel.value = ai?.stt_model || 'whisper-1'
  sttTimeoutSeconds.value = String(ai?.stt_timeout_seconds ?? 45)
  sttMaxAudioMb.value = String(ai?.stt_max_audio_mb ?? 25)
}

function buildPayload(): AdminRtcConfig | null {
  if (provider.value === 'livekit') {
    if (!livekitUrl.value.trim() || !livekitApiKey.value.trim()) {
      feedbackError.value = '启用 LiveKit 模式时，必须填写 LiveKit URL 与 API Key。'
      return null
    }
    if (!livekitApiSecret.value.trim() && !hasLivekitApiSecret.value) {
      feedbackError.value = '首次启用 LiveKit 时必须填写 API Secret（后续留空则保留原密钥）。'
      return null
    }
  } else if (provider.value === 'external_sfu') {
    if (!externalSfuUrl.value.trim()) {
      feedbackError.value = '启用外部 SFU 模式时，必须填写外部 SFU 端点 URL。'
      return null
    }
  }

  const posInt = (raw: string, fallback: number): number => {
    const n = Number.parseInt(raw, 10)
    return Number.isFinite(n) && n > 0 ? n : fallback
  }

  return {
    provider: provider.value,
    stun_servers: splitLines(stunServersText.value),
    turn_urls: splitLines(turnUrlsText.value),
    turn_shared_secret: turnSharedSecret.value.trim(),
    turn_credential_ttl_seconds: posInt(turnCredentialTtl.value, 3600),
    nat_1to1_ips: splitLines(nat1to1IpsText.value),
    derp_servers: derpServers.value
      .filter((d) => d.host_name.trim() || d.url.trim())
      .map((d) => ({
        region_id: Number(d.region_id) || 900,
        region_code: d.region_code.trim() || 'custom',
        region_name: d.region_name.trim() || 'SelfHost DERP',
        host_name: d.host_name.trim(),
        port: Number(d.port) || 443,
        stun_port: Number(d.stun_port) || 3478,
        url: d.url.trim(),
      })),
    livekit_url: livekitUrl.value.trim(),
    livekit_api_key: livekitApiKey.value.trim(),
    livekit_api_secret: livekitApiSecret.value.trim(),
    livekit_token_ttl_seconds: posInt(livekitTokenTtl.value, 7200),
    external_sfu_url: externalSfuUrl.value.trim(),
    external_sfu_api_key: externalSfuApiKey.value.trim(),
    external_sfu_signing_secret: externalSfuSigningSecret.value.trim(),
    external_sfu_token_ttl_seconds: posInt(externalSfuTokenTtl.value, 7200),
    ai_notes: {
      enabled: aiNotesEnabled.value,
      llm_base_url: llmBaseUrl.value.trim(),
      llm_api_key: llmApiKey.value.trim(),
      llm_model: llmModel.value.trim() || 'gpt-4o-mini',
      llm_timeout_seconds: posInt(llmTimeoutSeconds.value, 45),
      office_bridge_enabled: officeBridgeEnabled.value,
      office_companion_id: officeCompanionId.value.trim(),
      stt_base_url: sttBaseUrl.value.trim(),
      stt_api_key: sttApiKey.value.trim(),
      stt_model: sttModel.value.trim() || 'whisper-1',
      stt_timeout_seconds: posInt(sttTimeoutSeconds.value, 45),
      stt_max_audio_mb: posInt(sttMaxAudioMb.value, 25),
    },
  }
}

async function loadAll(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  try {
    const outcome = await settlePanelLoads([
      {
        label: 'RTC 与 AI 纪要配置',
        run: () => store.api.getRtcConfig(),
        onSuccess: (cfg) => {
          hydrateFromConfig(cfg)
        },
      },
      {
        label: '已同步 Office 伙伴列表',
        run: () => store.api.listSyncedCompanions({ include_offline: true }),
        onSuccess: (res) => {
          syncedCompanions.value = res.items ?? []
        },
      },
    ])
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
  } finally {
    loading.value = false
  }
}

async function handleSave(): Promise<void> {
  feedbackError.value = null
  feedbackOk.value = null
  testResult.value = null
  const payload = buildPayload()
  if (!payload) return

  saving.value = true
  try {
    const saved = await store.api.putRtcConfig(payload)
    hydrateFromConfig(saved)
    feedbackOk.value = `RTC (${saved.provider})、中继与 AI 会议纪要配置已加密保存并实时热生效。`
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    saving.value = false
  }
}

async function handleTest(): Promise<void> {
  feedbackError.value = null
  feedbackOk.value = null
  testResult.value = null
  const payload = buildPayload()
  if (!payload) return

  testing.value = true
  try {
    const res = await store.api.testRtcConfig({
      target: testTarget.value,
      config: payload,
    })
    testResult.value = res
    if (res.ok) {
      feedbackOk.value = `连通性与安全校验通过（共 ${res.checks.length} 项探针全部成功）。`
    } else {
      const failed = res.checks.filter((c) => !c.ok)
      feedbackError.value = `存在 ${failed.length} 项探针失败：${failed.map((c) => `${c.target}: ${c.error || c.message}`).join('；')}`
    }
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    testing.value = false
  }
}

function formatTime(ms?: number): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

onMounted(() => {
  void loadAll()
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-rtc">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="rtc-error-banner">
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
        <UiAlert data-testid="rtc-ok-banner">
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Card 1: RTC Provider Selection & Credentials -->
    <section class="settings-group-card" data-testid="rtc-provider-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Video :size="15" />
            <span>音视频通话引擎 (RTC Provider)</span>
          </h2>
          <p class="settings-group-desc">
            默认采用内置轻量 Pion SFU / 1v1 P2P，可随时无缝切换至企业 LiveKit 集群或自定义外部 SFU，支持实时热加载。
          </p>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <UiBadge variant="secondary">{{ provider }}</UiBadge>
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
            <RefreshCw :size="13" />
            <span>刷新</span>
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-3">
          <button
            v-for="opt in PROVIDER_OPTIONS"
            :key="opt.value"
            type="button"
            class="policy-option-card"
            :class="{ 'is-selected': provider === opt.value }"
            :disabled="saving || testing"
            :data-testid="`rtc-provider-option-${opt.value}`"
            @click="provider = opt.value"
          >
            <div class="flex items-center justify-between gap-2 w-full">
              <span class="policy-option-title">
                <Check v-if="provider === opt.value" :size="14" />
                <Cpu v-else-if="opt.value === 'builtin_pion'" :size="14" class="opacity-65" />
                <Server v-else :size="14" class="opacity-65" />
                <span>{{ opt.title }}</span>
              </span>
              <UiBadge variant="outline">{{ opt.badge }}</UiBadge>
            </div>
            <span class="text-xs text-[var(--text-secondary)] leading-relaxed">
              {{ opt.subtitle }}
            </span>
          </button>
        </div>

        <Transition name="console-panel" mode="out-in">
          <div
            v-if="provider === 'livekit'"
            key="livekit"
            class="flex flex-col gap-4 pt-2 border-t border-[var(--border-muted)]"
            data-testid="rtc-form-livekit"
          >
            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">LiveKit Server URL *</span>
                <UiInput
                  v-model="livekitUrl"
                  placeholder="wss://livekit.company.com"
                  :disabled="saving || testing"
                  data-testid="rtc-livekit-url"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">Token 有效期 (秒)</span>
                <UiInput
                  v-model="livekitTokenTtl"
                  type="number"
                  placeholder="7200"
                  :disabled="saving || testing"
                />
              </div>
            </div>
            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">LiveKit API Key *</span>
                <UiInput
                  v-model="livekitApiKey"
                  placeholder="APIxxxxxxxx"
                  :disabled="saving || testing"
                  data-testid="rtc-livekit-api-key"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">
                  <span>LiveKit API Secret *</span>
                  <UiBadge v-if="hasLivekitApiSecret" variant="outline">
                    {{ livekitApiSecretMasked ? `已保存 (${livekitApiSecretMasked})` : '已保存' }}
                  </UiBadge>
                </span>
                <UiInput
                  v-model="livekitApiSecret"
                  type="password"
                  :placeholder="hasLivekitApiSecret ? '留空以沿用已保存 Secret' : '输入 LiveKit API Secret'"
                  :disabled="saving || testing"
                  data-testid="rtc-livekit-api-secret"
                />
              </div>
            </div>
          </div>

          <div
            v-else-if="provider === 'external_sfu'"
            key="external_sfu"
            class="flex flex-col gap-4 pt-2 border-t border-[var(--border-muted)]"
            data-testid="rtc-form-external-sfu"
          >
            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">外部 SFU 端点 URL *</span>
                <UiInput
                  v-model="externalSfuUrl"
                  placeholder="wss://sfu.company.com/rooms"
                  :disabled="saving || testing"
                  data-testid="rtc-external-sfu-url"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">Token 有效期 (秒)</span>
                <UiInput
                  v-model="externalSfuTokenTtl"
                  type="number"
                  placeholder="7200"
                  :disabled="saving || testing"
                />
              </div>
            </div>
            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">API Key / Issuer ID</span>
                <UiInput
                  v-model="externalSfuApiKey"
                  placeholder="可选"
                  :disabled="saving || testing"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">
                  <span>签名密钥 (Signing Secret)</span>
                  <UiBadge v-if="hasExternalSfuSigningSecret" variant="outline">
                    {{ externalSfuSigningSecretMasked ? `已保存 (${externalSfuSigningSecretMasked})` : '已保存' }}
                  </UiBadge>
                </span>
                <UiInput
                  v-model="externalSfuSigningSecret"
                  type="password"
                  :placeholder="hasExternalSfuSigningSecret ? '留空以沿用已保存签名密钥' : '用于 HS256 房间令牌签发'"
                  :disabled="saving || testing"
                />
              </div>
            </div>
          </div>

          <div
            v-else
            key="builtin_pion"
            class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] px-3.5 py-2.5 text-xs text-[var(--text-secondary)]"
          >
            当前已启用内置轻量 Pion SFU + 1v1 P2P Mesh，无需额外外部媒体服务；如需公网 NAT 穿透请在下方配置 STUN / coturn / DERP。
          </div>
        </Transition>
      </div>
    </section>

    <!-- Card 2: STUN / coturn TURN / NAT / DERP Relay -->
    <section class="settings-group-card" data-testid="rtc-relay-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Radio :size="15" />
            <span>STUN / coturn TURN / DERP 穿透中继</span>
          </h2>
          <p class="settings-group-desc">
            同时服务于音视频通话与 P2P 大文件直传（<code>/api/v1/rtc/turn-credentials</code> 实时热生效）。
          </p>
        </div>
        <UiBadge variant="outline">ICE / P2P Relay</UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-2">
          <div class="field-stack">
            <span class="field-label">STUN 服务器列表（每行一个）</span>
            <UiTextarea
              v-model="stunServersText"
              :rows="3"
              placeholder="stun:stun.l.google.com:19302"
              :disabled="saving || testing"
              data-testid="rtc-stun-servers"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">coturn / TURN 服务器列表（每行一个）</span>
            <UiTextarea
              v-model="turnUrlsText"
              :rows="3"
              placeholder="turn:turn.company.com:3478?transport=udp&#10;turns:turn.company.com:5349?transport=tcp"
              :disabled="saving || testing"
              data-testid="rtc-turn-urls"
            />
          </div>
        </div>

        <div class="field-grid-3">
          <div class="field-stack">
            <span class="field-label">
              <span>TURN 静态共享密钥 (coturn static-auth-secret)</span>
              <UiBadge v-if="hasTurnSharedSecret" variant="outline">
                {{ turnSharedSecretMasked || '已保存' }}
              </UiBadge>
            </span>
            <UiInput
              v-model="turnSharedSecret"
              type="password"
              :placeholder="hasTurnSharedSecret ? '留空以沿用已保存共享密钥' : '用于签发临时 HMAC TURN 凭据'"
              :disabled="saving || testing"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">TURN 临时凭据 TTL (秒)</span>
            <UiInput
              v-model="turnCredentialTtl"
              type="number"
              placeholder="3600"
              :disabled="saving || testing"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">NAT 1:1 公网 IP（逗号分隔，可选）</span>
            <UiInput
              v-model="nat1to1IpsText"
              placeholder="例如：203.0.113.10"
              :disabled="saving || testing"
            />
          </div>
        </div>

        <!-- DERP Custom Relay Nodes -->
        <div class="field-stack pt-2 border-t border-[var(--border-muted)]">
          <div class="flex items-center justify-between gap-2">
            <span class="field-label">自建 DERP 中继节点 (可选)</span>
            <UiButton
              variant="outline"
              size="xs"
              :disabled="saving || testing"
              @click="addDerpServer"
            >
              <Plus :size="12" />
              <span>添加 DERP 节点</span>
            </UiButton>
          </div>
          <div v-if="derpServers.length === 0" class="field-hint">
            可选：配置私有 Tailscale DERP 兼容中继节点以优化跨网段 P2P 连接。
          </div>
          <div v-else class="flex flex-col gap-2">
            <div
              v-for="(node, idx) in derpServers"
              :key="idx"
              class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] p-3 flex flex-col gap-2"
            >
              <div class="flex items-center justify-between gap-2">
                <span class="text-xs font-semibold">DERP 节点 #{{ idx + 1 }}</span>
                <UiButton
                  variant="ghost"
                  size="xs"
                  :disabled="saving || testing"
                  @click="removeDerpServer(idx)"
                >
                  <Trash2 :size="12" />
                  <span>移除</span>
                </UiButton>
              </div>
              <div class="field-grid-3">
                <UiInput v-model="node.region_name" placeholder="节点名称（如华东中继）" :disabled="saving || testing" />
                <UiInput v-model="node.host_name" placeholder="主机域名（derp.company.com）" :disabled="saving || testing" />
                <UiInput v-model="node.url" placeholder="HTTPS URL（https://derp.company.com）" :disabled="saving || testing" />
              </div>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Card 3: AI Meeting Notes LLM & STT Engine -->
    <section class="settings-group-card" data-testid="rtc-ai-notes-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Sparkles :size="15" />
            <span>AI 会议纪要与语音转写引擎 (LLM &amp; STT)</span>
          </h2>
          <p class="settings-group-desc">
            三级自动降级管线：外接 OpenAI 兼容 LLM → TinadecOffice 伙伴桥接 → 零 Key 内置结构化提炼器（永不白屏）。
          </p>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <UiBadge variant="secondary">{{ activeNotesTierLabel }}</UiBadge>
          <UiSwitch
            v-model="aiNotesEnabled"
            :disabled="saving || testing"
            aria-label="启用 AI 会议纪要"
            data-testid="rtc-ai-notes-switch"
          />
        </div>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-3">
          <div class="field-stack">
            <span class="field-label">外接 LLM Base URL（OpenAI 兼容，可选）</span>
            <UiInput
              v-model="llmBaseUrl"
              placeholder="https://api.openai.com/v1 或私有 vLLM/Ollama"
              :disabled="saving || testing || !aiNotesEnabled"
              data-testid="rtc-llm-base-url"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">LLM 模型名称</span>
            <UiInput
              v-model="llmModel"
              placeholder="gpt-4o-mini / qwen2.5-72b"
              :disabled="saving || testing || !aiNotesEnabled"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">
              <span>LLM API Key</span>
              <UiBadge v-if="hasLlmApiKey" variant="outline">
                {{ llmApiKeyMasked || '已保存' }}
              </UiBadge>
            </span>
            <UiInput
              v-model="llmApiKey"
              type="password"
              :placeholder="hasLlmApiKey ? '留空以沿用已保存 LLM Key' : '可选（留空时自动降级）'"
              :disabled="saving || testing || !aiNotesEnabled"
            />
          </div>
        </div>

        <div class="settings-row">
          <div>
            <div class="field-label">启用 TinadecOffice 伙伴桥接生成纪要</div>
            <div class="field-hint">
              未配置外接 LLM 时，优先委托在线已绑定的本地 Office AI 伙伴提炼结构化纪要。
            </div>
          </div>
          <UiSwitch
            v-model="officeBridgeEnabled"
            :disabled="saving || testing || !aiNotesEnabled"
            aria-label="启用 Office 伙伴桥接纪要"
          />
        </div>

        <div v-if="officeBridgeEnabled" class="field-grid-2">
          <div class="field-stack">
            <span class="field-label">指定纪要伙伴（可选）</span>
            <UiSelectField
              v-model="officeCompanionId"
              :options="companionSelectOptions"
              aria-label="指定纪要 Office 伙伴"
              :disabled="saving || testing || !aiNotesEnabled"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">LLM 超时时间 (秒)</span>
            <UiInput
              v-model="llmTimeoutSeconds"
              type="number"
              placeholder="45"
              :disabled="saving || testing || !aiNotesEnabled"
            />
          </div>
        </div>

        <!-- STT Whisper-compatible section -->
        <div class="pt-3 border-t border-[var(--border-muted)] flex flex-col gap-4">
          <div class="field-label">
            <Mic :size="13" />
            <span>服务端语音转写 (Whisper 兼容 STT，可选)</span>
          </div>
          <div class="field-grid-3">
            <div class="field-stack">
              <span class="field-label">STT Base URL</span>
              <UiInput
                v-model="sttBaseUrl"
                placeholder="https://api.openai.com/v1 或私有 Whisper API"
                :disabled="saving || testing || !aiNotesEnabled"
                data-testid="rtc-stt-base-url"
              />
            </div>
            <div class="field-stack">
              <span class="field-label">STT 模型名称</span>
              <UiInput
                v-model="sttModel"
                placeholder="whisper-1"
                :disabled="saving || testing || !aiNotesEnabled"
              />
            </div>
            <div class="field-stack">
              <span class="field-label">
                <span>STT API Key</span>
                <UiBadge v-if="hasSttApiKey" variant="outline">
                  {{ sttApiKeyMasked || '已保存' }}
                </UiBadge>
              </span>
              <UiInput
                v-model="sttApiKey"
                type="password"
                :placeholder="hasSttApiKey ? '留空以沿用已保存 STT Key' : '可选'"
                :disabled="saving || testing || !aiNotesEnabled"
              />
            </div>
          </div>
          <div class="field-grid-2">
            <div class="field-stack">
              <span class="field-label">STT 超时时间 (秒)</span>
              <UiInput
                v-model="sttTimeoutSeconds"
                type="number"
                placeholder="45"
                :disabled="saving || testing || !aiNotesEnabled"
              />
            </div>
            <div class="field-stack">
              <span class="field-label">单段音频上限 (MB)</span>
              <UiInput
                v-model="sttMaxAudioMb"
                type="number"
                placeholder="25"
                :disabled="saving || testing || !aiNotesEnabled"
              />
            </div>
          </div>
        </div>

        <!-- Test Check Results Table -->
        <div v-if="testResult && testResult.checks.length > 0" class="pt-3 border-t border-[var(--border-muted)]">
          <div class="text-xs font-semibold text-[var(--text-primary)] mb-2">
            连通性与 SSRF 安全探针结果
          </div>
          <div class="console-table-wrap" data-testid="rtc-test-results">
            <table class="console-table">
              <thead>
                <tr>
                  <th>检测目标</th>
                  <th>状态</th>
                  <th>延迟</th>
                  <th>诊断说明</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="chk in testResult.checks" :key="chk.target">
                  <td class="mono-code text-xs font-semibold">{{ chk.target }}</td>
                  <td>
                    <span
                      class="status-pill"
                      :class="chk.ok ? 'status-pill--ok' : 'status-pill--danger'"
                    >
                      <span>{{ chk.ok ? '通过' : '失败' }}</span>
                    </span>
                  </td>
                  <td class="mono-code text-xs text-[var(--text-muted)]">{{ chk.latency_ms }}ms</td>
                  <td class="text-xs text-[var(--text-secondary)]">
                    {{ chk.error || chk.message }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <div class="settings-group-footer">
        <div class="flex flex-wrap items-center gap-2 text-xs text-[var(--text-muted)]">
          <span>最近更新：{{ formatTime(updatedAt) }}</span>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <div class="w-48">
            <UiSelectField
              v-model="testTarget"
              :options="testTargetOptions"
              aria-label="选择连通性测试目标"
              :disabled="saving || testing"
            />
          </div>
          <UiButton
            variant="outline"
            size="sm"
            :disabled="saving || testing"
            data-testid="rtc-test-btn"
            @click="handleTest"
          >
            <Play :size="13" />
            <span>{{ testing ? '测试中...' : '测试连通性' }}</span>
          </UiButton>
          <UiButton
            size="sm"
            :disabled="saving || testing"
            data-testid="rtc-save-btn"
            @click="handleSave"
          >
            <Save :size="13" />
            <span>{{ saving ? '保存中...' : '保存 RTC 与纪要配置' }}</span>
          </UiButton>
        </div>
      </div>
    </section>
  </div>
</template>
