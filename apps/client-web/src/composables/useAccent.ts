import { ref } from 'vue'
import type { ResolvedThemeMode } from './useTheme'

export interface AccentPreset {
  key: string
  labelKey: string
  swatchSplit?: [string, string]
  dark: AccentVars
  light: AccentVars
}

interface AccentVars {
  accentPrimary: string
  accentBrand: string
  textBrand: string
  borderInputFocus: string
  shadowFocus: string
  primaryButtonBg?: string
  primaryButtonHoverBg?: string
  onPrimary?: string
  accentSoft?: string
}

export const DEFAULT_ACCENT = 'monochrome'
export const CUSTOM_ACCENT_KEY = 'custom'
export const CUSTOM_ACCENT_FALLBACK = '#18181b'

/** Values aligned with TinadecOffice's ACCENT_COLORS table & buildMonochromeVars. */
export const ACCENT_PRESETS: readonly AccentPreset[] = [
  {
    key: DEFAULT_ACCENT,
    labelKey: 'settings.accentMonochrome',
    swatchSplit: ['#18181b', '#fafafa'],
    dark: {
      accentPrimary: '#fafafa',
      accentBrand: '#fafafa',
      textBrand: '#fafafa',
      borderInputFocus: '#a1a1aa',
      shadowFocus: '0 0 0 2px rgba(250, 250, 250, 0.24)',
      primaryButtonBg: '#fafafa',
      primaryButtonHoverBg: '#e4e4e7',
      onPrimary: '#09090b',
      accentSoft: 'rgba(250, 250, 250, 0.09)',
    },
    light: {
      accentPrimary: '#18181b',
      accentBrand: '#18181b',
      textBrand: '#18181b',
      borderInputFocus: '#18181b',
      shadowFocus: '0 0 0 2px rgba(24, 24, 27, 0.16)',
      primaryButtonBg: '#18181b',
      primaryButtonHoverBg: '#27272a',
      onPrimary: '#ffffff',
      accentSoft: 'rgba(24, 24, 27, 0.08)',
    },
  },
  {
    key: 'warm',
    labelKey: 'settings.accentWarm',
    swatchSplit: ['#1c1917', '#f1e7da'],
    dark: {
      accentPrimary: '#e7e2d8',
      accentBrand: '#CA7554',
      textBrand: '#ca7554',
      borderInputFocus: '#b8afa2',
      shadowFocus: '0 0 0 2px rgba(231, 226, 216, 0.24)',
      primaryButtonBg: '#f5f2eb',
      primaryButtonHoverBg: '#e7e2d8',
      onPrimary: '#141210',
      accentSoft: 'rgba(202, 117, 84, 0.14)',
    },
    light: {
      accentPrimary: '#1c1917',
      accentBrand: '#CA7554',
      textBrand: '#ca7554',
      borderInputFocus: '#1c1917',
      shadowFocus: '0 0 0 2px rgba(28, 25, 23, 0.16)',
      primaryButtonBg: '#1c1917',
      primaryButtonHoverBg: '#292524',
      onPrimary: '#ffffff',
      accentSoft: 'rgba(202, 117, 84, 0.12)',
    },
  },
  {
    key: 'blue',
    labelKey: 'settings.accentBlue',
    dark: {
      accentPrimary: '#58a6ff',
      accentBrand: '#58a6ff',
      textBrand: '#58a6ff',
      borderInputFocus: '#58a6ff',
      shadowFocus: '0 0 0 3px rgba(88, 166, 255, 0.3)',
    },
    light: {
      accentPrimary: '#0969da',
      accentBrand: '#1f6feb',
      textBrand: '#0969da',
      borderInputFocus: '#0969da',
      shadowFocus: '0 0 0 3px rgba(9, 105, 218, 0.14)',
    },
  },
  {
    key: 'green',
    labelKey: 'settings.accentGreen',
    dark: {
      accentPrimary: '#3fb950',
      accentBrand: '#3fb950',
      textBrand: '#3fb950',
      borderInputFocus: '#3fb950',
      shadowFocus: '0 0 0 3px rgba(63, 185, 80, 0.3)',
    },
    light: {
      accentPrimary: '#1a7f37',
      accentBrand: '#1a7f37',
      textBrand: '#1a7f37',
      borderInputFocus: '#1a7f37',
      shadowFocus: '0 0 0 3px rgba(26, 127, 55, 0.14)',
    },
  },
  {
    key: 'orange',
    labelKey: 'settings.accentOrange',
    dark: {
      accentPrimary: '#f0883e',
      accentBrand: '#f0883e',
      textBrand: '#f0883e',
      borderInputFocus: '#f0883e',
      shadowFocus: '0 0 0 3px rgba(240, 136, 62, 0.3)',
    },
    light: {
      accentPrimary: '#bc4c00',
      accentBrand: '#bc4c00',
      textBrand: '#953800',
      borderInputFocus: '#bc4c00',
      shadowFocus: '0 0 0 3px rgba(188, 76, 0, 0.14)',
    },
  },
  {
    key: 'purple',
    labelKey: 'settings.accentPurple',
    dark: {
      accentPrimary: '#d2bdf5',
      accentBrand: '#d2bdf5',
      textBrand: '#d2bdf5',
      borderInputFocus: '#d2bdf5',
      shadowFocus: '0 0 0 3px rgba(210, 189, 245, 0.3)',
    },
    light: {
      accentPrimary: '#675687',
      accentBrand: '#675687',
      textBrand: '#675687',
      borderInputFocus: '#675687',
      shadowFocus: '0 0 0 3px rgba(103, 86, 135, 0.14)',
    },
  },
  {
    key: 'pink',
    labelKey: 'settings.accentPink',
    dark: {
      accentPrimary: '#f778ba',
      accentBrand: '#f778ba',
      textBrand: '#f778ba',
      borderInputFocus: '#f778ba',
      shadowFocus: '0 0 0 3px rgba(247, 120, 186, 0.3)',
    },
    light: {
      accentPrimary: '#bf3989',
      accentBrand: '#bf3989',
      textBrand: '#953074',
      borderInputFocus: '#bf3989',
      shadowFocus: '0 0 0 3px rgba(191, 57, 137, 0.14)',
    },
  },
  {
    key: 'red',
    labelKey: 'settings.accentRed',
    dark: {
      accentPrimary: '#f85149',
      accentBrand: '#f85149',
      textBrand: '#f85149',
      borderInputFocus: '#f85149',
      shadowFocus: '0 0 0 3px rgba(248, 81, 73, 0.3)',
    },
    light: {
      accentPrimary: '#cf222e',
      accentBrand: '#cf222e',
      textBrand: '#a40e26',
      borderInputFocus: '#cf222e',
      shadowFocus: '0 0 0 3px rgba(207, 34, 46, 0.14)',
    },
  },
  {
    key: 'cyan',
    labelKey: 'settings.accentCyan',
    dark: {
      accentPrimary: '#56d4dd',
      accentBrand: '#56d4dd',
      textBrand: '#56d4dd',
      borderInputFocus: '#56d4dd',
      shadowFocus: '0 0 0 3px rgba(86, 212, 221, 0.3)',
    },
    light: {
      accentPrimary: '#087990',
      accentBrand: '#087990',
      textBrand: '#065975',
      borderInputFocus: '#087990',
      shadowFocus: '0 0 0 3px rgba(8, 121, 144, 0.14)',
    },
  },
]

