export type ResizeHandleEdge = 'left' | 'right'

export const RESIZE_KEY_STEP = 16
export const RESIZE_KEY_STEP_FINE = 4

export function clampResizeWidth(value: number, min: number, max: number): number {
  const safeMin = Math.min(min, max)
  const safeMax = Math.max(min, max)
  if (!Number.isFinite(value)) return Math.round(safeMin)
  return Math.min(safeMax, Math.max(safeMin, Math.round(value)))
}

/**
 * Computes the next width from a horizontal pointer delta.
 * - `edge === 'right'` (handle sits on the right edge of a left-side island):
 *   dragging right (+deltaX) expands the island.
 * - `edge === 'left'` (handle sits on the left edge of a right-side island):
 *   dragging left (-deltaX) expands the island.
 */
export function computeDraggedWidth(params: {
  edge: ResizeHandleEdge
  startWidth: number
  deltaX: number
  min: number
  max: number
}): number {
  const signedDelta = params.edge === 'right' ? params.deltaX : -params.deltaX
  return clampResizeWidth(params.startWidth + signedDelta, params.min, params.max)
}

/**
 * Computes the next width from a keyboard navigation key press, or returns null
 * if the key is not handled by the separator.
 */
export function computeKeyboardResizeWidth(params: {
  key: string
  shiftKey?: boolean
  edge: ResizeHandleEdge
  value: number
  min: number
  max: number
}): number | null {
  const step = params.shiftKey ? RESIZE_KEY_STEP_FINE : RESIZE_KEY_STEP
  const direction = params.edge === 'right' ? 1 : -1

  switch (params.key) {
    case 'ArrowRight':
      return clampResizeWidth(params.value + direction * step, params.min, params.max)
    case 'ArrowLeft':
      return clampResizeWidth(params.value - direction * step, params.min, params.max)
    case 'Home':
      return clampResizeWidth(params.min, params.min, params.max)
    case 'End':
      return clampResizeWidth(params.max, params.min, params.max)
    default:
      return null
  }
}

export interface ResizeHandleAriaAttrs {
  role: 'separator'
  'aria-orientation': 'vertical'
  'aria-label': string
  'aria-valuenow': number
  'aria-valuemin': number
  'aria-valuemax': number
  'aria-disabled'?: 'true'
  tabindex: number
}

export function buildResizeHandleAriaAttrs(params: {
  value: number
  min: number
  max: number
  ariaLabel: string
  disabled?: boolean
}): ResizeHandleAriaAttrs {
  const attrs: ResizeHandleAriaAttrs = {
    role: 'separator',
    'aria-orientation': 'vertical',
    'aria-label': params.ariaLabel,
    'aria-valuenow': Math.round(params.value),
    'aria-valuemin': Math.round(params.min),
    'aria-valuemax': Math.round(params.max),
    tabindex: params.disabled ? -1 : 0,
  }
  if (params.disabled) {
    attrs['aria-disabled'] = 'true'
  }
  return attrs
}

export interface ResizeDragSessionHost {
  bodyStyle: { cursor: string; userSelect: string }
  setPointerCapture?: (pointerId: number) => void
  releasePointerCapture?: (pointerId: number) => void
  hasPointerCapture?: (pointerId: number) => boolean
  addWindowListener: (type: 'pointermove' | 'pointerup' | 'pointercancel', fn: (ev: { clientX: number; pointerId?: number }) => void) => void
  removeWindowListener: (type: 'pointermove' | 'pointerup' | 'pointercancel', fn: (ev: { clientX: number; pointerId?: number }) => void) => void
}

export interface ResizeDragCallbacks {
  getOptions: () => {
    edge: ResizeHandleEdge
    value: number
    min: number
    max: number
    disabled?: boolean
  }
  onDraggingChange: (dragging: boolean) => void
  onStart: () => void
  onResize: (nextWidth: number) => void
  onEnd: () => void
}

export function createResizeDragController(callbacks: ResizeDragCallbacks) {
  let active = false
  let activePointerId: number | null = null
  let startX = 0
  let startWidth = 0
  let prevCursor = ''
  let prevUserSelect = ''
  let activeHost: ResizeDragSessionHost | null = null

  const onPointerMove = (ev: { clientX: number; pointerId?: number }): void => {
    if (!active) return
    if (activePointerId !== null && ev.pointerId !== undefined && ev.pointerId !== activePointerId) {
      return
    }
    const opts = callbacks.getOptions()
    if (opts.disabled) {
      cleanup(true)
      return
    }
    const nextWidth = computeDraggedWidth({
      edge: opts.edge,
      startWidth,
      deltaX: ev.clientX - startX,
      min: opts.min,
      max: opts.max,
    })
    callbacks.onResize(nextWidth)
  }

  const onPointerFinish = (ev: { clientX: number; pointerId?: number }): void => {
    if (!active) return
    if (activePointerId !== null && ev.pointerId !== undefined && ev.pointerId !== activePointerId) {
      return
    }
    cleanup(true)
  }

  function cleanup(emitEnd: boolean): void {
    if (!active) return
    active = false
    const host = activeHost
    const pointerId = activePointerId
    activeHost = null
    activePointerId = null

    if (host) {
      host.removeWindowListener('pointermove', onPointerMove)
      host.removeWindowListener('pointerup', onPointerFinish)
      host.removeWindowListener('pointercancel', onPointerFinish)
      host.bodyStyle.cursor = prevCursor
      host.bodyStyle.userSelect = prevUserSelect
      if (pointerId !== null) {
        try {
          if (!host.hasPointerCapture || host.hasPointerCapture(pointerId)) {
            host.releasePointerCapture?.(pointerId)
          }
        } catch {
          // Ignore synthetic pointer capture release errors.
        }
      }
    }

    callbacks.onDraggingChange(false)
    if (emitEnd) {
      callbacks.onEnd()
    }
  }

  function start(
    ev: { clientX: number; pointerId: number; button?: number },
    host: ResizeDragSessionHost,
  ): boolean {
    const opts = callbacks.getOptions()
    if (opts.disabled) return false
    if (ev.button !== undefined && ev.button !== 0) return false
    if (active) {
      cleanup(true)
    }

    active = true
    activePointerId = ev.pointerId
    startX = ev.clientX
    startWidth = opts.value
    activeHost = host
    prevCursor = host.bodyStyle.cursor
    prevUserSelect = host.bodyStyle.userSelect

    host.bodyStyle.cursor = 'col-resize'
    host.bodyStyle.userSelect = 'none'

    try {
      host.setPointerCapture?.(ev.pointerId)
    } catch {
      // Ignore synthetic events where pointerId is not active on the element.
    }

    host.addWindowListener('pointermove', onPointerMove)
    host.addWindowListener('pointerup', onPointerFinish)
    host.addWindowListener('pointercancel', onPointerFinish)

    callbacks.onDraggingChange(true)
    callbacks.onStart()
    return true
  }

  function dispose(): void {
    cleanup(true)
  }

  return {
    start,
    dispose,
    isActive: () => active,
  }
}
