import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { existsSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  app,
  BrowserWindow,
  globalShortcut,
  ipcMain,
  Menu,
  nativeImage,
  nativeTheme,
  Notification,
  shell,
  Tray,
} from 'electron'
import {
  buildUnreadBadgeSvgDataUrl,
  createDesktopShellServer,
  createIpcRateLimiter,
  createTrayLifecycleState,
  DENV_PROTOCOL_SCHEME,
  extractDeepLinkFromArgv,
  isAllowedNavigationUrl,
  isUpgradeSemver,
  parseDenvDeepLink,
  probeDaemonHealth,
  resolveDaemonBinaryPath,
  validateExternalHttpUrl,
  validateNavigateTargetPayload,
  validateNotificationPayload,
  validateShortcutAccelerator,
  validateUnreadBadgePayload,
} from './desktopSecurity.mjs'

const here = path.dirname(fileURLToPath(import.meta.url))
const DEFAULT_GLOBAL_SHORTCUT = 'CommandOrControl+Shift+D'

function resolveWebDistDir() {
  if (process.env.DENV_WEB_DIST_DIR && existsSync(process.env.DENV_WEB_DIST_DIR)) {
    return path.resolve(process.env.DENV_WEB_DIST_DIR)
  }
  const packagedWeb = path.join(process.resourcesPath ?? '', 'web')
  if (existsSync(packagedWeb)) return packagedWeb
  return path.resolve(here, '../../services/server/internal/webui/dist')
}

const distDir = resolveWebDistDir()
const daemonPort = Number(process.env.DENV_DAEMON_PORT ?? 48740)
const daemonUrl = `http://127.0.0.1:${daemonPort}`
const officialUrl = process.env.DENV_OFFICIAL_URL ?? ''
const localToken = process.env.DENV_LOCAL_TOKEN ?? randomBytes(24).toString('base64url')
const shellPort = Number(process.env.DENV_SHELL_PORT ?? 0)

let daemon = null
let daemonAvailable = false
let shellServer = null
let mainWindow = null
let tray = null
let allowedShellOrigin = ''
let pendingDeepLink = null
let notificationsMuted = false
let currentGlobalShortcut = ''
let lastUnreadState = { count: 0, hasMention: false }

const trayLifecycle = createTrayLifecycleState({ closeToTray: true })
const allowIpcCall = createIpcRateLimiter({ windowMs: 1000, maxCalls: 25 })

// Signed auto-updater state machine
let updaterModule = null
let activeCancelToken = null
let updaterState = {
  state: 'idle', // idle | checking | available | downloading | ready_to_install | error
  currentVersion: app.getVersion(),
  availableVersion: '',
  progressPct: 0,
  transferredBytes: 0,
  totalBytes: 0,
  releaseNotesUrl: '',
  error: '',
  skippedReason: '',
}

function updatePreloadEnv() {
  process.env.DENV_DAEMON_AVAILABLE = daemonAvailable ? 'true' : 'false'
  process.env.DENV_LOCAL_TOKEN = daemonAvailable ? localToken : ''
  process.env.DENV_DAEMON_PORT = String(daemonPort)
  process.env.DENV_DAEMON_URL = daemonAvailable ? daemonUrl : ''
  process.env.DENV_OFFICIAL_URL = officialUrl
  process.env.DENV_APP_VERSION = app.getVersion()
}

function getThemeColors(themeMode) {
  const isDark =
    themeMode === 'dark' || (themeMode !== 'light' && nativeTheme.shouldUseDarkColors)
  return {
    backgroundColor: isDark ? '#09090b' : '#ffffff',
    symbolColor: isDark ? '#fafafa' : '#18181b',
  }
}

function createTrayIconImage() {
  const svg =
    '<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32" viewBox="0 0 32 32">' +
    '<rect x="2" y="2" width="28" height="28" rx="8" fill="#18181b"/>' +
    '<circle cx="11.5" cy="16" r="4.2" fill="none" stroke="#fafafa" stroke-width="2.2"/>' +
    '<circle cx="20.5" cy="16" r="4.2" fill="none" stroke="#fafafa" stroke-width="2.2"/>' +
    '<line x1="15.7" y1="16" x2="16.3" y2="16" stroke="#fafafa" stroke-width="2.2"/>' +
    '</svg>'
  return nativeImage.createFromDataURL(`data:image/svg+xml;base64,${Buffer.from(svg, 'utf8').toString('base64')}`)
}

