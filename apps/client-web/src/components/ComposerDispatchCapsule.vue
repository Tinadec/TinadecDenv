<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Bot, Cpu, Sparkles, Terminal, X } from '@lucide/vue'
import type { SessionExecutorKind } from '@denv/ui-core/generated/contracts.gen'
import { UiSelectField } from '@denv/tinadec-ui/ui'
import { syncedCompanions } from '../lib/officeBridge'
import { useWorkspaceStore } from '../stores/workspace'
import {
  catalogExternalAgents,
  catalogModes,
  catalogNodes,
  catalogWorkspaces,
  loadSpaceCatalog,
  spaceCatalog,
  workThreadsError,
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
  connect: []
}>()

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const pickerOpen = ref(false)
const tab = ref<'companion' | 'direct'>('direct')

const workspace = useWorkspaceStore()
const loading = ref(false)
const popover = ref<HTMLDialogElement>()
const availableCompanions = computed(() => syncedCompanions.value.filter((c) => c.online && !c.paused && c.sync_enabled))
const nodeOptions = computed(() => catalogNodes.value.filter((node) => node.online && !node.paused)
  .map((node) => ({ value: node.node_id, label: node.node_name })))
const projectOptions = computed(() => catalogWorkspaces.value
  .filter((ws) => ws.node_id === props.modelValue.nodeId && ws.sync_enabled)
  .map((ws) => ({ value: ws.project_id, label: ws.name })))
const modeOptions = computed(() => catalogModes.value
  .filter((mode) => mode.node_id === props.modelValue.nodeId)
  .map((mode) => ({ value: mode.mode_version_id, label: mode.display_name || mode.slug, slug: mode.slug })))
const externalCliOptions = computed(() => catalogExternalAgents.value
  .filter((agent) => agent.node_id === props.modelValue.nodeId && agent.available)
  .map((agent) => ({ value: agent.agent_id, label: agent.display_name })))
const selectedMode = computed(() => modeOptions.value.find((mode) => mode.value === props.modelValue.modeVersionId))
const ready = computed(() => spaceCatalog.value.space_id === workspace.activeBackendSpaceId &&
  nodeOptions.value.some((node) => node.value === props.modelValue.nodeId) &&
  projectOptions.value.some((ws) => ws.value === props.modelValue.projectId) &&
  (props.modelValue.executorKind === 'external_cli'
    ? externalCliOptions.value.some((agent) => agent.value === props.modelValue.externalAgentId)
    : Boolean(selectedMode.value)))

function update(patch: Partial<DirectDispatchSelection>): void {
  emit('update:modelValue', { ...props.modelValue, enabled: false, ...patch })
}

watch([nodeOptions, projectOptions, modeOptions, externalCliOptions, () => props.modelValue.nodeId], () => {
  const current = props.modelValue
  if (!pickerOpen.value && !current.enabled) return
  const pick = (options: { value: string }[], id: string) => options.find((opt) => opt.value === id)?.value ?? options[0]?.value ?? ''
  const nodeId = pick(nodeOptions.value, current.nodeId)
  if (nodeId !== current.nodeId) return update({ nodeId })
  const projectId = pick(projectOptions.value, current.projectId)
  const modeVersionId = pick(modeOptions.value, current.modeVersionId)
  const externalAgentId = pick(externalCliOptions.value, current.externalAgentId)
  const modeSlug = modeOptions.value.find((m) => m.value === modeVersionId)?.slug ?? ''
  if (projectId !== current.projectId || modeVersionId !== current.modeVersionId || modeSlug !== current.modeSlug || externalAgentId !== current.externalAgentId) {
    update({ projectId, modeVersionId, modeSlug, externalAgentId })
  }
})

async function toggleDirectMode(): Promise<void> {
  if (pickerOpen.value) return popover.value?.close()
  pickerOpen.value = true
  popover.value?.showModal()
  const spaceId = workspace.activeBackendSpaceId
  if (!spaceId) return
  loading.value = true
  try { await loadSpaceCatalog(spaceId) } finally { loading.value = false }
}

function confirmDispatch(): void {
  if (!ready.value) return
  update({ enabled: true })
  popover.value?.close()
}

function clearDirectMode(): void {
  update({ enabled: false })
  pickerOpen.value = false
}

