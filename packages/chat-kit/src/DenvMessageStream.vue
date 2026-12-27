<script setup lang="ts">
/**
 * Virtualized scrollable dual-layout message stream container (`@denv/chat-kit`, Phase 2 Pillar 1.1).
 *
 * Pure Props/Events component — renders:
 * - `@tanstack/vue-virtual` dynamic height virtualizer (5,000+ msgs -> <= 40 mounted DOM nodes)
 * - `measureElement` + shared `ResizeObserver` for async image / KaTeX / Mermaid / font heights
 * - Message-ID + viewport-offset anchor restoration on prepend (survives `overflow-anchor: none`
 *   and secondary async height changes without viewport jump)
 * - Collapsible **Pinned Messages Banner** at top
 * - Bottom-right animated **"回到底部 / N 条新消息"** floating capsule
 * - Built-in `DenvMediaLightbox` gallery (`autoLightbox` default `true`)
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch, type ComponentPublicInstance } from 'vue'
import { useVirtualizer } from '@tanstack/vue-virtual'
import { ArrowDown, ChevronDown, ChevronUp, LoaderCircle, Pin, X } from '@lucide/vue'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import DenvMediaLightbox from './DenvMediaLightbox.vue'
import DenvMessageItem from './DenvMessageItem.vue'
import { classifyAttachmentKind, type DenvLightboxItem } from './chatMedia'
import {
  canGroupChatMessages,
  extractAttachmentsFromPayload,
  toPinnedMessageItem,
  type ChatAuthorProfile,
  type ChatMessageAttachment,
  type ChatMessageGroupingContext,
  type ChatMessageReaction,
  type ChatMirroredTopicRef,
  type ChatPinnedMessageItem,
  type ChatQuotedMessage,
  type ChatTopicSummary,
  type DenvCallCardPayload,
  type DenvChatLayout,
} from './chatLayout'
import {
  buildVirtualRowKey,
  computeAnchorScrollTop,
  detectPrependCount,
  estimateMessageRowHeight,
  shouldTriggerLoadOlder,
  type StreamScrollAnchor,
} from './virtualStream'

const ANCHOR_STABILIZE_WINDOW_MS = 900

const props = withDefaults(defineProps<{
  messages: readonly MessageDto[]
  layout: DenvChatLayout
  selfSenderId?: string
  resolveAuthor: (message: MessageDto) => ChatAuthorProfile
  serverOrigin?: string
  conversationId?: string
  hasMoreBefore?: boolean
  loadingOlder?: boolean
  topicSummariesByMsgId?: Record<string, ChatTopicSummary>
  mirroredRefsByMsgId?: Record<string, ChatMirroredTopicRef>
  reactionsByMsgId?: Record<string, readonly ChatMessageReaction[]>
  pinnedMessageIds?: readonly string[]
  pinnedMessages?: readonly ChatPinnedMessageItem[]
  editingMessageId?: string | null
  searchQuery?: string
  highlightMessageId?: string | null
  activeTopicId?: string | null
  inTopicPanel?: boolean
  allowTopics?: boolean
  canEdit?: boolean
  canDelete?: boolean
  canPin?: boolean
  canReact?: boolean
  canCreateTask?: boolean
  canRetry?: boolean
  firstUnreadMessageId?: string | null
  deliveryStatusByMsgId?: Record<string, { status: 'sending' | 'failed'; error?: string }>
  resolveAttachmentUrl?: (attachment: ChatMessageAttachment) => Promise<string> | string
  downloadAttachment?: (attachment: ChatMessageAttachment) => Promise<void> | void
  activeCallRoomId?: string | null
  autoLightbox?: boolean
  emptyText?: string
  locale?: string
  listId?: string
  listTestId?: string
  rowTestId?: string
}>(), {
  selfSenderId: 'usr_self',
  serverOrigin: 'local',
  conversationId: '',
  hasMoreBefore: false,
  loadingOlder: false,
  topicSummariesByMsgId: () => ({}),
  mirroredRefsByMsgId: () => ({}),
  reactionsByMsgId: () => ({}),
  pinnedMessageIds: () => [],
  pinnedMessages: undefined,
  editingMessageId: null,
  searchQuery: '',
  highlightMessageId: null,
  activeTopicId: null,
  inTopicPanel: false,
  allowTopics: true,
  canEdit: true,
  canDelete: true,
  canPin: true,
  canReact: true,
  canCreateTask: true,
  canRetry: true,
  firstUnreadMessageId: null,
  deliveryStatusByMsgId: () => ({}),
  resolveAttachmentUrl: undefined,
  downloadAttachment: undefined,
  activeCallRoomId: null,
  autoLightbox: true,
  emptyText: '暂无消息',
  locale: 'zh-CN',
  listId: 'message-list',
  listTestId: 'message-list',
  rowTestId: 'msg-row',
})

const emit = defineEmits<{
  'reply-in-topic': [message: MessageDto]
  'open-topic': [summary: ChatTopicSummary]
  'open-mirrored-topic': [ref: ChatMirroredTopicRef]
  quote: [payload: { message: MessageDto; authorName: string; quoted: ChatQuotedMessage }]
  react: [payload: { message: MessageDto; emoji: string }]
  'toggle-pin': [message: MessageDto]
  'edit-start': [message: MessageDto]
  'edit-save': [payload: { message: MessageDto; body: string }]
  'edit-cancel': [message: MessageDto]
  delete: [message: MessageDto]
  'create-task': [message: MessageDto]
  retry: [message: MessageDto]
  discard: [message: MessageDto]
  'jump-to-message': [messageId: string]
  'load-older': []
  'open-media': [payload: {
    attachment: ChatMessageAttachment
    attachments: readonly ChatMessageAttachment[]
    index: number
    message: MessageDto
  }]
  'download-attachment': [payload: { attachment: ChatMessageAttachment; message: MessageDto }]
  'join-call': [card: DenvCallCardPayload]
  'open-meeting-note': [card: DenvCallCardPayload]
}>()

const scrollEl = ref<HTMLElement | null>(null)
// Virtual overscan and the scroll-to-bottom pill are not proof a reader reached the tail.
const tailMarker = ref<HTMLElement | null>(null)
const visibleTailId = ref('')
watch(tailMarker, (marker, _previous, onCleanup) => {
  if (!marker || typeof IntersectionObserver === 'undefined') return
  let inView = false
  const sync = () => {
    if (tailMarker.value !== marker) return
    visibleTailId.value = inView && document.visibilityState === 'visible' ? marker.dataset.tailId ?? '' : ''
  }
  const observer = new IntersectionObserver(([entry]) => {
    inView = Boolean(entry?.isIntersecting && entry.intersectionRect.height > 0)
    sync()
  }, { threshold: [0, 1] })
  observer.observe(marker)
  document.addEventListener('visibilitychange', sync)
  onCleanup(() => {
    observer.disconnect()
    document.removeEventListener('visibilitychange', sync)
    visibleTailId.value = ''
  })
}, { flush: 'post' })

const isAwayFromBottom = ref(false)
const unreadBelowCount = ref(0)
const pinnedExpanded = ref(false)
const flashedMessageId = ref<string | null>(null)
let flashTimer: ReturnType<typeof setTimeout> | null = null

const lightboxOpen = ref(false)
const lightboxItems = ref<DenvLightboxItem[]>([])
const lightboxIndex = ref(0)
const lightboxAttachmentsById = new Map<string, ChatMessageAttachment>()

// Anchor stabilization state for prepend & async height changes (images/KaTeX/Mermaid)
let activePrependAnchor: StreamScrollAnchor | null = null
let anchorClearTimer: ReturnType<typeof setTimeout> | null = null
let prevMessageIds: string[] = []
let loadOlderThrottleAt = 0

// Shared ResizeObserver observing mounted virtual row elements
let rowResizeObserver: ResizeObserver | null = null
const observedRowElements = new Map<number, HTMLElement>()

const isZh = computed(() => props.locale.startsWith('zh'))

const pinnedIdSet = computed(() => {
  const set = new Set<string>(props.pinnedMessageIds)
  if (props.pinnedMessages) {
    for (const item of props.pinnedMessages) set.add(item.messageId)
  }
  return set
})

const messagesById = computed(() => {
  const map = new Map<string, MessageDto>()
  for (const msg of props.messages) map.set(msg.id, msg)
  return map
})

const messageIndexById = computed(() => {
  const map = new Map<string, number>()
  props.messages.forEach((msg, idx) => map.set(msg.id, idx))
  return map
})

const resolvedPinnedItems = computed<readonly ChatPinnedMessageItem[]>(() => {
  if (props.inTopicPanel) return []
  if (props.pinnedMessages && props.pinnedMessages.length > 0) {
    return props.pinnedMessages
  }
  if (!props.pinnedMessageIds.length) return []
  const items: ChatPinnedMessageItem[] = []
  for (const id of props.pinnedMessageIds) {
    const msg = messagesById.value.get(id)
    if (!msg) continue
    items.push(toPinnedMessageItem(msg, props.resolveAuthor(msg).name))
  }
  return items
})

function calendarDayKey(ts: number): string {
  if (!Number.isFinite(ts) || ts <= 0) return ''
  const d = new Date(ts)
  return `${d.getFullYear()}-${d.getMonth() + 1}-${d.getDate()}`
}

function formatDateDividerLabel(ts: number, zh: boolean, locale: string): string {
  if (!Number.isFinite(ts) || ts <= 0) return ''
  const target = new Date(ts)
  const now = new Date()
  const todayKey = calendarDayKey(now.getTime())
  const yesterdayKey = calendarDayKey(now.getTime() - 86_400_000)
  const key = calendarDayKey(ts)
  if (key === todayKey) return zh ? '今天' : 'Today'
  if (key === yesterdayKey) return zh ? '昨天' : 'Yesterday'
  const sameYear = target.getFullYear() === now.getFullYear()
  try {
    return new Intl.DateTimeFormat(locale || (zh ? 'zh-CN' : 'en-US'), {
      year: sameYear ? undefined : 'numeric',
      month: 'short',
      day: 'numeric',
      weekday: 'short',
    }).format(target)
  } catch {
    return `${target.getMonth() + 1}/${target.getDate()}`
  }
}

const renderedRows = computed(() => {
  const list = props.messages
  const contexts: ChatMessageGroupingContext[] = list.map((msg) => {
    const summary = props.inTopicPanel ? null : (props.topicSummariesByMsgId[msg.id] ?? null)
    const rawTitle = msg.payload_json?.topic_title
    const hasTitle = Boolean(summary?.title?.trim() || (typeof rawTitle === 'string' && rawTitle.trim()))
    return {
      hasTopicSummary: Boolean(summary),
      hasTopicTitle: !props.inTopicPanel && hasTitle,
    }
  })

  return list.map((msg, index) => {
    const summary = props.inTopicPanel ? null : (props.topicSummariesByMsgId[msg.id] ?? null)
    const mirrored = props.inTopicPanel ? null : (props.mirroredRefsByMsgId[msg.id] ?? null)
    const prevMsg = index > 0 ? list[index - 1]! : null
    const curDay = calendarDayKey(msg.created_at)
    const prevDay = prevMsg ? calendarDayKey(prevMsg.created_at) : ''
    const dateDivider = curDay && curDay !== prevDay
      ? formatDateDividerLabel(msg.created_at, isZh.value, props.locale)
      : null
    const showUnreadDivider = Boolean(props.firstUnreadMessageId && props.firstUnreadMessageId === msg.id)
    const grouped = index > 0 && !dateDivider && !showUnreadDivider
      ? canGroupChatMessages(prevMsg!, msg, props.layout, contexts[index - 1], contexts[index])
      : false
    const delivery = msg.sender_id === props.selfSenderId ? props.deliveryStatusByMsgId[msg.id] : undefined
    return {
      key: buildVirtualRowKey(props.serverOrigin, props.conversationId, msg),
      message: msg,
      author: props.resolveAuthor(msg),
      grouped,
      dateDivider,
      showUnreadDivider,
      deliveryStatus: delivery?.status,
      deliveryError: delivery?.error,
      topicSummary: summary,
      mirroredFromTopic: mirrored,
      reactions: props.reactionsByMsgId[msg.id] ?? [],
      pinned: pinnedIdSet.value.has(msg.id),
      editing: props.editingMessageId === msg.id,
      highlighted: flashedMessageId.value === msg.id || props.highlightMessageId === msg.id,
    }
  })
})

const rowGapPx = computed(() => (props.layout === 'bubble' ? 12 : 2))

const virtualizerOptions = computed(() => ({
  count: renderedRows.value.length,
  getScrollElement: () => scrollEl.value,
  estimateSize: (index: number) => {
    const row = renderedRows.value[index]
    if (!row) return 56
    return estimateMessageRowHeight(row.message, props.layout, row.grouped)
  },
  getItemKey: (index: number) => renderedRows.value[index]?.key ?? index,
  overscan: 6,
  gap: rowGapPx.value,
}))

const virtualizer = useVirtualizer(virtualizerOptions)

const virtualItems = computed(() => virtualizer.value.getVirtualItems())
const totalVirtualHeight = computed(() => virtualizer.value.getTotalSize())

// An existing row can grow without appending a message (first reply, media).
// Follow that growth only if the user was already at the bottom before it.
watch(totalVirtualHeight, (height, previous) => {
  const el = scrollEl.value
  if (!el || height <= previous || activePrependAnchor || props.highlightMessageId ||
      !visibleTailId.value || visibleTailId.value !== props.messages.at(-1)?.id) return
  const gap = el.scrollHeight - el.clientHeight - el.scrollTop
  if (gap > 0 && gap <= Math.ceil(height - previous) + 2) el.scrollTop = el.scrollHeight
}, { flush: 'post' })

const scrollButtonLabel = computed(() => {
  if (unreadBelowCount.value > 0) {
    return isZh.value
      ? `${unreadBelowCount.value} 条新消息`
      : `${unreadBelowCount.value} new ${unreadBelowCount.value === 1 ? 'message' : 'messages'}`
  }
  return isZh.value ? '回到底部' : 'Jump to bottom'
})

function bindVirtualRow(el: Element | ComponentPublicInstance | null, index: number): void {
  const prevEl = observedRowElements.get(index)
  const domEl = el instanceof HTMLElement ? el : null
  if (prevEl && prevEl !== domEl) {
    rowResizeObserver?.unobserve(prevEl)
    observedRowElements.delete(index)
  }
  if (!domEl) return
  observedRowElements.set(index, domEl)
  virtualizer.value.measureElement(domEl)
  rowResizeObserver?.observe(domEl)
}

function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined') return false
  if (document.documentElement?.getAttribute('data-reduced-motion') === 'true') return true
  return window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false
}

function captureAnchor(): StreamScrollAnchor | null {
  const el = scrollEl.value
  if (!el || renderedRows.value.length === 0) return null
  const scrollTop = el.scrollTop
  const items = virtualizer.value.getVirtualItems()
  const visible = items.find((item) => item.end > scrollTop) ?? items[0]
  if (!visible) return null
  const row = renderedRows.value[visible.index]
  if (!row) return null
  return {
    messageId: row.message.id,
    seq: row.message.seq,
    viewportOffset: visible.start - scrollTop,
    capturedAt: Date.now(),
  }
}

function restoreAnchor(anchor: StreamScrollAnchor | null): boolean {
  if (!anchor) return false
  const el = scrollEl.value
  if (!el) return false
  const idx = messageIndexById.value.get(anchor.messageId)
  if (idx === undefined) return false

  const items = virtualizer.value.getVirtualItems()
  const existing = items.find((item) => item.index === idx)
  if (existing) {
    el.scrollTop = computeAnchorScrollTop(existing.start, anchor.viewportOffset)
    return true
  }

  // Fallback when anchored index is outside current virtual window
  virtualizer.value.scrollToIndex(idx, { align: 'start' })
  void nextTick(() => {
    const refreshed = virtualizer.value.getVirtualItems().find((item) => item.index === idx)
    if (refreshed && scrollEl.value) {
      scrollEl.value.scrollTop = computeAnchorScrollTop(refreshed.start, anchor.viewportOffset)
    }
  })
  return true
}

function pinPrependAnchor(anchor: StreamScrollAnchor | null): void {
  activePrependAnchor = anchor
  if (anchorClearTimer) clearTimeout(anchorClearTimer)
  if (!anchor) return
  anchorClearTimer = setTimeout(() => {
    activePrependAnchor = null
  }, ANCHOR_STABILIZE_WINDOW_MS)
}

function updateScrollDistance(): void {
  const el = scrollEl.value
  if (!el) return
  const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight
  const away = distanceFromBottom > 120
  isAwayFromBottom.value = away
  if (!away) {
    unreadBelowCount.value = 0
  }

  if (shouldTriggerLoadOlder(el.scrollTop, props.hasMoreBefore, props.loadingOlder)) {
    const now = Date.now()
    if (now - loadOlderThrottleAt > 350) {
      loadOlderThrottleAt = now
      emit('load-older')
    }
  }
}

function onScroll(): void {
  updateScrollDistance()
}

async function scrollToBottom(smooth = false): Promise<void> {
  activePrependAnchor = null
  await nextTick()
  const el = scrollEl.value
  if (!el) return
  unreadBelowCount.value = 0
  isAwayFromBottom.value = false
  const len = renderedRows.value.length
  if (len > 0) {
    virtualizer.value.scrollToIndex(len - 1, {
      align: 'end',
      behavior: smooth && !prefersReducedMotion() ? 'smooth' : 'auto',
    })
  }
  await nextTick()
  if (smooth && !prefersReducedMotion() && typeof el.scrollTo === 'function') {
    el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' })
  } else {
    el.scrollTop = el.scrollHeight
  }
}

function triggerAnchorFlash(messageId: string): void {
  flashedMessageId.value = null
  if (flashTimer) clearTimeout(flashTimer)
  void nextTick(() => {
    flashedMessageId.value = messageId
    flashTimer = setTimeout(() => {
      flashedMessageId.value = null
    }, 1100)
  })
}

async function scrollToMessage(messageId: string): Promise<boolean> {
  if (!messageId) return false
  activePrependAnchor = null
  const idx = messageIndexById.value.get(messageId)
  if (idx === undefined) return false

  virtualizer.value.scrollToIndex(idx, {
    align: 'center',
    behavior: prefersReducedMotion() ? 'auto' : 'smooth',
  })

  await nextTick()
  const container = scrollEl.value
  if (container) {
    const escaped = typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
      ? CSS.escape(messageId)
      : messageId.replace(/"/g, '\\"')
    const target = container.querySelector<HTMLElement>(`[data-msg-id="${escaped}"]`)
    if (target && typeof target.scrollIntoView === 'function') {
      target.scrollIntoView({
        behavior: prefersReducedMotion() ? 'auto' : 'smooth',
        block: 'center',
      })
    }
  }
  triggerAnchorFlash(messageId)
  return true
}

function onJumpToPinned(item: ChatPinnedMessageItem): void {
  pinnedExpanded.value = false
  emit('jump-to-message', item.messageId)
  void scrollToMessage(item.messageId)
}

function onUnpinFromBanner(item: ChatPinnedMessageItem): void {
  const msg = messagesById.value.get(item.messageId)
  if (msg) emit('toggle-pin', msg)
}

function onJumpToQuote(messageId: string): void {
  emit('jump-to-message', messageId)
  void scrollToMessage(messageId)
}

function toLightboxItem(att: ChatMessageAttachment): DenvLightboxItem {
  return {
    id: att.id,
    name: att.name,
    url: att.url,
    previewUrl: att.previewUrl,
    downloadUrl: att.downloadUrl,
    mimeType: att.mimeType,
    size: att.size,
    width: att.width,
    height: att.height,
    caption: att.name,
  }
}

function onItemOpenMedia(payload: {
  attachment: ChatMessageAttachment
  attachments: readonly ChatMessageAttachment[]
  index: number
  message: MessageDto
}): void {
  emit('open-media', payload)
  if (!props.autoLightbox) return

  const gallery: ChatMessageAttachment[] = []
  const seen = new Set<string>()
  for (const msg of props.messages) {
    for (const att of extractAttachmentsFromPayload(msg.payload_json)) {
      if (classifyAttachmentKind(att.mimeType, att.name, att.kind, att.isVoice) === 'image' && !seen.has(att.id)) {
        seen.add(att.id)
        gallery.push(att)
      }
    }
  }
  if (!seen.has(payload.attachment.id)) {
    for (const att of payload.attachments) {
      if (!seen.has(att.id)) {
        seen.add(att.id)
        gallery.push(att)
      }
    }
  }

  lightboxAttachmentsById.clear()
  for (const att of gallery) lightboxAttachmentsById.set(att.id, att)
  lightboxItems.value = gallery.map(toLightboxItem)
  lightboxIndex.value = Math.max(0, gallery.findIndex((att) => att.id === payload.attachment.id))
  lightboxOpen.value = lightboxItems.value.length > 0
}

function resolveLightboxUrl(item: DenvLightboxItem): Promise<string> | string {
  const att = lightboxAttachmentsById.get(item.id)
  if (att && props.resolveAttachmentUrl) {
    return props.resolveAttachmentUrl(att)
  }
  return item.url || item.previewUrl || ''
}

function handleLightboxDownload(item: DenvLightboxItem): Promise<void> | void {
  const att = lightboxAttachmentsById.get(item.id)
  if (att && props.downloadAttachment) {
    return props.downloadAttachment(att)
  }
}

watch(
  () => props.highlightMessageId,
  (nextId) => {
    if (nextId) {
      void scrollToMessage(nextId)
    }
  },
)

watch(
  () => props.messages,
  (nextMessages) => {
    const nextIds = nextMessages.map((m) => m.id)
    const prepended = detectPrependCount(prevMessageIds, nextIds)
    const prevLen = prevMessageIds.length
    const nextLen = nextIds.length

    if (prepended > 0) {
      const anchor = captureAnchor()
      pinPrependAnchor(anchor)
      void nextTick(() => {
        restoreAnchor(anchor)
        if (typeof requestAnimationFrame === 'function') {
          requestAnimationFrame(() => restoreAnchor(activePrependAnchor))
        }
      })
    } else if (nextLen > prevLen && isAwayFromBottom.value) {
      unreadBelowCount.value += nextLen - prevLen
    } else if (nextLen > prevLen && !props.highlightMessageId) {
      void scrollToBottom()
    } else if (nextLen <= 1) {
      unreadBelowCount.value = 0
      isAwayFromBottom.value = false
    }

    prevMessageIds = nextIds
  },
  { flush: 'sync' },
)

watch(
  () => resolvedPinnedItems.value.length,
  (len) => {
    if (len <= 1) pinnedExpanded.value = false
  },
)

onMounted(() => {
  prevMessageIds = props.messages.map((m) => m.id)
  if (props.highlightMessageId) void scrollToMessage(props.highlightMessageId)
  else if (prevMessageIds.length) void scrollToBottom()
  if (typeof ResizeObserver !== 'undefined') {
    rowResizeObserver = new ResizeObserver((entries) => {
      let changed = false
      for (const entry of entries) {
        if (entry.target instanceof HTMLElement) {
          virtualizer.value.measureElement(entry.target)
          changed = true
        }
      }
      if (changed && activePrependAnchor) {
        restoreAnchor(activePrependAnchor)
      }
    })
  }
})

onBeforeUnmount(() => {
  if (flashTimer) clearTimeout(flashTimer)
  if (anchorClearTimer) clearTimeout(anchorClearTimer)
  rowResizeObserver?.disconnect()
  rowResizeObserver = null
  observedRowElements.clear()
})

function getScrollTop(): number {
  return scrollEl.value?.scrollTop ?? 0
}

function setScrollTop(top: number): void {
  const el = scrollEl.value
  if (!el || !Number.isFinite(top)) return
  el.scrollTop = Math.max(0, top)
  updateScrollDistance()
}

defineExpose({
  scrollEl,
  visibleTailId,
  getScrollTop,
  setScrollTop,
  scrollToBottom,
  scrollToMessage,
  captureAnchor,
  restoreAnchor,
})
</script>

<template>
  <div class="denv-stream-shell">
    <!-- Collapsible Pinned Messages Banner -->
    <Transition name="denv-banner-slide">
      <section
        v-if="resolvedPinnedItems.length > 0"
        class="denv-pinned-banner"
        :class="{ 'is-expanded': pinnedExpanded }"
        :aria-label="isZh ? '置顶消息' : 'Pinned messages'"
        data-testid="pinned-messages-banner"
      >
        <div class="pinned-banner-head">
          <button
            type="button"
            class="pinned-banner-primary"
            data-testid="pinned-banner-jump-top"
            @click="onJumpToPinned(resolvedPinnedItems[0]!)"
          >
            <Pin :size="12" class="pinned-icon" aria-hidden="true" />
            <span v-if="resolvedPinnedItems.length > 1" class="pinned-count-pill" data-testid="pinned-count-pill">
              {{ resolvedPinnedItems.length }}
            </span>
            <strong class="pinned-author">{{ resolvedPinnedItems[0]!.authorName }}</strong>
            <span class="pinned-excerpt">{{ resolvedPinnedItems[0]!.excerpt }}</span>
          </button>

          <button
            v-if="resolvedPinnedItems.length > 1"
            type="button"
            class="pinned-toggle-btn"
            :aria-expanded="pinnedExpanded"
            :title="pinnedExpanded ? (isZh ? '收起置顶列表' : 'Collapse pinned list') : (isZh ? '展开全部置顶' : 'Show all pinned')"
            data-testid="pinned-banner-toggle"
            @click="pinnedExpanded = !pinnedExpanded"
          >
            <span>{{ pinnedExpanded ? (isZh ? '收起' : 'Hide') : (isZh ? '全部' : 'All') }}</span>
            <ChevronUp v-if="pinnedExpanded" :size="13" aria-hidden="true" />
            <ChevronDown v-else :size="13" aria-hidden="true" />
          </button>

          <button
            v-else-if="canPin && messagesById.has(resolvedPinnedItems[0]!.messageId)"
            type="button"
            class="pinned-unpin-btn"
            :title="isZh ? '取消置顶' : 'Unpin'"
            :aria-label="isZh ? '取消置顶' : 'Unpin'"
            data-testid="pinned-banner-unpin"
            @click.stop="onUnpinFromBanner(resolvedPinnedItems[0]!)"
          >
            <X :size="12" aria-hidden="true" />
          </button>
        </div>

        <Transition name="denv-banner-slide">
          <ul
            v-if="pinnedExpanded && resolvedPinnedItems.length > 1"
            class="pinned-banner-list"
            data-testid="pinned-messages-list"
          >
            <li
              v-for="item in resolvedPinnedItems"
              :key="item.messageId"
              class="pinned-list-row"
            >
              <button
                type="button"
                class="pinned-list-item"
                :data-testid="`pinned-item-${item.messageId}`"
                @click="onJumpToPinned(item)"
              >
                <strong class="pinned-author">{{ item.authorName }}</strong>
                <span class="pinned-excerpt">{{ item.excerpt }}</span>
              </button>
              <button
                v-if="canPin && messagesById.has(item.messageId)"
                type="button"
                class="pinned-unpin-btn"
                :title="isZh ? '取消置顶' : 'Unpin'"
                :aria-label="isZh ? '取消置顶' : 'Unpin'"
                @click.stop="onUnpinFromBanner(item)"
              >
                <X :size="12" aria-hidden="true" />
              </button>
            </li>
          </ul>
        </Transition>
      </section>
    </Transition>

    <!-- Scrollable virtualized message list (preserves #message-list & f33 hooks) -->
    <div
      :id="listId || undefined"
      ref="scrollEl"
      class="message-list denv-message-list"
      :class="`layout-${layout}`"
      :data-testid="listTestId"
      :data-chat-style="layout"
      role="log"
      aria-live="polite"
      @scroll.passive="onScroll"
    >
      <div v-if="loadingOlder" class="stream-loading-older" data-testid="stream-loading-older">
        <LoaderCircle :size="13" class="is-spin" aria-hidden="true" />
        <span>{{ isZh ? '正在加载更早消息…' : 'Loading older messages...' }}</span>
      </div>

      <slot name="before-messages" />

      <div
        v-if="renderedRows.length > 0"
        class="denv-virtual-canvas"
        :style="{ height: `${totalVirtualHeight}px` }"
        data-testid="virtual-message-canvas"
      >
        <div
          v-for="virtualRow in virtualItems"
          :key="String(virtualRow.key)"
          :ref="(el) => bindVirtualRow(el, virtualRow.index)"
          :data-index="virtualRow.index"
          class="denv-virtual-row"
          :style="{ transform: `translateY(${virtualRow.start}px)` }"
        >
          <div
            v-if="renderedRows[virtualRow.index]?.dateDivider"
            class="denv-date-divider"
            role="separator"
            data-testid="msg-date-divider"
          >
            <span class="denv-date-divider-line" aria-hidden="true" />
            <span class="denv-date-divider-label">{{ renderedRows[virtualRow.index]!.dateDivider }}</span>
            <span class="denv-date-divider-line" aria-hidden="true" />
          </div>
          <div
            v-if="renderedRows[virtualRow.index]?.showUnreadDivider"
            class="denv-unread-divider"
            role="separator"
            data-testid="msg-unread-divider"
          >
            <span class="denv-unread-divider-line" aria-hidden="true" />
            <span class="denv-unread-divider-label">{{ isZh ? '以下为新消息' : 'New messages' }}</span>
            <span class="denv-unread-divider-line" aria-hidden="true" />
          </div>
          <DenvMessageItem
            v-if="renderedRows[virtualRow.index]"
            :message="renderedRows[virtualRow.index]!.message"
            :layout="layout"
            :grouped="renderedRows[virtualRow.index]!.grouped"
            :self-sender-id="selfSenderId"
            :author="renderedRows[virtualRow.index]!.author"
            :topic-summary="renderedRows[virtualRow.index]!.topicSummary"
            :mirrored-from-topic="renderedRows[virtualRow.index]!.mirroredFromTopic"
            :reactions="renderedRows[virtualRow.index]!.reactions"
            :pinned="renderedRows[virtualRow.index]!.pinned"
            :editing="renderedRows[virtualRow.index]!.editing"
            :can-edit="canEdit"
            :can-delete="canDelete"
            :can-pin="canPin"
            :can-react="canReact"
            :can-create-task="canCreateTask"
            :can-retry="canRetry"
            :delivery-status="renderedRows[virtualRow.index]!.deliveryStatus"
            :delivery-error="renderedRows[virtualRow.index]!.deliveryError"
            :resolve-attachment-url="resolveAttachmentUrl"
            :download-attachment="downloadAttachment"
            :active-call-room-id="activeCallRoomId"
            :search-query="searchQuery"
            :highlighted="renderedRows[virtualRow.index]!.highlighted"
            :is-active-topic="Boolean(activeTopicId && renderedRows[virtualRow.index]!.topicSummary?.topicId === activeTopicId)"
            :in-topic-panel="inTopicPanel"
            :allow-topics="allowTopics"
            :locale="locale"
            :row-test-id="rowTestId"
            @reply-in-topic="emit('reply-in-topic', $event)"
            @open-topic="emit('open-topic', $event)"
            @open-mirrored-topic="emit('open-mirrored-topic', $event)"
            @quote="emit('quote', $event)"
            @react="emit('react', $event)"
            @toggle-pin="emit('toggle-pin', $event)"
            @edit-start="emit('edit-start', $event)"
            @edit-save="emit('edit-save', $event)"
            @edit-cancel="emit('edit-cancel', $event)"
            @delete="emit('delete', $event)"
            @create-task="emit('create-task', $event)"
            @retry="emit('retry', $event)"
            @discard="emit('discard', $event)"
            @jump-to-quote="onJumpToQuote"
            @open-media="onItemOpenMedia"
            @download-attachment="emit('download-attachment', $event)"
            @join-call="emit('join-call', $event)"
            @open-meeting-note="emit('open-meeting-note', $event)"
          >
            <template #dispatches="{ message }">
              <slot name="dispatches" :message="message" />
            </template>
            <template v-if="$slots.card" #card="{ message }">
              <slot name="card" :message="message" />
            </template>
          </DenvMessageItem>
        </div>
        <span
          v-if="virtualItems.at(-1)?.index === renderedRows.length - 1"
          :key="messages.at(-1)?.id"
          ref="tailMarker"
          :data-tail-id="messages.at(-1)?.id"
          class="denv-tail-marker"
          aria-hidden="true"
        />
      </div>

      <p v-else class="message-empty">
        {{ emptyText }}
      </p>
    </div>

    <!-- Bottom-right Scroll-to-Bottom Floating Capsule -->
    <Transition name="denv-float-up">
      <button
        v-if="isAwayFromBottom"
        type="button"
        class="denv-scroll-bottom-pill"
        :class="{ 'has-unread': unreadBelowCount > 0 }"
        :aria-label="scrollButtonLabel"
        data-testid="scroll-to-bottom-btn"
        @click="scrollToBottom(true)"
      >
        <ArrowDown :size="13" aria-hidden="true" />
        <span>{{ scrollButtonLabel }}</span>
      </button>
    </Transition>

    <!-- Built-in Gallery Lightbox (when autoLightbox is enabled) -->
    <DenvMediaLightbox
      v-if="autoLightbox"
      :open="lightboxOpen"
      :items="lightboxItems"
      :initial-index="lightboxIndex"
      :locale="locale"
      :resolve-url="resolveAttachmentUrl ? resolveLightboxUrl : undefined"
      :download-handler="downloadAttachment ? handleLightboxDownload : undefined"
      @close="lightboxOpen = false"
    />
  </div>
</template>

<style scoped>
.denv-stream-shell {
  position: relative;
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  min-width: 0;
  overflow: hidden;
}

/* ── Pinned Messages Banner ── */
.denv-pinned-banner {
  flex: none;
  display: flex;
  flex-direction: column;
  border-bottom: 1px solid var(--border-card, var(--border-muted));
  background: color-mix(in srgb, var(--surface-raised) 84%, var(--surface-section));
  z-index: 3;
}

