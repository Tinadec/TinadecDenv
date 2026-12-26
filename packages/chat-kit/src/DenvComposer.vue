<script setup lang="ts">
/**
 * Modern multiline floating Composer aligned with TinadecOffice CompanionComposer / ComposerBar.
 *
 * Pure Props/Events component (zero store dependencies; ready for `@denv/chat-kit`):
 * - Auto-growing multiline `<textarea>` with `Enter` send / `Shift+Enter` newline & IME guard.
 * - Structured Quote Preview Bar (`quotedMessage` prop + `clear-quote` emit).
 * - File / Image Attachments (file picker, clipboard paste, drag-and-drop overlay, preview strip).
 * - Emoji Picker Popover (`DenvEmojiPicker`) inserting at caret position.
 * - Slash Command Menu (`DenvSlashMenu`) triggered by leading `/` or toolbar `/` button.
 * - Inline `@mention` autocomplete + toolbar `@` button via `DenvMentionMenu`.
 * - Per-conversation auto-draft persistence via `draftKey` (localStorage with safe fallback).
 * - `ArrowUp` when input is empty emits `edit-last-own`.
 * - Composable slots (`#above`, `#header`, `#toolbar-left`, `#toolbar-right`) with smooth `<Transition>`.
 */
import { computed, nextTick, onMounted, onUnmounted, ref, useId, useSlots, watch } from 'vue'
import {
  ArrowUp,
  AtSign,
  FileText,
  Mic,
  Paperclip,
  Reply,
  Smile,
  Terminal,
  Upload,
  X,
} from '@lucide/vue'
import { UiButton } from '@denv/tinadec-ui/ui'
import DenvEmojiPicker from './DenvEmojiPicker.vue'
import DenvMentionMenu from './DenvMentionMenu.vue'
import DenvSlashMenu from './DenvSlashMenu.vue'
import DenvVoiceRecorder from './DenvVoiceRecorder.vue'
import type { DenvVoiceRecordingResult } from './chatMedia'
import { clearChatDraft, loadChatDraft, saveChatDraft } from './chatDrafts'
import { insertTextAtCaret } from './chatEmoji'
import {
  createComposerAttachmentFromFile,
  formatAttachmentSize,
  stripMarkdownPreview,
  type ChatComposerAttachment,
  type ChatQuotedMessage,
} from './chatLayout'
import {
  completeMention,
  computeDropdownPlacement,
  extractMentionedIds,
  filterMentionCandidates,
  insertMentionAtCaret,
  parseMentionToken,
  type ChatMentionCandidate,
  type DropdownPlacement,
  type DropdownTriggerRect,
  type MentionToken,
} from './chatMentions'
import {
  extractSlashCommandArgs,
  filterSlashCommands,
  getDefaultSlashCommands,
  parseSlashCommandToken,
  type ChatSlashCommand,
  type ChatSlashCommandEvent,
  type SlashCommandToken,
} from './chatSlashCommands'

export interface DenvComposerSubmitPayload {
  body: string
  mentionedIds: string[]
  quotedMessage?: ChatQuotedMessage | null
  attachments?: ChatComposerAttachment[]
}

