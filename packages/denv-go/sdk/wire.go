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
	ft := raw[3]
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

	mu      sync.Mutex
	cancel  context.CancelFunc
	conn    *websocket.Conn
	writeMu sync.Mutex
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

// Start begins the background reconnect loop until Stop is called or parent ctx ends.
func (w *WireClient) Start(parent context.Context) {
	w.Stop()
	ctx, cancel := context.WithCancel(parent)
	w.mu.Lock()
	w.cancel = cancel
	w.mu.Unlock()
	go w.loop(ctx)
}

// Stop terminates the WebSocket loop cleanly.
func (w *WireClient) Stop() {
	w.mu.Lock()
	cancel := w.cancel
	w.cancel = nil
	conn := w.conn
	w.conn = nil
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "stop")
	}
}

// SendJSON sends an outbound binary JSON frame on the active WebSocket connection.
func (w *WireClient) SendJSON(ctx context.Context, channelID uint8, op string, data any, expectAck bool) error {
	w.mu.Lock()
	conn := w.conn
	w.mu.Unlock()
	if conn == nil {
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
	return w.writeBinary(ctx, conn, raw)
}

func (w *WireClient) writeBinary(ctx context.Context, conn *websocket.Conn, raw []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	writeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageBinary, raw)
}

func (w *WireClient) buildWSURL(ticket string) string {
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
	if cid := w.client.ChannelID(); cid != "" {
		q.Set("channel_id", cid)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (w *WireClient) loop(ctx context.Context) {
	backoff := 1 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if w.client.BaseURL() == "" || w.client.AccessToken() == "" {
			w.notifyStatus(false)
			if !sleepOrDone(ctx, 2*time.Second) {
				return
			}
			continue
		}

		// Step 1: Request single-use ws_ticket via POST /api/v1/ws/ticket
		tktCtx, tktCancel := context.WithTimeout(ctx, 10*time.Second)
		tktResp, err := w.client.CreateWSTicket(tktCtx)
		tktCancel()
		if err != nil || tktResp == nil || tktResp.Ticket == "" {
			w.notifyStatus(false)
			if !sleepOrDone(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		wsURL := w.buildWSURL(tktResp.Ticket)
		if wsURL == "" {
			w.notifyStatus(false)
			if !sleepOrDone(ctx, backoff) {
				return
			}
			continue
		}

		headers := http.Header{}
		if cid := w.client.ChannelID(); cid != "" {
			headers.Set("X-Channel-Id", cid)
		}

		dialCtx, dialCancel := context.WithTimeout(ctx, 12*time.Second)
		conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
			HTTPHeader: headers,
		})
		dialCancel()
		if err != nil {
			w.notifyStatus(false)
			if !sleepOrDone(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		conn.SetReadLimit(int64(protocol.WireProtocolMaxPayloadBytes) + int64(protocol.WireProtocolHeaderSize) + 1024)

		// Step 2: Send mandatory binary ctrl.hello handshake frame
		w.mu.Lock()
		subsFn := w.subsFn
		w.mu.Unlock()
		var subs []protocol.ConversationSyncCursor
		if subsFn != nil {
			subs = subsFn()
		}
		if subs == nil {
			subs = []protocol.ConversationSyncCursor{}
		}

		helloReqID := w.reqCounter.Add(1)
		helloBytes, err := EncodeWireJSONFrame(
			protocol.WireChannelCtrl,
			protocol.WireFrameKindJSONEvent,
			helloReqID,
			protocol.WireFlagExpectACK,
			protocol.WireOpCtrlHello,
			protocol.CtrlHelloPayload{
				Token:         w.client.AccessToken(),
				ClientKind:    protocol.ClientKindDesktopAot,
				DeviceID:      w.client.DeviceID(),
				DeviceRole:    protocol.DeviceRoleViewer,
				Subscriptions: subs,
				ExecCursor:    0,
			},
		)
		if err != nil || w.writeBinary(ctx, conn, helloBytes) != nil {
			_ = conn.Close(websocket.StatusInternalError, "hello_write_failed")
			w.notifyStatus(false)
			if !sleepOrDone(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		w.mu.Lock()
		w.conn = conn
		w.mu.Unlock()

		// Start keepalive ping loop for this connection
		pingCtx, pingCancel := context.WithCancel(ctx)
		go func(c *websocket.Conn) {
			ticker := time.NewTicker(20 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-pingCtx.Done():
					return
				case <-ticker.C:
					pingRaw := EncodeWireControlFrame(protocol.WireChannelCtrl, protocol.WireFrameKindPing, w.reqCounter.Add(1))
					_ = w.writeBinary(pingCtx, c, pingRaw)
				}
			}
		}(conn)

		authenticated := false
		for {
			msgType, raw, err := conn.Read(ctx)
			if err != nil {
				break
			}
			if msgType != websocket.MessageBinary {
				continue
			}
			ev, err := DecodeWireFrame(raw)
			if err != nil || ev == nil {
				continue
			}
			if ev.FrameType == protocol.WireFrameKindPing {
				pongRaw := EncodeWireControlFrame(protocol.WireChannelCtrl, protocol.WireFrameKindPong, ev.ReqID)
				_ = w.writeBinary(ctx, conn, pongRaw)
				continue
			}
			if ev.FrameType == protocol.WireFrameKindPong {
				continue
			}
			if ev.Op == protocol.WireOpCtrlHelloOk && !authenticated {
				authenticated = true
				backoff = 1 * time.Second
				w.notifyStatus(true)
			}
			if ev.Op != "" && w.onEvent != nil {
				w.onEvent(*ev)
			}
		}

		pingCancel()
		w.mu.Lock()
		if w.conn == conn {
			w.conn = nil
		}
		w.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "reconnect")
		w.notifyStatus(false)

		if !sleepOrDone(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

func (w *WireClient) notifyStatus(connected bool) {
	if w.onStatus != nil {
		w.onStatus(connected)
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
	if cur < 15*time.Second {
		return cur * 2
	}
	return 15 * time.Second
}
