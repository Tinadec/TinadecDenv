package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	DefaultAuthTimeout = time.Duration(protocol.WireProtocolAuthTimeoutMs) * time.Millisecond
	DefaultIdleTimeout = 75 * time.Second
	DefaultWSTicketTTL = 30 * time.Second
	maxExecOutboxSize  = 500
	WireOpReadAckSync  = "read_ack.sync"
	typingUpdateMaxTTL = int32(5000)
)

// WSTicketInfo describes an authenticated one-time WebSocket upgrade ticket bound to a live session & device.
type WSTicketInfo struct {
	ChannelID      string
	UserID         string
	DeviceID       string
	SessionID      string
	SessionVersion int
	ExpiresAt      int64
}

// ReadAckSyncPayload is unicast to a user's other active sessions in the same channel on monotonic read_ack.
type ReadAckSyncPayload struct {
	ConversationID  string `json:"conversation_id"`
	LastReadSeq     int64  `json:"last_read_seq"`
	SourceDeviceID  string `json:"source_device_id,omitempty"`
	SourceSessionID string `json:"source_session_id,omitempty"`
	EventID         string `json:"event_id"`
	UpdatedAt       int64  `json:"updated_at"`
}

type userDeviceKey struct {
	UserID   string
	DeviceID string
}

type userChannelKey struct {
	UserID    string
	ChannelID string
}

// SessionValidatorFunc verifies that a session still exists, is unexpired, unrevoked, and matches session_version.
type SessionValidatorFunc func(ctx context.Context, sessionID string, sessionVersion int) error

// Config configures the /ws/v1 WebSocket gateway Hub.
type Config struct {
	Store                store.Store
	AuthProvider         auth.AuthProvider
	LicenseGate          license.LicenseGate
	SessionValidator     SessionValidatorFunc
	IM                   IMDispatcher
	DM                   DMDispatcher
	Exec                 ExecDispatcher
	RtcHandler           RtcSignalHandler
	PresenceHook         PresenceHook
	AuthTimeout          time.Duration
	IdleTimeout          time.Duration
	WSTicketTTL          time.Duration
	OriginPatterns       []string
	AllowLoopbackOrigins bool
	Clock                func() int64
}

type execOutboxEntry struct {
	seq                   int64
	op                    string
	raw                   []byte
	workItemID            string
	milestoneID           string
	conversationID        string
	execID                string
	approvalID            string
	targetWorkerDeviceID  string
	targetOwnerUserID     string
	targetApproverUserIDs []string
}

// Hub implements /ws/v1 multiplexed 4-channel WebSocket gateway, presence/focus tracking,
// and satisfies both im.Broadcaster and work.ExecBroadcaster.
type Hub struct {
	cfg              Config
	eval             *perm.Evaluator
	streams          *streamBroker
	signals          *signalBroker
	wiringMu         sync.RWMutex
	im               IMDispatcher
	dm               DMDispatcher
	exec             ExecDispatcher
	rtcHandler       RtcSignalHandler
	presenceHook     PresenceHook
	sessionValidator SessionValidatorFunc

	connsMu       sync.RWMutex
	allConns      map[*connState]struct{}
	byChannel     map[string]map[*connState]struct{}
	byUser        map[string]map[*connState]struct{}
	bySession     map[string]map[*connState]struct{}
	byUserDevice  map[userDeviceKey]map[*connState]struct{}
	byUserChannel map[userChannelKey]map[*connState]struct{}

	outboxMu   sync.RWMutex
	execSeq    map[string]int64
	execOutbox map[string][]execOutboxEntry

	ticketMu  sync.Mutex
	wsTickets map[string]WSTicketInfo

	typingThrottleMu sync.Mutex
	typingLastEmit   map[typingKey]int64
}

func NewHub(cfg Config) (*Hub, error) {
	if cfg.Store == nil {
		return nil, errors.New("gateway: Hub requires non-nil Store")
	}
	if cfg.AuthTimeout <= 0 {
		cfg.AuthTimeout = DefaultAuthTimeout
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultIdleTimeout
	}
	if cfg.WSTicketTTL <= 0 {
		cfg.WSTicketTTL = DefaultWSTicketTTL
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	return &Hub{
		cfg:              cfg,
		eval:             perm.NewEvaluator(cfg.Store, cfg.Store, cfg.Store),
		streams:          newStreamBroker(),
		signals:          newSignalBroker(),
		im:               cfg.IM,
		dm:               cfg.DM,
		exec:             cfg.Exec,
		rtcHandler:       cfg.RtcHandler,
		presenceHook:     cfg.PresenceHook,
		sessionValidator: cfg.SessionValidator,
		allConns:         make(map[*connState]struct{}),
		byChannel:        make(map[string]map[*connState]struct{}),
		byUser:           make(map[string]map[*connState]struct{}),
		bySession:        make(map[string]map[*connState]struct{}),
		byUserDevice:     make(map[userDeviceKey]map[*connState]struct{}),
		byUserChannel:    make(map[userChannelKey]map[*connState]struct{}),
		execSeq:          make(map[string]int64),
		execOutbox:       make(map[string][]execOutboxEntry),
		wsTickets:        make(map[string]WSTicketInfo),
		typingLastEmit:   make(map[typingKey]int64),
	}, nil
}

func (h *Hub) SetIMDispatcher(d IMDispatcher) {
	h.wiringMu.Lock()
	h.im = d
	h.wiringMu.Unlock()
}

func (h *Hub) SetDMDispatcher(d DMDispatcher) {
	h.wiringMu.Lock()
	h.dm = d
	h.wiringMu.Unlock()
}

func (h *Hub) SetExecDispatcher(d ExecDispatcher) {
	h.wiringMu.Lock()
	h.exec = d
	h.wiringMu.Unlock()
}

func (h *Hub) SetRtcSignalHandler(handler RtcSignalHandler) {
	h.wiringMu.Lock()
	h.rtcHandler = handler
	h.wiringMu.Unlock()
}

func (h *Hub) SetPresenceHook(hook PresenceHook) {
	h.wiringMu.Lock()
	h.presenceHook = hook
	h.wiringMu.Unlock()
}

func (h *Hub) SetSessionValidator(fn SessionValidatorFunc) {
	h.wiringMu.Lock()
	h.sessionValidator = fn
	h.wiringMu.Unlock()
}

func (h *Hub) getSessionValidator() SessionValidatorFunc {
	h.wiringMu.RLock()
	fn := h.sessionValidator
	h.wiringMu.RUnlock()
	return fn
}

func (h *Hub) validateLiveSession(ctx context.Context, sessionID string, sessionVersion int) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if fn := h.getSessionValidator(); fn != nil {
		return fn(ctx, sessionID, sessionVersion)
	}
	type liveSessionValidator interface {
		ValidateSession(ctx context.Context, sessionID string, sessionVersion int) error
	}
	if sv, ok := h.cfg.AuthProvider.(liveSessionValidator); ok {
		return sv.ValidateSession(ctx, sessionID, sessionVersion)
	}
	return nil
}

