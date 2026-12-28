<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  ArrowUpRight,
  Camera,
  Hash,
  MessageSquare,
  Plus,
  RefreshCw,
  Search,
  Settings,
  Star,
  UserPlus,
  Users,
} from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiButton } from '@denv/tinadec-ui/ui'
import { AVATAR_MAX_BYTES, prepareAvatarFileForUpload } from '../lib/avatarCompress'
import { openBusinessCard } from '../lib/businessCard'
import { activeChannelEntry, channelScope, resolveActiveAdminUrl } from '../lib/channelRegistry'
import { session } from '../lib/client'
import {
  loadOfficeBridgeState,
  officeBridgeLoading,
} from '../lib/officeBridge'
import { readonly as channelReadOnly } from '../lib/perm'
import { resolveMediaAssetUrl, type DirectoryMemberDto } from '../lib/realApi'
import { currentBaseRole, setupStatus } from '../lib/sessionBoot'
import { useWorkspaceStore } from '../stores/workspace'
import ChannelManageModal from './ChannelManageModal.vue'

const emit = defineEmits<{
  (event: 'open-invite'): void
  (event: 'open-create-group'): void
  (event: 'open-new-companion'): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const searchQuery = ref('')
const refreshing = ref(false)
const actionError = ref('')

const selfUserId = computed(() => workspace.selfUserId || session.userId || '')

const isAdmin = computed(() => !channelReadOnly.value && ['owner', 'admin'].includes(currentBaseRole.value))

const adminMembersHref = computed(() => resolveActiveAdminUrl('members'))

const activeChannelName = computed(
  () =>
    activeChannelEntry.value?.name ||
    workspace.channels[0]?.name ||
    copy('当前频道', 'Channel'),
)

const activeChannelDescription = computed(
  () => activeChannelEntry.value?.description || workspace.channels[0]?.description || '',
)

const activeChannelId = computed(
  () => activeChannelEntry.value?.channelId || workspace.channels[0]?.id || 'channel',
)

const activeChannelAvatarUrl = computed(() => {
  const raw = activeChannelEntry.value?.avatarUrl || workspace.channels[0]?.avatar_url || ''
  return raw ? resolveMediaAssetUrl(raw, activeChannelEntry.value?.baseUrl) : null
})

const channelIconInputRef = ref<HTMLInputElement | null>(null)
const uploadingChannelIcon = ref(false)
const channelManageOpen = ref(false)

let iconGeneration = 0
let pickerGeneration = -1
watch([() => channelScope(activeChannelEntry.value), activeChannelId, selfUserId, isAdmin], () => {
  iconGeneration++
  uploadingChannelIcon.value = false
  actionError.value = ''
}, { flush: 'sync' })

function triggerChannelIconPicker(): void {
  if (!isAdmin.value || uploadingChannelIcon.value) return
  pickerGeneration = iconGeneration
  channelIconInputRef.value?.click()
}

async function handleChannelIconSelected(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || !isAdmin.value || pickerGeneration !== iconGeneration || uploadingChannelIcon.value) return
  const generation = iconGeneration
  uploadingChannelIcon.value = true
  actionError.value = ''
  try {
    const maxBytes = setupStatus.value?.avatar_max_bytes && setupStatus.value.avatar_max_bytes > 0
      ? setupStatus.value.avatar_max_bytes
      : AVATAR_MAX_BYTES
    const prepared = await prepareAvatarFileForUpload(file, { maxBytes, isZh: isZh.value })
    await workspace.uploadActiveChannelIcon(prepared.file, prepared.file.type)
  } catch (err) {
    if (generation === iconGeneration) actionError.value = err instanceof Error ? err.message : copy('上传频道图标失败', 'Failed to upload channel icon')
  } finally {
    if (generation === iconGeneration) uploadingChannelIcon.value = false
  }
}

