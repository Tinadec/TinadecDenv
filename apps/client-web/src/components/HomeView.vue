<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  Bot,
  CalendarCheck,
  Compass,
  ContactRound,
  FileArchive,
  Inbox,
  MessageSquare,
  RefreshCw,
  Search,
  Star,
  UserCheck,
  Users,
} from '@lucide/vue'
import type {
  DmMessageDto,
  MessageDto,
  MessageKind,
  TodayInboxItemDto,
} from '@denv/ui-core/generated/contracts.gen'
import { UiBadge, UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import { openBusinessCard } from '../lib/businessCard'
import { joinedChannels } from '../lib/channelRegistry'
import { session } from '../lib/client'
import {
  globalCompanions,
  globalDirectoryErrorList,
  globalDirectoryLoading,
  globalHumanMembers,
  refreshGlobalDirectory,
  type AggregatedCompanion,
  type AggregatedHumanMember,
} from '../lib/globalDirectory'
import {
  acceptFriendRequest,
  directory,
  dmMessages,
  dms,
  friends,
  loadDirectory,
  loadDmMessages,
  loadDms,
  loadFriends,
  loadToday,
  officialAvailable,
  officialError,
  todayItems,
} from '../lib/home'
import { usePrefs } from '../lib/prefs'
import { updateDirectoryMemberPrefs } from '../lib/realApi'
import { useWorkspaceStore } from '../stores/workspace'
import {
  DenvAvatar,
  DenvComposer,
  DenvMessageStream,
  toggleReactionList,
  type ChatAuthorProfile,
  type ChatMessageReaction,
  type ChatQuotedMessage,
  type DenvComposerSubmitPayload,
} from '@denv/chat-kit'

const emit = defineEmits<{
  (event: 'open-join-channel'): void
  (event: 'open-new-companion'): void
}>()

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const { prefs } = usePrefs()

type HomeTab = 'directory' | 'friends' | 'today' | 'discovery'
const tab = ref<HomeTab>('directory')

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

// ---- Global Directory State (Aggregated across ALL joined channels/servers) ----
type GlobalDirFilter = 'all' | 'friends' | 'companions'
const dirFilter = ref<GlobalDirFilter>('all')
const dirChannelFilter = ref<string>('all')
const dirSearch = ref('')
const dirActionError = ref('')

// One merged roster stream: humans first (self pinned, then online-first),
// AI companions sink to the bottom. Sections and per-kind headers are gone.
type DirRow =
  | { kind: 'human'; key: string; member: AggregatedHumanMember }
  | { kind: 'companion'; key: string; comp: AggregatedCompanion }

function humanMatches(m: AggregatedHumanMember, q: string): boolean {
  return (
    (m.display_name || '').toLowerCase().includes(q) ||
    (m.handle || '').toLowerCase().includes(q) ||
    (m.channelName || '').toLowerCase().includes(q)
  )
}

function companionMatches(c: AggregatedCompanion, q: string): boolean {
  return (
    c.name.toLowerCase().includes(q) ||
    (c.role_summary || '').toLowerCase().includes(q) ||
    (c.node_name || '').toLowerCase().includes(q) ||
    (c.channelName || '').toLowerCase().includes(q) ||
    (c.capabilities || []).some((cap) => cap.toLowerCase().includes(q))
  )
}

function companionOnline(c: AggregatedCompanion): boolean {
  return Boolean(c.online && !c.paused)
}

const dirRows = computed<DirRow[]>(() => {
  const q = dirSearch.value.trim().toLowerCase()
  const inScope = (entryId: string) => dirChannelFilter.value === 'all' || entryId === dirChannelFilter.value

  const humans = globalHumanMembers.value.filter((m) => {
    if (dirFilter.value === 'companions') return false
    if (!inScope(m.channelEntryId)) return false
    if (dirFilter.value === 'friends' && !m.starred && !m.is_friend) return false
    return !q || humanMatches(m, q)
  })
  const isSelf = (m: AggregatedHumanMember) => isSelfGlobalMember(m)
  humans.sort((a, b) => {
    const sa = isSelf(a) ? 0 : 1
    const sb = isSelf(b) ? 0 : 1
    if (sa !== sb) return sa - sb
    const oa = a.online ? 0 : 1
    const ob = b.online ? 0 : 1
    if (oa !== ob) return oa - ob
    return (a.display_name || a.handle).localeCompare(b.display_name || b.handle)
  })

  const comps = globalCompanions.value.filter((c) => {
    if (dirFilter.value === 'friends') return false
    if (!inScope(c.channelEntryId)) return false
    return !q || companionMatches(c, q)
  })
  comps.sort((a, b) => {
    const oa = companionOnline(a) ? 0 : 1
    const ob = companionOnline(b) ? 0 : 1
    if (oa !== ob) return oa - ob
    return a.name.localeCompare(b.name)
  })

  return [
    ...humans.map((m): DirRow => ({ kind: 'human', key: `human:${m.channelEntryId}:${m.user_id}`, member: m })),
    ...comps.map((c): DirRow => ({ kind: 'companion', key: `companion:${c.channelEntryId}:${c.companion_id}`, comp: c })),
  ]
})

// Only non-default roles earn a badge — a "member" badge on every row is noise.
function dirRoleBadge(role?: string): string | null {
  const r = (role ?? 'member').trim().toLowerCase()
  if (r === 'owner') return copy('拥有者', 'Owner')
  if (r === 'admin') return copy('管理员', 'Admin')
  if (r === 'guest') return copy('访客', 'Guest')
  return null
}

// Channel scoping collapses into one quiet select next to the search box;
// with a single joined channel it does not render at all.
const dirScopeOptions = computed(() => [
  { value: 'all', label: copy('全部频道', 'All channels') },
  ...joinedChannels.value.map((ch) => ({ value: ch.id, label: ch.name })),
])
const showScopeSelect = computed(() => joinedChannels.value.length > 1)

function isSelfGlobalMember(member: AggregatedHumanMember): boolean {
  if (selfUserId.value && member.user_id === selfUserId.value) return true
  const ch = joinedChannels.value.find((c) => c.id === member.channelEntryId)
  return Boolean(ch?.userId && member.user_id === ch.userId)
}

function openGlobalHumanCard(member: AggregatedHumanMember, event: MouseEvent): void {
  openBusinessCard(
    {
      id: member.user_id,
      kind: 'user',
      name: member.display_name || member.handle,
      handle: member.handle,
      avatar: member.avatar_url || null,
      role: member.base_role,
      bio: member.status_text || member.note || '',
      online: Boolean(member.online),
      starred: Boolean(member.starred),
      dmConversationId: member.dm_conversation_id,
      channelEntryId: member.channelEntryId,
      channelName: member.channelName,
      hostMode: member.hostMode,
    },
    event.currentTarget as HTMLElement | null,
  )
}

function openGlobalCompanionCard(comp: AggregatedCompanion, event: MouseEvent): void {
  openBusinessCard(
    {
      id: comp.companion_id,
      kind: 'companion',
      name: comp.name,
      avatar: comp.avatar || null,
      roleSummary: comp.role_summary,
      online: Boolean(comp.online && !comp.paused),
      capabilities: comp.capabilities,
      nodeName: comp.node_name,
      hostLabel: comp.host_label,
      nodeId: comp.node_id,
      channelEntryId: comp.channelEntryId,
      channelName: comp.channelName,
      hostMode: comp.hostMode,
    },
    event.currentTarget as HTMLElement | null,
  )
}

async function handleGlobalHumanDm(member: AggregatedHumanMember): Promise<void> {
  dirActionError.value = ''
  try {
    await workspace.openMemberDm(member.user_id, member.display_name || member.handle, member.channelEntryId)
  } catch (err: unknown) {
    dirActionError.value = err instanceof Error ? err.message : String(err)
  }
}

function handleGlobalCompanionDm(comp: AggregatedCompanion): void {
  workspace.openAgentDm(comp.companion_id, comp.channelEntryId)
}

async function handleToggleGlobalStar(member: AggregatedHumanMember): Promise<void> {
  const ch = joinedChannels.value.find((c) => c.id === member.channelEntryId)
  if (!ch) return
  try {
    const updated = await updateDirectoryMemberPrefs(
      member.user_id,
      { starred: !member.starred },
      { baseUrl: ch.baseUrl, token: ch.accessToken },
    )
    globalHumanMembers.value = globalHumanMembers.value.map((m) =>
      m.user_id === member.user_id && m.channelEntryId === member.channelEntryId
        ? { ...m, starred: updated.starred }
        : m,
    )
  } catch (err: unknown) {
    dirActionError.value = err instanceof Error ? err.message : String(err)
  }
}

// ---- Friends / DMs / Today / Discovery State ----
const searchQuery = ref('')
const activeDmId = ref<string | null>(null)
const dmDraft = ref('')
const dmQuotedMessage = ref<ChatQuotedMessage | null>(null)
const dmEditingMessageId = ref<string | null>(null)
const dmReactions = ref<Record<string, ChatMessageReaction[]>>({})
const dmLocalEdits = ref<Record<string, { body?: string; edited?: boolean; deleted?: boolean }>>({})
const localDmMessages = ref<Record<string, MessageDto[]>>({})
const dmStreamRef = ref<InstanceType<typeof DenvMessageStream> | null>(null)
const dmComposerRef = ref<InstanceType<typeof DenvComposer> | null>(null)

const selfUserId = computed(() => workspace.selfUserId || session.userId || '')

const incomingRequests = computed(() => friends.value?.incoming_requests ?? [])
const friendRows = computed(() => friends.value?.friends ?? [])

const activeFriend = computed(() =>
  friendRows.value.find((f) => f.dm_conversation_id === activeDmId.value) ?? null,
)

const discoveryChannels = computed(() => directory.value?.channels ?? [])
const discoveryAgents = computed(() => directory.value?.agents ?? [])

const discoveryEmpty = computed(
  () =>
    discoveryChannels.value.length === 0
    && discoveryAgents.value.length === 0
    && (!officialAvailable || directory.value !== null || officialError.value !== null),
)

function todayItemTestId(item: TodayInboxItemDto): string {
  return `today-item-${item.id}`
}

function jumpTo(item: TodayInboxItemDto): void {
  if (item.conversation_id === undefined) return
  workspace.selectSpace(item.channel_id)
  workspace.selectConversation(item.conversation_id)
}

async function openDm(dmId: string): Promise<void> {
  activeDmId.value = dmId
  dmQuotedMessage.value = null
  dmEditingMessageId.value = null
  await loadDmMessages(dmId)
  void nextTick(() => dmStreamRef.value?.scrollToBottom())
}

function dmBody(message: DmMessageDto): string {
  const text = message.body_json.text
  return typeof text === 'string' ? text : JSON.stringify(message.body_json)
}

const unifiedDmMessages = computed<MessageDto[]>(() => {
  const dmId = activeDmId.value
  if (!dmId) return []
  const remote = (dmMessages.value?.items ?? []).map<MessageDto>((msg) => ({
    id: msg.id,
    channel_id: workspace.activeChannelId,
    conversation_id: dmId,
    seq: msg.seq,
    sender_kind: 'user',
    sender_id: msg.sender_id,
    client_msg_id: msg.client_msg_id,
    kind: (msg.kind === 'text' ? 'text' : msg.kind) as MessageKind,
    body_text: dmBody(msg),
    payload_json: { ...msg.body_json, dm_kind: msg.kind },
    created_at: msg.created_at,
  }))
  const local = localDmMessages.value[dmId] ?? []
  const seen = new Set(remote.map((m) => m.client_msg_id))
  return [...remote, ...local.filter((m) => !seen.has(m.client_msg_id))]
    .sort((a, b) => a.seq - b.seq || a.created_at - b.created_at)
    .map((msg) => {
      const override = dmLocalEdits.value[msg.id]
      if (!override) return msg
      return {
        ...msg,
        body_text: override.deleted ? '' : (override.body ?? msg.body_text),
        payload_json: {
          ...(msg.payload_json ?? {}),
          ...(override.edited ? { edited: true } : {}),
          ...(override.deleted ? { recalled: true, deleted: true } : {}),
        },
      }
    })
})

function resolveDmAuthor(message: MessageDto): ChatAuthorProfile {
  if (message.sender_id === selfUserId.value) {
    return {
      id: selfUserId.value,
      name: workspace.principalName(selfUserId.value),
      avatar: workspace.principalAvatar(selfUserId.value),
      kind: 'user',
    }
  }
  const friend = friendRows.value.find((f) => f.user.id === message.sender_id)?.user
  return {
    id: message.sender_id,
    name: friend?.display_name ?? workspace.principalName(message.sender_id),
    avatar: friend?.avatar_url ?? workspace.principalAvatar(message.sender_id),
    kind: 'user',
  }
}

function onDmQuote(payload: { message: MessageDto; authorName: string; quoted: ChatQuotedMessage }): void {
  dmQuotedMessage.value = payload.quoted
  dmComposerRef.value?.focus()
}

function onDmReact(payload: { message: MessageDto; emoji: string }): void {
  const current = dmReactions.value[payload.message.id] ?? []
  dmReactions.value = {
    ...dmReactions.value,
    [payload.message.id]: toggleReactionList(current, payload.emoji, selfUserId.value),
  }
}

function onDmEditStart(message: MessageDto): void {
  if (message.sender_id !== selfUserId.value) return
  dmEditingMessageId.value = message.id
}

function onDmEditSave(payload: { message: MessageDto; body: string }): void {
  const trimmed = payload.body.trim()
  if (!trimmed) return
  dmLocalEdits.value = {
    ...dmLocalEdits.value,
    [payload.message.id]: { body: trimmed, edited: true },
  }
  dmEditingMessageId.value = null
}

function onDmDelete(message: MessageDto): void {
  if (message.sender_id !== selfUserId.value) return
  dmLocalEdits.value = {
    ...dmLocalEdits.value,
    [message.id]: { deleted: true },
  }
  if (dmEditingMessageId.value === message.id) dmEditingMessageId.value = null
}

function onDmEditLastOwn(): void {
  for (let i = unifiedDmMessages.value.length - 1; i >= 0; i -= 1) {
    const msg = unifiedDmMessages.value[i]!
    if (msg.sender_id === selfUserId.value && !msg.payload_json?.recalled) {
      dmEditingMessageId.value = msg.id
      return
    }
  }
}

async function handleSendDm(payload: DenvComposerSubmitPayload): Promise<void> {
  const text = payload.body.trim()
  const attachments = payload.attachments ?? []
  const dmId = activeDmId.value
  if ((text === '' && attachments.length === 0) || dmId === null) return
  dmDraft.value = ''
  const quote = payload.quotedMessage ?? dmQuotedMessage.value
  dmQuotedMessage.value = null

  const clientMsgId = `dm_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`
  const existing = unifiedDmMessages.value
  const nextSeq = existing.reduce((max, m) => Math.max(max, m.seq), 0) + 1
  const payloadJson: Record<string, unknown> = { dm_kind: 'text' }
  if (quote) payloadJson.quoted_message = quote
  if (attachments.length > 0) {
    payloadJson.attachments = attachments.map((att) => ({
      id: att.id,
      name: att.name,
      mimeType: att.mimeType,
      size: att.size,
      url: att.url ?? att.previewUrl ?? null,
      previewUrl: att.previewUrl ?? att.url ?? null,
      isImage: att.isImage,
    }))
  }

  const optimistic: MessageDto = {
    id: `local_${clientMsgId}`,
    channel_id: workspace.activeChannelId,
    conversation_id: dmId,
    seq: nextSeq,
    sender_kind: 'user',
    sender_id: selfUserId.value,
    client_msg_id: clientMsgId,
    reply_to_id: quote?.messageId,
    kind: 'text',
    body_text: text,
    payload_json: payloadJson,
    created_at: Date.now(),
  }

  localDmMessages.value = {
    ...localDmMessages.value,
    [dmId]: [...(localDmMessages.value[dmId] ?? []), optimistic],
  }
  void nextTick(() => dmStreamRef.value?.scrollToBottom())

  try {
    await fetch(`/api/v1/dms/${encodeURIComponent(dmId)}/messages`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        ...(session.accessToken ? { Authorization: `Bearer ${session.accessToken}` } : {}),
      },
      body: JSON.stringify({
        client_msg_id: clientMsgId,
        kind: 'text',
        body: text || `[${attachments.length} attachment(s)]`,
      }),
    })
  } catch {
    // Keep optimistic row visible on transient error.
  }
}

