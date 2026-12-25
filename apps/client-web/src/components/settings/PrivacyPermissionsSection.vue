<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import type { GuestVisibilityDto } from '@denv/ui-core/generated/contracts.gen'
import { adapter } from '../../lib/client'
import { usePrefs, type DmPolicy, type HighRiskToolPolicy } from '../../lib/prefs'
import { settingsFailed, settingsSaved } from '../../lib/settings'
import { loadWorkViews, workItems, workMilestones } from '../../lib/work'
import { useWorkspaceStore } from '../../stores/workspace'

const { t, locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const { prefs, setPref } = usePrefs()
const workspace = useWorkspaceStore()

const guestOptions = computed(() =>
  workspace.directoryMembers
    .filter((m) => (m.base_role || '').toLowerCase() === 'guest' || true)
    .map((m) => ({
      value: m.user_id,
      label: m.display_name && m.handle ? `${m.display_name} (@${m.handle})` : (m.display_name || m.handle || m.user_id),
    })),
)

const conversationOptions = computed(() =>
  workspace.visibleConversations.filter((c) => !c.archived).map((c) => ({ id: c.id, label: c.title || c.id })),
)

onMounted(() => {
  void workspace.refreshDirectory()
  void loadWorkViews()
})

function toggleCsvToken(current: string, id: string): string {
  const list = splitList(current)
  return list.includes(id) ? list.filter((x) => x !== id).join(', ') : [...list, id].join(', ')
}

const dmPolicyOptions = computed(() => [
  { value: 'everyone', label: t('settings.dmPolicyEveryone') },
  { value: 'channel_members', label: t('settings.dmPolicyChannelMembers') },
  { value: 'friends_only', label: t('settings.dmPolicyFriendsOnly') },
])

const highRiskPolicyOptions = computed(() => [
  { value: 'ask', label: t('settings.highRiskAsk') },
  { value: 'deny', label: t('settings.highRiskDeny') },
])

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

// ---- Guest visibility scope (scoped resource sharing) ----
const guestUserId = ref('')
const guestConversations = ref('')
const guestWorkItems = ref('')
const guestMilestones = ref('')
const savingGuest = ref(false)

function splitList(value: string): string[] {
  return value
    .split(/[\s,]+/)
    .map((entry) => entry.trim())
    .filter((entry) => entry !== '')
}

async function saveGuestVisibility(): Promise<void> {
  const userId = guestUserId.value.trim()
  if (userId === '' || savingGuest.value) return
  savingGuest.value = true
  const body: GuestVisibilityDto = {
    user_id: userId,
    conversation_ids: splitList(guestConversations.value),
    work_item_ids: splitList(guestWorkItems.value),
    milestone_ids: splitList(guestMilestones.value),
  }
  try {
    await adapter.rest.call<GuestVisibilityDto, GuestVisibilityDto>('GuestVisibilityPut', {
      path: { userId },
      body,
    })
    settingsSaved(t('settings.saved'))
  } catch (err: unknown) {
    settingsFailed(err)
  } finally {
    savingGuest.value = false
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
          <span class="settings-row-title">{{ t('settings.showPresence') }}</span>
          <span class="settings-row-desc">{{ t('settings.showPresenceDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.showPresence"
            :aria-label="t('settings.showPresence')"
            data-testid="settings-show-presence"
            @update:model-value="updateToggle('showPresence', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.sendReadReceipts') }}</span>
          <span class="settings-row-desc">{{ t('settings.sendReadReceiptsDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.sendReadReceipts"
            :aria-label="t('settings.sendReadReceipts')"
            data-testid="settings-read-receipts"
            @update:model-value="updateToggle('sendReadReceipts', $event)"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.dmPolicy') }}</span>
          <span class="settings-row-desc">{{ t('settings.dmPolicyDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField
            class="privacy-select"
            :value="prefs.dmPolicy"
            :options="dmPolicyOptions"
            :aria-label="t('settings.dmPolicy')"
            data-testid="settings-dm-policy"
            @change="updateDmPolicy"
          />
        </div>
      </div>
    </div>

    <!-- Card 2: Personal Agent Tool Approval Defaults -->
    <div class="settings-card">
      <div class="settings-card-head">
        <div>
          <h3>{{ t('settings.agentApprovalTitle') }}</h3>
          <p>{{ t('settings.agentApprovalDesc') }}</p>
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.highRiskToolPolicy') }}</span>
          <span class="settings-row-desc">{{ t('settings.highRiskToolPolicyDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSelectField
            class="privacy-select"
            :value="prefs.highRiskToolPolicy"
            :options="highRiskPolicyOptions"
            :aria-label="t('settings.highRiskToolPolicy')"
            data-testid="settings-high-risk-policy"
            @change="updateHighRiskPolicy"
          />
        </div>
      </div>

      <div class="settings-row">
        <div class="settings-row-info">
          <span class="settings-row-title">{{ t('settings.autoApproveReadOnly') }}</span>
          <span class="settings-row-desc">{{ t('settings.autoApproveReadOnlyDesc') }}</span>
        </div>
        <div class="settings-row-control">
          <UiSwitch
            :model-value="prefs.autoApproveReadOnlyTools"
            :aria-label="t('settings.autoApproveReadOnly')"
            data-testid="settings-auto-approve-readonly"
            @update:model-value="updateToggle('autoApproveReadOnlyTools', $event)"
          />
        </div>
      </div>
    </div>

    <!-- Card 3: Guest Visibility Scope -->
    <div class="settings-card">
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
            v-if="guestOptions.length > 0"
            v-model="guestUserId"
            :options="guestOptions"
            :placeholder="copy('选择访客成员…', 'Select guest…')"
            data-testid="settings-guest-user"
          />
          <UiInput
            v-else
            id="denv-guest-user"
            v-model="guestUserId"
            data-testid="settings-guest-user"
            :placeholder="copy('输入访客 ID…', 'Enter guest user ID…')"
          />
        </div>
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-guest-convs">{{ t('settings.guestConversations') }}</label>
          <UiInput
            id="denv-guest-convs"
            v-model="guestConversations"
            data-testid="settings-guest-conversations"
            :placeholder="copy('点选下方群聊或输入 ID', 'Pick rooms below or enter IDs')"
          />
          <div v-if="conversationOptions.length" class="guest-chip-picker">
            <button
              v-for="c in conversationOptions.slice(0, 8)"
              :key="c.id"
              type="button"
              class="guest-chip"
              :class="{ 'is-selected': splitList(guestConversations).includes(c.id) }"
              @click="guestConversations = toggleCsvToken(guestConversations, c.id)"
            >{{ c.label }}</button>
          </div>
        </div>
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-guest-work">{{ t('settings.guestWorkItems') }}</label>
          <UiInput
            id="denv-guest-work"
            v-model="guestWorkItems"
            data-testid="settings-guest-work"
            :placeholder="copy('点选下方工作项或输入 ID', 'Pick work items below or enter IDs')"
          />
          <div v-if="workItems.length" class="guest-chip-picker">
            <button
              v-for="w in workItems.slice(0, 8)"
              :key="w.id"
              type="button"
              class="guest-chip"
              :class="{ 'is-selected': splitList(guestWorkItems).includes(w.id) }"
              @click="guestWorkItems = toggleCsvToken(guestWorkItems, w.id)"
            >{{ w.title }}</button>
          </div>
        </div>
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-guest-ms">{{ t('settings.guestMilestones') }}</label>
          <UiInput
            id="denv-guest-ms"
            v-model="guestMilestones"
            data-testid="settings-guest-milestones"
            :placeholder="copy('点选下方里程碑或输入 ID', 'Pick milestones below or enter IDs')"
          />
          <div v-if="workMilestones.length" class="guest-chip-picker">
            <button
              v-for="ms in workMilestones.slice(0, 8)"
              :key="ms.id"
              type="button"
              class="guest-chip"
              :class="{ 'is-selected': splitList(guestMilestones).includes(ms.id) }"
              @click="guestMilestones = toggleCsvToken(guestMilestones, ms.id)"
            >{{ ms.title }}</button>
          </div>
        </div>
      </div>

      <div class="settings-actions">
        <UiButton
          variant="outline"
          size="sm"
          :disabled="savingGuest || !guestUserId.trim()"
          data-testid="settings-guest-save"
          @click="saveGuestVisibility"
        >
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
  gap: 5px;
  margin-top: 6px;
}

.guest-chip {
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 11px;
  cursor: pointer;
}

.guest-chip.is-selected {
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
