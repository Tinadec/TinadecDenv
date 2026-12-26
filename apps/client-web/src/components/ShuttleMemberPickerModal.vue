<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Check,
  Copy,
  KeyRound,
  Plus,
  RefreshCw,
  Search,
  Sparkles,
  X,
  Zap,
} from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import { getActiveBaseUrl, resolveShareOrigin } from '../lib/channelRegistry'
import {
  createRemoteOfficeCompanion,
  discoverLocalOfficeGateway,
  generateOfficePairingCode,
  hasOnlineOfficeNode,
  loadOfficeBridgeState,
  LOCAL_OFFICE_GATEWAY_URL,
  oneClickBindLocalOffice,
  onlineOfficeNodes,
  type LocalOfficeDiscoverDto,
  type PairingCodeDto,
} from '../lib/officeBridge'
import { conversationVisibilityOptions } from '../lib/chrome'
import { conversationMemberKey, createInvite } from '../lib/realApi'
import { readonly as channelReadOnly } from '../lib/perm'
import { useWorkspaceStore } from '../stores/workspace'

export interface ShuttleCandidate {
  key: string
  id: string
  kind: 'user' | 'agent' | 'companion'
  name: string
  subtitle: string
  avatar: string | null
  online: boolean
  disabled?: boolean
}

const props = defineProps<{
  open: boolean
  mode: 'create-group' | 'add-members'
  conversationId?: string
  initialSelected?: Array<{ id: string; kind: 'user' | 'agent' | 'companion' }>
}>()

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'completed', conversationId: string): void
  (event: 'open-invite'): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const groupTitle = ref('')
const groupTopic = ref('')
const groupVisibility = ref<'private' | 'members'>('private')
const visibilityOptions = computed(() => conversationVisibilityOptions(copy))
const searchQuery = ref('')
const selectedKeys = ref<string[]>([])
const submitting = ref(false)
const errorText = ref('')

// ---- Inline Human Invite CTA state ----
const inlineInviteLoading = ref(false)
const inlineInviteUrl = ref('')
const inlineInviteCode = ref('')
const inlineInviteCopied = ref(false)

// ---- Inline AI Office Connect state ----
const localOfficeInfo = ref<LocalOfficeDiscoverDto | null>(null)
const probingOffice = ref(false)
const bindingOffice = ref(false)
const pairingBusy = ref(false)
const pairingResult = ref<PairingCodeDto | null>(null)
const pairingCopied = ref(false)
const officeInlineMsg = ref('')

// ---- Inline Delegate Office to Create Companion & Pull into Group ----
const showCreateCompanionForm = ref(false)
const newCompNodeId = ref('')
const newCompName = ref('')
const newCompRole = ref('')
const creatingCompanion = ref(false)

const activeSpaceId = computed(() => workspace.activeBackendSpaceId)

const busy = computed(() => submitting.value || creatingCompanion.value)
let generation = 0

function requestClose(): void {
  if (!busy.value) emit('close')
}

defineExpose({ requestClose })
const target = computed(() => props.mode === 'add-members'
  ? workspace.conversations.find((c) => c.id === props.conversationId) : undefined)
const roster = computed(() => target.value && (workspace.conversationMembersByConvId[target.value.id] ?? target.value.members))
const existingMembers = computed(() => new Set(roster.value?.map(conversationMemberKey)))
const canSubmit = computed(() => !channelReadOnly.value && (props.mode === 'create-group'
  ? workspace.canCreateConversation
  : !!target.value && !!roster.value && workspace.canManageGroup(target.value)))

const humanCandidates = computed<ShuttleCandidate[]>(() => {
  const list: ShuttleCandidate[] = []
  for (const m of workspace.directoryMembers) {
    if (!m.user_id || m.user_id === workspace.selfUserId || m.channel_id !== workspace.activeChannelId ||
        m.status !== 'active' || m.base_role === 'guest') continue
    list.push({
      key: `user:${m.user_id}`,
      id: m.user_id,
      kind: 'user',
      name: m.display_name || m.handle,
      subtitle: `@${m.handle}`,
      avatar: m.avatar_url || null,
      online: Boolean(m.online),
      disabled: existingMembers.value.has(`user:${m.user_id}`),
    })
  }
  return list
})

const companionCandidates = computed<ShuttleCandidate[]>(() => {
  const list: ShuttleCandidate[] = []
  for (const c of workspace.chatAgents) {
    if (!c.sync_enabled || ('space_id' in c && c.space_id && c.space_id !== activeSpaceId.value)) continue
    const kind = 'member_kind' in c ? c.member_kind : 'companion'
    const key = `${kind}:${c.companion_id}`
    list.push({
      key, id: c.companion_id, kind,
      name: c.name,
      subtitle: `${c.node_name || 'TinadecOffice'}${c.role_summary ? `${copy('，', ', ')}${c.role_summary}` : ''}`,
      avatar: c.avatar || null,
      online: Boolean(c.online && !c.paused),
      disabled: existingMembers.value.has(key),
    })
  }
  return list
})

