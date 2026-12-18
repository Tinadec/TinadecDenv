import type { LucideIcon } from '@lucide/vue'
import type { UiePageId } from '../engine/types'

// Host-registered feature catalog. The skeleton only needs the two lookups
// below; the entries themselves (ids, i18n keys, icons, colours) belong to the
// host app, so nothing here is hard-coded.

export type FeatureCatalogGroup = 'dev' | 'gov' | 'system'

export interface FeatureCatalogEntry {
  descriptorId: string
  titleKey: string
  descKey: string
  icon: LucideIcon
  color: string
  group?: FeatureCatalogGroup
  pages?: readonly UiePageId[]
  badge?: () => number
}

let entries: readonly FeatureCatalogEntry[] = []
let iconsByDescriptor = new Map<string, LucideIcon>()

export function setFeatureCatalog(next: readonly FeatureCatalogEntry[]): void {
  entries = next
  iconsByDescriptor = new Map(next.map((entry) => [entry.descriptorId, entry.icon]))
}

export function catalogEntriesForPage(pageId: UiePageId): FeatureCatalogEntry[] {
  return entries.filter((entry) => (entry.pages ?? ['home']).includes(pageId))
}

export function featureIconFor(descriptorId: string, fallback: LucideIcon): LucideIcon {
  return iconsByDescriptor.get(descriptorId) ?? fallback
}
