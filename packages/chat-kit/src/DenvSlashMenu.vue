<script setup lang="ts">
/**
 * Animated Slash Command Popover Menu (`@denv/chat-kit`).
 *
 * Pure Props/Events component (zero store dependencies).
 */
import { computed, type Component } from 'vue'
import { AtSign, Eraser, Hash, ListTodo, Terminal } from '@lucide/vue'
import type { DropdownPlacement } from './chatMentions'
import type { ChatSlashCommand, ChatSlashCommandIcon } from './chatSlashCommands'

const props = withDefaults(defineProps<{
  open: boolean
  commands: readonly ChatSlashCommand[]
  activeIndex: number
  placement: DropdownPlacement
  menuId?: string
  ariaLabel?: string
  locale?: string
}>(), {
  menuId: undefined,
  ariaLabel: undefined,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  select: [command: ChatSlashCommand]
  highlight: [index: number]
}>()

const ICON_MAP: Record<ChatSlashCommandIcon, Component> = {
  topic: Hash,
  work: ListTodo,
  agent: AtSign,
  clear: Eraser,
  command: Terminal,
}

const isZh = computed(() => props.locale.startsWith('zh'))
const resolvedAriaLabel = computed(() =>
  props.ariaLabel ?? (isZh.value ? '快捷斜杠命令' : 'Slash commands'),
)

function iconFor(command: ChatSlashCommand): Component {
  return ICON_MAP[command.icon ?? 'command'] ?? Terminal
}
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-slash-pop">
      <ul
        v-if="open && commands.length"
        :id="menuId"
        class="denv-slash-portal"
        :style="placement as Record<string, string>"
        role="listbox"
        :aria-label="resolvedAriaLabel"
        data-testid="denv-slash-menu"
      >
        <li
          v-for="(cmd, index) in commands"
          :key="cmd.id"
          role="option"
          class="denv-slash-option"
          :class="{ 'is-active': index === activeIndex }"
          :aria-selected="index === activeIndex"
          :data-testid="`denv-slash-option-${cmd.id}`"
          @mouseenter="emit('highlight', index)"
          @mousedown.prevent="emit('select', cmd)"
        >
          <span class="denv-slash-icon">
            <component :is="iconFor(cmd)" :size="14" aria-hidden="true" />
          </span>
          <span class="denv-slash-copy">
            <span class="denv-slash-head">
              <code class="denv-slash-cmd">/{{ cmd.name }}</code>
              <strong class="denv-slash-label">{{ cmd.label }}</strong>
            </span>
            <span class="denv-slash-desc">{{ cmd.description }}</span>
          </span>
        </li>
      </ul>
    </Transition>
  </Teleport>
</template>

<style scoped>
.denv-slash-portal {
  z-index: 9999;
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 4px;
  list-style: none;
  min-width: 256px;
  max-width: 340px;
  border-radius: 10px;
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  border: 1px solid var(--border-default, var(--border-card));
  box-shadow: var(--shadow-elevated, 0 8px 28px rgba(0, 0, 0, 0.22));
  overscroll-behavior: contain;
  transform-origin: bottom left;
}

.denv-slash-option {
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

.denv-slash-option.is-active,
.denv-slash-option:hover {
  background: var(--surface-hover);
}

.denv-slash-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  border-radius: 7px;
  background: var(--surface-raised);
  border: 1px solid var(--border-card, var(--border-muted));
  color: var(--text-secondary);
  flex-shrink: 0;
}

.denv-slash-icon svg {
  flex-shrink: 0;
}

.denv-slash-option.is-active .denv-slash-icon {
  color: var(--text-primary);
  border-color: color-mix(in srgb, var(--accent-primary) 28%, var(--border-card));
}

.denv-slash-copy {
  display: flex;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
  flex: 1;
}

.denv-slash-head {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.denv-slash-cmd {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 11.5px;
  font-weight: 600;
  color: var(--accent-primary);
  white-space: nowrap;
  flex-shrink: 0;
}

.denv-slash-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.denv-slash-desc {
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.denv-slash-pop-enter-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-slash-pop-leave-active {
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1)),
    transform var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1));
}

.denv-slash-pop-enter-from,
.denv-slash-pop-leave-to {
  opacity: 0;
  transform: translateY(4px) scale(0.97);
}

@media (prefers-reduced-motion: reduce) {
  .denv-slash-option,
  .denv-slash-pop-enter-active,
  .denv-slash-pop-leave-active {
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-slash-pop-enter-active,
:global(:root[data-reduced-motion='true']) .denv-slash-pop-leave-active {
  transition: none;
}
</style>
