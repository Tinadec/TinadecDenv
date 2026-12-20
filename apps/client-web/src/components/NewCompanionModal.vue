<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  Bot,
  Check,
  Copy,
  KeyRound,
  Link2,
  RefreshCw,
  Sparkles,
  X,
} from '@lucide/vue'
import {
  DenvAvatar,
  DENV_INKS,
  PICKER_CHARACTER_IDS,
  PICKER_INK_IDS,
  encodeVectorAvatar,
  inkSwatchBackground,
  type DenvCharacterId,
  type DenvInkId,
} from '@denv/chat-kit'
import { UiButton, UiInput, UiSelectField, UiTextarea } from '@denv/tinadec-ui/ui'
import {
  createRemoteOfficeCompanion,
  discoverLocalOfficeGateway,
  generateOfficePairingCode,
  hasOnlineOfficeNode,
  loadOfficeBridgeState,
  resolveLocalOfficeGatewayUrl,
  officeBridgeError,
  oneClickBindLocalOffice,
  onlineOfficeNodes,
  type LocalOfficeDiscoverDto,
  type PairingCodeDto,
  type RecruitmentMode,
  type SyncedCompanionDto,
} from '../lib/officeBridge'
import { useWorkspaceStore } from '../stores/workspace'

const props = defineProps<{
  open: boolean
}>()

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'created', companion: SyncedCompanionDto): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

// ---- Mode A: Online Office Node -> Remote Delegated Creation ----
const selectedNodeId = ref('')
const companionName = ref('')
const roleSummary = ref('')
const persona = ref('')
const selectedShape = ref<DenvCharacterId>('whale')
const selectedInk = ref<DenvInkId>('indigo')
const recruitmentMode = ref<RecruitmentMode>('auto_notify')
const creating = ref(false)
const createError = ref('')

const nodeOptions = computed(() =>
  onlineOfficeNodes.value.map((n) => ({
    value: n.node_id,
    label: `${n.node_name}${n.host_label ? ` (${n.host_label})` : ''}`,
  })),
)

const recruitmentOptions = computed(() => [
  { value: 'auto_notify', label: copy('自动招募并通知（推荐）', 'Auto notify (Recommended)') },
  { value: 'require_approval', label: copy('需人工审批确认', 'Require approval') },
  { value: 'disabled', label: copy('禁用自主招募', 'Disabled') },
])

// ---- Mode B: Unbound -> Local Office Auto-Detect & 1-Click Pairing ----
const detectingLocal = ref(false)
const localOffice = ref<LocalOfficeDiscoverDto | null>(null)
const localDetectDone = ref(false)
const bindingLocal = ref(false)
const pairingBusy = ref(false)
const generatedPairing = ref<PairingCodeDto | null>(null)
const copiedPairing = ref(false)
const bindError = ref('')
const bindSuccess = ref('')
let modalGeneration = 0
const gatewayUrl = resolveLocalOfficeGatewayUrl()
const pairingExpired = ref(false)
watch(generatedPairing, (pair, _, onCleanup) => {
  pairingExpired.value = false
  if (!pair) return
  const timer = setTimeout(() => { pairingExpired.value = true }, Math.max(0, pair.expires_at - Date.now()))
  onCleanup(() => clearTimeout(timer))
})

async function runLocalDetect(): Promise<void> {
  const generation = modalGeneration
  detectingLocal.value = true
  bindError.value = ''
  try {
    const discovery = await discoverLocalOfficeGateway(gatewayUrl)
    if (generation !== modalGeneration) return
    localOffice.value = discovery
    localDetectDone.value = true
  } finally {
    if (generation === modalGeneration) detectingLocal.value = false
  }
}

async function handleOneClickLocalBind(): Promise<void> {
  if (bindingLocal.value) return
  const generation = modalGeneration
  bindingLocal.value = true
  bindError.value = ''
  bindSuccess.value = ''
  try {
    const spaceId = workspace.activeBackendSpaceId
    await oneClickBindLocalOffice(
      spaceId,
      gatewayUrl,
      localOffice.value?.host_label || 'Local TinadecOffice',
    )
    if (generation !== modalGeneration) return
    bindSuccess.value = copy('已成功绑定本地 TinadecOffice 节点！', 'Local TinadecOffice node bound!')
    if (onlineOfficeNodes.value[0]) {
      selectedNodeId.value = onlineOfficeNodes.value[0].node_id
    }
  } catch (err: unknown) {
    if (generation === modalGeneration) bindError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === modalGeneration) bindingLocal.value = false
  }
}

