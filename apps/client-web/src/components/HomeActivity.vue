<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ArrowUpRight, AtSign, Bot, Check, CheckSquare, ChevronRight, Cloud, MessageSquare, MessageSquareReply, Plus, RefreshCw, Server, ShieldCheck } from '@lucide/vue'
import { UiSelectField } from '@denv/tinadec-ui/ui'
import { activeChannelEntry, channelScope, joinedChannels } from '../lib/channelRegistry'
import { officialAccount } from '../lib/client'
import { feedLoading, feeds, loadToday, markActivityRead, todayItems, type HomeActivity } from '../lib/home'
import { requestJson } from '../lib/realApi'
import type { OfficeNodeDto } from '../lib/officeBridge'
import { useWorkspaceStore } from '../stores/workspace'

const emit = defineEmits<{ join: []; connect: [entryId: string]; open: [row: HomeActivity] }>()
const workspace = useWorkspaceStore()
const { locale } = useI18n()
const copy = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const scope = ref(activeChannelEntry.value?.id ?? '')
const selected = computed(() => joinedChannels.value.find((entry) => entry.id === scope.value) ?? joinedChannels.value[0])
const options = computed(() => joinedChannels.value.map((entry) => ({ value: entry.id, label: entry.name })))
const names = computed(() => new Map(joinedChannels.value.map((entry) => [entry.id, entry.name])))
const filters = computed(() => [
  { id: 'all', label: copy('全部', 'All') }, { id: 'unread', label: copy('未读', 'Unread') },
  { id: 'messages', label: copy('消息', 'Messages') }, { id: 'tasks', label: copy('任务', 'Tasks') },
  { id: 'approvals', label: copy('审批', 'Approvals') },
])
const filter = ref('all')
const icons = { mentions: AtSign, replies: MessageSquareReply, tasks: CheckSquare, approvals: ShieldCheck, messages: MessageSquare }
const activities = computed(() => todayItems.value.filter((row) => {
  if (filter.value === 'all') return true
  if (filter.value === 'unread') return row.unread > 0
  if (filter.value === 'messages') return !row.item || ['mentions', 'replies'].includes(row.item.category)
  return row.item?.category === filter.value
}))
const failed = computed(() => joinedChannels.value.filter((ch) => feeds.value[ch.id]?.error))
const formatter = computed(() => new Intl.DateTimeFormat(locale.value, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }))
const nodes = ref<OfficeNodeDto[]>([])
const nodeState = ref<'loading' | 'ready' | 'error'>('loading')
const online = computed(() => nodes.value.filter((n) => n.online && !n.paused))
const actionError = ref('')
const marking = ref('')
const revision = ref(0)
watch([() => channelScope(selected.value ?? null), revision], async (_, __, onCleanup) => {
  const entry = selected.value
  nodes.value = []
  if (!entry) return
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  nodeState.value = 'loading'
  try {
    const result = await requestJson<{ items: OfficeNodeDto[] }>('/api/v1/office-bridge/nodes', {
      baseUrl: entry.baseUrl, token: entry.accessToken, channelId: entry.channelId,
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(12_000)]),
    })
    if (controller.signal.aborted) return
    nodes.value = result.items ?? []
    nodeState.value = 'ready'
  } catch {
    if (!controller.signal.aborted) nodeState.value = 'error'
  }
}, { immediate: true })

function refresh() {
  revision.value++
  actionError.value = ''
  void loadToday()
}

async function openWorkspace(view: 'connect' | 'members' | 'work' | 'board' | 'automation' | 'canvas' | 'inbox') {
  const entry = selected.value
  if (!entry) return
  if (view === 'connect') return emit('connect', entry.id)
  if (!await workspace.enterWorkspace(entry.id) || workspace.activeSpaceId !== entry.id || workspace.mainView !== 'members') return
  if (view === 'inbox') await workspace.openActionInbox()
  else if (view === 'members') workspace.openChannelMembers()
  else if (view === 'work') workspace.openWorkCenter()
  else if (view === 'board') workspace.openChannelBoard()
  else if (view === 'automation') workspace.openAutomationView()
  else workspace.openCanvasView()
}

async function markRead(row: HomeActivity) {
  if (marking.value) return
  actionError.value = ''
  marking.value = row.key
  try {
    await markActivityRead(row)
  } catch {
    if (joinedChannels.value.some((ch) => channelScope(ch) === row.scope)) {
      actionError.value = copy('未能标为已读，请重试。', 'Could not mark as read. Try again.')
    }
  } finally {
    marking.value = ''
  }
}

watch(() => JSON.stringify(joinedChannels.value.map(channelScope)), () => {
  actionError.value = ''
  scope.value = selected.value?.id ?? ''
  void loadToday()
})
onMounted(loadToday)
</script>

