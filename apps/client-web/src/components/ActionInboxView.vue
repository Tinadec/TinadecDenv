<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AtSign,
  CheckCheck,
  CheckSquare,
  Inbox,
  MessageSquareReply,
  RefreshCw,
  ShieldCheck,
} from '@lucide/vue'
import { UiButton } from '@denv/tinadec-ui/ui'
import {
  getActionInboxApi,
  markInboxReadApi,
  type ActionInboxCategory,
  type ActionInboxItemDto,
} from '../lib/realApi'
import { useWorkspaceStore } from '../stores/workspace'
import { activeChannelEntryId, getActiveBaseUrl } from '../lib/channelRegistry'

const emit = defineEmits<{
  'jump-message': [payload: { conversationId: string; messageId: string; seq?: number }]
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const activeFilter = ref<'all' | ActionInboxCategory>('all')
const unreadOnly = ref(false)
const loading = ref(false)
const errorMsg = ref('')
const items = ref<ActionInboxItemDto[]>([])
const unreadCount = ref(0)
const countsByCategory = ref<Record<ActionInboxCategory, number>>({
  mentions: 0,
  replies: 0,
  approvals: 0,
  tasks: 0,
})

let loadGeneration = 0

function clearInboxState(): void {
  loadGeneration += 1
  loading.value = false
  errorMsg.value = ''
  items.value = []
  unreadCount.value = 0
  countsByCategory.value = { mentions: 0, replies: 0, approvals: 0, tasks: 0 }
}

const filterTabs = computed<Array<{ id: 'all' | ActionInboxCategory; label: string; count: number }>>(() => [
  { id: 'all', label: copy('全部', 'All'), count: unreadCount.value },
  { id: 'mentions', label: copy('@提及', 'Mentions'), count: countsByCategory.value.mentions },
  { id: 'replies', label: copy('话题回复', 'Replies'), count: countsByCategory.value.replies },
  { id: 'approvals', label: copy('待审批', 'Approvals'), count: countsByCategory.value.approvals },
  { id: 'tasks', label: copy('我的任务', 'Tasks'), count: countsByCategory.value.tasks },
])

async function loadInbox(): Promise<void> {
  const generation = ++loadGeneration
  loading.value = true
  errorMsg.value = ''
  try {
    const res = await getActionInboxApi({
      filter: activeFilter.value,
      unread_only: unreadOnly.value,
      limit: 40,
    })
    if (generation !== loadGeneration) return
    items.value = res.items ?? []
    unreadCount.value = res.unread_count ?? 0
    if (res.counts_by_category) {
      countsByCategory.value = {
        mentions: res.counts_by_category.mentions ?? 0,
        replies: res.counts_by_category.replies ?? 0,
        approvals: res.counts_by_category.approvals ?? 0,
        tasks: res.counts_by_category.tasks ?? 0,
      }
    }
  } catch (err: unknown) {
    if (generation !== loadGeneration) return
    errorMsg.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === loadGeneration) loading.value = false
  }
}

async function markAllRead(): Promise<void> {
  const generation = loadGeneration
  try {
    const res = await markInboxReadApi({
      mark_all: true,
      category: activeFilter.value === 'all' ? undefined : activeFilter.value,
    })
    if (generation !== loadGeneration) return
    unreadCount.value = res.unread_count
    items.value = items.value.map((i) => ({ ...i, read: true }))
    if (activeFilter.value === 'all') {
      countsByCategory.value = { mentions: 0, replies: 0, approvals: 0, tasks: 0 }
    } else {
      countsByCategory.value = { ...countsByCategory.value, [activeFilter.value]: 0 }
    }
  } catch (err: unknown) {
    if (generation !== loadGeneration) return
    errorMsg.value = err instanceof Error ? err.message : String(err)
  }
}

