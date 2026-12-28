<script setup lang="ts">
import { computed, ref } from 'vue'
import { CheckCircle2, Copy, FileKey2, Globe, KeyRound, Rocket, Server, ShieldCheck } from '@lucide/vue'
import { UiAlert, UiBadge, UiButton, UiInput, UiSelectField, UiTabs, UiTextarea } from '@denv/tinadec-ui/ui'
import type { LicensePolicy, SetupActivateRequest } from '@denv/ui-core/generated/contracts.gen'
import { formatApiError, type RegistrationPolicyMode } from '@/lib/api'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const activateMode = ref<'local_init' | 'official_bind' | 'offline_license'>('local_init')
const channelId = ref('')
const channelSecret = ref('')
const officialUrl = ref(
  (store.setupStatus as { official_url?: string } | null)?.official_url || 'https://denv.lincube.top',
)
const channelName = ref('')
const channelDesc = ref('')
const ownerToken = ref('')
const offlineLicenseJson = ref('')

// Local selfhost init fields
const adminHandle = ref('admin')
const adminDisplayName = ref('管理员')
const adminEmail = ref('')
const adminPassword = ref('')
const initRegPolicy = ref<RegistrationPolicyMode>('invite_only')

const initPolicyOptions = [
  { value: 'invite_only', label: '仅限邀请 (推荐)' },
  { value: 'approval_required', label: '需管理员审批' },
  { value: 'open', label: '开放注册' },
] as const

const submitting = ref(false)
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)
const copiedKey = ref(false)

const pubkeyHex = computed(() => store.setupStatus?.instance_pubkey_hex ?? '')

async function copyPubkey(): Promise<void> {
  if (!pubkeyHex.value || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(pubkeyHex.value)
    copiedKey.value = true
    window.setTimeout(() => {
      copiedKey.value = false
    }, 1800)
  } catch {
    // ignore clipboard errors in restricted contexts
  }
}

