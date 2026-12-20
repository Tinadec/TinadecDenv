<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  ArrowRight,
  Bot,
  Check,
  Cloud,
  Copy,
  ExternalLink,
  GitBranch,
  Globe,
  Laptop,
  LayoutDashboard,
  Lock,
  MessageSquare,
  Monitor,
  Moon,
  Server,
  ShieldCheck,
  Sun,
  Terminal,
  Users,
} from '@lucide/vue'
import { TinadecCalligraphy } from '@denv/tinadec-ui'
import { UiButton } from '@denv/tinadec-ui/ui'
import { useTheme, type ThemeMode } from '../composables/useTheme'

const props = defineProps<{
  busy?: boolean
  error?: string | null
  serverUrl?: string
}>()

const emit = defineEmits<{
  (e: 'login-github'): void
}>()

const { locale } = useI18n()
const { theme, setTheme } = useTheme()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const resolvedOfficialUrl = computed(
  () => (props.serverUrl || 'https://denv.lincube.top').replace(/\/+$/, ''),
)

const dockerCommand = computed(
  () =>
    `docker run -d --name denv-selfhost -p 8090:8090 \\\n  -e DENV_PUBLIC_URL=https://chat.your-domain.com \\\n  -e DENV_OFFICIAL_URL=${resolvedOfficialUrl.value} \\\n  -v denv-data:/data \\\n  ghcr.io/tinadec/denv-selfhost:latest`,
)

const copiedDocker = ref(false)
const pageRef = ref<HTMLElement | null>(null)

async function copyDockerCommand(): Promise<void> {
  try {
    await navigator.clipboard.writeText(dockerCommand.value)
    copiedDocker.value = true
    setTimeout(() => {
      copiedDocker.value = false
    }, 2000)
  } catch {
    // Ignore clipboard rejection
  }
}

function scrollToTop(): void {
  pageRef.value?.scrollTo({ top: 0, behavior: 'smooth' })
}

function scrollToSection(id: string): void {
  if (typeof document === 'undefined') return
  document.getElementById(id)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}

function handleTheme(mode: ThemeMode): void {
  setTheme(mode)
}
</script>

