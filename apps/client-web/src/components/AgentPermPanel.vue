<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Bot, Check, Shield, Sparkles, X } from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiSelectField } from '@denv/tinadec-ui/ui'
import {
  agents,
  appliedGrants,
  compileNl,
  confirmGrants,
  diffEntries,
  diffWarnings,
  discardDiff,
  loadAgents,
  loadRoles,
  permError,
  proposedGrants,
  roles,
} from '../lib/perm'
import { channelBearer } from '../lib/client'
import { formatAgentStateLabel, formatPermGroupLabel } from '../lib/labels'
import { patchAgentCard } from '../lib/realApi'
import AvatarUrlEditor from './settings/AvatarUrlEditor.vue'

const { t, locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

const activeAgentId = ref('')
const instruction = ref('')
const avatarSaving = ref(false)
const avatarError = ref('')

async function saveAgentAvatarUrl(url: string): Promise<void> {
  if (!activeAgent.value || avatarSaving.value) return
  avatarSaving.value = true
  avatarError.value = ''
  try {
    await patchAgentCard(activeAgent.value.id, { avatar_pet_key: url || 'default' })
    await loadAgents()
  } catch (err: unknown) {
    avatarError.value = err instanceof Error ? err.message : String(err)
  } finally {
    avatarSaving.value = false
  }
}

const activeAgent = computed(() => agents.value.find((agent) => agent.id === activeAgentId.value) ?? null)
const agentSelectOptions = computed(() =>
  agents.value.map((agent) => ({
    value: agent.id,
    label: agent.display_name,
  })),
)

const ROLE_GROUPS = ['space_admin', 'chat_access', 'work_scm', 'agent_device'] as const

function diffClass(op: string): string {
  return `perm-diff perm-diff-${op}`
}

async function compile(): Promise<void> {
  if (activeAgentId.value === '') return
  await compileNl(activeAgentId.value, instruction.value)
}

async function confirm(): Promise<void> {
  if (activeAgentId.value === '') return
  await confirmGrants(activeAgentId.value)
}

async function reload(): Promise<void> {
  await loadAgents()
  await loadRoles()
  if (agents.value.length > 0 && activeAgentId.value === '') {
    activeAgentId.value = agents.value[0].id
  }
}

onMounted(reload)

// A drawer opened while signed out has no agents to list; pick them up once a
// bearer lands instead of waiting for the next mount.
watch(channelBearer, (hasBearer) => {
  if (hasBearer) void reload()
})
</script>

<template>
  <section class="perm-panel" data-testid="agent-perm-panel">
    <h2 class="region-heading">
      <Shield class="ui-icon-sm" />
      {{ t('perm.title') }}
    </h2>

    <p v-if="permError" class="perm-error" data-testid="perm-error">{{ permError }}</p>

    <div v-if="agents.length === 0" class="perm-empty" data-testid="agents-empty">
      <Bot class="ui-icon" />
      {{ t('perm.noAgents') }}
    </div>
    <template v-else>
      <UiSelectField
        v-model="activeAgentId"
        :options="agentSelectOptions"
        data-testid="agent-select"
        :aria-label="t('perm.agent')"
      />

      <div v-if="activeAgent" class="agent-card" data-testid="agent-card">
        <DenvAvatar
          :id="activeAgent.id"
          :name="activeAgent.display_name"
          :avatar="activeAgent.avatar_pet_key && activeAgent.avatar_pet_key !== 'default' ? activeAgent.avatar_pet_key : null"
          kind="agent"
          rounded="rounded"
          :size="32"
        />
        <div class="agent-card-body">
          <strong class="agent-name">{{ activeAgent.display_name }}</strong>
          <span class="agent-meta">
            @{{ activeAgent.handle }}{{ isZh ? '，' : ', ' }}{{ formatAgentStateLabel(activeAgent.state, isZh) }}
          </span>
          <span class="agent-meta">
            {{ activeAgent.default_reply_mode }}{{ isZh ? '，' : ', ' }}{{ activeAgent.approval_target }}
          </span>
          <span class="agent-meta">
            {{ activeAgent.core_agent_slug }}{{ isZh ? '，' : ', ' }}{{ activeAgent.worker_device_id }}
          </span>
        </div>
      </div>

      <AvatarUrlEditor
        v-if="activeAgent"
        :id="activeAgent.id"
        :name="activeAgent.display_name"
        :avatar-url="activeAgent.avatar_pet_key && activeAgent.avatar_pet_key !== 'default' ? activeAgent.avatar_pet_key : ''"
        kind="agent"
        rounded="rounded"
        :size="36"
        :busy="avatarSaving"
        :error="avatarError"
        @save-url="saveAgentAvatarUrl"
      />
    </template>

    <div class="nl-perm">
      <input
        v-model="instruction"
        class="shell-control"
        data-testid="nl-perm-input"
        :placeholder="t('perm.nlPlaceholder')"
        @keydown.enter.prevent="compile"
      />
      <button type="button" class="shell-button ui-pressable" data-testid="nl-perm-compile-btn" @click="compile">
        <Sparkles class="ui-icon" />
        {{ t('perm.compile') }}
      </button>
    </div>

    <ul v-if="diffEntries.length > 0" class="perm-diff-list" data-testid="perm-diff-list">
      <li
        v-for="(entry, index) in diffEntries"
        :key="`${entry.subject_id}-${entry.resource_id}-${index}`"
        :class="diffClass(entry.op)"
        data-testid="perm-diff-entry"
        :data-op="entry.op"
      >
        {{ entry.summary }}
      </li>
    </ul>
    <ul v-if="diffWarnings.length > 0" class="perm-warning-list">
      <li v-for="(warning, index) in diffWarnings" :key="index" class="perm-warning">{{ warning }}</li>
    </ul>

    <div v-if="diffEntries.length > 0" class="perm-actions">
      <button
        type="button"
        class="shell-button ui-pressable"
        data-testid="perm-confirm-btn"
        :disabled="proposedGrants.length === 0"
        @click="confirm"
      >
        <Check class="ui-icon" />
        {{ t('perm.confirm') }}
      </button>
      <button
        type="button"
        class="shell-button ui-pressable"
        data-testid="perm-discard-btn"
        @click="discardDiff"
      >
        <X class="ui-icon" />
        {{ t('perm.discard') }}
      </button>
    </div>

    <div v-if="appliedGrants.length > 0" class="grants-applied" data-testid="perm-grants-applied">
      <h3 class="perm-sub">{{ t('perm.applied') }} ({{ appliedGrants.length }})</h3>
      <ul class="perm-grant-list">
        <li v-for="(grant, index) in appliedGrants" :key="grant.id ?? index" class="perm-grant">
          {{ grant.subject_kind }}:{{ grant.subject_id }} → {{ grant.resource_kind }}:{{ grant.resource_id }}
          [{{ grant.actions.join(', ') }}]
        </li>
      </ul>
    </div>

    <div class="role-tree" data-testid="perm-role-tree">
      <h3 class="perm-sub">{{ t('perm.roleTree') }}</h3>
      <p v-if="roles.length === 0" class="perm-empty">{{ t('perm.noRoles') }}</p>
      <ul v-else class="perm-role-list">
        <li v-for="role in roles" :key="role.id" class="perm-role" :data-testid="`role-${role.id}`">
          <div class="role-head">
            <span class="role-swatch" :style="{ background: role.color_hex }" />
            <strong class="role-name">{{ role.name }}</strong>
          </div>
          <dl class="role-perms">
            <template v-for="group in ROLE_GROUPS" :key="group">
              <dt>{{ formatPermGroupLabel(group, isZh) }}</dt>
              <dd>{{ role.permissions[group].join(', ') || '—' }}</dd>
            </template>
          </dl>
        </li>
      </ul>
    </div>
  </section>
</template>

<style scoped>
.perm-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-height: 0;
}

