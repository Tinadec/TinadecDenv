import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig } from 'vite'
import path from 'node:path'
import { readFileSync } from 'node:fs'

// denv-selfhost defaults to :8090 (services/server/cmd/denv-selfhost/main.go).
const selfhost = process.env.DENV_SELFHOST_URL ?? 'http://127.0.0.1:8090'

const pkg = JSON.parse(
  readFileSync(path.resolve(import.meta.dirname, './package.json'), 'utf8'),
) as { version: string }

export default defineConfig({
  base: '/admin/',
  define: {
    __APP_VERSION__: JSON.stringify(pkg.version),
  },
  plugins: [
    vue(),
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
    port: 5175,
    strictPort: true,
    proxy: {
      '/api': selfhost,
      '/auth': selfhost,
      '/ws': { target: selfhost, ws: true },
      '/local': selfhost,
    },
  },
  preview: {
    host: '127.0.0.1',
    port: 4174,
    strictPort: true,
    proxy: {
      '/api': selfhost,
      '/auth': selfhost,
      '/ws': { target: selfhost, ws: true },
      '/local': selfhost,
    },
  },
  build: {
    outDir: '../../services/server/internal/adminui/dist',
    emptyOutDir: true,
    cssMinify: false,
  },
})
