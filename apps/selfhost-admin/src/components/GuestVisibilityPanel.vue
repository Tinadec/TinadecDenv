<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  CheckCircle2,
  Eye,
  Flag,
  KanbanSquare,
  MessageSquare,
  RefreshCw,
  Save,
  Search,
  UserRoundCheck,
} from '@lucide/vue'
import { UiAlert, UiBadge, UiButton, UiCheckbox, UiInput } from '@denv/tinadec-ui/ui'
import type { WorkItemDto, WorkMilestoneDto } from '@denv/ui-core/generated/contracts.gen'
import {
  adminSessionScopeKey,
  guestConversationIdsForSave,
  planGuestConversationGrants,
  privateGrantBlockMessage,
  selectableGuestConversationIds,
} from '@/lib/adminConversationScope'
import { formatApiError, type AdminConversationItem, type AdminMemberItem } from '@/lib/api'
import { createLatestRequestGate, createPanelDataGate } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const loadingGuest = ref(false)
const saving = ref(false)
const policyLoadFailed = ref(false)
const policyGate = createLatestRequestGate()
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const members = ref<AdminMemberItem[]>([])
const conversationCatalog = ref<AdminConversationItem[]>([])
const workItems = ref<WorkItemDto[]>([])
const milestones = ref<WorkMilestoneDto[]>([])
const loadedConversationGrantIds = ref<string[]>([])
const revokedPrivateIds = ref<string[]>([])
const dataGate = createPanelDataGate()
const saveGate = createLatestRequestGate()

const guestSearch = ref('')
const resourceSearch = ref('')
const selectedGuestId = ref<string | null>(null)

const selectedConvIds = ref<string[]>([])
const selectedWorkIds = ref<string[]>([])
const selectedMilestoneIds = ref<string[]>([])

const guestMembers = computed(() => {
  const q = guestSearch.value.trim().toLowerCase()
  return members.value.filter((m) => {
    if (m.base_role !== 'guest') return false
    if (!q) return true
    return (
      m.display_name.toLowerCase().includes(q) ||
      m.handle.toLowerCase().includes(q) ||
      m.user_id.toLowerCase().includes(q)
    )
  })
})

const selectedGuest = computed(
  () => members.value.find((m) => m.user_id === selectedGuestId.value) ?? null,
)

const grantPlan = computed(() =>
  planGuestConversationGrants(conversationCatalog.value, loadedConversationGrantIds.value),
)

const blockingPrivateGrants = computed(() =>
  grantPlan.value.privateGrants.filter((grant) => !revokedPrivateIds.value.includes(grant.id)),
)

const visibleActiveConversations = computed(() => {
  const q = resourceSearch.value.trim().toLowerCase()
  return grantPlan.value.grantableActive.filter((item) => {
    const title = item.title ?? item.id
    if (!q) return true
    return title.toLowerCase().includes(q) || item.kind.toLowerCase().includes(q)
  })
})

const visibleArchivedGrants = computed(() => {
  const q = resourceSearch.value.trim().toLowerCase()
  return grantPlan.value.retainedArchived.filter((item) => {
    const title = item.title ?? item.id
    if (!q) return true
    return title.toLowerCase().includes(q) || item.kind.toLowerCase().includes(q)
  })
})

function currentScope(): string {
  return adminSessionScopeKey(store.session)
}

const filteredWorkItems = computed(() => {
  const q = resourceSearch.value.trim().toLowerCase()
  if (!q) return workItems.value
  return workItems.value.filter(
    (w) => w.title.toLowerCase().includes(q) || w.status.toLowerCase().includes(q),
  )
})

const filteredMilestones = computed(() => {
  const q = resourceSearch.value.trim().toLowerCase()
  if (!q) return milestones.value
  return milestones.value.filter(
    (m) => m.title.toLowerCase().includes(q) || m.state.toLowerCase().includes(q),
  )
})

function toggleSelection(list: string[], id: string, checked: boolean): string[] {
  const set = new Set(list)
  if (checked) set.add(id)
  else set.delete(id)
  return [...set]
}

