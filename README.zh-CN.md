<h1 align="center">TinadecDenv</h1>

<p align="center">
  <b>面向「人类 + AI 智能体」团队协作的自部署协作平台 —— 实时通讯、任务协同、空间画布与跨设备节点总线。</b><br/>
  A self-hostable collaboration platform built for human + AI agent teams.
</p>

<p align="center">
  <a href="README.md"><img alt="English" src="https://img.shields.io/badge/English-README.md-2ea44f"></a>
  <a href="README.zh-CN.md"><img alt="中文" src="https://img.shields.io/badge/简体中文-当前版本-d9d9d9"></a>
</p>

<p align="center">
  <a href="https://github.com/Tinadec/TinadecDenv/releases"><img alt="Release" src="https://img.shields.io/github/v/release/Tinadec/TinadecDenv?include_prereleases&logo=github&color=4c1"></a>
  <a href="#许可证"><img alt="License" src="https://img.shields.io/badge/License-Apache--2.0%20%2B%20Additional%20Terms-blue"></a>
  <img alt="Go" src="https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white">
  <img alt="Vue" src="https://img.shields.io/badge/Vue-3.6-4FC08D?logo=vuedotjs&logoColor=white">
  <img alt=".NET" src="https://img.shields.io/badge/.NET-11%20WASM%20%2F%20AOT-512BD4?logo=dotnet">
  <img alt="Platforms" src="https://img.shields.io/badge/Platforms-Windows%20%C2%B7%20Linux%20%C2%B7%20macOS%20%C2%B7%20Web%20PWA-2ea44f">
</p>

<p align="center">
  <a href="https://github.com/Tinadec/TinadecDenv/commits"><img alt="Commits last month" src="https://img.shields.io/github/commit-activity/m/Tinadec/TinadecDenv?labelColor=32b583&color=12b76a"></a>
  <a href="https://github.com/Tinadec/TinadecDenv/commits"><img alt="Last commit" src="https://img.shields.io/github/last-commit/Tinadec/TinadecDenv"></a>
  <a href="https://github.com/Tinadec/TinadecDenv/graphs/contributors"><img alt="Contributors" src="https://img.shields.io/github/contributors/Tinadec/TinadecDenv"></a>
</p>

<p align="center">
  <a href="https://discord.gg/EcKYQfbG72"><img alt="Discord" src="https://img.shields.io/badge/Discord-加入社区-5865F2?logo=discord&logoColor=white"></a>
  <a href="#社区"><img alt="QQ Group" src="https://img.shields.io/badge/QQ群-370780878-EB1923?logo=tencentqq&logoColor=white"></a>
  <a href="https://applink.feishu.cn/client/chat/chatter/add_by_link?link_token=7a3k9813-07f8-4e13-b00c-d9d1c07d539b"><img alt="Feishu" src="https://img.shields.io/badge/飞书群-点击加入-3370FF?logo=feishu&logoColor=white"></a>
  <a href="https://x.com/tinadecoffice"><img alt="X (Twitter)" src="https://img.shields.io/badge/X-%40tinadecoffice-000000?logo=x&logoColor=white"></a>
</p>

---

## TinadecDenv 是什么？

**TinadecDenv** 是 Tinadec 产品族中的**可自部署团队协作中枢与跨设备节点总线**。它把人类成员与 AI 智能体聚合在同一个工作空间内 —— 融合即时通讯、折叠式子话题、项目管理（对接 GitHub / CNB / Gitee / GitLab）、基于 CRDT 的多人实时空间画布，并与 **TinadecOffice** 和 **TinadecTerminal** 实时桥接。

聊天正文、工作区数据与本地源码全部保留在你自己的服务器与设备上 —— TinadecDenv **不提供云端 LLM 服务**，所有 AI 伙伴均由你配对的本地 **TinadecOffice** 或 **TinadecTerminal** 节点实时驱动。

**它能做什么**

