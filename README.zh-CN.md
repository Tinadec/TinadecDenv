# TinadecDenv

简体中文 | [English](./README.md)

**TinadecDenv** 是面向「人类 + AI 智能体」团队协作的自部署协作平台 —— 融合即时通讯、可折叠子话题与智能体任务派发、项目管理（对接 GitHub / CNB / Gitee / GitLab）、多人实时空间画布，以及面向 **TinadecOffice** 与 **TinadecTerminal** 的跨设备统一节点总线。

## 核心能力

- **单文件自部署服务端（`denv-selfhost`）**：Go 编写，内置 Web PWA 客户端（`client-web`）与自托管管理台（`selfhost-admin`），开箱支持 SQLite 并可选 PostgreSQL。
- **人机协作与即时通讯**：频道、群聊、群聊下折叠式子话题、@提及、在线状态、WebRTC 音视频与屏幕共享、消息通知。
- **项目管理与代码平台协同**：任务看板、工作项派发至本机或跨设备 AI 智能体，以及面向 GitHub、CNB、Gitee、GitLab 的插件化代码平台接入能力。
- **多人实时空间画布**：基于 CRDT 同步的无限画布，支持协作图表、任务卡片与可视化规划。
- **统一节点总线与跨设备互联**：连接桌面工作区（`TinadecOffice`）、终端/无界面受控节点（`TinadecTerminal`）及本地守护进程（`denv-clientd`），内置 Tailscale（`tsnet`）、Cloudflare Tunnel 与点对点直连支持。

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

## 仓库结构

```text
apps/
  client-web/           # Vue 3 + Vite Web PWA 客户端
  client-mygo/          # 纯 Go MyGo 原生桌面与移动客户端
  selfhost-admin/       # 自部署实例管理控制台
packages/
  contracts/            # 共享 Protocol Buffers、REST 路由与 TypeScript 契约
  chat-kit/             # 即时通讯与子话题 UI 组件包
  spatial-canvas/       # 多人空间画布引擎
  tinadec-ui/           # Tinadec 共享基础组件库
  denv-theme/           # 设计 Token 与主题样式
  ui-core/              # 客户端核心状态与传输封装
services/
  server/               # Go 自部署服务端（cmd/denv-selfhost）
  client-core/          # .NET NativeAOT 本地守护进程（denv-clientd）与 WasmWorker
scripts/                # 契约生成、编译与打包脚本
e2e-tests/              # 合规扫描、协议测试与 Playwright E2E 测试套件
```

## 快速开始

### 环境要求

- [Bun](https://bun.sh/) `>= 1.2`
- [Go](https://go.dev/) `>= 1.27.4`
- Node.js 22.12+ 和 Python 3，用于构建 WebAssembly。`build:web:standalone` 会在用户目录安装 .NET 11 和 `wasm-tools`。

### 安装与构建

```bash
# 1. 安装前端与工作区依赖
bun install

# 2. 校验前后端共享契约
bun scripts/gen-contracts.mjs --check

# 3. 构建实时通信 Worker、Web PWA 与自托管管理台
bun run build:web:standalone
bun run build:admin

# 4. 构建自部署服务端二进制
bun scripts/build-server.mjs --target selfhost

# 5. 运行服务端单元测试
cd services/server && go test ./...
```

## 开源协议说明

TinadecDenv 著作权归 **Lincube**（© 2026）所有，采用 **Apache License, Version 2.0** 结合 **《TinadecDenv 开源附加条款》**（`SPDX-License-Identifier: LicenseRef-TinadecDenv-OpenSource-1.0`）发布。

核心要点如下（完整法律效力以 [LICENSE](./LICENSE) 中的简体中文正本为准）：

- **源码开放、自由二次开发、无人数限额免费自部署**：允许个人或单一组织内部免费自部署及自由二次开发，**不设成员人数或 Worker 工作设备数量上限**。
- **保留统一身份与官方鉴权架构**：自部署版本及衍生修改版本必须保留与 Tinadec 官方统一身份与鉴权服务端的连接及验签架构（内置 7 天离线宽限期；聊天正文、本地源码与工作区文件完全保存在您自己的服务器上）。
- **禁止去品牌 / 白标化**：须保留 `Tinadec`、`TinadecDenv`、`Lincube` 等品牌与版权标识（可在组织内部并列展示您自己的团队名称与 Logo）。
- **禁止未经授权的商业多租户与托管竞品服务**：免费自部署仅限个人或单一组织内部自用；如需企业纯离线/私有 IdP 部署、OEM 白标定制、商业多租户或对外托管服务，须另行联系 Lincube 获取书面商业授权。

## 致谢

- **[DS Bot](https://github.com/Fei-Craft/DS-Bot)**（`Copyright 2026 Fei2411 and the DS Bot contributors`，Apache-2.0）：TinadecDenv 内置的 AI 伙伴与机器人矢量 SVG 角色形象及配色方案（`packages/chat-kit/src/avatarCatalog.ts`、`DenvAvatar.vue`）改编自 DS Bot。完整第三方版权与许可声明请参阅 [NOTICE](./NOTICE)。