async function loadCatalog(): Promise<void> {
  if (loading.value || saving.value) return
  const snapshot = dataGate.beginLoad()
  const scope = currentScope()
  loading.value = true
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const [memberRes, convRes, workRes, msRes] = await Promise.all([
      store.api.listMembers(),
      store.api.listAdminConversations(),
      store.api.queryWorkViews(),
      store.api.listMilestones(),
    ])
    if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
    members.value = memberRes.items ?? []
    conversationCatalog.value = convRes.items ?? []
    workItems.value = workRes.items ?? []
    milestones.value = msRes.items ?? []

    const guests = members.value.filter((m) => m.base_role === 'guest')
    if (guests.length > 0 && !guests.some((g) => g.user_id === selectedGuestId.value)) {
      selectedGuestId.value = guests[0].user_id
    } else if (guests.length === 0) {
      selectedGuestId.value = null
    } else if (selectedGuestId.value) {
      await loadGuestPolicy(selectedGuestId.value)
    }
  } catch (err) {
    if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
    feedbackError.value = formatApiError(err)
  } finally {
    if (dataGate.isCurrentLoad(snapshot) && currentScope() === scope) {
      loading.value = false
    }
  }
}

async function loadGuestPolicy(userId: string): Promise<void> {
  const token = policyGate.begin()
  const scope = currentScope()
  loadingGuest.value = true
  policyLoadFailed.value = false
  feedbackError.value = null
  feedbackOk.value = null
  // Never leave the previous guest's whitelist on screen/saveable for the new guest.
  selectedConvIds.value = []
  selectedWorkIds.value = []
  selectedMilestoneIds.value = []
  loadedConversationGrantIds.value = []
  revokedPrivateIds.value = []
  try {
    const dto = await store.api.getGuestVisibility(userId)
    if (!policyGate.isLatest(token) || selectedGuestId.value !== userId || currentScope() !== scope) return
    loadedConversationGrantIds.value = [...(dto.conversation_ids ?? [])]
    selectedConvIds.value = selectableGuestConversationIds(
      conversationCatalog.value,
      loadedConversationGrantIds.value,
    )
    selectedWorkIds.value = [...(dto.work_item_ids ?? [])]
    selectedMilestoneIds.value = [...(dto.milestone_ids ?? [])]
  } catch (err) {
    if (!policyGate.isLatest(token) || selectedGuestId.value !== userId || currentScope() !== scope) return
    policyLoadFailed.value = true
    feedbackError.value = formatApiError(err)
  } finally {
    if (policyGate.isLatest(token) && selectedGuestId.value === userId && currentScope() === scope) {
      loadingGuest.value = false
    }
  }
}

watch(selectedGuestId, (nextId) => {
  saveGate.begin()
  saving.value = false
  if (nextId) {
    void loadGuestPolicy(nextId)
  } else {
    policyGate.begin()
    loadingGuest.value = false
    policyLoadFailed.value = false
    selectedConvIds.value = []
    selectedWorkIds.value = []
    selectedMilestoneIds.value = []
  }
}, { flush: 'sync' })

async function handleSaveVisibility(): Promise<void> {
  if (loading.value || loadingGuest.value || saving.value || !selectedGuestId.value || policyLoadFailed.value) return
  const decision = guestConversationIdsForSave({
    selectedIds: selectedConvIds.value,
    catalog: conversationCatalog.value,
    grantedIds: loadedConversationGrantIds.value,
    revokedPrivateIds: revokedPrivateIds.value,
  })
  if (decision.blockedPrivate.length > 0) {
    feedbackOk.value = null
    feedbackError.value = privateGrantBlockMessage(decision.blockedPrivate)
    return
  }
  const targetGuestId = selectedGuestId.value
  const workItemIds = [...selectedWorkIds.value]
  const milestoneIds = [...selectedMilestoneIds.value]
  const token = saveGate.begin()
  const scope = currentScope()
  saving.value = true
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const saved = await store.api.putGuestVisibility(targetGuestId, {
      user_id: targetGuestId,
      conversation_ids: decision.conversationIds,
      work_item_ids: workItemIds,
      milestone_ids: milestoneIds,
    })
    if (!saveGate.isLatest(token) || selectedGuestId.value !== targetGuestId || currentScope() !== scope) return
    loadedConversationGrantIds.value = [...(saved.conversation_ids ?? [])]
    selectedConvIds.value = selectableGuestConversationIds(
      conversationCatalog.value,
      loadedConversationGrantIds.value,
    )
    revokedPrivateIds.value = []
    selectedWorkIds.value = [...(saved.work_item_ids ?? [])]
    selectedMilestoneIds.value = [...(saved.milestone_ids ?? [])]
    feedbackOk.value = `已保存访客 ${selectedGuest.value?.display_name || targetGuestId} 的可见性白名单策略。`
  } catch (err) {
    if (!saveGate.isLatest(token) || selectedGuestId.value !== targetGuestId || currentScope() !== scope) return
    feedbackError.value = formatApiError(err)
  } finally {
    if (saveGate.isLatest(token) && currentScope() === scope) {
      saving.value = false
    }
  }
}

