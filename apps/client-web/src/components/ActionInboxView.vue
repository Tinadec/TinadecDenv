<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AtSign,
  Check,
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
  type ActionInboxCategory,
  type ActionInboxItemDto,
} from '../lib/realApi'
import { activeChannelEntry, channelScope } from '../lib/channelRegistry'
import { activityRead, inboxActivity, inboxBadgeCount, markInboxSelection, setInboxCount, type HomeActivity } from '../lib/home'

const props = defineProps<{ revision: number }>()
const emit = defineEmits<{ open: [row: HomeActivity] }>()
const { locale } = useI18n()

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

const pageSize = 40
const cursor = ref('')
const marking = ref('')
let mutation = 0
const categoryUnread = computed(() => activeFilter.value === 'all' ? unreadCount.value : countsByCategory.value[activeFilter.value])
const scope = computed(() => channelScope(activeChannelEntry.value))
let request: AbortController | undefined
let failedPage = false
let reloadAfterMark = false

const filterTabs = computed<Array<{ id: 'all' | ActionInboxCategory; label: string; count: number }>>(() => [
  { id: 'all', label: copy('全部', 'All'), count: unreadCount.value },
  { id: 'mentions', label: copy('@提及', 'Mentions'), count: countsByCategory.value.mentions },
  { id: 'replies', label: copy('话题回复', 'Replies'), count: countsByCategory.value.replies },
  { id: 'approvals', label: copy('待审批', 'Approvals'), count: countsByCategory.value.approvals },
  { id: 'tasks', label: copy('我的任务', 'Tasks'), count: countsByCategory.value.tasks },
])

async function loadInbox(append = false): Promise<void> {
  request?.abort()
  const entry = activeChannelEntry.value
  if (!entry) return
  const controller = new AbortController()
  request = controller
  loading.value = true
  errorMsg.value = ''
  try {
    const res = await getActionInboxApi({
      filter: activeFilter.value,
      unread_only: unreadOnly.value,
      cursor: append ? cursor.value : undefined,
      limit: pageSize,
    }, {
      baseUrl: entry.baseUrl, token: entry.accessToken, channelId: entry.channelId,
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(12_000)]),
    })
    if (controller.signal.aborted) return
    if (append) {
      const seen = new Set(items.value.map((item) => item.item_id))
      for (const item of res.items ?? []) if (!seen.has(item.item_id)) items.value.push(item)
    } else {
      items.value = res.items ?? []
    }
    cursor.value = res.next_cursor ?? ''
    unreadCount.value = res.unread_count
    countsByCategory.value = res.counts_by_category
    setInboxCount(entry, res.unread_count)
  } catch (err) {
    if (controller.signal.aborted) return
    failedPage = append
    errorMsg.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}

async function markRead(item?: ActionInboxItemDto) {
  const entry = activeChannelEntry.value
  if (!entry || marking.value || loading.value) return
  const generation = ++mutation
  const filter = activeFilter.value
  marking.value = item?.item_id ?? 'all'
  errorMsg.value = ''
  try {
    const result = await markInboxSelection(entry, item ?? filter)
    if (generation !== mutation) return
    unreadCount.value = result.unread_count
    if (item) {
      item.read = true
      countsByCategory.value[item.category] = Math.max(0, countsByCategory.value[item.category] - 1)
      if (unreadOnly.value) items.value = items.value.filter((row) => !row.read)
    } else {
      if (filter === 'all') countsByCategory.value = { mentions: 0, replies: 0, approvals: 0, tasks: 0 }
      else countsByCategory.value[filter] = 0
      if (unreadOnly.value) {
        items.value = []
        cursor.value = ''
      } else {
        for (const row of items.value) row.read = true
      }
    }
    if (unreadOnly.value && !items.value.length && cursor.value) void loadInbox(true)
  } catch {
    if (generation !== mutation) return
    failedPage = false
    errorMsg.value = copy('未能标为已读，请重试。', 'Could not mark as read. Try again.')
  } finally {
    if (generation === mutation) {
      marking.value = ''
      if (reloadAfterMark) {
        reloadAfterMark = false
        void loadInbox()
      }
    }
  }
}

function open(item: ActionInboxItemDto) {
  const entry = activeChannelEntry.value
  if (entry && !marking.value) emit('open', inboxActivity(entry, item))
}