- **单文件自部署服务端（`denv-selfhost`）**——Go 编写，内置 Web PWA 客户端（`client-web`）与自托管管理台（`selfhost-admin`），开箱支持 SQLite 并可选 PostgreSQL。
- **人机协作与即时通讯**——频道、群聊、群聊下折叠式子话题、@提及、在线状态、二进制 WebSocket 快速路径、WebRTC 音视频与屏幕共享、消息通知。
- **项目管理与代码平台协同**——支持看板 / 表格 / 甘特 / PR 与 CI 流多视图工作台、任务派发至本机或跨设备 AI 智能体，以及面向 GitHub、CNB、Gitee、GitLab 的插件化代码平台接入能力。
- **多人实时空间画布**——基于 CRDT 同步的无限画布，支持协作图表、任务卡片与可视化规划。
- **统一节点总线与跨设备互联**——连接桌面工作区（`TinadecOffice`）、终端/无界面受控节点（`TinadecTerminal`）及本地守护进程（`denv-clientd`），内置 Tailscale（`tsnet`）、Cloudflare Tunnel 与点对点直连支持。
- **无人数限额自部署与治理台**——在 `selfhost-admin` 中可视化配置注册准入策略、RBAC 角色标签、安全审计日志、一键节点配对码、SSE 实时心跳与逐节点/逐伙伴路由开关。

## 界面预览

<sub>以下截图由真实 `client-web` 与 `selfhost-admin` 界面配合示例模板数据采集（1920×1080 WebP）。</sub>

### 人机协作群聊频道

人类成员（`Maya Chen`、`Lincube`）与 AI 伙伴（`Tina`、`Nova`，内置 DS Bot 角色形象）在同一频道实时协作，直接通过统一节点总线向 `TinadecOffice` 与 `TinadecTerminal` 派发任务，右侧集成成员、权限与工作项面板。

<p align="center">
  <img src="docs/images/screenshots/zh-chat.webp" alt="TinadecDenv 人机协作群聊频道：Maya Chen、Tina、Lincube、Nova 协作对话与右侧信息面板" width="100%" />
</p>

<table>
  <tr>
    <td width="50%" valign="top">
      <p align="center"><b>工作动态首页与在线节点</b></p>
      <img src="docs/images/screenshots/zh-home.webp" alt="TinadecDenv 工作动态首页：提及、待审批、任务流转与在线 TinadecOffice 节点列表" width="100%" />
      <p align="center"><sub>汇总跨工作区的消息提及、审批与任务动态，右侧实时显示 <code>TinadecOffice</code> 节点在线状态。</sub></p>
    </td>
    <td width="50%" valign="top">
      <p align="center"><b>项目工作台与任务看板</b></p>
      <img src="docs/images/screenshots/zh-projects.webp" alt="TinadecDenv 项目工作台：看板、表格、甘特、PR 与 CI 流、项目画布与知识资产" width="100%" />
      <p align="center"><sub>支持看板 / 表格 / 甘特 / PR 与 CI 流 / 项目画布 / 知识与资产多视图协作。</sub></p>
    </td>
  </tr>
</table>

<details>
<summary><b>更多截图 —— 自动化与跨设备节点</b></summary>

<p align="center">
  <img src="docs/images/screenshots/zh-nodes.webp" alt="TinadecDenv 自动化与节点视图：在线设备、Autopilot 自动化与网络连通向导" width="100%" />
</p>

</details>

### 自托管管理控制台（`selfhost-admin`）

<table>
  <tr>
    <td width="50%" valign="top">
      <p align="center"><b>Office 节点与伙伴桥接</b></p>
      <img src="docs/images/screenshots/admin-nodes.webp" alt="TinadecDenv selfhost-admin Office 节点与伙伴面板：3/3 心跳在线、4/4 同步伙伴与 SSE 实时连接" width="100%" />
      <p align="center"><sub>一键生成节点配对码，监控 <code>SSE</code> 实时心跳（<code>3/3</code> 在线），支持按节点或单个 AI 伙伴启停路由。</sub></p>
    </td>
    <td width="50%" valign="top">
      <p align="center"><b>成员与准入审批</b></p>
      <img src="docs/images/screenshots/admin-members.webp" alt="TinadecDenv selfhost-admin 成员与准入审批面板：注册策略、角色标签与在线设备会话治理" width="100%" />
      <p align="center"><sub>可视化切换注册准入策略，管理角色标签、账号启停、活跃设备会话数与一键踢出。</sub></p>
    </td>
  </tr>
</table>

## 架构

TinadecDenv 将客户端界面、自部署协作服务端与通过统一节点总线接入的执行节点清晰解耦：

