<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch, type Component } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  ArrowLeft,
  Bell,
  CheckCircle2,
  Cloud,
  ExternalLink,
  Info,
  Menu,
  MessageSquare,
  Palette,
  Search,
  Shield,
  ShieldCheck,
  UserRound,
  X,
} from '@lucide/vue'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { usePanelStyles } from '@denv/tinadec-ui/composables/usePanelStyles.ts'
import ProfileAccountSection from './settings/ProfileAccountSection.vue'
import AppearanceSection from './settings/AppearanceSection.vue'
import ChatDefaultsSection from './settings/ChatDefaultsSection.vue'
import NotificationsSection from './settings/NotificationsSection.vue'
import PrivacyPermissionsSection from './settings/PrivacyPermissionsSection.vue'
import AboutSection from './settings/AboutSection.vue'
import { resolveActiveAdminUrl } from '../lib/channelRegistry'
import { session } from '../lib/client'
import { loadRoles, roles } from '../lib/perm'
import { currentBaseRole, currentIsOpsAdmin, setupStatus } from '../lib/sessionBoot'
import {
  clearSettingsFeedback,
  filterSettingsSections,
  hasAdminPermission,
  parseSettingsSectionHash,
  settingsError,
  settingsSection,
  settingsStatus,
  type SettingsGroupKey,
  type SettingsSectionKey,
} from '../lib/settings'
import { useWorkspaceStore } from '../stores/workspace'
import './settings/settings.css'

const { t, locale } = useI18n()
const emit = defineEmits<{ (event: 'close'): void }>()

const workspace = useWorkspaceStore()
const isOfficialHubHost = computed(
  () =>
    setupStatus.value?.host_mode === 'official_cloud' ||
    setupStatus.value?.host_mode === 'official',
)
const isAdmin = computed(() => {
  if (isOfficialHubHost.value) {
    return currentIsOpsAdmin.value
  }
  return hasAdminPermission({
    userId: session.userId,
    channels: workspace.channels,
    roleNames: [currentBaseRole.value, ...roles.value.map((role) => role.name)],
  })
})

const adminConsoleHref = computed(() =>
  isOfficialHubHost.value ? '/ops/' : resolveActiveAdminUrl(),
)
const adminConsoleHint = computed(() =>
  isOfficialHubHost.value
    ? String(locale.value).toLowerCase().startsWith('zh')
      ? '打开官方运营控制台 (/ops/)'
      : 'Open Official Ops Console (/ops/)'
    : t('settings.adminConsoleHint'),
)

const { getPanelStyle, getPanelDataAttributes } = usePanelStyles()
const panelStyle = computed(() => getPanelStyle())
const panelDataAttrs = computed(() => getPanelDataAttributes())
const pageMaterialStyle = computed(() => {
  const mat = panelStyle.value
  return {
    '--material-filter-section': mat['--material-filter-section'] ?? 'none',
    '--material-filter-raised': mat['--material-filter-raised'] ?? 'none',
  }
})

const SECTION_ICONS: Record<SettingsSectionKey, Component> = {
  account: UserRound,
  appearance: Palette,
  chat: MessageSquare,
  notifications: Bell,
  privacy: Shield,
  about: Info,
}

const GROUP_ORDER: readonly SettingsGroupKey[] = ['personal', 'preferences', 'system']

const searchQuery = ref('')
const mobileNavOpen = ref(false)
const contentRef = ref<HTMLElement | null>(null)

const activeSection = computed<SettingsSectionKey>({
  get: () => settingsSection.value,
  set: (next) => {
    settingsSection.value = next
  },
})

const filteredEntries = computed(() =>
  filterSettingsSections(searchQuery.value, (key) => t(key)),
)

const groupedNav = computed(() =>
  GROUP_ORDER.map((group) => ({
    group,
    label: t(`settings.group.${group}`),
    items: filteredEntries.value.filter((entry) => entry.group === group),
  })).filter((bucket) => bucket.items.length > 0),
)

// When search narrows the visible list and hides the currently active section,
// automatically jump to the first match so the right pane stays relevant.
watch(filteredEntries, (entries) => {
  if (searchQuery.value.trim() === '' || entries.length === 0) return
  if (!entries.some((entry) => entry.section === activeSection.value)) {
    activeSection.value = entries[0].section
  }
})

