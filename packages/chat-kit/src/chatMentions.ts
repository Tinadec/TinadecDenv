import type { DenvAvatarEntityKind } from './avatarCatalog'

export interface ChatMentionCandidate {
  id: string
  name: string
  avatar?: string | null
  kind?: DenvAvatarEntityKind
  tagline?: string | null
}

export interface MentionToken {
  from: number
  query: string
}

export type DropdownPlacement = {
  position: 'fixed'
  top?: string
  bottom?: string
  left: string
  minWidth?: string
  maxHeight?: string
  overflowY?: 'auto'
}

export interface DropdownTriggerRect {
  top: number
  bottom: number
  left: number
  width: number
}

export function computeDropdownPlacement(
  rect: DropdownTriggerRect,
  viewportWidth: number,
  viewportHeight: number,
  options: {
    estimatedHeight?: number
    minWidth?: number
    gap?: number
    margin?: number
    maxHeightCap?: number
  } = {},
): DropdownPlacement {
  const estimatedHeight = options.estimatedHeight ?? 220
  const minWidth = options.minWidth ?? 210
  const gap = options.gap ?? 6
  const margin = options.margin ?? 8
  const maxHeightCap = options.maxHeightCap ?? 280

  const spaceBelow = viewportHeight - rect.bottom
  const spaceAbove = rect.top
  const flip = spaceBelow < estimatedHeight && spaceAbove > spaceBelow
  const left = Math.max(margin, Math.min(rect.left, viewportWidth - minWidth - margin))

  if (flip) {
    const available = Math.min(maxHeightCap, spaceAbove - gap - margin)
    return {
      position: 'fixed',
      bottom: `${viewportHeight - rect.top + gap}px`,
      left: `${left}px`,
      ...(minWidth ? { minWidth: `${minWidth}px` } : {}),
      ...(available > 24 ? { maxHeight: `${available}px`, overflowY: 'auto' } : {}),
    }
  }
  const available = Math.min(maxHeightCap, spaceBelow - gap - margin)
  return {
    position: 'fixed',
    top: `${rect.bottom + gap}px`,
    left: `${left}px`,
    ...(minWidth ? { minWidth: `${minWidth}px` } : {}),
    ...(available > 24 ? { maxHeight: `${available}px`, overflowY: 'auto' } : {}),
  }
}

export function parseMentionToken(text: string, caret: number): MentionToken | null {
  const safeCaret = Math.max(0, Math.min(caret, text.length))
  const prefix = text.slice(0, safeCaret)
  const at = prefix.lastIndexOf('@')
  if (at < 0) return null
  if (at > 0 && !/[\s([（【]/.test(prefix[at - 1]!)) return null
  const fragment = prefix.slice(at + 1)
  if (/\s/.test(fragment)) return null
  return { from: at, query: fragment }
}

export function filterMentionCandidates(
  candidates: readonly ChatMentionCandidate[],
  query: string,
  limit = 8,
): ChatMentionCandidate[] {
  const needle = query.trim().toLowerCase()
  const scored: Array<{ candidate: ChatMentionCandidate; rank: number; order: number }> = []
  candidates.forEach((candidate, order) => {
    const name = candidate.name.toLowerCase()
    if (!needle) {
      scored.push({ candidate, rank: 2, order })
    } else if (name.startsWith(needle)) {
      scored.push({ candidate, rank: 0, order })
    } else if (name.includes(needle)) {
      scored.push({ candidate, rank: 1, order })
    }
  })
  return scored
    .sort((a, b) => a.rank - b.rank || a.order - b.order)
    .slice(0, limit)
    .map((row) => row.candidate)
}

export function completeMention(
  text: string,
  caret: number,
  token: MentionToken,
  candidate: ChatMentionCandidate,
): { text: string; caret: number } {
  const safeCaret = Math.max(0, Math.min(caret, text.length))
  const suffix = /\s/.test(text.slice(safeCaret, safeCaret + 1)) ? '' : ' '
  const inserted = `@${candidate.name}${suffix}`
  const next = text.slice(0, token.from) + inserted + text.slice(safeCaret)
  return { text: next, caret: token.from + inserted.length }
}

export function insertMentionAtCaret(
  text: string,
  caret: number,
  candidate: ChatMentionCandidate,
): { text: string; caret: number } {
  const safeCaret = Math.max(0, Math.min(caret, text.length))
  const before = text.slice(0, safeCaret)
  const after = text.slice(safeCaret)
  const needsLeadingSpace = before.length > 0 && !/[\s([（【]$/.test(before)
  const needsTrailingSpace = !after.length || !/^\s/.test(after)
  const inserted = `${needsLeadingSpace ? ' ' : ''}@${candidate.name}${needsTrailingSpace ? ' ' : ''}`
  return {
    text: before + inserted + after,
    caret: before.length + inserted.length,
  }
}

export function extractMentionedIds(
  body: string,
  candidates: readonly ChatMentionCandidate[],
): string[] {
  if (!body || !candidates.length) return []
  const result: string[] = []
  const seen = new Set<string>()
  let remaining = body
  const ordered = [...candidates].sort((a, b) => b.name.length - a.name.length || a.id.localeCompare(b.id))
  for (const candidate of ordered) {
    if (!candidate.name || seen.has(candidate.id)) continue
    const token = `@${candidate.name}`
    if (!remaining.includes(token)) continue
    seen.add(candidate.id)
    result.push(candidate.id)
    remaining = remaining.split(token).join('')
  }
  return result
}
