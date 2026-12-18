<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, type Component } from 'vue'
import {
  Activity,
  ArrowLeft,
  Bot,
  Building2,
  DatabaseBackup,
  Eye,
  FileSearch,
  FolderKanban,
  HardDrive,
  Link2,
  LogOut,
  Mail,
  Menu,
  Moon,
  Plug,
  RefreshCw,
  Rocket,
  Shield,
  Sun,
  Users,
  Video,
  X,
} from '@lucide/vue'
import { BrandLogo, TinadecCalligraphy } from '@denv/tinadec-ui'
import { UiAlert, UiBadge, UiButton, UiResizeHandle } from '@denv/tinadec-ui/ui'
import AdminLoginGate from '@/components/AdminLoginGate.vue'
import AuditLogPanel from '@/components/AuditLogPanel.vue'
import BackupMaintenancePanel from '@/components/BackupMaintenancePanel.vue'
import ChannelLicensePanel from '@/components/ChannelLicensePanel.vue'
import DiagnosticsPanel from '@/components/DiagnosticsPanel.vue'
import GuestVisibilityPanel from '@/components/GuestVisibilityPanel.vue'
import IntegrationsPanel from '@/components/IntegrationsPanel.vue'
import InvitesPanel from '@/components/InvitesPanel.vue'
import MailGatewayPanel from '@/components/MailGatewayPanel.vue'
import MembersAdmissionsPanel from '@/components/MembersAdmissionsPanel.vue'
import OfficeNodesPanel from '@/components/OfficeNodesPanel.vue'
import RbacMatrixPanel from '@/components/RbacMatrixPanel.vue'
import RtcRelayPanel from '@/components/RtcRelayPanel.vue'
import ServerVersionCard from '@/components/ServerVersionCard.vue'
import SetupWizardPanel from '@/components/SetupWizardPanel.vue'
import SpacesGroupsPanel from '@/components/SpacesGroupsPanel.vue'
import StorageBackendPanel from '@/components/StorageBackendPanel.vue'
import {
  ADMIN_NAV_DEFAULT_WIDTH,
  ADMIN_NAV_MAX_WIDTH,
  ADMIN_NAV_MIN_WIDTH,
  bindAdminLayoutResize,
  useAdminLayout,
} from '@/composables/useAdminLayout'
import { useConsoleTheme } from '@/lib/theme'
import { useServerUpdateState } from '@/lib/serverUpdateState'
import { useAdminSessionStore, type AdminModuleKey } from '@/stores/adminSession'

interface NavItem {
  key: AdminModuleKey
  label: string
  desc: string
  icon: Component
  requiresInitialized?: boolean
}

interface NavGroup {
  title: string
  items: readonly NavItem[]
}

