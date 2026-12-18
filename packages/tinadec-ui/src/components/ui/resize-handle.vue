<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import {
  buildResizeHandleAriaAttrs,
  computeKeyboardResizeWidth,
  createResizeDragController,
  type ResizeHandleEdge,
} from './resize-handle-logic'

export interface ResizeHandleProps {
  edge: ResizeHandleEdge
  value: number
  min: number
  max: number
  defaultValue?: number
  ariaLabel: string
  disabled?: boolean
}

const props = withDefaults(defineProps<ResizeHandleProps>(), {
  defaultValue: undefined,
  disabled: false,
})

const emit = defineEmits<{
  'resize-start': []
  resize: [nextWidth: number]
  'resize-end': []
  reset: []
}>()

const handleEl = ref<HTMLElement | null>(null)
const isDragging = ref(false)

const ariaAttrs = computed(() =>
  buildResizeHandleAriaAttrs({
    value: props.value,
    min: props.min,
    max: props.max,
    ariaLabel: props.ariaLabel,
    disabled: props.disabled,
  }),
)

const dragController = createResizeDragController({
  getOptions: () => ({
    edge: props.edge,
    value: props.value,
    min: props.min,
    max: props.max,
    disabled: props.disabled,
  }),
  onDraggingChange: (dragging) => {
    isDragging.value = dragging
  },
  onStart: () => {
    emit('resize-start')
  },
  onResize: (nextWidth) => {
    emit('resize', nextWidth)
  },
  onEnd: () => {
    emit('resize-end')
  },
})

function onPointerDown(event: PointerEvent): void {
  if (props.disabled || event.button !== 0) return
  event.preventDefault()

  const el = handleEl.value
  dragController.start(
    {
      clientX: event.clientX,
      pointerId: event.pointerId,
      button: event.button,
    },
    {
      bodyStyle: document.body.style,
      setPointerCapture: el ? (id) => el.setPointerCapture(id) : undefined,
      releasePointerCapture: el ? (id) => el.releasePointerCapture(id) : undefined,
      hasPointerCapture: el ? (id) => el.hasPointerCapture(id) : undefined,
      addWindowListener: (type, fn) => {
        window.addEventListener(type, fn as unknown as EventListener)
      },
      removeWindowListener: (type, fn) => {
        window.removeEventListener(type, fn as unknown as EventListener)
      },
    },
  )
}

function onDoubleClick(event: MouseEvent): void {
  if (props.disabled) return
  event.preventDefault()
  emit('reset')
}

function onKeyDown(event: KeyboardEvent): void {
  if (props.disabled) return
  const nextWidth = computeKeyboardResizeWidth({
    key: event.key,
    shiftKey: event.shiftKey,
    edge: props.edge,
    value: props.value,
    min: props.min,
    max: props.max,
  })
  if (nextWidth === null) return
  event.preventDefault()
  emit('resize', nextWidth)
}

onBeforeUnmount(() => {
  dragController.dispose()
})
</script>

<template>
  <div
    ref="handleEl"
    class="ui-resize-handle"
    :class="[
      `ui-resize-handle--${edge}`,
      {
        'is-dragging': isDragging,
        'is-disabled': disabled,
      },
    ]"
    :data-edge="edge"
    :data-dragging="isDragging ? 'true' : 'false'"
    :data-default-value="defaultValue"
    v-bind="ariaAttrs"
    @pointerdown="onPointerDown"
    @dblclick="onDoubleClick"
    @keydown="onKeyDown"
  />
</template>

<style scoped>
/* 12px transparent hit zone centred on the island seam: 6px over the island
   edge + 6px in the gap. Zero visible border or divider line at rest.
   Mirrors TinadecOffice UieColumn.vue (L499-540). */
.ui-resize-handle {
  position: absolute;
  top: 0;
  bottom: 0;
  width: 12px;
  cursor: col-resize;
  z-index: 30;
  background: transparent;
  border: 0;
  padding: 0;
  margin: 0;
  outline: none;
  touch-action: none;
  user-select: none;
}

.ui-resize-handle--right {
  right: -6px;
}

.ui-resize-handle--left {
  left: -6px;
}

/* Vertically centred 3px x 28px rounded capsule pill: hidden at rest (opacity: 0),
   fades smoothly to ~0.45 on hover/focus/active and 0.72 while actively dragging. */
.ui-resize-handle::after {
  content: '';
  position: absolute;
  top: 50%;
  left: 50%;
  width: 3px;
  height: 28px;
  border-radius: 999px;
  background: var(--accent-primary);
  opacity: 0;
  transform: translate(-50%, -50%);
  transition: opacity 0.15s ease;
  pointer-events: none;
}

.ui-resize-handle:hover::after,
.ui-resize-handle:focus-visible::after,
.ui-resize-handle:active::after {
  opacity: 0.45;
}

.ui-resize-handle.is-dragging::after {
  opacity: 0.72;
}

.ui-resize-handle.is-disabled {
  pointer-events: none;
  cursor: default;
}

.ui-resize-handle.is-disabled::after {
  opacity: 0;
}

@media (prefers-reduced-motion: reduce) {
  .ui-resize-handle::after {
    transition: none;
  }
}

:global([data-reduced-motion='true']) .ui-resize-handle::after {
  transition: none;
}
</style>
