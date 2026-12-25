<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Check,
  ChevronRight,
  ContactRound,
  House,
  ImagePlus,
  Inbox,
  Kanban,
  LogOut,
  Plus,
  Settings,
} from '@lucide/vue'
import {
  UiBadge,
  UiSeparator,
} from '@denv/tinadec-ui/ui'
import { DenvAvatar } from '@denv/chat-kit'
import AvatarUrlEditor from './settings/AvatarUrlEditor.vue'
import ChannelManageModal from './ChannelManageModal.vue'
import { useShellLayout } from '../composables/useShellLayout'
import { logout } from '../lib/auth'
import {
  formatBadgeCount,
  spaceUnreadSummary,
} from '../lib/chrome'
import { activeChannelEntry } from '../lib/channelRegistry'
import { adapterStatus, session } from '../lib/client'
import { homeBadgeCount } from '../lib/home'
import { formatRoleLabel } from '../lib/labels'
import { resolveMediaAssetUrl } from '../lib/realApi'
import { currentAuthUser, currentBaseRole } from '../lib/sessionBoot'
import { hasClientUpdateBadge } from '../lib/updateReminder'
import { useUserProfile } from '../lib/userProfile'
import { useWorkspaceStore } from '../stores/workspace'

export type PresenceStatus = 'online' | 'busy' | 'away' | 'invisible'

const PRESENCE_STORAGE_KEY = 'denv_presence_status_v1'

function loadPresence(): PresenceStatus {
  if (typeof window === 'undefined') return 'online'
  try {
    const raw = window.localStorage.getItem(PRESENCE_STORAGE_KEY)
    if (raw === 'online' || raw === 'busy' || raw === 'away' || raw === 'invisible') {
      return raw
    }
  } catch {
    // Ignore storage read errors.
  }
  return 'online'
}

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const shell = useShellLayout()
const { userProfile } = useUserProfile()

const emit = defineEmits<{
  (event: 'open-settings'): void
  (event: 'open-join-channel'): void
}>()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
function copy(zh: string, en: string): string {
  return isZh.value ? zh : en
}

const unreadCount = computed(() => homeBadgeCount.value)
const connected = computed(() => adapterStatus.value === 'ws_connected')
const presenceStatus = ref<PresenceStatus>(loadPresence())
const signingOut = ref(false)
const signOutNotice = ref('')

const PRESENCE_OPTIONS = computed<Array<{ value: PresenceStatus; label: string; dotClass: string }>>(() => [
  { value: 'online', label: copy('在线', 'Online'), dotClass: 'is-online' },
  { value: 'busy', label: copy('忙碌', 'Busy'), dotClass: 'is-busy' },
  { value: 'away', label: copy('离开', 'Away'), dotClass: 'is-away' },
  { value: 'invisible', label: copy('隐身', 'Invisible'), dotClass: 'is-invisible' },
])

const effectivePresence = computed<PresenceStatus>(() =>
  !connected.value && presenceStatus.value === 'online' ? 'online' : presenceStatus.value,
)

const currentPresenceMeta = computed(
  () => PRESENCE_OPTIONS.value.find((opt) => opt.value === effectivePresence.value) ?? PRESENCE_OPTIONS.value[0]!,
)

function setPresence(status: PresenceStatus): void {
  presenceStatus.value = status
  try {
    if (typeof window !== 'undefined') {
      window.localStorage.setItem(PRESENCE_STORAGE_KEY, status)
    }
  } catch {
    // Ignore storage write errors.
  }
}

const homeSpace = computed(() => workspace.spaces.find((s) => s.kind === 'home') ?? null)
const channelSpaces = computed(() => workspace.spaces.filter((s) => s.kind !== 'home'))