function dmCardKind(message: MessageDto): string {
  const raw = message.payload_json?.dm_kind
  return typeof raw === 'string' && raw ? raw : message.kind
}

async function runSearch(): Promise<void> {
  await loadDirectory(searchQuery.value)
}

watch(tab, async (next) => {
  if (next === 'directory') await refreshGlobalDirectory()
  else if (next === 'today') await loadToday()
  else if (next === 'friends') {
    await loadFriends()
    await loadDms()
  } else await loadDirectory()
})

onMounted(async () => {
  await Promise.all([refreshGlobalDirectory(), loadToday()])
})
</script>

<template>
  <section class="home-view" data-testid="home-content">
    <nav class="home-tabs" role="tablist">
      <UiButton
        :variant="tab === 'directory' ? 'default' : 'outline'"
        size="sm"
        class="home-tab-btn"
        data-testid="home-tab-directory"
        :aria-pressed="tab === 'directory'"
        @click="tab = 'directory'"
      >
        <ContactRound :size="14" aria-hidden="true" />
        <span>{{ copy('全体通讯录', 'Global Directory') }}</span>
      </UiButton>
      <UiButton
        :variant="tab === 'friends' ? 'default' : 'outline'"
        size="sm"
        class="home-tab-btn"
        data-testid="home-tab-friends"
        :aria-pressed="tab === 'friends'"
        @click="tab = 'friends'"
      >
        <Users :size="14" aria-hidden="true" />
        <span>{{ copy('私聊消息', 'Direct Messages') }}</span>
      </UiButton>
      <UiButton
        :variant="tab === 'today' ? 'default' : 'outline'"
        size="sm"
        class="home-tab-btn"
        data-testid="home-tab-today"
        :aria-pressed="tab === 'today'"
        @click="tab = 'today'"
      >
        <CalendarCheck :size="14" aria-hidden="true" />
        <span>{{ t('home.tabToday') }}</span>
      </UiButton>
      <UiButton
        :variant="tab === 'discovery' ? 'default' : 'outline'"
        size="sm"
        class="home-tab-btn"
        data-testid="home-tab-discovery"
        :aria-pressed="tab === 'discovery'"
        @click="tab = 'discovery'"
      >
        <Compass :size="14" aria-hidden="true" />
        <span>{{ t('home.tabDiscovery') }}</span>
      </UiButton>
    </nav>

    <Transition name="home-tab-fade" mode="out-in">
      <!-- Tab 1: Global Directory. One toolbar, one roster stream — the tab
           already says what this page is, so there is no title block. -->
      <div v-if="tab === 'directory'" key="directory" class="home-panel home-global-dir" data-testid="home-global-directory">
        <div class="gdir-toolbar">
          <div class="gdir-search-box">
            <Search :size="14" class="gdir-search-icon" aria-hidden="true" />
            <input
              v-model="dirSearch"
              type="text"
              class="gdir-search-input"
              data-testid="directory-search-input"
              :placeholder="copy('搜索成员或 AI 伙伴…', 'Search members or AI companions…')"
            />
          </div>

          <UiSelectField
            v-if="showScopeSelect"
            v-model="dirChannelFilter"
            :options="dirScopeOptions"
            class="gdir-scope-select"
            data-testid="gdir-scope-select"
          />

          <div class="gdir-filter-bar" role="tablist">
            <button
              type="button"
              role="tab"
              class="gdir-pill"
              :class="{ 'is-active': dirFilter === 'all' }"
              data-testid="gdir-filter-all"
              @click="dirFilter = 'all'"
            >
              <span>{{ copy('全部', 'All') }}</span>
            </button>
            <button
              type="button"
              role="tab"
              class="gdir-pill"
              :class="{ 'is-active': dirFilter === 'friends' }"
              data-testid="gdir-filter-friends"
              @click="dirFilter = 'friends'"
            >
              <span>{{ copy('星标', 'Starred') }}</span>
            </button>
            <button
              type="button"
              role="tab"
              class="gdir-pill"
              :class="{ 'is-active': dirFilter === 'companions' }"
              data-testid="gdir-filter-companions"
              @click="dirFilter = 'companions'"
            >
              <span>{{ copy('AI', 'AI') }}</span>
            </button>
          </div>

          <button
            type="button"
            class="gdir-refresh-btn"
            :title="copy('刷新全体通讯录', 'Refresh directory')"
            :aria-label="copy('刷新全体通讯录', 'Refresh directory')"
            data-testid="gdir-refresh-btn"
            @click="refreshGlobalDirectory()"
          >
            <RefreshCw :size="14" :class="{ 'gdir-spin': globalDirectoryLoading }" aria-hidden="true" />
          </button>

          <UiButton
            variant="default"
            size="sm"
            class="home-inline-btn gdir-new-companion-btn"
            data-testid="home-new-companion-btn"
            @click="emit('open-new-companion')"
          >
            <Bot :size="13" aria-hidden="true" />
            <span>{{ copy('新建伙伴', 'New companion') }}</span>
          </UiButton>
        </div>

        <!-- Isolated Per-Channel Error Banners (never blocks healthy channels!) -->
        <div
          v-for="chErr in globalDirectoryErrorList"
          :key="chErr.channelEntryId"
          class="gdir-error-banner"
          role="alert"
          :data-testid="`gdir-channel-error-${chErr.channelEntryId}`"
        >
          <AlertCircle :size="14" aria-hidden="true" />
          <span class="gdir-error-text">
            <strong>{{ chErr.channelName }}</strong>: {{ chErr.message }}
          </span>
          <UiButton variant="outline" size="xs" class="home-inline-btn" @click="refreshGlobalDirectory()">
            <RefreshCw :size="12" aria-hidden="true" />
            <span>{{ copy('重试', 'Retry') }}</span>
          </UiButton>
        </div>

        <div v-if="dirActionError" class="gdir-error-banner" role="alert" data-testid="dir-dm-error-banner">
          <AlertCircle :size="14" aria-hidden="true" />
          <span class="gdir-error-text">{{ dirActionError }}</span>
        </div>

        <!-- One merged roster stream. Rows stay quiet; actions appear on
             hover, starred stars stay visible as state. -->
        <section class="gdir-stream">
          <template v-for="row in dirRows" :key="row.key">
            <!-- Human row -->
            <div
              v-if="row.kind === 'human'"
              class="gdir-row"
              :data-testid="`directory-member-${row.member.user_id}`"
            >
              <button
                type="button"
                class="gdir-avatar-btn"
                :data-testid="`directory-avatar-${row.member.user_id}`"
                @click="openGlobalHumanCard(row.member, $event)"
              >
                <DenvAvatar
                  :id="row.member.user_id"
                  :name="row.member.display_name || row.member.handle"
                  :avatar="row.member.avatar_url || null"
                  kind="user"
                  rounded="circle"
                  :size="32"
                />
                <span class="gdir-dot" :class="row.member.online ? 'is-online' : 'is-offline'" aria-hidden="true" />
              </button>

              <div class="gdir-row-copy" @click="openGlobalHumanCard(row.member, $event)">
                <div class="gdir-name-row">
                  <strong class="gdir-name">{{ row.member.display_name || row.member.handle }}</strong>
                  <span
                    v-if="isSelfGlobalMember(row.member)"
                    class="gdir-self-badge"
                    data-testid="gdir-self-badge"
                  >
                    {{ copy('你', 'You') }}
                  </span>
                  <span v-else-if="dirRoleBadge(row.member.base_role)" class="gdir-role-badge">{{ dirRoleBadge(row.member.base_role) }}</span>
                </div>
                <div class="gdir-sub-row">
                  <span class="gdir-sub">@{{ row.member.handle }}</span>
                  <span class="gdir-channel-text">{{ row.member.channelName }}</span>
                </div>
              </div>

              <!-- Self Guard: NEVER render Star or DM buttons on self! -->
              <div v-if="!isSelfGlobalMember(row.member)" class="gdir-row-actions">
                <button
                  type="button"
                  class="gdir-star-btn"
                  :class="{ 'is-starred': row.member.starred }"
                  :data-testid="`directory-star-${row.member.user_id}`"
                  :title="row.member.starred ? copy('取消星标', 'Unstar') : copy('星标联系人', 'Star')"
                  :aria-label="row.member.starred ? copy('取消星标', 'Unstar') : copy('星标联系人', 'Star')"
                  @click="handleToggleGlobalStar(row.member)"
                >
                  <Star :size="13" aria-hidden="true" />
                </button>
                <button
                  type="button"
                  class="gdir-dm-btn"
                  :data-testid="`directory-dm-${row.member.user_id}`"
                  @click="handleGlobalHumanDm(row.member)"
                >
                  <MessageSquare :size="12" aria-hidden="true" />
                  <span>{{ copy('私信', 'DM') }}</span>
                </button>
              </div>
            </div>

            <!-- AI companion row: rounded-square avatar distinguishes it. -->
            <div
              v-else
              class="gdir-row"
              :data-testid="`directory-companion-${row.comp.companion_id}`"
            >
              <button
                type="button"
                class="gdir-avatar-btn"
                :data-testid="`directory-companion-avatar-${row.comp.companion_id}`"
                @click="openGlobalCompanionCard(row.comp, $event)"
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
                  class="gdir-dot"
                  :class="companionOnline(row.comp) ? 'is-online' : 'is-offline'"
                  aria-hidden="true"
                />
              </button>

              <div class="gdir-row-copy" @click="openGlobalCompanionCard(row.comp, $event)">
                <div class="gdir-name-row">
                  <strong class="gdir-name">{{ row.comp.name }}</strong>
                </div>
                <div class="gdir-sub-row">
                  <span class="gdir-sub">{{ row.comp.role_summary || row.comp.node_name || copy('AI 伙伴', 'AI companion') }}</span>
                  <span class="gdir-channel-text">{{ row.comp.channelName }}</span>
                </div>
              </div>

              <div class="gdir-row-actions">
                <button
                  type="button"
                  class="gdir-dm-btn"
                  :data-testid="`directory-companion-dm-${row.comp.companion_id}`"
                  @click="handleGlobalCompanionDm(row.comp)"
                >
                  <MessageSquare :size="12" aria-hidden="true" />
                  <span>{{ copy('对话', 'Chat') }}</span>
                </button>
              </div>
            </div>
          </template>

          <p v-if="dirRows.length === 0" class="home-empty" data-testid="directory-humans-empty">
            {{ copy('没有匹配的成员。', 'No matching members.') }}
          </p>

          <!-- The only AI empty state: a ghost row that is itself the action. -->
          <button
            v-if="globalCompanions.length === 0 && dirFilter !== 'friends'"
            type="button"
            class="gdir-ghost-row"
            data-testid="directory-companion-ghost"
            @click="emit('open-new-companion')"
          >
            <Bot :size="14" aria-hidden="true" />
            <span class="gdir-ghost-title">{{ copy('新建 AI 伙伴', 'New AI companion') }}</span>
            <span class="gdir-ghost-sub">{{ copy('连接 TinadecOffice 后自动同步到这里', 'Synced here once TinadecOffice is connected') }}</span>
          </button>
        </section>
      </div>

      <!-- Tab 2: Today Inbox -->
      <div v-else-if="tab === 'today'" key="today" class="home-panel">
        <p v-if="todayItems.length === 0" class="home-empty" data-testid="today-empty">
          <Inbox class="ui-icon" />
          {{ t('home.todayEmpty') }}
        </p>
        <ul v-else class="home-list">
          <li
            v-for="item in todayItems"
            :key="item.id"
            class="home-card"
            :data-testid="todayItemTestId(item)"
            @click="jumpTo(item)"
          >
            <span class="home-card-kind">[{{ item.kind }}]</span>
            <span class="home-card-channel">{{ item.channel_id }}</span>
            <strong class="home-card-title">{{ item.title }}</strong>
            <span class="home-card-preview">{{ item.preview_text }}</span>
          </li>
        </ul>
      </div>

      <!-- Tab 3: Friends & Direct Messages -->
      <div v-else-if="tab === 'friends'" key="friends" class="home-panel home-friends-layout">
        <div class="home-friends-sidebar">
          <p
            v-if="incomingRequests.length === 0 && friendRows.length === 0"
            class="home-empty"
            data-testid="friends-empty"
          >
            {{ t('home.friendsEmpty') }}
          </p>
          <template v-else>
            <ul v-if="incomingRequests.length > 0" class="home-list">
              <li
                v-for="request in incomingRequests"
                :key="request.id"
                class="home-card home-friend-card"
                :data-testid="`friend-request-${request.id}`"
              >
                <DenvAvatar
                  :id="request.user.id"
                  :name="request.user.display_name"
                  :avatar="request.user.avatar_url ?? null"
                  kind="user"
                  rounded="circle"
                  :size="30"
                />
                <strong class="home-card-title">{{ request.user.display_name }}</strong>
                <UiButton
                  variant="default"
                  size="xs"
                  class="home-inline-btn"
                  :data-testid="`accept-friend-${request.id}`"
                  @click="acceptFriendRequest(request.id)"
                >
                  <UserCheck :size="13" aria-hidden="true" />
                  <span>{{ t('home.accept') }}</span>
                </UiButton>
              </li>
            </ul>

            <ul v-if="friendRows.length > 0" class="home-list">
              <li
                v-for="friend in friendRows"
                :key="friend.user.id"
                class="home-card home-friend-card"
                :class="{ 'is-active': friend.dm_conversation_id === activeDmId }"
                :data-testid="`friend-row-${friend.user.id}`"
                @click="friend.dm_conversation_id && openDm(friend.dm_conversation_id)"
              >
                <DenvAvatar
                  :id="friend.user.id"
                  :name="friend.user.display_name"
                  :avatar="friend.user.avatar_url ?? null"
                  kind="user"
                  rounded="circle"
                  :size="32"
                />
                <div class="home-friend-copy">
                  <strong class="home-card-title">{{ friend.user.display_name }}</strong>
                  <span class="home-card-preview">@{{ friend.user.handle }}</span>
                </div>
              </li>
            </ul>
          </template>
        </div>

        <div v-if="activeDmId !== null" class="dm-panel" data-testid="dm-panel">
          <header v-if="activeFriend" class="dm-panel-header">
            <DenvAvatar
              :id="activeFriend.user.id"
              :name="activeFriend.user.display_name"
              :avatar="activeFriend.user.avatar_url ?? null"
              kind="user"
              rounded="circle"
              :size="28"
            />
            <div class="dm-panel-title-wrap">
              <strong class="dm-panel-title">{{ activeFriend.user.display_name }}</strong>
              <span class="dm-panel-handle">@{{ activeFriend.user.handle }}</span>
            </div>
            <UiBadge variant="secondary">{{ copy('私聊', 'DM') }}</UiBadge>
          </header>

          <DenvMessageStream
            ref="dmStreamRef"
            :messages="unifiedDmMessages"
            layout="bubble"
            :self-sender-id="selfUserId"
            :resolve-author="resolveDmAuthor"
            :reactions-by-msg-id="dmReactions"
            :editing-message-id="dmEditingMessageId"
            :allow-topics="false"
            :can-pin="false"
            :empty-text="t('shell.emptyConversation')"
            :locale="locale"
            list-id=""
            list-test-id="dm-message-list"
            row-test-id="dm-msg-text"
            @quote="onDmQuote"
            @react="onDmReact"
            @edit-start="onDmEditStart"
            @edit-save="onDmEditSave"
            @edit-cancel="dmEditingMessageId = null"
            @delete="onDmDelete"
          >
            <template #card="{ message }">
              <div class="dm-receipt-card" :data-testid="`dm-msg-${dmCardKind(message)}`">
                <FileArchive :size="15" class="dm-receipt-icon" aria-hidden="true" />
                <div class="dm-receipt-body">
                  <span class="dm-receipt-kind">{{ dmCardKind(message) }}</span>
                  <span class="dm-receipt-text">{{ message.body_text }}</span>
                </div>
              </div>
            </template>
          </DenvMessageStream>

          <div class="dm-composer-wrap">
            <DenvComposer
              ref="dmComposerRef"
              v-model="dmDraft"
              :placeholder="t('home.dmPlaceholder')"
              :send-on-enter="prefs.sendOnEnter"
              :locale="locale"
              :quoted-message="dmQuotedMessage"
              :draft-key="activeDmId ? `dm:${activeDmId}` : null"
              :slash-commands-enabled="false"
              :submit-label="t('shell.send')"
              :max-rows-height="140"
              input-test-id="dm-input"
              send-test-id="dm-send-btn"
              @submit="handleSendDm"
              @clear-quote="dmQuotedMessage = null"
              @edit-last-own="onDmEditLastOwn"
            />
          </div>
        </div>

        <p v-else-if="dms !== null && dms.items.length > 0" class="home-empty">
          {{ t('home.pickFriend') }}
        </p>
      </div>

      <!-- Tab 4: Public Channel Discovery -->
      <div v-else key="discovery" class="home-panel">
        <div class="discovery-search">
          <UiInput
            v-model="searchQuery"
            data-testid="discovery-search-input"
            :placeholder="t('home.discoveryPlaceholder')"
            @keydown.enter.prevent="runSearch"
          />
          <UiButton variant="outline" size="sm" class="home-inline-btn" data-testid="discovery-search-btn" @click="runSearch">
            <Search :size="14" aria-hidden="true" />
            <span>{{ t('home.search') }}</span>
          </UiButton>
        </div>

        <div v-if="discoveryEmpty" class="home-empty-block" data-testid="discovery-empty">
          <p class="home-empty">{{ t('home.discoveryEmpty') }}</p>
          <button type="button" class="gdir-join-link" data-testid="discovery-join-channel-btn" @click="emit('open-join-channel')">
            {{ copy('有邀请码？加入频道', 'Have an invite? Join a channel') }}
          </button>
        </div>
        <template v-else>
          <ul v-if="discoveryChannels.length > 0" class="home-list">
            <li
              v-for="channel in discoveryChannels"
              :key="channel.id"
              class="home-card home-discovery-card"
              data-testid="discovery-channel-card"
            >
              <DenvAvatar :id="channel.id" :name="channel.name" kind="channel" :size="32" />
              <div class="home-friend-copy">
                <strong class="home-card-title">{{ channel.name }}</strong>
                <span class="home-card-preview">{{ channel.description }}</span>
              </div>
              <span class="home-card-channel">
                {{ channel.member_count }} / {{ channel.agent_count }}
              </span>
            </li>
          </ul>
          <ul v-if="discoveryAgents.length > 0" class="home-list">
            <li
              v-for="agent in discoveryAgents"
              :key="agent.id"
              class="home-card home-discovery-card"
              data-testid="discovery-agent-card"
            >
              <DenvAvatar
                :id="agent.id"
                :name="agent.display_name"
                :avatar="agent.avatar_pet_key || null"
                kind="agent"
                :size="32"
              />
              <div class="home-friend-copy">
                <strong class="home-card-title">{{ agent.display_name }}</strong>
                <span class="home-card-preview">@{{ agent.handle }}，{{ agent.channel_name }}</span>
              </div>
            </li>
          </ul>
        </template>
      </div>
    </Transition>
  </section>
