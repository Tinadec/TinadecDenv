import type { AdapterEvent } from '@denv/ui-core/adapter'

/**
 * Observation surface the live e2e suite reads. f31/f33 assert against
 * window.__state rather than the DOM because worker faults (bad_magic,
 * truncated_frame, missing_framework) never reach a visible element.
 */
export interface DenvProbeState {
  workerReady: boolean
  workerEvents: AdapterEvent[]
  workerErrors: Array<{ code: string; message?: string }>
  channelMeta: { id: string } | null
}

declare global {
  interface Window {
    __state?: DenvProbeState
  }
}

const state: DenvProbeState = {
  workerReady: false,
  workerEvents: [],
  workerErrors: [],
  channelMeta: null,
}

export function installProbe(): DenvProbeState {
  window.__state = state
  return state
}

export function recordEvent(event: AdapterEvent): void {
  state.workerEvents.push(event)
  if (event.type === 'worker.ready') state.workerReady = true
  if (event.type === 'worker.error' && typeof event.code === 'string') {
    state.workerErrors.push({
      code: event.code,
      message: typeof event.message === 'string' ? event.message : undefined,
    })
  }
}

export function recordError(code: string, message?: string): void {
  state.workerErrors.push({ code, message })
}

export function setChannelMeta(channelId: string | null): void {
  state.channelMeta = channelId === null ? null : { id: channelId }
}
