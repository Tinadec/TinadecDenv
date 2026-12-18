<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Check, Copy, Keyboard } from '@lucide/vue'
import { BrandLogo, TinadecCalligraphy } from '@denv/tinadec-ui'
import { UiButton } from '@denv/tinadec-ui/ui'
import { adapterStatus } from '../../lib/client'
import { settingsFailed, settingsSaved } from '../../lib/settings'

const { t } = useI18n()

const appVersion = typeof __APP_VERSION__ !== 'undefined' ? __APP_VERSION__ : '0.1.0'

const isDesktop = computed(() => {
  if (typeof window === 'undefined') return false
  return Boolean((window as unknown as { denvDesktop?: unknown }).denvDesktop)
})

const runtimePlatform = computed(() => {
  if (typeof navigator === 'undefined') return '—'
  const uaPlatform = (navigator as Navigator & { userAgentData?: { platform?: string } }).userAgentData?.platform
  return uaPlatform || navigator.platform || '—'
})

const isConnected = computed(
  () => adapterStatus.value === 'ws_connected' || adapterStatus.value === 'ready',
)

const copied = ref(false)

async function copyEnvironmentInfo(): Promise<void> {
  const lines = [
    `TinadecDenv ${appVersion}`,
    `Mode: ${isDesktop.value ? 'Desktop' : 'Web PWA'}`,
    `Platform: ${runtimePlatform.value}`,
    `Connection: ${isConnected.value ? 'connected' : 'offline'}`,
    'License: LicenseRef-TinadecDenv-OpenSource-1.0',
  ]
  try {
    await navigator.clipboard.writeText(lines.join('\n'))
    copied.value = true
    settingsSaved(t('settings.copied'))
    setTimeout(() => {
      copied.value = false
    }, 1800)
  } catch {
    settingsFailed(t('settings.copyFailed'))
  }
}

const shortcuts = computed(() => [
  { label: t('settings.shortcutSend'), keys: ['Enter'] },
  { label: t('settings.shortcutNewline'), keys: ['Shift', 'Enter'] },
  { label: t('settings.shortcutSearch'), keys: ['Ctrl / ⌘', 'K'] },
  { label: t('settings.shortcutBack'), keys: ['Esc'] },
])
</script>

<template>
  <section class="about-section" data-testid="settings-about">
    <div class="settings-section-head">
      <h2>{{ t('settings.section.about') }}</h2>
      <p>{{ t('settings.sectionDesc.about') }}</p>
    </div>

    <!-- Card 1: Brand Hero -->
    <div class="settings-card about-hero-card">
      <div class="about-hero">
        <div class="about-emblem" aria-hidden="true">
          <BrandLogo :size="22" />
        </div>
        <div class="about-hero-info">
          <div class="about-hero-title-row">
            <TinadecCalligraphy :size="18" class="about-brand-wordmark" />
            <span class="settings-pill" data-testid="settings-version">v{{ appVersion }}</span>
          </div>
          <p class="about-tagline">{{ t('settings.brandTagline') }}</p>
        </div>
      </div>
    </div>

    <!-- Card 2: Client Runtime Environment -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.environmentTitle') }}</h3>
          <p>{{ t('settings.environmentDesc') }}</p>
        </div>
        <UiButton variant="outline" size="xs" data-testid="settings-copy-env" @click="copyEnvironmentInfo">
          <Check v-if="copied" :size="12" />
          <Copy v-else :size="12" />
          {{ t('settings.copyDiagnostics') }}
        </UiButton>
      </div>

      <dl class="settings-facts-grid">
        <div class="settings-fact-cell">
          <dt>{{ t('settings.brand') }}</dt>
          <dd>Tinadec</dd>
        </div>
        <div class="settings-fact-cell">
          <dt>{{ t('settings.clientMode') }}</dt>
          <dd>{{ isDesktop ? t('settings.clientModeDesktop') : t('settings.clientModeWeb') }}</dd>
        </div>
        <div class="settings-fact-cell">
          <dt>{{ t('settings.platform') }}</dt>
          <dd>{{ runtimePlatform }}</dd>
        </div>
        <div class="settings-fact-cell">
          <dt>{{ t('settings.connectionState') }}</dt>
          <dd class="about-conn-row">
            <span class="about-conn-dot" :class="{ online: isConnected }" aria-hidden="true" />
            <span>{{ isConnected ? t('settings.connectionOnline') : t('settings.connectionOffline') }}</span>
          </dd>
        </div>
        <div class="settings-fact-cell">
          <dt>{{ t('settings.license') }}</dt>
          <dd data-testid="settings-license">LicenseRef-TinadecDenv-OpenSource-1.0</dd>
        </div>
      </dl>
    </div>

    <!-- Card 3: Keyboard Shortcuts -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.shortcutsTitle') }}</h3>
          <p>{{ t('settings.shortcutsDesc') }}</p>
        </div>
        <Keyboard :size="16" class="about-kbd-icon" aria-hidden="true" />
      </div>

      <div v-for="item in shortcuts" :key="item.label" class="settings-row">
        <span class="settings-row-title">{{ item.label }}</span>
        <span class="about-kbd-group">
          <kbd v-for="key in item.keys" :key="key" class="about-kbd">{{ key }}</kbd>
        </span>
      </div>
    </div>

    <p class="settings-field-hint about-copyright">
      &copy; {{ new Date().getFullYear() }} Tinadec
    </p>
  </section>
</template>

<style scoped>
.about-hero {
  display: flex;
  align-items: center;
  gap: 16px;
}

.about-emblem {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 48px;
  height: 48px;
  border-radius: 12px;
  background: color-mix(in srgb, var(--accent-primary) 12%, var(--surface-section));
  border: 1px solid var(--border-card);
  color: var(--accent-primary);
  flex-shrink: 0;
}

.about-hero-info {
  min-width: 0;
}

.about-hero-title-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.about-brand-wordmark {
  color: var(--text-primary);
}

.about-tagline {
  margin: 4px 0 0;
  font-size: 13px;
  color: var(--text-secondary);
}

.about-conn-row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-family: var(--font-sans) !important;
}

.about-conn-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--text-muted);
}

.about-conn-dot.online {
  background: var(--accent-success);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent-success) 20%, transparent);
}

.about-kbd-icon {
  color: var(--text-muted);
  flex-shrink: 0;
}

.about-kbd-group {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.about-kbd {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 24px;
  height: 22px;
  padding: 0 6px;
  border-radius: 5px;
  border: 1px solid var(--border-default);
  background: var(--surface-section);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 11px;
  font-weight: 500;
  color: var(--text-secondary);
}

.about-copyright {
  margin: 14px 2px 0;
}
</style>