// Discord / Feishu style right-click channel context menu (including direct Channel Icon upload)
const channelMenuSpaceId = ref<string | null>(null)
const channelMenuPos = ref<{ left: string; top: string }>({ left: '72px', top: '80px' })
const channelMenuRef = ref<HTMLElement | null>(null)
const channelAvatarInputRef = ref<HTMLInputElement | null>(null)
const channelAvatarTargetId = ref<string | null>(null)
const channelAvatarModalOpen = ref(false)
const channelAvatarBusy = ref(false)
const channelAvatarError = ref('')
const channelManageOpen = ref(false)
const channelManageName = ref('')

async function openChannelManage(spaceId: string, name: string): Promise<void> {
  closeChannelMenu()
  if (!await workspace.enterWorkspace(spaceId)) return
  channelManageName.value = name
  channelManageOpen.value = true
}
const channelAvatarTargetSpace = computed(() =>
  channelAvatarTargetId.value
    ? channelSpaces.value.find((s) => s.id === channelAvatarTargetId.value) ?? null
    : null,
)

const channelMenuSpace = computed(() =>
  channelMenuSpaceId.value
    ? channelSpaces.value.find((s) => s.id === channelMenuSpaceId.value) ?? null
    : null,
)

function openChannelContextMenu(event: MouseEvent, spaceId: string): void {
  event.preventDefault()
  closeUserMenu(false)
  const menuW = 200
  const menuH = 170
  const left = Math.max(8, Math.min(event.clientX, window.innerWidth - menuW - 8))
  const top = Math.max(8, Math.min(event.clientY, window.innerHeight - menuH - 8))
  channelMenuPos.value = { left: `${Math.round(left)}px`, top: `${Math.round(top)}px` }
  channelMenuSpaceId.value = spaceId
}

function closeChannelMenu(): void {
  channelMenuSpaceId.value = null
}

function triggerChannelAvatarUpload(spaceId: string): void {
  closeChannelMenu()
  channelAvatarTargetId.value = spaceId
  channelAvatarError.value = ''
  channelAvatarModalOpen.value = true
}

function closeChannelAvatarModal(): void {
  channelAvatarModalOpen.value = false
  channelAvatarTargetId.value = null
  channelAvatarError.value = ''
}

async function handleChannelAvatarUrlSave(url: string): Promise<void> {
  const target = channelAvatarTargetId.value
  if (!target || channelAvatarBusy.value) return
  channelAvatarBusy.value = true
  channelAvatarError.value = ''
  try {
    if (!await workspace.enterWorkspace(target)) return
    await workspace.updateActiveChannelIconUrl(url)
    closeChannelAvatarModal()
  } catch (err: unknown) {
    channelAvatarError.value = err instanceof Error ? err.message : String(err)
  } finally {
    channelAvatarBusy.value = false
  }
}

async function handleChannelAvatarFileUpload(file: File): Promise<void> {
  const target = channelAvatarTargetId.value
  if (!target || channelAvatarBusy.value) return
  channelAvatarBusy.value = true
  channelAvatarError.value = ''
  try {
    if (!await workspace.enterWorkspace(target)) return
    await workspace.uploadActiveChannelIcon(file, file.type)
    closeChannelAvatarModal()
  } catch (err: unknown) {
    channelAvatarError.value = err instanceof Error ? err.message : String(err)
  } finally {
    channelAvatarBusy.value = false
  }
}

async function handleRailChannelAvatarSelected(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  if (input) input.value = ''
  if (!file) return
  try {
    const target = channelAvatarTargetId.value
    if (!target || !await workspace.enterWorkspace(target)) return
    await workspace.uploadActiveChannelIcon(file, file.type)
  } catch {
    // Error handled in workspace store.
  } finally {
    channelAvatarTargetId.value = null
  }
}

function spaceBadge(spaceId: string) {
  return spaceUnreadSummary(workspace.conversations, spaceId)
}

