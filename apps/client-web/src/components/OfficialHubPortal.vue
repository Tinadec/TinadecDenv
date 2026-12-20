<script setup lang="ts">
import { computed, ref, watch, type Component } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Activity,
  ArrowLeft,
  Award,
  Check,
  Cloud,
  Compass,
  DatabaseBackup,
  ExternalLink,
  HardDrive,
  KeyRound,
  LogOut,
  Menu,
  Monitor,
  Moon,
  Network,
  Package,
  RefreshCw,
  Server,
  Settings,
  Shield,
  ShieldAlert,
  Sun,
  UserRound,
  Users,
  X,
} from '@lucide/vue'
import { BrandLogo, TinadecCalligraphy } from '@denv/tinadec-ui'
import { UiButton } from '@denv/tinadec-ui/ui'
import { useTheme, type ThemeMode } from '../composables/useTheme'
import { logout } from '../lib/auth'
import { resolveMediaAssetUrl, type OpsOverviewDto } from '../lib/realApi'
import { currentAuthUser, currentIsOpsAdmin, setupStatus } from '../lib/sessionBoot'
import { useUserProfile } from '../lib/userProfile'
import OfficialOpsPanels, { type OpsPanelKey } from './official/OfficialOpsPanels.vue'
import OfficialPortalPanels, { type PortalPanelKey } from './official/OfficialPortalPanels.vue'
import './official/officialHubStyles.css'

type ActiveModuleKey = PortalPanelKey | OpsPanelKey

interface NavItem {
  key: ActiveModuleKey
  labelZh: string
  labelEn: string
  descZh: string
  descEn: string
  icon: Component
  isOps?: boolean
}

interface NavGroup {
  titleZh: string
  titleEn: string
  isOps?: boolean
  items: readonly NavItem[]
}

