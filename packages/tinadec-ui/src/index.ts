// @denv/tinadec-ui — public barrel.
//
// Modules:
//   - engine (TinadecUIE) — the pure-TS layout engine + persistence (DOM-free).
//   - components — the Vue render components that realize the engine, useUie,
//     and the host-registered feature catalog. Depends one-way on the engine.
//   - primitives — reachable as `@denv/tinadec-ui/ui` (kept out of this barrel
//     so the engine and primitive names can never collide).
//
// Note: the engine's layout-model types `UieColumn`/`UieStack` and the
// components' `UieColumn`/`UieStack` Vue components share names. The explicit
// component re-exports below shadow the type-only names, so the package root
// exports the components; the types remain importable from
// `@denv/tinadec-ui/engine`.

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
export { default as UiResizeHandle } from './components/ui/resize-handle.vue'
export { default as ResizeHandle } from './components/ui/resize-handle.vue'

// --- host seams ---
export * from './components/featureCatalog'
export * from './composables/sessionContext'
export { setTinadecUiI18n } from './i18n'
