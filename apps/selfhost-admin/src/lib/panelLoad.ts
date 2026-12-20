import { formatApiError } from '@/lib/api'

export interface PanelLoadTask<T> {
  label: string
  run: () => Promise<T>
  onSuccess: (value: T) => void
}

export interface PanelLoadOutcome {
  allSucceeded: boolean
  anySucceeded: boolean
  errors: Array<{ label: string; message: string; cause: unknown }>
  errorMessage: string | null
}

/**
 * Runs panel data requests concurrently without swallowing any 401/403/500/network error
 * into empty arrays. Fulfilled requests update their state; failed requests preserve
 * previously loaded state and surface formatted error details for Retry UI.
 */
export async function settlePanelLoads<T extends readonly unknown[]>(tasks: {
  [K in keyof T]: PanelLoadTask<T[K]>
}): Promise<PanelLoadOutcome> {
  const list = tasks as ReadonlyArray<PanelLoadTask<unknown>>
  const settled = await Promise.allSettled(list.map((t) => t.run()))
  const errors: Array<{ label: string; message: string; cause: unknown }> = []
  let anySucceeded = false

  settled.forEach((res, idx) => {
    const task = list[idx]
    if (res.status === 'fulfilled') {
      anySucceeded = true
      task.onSuccess(res.value)
    } else {
      errors.push({
        label: task.label,
        message: formatApiError(res.reason),
        cause: res.reason,
      })
    }
  })

  const errorMessage =
    errors.length === 0
      ? null
      : errors.length === 1
        ? `${errors[0].label}加载失败：${errors[0].message}`
        : errors.map((e) => `${e.label}加载失败：${e.message}`).join('；')

  return {
    allSucceeded: errors.length === 0,
    anySucceeded,
    errors,
    errorMessage,
  }
}

export interface LatestRequestGate {
  begin: () => number
  isLatest: (token: number) => boolean
}

/**
 * Monotonic token gate for async UI selections/pagination. A response may only
 * mutate state when its token is still the newest issued request.
 */
export function createLatestRequestGate(): LatestRequestGate {
  let latest = 0
  return {
    begin(): number {
      latest += 1
      return latest
    },
    isLatest(token: number): boolean {
      return token === latest
    },
  }
}

/**
 * Helper to determine whether an empty-state placeholder may be shown.
 * Empty states MUST ONLY appear after a genuine successful empty response,
 * never when the initial load is still running or failed.
 */
export function shouldShowEmptyState(opts: {
  loading: boolean
  loaded: boolean
  hasError: boolean
  itemCount: number
}): boolean {
  return !opts.loading && opts.loaded && !opts.hasError && opts.itemCount === 0
}
