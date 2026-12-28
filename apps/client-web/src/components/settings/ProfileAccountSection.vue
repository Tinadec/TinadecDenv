<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Check,
  ChevronDown,
  Copy,
  ImageUp,
  Laptop,
  LogIn,
  LogOut,
  Pencil,
  RefreshCw,
  Shield,
  Sparkles,
  Trash2,
  UserRound,
} from '@lucide/vue'
import { UiButton, UiInput, UiSwitch, UiTextarea } from '@denv/tinadec-ui/ui'
import {
  DenvAvatar,
  DenvAvatarCropper,
  DENV_INKS,
  PICKER_CHARACTER_IDS,
  PICKER_INK_IDS,
  encodeVectorAvatar,
  inkSwatchBackground,
  parseVectorAvatar,
  type DenvCharacterId,
  type DenvInkId,
} from '@denv/chat-kit'
import { issueChannelTicket, login, logout, reconnect } from '../../lib/auth'
import { AVATAR_MAX_BYTES, prepareAvatarFileForUpload } from '../../lib/avatarCompress'
import { activeChannelEntry } from '../../lib/channelRegistry'
import { deviceId, isDesktopClient, officialBaseUrl, session } from '../../lib/client'
import {
  checkDesktopUpdates,
  desktopCloseToTray,
  desktopGlobalShortcut,
  desktopShortcutNotice,
  setDesktopCloseToTrayPref,
  setDesktopGlobalShortcutPref,
} from '../../lib/desktopBridge'
import { usePrefs } from '../../lib/prefs'
import { renameMySession } from '../../lib/p1Api'
import { formatRoleLabel } from '../../lib/labels'
import SecurityP1Card from './SecurityP1Card.vue'
import {
  listAuthSessions,
  patchAuthMeProfile,
  resolveMediaAssetUrl,
  revokeAuthSession,
  revokeOtherAuthSessions,
  uploadMyAvatar,
  type AuthSessionDto,
} from '../../lib/realApi'
import {
  currentAuthUser,
  currentAvatarLocked,
  currentBaseRole,
  setupStatus,
} from '../../lib/sessionBoot'
import { settingsFailed, settingsSaved } from '../../lib/settings'
import { useUserProfile } from '../../lib/userProfile'
import { useWorkspaceStore } from '../../stores/workspace'

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const { userProfile, updateProfile, resetAvatar } = useUserProfile()
const { prefs, setPref } = usePrefs()
const inDesktop = computed(() => isDesktopClient())

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const effectiveUserId = computed(() => workspace.selfUserId || session.userId || '')
const signedIn = computed(() => session.accessToken !== null)
const profileSaving = ref(false)
const profileError = ref('')

const currentHandle = computed(() => {
  const raw =
    currentAuthUser.value?.handle ||
    activeChannelEntry.value?.handle ||
    effectiveUserId.value ||
    'user'
  return raw.startsWith('@') ? raw : `@${raw}`
})

const isOfficialHubHost = computed(
  () =>
    setupStatus.value?.host_mode === 'official_cloud' ||
    setupStatus.value?.host_mode === 'official',
)

const isOfficialMode = computed(
  () =>
    activeChannelEntry.value?.hostMode === 'official' ||
    isOfficialHubHost.value ||
    officialBaseUrl() !== '',
)

const activeChannelName = computed(
  () =>
    activeChannelEntry.value?.name ||
    workspace.channels[0]?.name ||
    (isOfficialHubHost.value
      ? copy('Tinadec 官方云', 'Tinadec Official Cloud')
      : copy('当前频道', 'Current channel')),
)

const serverModeLabel = computed(() => {
  const effectiveOfficial = activeChannelEntry.value
    ? activeChannelEntry.value.hostMode === 'official'
    : isOfficialMode.value
  return effectiveOfficial ? copy('官方云', 'Official') : copy('自托管', 'Self-host')
})

const roleBadgeLabel = computed(() =>
  formatRoleLabel(currentBaseRole.value || 'member', isZh.value),
)
const avatarLocked = computed(
  () => currentAvatarLocked.value || Boolean(setupStatus.value?.avatar_locked),
)
const hideLocalSecurity = computed(
  () =>
    setupStatus.value?.official_auth_mode === 'logto_only' ||
    setupStatus.value?.official_auth_mode === 'github_only' ||
    (Boolean(setupStatus.value?.official_auth_required) && !setupStatus.value?.allow_local_auth) ||
    setupStatus.value?.allow_local_auth === false,
)

// Manual ChannelTicket issuance is only default-open when officialBaseUrl() or official mode is active;
// in pure self-host local-auth mode it stays collapsed inside an advanced disclosure.
const ticketAdvancedOpen = ref(isOfficialMode.value)

// ---- Profile form ----
const displayNameDraft = ref(userProfile.value.displayName)
const bioDraft = ref(userProfile.value.bio)

watch(
  () => userProfile.value.displayName,
  (next) => {
    displayNameDraft.value = next
  },
)
watch(
  () => userProfile.value.bio,
  (next) => {
    bioDraft.value = next
  },
)

