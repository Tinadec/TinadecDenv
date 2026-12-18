<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { CheckCircle2, Copy, Mail, RefreshCw, Save, Send } from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiInput,
  UiSelectField,
  UiSwitch,
} from '@denv/tinadec-ui/ui'
import type { EmailInboundMode, EmailSettingsRequest } from '@denv/ui-core/generated/contracts.gen'
import { formatApiError, type EmailSettingsSummary } from '@/lib/api'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const saving = ref(false)
const sendingTest = ref(false)
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)
const copiedWebhook = ref(false)

const summary = ref<EmailSettingsSummary | null>(null)

// SMTP outbound fields
const smtpHost = ref('')
const smtpPort = ref('587')
const smtpUser = ref('')
const smtpPassword = ref('')
const fromAddress = ref('')
const useTls = ref(true)

// Inbound mode fields
const inboundMode = ref<EmailInboundMode>('disabled')
const imapHost = ref('')
const imapPort = ref('993')
const imapUser = ref('')
const imapPassword = ref('')
const inboundWebhookSecret = ref('')

// Test email recipient
const testRecipient = ref('')

const inboundModeOptions = [
  { value: 'disabled', label: '仅出站通知，禁用邮件回复入站 (disabled)' },
  { value: 'imap', label: 'IMAP 定时拉取回邮 (imap)' },
  { value: 'webhook', label: 'HMAC 签名 Webhook 入站 (webhook)' },
] as const

const webhookEndpoint = computed(() => {
  const origin = typeof window !== 'undefined' ? window.location.origin : ''
  return `${origin}/api/v1/webhooks/email/inbound`
})

async function loadSettings(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  try {
    const res = await store.api.getEmailSettings()
    summary.value = res
    if (res.configured) {
      smtpHost.value = res.smtp_host ?? ''
      smtpPort.value = String(res.smtp_port ?? 587)
      smtpUser.value = res.smtp_user ?? ''
      fromAddress.value = res.from_address ?? ''
      useTls.value = res.use_tls
      inboundMode.value = res.inbound_mode ?? 'disabled'
      imapHost.value = res.imap_host ?? ''
      imapPort.value = String(res.imap_port ?? 993)
      imapUser.value = res.imap_user ?? ''
    }
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    loading.value = false
  }
}

function buildRequest(withTestRecipient: boolean): EmailSettingsRequest | null {
  const portNum = Number.parseInt(smtpPort.value, 10)
  if (!smtpHost.value.trim() || !Number.isFinite(portNum) || portNum < 1 || portNum > 65535) {
    feedbackError.value = '请填写有效的 SMTP 主机地址与端口（1–65535）。'
    return null
  }
  if (!fromAddress.value.trim() || !fromAddress.value.includes('@')) {
    feedbackError.value = '请填写有效的发件人邮箱地址 (From Address)。'
    return null
  }

  const req: EmailSettingsRequest = {
    smtp_host: smtpHost.value.trim(),
    smtp_port: portNum,
    smtp_user: smtpUser.value.trim(),
    from_address: fromAddress.value.trim(),
    use_tls: useTls.value,
    inbound_mode: inboundMode.value,
  }
  if (smtpPassword.value) {
    req.smtp_password = smtpPassword.value
  }

  if (inboundMode.value === 'imap') {
    const imapPortNum = Number.parseInt(imapPort.value, 10)
    if (!imapHost.value.trim() || !Number.isFinite(imapPortNum) || imapPortNum < 1 || imapPortNum > 65535 || !imapUser.value.trim()) {
      feedbackError.value = '启用 IMAP 入站模式时，必须填写 IMAP 主机、端口与用户名。'
      return null
    }
    req.imap_host = imapHost.value.trim()
    req.imap_port = imapPortNum
    req.imap_user = imapUser.value.trim()
    if (imapPassword.value) req.imap_password = imapPassword.value
  } else if (inboundMode.value === 'webhook') {
    if (!inboundWebhookSecret.value.trim() && !summary.value?.has_webhook_secret) {
      feedbackError.value = '启用 Webhook 入站模式时，请配置签名密钥 (inbound_webhook_secret)。'
      return null
    }
    if (inboundWebhookSecret.value.trim()) {
      req.inbound_webhook_secret = inboundWebhookSecret.value.trim()
    }
  }

  if (withTestRecipient) {
    if (!testRecipient.value.trim() || !testRecipient.value.includes('@')) {
      feedbackError.value = '请输入有效的测试收件人邮箱地址。'
      return null
    }
    req.test_recipient = testRecipient.value.trim()
  }

  return req
}

