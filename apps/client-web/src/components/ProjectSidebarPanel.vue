<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  BookOpen,
  Bot,
  Building2,
  Cpu,
  FolderArchive,
  FolderGit2,
  GitBranch,
  Plus,
  Sparkles,
  Terminal,
  Users,
  Zap,
} from '@lucide/vue'
import {
  ProjectGovernanceModeValues,
  ScmProviderValues,
  type ProjectDto,
  type ProjectGovernanceMode,
  type ScmProvider,
} from '@denv/ui-core/generated/contracts.gen'
import { UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import { officeNodes } from '../lib/officeBridge'
import {
  activeProjectId,
  assetsByProjectId,
  assistantDigestByProjectId,
  autopilotRulesByProjectId,
  createProject,
  createProjectScmBinding,
  defaultBaseUrlForScmProvider,
  issueTrackerConnectors,
  knowledgeCardsByProjectId,
  loadIssueTrackerConnectors,
  loadProjectAssets,
  loadProjectAssistantDigest,
  loadProjectAutopilotRules,
  loadProjectKnowledgeCards,
  loadProjectScmBindings,
  loadProjectSquads,
  persistedSquadsByProjectId,
  projectSquadsByProjectId,
  projects,
  scmBindingsByProjectId,
  scmProviderLabel,
} from '../lib/projects'
import {
  allWorkThreads,
  catalogExternalAgents,
  catalogNodes,
} from '../lib/workThreads'
import { departmentTreeRows, departments, loadOrgDepartments } from '../lib/org'
import { useWorkspaceStore } from '../stores/workspace'

const props = withDefaults(
  defineProps<{
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const emit = defineEmits<{
  'select-project': [projectId: string]
  'open-automation': []
  'open-knowledge': []
  'open-org': []
}>()

const workspace = useWorkspaceStore()
const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const creatingProject = ref(false)
const newProjectName = ref('')
const newProjectSlug = ref('')
const newProjectMode = ref('team')
const newProjectGovernance = ref<ProjectGovernanceMode>('lightweight')
const newProjectSpecReview = ref(false)
const newProjectDeptId = ref('')

const deptOptions = computed(() => [
  { value: '', label: copy('所属部门 (可选)', 'Department (optional)') },
  ...departmentTreeRows.value.map((r) => ({
    value: r.dept.id,
    label: `${'  '.repeat(r.depth)}${r.dept.name}`,
  })),
])

const governanceOptions = computed(() =>
  ProjectGovernanceModeValues.map((m) => ({
    value: m,
    label: m === 'structured' ? copy('严谨模式 (Structured)', 'Structured') : copy('轻量模式 (Lightweight)', 'Lightweight'),
  })),
)

const bindingScm = ref(false)
const scmProvider = ref<ScmProvider>('cnb')
const scmRepoFullName = ref('')
const scmBaseUrl = ref('https://cnb.cool')
const scmToken = ref('')
const bindingNotice = ref('')

const scmProviderOptions = computed(() =>
  ScmProviderValues.map((p) => ({
    value: p,
    label: scmProviderLabel(p),
  })),
)

const modeOptions = [
  { value: 'team', label: 'Team' },
  { value: 'solo', label: 'Solo' },
  { value: 'plan', label: 'Plan' },
  { value: 'spec', label: 'Spec' },
  { value: 'review', label: 'Review' },
]

function selectProject(projectId: string): void {
  activeProjectId.value = projectId
  emit('select-project', projectId)
  if (projectId !== 'all') {
    void Promise.all([
      loadProjectScmBindings(projectId),
      loadProjectAutopilotRules(projectId),
      loadProjectKnowledgeCards(projectId),
      loadProjectAssets(projectId),
      loadProjectSquads(projectId),
      loadProjectAssistantDigest(projectId),
    ])
  }
}

onMounted(() => {
  void loadIssueTrackerConnectors()
  void loadOrgDepartments()
})

function onScmProviderChange(value: string): void {
  const provider = value as ScmProvider
  scmProvider.value = provider
  scmBaseUrl.value = defaultBaseUrlForScmProvider(provider)
}

async function submitCreateProject(): Promise<void> {
  const name = newProjectName.value.trim()
  if (!name) return
  const slug =
    newProjectSlug.value.trim() ||
    name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-|-$/g, '') ||
    `project-${Date.now().toString(36)}`
  const created = await createProject({
    space_id: workspace.activeBackendSpaceId || 'spc_default',
    name,
    slug,
    default_mode_slug: newProjectMode.value,
    governance_mode: newProjectGovernance.value,
    require_spec_review: newProjectSpecReview.value,
    department_id: newProjectDeptId.value || undefined,
  })
  newProjectName.value = ''
  newProjectSlug.value = ''
  newProjectGovernance.value = 'lightweight'
  newProjectSpecReview.value = false
  newProjectDeptId.value = ''
  creatingProject.value = false
  selectProject(created.id)
}

async function submitBindScm(): Promise<void> {
  const projectId = activeProjectId.value
  const repo = scmRepoFullName.value.trim()
  if (!projectId || projectId === 'all' || !repo) return
  const res = await createProjectScmBinding(projectId, {
    provider: scmProvider.value,
    base_url: scmBaseUrl.value.trim() || defaultBaseUrlForScmProvider(scmProvider.value),
    repo_full_name: repo,
    access_token: scmToken.value.trim() || 'token_placeholder',
    sync_issues: true,
    sync_prs: true,
    sync_ci: true,
  })
  bindingNotice.value = `Webhook: ${res.webhook_url}`
  scmRepoFullName.value = ''
  scmToken.value = ''
  bindingScm.value = false
}

function projectBindings(project: ProjectDto) {
  return scmBindingsByProjectId.value[project.id] ?? []
}

const activeBindings = computed(() =>
  activeProjectId.value === 'all' ? [] : scmBindingsByProjectId.value[activeProjectId.value] ?? [],
)

const activeRules = computed(() =>
  activeProjectId.value === 'all' ? [] : autopilotRulesByProjectId.value[activeProjectId.value] ?? [],
)

const activeSquads = computed(() => {
  if (activeProjectId.value === 'all') return []
  const persisted = persistedSquadsByProjectId.value[activeProjectId.value] ?? []
  const local = projectSquadsByProjectId.value[activeProjectId.value] ?? []
  return persisted.length > 0 ? persisted : local
})

const activeKnowledgeCount = computed(() =>
  activeProjectId.value === 'all' ? 0 : (knowledgeCardsByProjectId.value[activeProjectId.value] ?? []).length,
)

const activeAssetsCount = computed(() =>
  activeProjectId.value === 'all' ? 0 : (assetsByProjectId.value[activeProjectId.value] ?? []).length,
)

const activeDigest = computed(() =>
  activeProjectId.value === 'all' ? null : assistantDigestByProjectId.value[activeProjectId.value] ?? null,
)

const runtimeNodesCount = computed(() =>
  Math.max(catalogNodes.value.length, officeNodes.value.length),
)
const activeWorkThreadsCount = computed(() =>
  allWorkThreads.value.filter((t) => !t.archived && (t.status === 'running' || t.status === 'active')).length,
)
</script>

<template>
  <aside class="project-sidebar" data-testid="project-sidebar">
    <div class="ps-head">
      <strong class="ps-title">{{ copy('项目工作台', 'Projects') }}</strong>
      <UiButton
        variant="ghost"
        size="icon"
        data-testid="project-create-toggle-btn"
        :title="copy('新建项目', 'New project')"
        @click="creatingProject = !creatingProject"
      >
        <Plus :size="14" aria-hidden="true" />
      </UiButton>
    </div>

    <form
      v-if="creatingProject"
      class="ps-inline-form"
      data-testid="project-create-form"
      @submit.prevent="submitCreateProject"
    >
      <UiInput
        v-model="newProjectName"
        data-testid="project-name-input"
        :placeholder="copy('项目名称', 'Project name')"
      />
      <UiInput
        v-model="newProjectSlug"
        data-testid="project-slug-input"
        :placeholder="copy('Slug (可选)', 'Slug (optional)')"
      />
      <UiSelectField
        :value="newProjectMode"
        :options="modeOptions"
        data-testid="project-mode-select"
        @change="newProjectMode = $event"
      />
      <UiSelectField
        :value="newProjectGovernance"
        :options="governanceOptions"
        data-testid="project-governance-select"
        @change="newProjectGovernance = $event as ProjectGovernanceMode"
      />
      <UiSelectField
        v-if="departments.length > 0"
        :value="newProjectDeptId"
        :options="deptOptions"
        data-testid="project-dept-select"
        @change="newProjectDeptId = $event"
      />
      <label class="ps-check-row">
        <input v-model="newProjectSpecReview" type="checkbox" data-testid="project-spec-review-toggle" />
        <span>{{ copy('强制 Spec 评审门控', 'Require Spec Review') }}</span>
      </label>
      <div class="ps-form-actions">
        <UiButton type="button" variant="ghost" size="xs" @click="creatingProject = false">
          {{ copy('取消', 'Cancel') }}
        </UiButton>
        <UiButton
          type="submit"
          variant="default"
          size="xs"
          data-testid="project-create-submit-btn"
          :disabled="!newProjectName.trim()"
        >
          {{ copy('创建', 'Create') }}
        </UiButton>
      </div>
    </form>

    <!-- Project Switcher List -->
    <div class="ps-list" role="listbox" :aria-label="copy('项目列表', 'Project list')">
      <button
        type="button"
        class="ps-item"
        :class="{ 'is-active': activeProjectId === 'all' }"
        data-testid="project-item-all"
        @click="selectProject('all')"
      >
        <FolderGit2 :size="13" aria-hidden="true" />
        <span class="ps-item-name">{{ copy('全部项目', 'All Projects') }}</span>
      </button>

      <button
        v-for="prj in projects"
        :key="prj.id"
        type="button"
        class="ps-item"
        :class="{ 'is-active': activeProjectId === prj.id }"
        :data-testid="`project-item-${prj.id}`"
        @click="selectProject(prj.id)"
      >
        <div class="ps-item-top">
          <span class="ps-item-name">{{ prj.name }}</span>
          <span class="ps-mode-tag">{{ prj.default_mode_slug }}</span>
        </div>
        <div v-if="prj.governance_mode === 'structured' || prj.require_spec_review || projectBindings(prj).length > 0" class="ps-badges">
          <span v-if="prj.governance_mode === 'structured'" class="ps-scm-badge">
            {{ copy('严谨', 'Structured') }}
          </span>
          <span v-if="prj.require_spec_review" class="ps-scm-badge">
            Spec
          </span>
          <span
            v-for="b in projectBindings(prj)"
            :key="b.id"
            class="ps-scm-badge"
            :data-provider="b.provider"
            :data-testid="`project-scm-badge-${b.provider}`"
          >
            <GitBranch :size="10" aria-hidden="true" />
            <span>{{ scmProviderLabel(b.provider) }}</span>
          </span>
        </div>
      </button>
    </div>

    <!-- Bound SCM Repos (CNB / GitHub / Gitee / GitLab) -->
    <div v-if="activeProjectId !== 'all'" class="ps-section" data-testid="project-scm-section">
      <div class="ps-section-head">
        <span>{{ copy('代码仓库绑定', 'SCM Repositories') }}</span>
        <button
          type="button"
          class="ps-mini-link"
          data-testid="project-bind-scm-toggle"
          @click="bindingScm = !bindingScm"
        >
          {{ copy('+ 绑定', '+ Bind') }}
        </button>
      </div>

      <form
        v-if="bindingScm"
        class="ps-inline-form"
        data-testid="project-bind-scm-form"
        @submit.prevent="submitBindScm"
      >
        <UiSelectField
          :value="scmProvider"
          :options="scmProviderOptions"
          data-testid="scm-provider-select"
          @change="onScmProviderChange"
        />
        <UiInput
          v-model="scmRepoFullName"
          data-testid="scm-repo-input"
          :placeholder="scmProvider === 'cnb' ? 'org/sub-group/repo' : 'owner/repo'"
        />
        <UiInput
          v-model="scmBaseUrl"
          data-testid="scm-base-url-input"
          placeholder="https://cnb.cool"
        />
        <UiInput
          v-model="scmToken"
          type="password"
          data-testid="scm-token-input"
          :placeholder="copy('Access Token', 'Access Token')"
        />
        <UiButton
          type="submit"
          variant="default"
          size="xs"
          data-testid="scm-bind-submit-btn"
          :disabled="!scmRepoFullName.trim()"
        >
          {{ copy('保存仓库绑定', 'Bind repo') }}
        </UiButton>
      </form>

      <p v-if="bindingNotice" class="ps-notice">{{ bindingNotice }}</p>

      <div v-for="b in activeBindings" :key="b.id" class="ps-repo-row">
        <span class="ps-scm-badge" :data-provider="b.provider">{{ scmProviderLabel(b.provider) }}</span>
        <span class="ps-repo-name" :title="b.repo_full_name">{{ b.repo_full_name }}</span>
      </div>
    </div>

    <!-- Knowledge Wiki, Project Assets & Project Assistant Digest (Doc 07) -->
    <div v-if="activeProjectId !== 'all'" class="ps-section" data-testid="project-knowledge-summary">
      <div class="ps-section-head">
        <span>{{ copy('知识与交付资产', 'Wiki & Assets') }}</span>
        <button
          type="button"
          class="ps-mini-link"
          data-testid="project-open-knowledge-btn"
          @click="emit('open-knowledge')"
        >
          {{ copy('打开', 'Open') }}
        </button>
      </div>
      <div class="ps-stat-row">
        <BookOpen :size="12" aria-hidden="true" />
        <span>{{ copy('知识卡片', 'Knowledge cards') }}: {{ activeKnowledgeCount }}</span>
      </div>
      <div class="ps-stat-row">
        <FolderArchive :size="12" aria-hidden="true" />
        <span>{{ copy('交付资产', 'Assets') }}: {{ activeAssetsCount }}</span>
      </div>
      <div v-if="activeDigest" class="ps-stat-row" data-testid="project-sidebar-digest">
        <Sparkles :size="12" aria-hidden="true" />
        <span>{{ copy('待验收', 'Acceptance') }}: {{ activeDigest.pending_acceptance_count }} | CI {{ copy('失败', 'Fail') }}: {{ activeDigest.failing_ci_count }}</span>
      </div>
    </div>

    <!-- Issue Trackers (Plugin-ready Jira / Linear Registry) -->
    <div v-if="issueTrackerConnectors.length > 0" class="ps-section" data-testid="project-issue-trackers">
      <div class="ps-section-head">
        <span>{{ copy('外部 Issue 连接器', 'Issue Trackers') }}</span>
      </div>
      <div class="ps-badges">
        <span
          v-for="trk in issueTrackerConnectors"
          :key="trk.id"
          class="ps-scm-badge"
          :data-testid="`issue-tracker-badge-${trk.id}`"
        >
          {{ trk.name }}
        </span>
      </div>
    </div>

    <!-- Org Hierarchy & Delegated Permissions Summary (Doc 09) -->
    <div class="ps-section" data-testid="project-org-summary">
      <div class="ps-section-head">
        <span>{{ copy('组织部门与分权', 'Org & Delegation') }}</span>
        <button
          type="button"
          class="ps-mini-link"
          data-testid="project-open-org-btn"
          @click="emit('open-org')"
        >
          {{ copy('管理', 'Manage') }}
        </button>
      </div>
      <div class="ps-stat-row">
        <Building2 :size="12" aria-hidden="true" />
        <span>{{ copy('部门层级', 'Departments') }}: {{ departments.length }}</span>
      </div>
    </div>

    <!-- Squads & Autopilot Summary -->
    <div class="ps-section" data-testid="project-squads-autopilot-section">
      <div class="ps-section-head">
        <span>{{ copy('Squads 与 Autopilot', 'Squads & Autopilot') }}</span>
        <button
          type="button"
          class="ps-mini-link"
          data-testid="project-open-automation-btn"
          @click="emit('open-automation')"
        >
          {{ copy('管理', 'Manage') }}
        </button>
      </div>
      <div class="ps-stat-row">
        <Users :size="12" aria-hidden="true" />
        <span>{{ copy('编队 Squads', 'Squads') }}: {{ activeSquads.length }}</span>
      </div>
      <div class="ps-stat-row">
        <Zap :size="12" aria-hidden="true" />
        <span>{{ copy('Autopilot 规则', 'Autopilot rules') }}: {{ activeRules.length }}</span>
      </div>
    </div>

    <!-- Live Runtime Panel Summary -->
    <div class="ps-section" data-testid="project-runtime-panel">
      <div class="ps-section-head">
        <span>{{ copy('运行态面板', 'Runtime Panel') }}</span>
      </div>
      <div class="ps-stat-row">
        <Cpu :size="12" aria-hidden="true" />
        <span>{{ copy('在线节点', 'Online nodes') }}: {{ runtimeNodesCount }}</span>
      </div>
      <div class="ps-stat-row">
        <Terminal :size="12" aria-hidden="true" />
        <span>{{ copy('外部 CLI', 'External CLIs') }}: {{ catalogExternalAgents.length }}</span>
      </div>
      <div class="ps-stat-row">
        <Bot :size="12" aria-hidden="true" />
        <span>{{ copy('活跃工作线程', 'Active threads') }}: {{ activeWorkThreadsCount }}</span>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.project-sidebar {
  width: 236px;
  flex: 0 0 236px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-island, 12px);
  background: var(--surface-section);
  overflow-y: auto;
}

.ps-head,
.ps-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.ps-title {
  font-size: 13px;
  font-weight: 600;
}

.ps-inline-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.ps-form-actions {
  display: flex;
  justify-content: flex-end;
  gap: 4px;
}

.ps-check-row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--text-secondary);
}

