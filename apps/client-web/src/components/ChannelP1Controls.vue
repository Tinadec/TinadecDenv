<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Ban, History, LogOut, Search, ShieldCheck, Sparkles, Trash2, UserMinus, UserPen } from '@lucide/vue'
import { UiButton, UiInput, UiSelectField, UiTextarea } from '@denv/tinadec-ui/ui'
import {
  explainChannelPermissions,
  getChannelWelcomeConfig,
  putChannelWelcomeConfig,
  type PolicyDecision,
} from '../lib/p2Api'
import {
  banChannelMember,
  deleteActiveChannel,
  getMyChannelNickname,
  kickChannelMember,
  leaveActiveChannel,
  listChannelAuditLogs,
  listChannelBans,
  setMyChannelNickname,
  unbanChannelMember,
  type ChannelBanItem,
} from '../lib/p1Api'
import type { AdminMemberDto } from '@denv/ui-core/socialAdminClient'

const props = defineProps<{
  channelName: string
  isAdmin: boolean
  isOwner: boolean
  members: AdminMemberDto[]
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
  (e: 'left-or-deleted'): void
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const busy = ref(false)
const notice = ref('')
const error = ref('')
const nickname = ref('')
const memberSearch = ref('')
const banReason = ref('')
const bans = ref<ChannelBanItem[]>([])
const audits = ref<Array<{ id: string; action: string; actor_handle: string; resource_type: string; resource_id: string; status: string; created_at: number }>>([])
const confirmDeleteName = ref('')
const permExplain = ref<PolicyDecision | null>(null)
const explainAction = ref('im.send_message')
const explainResourceKind = ref('space')
const explainResourceId = ref('')
const explainActionOptions = computed(() => [
  { value: 'im.send_message', label: copy('发送消息 (im.send_message)', 'Send message') },
  { value: 'im.mention_everyone', label: copy('提及全体 (im.mention_everyone)', 'Mention @everyone') },
  { value: 'manage_channel', label: copy('管理频道 (manage_channel)', 'Manage channel') },
  { value: 'manage_members', label: copy('管理成员 (manage_members)', 'Manage members') },
  { value: 'manage_roles', label: copy('管理角色 (manage_roles)', 'Manage roles') },
  { value: 'agent.invoke', label: copy('调用 AI 伙伴 (agent.invoke)', 'Invoke AI agent') },
])
const explainKindOptions = computed(() => [
  { value: 'space', label: copy('频道 (space)', 'Channel (space)') },
  { value: 'conversation', label: copy('群聊 (conversation)', 'Group (conversation)') },
  { value: 'project', label: copy('项目 (project)', 'Project') },
])
const welcomeMsg = ref('')
const welcomeConvIds = ref('')

const filteredMembers = computed(() => {
  const q = memberSearch.value.trim().toLowerCase()
  if (!q) return props.members
  return props.members.filter((m) =>
    `${m.display_name || ''} ${m.handle || ''} ${m.user_id || ''}`.toLowerCase().includes(q),
  )
})

async function loadData(): Promise<void> {
  try {
    const nickRes = await getMyChannelNickname().catch(() => ({ nickname: '' }))
    nickname.value = nickRes.nickname || ''
    if (props.isAdmin) {
      const [banRes, audRes, welRes] = await Promise.all([
        listChannelBans().catch(() => ({ items: [] })),
        listChannelAuditLogs(25).catch(() => ({ items: [] })),
        getChannelWelcomeConfig().catch(() => null),
      ])
      bans.value = banRes.items ?? []
      audits.value = audRes.items ?? []
      if (welRes) {
        welcomeMsg.value = welRes.welcome_message || ''
        welcomeConvIds.value = (welRes.default_conversation_ids ?? []).join(', ')
      }
    }
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

watch(() => props.channelName, () => {
  void loadData()
}, { immediate: true })

async function saveNickname(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await setMyChannelNickname(nickname.value.trim())
    notice.value = copy('频道内昵称已保存（不影响全局资料）', 'Channel nickname saved')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleKick(m: AdminMemberDto): Promise<void> {
  if (busy.value) return
  if (typeof window !== 'undefined' && !window.confirm(copy(`确认仅从此频道移出「${m.display_name || m.handle}」？（不封禁全局账号）`, `Kick ${m.display_name || m.handle} from this channel?`))) return
  busy.value = true
  error.value = ''
  try {
    await kickChannelMember(String(m.user_id))
    notice.value = copy('已将该成员移出本频道', 'Member removed from channel')
    emit('refresh')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleBan(m: AdminMemberDto): Promise<void> {
  if (busy.value) return
  const reason = banReason.value.trim() || copy('管理员封禁', 'Banned by admin')
  if (typeof window !== 'undefined' && !window.confirm(copy(`确认封禁并移出「${m.display_name || m.handle}」？其无法通过邀请重新加入。`, `Ban & remove ${m.display_name || m.handle}?`))) return
  busy.value = true
  error.value = ''
  try {
    await banChannelMember(String(m.user_id), reason, true)
    banReason.value = ''
    notice.value = copy('已封禁该成员', 'Member banned')
    await loadData()
    emit('refresh')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleUnban(userId: string): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await unbanChannelMember(userId)
    bans.value = bans.value.filter((b) => b.user_id !== userId)
    notice.value = copy('已解除封禁', 'Unbanned')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleLeaveChannel(): Promise<void> {
  if (busy.value) return
  if (typeof window !== 'undefined' && !window.confirm(copy(`确认退出频道「${props.channelName}」？`, `Leave channel "${props.channelName}"?`))) return
  busy.value = true
  error.value = ''
  try {
    await leaveActiveChannel()
    notice.value = copy('已退出频道', 'Left channel')
    emit('left-or-deleted')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleDeleteChannel(): Promise<void> {
  if (busy.value) return
  if (confirmDeleteName.value.trim() !== props.channelName.trim()) {
    error.value = copy('请输入完整频道名称以确认解散', 'Enter exact channel name to confirm')
    return
  }
  busy.value = true
  error.value = ''
  try {
    await deleteActiveChannel(confirmDeleteName.value.trim())
    notice.value = copy('频道已解散', 'Channel dissolved')
    emit('left-or-deleted')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleExplainPerms(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    permExplain.value = await explainChannelPermissions({
      resource_kind: explainResourceKind.value,
      resource_id: explainResourceId.value.trim(),
      action: explainAction.value,
    })
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function saveWelcomeConfig(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    const ids = welcomeConvIds.value
      .split(/[\s,，]+/)
      .map((s) => s.trim())
      .filter(Boolean)
    await putChannelWelcomeConfig({
      welcome_message: welcomeMsg.value.trim(),
      default_conversation_ids: ids,
    })
    notice.value = copy('欢迎语与默认入群群组已保存', 'Welcome config saved')
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

function fmtTime(ms: number): string {
  try {
    return new Date(ms).toLocaleString(locale.value || 'zh-CN')
  } catch {
    return ''
  }
}
</script>

<template>
  <div class="cp1-wrap" data-testid="channel-p1-controls">
    <p v-if="error" class="cp1-error" role="alert">{{ error }}</p>
    <p v-if="notice" class="cp1-notice" role="status">{{ notice }}</p>

    <!-- Channel-scoped nickname -->
    <section class="cp1-card">
      <div class="cp1-title"><UserPen :size="13" aria-hidden="true" /> {{ copy('我的频道内昵称', 'My channel nickname') }}</div>
      <div class="cp1-row">
        <UiInput v-model="nickname" :placeholder="copy('仅在此频道内生效（留空沿用全局昵称）', 'Channel-only nickname')" />
        <UiButton variant="outline" size="sm" :disabled="busy" @click="saveNickname">{{ copy('保存', 'Save') }}</UiButton>
      </div>
    </section>

    <!-- Permission Explain (powered by unified POST /api/v1/permissions/explain) -->
    <section class="cp1-card" data-testid="channel-perm-explain">
      <div class="cp1-row-between">
        <div class="cp1-title"><ShieldCheck :size="13" aria-hidden="true" /> {{ copy('权限决策链排查 (PolicyEngine)', 'Permission decision tracer') }}</div>
        <UiButton variant="outline" size="xs" :disabled="busy" @click="handleExplainPerms">{{ copy('解释原因', 'Explain') }}</UiButton>
      </div>
      <div class="cp1-row">
        <UiSelectField v-model="explainAction" :options="explainActionOptions" :aria-label="copy('测试动作', 'Action')" />
        <UiSelectField v-model="explainResourceKind" :options="explainKindOptions" :aria-label="copy('资源类型', 'Resource kind')" />
        <UiInput v-model="explainResourceId" :placeholder="copy('目标 ID（留空为当前频道）', 'Resource ID (optional)')" />
      </div>
      <div v-if="permExplain" class="cp1-muted" style="line-height:1.55">
        <div>
          <strong>{{ permExplain.allowed ? copy('允许 (ALLOW)', 'ALLOWED') : copy('拒绝 (DENY)', 'DENIED') }}</strong>
          <span> — {{ copy('命中层', 'Layer') }}: <code>{{ permExplain.matched_layer }}</code></span>
          <span v-if="permExplain.reason_code">, <code>{{ permExplain.reason_code }}</code></span>
        </div>
        <div v-if="permExplain.explanation">{{ permExplain.explanation }}</div>
        <ul v-if="permExplain.trace?.length" style="margin:6px 0 0 16px;padding:0;font-size:11px;">
          <li v-for="(step, idx) in permExplain.trace" :key="idx">
            <code>{{ step.layer }}</code>: {{ step.matched ? copy('命中', 'matched') : copy('跳过', 'skip') }} — {{ step.detail }}
          </li>
        </ul>
      </div>
    </section>

    <!-- Admin: member search, single-channel kick & ban list -->
    <template v-if="isAdmin">
      <section class="cp1-card" data-testid="channel-welcome-config">
        <div class="cp1-title"><Sparkles :size="13" aria-hidden="true" /> {{ copy('新成员欢迎语与默认入群群组', 'Welcome message & default groups') }}</div>
        <UiTextarea v-model="welcomeMsg" :rows="2" :placeholder="copy('新成员通过邀请加入时显示的欢迎语', 'Welcome text for new members')" />
        <div class="cp1-row">
          <UiInput v-model="welcomeConvIds" :placeholder="copy('默认自动加入的群 ID（逗号分隔）', 'Default conversation IDs (comma-separated)')" />
          <UiButton variant="outline" size="sm" :disabled="busy" @click="saveWelcomeConfig">{{ copy('保存', 'Save') }}</UiButton>
        </div>
      </section>
      <section class="cp1-card">
        <div class="cp1-title"><Search :size="13" aria-hidden="true" /> {{ copy('成员快速检索与移出/封禁', 'Search, kick & ban members') }}</div>
        <div class="cp1-row">
          <UiInput v-model="memberSearch" :placeholder="copy('搜索昵称 / @handle / ID…', 'Search name / handle / ID…')" />
          <UiInput v-model="banReason" :placeholder="copy('封禁原因（可选）', 'Ban reason (optional)')" />
        </div>
        <ul class="cp1-list">
          <li v-for="m in filteredMembers.slice(0, 20)" :key="String(m.user_id)" class="cp1-row-between">
            <span>{{ m.display_name || m.handle }} <small class="cp1-muted">({{ m.base_role }})</small></span>
            <div v-if="m.base_role !== 'owner'" class="cp1-row">
              <UiButton variant="outline" size="xs" :disabled="busy" @click="handleKick(m)">
                <UserMinus :size="12" /> {{ copy('移出', 'Kick') }}
              </UiButton>
              <UiButton variant="ghost" size="xs" :disabled="busy" @click="handleBan(m)">
                <Ban :size="12" /> {{ copy('封禁', 'Ban') }}
              </UiButton>
            </div>
          </li>
        </ul>
      </section>

      <section class="cp1-card">
        <div class="cp1-title"><Ban :size="13" aria-hidden="true" /> {{ copy('封禁名单', 'Ban list') }} ({{ bans.length }})</div>
        <p v-if="!bans.length" class="cp1-muted">{{ copy('当前无封禁成员', 'No banned users') }}</p>
        <ul v-else class="cp1-list">
          <li v-for="b in bans" :key="b.id" class="cp1-row-between">
            <span>{{ b.user_id }} <small class="cp1-muted">· {{ b.reason || copy('未填原因', 'No reason') }}</small></span>
            <UiButton variant="outline" size="xs" :disabled="busy" @click="handleUnban(b.user_id)">
              {{ copy('解封', 'Unban') }}
            </UiButton>
          </li>
        </ul>
      </section>

      <section class="cp1-card">
        <div class="cp1-title"><History :size="13" aria-hidden="true" /> {{ copy('最近管理操作审计', 'Recent audit logs') }}</div>
        <p v-if="!audits.length" class="cp1-muted">{{ copy('暂无操作记录', 'No audit events') }}</p>
        <ul v-else class="cp1-list cp1-audits">
          <li v-for="a in audits" :key="a.id" class="cp1-row-between">
            <span class="cp1-mono">{{ a.action }} <small class="cp1-muted">by {{ a.actor_handle || 'system' }}</small></span>
            <small class="cp1-muted">{{ fmtTime(a.created_at) }}</small>
          </li>
        </ul>
      </section>
    </template>

    <!-- Danger zone: Leave / Dissolve -->
    <section class="cp1-card cp1-danger">
      <div class="cp1-title">{{ copy('危险操作', 'Danger zone') }}</div>
      <div class="cp1-row-between">
        <span class="cp1-muted">{{ copy('退出当前频道（唯一拥有者需先转让所有权）', 'Leave this channel (last owner must transfer first)') }}</span>
        <UiButton variant="outline" size="sm" :disabled="busy" @click="handleLeaveChannel">
          <LogOut :size="13" /> {{ copy('退出频道', 'Leave') }}
        </UiButton>
      </div>
      <div v-if="isOwner" class="cp1-row">
        <UiInput v-model="confirmDeleteName" :placeholder="copy(`输入「${channelName}」确认解散`, `Type '${channelName}' to dissolve`)" />
        <UiButton variant="destructive" size="sm" :disabled="busy || confirmDeleteName.trim() !== channelName.trim()" @click="handleDeleteChannel">
          <Trash2 :size="13" /> {{ copy('解散频道', 'Dissolve') }}
        </UiButton>
      </div>
    </section>
  </div>
</template>

<style scoped>
.cp1-wrap { display: flex; flex-direction: column; gap: 10px; }
.cp1-card { border: 1px solid var(--border-subtle); border-radius: 8px; padding: 12px; display: flex; flex-direction: column; gap: 8px; }
.cp1-danger { border-color: color-mix(in srgb, var(--accent-danger, #ef4444) 40%, var(--border-subtle)); }
.cp1-title { font-size: 12.5px; font-weight: 600; display: inline-flex; align-items: center; gap: 6px; color: var(--text-primary); }
.cp1-muted { font-size: 11.5px; color: var(--text-secondary); margin: 0; }
.cp1-error { font-size: 12px; color: var(--accent-danger, #ef4444); margin: 0; }
.cp1-notice { font-size: 12px; color: var(--accent-primary, #3b82f6); margin: 0; }
.cp1-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.cp1-row-between { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 12px; }
.cp1-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 6px; max-height: 220px; overflow-y: auto; }
.cp1-audits { max-height: 180px; }
.cp1-mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 11.5px; }
</style>
