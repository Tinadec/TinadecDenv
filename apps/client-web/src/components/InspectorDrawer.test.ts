import * as Vue from 'vue'
import { createRenderer, defineComponent, h, nextTick, reactive, ref, type Component, type Ref } from 'vue'
import { compileScript, compileTemplate, parse } from 'vue/compiler-sfc'
import ts from 'typescript'
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

interface HostNode {
  tag: string
  props: Record<string, unknown>
  children: HostNode[]
  parent: HostNode | null
  text: string
}

function createHostNode(tag: string, text = ''): HostNode {
  return { tag, props: {}, children: [], parent: null, text }
}

function insertNode(child: HostNode, parent: HostNode, anchor: HostNode | null): void {
  if (child.parent) removeNode(child)
  child.parent = parent
  const index = anchor ? parent.children.indexOf(anchor) : -1
  if (index >= 0) parent.children.splice(index, 0, child)
  else parent.children.push(child)
}

function removeNode(child: HostNode): void {
  const parent = child.parent
  if (!parent) return
  const index = parent.children.indexOf(child)
  if (index >= 0) parent.children.splice(index, 1)
  child.parent = null
}

const renderer = createRenderer<HostNode, HostNode>({
  patchProp(el, key, _prev, next) {
    el.props[key] = next
  },
  insert(el, parent, anchor) {
    insertNode(el, parent, anchor ?? null)
  },
  remove(el) {
    removeNode(el)
  },
  createElement(type) {
    return createHostNode(String(type))
  },
  createText(text) {
    return createHostNode('#text', text)
  },
  createComment(text) {
    return createHostNode('#comment', text)
  },
  setText(node, text) {
    node.text = text
  },
  setElementText(node, text) {
    node.children = []
    const child = createHostNode('#text', text)
    child.parent = node
    node.children.push(child)
  },
  parentNode(node) {
    return node.parent
  },
  nextSibling(node) {
    const parent = node.parent
    if (!parent) return null
    const index = parent.children.indexOf(node)
    return parent.children[index + 1] ?? null
  },
  setScopeId() {},
  insertStaticContent(content, parent, anchor): [HostNode, HostNode] {
    const node = createHostNode('#static', content)
    insertNode(node, parent, anchor ?? null)
    return [node, node]
  },
})

function walk(node: HostNode, visit: (node: HostNode) => void): void {
  visit(node)
  for (const child of [...node.children]) walk(child, visit)
}

function queryByTestId(root: HostNode, id: string): HostNode | null {
  let found: HostNode | null = null
  walk(root, (node) => {
    if (!found && node.props['data-testid'] === id) found = node
  })
  return found
}

function byTestId(root: HostNode, id: string): HostNode {
  const node = queryByTestId(root, id)
  if (!node) throw new Error(`Missing data-testid="${id}"`)
  return node
}

function collectText(node: HostNode): string {
  if (node.tag === '#text' || node.tag === '#static') return node.text
  return node.children.map(collectText).join('')
}

function findAll(root: HostNode, predicate: (node: HostNode) => boolean): HostNode[] {
  const out: HostNode[] = []
  walk(root, (node) => {
    if (predicate(node)) out.push(node)
  })
  return out
}

function invokeHandlers(node: HostNode, key: string, event: Record<string, unknown>): void {
  const invoke = (handler: unknown): void => {
    if (typeof handler !== 'function') throw new Error(`Missing ${key}`)
    // Vue handlers are plain functions after typeof narrowing.
    Reflect.apply(handler, node, [event])
  }
  const handler = node.props[key]
  if (Array.isArray(handler)) handler.forEach(invoke)
  else invoke(handler)
}

function clickNode(node: HostNode): void {
  invokeHandlers(node, 'onClick', {
    target: node,
    currentTarget: node,
    preventDefault: () => {},
    stopPropagation: () => {},
  })
}

async function typeIntoInput(node: HostNode, value: string): Promise<void> {
  invokeHandlers(node, 'onInput', { target: { value }, currentTarget: node })
  await nextTick()
}

async function selectValue(node: HostNode, value: string): Promise<void> {
  invokeHandlers(node, 'onChange', { target: { value }, currentTarget: node })
  await nextTick()
}

async function flushUi(): Promise<void> {
  await Promise.resolve()
  await nextTick()
  await Promise.resolve()
  await nextTick()
}

function stubComponent(name: string): Component {
  return defineComponent({
    name,
    inheritAttrs: false,
    setup(_props, { attrs, slots }) {
      return () => h('div', { ...attrs, 'data-stub': name }, slots.default?.())
    },
  })
}