async function handleActivate(): Promise<void> {
  feedbackError.value = null
  feedbackOk.value = null

  if (activateMode.value === 'local_init') {
    if (!channelName.value.trim()) {
      feedbackError.value = '请填写组织 / 频道名称。'
      return
    }
    if (!adminHandle.value.trim() || !adminEmail.value.trim() || !adminPassword.value) {
      feedbackError.value = '请完整填写初始管理员用户名、邮箱与密码。'
      return
    }
    submitting.value = true
    try {
      const res = await store.api.initSelfhostSetup({
        workspace_name: channelName.value.trim(),
        description: channelDesc.value.trim() || undefined,
        admin_handle: adminHandle.value.trim(),
        admin_display_name: adminDisplayName.value.trim() || adminHandle.value.trim(),
        admin_email: adminEmail.value.trim(),
        admin_password: adminPassword.value,
        registration_policy: initRegPolicy.value,
        device_id: `dev_admin_setup_${Date.now().toString(36)}`,
        device_name: 'Self-Host Admin Console',
        client_kind: 'pwa_wasm',
      })
      feedbackOk.value = `组织「${res.channel.name}」已完成本地初始化并自动登录管理员账号。`
      await store.signInWithToken(res.access_token)
    } catch (err) {
      feedbackError.value = formatApiError(err)
    } finally {
      submitting.value = false
    }
    return
  }

  const payload: SetupActivateRequest = {
    mode: activateMode.value,
    name: channelName.value.trim() || undefined,
    description: channelDesc.value.trim() || undefined,
  }

  if (activateMode.value === 'official_bind') {
    if (!channelId.value.trim()) {
      feedbackError.value = '请填写 Official 分配的 Channel ID（例如 chn_...）。'
      return
    }
    if (!channelName.value.trim()) {
      feedbackError.value = '请填写频道名称。'
      return
    }
    payload.channel_id = channelId.value.trim()
    if (channelSecret.value.trim()) payload.channel_secret = channelSecret.value.trim()
    if (officialUrl.value.trim()) payload.official_url = officialUrl.value.trim()
  } else {
    if (!offlineLicenseJson.value.trim()) {
      feedbackError.value = '请粘贴完整的 .denv-license JSON 内容。'
      return
    }
    try {
      payload.offline_license = JSON.parse(offlineLicenseJson.value.trim()) as LicensePolicy
    } catch {
      feedbackError.value = '离线 License JSON 格式无效，请检查后重试。'
      return
    }
  }

  submitting.value = true
  try {
    const tokenForActivation = ownerToken.value.trim().replace(/^Bearer\s+/i, '') || undefined
    const res = await store.api.activateSetup(payload, tokenForActivation)
    feedbackOk.value = `频道 "${res.channel.name}" (${res.channel.id}) 激活成功！当前套餐：${res.policy.plan_tier}。`
    await store.bootstrap()
    if (tokenForActivation) {
      try {
        await store.signInWithToken(tokenForActivation)
      } catch {
        // Admin can sign in via the login gate next
      }
    }
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="console-container" data-testid="module-setup">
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

    <!-- Card 1: Instance Identity & Initialization Status -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">实例身份与初始化状态</h2>
          <p class="settings-group-desc">
            每个 denv-selfhost 实例严格单频道锁定（Singleton Lock），需在首次部署时完成绑定或离线授权激活。
          </p>
        </div>
        <span
          class="status-pill"
          :class="store.isInitialized ? 'status-pill--ok' : 'status-pill--warn'"
        >
          {{ store.isInitialized ? '已激活锁定' : '待首次激活' }}
        </span>
      </div>

      <div class="settings-group-body">
        <div class="settings-row">
          <div>
            <div class="field-label">宿主部署模式</div>
            <div class="field-hint">当前后端声明的运行模式</div>
          </div>
          <UiBadge variant="secondary">{{ store.setupStatus?.host_mode ?? 'selfhost' }}</UiBadge>
        </div>

        <div class="settings-row">
          <div>
            <div class="field-label">已绑定频道 ID</div>
            <div class="field-hint">激活后永久绑定到单频道，不可跨频道复用</div>
          </div>
          <code class="mono-code text-[var(--text-primary)]">
            {{ store.setupStatus?.channel_id ?? '尚未初始化' }}
          </code>
        </div>

        <div class="settings-row">
          <div class="min-w-0 flex-1">
            <div class="field-label">实例 Ed25519 公钥（Instance Pubkey Hex）</div>
            <div class="field-hint">向官方签发离线 .denv-license 文件时需提供此公钥以绑定硬件/实例身份</div>
            <code class="mono-code block mt-1.5 text-[var(--text-secondary)]">
              {{ pubkeyHex || '等待连接服务端...' }}
            </code>
          </div>
          <UiButton variant="outline" size="sm" :disabled="!pubkeyHex" @click="copyPubkey">
            <Copy :size="13" />
            {{ copiedKey ? '已复制' : '复制公钥' }}
          </UiButton>
        </div>
      </div>
    </section>

    <!-- Card 2: Already Initialized Notice OR First-Time Activation Form -->
    <Transition name="console-card" mode="out-in">
      <section v-if="store.isInitialized" key="initialized" class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">单频道初始化已完成</h2>
          <p class="settings-group-desc">
            该自托管实例已完成激活。如需修改频道资料、导入新的离线 License 或触发心跳同步，请前往“频道与成员”模块。
          </p>
        </div>
        <UiBadge variant="outline">Singleton Locked</UiBadge>
      </div>
      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-secondary)]">
          当前配额：成员 {{ store.setupStatus?.policy?.current_members ?? 0 }}/{{ (store.setupStatus?.policy?.max_members ?? 0) > 0 ? store.setupStatus?.policy?.max_members : '不限' }} ·
          Worker {{ store.setupStatus?.policy?.current_workers ?? 0 }}/{{ (store.setupStatus?.policy?.max_worker_devices ?? 0) > 0 ? store.setupStatus?.policy?.max_worker_devices : '不限' }}
        </span>
        <UiButton size="sm" @click="store.setModule('channel')">
          <ShieldCheck :size="14" />
          前往频道与 License 管理
        </UiButton>
      </div>
    </section>

      <section v-else key="activate-form" class="settings-group-card" data-testid="setup-activate-form">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">首次部署激活向导</h2>
          <p class="settings-group-desc">
            选择“官方云绑定”或“离线 License 文件”完成实例初始化。
          </p>
        </div>
        <UiTabs v-model="activateMode" class="shrink-0">
          <template #default="{ activeTab, setTab }">
            <button
              type="button"
              role="tab"
              class="inline-flex flex-row flex-nowrap items-center justify-center gap-1.5 whitespace-nowrap"
              :aria-selected="activeTab === 'local_init'"
              :data-state="activeTab === 'local_init' ? 'active' : 'inactive'"
              @click="setTab('local_init')"
            >
              <Server :size="13" class="shrink-0" aria-hidden="true" />
              <span>本地初始化</span>
            </button>
            <button
              type="button"
              role="tab"
              class="inline-flex flex-row flex-nowrap items-center justify-center gap-1.5 whitespace-nowrap"
              :aria-selected="activeTab === 'official_bind'"
              :data-state="activeTab === 'official_bind' ? 'active' : 'inactive'"
              @click="setTab('official_bind')"
            >
              <Globe :size="13" class="shrink-0" aria-hidden="true" />
              <span>官方绑定</span>
            </button>
            <button
              type="button"
              role="tab"
              class="inline-flex flex-row flex-nowrap items-center justify-center gap-1.5 whitespace-nowrap"
              :aria-selected="activeTab === 'offline_license'"
              :data-state="activeTab === 'offline_license' ? 'active' : 'inactive'"
              @click="setTab('offline_license')"
            >
              <FileKey2 :size="13" class="shrink-0" aria-hidden="true" />
              <span>离线授权</span>
            </button>
          </template>
        </UiTabs>
      </div>

      <form @submit.prevent="handleActivate">
        <div class="settings-group-body">
          <div class="field-grid-2">
            <div class="field-stack">
              <span class="field-label">频道名称 *</span>
              <UiInput
                v-model="channelName"
                placeholder="例如：Acme 研发协作频道"
                :disabled="submitting"
                data-testid="setup-channel-name"
              />
            </div>

            <div class="field-stack">
              <span class="field-label">频道简介</span>
              <UiInput
                v-model="channelDesc"
                placeholder="可选：团队或业务线说明"
                :disabled="submitting"
              />
            </div>
          </div>

          <Transition name="console-panel" mode="out-in">
            <div v-if="activateMode === 'local_init'" key="local_init" class="flex flex-col gap-4">
              <div class="field-grid-2">
                <div class="field-stack">
                  <span class="field-label">初始管理员用户名 (Handle) *</span>
                  <UiInput
                    v-model="adminHandle"
                    placeholder="admin"
                    :disabled="submitting"
                    data-testid="setup-admin-handle"
                  />
                </div>
                <div class="field-stack">
                  <span class="field-label">管理员显示姓名</span>
                  <UiInput
                    v-model="adminDisplayName"
                    placeholder="系统管理员"
                    :disabled="submitting"
                  />
                </div>
              </div>
              <div class="field-grid-2">
                <div class="field-stack">
                  <span class="field-label">管理员邮箱 *</span>
                  <UiInput
                    v-model="adminEmail"
                    type="email"
                    placeholder="admin@company.com"
                    :disabled="submitting"
                    data-testid="setup-admin-email"
                  />
                </div>
                <div class="field-stack">
                  <span class="field-label">管理员登录密码 *</span>
                  <UiInput
                    v-model="adminPassword"
                    type="password"
                    placeholder="设置强密码（至少 8 位）"
                    :disabled="submitting"
                    data-testid="setup-admin-password"
                  />
                </div>
              </div>
              <div class="field-stack">
                <span class="field-label">默认成员准入策略</span>
                <UiSelectField
                  v-model="initRegPolicy"
                  :options="initPolicyOptions"
                  aria-label="默认成员准入策略"
                  :disabled="submitting"
                />
              </div>
            </div>

            <div v-else-if="activateMode === 'official_bind'" key="official_bind" class="flex flex-col gap-4">
              <div class="field-grid-2">
                <div class="field-stack">
                  <span class="field-label">Channel ID *</span>
                  <UiInput
                    v-model="channelId"
                    placeholder="chn_01J..."
                    :disabled="submitting"
                    data-testid="setup-channel-id"
                  />
                  <span class="field-hint">在 Official Hub 注册自托管频道后获得的唯一频道 ID</span>
                </div>

                <div class="field-stack">
                  <span class="field-label">Channel Secret</span>
                  <UiInput
                    v-model="channelSecret"
                    type="password"
                    placeholder="sec_...（用于心跳配额同步）"
                    :disabled="submitting"
                    data-testid="setup-channel-secret"
                  />
                  <span class="field-hint">可选：配置后实例将定时向 Official Hub 同步配额令牌</span>
                </div>
              </div>

              <div class="field-stack">
                <span class="field-label">Official Hub URL</span>
                <UiInput
                  v-model="officialUrl"
                  placeholder="https://denv.lincube.top"
                  :disabled="submitting"
                  data-testid="setup-official-url"
                />
                <span class="field-hint">用于 JWKS 连接票据校验与心跳配额同步的官方服务地址</span>
              </div>
            </div>

            <div v-else key="offline_license" class="field-stack">
              <span class="field-label">离线 .denv-license JSON *</span>
              <UiTextarea
                v-model="offlineLicenseJson"
                :rows="6"
                placeholder='{"payload": {"channel_id": "chn_...", "instance_pubkey_hex": "..."}, "signature_b64": "..."}'
                :disabled="submitting"
                data-testid="setup-offline-license"
              />
              <span class="field-hint">
                需使用官方 Ed25519 私钥签名且 <code>instance_pubkey_hex</code> 与上方实例公钥完全一致。
              </span>
            </div>
          </Transition>

          <div v-if="activateMode !== 'local_init'" class="field-stack">
            <span class="field-label flex items-center gap-1.5">
              <KeyRound :size="13" />
              初始 Owner Bearer Token（可选）
            </span>
            <UiInput
              v-model="ownerToken"
              type="password"
              placeholder="可选：传入 Owner 的 ChannelTicket 或本地 Access Token 以自动绑定 Owner 身份"
              :disabled="submitting"
            />
          </div>
        </div>

        <div class="settings-group-footer">
          <span class="text-xs text-[var(--text-muted)]">
            调用 <code>{{ activateMode === 'local_init' ? 'POST /api/v1/setup/init' : 'POST /api/v1/setup/activate' }}</code>
          </span>
          <UiButton type="submit" :disabled="submitting" data-testid="setup-activate-submit">
            <Rocket :size="14" />
            {{ submitting ? '正在激活实例...' : '执行初始化激活' }}
          </UiButton>
        </div>
      </form>
    </section>
    </Transition>
  </div>
</template>
