import { computed, ref, watch } from 'vue'

export interface ShellLayoutState {
  leftCollapsed: boolean
  rightCollapsed: boolean
  leftWidth: number
  rightWidth: number
}

export const SHELL_LAYOUT_STORAGE_KEY = 'denv_shell_layout_v1'
export const SHELL_LEFT_DEFAULT_WIDTH = 244
export const SHELL_LEFT_MIN_WIDTH = 180
export const SHELL_LEFT_MAX_WIDTH = 420
export const SHELL_RIGHT_DEFAULT_WIDTH = 300
export const SHELL_RIGHT_MIN_WIDTH = 260
export const SHELL_RIGHT_MAX_WIDTH = 560
export const SHELL_MIN_MAIN_STAGE_WIDTH = 360
export const SHELL_SPACE_RAIL_WIDTH = 64
export const SHELL_ROOT_HORIZONTAL_PADDING = 16
export const SHELL_REGION_GAP = 8

// Below this the inspector starts collapsed: with rail + list + inspector all
// open, a ~1024–1280px window leaves the chat stage under 420px, which is
// where its header and composer start to crowd.
const COMPACT_RIGHT_BREAKPOINT = 1280
const COMPACT_LEFT_BREAKPOINT = 768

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

export function computeShellChromeWidth(leftCollapsed: boolean, rightCollapsed: boolean): number {
  // Root left+right padding (16) + SpaceRail (64) + MainStage gap (8) + gap for each visible side island (8)
  return (
    SHELL_ROOT_HORIZONTAL_PADDING +
    SHELL_SPACE_RAIL_WIDTH +
    SHELL_REGION_GAP +
    (leftCollapsed ? 0 : SHELL_REGION_GAP) +
    (rightCollapsed ? 0 : SHELL_REGION_GAP)
  )
}

export function clampShellWidths(params: {
  leftWidth: number
  rightWidth: number
  leftCollapsed: boolean
  rightCollapsed: boolean
  viewportWidth: number
  priority?: 'left' | 'right'
}): { leftWidth: number; rightWidth: number; mainStageWidth: number } {
  let left = clampRange(params.leftWidth, SHELL_LEFT_MIN_WIDTH, SHELL_LEFT_MAX_WIDTH)
  let right = clampRange(params.rightWidth, SHELL_RIGHT_MIN_WIDTH, SHELL_RIGHT_MAX_WIDTH)

  const vp = params.viewportWidth
  const chrome = computeShellChromeWidth(params.leftCollapsed, params.rightCollapsed)

  if (vp <= COMPACT_LEFT_BREAKPOINT) {
    return {
      leftWidth: left,
      rightWidth: right,
      mainStageWidth: Math.max(0, vp - SHELL_ROOT_HORIZONTAL_PADDING - 48 - 6),
    }
  }

  const budget = Math.max(0, vp - chrome - SHELL_MIN_MAIN_STAGE_WIDTH)

  if (!params.leftCollapsed && !params.rightCollapsed) {
    if (left + right > budget) {
      if (params.priority === 'left') {
        const maxLeftKeepingRight = budget - right
        if (maxLeftKeepingRight >= SHELL_LEFT_MIN_WIDTH) {
          left = Math.min(left, maxLeftKeepingRight)
        } else {
          left = Math.min(left, Math.max(SHELL_LEFT_MIN_WIDTH, budget - SHELL_RIGHT_MIN_WIDTH))
          right = Math.min(right, Math.max(SHELL_RIGHT_MIN_WIDTH, budget - left))
        }
      } else if (params.priority === 'right') {
        const maxRightKeepingLeft = budget - left
        if (maxRightKeepingLeft >= SHELL_RIGHT_MIN_WIDTH) {
          right = Math.min(right, maxRightKeepingLeft)
        } else {
          right = Math.min(right, Math.max(SHELL_RIGHT_MIN_WIDTH, budget - SHELL_LEFT_MIN_WIDTH))
          left = Math.min(left, Math.max(SHELL_LEFT_MIN_WIDTH, budget - right))
        }
      } else {
        const minSum = SHELL_LEFT_MIN_WIDTH + SHELL_RIGHT_MIN_WIDTH
        if (budget <= minSum) {
          left = SHELL_LEFT_MIN_WIDTH
          right = SHELL_RIGHT_MIN_WIDTH
        } else {
          const flexBudget = budget - minSum
          const leftExcess = Math.max(0, left - SHELL_LEFT_MIN_WIDTH)
          const rightExcess = Math.max(0, right - SHELL_RIGHT_MIN_WIDTH)
          const totalExcess = leftExcess + rightExcess
          if (totalExcess > 0) {
            const scale = flexBudget / totalExcess
            left = SHELL_LEFT_MIN_WIDTH + Math.floor(leftExcess * scale)
            right = SHELL_RIGHT_MIN_WIDTH + Math.floor(rightExcess * scale)
          }
        }
      }

      // Hard guarantee: even on ultra-narrow viewports where both islands were
      // manually opened, MainStage preserves >= SHELL_MIN_MAIN_STAGE_WIDTH.
      if (left + right > budget) {
        const ratio = left / Math.max(1, left + right)
        left = Math.max(0, Math.floor(budget * ratio))
        right = Math.max(0, budget - left)
      }
    }
  } else if (!params.leftCollapsed) {
    if (left > budget) {
      left = Math.max(0, budget)
    }
  } else if (!params.rightCollapsed) {
    if (right > budget) {
      right = Math.max(0, budget)
    }
  }

  const used = (params.leftCollapsed ? 0 : left) + (params.rightCollapsed ? 0 : right)
  return {
    leftWidth: left,
    rightWidth: right,
    mainStageWidth: Math.max(0, vp - chrome - used),
  }
}