type AvatarPickerTab = 'initial' | 'vector' | 'upload'
const parsedInitialVector = parseVectorAvatar(userProfile.value.avatar)
const avatarTab = ref<AvatarPickerTab>(
  parsedInitialVector
    ? 'vector'
    : userProfile.value.avatar.startsWith('/api/v1/media/avatars/') ||
        userProfile.value.avatar.startsWith('data:image/') ||
        userProfile.value.avatar.startsWith('http')
      ? 'upload'
      : 'initial',
)
const selectedShape = ref<DenvCharacterId>(parsedInitialVector?.shape ?? 'whale')
const selectedInk = ref<DenvInkId>(
  (parsedInitialVector?.color as DenvInkId | undefined) && DENV_INKS[parsedInitialVector!.color as DenvInkId]
    ? (parsedInitialVector!.color as DenvInkId)
    : 'indigo',
)
const avatarPickerOpen = ref(false)
const avatarCropperOpen = ref(false)
const avatarUploading = ref(false)
const cropperInitialFile = ref<File | null>(null)
const fileInputRef = ref<HTMLInputElement | null>(null)
const resolvedAvatarSrc = computed(() => resolveMediaAssetUrl(userProfile.value.avatar))

async function persistProfilePatch(payload: {
  display_name?: string
  avatar_url?: string
  status_text?: string
}): Promise<boolean> {
  if (!signedIn.value) {
    if (payload.display_name !== undefined) {
      updateProfile({ displayName: payload.display_name })
    }
    if (payload.avatar_url !== undefined) {
      updateProfile({ avatar: payload.avatar_url })
    }
    if (payload.status_text !== undefined) {
      updateProfile({ bio: payload.status_text })
    }
    workspace.applySelfProfileSync({
      id: effectiveUserId.value,
      display_name: payload.display_name ?? userProfile.value.displayName,
      avatar_url: payload.avatar_url ?? userProfile.value.avatar,
      status_text: payload.status_text ?? userProfile.value.bio,
    })
    settingsSaved(t('settings.profileSaved'))
    return true
  }

  profileSaving.value = true
  profileError.value = ''
  try {
    const res = await patchAuthMeProfile(payload)
    const user = res.user
    const nextDisplayName = user.display_name || payload.display_name || userProfile.value.displayName
    const nextAvatar = user.avatar_url ?? payload.avatar_url ?? ''
    const nextStatus =
      typeof user.status_text === 'string'
        ? user.status_text
        : payload.status_text !== undefined
          ? payload.status_text
          : userProfile.value.bio
    updateProfile({
      displayName: nextDisplayName,
      avatar: nextAvatar,
      bio: nextStatus,
    })
    workspace.applySelfProfileSync({
      id: user.id || effectiveUserId.value,
      handle: user.handle,
      display_name: nextDisplayName,
      avatar_url: nextAvatar,
      status_text: nextStatus,
    })
    settingsSaved(t('settings.profileSaved'))
    return true
  } catch (err: unknown) {
    profileError.value = err instanceof Error ? err.message : String(err)
    settingsFailed(err)
    return false
  } finally {
    profileSaving.value = false
  }
}

function selectAvatarTab(tab: AvatarPickerTab): void {
  avatarTab.value = tab
  if (tab === 'initial') {
    resetAvatar()
    void persistProfilePatch({ avatar_url: '' })
  } else if (tab === 'vector') {
    void applyVectorAvatar(selectedShape.value, selectedInk.value)
  }
}

async function applyVectorAvatar(shape: DenvCharacterId, ink: DenvInkId): Promise<void> {
  selectedShape.value = shape
  selectedInk.value = ink
  const encoded = encodeVectorAvatar(shape, ink)
  await persistProfilePatch({ avatar_url: encoded })
}

function triggerAvatarUpload(): void {
  cropperInitialFile.value = null
  avatarCropperOpen.value = true
}

function onAvatarFileSelected(event: Event): void {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  cropperInitialFile.value = file
  avatarTab.value = 'upload'
  avatarCropperOpen.value = true
}

