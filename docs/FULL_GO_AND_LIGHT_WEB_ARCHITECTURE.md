# TinadecDenv 全 Go 化与轻量化全功能 Web 端重构架构设计

> 状态：已定稿（作为自主全面重构的权威执行规范，不做双轨兼容包袱）
> 适用仓库：`TinadecDenv`（公开仓）与 `TinadecDenv-Official`（官方云私有仓）
> 关联边界：`TinadecOffice` 保持独立，按需继续使用 `.NET`（TinadecCore / TinadecTools）；`TinadecDenv` 仓库内实现 **0 行 C#、0 个 `.csproj`、0 个 `.NET SDK` 依赖**。

---

## 1. 背景与重构动机

通过对仓库现状的全量代码审计，确认了以下四个核心事实：

1. **`.NET` 在 `TinadecDenv` 中已是纯历史遗留**：
   - 原生桌面端（Windows / macOS / Linux）与原生移动端（Android / iOS）已全面转向全 Go 方案：`apps/client-mygo`（MyGo GPU 渲染原生 UI）+ `packages/denv-go`（共享 Go SDK / 本地缓存 / 附件发件箱 / 16 字节线缆协议 + Zstd）。
   - 历史桌面套壳目录 `apps/client-desktop` 已无源码，仅剩空壳目录；`.NET NativeAOT` 守护进程 `TinadecDenv.Daemon`（`denv-clientd`）已无实际宿主消费。
   - `TinadecOffice` 仓库下全部 38 个 `.csproj` 对 `TinadecDenv` 的引用数为 **0**，二者完全解耦。
2. **`.NET WASM` 是当前 Web 端沉重与部署脆弱的最大根源**：
   - `apps/client-web/public/_framework/` 包含 68 个文件，未压缩 **24.03 MB**（Brotli 传输 **3.96 MB**），且因 Go `embed.FS` 同时打包裸文件 + `.br` + `.gz`，导致 `denv-official` / `denv-selfhost` 单文件二进制凭空膨胀 **+35.7 MB**（`41.8 MB` → `77.5 MB`）。
   - 自建 `lax` runner 与开源社区构建必须额外安装 `.NET 11` SDK + `wasm-tools` 工作负载；漏跑 `build:wasm` 会直接导致线上 `/_framework/*` 返回 404、Web 端实时连接失效。
   - 浏览器中 `WebSocket` 连接和 10 张 `IndexedDB` 表本来就托管在 JS 侧，C# WASM 每次读写缓存和收发帧都要穿越 JS ↔ WASM 桥来回 JSON 序列化，反而引入多余拷贝。
   - 事实上，[denv-wasm-worker.mjs](../services/client-core/TinadecDenv.WasmWorker/wwwroot/denv-wasm-worker.mjs) 里早已为了躲避 24 MB 冷启动而手写了一套纯 JS fast-path 引擎；`.NET WASM` 实际仅被懒唤醒用于 Zstd 帧编解码、Outbox/Seq 补洞与 P2P 分片校验。
3. **前端主包体积同样需要同步瘦身**：
   - 当前 `client-web` 入口主包 `index-*.js` 约 **1.95 MB**（gzip **591 KB**），`@denv/chat-kit` 直接引入了 `highlight.js`、`katex`、`mermaid`（含 `cytoscape` + `elkjs`），拖慢首屏加载与解析。
4. **当前无外部历史用户包袱**：
   - 无需做复杂双轨兼容或灰度回退开关，可以设计一次到位、代码与 CI 同步清空包袱。

---

## 2. 关键技术选型论证：为什么是「全 Go 原生/服务端 + 纯 TS Web 端」？

在“优先全 Go”的大方向下，对 Web 端通信引擎（运行在 Browser Worker 内）做一次客观量化对比：