const props = withDefaults(defineProps<{
  modelValue: string
  placeholder?: string
  disabled?: boolean
  busy?: boolean
  sendOnEnter?: boolean
  locale?: string
  mentionCandidates?: readonly ChatMentionCandidate[]
  mentionLabel?: string
  quotedMessage?: ChatQuotedMessage | null
  attachmentsEnabled?: boolean
  attachmentAccept?: string
  maxAttachments?: number
  emojiEnabled?: boolean
  slashCommandsEnabled?: boolean
  slashCommands?: readonly ChatSlashCommand[]
  voiceEnabled?: boolean
  voiceMaxDurationMs?: number
  draftKey?: string | null
  maxRowsHeight?: number
  autofocus?: boolean
  submitLabel?: string
  inputTestId?: string
  sendTestId?: string
}>(), {
  placeholder: '发送消息…',
  disabled: false,
  busy: false,
  sendOnEnter: true,
  locale: 'zh-CN',
  mentionCandidates: () => [],
  mentionLabel: '提及',
  quotedMessage: null,
  attachmentsEnabled: true,
  attachmentAccept: 'image/*,*/*',
  maxAttachments: 8,
  emojiEnabled: true,
  slashCommandsEnabled: true,
  slashCommands: undefined,
  voiceEnabled: false,
  voiceMaxDurationMs: 120_000,
  draftKey: null,
  maxRowsHeight: 200,
  autofocus: false,
  submitLabel: '发送',
  inputTestId: 'composer-input',
  sendTestId: 'composer-send',
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  submit: [payload: DenvComposerSubmitPayload]
  'mention-select': [candidate: ChatMentionCandidate]
  'clear-quote': []
  attach: [attachments: ChatComposerAttachment[]]
  'slash-command': [event: ChatSlashCommandEvent]
  'edit-last-own': []
  'voice-send': [payload: DenvVoiceRecordingResult]
}>()

const slots = useSlots()

const textareaRef = ref<HTMLTextAreaElement | null>(null)
const composerBoxRef = ref<HTMLElement | null>(null)
const mentionTriggerRef = ref<HTMLButtonElement | null>(null)
const emojiTriggerRef = ref<HTMLButtonElement | null>(null)
const slashTriggerRef = ref<HTMLButtonElement | null>(null)
const fileInputRef = ref<HTMLInputElement | null>(null)

const mentionMenuId = `denv-mentions-${useId()}`
const slashMenuId = `denv-slash-${useId()}`

const isComposing = ref(false)
const caretPos = ref(0)

// Mention state
const mentionToken = ref<MentionToken | null>(null)
const manualMentionOpen = ref(false)
const mentionsDismissed = ref(false)
const mentionIndex = ref(0)
const mentionPlacement = ref<DropdownPlacement>({ position: 'fixed', left: '0px' })

// Slash command state
const slashToken = ref<SlashCommandToken | null>(null)
const manualSlashOpen = ref(false)
const slashDismissed = ref(false)
const slashIndex = ref(0)
const slashPlacement = ref<DropdownPlacement>({ position: 'fixed', left: '0px' })

// Emoji popover state
const emojiOpen = ref(false)
const emojiPlacement = ref<DropdownPlacement>({ position: 'fixed', left: '0px' })

// Attachments & drag-drop state
const stagedAttachments = ref<ChatComposerAttachment[]>([])
const dragDepth = ref(0)
const voiceRecordingOpen = ref(false)

// Track whether a draftKey restore just happened to avoid echo-saving empty string
let suppressDraftSave = false

const isZh = computed(() => props.locale.startsWith('zh'))
const hasMentionCandidates = computed(() => props.mentionCandidates.length > 0)
const isDraggingFiles = computed(() => props.attachmentsEnabled && !props.disabled && dragDepth.value > 0)

const resolvedSlashCommands = computed<readonly ChatSlashCommand[]>(() =>
  props.slashCommands && props.slashCommands.length > 0
    ? props.slashCommands
    : getDefaultSlashCommands(props.locale),
)

const filteredMentions = computed(() => {
  if (!hasMentionCandidates.value) return []
  if (mentionToken.value) {
    return filterMentionCandidates(props.mentionCandidates, mentionToken.value.query)
  }
  if (manualMentionOpen.value) {
    return filterMentionCandidates(props.mentionCandidates, '')
  }
  return []
})

const mentionMenuOpen = computed(() =>
  !props.disabled
  && filteredMentions.value.length > 0
  && (mentionToken.value !== null || manualMentionOpen.value),
)

const filteredSlashCommands = computed(() => {
  if (!props.slashCommandsEnabled || !resolvedSlashCommands.value.length) return []
  if (slashToken.value) {
    return filterSlashCommands(resolvedSlashCommands.value, slashToken.value.query)
  }
  if (manualSlashOpen.value) {
    return filterSlashCommands(resolvedSlashCommands.value, '')
  }
  return []
})

const slashMenuOpen = computed(() =>
  !props.disabled
  && props.slashCommandsEnabled
  && filteredSlashCommands.value.length > 0
  && (slashToken.value !== null || manualSlashOpen.value),
)

const quoteExcerpt = computed(() =>
  props.quotedMessage ? stripMarkdownPreview(props.quotedMessage.excerpt) : '',
)

const canSend = computed(() =>
  !props.disabled
  && !props.busy
  && (Boolean(props.modelValue.trim()) || stagedAttachments.value.length > 0),
)

const showToolbar = computed(() =>
  hasMentionCandidates.value
  || props.attachmentsEnabled
  || props.emojiEnabled
  || props.slashCommandsEnabled
  || props.voiceEnabled
  || Boolean(slots['toolbar-left'])
  || Boolean(slots['toolbar-right']),
)

function autoResize(): void {
  const el = textareaRef.value
  if (!el) return
  el.style.height = 'auto'
  el.style.height = `${Math.min(el.scrollHeight, props.maxRowsHeight)}px`
}

function resetHeight(): void {
  const el = textareaRef.value
  if (!el) return
  el.style.height = 'auto'
}

function resolveComposerPopoverRect(anchor: HTMLElement | null): DropdownTriggerRect | null {
  const box = composerBoxRef.value
  if (!box && !anchor) return null
  if (!box) return anchor!.getBoundingClientRect()
  const boxRect = box.getBoundingClientRect()
  const anchorRect = anchor && anchor !== box ? anchor.getBoundingClientRect() : null
  return {
    top: boxRect.top,
    bottom: boxRect.bottom,
    left: anchorRect ? anchorRect.left : boxRect.left,
    width: anchorRect ? anchorRect.width : boxRect.width,
  }
}

function updateMentionPlacement(anchor: HTMLElement | null): void {
  const rect = resolveComposerPopoverRect(anchor)
  if (!rect) return
  mentionPlacement.value = computeDropdownPlacement(rect, window.innerWidth, window.innerHeight, {
    minWidth: 220,
    estimatedHeight: Math.min(240, Math.max(84, filteredMentions.value.length * 42 + 12)),
  })
}

function updateSlashPlacement(anchor: HTMLElement | null): void {
  const rect = resolveComposerPopoverRect(anchor)
  if (!rect) return
  slashPlacement.value = computeDropdownPlacement(rect, window.innerWidth, window.innerHeight, {
    minWidth: 256,
    estimatedHeight: Math.min(260, Math.max(96, filteredSlashCommands.value.length * 48 + 12)),
  })
}

function updateEmojiPlacement(anchor: HTMLElement | null): void {
  const rect = resolveComposerPopoverRect(anchor)
  if (!rect) return
  emojiPlacement.value = computeDropdownPlacement(rect, window.innerWidth, window.innerHeight, {
    minWidth: 244,
    estimatedHeight: 170,
  })
}

function refreshMentionToken(text = props.modelValue, caret = caretPos.value): void {
  if (!hasMentionCandidates.value || props.disabled) {
    mentionToken.value = null
    manualMentionOpen.value = false
    mentionsDismissed.value = false
    return
  }
  const token = parseMentionToken(text, caret)
  if (!token) {
    mentionToken.value = null
    mentionsDismissed.value = false
    return
  }
  if (mentionsDismissed.value) {
    mentionToken.value = null
    return
  }
  mentionToken.value = token
  manualMentionOpen.value = false
  mentionIndex.value = 0
}

function refreshSlashToken(text = props.modelValue, caret = caretPos.value): void {
  if (!props.slashCommandsEnabled || props.disabled) {
    slashToken.value = null
    manualSlashOpen.value = false
    slashDismissed.value = false
    return
  }
  const token = parseSlashCommandToken(text, caret)
  if (!token) {
    slashToken.value = null
    slashDismissed.value = false
    return
  }
  if (slashDismissed.value) {
    slashToken.value = null
    return
  }
  slashToken.value = token
  manualSlashOpen.value = false
  slashIndex.value = 0
}

watch(
  () => [mentionMenuOpen.value, filteredMentions.value.length] as const,
  async ([open]) => {
    if (!open) return
    if (mentionIndex.value >= filteredMentions.value.length) mentionIndex.value = 0
    await nextTick()
    const anchor = manualMentionOpen.value
      ? (mentionTriggerRef.value ?? composerBoxRef.value)
      : (textareaRef.value ?? composerBoxRef.value)
    updateMentionPlacement(anchor)
  },
)

watch(
  () => [slashMenuOpen.value, filteredSlashCommands.value.length] as const,
  async ([open]) => {
    if (!open) return
    if (slashIndex.value >= filteredSlashCommands.value.length) slashIndex.value = 0
    await nextTick()
    const anchor = manualSlashOpen.value
      ? (slashTriggerRef.value ?? composerBoxRef.value)
      : (textareaRef.value ?? composerBoxRef.value)
    updateSlashPlacement(anchor)
  },
)

watch(
  () => props.draftKey,
  (nextKey, prevKey) => {
    if (prevKey && prevKey !== nextKey) {
      // Edits are persisted by the model watcher. A key change can follow a
      // confirmed deletion; writing the previous value here would revive it.
      clearStagedAttachments(true)
      voiceRecordingOpen.value = false
      dragDepth.value = 0
      closeAllPopovers()
    }
    if (!nextKey) return
    const restored = loadChatDraft(nextKey)
    if (prevKey !== undefined || (!props.modelValue && restored)) {
      if (restored !== props.modelValue) {
        suppressDraftSave = true
        emit('update:modelValue', restored)
        void nextTick(() => {
          suppressDraftSave = false
          if (restored) autoResize()
          else resetHeight()
        })
      }
    }
  },
  { immediate: true },
)

watch(
  () => props.modelValue,
  (next) => {
    if (props.draftKey && !suppressDraftSave) {
      saveChatDraft(props.draftKey, next)
    }
    if (!next) {
      caretPos.value = 0
      mentionToken.value = null
      manualMentionOpen.value = false
      mentionsDismissed.value = false
      slashToken.value = null
      manualSlashOpen.value = false
      slashDismissed.value = false
      void nextTick(resetHeight)
      return
    }
    void nextTick(autoResize)
  },
)

watch(
  () => props.mentionCandidates,
  () => {
    refreshMentionToken(props.modelValue, caretPos.value || props.modelValue.length)
  },
)

function closeMentionMenu(): void {
  manualMentionOpen.value = false
  if (mentionToken.value) {
    mentionsDismissed.value = true
    mentionToken.value = null
  }
}

function closeSlashMenu(): void {
  manualSlashOpen.value = false
  if (slashToken.value) {
    slashDismissed.value = true
    slashToken.value = null
  }
}

function closeEmojiPicker(): void {
  emojiOpen.value = false
}

function closeAllPopovers(): void {
  closeMentionMenu()
  closeSlashMenu()
  closeEmojiPicker()
}

function openMentionMenu(): void {
  if (!hasMentionCandidates.value || props.disabled) return
  if (mentionMenuOpen.value && manualMentionOpen.value) {
    manualMentionOpen.value = false
    return
  }
  closeSlashMenu()
  closeEmojiPicker()
  mentionsDismissed.value = false
  mentionToken.value = null
  manualMentionOpen.value = true
  mentionIndex.value = 0
  void nextTick(() => {
    updateMentionPlacement(mentionTriggerRef.value ?? composerBoxRef.value)
  })
}

function toggleSlashMenu(): void {
  if (!props.slashCommandsEnabled || props.disabled) return
  if (slashMenuOpen.value && manualSlashOpen.value) {
    manualSlashOpen.value = false
    return
  }
  closeMentionMenu()
  closeEmojiPicker()
  slashDismissed.value = false
  slashToken.value = null
  manualSlashOpen.value = true
  slashIndex.value = 0
  void nextTick(() => {
    updateSlashPlacement(slashTriggerRef.value ?? composerBoxRef.value)
  })
}

function toggleEmojiPicker(): void {
  if (!props.emojiEnabled || props.disabled) return
  if (emojiOpen.value) {
    emojiOpen.value = false
    return
  }
  closeMentionMenu()
  closeSlashMenu()
  emojiOpen.value = true
  void nextTick(() => {
    updateEmojiPlacement(emojiTriggerRef.value ?? composerBoxRef.value)
  })
}

function toggleVoiceRecorder(): void {
  if (!props.voiceEnabled || props.disabled) return
  closeAllPopovers()
  voiceRecordingOpen.value = !voiceRecordingOpen.value
}

function onVoiceSend(payload: DenvVoiceRecordingResult): void {
  voiceRecordingOpen.value = false
  emit('voice-send', payload)
}

function onVoiceCancel(): void {
  voiceRecordingOpen.value = false
}

function acceptMention(candidate: ChatMentionCandidate): void {
  const el = textareaRef.value
  const currentCaret = el?.selectionStart ?? caretPos.value ?? props.modelValue.length
  const completed = mentionToken.value
    ? completeMention(props.modelValue, currentCaret, mentionToken.value, candidate)
    : insertMentionAtCaret(props.modelValue, currentCaret, candidate)

  mentionToken.value = null
  manualMentionOpen.value = false
  mentionsDismissed.value = false
  caretPos.value = completed.caret
  emit('update:modelValue', completed.text)
  emit('mention-select', candidate)

  void nextTick(() => {
    const input = textareaRef.value
    if (!input) return
    input.focus()
    input.setSelectionRange(completed.caret, completed.caret)
    autoResize()
  })
}

function acceptSlashCommand(command: ChatSlashCommand): void {
  const rawText = props.modelValue
  const args = slashToken.value
    ? extractSlashCommandArgs(rawText, command.name)
    : rawText.trim()

  slashToken.value = null
  manualSlashOpen.value = false
  slashDismissed.value = false

  if (command.id === 'clear' || command.name === 'clear') {
    clearStagedAttachments(true)
    clearChatDraft(props.draftKey)
    emit('update:modelValue', '')
    emit('slash-command', { command, args: '', rawText })
    void nextTick(() => {
      resetHeight()
      textareaRef.value?.focus()
    })
    return
  }

  if (command.id === 'agent' || command.name === 'agent') {
    emit('update:modelValue', args)
    emit('slash-command', { command, args, rawText })
    void nextTick(() => {
      textareaRef.value?.focus()
      if (hasMentionCandidates.value) openMentionMenu()
    })
    return
  }

  // Strip the `/command` prefix and let parent handle (e.g. `/topic`, `/work`, custom).
  emit('update:modelValue', args)
  emit('slash-command', { command, args, rawText })
  void nextTick(() => {
    const input = textareaRef.value
    if (!input) return
    input.focus()
    input.setSelectionRange(args.length, args.length)
    autoResize()
  })
}

function onSelectEmoji(emoji: string): void {
  insertText(emoji)
  emojiOpen.value = false
}

function openFilePicker(): void {
  if (!props.attachmentsEnabled || props.disabled) return
  fileInputRef.value?.click()
}

function addFiles(files: readonly File[]): void {
  if (!props.attachmentsEnabled || props.disabled || !files.length) return
  const room = Math.max(0, props.maxAttachments - stagedAttachments.value.length)
  if (room <= 0) return
  const added = files.slice(0, room).map((file) => createComposerAttachmentFromFile(file))
  if (!added.length) return
  stagedAttachments.value = [...stagedAttachments.value, ...added]
  emit('attach', added)
}

function onFileInputChange(event: Event): void {
  const input = event.target as HTMLInputElement | null
  if (!input?.files?.length) return
  addFiles(Array.from(input.files))
  input.value = ''
}

function removeAttachment(id: string): void {
  const target = stagedAttachments.value.find((item) => item.id === id)
  if (target?.previewUrl?.startsWith('blob:') && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    try {
      URL.revokeObjectURL(target.previewUrl)
    } catch {
      // Ignore revoke failure.
    }
  }
  stagedAttachments.value = stagedAttachments.value.filter((item) => item.id !== id)
}

function clearStagedAttachments(revokeBlobs = false): void {
  if (revokeBlobs && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    for (const att of stagedAttachments.value) {
      if (att.previewUrl?.startsWith('blob:')) {
        try {
          URL.revokeObjectURL(att.previewUrl)
        } catch {
          // Ignore revoke failure.
        }
      }
    }
  }
  stagedAttachments.value = []
}

function onPaste(event: ClipboardEvent): void {
  if (!props.attachmentsEnabled || props.disabled) return
  const items = event.clipboardData?.items
  if (!items?.length) return
  const pastedFiles: File[] = []
  for (const item of Array.from(items)) {
    if (item.kind === 'file') {
      const file = item.getAsFile()
      if (file) pastedFiles.push(file)
    }
  }
  if (pastedFiles.length > 0) {
    event.preventDefault()
    addFiles(pastedFiles)
  }
}

function hasFilePayload(event: DragEvent): boolean {
  const types = event.dataTransfer?.types
  if (!types) return false
  return Array.from(types).includes('Files')
}

function onDragEnter(event: DragEvent): void {
  if (!props.attachmentsEnabled || props.disabled || !hasFilePayload(event)) return
  event.preventDefault()
  dragDepth.value += 1
}

function onDragOver(event: DragEvent): void {
  if (!props.attachmentsEnabled || props.disabled || !hasFilePayload(event)) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy'
}

function onDragLeave(event: DragEvent): void {
  if (!props.attachmentsEnabled || props.disabled) return
  event.preventDefault()
  dragDepth.value = Math.max(0, dragDepth.value - 1)
}

function onDrop(event: DragEvent): void {
  if (!props.attachmentsEnabled || props.disabled) return
  event.preventDefault()
  dragDepth.value = 0
  const files = event.dataTransfer?.files
  if (files?.length) {
    addFiles(Array.from(files))
  }
}

function onInput(event: Event): void {
  const el = event.target as HTMLTextAreaElement
  caretPos.value = el.selectionStart ?? el.value.length
  mentionsDismissed.value = false
  slashDismissed.value = false
  emit('update:modelValue', el.value)
  refreshMentionToken(el.value, caretPos.value)
  refreshSlashToken(el.value, caretPos.value)
  autoResize()
}

function onCaretMove(event: Event): void {
  const el = event.target as HTMLTextAreaElement
  caretPos.value = el.selectionStart ?? caretPos.value
  refreshMentionToken(el.value, caretPos.value)
  refreshSlashToken(el.value, caretPos.value)
}

function onCompositionStart(): void {
  isComposing.value = true
}

function onCompositionEnd(event: CompositionEvent): void {
  isComposing.value = false
  const el = event.target as HTMLTextAreaElement | null
  if (!el) return
  caretPos.value = el.selectionStart ?? el.value.length
  refreshMentionToken(el.value, caretPos.value)
  refreshSlashToken(el.value, caretPos.value)
}

function submit(): void {
  if (!canSend.value) return
  const body = props.modelValue.trim()
  const attachments = [...stagedAttachments.value]
  if (!body && attachments.length === 0) return

  // Handle direct `/command [args]` submission when matching a registered slash command.
  if (props.slashCommandsEnabled && attachments.length === 0 && body.startsWith('/')) {
    const match = /^\/([^\s]+)(?:\s+([\s\S]*))?$/.exec(body)
    if (match) {
      const cmdName = match[1]!.toLowerCase()
      const matchedCmd = resolvedSlashCommands.value.find(
        (cmd) => cmd.name.toLowerCase() === cmdName || cmd.id.toLowerCase() === cmdName,
      )
      if (matchedCmd) {
        const args = (match[2] ?? '').trim()
        closeAllPopovers()
        clearChatDraft(props.draftKey)
        if (matchedCmd.id === 'clear' || matchedCmd.name === 'clear') {
          clearStagedAttachments(true)
          emit('update:modelValue', '')
          emit('slash-command', { command: matchedCmd, args: '', rawText: body })
          resetHeight()
          return
        }
        emit('update:modelValue', '')
        emit('slash-command', { command: matchedCmd, args, rawText: body })
        resetHeight()
        if ((matchedCmd.id === 'agent' || matchedCmd.name === 'agent') && hasMentionCandidates.value) {
          void nextTick(() => openMentionMenu())
        }
        return
      }
    }
  }

  closeAllPopovers()
  const mentionedIds = extractMentionedIds(body, props.mentionCandidates)
  const quotedMessage = props.quotedMessage ?? null
  clearStagedAttachments(false)
  clearChatDraft(props.draftKey)
  resetHeight()
  emit('submit', {
    body,
    mentionedIds,
    quotedMessage,
    attachments,
  })
}

function onKeydown(event: KeyboardEvent): void {
  if (isComposing.value || event.isComposing || event.keyCode === 229) return

  if (slashMenuOpen.value) {
    const list = filteredSlashCommands.value
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      const delta = event.key === 'ArrowDown' ? 1 : -1
      slashIndex.value = (slashIndex.value + delta + list.length) % list.length
      return
    }
    if (event.key === 'Escape') {
      event.preventDefault()
      closeSlashMenu()
      return
    }
    if (event.key === 'Tab' || (event.key === 'Enter' && !event.shiftKey)) {
      event.preventDefault()
      const chosen = list[slashIndex.value] ?? list[0]
      if (chosen) acceptSlashCommand(chosen)
      return
    }
  }

  if (mentionMenuOpen.value) {
    const list = filteredMentions.value
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      const delta = event.key === 'ArrowDown' ? 1 : -1
      mentionIndex.value = (mentionIndex.value + delta + list.length) % list.length
      return
    }
    if (event.key === 'Escape') {
      event.preventDefault()
      closeMentionMenu()
      return
    }
    if (event.key === 'Tab' || (event.key === 'Enter' && !event.shiftKey)) {
      event.preventDefault()
      const chosen = list[mentionIndex.value] ?? list[0]
      if (chosen) acceptMention(chosen)
      return
    }
  }

  if (event.key === 'Escape' && emojiOpen.value) {
    event.preventDefault()
    closeEmojiPicker()
    return
  }

  // Pressing ArrowUp when composer is empty requests inline editing of the user's last sent message.
  if (
    event.key === 'ArrowUp'
    && !event.shiftKey
    && !event.ctrlKey
    && !event.metaKey
    && !event.altKey
    && !props.modelValue.trim()
    && stagedAttachments.value.length === 0
  ) {
    event.preventDefault()
    emit('edit-last-own')
    return
  }

  if (event.key === 'Enter') {
    const shouldSend = props.sendOnEnter
      ? !event.shiftKey && !event.ctrlKey && !event.metaKey
      : (event.ctrlKey || event.metaKey)
    if (shouldSend) {
      event.preventDefault()
      submit()
    }
  }
}

