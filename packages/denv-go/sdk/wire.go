package sdk

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"tinadec.dev/denv/go-sdk/protocol"
)

var (
	zstdDecOnce sync.Once
	zstdDec     *zstd.Decoder
	zstdDecErr  error
)

func getZstdDecoder() (*zstd.Decoder, error) {
	zstdDecOnce.Do(func() {
		maxBytes := uint64(protocol.WireProtocolMaxPayloadBytes)
		zstdDec, zstdDecErr = zstd.NewReader(
			nil,
			zstd.WithDecoderMaxMemory(maxBytes),
			zstd.WithDecoderMaxWindow(maxBytes),
		)
	})
	return zstdDec, zstdDecErr
}

// WireEvent represents an incoming real-time server envelope over /ws/v1.
type WireEvent struct {
	ChannelID uint8           `json:"channel_id"`
	FrameType uint8           `json:"frame_type"`
	Flags     uint16          `json:"flags"`
	ReqID     uint32          `json:"req_id"`
	Op        string          `json:"op"`
	Data      json.RawMessage `json:"data,omitempty"`
}

type wireJSONEnvelope struct {
	Op   string          `json:"op"`
	Data json.RawMessage `json:"data,omitempty"`
}

// EncodeWireControlFrame encodes a payloadless 16-byte binary frame (such as Ping or Pong).
func EncodeWireControlFrame(channelID, frameType uint8, reqID uint32) []byte {
	out := make([]byte, int(protocol.WireProtocolHeaderSize))
	out[0] = uint8(protocol.WireProtocolMagic)
	out[1] = uint8(protocol.WireProtocolVersion)
	out[2] = channelID
	out[3] = frameType
	binary.BigEndian.PutUint16(out[4:6], protocol.WireFlagNone)
	binary.BigEndian.PutUint16(out[6:8], 0)
	binary.BigEndian.PutUint32(out[8:12], reqID)
	binary.BigEndian.PutUint32(out[12:16], 0)
	return out
}

// EncodeWireJSONFrame encodes a JSON envelope into the 16-byte Big-Endian TinadecDenv wire frame.
func EncodeWireJSONFrame(channelID, frameType uint8, reqID uint32, flags uint16, op string, data any) ([]byte, error) {
	var rawData json.RawMessage
	if data != nil {
		encoded, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		rawData = encoded
	}
	payload, err := json.Marshal(wireJSONEnvelope{
		Op:   op,
		Data: rawData,
	})
	if err != nil {
		return nil, err
	}
	if len(payload) > int(protocol.WireProtocolMaxPayloadBytes) {
		return nil, fmt.Errorf("wire payload exceeds %d bytes", protocol.WireProtocolMaxPayloadBytes)
	}
	out := make([]byte, int(protocol.WireProtocolHeaderSize)+len(payload))
	out[0] = uint8(protocol.WireProtocolMagic)
	out[1] = uint8(protocol.WireProtocolVersion)
	out[2] = channelID
	out[3] = frameType
	binary.BigEndian.PutUint16(out[4:6], flags)
	binary.BigEndian.PutUint16(out[6:8], 0)
	binary.BigEndian.PutUint32(out[8:12], reqID)
	binary.BigEndian.PutUint32(out[12:16], uint32(len(payload)))
	copy(out[int(protocol.WireProtocolHeaderSize):], payload)
	return out, nil
}

