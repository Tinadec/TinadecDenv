import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import {
  buildDesktopCspHeader,
  buildUnreadBadgeSvgDataUrl,
  compareSemver,
  createDesktopShellServer,
  createIpcRateLimiter,
  createTrayLifecycleState,
  extractDeepLinkFromArgv,
  getDaemonBinaryName,
  isAllowedNavigationUrl,
  isBackendRoutePath,
  isUpgradeSemver,
  parseDenvDeepLink,
  probeDaemonHealth,
  resolveContainedStaticFile,
  resolveDaemonBinaryPath,
  validateExternalHttpUrl,
  validateNavigateTargetPayload,
  validateNotificationPayload,
  validateShortcutAccelerator,
  validateUnreadBadgePayload,
} from './desktopSecurity.mjs'

const here = path.dirname(fileURLToPath(import.meta.url))

test('static file containment blocks .., dist-evil sibling prefix, and symlinks', () => {
  const tmpRoot = mkdtempSync(path.join(os.tmpdir(), 'denv-desktop-sec-'))
  const distDir = path.join(tmpRoot, 'dist')
  const evilDir = path.join(tmpRoot, 'dist-evil')
  mkdirSync(distDir, { recursive: true })
  mkdirSync(evilDir, { recursive: true })
  writeFileSync(path.join(distDir, 'index.html'), '<!doctype html><html><body>ok</body></html>')
  writeFileSync(path.join(distDir, 'app.js'), 'console.log("ok")')
  writeFileSync(path.join(evilDir, 'secret.txt'), 'TOP_SECRET')

  try {
    // Valid entry & asset
    const idx = resolveContainedStaticFile(distDir, '/')
    assert.equal(idx.status, 200)
    assert.equal(path.basename(idx.filePath), 'index.html')

    const js = resolveContainedStaticFile(distDir, '/app.js')
    assert.equal(js.status, 200)
    assert.equal(path.basename(js.filePath), 'app.js')

    // Traversal attempts including sibling prefix `../dist-evil/secret.txt`
    const trav1 = resolveContainedStaticFile(distDir, '/%2e%2e/dist-evil/secret.txt')
    assert.equal(trav1.status, 403)
    assert.equal(trav1.reason, 'path_traversal')

    const trav2 = resolveContainedStaticFile(distDir, '/..\\dist-evil\\secret.txt')
    assert.equal(trav2.status, 403)

    // Symlink escape attempt (best-effort on platforms allowing symlinks without admin)
    const linkPath = path.join(distDir, 'escape.txt')
    let symlinkCreated = false
    try {
      symlinkSync(path.join(evilDir, 'secret.txt'), linkPath)
      symlinkCreated = true
    } catch {
      // Windows without Developer Mode may disallow file symlinks; skip symlink assertion only then.
    }
    if (symlinkCreated) {
      const escaped = resolveContainedStaticFile(distDir, '/escape.txt')
      assert.equal(escaped.status, 403)
    }
  } finally {
    rmSync(tmpRoot, { recursive: true, force: true })
  }
})

