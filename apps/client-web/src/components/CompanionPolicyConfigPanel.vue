<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  Bot,
  Check,
  ChevronDown,
  ChevronUp,
  Cpu,
  Shield,
  SlidersHorizontal,
  Sparkles,
  Wand2,
} from '@lucide/vue'
import {
  AgentInvokeScopeValues,
  CompanionOwnershipKindValues,
  CompanionPresetKindValues,
  CompanionTopologyModeValues,
  MemorySharePolicyValues,
  type AgentInvokeScope,
  type CompanionOwnershipKind,
  type CompanionPresetKind,
  type CompanionTopologyMode,
  type MemorySharePolicy,
} from '@denv/ui-core/generated/contracts.gen'
import { UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import {
  applyAgentConfig,
  assistantConfigByProjectId,
  companionPolicies,
  companionPresetLabel,
  compileAgentConfig,
  invokeScopeLabel,
  lastCompiledConfigPlan,
  loadCompanionPolicies,
  loadProjectAssistantConfig,
  patchProjectAssistantConfig,
  upsertCompanionPolicy,
} from '../lib/projects'

const props = withDefaults(
  defineProps<{
    projectId: string
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const activeCompanionId = ref('cmp_default')
const displayName = ref('Project Companion')
const instructionText = ref('')
const showAdvanced = ref(false)
const statusMessage = ref('')

// Tier 3 Advanced full controls
const ownershipKind = ref<CompanionOwnershipKind>('personal_mounted')
const topologyMode = ref<CompanionTopologyMode>('unified_soul')
const memoryPolicy = ref<MemorySharePolicy>('project_shared_read')
const sharedTagsRaw = ref('')
const invokeScope = ref<AgentInvokeScope>('authorized_teammates')
const allowedModesRaw = ref('solo,plan,team,spec,review,correction,artex')
const allowedCLIsRaw = ref('claude_code,codex')
const preferredNodesRaw = ref('')
const fallbackOnlinePool = ref(true)

const assistantAlertCI = ref(true)
const assistantBlockedMins = ref('120')
const assistantPendingAcc = ref('3')

const scopedPolicies = computed(() =>
  companionPolicies.value.filter((p) => !p.project_id || p.project_id === props.projectId),
)

const ownershipOptions = computed(() =>
  CompanionOwnershipKindValues.map((v) => ({
    value: v,
    label: v === 'project_shared' ? copy('团队/项目原生共享伙伴', 'Project Shared Companion') : copy('个人节点带入伙伴', 'Personal Mounted Companion'),
  })),
)

const topologyOptions = computed(() =>
  CompanionTopologyModeValues.map((v) => ({
    value: v,
    label: v === 'unified_soul' ? copy('统一灵魂（多设备漫游/降级）', 'Unified Soul (Multi-Device Failover)') : copy('单机独立分身（锁定节点）', 'Per-Device Dedicated Clone'),
  })),
)

const memoryOptions = computed(() =>
  MemorySharePolicyValues.map((v) => ({
    value: v,
    label:
      v === 'private_only'
        ? copy('仅个人私密（绝不共享）', 'Private Only')
        : v === 'project_shared_read'
          ? copy('读取项目共享记忆（私密隔离）', 'Project Shared Read')
          : v === 'bidirectional_project_sync'
            ? copy('与项目活体记忆双向同步', 'Bidirectional Project Sync')
            : copy('按标签选择性共享', 'Custom Tags Sharing'),
  })),
)

const invokeScopeOptions = computed(() =>
  AgentInvokeScopeValues.map((v) => ({
    value: v,
    label: invokeScopeLabel(v, isZh.value),
  })),
)

function presetSummary(preset: CompanionPresetKind): string {
  switch (preset) {
    case 'personal_companion':
      return copy('归我个人 | 仅我可调 | 私密记忆 | 多设备统一灵魂', 'Personal | Owner only | Private memory | Unified soul')
    case 'team_collab_companion':
      return copy('归我个人 | 授权同事可调 | 仅共享本项目上下文', 'Personal | Authorized teammates | Project-scoped memory')
    case 'project_shared_assistant':
      return copy('归属项目 | 全员可调 | 读写 Repo Wiki | 挂共享节点池', 'Project owned | Team shared | Full Wiki & Living Memory')
    case 'device_dedicated_clone':
      return copy('绑定单台机器（GPU/测试机）| 独立身份与记忆', 'Pinned to dedicated host | Independent identity & memory')
  }
}

watch(
  () => props.projectId,
  async (pid) => {
    if (!pid) return
    await Promise.all([loadCompanionPolicies(pid), loadProjectAssistantConfig(pid)])
    const cfg = assistantConfigByProjectId.value[pid]
    if (cfg) {
      assistantAlertCI.value = cfg.alert_on_ci_failed
      assistantBlockedMins.value = String(cfg.alert_on_blocked_minutes)
      assistantPendingAcc.value = String(cfg.alert_on_pending_acceptance)
    }
  },
  { immediate: true },
)

async function applyPreset(preset: CompanionPresetKind): Promise<void> {
  const saved = await upsertCompanionPolicy(activeCompanionId.value.trim() || 'cmp_default', {
    display_name: displayName.value.trim() || activeCompanionId.value.trim(),
    project_id: props.projectId,
    preset_kind: preset,
  })
  syncFormFromPolicy(saved)
  statusMessage.value = copy(`已应用预设：${companionPresetLabel(preset, true)}`, `Applied preset: ${companionPresetLabel(preset, false)}`)
}

function syncFormFromPolicy(p: {
  companion_id: string
  display_name: string
  ownership_kind: CompanionOwnershipKind
  topology_mode: CompanionTopologyMode
  memory_policy: MemorySharePolicy
  shared_memory_tags: string[]
  invoke_scope: AgentInvokeScope
  allowed_modes: string[]
  allowed_external_agents: string[]
  preferred_node_ids: string[]
  fallback_to_online_pool: boolean
}): void {
  activeCompanionId.value = p.companion_id
  displayName.value = p.display_name
  ownershipKind.value = p.ownership_kind
  topologyMode.value = p.topology_mode
  memoryPolicy.value = p.memory_policy
  sharedTagsRaw.value = p.shared_memory_tags.join(', ')
  invokeScope.value = p.invoke_scope
  allowedModesRaw.value = p.allowed_modes.join(', ')
  allowedCLIsRaw.value = p.allowed_external_agents.join(', ')
  preferredNodesRaw.value = p.preferred_node_ids.join(', ')
  fallbackOnlinePool.value = p.fallback_to_online_pool
}

async function compileInstruction(): Promise<void> {
  const text = instructionText.value.trim()
  if (!text) return
  await compileAgentConfig({
    instruction_text: text,
    project_id: props.projectId,
    companion_id: activeCompanionId.value.trim() || 'cmp_default',
  })
}

async function confirmCompiledPlan(): Promise<void> {
  const plan = lastCompiledConfigPlan.value
  if (!plan) return
  const res = await applyAgentConfig({
    plan_id: plan.plan_id,
    companion_id: plan.companion_id,
    project_id: plan.project_id,
    compiled_companion_policy: plan.compiled_companion_policy,
    compiled_project_patch: plan.compiled_project_patch,
    compiled_assistant_config: plan.compiled_assistant_config,
  })
  if (res.companion_policy) {
    syncFormFromPolicy(res.companion_policy)
  }
  instructionText.value = ''
  statusMessage.value = copy(`已生效 (${res.applied_targets.join(', ')})`, `Applied (${res.applied_targets.join(', ')})`)
}

async function saveAdvanced(): Promise<void> {
  const splitCSV = (raw: string) =>
    raw
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)

  await upsertCompanionPolicy(activeCompanionId.value.trim() || 'cmp_default', {
    display_name: displayName.value.trim() || activeCompanionId.value.trim(),
    project_id: props.projectId,
    ownership_kind: ownershipKind.value,
    topology_mode: topologyMode.value,
    memory_policy: memoryPolicy.value,
    shared_memory_tags: splitCSV(sharedTagsRaw.value),
    invoke_scope: invokeScope.value,
    allowed_modes: splitCSV(allowedModesRaw.value),
    allowed_external_agents: splitCSV(allowedCLIsRaw.value),
    preferred_node_ids: splitCSV(preferredNodesRaw.value),
    fallback_to_online_pool: fallbackOnlinePool.value,
  })
  await patchProjectAssistantConfig(props.projectId, {
    enabled: true,
    alert_on_ci_failed: assistantAlertCI.value,
    alert_on_blocked_minutes: Math.max(0, Number.parseInt(assistantBlockedMins.value, 10) || 120),
    alert_on_pending_acceptance: Math.max(0, Number.parseInt(assistantPendingAcc.value, 10) || 3),
  })
  statusMessage.value = copy('高级全量配置已保存', 'Advanced policy saved')
}
</script>

<template>
  <section class="cpc-card" data-testid="companion-policy-config-panel">
    <header class="cpc-head">
      <div class="cpc-title">
        <Bot :size="15" aria-hidden="true" />
        <strong>{{ copy('伙伴与项目协同配置（三层渐进）', 'Companion & Project Policy (3-Tier Config)') }}</strong>
      </div>
      <span v-if="statusMessage" class="cpc-status" data-testid="cpc-status-msg">{{ statusMessage }}</span>
    </header>

    <!-- Target Companion Selector -->
    <div class="cpc-id-row">
      <UiInput v-model="activeCompanionId" data-testid="cpc-companion-id-input" :placeholder="copy('伙伴 ID (如 cmp_default)', 'Companion ID')" />
      <UiInput v-model="displayName" data-testid="cpc-companion-name-input" :placeholder="copy('伙伴名称', 'Display Name')" />
    </div>

    <!-- Tier 1: 4 Human-Readable Scene Presets -->
    <div class="cpc-tier" data-testid="cpc-tier1-presets">
      <span class="cpc-tier-label">{{ copy('第一层：一键人话预设卡', 'Tier 1: One-Click Presets') }}</span>
      <div class="cpc-preset-grid">
        <button
          v-for="preset in CompanionPresetKindValues"
          :key="preset"
          type="button"
          class="cpc-preset-card"
          :data-testid="`cpc-preset-${preset}`"
          @click="applyPreset(preset)"
        >
          <strong>{{ companionPresetLabel(preset, isZh) }}</strong>
          <span>{{ presetSummary(preset) }}</span>
        </button>
      </div>
    </div>

    <!-- Tier 2: Natural-Language Agent Self-Configuration + Diff Confirmation -->
    <div class="cpc-tier" data-testid="cpc-tier2-agent-config">
      <span class="cpc-tier-label">
        <Wand2 :size="12" aria-hidden="true" />
        <span>{{ copy('第二层：一句话让 Agent 自己配（生成 Diff 确认）', 'Tier 2: Natural-Language Agent Self-Config') }}</span>
      </span>
      <form class="cpc-nl-form" @submit.prevent="compileInstruction">
        <UiInput
          v-model="instructionText"
          data-testid="cpc-nl-input"
          :placeholder="copy('例：统一灵魂，支持 Team/ArtEx 和 Claude Code，共享项目笔记不碰私密，开严谨模式并提醒 CI 失败…', 'e.g. Unified soul with Team/ArtEx & Codex, share project notes, enable structured governance…')"
        />
        <UiButton type="submit" variant="default" size="xs" data-testid="cpc-nl-compile-btn" :disabled="!instructionText.trim()">
          <Sparkles :size="12" aria-hidden="true" />
          <span>{{ copy('编译 Diff 预览', 'Compile Diff') }}</span>
        </UiButton>
      </form>

      <div v-if="lastCompiledConfigPlan" class="cpc-diff-box" data-testid="cpc-diff-preview">
        <div class="cpc-diff-list">
          <div v-for="(d, idx) in lastCompiledConfigPlan.diffs" :key="idx" class="cpc-diff-row">
            <code>{{ d.target }}.{{ d.field }}</code>
            <span>{{ d.before_value }} -> <strong>{{ d.after_value }}</strong></span>
            <small>{{ d.reason }}</small>
          </div>
        </div>
        <div class="cpc-diff-actions">
          <UiButton variant="ghost" size="xs" @click="lastCompiledConfigPlan = null">
            {{ copy('取消', 'Cancel') }}
          </UiButton>
          <UiButton variant="default" size="xs" data-testid="cpc-nl-apply-btn" @click="confirmCompiledPlan">
            <Check :size="12" aria-hidden="true" />
            <span>{{ copy('确认并立即生效', 'Confirm & Apply') }}</span>
          </UiButton>
        </div>
      </div>
    </div>

    <!-- Tier 3: Full Granular Advanced Options -->
    <div class="cpc-tier" data-testid="cpc-tier3-advanced">
      <button type="button" class="cpc-adv-toggle" data-testid="cpc-advanced-toggle" @click="showAdvanced = !showAdvanced">
        <SlidersHorizontal :size="12" aria-hidden="true" />
        <span>{{ copy('第三层：展开全部精细化开关（归属 / 多设备 / 记忆边界 / 能力 / 助理阈值）', 'Tier 3: Full Advanced Options') }}</span>
        <ChevronUp v-if="showAdvanced" :size="13" aria-hidden="true" />
        <ChevronDown v-else :size="13" aria-hidden="true" />
      </button>

      <form v-if="showAdvanced" class="cpc-adv-form" data-testid="cpc-advanced-form" @submit.prevent="saveAdvanced">
        <div class="cpc-adv-grid">
          <UiSelectField :value="ownershipKind" :options="ownershipOptions" data-testid="cpc-ownership-select" @change="ownershipKind = $event as CompanionOwnershipKind" />
          <UiSelectField :value="topologyMode" :options="topologyOptions" data-testid="cpc-topology-select" @change="topologyMode = $event as CompanionTopologyMode" />
          <UiSelectField :value="memoryPolicy" :options="memoryOptions" data-testid="cpc-memory-select" @change="memoryPolicy = $event as MemorySharePolicy" />
          <UiSelectField :value="invokeScope" :options="invokeScopeOptions" data-testid="cpc-invoke-select" @change="invokeScope = $event as AgentInvokeScope" />
        </div>

        <div class="cpc-adv-grid">
          <UiInput v-model="allowedModesRaw" :placeholder="copy('允许的 DmaEA 模式 (逗号分隔)', 'Allowed DmaEA modes')" />
          <UiInput v-model="allowedCLIsRaw" :placeholder="copy('允许的外部 CLI (如 claude_code, codex)', 'Allowed external CLIs')" />
          <UiInput v-model="preferredNodesRaw" :placeholder="copy('优先执行节点 ID (逗号分隔)', 'Preferred node IDs')" />
          <UiInput v-model="sharedTagsRaw" :placeholder="copy('按标签共享记忆 (可选)', 'Shared memory tags')" />
        </div>

        <div class="cpc-adv-checks">
          <label class="cpc-check">
            <input v-model="fallbackOnlinePool" type="checkbox" />
            <span>{{ copy('首选节点离线时自动降级到在线节点池', 'Fallback to online node pool when offline') }}</span>
          </label>
          <label class="cpc-check">
            <input v-model="assistantAlertCI" type="checkbox" />
            <span>{{ copy('项目助理在 CI 失败时主动群提醒', 'Project Assistant alerts on CI failure') }}</span>
          </label>
        </div>

        <div class="cpc-adv-footer">
          <UiInput v-model="assistantBlockedMins" :placeholder="copy('阻塞提醒分钟', 'Blocked mins')" />
          <UiInput v-model="assistantPendingAcc" :placeholder="copy('待验收积压阈值', 'Pending acceptance threshold')" />
          <UiButton type="submit" variant="default" size="xs" data-testid="cpc-advanced-save-btn">
            <span>{{ copy('保存全量策略', 'Save Policy') }}</span>
          </UiButton>
        </div>
      </form>
    </div>

    <!-- Active Companion Policies List -->
    <div v-if="scopedPolicies.length > 0" class="cpc-policies-list" data-testid="cpc-policies-list">
      <button
        v-for="p in scopedPolicies"
        :key="p.id"
        type="button"
        class="cpc-policy-chip"
        @click="syncFormFromPolicy(p)"
      >
        <Cpu :size="11" aria-hidden="true" />
        <strong>{{ p.display_name }}</strong>
        <span>{{ p.ownership_kind }}</span>
        <span>{{ p.topology_mode }}</span>
        <Shield :size="10" aria-hidden="true" />
        <span>{{ p.memory_policy }}</span>
      </button>
    </div>
  </section>
</template>

<style scoped>
.cpc-card {
  grid-column: 1 / -1;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.cpc-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.cpc-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
}

.cpc-status {
  font-size: 11px;
  color: var(--accent-primary);
}

.cpc-id-row,
.cpc-nl-form {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 6px;
}

.cpc-id-row {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.cpc-tier {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.cpc-tier-label {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  font-weight: 600;
  color: var(--text-muted);
}

.cpc-preset-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 6px;
}

.cpc-preset-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-primary);
  text-align: left;
  font-size: 11.5px;
  cursor: pointer;
}

.cpc-preset-card:hover {
  border-color: var(--accent-primary);
  background: var(--surface-hover);
}

.cpc-preset-card span {
  font-size: 10.5px;
  color: var(--text-secondary);
}

.cpc-diff-box {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--accent-primary);
  background: var(--surface-raised);
}

.cpc-diff-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.cpc-diff-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
}

.cpc-diff-row code {
  font-family: var(--font-mono);
  font-size: 11px;
}

.cpc-diff-row small {
  color: var(--text-muted);
}

.cpc-diff-actions {
  display: flex;
  justify-content: flex-end;
  gap: 6px;
}

.cpc-adv-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  border: 0;
  background: transparent;
  color: var(--text-secondary);
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
  padding: 2px 0;
}

.cpc-adv-form {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.cpc-adv-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px;
}

.cpc-adv-checks {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}

.cpc-check {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.cpc-adv-footer {
  display: grid;
  grid-template-columns: 120px 140px auto;
  gap: 6px;
  align-items: center;
}

.cpc-policies-list {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.cpc-policy-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 3px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 11px;
  cursor: pointer;
}

@media (max-width: 960px) {
  .cpc-preset-grid,
  .cpc-adv-grid,
  .cpc-adv-footer,
  .cpc-id-row {
    grid-template-columns: 1fr;
  }
}
</style>