// DecodeWireFrame decodes a 16-byte Big-Endian multiplexed binary frame (including zstd payloads).
func DecodeWireFrame(raw []byte) (*WireEvent, error) {
	hdrSize := int(protocol.WireProtocolHeaderSize)
	if len(raw) < hdrSize {
		return nil, errors.New("wire frame shorter than 16-byte header")
	}
	if raw[0] != uint8(protocol.WireProtocolMagic) {
		return nil, fmt.Errorf("invalid wire magic 0x%02x", raw[0])
	}
	if raw[1] != uint8(protocol.WireProtocolVersion) {
		return nil, fmt.Errorf("unsupported wire version %d", raw[1])
	}
	chID := raw[2]
	if chID > protocol.WireChannelSignal {
		return nil, fmt.Errorf("invalid wire channel id 0x%02x", chID)
	}
	ft := raw[3]
	if ft < protocol.WireFrameKindJSONEvent || ft > protocol.WireFrameKindPong {
		return nil, fmt.Errorf("invalid wire frame type 0x%02x", ft)
	}
	flags := binary.BigEndian.Uint16(raw[4:6])
	reserved := binary.BigEndian.Uint16(raw[6:8])
	if reserved != 0 {
		return nil, errors.New("non-zero reserved field in wire header")
	}
	reqID := binary.BigEndian.Uint32(raw[8:12])
	payloadLen := binary.BigEndian.Uint32(raw[12:16])
	if payloadLen > protocol.WireProtocolMaxPayloadBytes {
		return nil, errors.New("wire payload exceeds max size")
	}
	if hdrSize+int(payloadLen) != len(raw) {
		return nil, errors.New("wire frame length mismatch")
	}

	ev := &WireEvent{
		ChannelID: chID,
		FrameType: ft,
		Flags:     flags,
		ReqID:     reqID,
	}
	if ft == protocol.WireFrameKindPing {
		ev.Op = "ctrl.ping"
		return ev, nil
	}
	if ft == protocol.WireFrameKindPong {
		ev.Op = "ctrl.pong"
		return ev, nil
	}
	if payloadLen == 0 {
		return ev, nil
	}

	payload := raw[hdrSize:]
	if flags&protocol.WireFlagCompressedZstd != 0 {
		dec, err := getZstdDecoder()
		if err != nil {
			return nil, err
		}
		decompressed, err := dec.DecodeAll(payload, nil)
		if err != nil {
			return nil, err
		}
		if len(decompressed) > int(protocol.WireProtocolMaxPayloadBytes) {
			return nil, errors.New("decompressed wire payload exceeds max size")
		}
		payload = decompressed
	}

	var env wireJSONEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, err
	}
	ev.Op = env.Op
	ev.Data = env.Data
	return ev, nil
}

// WireClient manages a resilient authenticated binary WebSocket connection to /ws/v1.
type WireClient struct {
	client     *Client
	onEvent    func(WireEvent)
	onStatus   func(connected bool)
	subsFn     func() []protocol.ConversationSyncCursor
	reqCounter atomic.Uint32

	mu        sync.Mutex
	cancel    context.CancelFunc
	conn      *websocket.Conn
	connCtx   context.Context
	connScope requestAuth
	writeMu   sync.Mutex
}

// NewWireClient constructs a WebSocket listener bound to client.
func NewWireClient(client *Client, onEvent func(WireEvent), onStatus func(connected bool)) *WireClient {
	return &WireClient{
		client:   client,
		onEvent:  onEvent,
		onStatus: onStatus,
	}
}

// SetSubscriptionsProvider registers a callback returning conversation sync cursors
// to include in ctrl.hello on initial connect and reconnect.
func (w *WireClient) SetSubscriptionsProvider(fn func() []protocol.ConversationSyncCursor) {
	w.mu.Lock()
	w.subsFn = fn
	w.mu.Unlock()
}

// Start reconnects within the current login and channel until Stop or cancellation.
func (w *WireClient) Start(parent context.Context) {
	scope := w.client.authSnapshot()
	ctx, cancel := context.WithCancel(parent)
	w.swapLoop(cancel)
	go func() {
		defer cancel()
		stop := context.AfterFunc(scope.session.ctx, cancel)
		defer stop()
		w.loop(ctx, scope)
	}()
}

// Stop terminates the WebSocket loop cleanly.
func (w *WireClient) Stop() {
	w.swapLoop(nil)
}

func (w *WireClient) swapLoop(cancel context.CancelFunc) {
	w.mu.Lock()
	if stop := w.cancel; stop != nil {
		stop()
	}
	prior := w.conn
	w.cancel, w.conn, w.connCtx, w.connScope = cancel, nil, nil, requestAuth{}
	w.mu.Unlock()
	if prior != nil {
		_ = prior.CloseNow()
	}
}