async function handleCroppedAvatarConfirm(blob: Blob, mimeType: string): Promise<void> {
  if (avatarUploading.value) return
  avatarUploading.value = true
  profileError.value = ''
  try {
    const rawFile = new File([blob], 'avatar.webp', { type: mimeType || blob.type || 'image/webp' })
    const maxBytes = setupStatus.value?.avatar_max_bytes && setupStatus.value.avatar_max_bytes > 0
      ? setupStatus.value.avatar_max_bytes
      : AVATAR_MAX_BYTES
    const prepared = await prepareAvatarFileForUpload(rawFile, { maxBytes, isZh: isZh.value })
    const uploadBlob: Blob = prepared.file
    const uploadMime = prepared.file.type || mimeType

    if (!signedIn.value) {
      const dataUrl = await new Promise<string>((resolve, reject) => {
        const reader = new FileReader()
        reader.onload = () => resolve(String(reader.result || ''))
        reader.onerror = () => reject(new Error(copy('读取图片失败', 'Failed to read image')))
        reader.readAsDataURL(uploadBlob)
      })
      avatarTab.value = 'upload'
      updateProfile({ avatar: dataUrl })
      workspace.applySelfProfileSync({
        id: effectiveUserId.value,
        avatar_url: dataUrl,
      })
      avatarCropperOpen.value = false
      cropperInitialFile.value = null
      settingsSaved(t('settings.profileSaved'))
      return
    }

    const res = await uploadMyAvatar(uploadBlob, uploadMime)
    const nextAvatar = res.avatar_url || res.user?.avatar_url || ''
    const nextDisplayName = res.user?.display_name || userProfile.value.displayName
    const nextStatus =
      typeof res.user?.status_text === 'string' ? res.user.status_text : userProfile.value.bio
    avatarTab.value = 'upload'
    updateProfile({
      displayName: nextDisplayName,
      avatar: nextAvatar,
      bio: nextStatus,
    })
    workspace.applySelfProfileSync({
      id: res.user?.id || effectiveUserId.value,
      handle: res.user?.handle,
      display_name: nextDisplayName,
      avatar_url: nextAvatar,
      status_text: nextStatus,
    })
    avatarCropperOpen.value = false
    cropperInitialFile.value = null
    settingsSaved(t('settings.profileSaved'))
  } catch (err: unknown) {
    profileError.value = err instanceof Error ? err.message : String(err)
    settingsFailed(err)
  } finally {
    avatarUploading.value = false
  }
}

function handleCropperCancel(): void {
  avatarCropperOpen.value = false
  cropperInitialFile.value = null
}

function handleCropperError(message: string): void {
  profileError.value = message
  settingsFailed(message)
}

async function saveProfile(): Promise<void> {
  if (profileSaving.value) return
  const trimmedName = displayNameDraft.value.trim()
  if (!trimmedName) {
    profileError.value = copy('显示名称不能为空', 'Display name cannot be empty')
    settingsFailed(profileError.value)
    return
  }
  const trimmedBio = bioDraft.value.trim()
  await persistProfilePatch({
    display_name: trimmedName,
    status_text: trimmedBio,
    ...(avatarLocked.value ? {} : { avatar_url: userProfile.value.avatar }),
  })
}

// ---- Account & Session ----
const identifier = ref('')
const password = ref('')
const ticketChannelId = ref(session.channelId ?? '')
const authBusy = ref(false)
const copiedDevice = ref(false)

async function submitLogin(): Promise<void> {
  if (!identifier.value.trim() || authBusy.value) return
  authBusy.value = true
  try {
    await login(identifier.value.trim(), password.value)
    password.value = ''
    settingsSaved(t('settings.loginOk'))
  } catch (err: unknown) {
    settingsFailed(err)
  } finally {
    authBusy.value = false
  }
}

async function submitTicket(): Promise<void> {
  const channelId = ticketChannelId.value.trim()
  if (channelId === '' || authBusy.value) return
  authBusy.value = true
  try {
    await issueChannelTicket(channelId)
    await reconnect()
    settingsSaved(t('settings.ticketOk'))
  } catch (err: unknown) {
    settingsFailed(err)
  } finally {
    authBusy.value = false
  }
}

async function submitLogout(): Promise<void> {
  if (authBusy.value) return
  authBusy.value = true
  try {
    await logout()
    settingsSaved(t('settings.logoutOk'))
  } catch (err: unknown) {
    settingsFailed(err)
  } finally {
    authBusy.value = false
  }
}

async function copyDeviceId(): Promise<void> {
  try {
    await navigator.clipboard.writeText(deviceId())
    copiedDevice.value = true
    settingsSaved(t('settings.copied'))
    setTimeout(() => {
      copiedDevice.value = false
    }, 1600)
  } catch {
    settingsFailed(t('settings.copyFailed'))
  }
}

// ---- Pillar 7.1: Logged-In Devices & Sessions Management ----
const authSessions = ref<AuthSessionDto[]>([])
const currentSessionId = ref('')
const sessionsLoading = ref(false)
const sessionsError = ref('')
const revokingSessionId = ref<string | null>(null)
const revokingOthers = ref(false)
const shortcutDraft = ref(desktopGlobalShortcut.value)

function formatSessionDeviceLabel(item: AuthSessionDto): string {
  const rawName = (item.device_name || '').trim()
  const ua = ((item as unknown as { user_agent?: string }).user_agent || '').trim()
  if (rawName && rawName !== 'TinadecDenv Web' && rawName !== 'Web Browser') return rawName
  if (ua) {
    const l = ua.toLowerCase()
    const br = l.includes('edga') || l.includes('edgios') || l.includes('edg/')
      ? 'Edge'
      : (l.includes('crios') || l.includes('chrome/')) && !l.includes('opr/')
        ? 'Chrome'
        : l.includes('fxios') || l.includes('firefox/')
          ? 'Firefox'
          : l.includes('safari/') && !l.includes('chrome/')
            ? 'Safari'
            : l.includes('micromessenger')
              ? 'WeChat'
              : 'Browser'
    if (l.includes('iphone')) return `iPhone · ${br}`
    if (l.includes('ipad')) return `iPad · ${br}`
    if (l.includes('android') && l.includes('mobile')) return `Android 手机 · ${br}`
    if (l.includes('android')) return `Android 平板 · ${br}`
    if (l.includes('windows nt')) return `Windows · ${br}`
    if (l.includes('macintosh') || l.includes('mac os x')) return `macOS · ${br}`
    if (l.includes('linux')) return `Linux · ${br}`
  }
  return rawName || item.client_kind || 'TinadecDenv Client'
}