// ---- User profile & bottom-left popover menu ----
const profile = computed(() => {
  const id = workspace.selfUserId || session.userId || ''
  const fallbackName = workspace.principalName(id)
  const displayName = userProfile.value.displayName.trim() || fallbackName || 'User'
  const rawHandle = currentAuthUser.value?.handle || activeChannelEntry.value?.handle || id || 'user'
  const handle = rawHandle.startsWith('@') ? rawHandle : `@${rawHandle}`
  const roleLabel = formatRoleLabel(currentBaseRole.value || 'member', isZh.value)
  const avatar = userProfile.value.avatar.trim() || null
  const bio = userProfile.value.bio.trim()
  return { id, displayName, handle, roleLabel, avatar, bio }
})

const userMenuOpen = shell.userMenuOpen
const userMenuTriggerRef = ref<HTMLButtonElement | null>(null)
const userMenuPopoverRef = ref<HTMLElement | null>(null)
const userMenuStyle = ref<{ left: string; bottom: string }>({ left: '72px', bottom: '12px' })

function positionUserMenu(): void {
  const trigger = userMenuTriggerRef.value
  if (!trigger || typeof window === 'undefined') return
  const rect = trigger.getBoundingClientRect()
  const left = Math.min(rect.right + 10, Math.max(8, window.innerWidth - 268))
  const bottom = Math.max(12, window.innerHeight - rect.bottom)
  userMenuStyle.value = { left: `${Math.round(left)}px`, bottom: `${Math.round(bottom)}px` }
}

function toggleUserMenu(): void {
  if (userMenuOpen.value) {
    userMenuOpen.value = false
    return
  }
  signOutNotice.value = ''
  positionUserMenu()
  userMenuOpen.value = true
}

function closeUserMenu(restoreFocus = false): void {
  if (!userMenuOpen.value) return
  userMenuOpen.value = false
  if (restoreFocus) {
    userMenuTriggerRef.value?.focus()
  }
}

function openSettingsFromMenu(): void {
  closeUserMenu(false)
  emit('open-settings')
}

async function handleSignOut(): Promise<void> {
  if (signingOut.value) return
  signingOut.value = true
  try {
    await logout()
  } catch {
    // Session is cleared by logout()'s finally block.
  } finally {
    workspace.resetWorkspace()
    signingOut.value = false
    signOutNotice.value = copy('已退出当前会话', 'Signed out')
    closeUserMenu(false)
  }
}

function openJoinChannel(): void {
  closeUserMenu(false)
  emit('open-join-channel')
}

// ---- Global listeners for dismiss ----
function onPointerDownOutside(event: PointerEvent): void {
  const target = event.target as Node | null
  if (channelMenuSpaceId.value && (!target || !channelMenuRef.value?.contains(target))) {
    closeChannelMenu()
  }
  if (!userMenuOpen.value) return
  if (!target) return
  if (userMenuTriggerRef.value?.contains(target) || userMenuPopoverRef.value?.contains(target)) {
    return
  }
  closeUserMenu(false)
}

onMounted(() => {
  window.addEventListener('pointerdown', onPointerDownOutside, true)
  window.addEventListener('resize', positionUserMenu)
})

onBeforeUnmount(() => {
  window.removeEventListener('pointerdown', onPointerDownOutside, true)
  window.removeEventListener('resize', positionUserMenu)
})
</script>