const channelRoomRows = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return workspace.visibleConversations.filter((conv) => {
    if (conv.archived) return false
    if (conv.kind !== 'group' && conv.kind !== 'announcement') return false
    if (!q) return true
    return (
      (conv.title || '').toLowerCase().includes(q) ||
      (conv.last_preview_text || '').toLowerCase().includes(q)
    )
  })
})

function openRoomConversation(convId: string): void {
  workspace.selectConversation(convId)
}

function normalizeRole(role?: string): string {
  return (role ?? 'member').trim().toLowerCase()
}

// Only non-default roles earn a badge — "正式成员" on every row is noise.
function roleBadge(role?: string): string | null {
  const r = normalizeRole(role)
  if (r === 'owner') return copy('拥有者', 'Owner')
  if (r === 'admin') return copy('管理员', 'Admin')
  if (r === 'guest') return copy('访客', 'Guest')
  return null
}

function isSelfMember(member: DirectoryMemberDto): boolean {
  return Boolean(selfUserId.value && member.user_id === selfUserId.value)
}

type ChatAgent = (typeof workspace.chatAgents)[number]
type MemberRow =
  | { kind: 'human'; key: string; member: DirectoryMemberDto }
  | { kind: 'companion'; key: string; comp: ChatAgent }

function matchesHuman(m: DirectoryMemberDto, q: string): boolean {
  return (
    (m.display_name || '').toLowerCase().includes(q) ||
    (m.handle || '').toLowerCase().includes(q) ||
    (m.status_text || '').toLowerCase().includes(q)
  )
}

function matchesCompanion(c: ChatAgent, q: string): boolean {
  return (
    (c.name || '').toLowerCase().includes(q) ||
    (c.role_summary || '').toLowerCase().includes(q) ||
    (c.node_name || '').toLowerCase().includes(q)
  )
}

// One merged stream: humans and AI companions share a single list, told
// apart by their avatar shape. Self pins first, then online humans, offline
// humans, online companions, offline companions — each tier alphabetical.
// No filter pills: ordering answers the questions the filters pretended to.
const memberRows = computed<MemberRow[]>(() => {
  const q = searchQuery.value.trim().toLowerCase()
  const humans = workspace.directoryMembers.filter((m) => !q || matchesHuman(m, q))
  const companions = workspace.chatAgents.filter((c) => !q || matchesCompanion(c, q))

  const byName = (a: string, b: string) => a.localeCompare(b, undefined, { sensitivity: 'base' })
  const humanName = (m: DirectoryMemberDto) => m.display_name || m.handle
  const sortHumans = (list: DirectoryMemberDto[]) =>
    [...list].sort((a, b) => Number(Boolean(b.online)) - Number(Boolean(a.online)) || byName(humanName(a), humanName(b)))
  const sortComps = (list: ChatAgent[]) =>
    [...list].sort(
      (a, b) =>
        Number(Boolean(b.online && !b.paused)) - Number(Boolean(a.online && !a.paused)) ||
        byName(a.name, b.name),
    )

  const self = humans.filter((m) => isSelfMember(m))
  const others = humans.filter((m) => !isSelfMember(m))

  return [
    ...sortHumans(self).map((m): MemberRow => ({ kind: 'human', key: `user:${m.user_id}`, member: m })),
    ...sortHumans(others).map((m): MemberRow => ({ kind: 'human', key: `user:${m.user_id}`, member: m })),
    ...sortComps(companions).map((c): MemberRow => ({ kind: 'companion', key: `${'member_kind' in c ? c.member_kind : 'companion'}:${c.companion_id}`, comp: c })),
  ]
})

function companionSubtitle(comp: ChatAgent): string {
  const parts = [comp.node_name || ('host_label' in comp && comp.host_label) || 'TinadecOffice']
  if (comp.paused) parts.push(copy('已暂停', 'Paused'))
  else if (comp.role_summary) parts.push(comp.role_summary)
  return parts.join(copy('，', ', '))
}

