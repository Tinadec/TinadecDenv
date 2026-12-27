package relayd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/relayproto"
)

const (
	Version              = "0.1.0"
	defaultSlotTTL       = 30 * time.Second
	defaultBehindPing    = 25 * time.Second
	defaultHeartbeatFreq = 60 * time.Second
	defaultMaxFrameBytes = 4 * 1024 * 1024
)

// Config configures a stateless zero-trust denv-relayd server instance.
type Config struct {
	NodeID               string
	VerifyPubkeys        map[string]ed25519.PublicKey
	MaxLinks             int
	MaxTotalMbps         int
	MaxPerLinkKbps       int
	BehindTunnel         bool
	TunnelPingInterval   time.Duration
	SlotTTL              time.Duration
	ControlURL           string
	NodePrivkey          ed25519.PrivateKey
	HeartbeatInterval    time.Duration
	HTTPClient           *http.Client
	Clock                func() time.Time
	AllowAnyNodeID       bool
	OnFrameObservedHook  func(linkID, role string, frame []byte) // optional test-only observability hook
}

// LinkOfferEvent is delivered to an acceptor's /v2/inbox WebSocket.
type LinkOfferEvent struct {
	Type        string `json:"type"`
	LinkID      string `json:"link_id"`
	TicketID    string `json:"ticket_id"`
	SrcDeviceID string `json:"src_device_id"`
	DstDeviceID string `json:"dst_device_id"`
	SrcFP256    string `json:"src_fp256,omitempty"`
	Proto       string `json:"proto"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

// OpenLinkResponse is returned by POST /v2/links/open.
type OpenLinkResponse struct {
	LinkID         string `json:"link_id"`
	NodeID         string `json:"node_id"`
	Proto          string `json:"proto"`
	OfferDelivered bool   `json:"offer_delivered"`
	ExpiresAtMs    int64  `json:"expires_at_ms"`
}

// UserUsageReport aggregates relayed bytes per user for asynchronous control-plane telemetry.
type UserUsageReport struct {
	UserID       string `json:"user_id"`
	BytesRelayed int64  `json:"bytes_relayed"`
	ActiveLinks  int    `json:"active_links"`
}

// HeartbeatPayload is signed by the node private key and posted asynchronously to the control plane.
type HeartbeatPayload struct {
	NodeID         string            `json:"node_id"`
	Version        string            `json:"version"`
	Protocol       string            `json:"protocol"`
	BehindTunnel   bool              `json:"behind_tunnel"`
	ActiveLinks    int               `json:"active_links"`
	ActiveInboxes  int               `json:"active_inboxes"`
	TotalRelayedB  int64             `json:"total_relayed_bytes"`
	UserUsage      []UserUsageReport `json:"user_usage,omitempty"`
	TimestampMs    int64             `json:"timestamp_ms"`
}

type inboxEntry struct {
	userID   string
	deviceID string
	conn     *websocket.Conn
	sendMu   sync.Mutex
	cancel   context.CancelFunc
}

type linkSlot struct {
	id          string
	ticket      relayproto.TicketPayload
	createdAt   time.Time
	expiresAt   time.Time
	initiatorCh chan *websocket.Conn
	acceptorCh  chan *websocket.Conn
	doneCh      chan struct{}
	mu          sync.Mutex
	initTaken   bool
	accTaken    bool
	bridging    bool
	closed      bool
	cancel      context.CancelFunc
}

// tokenBucket implements a zero-dependency thread-safe byte token bucket for kbps rate limiting.
type tokenBucket struct {
	mu          sync.Mutex
	rateBps     float64
	burstBytes  float64
	tokens      float64
	lastRefill  time.Time
	nowFn       func() time.Time
}

func newTokenBucket(kbps int, burstKB int, nowFn func() time.Time) *tokenBucket {
	if kbps <= 0 {
		return nil
	}
	rateBps := float64(kbps) * 1000.0 / 8.0 // kilobits/sec -> bytes/sec
	burst := float64(burstKB) * 1024.0
	if burst < rateBps/4.0 {
		burst = rateBps / 4.0
	}
	if burst < 16*1024 {
		burst = 16 * 1024
	}
	return &tokenBucket{
		rateBps:    rateBps,
		burstBytes: burst,
		tokens:     burst,
		lastRefill: nowFn(),
		nowFn:      nowFn,
	}
}

func (tb *tokenBucket) WaitN(ctx context.Context, n int) error {
	if tb == nil || n <= 0 {
		return nil
	}
	need := float64(n)
	tb.mu.Lock()
	now := tb.nowFn()
	elapsed := now.Sub(tb.lastRefill).Seconds()
	if elapsed > 0 {
		tb.tokens += elapsed * tb.rateBps
		if tb.tokens > tb.burstBytes {
			tb.tokens = tb.burstBytes
		}
		tb.lastRefill = now
	}
	tb.tokens -= need
	var waitDur time.Duration
	if tb.tokens < 0 {
		waitDur = time.Duration((-tb.tokens) / tb.rateBps * float64(time.Second))
	}
	tb.mu.Unlock()

	if waitDur <= 0 {
		return nil
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Server is the stateless blind-forwarding zero-trust relay engine.
type Server struct {
	cfg           Config
	mux           *http.ServeMux
	globalLimiter *tokenBucket

	mu             sync.Mutex
	inboxes        map[string]*inboxEntry // key: userID + "|" + deviceID
	slots          map[string]*linkSlot
	usedTickets    map[string]time.Time
	userActiveLink map[string]int
	userBytesDelta map[string]int64
	activeLinks    int
	totalBytes     atomic.Int64

	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewServer constructs a configured denv-relayd Server.
func NewServer(cfg Config) (*Server, error) {
	if len(cfg.VerifyPubkeys) == 0 {
		return nil, errors.New("relayd: VerifyPubkeys is required")
	}
	if strings.TrimSpace(cfg.NodeID) == "" {
		cfg.NodeID = "rly_local"
	}
	if cfg.MaxLinks <= 0 {
		cfg.MaxLinks = 150
	}
	if cfg.MaxPerLinkKbps <= 0 {
		cfg.MaxPerLinkKbps = 20480
	}
	if cfg.TunnelPingInterval <= 0 {
		cfg.TunnelPingInterval = defaultBehindPing
	}
	if cfg.SlotTTL <= 0 {
		cfg.SlotTTL = defaultSlotTTL
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = defaultHeartbeatFreq
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 8 * time.Second}
	}

	var globalBucket *tokenBucket
	if cfg.MaxTotalMbps > 0 {
		globalBucket = newTokenBucket(cfg.MaxTotalMbps*1000, cfg.MaxTotalMbps*128, cfg.Clock)
	}

	s := &Server{
		cfg:            cfg,
		mux:            http.NewServeMux(),
		globalLimiter:  globalBucket,
		inboxes:        make(map[string]*inboxEntry),
		slots:          make(map[string]*linkSlot),
		usedTickets:    make(map[string]time.Time),
		userActiveLink: make(map[string]int),
		userBytesDelta: make(map[string]int64),
		stopCh:         make(chan struct{}),
	}
	s.registerRoutes()
	go s.janitorLoop()
	if strings.TrimSpace(cfg.ControlURL) != "" && len(cfg.NodePrivkey) == ed25519.PrivateKeySize {
		go s.heartbeatLoop()
	}
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// Close stops background loops and closes active connections.
func (s *Server) Close() error {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.mu.Lock()
		for _, in := range s.inboxes {
			if in.cancel != nil {
				in.cancel()
			}
			_ = in.conn.Close(websocket.StatusGoingAway, "relay shutting down")
		}
		for _, sl := range s.slots {
			sl.mu.Lock()
			sl.closed = true
			if sl.cancel != nil {
				sl.cancel()
			}
			sl.mu.Unlock()
		}
		s.mu.Unlock()
	})
	return nil
}

// Stats returns an anonymous runtime snapshot for health probes and tests.
func (s *Server) Stats() (activeLinks, activeInboxes int, totalBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeLinks, len(s.inboxes), s.totalBytes.Load()
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /v2/inbox", s.handleInbox)
	s.mux.HandleFunc("POST /v2/links/open", s.handleOpenLink)
	s.mux.HandleFunc("GET /v2/links/{linkId}", s.handleLinkWS)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	activeLinks, activeInboxes, _ := s.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"service":        "denv-relayd",
		"protocol":       "v2",
		"version":        Version,
		"node_id":        s.cfg.NodeID,
		"behind_tunnel":  s.cfg.BehindTunnel,
		"active_links":   activeLinks,
		"active_inboxes": activeInboxes,
		"max_links":      s.cfg.MaxLinks,
	})
}

func (s *Server) verifyRequestTicket(r *http.Request, bodyTicket string) (relayproto.TicketPayload, error) {
	tok := extractToken(r, bodyTicket)
	p, err := relayproto.VerifyTicket(tok, s.cfg.VerifyPubkeys, s.cfg.Clock())
	if err != nil {
		return relayproto.TicketPayload{}, err
	}
	if !s.cfg.AllowAnyNodeID && p.NodeID != "*" && p.NodeID != s.cfg.NodeID {
		return relayproto.TicketPayload{}, fmt.Errorf("%w: ticket node_id %q does not match %q", relayproto.ErrInvalidTicketField, p.NodeID, s.cfg.NodeID)
	}
	return p, nil
}

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	ticket, err := s.verifyRequestTicket(r, "")
	if err != nil {
		writeRelayError(w, http.StatusUnauthorized, "relay_ticket_rejected", err.Error())
		return
	}
	if ticket.Purpose != relayproto.PurposeInbox {
		writeRelayError(w, http.StatusForbidden, "relay_ticket_rejected", "inbox purpose ticket required")
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(64 * 1024)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	key := inboxKey(ticket.UserID, ticket.DstDeviceID)
	entry := &inboxEntry{
		userID:   ticket.UserID,
		deviceID: ticket.DstDeviceID,
		conn:     conn,
		cancel:   cancel,
	}

	s.mu.Lock()
	if prev, ok := s.inboxes[key]; ok {
		if prev.cancel != nil {
			prev.cancel()
		}
		_ = prev.conn.Close(websocket.StatusNormalClosure, "replaced by new inbox session")
	}
	s.inboxes[key] = entry
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if cur, ok := s.inboxes[key]; ok && cur == entry {
			delete(s.inboxes, key)
		}
		s.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()

	// Send initial ready event
	_ = entry.sendJSON(ctx, map[string]any{
		"type":       "inbox.ready",
		"node_id":    s.cfg.NodeID,
		"device_id":  ticket.DstDeviceID,
		"expires_at": ticket.ExpiresAt,
	})

	if s.cfg.BehindTunnel {
		go s.pingLoop(ctx, conn)
	}

	// Drain client messages until disconnect or ticket expiry
	expiryWait := time.Until(time.Unix(ticket.ExpiresAt, 0))
	if expiryWait > 0 {
		expTimer := time.AfterFunc(expiryWait, func() {
			cancel()
			_ = conn.Close(websocket.StatusNormalClosure, "inbox ticket expired")
		})
		defer expTimer.Stop()
	}

	for {
		_, _, err := conn.Read(ctx)
		if err != nil {
			return
		}
	}
}

func (e *inboxEntry) sendJSON(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	e.sendMu.Lock()
	defer e.sendMu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return e.conn.Write(wctx, websocket.MessageText, raw)
}

func (s *Server) handleOpenLink(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ticket string `json:"ticket"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body)
	}
	ticket, err := s.verifyRequestTicket(r, body.Ticket)
	if err != nil {
		writeRelayError(w, http.StatusUnauthorized, "relay_ticket_rejected", err.Error())
		return
	}
	if ticket.Purpose != relayproto.PurposeLink {
		writeRelayError(w, http.StatusForbidden, "relay_ticket_rejected", "link purpose ticket required")
		return
	}

	now := s.cfg.Clock()
	linkID := randomLinkID()
	expiresAt := now.Add(s.cfg.SlotTTL)

	s.mu.Lock()
	if _, replay := s.usedTickets[ticket.TicketID]; replay {
		s.mu.Unlock()
		writeRelayError(w, http.StatusUnauthorized, "relay_ticket_rejected", "ticket already redeemed")
		return
	}
	if s.activeLinks+len(s.slots) >= s.cfg.MaxLinks {
		s.mu.Unlock()
		writeRelayError(w, http.StatusServiceUnavailable, "relay_node_unavailable", "relay node capacity reached")
		return
	}
	maxUserLinks := ticket.Limits.MaxConcurrentLinks
	if maxUserLinks <= 0 {
		maxUserLinks = 3
	}
	pendingUserSlots := 0
	for _, sl := range s.slots {
		if sl.ticket.UserID == ticket.UserID {
			pendingUserSlots++
		}
	}
	if s.userActiveLink[ticket.UserID]+pendingUserSlots >= maxUserLinks {
		s.mu.Unlock()
		writeRelayError(w, http.StatusTooManyRequests, "relay_concurrency_limit", fmt.Sprintf("exceeded max concurrent links (%d)", maxUserLinks))
		return
	}

	s.usedTickets[ticket.TicketID] = time.Unix(ticket.ExpiresAt, 0).Add(2 * time.Minute)
	slot := &linkSlot{
		id:          linkID,
		ticket:      ticket,
		createdAt:   now,
		expiresAt:   expiresAt,
		initiatorCh: make(chan *websocket.Conn, 1),
		acceptorCh:  make(chan *websocket.Conn, 1),
		doneCh:      make(chan struct{}),
	}
	s.slots[linkID] = slot
	inbox := s.inboxes[inboxKey(ticket.UserID, ticket.DstDeviceID)]
	s.mu.Unlock()

	proto := ticket.Proto
	if proto == "" {
		proto = relayproto.ProtoTLSMTLS
	}

	offerDelivered := false
	if inbox != nil {
		offer := LinkOfferEvent{
			Type:        "link.offer",
			LinkID:      linkID,
			TicketID:    ticket.TicketID,
			SrcDeviceID: ticket.SrcDeviceID,
			DstDeviceID: ticket.DstDeviceID,
			SrcFP256:    ticket.SrcFP256,
			Proto:       proto,
			ExpiresAtMs: expiresAt.UnixMilli(),
		}
		if err := inbox.sendJSON(context.Background(), offer); err == nil {
			offerDelivered = true
		}
	}

	writeJSON(w, http.StatusCreated, OpenLinkResponse{
		LinkID:         linkID,
		NodeID:         s.cfg.NodeID,
		Proto:          proto,
		OfferDelivered: offerDelivered,
		ExpiresAtMs:    expiresAt.UnixMilli(),
	})
}

