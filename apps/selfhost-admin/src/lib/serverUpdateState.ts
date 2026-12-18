import { computed, readonly, ref } from 'vue'
import type { HealthResponse } from '@/lib/api'

export type ServerAdminUpdateSeverity = 'normal' | 'recommended' | 'protocol_incompatible'

export interface ServerAdminUpdateState {
  currentVersion?: string
  targetVersion: string
  severity?: ServerAdminUpdateSeverity
  publishedAt?: string
  summary?: string
  highlights?: string[]
  upgradeCommand?: string
  releaseNotesUrl?: string
}

export interface LocalServerVersionInfo {
  serverVersion: string | null
  protocolVersion: string | null
  service: string | null
}

/**
 * Reserved reactive state for Self-Host Admin server update reminders.
 *
 * STRICT INVARIANT: ZERO outbound network version checks are performed here.
 * Default value is strictly `null`, so all update banners/cards stay completely hidden
 * until a real updater/host populates this contract in the future.
 */
const updateStateRef = ref<ServerAdminUpdateState | null>(null)
const dismissedVersionRef = ref<string | null>(null)

export function formatVersionTag(raw?: string | number | null): string | null {
  if (raw === undefined || raw === null) return null
  const trimmed = String(raw).trim()
  if (!trimmed) return null
  return trimmed.startsWith('v') || trimmed.startsWith('V') ? trimmed : `v${trimmed}`
}

/**
 * Strictly validates a release-notes URL, allowing ONLY `http:` and `https:` schemes.
 * Rejects `javascript:`, `data:`, `file:`, `vbscript:`, or malformed URLs.
 */
export function resolveSafeReleaseNotesUrl(raw?: string | null): string | null {
  if (!raw) return null
  const trimmed = raw.trim()
  if (!trimmed) return null
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return null
    }
    return parsed.href
  } catch {
    return null
  }
}

export function resolveLocalServerVersion(
  health?: Pick<HealthResponse, 'service' | 'server_version' | 'protocol_version'> | null,
): LocalServerVersionInfo {
  const serverVersion = formatVersionTag(health?.server_version)
  const protocolRaw =
    health?.protocol_version !== undefined && health?.protocol_version !== null
      ? String(health.protocol_version).trim()
      : ''
  const protocolVersion = protocolRaw ? formatVersionTag(protocolRaw) : null
  const service = health?.service?.trim() || null
  return {
    serverVersion,
    protocolVersion,
    service,
  }
}

export function resolveSeverityLabel(severity?: ServerAdminUpdateSeverity): string {
  if (severity === 'protocol_incompatible') return '协议版本需升级'
  if (severity === 'recommended') return '建议尽早更新'
  return '新版本可用'
}

export function resolveSeverityPillClass(severity?: ServerAdminUpdateSeverity): string {
  if (severity === 'protocol_incompatible') return 'status-pill--danger'
  if (severity === 'recommended') return 'status-pill--warn'
  return 'status-pill--info'
}

export function setServerUpdateState(next: ServerAdminUpdateState | null): void {
  updateStateRef.value = next
  if (!next || (dismissedVersionRef.value && dismissedVersionRef.value !== next.targetVersion)) {
    dismissedVersionRef.value = null
  }
}

export function dismissServerUpdate(): void {
  if (updateStateRef.value?.targetVersion) {
    dismissedVersionRef.value = updateStateRef.value.targetVersion
  }
}

export function resetServerUpdateState(): void {
  updateStateRef.value = null
  dismissedVersionRef.value = null
}

export function useServerUpdateState() {
  const visibleUpdate = computed<ServerAdminUpdateState | null>(() => {
    const state = updateStateRef.value
    if (!state || !state.targetVersion.trim()) return null
    if (dismissedVersionRef.value === state.targetVersion) return null
    return state
  })

  const hasUpdate = computed(() => visibleUpdate.value !== null)

  return {
    updateState: readonly(updateStateRef),
    dismissedVersion: readonly(dismissedVersionRef),
    visibleUpdate,
    hasUpdate,
    setServerUpdateState,
    dismissServerUpdate,
    resetServerUpdateState,
  }
}