async function handleRefresh(): Promise<void> {
  if (refreshing.value) return
  refreshing.value = true
  actionError.value = ''
  try {
    await Promise.all([
      workspace.refreshDirectory(),
      workspace.refreshWorkerAgents(),
      loadOfficeBridgeState(workspace.activeBackendSpaceId),
    ])
  } catch (err: unknown) {
    actionError.value = err instanceof Error ? err.message : String(err)
  } finally {
    refreshing.value = false
  }
}

function openHumanCard(member: DirectoryMemberDto, event: MouseEvent): void {
  openBusinessCard(
    {
      id: member.user_id,
      kind: 'user',
      name: member.display_name || member.handle,
      handle: member.handle,
      avatar: member.avatar_url || null,
      role: member.base_role,
      bio: member.status_text || member.note,
      online: Boolean(member.online),
      starred: member.starred,
      dmConversationId: member.dm_conversation_id,
      channelEntryId: activeChannelEntry.value?.id,
      channelName: activeChannelName.value,
      hostMode: activeChannelEntry.value?.hostMode,
    },
    event.currentTarget as HTMLElement | null,
  )
}

function openCompanionCard(comp: ChatAgent, event: MouseEvent): void {
  openBusinessCard(
    {
      id: comp.companion_id,
      kind: 'member_kind' in comp ? comp.member_kind : 'companion',
      name: comp.name,
      avatar: comp.avatar || null,
      roleSummary: comp.role_summary,
      online: comp.online && !comp.paused,
      capabilities: 'capabilities' in comp ? comp.capabilities : undefined,
      nodeName: comp.node_name,
      hostLabel: 'host_label' in comp ? comp.host_label : undefined,
      nodeId: comp.node_id,
      channelEntryId: activeChannelEntry.value?.id,
      channelName: activeChannelName.value,
      hostMode: activeChannelEntry.value?.hostMode,
    },
    event.currentTarget as HTMLElement | null,
  )
}

async function handleToggleStar(member: DirectoryMemberDto): Promise<void> {
  if (isSelfMember(member)) return
  actionError.value = ''
  try {
    await workspace.toggleMemberStar(member.user_id)
  } catch (err: unknown) {
    actionError.value = err instanceof Error ? err.message : String(err)
  }
}

async function handleOpenDm(member: DirectoryMemberDto): Promise<void> {
  if (isSelfMember(member)) return
  actionError.value = ''
  try {
    await workspace.openMemberDm(
      member.user_id,
      member.display_name || member.handle,
      activeChannelEntry.value?.id,
    )
  } catch (err: unknown) {
    actionError.value = err instanceof Error ? err.message : String(err)
  }
}

async function handleOpenCompanionChat(comp: ChatAgent): Promise<void> {
  actionError.value = ''
  const generation = iconGeneration
  try {
    const kind = 'member_kind' in comp ? comp.member_kind : 'companion'
    await workspace.openAgentDm({ kind, id: comp.companion_id }, activeChannelEntry.value?.id)
  } catch (err) {
    if (generation === iconGeneration) actionError.value = err instanceof Error ? err.message : String(err)
  }
}

onMounted(() => {
  void handleRefresh()
})
</script>