const ACCENT_KEY = 'denv_accent'
const CUSTOM_HEX_KEY = 'denv_accent_custom'

const ACCENT_VAR_NAMES = [
  '--accent-primary',
  '--accent-brand',
  '--text-brand',
  '--border-input-focus',
  '--shadow-focus',
  '--bg-primary-button',
  '--bg-primary-button-hover',
  '--text-on-primary',
  '--primary-button-fg',
  '--accent-soft',
] as const

const VALID_PRESET_KEYS = new Set(ACCENT_PRESETS.map((row) => row.key))

function read(key: string, fallback: string): string {
  if (typeof localStorage === 'undefined') return fallback
  return localStorage.getItem(key) ?? fallback
}

function normalizeAccentKey(raw: string): string {
  if (raw === CUSTOM_ACCENT_KEY || VALID_PRESET_KEYS.has(raw)) return raw
  return DEFAULT_ACCENT
}

const accentKey = ref<string>(normalizeAccentKey(read(ACCENT_KEY, DEFAULT_ACCENT)))
const customHex = ref<string>(
  (() => {
    const raw = read(CUSTOM_HEX_KEY, CUSTOM_ACCENT_FALLBACK)
    return isValidHex(raw) ? raw : CUSTOM_ACCENT_FALLBACK
  })(),
)

export function isValidHex(value: string): boolean {
  return /^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$/.test(value)
}

function expandHex(value: string): string {
  if (value.length === 4) {
    return `#${value[1]}${value[1]}${value[2]}${value[2]}${value[3]}${value[3]}`
  }
  return value
}

function channelLuminance(channel: number): number {
  const c = channel / 255
  return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
}

/** Text sitting on the accent has to stay readable for any custom hex. */
function onAccentColor(hex: string): string {
  const full = expandHex(hex)
  const r = Number.parseInt(full.slice(1, 3), 16)
  const g = Number.parseInt(full.slice(3, 5), 16)
  const b = Number.parseInt(full.slice(5, 7), 16)
  const luminance = 0.2126 * channelLuminance(r) + 0.7152 * channelLuminance(g) + 0.0722 * channelLuminance(b)
  return luminance > 0.4 ? '#09090b' : '#ffffff'
}