const allCandidates = computed<ShuttleCandidate[]>(() => [
  ...humanCandidates.value,
  ...companionCandidates.value,
])

function matchesQuery(item: ShuttleCandidate): boolean {
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return true
  return (
    item.name.toLowerCase().includes(q) ||
    item.subtitle.toLowerCase().includes(q) ||
    item.id.toLowerCase().includes(q)
  )
}

// One merged stream: humans and AI companions interleave by recency of
// presence, never split by tabs or section heads. Already-in-group rows sink
// to the bottom; within each tier, online before offline, then by name.
const filteredCandidates = computed<ShuttleCandidate[]>(() => {
  const tier = (item: ShuttleCandidate) => (item.disabled ? 2 : item.online ? 0 : 1)
  return allCandidates.value.filter(matchesQuery).sort((a, b) => {
    const dt = tier(a) - tier(b)
    if (dt !== 0) return dt
    return a.name.localeCompare(b.name, undefined, { sensitivity: 'base' })
  })
})

const nodeSelectOptions = computed(() =>
  onlineOfficeNodes.value.map((n) => ({
    value: n.node_id,
    label: `${n.node_name || n.host_label || n.node_id} (${n.host_label || 'Office'})`,
  })),
)

const byKey = computed(() => new Map(allCandidates.value.map((c) => [c.key, c])))
const selectedItems = computed(() => selectedKeys.value.flatMap((key) => {
  const item = byKey.value.get(key)
  return item && !item.disabled ? [item] : []
}))
const invalidSelection = computed(() => selectedItems.value.length !== selectedKeys.value.length)

function dropInvalidSelection(): void {
  selectedKeys.value = selectedItems.value.map((item) => item.key)
}

function isSelected(key: string): boolean {
  return selectedKeys.value.includes(key)
}

function toggleSelect(item: ShuttleCandidate): void {
  if (item.disabled) return
  if (isSelected(item.key)) {
    selectedKeys.value = selectedKeys.value.filter((k) => k !== item.key)
  } else {
    selectedKeys.value = [...selectedKeys.value, item.key]
  }
}

function removeSelected(key: string): void {
  selectedKeys.value = selectedKeys.value.filter((k) => k !== key)
}

async function copyValue(text: string, copied: typeof inlineInviteCopied): Promise<void> {
  if (!text) return
  const current = generation
  errorText.value = ''
  copied.value = false
  try {
    await navigator.clipboard.writeText(text)
    if (current !== generation) return
    copied.value = true
    setTimeout(() => {
      if (current === generation) copied.value = false
    }, 1800)
  } catch {
    if (current === generation) errorText.value = copy('复制失败，请手动复制', 'Copy failed. Copy the text manually.')
  }
}

async function handleQuickInviteCopy(): Promise<void> {
  if (inlineInviteLoading.value) return
  if (inlineInviteUrl.value) return copyValue(inlineInviteUrl.value, inlineInviteCopied)
  const current = generation
  inlineInviteLoading.value = true
  errorText.value = ''
  try {
    const created = await createInvite({
      space_id: activeSpaceId.value,
      expires_in_hours: 168,
      default_role: 'member',
    })
    if (current !== generation) return
    const code = created.code || created.token
    if (!code) throw new Error(copy('未获得邀请码', 'Missing invitation code'))
    inlineInviteCode.value = code
    inlineInviteUrl.value = `${resolveShareOrigin(getActiveBaseUrl())}/#/invite/${encodeURIComponent(code)}`
    await copyValue(inlineInviteUrl.value, inlineInviteCopied)
  } catch (err: unknown) {
    if (current === generation) errorText.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (current === generation) inlineInviteLoading.value = false
  }
}

async function probeLocalOffice(): Promise<void> {
  const current = generation
  probingOffice.value = true
  try {
    const info = await discoverLocalOfficeGateway(LOCAL_OFFICE_GATEWAY_URL)
    if (current === generation) localOfficeInfo.value = info
  } finally {
    if (current === generation) probingOffice.value = false
  }
}