<template>
  <div ref="pageRef" class="olp-page" data-testid="auth-github-only-panel">
    <!-- Sticky Top Navbar -->
    <header class="olp-nav-wrap">
      <div class="olp-container olp-nav">
        <a href="#top" class="olp-brand" aria-label="Tinadec" @click.prevent="scrollToTop">
          <img
            src="/favicon.png"
            alt="Tinadec"
            class="olp-brand-icon"
            width="28"
            height="28"
          />
          <TinadecCalligraphy :size="17" />
          <span class="olp-brand-badge">Denv</span>
        </a>

        <nav class="olp-nav-links" aria-label="Primary">
          <button type="button" class="olp-nav-link" @click="scrollToSection('olp-features')">
            {{ copy('核心能力', 'Features') }}
          </button>
          <button type="button" class="olp-nav-link" @click="scrollToSection('olp-architecture')">
            {{ copy('官方云与自部署', 'Cloud & Self-Host') }}
          </button>
          <button type="button" class="olp-nav-link" @click="scrollToSection('olp-ecosystem')">
            {{ copy('生态与部署', 'Ecosystem') }}
          </button>
        </nav>

        <div class="olp-nav-actions">
          <div class="olp-theme-switch" role="group" :aria-label="copy('主题切换', 'Theme')">
            <button
              type="button"
              class="olp-theme-btn"
              :class="{ 'is-active': theme === 'light' }"
              :title="copy('浅色', 'Light')"
              @click="handleTheme('light')"
            >
              <Sun :size="13" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="olp-theme-btn"
              :class="{ 'is-active': theme === 'dark' }"
              :title="copy('深色', 'Dark')"
              @click="handleTheme('dark')"
            >
              <Moon :size="13" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="olp-theme-btn"
              :class="{ 'is-active': theme === 'system' }"
              :title="copy('跟随系统', 'System')"
              @click="handleTheme('system')"
            >
              <Monitor :size="13" aria-hidden="true" />
            </button>
          </div>

          <a
            href="https://github.com/Tinadec/TinadecDenv"
            target="_blank"
            rel="noopener noreferrer"
            class="olp-gh-link"
          >
            <GitBranch :size="14" aria-hidden="true" />
            <span>GitHub</span>
          </a>

          <UiButton
            type="button"
            variant="default"
            size="sm"
            class="olp-cta-btn"
            :disabled="busy"
            @click="emit('login-github')"
          >
            <ShieldCheck :size="14" aria-hidden="true" />
            <span>{{ copy('GitHub 登录', 'Sign in') }}</span>
          </UiButton>
        </div>
      </div>
    </header>

    <main id="top" class="olp-main">
      <!-- Hero Section -->
      <section class="olp-hero olp-container">
        <div class="olp-hero-badge">
          <span class="olp-hero-dot" aria-hidden="true" />
          <span>{{ copy('TinadecDenv / TinadecOffice / TinadecTerminal 一体化协作生态', 'TinadecDenv / TinadecOffice / TinadecTerminal Unified Ecosystem') }}</span>
        </div>

        <h1 class="olp-hero-title">
          {{ copy('人机协同的新一代工作空间', 'The Collaborative Workspace Built for Humans and AI') }}
        </h1>

        <p class="olp-hero-subtitle">
          {{
            copy(
              '一个 GitHub 账号通行官方云、任意自部署服务器与桌面端。把实时通讯、频道通讯录、项目管理、协作画布与本地 AI 伙伴算力真正打通，数据主权始终归你掌控。',
              'One GitHub identity across Official Cloud, any self-hosted server, and Desktop. Unite real-time messaging, team directories, project boards, collaborative canvas, and local AI companion nodes while keeping full data ownership.',
            )
          }}
        </p>

        <div
          v-if="error"
          class="olp-error-banner"
          role="alert"
          data-testid="auth-github-error"
        >
          <AlertCircle :size="15" aria-hidden="true" />
          <span>{{ error }}</span>
        </div>

        <div class="olp-hero-cta">
          <UiButton
            type="button"
            variant="default"
            size="default"
            class="olp-hero-primary-btn"
            data-testid="auth-github-login-btn"
            :disabled="busy"
            @click="emit('login-github')"
          >
            <ShieldCheck :size="16" aria-hidden="true" />
            <span>{{ copy('使用 GitHub 登录 / 免费开始', 'Continue with GitHub') }}</span>
            <ArrowRight :size="15" aria-hidden="true" />
          </UiButton>

          <UiButton
            type="button"
            variant="outline"
            size="default"
            class="olp-hero-secondary-btn"
            @click="scrollToSection('olp-ecosystem')"
          >
            <Server :size="15" aria-hidden="true" />
            <span>{{ copy('自部署 Docker 指南', 'Self-Host with Docker') }}</span>
          </UiButton>
        </div>

        <p class="olp-hero-note">
          {{
            copy(
              '首次授权自动创建 Tinadec 统一账号并同步 GitHub 头像，零密码记忆负担。',
              'First sign-in automatically creates your unified Tinadec account and syncs your GitHub avatar.',
            )
          }}
        </p>

        <!-- Clean Architecture Topology Preview -->
        <div class="olp-topo-grid" data-testid="olp-topology-preview">
          <div class="olp-topo-card">
            <div class="olp-topo-head">
              <Globe :size="16" class="olp-accent-icon" aria-hidden="true" />
              <strong>{{ copy('统一客户端入口', 'Unified Client') }}</strong>
            </div>
            <p>
              {{
                copy(
                  '打开本官网或 TinadecOffice 桌面端，一个左侧栏同时切换官方云工作区与多个自部署服务器。',
                  'Switch seamlessly between Official Cloud workspaces and multiple self-hosted servers in one sidebar.',
                )
              }}
            </p>
          </div>

          <div class="olp-topo-card olp-topo-card--highlight">
            <div class="olp-topo-head">
              <Cloud :size="16" class="olp-accent-icon" aria-hidden="true" />
              <strong>{{ copy('官方中枢控制面', 'Official Control Plane') }}</strong>
            </div>
            <p>
              {{
                copy(
                  '统一承载 GitHub 身份认证、跨服务器好友与全局私信、公开社区发现与实例授权。',
                  'Hosts unified GitHub identity, cross-server friends & global DMs, public directory, and entitlements.',
                )
              }}
            </p>
          </div>

          <div class="olp-topo-card">
            <div class="olp-topo-head">
              <Lock :size="16" class="olp-accent-icon" aria-hidden="true" />
              <strong>{{ copy('自部署数据主权', 'Self-Host Data Sovereignty') }}</strong>
            </div>
            <p>
              {{
                copy(
                  '团队聊天、代码工作项、画布、附件与本地 AI 节点算力直连你自己的服务器，不经官方中转。',
                  'Chats, project tasks, canvas, files, and local AI worker nodes connect directly to your own server.',
                )
              }}
            </p>
          </div>
        </div>
      </section>

      <!-- Features Bento Grid -->
      <section id="olp-features" class="olp-section olp-container">
        <div class="olp-section-head">
          <span class="olp-section-eyebrow">{{ copy('核心能力', 'Capabilities') }}</span>
          <h2>{{ copy('为人机并肩工作重新设计的协作套件', 'Designed from the Ground Up for Human-AI Teams') }}</h2>
        </div>

        <div class="olp-bento-grid">
          <article class="olp-feature-card">
            <div class="olp-feature-icon">
              <Users :size="18" aria-hidden="true" />
            </div>
            <h3>{{ copy('频道主页与通讯录', 'Channel Home & Contacts') }}</h3>
            <p>
              {{
                copy(
                  '融合微信/QQ 的清晰通讯录与 Discord 的多频道结构，进入任意工作区先看团队成员、AI 伙伴与群聊总览，想聊谁点谁。',
                  'Combines clear team contact rosters with multi-channel navigation so every workspace opens cleanly to people, AI companions, and rooms.',
                )
              }}
            </p>
          </article>

          <article class="olp-feature-card">
            <div class="olp-feature-icon">
              <MessageSquare :size="18" aria-hidden="true" />
            </div>
            <h3>{{ copy('群聊可折叠 AI 子话题', 'Collapsible AI Work Threads') }}</h3>
            <p>
              {{
                copy(
                  '在任意群聊里随时召集 AI 伙伴开启独立子线程，支持折叠挂载在群聊下方、实时产物回传与会话归档。',
                  'Summon AI companions into dedicated collapsible threads anchored beneath any group chat with live artifacts and archiving.',
                )
              }}
            </p>
          </article>

          <article class="olp-feature-card">
            <div class="olp-feature-icon">
              <Bot :size="18" aria-hidden="true" />
            </div>
            <h3>{{ copy('个人伙伴与团队共享伙伴', 'Personal & Shared AI Companions') }}</h3>
            <p>
              {{
                copy(
                  '既可以把自己本机 TinadecOffice 上的私人伙伴带进团队，也可以部署项目原生共享伙伴，自由调用外部 Agent CLI。',
                  'Bring your personal TinadecOffice companions or attach team-shared project assistants with pluggable external Agent CLI execution.',
                )
              }}
            </p>
          </article>

          <article class="olp-feature-card">
            <div class="olp-feature-icon">
              <LayoutDashboard :size="18" aria-hidden="true" />
            </div>
            <h3>{{ copy('项目管理、协作画布与自动化', 'Projects, Canvas & Automation') }}</h3>
            <p>
              {{
                copy(
                  '内置工作项看板、组织部门权限分层、多人画布空间与 GitHub / CNB 工作流绑定，讨论直接沉淀为可执行任务。',
                  'Built-in work item boards, department RBAC, shared canvas, and GitHub / CNB workflow bindings turn discussions into shipped tasks.',
                )
              }}
            </p>
          </article>

          <article class="olp-feature-card">
            <div class="olp-feature-icon">
              <Globe :size="18" aria-hidden="true" />
            </div>
            <h3>{{ copy('跨服务器好友与全局私信', 'Cross-Server Friends & Global DMs') }}</h3>
            <p>
              {{
                copy(
                  '好友关系与私聊由官方中枢统一承载，无论加入多少家公司或社区的自部署频道，你的联系人和跨服私信永不丢失。',
                  'Your friendships and direct messages stay unified on Official Hub across every self-hosted workspace you join.',
                )
              }}
            </p>
          </article>

          <article class="olp-feature-card">
            <div class="olp-feature-icon">
              <ShieldCheck :size="18" aria-hidden="true" />
            </div>
            <h3>{{ copy('统一 GitHub 身份与企业级治理', 'Unified GitHub SSO & Governance') }}</h3>
            <p>
              {{
                copy(
                  '官方统一 OAuth 鉴权、原始 GitHub 头像同步、全端设备会话吊销，以及自部署独立的 /admin/ 运维控制台。',
                  'GitHub OAuth SSO, synced avatars, cross-device session revocation, and an isolated /admin/ governance console for self-hosters.',
                )
              }}
            </p>
          </article>
        </div>
      </section>

      <!-- Official Cloud vs Self-Host Architecture -->
      <section id="olp-architecture" class="olp-section olp-container">
        <div class="olp-section-head">
          <span class="olp-section-eyebrow">{{ copy('架构选择', 'Deployment Modes') }}</span>
          <h2>{{ copy('官方云开箱即用，自部署完全自主，两者无缝互通', 'Official Cloud or Self-Hosted — Connected as One') }}</h2>
        </div>

        <div class="olp-compare-grid">
          <div class="olp-compare-card">
            <div class="olp-compare-tag">
              <Cloud :size="14" aria-hidden="true" />
              <span>{{ copy('官方云工作区', 'Official Cloud') }}</span>
            </div>
            <h3>{{ copy('零运维，30 秒开启协作', 'Zero Ops, Ready in 30 Seconds') }}</h3>
            <ul class="olp-check-list">
              <li><Check :size="14" aria-hidden="true" /><span>{{ copy('登录即用，直接在网页一键开通多租户云工作区', 'Provision multi-tenant cloud workspaces right after sign-in') }}</span></li>
              <li><Check :size="14" aria-hidden="true" /><span>{{ copy('自带全球 HTTPS 访问、跨服好友与公开社区目录', 'Built-in HTTPS, global friends, and public community discovery') }}</span></li>
              <li><Check :size="14" aria-hidden="true" /><span>{{ copy('同样支持绑定你本地的 TinadecOffice 与 Terminal 算力节点', 'Connect your local TinadecOffice and Terminal worker nodes') }}</span></li>
            </ul>
            <UiButton
              type="button"
              variant="default"
              size="sm"
              class="olp-compare-btn"
              :disabled="busy"
              @click="emit('login-github')"
            >
              <span>{{ copy('登录开通官方云', 'Start on Official Cloud') }}</span>
              <ArrowRight :size="14" aria-hidden="true" />
            </UiButton>
          </div>

          <div class="olp-compare-card">
            <div class="olp-compare-tag olp-compare-tag--alt">
              <Server :size="14" aria-hidden="true" />
              <span>{{ copy('自部署服务器 (denv-selfhost)', 'Self-Host (denv-selfhost)') }}</span>
            </div>
            <h3>{{ copy('单文件 / Docker，数据 100% 留本地', 'Single Binary or Docker, 100% Private Data') }}</h3>
            <ul class="olp-check-list">
              <li><Check :size="14" aria-hidden="true" /><span>{{ copy('SQLite 零依赖启动，消息、文件与项目全部留在你自己的服务器', 'Zero-dependency SQLite storage keeping all team data on your machine') }}</span></li>
              <li><Check :size="14" aria-hidden="true" /><span>{{ copy('在官网左侧栏点 + 号即可用当前官方账号一键免密加入', 'Join seamlessly from the official sidebar with 1-click Tinadec SSO') }}</span></li>
              <li><Check :size="14" aria-hidden="true" /><span>{{ copy('提供 Cloudflare Tunnel / Tailscale 穿透指引与独立 /admin/ 后台', 'Cloudflare Tunnel & Tailscale templates plus dedicated /admin/ console') }}</span></li>
            </ul>
            <UiButton
              type="button"
              variant="outline"
              size="sm"
              class="olp-compare-btn"
              @click="scrollToSection('olp-ecosystem')"
            >
              <span>{{ copy('获取一键部署命令', 'View Docker Command') }}</span>
              <ArrowRight :size="14" aria-hidden="true" />
            </UiButton>
          </div>
        </div>
      </section>

      <!-- Ecosystem & Quick Self-Host Deploy -->
      <section id="olp-ecosystem" class="olp-section olp-container">
        <div class="olp-section-head">
          <span class="olp-section-eyebrow">{{ copy('生态与部署', 'Ecosystem & Self-Host') }}</span>
          <h2>{{ copy('一套账号打通全端工具链', 'One Unified Account Across Every Surface') }}</h2>
        </div>

        <div class="olp-eco-grid">
          <div class="olp-eco-card">
            <Globe :size="18" class="olp-accent-icon" aria-hidden="true" />
            <strong>TinadecDenv Web</strong>
            <p>{{ copy('浏览器直达的统一协作工作台，聚合官方云与全部自部署频道。', 'Unified browser workspace aggregating Official Cloud and all self-hosted channels.') }}</p>
          </div>
          <div class="olp-eco-card">
            <Laptop :size="18" class="olp-accent-icon" aria-hidden="true" />
            <strong>TinadecOffice</strong>
            <p>{{ copy('全功能本地桌面客户端与 AI 伙伴执行节点，直连内网与公网工作区。', 'Native desktop workspace and local AI companion execution node.') }}</p>
          </div>
          <div class="olp-eco-card">
            <Terminal :size="18" class="olp-accent-icon" aria-hidden="true" />
            <strong>TinadecTerminal</strong>
            <p>{{ copy('面向无 GUI 服务器与开发机的 .NET CLI / TUI 分层终端受控节点。', 'Layered .NET CLI & TUI node for headless servers and developer machines.') }}</p>
          </div>
        </div>

        <div class="olp-deploy-box">
          <div class="olp-deploy-head">
            <div>
              <strong>{{ copy('一行 Docker 命令部署你的专属 denv-selfhost 服务器', 'Deploy Your Own denv-selfhost Server in One Command') }}</strong>
              <p>{{ copy('默认对接当前官方身份中心，启动后打开你的域名即可完成初始化并绑定到你的 Tinadec 账号。', 'Pre-wired to this Official Hub. Open your domain after startup to bind your workspace.') }}</p>
            </div>
            <UiButton type="button" variant="outline" size="sm" @click="copyDockerCommand">
              <Check v-if="copiedDocker" :size="13" aria-hidden="true" />
              <Copy v-else :size="13" aria-hidden="true" />
              <span>{{ copiedDocker ? copy('已复制', 'Copied') : copy('复制命令', 'Copy') }}</span>
            </UiButton>
          </div>
          <pre class="olp-code-block"><code>{{ dockerCommand }}</code></pre>
        </div>
      </section>

      <!-- Bottom CTA -->
      <section class="olp-cta-section olp-container">
        <div class="olp-cta-card">
          <h2>{{ copy('准备好开启人机协同工作流了吗？', 'Ready to Build with Your Human-AI Team?') }}</h2>
          <p>{{ copy('使用 GitHub 一键登录，立刻进入 Tinadec 统一工作台。', 'Sign in with GitHub and enter your unified Tinadec workspace now.') }}</p>
          <UiButton
            type="button"
            variant="default"
            size="default"
            class="olp-hero-primary-btn"
            :disabled="busy"
            @click="emit('login-github')"
          >
            <ShieldCheck :size="16" aria-hidden="true" />
            <span>{{ copy('立即使用 GitHub 登录', 'Sign in with GitHub') }}</span>
            <ArrowRight :size="15" aria-hidden="true" />
          </UiButton>
        </div>
      </section>
    </main>

    <footer class="olp-footer">
      <div class="olp-container olp-footer-inner">
        <div class="olp-footer-brand">
          <img src="/favicon.png" alt="Tinadec" class="olp-brand-icon-sm" width="20" height="20" />
          <span>Tinadec Official Hub</span>
        </div>
        <div class="olp-footer-links">
          <a href="https://github.com/Tinadec/TinadecDenv" target="_blank" rel="noopener noreferrer">
            <span>TinadecDenv</span>
            <ExternalLink :size="11" aria-hidden="true" />
          </a>
          <a href="https://github.com/Tinadec" target="_blank" rel="noopener noreferrer">
            <span>GitHub Organization</span>
            <ExternalLink :size="11" aria-hidden="true" />
          </a>
        </div>
      </div>
    </footer>
  </div>