const IconStub = defineComponent({
  name: 'IconStub',
  setup() {
    return () => h('i')
  },
})

const UiButtonStub = defineComponent({
  name: 'UiButton',
  inheritAttrs: false,
  setup(_props, { attrs, slots }) {
    return () => h('button', { ...attrs, type: 'button' }, slots.default?.())
  },
})

const UiInputStub = defineComponent({
  name: 'UiInput',
  inheritAttrs: false,
  props: { modelValue: { type: String, default: '' } },
  emits: ['update:modelValue'],
  setup(props, { attrs, emit }) {
    return () => h('input', {
      ...attrs,
      value: props.modelValue,
      onInput: (event: { target?: { value?: string } }) => {
        emit('update:modelValue', String(event?.target?.value ?? ''))
      },
    })
  },
})

const UiSelectFieldStub = defineComponent({
  name: 'UiSelectField',
  inheritAttrs: false,
  props: {
    modelValue: { type: String, default: '' },
    options: { type: Array, default: () => [] },
  },
  emits: ['update:modelValue'],
  setup(props, { attrs, emit }) {
    return () => h('div', {
      ...attrs,
      'data-value': props.modelValue,
      onChange: (event: { target?: { value?: string } }) => {
        emit('update:modelValue', String(event?.target?.value ?? ''))
      },
    })
  },
})

const UiTabsStub = defineComponent({
  name: 'UiTabs',
  inheritAttrs: false,
  props: { modelValue: { type: String, default: 'info' } },
  emits: ['update:modelValue'],
  setup(props, { attrs, slots, emit }) {
    return () => h('div', { ...attrs }, slots.default?.({
      activeTab: props.modelValue,
      setTab: (tab: string) => emit('update:modelValue', tab),
    }))
  },
})

const UiBadgeStub = defineComponent({
  name: 'UiBadge',
  inheritAttrs: false,
  setup(_props, { attrs, slots }) {
    return () => h('span', { ...attrs }, slots.default?.())
  },
})

const UiResizeHandleStub = defineComponent({
  name: 'UiResizeHandle',
  inheritAttrs: false,
  setup(_props, { attrs }) {
    return () => h('div', { ...attrs })
  },
})

const AvatarUrlEditorStub = defineComponent({
  name: 'AvatarUrlEditor',
  inheritAttrs: false,
  props: {
    id: { type: String, default: '' },
    name: { type: String, default: '' },
    avatarUrl: { type: String, default: '' },
    kind: { type: String, default: '' },
    rounded: { type: String, default: '' },
    size: { type: Number, default: 0 },
    busy: { type: Boolean, default: false },
    error: { type: String, default: '' },
  },
  emits: ['save-url', 'upload-file'],
  setup(props, { attrs, emit }) {
    const draft = ref('')
    return () => h('div', {
      ...attrs,
      'data-testid': 'stub-avatar-editor',
      'data-avatar-url': props.avatarUrl,
      'data-busy': String(props.busy),
      'data-error': props.error,
    }, [
      h('input', {
        'data-testid': 'stub-avatar-input',
        value: draft.value,
        onInput: (event: { target?: { value?: string } }) => {
          draft.value = String(event?.target?.value ?? '')
        },
      }),
      h('button', {
        'data-testid': 'stub-avatar-save',
        type: 'button',
        onClick: () => emit('save-url', draft.value),
      }),
      h('button', {
        'data-testid': 'stub-avatar-clear',
        type: 'button',
        onClick: () => {
          draft.value = ''
          emit('save-url', '')
        },
      }),
    ])
  },
})

const readonlyRef = ref(false)
let activeWorkspace: WorkspaceState
let activeShell: ShellMock

const iconNames = [
  'AlertCircle',
  'ArrowUpRight',
  'Bot',
  'Check',
  'ChevronRight',
  'Hash',
  'Info',
  'ListTodo',
  'MessageSquare',
  'PanelRight',
  'RotateCcw',
  'Shield',
  'SlidersHorizontal',
  'Trash2',
  'UserPlus',
]
const iconStubs: Record<string, unknown> = {}
for (const name of iconNames) iconStubs[name] = IconStub