| 方案 | 浏览器传输体积 (br) | Go 单文件增量 | 冷启动耗时 | 与浏览器原生 API 亲和度 | 维护与排障成本 |
| --- | --- | --- | --- | --- | --- |
| 现状：`.NET 11 WASM` | ~3.96 MB | +35.7 MB | 慢（需下载编译多套 DLL） | 差（WS/IDB 均需跨桥序列化） | 高（需维护三语言 + `.NET 11` SDK） |
| 候选：标准 Go WASM (`GOOS=js`) | ~2.0–3.2 MB | +10–18 MB | 中（含 Go runtime/GC） | 差（单线程回调桥接 + `syscall/js` 开销） | 中（需额外维护 JS 桥） |
| 候选：TinyGo WASM | ~400–800 KB | +2–4 MB | 较快 | 差（`encoding/json` / `klauspost/zstd` 兼容性受限） | 高（受限子集易踩坑） |
| **推荐：纯 TS Web Worker / SharedWorker + 轻量 Zstd** | **~35–60 KB** | **+0.15 MB** | **<50 ms** | **原生零拷贝**（`WebSocket` / `IndexedDB` / `OPFS` / `WebCrypto` / `WebRTC`） | **极低**（和 Discord / 飞书 Web 端一致） |

**架构定调**：
- **Go 统一一切服务端与原生客户端**：`services/server` + `packages/denv-go` + `apps/client-mygo`（100% 纯 Go，零 `.NET`）。
- **TypeScript 统一浏览器端全部运行时**：`apps/client-web` + `apps/selfhost-admin` + `packages/ui-core`（纯 TS `SharedWorker`/`Worker` + 轻量 Zstd，零重型语言 WASM 运行时）。
- **协议一致性不靠“把后端语言硬塞进浏览器”，而靠“唯一契约真源 + 跨语言黄金测试向量”**：`packages/contracts` 同时生成 Go 与 TS 类型，CI 用同一份二进制帧测试夹具同时跑 `go test` 与 `vitest`，逐字节校验永不漂移。

---

## 3. 目标全栈架构总览

```mermaid
flowchart TB
    subgraph Contracts["唯一契约真源（Zero-protoc TS AST）"]
        C["packages/contracts<br/>REST / Wire / Schemas + wire_vectors.json"]
    end

    C -->|gen:contracts| GoProto["services/server/internal/protocol/gen_types.go<br/>packages/denv-go/protocol/gen_types.go"]
    C -->|gen:contracts| TsProto["packages/ui-core/src/generated/contracts.gen.ts"]

    subgraph Server["全 Go 服务端与统一网络"]
        Srv["services/server<br/>denv-official / denv-selfhost / denv-migrate / denv-relayd"]
    end

    subgraph Native["全 Go 原生客户端（桌面 + 移动）"]
        MyGo["apps/client-mygo (Win/macOS/Linux/Android/iOS)"]
        GoSDK["packages/denv-go (Wire + Zstd + Cache + Outbox)"]
        MyGo --> GoSDK
    end

    subgraph Web["纯 TS 轻量化全功能 Web / PWA 端"]
        VueUI["apps/client-web (Vue 3 + 按需拆包)<br/>IM / 看板 / 画布 / 音视频 / 管理中心"]
        Worker["packages/ui-core/src/worker<br/>SharedWorker (自动降级 Worker)<br/>16B Wire + fzstd + Outbox + SeqSync + P2P"]
        BrowserAPI["浏览器原生能力<br/>WebSocket / IndexedDB / OPFS / WebCrypto / WebRTC / Push"]
        VueUI <--> Worker
        Worker <--> BrowserAPI
    end

    GoProto --> Srv
    GoProto --> GoSDK
    TsProto --> VueUI
    TsProto --> Worker

    GoSDK <-->|/api/v1 & /ws/v1| Srv
    BrowserAPI <-->|/api/v1 & /ws/v1| Srv
```

---

## 4. 一次性清理清单（彻底去 `.NET` 与历史残留）

由于当前没有外部生产用户，本次重构**不保留双轨模式**，直接彻底清理以下历史产物：

### 4.1 目录与源码删除
- 删除 `services/client-core/` 整个目录（含 `TinadecDenv.Contracts`、`TinadecDenv.Protocol`、`TinadecDenv.Daemon`、`TinadecDenv.WasmWorker`、`TinadecDenv.Tests`）。
- 删除空壳目录 `apps/client-desktop/`。
- 删除 `apps/client-web/public/_framework/` 整个目录。
- 删除 `packages/ui-core/src/adapter/desktop-daemon.ts` 与 `desktop-daemon.test.ts`。
- 重命名/重写 `packages/ui-core/src/adapter/pwa-wasm-worker.ts` → `packages/ui-core/src/adapter/web-worker.ts`（`kind: 'web-worker'`）。