</template>

<style scoped>
.olp-page {
  height: 100vh;
  height: 100dvh;
  width: 100%;
  overflow-y: auto;
  overflow-x: hidden;
  -webkit-overflow-scrolling: touch;
  scroll-behavior: smooth;
  background: var(--bg-primary);
  color: var(--text-primary);
  display: block;
  user-select: text;
  -webkit-user-select: text;
}

.olp-container {
  width: 100%;
  max-width: 1120px;
  margin: 0 auto;
  padding: 0 24px;
}

.olp-nav-wrap {
  position: sticky;
  top: 0;
  z-index: 40;
  border-bottom: 1px solid var(--border-muted);
  background: color-mix(in srgb, var(--bg-primary) 88%, transparent);
  backdrop-filter: blur(14px);
}

.olp-nav {
  height: 62px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
}

.olp-brand {
  display: inline-flex;
  align-items: center;
  gap: 9px;
  text-decoration: none;
  color: var(--text-primary);
}

.olp-brand-icon {
  width: 28px;
  height: 28px;
  border-radius: 7px;
  display: block;
}

.olp-brand-icon-sm {
  width: 20px;
  height: 20px;
  border-radius: 5px;
  display: block;
}

.olp-brand-badge {
  padding: 2px 7px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  background: color-mix(in srgb, #1b74f5 14%, transparent);
  color: #1b74f5;
}

.olp-nav-links {
  display: flex;
  align-items: center;
  gap: 6px;
}

.olp-nav-link {
  padding: 6px 12px;
  border-radius: 8px;
  border: none;
  background: transparent;
  color: var(--text-secondary);
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.14s ease, color 0.14s ease;
}

.olp-nav-link:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.olp-nav-actions {
  display: flex;
  align-items: center;
  gap: 10px;
}

.olp-theme-switch {
  display: inline-flex;
  align-items: center;
  padding: 2px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
}

.olp-theme-btn {
  width: 26px;
  height: 26px;
  border-radius: 7px;
  border: none;
  background: transparent;
  color: var(--text-muted);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}

.olp-theme-btn.is-active {
  background: var(--bg-primary);
  color: var(--text-primary);
  box-shadow: var(--shadow-subtle);
}

.olp-gh-link {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  border-radius: 8px;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-secondary);
  text-decoration: none;
}

