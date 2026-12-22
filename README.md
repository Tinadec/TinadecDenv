<h1 align="center">TinadecDenv</h1>

<p align="center">
  <b>A self-hostable collaboration platform built for human + AI agent teams.</b><br/>
  面向「人类 + AI 智能体」团队协作的自部署协作平台 —— 实时通讯、任务协同、空间画布与跨设备节点总线。
</p>

<p align="center">
  <a href="README.md"><img alt="English" src="https://img.shields.io/badge/English-current-2ea44f"></a>
  <a href="README.zh-CN.md"><img alt="中文" src="https://img.shields.io/badge/简体中文-README.zh--CN.md-d9d9d9"></a>
</p>

<p align="center">
  <a href="https://github.com/Tinadec/TinadecDenv/releases"><img alt="Release" src="https://img.shields.io/github/v/release/Tinadec/TinadecDenv?include_prereleases&logo=github&color=4c1"></a>
  <a href="#license"><img alt="License" src="https://img.shields.io/badge/License-Apache--2.0%20%2B%20Additional%20Terms-blue"></a>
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
  <a href="https://discord.gg/EcKYQfbG72"><img alt="Discord" src="https://img.shields.io/badge/Discord-Join%20the%20community-5865F2?logo=discord&logoColor=white"></a>
  <a href="#community"><img alt="QQ Group" src="https://img.shields.io/badge/QQ%20Group-370780878-EB1923?logo=tencentqq&logoColor=white"></a>
  <a href="https://applink.feishu.cn/client/chat/chatter/add_by_link?link_token=7a3k9813-07f8-4e13-b00c-d9d1c07d539b"><img alt="Feishu" src="https://img.shields.io/badge/Feishu-Join%20the%20group-3370FF?logo=feishu&logoColor=white"></a>
  <a href="https://x.com/tinadecoffice"><img alt="X (Twitter)" src="https://img.shields.io/badge/X-%40tinadecoffice-000000?logo=x&logoColor=white"></a>
</p>

---

## What is TinadecDenv?

**TinadecDenv** is the **self-hostable team collaboration hub and cross-device node bus** in the Tinadec product family. It brings humans and AI agents together inside one workspace — combining real-time messaging, foldable threads, project management (GitHub / CNB / Gitee / GitLab), a CRDT multiplayer spatial canvas, and live bridging to **TinadecOffice** and **TinadecTerminal**.

Your chat history, workspace data, and local code stay solely on your own server and devices — TinadecDenv runs **zero cloud LLM services** of its own; every AI partner is driven directly by the **TinadecOffice** or **TinadecTerminal** nodes you pair.

**What it can do**

- **Single-binary self-hosted server (`denv-selfhost`)** — Go server with embedded Web PWA (`client-web`) and Admin Console (`selfhost-admin`), supporting SQLite out of the box and optional PostgreSQL.
- **Human + AI collaboration & real-time IM** — channels, group chats, foldable sub-threads, `@mentions`, presence, binary WebSocket fast-path, WebRTC audio/video & screen sharing, and push notifications.
- **Project management & SCM integration** — work items, Kanban / Table / Gantt views, task dispatch to local or remote AI agents, and pluggable adapters for GitHub, CNB, Gitee, and GitLab.
- **Multiplayer spatial canvas** — infinite canvas powered by CRDT sync for diagrams, cards, and collaborative visual planning.
- **Unified node bus & cross-device connectivity** — bridges desktop workspaces (`TinadecOffice`), headless/CLI worker nodes (`TinadecTerminal`), and local daemon (`denv-clientd`), with built-in Tailscale (`tsnet`), Cloudflare Tunnel, and P2P direct connectivity.
- **Zero-seat-cap self-hosting & governance** — visual registration policies, RBAC role tags, audit logs, one-click pairing codes, live SSE heartbeats, and per-node / per-companion routing toggles in `selfhost-admin`.

## Screenshots

<sub>Captured from the live `client-web` and `selfhost-admin` UIs with sample template data (1920×1080 WebP).</sub>

### Human + AI collaboration channel

