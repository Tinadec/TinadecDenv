package gateway

import (
	"context"
	"errors"
	"sync"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type streamBroker struct {
	mu               sync.RWMutex
	keyedSubs        map[string]map[uint32]map[*connState]struct{} // execID -> streamID -> conns
	unkeyedSubs      map[string]map[*connState]struct{}            // execID -> conns
	workerStreamExec map[string]map[uint32]string                  // workerDeviceID -> streamID -> execID
	execWorker       map[string]string                             // execID -> workerDeviceID
}

func newStreamBroker() *streamBroker {
	return &streamBroker{
		keyedSubs:        make(map[string]map[uint32]map[*connState]struct{}),
		unkeyedSubs:      make(map[string]map[*connState]struct{}),
		workerStreamExec: make(map[string]map[uint32]string),
		execWorker:       make(map[string]string),
	}
}

func isTerminalExecStatus(st protocol.ExecutionStatus) bool {
	return st == protocol.ExecutionStatusCompleted ||
		st == protocol.ExecutionStatusFailed ||
		st == protocol.ExecutionStatusCancelled
}

func (h *Hub) handleStreamSubscribe(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	var req protocol.StreamSubscribePayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "invalid stream.subscribe payload", err))
		}
		return
	}
	if req.ExecutionID == "" {
		c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "execution_id is required", nil))
		return
	}
	if req.StreamID != nil && *req.StreamID == 0 {
		c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "stream_id must be >= 1", nil))
		return
	}

	_, channelID, userID, _, _, _ := c.snapshotAuth()
	execRec, err := h.cfg.Store.GetTaskExecution(ctx, channelID, req.ExecutionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, ErrNotFound)
			return
		}
		c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, err)
		return
	}

	conv, err := h.cfg.Store.GetConversation(ctx, channelID, execRec.ConversationID, userID)
	if err != nil {
		c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, ErrForbidden)
		return
	}
	canRead, err := h.eval.CanReadConversation(ctx, channelID, userID, conv)
	if err != nil || !canRead {
		c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, ErrForbidden)
		return
	}

	b := h.streams
	b.mu.Lock()
	if req.StreamID != nil {
		sid := *req.StreamID
		checkedExecID := ""
		for {
			m := b.workerStreamExec[execRec.WorkerDeviceID]
			if m == nil {
				break
			}
			existingExecID, ok := m[sid]
			if !ok || existingExecID == execRec.ID || existingExecID == checkedExecID {
				break
			}
			// Allow rebinding only if existing execution is terminal; release b.mu across Store I/O.
			b.mu.Unlock()
			other, gErr := h.cfg.Store.GetTaskExecution(ctx, channelID, existingExecID)
			b.mu.Lock()
			if ctx.Err() != nil || c.closing.Load() {
				b.mu.Unlock()
				return
			}
			if gErr == nil && !isTerminalExecStatus(other.Status) {
				if curMap := b.workerStreamExec[execRec.WorkerDeviceID]; curMap != nil && curMap[sid] == existingExecID {
					b.mu.Unlock()
					c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(409, "conflict", "stream_id already bound to another active execution", nil))
					return
				}
				continue
			}
			checkedExecID = existingExecID
		}
		if b.workerStreamExec[execRec.WorkerDeviceID] == nil {
			b.workerStreamExec[execRec.WorkerDeviceID] = make(map[uint32]string)
		}
		b.workerStreamExec[execRec.WorkerDeviceID][sid] = execRec.ID

		if b.keyedSubs[execRec.ID] == nil {
			b.keyedSubs[execRec.ID] = make(map[uint32]map[*connState]struct{})
		}
		if b.keyedSubs[execRec.ID][sid] == nil {
			b.keyedSubs[execRec.ID][sid] = make(map[*connState]struct{})
		}
		b.keyedSubs[execRec.ID][sid][c] = struct{}{}
	} else {
		if b.unkeyedSubs[execRec.ID] == nil {
			b.unkeyedSubs[execRec.ID] = make(map[*connState]struct{})
		}
		b.unkeyedSubs[execRec.ID][c] = struct{}{}
	}
	b.execWorker[execRec.ID] = execRec.WorkerDeviceID
	b.mu.Unlock()

	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(protocol.WireChannelStream, frame.ReqID, protocol.WireOpStreamSubscribe, map[string]any{
			"subscribed":   true,
			"execution_id": execRec.ID,
			"stream_id":    req.StreamID,
		})
	}
}

func (h *Hub) handleStreamUnsubscribe(c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	var req protocol.StreamUnsubscribePayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "invalid stream.unsubscribe payload", err))
		}
		return
	}
	if req.ExecutionID == "" {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "execution_id is required", nil))
		}
		return
	}

	b := h.streams
	b.mu.Lock()
	b.detachConnFromExecLocked(c, req.ExecutionID)
	b.mu.Unlock()

	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(protocol.WireChannelStream, frame.ReqID, protocol.WireOpStreamUnsubscribe, map[string]any{
			"unsubscribed": true,
			"execution_id": req.ExecutionID,
		})
	}
}

