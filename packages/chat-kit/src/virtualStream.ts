/**
 * Pure virtual-scroll key, height estimation, and prepend-anchor restoration helpers
 * for `DenvMessageStream.vue` (`@denv/chat-kit`, Phase 2 Pillar 1.1).
 */
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import type { DenvChatLayout } from './chatLayout'

export interface StreamScrollAnchor {
  messageId: string
  seq: number
  /** Pixel distance from the scroll container's top edge to the anchored message row's top edge. */
  viewportOffset: number
  capturedAt: number
}

/**
 * Stable composite key binding `(serverOrigin, conversationId, seq/id)` so virtualizer
 * caches never collide across accounts, servers, or conversations.
 */
export function buildVirtualRowKey(
  serverOrigin: string | null | undefined,
  conversationId: string | null | undefined,
  message: Pick<MessageDto, 'id' | 'seq' | 'conversation_id'>,
): string {
  const origin = (serverOrigin ?? '').trim() || 'local'
  const conv = (conversationId ?? '').trim() || message.conversation_id || 'conv'
  const seqPart = Number.isFinite(message.seq) && message.seq > 0 ? String(message.seq) : 'pending'
  return `${origin}::${conv}::${seqPart}::${message.id}`
}

/**
 * Estimates initial row height before `measureElement` / `ResizeObserver` measures exact DOM height.
 */
export function estimateMessageRowHeight(
  message: Pick<MessageDto, 'body_text' | 'kind' | 'payload_json'>,
  layout: DenvChatLayout,
  grouped: boolean,
): number {
  if (message.kind === 'system') return 36
  let height = layout === 'bubble' ? (grouped ? 44 : 68) : (grouped ? 28 : 52)
  const text = message.body_text ?? ''
  if (text.length > 0) {
    const lines = Math.min(18, Math.max(1, text.split('\n').length + Math.floor(text.length / 84)))
    height += Math.max(0, lines - 1) * 20
    if (text.includes('```')) height += 90
    if (text.includes('$$')) height += 48
  }
  const attachments = message.payload_json?.attachments
  if (Array.isArray(attachments) && attachments.length > 0) {
    height += Math.min(3, attachments.length) * 140
  }
  if (message.kind !== 'text') {
    height += 84
  }
  return height
}

/**
 * Detects whether older messages were prepended before the previous first message.
 * Returns the number of newly prepended rows, or `0` if not a prepend.
 */
export function detectPrependCount(
  prevIds: readonly string[],
  nextIds: readonly string[],
): number {
  if (prevIds.length === 0 || nextIds.length <= prevIds.length) return 0
  const prevFirst = prevIds[0]!
  if (nextIds[0] === prevFirst) return 0
  const idxInNext = nextIds.indexOf(prevFirst)
  return idxInNext > 0 ? idxInNext : 0
}

/**
 * Computes exact `scrollTop` to keep `anchor.messageId` pinned at `anchor.viewportOffset`
 * pixels from the top of the scroll container, even after prepending older messages or
 * async height expansion (images, KaTeX, Mermaid).
 */
export function computeAnchorScrollTop(
  itemTop: number,
  viewportOffset: number,
): number {
  if (!Number.isFinite(itemTop) || !Number.isFinite(viewportOffset)) return 0
  return Math.max(0, Math.round(itemTop - viewportOffset))
}

/**
 * Determines whether scrolling near the top should trigger loading an older history page.
 */
export function shouldTriggerLoadOlder(
  scrollTop: number,
  hasMoreBefore: boolean,
  loadingOlder: boolean,
  thresholdPx = 120,
): boolean {
  if (!hasMoreBefore || loadingOlder) return false
  return Number.isFinite(scrollTop) && scrollTop <= thresholdPx
}