func (s *Server) handleLinkWS(w http.ResponseWriter, r *http.Request) {
	linkID := strings.TrimSpace(r.PathValue("linkId"))
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	if linkID == "" || (role != "initiator" && role != "acceptor") {
		writeRelayError(w, http.StatusBadRequest, "invalid_request", "valid linkId and role=initiator|acceptor required")
		return
	}

	ticket, err := s.verifyRequestTicket(r, "")
	if err != nil {
		writeRelayError(w, http.StatusUnauthorized, "relay_ticket_rejected", err.Error())
		return
	}

	s.mu.Lock()
	slot, ok := s.slots[linkID]
	s.mu.Unlock()
	if !ok {
		writeRelayError(w, http.StatusNotFound, "link_not_found", "link slot not found or expired")
		return
	}

	if role == "initiator" {
		if ticket.Purpose != relayproto.PurposeLink || ticket.TicketID != slot.ticket.TicketID {
			writeRelayError(w, http.StatusForbidden, "relay_ticket_rejected", "initiator ticket mismatch")
			return
		}
	} else {
		// Acceptor may present either its own valid inbox ticket matching dst_device_id+user_id,
		// or the matching link ticket.
		sameLink := ticket.Purpose == relayproto.PurposeLink && ticket.TicketID == slot.ticket.TicketID
		validInbox := ticket.Purpose == relayproto.PurposeInbox &&
			ticket.UserID == slot.ticket.UserID &&
			ticket.DstDeviceID == slot.ticket.DstDeviceID
		if !sameLink && !validInbox {
			writeRelayError(w, http.StatusForbidden, "relay_ticket_rejected", "acceptor ticket mismatch")
			return
		}
	}

	slot.mu.Lock()
	if slot.closed || s.cfg.Clock().After(slot.expiresAt) {
		slot.mu.Unlock()
		writeRelayError(w, http.StatusGone, "link_expired", "link slot expired")
		return
	}
	if role == "initiator" {
		if slot.initTaken {
			slot.mu.Unlock()
			writeRelayError(w, http.StatusConflict, "role_already_bound", "initiator already attached")
			return
		}
		slot.initTaken = true
	} else {
		if slot.accTaken {
			slot.mu.Unlock()
			writeRelayError(w, http.StatusConflict, "role_already_bound", "acceptor already attached")
			return
		}
		slot.accTaken = true
	}
	slot.mu.Unlock()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		s.cleanupSlot(linkID)
		return
	}

	maxFrame := slot.ticket.Limits.MaxFrameBytes
	if maxFrame <= 0 {
		maxFrame = defaultMaxFrameBytes
	}
	// SetReadLimit slightly above maxFrame so we can explicitly detect >maxFrame if needed,
	// or rely on websocket library enforcing 1009 StatusMessageTooBig immediately.
	conn.SetReadLimit(int64(maxFrame))

	if role == "initiator" {
		slot.initiatorCh <- conn
	} else {
		slot.acceptorCh <- conn
	}

	// Only one of the two goroutines runs the bridge; the other waits until bridge completes.
	slot.mu.Lock()
	if slot.bridging {
		slot.mu.Unlock()
		select {
		case <-slot.doneCh:
		case <-s.stopCh:
		}
		return
	}
	slot.bridging = true
	slot.mu.Unlock()

	s.runLinkBridge(slot, maxFrame)
}