<template>
  <nav
    class="region region-space-rail shell-island"
    data-testid="space-rail"
    :aria-label="t('shell.spaces')"
  >
    <!-- Pure Left Rail: Home + divider + Joined Channels + Join Channel (+) -->
    <div class="rail-primary">
      <button
        v-if="homeSpace"
        type="button"
        class="rail-button rail-space-btn ui-pressable"
        data-testid="space-home"
        :aria-current="workspace.mainView === 'home' && workspace.homeTab !== 'directory'"
        :title="t('shell.home')"
        :aria-label="t('shell.home')"
        @click="workspace.selectSpace(homeSpace.id)"
      >
        <span class="rail-active-pill" aria-hidden="true" />
        <House class="rail-icon" />
        <span
          class="rail-badge"
          :class="{ 'is-zero': unreadCount <= 0 }"
          data-testid="home-badge"
        >
          {{ unreadCount > 99 ? '99+' : unreadCount }}
        </span>
      </button>

      <button
        type="button"
        class="rail-button rail-space-btn ui-pressable"
        data-testid="space-contacts"
        :aria-current="workspace.mainView === 'members' || (workspace.mainView === 'home' && workspace.homeTab === 'directory')"
        :title="copy('通讯录与 AI 伙伴', 'Contacts & AI Companions')"
        :aria-label="copy('通讯录与 AI 伙伴', 'Contacts & AI Companions')"
        @click="workspace.openContactsHub"
      >
        <span class="rail-active-pill" aria-hidden="true" />
        <ContactRound class="rail-icon" />
      </button>

      <button
        type="button"
        class="rail-button rail-space-btn ui-pressable"
        data-testid="space-inbox"
        :aria-current="workspace.mainView === 'inbox'"
        :title="copy('待我处理', 'Action Inbox')"
        :aria-label="copy('待我处理', 'Action Inbox')"
        @click="workspace.openActionInbox"
      >
        <span class="rail-active-pill" aria-hidden="true" />
        <Inbox class="rail-icon" />
        <span
          v-if="workspace.globalUnreadSummary.mentionCount > 0"
          class="rail-badge rail-badge--mention"
          data-testid="inbox-rail-badge"
        >
          {{ formatBadgeCount(workspace.globalUnreadSummary.mentionCount) }}
        </span>
      </button>

      <UiSeparator class="rail-divider" />

      <div class="rail-channel-list">
        <button
          v-for="space in channelSpaces"
          :key="space.id"
          type="button"
          class="rail-button rail-space-btn ui-pressable"
          :class="{ 'is-channel-offline': space.online === false || Boolean(space.lastError) }"
          :data-testid="`space-channel-${space.id}`"
          :aria-current="workspace.activeSpaceId === space.id"
          :title="space.lastError ? `${space.name} (${space.lastError})` : space.name"
          :aria-label="space.name"
          @click="workspace.selectSpace(space.id)"
          @contextmenu="openChannelContextMenu($event, space.id)"
        >
          <span class="rail-active-pill" aria-hidden="true" />
          <DenvAvatar
            :id="space.id"
            :name="space.name"
            :avatar="space.avatarUrl ? resolveMediaAssetUrl(space.avatarUrl, space.baseUrl) : null"
            kind="channel"
            :size="34"
            rounded="rounded"
          />
          <span
            v-if="space.online === false || space.lastError"
            class="rail-error-dot"
            :data-testid="`space-error-${space.id}`"
            aria-hidden="true"
          />
          <span
            v-else-if="spaceBadge(space.id).mentions > 0"
            class="rail-badge rail-badge--mention"
            :data-testid="`space-mention-${space.id}`"
          >
            {{ formatBadgeCount(spaceBadge(space.id).mentions) }}
          </span>
          <span
            v-else-if="spaceBadge(space.id).unread > 0"
            class="rail-unread-dot"
            :data-testid="`space-unread-${space.id}`"
            aria-hidden="true"
          />
        </button>

        <button
          type="button"
          class="rail-button rail-add-btn ui-pressable"
          data-testid="add-channel-btn"
          :title="copy('加入频道', 'Join channel')"
          :aria-label="copy('加入频道', 'Join channel')"
          @click="openJoinChannel"
        >
          <Plus class="rail-icon" />
        </button>
      </div>
    </div>

    <span class="rail-spacer" />

    <!-- Bottom Footer: Settings & Personal Avatar -->
    <div class="rail-footer">
      <button
        type="button"
        class="rail-button ui-pressable"
        data-testid="settings-entry"
        :title="t('shell.settings')"
        :aria-label="t('shell.settings')"
        @click="emit('open-settings')"
      >
        <Settings class="rail-icon" />
        <span
          v-if="hasClientUpdateBadge"
          class="rail-update-dot"
          data-testid="settings-update-dot"
          aria-hidden="true"
        />
      </button>

      <button
        ref="userMenuTriggerRef"
        type="button"
        class="rail-button rail-user-btn ui-pressable"
        :class="{ 'is-open': userMenuOpen }"
        data-testid="user-avatar-menu-trigger"
        :title="`${profile.displayName} (${profile.handle})`"
        :aria-label="copy('用户菜单', 'User menu')"
        :aria-expanded="userMenuOpen"
        aria-haspopup="menu"
        @click="toggleUserMenu"
      >
        <DenvAvatar
          :id="profile.id"
          :name="profile.displayName"
          :avatar="profile.avatar"
          kind="user"
          rounded="circle"
          :size="34"
        />
        <span
          class="rail-presence-dot"
          :class="currentPresenceMeta.dotClass"
          aria-hidden="true"
        />
      </button>
    </div>

    <!-- Bottom-left User Avatar Popover Menu -->
    <Teleport to="body">
      <Transition name="rail-pop">
        <div
          v-if="userMenuOpen"
          ref="userMenuPopoverRef"
          class="user-menu-popover"
          data-testid="user-avatar-menu"
          role="menu"
          :style="userMenuStyle"
        >
          <div class="user-menu-header">
            <DenvAvatar
              :id="profile.id"
              :name="profile.displayName"
              :avatar="profile.avatar"
              kind="user"
              rounded="circle"
              :size="38"
            />
            <div class="user-menu-identity">
              <div class="user-menu-name-row">
                <span class="user-menu-name">{{ profile.displayName }}</span>
                <span class="user-menu-role-pill" data-testid="user-menu-role-badge">
                  {{ profile.roleLabel }}
                </span>
              </div>
              <span class="user-menu-handle" data-testid="user-menu-handle">{{ profile.handle }}</span>
            </div>
            <UiBadge
              variant="secondary"
              class="user-menu-status-badge"
              :class="currentPresenceMeta.dotClass"
              data-testid="user-menu-presence-badge"
            >
              <span class="status-dot" aria-hidden="true" />
              <span>{{ currentPresenceMeta.label }}</span>
            </UiBadge>
          </div>

          <UiSeparator class="user-menu-sep" />

          <div
            class="user-menu-section"
            role="radiogroup"
            :aria-label="copy('在线状态', 'Online status')"
            data-testid="user-menu-presence-group"
          >
            <span class="user-menu-section-label">{{ copy('在线状态', 'Status') }}</span>
            <div class="user-menu-presence-grid">
              <button
                v-for="opt in PRESENCE_OPTIONS"
                :key="opt.value"
                type="button"
                role="menuitemradio"
                class="user-menu-presence-btn"
                :class="{ 'is-active': presenceStatus === opt.value }"
                :aria-checked="presenceStatus === opt.value"
                :data-testid="`user-menu-presence-${opt.value}`"
                @click="setPresence(opt.value)"
              >
                <span class="presence-option-dot" :class="opt.dotClass" aria-hidden="true" />
                <span class="presence-option-label">{{ opt.label }}</span>
                <Check v-if="presenceStatus === opt.value" :size="11" class="presence-check" aria-hidden="true" />
              </button>
            </div>
          </div>

          <UiSeparator class="user-menu-sep" />

          <div class="user-menu-actions">
            <button
              type="button"
              class="user-menu-row user-menu-row--action"
              data-testid="user-menu-open-settings"
              role="menuitem"
              @click="openSettingsFromMenu"
            >
              <span class="user-menu-row-left">
                <Settings class="ui-icon-sm" aria-hidden="true" />
                <span>{{ copy('打开设置', 'Open Settings') }}</span>
              </span>
              <ChevronRight class="ui-icon-sm user-menu-chevron" aria-hidden="true" />
            </button>

            <button
              type="button"
              class="user-menu-row user-menu-row--danger"
              data-testid="user-menu-sign-out"
              role="menuitem"
              :disabled="signingOut"
              @click="handleSignOut"
            >
              <span class="user-menu-row-left">
                <LogOut class="ui-icon-sm" aria-hidden="true" />
                <span>{{ signingOut ? copy('正在退出…', 'Signing out…') : copy('退出登录', 'Sign out') }}</span>
              </span>
            </button>
          </div>
        </div>
      </Transition>
    </Teleport>

    <input
      ref="channelAvatarInputRef"
      type="file"
      accept="image/png,image/jpeg,image/webp,image/gif"
      style="display: none"
      data-testid="rail-channel-avatar-input"
      @change="handleRailChannelAvatarSelected"
    />

    <!-- Discord/Feishu Right-Click Channel Context Menu -->
    <Teleport to="body">
      <div
        v-if="channelMenuSpace"
        ref="channelMenuRef"
        class="rail-channel-context-menu"
        :style="channelMenuPos"
        role="menu"
        data-testid="rail-channel-context-menu"
        @click.stop
      >
        <div class="rail-ctx-header">{{ channelMenuSpace.name }}</div>
        <button
          type="button"
          role="menuitem"
          class="user-menu-row"
          data-testid="rail-ctx-change-avatar"
          @click="triggerChannelAvatarUpload(channelMenuSpace.id)"
        >
          <span class="user-menu-row-left">
            <ImagePlus class="ui-icon-sm" aria-hidden="true" />
            <span>{{ copy('更换频道图标', 'Change channel icon') }}</span>
          </span>
        </button>
        <button
          type="button"
          role="menuitem"
          class="user-menu-row"
          @click="workspace.selectSpace(channelMenuSpace.id); workspace.openChannelBoard(); closeChannelMenu()"
        >
          <span class="user-menu-row-left">
            <Kanban class="ui-icon-sm" aria-hidden="true" />
            <span>{{ copy('打开频道看板', 'Open channel board') }}</span>
          </span>
        </button>
        <button
          type="button"
          role="menuitem"
          class="user-menu-row"
          data-testid="rail-ctx-manage-channel"
          @click="openChannelManage(channelMenuSpace.id, channelMenuSpace.name)"
        >
          <span class="user-menu-row-left">
            <Settings class="ui-icon-sm" aria-hidden="true" />
            <span>{{ copy('频道管理', 'Channel management') }}</span>
          </span>
        </button>
        <button
          type="button"
          role="menuitem"
          class="user-menu-row"
          @click="workspace.selectSpace(channelMenuSpace.id); workspace.openContactsHub(); closeChannelMenu()"
        >
          <span class="user-menu-row-left">
            <ContactRound class="ui-icon-sm" aria-hidden="true" />
            <span>{{ copy('频道成员与设置', 'Members & settings') }}</span>
          </span>
        </button>
      </div>
    </Teleport>

    <!-- Channel Icon Editor Modal (URL + optional file upload) -->
    <Teleport to="body">
      <div
        v-if="channelAvatarModalOpen && channelAvatarTargetSpace"
        style="position:fixed;inset:0;z-index:1000;display:flex;align-items:center;justify-content:center;background:rgba(0,0,0,0.45);padding:16px;"
        data-testid="rail-channel-avatar-modal"
        @click.self="closeChannelAvatarModal"
      >
        <div
          style="width:100%;max-width:460px;background:var(--bg-primary);color:var(--text-primary);border:1px solid var(--border-default, var(--border-card));border-radius:12px;padding:18px 20px;box-shadow:0 24px 60px rgba(0,0,0,0.35);display:flex;flex-direction:column;gap:14px;"
        >
          <div style="display:flex;align-items:center;justify-content:space-between;gap:12px;">
            <strong style="font-size:15px;">{{ copy('设置频道图标', 'Set channel icon') }}</strong>
            <button
              type="button"
              style="border:0;background:transparent;color:var(--text-muted);cursor:pointer;font-size:13px;"
              @click="closeChannelAvatarModal"
            >
              {{ copy('关闭', 'Close') }}
            </button>
          </div>
          <AvatarUrlEditor
            :id="channelAvatarTargetSpace.id"
            :name="channelAvatarTargetSpace.name"
            :avatar-url="channelAvatarTargetSpace.avatarUrl || ''"
            kind="channel"
            rounded="rounded"
            :size="44"
            :busy="channelAvatarBusy"
            :error="channelAvatarError"
            @save-url="handleChannelAvatarUrlSave"
            @upload-file="handleChannelAvatarFileUpload"
          />
        </div>
      </div>
    </Teleport>

    <ChannelManageModal
      :open="channelManageOpen"
      :channel-name="channelManageName"
      @close="channelManageOpen = false"
    />
  </nav>
