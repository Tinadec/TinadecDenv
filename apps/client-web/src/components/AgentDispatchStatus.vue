<script setup lang="ts">
import { ref, watch } from 'vue'
import { RotateCw } from '@lucide/vue'
import type { AgentDispatchDto, AgentDispatchStatus, MessageDto } from '@denv/ui-core/generated/contracts.gen'
import { messageDispatches } from '../lib/realApi'
import { useWorkspaceStore } from '../stores/workspace'

const props = defineProps<{ message: MessageDto; isZh: boolean }>()
const workspace = useWorkspaceStore()
const labels: Record<AgentDispatchStatus, [string, string]> = {
  pending: ['待派发', 'Pending'],
  dispatching: ['派发中', 'Dispatching'],
  retrying: ['等待自动重试', 'Retry scheduled'],
  queued: ['已排队', 'Queued'],
  running: ['执行中', 'Running'],
  awaiting_approval: ['等待审批', 'Awaiting approval'],
  completed: ['已完成', 'Completed'],
  failed: ['失败', 'Failed'],
  cancelled: ['已取消', 'Cancelled'],
}

function label(item: AgentDispatchDto) {
  if (item.error_code === 'office_node_offline' && item.status === 'retrying') {
    return props.isZh ? '等待节点上线' : 'Waiting for node'
  }
  if (item.status === 'failed' && ['office_interrupted', 'office_node_offline'].includes(item.error_code)) {
    return props.isZh ? '执行中断，结果未知' : 'Interrupted, outcome unknown'
  }
  return labels[item.status]?.[props.isZh ? 0 : 1] ?? item.status
}

const busy = ref(false)
const retryError = ref('')
let retry: (id: string) => void

watch(() => [props.message.id, workspace.activeChannelId] as const, ([messageId, channelId], _, onCleanup) => {
  let timer: ReturnType<typeof setTimeout> | undefined
  let request: AbortController | undefined
  busy.value = false
  retryError.value = ''
  onCleanup(() => {
    clearTimeout(timer)
    request?.abort()
  })

  async function refresh(retryId?: string) {
    clearTimeout(timer)
    request?.abort()
    const controller = new AbortController()
    request = controller
    busy.value = !!retryId
    if (retryId) retryError.value = ''
    try {
      const { items } = await messageDispatches(messageId, controller.signal, retryId)
      if (controller.signal.aborted || channelId !== workspace.activeChannelId) return
      workspace.updateDispatches(messageId, items)
      const active = items.filter((d) => !['completed', 'cancelled', 'failed'].includes(d.status))
      if (active.length) {
        const waiting = active.every((d) => ['queued', 'retrying', 'awaiting_approval'].includes(d.status))
        timer = setTimeout(refresh, waiting ? 6000 : 2000)
      }
    } catch {
      if (controller.signal.aborted) return
      if (retryId) retryError.value = retryId
      timer = setTimeout(refresh, 10000)
    } finally {
      if (!controller.signal.aborted) busy.value = false
    }
  }
  retry = (id) => { void refresh(id) }
  if (props.message.dispatches?.some((d) => !['completed', 'cancelled'].includes(d.status))) void refresh()
}, { immediate: true })
</script>

<template>
  <div class="dispatches" aria-live="polite">
    <span v-for="item in message.dispatches" :key="item.id" class="target" :class="item.status" :title="item.error_code || item.runtime">
      {{ item.target_name || item.target_id }} · {{ label(item) }}
      <button
        v-if="item.status === 'failed' && message.sender_kind === 'user' && message.sender_id === workspace.selfUserId"
        type="button"
        :disabled="busy"
        :aria-label="`${isZh ? '重试' : 'Retry'} ${item.target_name || item.target_id}`"
        @click.stop="retry(item.id)"
      >
        <RotateCw :size="12" />{{ isZh ? '重试' : 'Retry' }}
      </button>
      <span v-if="retryError === item.id && item.status === 'failed'" role="alert">{{ isZh ? '重试请求失败' : 'Retry request failed' }}</span>
    </span>
  </div>
</template>

<style scoped>
.dispatches, .target, button {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}
.dispatches {
  margin-top: 4px;
  gap: 2px 14px;
  font-size: 12px;
  line-height: 20px;
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}
.failed { color: var(--accent-danger); }
button {
  background: transparent;
  border: 0;
  color: inherit;
  font: inherit;
  padding: 2px 4px;
  cursor: pointer;
}
button:hover { text-decoration: underline; }
button:disabled { opacity: .55; cursor: wait; }
</style>