const stubImports: Record<string, Record<string, unknown>> = {
  vue: { ...Vue },
  'vue-i18n': {
    useI18n: () => ({
      t: (key: string) => key,
      locale: ref('zh-CN'),
    }),
  },
  '@lucide/vue': iconStubs,
  '@denv/tinadec-ui/ui': {
    UiBadge: UiBadgeStub,
    UiButton: UiButtonStub,
    UiInput: UiInputStub,
    UiResizeHandle: UiResizeHandleStub,
    UiSelectField: UiSelectFieldStub,
    UiTabs: UiTabsStub,
  },
  '../composables/useShellLayout': {
    SHELL_RIGHT_DEFAULT_WIDTH: 300,
    SHELL_RIGHT_MAX_WIDTH: 560,
    SHELL_RIGHT_MIN_WIDTH: 260,
    useShellLayout: () => activeShell,
  },
  '../lib/businessCard': { openBusinessCard: () => {} },
  '../lib/labels': {
    formatWorkPriorityLabel: (value: unknown) => String(value ?? ''),
    formatWorkStatusLabel: (value: unknown) => String(value ?? ''),
  },
  '../lib/officeBridge': { syncedCompanions: ref([]) },
  '../lib/perm': { readonly: readonlyRef },
  '../lib/prefs': {
    usePrefs: () => ({ prefs: ref({ sendOnEnter: true, topicReplyAlsoBroadcast: false }) }),
  },
  '../lib/realApi': {},
  '../lib/rtcClient': {
    activeRtcCall: ref(null),
    joinRtcCall: async () => {},
    openMeetingNoteById: async () => {},
  },
  '../lib/userProfile': {
    useUserProfile: () => ({ userProfile: ref({ displayName: 'Me' }) }),
  },
  '../lib/work': {
    workItems: ref([]),
    loadWorkViews: async () => [],
  },
  '../stores/workspace': {
    useWorkspaceStore: () => activeWorkspace,
  },
  './AgentPermPanel.vue': { default: stubComponent('AgentPermPanel') },
  './GroupP1Controls.vue': { default: stubComponent('GroupP1Controls') },
  './settings/AvatarUrlEditor.vue': { default: AvatarUrlEditorStub },
  './SemanticCard.vue': { default: stubComponent('SemanticCard') },
  './AgentDispatchStatus.vue': { default: stubComponent('AgentDispatchStatus') },
  './WorkItemDetailPanel.vue': { default: stubComponent('WorkItemDetailPanel') },
  '@denv/chat-kit': {
    DenvAvatar: stubComponent('DenvAvatar'),
    DenvTopicPanel: stubComponent('DenvTopicPanel'),
    stripMarkdownPreview: (value: unknown) => typeof value === 'string' ? value : '',
  },
}

function transpileSource(code: string, filename: string): string {
  const output = ts.transpileModule(code, {
    fileName: filename,
    compilerOptions: {
      target: ts.ScriptTarget.ES2022,
      module: ts.ModuleKind.ESNext,
      jsx: ts.JsxEmit.Preserve,
      isolatedModules: true,
    },
  })
  return output.outputText
}

