<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { X } from '@lucide/vue'
import { UiButton } from '@denv/tinadec-ui/ui'
import { InlineDiffApprovalCard, type InlineDiffApproval } from '@denv/chat-kit'
import type { InteractionGateDto } from '@denv/ui-core/generated/contracts.gen'
import { decideDiffApproval } from '../lib/officeBridge'
import { requestJson, type ActionInboxItemDto } from '../lib/realApi'
import InteractionGateCard from './InteractionGateCard.vue'

interface Admission {
  id: string
  display_name: string
  handle: string
  note: string
  requested_role: string
}

interface Diff {
  approval_id: string
  space_id: string
  file_path: string
  unified_diff: string
  summary?: string
  risk_level: InlineDiffApproval['riskLevel']
  base_sha256: string
  diff_sha256: string
  nonce: string
  expires_at: number
  decision: InlineDiffApproval['decision']
}

const { item } = defineProps<{ item: ActionInboxItemDto }>()
const emit = defineEmits<{ close: []; ready: []; decided: []; unavailable: [] }>()
const { locale } = useI18n()
const copy = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const dialog = ref<HTMLDialogElement>()
const gate = ref<InteractionGateDto>()
const admission = ref<Admission>()
const diff = ref<InlineDiffApproval & { nonce: string; spaceId: string }>()
const error = ref('')
const loading = ref(false)
const busy = ref(false)
const controller = new AbortController()

function unavailable(message: string) {
  gate.value = undefined
  admission.value = undefined
  diff.value = undefined
  error.value = message
  emit('unavailable')
}

async function load() {
  loading.value = true
  error.value = ''
  const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(12_000)])
  try {
    if (controller.signal.aborted) return
    if (item.source_type === 'admission') {
      const res = await requestJson<{ items: Admission[] }>('/api/v1/admin/admissions?status=pending', { signal })
      admission.value = res.items.find((row) => row.id === item.source_id)
    } else if (item.source_type === 'interaction_gate') {
      const query = new URLSearchParams({
        space_id: item.space_id ?? '', conversation_id: item.conversation_id ?? '', decision: 'pending', limit: '200',
      })
      const res = await requestJson<{ items: InteractionGateDto[] }>(`/api/v1/office-bridge/gates?${query}`, { signal })
      gate.value = res.items.find((row) => row.gate_id === item.source_id && row.decision === 'pending')
    } else if (item.source_type === 'diff_approval' && item.space_id) {
      const url = `/api/v1/spaces/${encodeURIComponent(item.space_id)}/diff-approvals/${encodeURIComponent(item.source_id)}`
      const { approval } = await requestJson<{ approval: Diff }>(url, { signal })
      if (approval.approval_id === item.source_id && approval.space_id === item.space_id && approval.decision === 'pending') {
        diff.value = {
          approvalId: approval.approval_id, spaceId: approval.space_id, filePath: approval.file_path,
          unifiedDiff: approval.unified_diff, summary: approval.summary, riskLevel: approval.risk_level,
          baseSha256: approval.base_sha256, diffSha256: approval.diff_sha256, nonce: approval.nonce,
          expiresAt: approval.expires_at, decision: approval.decision,
        }
      }
    }
    if (controller.signal.aborted) return
    if (gate.value || admission.value || diff.value) emit('ready')
    else unavailable(copy('此申请已处理、已过期或不再可见。', 'This request was resolved, expired or is no longer available.'))
  } catch (err) {
    if (!controller.signal.aborted) error.value = err instanceof Error ? err.message : String(err)
  } finally {
    loading.value = false
  }
}

async function decide(action: 'approve' | 'reject') {
  if (busy.value) return
  error.value = ''
  busy.value = true
  try {
    const card = diff.value
    if (card) {
      const result = await decideDiffApproval(card.spaceId, card.approvalId, {
        action, nonce: card.nonce, expected_base_sha256: card.baseSha256, expected_diff_sha256: card.diffSha256,
      })
      if (!controller.signal.aborted && result.approval?.decision !== (action === 'approve' ? 'approved' : 'rejected')) {
        unavailable(copy('此申请已由他人处理或已过期，未应用本次选择。', 'Already decided or expired. Your choice was not applied.'))
        return
      }
    } else if (admission.value) {
      await requestJson(`/api/v1/admin/admissions/${encodeURIComponent(admission.value.id)}/${action}`, {
        method: 'POST', signal: AbortSignal.any([controller.signal, AbortSignal.timeout(12_000)]),
      })
    } else return
    if (!controller.signal.aborted) emit('decided')
  } catch (err) {
    if (controller.signal.aborted) return
    if (err instanceof Error && 'code' in err && (err.code === 'admission_already_decided' || err.code === 'diff_approval_expired')) {
      unavailable(err.message)
    } else {
      error.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    busy.value = false
  }
}

onMounted(() => {
  dialog.value?.showModal()
  void load()
})
onBeforeUnmount(() => {
  controller.abort()
  dialog.value?.close()
})
</script>

<template>
  <dialog ref="dialog" class="inbox-review" aria-labelledby="inbox-review-title" data-testid="inbox-review" @cancel.prevent="!busy && emit('close')" @keydown.stop>
    <header>
      <h2 id="inbox-review-title">{{ copy('查看申请', 'Review request') }}</h2>
      <UiButton variant="ghost" size="sm" :disabled="busy" :aria-label="copy('关闭', 'Close')" @click="emit('close')"><X :size="16" /></UiButton>
    </header>
    <p v-if="loading" role="status">{{ copy('正在获取申请详情…', 'Loading request…') }}</p>
    <InteractionGateCard v-else-if="gate" :gate="gate" :locale="locale" @decided="emit('decided')"
      @submitting="busy = $event" @unavailable="unavailable" />
    <InlineDiffApprovalCard v-else-if="diff" :approval="diff" :locale="locale" :can-decide="true" :submitting="busy" @approve="decide('approve')" @reject="decide('reject')" />
    <section v-else-if="admission">
      <strong>{{ admission.display_name }} (@{{ admission.handle }})</strong>
      <p>{{ copy('申请角色', 'Requested role') }}: {{ admission.requested_role }}</p>
      <p v-if="admission.note">{{ admission.note }}</p>
      <footer>
        <UiButton variant="outline" :disabled="busy" @click="decide('reject')">{{ copy('拒绝', 'Reject') }}</UiButton>
        <UiButton :disabled="busy" @click="decide('approve')">{{ copy('批准加入', 'Approve membership') }}</UiButton>
      </footer>
    </section>
    <p v-if="error" role="alert">{{ error }}</p>
    <UiButton v-if="error && !admission && !gate && !diff" variant="outline" size="sm" @click="load">{{ copy('重试', 'Retry') }}</UiButton>
  </dialog>
</template>

<style scoped>
.inbox-review { width: min(560px, calc(100vw - 28px)); max-height: 85dvh; padding: 16px; margin: auto; overflow: auto; overflow-wrap: anywhere; border: 1px solid var(--border-card); border-radius: 14px; background: var(--surface-raised); color: var(--text-primary); }
.inbox-review::backdrop { background: rgb(0 0 0 / .36); }
header, footer { display: flex; align-items: center; gap: 8px; }
header { justify-content: space-between; margin-bottom: 12px; }
footer { justify-content: flex-end; margin-top: 16px; }
h2 { margin: 0; font-size: 16px; }
p { font-size: 13px; margin: 8px 0; color: var(--text-secondary); white-space: pre-wrap; }
[role=alert] { color: var(--text-error); }
</style>