</template>

<style scoped>
.rail-primary {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  scrollbar-width: none;
}

.rail-primary::-webkit-scrollbar {
  display: none;
}

.rail-channel-list {
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  width: 100%;
}

.rail-divider {
  flex-shrink: 0;
  width: 24px;
  opacity: 0.7;
}

.rail-icon {
  width: 18px;
  height: 18px;
  flex-shrink: 0;
}

.rail-spacer {
  flex: 1 1 auto;
  min-height: 8px;
}

.rail-footer {
  flex: none;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  width: 100%;
  padding-top: 6px;
  border-top: 1px solid var(--border-muted);
}

.rail-space-btn {
  flex: 0 0 auto;
  flex-shrink: 0;
  width: 42px;
  height: 42px;
  border-radius: 12px;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.rail-space-btn.is-channel-offline {
  opacity: 0.72;
}

.rail-active-pill {
  position: absolute;
  left: -8px;
  top: 50%;
  width: 3px;
  height: 0;
  border-radius: 0 3px 3px 0;
  background: var(--accent-primary);
  transform: translateY(-50%);
  opacity: 0;
  transition:
    height var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    opacity var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.rail-space-btn:hover .rail-active-pill {
  height: 12px;
  opacity: 0.55;
}

.rail-space-btn[aria-current='true'] .rail-active-pill {
  height: 22px;
  opacity: 1;
}

.rail-add-btn {
  width: 40px;
  height: 40px;
  border-radius: 12px;
  border: 1px dashed var(--border-dashed, var(--border-default));
  color: var(--text-muted);
  transition:
    border-color var(--duration-tap, 120ms) ease,
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.rail-add-btn:hover {
  border-style: solid;
  border-color: var(--border-default);
  background: var(--surface-hover);
  color: var(--text-primary);
}

.rail-badge {
  position: absolute;
  top: 1px;
  right: 1px;
  min-width: 16px;
  height: 16px;
  padding: 0 4px;
  border-radius: 999px;
  background: var(--accent-primary);
  color: var(--text-on-primary);
  font-size: 10px;
  font-weight: 600;
  line-height: 16px;
  text-align: center;
  box-shadow: 0 0 0 2px var(--surface-section);
  transition: opacity var(--duration-tap, 120ms) ease, transform var(--duration-tap, 120ms) ease;
}

.rail-update-dot {
  position: absolute;
  top: 7px;
  right: 7px;
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--accent-primary);
  box-shadow: 0 0 0 2px var(--surface-section);
  pointer-events: none;
}

.rail-badge.is-zero {
  opacity: 0;
  pointer-events: none;
  transform: scale(0.8);
}

.rail-badge--mention {
  background: var(--accent-danger);
  color: #ffffff;
}

.rail-unread-dot {
  position: absolute;
  top: 3px;
  right: 3px;
  width: 8px;
  height: 8px;
  border-radius: 999px;
  background: var(--accent-primary);
  box-shadow: 0 0 0 2px var(--surface-section);
}

.rail-error-dot {
  position: absolute;
  top: 2px;
  right: 2px;
  width: 9px;
  height: 9px;
  border-radius: 999px;
  background: var(--accent-danger);
  box-shadow: 0 0 0 2px var(--surface-section);
}

.rail-user-btn {
  width: 42px;
  height: 42px;
  border-radius: 9999px;
  padding: 0;
}

.rail-user-btn.is-open {
  background: var(--surface-selected);
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent-primary) 30%, transparent);
}