function rewriteImports(code: string): string {
  return code.replace(
    /import\s+(?:type\s+)?([^'";]+?)\s+from\s+['"]([^'"]+)['"]\s*;?/g,
    (_full: string, clauseRaw: string, specifier: string) => {
      const clause = clauseRaw.trim()
      if (!clause || clause.startsWith('type ')) return ''
      const lines: string[] = []
      const brace = clause.indexOf('{')
      let named = ''
      let head = clause
      if (brace >= 0) {
        head = clause.slice(0, brace).replace(/,\s*$/, '').trim()
        const closing = clause.lastIndexOf('}')
        named = clause.slice(brace + 1, closing)
      }
      if (head) {
        if (head.startsWith('* as ')) {
          lines.push(`const ${head.slice(5).trim()} = __imports[${JSON.stringify(specifier)}];`)
        } else {
          lines.push(`const ${head} = __imports[${JSON.stringify(specifier)}].default;`)
        }
      }
      if (named.trim()) {
        const specs = named.split(',').map((part) => part.trim()).filter(Boolean).map((part) => {
          const alias = part.match(/^([A-Za-z_$][\w$]*)\s+as\s+([A-Za-z_$][\w$]*)$/)
          return alias ? `${alias[1]}: ${alias[2]}` : part
        })
        if (specs.length) lines.push(`const { ${specs.join(', ')} } = __imports[${JSON.stringify(specifier)}];`)
      }
      return lines.join('\n')
    },
  )
}

function buildInspectorDrawerComponent(): Component {
  const filename = path.resolve(import.meta.dirname, 'InspectorDrawer.vue')
  const source = readFileSync(filename, 'utf8')
  const { descriptor, errors } = parse(source, { filename })
  if (errors.length) throw new Error(`SFC parse failed: ${errors.map(String).join('; ')}`)
  if (!descriptor.template) throw new Error('InspectorDrawer.vue has no template')
  const script = compileScript(descriptor, { id: 'inspector-drawer-test' })
  const template = compileTemplate({
    source: descriptor.template.content,
    filename,
    id: 'inspector-drawer-test',
    compilerOptions: { bindingMetadata: script.bindings, mode: 'module' },
  })
  if (template.errors.length) throw new Error(`Template compile failed: ${template.errors.map(String).join('; ')}`)

  const scriptCode = rewriteImports(transpileSource(script.content, `${filename}.ts`))
    .replace(/export\s+default\s+/, 'const __inspectorComponent = ')
  const templateCode = rewriteImports(transpileSource(template.code, `${filename}.template.ts`))
    .replace(/\bexport\s+function\s+render\b/, 'function render')

  // new Function has an untyped Function signature; narrow it at this harness boundary.
  const factory = new Function('__imports', `
    ${scriptCode}
    ${templateCode}
    if (typeof __inspectorComponent === 'undefined') throw new Error('component export missing')
    __inspectorComponent.render = render
    return __inspectorComponent
  `) as unknown as (imports: Record<string, Record<string, unknown>>) => unknown
  // The compiled SFC exports a Vue component options object.
  return factory(stubImports) as Component
}

interface ShellMock {
  rightCollapsed: Ref<boolean>
  isResizing: Ref<boolean>
  isMobileViewport: Ref<boolean>
  effectiveRightWidth: Ref<number>
  hasOpenOverlay: Ref<boolean>
  setResizing: (value: boolean) => void
  setRightWidth: (width: number) => void
  resetRightWidth: () => void
  setRightCollapsed: (collapsed: boolean) => void
}

interface TestConversation {
  id: string
  channel_id: string
  kind: string
  title: string
  avatar_url: string
  visibility: string
  last_seq: number
  read_seq: number
  mention_unread: number
  pinned: boolean
  muted: boolean
  created_at: number
  updated_at: number
  space_id: string
  topic: string
  description: string
  allowed_companion_ids: string[]
  companion_policy: string
}

interface TestMember {
  member_kind: string
  member_id: string
  display_name: string
  role?: string
  avatar_url?: string
  user_id?: string
  companion_id?: string
  id?: string
  kind?: string
  online?: boolean
}

interface WorkspaceState {
  activeConvId: string
  activeSpaceId: string
  selfUserId: string
  activeConversation: TestConversation | null
  activeConversationMembers: TestMember[]
  conversationMembersByConvId: Record<string, TestMember[]>
  activeMessages: unknown[]
  topicSummariesByMsgId: Record<string, unknown>
  isWorkItemDrawerOpen: boolean
  activeWorkItem: null
  isTopicDrawerOpen: boolean
  threadRootId: string | null
  isTopicFocusMode: boolean
  chatStyle: string
  failedActiveTopicReplies: unknown[]
  activeTopicTitle: string
  activeTopicRootMessage: null
  activeTopicReplies: unknown[]
  activeTopicLinkedWorkItems: unknown[]
  thread: null
  threadError: null
  mentionCandidates: unknown[]
  reactionsByMsgId: Record<string, unknown>
  editingMessageId: string | null
  chatAgents: Array<{ companion_id: string; name: string }>
  directoryMembers: unknown[]
  lastOwnTopicReply: null
  canManage: boolean
  mainView: string
}

interface GroupSettingsPatchInput {
  title?: string
  topic?: string
  description?: string
  avatar_url?: string
  companion_policy?: string
  allowed_companion_ids?: string[]
}

let InspectorDrawer: Component
let unmountApp: (() => void) | null = null

function createShellMock(): ShellMock {
  return {
    rightCollapsed: ref(false),
    isResizing: ref(false),
    isMobileViewport: ref(false),
    effectiveRightWidth: ref(320),
    hasOpenOverlay: ref(false),
    setResizing: (_value: boolean) => {},
    setRightWidth: (_width: number) => {},
    resetRightWidth: () => {},
    setRightCollapsed: (_collapsed: boolean) => {},
  }
}

function makeConversation(overrides: Partial<TestConversation> = {}): TestConversation {
  return Object.assign({
    id: 'cnv_a',
    channel_id: 'chn_1',
    kind: 'group',
    title: 'Team A',
    avatar_url: '',
    visibility: 'private',
    last_seq: 1,
    read_seq: 1,
    mention_unread: 0,
    pinned: false,
    muted: false,
    created_at: 1,
    updated_at: 1,
    space_id: 'spc_1',
    topic: 'Announcement A',
    description: 'Description A',
    allowed_companion_ids: [],
    companion_policy: 'all',
  }, overrides)
}

function createWorkspaceMock(conversation: TestConversation = makeConversation()) {
  const workspace = reactive<WorkspaceState>({
    activeConvId: conversation.id,
    activeSpaceId: conversation.space_id,
    selfUserId: 'usr_me',
    activeConversation: conversation,
    activeConversationMembers: [],
    conversationMembersByConvId: {},
    activeMessages: [],
    topicSummariesByMsgId: {},
    isWorkItemDrawerOpen: false,
    activeWorkItem: null,
    isTopicDrawerOpen: false,
    threadRootId: null,
    isTopicFocusMode: false,
    chatStyle: 'compact',
    failedActiveTopicReplies: [],
    activeTopicTitle: '',
    activeTopicRootMessage: null,
    activeTopicReplies: [],
    activeTopicLinkedWorkItems: [],
    thread: null,
    threadError: null,
    mentionCandidates: [],
    reactionsByMsgId: {},
    editingMessageId: null,
    chatAgents: [{ companion_id: 'cmp_1', name: 'Bot One' }],
    directoryMembers: [],
    lastOwnTopicReply: null,
    canManage: true,
    mainView: 'chat',
  })

  const updateConversationSettings = vi.fn(
    async (id: string, patch: GroupSettingsPatchInput): Promise<TestConversation> => {
      const current = workspace.activeConversation
      if (!current || current.id !== id) throw new Error('Conversation changed')
      const updated: TestConversation = { ...current }
      if (typeof patch.title === 'string') updated.title = patch.title.trim()
      if (typeof patch.topic === 'string') updated.topic = patch.topic.trim()
      if (typeof patch.description === 'string') updated.description = patch.description.trim()
      if (typeof patch.avatar_url === 'string') updated.avatar_url = patch.avatar_url
      if (typeof patch.companion_policy === 'string') updated.companion_policy = patch.companion_policy
      if (Array.isArray(patch.allowed_companion_ids)) updated.allowed_companion_ids = [...patch.allowed_companion_ids]
      updated.updated_at = current.updated_at + 1
      workspace.activeConversation = updated
      return updated
    },
  )
  const uploadGroupAvatar = vi.fn(
    async (_id: string, _file: Blob, _mime?: string): Promise<string> => {
      const current = workspace.activeConversation
      const url = 'https://cdn.example/uploaded.png'
      if (current) workspace.activeConversation = { ...current, avatar_url: url }
      return url
    },
  )
  const removeMemberFromConversation = vi.fn<(id: string, memberId: string, kind: string) => Promise<void>>().mockResolvedValue(undefined)
  const calls = { updateConversationSettings, uploadGroupAvatar, removeMemberFromConversation }

  Object.assign(workspace, {
    updateConversationSettings,
    uploadGroupAvatar,
    removeMemberFromConversation,
    canManageGroup: (conv: TestConversation | null) =>
      Boolean(workspace.canManage && conv && (conv.kind === 'group' || conv.kind === 'announcement')),
    principalName: (id: string) => id,
    principalAvatar: () => null,
    resolveAuthorProfile: (msg: { sender_id: string }) => ({
      id: msg.sender_id,
      name: msg.sender_id,
      kind: 'user',
    }),
    conversationDraftKey: () => 'draft-key',
    markVisibleRead: () => {},
    closeThread: () => {},
    toggleReaction: () => {},
    setTopicTitle: () => {},
    startEditingMessage: () => true,
    editMessage: () => true,
    deleteMessage: () => true,
    cancelEditingMessage: () => {},
    openWorkItemDetail: () => {},
    openWorkCenter: () => {},
    openChannelMembers: () => {},
    openThread: () => {},
    sendThreadReply: () => {},
    retryFailedMessage: () => {},
    discardFailedMessage: () => {},
    closeWorkItemDetail: () => {},
    expandWorkItemToFocus: () => {},
    expandTopicToFocus: () => {},
  })

  return { workspace, calls }
}

function mountDrawer(workspace: WorkspaceState, shell: ShellMock = createShellMock()): HostNode {
  if (unmountApp) unmountApp()
  activeWorkspace = workspace
  activeShell = shell
  const viewRoot = createHostNode('#root')
  const app = renderer.createApp(InspectorDrawer)
  app.config.warnHandler = () => {}
  app.mount(viewRoot)
  unmountApp = () => app.unmount()
  return viewRoot
}

async function openGroupSettings(nodeRoot: HostNode): Promise<void> {
  clickNode(byTestId(nodeRoot, 'inspector-group-settings-toggle'))
  await nextTick()
}

describe('InspectorDrawer group settings behavior', () => {
  beforeAll(() => {
    InspectorDrawer = buildInspectorDrawerComponent()
  })

  beforeEach(() => {
    readonlyRef.value = false
  })

  afterEach(() => {
    if (unmountApp) {
      unmountApp()
      unmountApp = null
    }
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('saves only edited fields, clears optional fields, and keeps remote updates to untouched fields', async () => {
    const { workspace, calls } = createWorkspaceMock()
    const view = mountDrawer(workspace)
    await nextTick()
    await openGroupSettings(view)

    await typeIntoInput(byTestId(view, 'inspector-group-title-input'), 'Renamed')
    await typeIntoInput(byTestId(view, 'inspector-group-topic-input'), '')
    await typeIntoInput(byTestId(view, 'inspector-group-description-input'), '')
    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()

    expect(calls.updateConversationSettings).toHaveBeenCalledTimes(1)
    expect(calls.updateConversationSettings).toHaveBeenCalledWith('cnv_a', {
      title: 'Renamed',
      topic: '',
      description: '',
    })

    // An unchanged form does not issue an empty PATCH.
    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenCalledTimes(1)

    // A concurrent refresh of untouched fields must not be reverted by a local draft.
    await typeIntoInput(byTestId(view, 'inspector-group-title-input'), 'Local rename')
    workspace.activeConversation = makeConversation({
      ...workspace.activeConversation!,
      title: 'Remote title',
      topic: 'Remote announcement',
      description: 'Remote description',
      updated_at: 2,
    })
    await flushUi()
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Local rename')
    expect(byTestId(view, 'inspector-group-topic-input').props.value).toBe('Remote announcement')
    expect(byTestId(view, 'inspector-group-description-input').props.value).toBe('Remote description')

    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenLastCalledWith('cnv_a', { title: 'Local rename' })
  })

  it('keeps uncommitted settings through avatar/member refreshes and saves avatar edits independently', async () => {
    const { workspace, calls } = createWorkspaceMock(makeConversation({ avatar_url: 'https://cdn.example/old.png' }))
    const view = mountDrawer(workspace)
    await nextTick()
    await openGroupSettings(view)

    await typeIntoInput(byTestId(view, 'inspector-group-title-input'), 'Draft title')
    await typeIntoInput(byTestId(view, 'inspector-group-description-input'), 'Draft description')

    workspace.activeConversation = makeConversation({
      ...workspace.activeConversation!,
      avatar_url: 'https://cdn.example/refreshed.png',
      topic: 'Server announcement',
      updated_at: 2,
    })
    workspace.activeConversationMembers = [
      { member_kind: 'user', member_id: 'usr_me', display_name: 'Me', role: 'owner' },
      { member_kind: 'user', member_id: 'usr_peer', display_name: 'Lin', role: 'member' },
    ]
    workspace.conversationMembersByConvId = { cnv_a: workspace.activeConversationMembers }
    await flushUi()

    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Draft title')
    expect(byTestId(view, 'inspector-group-description-input').props.value).toBe('Draft description')
    expect(byTestId(view, 'inspector-group-topic-input').props.value).toBe('Server announcement')
    expect(byTestId(view, 'stub-avatar-editor').props['data-avatar-url']).toBe('https://cdn.example/refreshed.png')
    expect(queryByTestId(view, 'inspector-member-usr_peer')).not.toBeNull()

    // Collapsing the disclosure must not discard uncommitted settings either.
    clickNode(byTestId(view, 'inspector-group-settings-toggle'))
    await nextTick()
    expect(byTestId(view, 'inspector-group-form').props.hidden).toBe(true)
    await openGroupSettings(view)
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Draft title')
    expect(byTestId(view, 'inspector-group-description-input').props.value).toBe('Draft description')

    clickNode(byTestId(view, 'stub-avatar-clear'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenLastCalledWith('cnv_a', { avatar_url: '' })
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Draft title')

    await typeIntoInput(byTestId(view, 'stub-avatar-input'), 'https://cdn.example/retry.png')
    calls.updateConversationSettings.mockRejectedValueOnce(new Error('avatar offline'))
    clickNode(byTestId(view, 'stub-avatar-save'))
    await flushUi()
    expect(byTestId(view, 'stub-avatar-editor').props['data-error']).toBe('avatar offline')
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Draft title')

    clickNode(byTestId(view, 'stub-avatar-save'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenLastCalledWith('cnv_a', { avatar_url: 'https://cdn.example/retry.png' })
    expect(byTestId(view, 'stub-avatar-editor').props['data-error']).toBe('')
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Draft title')
  })

  it('retains failed settings edits for a retry without clearing unrelated drafts', async () => {
    const { workspace, calls } = createWorkspaceMock()
    const view = mountDrawer(workspace)
    await nextTick()
    await openGroupSettings(view)

    await typeIntoInput(byTestId(view, 'inspector-group-topic-input'), '')
    await typeIntoInput(byTestId(view, 'inspector-group-description-input'), 'New description')
    calls.updateConversationSettings.mockRejectedValueOnce(new Error('offline'))

    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenCalledWith('cnv_a', {
      topic: '',
      description: 'New description',
    })
    expect(byTestId(view, 'inspector-group-topic-input').props.value).toBe('')
    expect(byTestId(view, 'inspector-group-description-input').props.value).toBe('New description')
    const failureAlerts = findAll(view, (node) => node.props.role === 'alert' && collectText(node).includes('offline'))
    expect(failureAlerts.length).toBeGreaterThan(0)

    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenCalledTimes(2)
    expect(calls.updateConversationSettings).toHaveBeenLastCalledWith('cnv_a', {
      topic: '',
      description: 'New description',
    })
    expect(findAll(view, (node) => node.props.role === 'alert' && collectText(node).includes('offline'))).toHaveLength(0)
  })

  it('does not leak drafts or stale completion across conversation switches', async () => {
    const { workspace, calls } = createWorkspaceMock()
    const view = mountDrawer(workspace)
    await nextTick()
    await openGroupSettings(view)

    await typeIntoInput(byTestId(view, 'inspector-group-title-input'), 'Draft A')
    const pending = Promise.withResolvers<TestConversation>()
    calls.updateConversationSettings.mockReturnValueOnce(pending.promise)
    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await nextTick()

    const convB = makeConversation({
      id: 'cnv_b',
      title: 'Team B',
      topic: 'Announcement B',
      description: 'Description B',
    })
    workspace.activeConvId = 'cnv_b'
    workspace.activeConversation = convB
    await flushUi()
    expect(byTestId(view, 'inspector-group-form').props.hidden).toBe(true)

    await openGroupSettings(view)
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Team B')
    expect(byTestId(view, 'inspector-group-topic-input').props.value).toBe('Announcement B')
    expect(byTestId(view, 'inspector-group-description-input').props.value).toBe('Description B')

    pending.resolve(makeConversation({
      id: 'cnv_a',
      title: 'Saved A',
      topic: '',
      description: '',
    }))
    await flushUi()
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Team B')
    expect(byTestId(view, 'inspector-group-description-input').props.value).toBe('Description B')

    workspace.activeConvId = 'cnv_a'
    workspace.activeConversation = makeConversation({
      id: 'cnv_a',
      title: 'Saved A',
      topic: '',
      description: '',
    })
    await flushUi()
    await openGroupSettings(view)
    expect(byTestId(view, 'inspector-group-title-input').props.value).toBe('Saved A')
    expect(byTestId(view, 'inspector-group-topic-input').props.value).toBe('')
    expect(byTestId(view, 'inspector-group-description-input').props.value).toBe('')
  })

  it('confirms removal by identity, protects the owner and self, and leaves failures retryable', async () => {
    const { workspace, calls } = createWorkspaceMock(makeConversation({ visibility: 'members' }))
    const confirm = vi.fn().mockReturnValueOnce(false).mockReturnValue(true)
    vi.stubGlobal('window', { confirm })
    const people = [
      { member_kind: 'user', member_id: 'owner', role: 'owner', display_name: 'Owner' },
      { member_kind: 'user', member_id: 'usr_me', role: 'admin', display_name: 'Me' },
      { member_kind: 'user', member_id: 'visitor', role: 'guest', display_name: 'Drew' },
      { member_kind: 'user', member_id: 'same', role: 'member', display_name: 'Lin' },
      { member_kind: 'agent', member_id: 'same', display_name: 'Lin' },
      { member_kind: 'companion', member_id: 'same', display_name: 'Lin' },
    ]
    workspace.activeConversationMembers = people
    workspace.conversationMembersByConvId = { cnv_a: people }
    const view = mountDrawer(workspace)
    await flushUi()
    expect(queryByTestId(view, 'inspector-remove-user:owner')).toBeNull()
    expect(queryByTestId(view, 'inspector-remove-user:usr_me')).toBeNull()
    expect(queryByTestId(view, 'inspector-remove-user:visitor')).toBeNull()
    expect(collectText(byTestId(view, 'inspector-member-visitor'))).toContain('Drew')
    const remove = (kind: string) => clickNode(byTestId(view, `inspector-remove-${kind}:same`))
    remove('user')
    expect(confirm.mock.calls[0]?.[0]).toContain('仍可以阅读')
    expect(calls.removeMemberFromConversation).not.toHaveBeenCalled()
    calls.removeMemberFromConversation.mockRejectedValueOnce(new Error('server refused'))
    remove('agent')
    await flushUi()
    expect(collectText(view)).toContain('server refused')
    remove('agent')
    await flushUi()
    expect(collectText(view)).not.toContain('server refused')
    remove('companion')
    await flushUi()
    expect(calls.removeMemberFromConversation.mock.calls).toEqual([
      ['cnv_a', 'same', 'agent'], ['cnv_a', 'same', 'agent'], ['cnv_a', 'same', 'companion'],
    ])
    workspace.canManage = false
    await flushUi()
    expect(queryByTestId(view, 'inspector-remove-user:same')).toBeNull()
  })

  it('does not offer removal for inferred senders or carry an old removal into another group', async () => {
    const { workspace, calls } = createWorkspaceMock()
    vi.stubGlobal('window', { confirm: () => true })
    workspace.activeMessages = [{ sender_id: 'past', sender_kind: 'user' }]
    const view = mountDrawer(workspace)
    await flushUi()
    expect(queryByTestId(view, 'inspector-member-past')).not.toBeNull()
    expect(queryByTestId(view, 'inspector-remove-user:past')).toBeNull()
    workspace.activeMessages = []
    workspace.activeConversationMembers = [{ member_kind: 'user', member_id: 'same', display_name: 'Lin' }]
    await flushUi()
    const response = Promise.withResolvers<void>()
    calls.removeMemberFromConversation.mockReturnValueOnce(response.promise)
    const button = () => byTestId(view, 'inspector-remove-user:same')
    clickNode(button())
    clickNode(button())
    await nextTick()
    expect(calls.removeMemberFromConversation).toHaveBeenCalledTimes(1)
    expect(button().props.disabled).toBe(true)
    workspace.activeConvId = 'cnv_b'
    workspace.activeConversation = makeConversation({ id: 'cnv_b', title: 'Team B' })
    response.reject(new Error('old group'))
    await flushUi()
    expect(collectText(view)).not.toContain('old group')
    expect(button().props.disabled).toBe(false)
  })

  it('hides group management for ordinary members and readonly channels', async () => {
    const { workspace } = createWorkspaceMock()
    workspace.canManage = false
    const view = mountDrawer(workspace)
    await nextTick()

    expect(queryByTestId(view, 'inspector-group-settings')).toBeNull()
    expect(queryByTestId(view, 'inspector-add-members-btn')).toBeNull()

    workspace.canManage = true
    await nextTick()
    expect(queryByTestId(view, 'inspector-group-settings')).not.toBeNull()
    expect(queryByTestId(view, 'inspector-add-members-btn')).not.toBeNull()

    readonlyRef.value = true
    await nextTick()
    expect(queryByTestId(view, 'inspector-group-settings')).toBeNull()
    expect(queryByTestId(view, 'inspector-add-members-btn')).toBeNull()
  })

  it('patches companion policy and allowlist independently and can clear the allowlist', async () => {
    const { workspace, calls } = createWorkspaceMock(makeConversation({
      companion_policy: 'all',
      allowed_companion_ids: [],
    }))
    const view = mountDrawer(workspace)
    await nextTick()
    await openGroupSettings(view)

    await selectValue(byTestId(view, 'inspector-companion-policy'), 'none')
    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenLastCalledWith('cnv_a', {
      companion_policy: 'none',
      allowed_companion_ids: [],
    })

    await selectValue(byTestId(view, 'inspector-companion-policy'), 'allowlist')
    await nextTick()
    const chips = findAll(view, (node) => typeof node.props.class === 'string' && node.props.class.includes('group-companion-chip'))
    expect(chips.length).toBeGreaterThan(0)
    expect(collectText(chips[0]!)).toContain('Bot One')
    clickNode(chips[0]!)
    await nextTick()
    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenLastCalledWith('cnv_a', {
      companion_policy: 'allowlist',
      allowed_companion_ids: ['cmp_1'],
    })

    const selectedChips = findAll(view, (node) => typeof node.props.class === 'string' && node.props.class.includes('group-companion-chip'))
    clickNode(selectedChips[0]!)
    await nextTick()
    clickNode(byTestId(view, 'inspector-save-group-btn'))
    await flushUi()
    expect(calls.updateConversationSettings).toHaveBeenLastCalledWith('cnv_a', {
      allowed_companion_ids: [],
    })
  })
})
