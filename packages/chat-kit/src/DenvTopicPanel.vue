<script setup lang="ts">
/**
 * Feishu-style replyable Topic Panel (`@denv/chat-kit`).
 *
 * Works seamlessly in BOTH:
 * - `mode="drawer"` inside right `InspectorDrawer` (header has Expand-to-Center + Close)
 * - `mode="focus"` full-width inside `MainStage` (header has `← 返回主对话` + Dock-to-Right + Close)
 *
 * Pure Props/Events component (zero store dependencies).
 */
import { computed, nextTick, ref, watch } from 'vue'
import {
  ArrowLeft,
  Check,
  Hash,
  ListTodo,
  Maximize2,
  MessageSquare,
  PanelLeft,
  PanelRight,
  Pencil,
  Send,
  X,
} from '@lucide/vue'
import type { MessageDto, WorkItemDto } from '@denv/ui-core/generated/contracts.gen'
import { UiCheckbox, UiInput } from '@denv/tinadec-ui/ui'
import DenvComposer, { type DenvComposerSubmitPayload } from './DenvComposer.vue'
import DenvMessageItem from './DenvMessageItem.vue'
import DenvMessageStream from './DenvMessageStream.vue'
import type { ChatMentionCandidate } from './chatMentions'
import type { ChatSlashCommand, ChatSlashCommandEvent } from './chatSlashCommands'
import {
  type ChatAuthorProfile,
  type ChatComposerAttachment,
  type ChatMessageAttachment,
  type ChatMessageReaction,
  type ChatQuotedMessage,
  type DenvCallCardPayload,
  type DenvChatLayout,
} from './chatLayout'

export interface DenvTopicReplySubmitPayload {
  body: string
  mentionedIds: string[]
  alsoSendToMain: boolean
  quotedMessage?: ChatQuotedMessage | null
  attachments?: ChatComposerAttachment[]
}

