#!/usr/bin/env node
// One-shot porter for the TinadecUI reuse package.
//
// Copies the TinadecUIE engine, the UIE skeleton, the 45 shadcn-style primitives,
// the five host composables, and optional reusable base components (such as
// MarkdownRender) out of TinadecOffice into packages/tinadec-ui/src, then
// rewrites Office alias imports to package-relative paths and writes the host
// seams (i18n, session context, feature catalog, window bridge, document ref).
//
// Usage:
//   bun scripts/port-tinadec-ui.mjs [--dry-run] [--with-markdown] [--components <list>]
//
// TinadecOffice is only ever READ. Re-running is idempotent: the destination
// src tree is wiped and rebuilt from source.

import {
  cpSync,
  existsSync,
  mkdirSync,
  readFileSync,
  readdirSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const officeRoot = path.resolve(
  process.env.TINADEC_OFFICE_ROOT ?? path.join(repoRoot, '..', 'TinadecOffice'),
)
const uiSrc = path.join(officeRoot, 'apps', 'TinadecUI', 'src')
const deskSrc = path.join(officeRoot, 'apps', 'desktop', 'src')
const dest = path.join(repoRoot, 'packages', 'tinadec-ui', 'src')

const cliArgs = process.argv.slice(2)
const dryRun = cliArgs.includes('--dry-run')
const requestedComponents = new Set()
if (cliArgs.includes('--with-markdown')) requestedComponents.add('markdown')
for (let i = 0; i < cliArgs.length; i += 1) {
  const arg = cliArgs[i]
  if (arg === '--components') {
    const raw = cliArgs[i + 1]
    if (!raw) throw new Error('--components requires a comma-separated list (e.g. markdown)')
    for (const token of raw.split(',').map((s) => s.trim().toLowerCase()).filter(Boolean)) {
      requestedComponents.add(token)
    }
    i += 1
  } else if (arg.startsWith('--components=')) {
    const raw = arg.slice('--components='.length)
    for (const token of raw.split(',').map((s) => s.trim().toLowerCase()).filter(Boolean)) {
      requestedComponents.add(token)
    }
  }
}

for (const required of [uiSrc, deskSrc]) {
  if (!existsSync(required)) {
    throw new Error(`TinadecOffice source not found: ${required}`)
  }
}

/** Optional reusable base component bundles synced from TinadecOffice desktop. */
const REUSABLE_BASE_COMPONENTS = {
  markdown: {
    verbatimFiles: [
      [path.join(deskSrc, 'lib', 'highlight.ts'), path.join('lib', 'highlight.ts')],
    ],
    rewrittenFiles: [
      [path.join(deskSrc, 'components', 'MarkdownRender.vue'), path.join('components', 'MarkdownRender.vue')],
      [path.join(deskSrc, 'components', 'MarkdownDiagram.vue'), path.join('components', 'MarkdownDiagram.vue')],
    ],
    seams: {
      'types/documentRef.ts': `// Minimal host-supplied document reference seam for MarkdownRender.vue.
export interface DocumentRef {
  path: string
  label?: string
  line?: number
}
`,
    },
  },
}

for (const name of requestedComponents) {
  if (!(name in REUSABLE_BASE_COMPONENTS)) {
    throw new Error(
      `Unknown --components entry '${name}'. Supported: ${Object.keys(REUSABLE_BASE_COMPONENTS).join(', ')}`,
    )
  }
}

// --- copy plan -------------------------------------------------------------

const VERBATIM_DIRS = [[path.join(uiSrc, 'engine'), 'engine']]

/** Copied wholesale, then alias-rewritten (no seam patches). */
const ALIAS_REWRITTEN_DIRS = [
  [path.join(deskSrc, 'components', 'ui'), path.join('components', 'ui')],
]

const VERBATIM_FILES = [
  [path.join(deskSrc, 'lib', 'utils.ts'), path.join('lib', 'utils.ts')],
  [path.join(deskSrc, 'lib', 'dropdownPlacement.ts'), path.join('lib', 'dropdownPlacement.ts')],
  [path.join(deskSrc, 'lib', 'perfFreezeProbe.ts'), path.join('lib', 'perfFreezeProbe.ts')],
  [path.join(deskSrc, 'types', 'background.ts'), path.join('types', 'background.ts')],
  [path.join(uiSrc, 'components', 'cardTitle.ts'), path.join('components', 'cardTitle.ts')],
  [path.join(uiSrc, 'components', 'useUie.ts'), path.join('components', 'useUie.ts')],
  [path.join(uiSrc, 'components', 'useUie.test.ts'), path.join('components', 'useUie.test.ts')],
  ...[...requestedComponents].flatMap((name) => REUSABLE_BASE_COMPONENTS[name].verbatimFiles),
]

const SKELETON_VUES = [
  'BrowserTabBar',
  'UieCanvas',
  'UieCardFrame',
  'UieCardHost',
  'UieColumn',
  'UieDock',
  'UieShell',
  'UieStack',
]

const REWRITTEN_FILES = [
  ...SKELETON_VUES.map((name) => [
    path.join(uiSrc, 'components', `${name}.vue`),
    path.join('components', `${name}.vue`),
  ]),
  [path.join(deskSrc, 'components', 'BrandLogo.vue'), path.join('components', 'BrandLogo.vue')],
  [
    path.join(deskSrc, 'components', 'TinadecCalligraphy.vue'),
    path.join('components', 'TinadecCalligraphy.vue'),
  ],
  [path.join(uiSrc, 'components', 'index.ts'), path.join('components', 'index.ts')],
  ...['useDockDrag', 'useDetachedTabs', 'useElementSize', 'useFeaturePanelMaximize', 'usePanelStyles'].map(
    (name) => [
      path.join(deskSrc, 'composables', `${name}.ts`),
      path.join('composables', `${name}.ts`),
    ],
  ),
  ...[...requestedComponents].flatMap((name) => REUSABLE_BASE_COMPONENTS[name].rewrittenFiles),
]

// --- rewrite tables --------------------------------------------------------

/** Office alias prefix -> package-relative target (prefix entries end with '/'). */
const ALIAS_PREFIXES = [
  ['@/lib/utils', 'lib/utils'],
  ['@/lib/dropdownPlacement', 'lib/dropdownPlacement'],
  ['@/lib/perfFreezeProbe', 'lib/perfFreezeProbe'],
  ['@/lib/highlight', 'lib/highlight'],
  ['@/lib/documentPath', 'types/documentRef'],
  ['@/types/background', 'types/background'],
  ['@/i18n', 'i18n'],
  ['@/composables/', 'composables/'],
]

/** Imports whose module is replaced by a seam, so the import line is deleted. */
const DROPPED_IMPORTS = [
  '@/components/AppHeader.vue',
  '@/components/chat/FloatingChatPip.vue',
  '@/controllers/HomeController',
  '@/lib/storageScope',
]

/** `@tinadec/ui` was the Office package name; resolve it per importing file. */
const TINADEC_UI_TARGETS = {
  'useDockDrag.ts': 'engine',
  'useFeaturePanelMaximize.ts': 'components/useUie',
}

const TEXT_EXTENSIONS = new Set(['.ts', '.vue', '.css'])

function escapeRegExp(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

function toSrcPrefix(relDest) {
  const dir = path.posix.dirname(relDest)
  if (dir === '.') return './'
  const up = path.posix.relative(dir, '.')
  return up === '' ? './' : `${up}/`
}

function rewriteImports(text, relDest) {
  const prefix = toSrcPrefix(relDest)
  const base = path.posix.basename(relDest)

  for (const spec of DROPPED_IMPORTS) {
    const re = new RegExp(
      `^import[^\\n]*from\\s*['"]${escapeRegExp(spec)}['"];?[\\t ]*\\n`,
      'm',
    )
    text = text.replace(re, '')
    if (text.includes(`'${spec}'`) || text.includes(`"${spec}"`)) {
      throw new Error(`failed to drop import ${spec} from ${relDest}`)
    }
  }

  return text.replace(/(from\s*)(['"])([^'"]+)\2/g, (match, fromKeyword, quote, spec) => {
    if (spec === '@tinadec/ui') {
      const target = TINADEC_UI_TARGETS[base]
      if (!target) throw new Error(`unmapped @tinadec/ui import in ${relDest}`)
      return `${fromKeyword}${quote}${prefix}${target}${quote}`
    }
    for (const [aliasPrefix, target] of ALIAS_PREFIXES) {
      const isPrefixEntry = aliasPrefix.endsWith('/')
      if (spec === aliasPrefix || (isPrefixEntry && spec.startsWith(aliasPrefix))) {
        const rest = isPrefixEntry ? spec.slice(aliasPrefix.length) : ''
        return `${fromKeyword}${quote}${prefix}${target}${rest}${quote}`
      }
    }
    return match
  })
}

function mustReplace(text, from, to, label) {
  if (!text.includes(from)) {
    throw new Error(`patch target not found (${label}): ${from.split('\n')[0]}`)
  }
  return text.replace(from, to)
}

function addSessionContextImport(text, relDest) {
  const re = /^(import[^\n]*from 'vue'\n)/m
  if (!re.test(text)) throw new Error(`no vue import to anchor sessionContext in ${relDest}`)
  return text.replace(re, "$1import { getSessionContext } from './sessionContext'\n")
}

// --- seam + patch application ---------------------------------------------

const PATCHES = {
  'components/UieShell.vue': (text) =>
    mustReplace(text, '<AppHeader />', '<slot name="header" />', 'UieShell header slot'),
  'components/UieCanvas.vue': (text) =>
    mustReplace(
      text,
      '<FloatingChatPip v-if="isHomeMaximized" :bounds="maximizedRect" />',
      '<slot name="pip" v-if="isHomeMaximized" :bounds="maximizedRect" />',
      'UieCanvas pip slot',
    ),
  'components/index.ts': (text) => {
    let next = mustReplace(
      text,
      "\n// --- Cards registry ---\nexport * from './cards'\n",
      '\n',
      'components barrel cards export',
    )
    next +=
      "\n// --- Brand marks ---\nexport { default as BrandLogo } from './BrandLogo.vue'\nexport { default as TinadecCalligraphy } from './TinadecCalligraphy.vue'\n"
    return next
  },
  'components/BrandLogo.vue': (text) => {
    let next = mustReplace(text, '<template vapor>', '<template>', 'BrandLogo standard template')
    next += '\n<style scoped>\n.brand-logo {\n  display: block;\n  flex-shrink: 0;\n}\n</style>\n'
    return next
  },
  'components/TinadecCalligraphy.vue': (text) =>
    `${text}\n<style scoped>\n.tinadec-calligraphy {\n  display: block;\n  flex-shrink: 0;\n}\n</style>\n`,
  'components/ui/button.vue': (text) =>
    mustReplace(
      text,
      `button.ui-button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
}`,
      `button.ui-button {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  white-space: nowrap;
}

button.ui-button :deep(svg) {
  flex-shrink: 0;
}`,
      'button.vue horizontal nowrap',
    ),
  'components/ui/badge.vue': (text) => {
    const next = text.replace('<template vapor>', '<template>')
    return `${next}\n<style scoped>\n[data-slot='badge'] {\n  display: inline-flex;\n  flex-direction: row;\n  flex-wrap: nowrap;\n  align-items: center;\n  white-space: nowrap;\n}\n\n[data-slot='badge'] :deep(svg) {\n  flex-shrink: 0;\n}\n</style>\n`
  },
  'components/ui/tabs.vue': (text) =>
    mustReplace(
      text,
      `.ui-tabs-list :deep(button),
.ui-tabs-list :deep([role="tab"]) {
  display: inline-flex;
  align-items: center;`,
      `.ui-tabs-list :deep(button),
.ui-tabs-list :deep([role="tab"]) {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;`,
      'tabs.vue horizontal nowrap',
    ),
  'components/ui/select-field.vue': (text) =>
    mustReplace(
      text,
      '<style scoped>\n.ui-pop-enter-active {',
      `<style scoped>
.ui-select {
  position: relative;
  width: 100%;
  min-width: 0;
}

.ui-select-trigger {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
  min-width: 0;
  height: var(--control-height-md, 34px);
  padding: 0 10px;
  border: 1px solid var(--border-input, var(--border-default));
  border-radius: var(--radius-control, 6px);
  background: var(--surface-input);
  color: var(--text-primary);
  font: inherit;
  font-size: 13px;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition: border-color 140ms ease, background-color 140ms ease, box-shadow 140ms ease;
}

.ui-select-trigger:hover:not(:disabled) {
  border-color: var(--border-input-focus, var(--accent-primary));
}

.ui-select-trigger:focus-visible {
  outline: none;
  border-color: var(--border-input-focus, var(--accent-primary));
  box-shadow: var(--focus-ring, var(--shadow-focus));
}

.ui-select-trigger:disabled {
  cursor: not-allowed;
  opacity: 0.55;
}

.ui-select-trigger :deep(svg) {
  flex-shrink: 0;
}

.ui-select-label {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.ui-select-label.is-placeholder {
  color: var(--text-muted);
}

.ui-select-chevron {
  flex-shrink: 0;
  opacity: 0.6;
  transition: transform 160ms ease;
}

.ui-select-chevron.is-open {
  transform: rotate(180deg);
}

.ui-select-menu {
  z-index: 9999;
  display: flex;
  flex-direction: column;
  max-height: 280px;
  overflow-y: var(--ui-select-overflow-y, visible);
  overflow-x: hidden;
  padding: 4px;
  overscroll-behavior: contain;
  border-radius: 8px;
  background: var(--surface-section);
  border: 1px solid var(--border-default);
  box-shadow: var(--shadow-panel);
}

.ui-select-option {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  width: 100%;
  padding: 7px 10px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 13px;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
}

.ui-select-option:hover,
.ui-select-option[data-active='true'] {
  background: var(--surface-hover);
}

.ui-select-option.is-selected {
  background: var(--surface-selected);
  font-weight: 600;
}

.ui-select-option.is-disabled,
.ui-select-option:disabled {
  color: var(--text-muted);
  cursor: not-allowed;
  background: transparent;
}

.ui-pop-enter-active {`,
      'select-field.vue base styles',
    ),
  'composables/useDetachedTabs.ts': (text) => {
    let next = addSessionContextImport(text, 'composables/useDetachedTabs.ts')
    next = mustReplace(
      next,
      `function withSessionContext(state: Record<string, unknown>): Record<string, unknown> {
  return {
    ...state,
    storageId: selectedStorageId(),
    sessionId: homeController.selectedSessionId.value,
    projectPath: homeController.currentProject.value?.path,
  }
}`,
      `function withSessionContext(state: Record<string, unknown>): Record<string, unknown> {
  const context = getSessionContext()
  return {
    ...state,
    storageId: context?.storageId.value,
    sessionId: context?.sessionId.value,
    projectPath: context?.projectPath.value,
  }
}`,
      'useDetachedTabs withSessionContext',
    )
    return next
  },
  'composables/useFeaturePanelMaximize.ts': (text) => {
    let next = addSessionContextImport(text, 'composables/useFeaturePanelMaximize.ts')
    next = mustReplace(
      next,
      `  if (!coreScope) {
    const scope = effectScope(true)
    scope.run(() => {
      watch(
        () => homeController.selectedSessionId.value,
        (nextId, prevId) => {
          if (maximized.value && nextId !== prevId) {
            exitMaximize()
          }
        },
        { flush: 'sync' },
      )
    })
    coreScope = scope
  }`,
      `  if (!coreScope) {
    const context = getSessionContext()
    if (context) {
      const scope = effectScope(true)
      scope.run(() => {
        watch(
          () => context.sessionId.value,
          (nextId, prevId) => {
            if (maximized.value && nextId !== prevId) {
              exitMaximize()
            }
          },
          { flush: 'sync' },
        )
      })
      coreScope = scope
    }
  }`,
      'useFeaturePanelMaximize session watch',
    )
    return next
  },
}

const SEAM_FILES = {
  'i18n.ts': `import type { I18n } from 'vue-i18n'

// Host-registered vue-i18n bridge.
//
// The primitives only ever read \`i18n.global.t\`. spinner/Spinner.vue captures
// \`i18n.global.t\` at module-evaluation time, so \`global.t\` has to be a stable
// delegate that forwards to whichever instance the host registers later — a
// getter returning the instance method would leave the captured function
// pointing at nothing.
//
// The default export is deliberately narrower than \`I18n\`: vue-i18n types
// \`global.t\` as a union of composer and legacy translations, which TS refuses
// to call.

export type Translate = (key: string, ...args: unknown[]) => string

export interface TinadecUiI18n {
  global: { t: Translate }
}

let instance: TinadecUiI18n | null = null

export function setTinadecUiI18n(next: I18n | null): void {
  instance = next as unknown as TinadecUiI18n | null
}

const t: Translate = (key, ...args) => (instance ? instance.global.t(key, ...args) : key)

const i18n: TinadecUiI18n = { global: { t } }

export default i18n
`,
  'composables/sessionContext.ts': `import type { Ref } from 'vue'

// Host-supplied session identity for the window-level capabilities the UIE
// skeleton exposes (detached panel windows, feature-panel maximize). The
// package owns the behaviour; the host owns the data.

export interface SessionContext {
  sessionId: Ref<string | null>
  projectPath: Ref<string | null>
  storageId: Ref<string | null>
}

let current: SessionContext | null = null

export function setSessionContext(next: SessionContext | null): void {
  current = next
}

export function getSessionContext(): SessionContext | null {
  return current
}
`,
  'components/featureCatalog.ts': `import type { LucideIcon } from '@lucide/vue'
import type { UiePageId } from '../engine/types'

// Host-registered feature catalog. The skeleton only needs the two lookups
// below; the entries themselves (ids, i18n keys, icons, colours) belong to the
// host app, so nothing here is hard-coded.

export type FeatureCatalogGroup = 'dev' | 'gov' | 'system'

export interface FeatureCatalogEntry {
  descriptorId: string
  titleKey: string
  descKey: string
  icon: LucideIcon
  color: string
  group?: FeatureCatalogGroup
  pages?: readonly UiePageId[]
  badge?: () => number
}

let entries: readonly FeatureCatalogEntry[] = []
let iconsByDescriptor = new Map<string, LucideIcon>()

export function setFeatureCatalog(next: readonly FeatureCatalogEntry[]): void {
  entries = next
  iconsByDescriptor = new Map(next.map((entry) => [entry.descriptorId, entry.icon]))
}

export function catalogEntriesForPage(pageId: UiePageId): FeatureCatalogEntry[] {
  return entries.filter((entry) => (entry.pages ?? ['home']).includes(pageId))
}

export function featureIconFor(descriptorId: string, fallback: LucideIcon): LucideIcon {
  return iconsByDescriptor.get(descriptorId) ?? fallback
}
`,
  'types/windowBridge.d.ts': `// The subset of the optional \`window.tinadec\` host bridge the ported composables
// call. A host that ships its own preload augments \`TinadecUiWindowBridge\`
// instead of redeclaring \`Window.tinadec\`, so the two declarations merge.

export interface TinadecUiWindowBridge {
  detachPanel?: (
    tabId: string,
    type: string,
    title: string,
    state: Record<string, unknown>,
  ) => Promise<{ windowId: number; tabId: string } | null>
  focusPanelWindow?: (windowId: number) => void
  getCursorScreen?: () => Promise<{ x: number; y: number }>
  getMainBounds?: () => Promise<{ x: number; y: number; width: number; height: number } | null>
  onPanelReattach?: (
    callback: (data: {
      tabId: string
      type: string
      title: string
      state: Record<string, unknown>
    }) => void,
  ) => () => void
  onPanelClosed?: (
    callback: (data: {
      windowId: number
      tabId: string
      type: string
      title: string
      state: Record<string, unknown>
    }) => void,
  ) => () => void
}

declare global {
  interface Window {
    tinadec?: TinadecUiWindowBridge
  }
}

export {}
`,
  'index.ts': `// @denv/tinadec-ui — public barrel.
//
// Modules:
//   - engine (TinadecUIE) — the pure-TS layout engine + persistence (DOM-free).
//   - components — the Vue render components that realize the engine, useUie,
//     and the host-registered feature catalog. Depends one-way on the engine.
//   - primitives — reachable as \`@denv/tinadec-ui/ui\` (kept out of this barrel
//     so the engine and primitive names can never collide).
//
// Note: the engine's layout-model types \`UieColumn\`/\`UieStack\` and the
// components' \`UieColumn\`/\`UieStack\` Vue components share names. The explicit
// component re-exports below shadow the type-only names, so the package root
// exports the components; the types remain importable from
// \`@denv/tinadec-ui/engine\`.

export * from './engine'
export {
  FRACTIONAL_KEY_ALPHABET,
  isValidFractionalKey,
  compareFractionalKeys,
  generateKeyBetween,
  generateNKeysBetween,
} from './engine/spatialFractionalIndex'
export {
  compareLwwTimestamps,
  LocalLoopbackSyncAdapter,
  SpatialMultiplayerDocument,
  importLegacySpatialLayout,
  exportToSpatialLayout,
  type SpatialObjectKind,
  type SpatialLwwTimestamp,
  type SpatialDocObject,
  type SpatialPropertyOp,
  type SpatialRejectedOp,
  type SpatialAckPayload,
  type SpatialRemoteDelta,
  type SpatialViewportState,
  type SpatialCollaboratorPresence,
  type SpatialPresenceUpdate,
  type SpatialSyncFrame,
  type ISpatialSyncAdapter,
  type ExternalCrdtSyncContract,
  type UpsertSpatialObjectInput,
  type SpatialMoveChange,
  type SpatialMultiplayerDocumentOptions,
  type SpatialSnapshotInput,
  type LocalLoopbackSyncOptions,
} from './engine/spatialDocument'
export {
  computeSmartGuides,
  alignRects,
  distributeRects,
  computeBoundingSectionRect,
  type SpatialRect,
  type SmartGuideLine,
  type SmartGuidesResult,
  type SpatialAlignMode,
  type SpatialDistributeAxis,
} from './engine/spatialSmartGuides'
export * from './components'
export { default as UieColumn } from './components/UieColumn.vue'
export { default as UieStack } from './components/UieStack.vue'

// --- host seams ---
export * from './components/featureCatalog'
export * from './composables/sessionContext'
export { setTinadecUiI18n } from './i18n'
`,
}

for (const name of requestedComponents) {
  Object.assign(SEAM_FILES, REUSABLE_BASE_COMPONENTS[name].seams)
}

// --- execution -------------------------------------------------------------

if (dryRun) {
  for (const [from] of [...VERBATIM_DIRS, ...ALIAS_REWRITTEN_DIRS, ...VERBATIM_FILES, ...REWRITTEN_FILES]) {
    if (!existsSync(from)) {
      throw new Error(`TinadecOffice source missing: ${from}`)
    }
  }
  const bundles = [...requestedComponents]
  process.stdout.write(
    `[port-tinadec-ui] DRY RUN -> ${dest}\n` +
      `  dirs: ${VERBATIM_DIRS.length + ALIAS_REWRITTEN_DIRS.length}, verbatimFiles: ${VERBATIM_FILES.length}, rewrittenFiles: ${REWRITTEN_FILES.length}, seams: ${Object.keys(SEAM_FILES).length}\n` +
      `  optional components: ${bundles.length > 0 ? bundles.join(', ') : '(none; pass --with-markdown to include MarkdownRender)'}\n`,
  )
  process.exit(0)
}

// Wipe the destination contents rather than the directory itself: on Windows a
// directory that is any process's cwd cannot be removed, but its entries can.
mkdirSync(dest, { recursive: true })
for (const entry of readdirSync(dest)) {
  rmSync(path.join(dest, entry), { recursive: true, force: true })
}

for (const [from, to] of [...VERBATIM_DIRS, ...ALIAS_REWRITTEN_DIRS]) {
  cpSync(from, path.join(dest, to), { recursive: true })
}

for (const [from, to] of [...VERBATIM_FILES, ...REWRITTEN_FILES]) {
  const target = path.join(dest, to)
  mkdirSync(path.dirname(target), { recursive: true })
  cpSync(from, target)
}

function* walk(dir) {
  for (const entry of readdirSync(dir)) {
    const full = path.join(dir, entry)
    if (statSync(full).isDirectory()) yield* walk(full)
    else yield full
  }
}

const REWRITTEN_TARGETS = new Set(
  REWRITTEN_FILES.map(([, to]) => to.split(path.sep).join('/')),
)
const ALIAS_REWRITTEN_PREFIXES = ALIAS_REWRITTEN_DIRS.map(([, to]) =>
  to.split(path.sep).join('/'),
)
const VERBATIM_TARGETS = new Map(
  [...VERBATIM_DIRS, ...VERBATIM_FILES].map(([from, to]) => [
    to.split(path.sep).join('/'),
    from,
  ]),
)

function needsAliasRewrite(relDest) {
  return (
    REWRITTEN_TARGETS.has(relDest) ||
    ALIAS_REWRITTEN_PREFIXES.some((prefix) => relDest.startsWith(`${prefix}/`))
  )
}

function normalizeEol(text) {
  return text.replace(/\r\n/g, '\n')
}

let rewritten = 0
for (const full of walk(dest)) {
  if (!TEXT_EXTENSIONS.has(path.extname(full))) continue
  const relDest = path.relative(dest, full).split(path.sep).join('/')
  // TinadecOffice's working tree is CRLF; Denv normalizes to LF (`* text=auto`).
  let text = normalizeEol(readFileSync(full, 'utf8'))

  if (needsAliasRewrite(relDest)) {
    text = rewriteImports(text, relDest)
    if (REWRITTEN_TARGETS.has(relDest) && relDest.startsWith('components/')) {
      text = text.replaceAll("'./cards/home/featureCatalog'", "'./featureCatalog'")
    }
    const patch = PATCHES[relDest]
    if (patch) text = patch(text)
    rewritten += 1
  }

  writeFileSync(full, text)
}

for (const [rel, content] of Object.entries(SEAM_FILES)) {
  const target = path.join(dest, ...rel.split('/'))
  mkdirSync(path.dirname(target), { recursive: true })
  writeFileSync(target, content)
}

// --- postconditions --------------------------------------------------------

// Every verbatim copy must be byte-identical to TinadecOffice once CRLF is
// normalized away — otherwise a future Office edit silently diverges here.
let verbatimChecked = 0
for (const full of walk(dest)) {
  if (!TEXT_EXTENSIONS.has(path.extname(full))) continue
  const relDest = path.relative(dest, full).split(path.sep).join('/')
  const owner = [...VERBATIM_TARGETS].find(
    ([to]) => relDest === to || relDest.startsWith(`${to}/`),
  )
  if (!owner) continue
  const [to, from] = owner
  const srcFile = path.join(from, relDest.slice(to.length).replace(/^\//, ''))
  const expected = normalizeEol(readFileSync(srcFile, 'utf8'))
  if (expected !== readFileSync(full, 'utf8')) {
    throw new Error(`verbatim drift in ${relDest}`)
  }
  verbatimChecked += 1
}

const FORBIDDEN_RESIDUALS = [
  [/from ['"]@\//, 'unrewritten @/ alias import'],
  [/from ['"]@tinadec\//, 'unrewritten @tinadec/ import'],
  [/from ['"]\.\/cards\//, 'residual ./cards/ import'],
  [/homeController/, 'residual Office HomeController reference'],
  [/selectedStorageId/, 'residual Office storageScope reference'],
  [/<AppHeader\s*\/>/, 'residual AppHeader usage'],
  [/<FloatingChatPip\b/, 'residual FloatingChatPip usage'],
]

let files = 0
for (const full of walk(dest)) {
  files += 1
  if (!TEXT_EXTENSIONS.has(path.extname(full))) continue
  const relDest = path.relative(dest, full).split(path.sep).join('/')
  const text = readFileSync(full, 'utf8')
  for (const [pattern, label] of FORBIDDEN_RESIDUALS) {
    if (pattern.test(text)) {
      throw new Error(`${label} in ${relDest} (pattern ${pattern})`)
    }
  }
}

process.stdout.write(
  `ported tinadec-ui: ${files} files, ${verbatimChecked} verbatim-verified, ${rewritten} rewritten, ${Object.keys(SEAM_FILES).length} seams\n`,
)
