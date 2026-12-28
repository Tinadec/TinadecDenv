<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Check, Monitor, Moon, RotateCcw, Sun } from '@lucide/vue'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import PanelStyleControl from '@denv/tinadec-ui/components/ui/panel-style-control.vue'
import {
  usePanelStyles,
  type PanelStyleSettings,
} from '@denv/tinadec-ui/composables/usePanelStyles.ts'
import { ACCENT_PRESETS, CUSTOM_ACCENT_KEY, isValidHex, useAccent } from '../../composables/useAccent'
import { useTheme, type ThemeMode } from '../../composables/useTheme'
import { setDenvLocale, type DenvLocale } from '../../i18n'
import { usePrefs, type FontScale, type UiDensity } from '../../lib/prefs'
import { settingsFailed, settingsSaved } from '../../lib/settings'

const { t, locale } = useI18n()
const { theme, resolvedTheme, setTheme } = useTheme()
const { panelStyle, applyPreset, updatePanelStyle } = usePanelStyles()
const { accentKey, customHex, setAccent, setCustomHex, resetAccent, applyNow } = useAccent(
  () => resolvedTheme.value,
)
const { prefs, setPref } = usePrefs()

const customHexInput = ref(customHex.value)

watch(resolvedTheme, () => {
  applyNow()
})

const themeOptions = computed<Array<{ value: ThemeMode; label: string; icon: typeof Sun }>>(() => [
  { value: 'light', label: t('settings.themeLight'), icon: Sun },
  { value: 'dark', label: t('settings.themeDark'), icon: Moon },
  { value: 'system', label: t('settings.themeSystem'), icon: Monitor },
])

const languageOptions = [
  { value: 'zh-CN', label: '简体中文' },
  { value: 'en-US', label: 'English' },
] as const

function selectThemeMode(mode: ThemeMode): void {
  setTheme(mode)
  applyNow()
  settingsSaved(t('settings.saved'))
}

function selectAccentPreset(key: string): void {
  setAccent(key)
  settingsSaved(t('settings.saved'))
}

function applyCustomHex(): void {
  const candidate = customHexInput.value.trim()
  if (!isValidHex(candidate)) {
    settingsFailed(t('settings.invalidHex'))
    return
  }
  setCustomHex(candidate)
  settingsSaved(t('settings.saved'))
}

function handleResetAccent(): void {
  resetAccent()
  settingsSaved(t('settings.saved'))
}

function handlePanelStyleUpdate(patch: Partial<PanelStyleSettings>): void {
  if (
    patch.preset
    && patch.preset !== 'custom'
    && patch.effect === undefined
    && patch.opacity === undefined
    && patch.blur === undefined
    && patch.saturation === undefined
  ) {
    applyPreset(patch.preset)
  } else {
    updatePanelStyle(patch)
  }
  settingsSaved(t('settings.saved'))
}

function handleLocaleChange(next: string): void {
  if (next === 'zh-CN' || next === 'en-US') {
    setDenvLocale(next as DenvLocale)
    settingsSaved(t('settings.saved'))
  }
}

function toggleReducedMotion(next: boolean): void {
  setPref('reducedMotion', next)
  settingsSaved(t('settings.saved'))
}

const fontScaleOptions = computed(() => [
  { value: 'sm', label: String(locale.value).toLowerCase().startsWith('zh') ? '紧凑小号' : 'Small' },
  { value: 'md', label: String(locale.value).toLowerCase().startsWith('zh') ? '标准默认' : 'Default' },
  { value: 'lg', label: String(locale.value).toLowerCase().startsWith('zh') ? '清晰大号' : 'Large' },
])

const densityOptions = computed(() => [
  { value: 'compact', label: String(locale.value).toLowerCase().startsWith('zh') ? '紧凑密度' : 'Compact' },
  { value: 'comfortable', label: String(locale.value).toLowerCase().startsWith('zh') ? '舒展密度' : 'Comfortable' },
])