.rail-presence-dot {
  position: absolute;
  right: 3px;
  bottom: 3px;
  width: 9px;
  height: 9px;
  border-radius: 999px;
  border: 2px solid var(--surface-section);
}

.rail-presence-dot.is-online,
.presence-option-dot.is-online,
.user-menu-status-badge.is-online .status-dot {
  background: var(--accent-success);
}

.rail-presence-dot.is-busy,
.presence-option-dot.is-busy,
.user-menu-status-badge.is-busy .status-dot {
  background: var(--accent-danger);
}

.rail-presence-dot.is-away,
.presence-option-dot.is-away,
.user-menu-status-badge.is-away .status-dot {
  background: var(--accent-warning);
}

.rail-presence-dot.is-invisible,
.presence-option-dot.is-invisible,
.user-menu-status-badge.is-invisible .status-dot {
  background: var(--text-muted);
}

/* ---- User Avatar Popover Menu (Teleported) ---- */
.user-menu-popover {
  position: fixed;
  z-index: 70;
  width: 252px;
  padding: 10px;
  border-radius: 12px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  transform-origin: bottom left;
}

.user-menu-header {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 4px 4px 6px;
}

.user-menu-identity {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.user-menu-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.user-menu-name-row {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  min-width: 0;
}

.user-menu-role-pill {
  flex: none;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 10px;
  font-weight: 600;
  white-space: nowrap;
}

.user-menu-handle {
  font-size: 11px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.user-menu-status-badge {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  font-size: 10px;
  padding: 2px 7px;
  white-space: nowrap;
}

.status-dot,
.presence-option-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  flex: none;
}

.user-menu-sep {
  margin: 6px 0;
}

.user-menu-section {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 2px 2px 4px;
}

.user-menu-section-label {
  font-size: 10.5px;
  font-weight: 600;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--text-muted);
  padding: 0 4px;
}

