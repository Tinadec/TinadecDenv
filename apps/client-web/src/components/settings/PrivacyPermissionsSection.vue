<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import type { GuestVisibilityDto } from '@denv/ui-core/generated/contracts.gen'
import { adapter } from '../../lib/client'
import { usePrefs, type DmPolicy, type HighRiskToolPolicy } from '../../lib/prefs'
import { settingsFailed, settingsSaved } from '../../lib/settings'

const { t } = useI18n()
const { prefs, setPref } = usePrefs()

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
          <UiInput
            id="denv-guest-user"
            v-model="guestUserId"
            data-testid="settings-guest-user"
            placeholder="usr_guest_01"
          />
        </div>
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-guest-convs">{{ t('settings.guestConversations') }}</label>
          <UiInput
            id="denv-guest-convs"
            v-model="guestConversations"
            data-testid="settings-guest-conversations"
            placeholder="cnv_a, cnv_b"
          />
        </div>
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-guest-work">{{ t('settings.guestWorkItems') }}</label>
          <UiInput
            id="denv-guest-work"
            v-model="guestWorkItems"
            data-testid="settings-guest-work"
            placeholder="wrk_1, wrk_2"
          />
        </div>
        <div class="settings-field-col">
          <label class="settings-field-label" for="denv-guest-ms">{{ t('settings.guestMilestones') }}</label>
          <UiInput
            id="denv-guest-ms"
            v-model="guestMilestones"
            data-testid="settings-guest-milestones"
            placeholder="mls_1"
          />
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

@media (max-width: 600px) {
  .guest-grid {
    grid-template-columns: 1fr;
  }
}
</style>
