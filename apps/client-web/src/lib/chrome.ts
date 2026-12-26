import type {
  ChannelDto,
  ChatStyle,
  ConversationDto,
  ConversationKind,
  ConversationVisibility,
} from '@denv/ui-core/generated/contracts.gen'
import type { DenvAvatarEntityKind } from '@denv/chat-kit/avatar'
import type { DenvSpace } from '../stores/workspace'

export type ConvGroupKey = 'pinned' | 'channels' | 'groups' | 'dms'

export interface ConversationGroup {
  key: ConvGroupKey
  conversations: ConversationDto[]
}

export interface SpaceUnreadSummary {
  unread: number
  mentions: number
}

export interface NewChannelInput {
  name: string
  description?: string
  defaultChatStyle?: ChatStyle
  ownerUserId?: string
  now?: number
  id?: string
  defaultConvTitle?: string
}

export interface BuiltChannelBundle {
  space: DenvSpace
  channel: ChannelDto
  defaultConversation: ConversationDto
}

export function conversationVisibilityOptions(copy: (zh: string, en: string) => string) {
  return [
    { value: 'private', label: copy('私密：群成员和频道管理员可见', 'Private: group members and channel admins') },
    { value: 'members', label: copy('公开：频道所有成员可见', 'Public: all channel members') },
  ]
}

export interface NewConversationInput {
  channelId: string
  title: string
  kind: ConversationKind
  visibility?: ConversationVisibility
  now?: number
  id?: string
}

export function conversationUnreadCount(conv: Pick<ConversationDto, 'last_seq' | 'read_seq'>): number {
  return Math.max(0, (conv.last_seq ?? 0) - (conv.read_seq ?? 0))
}

export function conversationHasUnread(
  conv: Pick<ConversationDto, 'last_seq' | 'read_seq' | 'mention_unread'>,
): boolean {
  return conversationUnreadCount(conv) > 0 || (conv.mention_unread ?? 0) > 0
}

export function formatBadgeCount(count: number): string {
  if (!Number.isFinite(count) || count <= 0) return ''
  return count > 99 ? '99+' : String(Math.floor(count))
}

export function spaceUnreadSummary(
  conversations: readonly ConversationDto[],
  channelId: string,
): SpaceUnreadSummary {
  let unread = 0
  let mentions = 0
  for (const conv of conversations) {
    if (conv.channel_id !== channelId) continue
    if (!conv.muted) {
      unread += conversationUnreadCount(conv)
    }
    mentions += Math.max(0, conv.mention_unread ?? 0)
  }
  return { unread, mentions }
}

function conversationSortStamp(conv: ConversationDto): number {
  return conv.last_message_at ?? conv.updated_at ?? conv.created_at ?? 0
}

export function groupConversations(conversations: readonly ConversationDto[]): ConversationGroup[] {
  const buckets: Record<ConvGroupKey, ConversationDto[]> = {
    pinned: [],
    channels: [],
    groups: [],
    dms: [],
  }

  for (const conv of conversations) {
    if (conv.pinned) {
      buckets.pinned.push(conv)
    } else if (conv.kind === 'announcement') {
      buckets.channels.push(conv)
    } else if (conv.kind === 'member_dm' || conv.kind === 'agent_dm') {
      buckets.dms.push(conv)
    } else {
      buckets.groups.push(conv)
    }
  }

  const order: ConvGroupKey[] = ['pinned', 'channels', 'groups', 'dms']
  const groups: ConversationGroup[] = []
  for (const key of order) {
    const items = buckets[key]
    if (items.length === 0) continue
    items.sort((a, b) => conversationSortStamp(b) - conversationSortStamp(a))
    groups.push({ key, conversations: items })
  }
  return groups
}

export function avatarKindForConversation(kind: ConversationKind): DenvAvatarEntityKind {
  if (kind === 'agent_dm') return 'agent'
  if (kind === 'member_dm') return 'user'
  return 'channel'
}

function slugToken(text: string): string {
  const ascii = text
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '_')
    .replace(/^_+|_+$/g, '')
    .slice(0, 16)
  return ascii || 'space'
}

function randomSuffix(): string {
  return Math.random().toString(36).slice(2, 8)
}