function emitUpdaterStatus(patch) {
  updaterState = { ...updaterState, ...patch }
  if (mainWindow && !mainWindow.isDestroyed() && !mainWindow.webContents.isLoading()) {
    mainWindow.webContents.send('denv:updater-status', updaterState)
  }
}

function emitNavigateTarget(rawTarget) {
  const validated = validateNavigateTargetPayload(rawTarget)
  if (!validated.ok) return false
  focusMainWindow()
  if (mainWindow && !mainWindow.isDestroyed()) {
    mainWindow.webContents.send('denv:navigate-target', {
      conversationId: validated.conversationId,
      messageId: validated.messageId,
    })
    return true
  }
  return false
}

async function initSignedUpdater() {
  if (!app.isPackaged) {
    updaterState = {
      ...updaterState,
      state: 'idle',
      skippedReason: 'unpackaged_dev',
    }
    return null
  }
  if (updaterModule) return updaterModule
  try {
    const mod = await import('electron-updater')
    const autoUpdater = mod.autoUpdater ?? mod.default?.autoUpdater
    if (!autoUpdater) return null
    autoUpdater.autoDownload = false
    autoUpdater.autoInstallOnAppQuit = false
    autoUpdater.allowDowngrade = false

    autoUpdater.on('checking-for-update', () => {
      emitUpdaterStatus({ state: 'checking', error: '', skippedReason: '' })
    })
    autoUpdater.on('update-available', (info) => {
      const candidate = String(info?.version ?? '')
      if (!isUpgradeSemver(candidate, app.getVersion())) {
        emitUpdaterStatus({
          state: 'idle',
          availableVersion: '',
          error: '',
          skippedReason: 'not_newer_semver',
        })
        return
      }
      emitUpdaterStatus({
        state: 'available',
        availableVersion: candidate,
        progressPct: 0,
        error: '',
      })
    })
    autoUpdater.on('update-not-available', () => {
      emitUpdaterStatus({ state: 'idle', availableVersion: '', progressPct: 0, error: '' })
    })
    autoUpdater.on('download-progress', (progress) => {
      emitUpdaterStatus({
        state: 'downloading',
        progressPct: Math.min(100, Math.max(0, Math.round(Number(progress?.percent ?? 0)))),
        transferredBytes: Number(progress?.transferred ?? 0),
        totalBytes: Number(progress?.total ?? 0),
      })
    })
    autoUpdater.on('update-downloaded', (info) => {
      activeCancelToken = null
      const candidate = String(info?.version ?? updaterState.availableVersion)
      if (!isUpgradeSemver(candidate, app.getVersion())) {
        emitUpdaterStatus({ state: 'error', error: 'Downloaded version failed semver check' })
        return
      }
      emitUpdaterStatus({
        state: 'ready_to_install',
        availableVersion: candidate,
        progressPct: 100,
        error: '',
      })
    })
    autoUpdater.on('error', (err) => {
      activeCancelToken = null
      emitUpdaterStatus({
        state: 'error',
        error: err instanceof Error ? err.message : String(err ?? 'Update failed'),
      })
    })

    updaterModule = { autoUpdater, CancellationToken: mod.CancellationToken }
    return updaterModule
  } catch (err) {
    emitUpdaterStatus({
      state: 'error',
      error: err instanceof Error ? err.message : 'Updater unavailable',
    })
    return null
  }
}

async function checkForSignedUpdates() {
  if (!app.isPackaged) {
    emitUpdaterStatus({ state: 'idle', skippedReason: 'unpackaged_dev', error: '' })
    return updaterState
  }
  const mod = await initSignedUpdater()
  if (!mod) return updaterState
  try {
    emitUpdaterStatus({ state: 'checking', error: '', skippedReason: '' })
    await mod.autoUpdater.checkForUpdates()
  } catch (err) {
    emitUpdaterStatus({
      state: 'error',
      error: err instanceof Error ? err.message : String(err),
    })
  }
  return updaterState
}

