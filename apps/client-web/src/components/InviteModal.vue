<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Check,
  Copy,
  Link2,
  QrCode,
  ShieldCheck,
  Trash2,
  UserPlus,
  X,
} from '@lucide/vue'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import { getActiveBaseUrl, resolveShareOrigin } from '../lib/channelRegistry'
import { formatInviteStatusLabel, formatRoleLabel } from '../lib/labels'
import { buildQrSvgPath } from '../lib/qrSvg'
import {
  createInvite,
  listInvites,
  revokeInvite,
  type SocialInviteDto,
} from '../lib/realApi'
import { useWorkspaceStore } from '../stores/workspace'

const props = defineProps<{
  open: boolean
  spaceId?: string
}>()

const emit = defineEmits<{
  (event: 'close'): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const expiresInHours = ref('168')
const maxUses = ref('0')
const defaultRole = ref<'member' | 'guest' | 'admin'>('member')
const requireApproval = ref(false)
const label = ref('')

const creating = ref(false)
const loadingList = ref(false)
const errorText = ref('')
const activeInvite = ref<SocialInviteDto | null>(null)
const invites = ref<SocialInviteDto[]>([])
const copiedKind = ref<'link' | 'code' | null>(null)

const expiryOptions = computed(() => [
  { value: '24', label: copy('24 小时', '24 hours') },
  { value: '168', label: copy('7 天', '7 days') },
  { value: '720', label: copy('30 天', '30 days') },
  { value: '0', label: copy('永久有效', 'Never expires') },
])

const roleOptions = computed(() => [
  { value: 'member', label: formatRoleLabel('member', isZh.value) },
  { value: 'guest', label: formatRoleLabel('guest', isZh.value) },
  { value: 'admin', label: formatRoleLabel('admin', isZh.value) },
])

const effectiveSpaceId = computed(() => {
  if (props.spaceId && props.spaceId !== 'home' && !props.spaceId.includes('::')) return props.spaceId
  return workspace.activeBackendSpaceId
})

const inviteLinkUrl = computed(() => {
  if (!activeInvite.value) return ''
  const origin = resolveShareOrigin(getActiveBaseUrl())
  const code = activeInvite.value.code || activeInvite.value.token
  return `${origin}/#/invite/${encodeURIComponent(code)}`
})

const qrData = computed(() => {
  if (!inviteLinkUrl.value) return null
  return buildQrSvgPath(inviteLinkUrl.value, 3)
})

async function refreshInvites(): Promise<void> {
  loadingList.value = true
  try {
    const res = await listInvites(effectiveSpaceId.value)
    invites.value = res.items ?? []
    if (!activeInvite.value) {
      activeInvite.value = invites.value.find((i) => i.status === 'active') ?? null
    }
  } catch (err: unknown) {
    errorText.value = err instanceof Error ? err.message : String(err)
  } finally {
    loadingList.value = false
  }
}

async function handleGenerate(): Promise<void> {
  if (creating.value) return
  creating.value = true
  errorText.value = ''
  try {
    const hrs = Number(expiresInHours.value)
    const max = Number(maxUses.value)
    const created = await createInvite({
      space_id: effectiveSpaceId.value,
      expires_in_hours: Number.isFinite(hrs) && hrs > 0 ? hrs : undefined,
      max_uses: Number.isFinite(max) && max > 0 ? max : undefined,
      default_role: defaultRole.value,
      require_approval: requireApproval.value,
      label: label.value.trim() || undefined,
    })
    activeInvite.value = created
    invites.value = [created, ...invites.value.filter((i) => i.id !== created.id)]
    label.value = ''
  } catch (err: unknown) {
    errorText.value = err instanceof Error ? err.message : String(err)
  } finally {
    creating.value = false
  }
}

async function handleRevoke(invId: string): Promise<void> {
  try {
    await revokeInvite(invId)
    invites.value = invites.value.map((i) => (i.id === invId ? { ...i, status: 'revoked' } : i))
    if (activeInvite.value?.id === invId) {
      activeInvite.value = invites.value.find((i) => i.status === 'active') ?? null
    }
  } catch (err: unknown) {
    errorText.value = err instanceof Error ? err.message : String(err)
  }
}

async function copyText(text: string, kind: 'link' | 'code'): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    copiedKind.value = kind
    setTimeout(() => {
      if (copiedKind.value === kind) copiedKind.value = null
    }, 1800)
  } catch {
    // Ignore clipboard error.
  }
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      errorText.value = ''
      void refreshInvites()
    }
  },
)
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-modal-pop">
      <div
        v-if="open"
        class="invite-backdrop"
        data-testid="invite-modal-backdrop"
        @click.self="emit('close')"
      >
        <div
          class="invite-modal-card"
          role="dialog"
          aria-modal="true"
          aria-labelledby="invite-modal-title"
          data-testid="invite-modal"
        >
          <header class="invite-head">
            <div class="invite-head-title">
              <UserPlus :size="16" aria-hidden="true" />
              <h2 id="invite-modal-title">{{ copy('邀请成员加入频道', 'Invite members') }}</h2>
            </div>
            <button
              type="button"
              class="invite-close-btn"
              :aria-label="copy('关闭', 'Close')"
              @click="emit('close')"
            >
              <X :size="15" aria-hidden="true" />
            </button>
          </header>

          <p v-if="errorText" class="invite-error" role="alert">{{ errorText }}</p>

          <!-- Generated Invite Display (Link + 6-Digit Code + Local SVG QR) -->
          <section v-if="activeInvite" class="invite-result-card" data-testid="invite-result-card">
            <div class="invite-qr-col">
              <div v-if="qrData" class="invite-qr-frame" data-testid="invite-qr-svg">
                <svg
                  :viewBox="`0 0 ${qrData.viewBoxSize} ${qrData.viewBoxSize}`"
                  width="124"
                  height="124"
                  role="img"
                  :aria-label="copy('邀请二维码', 'Invite QR Code')"
                >
                  <rect width="100%" height="100%" fill="#ffffff" />
                  <path :d="qrData.pathD" fill="#18181b" />
                </svg>
              </div>
              <span class="invite-qr-caption">
                <QrCode :size="11" aria-hidden="true" />
                <span>{{ copy('扫码加入', 'Scan to join') }}</span>
              </span>
            </div>

            <div class="invite-share-col">
              <div class="invite-code-block">
                <span class="invite-field-label">{{ copy('6 位邀请码', '6-digit invite code') }}</span>
                <div class="invite-code-row">
                  <strong class="invite-code-value" data-testid="invite-6digit-code">{{ activeInvite.code }}</strong>
                  <UiButton
                    variant="outline"
                    size="xs"
                    class="invite-inline-btn"
                    data-testid="invite-copy-code-btn"
                    @click="copyText(activeInvite.code, 'code')"
                  >
                    <Check v-if="copiedKind === 'code'" :size="12" aria-hidden="true" />
                    <Copy v-else :size="12" aria-hidden="true" />
                    <span>{{ copiedKind === 'code' ? copy('已复制', 'Copied') : copy('复制', 'Copy') }}</span>
                  </UiButton>
                </div>
              </div>

              <div class="invite-link-block">
                <span class="invite-field-label">{{ copy('邀请链接', 'Invite link') }}</span>
                <div class="invite-link-row">
                  <input
                    :value="inviteLinkUrl"
                    readonly
                    class="invite-link-input"
                    data-testid="invite-link-input"
                  />
                  <UiButton
                    variant="default"
                    size="xs"
                    class="invite-inline-btn"
                    data-testid="invite-copy-link-btn"
                    @click="copyText(inviteLinkUrl, 'link')"
                  >
                    <Check v-if="copiedKind === 'link'" :size="12" aria-hidden="true" />
                    <Link2 v-else :size="12" aria-hidden="true" />
                    <span>{{ copiedKind === 'link' ? copy('已复制', 'Copied') : copy('复制链接', 'Copy link') }}</span>
                  </UiButton>
                </div>
              </div>

              <div class="invite-meta-pills">
                <span class="invite-meta-pill">{{ formatRoleLabel(activeInvite.default_role, isZh) }}</span>
                <span class="invite-meta-pill">
                  {{ copy(`已用 ${activeInvite.uses_count}`, `Used ${activeInvite.uses_count}`) }}
                  <template v-if="activeInvite.max_uses"> / {{ activeInvite.max_uses }}</template>
                </span>
                <span v-if="activeInvite.require_approval" class="invite-meta-pill">
                  <ShieldCheck :size="11" aria-hidden="true" />
                  <span>{{ copy('需审批', 'Approval') }}</span>
                </span>
              </div>
            </div>
          </section>

          <!-- Create New Invite Form -->
          <form class="invite-config-form" data-testid="invite-create-form" @submit.prevent="handleGenerate">
            <div class="invite-grid">
              <div class="invite-field">
                <label class="invite-field-label">{{ copy('有效期', 'Expiry') }}</label>
                <UiSelectField v-model="expiresInHours" :options="expiryOptions" />
              </div>
              <div class="invite-field">
                <label class="invite-field-label">{{ copy('默认角色', 'Default role') }}</label>
                <UiSelectField v-model="defaultRole" :options="roleOptions" />
              </div>
              <div class="invite-field">
                <label class="invite-field-label">{{ copy('最大次数 (0 不限)', 'Max uses (0 = ∞)') }}</label>
                <UiInput v-model="maxUses" type="number" min="0" data-testid="invite-max-uses" />
              </div>
              <div class="invite-field">
                <label class="invite-field-label">{{ copy('备注标签', 'Label') }}</label>
                <UiInput
                  v-model="label"
                  :placeholder="copy('如：新同事入职', 'e.g. Onboarding')"
                  data-testid="invite-label-input"
                />
              </div>
            </div>

            <div class="invite-approval-row">
              <div class="invite-approval-copy">
                <strong>{{ copy('加入需管理员审批', 'Require admin approval') }}</strong>
                <span>{{ copy('开启后，被邀请者提交后需审批通过才可进入。', 'New joiners wait in the admin approval queue.') }}</span>
              </div>
              <UiSwitch v-model="requireApproval" data-testid="invite-approval-toggle" />
            </div>

            <div class="invite-form-actions">
              <UiButton
                type="submit"
                variant="default"
                size="sm"
                class="invite-inline-btn"
                data-testid="invite-generate-btn"
                :disabled="creating"
              >
                <UserPlus :size="14" aria-hidden="true" />
                <span>{{ creating ? copy('生成中…', 'Generating…') : copy('生成新邀请码与二维码', 'Generate invite') }}</span>
              </UiButton>
            </div>
          </form>

          <!-- Active invites list -->
          <section v-if="invites.length > 0" class="invite-history">
            <h3 class="invite-history-title">
              {{ copy('已创建的邀请', 'Recent invites') }} ({{ invites.length }})
            </h3>
            <ul class="invite-history-list">
              <li
                v-for="inv in invites.slice(0, 6)"
                :key="inv.id"
                class="invite-history-row"
                :class="{ 'is-selected': activeInvite?.id === inv.id }"
                @click="activeInvite = inv"
              >
                <code class="invite-history-code">{{ inv.code }}</code>
                <span class="invite-history-meta">
                  {{ inv.label || formatRoleLabel(inv.default_role, isZh) }}{{ copy('，', ', ') }}{{ copy(`已用 ${inv.uses_count}`, `${inv.uses_count} used`) }}{{ copy('，', ', ') }}{{ formatInviteStatusLabel(inv.status, isZh) }}
                </span>
                <button
                  v-if="inv.status === 'active'"
                  type="button"
                  class="invite-revoke-btn"
                  :title="copy('撤销邀请', 'Revoke')"
                  @click.stop="handleRevoke(inv.id)"
                >
                  <Trash2 :size="12" aria-hidden="true" />
                </button>
              </li>
            </ul>
          </section>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.invite-backdrop {
  position: fixed;
  inset: 0;
  z-index: 95;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: color-mix(in srgb, #000000 36%, transparent);
  backdrop-filter: blur(4px);
}

.invite-modal-card {
  width: min(560px, 100%);
  max-height: 88vh;
  overflow-y: auto;
  padding: 18px 20px;
  border-radius: 14px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.invite-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.invite-head-title {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}

.invite-head-title svg {
  flex-shrink: 0;
}

.invite-head-title h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}

.invite-close-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.invite-close-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.invite-error {
  margin: 0;
  padding: 8px 10px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
  font-size: 12px;
}

.invite-result-card {
  display: flex;
  flex-direction: row;
  gap: 16px;
  padding: 14px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.invite-qr-col {
  flex: none;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
}

.invite-qr-frame {
  padding: 6px;
  border-radius: 10px;
  background: #ffffff;
  border: 1px solid var(--border-card);
  line-height: 0;
}

.invite-qr-caption {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
}

.invite-qr-caption svg {
  flex-shrink: 0;
}

.invite-share-col {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.invite-code-block,
.invite-link-block,
.invite-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.invite-field-label {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-secondary);
}

.invite-code-row,
.invite-link-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
}

.invite-code-value {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 22px;
  font-weight: 700;
  letter-spacing: 0.16em;
  color: var(--text-primary);
}

.invite-link-input {
  flex: 1 1 auto;
  min-width: 0;
  height: 30px;
  padding: 0 9px;
  border-radius: 8px;
  border: 1px solid var(--border-input, var(--border-card));
  background: var(--surface-raised);
  color: var(--text-primary);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 11.5px;
}

.invite-meta-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.invite-meta-pill {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 11px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.invite-meta-pill svg {
  flex-shrink: 0;
}

.invite-config-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.invite-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.invite-approval-row {
  display: flex;
  flex-direction: row;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.invite-approval-copy {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 12px;
}

.invite-approval-copy span {
  font-size: 11px;
  color: var(--text-muted);
}

.invite-form-actions {
  display: flex;
  justify-content: flex-end;
}

.invite-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.invite-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.invite-history {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.invite-history-title {
  margin: 0;
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-muted);
  text-transform: uppercase;
  letter-spacing: 0.03em;
}

.invite-history-list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.invite-history-row {
  flex: 0 0 auto;
  flex-shrink: 0;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding: 6px 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 12px;
  cursor: pointer;
}

.invite-history-row.is-selected {
  border-color: var(--accent-primary);
  background: var(--surface-selected);
}

.invite-history-code {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-weight: 600;
  color: var(--text-primary);
}

.invite-history-meta {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-muted);
}

.invite-revoke-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.invite-revoke-btn:hover {
  background: color-mix(in srgb, var(--accent-danger) 14%, transparent);
  color: var(--text-error);
}

@media (max-width: 560px) {
  .invite-result-card {
    flex-direction: column;
    align-items: center;
  }
  .invite-share-col {
    width: 100%;
  }
  .invite-grid {
    grid-template-columns: 1fr;
  }
}
</style>