const timezoneOptions = [
  { value: 'Asia/Shanghai', label: 'Asia/Shanghai (UTC+8)' },
  { value: 'Asia/Tokyo', label: 'Asia/Tokyo (UTC+9)' },
  { value: 'UTC', label: 'UTC (UTC+0)' },
  { value: 'America/Los_Angeles', label: 'America/Los_Angeles' },
  { value: 'America/New_York', label: 'America/New_York' },
  { value: 'Europe/London', label: 'Europe/London' },
]

function handleFontScale(val: string): void {
  if (val === 'sm' || val === 'md' || val === 'lg') {
    setPref('fontScale', val as FontScale)
    settingsSaved(t('settings.saved'))
  }
}

function handleDensity(val: string): void {
  if (val === 'compact' || val === 'comfortable') {
    setPref('density', val as UiDensity)
    settingsSaved(t('settings.saved'))
  }
}

function handleTimezone(val: string): void {
  if (val.trim()) {
    setPref('timezone', val.trim())
    settingsSaved(t('settings.saved'))
  }
}

onMounted(() => {
  applyNow()
})
</script>

<template>
  <section class="appearance-section" data-testid="settings-appearance">
    <div class="settings-section-head">
      <h2>{{ t('settings.section.appearance') }}</h2>
      <p>{{ t('settings.sectionDesc.appearance') }}</p>
    </div>

    <!-- Card 1: Theme Mode -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.theme') }}</h3>
          <p>{{ t('settings.themeDesc') }}</p>
        </div>
      </div>

      <div
        class="settings-segmented"
        role="radiogroup"
        :aria-label="t('settings.theme')"
        data-testid="theme-options"
      >
        <button
          v-for="option in themeOptions"
          :key="option.value"
          type="button"
          role="radio"
          :aria-checked="theme === option.value"
          class="settings-segment-btn"
          :class="{ active: theme === option.value }"
          :data-testid="`settings-theme-${option.value}`"
          @click="selectThemeMode(option.value)"
        >
          <component :is="option.icon" :size="15" />
          <span>{{ option.label }}</span>
        </button>
      </div>
    </div>

    <!-- Card 2: Accent Color -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.accent') }}</h3>
          <p>{{ t('settings.accentDesc') }}</p>
        </div>
        <UiButton
          variant="ghost"
          size="xs"
          data-testid="settings-accent-reset"
          @click="handleResetAccent"
        >
          <RotateCcw :size="12" />
          {{ t('settings.reset') }}
        </UiButton>
      </div>

      <div class="accent-grid" data-testid="settings-accent-grid">
        <button
          v-for="preset in ACCENT_PRESETS"
          :key="preset.key"
          type="button"
          class="accent-swatch"
          :class="{ active: accentKey === preset.key }"
          :data-testid="`accent-${preset.key}`"
          :aria-pressed="accentKey === preset.key"
          :title="t(preset.labelKey)"
          :aria-label="t(preset.labelKey)"
          :style="
            preset.swatchSplit
              ? { background: `linear-gradient(135deg, ${preset.swatchSplit[0]} 49%, ${preset.swatchSplit[1]} 51%)` }
              : { background: resolvedTheme === 'dark' ? preset.dark.accentPrimary : preset.light.accentPrimary }
          "
          @click="selectAccentPreset(preset.key)"
        >
          <span
            v-if="accentKey === preset.key && preset.swatchSplit"
            class="accent-swatch-check-badge"
            aria-hidden="true"
          >
            <Check :size="10" :stroke-width="3" />
          </span>
          <Check v-else-if="accentKey === preset.key" :size="13" :stroke-width="2.6" class="accent-swatch-check" />
        </button>
      </div>

      <div class="accent-custom-row">
        <span
          class="accent-custom-dot"
          :style="{ background: isValidHex(customHexInput.trim()) ? customHexInput.trim() : 'var(--accent-primary)' }"
          aria-hidden="true"
        />
        <UiInput
          v-model="customHexInput"
          class="accent-custom-input"
          data-testid="settings-accent-hex"
          :placeholder="t('settings.accentCustomPlaceholder')"
          @keydown.enter="applyCustomHex"
        />
        <UiButton variant="outline" size="sm" data-testid="settings-accent-apply" @click="applyCustomHex">
          {{ t('settings.apply') }}
        </UiButton>
      </div>

      <p class="settings-field-hint accent-current-hint">
        {{ t('settings.accentCurrent') }}:
        <code>{{ accentKey === CUSTOM_ACCENT_KEY ? customHex : accentKey }}</code>
      </p>
    </div>

    <!-- Card 3: Surface & Material (moved out of TopBar, powered by TinadecUI PanelStyleControl) -->
    <div class="settings-card" data-testid="settings-material-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.material') }}</h3>
          <p>{{ t('settings.materialDesc') }}</p>
        </div>
      </div>

      <PanelStyleControl
        :label="t('settings.material')"
        :settings="panelStyle"
        @update="handlePanelStyleUpdate"
      />
    </div>

    <!-- Card 4: Language & Motion -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.languageCardTitle') }}</h3>
          <p>{{ t('settings.languageCardDesc') }}</p>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.languageLabel') }}</span>
          <span class="settings-row-desc">{{ t('settings.languageHint') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField
            class="appearance-locale-select"
            :value="String(locale)"
            :options="languageOptions"
            :aria-label="t('settings.languageLabel')"
            data-testid="settings-locale-select"
            @change="handleLocaleChange"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.reducedMotion') }}</span>
          <span class="settings-row-desc">{{ t('settings.reducedMotionDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.reducedMotion"
            :aria-label="t('settings.reducedMotion')"
            data-testid="settings-reduced-motion"
            @update:model-value="toggleReducedMotion"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ String(locale).toLowerCase().startsWith('zh') ? '界面字号' : 'Font size' }}</span>
          <span class="settings-row-desc">{{ String(locale).toLowerCase().startsWith('zh') ? '已启用云端同步，跨设备自动生效' : 'Cloud-synced across devices' }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField class="appearance-locale-select" :value="prefs.fontScale" :options="fontScaleOptions" @change="handleFontScale" />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ String(locale).toLowerCase().startsWith('zh') ? '信息密度' : 'Layout density' }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField class="appearance-locale-select" :value="prefs.density" :options="densityOptions" @change="handleDensity" />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ String(locale).toLowerCase().startsWith('zh') ? '偏好时区' : 'Timezone' }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField class="appearance-locale-select" :value="prefs.timezone" :options="timezoneOptions" @change="handleTimezone" />
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.accent-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.accent-swatch {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  padding: 0;
  border-radius: 999px;
  border: 0;
  background-clip: padding-box;
  overflow: hidden;
  box-shadow: inset 0 0 0 1px rgba(128, 128, 128, 0.28);
  cursor: pointer;
  transition: transform 130ms ease, box-shadow 130ms ease;
}

.accent-swatch:hover {
  transform: scale(1.08);
}

.accent-swatch.active {
  box-shadow:
    inset 0 0 0 1px rgba(128, 128, 128, 0.22),
    0 0 0 2px var(--bg-primary),
    0 0 0 4px var(--accent-primary);
}

.accent-swatch-check {
  color: #ffffff;
  filter: drop-shadow(0 1px 2px rgba(0, 0, 0, 0.45));
}

.accent-swatch-check-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 16px;
  height: 16px;
  border-radius: 999px;
  background: var(--bg-primary);
  color: var(--text-primary);
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.28);
}

.accent-custom-row {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 12px;
}

.accent-custom-dot {
  width: 18px;
  height: 18px;
  border-radius: 999px;
  border: 1px solid var(--border-default);
  flex-shrink: 0;
}

.accent-custom-input {
  max-width: 160px;
  font-family: var(--font-mono, ui-monospace, monospace);
}

.accent-current-hint {
  margin: 8px 0 0;
}

.appearance-locale-select {
  min-width: 150px;
}
</style>
