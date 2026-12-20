<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Clock,
  CloudOff,
  PanelLeftClose,
  PanelLeftOpen,
  PanelRightClose,
  PanelRightOpen,
  Search,
} from '@lucide/vue'
import { BrandLogo, TinadecCalligraphy } from '@denv/tinadec-ui'
import { UiBadge } from '@denv/tinadec-ui/ui'
import { useShellLayout } from '../composables/useShellLayout'
import { adapterStatus, desktopPlatform, isDesktopClient } from '../lib/client'
import { outboxPending } from '../lib/outbox'

const { t, locale } = useI18n()
defineProps<{ showInspector: boolean }>()
const shell = useShellLayout()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const inDesktop = computed(() => isDesktopClient())
const isDesktopMac = computed(() => inDesktop.value && desktopPlatform() === 'darwin')
const isDesktopWinOrLinux = computed(() => inDesktop.value && desktopPlatform() !== 'darwin')
const isMac = typeof navigator !== 'undefined' && /mac|iphone|ipad/i.test(navigator.platform || '')
const modKeyLabel = isMac ? '⌘' : 'Ctrl'

const connecting = computed(
  () =>
    adapterStatus.value === 'idle' ||
    adapterStatus.value === 'booting' ||
    adapterStatus.value === 'ready',
)
const offline = computed(
  () => adapterStatus.value !== 'ws_connected' && !connecting.value,
)

// No breadcrumb: the conversation title lives in the chat header and the
// workspace name in the sidebar header — the top bar repeating either one is
// the same information shown twice.
const hasStatusPills = computed(
  () => connecting.value || offline.value || outboxPending.value.length > 0,
)

const leftToggleLabel = computed(() => {
  const action = shell.leftCollapsed.value
    ? (isZh.value ? '展开会话列表' : 'Show conversation list')
    : (isZh.value ? '收起会话列表' : 'Hide conversation list')
  return `${action} (${modKeyLabel}+\\)`
})

const rightToggleLabel = computed(() => {
  const action = shell.rightCollapsed.value
    ? (isZh.value ? '展开详情面板' : 'Show inspector panel')
    : (isZh.value ? '收起详情面板' : 'Hide inspector panel')
  return `${action} (${modKeyLabel}+.)`
})

const quickSwitchLabel = computed(() =>
  isZh.value ? `搜索或跳转 (${modKeyLabel}+K)` : `Search or jump (${modKeyLabel}+K)`,
)
</script>

<template>
  <header
    class="shell-topbar"
    :class="{
      'is-desktop': inDesktop,
      'is-desktop-mac': isDesktopMac,
      'is-desktop-win': isDesktopWinOrLinux,
    }"
    data-testid="top-bar"
  >
    <div class="topbar-brand" aria-label="Tinadec">
      <BrandLogo :size="18" />
      <TinadecCalligraphy :size="15" />
    </div>

    <button
      type="button"
      class="topbar-icon-btn ui-pressable"
      :class="{ 'is-active': !shell.leftCollapsed.value }"
      data-testid="toggle-left-panel"
      :title="leftToggleLabel"
      :aria-label="leftToggleLabel"
      :aria-pressed="!shell.leftCollapsed.value"
      @click="shell.toggleLeftPanel"
    >
      <PanelLeftOpen v-if="shell.leftCollapsed.value" :size="15" aria-hidden="true" />
      <PanelLeftClose v-else :size="15" aria-hidden="true" />
    </button>

    <span class="shell-topbar-spacer" />

    <!-- One search entry. Navigation jumps AND lookups both start here —
         in-chat message search stays inside the chat header (Ctrl+F). -->
    <button
      type="button"
      class="topbar-search-trigger ui-pressable"
      data-testid="quick-switcher-trigger"
      :title="quickSwitchLabel"
      :aria-label="quickSwitchLabel"
      @click="shell.openQuickSwitcher"
    >
      <Search :size="13" aria-hidden="true" />
      <span class="topbar-search-label">
        {{ isZh ? '搜索或跳转…' : 'Search or jump…' }}
      </span>
      <kbd class="topbar-kbd">{{ modKeyLabel }}K</kbd>
    </button>

    <span class="shell-topbar-spacer" />

    <div v-if="hasStatusPills" class="topbar-status-group">
      <UiBadge
        v-if="connecting"
        variant="secondary"
        class="topbar-status-pill"
        data-testid="ws-connecting-badge"
      >
        <Clock class="topbar-pill-icon" aria-hidden="true" />
        <span>{{ isZh ? '实时通道连接中…' : 'Connecting…' }}</span>
      </UiBadge>
      <UiBadge
        v-else-if="offline"
        variant="secondary"
        class="topbar-status-pill"
        data-testid="offline-cache-badge"
      >
        <CloudOff class="topbar-pill-icon" aria-hidden="true" />
        <span>{{ t('shell.offlineCached') }}</span>
      </UiBadge>
      <UiBadge
        v-if="outboxPending.length > 0"
        variant="outline"
        class="topbar-status-pill topbar-status-pill--pending"
        data-testid="outbox-pending-badge"
      >
        <Clock class="topbar-pill-icon" aria-hidden="true" />
        <span>{{ isZh ? `${outboxPending.length} 条待发` : `${outboxPending.length} pending` }}</span>
      </UiBadge>
    </div>

    <button
      v-if="showInspector"
      type="button"
      class="topbar-icon-btn ui-pressable"
      :class="{ 'is-active': !shell.rightCollapsed.value }"
      data-testid="toggle-right-panel"
      :title="rightToggleLabel"
      :aria-label="rightToggleLabel"
      :aria-pressed="!shell.rightCollapsed.value"
      @click="shell.toggleRightPanel"
    >
      <PanelRightOpen v-if="shell.rightCollapsed.value" :size="15" aria-hidden="true" />
      <PanelRightClose v-else :size="15" aria-hidden="true" />
    </button>
  </header>