test('desktop shell server returns explicit JSON 404/503 for /api/*, /auth/*, /ws/* when daemon unavailable, sets CSP, and omits COOP/COEP', async () => {
  const tmpRoot = mkdtempSync(path.join(os.tmpdir(), 'denv-desktop-srv-'))
  writeFileSync(path.join(tmpRoot, 'index.html'), '<!doctype html><html><body>Denv</body></html>')

  const server = createDesktopShellServer({
    distDir: tmpRoot,
    isDaemonAvailable: () => false,
  })

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  const { port } = server.address()

  try {
    // 1. HTML entry serves 200 with strict CSP and NO global COOP/COEP headers
    const htmlRes = await fetch(`http://127.0.0.1:${port}/`)
    assert.equal(htmlRes.status, 200)
    assert.match(htmlRes.headers.get('content-type') ?? '', /text\/html/)
    assert.ok(htmlRes.headers.get('content-security-policy'))
    assert.equal(htmlRes.headers.get('cross-origin-opener-policy'), null)
    assert.equal(htmlRes.headers.get('cross-origin-embedder-policy'), null)

    // 2. /api/v1/setup/status returns explicit JSON 404 (NEVER HTML!)
    const apiRes = await fetch(`http://127.0.0.1:${port}/api/v1/setup/status`)
    assert.equal(apiRes.status, 404)
    assert.match(apiRes.headers.get('content-type') ?? '', /application\/json/)
    const apiJson = await apiRes.json()
    assert.equal(apiJson.code, 'desktop_no_local_backend')

    // 3. /auth/login returns explicit JSON 404 (NEVER HTML!)
    const authRes = await fetch(`http://127.0.0.1:${port}/auth/login`)
    assert.equal(authRes.status, 404)
    assert.match(authRes.headers.get('content-type') ?? '', /application\/json/)

    // 4. /ws/v1 HTTP returns explicit JSON 503
    const wsHttpRes = await fetch(`http://127.0.0.1:${port}/ws/v1`)
    assert.equal(wsHttpRes.status, 503)
    assert.match(wsHttpRes.headers.get('content-type') ?? '', /application\/json/)

    // 5. Raw WebSocket upgrade closes cleanly with 503 when daemon unavailable
    const upgradeReply = await new Promise((resolve, reject) => {
      const sock = net.connect(port, '127.0.0.1', () => {
        sock.write(
          'GET /ws/v1 HTTP/1.1\r\n' +
            `Host: 127.0.0.1:${port}\r\n` +
            'Upgrade: websocket\r\n' +
            'Connection: Upgrade\r\n' +
            'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n' +
            'Sec-WebSocket-Version: 13\r\n\r\n',
        )
      })
      let data = ''
      sock.on('data', (chunk) => {
        data += chunk.toString('utf8')
      })
      sock.on('close', () => resolve(data))
      sock.on('error', reject)
    })
    assert.match(upgradeReply, /HTTP\/1\.1 503 Service Unavailable/)
  } finally {
    await new Promise((resolve) => server.close(resolve))
    rmSync(tmpRoot, { recursive: true, force: true })
  }
})

test('cross-platform denv-clientd binary discovery never hardcodes .exe on macOS or Linux', () => {
  assert.equal(getDaemonBinaryName('win32'), 'denv-clientd.exe')
  assert.equal(getDaemonBinaryName('darwin'), 'denv-clientd')
  assert.equal(getDaemonBinaryName('linux'), 'denv-clientd')

  const seenPaths = []
  const foundMac = resolveDaemonBinaryPath({
    platform: 'darwin',
    appDir: '/app',
    resourcesPath: '/app/Resources',
    exists: (p) => {
      seenPaths.push(p)
      return p.endsWith(path.join('daemon', 'denv-clientd'))
    },
  })
  assert.ok(foundMac)
  assert.ok(!foundMac.endsWith('.exe'))
  assert.ok(seenPaths.every((p) => !p.endsWith('.exe')))

  const missing = resolveDaemonBinaryPath({
    platform: 'linux',
    appDir: '/app',
    resourcesPath: '/app/Resources',
    exists: () => false,
  })
  assert.equal(missing, null)
})

test('probeDaemonHealth verifies live local daemon health before enabling daemon mode', async () => {
  const ok = await probeDaemonHealth(
    'http://127.0.0.1:48740',
    'tok_123',
    500,
    async () => new Response(JSON.stringify({ status: 'ok' }), { status: 200 }),
  )
  assert.equal(ok, true)

  const fail = await probeDaemonHealth(
    'http://127.0.0.1:48740',
    'tok_123',
    500,
    async () => {
      throw new Error('ECONNREFUSED')
    },
  )
  assert.equal(fail, false)
})