.user-menu-presence-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 4px;
}

.user-menu-presence-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  height: 28px;
  padding: 0 8px;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  white-space: nowrap;
  cursor: pointer;
}

.user-menu-presence-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.user-menu-presence-btn.is-active {
  background: var(--surface-selected);
  border-color: var(--border-card);
  color: var(--text-primary);
  font-weight: 600;
}

.presence-option-label {
  flex: 1 1 auto;
  text-align: left;
}

.presence-check {
  flex: none;
  color: var(--accent-primary);
}

.user-menu-actions {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.user-menu-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  width: 100%;
  padding: 7px 8px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12.5px;
  cursor: pointer;
}

.user-menu-row:hover {
  background: var(--surface-hover);
}

.user-menu-row--danger {
  color: var(--text-error);
}

.user-menu-row-left {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}

.user-menu-row-left svg {
  flex-shrink: 0;
}

.user-menu-chevron {
  color: var(--text-muted);
}

.rail-pop-enter-active,
.rail-pop-leave-active {
  transition: opacity 120ms ease, transform 120ms ease;
}

.rail-pop-enter-from,
.rail-pop-leave-to {
  opacity: 0;
  transform: scale(0.96) translateY(4px);
}

.rail-channel-context-menu {
  position: fixed;
  z-index: 950;
  width: 204px;
  padding: 5px;
  border-radius: 10px;
  border: 1px solid var(--border-default, var(--border-card));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 97%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  box-shadow: var(--shadow-panel, 0 10px 30px rgba(0, 0, 0, 0.2));
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.rail-ctx-header {
  padding: 5px 8px 6px;
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-muted);
  border-bottom: 1px solid var(--border-card);
  margin-bottom: 3px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
