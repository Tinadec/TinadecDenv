<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  AlertTriangle,
  ArrowLeftRight,
  Check,
  CheckCircle2,
  Cloud,
  Globe,
  HardDrive,
  Play,
  Plus,
  RefreshCw,
  Save,
  ShieldCheck,
  Trash2,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiInput,
  UiSelectField,
  UiSwitch,
} from '@denv/tinadec-ui/ui'
import {
  formatApiError,
  type AdminStorageConfig,
  type AdminStorageTestResponse,
  type CustomHttpMethod,
  type S3ReadMode,
  type StorageBackendKind,
  type StorageTransferMode,
} from '@/lib/api'
import StorageStatsBar from './StorageStatsBar.vue'
import { useAdminSessionStore } from '@/stores/adminSession'

interface ExtraFieldRow {
  key: string
  value: string
}

const store = useAdminSessionStore()

const loading = ref(false)
const loaded = ref(false)
const saving = ref(false)
const testing = ref(false)
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)
const testResult = ref<AdminStorageTestResponse | null>(null)
const updatedAt = ref<number | undefined>(undefined)

// Selected backend
const backend = ref<StorageBackendKind>('local')

// Server-driven file transfer policy
const transferMode = ref<StorageTransferMode>('server_only')
const directThresholdMb = ref('20')

// Local config
const localRootDir = ref('')
const localMaxUploadMb = ref('50')

// S3 config
const s3ProviderPreset = ref('custom')
const s3Endpoint = ref('')
const s3Region = ref('us-east-1')
const s3Bucket = ref('')
const s3AccessKey = ref('')
const s3HasAccessKey = ref(false)
const s3SecretKey = ref('')
const s3HasSecretKey = ref(false)
const s3SecretKeyMasked = ref('')
const s3ForcePathStyle = ref(true)
const s3KeyPrefix = ref('')
const s3PublicBaseUrl = ref('')
const s3ReadMode = ref<S3ReadMode>('proxy')
const s3PresignTtl = ref('900')

// Custom HTTP image host config
const httpUploadUrl = ref('')
const httpMethod = ref<CustomHttpMethod>('POST')
const httpFileField = ref('file')
const httpAuthHeaderName = ref('Authorization')
const httpAuthHeaderValue = ref('')
const httpHasAuthHeaderValue = ref(false)
const httpAuthHeaderMasked = ref('')
const httpResponseUrlPath = ref('data.url')
const httpTimeoutSeconds = ref('20')
const httpExtraFields = ref<ExtraFieldRow[]>([])

const BACKEND_OPTIONS: ReadonlyArray<{
  value: StorageBackendKind
  title: string
  subtitle: string
  badge: string
}> = [
  {
    value: 'local',
    title: '内置本地存储 (Local)',
    subtitle: '零配置开箱即用，落盘至服务端数据目录 blobs/，自带路径穿越与符号链接防护。',
    badge: '默认轻量',
  },
  {
    value: 's3',
    title: '标准 S3 兼容存储',
    subtitle: '支持 AWS S3、Cloudflare R2、阿里云 OSS、腾讯云 COS、MinIO、Garage（纯标准库 AWS SigV4）。',
    badge: '企业对象存储',
  },
  {
    value: 'custom_http',
    title: '自定义 HTTP 图床',
    subtitle: '支持 Lsky Pro、Chevereto 或自建 HTTP 上传端点，灵活提取 JSON 响应 URL。',
    badge: '第三方图床',
  },
]

const TRANSFER_MODE_OPTIONS: ReadonlyArray<{
  value: StorageTransferMode
  title: string
  subtitle: string
  badge: string
}> = [
  {
    value: 'server_only',
    title: '仅走服务端 / 对象存储',
    subtitle: '所有文件统一经由服务端或对象存储中转，兼容企业防火墙、留痕归档与离线接收。',
    badge: '默认最稳定',
  },
  {
    value: 'auto',
    title: '智能直连加速',
    subtitle: '大文件在 1v1 双方在线时自动直连加速，网络受限或失败时无感回退存储。',
    badge: '大文件加速',
  },
  {
    value: 'direct_prefer',
    title: '优先直连',
    subtitle: '1v1 双方在线时优先尝试直连传输，离线或穿透失败时无感回退存储。',
    badge: '低延迟直传',
  },
]