async function handleInlineOneClickBind(): Promise<void> {
  if (bindingOffice.value) return
  const current = generation
  bindingOffice.value = true
  errorText.value = ''
  officeInlineMsg.value = ''
  try {
    const gateway = localOfficeInfo.value?.gateway_url || LOCAL_OFFICE_GATEWAY_URL
    const nodeName = localOfficeInfo.value?.host_label || 'Local TinadecOffice'
    await oneClickBindLocalOffice(activeSpaceId.value, gateway, nodeName)
    if (current !== generation) return
    await loadOfficeBridgeState(activeSpaceId.value)
    if (current !== generation) return
    officeInlineMsg.value = copy(
      '已连接本机 TinadecOffice，可用 AI 伙伴已就地刷新！',
      'Connected local TinadecOffice — synced companions refreshed in place.',
    )
    if (onlineOfficeNodes.value[0]) {
      newCompNodeId.value = onlineOfficeNodes.value[0].node_id
    }
  } catch (err: unknown) {
    if (current === generation) errorText.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (current === generation) bindingOffice.value = false
  }
}

async function handleInlinePairingCode(): Promise<void> {
  if (pairingBusy.value) return
  const current = generation
  pairingBusy.value = true
  errorText.value = ''
  try {
    const result = await generateOfficePairingCode(activeSpaceId.value, 'TinadecOffice')
    if (current === generation) pairingResult.value = result
  } catch (err: unknown) {
    if (current === generation) errorText.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (current === generation) pairingBusy.value = false
  }
}

async function refreshOfficeInPlace(): Promise<void> {
  officeInlineMsg.value = ''
  const current = generation
  await loadOfficeBridgeState(activeSpaceId.value)
  if (current !== generation) return
  if (onlineOfficeNodes.value[0] && !newCompNodeId.value) {
    newCompNodeId.value = onlineOfficeNodes.value[0].node_id
  }
}

function toggleInlineCreateCompanion(): void {
  showCreateCompanionForm.value = !showCreateCompanionForm.value
  if (showCreateCompanionForm.value && !newCompNodeId.value && onlineOfficeNodes.value[0]) {
    newCompNodeId.value = onlineOfficeNodes.value[0].node_id
  }
}

async function handleInlineCreateCompanionAndPull(): Promise<void> {
  if (busy.value || !canSubmit.value) return
  const nodeId = newCompNodeId.value || onlineOfficeNodes.value[0]?.node_id
  const name = newCompName.value.trim()
  if (!nodeId) {
    errorText.value = copy('请先选择在线的 TinadecOffice 节点', 'Select an online TinadecOffice node')
    return
  }
  if (!name) {
    errorText.value = copy('请输入新 AI 伙伴的名称', 'Enter a name for the new AI companion')
    return
  }

  const current = generation
  creatingCompanion.value = true
  errorText.value = ''
  officeInlineMsg.value = ''
  try {
    const created = await createRemoteOfficeCompanion(nodeId, {
      name,
      role_summary: newCompRole.value.trim() || undefined,
    })
    if (current !== generation) return
    await loadOfficeBridgeState(activeSpaceId.value)
    if (current !== generation) return
    newCompName.value = ''
    newCompRole.value = ''
    showCreateCompanionForm.value = false

    if (!created?.companion_id) throw new Error(copy('未获得伙伴标识', 'Office did not confirm the companion'))
    if (props.mode === 'add-members' && props.conversationId) {
      await workspace.addMembersToConversation(
        props.conversationId,
        [],
        [{ kind: 'companion', id: created.companion_id }],
        true,
      )
      if (current !== generation) return
      officeInlineMsg.value = copy(
        `已委托 Office 创建「${created.name}」并直接拉入本群！`,
        `Created "${created.name}" via Office and added to this group!`,
      )
      emit('completed', props.conversationId)
    } else {
      const key = `companion:${created.companion_id}`
      if (!selectedKeys.value.includes(key)) {
        selectedKeys.value = [...selectedKeys.value, key]
      }
      officeInlineMsg.value = copy(
        `已创建「${created.name}」并自动选中`,
        `Created "${created.name}" and selected it`,
      )
    }
  } catch (err: unknown) {
    if (current === generation) errorText.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (current === generation) creatingCompanion.value = false
  }
}

function copyInlineInviteLink(): Promise<void> {
  return copyValue(inlineInviteUrl.value, inlineInviteCopied)
}

function copyPairingCode(): Promise<void> {
  return copyValue(pairingResult.value?.code ?? '', pairingCopied)
}

