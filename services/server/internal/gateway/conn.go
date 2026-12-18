package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
)

const (
	defaultWriteTimeout = 10 * time.Second
	outboundQueueCap    = 256
)

var errBadWireFrame = errors.New("gateway: malformed wire frame")

type writeItem struct {
	raw         []byte
	closeCode   *websocket.StatusCode
	closeReason string
}

type connState struct {
	id         string
	hub        *Hub
	ws         *websocket.Conn
	ctx        context.Context
	cancel     context.CancelFunc
	writeCh    chan writeItem
	writerDone chan struct{}

	closeOnce  sync.Once
	closing    atomic.Bool
	closedDone chan struct{}

	mu                  sync.RWMutex
	authenticated       bool
	userID              string
	userSummary         protocol.UserSummaryDto
	channelID           string
	deviceID            string
	tokenDeviceID       string
	sessionID           string
	sessionVersion      int
	ticketInfo          *WSTicketInfo
	effectiveDeviceRole protocol.DeviceRole
	baseRole            protocol.BaseRole
	focusedConvID       string
	presenceStatus      protocol.PresenceStatus
	statusText          *string
	replayMu            sync.Mutex
	priming             bool
	liveDuringReplay    [][]byte
}

func newConnState(parentCtx context.Context, hub *Hub, ws *websocket.Conn) *connState {
	ctx, cancel := context.WithCancel(parentCtx)
	return &connState{
		id:             protocol.NewID("wsc_"),
		hub:            hub,
		ws:             ws,
		ctx:            ctx,
		cancel:         cancel,
		writeCh:        make(chan writeItem, outboundQueueCap),
		writerDone:     make(chan struct{}),
		closedDone:     make(chan struct{}),
		presenceStatus: protocol.PresenceStatusOnline,
	}
}

func (c *connState) snapshotAuth() (authd bool, channelID, userID, deviceID string, devRole protocol.DeviceRole, baseRole protocol.BaseRole) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.authenticated, c.channelID, c.userID, c.deviceID, c.effectiveDeviceRole, c.baseRole
}

func (c *connState) snapshotSession() (authd bool, channelID, userID, deviceID, tokenDeviceID, sessionID string, sessionVersion int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.authenticated, c.channelID, c.userID, c.deviceID, c.tokenDeviceID, c.sessionID, c.sessionVersion
}

func (c *connState) getTicketInfo() *WSTicketInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ticketInfo == nil {
		return nil
	}
	cp := *c.ticketInfo
	return &cp
}

func (c *connState) isAuthenticated() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.authenticated
}

func (c *connState) getFocusedConvID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.focusedConvID
}

func (c *connState) setFocusedConvID(convID string) {
	c.mu.Lock()
	c.focusedConvID = convID
	c.mu.Unlock()
}

func (c *connState) setPresence(st protocol.PresenceStatus, text *string) {
	c.mu.Lock()
	c.presenceStatus = st
	c.statusText = text
	c.mu.Unlock()
}

func (c *connState) writerLoop() {
	defer close(c.writerDone)
	for {
		select {
		case <-c.ctx.Done():
			return
		case item, ok := <-c.writeCh:
			if !ok {
				return
			}
			if item.closeCode != nil {
				_ = c.ws.Close(*item.closeCode, clampCloseReason(item.closeReason))
				c.cancel()
				return
			}
			wctx, cancel := context.WithTimeout(c.ctx, defaultWriteTimeout)
			err := c.ws.Write(wctx, websocket.MessageBinary, item.raw)
			cancel()
			if err != nil {
				c.closeImmediate(websocket.StatusNormalClosure, "write failed")
				return
			}
		}
	}
}

func (c *connState) enqueue(raw []byte) bool {
	c.replayMu.Lock()
	defer c.replayMu.Unlock()
	if c.priming {
		if len(c.liveDuringReplay) >= outboundQueueCap {
			c.closeAsync(websocket.StatusPolicyViolation, "slow consumer")
			return false
		}
		c.liveDuringReplay = append(c.liveDuringReplay, raw)
		return true
	}
	return c.enqueueNow(raw)
}

func (c *connState) enqueueReplay(raw []byte) bool {
	select {
	case c.writeCh <- writeItem{raw: raw}:
		return true
	case <-c.ctx.Done():
		return false
	}
}

func (c *connState) enqueueNow(raw []byte) bool {
	if len(raw) == 0 || c.closing.Load() {
		return false
	}
	select {
	case <-c.ctx.Done():
		return false
	default:
	}
	select {
	case c.writeCh <- writeItem{raw: raw}:
		return true
	case <-c.ctx.Done():
		return false
	default:
		// Slow consumer: drop & disconnect asynchronously rather than blocking broadcast loops.
		c.closeAsync(websocket.StatusPolicyViolation, "slow consumer")
		return false
	}
}

func (c *connState) sendJSONFrame(channelID, frameType uint8, reqID uint32, flags uint16, op string, data any) bool {
	raw, err := protocol.EncodeJSONFrame(channelID, frameType, reqID, flags, op, data, true)
	if err != nil {
		return false
	}
	return c.enqueue(raw)
}

func (c *connState) sendAck(channelID uint8, reqID uint32, op string, data any) bool {
	return c.sendJSONFrame(channelID, protocol.WireFrameKindACK, reqID, protocol.WireFlagNone, op, data)
}

