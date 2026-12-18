<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  Ban,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  History,
  Link2,
  Plus,
  QrCode,
  RefreshCw,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiInput,
  UiSelectField,
  UiSwitch,
} from '@denv/tinadec-ui/ui'
import QrCodeModal from '@/components/QrCodeModal.vue'
import {
  formatApiError,
  type AdminSpaceItem,
  type SocialInviteItem,
} from '@/lib/api'
import { settlePanelLoads, shouldShowEmptyState } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const invitesLoaded = ref(false)
const invitesLoadFailed = ref(false)
const creating = ref(false)
const revokingId = ref<string | null>(null)
const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const invites = ref<SocialInviteItem[]>([])
const spaces = ref<AdminSpaceItem[]>([])
const expandedLogIds = ref<Record<string, boolean>>({})
const copiedKey = ref<string | null>(null)

// Create invite form
const spaceId = ref('')
const label = ref('')
const defaultRole = ref<'member' | 'guest' | 'admin'>('member')
const expiresInHours = ref('72')
const maxUses = ref('20')
const requireApproval = ref(false)
const latestInvite = ref<SocialInviteItem | null>(null)

// Filters
const statusFilter = ref<'all' | 'active' | 'expired' | 'revoked' | 'exhausted'>('all')
const spaceFilter = ref('all')

// QR Modal
const qrTarget = ref<SocialInviteItem | null>(null)

const roleOptions = [
  { value: 'member', label: '正式成员 (member)' },
  { value: 'guest', label: '受限访客 (guest)' },
  { value: 'admin', label: '管理员 (admin)' },
] as const

const statusFilterOptions = [
  { value: 'all', label: '全部状态' },
  { value: 'active', label: '生效中 (active)' },
  { value: 'expired', label: '已过期 (expired)' },
  { value: 'revoked', label: '已撤销 (revoked)' },
  { value: 'exhausted', label: '已用尽 (exhausted)' },
] as const

const spaceSelectOptions = computed(() => [
  { value: '', label: '默认主空间' },
  ...spaces.value
    .filter((s) => !s.archived)
    .map((s) => ({ value: s.id, label: s.name })),
])

const spaceFilterOptions = computed(() => [
  { value: 'all', label: '全部空间' },
  ...spaces.value.map((s) => ({ value: s.id, label: s.name })),
])

const filteredInvites = computed(() =>
  invites.value.filter((inv) => {
    if (statusFilter.value !== 'all' && inv.status !== statusFilter.value) return false
    if (spaceFilter.value !== 'all' && (inv.space_id ?? '') !== spaceFilter.value) return false
    return true
  }),
)

const activeCount = computed(() => invites.value.filter((i) => i.status === 'active').length)
const totalRedemptions = computed(() =>
  invites.value.reduce((acc, i) => acc + (i.uses_count ?? i.redemptions?.length ?? 0), 0),
)

function setStatus(ok: string | null, err: string | null): void {
  feedbackOk.value = ok
  feedbackError.value = err
}

function formatTime(ms?: number | null): string {
  if (!ms) return '永久有效'
  return new Date(ms).toLocaleString('zh-CN')
}

function resolveFullUrl(inv: SocialInviteItem): string {
  if (inv.invite_url && /^https?:\/\//i.test(inv.invite_url)) {
    return inv.invite_url
  }
  const origin = typeof window !== 'undefined' ? window.location.origin : ''
  const path = inv.invite_url || `/invite/${inv.token || inv.code}`
  return `${origin}${path.startsWith('/') ? path : `/${path}`}`
}

function statusMeta(status: SocialInviteItem['status']): { label: string; cls: string } {
  if (status === 'active') return { label: '生效中', cls: 'status-pill--ok' }
  if (status === 'expired') return { label: '已过期', cls: 'status-pill--warn' }
  if (status === 'revoked') return { label: '已撤销', cls: 'status-pill--danger' }
  return { label: '已用尽', cls: 'status-pill--neutral' }
}

function redemptionStatusLabel(status?: string): string {
  if (status === 'pending_approval') return '待审批'
  if (status === 'approved') return '审批通过'
  if (status === 'rejected') return '已拒绝'
  return '已加入'
}