async function loadSessions(): Promise<void> {
  if (!signedIn.value) {
    authSessions.value = []
    return
  }
  sessionsLoading.value = true
  sessionsError.value = ''
  try {
    const res = await listAuthSessions()
    currentSessionId.value = res.current_session_id ?? ''
    authSessions.value = res.sessions ?? res.items ?? []
  } catch (err: unknown) {
    sessionsError.value = err instanceof Error ? err.message : String(err)
  } finally {
    sessionsLoading.value = false
  }
}

async function handleRenameSession(item: AuthSessionDto): Promise<void> {
  const sid = item.id || item.session_id || ''
  if (!sid || typeof window === 'undefined') return
  const currentLabel = formatSessionDeviceLabel(item)
  const next = window.prompt(copy('输入新的设备备注名称：', 'Enter a new device label:'), currentLabel)
  if (next === null) return
  const trimmed = next.trim()
  if (!trimmed || trimmed === currentLabel) return
  sessionsError.value = ''
  try {
    await renameMySession(sid, trimmed)
    item.device_name = trimmed
    settingsSaved(copy('设备名称已更新', 'Device renamed'))
  } catch (err: unknown) {
    sessionsError.value = err instanceof Error ? err.message : String(err)
    settingsFailed(err)
  }
}

async function handleRevokeSession(sid: string): Promise<void> {
  if (!sid || revokingSessionId.value) return
  if (typeof window !== 'undefined' && !window.confirm(copy('确认吊销该设备会话？该设备将被立即退出登录。', 'Revoke this device session? It will be signed out immediately.'))) return
  revokingSessionId.value = sid
  sessionsError.value = ''
  try {
    await revokeAuthSession(sid)
    authSessions.value = authSessions.value.filter((s) => (s.id || s.session_id) !== sid)
    settingsSaved(copy('已吊销该设备会话', 'Session revoked'))
  } catch (err: unknown) {
    sessionsError.value = err instanceof Error ? err.message : String(err)
    settingsFailed(err)
  } finally {
    revokingSessionId.value = null
  }
}

async function handleRevokeOtherSessions(): Promise<void> {
  if (revokingOthers.value) return
  if (typeof window !== 'undefined' && !window.confirm(copy('确认退出除当前设备外的所有其他设备？', 'Sign out all other devices except this one?'))) return
  revokingOthers.value = true
  sessionsError.value = ''
  try {
    const res = await revokeOtherAuthSessions()
    await loadSessions()
    settingsSaved(
      copy(`已退出其他 ${res.revoked_count ?? 0} 台设备`, `Revoked ${res.revoked_count ?? 0} other session(s)`),
    )
  } catch (err: unknown) {
    sessionsError.value = err instanceof Error ? err.message : String(err)
    settingsFailed(err)
  } finally {
    revokingOthers.value = false
  }
}

async function saveGlobalShortcut(): Promise<void> {
  const res = await setDesktopGlobalShortcutPref(shortcutDraft.value)
  if (res.ok) {
    settingsSaved(copy('全局快捷键已更新', 'Global shortcut updated'))
  }
}

function formatSessionTime(ts?: number): string {
  if (!ts) return '—'
  try {
    return new Date(ts).toLocaleString(locale.value || 'zh-CN')
  } catch {
    return '—'
  }
}

onMounted(() => {
  if (signedIn.value) {
    void loadSessions()
  }
})
</script>

