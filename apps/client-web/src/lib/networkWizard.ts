import { ref } from 'vue'
import type { P2pTransportHint } from '@denv/ui-core/generated/contracts.gen'
import { getActiveBaseUrl, normalizeServerBaseUrl } from './channelRegistry'
import { session } from './client'

export type NetworkWizardMode = 'tailscale' | 'cloudflare' | 'dual'

export interface NetworkWizardConfig {
  mode: NetworkWizardMode
  tailscaleHostname: string
  tailscaleAuthUrl: string
  tailscaleConnected: boolean
  cloudflareTunnelToken: string
  cloudflarePublicUrl: string
  cloudflareTurnToken: string
  cloudflareConnected: boolean
  preferDirectDataPlane: boolean
  transportPriority: P2pTransportHint[]
}

const STORAGE_KEY = 'denv_network_wizard_config_v1'

export const DEFAULT_TRANSPORT_PRIORITY: P2pTransportHint[] = [
  'lan',
  'tailscale',
  'ice',
  'relay',
]

function loadStoredConfig(): NetworkWizardConfig {
  const defaults: NetworkWizardConfig = {
    mode: 'dual',
    tailscaleHostname: 'denv-home',
    tailscaleAuthUrl: '',
    tailscaleConnected: false,
    cloudflareTunnelToken: '',
    cloudflarePublicUrl: '',
    cloudflareTurnToken: '',
    cloudflareConnected: false,
    preferDirectDataPlane: true,
    transportPriority: [...DEFAULT_TRANSPORT_PRIORITY],
  }
  try {
    if (typeof window === 'undefined') return defaults
    const raw = window.localStorage.getItem(STORAGE_KEY)
    if (!raw) return defaults
    const parsed = JSON.parse(raw) as Partial<NetworkWizardConfig>
    return {
      ...defaults,
      ...parsed,
      transportPriority:
        Array.isArray(parsed.transportPriority) && parsed.transportPriority.length > 0
          ? parsed.transportPriority
          : defaults.transportPriority,
    }
  } catch {
    return defaults
  }
}

export const networkWizardConfig = ref<NetworkWizardConfig>(loadStoredConfig())
export const networkWizardBusy = ref(false)
export const networkWizardStatus = ref<string | null>(null)
export const networkWizardError = ref<string | null>(null)

export function recommendedTransportOrder(mode: NetworkWizardMode): P2pTransportHint[] {
  if (mode === 'tailscale') return ['lan', 'tailscale', 'ice', 'relay']
  if (mode === 'cloudflare') return ['lan', 'ice', 'relay', 'tailscale']
  return ['lan', 'tailscale', 'ice', 'relay']
}

export function setNetworkWizardMode(mode: NetworkWizardMode): void {
  networkWizardConfig.value = {
    ...networkWizardConfig.value,
    mode,
    transportPriority: recommendedTransportOrder(mode),
  }
  persistNetworkWizardConfig()
}

export function persistNetworkWizardConfig(): void {
  try {
    if (typeof window !== 'undefined') {
      // Never store raw sensitive tokens in plain localStorage; only keep non-secret UX prefs
      const safe = {
        ...networkWizardConfig.value,
        cloudflareTunnelToken: '',
        cloudflareTurnToken: '',
      }
      window.localStorage.setItem(STORAGE_KEY, JSON.stringify(safe))
    }
  } catch {
    // Ignore storage error
  }
}

export async function applyNetworkWizardConfig(): Promise<{ ok: boolean; authUrl?: string }> {
  networkWizardBusy.value = true
  networkWizardError.value = null
  networkWizardStatus.value = null
  persistNetworkWizardConfig()
  const cfg = networkWizardConfig.value

  if (!session.accessToken) {
    networkWizardBusy.value = false
    networkWizardStatus.value =
      cfg.mode === 'tailscale'
        ? 'Tailscale tsnet mesh profile saved locally'
        : cfg.mode === 'cloudflare'
          ? 'Cloudflare Tunnel profile saved locally'
          : 'Dual control/data plane profile saved locally'
    return { ok: true }
  }

  try {
    const base = normalizeServerBaseUrl(getActiveBaseUrl())
    const url = base ? `${base.replace(/\/+$/, '')}/api/v1/netbridge/config` : '/api/v1/netbridge/config'
    const resp = await fetch(url, {
      method: 'PUT',
      headers: {
        Accept: 'application/json',
        'Content-Type': 'application/json',
        Authorization: `Bearer ${session.accessToken}`,
      },
      body: JSON.stringify({
        mode: cfg.mode,
        tailscale_hostname: cfg.tailscaleHostname,
        cloudflare_tunnel_token: cfg.cloudflareTunnelToken || undefined,
        cloudflare_public_url: cfg.cloudflarePublicUrl || undefined,
        cloudflare_turn_token: cfg.cloudflareTurnToken || undefined,
        prefer_direct_data_plane: cfg.preferDirectDataPlane,
        transport_priority: cfg.transportPriority,
      }),
    })
    if (resp.ok) {
      const data = (await resp.json().catch(() => ({}))) as {
        tailscale_auth_url?: string
        tailscale_connected?: boolean
        cloudflare_connected?: boolean
      }
      if (data.tailscale_auth_url) {
        networkWizardConfig.value.tailscaleAuthUrl = data.tailscale_auth_url
      }
      if (typeof data.tailscale_connected === 'boolean') {
        networkWizardConfig.value.tailscaleConnected = data.tailscale_connected
      }
      if (typeof data.cloudflare_connected === 'boolean') {
        networkWizardConfig.value.cloudflareConnected = data.cloudflare_connected
      }
      networkWizardStatus.value = 'Network connectivity profile applied'
      return { ok: true, authUrl: data.tailscale_auth_url }
    }
    // Graceful degradation if server netbridge endpoint is not enabled on this deployment
    networkWizardStatus.value = 'Profile saved locally (server netbridge endpoint unavailable)'
    return { ok: true }
  } catch (err: unknown) {
    networkWizardError.value = err instanceof Error ? err.message : String(err)
    return { ok: false }
  } finally {
    networkWizardBusy.value = false
  }
}

export function resetNetworkWizardForTest(): void {
  networkWizardConfig.value = {
    mode: 'dual',
    tailscaleHostname: 'denv-home',
    tailscaleAuthUrl: '',
    tailscaleConnected: false,
    cloudflareTunnelToken: '',
    cloudflarePublicUrl: '',
    cloudflareTurnToken: '',
    cloudflareConnected: false,
    preferDirectDataPlane: true,
    transportPriority: [...DEFAULT_TRANSPORT_PRIORITY],
  }
  networkWizardStatus.value = null
  networkWizardError.value = null
}