<template>
  <div class="overview" data-testid="home-activity">
    <section class="activity">
      <header>
        <h2>{{ copy('工作动态', 'Activity') }}</h2>
        <button class="icon" :disabled="feedLoading" :aria-label="copy('刷新动态', 'Refresh activity')" @click="refresh"><RefreshCw :size="15" /></button>
      </header>
      <nav class="filters" :aria-label="copy('筛选动态', 'Filter activity')">
        <button v-for="option in filters" :key="option.id" :aria-pressed="filter === option.id" @click="filter = option.id">{{ option.label }}</button>
      </nav>
      <p v-if="actionError" role="alert">{{ actionError }}</p>
      <div v-for="ch in failed" :key="ch.id" class="problem" role="alert">
        <span>{{ ch.name }}: {{ feeds[ch.id]?.error === 'login' ? copy('请重新登录工作区', 'Sign in again') : copy('部分动态暂时不可用', 'Some activity is unavailable') }}</span>
        <button @click="feeds[ch.id]?.error === 'login' ? emit('join') : refresh()">{{ feeds[ch.id]?.error === 'login' ? copy('连接', 'Connect') : copy('重试', 'Retry') }}</button>
      </div>
      <p v-if="feedLoading && !activities.length" role="status">{{ copy('正在获取动态…', 'Loading activity…') }}</p>
      <div v-else-if="!activities.length && !failed.length" class="caught-up" data-testid="today-empty">
        <CheckSquare :size="27" />
        <strong>{{ !selected ? copy('从第一个工作区开始', 'Start with a workspace') : filter === 'all' ? copy('还没有工作动态', 'No activity yet') : copy('当前筛选下没有动态', 'No matching activity') }}</strong>
        <p>{{ copy('这里汇总各工作区的新消息、提及、任务和待审批事项。', 'Messages, mentions, tasks and approvals from your workspaces appear here.') }}</p>
        <button v-if="selected" class="link" @click="openWorkspace('members')">{{ copy('找人或 AI 伙伴聊聊', 'Start a conversation') }} <ChevronRight :size="14" /></button>
        <button v-else class="link" @click="emit('join')">{{ copy('新建或加入工作区', 'Create or join a workspace') }} <ChevronRight :size="14" /></button>
      </div>
      <article v-for="row in activities" :key="row.key" :class="{ unread: row.unread }" :data-testid="`today-item-${row.key}`">
        <button class="activity-link" :disabled="marking === row.key" @click="emit('open', row)">
          <span class="symbol"><component :is="icons[row.item?.category ?? 'messages']" :size="17" /></span>
          <span class="summary">
            <span class="source"><span>{{ names.get(row.entryId) }}<template v-if="row.item?.actor_name"> / {{ row.item.actor_name }}</template></span><time>{{ formatter.format(row.timestamp) }}</time></span>
            <strong>{{ row.title }}</strong>
            <span v-if="row.preview && row.preview !== row.title" class="preview">{{ row.preview }}</span>
          </span>
        </button>
        <button v-if="row.item && row.unread" class="icon" :disabled="!!marking" :aria-busy="marking === row.key" :title="copy('标为已读', 'Mark as read')" :aria-label="copy('标为已读', 'Mark as read')" @click="markRead(row)"><Check :size="16" /></button>
      </article>
    </section>
    <aside>
      <section class="context">
        <header><h3>{{ copy('工作区', 'Workspace') }}</h3><button class="icon" :aria-label="copy('新建或加入工作区', 'Create or join workspace')" @click="emit('join')"><Plus :size="16" /></button></header>
        <template v-if="selected">
          <UiSelectField v-if="options.length > 1" v-model="scope" :options="options" />
          <button v-else class="link" @click="openWorkspace('members')">{{ selected.name }} <ArrowUpRight :size="14" /></button>
          <p class="location"><Cloud v-if="selected.hostMode === 'official'" :size="14" /><Server v-else :size="14" />{{ selected.hostMode === 'official' ? copy('官方云', 'Official cloud') : copy('自部署', 'Self-hosted') }} / {{ selected.baseUrl || copy('当前站点', 'This site') }}</p>
          <button class="link" @click="openWorkspace('inbox')">{{ copy('查看完整收件箱', 'Open full inbox') }} <ChevronRight :size="14" /></button>
          <div class="actions">
            <button @click="openWorkspace('members')">{{ copy('成员与群聊', 'People & chats') }}</button>
            <button @click="openWorkspace('work')">{{ copy('项目与任务', 'Projects & tasks') }}</button>
            <button @click="openWorkspace('board')">{{ copy('执行看板', 'Agent board') }}</button>
            <button @click="openWorkspace('canvas')">{{ copy('协作画布', 'Canvas') }}</button>
          </div>
        </template>
        <p>{{ officialAccount ? copy('官方账号管理好友和跨服私信。工作区消息与文件保存在各自的服务器。', 'Friends and DMs use your official account. Workspace messages and files stay on their own servers.') : copy('你正在使用工作区账号。聊天和文件保存在此工作区。', 'You are signed in to a workspace. Its server stores your chats and files.') }}</p>
      </section>
      <section v-if="selected" class="context worker">
        <header><h3><Bot :size="17" /> TinadecOffice</h3><button class="icon" :aria-label="copy('刷新节点', 'Refresh workers')" @click="revision++"><RefreshCw :size="14" /></button></header>
        <p v-if="nodeState === 'loading'" role="status">{{ copy('正在查询节点…', 'Checking workers…') }}</p>
        <p v-else-if="nodeState === 'error'" role="alert">{{ copy('无法获取节点状态', 'Worker status unavailable') }}</p>
        <template v-else>
          <p v-if="!nodes.length">{{ copy('连接运行 TinadecOffice 的电脑作为 Worker，在会话中派发任务，结果回到原讨论。', 'Connect a computer running TinadecOffice as a worker. Dispatch from chat and get results in the same thread.') }}</p>
          <button v-for="node in nodes" :key="node.node_id" class="node" @click="openWorkspace('automation')"><span>{{ node.node_name }}</span><small :class="{ live: node.online && !node.paused }">{{ node.paused ? copy('已暂停', 'Paused') : node.online ? copy('在线', 'Online') : copy('离线', 'Offline') }}</small></button>
          <button class="link" @click="openWorkspace('connect')">{{ online.length ? copy('新建 AI 伙伴', 'Create companion') : copy('连接 TinadecOffice', 'Connect TinadecOffice') }}<ChevronRight :size="14" /></button>
        </template>
      </section>
    </aside>
  </div>