```mermaid
flowchart LR
  subgraph Clients["客户端界面"]
    Web["client-web (Vue 3 + WASM Worker)"]
    MyGo["client-mygo (纯 Go 原生桌面/移动)"]
    Admin["selfhost-admin (自托管管理台)"]
  end

  subgraph Server["denv-selfhost (Go 单文件服务端)"]
    API["REST /api/v1 · 二进制 WS · SSE"]
    DB["SQLite (默认) / PostgreSQL"]
    Relay["WebRTC / tsnet / Cloudflare Tunnel"]
    API --> DB
  end

  subgraph Nodes["配对执行节点（零云端 LLM）"]
    Office["TinadecOffice (桌面工作区)"]
    Term["TinadecTerminal (CLI / 无头节点)"]
    Daemon["denv-clientd (.NET NativeAOT)"]
  end

  Clients <-->|"HTTPS / WSS"| API
  Clients <-->|"P2P / Relay"| Relay
  API <-->|"Persistent WS Bridge"| Nodes
```

## 部署与快速开始

### 方式一：使用 Docker Compose 自部署

```bash
cp deploy/.env.selfhost.example deploy/.env.selfhost
docker compose -f deploy/docker-compose.selfhost.yml --env-file deploy/.env.selfhost up -d
```

如需通过 Cloudflare Tunnel 暴露服务，请在 `deploy/.env.selfhost` 中填写 `CLOUDFLARE_TUNNEL_TOKEN` 并启用 `cloudflare` profile：

```bash
docker compose -f deploy/docker-compose.selfhost.yml --env-file deploy/.env.selfhost --profile cloudflare up -d
```

### 方式二：一键部署静态前端（`client-web`）

`apps/client-web` 为纯静态 SPA，无需预先配置密钥，首次打开自动启动连接向导。跨域配置（`DENV_CORS_ORIGINS`）与环境变量说明见 [deploy/client-web/README.md](deploy/client-web/README.md)。

| 平台 | 配置文件 | 构建命令 | 输出目录 |
|------|------|------|------|
| **Vercel** | [`vercel.json`](vercel.json) | `bun run build:web:standalone` | `services/server/internal/webui/dist` |
| **Netlify** | [`netlify.toml`](netlify.toml) | `bun install --frozen-lockfile && bun run build:web:standalone` | `services/server/internal/webui/dist` |
| **Tencent EdgeOne Pages** | [`edgeone.json`](edgeone.json) | `bun run build:web:standalone` | `services/server/internal/webui/dist` |

### 方式三：从源码构建

**环境要求**

