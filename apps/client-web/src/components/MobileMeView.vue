<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  ChevronRight,
  Cpu,
  Inbox,
  LayoutDashboard,
  LayoutGrid,
  LogOut,
  Plus,
  Settings,
  Shield,
} from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { useShellLayout } from '../composables/useShellLayout'
import { logout } from '../lib/auth'
import { activeChannelEntry } from '../lib/channelRegistry'
import { inboxBadgeCount } from '../lib/home'
import { session } from '../lib/client'
import { formatRoleLabel } from '../lib/labels'
import { resolveMediaAssetUrl } from '../lib/realApi'
import { currentAuthUser, currentBaseRole } from '../lib/sessionBoot'
import { hasClientUpdateBadge } from '../lib/updateReminder'
import { useUserProfile } from '../lib/userProfile'
import { useWorkspaceStore } from '../stores/workspace'

const emit = defineEmits<{
  (event: 'open-settings'): void
  (event: 'open-join-channel'): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const shell = useShellLayout()
const { userProfile } = useUserProfile()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const signingOut = ref(false)

const profile = computed(() => {
  const id = workspace.selfUserId || session.userId || ''
  const fallbackName = workspace.principalName(id)
  const displayName = userProfile.value.displayName.trim() || fallbackName || 'User'
  const rawHandle = currentAuthUser.value?.handle || activeChannelEntry.value?.handle || id || 'user'
  const handle = rawHandle.startsWith('@') ? rawHandle : `@${rawHandle}`
  const roleLabel = formatRoleLabel(currentBaseRole.value || 'member', isZh.value)
  const rawAvatar = userProfile.value.avatar.trim()
  const avatar = rawAvatar ? resolveMediaAssetUrl(rawAvatar) : null
  const bio = userProfile.value.bio.trim()
  return { id, displayName, handle, roleLabel, avatar, bio }
})

const channelSpaces = computed(() => workspace.spaces.filter((s) => s.kind !== 'home'))

async function openWorkView(kind: 'inbox' | 'work' | 'canvas' | 'automation'): Promise<void> {
  const entry = activeChannelEntry.value
  if (!entry) return emit('open-join-channel')
  if (!await workspace.enterWorkspace(entry.id) || workspace.activeSpaceId !== entry.id) return
  shell.selectMobileTab('board')
  if (kind === 'inbox') await workspace.openActionInbox()
  else if (kind === 'work') workspace.openWorkCenter()
  else if (kind === 'canvas') workspace.openCanvasView()
  else workspace.openAutomationView()
}

async function openChannelManage(): Promise<void> {
  const entry = activeChannelEntry.value
  if (!entry) return emit('open-join-channel')
  if (!await workspace.enterWorkspace(entry.id) || workspace.activeSpaceId !== entry.id) return
  shell.selectMobileTab('board')
  workspace.openChannelManage()
}

async function selectChannelAndOpenMessages(spaceId: string): Promise<void> {
  if (!await workspace.enterWorkspace(spaceId) || workspace.activeSpaceId !== spaceId) return
  shell.selectMobileTab('messages')
  workspace.openChatView()
}

async function handleSignOut(): Promise<void> {
  if (signingOut.value) return
  signingOut.value = true
  try {
    await logout()
  } catch {
    // Session cleared in logout finally block.
  } finally {
    workspace.resetWorkspace()
    signingOut.value = false
  }
}
</script>

<template>
  <section class="mobile-me-page" data-testid="mobile-me-view">
    <div class="mobile-me-card">
      <DenvAvatar
        :id="profile.id"
        :name="profile.displayName"
        :avatar="profile.avatar"
        kind="user"
        rounded="circle"
        :size="54"
      />
      <div class="mobile-me-identity">
        <strong class="mobile-me-name">{{ profile.displayName }}</strong>
        <span class="mobile-me-meta">{{ profile.handle }}</span>
        <span v-if="profile.bio" class="mobile-me-meta">{{ profile.bio }}</span>
        <span class="mobile-me-role">{{ profile.roleLabel }}</span>
      </div>
    </div>

    <div class="mobile-me-group">
      <div class="mobile-me-group-title">{{ copy('快捷工作台', 'Workspace Tools') }}</div>
      <button type="button" class="mobile-me-row" @click="openWorkView('inbox')">
        <Inbox :size="18" aria-hidden="true" />
        <span class="mobile-me-row-label">{{ copy('待我处理与审批', 'Action Inbox') }}</span>
        <span v-if="inboxBadgeCount > 0" class="mobile-me-badge">
          {{ inboxBadgeCount }}
        </span>
        <ChevronRight :size="16" class="mobile-me-chevron" aria-hidden="true" />
      </button>
      <button type="button" class="mobile-me-row" @click="openWorkView('work')">
        <LayoutGrid :size="18" aria-hidden="true" />
        <span class="mobile-me-row-label">{{ copy('项目中心与甘特图', 'Full Projects & Gantt') }}</span>
        <ChevronRight :size="16" class="mobile-me-chevron" aria-hidden="true" />
      </button>
      <button type="button" class="mobile-me-row" @click="openWorkView('canvas')">
        <LayoutDashboard :size="18" aria-hidden="true" />
        <span class="mobile-me-row-label">{{ copy('二维协作画布', 'Spatial Canvas') }}</span>
        <ChevronRight :size="16" class="mobile-me-chevron" aria-hidden="true" />
      </button>
      <button type="button" class="mobile-me-row" @click="openWorkView('automation')">
        <Cpu :size="18" aria-hidden="true" />
        <span class="mobile-me-row-label">{{ copy('算力节点与自动化', 'Nodes & Automation') }}</span>
        <ChevronRight :size="16" class="mobile-me-chevron" aria-hidden="true" />
      </button>
      <button
        type="button"
        class="mobile-me-row"
        data-testid="mobile-me-manage-channel-btn"
        @click="openChannelManage"
      >
        <Shield :size="18" aria-hidden="true" />
        <span class="mobile-me-row-label">{{ copy('频道管理与权限', 'Channel Management') }}</span>
        <ChevronRight :size="16" class="mobile-me-chevron" aria-hidden="true" />
      </button>
    </div>

    <div class="mobile-me-group">
      <div class="mobile-me-group-head">
        <span class="mobile-me-group-title">{{ copy('已加入的频道', 'Joined Channels') }}</span>
        <button type="button" class="mobile-me-mini-btn" @click="emit('open-join-channel')">
          <Plus :size="14" aria-hidden="true" />
          <span>{{ copy('加入', 'Join') }}</span>
        </button>
      </div>
      <button
        v-for="space in channelSpaces"
        :key="space.id"
        type="button"
        class="mobile-me-row"
        @click="selectChannelAndOpenMessages(space.id)"
      >
        <DenvAvatar
          :id="space.id"
          :name="space.name"
          :avatar="space.avatarUrl ? resolveMediaAssetUrl(space.avatarUrl, space.baseUrl) : null"
          kind="channel"
          :size="26"
          rounded="rounded"
        />
        <span class="mobile-me-row-label">{{ space.name }}</span>
        <span v-if="workspace.activeSpaceId === space.id" class="mobile-me-current">
          {{ copy('当前', 'Active') }}
        </span>
        <ChevronRight :size="16" class="mobile-me-chevron" aria-hidden="true" />
      </button>
    </div>

    <div class="mobile-me-group">
      <button
        type="button"
        class="mobile-me-row"
        data-testid="mobile-me-settings-btn"
        @click="emit('open-settings')"
      >
        <Settings :size="18" aria-hidden="true" />
        <span class="mobile-me-row-label">{{ copy('偏好设置与账号安全', 'Settings & Preferences') }}</span>
        <span v-if="hasClientUpdateBadge" class="mobile-me-dot" aria-hidden="true" />
        <ChevronRight :size="16" class="mobile-me-chevron" aria-hidden="true" />
      </button>
      <button
        type="button"
        class="mobile-me-row mobile-me-row--danger"
        :disabled="signingOut"
        @click="handleSignOut"
      >
        <LogOut :size="18" aria-hidden="true" />
        <span class="mobile-me-row-label">{{ copy('退出当前账号', 'Sign out') }}</span>
      </button>
    </div>
  </section>
</template>

<style scoped>
.mobile-me-page {
  display: flex;
  flex-direction: column;
  gap: 12px;
  height: 100%;
  overflow-y: auto;
  padding: 12px 12px 24px;
  color: var(--text-primary);
}

.mobile-me-card {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 16px;
  border-radius: 16px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.mobile-me-identity {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}

.mobile-me-name {
  font-size: 16px;
  font-weight: 700;
  color: var(--text-primary);
}

.mobile-me-meta {
  font-size: 12.5px;
  color: var(--text-muted);
}

.mobile-me-role {
  display: inline-flex;
  align-self: flex-start;
  margin-top: 2px;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  background: var(--bg-primary);
  border: 1px solid var(--border-card);
  color: var(--text-secondary);
}

.mobile-me-group {
  display: flex;
  flex-direction: column;
  padding: 6px;
  border-radius: 14px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.mobile-me-group-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 4px 8px 6px;
}

.mobile-me-group-title {
  padding: 4px 8px 6px;
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-muted);
}

.mobile-me-group-head .mobile-me-group-title {
  padding: 0;
}

.mobile-me-mini-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 9px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--bg-primary);
  color: var(--text-primary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
}

.mobile-me-row {
  display: flex;
  align-items: center;
  gap: 12px;
  width: 100%;
  min-height: 46px;
  padding: 8px 10px;
  border: 0;
  border-radius: 10px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 14px;
  text-align: left;
  cursor: pointer;
}

.mobile-me-row:hover {
  background: var(--surface-hover);
}

.mobile-me-row--danger {
  color: var(--text-error);
}

.mobile-me-row-label {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-weight: 500;
}

.mobile-me-chevron {
  color: var(--text-muted);
  flex-shrink: 0;
}

.mobile-me-badge {
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--accent-danger);
  color: #ffffff;
  font-size: 11px;
  font-weight: 700;
}

.mobile-me-current {
  font-size: 11.5px;
  color: var(--text-muted);
}

.mobile-me-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--accent-primary);
}
</style>