.olp-gh-link:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.olp-cta-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.olp-main {
  flex: 1;
}

.olp-hero {
  padding-top: 72px;
  padding-bottom: 56px;
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
}

.olp-hero-badge {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 5px 13px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
  margin-bottom: 22px;
}

.olp-hero-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: #1b74f5;
}

.olp-hero-title {
  margin: 0 0 18px;
  max-width: 780px;
  font-size: clamp(32px, 5vw, 52px);
  line-height: 1.12;
  letter-spacing: -0.03em;
  font-weight: 750;
  color: var(--text-primary);
}

.olp-hero-subtitle {
  margin: 0 0 28px;
  max-width: 660px;
  font-size: 16px;
  line-height: 1.65;
  color: var(--text-secondary);
}

.olp-error-banner {
  margin-bottom: 18px;
  padding: 10px 14px;
  border-radius: 10px;
  border: 1px solid var(--border-error);
  background: var(--bg-error);
  color: var(--text-error);
  font-size: 13px;
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.olp-hero-cta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 12px;
}

.olp-hero-primary-btn {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 0 22px;
  height: 44px;
  font-size: 14px;
  font-weight: 600;
  background: #1b74f5;
  color: #ffffff;
  border-color: #1b74f5;
}

.olp-hero-primary-btn:hover {
  background: #1464eb;
  border-color: #1464eb;
  color: #ffffff;
}