async function handleOpenItem(item: ActionInboxItemDto): Promise<void> {
  if (!item.read) {
    const generation = loadGeneration
    void markInboxReadApi({ item_ids: [item.item_id] })
      .then((res) => {
        if (generation !== loadGeneration) return
        unreadCount.value = res.unread_count
        items.value = items.value.map((row) =>
          row.item_id === item.item_id ? { ...row, read: true } : row,
        )
      })
      .catch(() => {})
  }
  if (item.work_item_id) {
    workspace.openWorkItemDetail(item.work_item_id)
    return
  }
  if (item.conversation_id && item.message_id) {
    await workspace.jumpToMessageWithAroundSeq(item.conversation_id, item.message_id, item.message_seq)
    emit('jump-message', {
      conversationId: item.conversation_id,
      messageId: item.message_id,
      seq: item.message_seq,
    })
    return
  }
  if (item.conversation_id) {
    workspace.selectConversation(item.conversation_id)
  }
}

function formatTime(ts: number): string {
  if (!ts) return ''
  try {
    return new Date(ts).toLocaleTimeString(locale.value || 'zh-CN', {
      hour: '2-digit',
      minute: '2-digit',
    })
  } catch {
    return ''
  }
}

watch([activeFilter, unreadOnly], () => {
  void loadInbox()
})

watch(
  [
    activeChannelEntryId,
    () => getActiveBaseUrl(),
    () => workspace.activeBackendSpaceId,
    () => workspace.activeSpaceId,
    () => workspace.activeChannelId,
  ],
  () => {
    clearInboxState()
    void loadInbox()
  },
  { flush: 'sync' },
)

onMounted(() => {
  void loadInbox()
})
</script>

<template>
  <section class="action-inbox" data-testid="action-inbox-view">
    <header class="inbox-head">
      <div class="inbox-title-row">
        <Inbox :size="17" aria-hidden="true" />
        <h2>{{ copy('待我处理', 'Action Inbox') }}</h2>
        <span v-if="unreadCount > 0" class="inbox-count-pill" data-testid="inbox-unread-count">
          {{ unreadCount }}
        </span>
      </div>

      <div class="inbox-actions">
        <label class="inbox-toggle">
          <input v-model="unreadOnly" type="checkbox" data-testid="inbox-unread-only" />
          <span>{{ copy('仅看未读', 'Unread only') }}</span>
        </label>
        <UiButton
          variant="outline"
          size="xs"
          class="inbox-btn"
          :disabled="loading"
          data-testid="inbox-refresh-btn"
          @click="loadInbox"
        >
          <RefreshCw :size="12" aria-hidden="true" />
          <span>{{ copy('刷新', 'Refresh') }}</span>
        </UiButton>
        <UiButton
          variant="outline"
          size="xs"
          class="inbox-btn"
          :disabled="unreadCount === 0"
          data-testid="inbox-mark-all-read-btn"
          @click="markAllRead"
        >
          <CheckCheck :size="12" aria-hidden="true" />
          <span>{{ copy('全部已读', 'Mark all read') }}</span>
        </UiButton>
      </div>
    </header>

    <div class="inbox-tabs" role="tablist">
      <button
        v-for="tab in filterTabs"
        :key="tab.id"
        type="button"
        role="tab"
        class="inbox-tab"
        :class="{ 'is-active': activeFilter === tab.id }"
        :aria-selected="activeFilter === tab.id"
        :data-testid="`inbox-tab-${tab.id}`"
        @click="activeFilter = tab.id"
      >
        <span>{{ tab.label }}</span>
        <span v-if="tab.count > 0" class="inbox-tab-badge">{{ tab.count }}</span>
      </button>
    </div>

    <p v-if="errorMsg" class="inbox-error" role="alert">{{ errorMsg }}</p>

    <div class="inbox-list" data-testid="inbox-list">
      <div v-if="loading && items.length === 0" class="inbox-empty">
        {{ copy('正在加载待办收件箱…', 'Loading action inbox…') }}
      </div>
      <div v-else-if="items.length === 0" class="inbox-empty" data-testid="inbox-empty">
        {{ copy('暂无待处理事项，一切井井有条。', 'All clear — no pending items.') }}
      </div>

      <button
        v-for="item in items"
        :key="item.item_id"
        type="button"
        class="inbox-row"
        :class="{ 'is-unread': !item.read }"
        :data-testid="`inbox-item-${item.item_id}`"
        @click="handleOpenItem(item)"
      >
        <span class="inbox-row-icon">
          <AtSign v-if="item.category === 'mentions'" :size="14" aria-hidden="true" />
          <MessageSquareReply v-else-if="item.category === 'replies'" :size="14" aria-hidden="true" />
          <ShieldCheck v-else-if="item.category === 'approvals'" :size="14" aria-hidden="true" />
          <CheckSquare v-else :size="14" aria-hidden="true" />
        </span>
        <div class="inbox-row-body">
          <div class="inbox-row-meta">
            <strong class="inbox-row-title">{{ item.title }}</strong>
            <span v-if="item.conversation_title" class="inbox-row-conv"># {{ item.conversation_title }}</span>
            <span class="inbox-row-time">{{ formatTime(item.created_at) }}</span>
          </div>
          <p class="inbox-row-preview">{{ item.preview }}</p>
        </div>
        <span v-if="!item.read" class="inbox-unread-dot" aria-hidden="true" />
      </button>
    </div>
  </section>
