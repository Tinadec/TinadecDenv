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
import type {
  ConversationDto,
  WorkItemDto,
  WorkMilestoneDto,
} from '@denv/ui-core/generated/contracts.gen'
import { formatApiError, type AdminMemberItem } from '@/lib/api'
import { createLatestRequestGate } from '@/lib/panelLoad'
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
const conversations = ref<ConversationDto[]>([])
const workItems = ref<WorkItemDto[]>([])
const milestones = ref<WorkMilestoneDto[]>([])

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

const filteredConversations = computed(() => {
  const q = resourceSearch.value.trim().toLowerCase()
  if (!q) return conversations.value
  return conversations.value.filter(
    (c) => c.title.toLowerCase().includes(q) || c.kind.toLowerCase().includes(q),
  )
})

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
  loading.value = true
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const [memberRes, convRes, workRes, msRes] = await Promise.all([
      store.api.listMembers(),
      store.api.listConversations(),
      store.api.queryWorkViews(),
      store.api.listMilestones(),
    ])
    members.value = memberRes.items ?? []
    conversations.value = convRes.items ?? []
    workItems.value = workRes.items ?? []
    milestones.value = msRes.items ?? []

    const guests = members.value.filter((m) => m.base_role === 'guest')
    if (guests.length > 0 && !guests.some((g) => g.user_id === selectedGuestId.value)) {
      selectedGuestId.value = guests[0].user_id
    } else if (guests.length === 0) {
      selectedGuestId.value = null
    }
  } catch (err) {
    feedbackError.value = formatApiError(err)
  } finally {
    loading.value = false
  }
}

async function loadGuestPolicy(userId: string): Promise<void> {
  const token = policyGate.begin()
  loadingGuest.value = true
  policyLoadFailed.value = false
  feedbackError.value = null
  feedbackOk.value = null
  // Never leave the previous guest's whitelist on screen/saveable for the new guest.
  selectedConvIds.value = []
  selectedWorkIds.value = []
  selectedMilestoneIds.value = []
  try {
    const dto = await store.api.getGuestVisibility(userId)
    if (!policyGate.isLatest(token) || selectedGuestId.value !== userId) return
    selectedConvIds.value = [...(dto.conversation_ids ?? [])]
    selectedWorkIds.value = [...(dto.work_item_ids ?? [])]
    selectedMilestoneIds.value = [...(dto.milestone_ids ?? [])]
  } catch (err) {
    if (!policyGate.isLatest(token) || selectedGuestId.value !== userId) return
    policyLoadFailed.value = true
    feedbackError.value = formatApiError(err)
  } finally {
    if (policyGate.isLatest(token) && selectedGuestId.value === userId) {
      loadingGuest.value = false
    }
  }
}

watch(selectedGuestId, (nextId) => {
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
})

async function handleSaveVisibility(): Promise<void> {
  if (!selectedGuestId.value || policyLoadFailed.value) return
  const targetGuestId = selectedGuestId.value
  saving.value = true
  feedbackError.value = null
  feedbackOk.value = null
  try {
    const saved = await store.api.putGuestVisibility(targetGuestId, {
      user_id: targetGuestId,
      conversation_ids: selectedConvIds.value,
      work_item_ids: selectedWorkIds.value,
      milestone_ids: selectedMilestoneIds.value,
    })
    if (selectedGuestId.value !== targetGuestId) return
    selectedConvIds.value = [...(saved.conversation_ids ?? [])]
    selectedWorkIds.value = [...(saved.work_item_ids ?? [])]
    selectedMilestoneIds.value = [...(saved.milestone_ids ?? [])]
    feedbackOk.value = `已保存访客 ${selectedGuest.value?.display_name || targetGuestId} 的可见性白名单策略。`
  } catch (err) {
    if (selectedGuestId.value !== targetGuestId) return
    feedbackError.value = formatApiError(err)
  } finally {
    saving.value = false
  }
}

function selectAllConversations(): void {
  selectedConvIds.value = conversations.value.map((c) => c.id)
}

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
        <UiButton variant="outline" size="sm" :disabled="loading" @click="loadCatalog">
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
            已授权：{{ selectedConvIds.length }} 个会话 · {{ selectedWorkIds.length }} 个工作项 ·
            {{ selectedMilestoneIds.length }} 个里程碑
          </p>
        </div>
        <div class="w-56">
          <UiInput
            v-model="resourceSearch"
            placeholder="筛选会话 / 工作项 / 里程碑..."
          />
        </div>
      </div>

      <div class="settings-group-body">
        <!-- Conversations visual picker -->
        <div class="flex flex-col gap-2">
          <div class="flex items-center justify-between">
            <div class="flex items-center gap-2 text-xs font-semibold text-[var(--text-primary)]">
              <MessageSquare :size="14" />
              可见会话 ({{ selectedConvIds.length }} / {{ conversations.length }})
            </div>
            <div class="flex items-center gap-1.5">
              <UiButton variant="ghost" size="xs" @click="selectAllConversations">全选</UiButton>
              <UiButton variant="ghost" size="xs" @click="clearConversations">清空</UiButton>
            </div>
          </div>

          <div v-if="filteredConversations.length === 0" class="text-xs text-[var(--text-muted)] py-2">
            无匹配会话。
          </div>
          <div v-else class="field-grid-2">
            <label
              v-for="conv in filteredConversations"
              :key="conv.id"
              class="picker-item"
              :class="{ 'is-selected': selectedConvIds.includes(conv.id) }"
            >
              <UiCheckbox
                :model-value="selectedConvIds.includes(conv.id)"
                :disabled="loadingGuest || saving || policyLoadFailed"
                :aria-label="`允许查看会话 ${conv.title}`"
                @update:model-value="(val) => (selectedConvIds = toggleSelection(selectedConvIds, conv.id, val))"
              />
              <div class="min-w-0 flex-1">
                <div class="text-[13px] font-medium truncate">{{ conv.title }}</div>
                <div class="text-[11px] text-[var(--text-muted)]">
                  {{ conv.kind }} · {{ conv.visibility }}
                </div>
              </div>
            </label>
          </div>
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
          :disabled="loadingGuest || saving || policyLoadFailed"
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