function rgbaFromHex(hex: string, alpha: number): string {
  const full = expandHex(hex)
  const r = Number.parseInt(full.slice(1, 3), 16)
  const g = Number.parseInt(full.slice(3, 5), 16)
  const b = Number.parseInt(full.slice(5, 7), 16)
  return `rgba(${r}, ${g}, ${b}, ${alpha})`
}

interface ResolvedAccentVars {
  accentPrimary: string
  accentBrand: string
  textBrand: string
  borderInputFocus: string
  shadowFocus: string
  primaryButtonBg: string
  primaryButtonHoverBg: string
  onPrimary: string
  accentSoft: string
}

function resolveVars(key: string, mode: ResolvedThemeMode): ResolvedAccentVars {
  if (key === CUSTOM_ACCENT_KEY && isValidHex(customHex.value)) {
    const hex = expandHex(customHex.value)
    return {
      accentPrimary: hex,
      accentBrand: hex,
      textBrand: hex,
      borderInputFocus: hex,
      shadowFocus: `0 0 0 3px ${rgbaFromHex(hex, mode === 'dark' ? 0.3 : 0.14)}`,
      primaryButtonBg: hex,
      primaryButtonHoverBg: `color-mix(in srgb, ${hex} 88%, ${mode === 'dark' ? '#ffffff' : '#000000'})`,
      onPrimary: onAccentColor(hex),
      accentSoft: rgbaFromHex(hex, mode === 'dark' ? 0.14 : 0.1),
    }
  }
  const preset = ACCENT_PRESETS.find((row) => row.key === key) ?? ACCENT_PRESETS[0]
  const vars = mode === 'dark' ? preset.dark : preset.light
  const primaryButtonBg = vars.primaryButtonBg ?? vars.accentPrimary
  const primaryButtonHoverBg =
    vars.primaryButtonHoverBg
    ?? `color-mix(in srgb, ${primaryButtonBg} 88%, ${mode === 'dark' ? '#ffffff' : '#000000'})`
  const onPrimary = vars.onPrimary ?? onAccentColor(primaryButtonBg)
  const accentSoft = vars.accentSoft ?? rgbaFromHex(vars.accentPrimary, mode === 'dark' ? 0.14 : 0.1)
  return {
    accentPrimary: vars.accentPrimary,
    accentBrand: vars.accentBrand,
    textBrand: vars.textBrand,
    borderInputFocus: vars.borderInputFocus,
    shadowFocus: vars.shadowFocus,
    primaryButtonBg,
    primaryButtonHoverBg,
    onPrimary,
    accentSoft,
  }
}

function clearInlineOverrides(root: HTMLElement): void {
  for (const name of ACCENT_VAR_NAMES) {
    root.style.removeProperty(name)
  }
}

function apply(mode: ResolvedThemeMode): void {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  const normalized = normalizeAccentKey(accentKey.value)
  // Default Monochrome Zinc lives cleanly in @denv/denv-theme/src/tokens.css
  // for both Light and Dark modes; strip inline overrides so theme switches
  // never inherit stale inline properties.
  if (normalized === DEFAULT_ACCENT) {
    clearInlineOverrides(root)
    return
  }
  const vars = resolveVars(normalized, mode)
  root.style.setProperty('--accent-primary', vars.accentPrimary)
  root.style.setProperty('--accent-brand', vars.accentBrand)
  root.style.setProperty('--text-brand', vars.textBrand)
  root.style.setProperty('--border-input-focus', vars.borderInputFocus)
  root.style.setProperty('--shadow-focus', vars.shadowFocus)
  root.style.setProperty('--bg-primary-button', vars.primaryButtonBg)
  root.style.setProperty('--bg-primary-button-hover', vars.primaryButtonHoverBg)
  root.style.setProperty('--text-on-primary', vars.onPrimary)
  root.style.setProperty('--primary-button-fg', vars.onPrimary)
  root.style.setProperty('--accent-soft', vars.accentSoft)
}

function persist(): void {
  try {
    localStorage.setItem(ACCENT_KEY, accentKey.value)
    localStorage.setItem(CUSTOM_HEX_KEY, customHex.value)
  } catch {
    // Private mode or a full quota: the accent still applies for this session.
  }
}

export function useAccent(mode: () => ResolvedThemeMode) {
  function applyNow(): void {
    apply(mode())
  }

  function setAccent(key: string): void {
    accentKey.value = normalizeAccentKey(key)
    persist()
    applyNow()
  }

  function setCustomHex(hex: string): void {
    if (!isValidHex(hex)) return
    customHex.value = hex
    accentKey.value = CUSTOM_ACCENT_KEY
    persist()
    applyNow()
  }

  function resetAccent(): void {
    accentKey.value = DEFAULT_ACCENT
    persist()
    applyNow()
  }

  return { accentKey, customHex, setAccent, setCustomHex, resetAccent, applyNow, ACCENT_VAR_NAMES }
}