async function handleConfirm(): Promise<void> {
  if (busy.value || invalidSelection.value || !canSubmit.value) return
  const title = groupTitle.value.trim()
  if (props.mode === 'create-group' && !title) {
    errorText.value = copy('请输入群聊名称', 'Please enter a group name')
    return
  }
  if (props.mode === 'add-members' && (!props.conversationId || !selectedItems.value.length)) return
  const userIds: string[] = []
  const agents: { kind: 'agent' | 'companion'; id: string }[] = []
  for (const { kind, id } of selectedItems.value) {
    if (kind === 'user') userIds.push(id)
    else agents.push({ kind, id })
  }
  const current = generation
  errorText.value = ''
  submitting.value = true
  try {
    let id = props.conversationId
    if (props.mode === 'create-group') {
      const created = await workspace.createRealConversation({
        title, kind: 'group', visibility: groupVisibility.value,
        topic: groupTopic.value.trim() || undefined, userIds, agents,
      })
      id = created.id
    } else if (id) {
      await workspace.addMembersToConversation(id, userIds, agents, true)
    }
    if (current !== generation || !id) return
    emit('completed', id)
    emit('close')
  } catch (err: unknown) {
    if (current === generation) errorText.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (current === generation) submitting.value = false
  }
}

watch([() => workspace.activeSpaceId, () => workspace.activeChannelId, activeSpaceId, () => workspace.selfUserId], () => {
  generation++
  if (props.open) emit('close')
}, { flush: 'sync' })

watch([() => props.open, () => props.mode, () => props.conversationId], ([isOpen], _, onCleanup) => {
  const current = ++generation
  onCleanup(() => { generation++ })
  inlineInviteUrl.value = ''
  inlineInviteCode.value = ''
  pairingResult.value = null
  if (!isOpen) return
  groupTitle.value = ''
  groupTopic.value = ''
  groupVisibility.value = 'private'
  searchQuery.value = ''
  errorText.value = ''
  officeInlineMsg.value = ''
  localOfficeInfo.value = null
  showCreateCompanionForm.value = false
  newCompName.value = ''
  newCompRole.value = ''
  newCompNodeId.value = ''
  for (const flag of [submitting, creatingCompanion, inlineInviteLoading, inlineInviteCopied, probingOffice, bindingOffice, pairingBusy, pairingCopied]) flag.value = false
  selectedKeys.value = [...new Set((props.initialSelected ?? []).map((s) => `${s.kind}:${s.id}`))]
  void workspace.refreshDirectory()
  if (props.mode === 'add-members' && props.conversationId) void workspace.loadConversationDetails(props.conversationId)
  void loadOfficeBridgeState(activeSpaceId.value).then(() => {
    if (current !== generation) return
    if (onlineOfficeNodes.value[0]) newCompNodeId.value = onlineOfficeNodes.value[0].node_id
    else void probeLocalOffice()
  })
}, { immediate: true })
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-modal-pop">
      <div
        v-if="open"
        class="shuttle-backdrop"
        data-testid="shuttle-picker-backdrop"
        @click.self="requestClose"
      >
        <div
          class="shuttle-modal-card"
          role="dialog"
          aria-modal="true"
          aria-labelledby="shuttle-modal-title"
          data-testid="shuttle-picker-modal"
          :data-mode="mode"
        >
<header class="shuttle-head">
  <h2 id="shuttle-modal-title" class="shuttle-title">
    {{
      mode === 'create-group'
        ? copy('创建群聊', 'Create group')
        : copy('拉人进群', 'Add to group')
    }}
  </h2>
  <button
    type="button"
    class="shuttle-close-btn"
    :aria-label="copy('关闭', 'Close')"
    :disabled="busy"
    @click="requestClose"
  >
    <X :size="15" aria-hidden="true" />
  </button>
</header>

          <div class="shuttle-content" :inert="busy" :aria-busy="busy">
<!-- Group name & topic (create-group mode) -->
<div v-if="mode === 'create-group'" class="shuttle-group-meta">
  <UiInput
    id="shuttle-group-name"
    v-model="groupTitle"
    data-testid="shuttle-group-name-input"
    :aria-label="copy('群聊名称', 'Group name')"
    :placeholder="copy('群聊名称', 'Group name')"
  />
  <UiInput
    id="shuttle-group-topic"
    v-model="groupTopic"
    data-testid="shuttle-group-topic-input"
    :aria-label="copy('群主题', 'Group topic')"
    :placeholder="copy('群主题（可选）', 'Topic (optional)')"
  />
  <UiSelectField
    v-model="groupVisibility"
    data-testid="shuttle-group-visibility"
    :aria-label="copy('可见范围', 'Visibility')"
    :options="visibilityOptions"
  />
