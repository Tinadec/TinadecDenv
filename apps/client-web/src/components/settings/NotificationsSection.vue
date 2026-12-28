<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { BellRing } from '@lucide/vue'
import { UiButton, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import { getWebPushPublicKey, subscribeWebPush } from '../../lib/p1Api'
import { usePrefs } from '../../lib/prefs'
import { settingsFailed, settingsSaved } from '../../lib/settings'

const { t } = useI18n()
const { prefs, setPref } = usePrefs()

type BrowserPermission = NotificationPermission | 'unsupported'

function readNotificationPermission(): BrowserPermission {
  if (typeof window === 'undefined' || typeof Notification === 'undefined') return 'unsupported'
  return Notification.permission
}

const browserPermission = ref<BrowserPermission>(readNotificationPermission())

const permissionPillClass = computed(() => {
  if (browserPermission.value === 'granted') return 'settings-pill--ok'
  if (browserPermission.value === 'denied') return 'settings-pill--danger'
  return 'settings-pill--warn'
})

const permissionLabel = computed(() => {
  if (browserPermission.value === 'granted') return t('settings.notifyPermissionGranted')
  if (browserPermission.value === 'denied') return t('settings.notifyPermissionDenied')
  return t('settings.notifyPermissionDefault')
})

const hourOptions = Array.from({ length: 24 }, (_, hour) => {
  const value = `${String(hour).padStart(2, '0')}:00`
  return { value, label: value }
})

function updateToggle<
  K extends 'notifyDesktop' | 'notifyMentionOnly' | 'notifySound' | 'notifyTopicReplies' | 'quietHoursEnabled',
>(key: K, value: boolean): void {
  setPref(key, value)
  settingsSaved(t('settings.saved'))
}

function updateQuietHour(key: 'quietHoursStart' | 'quietHoursEnd', value: string): void {
  setPref(key, value)
  settingsSaved(t('settings.saved'))
}

async function requestBrowserPermission(): Promise<void> {
  if (typeof Notification === 'undefined') return
  try {
    const result = await Notification.requestPermission()
    browserPermission.value = result
    if (result === 'granted') {
      setPref('notifyDesktop', true)
      settingsSaved(t('settings.saved'))
    }
  } catch (err: unknown) {
    settingsFailed(err)
  }
}

const pushBusy = ref(false)
const pushStatus = ref('')

function applyQuickDnd(hours: number): void {
  const now = new Date()
  const end = new Date(now.getTime() + hours * 3600 * 1000)
  const fmt = (d: Date) => `${String(d.getHours()).padStart(2, '0')}:00`
  setPref('quietHoursEnabled', true)
  setPref('quietHoursStart', fmt(now))
  setPref('quietHoursEnd', fmt(end))
  settingsSaved(t('settings.saved'))
}

function urlBase64ToUint8Array(base64String: string): Uint8Array<ArrayBuffer> {
  const padding = '='.repeat((4 - (base64String.length % 4)) % 4)
  const base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/')
  const raw = atob(base64)
  const buf = new ArrayBuffer(raw.length)
  const out = new Uint8Array(buf)
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i)
  return out
}

async function enableWebPush(): Promise<void> {
  if (typeof navigator === 'undefined' || !('serviceWorker' in navigator) || !('PushManager' in window)) {
    pushStatus.value = '当前浏览器不支持 WebPush'
    return
  }
  pushBusy.value = true
  pushStatus.value = ''
  try {
    const keyRes = await getWebPushPublicKey()
    const vapid = (keyRes.public_key || keyRes.vapid_public_key || '').trim()
    if (!vapid) {
      pushStatus.value = '服务端尚未配置 VAPID 公钥'
      return
    }
    const perm = await Notification.requestPermission()
    browserPermission.value = perm
    if (perm !== 'granted') {
      pushStatus.value = '浏览器通知权限未授予'
      return
    }
    const reg = await navigator.serviceWorker.ready
    const sub = await reg.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: urlBase64ToUint8Array(vapid),
    })
    await subscribeWebPush(sub.toJSON())
    pushStatus.value = 'WebPush 推送已订阅生效'
    settingsSaved(t('settings.saved'))
  } catch (err) {
    pushStatus.value = err instanceof Error ? err.message : String(err)
    settingsFailed(err)
  } finally {
    pushBusy.value = false
  }
}
</script>

