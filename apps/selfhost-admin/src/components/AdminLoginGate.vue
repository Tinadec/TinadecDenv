<script setup lang="ts">
import { ref } from 'vue'
import { ArrowLeft, KeyRound, Lock } from '@lucide/vue'
import { BrandLogo, TinadecCalligraphy } from '@denv/tinadec-ui'
import { UiAlert, UiBadge, UiButton, UiInput, UiTabs, UiTextarea } from '@denv/tinadec-ui/ui'
import { formatApiError } from '@/lib/api'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const authTab = ref<'password' | 'token'>(store.allowLocalAuth ? 'password' : 'token')
const identifier = ref('')
const password = ref('')
const bearerToken = ref('')
const submitting = ref(false)
const localError = ref<string | null>(null)

async function handlePasswordLogin(): Promise<void> {
  localError.value = null
  if (!identifier.value.trim() || !password.value) {
    localError.value = '请输入管理员邮箱/用户名及密码。'
    return
  }
  submitting.value = true
  try {
    await store.signInWithPassword(identifier.value, password.value)
  } catch (err) {
    if (!store.authError) {
      localError.value = formatApiError(err)
    }
  } finally {
    submitting.value = false
  }
}

async function handleTokenLogin(): Promise<void> {
  localError.value = null
  if (!bearerToken.value.trim()) {
    localError.value = '请粘贴 ChannelTicket JWT 或本地访问令牌。'
    return
  }
  submitting.value = true
  try {
    await store.signInWithToken(bearerToken.value)
  } catch (err) {
    if (!store.authError) {
      localError.value = formatApiError(err)
    }
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div
    class="min-h-screen w-full flex items-center justify-center p-6 overflow-y-auto"
    data-testid="admin-login-gate"
  >
    <div class="w-full max-w-md flex flex-col gap-4">
      <div class="settings-group-card">
        <div class="settings-group-header">
          <div class="flex flex-col gap-1.5 min-w-0">
            <div class="console-brand-row" aria-label="Tinadec">
              <BrandLogo :size="20" />
              <TinadecCalligraphy :size="15" />
            </div>
            <div>
              <h1 class="text-[15px] font-bold tracking-tight text-[var(--text-primary)]">
                企业管理控制台登录
              </h1>
              <p class="settings-group-desc">
                仅限当前自托管频道的 Owner / Admin 访问
              </p>
            </div>
          </div>
          <UiBadge variant="secondary">selfhost</UiBadge>
        </div>

        <div class="settings-group-body">
          <div
            v-if="store.setupStatus?.channel_id"
            class="flex items-center justify-between gap-2 rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] px-3 py-2 text-xs"
          >
            <span class="text-[var(--text-secondary)]">已绑定频道</span>
            <code class="mono-code text-[var(--text-primary)]">{{ store.setupStatus.channel_id }}</code>
          </div>

          <Transition name="console-banner">
            <div v-if="store.nonAdminWorkspaceUser" data-testid="admin-non-admin-notice">
              <UiAlert variant="destructive">
                <div class="flex flex-col gap-1">
                  <div class="font-semibold">
                    当前登录账号 (@{{ store.nonAdminWorkspaceUser.handle }}) 不是 Owner/Admin，无权访问管理后台
                  </div>
                  <div class="text-xs opacity-90">
                    您可以点击下方「返回工作区 /」继续使用当前账号，或在此切换 Owner / Admin 账号登录管理后台。
                  </div>
                </div>
              </UiAlert>
            </div>
            <div v-else-if="store.authError || localError">
              <UiAlert variant="destructive">
                <div>{{ store.authError || localError }}</div>
              </UiAlert>
            </div>
          </Transition>

          <UiTabs v-model="authTab">
            <template #default="{ activeTab, setTab }">
              <button
                type="button"
                role="tab"
                class="inline-flex flex-row flex-nowrap items-center justify-center gap-1.5 whitespace-nowrap"
                :aria-selected="activeTab === 'password'"
                :data-state="activeTab === 'password' ? 'active' : 'inactive'"
                @click="setTab('password')"
              >
                <Lock :size="13" class="shrink-0" aria-hidden="true" />
                <span>本地账号登录</span>
              </button>
              <button
                type="button"
                role="tab"
                class="inline-flex flex-row flex-nowrap items-center justify-center gap-1.5 whitespace-nowrap"
                :aria-selected="activeTab === 'token'"
                :data-state="activeTab === 'token' ? 'active' : 'inactive'"
                @click="setTab('token')"
              >
                <KeyRound :size="13" class="shrink-0" aria-hidden="true" />
                <span>票据 / Token 登录</span>
              </button>
            </template>
          </UiTabs>

          <Transition name="console-panel" mode="out-in">
            <form
              v-if="authTab === 'password'"
              key="password"
              class="flex flex-col gap-3"
              @submit.prevent="handlePasswordLogin"
            >
              <UiAlert v-if="!store.allowLocalAuth">
                <div>当前 License 策略未开启本地账号认证，请切换至“票据 / Token 登录”。</div>
              </UiAlert>

              <div class="field-stack">
                <span class="field-label">管理员账号（Handle 或邮箱）</span>
                <UiInput
                  v-model="identifier"
                  placeholder="admin@company.com"
                  :disabled="submitting || !store.allowLocalAuth"
                  data-testid="admin-login-identifier"
                />
              </div>

              <div class="field-stack">
                <span class="field-label">密码</span>
                <UiInput
                  v-model="password"
                  type="password"
                  placeholder="输入本地账号密码"
                  :disabled="submitting || !store.allowLocalAuth"
                  data-testid="admin-login-password"
                />
              </div>

              <UiButton
                type="submit"
                class="w-full mt-1"
                :disabled="submitting || !store.allowLocalAuth"
                data-testid="admin-login-submit"
              >
                {{
                  submitting
                    ? '验证管理员权限...'
                    : store.nonAdminWorkspaceUser
                      ? '切换管理员账号登录'
                      : '登录管理控制台'
                }}
              </UiButton>
            </form>

            <form
              v-else
              key="token"
              class="flex flex-col gap-3"
              @submit.prevent="handleTokenLogin"
            >
              <div class="field-stack">
                <span class="field-label">Official ChannelTicket JWT 或本地 Access Token</span>
                <UiTextarea
                  v-model="bearerToken"
                  :rows="4"
                  placeholder="粘贴 eyJ... JWT 令牌（无需 Bearer 前缀）"
                  :disabled="submitting"
                  data-testid="admin-login-token"
                />
                <span class="field-hint">
                  令牌将通过 <code>GET /api/v1/admin/session</code> 进行严格签名与 Owner/Admin 角色校验。
                </span>
              </div>

              <UiButton
                type="submit"
                class="w-full mt-1"
                :disabled="submitting"
                data-testid="admin-token-submit"
              >
                {{ submitting ? '校验票据...' : '使用票据进入控制台' }}
              </UiButton>
            </form>
          </Transition>
        </div>

        <div class="settings-group-footer">
          <a href="/" class="workspace-link" data-testid="admin-back-workspace">
            <ArrowLeft :size="14" />
            返回用户工作区 /
          </a>
          <span class="text-[11px] text-[var(--text-muted)]">
            <code>/admin/</code> 独立隔离控制台
          </span>
        </div>
      </div>
    </div>
  </div>
</template>