// SendJSON sends an outbound binary JSON frame on the active WebSocket connection.
func (w *WireClient) SendJSON(ctx context.Context, channelID uint8, op string, data any, expectAck bool) error {
	w.mu.Lock()
	conn, connCtx, scope := w.conn, w.connCtx, w.connScope
	w.mu.Unlock()
	if conn == nil || !w.active(connCtx, scope) {
		return errors.New("wire connection is not active")
	}
	flags := protocol.WireFlagNone
	if expectAck {
		flags = protocol.WireFlagExpectACK
	}
	reqID := w.reqCounter.Add(1)
	raw, err := EncodeWireJSONFrame(channelID, protocol.WireFrameKindJSONEvent, reqID, flags, op, data)
	if err != nil {
		return err
	}
	if !w.active(connCtx, scope) {
		return context.Canceled
	}
	return w.writeBinary(ctx, conn, raw)
}

func (w *WireClient) writeBinary(ctx context.Context, conn *websocket.Conn, raw []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	writeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageBinary, raw)
}

func (w *WireClient) buildWSURL(ticket, channelID string) string {
	base := w.client.BaseURL()
	if base == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	if strings.EqualFold(u.Scheme, "https") {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/ws/v1"
	q := u.Query()
	if strings.TrimSpace(ticket) != "" {
		q.Set("ws_ticket", strings.TrimSpace(ticket))
	}
	if channelID != "" {
		q.Set("channel_id", channelID)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// A loop belongs to the login and channel seen at Start. Refreshing tokens
// keeps that login alive; changing accounts or replacing the loop does not.
func (w *WireClient) active(ctx context.Context, scope requestAuth) bool {
	return ctx.Err() == nil && w.client.current(scope)
}

func (w *WireClient) loop(ctx context.Context, initial requestAuth) {
	backoff := time.Second
	for w.active(ctx, initial) {
		scope := initial
		w.client.mu.RLock()
		scope.tokens = initial.session.tokens
		w.client.mu.RUnlock()
		if scope.tokens.access != "" && w.client.BaseURL() != "" && w.connect(ctx, scope) {
			backoff = time.Second
		}
		if !w.active(ctx, initial) {
			return
		}
		if w.onStatus != nil {
			w.onStatus(false)
		}
		if !sleepOrDone(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

// A refresh changes the session ID, even for the same account. Never pair a
// ticket issued before that rotation with a hello using the new access token.
func (c *Client) ticketLifetime(scope requestAuth) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := scope.session
	if s.ctx.Err() != nil || s.tokens.access != scope.tokens.access || s.tokens.refresh != scope.tokens.refresh {
		return nil
	}
	if s.wireCtx == nil {
		s.wireCtx, s.stopWires = context.WithCancel(s.ctx)
	}
	return s.wireCtx
}

func (w *WireClient) connect(parent context.Context, scope requestAuth) bool {
	tktCtx, tktCancel := context.WithTimeout(parent, 10*time.Second)
	ticket, err := w.client.createWSTicket(tktCtx, &scope)
	tktCancel()
	if err != nil || !w.active(parent, scope) {
		return false
	}
	lifetime := w.client.ticketLifetime(scope)
	if lifetime == nil {
		return false
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()

	headers := http.Header{}
	if scope.channelID != "" {
		headers.Set("X-Channel-Id", scope.channelID)
	}
	// A redirect would send the single-use ticket or the subsequent hello
	// to an endpoint other than the one that authenticated the ticket.
	upgrade := &http.Client{
		Transport:     w.client.httpClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	dialCtx, dialCancel := context.WithTimeout(ctx, 12*time.Second)
	conn, _, err := websocket.Dial(dialCtx, w.buildWSURL(ticket.Ticket, scope.channelID), &websocket.DialOptions{
		HTTPClient: upgrade,
		HTTPHeader: headers,
	})
	dialCancel()
	if err != nil {
		return false
	}
	defer conn.CloseNow()
	conn.SetReadLimit(int64(protocol.WireProtocolMaxPayloadBytes) + int64(protocol.WireProtocolHeaderSize) + 1024)

	w.mu.Lock()
	subsFn := w.subsFn
	w.mu.Unlock()
	if !w.active(ctx, scope) || lifetime.Err() != nil {
		return false
	}
	var subs []protocol.ConversationSyncCursor
	if subsFn != nil {
		subs = subsFn()
	}
	if subs == nil {
		subs = []protocol.ConversationSyncCursor{}
	}
	if !w.active(ctx, scope) || lifetime.Err() != nil {
		return false
	}
	helloReqID := w.reqCounter.Add(1)
	hello, err := EncodeWireJSONFrame(
		protocol.WireChannelCtrl, protocol.WireFrameKindJSONEvent, helloReqID,
		protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
			Token:         scope.tokens.access,
			ClientKind:    protocol.ClientKindMygoDesktop,
			DeviceID:      scope.deviceID,
			DeviceRole:    protocol.DeviceRoleViewer,
			Subscriptions: subs,
		},
	)
	if err != nil || w.writeBinary(ctx, conn, hello) != nil {
		return false
	}

	// Don't publish a writable connection or deliver events until the matching
	// hello ACK arrives. A silent peer must not stall reconnection forever.
	helloCtx, helloCancel := context.WithTimeout(ctx, 12*time.Second)
	defer helloCancel()
	readCtx := helloCtx
	authenticated := false
	defer func() {
		w.mu.Lock()
		if w.conn == conn {
			w.conn, w.connCtx, w.connScope = nil, nil, requestAuth{}
		}
		w.mu.Unlock()
	}()
	for {
		msgType, raw, err := conn.Read(readCtx)
		if err != nil || !w.active(ctx, scope) || lifetime.Err() != nil {
			return authenticated
		}
		if msgType != websocket.MessageBinary {
			continue
		}
		ev, err := DecodeWireFrame(raw)
		if err != nil {
			continue
		}
		if ev.FrameType == protocol.WireFrameKindPing {
			pong := EncodeWireControlFrame(protocol.WireChannelCtrl, protocol.WireFrameKindPong, ev.ReqID)
			if w.writeBinary(ctx, conn, pong) != nil {
				return authenticated
			}
			continue
		}
		if ev.FrameType == protocol.WireFrameKindPong {
			continue
		}
		if authenticated && ev.Op == protocol.WireOpCtrlHelloOk {
			continue
		}
		if !authenticated {
			if ev.ChannelID != protocol.WireChannelCtrl || ev.FrameType != protocol.WireFrameKindACK || ev.ReqID != helloReqID {
				continue
			}
			if ev.Flags&protocol.WireFlagError != 0 || ev.Op != protocol.WireOpCtrlHelloOk {
				return false
			}
			var ack struct {
				ChannelID string `json:"channel_id"`
			}
			if len(ev.Data) != 0 && json.Unmarshal(ev.Data, &ack) != nil {
				return false
			}
			if ack.ChannelID != "" && scope.channelID != "" && ack.ChannelID != scope.channelID {
				return false
			}
			helloCancel()
			readCtx = ctx
			w.mu.Lock()
			if !w.active(ctx, scope) || lifetime.Err() != nil {
				w.mu.Unlock()
				return false
			}
			w.conn, w.connCtx, w.connScope = conn, ctx, scope
			w.mu.Unlock()
			authenticated = true
			go w.ping(ctx, conn)
			if w.onStatus != nil && w.active(ctx, scope) {
				w.onStatus(true)
			}
		}
		if ev.Op != "" && w.onEvent != nil && w.active(ctx, scope) && lifetime.Err() == nil {
			w.onEvent(*ev)
		}
	}
}

func (w *WireClient) ping(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			raw := EncodeWireControlFrame(protocol.WireChannelCtrl, protocol.WireFrameKindPing, w.reqCounter.Add(1))
			if w.writeBinary(ctx, conn, raw) != nil {
				return
			}
		}
	}
}

func sleepOrDone(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func nextBackoff(cur time.Duration) time.Duration {
	return min(cur*2, 15*time.Second)
}
