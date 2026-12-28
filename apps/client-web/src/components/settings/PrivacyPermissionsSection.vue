<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import type { GuestVisibilityDto } from '@denv/ui-core/generated/contracts.gen'
import { activeChannelEntry, channelScope } from '../../lib/channelRegistry'
import { loadRoles, policy, readonly as channelReadOnly, roles } from '../../lib/perm'
import { usePrefs, type DmPolicy, type HighRiskToolPolicy } from '../../lib/prefs'
import { getGuestVisibility, listDirectoryMembers, putGuestVisibility } from '../../lib/realApi'
import { blockUser, getMyPresence, listMyBlocks, putMyPresence, unblockUser, type BlockedUserItem } from '../../lib/p1Api'
import { currentBaseRole, currentRoleTagIds } from '../../lib/sessionBoot'
import { canManageGuestVisibility, clearSettingsFeedback, settingsFailed, settingsSaved } from '../../lib/settings'
import { loadWorkViews, workItems, workMilestones } from '../../lib/work'
import { useWorkspaceStore } from '../../stores/workspace'

const { t, locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const { prefs, setPref } = usePrefs()
const workspace = useWorkspaceStore()

const dmPolicyOptions = computed(() => [
  { value: 'everyone', label: t('settings.dmPolicyEveryone') },
  { value: 'channel_members', label: t('settings.dmPolicyChannelMembers') },
  { value: 'friends_only', label: t('settings.dmPolicyFriendsOnly') },
])

const highRiskPolicyOptions = computed(() => [
  { value: 'ask', label: t('settings.highRiskAsk') },
  { value: 'deny', label: t('settings.highRiskDeny') },
])

const presenceStatus = ref<'online' | 'busy' | 'away' | 'invisible'>('online')
const blockedUsers = ref<BlockedUserItem[]>([])
const newBlockUserId = ref('')
const presenceOptions = computed(() => [
  { value: 'online', label: copy('在线', 'Online') },
  { value: 'busy', label: copy('忙碌', 'Busy') },
  { value: 'away', label: copy('离开', 'Away') },
  { value: 'invisible', label: copy('隐身', 'Invisible') },
])

async function loadPresenceAndBlocks(): Promise<void> {
  try {
    const [pr, bl] = await Promise.all([
      getMyPresence().catch(() => null),
      listMyBlocks().catch(() => ({ items: [] })),
    ])
    if (pr?.status) presenceStatus.value = pr.status
    blockedUsers.value = bl.items ?? []
  } catch {
    // Ignore when signed out.
  }
}

async function handlePresenceChange(val: string): Promise<void> {
  if (val !== 'online' && val !== 'busy' && val !== 'away' && val !== 'invisible') return
  presenceStatus.value = val
  try {
    await putMyPresence(val)
    settingsSaved(t('settings.saved'))
  } catch (err) {
    settingsFailed(err)
  }
}

async function handleAddBlock(): Promise<void> {
  const uid = newBlockUserId.value.trim()
  if (!uid) return
  try {
    await blockUser(uid)
    newBlockUserId.value = ''
    await loadPresenceAndBlocks()
    settingsSaved(copy('已加入黑名单', 'User blocked'))
  } catch (err) {
    settingsFailed(err)
  }
}

async function handleRemoveBlock(uid: string): Promise<void> {
  try {
    await unblockUser(uid)
    blockedUsers.value = blockedUsers.value.filter((b) => b.blocked_user_id !== uid)
    settingsSaved(copy('已移出黑名单', 'User unblocked'))
  } catch (err) {
    settingsFailed(err)
  }
}

onMounted(() => { void loadPresenceAndBlocks() })

function updateToggle<K extends 'showPresence' | 'sendReadReceipts' | 'autoApproveReadOnlyTools'>(
  key: K,
  value: boolean,
): void {
  setPref(key, value)
  settingsSaved(t('settings.saved'))
}

function updateDmPolicy(value: string): void {
  if (value === 'everyone' || value === 'channel_members' || value === 'friends_only') {
    setPref('dmPolicy', value as DmPolicy)
    settingsSaved(t('settings.saved'))
  }
}

function updateHighRiskPolicy(value: string): void {
  if (value === 'ask' || value === 'deny') {
    setPref('highRiskToolPolicy', value as HighRiskToolPolicy)
    settingsSaved(t('settings.saved'))
  }
}

const grantKeys = ['conversation_ids', 'work_item_ids', 'milestone_ids'] as const
type GrantField = typeof grantKeys[number]
const scope = computed(() => channelScope(activeChannelEntry.value))
const canManageGuests = computed(() => {
  const entry = activeChannelEntry.value
  return !!workspace.selfUserId && (!entry?.userId || entry.userId === workspace.selfUserId) &&
    policy.value?.channel_id === workspace.activeChannelId && !channelReadOnly.value &&
    canManageGuestVisibility(workspace.activeChannelId, currentBaseRole.value, currentRoleTagIds.value, roles.value)
})
const guestOptions = shallowRef<{ value: string; label: string }[]>([])
const guestUserId = ref('')
const loaded = shallowRef<GuestVisibilityDto | null>(null)
const draft = reactive<Record<GrantField, string>>({ conversation_ids: '', work_item_ids: '', milestone_ids: '' })
const loading = ref(false)
const savingGuest = ref(false)
const loadFailed = ref(false)
let request: AbortController | undefined

const groups = computed(() => workspace.conversations.filter((c) =>
  c.channel_id === workspace.activeChannelId && !c.archived && (c.kind === 'group' || c.kind === 'announcement'),
))
const grantFields = computed(() => [
  { key: 'conversation_ids', name: 'conversations', title: t('settings.guestConversations'), items: groups.value },
  { key: 'work_item_ids', name: 'work', title: t('settings.guestWorkItems'), items: workItems.value },
  { key: 'milestone_ids', name: 'milestones', title: t('settings.guestMilestones'), items: workMilestones.value },
] as const)

function splitList(value: string): string[] {
  return [...new Set(value.split(/[\s,，]+/).filter(Boolean))]
}

const selection = computed(() => ({
  conversation_ids: splitList(draft.conversation_ids),
  work_item_ids: splitList(draft.work_item_ids),
  milestone_ids: splitList(draft.milestone_ids),
}))
const invalidGroup = computed(() => selection.value.conversation_ids.some((id) =>
  !loaded.value?.conversation_ids.includes(id) && !groups.value.some((c) => c.id === id),
))
const canSaveGuest = computed(() => {
  const original = loaded.value
  if (!original || !canManageGuests.value || savingGuest.value || original.user_id !== guestUserId.value || invalidGroup.value) return false
  return grantKeys.some((key) => {
    const ids = selection.value[key]
    return ids.length !== original[key].length || ids.some((id) => !original[key].includes(id))
  })
})

function toggleGrant(key: GrantField, id: string): void {
  const ids = selection.value[key]
  draft[key] = (ids.includes(id) ? ids.filter((v) => v !== id) : [...ids, id]).join(', ')
}

function applyGuestPolicy(next: GuestVisibilityDto | null): void {
  loaded.value = next
  for (const key of grantKeys) draft[key] = next?.[key].join(', ') ?? ''
}

async function loadGuest(): Promise<void> {
  request?.abort()
  applyGuestPolicy(null)
  loadFailed.value = false
  loading.value = false
  savingGuest.value = false
  if (!canManageGuests.value) return
  const id = guestUserId.value
  const controller = new AbortController()
  request = controller
  loading.value = true
  try {
    if (id) {
      const result = await getGuestVisibility(id, controller.signal)
      if (!controller.signal.aborted) applyGuestPolicy(result)
    } else {
      const directory = await listDirectoryMembers({}, { signal: controller.signal })
      if (controller.signal.aborted) return
      guestOptions.value = (directory.items ?? [])
        .filter((m) => m.channel_id === workspace.activeChannelId && m.base_role === 'guest' && m.status === 'active')
        .map((m) => ({
          value: m.user_id,
          label: m.display_name && m.handle ? `${m.display_name} (@${m.handle})` : m.display_name || m.handle || m.user_id,
        }))
    }
  } catch {
    if (!controller.signal.aborted) loadFailed.value = true
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}

watch([scope, currentBaseRole, currentRoleTagIds], () => {
  if (currentBaseRole.value === 'member' && currentRoleTagIds.value.length) void loadRoles()
}, { immediate: true })

watch([scope, () => workspace.selfUserId, () => workspace.activeChannelId, canManageGuests], () => {
  guestOptions.value = []
  if (guestUserId.value) guestUserId.value = ''
  else void loadGuest()
  if (canManageGuests.value) void loadWorkViews()
}, { immediate: true, flush: 'sync' })

watch(guestUserId, () => {
  clearSettingsFeedback()
  void loadGuest()
}, { flush: 'sync' })

onBeforeUnmount(() => request?.abort())

async function saveGuestVisibility(): Promise<void> {
  if (!canSaveGuest.value) return
  const id = guestUserId.value
  const owner = request
  savingGuest.value = true
  try {
    const saved = await putGuestVisibility(id, { user_id: id, ...selection.value })
    if (owner?.signal.aborted) return
    applyGuestPolicy(saved)
    settingsSaved(t('settings.saved'))
  } catch (err: unknown) {
    if (!owner?.signal.aborted) settingsFailed(err)
  } finally {
    if (!owner?.signal.aborted) savingGuest.value = false
  }
}
</script>

<template>
  <section class="privacy-section" data-testid="settings-privacy">
    <div class="settings-section-head">
      <h2>{{ t('settings.section.privacy') }}</h2>
      <p>{{ t('settings.sectionDesc.privacy') }}</p>
    </div>

    <!-- Card 1: Presence & Messaging Privacy -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.presencePrivacyTitle') }}</h3>
          <p>{{ t('settings.presencePrivacyDesc') }}</p>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.showPresence') }} <span class="settings-pill">{{ t('settings.comingSoonBadge') }}</span></span>
          <span class="settings-row-desc">{{ t('settings.showPresenceDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.showPresence"
            :disabled="true"
            :aria-label="t('settings.showPresence')"
            data-testid="settings-show-presence"
            @update:model-value="updateToggle('showPresence', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.sendReadReceipts') }} <span class="settings-pill">{{ t('settings.comingSoonBadge') }}</span></span>
          <span class="settings-row-desc">{{ t('settings.sendReadReceiptsDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.sendReadReceipts"
            :disabled="true"
            :aria-label="t('settings.sendReadReceipts')"
            data-testid="settings-read-receipts"
            @update:model-value="updateToggle('sendReadReceipts', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.dmPolicy') }} <span class="settings-pill">{{ t('settings.comingSoonBadge') }}</span></span>
          <span class="settings-row-desc">{{ t('settings.dmPolicyDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField
            class="privacy-select"
            :value="prefs.dmPolicy"
            :options="dmPolicyOptions"
            :disabled="true"
            :aria-label="t('settings.dmPolicy')"
            data-testid="settings-dm-policy"
            @change="updateDmPolicy"
          />
        </div>
      </div>
    </div>

    <!-- Live Cross-Device Presence & Blocklist (P1) -->
    <div class="settings-card" data-testid="settings-presence-blocks">
      <div class="settings-card-head">
        <div>
          <h3>{{ copy('在线状态与黑名单', 'Presence & Blocklist') }}</h3>
          <p>{{ copy('状态会实时同步至服务端并在多设备间保持一致。', 'Synced across your signed-in devices.') }}</p>
        </div>
      </div>
      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ copy('当前在线状态', 'Current presence') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField
            class="privacy-select"
            :value="presenceStatus"
            :options="presenceOptions"
            :aria-label="copy('当前在线状态', 'Current presence')"
            @change="handlePresenceChange"
          />
        </div>
      </div>
      <div class="settings-field-col" style="gap:8px;margin-top:8px;">
        <span class="settings-field-label">{{ copy('已屏蔽用户（黑名单）', 'Blocked users') }} ({{ blockedUsers.length }})</span>
        <div style="display:flex;gap:8px;">
          <UiInput v-model="newBlockUserId" :placeholder="copy('输入要屏蔽的用户 ID', 'User ID to block')" />
          <UiButton variant="outline" size="sm" :disabled="!newBlockUserId.trim()" @click="handleAddBlock">{{ copy('屏蔽', 'Block') }}</UiButton>
        </div>
        <div v-for="b in blockedUsers" :key="b.blocked_user_id" class="settings-row">
          <code class="settings-field-hint">{{ b.blocked_user_id }}</code>
          <UiButton variant="ghost" size="xs" @click="handleRemoveBlock(b.blocked_user_id)">{{ copy('解除屏蔽', 'Unblock') }}</UiButton>
        </div>
      </div>
    </div>

    <!-- Card 2: Personal Agent Tool Approval Defaults -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.agentApprovalTitle') }}</h3>
          <p>{{ t('settings.agentApprovalDesc') }} {{ copy('（服务端强制策略即将接入，当前为只读预览）', '(Server-side enforcement coming soon; preview only)') }}</p>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.highRiskToolPolicy') }} <span class="settings-pill">{{ t('settings.comingSoonBadge') }}</span></span>
          <span class="settings-row-desc">{{ t('settings.highRiskToolPolicyDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField
            class="privacy-select"
            :value="prefs.highRiskToolPolicy"
            :options="highRiskPolicyOptions"
            :disabled="true"
            :aria-label="t('settings.highRiskToolPolicy')"
            data-testid="settings-high-risk-policy"
            @change="updateHighRiskPolicy"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.autoApproveReadOnly') }} <span class="settings-pill">{{ t('settings.comingSoonBadge') }}</span></span>
          <span class="settings-row-desc">{{ t('settings.autoApproveReadOnlyDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.autoApproveReadOnlyTools"
            :disabled="true"
            :aria-label="t('settings.autoApproveReadOnly')"
            data-testid="settings-auto-approve-readonly"
            @update:model-value="updateToggle('autoApproveReadOnlyTools', $event)"
          />
        </div>
      </div>
    </div>

    <div v-if="canManageGuests" class="settings-card" data-testid="settings-guest-scope">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.guestVisibilityTitle') }}</h3>
          <p>{{ t('settings.guestHint') }}</p>
        </div>
      </div>

      <div class="settings-field-grid guest-grid">
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-guest-user">{{ t('settings.guestUser') }}</label>
          <UiSelectField
            id="denv-guest-user"
            v-model="guestUserId"
            :options="guestOptions"
            :disabled="savingGuest || guestOptions.length === 0"
            :aria-label="t('settings.guestUser')"
            :placeholder="copy('选择访客成员…', 'Select a guest…')"
            data-testid="settings-guest-user"
          />
        </div>
        <div v-if="loading" class="settings-row-desc" role="status">{{ copy('正在加载…', 'Loading…') }}</div>
        <div v-else-if="loadFailed" class="settings-field-col" role="alert">
          {{ copy('读取失败，未变更授权。', 'Could not load guest access. No changes made.') }}
          <UiButton variant="outline" size="sm" data-testid="settings-guest-retry" @click="loadGuest">
            {{ copy('重新加载', 'Retry') }}
          </UiButton>
        </div>
        <p v-else-if="!guestOptions.length" class="settings-row-desc">
          {{ copy('当前频道没有活跃访客。', 'No active guests in this channel.') }}
        </p>
        <template v-if="loaded">
          <div v-for="field in grantFields" :key="field.key" class="settings-field-col">
            <label class="settings-field-label" :for="'denv-guest-' + field.name">{{ field.title }}</label>
            <UiInput
              :id="'denv-guest-' + field.name"
              v-model="draft[field.key]"
              :disabled="savingGuest"
              :data-testid="'settings-guest-' + field.name"
              :placeholder="copy('点选下方资源或输入 ID', 'Select resources below or enter IDs')"
            />
            <div v-if="field.items.length" class="guest-chip-picker">
              <button
                v-for="item in field.items"
                :key="item.id"
                type="button"
                class="guest-chip"
                :disabled="savingGuest"
                :aria-pressed="selection[field.key].includes(item.id)"
                @click="toggleGrant(field.key, item.id)"
              >{{ item.title || item.id }}</button>
            </div>
            <span v-if="field.key === 'conversation_ids' && invalidGroup" role="alert" class="settings-row-desc">
              {{ copy('只能新增当前频道的活跃群聊或公告。', 'Only active groups and announcements in this channel can be added.') }}
            </span>
          </div>
        </template>
      </div>

      <div class="settings-actions">
        <UiButton variant="outline" size="sm" :disabled="!canSaveGuest" data-testid="settings-guest-save" @click="saveGuestVisibility">
          {{ t('settings.save') }}
        </UiButton>
      </div>
    </div>
  </section>
</template>

<style scoped>
.privacy-select {
  min-width: 176px;
}

.guest-grid {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.guest-chip-picker {
  display: flex;
  flex-wrap: wrap;
  max-height: 9rem;
  overflow-y: auto;
  gap: 5px;
  margin-top: 6px;
}

.guest-chip {
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 11px;
  cursor: pointer;
}

.guest-chip[aria-pressed="true"] {
  border-color: var(--accent-primary);
  background: color-mix(in srgb, var(--accent-primary) 14%, transparent);
  color: var(--text-primary);
  font-weight: 600;
}

@media (max-width: 600px) {
  .guest-grid {
    grid-template-columns: 1fr;
  }
}
</style>
