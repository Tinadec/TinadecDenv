import type { AdminIntegrationsSummary, AdminOidcProviderItem } from '@/lib/api'

/**
 * Builds the next OIDC config payload when adding or editing a provider.
 * Preserves the current OIDC master switch (`current.enabled`) without
 * silently forcing it on when an admin edits providers while OIDC is disabled.
 */
export function buildOidcProviderSavePayload(
  current: Pick<AdminIntegrationsSummary['oidc'], 'enabled' | 'providers'>,
  entry: AdminOidcProviderItem,
  editingIndex: number | null,
): { enabled: boolean; providers: AdminOidcProviderItem[] } {
  const nextList = [...current.providers]
  if (editingIndex !== null && editingIndex >= 0 && editingIndex < nextList.length) {
    nextList[editingIndex] = entry
  } else {
    nextList.push(entry)
  }
  return {
    enabled: Boolean(current.enabled),
    providers: nextList,
  }
}
