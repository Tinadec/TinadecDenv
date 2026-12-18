import { describe, expect, it, vi } from 'vitest'
import resizeHandleSfc from '../src/components/ui/resize-handle.vue?raw'
import uiBarrelSrc from '../src/components/ui/index.ts?raw'
import rootBarrelSrc from '../src/index.ts?raw'
import {
  buildResizeHandleAriaAttrs,
  clampResizeWidth,
  computeDraggedWidth,
  computeKeyboardResizeWidth,
  createResizeDragController,
  type ResizeDragSessionHost,
} from '../src/components/ui/resize-handle-logic'

type PointerHandler = (ev: { clientX: number; pointerId?: number }) => void

function createMockHost() {
  const listeners = new Map<string, Set<PointerHandler>>()
  let capturedId: number | null = null
  const setPointerCapture = vi.fn((id: number) => {
    capturedId = id
  })
  const releasePointerCapture = vi.fn((id: number) => {
    if (capturedId === id) capturedId = null
  })
  const hasPointerCapture = vi.fn((id: number) => capturedId === id)
  const bodyStyle = { cursor: 'auto', userSelect: 'text' }

  const host: ResizeDragSessionHost = {
    bodyStyle,
    setPointerCapture,
    releasePointerCapture,
    hasPointerCapture,
    addWindowListener(type, fn) {
      const set = listeners.get(type) ?? new Set<PointerHandler>()
      set.add(fn)
      listeners.set(type, set)
    },
    removeWindowListener(type, fn) {
      listeners.get(type)?.delete(fn)
    },
  }

  function dispatch(type: 'pointermove' | 'pointerup' | 'pointercancel', ev: { clientX: number; pointerId?: number }) {
    for (const fn of [...(listeners.get(type) ?? [])]) {
      fn(ev)
    }
  }

  return {
    host,
    bodyStyle,
    setPointerCapture,
    releasePointerCapture,
    hasPointerCapture,
    dispatch,
    listenerCount: (type: string) => listeners.get(type)?.size ?? 0,
  }
}

