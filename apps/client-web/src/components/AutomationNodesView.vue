<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Archive,
  Cpu,
  Globe,
  Plus,
  RefreshCw,
  Server,
  Terminal,
  Zap,
} from '@lucide/vue'
import {
  AutopilotTriggerKindValues,
  type AutopilotTriggerKind,
  type NodeCatalogNodeDto,
} from '@denv/ui-core/generated/contracts.gen'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import { loadOfficeBridgeState, officeNodes } from '../lib/officeBridge'
import {
  allAutopilotRules,
  createProjectAutopilotRule,
  loadProjectAutopilotRules,
  loadProjects,
  projects,
  toggleProjectAutopilotRule,
  triggerKindLabel,
} from '../lib/projects'
import {
  allWorkThreads,
  archiveConversationWorkThread,
  catalogExternalAgents,
  catalogNodes,
  catalogWorkspaces,
  formatExecutorBadge,
  loadSpaceCatalog,
} from '../lib/workThreads'
import { useWorkspaceStore } from '../stores/workspace'
import NetworkSetupWizard from './NetworkSetupWizard.vue'

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

type AutoTab = 'runtime' | 'autopilot' | 'network'
const activeTab = ref<AutoTab>('runtime')

const newRuleName = ref('')
const newRuleProjectId = ref('')
const newRuleTrigger = ref<AutopilotTriggerKind>('scm_ci_failed')
const newRuleMode = ref('correction')
const newRuleConfig = ref('{"branch":"main"}')

const triggerOptions = computed(() =>
  AutopilotTriggerKindValues.map((k) => ({
    value: k,
    label: triggerKindLabel(k, isZh.value),
  })),
)

const projectOptions = computed(() => {
  if (projects.value.length > 0) {
    return projects.value.map((p) => ({ value: p.id, label: p.name }))
  }
  return [{ value: 'prj_default', label: copy('默认项目', 'Default project') }]
})

const modeOptions = [
  { value: 'team', label: 'Team' },
  { value: 'correction', label: 'Correction' },
  { value: 'review', label: 'Review' },
  { value: 'plan', label: 'Plan' },
  { value: 'solo', label: 'Solo' },
]

const mergedNodes = computed<NodeCatalogNodeDto[]>(() => {
  if (catalogNodes.value.length > 0) return catalogNodes.value
  return officeNodes.value.map((n) => ({
    node_id: n.node_id,
    node_name: n.node_name,
    space_id: n.space_id,
    ring: 'office',
    online: n.online,
    paused: n.paused,
    provider_proxy_enabled: false,
    version: n.version,
    last_seen_at: n.last_seen_at ?? Date.now(),
  }))
})

const activeThreads = computed(() => allWorkThreads.value.filter((t) => !t.archived))

async function refreshAll(): Promise<void> {
  const spaceId = workspace.activeBackendSpaceId
  await Promise.all([
    loadOfficeBridgeState(spaceId),
    spaceId ? loadSpaceCatalog(spaceId) : Promise.resolve(),
    loadProjects(spaceId),
  ])
  for (const prj of projects.value) {
    void loadProjectAutopilotRules(prj.id)
  }
}

async function submitCreateRule(): Promise<void> {
  const name = newRuleName.value.trim()
  if (!name) return
  const projectId = newRuleProjectId.value || projectOptions.value[0]?.value || 'prj_default'
  let parsedConfig: Record<string, unknown> = {}
  try {
    parsedConfig = JSON.parse(newRuleConfig.value) as Record<string, unknown>
  } catch {
    parsedConfig = { raw: newRuleConfig.value }
  }
  await createProjectAutopilotRule(projectId, {
    name,
    trigger_kind: newRuleTrigger.value,
    trigger_config_json: parsedConfig,
    target_mode_slug: newRuleMode.value,
    enabled: true,
  })
  newRuleName.value = ''
}

onMounted(() => {
  void refreshAll()
})
</script>

