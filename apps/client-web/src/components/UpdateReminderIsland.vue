<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  ArrowUpCircle,
  Download,
  ExternalLink,
  RotateCw,
  Server,
  ShieldAlert,
  X,
} from '@lucide/vue'
import { UiButton } from '@denv/tinadec-ui/ui'
import { resolveActiveAdminUrl } from '../lib/channelRegistry'
import { isDesktopClient } from '../lib/client'
import {
  cancelDesktopUpdateDownload,
  downloadDesktopUpdate,
  installDesktopUpdateAndRestart,
} from '../lib/desktopBridge'
import {
  desktopUpdaterState,
  sanitizeAdminHref,
  sanitizeHttpUrl,
  showUpdateReminderIsland,
  snoozeClientUpdate,
  snoozeServerUpdate,
  visibleClientUpdateCard,
  visibleServerUpdateCard,
} from '../lib/updateReminder'

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const inDesktop = computed(() => isDesktopClient())

const safeClientReleaseNotesUrl = computed(() =>
  sanitizeHttpUrl(visibleClientUpdateCard.value?.releaseNotesUrl),
)
const safeServerReleaseNotesUrl = computed(() =>
  sanitizeHttpUrl(visibleServerUpdateCard.value?.releaseNotesUrl),
)
const safeServerAdminHref = computed(() =>
  sanitizeAdminHref(visibleServerUpdateCard.value?.adminUrl, resolveActiveAdminUrl()),
)

function openExternalUrl(url?: string | null): void {
  const safe = sanitizeHttpUrl(url)
  if (!safe || typeof window === 'undefined') return
  window.open(safe, '_blank', 'noopener,noreferrer')
}

function formatVersion(version: string): string {
  const trimmed = version.trim()
  if (!trimmed) return ''
  return trimmed.startsWith('v') || trimmed.startsWith('V') ? trimmed : `v${trimmed}`
}
const hasDesktopPrimaryAction = computed(
  () =>
    inDesktop.value
    && (desktopUpdaterState.value.state === 'ready_to_install'
      || desktopUpdaterState.value.state === 'available'
      || desktopUpdaterState.value.state === 'error'),
)
</script>

