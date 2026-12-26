<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Bot,
  MessageSquare,
  Server,
  Star,
  UserPlus,
  X,
} from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiButton } from '@denv/tinadec-ui/ui'
import {
  businessCardAnchor,
  businessCardTarget,
  closeBusinessCard,
} from '../lib/businessCard'
import { formatRoleLabel } from '../lib/labels'
import { useWorkspaceStore } from '../stores/workspace'

const emit = defineEmits<{
  (event: 'add-to-group', payload: { id: string; kind: 'user' | 'agent' | 'companion'; channelEntryId?: string }): void
  (event: 'view-profile', payload: { id: string; kind: 'user' | 'agent' | 'companion' }): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const cardRef = ref<HTMLElement | null>(null)
const profileExpanded = ref(false)
const actionBusy = ref(false)
const actionError = ref('')

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const target = computed(() => businessCardTarget.value)
const cardStyle = computed(() => ({
  left: `${businessCardAnchor.value.x}px`,
  top: `${businessCardAnchor.value.y}px`,
}))

const isSelf = computed(() => Boolean(target.value?.kind === 'user' && target.value.id === workspace.selfUserId))
const userRoleBadge = computed(() => {
  if (!target.value || target.value.kind !== 'user') return ''
  return formatRoleLabel(target.value.role, isZh.value, { hideMemberDefault: true })
})

watch(
  businessCardTarget,
  () => {
    actionBusy.value = false
    profileExpanded.value = false
    actionError.value = ''
  },
)

async function handleStartDm(): Promise<void> {
  const t = target.value
  if (!t || actionBusy.value) return
  actionBusy.value = true
  actionError.value = ''
  try {
    if (t.kind !== 'user') {
      await workspace.openAgentDm({ id: t.id, kind: t.kind }, t.channelEntryId)
    } else {
      await workspace.openMemberDm(t.id, t.name, t.channelEntryId)
    }
    if (target.value === t) closeBusinessCard()
  } catch (err: unknown) {
    if (target.value === t) actionError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (target.value === t) actionBusy.value = false
  }
}

function handleAddToGroup(): void {
  const t = target.value
  if (!t || actionBusy.value) return
  emit('add-to-group', { id: t.id, kind: t.kind, channelEntryId: t.channelEntryId })
  closeBusinessCard()
}

function handleViewProfile(): void {
  const t = target.value
  if (!t) return
  profileExpanded.value = !profileExpanded.value
  emit('view-profile', { id: t.id, kind: t.kind })
}

async function handleToggleStar(): Promise<void> {
  const t = target.value
  if (!t || t.kind !== 'user') return
  const updated = await workspace.toggleMemberStar(t.id)
  if (updated && businessCardTarget.value === t) {
    businessCardTarget.value = {
      ...businessCardTarget.value,
      starred: updated.starred,
    }
  }
}

function onPointerDown(event: PointerEvent): void {
  if (!businessCardTarget.value) return
  const el = event.target as HTMLElement | null
  if (!el) return
  if (cardRef.value?.contains(el)) return
  closeBusinessCard()
  profileExpanded.value = false
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && businessCardTarget.value) {
    event.preventDefault()
    closeBusinessCard()
    profileExpanded.value = false
  }
}

