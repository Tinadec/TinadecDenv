<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  BookOpen,
  ExternalLink,
  FolderArchive,
  Play,
  Plus,
  RefreshCw,
  ScanSearch,
  Send,
  Shield,
  Sparkles,
  Trash2,
  Users,
} from '@lucide/vue'
import {
  AgentInvokeScopeValues,
  KnowledgeCardKindValues,
  ProjectAssetKindValues,
  SquadRoleKindValues,
  type AgentInvokeScope,
  type KnowledgeCardKind,
  type ProjectAssetKind,
  type SquadRoleKind,
} from '@denv/ui-core/generated/contracts.gen'
import { MarkdownRender } from '@denv/chat-kit'
import { UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import {
  activeProject,
  activeProjectId,
  assetsByProjectId,
  assistantDigestByProjectId,
  bootstrapProjectRepoWiki,
  createPersistedProjectSquad,
  createProjectAsset,
  createProjectKnowledgeCard,
  deletePersistedProjectSquad,
  deleteProjectAsset,
  deleteProjectKnowledgeCard,
  invokeScopeLabel,
  knowledgeCardKindLabel,
  knowledgeCardsByProjectId,
  loadProjectAssets,
  loadProjectAssistantDigest,
  loadProjectKnowledgeCards,
  loadProjectSquads,
  patchProjectKnowledgeCard,
  persistedSquadsByProjectId,
  postProjectAssistantDigest,
  triggerProjectSquadDispatch,
} from '../lib/projects'
import CompanionPolicyConfigPanel from './CompanionPolicyConfigPanel.vue'

const props = withDefaults(
  defineProps<{
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const currentProjectId = computed(() => (activeProjectId.value === 'all' ? '' : activeProjectId.value))
const cards = computed(() => (currentProjectId.value ? knowledgeCardsByProjectId.value[currentProjectId.value] ?? [] : []))
const assets = computed(() => (currentProjectId.value ? assetsByProjectId.value[currentProjectId.value] ?? [] : []))
const squads = computed(() => (currentProjectId.value ? persistedSquadsByProjectId.value[currentProjectId.value] ?? [] : []))
const digest = computed(() => (currentProjectId.value ? assistantDigestByProjectId.value[currentProjectId.value] ?? null : null))

// Knowledge Card form
const cardKind = ref<KnowledgeCardKind>('repo_wiki')
const cardTitle = ref('')
const cardContent = ref('')
const cardAutoInject = ref(true)

// Project Asset form
const assetKind = ref<ProjectAssetKind>('spec')
const assetTitle = ref('')
const assetUri = ref('')
const assetSummary = ref('')

// Persisted Squad form
const squadName = ref('')
const squadRoleKind = ref<SquadRoleKind>('delivery')
const squadLeaderId = ref('')
const squadMembersRaw = ref('')
const squadInvokeScope = ref<AgentInvokeScope>('project_shared')
const squadDispatchPrompt = ref('')
const actionNotice = ref('')

const cardKindOptions = computed(() =>
  KnowledgeCardKindValues.map((k) => ({
    value: k,
    label: knowledgeCardKindLabel(k, isZh.value),
  })),
)

const assetKindOptions = computed(() =>
  ProjectAssetKindValues.map((k) => ({
    value: k,
    label: k.toUpperCase(),
  })),
)

const squadRoleOptions = computed(() =>
  SquadRoleKindValues.map((k) => ({
    value: k,
    label:
      k === 'project_assistant'
        ? copy('项目助理', 'Project Assistant')
        : k === 'review'
          ? copy('代码验收组', 'Review Squad')
          : copy('交付执行组', 'Delivery Squad'),
  })),
)

const invokeScopeOptions = computed(() =>
  AgentInvokeScopeValues.map((s) => ({
    value: s,
    label: invokeScopeLabel(s, isZh.value),
  })),
)

async function refreshAll(projectId: string): Promise<void> {
  if (!projectId) return
  await Promise.all([
    loadProjectKnowledgeCards(projectId),
    loadProjectAssets(projectId),
    loadProjectSquads(projectId),
    loadProjectAssistantDigest(projectId),
  ])
}

watch(
  currentProjectId,
  (pid) => {
    if (pid) void refreshAll(pid)
  },
  { immediate: true },
)

async function submitKnowledgeCard(): Promise<void> {
  if (!currentProjectId.value || !cardTitle.value.trim()) return
  await createProjectKnowledgeCard(currentProjectId.value, {
    kind: cardKind.value,
    title: cardTitle.value.trim(),
    content_md: cardContent.value.trim(),
    auto_inject: cardAutoInject.value,
  })
  cardTitle.value = ''
  cardContent.value = ''
}

async function toggleCardInject(cardId: string, nextValue: boolean): Promise<void> {
  if (!currentProjectId.value) return
  await patchProjectKnowledgeCard(currentProjectId.value, cardId, { auto_inject: nextValue })
}

async function removeCard(cardId: string): Promise<void> {
  if (!currentProjectId.value) return
  await deleteProjectKnowledgeCard(currentProjectId.value, cardId)
}

async function submitAsset(): Promise<void> {
  if (!currentProjectId.value || !assetTitle.value.trim() || !assetUri.value.trim()) return
  await createProjectAsset(currentProjectId.value, {
    kind: assetKind.value,
    title: assetTitle.value.trim(),
    uri_or_blob_id: assetUri.value.trim(),
    summary: assetSummary.value.trim() || undefined,
  })
  assetTitle.value = ''
  assetUri.value = ''
  assetSummary.value = ''
}

async function removeAsset(assetId: string): Promise<void> {
  if (!currentProjectId.value) return
  await deleteProjectAsset(currentProjectId.value, assetId)
}

async function submitSquad(): Promise<void> {
  if (!currentProjectId.value || !squadName.value.trim() || !squadLeaderId.value.trim()) return
  const members = squadMembersRaw.value
    .split(',')
    .map((m) => m.trim())
    .filter(Boolean)
  await createPersistedProjectSquad(currentProjectId.value, {
    name: squadName.value.trim(),
    role_kind: squadRoleKind.value,
    leader_id: squadLeaderId.value.trim(),
    member_refs: members,
    invoke_scope: squadInvokeScope.value,
  })
  squadName.value = ''
  squadLeaderId.value = ''
  squadMembersRaw.value = ''
}

async function removeSquad(squadId: string): Promise<void> {
  if (!currentProjectId.value) return
  await deletePersistedProjectSquad(currentProjectId.value, squadId)
}

async function runRepoWikiBootstrap(): Promise<void> {
  if (!currentProjectId.value) return
  const res = await bootstrapProjectRepoWiki(currentProjectId.value)
  actionNotice.value = res.dispatched_live
    ? copy(`已派发节点扫描生成 Repo Wiki (${res.thread_id || res.dispatch_id})`, `Repo Wiki scan dispatched (${res.thread_id || res.dispatch_id})`)
    : copy(`Repo Wiki 扫描已入队等待节点上线 (${res.dispatch_id})`, `Repo Wiki scan queued (${res.dispatch_id})`)
}

async function pushDigestToChat(): Promise<void> {
  if (!currentProjectId.value) return
  const res = await postProjectAssistantDigest(currentProjectId.value)
  actionNotice.value = res.posted
    ? copy(`项目助理简报已推送到群聊 (${res.conversation_id})`, `Digest posted to ${res.conversation_id}`)
    : copy('已生成最新简报（未配置群聊通道）', 'Digest refreshed')
}

async function runSquadDispatch(squadId: string, squadNameLabel: string): Promise<void> {
  if (!currentProjectId.value) return
  const prompt = squadDispatchPrompt.value.trim() || copy(`请 ${squadNameLabel} 协作检查并推进当前项目任务`, `Coordinate and advance active tasks for ${squadNameLabel}`)
  const res = await triggerProjectSquadDispatch(currentProjectId.value, squadId, { prompt_md: prompt })
  squadDispatchPrompt.value = ''
  actionNotice.value = res.dispatched_live
    ? copy(`已派发给编队 Leader (${res.leader_id}) 执行`, `Dispatched live to Squad Leader (${res.leader_id})`)
    : copy(`编队任务已入队等待节点上线 (${res.dispatch_id})`, `Squad dispatch queued (${res.dispatch_id})`)
}
</script>

<template>
  <section class="pka-root" data-testid="project-knowledge-assets-view">
    <div v-if="!currentProjectId" class="pka-empty" data-testid="pka-select-project-hint">
      <BookOpen :size="20" aria-hidden="true" />
      <p>{{ copy('请先在左侧选择一个项目，查看其知识库（Repo Wiki / 活体记忆）、交付资产与编队摘要。', 'Select a project on the left to manage its Repo Wiki, Living Memory, Project Assets, and Persisted Squads.') }}</p>
    </div>

    <div v-else class="pka-grid">
      <!-- Project Assistant Health Digest Banner -->
      <section class="pka-card pka-card--full" data-testid="pka-assistant-digest">
        <header class="pka-card-head">
          <div class="pka-head-title">
            <Sparkles :size="15" aria-hidden="true" />
            <strong>{{ copy('项目助理健康简报', 'Project Assistant Digest') }}</strong>
            <span v-if="activeProject?.governance_mode" class="pka-pill" data-testid="pka-governance-badge">
              {{ activeProject.governance_mode === 'structured' ? copy('严谨模式', 'Structured') : copy('轻量模式', 'Lightweight') }}
            </span>
            <span v-if="activeProject?.require_spec_review" class="pka-pill" data-testid="pka-spec-gate-badge">
              {{ copy('强制 Spec 评审', 'Spec Review Gate') }}
            </span>
          </div>
          <div class="pka-item-actions">
            <UiButton variant="outline" size="xs" data-testid="pka-post-digest-btn" @click="pushDigestToChat">
              <Send :size="12" aria-hidden="true" />
              <span>{{ copy('推送到群聊', 'Post to Chat') }}</span>
            </UiButton>
            <UiButton variant="ghost" size="xs" data-testid="pka-refresh-digest-btn" @click="refreshAll(currentProjectId)">
              <RefreshCw :size="12" aria-hidden="true" />
              <span>{{ copy('刷新', 'Refresh') }}</span>
            </UiButton>
          </div>
        </header>
        <p v-if="actionNotice" class="pka-notice" data-testid="pka-action-notice">{{ actionNotice }}</p>

        <div v-if="digest" class="pka-digest-metrics">
          <span class="pka-metric">{{ copy('总任务', 'Total') }}: {{ digest.total_items }}</span>
          <span class="pka-metric">{{ copy('进行中', 'In Progress') }}: {{ digest.in_progress_count }}</span>
          <span class="pka-metric">{{ copy('待验收', 'Pending Acceptance') }}: {{ digest.pending_acceptance_count }}</span>
          <span class="pka-metric">{{ copy('阻塞', 'Blocked') }}: {{ digest.blocked_count }}</span>
          <span class="pka-metric">{{ copy('CI 失败', 'Failing CI') }}: {{ digest.failing_ci_count }}</span>
        </div>
        <div v-if="digest?.summary_md" class="pka-digest-md">
          <MarkdownRender :content="digest.summary_md" />
        </div>
      </section>

      <!-- 3-Tier Companion & Project Policy Config (Doc 08) -->
      <CompanionPolicyConfigPanel :project-id="currentProjectId" :locale="locale" />

      <!-- Repo Wiki & Living Memory Knowledge Cards -->
      <section class="pka-card" data-testid="pka-knowledge-section">
        <header class="pka-card-head">
          <div class="pka-head-title">
            <BookOpen :size="15" aria-hidden="true" />
            <strong>{{ copy('项目知识卡片 (Repo Wiki / 活体记忆)', 'Knowledge Cards (Repo Wiki & Living Memory)') }}</strong>
          </div>
          <div class="pka-item-actions">
            <UiButton variant="outline" size="xs" data-testid="pka-bootstrap-wiki-btn" @click="runRepoWikiBootstrap">
              <ScanSearch :size="12" aria-hidden="true" />
              <span>{{ copy('自动扫描 Repo Wiki', 'Auto-Scan Wiki') }}</span>
            </UiButton>
            <span class="pka-pill">{{ cards.length }}</span>
          </div>
        </header>

        <form class="pka-form" data-testid="pka-knowledge-form" @submit.prevent="submitKnowledgeCard">
          <div class="pka-form-row">
            <UiSelectField
              :value="cardKind"
              :options="cardKindOptions"
              data-testid="pka-knowledge-kind-select"
              @change="cardKind = $event as KnowledgeCardKind"
            />
            <UiInput
              v-model="cardTitle"
              data-testid="pka-knowledge-title-input"
              :placeholder="copy('知识标题（如：API 约定 / 架构说明）', 'Knowledge title')"
            />
          </div>
          <UiInput
            v-model="cardContent"
            data-testid="pka-knowledge-content-input"
            :placeholder="copy('输入 Markdown 规范或决策摘要，派活时自动注入上下文…', 'Markdown guidance auto-injected into dispatch context…')"
          />
          <div class="pka-form-footer">
            <label class="pka-check">
              <input v-model="cardAutoInject" type="checkbox" data-testid="pka-knowledge-autoinject" />
              <span>{{ copy('派活时自动注入 Context Pack', 'Auto-inject into Context Pack') }}</span>
            </label>
            <UiButton type="submit" variant="default" size="xs" data-testid="pka-knowledge-submit-btn" :disabled="!cardTitle.trim()">
              <Plus :size="12" aria-hidden="true" />
              <span>{{ copy('保存卡片', 'Add Card') }}</span>
            </UiButton>
          </div>
        </form>

        <div class="pka-list">
          <article v-for="card in cards" :key="card.id" class="pka-item" :data-testid="`pka-card-${card.id}`">
            <div class="pka-item-head">
              <strong>{{ card.title }}</strong>
              <div class="pka-item-actions">
                <span class="pka-pill">{{ knowledgeCardKindLabel(card.kind, isZh) }}</span>
                <button
                  type="button"
                  class="pka-mini-btn"
                  @click="toggleCardInject(card.id, !card.auto_inject)"
                >
                  {{ card.auto_inject ? copy('自动注入中', 'Auto-Inject') : copy('仅手动', 'Manual') }}
                </button>
                <button type="button" class="pka-icon-btn" :title="copy('删除', 'Delete')" @click="removeCard(card.id)">
                  <Trash2 :size="12" aria-hidden="true" />
                </button>
              </div>
            </div>
            <p class="pka-item-body">{{ card.content_md }}</p>
          </article>
          <p v-if="cards.length === 0" class="pka-muted">{{ copy('暂无知识卡片。', 'No knowledge cards yet.') }}</p>
        </div>
      </section>

      <!-- Project Assets (Deliverables Separated from Chat Stream) -->
      <section class="pka-card" data-testid="pka-assets-section">
        <header class="pka-card-head">
          <div class="pka-head-title">
            <FolderArchive :size="15" aria-hidden="true" />
            <strong>{{ copy('项目交付资产 (沉淀与检索)', 'Project Assets (Deliverables)') }}</strong>
          </div>
          <span class="pka-pill">{{ assets.length }}</span>
        </header>

        <form class="pka-form" data-testid="pka-asset-form" @submit.prevent="submitAsset">
          <div class="pka-form-row">
            <UiSelectField
              :value="assetKind"
              :options="assetKindOptions"
              data-testid="pka-asset-kind-select"
              @change="assetKind = $event as ProjectAssetKind"
            />
            <UiInput
              v-model="assetTitle"
              data-testid="pka-asset-title-input"
              :placeholder="copy('资产标题（如：预览环境 / 设计稿 / 评审报告）', 'Asset title')"
            />
          </div>
          <UiInput
            v-model="assetUri"
            data-testid="pka-asset-uri-input"
            placeholder="https://preview.example.com/pr-12"
          />
          <div class="pka-form-footer">
            <UiInput
              v-model="assetSummary"
              :placeholder="copy('简短备注 (可选)', 'Short summary (optional)')"
            />
            <UiButton type="submit" variant="default" size="xs" data-testid="pka-asset-submit-btn" :disabled="!assetTitle.trim() || !assetUri.trim()">
              <Plus :size="12" aria-hidden="true" />
              <span>{{ copy('登记资产', 'Record Asset') }}</span>
            </UiButton>
          </div>
        </form>

        <div class="pka-list">
          <article v-for="asset in assets" :key="asset.id" class="pka-item" :data-testid="`pka-asset-${asset.id}`">
            <div class="pka-item-head">
              <strong>{{ asset.title }}</strong>
              <div class="pka-item-actions">
                <span class="pka-pill">{{ asset.kind }}</span>
                <a
                  v-if="asset.uri_or_blob_id.startsWith('http')"
                  :href="asset.uri_or_blob_id"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="pka-link"
                >
                  <ExternalLink :size="12" aria-hidden="true" />
                </a>
                <button type="button" class="pka-icon-btn" :title="copy('删除', 'Delete')" @click="removeAsset(asset.id)">
                  <Trash2 :size="12" aria-hidden="true" />
                </button>
              </div>
            </div>
            <p class="pka-item-uri">{{ asset.uri_or_blob_id }}</p>
            <p v-if="asset.summary" class="pka-item-body">{{ asset.summary }}</p>
          </article>
          <p v-if="assets.length === 0" class="pka-muted">{{ copy('尚无交付资产，PR 与预览链接会自动同步至此处。', 'No assets yet. PRs and Preview URLs sync here automatically.') }}</p>
        </div>
      </section>

      <!-- Persisted Squads with Visibility & Invocation Scope -->
      <section class="pka-card pka-card--full" data-testid="pka-squads-section">
        <header class="pka-card-head">
          <div class="pka-head-title">
            <Users :size="15" aria-hidden="true" />
            <strong>{{ copy('持久化 Agent 编队与调用边界', 'Persisted Squads & Invocation Boundaries') }}</strong>
          </div>
          <span class="pka-pill">{{ squads.length }}</span>
        </header>

        <form class="pka-form" data-testid="pka-squad-form" @submit.prevent="submitSquad">
          <div class="pka-form-row pka-form-row--3">
            <UiInput v-model="squadName" data-testid="pka-squad-name-input" :placeholder="copy('编队名称', 'Squad name')" />
            <UiSelectField
              :value="squadRoleKind"
              :options="squadRoleOptions"
              data-testid="pka-squad-role-select"
              @change="squadRoleKind = $event as SquadRoleKind"
            />
            <UiSelectField
              :value="squadInvokeScope"
              :options="invokeScopeOptions"
              data-testid="pka-squad-scope-select"
              @change="squadInvokeScope = $event as AgentInvokeScope"
            />
          </div>
          <div class="pka-form-row">
            <UiInput v-model="squadLeaderId" data-testid="pka-squad-leader-input" :placeholder="copy('Leader ID (如 agt_lead)', 'Leader ID (e.g. agt_lead)')" />
            <UiInput v-model="squadMembersRaw" data-testid="pka-squad-members-input" :placeholder="copy('成员 ID 列表，逗号分隔', 'Member refs, comma-separated')" />
            <UiButton type="submit" variant="default" size="xs" data-testid="pka-squad-submit-btn" :disabled="!squadName.trim() || !squadLeaderId.trim()">
              <Plus :size="12" aria-hidden="true" />
              <span>{{ copy('创建编队', 'Create Squad') }}</span>
            </UiButton>
          </div>
        </form>

        <div class="pka-form-row">
          <UiInput
            v-model="squadDispatchPrompt"
            data-testid="pka-squad-dispatch-prompt"
            :placeholder="copy('输入给 @Squad 编队的协作指令，点击下方编队一键派发…', 'Prompt for @Squad Leader dispatch…')"
          />
        </div>

        <div class="pka-squad-list">
          <article v-for="sq in squads" :key="sq.id" class="pka-item" :data-testid="`pka-squad-${sq.id}`">
            <div class="pka-item-head">
              <strong>{{ sq.name }}</strong>
              <div class="pka-item-actions">
                <span class="pka-pill">{{ sq.role_kind }}</span>
                <span class="pka-pill">
                  <Shield :size="10" aria-hidden="true" />
                  <span>{{ invokeScopeLabel(sq.invoke_scope, isZh) }}</span>
                </span>
                <UiButton variant="outline" size="xs" :data-testid="`pka-squad-dispatch-${sq.id}`" @click="runSquadDispatch(sq.id, sq.name)">
                  <Play :size="11" aria-hidden="true" />
                  <span>{{ copy('派发执行', 'Dispatch') }}</span>
                </UiButton>
                <button type="button" class="pka-icon-btn" :title="copy('删除', 'Delete')" @click="removeSquad(sq.id)">
                  <Trash2 :size="12" aria-hidden="true" />
                </button>
              </div>
            </div>
            <p class="pka-item-body">
              Leader: {{ sq.leader_id }}
              <span v-if="sq.member_refs.length > 0"> | {{ copy('成员', 'Members') }}: {{ sq.member_refs.join(', ') }}</span>
            </p>
          </article>
          <p v-if="squads.length === 0" class="pka-muted">{{ copy('尚未配置持久化编队。', 'No persisted squads configured yet.') }}</p>
        </div>
      </section>
    </div>
  </section>
</template>

<style scoped>
.pka-root {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  padding: 4px 2px 16px;
}

.pka-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 36px 20px;
  border-radius: 12px;
  border: 1px dashed var(--border-card);
  color: var(--text-muted);
  font-size: 13px;
  text-align: center;
}

.pka-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.pka-card {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.pka-card--full {
  grid-column: 1 / -1;
}

.pka-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.pka-head-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--text-primary);
}

.pka-digest-metrics {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.pka-metric,
.pka-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 11px;
  color: var(--text-secondary);
}

.pka-digest-md {
  font-size: 12.5px;
  color: var(--text-secondary);
}

.pka-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.pka-form-row {
  display: grid;
  grid-template-columns: 160px minmax(0, 1fr);
  gap: 6px;
  align-items: center;
}

.pka-form-row--3 {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.pka-form-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.pka-check {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.pka-list,
.pka-squad-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.pka-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.pka-item-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12.5px;
}

.pka-item-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.pka-mini-btn {
  border: 1px solid var(--border-card);
  border-radius: 999px;
  background: var(--surface-section);
  color: var(--text-secondary);
  font-size: 10.5px;
  padding: 1px 7px;
  cursor: pointer;
}

.pka-icon-btn,
.pka-link {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.pka-icon-btn:hover,
.pka-link:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.pka-item-body {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
  white-space: pre-wrap;
}

.pka-item-uri {
  margin: 0;
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-muted);
  word-break: break-all;
}

.pka-muted {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}

.pka-notice {
  margin: 0;
  font-size: 11.5px;
  color: var(--accent-primary);
}

@media (max-width: 960px) {
  .pka-grid,
  .pka-form-row,
  .pka-form-row--3 {
    grid-template-columns: 1fr;
  }
}
</style>