Real-time messaging where humans (`Maya Chen`, `Lincube`) and AI companions (`Tina`, `Nova` with DS Bot avatars) collaborate in one thread, dispatch tasks across `TinadecOffice` and `TinadecTerminal`, and inspect members, permissions, and work items side by side.

<p align="center">
  <img src="docs/images/screenshots/en-chat.webp" alt="TinadecDenv human and AI collaboration channel with Maya Chen, Tina, Lincube, Nova, and group inspector" width="100%" />
</p>

<table>
  <tr>
    <td width="50%" valign="top">
      <p align="center"><b>Activity Home &amp; online nodes</b></p>
      <img src="docs/images/screenshots/en-home.webp" alt="TinadecDenv Activity Home showing mentions, approvals, task updates, and online TinadecOffice nodes" width="100%" />
      <p align="center"><sub>Cross-workspace activity feed (mentions, approvals, tasks) alongside live <code>TinadecOffice</code> node status.</sub></p>
    </td>
    <td width="50%" valign="top">
      <p align="center"><b>Automation &amp; cross-device nodes</b></p>
      <img src="docs/images/screenshots/en-nodes.webp" alt="TinadecDenv Automation and Nodes view with win11-workstation, linux-build-node, and mac-m4-studio" width="100%" />
      <p align="center"><sub>Runtime nodes, Autopilot rules, external Agent CLI discovery, and Network Setup Wizard.</sub></p>
    </td>
  </tr>
</table>

### Self-hosted Admin Console (`selfhost-admin`)

<table>
  <tr>
    <td width="50%" valign="top">
      <p align="center"><b>Office nodes &amp; AI partners</b></p>
      <img src="docs/images/screenshots/admin-nodes.webp" alt="TinadecDenv selfhost-admin Office Nodes panel showing 3/3 online nodes, 4/4 synced companions, and live SSE heartbeat" width="100%" />
      <p align="center"><sub>One-click pairing codes, live SSE heartbeat (<code>3/3</code> online), and per-node / per-companion routing toggles (UI in Chinese).</sub></p>
    </td>
    <td width="50%" valign="top">
      <p align="center"><b>Members &amp; admissions</b></p>
      <img src="docs/images/screenshots/admin-members.webp" alt="TinadecDenv selfhost-admin Members and Admissions panel with registration policy cards and active member directory" width="100%" />
      <p align="center"><sub>Registration policy switches, RBAC role tags, active device session counts, and one-click session revocation (UI in Chinese).</sub></p>
    </td>
  </tr>
</table>

## Architecture

TinadecDenv separates client surfaces, the self-hosted collaboration server, and the execution nodes connected over the unified node bus:

```mermaid
flowchart LR
  subgraph Clients["Client Surfaces"]
    Web["client-web (Vue 3 + WASM Worker)"]
    MyGo["client-mygo (Go Native Desktop/Mobile)"]
    Admin["selfhost-admin (Admin Console)"]
  end

  subgraph Server["denv-selfhost (Go Single Binary)"]
    API["REST /api/v1 · Binary WS · SSE"]
    DB["SQLite (default) / PostgreSQL"]
    Relay["WebRTC / tsnet / Cloudflare Tunnel"]
    API --> DB
  end

  subgraph Nodes["Paired Execution Nodes (Zero Cloud LLM)"]
    Office["TinadecOffice (Desktop Workspaces)"]
    Term["TinadecTerminal (CLI / Headless Nodes)"]
    Daemon["denv-clientd (.NET NativeAOT)"]
  end

  Clients <-->|"HTTPS / WSS"| API
  Clients <-->|"P2P / Relay"| Relay
  API <-->|"Persistent WS Bridge"| Nodes
```

## Deploy & quick start

### Option 1: Self-host with Docker Compose

```bash
cp deploy/.env.selfhost.example deploy/.env.selfhost
docker compose -f deploy/docker-compose.selfhost.yml --env-file deploy/.env.selfhost up -d
```

To expose the instance via Cloudflare Tunnel, set `CLOUDFLARE_TUNNEL_TOKEN` in `deploy/.env.selfhost` and enable the `cloudflare` profile:

