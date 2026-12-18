import type { ExecApprovalDecidedPayload } from '@denv/ui-core/generated/contracts.gen'
import { adapter } from './client'
import { recordError } from './probe'

/** TinadecDenv.Contracts.Generated.WireChannel.Exec */
const WIRE_CHANNEL_EXEC = 0x02
/** TinadecDenv.Contracts.Generated.WireFrameKind.JsonEvent */
const FRAME_KIND_JSON_EVENT = 0x01
/** TinadecDenv.Contracts.Generated.WireFlag.ExpectAck */
const FLAG_EXPECT_ACK = 0x0001

let requestSeq = 0

export function newIdempotencyKey(): string {
  return `apr_dec_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`
}

/**
 * Approval decisions have no REST route in API_ROUTE_SPECS; the gateway handles
 * them on the exec wire channel, so the frame goes out through the worker's
 * channel.send_wire_frame command.
 */
export async function decideApproval(
  channelId: string,
  payload: ExecApprovalDecidedPayload,
): Promise<void> {
  requestSeq += 1
  try {
    await adapter.command({
      op: 'channel.send_wire_frame',
      channel_id: channelId,
      data: {
        channel_id: channelId,
        wire_channel: WIRE_CHANNEL_EXEC,
        frame_type: FRAME_KIND_JSON_EVENT,
        flags: FLAG_EXPECT_ACK,
        request_or_stream_id: requestSeq,
        op: 'exec.approval_decided',
        data: payload,
      },
    })
  } catch (err: unknown) {
    recordError('approval_decide_failed', err instanceof Error ? err.message : String(err))
    throw err
  }
}