</template>

<style scoped>
.shell-topbar.is-desktop {
  -webkit-app-region: drag;
}

.shell-topbar.is-desktop button,
.shell-topbar.is-desktop a,
.shell-topbar.is-desktop input {
  -webkit-app-region: no-drag;
}

.shell-topbar.is-desktop-mac {
  padding-left: 84px;
}

.shell-topbar.is-desktop-win {
  padding-right: 142px;
}

.topbar-brand {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex-shrink: 0;
  color: var(--text-primary);
  white-space: nowrap;
  user-select: none;
}

.topbar-brand :deep(svg) {
  flex-shrink: 0;
}

.topbar-icon-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  padding: 0;
  flex: none;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.topbar-icon-btn svg {
  flex-shrink: 0;
}

.topbar-icon-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.topbar-icon-btn.is-active {
  color: var(--text-primary);
  background: color-mix(in srgb, var(--surface-hover) 65%, transparent);
}

.topbar-icon-btn:focus-visible {
  outline: none;
  box-shadow: var(--shadow-focus);
}

.topbar-search-trigger {
  width: clamp(200px, 30vw, 360px);
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  height: 28px;
  padding: 0 9px;
  flex: none;
  border: 1px solid var(--border-card);
  border-radius: 8px;
  background: var(--surface-section);
  color: var(--text-muted);
  font: inherit;
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.topbar-search-trigger svg {
  flex-shrink: 0;
}

.topbar-search-trigger:hover {
  background: var(--surface-hover);
  border-color: var(--border-default);
  color: var(--text-primary);
}

.topbar-search-trigger:focus-visible {
  outline: none;
  box-shadow: var(--shadow-focus);
}

.topbar-search-label {
  flex: 1 1 auto;
  text-align: left;
  white-space: nowrap;
}

.topbar-kbd {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 18px;
  padding: 0 5px;
  border-radius: 4px;
  border: 1px solid var(--border-muted);
  background: var(--surface-raised);
  color: var(--text-muted);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 10px;
  line-height: 1;
  white-space: nowrap;
}

.topbar-status-group {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  white-space: nowrap;
}

.topbar-status-pill {
  border-radius: 999px;
  padding: 2px 9px;
  font-size: 11px;
  gap: 5px;
  white-space: nowrap;
}

.topbar-status-pill--pending {
  border-color: color-mix(in srgb, var(--accent-warning) 45%, var(--border-default));
  color: var(--accent-warning);
}

.topbar-pill-icon {
  width: 12px;
  height: 12px;
  flex: none;
}

@media (max-width: 768px) {
  .topbar-search-trigger {
    width: auto;
  }

  .topbar-search-label,
  .topbar-kbd {
    display: none;
  }
}
</style>
