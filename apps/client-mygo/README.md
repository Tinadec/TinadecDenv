# TinadecDenv Native Client (`apps/client-mygo`)

Unified pure-Go (`CGO_ENABLED=0`) native desktop (Windows / macOS / Linux) and mobile (iOS / Android) client built on:

- **Runtime**: [`github.com/egoist/mygo`](https://github.com/egoist/mygo) (GPU-rendered native UI, zero Electron)
- **Design System**: [`github.com/Tinadec/TinadecUI/mygo`](https://github.com/Tinadec/TinadecUI) (Monochrome Zinc tokens, floating-island `Shell`, `NavRail`, `SubSidebar`, `RichMarkdown`, `SegmentedTabs`)
- **Shared Engine**: `packages/denv-go` (`tinadec.dev/denv/go-sdk` with zero-drift generated protocol contracts)

## Quick Start (Local MyGo — No Emulator Needed)

```powershell
cd apps/client-mygo
$env:CGO_ENABLED = '0'

# Run native Desktop client (3-column floating island Shell)
go run .

# Preview Mobile Bottom-Tab layout directly on Desktop (420x820)
go run . --mobile

# Connect to a custom selfhost backend directly
go run . --server http://127.0.0.1:8090

# Run headless UI + SDK tests
go test -v ./...
```

## Architecture Highlights

- **Preset Entries & Guided Connection**: Built-in one-click presets (`https://denv.lincube.top`, `http://127.0.0.1:8090`) + live `/api/v1/setup/status` latency probe.
- **Desktop Form Factor**: `tinadecui.Shell` 3-column floating islands (`NavRail` with Messages / Board / Contacts / Settings + `SubSidebar` + `MainStage` with inline `对话 | 看板` toggle + `InspectorPanel`).
- **Mobile Form Factor**: Native 4-tab bottom bar (`消息 / 看板 / 通讯录 / 我`), full-screen chat drill-down with `< 返回` (auto-hides bottom tabs), and segmented status-tabbed Agent Board.
