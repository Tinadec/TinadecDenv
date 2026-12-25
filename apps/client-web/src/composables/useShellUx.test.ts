import { beforeEach, describe, expect, it, vi } from 'vitest'

const memoryStorage = new Map<string, string>()
const storageMock = {
  getItem: (key: string) => memoryStorage.get(key) ?? null,
  setItem: (key: string, value: string) => {
    memoryStorage.set(key, String(value))
  },
  removeItem: (key: string) => {
    memoryStorage.delete(key)
  },
  clear: () => {
    memoryStorage.clear()
  },
}

Object.defineProperty(globalThis, 'localStorage', { value: storageMock, configurable: true })
Object.defineProperty(globalThis, 'window', {
  value: {
    localStorage: storageMock,
    innerWidth: 1440,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  },
  configurable: true,
})

import { nextTick } from 'vue'
import {
  clampShellWidths,
  handleShellViewportResize,
  resetShellLayoutForTest,
  SHELL_LEFT_DEFAULT_WIDTH,
  SHELL_LEFT_MAX_WIDTH,
  SHELL_LEFT_MIN_WIDTH,
  SHELL_MIN_MAIN_STAGE_WIDTH,
  SHELL_RIGHT_DEFAULT_WIDTH,
  SHELL_RIGHT_MAX_WIDTH,
  SHELL_RIGHT_MIN_WIDTH,
  useShellLayout,
} from './useShellLayout'
import { dispatchShellShortcut, type ShellShortcutHandlers } from './useShortcuts'
import {
  filterQuickSwitcherItems,
  fuzzyScore,
  type QuickSwitcherItem,
} from '../lib/quickSwitcher'

function makeKeyEvent(init: {
  key: string
  code?: string
  ctrlKey?: boolean
  metaKey?: boolean
  shiftKey?: boolean
  altKey?: boolean
}): KeyboardEvent {
  let prevented = false
  return {
    key: init.key,
    code: init.code ?? '',
    ctrlKey: Boolean(init.ctrlKey),
    metaKey: Boolean(init.metaKey),
    shiftKey: Boolean(init.shiftKey),
    altKey: Boolean(init.altKey),
    get defaultPrevented() {
      return prevented
    },
    preventDefault() {
      prevented = true
    },
  } as unknown as KeyboardEvent
}