function handleDocumentClick(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (!target) return
  if (
    manualMentionOpen.value
    && !target.closest('.denv-mention-portal')
    && !target.closest('[data-testid="denv-mention-trigger"]')
  ) {
    manualMentionOpen.value = false
  }
  if (
    manualSlashOpen.value
    && !target.closest('.denv-slash-portal')
    && !target.closest('[data-testid="composer-slash-trigger"]')
  ) {
    manualSlashOpen.value = false
  }
  if (
    emojiOpen.value
    && !target.closest('.denv-emoji-portal')
    && !target.closest('[data-testid="composer-emoji-trigger"]')
  ) {
    emojiOpen.value = false
  }
}

function focus(): void {
  textareaRef.value?.focus()
}

function insertText(snippet: string): void {
  const el = textareaRef.value
  const start = el?.selectionStart ?? caretPos.value ?? props.modelValue.length
  const end = el?.selectionEnd ?? start
  const result = insertTextAtCaret(props.modelValue, start, end, snippet)
  caretPos.value = result.caret
  emit('update:modelValue', result.text)
  void nextTick(() => {
    const input = textareaRef.value
    if (!input) return
    input.focus()
    input.setSelectionRange(result.caret, result.caret)
    autoResize()
  })
}

onMounted(() => {
  document.addEventListener('click', handleDocumentClick)
  if (props.modelValue) autoResize()
  if (props.autofocus) focus()
})

