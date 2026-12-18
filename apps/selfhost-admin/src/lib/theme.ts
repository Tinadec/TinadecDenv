import { ref } from 'vue'

export type ThemeMode = 'light' | 'dark'

const STORAGE_KEY = 'denv.admin.theme'

function readInitialTheme(): ThemeMode {
  if (typeof window === 'undefined') return 'light'
  const stored = window.localStorage.getItem(STORAGE_KEY)
  if (stored === 'dark' || stored === 'light') return stored
  return document.documentElement.dataset.theme === 'dark' ? 'dark' : 'light'
}

const currentTheme = ref<ThemeMode>(readInitialTheme())

export function applyTheme(mode: ThemeMode): void {
  currentTheme.value = mode
  if (typeof document !== 'undefined') {
    document.documentElement.dataset.theme = mode
    document.documentElement.classList.toggle('dark', mode === 'dark')
  }
  if (typeof window !== 'undefined') {
    window.localStorage.setItem(STORAGE_KEY, mode)
  }
}

export function toggleTheme(): void {
  applyTheme(currentTheme.value === 'dark' ? 'light' : 'dark')
}

export function useConsoleTheme() {
  return {
    theme: currentTheme,
    applyTheme,
    toggleTheme,
  }
}
