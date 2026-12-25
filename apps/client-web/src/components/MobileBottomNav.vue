<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Check,
  ContactRound,
  Inbox,
  Kanban,
  MessageSquare,
  Plus,
  UserRound,
  X,
  House,
} from '@lucide/vue'
import { activeChannelEntry } from '../lib/channelRegistry'
import { inboxBadgeCount } from '../lib/home'
import { DenvAvatar } from '@denv/chat-kit'
import { useShellLayout, type MobileShellTab } from '../composables/useShellLayout'
import { formatBadgeCount, spaceUnreadSummary } from '../lib/chrome'
import { resolveMediaAssetUrl } from '../lib/realApi'
import { hasClientUpdateBadge } from '../lib/updateReminder'
import { allWorkThreads, interactionGates } from '../lib/workThreads'
import { useWorkspaceStore } from '../stores/workspace'

const emit = defineEmits<{
  (event: 'open-join-channel'): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const shell = useShellLayout()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const totalUnreadMessages = computed(() => workspace.globalUnreadSummary.count)

const activeBoardBadge = computed(() => {
  const runningThreads = allWorkThreads.value.filter(
    (t) => !t.archived && (t.status === 'running' || t.status === 'active' || t.status === 'awaiting_gate'),
  ).length
  const pendingGates = interactionGates.value.filter((g) => g.decision === 'pending').length
  return runningThreads + pendingGates
})

const channelSpaces = computed(() => workspace.spaces.filter((s) => s.kind !== 'home'))

function spaceBadge(spaceId: string) {
  return spaceUnreadSummary(workspace.conversations, spaceId)
}

let navigation = 0
async function handleTabClick(tab: MobileShellTab, spaceId?: string): Promise<void> {
  const attempt = ++navigation
  if (tab === 'messages' || tab === 'board' || spaceId) {
    const id = spaceId ?? activeChannelEntry.value?.id ?? channelSpaces.value[0]?.id
    if (!id) return emit('open-join-channel')
    if (!await workspace.enterWorkspace(id) || attempt !== navigation || workspace.activeSpaceId !== id) return
  }
  shell.selectMobileTab(tab)
  if (tab === 'home') workspace.selectSpace('home')
  else if (tab === 'messages') workspace.openChatView()
  else if (tab === 'board') workspace.openChannelBoard()
  else if (tab === 'contacts') workspace.openContactsHub()
}

function pickChannel(spaceId: string): void {
  // Hydration temporarily shows Members. Keep the tab that opened the sheet.
  const tab = shell.mobileTab.value
  shell.closeMobileChannelSheet()
  void handleTabClick(tab === 'board' || tab === 'contacts' ? tab : 'messages', spaceId)
}

function openInboxFromSheet(): void {
  shell.closeMobileChannelSheet()
  if (!activeChannelEntry.value) return emit('open-join-channel')
  shell.selectMobileTab('board')
  workspace.openActionInbox()
}

function openJoinFromSheet(): void {
  shell.closeMobileChannelSheet()
  emit('open-join-channel')
}
</script>

<template>
  <!-- Mobile Bottom Tab Bar (<= 768px, hidden while inside full-screen chat) -->
  <nav
    v-if="!shell.mobileChatEntered.value"
    class="mobile-bottom-nav"
    data-testid="mobile-bottom-nav"
    :aria-label="copy('移动端底部导航', 'Mobile bottom navigation')"
  >
    <button type="button" class="mobile-tab-btn" :class="{ 'is-active': shell.mobileTab.value === 'home' }"
      data-testid="mobile-tab-home" :aria-current="shell.mobileTab.value === 'home' ? 'page' : undefined"
      @click="handleTabClick('home')">
      <House :size="20" aria-hidden="true" />
      <span class="mobile-tab-label">{{ copy('首页', 'Home') }}</span>
    </button>
    <button
      type="button"
      class="mobile-tab-btn"
      :class="{ 'is-active': shell.mobileTab.value === 'messages' }"
      data-testid="mobile-tab-messages"
      :aria-current="shell.mobileTab.value === 'messages' ? 'page' : undefined"
      @click="handleTabClick('messages')"
    >
      <span class="mobile-tab-icon-wrap">
        <MessageSquare :size="20" aria-hidden="true" />
        <span v-if="totalUnreadMessages > 0" class="mobile-tab-badge">
          {{ formatBadgeCount(totalUnreadMessages) }}
        </span>
      </span>
      <span class="mobile-tab-label">{{ copy('消息', 'Chats') }}</span>
    </button>

    <button
      type="button"
      class="mobile-tab-btn"
      :class="{ 'is-active': shell.mobileTab.value === 'board' }"
      data-testid="mobile-tab-board"
      :aria-current="shell.mobileTab.value === 'board' ? 'page' : undefined"
      @click="handleTabClick('board')"
    >
      <span class="mobile-tab-icon-wrap">
        <Kanban :size="20" aria-hidden="true" />
        <span v-if="activeBoardBadge > 0" class="mobile-tab-badge mobile-tab-badge--accent">
          {{ formatBadgeCount(activeBoardBadge) }}
        </span>
      </span>
      <span class="mobile-tab-label">{{ copy('看板', 'Board') }}</span>
    </button>

    <button
      type="button"
      class="mobile-tab-btn"
      :class="{ 'is-active': shell.mobileTab.value === 'contacts' }"
      data-testid="mobile-tab-contacts"
      :aria-current="shell.mobileTab.value === 'contacts' ? 'page' : undefined"
      @click="handleTabClick('contacts')"
    >
      <span class="mobile-tab-icon-wrap">
        <ContactRound :size="20" aria-hidden="true" />
      </span>
      <span class="mobile-tab-label">{{ copy('通讯录', 'Contacts') }}</span>
    </button>

    <button
      type="button"
      class="mobile-tab-btn"
      :class="{ 'is-active': shell.mobileTab.value === 'me' }"
      data-testid="mobile-tab-me"
      :aria-current="shell.mobileTab.value === 'me' ? 'page' : undefined"
      @click="handleTabClick('me')"
    >
      <span class="mobile-tab-icon-wrap">
        <UserRound :size="20" aria-hidden="true" />
        <span v-if="hasClientUpdateBadge" class="mobile-tab-dot" aria-hidden="true" />
      </span>
      <span class="mobile-tab-label">{{ copy('我', 'Me') }}</span>
    </button>
  </nav>

  <!-- Mobile Channel Switcher Bottom Sheet -->
  <Teleport to="body">
    <Transition name="mobile-sheet-fade">
      <div
        v-if="shell.mobileChannelSheetOpen.value"
        class="mobile-sheet-backdrop"
        data-testid="mobile-channel-sheet-backdrop"
        @click.self="shell.closeMobileChannelSheet"
      >
        <div
          class="mobile-channel-sheet"
          role="dialog"
          aria-modal="true"
          data-testid="mobile-channel-sheet"
        >
          <div class="mobile-sheet-handle" aria-hidden="true" />
          <header class="mobile-sheet-head">
            <strong class="mobile-sheet-title">{{ copy('切换频道与空间', 'Switch Channel') }}</strong>
            <button
              type="button"
              class="mobile-sheet-close"
              :aria-label="copy('关闭', 'Close')"
              @click="shell.closeMobileChannelSheet"
            >
              <X :size="18" aria-hidden="true" />
            </button>
          </header>

          <div class="mobile-sheet-list">
            <button
              v-for="space in channelSpaces"
              :key="space.id"
              type="button"
              class="mobile-sheet-row"
              :class="{ 'is-selected': workspace.activeSpaceId === space.id }"
              :data-testid="`mobile-sheet-channel-${space.id}`"
              @click="pickChannel(space.id)"
            >
              <DenvAvatar
                :id="space.id"
                :name="space.name"
                :avatar="space.avatarUrl ? resolveMediaAssetUrl(space.avatarUrl, space.baseUrl) : null"
                kind="channel"
                :size="34"
                rounded="rounded"
              />
              <span class="mobile-sheet-row-name">{{ space.name }}</span>
              <span v-if="spaceBadge(space.id).unread > 0" class="mobile-sheet-unread">
                {{ formatBadgeCount(spaceBadge(space.id).unread) }}
              </span>
              <Check v-if="workspace.activeSpaceId === space.id" :size="16" class="mobile-sheet-check" aria-hidden="true" />
            </button>

            <button
              type="button"
              class="mobile-sheet-row"
              data-testid="mobile-sheet-inbox-btn"
              @click="openInboxFromSheet"
            >
              <span class="mobile-sheet-icon-box">
                <Inbox :size="17" aria-hidden="true" />
              </span>
              <span class="mobile-sheet-row-name">{{ copy('待我处理与审批', 'Action Inbox') }}</span>
              <span v-if="inboxBadgeCount > 0" class="mobile-sheet-unread">
                {{ formatBadgeCount(inboxBadgeCount) }}
              </span>
            </button>

            <button
              type="button"
              class="mobile-sheet-row mobile-sheet-row--action"
              data-testid="mobile-sheet-join-btn"
              @click="openJoinFromSheet"
            >
              <span class="mobile-sheet-icon-box">
                <Plus :size="17" aria-hidden="true" />
              </span>
              <span class="mobile-sheet-row-name">{{ copy('加入或连接新频道', 'Join another channel') }}</span>
            </button>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.mobile-bottom-nav {
  display: none;
}

@media (max-width: 768px) {
  .mobile-bottom-nav {
    position: fixed;
    left: 0;
    right: 0;
    bottom: 0;
    z-index: 50;
    display: grid;
    grid-template-columns: repeat(5, minmax(0, 1fr));
    align-items: stretch;
    padding: 4px 6px calc(6px + env(safe-area-inset-bottom));
    border-top: 1px solid var(--border-card);
    background: color-mix(in srgb, var(--surface-section) 94%, transparent);
    backdrop-filter: blur(18px);
    -webkit-backdrop-filter: blur(18px);
  }

  .mobile-tab-btn {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 3px;
    min-height: 48px;
    border: 0;
    border-radius: 10px;
    background: transparent;
    color: var(--text-muted);
    font: inherit;
    cursor: pointer;
    -webkit-tap-highlight-color: transparent;
    transition: color 140ms ease, transform 120ms ease;
  }

  .mobile-tab-btn:active {
    transform: scale(0.94);
  }

  .mobile-tab-btn.is-active {
    color: var(--text-primary);
    font-weight: 600;
  }

  .mobile-tab-icon-wrap {
    position: relative;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 26px;
    height: 22px;
  }

  .mobile-tab-label {
    font-size: 11px;
    line-height: 1.1;
  }

  .mobile-tab-badge {
    position: absolute;
    top: -5px;
    right: -11px;
    min-width: 16px;
    height: 16px;
    padding: 0 4px;
    border-radius: 999px;
    background: var(--accent-danger);
    color: #ffffff;
    font-size: 10px;
    font-weight: 700;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }

  .mobile-tab-badge--accent {
    background: var(--accent-primary);
    color: var(--bg-primary);
  }

  .mobile-tab-dot {
    position: absolute;
    top: -1px;
    right: -2px;
    width: 7px;
    height: 7px;
    border-radius: 999px;
    background: var(--accent-primary);
  }
}

.mobile-sheet-backdrop {
  position: fixed;
  inset: 0;
  z-index: 90;
  display: flex;
  align-items: flex-end;
  background: rgba(0, 0, 0, 0.44);
  backdrop-filter: blur(4px);
}

.mobile-channel-sheet {
  width: 100%;
  max-height: 75dvh;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 10px 14px calc(16px + env(safe-area-inset-bottom));
  border-top-left-radius: 18px;
  border-top-right-radius: 18px;
  border-top: 1px solid var(--border-card);
  background: var(--bg-primary);
  color: var(--text-primary);
  box-shadow: var(--shadow-panel);
  overflow: hidden;
}

.mobile-sheet-handle {
  width: 38px;
  height: 4px;
  border-radius: 999px;
  background: var(--border-default);
  margin: 0 auto 2px;
}

.mobile-sheet-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.mobile-sheet-title {
  font-size: 15px;
  font-weight: 600;
}

.mobile-sheet-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 36px;
  height: 36px;
  border: 0;
  border-radius: 10px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
}

.mobile-sheet-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
  overflow-y: auto;
}

.mobile-sheet-row {
  display: flex;
  align-items: center;
  gap: 11px;
  width: 100%;
  min-height: 48px;
  padding: 6px 10px;
  border: 0;
  border-radius: 12px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 14px;
  text-align: left;
  cursor: pointer;
}

.mobile-sheet-row:hover,
.mobile-sheet-row.is-selected {
  background: var(--surface-section);
}

.mobile-sheet-row-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-weight: 500;
}

.mobile-sheet-icon-box {
  width: 34px;
  height: 34px;
  border-radius: 10px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  background: var(--surface-section);
  color: var(--text-secondary);
  flex-shrink: 0;
}

.mobile-sheet-unread {
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--accent-danger);
  color: #ffffff;
  font-size: 11px;
  font-weight: 700;
}

.mobile-sheet-check {
  color: var(--text-primary);
  flex-shrink: 0;
}

.mobile-sheet-fade-enter-active,
.mobile-sheet-fade-leave-active {
  transition: opacity 180ms ease;
}

.mobile-sheet-fade-enter-from,
.mobile-sheet-fade-leave-to {
  opacity: 0;
}
</style>