<template>
  <section class="cmv-shell" data-testid="channel-members-view">
    <div class="cmv-container">
            <!-- Header: one word, one primary action. Channel name already lives
           in the breadcrumb; member counts are visible in the list itself. -->
      <header class="cmv-header">
        <div class="cmv-header-identity">
          <button
            type="button"
            class="cmv-channel-icon-btn"
            :class="{ 'is-editable': isAdmin }"
            :disabled="!isAdmin || uploadingChannelIcon"
            data-testid="cmv-channel-icon-btn"
            :title="isAdmin ? copy('点击更换频道头像（≤ 200 KB，超限自动压缩）', 'Click to change channel avatar (≤ 200 KB, auto-compressed)') : activeChannelName"
            @click="triggerChannelIconPicker"
          >
            <DenvAvatar
              :id="activeChannelId"
              :name="activeChannelName"
              :avatar="activeChannelAvatarUrl"
              kind="channel"
              :size="44"
              rounded="rounded"
            />
            <span v-if="isAdmin" class="cmv-channel-icon-overlay" aria-hidden="true">
              <Camera :size="13" />
            </span>
          </button>
          <input
            ref="channelIconInputRef"
            type="file"
            accept="image/png,image/jpeg,image/webp,image/gif"
            class="cmv-hidden-file"
            data-testid="cmv-channel-icon-input"
            @change="handleChannelIconSelected"
          />
          <div class="cmv-header-title-wrap">
            <h1 class="cmv-title">{{ activeChannelName }}</h1>
            <p class="cmv-subtitle">
              {{ activeChannelDescription || copy('频道主页与通讯录 — 选择群聊或成员发起对话', 'Channel Home & Directory — pick a group or contact to chat') }}
            </p>
          </div>
        </div>
        <div class="cmv-header-actions">
          <UiButton
            v-if="isAdmin"
            variant="outline"
            size="sm"
            class="cmv-inline-btn"
            data-testid="cmv-manage-channel-btn"
            @click="channelManageOpen = true"
          >
            <Settings :size="13" aria-hidden="true" />
            <span>{{ copy('频道管理', 'Manage') }}</span>
          </UiButton>
          <a
            v-if="isAdmin"
            :href="adminMembersHref"
            target="_blank"
            rel="noopener noreferrer"
            class="cmv-admin-link"
            data-testid="cmv-admin-members-link"
          >
            <span>{{ copy('权限管理', 'Roles & permissions') }}</span>
            <ArrowUpRight :size="11" aria-hidden="true" />
          </a>
          <button
            type="button"
            class="cmv-icon-btn"
            data-testid="cmv-refresh-btn"
            :disabled="refreshing || officeBridgeLoading"
            :aria-label="copy('刷新', 'Refresh')"
            :title="copy('刷新', 'Refresh')"
            @click="handleRefresh"
          >
            <RefreshCw :size="14" :class="{ 'cmv-spin': refreshing || officeBridgeLoading }" aria-hidden="true" />
          </button>
          <UiButton
            variant="outline"
            size="sm"
            class="cmv-inline-btn"
            data-testid="cmv-create-group-btn"
            @click="emit('open-create-group')"
          >
            <Users :size="13" aria-hidden="true" />
            <span>{{ copy('新建群聊', 'New group') }}</span>
          </UiButton>
          <UiButton
            variant="outline"
            size="sm"
            class="cmv-inline-btn"
            data-testid="cmv-new-companion-btn"
            @click="emit('open-new-companion')"
          >
            <Plus :size="13" aria-hidden="true" />
            <span>{{ copy('新建伙伴', 'New companion') }}</span>
          </UiButton>
          <UiButton
            v-if="currentBaseRole !== 'guest'"
            variant="default"
            size="sm"
            class="cmv-inline-btn"
            data-testid="cmv-invite-btn"
            @click="emit('open-invite')"
          >
            <UserPlus :size="13" aria-hidden="true" />
            <span>{{ copy('邀请成员', 'Invite') }}</span>
          </UiButton>
        </div>
      </header>

      <!-- Search owns its row, full width. No filter pills. -->
      <div class="cmv-toolbar">
        <div class="cmv-search-box">
          <Search :size="14" class="cmv-search-icon" aria-hidden="true" />
          <input
            v-model="searchQuery"
            type="text"
            class="cmv-search-input"
            data-testid="cmv-search-input"
            :placeholder="copy('搜索群聊、成员或 AI 伙伴', 'Search groups, members, or AI companions')"
          />
        </div>
      </div>

      <div v-if="actionError" class="cmv-error" role="alert" data-testid="cmv-error-banner">
        <AlertCircle :size="14" aria-hidden="true" />
        <span>{{ actionError }}</span>
      </div>

      <!-- Channel Groups / Rooms quick launcher -->
      <section class="cmv-rooms-block" data-testid="cmv-rooms-section">
        <div class="cmv-block-heading">
          <span>{{ copy('频道群聊与会话', 'Groups & Channels') }}</span>
          <span class="cmv-block-count">{{ channelRoomRows.length }}</span>
        </div>
        <div v-if="channelRoomRows.length > 0" class="cmv-rooms-grid">
          <button
            v-for="room in channelRoomRows"
            :key="room.id"
            type="button"
            class="cmv-room-card"
            :data-testid="`cmv-room-${room.id}`"
            @click="openRoomConversation(room.id)"
          >
            <span class="cmv-room-icon" aria-hidden="true">
              <Hash :size="14" />
            </span>
            <span class="cmv-room-copy">
              <strong class="cmv-room-title">{{ room.title }}</strong>
              <span class="cmv-room-preview">
                {{ room.last_preview_text || copy('点击进入群聊', 'Click to open conversation') }}
              </span>
            </span>
          </button>
        </div>
        <div v-else class="cmv-rooms-empty">
          <span>{{ copy('当前还没有群聊，点击右上角「新建群聊」或直接向下方成员发起私聊。', 'No group chats yet. Create a group above or message a contact below.') }}</span>
        </div>
      </section>

      <div class="cmv-block-heading">
        <span>{{ copy('成员与 AI 伙伴通讯录', 'Members & AI Companions') }}</span>
        <span class="cmv-block-count">{{ memberRows.length }}</span>
      </div>

      <!-- One merged member stream: humans and AI companions share a single
           list. Rows stay quiet; actions appear on hover. -->
      <section class="cmv-section" data-testid="cmv-member-stream">
        <template v-for="row in memberRows" :key="row.key">
          <!-- Human row -->
          <div
            v-if="row.kind === 'human'"
            class="cmv-row"
            :data-testid="`cmv-member-${row.member.user_id}`"
          >
            <button
              type="button"
              class="cmv-avatar-btn"
              :data-testid="`cmv-avatar-${row.member.user_id}`"
              @click="openHumanCard(row.member, $event)"
            >
              <DenvAvatar
                :id="row.member.user_id"
                :name="row.member.display_name || row.member.handle"
                :avatar="row.member.avatar_url || null"
                kind="user"
                rounded="circle"
                :size="32"
              />
              <span class="cmv-dot" :class="row.member.online ? 'is-online' : 'is-offline'" aria-hidden="true" />
            </button>

            <div class="cmv-row-copy" @click="openHumanCard(row.member, $event)">
              <div class="cmv-name-row">
                <strong class="cmv-name">{{ row.member.display_name || row.member.handle }}</strong>
                <span
                  v-if="isSelfMember(row.member)"
                  class="cmv-self-badge"
                  data-testid="cmv-self-badge"
                >
                  {{ copy('你', 'You') }}
                </span>
                <span
                  v-else-if="roleBadge(row.member.base_role)"
                  class="cmv-role-badge"
                  :class="{
                    'is-admin': normalizeRole(row.member.base_role) === 'owner' || normalizeRole(row.member.base_role) === 'admin',
                  }"
                >
                  {{ roleBadge(row.member.base_role) }}
                </span>
              </div>
              <div class="cmv-sub-row">
                <span class="cmv-handle">@{{ row.member.handle }}</span>
                <span v-if="row.member.status_text" class="cmv-status">{{ row.member.status_text }}</span>
              </div>
            </div>

            <!-- Self Guard: NEVER render DM or Star buttons on self! -->
            <div v-if="!isSelfMember(row.member)" class="cmv-row-actions">
              <button
                type="button"
                class="cmv-star-btn"
                :class="{ 'is-starred': row.member.starred }"
                :data-testid="`cmv-star-${row.member.user_id}`"
                :title="row.member.starred ? copy('取消星标', 'Unstar') : copy('星标联系人', 'Star')"
                @click="handleToggleStar(row.member)"
              >
                <Star :size="13" aria-hidden="true" />
              </button>
              <button
                type="button"
                class="cmv-act-btn"
                :data-testid="`cmv-dm-${row.member.user_id}`"
                @click="handleOpenDm(row.member)"
              >
                <MessageSquare :size="12" aria-hidden="true" />
                <span>{{ copy('私信', 'DM') }}</span>
              </button>
            </div>
          </div>

          <!-- AI companion row -->
          <div
            v-else
            class="cmv-row"
            :data-testid="`cmv-companion-${row.comp.companion_id}`"
          >
            <button
              type="button"
              class="cmv-avatar-btn"
              :data-testid="`cmv-companion-avatar-${row.comp.companion_id}`"
              @click="openCompanionCard(row.comp, $event)"
            >
              <DenvAvatar
                :id="row.comp.companion_id"
                :name="row.comp.name"
                :avatar="row.comp.avatar || null"
                kind="agent"
                rounded="rounded"
                :size="32"
              />
              <span
                v-if="row.comp.online !== undefined"
                class="cmv-dot"
                :class="row.comp.online && !row.comp.paused ? 'is-online' : 'is-offline'"
                aria-hidden="true"
              />
            </button>

            <div class="cmv-row-copy" @click="openCompanionCard(row.comp, $event)">
              <div class="cmv-name-row">
                <strong class="cmv-name">{{ row.comp.name }}</strong>
              </div>
              <div class="cmv-sub-row">
                <span class="cmv-handle">{{ companionSubtitle(row.comp) }}</span>
              </div>
            </div>

            <div class="cmv-row-actions">
              <button
                type="button"
                class="cmv-act-btn"
                :data-testid="`cmv-chat-companion-${row.comp.companion_id}`"
                @click="handleOpenCompanionChat(row.comp)"
              >
                <MessageSquare :size="12" aria-hidden="true" />
                <span>{{ copy('对话', 'Chat') }}</span>
              </button>
            </div>
          </div>
        </template>

        <p v-if="memberRows.length === 0" class="cmv-empty">
          {{ copy('没有匹配的成员', 'No matching members') }}
        </p>

        <!-- The only AI empty state: a ghost row that is itself the action. -->
        <button
          type="button"
          class="cmv-ghost-row"
          data-testid="cmv-new-companion-btn"
          @click="emit('open-new-companion')"
        >
          <Plus :size="14" aria-hidden="true" />
          <span class="cmv-ghost-title">{{ copy('新建 AI 伙伴', 'New AI companion') }}</span>
          <span class="cmv-ghost-sub">{{ copy('连接 TinadecOffice 后自动同步到这里', 'Synced here once TinadecOffice is connected') }}</span>
        </button>
      </section>
    </div>

    <ChannelManageModal
      :open="channelManageOpen"
      :channel-name="activeChannelName"
      @close="channelManageOpen = false"
    />
  </section>
