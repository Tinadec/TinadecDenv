import type { LayoutAdapter, LayoutStorageBlob } from '@denv/tinadec-ui'

// The Denv runtime does not expose `window.tinadec.layout`, so the engine's
// native host adapter would always read null. The PWA keeps the layout blob in
// localStorage instead; the engine still owns the scope layering and debounce.

const STORAGE_KEY = 'denv.uie.layout.v1'

export function createLocalLayoutAdapter(): LayoutAdapter {
  return {
    async load() {
      try {
        const raw = window.localStorage.getItem(STORAGE_KEY)
        if (raw === null) return null
        const parsed: unknown = JSON.parse(raw)
        if (parsed === null || typeof parsed !== 'object') return null
        return parsed as LayoutStorageBlob
      } catch {
        return null
      }
    },
    async save(blob) {
      try {
        window.localStorage.setItem(STORAGE_KEY, JSON.stringify(blob))
        return true
      } catch {
        return false
      }
    },
  }
}