func (h *Hub) getIM() IMDispatcher {
	h.wiringMu.RLock()
	d := h.im
	h.wiringMu.RUnlock()
	return d
}

func (h *Hub) getDM() DMDispatcher {
	h.wiringMu.RLock()
	d := h.dm
	h.wiringMu.RUnlock()
	return d
}

func (h *Hub) getExec() ExecDispatcher {
	h.wiringMu.RLock()
	d := h.exec
	h.wiringMu.RUnlock()
	return d
}

func (h *Hub) getRtcHandler() RtcSignalHandler {
	h.wiringMu.RLock()
	r := h.rtcHandler
	h.wiringMu.RUnlock()
	return r
}

func (h *Hub) getPresenceHook() PresenceHook {
	h.wiringMu.RLock()
	p := h.presenceHook
	h.wiringMu.RUnlock()
	return p
}

// IssueWSTicket mints a single-use short-lived ticket authorizing a cross-origin /ws/v1 upgrade.
func (h *Hub) IssueWSTicket(channelID, userID string, ttl time.Duration) (string, error) {
	return h.IssueWSTicketWithSession(context.Background(), channelID, userID, "", "", 0, ttl)
}

// IssueWSTicketWithSession mints a single-use short-lived WS upgrade ticket bound to (user_id, device_id, session_id, session_version).
// When sessionID is present, it validates that the session is currently active and unrevoked before issuing.
func (h *Hub) IssueWSTicketWithSession(ctx context.Context, channelID, userID, deviceID, sessionID string, sessionVersion int, ttl time.Duration) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID != "" {
		if err := h.validateLiveSession(ctx, sessionID, sessionVersion); err != nil {
			return "", ErrUnauthorized
		}
	}
	if ttl <= 0 {
		ttl = h.cfg.WSTicketTTL
	}
	if ttl <= 0 {
		ttl = DefaultWSTicketTTL
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	ticket := "wst_" + hex.EncodeToString(raw[:])
	nowMs := h.cfg.Clock()
	expMs := nowMs + ttl.Milliseconds()

	h.ticketMu.Lock()
	for k, v := range h.wsTickets {
		if nowMs > v.ExpiresAt {
			delete(h.wsTickets, k)
		}
	}
	h.wsTickets[ticket] = WSTicketInfo{
		ChannelID:      strings.TrimSpace(channelID),
		UserID:         strings.TrimSpace(userID),
		DeviceID:       strings.TrimSpace(deviceID),
		SessionID:      sessionID,
		SessionVersion: sessionVersion,
		ExpiresAt:      expMs,
	}
	h.ticketMu.Unlock()
	return ticket, nil
}

// ConsumeWSTicket atomically validates and burns a one-time WebSocket upgrade ticket.
func (h *Hub) ConsumeWSTicket(ticket string) (WSTicketInfo, bool) {
	return h.ConsumeWSTicketWithContext(context.Background(), ticket)
}

// ConsumeWSTicketWithContext atomically burns a WS ticket and re-verifies the bound session is still active.
func (h *Hub) ConsumeWSTicketWithContext(ctx context.Context, ticket string) (WSTicketInfo, bool) {
	ticket = strings.TrimSpace(ticket)
	if ticket == "" {
		return WSTicketInfo{}, false
	}
	nowMs := h.cfg.Clock()
	h.ticketMu.Lock()
	info, ok := h.wsTickets[ticket]
	if ok {
		delete(h.wsTickets, ticket)
	}
	h.ticketMu.Unlock()
	if !ok || nowMs > info.ExpiresAt {
		return WSTicketInfo{}, false
	}
	if info.SessionID != "" {
		if err := h.validateLiveSession(ctx, info.SessionID, info.SessionVersion); err != nil {
			return WSTicketInfo{}, false
		}
	}
	return info, true
}

func isWSProductionMode() bool {
	if license.IsProductionBuild() {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("DENV_ENV")), "production")
}

func parseValidWSOrigin(origin string) (*url.URL, bool) {
	if origin == "" || strings.ContainsAny(origin, "\r\n") {
		return nil, false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return nil, false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, false
	}
	if u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, false
	}
	return u, true
}

func isLoopbackHostname(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func (h *Hub) isLoopbackOriginAllowed() bool {
	if h.cfg.AllowLoopbackOrigins {
		return true
	}
	if raw := strings.TrimSpace(os.Getenv("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS")); raw != "" {
		switch strings.ToLower(raw) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	// In production, loopback cross-origin WS requires explicit opt-in (or explicit OriginPatterns / one-time WS ticket).
	return !isWSProductionMode()
}

func (h *Hub) isWSOriginAllowed(r *http.Request, originURL *url.URL) bool {
	if originURL == nil {
		return false
	}
	// 1. Same-host browser origin is always allowed.
	if r != nil && strings.TrimSpace(r.Host) != "" && strings.EqualFold(originURL.Host, strings.TrimSpace(r.Host)) {
		return true
	}

	// 2. Explicit OriginPatterns from Hub config, DENV_WS_ORIGIN_PATTERNS, or DENV_CORS_ALLOWLIST.
	prod := isWSProductionMode()
	patterns := make([]string, 0, len(h.cfg.OriginPatterns)+4)
	patterns = append(patterns, h.cfg.OriginPatterns...)
	for _, envKey := range []string{"DENV_WS_ORIGIN_PATTERNS", "DENV_CORS_ALLOWLIST"} {
		if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
			for _, part := range strings.Split(raw, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					patterns = append(patterns, trimmed)
				}
			}
		}
	}
	normOrigin := strings.ToLower(originURL.Scheme + "://" + originURL.Host)
	normHost := strings.ToLower(originURL.Host)
	for _, rawPat := range patterns {
		pat := strings.TrimRight(strings.TrimSpace(rawPat), "/")
		if pat == "" {
			continue
		}
		if pat == "*" {
			if !prod {
				return true
			}
			continue
		}
		if strings.Contains(pat, "://") {
			if strings.EqualFold(pat, normOrigin) {
				return true
			}
			if matched, err := path.Match(strings.ToLower(pat), normOrigin); err == nil && matched {
				return true
			}
			continue
		}
		if strings.EqualFold(pat, normHost) {
			return true
		}
		if matched, err := path.Match(strings.ToLower(pat), normHost); err == nil && matched {
			return true
		}
	}

	// 3. Controlled desktop loopback origins (http(s)://127.0.0.1:<port>, localhost, [::1]) when enabled.
	if h.isLoopbackOriginAllowed() && isLoopbackHostname(originURL.Hostname()) {
		return true
	}
	return false
}

