import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createDesktopDaemonAdapter } from './desktop-daemon'
import type { AdapterStartConfig, IDenvClientAdapter } from './types'

class FakeWebSocket {
  static readonly OPEN = 1
  static instances: FakeWebSocket[] = []
  static nextError: Error | null = null

  readonly url: string
  readyState = 0
  onopen: (() => void) | null = null
  onclose: (() => void) | null = null
  onerror: (() => void) | null = null
  onmessage: ((message: MessageEvent) => void) | null = null
  readonly sent: string[] = []
  readonly close = vi.fn(() => { this.readyState = 3 })

  constructor(url: string) {
    const error = FakeWebSocket.nextError
    FakeWebSocket.nextError = null
    if (error) throw error
    this.url = url
    FakeWebSocket.instances.push(this)
  }

  open(): void {
    this.readyState = FakeWebSocket.OPEN
    this.onopen?.()
  }

  disconnect(): void {
    this.readyState = 3
    this.onclose?.()
  }

  message(value: unknown): void {
    this.onmessage?.({ data: JSON.stringify(value) } as MessageEvent)
  }

  send(value: string): void {
    this.sent.push(value)
  }
}

const config: AdapterStartConfig = {
  userId: 'usr_a',
  deviceId: 'dev_1',
  channelId: 'chn_a',
  baseUrl: 'https://channel-a.test',
  wsUrl: 'ws://127.0.0.1:48740/local/ws',
  token: 'local-a',
}

function latestSocket(): FakeWebSocket {
  return FakeWebSocket.instances[FakeWebSocket.instances.length - 1]!
}

