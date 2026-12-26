import { describe, expect, it, vi } from 'vitest'

import { buildConnectorDisablePayload } from './adminConversationScope'
import { createSelfhostAdminApi, type AdminConnectorGroupItem } from './api'

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function connectorGroup(kind: 'lark' | 'slack', enabled = true): AdminConnectorGroupItem {
  return {
    kind,
    label: kind === 'lark' ? 'Feishu / Lark' : 'Slack',
    enabled,
    configured: true,
    bindings_count: 1,
    bindings: [
      {
        id: `bnd_${kind}`,
        conversation_id: 'cnv_archived',
        external_channel_id: `oc_${kind}`,
        sync_mode: 'inbound_only',
        enabled,
        has_credentials: true,
      },
    ],
  }
}

describe('IntegrationsPanel connector write refresh', () => {
  it('refreshes the changed platform from the server { binding, connector } envelope', async () => {
    const calls: Array<{ url: string; body: unknown }> = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      calls.push({ url, body: init?.body ? JSON.parse(String(init.body)) : undefined })
      if (url.endsWith('/api/v1/admin/integrations/connectors/lark')) {
        const updated = connectorGroup('lark', false)
        return jsonResp({
          binding: updated.bindings[0],
          connector: updated,
        })
      }
      throw new Error(`unexpected request: ${url}`)
    })
    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_int',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const before = connectorGroup('lark', true).bindings[0]!
    const response = await api.putIntegrationsConnector('lark', buildConnectorDisablePayload(before))

    expect(calls).toHaveLength(1)
    expect(calls[0]!.body).toEqual({
      id: 'bnd_lark',
      conversation_id: 'cnv_archived',
      external_channel_id: 'oc_lark',
      sync_mode: 'inbound_only',
      enabled: false,
    })
    expect(response.kind).toBe('lark')
    expect(response.bindings[0]).toMatchObject({ id: before.id, enabled: false })
  })

  it('rejects wrong-platform, unconfirmed and stale bindings instead of dismissing the editor', async () => {
    const lark = connectorGroup('lark', false)
    const slack = connectorGroup('slack', false)
    const request = buildConnectorDisablePayload(lark.bindings[0]!)
    const fetchImpl = vi.fn()
      .mockResolvedValueOnce(jsonResp({ connector: slack, binding: slack.bindings[0] }))
      .mockResolvedValueOnce(jsonResp({ connector: lark, binding: null }))
      .mockResolvedValueOnce(jsonResp({ connector: connectorGroup('lark'), binding: lark.bindings[0] }))
      .mockResolvedValueOnce(jsonResp({ connector: lark, binding: null }))
      .mockResolvedValueOnce(jsonResp({ connector: { ...lark, bindings: [], bindings_count: 0 }, binding: null }))
    const api = createSelfhostAdminApi({ baseUrl: 'http://127.0.0.1:8090', getAccessToken: () => null, fetchImpl })
    for (let i = 0; i < 3; i++) await expect(api.putIntegrationsConnector('lark', request)).rejects.toThrow()
    await expect(api.putIntegrationsConnector('lark', { ...request, delete: true })).rejects.toThrow()
    const removed = await api.putIntegrationsConnector('lark', { ...request, delete: true })
    expect(removed.bindings).toEqual([])
  })
})
