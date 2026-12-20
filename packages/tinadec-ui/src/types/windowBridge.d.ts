// The subset of the optional `window.tinadec` host bridge the ported composables
// call. A host that ships its own preload augments `TinadecUiWindowBridge`
// instead of redeclaring `Window.tinadec`, so the two declarations merge.

export interface TinadecUiWindowBridge {
  detachPanel?: (
    tabId: string,
    type: string,
    title: string,
    state: Record<string, unknown>,
  ) => Promise<{ windowId: number; tabId: string } | null>
  focusPanelWindow?: (windowId: number) => void
  getCursorScreen?: () => Promise<{ x: number; y: number }>
  getMainBounds?: () => Promise<{ x: number; y: number; width: number; height: number } | null>
  onPanelReattach?: (
    callback: (data: {
      tabId: string
      type: string
      title: string
      state: Record<string, unknown>
    }) => void,
  ) => () => void
  onPanelClosed?: (
    callback: (data: {
      windowId: number
      tabId: string
      type: string
      title: string
      state: Record<string, unknown>
    }) => void,
  ) => () => void
}

declare global {
  interface Window {
    tinadec?: TinadecUiWindowBridge
  }
}

export {}