<template>
  <section class="profile-section" data-testid="settings-account">
    <div class="settings-section-head">
      <h2>{{ t('settings.section.account') }}</h2>
      <p>{{ t('settings.sectionDesc.account') }}</p>
    </div>

    <!-- Card 1: Personal Identity Hero + Editable Profile -->
    <div class="settings-card">
      <div class="profile-hero">
        <div class="profile-hero-avatar">
          <DenvAvatar
            :id="effectiveUserId"
            :name="displayNameDraft || userProfile.displayName"
            :avatar="resolvedAvatarSrc"
            kind="user"
            rounded="circle"
            :size="64"
            :alt="displayNameDraft || userProfile.displayName"
          />
        </div>
        <div class="profile-hero-meta">
          <div class="profile-hero-name-row">
            <h3 class="profile-hero-name">{{ userProfile.displayName }}</h3>
            <span class="settings-pill" data-testid="settings-profile-handle">{{ currentHandle }}</span>
            <span class="settings-pill settings-pill--ok" data-testid="settings-role-badge">
              {{ roleBadgeLabel }}
            </span>
            <span class="settings-pill" data-testid="settings-server-mode-pill">
              {{ activeChannelName }}{{ isZh ? `（${serverModeLabel}）` : ` (${serverModeLabel})` }}
            </span>
          </div>
          <p class="profile-hero-bio">
            {{ userProfile.bio || t('settings.bioPlaceholder') }}
          </p>
        </div>
        <span
          v-if="avatarLocked"
          class="settings-pill"
          data-testid="settings-avatar-github-managed"
        >
          {{ copy('头像由 GitHub 自动同步', 'Avatar synced from GitHub') }}
        </span>
        <UiButton
          v-else
          variant="outline"
          size="sm"
          data-testid="settings-avatar-customize-toggle"
          @click="avatarPickerOpen = !avatarPickerOpen"
        >
          <Sparkles :size="14" />
          {{ t('settings.avatarCustomize') }}
        </UiButton>
      </div>

      <!-- Collapsible DS-Bot Vector & Custom Photo Avatar Customizer -->
      <div v-if="!avatarLocked && avatarPickerOpen" class="avatar-customizer" data-testid="settings-avatar-picker">
        <div class="settings-segmented settings-segmented--inline" role="tablist">
          <button
            type="button"
            role="tab"
            :aria-selected="avatarTab === 'initial'"
            class="settings-segment-btn"
            :class="{ active: avatarTab === 'initial' }"
            data-testid="avatar-mode-initial"
            @click="selectAvatarTab('initial')"
          >
            <UserRound :size="13" aria-hidden="true" />
            <span>{{ t('settings.avatarModeInitial') }}</span>
          </button>
          <button
            type="button"
            role="tab"
            :aria-selected="avatarTab === 'vector'"
            class="settings-segment-btn"
            :class="{ active: avatarTab === 'vector' }"
            data-testid="avatar-mode-vector"
            @click="selectAvatarTab('vector')"
          >
            <Sparkles :size="13" aria-hidden="true" />
            <span>{{ t('settings.avatarModeVector') }}</span>
          </button>
          <button
            type="button"
            role="tab"
            :aria-selected="avatarTab === 'upload'"
            class="settings-segment-btn"
            :class="{ active: avatarTab === 'upload' }"
            data-testid="avatar-mode-upload"
            @click="avatarTab = 'upload'"
          >
            <ImageUp :size="13" aria-hidden="true" />
            <span>{{ t('settings.avatarModeUpload') }}</span>
          </button>
        </div>

        <div v-if="avatarTab === 'vector'" class="avatar-vector-panel">
          <span class="settings-field-label">{{ t('settings.avatarCharacterLabel') }}</span>
          <div class="avatar-shape-grid" data-testid="avatar-shape-grid">
            <button
              v-for="shapeId in PICKER_CHARACTER_IDS"
              :key="shapeId"
              type="button"
              class="avatar-shape-btn"
              :class="{ active: selectedShape === shapeId }"
              :aria-pressed="selectedShape === shapeId"
              :data-testid="`avatar-shape-${shapeId}`"
              @click="applyVectorAvatar(shapeId, selectedInk)"
            >
              <DenvAvatar :shape="shapeId" :color="selectedInk" :size="32" />
            </button>
          </div>

          <span class="settings-field-label">{{ t('settings.avatarInkLabel') }}</span>
          <div class="avatar-ink-row" data-testid="avatar-ink-row">
            <button
              v-for="inkId in PICKER_INK_IDS"
              :key="inkId"
              type="button"
              class="avatar-ink-swatch"
              :class="{ active: selectedInk === inkId }"
              :aria-pressed="selectedInk === inkId"
              :title="DENV_INKS[inkId].label"
              :style="{ background: inkSwatchBackground(inkId) }"
              :data-testid="`avatar-ink-${inkId}`"
              @click="applyVectorAvatar(selectedShape, inkId)"
            >
              <Check v-if="selectedInk === inkId" :size="12" class="avatar-ink-check" />
            </button>
          </div>
        </div>

        <div v-else-if="avatarTab === 'upload'" class="avatar-upload-panel">
          <input
            ref="fileInputRef"
            type="file"
            accept="image/png,image/jpeg,image/webp,image/gif"
            class="sr-only"
            data-testid="settings-avatar-file"
            @change="onAvatarFileSelected"
          />
          <div class="avatar-upload-actions">
            <UiButton
              variant="outline"
              size="sm"
              :disabled="avatarUploading"
              data-testid="settings-avatar-crop-open-btn"
              @click="triggerAvatarUpload"
            >
              <ImageUp :size="14" />
              {{ avatarUploading ? copy('上传中…', 'Uploading…') : t('settings.avatarUploadBtn') }}
            </UiButton>
            <UiButton v-if="userProfile.avatar" variant="ghost" size="sm" @click="selectAvatarTab('initial')">
              {{ t('settings.avatarReset') }}
            </UiButton>
          </div>
          <span class="settings-field-hint">
            {{
              copy(
                '支持裁剪 256×256 高清圆形头像（PNG/JPEG/WebP，≤ 200 KB，超限自动压缩），服务端安全重编码并同步至全频道。',
                'Crop a 256×256 circular avatar (PNG/JPEG/WebP, ≤ 200 KB, auto-compressed). Safely re-encoded and synced across all channels.',
              )
            }}
          </span>

          <DenvAvatarCropper
            v-if="avatarCropperOpen"
            :open="avatarCropperOpen"
            :initial-file="cropperInitialFile"
            :initial-src="resolvedAvatarSrc || null"
            :output-size="256"
            :busy="avatarUploading"
            :locale="locale"
            data-testid="settings-avatar-cropper"
            @confirm="handleCroppedAvatarConfirm"
            @cancel="handleCropperCancel"
            @error="handleCropperError"
          />
        </div>
      </div>

      <div class="settings-divider" />

      <div class="settings-field-grid">
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-profile-name">
            {{ t('settings.displayName') }}
          </label>
          <UiInput
            id="denv-profile-name"
            v-model="displayNameDraft"
            data-testid="settings-profile-name"
            :placeholder="t('settings.displayNamePlaceholder')"
            @keydown.enter="saveProfile"
          />
        </div>

        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-profile-bio">
            {{ t('settings.bio') }}
          </label>
          <UiTextarea
            id="denv-profile-bio"
            v-model="bioDraft"
            :rows="2"
            data-testid="settings-profile-bio"
            :placeholder="t('settings.bioPlaceholder')"
          />
        </div>
      </div>

      <p v-if="profileError" class="profile-error-banner" role="alert" data-testid="settings-profile-error">
        {{ profileError }}
      </p>

      <div class="settings-actions">
        <UiButton
          size="sm"
          :disabled="profileSaving"
          data-testid="settings-profile-save"
          @click="saveProfile"
        >
          {{ profileSaving ? copy('保存中…', 'Saving…') : t('settings.save') }}
        </UiButton>
      </div>
    </div>

    <!-- Card 2: Account & Active Session -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.sessionCardTitle') }}</h3>
          <p>{{ t('settings.sessionCardDesc') }}</p>
        </div>
        <UiButton
          v-if="signedIn"
          variant="outline"
          size="sm"
          :disabled="authBusy"
          data-testid="settings-logout-btn"
          @click="submitLogout"
        >
          <LogOut :size="14" />
          {{ t('settings.logout') }}
        </UiButton>
      </div>

      <dl class="settings-facts-grid">
        <div class="settings-fact-cell">
          <dt>{{ t('settings.userId') }}</dt>
          <dd data-testid="settings-user-id">{{ session.userId ?? '—' }}</dd>
        </div>
        <div class="settings-fact-cell">
          <dt>{{ t('settings.channelId') }}</dt>
          <dd data-testid="settings-channel-id">{{ session.channelId ?? workspace.activeChannelId ?? '—' }}</dd>
        </div>
        <div class="settings-fact-cell settings-fact-cell--copyable">
          <dt>{{ t('settings.deviceId') }}</dt>
          <dd class="fact-copy-row">
            <span class="fact-copy-value" data-testid="settings-device-id">{{ deviceId() }}</span>
            <UiButton variant="ghost" size="xs" :title="t('settings.copy')" @click="copyDeviceId">
              <Check v-if="copiedDevice" :size="12" />
              <Copy v-else :size="12" />
            </UiButton>
          </dd>
        </div>
      </dl>

      <div class="settings-divider" />

      <div v-if="!signedIn" class="settings-field-grid">
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-login-id">{{ t('settings.identifier') }}</label>
          <UiInput
            id="denv-login-id"
            v-model="identifier"
            data-testid="settings-login-identifier"
            :placeholder="t('settings.identifier')"
          />
        </div>
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-login-pw">{{ t('settings.password') }}</label>
          <UiInput
            id="denv-login-pw"
            v-model="password"
            type="password"
            data-testid="settings-login-password"
            :placeholder="t('settings.password')"
            @keydown.enter="submitLogin"
          />
        </div>
        <div class="settings-actions">
          <UiButton :disabled="authBusy" size="sm" data-testid="settings-login-btn" @click="submitLogin">
            <LogIn :size="14" />
            {{ t('settings.login') }}
          </UiButton>
        </div>
      </div>

      <div v-else class="settings-field-grid">
        <div class="settings-field-col">
          <button
            v-if="!isOfficialMode"
            type="button"
            class="ticket-advanced-toggle"
            data-testid="settings-ticket-advanced-toggle"
            :aria-expanded="ticketAdvancedOpen"
            @click="ticketAdvancedOpen = !ticketAdvancedOpen"
          >
            <ChevronDown :size="13" :class="{ 'is-open': ticketAdvancedOpen }" aria-hidden="true" />
            <span>{{ copy('高级：手动签发 ChannelTicket（仅官方云/跨节点调试）', 'Advanced: Manual ChannelTicket (Official / Debug)') }}</span>
          </button>

          <template v-if="isOfficialMode || ticketAdvancedOpen">
            <label class="settings-field-label" for="denv-ticket-channel">
              {{ t('settings.sessionReconnectTitle') }}
            </label>
            <span class="settings-field-hint">{{ t('settings.sessionReconnectDesc') }}</span>
            <div class="ticket-row">
              <UiInput
                id="denv-ticket-channel"
                v-model="ticketChannelId"
                data-testid="settings-ticket-channel"
                placeholder="chn_default"
              />
              <UiButton
                variant="outline"
                size="sm"
                :disabled="authBusy"
                data-testid="settings-ticket-btn"
                @click="submitTicket"
              >
                <RefreshCw :size="13" />
                {{ t('settings.issueTicket') }}
              </UiButton>
            </div>
          </template>
        </div>
      </div>
    </div>
    <!-- Card 3: Logged-In Devices & Revocable Sessions (Pillar 7.1) -->
    <div v-if="signedIn" class="settings-card" data-testid="settings-sessions-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ copy('已登录设备与会话', 'Logged-in Devices & Sessions') }}</h3>
          <p>
            {{
              copy(
                '吊销任意设备后将立即断开其 REST、WebSocket 与 OfficeBridge SSE 连接。',
                'Revoking a session immediately terminates its REST, WebSocket, and SSE access.',
              )
            }}
          </p>
        </div>
        <div class="session-head-actions">
          <UiButton
            variant="outline"
            size="xs"
            :disabled="sessionsLoading"
            data-testid="settings-sessions-refresh"
            @click="loadSessions"
          >
            <RefreshCw :size="12" />
            <span>{{ copy('刷新', 'Refresh') }}</span>
          </UiButton>
          <UiButton
            variant="outline"
            size="xs"
            :disabled="revokingOthers || authSessions.length <= 1"
            data-testid="settings-sessions-revoke-others"
            @click="handleRevokeOtherSessions"
          >
            <Shield :size="12" />
            <span>{{ copy('退出其他设备', 'Sign out other devices') }}</span>
          </UiButton>
        </div>
      </div>

      <p v-if="sessionsError" class="profile-error-banner" role="alert">{{ sessionsError }}</p>

      <div class="sessions-list" data-testid="settings-sessions-list">
        <div v-if="sessionsLoading && authSessions.length === 0" class="settings-field-hint">
          {{ copy('正在加载活跃会话…', 'Loading active sessions…') }}
        </div>
        <div v-else-if="authSessions.length === 0" class="settings-field-hint">
          {{ copy('暂无其他活跃设备记录。', 'No active sessions found.') }}
        </div>
        <div
          v-for="item in authSessions"
          :key="item.id || item.session_id"
          class="session-row"
          :data-testid="`settings-session-row-${item.id || item.session_id}`"
        >
          <Laptop :size="15" class="session-row-icon" aria-hidden="true" />
          <div class="session-row-meta">
            <div class="session-row-title-line">
              <strong>{{ formatSessionDeviceLabel(item) }}</strong>
              <span
                v-if="item.is_current || item.current || (currentSessionId && item.id === currentSessionId)"
                class="settings-pill settings-pill--ok"
              >
                {{ copy('当前设备', 'Current') }}
              </span>
            </div>
            <span class="settings-field-hint">
              {{ item.ip_addr || item.ip_address || '—' }}{{ isZh ? '，最近活跃：' : ', Last active: ' }}{{ formatSessionTime(item.last_seen_at || item.created_at) }}
            </span>
          </div>
          <div class="session-row-actions">
            <UiButton
              variant="ghost"
              size="xs"
              :title="copy('重命名设备', 'Rename device')"
              :data-testid="`settings-session-rename-${item.id || item.session_id}`"
              @click="handleRenameSession(item)"
            >
              <Pencil :size="12" />
              <span>{{ copy('重命名', 'Rename') }}</span>
            </UiButton>
            <UiButton
              v-if="!(item.is_current || item.current || (currentSessionId && item.id === currentSessionId))"
              variant="ghost"
              size="xs"
              :disabled="revokingSessionId === (item.id || item.session_id)"
              :data-testid="`settings-session-revoke-${item.id || item.session_id}`"
              @click="handleRevokeSession(item.id || item.session_id || '')"
            >
              <Trash2 :size="12" />
              <span>{{ copy('吊销', 'Revoke') }}</span>
            </UiButton>
          </div>
        </div>
      </div>
    </div>

    <SecurityP1Card v-if="signedIn" :hide-password="hideLocalSecurity" />

    <!-- Card 4: Link Previews & Desktop Native Shell Controls -->
    <div class="settings-card" data-testid="settings-desktop-privacy-card">
      <div class="settings-switch-row">
        <div>
          <span class="settings-field-label">{{ copy('启用消息链接预览卡片', 'Enable Link Preview Cards') }}</span>
          <span class="settings-field-hint">
            {{ copy('所有缩略图均经服务端安全代理与去 EXIF 处理，可随时关闭。', 'All thumbnails are safely proxied with EXIF stripped.') }}
          </span>
        </div>
        <UiSwitch
          :model-value="prefs.linkPreviewEnabled"
          data-testid="settings-link-preview-switch"
          @update:model-value="(val) => setPref('linkPreviewEnabled', Boolean(val))"
        />
      </div>

      <template v-if="inDesktop">
        <div class="settings-divider" />
        <div class="settings-switch-row">
          <div>
            <span class="settings-field-label">{{ copy('关闭窗口时最小化到系统托盘', 'Minimize to System Tray on Close') }}</span>
            <span class="settings-field-hint">
              {{ copy('保持后台消息提醒与桌面角标在线，可在托盘菜单彻底退出。', 'Keep notifications active in background; quit anytime from tray.') }}
            </span>
          </div>
          <UiSwitch
            :model-value="desktopCloseToTray"
            data-testid="settings-close-to-tray-switch"
            @update:model-value="(val) => void setDesktopCloseToTrayPref(Boolean(val))"
          />
        </div>

        <div class="settings-divider" />
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-global-shortcut">
            {{ copy('全局唤起快捷键', 'Global Show/Hide Shortcut') }}
          </label>
          <div class="ticket-row">
            <UiInput
              id="denv-global-shortcut"
              v-model="shortcutDraft"
              placeholder="CommandOrControl+Shift+D"
              data-testid="settings-global-shortcut-input"
            />
            <UiButton variant="outline" size="sm" data-testid="settings-global-shortcut-save" @click="saveGlobalShortcut">
              <span>{{ copy('应用快捷键', 'Apply') }}</span>
            </UiButton>
            <UiButton variant="outline" size="sm" data-testid="settings-check-desktop-updates" @click="checkDesktopUpdates">
              <RefreshCw :size="13" />
              <span>{{ copy('检查更新', 'Check updates') }}</span>
            </UiButton>
          </div>
          <span v-if="desktopShortcutNotice" class="settings-field-hint">{{ desktopShortcutNotice }}</span>
        </div>
      </template>
    </div>
  </section>
