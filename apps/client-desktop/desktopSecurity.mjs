import { createReadStream, existsSync, lstatSync, realpathSync, statSync } from 'node:fs'
import http from 'node:http'
import path from 'node:path'

export const DENV_PROTOCOL_SCHEME = 'tinadec-denv'
export const ALLOWED_DEEP_LINK_ACTIONS = new Set(['open', 'channel', 'invite'])
export const BACKEND_ROUTE_PREFIXES = ['/api', '/auth', '/local', '/ws']

export const MIME_TYPES = Object.freeze({
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.wasm': 'application/wasm',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.webp': 'image/webp',
  '.gif': 'image/gif',
  '.woff2': 'font/woff2',
  '.ico': 'image/x-icon',
  '.map': 'application/json; charset=utf-8',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
})

/**
 * Strict Content-Security-Policy for the standalone desktop shell.
 * Intentionally does NOT enable global COOP/COEP headers so remote avatars,
 * images, and cross-origin self-host REST/WS endpoints are never broken.
 */
export function buildDesktopCspHeader() {
  return [
    "default-src 'self'",
    "script-src 'self' 'wasm-unsafe-eval'",
    "style-src 'self' 'unsafe-inline'",
    "img-src 'self' data: blob: http: https:",
    "font-src 'self' data:",
    "media-src 'self' blob: http: https:",
    "connect-src 'self' http: https: ws: wss:",
    "worker-src 'self' blob:",
    "object-src 'none'",
    "base-uri 'self'",
    "form-action 'self'",
    "frame-ancestors 'none'",
  ].join('; ')
}

const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f]/
const SAFE_ID_RE = /^[A-Za-z0-9._:/-]{1,128}$/
const ALLOWED_SHORTCUT_MODIFIERS = new Set([
  'CommandOrControl',
  'CmdOrCtrl',
  'Control',
  'Ctrl',
  'Alt',
  'Shift',
  'Super',
  'Meta',
  'Command',
  'Cmd',
])
const SAFE_SHORTCUT_KEY_RE = /^([A-Z0-9]|F([1-9]|1[0-2])|Space|Tab|Up|Down|Left|Right)$/i
const FORBIDDEN_ACCELERATORS = new Set([
  'alt+f4',
  'commandorcontrol+q',
  'cmdorctrl+q',
  'command+q',
  'control+q',
  'ctrl+q',
  'commandorcontrol+w',
  'cmdorctrl+w',
  'command+w',
  'control+w',
  'ctrl+w',
])

export function createIpcRateLimiter({ windowMs = 1000, maxCalls = 20 } = {}) {
  const buckets = new Map()
  return function allow(channel, now = Date.now()) {
    const key = String(channel || 'default')
    const list = buckets.get(key) ?? []
    const cutoff = now - windowMs
    const active = list.filter((ts) => ts > cutoff)
    if (active.length >= maxCalls) {
      buckets.set(key, active)
      return false
    }
    active.push(now)
    buckets.set(key, active)
    return true
  }
}

export function validateUnreadBadgePayload(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, reason: 'invalid_payload' }
  }
  const count = Number(raw.count ?? 0)
  if (!Number.isInteger(count) || count < 0 || count > 99999) {
    return { ok: false, reason: 'invalid_count' }
  }
  return {
    ok: true,
    count,
    hasMention: Boolean(raw.hasMention),
    flashFrame: Boolean(raw.flashFrame),
  }
}

export function validateNavigateTargetPayload(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, reason: 'invalid_payload' }
  }
  const conversationId = typeof raw.conversationId === 'string' ? raw.conversationId.trim() : ''
  const messageId = typeof raw.messageId === 'string' ? raw.messageId.trim() : ''
  if (!conversationId || !SAFE_ID_RE.test(conversationId)) {
    return { ok: false, reason: 'invalid_conversation_id' }
  }
  if (messageId && !SAFE_ID_RE.test(messageId)) {
    return { ok: false, reason: 'invalid_message_id' }
  }
  return { ok: true, conversationId, messageId }
}