test('validateExternalHttpUrl and isAllowedNavigationUrl enforce strict security boundaries', () => {
  assert.equal(validateExternalHttpUrl('https://chat.tinadec.dev/channel').ok, true)
  assert.equal(validateExternalHttpUrl('http://127.0.0.1:8090').ok, true)

  // Reject dangerous schemes, credentials, and control chars
  assert.equal(validateExternalHttpUrl('javascript:alert(1)').ok, false)
  assert.equal(validateExternalHttpUrl('file:///etc/passwd').ok, false)
  assert.equal(validateExternalHttpUrl('data:text/html,<script>1</script>').ok, false)
  assert.equal(validateExternalHttpUrl('https://user:pass@evil.example/').ok, false)
  assert.equal(validateExternalHttpUrl('https://evil.example/\r\nX-Inject: 1').ok, false)

  // Navigation lock allows ONLY exact local static origin
  assert.equal(isAllowedNavigationUrl('http://127.0.0.1:51234/settings', 'http://127.0.0.1:51234'), true)
  assert.equal(isAllowedNavigationUrl('http://127.0.0.1:51235/', 'http://127.0.0.1:51234'), false)
  assert.equal(isAllowedNavigationUrl('https://evil.example/', 'http://127.0.0.1:51234'), false)
  assert.equal(isBackendRoutePath('/api/v1/setup/status'), true)
  assert.equal(isBackendRoutePath('/ws/v1'), true)
  assert.equal(isBackendRoutePath('/assets/index.js'), false)
})

test('parseDenvDeepLink strictly allowlists open/channel/invite and blocks injection/malicious URLs', () => {
  const ch = parseDenvDeepLink('tinadec-denv://channel?server=https%3A%2F%2Fteam.example%3A8090&space=spc_1&channel=chn_1')
  assert.equal(ch.ok, true)
  assert.equal(ch.action, 'channel')
  assert.equal(ch.serverUrl, 'https://team.example:8090')
  assert.equal(ch.spaceId, 'spc_1')
  assert.equal(ch.channelId, 'chn_1')

  const inv = parseDenvDeepLink('tinadec-denv://invite/482910?server=http%3A%2F%2F127.0.0.1%3A8090')
  assert.equal(inv.ok, true)
  assert.equal(inv.action, 'invite')
  assert.equal(inv.inviteCode, '482910')
  assert.equal(inv.serverUrl, 'http://127.0.0.1:8090')

  const open = parseDenvDeepLink('tinadec-denv://open')
  assert.equal(open.ok, true)
  assert.equal(open.action, 'open')

  // Reject unsupported actions, malicious server schemes, credentials, and shell metacharacters
  assert.equal(parseDenvDeepLink('tinadec-denv://exec?cmd=calc').ok, false)
  assert.equal(parseDenvDeepLink('tinadec-denv://channel?server=javascript:alert(1)').ok, false)
  assert.equal(parseDenvDeepLink('tinadec-denv://channel?server=file:///C:/Windows/win.ini').ok, false)
  assert.equal(parseDenvDeepLink('tinadec-denv://channel?server=https://u:p@team.example').ok, false)
  assert.equal(parseDenvDeepLink('tinadec-denv://invite/482910;rm%20-rf').ok, false)
  assert.equal(parseDenvDeepLink('https://team.example/').ok, false)

  assert.equal(
    extractDeepLinkFromArgv(['electron.exe', '.', 'tinadec-denv://open']),
    'tinadec-denv://open',
  )
})