describe('useShellLayout collapsible islands & overlay state', () => {
  beforeEach(() => {
    ;(window as unknown as { innerWidth: number }).innerWidth = 1440
    memoryStorage.clear()
    resetShellLayoutForTest()
  })

  it('toggles left ConvList and right InspectorDrawer and persists to localStorage', async () => {
    const shell = useShellLayout()
    expect(shell.leftCollapsed.value).toBe(false)
    expect(shell.rightCollapsed.value).toBe(false)

    shell.toggleLeftPanel()
    await nextTick()
    expect(shell.leftCollapsed.value).toBe(true)
    expect(JSON.parse(memoryStorage.get('denv_shell_layout_v1') ?? '{}')).toEqual({
      leftCollapsed: true,
      rightCollapsed: false,
      leftWidth: SHELL_LEFT_DEFAULT_WIDTH,
      rightWidth: SHELL_RIGHT_DEFAULT_WIDTH,
    })

    shell.toggleRightPanel()
    await nextTick()
    expect(shell.rightCollapsed.value).toBe(true)
    expect(JSON.parse(memoryStorage.get('denv_shell_layout_v1') ?? '{}')).toEqual({
      leftCollapsed: true,
      rightCollapsed: true,
      leftWidth: SHELL_LEFT_DEFAULT_WIDTH,
      rightWidth: SHELL_RIGHT_DEFAULT_WIDTH,
    })
  })

  it('clamps leftWidth/rightWidth to configured ranges, persists changes, and resets to defaults', async () => {
    ;(window as unknown as { innerWidth: number }).innerWidth = 1600
    const shell = useShellLayout()
    expect(shell.leftWidth.value).toBe(SHELL_LEFT_DEFAULT_WIDTH)
    expect(shell.rightWidth.value).toBe(SHELL_RIGHT_DEFAULT_WIDTH)

    shell.setLeftWidth(100)
    expect(shell.leftWidth.value).toBe(SHELL_LEFT_MIN_WIDTH)
    shell.setLeftWidth(999)
    expect(shell.leftWidth.value).toBe(SHELL_LEFT_MAX_WIDTH)

    shell.setRightWidth(120)
    expect(shell.rightWidth.value).toBe(SHELL_RIGHT_MIN_WIDTH)
    shell.setRightWidth(999)
    expect(shell.rightWidth.value).toBe(SHELL_RIGHT_MAX_WIDTH)

    await nextTick()
    expect(JSON.parse(memoryStorage.get('denv_shell_layout_v1') ?? '{}')).toEqual({
      leftCollapsed: false,
      rightCollapsed: false,
      leftWidth: SHELL_LEFT_MAX_WIDTH,
      rightWidth: SHELL_RIGHT_MAX_WIDTH,
    })

    shell.resetLeftWidth()
    shell.resetRightWidth()
    await nextTick()
    expect(shell.leftWidth.value).toBe(SHELL_LEFT_DEFAULT_WIDTH)
    expect(shell.rightWidth.value).toBe(SHELL_RIGHT_DEFAULT_WIDTH)
    expect(JSON.parse(memoryStorage.get('denv_shell_layout_v1') ?? '{}')).toEqual({
      leftCollapsed: false,
      rightCollapsed: false,
      leftWidth: SHELL_LEFT_DEFAULT_WIDTH,
      rightWidth: SHELL_RIGHT_DEFAULT_WIDTH,
    })
  })

  it('dynamically clamps panel widths on drag and window.resize so MainStage always preserves >= 360px', () => {
    const shell = useShellLayout()

    // On 1120px viewport with both open: chrome = 104px, budget = 1120 - 104 - 360 = 656px.
    ;(window as unknown as { innerWidth: number }).innerWidth = 1120
    shell.setRightWidth(380)
    shell.setLeftWidth(420)
    expect(shell.mainStageWidth.value).toBeGreaterThanOrEqual(SHELL_MIN_MAIN_STAGE_WIDTH)
    expect(shell.leftWidth.value + shell.rightWidth.value).toBeLessThanOrEqual(1120 - 104 - 360)

    // Shrinking window while panels are wide clamps proportionally to keep MainStage >= 360px
    ;(window as unknown as { innerWidth: number }).innerWidth = 1440
    shell.setLeftWidth(420)
    shell.setRightWidth(560)
    ;(window as unknown as { innerWidth: number }).innerWidth = 1100
    handleShellViewportResize()
    expect(shell.mainStageWidth.value).toBeGreaterThanOrEqual(SHELL_MIN_MAIN_STAGE_WIDTH)

    // Pure clamping check at tight 900px viewport with both panels open
    const tight = clampShellWidths({
      leftWidth: 420,
      rightWidth: 560,
      leftCollapsed: false,
      rightCollapsed: false,
      viewportWidth: 900,
    })
    expect(tight.mainStageWidth).toBeGreaterThanOrEqual(SHELL_MIN_MAIN_STAGE_WIDTH)
  })

  it('covers the timeline only on phones and keeps the drawer open on keyboard resize', async () => {
    const shell = useShellLayout()
    const resize = (width: number) => {
      ;(window as unknown as { innerWidth: number }).innerWidth = width
      handleShellViewportResize()
    }
    shell.setChannelStageMode('chat')
    shell.exitMobileChat()
    expect(shell.chatTimelineVisible.value).toBe(true)
    resize(390)
    expect(shell.rightCollapsed.value).toBe(true)
    expect(shell.chatTimelineVisible.value).toBe(false)
    shell.enterMobileChat()
    expect(shell.chatTimelineVisible.value).toBe(true)
    shell.setRightCollapsed(false)
    resize(390)
    expect(shell.chatTimelineVisible.value).toBe(false)
    shell.setRightCollapsed(true)
    expect(shell.chatTimelineVisible.value).toBe(true)
    shell.openQuickSwitcher()
    expect(shell.chatTimelineVisible.value).toBe(false)
    shell.closeQuickSwitcher()
    await nextTick()
    resize(1440)
    expect(shell.rightCollapsed.value).toBe(false)
    expect(shell.chatTimelineVisible.value).toBe(true)
    shell.setRightCollapsed(true)
    resize(390)
    shell.toggleRightPanel()
    await nextTick()
    expect(JSON.parse(memoryStorage.get('denv_shell_layout_v1')!).rightCollapsed).toBe(true)
    resize(1440)
    expect(shell.rightCollapsed.value).toBe(true)
    shell.exitMobileChat()
  })
  it('opens and closes QuickSwitcher and In-Chat Search cleanly', () => {
    const shell = useShellLayout()
    shell.openQuickSwitcher()
    expect(shell.quickSwitcherOpen.value).toBe(true)
    expect(shell.hasOpenOverlay.value).toBe(true)

    shell.closeQuickSwitcher()
    expect(shell.quickSwitcherOpen.value).toBe(false)

    shell.openInChatSearch()
    shell.inChatSearchQuery.value = 'Markdown'
    expect(shell.inChatSearchOpen.value).toBe(true)

    shell.closeInChatSearch()
    expect(shell.inChatSearchOpen.value).toBe(false)
    expect(shell.inChatSearchQuery.value).toBe('')
  })
})