```bash
docker compose -f deploy/docker-compose.selfhost.yml --env-file deploy/.env.selfhost --profile cloudflare up -d
```

### Option 2: One-click static frontend (`client-web`)

`apps/client-web` is a static SPA with zero upfront secrets and a built-in first-run connection wizard. See [deploy/client-web/README.md](deploy/client-web/README.md) for CORS setup and environment variables.

| Platform | Config File | Build Command | Output Directory |
|------|------|------|------|
| **Vercel** | [`vercel.json`](vercel.json) | `bun run build:web:standalone` | `services/server/internal/webui/dist` |
| **Netlify** | [`netlify.toml`](netlify.toml) | `bun install --frozen-lockfile && bun run build:web:standalone` | `services/server/internal/webui/dist` |
| **Tencent EdgeOne Pages** | [`edgeone.json`](edgeone.json) | `bun run build:web:standalone` | `services/server/internal/webui/dist` |

### Option 3: Build from source

**Prerequisites**

| Requirement | Version | Why |
|------|------|------|
| [Bun](https://bun.sh/) | `>= 1.2` | Workspace package manager and script runner |
| [Go](https://go.dev/) | `>= 1.27.4` | `denv-selfhost` server and `client-mygo` native client |
| Node.js | `22.12+` | WebAssembly worker bundling |
| Python 3 | any | Required by the .NET WebAssembly build toolchain (`build:web:standalone` provisions .NET 11 + `wasm-tools` in a user-local directory) |

**Install & build**

```bash
bun install                                 # install JS/TS workspaces
bun run check:contracts                     # verify shared protobuf/REST/TS contracts
bun run build:web:standalone                # build WasmWorker + Web PWA
bun run build:admin                         # build selfhost-admin console
bun scripts/build-server.mjs --target selfhost  # compile denv-selfhost binary
```

| Service | Default Local Address |
|------|------|
| `client-web` (Vite dev) | http://127.0.0.1:5174 |
| `selfhost-admin` (Vite dev) | http://127.0.0.1:5175/admin/ |
| `denv-selfhost` (Go server) | http://127.0.0.1:8090 |

<details>
<summary><b>Development commands</b></summary>

```bash
bun run dev:web          # client-web dev server (5174)
bun run dev:admin        # selfhost-admin dev server (5175)
bun run gen:contracts    # regenerate shared contracts
bun run test:contracts   # contract & script tests
bun run typecheck:web    # vue-tsc check for client-web
bun run typecheck:admin  # vue-tsc check for selfhost-admin
bun run test:web         # vitest suite for client-web
bun run build:daemon     # build denv-clientd (.NET NativeAOT)
bun run build:all        # build all artifacts
cd services/server && go test ./...   # Go server tests
```

</details>

## Repository layout

```text
TinadecDenv/
├── apps/
│   ├── client-web/           # Vue 3 + Vite Web PWA client
│   ├── client-mygo/          # Pure-Go MyGo native desktop & mobile client
│   └── selfhost-admin/       # Self-hosted instance administration console
├── packages/
│   ├── contracts/            # Shared Protocol Buffers, REST routes, and TypeScript schemas
│   ├── chat-kit/             # Messaging, thread, and DS Bot avatar UI components
│   ├── spatial-canvas/       # Multiplayer CRDT spatial canvas engine
│   ├── tinadec-ui/           # Shared Tinadec design system primitives
│   ├── denv-theme/           # CSS tokens and theme stylesheets
│   └── ui-core/              # Core client state & transport helpers
├── services/
│   ├── server/               # Go self-hosted server (cmd/denv-selfhost)
│   └── client-core/          # .NET NativeAOT daemon (denv-clientd) & WasmWorker
├── deploy/                   # Docker Compose, .env example, and static host guide
├── scripts/                  # Contract codegen, build, and packaging scripts
└── e2e-tests/                # Compliance, protocol, and Playwright E2E suites
```

## Community

- **Discord** — [discord.gg/EcKYQfbG72](https://discord.gg/EcKYQfbG72)
- **QQ Group** — `370780878`
- **Feishu Group** — [join via link](https://applink.feishu.cn/client/chat/chatter/add_by_link?link_token=7a3k9813-07f8-4e13-b00c-d9d1c07d539b)
- **X (Twitter)** — [@tinadecoffice](https://x.com/tinadecoffice)

## Contributing

Issues and pull requests are welcome! Before opening a PR, please make sure:

- Contract checks pass (`bun run check:contracts` and `bun run test:contracts`).
- Relevant frontend typechecks and Go tests pass (`bun run typecheck:web`, `bun run typecheck:admin`, `cd services/server && go test ./...`).
- Modifications preserve the licensing, unified identity architecture, and attribution notices described below.

## Team

The Tinadec team — the people building the Tinadec product family day to day.

<table>
  <tr>
    <td align="center" width="140">
      <a href="https://github.com/wwiinnddyy"><img src="https://github.com/wwiinnddyy.png?size=160" width="96" height="96" alt="lincube" /></a><br />
      <sub><b>lincube</b></sub><br />
      <sub><a href="https://github.com/wwiinnddyy">@wwiinnddyy</a></sub>
    </td>
    <td align="center" width="140">
      <a href="https://github.com/chenjintang-shrimp"><img src="https://github.com/chenjintang-shrimp.png?size=160" width="96" height="96" alt="Chen Jintang" /></a><br />
      <sub><b>Chen Jintang</b></sub><br />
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
      <a href="https://github.com/yuanbenxin"><img src="https://github.com/yuanbenxin.png?size=160" width="96" height="96" alt="Yuan Benxin" /></a><br />
      <sub><b>Yuan Benxin</b></sub><br />
      <sub><a href="https://github.com/yuanbenxin">@yuanbenxin</a></sub>
    </td>
  </tr>
</table>

The full commit-based record is on the [GitHub contributors graph](https://github.com/Tinadec/TinadecDenv/graphs/contributors).

## Star history

<a href="https://star-history.com/#Tinadec/TinadecDenv&Date">
  <img src="https://api.star-history.com/svg?repos=Tinadec/TinadecDenv&type=Date" alt="Star History Chart" />
</a>

## License

TinadecDenv is Copyright © 2026 **Lincube** and is licensed under **Apache License, Version 2.0** with the **TinadecDenv Open Source Additional Terms** (`SPDX-License-Identifier: LicenseRef-TinadecDenv-OpenSource-1.0`).

In plain terms:

- **Open Source & Free Self-Hosting (No Seat Cap)**: You are free to inspect, modify, compile, and self-host TinadecDenv for personal use or internal collaboration within a single organization — with **no member or worker device seat limit**.
- **Unified Identity & Official Auth Preserved**: Self-hosted instances (including modified builds) must keep intact the connection and verification architecture with the official Tinadec unified identity & authentication control plane (with a built-in 7-day offline sync grace period; your chat messages, local code, and workspace files remain solely on your own server).
- **No De-Branding / White-Labeling**: `Tinadec`, `TinadecDenv`, `Lincube`, and attribution notices must remain intact (you may display your own team/org name and logo alongside them).
- **No Unauthorized Commercial Multi-Tenancy or Competing Hosted Services**: Free self-hosting is for personal or single-organization internal use only; operating a multi-tenant commercial service, SaaS/managed hosting competitor, or fragmented public account/relay network requires a separate written Commercial / Enterprise License.

See [LICENSE](./LICENSE) for the full bilingual legal text (Simplified Chinese prevails in case of discrepancy).

## Acknowledgments

- **[DS Bot](https://github.com/Fei-Craft/DS-Bot)** (`Copyright 2026 Fei2411 and the DS Bot contributors`, Apache-2.0): Our built-in vector SVG character silhouettes and curated ink palette for AI agents and bots (`packages/chat-kit/src/avatarCatalog.ts`, `DenvAvatar.vue`) are adapted from DS Bot. See [NOTICE](./NOTICE) for full third-party attribution.