async function downloadSignedUpdate() {
  if (!app.isPackaged) {
    return { ...updaterState, skippedReason: 'unpackaged_dev' }
  }
  const mod = await initSignedUpdater()
  if (!mod) return updaterState
  if (updaterState.state !== 'available' && updaterState.state !== 'error') {
    return updaterState
  }
  try {
    activeCancelToken = mod.CancellationToken ? new mod.CancellationToken() : null
    emitUpdaterStatus({ state: 'downloading', progressPct: 0, error: '' })
    await mod.autoUpdater.downloadUpdate(activeCancelToken ?? undefined)
  } catch (err) {
    activeCancelToken = null
    emitUpdaterStatus({
      state: 'error',
      error: err instanceof Error ? err.message : String(err),
    })
  }
  return updaterState
}

function cancelSignedUpdateDownload() {
  if (activeCancelToken && typeof activeCancelToken.cancel === 'function') {
    try {
      activeCancelToken.cancel()
    } catch {
      // Ignore cancel errors
    }
    activeCancelToken = null
  }
  if (updaterState.state === 'downloading') {
    emitUpdaterStatus({
      state: updaterState.availableVersion ? 'available' : 'idle',
      progressPct: 0,
      error: '',
    })
  }
  return updaterState
}

function installSignedUpdateAndRestart() {
  if (!app.isPackaged || !updaterModule || updaterState.state !== 'ready_to_install') {
    return false
  }
  trayLifecycle.requestQuit()
  updaterModule.autoUpdater.quitAndInstall(false, true)
  return true
}

function applyUnreadBadge({ count, hasMention, flashFrame }) {
  lastUnreadState = { count, hasMention }
  if (process.platform === 'darwin') {
    try {
      app.setBadgeCount(count)
    } catch {
      // Ignore unsupported badge errors
    }
  } else if (process.platform === 'win32') {
    if (mainWindow && !mainWindow.isDestroyed()) {
      try {
        if (count > 0) {
          const icon = nativeImage.createFromDataURL(buildUnreadBadgeSvgDataUrl(count, hasMention))
          mainWindow.setOverlayIcon(icon, `${count} unread`)
        } else {
          mainWindow.setOverlayIcon(null, '')
        }
        if (flashFrame && hasMention && !mainWindow.isFocused()) {
          mainWindow.flashFrame(true)
        } else if (count === 0) {
          mainWindow.flashFrame(false)
        }
      } catch {
        // Ignore Windows overlay icon errors
      }
    }
  } else {
    try {
      app.setBadgeCount(count)
    } catch {
      // Linux desktop environments may not support badge count; degrade gracefully.
    }
  }
  if (tray && !tray.isDestroyed()) {
    tray.setToolTip(count > 0 ? `TinadecDenv (${count})` : 'TinadecDenv')
  }
  return true
}

function registerToggleShortcut(rawAccelerator) {
  const validated = validateShortcutAccelerator(rawAccelerator)
  if (!validated.ok) {
    return { ok: false, reason: validated.reason, accelerator: currentGlobalShortcut }
  }
  if (currentGlobalShortcut) {
    try {
      globalShortcut.unregister(currentGlobalShortcut)
    } catch {
      // Ignore unregister errors
    }
    currentGlobalShortcut = ''
  }
  if (!validated.accelerator) {
    return { ok: true, accelerator: '' }
  }
  try {
    const ok = globalShortcut.register(validated.accelerator, () => {
      if (!mainWindow || mainWindow.isDestroyed()) {
        void createWindow()
        return
      }
      if (mainWindow.isVisible() && mainWindow.isFocused()) {
        mainWindow.hide()
      } else {
        focusMainWindow()
      }
    })
    if (!ok) {
      return { ok: false, reason: 'registration_conflict', accelerator: '' }
    }
    currentGlobalShortcut = validated.accelerator
    return { ok: true, accelerator: currentGlobalShortcut }
  } catch {
    return { ok: false, reason: 'registration_failed', accelerator: '' }
  }
}