export function validateNotificationPayload(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, reason: 'invalid_payload' }
  }
  if (typeof raw.title !== 'string' || typeof raw.body !== 'string') {
    return { ok: false, reason: 'invalid_text' }
  }
  const title = raw.title.replace(CONTROL_CHAR_RE, ' ').replace(/\s+/g, ' ').trim().slice(0, 120)
  const body = raw.body.replace(CONTROL_CHAR_RE, ' ').replace(/\s+/g, ' ').trim().slice(0, 500)
  if (!title) return { ok: false, reason: 'empty_title' }

  let conversationId = ''
  let messageId = ''
  if (raw.conversationId !== undefined && raw.conversationId !== null && String(raw.conversationId).trim() !== '') {
    const target = validateNavigateTargetPayload({
      conversationId: raw.conversationId,
      messageId: raw.messageId,
    })
    if (!target.ok) return target
    conversationId = target.conversationId
    messageId = target.messageId
  }
  return {
    ok: true,
    title,
    body,
    conversationId,
    messageId,
    silent: Boolean(raw.silent),
  }
}

export function validateShortcutAccelerator(raw) {
  if (typeof raw !== 'string') return { ok: false, reason: 'invalid_type' }
  const trimmed = raw.trim()
  if (!trimmed) return { ok: true, accelerator: '' }
  if (trimmed.length > 48 || CONTROL_CHAR_RE.test(trimmed)) {
    return { ok: false, reason: 'invalid_length' }
  }
  if (FORBIDDEN_ACCELERATORS.has(trimmed.toLowerCase())) {
    return { ok: false, reason: 'forbidden_system_shortcut' }
  }
  const parts = trimmed.split('+').map((p) => p.trim()).filter(Boolean)
  if (parts.length < 2 || parts.length > 4) {
    return { ok: false, reason: 'modifier_required' }
  }
  const key = parts[parts.length - 1]
  const mods = parts.slice(0, -1)
  if (!mods.every((m) => ALLOWED_SHORTCUT_MODIFIERS.has(m))) {
    return { ok: false, reason: 'invalid_modifier' }
  }
  if (!SAFE_SHORTCUT_KEY_RE.test(key)) {
    return { ok: false, reason: 'invalid_key' }
  }
  return { ok: true, accelerator: [...mods, key.toUpperCase()].join('+') }
}

function parseSemverTuple(raw) {
  if (typeof raw !== 'string') return null
  const clean = raw.trim().replace(/^v/i, '')
  const m = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(clean)
  if (!m) return null
  return {
    major: Number(m[1]),
    minor: Number(m[2]),
    patch: Number(m[3]),
    prerelease: m[4] ? m[4].split('.') : [],
  }
}

export function compareSemver(a, b) {
  const pa = parseSemverTuple(a)
  const pb = parseSemverTuple(b)
  if (!pa || !pb) return null
  if (pa.major !== pb.major) return pa.major > pb.major ? 1 : -1
  if (pa.minor !== pb.minor) return pa.minor > pb.minor ? 1 : -1
  if (pa.patch !== pb.patch) return pa.patch > pb.patch ? 1 : -1
  if (pa.prerelease.length === 0 && pb.prerelease.length === 0) return 0
  if (pa.prerelease.length === 0) return 1
  if (pb.prerelease.length === 0) return -1
  const len = Math.max(pa.prerelease.length, pb.prerelease.length)
  for (let i = 0; i < len; i += 1) {
    const sa = pa.prerelease[i]
    const sb = pb.prerelease[i]
    if (sa === undefined) return -1
    if (sb === undefined) return 1
    if (sa === sb) continue
    const na = /^\d+$/.test(sa) ? Number(sa) : null
    const nb = /^\d+$/.test(sb) ? Number(sb) : null
    if (na !== null && nb !== null) return na > nb ? 1 : -1
    if (na !== null) return -1
    if (nb !== null) return 1
    return sa > sb ? 1 : -1
  }
  return 0
}

export function isUpgradeSemver(candidateVersion, currentVersion) {
  const cmp = compareSemver(candidateVersion, currentVersion)
  return cmp !== null && cmp > 0
}

export function buildUnreadBadgeSvgDataUrl(count, hasMention = false) {
  const label = count > 99 ? '99+' : String(Math.max(0, Math.floor(count)))
  const bg = hasMention ? '#dc2626' : '#18181b'
  const fontSize = label.length >= 3 ? 11 : label.length === 2 ? 14 : 16
  const svg =
    `<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32" viewBox="0 0 32 32">` +
    `<circle cx="16" cy="16" r="15" fill="${bg}" stroke="#ffffff" stroke-width="2"/>` +
    `<text x="16" y="21" text-anchor="middle" font-family="system-ui,sans-serif" font-weight="700" font-size="${fontSize}" fill="#ffffff">${label}</text>` +
    `</svg>`
  return `data:image/svg+xml;base64,${Buffer.from(svg, 'utf8').toString('base64')}`
}