describe('desktop daemon recovery and credential isolation', () => {
  let adapter: IDenvClientAdapter
  let sessionToken: string | null
  let localToken: string | null

  beforeEach(() => {
    vi.useFakeTimers()
    FakeWebSocket.instances = []
    FakeWebSocket.nextError = null
    vi.stubGlobal('WebSocket', FakeWebSocket)
    vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })))
    sessionToken = 'session-a'
    localToken = 'local-a'
    adapter = createDesktopDaemonAdapter({
      daemonUrl: 'http://127.0.0.1:48740/',
      officialUrl: 'https://hub.test/',
      channelId: 'initial-channel',
      getAccessToken: () => sessionToken,
      getLocalToken: () => localToken,
    })
  })

  afterEach(async () => {
    await adapter.stop()
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })

  it('deduplicates starts while connecting, connected, and awaiting reconnect', async () => {
    await Promise.all([adapter.start(config), adapter.start({ ...config })])
    expect(FakeWebSocket.instances).toHaveLength(1)
    latestSocket().open()
    await adapter.start(config)
    expect(FakeWebSocket.instances).toHaveLength(1)

    latestSocket().disconnect()
    await adapter.start(config)
    expect(FakeWebSocket.instances).toHaveLength(1)
    vi.advanceTimersByTime(499)
    expect(FakeWebSocket.instances).toHaveLength(1)
    vi.advanceTimersByTime(1)
    expect(FakeWebSocket.instances).toHaveLength(2)
    expect(latestSocket().url).toBe('ws://127.0.0.1:48740/local/ws?token=local-a')
    latestSocket().open()
    expect(adapter.status).toBe('ready')
  })

  it('caps reconnect backoff and resets it after a successful local connection', async () => {
    await adapter.start(config)
    for (const delay of [500, 1000, 2000, 4000, 8000, 16000, 30000, 30000]) {
      const count = FakeWebSocket.instances.length
      latestSocket().disconnect()
      expect(adapter.status).toBe('error')
      vi.advanceTimersByTime(delay - 1)
      expect(FakeWebSocket.instances).toHaveLength(count)
      vi.advanceTimersByTime(1)
      expect(FakeWebSocket.instances).toHaveLength(count + 1)
    }
    latestSocket().open()
    latestSocket().disconnect()
    const count = FakeWebSocket.instances.length
    vi.advanceTimersByTime(500)
    expect(FakeWebSocket.instances).toHaveLength(count + 1)
  })

  it('recovers from error without waiting for close and ignores a late close', async () => {
    await adapter.start(config)
    const failed = latestSocket()
    failed.onerror?.()
    expect(adapter.status).toBe('error')
    expect(failed.close).toHaveBeenCalledOnce()
    expect(adapter.errors).toEqual([{
      code: 'local_ws_error',
      message: 'Failed to reach http://127.0.0.1:48740/local/ws',
    }])
    vi.advanceTimersByTime(500)
    const recovered = latestSocket()
    recovered.open()
    failed.onclose?.()
    vi.advanceTimersByTime(30000)
    expect(FakeWebSocket.instances).toHaveLength(2)
    expect(adapter.status).toBe('ready')
    const command = adapter.command({ op: 'channel.status', channel_id: 'chn_a', data: {} })
    expect(recovered.sent).toHaveLength(1)
    recovered.message({ event_type: 'command.result', channel_id: 'chn_a', payload: {
      request_id: JSON.parse(recovered.sent[0]!).request_id, ok: true,
    } })
    await command
  })

  it('retries a constructor failure and can cancel that retry', async () => {
    FakeWebSocket.nextError = new Error('local transport unavailable')
    await adapter.start(config)
    expect(adapter.status).toBe('error')
    expect(FakeWebSocket.instances).toHaveLength(0)
    vi.advanceTimersByTime(500)
    expect(FakeWebSocket.instances).toHaveLength(1)
    latestSocket().disconnect()
    await adapter.stop()
    vi.advanceTimersByTime(60000)
    expect(FakeWebSocket.instances).toHaveLength(1)
    expect(adapter.status).toBe('idle')
  })

  it('stop cancels retry and stale callbacks cannot resurrect a stopped adapter', async () => {
    const events = vi.fn()
    adapter.onEvent(events)
    await adapter.start(config)
    const stopped = latestSocket()
    stopped.disconnect()
    await adapter.stop()
    stopped.open()
    stopped.onerror?.()
    stopped.onclose?.()
    stopped.message({ event_type: 'channel.wire_event', channel_id: 'chn_a', payload: { op: 'im.event' } })
    vi.advanceTimersByTime(60000)
    expect(adapter.status).toBe('idle')
    expect(events).not.toHaveBeenCalled()
    expect(FakeWebSocket.instances).toHaveLength(1)
    await expect(adapter.command({ op: 'channel.status', channel_id: 'chn_a', data: {} }))
      .rejects.toThrow('Local WS is not connected')

    await adapter.start(config)
    expect(FakeWebSocket.instances).toHaveLength(2)
  })

  it('stops notifying later status subscribers once an earlier subscriber stops the adapter', async () => {
    const first: string[] = []
    const second: string[] = []
    adapter.onStatus((status) => {
      first.push(status)
      if (status === 'ready') void adapter.stop()
    })
    adapter.onStatus((status) => { second.push(status) })
    await adapter.start(config)
    latestSocket().open()
    expect(adapter.status).toBe('idle')
    expect(first[first.length - 1]).toBe('idle')
    expect(second[second.length - 1]).toBe('idle')
  })

  it('isolates old socket callbacks after a user/channel switch and retries only the new token', async () => {
    const events = vi.fn()
    adapter.onEvent(events)
    await adapter.start(config)
    const old = latestSocket()
    old.disconnect()
    localToken = 'local-b'
    await adapter.start({
      ...config,
      userId: 'usr_b',
      channelId: 'chn_b',
      token: 'local-b',
      baseUrl: 'https://channel-b.test',
    })
    const current = latestSocket()
    current.open()
    current.message({ event_type: 'channel.wire_event', channel_id: 'chn_b', payload: { op: 'ctrl.hello_ok' } })
    expect(adapter.status).toBe('ws_connected')
    events.mockClear()
    old.open()
    old.onerror?.()
    old.onclose?.()
    old.message({ event_type: 'channel.wire_event', channel_id: 'chn_a', payload: { op: 'ctrl.hello_ok' } })
    expect(adapter.status).toBe('ws_connected')
    expect(adapter.errors).toEqual([])
    expect(events).not.toHaveBeenCalled()
    vi.advanceTimersByTime(60000)
    expect(FakeWebSocket.instances).toHaveLength(2)
    current.disconnect()
    vi.advanceTimersByTime(500)
    expect(FakeWebSocket.instances.map((socket) => new URL(socket.url).searchParams.get('token')))
      .toEqual(['local-a', 'local-b', 'local-b'])
  })

  it('restarts on user identity changes even when the local token and channel stay the same', async () => {
    await adapter.start(config)
    const previous = latestSocket()
    previous.disconnect()
    await adapter.start({ ...config, userId: 'usr_b' })
    latestSocket().open()
    previous.onerror?.()
    vi.advanceTimersByTime(60000)
    expect(FakeWebSocket.instances).toHaveLength(2)
    expect(adapter.status).toBe('ready')
  })

  it('does not authenticate upstream on local open and preserves actual wire/command result envelopes', async () => {
    const events = vi.fn()
    const statuses = vi.fn()
    adapter.onEvent(events)
    adapter.onStatus(statuses)
    await adapter.start(config)
    const socket = latestSocket()
    socket.open()
    expect(adapter.status).toBe('ready')
    expect(statuses.mock.calls.map(([status]) => status)).toEqual(['booting', 'ready'])
    expect(events).not.toHaveBeenCalled()

    socket.message({ event_type: 'channel.wire_event', channel_id: 'chn_b', payload: { op: 'ctrl.hello_ok' } })
    expect(adapter.status).toBe('ready')
    const hello = { op: 'ctrl.hello_ok', data: { heartbeat_interval_ms: 25000 } }
    socket.message({ event_type: 'channel.wire_event', channel_id: 'chn_a', payload: hello })
    expect(adapter.status).toBe('ws_connected')
    expect(events).toHaveBeenLastCalledWith({ type: 'channel.wire_event', channel_id: 'chn_a', payload: hello })
    const result = { ok: false, command: 'channel.send_wire_frame', error: { code: 'channel_offline' } }
    socket.message({ event_type: 'command.result', channel_id: 'chn_a', payload: result })
    expect(events).toHaveBeenLastCalledWith({ type: 'command.result', channel_id: 'chn_a', payload: result })
    expect(adapter.status).toBe('ws_connected')
    const disconnected = { op: 'ctrl.disconnected', data: { reason: 'transport_closed' } }
    socket.message({ event_type: 'channel.wire_event', channel_id: 'chn_b', payload: disconnected })
    expect(adapter.status).toBe('ws_connected')
    socket.message({ event_type: 'channel.wire_event', channel_id: 'chn_a', payload: disconnected })
    expect(adapter.status).toBe('ready')
    expect(events).toHaveBeenLastCalledWith({ type: 'channel.wire_event', channel_id: 'chn_a', payload: disconnected })
    vi.advanceTimersByTime(60000)
    expect(FakeWebSocket.instances).toHaveLength(1)
    const command = adapter.command({ op: 'channel.status', channel_id: 'chn_a', data: {} })
    expect(socket.sent).toHaveLength(1)
    socket.message({ event_type: 'command.result', channel_id: 'chn_a', payload: {
      request_id: JSON.parse(socket.sent[0]!).request_id, ok: true,
    } })
    await command
    const rejection = { op: 'ctrl.error', data: { code: 'ticket_expired', message: 'Expired channel ticket' } }
    socket.message({ event_type: 'channel.wire_event', channel_id: 'chn_a', payload: rejection })
    expect(adapter.status).toBe('auth_error')
    expect(events).toHaveBeenLastCalledWith({ type: 'channel.wire_event', channel_id: 'chn_a', payload: rejection })
    socket.disconnect()
    expect(adapter.status).toBe('error')
  })

  it('preserves adapter.command op, channel, and wire payload when sending through the daemon', async () => {
    await adapter.start(config)
    latestSocket().open()
    const data = {
      channel_id: 'chn_a', wire_channel: 3, frame_type: 1, flags: 1,
      request_or_stream_id: 17, op: 'rtc.signal', data: { kind: 'offer', sdp: 'v=0' },
      allow_compression: false,
    }
    let completed = false
    const command = adapter.command({ op: 'channel.send_wire_frame', channel_id: 'chn_a', data })
    void command.then(() => { completed = true })
    const sent = JSON.parse(latestSocket().sent[0]!)
    expect(sent).toEqual({
      command: 'channel.send_wire_frame', channel_id: 'chn_a', payload: data,
      request_id: expect.any(String),
    })
    await Promise.resolve()
    expect(completed).toBe(false)
    latestSocket().message({ event_type: 'command.result', channel_id: 'chn_b', payload: { request_id: sent.request_id, ok: true } })
    await Promise.resolve()
    expect(completed).toBe(false)
    latestSocket().message({ event_type: 'command.result', channel_id: 'chn_a', payload: { request_id: sent.request_id, ok: true } })
    await command
    expect(completed).toBe(true)
  })

  it('rejects failed commands, pending commands on disconnect/stop, and missing acknowledgements', async () => {
    await adapter.start(config)
    latestSocket().open()
    const denied = adapter.command({ op: 'channel.send_wire_frame', channel_id: 'chn_a', data: {} })
    const deniedAssertion = expect(denied).rejects.toThrow('Channel is offline')
    const sent = JSON.parse(latestSocket().sent[0]!)
    latestSocket().message({ event_type: 'command.result', channel_id: 'chn_a', payload: {
      request_id: sent.request_id, ok: false, error: { code: 'command_failed', message: 'Channel is offline' },
    } })
    await deniedAssertion

    const disconnected = adapter.command({ op: 'im.send', channel_id: 'chn_a', data: {} })
    const disconnectedAssertion = expect(disconnected).rejects.toThrow('disconnected')
    latestSocket().disconnect()
    await disconnectedAssertion
    vi.advanceTimersByTime(500)
    latestSocket().open()

    const timedOut = adapter.command({ op: 'im.send', channel_id: 'chn_a', data: {} })
    const timeoutAssertion = expect(timedOut).rejects.toThrow('timed out')
    vi.advanceTimersByTime(15000)
    await timeoutAssertion

    const stopped = adapter.command({ op: 'im.send', channel_id: 'chn_a', data: {} })
    const stoppedAssertion = expect(stopped).rejects.toThrow('stopped')
    await adapter.stop()
    await stoppedAssertion
  })

  it('routes work REST to the active channel without duplicating api/v1 and never leaks local credentials to Hub', async () => {
    const calls: Array<{ url: string; token: string | null }> = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), token: new Headers(init?.headers).get('Authorization') })
      return new Response('{}', { status: 200 })
    }))
    await adapter.start(config)
    await adapter.rest.call('WorkViewsQuery', { body: {} })
    await adapter.rest.call('AuthMe')
    await adapter.rest.call('AuthChannelTicket', { body: { channel_id: 'chn_a' } })
    localToken = 'local-b'
    sessionToken = 'session-b'
    await adapter.start({ ...config, channelId: 'chn/b', userId: 'usr_b', token: 'local-b' })
    await adapter.rest.call('WorkViewsQuery', { body: {} })
    await adapter.rest.call('LocalTodayInbox')
    await adapter.rest.call('FriendsList')
    sessionToken = null
    await adapter.rest.call('FriendsList')
    localToken = null
    await adapter.rest.call('WorkViewsQuery', { body: {} })
    expect(calls).toEqual([
      { url: 'http://127.0.0.1:48740/api/v1/channels/chn_a/work/views/query', token: 'Bearer local-a' },
      { url: 'https://hub.test/api/v1/auth/me', token: 'Bearer session-a' },
      { url: 'https://hub.test/api/v1/auth/channel-ticket', token: 'Bearer session-a' },
      { url: 'http://127.0.0.1:48740/api/v1/channels/chn%2Fb/work/views/query', token: 'Bearer local-b' },
      { url: 'http://127.0.0.1:48740/local/v1/today-inbox', token: 'Bearer local-b' },
      { url: 'https://hub.test/api/v1/friends', token: 'Bearer session-b' },
      { url: 'https://hub.test/api/v1/friends', token: null },
      { url: 'http://127.0.0.1:48740/api/v1/channels/chn%2Fb/work/views/query', token: null },
    ])
  })
})