async function submitSettings(withTest: boolean): Promise<void> {
  feedbackError.value = null
  feedbackOk.value = null
  const req = buildRequest(withTest)
  if (!req) return

  if (withTest) sendingTest.value = true
  else saving.value = true

  try {
    const res = await store.api.putEmailSettings(req)
    smtpPassword.value = ''
    imapPassword.value = ''
    inboundWebhookSecret.value = ''
    await loadSettings()
    if (withTest && res.test_sent) {
      feedbackOk.value = `配置已保存，且测试邮件已成功发送至 ${req.test_recipient}。`
    } else {
      feedbackOk.value = 'SMTP 与入站邮件网关配置已加密保存。'
    }
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    saving.value = false
    sendingTest.value = false
  }
}

async function copyWebhookUrl(): Promise<void> {
  if (typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(webhookEndpoint.value)
    copiedWebhook.value = true
    window.setTimeout(() => {
      copiedWebhook.value = false
    }, 1800)
  } catch {
    // ignore
  }
}

onMounted(() => {
  void loadSettings()
})
</script>

<template>
  <div class="console-container" data-testid="module-mail">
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
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Card 1: SMTP Outbound Gateway -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title flex items-center gap-2">
            <Mail :size="15" />
            SMTP 出站邮件网关
          </h2>
          <p class="settings-group-desc">
            用于延迟 @提及通知、审批提醒及任务到期邮件投递；密码采用服务端 AES-GCM 密文存储。
          </p>
        </div>
        <div class="flex items-center gap-2">
          <span
            class="status-pill"
            :class="summary?.configured ? 'status-pill--ok' : 'status-pill--neutral'"
          >
            {{ summary?.configured ? '已配置' : '未配置' }}
          </span>
          <UiButton variant="outline" size="sm" :disabled="loading" @click="loadSettings">
            <RefreshCw :size="13" />
            刷新
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-2">
          <div class="field-stack">
            <span class="field-label">SMTP 主机 *</span>
            <UiInput
              v-model="smtpHost"
              placeholder="smtp.company.com"
              data-testid="mail-smtp-host"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">SMTP 端口 *</span>
            <UiInput
              v-model="smtpPort"
              type="number"
              placeholder="587"
              data-testid="mail-smtp-port"
            />
          </div>
        </div>

        <div class="field-grid-2">
          <div class="field-stack">
            <span class="field-label">SMTP 用户名</span>
            <UiInput v-model="smtpUser" placeholder="noreply@company.com" />
          </div>
          <div class="field-stack">
            <span class="field-label">
              SMTP 密码
              <UiBadge v-if="summary?.has_smtp_password" variant="outline" class="ml-1">已保存</UiBadge>
            </span>
            <UiInput
              v-model="smtpPassword"
              type="password"
              :placeholder="summary?.has_smtp_password ? '留空以沿用已保存密文密码' : '输入 SMTP 授权码或密码'"
            />
          </div>
        </div>

        <div class="field-stack">
          <span class="field-label">发件人地址 (From Address) *</span>
          <UiInput
            v-model="fromAddress"
            placeholder="TinadecDenv <noreply@company.com>"
            data-testid="mail-from-address"
          />
        </div>

        <div class="settings-row">
          <div>
            <div class="field-label">启用 TLS / STARTTLS 加密传输</div>
            <div class="field-hint">生产环境强烈建议保持开启，防止 SMTP 凭据明文泄露</div>
          </div>
          <UiSwitch v-model="useTls" aria-label="启用 SMTP TLS" />
        </div>
      </div>
    </section>

    <!-- Card 2: Inbound Email Reply Mode -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">入站回邮模式 (Inbound Mode)</h2>
          <p class="settings-group-desc">
            支持成员直接回复提醒邮件，系统自动校验 HMAC Reply-To 令牌并回写至对应会话线程。
          </p>
        </div>
        <UiBadge variant="secondary">{{ inboundMode }}</UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="field-stack">
          <span class="field-label">入站模式选择</span>
          <UiSelectField
            v-model="inboundMode"
            :options="inboundModeOptions"
            aria-label="入站邮件模式"
            data-testid="mail-inbound-mode"
          />
        </div>

        <Transition name="console-panel" mode="out-in">
          <div v-if="inboundMode === 'imap'" key="imap" class="flex flex-col gap-4">
            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">IMAP 主机 *</span>
                <UiInput v-model="imapHost" placeholder="imap.company.com" />
              </div>
              <div class="field-stack">
                <span class="field-label">IMAP 端口 *</span>
                <UiInput v-model="imapPort" type="number" placeholder="993" />
              </div>
            </div>
            <div class="field-grid-2">
              <div class="field-stack">
                <span class="field-label">IMAP 用户名 *</span>
                <UiInput v-model="imapUser" placeholder="reply-bot@company.com" />
              </div>
              <div class="field-stack">
                <span class="field-label">
                  IMAP 密码
                  <UiBadge v-if="summary?.has_imap_password" variant="outline" class="ml-1">已保存</UiBadge>
                </span>
                <UiInput
                  v-model="imapPassword"
                  type="password"
                  :placeholder="summary?.has_imap_password ? '留空以沿用已保存密码' : '输入 IMAP 密码'"
                />
              </div>
            </div>
          </div>

          <div v-else-if="inboundMode === 'webhook'" key="webhook" class="flex flex-col gap-4">
            <div class="settings-row">
              <div class="min-w-0 flex-1">
                <div class="field-label">Webhook 回调端点</div>
                <code class="mono-code text-[var(--text-secondary)]">{{ webhookEndpoint }}</code>
              </div>
              <UiButton variant="outline" size="sm" @click="copyWebhookUrl">
                <Copy :size="13" />
                {{ copiedWebhook ? '已复制' : '复制地址' }}
              </UiButton>
            </div>

            <div class="field-stack">
              <span class="field-label">
                Webhook 签名密钥 (HMAC Secret)
                <UiBadge v-if="summary?.has_webhook_secret" variant="outline" class="ml-1">已配置</UiBadge>
              </span>
              <UiInput
                v-model="inboundWebhookSecret"
                type="password"
                :placeholder="summary?.has_webhook_secret ? '留空以沿用已配置密钥' : '输入与邮件网关约定的共享密钥'"
              />
            </div>
          </div>
        </Transition>
      </div>
    </section>

    <!-- Card 3: Save & Test Delivery -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">保存与测试发信</h2>
          <p class="settings-group-desc">保存网关配置并可选发送一封连通性验证测试邮件。</p>
        </div>
      </div>

      <div class="settings-group-body">
        <div class="field-stack">
          <span class="field-label">测试收件人邮箱 (Test Recipient)</span>
          <UiInput
            v-model="testRecipient"
            type="email"
            placeholder="ops-verify@company.com"
            data-testid="mail-test-recipient"
          />
          <span class="field-hint">
            填写后点击“保存并发送测试邮件”，服务端将同步调用 SMTP 验证发信连通性。
          </span>
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">
          调用 <code>PUT /api/v1/settings/email</code>
        </span>
        <div class="flex items-center gap-2">
          <UiButton
            variant="outline"
            size="sm"
            :disabled="saving || sendingTest"
            data-testid="mail-save-btn"
            @click="submitSettings(false)"
          >
            <Save :size="13" />
            {{ saving ? '保存中...' : '仅保存配置' }}
          </UiButton>
          <UiButton
            size="sm"
            :disabled="saving || sendingTest || !testRecipient.trim()"
            data-testid="mail-test-send-btn"
            @click="submitSettings(true)"
          >
            <Send :size="13" />
            {{ sendingTest ? '发信验证中...' : '保存并发送测试邮件' }}
          </UiButton>
        </div>
      </div>
    </section>
  </div>
</template>