export function createTrayLifecycleState({ closeToTray = true } = {}) {
  let isQuitting = false
  let closeToTrayEnabled = Boolean(closeToTray)
  let trayActive = false
  return {
    get isQuitting() {
      return isQuitting
    },
    get closeToTrayEnabled() {
      return closeToTrayEnabled
    },
    setCloseToTray(enabled) {
      closeToTrayEnabled = Boolean(enabled)
    },
    setTrayActive(active) {
      trayActive = Boolean(active)
    },
    requestQuit() {
      isQuitting = true
    },
    shouldHideInsteadOfClose() {
      return !isQuitting && closeToTrayEnabled && trayActive
    },
    shouldQuitOnAllWindowsClosed(platform = process.platform) {
      if (isQuitting) return true
      if (closeToTrayEnabled && trayActive) return false
      return platform !== 'darwin'
    },
  }
}

/**
 * Validates that an external URL is strictly a credential-free http:// or https:// URL.
 * Rejects javascript:, file:, data:, vbscript:, embedded credentials, control chars,
 * illegal/empty hostnames, and oversized strings.
 */
export function validateExternalHttpUrl(rawUrl, maxLength = 2048) {
  if (typeof rawUrl !== 'string') return { ok: false, reason: 'invalid_type' }
  const trimmed = rawUrl.trim()
  if (!trimmed || trimmed.length > maxLength) return { ok: false, reason: 'invalid_length' }
  if (CONTROL_CHAR_RE.test(trimmed)) return { ok: false, reason: 'control_chars' }

  let parsed
  try {
    parsed = new URL(trimmed)
  } catch {
    return { ok: false, reason: 'malformed_url' }
  }

  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    return { ok: false, reason: 'unsupported_scheme' }
  }
  if (parsed.username !== '' || parsed.password !== '') {
    return { ok: false, reason: 'credentials_forbidden' }
  }
  if (!parsed.hostname || CONTROL_CHAR_RE.test(parsed.hostname)) {
    return { ok: false, reason: 'invalid_host' }
  }
  return { ok: true, url: parsed.toString(), origin: parsed.origin }
}

/**
 * Validates and parses a `tinadec-denv://` deep link into a structured payload.
 * Strictly allows ONLY `open`, `channel`, and `invite` actions and never passes
 * raw strings to a shell or OS command.
 */
export function parseDenvDeepLink(rawUrl) {
  if (typeof rawUrl !== 'string') return { ok: false, reason: 'invalid_type' }
  const trimmed = rawUrl.trim()
  if (!trimmed || trimmed.length > 2048) return { ok: false, reason: 'invalid_length' }
  if (CONTROL_CHAR_RE.test(trimmed)) return { ok: false, reason: 'control_chars' }

  let parsed
  try {
    parsed = new URL(trimmed)
  } catch {
    return { ok: false, reason: 'malformed_url' }
  }

  if (parsed.protocol !== `${DENV_PROTOCOL_SCHEME}:`) {
    return { ok: false, reason: 'unsupported_scheme' }
  }
  if (parsed.username !== '' || parsed.password !== '') {
    return { ok: false, reason: 'credentials_forbidden' }
  }

  const hostAction = (parsed.hostname || '').toLowerCase()
  const pathSegments = parsed.pathname
    .split('/')
    .map((s) => s.trim())
    .filter(Boolean)
  const action = hostAction || (pathSegments[0] ?? '').toLowerCase()
  if (!ALLOWED_DEEP_LINK_ACTIONS.has(action)) {
    return { ok: false, reason: 'unsupported_action' }
  }

  let serverUrl = ''
  const rawServer = parsed.searchParams.get('server')
  if (rawServer !== null && rawServer.trim() !== '') {
    const validated = validateExternalHttpUrl(rawServer, 512)
    if (!validated.ok) {
      return { ok: false, reason: `invalid_server_${validated.reason}` }
    }
    serverUrl = validated.origin
  } else if (action === 'channel') {
    return { ok: false, reason: 'missing_server' }
  }

  const spaceId = (parsed.searchParams.get('space') ?? '').trim()
  const channelId = (parsed.searchParams.get('channel') ?? '').trim()
  let inviteCode = (parsed.searchParams.get('code') ?? '').trim()
  if (!inviteCode && action === 'invite') {
    const seg = hostAction === 'invite' ? pathSegments[0] : pathSegments[1]
    if (seg) inviteCode = decodeURIComponent(seg).trim()
  }

  for (const [label, val] of [
    ['space', spaceId],
    ['channel', channelId],
    ['code', inviteCode],
  ]) {
    if (val && !SAFE_ID_RE.test(val)) {
      return { ok: false, reason: `invalid_${label}` }
    }
  }

  if (action === 'invite' && !inviteCode) {
    return { ok: false, reason: 'missing_invite_code' }
  }

  return {
    ok: true,
    action,
    serverUrl,
    spaceId,
    channelId,
    inviteCode,
  }
}