### 4.2 脚本与工具链清理
- 删除 `scripts/dotnet.mjs`、`scripts/dotnet.test.mjs`、`scripts/bootstrap-dotnet-wasm.mjs`、`scripts/build-daemon.mjs`。
- 改造 `scripts/gen-contracts.mjs`：
  - 移除所有 C# 代码生成（`Contracts.g.cs`、`toCsPascal` 等）；
  - 改为直接同步输出三处（2 种语言）：
    1. `services/server/internal/protocol/gen_types.go`
    2. `packages/denv-go/protocol/gen_types.go`（确保 Go SDK 始终与 Server 契约同步）
    3. `packages/ui-core/src/generated/contracts.gen.ts`
- 改造根 `package.json` 与 `scripts/build-all.mjs`：移除 `build:wasm`、`build:web:standalone`、`build:daemon`、`bootstrap:dotnet`、`dotnet`；Web 端构建收口为唯一命令 `bun run build:web`。
- 改造 `apps/client-web/vite.config.ts`：移除 `denv-realtime-assets` 中对 `_framework/dotnet.js` 的检查（Vite 自动原生打包 TS Worker）。
- 改造 `services/server/internal/webui/webui.go`：移除 `/_framework/` 特殊缓存与 404 分支（保留通用静态资源 `.br`/`.gz` 内容协商与安全遍历防护）。

### 4.3 CI / Release 与线上环境清理
- `.github/workflows/ci.yml` 与 `release.yml`：
  - 移除所有 `actions/setup-dotnet`、`dotnet workload install wasm-tools`、`TinadecDenv.Tests`、`NativeAOT daemon`、`include_windows_daemon` 等步骤。
  - `lax` 自托管 Docker runner 只需 **Go + Bun + Node + Postgres**，即可全自动完成契约检查、全栈单测、Web 构建、Server 交叉编译与 MyGo 验证。
- 线上 `lax`：新版上线稳定后移除临时目录 `/opt/denv-official/wasm-framework/`。

### 4.4 `client_kind` 语义统一
清理历史遗留的 `pwa_wasm` / `desktop_aot` 枚举，统一收口为清晰语义：
- `web`：浏览器 / PWA 全功能客户端
- `mygo_desktop`：MyGo 原生桌面端（Windows / macOS / Linux）
- `mygo_mobile`：MyGo 原生移动端（Android / iOS）
- （`services/server` 建表默认值同步更新为 `'web'`，同时在请求解析里可宽松接受旧值避免老测试夹具报错，并同步刷新所有测试。）

---

## 5. 全功能轻量化 Web 端详细设计（对标 Discord / 飞书）

### 5.1 纯 TS 实时内核（`packages/ui-core/src/worker/`）

使用 Vite 原生支持的 `?worker` / `new Worker(new URL(..., import.meta.url), { type: 'module' })` 打包为独立极小 chunk，内部模块清晰拆分：

1. **`wireCodec.ts`（16 字节大端二进制帧编解码，~150 行）**
   - 完整实现 TinadecDenv Wire v1 规范：
     `[Magic=0x44, Version=0x01, ChannelId(u8), FrameType(u8), Flags(u16 BE), Reserved=0(u16 BE), RequestOrStreamId(u32 BE), PayloadLen(u32 BE)] + Payload`
   - 严格校验 `Magic`、`Version`、`Reserved == 0`、`PayloadLen <= 4 MiB` 与解压后长度上限（防 Zip Bomb）。
   - **轻量 Zstd 策略**：
     - **接收端解压**：引入 `fzstd`（纯 TypeScript，gzip 后仅 **~8 KB**，零 WASM 初始化、同步极速解压服务端下发的 `WIRE_FLAG_ZSTD` 帧）。
     - **发送端压缩**：浏览器单条消息极少超过 2 KB，常规帧直接不置 `WIRE_FLAG_ZSTD` 发送（Go 服务端与 Go SDK 均原生支持未压缩帧）；若未来确有大文本/画布批量同步需求，再按需懒加载 `zstd-wasm`（~80 KB）压缩 >2 KB 负载。
     - **效果**：直接用 **8 KB** 替代原来 **24 MB** `.NET + ZstdSharp`！

2. **`wsSession.ts`（多频道 WebSocket 连接管理器，~250 行）**
   - 支持同时维护多个 workspace/channel 的 `/ws/v1` 连接（官方主页全局 DM + 多个自托管/官方云频道）。
   - 自动 `ctrl.hello` 鉴权握手、25s Ping/Pong 活性检测、指数退避重连（含抖动）、收到 `401/auth_error` 立即停止重试并通知主线程刷新 Token。
   - 监听 `navigator.onLine` / 页面从后台唤醒（`visibilitychange`）立即触发快速重连与补洞。

