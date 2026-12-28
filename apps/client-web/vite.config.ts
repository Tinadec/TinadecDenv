import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig, type Connect, type Plugin } from 'vite'
import { Agent as HttpAgent } from 'node:http'
import { Agent as HttpsAgent } from 'node:https'
import path from 'node:path'
import { readFileSync } from 'node:fs'

// denv-selfhost defaults to :8090 (services/server/cmd/denv-selfhost/main.go).
const selfhost = process.env.DENV_SELFHOST_URL ?? 'http://127.0.0.1:8090'
// selfhost-admin dev server defaults to :5175 with base '/admin/' (apps/selfhost-admin/vite.config.ts).
// Override with DENV_ADMIN_URL (e.g. http://127.0.0.1:8090 or :4174) when pointing at denv-selfhost or preview.
const adminTarget = process.env.DENV_ADMIN_URL ?? 'http://127.0.0.1:5175'

function adminRedirectMiddleware(): Connect.NextHandleFunction {
  return (req, res, next) => {
    const rawUrl = req.url ?? ''
    if (rawUrl === '/admin' || rawUrl.startsWith('/admin?')) {
      const location = rawUrl === '/admin' ? '/admin/' : `/admin/${rawUrl.slice('/admin'.length)}`
      res.statusCode = 302
      res.setHeader('Location', location)
      res.end()
      return
    }
    next()
  }
}

function redirectExactAdminPath(): Plugin {
  return {
    name: 'denv-redirect-exact-admin-path',
    configureServer(server) {
      server.middlewares.use(adminRedirectMiddleware())
    },
    configurePreviewServer(server) {
      server.middlewares.use(adminRedirectMiddleware())
    },
  }
}

const pkg = JSON.parse(
  readFileSync(path.resolve(import.meta.dirname, './package.json'), 'utf8'),
) as { version: string }

// Keep the upstream HTTP connection reusable so an early refusal can reach
// the client even when the proxy is still streaming the request body.
const apiAgent = selfhost.startsWith('https:')
  ? new HttpsAgent({ keepAlive: true })
  : new HttpAgent({ keepAlive: true })
const proxy = {
  '/admin': { target: adminTarget, changeOrigin: true, ws: true },
  '/api': { target: selfhost, agent: apiAgent },
  '/auth': { target: selfhost, agent: apiAgent },
  '/ws': { target: selfhost, ws: true },
  '/local': selfhost,
}

export default defineConfig({
  // The server also serves this entry at nested SPA routes. Resolve assets
  // from the same root as the service worker, manifest and _framework.
  base: '/',
  define: {
    __APP_VERSION__: JSON.stringify(pkg.version),
  },
  plugins: [
    redirectExactAdminPath(),
    vue(),
    // Tailwind's optimize pass runs Lightning CSS over the whole bundle even
    // with minify off, and Lightning CSS prints `#ffffff` as `#fff`. The e2e
    // token contract compares the computed custom property text for exact
    // equality, so that rewrite has to be switched off, not just minification.
    tailwindcss({ optimize: false }),
  ],
  resolve: {
    alias: {
      '@': path.resolve(import.meta.dirname, './src'),
    },
    dedupe: ['vue'],
  },
  server: {
    host: '127.0.0.1',
    port: 5174,
    strictPort: true,
    proxy,
  },
  // The e2e live path points DENV_PWA_URL at a served bundle; preview needs the
  // same proxying as dev or every REST call and the wire socket 404.
  preview: {
    host: '127.0.0.1',
    port: 4173,
    strictPort: true,
    proxy,
  },
  build: {
    outDir: '../../services/server/internal/webui/dist',
    emptyOutDir: true,
    // Same reason as optimize:false above — the token text is a contract.
    cssMinify: false,
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (!id.includes('node_modules')) return
          if (id.includes('/katex/') || id.includes('\\katex\\')) return 'vendor-katex'
          if (id.includes('/mermaid/') || id.includes('\\mermaid\\') || id.includes('/cytoscape/') || id.includes('\\cytoscape\\') || id.includes('/elkjs/') || id.includes('\\elkjs\\')) return
          if (id.includes('/vue/') || id.includes('\\vue\\') || id.includes('/@vue/') || id.includes('\\@vue\\') || id.includes('/pinia/') || id.includes('\\pinia\\') || id.includes('/vue-i18n/') || id.includes('\\vue-i18n\\') || id.includes('/@vueuse/') || id.includes('\\@vueuse\\')) return 'vendor-vue'
          if (id.includes('/@lucide/') || id.includes('\\@lucide\\') || id.includes('/reka-ui/') || id.includes('\\reka-ui\\') || id.includes('/@tanstack/') || id.includes('\\@tanstack\\')) return 'vendor-ui'
          if (id.includes('/dompurify/') || id.includes('\\dompurify\\')) return 'vendor-sanitize'
        },
      },
    },
  },
})
