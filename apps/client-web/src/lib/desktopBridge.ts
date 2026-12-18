import { ref } from 'vue'
import {
  getDesktopBridge,
  isDesktopClient,
  type DesktopNavigateTargetPayload,
  type DesktopUpdaterStatusPayload,
} from './client'
import { applyDesktopUpdaterStatus } from './updateReminder'

/**
 * Typed Renderer Bridge to Hardened Electron Desktop Shell (`apps/client-web` Pillar 2).
 *
 * Gracefully no-ops in plain browser (`web_hosted`) mode so every caller can invoke
 * badge updates, native OS notifications, tray preferences, global shortcuts, and
 * signed updater actions without desktop guards scattered across components.
 */

export const desktopCloseToTray = ref(true)
export const desktopGlobalShortcut = ref('CommandOrControl+Shift+D')
export const desktopShortcutNotice = ref<string | null>(null)

export async function syncDesktopUnreadBadge(
  count: number,
  hasMention = false,
  flashFrame = false,
): Promise<boolean> {
  const bridge = getDesktopBridge()
  if (!bridge?.badge?.setUnread) return false
  try {
    return await bridge.badge.setUnread(Math.max(0, Math.floor(count)), hasMention, flashFrame)
  } catch {
    return false
  }
}

export async function showDesktopNotification(payload: {
  title: string
  body: string
  conversationId?: string
  messageId?: string
  silent?: boolean
}): Promise<boolean> {
  const bridge = getDesktopBridge()
  if (bridge?.notifications?.show) {
    try {
      return await bridge.notifications.show(payload)
    } catch {
      return false
    }
  }
  // Browser Notification API fallback when unfocused in web_hosted mode
  if (
    typeof Notification !== 'undefined' &&
    Notification.permission === 'granted' &&
    typeof document !== 'undefined' &&
    document.visibilityState === 'hidden'
  ) {
    try {
      new Notification(payload.title, { body: payload.body, silent: payload.silent })
      return true
    } catch {
      return false
    }
  }
  return false
}

export async function setDesktopCloseToTrayPref(enabled: boolean): Promise<boolean> {
  desktopCloseToTray.value = enabled
  const bridge = getDesktopBridge()
  if (!bridge?.tray?.setCloseToTray) return false
  try {
    return await bridge.tray.setCloseToTray(enabled)
  } catch {
    return false
  }
}

export async function setDesktopGlobalShortcutPref(accelerator: string): Promise<{
  ok: boolean
  reason?: string
  accelerator: string
}> {
  const bridge = getDesktopBridge()
  if (!bridge?.shortcuts?.setGlobalToggle) {
    desktopGlobalShortcut.value = accelerator
    return { ok: true, accelerator }
  }
  try {
    const res = await bridge.shortcuts.setGlobalToggle(accelerator)
    if (res.ok) {
      desktopGlobalShortcut.value = res.accelerator
      desktopShortcutNotice.value = null
    } else {
      desktopShortcutNotice.value =
        res.reason === 'registration_conflict'
          ? '全局快捷键已被其他应用占用，保留页面内快捷键不受影响'
          : `快捷键设置无效 (${res.reason ?? 'error'})`
    }
    return res
  } catch {
    return { ok: false, reason: 'ipc_error', accelerator: desktopGlobalShortcut.value }
  }
}

export async function checkDesktopUpdates(): Promise<DesktopUpdaterStatusPayload | null> {
  const bridge = getDesktopBridge()
  if (!bridge?.updater?.checkForUpdates) return null
  const res = await bridge.updater.checkForUpdates().catch(() => null)
  if (res) applyDesktopUpdaterStatus(res)
  return res
}

export async function downloadDesktopUpdate(): Promise<DesktopUpdaterStatusPayload | null> {
  const bridge = getDesktopBridge()
  if (!bridge?.updater?.downloadUpdate) return null
  const res = await bridge.updater.downloadUpdate().catch(() => null)
  if (res) applyDesktopUpdaterStatus(res)
  return res
}

export async function cancelDesktopUpdateDownload(): Promise<DesktopUpdaterStatusPayload | null> {
  const bridge = getDesktopBridge()
  if (!bridge?.updater?.cancelDownload) return null
  const res = await bridge.updater.cancelDownload().catch(() => null)
  if (res) applyDesktopUpdaterStatus(res)
  return res
}

export async function installDesktopUpdateAndRestart(): Promise<boolean> {
  const bridge = getDesktopBridge()
  if (!bridge?.updater?.installAndRestart) return false
  return bridge.updater.installAndRestart().catch(() => false)
}

export function bindDesktopBridgeListeners(opts: {
  onNavigateTarget: (payload: DesktopNavigateTargetPayload) => void
}): () => void {
  if (!isDesktopClient()) return () => {}
  const bridge = getDesktopBridge()
  const unsubs: Array<() => void> = []

  if (bridge?.onNavigateTarget) {
    unsubs.push(bridge.onNavigateTarget(opts.onNavigateTarget))
  }
  if (bridge?.updater?.onStatus) {
    unsubs.push(bridge.updater.onStatus((status) => applyDesktopUpdaterStatus(status)))
  }
  if (bridge?.updater?.getState) {
    void bridge.updater
      .getState()
      .then((status) => {
        if (status) applyDesktopUpdaterStatus(status)
      })
      .catch(() => {})
  }
  if (bridge?.tray?.getState) {
    void bridge.tray
      .getState()
      .then((st) => {
        if (st) desktopCloseToTray.value = st.closeToTray
      })
      .catch(() => {})
  }
  if (bridge?.shortcuts?.getGlobalToggle) {
    void bridge.shortcuts
      .getGlobalToggle()
      .then((acc) => {
        if (typeof acc === 'string') desktopGlobalShortcut.value = acc
      })
      .catch(() => {})
  }

  return () => {
    for (const fn of unsubs) {
      try {
        fn()
      } catch {
        // Ignore
      }
    }
  }
}
