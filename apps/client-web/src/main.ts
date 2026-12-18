import { createPinia } from 'pinia'
import { createApp, vaporInteropPlugin } from 'vue'
import type { I18n } from 'vue-i18n'
import { setTinadecUiI18n } from '@denv/tinadec-ui'
import App from './App.vue'
import { i18n } from './i18n'
import { adapter, session } from './lib/client'
import { loadToday } from './lib/home'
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

const app = createApp(App)
app.use(vaporInteropPlugin)
app.use(createPinia())
app.use(i18n)
// setTinadecUiI18n declares its parameter with vue-i18n's default generics, which
// a typed message schema is not assignable to; the bridge only reads global.t.
setTinadecUiI18n(i18n as unknown as I18n)
app.mount('#app')
