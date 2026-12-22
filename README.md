# TinadecDenv

[简体中文](./README.zh-CN.md) | English

**TinadecDenv** is a self-hostable collaboration platform built for human + AI agent teams — combining real-time messaging, thread-based agent dispatch, project management (GitHub / CNB / Gitee / GitLab), multiplayer spatial canvas, and a unified cross-device node bus for **TinadecOffice** and **TinadecTerminal**.

## Key Capabilities

- **Self-Hosted Collaboration Server (`denv-selfhost`)**: Single-binary Go server with embedded Web PWA (`client-web`) and Admin Console (`selfhost-admin`), supporting SQLite out of the box and optional PostgreSQL.
- **Human + AI Collaboration & IM**: Channels, group chats, foldable sub-threads, mentions, presence, WebRTC audio/video & screen sharing, and push notifications.
- **Project Management & SCM Integration**: Work items, Kanban boards, task dispatch to local or remote AI agents, and pluggable SCM adapters for GitHub, CNB, Gitee, and GitLab.
- **Multiplayer Spatial Canvas**: Infinite canvas powered by CRDT sync for diagrams, cards, and collaborative visual planning.
- **Unified Node Bus & Cross-Device Connectivity**: Connects desktop workspaces (`TinadecOffice`), headless/CLI worker nodes (`TinadecTerminal`), and local daemon (`denv-clientd`), with built-in Tailscale (`tsnet`), Cloudflare Tunnel, and P2P direct connectivity.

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

## Repository Structure

```text
apps/
  client-web/           # Vue 3 + Vite Web PWA client
  client-mygo/          # Pure-Go MyGo native desktop & mobile client
  selfhost-admin/       # Self-hosted instance administration console
packages/
  contracts/            # Shared Protocol Buffers, REST routes, and TypeScript schemas
  chat-kit/             # Messaging and thread UI components
  spatial-canvas/       # Multiplayer spatial canvas engine
  tinadec-ui/           # Shared Tinadec design system primitives
  denv-theme/           # CSS tokens and theme stylesheets
  ui-core/              # Core client state & transport helpers
services/
  server/               # Go self-hosted server (cmd/denv-selfhost)
  client-core/          # .NET NativeAOT daemon (denv-clientd) & WasmWorker
scripts/                # Contract codegen, build, and packaging scripts
e2e-tests/              # Compliance, protocol, and Playwright E2E suites
```

## Quick Start

### Prerequisites

- [Bun](https://bun.sh/) `>= 1.2`
- [Go](https://go.dev/) `>= 1.27.4`
- Node.js 22.12+ and Python 3 for the WebAssembly build. `build:web:standalone` provisions .NET 11 with `wasm-tools` in a user-local directory.

### Install & Build

```bash
# 1. Install JS/TS workspace dependencies
bun install

# 2. Verify protocol contracts
bun scripts/gen-contracts.mjs --check

# 3. Build the realtime worker, Web PWA and Self-Host Admin UI
bun run build:web:standalone
bun run build:admin

# 4. Build self-hosted server binary
bun scripts/build-server.mjs --target selfhost

# 5. Run Go server tests
cd services/server && go test ./...
```

## Licensing

TinadecDenv is Copyright © 2026 **Lincube** and is licensed under **Apache License, Version 2.0** with the **TinadecDenv Open Source Additional Terms** (`SPDX-License-Identifier: LicenseRef-TinadecDenv-OpenSource-1.0`).

In plain terms:

- **Open Source & Free Self-Hosting (No Seat Cap)**: You are free to inspect, modify, compile, and self-host TinadecDenv for personal use or internal collaboration within a single organization — with **no member or worker device seat limit**.
- **Unified Identity & Official Auth Preserved**: Self-hosted instances (including modified builds) must keep intact the connection and verification architecture with the official Tinadec unified identity & authentication control plane (with a built-in 7-day offline sync grace period; your chat messages, local code, and workspace files remain solely on your own server).
- **No De-Branding / White-Labeling**: `Tinadec`, `TinadecDenv`, `Lincube`, and attribution notices must remain intact (you may display your own team/org name and logo alongside them).
- **No Unauthorized Commercial Multi-Tenancy or Competing Hosted Services**: Free self-hosting is for personal or single-organization internal use only; operating a multi-tenant commercial service, SaaS/managed hosting competitor, or fragmented public account/relay network requires a separate written Commercial / Enterprise License.

See [LICENSE](./LICENSE) for the full bilingual legal text (Simplified Chinese prevails in case of discrepancy).

## Acknowledgments

- **[DS Bot](https://github.com/Fei-Craft/DS-Bot)** (`Copyright 2026 Fei2411 and the DS Bot contributors`, Apache-2.0): Our built-in vector SVG character silhouettes and curated ink palette for AI agents and bots (`packages/chat-kit/src/avatarCatalog.ts`, `DenvAvatar.vue`) are adapted from DS Bot. See [NOTICE](./NOTICE) for full third-party attribution.
