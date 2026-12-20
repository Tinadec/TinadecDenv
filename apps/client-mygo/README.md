# TinadecDenv Native Client (`apps/client-mygo`)

Unified pure-Go (`CGO_ENABLED=0`) native desktop (Windows / macOS / Linux) and mobile (iOS / Android) client powered by:

- **Runtime**: [`github.com/egoist/mygo`](https://github.com/egoist/mygo) (GPU-rendered native UI, zero Electron, frameless custom window chrome)
- **Design System**: [`github.com/Tinadec/TinadecUI/mygo`](https://github.com/Tinadec/TinadecUI) + official Tinadec Glasses SVG & TinadecCalligraphy SVG wordmark
- **Shared Engine**: `packages/denv-go` (`tinadec.dev/denv/go-sdk`)

## Architecture Rules

1. **Official GitHub-Only Entry**: Pre-login always presents the Tinadec Brand Landing screen and authenticates exclusively via Official Hub GitHub OAuth (`GET https://denv.lincube.top/api/v1/auth/github/start?intent=desktop_login`).
2. **Self-Host Strictly via Official Handoff**: Self-hosted instances are never entered directly pre-login; once signed into your Tinadec Official account, self-hosted channels are authorized via `POST /api/v1/official/handoff/create` -> `POST <selfhost>/api/v1/auth/official/exchange`.
3. **Frameless Custom Window Controls**: Uses `mygo.TitleBarHidden` + `HideWindowButtons: true` with an immersive in-window Tinadec titlebar (`.DragWindow()`) and custom monochrome Minimize / Maximize-Restore / Close controls.

## Quick Start (Local MyGo — No Emulator Needed)

```powershell
cd apps/client-mygo
$env:CGO_ENABLED = '0'

# Native frameless Desktop client (1280x820)
go run .

# Preview Mobile Bottom-Tab layout on Desktop (420x820)
go run . --mobile

# Run headless UI + Official GitHub OAuth + SelfHost Handoff tests
go test -v ./...
```
