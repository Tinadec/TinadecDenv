<script setup lang="ts">
import { computed } from 'vue'
import {
  CheckCircle2,
  Cloud,
  ExternalLink,
  Globe,
  Layers,
  Lock,
  ShieldCheck,
  Wifi,
} from '@lucide/vue'
import { UiButton, UiInput, UiSwitch } from '@denv/tinadec-ui/ui'
import {
  applyNetworkWizardConfig,
  networkWizardBusy,
  networkWizardConfig,
  networkWizardError,
  networkWizardStatus,
  setNetworkWizardMode,
  type NetworkWizardMode,
} from '../lib/networkWizard'

const props = withDefaults(
  defineProps<{
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const modeCards = computed<
  Array<{
    mode: NetworkWizardMode
    title: string
    subtitle: string
    badge: string
    icon: unknown
  }>
>(() => [
  {
    mode: 'tailscale',
    title: copy('Tailscale 私有网状组网', 'Tailscale Private Mesh'),
    subtitle: copy(
      'Go 内嵌 tsnet，零公网暴露，扫码登录即得私有 WireGuard 网、MagicDNS HTTPS 证书与 DERP 兜底。',
      'Embedded tsnet WireGuard mesh with MagicDNS HTTPS and zero public port exposure.',
    ),
    badge: copy('个人与私密团队', 'Private Mesh'),
    icon: Lock,
  },
  {
    mode: 'cloudflare',
    title: copy('Cloudflare Tunnel 公网入口', 'Cloudflare Tunnel Public Entry'),
    subtitle: copy(
      '一键拉起持久 HTTPS 隧道，适合手机 PWA、外部访客与 GitHub / CNB / 飞书 / 微信 Webhook。',
      'Persistent public HTTPS entry for mobile PWA, external guests, and GitHub / CNB / IM webhooks.',
    ),
    badge: copy('公网 PWA 与 Webhook', 'Public PWA'),
    icon: Cloud,
  },
  {
    mode: 'dual',
    title: copy('双轨融合模式 (推荐)', 'Dual Control + Direct Data Plane'),
    subtitle: copy(
      '控制面与 Webhook 走 Cloudflare 稳定可达，大文件与高频 Remote Tool 走 LAN / Tailscale / ICE 点对点直连。',
      'Cloudflare Tunnel for control plane & webhooks, paired with LAN > Tailscale > ICE direct P2P data plane.',
    ),
    badge: copy('控制面/数据面分离', 'Recommended'),
    icon: Layers,
  },
])

const showTailscaleFields = computed(
  () => networkWizardConfig.value.mode === 'tailscale' || networkWizardConfig.value.mode === 'dual',
)
const showCloudflareFields = computed(
  () => networkWizardConfig.value.mode === 'cloudflare' || networkWizardConfig.value.mode === 'dual',
)

function transportLabel(hint: string): string {
  switch (hint) {
    case 'lan':
      return copy('1. LAN 局域网直连', 'LAN Direct')
    case 'tailscale':
      return copy('2. Tailscale 私网', 'Tailscale Mesh')
    case 'ice':
      return copy('3. 内置 STUN/ICE 打洞', 'Built-in STUN/ICE')
    default:
      return copy('4. 中继兜底 Relay', 'Fallback Relay')
  }
}
</script>

<template>
  <section class="net-wizard" data-testid="network-wizard-panel">
    <header class="nw-head">
      <div>
        <h3 class="nw-title">{{ copy('跨设备网络连通向导', 'Cross-Device Network Setup Wizard') }}</h3>
        <p class="nw-subtitle">
          {{
            copy(
              '按你的使用目标选择连通方案：内置零账号打洞始终可用，可叠加官方 Tailscale 私网与 Cloudflare 公网入口。',
              'Choose your connectivity goal: built-in zero-account LAN/ICE works out of the box, optionally layered with Tailscale or Cloudflare Tunnel.',
            )
          }}
        </p>
      </div>
    </header>

    <!-- Goal-Oriented 3-Mode Selector -->
    <div class="nw-cards" role="radiogroup" :aria-label="copy('网络模式选择', 'Network mode selector')">
      <button
        v-for="card in modeCards"
        :key="card.mode"
        type="button"
        role="radio"
        class="nw-card"
        :class="{ 'is-selected': networkWizardConfig.mode === card.mode }"
        :aria-checked="networkWizardConfig.mode === card.mode"
        :data-testid="`network-mode-${card.mode}`"
        @click="setNetworkWizardMode(card.mode)"
      >
        <div class="nw-card-top">
          <component :is="card.icon" :size="16" aria-hidden="true" />
          <strong>{{ card.title }}</strong>
          <span class="nw-badge">{{ card.badge }}</span>
        </div>
        <p class="nw-card-desc">{{ card.subtitle }}</p>
      </button>
    </div>

    <!-- Step-by-Step Configuration Panels -->
    <div class="nw-config-grid">
      <div v-if="showTailscaleFields" class="nw-panel" data-testid="network-tailscale-config">
        <h4 class="nw-panel-title">
          <ShieldCheck :size="14" aria-hidden="true" />
          <span>{{ copy('Tailscale (tsnet) 私网配置', 'Tailscale (tsnet) Configuration') }}</span>
        </h4>
        <label class="nw-field">
          <span>{{ copy('MagicDNS 节点主机名', 'MagicDNS Hostname') }}</span>
          <UiInput
            v-model="networkWizardConfig.tailscaleHostname"
            data-testid="network-tailscale-hostname"
            placeholder="denv-home"
          />
        </label>
        <div v-if="networkWizardConfig.tailscaleAuthUrl" class="nw-auth-link">
          <a
            :href="networkWizardConfig.tailscaleAuthUrl"
            target="_blank"
            rel="noopener noreferrer"
          >
            <span>{{ copy('点击打开 Tailscale 扫码登录链接', 'Open Tailscale login URL') }}</span>
            <ExternalLink :size="12" aria-hidden="true" />
          </a>
        </div>
      </div>

      <div v-if="showCloudflareFields" class="nw-panel" data-testid="network-cloudflare-config">
        <h4 class="nw-panel-title">
          <Globe :size="14" aria-hidden="true" />
          <span>{{ copy('Cloudflare Tunnel 公网隧道配置', 'Cloudflare Tunnel Configuration') }}</span>
        </h4>
        <label class="nw-field">
          <span>{{ copy('Tunnel Token (或 OAuth 签发令牌)', 'Tunnel Token') }}</span>
          <UiInput
            v-model="networkWizardConfig.cloudflareTunnelToken"
            type="password"
            data-testid="network-cloudflare-token"
            placeholder="eyJhIjoi..."
          />
        </label>
        <label class="nw-field">
          <span>{{ copy('公网访问域名 (PWA & Webhook)', 'Public HTTPS URL (PWA & Webhooks)') }}</span>
          <UiInput
            v-model="networkWizardConfig.cloudflarePublicUrl"
            data-testid="network-cloudflare-url"
            placeholder="https://denv.example.com"
          />
        </label>
        <label class="nw-field">
          <span>{{ copy('Cloudflare Calls TURN 令牌 (可选，音视频中继)', 'Cloudflare Calls TURN Token (Optional)') }}</span>
          <UiInput
            v-model="networkWizardConfig.cloudflareTurnToken"
            type="password"
            data-testid="network-cloudflare-turn"
            placeholder="Optional TURN API token"
          />
        </label>
      </div>
    </div>

    <!-- Data-Plane Priority Ladder Preview -->
    <div class="nw-ladder" data-testid="network-transport-ladder">
      <div class="nw-ladder-head">
        <div class="nw-ladder-title">
          <Wifi :size="14" aria-hidden="true" />
          <strong>{{ copy('数据面点对点优选阶梯 (绝不盲目绕公网隧道)', 'Data-Plane Direct Priority Ladder') }}</strong>
        </div>
        <label class="nw-switch-row">
          <span>{{ copy('大文件与工具调用优先直连', 'Prefer direct P2P for files & remote tools') }}</span>
          <UiSwitch
            :model-value="networkWizardConfig.preferDirectDataPlane"
            data-testid="network-prefer-direct-switch"
            @update:model-value="(val) => (networkWizardConfig.preferDirectDataPlane = Boolean(val))"
          />
        </label>
      </div>
      <div class="nw-priority-pills">
        <span
          v-for="hint in networkWizardConfig.transportPriority"
          :key="hint"
          class="nw-priority-pill"
        >
          {{ transportLabel(hint) }}
        </span>
      </div>
    </div>

    <footer class="nw-footer">
      <div class="nw-feedback">
        <span v-if="networkWizardStatus" class="nw-status" data-testid="network-wizard-status">
          <CheckCircle2 :size="13" aria-hidden="true" />
          <span>{{ networkWizardStatus }}</span>
        </span>
        <span v-if="networkWizardError" class="nw-error" role="alert">
          {{ networkWizardError }}
        </span>
      </div>
      <UiButton
        variant="default"
        size="sm"
        :disabled="networkWizardBusy"
        data-testid="network-wizard-apply-btn"
        @click="applyNetworkWizardConfig"
      >
        <span>{{ networkWizardBusy ? copy('正在应用…', 'Applying…') : copy('保存并应用连通配置', 'Save & Apply Network Profile') }}</span>
      </UiButton>
    </footer>
  </section>
</template>

<style scoped>
.net-wizard {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.nw-title {
  margin: 0;
  font-size: 15px;
  font-weight: 650;
}

.nw-subtitle {
  margin: 4px 0 0;
  font-size: 12.5px;
  color: var(--text-secondary);
}

.nw-cards {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}

.nw-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-primary);
  text-align: left;
  cursor: pointer;
}

.nw-card.is-selected {
  border-color: var(--accent-primary);
  box-shadow: 0 0 0 1px var(--accent-primary);
}

.nw-card-top {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  font-size: 12.5px;
}

.nw-badge {
  margin-left: auto;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  font-size: 10px;
  color: var(--text-secondary);
}

.nw-card-desc {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-secondary);
  line-height: 1.45;
}

.nw-config-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
  gap: 10px;
}

.nw-panel,
.nw-ladder {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.nw-panel-title {
  margin: 0;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  font-weight: 600;
}

.nw-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.nw-auth-link a {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
  color: var(--text-primary);
  text-decoration: underline;
}

.nw-ladder-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.nw-ladder-title,
.nw-switch-row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
}

.nw-priority-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.nw-priority-pill {
  padding: 3px 9px;
  border-radius: 999px;
  background: var(--surface-raised);
  border: 1px solid var(--border-card);
  font-size: 11px;
  font-weight: 500;
}

.nw-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}

.nw-status {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
  color: var(--accent-success);
}

.nw-error {
  font-size: 12px;
  color: var(--text-error);
}

@media (max-width: 860px) {
  .nw-cards {
    grid-template-columns: 1fr;
  }
}
</style>