// ServeWS upgrades HTTP requests to /ws/v1 and runs the connection pump.
// Never defaults to InsecureSkipVerify=true: enforces explicit OriginPatterns, same-host,
// controlled desktop loopback origins, or a valid one-time ws_ticket.
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	wsTicket := strings.TrimSpace(r.URL.Query().Get("ws_ticket"))
	if wsTicket == "" {
		wsTicket = strings.TrimSpace(r.URL.Query().Get("ticket"))
	}
	var ticketInfo WSTicketInfo
	ticketValid := false
	if wsTicket != "" {
		info, ok := h.ConsumeWSTicketWithContext(r.Context(), wsTicket)
		if !ok {
			http.Error(w, "invalid or expired ws ticket", http.StatusUnauthorized)
			return
		}
		ticketInfo = info
		ticketValid = true
	}

	acceptOpts := &websocket.AcceptOptions{}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		originURL, ok := parseValidWSOrigin(origin)
		if !ok {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if !ticketValid && !h.isWSOriginAllowed(r, originURL) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		// Pass the exact validated host rather than InsecureSkipVerify=true.
		acceptOpts.OriginPatterns = []string{originURL.Host}
	}

	ws, err := websocket.Accept(w, r, acceptOpts)
	if err != nil {
		return
	}
	// +1 allows readWireFrame to inspect the 16-byte header for >4 MiB frames and close with 4002.
	ws.SetReadLimit(int64(protocol.WireProtocolHeaderSize+protocol.WireProtocolMaxPayloadBytes) + 1)

	requestedChannelID := strings.TrimSpace(r.URL.Query().Get("channel_id"))
	if requestedChannelID == "" {
		requestedChannelID = strings.TrimSpace(r.Header.Get("X-Channel-Id"))
	}
	if requestedChannelID == "" && ticketValid {
		requestedChannelID = ticketInfo.ChannelID
	}

	conn := newConnState(r.Context(), h, ws)
	if ticketValid {
		ti := ticketInfo
		conn.ticketInfo = &ti
	}
	h.trackConn(conn)
	defer h.cleanupConn(conn)

	authTimer := time.AfterFunc(h.cfg.AuthTimeout, func() {
		conn.closeIfUnauthenticated(CloseCodeAuthTimeout, "ctrl.hello timeout")
	})
	defer authTimer.Stop()

	go conn.writerLoop()

	for {
		readTimeout := h.cfg.AuthTimeout + 2*time.Second
		if conn.isAuthenticated() {
			readTimeout = h.cfg.IdleTimeout
		}
		readCtx, cancel := context.WithTimeout(conn.ctx, readTimeout)
		frame, err := readWireFrame(readCtx, ws)
		cancel()
		if err != nil {
			if errors.Is(err, errBadWireFrame) {
				conn.closeImmediate(CloseCodeBadFrame, "malformed wire frame")
			} else {
				conn.closeImmediate(websocket.StatusNormalClosure, "read closed")
			}
			return
		}

		if !h.tryHandleExtendedRealtimeFrame(conn.ctx, conn, frame) {
			h.routeFrame(conn.ctx, conn, frame, requestedChannelID)
		}
		if conn.closing.Load() || conn.ctx.Err() != nil {
			return
		}
		if conn.isAuthenticated() {
			authTimer.Stop()
		}
	}
}

func (h *Hub) trackConn(c *connState) {
	h.connsMu.Lock()
	h.allConns[c] = struct{}{}
	h.connsMu.Unlock()
}

func addToConnIndex[K comparable](m map[K]map[*connState]struct{}, key K, c *connState) {
	if m[key] == nil {
		m[key] = make(map[*connState]struct{})
	}
	m[key][c] = struct{}{}
}

func deleteFromConnIndex[K comparable](m map[K]map[*connState]struct{}, key K, c *connState) {
	if sub := m[key]; sub != nil {
		delete(sub, c)
		if len(sub) == 0 {
			delete(m, key)
		}
	}
}

func (h *Hub) registerAuthenticatedConn(c *connState) {
	authd, channelID, userID, deviceID, tokenDeviceID, sessionID, _ := c.snapshotSession()
	if !authd {
		return
	}
	h.connsMu.Lock()
	if c.closing.Load() {
		h.connsMu.Unlock()
		return
	}
	h.allConns[c] = struct{}{}
	addToConnIndex(h.byChannel, channelID, c)
	if userID != "" {
		addToConnIndex(h.byUser, userID, c)
		addToConnIndex(h.byUserChannel, userChannelKey{UserID: userID, ChannelID: channelID}, c)
	}
	if sessionID != "" {
		addToConnIndex(h.bySession, sessionID, c)
	}
	if userID != "" && deviceID != "" {
		addToConnIndex(h.byUserDevice, userDeviceKey{UserID: userID, DeviceID: deviceID}, c)
	}
	if userID != "" && tokenDeviceID != "" && tokenDeviceID != deviceID {
		addToConnIndex(h.byUserDevice, userDeviceKey{UserID: userID, DeviceID: tokenDeviceID}, c)
	}
	h.connsMu.Unlock()
}

