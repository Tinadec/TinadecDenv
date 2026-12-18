'use strict'

const { contextBridge, ipcRenderer } = require('electron')

const daemonAvailable = process.env.DENV_DAEMON_AVAILABLE === 'true'
const daemonPort = process.env.DENV_DAEMON_PORT ?? '48740'

function subscribeChannel(channel, callback) {
  if (typeof callback !== 'function') return () => {}
  const listener = (_event, payload) => callback(payload)
  ipcRenderer.on(channel, listener)
  return () => ipcRenderer.removeListener(channel, listener)
}

const desktopBridge = Object.freeze({
  isDesktopClient: true,
  daemonAvailable,
  daemonUrl: daemonAvailable
    ? (process.env.DENV_DAEMON_URL ?? `http://127.0.0.1:${daemonPort}`)
    : '',
  officialUrl: process.env.DENV_OFFICIAL_URL ?? '',
  localToken: daemonAvailable ? (process.env.DENV_LOCAL_TOKEN ?? '') : '',
  platform: process.platform,
  appVersion: process.env.DENV_APP_VERSION ?? '',
  windowControls: Object.freeze({
    minimize: () => ipcRenderer.invoke('denv:window-minimize'),
    toggleMaximize: () => ipcRenderer.invoke('denv:window-toggle-maximize'),
    close: () => ipcRenderer.invoke('denv:window-close'),
    isMaximized: () => ipcRenderer.invoke('denv:window-is-maximized'),
    setTheme: (theme) => ipcRenderer.invoke('denv:set-titlebar-theme', theme),
  }),
  tray: Object.freeze({
    setCloseToTray: (enabled) => ipcRenderer.invoke('denv:set-close-to-tray', Boolean(enabled)),
    getState: () => ipcRenderer.invoke('denv:get-tray-state'),
  }),
  badge: Object.freeze({
    setUnread: (count, hasMention, flashFrame) =>
      ipcRenderer.invoke('denv:set-unread-badge', {
        count: Number(count) || 0,
        hasMention: Boolean(hasMention),
        flashFrame: Boolean(flashFrame),
      }),
  }),
  notifications: Object.freeze({
    show: (payload) =>
      ipcRenderer.invoke('denv:show-notification', {
        title: String(payload?.title ?? ''),
        body: String(payload?.body ?? ''),
        conversationId: payload?.conversationId ? String(payload.conversationId) : '',
        messageId: payload?.messageId ? String(payload.messageId) : '',
        silent: Boolean(payload?.silent),
      }),
    setMuted: (muted) => ipcRenderer.invoke('denv:set-notifications-muted', Boolean(muted)),
  }),
  shortcuts: Object.freeze({
    setGlobalToggle: (accelerator) =>
      ipcRenderer.invoke('denv:set-global-shortcut', String(accelerator ?? '')),
    getGlobalToggle: () => ipcRenderer.invoke('denv:get-global-shortcut'),
  }),
  updater: Object.freeze({
    getState: () => ipcRenderer.invoke('denv:updater-state'),
    checkForUpdates: () => ipcRenderer.invoke('denv:updater-check'),
    downloadUpdate: () => ipcRenderer.invoke('denv:updater-download'),
    cancelDownload: () => ipcRenderer.invoke('denv:updater-cancel'),
    installAndRestart: () => ipcRenderer.invoke('denv:updater-install'),
    onStatus: (callback) => subscribeChannel('denv:updater-status', callback),
  }),
  consumePendingDeepLink: () => ipcRenderer.invoke('denv:consume-deep-link'),
  onDeepLink: (callback) => subscribeChannel('denv:deep-link', callback),
  onNavigateTarget: (callback) => subscribeChannel('denv:navigate-target', callback),
})

contextBridge.exposeInMainWorld('denvDesktop', desktopBridge)
