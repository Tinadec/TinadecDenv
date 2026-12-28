<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Copy, Download, KeyRound, Link2, Lock, Plus, ShieldCheck, Trash2 } from '@lucide/vue'
import { UiButton, UiInput, UiSwitch } from '@denv/tinadec-ui/ui'
import {
  disableTwoFA,
  downloadPersonalDataExport,
  getTwoFAStatus,
  setupTwoFA,
  verifyTwoFA,
} from '../../lib/p2Api'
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

// 2FA TOTP
const twoFAEnabled = ref(false)
const twoFARecoveryLeft = ref(0)
const twoFASetupSecret = ref('')
const twoFARecoveryCodes = ref<string[]>([])
const twoFACode = ref('')

async function loadAll(): Promise<void> {
  try {
    const [idRes, tokRes, tfaRes] = await Promise.all([
      listMyIdentities().catch(() => ({ items: [] })),
      listPersonalApiTokens().catch(() => ({ items: [] })),
      getTwoFAStatus().catch(() => ({ enabled: false, recovery_codes_remaining: 0 })),
    ])
    identities.value = idRes.items ?? []
    tokens.value = (tokRes.items ?? []).filter((t) => !t.revoked_at)
    twoFAEnabled.value = Boolean(tfaRes.enabled)
    twoFARecoveryLeft.value = tfaRes.recovery_codes_remaining ?? 0
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  }
}

async function handleStart2FA(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    const res = await setupTwoFA()
    twoFASetupSecret.value = res.secret
    twoFARecoveryCodes.value = res.recovery_codes ?? []
    notice.value = copy('请将密钥添加到验证器 App，并妥善保存一次性恢复码后输入 6 位验证码启用。', 'Add secret to authenticator app, save recovery codes, then verify 6-digit code.')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function handleVerify2FA(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await verifyTwoFA(twoFACode.value.trim())
    twoFAEnabled.value = true
    twoFASetupSecret.value = ''
    twoFACode.value = ''
    notice.value = copy('两步验证 (TOTP) 已启用', 'Two-factor authentication enabled')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function handleDisable2FA(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await disableTwoFA(twoFACode.value.trim())
    twoFAEnabled.value = false
    twoFARecoveryCodes.value = []
    twoFACode.value = ''
    notice.value = copy('两步验证已关闭', 'Two-factor authentication disabled')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function handleExportData(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await downloadPersonalDataExport()
    notice.value = copy('已导出个人数据 JSON 文件', 'Personal data exported')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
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

    <!-- Card A: Local Password (or Official/Logto managed notice) -->
    <div v-if="props.hidePassword" class="settings-card" data-testid="security-managed-sso-card">
      <div class="settings-row">
        <div>
          <strong><ShieldCheck :size="14" style="display:inline;margin-right:6px" />{{ copy('密码与两步验证由官方账号中心托管', 'Password & MFA managed by Lincube Account') }}</strong>
          <div class="settings-field-hint">{{ copy('当前实例使用官方账号统一登录；修改密码、绑定第三方登录或开启 MFA / Passkey 请前往账号中心。', 'This instance uses unified Lincube accounts. Manage password, linked sign-ins, and MFA / Passkey in the Account Center.') }}</div>
        </div>
        <a
          href="https://auth.lincube.top/account"
          target="_blank"
          rel="noopener noreferrer"
          class="settings-pill"
          style="text-decoration:none;white-space:nowrap;"
        >
          {{ copy('前往账号中心', 'Account Center') }}
        </a>
      </div>
    </div>
    <div v-else class="settings-card">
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

    <!-- Card D: TOTP 2FA -->
    <div v-if="!props.hidePassword" class="settings-card" data-testid="security-2fa-card">
      <div class="settings-card-head">
        <div>
          <h3><ShieldCheck :size="14" style="display:inline;margin-right:6px" />{{ copy('两步验证 (TOTP 2FA)', 'Two-Factor Authentication (TOTP)') }}</h3>
          <p>{{ twoFAEnabled ? copy(`已启用，剩余恢复码：${twoFARecoveryLeft}`, `Enabled (${twoFARecoveryLeft} recovery codes left)`) : copy('为本地账号登录增加 6 位动态验证码保护。', 'Protect local sign-in with 6-digit TOTP codes.') }}</p>
        </div>
        <UiButton v-if="!twoFAEnabled && !twoFASetupSecret" variant="outline" size="sm" :disabled="busy" @click="handleStart2FA">
          {{ copy('开启 2FA', 'Enable 2FA') }}
        </UiButton>
      </div>
      <template v-if="twoFASetupSecret && !twoFAEnabled">
        <div class="sec-p1-token-box"><code>{{ twoFASetupSecret }}</code></div>
        <div v-if="twoFARecoveryCodes.length" class="settings-field-hint">
          {{ copy('一次性恢复码：', 'Recovery codes: ') }}<code>{{ twoFARecoveryCodes.join('  ') }}</code>
        </div>
        <div class="sec-p1-row">
          <UiInput v-model="twoFACode" :placeholder="copy('输入验证器 6 位数字确认启用', '6-digit code')" />
          <UiButton size="sm" :disabled="busy || twoFACode.trim().length < 6" @click="handleVerify2FA">{{ copy('确认启用', 'Verify & enable') }}</UiButton>
        </div>
      </template>
      <div v-else-if="twoFAEnabled" class="sec-p1-row">
        <UiInput v-model="twoFACode" :placeholder="copy('输入当前 6 位验证码或恢复码以关闭', '6-digit code or recovery code')" />
        <UiButton variant="destructive" size="sm" :disabled="busy || !twoFACode.trim()" @click="handleDisable2FA">{{ copy('关闭 2FA', 'Disable 2FA') }}</UiButton>
      </div>
    </div>

    <!-- Card E: Personal Data Export -->
    <div class="settings-card" data-testid="security-data-export-card">
      <div class="settings-row">
        <div>
          <strong>{{ copy('导出我的个人数据', 'Export personal data') }}</strong>
          <div class="settings-field-hint">{{ copy('下载包含资料、云端偏好、设备列表与黑名单的 JSON 副本（不含密码与密钥）。', 'Download a JSON copy of your profile, prefs, sessions, and blocklist.') }}</div>
        </div>
        <UiButton variant="outline" size="sm" :disabled="busy" @click="handleExportData">
          <Download :size="13" /> {{ copy('导出 JSON', 'Export JSON') }}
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