onMounted(() => {
  window.addEventListener('pointerdown', onPointerDown, true)
  window.addEventListener('keydown', onKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('pointerdown', onPointerDown, true)
  window.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <Teleport to="body">
    <Transition name="biz-card-pop">
      <div
        v-if="target"
        ref="cardRef"
        class="biz-card-island"
        role="dialog"
        aria-modal="false"
        data-testid="business-card-island"
        :data-entity-kind="target.kind"
        :style="cardStyle"
      >
        <header class="biz-card-head">
          <div class="biz-card-avatar-wrap">
            <DenvAvatar
              :id="target.id"
              :name="target.name"
              :avatar="target.avatar ?? null"
              :kind="target.kind !== 'user' ? 'agent' : 'user'"
              :rounded="target.kind !== 'user' ? 'rounded' : 'circle'"
              :size="46"
            />
            <span
              class="biz-card-dot"
              :class="target.online ? 'is-online' : 'is-offline'"
              aria-hidden="true"
            />
          </div>
          <div class="biz-card-id">
            <div class="biz-card-name-row">
              <strong class="biz-card-name" data-testid="business-card-name">{{ target.name }}</strong>
              <Bot
                v-if="target.kind !== 'user'"
                :size="13"
                :stroke-width="1.8"
                class="biz-card-bot-icon"
                aria-hidden="true"
              />
              <span v-else-if="userRoleBadge" class="biz-card-kind-pill">
                <span>{{ userRoleBadge }}</span>
              </span>
            </div>
            <span v-if="target.handle" class="biz-card-handle">@{{ target.handle.replace(/^@/, '') }}</span>
            <span v-else class="biz-card-handle">{{ target.id }}</span>
          </div>
          <button
            type="button"
            class="biz-card-close"
            :aria-label="copy('关闭', 'Close')"
            @click="closeBusinessCard"
          >
            <X :size="14" aria-hidden="true" />
          </button>
        </header>

        <p v-if="target.roleSummary || target.bio" class="biz-card-bio">
          {{ target.roleSummary || target.bio }}
        </p>

        <div v-if="target.kind !== 'user' && target.nodeName" class="biz-card-node-tag">
          <Server :size="12" aria-hidden="true" />
          <span>{{ target.nodeName }}{{ target.hostLabel ? (isZh ? `（${target.hostLabel}）` : ` (${target.hostLabel})`) : '' }}</span>
        </div>

        <div v-if="target.capabilities?.length" class="biz-card-caps">
          <span v-for="cap in target.capabilities.slice(0, 5)" :key="cap" class="biz-card-cap">
            {{ cap }}
          </span>
        </div>

        <div v-if="profileExpanded" class="biz-card-details" data-testid="business-card-details">
          <div class="biz-detail-row">
            <span>ID</span>
            <code>{{ target.id }}</code>
          </div>
          <div class="biz-detail-row">
            <span>{{ copy('状态', 'Status') }}</span>
            <span>{{ target.online ? copy('在线', 'Online') : copy('离线', 'Offline') }}</span>
          </div>
        </div>

        <p v-if="actionError" class="biz-card-error" role="alert" data-testid="business-card-error">
          {{ actionError }}
        </p>

        <footer class="biz-card-actions">
          <UiButton
            v-if="!isSelf"
            variant="default"
            size="xs"
            class="biz-action-btn"
            data-testid="business-card-dm-btn"
            :disabled="actionBusy"
            @click="handleStartDm"
          >
            <MessageSquare :size="13" aria-hidden="true" />
            <span>{{ copy('发私信', 'Message') }}</span>
          </UiButton>
          <UiButton
            v-if="!isSelf"
            :disabled="actionBusy"
            variant="outline"
            size="xs"
            class="biz-action-btn"
            data-testid="business-card-group-btn"
            @click="handleAddToGroup"
          >
            <UserPlus :size="13" aria-hidden="true" />
            <span>{{ copy('拉入群聊', 'Add to group') }}</span>
          </UiButton>
          <UiButton
            variant="ghost"
            size="xs"
            class="biz-action-btn"
            data-testid="business-card-profile-btn"
            @click="handleViewProfile"
          >
            <span>{{ profileExpanded ? copy('收起', 'Less') : copy('查看详情', 'Profile') }}</span>
          </UiButton>
          <button
            v-if="target.kind === 'user' && !isSelf"
            type="button"
            class="biz-star-btn"
            :class="{ 'is-starred': target.starred }"
            :title="target.starred ? copy('取消星标', 'Unstar') : copy('设为星标', 'Star')"
            @click="handleToggleStar"
          >
            <Star :size="13" aria-hidden="true" />
          </button>
        </footer>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.biz-card-island {
  position: fixed;
  z-index: 95;
  width: 304px;
  max-width: calc(100vw - 24px);
  max-height: calc(100dvh - 24px);
  overflow-y: auto;
  padding: 14px;
  border-radius: 14px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.biz-card-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: flex-start;
  gap: 10px;
}

.biz-card-avatar-wrap {
  position: relative;
  flex: none;
}

.biz-card-dot {
  position: absolute;
  right: -1px;
  bottom: -1px;
  width: 11px;
  height: 11px;
  border-radius: 999px;
  border: 2px solid var(--bg-overlay, #ffffff);
}

.biz-card-dot.is-online {
  background: var(--accent-success, #22c55e);
}

.biz-card-dot.is-offline {
  background: var(--text-muted);
}

.biz-card-id {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.biz-card-name-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.biz-card-name {
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.biz-card-bot-icon {
  flex-shrink: 0;
  color: var(--text-muted);
}

.biz-card-kind-pill {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 3px;
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 10px;
  color: var(--text-secondary);
  white-space: nowrap;
  flex-shrink: 0;
}

.biz-card-kind-pill svg {
  flex-shrink: 0;
}

.biz-card-handle {
  font-size: 11.5px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.biz-card-close {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.biz-card-close:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.biz-card-bio {
  margin: 0;
  font-size: 12px;
  line-height: 1.45;
  color: var(--text-secondary);
}

.biz-card-error {
  margin: 0;
  padding: 6px 8px;
  border-radius: 7px;
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
  font-size: 11.5px;
}

.biz-card-node-tag {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 5px 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 11.5px;
  color: var(--text-secondary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.biz-card-node-tag svg {
  flex-shrink: 0;
}

.biz-card-caps {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
}

.biz-card-cap {
  padding: 2px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 10.5px;
  color: var(--text-secondary);
}

.biz-card-details {
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 11px;
}

.biz-detail-row {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  color: var(--text-secondary);
}

.biz-detail-row code {
  font-family: var(--font-mono, ui-monospace, monospace);
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
}

.biz-card-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding-top: 2px;
}

.biz-action-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  white-space: nowrap;
}

.biz-action-btn :deep(svg) {
  flex-shrink: 0;
}

.biz-star-btn {
  margin-left: auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  border-radius: 7px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-muted);
  cursor: pointer;
}

.biz-star-btn.is-starred {
  color: var(--accent-warning, #eab308);
  border-color: color-mix(in srgb, var(--accent-warning, #eab308) 45%, var(--border-card));
}

.biz-card-pop-enter-active,
.biz-card-pop-leave-active {
  transition:
    opacity var(--duration-tap, 130ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    transform var(--duration-tap, 130ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.biz-card-pop-enter-from,
.biz-card-pop-leave-to {
  opacity: 0;
  transform: scale(0.96) translateY(4px);
}

:global(:root[data-reduced-motion='true']) .biz-card-pop-enter-active,
:global(:root[data-reduced-motion='true']) .biz-card-pop-leave-active {
  transition: none;
}
</style>