function pickCompanion(name: string): void {
  update({ enabled: false })
  popover.value?.close()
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
  return selectedMode.value?.label ?? props.modelValue.modeSlug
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

    <dialog ref="popover" class="dispatch-popover" data-testid="composer-dispatch-popover"
      :aria-label="copy('派发任务', 'Dispatch work')" @close="pickerOpen = false" @click.self="popover?.close()">
      <div class="dispatch-tabs" role="tablist">
        <button
          type="button"
          class="dispatch-tab"
          :class="{ 'is-active': tab === 'direct' }"
          data-testid="dispatch-tab-direct"
          @click="tab = 'direct'"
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

      <p v-if="loading" role="status" class="dispatch-empty">{{ copy('正在查询节点…', 'Checking workers…') }}</p>
      <div v-else-if="tab === 'direct' && (!nodeOptions.length || workThreadsError)" class="dispatch-empty">
        <p>{{ workThreadsError || copy('当前没有在线执行节点', 'No workers online') }}</p>
        <button type="button" class="dispatch-exec-btn" @click="popover?.close(); emit('connect')">{{ copy('连接 TinadecOffice', 'Connect TinadecOffice') }}</button>
      </div>
      <div v-else-if="tab === 'direct'" class="dispatch-form">
        <div class="dispatch-row">
          <span class="dispatch-label">{{ copy('目标节点', 'Node') }}</span>
          <UiSelectField
            :value="modelValue.nodeId"
            :options="nodeOptions"
            data-testid="dispatch-node-select"
            @change="update({ nodeId: $event })"
          />
        </div>

        <div class="dispatch-row">
          <span class="dispatch-label">{{ copy('项目工作区', 'Project') }}</span>
          <UiSelectField
            :value="modelValue.projectId"
            :options="projectOptions"
            data-testid="dispatch-project-select"
            @change="update({ projectId: $event })"
          />
        </div>

        <div class="dispatch-executor-switch">
          <button
            type="button"
            class="dispatch-exec-btn"
            :class="{ 'is-active': modelValue.executorKind === 'tinadec_mode' }"
            data-testid="dispatch-exec-mode"
            @click="update({ executorKind: 'tinadec_mode' })"
          >
            {{ copy('内置模式', 'Tinadec Mode') }}
          </button>
          <button
            type="button"
            class="dispatch-exec-btn"
            :class="{ 'is-active': modelValue.executorKind === 'external_cli' }"
            data-testid="dispatch-exec-cli"
            @click="update({ executorKind: 'external_cli' })"
          >
            {{ copy('本机外部 CLI', 'External CLI') }}
          </button>
        </div>

        <div v-if="modelValue.executorKind === 'tinadec_mode'" class="dispatch-row">
          <span class="dispatch-label">{{ copy('工作模式', 'Mode') }}</span>
          <UiSelectField
            :value="modelValue.modeVersionId"
            :options="modeOptions"
            data-testid="dispatch-mode-select"
            @change="update({ modeVersionId: $event, modeSlug: modeOptions.find((m) => m.value === $event)?.slug || '' })"
          />
        </div>

        <div v-else class="dispatch-row">
          <span class="dispatch-label">{{ copy('外部 CLI', 'CLI Adapter') }}</span>
          <UiSelectField
            :value="modelValue.externalAgentId"
            :options="externalCliOptions"
            data-testid="dispatch-cli-select"
            @change="update({ externalAgentId: $event })"
          />
        </div>
        <p v-if="!ready" class="dispatch-empty">{{ copy('请在此节点同步项目并启用相应的工作模式或 CLI。', 'Sync a project and enable a mode or CLI on this worker.') }}</p>
        <button type="button" class="dispatch-exec-btn confirm" :disabled="!ready" @click="confirmDispatch">{{ copy('将下一条消息派发给此节点', 'Dispatch the next message here') }}</button>
      </div>

      <div v-else class="dispatch-companions">
        <button
          v-for="comp in availableCompanions"
          :key="comp.companion_id"
          type="button"
          class="dispatch-companion-btn"
          :data-testid="`dispatch-companion-${comp.companion_id}`"
          @click="pickCompanion(comp.name)"
        >
          <Bot :size="13" aria-hidden="true" />
          <span>@{{ comp.name }}</span>
        </button>
        <p v-if="!availableCompanions.length" class="dispatch-empty">
          {{ copy('暂无在线 AI 伙伴，请先在自动化与节点中绑定 Office。', 'No synced companions yet. Bind an Office node in Automation & Nodes.') }}
        </p>
      </div>
      <button type="button" class="dispatch-exec-btn" @click="popover?.close()">{{ copy('关闭', 'Close') }}</button>
    </dialog>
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

.dispatch-popover::backdrop { background: rgb(0 0 0 / 25%); }
.dispatch-popover[open] {
  position: fixed;
  margin: auto;
  width: min(360px, calc(100vw - 24px));
  max-height: calc(100dvh - 24px);
  color: var(--text-primary);
  padding: 10px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.16);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.dispatch-exec-btn.confirm { background: var(--accent-primary); color: white; min-height: 34px; }
.dispatch-exec-btn:disabled { opacity: .5; cursor: not-allowed; }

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