// removeConnLocked atomically detaches c from every Hub connection index. Caller must hold h.connsMu.Lock().
func (h *Hub) removeConnLocked(c *connState) (remainingUserConns int, sameDeviceOnline bool) {
	authd, channelID, userID, deviceID, tokenDeviceID, sessionID, _ := c.snapshotSession()
	delete(h.allConns, c)
	if !authd {
		return 0, false
	}
	if chMap := h.byChannel[channelID]; chMap != nil {
		delete(chMap, c)
		for peer := range chMap {
			_, _, pid, did, role, _ := peer.snapshotAuth()
			if did == deviceID && role == protocol.DeviceRoleWorker && !peer.closing.Load() {
				sameDeviceOnline = true
			}
			if pid == userID {
				remainingUserConns++
			}
		}
		if len(chMap) == 0 {
			delete(h.byChannel, channelID)
		}
	}
	if userID != "" {
		deleteFromConnIndex(h.byUser, userID, c)
		deleteFromConnIndex(h.byUserChannel, userChannelKey{UserID: userID, ChannelID: channelID}, c)
	}
	if sessionID != "" {
		deleteFromConnIndex(h.bySession, sessionID, c)
	}
	if userID != "" && deviceID != "" {
		deleteFromConnIndex(h.byUserDevice, userDeviceKey{UserID: userID, DeviceID: deviceID}, c)
	}
	if userID != "" && tokenDeviceID != "" && tokenDeviceID != deviceID {
		deleteFromConnIndex(h.byUserDevice, userDeviceKey{UserID: userID, DeviceID: tokenDeviceID}, c)
	}
	return remainingUserConns, sameDeviceOnline
}

func (h *Hub) cleanupConn(c *connState) {
	authd, channelID, userID, deviceID, devRole, _ := c.snapshotAuth()

	h.streams.removeConn(c)

	h.connsMu.Lock()
	remainingUserConns, sameDeviceOnline := h.removeConnLocked(c)
	h.connsMu.Unlock()

	if authd && channelID != "" && remainingUserConns == 0 {
		h.signals.clearUser(channelID, userID)
		h.clearTypingThrottleForUser(channelID, userID)
		nowMs := h.cfg.Clock()
		h.broadcastPresence(channelID, protocol.SignalPresencePayload{
			SubjectKind: protocol.PresenceSubjectKindUser,
			SubjectID:   userID,
			Status:      protocol.PresenceStatusOffline,
			UpdatedAt:   &nowMs,
		})
		if ph := h.getPresenceHook(); ph != nil {
			ph.OnPresenceChanged(context.Background(), channelID, userID, false, "")
		}
	}
	if authd && channelID != "" && devRole == protocol.DeviceRoleWorker && deviceID != "" && !sameDeviceOnline {
		_ = h.cfg.Store.UpdateWorkerDevicePresence(context.Background(), channelID, deviceID, false, h.cfg.Clock())
	}

	c.closeImmediate(websocket.StatusNormalClosure, "closed")
	c.waitClosed()
}

func (h *Hub) snapshotChannelConns(channelID string) []*connState {
	h.connsMu.RLock()
	defer h.connsMu.RUnlock()
	chMap := h.byChannel[channelID]
	out := make([]*connState, 0, len(chMap))
	for c := range chMap {
		out = append(out, c)
	}
	return out
}

func (h *Hub) snapshotAllAuthenticatedConns() []*connState {
	h.connsMu.RLock()
	defer h.connsMu.RUnlock()
	out := make([]*connState, 0, len(h.allConns))
	for c := range h.allConns {
		if c.isAuthenticated() {
			out = append(out, c)
		}
	}
	return out
}

// IsUserOnline reports whether userID has at least one active authenticated WebSocket connection.
func (h *Hub) IsUserOnline(channelID, userID string) bool {
	if userID == "" {
		return false
	}
	var conns []*connState
	if channelID != "" {
		conns = h.snapshotChannelConns(channelID)
	} else {
		conns = h.snapshotAllAuthenticatedConns()
	}
	for _, c := range conns {
		_, _, uid, _, _, _ := c.snapshotAuth()
		if uid == userID && !c.closing.Load() {
			return true
		}
	}
	return false
}

func resolveEvictReason(defaultReason string, reasons []string) string {
	for _, r := range reasons {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			return trimmed
		}
	}
	return defaultReason
}

func (h *Hub) revokeWSTicketsLocked(match func(WSTicketInfo) bool) {
	h.ticketMu.Lock()
	for k, v := range h.wsTickets {
		if match(v) {
			delete(h.wsTickets, k)
		}
	}
	h.ticketMu.Unlock()
}

// EvictSession forcibly disconnects ONLY active WebSocket connections belonging to sessionID,
// atomically removes them from every Hub index, and invalidates pending WS tickets for that session.
func (h *Hub) EvictSession(sessionID string, reason ...string) int {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0
	}
	evictReason := resolveEvictReason("session_revoked", reason)
	h.revokeWSTicketsLocked(func(info WSTicketInfo) bool {
		return info.SessionID == sessionID
	})

	h.connsMu.Lock()
	var targets []*connState
	if set := h.bySession[sessionID]; len(set) > 0 {
		targets = make([]*connState, 0, len(set))
		for c := range set {
			targets = append(targets, c)
		}
		for _, c := range targets {
			h.removeConnLocked(c)
		}
	}
	h.connsMu.Unlock()

	for _, c := range targets {
		c.sendErrorAck(protocol.WireChannelCtrl, 0, ErrForbidden)
		c.closeWithStatus(CloseCodeUnauthorized, evictReason)
	}
	return len(targets)
}

// EvictUser forcibly disconnects all active WebSocket connections for userID across all channels,
// atomically removes them from every Hub index, and invalidates pending WS tickets for that user.
func (h *Hub) EvictUser(userID string, reason ...string) int {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return 0
	}
	evictReason := resolveEvictReason("sessions_revoked", reason)
	h.revokeWSTicketsLocked(func(info WSTicketInfo) bool {
		return info.UserID == userID
	})

	h.connsMu.Lock()
	var targets []*connState
	if set := h.byUser[userID]; len(set) > 0 {
		targets = make([]*connState, 0, len(set))
		for c := range set {
			targets = append(targets, c)
		}
		for _, c := range targets {
			h.removeConnLocked(c)
		}
	}
	h.connsMu.Unlock()

	for _, c := range targets {
		c.sendErrorAck(protocol.WireChannelCtrl, 0, ErrForbidden)
		c.closeWithStatus(CloseCodeUnauthorized, evictReason)
	}
	return len(targets)
}