function rebuildTrayMenu() {
  if (!tray || tray.isDestroyed()) return
  const menu = Menu.buildFromTemplate([
    {
      label: mainWindow?.isVisible() ? '隐藏 TinadecDenv' : '显示 TinadecDenv',
      click: () => {
        if (!mainWindow || mainWindow.isDestroyed()) {
          void createWindow()
        } else if (mainWindow.isVisible()) {
          mainWindow.hide()
        } else {
          focusMainWindow()
        }
        rebuildTrayMenu()
      },
    },
    {
      label: '静音通知',
      type: 'checkbox',
      checked: notificationsMuted,
      click: (menuItem) => {
        notificationsMuted = Boolean(menuItem.checked)
      },
    },
    {
      label: '检查更新',
      click: () => {
        focusMainWindow()
        void checkForSignedUpdates()
      },
    },
    { type: 'separator' },
    {
      label: '退出 TinadecDenv',
      click: () => {
        trayLifecycle.requestQuit()
        app.quit()
      },
    },
  ])
  tray.setContextMenu(menu)
}

function initTray() {
  if (tray && !tray.isDestroyed()) return
  try {
    tray = new Tray(createTrayIconImage())
    tray.setToolTip('TinadecDenv')
    trayLifecycle.setTrayActive(true)
    tray.on('click', () => {
      if (!mainWindow || mainWindow.isDestroyed()) {
        void createWindow()
      } else if (mainWindow.isVisible() && mainWindow.isFocused()) {
        mainWindow.hide()
      } else {
        focusMainWindow()
      }
      rebuildTrayMenu()
    })
    rebuildTrayMenu()
  } catch {
    tray = null
    trayLifecycle.setTrayActive(false)
  }
}

async function startAndVerifyDaemon() {
  const daemonBin = resolveDaemonBinaryPath({
    platform: process.platform,
    appDir: here,
    resourcesPath: process.resourcesPath ?? '',
    envPath: process.env.DENV_DAEMON_BIN ?? '',
  })
  if (!daemonBin) {
    daemonAvailable = false
    updatePreloadEnv()
    return false
  }

  const dataDir = path.join(app.getPath('userData'), 'daemon')
  try {
    daemon = spawn(
      daemonBin,
      [
        '--headless',
        '--port',
        String(daemonPort),
        '--data-dir',
        dataDir,
        '--inbox-dir',
        path.join(dataDir, 'inbox'),
        '--discovery-dir',
        path.join(dataDir, 'discovery'),
        '--token',
        localToken,
      ],
      { stdio: 'ignore' },
    )
    daemon.on('exit', () => {
      daemon = null
      daemonAvailable = false
      updatePreloadEnv()
    })
    daemon.on('error', () => {
      daemon = null
      daemonAvailable = false
      updatePreloadEnv()
    })
  } catch {
    daemon = null
    daemonAvailable = false
    updatePreloadEnv()
    return false
  }

  for (let attempt = 0; attempt < 8; attempt += 1) {
    if (!daemon) break
    const healthy = await probeDaemonHealth(daemonUrl, localToken, 600)
    if (healthy) {
      daemonAvailable = true
      updatePreloadEnv()
      return true
    }
    await new Promise((r) => setTimeout(r, 200))
  }

  daemonAvailable = false
  updatePreloadEnv()
  return false
}

function proxyRequest(req, res) {
  const upstream = http.request(
    {
      host: '127.0.0.1',
      port: daemonPort,
      method: req.method,
      path: req.url,
      headers: { ...req.headers, host: `127.0.0.1:${daemonPort}` },
    },
    (upstreamRes) => {
      res.writeHead(upstreamRes.statusCode ?? 502, upstreamRes.headers)
      upstreamRes.pipe(res)
    },
  )
  upstream.on('error', (err) => {
    res.writeHead(502, { 'content-type': 'application/json; charset=utf-8' })
    res.end(JSON.stringify({ code: 'daemon_unreachable', message: `daemon unreachable: ${err.message}` }))
  })
  req.pipe(upstream)
}

