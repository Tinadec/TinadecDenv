/* TinadecDenv Strictly Scoped PWA Service Worker (Pillar 4).
 *
 * Security & Lifecycle Invariants (Codex P1 #4):
 * - Caches ONLY same-origin content-hashed static assets (`/assets/*`, icons, fonts).
 * - STRICTLY BYPASSES HTML navigations, `/api/*`, `/ws`, `/auth/*`, `/local/*`, daemon ports,
 *   any request carrying an `Authorization` header, and opaque / non-basic responses.
 * - Cleans up all previous cache versions on `activate`.
 */

const CACHE_NAME = 'denv-static-v3'
const HASHED_ASSET_RE = /^\/(?:assets|_framework)\/[^?#]+\.(?:js|mjs|css|woff2?|ttf|svg|png|jpe?g|webp|wasm)$/i
const UNCACHEABLE_FRAMEWORK_FILES = new Set([
  '/_framework/dotnet.js',
  '/_framework/denv-wasm-worker.mjs',
  '/_framework/blazor.boot.json',
])
const SAFE_ROOT_STATIC = new Set(['/favicon.png', '/favicon.svg', '/manifest.webmanifest'])

function shouldCacheRequest(request) {
  if (!request || request.method !== 'GET') return false
  if (request.mode === 'navigate') return false
  if (request.headers && request.headers.has('authorization')) return false

  let url
  try {
    url = new URL(request.url)
  } catch {
    return false
  }
  if (url.origin !== self.location.origin) return false
  const p = url.pathname
  if (
    p === '/' ||
    p.endsWith('.html') ||
    p.startsWith('/api/') ||
    p === '/api' ||
    p.startsWith('/ws/') ||
    p === '/ws' ||
    p.startsWith('/auth/') ||
    p.startsWith('/local/') ||
    UNCACHEABLE_FRAMEWORK_FILES.has(p)
  ) {
    return false
  }
  return HASHED_ASSET_RE.test(p) || SAFE_ROOT_STATIC.has(p)
}

function shouldCacheResponse(response) {
  if (!response || !response.ok) return false
  // Reject opaque responses & CORS responses
  if (response.type !== 'basic') return false
  const cc = (response.headers.get('cache-control') || '').toLowerCase()
  if (cc.includes('no-store') || cc.includes('private')) return false
  if (response.headers.has('set-cookie')) return false
  return true
}

self.addEventListener('install', (event) => {
  event.waitUntil(self.skipWaiting())
})

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k))))
      .then(() => self.clients.claim()),
  )
})

self.addEventListener('fetch', (event) => {
  const { request } = event
  if (!shouldCacheRequest(request)) {
    return
  }
  event.respondWith(
    caches.match(request).then((cached) => {
      if (cached) return cached
      return fetch(request).then((networkRes) => {
        if (shouldCacheResponse(networkRes)) {
          const clone = networkRes.clone()
          caches.open(CACHE_NAME).then((cache) => cache.put(request, clone)).catch(() => {})
        }
        return networkRes
      })
    }),
  )
})

self.addEventListener('push', (event) => {
  let data = { title: 'TinadecDenv', body: '', conversation_id: '', message_id: '' }
  try {
    if (event.data) {
      data = { ...data, ...event.data.json() }
    }
  } catch {
    if (event.data) data.body = event.data.text()
  }
  event.waitUntil(
    self.registration.showNotification(data.title || 'TinadecDenv', {
      body: data.body || '',
      icon: '/favicon.svg',
      data: {
        conversationId: data.conversation_id || '',
        messageId: data.message_id || '',
      },
    }),
  )
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const payload = event.notification.data || {}
  const targetHash = payload.conversationId
    ? `/#/chat/${encodeURIComponent(payload.conversationId)}`
    : '/'
  event.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((clients) => {
      for (const client of clients) {
        if ('focus' in client) {
          client.focus()
          client.postMessage({ type: 'denv:navigate-target', payload })
          return
        }
      }
      if (self.clients.openWindow) {
        return self.clients.openWindow(targetHash)
      }
    }),
  )
})