</template>

<style scoped>
.cmv-shell {
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  padding: 20px 24px 32px;
  color: var(--text-primary);
}

.cmv-container {
  max-width: 980px;
  min-width: 0;
  width: 100%;
  margin: 0 auto;
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.cmv-header {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
}

.cmv-header-identity {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 12px;
  min-width: 0;
  flex: 1 1 auto;
}

.cmv-channel-icon-btn {
  position: relative;
  flex: none;
  padding: 0;
  border: 0;
  background: transparent;
  border-radius: 10px;
  cursor: default;
}

.cmv-channel-icon-btn.is-editable {
  cursor: pointer;
}

.cmv-channel-icon-overlay {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 10px;
  background: rgba(0, 0, 0, 0.48);
  color: #ffffff;
  opacity: 0;
  transition: opacity 0.14s ease;
  pointer-events: none;
}

.cmv-channel-icon-btn.is-editable:hover .cmv-channel-icon-overlay,
.cmv-channel-icon-btn.is-editable:focus-visible .cmv-channel-icon-overlay {
  opacity: 1;
}

.cmv-hidden-file {
  display: none;
}

.cmv-title {
  margin: 0;
  font-size: 20px;
  font-weight: 650;
  letter-spacing: -0.01em;
}

.cmv-header-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
}

