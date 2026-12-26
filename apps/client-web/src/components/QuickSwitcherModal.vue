<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Bot,
  CornerDownLeft,
  Hash,
  House,
  Inbox,
  Layers,
  LayoutGrid,
  MessageSquare,
  PanelLeft,
  PanelRight,
  Pin,
  Search,
  Settings,
  Users,
  X,
} from '@lucide/vue'
import { useShellLayout } from '../composables/useShellLayout'
import { conversationUnreadCount, formatBadgeCount } from '../lib/chrome'
import {
  filterQuickSwitcherItems,
  type QuickSwitcherCategory,
  type QuickSwitcherItem,
} from '../lib/quickSwitcher'
import { useWorkspaceStore } from '../stores/workspace'

const emit = defineEmits<{
  (event: 'open-settings'): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const shell = useShellLayout()

const query = ref('')
const activeIndex = ref(0)
const dmError = ref('')
const openingAgent = ref(false)
const inputRef = ref<HTMLInputElement | null>(null)
const listRef = ref<HTMLElement | null>(null)

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
function copy(zh: string, en: string): string {
  return isZh.value ? zh : en
}

const spaceNameMap = computed(() => {
  const map = new Map<string, string>()
  for (const s of workspace.spaces) {
    map.set(s.id, s.kind === 'home' ? copy('主页', 'Home') : s.name)
  }
  return map
})

const allItems = computed<QuickSwitcherItem[]>(() => {
  const items: QuickSwitcherItem[] = []

  // Conversations (channels, groups, DMs)
  for (const conv of workspace.conversations) {
    const spaceName = spaceNameMap.value.get(conv.channel_id) ?? conv.channel_id
    items.push({
      id: `conv:${conv.id}`,
      category: 'conversation',
      title: conv.title,
      subtitle: `${spaceName}${conv.last_preview_text ? `，${conv.last_preview_text}` : ''}`,
      keywords: [spaceName, conv.kind, conv.id, conv.pinned ? 'pinned 置顶' : ''],
      unread: conversationUnreadCount(conv),
      mentions: Math.max(0, conv.mention_unread ?? 0),
      pinned: conv.pinned,
      kind: conv.kind,
      spaceId: conv.channel_id,
      convId: conv.id,
    })
  }

  // Spaces
  for (const space of workspace.spaces) {
    if (space.kind === 'home') continue
    items.push({
      id: `space:${space.id}`,
      category: 'space',
      title: space.name,
      subtitle: copy('工作空间', 'Workspace space'),
      keywords: ['space', 'channel', '空间', '频道', space.id],
      spaceId: space.id,
    })
  }

  // Agents
  for (const candidate of workspace.chatAgents) {
    if (!candidate.sync_enabled) continue
    const kind = 'member_kind' in candidate ? candidate.member_kind : 'companion'
    const id = candidate.companion_id
    items.push({
      id: `${kind}:${id}`,
      category: 'agent',
      title: candidate.name,
      subtitle: `${kind === 'agent' ? 'Worker' : 'Office'} · @${id}`,
      keywords: ['agent', 'bot', 'ai', '智能体', id],
      agent: { kind, id },
    })
  }

  // Navigation & shell actions
  items.push(
    {
      id: 'nav:home',
      category: 'navigation',
      title: copy('主页 (今日 / 好友 / 发现)', 'Home (Today / Friends / Discover)'),
      subtitle: copy('切换到主页视图', 'Switch to Home'),
      keywords: ['home', 'today', 'friends', '主页', '好友'],
      action: 'home',
    },
    {
      id: 'nav:inbox',
      category: 'navigation',
      title: copy('待我处理 (收件箱)', 'Action Inbox'),
      subtitle: copy('@提及、话题回复、待审批与我的任务', 'Mentions, replies, approvals & tasks'),
      keywords: ['inbox', 'mention', 'approval', 'todo', '待我处理', '收件箱', '审批'],
      action: 'inbox',
    },
    {
      id: 'nav:members',
      category: 'navigation',
      title: copy('频道成员与伙伴目录', 'Channel Members & Companions'),
      subtitle: copy('查看成员、AI 伙伴与邀请链接', 'Members, AI companions & invites'),
      keywords: ['members', 'directory', 'people', '成员', '通讯录', '伙伴'],
      action: 'members',
    },
    {
      id: 'nav:work',
      category: 'navigation',
      title: copy('工作中心', 'Work Center'),
      subtitle: copy('看板、甘特图与任务表', 'Kanban, Gantt & work items'),
      keywords: ['work', 'kanban', 'gantt', 'task', '工作中心', '看板'],
      action: 'work',
    },
    {
      id: 'nav:settings',
      category: 'navigation',
      title: copy('打开设置', 'Open Settings'),
      subtitle: copy('外观、材质、通知、聊天偏好', 'Appearance, material, chat defaults'),
      keywords: ['settings', 'preferences', 'theme', 'material', '设置', '主题', '材质'],
      action: 'settings',
    },
    {
      id: 'nav:toggle-left',
      category: 'navigation',
      title: shell.leftCollapsed.value
        ? copy('展开会话列表', 'Show conversation list')
        : copy('收起会话列表', 'Hide conversation list'),
      subtitle: 'Ctrl+\\',
      keywords: ['sidebar', 'conv', 'collapse', '收起', '展开', '侧边栏'],
      action: 'toggle-left',
    },
    {
      id: 'nav:toggle-right',
      category: 'navigation',
      title: shell.rightCollapsed.value
        ? copy('展开详情面板', 'Show inspector drawer')
        : copy('收起详情面板', 'Hide inspector drawer'),
      subtitle: 'Ctrl+.',
      keywords: ['inspector', 'drawer', 'collapse', '详情', '面板'],
      action: 'toggle-right',
    },
  )

  return items
})

const filteredItems = computed(() => filterQuickSwitcherItems(allItems.value, query.value))

interface GroupedSection {
  category: QuickSwitcherCategory
  label: string
  items: Array<{ item: QuickSwitcherItem; flatIndex: number }>
}

function categoryLabel(cat: QuickSwitcherCategory): string {
  switch (cat) {
    case 'conversation':
      return copy('会话', 'Conversations')
    case 'space':
      return copy('空间', 'Spaces')
    case 'agent':
      return copy('智能体', 'Agents')
    case 'navigation':
      return copy('快捷导航', 'Quick Navigation')
  }
}

const groupedSections = computed<GroupedSection[]>(() => {
  const order: QuickSwitcherCategory[] = ['conversation', 'space', 'agent', 'navigation']
  const buckets = new Map<QuickSwitcherCategory, Array<{ item: QuickSwitcherItem; flatIndex: number }>>()
  filteredItems.value.forEach((item, flatIndex) => {
    const list = buckets.get(item.category) ?? []
    list.push({ item, flatIndex })
    buckets.set(item.category, list)
  })
  const result: GroupedSection[] = []
  for (const cat of order) {
    const entries = buckets.get(cat)
    if (entries && entries.length > 0) {
      result.push({ category: cat, label: categoryLabel(cat), items: entries })
    }
  }
  return result
})

const orderedFlatItems = computed(() =>
  groupedSections.value.flatMap((section) => section.items.map((entry) => entry.item)),
)

watch(
  () => shell.quickSwitcherOpen.value,
  (open) => {
    if (open) {
      query.value = ''
      activeIndex.value = 0
      dmError.value = ''
      void nextTick(() => {
        inputRef.value?.focus()
        inputRef.value?.select()
      })
    }
  },
)

watch(orderedFlatItems, (items) => {
  if (activeIndex.value >= items.length) {
    activeIndex.value = Math.max(0, items.length - 1)
  }
})

function scrollActiveIntoView(): void {
  void nextTick(() => {
    const el = listRef.value?.querySelector<HTMLElement>('[data-active="true"]')
    el?.scrollIntoView({ block: 'nearest' })
  })
}

async function selectItem(item: QuickSwitcherItem): Promise<void> {
  if (openingAgent.value) return
  if (item.category === 'agent' && item.agent) {
    openingAgent.value = true
    dmError.value = ''
    try {
      await workspace.openAgentDm(item.agent)
      shell.closeQuickSwitcher()
    } catch (err) {
      if (!(err instanceof DOMException && err.name === 'AbortError')) dmError.value = err instanceof Error ? err.message : String(err)
    } finally {
      openingAgent.value = false
    }
    return
  }
  shell.closeQuickSwitcher()
  if (item.category === 'conversation' && item.convId) {
    if (item.spaceId && workspace.activeSpaceId !== item.spaceId) {
      workspace.activeSpaceId = item.spaceId
    }
    workspace.selectConversation(item.convId)
    return
  }
  if (item.category === 'space' && item.spaceId) {
    workspace.selectSpace(item.spaceId)
    return
  }
  switch (item.action) {
    case 'home':
      workspace.selectSpace('home')
      break
    case 'inbox':
      workspace.openActionInbox()
      break
    case 'members':
      workspace.openChannelMembers()
      break
    case 'work':
      workspace.openWorkCenter()
      break
    case 'settings':
      emit('open-settings')
      break
    case 'toggle-left':
      shell.toggleLeftPanel()
      break
    case 'toggle-right':
      shell.toggleRightPanel()
      break
  }
}

function onInputKeydown(event: KeyboardEvent): void {
  const total = orderedFlatItems.value.length
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    if (total > 0) {
      activeIndex.value = (activeIndex.value + 1) % total
      scrollActiveIntoView()
    }
    return
  }
  if (event.key === 'ArrowUp') {
    event.preventDefault()
    if (total > 0) {
      activeIndex.value = (activeIndex.value - 1 + total) % total
      scrollActiveIntoView()
    }
    return
  }
  if (event.key === 'Enter') {
    event.preventDefault()
    const target = orderedFlatItems.value[activeIndex.value]
    if (target) selectItem(target)
    return
  }
  if (event.key === 'Escape') {
    event.preventDefault()
    shell.closeQuickSwitcher()
  }
}