function readPersistedLayout(): ShellLayoutState {
  if (typeof window === 'undefined') {
    return {
      leftCollapsed: false,
      rightCollapsed: false,
      leftWidth: SHELL_LEFT_DEFAULT_WIDTH,
      rightWidth: SHELL_RIGHT_DEFAULT_WIDTH,
    }
  }
  const defaultLeftCollapsed = window.innerWidth > 0 && window.innerWidth <= COMPACT_LEFT_BREAKPOINT
  const defaultRightCollapsed = window.innerWidth > 0 && window.innerWidth <= COMPACT_RIGHT_BREAKPOINT

  try {
    const raw = window.localStorage.getItem(SHELL_LAYOUT_STORAGE_KEY)
    if (raw) {
      const parsed = JSON.parse(raw) as Partial<ShellLayoutState>
      const leftCollapsed = Boolean(parsed.leftCollapsed)
      const rightCollapsed = Boolean(parsed.rightCollapsed)
      const parsedLeft =
        typeof parsed.leftWidth === 'number' && Number.isFinite(parsed.leftWidth)
          ? clampRange(parsed.leftWidth, SHELL_LEFT_MIN_WIDTH, SHELL_LEFT_MAX_WIDTH)
          : SHELL_LEFT_DEFAULT_WIDTH
      const parsedRight =
        typeof parsed.rightWidth === 'number' && Number.isFinite(parsed.rightWidth)
          ? clampRange(parsed.rightWidth, SHELL_RIGHT_MIN_WIDTH, SHELL_RIGHT_MAX_WIDTH)
          : SHELL_RIGHT_DEFAULT_WIDTH

      const clamped = clampShellWidths({
        leftWidth: parsedLeft,
        rightWidth: parsedRight,
        leftCollapsed,
        rightCollapsed,
        viewportWidth: readViewportWidth(),
      })

      return {
        leftCollapsed,
        rightCollapsed,
        leftWidth: clamped.leftWidth,
        rightWidth: clamped.rightWidth,
      }
    }
  } catch {
    // Ignore storage errors in private mode or malformed JSON.
  }

  return {
    leftCollapsed: defaultLeftCollapsed,
    rightCollapsed: defaultRightCollapsed,
    leftWidth: SHELL_LEFT_DEFAULT_WIDTH,
    rightWidth: SHELL_RIGHT_DEFAULT_WIDTH,
  }
}

const initialLayout = readPersistedLayout()
const leftCollapsed = ref<boolean>(initialLayout.leftCollapsed)
const desktopRightCollapsed = ref(initialLayout.rightCollapsed)
const leftWidth = ref<number>(initialLayout.leftWidth)
const rightWidth = ref<number>(initialLayout.rightWidth)
const isResizing = ref<boolean>(false)
const viewportWidth = ref<number>(readViewportWidth())
const isMobileViewport = computed(() => viewportWidth.value <= COMPACT_LEFT_BREAKPOINT)
// A phone drawer covers the chat. It must not inherit or persist the desktop split-pane preference.
const mobileInspectorOpen = ref(false)
const rightCollapsed = computed({
  get: () => isMobileViewport.value ? !mobileInspectorOpen.value : desktopRightCollapsed.value,
  set: (collapsed: boolean) => {
    if (isMobileViewport.value) mobileInspectorOpen.value = !collapsed
    else desktopRightCollapsed.value = collapsed
  },
})

export type MobileShellTab = 'home' | 'messages' | 'board' | 'contacts' | 'me'
export type ChannelStageMode = 'chat' | 'board'