const props = withDefaults(defineProps<{
  topicId: string
  title?: string | null
  rootMessage: MessageDto | null
  replies: readonly MessageDto[]
  canMarkRead?: boolean
  linkedWorkItems?: readonly WorkItemDto[]
  hasMore?: boolean
  error?: string | null
  mode: 'drawer' | 'focus'
  layout: DenvChatLayout
  selfSenderId?: string
  resolveAuthor: (message: MessageDto) => ChatAuthorProfile
  mentionCandidates?: readonly ChatMentionCandidate[]
  reactionsByMsgId?: Record<string, readonly ChatMessageReaction[]>
  editingMessageId?: string | null
  searchQuery?: string
  highlightMessageId?: string | null
  slashCommands?: readonly ChatSlashCommand[]
  draftKey?: string | null
  disabled?: boolean
  sending?: boolean
  sendOnEnter?: boolean
  defaultAlsoSendToMain?: boolean
  resolveAttachmentUrl?: (attachment: ChatMessageAttachment) => Promise<string> | string
  downloadAttachment?: (attachment: ChatMessageAttachment) => Promise<void> | void
  activeCallRoomId?: string | null
  locale?: string
}>(), {
  title: null,
  canMarkRead: true,
  linkedWorkItems: () => [],
  hasMore: false,
  error: null,
  selfSenderId: 'usr_self',
  mentionCandidates: () => [],
  reactionsByMsgId: () => ({}),
  editingMessageId: null,
  searchQuery: '',
  highlightMessageId: null,
  slashCommands: undefined,
  draftKey: null,
  disabled: false,
  sending: false,
  sendOnEnter: true,
  defaultAlsoSendToMain: false,
  resolveAttachmentUrl: undefined,
  downloadAttachment: undefined,
  activeCallRoomId: null,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  close: []
  'reply-seen': [message: MessageDto]
  'expand-focus': []
  'dock-right': []
  'toggle-layout': []
  'update-title': [title: string]
  'submit-reply': [payload: DenvTopicReplySubmitPayload]
  react: [payload: { message: MessageDto; emoji: string }]
  'edit-start': [message: MessageDto]
  'edit-save': [payload: { message: MessageDto; body: string }]
  'edit-cancel': [message: MessageDto]
  delete: [message: MessageDto]
  'slash-command': [event: ChatSlashCommandEvent]
  'edit-last-own': []
  'open-work-item': [item: WorkItemDto]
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

const streamRef = ref<InstanceType<typeof DenvMessageStream> | null>(null)
const composerRef = ref<InstanceType<typeof DenvComposer> | null>(null)

const draft = ref('')
const quotedMessage = ref<ChatQuotedMessage | null>(null)
const alsoSendToMain = ref(props.defaultAlsoSendToMain)
const editingTitle = ref(false)
const titleDraft = ref('')

const isZh = computed(() => props.locale.startsWith('zh'))

const resolvedDraftKey = computed(() => props.draftKey ?? (props.topicId ? `topic:${props.topicId}` : null))

const resolvedTitle = computed(() => {
  const custom = props.title?.trim()
  if (custom) return custom
  return isZh.value ? '话题讨论' : 'Topic'
})

const replyCountLabel = computed(() => {
  const count = props.replies.length
  return isZh.value ? `${count} 条回复` : `${count} ${count === 1 ? 'reply' : 'replies'}`
})

const rootAuthor = computed<ChatAuthorProfile | null>(() =>
  props.rootMessage ? props.resolveAuthor(props.rootMessage) : null,
)

function startEditTitle(): void {
  titleDraft.value = props.title?.trim() ?? ''
  editingTitle.value = true
}

function saveTitle(): void {
  if (props.disabled) return
  emit('update-title', titleDraft.value.trim())
  editingTitle.value = false
}

function handleSubmit(payload: DenvComposerSubmitPayload): void {
  if (props.disabled) return
  const body = payload.body.trim()
  const attachments = payload.attachments ?? []
  if (!body && attachments.length === 0) return
  const mirror = alsoSendToMain.value
  const quote = payload.quotedMessage ?? quotedMessage.value
  draft.value = ''
  quotedMessage.value = null
  if (mirror) alsoSendToMain.value = false
  emit('submit-reply', {
    body,
    mentionedIds: payload.mentionedIds,
    alsoSendToMain: mirror,
    quotedMessage: quote,
    attachments,
  })
  void nextTick(() => streamRef.value?.scrollToBottom(true))
}

function onQuoteMessage(payload: { message: MessageDto; authorName: string; quoted: ChatQuotedMessage }): void {
  quotedMessage.value = payload.quoted
  composerRef.value?.focus()
}

watch(
  () => props.topicId,
  () => {
    quotedMessage.value = null
  },
)

watch(
  [() => props.canMarkRead && streamRef.value?.visibleTailId, () => props.replies],
  ([id, replies]) => {
    const last = replies.at(-1)
    if (id && last?.id === id && !id.startsWith('local_')) emit('reply-seen', last)
  },
  { flush: 'post' },
)
</script>

<template>
  <section
    class="denv-topic-panel"
    :class="`mode-${mode}`"
    :data-mode="mode"
    :data-topic-id="topicId"
    data-testid="inspector-thread"
  >
    <header class="topic-panel-header">
      <div class="topic-header-left">
        <button
          v-if="mode === 'focus'"
          type="button"
          class="topic-back-btn"
          data-testid="topic-back-main-btn"
          @click="emit('close')"
        >
          <ArrowLeft :size="14" aria-hidden="true" />
          <span>{{ isZh ? '返回会话' : 'Back to chat' }}</span>
        </button>

        <form v-if="editingTitle" class="topic-title-editor" @submit.prevent="saveTitle">
          <UiInput
            v-model="titleDraft"
            :disabled="disabled"
            class="topic-title-input"
            :placeholder="isZh ? '输入话题标题…' : 'Topic title...'"
            data-testid="topic-title-input"
            @keydown.esc.prevent="editingTitle = false"
          />
          <button
            type="submit"
            class="topic-icon-btn"
            :title="isZh ? '保存' : 'Save'"
            data-testid="topic-save-title-btn"
            :disabled="disabled"
          >
            <Check :size="13" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="topic-icon-btn"
            :title="isZh ? '取消' : 'Cancel'"
            @click="editingTitle = false"
          >
            <X :size="13" aria-hidden="true" />
          </button>
        </form>

        <div v-else class="topic-title-group">
          <Hash :size="14" class="topic-header-icon" aria-hidden="true" />
          <h3 class="topic-header-title" :title="resolvedTitle" data-testid="topic-panel-title">
            {{ resolvedTitle }}
          </h3>
          <span class="topic-header-count" data-testid="topic-panel-reply-count">{{ replyCountLabel }}</span>
          <button
            v-if="!disabled"
            type="button"
            class="topic-icon-btn is-subtle"
            :title="isZh ? '编辑话题标题' : 'Edit topic title'"
            data-testid="topic-edit-title-btn"
            @click="startEditTitle"
          >
            <Pencil :size="12" aria-hidden="true" />
          </button>
        </div>
      </div>

      <div class="topic-header-actions">
        <button
          v-if="mode === 'focus'"
          type="button"
          class="topic-pill-btn"
          data-testid="topic-layout-toggle"
          @click="emit('toggle-layout')"
        >
          <MessageSquare v-if="layout === 'bubble'" :size="13" aria-hidden="true" />
          <PanelLeft v-else :size="13" aria-hidden="true" />
          <span>{{ layout === 'bubble' ? (isZh ? '气泡' : 'Bubble') : (isZh ? '紧凑' : 'Compact') }}</span>
        </button>

        <button
          v-if="mode === 'drawer'"
          type="button"
          class="topic-icon-btn"
          :title="isZh ? '切换为层级推进' : 'Switch to focus layer'"
          :aria-label="isZh ? '切换为层级推进' : 'Switch to focus layer'"
          data-testid="topic-expand-focus-btn"
          @click="emit('expand-focus')"
        >
          <Maximize2 :size="14" aria-hidden="true" />
        </button>

        <button
          v-else
          type="button"
          class="topic-icon-btn"
          :title="isZh ? '切换为侧边分栏' : 'Switch to split drawer'"
          :aria-label="isZh ? '切换为侧边分栏' : 'Switch to split drawer'"
          data-testid="topic-dock-right-btn"
          @click="emit('dock-right')"
        >
          <PanelRight :size="14" aria-hidden="true" />
        </button>

        <button
          type="button"
          class="topic-icon-btn"
          :title="isZh ? '关闭话题' : 'Close topic'"
          :aria-label="isZh ? '关闭话题' : 'Close topic'"
          data-testid="thread-close"
          @click="emit('close')"
        >
          <X :size="14" aria-hidden="true" />
        </button>
      </div>
    </header>

    <p v-if="error" class="topic-error" data-testid="thread-error">
      {{ error }}
    </p>

    <DenvMessageStream
      ref="streamRef"
      :messages="replies"
      :layout="layout"
      :self-sender-id="selfSenderId"
      :resolve-author="resolveAuthor"
      :reactions-by-msg-id="reactionsByMsgId"
      :editing-message-id="editingMessageId"
      :can-edit="!disabled"
      :can-delete="!disabled"
      :can-pin="!disabled"
      :can-react="!disabled"
      :can-retry="!disabled"
      :search-query="searchQuery"
      :highlight-message-id="highlightMessageId"
      :resolve-attachment-url="resolveAttachmentUrl"
      :download-attachment="downloadAttachment"
      :active-call-room-id="activeCallRoomId"
      :empty-text="isZh ? '还没有回复，在下方发起讨论吧。' : 'No replies yet. Reply below to start the topic.'"
      :locale="locale"
      list-id=""
      list-test-id="thread-replies"
      row-test-id="thread-reply-item"
      in-topic-panel
      @quote="onQuoteMessage"
      @react="emit('react', $event)"
      @edit-start="emit('edit-start', $event)"
      @edit-save="emit('edit-save', $event)"
      @edit-cancel="emit('edit-cancel', $event)"
      @delete="emit('delete', $event)"
      @open-media="emit('open-media', $event)"
      @download-attachment="emit('download-attachment', $event)"
      @join-call="emit('join-call', $event)"
      @open-meeting-note="emit('open-meeting-note', $event)"
    >
      <template #before-messages>
        <div v-if="rootMessage && rootAuthor" class="topic-root-anchor" data-testid="topic-root-anchor">
          <div class="topic-root-body-probe" data-testid="thread-root-body">
            <DenvMessageItem
              :message="rootMessage"
              :layout="layout"
              :self-sender-id="selfSenderId"
              :author="rootAuthor"
              :reactions="reactionsByMsgId[rootMessage.id] ?? []"
              :can-edit="!disabled"
              :can-delete="!disabled"
              :can-react="!disabled"
              :resolve-attachment-url="resolveAttachmentUrl"
              :download-attachment="downloadAttachment"
              :active-call-room-id="activeCallRoomId"
              :search-query="searchQuery"
              :locale="locale"
              row-test-id="topic-root-item"
              in-topic-panel
              is-topic-root-anchor
              @quote="onQuoteMessage"
              @react="emit('react', $event)"
              @open-media="emit('open-media', $event)"
              @download-attachment="emit('download-attachment', $event)"
              @join-call="emit('join-call', $event)"
              @open-meeting-note="emit('open-meeting-note', $event)"
            >
              <template #dispatches="{ message }">
                <slot name="dispatches" :message="message" />
              </template>
            </DenvMessageItem>
          </div>

          <section v-if="linkedWorkItems.length > 0" class="topic-linked-work" data-testid="thread-work-items">
            <h4 class="topic-linked-heading">
              <ListTodo :size="12" aria-hidden="true" />
              {{ isZh ? '关联工作项' : 'Linked work items' }} ({{ linkedWorkItems.length }})
            </h4>
            <ul class="topic-linked-list">
              <li v-for="item in linkedWorkItems" :key="item.id">
                <button
                  type="button"
                  class="topic-linked-item"
                  @click="emit('open-work-item', item)"
                >
                  <span class="topic-linked-status">{{ item.status }}</span>
                  <span class="topic-linked-title">{{ item.title }}</span>
                </button>
              </li>
            </ul>
          </section>

          <div class="topic-divider">
            <span>{{ replyCountLabel }}</span>
          </div>
        </div>
      </template>

      <template #dispatches="{ message }">
        <slot name="dispatches" :message="message" />
      </template>
      <template v-if="$slots.card" #card="{ message }">
        <slot name="card" :message="message" />
      </template>
    </DenvMessageStream>

    <p v-if="hasMore" class="topic-has-more" data-testid="thread-has-more">
      {{ isZh ? '还有更多回复' : 'More replies available' }}
    </p>

    <div class="topic-composer-wrap">
      <DenvComposer
        ref="composerRef"
        v-model="draft"
        :placeholder="isZh ? '在话题中回复…' : 'Reply in topic...'"
        :disabled="disabled"
        :busy="sending"
        :send-on-enter="sendOnEnter"
        :locale="locale"
        :mention-candidates="mentionCandidates"
        :mention-label="isZh ? '提及' : 'Mention'"
        :quoted-message="quotedMessage"
        :slash-commands="slashCommands"
        :draft-key="resolvedDraftKey"
        :submit-label="isZh ? '发送回复' : 'Send reply'"
        :max-rows-height="140"
        input-test-id="thread-reply-input"
        send-test-id="thread-reply-send"
        @clear-quote="quotedMessage = null"
        @submit="handleSubmit"
        @slash-command="emit('slash-command', $event)"
        @edit-last-own="emit('edit-last-own')"
      >
        <template #toolbar-left>
          <label
            class="topic-mirror-toggle"
            :class="{ 'is-checked': alsoSendToMain }"
            data-testid="topic-also-send-main-label"
          >
            <UiCheckbox
              :model-value="alsoSendToMain"
              data-testid="topic-also-send-main"
              @update:model-value="alsoSendToMain = Boolean($event)"
            />
            <Send :size="11" aria-hidden="true" />
            <span>{{ isZh ? '同时发送到主对话' : 'Also send to main' }}</span>
          </label>
        </template>
      </DenvComposer>
    </div>
  </section>
</template>

<style scoped>
.denv-topic-panel {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  min-width: 0;
  height: 100%;
  overflow: hidden;
}

/* Continuous conversation flows stay on the transparent immersive canvas —
   never wrapped in a prominent outer card box. */
.denv-topic-panel.mode-focus {
  border-radius: 0;
  border: none;
  background: transparent;
  box-shadow: none;
}

.topic-panel-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 0 10px;
  border-bottom: 1px solid color-mix(in srgb, var(--border-card, var(--border-muted)) 70%, transparent);
  flex-shrink: 0;
  min-width: 0;
}

.denv-topic-panel.mode-focus .topic-panel-header {
  padding: 6px 14px 8px;
}

.topic-header-left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1;
}