function proxyUpgrade(req, socket, head) {
  const upstream = net.connect(daemonPort, '127.0.0.1', () => {
    const lines = [`${req.method} ${req.url} HTTP/${req.httpVersion}`]
    for (let i = 0; i < req.rawHeaders.length; i += 2) {
      lines.push(`${req.rawHeaders[i]}: ${req.rawHeaders[i + 1]}`)
    }
    upstream.write(`${lines.join('\r\n')}\r\n\r\n`)
    if (head.length > 0) upstream.write(head)
    socket.pipe(upstream)
    upstream.pipe(socket)
  })
  upstream.on('error', () => socket.destroy())
  socket.on('error', () => upstream.destroy())
}

function startShellServer() {
  shellServer = createDesktopShellServer({
    distDir,
    isDaemonAvailable: () => daemonAvailable,
    proxyRequest,
    proxyUpgrade,
  })
  return new Promise((resolve) => {
    shellServer.listen(shellPort, '127.0.0.1', () => {
      const address = shellServer.address()
      const boundPort = typeof address === 'object' && address !== null ? address.port : shellPort
      allowedShellOrigin = `http://127.0.0.1:${boundPort}`
      resolve(boundPort)
    })
  })
}

function focusMainWindow() {
  if (!mainWindow || mainWindow.isDestroyed()) return
  if (mainWindow.isMinimized()) mainWindow.restore()
  mainWindow.show()
  mainWindow.focus()
}

function dispatchDeepLink(rawUrl) {
  const parsed = parseDenvDeepLink(rawUrl)
  if (!parsed.ok) return
  pendingDeepLink = parsed
  focusMainWindow()
  if (mainWindow && !mainWindow.isDestroyed() && !mainWindow.webContents.isLoading()) {
    mainWindow.webContents.send('denv:deep-link', parsed)
  }
}

function isTrustedMainSender(event) {
  if (!mainWindow || mainWindow.isDestroyed()) return false
  if (event.sender !== mainWindow.webContents) return false
  return isAllowedNavigationUrl(event.senderFrame?.url ?? '', allowedShellOrigin)
}

function guardIpc(event, channel) {
  if (!isTrustedMainSender(event)) return false
  return allowIpcCall(channel)
}