describe('dispatchShellShortcut keyboard shortcuts', () => {
  function makeHandlers(overrides: Partial<ShellShortcutHandlers> = {}): {
    handlers: ShellShortcutHandlers
    spies: {
      quickSwitcher: ReturnType<typeof vi.fn>
      inChatSearch: ReturnType<typeof vi.fn>
      toggleLeft: ReturnType<typeof vi.fn>
      toggleRight: ReturnType<typeof vi.fn>
      escape: ReturnType<typeof vi.fn>
    }
  } {
    const spies = {
      quickSwitcher: vi.fn(),
      inChatSearch: vi.fn(),
      toggleLeft: vi.fn(),
      toggleRight: vi.fn(),
      escape: vi.fn(() => true),
    }
    const handlers: ShellShortcutHandlers = {
      isOnSettings: () => false,
      isInChat: () => true,
      onQuickSwitcher: spies.quickSwitcher,
      onInChatSearch: spies.inChatSearch,
      onToggleLeftPanel: spies.toggleLeft,
      onToggleRightPanel: spies.toggleRight,
      onEscape: spies.escape,
      ...overrides,
    }
    return { handlers, spies }
  }

  it('dispatches Ctrl/Cmd+K, Ctrl/Cmd+F, Ctrl/Cmd+\\, Ctrl/Cmd+., and Esc', () => {
    const { handlers, spies } = makeHandlers()

    const kEv = makeKeyEvent({ key: 'k', ctrlKey: true })
    expect(dispatchShellShortcut(kEv, handlers)).toBe(true)
    expect(kEv.defaultPrevented).toBe(true)
    expect(spies.quickSwitcher).toHaveBeenCalledTimes(1)

    const fEv = makeKeyEvent({ key: 'f', metaKey: true })
    expect(dispatchShellShortcut(fEv, handlers)).toBe(true)
    expect(fEv.defaultPrevented).toBe(true)
    expect(spies.inChatSearch).toHaveBeenCalledTimes(1)

    const leftEv = makeKeyEvent({ key: '\\', code: 'Backslash', ctrlKey: true })
    expect(dispatchShellShortcut(leftEv, handlers)).toBe(true)
    expect(spies.toggleLeft).toHaveBeenCalledTimes(1)

    const rightEv = makeKeyEvent({ key: '.', code: 'Period', metaKey: true })
    expect(dispatchShellShortcut(rightEv, handlers)).toBe(true)
    expect(spies.toggleRight).toHaveBeenCalledTimes(1)

    const escEv = makeKeyEvent({ key: 'Escape' })
    expect(dispatchShellShortcut(escEv, handlers)).toBe(true)
    expect(spies.escape).toHaveBeenCalledTimes(1)
  })

  it('does not hijack Ctrl+F outside Chat view and yields Esc on Settings', () => {
    const { handlers, spies } = makeHandlers({
      isInChat: () => false,
      isOnSettings: () => true,
    })

    const fEv = makeKeyEvent({ key: 'f', ctrlKey: true })
    expect(dispatchShellShortcut(fEv, handlers)).toBe(false)
    expect(fEv.defaultPrevented).toBe(false)
    expect(spies.inChatSearch).not.toHaveBeenCalled()

    const escEv = makeKeyEvent({ key: 'Escape' })
    expect(dispatchShellShortcut(escEv, handlers)).toBe(false)
    expect(spies.escape).not.toHaveBeenCalled()

    // Ctrl+K still works on Settings so user can jump directly out of Settings
    const kEv = makeKeyEvent({ key: 'k', ctrlKey: true })
    expect(dispatchShellShortcut(kEv, handlers)).toBe(true)
    expect(spies.quickSwitcher).toHaveBeenCalledTimes(1)
  })
})

describe('QuickSwitcher fuzzy search', () => {
  const sampleItems: QuickSwitcherItem[] = [
    { id: 'conv:1', category: 'conversation', title: '产品同步群', subtitle: 'Alpha', keywords: ['group'] },
    { id: 'conv:2', category: 'conversation', title: '运维值班群', subtitle: 'Beta', keywords: ['ops'] },
    { id: 'agent:coder', category: 'agent', title: 'Default Coder', subtitle: '@agt_coder', keywords: ['agent', 'ai'] },
    { id: 'nav:work', category: 'navigation', title: '工作中心', subtitle: 'Work Center', keywords: ['kanban', 'work'] },
    { id: 'nav:settings', category: 'navigation', title: '打开设置', subtitle: 'Appearance', keywords: ['settings', 'theme'] },
  ]

  it('ranks exact and prefix matches above loose subsequence matches', () => {
    expect(fuzzyScore('alpha', 'Alpha')).toBeGreaterThan(fuzzyScore('alp', 'Alpha'))
    expect(fuzzyScore('def', 'Default Coder')).toBeGreaterThan(fuzzyScore('dc', 'Default Coder'))
    expect(fuzzyScore('zzz', 'Default Coder')).toBe(-1)
  })

  it('filters across titles, subtitles, and keywords', () => {
    expect(filterQuickSwitcherItems(sampleItems, 'ops').map((i) => i.id)).toEqual(['conv:2'])
    expect(filterQuickSwitcherItems(sampleItems, 'kanban').map((i) => i.id)).toEqual(['nav:work'])
    expect(filterQuickSwitcherItems(sampleItems, 'coder').map((i) => i.id)).toEqual(['agent:coder'])
    expect(filterQuickSwitcherItems(sampleItems, '设置').map((i) => i.id)).toEqual(['nav:settings'])
    expect(filterQuickSwitcherItems(sampleItems, '')).toHaveLength(sampleItems.length)
  })
})