const s3PresetOptions = [
  { value: 'aws', label: 'AWS S3' },
  { value: 'r2', label: 'Cloudflare R2' },
  { value: 'aliyun_oss', label: '阿里云 OSS' },
  { value: 'tencent_cos', label: '腾讯云 COS' },
  { value: 'minio', label: 'MinIO' },
  { value: 'garage', label: 'Garage' },
  { value: 'custom', label: '自定义 S3 兼容' },
] as const

const s3ReadModeOptions = [
  { value: 'proxy', label: '服务端代理流式输出 (proxy · 推荐私有桶)' },
  { value: 'presigned', label: '短期预签名 URL 302 跳转 (presigned)' },
  { value: 'public', label: '公开 CDN / 域名 302 跳转 (public)' },
] as const

const httpMethodOptions = [
  { value: 'POST', label: 'POST (multipart/form-data)' },
  { value: 'PUT', label: 'PUT (二进制流上传)' },
] as const

const backendTitle = computed(
  () => BACKEND_OPTIONS.find((o) => o.value === backend.value)?.title ?? backend.value,
)

function applyS3PresetDefaults(preset: string): void {
  s3ProviderPreset.value = preset
  if (preset === 'minio' || preset === 'garage' || preset === 'r2') {
    s3ForcePathStyle.value = true
    if (preset === 'r2' && (!s3Region.value || s3Region.value === 'us-east-1')) {
      s3Region.value = 'auto'
    }
  } else if (preset === 'aws' || preset === 'aliyun_oss' || preset === 'tencent_cos') {
    s3ForcePathStyle.value = false
  }
}

function addExtraField(): void {
  httpExtraFields.value = [...httpExtraFields.value, { key: '', value: '' }]
}

function removeExtraField(idx: number): void {
  httpExtraFields.value = httpExtraFields.value.filter((_, i) => i !== idx)
}

function hydrateFromConfig(cfg: AdminStorageConfig): void {
  backend.value = cfg.backend || 'local'
  transferMode.value = cfg.transfer_mode || 'server_only'
  directThresholdMb.value = String(cfg.direct_threshold_mb ?? 20)
  updatedAt.value = cfg.updated_at

  localRootDir.value = cfg.local?.root_dir ?? ''
  localMaxUploadMb.value = String(cfg.local?.max_upload_mb ?? 50)

  s3ProviderPreset.value = cfg.s3?.provider_preset || 'custom'
  s3Endpoint.value = cfg.s3?.endpoint ?? ''
  s3Region.value = cfg.s3?.region || 'us-east-1'
  s3Bucket.value = cfg.s3?.bucket ?? ''
  s3AccessKey.value = cfg.s3?.access_key ?? ''
  s3HasAccessKey.value = Boolean(cfg.s3?.has_access_key)
  // Always keep secret input blank on hydrate; blank submission preserves saved secret
  s3SecretKey.value = ''
  s3HasSecretKey.value = Boolean(cfg.s3?.has_secret_key)
  s3SecretKeyMasked.value = cfg.s3?.secret_key_masked ?? ''
  s3ForcePathStyle.value = cfg.s3?.force_path_style ?? true
  s3KeyPrefix.value = cfg.s3?.key_prefix ?? ''
  s3PublicBaseUrl.value = cfg.s3?.public_base_url ?? ''
  s3ReadMode.value = cfg.s3?.read_mode || 'proxy'
  s3PresignTtl.value = String(cfg.s3?.presign_ttl_seconds ?? 900)

  httpUploadUrl.value = cfg.custom_http?.upload_url ?? ''
  httpMethod.value = cfg.custom_http?.method || 'POST'
  httpFileField.value = cfg.custom_http?.file_field || 'file'
  httpAuthHeaderName.value = cfg.custom_http?.auth_header_name || 'Authorization'
  httpAuthHeaderValue.value = ''
  httpHasAuthHeaderValue.value = Boolean(cfg.custom_http?.has_auth_header_value)
  httpAuthHeaderMasked.value = cfg.custom_http?.auth_header_value_masked ?? ''
  httpResponseUrlPath.value = cfg.custom_http?.response_url_path || 'data.url'
  httpTimeoutSeconds.value = String(cfg.custom_http?.timeout_seconds ?? 20)
  const extra = cfg.custom_http?.extra_fields ?? {}
  httpExtraFields.value = Object.entries(extra).map(([key, value]) => ({ key, value }))
}