const NAV_GROUPS: readonly NavGroup[] = [
  {
    title: '组织与成员',
    items: [
      {
        key: 'members',
        label: '成员与准入审批',
        desc: '组织成员名录、注册准入策略、入站审批队列与强制踢出设备',
        icon: Users,
        requiresInitialized: true,
      },
      {
        key: 'invites',
        label: '邀请链接与邀请码',
        desc: '签发邀请链接与 6 位快捷码、本地 SVG 二维码与兑换使用日志',
        icon: Link2,
        requiresInitialized: true,
      },
      {
        key: 'spaces',
        label: '空间与群组管理',
        desc: '协作空间归档与所有者移交、群组规模与 AI 伙伴接入策略',
        icon: FolderKanban,
        requiresInitialized: true,
      },
    ],
  },
  {
    title: '权限与安全',
    items: [
      {
        key: 'rbac',
        label: '角色与权限矩阵',
        desc: 'Role × Permission 交互式矩阵与自然语言权限策略编译器',
        icon: Shield,
        requiresInitialized: true,
      },
      {
        key: 'guests',
        label: '访客可见性',
        desc: '可视化配置受限访客的会话、工作项与里程碑白名单',
        icon: Eye,
        requiresInitialized: true,
      },
      {
        key: 'audit-logs',
        label: '安全审计日志',
        desc: '防篡改 SHA-256 哈希链审计日志、脱敏元数据检视与公式安全 CSV 导出',
        icon: FileSearch,
        requiresInitialized: true,
      },
    ],
  },
  {
    title: 'AI 与节点桥接',
    items: [
      {
        key: 'office',
        label: 'Office 节点与伙伴',
        desc: '生成配对码、监控已绑定 TinadecOffice 节点心跳及同步 AI 伙伴',
        icon: Bot,
        requiresInitialized: true,
      },
    ],
  },
  {
    title: '基础设施与集成',
    items: [
      {
        key: 'storage',
        label: '存储与图床',
        desc: '内置本地磁盘、标准 S3 兼容对象存储与自定义 HTTP 图床热切换',
        icon: HardDrive,
        requiresInitialized: true,
      },
      {
        key: 'rtc',
        label: '音视频与 AI 纪要',
        desc: 'Pion / LiveKit / 外部 SFU、STUN/coturn/DERP 中继及 AI 纪要 LLM/STT',
        icon: Video,
        requiresInitialized: true,
      },
      {
        key: 'integrations',
        label: '企业集成与 SSO',
        desc: 'OIDC 单点登录、飞书/企微/Slack/Telegram/QQ 连接器与 GitHub/GitLab SCM',
        icon: Plug,
        requiresInitialized: true,
      },
    ],
  },
  {
    title: '系统与部署',
    items: [
      {
        key: 'backups',
        label: '备份与维护',
        desc: '一致性 SQLite + Blob 热备份归档下载与链接预览安全总开关',
        icon: DatabaseBackup,
        requiresInitialized: true,
      },
      {
        key: 'channel',
        label: '频道与 License',
        desc: '频道资料、配额监控、离线 License 热导入与心跳同步',
        icon: Building2,
        requiresInitialized: true,
      },
      {
        key: 'mail',
        label: '邮件网关',
        desc: 'SMTP 出站通知、IMAP/Webhook 入站回邮与测试发信',
        icon: Mail,
        requiresInitialized: true,
      },
      {
        key: 'diagnostics',
        label: '健康诊断',
        desc: '服务端运行态、连接票据 JWKS 与 Worker 设备池监控',
        icon: Activity,
        requiresInitialized: true,
      },
      {
        key: 'setup',
        label: '初始化向导',
        desc: '首次部署本地初始化、单频道锁定绑定与离线 License 激活',
        icon: Rocket,
      },
    ],
  },
]

const ALL_NAV_ITEMS: readonly NavItem[] = NAV_GROUPS.flatMap((g) => g.items)

const store = useAdminSessionStore()
const { hasUpdate: hasServerUpdate } = useServerUpdateState()
const { theme, applyTheme, toggleTheme } = useConsoleTheme()
const layout = useAdminLayout()
const mobileNavOpen = ref(false)

const shellStyle = computed(() => ({
  '--console-nav-width': `${layout.effectiveNavWidth.value}px`,
}))

let unbindLayoutResize: (() => void) | null = null

const currentNavItem = computed(
  () => ALL_NAV_ITEMS.find((item) => item.key === store.activeModule) ?? ALL_NAV_ITEMS[0],
)

const needsLoginGate = computed(
  () => !store.booting && !store.offlineError && store.isInitialized && !store.isAuthenticated,
)

function selectModule(item: NavItem): void {
  if (item.requiresInitialized && !store.isInitialized) return
  store.setModule(item.key)
  mobileNavOpen.value = false
}

onMounted(() => {
  applyTheme(theme.value)
  unbindLayoutResize = bindAdminLayoutResize()
  void store.bootstrap()
})

onBeforeUnmount(() => {
  unbindLayoutResize?.()
})
</script>