const quickSwitcherOpen = ref<boolean>(false)
const inChatSearchOpen = ref<boolean>(false)
const inChatSearchQuery = ref<string>('')
const convMenuOpenId = ref<string | null>(null)
const userMenuOpen = ref<boolean>(false)
const activeDialogCount = ref<number>(0)
const mobileTab = ref<MobileShellTab>('messages')
const mobileChatEntered = ref<boolean>(false)
const mobileChannelSheetOpen = ref<boolean>(false)
const channelStageMode = ref<ChannelStageMode>('chat')

let resizeListenerBound = false

function persistLayout(): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(
      SHELL_LAYOUT_STORAGE_KEY,
      JSON.stringify({
        leftCollapsed: leftCollapsed.value,
        rightCollapsed: desktopRightCollapsed.value,
        leftWidth: leftWidth.value,
        rightWidth: rightWidth.value,
      }),
    )
  } catch {
    // Ignore quota / private browsing errors.
  }
}

watch([leftCollapsed, desktopRightCollapsed, leftWidth, rightWidth], persistLayout)

function clampCurrentWidthsToViewport(priority?: 'left' | 'right'): void {
  const clamped = clampShellWidths({
    leftWidth: leftWidth.value,
    rightWidth: rightWidth.value,
    leftCollapsed: leftCollapsed.value,
    rightCollapsed: rightCollapsed.value,
    viewportWidth: viewportWidth.value,
    priority,
  })
  if (leftWidth.value !== clamped.leftWidth) {
    leftWidth.value = clamped.leftWidth
  }
  if (rightWidth.value !== clamped.rightWidth) {
    rightWidth.value = clamped.rightWidth
  }
}

export function handleShellViewportResize(): void {
  if (typeof window === 'undefined') return
  const previous = viewportWidth.value
  viewportWidth.value = readViewportWidth()
  if (isMobileViewport.value !== (previous <= COMPACT_LEFT_BREAKPOINT)) mobileInspectorOpen.value = false
  if (!isMobileViewport.value && previous > COMPACT_RIGHT_BREAKPOINT && viewportWidth.value <= COMPACT_RIGHT_BREAKPOINT) {
    desktopRightCollapsed.value = true
  }
  clampCurrentWidthsToViewport()
}

export function bindShellResponsiveCollapse(): () => void {
  if (typeof window === 'undefined' || resizeListenerBound) {
    return () => {}
  }
  resizeListenerBound = true
  viewportWidth.value = readViewportWidth()
  clampCurrentWidthsToViewport()
  window.addEventListener('resize', handleShellViewportResize)
  return () => {
    window.removeEventListener('resize', handleShellViewportResize)
    resizeListenerBound = false
  }
}

export function resetShellLayoutForTest(next?: Partial<ShellLayoutState>): void {
  viewportWidth.value = readViewportWidth()
  leftCollapsed.value = next?.leftCollapsed ?? false
  desktopRightCollapsed.value = next?.rightCollapsed ?? false
  mobileInspectorOpen.value = false
  leftWidth.value = clampRange(
    next?.leftWidth ?? SHELL_LEFT_DEFAULT_WIDTH,
    SHELL_LEFT_MIN_WIDTH,
    SHELL_LEFT_MAX_WIDTH,
  )
  rightWidth.value = clampRange(
    next?.rightWidth ?? SHELL_RIGHT_DEFAULT_WIDTH,
    SHELL_RIGHT_MIN_WIDTH,
    SHELL_RIGHT_MAX_WIDTH,
  )
  isResizing.value = false
  quickSwitcherOpen.value = false
  inChatSearchOpen.value = false
  inChatSearchQuery.value = ''
  convMenuOpenId.value = null
  userMenuOpen.value = false
  activeDialogCount.value = 0
}

