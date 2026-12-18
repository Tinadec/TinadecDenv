import {
  API_ROUTE_SPECS,
  type ApiRouteSpec,
  type ProblemDetails,
} from '../generated/contracts.gen'

export type ApiRouteName = (typeof API_ROUTE_SPECS)[number]['name']
export type ApiScope = ApiRouteSpec['scope']

export interface RestCallOptions<TBody> {
  path?: Record<string, string | number>
  query?: Record<string, string | number | boolean | undefined>
  body?: TBody
  signal?: AbortSignal
}

export class DenvApiError extends Error {
  readonly code: string
  readonly status: number
  readonly problem: ProblemDetails | null

  constructor(message: string, status: number, problem: ProblemDetails | null) {
    super(message)
    this.name = 'DenvApiError'
    this.status = status
    this.code = problem?.code ?? `http_${status}`
    this.problem = problem
  }
}

export interface RestClient {
  call<TResponse, TBody = never>(
    name: ApiRouteName,
    options?: RestCallOptions<TBody>,
  ): Promise<TResponse>
}

export interface RestClientConfig {
  baseUrl: string
  /** Desktop routes channel-scoped calls through the daemon proxy. */
  resolvePath?: (spec: ApiRouteSpec, pathParams: Record<string, string | number>) => string
  getAccessToken?: () => string | null
  onUnauthorized?: (error: DenvApiError) => void
  fetchImpl?: typeof fetch
}

const SPEC_BY_NAME = new Map<string, ApiRouteSpec>(API_ROUTE_SPECS.map((spec) => [spec.name, spec]))

function fillPath(template: string, params: Record<string, string | number>): string {
  return template.replace(/\{(\w+)\}/g, (whole, key: string) => {
    const value = params[key]
    if (value === undefined) throw new Error(`Missing path parameter "${key}" for ${template}`)
    return encodeURIComponent(String(value))
  })
}

export { fillPath }

function buildQuery(query: RestCallOptions<unknown>['query']): string {
  if (!query) return ''
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined) continue
    search.set(key, String(value))
  }
  const encoded = search.toString()
  return encoded === '' ? '' : `?${encoded}`
}

function joinUrl(baseUrl: string, path: string): string {
  if (/^https?:\/\//.test(path)) return path
  if (baseUrl === '') return path
  return `${baseUrl.replace(/\/$/, '')}${path}`
}

export function createRestClient(config: RestClientConfig): RestClient {
  const doFetch = config.fetchImpl ?? globalThis.fetch

  return {
    async call<TResponse, TBody = never>(
      name: ApiRouteName,
      options: RestCallOptions<TBody> = {},
    ): Promise<TResponse> {
      const spec = SPEC_BY_NAME.get(name)
      if (!spec) throw new Error(`Unknown API route "${name}"`)
      if (spec.method === 'WS' || spec.method === 'SSE') {
        throw new Error(`Route "${name}" is ${spec.method} and cannot be called over REST`)
      }

      const pathParams = options.path ?? {}
      const resolved = config.resolvePath
        ? config.resolvePath(spec, pathParams)
        : fillPath(spec.path, pathParams)
      const url = joinUrl(config.baseUrl, resolved) + buildQuery(options.query)

      const headers: Record<string, string> = { Accept: 'application/json' }
      const token = config.getAccessToken?.()
      if (token) headers.Authorization = `Bearer ${token}`
      if (options.body !== undefined) headers['Content-Type'] = 'application/json'

      const response = await doFetch(url, {
        method: spec.method,
        headers,
        body: options.body === undefined ? undefined : JSON.stringify(options.body),
        signal: options.signal,
      })

      if (!response.ok) {
        let problem: ProblemDetails | null = null
        try {
          problem = (await response.json()) as ProblemDetails
        } catch {
          problem = null
        }
        const error = new DenvApiError(
          problem?.message ?? `${spec.method} ${spec.path} failed with ${response.status}`,
          response.status,
          problem,
        )
        if (response.status === 401) config.onUnauthorized?.(error)
        throw error
      }

      if (response.status === 204) return undefined as TResponse
      const text = await response.text()
      return (text === '' ? undefined : JSON.parse(text)) as TResponse
    },
  }
}