.cmv-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  white-space: nowrap;
}

.cmv-inline-btn :deep(svg) {
  flex-shrink: 0;
}

/* The admin-console link is a quiet text link, not a button — it is a rare
   destination, it should not compete with inviting. */
.cmv-admin-link {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 3px;
  padding: 2px 4px;
  color: var(--text-muted);
  font-size: 11.5px;
  font-weight: 500;
  text-decoration: none;
  white-space: nowrap;
}

.cmv-admin-link svg {
  flex-shrink: 0;
}

.cmv-admin-link:hover {
  color: var(--text-primary);
}

.cmv-icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: 7px;
  border: 1px solid var(--border-card);
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.cmv-icon-btn:hover:not(:disabled) {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.cmv-icon-btn:disabled {
  opacity: 0.5;
  cursor: default;
}

.cmv-spin {
  animation: cmvSpin 0.9s linear infinite;
}

@keyframes cmvSpin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

.cmv-toolbar {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
}

.cmv-search-box {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  height: 36px;
  padding: 0 12px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.cmv-search-icon {
  flex: none;
  color: var(--text-muted);
}

.cmv-search-input {
  flex: 1 1 auto;
  min-width: 0;
  border: 0;
  outline: none;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12.5px;
}

.cmv-error {
  display: flex;
  flex-direction: row;
  align-items: center;
  gap: 7px;
  padding: 9px 12px;
  border-radius: 9px;
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
  font-size: 12px;
}

.cmv-error svg {
  flex-shrink: 0;
}

.cmv-section {
  display: flex;
  flex-direction: column;
  gap: 1px;
}

/* Rows, not cards: the list reads like a roster, not a dashboard. */
.cmv-row {
  position: relative;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 10px;
  padding: 7px 8px;
  min-width: 0;
  border-radius: 9px;
}

.cmv-row:hover {
  background: var(--surface-hover);
}

/* Actions hide until the row is hovered or focused — the resting list
   carries zero button chrome. Opacity goes on the buttons themselves so a
   starred member's star can stay visible as state. */
.cmv-row-actions {
  flex: none;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
}

.cmv-row-actions > * {
  opacity: 0;
  transition: opacity 100ms ease;
}

.cmv-row:hover .cmv-row-actions > *,
.cmv-row:focus-within .cmv-row-actions > *,
.cmv-row-actions > .is-starred {
  opacity: 1;
}

@media (hover: none) {
  .cmv-row-actions > * {
    opacity: 1;
  }
}

.cmv-act-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 24px;
  padding: 0 9px;
  border-radius: 6px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-primary);
  font: inherit;
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
}