<template>
  <section class="automation-view" data-testid="automation-nodes-view">
    <header class="av-header">
      <nav class="av-tabs" role="tablist">
        <button
          type="button"
          class="av-tab"
          :class="{ 'is-active': activeTab === 'runtime' }"
          data-testid="automation-tab-runtime"
          @click="activeTab = 'runtime'"
        >
          <Cpu :size="14" aria-hidden="true" />
          <span>{{ copy('节点与运行态', 'Runtime & Nodes') }}</span>
        </button>
        <button
          type="button"
          class="av-tab"
          :class="{ 'is-active': activeTab === 'autopilot' }"
          data-testid="automation-tab-autopilot"
          @click="activeTab = 'autopilot'"
        >
          <Zap :size="14" aria-hidden="true" />
          <span>{{ copy('Autopilot 自动化', 'Autopilot Rules') }}</span>
        </button>
        <button
          type="button"
          class="av-tab"
          :class="{ 'is-active': activeTab === 'network' }"
          data-testid="automation-tab-network"
          @click="activeTab = 'network'"
        >
          <Globe :size="14" aria-hidden="true" />
          <span>{{ copy('网络连通向导', 'Network Setup Wizard') }}</span>
        </button>
      </nav>

      <UiButton variant="outline" size="xs" data-testid="automation-refresh-btn" @click="refreshAll">
        <RefreshCw :size="12" aria-hidden="true" />
        <span>{{ copy('刷新状态', 'Refresh') }}</span>
      </UiButton>
    </header>

    <!-- Tab 1: Runtime & Nodes -->
    <div v-if="activeTab === 'runtime'" class="av-body" data-testid="runtime-nodes-panel">
      <section class="av-card">
        <h3 class="av-card-title">
          <Server :size="14" aria-hidden="true" />
          <span>{{ copy('在线设备与能力环 (Office / Brain / Hand)', 'Connected Nodes & Capability Rings') }}</span>
        </h3>
        <div v-if="mergedNodes.length > 0" class="av-grid">
          <article
            v-for="node in mergedNodes"
            :key="node.node_id"
            class="av-node-card"
            :data-testid="`runtime-node-${node.node_id}`"
          >
            <div class="av-node-head">
              <span class="av-dot" :class="{ 'is-online': node.online && !node.paused }" />
              <strong>{{ node.node_name }}</strong>
              <span class="av-pill">{{ node.ring }}</span>
              <span v-if="node.provider_proxy_enabled" class="av-pill">ProviderProxy</span>
            </div>
            <div v-if="node.probe" class="av-node-probe">
              <span>{{ node.probe.os }} / {{ node.probe.arch }}</span>
              <span v-if="node.probe.cpu_cores">{{ node.probe.cpu_cores }} CPU</span>
              <span v-if="node.probe.toolchains?.length">{{ node.probe.toolchains.join(', ') }}</span>
            </div>
          </article>
        </div>
        <p v-else class="av-empty">
          {{ copy('暂无已连接的 Office 或 TinadecTerminal 节点。', 'No Office or TinadecTerminal nodes connected yet.') }}
        </p>
      </section>

      <section class="av-card">
        <h3 class="av-card-title">
          <Terminal :size="14" aria-hidden="true" />
          <span>{{ copy('已探测本机外部 Agent CLI', 'Detected External Agent CLIs') }}</span>
        </h3>
        <div v-if="catalogExternalAgents.length > 0" class="av-pill-list">
          <span
            v-for="agent in catalogExternalAgents"
            :key="`${agent.node_id}:${agent.agent_id}`"
            class="av-pill"
            :data-testid="`external-cli-${agent.agent_id}`"
          >
            <Terminal :size="11" aria-hidden="true" />
            <span>{{ agent.display_name }} ({{ agent.adapter_kind }})</span>
          </span>
        </div>
        <p v-else class="av-empty">
          {{ copy('连接运行 Claude Code / Codex / OpenCode / ACP 的节点后会自动上报。', 'External CLIs (Claude Code, Codex, OpenCode, ACP) appear automatically once a node syncs its manifest.') }}
        </p>
      </section>

      <section class="av-card">
        <h3 class="av-card-title">
          <Cpu :size="14" aria-hidden="true" />
          <span>{{ copy('活跃 Worktree 与工作子会话', 'Active Worktrees & Work Threads') }}</span>
        </h3>
        <div v-if="activeThreads.length > 0" class="av-list">
          <div v-for="wt in activeThreads" :key="wt.thread_id" class="av-list-row">
            <span class="av-pill">{{ formatExecutorBadge(wt) }}</span>
            <strong>{{ wt.title }}</strong>
            <span class="av-muted">{{ wt.status }}</span>
            <div class="av-row-actions">
              <UiButton
                variant="outline"
                size="xs"
                @click="workspace.openWorkThreadInChat(wt.parent_conversation_id, wt.thread_id)"
              >
                {{ copy('查看', 'Open') }}
              </UiButton>
              <UiButton
                variant="ghost"
                size="xs"
                @click="archiveConversationWorkThread(wt.parent_conversation_id, wt.thread_id)"
              >
                <Archive :size="12" aria-hidden="true" />
              </UiButton>
            </div>
          </div>
        </div>
        <p v-else class="av-empty">
          {{ copy('当前没有运行中的工作子会话。', 'No active work threads running.') }}
        </p>

        <div v-if="catalogWorkspaces.length > 0" class="av-pill-list">
          <span v-for="ws in catalogWorkspaces" :key="`${ws.node_id}:${ws.project_id}`" class="av-pill">
            {{ ws.name }}
          </span>
        </div>
      </section>
    </div>

    <!-- Tab 2: Autopilot Rules -->
    <div v-else-if="activeTab === 'autopilot'" class="av-body" data-testid="autopilot-rules-panel">
      <form class="av-card av-rule-form" @submit.prevent="submitCreateRule">
        <h3 class="av-card-title">
          <Plus :size="14" aria-hidden="true" />
          <span>{{ copy('新建 Autopilot 触发规则', 'New Autopilot Rule') }}</span>
        </h3>
        <div class="av-form-grid">
          <UiInput
            v-model="newRuleName"
            data-testid="autopilot-name-input"
            :placeholder="copy('规则名称，如：CI 失败自动修复', 'Rule name, e.g. Auto-fix failed CI')"
          />
          <UiSelectField
            :value="newRuleProjectId || projectOptions[0]?.value || 'prj_default'"
            :options="projectOptions"
            data-testid="autopilot-project-select"
            @change="newRuleProjectId = $event"
          />
          <UiSelectField
            :value="newRuleTrigger"
            :options="triggerOptions"
            data-testid="autopilot-trigger-select"
            @change="newRuleTrigger = $event as AutopilotTriggerKind"
          />
          <UiSelectField
            :value="newRuleMode"
            :options="modeOptions"
            data-testid="autopilot-mode-select"
            @change="newRuleMode = $event"
          />
          <UiInput
            v-model="newRuleConfig"
            data-testid="autopilot-config-input"
            placeholder='{"cron":"0 9 * * *"}'
          />
          <UiButton
            type="submit"
            variant="default"
            size="sm"
            :disabled="!newRuleName.trim()"
            data-testid="autopilot-create-btn"
          >
            {{ copy('添加规则', 'Create rule') }}
          </UiButton>
        </div>
      </form>

      <section class="av-card">
        <h3 class="av-card-title">
          <Zap :size="14" aria-hidden="true" />
          <span>{{ copy('已配置规则', 'Configured Rules') }}</span>
        </h3>
        <div v-if="allAutopilotRules.length > 0" class="av-list">
          <div
            v-for="rule in allAutopilotRules"
            :key="rule.id"
            class="av-list-row"
            :data-testid="`autopilot-rule-${rule.id}`"
          >
            <strong>{{ rule.name }}</strong>
            <span class="av-pill">{{ triggerKindLabel(rule.trigger_kind, isZh) }}</span>
            <span class="av-pill">{{ rule.target_mode_slug }}</span>
            <div class="av-row-actions">
              <UiSwitch
                :model-value="rule.enabled"
                :data-testid="`autopilot-toggle-${rule.id}`"
                @update:model-value="(val) => toggleProjectAutopilotRule(rule.project_id, rule.id, Boolean(val))"
              />
            </div>
          </div>
        </div>
        <p v-else class="av-empty">
          {{ copy('暂无 Autopilot 规则，可配置 Cron 巡检或 GitHub/CNB 事件自动派单。', 'No autopilot rules configured yet.') }}
        </p>
      </section>
    </div>

    <!-- Tab 3: Goal-Oriented Network Setup Wizard -->
    <div v-else class="av-body">
      <NetworkSetupWizard :locale="locale" />
    </div>
  </section>
</template>

<style scoped>
.automation-view {
  display: flex;
  flex-direction: column;
  gap: 12px;
  height: 100%;
  min-height: 0;
  padding: 12px;
  overflow-y: auto;
}

.av-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.av-tabs {
  display: inline-flex;
  gap: 4px;
  padding: 3px;
  border-radius: 10px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
}

.av-tab {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  cursor: pointer;
}

.av-tab.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.08);
}

.av-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.av-card {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.av-card-title {
  margin: 0;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 600;
}

.av-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: 8px;
}

.av-node-card {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 10px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.av-node-head {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  font-size: 12.5px;
}

.av-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--text-muted);
}

.av-dot.is-online {
  background: var(--accent-success);
}

.av-node-probe {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 11px;
  color: var(--text-muted);
}

.av-pill-list {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.av-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 11px;
  color: var(--text-secondary);
}

.av-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.av-list-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 12px;
  flex-wrap: wrap;
}

.av-muted {
  font-size: 11.5px;
  color: var(--text-muted);
}

.av-row-actions {
  margin-left: auto;
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.av-form-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
  gap: 8px;
  align-items: center;
}

.av-empty {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}
</style>