func (s *Server) runLinkBridge(slot *linkSlot, maxFrame int) {
	defer close(slot.doneCh)
	waitDur := time.Until(slot.expiresAt)
	if waitDur <= 0 {
		waitDur = 5 * time.Second
	}
	waitTimer := time.NewTimer(waitDur)
	defer waitTimer.Stop()

	var initConn, accConn *websocket.Conn
	for initConn == nil || accConn == nil {
		select {
		case c := <-slot.initiatorCh:
			initConn = c
		case c := <-slot.acceptorCh:
			accConn = c
		case <-waitTimer.C:
			if initConn != nil {
				_ = initConn.Close(websocket.StatusGoingAway, "peer did not arrive in time")
			}
			if accConn != nil {
				_ = accConn.Close(websocket.StatusGoingAway, "peer did not arrive in time")
			}
			s.cleanupSlot(slot.id)
			return
		case <-s.stopCh:
			if initConn != nil {
				_ = initConn.Close(websocket.StatusGoingAway, "relay shutting down")
			}
			if accConn != nil {
				_ = accConn.Close(websocket.StatusGoingAway, "relay shutting down")
			}
			s.cleanupSlot(slot.id)
			return
		}
	}

	// Transition from pending slot to active link.
	s.mu.Lock()
	delete(s.slots, slot.id)
	s.activeLinks++
	s.userActiveLink[slot.ticket.UserID]++
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.activeLinks--
		if s.userActiveLink[slot.ticket.UserID] > 1 {
			s.userActiveLink[slot.ticket.UserID]--
		} else {
			delete(s.userActiveLink, slot.ticket.UserID)
		}
		s.mu.Unlock()
		_ = initConn.Close(websocket.StatusNormalClosure, "link closed")
		_ = accConn.Close(websocket.StatusNormalClosure, "link closed")
	}()

	maxSess := time.Duration(slot.ticket.Limits.MaxSessionSec) * time.Second
	if maxSess <= 0 {
		maxSess = 4 * time.Hour
	}
	idleTimeout := time.Duration(slot.ticket.Limits.IdleTimeoutSec) * time.Second
	if idleTimeout <= 0 {
		idleTimeout = 90 * time.Second
	}

	ctx, cancel := context.WithTimeout(context.Background(), maxSess)
	defer cancel()

	slot.mu.Lock()
	slot.cancel = cancel
	slot.mu.Unlock()

	effKbps := slot.ticket.Limits.RateKbps
	if effKbps <= 0 || effKbps > s.cfg.MaxPerLinkKbps {
		effKbps = s.cfg.MaxPerLinkKbps
	}
	burstKB := slot.ticket.Limits.BurstKB
	if burstKB <= 0 {
		burstKB = 256
	}
	linkBucket := newTokenBucket(effKbps, burstKB, s.cfg.Clock)

	if s.cfg.BehindTunnel {
		go s.pingLoop(ctx, initConn)
		go s.pingLoop(ctx, accConn)
	}

	var lastActivity atomic.Int64
	lastActivity.Store(s.cfg.Clock().UnixNano())

	go func() {
		ticker := time.NewTicker(minDuration(idleTimeout/2, 10*time.Second))
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.stopCh:
				cancel()
				return
			case <-ticker.C:
				last := time.Unix(0, lastActivity.Load())
				if s.cfg.Clock().Sub(last) > idleTimeout {
					cancel()
					return
				}
			}
		}
	}()

	errCh := make(chan error, 2)
	forward := func(role string, src, dst *websocket.Conn) {
		for {
			msgType, data, err := src.Read(ctx)
			if err != nil {
				errCh <- err
				return
			}
			if len(data) > maxFrame {
				_ = src.Close(websocket.StatusMessageTooBig, "frame exceeds max_frame_bytes")
				errCh <- errors.New("frame too big")
				return
			}
			if s.cfg.OnFrameObservedHook != nil {
				s.cfg.OnFrameObservedHook(slot.id, role, data)
			}
			if err := linkBucket.WaitN(ctx, len(data)); err != nil {
				errCh <- err
				return
			}
			if s.globalLimiter != nil {
				if err := s.globalLimiter.WaitN(ctx, len(data)); err != nil {
					errCh <- err
					return
				}
			}
			if err := dst.Write(ctx, msgType, data); err != nil {
				errCh <- err
				return
			}
			n := int64(len(data))
			s.totalBytes.Add(n)
			s.mu.Lock()
			s.userBytesDelta[slot.ticket.UserID] += n
			s.mu.Unlock()
			lastActivity.Store(s.cfg.Clock().UnixNano())
		}
	}

	go forward("initiator", initConn, accConn)
	go forward("acceptor", accConn, initConn)

	// As soon as either direction closes/errors, cancel context and close BOTH sockets immediately.
	<-errCh
	cancel()
	_ = initConn.Close(websocket.StatusNormalClosure, "peer closed")
	_ = accConn.Close(websocket.StatusNormalClosure, "peer closed")
}