.cmv-act-btn:hover {
  background: var(--surface-button-hover, var(--surface-hover));
  border-color: var(--border-default);
}

.cmv-act-btn svg {
  flex-shrink: 0;
}

.cmv-sub-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: baseline;
  gap: 8px;
  min-width: 0;
}

/* The only AI empty state — a ghost row that is itself the action. */
.cmv-ghost-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  box-sizing: border-box;
  width: 100%;
  min-width: 0;
  margin-top: 6px;
  padding: 9px 8px;
  border-radius: 9px;
  border: 1px dashed var(--border-card);
  background: transparent;
  color: var(--text-muted);
  font: inherit;
  cursor: pointer;
  text-align: left;
}

.cmv-ghost-row:hover {
  border-color: var(--border-default);
  color: var(--text-primary);
  background: var(--surface-hover);
}

.cmv-ghost-row svg {
  flex-shrink: 0;
}

.cmv-ghost-title {
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
}

.cmv-ghost-sub {
  font-size: 12px;
  color: var(--text-muted);
  white-space: normal;
  overflow-wrap: anywhere;
}

.cmv-avatar-btn {
  position: relative;
  flex: none;
  padding: 0;
  border: 0;
  background: transparent;
  cursor: pointer;
}

.cmv-dot {
  position: absolute;
  right: -1px;
  bottom: -1px;
  width: 9px;
  height: 9px;
  border-radius: 999px;
  border: 2px solid var(--bg-primary);
}