function selectAllConversations(): void {
  selectedConvIds.value = [
    ...new Set([
      ...grantPlan.value.grantableActive.map((item) => item.id),
      ...grantPlan.value.retainedArchived.map((item) => item.id),
    ]),
  ]
}

function revokePrivateGrants(): void {
  const ids = blockingPrivateGrants.value.map((grant) => grant.id)
  if (ids.length === 0) return
  revokedPrivateIds.value = [...new Set([...revokedPrivateIds.value, ...ids])]
  selectedConvIds.value = selectedConvIds.value.filter((id) => !ids.includes(id))
  feedbackError.value = null
  feedbackOk.value = '已标记撤除旧私聊授权。保存后这些授权不会提交；工作项和里程碑仍会保留。'
}

function resetPanelData(): void {
  dataGate.invalidate()
  policyGate.begin()
  saveGate.begin()
  loading.value = false
  loadingGuest.value = false
  saving.value = false
  policyLoadFailed.value = false
  feedbackError.value = null
  feedbackOk.value = null
  members.value = []
  conversationCatalog.value = []
  workItems.value = []
  milestones.value = []
  guestSearch.value = ''
  resourceSearch.value = ''
  selectedGuestId.value = null
  selectedConvIds.value = []
  selectedWorkIds.value = []
  selectedMilestoneIds.value = []
  loadedConversationGrantIds.value = []
  revokedPrivateIds.value = []
}

watch(
  () => adminSessionScopeKey(store.session),
  (next, prev) => {
    if (next === prev) return
    resetPanelData()
    if (next) void loadCatalog()
  },
  { flush: 'sync' },
)

function clearConversations(): void {
  selectedConvIds.value = []
}

function selectAllWorkItems(): void {
  selectedWorkIds.value = workItems.value.map((w) => w.id)
}

function clearWorkItems(): void {
  selectedWorkIds.value = []
}

function selectAllMilestones(): void {
  selectedMilestoneIds.value = milestones.value.map((m) => m.id)
}

function clearMilestones(): void {
  selectedMilestoneIds.value = []
}

onMounted(() => {
  void loadCatalog()
})
</script>