<template>
  <Transition name="update-island-pop">
    <aside
      v-if="showUpdateReminderIsland"
      class="update-island-stack"
      data-testid="update-reminder-island"
      role="status"
      aria-live="polite"
    >
        <!-- Client Update Card -->
        <section
          v-if="visibleClientUpdateCard"
          class="update-island-card"
          data-testid="update-island-client"
        >
          <header class="update-island-head">
            <div class="update-island-title-row">
              <ArrowUpCircle :size="15" aria-hidden="true" />
              <strong class="update-island-title">
                {{
                  copy(
                    `发现客户端新版本 ${formatVersion(visibleClientUpdateCard.version)}`,
                    `Client update ${formatVersion(visibleClientUpdateCard.version)} available`,
                  )
                }}
              </strong>
            </div>
            <button
              type="button"
              class="update-island-close"
              data-testid="update-client-close-btn"
              :aria-label="copy('稍后提醒', 'Remind later')"
              @click="snoozeClientUpdate"
            >
              <X :size="14" aria-hidden="true" />
            </button>
          </header>

          <ul
            v-if="visibleClientUpdateCard.highlights && visibleClientUpdateCard.highlights.length > 0"
            class="update-island-highlights"
          >
            <li v-for="(line, idx) in visibleClientUpdateCard.highlights.slice(0, 3)" :key="idx">
              {{ line }}
            </li>
          </ul>

          <!-- Desktop Signed Updater Progress / Error State Machine -->
          <div
            v-if="desktopUpdaterState.state === 'downloading'"
            class="update-progress-wrap"
            data-testid="update-client-progress"
          >
            <div class="update-progress-track">
              <div class="update-progress-fill" :style="{ width: `${desktopUpdaterState.progressPct}%` }" />
            </div>
            <span class="update-progress-label">
              {{ copy(`正在下载更新… ${desktopUpdaterState.progressPct}%`, `Downloading… ${desktopUpdaterState.progressPct}%`) }}
            </span>
          </div>
          <p
            v-else-if="desktopUpdaterState.state === 'error' && desktopUpdaterState.error"
            class="update-error-text"
            role="alert"
            data-testid="update-client-error"
          >
            {{ desktopUpdaterState.error }}
          </p>

          <div class="update-island-actions">
            <UiButton
              v-if="inDesktop && desktopUpdaterState.state === 'ready_to_install'"
              type="button"
              variant="default"
              size="xs"
              class="update-island-btn"
              data-testid="update-client-install-btn"
              @click="installDesktopUpdateAndRestart"
            >
              <RotateCw :size="12" aria-hidden="true" />
              <span>{{ copy('立即重启安装', 'Restart & Install') }}</span>
            </UiButton>
            <UiButton
              v-else-if="inDesktop && desktopUpdaterState.state === 'downloading'"
              type="button"
              variant="outline"
              size="xs"
              class="update-island-btn"
              data-testid="update-client-cancel-btn"
              @click="cancelDesktopUpdateDownload"
            >
              <X :size="12" aria-hidden="true" />
              <span>{{ copy('取消下载', 'Cancel') }}</span>
            </UiButton>
            <UiButton
              v-else-if="inDesktop && (desktopUpdaterState.state === 'available' || desktopUpdaterState.state === 'error')"
              type="button"
              variant="default"
              size="xs"
              class="update-island-btn"
              data-testid="update-client-download-btn"
              @click="downloadDesktopUpdate"
            >
              <Download :size="12" aria-hidden="true" />
              <span>
                {{
                  desktopUpdaterState.state === 'error'
                    ? copy('重试下载', 'Retry Download')
                    : copy('下载更新', 'Download Update')
                }}
              </span>
            </UiButton>
            <UiButton
              v-if="safeClientReleaseNotesUrl"
              type="button"
              :variant="hasDesktopPrimaryAction ? 'outline' : 'default'"
              size="xs"
              class="update-island-btn"
              data-testid="update-client-notes-btn"
              @click="openExternalUrl(safeClientReleaseNotesUrl)"
            >
              <ExternalLink :size="12" aria-hidden="true" />
              <span>{{ visibleClientUpdateCard.actionLabel || copy('查看更新说明', 'Release notes') }}</span>
            </UiButton>
            <UiButton
              type="button"
              variant="ghost"
              size="xs"
              class="update-island-btn"
              data-testid="update-client-snooze-btn"
              @click="snoozeClientUpdate"
            >
              <span>{{ copy('稍后提醒', 'Remind later') }}</span>
            </UiButton>
          </div>
        </section>

        <!-- Server Update Card (Admins only) -->
        <section
          v-if="visibleServerUpdateCard"
          class="update-island-card"
          :class="{ 'is-incompatible': visibleServerUpdateCard.severity === 'protocol_incompatible' }"
          data-testid="update-island-server"
        >
          <header class="update-island-head">
            <div class="update-island-title-row">
              <ShieldAlert
                v-if="visibleServerUpdateCard.severity === 'protocol_incompatible'"
                :size="15"
                aria-hidden="true"
              />
              <Server v-else :size="15" aria-hidden="true" />
              <strong class="update-island-title">
                {{
                  copy(
                    `当前频道服务端有新版本 ${formatVersion(visibleServerUpdateCard.version)}，建议尽早更新`,
                    `Channel server ${formatVersion(visibleServerUpdateCard.version)} is available`,
                  )
                }}
              </strong>
            </div>
            <button
              type="button"
              class="update-island-close"
              data-testid="update-server-close-btn"
              :aria-label="copy('稍后提醒', 'Remind later')"
              @click="snoozeServerUpdate"
            >
              <X :size="14" aria-hidden="true" />
            </button>
          </header>

          <ul
            v-if="visibleServerUpdateCard.highlights && visibleServerUpdateCard.highlights.length > 0"
            class="update-island-highlights"
          >
            <li v-for="(line, idx) in visibleServerUpdateCard.highlights.slice(0, 3)" :key="idx">
              {{ line }}
            </li>
          </ul>

          <div class="update-island-actions">
            <UiButton
              v-if="safeServerReleaseNotesUrl"
              type="button"
              variant="outline"
              size="xs"
              class="update-island-btn"
              data-testid="update-server-notes-btn"
              @click="openExternalUrl(safeServerReleaseNotesUrl)"
            >
              <ExternalLink :size="12" aria-hidden="true" />
              <span>{{ copy('查看更新说明', 'Release notes') }}</span>
            </UiButton>
            <a
              :href="safeServerAdminHref"
              target="_blank"
              rel="noopener noreferrer"
              class="update-island-admin-link"
              data-testid="update-server-admin-link"
            >
              <Server :size="12" aria-hidden="true" />
              <span>{{ copy('前往管理后台', 'Open Admin') }}</span>
            </a>
            <UiButton
              type="button"
              variant="ghost"
              size="xs"
              class="update-island-btn"
              data-testid="update-server-snooze-btn"
              @click="snoozeServerUpdate"
            >
              <span>{{ copy('稍后提醒', 'Remind later') }}</span>
            </UiButton>
          </div>
        </section>
      </aside>
  </Transition>