<template>
  <section class="notifications-section" data-testid="settings-notifications">
    <div class="settings-section-head">
      <h2>{{ t('settings.section.notifications') }}</h2>
      <p>{{ t('settings.sectionDesc.notifications') }}</p>
    </div>

    <!-- Card 1: Alerts & Delivery -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.notifyDeliveryTitle') }}</h3>
          <p>{{ t('settings.notifyDeliveryDesc') }}</p>
        </div>
        <span
          v-if="browserPermission !== 'unsupported'"
          class="settings-pill"
          :class="permissionPillClass"
          data-testid="settings-notify-permission-pill"
        >
          {{ permissionLabel }}
        </span>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.notifyDesktop') }}</span>
          <span class="settings-row-desc">{{ t('settings.notifyDesktopDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiButton
            v-if="browserPermission === 'default'"
            variant="outline"
            size="xs"
            data-testid="settings-notify-request-btn"
            @click="requestBrowserPermission"
          >
            <BellRing :size="12" />
            {{ t('settings.notifyRequestPermission') }}
          </UiButton>
          <UiSwitch
            :model-value="prefs.notifyDesktop"
            :aria-label="t('settings.notifyDesktop')"
            data-testid="settings-notify-desktop"
            @update:model-value="updateToggle('notifyDesktop', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.notifyMentionOnly') }}</span>
          <span class="settings-row-desc">{{ t('settings.notifyMentionOnlyDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.notifyMentionOnly"
            :aria-label="t('settings.notifyMentionOnly')"
            data-testid="settings-notify-mention"
            @update:model-value="updateToggle('notifyMentionOnly', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.notifySound') }}</span>
          <span class="settings-row-desc">{{ t('settings.notifySoundDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.notifySound"
            :aria-label="t('settings.notifySound')"
            data-testid="settings-notify-sound"
            @update:model-value="updateToggle('notifySound', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.notifyTopicReplies') }}</span>
          <span class="settings-row-desc">{{ t('settings.notifyTopicRepliesDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.notifyTopicReplies"
            :aria-label="t('settings.notifyTopicReplies')"
            data-testid="settings-notify-topic-replies"
            @update:model-value="updateToggle('notifyTopicReplies', $event)"
          />
        </div>
      </div>
    </div>

    <!-- Card 2: Quiet Hours -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.quietHoursTitle') }}</h3>
          <p>{{ t('settings.quietHoursDesc') }}</p>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.quietHoursEnable') }}</span>
          <span class="settings-row-desc">{{ t('settings.quietHoursEnableDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.quietHoursEnabled"
            :aria-label="t('settings.quietHoursEnable')"
            data-testid="settings-quiet-hours-toggle"
            @update:model-value="updateToggle('quietHoursEnabled', $event)"
          />
        </div>
      </div>

      <div v-if="prefs.quietHoursEnabled" class="quiet-hours-grid" data-testid="settings-quiet-hours-range">
        <div class="settings-field-col">
          <span class="settings-field-label">{{ t('settings.quietHoursStart') }}</span>
          <UiSelectField
            :value="prefs.quietHoursStart"
            :options="hourOptions"
            :aria-label="t('settings.quietHoursStart')"
            data-testid="settings-quiet-start"
            @change="updateQuietHour('quietHoursStart', $event)"
          />
        </div>
        <div class="settings-field-col">
          <span class="settings-field-label">{{ t('settings.quietHoursEnd') }}</span>
          <UiSelectField
            :value="prefs.quietHoursEnd"
            :options="hourOptions"
            :aria-label="t('settings.quietHoursEnd')"
            data-testid="settings-quiet-end"
            @change="updateQuietHour('quietHoursEnd', $event)"
          />
        </div>
      </div>
      <div class="settings-row" style="gap:8px;flex-wrap:wrap;">
        <UiButton variant="outline" size="xs" @click="applyQuickDnd(1)">1h 免打扰</UiButton>
        <UiButton variant="outline" size="xs" @click="applyQuickDnd(4)">4h 免打扰</UiButton>
        <UiButton variant="outline" size="xs" @click="applyQuickDnd(8)">8h 免打扰</UiButton>
        <UiButton variant="outline" size="xs" :disabled="pushBusy" @click="enableWebPush">订阅 WebPush 推送</UiButton>
        <span v-if="pushStatus" class="settings-field-hint">{{ pushStatus }}</span>
      </div>
    </div>

    <p class="settings-field-hint notify-local-note">{{ t('settings.localOnly') }}</p>
  </section>
</template>

<style scoped>
.quiet-hours-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  padding-top: 12px;
  border-top: 1px solid var(--border-muted);
}

.notify-local-note {
  margin: 12px 2px 0;
}

@media (max-width: 560px) {
  .quiet-hours-grid {
    grid-template-columns: 1fr;
  }
}
</style>