function toggleLog(id: string): void {
  expandedLogIds.value = {
    ...expandedLogIds.value,
    [id]: !expandedLogIds.value[id],
  }
}

async function copyText(text: string, key: string): Promise<void> {
  if (!text || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(text)
    copiedKey.value = key
    window.setTimeout(() => {
      if (copiedKey.value === key) copiedKey.value = null
    }, 1800)
  } catch {
    // ignore clipboard errors
  }
}

async function loadAll(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  let invitesOk = false
  try {
    const outcome = await settlePanelLoads([
      {
        label: '邀请列表',
        run: () => store.api.listSocialInvites(),
        onSuccess: (res) => {
          invites.value = res.items ?? []
          invitesLoaded.value = true
          invitesOk = true
        },
      },
      {
        label: '协作空间列表',
        run: () => store.api.listAdminSpaces(),
        onSuccess: (res) => {
          spaces.value = res.items ?? []
        },
      },
    ])
    invitesLoadFailed.value = !invitesOk
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
  } finally {
    loading.value = false
  }
}

const showInvitesEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: invitesLoaded.value,
    hasError: invitesLoadFailed.value,
    itemCount: filteredInvites.value.length,
  }),
)

async function handleCreateInvite(): Promise<void> {
  creating.value = true
  setStatus(null, null)
  try {
    const expNum = Number.parseInt(expiresInHours.value, 10)
    const maxNum = Number.parseInt(maxUses.value, 10)
    const created = await store.api.createSocialInvite({
      space_id: spaceId.value || undefined,
      label: label.value.trim() || undefined,
      default_role: defaultRole.value,
      expires_in_hours: Number.isFinite(expNum) && expNum > 0 ? expNum : undefined,
      max_uses: Number.isFinite(maxNum) && maxNum > 0 ? maxNum : undefined,
      require_approval: requireApproval.value,
    })
    latestInvite.value = created
    invites.value = [created, ...invites.value]
    label.value = ''
    setStatus(`已创建邀请链接与 6 位邀请码 ${created.code}。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    creating.value = false
  }
}

async function handleRevoke(inv: SocialInviteItem): Promise<void> {
  revokingId.value = inv.id
  setStatus(null, null)
  try {
    const res = await store.api.revokeSocialInvite(inv.id)
    invites.value = invites.value.map((item) =>
      item.id === inv.id
        ? { ...item, status: 'revoked', revoked_at: res.revoked_at ?? Date.now() }
        : item,
    )
    if (latestInvite.value?.id === inv.id) {
      latestInvite.value = { ...latestInvite.value, status: 'revoked' }
    }
    setStatus(`已撤销邀请码 ${inv.code}，后续无法继续兑换加入。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    revokingId.value = null
  }
}

onMounted(() => {
  void loadAll()
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-invites">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="invites-error-banner">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span>{{ feedbackError }}</span>
            <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
              <RefreshCw :size="12" />
              <span>重试</span>
            </UiButton>
          </div>
        </UiAlert>
      </div>
    </Transition>
    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert>
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- KPI Row -->
    <div class="field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">生效中的邀请</span>
        <span class="metric-value mt-1">{{ activeCount }}</span>
      </div>
      <div class="metric-tile">
        <span class="metric-label">历史邀请总数</span>
        <span class="metric-value mt-1">{{ invites.length }}</span>
      </div>
      <div class="metric-tile">
        <span class="metric-label">累计成功兑换次数</span>
        <span class="metric-value mt-1">{{ totalRedemptions }}</span>
      </div>
    </div>

    <!-- Card 1: Create New Invite Link & 6-Digit Code -->
    <section class="settings-group-card" data-testid="create-invite-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <Link2 :size="15" />
            <span>签发邀请链接与 6 位快捷邀请码</span>
          </h2>
          <p class="settings-group-desc">
            支持指定目标空间、默认角色、使用次数上限、过期时间以及入站管理员审批开关。
          </p>
        </div>
        <UiBadge variant="secondary">6-Digit + Link + Local QR</UiBadge>
      </div>

      <form @submit.prevent="handleCreateInvite">
        <div class="settings-group-body">
          <div class="field-grid-3">
            <div class="field-stack">
              <span class="field-label">目标空间</span>
              <UiSelectField
                v-model="spaceId"
                :options="spaceSelectOptions"
                aria-label="目标空间"
                :disabled="creating"
              />
            </div>
            <div class="field-stack">
              <span class="field-label">默认分配角色</span>
              <UiSelectField
                v-model="defaultRole"
                :options="roleOptions"
                aria-label="默认分配角色"
                :disabled="creating"
              />
            </div>
            <div class="field-stack">
              <span class="field-label">备注标签（可选）</span>
              <UiInput
                v-model="label"
                placeholder="例如：Q2 研发校招批次"
                :disabled="creating"
                data-testid="invite-label-input"
              />
            </div>
          </div>

          <div class="field-grid-2">
            <div class="field-stack">
              <span class="field-label">有效期（小时，留空或 0 为永久）</span>
              <UiInput
                v-model="expiresInHours"
                type="number"
                placeholder="72"
                :disabled="creating"
                data-testid="invite-expires-input"
              />
            </div>
            <div class="field-stack">
              <span class="field-label">最大使用次数（留空或 0 为不限）</span>
              <UiInput
                v-model="maxUses"
                type="number"
                placeholder="20"
                :disabled="creating"
                data-testid="invite-max-uses-input"
              />
            </div>
          </div>

          <div class="settings-row">
            <div>
              <div class="field-label">需要管理员审批后方可进入</div>
              <div class="field-hint">
                开启后，成员使用此邀请链接或 6 位码兑换时将进入「成员与准入审批」待审核队列。
              </div>
            </div>
            <UiSwitch
              v-model="requireApproval"
              :disabled="creating"
              aria-label="邀请需管理员审批"
              data-testid="invite-require-approval-switch"
            />
          </div>

          <!-- Latest generated invite highlight -->
          <Transition name="console-card">
            <div
              v-if="latestInvite"
              :key="latestInvite.id"
              class="rounded-[var(--radius-control-md)] border border-[var(--border-default)] bg-[var(--surface-section)] p-4 flex flex-wrap items-center justify-between gap-3"
              data-testid="latest-invite-banner"
            >
              <div class="flex items-center gap-3 min-w-0 flex-1">
                <span class="code-badge-6" data-testid="latest-invite-code">
                  {{ latestInvite.code }}
                </span>
                <div class="min-w-0">
                  <div class="text-xs font-semibold text-[var(--text-primary)]">
                    最新邀请已签发（{{ latestInvite.default_role }}
                    <template v-if="latestInvite.require_approval"> · 需审批</template>）
                  </div>
                  <div class="mono-code text-[11px] text-[var(--text-muted)] truncate">
                    {{ resolveFullUrl(latestInvite) }}
                  </div>
                </div>
              </div>
              <div class="flex flex-wrap items-center gap-2">
                <UiButton
                  variant="outline"
                  size="sm"
                  @click="copyText(latestInvite.code, `latest-code-${latestInvite.id}`)"
                >
                  <Check v-if="copiedKey === `latest-code-${latestInvite.id}`" :size="13" />
                  <Copy v-else :size="13" />
                  <span>{{ copiedKey === `latest-code-${latestInvite.id}` ? '已复制码' : '复制 6 位码' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="sm"
                  @click="copyText(resolveFullUrl(latestInvite), `latest-url-${latestInvite.id}`)"
                >
                  <Check v-if="copiedKey === `latest-url-${latestInvite.id}`" :size="13" />
                  <Link2 v-else :size="13" />
                  <span>{{ copiedKey === `latest-url-${latestInvite.id}` ? '已复制链接' : '复制链接' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="sm"
                  data-testid="latest-invite-qr-btn"
                  @click="qrTarget = latestInvite"
                >
                  <QrCode :size="13" />
                  <span>二维码</span>
                </UiButton>
              </div>
            </div>
          </Transition>
        </div>

        <div class="settings-group-footer">
          <span class="text-xs text-[var(--text-muted)]">
            调用 <code>POST /api/v1/invites</code>
          </span>
          <UiButton
            type="submit"
            size="sm"
            :disabled="creating"
            data-testid="create-invite-submit"
          >
            <Plus :size="13" />
            <span>{{ creating ? '签发中...' : '生成邀请链接与邀请码' }}</span>
          </UiButton>
        </div>
      </form>
    </section>

    <!-- Card 2: Live Invites List & Redemption Logs -->
    <section class="settings-group-card" data-testid="invites-list-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">邀请列表与兑换审计日志</h2>
          <p class="settings-group-desc">
            查看全部生效、过期及已撤销邀请，展开查看真实兑换使用记录。
          </p>
        </div>
        <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
          <RefreshCw :size="13" />
          <span>刷新列表</span>
        </UiButton>
      </div>

      <div class="settings-group-body">
        <div class="console-toolbar">
          <div class="console-toolbar-filter">
            <UiSelectField
              v-model="statusFilter"
              :options="statusFilterOptions"
              aria-label="按邀请状态筛选"
            />
          </div>
          <div class="console-toolbar-filter">
            <UiSelectField
              v-model="spaceFilter"
              :options="spaceFilterOptions"
              aria-label="按空间筛选"
            />
          </div>
          <div class="ml-auto text-xs text-[var(--text-muted)]">
            共 {{ filteredInvites.length }} 条记录
          </div>
        </div>

        <div
          v-if="showInvitesEmpty"
          class="text-xs text-[var(--text-muted)] py-8 text-center"
          data-testid="invites-empty"
        >
          暂无匹配的邀请记录。
        </div>

        <div
          v-else-if="invitesLoadFailed && invites.length === 0"
          class="text-xs text-[var(--text-secondary)] py-8 text-center flex flex-col items-center gap-2"
          data-testid="invites-error-state"
        >
          <span>无法加载邀请列表，请重试。</span>
          <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
            <RefreshCw :size="12" />
            <span>重试</span>
          </UiButton>
        </div>

        <div v-else-if="filteredInvites.length > 0" class="flex flex-col gap-3" data-testid="invites-list">
          <div
            v-for="inv in filteredInvites"
            :key="inv.id"
            class="rounded-[var(--radius-control-md)] border border-[var(--border-card)] bg-[var(--bg-primary)] overflow-hidden"
            :data-testid="`invite-row-${inv.id}`"
          >
            <div class="p-3.5 flex flex-wrap items-center justify-between gap-3">
              <div class="flex flex-wrap items-center gap-3 min-w-0 flex-1">
                <span class="code-badge-6">{{ inv.code }}</span>
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="text-[13px] font-semibold text-[var(--text-primary)]">
                      {{ inv.label || inv.space_name || '组织邀请' }}
                    </span>
                    <span class="status-pill" :class="statusMeta(inv.status).cls">
                      <span>{{ statusMeta(inv.status).label }}</span>
                    </span>
                    <UiBadge variant="secondary">{{ inv.default_role }}</UiBadge>
                    <UiBadge v-if="inv.require_approval" variant="outline">需审批</UiBadge>
                    <UiBadge v-if="inv.space_name" variant="outline">{{ inv.space_name }}</UiBadge>
                  </div>
                  <div class="text-[11px] text-[var(--text-muted)] mt-1 flex flex-wrap gap-x-3 gap-y-0.5">
                    <span>
                      已用 {{ inv.uses_count }} / {{ inv.max_uses ? inv.max_uses : '∞' }}
                    </span>
                    <span>过期：{{ formatTime(inv.expires_at) }}</span>
                    <span v-if="inv.created_by_name">创建人：{{ inv.created_by_name }}</span>
                    <span>创建于：{{ formatTime(inv.created_at) }}</span>
                  </div>
                </div>
              </div>

              <div class="flex flex-wrap items-center gap-1.5 shrink-0">
                <UiButton
                  variant="outline"
                  size="xs"
                  @click="copyText(inv.code, `code-${inv.id}`)"
                >
                  <Check v-if="copiedKey === `code-${inv.id}`" :size="12" />
                  <Copy v-else :size="12" />
                  <span>{{ copiedKey === `code-${inv.id}` ? '已复制' : '复制码' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="xs"
                  @click="copyText(resolveFullUrl(inv), `url-${inv.id}`)"
                >
                  <Check v-if="copiedKey === `url-${inv.id}`" :size="12" />
                  <Link2 v-else :size="12" />
                  <span>{{ copiedKey === `url-${inv.id}` ? '已复制' : '复制链接' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="xs"
                  :data-testid="`invite-qr-btn-${inv.id}`"
                  @click="qrTarget = inv"
                >
                  <QrCode :size="12" />
                  <span>二维码</span>
                </UiButton>
                <UiButton
                  variant="ghost"
                  size="xs"
                  :data-testid="`invite-logs-btn-${inv.id}`"
                  @click="toggleLog(inv.id)"
                >
                  <ChevronDown v-if="expandedLogIds[inv.id]" :size="12" />
                  <ChevronRight v-else :size="12" />
                  <History :size="12" />
                  <span>记录 ({{ inv.redemptions?.length ?? 0 }})</span>
                </UiButton>
                <UiButton
                  v-if="inv.status === 'active'"
                  variant="destructive"
                  size="xs"
                  :disabled="revokingId === inv.id"
                  :data-testid="`invite-revoke-btn-${inv.id}`"
                  @click="handleRevoke(inv)"
                >
                  <Ban :size="12" />
                  <span>{{ revokingId === inv.id ? '撤销中...' : '撤销' }}</span>
                </UiButton>
              </div>
            </div>

            <!-- Expandable Redemption Log -->
            <div v-if="expandedLogIds[inv.id]" class="console-expand-panel">
              <div class="text-xs font-semibold text-[var(--text-secondary)] mb-2">
                真实兑换使用记录 ({{ inv.redemptions?.length ?? 0 }})
              </div>
              <div
                v-if="!inv.redemptions || inv.redemptions.length === 0"
                class="text-xs text-[var(--text-muted)] py-2"
              >
                该邀请尚未被任何成员兑换使用。
              </div>
              <div v-else class="console-table-wrap">
                <table class="console-table">
                  <thead>
                    <tr>
                      <th>兑换成员</th>
                      <th>状态</th>
                      <th>审批单号</th>
                      <th>兑换时间</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr v-for="(log, idx) in inv.redemptions" :key="log.id || `${inv.id}-${idx}`">
                      <td>
                        <span class="font-medium text-[var(--text-primary)]">
                          {{ log.user_display_name || log.user_handle || log.user_id || '未知成员' }}
                        </span>
                        <span v-if="log.user_handle" class="text-xs text-[var(--text-muted)] ml-1">
                          @{{ log.user_handle }}
                        </span>
                      </td>
                      <td>
                        <UiBadge variant="outline">{{ redemptionStatusLabel(log.status) }}</UiBadge>
                      </td>
                      <td class="mono-code text-xs text-[var(--text-muted)]">
                        {{ log.admission_id || '—' }}
                      </td>
                      <td class="text-xs text-[var(--text-muted)]">
                        {{ formatTime(log.redeemed_at) }}
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Local Crisp SVG QR Modal -->
    <QrCodeModal
      :open="Boolean(qrTarget)"
      :title="`邀请二维码 · ${qrTarget?.label || qrTarget?.space_name || '加入组织'}`"
      subtitle="扫码或使用下方 6 位快捷邀请码即可加入自托管组织"
      :value="qrTarget ? resolveFullUrl(qrTarget) : ''"
      :code="qrTarget?.code"
      :badge="qrTarget?.default_role"
      :footnote="
        qrTarget?.require_approval
          ? '此邀请已开启管理员审批，扫码提交后需管理员在准入队列中通过。'
          : '使用本地 SVG 离线渲染，不依赖任何第三方二维码服务。'
      "
      @close="qrTarget = null"
    />
  </div>
</template>
