import { ref } from 'vue'
import { getActiveBaseUrl, normalizeServerBaseUrl } from './channelRegistry'
import { resolveRuntimeMode, session, type DenvRuntimeMode } from './client'

/**
 * Strictly Scoped PWA ServiceWorker, VAPID WebPush & Mobile VisualViewport Adapter (`apps/client-web` Pillar 4).
 *
 * Security & Lifecycle Invariants (Codex P1 #4 & #5):
 * - Service Worker registration is STRICTLY limited to `runtimeMode === 'web_hosted'` on HTTPS
 *   or `localhost`. In native desktop shell modes (`desktop_wasm` / `desktop_daemon`), SW registration is FORBIDDEN
 *   and any stale registration on the random loopback port is actively unregistered.
 * - Mobile viewport adapter tracks `window.visualViewport` to expose `--vvh` and `--keyboard-inset`
 *   so soft keyboards never obscure the composer or jump the scroll anchor.
 */

export const pwaSwRegistered = ref(false)
export const webPushSubscribed = ref(false)
export const mobileKeyboardInsetPx = ref(0)

export function shouldRegisterServiceWorker(
  mode: DenvRuntimeMode = resolveRuntimeMode(),
  protocol = typeof window !== 'undefined' ? window.location?.protocol ?? '' : '',
  hostname = typeof window !== 'undefined' ? window.location?.hostname ?? '' : '',
): boolean {
  // NEVER register a Service Worker inside native desktop loopback hosts
  if (mode !== 'web_hosted') return false
  if (protocol === 'https:') return true
  if (protocol === 'http:' && (hostname === 'localhost' || hostname === '127.0.0.1' || hostname === '[::1]')) {
    return true
  }
  return false
}

export async function unregisterAllServiceWorkers(): Promise<number> {
  if (typeof navigator === 'undefined' || !navigator.serviceWorker?.getRegistrations) {
    return 0
  }
  try {
    const regs = await navigator.serviceWorker.getRegistrations()
    let count = 0
    for (const reg of regs) {
      const ok = await reg.unregister().catch(() => false)
      if (ok) count += 1
    }
    pwaSwRegistered.value = false
    return count
  } catch {
    return 0
  }
}

export async function initPwaRuntime(
  mode: DenvRuntimeMode = resolveRuntimeMode(),
): Promise<{ registered: boolean; unregisteredCount: number }> {
  if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) {
    return { registered: false, unregisteredCount: 0 }
  }
  if (!shouldRegisterServiceWorker(mode)) {
    const unregisteredCount = await unregisterAllServiceWorkers()
    return { registered: false, unregisteredCount }
  }
  try {
    await navigator.serviceWorker.register('/sw.js', { scope: '/' })
    pwaSwRegistered.value = true
    return { registered: true, unregisteredCount: 0 }
  } catch {
    pwaSwRegistered.value = false
    return { registered: false, unregisteredCount: 0 }
  }
}

function urlBase64ToUint8Array(base64String: string): Uint8Array<ArrayBuffer> {
  const padding = '='.repeat((4 - (base64String.length % 4)) % 4)
  const base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/')
  const raw = atob(base64)
  const buf = new ArrayBuffer(raw.length)
  const out = new Uint8Array(buf)
  for (let i = 0; i < raw.length; i += 1) {
    out[i] = raw.charCodeAt(i)
  }
  return out
}

export async function fetchWebPushPublicKey(): Promise<string> {
  if (!session.accessToken) return ''
  try {
    const base = normalizeServerBaseUrl(getActiveBaseUrl())
    const endpoint = base ? `${base}/api/v1/notify/webpush/public-key` : '/api/v1/notify/webpush/public-key'
    const res = await fetch(endpoint, {
      method: 'GET',
      headers: {
        Accept: 'application/json',
        Authorization: `Bearer ${session.accessToken}`,
      },
    })
    if (!res.ok) return ''
    const data = (await res.json()) as { enabled?: boolean; public_key?: string }
    if (!data.enabled || !data.public_key?.trim()) return ''
    return data.public_key.trim()
  } catch {
    return ''
  }
}

export async function subscribeWebPushNotifications(vapidPublicKey: string): Promise<boolean> {
  if (!shouldRegisterServiceWorker() || !session.accessToken || !vapidPublicKey.trim()) {
    return false
  }
  if (typeof navigator === 'undefined' || !navigator.serviceWorker?.ready) return false
  try {
    const reg = await navigator.serviceWorker.ready
    if (!reg.pushManager) return false
    const sub = await reg.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: urlBase64ToUint8Array(vapidPublicKey.trim()),
    })
    const json = sub.toJSON()
    const base = normalizeServerBaseUrl(getActiveBaseUrl())
    const endpoint = base ? `${base}/api/v1/notify/webpush/subscribe` : '/api/v1/notify/webpush/subscribe'
    const res = await fetch(endpoint, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Accept: 'application/json',
        Authorization: `Bearer ${session.accessToken}`,
      },
      body: JSON.stringify({
        endpoint: json.endpoint,
        keys: json.keys,
      }),
    })
    webPushSubscribed.value = res.ok
    return res.ok
  } catch {
    return false
  }
}

export async function ensureWebPushSubscribed(): Promise<boolean> {
  if (!shouldRegisterServiceWorker() || !session.accessToken) return false
  if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return false
  const publicKey = await fetchWebPushPublicKey()
  if (!publicKey) return false
  return subscribeWebPushNotifications(publicKey)
}

export async function requestAndSubscribeWebPush(): Promise<boolean> {
  if (!shouldRegisterServiceWorker() || !session.accessToken) return false
  if (typeof Notification === 'undefined') return false
  const perm = Notification.permission === 'granted' ? 'granted' : await Notification.requestPermission()
  if (perm !== 'granted') return false
  const publicKey = await fetchWebPushPublicKey()
  if (!publicKey) return false
  return subscribeWebPushNotifications(publicKey)
}

export function bindMobileViewportAdapters(): () => void {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return () => {}
  }

  const updateViewportMetrics = () => {
    const vv = window.visualViewport
    const root = document.documentElement
    if (vv) {
      root.style.setProperty('--vvh', `${Math.round(vv.height)}px`)
      const inset = Math.max(0, Math.round(window.innerHeight - vv.height - vv.offsetTop))
      mobileKeyboardInsetPx.value = inset
      root.style.setProperty('--keyboard-inset', `${inset}px`)
    } else {
      root.style.setProperty('--vvh', '100dvh')
      mobileKeyboardInsetPx.value = 0
      root.style.setProperty('--keyboard-inset', '0px')
    }
  }

  updateViewportMetrics()
  window.visualViewport?.addEventListener('resize', updateViewportMetrics)
  window.visualViewport?.addEventListener('scroll', updateViewportMetrics)
  window.addEventListener('orientationchange', updateViewportMetrics)

  return () => {
    window.visualViewport?.removeEventListener('resize', updateViewportMetrics)
    window.visualViewport?.removeEventListener('scroll', updateViewportMetrics)
    window.removeEventListener('orientationchange', updateViewportMetrics)
  }
}