async function handleGeneratePairingCode(): Promise<void> {
  if (pairingBusy.value) return
  const generation = modalGeneration
  pairingBusy.value = true
  bindError.value = ''
  try {
    const spaceId = workspace.activeBackendSpaceId
    const pairing = await generateOfficePairingCode(spaceId)
    if (generation === modalGeneration) generatedPairing.value = pairing
  } catch (err: unknown) {
    if (generation === modalGeneration) bindError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === modalGeneration) pairingBusy.value = false
  }
}

async function copyPairingInfo(): Promise<void> {
  if (!generatedPairing.value) return
  try {
    const { server_url, code } = generatedPairing.value
    await navigator.clipboard.writeText(JSON.stringify({ server_url, code }))
    copiedPairing.value = true
    setTimeout(() => {
      copiedPairing.value = false
    }, 1800)
  } catch {
    bindError.value = copy('无法访问剪贴板，请手动复制服务器地址和配对码。', 'Copy the server URL and code manually. Clipboard access was denied.')
  }
}

async function handleCreateCompanion(): Promise<void> {
  if (creating.value) return
  const nodeId = selectedNodeId.value || onlineOfficeNodes.value[0]?.node_id
  if (!nodeId) {
    createError.value = copy('请先选择在线的 Office 算力节点', 'Select an online Office node')
    return
  }
  if (!companionName.value.trim()) {
    createError.value = copy('请输入伙伴名称', 'Enter a companion name')
    return
  }
  const generation = modalGeneration
  creating.value = true
  createError.value = ''
  try {
    const created = await createRemoteOfficeCompanion(nodeId, {
      name: companionName.value.trim(),
      role_summary: roleSummary.value.trim() || undefined,
      persona: persona.value.trim() || undefined,
      avatar: encodeVectorAvatar(selectedShape.value, selectedInk.value),
      recruitment_mode: recruitmentMode.value,
    })
    if (generation !== modalGeneration) return
    emit('created', created)
    emit('close')
  } catch (err: unknown) {
    if (generation === modalGeneration) createError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === modalGeneration) creating.value = false
  }
}