</template>

<style scoped>
.home-view {
  display: flex;
  flex-direction: column;
  gap: 12px;
  flex: 1 1 auto;
  min-height: 0;
  padding: 12px 16px;
  overflow-y: auto;
}

.home-tabs {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  gap: 8px;
  flex-shrink: 0;
}

.home-tab-btn,
.home-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.home-tab-btn :deep(svg),
.home-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.home-panel {
  display: flex;
  flex-direction: column;
  gap: 12px;
  flex: 1 1 auto;
  min-height: 0;
}

/* One toolbar: search dominates, everything else is small and inline. */
.gdir-toolbar {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding-bottom: 4px;
}

.gdir-scope-select {
  flex: none;
  width: 128px;
}

.gdir-new-companion-btn {
  margin-left: auto;
  flex: none;
}

.gdir-search-box {
  flex: 1 1 240px;
  min-width: 180px;
  height: 34px;
  padding: 0 10px;
  border-radius: 9px;
  border: 1px solid var(--border-input, var(--border-card));
  background: var(--surface-input, var(--surface-raised));
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
}

.gdir-search-box:focus-within {
  border-color: var(--border-input-focus, var(--accent-primary));
  box-shadow: var(--shadow-focus);
}

.gdir-search-icon {
  flex: none;
  color: var(--text-muted);
}