function indexOfItem(item: QuickSwitcherItem): number {
  return orderedFlatItems.value.findIndex((entry) => entry.id === item.id)
}
</script>

<template>
  <Teleport to="body">
    <Transition name="quick-switcher">
      <div
        v-if="shell.quickSwitcherOpen.value"
        class="quick-switcher-backdrop"
        data-testid="quick-switcher-backdrop"
        @click.self="shell.closeQuickSwitcher"
      >
        <div
          class="quick-switcher-card"
          role="dialog"
          aria-modal="true"
          :aria-label="copy('快速切换', 'Quick Switcher')"
          data-testid="quick-switcher-modal"
        >
          <div class="quick-switcher-search-row">
            <Search :size="15" class="quick-switcher-search-icon" aria-hidden="true" />
            <input
              ref="inputRef"
              v-model="query"
              type="text"
              class="quick-switcher-input"
              data-testid="quick-switcher-input"
              :placeholder="copy('跳转到空间、会话、智能体、工作中心或设置…', 'Jump to spaces, conversations, agents, work center, or settings…')"
              @keydown="onInputKeydown"
            />
            <button
              v-if="query"
              type="button"
              class="quick-switcher-clear"
              :aria-label="copy('清除', 'Clear')"
              @click="query = ''"
            >
              <X :size="13" aria-hidden="true" />
            </button>
          </div>

          <p v-if="dmError" role="alert">{{ dmError }}</p>
          <div ref="listRef" class="quick-switcher-list" role="listbox">
            <template v-if="groupedSections.length > 0">
              <div
                v-for="section in groupedSections"
                :key="section.category"
                class="quick-switcher-group"
              >
                <div class="quick-switcher-group-label">{{ section.label }}</div>
                <button
                  v-for="entry in section.items"
                  :key="entry.item.id"
                  type="button"
                  role="option"
                  class="quick-switcher-item"
                  :class="{ 'is-active': indexOfItem(entry.item) === activeIndex }"
                  :data-active="indexOfItem(entry.item) === activeIndex ? 'true' : 'false'"
                  :aria-selected="indexOfItem(entry.item) === activeIndex"
                  :data-testid="`quick-switcher-item-${entry.item.id}`"
                  @mouseenter="activeIndex = indexOfItem(entry.item)"
                  @click="selectItem(entry.item)"
                >
                  <span class="quick-switcher-item-icon" aria-hidden="true">
                    <Hash v-if="entry.item.kind === 'announcement'" :size="14" />
                    <Bot v-else-if="entry.item.category === 'agent' || entry.item.kind === 'agent_dm'" :size="14" />
                    <Users v-else-if="entry.item.kind === 'group'" :size="14" />
                    <MessageSquare v-else-if="entry.item.category === 'conversation'" :size="14" />
                    <Layers v-else-if="entry.item.category === 'space'" :size="14" />
                    <House v-else-if="entry.item.action === 'home'" :size="14" />
                    <Inbox v-else-if="entry.item.action === 'inbox'" :size="14" />
                    <Users v-else-if="entry.item.action === 'members'" :size="14" />
                    <LayoutGrid v-else-if="entry.item.action === 'work'" :size="14" />
                    <Settings v-else-if="entry.item.action === 'settings'" :size="14" />
                    <PanelLeft v-else-if="entry.item.action === 'toggle-left'" :size="14" />
                    <PanelRight v-else :size="14" />
                  </span>

                  <span class="quick-switcher-item-copy">
                    <span class="quick-switcher-item-title">
                      <span class="quick-switcher-item-title-text">{{ entry.item.title }}</span>
                      <Pin v-if="entry.item.pinned" :size="11" class="quick-switcher-pin" aria-hidden="true" />
                    </span>
                    <span v-if="entry.item.subtitle" class="quick-switcher-item-sub">
                      {{ entry.item.subtitle }}
                    </span>
                  </span>

                  <span
                    v-if="(entry.item.mentions ?? 0) > 0"
                    class="quick-switcher-badge quick-switcher-badge--mention"
                  >
                    @{{ formatBadgeCount(entry.item.mentions ?? 0) }}
                  </span>
                  <span
                    v-else-if="(entry.item.unread ?? 0) > 0"
                    class="quick-switcher-badge"
                  >
                    {{ formatBadgeCount(entry.item.unread ?? 0) }}
                  </span>
                  <CornerDownLeft
                    v-else-if="indexOfItem(entry.item) === activeIndex"
                    :size="12"
                    class="quick-switcher-enter-icon"
                    aria-hidden="true"
                  />
                </button>
              </div>
            </template>

            <div v-else class="quick-switcher-empty" data-testid="quick-switcher-empty">
              {{ copy('没有匹配的结果', 'No matching destinations') }}
            </div>
          </div>

          <footer class="quick-switcher-footer">
            <span class="quick-switcher-hint">
              <kbd>↑</kbd><kbd>↓</kbd> {{ copy('选择', 'Navigate') }}
            </span>
            <span class="quick-switcher-hint">
              <kbd>Enter</kbd> {{ copy('跳转', 'Jump') }}
            </span>
            <span class="quick-switcher-hint">
              <kbd>Esc</kbd> {{ copy('关闭', 'Close') }}
            </span>
          </footer>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.quick-switcher-backdrop {
  position: fixed;
  inset: 0;
  z-index: 90;
  display: flex;
  align-items: flex-start;
  justify-content: center;
  padding: min(14vh, 110px) 16px 24px;
  background: color-mix(in srgb, #000000 34%, transparent);
  backdrop-filter: blur(4px);
  -webkit-backdrop-filter: blur(4px);
}

.quick-switcher-card {
  width: min(560px, 100%);
  max-height: min(520px, 72vh);
  display: flex;
  flex-direction: column;
  border-radius: 14px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  overflow: hidden;
}

.quick-switcher-search-row {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--border-muted);
}

