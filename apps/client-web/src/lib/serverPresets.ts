import { normalizeServerBaseUrl } from './channelRegistry'
import { ApiRequestError, getSetupStatus, type SetupStatusDto } from './realApi'

export const DEFAULT_OFFICIAL_HUB_URL = 'https://denv.lincube.top'
export const DEFAULT_LOCAL_DEBUG_URL = 'http://127.0.0.1:8090'
export const PRESET_SERVER_STORAGE_KEY = 'denv_default_server_url'

export type HostingPlatformKind =
  | 'vercel'
  | 'netlify'
  | 'edgeone'
  | 'cloudflare'
  | 'local'
  | 'custom'

export interface ServerPresetEntry {
  id: 'official' | 'local' | 'saved' | 'env'
  labelZh: string
  labelEn: string
  descZh: string
  descEn: string
  url: string
}

export interface ServerProbeResult {
  ok: boolean
  normalizedUrl: string
  latencyMs: number
  status?: SetupStatusDto
  errorKind?: 'invalid_url' | 'cors_or_network' | 'not_denv_backend' | 'server_error'
  message: string
  corsHintOrigin?: string
}

declare global {
  interface Window {
    __DENV_CONFIG__?: {
      defaultServerUrl?: string
      officialHubUrl?: string
    }
  }
}

export function getBuildPresetServerUrl(): string {
  const fromEnv =
    typeof import.meta !== 'undefined' && import.meta.env
      ? (import.meta.env.VITE_DEFAULT_SERVER_URL as string | undefined)
      : undefined
  return normalizeServerBaseUrl(fromEnv || '')
}

export function getOfficialHubPresetUrl(): string {
  const fromRuntime =
    typeof window !== 'undefined' ? window.__DENV_CONFIG__?.officialHubUrl : undefined
  const fromEnv =
    typeof import.meta !== 'undefined' && import.meta.env
      ? (import.meta.env.VITE_OFFICIAL_HUB_URL as string | undefined)
      : undefined
  return normalizeServerBaseUrl(fromRuntime || fromEnv || DEFAULT_OFFICIAL_HUB_URL) || DEFAULT_OFFICIAL_HUB_URL
}

export function readSavedPresetServerUrl(): string {
  if (typeof window === 'undefined' || !window.localStorage) return ''
  try {
    return normalizeServerBaseUrl(window.localStorage.getItem(PRESET_SERVER_STORAGE_KEY) || '')
  } catch {
    return ''
  }
}

export function savePresetServerUrl(rawUrl: string): string {
  const normalized = normalizeServerBaseUrl(rawUrl)
  if (typeof window === 'undefined' || !window.localStorage) return normalized
  try {
    if (normalized) {
      window.localStorage.setItem(PRESET_SERVER_STORAGE_KEY, normalized)
    } else {
      window.localStorage.removeItem(PRESET_SERVER_STORAGE_KEY)
    }
  } catch {
    // Ignore private-mode storage quota errors.
  }
  return normalized
}

export function clearSavedPresetServerUrl(): void {
  savePresetServerUrl('')
}

export function readServerParamFromUrl(): string {
  if (typeof window === 'undefined' || !window.location?.search) return ''
  try {
    const params = new URLSearchParams(window.location.search)
    return normalizeServerBaseUrl(params.get('server') || '')
  } catch {
    return ''
  }
}

/**
 * Resolves the preset default backend server URL for standalone static deployments
 * (Vercel, Netlify, EdgeOne Pages, Cloudflare Pages) in priority order:
 * 1. Explicit `?server=` URL parameter
 * 2. Browser-saved user preset (`localStorage['denv_default_server_url']`)
 * 3. Runtime injected `window.__DENV_CONFIG__.defaultServerUrl`
 * 4. Build-time env `VITE_DEFAULT_SERVER_URL`
 * 5. Empty string `''` (same-origin embedded Go binary)
 */
export function resolvePresetDefaultServerUrl(): string {
  const fromQuery = readServerParamFromUrl()
  if (fromQuery) return fromQuery

  const fromStorage = readSavedPresetServerUrl()
  if (fromStorage) return fromStorage

  const fromRuntime =
    typeof window !== 'undefined'
      ? normalizeServerBaseUrl(window.__DENV_CONFIG__?.defaultServerUrl || '')
      : ''
  if (fromRuntime) return fromRuntime

  return getBuildPresetServerUrl()
}

export function detectHostingPlatform(hostname?: string): HostingPlatformKind {
  const host = (
    hostname ??
    (typeof window !== 'undefined' ? window.location?.hostname || '' : '')
  )
    .trim()
    .toLowerCase()
  if (!host) return 'custom'
  if (host === 'localhost' || host === '127.0.0.1' || host === '[::1]') return 'local'
  if (host.endsWith('.vercel.app')) return 'vercel'
  if (host.endsWith('.netlify.app')) return 'netlify'
  if (host.endsWith('.edgeone.app') || host.endsWith('.edgeone.cool') || host.endsWith('.eo-edge.com')) {
    return 'edgeone'
  }
  if (host.endsWith('.pages.dev') || host.endsWith('.workers.dev')) return 'cloudflare'
  return 'custom'
}