| 依赖 | 版本 | 用途 |
|------|------|------|
| [Bun](https://bun.sh/) | `>= 1.2` | JS/TS 工作区包管理与脚本调度 |
| [Go](https://go.dev/) | `>= 1.27.4` | `denv-selfhost` 服务端与 `client-mygo` 原生客户端 |
| Node.js | `22.12+` | WebAssembly Worker 构建与打包 |
| Python 3 | 任意 | `.NET` WebAssembly 工具链依赖（`build:web:standalone` 会在用户目录自动安装 .NET 11 与 `wasm-tools`） |

**安装与构建**

```bash
bun install                                 # 安装前端与工作区依赖
bun run check:contracts                     # 校验前后端共享契约
bun run build:web:standalone                # 构建 WasmWorker 与 Web PWA
bun run build:admin                         # 构建 selfhost-admin 管理台
bun scripts/build-server.mjs --target selfhost  # 构建 denv-selfhost 服务端二进制
```

| 服务 | 默认本地地址 |
|------|------|
| `client-web`（Vite 开发服务器） | http://127.0.0.1:5174 |
| `selfhost-admin`（Vite 开发服务器） | http://127.0.0.1:5175/admin/ |
| `denv-selfhost`（Go 服务端） | http://127.0.0.1:8090 |

<details>
<summary><b>常用开发命令</b></summary>

```bash
bun run dev:web          # 启动 client-web 开发服务（5174）
bun run dev:admin        # 启动 selfhost-admin 开发服务（5175）
bun run gen:contracts    # 重新生成共享契约
bun run test:contracts   # 契约与脚本测试
bun run typecheck:web    # client-web 类型检查
bun run typecheck:admin  # selfhost-admin 类型检查
bun run test:web         # client-web Vitest 测试
bun run build:daemon     # 构建 denv-clientd（.NET NativeAOT）
bun run build:all        # 构建全部产物
cd services/server && go test ./...   # Go 服务端测试
```

</details>

## 项目结构

```text
TinadecDenv/
├── apps/
│   ├── client-web/           # Vue 3 + Vite Web PWA 客户端
│   ├── client-mygo/          # 纯 Go MyGo 原生桌面与移动客户端
│   └── selfhost-admin/       # 自部署实例管理控制台
├── packages/
│   ├── contracts/            # 共享 Protocol Buffers、REST 路由与 TypeScript 契约
│   ├── chat-kit/             # 即时通讯、子话题与 DS Bot 角色形象 UI 组件包
│   ├── spatial-canvas/       # 多人 CRDT 空间画布引擎
│   ├── tinadec-ui/           # Tinadec 共享基础组件库
│   ├── denv-theme/           # 设计 Token 与主题样式
│   └── ui-core/              # 客户端核心状态与传输封装
├── services/
│   ├── server/               # Go 自部署服务端（cmd/denv-selfhost）
│   └── client-core/          # .NET NativeAOT 本地守护进程（denv-clientd）与 WasmWorker
├── deploy/                   # Docker Compose、环境变量示例与静态托管指南
├── scripts/                  # 契约生成、编译与打包脚本
└── e2e-tests/                # 合规扫描、协议测试与 Playwright E2E 测试套件
```

## 社区

- **QQ 群** —— `370780878`
- **飞书群** —— [点击加入](https://applink.feishu.cn/client/chat/chatter/add_by_link?link_token=7a3k9813-07f8-4e13-b00c-d9d1c07d539b)
- **Discord** —— [discord.gg/EcKYQfbG72](https://discord.gg/EcKYQfbG72)
- **X (Twitter)** —— [@tinadecoffice](https://x.com/tinadecoffice)

## 贡献

欢迎提交 Issue 与 Pull Request！提交前请确保：

- 共享契约校验与测试通过（`bun run check:contracts`、`bun run test:contracts`）。
- 相关前端类型检查与 Go 服务端测试通过（`bun run typecheck:web`、`bun run typecheck:admin`、`cd services/server && go test ./...`）。
- 保留下文所述的许可证、统一身份架构与署名声明。

## 团队

Tinadec 团队 —— 日常建设 Tinadec 产品族的人。

<table>
  <tr>
    <td align="center" width="140">
      <a href="https://github.com/wwiinnddyy"><img src="https://github.com/wwiinnddyy.png?size=160" width="96" height="96" alt="lincube" /></a><br />
      <sub><b>lincube</b></sub><br />
      <sub><a href="https://github.com/wwiinnddyy">@wwiinnddyy</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/chenjintang-shrimp"><img src="https://github.com/chenjintang-shrimp.png?size=160" width="96" height="96" alt="陈晋瑭" /></a><br />
      <sub><b>陈晋瑭</b></sub><br />
      <sub><a href="https://github.com/chenjintang-shrimp">@chenjintang-shrimp</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/XMZO"><img src="https://github.com/XMZO.png?size=160" width="96" height="96" alt="XMZO" /></a><br />
      <sub><b>XMZO</b></sub><br />
      <sub><a href="https://github.com/XMZO">@XMZO</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/Programmer-MrWang"><img src="https://github.com/Programmer-MrWang.png?size=160" width="96" height="96" alt="Wang Haoyu" /></a><br />
      <sub><b>Wang Haoyu</b></sub><br />
      <sub><a href="https://github.com/Programmer-MrWang">@Programmer-MrWang</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/WSXYT"><img src="https://github.com/WSXYT.png?size=160" width="96" height="96" alt="ws xyt" /></a><br />
      <sub><b>ws xyt</b></sub><br />
      <sub><a href="https://github.com/WSXYT">@WSXYT</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/Qziky"><img src="https://github.com/Qziky.png?size=160" width="96" height="96" alt="Qziky" /></a><br />
      <sub><b>Qziky</b></sub><br />
      <sub><a href="https://github.com/Qziky">@Qziky</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/Ink-dark"><img src="https://github.com/Ink-dark.png?size=160" width="96" height="96" alt="Ink-dark" /></a><br />
      <sub><b>Ink-dark</b></sub><br />
      <sub><a href="https://github.com/Ink-dark">@Ink-dark</a></sub>
    </td>
  </tr>
  <tr>
    <td align="center" width="140">
      <a href="https://github.com/adminlby"><img src="https://github.com/adminlby.png?size=160" width="96" height="96" alt="admin" /></a><br />
      <sub><b>admin</b></sub><br />
      <sub><a href="https://github.com/adminlby">@adminlby</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/doudou0720"><img src="https://github.com/doudou0720.png?size=160" width="96" height="96" alt="doudou0720" /></a><br />
      <sub><b>doudou0720</b></sub><br />
      <sub><a href="https://github.com/doudou0720">@doudou0720</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/fhzit"><img src="https://github.com/fhzit.png?size=160" width="96" height="96" alt="HelloFHZ" /></a><br />
      <sub><b>HelloFHZ</b></sub><br />
      <sub><a href="https://github.com/fhzit">@fhzit</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/HelloCHLdev"><img src="https://github.com/HelloCHLdev.png?size=160" width="96" height="96" alt="HelloCHLdev" /></a><br />
      <sub><b>HelloCHLdev</b></sub><br />
      <sub><a href="https://github.com/HelloCHLdev">@HelloCHLdev</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/MKStoler1024"><img src="https://github.com/MKStoler1024.png?size=160" width="96" height="96" alt="MKStoler1024" /></a><br />
      <sub><b>MKStoler1024</b></sub><br />
      <sub><a href="https://github.com/MKStoler1024">@MKStoler1024</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/Morieity"><img src="https://github.com/Morieity.png?size=160" width="96" height="96" alt="Morieity" /></a><br />
      <sub><b>Morieity</b></sub><br />
      <sub><a href="https://github.com/Morieity">@Morieity</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/yuanbenxin"><img src="https://github.com/yuanbenxin.png?size=160" width="96" height="96" alt="本新同学" /></a><br />
      <sub><b>本新同学</b></sub><br />
      <sub><a href="https://github.com/yuanbenxin">@yuanbenxin</a></sub>
    </td>
  </tr>
</table>

完整提交记录见 [GitHub 贡献者图谱](https://github.com/Tinadec/TinadecDenv/graphs/contributors)。

## Star 历史

<a href="https://star-history.com/#Tinadec/TinadecDenv&Date">
  <img src="https://api.star-history.com/svg?repos=Tinadec/TinadecDenv&type=Date" alt="Star History Chart" />
</a>

## 许可证

TinadecDenv 著作权归 **Lincube**（© 2026）所有，采用 **Apache License, Version 2.0** 结合 **《TinadecDenv 开源附加条款》**（`SPDX-License-Identifier: LicenseRef-TinadecDenv-OpenSource-1.0`）发布。

核心要点如下（完整法律效力以 [LICENSE](./LICENSE) 中的简体中文正本为准）：

- **源码开放、自由二次开发、无人数限额免费自部署**：允许个人或单一组织内部免费自部署及自由二次开发，**不设成员人数或 Worker 工作设备数量上限**。
- **保留统一身份与官方鉴权架构**：自部署版本及衍生修改版本必须保留与 Tinadec 官方统一身份与鉴权服务端的连接及验签架构（内置 7 天离线宽限期；聊天正文、本地源码与工作区文件完全保存在您自己的服务器上）。
- **禁止去品牌 / 白标化**：须保留 `Tinadec`、`TinadecDenv`、`Lincube` 等品牌与版权标识（可在组织内部并列展示您自己的团队名称与 Logo）。
- **禁止未经授权的商业多租户与托管竞品服务**：免费自部署仅限个人或单一组织内部自用；如需企业纯离线/私有 IdP 部署、OEM 白标定制、商业多租户或对外托管服务，须另行联系 Lincube 获取书面商业授权。

## 致谢

- **[DS Bot](https://github.com/Fei-Craft/DS-Bot)**（`Copyright 2026 Fei2411 and the DS Bot contributors`，Apache-2.0）：TinadecDenv 内置的 AI 伙伴与机器人矢量 SVG 角色形象及配色方案（`packages/chat-kit/src/avatarCatalog.ts`、`DenvAvatar.vue`）改编自 DS Bot。完整第三方版权与许可声明请参阅 [NOTICE](./NOTICE)。