3. **`idbStore.ts` + `outbox.ts` + `seqSync.ts`（离线队列与增量同步，~400 行）**
   - 直接在 Worker 线程内读写 IndexedDB（`endpoints`、`conversations`、`messages`、`sync_cursors`、`outbox`、`today_inbox`、`p2p_parts`），彻底去掉 C# ↔ JS 序列化桥。
   - **离线可发（Outbox）**：断网/重连期间发消息写入 `outbox`（带幂等 `client_msg_id`），UI 立即乐观渲染“发送中/待重试”；WS 恢复后按序自动重放，收到服务端 `ack` 或历史回拉确认后清理。
   - **Seq 补洞（SeqGapSync）**：维护每个会话的 `last_synced_seq`，断线重连或发现 `seq` 跳跃时自动拉取缺失窗口并合并写入缓存，不漏消息、不误标已读。

4. **`p2pEngine.ts`（P2P 分片与大文件断点续传，~200 行）**
   - 文件分片（固定块大小）、Bitmap 缺失块追踪、文件名安全清洗。
   - 使用浏览器硬件加速原生 `crypto.subtle.digest('SHA-256', chunk)` 校验分片完整性（0 KB 依赖，比 WASM 更快）。
   - 大文件接收优先写入 **OPFS（Origin Private File System）**（不可用时回退 IndexedDB/Blob），避免传输几百 MB 文件导致标签页 OOM。

### 5.2 `SharedWorker` 多标签页共享（自动降级 `Worker`）

像 Discord / 飞书网页端一样，用户在电脑浏览器同时打开 3–5 个 Denv 标签页（例如一个看聊天、一个看项目看板、一个看空间画布）时：
- **桌面 Chrome / Edge / Firefox**：优先连接同一个 `SharedWorker`，全浏览器**只维持 1 条 `/ws/v1` 连接、1 份同步游标与 1 份内存状态**，消息推送、已读回执、频道切换事件通过 `MessagePort` 广播给所有标签页实时同步。
- **iOS Safari / Android WebView / 不支持环境**：自动检测 `typeof SharedWorker === 'function'`，透明降级为普通专属 `Worker`（配合 `BroadcastChannel` 做跨标签页基础事件同步），上层 `IDenvClientAdapter` 与 Vue 组件**零感知**。

### 5.3 前端首屏拆瘦与丝滑渲染（`1.95 MB` → `<250 KB gzip`）

解决当前 `index-*.js` 接近 2 MB 的具体改造：