.gdir-search-input {
  flex: 1 1 auto;
  min-width: 0;
  border: 0;
  outline: none;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12.5px;
}

.gdir-search-input::placeholder {
  color: var(--text-muted);
}

.gdir-filter-bar {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  gap: 4px;
  padding: 3px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.gdir-pill {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  height: 26px;
  padding: 0 10px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
}

.gdir-pill.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: var(--shadow-card-subtle);
}

.gdir-refresh-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  cursor: pointer;
}

.gdir-spin {
  animation: gdirSpin 1s linear infinite;
}

@keyframes gdirSpin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

.gdir-dot.is-online {
  background: var(--accent-success, #22c55e);
}

.gdir-dot.is-offline {
  background: var(--text-muted);
}

.gdir-error-banner {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-radius: 10px;
  border: 1px solid color-mix(in srgb, var(--accent-danger) 35%, var(--border-card));
  background: color-mix(in srgb, var(--accent-danger) 10%, var(--surface-raised));
  color: var(--text-error);
  font-size: 12px;
}

.gdir-error-banner svg {
  flex-shrink: 0;
}

.gdir-error-text {
  flex: 1 1 auto;
  min-width: 0;
}

/* The roster stream: rows, not cards. Resting rows carry zero button
   chrome — actions fade in on hover, starred stars stay visible. */
.gdir-stream {
  display: flex;
  flex-direction: column;
  gap: 1px;
  overflow-y: auto;
  min-height: 0;
}

.gdir-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 10px;
  padding: 7px 8px;
  margin: 0 -8px;
  border-radius: 9px;
}