.region-heading {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  white-space: nowrap;
}

.perm-empty {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--text-muted);
}

.region-heading svg,
.perm-empty svg {
  flex-shrink: 0;
}

.perm-error {
  margin: 0;
  font-size: 12px;
  color: var(--text-error);
}

.agent-card {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 8px 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card);
  background: var(--surface-raised);
}

.agent-card-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.agent-name {
  font-size: 12px;
  color: var(--text-primary);
}

.agent-meta {
  font-size: 11px;
  color: var(--text-muted);
  overflow-wrap: anywhere;
}

.nl-perm {
  display: flex;
  gap: 8px;
}

.nl-perm input {
  flex: 1 1 auto;
  min-width: 0;
}

.perm-diff-list,
.perm-warning-list,
.perm-role-list,
.perm-grant-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.perm-diff {
  padding: 6px 8px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-control);
  font-size: 12px;
  color: var(--text-primary);
  background: var(--surface-raised);
}

.perm-diff-add {
  color: var(--text-approve, var(--accent-success));
}

.perm-diff-remove {
  color: var(--text-error);
}

.perm-warning {
  font-size: 11px;
  color: var(--text-muted);
}

.perm-actions {
  display: flex;
  gap: 8px;
}

.perm-sub {
  margin: 0;
  font-size: 11px;
  font-weight: 600;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--text-muted);
}

.perm-grant {
  font-size: 11px;
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}

.role-tree {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.perm-role {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 8px 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card);
  background: var(--surface-raised);
}

.role-head {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.role-swatch {
  flex-shrink: 0;
  width: 9px;
  height: 9px;
  border-radius: 999px;
}

.role-name {
  font-size: 12px;
  color: var(--text-primary);
}

.role-perms {
  display: grid;
  grid-template-columns: auto 1fr;
  gap: 2px 8px;
  margin: 0;
  font-size: 11px;
  color: var(--text-muted);
}

.role-perms dd {
  margin: 0;
  overflow-wrap: anywhere;
}
</style>