func (h *Hub) handleStreamDelta(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	if !h.isAuthorizedWorkerConn(ctx, c) {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, ErrForbidden)
		}
		return
	}
	var req protocol.StreamDeltaPayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "invalid stream.delta payload", err))
		}
		return
	}
	if req.ExecutionID == "" || !req.Kind.Valid() {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "execution_id and valid kind are required", nil))
		}
		return
	}
	_, channelID, _, deviceID, _, _ := c.snapshotAuth()
	execRec, err := h.cfg.Store.GetTaskExecution(ctx, channelID, req.ExecutionID)
	if err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, ErrNotFound)
		}
		return
	}
	if execRec.WorkerDeviceID != deviceID {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, ErrForbidden)
		}
		return
	}

	encoded, err := protocol.EncodeJSONFrame(protocol.WireChannelStream, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpStreamDelta, req, true)
	if err != nil {
		return
	}

	targets := h.streams.subscribersForExec(req.ExecutionID)
	for _, sub := range targets {
		sub.enqueue(encoded)
	}
	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(protocol.WireChannelStream, frame.ReqID, protocol.WireOpStreamDelta, map[string]any{"forwarded": len(targets)})
	}
}

func (h *Hub) handleStreamBinaryChunk(ctx context.Context, c *connState, frame protocol.Frame) {
	if !h.isAuthorizedWorkerConn(ctx, c) {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, ErrForbidden)
		}
		return
	}
	_, _, _, deviceID, _, _ := c.snapshotAuth()

	raw, err := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelStream,
		FrameType: protocol.WireFrameKindBinaryChunk,
		Flags:     frame.Flags &^ protocol.WireFlagCompressedZstd &^ protocol.WireFlagExpectACK,
		ReqID:     frame.ReqID,
		Payload:   frame.Payload,
	})
	if err != nil {
		return
	}

	targets := h.streams.subscribersForBinaryChunk(deviceID, frame.ReqID)
	for _, sub := range targets {
		sub.enqueue(raw)
	}
}

func (b *streamBroker) subscribersForExec(execID string) []*connState {
	b.mu.RLock()
	defer b.mu.RUnlock()
	seen := make(map[*connState]struct{})
	var out []*connState
	if keyed, ok := b.keyedSubs[execID]; ok {
		for _, conns := range keyed {
			for c := range conns {
				if _, dup := seen[c]; !dup {
					seen[c] = struct{}{}
					out = append(out, c)
				}
			}
		}
	}
	if unkeyed, ok := b.unkeyedSubs[execID]; ok {
		for c := range unkeyed {
			if _, dup := seen[c]; !dup {
				seen[c] = struct{}{}
				out = append(out, c)
			}
		}
	}
	return out
}

func (b *streamBroker) subscribersForBinaryChunk(workerDeviceID string, streamID uint32) []*connState {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if streamID != 0 {
		m := b.workerStreamExec[workerDeviceID]
		if m == nil {
			return nil
		}
		execID, ok := m[streamID]
		if !ok {
			return nil
		}
		conns := b.keyedSubs[execID][streamID]
		out := make([]*connState, 0, len(conns))
		for c := range conns {
			out = append(out, c)
		}
		return out
	}

	// Unkeyed BINARY_CHUNK (ReqID == 0): route ONLY when worker has exactly 1 active execution with unkeyed subscribers.
	var matchedExecID string
	matchCount := 0
	for execID, conns := range b.unkeyedSubs {
		if len(conns) == 0 {
			continue
		}
		if b.execWorker[execID] == workerDeviceID {
			matchedExecID = execID
			matchCount++
			if matchCount > 1 {
				return nil
			}
		}
	}
	if matchCount != 1 {
		return nil
	}
	conns := b.unkeyedSubs[matchedExecID]
	out := make([]*connState, 0, len(conns))
	for c := range conns {
		out = append(out, c)
	}
	return out
}

func (b *streamBroker) closeExecution(execID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	workerDevID := b.execWorker[execID]
	if keyed, ok := b.keyedSubs[execID]; ok {
		if workerDevID != "" && b.workerStreamExec[workerDevID] != nil {
			for sid := range keyed {
				if b.workerStreamExec[workerDevID][sid] == execID {
					delete(b.workerStreamExec[workerDevID], sid)
				}
			}
		}
		delete(b.keyedSubs, execID)
	}
	delete(b.unkeyedSubs, execID)
	delete(b.execWorker, execID)
}

func (b *streamBroker) removeConn(c *connState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var execIDs []string
	for execID := range b.keyedSubs {
		execIDs = append(execIDs, execID)
	}
	for execID := range b.unkeyedSubs {
		execIDs = append(execIDs, execID)
	}
	for _, execID := range execIDs {
		b.detachConnFromExecLocked(c, execID)
	}
}

func (b *streamBroker) detachConnFromExecLocked(c *connState, execID string) {
	workerDevID := b.execWorker[execID]
	if keyed, ok := b.keyedSubs[execID]; ok {
		for sid, conns := range keyed {
			delete(conns, c)
			if len(conns) == 0 {
				delete(keyed, sid)
				if workerDevID != "" && b.workerStreamExec[workerDevID] != nil && b.workerStreamExec[workerDevID][sid] == execID {
					delete(b.workerStreamExec[workerDevID], sid)
				}
			}
		}
		if len(keyed) == 0 {
			delete(b.keyedSubs, execID)
		}
	}
	if unkeyed, ok := b.unkeyedSubs[execID]; ok {
		delete(unkeyed, c)
		if len(unkeyed) == 0 {
			delete(b.unkeyedSubs, execID)
		}
	}
	if _, hasKeyed := b.keyedSubs[execID]; !hasKeyed {
		if _, hasUnkeyed := b.unkeyedSubs[execID]; !hasUnkeyed {
			delete(b.execWorker, execID)
		}
	}
}
