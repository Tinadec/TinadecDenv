/**
 * Pure per-conversation composer draft persistence helpers for `@denv/chat-kit`.
 *
 * Uses `localStorage` when available and gracefully falls back to an in-memory map
 * in SSR, private browsing, or restricted quota environments.
 */

export const CHAT_DRAFT_STORAGE_PREFIX = 'denv:chat-draft:v1:'

const memoryFallback = new Map<string, string>()

function resolveStorage(explicit?: Storage | null): Storage | null {
  if (explicit !== undefined) return explicit
  try {
    if (typeof globalThis !== 'undefined' && 'localStorage' in globalThis && globalThis.localStorage) {
      return globalThis.localStorage
    }
  } catch {
    // Restricted storage context.
  }
  return null
}

function makeKey(draftKey: string): string {
  return `${CHAT_DRAFT_STORAGE_PREFIX}${draftKey}`
}

export function loadChatDraft(
  draftKey: string | null | undefined,
  storage?: Storage | null,
): string {
  const normalized = draftKey?.trim()
  if (!normalized) return ''
  const fullKey = makeKey(normalized)
  const store = resolveStorage(storage)
  if (store) {
    try {
      const value = store.getItem(fullKey)
      if (typeof value === 'string') return value
    } catch {
      // Fall through to memory fallback.
    }
  }
  return memoryFallback.get(fullKey) ?? ''
}

export function saveChatDraft(
  draftKey: string | null | undefined,
  value: string,
  storage?: Storage | null,
): void {
  const normalized = draftKey?.trim()
  if (!normalized) return
  if (!value.trim()) {
    clearChatDraft(normalized, storage)
    return
  }
  const fullKey = makeKey(normalized)
  memoryFallback.set(fullKey, value)
  const store = resolveStorage(storage)
  if (store) {
    try {
      store.setItem(fullKey, value)
    } catch {
      // Ignore quota / security errors; memory fallback already holds the draft.
    }
  }
}

export function clearChatDraft(
  draftKey: string | null | undefined,
  storage?: Storage | null,
): void {
  const normalized = draftKey?.trim()
  if (!normalized) return
  const fullKey = makeKey(normalized)
  memoryFallback.delete(fullKey)
  const store = resolveStorage(storage)
  if (store) {
    try {
      store.removeItem(fullKey)
    } catch {
      // Ignore restricted storage errors.
    }
  }
}

export function listChatDraftKeysByPrefix(prefix: string, storage?: Storage | null): string[] {
  if (!prefix) return []
  const fullPrefix = makeKey(prefix)
  const draftKeys = new Set<string>()
  for (const key of memoryFallback.keys()) {
    if (key.startsWith(fullPrefix)) draftKeys.add(key.slice(CHAT_DRAFT_STORAGE_PREFIX.length))
  }
  const store = resolveStorage(storage)
  if (store) {
    try {
      for (let i = 0; i < store.length; i++) {
        const key = store.key(i)
        if (key?.startsWith(fullPrefix)) draftKeys.add(key.slice(CHAT_DRAFT_STORAGE_PREFIX.length))
      }
    } catch {
      // Restricted storage still yields the in-memory draft keys.
    }
  }
  return [...draftKeys]
}

export function clearChatDraftsByPrefix(prefix: string, storage?: Storage | null): void {
  if (!prefix) return
  const fullPrefix = makeKey(prefix)
  for (const key of memoryFallback.keys()) {
    if (key.startsWith(fullPrefix)) memoryFallback.delete(key)
  }
  const store = resolveStorage(storage)
  if (!store) return
  try {
    for (let i = store.length - 1; i >= 0; i--) {
      const key = store.key(i)
      if (key?.startsWith(fullPrefix)) store.removeItem(key)
    }
  } catch {
    // As with individual drafts, storage may be restricted.
  }
}

export function clearAllMemoryChatDrafts(): void {
  memoryFallback.clear()
}