.cmv-dot.is-online {
  background: var(--accent-success, #22c55e);
}

.cmv-dot.is-offline {
  background: var(--text-muted);
}

.cmv-row-copy {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
  cursor: pointer;
}

.cmv-name-row {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.cmv-name {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.cmv-self-badge {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  padding: 1px 6px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--accent-primary) 14%, transparent);
  color: var(--accent-primary);
  font-size: 10.5px;
  font-weight: 600;
  white-space: nowrap;
}

.cmv-role-badge {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 3px;
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: transparent;
  font-size: 10.5px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.cmv-role-badge.is-admin {
  color: var(--text-primary);
  font-weight: 600;
}

.cmv-handle {
  font-size: 11.5px;
  color: var(--text-muted);
}

.cmv-status {
  font-size: 11.5px;
  color: var(--text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.cmv-star-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border-radius: 6px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.cmv-star-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.cmv-star-btn.is-starred {
  color: var(--accent-warning, #b58a00);
}

.cmv-empty {
  margin: 0;
  padding: 16px 8px;
  font-size: 12px;
  color: var(--text-muted);
}

.cmv-header-title-wrap {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.cmv-subtitle {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.cmv-rooms-block {
  display: flex;
  flex-direction: column;
  min-width: 0;
  gap: 8px;
}

.cmv-block-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-muted);
  padding: 4px 2px 0;
}

.cmv-block-count {
  font-variant-numeric: tabular-nums;
  font-weight: 500;
}

.cmv-rooms-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(210px, 1fr));
  min-width: 0;
  gap: 8px;
}

.cmv-room-card {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  max-width: 100%;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
  color: var(--text-primary);
  text-align: left;
  cursor: pointer;
  overflow: hidden;
  transition: background 0.14s ease, border-color 0.14s ease;
}

.cmv-room-card:hover {
  background: var(--bg-hover);
  border-color: var(--border-default);
}

.cmv-room-icon {
  width: 30px;
  height: 30px;
  border-radius: 8px;
  background: var(--bg-tertiary);
  color: var(--text-secondary);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.cmv-room-copy {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-width: 0;
  gap: 2px;
  overflow: hidden;
}

.cmv-room-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.cmv-room-preview {
  font-size: 11.5px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.cmv-rooms-empty {
  padding: 12px 14px;
  border-radius: 10px;
  border: 1px dashed var(--border-dashed, var(--border-default));
  font-size: 12px;
  color: var(--text-muted);
}

@media (max-width: 768px) {
  .cmv-shell {
    padding: 14px 12px 28px;
  }

  .cmv-container {
    gap: 14px;
  }

  .cmv-header {
    flex-direction: column;
    align-items: stretch;
    gap: 10px;
  }

  .cmv-title {
    font-size: 18px;
  }

  .cmv-subtitle {
    white-space: normal;
    line-height: 1.45;
  }

  .cmv-header-actions {
    flex-wrap: wrap;
    gap: 6px;
  }

  .cmv-inline-btn {
    min-height: 32px;
  }

  .cmv-rooms-grid {
    grid-template-columns: 1fr;
  }

  .cmv-row {
    gap: 8px;
    padding: 8px 6px;
  }

  .cmv-status {
    white-space: normal;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
  }

  .cmv-ghost-row {
    flex-wrap: wrap;
    gap: 4px 8px;
    padding: 10px 12px;
    text-align: left;
  }

  .cmv-ghost-sub {
    width: 100%;
    padding-left: 22px;
  }
}
</style>
