import { computed, ref, watch } from 'vue'

export interface AdminLayoutState {
  navWidth: number
}

export const ADMIN_LAYOUT_STORAGE_KEY = 'denv_selfhost_admin_layout_v1'
export const ADMIN_NAV_DEFAULT_WIDTH = 244
export const ADMIN_NAV_MIN_WIDTH = 190
export const ADMIN_NAV_MAX_WIDTH = 360
export const ADMIN_MIN_MAIN_WIDTH = 480
export const ADMIN_MOBILE_BREAKPOINT = 860
export const ADMIN_SHELL_CHROME = 30

function clampRange(value: number, min: number, max: number): number {
  const safeMin = Math.min(min, max)
  const safeMax = Math.max(min, max)
  if (!Number.isFinite(value)) return Math.round(safeMin)
  return Math.min(safeMax, Math.max(safeMin, Math.round(value)))
}

function readViewportWidth(): number {
  if (typeof window === 'undefined') return 1440
  return window.innerWidth > 0 ? window.innerWidth : 1440
}

export function clampAdminNavWidth(width: number, viewportWidth: number): number {
  const base = clampRange(width, ADMIN_NAV_MIN_WIDTH, ADMIN_NAV_MAX_WIDTH)
  if (viewportWidth <= ADMIN_MOBILE_BREAKPOINT) {
    return base
  }
  const maxForMain = Math.max(0, viewportWidth - ADMIN_SHELL_CHROME - ADMIN_MIN_MAIN_WIDTH)
  if (maxForMain < ADMIN_NAV_MIN_WIDTH) {
    return Math.min(base, maxForMain)
  }
  return clampRange(base, ADMIN_NAV_MIN_WIDTH, Math.min(ADMIN_NAV_MAX_WIDTH, maxForMain))
}

function readPersistedAdminLayout(): AdminLayoutState {
  if (typeof window === 'undefined') {
    return { navWidth: ADMIN_NAV_DEFAULT_WIDTH }
  }
  try {
    const raw = window.localStorage.getItem(ADMIN_LAYOUT_STORAGE_KEY)
    if (raw) {
      const parsed = JSON.parse(raw) as Partial<AdminLayoutState>
      if (typeof parsed.navWidth === 'number' && Number.isFinite(parsed.navWidth)) {
        return {
          navWidth: clampAdminNavWidth(parsed.navWidth, readViewportWidth()),
        }
      }
    }
  } catch {
    // Ignore storage errors in private mode or malformed JSON.
  }
  return { navWidth: clampAdminNavWidth(ADMIN_NAV_DEFAULT_WIDTH, readViewportWidth()) }
}

const navWidth = ref<number>(readPersistedAdminLayout().navWidth)
const isResizing = ref<boolean>(false)
const viewportWidth = ref<number>(readViewportWidth())

let resizeBound = false

function persistAdminLayout(): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(
      ADMIN_LAYOUT_STORAGE_KEY,
      JSON.stringify({ navWidth: navWidth.value }),
    )
  } catch {
    // Ignore storage errors.
  }
}

watch(navWidth, persistAdminLayout)

export function handleAdminViewportResize(): void {
  if (typeof window === 'undefined') return
  viewportWidth.value = readViewportWidth()
  const clamped = clampAdminNavWidth(navWidth.value, viewportWidth.value)
  if (navWidth.value !== clamped) {
    navWidth.value = clamped
  }
}

export function bindAdminLayoutResize(): () => void {
  if (typeof window === 'undefined' || resizeBound) {
    return () => {}
  }
  resizeBound = true
  handleAdminViewportResize()
  window.addEventListener('resize', handleAdminViewportResize)
  return () => {
    window.removeEventListener('resize', handleAdminViewportResize)
    resizeBound = false
  }
}

export function resetAdminLayoutForTest(next?: Partial<AdminLayoutState>): void {
  viewportWidth.value = readViewportWidth()
  navWidth.value = clampAdminNavWidth(
    next?.navWidth ?? ADMIN_NAV_DEFAULT_WIDTH,
    viewportWidth.value,
  )
  isResizing.value = false
}

export function useAdminLayout() {
  const isMobileViewport = computed(() => viewportWidth.value <= ADMIN_MOBILE_BREAKPOINT)
  const effectiveNavWidth = computed(() => clampAdminNavWidth(navWidth.value, viewportWidth.value))

  function setNavWidth(nextWidth: number): void {
    viewportWidth.value = readViewportWidth()
    navWidth.value = clampAdminNavWidth(nextWidth, viewportWidth.value)
  }

  function resetNavWidth(): void {
    setNavWidth(ADMIN_NAV_DEFAULT_WIDTH)
  }

  function setResizing(active: boolean): void {
    isResizing.value = active
  }

  return {
    navWidth,
    effectiveNavWidth,
    isResizing,
    isMobileViewport,
    viewportWidth,
    setNavWidth,
    resetNavWidth,
    setResizing,
  }
}