.ps-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.ps-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 7px 8px;
  border-radius: 8px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-primary);
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}

.ps-item:hover {
  background: var(--surface-hover);
}

.ps-item.is-active {
  background: var(--surface-raised);
  border-color: var(--border-card);
  box-shadow: var(--shadow-card-subtle);
  font-weight: 600;
}

.ps-item-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.ps-item-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.ps-mode-tag,
.ps-scm-badge {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 10px;
  font-weight: 600;
  color: var(--text-secondary);
}

.ps-scm-badge[data-provider='cnb'] {
  border-color: color-mix(in srgb, var(--accent-primary) 50%, var(--border-card));
  color: var(--text-primary);
}

.ps-badges {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

.ps-section {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding-top: 8px;
  border-top: 1px solid var(--border-card);
  font-size: 11.5px;
  color: var(--text-secondary);
}

.ps-mini-link {
  border: 0;
  background: transparent;
  color: var(--text-primary);
  font-size: 11px;
  font-weight: 500;
  cursor: pointer;
  padding: 0;
  text-decoration: underline;
}

.ps-repo-row,
.ps-stat-row {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
}

.ps-repo-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: var(--font-mono);
  font-size: 11px;
}

.ps-notice {
  margin: 0;
  font-size: 10.5px;
  font-family: var(--font-mono);
  color: var(--text-muted);
  word-break: break-all;
}

@media (max-width: 920px) {
  .project-sidebar {
    width: 100%;
    flex: none;
  }
}
</style>