export function buildLocalChannel(input: NewChannelInput): BuiltChannelBundle {
  const trimmedName = input.name.trim()
  if (trimmedName === '') {
    throw new Error('Channel name cannot be empty')
  }
  const now = input.now ?? Date.now()
  const channelId = input.id ?? `chn_${slugToken(trimmedName)}_${randomSuffix()}`
  const defaultChatStyle: ChatStyle = input.defaultChatStyle ?? 'compact'
  const ownerUserId = input.ownerUserId ?? 'usr_self'

  const space: DenvSpace = {
    id: channelId,
    name: trimmedName,
    kind: 'channel',
  }

  const channel: ChannelDto = {
    id: channelId,
    name: trimmedName,
    description: (input.description ?? '').trim(),
    default_chat_style: defaultChatStyle,
    owner_user_id: ownerUserId,
    created_at: now,
    updated_at: now,
  }

  const defaultConversation: ConversationDto = {
    id: `cnv_${slugToken(trimmedName)}_${randomSuffix()}`,
    channel_id: channelId,
    kind: 'group',
    title: input.defaultConvTitle?.trim() || `${trimmedName} 综合`,
    visibility: 'members',
    last_seq: 0,
    read_seq: 0,
    mention_unread: 0,
    last_preview_text: '',
    last_message_at: now,
    pinned: false,
    muted: false,
    created_at: now,
    updated_at: now,
  }

  return { space, channel, defaultConversation }
}

export function buildLocalConversation(input: NewConversationInput): ConversationDto {
  const trimmedTitle = input.title.trim()
  if (trimmedTitle === '') {
    throw new Error('Conversation title cannot be empty')
  }
  const now = input.now ?? Date.now()
  const visibility: ConversationVisibility =
    input.visibility ?? (input.kind === 'member_dm' || input.kind === 'agent_dm' ? 'private' : 'members')

  return {
    id: input.id ?? `cnv_${slugToken(trimmedTitle)}_${randomSuffix()}`,
    channel_id: input.channelId,
    kind: input.kind,
    title: trimmedTitle,
    visibility,
    last_seq: 0,
    read_seq: 0,
    mention_unread: 0,
    last_preview_text: '',
    last_message_at: now,
    pinned: false,
    muted: false,
    created_at: now,
    updated_at: now,
  }
}

export interface UserProfileSnapshot {
  id: string
  displayName: string
  handle: string
  avatar: string | null
}

/**
 * Reads lightweight user profile metadata from localStorage when available
 * (kept decoupled so Settings and Chrome stay in sync without tight coupling).
 */
export function readUserProfileSnapshot(
  fallbackId: string | null,
  fallbackName: string,
): UserProfileSnapshot {
  const id = fallbackId && fallbackId.trim() !== '' ? fallbackId.trim() : 'usr_self'
  let displayName = fallbackName.trim() || 'You'
  let handle = id.startsWith('@') ? id : `@${id}`
  let avatar: string | null = null

  if (typeof window !== 'undefined' && window.localStorage) {
    for (const key of ['denv_user_profile', 'denv_profile']) {
      try {
        const raw = window.localStorage.getItem(key)
        if (!raw) continue
        const parsed = JSON.parse(raw) as Record<string, unknown>
        if (typeof parsed.displayName === 'string' && parsed.displayName.trim()) {
          displayName = parsed.displayName.trim()
        } else if (typeof parsed.nickname === 'string' && parsed.nickname.trim()) {
          displayName = parsed.nickname.trim()
        }
        if (typeof parsed.handle === 'string' && parsed.handle.trim()) {
          handle = parsed.handle.trim().startsWith('@')
            ? parsed.handle.trim()
            : `@${parsed.handle.trim()}`
        }
        if (typeof parsed.avatar === 'string' && parsed.avatar.trim()) {
          avatar = parsed.avatar.trim()
        } else if (typeof parsed.avatarUrl === 'string' && parsed.avatarUrl.trim()) {
          avatar = parsed.avatarUrl.trim()
        }
        break
      } catch {
        // Ignore malformed local storage profile data.
      }
    }
  }

  return { id, displayName, handle, avatar }
}