const emit = defineEmits<{
  (e: 'logged-out'): void
  (e: 'open-settings'): void
  (e: 'enter-workspace', payload: { id: string; name: string; description?: string }): void
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const { theme, setTheme } = useTheme()
const { userProfile } = useUserProfile()

const NAV_GROUPS: readonly NavGroup[] = [
  {
    titleZh: '开发者门户',
    titleEn: 'Developer Portal',
    items: [
      {
        key: 'cloud-workspaces',
        labelZh: '云工作区与部署',
        labelEn: 'Cloud & Deploy',
        descZh: '一键开通官方云托管工作区、管理生命周期与生成自部署服务器配置模板',
        descEn: 'Provision official cloud workspaces and generate self-host deployment configs',
        icon: Cloud,
      },
      {
        key: 'selfhost-fleet',
        labelZh: '我的自部署实例',
        labelEn: 'Self-Host Fleet',
        descZh: '查看名下 denv-selfhost 实例心跳、配额、密钥轮换与 .denv-license 下载',
        descEn: 'Monitor self-hosted heartbeats, quotas, secrets, and offline licenses',
        icon: Server,
      },
      {
        key: 'account-security',
        labelZh: '统一账号与安全',
        labelEn: 'Account & Security',
        descZh: 'GitHub 锁定头像同步、全端设备会话吊销、已授权实例与 PAT 个人令牌',
        descEn: 'GitHub identity sync, device sessions, authorized instances, and PAT tokens',
        icon: UserRound,
      },
      {
        key: 'directory',
        labelZh: '社区与发现目录',
        labelEn: 'Public Directory',
        descZh: '探索公开工作区与公开 AI 伙伴，管理你名下实例的目录可见性',
        descEn: 'Discover public Tinadec workspaces and open AI agents',
        icon: Compass,
      },
    ],
  },
  {
    titleZh: '平台运营 /ops/',
    titleEn: 'Super Admin /ops/',
    isOps: true,
    items: [
      {
        key: 'ops-overview',
        labelZh: '平台总览与监控',
        labelEn: 'Overview & Metrics',
        descZh: '实时统计账号、云工作区、自部署舰队、DB 延迟、版本与 Ed25519 密钥健康状态',
        descEn: 'Real-time platform KPIs, DB latency, uptime, and signing key health',
        icon: Activity,
        isOps: true,
      },
      {
        key: 'ops-cloud',
        labelZh: '云托管与配额治理',
        labelEn: 'Cloud Governance',
        descZh: '管理全平台官方云工作区启停与回收，配置免费云工作区上限与默认配额',
        descEn: 'Govern official cloud workspaces and per-user quota caps',
        icon: Cloud,
        isOps: true,
      },
      {
        key: 'ops-fleet',
        labelZh: '自部署实例全量治理',
        labelEn: 'Fleet Registry',
        descZh: '按套餐/在线/关键词检索自部署舰队、审核目录上下架、重置密钥与封禁清理',
        descEn: 'Filter, inspect, moderate, and govern all self-hosted instances',
        icon: Server,
        isOps: true,
      },
      {
        key: 'ops-licensing',
        labelZh: '套餐、授权与 License',
        labelEn: 'Plans & Licensing',
        descZh: 'Free / Pro / Enterprise 预设、单实例热调额与到期日、离线 License 签发历史与兑换码',
        descEn: 'Entitlement presets, hot quota updates, signed .denv-license history, and billing',
        icon: Award,
        isOps: true,
      },
      {
        key: 'ops-users',
        labelZh: '用户、会话与超管 RBAC',
        labelEn: 'Users & Ops RBAC',
        descZh: '全局账号搜索、查看与强制踢下线全部会话、停用恢复与动态运维角色管理',
        descEn: 'Search users, force kick sessions, suspend accounts, and manage ops RBAC',
        icon: Users,
        isOps: true,
      },
      {
        key: 'ops-auth',
        labelZh: '认证、GitHub 与联邦',
        labelEn: 'Auth & Federation',
        descZh: '认证策略与头像锁定状态、GitHub OAuth 脱敏自检、JWKS 与回调域名白名单',
        descEn: 'GitHub OAuth health probe, JWKS keys, and callback whitelist governance',
        icon: KeyRound,
        isOps: true,
      },
      {
        key: 'ops-network',
        labelZh: '中继、TURN/SFU 与打洞',
        labelEn: 'Relay & Tunnels',
        descZh: '官方 Relay、TURN/SFU 策略及 Cloudflare Tunnel / Tailscale 官方预设下发',
        descEn: 'Official Relay, TURN/SFU, and Cloudflare Tunnel / Tailscale presets',
        icon: Network,
        isOps: true,
      },
      {
        key: 'ops-storage',
        labelZh: '存储、邮件与通知网关',
        labelEn: 'Storage & Mail',
        descZh: '官方对象存储（Local / S3 / R2）、SMTP 邮件网关与 WebPush 推送自检',
        descEn: 'Blob storage, SMTP mail gateway, WebPush, and connectivity checks',
        icon: HardDrive,
        isOps: true,
      },
      {
        key: 'ops-releases',
        labelZh: '版本发布与更新分发',
        labelEn: 'Release Channel',
        descZh: '管理 denv-selfhost / TinadecOffice / TinadecTerminal 最新版本与下载地址',
        descEn: 'Publish latest versions and release notes for server and clients',
        icon: Package,
        isOps: true,
      },
      {
        key: 'ops-audit',
        labelZh: '审计日志与系统诊断',
        labelEn: 'Audit & Diagnostics',
        descZh: '超管操作审计日志与 CSV 导出、过期会话清理与一键系统诊断报告',
        descEn: 'Audit logs with CSV export, session pruning, and live system diagnostics',
        icon: DatabaseBackup,
        isOps: true,
      },
    ],
  },
]

// Isolate Super Admin Console strictly to /ops/ (just like denv-selfhost isolates /admin/).
// Normal users and admins visiting `/` see only the clean Developer Portal, with a dedicated
// external link to `/ops/` when the current user has super-admin privileges.
const isOpsRoute = computed(
  () => typeof window !== 'undefined' && window.location.pathname.startsWith('/ops'),
)

const visibleNavGroups = computed(() =>
  isOpsRoute.value
    ? currentIsOpsAdmin.value
      ? NAV_GROUPS.filter((g) => Boolean(g.isOps))
      : []
    : NAV_GROUPS.filter((g) => !g.isOps),
)
const allVisibleNavItems = computed(() => visibleNavGroups.value.flatMap((g) => g.items))

function resolveInitialModule(): ActiveModuleKey {
  if (isOpsRoute.value && currentIsOpsAdmin.value) {
    return 'ops-overview'
  }
  return 'cloud-workspaces'
}

const activeModule = ref<ActiveModuleKey>(resolveInitialModule())
const mobileNavOpen = ref(false)
const latestOpsOverview = ref<OpsOverviewDto | null>(null)
const portalPanelsRef = ref<InstanceType<typeof OfficialPortalPanels> | null>(null)
const opsPanelsRef = ref<InstanceType<typeof OfficialOpsPanels> | null>(null)

watch(currentIsOpsAdmin, (isAdmin) => {
  if (isAdmin && isOpsRoute.value && !activeModule.value.startsWith('ops-')) {
    activeModule.value = 'ops-overview'
  }
  if (!isAdmin && activeModule.value.startsWith('ops-')) {
    activeModule.value = 'cloud-workspaces'
  }
})

const isOpsModule = computed(() => isOpsRoute.value && activeModule.value.startsWith('ops-'))
const currentNavItem = computed(
  () =>
    allVisibleNavItems.value.find((i) => i.key === activeModule.value) ??
    allVisibleNavItems.value[0] ??
    NAV_GROUPS[0].items[0],
)

const officialServerUrl = computed(() => {
  if (setupStatus.value?.server_url) return setupStatus.value.server_url.replace(/\/+$/, '')
  if (typeof window !== 'undefined') return window.location.origin
  return 'https://denv.lincube.top'
})

const displayHandle = computed(() => {
  const raw = currentAuthUser.value?.handle || 'user'
  return raw.startsWith('@') ? raw : `@${raw}`
})

const avatarSrc = computed(() =>
  resolveMediaAssetUrl(currentAuthUser.value?.avatar_url || userProfile.value.avatar || ''),
)

// ---- Toast ----
const toastMsg = ref('')
const toastKind = ref<'ok' | 'err'>('ok')
let toastTimer: ReturnType<typeof setTimeout> | null = null

function notify(msg: string, kind: 'ok' | 'err' = 'ok'): void {
  toastMsg.value = msg
  toastKind.value = kind
  if (toastTimer) clearTimeout(toastTimer)
  toastTimer = setTimeout(() => {
    toastMsg.value = ''
  }, 3800)
}

function selectModule(key: ActiveModuleKey): void {
  activeModule.value = key
  mobileNavOpen.value = false
}

function handleThemeMode(mode: ThemeMode): void {
  setTheme(mode)
}

async function handleRefreshCurrent(): Promise<void> {
  if (isOpsModule.value) {
    await opsPanelsRef.value?.refreshActivePanel()
  } else {
    await portalPanelsRef.value?.refreshActivePanel()
  }
  notify(copy('数据已刷新', 'Refreshed'))
}

async function handleSignOut(): Promise<void> {
  try {
    await logout()
  } finally {
    emit('logged-out')
  }
}
</script>

<template>
  <div class="hub-root" data-testid="official-hub-portal">
    <!-- Mobile Top Bar -->
    <header class="hub-mobile-bar">
      <div class="hub-brand-row">
        <BrandLogo :size="20" />
        <TinadecCalligraphy :size="15" />
      </div>
      <UiButton variant="ghost" size="sm" @click="mobileNavOpen = !mobileNavOpen">
        <X v-if="mobileNavOpen" :size="16" aria-hidden="true" />
        <Menu v-else :size="16" aria-hidden="true" />
      </UiButton>
    </header>

    <div class="hub-shell">
      <!-- Grouped Left Sidebar (modeled on apps/selfhost-admin) -->
      <aside class="hub-nav" :class="{ 'is-mobile-open': mobileNavOpen }" data-testid="official-hub-nav">
        <div class="hub-nav-scroll">
          <div class="hub-nav-brand">
            <div class="hub-brand-row">
              <BrandLogo :size="22" />
              <TinadecCalligraphy :size="16" />
            </div>
            <div class="hub-brand-sub">
              <span>
                {{
                  isOpsRoute
                    ? copy('官方超级管理员后台', 'Official Super Admin Console')
                    : copy('官方开发者门户', 'Official Developer Portal')
                }}
              </span>
              <span v-if="isOpsRoute && currentIsOpsAdmin" class="hub-pill hub-pill--info">OPS</span>
            </div>
          </div>

          <section v-for="group in visibleNavGroups" :key="group.titleEn" class="hub-nav-group">
            <div class="hub-nav-group-title">{{ isZh ? group.titleZh : group.titleEn }}</div>
            <button
              v-for="item in group.items"
              :key="item.key"
              type="button"
              class="hub-nav-item"
              :class="{ 'is-active': activeModule === item.key }"
              :data-testid="`official-nav-${item.key}`"
              @click="selectModule(item.key)"
            >
              <component :is="item.icon" :size="15" aria-hidden="true" />
              <span>{{ isZh ? item.labelZh : item.labelEn }}</span>
            </button>
          </section>

          <div class="hub-nav-footer">
            <div class="hub-user-card">
              <img
                v-if="avatarSrc"
                :src="avatarSrc"
                alt="Avatar"
                class="hub-avatar-sm"
                referrerpolicy="no-referrer"
              />
              <div style="min-width: 0; flex: 1">
                <div style="font-size: 12.5px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap">
                  {{ currentAuthUser?.display_name || displayHandle }}
                </div>
                <div class="hub-mono" style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap">
                  {{ displayHandle }}
                </div>
              </div>
              <Shield v-if="currentIsOpsAdmin" :size="14" style="color: var(--accent-info); flex-shrink: 0" aria-hidden="true" />
            </div>

            <a
              v-if="!isOpsRoute && currentIsOpsAdmin"
              href="/ops/"
              target="_blank"
              rel="noopener noreferrer"
              class="hub-nav-item"
              data-testid="official-open-ops-link"
            >
              <Shield :size="14" aria-hidden="true" />
              <span style="flex: 1">{{ copy('超级管理员后台', 'Super Admin Console') }}</span>
              <ExternalLink :size="12" aria-hidden="true" />
            </a>

            <a
              v-if="isOpsRoute"
              href="/console/"
              class="hub-nav-item"
              data-testid="official-back-to-portal-link"
            >
              <Cloud :size="14" aria-hidden="true" />
              <span>{{ copy('开发者与部署控制台', 'Developer Console') }}</span>
            </a>

            <a
              href="/"
              class="hub-nav-item"
              data-testid="official-back-to-app-link"
            >
              <ArrowLeft :size="14" aria-hidden="true" />
              <span>{{ copy('返回主应用', 'Back to Tinadec App') }}</span>
            </a>

            <button
              type="button"
              class="hub-nav-item"
              data-testid="official-open-user-settings-btn"
              @click="emit('open-settings')"
            >
              <Settings :size="14" aria-hidden="true" />
              <span>{{ copy('个人设置', 'User Settings') }}</span>
            </button>

            <UiButton variant="secondary" size="sm" data-testid="official-signout-btn" @click="handleSignOut">
              <LogOut :size="13" aria-hidden="true" />
              <span>{{ copy('退出登录', 'Sign Out') }}</span>
            </UiButton>
          </div>
        </div>
      </aside>

      <!-- Main Content Floating Island -->
      <main class="hub-content-island">
        <header class="hub-topbar" data-testid="official-hub-topbar">
          <div class="hub-topbar-heading">
            <h1 class="hub-topbar-title">
              <component :is="currentNavItem.icon" :size="17" aria-hidden="true" />
              <span>{{ isZh ? currentNavItem.labelZh : currentNavItem.labelEn }}</span>
              <span v-if="isOpsModule" class="hub-pill hub-pill--info">
                {{ latestOpsOverview?.ops_role || 'super_admin' }}
              </span>
            </h1>
            <p class="hub-topbar-desc">
              {{ isZh ? currentNavItem.descZh : currentNavItem.descEn }}
            </p>
          </div>

          <div class="hub-topbar-actions">
            <!-- Light / Dark / System Theme Switcher -->
            <div class="hub-theme-group" role="group" :aria-label="copy('主题切换', 'Theme selector')" data-testid="official-theme-switcher">
              <button
                type="button"
                class="hub-theme-btn"
                :class="{ 'is-active': theme === 'light' }"
                data-testid="official-theme-light"
                @click="handleThemeMode('light')"
              >
                <Sun :size="13" aria-hidden="true" />
                <span>{{ copy('浅色', 'Light') }}</span>
              </button>
              <button
                type="button"
                class="hub-theme-btn"
                :class="{ 'is-active': theme === 'dark' }"
                data-testid="official-theme-dark"
                @click="handleThemeMode('dark')"
              >
                <Moon :size="13" aria-hidden="true" />
                <span>{{ copy('深色', 'Dark') }}</span>
              </button>
              <button
                type="button"
                class="hub-theme-btn"
                :class="{ 'is-active': theme === 'system' }"
                data-testid="official-theme-system"
                @click="handleThemeMode('system')"
              >
                <Monitor :size="13" aria-hidden="true" />
                <span>{{ copy('跟随系统', 'System') }}</span>
              </button>
            </div>

            <UiButton variant="secondary" size="sm" data-testid="official-refresh-btn" @click="handleRefreshCurrent">
              <RefreshCw :size="13" aria-hidden="true" />
              <span>{{ copy('刷新', 'Refresh') }}</span>
            </UiButton>
          </div>
        </header>

        <div class="hub-main-scroll">
          <div
            v-if="isOpsRoute && !currentIsOpsAdmin"
            class="hub-card"
            data-testid="official-ops-forbidden"
          >
            <h2 style="margin: 0 0 8px">{{ copy('需要平台超级管理员权限', 'Super Admin Privilege Required') }}</h2>
            <p class="hub-muted" style="margin: 0 0 14px">
              {{ copy('当前账号未在官方超级管理员白名单中，请返回开发者门户。', 'Your account does not have platform super admin privileges.') }}
            </p>
            <a href="/" class="hub-nav-item" style="display: inline-flex; width: auto">
              <ArrowLeft :size="14" aria-hidden="true" />
              <span>{{ copy('返回开发者门户', 'Return to Portal') }}</span>
            </a>
          </div>
          <OfficialOpsPanels
            v-else-if="isOpsModule && currentIsOpsAdmin"
            ref="opsPanelsRef"
            :active-panel="activeModule as OpsPanelKey"
            :is-zh="isZh"
            @notify="notify"
            @overview-loaded="(ov) => (latestOpsOverview = ov)"
          />
          <OfficialPortalPanels
            v-else
            ref="portalPanelsRef"
            :active-panel="(isOpsModule ? 'cloud-workspaces' : activeModule) as PortalPanelKey"
            :official-server-url="officialServerUrl"
            :is-zh="isZh"
            @notify="notify"
            @enter-workspace="(p) => emit('enter-workspace', p)"
          />
        </div>
      </main>
    </div>

    <div
      v-if="toastMsg"
      class="hub-toast"
      :class="toastKind === 'err' ? 'hub-toast--err' : 'hub-toast--ok'"
      role="status"
    >
      <ShieldAlert v-if="toastKind === 'err'" :size="15" aria-hidden="true" />
      <Check v-else :size="15" aria-hidden="true" />
      <span>{{ toastMsg }}</span>
    </div>
  </div>
</template>
