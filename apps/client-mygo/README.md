# TinadecDenv Native Client (`apps/client-mygo`)

Native desktop (Windows / macOS / Linux) and mobile (iOS / Android) client powered by:

- **Runtime**: [`github.com/egoist/mygo`](https://github.com/egoist/mygo) (GPU-rendered native UI, frameless custom window chrome)
- **Design System**: [`github.com/Tinadec/TinadecUI/mygo`](https://github.com/Tinadec/TinadecUI) + official Tinadec Glasses SVG & TinadecCalligraphy SVG wordmark
- **Shared Engine**: `packages/denv-go` (`tinadec.dev/denv/go-sdk`)

## Architecture Rules

1. **Official GitHub-Only Entry**: Pre-login always presents the Tinadec Brand Landing screen and authenticates exclusively via Official Hub GitHub OAuth (`GET https://denv.lincube.top/api/v1/auth/github/start?intent=desktop_login`).
2. **Self-Host Strictly via Official Handoff**: Self-hosted instances are never entered directly pre-login; once signed into your Tinadec Official account, self-hosted channels are authorized via `POST /api/v1/official/handoff/create` -> `POST <selfhost>/api/v1/auth/official/exchange`.
3. **Frameless Custom Window Controls**: Uses `mygo.TitleBarHidden` + `HideWindowButtons: true` with an immersive in-window Tinadec titlebar (`.DragWindow()`) and custom monochrome Minimize / Maximize-Restore / Close controls.

## Messages and offline recovery

- **新建群聊** opens a member picker on desktop and mobile. **仅邀请** is the default: invited members, the creator and channel administrators can view the group. **全频道** shares it with all non-guest channel members. Search by name or @handle before creating the group.
- Use the sliders on a conversation or in the chat header to mark it read, pin it, or change notifications. Global DMs support read acknowledgements but not channel preferences. On a narrow screen, **看板** and **对话** switch between the current chat and its board.
- Global DMs catch up after a disconnect without marking newer messages read across a gap. If syncing stops, choose **重试同步** to resume without resending your messages.
- **群成员与管理** shows the announcement and members. Managers can invite or remove members, edit the name, announcement or avatar in **编辑群资料**, or dissolve the group. Leave the announcement blank to clear it. Manage guest access under **访客可见性** in the admin console or in Web privacy settings. Removing a regular member does not change channel-wide visibility. Leaving (non-owners only) or dissolving a group discards its unsent messages and drafts on this device. If the group was dissolved while offline, the same cleanup runs after the server confirms it on reconnect. Archiving a group or losing access keeps unsent content for when the group becomes available again.

- Press **Ctrl+F** (macOS: **Cmd+F**) to search channel messages. Filter by conversation, page through results, then select a hit to open its context. **回到最新消息** returns to the live conversation. Global direct messages have separate history and are not in channel search.
- Text messages, quotes and thread replies are saved on this device before sending. The conversation and each thread have separate drafts. A failed or interrupted send shows **待重试** in the conversation list after reopening the same workspace. Open the conversation or thread and choose **重试** to resend with the original delivery ID, or **移除** to discard only the local entry. Removing an entry does not recall a message that reached the server.
- Select **+** in a channel conversation or drop files onto it to send each file separately (non-empty, up to 64 MiB each). Files are copied into the local outbox before upload, so retries use the selected bytes even if the original moves. Once an upload is confirmed, a retry reuses the uploaded file. Sending a file keeps the current text draft. Files are not supported in global direct messages.
- Retries are manual. A confirmed copy in message history or search context clears its retry prompt without marking later messages read. Message edits are not queued. If the local cache cannot be written, the client does not send the file or clear the text in the composer.
- When the channel license expires, messages and files remain readable. Drafts and pending deliveries stay on this device. Global DMs, read receipts and personal conversation preferences remain available. After renewal, use **刷新频道许可** and retry pending deliveries manually.

## Inbox reviews

Under **收件箱 → 审批**, use **查看申请** to inspect a join request (channel admins and owners), code change or interactive request. Read the file and diff before approving. For agent questions, choose or type an answer, then press **发送回答**; plans, specifications and supervision reviews also accept **发送纠偏反馈**. **标为已读** never submits a decision. In a read-only channel you can still inspect details. If the result is uncertain, reload before deciding again.

## Native test packages

Run [MyGO test packages](../../.github/workflows/mygo-packages.yml) in the public repository under **Actions → Run workflow**. Choose a platform and download its artifact after the checks pass. Each artifact includes the public source commit, SHA-256 checksums, `LICENSE` and `NOTICE`. No private repository, production signing keys or store upload is involved.

| Target | What to use |
| --- | --- |
| Windows x64 | Run the unsigned setup EXE for a per-user installation and Start menu shortcut. Run setup again to reinstall. Remove it from Settings → Apps. The portable ZIP needs no installation. `--mobile` only previews a narrow desktop window. |
| Android 8+ | Use the test-signed APK on a device, not the AAB. The hosted runner uses a temporary signing key. A different signature cannot upgrade an existing install. Uninstalling clears local data; use a separate test profile. |
| iOS 17+ | The simulator ZIP is for Xcode Simulator. The unsigned IPA cannot be installed directly on a phone: sign it with a matching Apple certificate and provisioning profile before device distribution. |

Run these commands in `apps/client-mygo` with `GOWORK=off`. Go alone can build the desktop executable. The Windows installer uses NSIS; Android requires JDK 17+, SDK platform 36 and the NDK; iOS requires a Mac with Xcode. Do not force `CGO_ENABLED=0` for mobile builds.

```sh
version=$(go list -m -f '{{.Version}}' github.com/egoist/mygo)
go install github.com/egoist/mygo/cmd/mygo@"$version"
mygo build -platform windows/amd64
mygo build -platform android
mygo build -platform ios/simulator
```

The official hub must have GitHub OAuth enabled for this client. A `github_auth_not_configured` response requires server configuration, not a client secret. Never put OAuth secrets in the app. After changing authentication or mobile packaging, verify a browser round trip on the target device: complete official login, return to the app, then join a self-hosted workspace through the hub. Simulator startup alone does not verify sign-in.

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
