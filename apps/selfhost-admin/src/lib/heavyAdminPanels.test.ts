import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { createPinia, setActivePinia } from 'pinia'
import { describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import IntegrationsPanel from '@/components/IntegrationsPanel.vue'
import RtcRelayPanel from '@/components/RtcRelayPanel.vue'
import StorageBackendPanel from '@/components/StorageBackendPanel.vue'
import { createSelfhostAdminApi } from '@/lib/api'
import { buildOidcProviderSavePayload } from '@/lib/integrationsHelpers'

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

describe('Module 5 Heavy Pluggable Admin REST APIs (Storage, RTC/AI Notes, Integrations)', () => {
  it('wires /api/v1/admin/storage GET/PUT/test preserving blank secrets and Bearer auth', async () => {
    const calls: Array<{ url: string; method: string; auth: string | null; body: unknown }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const auth = new Headers(init?.headers).get('Authorization')
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ url, method, auth, body })

      if (url.endsWith('/api/v1/admin/storage') && method === 'GET') {
        return jsonResp({
          backend: 's3',
          transfer_mode: 'server_only',
          direct_threshold_mb: 20,
          local: { root_dir: '', max_upload_mb: 50 },
          s3: {
            provider_preset: 'r2',
            endpoint: 'https://acct.r2.cloudflarestorage.com',
            region: 'auto',
            bucket: 'denv-prod',
            access_key: 'AKIA_TEST',
            has_access_key: true,
            secret_key: '',
            has_secret_key: true,
            secret_key_masked: '****7890',
            force_path_style: true,
            key_prefix: 'denv/',
            public_base_url: 'https://cdn.example.com',
            read_mode: 'presigned',
            presign_ttl_seconds: 900,
          },
          custom_http: {
            upload_url: '',
            method: 'POST',
            file_field: 'file',
            auth_header_name: 'Authorization',
            auth_header_value: '',
            has_auth_header_value: false,
            extra_fields: {},
            response_url_path: 'data.url',
            timeout_seconds: 20,
          },
          updated_at: 1700000000000,
        })
      }
      if (url.endsWith('/api/v1/admin/storage') && method === 'PUT') {
        return jsonResp(body)
      }
      if (url.endsWith('/api/v1/admin/storage/test') && method === 'POST') {
        return jsonResp({
          ok: true,
          backend: 's3',
          latency_ms: 42,
          message: 'S3 HeadBucket/Put/Delete OK',
        })
      }
      return jsonResp({})
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_mod5',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const cfg = await api.getStorageConfig()
    expect(cfg.backend).toBe('s3')
    expect(cfg.transfer_mode).toBe('server_only')
    expect(cfg.direct_threshold_mb).toBe(20)
    expect(cfg.s3.has_secret_key).toBe(true)
    expect(cfg.s3.secret_key).toBe('')

    // Save with blank secret_key to preserve server-side secret + updated transfer policy
    const saved = await api.putStorageConfig({
      ...cfg,
      transfer_mode: 'auto',
      direct_threshold_mb: 64,
      s3: { ...cfg.s3, bucket: 'denv-prod-2', secret_key: '' },
    })
    expect(saved.s3.bucket).toBe('denv-prod-2')
    expect(saved.transfer_mode).toBe('auto')
    expect(saved.direct_threshold_mb).toBe(64)

    const tested = await api.testStorageConfig({ backend: 's3', s3: cfg.s3 })
    expect(tested.ok).toBe(true)
    expect(tested.latency_ms).toBe(42)

    expect(calls).toHaveLength(3)
    expect(calls.every((c) => c.auth === 'Bearer tok_admin_mod5')).toBe(true)
  })

  it('wires /api/v1/admin/rtc GET/PUT/test for builtin_pion, livekit, external_sfu, relay & AI Notes', async () => {
    const calls: Array<{ url: string; method: string; body: unknown }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ url, method, body })

      if (url.endsWith('/api/v1/admin/rtc') && method === 'GET') {
        return jsonResp({
          provider: 'livekit',
          stun_servers: ['stun:stun.l.google.com:19302'],
          turn_urls: ['turn:turn.example.com:3478?transport=udp'],
          turn_shared_secret: '',
          has_turn_shared_secret: true,
          turn_shared_secret_masked: '****turn',
          turn_credential_ttl_seconds: 3600,
          nat_1to1_ips: [],
          derp_servers: [],
          livekit_url: 'wss://lk.example.com',
          livekit_api_key: 'API_KEY',
          livekit_api_secret: '',
          has_livekit_api_secret: true,
          livekit_api_secret_masked: '****lk',
          livekit_token_ttl_seconds: 7200,
          external_sfu_url: '',
          external_sfu_api_key: '',
          external_sfu_signing_secret: '',
          has_external_sfu_signing_secret: false,
          external_sfu_token_ttl_seconds: 7200,
          ai_notes: {
            enabled: true,
            llm_base_url: 'https://api.openai.com/v1',
            llm_api_key: '',
            has_llm_api_key: true,
            llm_api_key_masked: '****ai',
            llm_model: 'gpt-4o-mini',
            llm_timeout_seconds: 45,
            office_bridge_enabled: true,
            office_companion_id: '',
            stt_base_url: 'https://api.openai.com/v1',
            stt_api_key: '',
            has_stt_api_key: true,
            stt_api_key_masked: '****stt',
            stt_model: 'whisper-1',
            stt_timeout_seconds: 45,
            stt_max_audio_mb: 25,
          },
          updated_at: 1700000000000,
        })
      }
      if (url.endsWith('/api/v1/admin/rtc') && method === 'PUT') {
        return jsonResp(body)
      }
      if (url.endsWith('/api/v1/admin/rtc/test') && method === 'POST') {
        return jsonResp({
          ok: true,
          provider: 'livekit',
          checks: [
            { target: 'livekit', ok: true, latency_ms: 19, message: 'JWT sign & URL valid' },
            { target: 'llm', ok: true, latency_ms: 88, message: 'OpenAI-compatible endpoint OK' },
          ],
        })
      }
      return jsonResp({})
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_rtc',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const cfg = await api.getRtcConfig()
    expect(cfg.provider).toBe('livekit')
    expect(cfg.has_livekit_api_secret).toBe(true)
    expect(cfg.ai_notes.has_llm_api_key).toBe(true)

    await api.putRtcConfig({ ...cfg, livekit_api_secret: '' })
    const res = await api.testRtcConfig({ target: 'all', config: cfg })
    expect(res.ok).toBe(true)
    expect(res.checks).toHaveLength(2)
    expect(calls).toHaveLength(3)
  })

  it('wires /api/v1/admin/integrations/summary, oidc, connectors/{kind}, and scm with redacted secrets', async () => {
    const calls: Array<{ url: string; method: string; body: unknown }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ url, method, body })

      if (url.endsWith('/api/v1/admin/integrations/summary')) {
        return jsonResp({
          oidc: {
            enabled: true,
            providers: [
              {
                name: 'okta',
                display_name: 'Okta SSO',
                issuer: 'https://company.okta.com',
                client_id: 'cid_123',
                has_client_secret: true,
                client_secret_masked: '****ok',
                enabled: true,
              },
            ],
          },
          connectors: [
            {
              kind: 'lark',
              label: '飞书 / Lark',
              enabled: true,
              configured: true,
              bindings_count: 1,
              bindings: [
                {
                  id: 'bnd_1',
                  conversation_id: 'cnv_1',
                  external_channel_id: 'oc_123',
                  sync_mode: 'bidirectional',
                  enabled: true,
                  has_credentials: true,
                },
              ],
            },
          ],
          scm: {
            enabled: true,
            connections: [
              {
                id: 'scm_1',
                provider: 'github',
                repo_full_name: 'tinadec/denv',
                has_access_token: true,
                access_token_masked: '****gh',
                has_webhook_secret: true,
                sync_issues: true,
                sync_prs: true,
              },
            ],
          },
        })
      }
      if (url.endsWith('/api/v1/admin/integrations/oidc')) {
        return jsonResp(body)
      }
      if (url.endsWith('/api/v1/admin/integrations/connectors/lark')) {
        const binding = { id: 'bnd_2', conversation_id: 'cnv_1', external_channel_id: 'oc_999', sync_mode: 'bidirectional', enabled: true }
        return jsonResp({ binding, connector: {
          kind: 'lark', label: '飞书 / Lark', enabled: true, configured: true, bindings_count: 1, bindings: [binding],
        } })
      }
      if (url.endsWith('/api/v1/admin/integrations/scm')) {
        const connection = { id: 'scm_2', provider: 'github', repo_full_name: 'tinadec/denv', sync_issues: true, sync_prs: true }
        return jsonResp({ connection, scm: { enabled: true, connections: [connection] } })
      }
      return jsonResp({})
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_int',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const sum = await api.getIntegrationsSummary()
    expect(sum.oidc.providers[0].has_client_secret).toBe(true)
    expect(sum.connectors[0].kind).toBe('lark')
    expect(sum.scm.connections[0].repo_full_name).toBe('tinadec/denv')

    await api.putIntegrationsOidc({ enabled: true, providers: sum.oidc.providers })
    const savedGroup = await api.putIntegrationsConnector('lark', {
      conversation_id: 'cnv_1',
      external_channel_id: 'oc_999',
      sync_mode: 'bidirectional',
      enabled: true,
    })
    const savedScm = await api.putIntegrationsScm({
      provider: 'github',
      repo_full_name: 'tinadec/denv',
      sync_issues: true,
      sync_prs: true,
    })

    expect(savedGroup.bindings[0]).toMatchObject({ id: 'bnd_2', external_channel_id: 'oc_999' })
    expect(savedScm.connections[0]).toMatchObject({ id: 'scm_2', repo_full_name: 'tinadec/denv' })
    expect(calls).toHaveLength(4)
  })
})