.pinned-banner-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  min-width: 0;
}

.pinned-banner-primary {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  flex: 1 1 auto;
  min-width: 0;
  padding: 2px 4px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.pinned-banner-primary svg {
  flex-shrink: 0;
}

.pinned-banner-primary:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.pinned-icon {
  color: var(--accent-warning, #9a6700);
}

.pinned-count-pill {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--surface-section);
  border: 1px solid var(--border-card, var(--border-muted));
  font-size: 10.5px;
  font-weight: 600;
  color: var(--text-primary);
  flex-shrink: 0;
  font-variant-numeric: tabular-nums;
}

.pinned-author {
  font-weight: 600;
  color: var(--text-primary);
  flex-shrink: 0;
  white-space: nowrap;
}

.pinned-excerpt {
  min-width: 0;
  flex: 1;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-muted);
}

.pinned-toggle-btn,
.pinned-unpin-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 3px;
  height: 22px;
  padding: 0 6px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  font: inherit;
  font-size: 11px;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.pinned-toggle-btn svg,
.pinned-unpin-btn svg {
  flex-shrink: 0;
}

.pinned-toggle-btn:hover,
.pinned-unpin-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.pinned-banner-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 4px 12px 8px;
  list-style: none;
  border-top: 1px solid var(--border-muted, var(--border-card));
  max-height: 168px;
  overflow-y: auto;
}

