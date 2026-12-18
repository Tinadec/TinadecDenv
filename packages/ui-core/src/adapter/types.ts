import type { MessageKind } from '../generated/contracts.gen'
import type { RestClient } from './rest'

export type AdapterKind = 'pwa-wasm' | 'desktop-daemon' | 'seed'

/** Worker / daemon pushed event, plus the transport's own control messages. */
export interface AdapterEvent {
  type: string
  [key: string]: unknown
}

export type AdapterEventHandler = (event: AdapterEvent) => void

export type AdapterStatus =
  | 'idle'
  | 'booting'
  | 'ready'
  | 'ws_connected'
  | 'missing_framework'
  | 'auth_error'
  | 'error'

export interface AdapterStartConfig {
  userId: string
  deviceId: string
  channelId: string
  /** Empty string keeps the transport offline; the outbox still accepts sends. */
  wsUrl: string
  token: string
  baseUrl?: string
}

export interface SendImRequest {
  channel_id: string
  conversation_id: string
  client_msg_id: string
  kind: MessageKind
  body_text: string
  force_offline?: boolean
}

export interface AdapterCommand {
  op: string
  channel_id: string
  data: unknown
}

export interface IDenvClientAdapter {
  readonly kind: AdapterKind
  readonly rest: RestClient
  readonly status: AdapterStatus
  readonly errors: ReadonlyArray<{ code: string; message: string }>

  start(config: AdapterStartConfig): Promise<void>
  stop(): Promise<void>
  onEvent(handler: AdapterEventHandler): () => void
  onStatus(handler: (status: AdapterStatus) => void): () => void

  /**
   * Messages have no REST route — API_ROUTE_SPECS only exposes a GET for
   * conversation messages — so a send always travels the wire channel.
   */
  sendIm(request: SendImRequest): Promise<void>
  command(command: AdapterCommand): Promise<unknown>
}