function registerIpcHandlers() {
  ipcMain.handle('denv:window-minimize', (event) => {
    if (!guardIpc(event, 'window-minimize')) return false
    mainWindow?.minimize()
    return true
  })

  ipcMain.handle('denv:window-toggle-maximize', (event) => {
    if (!guardIpc(event, 'window-toggle-maximize')) return false
    if (!mainWindow) return false
    if (mainWindow.isMaximized()) mainWindow.unmaximize()
    else mainWindow.maximize()
    return mainWindow.isMaximized()
  })

  ipcMain.handle('denv:window-close', (event) => {
    if (!guardIpc(event, 'window-close')) return false
    mainWindow?.close()
    return true
  })

  ipcMain.handle('denv:window-is-maximized', (event) => {
    if (!guardIpc(event, 'window-is-maximized')) return false
    return Boolean(mainWindow?.isMaximized())
  })

  ipcMain.handle('denv:set-titlebar-theme', (event, themeMode) => {
    if (!guardIpc(event, 'set-titlebar-theme')) return false
    if (themeMode !== 'light' && themeMode !== 'dark' && themeMode !== 'system') return false
    const colors = getThemeColors(themeMode)
    mainWindow?.setBackgroundColor(colors.backgroundColor)
    if (process.platform !== 'darwin' && typeof mainWindow?.setTitleBarOverlay === 'function') {
      try {
        mainWindow.setTitleBarOverlay({
          color: '#00000000',
          symbolColor: colors.symbolColor,
          height: 36,
        })
      } catch {
        // Unsupported on older Linux desktop environments.
      }
    }
    if (lastUnreadState.count > 0) {
      applyUnreadBadge({ ...lastUnreadState, flashFrame: false })
    }
    return true
  })

  ipcMain.handle('denv:set-close-to-tray', (event, enabled) => {
    if (!guardIpc(event, 'set-close-to-tray')) return false
    if (typeof enabled !== 'boolean') return false
    trayLifecycle.setCloseToTray(enabled)
    return true
  })

  ipcMain.handle('denv:get-tray-state', (event) => {
    if (!guardIpc(event, 'get-tray-state')) return null
    return {
      closeToTray: trayLifecycle.closeToTrayEnabled,
      notificationsMuted,
      trayActive: Boolean(tray && !tray.isDestroyed()),
    }
  })

  ipcMain.handle('denv:set-unread-badge', (event, rawPayload) => {
    if (!guardIpc(event, 'set-unread-badge')) return false
    const validated = validateUnreadBadgePayload(rawPayload)
    if (!validated.ok) return false
    return applyUnreadBadge(validated)
  })

  ipcMain.handle('denv:set-notifications-muted', (event, muted) => {
    if (!guardIpc(event, 'set-notifications-muted')) return false
    if (typeof muted !== 'boolean') return false
    notificationsMuted = muted
    rebuildTrayMenu()
    return true
  })

  ipcMain.handle('denv:show-notification', (event, rawPayload) => {
    if (!guardIpc(event, 'show-notification')) return false
    if (notificationsMuted || !Notification.isSupported()) return false
    const validated = validateNotificationPayload(rawPayload)
    if (!validated.ok) return false
    if (mainWindow && !mainWindow.isDestroyed() && mainWindow.isFocused() && mainWindow.isVisible()) {
      return false
    }
    const notif = new Notification({
      title: validated.title,
      body: validated.body,
      silent: validated.silent,
    })
    notif.on('click', () => {
      if (validated.conversationId) {
        emitNavigateTarget({
          conversationId: validated.conversationId,
          messageId: validated.messageId,
        })
      } else {
        focusMainWindow()
      }
    })
    notif.show()
    return true
  })

  ipcMain.handle('denv:set-global-shortcut', (event, rawAccelerator) => {
    if (!guardIpc(event, 'set-global-shortcut')) {
      return { ok: false, reason: 'untrusted_sender', accelerator: '' }
    }
    return registerToggleShortcut(rawAccelerator)
  })

  ipcMain.handle('denv:get-global-shortcut', (event) => {
    if (!guardIpc(event, 'get-global-shortcut')) return ''
    return currentGlobalShortcut
  })

  ipcMain.handle('denv:updater-state', (event) => {
    if (!guardIpc(event, 'updater-state')) return null
    return updaterState
  })

  ipcMain.handle('denv:updater-check', async (event) => {
    if (!guardIpc(event, 'updater-check')) return null
    return checkForSignedUpdates()
  })

  ipcMain.handle('denv:updater-download', async (event) => {
    if (!guardIpc(event, 'updater-download')) return null
    return downloadSignedUpdate()
  })

  ipcMain.handle('denv:updater-cancel', (event) => {
    if (!guardIpc(event, 'updater-cancel')) return null
    return cancelSignedUpdateDownload()
  })

  ipcMain.handle('denv:updater-install', (event) => {
    if (!guardIpc(event, 'updater-install')) return false
    return installSignedUpdateAndRestart()
  })

  ipcMain.handle('denv:consume-deep-link', (event) => {
    if (!guardIpc(event, 'consume-deep-link')) return null
    const next = pendingDeepLink
    pendingDeepLink = null
    return next
  })
}

function registerProtocolClient() {
  try {
    if (process.defaultApp && process.argv.length >= 2) {
      app.setAsDefaultProtocolClient(DENV_PROTOCOL_SCHEME, process.execPath, [
        path.resolve(process.argv[1]),
      ])
    } else {
      app.setAsDefaultProtocolClient(DENV_PROTOCOL_SCHEME)
    }
  } catch {
    // Non-fatal in sandboxed / non-installed dev runs.
  }
}

function teardownDesktopServices() {
  cancelSignedUpdateDownload()
  try {
    globalShortcut.unregisterAll()
  } catch {
    // Ignore
  }
  currentGlobalShortcut = ''
  if (tray && !tray.isDestroyed()) {
    try {
      tray.destroy()
    } catch {
      // Ignore
    }
    tray = null
  }
  trayLifecycle.setTrayActive(false)
  if (updaterModule?.autoUpdater) {
    try {
      updaterModule.autoUpdater.removeAllListeners()
    } catch {
      // Ignore
    }
  }
  daemon?.kill()
  daemon = null
  shellServer?.close()
  shellServer = null
}

