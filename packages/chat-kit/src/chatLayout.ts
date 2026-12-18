/**
 * Pure dual-layout message grouping & formatting helpers for TinadecDenv (`@denv/chat-kit`).
 *
 * - DM conversations default to `'bubble'` (IM/QQ/Feishu style, self right-aligned).
 * - Group/Channel conversations default to `'compact'` (Discord style, all left-aligned with
 *   5-minute same-sender grouping).
 */

import {
  MessageKindValues,
  type ChatStyle,
  type ConversationKind,
  type MessageDto,
  type MessageKind,
} from '@denv/ui-core/generated/contracts.gen'
import type { DenvAvatarEntityKind } from './avatarCatalog'

export type DenvChatLayout = ChatStyle
export type ConversationStyleKind = 'dm' | 'group'

export const COMPACT_GROUP_WINDOW_MS = 300_000

export const BREAK_MESSAGE_KINDS: ReadonlySet<MessageKind> = new Set<MessageKind>([
  'system',
  'approval_card',
  'call_record',
])

export const KNOWN_MESSAGE_KINDS: ReadonlySet<string> = new Set<string>(MessageKindValues)

export interface ChatAuthorProfile {
  id: string
  name: string
  avatar?: string | null
  kind: DenvAvatarEntityKind
}

export interface ChatTopicParticipant {
  id: string
  name: string
  avatar?: string | null
  kind: DenvAvatarEntityKind
}

export interface ChatTopicSummary {
  topicId: string
  rootMessageId: string
  title?: string | null
  replyCount: number
  participants: readonly ChatTopicParticipant[]
  lastReplyPreview?: string | null
  lastReplyAt?: number | null
}

export interface ChatMirroredTopicRef {
  topicId: string
  rootMessageId: string
  title?: string | null
}

export interface ChatQuotedMessage {
  messageId: string
  authorName: string
  excerpt: string
  senderKind?: string
}

export interface ChatMessageReaction {
  emoji: string
  count: number
  reactedBySelf: boolean
  userIds?: readonly string[]
}

import type { ChatAttachmentKind } from './chatMedia'
import { classifyAttachmentKind } from './chatMedia'

export interface ChatMessageAttachment {
  id: string
  name: string
  mimeType: string
  size: number
  url?: string | null
  previewUrl?: string | null
  downloadUrl?: string | null
  isImage: boolean
  kind?: ChatAttachmentKind
  durationMs?: number | null
  width?: number | null
  height?: number | null
  waveform?: readonly number[] | null
  posterUrl?: string | null
  isVoice?: boolean
}

export interface ChatComposerAttachment extends ChatMessageAttachment {
  file?: File
}

export interface DenvCallCardParticipant {
  user_id: string
  display_name: string
  avatar_url?: string | null
  joined_at?: number
}

export interface DenvCallCardPayload {
  room_id: string
  meeting_id?: string | null
  mode: 'audio' | 'video' | 'screen'
  status: 'active' | 'ended'
  initiator_id: string
  initiator_name: string
  participants: readonly DenvCallCardParticipant[]
  started_at: number
  duration_sec?: number | null
  note_id?: string | null
}

export interface ChatPinnedMessageItem {
  messageId: string
  authorName: string
  excerpt: string
  createdAt?: number | null
}

export interface ChatMessageGroupingContext {
  hasTopicSummary?: boolean
  hasTopicTitle?: boolean
}

export function resolveConversationStyleKind(kind: ConversationKind | string | null | undefined): ConversationStyleKind {
  if (kind === 'member_dm' || kind === 'agent_dm' || kind === 'dm') return 'dm'
  return 'group'
}

export function defaultChatLayoutForKind(kind: ConversationStyleKind): DenvChatLayout {
  return kind === 'dm' ? 'bubble' : 'compact'
}

export function isKnownMessageKind(message: Pick<MessageDto, 'kind'>): boolean {
  return KNOWN_MESSAGE_KINDS.has(message.kind)
}

export function isBreakMessageKind(message: Pick<MessageDto, 'kind'>): boolean {
  return BREAK_MESSAGE_KINDS.has(message.kind) || !isKnownMessageKind(message)
}

