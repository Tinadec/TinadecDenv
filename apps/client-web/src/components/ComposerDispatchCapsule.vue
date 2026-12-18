<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Bot, Cpu, Sparkles, Terminal, X } from '@lucide/vue'
import type { SessionExecutorKind } from '@denv/ui-core/generated/contracts.gen'
import { UiSelectField } from '@denv/tinadec-ui/ui'
import { officeNodes, syncedCompanions } from '../lib/officeBridge'
import { projects } from '../lib/projects'
import {
  catalogExternalAgents,
  catalogModes,
  catalogNodes,
  catalogWorkspaces,
} from '../lib/workThreads'

export interface DirectDispatchSelection {
  enabled: boolean
  nodeId: string
  projectId: string
  executorKind: SessionExecutorKind
  modeVersionId: string
  modeSlug: string
  externalAgentId: string
}

const props = withDefaults(
  defineProps<{
    modelValue: DirectDispatchSelection
    locale?: string
    disabled?: boolean
  }>(),
  {
    locale: 'zh-CN',
    disabled: false,
  },
)

const emit = defineEmits<{
  'update:modelValue': [value: DirectDispatchSelection]
  'pick-companion': [companionName: string]
}>()

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const pickerOpen = ref(false)
const tab = ref<'companion' | 'direct'>('direct')

const DEFAULT_MODES = [
  { slug: 'team', label: 'Team' },
  { slug: 'solo', label: 'Solo' },
  { slug: 'plan', label: 'Plan' },
  { slug: 'spec', label: 'Spec' },
  { slug: 'review', label: 'Review' },
  { slug: 'correction', label: 'Correction' },
  { slug: 'artex', label: 'ArtEx' },
]

const nodeOptions = computed(() => {
  const fromCatalog = catalogNodes.value.map((n) => ({
    value: n.node_id,
    label: `${n.node_name} (${n.ring})`,
  }))
  if (fromCatalog.length > 0) return fromCatalog
  const fromOffice = officeNodes.value.map((n) => ({
    value: n.node_id,
    label: n.node_name || n.node_id,
  }))
  if (fromOffice.length > 0) return fromOffice
  return [{ value: 'node_local', label: copy('本机默认节点', 'Local default node') }]
})

const projectOptions = computed(() => {
  const items: Array<{ value: string; label: string }> = []
  const seen = new Set<string>()
  for (const ws of catalogWorkspaces.value) {
    if (seen.has(ws.project_id)) continue
    seen.add(ws.project_id)
    items.push({ value: ws.project_id, label: ws.name })
  }
  for (const prj of projects.value) {
    if (seen.has(prj.id)) continue
    seen.add(prj.id)
    items.push({ value: prj.id, label: prj.name })
  }
  if (items.length === 0) {
    items.push({ value: 'prj_default', label: copy('默认项目工作区', 'Default project workspace') })
  }
  return items
})

const modeOptions = computed(() => {
  if (catalogModes.value.length > 0) {
    return catalogModes.value.map((m) => ({
      value: m.slug,
      label: m.display_name || m.slug,
    }))
  }
  return DEFAULT_MODES.map((m) => ({ value: m.slug, label: m.label }))
})

const externalCliOptions = computed(() => {
  if (catalogExternalAgents.value.length > 0) {
    return catalogExternalAgents.value.map((a) => ({
      value: a.agent_id,
      label: `${a.display_name}${a.version ? ` ${a.version}` : ''}`,
    }))
  }
  return [
    { value: 'claude_code', label: 'Claude Code CLI' },
    { value: 'codex', label: 'Codex CLI' },
    { value: 'opencode', label: 'OpenCode CLI' },
  ]
})

watch(
  [nodeOptions, projectOptions],
  () => {
    const cur = props.modelValue
    let changed = false
    const next = { ...cur }
    if (!next.nodeId && nodeOptions.value[0]) {
      next.nodeId = nodeOptions.value[0].value
      changed = true
    }
    if (!next.projectId && projectOptions.value[0]) {
      next.projectId = projectOptions.value[0].value
      changed = true
    }
    if (changed) emit('update:modelValue', next)
  },
  { immediate: true },
)