watch(
  [() => props.open, () => workspace.activeBackendSpaceId],
  async ([isOpen]) => {
    const generation = ++modalGeneration
    localDetectDone.value = detectingLocal.value = bindingLocal.value = pairingBusy.value = creating.value = false
    generatedPairing.value = null
    copiedPairing.value = false
    selectedNodeId.value = ''
    localOffice.value = null
    if (!isOpen) return
    createError.value = ''
    bindError.value = ''
    bindSuccess.value = ''
    companionName.value = ''
    roleSummary.value = ''
    persona.value = ''
    await loadOfficeBridgeState(workspace.activeBackendSpaceId)
    if (generation !== modalGeneration) return
    if (onlineOfficeNodes.value.length > 0) {
      selectedNodeId.value = onlineOfficeNodes.value[0]!.node_id
    } else {
      void runLocalDetect()
    }
  },
)
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-modal-pop">
      <div
        v-if="open"
        class="comp-backdrop"
        data-testid="new-companion-backdrop"
        @click.self="emit('close')"
      >
        <div
          class="comp-modal-card"
          role="dialog"
          aria-modal="true"
          aria-labelledby="new-companion-modal-title"
          data-testid="new-companion-modal"
          :data-has-online-node="hasOnlineOfficeNode ? 'true' : 'false'"
        >
          <header class="comp-head">
            <div class="comp-head-title">
              <Bot :size="16" aria-hidden="true" />
              <h2 id="new-companion-modal-title">{{ copy('新建 AI 伙伴', 'New AI Companion') }}</h2>
            </div>
            <button
              type="button"
              class="comp-close-btn"
              :aria-label="copy('关闭', 'Close')"
              @click="emit('close')"
            >
              <X :size="15" aria-hidden="true" />
            </button>
          </header>

          <!-- Error state if Office Bridge API failed (P2-9: never mask error as unbound empty state!) -->
          <div
            v-if="officeBridgeError && !hasOnlineOfficeNode"
            class="comp-alert comp-alert--error"
            role="alert"
            data-testid="new-companion-bridge-error"
          >
            <AlertCircle :size="14" aria-hidden="true" />
            <span style="flex: 1">{{ officeBridgeError }}</span>
            <UiButton
              type="button"
              variant="outline"
              size="xs"
              class="comp-inline-btn"
              @click="loadOfficeBridgeState(workspace.activeBackendSpaceId)"
            >
              <RefreshCw :size="12" aria-hidden="true" />
              <span>{{ copy('重试', 'Retry') }}</span>
            </UiButton>
          </div>

          <!-- Case A: Bound & Online TinadecOffice Node -> Real Delegated Creation -->
          <form
            v-if="hasOnlineOfficeNode"
            class="comp-form"
            data-testid="new-companion-create-form"
            @submit.prevent="handleCreateCompanion"
          >
            <p class="comp-subtitle">
              {{
                copy(
                  '将通过实时桥接在绑定的 TinadecOffice 节点上创建真实 AI 伙伴并自动同步上线。',
                  'Creates a real companion inside your bound TinadecOffice node and syncs it online immediately.',
                )
              }}
            </p>

            <div v-if="createError" class="comp-alert comp-alert--error" role="alert">
              <AlertCircle :size="14" aria-hidden="true" />
              <span>{{ createError }}</span>
            </div>

            <div class="comp-field">
              <label class="comp-label">{{ copy('目标 TinadecOffice 节点', 'Target Office node') }}</label>
              <UiSelectField
                v-model="selectedNodeId"
                :options="nodeOptions"
                data-testid="new-companion-node-select"
              />
            </div>

            <div class="comp-field-grid">
              <div class="comp-field">
                <label class="comp-label" for="new-comp-name">{{ copy('伙伴名称', 'Companion name') }}</label>
                <UiInput
                  id="new-comp-name"
                  v-model="companionName"
                  data-testid="new-companion-name-input"
                  :placeholder="copy('例如：代码审查官、运维值班助手', 'e.g. Code Reviewer')"
                />
              </div>
              <div class="comp-field">
                <label class="comp-label">{{ copy('自主招募策略', 'Recruitment policy') }}</label>
                <UiSelectField v-model="recruitmentMode" :options="recruitmentOptions" />
              </div>
            </div>

            <div class="comp-field">
              <label class="comp-label" for="new-comp-role">{{ copy('角色定位', 'Role summary') }}</label>
              <UiInput
                id="new-comp-role"
                v-model="roleSummary"
                data-testid="new-companion-role-input"
                :placeholder="copy('一句话说明擅长领域', 'Short role & capability summary')"
              />
            </div>

            <div class="comp-field">
              <label class="comp-label" for="new-comp-persona">{{ copy('人设与系统提示词（可选）', 'Persona / prompt (optional)') }}</label>
              <UiTextarea
                id="new-comp-persona"
                v-model="persona"
                :rows="3"
                data-testid="new-companion-persona-input"
                :placeholder="copy('描述伙伴的沟通风格、工具边界与职责…', 'Describe behavior, expertise, and tool boundaries…')"
              />
            </div>

            <div class="comp-field">
              <span class="comp-label">{{ copy('向量头像预设', 'Avatar preset') }}</span>
              <div class="comp-avatar-picker">
                <div class="comp-shape-row">
                  <button
                    v-for="shapeId in PICKER_CHARACTER_IDS.slice(0, 8)"
                    :key="shapeId"
                    type="button"
                    class="comp-shape-btn"
                    :class="{ 'is-active': selectedShape === shapeId }"
                    @click="selectedShape = shapeId"
                  >
                    <DenvAvatar :shape="shapeId" :color="selectedInk" :size="26" />
                  </button>
                </div>
                <div class="comp-ink-row">
                  <button
                    v-for="inkId in PICKER_INK_IDS"
                    :key="inkId"
                    type="button"
                    class="comp-ink-swatch"
                    :class="{ 'is-active': selectedInk === inkId }"
                    :title="DENV_INKS[inkId].label"
                    :style="{ background: inkSwatchBackground(inkId) }"
                    @click="selectedInk = inkId"
                  >
                    <Check v-if="selectedInk === inkId" :size="10" class="comp-ink-check" />
                  </button>
                </div>
              </div>
            </div>

            <footer class="comp-footer">
              <UiButton type="button" variant="ghost" size="sm" @click="emit('close')">
                {{ copy('取消', 'Cancel') }}
              </UiButton>
              <UiButton
                type="submit"
                variant="default"
                size="sm"
                class="comp-inline-btn"
                data-testid="new-companion-submit-btn"
                :disabled="creating || !companionName.trim()"
              >
                <Sparkles :size="14" aria-hidden="true" />
                <span>{{ creating ? copy('正在创建…', 'Creating…') : copy('创建并上线', 'Create & sync') }}</span>
              </UiButton>
            </footer>
          </form>

          <!-- Case B: no bound online Office node. One task — bind a node.
               Two flat rows, no tutorial cards: the pairing code is the hero
               once generated; local detect promotes itself when it finds one. -->
          <div v-else class="comp-unbound-guide" data-testid="office-binding-guide">
            <p class="comp-subtitle">
              {{ copy('AI 伙伴运行在你自己的 TinadecOffice 节点上，先完成绑定。', 'Companions run on your own TinadecOffice node — bind one first.') }}
            </p>

            <div v-if="bindError" class="comp-alert comp-alert--error" role="alert">
              <AlertCircle :size="14" aria-hidden="true" />
              <span>{{ bindError }}</span>
            </div>
            <div v-if="bindSuccess" class="comp-alert comp-alert--ok" role="status">
              <Check :size="14" aria-hidden="true" />
              <span>{{ bindSuccess }}</span>
            </div>

            <!-- Pairing code: hero once generated, quiet row before that. -->
            <section class="comp-row-block comp-row-block--pairing" data-testid="office-pairing-code-card">
              <template v-if="generatedPairing && !pairingExpired">
                <p class="comp-row-hint">{{ generatedPairing.server_url }} / {{ copy('过期时间', 'Expires') }} {{ new Date(generatedPairing.expires_at).toLocaleTimeString() }}</p>
                <div class="comp-pairing-hero" data-testid="office-pairing-result">
                  <code class="comp-pairing-code" data-testid="office-pairing-code-value">{{ generatedPairing.code }}</code>
                  <UiButton
                    type="button"
                    variant="outline"
                    size="xs"
                    class="comp-inline-btn"
                    @click="copyPairingInfo"
                  >
                    <Check v-if="copiedPairing" :size="12" aria-hidden="true" />
                    <Copy v-else :size="12" aria-hidden="true" />
                    <span>{{ copiedPairing ? copy('已复制', 'Copied') : copy('复制', 'Copy') }}</span>
                  </UiButton>
                </div>
                <p class="comp-row-hint">
                  {{
                    copy(
                      '复制后粘贴到 TinadecOffice「绑定 Denv 服务器」。内容包含服务器地址和一次性配对码，请勿分享。',
                      'Paste into Bind Denv Server in TinadecOffice. The copied URL and one-time code are private.',
                    )
                  }}
                </p>
              </template>
              <template v-else>
                <div class="comp-row-head">
                  <span class="comp-row-title">{{ pairingExpired ? copy('配对码已过期', 'Pairing code expired') : copy('配对码绑定', 'Bind with a pairing code') }}</span>
                  <UiButton
                    type="button"
                    variant="default"
                    size="xs"
                    class="comp-inline-btn"
                    data-testid="generate-pairing-code-btn"
                    :disabled="pairingBusy"
                    @click="handleGeneratePairingCode"
                  >
                    <KeyRound :size="12" aria-hidden="true" />
                    <span>{{ pairingBusy ? copy('生成中…', 'Generating…') : copy('生成配对码', 'Generate code') }}</span>
                  </UiButton>
                </div>
                <p class="comp-row-hint">{{ copy('适用任意设备上的 Office，点一下生成。', 'Works for Office on any machine.') }}</p>
              </template>
            </section>

            <!-- Local auto-detect: a status row that earns a primary button
                 only when something is actually found. -->
            <section class="comp-row-block" data-testid="local-office-detect-card">
              <div class="comp-row-head">
                <span class="comp-row-title">{{ copy('本机自动探测', 'Local auto-detect') }}</span>
                <UiButton
                  v-if="!localOffice"
                  type="button"
                  variant="ghost"
                  size="xs"
                  class="comp-inline-btn"
                  data-testid="local-office-redetect-btn"
                  :disabled="detectingLocal"
                  @click="runLocalDetect"
                >
                  <RefreshCw :size="12" :class="{ 'comp-spin': detectingLocal }" aria-hidden="true" />
                  <span>{{ detectingLocal ? copy('探测中…', 'Scanning…') : copy('重新探测', 'Re-scan') }}</span>
                </UiButton>
                <UiButton
                  v-else
                  type="button"
                  variant="default"
                  size="xs"
                  class="comp-inline-btn"
                  data-testid="one-click-bind-local-btn"
                  :disabled="bindingLocal || !localOffice?.bridge_ready"
                  @click="handleOneClickLocalBind"
                >
                  <Link2 :size="13" aria-hidden="true" />
                  <span>{{ bindingLocal ? copy('绑定中…', 'Binding…') : copy('一键绑定', 'Bind') }}</span>
                </UiButton>
              </div>
              <p v-if="localOffice" class="comp-row-status comp-row-status--found" data-testid="local-office-found">
                <span class="comp-found-dot" aria-hidden="true"></span>
                <strong>{{ localOffice.host_label || 'Local TinadecOffice' }}</strong>
                <span v-if="!localOffice.bridge_ready">{{ copy('桥接服务尚未就绪', 'Bridge not ready') }}</span>
                <template v-if="localOffice.companion_count !== undefined">
                  {{ copy(`${localOffice.companion_count} 个本地伙伴`, `${localOffice.companion_count} companions`) }}
                </template>
              </p>
              <p v-else class="comp-row-status" data-testid="local-office-not-found">
                {{
                  detectingLocal
                    ? copy('正在扫描 :48730 …', 'Scanning :48730 …')
                    : localDetectDone
                      ? copy('未发现运行中的 TinadecOffice（:48730）', 'No TinadecOffice running on :48730')
                      : copy('打开时会自动扫描本机 :48730', 'Scans this machine on :48730 when opened')
                }}
              </p>
            </section>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.comp-backdrop {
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

.comp-modal-card {
  min-width: 0;
  overflow-wrap: anywhere;
  box-sizing: border-box;
  width: min(540px, 100%);
  max-height: 88vh;
  overflow-y: auto;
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
  gap: 14px;
}

.comp-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.comp-head-title {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}

.comp-head-title svg {
  flex-shrink: 0;
}

.comp-head-title h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}