export function extractDeepLinkFromArgv(argv = []) {
  for (const arg of argv) {
    if (typeof arg === 'string' && arg.trim().toLowerCase().startsWith(`${DENV_PROTOCOL_SCHEME}://`)) {
      return arg.trim()
    }
  }
  return null
}

/**
 * Checks whether a navigation target URL is strictly the local desktop static origin.
 */
export function isAllowedNavigationUrl(targetUrl, allowedOrigin) {
  if (typeof targetUrl !== 'string' || typeof allowedOrigin !== 'string' || !allowedOrigin) {
    return false
  }
  try {
    const parsedTarget = new URL(targetUrl)
    const parsedAllowed = new URL(allowedOrigin)
    return parsedTarget.origin === parsedAllowed.origin
  } catch {
    return false
  }
}

export function isBackendRoutePath(rawUrl) {
  if (typeof rawUrl !== 'string') return false
  let pathname = rawUrl
  try {
    pathname = new URL(rawUrl, 'http://127.0.0.1').pathname
  } catch {
    pathname = rawUrl.split('?')[0] ?? rawUrl
  }
  return BACKEND_ROUTE_PREFIXES.some(
    (prefix) => pathname === prefix || pathname.startsWith(`${prefix}/`),
  )
}

/**
 * Cross-platform daemon binary name & discovery.
 * NEVER hardcodes `.exe` on macOS or Linux.
 */
export function getDaemonBinaryName(platform = process.platform) {
  return platform === 'win32' ? 'denv-clientd.exe' : 'denv-clientd'
}

export function resolveDaemonBinaryPath({
  platform = process.platform,
  appDir,
  resourcesPath = '',
  envPath = '',
  exists = existsSync,
} = {}) {
  const binName = getDaemonBinaryName(platform)
  const candidates = []
  if (envPath && typeof envPath === 'string' && envPath.trim()) {
    candidates.push(path.resolve(envPath.trim()))
  }
  if (resourcesPath && typeof resourcesPath === 'string') {
    candidates.push(path.join(resourcesPath, 'daemon', binName))
  }
  if (appDir && typeof appDir === 'string') {
    candidates.push(path.join(appDir, 'resources', 'daemon', binName))
  }
  for (const candidate of candidates) {
    if (exists(candidate)) return candidate
  }
  return null
}

/**
 * Resolves a request pathname inside `distDir` using `path.relative()` AND
 * `fs.realpathSync()` containment so sibling-prefix paths (`dist-evil`) and
 * symlink escapes are strictly blocked.
 */