describe('UiResizeHandle pointer drag & clamping', () => {
  it('computes dragged widths cleanly for right and left edges with clamping', () => {
    // Right edge of a left island: dragging right expands, dragging left shrinks
    expect(computeDraggedWidth({ edge: 'right', startWidth: 244, deltaX: 56, min: 180, max: 420 })).toBe(300)
    expect(computeDraggedWidth({ edge: 'right', startWidth: 244, deltaX: -120, min: 180, max: 420 })).toBe(180)
    expect(computeDraggedWidth({ edge: 'right', startWidth: 244, deltaX: 500, min: 180, max: 420 })).toBe(420)

    // Left edge of a right island: dragging left expands, dragging right shrinks
    expect(computeDraggedWidth({ edge: 'left', startWidth: 300, deltaX: -80, min: 260, max: 560 })).toBe(380)
    expect(computeDraggedWidth({ edge: 'left', startWidth: 300, deltaX: 100, min: 260, max: 560 })).toBe(260)
    expect(computeDraggedWidth({ edge: 'left', startWidth: 300, deltaX: -400, min: 260, max: 560 })).toBe(560)

    expect(clampResizeWidth(Number.NaN, 180, 420)).toBe(180)
  })

  it('locks cursor/userSelect, captures pointer, emits resize sequence, and restores cleanly on pointerup', () => {
    const mock = createMockHost()
    const events: string[] = []
    const widths: number[] = []
    let draggingState = false
    let currentWidth = 244

    const controller = createResizeDragController({
      getOptions: () => ({
        edge: 'right',
        value: currentWidth,
        min: 180,
        max: 420,
      }),
      onDraggingChange: (d) => {
        draggingState = d
      },
      onStart: () => events.push('start'),
      onResize: (w) => {
        currentWidth = w
        widths.push(w)
      },
      onEnd: () => events.push('end'),
    })

    // Non-primary button is ignored
    expect(controller.start({ clientX: 250, pointerId: 1, button: 2 }, mock.host)).toBe(false)
    expect(draggingState).toBe(false)

    // Primary button starts drag
    expect(controller.start({ clientX: 250, pointerId: 7, button: 0 }, mock.host)).toBe(true)
    expect(draggingState).toBe(true)
    expect(events).toEqual(['start'])
    expect(mock.setPointerCapture).toHaveBeenCalledWith(7)
    expect(mock.bodyStyle.cursor).toBe('col-resize')
    expect(mock.bodyStyle.userSelect).toBe('none')

    // Move pointer +60px -> 304px; other pointerId ignored
    mock.dispatch('pointermove', { clientX: 400, pointerId: 99 })
    expect(widths).toEqual([])

    mock.dispatch('pointermove', { clientX: 310, pointerId: 7 })
    mock.dispatch('pointermove', { clientX: 600, pointerId: 7 }) // clamped to 420
    expect(widths).toEqual([304, 420])

    // Release restores cursor, userSelect, pointer capture, and window listeners
    mock.dispatch('pointerup', { clientX: 600, pointerId: 7 })
    expect(draggingState).toBe(false)
    expect(events).toEqual(['start', 'end'])
    expect(mock.releasePointerCapture).toHaveBeenCalledWith(7)
    expect(mock.bodyStyle.cursor).toBe('auto')
    expect(mock.bodyStyle.userSelect).toBe('text')
    expect(mock.listenerCount('pointermove')).toBe(0)
    expect(mock.listenerCount('pointerup')).toBe(0)
    expect(mock.listenerCount('pointercancel')).toBe(0)
  })

  it('restores body styles and capture on pointercancel and unmount dispose()', () => {
    const mock = createMockHost()
    const onEnd = vi.fn()
    const controller = createResizeDragController({
      getOptions: () => ({ edge: 'left', value: 300, min: 260, max: 560 }),
      onDraggingChange: () => {},
      onStart: () => {},
      onResize: () => {},
      onEnd,
    })

    controller.start({ clientX: 900, pointerId: 3, button: 0 }, mock.host)
    expect(mock.bodyStyle.cursor).toBe('col-resize')
    mock.dispatch('pointercancel', { clientX: 880, pointerId: 3 })
    expect(mock.bodyStyle.cursor).toBe('auto')
    expect(mock.bodyStyle.userSelect).toBe('text')
    expect(onEnd).toHaveBeenCalledTimes(1)

    // Unmount while dragging
    controller.start({ clientX: 900, pointerId: 4, button: 0 }, mock.host)
    expect(controller.isActive()).toBe(true)
    controller.dispose()
    expect(controller.isActive()).toBe(false)
    expect(mock.bodyStyle.cursor).toBe('auto')
    expect(mock.bodyStyle.userSelect).toBe('text')
    expect(onEnd).toHaveBeenCalledTimes(2)
  })
})