.gdir-row:hover {
  background: var(--surface-hover);
}

.gdir-row-actions {
  flex: none;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
}

.gdir-row-actions > * {
  opacity: 0;
  transition: opacity 100ms ease;
}

.gdir-row:hover .gdir-row-actions > *,
.gdir-row:focus-within .gdir-row-actions > *,
.gdir-row-actions > .is-starred {
  opacity: 1;
}

@media (hover: none) {
  .gdir-row-actions > * {
    opacity: 1;
  }
}

.gdir-dm-btn {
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

.gdir-dm-btn:hover {
  background: var(--surface-button-hover, var(--surface-hover));
  border-color: var(--border-default);
}

.gdir-dm-btn svg {
  flex-shrink: 0;
}

.gdir-ghost-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  width: calc(100% + 16px);
  margin: 6px -8px 0;
  padding: 9px 8px;
  border-radius: 9px;
  border: 1px dashed var(--border-card);
  background: transparent;
  color: var(--text-muted);
  font: inherit;
  cursor: pointer;
  text-align: left;
}

.gdir-ghost-row:hover {
  border-color: var(--border-default);
  color: var(--text-primary);
  background: var(--surface-hover);
}

.gdir-ghost-row svg {
  flex-shrink: 0;
}

.gdir-ghost-title {
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
}

