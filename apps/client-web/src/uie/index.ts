import {
  buildPreset,
  createCardRegistry,
  createLayerStore,
  createUieInstanceId,
  initUie,
  type UiePageId,
  type UieStore,
} from '@denv/tinadec-ui'
import { createLocalLayoutAdapter } from './layoutAdapter'

/**
 * Shared TinadecUIE initializer for dockable workspace views.
 *
 * Settings moved to a dedicated two-column card shell (`SettingsPage.vue`) so
 * the legacy `settingsNav` / `settingsContent` draggable UIE cards are retired.
 * This entry stays clean and ready for other UIE-hosted views.
 */
export function initDenvUie(initialPage: UiePageId = 'home'): UieStore {
  const registry = createCardRegistry()
  return initUie({
    registry,
    componentFor: (descriptorId) => registry.get(descriptorId)?.component,
    initialSnapshot: buildPreset(initialPage, { nextInstanceId: createUieInstanceId }),
    persistence: { store: createLayerStore(createLocalLayoutAdapter()) },
  })
}