function update(patch: Partial<DirectDispatchSelection>): void {
  emit('update:modelValue', {
    ...props.modelValue,
    ...patch,
  })
}

function toggleDirectMode(): void {
  if (!pickerOpen.value) {
    pickerOpen.value = true
    if (!props.modelValue.enabled) {
      update({ enabled: true })
    }
  } else {
    pickerOpen.value = false
  }
}

function clearDirectMode(): void {
  update({ enabled: false })
  pickerOpen.value = false
}

function pickCompanion(name: string): void {
  update({ enabled: false })
  pickerOpen.value = false
  emit('pick-companion', name)
}

const capsuleLabel = computed(() => {
  if (!props.modelValue.enabled) {
    return copy('模式 / 伙伴派发', 'Dispatch mode / @companion')
  }
  if (props.modelValue.executorKind === 'external_cli') {
    const cli = externalCliOptions.value.find((c) => c.value === props.modelValue.externalAgentId)
    return `${cli?.label ?? props.modelValue.externalAgentId}`
  }
  const mode = modeOptions.value.find((m) => m.value === props.modelValue.modeSlug)
  return `${mode?.label ?? props.modelValue.modeSlug}`
})
</script>

<template>
  <div class="dispatch-capsule-wrap" data-testid="composer-dispatch-capsule">
    <button
      type="button"
      class="dispatch-capsule-trigger"
      :class="{ 'is-active': modelValue.enabled }"
      :disabled="disabled"
      data-testid="composer-dispatch-toggle"
      @click="toggleDirectMode"
    >
      <Terminal v-if="modelValue.enabled && modelValue.executorKind === 'external_cli'" :size="13" aria-hidden="true" />
      <Cpu v-else-if="modelValue.enabled" :size="13" aria-hidden="true" />
      <Sparkles v-else :size="13" aria-hidden="true" />
      <span>{{ capsuleLabel }}</span>
    </button>

    <button
      v-if="modelValue.enabled"
      type="button"
      class="dispatch-capsule-clear"
      data-testid="composer-dispatch-clear"
      :title="copy('退出直派模式', 'Exit direct dispatch')"
      @click="clearDirectMode"
    >
      <X :size="11" aria-hidden="true" />
    </button>

    <div
      v-if="pickerOpen"
      class="dispatch-popover"
      data-testid="composer-dispatch-popover"
    >
      <div class="dispatch-tabs" role="tablist">
        <button
          type="button"
          class="dispatch-tab"
          :class="{ 'is-active': tab === 'direct' }"
          data-testid="dispatch-tab-direct"
          @click="tab = 'direct'; update({ enabled: true })"
        >
          <Cpu :size="12" aria-hidden="true" />
          <span>{{ copy('节点直派 (工作子会话)', 'Direct Work Thread') }}</span>
        </button>
        <button
          type="button"
          class="dispatch-tab"
          :class="{ 'is-active': tab === 'companion' }"
          data-testid="dispatch-tab-companion"
          @click="tab = 'companion'"
        >
          <Bot :size="12" aria-hidden="true" />
          <span>{{ copy('@伙伴快聊', '@Companion Fast Path') }}</span>
        </button>
      </div>

      <div v-if="tab === 'direct'" class="dispatch-form">
        <div class="dispatch-row">
          <span class="dispatch-label">{{ copy('目标节点', 'Node') }}</span>
          <UiSelectField
            :value="modelValue.nodeId"
            :options="nodeOptions"
            data-testid="dispatch-node-select"
            @change="update({ nodeId: $event, enabled: true })"
          />
        </div>

        <div class="dispatch-row">
          <span class="dispatch-label">{{ copy('项目工作区', 'Project') }}</span>
          <UiSelectField
            :value="modelValue.projectId"
            :options="projectOptions"
            data-testid="dispatch-project-select"
            @change="update({ projectId: $event, enabled: true })"
          />
        </div>

        <div class="dispatch-executor-switch">
          <button
            type="button"
            class="dispatch-exec-btn"
            :class="{ 'is-active': modelValue.executorKind === 'tinadec_mode' }"
            data-testid="dispatch-exec-mode"
            @click="update({ executorKind: 'tinadec_mode', enabled: true })"
          >
            {{ copy('内置模式', 'Tinadec Mode') }}
          </button>
          <button
            type="button"
            class="dispatch-exec-btn"
            :class="{ 'is-active': modelValue.executorKind === 'external_cli' }"
            data-testid="dispatch-exec-cli"
            @click="update({ executorKind: 'external_cli', externalAgentId: modelValue.externalAgentId || externalCliOptions[0]?.value || 'claude_code', enabled: true })"
          >
            {{ copy('本机外部 CLI', 'External CLI') }}
          </button>
        </div>

        <div v-if="modelValue.executorKind === 'tinadec_mode'" class="dispatch-row">
          <span class="dispatch-label">{{ copy('工作模式', 'Mode') }}</span>
          <UiSelectField
            :value="modelValue.modeSlug"
            :options="modeOptions"
            data-testid="dispatch-mode-select"
            @change="update({ modeSlug: $event, enabled: true })"
          />
        </div>

        <div v-else class="dispatch-row">
          <span class="dispatch-label">{{ copy('外部 CLI', 'CLI Adapter') }}</span>
          <UiSelectField
            :value="modelValue.externalAgentId || externalCliOptions[0]?.value || 'claude_code'"
            :options="externalCliOptions"
            data-testid="dispatch-cli-select"
            @change="update({ externalAgentId: $event, enabled: true })"
          />
        </div>
      </div>

      <div v-else class="dispatch-companions">
        <button
          v-for="comp in syncedCompanions"
          :key="comp.companion_id"
          type="button"
          class="dispatch-companion-btn"
          :data-testid="`dispatch-companion-${comp.companion_id}`"
          @click="pickCompanion(comp.name)"
        >
          <Bot :size="13" aria-hidden="true" />
          <span>@{{ comp.name }}</span>
        </button>
        <p v-if="syncedCompanions.length === 0" class="dispatch-empty">
          {{ copy('暂无在线 AI 伙伴，请先在自动化与节点中绑定 Office。', 'No synced companions yet. Bind an Office node in Automation & Nodes.') }}
        </p>
      </div>
    </div>
  </div>