async function createWindow() {
  const port = await startShellServer()
  const colors = getThemeColors()

  mainWindow = new BrowserWindow({
    width: 1280,
    height: 800,
    minWidth: 960,
    minHeight: 600,
    show: false,
    autoHideMenuBar: true,
    backgroundColor: colors.backgroundColor,
    titleBarStyle: 'hidden',
    ...(process.platform === 'darwin'
      ? { trafficLightPosition: { x: 14, y: 12 } }
      : {
          titleBarOverlay: {
            color: '#00000000',
            symbolColor: colors.symbolColor,
            height: 36,
          },
        }),
    webPreferences: {
      preload: path.join(here, 'preload.cjs'),
      sandbox: true,
      contextIsolation: true,
      nodeIntegration: false,
      webSecurity: true,
    },
  })

  mainWindow.once('ready-to-show', () => {
    mainWindow?.show()
  })

  mainWindow.on('focus', () => {
    if (process.platform === 'win32') {
      mainWindow?.flashFrame(false)
    }
    rebuildTrayMenu()
  })

  mainWindow.on('show', () => rebuildTrayMenu())
  mainWindow.on('hide', () => rebuildTrayMenu())

  // Separate close-to-tray from real application quit (Codex P0 #4)
  mainWindow.on('close', (event) => {
    if (trayLifecycle.shouldHideInsteadOfClose()) {
      event.preventDefault()
      mainWindow?.hide()
      rebuildTrayMenu()
    }
  })

  // Navigation lock: allow ONLY the local static shell origin
  mainWindow.webContents.on('will-navigate', (event, targetUrl) => {
    if (!isAllowedNavigationUrl(targetUrl, allowedShellOrigin)) {
      event.preventDefault()
    }
  })

  // External link allowlist: allow ONLY validated credential-free http(s)://
  mainWindow.webContents.setWindowOpenHandler(({ url }) => {
    const validated = validateExternalHttpUrl(url)
    if (validated.ok) {
      void shell.openExternal(validated.url)
    }
    return { action: 'deny' }
  })

  mainWindow.on('closed', () => {
    if (process.platform === 'win32') {
      lastUnreadState = { count: 0, hasMention: false }
    }
    mainWindow = null
  })

  await mainWindow.loadURL(`http://127.0.0.1:${port}/`)
  if (pendingDeepLink && mainWindow && !mainWindow.isDestroyed()) {
    mainWindow.webContents.send('denv:deep-link', pendingDeepLink)
  }
}

// Single-instance lock (Windows / Linux / macOS)
const gotSingleInstanceLock = app.requestSingleInstanceLock()
if (!gotSingleInstanceLock) {
  app.quit()
} else {
  const bootDeepLink = extractDeepLinkFromArgv(process.argv)
  if (bootDeepLink) {
    const parsed = parseDenvDeepLink(bootDeepLink)
    if (parsed.ok) pendingDeepLink = parsed
  }

  app.on('second-instance', (_event, commandLine) => {
    const link = extractDeepLinkFromArgv(commandLine)
    if (link) {
      dispatchDeepLink(link)
    } else {
      focusMainWindow()
    }
  })

  app.on('open-url', (event, rawUrl) => {
    event.preventDefault()
    dispatchDeepLink(rawUrl)
  })

  app.whenReady().then(async () => {
    registerProtocolClient()
    registerIpcHandlers()
    await startAndVerifyDaemon()
    initTray()
    registerToggleShortcut(DEFAULT_GLOBAL_SHORTCUT)
    await createWindow()

    app.on('activate', () => {
      if (BrowserWindow.getAllWindows().length === 0) void createWindow()
      else focusMainWindow()
    })
  })

  app.on('window-all-closed', () => {
    if (trayLifecycle.shouldQuitOnAllWindowsClosed(process.platform)) {
      app.quit()
    }
  })

  app.on('before-quit', () => {
    trayLifecycle.requestQuit()
    teardownDesktopServices()
  })
}
