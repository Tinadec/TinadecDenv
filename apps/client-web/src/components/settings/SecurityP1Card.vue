<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Copy, KeyRound, Link2, Lock, Plus, Trash2 } from '@lucide/vue'
import { UiButton, UiInput, UiSwitch } from '@denv/tinadec-ui/ui'
import {
  changeMyPassword,
  createPersonalApiToken,
  listMyIdentities,
  listPersonalApiTokens,
  revokePersonalApiToken,
  unlinkMyIdentity,
  type LinkedIdentityItem,
  type PersonalApiTokenItem,
} from '../../lib/p1Api'

const props = defineProps<{
  hidePassword?: boolean
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const busy = ref(false)
const notice = ref('')
const error = ref('')

// Change password
const curPw = ref('')
const newPw = ref('')
const revokeOthers = ref(true)

// OAuth Identities
const identities = ref<LinkedIdentityItem[]>([])

// Personal Access Tokens (PAT)
const tokens = ref<PersonalApiTokenItem[]>([])
const newTokenName = ref('')
const createdPlaintext = ref('')

async function loadAll(): Promise<void> {
  try {
    const [idRes, tokRes] = await Promise.all([
      listMyIdentities().catch(() => ({ items: [] })),
      listPersonalApiTokens().catch(() => ({ items: [] })),
    ])
    identities.value = idRes.items ?? []
    tokens.value = (tokRes.items ?? []).filter((t) => !t.revoked_at)
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  }
}

async function handleChangePassword(): Promise<void> {
  if (newPw.value.length < 8) {
    error.value = copy('新密码长度至少 8 位', 'New password must be at least 8 characters')
    return
  }
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    const res = await changeMyPassword(curPw.value, newPw.value, revokeOthers.value)
    curPw.value = ''
    newPw.value = ''
    notice.value = copy(
      `密码已更新${res.revoked_other_sessions ? `，并已退出其他 ${res.revoked_other_sessions} 台设备` : ''}`,
      `Password updated (${res.revoked_other_sessions} other session(s) revoked)`,
    )
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function handleUnlink(provider: string): Promise<void> {
  if (typeof window !== 'undefined' && !window.confirm(copy(`确认解绑「${provider}」登录方式？`, `Unlink ${provider}?`))) return
  busy.value = true
  error.value = ''
  try {
    await unlinkMyIdentity(provider)
    identities.value = identities.value.filter((i) => i.provider !== provider)
    notice.value = copy('已解绑第三方登录', 'Identity unlinked')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function handleCreateToken(): Promise<void> {
  const name = newTokenName.value.trim()
  if (!name) return
  busy.value = true
  error.value = ''
  createdPlaintext.value = ''
  try {
    const res = await createPersonalApiToken(name, ['read', 'write'])
    createdPlaintext.value = res.plaintext_token
    newTokenName.value = ''
    tokens.value = [res.token, ...tokens.value]
    notice.value = copy('个人访问令牌已创建（请立即复制，仅显示一次）', 'PAT created (copy now, shown once)')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function copyToken(): Promise<void> {
  if (!createdPlaintext.value) return
  await navigator.clipboard.writeText(createdPlaintext.value).catch(() => {})
  notice.value = copy('令牌已复制', 'Token copied')
}

async function handleRevokeToken(id: string): Promise<void> {
  if (typeof window !== 'undefined' && !window.confirm(copy('确认吊销此个人访问令牌？', 'Revoke this PAT?'))) return
  busy.value = true
  try {
    await revokePersonalApiToken(id)
    tokens.value = tokens.value.filter((t) => t.id !== id)
    notice.value = copy('令牌已吊销', 'PAT revoked')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

onMounted(() => { void loadAll() })
</script>

<template>
  <div class="sec-p1-stack" data-testid="security-p1-card">
    <p v-if="error" class="settings-error-inline" role="alert">{{ error }}</p>
    <p v-if="notice" class="settings-field-hint" role="status">{{ notice }}</p>

    <!-- Card A: Local Password -->
    <div v-if="!props.hidePassword" class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3><Lock :size="14" style="display:inline;margin-right:6px" />{{ copy('修改本地密码', 'Change Password') }}</h3>
          <p>{{ copy('定期更换密码并可选退出其他已登录设备（SSO 账号请前往身份中心修改）。', 'Update your local password and optionally sign out other devices.') }}</p>
        </div>
      </div>
      <div class="sec-p1-grid">
        <UiInput v-model="curPw" type="password" :placeholder="copy('当前密码', 'Current password')" />
        <UiInput v-model="newPw" type="password" :placeholder="copy('新密码（至少 8 位）', 'New password (8+ chars)')" />
      </div>
      <div class="settings-row">
        <label class="sec-p1-inline">
          <UiSwitch v-model="revokeOthers" />
          <span>{{ copy('同时退出其他设备会话', 'Sign out other devices') }}</span>
        </label>
        <UiButton variant="outline" size="sm" :disabled="busy || newPw.length < 8" @click="handleChangePassword">
          {{ copy('更新密码', 'Update password') }}
        </UiButton>
      </div>
    </div>

    <!-- Card B: Linked OAuth Identities -->
    <div v-if="identities.length" class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3><Link2 :size="14" style="display:inline;margin-right:6px" />{{ copy('已绑定的第三方登录', 'Linked Sign-in Accounts') }}</h3>
          <p>{{ copy('解绑前请确保仍保留至少一种可用登录方式（或已设置本地密码）。', 'Keep at least one active sign-in method before unlinking.') }}</p>
        </div>
      </div>
      <div v-for="id in identities" :key="`${id.provider}:${id.subject}`" class="settings-row">
        <div>
          <strong>{{ id.provider }}</strong>
          <span class="settings-field-hint"> · {{ id.email || id.display_name || id.subject }}</span>
        </div>
        <UiButton variant="ghost" size="xs" :disabled="busy" @click="handleUnlink(id.provider)">
          {{ copy('解绑', 'Unlink') }}
        </UiButton>
      </div>
    </div>

    <!-- Card C: Personal Access Tokens (PAT) -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3><KeyRound :size="14" style="display:inline;margin-right:6px" />{{ copy('个人访问令牌 (PAT)', 'Personal Access Tokens') }}</h3>
          <p>{{ copy('用于 CLI、脚本或第三方工具调用 API；明文仅创建时显示一次。', 'Scoped tokens for CLI, scripts, and automations. Plaintext shown once.') }}</p>
        </div>
      </div>
      <div class="sec-p1-row">
        <UiInput v-model="newTokenName" :placeholder="copy('令牌用途备注（例如：CLI / 备份脚本）', 'Token label (e.g. CLI)')" />
        <UiButton variant="outline" size="sm" :disabled="busy || !newTokenName.trim()" @click="handleCreateToken">
          <Plus :size="13" /> {{ copy('创建令牌', 'Create') }}
        </UiButton>
      </div>
      <div v-if="createdPlaintext" class="sec-p1-token-box">
        <code>{{ createdPlaintext }}</code>
        <UiButton variant="ghost" size="xs" @click="copyToken"><Copy :size="12" /></UiButton>
      </div>
      <div v-for="tok in tokens" :key="tok.id" class="settings-row">
        <div>
          <strong>{{ tok.name }}</strong>
          <code class="settings-field-hint" style="margin-left:6px">{{ tok.token_prefix }}…</code>
        </div>
        <UiButton variant="ghost" size="xs" :disabled="busy" @click="handleRevokeToken(tok.id)">
          <Trash2 :size="12" /> {{ copy('吊销', 'Revoke') }}
        </UiButton>
      </div>
    </div>
  </div>
</template>

<style scoped>
.sec-p1-stack { display: flex; flex-direction: column; gap: 14px; margin-top: 14px; }
.sec-p1-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 10px; }
.sec-p1-row { display: flex; align-items: center; gap: 8px; }
.sec-p1-inline { display: inline-flex; align-items: center; gap: 8px; font-size: 12.5px; color: var(--text-secondary); }
.sec-p1-token-box { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 8px 10px; border: 1px solid var(--border-subtle); border-radius: 6px; font-size: 11.5px; word-break: break-all; }
</style>
