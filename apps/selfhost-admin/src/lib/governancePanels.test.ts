import { createPinia, setActivePinia } from 'pinia'
import { describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import AuditLogPanel from '@/components/AuditLogPanel.vue'
import BackupMaintenancePanel from '@/components/BackupMaintenancePanel.vue'
import { createSelfhostAdminApi } from '@/lib/api'

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

async function renderPanel(component: unknown): Promise<string> {
  const pinia = createPinia()
  setActivePinia(pinia)
  const app = createSSRApp({
    render: () => h(component as never),
  })
  app.use(pinia)
  return renderToString(app)
}

describe('Phase 2 Pillars 7.3, 7.4 & 3.2 Governance REST APIs', () => {
  it('wires /api/v1/admin/audit-logs list & header-authed formula-safe CSV export (zero ?token= in URL)', async () => {
    const calls: Array<{ url: string; method: string; auth: string | null }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const auth = new Headers(init?.headers).get('Authorization')
      calls.push({ url, method, auth })

      if (url.includes('/api/v1/admin/audit-logs/export')) {
        return new Response("seq,action,actor_handle\n1,backup.run,'=cmd\n", {
          status: 200,
          headers: {
            'Content-Type': 'text/csv; charset=utf-8',
            'Content-Disposition': 'attachment; filename="audit-2026.csv"',
          },
        })
      }
      if (url.includes('/api/v1/admin/audit-logs')) {
        return jsonResp({
          items: [
            {
              id: 'aud_1',
              seq: 1,
              actor_user_id: 'usr_owner',
              actor_handle: 'alice',
              actor_ip: '127.0.0.1',
              action: 'backup.run',
              resource_type: 'backup',
              resource_id: 'bkp_01',
              status: 'ok',
              metadata_json: '{"blob_count":4}',
              prev_hash: '0000',
              entry_hash: 'abcdef0123456789',
              created_at: 1700000000000,
            },
          ],
          total: 1,
          limit: 50,
          offset: 0,
          chain_valid: true,
          chain_checked_count: 1,
          chain_broken_at_seq: null,
        })
      }
      return jsonResp({})
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_audit',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const logs = await api.listAuditLogs({ action: 'backup.run', limit: 25, offset: 0 })
    expect(logs.chain_valid).toBe(true)
    expect(logs.items).toHaveLength(1)
    expect(logs.items[0].entry_hash).toBe('abcdef0123456789')

    const exported = await api.exportAuditLogsCsv({ action: 'backup.run' })
    expect(exported.filename).toBe('audit-2026.csv')
    expect(await exported.blob.text()).toContain("'=cmd")

    expect(calls).toHaveLength(2)
    expect(calls.every((c) => c.auth === 'Bearer tok_admin_audit')).toBe(true)
    expect(calls.every((c) => !c.url.includes('token='))).toBe(true)
  })

  it('wires /api/v1/admin/backups list, hot run, header-authed download, and /api/v1/admin/link-unfurl toggle', async () => {
    const calls: Array<{ url: string; method: string; auth: string | null; body: unknown }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const auth = new Headers(init?.headers).get('Authorization')
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ url, method, auth, body })

      if (url.endsWith('/api/v1/admin/backups') && method === 'GET') {
        return jsonResp({
          retention: 7,
          backups: [
            {
              name: 'denv-backup-20261209.tar.gz',
              backup_id: 'bkp_01',
              created_at: 1700000000000,
              size_bytes: 204800,
              schema_version: 12,
              app_version: '0.1.0-dev',
              db_sha256: 'deadbeef0123456789',
              max_message_seq: 42,
              blob_count: 5,
              missing_blobs_count: 0,
              warnings: [],
            },
          ],
        })
      }
      if (url.endsWith('/api/v1/admin/backups/run') && method === 'POST') {
        return jsonResp(
          {
            backup: {
              name: 'denv-backup-20261209-new.tar.gz',
              backup_id: 'bkp_02',
              created_at: 1700000001000,
              size_bytes: 205120,
              schema_version: 12,
              app_version: '0.1.0-dev',
              db_sha256: 'cafebabe0123456789',
              max_message_seq: 43,
              blob_count: 6,
              missing_blobs_count: 0,
              warnings: [],
            },
          },
          201,
        )
      }
      if (url.includes('/api/v1/admin/backups/') && url.endsWith('/download')) {
        return new Response(new Uint8Array([0x1f, 0x8b, 0x08, 0x00]), {
          status: 200,
          headers: {
            'Content-Type': 'application/gzip',
            'Content-Disposition': 'attachment; filename="denv-backup-20261209-new.tar.gz"',
          },
        })
      }
      if (url.endsWith('/api/v1/admin/link-unfurl') && method === 'GET') {
        return jsonResp({ enabled: true, updated_at: 1700000000000 })
      }
      if (url.endsWith('/api/v1/admin/link-unfurl') && method === 'PUT') {
        return jsonResp({ enabled: Boolean((body as { enabled?: boolean })?.enabled), updated_at: 1700000002000 })
      }
      return jsonResp({})
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_bkp',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const list = await api.listBackups()
    expect(list.retention).toBe(7)
    expect(list.backups[0].blob_count).toBe(5)

    const ran = await api.runBackup()
    expect(ran.backup.backup_id).toBe('bkp_02')

    const dl = await api.downloadBackupArchive('denv-backup-20261209-new.tar.gz')
    expect(dl.filename).toBe('denv-backup-20261209-new.tar.gz')
    expect(dl.blob.size).toBe(4)

    const unfurlGet = await api.getLinkUnfurlConfig()
    expect(unfurlGet.enabled).toBe(true)

    const unfurlPut = await api.putLinkUnfurlConfig(false)
    expect(unfurlPut.enabled).toBe(false)

    expect(calls).toHaveLength(5)
    expect(calls.every((c) => c.auth === 'Bearer tok_admin_bkp')).toBe(true)
    expect(calls.every((c) => !c.url.includes('token='))).toBe(true)
  })
})

describe('Phase 2 Governance Panels SSR smoke & UI contracts', () => {
  it('renders AuditLogPanel cleanly with hash-chain status, filters, and CSV export CTA', async () => {
    const html = await renderPanel(AuditLogPanel)
    expect(html).toContain('module-audit-logs')
    expect(html).toContain('audit-chain-pill')
    expect(html).toContain('audit-filter-action')
    expect(html).toContain('audit-export-csv-btn')
  })

  it('renders BackupMaintenancePanel cleanly with Link Unfurl toggle and hot backup controls', async () => {
    const html = await renderPanel(BackupMaintenancePanel)
    expect(html).toContain('module-backups')
    expect(html).toContain('admin-link-unfurl-card')
    expect(html).toContain('admin-link-unfurl-switch')
    expect(html).toContain('admin-backups-card')
    expect(html).toContain('admin-backup-run-btn')
  })
})