onUnmounted(() => {
  document.removeEventListener('click', handleDocumentClick)
  clearStagedAttachments(true)
})

defineExpose({
  focus,
  insertText,
  resetHeight,
  openMentionMenu,
  openFilePicker,
  addFiles,
  clearAttachments: () => clearStagedAttachments(true),
})
</script>

<template>
  <div class="denv-composer" data-testid="denv-composer">
    <Transition name="denv-slide-down">
      <div v-if="$slots.above" class="denv-composer-above">
        <slot name="above" />
      </div>
    </Transition>

    <div
      ref="composerBoxRef"
      class="denv-composer-box"
      :class="{
        'has-toolbar': showToolbar,
        'is-dragging': isDraggingFiles,
      }"
      :data-composer-active="canSend ? 'true' : 'false'"
      @dragenter="onDragEnter"
      @dragover="onDragOver"
      @dragleave="onDragLeave"
      @drop="onDrop"
    >
      <!-- Drag-and-drop overlay -->
      <Transition name="denv-fade">
        <div
          v-if="isDraggingFiles"
          class="denv-drop-overlay"
          data-testid="composer-drop-overlay"
        >
          <Upload :size="18" aria-hidden="true" />
          <span>{{ isZh ? '松开即可添加文件或图片' : 'Drop files or images to attach' }}</span>
        </div>
      </Transition>

      <!-- Custom header slot (e.g., new-topic-composer-bar) with smooth Transition -->
      <Transition name="denv-slide-down">
        <div v-if="$slots.header" class="denv-composer-header">
          <slot name="header" />
        </div>
      </Transition>

      <!-- Structured Quote Preview Bar -->
      <Transition name="denv-slide-down">
        <div
          v-if="quotedMessage"
          class="denv-quote-preview"
          data-testid="composer-quote-bar"
        >
          <span class="denv-quote-rail" aria-hidden="true" />
          <Reply :size="12" class="denv-quote-icon" aria-hidden="true" />
          <div class="denv-quote-copy">
            <strong class="denv-quote-author">
              {{ isZh ? `回复 ${quotedMessage.authorName}` : `Replying to ${quotedMessage.authorName}` }}
            </strong>
            <span class="denv-quote-excerpt">{{ quoteExcerpt }}</span>
          </div>
          <button
            type="button"
            class="denv-quote-close"
            :title="isZh ? '取消引用' : 'Cancel quote'"
            :aria-label="isZh ? '取消引用' : 'Cancel quote'"
            data-testid="composer-quote-dismiss"
            @click.stop="emit('clear-quote')"
          >
            <X :size="13" aria-hidden="true" />
          </button>
        </div>
      </Transition>

      <!-- Staged Attachment Preview Strip -->
      <Transition name="denv-slide-down">
        <div
          v-if="stagedAttachments.length > 0"
          class="denv-attachments-strip"
          data-testid="composer-attachments-strip"
        >
          <TransitionGroup name="denv-chip" tag="div" class="denv-attachments-list">
            <div
              v-for="att in stagedAttachments"
              :key="att.id"
              class="denv-att-chip"
              :class="{ 'is-image': att.isImage && att.previewUrl }"
              :data-testid="`composer-att-${att.id}`"
            >
              <img
                v-if="att.isImage && att.previewUrl"
                :src="att.previewUrl"
                :alt="att.name"
                class="denv-att-thumb"
              />
              <FileText v-else :size="14" class="denv-att-icon" aria-hidden="true" />
              <div class="denv-att-meta">
                <span class="denv-att-name" :title="att.name">{{ att.name }}</span>
                <span class="denv-att-size">{{ formatAttachmentSize(att.size) }}</span>
              </div>
              <button
                type="button"
                class="denv-att-remove"
                :title="isZh ? '移除附件' : 'Remove attachment'"
                :aria-label="isZh ? '移除附件' : 'Remove attachment'"
                data-testid="composer-att-remove"
                @click.stop="removeAttachment(att.id)"
              >
                <X :size="11" aria-hidden="true" />
              </button>
            </div>
          </TransitionGroup>
        </div>
      </Transition>

      <!-- Inline Voice Recorder Bar (when activated from toolbar) -->
      <Transition name="denv-slide-down">
        <div
          v-if="voiceEnabled && voiceRecordingOpen"
          class="denv-voice-bar-wrap"
          data-testid="composer-voice-bar"
        >
          <DenvVoiceRecorder
            :disabled="disabled"
            :max-duration-ms="voiceMaxDurationMs"
            :locale="locale"
            auto-start
            @send="onVoiceSend"
            @cancel="onVoiceCancel"
          />
        </div>
      </Transition>

      <div class="denv-composer-main">
        <textarea
          ref="textareaRef"
          :value="modelValue"
          class="denv-composer-input"
          :disabled="disabled"
          :placeholder="placeholder"
          :aria-controls="slashMenuOpen ? slashMenuId : (mentionMenuOpen ? mentionMenuId : undefined)"
          :aria-expanded="(hasMentionCandidates && mentionMenuOpen) || (slashCommandsEnabled && slashMenuOpen) || undefined"
          rows="1"
          :data-testid="inputTestId"
          @input="onInput"
          @click="onCaretMove"
          @keyup="onCaretMove"
          @paste="onPaste"
          @compositionstart="onCompositionStart"
          @compositionend="onCompositionEnd"
          @keydown="onKeydown"
        />

        <div class="denv-composer-actions">
          <UiButton
            variant="ghost"
            size="icon"
            class="denv-send-btn"
            :data-testid="sendTestId"
            :disabled="!canSend"
            :aria-label="submitLabel"
            :title="submitLabel"
            @click="submit"
          >
            <span v-if="busy" class="denv-send-spinner" role="status" />
            <ArrowUp v-else :size="15" :stroke-width="2.25" aria-hidden="true" />
          </UiButton>
        </div>
      </div>

      <div v-if="showToolbar" class="denv-composer-toolbar">
        <div class="denv-toolbar-left">
          <button
            v-if="hasMentionCandidates"
            ref="mentionTriggerRef"
            type="button"
            class="denv-toolbar-trigger"
            :class="{ 'is-active': mentionMenuOpen }"
            :disabled="disabled"
            aria-haspopup="listbox"
            :aria-expanded="mentionMenuOpen"
            :aria-controls="mentionMenuOpen ? mentionMenuId : undefined"
            data-testid="denv-mention-trigger"
            @click.stop="openMentionMenu"
          >
            <AtSign :size="13" aria-hidden="true" />
            <span class="denv-toolbar-label">{{ mentionLabel }}</span>
          </button>

          <button
            v-if="attachmentsEnabled"
            type="button"
            class="denv-toolbar-trigger is-icon-only"
            :disabled="disabled || stagedAttachments.length >= maxAttachments"
            :title="isZh ? '添加文件或图片' : 'Attach files or images'"
            :aria-label="isZh ? '添加文件或图片' : 'Attach files or images'"
            data-testid="composer-attach-btn"
            @click.stop="openFilePicker"
          >
            <Paperclip :size="13" aria-hidden="true" />
          </button>

          <button
            v-if="emojiEnabled"
            ref="emojiTriggerRef"
            type="button"
            class="denv-toolbar-trigger is-icon-only"
            :class="{ 'is-active': emojiOpen }"
            :disabled="disabled"
            :title="isZh ? '插入表情' : 'Insert emoji'"
            :aria-label="isZh ? '插入表情' : 'Insert emoji'"
            aria-haspopup="dialog"
            :aria-expanded="emojiOpen"
            data-testid="composer-emoji-trigger"
            @click.stop="toggleEmojiPicker"
          >
            <Smile :size="13" aria-hidden="true" />
          </button>

          <button
            v-if="slashCommandsEnabled"
            ref="slashTriggerRef"
            type="button"
            class="denv-toolbar-trigger is-icon-only"
            :class="{ 'is-active': slashMenuOpen }"
            :disabled="disabled"
            :title="isZh ? '快捷命令 (/)' : 'Slash commands (/)'"
            :aria-label="isZh ? '快捷命令 (/)' : 'Slash commands (/)'"
            aria-haspopup="listbox"
            :aria-expanded="slashMenuOpen"
            :aria-controls="slashMenuOpen ? slashMenuId : undefined"
            data-testid="composer-slash-trigger"
            @click.stop="toggleSlashMenu"
          >
            <Terminal :size="13" aria-hidden="true" />
          </button>

          <button
            v-if="voiceEnabled"
            type="button"
            class="denv-toolbar-trigger is-icon-only"
            :class="{ 'is-active': voiceRecordingOpen }"
            :disabled="disabled"
            :title="isZh ? '录制语音消息' : 'Record voice message'"
            :aria-label="isZh ? '录制语音消息' : 'Record voice message'"
            :aria-pressed="voiceRecordingOpen"
            data-testid="composer-voice-trigger"
            @click.stop="toggleVoiceRecorder"
          >
            <Mic :size="13" aria-hidden="true" />
          </button>

          <slot name="toolbar-left" />
        </div>

        <div v-if="$slots['toolbar-right']" class="denv-toolbar-right">
          <slot name="toolbar-right" />
        </div>
      </div>

      <input
        v-if="attachmentsEnabled"
        ref="fileInputRef"
        type="file"
        multiple
        :accept="attachmentAccept"
        class="denv-hidden-file-input"
        tabindex="-1"
        aria-hidden="true"
        data-testid="composer-file-input"
        @change="onFileInputChange"
      />
    </div>

    <DenvMentionMenu
      :open="mentionMenuOpen"
      :candidates="filteredMentions"
      :active-index="mentionIndex"
      :placement="mentionPlacement"
      :menu-id="mentionMenuId"
      :aria-label="mentionLabel"
      @highlight="mentionIndex = $event"
      @select="acceptMention"
    />

    <DenvSlashMenu
      :open="slashMenuOpen"
      :commands="filteredSlashCommands"
      :active-index="slashIndex"
      :placement="slashPlacement"
      :menu-id="slashMenuId"
      :locale="locale"
      @highlight="slashIndex = $event"
      @select="acceptSlashCommand"
    />

    <DenvEmojiPicker
      :open="emojiOpen"
      :placement="emojiPlacement"
      :locale="locale"
      @select="onSelectEmoji"
      @close="closeEmojiPicker"
    />
  </div>
