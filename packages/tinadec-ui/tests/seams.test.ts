import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import type { LucideIcon } from '@lucide/vue'
import i18n, { setTinadecUiI18n } from '../src/i18n'
import { getSessionContext, setSessionContext } from '../src/composables/sessionContext'
import {
  catalogEntriesForPage,
  featureIconFor,
  setFeatureCatalog,
  type FeatureCatalogEntry,
} from '../src/components/featureCatalog'
import { __resetDetachedTabsForTests, useDetachedTabs } from '../src/composables/useDetachedTabs'
import {
  __resetFeaturePanelMaximizeForTests,
  useFeaturePanelMaximize,
} from '../src/composables/useFeaturePanelMaximize'

// The four host seams are the only places the ported package reaches outside
// itself, so each one gets a test that would fail if the seam were dead code.

type Listener = (...args: unknown[]) => void

const windowListeners = new Map<string, Set<Listener>>()
const fakeWindow = {
  addEventListener(type: string, listener: Listener) {
    const set = windowListeners.get(type) ?? new Set<Listener>()
    set.add(listener)
    windowListeners.set(type, set)
  },
  removeEventListener(type: string, listener: Listener) {
    windowListeners.get(type)?.delete(listener)
  },
  tinadec: undefined as Record<string, unknown> | undefined,
}

beforeEach(() => {
  ;(globalThis as unknown as { window: unknown }).window = fakeWindow
  fakeWindow.tinadec = undefined
  windowListeners.clear()
  __resetDetachedTabsForTests()
  __resetFeaturePanelMaximizeForTests()
  setSessionContext(null)
  setFeatureCatalog([])
  setTinadecUiI18n(null)
})

afterEach(() => {
  delete (globalThis as unknown as { window?: unknown }).window
})

describe('i18n seam', () => {
  it('forwards a t captured before registration to the instance registered later', () => {
    // spinner/Spinner.vue does exactly this at module-evaluation time.
    const captured = i18n.global.t
    expect(captured('common.close')).toBe('common.close')

    setTinadecUiI18n({ global: { t: (key: string) => `zh:${key}` } } as never)
    expect(captured('common.close')).toBe('zh:common.close')

    setTinadecUiI18n(null)
    expect(captured('common.close')).toBe('common.close')
  })
})

describe('session context seam', () => {
  it('sends the host session context through the detach IPC', async () => {
    const detachPanel = vi.fn(async () => ({ tabId: 'tab-1', windowId: 7 }))
    fakeWindow.tinadec = { detachPanel }
    setSessionContext({
      sessionId: ref('ses_1'),
      projectPath: ref('C:/proj'),
      storageId: ref('sto_1'),
    })

    const { detach, detachedTabs } = useDetachedTabs()
    await expect(
      detach({ id: 'inst-1', descriptorId: 'browser', title: 'Browser' }, { url: 'x' }),
    ).resolves.toBe(true)

    expect(detachPanel).toHaveBeenCalledWith('inst-1', 'browser', 'Browser', {
      url: 'x',
      storageId: 'sto_1',
      sessionId: 'ses_1',
      projectPath: 'C:/proj',
    })
    expect(detachedTabs.value).toEqual([
      { tabId: 'tab-1', type: 'browser', title: 'Browser', windowId: 7 },
    ])
  })

  it('leaves the context keys undefined when no host registered a context', async () => {
    const detachPanel = vi.fn(async () => ({ tabId: 'tab-2', windowId: 8 }))
    fakeWindow.tinadec = { detachPanel }
    expect(getSessionContext()).toBeNull()

    const { detach } = useDetachedTabs()
    await detach({ id: 'inst-2', descriptorId: 'git', title: 'Git' })

    expect(detachPanel).toHaveBeenCalledWith('inst-2', 'git', 'Git', {
      storageId: undefined,
      sessionId: undefined,
      projectPath: undefined,
    })
  })

  it('exits maximize when the host session id changes', () => {
    const sessionId = ref('ses_a')
    setSessionContext({ sessionId, projectPath: ref(null), storageId: ref(null) })

    const store = useFeaturePanelMaximize()
    store.enterMaximize()
    expect(store.maximized.value).toBe(true)

    sessionId.value = 'ses_b'
    expect(store.maximized.value).toBe(false)
  })
})

describe('feature catalog seam', () => {
  const iconA = (() => null) as unknown as LucideIcon
  const iconB = (() => null) as unknown as LucideIcon
  const fallback = (() => null) as unknown as LucideIcon

  const entries: FeatureCatalogEntry[] = [
    { descriptorId: 'chat', titleKey: 't.chat', descKey: 'd.chat', icon: iconA, color: '#fff' },
    {
      descriptorId: 'git',
      titleKey: 't.git',
      descKey: 'd.git',
      icon: iconB,
      color: '#000',
      pages: ['code'],
    },
  ]

  it('serves nothing until the host registers a catalog', () => {
    expect(catalogEntriesForPage('home')).toEqual([])
    expect(featureIconFor('chat', fallback)).toBe(fallback)
  })

  it('serves only the registered entries, filtered by page', () => {
    setFeatureCatalog(entries)

    expect(catalogEntriesForPage('home').map((e) => e.descriptorId)).toEqual(['chat'])
    expect(catalogEntriesForPage('code').map((e) => e.descriptorId)).toEqual(['git'])
    expect(featureIconFor('git', fallback)).toBe(iconB)
    expect(featureIconFor('unknown', fallback)).toBe(fallback)
  })
})
