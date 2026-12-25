<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  Check,
  Compass,
  Eye,
  FileCode2,
  FileText,
  Globe,
  HelpCircle,
  Send,
  ShieldAlert,
  Wrench,
  X,
} from '@lucide/vue'
import type {
  InteractionGateDecision,
  InteractionGateDto,
  InteractionGateKind,
} from '@denv/ui-core/generated/contracts.gen'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { decideInteractionGate } from '../lib/workThreads'

const props = withDefaults(
  defineProps<{
    gate: InteractionGateDto
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const emit = defineEmits<{
  decided: [gate: InteractionGateDto]
  submitting: [busy: boolean]
  unavailable: [message: string]
}>()

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const busy = ref(false)
const errorText = ref('')
const answerDraft = ref('')
const steerDraft = ref('')
const showSteerInput = ref(false)

const isPending = computed(() => props.gate.decision === 'pending')

const kindMeta = computed(() => {
  const kind: InteractionGateKind = props.gate.gate_kind
  switch (kind) {
    case 'tool_approval':
      return { icon: Wrench, label: copy('工具执行审批', 'Tool Approval') }
    case 'diff_approval':
      return { icon: FileCode2, label: copy('代码 Diff 审批', 'Diff Approval') }
    case 'plan_confirm':
      return { icon: Compass, label: copy('执行计划确认', 'Plan Confirmation') }
    case 'spec_confirm':
      return { icon: FileText, label: copy('规范文档确认', 'Spec Confirmation') }
    case 'supervision_review':
      return { icon: Eye, label: copy('自治监工复核', 'Supervision Review') }
    case 'browser_handoff':
      return { icon: Globe, label: copy('浏览器接管确认', 'Browser Handoff') }
    case 'agent_question':
      return { icon: HelpCircle, label: copy('智能体提问', 'Agent Question') }
  }
})

const decisionLabel = computed(() => {
  switch (props.gate.decision) {
    case 'approved':
      return copy('已批准', 'Approved')
    case 'rejected':
      return copy('已拒绝', 'Rejected')
    case 'answered':
      return copy('已回复', 'Answered')
    case 'expired':
      return copy('已过期', 'Expired')
    default:
      return copy('待确认', 'Pending')
  }
})

const payloadPreviewLines = computed<string[]>(() => {
  const payload = props.gate.payload_json ?? {}
  if (props.gate.gate_kind === 'diff_approval' && typeof payload.unified_diff === 'string') {
    return payload.unified_diff.split('\n').slice(0, 12)
  }
  if (Array.isArray(payload.steps)) {
    return payload.steps.map((s, idx) => `${idx + 1}. ${String(s)}`)
  }
  if (typeof payload.question === 'string') {
    return [payload.question]
  }
  if (typeof payload.tool_name === 'string') {
    const args = payload.args_preview ? ` (${String(payload.args_preview)})` : ''
    return [`${payload.tool_name}${args}`]
  }
  if (typeof payload.url === 'string') {
    return [payload.url]
  }
  return []
})

const questionChoices = computed<string[]>(() => {
  const raw = props.gate.payload_json?.choices
  return Array.isArray(raw) ? raw.map((c) => String(c)) : []
})

const supportsSteer = computed(() =>
  props.gate.gate_kind === 'plan_confirm' ||
  props.gate.gate_kind === 'spec_confirm' ||
  props.gate.gate_kind === 'supervision_review',
)

async function submitDecision(
  decision: Exclude<InteractionGateDecision, 'pending' | 'expired'>,
  extraPayload?: Record<string, unknown>,
): Promise<void> {
  if (busy.value || !isPending.value) return
  busy.value = true
  emit('submitting', true)
  errorText.value = ''
  try {
    const res = await decideInteractionGate(props.gate.gate_id, {
      decision,
      nonce: props.gate.nonce,
      decisionPayload: extraPayload,
    })
    emit('decided', res.gate)
  } catch (err: unknown) {
    errorText.value = err instanceof Error ? err.message : String(err)
    if (err instanceof Error && 'code' in err && (err.code === 'interaction_gate_expired' || err.code === 'interaction_gate_already_decided')) {
      emit('unavailable', errorText.value)
    }
  } finally {
    busy.value = false
    emit('submitting', false)
  }
}

function submitAnswer(choice?: string): void {
  const answer = (choice ?? answerDraft.value).trim()
  if (!answer) return
  void submitDecision('answered', { answer })
}

function submitSteer(): void {
  const guidance = steerDraft.value.trim()
  if (!guidance) return
  void submitDecision('answered', { steer: true, guidance })
}
</script>

<template>
  <article
    class="gate-card"
    :class="[`is-${gate.decision}`, `kind-${gate.gate_kind}`]"
    :data-testid="`interaction-gate-${gate.gate_id}`"
    :data-gate-kind="gate.gate_kind"
    :data-gate-decision="gate.decision"
  >
    <header class="gate-head">
      <span class="gate-kind-badge">
        <component :is="kindMeta.icon" :size="12" aria-hidden="true" />
        <span>{{ kindMeta.label }}</span>
      </span>
      <strong class="gate-title">{{ gate.title }}</strong>
      <span class="gate-status-pill" :data-status="gate.decision">{{ decisionLabel }}</span>
    </header>

    <p v-if="gate.summary" class="gate-summary">{{ gate.summary }}</p>

    <div v-if="payloadPreviewLines.length > 0" class="gate-payload-box">
      <pre class="gate-payload-pre">{{ payloadPreviewLines.join('\n') }}</pre>
    </div>

    <div v-if="gate.nonce" class="gate-meta-strip">
      <ShieldAlert :size="11" aria-hidden="true" />
      <span>{{ copy('防重放 Nonce', 'Anti-TOCTOU Nonce') }}: {{ gate.nonce.slice(0, 12) }}</span>
    </div>

    <p v-if="errorText" class="gate-error" role="alert">{{ errorText }}</p>

    <!-- Actions for pending gates -->
    <footer v-if="isPending" class="gate-actions">
      <!-- Agent question mode -->
      <template v-if="gate.gate_kind === 'agent_question'">
        <div v-if="questionChoices.length > 0" class="gate-choices">
          <UiButton
            v-for="choice in questionChoices"
            :key="choice"
            variant="outline"
            size="xs"
            :disabled="busy"
            :data-testid="`gate-choice-${gate.gate_id}`"
            @click="submitAnswer(choice)"
          >
            {{ choice }}
          </UiButton>
        </div>
        <div class="gate-input-row">
          <UiInput
            v-model="answerDraft"
            class="gate-text-input"
            :data-testid="`gate-answer-input-${gate.gate_id}`"
            :placeholder="copy('输入你的回复以继续运行…', 'Type your answer to continue…')"
            @keydown.enter.prevent="submitAnswer()"
          />
          <UiButton
            variant="default"
            size="xs"
            :disabled="busy || !answerDraft.trim()"
            :data-testid="`gate-answer-btn-${gate.gate_id}`"
            @click="submitAnswer()"
          >
            <Send :size="12" aria-hidden="true" />
            <span>{{ copy('回答', 'Answer') }}</span>
          </UiButton>
          <UiButton
            variant="ghost"
            size="xs"
            :disabled="busy"
            :data-testid="`gate-reject-btn-${gate.gate_id}`"
            @click="submitDecision('rejected')"
          >
            <X :size="12" aria-hidden="true" />
            <span>{{ copy('取消', 'Reject') }}</span>
          </UiButton>
        </div>
      </template>

      <!-- Standard Approve / Reject / Optional Steer -->
      <template v-else>
        <div class="gate-btn-row">
          <UiButton
            variant="default"
            size="xs"
            :disabled="busy"
            :data-testid="`gate-approve-btn-${gate.gate_id}`"
            @click="submitDecision('approved')"
          >
            <Check :size="12" aria-hidden="true" />
            <span>
              {{
                gate.gate_kind === 'browser_handoff'
                  ? copy('接管并继续', 'Resume')
                  : copy('批准执行', 'Approve')
              }}
            </span>
          </UiButton>
          <UiButton
            variant="outline"
            size="xs"
            :disabled="busy"
            :data-testid="`gate-reject-btn-${gate.gate_id}`"
            @click="submitDecision('rejected')"
          >
            <X :size="12" aria-hidden="true" />
            <span>{{ copy('拒绝', 'Reject') }}</span>
          </UiButton>
          <UiButton
            v-if="supportsSteer"
            variant="ghost"
            size="xs"
            :disabled="busy"
            :data-testid="`gate-steer-toggle-${gate.gate_id}`"
            @click="showSteerInput = !showSteerInput"
          >
            <Compass :size="12" aria-hidden="true" />
            <span>{{ copy('纠偏反馈', 'Steer') }}</span>
          </UiButton>
        </div>

        <div v-if="supportsSteer && showSteerInput" class="gate-input-row">
          <UiInput
            v-model="steerDraft"
            class="gate-text-input"
            :data-testid="`gate-steer-input-${gate.gate_id}`"
            :placeholder="copy('输入调整意见，引导智能体修订方案…', 'Enter guidance to steer the agent…')"
            @keydown.enter.prevent="submitSteer"
          />
          <UiButton
            variant="default"
            size="xs"
            :disabled="busy || !steerDraft.trim()"
            :data-testid="`gate-steer-submit-${gate.gate_id}`"
            @click="submitSteer"
          >
            <span>{{ copy('发送纠偏', 'Send steer') }}</span>
          </UiButton>
        </div>
      </template>
    </footer>
  </article>
</template>

<style scoped>
.gate-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  box-shadow: var(--shadow-card-subtle);
}

.gate-card.is-pending {
  border-color: color-mix(in srgb, var(--accent-warning, #d97706) 45%, var(--border-card));
}

.gate-card.is-approved,
.gate-card.is-answered {
  border-color: color-mix(in srgb, var(--accent-success, #16a34a) 40%, var(--border-card));
}

.gate-head {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.gate-kind-badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  font-size: 11px;
  font-weight: 600;
  color: var(--text-primary);
}

.gate-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.gate-status-pill {
  margin-left: auto;
  font-size: 10.5px;
  font-weight: 600;
  padding: 1px 7px;
  border-radius: 999px;
  background: var(--surface-section);
  color: var(--text-secondary);
}

.gate-status-pill[data-status='approved'],
.gate-status-pill[data-status='answered'] {
  color: var(--accent-success);
}

.gate-status-pill[data-status='rejected'] {
  color: var(--accent-danger);
}

.gate-summary {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
  line-height: 1.45;
}

.gate-payload-box {
  padding: 7px 9px;
  border-radius: 7px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  overflow-x: auto;
}

.gate-payload-pre {
  margin: 0;
  font-family: var(--font-mono);
  font-size: 11px;
  line-height: 1.45;
  color: var(--text-primary);
  white-space: pre-wrap;
  word-break: break-word;
}

.gate-meta-strip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 10.5px;
  font-family: var(--font-mono);
  color: var(--text-muted);
}

.gate-error {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-error);
}

.gate-actions {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.gate-btn-row,
.gate-choices,
.gate-input-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.gate-text-input {
  flex: 1 1 180px;
}
</style>