export function hostingPlatformLabel(kind: HostingPlatformKind): string {
  switch (kind) {
    case 'vercel':
      return 'Vercel'
    case 'netlify':
      return 'Netlify'
    case 'edgeone':
      return 'Tencent EdgeOne Pages'
    case 'cloudflare':
      return 'Cloudflare Pages'
    case 'local':
      return 'Localhost'
    default:
      return 'Static Web Host'
  }
}

export function buildServerPresetEntries(): ServerPresetEntry[] {
  const officialUrl = getOfficialHubPresetUrl()
  const envUrl = getBuildPresetServerUrl()
  const savedUrl = readSavedPresetServerUrl()
  const list: ServerPresetEntry[] = []

  if (envUrl && envUrl !== officialUrl && envUrl !== DEFAULT_LOCAL_DEBUG_URL) {
    list.push({
      id: 'env',
      labelZh: '平台预设后端',
      labelEn: 'Configured Preset',
      descZh: '来自 VITE_DEFAULT_SERVER_URL 环境变量',
      descEn: 'From VITE_DEFAULT_SERVER_URL env',
      url: envUrl,
    })
  }
  if (savedUrl && savedUrl !== envUrl && savedUrl !== officialUrl && savedUrl !== DEFAULT_LOCAL_DEBUG_URL) {
    list.push({
      id: 'saved',
      labelZh: '上次保存的服务器',
      labelEn: 'Saved Server',
      descZh: '本浏览器已记住的默认后端入口',
      descEn: 'Remembered in this browser',
      url: savedUrl,
    })
  }

  list.push(
    {
      id: 'official',
      labelZh: 'Tinadec 官方云中心',
      labelEn: 'Tinadec Official Cloud',
      descZh: '免自备服务器，GitHub 登录即开通云工作区',
      descEn: 'Zero-server setup with GitHub unified login',
      url: officialUrl,
    },
    {
      id: 'local',
      labelZh: '本地开发调试',
      labelEn: 'Local Debug Server',
      descZh: '连接本机运行的 denv-selfhost 8090 端口',
      descEn: 'Connect to local denv-selfhost on port 8090',
      url: DEFAULT_LOCAL_DEBUG_URL,
    },
  )

  return list
}

export function buildCorsFixCommand(origin?: string): string {
  const resolvedOrigin = (
    origin ??
    (typeof window !== 'undefined' ? window.location?.origin || '' : '')
  ).replace(/\/+$/, '')
  return `DENV_CORS_ORIGINS=${resolvedOrigin || 'https://your-frontend-domain.com'}`
}

export async function probeServerEndpoint(rawUrl: string): Promise<ServerProbeResult> {
  const trimmed = rawUrl.trim()
  if (trimmed !== '') {
    if (!/^https?:\/\/\S+/i.test(trimmed)) {
      return {
        ok: false,
        normalizedUrl: '',
        latencyMs: 0,
        errorKind: 'invalid_url',
        message: 'Please enter a valid http:// or https:// server URL.',
      }
    }
    try {
      const parsed = new URL(trimmed)
      if (!parsed.hostname) {
        throw new Error('Missing hostname')
      }
    } catch {
      return {
        ok: false,
        normalizedUrl: '',
        latencyMs: 0,
        errorKind: 'invalid_url',
        message: 'Please enter a valid http:// or https:// server URL.',
      }
    }
  }
  const normalizedUrl = normalizeServerBaseUrl(trimmed)

  const start = Date.now()
  try {
    const status = await getSetupStatus({ baseUrl: normalizedUrl })
    const latencyMs = Math.max(1, Date.now() - start)
    if (!status || typeof status.initialized !== 'boolean') {
      return {
        ok: false,
        normalizedUrl,
        latencyMs,
        errorKind: 'not_denv_backend',
        message: 'Target responded, but did not return a valid TinadecDenv /api/v1/setup/status payload.',
      }
    }
    return {
      ok: true,
      normalizedUrl,
      latencyMs,
      status,
      message: status.initialized
        ? `Connected (${status.channel_name || status.workspace_name || status.host_mode || 'TinadecDenv'})`
        : 'Connected to an uninitialized denv-selfhost instance. Ready for setup wizard.',
    }
  } catch (err: unknown) {
    const latencyMs = Math.max(1, Date.now() - start)
    const origin = typeof window !== 'undefined' ? window.location?.origin || '' : ''
    if (err instanceof ApiRequestError) {
      if (err.code === 'invalid_json_response' || err.status === 404) {
        return {
          ok: false,
          normalizedUrl,
          latencyMs,
          errorKind: 'not_denv_backend',
          message: err.message || 'Endpoint did not return a TinadecDenv API JSON response.',
        }
      }
      if (err.status >= 500) {
        return {
          ok: false,
          normalizedUrl,
          latencyMs,
          errorKind: 'server_error',
          message: err.message || `Server returned HTTP ${err.status}.`,
        }
      }
    }
    return {
      ok: false,
      normalizedUrl,
      latencyMs,
      errorKind: 'cors_or_network',
      message: err instanceof Error ? err.message : 'Network or CORS error while reaching server.',
      corsHintOrigin: origin,
    }
  }
}
