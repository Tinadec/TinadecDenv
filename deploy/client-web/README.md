# One-Click Static Frontend Deployment (Vercel / Netlify / EdgeOne Pages)

`apps/client-web` is a pure static SPA that can be deployed directly to **Vercel**, **Netlify**, or **Tencent EdgeOne Pages** with **zero upfront secrets or environment variables**.

## Zero-Config First-Run Experience

When deployed without `VITE_DEFAULT_SERVER_URL`:

1. Opening the site automatically launches the **Guided First-Run Connection Wizard** (`AuthGateView`).
2. Users can click a preset entry (**Tinadec Official Cloud** `https://denv.lincube.top`, **Local Debug** `http://127.0.0.1:8090`, or paste their own `denv-selfhost` URL / member invite link).
3. Built-in **live connectivity probing** checks `/api/v1/setup/status`, reports latency, detects uninitialized instances, and surfaces one-click copyable `DENV_CORS_ORIGINS` / `VITE_DEFAULT_SERVER_URL` snippets if CORS is not yet configured.
4. Once connected, the chosen backend URL is remembered in the browser (`localStorage['denv_default_server_url']`) and can be switched anytime from the header server pill or overridden with `?server=https://...`.

## Platform Setup (Auto-Detected from Repo Root)

Root manifests (`vercel.json`, `netlify.toml`, `edgeone.json`) are preconfigured for zero-config Git import:

| Platform | Config File | Build Command | Output Directory |
| --- | --- | --- | --- |
| **Vercel** | `vercel.json` | `bun run build:web:standalone` | `services/server/internal/webui/dist` |
| **Netlify** | `netlify.toml` | `bun install --frozen-lockfile && bun run build:web:standalone` | `services/server/internal/webui/dist` |
| **Tencent EdgeOne Pages** | `edgeone.json` | `bun run build:web:standalone` | `services/server/internal/webui/dist` |

The standalone build publishes the browser worker before bundling the SPA. The build machine needs Node.js 22.12+, Python 3, and network access to install the .NET SDK and `wasm-tools`. If a static host limits build time or disk space, build locally and publish the output directory, including `_framework/`.

## Optional Environment Variables

| Variable | Required | Description |
| --- | --- | --- |
| `VITE_DEFAULT_SERVER_URL` | No | Pre-bind a default `denv-selfhost` or Official Hub URL for all first-time visitors. |
| `VITE_OFFICIAL_HUB_URL` | No | Override the Official Hub preset button target (default: `https://denv.lincube.top`). |

## Backend CORS Configuration (Self-Hosted)

When hosting `client-web` on a separate domain from `denv-selfhost`, allow your frontend origin in the backend environment:

```bash
DENV_CORS_ORIGINS=https://your-site.vercel.app
```

Multiple origins can be comma-separated (`DENV_CORS_ORIGINS=https://a.vercel.app,https://b.netlify.app`).