.comp-close-btn {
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

.comp-close-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.comp-subtitle {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
  line-height: 1.45;
}

.comp-form,
.comp-unbound-guide {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.comp-field-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.comp-field {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.comp-label {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-secondary);
}

.comp-avatar-picker {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.comp-shape-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.comp-shape-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 36px;
  height: 36px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  cursor: pointer;
}

.comp-shape-btn.is-active {
  border-color: var(--accent-primary);
  background: var(--surface-selected);
}

.comp-ink-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.comp-ink-swatch {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border-radius: 999px;
  border: 2px solid transparent;
  cursor: pointer;
}

.comp-ink-swatch.is-active {
  box-shadow: 0 0 0 2px var(--accent-primary);
}

.comp-ink-check {
  color: #ffffff;
}

/* Flat rows, not tutorial cards: one task per row, hairlines separate them. */
.comp-row-block {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 10px 2px 12px;
  border-top: 1px solid var(--border-muted);
}

.comp-row-block--pairing {
  border-top: 0;
  padding-top: 2px;
}

.comp-row-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-height: 28px;
}

.comp-row-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
}

.comp-row-hint {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-muted);
  line-height: 1.5;
}

.comp-row-status {
  margin: 0;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  font-size: 11.5px;
  color: var(--text-muted);
  line-height: 1.5;
  min-width: 0;
}

.comp-row-status strong {
  font-weight: 600;
  color: var(--text-primary);
}

.comp-found-dot {
  flex: none;
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--accent-success, #22c55e);
}

/* The pairing code is the one hero element of the unbound state. */
.comp-pairing-hero {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.comp-pairing-code {
  flex: 1 1 auto;
  min-width: 0;
  overflow-wrap: anywhere;
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 17px;
  font-weight: 700;
  letter-spacing: 0.14em;
  color: var(--text-primary);
}

.comp-alert {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 8px 10px;
  border-radius: 8px;
  font-size: 12px;
}

.comp-alert svg {
  flex-shrink: 0;
}

.comp-alert--error {
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
}

.comp-alert--ok {
  background: color-mix(in srgb, var(--accent-success) 12%, transparent);
  color: var(--text-primary);
}

.comp-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.comp-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.comp-spin {
  animation: compSpin 1s linear infinite;
}

@keyframes compSpin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

.comp-footer {
  display: flex;
  flex-direction: row;
  justify-content: flex-end;
  gap: 8px;
}

@media (max-width: 520px) {
  .comp-field-grid {
    grid-template-columns: 1fr;
  }
}
</style>