export function resolveContainedStaticFile(distDir, requestUrl) {
  if (!distDir || !existsSync(distDir)) {
    return { status: 404, filePath: null, reason: 'dist_missing' }
  }

  let realRoot
  try {
    realRoot = realpathSync(distDir)
  } catch {
    return { status: 404, filePath: null, reason: 'dist_missing' }
  }

  const rawPath = String(requestUrl ?? '/').split(/[?#]/, 1)[0] ?? '/'
  let decodedRaw
  try {
    decodedRaw = decodeURIComponent(rawPath)
  } catch {
    return { status: 400, filePath: null, reason: 'malformed_path' }
  }

  if (decodedRaw.includes('\0') || decodedRaw.includes('\\')) {
    return { status: 403, filePath: null, reason: 'invalid_path' }
  }
  if (decodedRaw.split('/').some((seg) => seg === '..')) {
    return { status: 403, filePath: null, reason: 'path_traversal' }
  }

  const trimmed = decodedRaw.replace(/^\/+/, '')
  const candidate = path.resolve(realRoot, trimmed === '' ? 'index.html' : trimmed)

  const rel = path.relative(realRoot, candidate)
  if (rel.startsWith('..') || path.isAbsolute(rel)) {
    return { status: 403, filePath: null, reason: 'path_traversal' }
  }

  // Reject any symlink segment along the relative path before resolving
  const segments = rel.split(path.sep).filter(Boolean)
  let walk = realRoot
  for (const seg of segments) {
    walk = path.join(walk, seg)
    if (!existsSync(walk)) break
    try {
      if (lstatSync(walk).isSymbolicLink()) {
        return { status: 403, filePath: null, reason: 'symlink_forbidden' }
      }
    } catch {
      return { status: 403, filePath: null, reason: 'stat_failed' }
    }
  }

  let finalPath = candidate
  if (!existsSync(finalPath) || statSync(finalPath).isDirectory()) {
    // Unknown non-API client routes fall back to SPA index.html
    finalPath = path.join(realRoot, 'index.html')
  }

  if (!existsSync(finalPath)) {
    return { status: 404, filePath: null, reason: 'entry_missing' }
  }

  let realTarget
  try {
    realTarget = realpathSync(finalPath)
  } catch {
    return { status: 403, filePath: null, reason: 'realpath_failed' }
  }

  const realRel = path.relative(realRoot, realTarget)
  if (realRel.startsWith('..') || path.isAbsolute(realRel)) {
    return { status: 403, filePath: null, reason: 'symlink_escape' }
  }

  return { status: 200, filePath: realTarget, reason: 'ok' }
}

/**
 * Probes local `denv-clientd` health endpoint before advertising `daemonAvailable: true`.
 */
export async function probeDaemonHealth(daemonUrl, token, timeoutMs = 1500, fetchImpl = globalThis.fetch) {
  if (!daemonUrl || typeof fetchImpl !== 'function') return false
  const cleanBase = daemonUrl.replace(/\/+$/, '')
  const endpoints = ['/local/health', '/api/v1/health']
  for (const ep of endpoints) {
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), timeoutMs)
    try {
      const res = await fetchImpl(`${cleanBase}${ep}`, {
        method: 'GET',
        headers: {
          Accept: 'application/json',
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
        },
        signal: controller.signal,
      })
      if (res.ok) return true
    } catch {
      // Try next candidate
    } finally {
      clearTimeout(timer)
    }
  }
  return false
}

/**
 * Creates the hardened loopback-only static + optional daemon proxy server.
 * When `isDaemonAvailable()` is false, `/api/*`, `/auth/*`, `/local/*`, and `/ws/*`
 * return explicit JSON 503/404 (NEVER HTML!) and WS upgrades close cleanly.
 */
export function createDesktopShellServer({
  distDir,
  isDaemonAvailable,
  proxyRequest,
  proxyUpgrade,
} = {}) {
  const csp = buildDesktopCspHeader()

  const server = http.createServer((req, res) => {
    const reqUrl = req.url ?? '/'

    if (isBackendRoutePath(reqUrl)) {
      if (isDaemonAvailable?.() && typeof proxyRequest === 'function') {
        proxyRequest(req, res)
        return
      }
      const isWsHttp = reqUrl === '/ws' || reqUrl.startsWith('/ws/')
      const status = isWsHttp ? 503 : 404
      res.writeHead(status, {
        'content-type': 'application/json; charset=utf-8',
        'cache-control': 'no-store',
        'x-content-type-options': 'nosniff',
      })
      res.end(
        JSON.stringify({
          code: 'desktop_no_local_backend',
          message: 'No local TinadecDenv backend or daemon is running on the desktop shell origin.',
        }),
      )
      return
    }

    const resolved = resolveContainedStaticFile(distDir, reqUrl)
    if (resolved.status !== 200 || !resolved.filePath) {
      res.writeHead(resolved.status, {
        'content-type': 'application/json; charset=utf-8',
        'cache-control': 'no-store',
        'x-content-type-options': 'nosniff',
      })
      res.end(JSON.stringify({ code: resolved.reason, message: `Static asset rejected: ${resolved.reason}` }))
      return
    }

    const ext = path.extname(resolved.filePath).toLowerCase()
    const headers = {
      'content-type': MIME_TYPES[ext] ?? 'application/octet-stream',
      'cache-control': 'no-store',
      'x-content-type-options': 'nosniff',
    }
    if (ext === '.html') {
      headers['content-security-policy'] = csp
    }
    res.writeHead(200, headers)
    createReadStream(resolved.filePath).pipe(res)
  })

  server.on('upgrade', (req, socket, head) => {
    if (isDaemonAvailable?.() && typeof proxyUpgrade === 'function') {
      proxyUpgrade(req, socket, head)
      return
    }
    socket.write(
      'HTTP/1.1 503 Service Unavailable\r\n' +
        'Content-Type: application/json; charset=utf-8\r\n' +
        'Connection: close\r\n\r\n' +
        JSON.stringify({ code: 'daemon_unavailable', message: 'Local daemon is not running.' }),
    )
    socket.destroy()
  })

  return server
}