// EvictDevice forcibly disconnects all active connections matching (userID, deviceID) or legacy (channelID, deviceID)
// with close code 4003, atomically removing them from all indexes and clearing matching outbox entries/WS tickets.
func (h *Hub) EvictDevice(scopeID, deviceID string, reason ...string) int {
	scopeID = strings.TrimSpace(scopeID)
	deviceID = strings.TrimSpace(deviceID)
	if scopeID == "" || deviceID == "" {
		return 0
	}
	evictReason := resolveEvictReason("device_evicted", reason)

	h.revokeWSTicketsLocked(func(info WSTicketInfo) bool {
		return info.DeviceID == deviceID && (info.UserID == scopeID || info.ChannelID == scopeID)
	})

	h.connsMu.Lock()
	seen := make(map[*connState]struct{})
	if set := h.byUserDevice[userDeviceKey{UserID: scopeID, DeviceID: deviceID}]; len(set) > 0 {
		for c := range set {
			seen[c] = struct{}{}
		}
	}
	if chSet := h.byChannel[scopeID]; len(chSet) > 0 {
		for c := range chSet {
			_, _, _, did, tokDid, _, _ := c.snapshotSession()
			if did == deviceID || tokDid == deviceID {
				seen[c] = struct{}{}
			}
		}
	}
	targets := make([]*connState, 0, len(seen))
	for c := range seen {
		targets = append(targets, c)
		h.removeConnLocked(c)
	}
	h.connsMu.Unlock()

	for _, c := range targets {
		c.sendErrorAck(protocol.WireChannelCtrl, 0, ErrForbidden)
		c.closeWithStatus(CloseCodeUnauthorized, evictReason)
	}

	h.outboxMu.Lock()
	if list := h.execOutbox[scopeID]; len(list) > 0 {
		filtered := list[:0]
		for _, entry := range list {
			if entry.targetWorkerDeviceID == deviceID {
				continue
			}
			filtered = append(filtered, entry)
		}
		h.execOutbox[scopeID] = filtered
	}
	h.outboxMu.Unlock()

	return len(targets)
}

// snapshotUserChannelConns returns active connections for (userID, channelID) via the dedicated unicast index.
func (h *Hub) snapshotUserChannelConns(channelID, userID string) []*connState {
	h.connsMu.RLock()
	defer h.connsMu.RUnlock()
	set := h.byUserChannel[userChannelKey{UserID: userID, ChannelID: channelID}]
	if len(set) == 0 {
		return nil
	}
	out := make([]*connState, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	return out
}

// SendToUserInChannel unicasts a JSON event frame to a user's active sessions in channelID,
// optionally excluding excludeSessionID (e.g., the originating tab/device).
func (h *Hub) SendToUserInChannel(channelID, userID, excludeSessionID string, wireCh uint8, op string, payload any) int {
	if userID == "" || strings.TrimSpace(op) == "" {
		return 0
	}
	raw, err := protocol.EncodeJSONFrame(wireCh, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, op, payload, true)
	if err != nil {
		return 0
	}
	delivered := 0
	for _, c := range h.snapshotUserChannelConns(channelID, userID) {
		if c.closing.Load() {
			continue
		}
		_, _, _, _, _, sid, _ := c.snapshotSession()
		if excludeSessionID != "" && sid != "" && sid == excludeSessionID {
			continue
		}
		if c.enqueue(raw) {
			delivered++
		}
	}
	return delivered
}

// BroadcastReadAckSync unicasts a monotonic read_ack.sync event to a user's other active sessions in channelID.
func (h *Hub) BroadcastReadAckSync(channelID, userID, excludeSessionID string, payload ReadAckSyncPayload) int {
	if strings.TrimSpace(payload.EventID) == "" {
		payload.EventID = protocol.NewID("ev_")
	}
	if payload.UpdatedAt == 0 {
		payload.UpdatedAt = h.cfg.Clock()
	}
	return h.SendToUserInChannel(channelID, userID, excludeSessionID, protocol.WireChannelIM, WireOpReadAckSync, payload)
}

// ActiveSessionConnCount returns the number of active WS connections indexed for sessionID (diagnostics/tests).
func (h *Hub) ActiveSessionConnCount(sessionID string) int {
	h.connsMu.RLock()
	defer h.connsMu.RUnlock()
	return len(h.bySession[sessionID])
}

// ActiveUserDeviceConnCount returns the number of active WS connections indexed for (userID, deviceID) (diagnostics/tests).
func (h *Hub) ActiveUserDeviceConnCount(userID, deviceID string) int {
	h.connsMu.RLock()
	defer h.connsMu.RUnlock()
	return len(h.byUserDevice[userDeviceKey{UserID: userID, DeviceID: deviceID}])
}

// IsUserFocused reports whether userID currently has convID focused on any active WS connection in channelID.
func (h *Hub) IsUserFocused(channelID, userID, convID string) bool {
	if convID == "" || userID == "" {
		return false
	}
	for _, c := range h.snapshotChannelConns(channelID) {
		_, _, pid, _, _, _ := c.snapshotAuth()
		if pid == userID && c.getFocusedConvID() == convID {
			return true
		}
	}
	return false
}

// ActiveTypingCount returns current active typing count for (channelID, convID) (diagnostics/tests).
func (h *Hub) ActiveTypingCount(channelID, convID string) int {
	return h.signals.activeTypingCount(channelID, convID, h.cfg.Clock())
}

// --- im.Broadcaster & im.DMBroadcaster ---

func (h *Hub) BroadcastIMEvent(channelID, conversationID string, ev protocol.ImEventPayload) {
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelIM, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpIMEvent, ev, true)
	if err != nil {
		return
	}
	for _, peer := range h.conversationReaders(channelID, conversationID) {
		peer.enqueue(raw)
	}
}

// Resolve the audience once per user, before a deletion can remove membership.
// Never widen a missing or inaccessible conversation to a channel broadcast.
func (h *Hub) conversationReaders(channelID, conversationID string) []*connState {
	if channelID == "" || conversationID == "" {
		return nil
	}
	peers := h.snapshotChannelConns(channelID)
	if len(peers) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conv, err := h.cfg.Store.GetConversation(ctx, channelID, conversationID, "")
	if err != nil {
		slog.Error("skip conversation broadcast because lookup failed", "channel_id", channelID, "conversation_id", conversationID, "error", err)
		return nil
	}
	allowed := make(map[string]bool)
	readers := peers[:0]
	for _, peer := range peers {
		_, _, uid, _, _, _ := peer.snapshotAuth()
		readable, known := allowed[uid]
		if !known {
			ok, err := h.eval.CanReadConversation(ctx, channelID, uid, conv)
			readable = ok && err == nil
			allowed[uid] = readable
			if err != nil {
				slog.Error("skip conversation recipient because authorization failed", "conversation_id", conversationID, "user_id", uid, "error", err)
			}
		}
		if readable {
			readers = append(readers, peer)
		}
	}
	return readers
}

