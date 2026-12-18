<script setup lang="ts">
import DenvAvatar from './DenvAvatar.vue'
import type { ChatMentionCandidate, DropdownPlacement } from './chatMentions'

withDefaults(defineProps<{
  open: boolean
  candidates: readonly ChatMentionCandidate[]
  activeIndex: number
  placement: DropdownPlacement
  menuId?: string
  ariaLabel?: string
}>(), {
  menuId: undefined,
  ariaLabel: '提及成员或智能体',
})

const emit = defineEmits<{
  select: [candidate: ChatMentionCandidate]
  highlight: [index: number]
}>()
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-mention-pop">
      <ul
        v-if="open && candidates.length"
        :id="menuId"
        class="denv-mention-portal"
        :style="placement as Record<string, string>"
        role="listbox"
        :aria-label="ariaLabel"
        data-testid="denv-mention-menu"
      >
        <li
          v-for="(candidate, index) in candidates"
          :key="candidate.id"
          role="option"
          class="denv-mention-option"
          :class="{ 'is-active': index === activeIndex }"
          :aria-selected="index === activeIndex"
          :data-testid="`denv-mention-option-${candidate.id}`"
          @mouseenter="emit('highlight', index)"
          @mousedown.prevent="emit('select', candidate)"
        >
          <span class="denv-mention-avatar">
            <slot name="avatar" :candidate="candidate">
              <DenvAvatar
                :id="candidate.id"
                :name="candidate.name"
                :avatar="candidate.avatar ?? null"
                :kind="candidate.kind ?? 'agent'"
                :rounded="candidate.kind === 'user' ? 'circle' : 'rounded'"
                :size="22"
              />
            </slot>
          </span>
          <span class="denv-mention-copy">
            <strong class="denv-mention-name">@{{ candidate.name }}</strong>
            <span v-if="candidate.tagline" class="denv-mention-tagline">{{ candidate.tagline }}</span>
          </span>
        </li>
      </ul>
    </Transition>
  </Teleport>
</template>

<style scoped>
.denv-mention-portal {
  z-index: 9999;
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 4px;
  list-style: none;
  min-width: 210px;
  max-width: 300px;
  border-radius: 10px;
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  border: 1px solid var(--border-default, var(--border-card));
  box-shadow: var(--shadow-elevated, 0 8px 28px rgba(0, 0, 0, 0.22));
  overscroll-behavior: contain;
  transform-origin: bottom left;
}

.denv-mention-option {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding: 6px 8px;
  border-radius: 7px;
  cursor: pointer;
  min-width: 0;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-mention-option.is-active,
.denv-mention-option:hover {
  background: var(--surface-hover);
}

.denv-mention-avatar {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.denv-mention-copy {
  display: flex;
  flex-direction: column;
  min-width: 0;
  flex: 1;
}

.denv-mention-name {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.denv-mention-tagline {
  font-size: 11px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.denv-mention-pop-enter-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-mention-pop-leave-active {
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1)),
    transform var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1));
}

.denv-mention-pop-enter-from,
.denv-mention-pop-leave-to {
  opacity: 0;
  transform: translateY(4px) scale(0.97);
}

@media (prefers-reduced-motion: reduce) {
  .denv-mention-option,
  .denv-mention-pop-enter-active,
  .denv-mention-pop-leave-active {
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-mention-pop-enter-active,
:global(:root[data-reduced-motion='true']) .denv-mention-pop-leave-active {
  transition: none;
}
</style>