function buildPayload(): AdminStorageConfig | null {
  const maxMb = Number.parseInt(localMaxUploadMb.value, 10)
  const presignTtl = Number.parseInt(s3PresignTtl.value, 10)
  const timeoutSec = Number.parseInt(httpTimeoutSeconds.value, 10)
  const thresholdMb = Number.parseInt(directThresholdMb.value, 10)

  if (!Number.isFinite(thresholdMb) || thresholdMb < 1 || thresholdMb > 2048) {
    feedbackError.value = '直连加速阈值必须在 1 至 2048 MB 之间。'
    return null
  }

  if (backend.value === 's3') {
    if (!s3Endpoint.value.trim() || !s3Bucket.value.trim()) {
      feedbackError.value = '启用 S3 兼容存储时，必须填写 Endpoint 与 Bucket 名称。'
      return null
    }
    if (!s3AccessKey.value.trim() && !s3HasAccessKey.value) {
      feedbackError.value = '请填写 S3 Access Key。'
      return null
    }
    if (!s3SecretKey.value.trim() && !s3HasSecretKey.value) {
      feedbackError.value = '首次配置 S3 时必须填写 Secret Key（后续留空则保留原密钥）。'
      return null
    }
    if (s3ReadMode.value === 'public' && !s3PublicBaseUrl.value.trim()) {
      feedbackError.value = '使用公开 302 跳转模式 (public) 时，必须填写公开访问域名 (Public Base URL)。'
      return null
    }
  } else if (backend.value === 'custom_http') {
    if (!httpUploadUrl.value.trim()) {
      feedbackError.value = '启用自定义 HTTP 图床时，必须填写上传端点 URL。'
      return null
    }
  }

  const extraFields: Record<string, string> = {}
  for (const row of httpExtraFields.value) {
    const k = row.key.trim()
    if (k) extraFields[k] = row.value
  }

  return {
    backend: backend.value,
    transfer_mode: transferMode.value,
    direct_threshold_mb: thresholdMb,
    local: {
      root_dir: localRootDir.value.trim(),
      max_upload_mb: Number.isFinite(maxMb) && maxMb > 0 ? maxMb : 50,
    },
    s3: {
      provider_preset: s3ProviderPreset.value,
      endpoint: s3Endpoint.value.trim(),
      region: s3Region.value.trim() || 'us-east-1',
      bucket: s3Bucket.value.trim(),
      access_key: s3AccessKey.value.trim(),
      secret_key: s3SecretKey.value.trim(),
      force_path_style: s3ForcePathStyle.value,
      key_prefix: s3KeyPrefix.value.trim(),
      public_base_url: s3PublicBaseUrl.value.trim(),
      read_mode: s3ReadMode.value,
      presign_ttl_seconds: Number.isFinite(presignTtl) && presignTtl > 0 ? presignTtl : 900,
    },
    custom_http: {
      upload_url: httpUploadUrl.value.trim(),
      method: httpMethod.value,
      file_field: httpFileField.value.trim() || 'file',
      auth_header_name: httpAuthHeaderName.value.trim(),
      auth_header_value: httpAuthHeaderValue.value.trim(),
      extra_fields: extraFields,
      response_url_path: httpResponseUrlPath.value.trim() || 'data.url',
      timeout_seconds: Number.isFinite(timeoutSec) && timeoutSec > 0 ? timeoutSec : 20,
    },
  }
}