<template>
  <div class="console-root" data-testid="selfhost-admin-app">
    <Transition name="console-shell" mode="out-in">
      <!-- Loading state -->
      <div
        v-if="store.booting"
        key="booting"
        class="flex-1 flex flex-col items-center justify-center gap-3 text-sm text-[var(--text-secondary)]"
      >
        <BrandLogo :size="26" class="text-[var(--text-primary)]" />
        <span>正在连接自托管服务端并检查管理会话...</span>
      </div>

      <!-- Offline / Unreachable state -->
      <div
        v-else-if="store.offlineError"
        key="offline"
        class="flex-1 flex items-center justify-center p-6"
        data-testid="admin-offline-state"
      >
        <div class="settings-group-card w-full max-w-lg">
          <div class="settings-group-header">
            <div>
              <h1 class="settings-group-title">无法连接 denv-selfhost 服务端</h1>
              <p class="settings-group-desc">请确认自托管服务端正在运行且反向代理已正确转发 /api/*。</p>
            </div>
            <UiBadge variant="destructive">Offline</UiBadge>
          </div>
          <div class="settings-group-body">
            <UiAlert variant="destructive">
              <div>{{ store.offlineError }}</div>
            </UiAlert>
          </div>
          <div class="settings-group-footer">
            <a href="/" class="workspace-link">
              <ArrowLeft :size="14" />
              <span>返回工作区 /</span>
            </a>
            <UiButton size="sm" @click="store.bootstrap()">
              <RefreshCw :size="13" />
              <span>重新检测连接</span>
            </UiButton>
          </div>
        </div>
      </div>

      <!-- Admin Session Login Gate (when initialized but not authenticated as owner/admin) -->
      <AdminLoginGate v-else-if="needsLoginGate" key="login-gate" />

      <!-- Main Two-Column Feishu-Style Admin Console Shell -->
      <div v-else key="console-shell" class="console-workspace-stage">
        <header class="console-mobile-bar">
          <div class="flex items-center gap-2">
            <UiButton
              variant="ghost"
              size="icon"
              aria-label="切换导航菜单"
              @click="mobileNavOpen = !mobileNavOpen"
            >
              <X v-if="mobileNavOpen" :size="16" />
              <Menu v-else :size="16" />
            </UiButton>
            <span class="text-[13px] font-semibold">{{ currentNavItem.label }}</span>
          </div>
          <a href="/" class="workspace-link">工作区</a>
        </header>

        <div
          class="console-shell"
          :class="{ 'is-resizing': layout.isResizing.value }"
          :style="shellStyle"
          :data-resizing="layout.isResizing.value ? 'true' : 'false'"
        >
          <!-- Left Navigation Island -->
          <aside
            class="console-nav"
            :class="{ 'is-mobile-open': mobileNavOpen, 'is-resizing': layout.isResizing.value }"
            data-testid="admin-nav"
          >
            <UiResizeHandle
              v-if="!layout.isMobileViewport.value"
              edge="right"
              :value="layout.effectiveNavWidth.value"
              :min="ADMIN_NAV_MIN_WIDTH"
              :max="ADMIN_NAV_MAX_WIDTH"
              :default-value="ADMIN_NAV_DEFAULT_WIDTH"
              ariaLabel="调整导航栏宽度"
              data-testid="admin-nav-resize-handle"
              @resize-start="layout.setResizing(true)"
              @resize="layout.setNavWidth"
              @resize-end="layout.setResizing(false)"
              @reset="layout.resetNavWidth"
            />
            <div class="console-nav-scroll">
              <div class="console-nav-brand" aria-label="Tinadec Self-Host Admin">
                <div class="console-brand-row">
                  <BrandLogo :size="20" />
                  <TinadecCalligraphy :size="15" />
                </div>
                <div class="text-[11px] text-[var(--text-muted)] truncate w-full">
                  {{ store.setupStatus?.workspace_name || 'Self-Host Admin' }} · /admin/
                </div>
              </div>

              <nav class="flex flex-col gap-3" aria-label="企业管理模块导航">
                <div v-for="group in NAV_GROUPS" :key="group.title" class="flex flex-col gap-0.5">
                  <div class="console-nav-group-title">{{ group.title }}</div>
                  <div class="console-nav-list">
                    <button
                      v-for="item in group.items"
                      :key="item.key"
                      type="button"
                      class="console-nav-item"
                      :class="{ 'is-active': store.activeModule === item.key }"
                      :disabled="Boolean(item.requiresInitialized && !store.isInitialized)"
                      :data-testid="`admin-nav-${item.key}`"
                      @click="selectModule(item)"
                    >
                      <component :is="item.icon" :size="15" />
                      <span class="truncate">{{ item.label }}</span>
                      <span
                        v-if="item.key === 'members' && store.pendingAdmissionsCount > 0"
                        class="console-nav-badge"
                        data-testid="admin-nav-pending-badge"
                      >
                        {{ store.pendingAdmissionsCount }}
                      </span>
                    </button>
                  </div>
                </div>
              </nav>

              <div class="console-nav-footer">
                <div
                  v-if="store.session"
                  class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--bg-primary)] p-2.5 flex flex-col gap-1.5"
                >
                  <div class="flex items-center justify-between gap-2">
                    <span class="text-xs font-semibold truncate">
                      {{ store.session.display_name || store.session.handle }}
                    </span>
                    <UiBadge variant="secondary">{{ store.session.base_role }}</UiBadge>
                  </div>
                  <div class="text-[11px] text-[var(--text-muted)] truncate mono-code">
                    {{ store.session.channel_id }}
                  </div>
                  <div
                    v-if="store.sessionSource === 'shared_workspace'"
                    class="text-[10px] text-[var(--text-muted)]"
                    data-testid="admin-sso-source-badge"
                  >
                    已复用工作区登录态（返回工作区保持登录）
                  </div>
                  <UiButton
                    variant="ghost"
                    size="xs"
                    class="w-full justify-start mt-0.5"
                    data-testid="admin-signout-btn"
                    @click="store.signOut()"
                  >
                    <LogOut :size="12" />
                    <span>退出账号登录</span>
                  </UiButton>
                </div>

                <div class="flex items-center gap-2">
                  <a
                    href="/"
                    class="workspace-link flex-1"
                    data-testid="admin-return-workspace"
                  >
                    <ArrowLeft :size="13" />
                    <span>返回工作区 /</span>
                  </a>
                  <UiButton
                    variant="outline"
                    size="sm"
                    :aria-label="theme === 'dark' ? '切换浅色主题' : '切换深色主题'"
                    @click="toggleTheme()"
                  >
                    <Sun v-if="theme === 'dark'" :size="14" />
                    <Moon v-else :size="14" />
                  </UiButton>
                </div>
              </div>
            </div>
          </aside>

          <!-- Right Content Island -->
          <main class="console-content-island">
            <div class="console-content-header">
              <Transition name="console-header" mode="out-in">
                <div :key="currentNavItem.key" class="min-w-0">
                  <h1 class="text-[18px] font-bold tracking-tight text-[var(--text-primary)]">
                    {{ currentNavItem.label }}
                  </h1>
                  <p class="text-xs text-[var(--text-secondary)] mt-0.5">
                    {{ currentNavItem.desc }}
                  </p>
                </div>
              </Transition>

              <div class="flex items-center gap-2 shrink-0">
                <span
                  class="status-pill"
                  :class="store.isInitialized ? 'status-pill--ok' : 'status-pill--warn'"
                >
                  <span>{{ store.isInitialized ? '已激活' : '待初始化' }}</span>
                </span>
                <UiButton variant="outline" size="sm" @click="store.bootstrap()">
                  <RefreshCw :size="13" />
                  <span>刷新状态</span>
                </UiButton>
              </div>
            </div>

            <div class="console-content-scroll">
              <div
                v-if="
                  (store.activeModule === 'members' || store.activeModule === 'diagnostics') &&
                  (hasServerUpdate || Boolean(store.health?.server_version))
                "
                class="console-container console-container--wide mb-4"
              >
                <ServerVersionCard />
              </div>
              <Transition name="console-view" mode="out-in">
                <MembersAdmissionsPanel v-if="store.activeModule === 'members'" key="members" />
                <InvitesPanel v-else-if="store.activeModule === 'invites'" key="invites" />
                <SpacesGroupsPanel v-else-if="store.activeModule === 'spaces'" key="spaces" />
                <RbacMatrixPanel v-else-if="store.activeModule === 'rbac'" key="rbac" />
                <OfficeNodesPanel v-else-if="store.activeModule === 'office'" key="office" />
                <GuestVisibilityPanel v-else-if="store.activeModule === 'guests'" key="guests" />
                <AuditLogPanel v-else-if="store.activeModule === 'audit-logs'" key="audit-logs" />
                <StorageBackendPanel v-else-if="store.activeModule === 'storage'" key="storage" />
                <RtcRelayPanel v-else-if="store.activeModule === 'rtc'" key="rtc" />
                <IntegrationsPanel v-else-if="store.activeModule === 'integrations'" key="integrations" />
                <BackupMaintenancePanel v-else-if="store.activeModule === 'backups'" key="backups" />
                <ChannelLicensePanel v-else-if="store.activeModule === 'channel'" key="channel" />
                <MailGatewayPanel v-else-if="store.activeModule === 'mail'" key="mail" />
                <DiagnosticsPanel v-else-if="store.activeModule === 'diagnostics'" key="diagnostics" />
                <SetupWizardPanel v-else-if="store.activeModule === 'setup'" key="setup" />
              </Transition>
            </div>
          </main>
        </div>
      </div>
    </Transition>
  </div>
</template>