.olp-hero-secondary-btn {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 0 20px;
  height: 44px;
  font-size: 14px;
  font-weight: 600;
}

.olp-hero-note {
  margin: 14px 0 44px;
  font-size: 12.5px;
  color: var(--text-muted);
}

.olp-topo-grid {
  width: 100%;
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
  text-align: left;
}

.olp-topo-card {
  padding: 18px 20px;
  border-radius: 14px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.olp-topo-card--highlight {
  border-color: color-mix(in srgb, #1b74f5 40%, var(--border-card));
  background: color-mix(in srgb, #1b74f5 5%, var(--bg-secondary));
}

.olp-topo-head {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 14px;
}

.olp-topo-card p {
  margin: 0;
  font-size: 13px;
  line-height: 1.55;
  color: var(--text-secondary);
}

.olp-accent-icon {
  color: #1b74f5;
  flex-shrink: 0;
}

.olp-section {
  padding-top: 56px;
  padding-bottom: 32px;
  scroll-margin-top: 76px;
}

.olp-section-head {
  margin-bottom: 28px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.olp-section-eyebrow {
  font-size: 12px;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.06em;
  color: #1b74f5;
}

.olp-section-head h2 {
  margin: 0;
  font-size: clamp(22px, 3vw, 30px);
  letter-spacing: -0.02em;
  color: var(--text-primary);
}

.olp-bento-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
}

.olp-feature-card {
  padding: 20px;
  border-radius: 14px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.olp-feature-icon {
  width: 36px;
  height: 36px;
  border-radius: 10px;
  background: color-mix(in srgb, #1b74f5 12%, var(--bg-tertiary));
  color: #1b74f5;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}

.olp-feature-card h3 {
  margin: 0;
  font-size: 15px;
  font-weight: 650;
  color: var(--text-primary);
}

.olp-feature-card p {
  margin: 0;
  font-size: 13px;
  line-height: 1.6;
  color: var(--text-secondary);
}

.olp-compare-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
}

.olp-compare-card {
  padding: 24px;
  border-radius: 16px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.olp-compare-tag {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  width: fit-content;
  padding: 4px 10px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 600;
  background: color-mix(in srgb, #1b74f5 14%, transparent);
  color: #1b74f5;
}

.olp-compare-tag--alt {
  background: var(--bg-tertiary);
  color: var(--text-primary);
}

.olp-compare-card h3 {
  margin: 0;
  font-size: 18px;
  font-weight: 650;
}

.olp-check-list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 10px;
  flex: 1;
}

.olp-check-list li {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  font-size: 13.5px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.olp-check-list svg {
  margin-top: 3px;
  color: var(--accent-success);
  flex-shrink: 0;
}

.olp-compare-btn {
  width: fit-content;
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.olp-eco-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
  margin-bottom: 18px;
}

.olp-eco-card {
  padding: 18px;
  border-radius: 14px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.olp-eco-card strong {
  font-size: 14.5px;
}

.olp-eco-card p {
  margin: 0;
  font-size: 13px;
  line-height: 1.55;
  color: var(--text-secondary);
}

.olp-deploy-box {
  padding: 20px;
  border-radius: 16px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.olp-deploy-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.olp-deploy-head strong {
  display: block;
  font-size: 14.5px;
  margin-bottom: 4px;
}

.olp-deploy-head p {
  margin: 0;
  font-size: 12.5px;
  color: var(--text-muted);
}

.olp-code-block {
  margin: 0;
  padding: 14px 16px;
  border-radius: 10px;
  border: 1px solid var(--border-muted);
  background: var(--bg-tertiary);
  color: var(--text-primary);
  font-family: var(--font-mono);
  font-size: 12.5px;
  line-height: 1.6;
  overflow-x: auto;
}

.olp-cta-section {
  padding-top: 36px;
  padding-bottom: 64px;
}

.olp-cta-card {
  padding: 36px 24px;
  border-radius: 18px;
  border: 1px solid color-mix(in srgb, #1b74f5 32%, var(--border-card));
  background: color-mix(in srgb, #1b74f5 6%, var(--bg-secondary));
  text-align: center;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
}

.olp-cta-card h2 {
  margin: 0;
  font-size: 24px;
  font-weight: 700;
}

.olp-cta-card p {
  margin: 0 0 8px;
  font-size: 14px;
  color: var(--text-secondary);
}

.olp-footer {
  border-top: 1px solid var(--border-muted);
  padding: 20px 0;
}

.olp-footer-inner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  font-size: 12.5px;
  color: var(--text-muted);
}

.olp-footer-brand {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-weight: 600;
  color: var(--text-secondary);
}

.olp-footer-links {
  display: flex;
  align-items: center;
  gap: 16px;
}

.olp-footer-links a {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--text-muted);
  text-decoration: none;
}

.olp-footer-links a:hover {
  color: var(--text-primary);
}

@media (max-width: 900px) {
  .olp-nav-links,
  .olp-gh-link {
    display: none;
  }

  .olp-topo-grid,
  .olp-bento-grid,
  .olp-compare-grid,
  .olp-eco-grid {
    grid-template-columns: 1fr;
  }

  .olp-hero {
    padding-top: 44px;
  }
}
</style>
