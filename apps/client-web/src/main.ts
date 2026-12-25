import { createPinia } from 'pinia'
import { createApp, vaporInteropPlugin, watch } from 'vue'
import type { I18n } from 'vue-i18n'
import { setTinadecUiI18n } from '@denv/tinadec-ui'
import App from './App.vue'
import { i18n } from './i18n'
import { adapter, session } from './lib/client'
import { activeChannelEntry, channelScope } from './lib/channelRegistry'
import { feeds, loadToday, setInboxCount } from './lib/home'
import { diffApprovalCards } from './lib/officeBridge'
import { getActionInboxApi } from './lib/realApi'
import { onWireEvent } from './lib/wireClient'
import { interactionGates } from './lib/workThreads'
import { refreshOutbox } from './lib/outbox'
import { loadPolicy } from './lib/perm'
import { installProbe, recordEvent, setChannelMeta } from './lib/probe'
import './styles/main.css'

installProbe()
adapter.onEvent(recordEvent)
setChannelMeta(session.channelId)
adapter.onStatus((status) => {
  // Before the worker is up, outbox.list has no worker to answer it.
  if (status === 'ready' || status === 'ws_connected') {
    if (session.accessToken) {
      void refreshOutbox()
      void loadToday()
      void loadPolicy()
    }
  }
})

// A message, gate or diff can change the inbox without a reconnect. Only query
// the active server, and let a newer explicit page load or read take precedence.
let badgeTimer: ReturnType<typeof setTimeout> | undefined
let badgeRequest: AbortController | undefined
let badgeDirty = false
function scheduleInboxBadge(): void {
  if (!activeChannelEntry.value || !session.accessToken || badgeTimer) return
  if (badgeRequest) {
    badgeDirty = true
    return
  }
  badgeTimer = setTimeout(async () => {
    badgeTimer = undefined
    const entry = activeChannelEntry.value
    if (!entry || !session.accessToken) return
    const snapshot = feeds.value[entry.id]
    const controller = new AbortController()
    badgeRequest = controller
    try {
      const page = await getActionInboxApi({ limit: 1 }, {
        baseUrl: entry.baseUrl, token: entry.accessToken, channelId: entry.channelId,
        signal: AbortSignal.any([controller.signal, AbortSignal.timeout(12_000)]),
      })
      if (!controller.signal.aborted && feeds.value[entry.id] === snapshot && channelScope(entry) === channelScope(activeChannelEntry.value)) {
        setInboxCount(entry, page.unread_count)
      }
    } catch {
      // A background failure must not clear the last confirmed count.
    } finally {
      if (badgeRequest === controller) {
        badgeRequest = undefined
        if (badgeDirty) {
          badgeDirty = false
          scheduleInboxBadge()
        }
      }
    }
  }, 750)
}
onWireEvent('im.event', (_, data) => {
  if (data && typeof data === 'object' && 'message' in data && data.message) scheduleInboxBadge()
})
watch([diffApprovalCards, interactionGates], scheduleInboxBadge)
watch(() => channelScope(activeChannelEntry.value), () => {
  clearTimeout(badgeTimer)
  badgeTimer = undefined
  badgeRequest?.abort()
  badgeRequest = undefined
  badgeDirty = false
}, { flush: 'sync' })

const app = createApp(App)
app.use(vaporInteropPlugin)
app.use(createPinia())
app.use(i18n)
// setTinadecUiI18n declares its parameter with vue-i18n's default generics, which
// a typed message schema is not assignable to; the bridge only reads global.t.
setTinadecUiI18n(i18n as unknown as I18n)
app.mount('#app')