const activeSectionTitle = computed(() => t(`settings.section.${activeSection.value}`))
const feedbackError = computed(() => settingsError.value)
const feedbackStatus = computed(() => settingsStatus.value)

function selectSection(section: SettingsSectionKey): void {
  activeSection.value = section
  mobileNavOpen.value = false
  if (contentRef.value) {
    contentRef.value.scrollTop = 0
  }
}

function clearSearch(): void {
  searchQuery.value = ''
}

function onGlobalKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    if (event.defaultPrevented) return
    if (document.querySelector('[role="dialog"][aria-modal="true"], [role="listbox"]')) return
    if (mobileNavOpen.value) {
      mobileNavOpen.value = false
      return
    }
    if (searchQuery.value.trim() !== '') {
      searchQuery.value = ''
      return
    }
    emit('close')
  }
}

function syncSectionFromHash(): void {
  const matched = parseSettingsSectionHash(window.location.hash)
  if (matched) activeSection.value = matched
}

onMounted(() => {
  syncSectionFromHash()
  window.addEventListener('hashchange', syncSectionFromHash)
  window.addEventListener('keydown', onGlobalKeydown)
  void loadRoles()
})

onBeforeUnmount(() => {
  window.removeEventListener('hashchange', syncSectionFromHash)
  window.removeEventListener('keydown', onGlobalKeydown)
  clearSettingsFeedback()
})
</script>