func (h *Hub) BroadcastReadAck(channelID, userID string, ack protocol.ImReadAckPayload) {
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelIM, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpIMReadACK, ack, true)
	if err != nil {
		return
	}
	for _, c := range h.snapshotChannelConns(channelID) {
		_, _, uid, _, _, _ := c.snapshotAuth()
		if uid == userID {
			c.enqueue(raw)
		}
	}
}

func (h *Hub) BroadcastDMMessage(dmID string, memberUserIDs []string, msg protocol.DmMessageDto) {
	bodyText := ""
	if msg.BodyJSON != nil {
		for _, key := range []string{"text", "body"} {
			if raw, ok := msg.BodyJSON[key]; ok && len(raw) > 0 {
				var s string
				if err := json.Unmarshal(raw, &s); err == nil && s != "" {
					bodyText = s
					break
				}
			}
		}
	}
	msgDto := protocol.MessageDto{
		ID:             msg.ID,
		ChannelID:      "",
		ConversationID: dmID,
		Seq:            msg.Seq,
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       msg.SenderID,
		ClientMsgID:    msg.ClientMsgID,
		Kind:           protocol.MessageKind(msg.Kind),
		BodyText:       bodyText,
		PayloadJSON:    msg.BodyJSON,
		CreatedAt:      msg.CreatedAt,
		EditedAt:       msg.EditedAt,
		RecalledAt:     msg.RecalledAt,
	}
	ev := protocol.ImEventPayload{
		EventKind:      protocol.ImEventKindMessageCreated,
		ConversationID: dmID,
		Seq:            msg.Seq,
		Message:        &msgDto,
	}
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelIM, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpIMEvent, ev, true)
	if err != nil {
		return
	}
	for _, c := range h.snapshotAllAuthenticatedConns() {
		_, _, uid, _, _, _ := c.snapshotAuth()
		if slices.Contains(memberUserIDs, uid) {
			c.enqueue(raw)
		}
	}
}

func (h *Hub) BroadcastDMReadAck(dmID, userID string, memberUserIDs []string, readSeq int64) {
	scope := protocol.WireMessageScopeDM
	uidCopy := userID
	nowMs := h.cfg.Clock()
	ack := protocol.ImReadAckPayload{
		ConversationID: dmID,
		Scope:          &scope,
		ReadSeq:        readSeq,
		UserID:         &uidCopy,
		UpdatedAt:      &nowMs,
	}
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelIM, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpIMReadACK, ack, true)
	if err != nil {
		return
	}
	for _, c := range h.snapshotAllAuthenticatedConns() {
		_, _, uid, _, _, _ := c.snapshotAuth()
		if uid == userID && slices.Contains(memberUserIDs, uid) {
			c.enqueue(raw)
		}
	}
}

// --- work.ExecBroadcaster ---

func (h *Hub) appendExecOutbox(channelID string, entry execOutboxEntry) {
	h.outboxMu.Lock()
	h.execSeq[channelID]++
	entry.seq = h.execSeq[channelID]
	list := append(h.execOutbox[channelID], entry)
	if len(list) > maxExecOutboxSize {
		list = list[len(list)-maxExecOutboxSize:]
	}
	h.execOutbox[channelID] = list
	h.outboxMu.Unlock()
}

func (h *Hub) BroadcastWorkUpdated(channelID string, payload protocol.ExecWorkUpdatedPayload) {
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpExecWorkUpdated, payload, true)
	if err != nil {
		return
	}
	wid := ""
	if payload.WorkItemID != nil {
		wid = *payload.WorkItemID
	} else if payload.WorkItem != nil {
		wid = payload.WorkItem.ID
	}
	mid := ""
	if payload.Milestone != nil {
		mid = payload.Milestone.ID
	}
	entry := execOutboxEntry{
		op:          protocol.WireOpExecWorkUpdated,
		raw:         raw,
		workItemID:  wid,
		milestoneID: mid,
	}
	h.appendExecOutbox(channelID, entry)

	ctx := context.Background()
	for _, c := range h.snapshotChannelConns(channelID) {
		_, _, uid, did, devRole, baseRole := c.snapshotAuth()
		if h.shouldDeliverOutboxEntry(ctx, channelID, uid, did, baseRole, devRole, entry) {
			c.enqueue(raw)
		}
	}
}

func (h *Hub) SendTaskAssignToWorker(channelID, workerDeviceID, ownerUserID string, payload protocol.ExecTaskAssignPayload) bool {
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagExpectACK, protocol.WireOpExecTaskAssign, payload, true)
	if err != nil {
		return false
	}

	delivered := false
	for _, c := range h.snapshotChannelConns(channelID) {
		_, _, uid, did, devRole, baseRole := c.snapshotAuth()
		if devRole == protocol.DeviceRoleWorker && baseRole != protocol.BaseRoleGuest &&
			did == workerDeviceID && (ownerUserID == "" || uid == ownerUserID) {
			if c.enqueue(raw) {
				delivered = true
			}
		}
	}
	return delivered
}

func (h *Hub) SendApprovalRequested(channelID string, approverUserIDs []string, payload protocol.ExecApprovalRequestedPayload) {
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagExpectACK, protocol.WireOpExecApprovalRequested, payload, true)
	if err != nil {
		return
	}
	aprID := ""
	if payload.ApprovalID != nil {
		aprID = *payload.ApprovalID
	}
	entry := execOutboxEntry{
		op:                    protocol.WireOpExecApprovalRequested,
		raw:                   raw,
		approvalID:            aprID,
		execID:                payload.ExecutionID,
		conversationID:        payload.ConversationID,
		targetApproverUserIDs: approverUserIDs,
	}
	h.appendExecOutbox(channelID, entry)

	for _, c := range h.snapshotChannelConns(channelID) {
		_, _, uid, _, _, _ := c.snapshotAuth()
		if slices.Contains(approverUserIDs, uid) {
			c.enqueue(raw)
		}
	}
}

func (h *Hub) SendApprovalDecidedToWorker(channelID, workerDeviceID, ownerUserID string, payload protocol.ExecApprovalDecidedPayload) bool {
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagExpectACK, protocol.WireOpExecApprovalDecided, payload, true)
	if err != nil {
		return false
	}

	delivered := false
	for _, c := range h.snapshotChannelConns(channelID) {
		_, _, uid, did, devRole, baseRole := c.snapshotAuth()
		if devRole == protocol.DeviceRoleWorker && baseRole != protocol.BaseRoleGuest &&
			did == workerDeviceID && (ownerUserID == "" || uid == ownerUserID) {
			if c.enqueue(raw) {
				delivered = true
			}
		}
	}
	return delivered
}