func (s *Server) pingLoop(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(s.cfg.TunnelPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func (s *Server) cleanupSlot(linkID string) {
	s.mu.Lock()
	if sl, ok := s.slots[linkID]; ok {
		sl.mu.Lock()
		sl.closed = true
		sl.mu.Unlock()
		delete(s.slots, linkID)
	}
	s.mu.Unlock()
}

func (s *Server) janitorLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			now := s.cfg.Clock()
			s.mu.Lock()
			for id, sl := range s.slots {
				if now.After(sl.expiresAt) {
					sl.mu.Lock()
					sl.closed = true
					sl.mu.Unlock()
					delete(s.slots, id)
				}
			}
			for tid, exp := range s.usedTickets {
				if now.After(exp) {
					delete(s.usedTickets, tid)
				}
			}
			s.mu.Unlock()
		}
	}
}

func (s *Server) heartbeatLoop() {
	s.sendHeartbeatOnce()
	ticker := time.NewTicker(s.cfg.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.sendHeartbeatOnce()
		}
	}
}

func (s *Server) sendHeartbeatOnce() {
	s.mu.Lock()
	usage := make([]UserUsageReport, 0, len(s.userBytesDelta))
	for uid, delta := range s.userBytesDelta {
		if delta > 0 || s.userActiveLink[uid] > 0 {
			usage = append(usage, UserUsageReport{
				UserID:       uid,
				BytesRelayed: delta,
				ActiveLinks:  s.userActiveLink[uid],
			})
		}
	}
	s.userBytesDelta = make(map[string]int64)
	payload := HeartbeatPayload{
		NodeID:        s.cfg.NodeID,
		Version:       Version,
		Protocol:      "v2",
		BehindTunnel:  s.cfg.BehindTunnel,
		ActiveLinks:   s.activeLinks,
		ActiveInboxes: len(s.inboxes),
		TotalRelayedB: s.totalBytes.Load(),
		UserUsage:     usage,
		TimestampMs:   s.cfg.Clock().UnixMilli(),
	}
	s.mu.Unlock()

	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	sig := ed25519.Sign(s.cfg.NodePrivkey, raw)
	endpoint := strings.TrimRight(strings.TrimSpace(s.cfg.ControlURL), "/") + "/api/v1/network/nodes/" + s.cfg.NodeID + "/heartbeat"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Denv-Node-Signature", base64.RawURLEncoding.EncodeToString(sig))
	resp, err := s.cfg.HTTPClient.Do(req)
	if err == nil && resp != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func inboxKey(userID, deviceID string) string {
	return userID + "|" + deviceID
}

func randomLinkID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "lnk_" + hex.EncodeToString(b)
}

func extractToken(r *http.Request, bodyToken string) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if q := strings.TrimSpace(r.URL.Query().Get("ticket")); q != "" {
		return q
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		return q
	}
	return strings.TrimSpace(bodyToken)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeRelayError(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, map[string]any{
		"code":   code,
		"detail": detail,
	})
}

func minDuration(a, b time.Duration) time.Duration {
	if a <= 0 || b < a {
		return b
	}
	return a
}
