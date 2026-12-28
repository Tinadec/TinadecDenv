<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Bot, Check, Clock, Copy, Link2, Pin, Shield, UserCheck, X } from '@lucide/vue'
import { UiButton, UiInput, UiSelectField, UiSwitch } from '@denv/tinadec-ui/ui'
import {
  getConversationP2Policy,
  purgeConversationTTL,
  putConversationP2Policy,
  type HistoryVisibility,
} from '../lib/p2Api'
import {
  createGroupInviteLink,
  decideGroupJoinRequest,
  getGroupAiPolicy,
  listGroupJoinRequests,
  listPinnedMessages,
  patchGroupMemberRole,
  putGroupAiPolicy,
  transferGroupOwnership,
  type GroupJoinRequestItem,
  type PinnedMessageItem,
} from '../lib/p1Api'
import type { ConversationMemberDetailDto } from '../lib/realApi'

const props = defineProps<{
  convId: string
  description?: string
  visibility?: string
  canManage: boolean
  isOwner: boolean
  selfUserId: string
  members: ConversationMemberDetailDto[]
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const notice = ref('')
const error = ref('')
const pinnedItems = ref<PinnedMessageItem[]>([])
const joinRequests = ref<GroupJoinRequestItem[]>([])
const inviteCode = ref('')
const inviteRequireApproval = ref(false)
const companionPolicy = ref<'all' | 'allowlist' | 'none'>('all')
const autonomousAgentIds = ref<string[]>([])
const historyVisibility = ref<HistoryVisibility>('all')
const messageTtlDays = ref('0')
const busy = ref(false)

const historyOptions = computed(() => [
  { value: 'all', label: copy('全部历史消息', 'All history') },
  { value: 'recent_100', label: copy('仅最近 100 条', 'Recent 100 messages') },
  { value: 'since_join', label: copy('仅入群后消息', 'Since joining') },
])

const agentMembers = computed(() =>
  props.members.filter((m) => m.member_kind === 'agent' || m.member_kind === 'companion'),
)
const humanMembers = computed(() => props.members.filter((m) => m.member_kind === 'user'))

function memberId(m: ConversationMemberDetailDto): string {
  return (m as unknown as { member_id?: string; user_id?: string }).member_id ||
    (m as unknown as { user_id?: string }).user_id ||
    ''
}

function memberDisplay(m: ConversationMemberDetailDto): string {
  return (m as unknown as { display_name?: string; name?: string; handle?: string }).display_name ||
    (m as unknown as { name?: string }).name ||
    (m as unknown as { handle?: string }).handle ||
    memberId(m)
}

async function loadAll(): Promise<void> {
  if (!props.convId) return
  error.value = ''
  try {
    const [pinRes, aiRes, p2Res] = await Promise.all([
      listPinnedMessages(props.convId).catch(() => ({ items: [] })),
      getGroupAiPolicy(props.convId).catch(() => null),
      getConversationP2Policy(props.convId).catch(() => null),
    ])
    pinnedItems.value = pinRes.items ?? []
    if (aiRes) {
      companionPolicy.value = aiRes.companion_policy
      autonomousAgentIds.value = aiRes.autonomous_agent_ids ?? []
    }
    if (p2Res) {
      historyVisibility.value = p2Res.history_visibility
      messageTtlDays.value = String(Math.round((p2Res.message_ttl_seconds || 0) / 86400))
    }
    if (props.canManage) {
      const jrRes = await listGroupJoinRequests(props.convId).catch(() => ({ items: [] }))
      joinRequests.value = (jrRes.items ?? []).filter((r) => r.status === 'pending')
    } else {
      joinRequests.value = []
    }
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

watch(() => props.convId, () => {
  inviteCode.value = ''
  notice.value = ''
  void loadAll()
}, { immediate: true })

async function generateInvite(): Promise<void> {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    const res = await createGroupInviteLink(props.convId, {
      expires_in_hours: 168,
      require_approval: inviteRequireApproval.value,
      label: `group:${props.convId}`,
    })
    inviteCode.value = res.invite.code || res.invite.token
    notice.value = copy('群专属邀请码已生成（7天有效）', 'Group invite code created (7d)')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function copyInviteCode(): Promise<void> {
  if (!inviteCode.value) return
  try {
    await navigator.clipboard.writeText(inviteCode.value)
    notice.value = copy('已复制邀请码', 'Copied invite code')
  } catch {
    error.value = copy('复制失败', 'Copy failed')
  }
}

async function handleJoinDecision(reqId: string, approve: boolean): Promise<void> {
  if (busy.value) return
  busy.value = true
  try {
    await decideGroupJoinRequest(props.convId, reqId, approve)
    joinRequests.value = joinRequests.value.filter((r) => r.id !== reqId)
    notice.value = approve ? copy('已批准入群', 'Approved') : copy('已拒绝申请', 'Rejected')
    if (approve) emit('refresh')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function toggleAdminRole(m: ConversationMemberDetailDto): Promise<void> {
  const id = memberId(m)
  if (!id || busy.value) return
  const nextRole = m.role === 'admin' ? 'member' : 'admin'
  busy.value = true
  try {
    await patchGroupMemberRole(props.convId, id, nextRole)
    notice.value = nextRole === 'admin' ? copy('已设为群管理员', 'Promoted to admin') : copy('已取消群管理员', 'Demoted to member')
    emit('refresh')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleTransfer(m: ConversationMemberDetailDto): Promise<void> {
  const id = memberId(m)
  if (!id || busy.value) return
  if (typeof window !== 'undefined' && !window.confirm(copy(`确认将群主转让给「${memberDisplay(m)}」？转让后你将变为群管理员。`, `Transfer group ownership to ${memberDisplay(m)}?`))) return
  busy.value = true
  try {
    await transferGroupOwnership(props.convId, id)
    notice.value = copy('群主已转让', 'Ownership transferred')
    emit('refresh')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function saveP2Policy(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    const days = Math.max(0, Math.min(365, Number.parseInt(messageTtlDays.value, 10) || 0))
    await putConversationP2Policy(props.convId, {
      history_visibility: historyVisibility.value,
      message_ttl_seconds: days * 86400,
    })
    notice.value = copy('历史可见范围与 TTL 策略已保存', 'History & TTL policy saved')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function handlePurgeTTL(): Promise<void> {
  if (typeof window !== 'undefined' && !window.confirm(copy('确认立即清理超过 TTL 的非置顶消息？', 'Purge expired non-pinned messages now?'))) return
  busy.value = true
  error.value = ''
  try {
    const res = await purgeConversationTTL(props.convId)
    notice.value = copy(`已清理 ${res.purged} 条过期消息`, `Purged ${res.purged} expired message(s)`)
    emit('refresh')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function toggleAutonomous(agentId: string, enabled: boolean): Promise<void> {
  const next = enabled
    ? [...new Set([...autonomousAgentIds.value, agentId])]
    : autonomousAgentIds.value.filter((id) => id !== agentId)
  autonomousAgentIds.value = next
  try {
    await putGroupAiPolicy(props.convId, { autonomous_agent_ids: next })
    notice.value = copy('AI 自主监听策略已更新', 'AI autonomous policy updated')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}
</script>

<template>
  <div class="gp1-wrap" data-testid="group-p1-controls">
    <!-- Visible to all members: description & visibility -->
    <div v-if="description || visibility" class="gp1-card">
      <div class="gp1-row-between">
        <span class="gp1-label">{{ copy('群聊信息', 'Group info') }}</span>
        <span class="gp1-badge">{{ visibility === 'private' ? copy('私密群', 'Private') : copy('公开群', 'Public') }}</span>
      </div>
      <p v-if="description" class="gp1-desc">{{ description }}</p>
    </div>

    <p v-if="error" class="gp1-error" role="alert">{{ error }}</p>
    <p v-if="notice" class="gp1-notice" role="status">{{ notice }}</p>

    <!-- Full pinned messages list (all history, no 50-message blind spot) -->
    <div class="gp1-card" data-testid="group-pinned-list">
      <div class="gp1-row-between">
        <span class="gp1-label"><Pin :size="12" aria-hidden="true" /> {{ copy('全部置顶消息', 'All pinned messages') }}</span>
        <span class="gp1-meta">{{ pinnedItems.length }}</span>
      </div>
      <p v-if="!pinnedItems.length" class="gp1-muted">{{ copy('暂无置顶消息', 'No pinned messages') }}</p>
      <ul v-else class="gp1-list">
        <li v-for="item in pinnedItems" :key="item.id" class="gp1-pin-item">
          <span class="gp1-pin-text">{{ item.body_text || copy('[非文本消息]', '[attachment]') }}</span>
          <span class="gp1-meta">#{{ item.seq }}</span>
        </li>
      </ul>
    </div>

    <!-- Admin controls: group invite link, join requests, member role/transfer, AI autonomous policy -->
    <template v-if="canManage">
      <div class="gp1-card">
        <div class="gp1-row-between">
          <span class="gp1-label"><Link2 :size="12" aria-hidden="true" /> {{ copy('群专属邀请链接', 'Group invite link') }}</span>
          <label class="gp1-inline-toggle">
            <UiSwitch v-model="inviteRequireApproval" />
            <span>{{ copy('需审批', 'Approval') }}</span>
          </label>
        </div>
        <div class="gp1-row">
          <UiButton variant="outline" size="xs" :disabled="busy" @click="generateInvite">
            {{ copy('生成 7 天邀请码', 'Create 7d invite') }}
          </UiButton>
          <template v-if="inviteCode">
            <UiInput :model-value="inviteCode" readonly class="gp1-code" />
            <UiButton variant="ghost" size="xs" @click="copyInviteCode">
              <Copy :size="12" />
            </UiButton>
          </template>
        </div>
      </div>

      <div v-if="joinRequests.length" class="gp1-card" data-testid="group-join-requests">
        <div class="gp1-label"><UserCheck :size="12" aria-hidden="true" /> {{ copy('待审批入群申请', 'Pending join requests') }} ({{ joinRequests.length }})</div>
        <ul class="gp1-list">
          <li v-for="req in joinRequests" :key="req.id" class="gp1-row-between">
            <div>
              <strong>{{ req.display_name }}</strong>
              <span v-if="req.note" class="gp1-muted"> · {{ req.note }}</span>
            </div>
            <div class="gp1-row">
              <UiButton variant="outline" size="xs" :disabled="busy" @click="handleJoinDecision(req.id, true)">
                <Check :size="12" />
              </UiButton>
              <UiButton variant="ghost" size="xs" :disabled="busy" @click="handleJoinDecision(req.id, false)">
                <X :size="12" />
              </UiButton>
            </div>
          </li>
        </ul>
      </div>

      <div class="gp1-card">
        <div class="gp1-label"><Shield :size="12" aria-hidden="true" /> {{ copy('群角色与群主转让', 'Roles & ownership') }}</div>
        <ul class="gp1-list">
          <li v-for="m in humanMembers" :key="memberId(m)" class="gp1-row-between">
            <span>
              {{ memberDisplay(m) }}
              <span class="gp1-badge" :class="{ 'is-admin': m.role === 'admin' || m.role === 'owner' }">
                {{ m.role === 'owner' ? copy('群主', 'Owner') : m.role === 'admin' ? copy('管理员', 'Admin') : copy('成员', 'Member') }}
              </span>
            </span>
            <div v-if="m.role !== 'owner' && memberId(m) !== selfUserId" class="gp1-row">
              <UiButton variant="outline" size="xs" :disabled="busy" @click="toggleAdminRole(m)">
                {{ m.role === 'admin' ? copy('撤管理', 'Demote') : copy('设管理', 'Make admin') }}
              </UiButton>
              <UiButton v-if="isOwner" variant="ghost" size="xs" :disabled="busy" @click="handleTransfer(m)">
                {{ copy('转让', 'Transfer') }}
              </UiButton>
            </div>
          </li>
        </ul>
      </div>

      <div class="gp1-card" data-testid="group-p2-policy-card">
        <div class="gp1-label"><Clock :size="12" aria-hidden="true" /> {{ copy('新成员历史可见与自动销毁 (TTL)', 'History visibility & message TTL') }}</div>
        <div class="gp1-row">
          <UiSelectField
            v-model="historyVisibility"
            :options="historyOptions"
            :aria-label="copy('历史消息可见范围', 'History visibility')"
          />
          <UiInput v-model="messageTtlDays" type="number" class="gp1-code" :placeholder="copy('TTL 天数(0=永久)', 'TTL days')" />
          <UiButton variant="outline" size="xs" :disabled="busy" @click="saveP2Policy">
            {{ copy('保存', 'Save') }}
          </UiButton>
          <UiButton variant="ghost" size="xs" :disabled="busy" @click="handlePurgeTTL">
            {{ copy('清理过期', 'Purge') }}
          </UiButton>
        </div>
        <p class="gp1-muted">{{ copy('TTL 设为 0 表示永久保留；置顶消息不会被自动销毁。', '0 days keeps messages forever; pinned messages are never purged.') }}</p>
      </div>

      <div v-if="agentMembers.length" class="gp1-card">
        <div class="gp1-row-between">
          <span class="gp1-label"><Bot :size="12" aria-hidden="true" /> {{ copy('AI 伙伴自主监听', 'AI autonomous listening') }}</span>
          <span class="gp1-badge">{{ companionPolicy }}</span>
        </div>
        <p class="gp1-muted">{{ copy('开启后伙伴无需被 @ 也可响应群内上下文。', 'When enabled, the agent may respond without explicit @mention.') }}</p>
        <ul class="gp1-list">
          <li v-for="ag in agentMembers" :key="memberId(ag)" class="gp1-row-between">
            <span>{{ memberDisplay(ag) }}</span>
            <UiSwitch
              :model-value="autonomousAgentIds.includes(memberId(ag))"
              @update:model-value="(v) => toggleAutonomous(memberId(ag), v)"
            />
          </li>
        </ul>
      </div>
    </template>
  </div>
</template>

<style scoped>
.gp1-wrap { display: flex; flex-direction: column; gap: 8px; margin-top: 10px; }
.gp1-card { border: 1px solid var(--border-subtle); border-radius: 8px; padding: 10px; display: flex; flex-direction: column; gap: 6px; background: var(--bg-surface-secondary, transparent); }
.gp1-label { font-size: 12px; font-weight: 600; display: inline-flex; align-items: center; gap: 5px; color: var(--text-primary); }
.gp1-desc { font-size: 12px; color: var(--text-secondary); margin: 0; white-space: pre-wrap; }
.gp1-muted { font-size: 11.5px; color: var(--text-tertiary, var(--text-secondary)); margin: 0; }
.gp1-meta { font-size: 11px; color: var(--text-tertiary, var(--text-secondary)); }
.gp1-error { font-size: 12px; color: var(--accent-danger, #ef4444); margin: 0; }
.gp1-notice { font-size: 12px; color: var(--accent-primary, #3b82f6); margin: 0; }
.gp1-row { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.gp1-row-between { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.gp1-inline-toggle { display: inline-flex; align-items: center; gap: 5px; font-size: 11px; color: var(--text-secondary); }
.gp1-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 6px; }
.gp1-pin-item { display: flex; justify-content: space-between; gap: 8px; font-size: 12px; border-top: 1px dashed var(--border-subtle); padding-top: 4px; }
.gp1-pin-text { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text-secondary); }
.gp1-badge { font-size: 10.5px; padding: 1px 6px; border-radius: 999px; border: 1px solid var(--border-subtle); color: var(--text-secondary); margin-left: 4px; }
.gp1-badge.is-admin { color: var(--accent-primary, #3b82f6); border-color: var(--accent-primary, #3b82f6); }
.gp1-code { max-width: 140px; font-family: monospace; font-size: 12px; }
</style>