</template>

<style scoped>
.action-inbox {
  flex: 1 1 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 14px 18px;
  gap: 12px;
  overflow: hidden;
}

.inbox-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-shrink: 0;
}

.inbox-title-row {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}

.inbox-title-row h2 {
  margin: 0;
  font-size: 16px;
  font-weight: 700;
}

.inbox-title-row svg,
.inbox-btn :deep(svg),
.inbox-row-icon svg {
  flex-shrink: 0;
}

.inbox-count-pill {
  padding: 1px 7px;
  border-radius: 999px;
  background: var(--accent-primary, #18181b);
  color: var(--bg-primary, #ffffff);
  font-size: 11px;
  font-weight: 600;
}

.inbox-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
}

.inbox-toggle {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  font-size: 12px;
  color: var(--text-secondary);
  white-space: nowrap;
  cursor: pointer;
}

.inbox-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.inbox-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  flex-shrink: 0;
}

.inbox-tab {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 5px 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
}

.inbox-tab.is-active {
  background: var(--accent-primary, #18181b);
  color: var(--bg-primary, #ffffff);
  border-color: transparent;
}

.inbox-tab-badge {
  padding: 0 5px;
  border-radius: 999px;
  background: color-mix(in srgb, currentColor 16%, transparent);
  font-size: 10.5px;
}

.inbox-error {
  margin: 0;
  font-size: 12px;
  color: var(--text-error, #dc2626);
}

.inbox-list {
  flex: 1 1 0;
  min-height: 0;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.inbox-empty {
  padding: 36px 16px;
  text-align: center;
  font-size: 13px;
  color: var(--text-muted);
}

.inbox-row {
  display: flex;
  flex-direction: row;
  align-items: flex-start;
  gap: 10px;
  width: 100%;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  text-align: left;
  font: inherit;
  cursor: pointer;
  flex-shrink: 0;
}

.inbox-row.is-unread {
  background: var(--surface-raised);
  border-color: var(--border-default);
}

.inbox-row:hover {
  background: var(--surface-hover);
}

.inbox-row-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border-radius: 8px;
  border: 1px solid var(--border-muted);
  background: var(--surface-raised);
  color: var(--text-secondary);
  flex-shrink: 0;
}

.inbox-row-body {
  flex: 1 1 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.inbox-row-meta {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
}

.inbox-row-title {
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inbox-row-conv {
  color: var(--text-muted);
  font-size: 11.5px;
  white-space: nowrap;
}

.inbox-row-time {
  margin-left: auto;
  color: var(--text-muted);
  font-size: 11px;
  white-space: nowrap;
}

.inbox-row-preview {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
  line-height: 1.45;
  overflow: hidden;
  text-overflow: ellipsis;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
}

.inbox-unread-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--accent-primary, #18181b);
  flex-shrink: 0;
  margin-top: 6px;
}
</style>