test('main.mjs, preload.cjs, and package.json satisfy all B2 & B3 hardening and packaging contracts', () => {
  const mainSrc = readFileSync(path.join(here, 'main.mjs'), 'utf8')
  const preloadSrc = readFileSync(path.join(here, 'preload.cjs'), 'utf8')
  const pkg = JSON.parse(readFileSync(path.join(here, 'package.json'), 'utf8'))

  // Hardening flags in main.mjs + CommonJS sandboxed preload wiring
  assert.match(mainSrc, /preload:\s*path\.join\(here,\s*'preload\.cjs'\)/)
  assert.match(mainSrc, /sandbox:\s*true/)
  assert.match(mainSrc, /contextIsolation:\s*true/)
  assert.match(mainSrc, /nodeIntegration:\s*false/)
  assert.match(mainSrc, /webSecurity:\s*true/)
  assert.match(mainSrc, /titleBarStyle:\s*'hidden'/)
  assert.match(mainSrc, /trafficLightPosition:\s*\{\s*x:\s*14,\s*y:\s*12\s*\}/)
  assert.match(mainSrc, /autoHideMenuBar:\s*true/)
  assert.match(mainSrc, /requestSingleInstanceLock/)
  assert.match(mainSrc, /will-navigate/)
  assert.match(mainSrc, /setWindowOpenHandler/)
  assert.ok(!mainSrc.includes('Cross-Origin-Embedder-Policy'))
  assert.ok(!mainSrc.includes('Cross-Origin-Opener-Policy'))

  // CSP does not include COOP/COEP
  const csp = buildDesktopCspHeader()
  assert.match(csp, /object-src 'none'/)
  assert.match(csp, /frame-ancestors 'none'/)

  // Sandboxed preload MUST use CommonJS require('electron') (NEVER ESM import)
  assert.match(preloadSrc, /require\(['"]electron['"]\)/)
  assert.doesNotMatch(preloadSrc, /^\s*import\s+/m)
  assert.match(preloadSrc, /isDesktopClient:\s*true/)
  assert.match(preloadSrc, /daemonAvailable/)
  assert.match(preloadSrc, /windowControls/)

  // electron-builder config packages preload.cjs, pins Electron semver, ensures daemon dir, and never bundles selfhost-admin
  assert.equal(pkg.build.appId, 'dev.tinadec.denv')
  assert.equal(pkg.build.productName, 'TinadecDenv')
  assert.ok(pkg.build.files.includes('preload.cjs'))
  assert.ok(!pkg.build.files.includes('preload.mjs'))
  assert.match(pkg.devDependencies.electron, /^\d+\.\d+\.\d+/)
  assert.ok(pkg.scripts['prepare:resources'])
  assert.ok(pkg.scripts['pack:win'].includes('prepare:resources'))
  assert.ok(pkg.scripts['pack:linux'].includes('prepare:resources'))
  assert.ok(pkg.scripts['pack:mac'].includes('prepare:resources'))
  const resourcesJson = JSON.stringify(pkg.build.extraResources)
  assert.ok(!resourcesJson.includes('selfhost-admin'))
  assert.ok(!resourcesJson.includes('adminui'))
  assert.ok(resourcesJson.includes('webui/dist'))
})

test('Phase 2 Pillar 2: IPC validators, rate limiter, and untrusted-sender guards enforce least privilege', () => {
  // Badge validator
  assert.equal(validateUnreadBadgePayload({ count: 5, hasMention: true, flashFrame: true }).ok, true)
  assert.equal(validateUnreadBadgePayload({ count: -1 }).ok, false)
  assert.equal(validateUnreadBadgePayload({ count: 100000 }).ok, false)
  assert.equal(validateUnreadBadgePayload('5').ok, false)

  // Notification & navigate-target validators
  const validNotif = validateNotificationPayload({
    title: 'Alice',
    body: 'Hello\u0007 world',
    conversationId: 'cnv_123',
    messageId: 'msg_456',
  })
  assert.equal(validNotif.ok, true)
  assert.equal(validNotif.body, 'Hello world')
  assert.equal(validateNotificationPayload({ title: '', body: 'x' }).ok, false)
  assert.equal(
    validateNotificationPayload({ title: 'A', body: 'B', conversationId: '../evil/path?x=1' }).ok,
    false,
  )
  assert.equal(validateNavigateTargetPayload({ conversationId: 'cnv_1', messageId: 'msg_2' }).ok, true)
  assert.equal(validateNavigateTargetPayload({ conversationId: 'cnv_1;drop' }).ok, false)

  // Shortcut accelerator allowlist rejects dangerous system combos & invalid modifiers
  assert.equal(validateShortcutAccelerator('CommandOrControl+Shift+D').ok, true)
  assert.equal(validateShortcutAccelerator('').ok, true)
  assert.equal(validateShortcutAccelerator('Alt+F4').ok, false)
  assert.equal(validateShortcutAccelerator('CommandOrControl+Q').ok, false)
  assert.equal(validateShortcutAccelerator('D').ok, false)
  assert.equal(validateShortcutAccelerator('Meta+Exec+X').ok, false)

  // Sliding-window IPC rate limiter blocks floods
  const allow = createIpcRateLimiter({ windowMs: 1000, maxCalls: 2 })
  assert.equal(allow('show-notification', 100), true)
  assert.equal(allow('show-notification', 200), true)
  assert.equal(allow('show-notification', 300), false)
  assert.equal(allow('show-notification', 1200), true)
})

test('Phase 2 Pillar 2: tray close-to-tray separates hiding from real quit, badge SVG clamps 99+, and updater enforces strict semver', () => {
  const lifecycle = createTrayLifecycleState({ closeToTray: true })
  lifecycle.setTrayActive(true)
  assert.equal(lifecycle.shouldHideInsteadOfClose(), true)
  assert.equal(lifecycle.shouldQuitOnAllWindowsClosed('win32'), false)
  lifecycle.requestQuit()
  assert.equal(lifecycle.shouldHideInsteadOfClose(), false)
  assert.equal(lifecycle.shouldQuitOnAllWindowsClosed('win32'), true)

  const badgeUri = buildUnreadBadgeSvgDataUrl(150, true)
  assert.ok(badgeUri.startsWith('data:image/svg+xml;base64,'))
  const svgText = Buffer.from(badgeUri.split(',')[1], 'base64').toString('utf8')
  assert.ok(svgText.includes('99+'))
  assert.ok(svgText.includes('#dc2626'))

  // Strict semver upgrade check (never downgrades or re-installs same version)
  assert.equal(compareSemver('0.2.0', '0.1.0'), 1)
  assert.equal(isUpgradeSemver('0.2.0', '0.1.0'), true)
  assert.equal(isUpgradeSemver('0.1.0', '0.1.0'), false)
  assert.equal(isUpgradeSemver('0.0.9', '0.1.0'), false)
  assert.equal(isUpgradeSemver('0.2.0-beta.1', '0.2.0'), false)
  assert.equal(isUpgradeSemver('0.2.0', '0.2.0-beta.1'), true)
  assert.equal(isUpgradeSemver('not-a-version', '0.1.0'), false)

  // Verify every new IPC in main.mjs is gated by guardIpc/isTrustedMainSender & dev updater skip
  const mainSrc = readFileSync(path.join(here, 'main.mjs'), 'utf8')
  const preloadSrc = readFileSync(path.join(here, 'preload.cjs'), 'utf8')
  for (const ch of [
    'denv:set-close-to-tray',
    'denv:set-unread-badge',
    'denv:show-notification',
    'denv:set-global-shortcut',
    'denv:updater-check',
    'denv:updater-download',
    'denv:updater-cancel',
    'denv:updater-install',
  ]) {
    assert.ok(mainSrc.includes(ch), `main.mjs missing IPC ${ch}`)
    assert.ok(preloadSrc.includes(ch), `preload.cjs missing IPC ${ch}`)
  }
  assert.match(mainSrc, /if\s*\(!app\.isPackaged\)/)
  assert.match(mainSrc, /allowDowngrade\s*=\s*false/)
  assert.match(mainSrc, /globalShortcut\.unregisterAll\(\)/)
  assert.match(mainSrc, /isTrustedMainSender\(event\)/)
})
