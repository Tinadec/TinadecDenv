import { shallowReactive, watch } from 'vue'
import type { ApprovalDecisionValue, ExecApprovalDecidedPayload } from '@denv/ui-core/generated/contracts.gen'
import { activeChannelEntry, channelScope } from './channelRegistry'
import { session } from './client'
import { ApiRequestError, requestJson } from './realApi'

// Execution cards are immutable messages; the decision endpoint does not edit them.
export const approvalStates = shallowReactive(new Map<string, ApprovalDecisionValue | 'submitting' | 'resolved'>())
let generation = 0
watch([() => channelScope(activeChannelEntry.value), () => session.userId], () => {
  generation++
  approvalStates.clear()
}, { flush: 'sync' })

export function newIdempotencyKey(): string {
  return `apr_dec_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`
}

export async function decideApproval(
  payload: ExecApprovalDecidedPayload,
): Promise<void> {
  const id = payload.approval_id
  const owner = generation
  if (approvalStates.has(id)) return
  approvalStates.set(id, 'submitting')
  try {
    const result = await requestJson<ExecApprovalDecidedPayload>(`/api/v1/exec/approvals/${encodeURIComponent(id)}/decision`, {
      method: 'POST', body: payload, signal: AbortSignal.timeout(12_000),
    })
    if (owner !== generation) throw new DOMException('Workspace changed', 'AbortError')
    if (result?.approval_id !== id || result.execution_id !== payload.execution_id || result.decision !== payload.decision) {
      throw new Error('Invalid approval decision response')
    }
    approvalStates.set(id, result.decision)
  } catch (err) {
    if (owner !== generation) throw new DOMException('Workspace changed', 'AbortError')
    if (err instanceof ApiRequestError && err.code === 'approval_already_decided') {
      approvalStates.set(id, 'resolved')
      return
    }
    approvalStates.delete(id)
    throw err
  }
}
