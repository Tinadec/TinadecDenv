<script setup lang="ts">
/**
 * Dual-layout message row aligned with TinadecOffice CompanionMessageItem + Feishu Topics + Discord Compact.
 *
 * Preserves all E2E DOM hooks required by `f33_chat_style_switcher.test.ts`:
 * - `[data-testid="msg-row"]`, `data-msg-id`, `data-client-msg-id`, `data-seq`, `data-kind`,
 *   `data-grouped`, `data-align`
 * - `.msg-author-header` (present in DOM; hidden via CSS `display: none` when `data-grouped="true"`)
 * - `.cn-bubble` with `data-variant="ghost"` & `border: none` in compact mode
 * - `[data-testid="unknown-kind-fallback"]` for unknown message kinds
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AlertCircle,
  Bot,
  Check,
  Clock,
  Copy,
  CornerUpRight,
  FileText,
  Hash,
  ListTodo,
  MessageSquarePlus,
  Monitor,
  Pencil,
  Phone,
  Pin,
  PinOff,
  Plus,
  Quote,
  RotateCcw,
  SmilePlus,
  Trash2,
  Video,
  X,
} from '@lucide/vue'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import DenvAttachmentCard from './DenvAttachmentCard.vue'
import DenvAvatar from './DenvAvatar.vue'
import DenvEmojiPicker from './DenvEmojiPicker.vue'
import DenvTopicSummaryBar from './DenvTopicSummaryBar.vue'
import MarkdownRender from './MarkdownRender.vue'
import { computeDropdownPlacement, type DropdownPlacement } from './chatMentions'
import { classifyAttachmentKind, formatMediaDuration } from './chatMedia'
import {
  createQuotedMessage,
  extractAttachmentsFromPayload,
  extractCallCardFromPayload,
  extractQuotedMessageFromPayload,
  formatMessageClock,
  isKnownMessageKind,
  isMessageEdited,
  isMessageRecalled,
  messageAlignmentForLayout,
  type ChatAuthorProfile,
  type ChatMessageAttachment,
  type ChatMessageReaction,
  type ChatMirroredTopicRef,
  type ChatQuotedMessage,
  type ChatTopicSummary,
  type DenvCallCardPayload,
  type DenvChatLayout,
} from './chatLayout'

const props = withDefaults(defineProps<{
  message: MessageDto
  layout: DenvChatLayout
  grouped?: boolean
  selfSenderId?: string
  author: ChatAuthorProfile
  topicSummary?: ChatTopicSummary | null
  mirroredFromTopic?: ChatMirroredTopicRef | null
  isActiveTopic?: boolean
  inTopicPanel?: boolean
  isTopicRootAnchor?: boolean
  allowTopics?: boolean
  reactions?: readonly ChatMessageReaction[]
  pinned?: boolean
  quotedMessage?: ChatQuotedMessage | null
  attachments?: readonly ChatMessageAttachment[]
  resolveAttachmentUrl?: (attachment: ChatMessageAttachment) => Promise<string> | string
  downloadAttachment?: (attachment: ChatMessageAttachment) => Promise<void> | void
  activeCallRoomId?: string | null
  editing?: boolean
  canEdit?: boolean
  canDelete?: boolean
  canPin?: boolean
  canReact?: boolean
  canCreateTask?: boolean
  canRetry?: boolean
  deliveryStatus?: 'sending' | 'sent' | 'failed'
  deliveryError?: string
  searchQuery?: string
  highlighted?: boolean
  animateEnter?: boolean
  locale?: string
  rowTestId?: string
}>(), {
  grouped: false,
  selfSenderId: 'usr_self',
  topicSummary: null,
  mirroredFromTopic: null,
  isActiveTopic: false,
  inTopicPanel: false,
  isTopicRootAnchor: false,
  allowTopics: true,
  reactions: () => [],
  pinned: false,
  quotedMessage: null,
  attachments: () => [],
  resolveAttachmentUrl: undefined,
  downloadAttachment: undefined,
  activeCallRoomId: null,
  editing: false,
  canEdit: true,
  canDelete: true,
  canPin: true,
  canReact: true,
  canCreateTask: true,
  canRetry: true,
  deliveryStatus: 'sent',
  deliveryError: '',
  searchQuery: '',
  highlighted: false,
  animateEnter: true,
  locale: 'zh-CN',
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
  'jump-to-quote': [messageId: string]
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

const copied = ref(false)
let copyTimer: ReturnType<typeof setTimeout> | null = null

const reactionPickerOpen = ref(false)
const reactionTriggerRef = ref<HTMLButtonElement | null>(null)
const reactionAddBtnRef = ref<HTMLButtonElement | null>(null)
const reactionPlacement = ref<DropdownPlacement>({ position: 'fixed', left: '0px' })

// Plan A Feishu/Slack/Discord right-click context menu
const QUICK_BAR_EMOJIS = ['👍', '❤️', '🚀'] as const
const CONTEXT_MENU_EMOJIS = ['👍', '❤️', '😂', '🎉', '🚀', '👀'] as const
const contextMenuOpen = ref(false)
const contextMenuPos = ref<{ left: string; top: string }>({ left: '0px', top: '0px' })
const contextMenuRef = ref<HTMLElement | null>(null)

// A read-only channel blocks writes, so the failed-send recovery pair must not
// offer a click that the store would only reject again.
function retryFailed(): void {
  if (!props.canRetry) return
  emit('retry', props.message)
}

function openContextMenu(event: MouseEvent): void {
  if (!showQuickActions.value) return
  event.preventDefault()
  reactionPickerOpen.value = false
  const menuW = 212
  const menuH = 292
  const left = Math.max(8, Math.min(event.clientX, window.innerWidth - menuW - 8))
  const top = Math.max(8, Math.min(event.clientY, window.innerHeight - menuH - 8))
  contextMenuPos.value = { left: `${Math.round(left)}px`, top: `${Math.round(top)}px` }
  contextMenuOpen.value = true
}

function closeContextMenu(): void {
  contextMenuOpen.value = false
}

function runContextAction(fn: () => void): void {
  contextMenuOpen.value = false
  fn()
}

const localEditing = ref(false)
const editDraft = ref('')
const editTextareaRef = ref<HTMLTextAreaElement | null>(null)

const isZh = computed(() => props.locale.startsWith('zh'))
const knownKind = computed(() => isKnownMessageKind(props.message))
const isSystem = computed(() => props.message.kind === 'system' || props.message.sender_kind === 'system')
const isSelf = computed(() => props.message.sender_id === props.selfSenderId)
const align = computed(() => messageAlignmentForLayout(props.message.sender_id, props.selfSenderId, props.layout))
const formattedTime = computed(() => formatMessageClock(props.message.created_at, props.locale))
const isRecalled = computed(() => isMessageRecalled(props.message))
const isEdited = computed(() => !isRecalled.value && isMessageEdited(props.message))

const isEditing = computed(() => (props.editing || localEditing.value) && !isRecalled.value)

const resolvedQuotedMessage = computed<ChatQuotedMessage | null>(() => {
  if (props.quotedMessage) return props.quotedMessage
  return extractQuotedMessageFromPayload(props.message.payload_json)
})

const resolvedAttachments = computed<readonly ChatMessageAttachment[]>(() => {
  if (props.attachments.length > 0) return props.attachments
  return extractAttachmentsFromPayload(props.message.payload_json)
})

const resolvedCallCard = computed<DenvCallCardPayload | null>(() =>
  extractCallCardFromPayload(props.message.payload_json),
)

const callCardModeLabel = computed(() => {
  const mode = resolvedCallCard.value?.mode ?? 'audio'
  if (isZh.value) {
    if (mode === 'video') return '视频通话'
    if (mode === 'screen') return '共享屏幕通话'
    return '语音通话'
  }
  if (mode === 'video') return 'video call'
  if (mode === 'screen') return 'screen-share call'
  return 'voice call'
})

const callCardTitle = computed(() => {
  const card = resolvedCallCard.value
  if (!card) return ''
  if (card.status === 'active') {
    const count = Math.max(1, card.participants.length)
    return isZh.value
      ? `${card.initiator_name} 发起了${callCardModeLabel.value}，${count} 人正在通话`
      : `${card.initiator_name} started a ${callCardModeLabel.value}, ${count} in call`
  }
  const dur = typeof card.duration_sec === 'number' && card.duration_sec >= 0
    ? formatMediaDuration(card.duration_sec, 's')
    : '0:00'
  return isZh.value
    ? `${callCardModeLabel.value}已结束，时长 ${dur}`
    : `${callCardModeLabel.value} ended, ${dur}`
})

const isAlreadyInThisCall = computed(() =>
  Boolean(
    resolvedCallCard.value
    && resolvedCallCard.value.status === 'active'
    && props.activeCallRoomId
    && props.activeCallRoomId === resolvedCallCard.value.room_id,
  ),
)

const explicitTopicTitle = computed(() => {
  const fromSummary = props.topicSummary?.title?.trim()
  if (fromSummary) return fromSummary
  const rawTitle = props.message.payload_json?.topic_title
  return typeof rawTitle === 'string' && rawTitle.trim() ? rawTitle.trim() : null
})

const isTitledTopicCard = computed(() =>
  Boolean(explicitTopicTitle.value && !props.inTopicPanel),
)

const showTopicSummary = computed(() =>
  Boolean(props.topicSummary && !props.inTopicPanel),
)

const canReplyInTopic = computed(() =>
  props.allowTopics && !props.inTopicPanel && !isSystem.value && knownKind.value && !isRecalled.value,
)

const showPinAction = computed(() =>
  props.canPin && !props.inTopicPanel && !isSystem.value && knownKind.value && !isRecalled.value,
)

const showReactAction = computed(() =>
  props.canReact && !isSystem.value && knownKind.value && !isRecalled.value,
)

const showEditAction = computed(() =>
  isSelf.value && props.canEdit && props.message.kind === 'text' && !isSystem.value && !isRecalled.value,
)

const showDeleteAction = computed(() =>
  isSelf.value && props.canDelete && !isSystem.value && !isRecalled.value,
)

const showQuickActions = computed(() =>
  !isSystem.value && knownKind.value && !isRecalled.value && !isEditing.value,
)

const activeReactionEmojis = computed(() =>
  props.reactions.filter((r) => r.reactedBySelf).map((r) => r.emoji),
)

const bubbleVariantClass = computed(() => {
  if (props.layout === 'compact') return 'cn-bubble-variant-ghost'
  return align.value === 'end' ? 'cn-bubble-variant-self' : 'cn-bubble-variant-peer'
})

watch(
  () => props.editing,
  (next) => {
    if (next) {
      localEditing.value = true
      editDraft.value = props.message.body_text ?? ''
      void focusEditTextarea()
    } else {
      localEditing.value = false
    }
  },
  { immediate: true },
)

async function focusEditTextarea(): Promise<void> {
  await nextTick()
  const el = editTextareaRef.value
  if (!el) return
  el.focus()
  const len = el.value.length
  el.setSelectionRange(len, len)
  el.style.height = 'auto'
  el.style.height = `${Math.min(el.scrollHeight, 180)}px`
}

function beginEdit(): void {
  if (!showEditAction.value) return
  reactionPickerOpen.value = false
  editDraft.value = props.message.body_text ?? ''
  localEditing.value = true
  emit('edit-start', props.message)
  void focusEditTextarea()
}

function cancelEdit(): void {
  localEditing.value = false
  emit('edit-cancel', props.message)
}

function saveEdit(): void {
  if (!props.canEdit) return
  const nextBody = editDraft.value.trim()
  if (!nextBody) return
  localEditing.value = false
  emit('edit-save', { message: props.message, body: nextBody })
}

function onEditKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  if (event.key === 'Escape') {
    event.preventDefault()
    cancelEdit()
    return
  }
  if (event.key === 'Enter' && !event.shiftKey && !event.ctrlKey && !event.metaKey) {
    event.preventDefault()
    saveEdit()
  }
}

function onEditInput(event: Event): void {
  const el = event.target as HTMLTextAreaElement
  editDraft.value = el.value
  el.style.height = 'auto'
  el.style.height = `${Math.min(el.scrollHeight, 180)}px`
}

function onOpenAttachmentLightbox(attachment: ChatMessageAttachment): void {
  const imageAttachments = resolvedAttachments.value.filter(
    (item) => classifyAttachmentKind(item.mimeType, item.name, item.kind, item.isVoice) === 'image',
  )
  const list = imageAttachments.length > 0 ? imageAttachments : [attachment]
  const index = Math.max(0, list.findIndex((item) => item.id === attachment.id))
  emit('open-media', {
    attachment,
    attachments: list,
    index,
    message: props.message,
  })
}

function onDownloadAttachment(attachment: ChatMessageAttachment): void {
  emit('download-attachment', {
    attachment,
    message: props.message,
  })
}

function emitQuote(): void {
  const quoted = createQuotedMessage(props.message, props.author.name)
  emit('quote', {
    message: props.message,
    authorName: props.author.name,
    quoted,
  })
}

function toggleReactionPicker(anchor: HTMLElement | null): void {
  if (reactionPickerOpen.value) {
    reactionPickerOpen.value = false
    return
  }
  const el = anchor ?? reactionTriggerRef.value
  if (el) {
    const rect = el.getBoundingClientRect()
    reactionPlacement.value = computeDropdownPlacement(rect, window.innerWidth, window.innerHeight, {
      estimatedHeight: 44,
      minWidth: 244,
      gap: 6,
    })
  }
  reactionPickerOpen.value = true
}

watch(showReactAction, (allowed) => {
  if (!allowed) reactionPickerOpen.value = false
})

function onSelectReaction(emoji: string): void {
  if (!showReactAction.value) return
  reactionPickerOpen.value = false
  emit('react', { message: props.message, emoji })
}

function handleDocumentClick(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (contextMenuOpen.value && (!target || !contextMenuRef.value?.contains(target))) {
    contextMenuOpen.value = false
  }
  if (!reactionPickerOpen.value) return
  if (!target) return
  if (
    target.closest('.denv-emoji-portal')
    || target.closest('[data-testid="msg-action-react"]')
    || target.closest('[data-testid="msg-reaction-add"]')
  ) {
    return
  }
  reactionPickerOpen.value = false
}

function handleDocumentKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && contextMenuOpen.value) {
    contextMenuOpen.value = false
  }
}

async function copyMessageBody(): Promise<void> {
  const text = props.message.body_text ?? ''
  if (!text) return
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
    } else {
      const area = document.createElement('textarea')
      area.value = text
      area.setAttribute('readonly', '')
      area.style.position = 'fixed'
      area.style.top = '-1000px'
      document.body.appendChild(area)
      try {
        area.select()
        document.execCommand('copy')
      } finally {
        area.remove()
      }
    }
    copied.value = true
    if (copyTimer) clearTimeout(copyTimer)
    copyTimer = setTimeout(() => {
      copied.value = false
    }, 1500)
  } catch {
    // Ignore clipboard rejection.
  }
}

onMounted(() => {
  document.addEventListener('click', handleDocumentClick)
  document.addEventListener('keydown', handleDocumentKeydown)
})

onBeforeUnmount(() => {
  document.removeEventListener('click', handleDocumentClick)
  document.removeEventListener('keydown', handleDocumentKeydown)
  if (copyTimer) clearTimeout(copyTimer)
})
</script>

<template>
  <article
    class="msg-row denv-msg-row"
    :class="[
      `is-sender-${message.sender_kind}`,
      `layout-${layout}`,
      `align-${align}`,
      {
        'is-system': isSystem,
        'is-self': isSelf,
        'is-grouped': grouped,
        'is-titled-topic': isTitledTopicCard,
        'is-topic-anchor': isTopicRootAnchor,
        'is-pinned': pinned,
        'is-highlighted': highlighted,
        'is-recalled': isRecalled,
        'is-animate-in': animateEnter,
      },
    ]"
    :data-testid="rowTestId"
    :data-msg-id="message.id"
    :data-client-msg-id="message.client_msg_id"
    :data-seq="message.seq"
    :data-kind="message.kind"
    :data-grouped="grouped ? 'true' : 'false'"
    :data-align="align"
    :data-pinned="pinned ? 'true' : 'false'"
    :data-highlighted="highlighted ? 'true' : 'false'"
    @contextmenu="openContextMenu"
  >
    <!-- System divider / notice -->
    <template v-if="isSystem">
      <div class="msg-system-pill">
        <MarkdownRender :content="message.body_text" :search-query="searchQuery" />
      </div>
    </template>

    <!-- User / Agent message -->
    <template v-else>
      <div class="msg-avatar-col">
        <span class="avatar-msg-wrap" :class="{ 'is-hidden': grouped }">
          <DenvAvatar
            :id="author.id"
            :name="author.name"
            :avatar="author.avatar ?? null"
            :kind="author.kind"
            :rounded="author.kind === 'user' ? 'circle' : 'rounded'"
            :size="30"
            :alt="author.name"
            :data-testid="author.kind === 'user' ? 'msg-user-avatar' : 'msg-bot-avatar'"
          />
        </span>
        <time v-if="grouped && formattedTime" class="msg-grouped-time" aria-hidden="true">
          {{ formattedTime }}
        </time>
      </div>

      <div class="msg-row-body">
        <header class="msg-author-header" data-testid="msg-author-header">
          <strong class="msg-author-name">{{ author.name }}</strong>
          <span
            v-if="message.sender_kind !== 'user'"
            class="msg-author-bot-icon"
            :title="isZh ? 'AI 伙伴' : 'AI Companion'"
            :aria-label="isZh ? 'AI 伙伴' : 'AI Companion'"
            data-testid="msg-author-bot-icon"
          >
            <Bot :size="12" :stroke-width="1.8" aria-hidden="true" />
          </span>
          <time v-if="formattedTime" class="msg-time">{{ formattedTime }}</time>
          <span v-if="isEdited" class="msg-edited-badge" data-testid="msg-edited-badge">
            {{ isZh ? '已编辑' : 'edited' }}
          </span>
          <span v-if="pinned" class="msg-pinned-badge" data-testid="msg-pinned-badge">
            <Pin :size="10" aria-hidden="true" />
            <span>{{ isZh ? '已置顶' : 'Pinned' }}</span>
          </span>
          <span v-if="isTopicRootAnchor" class="msg-anchor-badge">
            {{ isZh ? '话题主消息' : 'Topic root' }}
          </span>
          <span
            v-if="deliveryStatus === 'sending'"
            class="msg-delivery-pill is-sending"
            data-testid="msg-delivery-sending"
          >
            <Clock :size="10" aria-hidden="true" />
            <span>{{ isZh ? '发送中…' : 'Sending…' }}</span>
          </span>
          <span
            v-else-if="deliveryStatus === 'failed'"
            class="msg-delivery-pill is-failed"
            :title="deliveryError || (isZh ? '发送失败' : 'Failed to send')"
            data-testid="msg-delivery-failed"
          >
            <AlertCircle :size="10" aria-hidden="true" />
            <span>{{ isZh ? '发送失败' : 'Failed' }}</span>
            <button
              type="button"
              class="msg-delivery-inline-btn"
              :disabled="!canRetry"
              data-testid="msg-delivery-retry-btn"
              @click.stop="retryFailed"
            >
              <RotateCcw :size="10" aria-hidden="true" />
              <span>{{ isZh ? '重试' : 'Retry' }}</span>
            </button>
            <button
              type="button"
              class="msg-delivery-inline-btn is-discard"
              data-testid="msg-delivery-discard-btn"
              @click.stop="emit('discard', message)"
            >
              <X :size="10" aria-hidden="true" />
            </button>
          </span>
        </header>

        <!-- Mirrored message indicator (also_send_to_main) -->
        <button
          v-if="mirroredFromTopic && !inTopicPanel"
          type="button"
          class="msg-mirror-link"
          data-testid="msg-mirrored-topic-link"
          @click.stop="emit('open-mirrored-topic', mirroredFromTopic)"
        >
          <CornerUpRight :size="12" aria-hidden="true" />
          <span>
            {{
              mirroredFromTopic.title
                ? (isZh ? `来自话题「${mirroredFromTopic.title}」` : `From topic "${mirroredFromTopic.title}"`)
                : (isZh ? '来自话题讨论' : 'From topic discussion')
            }}
          </span>
        </button>

        <!-- Recalled / deleted placeholder -->
        <div
          v-if="isRecalled"
          class="msg-recalled-pill"
          data-testid="msg-recalled-notice"
        >
          {{ isZh ? '此消息已撤回' : 'Message recalled' }}
        </div>

        <!-- Unknown kind safe fallback -->
        <div
          v-else-if="!knownKind"
          class="unknown-kind-fallback"
          data-testid="unknown-kind-fallback"
        >
          {{ message.kind }}
        </div>

        <!-- Discoverable Call Status Card (Fix #2) -->
        <div
          v-else-if="resolvedCallCard"
          class="msg-call-card"
          :class="`is-${resolvedCallCard.status}`"
          data-testid="msg-call-card"
        >
          <div class="msg-call-card-main">
            <span class="msg-call-icon-wrap" :class="`is-${resolvedCallCard.status}`" aria-hidden="true">
              <Video v-if="resolvedCallCard.mode === 'video'" :size="15" />
              <Monitor v-else-if="resolvedCallCard.mode === 'screen'" :size="15" />
              <Phone v-else :size="15" />
              <span v-if="resolvedCallCard.status === 'active'" class="msg-call-live-dot" />
            </span>

            <div class="msg-call-copy">
              <strong class="msg-call-title" data-testid="msg-call-card-title">{{ callCardTitle }}</strong>

              <div
                v-if="resolvedCallCard.status === 'active' && resolvedCallCard.participants.length > 0"
                class="msg-call-avatars"
                data-testid="msg-call-card-participants"
              >
                <span
                  v-for="p in resolvedCallCard.participants.slice(0, 4)"
                  :key="p.user_id"
                  class="msg-call-avatar-item"
                  :title="p.display_name"
                >
                  <DenvAvatar
                    :id="p.user_id"
                    :name="p.display_name"
                    :avatar="p.avatar_url ?? null"
                    kind="user"
                    rounded="circle"
                    :size="20"
                    :alt="p.display_name"
                  />
                </span>
                <span v-if="resolvedCallCard.participants.length > 4" class="msg-call-avatar-more">
                  +{{ resolvedCallCard.participants.length - 4 }}
                </span>
              </div>
            </div>

            <button
              v-if="resolvedCallCard.status === 'active'"
              type="button"
              class="msg-call-action-btn is-primary"
              data-testid="msg-call-join-btn"
              @click.stop="emit('join-call', resolvedCallCard)"
            >
              <Phone :size="12" aria-hidden="true" />
              <span>
                {{
                  isAlreadyInThisCall
                    ? (isZh ? '回到通话' : 'Return to call')
                    : (isZh ? '加入通话' : 'Join call')
                }}
              </span>
            </button>

            <button
              v-else-if="resolvedCallCard.note_id"
              type="button"
              class="msg-call-action-btn"
              data-testid="msg-call-note-btn"
              @click.stop="emit('open-meeting-note', resolvedCallCard)"
            >
              <FileText :size="12" aria-hidden="true" />
              <span>{{ isZh ? '查看 AI 纪要' : 'View AI Notes' }}</span>
            </button>
          </div>
        </div>

        <!-- Semantic card slot (approval_card, work_card, etc.) -->
        <slot v-else-if="message.kind !== 'text'" name="card" :message="message">
          <div class="cn-bubble" :class="bubbleVariantClass" :data-variant="layout === 'compact' ? 'ghost' : 'default'">
            <div data-slot="bubble-content" class="cn-bubble-content">
              <MarkdownRender :content="message.body_text" :search-query="searchQuery" />
            </div>
          </div>
        </slot>

        <!-- Inline Edit Box -->
        <div
          v-else-if="isEditing"
          class="msg-inline-editor"
          data-testid="msg-inline-editor"
        >
          <textarea
            ref="editTextareaRef"
            :value="editDraft"
            :readonly="!canEdit"
            class="msg-edit-textarea"
            rows="2"
            data-testid="msg-edit-textarea"
            @input="onEditInput"
            @keydown="onEditKeydown"
          />
          <div class="msg-edit-actions">
            <span class="msg-edit-hint">
              {{ isZh ? 'Enter 保存，Esc 取消' : 'Enter to save, Esc to cancel' }}
            </span>
            <div class="msg-edit-btns">
              <button
                type="button"
                class="msg-edit-btn is-cancel"
                data-testid="msg-edit-cancel"
                @click.stop="cancelEdit"
              >
                <X :size="12" aria-hidden="true" />
                <span>{{ isZh ? '取消' : 'Cancel' }}</span>
              </button>
              <button
                type="button"
                class="msg-edit-btn is-save"
                :disabled="!editDraft.trim() || !canEdit"
                data-testid="msg-edit-save"
                @click.stop="saveEdit"
              >
                <Check :size="12" aria-hidden="true" />
                <span>{{ isZh ? '保存' : 'Save' }}</span>
              </button>
            </div>
          </div>
        </div>

        <!-- Markdown text bubble / ghost -->
        <div
          v-else
          class="cn-bubble msg-surface"
          :class="[
            bubbleVariantClass,
            { 'is-topic-card': isTitledTopicCard, 'is-self': isSelf },
          ]"
          :data-variant="layout === 'compact' ? 'ghost' : 'default'"
          data-testid="msg-bubble-surface"
        >
          <div
            v-if="explicitTopicTitle && (!inTopicPanel || isTopicRootAnchor)"
            class="msg-topic-title-banner"
            data-testid="msg-topic-title"
          >
            <Hash :size="13" class="msg-topic-hash" aria-hidden="true" />
            <strong class="msg-topic-title-text">{{ explicitTopicTitle }}</strong>
          </div>

          <div data-slot="bubble-content" class="cn-bubble-content msg-markdown-wrap">
            <!-- Structured Quote Reference inside message -->
            <button
              v-if="resolvedQuotedMessage"
              type="button"
              class="msg-quoted-ref"
              data-testid="msg-quoted-ref"
              @click.stop="resolvedQuotedMessage.messageId && emit('jump-to-quote', resolvedQuotedMessage.messageId)"
            >
              <span class="msg-quoted-rail" aria-hidden="true" />
              <span class="msg-quoted-copy">
                <strong class="msg-quoted-author">{{ resolvedQuotedMessage.authorName }}</strong>
                <span class="msg-quoted-excerpt">{{ resolvedQuotedMessage.excerpt }}</span>
              </span>
            </button>

            <MarkdownRender
              v-if="message.body_text"
              :content="message.body_text"
              :search-query="searchQuery"
            />

            <!-- Attachments (images, inline video, audio/voice waveform, rich file download cards) -->
            <div
              v-if="resolvedAttachments.length > 0"
              class="msg-attachments"
              data-testid="msg-attachments"
            >
              <DenvAttachmentCard
                v-for="att in resolvedAttachments"
                :key="att.id"
                :attachment="att"
                :resolve-url="resolveAttachmentUrl"
                :download-handler="downloadAttachment"
                :locale="locale"
                @open-lightbox="onOpenAttachmentLightbox"
                @download="onDownloadAttachment"
              />
            </div>
          </div>

          <DenvTopicSummaryBar
            v-if="showTopicSummary && isTitledTopicCard && layout === 'bubble' && topicSummary"
            :summary="topicSummary"
            :layout="layout"
            :active="isActiveTopic"
            :locale="locale"
            embedded
            @open="emit('open-topic', $event)"
          />
        </div>

        <slot v-if="!isRecalled && message.dispatches?.length" name="dispatches" :message="message" />

        <!-- Clickable Emoji Reaction Chips -->
        <div
          v-if="reactions.length > 0 && !isRecalled"
          class="msg-reactions-row"
          role="group"
          :aria-label="isZh ? '表情回应' : 'Reactions'"
          data-testid="msg-reactions-row"
        >
          <button
            v-for="reaction in reactions"
            :key="reaction.emoji"
            type="button"
            class="msg-reaction-chip"
            :disabled="!showReactAction"
            :class="{ 'is-active': reaction.reactedBySelf }"
            :aria-pressed="reaction.reactedBySelf"
            :data-emoji="reaction.emoji"
            :data-testid="`msg-reaction-chip-${reaction.emoji}`"
            @click.stop="emit('react', { message, emoji: reaction.emoji })"
          >
            <span class="msg-reaction-emoji">{{ reaction.emoji }}</span>
            <span class="msg-reaction-count">{{ reaction.count }}</span>
          </button>

          <button
            v-if="showReactAction"
            ref="reactionAddBtnRef"
            type="button"
            class="msg-reaction-add"
            :title="isZh ? '添加回应' : 'Add reaction'"
            :aria-label="isZh ? '添加回应' : 'Add reaction'"
            data-testid="msg-reaction-add"
            @click.stop="toggleReactionPicker(reactionAddBtnRef)"
          >
            <Plus :size="11" aria-hidden="true" />
          </button>
        </div>

        <!-- Topic summary bar underneath normal bubble OR compact left-guide line -->
        <div
          v-if="showTopicSummary && !(isTitledTopicCard && layout === 'bubble') && topicSummary"
          class="msg-topic-summary-wrap"
          :class="`is-${layout}`"
        >
          <DenvTopicSummaryBar
            :summary="topicSummary"
            :layout="layout"
            :active="isActiveTopic"
            :locale="locale"
            @open="emit('open-topic', $event)"
          />
        </div>
      </div>

      <!-- Hover quick-action toolbar (Feishu / Slack / Discord floating pill) -->
      <div
        v-if="showQuickActions"
        class="msg-quick-actions"
        :class="{ 'is-picker-open': reactionPickerOpen || contextMenuOpen }"
        role="toolbar"
        :aria-label="isZh ? '消息操作' : 'Message actions'"
        data-testid="msg-quick-actions"
      >
        <template v-if="showReactAction">
          <button
            v-for="emoji in QUICK_BAR_EMOJIS"
            :key="emoji"
            type="button"
            class="msg-action-btn msg-action-emoji-btn"
            :title="isZh ? `快速回应 ${emoji}` : `React ${emoji}`"
            :aria-label="isZh ? `快速回应 ${emoji}` : `React ${emoji}`"
            @click.stop="emit('react', { message, emoji })"
          >
            <span>{{ emoji }}</span>
          </button>
          <button
            ref="reactionTriggerRef"
            type="button"
            class="msg-action-btn"
            :class="{ 'is-active': reactionPickerOpen }"
            :title="isZh ? '更多表情' : 'More reactions'"
            :aria-label="isZh ? '更多表情' : 'More reactions'"
            data-testid="msg-action-react"
            @click.stop="toggleReactionPicker(reactionTriggerRef)"
          >
            <SmilePlus :size="13" aria-hidden="true" />
          </button>
          <span class="msg-action-sep" aria-hidden="true" />
        </template>

        <button
          v-if="canReplyInTopic"
          type="button"
          class="msg-action-btn"
          :title="isZh ? '在话题中回复' : 'Reply in topic'"
          :data-testid="`reply-in-topic-${message.id}`"
          @click.stop="emit('reply-in-topic', message)"
        >
          <MessageSquarePlus :size="13" aria-hidden="true" />
          <span class="msg-action-label">{{ isZh ? '话题' : 'Thread' }}</span>
        </button>

        <button
          type="button"
          class="msg-action-btn"
          :title="isZh ? '引用回复' : 'Quote reply'"
          :aria-label="isZh ? '引用回复' : 'Quote reply'"
          data-testid="msg-action-quote"
          @click.stop="emitQuote"
        >
          <Quote :size="13" aria-hidden="true" />
        </button>

        <button
          v-if="canCreateTask && !inTopicPanel"
          type="button"
          class="msg-action-btn"
          :title="isZh ? '转为看板任务' : 'Turn into task'"
          :aria-label="isZh ? '转为看板任务' : 'Turn into task'"
          data-testid="msg-action-create-task"
          @click.stop="emit('create-task', message)"
        >
          <ListTodo :size="13" aria-hidden="true" />
        </button>

        <button
          type="button"
          class="msg-action-btn"
          :class="{ 'is-copied': copied }"
          :title="copied ? (isZh ? '已复制' : 'Copied') : (isZh ? '复制' : 'Copy')"
          :aria-label="copied ? (isZh ? '已复制' : 'Copied') : (isZh ? '复制' : 'Copy')"
          data-testid="msg-action-copy"
          @click.stop="copyMessageBody"
        >
          <Check v-if="copied" :size="13" aria-hidden="true" />
          <Copy v-else :size="13" aria-hidden="true" />
        </button>

        <button
          v-if="showPinAction"
          type="button"
          class="msg-action-btn"
          :class="{ 'is-pinned': pinned }"
          :title="pinned ? (isZh ? '取消置顶' : 'Unpin') : (isZh ? '置顶消息' : 'Pin message')"
          :aria-label="pinned ? (isZh ? '取消置顶' : 'Unpin') : (isZh ? '置顶消息' : 'Pin message')"
          data-testid="msg-action-pin"
          @click.stop="emit('toggle-pin', message)"
        >
          <PinOff v-if="pinned" :size="13" aria-hidden="true" />
          <Pin v-else :size="13" aria-hidden="true" />
        </button>

        <button
          v-if="showEditAction"
          type="button"
          class="msg-action-btn"
          :title="isZh ? '编辑消息' : 'Edit message'"
          :aria-label="isZh ? '编辑消息' : 'Edit message'"
          data-testid="msg-action-edit"
          @click.stop="beginEdit"
        >
          <Pencil :size="13" aria-hidden="true" />
        </button>

        <button
          v-if="showDeleteAction"
          type="button"
          class="msg-action-btn is-danger"
          :title="isZh ? '撤回/删除' : 'Delete / Recall'"
          :aria-label="isZh ? '撤回/删除' : 'Delete / Recall'"
          data-testid="msg-action-delete"
          @click.stop="emit('delete', message)"
        >
          <Trash2 :size="13" aria-hidden="true" />
        </button>
      </div>

      <!-- Right-click Context Menu (Feishu / Discord / Slack) -->
      <Teleport to="body">
        <div
          v-if="contextMenuOpen"
          ref="contextMenuRef"
          class="msg-context-menu"
          :style="contextMenuPos"
          role="menu"
          data-testid="msg-context-menu"
          @click.stop
        >
          <div v-if="showReactAction" class="msg-ctx-emoji-row">
            <button
              v-for="emoji in CONTEXT_MENU_EMOJIS"
              :key="emoji"
              type="button"
              class="msg-ctx-emoji-btn"
              @click="runContextAction(() => emit('react', { message, emoji }))"
            >
              {{ emoji }}
            </button>
          </div>
          <div v-if="showReactAction" class="msg-ctx-sep" />
          <button type="button" role="menuitem" class="msg-ctx-item" @click="runContextAction(emitQuote)">
            <Quote :size="13" aria-hidden="true" />
            <span>{{ isZh ? '引用回复' : 'Quote reply' }}</span>
          </button>
          <button
            v-if="canReplyInTopic"
            type="button"
            role="menuitem"
            class="msg-ctx-item"
            @click="runContextAction(() => emit('reply-in-topic', message))"
          >
            <MessageSquarePlus :size="13" aria-hidden="true" />
            <span>{{ isZh ? '在话题中回复' : 'Reply in thread' }}</span>
          </button>
          <button
            v-if="canCreateTask && !inTopicPanel"
            type="button"
            role="menuitem"
            class="msg-ctx-item"
            data-testid="msg-ctx-create-task"
            @click="runContextAction(() => emit('create-task', message))"
          >
            <ListTodo :size="13" aria-hidden="true" />
            <span>{{ isZh ? '转为看板任务' : 'Turn into task' }}</span>
          </button>
          <button type="button" role="menuitem" class="msg-ctx-item" @click="runContextAction(() => { void copyMessageBody() })">
            <Copy :size="13" aria-hidden="true" />
            <span>{{ isZh ? '复制文本' : 'Copy text' }}</span>
          </button>
          <button
            v-if="showPinAction"
            type="button"
            role="menuitem"
            class="msg-ctx-item"
            @click="runContextAction(() => emit('toggle-pin', message))"
          >
            <PinOff v-if="pinned" :size="13" aria-hidden="true" />
            <Pin v-else :size="13" aria-hidden="true" />
            <span>{{ pinned ? (isZh ? '取消置顶' : 'Unpin message') : (isZh ? '置顶消息' : 'Pin message') }}</span>
          </button>
          <template v-if="showEditAction || showDeleteAction">
            <div class="msg-ctx-sep" />
            <button
              v-if="showEditAction"
              type="button"
              role="menuitem"
              class="msg-ctx-item"
              @click="runContextAction(beginEdit)"
            >
              <Pencil :size="13" aria-hidden="true" />
              <span>{{ isZh ? '编辑消息' : 'Edit message' }}</span>
            </button>
            <button
              v-if="showDeleteAction"
              type="button"
              role="menuitem"
              class="msg-ctx-item is-danger"
              @click="runContextAction(() => emit('delete', message))"
            >
              <Trash2 :size="13" aria-hidden="true" />
              <span>{{ isZh ? '撤回 / 删除' : 'Delete / Recall' }}</span>
            </button>
          </template>
        </div>
      </Teleport>

      <DenvEmojiPicker
        :open="reactionPickerOpen"
        :placement="reactionPlacement"
        :locale="locale"
        :active-emojis="activeReactionEmojis"
        quick-only
        @select="onSelectReaction"
        @close="reactionPickerOpen = false"
      />
    </template>
  </article>
</template>

<style scoped>
@keyframes denv-message-row-in {
  from {
    opacity: 0;
    transform: translateY(6px);
  }
  to {
    opacity: 1;
    transform: translateY(0);
  }
}

@keyframes denv-user-msg-in {
  from {
    opacity: 0;
    transform: translateY(5px) scale(0.985);
  }
  to {
    opacity: 1;
    transform: translateY(0) scale(1);
  }
}

@keyframes markdown-anchor-flash {
  0% {
    background: color-mix(in srgb, var(--accent-primary) 18%, transparent);
    box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent-primary) 26%, transparent);
  }
  100% {
    background: transparent;
    box-shadow: 0 0 0 0 transparent;
  }
}

.denv-msg-row {
  position: relative;
  display: flex;
  align-items: flex-start;
  gap: 10px;
  min-width: 0;
  max-width: 100%;
  border-radius: var(--radius-control, 8px);
}

.denv-msg-row.is-animate-in:not(.is-self) {
  animation: denv-message-row-in var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-msg-row.is-animate-in.is-self {
  animation: denv-user-msg-in var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-msg-row.is-highlighted {
  animation: markdown-anchor-flash 0.95s ease;
}

.denv-msg-row.is-system {
  width: 100%;
  align-self: stretch;
  justify-content: center;
  padding: 4px 0;
}

.msg-system-pill {
  max-width: 84%;
  padding: 5px 12px;
  border-radius: 999px;
  border: 1px solid var(--border-card, var(--border-muted));
  background: color-mix(in srgb, var(--surface-raised) 72%, transparent);
  color: var(--text-muted);
  font-size: 12px;
  text-align: center;
}

/* ── Bubble (IM/Feishu) layout ── */
.denv-msg-row.layout-bubble:not(.is-system) {
  width: fit-content;
  max-width: min(82%, 720px);
  align-self: flex-start;
  padding: 2px 0;
}