</template>

<style scoped>
.profile-hero {
  display: flex;
  align-items: center;
  gap: 16px;
  flex-wrap: wrap;
}

.profile-hero-avatar {
  flex: none;
}

.profile-hero-meta {
  flex: 1 1 200px;
  min-width: 0;
}

.profile-hero-name-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.profile-hero-name {
  margin: 0;
  font-size: 16px;
  font-weight: 700;
  color: var(--text-primary);
}

.profile-hero-bio {
  margin: 4px 0 0;
  font-size: 12.5px;
  color: var(--text-secondary);
  line-height: 1.45;
}

.avatar-customizer {
  margin-top: 14px;
  padding: 14px;
  border-radius: 9px;
  border: 1px solid var(--border-muted);
  background: var(--surface-section);
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.avatar-vector-panel {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.avatar-shape-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(44px, 1fr));
  gap: 6px;
}

.avatar-shape-btn {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 44px;
  height: 44px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  cursor: pointer;
  transition: border-color 120ms ease, background-color 120ms ease, transform 120ms ease;
}

.avatar-shape-btn:hover {
  background: var(--surface-hover);
  border-color: var(--border-default);
}

.avatar-shape-btn.active {
  border-color: var(--accent-primary);
  background: var(--surface-selected);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--accent-primary) 28%, transparent);
}

