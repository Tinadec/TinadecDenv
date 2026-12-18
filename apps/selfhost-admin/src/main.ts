import { createPinia } from 'pinia'
import { createApp, vaporInteropPlugin } from 'vue'
import { createI18n, type I18n } from 'vue-i18n'
import { setTinadecUiI18n } from '@denv/tinadec-ui'
import App from './App.vue'
import './styles/main.css'

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'en-US',
  messages: {
    'zh-CN': {},
    'en-US': {},
  },
})

const app = createApp(App)
app.use(vaporInteropPlugin)
app.use(createPinia())
app.use(i18n)
setTinadecUiI18n(i18n as unknown as I18n)
app.mount('#app')
