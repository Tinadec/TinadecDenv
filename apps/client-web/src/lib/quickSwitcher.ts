export type QuickSwitcherCategory = 'conversation' | 'space' | 'agent' | 'navigation'

export interface QuickSwitcherItem {
  id: string
  category: QuickSwitcherCategory
  title: string
  subtitle?: string
  keywords?: string[]
  badge?: string
  unread?: number
  mentions?: number
  pinned?: boolean
  kind?: string
  spaceId?: string
  convId?: string
  agent?: { kind: 'agent' | 'companion'; id: string }
  action?: 'home' | 'inbox' | 'members' | 'work' | 'settings' | 'toggle-left' | 'toggle-right'
}

/**
 * Lightweight fuzzy scorer: exact/prefix match scores highest, substring next,
 * and ordered subsequence characters last. Returns -1 when there is no match.
 */
export function fuzzyScore(query: string, text: string): number {
  const q = query.trim().toLowerCase()
  if (q === '') return 1
  const hay = text.toLowerCase()
  if (hay === q) return 1000
  if (hay.startsWith(q)) return 800 - Math.min(200, hay.length - q.length)

  const substrIdx = hay.indexOf(q)
  if (substrIdx >= 0) {
    const boundaryBonus = substrIdx === 0 || /[\s/_-]/.test(hay[substrIdx - 1] ?? '') ? 80 : 0
    return 500 + boundaryBonus - Math.min(200, substrIdx * 4)
  }

  let qi = 0
  let consecutive = 0
  let score = 0
  for (let hi = 0; hi < hay.length && qi < q.length; hi += 1) {
    if (hay[hi] === q[qi]) {
      qi += 1
      consecutive += 1
      score += 12 + consecutive * 6
    } else {
      consecutive = 0
    }
  }
  return qi === q.length ? Math.max(1, score) : -1
}

export function filterQuickSwitcherItems(
  items: readonly QuickSwitcherItem[],
  query: string,
): QuickSwitcherItem[] {
  const q = query.trim()
  if (q === '') return [...items]

  const scored: Array<{ item: QuickSwitcherItem; score: number; index: number }> = []
  items.forEach((item, index) => {
    const titleScore = fuzzyScore(q, item.title)
    const subScore = item.subtitle ? fuzzyScore(q, item.subtitle) * 0.65 : -1
    const kwScore = (item.keywords ?? []).reduce(
      (best, kw) => Math.max(best, fuzzyScore(q, kw) * 0.75),
      -1,
    )
    const best = Math.max(titleScore, subScore, kwScore)
    if (best > 0) {
      scored.push({ item, score: best, index })
    }
  })

  scored.sort((a, b) => b.score - a.score || a.index - b.index)
  return scored.map((entry) => entry.item)
}