func (h *Hub) BroadcastTaskFinished(channelID string, payload protocol.ExecTaskFinishedPayload) {
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpExecTaskFinished, payload, true)
	if err != nil {
		return
	}
	wid := ""
	if payload.WorkItemID != nil {
		wid = *payload.WorkItemID
	}
	entry := execOutboxEntry{
		op:             protocol.WireOpExecTaskFinished,
		raw:            raw,
		execID:         payload.ExecutionID,
		workItemID:     wid,
		conversationID: payload.ConversationID,
	}
	h.appendExecOutbox(channelID, entry)

	ctx := context.Background()
	for _, c := range h.snapshotChannelConns(channelID) {
		_, _, uid, did, devRole, baseRole := c.snapshotAuth()
		if h.shouldDeliverOutboxEntry(ctx, channelID, uid, did, baseRole, devRole, entry) {
			c.enqueue(raw)
		}
	}
}

func (h *Hub) CloseExecutionStreams(executionID string) {
	h.streams.closeExecution(executionID)
}

const typingRelayThrottleMs int64 = 1500

func (h *Hub) clearTypingThrottleForUser(channelID, userID string) {
	h.typingThrottleMu.Lock()
	for k := range h.typingLastEmit {
		if k.ChannelID == channelID && k.UserID == userID {
			delete(h.typingLastEmit, k)
		}
	}
	h.typingThrottleMu.Unlock()
}

func (h *Hub) allowTypingRelay(channelID, convID, userID string, isTyping bool, nowMs int64) bool {
	k := typingKey{ChannelID: channelID, ConversationID: convID, UserID: userID}
	h.typingThrottleMu.Lock()
	defer h.typingThrottleMu.Unlock()
	if !isTyping {
		delete(h.typingLastEmit, k)
		return true
	}
	if last, ok := h.typingLastEmit[k]; ok && nowMs-last < typingRelayThrottleMs {
		return false
	}
	// Bound memory by pruning stale entries (>60s old) opportunistically.
	if len(h.typingLastEmit) > 1024 {
		for ek, ts := range h.typingLastEmit {
			if nowMs-ts > 60_000 {
				delete(h.typingLastEmit, ek)
			}
		}
	}
	h.typingLastEmit[k] = nowMs
	return true
}

// BroadcastConversationSignal broadcasts a real-time signal event frame (e.g. rtc.transcript_added)
// on WireChannelSignal to all authenticated connections in channelID authorized to read conversationID.
func (h *Hub) BroadcastConversationSignal(channelID, conversationID, op string, payload any) {
	if strings.TrimSpace(op) == "" {
		return
	}
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, op, payload, true)
	if err != nil {
		return
	}
	var peers []*connState
	if conversationID == "" && op == "channel.updated" {
		peers = h.snapshotChannelConns(channelID)
	} else {
		peers = h.conversationReaders(channelID, conversationID)
	}
	for _, peer := range peers {
		peer.enqueue(raw)
	}
}

// PrepareConversationDeletion snapshots connections, not permissions. After commit,
// deliver only to users with a receipt in that transaction.
func (h *Hub) PrepareConversationDeletion(channelID, conversationID string) func(map[string]struct{}) {
	peers := h.snapshotChannelConns(channelID)
	if len(peers) == 0 {
		return nil
	}
	return func(readers map[string]struct{}) {
		if len(readers) == 0 {
			return
		}
		raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone,
			"conversation.deleted", map[string]string{"channel_id": channelID, "conversation_id": conversationID}, true)
		if err != nil {
			return
		}
		for _, peer := range peers {
			authenticated, channel, uid, _, _, _ := peer.snapshotAuth()
			if _, ok := readers[uid]; ok && authenticated && channel == channelID {
				peer.enqueue(raw)
			}
		}
	}
}

// tryHandleExtendedRealtimeFrame intercepts typing.update (on Signal or IM channel) and p2p.signal (on Signal channel)
// on authenticated connections so they are relayed with strict throttling and peer ACL checks.
func (h *Hub) tryHandleExtendedRealtimeFrame(ctx context.Context, c *connState, frame protocol.Frame) bool {
	if !c.isAuthenticated() || frame.FrameType != protocol.WireFrameKindJSONEvent {
		return false
	}
	if frame.ChannelID != protocol.WireChannelSignal && frame.ChannelID != protocol.WireChannelIM {
		return false
	}
	env, err := protocol.DecodeEnvelope(frame.Payload)
	if err != nil {
		return false
	}
	switch env.Op {
	case protocol.WireOpTypingUpdate:
		h.handleTypingUpdate(ctx, c, frame, env)
		return true
	case protocol.WireOpP2PSignal:
		if frame.ChannelID != protocol.WireChannelSignal {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "p2p.signal must be sent on signal channel", nil))
			}
			return true
		}
		h.handleP2PSignal(ctx, c, frame, env)
		return true
	default:
		return false
	}
}