<template>
  <div
    class="settings-page"
    data-testid="settings-page"
    :style="pageMaterialStyle"
  >
    <!-- Mobile compact top bar (shown below 768px) -->
    <header class="settings-mobile-bar" data-testid="settings-mobile-bar">
      <UiButton
        variant="ghost"
        size="icon"
        :title="t('settings.back')"
        :aria-label="t('settings.back')"
        @click="emit('close')"
      >
        <ArrowLeft :size="16" />
      </UiButton>
      <span class="settings-mobile-title">{{ activeSectionTitle }}</span>
      <UiButton
        variant="ghost"
        size="icon"
        :title="t('settings.openNav')"
        :aria-label="t('settings.openNav')"
        data-testid="settings-mobile-menu-btn"
        @click="mobileNavOpen = !mobileNavOpen"
      >
        <Menu :size="16" />
      </UiButton>
    </header>

    <div
      v-if="mobileNavOpen"
      class="settings-mobile-backdrop"
      aria-hidden="true"
      @click="mobileNavOpen = false"
    />

    <div class="settings-shell">
      <!-- Left grouped navigation sidebar -->
      <nav
        class="settings-nav"
        :class="{ 'is-mobile-open': mobileNavOpen }"
        data-testid="settings-nav"
        :aria-label="t('settings.title')"
        :style="panelStyle"
        v-bind="panelDataAttrs"
      >
        <div class="settings-nav-header">
          <UiButton
            variant="ghost"
            size="icon"
            data-testid="settings-back"
            :title="t('settings.back')"
            :aria-label="t('settings.back')"
            @click="emit('close')"
          >
            <ArrowLeft :size="16" />
          </UiButton>
          <span class="settings-nav-title">{{ t('settings.title') }}</span>
          <UiButton
            variant="ghost"
            size="icon"
            class="settings-nav-close-mobile"
            :title="t('settings.closeNav')"
            :aria-label="t('settings.closeNav')"
            @click="mobileNavOpen = false"
          >
            <X :size="16" />
          </UiButton>
        </div>

        <div class="settings-search-box">
          <Search :size="14" class="settings-search-icon" aria-hidden="true" />
          <UiInput
            v-model="searchQuery"
            class="settings-search-input"
            data-testid="settings-search"
            :placeholder="t('settings.searchPlaceholder')"
            :aria-label="t('settings.searchPlaceholder')"
          />
          <UiButton
            v-if="searchQuery"
            variant="ghost"
            size="icon"
            class="settings-search-clear"
            :title="t('settings.clearSearch')"
            :aria-label="t('settings.clearSearch')"
            data-testid="settings-search-clear"
            @click="clearSearch"
          >
            <X :size="12" />
          </UiButton>
        </div>

        <div class="settings-nav-scroll">
          <template v-if="groupedNav.length > 0">
            <div
              v-for="bucket in groupedNav"
              :key="bucket.group"
              class="settings-nav-group"
              :data-testid="`settings-nav-group-${bucket.group}`"
            >
              <span class="settings-nav-group-label">{{ bucket.label }}</span>
              <UiButton
                v-for="item in bucket.items"
                :key="item.section"
                variant="ghost"
                size="sm"
                class="settings-nav-item"
                :class="{ active: activeSection === item.section }"
                :data-testid="`settings-nav-${item.section}`"
                :aria-current="activeSection === item.section ? 'page' : undefined"
                @click="selectSection(item.section)"
              >
                <component :is="SECTION_ICONS[item.section]" :size="15" aria-hidden="true" />
                <span class="settings-nav-item-label">{{ t(item.labelKey) }}</span>
              </UiButton>
            </div>
          </template>

          <div v-else class="settings-nav-empty" data-testid="settings-search-empty">
            <span>{{ t('settings.searchEmpty') }}</span>
            <UiButton variant="outline" size="xs" @click="clearSearch">
              {{ t('settings.clearSearch') }}
            </UiButton>
          </div>
        </div>

        <!-- Official Developer Console & Admin Console external entries -->
        <div v-if="isOfficialHubHost || isAdmin" class="settings-nav-footer">
          <a
            v-if="isOfficialHubHost"
            href="/console/"
            target="_blank"
            rel="noopener noreferrer"
            class="settings-admin-link"
            data-testid="settings-developer-console-link"
          >
            <Cloud :size="15" aria-hidden="true" />
            <span class="settings-admin-link-text">{{ t('settings.developerConsole') === 'settings.developerConsole' ? '开发者与部署控制台' : t('settings.developerConsole') }}</span>
            <ExternalLink :size="12" class="settings-admin-link-ext" aria-hidden="true" />
          </a>
          <template v-if="isAdmin">
            <a
              v-if="adminConsoleHref === '/admin/'"
              href="/admin/"
              target="_blank"
              rel="noopener noreferrer"
              class="settings-admin-link"
              :title="adminConsoleHint"
              data-testid="settings-admin-link"
            >
              <ShieldCheck :size="15" aria-hidden="true" />
              <span class="settings-admin-link-text">{{ t('settings.adminConsole') }}</span>
              <ExternalLink :size="12" class="settings-admin-link-ext" aria-hidden="true" />
            </a>
            <a
              v-else
              :href="adminConsoleHref"
              target="_blank"
              rel="noopener noreferrer"
              class="settings-admin-link"
              :title="adminConsoleHint"
              data-testid="settings-admin-link"
            >
              <ShieldCheck :size="15" aria-hidden="true" />
              <span class="settings-admin-link-text">{{ t('settings.adminConsole') }}</span>
              <ExternalLink :size="12" class="settings-admin-link-ext" aria-hidden="true" />
            </a>
          </template>
        </div>
      </nav>

      <!-- Right modular section content panel -->
      <main
        ref="contentRef"
        class="settings-content"
        data-testid="settings-body"
        :style="panelStyle"
        v-bind="panelDataAttrs"
      >
        <div class="settings-toast-bar" aria-live="polite">
          <Transition name="toast-pop" mode="out-in">
            <div
              v-if="feedbackError"
              key="error"
              role="alert"
              class="settings-toast settings-toast--error"
              data-testid="settings-error"
            >
              <AlertCircle :size="14" aria-hidden="true" />
              <span>{{ feedbackError }}</span>
              <button
                type="button"
                class="settings-toast-dismiss"
                :aria-label="t('common.close')"
                @click="clearSettingsFeedback"
              >
                <X :size="12" />
              </button>
            </div>
            <div
              v-else-if="feedbackStatus"
              key="status"
              role="status"
              class="settings-toast settings-toast--success"
              data-testid="settings-status"
            >
              <CheckCircle2 :size="14" aria-hidden="true" />
              <span>{{ feedbackStatus }}</span>
            </div>
          </Transition>
        </div>

        <Transition name="section-fade" mode="out-in">
          <div :key="activeSection" class="settings-section-wrapper">
            <ProfileAccountSection v-if="activeSection === 'account'" />
            <AppearanceSection v-else-if="activeSection === 'appearance'" />
            <ChatDefaultsSection v-else-if="activeSection === 'chat'" />
            <NotificationsSection v-else-if="activeSection === 'notifications'" />
            <PrivacyPermissionsSection v-else-if="activeSection === 'privacy'" />
            <AboutSection v-else />
          </div>
        </Transition>
      </main>
    </div>
  </div>
</template>