export function canGroupChatMessages(
  prev: Pick<MessageDto, 'sender_id' | 'sender_kind' | 'kind' | 'created_at'>,
  current: Pick<MessageDto, 'sender_id' | 'sender_kind' | 'kind' | 'created_at'>,
  layout: DenvChatLayout,
  prevCtx?: ChatMessageGroupingContext,
  currCtx?: ChatMessageGroupingContext,
): boolean {
  if (layout !== 'compact') return false
  if (isBreakMessageKind(prev) || isBreakMessageKind(current)) return false
  if (prevCtx?.hasTopicSummary || prevCtx?.hasTopicTitle) return false
  if (currCtx?.hasTopicSummary || currCtx?.hasTopicTitle) return false
  if (prev.sender_id !== current.sender_id || prev.sender_kind !== current.sender_kind) return false
  const delta = current.created_at - prev.created_at
  return delta >= 0 && delta <= COMPACT_GROUP_WINDOW_MS
}

export function messageAlignmentForLayout(
  senderId: string,
  selfSenderId: string,
  layout: DenvChatLayout,
): 'start' | 'end' {
  return layout === 'bubble' && senderId === selfSenderId ? 'end' : 'start'
}

export function formatMessageClock(timestamp: number | null | undefined, locale = 'zh-CN'): string {
  if (!timestamp || !Number.isFinite(timestamp)) return ''
  const date = new Date(timestamp)
  if (Number.isNaN(date.getTime())) return ''
  try {
    return new Intl.DateTimeFormat(locale, {
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    }).format(date)
  } catch {
    const hh = String(date.getHours()).padStart(2, '0')
    const mm = String(date.getMinutes()).padStart(2, '0')
    return `${hh}:${mm}`
  }
}

export function formatQuotedMessage(authorName: string, body: string): string {
  const firstLine = body.trim().split('\n')[0]?.slice(0, 120) ?? ''
  if (!firstLine) return ''
  return `> **${authorName}**: ${firstLine}\n\n`
}

/**
 * Strips Markdown syntax (fenced/inline code backticks, bold/italic/strike,
 * links/images, headings, quotes, list bullets) into clean single-line plain
 * text suitable for compact previews (topic summary bars, inspector lists).
 */