</template>

<style scoped>
.dispatch-capsule-wrap {
  position: relative;
  display: inline-flex;
  align-items: center;
  gap: 3px;
}

.dispatch-capsule-trigger {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 9px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
}

.dispatch-capsule-trigger.is-active {
  background: var(--bg-primary-button);
  color: var(--text-on-primary, #ffffff);
  border-color: transparent;
}

.dispatch-capsule-clear {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-muted);
  cursor: pointer;
}

.dispatch-popover {
  position: absolute;
  left: 0;
  bottom: calc(100% + 8px);
  z-index: 45;
  width: 310px;
  padding: 10px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.16);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.dispatch-tabs,
.dispatch-executor-switch {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 4px;
  padding: 2px;
  border-radius: 8px;
  background: var(--surface-section);
}

.dispatch-tab,
.dispatch-exec-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 26px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  font-size: 11px;
  font-weight: 500;
  cursor: pointer;
}

.dispatch-tab.is-active,
.dispatch-exec-btn.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.08);
}

.dispatch-form {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.dispatch-row {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.dispatch-label {
  font-size: 11px;
  color: var(--text-muted);
}

.dispatch-companions {
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: 180px;
  overflow-y: auto;
}

.dispatch-companion-btn {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border-radius: 7px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  font-size: 12px;
  cursor: pointer;
}

.dispatch-companion-btn:hover {
  background: var(--surface-hover);
}

.dispatch-empty {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-muted);
  line-height: 1.45;
}
</style>
