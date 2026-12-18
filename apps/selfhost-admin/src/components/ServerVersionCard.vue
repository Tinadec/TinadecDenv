<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowRight, ArrowUpCircle, Check, Copy, ExternalLink, Terminal, X } from '@lucide/vue'
import { UiBadge, UiButton } from '@denv/tinadec-ui/ui'
import {
  formatVersionTag,
  resolveLocalServerVersion,
  resolveSafeReleaseNotesUrl,
  resolveSeverityLabel,
  resolveSeverityPillClass,
  useServerUpdateState,
  type ServerAdminUpdateState,
} from '@/lib/serverUpdateState'
import { useAdminSessionStore } from '@/stores/adminSession'

interface Props {
  /**
   * When updateState === null, optionally show an ultra-restrained single-line
   * local server version indicator (read strictly from local /api/v1/health).
   * Zero banners, zero placeholders, zero outbound network checks.
   */
  showLocalVersionLine?: boolean
  /** Optional explicit override primarily for testing or embedding. */
  updateOverride?: ServerAdminUpdateState | null
}

const props = withDefaults(defineProps<Props>(), {
  showLocalVersionLine: true,
  updateOverride: undefined,
})

const store = useAdminSessionStore()
const { visibleUpdate, dismissServerUpdate } = useServerUpdateState()

const copiedCmd = ref(false)

const localVersion = computed(() => resolveLocalServerVersion(store.health))

const activeUpdate = computed<ServerAdminUpdateState | null>(() => {
  if (props.updateOverride !== undefined) return props.updateOverride
  return visibleUpdate.value
})

const currentVersionLabel = computed(() => {
  const fromUpdate = formatVersionTag(activeUpdate.value?.currentVersion)
  return fromUpdate ?? localVersion.value.serverVersion ?? '当前版本'
})

const targetVersionLabel = computed(
  () => formatVersionTag(activeUpdate.value?.targetVersion) ?? activeUpdate.value?.targetVersion ?? '',
)

const safeReleaseNotesUrl = computed(() =>
  resolveSafeReleaseNotesUrl(activeUpdate.value?.releaseNotesUrl),
)

const showQuietLine = computed(
  () =>
    !activeUpdate.value &&
    props.showLocalVersionLine &&
    Boolean(localVersion.value.serverVersion),
)

async function copyUpgradeCommand(): Promise<void> {
  const cmd = activeUpdate.value?.upgradeCommand?.trim()
  if (!cmd || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(cmd)
    copiedCmd.value = true
    window.setTimeout(() => {
      copiedCmd.value = false
    }, 1800)
  } catch {
    // ignore clipboard errors in restricted contexts
  }
}
</script>

<template>
  <Transition name="console-card" mode="out-in">
    <!-- Populated Update Reminder Card (reserved slot, only shown when updateState is non-null) -->
    <section
      v-if="activeUpdate"
      key="update-available"
      class="settings-group-card server-version-card"
      data-testid="server-update-card"
    >
      <div class="settings-group-header">
        <div class="min-w-0 flex-1">
          <div class="flex flex-wrap items-center gap-2">
            <h2 class="settings-group-title">
              <ArrowUpCircle :size="15" />
              <span>服务端版本更新提醒</span>
            </h2>
            <span
              class="status-pill"
              :class="resolveSeverityPillClass(activeUpdate.severity)"
              data-testid="server-update-severity"
            >
              <span>{{ resolveSeverityLabel(activeUpdate.severity) }}</span>
            </span>
          </div>
          <p v-if="activeUpdate.summary" class="settings-group-desc">
            {{ activeUpdate.summary }}
          </p>
        </div>

        <div class="flex items-center gap-2 shrink-0">
          <span class="server-version-delta" data-testid="server-update-delta">
            <span>{{ currentVersionLabel }}</span>
            <ArrowRight :size="12" aria-hidden="true" />
            <span class="font-semibold text-[var(--text-primary)]">{{ targetVersionLabel }}</span>
          </span>
          <UiButton
            v-if="props.updateOverride === undefined"
            variant="ghost"
            size="xs"
            aria-label="稍后提醒服务端更新"
            data-testid="server-update-dismiss-btn"
            @click="dismissServerUpdate"
          >
            <X :size="13" />
            <span>稍后提醒</span>
          </UiButton>
        </div>
      </div>

      <div class="settings-group-body">
        <ul
          v-if="activeUpdate.highlights && activeUpdate.highlights.length > 0"
          class="flex flex-col gap-1.5 text-xs text-[var(--text-secondary)] pl-4 list-disc m-0"
          data-testid="server-update-highlights"
        >
          <li v-for="(item, idx) in activeUpdate.highlights" :key="idx">
            {{ item }}
          </li>
        </ul>

        <div v-if="activeUpdate.upgradeCommand" class="field-stack">
          <div class="flex items-center justify-between gap-2">
            <span class="field-label">
              <Terminal :size="13" />
              <span>升级命令</span>
            </span>
            <UiButton
              variant="outline"
              size="xs"
              data-testid="server-update-copy-cmd-btn"
              @click="copyUpgradeCommand"
            >
              <Check v-if="copiedCmd" :size="12" />
              <Copy v-else :size="12" />
              <span>{{ copiedCmd ? '已复制命令' : '复制升级命令' }}</span>
            </UiButton>
          </div>
          <pre
            class="server-upgrade-cmd-box mono-code"
            data-testid="server-update-command"
          ><code>{{ activeUpdate.upgradeCommand }}</code></pre>
        </div>
      </div>

      <div
        v-if="safeReleaseNotesUrl || activeUpdate.publishedAt || localVersion.protocolVersion"
        class="settings-group-footer"
      >
        <div class="flex flex-wrap items-center gap-2 text-[11px] text-[var(--text-muted)]">
          <span v-if="activeUpdate.publishedAt">发布时间：{{ activeUpdate.publishedAt }}</span>
          <UiBadge v-if="localVersion.protocolVersion" variant="outline">
            Protocol {{ localVersion.protocolVersion }}
          </UiBadge>
        </div>
        <a
          v-if="safeReleaseNotesUrl"
          :href="safeReleaseNotesUrl"
          target="_blank"
          rel="noopener noreferrer"
          class="workspace-link"
          data-testid="server-update-notes-link"
        >
          <ExternalLink :size="12" />
          <span>查看更新说明</span>
        </a>
      </div>
    </section>

    <!-- Ultra-restrained single-line local version indicator when updateState === null -->
    <div
      v-else-if="showQuietLine"
      key="quiet-local-version"
      class="server-version-quiet-line"
      data-testid="server-version-quiet-line"
    >
      <span class="mono-code">
        {{ localVersion.service || 'denv-selfhost' }} {{ localVersion.serverVersion }}
      </span>
      <span v-if="localVersion.protocolVersion" class="opacity-50" aria-hidden="true">·</span>
      <span v-if="localVersion.protocolVersion" class="mono-code">
        protocol {{ localVersion.protocolVersion }}
      </span>
    </div>
  </Transition>
</template>