.topic-back-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 9px;
  border-radius: var(--radius-control, 6px);
  border: 1px solid var(--border-card, var(--border-muted));
  background: var(--surface-raised);
  color: var(--text-primary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  flex-shrink: 0;
  white-space: nowrap;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.topic-back-btn svg {
  flex-shrink: 0;
}

.topic-back-btn:hover {
  background: var(--surface-hover);
  border-color: color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
}

.topic-title-group {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}

.topic-header-icon {
  color: var(--accent-primary);
  flex-shrink: 0;
}

.topic-header-title {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.topic-header-count {
  flex-shrink: 0;
  padding: 1px 7px;
  border-radius: 999px;
  background: var(--surface-raised);
  border: 1px solid var(--border-card, var(--border-muted));
  font-size: 11px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.topic-title-editor {
  display: flex;
  align-items: center;
  gap: 4px;
  flex: 1;
  min-width: 0;
}

.topic-title-input {
  flex: 1;
  min-width: 0;
  height: 26px;
  font-size: 12px;
}

.topic-header-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.topic-icon-btn,
.topic-pill-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 28px;
  border: 1px solid transparent;
  border-radius: var(--radius-control, 6px);
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
  flex-shrink: 0;
  white-space: nowrap;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.topic-icon-btn svg,
.topic-pill-btn svg {
  flex-shrink: 0;
}

.topic-icon-btn {
  width: 28px;
}

.topic-icon-btn.is-subtle {
  width: 22px;
  height: 22px;
  opacity: 0.7;
}

.topic-pill-btn {
  padding: 0 9px;
  border-color: var(--border-card, var(--border-muted));
  background: var(--surface-raised);
}

.topic-icon-btn:hover,
.topic-pill-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
  opacity: 1;
}

.topic-error {
  margin: 8px 0 0;
  padding: 6px 10px;
  border-radius: 8px;
  font-size: 12px;
  color: var(--text-error);
  background: color-mix(in srgb, var(--accent-danger) 10%, transparent);
}

.topic-root-anchor {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-bottom: 4px;
}

.topic-linked-work {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 6px 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.topic-linked-heading {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  margin: 0;
  font-size: 11px;
  font-weight: 600;
  color: var(--text-muted);
  white-space: nowrap;
}

.topic-linked-heading svg {
  flex-shrink: 0;
}

.topic-linked-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.topic-linked-item {
  display: flex;
  align-items: baseline;
  gap: 6px;
  width: 100%;
  padding: 2px 4px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  font: inherit;
  font-size: 12px;
  text-align: left;
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) ease;
}

.topic-linked-item:hover {
  background: var(--surface-hover);
}

.topic-linked-status {
  padding: 0 5px;
  border-radius: 4px;
  background: var(--surface-hover);
  color: var(--text-muted);
  font-size: 10px;
  text-transform: uppercase;
}

.topic-linked-title {
  color: var(--text-primary);
}

.topic-divider {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 11px;
  font-weight: 500;
  color: var(--text-muted);
  margin: 2px 0;
}

.topic-divider::before,
.topic-divider::after {
  content: '';
  flex: 1;
  height: 1px;
  background: var(--border-card, var(--border-muted));
}

.topic-has-more {
  margin: 0;
  padding: 4px 10px;
  font-size: 11px;
  color: var(--text-muted);
  text-align: center;
}

.topic-composer-wrap {
  flex: none;
  padding-top: 8px;
}

.denv-topic-panel.mode-focus .topic-composer-wrap {
  padding: 6px 12px 12px;
}

.topic-mirror-toggle {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  color: var(--text-secondary);
  white-space: nowrap;
  cursor: pointer;
  user-select: none;
}

.topic-mirror-toggle svg {
  flex-shrink: 0;
}

.topic-mirror-toggle.is-checked {
  color: var(--accent-primary);
}
</style>