</template>

<style scoped>
.overview { display: grid; grid-template-columns: minmax(0, 1fr) minmax(236px, 29%); gap: clamp(16px, 3cqw, 38px); width: 100%; max-width: 1160px; margin: 4px auto; align-items: start; color: var(--text-primary); }
.activity, aside, .context { min-width: 0; }
header, h3, .location, .link, .node, .source, .problem { display: flex; gap: 8px; align-items: center; }
header, .source, .node, .problem { justify-content: space-between; }
h2, h3, p { margin: 0; }
h2 { font-size: 19px; font-weight: 620; }
h3 { font-size: 14px; }
button { border: 0; background: transparent; color: inherit; font: inherit; cursor: pointer; padding: 0; text-align: left; }
button:disabled { opacity: .5; cursor: default; }
.icon, .symbol { width: 30px; height: 30px; display: grid; place-items: center; color: var(--text-muted); border-radius: 8px; flex: none; }
.icon:hover, .node:hover, .actions button:hover, article:hover { background: var(--surface-hover); color: var(--text-primary); }
.filters, .actions { display: flex; flex-wrap: wrap; gap: 4px; }
.filters { margin: 10px 0; }
.filters button, .actions button, .problem button { font-size: 12px; padding: 6px 9px; color: var(--text-secondary); border-radius: 7px; }
.filters button[aria-pressed=true], .filters button:hover, .unread .symbol { background: color-mix(in srgb, var(--accent-primary) 10%, transparent); color: var(--accent-primary); }
article { border-top: 1px solid var(--border-card); display: flex; align-items: center; padding-right: 6px; }
.activity-link { display: flex; gap: 10px; align-items: flex-start; flex: 1; min-width: 0; padding: 14px 6px; }
.symbol { background: var(--surface-section); }
.summary { display: grid; flex: 1; min-width: 0; gap: 4px; }
.summary strong, .source span, .preview { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.source, time, small { font-size: 11.5px; color: var(--text-muted); }
time, small, svg { flex: none; }
.summary strong { font-size: 14px; font-weight: 500; }
.unread strong { font-weight: 650; }
.unread .source span::before { display: inline-block; content: ''; width: 6px; height: 6px; background: var(--accent-primary); margin-right: 6px; vertical-align: 1px; border-radius: 50%; }
.preview, p, .node, .problem { color: var(--text-secondary); font-size: 12.5px; line-height: 1.6; overflow-wrap: anywhere; }
.problem { background: var(--surface-section); border-radius: 8px; padding: 6px 10px; margin: 6px 0; }
.problem button { flex: none; }
.caught-up { display: grid; justify-items: center; gap: 10px; padding: 52px 18px; text-align: center; color: var(--text-muted); font-size: 14px; }
.caught-up strong { color: var(--text-primary); }
aside, .context { display: grid; gap: 14px; }
.context { gap: 10px; border: 1px solid var(--border-card); background: var(--surface-raised); padding: 12px 14px 16px; border-radius: 12px; }
.actions { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
.actions button { background: var(--surface-section); padding: 8px; text-align: center; }
.location { font-size: 11.5px; color: var(--text-muted); }
.link { font-size: 13px; font-weight: 550; color: var(--accent-primary); overflow-wrap: anywhere; }
.link:hover { text-decoration: underline; }
.live { color: var(--accent-success, #168557); }
@container (max-width: 670px) { .overview { grid-template-columns: minmax(0, 1fr); } .caught-up { padding: 20px 0; } .filters button { padding: 6px 7px; } }
</style>