const formatter = computed(() => new Intl.DateTimeFormat(locale.value, {
  month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit',
}))

watch(scope, () => {
  request?.abort()
  mutation++
  reloadAfterMark = false
  marking.value = ''
  unreadCount.value = 0
  countsByCategory.value = { mentions: 0, replies: 0, approvals: 0, tasks: 0 }
}, { flush: 'sync' })
// The review may have been dismissed, or the inbox remounted, before its read completes.
watch([scope, activeFilter, unreadOnly, () => props.revision,
  () => activityRead.value[scope.value],
], () => {
  if (marking.value) {
    reloadAfterMark = true
    return
  }
  items.value = []
  cursor.value = ''
  errorMsg.value = ''
  loading.value = false
  void loadInbox()
}, { immediate: true })
watch(inboxBadgeCount, (count) => {
  if (!loading.value && !marking.value && !errorMsg.value && items.value.length <= pageSize && count !== unreadCount.value) {
    void loadInbox()
  }
}, { flush: 'post' })
onBeforeUnmount(() => {
  request?.abort()
  mutation++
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
        <span class="inbox-workspace">{{ activeChannelEntry?.name }}</span>
      </div>

      <div class="inbox-actions">
        <label class="inbox-toggle">
          <input v-model="unreadOnly" type="checkbox" :disabled="!!marking" data-testid="inbox-unread-only" />
          <span>{{ copy('仅看未读', 'Unread only') }}</span>
        </label>
        <UiButton
          variant="outline"
          size="xs"
          class="inbox-btn"
          :disabled="loading || !!marking"
          data-testid="inbox-refresh-btn"
          @click="loadInbox()"
        >
          <RefreshCw :size="12" aria-hidden="true" />
          <span v-if="!loading && inboxBadgeCount !== unreadCount">{{ copy('有更新，刷新', 'Refresh updates') }}</span>
          <span v-else>{{ copy('刷新', 'Refresh') }}</span>
        </UiButton>
        <UiButton
          variant="outline"
          size="xs"
          class="inbox-btn"
          :disabled="loading || !!marking || !categoryUnread || !items.length"
          data-testid="inbox-mark-all-read-btn"
          @click="markRead()"
        >
          <CheckCheck :size="12" aria-hidden="true" />
          <span>{{ activeFilter === 'all' ? copy('全部已读', 'Mark all read') : copy('本类已读', 'Mark category read') }}</span>
        </UiButton>
      </div>
    </header>

    <div class="inbox-tabs" role="group" :aria-label="copy('筛选收件箱', 'Filter inbox')">
      <button
        v-for="tab in filterTabs"
        :key="tab.id"
        type="button"
        :disabled="!!marking"
        class="inbox-tab"
        :class="{ 'is-active': activeFilter === tab.id }"
        :aria-pressed="activeFilter === tab.id"
        :data-testid="`inbox-tab-${tab.id}`"
        @click="activeFilter = tab.id"
      >
        <span>{{ tab.label }}</span>
        <span v-if="tab.count > 0" class="inbox-tab-badge">{{ tab.count }}</span>
      </button>
    </div>

    <div v-if="errorMsg" class="inbox-error" role="alert">
      <span>{{ errorMsg }}</span>
      <UiButton variant="outline" size="xs" @click="loadInbox(failedPage)">{{ copy('重新加载', 'Reload') }}</UiButton>
    </div>

    <div class="inbox-list" data-testid="inbox-list" :aria-busy="loading">
      <div v-if="loading && !items.length" class="inbox-empty" role="status">
        {{ copy('正在加载待办收件箱…', 'Loading action inbox…') }}
      </div>
      <div v-else-if="!items.length && !errorMsg" class="inbox-empty" data-testid="inbox-empty">
        <Inbox :size="24" aria-hidden="true" />
        <span>{{ unreadOnly ? copy('当前筛选下没有未读事项', 'No unread items in this view') : activeFilter === 'all' ? copy('暂无待处理事项', 'Your inbox is empty') : copy('此分类暂无事项', 'No items in this category') }}</span>
        <UiButton v-if="unreadOnly || activeFilter !== 'all'" variant="outline" size="xs" @click="unreadOnly = false; activeFilter = 'all'">
          {{ copy('查看全部', 'Show all items') }}
        </UiButton>
      </div>

      <article v-for="item in items" :key="item.item_id" class="inbox-row" :class="{ 'is-unread': !item.read }">
        <button type="button" class="inbox-open" :disabled="!!marking" :data-testid="`inbox-item-${item.item_id}`" @click="open(item)">
          <span class="inbox-row-icon">
            <AtSign v-if="item.category === 'mentions'" :size="15" aria-hidden="true" />
            <MessageSquareReply v-else-if="item.category === 'replies'" :size="15" aria-hidden="true" />
            <ShieldCheck v-else-if="item.category === 'approvals'" :size="15" aria-hidden="true" />
            <CheckSquare v-else :size="15" aria-hidden="true" />
          </span>
          <span class="inbox-row-body">
            <span class="inbox-row-meta">
              <span class="inbox-row-conv">{{ item.conversation_title || item.actor_name || activeChannelEntry?.name }}</span>
              <time class="inbox-row-time">{{ formatter.format(item.created_at) }}</time>
            </span>
            <strong class="inbox-row-title">{{ item.title }}</strong>
            <span v-if="item.preview" class="inbox-row-preview">{{ item.preview }}</span>
          </span>
        </button>
        <button v-if="!item.read" type="button" class="inbox-mark" :disabled="!!marking || loading"
          :aria-label="copy('标为已读', 'Mark as read') + ': ' + item.title" :title="copy('标为已读', 'Mark as read')"
          :aria-busy="marking === item.item_id" :data-testid="`inbox-read-${item.item_id}`" @click="markRead(item)">
          <Check :size="15" aria-hidden="true" />
        </button>
      </article>
      <UiButton v-if="cursor" class="inbox-more" variant="outline" size="sm" :disabled="loading || !!marking" data-testid="inbox-load-more" @click="loadInbox(true)">
        {{ loading ? copy('加载中…', 'Loading…') : copy('加载更多', 'Load more') }}
      </UiButton>
    </div>
  </section>
</template>

<style scoped>
.action-inbox {
  flex: 1 1 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  container-type: inline-size;
  min-width: 0;
  padding: 14px clamp(10px, 3vw, 18px);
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
  min-width: 0;
  max-width: 100%;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}

.inbox-title-row h2 {
  flex: none;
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
  flex-wrap: wrap;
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
  display: flex;
  align-items: center;
  gap: 8px;
  overflow-wrap: anywhere;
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
  display: grid;
  place-items: center;
  gap: 12px;
  padding: 36px 16px;
  text-align: center;
  font-size: 13px;
  color: var(--text-muted);
}

.inbox-row {
  display: flex;
  align-items: center;
  width: 100%;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  flex-shrink: 0;
}

.inbox-open, .inbox-mark {
  display: flex;
  align-items: center;
  background: none;
  color: inherit;
  border: none;
  border-radius: 9px;
  cursor: pointer;
  font: inherit;
  text-align: left;
}

.inbox-open { flex: 1; min-width: 0; gap: 10px; padding: 12px; }
.inbox-mark { flex: none; padding: 10px; margin-inline-end: 6px; color: var(--accent-primary); }
.inbox-mark:hover { background: var(--surface-raised); }
.inbox-more { align-self: center; flex: none; margin: 8px; }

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

.inbox-workspace, .inbox-row-conv {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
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
  overflow-wrap: anywhere;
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

.is-unread .inbox-row-icon {
  background: color-mix(in srgb, var(--accent-primary) 12%, transparent);
  color: var(--accent-primary);
}
.is-unread .inbox-row-title::before {
  display: inline-block;
  content: '';
  width: 6px;
  height: 6px;
  margin-right: 6px;
  vertical-align: 2px;
  border-radius: 50%;
  background: var(--accent-primary);
}
.inbox-row-title { font-size: 14px; }
.inbox-row:not(.is-unread) .inbox-row-title { font-weight: 500; }
@container (max-width: 460px) {
  .inbox-tabs { flex-wrap: nowrap; overflow-x: auto; padding-block: 2px; }
  .inbox-open { gap: 7px; padding: 10px 7px; }
  .inbox-mark { margin-inline-end: 2px; padding: 12px; }
  .inbox-row-title { white-space: normal; overflow-wrap: anywhere; }
  .inbox-tab { min-height: 34px; }
}
</style>