.gdir-ghost-sub {
  font-size: 10.5px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.gdir-join-link {
  align-self: center;
  border: 0;
  background: transparent;
  color: var(--accent-primary);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
  padding: 4px 8px;
  border-radius: 6px;
}

.gdir-join-link:hover {
  background: var(--surface-hover);
}

.home-empty-block {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
}

.gdir-avatar-btn {
  position: relative;
  flex: none;
  padding: 0;
  border: 0;
  background: transparent;
  cursor: pointer;
}

.gdir-dot {
  position: absolute;
  right: -1px;
  bottom: -1px;
  width: 9px;
  height: 9px;
  border-radius: 999px;
  border: 2px solid var(--surface-raised);
}

.gdir-row-copy {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
  cursor: pointer;
}

.gdir-name-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.gdir-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.gdir-role-badge {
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
  flex-shrink: 0;
}

.gdir-self-badge {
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

.gdir-sub-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: baseline;
  gap: 8px;
  min-width: 0;
}

.gdir-sub {
  font-size: 11.5px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  flex-shrink: 0;
}

/* Channel provenance demoted from a pill to muted text — it repeats on
   every row in a single-server world. */
.gdir-channel-text {
  font-size: 10.5px;
  color: var(--text-muted);
  opacity: 0.8;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.gdir-star-btn {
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

.gdir-star-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.gdir-star-btn.is-starred {
  color: var(--accent-warning, #eab308);
}

.home-friends-layout {
  gap: 12px;
}

.home-friends-sidebar {
  display: flex;
  flex-direction: column;
  gap: 8px;
  flex-shrink: 0;
}

.home-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.home-card {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 10px 12px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card, 10px);
  background: var(--surface-raised);
  box-shadow: var(--shadow-card-subtle);
  cursor: pointer;
  transition: border-color 120ms ease, background-color 120ms ease;
}

.home-card:hover {
  background: var(--surface-hover);
}

.home-card.is-active {
  border-color: color-mix(in srgb, var(--accent-primary) 42%, var(--border-card));
  background: color-mix(in srgb, var(--accent-primary) 8%, var(--surface-raised));
}

.home-friend-card,
.home-discovery-card {
  flex-wrap: nowrap;
}

.home-friend-copy {
  display: flex;
  flex-direction: column;
  gap: 2px;
  flex: 1;
  min-width: 0;
}

.home-card-kind,
.home-card-channel {
  font-size: 11px;
  color: var(--text-muted);
}

.home-card-title {
  font-size: 13px;
  color: var(--text-primary);
}

.home-card-preview {
  font-size: 12px;
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}

.home-empty {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}

.home-empty svg {
  flex-shrink: 0;
}

.discovery-search {
  display: flex;
  align-items: center;
  gap: 8px;
}

.dm-panel {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 280px;
  border: 1px solid var(--border-card);
  border-radius: 12px;
  background: var(--surface-section);
  overflow: hidden;
}

.dm-panel-header {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-bottom: 1px solid var(--border-card);
  flex-shrink: 0;
}

.dm-panel-title-wrap {
  display: flex;
  align-items: baseline;
  gap: 6px;
  flex: 1;
  min-width: 0;
}

.dm-panel-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
}

.dm-panel-handle {
  font-size: 11.5px;
  color: var(--text-muted);
}

.dm-receipt-card {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border: 1px solid var(--border-card);
  border-radius: 10px;
  background: var(--surface-raised);
}

.dm-receipt-icon {
  color: var(--accent-primary);
  flex-shrink: 0;
}

.dm-receipt-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.dm-receipt-kind {
  font-size: 10.5px;
  font-weight: 600;
  color: var(--text-muted);
  text-transform: uppercase;
}

.dm-receipt-text {
  font-size: 12.5px;
  color: var(--text-primary);
  overflow-wrap: anywhere;
}

.dm-composer-wrap {
  flex: none;
  padding: 6px 10px 10px;
}
</style>