export function useShellLayout() {

  const clampedLayout = computed(() =>
    clampShellWidths({
      leftWidth: leftWidth.value,
      rightWidth: rightWidth.value,
      leftCollapsed: leftCollapsed.value,
      rightCollapsed: rightCollapsed.value,
      viewportWidth: viewportWidth.value,
    }),
  )

  const effectiveLeftWidth = computed(() => clampedLayout.value.leftWidth)
  const effectiveRightWidth = computed(() => clampedLayout.value.rightWidth)
  const mainStageWidth = computed(() => clampedLayout.value.mainStageWidth)

  function toggleLeftPanel(): void {
    leftCollapsed.value = !leftCollapsed.value
  }

  function toggleRightPanel(): void {
    rightCollapsed.value = !rightCollapsed.value
  }

  function setLeftCollapsed(collapsed: boolean): void {
    leftCollapsed.value = collapsed
  }

  function setRightCollapsed(collapsed: boolean): void {
    rightCollapsed.value = collapsed
  }

  function setLeftWidth(nextWidth: number): void {
    const vp = readViewportWidth()
    viewportWidth.value = vp
    const clamped = clampShellWidths({
      leftWidth: nextWidth,
      rightWidth: rightWidth.value,
      leftCollapsed: leftCollapsed.value,
      rightCollapsed: rightCollapsed.value,
      viewportWidth: vp,
      priority: 'left',
    })
    leftWidth.value = clamped.leftWidth
    if (rightWidth.value !== clamped.rightWidth) {
      rightWidth.value = clamped.rightWidth
    }
  }

  function setRightWidth(nextWidth: number): void {
    const vp = readViewportWidth()
    viewportWidth.value = vp
    const clamped = clampShellWidths({
      leftWidth: leftWidth.value,
      rightWidth: nextWidth,
      leftCollapsed: leftCollapsed.value,
      rightCollapsed: rightCollapsed.value,
      viewportWidth: vp,
      priority: 'right',
    })
    rightWidth.value = clamped.rightWidth
    if (leftWidth.value !== clamped.leftWidth) {
      leftWidth.value = clamped.leftWidth
    }
  }

  function resetLeftWidth(): void {
    setLeftWidth(SHELL_LEFT_DEFAULT_WIDTH)
  }

  function resetRightWidth(): void {
    setRightWidth(SHELL_RIGHT_DEFAULT_WIDTH)
  }

  function setResizing(active: boolean): void {
    isResizing.value = active
  }

  function openQuickSwitcher(): void {
    quickSwitcherOpen.value = true
  }

  function closeQuickSwitcher(): void {
    quickSwitcherOpen.value = false
  }

  function toggleQuickSwitcher(): void {
    quickSwitcherOpen.value = !quickSwitcherOpen.value
  }

  function openInChatSearch(): void {
    inChatSearchOpen.value = true
  }

  function closeInChatSearch(): void {
    inChatSearchOpen.value = false
    inChatSearchQuery.value = ''
  }

  function toggleInChatSearch(): void {
    if (inChatSearchOpen.value) {
      closeInChatSearch()
    } else {
      openInChatSearch()
    }
  }

  function selectMobileTab(tab: MobileShellTab): void {
    mobileTab.value = tab
    mobileChatEntered.value = false
    mobileChannelSheetOpen.value = false
  }

  function enterMobileChat(): void {
    mobileTab.value = 'messages'
    mobileChatEntered.value = true
    mobileChannelSheetOpen.value = false
  }

  function exitMobileChat(): void {
    mobileChatEntered.value = false
  }

  function openMobileChannelSheet(): void {
    mobileChannelSheetOpen.value = true
  }

  function closeMobileChannelSheet(): void {
    mobileChannelSheetOpen.value = false
  }

  function setChannelStageMode(mode: ChannelStageMode): void {
    channelStageMode.value = mode
  }

  const hasOpenOverlay = computed(
    () =>
      quickSwitcherOpen.value ||
      activeDialogCount.value > 0 ||
      convMenuOpenId.value !== null ||
      userMenuOpen.value ||
      mobileChannelSheetOpen.value,
  )

  const chatTimelineVisible = computed(() =>
    channelStageMode.value === 'chat' && !hasOpenOverlay.value &&
    (!isMobileViewport.value || (mobileChatEntered.value && !mobileInspectorOpen.value)),
  )

  return {
    leftCollapsed,
    rightCollapsed,
    leftWidth,
    rightWidth,
    effectiveLeftWidth,
    effectiveRightWidth,
    mainStageWidth,
    isResizing,
    isMobileViewport,
    viewportWidth,
    quickSwitcherOpen,
    inChatSearchOpen,
    inChatSearchQuery,
    convMenuOpenId,
    userMenuOpen,
    activeDialogCount,
    mobileTab,
    mobileChatEntered,
    mobileChannelSheetOpen,
    channelStageMode,
    hasOpenOverlay,
    chatTimelineVisible,
    toggleLeftPanel,
    toggleRightPanel,
    setLeftCollapsed,
    setRightCollapsed,
    setLeftWidth,
    setRightWidth,
    resetLeftWidth,
    resetRightWidth,
    setResizing,
    openQuickSwitcher,
    closeQuickSwitcher,
    toggleQuickSwitcher,
    openInChatSearch,
    closeInChatSearch,
    toggleInChatSearch,
    selectMobileTab,
    enterMobileChat,
    exitMobileChat,
    openMobileChannelSheet,
    closeMobileChannelSheet,
    setChannelStageMode,
  }
}
