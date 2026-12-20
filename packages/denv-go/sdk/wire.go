package sdk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// WireEvent represents an incoming real-time server envelope over /api/v1/ws.
type WireEvent struct {
	Channel string          `json:"ch"`
	Op      string          `json:"op"`
	Data    json.RawMessage `json:"d,omitempty"`
}

// WireClient manages a resilient background WebSocket connection to TinadecDenv.
type WireClient struct {
	client   *Client
	onEvent  func(WireEvent)
	onStatus func(connected bool)

	mu     sync.Mutex
	cancel context.CancelFunc
}

// NewWireClient constructs a WebSocket listener bound to client.
func NewWireClient(client *Client, onEvent func(WireEvent), onStatus func(connected bool)) *WireClient {
	return &WireClient{
		client:   client,
		onEvent:  onEvent,
		onStatus: onStatus,
	}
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
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (w *WireClient) buildWSURL() string {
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
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/ws"
	q := u.Query()
	if tok := w.client.AccessToken(); tok != "" {
		q.Set("token", tok)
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
		wsURL := w.buildWSURL()
		if wsURL == "" || w.client.AccessToken() == "" {
			w.notifyStatus(false)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}

		headers := http.Header{}
		if tok := w.client.AccessToken(); tok != "" {
			headers.Set("Authorization", "Bearer "+tok)
		}
		if cid := w.client.ChannelID(); cid != "" {
			headers.Set("X-Channel-Id", cid)
		}

		dialCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
			HTTPHeader: headers,
		})
		cancel()
		if err != nil {
			w.notifyStatus(false)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 15*time.Second {
					backoff *= 2
				}
				continue
			}
		}

		backoff = 1 * time.Second
		w.notifyStatus(true)

		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				_ = conn.Close(websocket.StatusNormalClosure, "reconnect")
				w.notifyStatus(false)
				break
			}
			var ev WireEvent
			if json.Unmarshal(raw, &ev) == nil && (ev.Channel != "" || ev.Op != "") && w.onEvent != nil {
				w.onEvent(ev)
			}
		}
	}
}

func (w *WireClient) notifyStatus(connected bool) {
	if w.onStatus != nil {
		w.onStatus(connected)
	}
}