.quick-switcher-search-icon {
  flex: none;
  color: var(--text-muted);
}

.quick-switcher-input {
  flex: 1 1 auto;
  min-width: 0;
  border: 0;
  outline: none;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 13.5px;
}

.quick-switcher-input::placeholder {
  color: var(--text-muted);
}

.quick-switcher-clear {
  flex: none;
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

.quick-switcher-clear:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.quick-switcher-esc-hint {
  flex: none;
  padding: 2px 6px;
  border-radius: 5px;
  border: 1px solid var(--border-muted);
  background: var(--surface-section);
  color: var(--text-muted);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 10.5px;
  line-height: 1.3;
}

.quick-switcher-list {
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  padding: 8px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.quick-switcher-group {
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.quick-switcher-group-label {
  padding: 4px 8px 3px;
  font-size: 10.5px;
  font-weight: 600;
  letter-spacing: 0.03em;
  text-transform: uppercase;
  color: var(--text-muted);
}

.quick-switcher-item {
  flex: 0 0 auto;
  flex-shrink: 0;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 10px;
  width: 100%;
  padding: 7px 10px;
  border: 1px solid transparent;
  border-radius: 9px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  text-align: left;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.quick-switcher-item.is-active {
  background: var(--surface-selected);
  border-color: var(--border-card);
}

.quick-switcher-item-icon {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  border-radius: 7px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  color: var(--text-secondary);
}

.quick-switcher-item.is-active .quick-switcher-item-icon {
  color: var(--accent-primary);
  border-color: color-mix(in srgb, var(--accent-primary) 28%, var(--border-card));
}

.quick-switcher-item-copy {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.quick-switcher-item-title {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-primary);
}

.quick-switcher-item-title-text {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.quick-switcher-pin {
  flex: none;
  color: var(--text-muted);
}

.quick-switcher-item-sub {
  font-size: 11.5px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.quick-switcher-badge {
  flex: none;
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--bg-primary-button, var(--accent-primary));
  color: var(--text-on-primary, #ffffff);
  font-size: 10.5px;
  font-weight: 600;
  line-height: 18px;
  text-align: center;
}

.quick-switcher-badge--mention {
  background: var(--accent-danger);
  color: #ffffff;
}

.quick-switcher-enter-icon {
  flex: none;
  color: var(--text-muted);
}

.quick-switcher-empty {
  padding: 28px 16px;
  text-align: center;
  font-size: 12.5px;
  color: var(--text-muted);
}

.quick-switcher-footer {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 14px;
  padding: 8px 14px;
  border-top: 1px solid var(--border-muted);
  background: color-mix(in srgb, var(--bg-secondary, #fafafa) 92%, transparent);
  font-size: 11px;
  color: var(--text-muted);
}

.quick-switcher-hint {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  white-space: nowrap;
}

.quick-switcher-hint kbd {
  padding: 1px 5px;
  border-radius: 4px;
  border: 1px solid var(--border-muted);
  background: var(--surface-raised);
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 10px;
}
</style>