func (c *connState) sendErrorAck(channelID uint8, reqID uint32, err error) bool {
	pd := toProblemDetails(err, protocol.NewID(protocol.IdPrefixRequest))
	return c.sendJSONFrame(channelID, protocol.WireFrameKindACK, reqID, protocol.WireFlagError, protocol.WireOpCtrlError, pd)
}

func (c *connState) sendBinaryFrame(channelID, frameType uint8, reqID uint32, flags uint16, payload []byte) bool {
	raw, err := protocol.EncodeFrame(protocol.Frame{
		ChannelID: channelID,
		FrameType: frameType,
		Flags:     flags,
		ReqID:     reqID,
		Payload:   payload,
	})
	if err != nil {
		return false
	}
	return c.enqueue(raw)
}

func clampCloseReason(reason string) string {
	const maxReasonBytes = 123
	if len(reason) <= maxReasonBytes {
		return reason
	}
	b := []byte(reason)[:maxReasonBytes]
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}

func (c *connState) finishClose(code websocket.StatusCode, reason string) {
	_ = c.ws.Close(code, clampCloseReason(reason))
	c.cancel()
	close(c.closedDone)
}

func (c *connState) closeWithStatus(code websocket.StatusCode, reason string) {
	reason = clampCloseReason(reason)
	c.closing.Store(true)
	c.closeOnce.Do(func() {
		defer close(c.closedDone)
		enqueued := false
		select {
		case <-c.writerDone:
		case c.writeCh <- writeItem{closeCode: &code, closeReason: reason}:
			enqueued = true
		default:
		}
		if enqueued {
			select {
			case <-c.writerDone:
			case <-time.After(500 * time.Millisecond):
			}
		}
		_ = c.ws.Close(code, reason)
		c.cancel()
	})
}

func (c *connState) closeImmediate(code websocket.StatusCode, reason string) {
	c.closing.Store(true)
	c.closeOnce.Do(func() {
		c.finishClose(code, reason)
	})
}

func (c *connState) closeAsync(code websocket.StatusCode, reason string) {
	c.closing.Store(true)
	c.closeOnce.Do(func() {
		go c.finishClose(code, reason)
	})
}

func (c *connState) closeIfUnauthenticated(code websocket.StatusCode, reason string) {
	c.mu.Lock()
	if c.authenticated {
		c.mu.Unlock()
		return
	}
	c.closing.Store(true)
	c.mu.Unlock()
	c.closeImmediate(code, reason)
}

func (c *connState) waitClosed() {
	<-c.closedDone
	<-c.writerDone
}

// readWireFrame reads one WebSocket binary message using Conn.Reader, validating the 16-byte
// header BEFORE allocating the payload slice so >4 MiB or malformed headers disconnect immediately.
func readWireFrame(ctx context.Context, ws *websocket.Conn) (protocol.Frame, error) {
	msgType, r, err := ws.Reader(ctx)
	if err != nil {
		return protocol.Frame{}, err
	}
	if msgType != websocket.MessageBinary {
		return protocol.Frame{}, fmt.Errorf("%w: non-binary websocket message", errBadWireFrame)
	}

	var hdr [protocol.WireProtocolHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return protocol.Frame{}, fmt.Errorf("%w: short header: %v", errBadWireFrame, err)
	}

	magic := hdr[0]
	version := hdr[1]
	channelID := hdr[2]
	frameType := hdr[3]
	flags := binary.BigEndian.Uint16(hdr[4:6])
	payloadLen := binary.BigEndian.Uint32(hdr[12:16])

	if magic != uint8(protocol.WireProtocolMagic) {
		return protocol.Frame{}, fmt.Errorf("%w: invalid magic 0x%02x", errBadWireFrame, magic)
	}
	if version != uint8(protocol.WireProtocolVersion) {
		return protocol.Frame{}, fmt.Errorf("%w: unsupported version 0x%02x", errBadWireFrame, version)
	}
	if !protocol.ValidChannel(channelID) {
		return protocol.Frame{}, fmt.Errorf("%w: invalid channel 0x%02x", errBadWireFrame, channelID)
	}
	if !protocol.ValidFrameType(frameType) {
		return protocol.Frame{}, fmt.Errorf("%w: invalid frame type 0x%02x", errBadWireFrame, frameType)
	}
	if payloadLen > protocol.WireProtocolMaxPayloadBytes {
		return protocol.Frame{}, fmt.Errorf("%w: payload length %d exceeds 4 MiB", errBadWireFrame, payloadLen)
	}
	if (flags&protocol.WireFlagCompressedZstd) != 0 && payloadLen < 4 {
		return protocol.Frame{}, fmt.Errorf("%w: compressed zstd frame shorter than 4 bytes", errBadWireFrame)
	}

	raw := make([]byte, int(protocol.WireProtocolHeaderSize)+int(payloadLen))
	copy(raw[:protocol.WireProtocolHeaderSize], hdr[:])
	if payloadLen > 0 {
		if _, err := io.ReadFull(r, raw[protocol.WireProtocolHeaderSize:]); err != nil {
			return protocol.Frame{}, fmt.Errorf("%w: truncated payload: %v", errBadWireFrame, err)
		}
	}

	var extra [1]byte
	n, extraErr := r.Read(extra[:])
	if n > 0 || (extraErr != nil && !errors.Is(extraErr, io.EOF)) {
		return protocol.Frame{}, fmt.Errorf("%w: trailing bytes", errBadWireFrame)
	}

	frame, err := protocol.DecodeFrame(raw)
	if err != nil {
		return protocol.Frame{}, fmt.Errorf("%w: %v", errBadWireFrame, err)
	}
	return frame, nil
}