describe('UiResizeHandle keyboard & ARIA accessibility', () => {
  it('supports ArrowLeft/ArrowRight (16px, Shift 4px), Home/End respecting edge direction', () => {
    // Right edge (left panel)
    expect(computeKeyboardResizeWidth({ key: 'ArrowRight', edge: 'right', value: 244, min: 180, max: 420 })).toBe(260)
    expect(computeKeyboardResizeWidth({ key: 'ArrowLeft', edge: 'right', value: 244, min: 180, max: 420 })).toBe(228)
    expect(computeKeyboardResizeWidth({ key: 'ArrowRight', shiftKey: true, edge: 'right', value: 244, min: 180, max: 420 })).toBe(248)
    expect(computeKeyboardResizeWidth({ key: 'Home', edge: 'right', value: 244, min: 180, max: 420 })).toBe(180)
    expect(computeKeyboardResizeWidth({ key: 'End', edge: 'right', value: 244, min: 180, max: 420 })).toBe(420)

    // Left edge (right panel): ArrowLeft expands, ArrowRight shrinks
    expect(computeKeyboardResizeWidth({ key: 'ArrowLeft', edge: 'left', value: 300, min: 260, max: 560 })).toBe(316)
    expect(computeKeyboardResizeWidth({ key: 'ArrowRight', edge: 'left', value: 300, min: 260, max: 560 })).toBe(284)
    expect(computeKeyboardResizeWidth({ key: 'ArrowLeft', shiftKey: true, edge: 'left', value: 300, min: 260, max: 560 })).toBe(304)
    expect(computeKeyboardResizeWidth({ key: 'Home', edge: 'left', value: 300, min: 260, max: 560 })).toBe(260)
    expect(computeKeyboardResizeWidth({ key: 'End', edge: 'left', value: 300, min: 260, max: 560 })).toBe(560)

    // Unrelated key returns null
    expect(computeKeyboardResizeWidth({ key: 'Enter', edge: 'right', value: 244, min: 180, max: 420 })).toBeNull()
  })

  it('emits full WAI-ARIA separator attributes and handles disabled state', () => {
    expect(
      buildResizeHandleAriaAttrs({
        value: 244.4,
        min: 180,
        max: 420,
        ariaLabel: 'Resize sidebar',
      }),
    ).toEqual({
      role: 'separator',
      'aria-orientation': 'vertical',
      'aria-label': 'Resize sidebar',
      'aria-valuenow': 244,
      'aria-valuemin': 180,
      'aria-valuemax': 420,
      tabindex: 0,
    })

    expect(
      buildResizeHandleAriaAttrs({
        value: 300,
        min: 260,
        max: 560,
        ariaLabel: 'Resize inspector',
        disabled: true,
      }),
    ).toEqual({
      role: 'separator',
      'aria-orientation': 'vertical',
      'aria-label': 'Resize inspector',
      'aria-valuenow': 300,
      'aria-valuemin': 260,
      'aria-valuemax': 560,
      'aria-disabled': 'true',
      tabindex: -1,
    })
  })
})

describe('UiResizeHandle SFC & TinadecOffice UieColumn visual contract', () => {
  it('uses standard non-Vapor SFC, emits reset on dblclick, and matches UieColumn pill visuals', () => {
    expect(resizeHandleSfc).toContain('<script setup lang="ts">')
    expect(resizeHandleSfc).toContain('<template>')
    expect(resizeHandleSfc).not.toContain('<template vapor>')
    expect(resizeHandleSfc).toContain('@dblclick="onDoubleClick"')
    expect(resizeHandleSfc).toContain("emit('reset')")
    expect(resizeHandleSfc).toContain('width: 12px;')
    expect(resizeHandleSfc).toContain('right: -6px;')
    expect(resizeHandleSfc).toContain('left: -6px;')
    expect(resizeHandleSfc).toContain('cursor: col-resize;')
    expect(resizeHandleSfc).toContain('width: 3px;')
    expect(resizeHandleSfc).toContain('height: 28px;')
    expect(resizeHandleSfc).toContain('background: var(--accent-primary);')
    expect(resizeHandleSfc).toContain('opacity: 0;')
    expect(resizeHandleSfc).toContain('opacity: 0.45;')
    expect(resizeHandleSfc).toContain('opacity: 0.72;')
  })

  it('exports UiResizeHandle and ResizeHandle from both ui and root package barrels', () => {
    expect(uiBarrelSrc).toContain("export { default as UiResizeHandle } from './resize-handle.vue'")
    expect(uiBarrelSrc).toContain("export { default as ResizeHandle } from './resize-handle.vue'")
    expect(rootBarrelSrc).toContain("export { default as UiResizeHandle } from './components/ui/resize-handle.vue'")
    expect(rootBarrelSrc).toContain("export { default as ResizeHandle } from './components/ui/resize-handle.vue'")
  })
})