</template>

<style scoped>
.denv-composer {
  width: 100%;
  min-width: 0;
  box-sizing: border-box;
  overflow: visible;
}

.denv-composer-above {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 0 4px 6px;
  min-width: 0;
}

.denv-composer-box {
  position: relative;
  width: 100%;
  min-width: 0;
  box-sizing: border-box;
  border: 1px solid var(--border-card, var(--border-default));
  border-radius: 14px;
  background: var(--surface-section);
  box-shadow: var(--shadow-card-subtle);
  overflow: hidden;
  transition:
    border-color var(--duration-pop, 180ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    box-shadow var(--duration-pop, 180ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-composer-box:focus-within {
  border-color: var(--border-input-focus, var(--accent-primary));
  box-shadow: var(--shadow-focus, 0 0 0 2px color-mix(in srgb, var(--accent-primary) 22%, transparent)), var(--shadow-card-subtle);
}

.denv-composer-box.is-dragging {
  border-color: var(--accent-primary);
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent-primary) 24%, transparent);
}

.denv-drop-overlay {
  position: absolute;
  inset: 0;
  z-index: 8;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 8px;
  background: color-mix(in srgb, var(--surface-section) 92%, transparent);
  backdrop-filter: blur(4px);
  color: var(--text-primary);
  font-size: 13px;
  font-weight: 500;
  white-space: nowrap;
  pointer-events: none;
}

.denv-drop-overlay svg {
  flex-shrink: 0;
}

.denv-composer-header {
  padding: 8px 12px 2px;
  min-width: 0;
}

/* ── Structured Quote Preview Bar ── */
.denv-quote-preview {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding: 7px 12px;
  border-bottom: 1px solid var(--border-muted, var(--border-card));
  background: color-mix(in srgb, var(--surface-raised) 76%, transparent);
  min-width: 0;
}

.denv-quote-rail {
  width: 2.5px;
  align-self: stretch;
  border-radius: 999px;
  background: var(--accent-primary);
  flex-shrink: 0;
}

.denv-quote-icon {
  color: var(--text-muted);
  flex-shrink: 0;
}

.denv-quote-copy {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: baseline;
  gap: 6px;
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
}

.denv-quote-author {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
  flex-shrink: 0;
}

.denv-quote-excerpt {
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}

.denv-quote-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-quote-close svg {
  flex-shrink: 0;
}

.denv-quote-close:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

/* ── Staged Attachments Strip ── */
.denv-attachments-strip {
  padding: 8px 12px 4px;
  border-bottom: 1px solid color-mix(in srgb, var(--border-muted, var(--border-card)) 60%, transparent);
}

.denv-attachments-list {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.denv-att-chip {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  max-width: 220px;
  padding: 4px 6px;
  border-radius: 8px;
  border: 1px solid var(--border-card, var(--border-muted));
  background: var(--surface-raised);
  color: var(--text-primary);
}

.denv-att-thumb {
  width: 30px;
  height: 30px;
  border-radius: 5px;
  object-fit: cover;
  flex-shrink: 0;
}

.denv-att-icon {
  color: var(--text-secondary);
  flex-shrink: 0;
}

.denv-att-meta {
  display: flex;
  flex-direction: column;
  min-width: 0;
  flex: 1;
}

.denv-att-name {
  font-size: 11.5px;
  font-weight: 500;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.denv-att-size {
  font-size: 10px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.denv-att-remove {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  padding: 0;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: var(--text-muted);
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-att-remove svg {
  flex-shrink: 0;
}

.denv-att-remove:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.denv-hidden-file-input {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  border: 0;
}

.denv-voice-bar-wrap {
  padding: 8px 12px 4px;
  border-bottom: 1px solid color-mix(in srgb, var(--border-muted, var(--border-card)) 60%, transparent);
}

/* ── Main input row ── */
.denv-composer-main {
  width: 100%;
  min-width: 0;
  box-sizing: border-box;
  display: flex;
  align-items: flex-end;
  gap: 8px;
  padding: 10px 12px 6px;
}

.denv-composer-box:not(.has-toolbar) .denv-composer-main {
  padding: 9px 12px;
}

.denv-composer-input {
  flex: 1 1 0;
  min-width: 0;
  min-height: 28px;
  max-height: 200px;
  padding: 4px 2px;
  font: inherit;
  font-size: 13px;
  line-height: 1.45;
  color: var(--text-primary);
  background: transparent;
  border: none;
  outline: none;
  resize: none;
  overflow-y: auto;
  overscroll-behavior: contain;
}

.denv-composer-input::placeholder {
  color: var(--text-muted);
}

.denv-composer-input:disabled {
  opacity: 0.6;
  cursor: not-allowed;
}

.denv-composer-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.denv-send-btn {
  width: 30px;
  height: 30px;
  min-width: 30px;
  padding: 0;
  border-radius: 999px;
  border: 1px solid transparent;
  background: var(--bg-primary-button, var(--accent-primary));
  color: var(--text-on-primary, #ffffff);
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.12);
  transition:
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-send-btn:hover:not(:disabled) {
  background: var(--bg-primary-button-hover, color-mix(in srgb, var(--accent-primary) 88%, #ffffff));
  color: var(--text-on-primary, #ffffff);
}

.denv-send-btn:active:not(:disabled) {
  transform: scale(0.94);
}

.denv-send-btn:disabled {
  background: var(--surface-raised);
  color: var(--text-muted);
  border-color: var(--border-muted, var(--border-card));
  box-shadow: none;
  opacity: 0.55;
}

.denv-send-spinner {
  width: 14px;
  height: 14px;
  border: 1.75px solid color-mix(in srgb, currentColor 28%, transparent);
  border-top-color: currentColor;
  border-radius: 50%;
  animation: denv-composer-spin 0.8s linear infinite;
}

@keyframes denv-composer-spin {
  to { transform: rotate(360deg); }
}

/* ── Bottom Toolbar ── */
.denv-composer-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 4px 10px 8px;
  border-top: 1px solid color-mix(in srgb, var(--border-muted, var(--border-card)) 55%, transparent);
}

.denv-toolbar-left,
.denv-toolbar-right {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
  min-width: 0;
}

.denv-toolbar-trigger {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 24px;
  padding: 0 8px;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-toolbar-trigger.is-icon-only {
  width: 26px;
  padding: 0;
}

.denv-toolbar-trigger svg {
  flex-shrink: 0;
}

.denv-toolbar-trigger:hover:not(:disabled) {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.denv-toolbar-trigger:active:not(:disabled) {
  transform: scale(0.95);
}

.denv-toolbar-trigger.is-active {
  background: color-mix(in srgb, var(--accent-primary) 12%, var(--surface-raised));
  border-color: color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
  color: var(--accent-primary);
}

.denv-toolbar-trigger:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

/* ── Transitions ── */
.denv-slide-down-enter-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-slide-down-leave-active {
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1)),
    transform var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1));
}

.denv-slide-down-enter-from,
.denv-slide-down-leave-to {
  opacity: 0;
  transform: translateY(-4px);
}

.denv-chip-enter-active,
.denv-chip-leave-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-chip-enter-from,
.denv-chip-leave-to {
  opacity: 0;
  transform: scale(0.92);
}

.denv-fade-enter-active,
.denv-fade-leave-active {
  transition: opacity var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-fade-enter-from,
.denv-fade-leave-to {
  opacity: 0;
}

@media (prefers-reduced-motion: reduce) {
  .denv-composer-box,
  .denv-send-btn,
  .denv-toolbar-trigger,
  .denv-slide-down-enter-active,
  .denv-slide-down-leave-active,
  .denv-chip-enter-active,
  .denv-chip-leave-active,
  .denv-fade-enter-active,
  .denv-fade-leave-active {
    transition: none;
  }

  .denv-send-btn:active:not(:disabled),
  .denv-toolbar-trigger:active:not(:disabled) {
    transform: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-slide-down-enter-active,
:global(:root[data-reduced-motion='true']) .denv-slide-down-leave-active,
:global(:root[data-reduced-motion='true']) .denv-chip-enter-active,
:global(:root[data-reduced-motion='true']) .denv-chip-leave-active,
:global(:root[data-reduced-motion='true']) .denv-fade-enter-active,
:global(:root[data-reduced-motion='true']) .denv-fade-leave-active {
  transition: none;
}
</style>