.pinned-list-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  min-width: 0;
}

.pinned-list-item {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  flex: 1 1 auto;
  min-width: 0;
  padding: 4px 6px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.pinned-list-item:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

/* ── Virtualized Message List ── */
.denv-message-list {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  overflow-y: auto;
  overflow-anchor: none;
}

.denv-message-list.layout-bubble {
  padding: 12px 14px 16px;
}

.denv-message-list.layout-compact {
  padding: 10px 8px 14px;
}

.denv-virtual-canvas {
  position: relative;
  width: 100%;
  flex-shrink: 0;
}

.denv-tail-marker {
  position: absolute;
  bottom: 0;
  inset-inline-start: 0;
  width: 1px;
  height: 1px;
  pointer-events: none;
}

.denv-virtual-row {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  display: flex;
  flex-direction: column;
  will-change: transform;
}

.stream-loading-older {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 6px;
  padding: 6px 10px;
  margin: 0 auto 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card, var(--border-muted));
  background: var(--surface-raised);
  color: var(--text-muted);
  font-size: 11.5px;
  white-space: nowrap;
}

.stream-loading-older svg {
  flex-shrink: 0;
}

.is-spin {
  animation: denv-stream-spin 0.8s linear infinite;
}

@keyframes denv-stream-spin {
  to { transform: rotate(360deg); }
}

