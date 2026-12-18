<script setup lang="ts">
import { computed } from 'vue'
import {
  CheckCircle2,
  Clock,
  ExternalLink,
  GitBranch,
  GitPullRequest,
  MessageSquare,
  ShieldCheck,
  XCircle,
} from '@lucide/vue'
import type { ScmWorkLinkDto, WorkItemDto } from '@denv/ui-core/generated/contracts.gen'
import { scmProviderLabel } from '../lib/projects'

const props = withDefaults(
  defineProps<{
    items: readonly WorkItemDto[]
    scmLinks: readonly ScmWorkLinkDto[]
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const emit = defineEmits<{
  'open-item': [itemId: string]
  'open-thread': [threadId: string]
}>()

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

interface FlowStage {
  key: string
  title: string
  items: WorkItemDto[]
}

const stages = computed<FlowStage[]>(() => {
  const worktreeItems: WorkItemDto[] = []
  const ciItems: WorkItemDto[] = []
  const acceptanceItems: WorkItemDto[] = []
  const mergedItems: WorkItemDto[] = []

  for (const item of props.items) {
    if (item.status === 'done' || item.acceptance_status === 'approved') {
      mergedItems.push(item)
    } else if (item.status === 'in_review' || item.acceptance_status === 'pending' || item.acceptance_status === 'changes_requested') {
      acceptanceItems.push(item)
    } else if (item.pr_url || item.ci_status) {
      ciItems.push(item)
    } else {
      worktreeItems.push(item)
    }
  }

  return [
    { key: 'worktree', title: copy('开发中 / Worktree', 'In Progress / Worktree'), items: worktreeItems },
    { key: 'ci', title: copy('PR 与 CI 流水线', 'PR & CI Pipeline'), items: ciItems },
    { key: 'acceptance', title: copy('待人工验收', 'Human Acceptance Gate'), items: acceptanceItems },
    { key: 'merged', title: copy('已合并交付', 'Merged & Delivered'), items: mergedItems },
  ]
})

function linkFor(itemId: string): ScmWorkLinkDto | undefined {
  return props.scmLinks.find((l) => l.work_item_id === itemId)
}

function ciLabel(status?: string): string {
  if (status === 'passed') return copy('CI 通过', 'CI Passed')
  if (status === 'failed') return copy('CI 失败', 'CI Failed')
  if (status === 'pending') return copy('CI 运行中', 'CI Pending')
  return copy('未触发 CI', 'No CI')
}
</script>

<template>
  <div class="pr-ci-flow" data-testid="pr-ci-flow-view">
    <div
      v-for="stage in stages"
      :key="stage.key"
      class="flow-col"
      :data-testid="`pr-ci-stage-${stage.key}`"
    >
      <header class="flow-col-head">
        <strong class="flow-col-title">{{ stage.title }}</strong>
        <span class="flow-col-count">{{ stage.items.length }}</span>
      </header>

      <div class="flow-cards">
        <article
          v-for="item in stage.items"
          :key="item.id"
          class="flow-card"
          :data-testid="`pr-ci-card-${item.id}`"
          @click="emit('open-item', item.id)"
        >
          <strong class="flow-card-title">{{ item.title }}</strong>

          <div class="flow-meta-row">
            <span v-if="item.git_branch" class="flow-pill">
              <GitBranch :size="11" aria-hidden="true" />
              <span>{{ item.git_branch }}</span>
            </span>
            <span v-if="linkFor(item.id)" class="flow-pill">
              <span>{{ scmProviderLabel(linkFor(item.id)!.provider) }} #{{ linkFor(item.id)!.external_number }}</span>
            </span>
            <span
              v-if="item.ci_status"
              class="flow-pill flow-pill--ci"
              :data-ci="item.ci_status"
            >
              <CheckCircle2 v-if="item.ci_status === 'passed'" :size="11" aria-hidden="true" />
              <XCircle v-else-if="item.ci_status === 'failed'" :size="11" aria-hidden="true" />
              <Clock v-else :size="11" aria-hidden="true" />
              <span>{{ ciLabel(item.ci_status) }}</span>
            </span>
            <span v-if="item.acceptance_status" class="flow-pill">
              <ShieldCheck :size="11" aria-hidden="true" />
              <span>{{ item.acceptance_status }}</span>
            </span>
          </div>

          <div class="flow-actions" @click.stop>
            <a
              v-if="item.pr_url"
              :href="item.pr_url"
              target="_blank"
              rel="noopener noreferrer"
              class="flow-link"
            >
              <GitPullRequest :size="11" aria-hidden="true" />
              <span>PR</span>
              <ExternalLink :size="10" aria-hidden="true" />
            </a>
            <button
              v-if="item.linked_thread_id"
              type="button"
              class="flow-link-btn"
              :data-testid="`pr-ci-thread-jump-${item.id}`"
              @click="emit('open-thread', item.linked_thread_id)"
            >
              <MessageSquare :size="11" aria-hidden="true" />
              <span>{{ copy('工作子会话', 'Work Thread') }}</span>
            </button>
          </div>
        </article>

        <div v-if="stage.items.length === 0" class="flow-empty">
          {{ copy('暂无交付项', 'No items') }}
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.pr-ci-flow {
  display: grid;
  grid-template-columns: repeat(4, minmax(220px, 1fr));
  gap: 10px;
  overflow-x: auto;
  min-height: 260px;
}

.flow-col {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px;
  border-radius: var(--radius-island, 12px);
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.flow-col-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.flow-col-title {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
}

.flow-col-count {
  font-size: 11px;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--surface-raised);
  color: var(--text-muted);
}

.flow-cards {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.flow-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 9px 10px;
  border-radius: var(--radius-card, 9px);
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  box-shadow: var(--shadow-card-subtle);
  cursor: pointer;
}

.flow-card-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.flow-meta-row,
.flow-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
}

.flow-pill {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  font-size: 10.5px;
  color: var(--text-secondary);
}

.flow-pill--ci[data-ci='passed'] {
  color: var(--accent-success);
}

.flow-pill--ci[data-ci='failed'] {
  color: var(--accent-danger);
}

.flow-link,
.flow-link-btn {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  font-size: 11px;
  color: var(--text-primary);
  text-decoration: underline;
  border: 0;
  background: transparent;
  cursor: pointer;
  padding: 0;
}

.flow-empty {
  padding: 16px 8px;
  text-align: center;
  font-size: 11.5px;
  color: var(--text-muted);
  border: 1px dashed var(--border-card);
  border-radius: 8px;
}
</style>