.denv-msg-row.layout-bubble.align-end:not(.is-system) {
  flex-direction: row-reverse;
  align-self: flex-end;
  margin-left: auto;
}

.denv-msg-row.layout-bubble .msg-row-body {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  max-width: 100%;
  min-width: 0;
}

.denv-msg-row.layout-bubble.align-end .msg-row-body {
  align-items: flex-end;
}

.denv-msg-row.layout-bubble.align-end .msg-author-header {
  flex-direction: row-reverse;
}

/* ── Compact (Discord) layout ── */
.denv-msg-row.layout-compact {
  width: 100%;
  align-self: stretch;
  flex-direction: row;
  padding: 5px 10px;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-msg-row.layout-compact:hover {
  background: color-mix(in srgb, var(--surface-hover, var(--surface-raised)) 55%, transparent);
}

.denv-msg-row.layout-compact.is-grouped {
  padding-top: 2px;
  padding-bottom: 2px;
}

.denv-msg-row.layout-compact.is-grouped .msg-author-header {
  display: none;
}

.denv-msg-row.layout-compact .msg-row-body {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  align-items: stretch;
}

/* ── Avatar column ── */
.msg-avatar-col {
  position: relative;
  width: 32px;
  flex: 0 0 32px;
  display: flex;
  justify-content: center;
  padding-top: 2px;
}

.avatar-msg-wrap {
  display: inline-flex;
  align-items: center;
  justify-content: center;
}

.avatar-msg-wrap.is-hidden {
  visibility: hidden;
  height: 0;
  overflow: hidden;
}

.msg-grouped-time {
  font-size: 10px;
  line-height: 20px;
  color: var(--text-muted);
  opacity: 0;
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
  transition: opacity var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-msg-row.layout-compact.is-grouped:hover .msg-grouped-time {
  opacity: 0.85;
}

/* ── Author header ── */
.msg-author-header {
  display: flex;
  align-items: baseline;
  gap: 6px;
  min-width: 0;
  margin-bottom: 3px;
  font-size: 11.5px;
  color: var(--text-muted);
}

.msg-author-name {
  font-weight: 600;
  color: var(--text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.denv-msg-row.layout-compact .msg-author-name {
  color: var(--text-primary);
  font-size: 12.5px;
}

.msg-author-bot-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  color: var(--text-muted);
}

.msg-author-bot-icon svg {
  flex-shrink: 0;
}

.msg-time {
  flex-shrink: 0;
  white-space: nowrap;
  font-size: 11px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.msg-edited-badge {
  flex-shrink: 0;
  white-space: nowrap;
  font-size: 10.5px;
  color: var(--text-muted);
  font-style: italic;
}

.msg-pinned-badge {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 3px;
  flex-shrink: 0;
  white-space: nowrap;
  padding: 0 6px;
  height: 17px;
  border-radius: 999px;
  font-size: 10px;
  font-weight: 600;
  background: color-mix(in srgb, var(--accent-warning, #d29922) 14%, transparent);
  color: var(--accent-warning, #9a6700);
}

.msg-pinned-badge svg {
  flex-shrink: 0;
}

.msg-anchor-badge {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  flex-shrink: 0;
  white-space: nowrap;
  padding: 0 6px;
  height: 18px;
  border-radius: 999px;
  font-size: 10px;
  font-weight: 600;
  background: color-mix(in srgb, var(--accent-primary) 14%, transparent);
  color: var(--accent-primary);
}

/* ── Mirrored topic link ── */
.msg-mirror-link {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  margin-bottom: 4px;
  padding: 2px 7px;
  border: 1px solid color-mix(in srgb, var(--accent-primary) 26%, var(--border-card));
  border-radius: 999px;
  background: color-mix(in srgb, var(--accent-primary) 8%, transparent);
  color: var(--accent-primary);
  font: inherit;
  font-size: 11px;
  white-space: nowrap;
  cursor: pointer;
  max-width: 100%;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.msg-mirror-link svg {
  flex-shrink: 0;
}

.msg-mirror-link:hover {
  background: color-mix(in srgb, var(--accent-primary) 14%, transparent);
}

/* ── Discoverable Call Status Card ── */
.msg-call-card {
  display: flex;
  flex-direction: column;
  width: min(100%, 400px);
  padding: 10px 12px;
  border-radius: 11px;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  background: var(--surface-raised, #fafafa);
  color: var(--text-primary, #18181b);
  box-sizing: border-box;
}

.msg-call-card.is-active {
  border-color: var(--border-default, var(--accent-primary, #18181b));
  background: var(--surface-section, #f4f4f5);
}

.msg-call-card-main {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.msg-call-icon-wrap {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  border-radius: 9px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #ffffff);
  color: var(--text-secondary);
  flex-shrink: 0;
}

.msg-call-icon-wrap.is-active {
  background: var(--bg-primary-button, var(--accent-primary, #18181b));
  border-color: transparent;
  color: var(--text-on-primary, #ffffff);
}

.msg-call-icon-wrap svg {
  flex-shrink: 0;
}

.msg-call-live-dot {
  position: absolute;
  top: -2px;
  right: -2px;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--accent-success, #16a34a);
  border: 1.5px solid var(--surface-section, #ffffff);
}

.msg-call-copy {
  display: flex;
  flex-direction: column;
  gap: 4px;
  flex: 1 1 auto;
  min-width: 0;
}

.msg-call-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
  line-height: 1.35;
  overflow: hidden;
  text-overflow: ellipsis;
}

.msg-call-avatars {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
}

.msg-call-avatar-item {
  display: inline-flex;
  margin-left: -4px;
  border-radius: 999px;
  border: 1.5px solid var(--surface-section, #ffffff);
}

.msg-call-avatar-item:first-child {
  margin-left: 0;
}

.msg-call-avatar-more {
  margin-left: 5px;
  font-size: 11px;
  font-weight: 600;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.msg-call-action-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 28px;
  padding: 0 11px;
  border-radius: 7px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #ffffff);
  color: var(--text-primary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) ease, color var(--duration-tap, 120ms) ease;
}

.msg-call-action-btn svg {
  flex-shrink: 0;
}

.msg-call-action-btn:hover {
  background: var(--surface-hover, #e4e4e7);
}

.msg-call-action-btn.is-primary {
  border-color: transparent;
  background: var(--bg-primary-button, var(--accent-primary, #18181b));
  color: var(--text-on-primary, #ffffff);
}

.msg-call-action-btn.is-primary:hover {
  background: var(--bg-primary-button-hover, #27272a);
}

/* ── Recalled notice ── */
.msg-recalled-pill {
  display: inline-flex;
  align-items: center;
  padding: 5px 10px;
  border-radius: 8px;
  border: 1px dashed var(--border-muted, var(--border-card));
  color: var(--text-muted);
  font-size: 12px;
  font-style: italic;
}

/* ── Structured quote reference inside message ── */
.msg-quoted-ref {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: stretch;
  gap: 7px;
  width: 100%;
  max-width: 100%;
  margin-bottom: 6px;
  padding: 4px 8px 4px 6px;
  border: 1px solid var(--border-card, var(--border-muted));
  border-radius: 7px;
  background: color-mix(in srgb, var(--surface-section) 72%, transparent);
  color: var(--text-secondary);
  text-align: left;
  font: inherit;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.msg-quoted-ref:hover {
  background: var(--surface-hover);
  border-color: var(--border-default, var(--border-card));
}

.msg-quoted-rail {
  width: 2.5px;
  border-radius: 999px;
  background: var(--accent-primary);
  flex-shrink: 0;
}

.msg-quoted-copy {
  display: flex;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
  flex: 1;
}

.msg-quoted-author {
  font-size: 11px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.msg-quoted-excerpt {
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* ── Attachments inside message ── */
.msg-attachments {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 6px;
}

/* ── Inline edit mode ── */
.msg-inline-editor {
  display: flex;
  flex-direction: column;
  gap: 6px;
  width: min(100%, 540px);
  padding: 8px 10px;
  border-radius: 10px;
  border: 1px solid var(--border-input-focus, var(--accent-primary));
  background: var(--surface-section);
  box-shadow: var(--shadow-focus, 0 0 0 2px color-mix(in srgb, var(--accent-primary) 18%, transparent));
}

.msg-edit-textarea {
  width: 100%;
  min-height: 44px;
  max-height: 180px;
  padding: 2px;
  border: 0;
  outline: none;
  resize: none;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 13px;
  line-height: 1.5;
}

.msg-edit-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.msg-edit-hint {
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
}

.msg-edit-btns {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
}

.msg-edit-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 9px;
  border-radius: 6px;
  border: 1px solid var(--border-card, var(--border-muted));
  background: var(--surface-raised);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.msg-edit-btn svg {
  flex-shrink: 0;
}

.msg-edit-btn:hover:not(:disabled) {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.msg-edit-btn.is-save {
  border-color: transparent;
  background: var(--bg-primary-button, var(--accent-primary));
  color: var(--text-on-primary, #ffffff);
}

.msg-edit-btn.is-save:hover:not(:disabled) {
  background: var(--bg-primary-button-hover, color-mix(in srgb, var(--accent-primary) 88%, #ffffff));
  color: var(--text-on-primary, #ffffff);
}

.msg-edit-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

/* ── Bubble / ghost surface ── */
.msg-surface {
  display: flex;
  flex-direction: column;
  min-width: 0;
  max-width: 100%;
}

.msg-surface.cn-bubble-variant-peer {
  border-radius: 4px 12px 12px 12px;
  border: 1px solid var(--border-card, var(--border-muted));
  background: var(--surface-raised);
}

.msg-surface.cn-bubble-variant-self {
  border-radius: 12px 4px 12px 12px;
  border: 1px solid color-mix(in srgb, var(--accent-primary) 28%, var(--border-card));
  background: color-mix(in srgb, var(--accent-primary) 12%, var(--surface-raised));
}

.msg-surface.cn-bubble-variant-peer > .cn-bubble-content,
.msg-surface.cn-bubble-variant-self > .cn-bubble-content {
  padding: 8px 12px;
  border: 0;
  background: transparent;
  color: var(--text-primary);
}

.msg-surface.cn-bubble-variant-ghost {
  border: none;
  background: transparent;
}

.msg-surface.cn-bubble-variant-ghost > .cn-bubble-content {
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--text-primary);
}

/* Feishu-style explicit named topic card */
.msg-surface.is-topic-card.cn-bubble-variant-peer,
.msg-surface.is-topic-card.cn-bubble-variant-self {
  border-radius: var(--radius-card, 10px);
  overflow: hidden;
  border: 1px solid color-mix(in srgb, var(--accent-primary) 30%, var(--border-card));
  background: var(--surface-raised);
}

.msg-topic-title-banner {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 7px 11px;
  border-bottom: 1px solid var(--border-card, var(--border-muted));
  background: color-mix(in srgb, var(--accent-primary) 9%, var(--surface-section));
  color: var(--text-primary);
  font-size: 12.5px;
}

.msg-surface.cn-bubble-variant-ghost .msg-topic-title-banner {
  display: inline-flex;
  align-self: flex-start;
  padding: 3px 9px;
  margin-bottom: 5px;
  border-radius: var(--radius-control, 6px);
  border: 1px solid color-mix(in srgb, var(--accent-primary) 26%, var(--border-card));
}

.msg-topic-hash {
  color: var(--accent-primary);
  flex-shrink: 0;
}

.msg-topic-title-text {
  font-weight: 600;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* ── Reaction Chips ── */
.msg-reactions-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px;
  margin-top: 5px;
}

.msg-reaction-chip {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  height: 22px;
  padding: 0 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card, var(--border-muted));
  background: var(--surface-raised);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  line-height: 1;
  white-space: nowrap;
  cursor: pointer;
  transition:
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.msg-reaction-chip:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.msg-reaction-chip:active {
  transform: scale(0.95);
}

.msg-reaction-chip.is-active {
  border-color: color-mix(in srgb, var(--accent-primary) 42%, var(--border-card));
  background: color-mix(in srgb, var(--accent-primary) 12%, var(--surface-raised));
  color: var(--text-primary);
  font-weight: 600;
}

.msg-reaction-emoji {
  font-size: 12.5px;
}

.msg-reaction-count {
  font-variant-numeric: tabular-nums;
}

.msg-reaction-add {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  padding: 0;
  border-radius: 999px;
  border: 1px dashed var(--border-card, var(--border-muted));
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.msg-reaction-add svg {
  flex-shrink: 0;
}

.msg-reaction-add:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.msg-topic-summary-wrap {
  margin-top: 6px;
  max-width: 100%;
}

.msg-topic-summary-wrap.is-compact {
  margin-left: 12px;
  padding-left: 4px;
}

/* ── Hover quick-action toolbar ── */
.msg-quick-actions {
  position: absolute;
  top: -12px;
  right: 8px;
  z-index: 4;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 2px;
  padding: 2px 4px;
  border-radius: var(--radius-control, 8px);
  border: 1px solid var(--border-default, var(--border-card));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(12px);
  -webkit-backdrop-filter: blur(12px);
  box-shadow: var(--shadow-panel, 0 4px 14px rgba(0, 0, 0, 0.14));
  opacity: 0;
  pointer-events: none;
  transform: translateY(4px) scale(0.98);
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-msg-row.layout-bubble.align-start .msg-quick-actions {
  right: 8px;
  left: auto;
}

.denv-msg-row.layout-bubble.align-end .msg-quick-actions {
  right: 42px;
  left: auto;
}

.denv-msg-row:hover .msg-quick-actions,
.denv-msg-row:focus-within .msg-quick-actions,
.msg-quick-actions.is-picker-open {
  opacity: 1;
  pointer-events: auto;
  transform: translateY(0) scale(1);
}

.msg-action-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 24px;
  min-width: 24px;
  padding: 0 6px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  cursor: pointer;
  white-space: nowrap;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.msg-action-btn svg {
  flex-shrink: 0;
}

.msg-action-btn:hover {
  background: var(--surface-hover, var(--surface-raised));
  color: var(--text-primary);
}

.msg-action-btn:active {
  transform: scale(0.95);
}

.msg-action-btn.is-active,
.msg-action-btn.is-pinned {
  color: var(--accent-primary);
  background: color-mix(in srgb, var(--accent-primary) 10%, transparent);
}

.msg-action-btn.is-copied {
  color: var(--accent-success, #1a7f37);
}

.msg-action-btn.is-danger:hover {
  background: color-mix(in srgb, var(--accent-danger, #cf222e) 12%, transparent);
  color: var(--accent-danger, #cf222e);
}

.msg-action-label {
  font-weight: 500;
}

.msg-action-emoji-btn {
  padding: 0 4px;
  font-size: 13px;
}

.msg-action-sep {
  width: 1px;
  height: 14px;
  margin: 0 2px;
  background: var(--border-card, var(--border-muted));
  flex-shrink: 0;
}

.msg-delivery-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 0 6px;
  height: 18px;
  border-radius: 999px;
  font-size: 10.5px;
  font-weight: 500;
  white-space: nowrap;
}

.msg-delivery-pill.is-sending {
  color: var(--text-muted);
  background: color-mix(in srgb, var(--surface-raised) 80%, transparent);
}

.msg-delivery-pill.is-failed {
  color: var(--accent-danger, #cf222e);
  background: color-mix(in srgb, var(--accent-danger, #cf222e) 11%, transparent);
  border: 1px solid color-mix(in srgb, var(--accent-danger, #cf222e) 28%, transparent);
}

.msg-delivery-inline-btn {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 0 4px;
  height: 15px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  font: inherit;
  font-size: 10px;
  font-weight: 600;
  cursor: pointer;
}

.msg-delivery-inline-btn:hover {
  background: color-mix(in srgb, var(--accent-danger, #cf222e) 16%, transparent);
}

/* ── Right-click Context Menu ── */
.msg-context-menu {
  position: fixed;
  z-index: 950;
  width: 212px;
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

.msg-ctx-emoji-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 2px 3px 4px;
  gap: 2px;
}

.msg-ctx-emoji-btn {
  width: 28px;
  height: 28px;
  border: none;
  border-radius: 7px;
  background: transparent;
  font-size: 14px;
  cursor: pointer;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  transition: background-color 110ms ease, transform 110ms ease;
}

.msg-ctx-emoji-btn:hover {
  background: var(--surface-hover, var(--surface-raised));
  transform: scale(1.1);
}

.msg-ctx-sep {
  height: 1px;
  margin: 3px 4px;
  background: var(--border-card, var(--border-muted));
}

.msg-ctx-item {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  height: 30px;
  padding: 0 8px;
  border: none;
  border-radius: 7px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12.5px;
  text-align: left;
  cursor: pointer;
}

.msg-ctx-item:hover {
  background: var(--surface-hover, var(--surface-raised));
}

.msg-ctx-item.is-danger {
  color: var(--accent-danger, #cf222e);
}

.msg-ctx-item.is-danger:hover {
  background: color-mix(in srgb, var(--accent-danger, #cf222e) 12%, transparent);
}

@media (prefers-reduced-motion: reduce) {
  .denv-msg-row.is-animate-in:not(.is-self),
  .denv-msg-row.is-animate-in.is-self {
    animation: none;
  }

  .denv-msg-row.is-highlighted {
    animation: none;
    background: var(--accent-soft, rgba(24, 24, 27, 0.08));
  }

  .msg-quick-actions,
  .msg-action-btn,
  .msg-reaction-chip,
  .denv-msg-row.layout-compact {
    transition: none;
  }

  .msg-action-btn:active,
  .msg-reaction-chip:active {
    transform: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-msg-row.is-animate-in:not(.is-self),
:global(:root[data-reduced-motion='true']) .denv-msg-row.is-animate-in.is-self,
:global(:root[data-reduced-motion='true']) .denv-msg-row.is-highlighted {
  animation: none;
}

:global(:root[data-reduced-motion='true']) .msg-quick-actions,
:global(:root[data-reduced-motion='true']) .msg-action-btn,
:global(:root[data-reduced-motion='true']) .msg-reaction-chip {
  transition: none;
}
</style>
