import { ref } from 'vue'

export interface BusinessCardTarget {
  id: string
  kind: 'user' | 'agent' | 'companion'
  name: string
  handle?: string
  avatar?: string | null
  role?: string
  roleSummary?: string
  bio?: string
  online?: boolean
  starred?: boolean
  capabilities?: string[]
  nodeName?: string
  hostLabel?: string
  nodeId?: string
  dmConversationId?: string
  channelEntryId?: string
  channelName?: string
  hostMode?: 'selfhost' | 'official'
}

export interface BusinessCardAnchor {
  x: number
  y: number
}

export const businessCardTarget = ref<BusinessCardTarget | null>(null)
export const businessCardAnchor = ref<BusinessCardAnchor>({ x: 320, y: 180 })

export function openBusinessCard(target: BusinessCardTarget, anchorEl?: HTMLElement | DOMRect | null): void {
  if (anchorEl && typeof window !== 'undefined') {
    const rect = anchorEl instanceof DOMRect ? anchorEl : anchorEl.getBoundingClientRect()
    const cardW = 304
    const cardH = 260
    const preferRight = rect.right + 12 + cardW <= window.innerWidth - 12
    const x = preferRight
      ? rect.right + 12
      : Math.max(12, Math.min(rect.left - cardW - 12, window.innerWidth - cardW - 12))
    const y = Math.max(12, Math.min(rect.top, window.innerHeight - cardH - 12))
    businessCardAnchor.value = { x: Math.round(x), y: Math.round(y) }
  } else if (typeof window !== 'undefined') {
    businessCardAnchor.value = {
      x: Math.round(Math.max(16, (window.innerWidth - 304) / 2)),
      y: Math.round(Math.max(60, (window.innerHeight - 260) / 2)),
    }
  }
  businessCardTarget.value = target
}

export function closeBusinessCard(): void {
  businessCardTarget.value = null
}