.avatar-ink-row {
  display: flex;
  flex-wrap: wrap;
  gap: 7px;
}

.avatar-ink-swatch {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border-radius: 999px;
  border: 2px solid transparent;
  cursor: pointer;
  transition: transform 120ms ease, box-shadow 120ms ease;
}

.avatar-ink-swatch:hover {
  transform: scale(1.08);
}

.avatar-ink-swatch.active {
  border-color: var(--bg-primary);
  box-shadow: 0 0 0 2px var(--accent-primary);
}

.avatar-ink-check {
  color: #ffffff;
  filter: drop-shadow(0 1px 1px rgba(0, 0, 0, 0.35));
}

.avatar-upload-panel {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.avatar-upload-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.fact-copy-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.fact-copy-value {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.ticket-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.ticket-row > :first-child {
  flex: 1 1 200px;
}

.profile-error-banner {
  margin: 10px 0 0;
  padding: 8px 10px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
  font-size: 12px;
}

.ticket-advanced-toggle {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  align-self: flex-start;
  padding: 4px 8px;
  border: 1px solid var(--border-card);
  border-radius: 7px;
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  white-space: nowrap;
  cursor: pointer;
}

.ticket-advanced-toggle svg {
  flex-shrink: 0;
  transition: transform 140ms ease;
}

.ticket-advanced-toggle svg.is-open {
  transform: rotate(180deg);
}

.session-head-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.sessions-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 10px;
}

.session-row {
  display: flex;
  flex-direction: row;
  align-items: center;
  gap: 10px;
  padding: 9px 11px;
  border-radius: 9px;
  border: 1px solid var(--border-muted);
  background: var(--surface-section);
}

.session-row-icon {
  flex-shrink: 0;
  color: var(--text-secondary);
}

.session-row-meta {
  flex: 1 1 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.session-row-title-line {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  font-size: 12.5px;
}

.session-row-actions {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.settings-switch-row {
  display: flex;
  flex-direction: row;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}
</style>
