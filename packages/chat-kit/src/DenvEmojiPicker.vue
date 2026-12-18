<script setup lang="ts">
/**
 * Animated scale+fade Emoji Picker Popover (`@denv/chat-kit`).
 *
 * Supports two modes:
 * - `quickOnly: true` -> crisp single-row reaction bar for message hover toolbars
 * - `quickOnly: false` (default) -> categorized emoji grid for `DenvComposer`
 *
 * Pure Props/Events component (zero store dependencies).
 */
import { computed, ref } from 'vue'
import { CHAT_EMOJI_CATEGORIES, QUICK_REACTION_EMOJIS } from './chatEmoji'
import type { DropdownPlacement } from './chatMentions'

const props = withDefaults(defineProps<{
  open: boolean
  placement: DropdownPlacement
  locale?: string
  quickOnly?: boolean
  emojis?: readonly string[]
  activeEmojis?: readonly string[]
  ariaLabel?: string
}>(), {
  locale: 'zh-CN',
  quickOnly: false,
  emojis: undefined,
  activeEmojis: () => [],
  ariaLabel: undefined,
})

const emit = defineEmits<{
  select: [emoji: string]
  close: []
}>()

const activeCategoryId = ref<string>(CHAT_EMOJI_CATEGORIES[0]!.id)

const isZh = computed(() => props.locale.startsWith('zh'))
const resolvedAriaLabel = computed(() =>
  props.ariaLabel ?? (props.quickOnly
    ? (isZh.value ? '快速表情回应' : 'Quick reactions')
    : (isZh.value ? '选择表情' : 'Pick an emoji')),
)

const activeSet = computed(() => new Set(props.activeEmojis))

const quickList = computed(() => props.emojis ?? QUICK_REACTION_EMOJIS)

const currentCategory = computed(() =>
  CHAT_EMOJI_CATEGORIES.find((cat) => cat.id === activeCategoryId.value) ?? CHAT_EMOJI_CATEGORIES[0]!,
)

function onPick(emoji: string): void {
  emit('select', emoji)
}
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-emoji-pop">
      <div
        v-if="open"
        class="denv-emoji-portal"
        :class="{ 'is-quick-only': quickOnly }"
        :style="placement as Record<string, string>"
        role="dialog"
        :aria-label="resolvedAriaLabel"
        :data-testid="quickOnly ? 'denv-quick-reaction-picker' : 'denv-emoji-picker'"
        @keydown.esc.stop.prevent="emit('close')"
      >
        <!-- Compact quick-reaction row -->
        <div v-if="quickOnly" class="denv-emoji-quick-row">
          <button
            v-for="emoji in quickList"
            :key="emoji"
            type="button"
            class="denv-emoji-cell is-quick"
            :class="{ 'is-active': activeSet.has(emoji) }"
            :aria-pressed="activeSet.has(emoji)"
            :data-emoji="emoji"
            :data-testid="`denv-emoji-opt-${emoji}`"
            @mousedown.prevent
            @click="onPick(emoji)"
          >
            <span class="denv-emoji-glyph">{{ emoji }}</span>
          </button>
        </div>

        <!-- Full categorized composer emoji popover -->
        <template v-else>
          <div class="denv-emoji-tabs" role="tablist">
            <button
              v-for="cat in CHAT_EMOJI_CATEGORIES"
              :key="cat.id"
              type="button"
              role="tab"
              class="denv-emoji-tab"
              :class="{ 'is-active': cat.id === currentCategory.id }"
              :aria-selected="cat.id === currentCategory.id"
              :data-testid="`denv-emoji-tab-${cat.id}`"
              @mousedown.prevent
              @click="activeCategoryId = cat.id"
            >
              <span>{{ isZh ? cat.labelZh : cat.labelEn }}</span>
            </button>
          </div>

          <div class="denv-emoji-grid" role="listbox" :aria-label="isZh ? currentCategory.labelZh : currentCategory.labelEn">
            <button
              v-for="emoji in currentCategory.emojis"
              :key="emoji"
              type="button"
              role="option"
              class="denv-emoji-cell"
              :class="{ 'is-active': activeSet.has(emoji) }"
              :aria-selected="activeSet.has(emoji)"
              :data-emoji="emoji"
              :data-testid="`denv-emoji-opt-${emoji}`"
              @mousedown.prevent
            @click="onPick(emoji)"
            >
              <span class="denv-emoji-glyph">{{ emoji }}</span>
            </button>
          </div>
        </template>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.denv-emoji-portal {
  z-index: 10000;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 6px;
  width: 244px;
  border-radius: 10px;
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  border: 1px solid var(--border-default, var(--border-card));
  box-shadow: var(--shadow-elevated, 0 8px 28px rgba(0, 0, 0, 0.22));
  transform-origin: bottom left;
}

.denv-emoji-portal.is-quick-only {
  width: auto;
  min-width: 0;
  padding: 4px 5px;
  border-radius: 999px;
}

.denv-emoji-quick-row {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 2px;
}

.denv-emoji-tabs {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 2px;
  padding-bottom: 4px;
  border-bottom: 1px solid var(--border-muted, var(--border-card));
}

.denv-emoji-tab {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  flex: 1 1 0;
  height: 24px;
  padding: 0 6px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  font: inherit;
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-emoji-tab:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.denv-emoji-tab.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  font-weight: 600;
}

.denv-emoji-grid {
  display: grid;
  grid-template-columns: repeat(8, 1fr);
  gap: 2px;
}

.denv-emoji-cell {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  font-size: 16px;
  line-height: 1;
  cursor: pointer;
  transition:
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-emoji-cell.is-quick {
  border-radius: 999px;
}

.denv-emoji-cell:hover {
  background: var(--surface-hover);
  transform: scale(1.14);
}

.denv-emoji-cell:active {
  transform: scale(0.96);
}

.denv-emoji-cell.is-active {
  background: color-mix(in srgb, var(--accent-primary) 12%, var(--surface-raised));
  border-color: color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
}

.denv-emoji-glyph {
  pointer-events: none;
}

.denv-emoji-pop-enter-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.denv-emoji-pop-leave-active {
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1)),
    transform var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1));
}

.denv-emoji-pop-enter-from,
.denv-emoji-pop-leave-to {
  opacity: 0;
  transform: translateY(4px) scale(0.96);
}

@media (prefers-reduced-motion: reduce) {
  .denv-emoji-tab,
  .denv-emoji-cell,
  .denv-emoji-pop-enter-active,
  .denv-emoji-pop-leave-active {
    transition: none;
  }

  .denv-emoji-cell:hover,
  .denv-emoji-cell:active {
    transform: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-emoji-pop-enter-active,
:global(:root[data-reduced-motion='true']) .denv-emoji-pop-leave-active,
:global(:root[data-reduced-motion='true']) .denv-emoji-tab,
:global(:root[data-reduced-motion='true']) .denv-emoji-cell {
  transition: none;
}

:global(:root[data-reduced-motion='true']) .denv-emoji-cell:hover,
:global(:root[data-reduced-motion='true']) .denv-emoji-cell:active {
  transform: none;
}
</style>