func (h *Hub) handleTypingUpdate(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	var req protocol.SignalTypingPayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "invalid typing.update payload", err))
		}
		return
	}
	convID := strings.TrimSpace(req.ConversationID)
	if convID == "" {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "conversation_id is required", nil))
		}
		return
	}

	_, channelID, userID, _, _, _ := c.snapshotAuth()
	scope := protocol.WireMessageScopeChannel
	if req.Scope != nil {
		scope = *req.Scope
	}
	if !scope.Valid() {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "invalid scope", nil))
		}
		return
	}

	var recipients []*connState
	if scope == protocol.WireMessageScopeDM {
		ok, err := h.cfg.Store.IsDmMember(ctx, convID, userID)
		if err != nil || !ok {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(frame.ChannelID, frame.ReqID, ErrForbidden)
			}
			return
		}
		dmConv, err := h.cfg.Store.GetDmConversation(ctx, convID)
		if err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(frame.ChannelID, frame.ReqID, ErrNotFound)
			}
			return
		}
		memberSet := make(map[string]struct{}, len(dmConv.Members))
		for _, m := range dmConv.Members {
			memberSet[m.UserID] = struct{}{}
		}
		for _, peer := range h.snapshotAllAuthenticatedConns() {
			if peer == c {
				continue
			}
			_, _, pid, _, _, _ := peer.snapshotAuth()
			if _, ok := memberSet[pid]; ok {
				recipients = append(recipients, peer)
			}
		}
	} else {
		conv, err := h.cfg.Store.GetConversation(ctx, channelID, convID, userID)
		if err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(frame.ChannelID, frame.ReqID, ErrNotFound)
			}
			return
		}
		canRead, err := h.eval.CanReadConversation(ctx, channelID, userID, conv)
		if err != nil || !canRead {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(frame.ChannelID, frame.ReqID, ErrForbidden)
			}
			return
		}
		for _, peer := range h.snapshotChannelConns(channelID) {
			if peer == c {
				continue
			}
			_, _, pid, _, _, _ := peer.snapshotAuth()
			if ok, _ := h.eval.CanReadConversation(ctx, channelID, pid, conv); ok {
				recipients = append(recipients, peer)
			}
		}
	}

	ttlMs := typingUpdateMaxTTL
	if req.TTLMs != nil && *req.TTLMs > 0 && *req.TTLMs < typingUpdateMaxTTL {
		ttlMs = *req.TTLMs
	}
	nowMs := h.cfg.Clock()
	expiresAt := nowMs + int64(ttlMs)
	h.signals.setTyping(channelID, convID, userID, req.IsTyping, expiresAt)

	uidCopy := userID
	displayName := ""
	if channelID != "" {
		if mem, err := h.cfg.Store.GetChannelMember(ctx, channelID, userID); err == nil && mem.DisplayName != "" {
			displayName = mem.DisplayName
		}
	}
	if displayName == "" {
		if u, err := h.cfg.Store.GetUserByID(ctx, userID); err == nil {
			displayName = u.DisplayName
		}
	}
	out := protocol.SignalTypingPayload{
		ConversationID: convID,
		Scope:          &scope,
		UserID:         &uidCopy,
		IsTyping:       req.IsTyping,
		TTLMs:          &ttlMs,
		ExpiresAt:      &expiresAt,
	}
	if displayName != "" {
		dn := displayName
		out.DisplayName = &dn
	}

	throttled := !h.allowTypingRelay(channelID, convID, userID, req.IsTyping, nowMs)
	if !throttled {
		if raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpTypingUpdate, out, true); err == nil {
			for _, peer := range recipients {
				peer.enqueue(raw)
			}
		}
	}
	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(frame.ChannelID, frame.ReqID, protocol.WireOpTypingUpdate, map[string]any{
			"conversation_id": convID,
			"is_typing":       req.IsTyping,
			"throttled":       throttled,
			"expires_at":      expiresAt,
		})
	}
}

func (h *Hub) handleP2PSignal(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	var req protocol.RtcSignalPayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "invalid p2p.signal payload", err))
		}
		return
	}
	if !req.Kind.Valid() || strings.TrimSpace(req.SessionRef) == "" {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "valid kind and session_ref are required", nil))
		}
		return
	}
	if req.Kind == protocol.RtcSignalKindSFUJoin || req.Kind == protocol.RtcSignalKindSFULeave {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "sfu signals must use rtc.signal", nil))
		}
		return
	}

	_, channelID, userID, deviceID, _, baseRole := c.snapshotAuth()
	fromUID := userID
	fromDID := deviceID
	req.FromUserID = &fromUID
	req.FromDeviceID = &fromDID

	var scopedConv *protocol.ConversationDto
	convID := ""
	if req.ConversationID != nil {
		convID = strings.TrimSpace(*req.ConversationID)
	}
	isDM := false
	if convID != "" {
		if strings.HasPrefix(convID, protocol.IdPrefixDMConversation) || channelID == "" {
			isMember, err := h.cfg.Store.IsDmMember(ctx, convID, userID)
			if err != nil || !isMember {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
			isDM = true
		} else {
			conv, err := h.cfg.Store.GetConversation(ctx, channelID, convID, userID)
			if err != nil {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
			canRead, err := h.eval.CanReadConversation(ctx, channelID, userID, conv)
			if err != nil || !canRead {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
			scopedConv = &conv
		}
	} else if baseRole == protocol.BaseRoleGuest {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
		}
		return
	}

	targetUserID := ""
	if req.ToUserID != nil {
		targetUserID = strings.TrimSpace(*req.ToUserID)
	}
	targetDeviceID := ""
	if req.ToDeviceID != nil {
		targetDeviceID = strings.TrimSpace(*req.ToDeviceID)
	}
	if targetUserID == "" && targetDeviceID == "" {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "to_user_id or to_device_id is required", nil))
		}
		return
	}

	resolvedTargetUser := targetUserID
	if !isDM && channelID != "" {
		if resolvedTargetUser == "" && targetDeviceID != "" {
			resolvedTargetUser = h.resolveDeviceOwnerUserID(ctx, channelID, targetDeviceID)
		}
		if resolvedTargetUser == "" {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
		targetMember, err := h.cfg.Store.GetChannelMember(ctx, channelID, resolvedTargetUser)
		if err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
		if targetMember.BaseRole == protocol.BaseRoleGuest && scopedConv == nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
		if scopedConv != nil {
			canTargetRead, err := h.eval.CanReadConversation(ctx, channelID, resolvedTargetUser, *scopedConv)
			if err != nil || !canTargetRead {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
		}
	} else {
		if resolvedTargetUser == "" && targetDeviceID != "" {
			for _, peer := range h.snapshotAllAuthenticatedConns() {
				_, _, pid, pdid, _, _ := peer.snapshotAuth()
				if pdid == targetDeviceID {
					resolvedTargetUser = pid
					break
				}
			}
		}
		if resolvedTargetUser == "" {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
		if isDM && convID != "" {
			isTargetMember, err := h.cfg.Store.IsDmMember(ctx, convID, resolvedTargetUser)
			if err != nil || !isTargetMember {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
		}
	}

	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpP2PSignal, req, true)
	if err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, err)
		}
		return
	}

	var candidates []*connState
	if isDM || channelID == "" {
		candidates = h.snapshotAllAuthenticatedConns()
	} else {
		candidates = h.snapshotChannelConns(channelID)
	}

	delivered := 0
	for _, peer := range candidates {
		if peer == c {
			continue
		}
		_, _, pid, pdid, _, _ := peer.snapshotAuth()
		if targetDeviceID != "" && pdid != targetDeviceID {
			continue
		}
		if targetUserID != "" && pid != targetUserID {
			continue
		}
		if resolvedTargetUser != "" && pid != resolvedTargetUser {
			continue
		}
		if peer.enqueue(raw) {
			delivered++
		}
	}

	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(protocol.WireChannelSignal, frame.ReqID, protocol.WireOpP2PSignal, map[string]any{"delivered": delivered})
	}
}
