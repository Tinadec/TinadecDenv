package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"tinadec.dev/denv/go-sdk/protocol"
)

// Keep one old response in flight until the first caller has seen the result.
// A mutex that only compares access tokens misses both the failed exchange and
// a server that rotated just the refresh token.
func TestLateUnauthorizedSharesRotation(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			started := make(chan struct{})
			release := make(chan struct{})
			var rotations, uploads, tickets, persisted atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/attachments/upload":
					data, err := io.ReadAll(r.Body)
					if err != nil || string(data) != "payload" || r.Header.Get("X-Channel-Id") != "chn_A" || r.Header.Get("Authorization") != "Bearer access" {
						t.Errorf("wrong upload replay: body=%q err=%v headers=%v", data, err, r.Header)
					}
					if uploads.Add(1) == 1 {
						close(started)
						select {
						case <-release:
						case <-ctx.Done():
						}
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					io.WriteString(w, `{"id":"att_ok"}`)
				case "/api/v1/ws/ticket":
					if r.Header.Get("X-Channel-Id") != "chn_B" || r.Header.Get("Authorization") != "Bearer access" {
						t.Errorf("wrong ticket headers: %v", r.Header)
					}
					if tickets.Add(1) == 1 {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					io.WriteString(w, `{"ticket":"ws_B"}`)
				case "/api/v1/auth/refresh":
					rotations.Add(1)
					var req protocol.RefreshRequest
					if json.NewDecoder(r.Body).Decode(&req) != nil || req.RefreshToken != "r1" || req.DeviceID != "dev_1" || r.Header.Get("X-Channel-Id") != "" || r.Header.Get("Authorization") != "" {
						t.Errorf("wrong refresh request: %+v headers=%v", req, r.Header)
					}
					if fail {
						w.WriteHeader(http.StatusServiceUnavailable)
						io.WriteString(w, `{"code":"temporarily_unavailable"}`)
						return
					}
					io.WriteString(w, `{"access_token":"access","refresh_token":"r2"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			defer cancel()
			owner := NewClient(srv.URL)
			owner.SetDeviceID("dev_1")
			owner.SetAuth("access", "r1", "")
			owner.OnRefresh(func() { persisted.Add(1) })
			a, b := owner.ForChannel("chn_A"), owner.ForChannel("chn_B")
			result := make(chan error, 1)
			go func() {
				att, err := a.UploadAttachment(ctx, "cnv_A", "a.txt", "text/plain", strings.NewReader("payload"), 7)
				if err == nil && att.ID != "att_ok" {
					err = errors.New("missing attachment")
				}
				result <- err
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			ticket, ticketErr := b.CreateWSTicket(ctx)
			close(release)
			uploadErr := <-result
			if rotations.Load() != 1 {
				t.Fatalf("refresh token used %d times", rotations.Load())
			}
			if fail {
				for _, err := range []error{ticketErr, uploadErr} {
					var apiErr *APIError
					if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusServiceUnavailable {
						t.Fatalf("expected original refresh failure, got %v", err)
					}
				}
				if persisted.Load() != 0 || owner.RefreshToken() != "r1" || uploads.Load() != 1 || tickets.Load() != 1 {
					t.Fatal("failed rotation changed credentials or replayed a request")
				}
				return
			}
			if ticketErr != nil || ticket.Ticket != "ws_B" || uploadErr != nil || a.RefreshToken() != "r2" || b.RefreshToken() != "r2" || persisted.Load() != 1 {
				t.Fatalf("rotation not shared: ticket=%+v err=%v upload=%v persisted=%d", ticket, ticketErr, uploadErr, persisted.Load())
			}
		})
	}
}

func TestCancelledWorkspaceDoesNotDiscardLoginRotation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	rotating, release, persisted := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			close(rotating)
			select {
			case <-release:
			case <-ctx.Done():
			}
			io.WriteString(w, `{"access_token":"next","refresh_token":"r2"}`)
			return
		}
		if r.Header.Get("X-Channel-Id") == "chn_A" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer next" || r.Header.Get("X-Channel-Id") != "chn_B" {
			t.Errorf("B did not receive the rotated login: %v", r.Header)
		}
		io.WriteString(w, `{"channel_id":"chn_B"}`)
	}))
	defer srv.Close()
	defer cancel()
	owner := NewClient(srv.URL)
	owner.SetAuth("old", "r1", "")
	owner.OnRefresh(func() { persisted <- struct{}{} })
	a, b := owner.ForChannel("chn_A"), owner.ForChannel("chn_B")
	workspace, leave := context.WithCancel(ctx)
	defer leave()
	result := make(chan error, 1)
	go func() {
		_, err := a.GetMe(workspace)
		result <- err
	}()
	select {
	case <-rotating:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	leave()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("workspace request did not cancel independently: %v", err)
	}
	close(release)
	select {
	case <-persisted:
	case <-ctx.Done():
		t.Fatal("server consumed the token, but the rotated pair was lost")
	}
	if me, err := b.GetMe(ctx); err != nil || me.ChannelID != "chn_B" || b.RefreshToken() != "r2" {
		t.Fatalf("remaining workspace not usable: %+v %v", me, err)
	}
}

func TestReplacingLoginInvalidatesOldViewsAndLateResponses(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 {
			t.Errorf("old view contacted server after login replacement: %s %v", r.URL, r.Header)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		io.WriteString(w, `{"user":{"id":"usr_A"}}`)
	}))
	defer srv.Close()
	defer cancel()
	owner := NewClient(srv.URL)
	owner.SetAuth("A", "rA", "")
	old := owner.ForChannel("chn_A")
	result := make(chan error, 1)
	go func() {
		_, err := old.GetMe(ctx)
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	owner.SetAuth("B", "rB", "chn_B")
	close(release)
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("late profile was delivered: %v", err)
	}
	if _, err := old.ForChannel("chn_A").GetMe(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("old view used the new account: %v", err)
	}
	if old.AccessToken() != "" || old.RefreshToken() != "" || owner.AccessToken() != "B" || owner.RefreshToken() != "rB" {
		t.Fatal("replaced session remained accessible or contaminated its successor")
	}
}

func TestDetachedChannelCannotReceiveParentRefresh(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		io.WriteString(w, `{"access_token":"parent2","refresh_token":"r2"}`)
	}))
	defer srv.Close()
	defer cancel()
	owner := NewClient(srv.URL)
	owner.SetAuth("parent", "r1", "")
	view := owner.ForChannel("chn_A")
	result := make(chan error, 1)
	go func() { _, err := view.RefreshAuth(ctx); result <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	view.SetAuth("new-login", "new-refresh", "chn_B")
	close(release)
	if err := <-result; !errors.Is(err, context.Canceled) || owner.AccessToken() != "parent2" || view.AccessToken() != "new-login" {
		t.Fatalf("detached view received another account's refresh or lost the owner's rotation: %v", err)
	}
}

func TestLogoutDuringRefreshDoesNotPersistLateCredentials(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		io.WriteString(w, `{"access_token":"late_A","refresh_token":"late_rA"}`)
	}))
	defer srv.Close()
	defer cancel()
	owner := NewClient(srv.URL)
	owner.SetAuth("A", "rA", "")
	var persisted atomic.Int32
	owner.OnRefresh(func() { persisted.Add(1) })
	view := owner.ForChannel("chn_A")
	old := view.authSnapshot()
	result := make(chan error, 1)
	go func() {
		_, err := view.RefreshAuth(ctx)
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	owner.SetAuth("", "", "")
	owner.SetAuth("B", "rB", "chn_B")
	close(release)
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled rotation, got %v", err)
	}
	// The waiter may return before the HTTP exchange has actually ended.
	select {
	case <-old.tokens.done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if access, refresh := owner.AuthTokens(); access != "B" || refresh != "rB" || persisted.Load() != 0 {
		t.Fatal("old rotation overwrote or persisted the replacement account")
	}
}

func TestWireCannotSendReplacementLoginOnOldTicket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	read := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/ws/ticket" {
			io.WriteString(w, `{"ticket":"ticket_A"}`)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		_, raw, _ := conn.Read(ctx)
		read <- raw
	}))
	defer srv.Close()
	defer cancel()
	client := NewClient(srv.URL)
	client.SetAuth("A", "rA", "chn_A")
	var callbacks atomic.Int32
	wire := NewWireClient(client, func(WireEvent) { callbacks.Add(1) }, func(bool) { callbacks.Add(1) })
	wire.SetSubscriptionsProvider(func() []protocol.ConversationSyncCursor {
		// Model a UI-thread switch in the middle of preparing cursors.
		client.SetAuth("B", "rB", "chn_B")
		return nil
	})
	wire.Start(ctx)
	defer wire.Stop()
	select {
	case raw := <-read:
		if len(raw) != 0 || client.AccessToken() != "B" || callbacks.Load() != 0 {
			t.Fatalf("stale connection sent %d bytes or emitted callbacks", len(raw))
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestWireRotatedTicketAndOutOfOrderHello(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	ready, resume := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/refresh":
			io.WriteString(w, `{"access_token":"fresh","refresh_token":"r2"}`)
		case "/api/v1/ws/ticket":
			if r.Header.Get("Authorization") != "Bearer fresh" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"ticket":"once"}`)
		case "/ws/v1":
			if r.URL.Query().Get("ws_ticket") != "once" || r.URL.Query().Get("channel_id") != "chn_A" || r.Header.Get("X-Channel-Id") != "chn_A" {
				t.Errorf("incorrect upgrade scope: %s %v", r.URL, r.Header)
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.CloseNow()
			_, raw, err := conn.Read(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			hello, err := DecodeWireFrame(raw)
			var data protocol.CtrlHelloPayload
			if err != nil || hello.Op != protocol.WireOpCtrlHello || json.Unmarshal(hello.Data, &data) != nil || data.Token != "fresh" || data.DeviceID != "dev_A" {
				t.Errorf("hello did not match the ticket session: %+v %v", hello, err)
				return
			}
			ack := func(id uint32) []byte {
				frame, _ := EncodeWireJSONFrame(protocol.WireChannelCtrl, protocol.WireFrameKindACK, id, protocol.WireFlagNone, protocol.WireOpCtrlHelloOk, map[string]string{"channel_id": "chn_A"})
				return frame
			}
			event, _ := EncodeWireJSONFrame(protocol.WireChannelIM, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpIMEvent, nil)
			for _, frame := range [][]byte{ack(hello.ReqID + 1), event, EncodeWireControlFrame(protocol.WireChannelCtrl, protocol.WireFrameKindPing, 42)} {
				if err := conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
					t.Error(err)
					return
				}
			}
			// Pong is the barrier: both preceding frames have been processed.
			_, raw, err = conn.Read(ctx)
			pong, decodeErr := DecodeWireFrame(raw)
			if err != nil || decodeErr != nil || pong.FrameType != protocol.WireFrameKindPong || pong.ReqID != 42 {
				t.Errorf("missing handshake pong: %v %v", err, decodeErr)
				return
			}
			close(ready)
			select {
			case <-resume:
			case <-ctx.Done():
				return
			}
			_ = conn.Write(ctx, websocket.MessageBinary, ack(hello.ReqID))
			_, _, _ = conn.Read(ctx)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer cancel()
	c := NewClient(srv.URL)
	c.SetDeviceID("dev_A")
	c.SetAuth("expired", "r1", "chn_A")
	var statuses, events atomic.Int32
	loop, stop := context.WithCancel(ctx)
	defer stop()
	wire := NewWireClient(c, func(WireEvent) { events.Add(1) }, func(connected bool) {
		statuses.Add(1)
		if connected {
			stop()
		}
	})
	done := make(chan struct{})
	go func() {
		wire.loop(loop, c.authSnapshot())
		close(done)
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if statuses.Load() != 0 || events.Load() != 0 || wire.SendJSON(ctx, protocol.WireChannelIM, "im.send", nil, true) == nil {
		t.Fatal("mismatched ACK allowed events or writes before authentication")
	}
	close(resume)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if statuses.Load() != 1 || events.Load() != 0 {
		t.Fatalf("disabled connection emitted callbacks: status=%d events=%d", statuses.Load(), events.Load())
	}
}

func TestWireAndRefreshDoNotFollowRedirectsToAnotherHost(t *testing.T) {
	var forwarded atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/ws/ticket" {
			io.WriteString(w, `{"ticket":"single_use"}`)
			return
		}
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c := NewClient(srv.URL)
	c.SetAuth("a", "r", "chn_A")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := c.RefreshAuth(ctx); err == nil {
		t.Fatal("accepted redirected refresh")
	}
	wire := NewWireClient(c, nil, nil)
	if wire.connect(ctx, c.authSnapshot()) || forwarded.Load() != 0 {
		t.Fatalf("forwarded %d requests to an unrelated host", forwarded.Load())
	}
}
