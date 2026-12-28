<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { AlignJustify, MessageCircle, PanelRight, Maximize2 } from '@lucide/vue'
import { UiButton, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import { ChatStyleValues, type ChatStyle } from '@denv/ui-core/generated/contracts.gen'
import { usePrefs, type DetailViewMode } from '../../lib/prefs'
import { settingsSaved } from '../../lib/settings'
import { useWorkspaceStore } from '../../stores/workspace'

const { t } = useI18n()
const workspace = useWorkspaceStore()
const { prefs, setPref } = usePrefs()

const chatStyleOptions = computed(() =>
  ChatStyleValues.map((style) => ({
    value: style,
    label: style === 'bubble' ? t('settings.chatStyleBubble') : t('settings.chatStyleCompact'),
  })),
)

const detailViewOptions = computed<Array<{ value: DetailViewMode; label: string; icon: typeof PanelRight }>>(() => [
  { value: 'focus', label: t('settings.detailViewModeFocus'), icon: Maximize2 },
  { value: 'drawer', label: t('settings.detailViewModeDrawer'), icon: PanelRight },
])

function channelStyle(channelId: string): ChatStyle {
  return (
    workspace.styleOverrides[channelId]
    ?? workspace.channels.find((channel) => channel.id === channelId)?.default_chat_style
    ?? prefs.value.groupDefaultChatStyle
  )
}

function hasOverride(channelId: string): boolean {
  if (workspace.styleOverrides[channelId] !== undefined) return true
  return (
    workspace.channelKindOverrides[`${channelId}:dm`] !== undefined ||
    workspace.channelKindOverrides[`${channelId}:group`] !== undefined
  )
}

function setDmDefault(style: ChatStyle): void {
  setPref('dmDefaultChatStyle', style)
  settingsSaved(t('settings.saved'))
}

function setGroupDefault(style: ChatStyle): void {
  setPref('groupDefaultChatStyle', style)
  settingsSaved(t('settings.saved'))
}

function handleChannelStyleChange(channelId: string, value: string): void {
  if (value === 'bubble' || value === 'compact') {
    workspace.setChatStyle(channelId, value)
    settingsSaved(t('settings.saved'))
  }
}

function clearChannelStyle(channelId: string): void {
  workspace.clearStyleOverride(channelId)
  settingsSaved(t('settings.saved'))
}

function updateToggle<K extends 'sendOnEnter' | 'groupConsecutiveMessages' | 'topicReplyAlsoBroadcast'>(
  key: K,
  value: boolean,
): void {
  setPref(key, value)
  settingsSaved(t('settings.saved'))
}

function setDetailViewMode(mode: DetailViewMode): void {
  setPref('detailViewMode', mode)
  settingsSaved(t('settings.saved'))
}
</script>

<template>
  <section class="chat-defaults-section" data-testid="settings-chat">
    <div class="settings-section-head">
      <h2>{{ t('settings.section.chat') }}</h2>
      <p>{{ t('settings.sectionDesc.chat') }}</p>
    </div>

    <!-- Card 1: DM & Group Default Layouts -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.chatDefaultsTitle') }}</h3>
          <p>{{ t('settings.chatDefaultsDesc') }}</p>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.dmDefaultStyle') }}</span>
          <span class="settings-row-desc">{{ t('settings.dmDefaultStyleDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <div class="settings-segmented settings-segmented--inline" role="radiogroup" :aria-label="t('settings.dmDefaultStyle')">
            <button
              type="button"
              role="radio"
              :aria-checked="prefs.dmDefaultChatStyle === 'bubble'"
              class="settings-segment-btn"
              :class="{ active: prefs.dmDefaultChatStyle === 'bubble' }"
              data-testid="settings-dm-style-bubble"
              @click="setDmDefault('bubble')"
            >
              <MessageCircle :size="13" aria-hidden="true" />
              <span>{{ t('settings.chatStyleBubble') }}</span>
            </button>
            <button
              type="button"
              role="radio"
              :aria-checked="prefs.dmDefaultChatStyle === 'compact'"
              class="settings-segment-btn"
              :class="{ active: prefs.dmDefaultChatStyle === 'compact' }"
              data-testid="settings-dm-style-compact"
              @click="setDmDefault('compact')"
            >
              <AlignJustify :size="13" aria-hidden="true" />
              <span>{{ t('settings.chatStyleCompact') }}</span>
            </button>
          </div>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.groupDefaultStyle') }}</span>
          <span class="settings-row-desc">{{ t('settings.groupDefaultStyleDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <div class="settings-segmented settings-segmented--inline" role="radiogroup" :aria-label="t('settings.groupDefaultStyle')">
            <button
              type="button"
              role="radio"
              :aria-checked="prefs.groupDefaultChatStyle === 'compact'"
              class="settings-segment-btn"
              :class="{ active: prefs.groupDefaultChatStyle === 'compact' }"
              data-testid="settings-group-style-compact"
              @click="setGroupDefault('compact')"
            >
              <AlignJustify :size="13" aria-hidden="true" />
              <span>{{ t('settings.chatStyleCompact') }}</span>
            </button>
            <button
              type="button"
              role="radio"
              :aria-checked="prefs.groupDefaultChatStyle === 'bubble'"
              class="settings-segment-btn"
              :class="{ active: prefs.groupDefaultChatStyle === 'bubble' }"
              data-testid="settings-group-style-bubble"
              @click="setGroupDefault('bubble')"
            >
              <MessageCircle :size="13" aria-hidden="true" />
              <span>{{ t('settings.chatStyleBubble') }}</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- Card 2: Composer & Topic Behaviour -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.composerTopicTitle') }}</h3>
          <p>{{ t('settings.composerTopicDesc') }}</p>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.sendOnEnter') }}</span>
          <span class="settings-row-desc">{{ t('settings.sendOnEnterDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.sendOnEnter"
            :aria-label="t('settings.sendOnEnter')"
            data-testid="settings-send-on-enter"
            @update:model-value="updateToggle('sendOnEnter', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.groupConsecutive') }} <span class="settings-pill">{{ t('settings.comingSoonBadge') }}</span></span>
          <span class="settings-row-desc">{{ t('settings.groupConsecutiveDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.groupConsecutiveMessages"
            :disabled="true"
            :aria-label="t('settings.groupConsecutive')"
            data-testid="settings-group-consecutive"
            @update:model-value="updateToggle('groupConsecutiveMessages', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.detailViewMode') }}</span>
          <span class="settings-row-desc">{{ t('settings.detailViewModeDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <div
            class="settings-segmented settings-segmented--inline"
            role="radiogroup"
            :aria-label="t('settings.detailViewMode')"
            data-testid="settings-detail-mode-group"
          >
            <button
              v-for="opt in detailViewOptions"
              :key="opt.value"
              type="button"
              role="radio"
              :aria-checked="prefs.detailViewMode === opt.value"
              class="settings-segment-btn"
              :class="{ active: prefs.detailViewMode === opt.value }"
              :data-testid="`settings-topic-mode-${opt.value}`"
              @click="setDetailViewMode(opt.value)"
            >
              <component :is="opt.icon" :size="13" aria-hidden="true" />
              <span>{{ opt.label }}</span>
            </button>
          </div>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.topicReplyBroadcast') }}</span>
          <span class="settings-row-desc">{{ t('settings.topicReplyBroadcastDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.topicReplyAlsoBroadcast"
            :aria-label="t('settings.topicReplyBroadcast')"
            data-testid="settings-topic-broadcast"
            @update:model-value="updateToggle('topicReplyAlsoBroadcast', $event)"
          />
        </div>
      </div>
    </div>

    <!-- Card 3: Per-Channel Overrides -->
    <div v-if="workspace.channels.length > 0" class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.channelOverridesTitle') }}</h3>
          <p>{{ t('settings.chatHint') }}</p>
        </div>
      </div>

      <div
        v-for="channel in workspace.channels"
        :key="channel.id"
        class="settings-row"
        :data-testid="`settings-chat-${channel.id}`"
      >
        <div class="settings-row-info">
          <span class="settings-row-title">{{ channel.name }}</span>
          <span v-if="channel.description" class="settings-row-desc">{{ channel.description }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField
            class="chat-channel-select"
            :value="channelStyle(channel.id)"
            :options="chatStyleOptions"
            :aria-label="channel.name"
            :data-testid="`settings-chat-style-${channel.id}`"
            @change="handleChannelStyleChange(channel.id, $event)"
          />
          <UiButton
            variant="outline"
            size="sm"
            :disabled="!hasOverride(channel.id)"
            :data-testid="`settings-chat-clear-${channel.id}`"
            @click="clearChannelStyle(channel.id)"
          >
            {{ t('settings.followDefault') }}
          </UiButton>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.chat-channel-select {
  min-width: 124px;
}
</style>
