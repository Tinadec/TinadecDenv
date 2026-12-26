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

export interface KeyedRequestGate {
  begin: (key: string) => number
  isLatest: (key: string, token: number) => boolean
  invalidateAll: () => void
}

/** Per-entity write gate. invalidateAll drops every in-flight key, including after a switch back. */
export function createKeyedRequestGate(): KeyedRequestGate {
  let epoch = 0
  let seq = 0
  const latest = new Map<string, { epoch: number; token: number }>()
  return {
    begin(key: string): number {
      const token = ++seq
      latest.set(key, { epoch, token })
      return token
    },
    isLatest(key: string, token: number): boolean {
      const row = latest.get(key)
      return row?.epoch === epoch && row.token === token
    },
    invalidateAll(): void {
      epoch += 1
    },
  }
}

export interface PanelLoadSnapshot {
  token: number
  generation: number
}

export interface PanelDataGate {
  beginLoad: () => PanelLoadSnapshot
  canApplyLoad: (snapshot: PanelLoadSnapshot) => boolean
  isCurrentLoad: (snapshot: PanelLoadSnapshot) => boolean
  invalidate: () => void
}

/**
 * List loads may apply only when they are still the newest load and no later
 * mutation or scope reset has invalidated them. invalidate does not retire the
 * load token, so the in-flight load can still clear its spinner.
 */
export function createPanelDataGate(): PanelDataGate {
  const loads = createLatestRequestGate()
  let generation = 0
  return {
    beginLoad(): PanelLoadSnapshot {
      return { token: loads.begin(), generation }
    },
    canApplyLoad(snapshot: PanelLoadSnapshot): boolean {
      return loads.isLatest(snapshot.token) && snapshot.generation === generation
    },
    isCurrentLoad(snapshot: PanelLoadSnapshot): boolean {
      return loads.isLatest(snapshot.token)
    },
    invalidate(): void {
      generation += 1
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
