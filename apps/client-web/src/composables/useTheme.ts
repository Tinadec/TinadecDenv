import { computed, ref, watch } from 'vue'

export type ThemeMode = 'light' | 'dark' | 'system'
export type ResolvedThemeMode = 'light' | 'dark'

const STORAGE_KEY = 'denv_theme'

function readInitialTheme(): ThemeMode {
  if (typeof localStorage === 'undefined') return 'light'
  const raw = localStorage.getItem(STORAGE_KEY)
  if (raw === 'dark' || raw === 'light' || raw === 'system') return raw
  return 'light'
}

function detectSystemTheme(): ResolvedThemeMode {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return 'light'
  return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

// Module-level so every caller shares one mode and one :root mutation.
const theme = ref<ThemeMode>(readInitialTheme())
const systemTheme = ref<ResolvedThemeMode>(detectSystemTheme())

if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
  const mql = window.matchMedia('(prefers-color-scheme: dark)')
  const handleChange = (event: MediaQueryListEvent) => {
    systemTheme.value = event.matches ? 'dark' : 'light'
  }
  if (typeof mql.addEventListener === 'function') {
    mql.addEventListener('change', handleChange)
  }
}

const resolvedTheme = computed<ResolvedThemeMode>(() =>
  theme.value === 'system' ? systemTheme.value : theme.value,
)

function apply(mode: ThemeMode, resolved: ResolvedThemeMode): void {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  root.dataset.theme = resolved
  root.classList.toggle('dark', resolved === 'dark')
  try {
    localStorage.setItem(STORAGE_KEY, mode)
  } catch {
    // Private mode or a full quota: the theme still applies for this session.
  }
}

watch([theme, resolvedTheme], ([mode, resolved]) => apply(mode, resolved), {
  immediate: true,
  flush: 'sync',
})

export function useTheme() {
  function toggle(): void {
    theme.value = resolvedTheme.value === 'light' ? 'dark' : 'light'
  }

  function setTheme(next: ThemeMode): void {
    theme.value = next
  }

  return { theme, resolvedTheme, toggle, setTheme }
}
