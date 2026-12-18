<script setup lang="ts">
/**
 * Feishu-style Topic Summary Bar rendered under root messages (or embedded in titled topic cards).
 *
 * Pure Props/Events component (zero store dependencies; ready for `@denv/chat-kit`).
 */
import { computed } from 'vue'
import { ChevronRight, MessageSquareText } from '@lucide/vue'
import DenvAvatar from './DenvAvatar.vue'
import {
  formatMessageClock,
  stripMarkdownPreview,
  type ChatTopicSummary,
  type DenvChatLayout,
} from './chatLayout'

const props = withDefaults(defineProps<{
  summary: ChatTopicSummary
  layout?: DenvChatLayout
  active?: boolean
  embedded?: boolean
  locale?: string
}>(), {
  layout: 'bubble',
  active: false,
  embedded: false,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  open: [summary: ChatTopicSummary]
}>()

const visibleParticipants = computed(() => props.summary.participants.slice(0, 4))
const extraCount = computed(() => Math.max(0, props.summary.participants.length - 4))

const replyCountLabel = computed(() => {
  const count = Math.max(0, props.summary.replyCount)
  if (props.locale.startsWith('zh')) return `${count} 条回复`
  return `${count} ${count === 1 ? 'reply' : 'replies'}`
})

const formattedTime = computed(() => formatMessageClock(props.summary.lastReplyAt, props.locale))
const previewText = computed(() => stripMarkdownPreview(props.summary.lastReplyPreview))
</script>

<template>
  <button
    type="button"
    class="topic-summary-bar"
    :class="[
      `is-${layout}`,
      { 'is-active': active, 'is-embedded': embedded },
    ]"
    :data-topic-id="summary.topicId"
    :data-root-msg-id="summary.rootMessageId"
    :data-layout="layout"
    :data-testid="`open-thread-${summary.rootMessageId}`"
    @click.stop="emit('open', summary)"
  >
    <span v-if="layout === 'compact' && !embedded" class="topic-guide-elbow" aria-hidden="true" />

    <span v-if="visibleParticipants.length" class="topic-avatar-cluster" data-testid="topic-participant-cluster">
      <span
        v-for="(participant, index) in visibleParticipants"
        :key="`${participant.id}:${index}`"
        class="topic-avatar-slot"
        :class="{ 'is-rounded': participant.kind !== 'user' }"
        :title="participant.name"
      >
        <DenvAvatar
          :id="participant.id"
          :name="participant.name"
          :avatar="participant.avatar ?? null"
          :kind="participant.kind"
          :size="18"
          :rounded="participant.kind === 'user' ? 'circle' : 'rounded'"
        />
      </span>
      <span v-if="extraCount > 0" class="topic-avatar-more">+{{ extraCount }}</span>
    </span>
    <MessageSquareText v-else :size="13" class="topic-fallback-icon" aria-hidden="true" />

    <span class="topic-reply-count" data-testid="topic-reply-count">{{ replyCountLabel }}</span>

    <span v-if="previewText" class="topic-last-preview" data-testid="topic-last-preview">
      {{ previewText }}
    </span>

    <time v-if="formattedTime" class="topic-last-time" data-testid="topic-last-time">
      {{ formattedTime }}
    </time>

    <ChevronRight :size="13" class="topic-chevron" aria-hidden="true" />
  </button>
</template>

<style scoped>
.topic-summary-bar {
  position: relative;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  max-width: 100%;
  min-width: 0;
  padding: 5px 9px;
  border-radius: var(--radius-control, 8px);
  border: 1px solid var(--border-card, var(--border-muted));
  background: color-mix(in srgb, var(--surface-raised) 86%, var(--surface-section));
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  line-height: 1.3;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.topic-summary-bar svg {
  flex-shrink: 0;
}

.topic-summary-bar:hover {
  background: var(--surface-hover, var(--surface-raised));
  border-color: color-mix(in srgb, var(--accent-primary) 36%, var(--border-card));
  color: var(--text-primary);
}

.topic-summary-bar:focus-visible {
  outline: none;
  box-shadow: var(--shadow-focus);
}

.topic-summary-bar.is-active {
  background: color-mix(in srgb, var(--accent-primary) 12%, var(--surface-raised));
  border-color: color-mix(in srgb, var(--accent-primary) 42%, var(--border-card));
  color: var(--text-primary);
}

.topic-summary-bar.is-bubble {
  border-radius: 999px;
  padding: 4px 10px 4px 7px;
}

.topic-summary-bar.is-embedded {
  display: flex;
  width: 100%;
  border-radius: 0 0 calc(var(--radius-card, 10px) - 1px) calc(var(--radius-card, 10px) - 1px);
  border: none;
  border-top: 1px solid var(--border-card, var(--border-muted));
  background: color-mix(in srgb, var(--surface-section) 65%, transparent);
  padding: 6px 10px;
}

.topic-summary-bar.is-compact:not(.is-embedded) {
  display: flex;
  width: fit-content;
  margin-top: 4px;
  padding: 5px 10px;
  border-color: transparent;
  background: color-mix(in srgb, var(--surface-raised) 70%, transparent);
}

.topic-summary-bar.is-compact:not(.is-embedded):hover {
  border-color: var(--border-card, var(--border-muted));
  background: var(--surface-raised);
}

.topic-guide-elbow {
  position: absolute;
  left: -14px;
  top: -8px;
  width: 12px;
  height: 22px;
  border-left: 2px solid color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
  border-bottom: 2px solid color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
  border-bottom-left-radius: 6px;
  pointer-events: none;
}

.topic-avatar-cluster {
  display: inline-flex;
  align-items: center;
  flex-shrink: 0;
}

.topic-avatar-slot {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 9999px;
  box-shadow: 0 0 0 1.5px var(--surface-section);
}

.topic-avatar-slot.is-rounded {
  border-radius: 5px;
}

.topic-avatar-slot + .topic-avatar-slot {
  margin-left: -5px;
}

.topic-avatar-more {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 18px;
  height: 18px;
  margin-left: -4px;
  padding: 0 4px;
  border-radius: 999px;
  background: var(--surface-raised);
  border: 1px solid var(--border-card);
  font-size: 10px;
  font-weight: 600;
  color: var(--text-muted);
}

.topic-fallback-icon {
  color: var(--accent-primary);
  flex-shrink: 0;
}

.topic-reply-count {
  color: var(--accent-primary);
  font-weight: 600;
  white-space: nowrap;
  flex-shrink: 0;
  font-variant-numeric: tabular-nums;
}

.topic-last-preview {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-muted);
}

.topic-last-time {
  flex-shrink: 0;
  white-space: nowrap;
  font-size: 11px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.topic-chevron {
  flex-shrink: 0;
  color: var(--text-muted);
  transition:
    transform var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.topic-summary-bar:hover .topic-chevron {
  transform: translateX(1px);
  color: var(--accent-primary);
}

@media (prefers-reduced-motion: reduce) {
  .topic-summary-bar,
  .topic-chevron {
    transition: none;
  }
  .topic-summary-bar:hover .topic-chevron {
    transform: none;
  }
}

:global(:root[data-reduced-motion='true']) .topic-summary-bar,
:global(:root[data-reduced-motion='true']) .topic-chevron {
  transition: none;
}

:global(:root[data-reduced-motion='true']) .topic-summary-bar:hover .topic-chevron {
  transform: none;
}
</style>