<template>
  <div class="console-container" data-testid="module-guests">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive">
          <div>{{ feedbackError }}</div>
        </UiAlert>
      </div>
    </Transition>
    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert>
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Card 1: Visual Guest Picker -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title flex items-center gap-2">
            <UserRoundCheck :size="15" />
            选择访客账号 (Guest Selector)
          </h2>
          <p class="settings-group-desc">
            采用可视化选择器管理访客可见范围，默认零信任隔离（仅白名单内资源可见）。
          </p>
        </div>
        <UiButton variant="outline" size="sm" :disabled="loading || saving" @click="loadCatalog">
          <RefreshCw :size="13" />
          刷新目录
        </UiButton>
      </div>

      <div class="settings-group-body">
        <div class="relative">
          <UiInput
            v-model="guestSearch"
            placeholder="按访客昵称或 handle 筛选..."
            data-testid="guest-search-input"
          />
        </div>

        <div
          v-if="guestMembers.length === 0"
          class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-6 text-center flex flex-col items-center gap-2"
        >
          <Eye :size="20" class="text-[var(--text-muted)]" />
          <div class="text-[13px] font-medium text-[var(--text-primary)]">
            当前频道暂无访客成员 (guest)
          </div>
          <p class="text-xs text-[var(--text-secondary)] max-w-md">
            可先在“邀请链接与邀请码”模块中生成 <code>guest</code> 角色邀请码，访客加入后即可在此可视化配置可见白名单。
          </p>
          <UiButton variant="outline" size="sm" class="mt-1" @click="store.setModule('invites')">
            <span>前往生成访客邀请</span>
          </UiButton>
        </div>

        <div v-else class="field-grid-2" data-testid="guest-picker-list">
          <button
            v-for="guest in guestMembers"
            :key="guest.user_id"
            type="button"
            class="picker-item text-left"
            :class="{ 'is-selected': selectedGuestId === guest.user_id }"
            :disabled="saving || loading"
            @click="selectedGuestId = guest.user_id"
          >
            <div
              class="h-8 w-8 rounded-lg bg-[var(--surface-raised)] border border-[var(--border-default)] grid place-items-center text-xs font-bold shrink-0"
            >
              {{ (guest.display_name || guest.handle || 'G').slice(0, 1).toUpperCase() }}
            </div>
            <div class="min-w-0 flex-1">
              <div class="text-[13px] font-semibold truncate text-[var(--text-primary)]">
                {{ guest.display_name || guest.handle }}
              </div>
              <div class="text-[11px] text-[var(--text-muted)] truncate">
                @{{ guest.handle }} · {{ guest.user_id }}
              </div>
            </div>
            <UiBadge :variant="selectedGuestId === guest.user_id ? 'default' : 'outline'">
              {{ selectedGuestId === guest.user_id ? '已选中' : 'guest' }}
            </UiBadge>
          </button>
        </div>
      </div>
    </section>

    <!-- Card 2: Visual Resource Whitelist Picker -->
    <Transition name="console-card" mode="out-in">
      <section
        v-if="selectedGuest"
        :key="selectedGuest.user_id"
        class="settings-group-card"
        data-testid="guest-visibility-picker"
      >
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            {{ selectedGuest.display_name || selectedGuest.handle }} 的资源可见性白名单
          </h2>
          <p class="settings-group-desc">
            已授权：{{ selectedConvIds.length }} 个群聊/公告 · {{ selectedWorkIds.length }} 个工作项 ·
            {{ selectedMilestoneIds.length }} 个里程碑。只新授活跃群聊和公告。
          </p>
        </div>
        <div class="w-56">
          <UiInput
            v-model="resourceSearch"
            placeholder="筛选会话 / 工作项 / 里程碑..."
          />
        </div>
      </div>

      <div class="settings-group-body" :inert="loading || loadingGuest || saving || policyLoadFailed">
        <!-- Conversations visual picker -->
        <div class="flex flex-col gap-2">
          <div class="flex items-center justify-between">
            <div class="flex items-center gap-2 text-xs font-semibold text-[var(--text-primary)]">
              <MessageSquare :size="14" />
              可新授的活跃群聊 / 公告 ({{ selectedConvIds.length }} / {{ grantPlan.grantableActive.length }})
            </div>
            <div class="flex items-center gap-1.5">
              <UiButton variant="ghost" size="xs" @click="selectAllConversations">全选</UiButton>
              <UiButton variant="ghost" size="xs" @click="clearConversations">清空</UiButton>
            </div>
          </div>

          <div v-if="visibleActiveConversations.length === 0" class="text-xs text-[var(--text-muted)] py-2">
            没有可新授的活跃群聊或公告。
          </div>
          <div v-else class="field-grid-2" data-testid="guest-active-conversations">
            <label
              v-for="conv in visibleActiveConversations"
              :key="conv.id"
              class="picker-item"
              :class="{ 'is-selected': selectedConvIds.includes(conv.id) }"
            >
              <UiCheckbox
                :model-value="selectedConvIds.includes(conv.id)"
                :disabled="loadingGuest || saving || policyLoadFailed"
                :aria-label="`允许查看会话 ${conv.title || conv.id}`"
                @update:model-value="(val) => (selectedConvIds = toggleSelection(selectedConvIds, conv.id, val))"
              />
              <div class="min-w-0 flex-1">
                <div class="text-[13px] font-medium truncate">{{ conv.title || conv.id }}</div>
                <div class="text-[11px] text-[var(--text-muted)]">
                  {{ conv.kind }} · 活跃
                </div>
              </div>
            </label>
          </div>

          <div v-if="visibleArchivedGrants.length > 0" class="flex flex-col gap-2" data-testid="guest-archived-grants">
            <div class="text-xs font-semibold text-[var(--text-primary)]">
              已归档的旧授权（保留，可取消勾选撤销，不能新授）
            </div>
            <div class="field-grid-2">
              <label
                v-for="conv in visibleArchivedGrants"
                :key="conv.id"
                class="picker-item"
                :class="{ 'is-selected': selectedConvIds.includes(conv.id) }"
              >
                <UiCheckbox
                  :model-value="selectedConvIds.includes(conv.id)"
                  :disabled="loadingGuest || saving || policyLoadFailed"
                  :aria-label="`保留已归档授权 ${conv.title || conv.id}`"
                  @update:model-value="(val) => (selectedConvIds = toggleSelection(selectedConvIds, conv.id, val))"
                />
                <div class="min-w-0 flex-1">
                  <div class="text-[13px] font-medium truncate">{{ conv.title || conv.id }}</div>
                  <div class="text-[11px] text-[var(--text-muted)]">{{ conv.kind }} · 已归档</div>
                </div>
              </label>
            </div>
          </div>

          <UiAlert v-if="blockingPrivateGrants.length > 0" variant="destructive" data-testid="guest-private-grant-warning">
            <div class="flex flex-col gap-2">
              <div>旧私聊授权不能提交，请先撤除。工作项和里程碑会保留。</div>
              <ul class="m-0 pl-4 text-xs">
                <li v-for="grant in blockingPrivateGrants" :key="grant.id">
                  {{ grant.title }}（{{ grant.kind === 'unknown' ? '目录中不可见，按旧私聊处理' : grant.kind }}）
                </li>
              </ul>
              <div>
                <UiButton
                  variant="outline"
                  size="xs"
                  :disabled="saving"
                  data-testid="guest-revoke-private-btn"
                  @click="revokePrivateGrants"
                >
                  撤除旧私聊授权
                </UiButton>
              </div>
            </div>
          </UiAlert>
        </div>

        <!-- Work items visual picker -->
        <div class="flex flex-col gap-2 pt-3 border-t border-[var(--border-muted)]">
          <div class="flex items-center justify-between">
            <div class="flex items-center gap-2 text-xs font-semibold text-[var(--text-primary)]">
              <KanbanSquare :size="14" />
              可见工作项 ({{ selectedWorkIds.length }} / {{ workItems.length }})
            </div>
            <div class="flex items-center gap-1.5">
              <UiButton variant="ghost" size="xs" @click="selectAllWorkItems">全选</UiButton>
              <UiButton variant="ghost" size="xs" @click="clearWorkItems">清空</UiButton>
            </div>
          </div>

          <div v-if="filteredWorkItems.length === 0" class="text-xs text-[var(--text-muted)] py-2">
            暂无可分配的工作项。
          </div>
          <div v-else class="field-grid-2">
            <label
              v-for="item in filteredWorkItems"
              :key="item.id"
              class="picker-item"
              :class="{ 'is-selected': selectedWorkIds.includes(item.id) }"
            >
              <UiCheckbox
                :model-value="selectedWorkIds.includes(item.id)"
                :disabled="loadingGuest || saving || policyLoadFailed"
                :aria-label="`允许查看工作项 ${item.title}`"
                @update:model-value="(val) => (selectedWorkIds = toggleSelection(selectedWorkIds, item.id, val))"
              />
              <div class="min-w-0 flex-1">
                <div class="text-[13px] font-medium truncate">{{ item.title }}</div>
                <div class="text-[11px] text-[var(--text-muted)]">
                  {{ item.status }} · {{ item.priority }}
                </div>
              </div>
            </label>
          </div>
        </div>

        <!-- Milestones visual picker -->
        <div class="flex flex-col gap-2 pt-3 border-t border-[var(--border-muted)]">
          <div class="flex items-center justify-between">
            <div class="flex items-center gap-2 text-xs font-semibold text-[var(--text-primary)]">
              <Flag :size="14" />
              可见里程碑 ({{ selectedMilestoneIds.length }} / {{ milestones.length }})
            </div>
            <div class="flex items-center gap-1.5">
              <UiButton variant="ghost" size="xs" @click="selectAllMilestones">全选</UiButton>
              <UiButton variant="ghost" size="xs" @click="clearMilestones">清空</UiButton>
            </div>
          </div>

          <div v-if="filteredMilestones.length === 0" class="text-xs text-[var(--text-muted)] py-2">
            暂无可分配的里程碑。
          </div>
          <div v-else class="field-grid-2">
            <label
              v-for="ms in filteredMilestones"
              :key="ms.id"
              class="picker-item"
              :class="{ 'is-selected': selectedMilestoneIds.includes(ms.id) }"
            >
              <UiCheckbox
                :model-value="selectedMilestoneIds.includes(ms.id)"
                :disabled="loadingGuest || saving || policyLoadFailed"
                :aria-label="`允许查看里程碑 ${ms.title}`"
                @update:model-value="(val) => (selectedMilestoneIds = toggleSelection(selectedMilestoneIds, ms.id, val))"
              />
              <div class="min-w-0 flex-1">
                <div class="text-[13px] font-medium truncate">{{ ms.title }}</div>
                <div class="text-[11px] text-[var(--text-muted)]">
                  {{ ms.state }} · {{ new Date(ms.target_date).toLocaleDateString('zh-CN') }}
                </div>
              </div>
            </label>
          </div>
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)] flex items-center gap-1.5">
          <Search :size="12" />
          保存至 <code>PUT /api/v1/guests/{{ selectedGuest.user_id }}/visibility</code>
        </span>
        <UiButton
          size="sm"
          :disabled="loading || loadingGuest || saving || policyLoadFailed || blockingPrivateGrants.length > 0"
          data-testid="save-guest-visibility-btn"
          @click="handleSaveVisibility"
        >
          <Save :size="13" />
          {{ saving ? '保存中...' : '保存访客可见性策略' }}
        </UiButton>
      </div>
      </section>
    </Transition>
  </div>
</template>