export function stripMarkdownPreview(input: string | null | undefined): string {
  if (!input) return ''
  let text = input.replace(/\r\n?/g, '\n')
  // Unwrap fenced code blocks (keep inner code text without ```lang markers)
  text = text.replace(/```[^\n`]*\n?([\s\S]*?)```/g, ' $1 ')
  // Unwrap inline code spans (`code`, ``code``)
  text = text.replace(/`+([^`]+?)`+/g, '$1')
  // Images ![alt](url) -> alt, links [label](url) -> label
  text = text.replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
  text = text.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
  // Strip line-leading Markdown block markers (headings, blockquotes, lists, task boxes)
  text = text.replace(/^[ \t]*(?:#{1,6}[ \t]+|>[ \t]*|[-*+][ \t]+(?:\[[ xX]\][ \t]+)?|\d+\.[ \t]+)/gm, '')
  // Unwrap bold/italic/strikethrough delimiters
  text = text.replace(/(\*\*|__)(.*?)\1/g, '$2')
  text = text.replace(/~~(.*?)~~/g, '$1')
  text = text.replace(/(^|[^\w*])\*([^*\n]+)\*(?!\w)/g, '$1$2')
  text = text.replace(/(^|[^\w_])_([^_\n]+)_(?!\w)/g, '$1$2')
  // Remove any remaining stray backticks and normalize whitespace to a single line
  text = text.replace(/`/g, '')
  return text.replace(/\s+/g, ' ').trim()
}

export function createQuotedMessage(
  message: Pick<MessageDto, 'id' | 'body_text' | 'sender_kind'>,
  authorName: string,
  maxLength = 140,
): ChatQuotedMessage {
  const plain = stripMarkdownPreview(message.body_text)
  const excerpt = plain.length > maxLength ? `${plain.slice(0, maxLength - 1)}…` : plain
  return {
    messageId: message.id,
    authorName,
    excerpt,
    senderKind: message.sender_kind,
  }
}

export function toPinnedMessageItem(
  message: Pick<MessageDto, 'id' | 'body_text' | 'created_at'>,
  authorName: string,
  maxLength = 120,
): ChatPinnedMessageItem {
  const plain = stripMarkdownPreview(message.body_text)
  const excerpt = plain.length > maxLength ? `${plain.slice(0, maxLength - 1)}…` : plain
  return {
    messageId: message.id,
    authorName,
    excerpt,
    createdAt: message.created_at,
  }
}

export function toggleReactionList(
  reactions: readonly ChatMessageReaction[],
  emoji: string,
  selfId = 'usr_self',
): ChatMessageReaction[] {
  const trimmed = emoji.trim()
  if (!trimmed) return [...reactions]
  const next: ChatMessageReaction[] = []
  let found = false
  for (const item of reactions) {
    if (item.emoji !== trimmed) {
      next.push(item)
      continue
    }
    found = true
    if (item.reactedBySelf) {
      const nextCount = Math.max(0, item.count - 1)
      if (nextCount > 0) {
        next.push({
          ...item,
          count: nextCount,
          reactedBySelf: false,
          userIds: item.userIds ? item.userIds.filter((id) => id !== selfId) : undefined,
        })
      }
    } else {
      const ids = item.userIds ? Array.from(new Set([...item.userIds, selfId])) : undefined
      next.push({
        ...item,
        count: item.count + 1,
        reactedBySelf: true,
        userIds: ids,
      })
    }
  }
  if (!found) {
    next.push({
      emoji: trimmed,
      count: 1,
      reactedBySelf: true,
      userIds: [selfId],
    })
  }
  return next
}

export function isImageMimeOrName(mimeType: string | null | undefined, name?: string | null): boolean {
  const mime = (mimeType ?? '').toLowerCase()
  if (mime.startsWith('image/')) return true
  const file = (name ?? '').toLowerCase()
  return /\.(png|jpe?g|gif|webp|avif|svg|bmp|ico)$/.test(file)
}

export function formatAttachmentSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B'
  if (bytes < 1024) return `${Math.round(bytes)} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10 * 1024 ? 1 : 0)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

export function createComposerAttachmentFromFile(file: File, id?: string): ChatComposerAttachment {
  const mimeType = file.type || 'application/octet-stream'
  const isImage = isImageMimeOrName(mimeType, file.name)
  const kind = classifyAttachmentKind(mimeType, file.name)
  let previewUrl: string | null = null
  if (
    (isImage || kind === 'video' || kind === 'audio')
    && typeof URL !== 'undefined'
    && typeof URL.createObjectURL === 'function'
  ) {
    try {
      previewUrl = URL.createObjectURL(file)
    } catch {
      previewUrl = null
    }
  }
  return {
    id: id ?? `att_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`,
    name: file.name || 'attachment',
    mimeType,
    size: file.size,
    url: previewUrl,
    previewUrl,
    isImage,
    kind,
    file,
  }
}

export function extractQuotedMessageFromPayload(
  payload: Record<string, unknown> | null | undefined,
): ChatQuotedMessage | null {
  if (!payload || typeof payload !== 'object') return null
  const raw = payload.quoted_message ?? payload.quotedMessage
  if (!raw || typeof raw !== 'object') return null
  const rec = raw as Record<string, unknown>
  const messageId = typeof rec.messageId === 'string'
    ? rec.messageId
    : (typeof rec.message_id === 'string' ? rec.message_id : '')
  const authorName = typeof rec.authorName === 'string'
    ? rec.authorName
    : (typeof rec.author_name === 'string' ? rec.author_name : '')
  const excerpt = typeof rec.excerpt === 'string' ? rec.excerpt : ''
  if (!messageId && !excerpt) return null
  return {
    messageId,
    authorName: authorName || 'Unknown',
    excerpt,
    senderKind: typeof rec.senderKind === 'string'
      ? rec.senderKind
      : (typeof rec.sender_kind === 'string' ? rec.sender_kind : undefined),
  }
}

export function extractAttachmentsFromPayload(
  payload: Record<string, unknown> | null | undefined,
): ChatMessageAttachment[] {
  if (!payload || typeof payload !== 'object') return []
  const raw = payload.attachments
  if (!Array.isArray(raw)) return []
  const result: ChatMessageAttachment[] = []
  for (let i = 0; i < raw.length; i += 1) {
    const item = raw[i]
    if (!item || typeof item !== 'object') continue
    const rec = item as Record<string, unknown>
    const name = typeof rec.name === 'string'
      ? rec.name
      : (typeof rec.filename === 'string' ? rec.filename : '')
    if (!name) continue
    const mimeType = typeof rec.mimeType === 'string'
      ? rec.mimeType
      : (typeof rec.mime_type === 'string'
          ? rec.mime_type
          : (typeof rec.content_type === 'string'
              ? rec.content_type
              : (typeof rec.contentType === 'string' ? rec.contentType : 'application/octet-stream')))
    const url = typeof rec.url === 'string'
      ? rec.url
      : (typeof rec.media_url === 'string'
          ? rec.media_url
          : (typeof rec.mediaUrl === 'string' ? rec.mediaUrl : null))
    const previewUrl = typeof rec.previewUrl === 'string'
      ? rec.previewUrl
      : (typeof rec.preview_url === 'string' ? rec.preview_url : url)
    const downloadUrl = typeof rec.downloadUrl === 'string'
      ? rec.downloadUrl
      : (typeof rec.download_url === 'string' ? rec.download_url : undefined)
    const size = typeof rec.size === 'number' && Number.isFinite(rec.size)
      ? rec.size
      : (typeof rec.size_bytes === 'number' && Number.isFinite(rec.size_bytes)
          ? rec.size_bytes
          : (typeof rec.sizeBytes === 'number' && Number.isFinite(rec.sizeBytes) ? rec.sizeBytes : 0))
    const isVoice = typeof rec.isVoice === 'boolean'
      ? rec.isVoice
      : (typeof rec.is_voice === 'boolean' ? rec.is_voice : undefined)
    const explicitKind = typeof rec.kind === 'string' ? rec.kind : null
    const kind = classifyAttachmentKind(mimeType, name, explicitKind, isVoice)
    const isImage = typeof rec.isImage === 'boolean'
      ? rec.isImage
      : (typeof rec.is_image === 'boolean' ? rec.is_image : kind === 'image')
    const durationMs = typeof rec.durationMs === 'number' && Number.isFinite(rec.durationMs)
      ? rec.durationMs
      : (typeof rec.duration_ms === 'number' && Number.isFinite(rec.duration_ms) ? rec.duration_ms : undefined)
    const width = typeof rec.width === 'number' && Number.isFinite(rec.width) ? rec.width : undefined
    const height = typeof rec.height === 'number' && Number.isFinite(rec.height) ? rec.height : undefined
    const posterUrl = typeof rec.posterUrl === 'string'
      ? rec.posterUrl
      : (typeof rec.poster_url === 'string' ? rec.poster_url : undefined)
    const waveform = Array.isArray(rec.waveform)
      ? rec.waveform.filter((n): n is number => typeof n === 'number' && Number.isFinite(n))
      : undefined
    const id = typeof rec.id === 'string'
      ? rec.id
      : (typeof rec.attachment_id === 'string'
          ? rec.attachment_id
          : (typeof rec.attachmentId === 'string' ? rec.attachmentId : `att_${i}`))

    result.push({
      id,
      name,
      mimeType,
      size,
      url,
      previewUrl,
      ...(downloadUrl !== undefined ? { downloadUrl } : {}),
      isImage,
      kind,
      ...(durationMs !== undefined ? { durationMs } : {}),
      ...(width !== undefined ? { width } : {}),
      ...(height !== undefined ? { height } : {}),
      ...(waveform && waveform.length > 0 ? { waveform } : {}),
      ...(posterUrl !== undefined ? { posterUrl } : {}),
      ...(isVoice !== undefined ? { isVoice } : {}),
    })
  }
  return result
}

export function extractCallCardFromPayload(
  payload: Record<string, unknown> | null | undefined,
): DenvCallCardPayload | null {
  if (!payload || typeof payload !== 'object') return null
  const raw = payload.call_card ?? payload.callCard
  if (!raw || typeof raw !== 'object') return null
  const rec = raw as Record<string, unknown>
  const roomId = typeof rec.room_id === 'string'
    ? rec.room_id.trim()
    : (typeof rec.roomId === 'string' ? rec.roomId.trim() : '')
  if (!roomId) return null

  const rawMode = typeof rec.mode === 'string' ? rec.mode.toLowerCase() : 'audio'
  const mode: DenvCallCardPayload['mode'] =
    rawMode === 'video' || rawMode === 'screen' ? rawMode : 'audio'

  const rawStatus = typeof rec.status === 'string' ? rec.status.toLowerCase() : 'active'
  const status: DenvCallCardPayload['status'] = rawStatus === 'ended' ? 'ended' : 'active'

  const initiatorId = typeof rec.initiator_id === 'string'
    ? rec.initiator_id
    : (typeof rec.initiator_user_id === 'string' ? rec.initiator_user_id : '')
  const initiatorName = typeof rec.initiator_name === 'string'
    ? rec.initiator_name
    : (typeof rec.initiatorName === 'string' ? rec.initiatorName : '')

  const participants: DenvCallCardParticipant[] = []
  if (Array.isArray(rec.participants)) {
    for (const p of rec.participants) {
      if (!p || typeof p !== 'object') continue
      const pr = p as Record<string, unknown>
      const uid = typeof pr.user_id === 'string' ? pr.user_id : (typeof pr.userId === 'string' ? pr.userId : '')
      const dname = typeof pr.display_name === 'string'
        ? pr.display_name
        : (typeof pr.displayName === 'string' ? pr.displayName : uid)
      if (!uid && !dname) continue
      participants.push({
        user_id: uid || dname,
        display_name: dname || uid,
        avatar_url: typeof pr.avatar_url === 'string'
          ? pr.avatar_url
          : (typeof pr.avatarUrl === 'string' ? pr.avatarUrl : null),
        joined_at: typeof pr.joined_at === 'number' && Number.isFinite(pr.joined_at)
          ? pr.joined_at
          : undefined,
      })
    }
  }

  const startedAt = typeof rec.started_at === 'number' && Number.isFinite(rec.started_at)
    ? rec.started_at
    : 0
  const durationSec = typeof rec.duration_sec === 'number' && Number.isFinite(rec.duration_sec)
    ? rec.duration_sec
    : (typeof rec.durationSec === 'number' && Number.isFinite(rec.durationSec) ? rec.durationSec : null)
  const meetingId = typeof rec.meeting_id === 'string'
    ? rec.meeting_id
    : (typeof rec.meetingId === 'string' ? rec.meetingId : null)
  const noteId = typeof rec.note_id === 'string'
    ? rec.note_id
    : (typeof rec.noteId === 'string' ? rec.noteId : null)

  return {
    room_id: roomId,
    meeting_id: meetingId,
    mode,
    status,
    initiator_id: initiatorId,
    initiator_name: initiatorName || 'Member',
    participants,
    started_at: startedAt,
    duration_sec: durationSec,
    note_id: noteId,
  }
}

export function isMessageEdited(message: Pick<MessageDto, 'payload_json'>): boolean {
  const payload = message.payload_json
  if (!payload || typeof payload !== 'object') return false
  return Boolean(payload.edited || payload.edited_at || payload.editedAt)
}

export function isMessageRecalled(message: Pick<MessageDto, 'payload_json'>): boolean {
  const payload = message.payload_json
  if (!payload || typeof payload !== 'object') return false
  return Boolean(payload.recalled || payload.deleted || payload.deleted_at || payload.recalled_at)
}