</div>

          <p v-if="mode === 'add-members' && !roster" class="shuttle-error" role="status">
            {{ copy('尚未获取群成员名单。', 'Member list unavailable.') }}
            <button v-if="conversationId" type="button" class="shuttle-mini-btn" @click="workspace.loadConversationDetails(conversationId)">{{ copy('刷新', 'Refresh') }}</button>
          </p>
          <p v-else-if="!canSubmit" class="shuttle-error" role="alert">{{ copy('当前无管理权限。', 'You can no longer manage this group.') }}</p>
          <p v-if="invalidSelection" class="shuttle-error" role="alert">
            {{ copy('选中的部分成员已加入或不再可选。', 'Some selections already joined or are no longer available.') }}
            <button type="button" class="shuttle-mini-btn" @click="dropInvalidSelection">{{ copy('移除失效项', 'Remove unavailable') }}</button>
          </p>
          <p v-if="errorText" class="shuttle-error" role="alert">{{ errorText }}</p>
          <p v-if="officeInlineMsg" class="shuttle-ok" role="status" data-testid="shuttle-inline-status">
            {{ officeInlineMsg }}
          </p>

                    <!-- Selected recipients ride as chips above the search box,
               Figma-style — no second column, no count pill. -->
          <div v-if="selectedItems.length > 0" class="shuttle-chips" data-testid="shuttle-selected-chips">
            <span
              v-for="item in selectedItems"
              :key="item.key"
              class="shuttle-chip"
              :data-testid="`shuttle-chip-${item.id}`"
            >
              <DenvAvatar
                :id="item.id"
                :name="item.name"
                :avatar="item.avatar"
                :kind="item.kind !== 'user' ? 'agent' : 'user'"
                :rounded="item.kind !== 'user' ? 'rounded' : 'circle'"
                :size="16"
              />
              <span class="shuttle-chip-name">{{ item.name }}</span>
              <button
                type="button"
                class="shuttle-chip-x"
                :aria-label="copy('移除', 'Remove')"
                @click="removeSelected(item.key)"
              >
                <X :size="11" aria-hidden="true" />
              </button>
            </span>
          </div>

          <!-- Search -->
          <div class="shuttle-search-box">
            <Search :size="13" class="shuttle-search-icon" aria-hidden="true" />
            <input
              v-model="searchQuery"
              type="text"
              class="shuttle-search-input"
              data-testid="shuttle-search-input"
              :placeholder="copy('搜索名字或 @用户名', 'Search a name or @handle')"
            />
          </div>

          <!-- One merged candidate stream: humans and AI companions in a
               single list, told apart by their avatar shape alone. -->
          <div class="shuttle-stream" data-testid="shuttle-candidate-stream">
            <button
              v-for="item in filteredCandidates"
              :key="item.key"
              type="button"
              class="shuttle-row"
              :class="{
                'is-selected': isSelected(item.key),
                'is-disabled': item.disabled,
              }"
              :disabled="item.disabled"
              :data-testid="`shuttle-candidate-${item.id}`"
              @click="toggleSelect(item)"
            >
              <div class="shuttle-avatar-wrap">
                <DenvAvatar
                  :id="item.id"
                  :name="item.name"
                  :avatar="item.avatar"
                  :kind="item.kind !== 'user' ? 'agent' : 'user'"
                  :rounded="item.kind !== 'user' ? 'rounded' : 'circle'"
                  :size="28"
                />
                <span
                  class="shuttle-dot"
                  :class="item.online ? 'is-online' : 'is-offline'"
                  aria-hidden="true"
                />
              </div>
              <div class="shuttle-row-copy">
                <span class="shuttle-row-name">{{ item.name }}</span>
                <span class="shuttle-row-sub">{{ item.subtitle }}</span>
              </div>
              <span v-if="item.disabled" class="shuttle-already-tag">
                {{ copy('已在群内', 'In group') }}
              </span>
              <span
                v-else
                class="shuttle-checkbox"
                :class="{ 'is-checked': isSelected(item.key) }"
                aria-hidden="true"
              >
                <Check v-if="isSelected(item.key)" :size="11" />
              </span>
            </button>

            <p v-if="filteredCandidates.length === 0 && searchQuery.trim()" class="shuttle-empty-mini">
              {{ copy('没有匹配的成员', 'No matching members') }}
            </p>

            <!-- AI unbound: one line, two actions. The Office explanation
                 essay is gone — users act, they don't read manuals. -->
            <div
              v-if="!hasOnlineOfficeNode && companionCandidates.length === 0"
              class="shuttle-inline-cta"
              data-testid="shuttle-ai-unbound-card"
            >
              <p class="shuttle-cta-text">
                {{ copy('连上 TinadecOffice 后，这里会列出可用的 AI 伙伴', 'Connect TinadecOffice to list AI companions here') }}
              </p>

              <div v-if="pairingResult" class="shuttle-invite-box" data-testid="shuttle-inline-pairing-result">
                <code class="shuttle-invite-code">{{ pairingResult.code }}</code>
                <span class="shuttle-invite-url">
                  {{ copy('在 TinadecOffice 粘贴配对码完成绑定', 'Paste in TinadecOffice to pair') }}
                </span>
                <button type="button" class="shuttle-mini-btn" @click="copyPairingCode">
                  <Check v-if="pairingCopied" :size="11" aria-hidden="true" />
                  <Copy v-else :size="11" aria-hidden="true" />
                  <span>{{ pairingCopied ? copy('已复制', 'Copied') : copy('复制', 'Copy') }}</span>
                </button>
              </div>

              <div class="shuttle-cta-actions">
                <UiButton
                  type="button"
                  variant="default"
                  size="xs"
                  data-testid="shuttle-inline-connect-office-btn"
                  :disabled="bindingOffice || probingOffice"
                  @click="handleInlineOneClickBind"
                >
                  <Zap :size="12" aria-hidden="true" />
                  <span>
                    {{
                      bindingOffice
                        ? copy('连接中…', 'Connecting…')
                        : localOfficeInfo
                          ? copy(`连接本机 ${localOfficeInfo.host_label || 'TinadecOffice'}`, `Connect local ${localOfficeInfo.host_label || 'TinadecOffice'}`)
                          : copy('连接本机 TinadecOffice', 'Connect local TinadecOffice')
                    }}
                  </span>
                </UiButton>
                <UiButton
                  type="button"
                  variant="outline"
                  size="xs"
                  data-testid="shuttle-inline-pairing-btn"
                  :disabled="pairingBusy"
                  @click="handleInlinePairingCode"
                >
                  <KeyRound :size="12" aria-hidden="true" />
                  <span>{{ pairingBusy ? copy('生成中…', 'Generating…') : copy('手动配对码', 'Pairing code') }}</span>
                </UiButton>
              </div>
            </div>

            <!-- Delegate Office to create a companion, collapsible at the
                 bottom of the stream -->
            <div v-if="hasOnlineOfficeNode" class="shuttle-delegate-wrap">
              <div class="shuttle-delegate-bar">
                <button
                  type="button"
                  class="shuttle-delegate-trigger"
                  data-testid="shuttle-inline-create-companion-btn"
                  @click="toggleInlineCreateCompanion"
                >
                  <Plus :size="12" aria-hidden="true" />
                  <span>{{ copy('新建 AI 伙伴', 'New AI companion') }}</span>
                </button>
                <button
                  type="button"
                  class="shuttle-mini-icon-btn"
                  data-testid="shuttle-inline-refresh-office-btn"
                  :aria-label="copy('刷新', 'Refresh')"
                  @click="refreshOfficeInPlace"
                >
                  <RefreshCw :size="12" aria-hidden="true" />
                </button>
              </div>

              <form
                v-if="showCreateCompanionForm"
                class="shuttle-delegate-form"
                data-testid="shuttle-inline-companion-form"
                @submit.prevent="handleInlineCreateCompanionAndPull"
              >
                <UiSelectField
                  v-if="nodeSelectOptions.length > 1"
                  v-model="newCompNodeId"
                  :options="nodeSelectOptions"
                />
                <UiInput
                  v-model="newCompName"
                  data-testid="shuttle-inline-comp-name"
                  :placeholder="copy('伙伴名称（如：代码审查官）', 'Companion name (e.g. Code Reviewer)')"
                />
                <UiInput
                  v-model="newCompRole"
                  data-testid="shuttle-inline-comp-role"
                  :placeholder="copy('职责 / 人设（可选）', 'Role / persona (optional)')"
                />
                <div class="shuttle-cta-actions">
                  <UiButton
                    type="submit"
                    variant="default"
                    size="xs"
                    data-testid="shuttle-inline-comp-submit"
                    :disabled="!canSubmit || creatingCompanion || !newCompName.trim()"
                  >
                    <Sparkles :size="12" aria-hidden="true" />
                    <span>
                      {{
                        creatingCompanion
                          ? copy('创建中…', 'Creating…')
                          : mode === 'add-members'
                            ? copy('创建并拉入本群', 'Create & add to group')
                            : copy('创建并选中', 'Create & select')
                      }}
                    </span>
                  </UiButton>
                  <UiButton
                    type="button"
                    variant="ghost"
                    size="xs"
                    @click="showCreateCompanionForm = false"
                  >
                    {{ copy('取消', 'Cancel') }}
                  </UiButton>
                </div>
              </form>
            </div>
          </div>

          <!-- Invite strip: always one compact line, actions are text links.
               When a link is generated it expands inline underneath. -->
          <div class="shuttle-invite-strip">
            <div class="shuttle-invite-copy">
              <span class="shuttle-invite-title">
                {{ copy('邀请加入频道', 'Invite to the channel') }}
              </span>
              <span class="shuttle-invite-sub">
                {{ copy('加入频道后仍需单独邀请进私密群', 'Private groups require a separate invitation.') }}
              </span>
            </div>
            <div class="shuttle-invite-actions">
              <UiButton
                type="button"
                variant="link"
                size="xs"
                data-testid="shuttle-inline-invite-btn"
                :disabled="inlineInviteLoading"
                @click="handleQuickInviteCopy"
              >
                {{ inlineInviteLoading ? copy('生成中…', 'Generating…') : copy('复制邀请链接', 'Copy invite link') }}
              </UiButton>
              <UiButton
                type="button"
                variant="link"
                size="xs"
                data-testid="shuttle-qr-invite-btn"
                @click="emit('open-invite')"
              >
                {{ copy('扫码邀请', 'QR invite') }}
              </UiButton>
            </div>
            <div v-if="inlineInviteUrl" class="shuttle-invite-box shuttle-invite-result" data-testid="shuttle-inline-invite-result">
              <code class="shuttle-invite-code">{{ inlineInviteCode }}</code>
              <span class="shuttle-invite-url">{{ inlineInviteUrl }}</span>
              <button
                type="button"
                class="shuttle-mini-btn"
                @click="copyInlineInviteLink"
              >
                <Check v-if="inlineInviteCopied" :size="11" aria-hidden="true" />
                <Copy v-else :size="11" aria-hidden="true" />
                <span>{{ inlineInviteCopied ? copy('已复制', 'Copied') : copy('复制', 'Copy') }}</span>
              </button>
            </div>
          </div>

          </div>
          <footer class="shuttle-footer">
            <span v-if="selectedItems.length > 0" class="shuttle-footer-stat" data-testid="shuttle-selected-count">
              {{
                copy(
                  `已选 ${selectedItems.length} 人${selectedItems.some((i) => i.kind !== 'user') ? `，含 ${selectedItems.filter((i) => i.kind !== 'user').length} 位 AI 伙伴` : ''}`,
                  `${selectedItems.length} selected${selectedItems.some((i) => i.kind !== 'user') ? `, including ${selectedItems.filter((i) => i.kind !== 'user').length} AI companions` : ''}`,
                )
              }}
            </span>
            <UiButton type="button" variant="ghost" size="sm" :disabled="busy" @click="requestClose">
              {{ copy('取消', 'Cancel') }}
            </UiButton>
            <UiButton
              type="button"
              variant="default"
              size="sm"
              class="shuttle-confirm-btn"
              data-testid="shuttle-confirm-btn"
              :disabled="busy || !canSubmit || invalidSelection || (mode === 'create-group' ? !groupTitle.trim() : selectedItems.length === 0)"
              @click="handleConfirm"
            >
              <span>
                {{
                  submitting
                    ? copy('处理中…', 'Saving…')
                    : mode === 'create-group'
                      ? copy('创建群聊', 'Create group')
                      : copy('拉人进群', 'Add to group')
                }}
              </span>
            </UiButton>
          </footer>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.shuttle-backdrop {
  position: fixed;
  inset: 0;
  z-index: 95;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: color-mix(in srgb, #000000 36%, transparent);
  backdrop-filter: blur(4px);
}

.shuttle-modal-card {
  width: min(560px, 100%);
  box-sizing: border-box;
  max-height: calc(100dvh - 32px);
  padding: 18px 20px;
  border-radius: 14px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.shuttle-content {
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
}

.shuttle-content > :not(.shuttle-stream),
.shuttle-head,
.shuttle-footer {
  flex-shrink: 0;
}

.shuttle-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.shuttle-close-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.shuttle-close-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.shuttle-group-meta {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.shuttle-error {
  margin: 0;
  padding: 7px 10px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
  font-size: 12px;
}

.shuttle-ok {
  margin: 0;
  padding: 7px 10px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-success, #22c55e) 12%, transparent);
  color: var(--text-primary);
  font-size: 12px;
}

/* Recipient chips: the "who am I adding" answer lives right under the
   title, not in a second column. */
.shuttle-chips {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  gap: 6px;
}

.shuttle-chip {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  height: 26px;
  padding: 0 8px 0 5px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 11.5px;
  font-weight: 500;
}

.shuttle-chip-name {
  max-width: 140px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.shuttle-chip-x {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 16px;
  height: 16px;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.shuttle-chip-x:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

/* The merged candidate stream. */
.shuttle-stream {
  flex: 1 1 auto;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 2px;
  border-radius: 10px;
}

/* With content the stream stretches to fill the modal; when it only holds
   an inline CTA it hugs that card instead of padding dead whitespace. */
.shuttle-stream:has(.shuttle-row) {
  min-height: clamp(96px, 26dvh, 180px);
}

.shuttle-search-box {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 0 9px;
  height: 32px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.shuttle-search-icon {
  flex: none;
  color: var(--text-muted);
}

.shuttle-search-input {
  flex: 1 1 auto;
  min-width: 0;
  border: 0;
  outline: none;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12px;
}

.shuttle-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}

.shuttle-inline-cta {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px;
  border-radius: 10px;
  border: 1px dashed var(--border-default);
  background: var(--surface-raised);
}

.shuttle-cta-text {
  margin: 0;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text-secondary);
}

.shuttle-cta-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  gap: 6px;
}

.shuttle-invite-box {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 5px 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 11px;
}

.shuttle-invite-code {
  flex: none;
  font-family: var(--font-mono, ui-monospace, monospace);
  font-weight: 700;
  color: var(--text-primary);
}

.shuttle-invite-url {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-muted);
}

.shuttle-mini-btn {
  flex: none;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 3px;
  height: 22px;
  padding: 0 7px;
  border-radius: 6px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-primary);
  font: inherit;
  font-size: 10.5px;
  white-space: nowrap;
  cursor: pointer;
}

.shuttle-mini-btn svg {
  flex-shrink: 0;
}

.shuttle-delegate-wrap {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 2px;
}

.shuttle-delegate-trigger {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  width: 100%;
  height: 30px;
  padding: 0 10px;
  border-radius: 8px;
  border: 1px dashed var(--border-default);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
}

.shuttle-delegate-trigger svg {
  flex-shrink: 0;
}

.shuttle-delegate-trigger:hover {
  border-color: var(--accent-primary);
  color: var(--text-primary);
}

.shuttle-delegate-form {
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 9px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.shuttle-row {
  flex: 0 0 auto;
  flex-shrink: 0;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 6px 8px;
  border-radius: 9px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  text-align: left;
}

.shuttle-row {
  cursor: pointer;
}

.shuttle-row:hover:not(:disabled) {
  background: var(--surface-hover);
}

.shuttle-row.is-selected {
  background: var(--surface-selected);
  border-color: var(--border-card);
}

.shuttle-row.is-disabled {
  opacity: 0.55;
  cursor: not-allowed;
}

.shuttle-checkbox {
  flex: none;
  width: 16px;
  height: 16px;
  border-radius: 5px;
  border: 1.5px solid var(--border-default);
  background: var(--surface-raised);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  color: var(--text-on-primary, #ffffff);
}

.shuttle-checkbox.is-checked {
  background: var(--bg-primary-button, var(--accent-primary));
  border-color: var(--bg-primary-button, var(--accent-primary));
}

.shuttle-avatar-wrap {
  position: relative;
  flex: none;
}

.shuttle-dot {
  position: absolute;
  right: -1px;
  bottom: -1px;
  width: 8px;
  height: 8px;
  border-radius: 999px;
  border: 1.5px solid var(--bg-overlay, var(--bg-primary));
}

.shuttle-dot.is-online {
  background: var(--accent-success, #22c55e);
}

.shuttle-dot.is-offline {
  background: var(--text-muted);
}

.shuttle-row-copy {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.shuttle-row-name {
  font-size: 12.5px;
  font-weight: 500;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.shuttle-row-sub {
  font-size: 11px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.shuttle-already-tag {
  flex: none;
  font-size: 10px;
  color: var(--text-muted);
  white-space: nowrap;
}

.shuttle-footer {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  justify-content: flex-end;
  align-items: center;
  gap: 8px;
  border-top: 1px solid var(--border-card);
  padding-top: 10px;
}

.shuttle-footer-stat {
  margin-right: auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 11px;
  color: var(--text-muted);
}

/* Invite strip: one compact line, no card chrome — actions are links. */
.shuttle-invite-strip {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
  padding-top: 8px;
  border-top: 1px solid var(--border-card);
}

.shuttle-invite-copy {
  display: flex;
  flex-direction: column;
  gap: 1px;
  margin-right: auto;
  min-width: 0;
}

.shuttle-invite-title {
  font-size: 12px;
  font-weight: 500;
}

.shuttle-invite-sub {
  font-size: 11px;
  color: var(--text-muted);
}

.shuttle-invite-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 2px;
  flex-shrink: 0;
}

.shuttle-invite-result {
  flex-basis: 100%;
}

.shuttle-delegate-bar {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.shuttle-mini-icon-btn {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.shuttle-mini-icon-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.shuttle-empty-mini {
  margin: 0;
  padding: 6px 8px;
  font-size: 11.5px;
  color: var(--text-muted);
}

.shuttle-confirm-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.shuttle-confirm-btn :deep(svg) {
  flex-shrink: 0;
}

@media (max-width: 600px) {
  .shuttle-modal-card {
    padding: 12px;
    gap: 8px;
  }
  .shuttle-content {
    gap: 8px;
  }
  .shuttle-invite-strip {
    flex-direction: column;
    align-items: stretch;
  }
}
</style>