describe('Module 5 Heavy Pluggable Admin Panels SSR smoke & UI contracts', () => {
  it('renders StorageBackendPanel cleanly with Local / S3 / Custom HTTP options, File Transfer Policy, and test/save actions', async () => {
    const html = await renderPanel(StorageBackendPanel)
    expect(html).toContain('module-storage')
    expect(html).toContain('storage-backend-option-local')
    expect(html).toContain('storage-backend-option-s3')
    expect(html).toContain('storage-backend-option-custom_http')
    expect(html).toContain('storage-test-btn')
    expect(html).toContain('storage-save-btn')
    expect(html).toContain('storage-transfer-policy-card')
    expect(html).toContain('文件传输策略')
    expect(html).toContain('storage-transfer-mode-server_only')
    expect(html).toContain('storage-transfer-mode-auto')
    expect(html).toContain('storage-transfer-mode-direct_prefer')
    expect(html).toContain('storage-direct-threshold-mb')
    expect(html).toContain('storage-transfer-save-btn')
  })

  it('renders RtcRelayPanel cleanly with builtin_pion / livekit / external_sfu, STUN/TURN/DERP, and AI Meeting Notes', async () => {
    const html = await renderPanel(RtcRelayPanel)
    expect(html).toContain('module-rtc')
    expect(html).toContain('rtc-provider-option-builtin_pion')
    expect(html).toContain('rtc-provider-option-livekit')
    expect(html).toContain('rtc-provider-option-external_sfu')
    expect(html).toContain('rtc-relay-card')
    expect(html).toContain('rtc-ai-notes-card')
    expect(html).toContain('rtc-test-btn')
    expect(html).toContain('rtc-save-btn')
  })

  it('renders IntegrationsPanel cleanly with OIDC, External IM Connectors, and SCM tabs', async () => {
    const html = await renderPanel(IntegrationsPanel)
    expect(html).toContain('module-integrations')
    expect(html).toContain('integrations-tab-oidc')
    expect(html).toContain('integrations-tab-connectors')
    expect(html).toContain('integrations-tab-scm')
    expect(html).toContain('oidc-master-switch')
  })

  it('preserves oidc.enabled === false when adding or editing an OIDC provider (Codex P1 regression)', () => {
    const existing = {
      name: 'okta',
      display_name: 'Okta SSO',
      issuer: 'https://company.okta.com',
      client_id: 'cid_1',
      enabled: true,
    }
    const added = {
      name: 'entra',
      display_name: 'Microsoft Entra ID',
      issuer: 'https://login.microsoftonline.com/tenant/v2.0',
      client_id: 'cid_2',
      enabled: true,
    }

    // Adding a provider while master switch is disabled must NOT flip enabled to true
    const afterAdd = buildOidcProviderSavePayload({ enabled: false, providers: [existing] }, added, null)
    expect(afterAdd.enabled).toBe(false)
    expect(afterAdd.providers).toHaveLength(2)
    expect(afterAdd.providers[1].name).toBe('entra')

    // Editing an existing provider while master switch is disabled must NOT flip enabled to true
    const afterEdit = buildOidcProviderSavePayload(
      { enabled: false, providers: [existing] },
      { ...existing, display_name: 'Okta Updated' },
      0,
    )
    expect(afterEdit.enabled).toBe(false)
    expect(afterEdit.providers).toHaveLength(1)
    expect(afterEdit.providers[0].display_name).toBe('Okta Updated')

    // Preserves enabled === true when master switch is already enabled
    const afterEnabledAdd = buildOidcProviderSavePayload({ enabled: true, providers: [] }, added, null)
    expect(afterEnabledAdd.enabled).toBe(true)
    expect(afterEnabledAdd.providers).toHaveLength(1)

    // Guard IntegrationsPanel.vue against reintroducing `enabled || true`
    const panelSrc = readFileSync(resolve(__dirname, '../components/IntegrationsPanel.vue'), 'utf8')
    expect(panelSrc).not.toContain('oidc.enabled || true')
    expect(panelSrc).toContain('buildOidcProviderSavePayload')
    expect(panelSrc).not.toContain('conversations.value[0]')
    expect(panelSrc).toContain('buildConnectorDisablePayload')
    expect(panelSrc).toContain('请选择要桥接的群聊或公告')
    expect(panelSrc).toContain('initialConnectorConversationId')
  })
})