async function loadConfig(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  try {
    const cfg = await store.api.getStorageConfig()
    hydrateFromConfig(cfg)
    loaded.value = true
  } catch (err) {
    feedbackError.value = `存储配置加载失败：${formatApiError(err)}`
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
    const saved = await store.api.putStorageConfig(payload)
    hydrateFromConfig(saved)
    loaded.value = true
    feedbackOk.value = `已热切换并保存存储配置（当前激活：${backendTitle.value}），历史附件与头像保持完整可读。`
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    saving.value = false
  }
}

async function handleTestConnection(): Promise<void> {
  feedbackError.value = null
  feedbackOk.value = null
  testResult.value = null
  const payload = buildPayload()
  if (!payload) return

  testing.value = true
  try {
    const res = await store.api.testStorageConfig(payload)
    testResult.value = res
    if (res.ok) {
      feedbackOk.value = `连接测试成功（${res.backend}${res.latency_ms !== undefined ? ` · ${res.latency_ms}ms` : ''}）：${res.message || '存储读写探针通过'}`
    } else {
      feedbackError.value = `连接测试失败：${res.error || res.message || '未知错误'}`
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
  void loadConfig()
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-storage">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="storage-error-banner">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <AlertTriangle :size="15" class="shrink-0" />
              <span>{{ feedbackError }}</span>
            </div>
            <UiButton variant="outline" size="xs" :disabled="loading" @click="loadConfig">
              <RefreshCw :size="12" />
              <span>重试</span>
            </UiButton>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert data-testid="storage-ok-banner">
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Card 1: Active Storage Driver Selector -->
    <section class="settings-group-card" data-testid="storage-driver-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <HardDrive :size="15" />
            <span>统一存储底座 (BlobStore)</span>
          </h2>
          <p class="settings-group-desc">
            支持在内置本地磁盘、标准 S3 兼容对象存储与自定义 HTTP 图床之间热切换；历史对象按原记录驱动读取，切换不裂图。
          </p>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <UiBadge variant="secondary">{{ backend }}</UiBadge>
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadConfig">
            <RefreshCw :size="13" />
            <span>刷新</span>
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-3">
          <button
            v-for="opt in BACKEND_OPTIONS"
            :key="opt.value"
            type="button"
            class="policy-option-card"
            :class="{ 'is-selected': backend === opt.value }"
            :disabled="saving || testing"
            :data-testid="`storage-backend-option-${opt.value}`"
            @click="backend = opt.value"
          >
            <div class="flex items-center justify-between gap-2 w-full">
              <span class="policy-option-title">
                <Check v-if="backend === opt.value" :size="14" />
                <HardDrive v-else-if="opt.value === 'local'" :size="14" class="opacity-65" />
                <Cloud v-else-if="opt.value === 's3'" :size="14" class="opacity-65" />
                <Globe v-else :size="14" class="opacity-65" />
                <span>{{ opt.title }}</span>
              </span>
              <UiBadge variant="outline">{{ opt.badge }}</UiBadge>
            </div>
            <span class="text-xs text-[var(--text-secondary)] leading-relaxed">
              {{ opt.subtitle }}
            </span>
          </button>
        </div>

        <div class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--text-secondary)]">
          <span class="console-chip">
            <ShieldCheck :size="14" />
            <span>所有密钥均在服务端加密存储并脱敏返回，更新配置时留空密钥字段将自动保留已保存凭据。</span>
          </span>
          <span v-if="updatedAt" class="text-[11px] text-[var(--text-muted)]">
            最近更新：{{ formatTime(updatedAt) }}
          </span>
        </div>
      </div>
    </section>

    <!-- Card 2: Driver-Specific Configuration -->
    <StorageStatsBar />
    <section class="settings-group-card" data-testid="storage-config-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">{{ backendTitle }} 参数配置</h2>
          <p class="settings-group-desc">
            修改后可先点击「测试连接」验证连通性与权限，再点击「保存存储配置」热生效。
          </p>
        </div>
        <span
          v-if="testResult"
          class="status-pill"
          :class="testResult.ok ? 'status-pill--ok' : 'status-pill--danger'"
          data-testid="storage-test-pill"
        >
          <span>
            {{ testResult.ok ? `探针通过${testResult.latency_ms !== undefined ? ` · ${testResult.latency_ms}ms` : ''}` : '探针失败' }}
          </span>
        </span>
      </div>

      <div class="settings-group-body">
        <Transition name="console-panel" mode="out-in">
          <!-- Local Driver -->
          <div v-if="backend === 'local'" key="local" class="flex flex-col gap-4" data-testid="storage-form-local">
            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">本地存储根目录 (root_dir)</span>
                <UiInput
                  v-model="localRootDir"
                  placeholder="留空则使用默认 <data-dir>/blobs"
                  :disabled="saving || testing"
                  data-testid="storage-local-root-dir"
                />
                <span class="field-hint">
                  单二进制零配置部署推荐留空，自动落盘至实例数据目录并启用路径防穿越保护。
                </span>
              </div>
              <div class="field-stack">
                <span class="field-label">单文件上传上限 (MB)</span>
                <UiInput
                  v-model="localMaxUploadMb"
                  type="number"
                  placeholder="50"
                  :disabled="saving || testing"
                  data-testid="storage-local-max-mb"
                />
                <span class="field-hint">
                  头像上传固定独立限制 2 MiB 且自动裁切剥离 EXIF，豁免附件配额。
                </span>
              </div>
            </div>
          </div>

          <!-- S3 Compatible Driver -->
          <div v-else-if="backend === 's3'" key="s3" class="flex flex-col gap-4" data-testid="storage-form-s3">
            <div class="field-grid-3">
              <div class="field-stack">
                <span class="field-label">云厂商预设</span>
                <UiSelectField
                  :model-value="s3ProviderPreset"
                  :options="s3PresetOptions"
                  aria-label="S3 云厂商预设"
                  :disabled="saving || testing"
                  @update:model-value="applyS3PresetDefaults"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">Region *</span>
                <UiInput
                  v-model="s3Region"
                  placeholder="us-east-1 / auto / cn-hangzhou"
                  :disabled="saving || testing"
                  data-testid="storage-s3-region"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">Bucket 名称 *</span>
                <UiInput
                  v-model="s3Bucket"
                  placeholder="denv-media-prod"
                  :disabled="saving || testing"
                  data-testid="storage-s3-bucket"
                />
              </div>
            </div>

            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">Endpoint URL *</span>
                <UiInput
                  v-model="s3Endpoint"
                  placeholder="https://<account>.r2.cloudflarestorage.com 或 https://oss-cn-hangzhou.aliyuncs.com"
                  :disabled="saving || testing"
                  data-testid="storage-s3-endpoint"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">对象 Key 前缀 (key_prefix)</span>
                <UiInput
                  v-model="s3KeyPrefix"
                  placeholder="例如：denv/（可选）"
                  :disabled="saving || testing"
                />
              </div>
            </div>

            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">
                  <span>Access Key ID *</span>
                  <UiBadge v-if="s3HasAccessKey" variant="outline">已保存</UiBadge>
                </span>
                <UiInput
                  v-model="s3AccessKey"
                  placeholder="AKIA..."
                  :disabled="saving || testing"
                  data-testid="storage-s3-access-key"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">
                  <span>Secret Access Key *</span>
                  <UiBadge v-if="s3HasSecretKey" variant="outline">
                    {{ s3SecretKeyMasked ? `已保存 (${s3SecretKeyMasked})` : '已保存' }}
                  </UiBadge>
                </span>
                <UiInput
                  v-model="s3SecretKey"
                  type="password"
                  :placeholder="s3HasSecretKey ? '留空以沿用已保存 Secret Key' : '输入 S3 Secret Key'"
                  :disabled="saving || testing"
                  data-testid="storage-s3-secret-key"
                />
              </div>
            </div>

            <div class="field-grid-3">
              <div class="field-stack">
                <span class="field-label">对象读取模式 (read_mode)</span>
                <UiSelectField
                  v-model="s3ReadMode"
                  :options="s3ReadModeOptions"
                  aria-label="S3 读取模式"
                  :disabled="saving || testing"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">预签名有效期 (秒)</span>
                <UiInput
                  v-model="s3PresignTtl"
                  type="number"
                  placeholder="900"
                  :disabled="saving || testing"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">公开 CDN 域名 (public_base_url)</span>
                <UiInput
                  v-model="s3PublicBaseUrl"
                  placeholder="https://cdn.company.com（public 模式必填）"
                  :disabled="saving || testing"
                />
              </div>
            </div>

            <div class="settings-row">
              <div>
                <div class="field-label">强制路径风格 (Force Path-Style)</div>
                <div class="field-hint">
                  MinIO、Garage 与大部分自建 S3 兼容服务需开启；AWS / 阿里云 OSS / 腾讯云 COS 推荐关闭。
                </div>
              </div>
              <UiSwitch
                v-model="s3ForcePathStyle"
                :disabled="saving || testing"
                aria-label="强制 S3 路径风格"
              />
            </div>
          </div>

          <!-- Custom HTTP Image Host Driver -->
          <div v-else key="custom_http" class="flex flex-col gap-4" data-testid="storage-form-custom-http">
            <div class="field-grid-3">
              <div class="field-stack">
                <span class="field-label">上传端点 URL *</span>
                <UiInput
                  v-model="httpUploadUrl"
                  placeholder="https://img.company.com/api/v1/upload"
                  :disabled="saving || testing"
                  data-testid="storage-http-upload-url"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">HTTP 方法</span>
                <UiSelectField
                  v-model="httpMethod"
                  :options="httpMethodOptions"
                  aria-label="自定义图床 HTTP 方法"
                  :disabled="saving || testing"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">文件表单字段名 (file_field)</span>
                <UiInput
                  v-model="httpFileField"
                  placeholder="file"
                  :disabled="saving || testing"
                />
              </div>
            </div>

            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">响应 URL JSON 路径 (response_url_path)</span>
                <UiInput
                  v-model="httpResponseUrlPath"
                  placeholder="例如：data.url / url / data.links.url"
                  :disabled="saving || testing"
                  data-testid="storage-http-response-path"
                />
                <span class="field-hint">
                  按点号路径从图床 JSON 响应中提取最终可访问 HTTPS 地址（兼容 Lsky / Chevereto）。
                </span>
              </div>
              <div class="field-stack">
                <span class="field-label">上传超时时间 (秒)</span>
                <UiInput
                  v-model="httpTimeoutSeconds"
                  type="number"
                  placeholder="20"
                  :disabled="saving || testing"
                />
              </div>
            </div>

            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">鉴权 Header 名称</span>
                <UiInput
                  v-model="httpAuthHeaderName"
                  placeholder="Authorization 或 X-API-Key"
                  :disabled="saving || testing"
                />
              </div>
              <div class="field-stack">
                <span class="field-label">
                  <span>鉴权 Header 值</span>
                  <UiBadge v-if="httpHasAuthHeaderValue" variant="outline">
                    {{ httpAuthHeaderMasked ? `已保存 (${httpAuthHeaderMasked})` : '已保存' }}
                  </UiBadge>
                </span>
                <UiInput
                  v-model="httpAuthHeaderValue"
                  type="password"
                  :placeholder="httpHasAuthHeaderValue ? '留空以沿用已保存鉴权值' : 'Bearer ...'"
                  :disabled="saving || testing"
                  data-testid="storage-http-auth-value"
                />
              </div>
            </div>

            <div class="field-stack pt-2 border-t border-[var(--border-muted)]">
              <div class="flex items-center justify-between gap-2">
                <span class="field-label">附加表单字段 (extra_fields)</span>
                <UiButton
                  variant="outline"
                  size="xs"
                  :disabled="saving || testing"
                  @click="addExtraField"
                >
                  <Plus :size="12" />
                  <span>添加字段</span>
                </UiButton>
              </div>
              <div v-if="httpExtraFields.length === 0" class="field-hint">
                可选：用于向自定义图床传递 `strategy_id`、`album_id` 等附加参数。
              </div>
              <div v-else class="flex flex-col gap-2">
                <div
                  v-for="(row, idx) in httpExtraFields"
                  :key="idx"
                  class="flex items-center gap-2"
                >
                  <UiInput
                    v-model="row.key"
                    placeholder="字段名，例如 strategy_id"
                    :disabled="saving || testing"
                  />
                  <UiInput
                    v-model="row.value"
                    placeholder="字段值"
                    :disabled="saving || testing"
                  />
                  <UiButton
                    variant="ghost"
                    size="icon"
                    aria-label="删除附加字段"
                    :disabled="saving || testing"
                    @click="removeExtraField(idx)"
                  >
                    <Trash2 :size="14" />
                  </UiButton>
                </div>
              </div>
            </div>
          </div>
        </Transition>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          调用 <code>PUT /api/v1/admin/storage</code> 与 <code>/test</code>
        </span>
        <div class="flex flex-wrap items-center gap-2">
          <UiButton
            variant="outline"
            size="sm"
            :disabled="saving || testing"
            data-testid="storage-test-btn"
            @click="handleTestConnection"
          >
            <Play :size="13" />
            <span>{{ testing ? '测试连接中...' : '测试连接' }}</span>
          </UiButton>
          <UiButton
            size="sm"
            :disabled="saving || testing"
            data-testid="storage-save-btn"
            @click="handleSave"
          >
            <Save :size="13" />
            <span>{{ saving ? '保存中...' : '保存存储配置' }}</span>
          </UiButton>
        </div>
      </div>
    </section>

    <!-- Card 3: Server-Driven File Transfer Policy -->
    <section class="settings-group-card" data-testid="storage-transfer-policy-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <ArrowLeftRight :size="15" />
            <span>文件传输策略</span>
          </h2>
          <p class="settings-group-desc">
            由服务端统一控制客户端发送文件时的传输路径；终端仅保留单一上传入口，无需用户手动切换直连模式。
          </p>
        </div>
        <UiBadge variant="secondary">{{ transferMode }}</UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-3">
          <button
            v-for="opt in TRANSFER_MODE_OPTIONS"
            :key="opt.value"
            type="button"
            class="policy-option-card"
            :class="{ 'is-selected': transferMode === opt.value }"
            :disabled="saving || testing"
            :data-testid="`storage-transfer-mode-${opt.value}`"
            @click="transferMode = opt.value"
          >
            <div class="flex items-center justify-between gap-2 w-full">
              <span class="policy-option-title">
                <Check v-if="transferMode === opt.value" :size="14" />
                <ArrowLeftRight v-else :size="14" class="opacity-65" />
                <span>{{ opt.title }}</span>
              </span>
              <UiBadge variant="outline">{{ opt.badge }}</UiBadge>
            </div>
            <span class="text-xs text-[var(--text-secondary)] leading-relaxed">
              {{ opt.subtitle }}
            </span>
          </button>
        </div>

        <div class="field-grid-2">
          <div class="field-stack">
            <span class="field-label">智能直连文件阈值 (MB)</span>
            <UiInput
              v-model="directThresholdMb"
              type="number"
              placeholder="20"
              :disabled="saving || testing"
              data-testid="storage-direct-threshold-mb"
            />
            <span class="field-hint">
              {{
                transferMode === 'auto'
                  ? '单文件达到或超过此大小且 1v1 双方在线时自动启用直连加速，失败无感回退存储（范围 1–2048 MB，默认 20 MB）。'
                  : '仅在「智能直连加速」模式下生效（范围 1–2048 MB，默认 20 MB）；可预先调整后与存储配置一并保存。'
              }}
            </span>
          </div>
          <div class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] px-3.5 py-2.5 flex items-center text-xs text-[var(--text-secondary)] leading-relaxed">
            客户端通过只读接口 <code>GET /api/v1/storage/transfer-policy</code> 自动同步此策略，不含任何存储密钥。
          </div>
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          随 <code>PUT /api/v1/admin/storage</code> 一并持久化，留空密钥保持不变
        </span>
        <UiButton
          size="sm"
          :disabled="saving || testing"
          data-testid="storage-transfer-save-btn"
          @click="handleSave"
        >
          <Save :size="13" />
          <span>{{ saving ? '保存中...' : '保存传输策略' }}</span>
        </UiButton>
      </div>
    </section>
  </div>
</template>
