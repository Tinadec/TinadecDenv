import type { Ref } from 'vue'

// Host-supplied session identity for the window-level capabilities the UIE
// skeleton exposes (detached panel windows, feature-panel maximize). The
// package owns the behaviour; the host owns the data.

export interface SessionContext {
  sessionId: Ref<string | null>
  projectPath: Ref<string | null>
  storageId: Ref<string | null>
}

let current: SessionContext | null = null

export function setSessionContext(next: SessionContext | null): void {
  current = next
}

export function getSessionContext(): SessionContext | null {
  return current
}