1. **改造 `@denv/chat-kit` 静态重依赖为动态懒加载**：
   - `highlight.js`：拆出核心注册器 + 按语言动态 `import()`（常见语言按需加载，不再把全量语法塞进首包）。
   - `katex`：仅当消息文本包含 `$` / `$$` 公式时动态 `import('katex')` 与对应 CSS。
   - `mermaid`（连带 `cytoscape` `441 KB` + `elkjs` `1.5 MB`）：仅当消息包含 ` ```mermaid ` 代码块时才异步加载渲染器，首屏完全零加载。
2. **明确主包与舞台异步 chunk 边界**：
   - 首屏仅加载：应用壳（`App.vue`、`SpaceRail`、`ConvList`、`MainStage` 聊天流核心、`AuthGateView`）+ 轻量 `web-worker`。
   - 以下重视图全部保持/强化为 `defineAsyncComponent` 独立 chunk：`CanvasWorkspaceView`、`WorkCenterView`、`ChannelAgentBoard`、`AutomationNodesView`、`ChannelManagePage`、`SettingsPage`、`RtcCallOverlay`、`UnifiedPolicyPanel`。
3. **切群 0ms 瞬开体验**：
   - 点击会话时先从 IndexedDB 立即渲染最近 N 条本地缓存消息，同时静默通过 WS/REST 做增量补洞；消息列表继续使用 `@tanstack/vue-virtual` 虚拟滚动。
4. **移除 `client.ts` 中过时的 `desktop_wasm` / `desktop_daemon` 三态分支**：
   - `apps/client-web` 回归纯粹的 Web/PWA 运行时模型，彻底简化启动链路与测试矩阵。

### 5.4 Web 端 vs MyGo 原生端全功能对齐矩阵

| 功能域 | Web / PWA（纯 TS） | MyGo 原生端（全 Go） | 说明 |
| --- | --- | --- | --- |
| 实时 IM / 子话题 / 引用 / 搜索 / 已读 | **100% 支持** | **100% 支持** | 同一 `/ws/v1` 16B 二进制协议 + Zstd |
| 离线缓存 / 草稿 / Outbox 断点重发 | **100% 支持**（IDB） | **100% 支持**（本地文件/SQLite） | 断网可编辑、恢复自动重放 |
| 项目中心 / 甘特图 / 看板 / 审批收件箱 | **100% 支持** | 持续对齐 | 共享 REST 契约 |
| 多人二维空间画布 | **100% 支持** | 规划中 | `@denv/spatial-canvas` |
| 语音 / 视频通话 / 共享屏幕 | **100% 支持**（原生 WebRTC） | 规划中 | 复用统一 TURN / 信令 |
| P2P 大文件传输（含中继回退） | **100% 支持**（DataChannel + OPFS） | **100% 支持** | 零信任中继统一网络 |
| 频道管理 / 统一权限引擎 / 群治理 | **100% 支持**（独立管理舞台页） | 持续对齐 | 桌面/移动端响应式全支持 |
| 后台推送提醒 & PWA 安装 | **100% 支持**（Web Push + SW） | 原生系统推送 | — |
| 全局快捷键 / 本地目录直读 / Office 节点宿主机 | 由桌面端/Office 承载 | **原生支持** | 浏览器沙箱物理边界 |

---

## 6. 跨语言协议一致性保障（Go ↔ TS）

为了在不把 Go 编进 WASM 的前提下，确保 Go（Server + `packages/denv-go`）与 TypeScript（`packages/ui-core`）的线缆协议永远 100% 一致：

1. **唯一契约生成**：`bun run gen:contracts` 成为 CI 强制门禁（`--check`），从 `packages/contracts` 同步生成：
   - `services/server/internal/protocol/gen_types.go`
   - `packages/denv-go/protocol/gen_types.go`
   - `packages/ui-core/src/generated/contracts.gen.ts`
2. **跨语言黄金测试向量（`packages/contracts/fixtures/wire_vectors.json`）**：
   - 包含：普通 JSON 帧、带 `EXPECT_ACK` 标志帧、Ping/Pong 空负载帧、Zstd 压缩帧（真实 Zstd 字节流）、非法 Magic/Version/Reserved/截断/超长负载拒绝用例。
   - **三方共用同一份向量跑单测**：
     - `services/server/internal/protocol`（`go test`）
     - `packages/denv-go/sdk`（`go test`）
     - `packages/ui-core/src/worker`（`vitest`）

---

## 7. 分阶段实施路线与量化验收标准

### 实施阶段
- **Phase 1 — 契约收口与黄金向量**：改造 `gen-contracts.mjs`（移除 C# 生成，补齐 `packages/denv-go` 同步），统一 `client_kind`（`web` / `mygo_desktop` / `mygo_mobile`），建立 `wire_vectors.json` 并在 Go 侧跑通测试。
- **Phase 2 — 纯 TS Worker / SharedWorker 引擎**：在 `packages/ui-core/src/worker/` 实现 `wireCodec`（含 `fzstd`）、`wsSession`、`idbStore`、`outbox`、`seqSync`、`p2pEngine`、`SharedWorker` 宿主与降级封装；跑通全部单测与黄金向量一致性测试。
- **Phase 3 — 全面切换与彻底去 `.NET`**：将 `apps/client-web` 切换到新 `web-worker` 适配器，简化 `client.ts` 运行时分支，删除 `services/client-core/`、`apps/client-desktop/`、`_framework/`、`desktop-daemon` 与全部 `.NET` 脚本/CI；同步清理 `TinadecDenv` 与 `TinadecDenv-Official`。
- **Phase 4 — 首屏拆包与交互提速**：改造 `@denv/chat-kit` 动态加载 `highlight.js` / `katex` / `mermaid`，核验构建产物 chunk 分布，验证切群本地缓存渲染与离线重放。
- **Phase 5 — 双仓验证与线上部署**：全量 `go test`（Server + `denv-go` + `client-mygo`）+ `vitest` + `build:web` + 公开仓防泄露扫描；推送双仓，在 `lax` 纯 Go + Bun 隔离容器内零 `.NET` 编译部署 `denv-official`，完成线上真连验证（含 WS 实时建连、Zstd 帧、频道管理页、健康探针）。

### 量化验收指标

| 指标 | 重构前 | 重构目标 |
| --- | --- | --- |
| `TinadecDenv` 内 `.csproj` / C# 文件数 | 5 个项目 / 全套 C# | **0** |
| Web 运行时额外框架下载（`_framework` br） | `3.96 MB`（裸 `24.03 MB`） | **`~35–60 KB`**（下降 >98%） |
| `denv-official` 单文件二进制大小 | `77.5 MB` | **`~42 MB`**（减少 ~35 MB） |
| Web 首屏主入口 JS（gzip） | `591 KB`（裸 `1.95 MB`） | **`<250 KB`** |
| Web 冷启动至 `/ws/v1` `ws_connected` | 依赖探测 `_framework` + 懒启 .NET | **`<150 ms`**（纯 TS Worker 直连） |
| `lax` Runner 构建依赖 | Go + Bun + Node + 外部提取 WASM | **仅 Go + Bun + Node（100% 自闭环）** |

---

## 8. 已拍板的工程决策与自主验收命令清单

### 8.1 最终决策（无双轨包袱）
1. **Zstd 方向策略**：接收端固定使用纯 TS 的 `fzstd`（~8 KB）100% 同步解压服务端所有 `WIRE_FLAG_ZSTD` 帧（并强制 `<= 4 MiB` 防 Zip Bomb）；发送端浏览器默认直发未压缩帧（Go 服务端与 Go SDK 均原生支持），保持极简零 WASM 初始化成本。
2. **多标签页策略**：默认启用 `SharedWorker`（桌面浏览器多标签页共用 1 条 `/ws/v1` 连接与同步游标）；不支持 `SharedWorker` 的环境（iOS Safari / 部分移动端 WebView）自动透明降级为专属 `Worker` + `BroadcastChannel`。
3. **`client_kind` 统一命名**：契约与客户端统一收口为 `web`、`mygo_desktop`、`mygo_mobile`；服务端数据库默认值更新为 `'web'`，请求解析宽松兼容历史 `'pwa_wasm'` / `'desktop_aot'` 值。

### 8.2 自主验收门禁（全部必须绿灯）
1. **零 `.NET` 门禁**：
   - `Get-ChildItem -Recurse -Include *.csproj,*.sln,*.slnx` 在 `TinadecDenv` 与 `TinadecDenv-Official` 中返回 `0` 个文件；
   - `services/client-core/`、`apps/client-desktop/`、`apps/client-web/public/_framework/` 均已彻底删除。
2. **契约与跨语言黄金向量门禁**：
   - `bun run check:contracts` 通过；
   - `go test ./internal/protocol/...`（Server）、`go test ./sdk/...`（`packages/denv-go`）、`packages/ui-core` 单测（TS Worker）三端使用同一份 `packages/contracts/fixtures/wire_vectors.json` 全绿（含 Zstd 压缩帧与畸形帧拒绝）。
3. **全栈测试与首屏体积门禁**：
   - `bun run build:web`（`vue-tsc --noEmit && vite build`）全绿，主入口 `index-*.js` gzip `< 250 KB`（`highlight.js`、`katex`、`mermaid`/`elkjs` 拆为独立异步 chunk）；
   - `bun run test:web`、`cd services/server && go test ./...`、`cd packages/denv-go && go test ./...`、`cd apps/client-mygo && go test ./internal/app` 全绿；
   - 本地拉起真实 `denv-selfhost`（或测试网关）跑通纯 TS `web-worker` → `/ws/v1` 实时收发、Zstd 大帧解压、断网 Outbox 重放与 Seq 补洞测试。
4. **线上零 `.NET` 部署门禁**：
   - 在 `lax` 仅使用 `tinadec/gh-runner-denv-official:latest`（仅 Go + Bun + Node，不拷贝外部 `_framework`）编译部署 `denv-official`，二进制大小回落至 `~42 MB`；
   - `https://denv.lincube.top/readyz`、`/api/v1/health`、`/`、`/ops/` 全 `200 OK`，且首页 HTML 与 JS 零 `/_framework/dotnet.js` 请求。