.message-empty {
  margin: 16px auto;
  font-size: 12.5px;
  color: var(--text-muted);
  text-align: center;
}

/* ── Date & Unread Dividers (Feishu / Slack / Discord Plan A) ── */
.denv-date-divider,
.denv-unread-divider {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 10px 6px;
  user-select: none;
}

.denv-date-divider-line {
  flex: 1 1 auto;
  height: 1px;
  background: var(--border-card, var(--border-muted));
}

.denv-date-divider-label {
  flex: none;
  padding: 2px 10px;
  border-radius: 999px;
  border: 1px solid var(--border-card, var(--border-muted));
  background: var(--surface-panel, var(--surface-raised));
  color: var(--text-muted);
  font-size: 11px;
  font-weight: 500;
  line-height: 1.4;
}

.denv-unread-divider-line {
  flex: 1 1 auto;
  height: 1px;
  background: color-mix(in srgb, var(--accent-danger, #cf222e) 55%, transparent);
}

.denv-unread-divider-label {
  flex: none;
  padding: 1px 8px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--accent-danger, #cf222e) 12%, transparent);
  color: var(--accent-danger, #cf222e);
  font-size: 10.5px;
  font-weight: 600;
  line-height: 1.5;
}

/* ── Scroll-to-Bottom Floating Capsule ── */
.denv-scroll-bottom-pill {
  position: absolute;
  right: 16px;
  bottom: 14px;
  z-index: 6;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  height: 30px;
  padding: 0 12px;
  border-radius: 999px;
  border: 1px solid var(--border-default, var(--border-card));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(12px);
  -webkit-backdrop-filter: blur(12px);
  color: var(--text-primary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  box-shadow: var(--shadow-panel, 0 4px 16px rgba(0, 0, 0, 0.16));
  cursor: pointer;
  transition:
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-scroll-bottom-pill svg {
  flex-shrink: 0;
}

.denv-scroll-bottom-pill:hover {
  background: var(--surface-hover);
  transform: translateY(-1px);
}

.denv-scroll-bottom-pill:active {
  transform: scale(0.97);
}

.denv-scroll-bottom-pill.has-unread {
  background: var(--bg-primary-button, var(--accent-primary));
  color: var(--text-on-primary, #ffffff);
  border-color: transparent;
}

.denv-scroll-bottom-pill.has-unread:hover {
  background: var(--bg-primary-button-hover, color-mix(in srgb, var(--accent-primary) 88%, #ffffff));
}

/* ── Transitions ── */
.denv-banner-slide-enter-active,
.denv-banner-slide-leave-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-banner-slide-enter-from,
.denv-banner-slide-leave-to {
  opacity: 0;
  transform: translateY(-6px);
}

.denv-float-up-enter-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-float-up-leave-active {
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1)),
    transform var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1));
}

.denv-float-up-enter-from,
.denv-float-up-leave-to {
  opacity: 0;
  transform: translateY(10px) scale(0.95);
}

@media (prefers-reduced-motion: reduce) {
  .denv-banner-slide-enter-active,
  .denv-banner-slide-leave-active,
  .denv-float-up-enter-active,
  .denv-float-up-leave-active,
  .denv-scroll-bottom-pill,
  .is-spin {
    animation: none;
    transition: none;
  }

  .denv-scroll-bottom-pill:hover,
  .denv-scroll-bottom-pill:active {
    transform: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-banner-slide-enter-active,
:global(:root[data-reduced-motion='true']) .denv-banner-slide-leave-active,
:global(:root[data-reduced-motion='true']) .denv-float-up-enter-active,
:global(:root[data-reduced-motion='true']) .denv-float-up-leave-active,
:global(:root[data-reduced-motion='true']) .denv-scroll-bottom-pill,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
