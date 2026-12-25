# TinadecDenv Native Client (`apps/client-mygo`)

Unified pure-Go (`CGO_ENABLED=0`) native desktop (Windows / macOS / Linux) and mobile (iOS / Android) client powered by:

- **Runtime**: [`github.com/egoist/mygo`](https://github.com/egoist/mygo) (GPU-rendered native UI, frameless custom window chrome)
- **Design System**: [`github.com/Tinadec/TinadecUI/mygo`](https://github.com/Tinadec/TinadecUI) + official Tinadec Glasses SVG & TinadecCalligraphy SVG wordmark
- **Shared Engine**: `packages/denv-go` (`tinadec.dev/denv/go-sdk`)

## Architecture Rules

1. **Official GitHub-Only Entry**: Pre-login always presents the Tinadec Brand Landing screen and authenticates exclusively via Official Hub GitHub OAuth (`GET https://denv.lincube.top/api/v1/auth/github/start?intent=desktop_login`).
2. **Self-Host Strictly via Official Handoff**: Self-hosted instances are never entered directly pre-login; once signed into your Tinadec Official account, self-hosted channels are authorized via `POST /api/v1/official/handoff/create` -> `POST <selfhost>/api/v1/auth/official/exchange`.
3. **Frameless Custom Window Controls**: Uses `mygo.TitleBarHidden` + `HideWindowButtons: true` with an immersive in-window Tinadec titlebar (`.DragWindow()`) and custom monochrome Minimize / Maximize-Restore / Close controls.

## Messages and offline recovery

- Press **Ctrl+F** (macOS: **Cmd+F**) to search channel messages. Filter by conversation, page through results, then select a hit to open its context. **回到最新消息** returns to the live conversation. Global direct messages have separate history and are not in channel search.
- Text messages, quotes and thread replies are saved on this device before sending. The conversation and each thread have separate drafts. A failed or interrupted send shows **待重试** in the conversation list after reopening the same workspace. Open the conversation or thread and choose **重试** to resend with the original delivery ID, or **移除** to discard only the local entry. Removing an entry does not recall a message that reached the server.
- Retries are manual. File uploads and message edits are not queued. If the local cache cannot be written, the client keeps the text in the composer and does not send it.

## Quick Start (Local MyGo — No Emulator Needed)

```powershell
cd apps/client-mygo
$env:CGO_ENABLED = '0'

# Native frameless Desktop client (1280x820)
go run .

# Preview Mobile Bottom-Tab layout on Desktop (420x820)
go run . --mobile

# Run headless UI, offline recovery, OAuth and self-host handoff tests
$env:GOWORK = 'off'
go test -mod=readonly ./internal/app
go build -mod=readonly -o "$env:TEMP/denv-mygo.exe" .

# Run the shared cache and Go SDK tests
cd ../../packages/denv-go
go test -mod=readonly ./core ./sdk
```