</template>

<style scoped>
.update-island-stack {
  display: flex;
  flex-direction: column;
  gap: 10px;
  width: min(356px, calc(100vw - 24px));
  pointer-events: none;
}

.update-island-card {
  pointer-events: auto;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 13px 14px;
  border-radius: 12px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
}

.update-island-card.is-incompatible {
  border-color: color-mix(in srgb, var(--accent-warning, #f59e0b) 45%, var(--border-default));
}

.update-island-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}

.update-island-title-row {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  min-width: 0;
  color: var(--text-primary);
}

.update-island-title-row svg {
  flex-shrink: 0;
}

.update-island-title {
  font-size: 12.5px;
  font-weight: 600;
  line-height: 1.4;
}

.update-island-close {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.update-island-close:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.update-island-highlights {
  margin: 0;
  padding-left: 16px;
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text-secondary);
}

.update-island-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.update-island-btn,
.update-island-admin-link {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  white-space: nowrap;
}

.update-island-btn :deep(svg),
.update-island-admin-link svg {
  flex-shrink: 0;
}

.update-island-admin-link {
  height: 26px;
  padding: 0 10px;
  border-radius: 7px;
  background: var(--bg-primary-button, var(--accent-primary));
  color: var(--text-on-primary, #ffffff);
  font-size: 11.5px;
  font-weight: 500;
  text-decoration: none;
  transition: opacity 120ms ease;
}

.update-island-admin-link:hover {
  opacity: 0.92;
}

.update-island-pop-enter-active,
.update-island-pop-leave-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.update-island-pop-enter-from,
.update-island-pop-leave-to {
  opacity: 0;
  transform: translateY(8px);
}

@media (prefers-reduced-motion: reduce) {
  .update-island-pop-enter-active,
  .update-island-pop-leave-active,
  .update-island-admin-link,
  .update-progress-fill {
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .update-island-pop-enter-active,
:global(:root[data-reduced-motion='true']) .update-island-pop-leave-active,
:global(:root[data-reduced-motion='true']) .update-island-admin-link,
:global(:root[data-reduced-motion='true']) .update-progress-fill {
  transition: none;
}

.update-progress-wrap {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.update-progress-track {
  height: 5px;
  border-radius: 999px;
  background: var(--border-muted);
  overflow: hidden;
}

.update-progress-fill {
  height: 100%;
  background: var(--text-primary);
  transition: width 120ms ease;
}

.update-progress-label {
  font-size: 11px;
  color: var(--text-secondary);
}

.update-error-text {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-error, #dc2626);
}
</style>
