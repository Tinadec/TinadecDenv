package officebridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/netbridge"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	DefaultHeartbeatInterval   = 15 * time.Second
	DefaultHeartbeatTimeout    = 45 * time.Second
	DefaultRPCTimeout          = 15 * time.Second
	DefaultPairingTTL          = 10 * time.Minute
	DefaultSSETicketTTL        = 30 * time.Second
	DefaultPairRateWindow      = 60 * time.Second
	DefaultPairRateMaxAttempts = 10
	DefaultPairMaxFailures     = 5
	DefaultPairLockoutDuration = 5 * time.Minute
)

// IMBroadcaster matches gateway.Hub's BroadcastIMEvent method without introducing an import cycle.
type IMBroadcaster interface {
	BroadcastIMEvent(channelID, conversationID string, ev protocol.ImEventPayload)
}

// DMBroadcaster matches gateway.Hub's BroadcastDMMessage method.
type DMBroadcaster interface {
	BroadcastDMMessage(dmID string, memberUserIDs []string, msg protocol.DmMessageDto)
}

// GroupCompanionAdder is an optional hook invoked when an Office companion pulls/recruits another
// companion into a Denv group conversation.
type GroupCompanionAdder func(ctx context.Context, spaceID, conversationID, companionID string) error

// GroupCompanionAdderWithChannel is a channel+space-aware hook invoked when an Office companion
// pulls/recruits another companion into a Denv group conversation.
type GroupCompanionAdderWithChannel func(ctx context.Context, channelID, spaceID, conversationID, companionID string) error

// ConversationSpaceChecker is an optional extra hook validating conversation membership in (channelID, spaceID).
type ConversationSpaceChecker func(ctx context.Context, channelID, spaceID, conversationID string) error

type Config struct {
	Store                    *Store
	AppStore                 store.Store
	Broadcaster              IMBroadcaster
	DMBroadcaster            DMBroadcaster
	GroupCompanionAdder      GroupCompanionAdder
	ConversationSpaceChecker ConversationSpaceChecker
	SessionValidator         SessionValidator
	SpaceMemberChecker       SpaceMemberChecker
	P2PBroker                *netbridge.P2pSignalingBroker
	PublicBaseURL            string
	HeartbeatInterval        time.Duration
	HeartbeatTimeout         time.Duration
	RPCTimeout               time.Duration
	SSETicketTTL             time.Duration
	SSEReplayBufferSize      int
	SSESubscriberBuffer      int
	SSESlowDropLimit         int
	NodeTokenTTL             time.Duration
	PairRateWindow           time.Duration
	PairRateMaxAttempts      int
	PairMaxFailures          int
	PairLockoutDuration      time.Duration
	OriginPatterns           []string
	Clock                    func() int64
}

type nodeConn struct {
	nodeID   string
	spaceID  string
	ws       *websocket.Conn
	ctx      context.Context
	cancel   context.CancelFunc
	sendCh   chan []byte
	lastPong int64
	mu       sync.Mutex
	closed   bool
}

func (c *nodeConn) enqueue(raw []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	select {
	case c.sendCh <- raw:
		return true
	default:
		return false
	}
}

func (c *nodeConn) close(code websocket.StatusCode, reason string) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.sendCh)
	c.mu.Unlock()
	_ = c.ws.Close(code, reason)
	c.cancel()
}

func (c *nodeConn) touch(nowMs int64) {
	c.mu.Lock()
	c.lastPong = nowMs
	c.mu.Unlock()
}

func (c *nodeConn) lastSeen() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastPong
}

// activeDispatch freezes the immutable 5-tuple (dispatchID, nodeID, spaceID, conversationID, companionID)
// so inbound streaming frames from an Office node can NEVER spoof another conversation, companion, or space.
type activeDispatch struct {
	persistent        bool
	started           bool
	dispatchID        string
	nodeID            string
	spaceID           string
	channelID         string
	conversationID    string
	conversationKind  string
	topicID           string
	companionID       string
	companionName     string
	companionAvatar   string
	senderUserID      string
	accumulated       strings.Builder
	workSessions      []WorkSessionCardDto
	recruitmentEvents []RecruitmentCardDto
	toolTrace         []ToolTraceEntry
	diffApprovals     []DiffApprovalDto
	cancelled         bool
	cancelledAt       int64
	cancelledBy       string
	createdAt         int64
}

type trackedRecruitmentEvent struct {
	EventID        string
	NodeID         string
	SpaceID        string
	ConversationID string
	TopicID        string
	CompanionID    string
	MessageID      string
	Card           RecruitmentCardDto
}

type sseSubscriber struct {
	id            int64
	userID        string
	sessionID     string
	allowedSpaces map[string]struct{}
	ch            chan SSEEvent
	droppedDeltas int
	closed        bool
}

type sseTicketRecord struct {
	Ticket         string
	JTI            string
	ChannelID      string
	UserID         string
	SpaceID        string
	SessionID      string
	SessionVersion int
	Scope          string
	ExpiresAt      int64
}

type pairRateBucket struct {
	attempts    []int64
	failures    int
	lockedUntil int64
}

// Service manages pairing, persistent Office node WebSockets, roster sync, remote creation RPCs,
// chat message routing & streaming backflow, and admin node/companion controls.
type Service struct {
	cfg Config

	connsMu sync.RWMutex
	conns   map[string]*nodeConn

	rpcMu      sync.Mutex
	pendingRPC map[string]chan WireEnvelope

	dispMu              sync.Mutex
	dispatches          map[string]*activeDispatch
	cancelledDispatches map[string]cancelledDispatchRecord

	workSessMu   sync.Mutex
	workSessions map[string]*activeWorkSession
	workHooks    WorkSessionHooks

	remoteToolMu      sync.Mutex
	remoteToolCallers map[string]string

	recMu               sync.RWMutex
	trackedRecruitments map[string]trackedRecruitmentEvent

	subMu       sync.RWMutex
	nextSubID   int64
	subscribers map[int64]*sseSubscriber
	spaceSeq    map[string]int64
	spaceReplay map[string][]SSEEvent

	ticketMu   sync.Mutex
	sseTickets map[string]sseTicketRecord

	pairMu    sync.Mutex
	ipBuckets map[string]*pairRateBucket
	codeFails map[string]*pairRateBucket

	hookMu                         sync.RWMutex
	groupCompanionAdder            GroupCompanionAdder
	groupCompanionAdderWithChannel GroupCompanionAdderWithChannel
	conversationSpaceChecker       ConversationSpaceChecker
	sessionValidator               SessionValidator
	spaceMemberChecker             SpaceMemberChecker
	msgPersistedHook               MessagePersistedHook
	approvalEventHook              ApprovalEventHook
	p2pBroker                      *netbridge.P2pSignalingBroker

	bridgeMu               sync.RWMutex
	channelBridges         map[string]*ChannelBridgeDto
	channelBridgeMessages  map[string][]ChannelBridgeMessageDto
	seenBridgeClientMsgIDs map[string]struct{}
	companionLive2dBundles map[string]CompanionLive2dBundleDto

	sweepCancel context.CancelFunc
	closeMu     sync.RWMutex
	closed      bool
	bgWG        sync.WaitGroup
	closeOnce   sync.Once
}

func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil {
		return nil, errors.New("officebridge: Store is required")
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if cfg.HeartbeatTimeout <= 0 {
		cfg.HeartbeatTimeout = DefaultHeartbeatTimeout
	}
	if cfg.RPCTimeout <= 0 {
		cfg.RPCTimeout = DefaultRPCTimeout
	}
	if cfg.SSETicketTTL <= 0 {
		cfg.SSETicketTTL = DefaultSSETicketTTL
	}
	if cfg.PairRateWindow <= 0 {
		cfg.PairRateWindow = DefaultPairRateWindow
	}
	if cfg.PairRateMaxAttempts <= 0 {
		cfg.PairRateMaxAttempts = DefaultPairRateMaxAttempts
	}
	if cfg.PairMaxFailures <= 0 {
		cfg.PairMaxFailures = DefaultPairMaxFailures
	}
	if cfg.PairLockoutDuration <= 0 {
		cfg.PairLockoutDuration = DefaultPairLockoutDuration
	}
	if cfg.SSEReplayBufferSize <= 0 {
		cfg.SSEReplayBufferSize = DefaultSSEReplayBufferSize
	}
	if cfg.SSESubscriberBuffer <= 0 {
		cfg.SSESubscriberBuffer = DefaultSSESubscriberBuffer
	}
	if cfg.SSESlowDropLimit <= 0 {
		cfg.SSESlowDropLimit = DefaultSSESlowDropLimit
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	return &Service{
		cfg:                      cfg,
		conns:                    make(map[string]*nodeConn),
		pendingRPC:               make(map[string]chan WireEnvelope),
		dispatches:               make(map[string]*activeDispatch),
		cancelledDispatches:      make(map[string]cancelledDispatchRecord),
		workSessions:             make(map[string]*activeWorkSession),
		remoteToolCallers:        make(map[string]string),
		trackedRecruitments:      make(map[string]trackedRecruitmentEvent),
		subscribers:              make(map[int64]*sseSubscriber),
		spaceSeq:                 make(map[string]int64),
		spaceReplay:              make(map[string][]SSEEvent),
		sseTickets:               make(map[string]sseTicketRecord),
		ipBuckets:                make(map[string]*pairRateBucket),
		channelBridges:           make(map[string]*ChannelBridgeDto),
		channelBridgeMessages:    make(map[string][]ChannelBridgeMessageDto),
		seenBridgeClientMsgIDs:   make(map[string]struct{}),
		companionLive2dBundles:   make(map[string]CompanionLive2dBundleDto),
		codeFails:                make(map[string]*pairRateBucket),
		groupCompanionAdder:      cfg.GroupCompanionAdder,
		conversationSpaceChecker: cfg.ConversationSpaceChecker,
		sessionValidator:         cfg.SessionValidator,
		spaceMemberChecker:       cfg.SpaceMemberChecker,
		p2pBroker:                cfg.P2PBroker,
	}, nil
}

// SetGroupCompanionAdder wires a callback for adding synced companions into Denv groups
// when Office triggers autonomous pull_companion / recruit_companion.
func (s *Service) SetGroupCompanionAdder(fn GroupCompanionAdder) {
	s.hookMu.Lock()
	s.groupCompanionAdder = fn
	s.hookMu.Unlock()
}

func (s *Service) getGroupCompanionAdder() GroupCompanionAdder {
	s.hookMu.RLock()
	fn := s.groupCompanionAdder
	s.hookMu.RUnlock()
	return fn
}

// SetGroupCompanionAdderWithChannel wires a channel+space-aware callback for adding synced
// companions into Denv groups when Office triggers autonomous pull_companion / recruit_companion.
func (s *Service) SetGroupCompanionAdderWithChannel(fn GroupCompanionAdderWithChannel) {
	s.hookMu.Lock()
	s.groupCompanionAdderWithChannel = fn
	s.hookMu.Unlock()
}

func (s *Service) getGroupCompanionAdderWithChannel() GroupCompanionAdderWithChannel {
	s.hookMu.RLock()
	fn := s.groupCompanionAdderWithChannel
	s.hookMu.RUnlock()
	return fn
}

// SetConversationSpaceChecker wires an optional additional checker verifying a conversation belongs to (channelID, spaceID).
func (s *Service) SetConversationSpaceChecker(fn ConversationSpaceChecker) {
	s.hookMu.Lock()
	s.conversationSpaceChecker = fn
	s.hookMu.Unlock()
}

func (s *Service) validateConversationInSpace(ctx context.Context, channelID, spaceID, conversationID string) error {
	if err := s.cfg.Store.ValidateConversationInSpace(ctx, channelID, spaceID, conversationID); err != nil {
		return err
	}
	s.hookMu.RLock()
	checker := s.conversationSpaceChecker
	s.hookMu.RUnlock()
	if checker != nil {
		if err := checker(ctx, channelID, spaceID, conversationID); err != nil {
			return ErrConversationAccess
		}
	}
	return nil
}

// Start launches the background heartbeat timeout sweeper.
func (s *Service) Start(ctx context.Context) {
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return
	}
	sweepCtx, cancel := context.WithCancel(ctx)
	s.sweepCancel = cancel
	s.bgWG.Add(1)
	s.closeMu.Unlock()

	interval := s.cfg.HeartbeatTimeout / 3
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	if interval > 10*time.Second {
		interval = 10 * time.Second
	}
	go func() {
		defer s.bgWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-sweepCtx.Done():
				return
			case <-ticker.C:
				s.SweepStaleNodes(sweepCtx)
				if err := s.sweepWorkSessions(sweepCtx); err != nil && sweepCtx.Err() == nil {
					log.Printf("sweep Office work sessions: %v", err)
				}
				s.sweepDispatches(sweepCtx)
			}
		}
	}()
}

func (s *Service) isClosed() bool {
	s.closeMu.RLock()
	closed := s.closed
	s.closeMu.RUnlock()
	return closed
}

// Close shuts down the sweeper, closes all live Office node WebSockets, waits for background
// handlers to finish, and closes owned storage.
func (s *Service) Close() error {
	var err error
	s.closeOnce.Do(func() {
		s.closeMu.Lock()
		s.closed = true
		sweepCancel := s.sweepCancel
		s.closeMu.Unlock()

		if sweepCancel != nil {
			sweepCancel()
		}
		s.connsMu.Lock()
		all := make([]*nodeConn, 0, len(s.conns))
		for _, c := range s.conns {
			all = append(all, c)
		}
		s.conns = make(map[string]*nodeConn)
		s.connsMu.Unlock()
		for _, c := range all {
			c.close(websocket.StatusGoingAway, "server shutting down")
			s.failWorkSessionsForConn(c)
		}
		s.bgWG.Wait()
		err = s.cfg.Store.Close()
	})
	return err
}

// --- Channel & Space Scoping Helpers (Denv P1-1, P1-3, P1-4) ---

func (s *Service) ValidateSpaceBelongsToChannel(ctx context.Context, channelID, spaceID string) error {
	return s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID)
}

func (s *Service) ResolveChannelSpaceIDs(ctx context.Context, channelID string) ([]string, error) {
	return s.cfg.Store.ResolveChannelSpaceIDs(ctx, channelID)
}

func (s *Service) VerifyNodeBelongsToChannel(ctx context.Context, channelID, nodeID string) (NodeRecord, error) {
	node, err := s.cfg.Store.GetNode(ctx, nodeID)
	if err != nil {
		return NodeRecord{}, err
	}
	if strings.TrimSpace(channelID) != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, node.SpaceID); err != nil {
			return NodeRecord{}, ErrForbidden
		}
	}
	return node, nil
}

// SweepStaleNodes disconnects any Office node whose last heartbeat exceeded HeartbeatTimeout
// and transitions the node and all its synced companions offline.
func (s *Service) SweepStaleNodes(ctx context.Context) {
	nowMs := s.cfg.Clock()
	timeoutMs := s.cfg.HeartbeatTimeout.Milliseconds()

	var stale []*nodeConn
	s.connsMu.RLock()
	for _, c := range s.conns {
		if nowMs-c.lastSeen() > timeoutMs {
			stale = append(stale, c)
		}
	}
	s.connsMu.RUnlock()

	for _, c := range stale {
		s.disconnectNodeConn(ctx, c, websocket.StatusPolicyViolation, "heartbeat timeout")
	}
}

func (s *Service) disconnectNodeConn(ctx context.Context, c *nodeConn, code websocket.StatusCode, reason string) {
	removed := false
	s.connsMu.Lock()
	if cur, ok := s.conns[c.nodeID]; ok && cur == c {
		delete(s.conns, c.nodeID)
		removed = true
	}
	s.connsMu.Unlock()

	c.close(code, reason)
	s.failWorkSessionsForConn(c)
	if removed {
		nowMs := s.cfg.Clock()
		_ = s.cfg.Store.SetNodeCompanionsOffline(ctx, c.nodeID, nowMs)
		s.failDispatchesForNode(c.nodeID, "office_node_offline", "TinadecOffice node disconnected before completing the response.")
		s.publishSSE(c.spaceID, "office.node_status", map[string]any{
			"node_id":  c.nodeID,
			"space_id": c.spaceID,
			"online":   false,
			"reason":   reason,
		})
	}
}

func (s *Service) isNodeOnline(nodeID string) bool {
	s.connsMu.RLock()
	c, ok := s.conns[nodeID]
	s.connsMu.RUnlock()
	if !ok || c == nil {
		return false
	}
	nowMs := s.cfg.Clock()
	return nowMs-c.lastSeen() <= s.cfg.HeartbeatTimeout.Milliseconds()
}

func (s *Service) getNodeConn(nodeID string) (*nodeConn, bool) {
	s.connsMu.RLock()
	c, ok := s.conns[nodeID]
	s.connsMu.RUnlock()
	return c, ok
}

// --- Pairing (with >=100-bit entropy & per-IP / per-code rate limit + failure lockout — P1-6) ---

func (s *Service) GeneratePairingCode(ctx context.Context, spaceID, createdBy, label string, ttlSeconds int, baseURL string) (PairingCodeDto, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return PairingCodeDto{}, NewBridgeError(http.StatusBadRequest, "validation_error", "space_id is required")
	}
	ttl := DefaultPairingTTL
	if ttlSeconds > 0 {
		if ttlSeconds < 60 {
			ttlSeconds = 60
		}
		if ttlSeconds > 86400 {
			ttlSeconds = 86400
		}
		ttl = time.Duration(ttlSeconds) * time.Second
	}
	nowMs := s.cfg.Clock()
	expiresAt := nowMs + ttl.Milliseconds()
	code := generateHighEntropyPairingCode()

	rec := PairingCodeRecord{
		Code:      code,
		SpaceID:   spaceID,
		Label:     strings.TrimSpace(label),
		CreatedBy: createdBy,
		ExpiresAt: expiresAt,
		CreatedAt: nowMs,
	}
	if err := s.cfg.Store.CreatePairingCode(ctx, rec); err != nil {
		return PairingCodeDto{}, err
	}
	serverURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if serverURL == "" {
		serverURL = strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	}
	wsURL := buildWSURL(serverURL)
	return PairingCodeDto{
		Code:      code,
		SpaceID:   spaceID,
		ServerURL: serverURL,
		WSURL:     wsURL,
		ExpiresAt: expiresAt,
		CreatedAt: nowMs,
	}, nil
}

func (s *Service) RedeemPairingCode(ctx context.Context, req PairNodeRequest, baseURL string) (PairNodeResponse, error) {
	return s.RedeemPairingCodeWithIP(ctx, "", req, baseURL)
}

func (s *Service) RedeemPairingCodeWithIP(ctx context.Context, clientIP string, req PairNodeRequest, baseURL string) (PairNodeResponse, error) {
	nowMs := s.cfg.Clock()
	ipKey := normalizeClientIP(clientIP)
	code := normalizePairingCode(req.Code)

	if err := s.checkPairRateAndLockout(ipKey, code, nowMs); err != nil {
		return PairNodeResponse{}, err
	}

	if code == "" {
		s.recordPairFailure(ipKey, code, nowMs)
		return PairNodeResponse{}, ErrInvalidPairingCode
	}
	nodeName := strings.TrimSpace(req.NodeName)
	if nodeName == "" {
		nodeName = "TinadecOffice Node"
	}
	hostLabel := strings.TrimSpace(req.HostLabel)
	if hostLabel == "" {
		hostLabel = nodeName
	}

	pairing, err := s.cfg.Store.ConsumePairingCode(ctx, code, nowMs)
	if err != nil {
		s.recordPairFailure(ipKey, code, nowMs)
		return PairNodeResponse{}, err
	}

	s.recordPairSuccess(ipKey, code)

	nodeID := "ofn_" + randomHex(12)
	nodeToken := "oft_" + randomHex(32)
	tokenHash := hashToken(nodeToken)
	var tokenExpiresAt int64
	if s.cfg.NodeTokenTTL > 0 {
		tokenExpiresAt = nowMs + s.cfg.NodeTokenTTL.Milliseconds()
	}

	nodeRec := NodeRecord{
		NodeID:          nodeID,
		NodeName:        nodeName,
		HostLabel:       hostLabel,
		GatewayURL:      strings.TrimRight(strings.TrimSpace(req.GatewayURL), "/"),
		TokenHash:       tokenHash,
		SpaceID:         pairing.SpaceID,
		OwnerUserID:     strings.TrimSpace(pairing.CreatedBy),
		NodeKind:        strings.TrimSpace(req.NodeKind),
		OS:              strings.TrimSpace(req.OS),
		Arch:            strings.TrimSpace(req.Arch),
		ProtocolVersion: req.ProtocolVersion,
		Capabilities:    req.Capabilities,
		TokenCreatedAt:  nowMs,
		TokenExpiresAt:  tokenExpiresAt,
		RevokedAt:       0,
		TokenGeneration: 1,
		Paused:          false,
		Version:         strings.TrimSpace(req.Version),
		LastSeenAt:      nowMs,
		CreatedAt:       nowMs,
		UpdatedAt:       nowMs,
	}
	if err := s.cfg.Store.UpsertNode(ctx, nodeRec); err != nil {
		return PairNodeResponse{}, err
	}

	spaceName := pairing.SpaceID
	if s.cfg.AppStore != nil {
		if chID, err := s.cfg.Store.LookupSpaceChannelID(ctx, pairing.SpaceID); err == nil {
			if ch, chErr := s.cfg.AppStore.GetChannel(ctx, chID); chErr == nil && ch.Name != "" {
				spaceName = ch.Name
			}
		}
	}

	serverURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if serverURL == "" {
		serverURL = strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	}
	wsURL := buildWSURL(serverURL)

	s.publishSSE(pairing.SpaceID, "office.node_status", map[string]any{
		"node_id":   nodeID,
		"node_name": nodeName,
		"space_id":  pairing.SpaceID,
		"online":    false,
		"paused":    false,
		"paired":    true,
	})

	return PairNodeResponse{
		NodeID:              nodeID,
		NodeToken:           nodeToken,
		SpaceID:             pairing.SpaceID,
		SpaceName:           spaceName,
		WSURL:               wsURL,
		HeartbeatIntervalMs: s.cfg.HeartbeatInterval.Milliseconds(),
	}, nil
}

// PairAuthorizedNode creates a dedicated Office node credential for an already-authenticated
// Lincube/Official user (via Official-signed pair_ticket JWT) without requiring a manual pairing code.
func (s *Service) PairAuthorizedNode(ctx context.Context, spaceID, ownerUserID string, req PairNodeRequest, baseURL string) (PairNodeResponse, error) {
	spaceID = strings.TrimSpace(spaceID)
	ownerUserID = strings.TrimSpace(ownerUserID)
	if spaceID == "" || ownerUserID == "" {
		return PairNodeResponse{}, ErrInvalidPairingCode
	}
	nowMs := s.cfg.Clock()
	nodeName := strings.TrimSpace(req.NodeName)
	if nodeName == "" {
		nodeName = "TinadecOffice Node"
	}
	hostLabel := strings.TrimSpace(req.HostLabel)
	if hostLabel == "" {
		hostLabel = nodeName
	}

	nodeID := "ofn_" + randomHex(12)
	nodeToken := "oft_" + randomHex(32)
	tokenHash := hashToken(nodeToken)
	var tokenExpiresAt int64
	if s.cfg.NodeTokenTTL > 0 {
		tokenExpiresAt = nowMs + s.cfg.NodeTokenTTL.Milliseconds()
	}

	nodeRec := NodeRecord{
		NodeID:          nodeID,
		NodeName:        nodeName,
		HostLabel:       hostLabel,
		GatewayURL:      strings.TrimRight(strings.TrimSpace(req.GatewayURL), "/"),
		TokenHash:       tokenHash,
		SpaceID:         spaceID,
		OwnerUserID:     ownerUserID,
		NodeKind:        strings.TrimSpace(req.NodeKind),
		OS:              strings.TrimSpace(req.OS),
		Arch:            strings.TrimSpace(req.Arch),
		ProtocolVersion: req.ProtocolVersion,
		Capabilities:    req.Capabilities,
		TokenCreatedAt:  nowMs,
		TokenExpiresAt:  tokenExpiresAt,
		RevokedAt:       0,
		TokenGeneration: 1,
		Paused:          false,
		Version:         strings.TrimSpace(req.Version),
		LastSeenAt:      nowMs,
		CreatedAt:       nowMs,
		UpdatedAt:       nowMs,
	}
	if err := s.cfg.Store.UpsertNode(ctx, nodeRec); err != nil {
		return PairNodeResponse{}, err
	}

	spaceName := spaceID
	if s.cfg.AppStore != nil {
		if chID, err := s.cfg.Store.LookupSpaceChannelID(ctx, spaceID); err == nil {
			if ch, chErr := s.cfg.AppStore.GetChannel(ctx, chID); chErr == nil && ch.Name != "" {
				spaceName = ch.Name
			}
		}
	}

	serverURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if serverURL == "" {
		serverURL = strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	}
	wsURL := buildWSURL(serverURL)

	s.publishSSE(spaceID, "office.node_status", map[string]any{
		"node_id":   nodeID,
		"node_name": nodeName,
		"space_id":  spaceID,
		"online":    false,
		"paused":    false,
		"paired":    true,
	})

	return PairNodeResponse{
		NodeID:              nodeID,
		NodeToken:           nodeToken,
		SpaceID:             spaceID,
		SpaceName:           spaceName,
		WSURL:               wsURL,
		HeartbeatIntervalMs: s.cfg.HeartbeatInterval.Milliseconds(),
	}, nil
}

func (s *Service) checkPairRateAndLockout(ipKey, code string, nowMs int64) error {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()

	windowMs := s.cfg.PairRateWindow.Milliseconds()
	if ipKey != "" {
		b := s.ipBuckets[ipKey]
		if b == nil {
			b = &pairRateBucket{}
			s.ipBuckets[ipKey] = b
		}
		if b.lockedUntil > nowMs {
			return ErrPairingLockedOut
		}
		// Prune attempts outside the sliding window.
		cutoff := nowMs - windowMs
		kept := b.attempts[:0]
		for _, ts := range b.attempts {
			if ts >= cutoff {
				kept = append(kept, ts)
			}
		}
		b.attempts = kept
		if len(b.attempts) >= s.cfg.PairRateMaxAttempts {
			return ErrPairingRateLimited
		}
		b.attempts = append(b.attempts, nowMs)
	}

	if code != "" {
		if cb := s.codeFails[code]; cb != nil && cb.lockedUntil > nowMs {
			return ErrPairingLockedOut
		}
	}
	return nil
}

func (s *Service) recordPairFailure(ipKey, code string, nowMs int64) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()

	lockMs := s.cfg.PairLockoutDuration.Milliseconds()
	if ipKey != "" {
		b := s.ipBuckets[ipKey]
		if b == nil {
			b = &pairRateBucket{}
			s.ipBuckets[ipKey] = b
		}
		b.failures++
		if b.failures >= s.cfg.PairMaxFailures {
			b.lockedUntil = nowMs + lockMs
		}
	}
	if code != "" {
		cb := s.codeFails[code]
		if cb == nil {
			cb = &pairRateBucket{}
			s.codeFails[code] = cb
		}
		cb.failures++
		if cb.failures >= s.cfg.PairMaxFailures {
			cb.lockedUntil = nowMs + lockMs
		}
	}
}

func (s *Service) recordPairSuccess(ipKey, code string) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if ipKey != "" {
		if b := s.ipBuckets[ipKey]; b != nil {
			b.failures = 0
			b.lockedUntil = 0
		}
	}
	if code != "" {
		delete(s.codeFails, code)
	}
}

// --- Single-Use SSE Tickets (Denv P2-11 + Phase 2 Pillar 5.1) ---

func (s *Service) IssueSSETicket(channelID, userID, spaceID string) SSETicketDto {
	return s.IssueSSETicketWithSession(channelID, userID, spaceID, "", 0, "office_bridge:events")
}

func (s *Service) ConsumeSSETicket(ticket string) (channelID, userID, spaceID string, err error) {
	info, err := s.ConsumeSSETicketRecord(ticket)
	if err != nil {
		return "", "", "", err
	}
	return info.ChannelID, info.UserID, info.SpaceID, nil
}

// --- WebSocket Hub for Office Nodes (Strict Origin Validation — Denv P2-12) ---

func parseValidBridgeWSOrigin(origin string) (*url.URL, bool) {
	if origin == "" || strings.ContainsAny(origin, "\r\n?#") {
		return nil, false
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return nil, false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, false
	}
	if parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, false
	}
	return parsed, true
}

func (s *Service) isWSOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Native / non-browser Office Core ClientWebSocket sends no Origin header.
		return true
	}
	parsed, ok := parseValidBridgeWSOrigin(origin)
	if !ok {
		return false
	}
	if len(s.cfg.OriginPatterns) > 0 {
		lowerHost := strings.ToLower(parsed.Host)
		lowerOrigin := strings.ToLower(strings.TrimRight(origin, "/"))
		for _, pat := range s.cfg.OriginPatterns {
			p := strings.ToLower(strings.TrimRight(strings.TrimSpace(pat), "/"))
			if p == "" {
				continue
			}
			if strings.Contains(p, "://") {
				if matched, mErr := path.Match(p, lowerOrigin); mErr == nil && matched {
					return true
				}
				if p == lowerOrigin {
					return true
				}
				continue
			}
			if matched, mErr := path.Match(p, lowerHost); mErr == nil && matched {
				return true
			}
		}
		return false
	}
	// Default: allow ONLY exact same-host browser Origin; reject arbitrary cross-site browser origins.
	return strings.EqualFold(parsed.Host, strings.TrimSpace(r.Host))
}

func (s *Service) ServeNodeWS(w http.ResponseWriter, r *http.Request) {
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		http.Error(w, "service closing", http.StatusServiceUnavailable)
		return
	}
	s.bgWG.Add(1)
	s.closeMu.RUnlock()
	defer s.bgWG.Done()

	if !s.isWSOriginAllowed(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}

	nodeID := strings.TrimSpace(r.URL.Query().Get("node_id"))
	token := extractNodeWSTokenFromRequest(r)
	if nodeID == "" || token == "" {
		http.Error(w, "missing node_id or bearer token", http.StatusUnauthorized)
		return
	}

	node, err := s.cfg.Store.GetNode(r.Context(), nodeID)
	if err != nil {
		http.Error(w, "unknown office node", http.StatusUnauthorized)
		return
	}
	if !verifyTokenHash(token, node.TokenHash) {
		http.Error(w, "invalid office node token", http.StatusUnauthorized)
		return
	}
	nowMs := s.cfg.Clock()
	if node.RevokedAt > 0 {
		http.Error(w, "office node token revoked", http.StatusUnauthorized)
		return
	}
	if node.TokenExpiresAt > 0 && nowMs > node.TokenExpiresAt {
		http.Error(w, "office node token expired", http.StatusUnauthorized)
		return
	}
	if node.Paused {
		http.Error(w, "office node is paused", http.StatusForbidden)
		return
	}

	acceptOpts := &websocket.AcceptOptions{}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		// Origin already passed strict isWSOriginAllowed(r) validation above; pass exact host to coder/websocket
		// so scheme-prefixed OriginPatterns (e.g. "http://127.0.0.1:*") work without InsecureSkipVerify.
		if parsed, pErr := url.Parse(origin); pErr == nil && parsed.Host != "" {
			acceptOpts.OriginPatterns = []string{parsed.Host}
		}
	}
	// Never set InsecureSkipVerify = true!
	ws, err := websocket.Accept(w, r, acceptOpts)
	if err != nil {
		return
	}
	ws.SetReadLimit(4 << 20)

	connCtx, cancel := context.WithCancel(r.Context())
	nc := &nodeConn{
		nodeID:   node.NodeID,
		spaceID:  node.SpaceID,
		ws:       ws,
		ctx:      connCtx,
		cancel:   cancel,
		sendCh:   make(chan []byte, 256),
		lastPong: nowMs,
	}

	s.connsMu.Lock()
	if s.isClosed() {
		s.connsMu.Unlock()
		nc.close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	// Re-validate node existence and active credentials from the authoritative store WHILE
	// holding s.connsMu. All destructive lifecycle mutations (UnbindNode, RevokeNode,
	// SetNodePaused(true)) commit to the store BEFORE acquiring s.connsMu to disconnect,
	// eliminating any TOCTOU window between websocket.Accept and s.conns registration.
	curNode, curErr := s.cfg.Store.GetNode(r.Context(), node.NodeID)
	recheckNowMs := s.cfg.Clock()
	if curErr != nil ||
		!verifyTokenHash(token, curNode.TokenHash) ||
		curNode.RevokedAt > 0 ||
		curNode.Paused ||
		(curNode.TokenExpiresAt > 0 && recheckNowMs > curNode.TokenExpiresAt) {
		s.connsMu.Unlock()
		nc.close(websocket.StatusPolicyViolation, "office node unbound, revoked, paused, or expired")
		return
	}
	node = curNode
	prev := s.conns[node.NodeID]
	s.conns[node.NodeID] = nc
	s.connsMu.Unlock()
	if prev != nil && prev != nc {
		prev.close(websocket.StatusGoingAway, "superseded by new connection")
	}
	if nc.ctx.Err() != nil {
		return
	}

	_ = s.cfg.Store.TouchNodeLastSeen(r.Context(), node.NodeID, nowMs)
	s.publishSSE(node.SpaceID, "office.node_status", map[string]any{
		"node_id":   node.NodeID,
		"node_name": node.NodeName,
		"space_id":  node.SpaceID,
		"online":    true,
		"paused":    node.Paused,
	})

	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		s.nodeWriteLoop(nc)
	}()
	_ = s.sendFrame(nc, FrameTypeNodeWelcome, "", NodeWelcomePayload{
		NodeID:              node.NodeID,
		SpaceID:             node.SpaceID,
		Paused:              node.Paused,
		HeartbeatIntervalMs: s.cfg.HeartbeatInterval.Milliseconds(),
	})

	defer s.disconnectNodeConn(context.Background(), nc, websocket.StatusNormalClosure, "connection closed")

	for {
		readTimeout := s.cfg.HeartbeatTimeout + 5*time.Second
		readCtx, rCancel := context.WithTimeout(connCtx, readTimeout)
		_, data, rErr := ws.Read(readCtx)
		rCancel()
		if rErr != nil {
			return
		}
		var env WireEnvelope
		if uErr := json.Unmarshal(data, &env); uErr != nil {
			continue
		}
		nc.touch(s.cfg.Clock())
		s.handleNodeFrame(connCtx, nc, env)
	}
}

func (s *Service) nodeWriteLoop(nc *nodeConn) {
	for raw := range nc.sendCh {
		writeCtx, cancel := context.WithTimeout(nc.ctx, 10*time.Second)
		err := nc.ws.Write(writeCtx, websocket.MessageText, raw)
		cancel()
		if err != nil {
			nc.close(websocket.StatusGoingAway, "write failed")
			return
		}
	}
}

func (s *Service) sendFrame(nc *nodeConn, frameType, id string, payload any) error {
	var rawPayload json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		rawPayload = b
	}
	env := WireEnvelope{
		Type:    frameType,
		ID:      id,
		TS:      s.cfg.Clock(),
		Payload: rawPayload,
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if !nc.enqueue(raw) {
		return ErrNodeOffline
	}
	return nil
}

// validateBoundDispatchLocked verifies the frozen 5-tuple (dispatch_id, node_id, space_id, conversation_id, companion_id)
// against the active non-cancelled dispatch and the authenticated WebSocket connection (Denv P1-2 + Pillar 5.1).
func (s *Service) validateBoundDispatchLocked(nc *nodeConn, dispatchID, convID, compID string) (*activeDispatch, bool) {
	if dispatchID == "" {
		return nil, false
	}
	if _, cancelled := s.cancelledDispatches[dispatchID]; cancelled {
		return nil, false
	}
	d, ok := s.dispatches[dispatchID]
	if !ok || d == nil || d.cancelled {
		return nil, false
	}
	if d.nodeID != nc.nodeID || d.spaceID != nc.spaceID {
		return nil, false
	}
	if convID != "" && d.conversationID != convID {
		return nil, false
	}
	if compID != "" && d.companionID != compID {
		return nil, false
	}
	return d, true
}

func (s *Service) sweepDispatches(ctx context.Context) {
	if s.cfg.AppStore == nil {
		return
	}
	s.dispMu.Lock()
	var active []string
	for id, d := range s.dispatches {
		if d.persistent {
			active = append(active, id)
		}
	}
	s.dispMu.Unlock()
	if err := s.cfg.AppStore.Dispatches().SweepOffice(ctx, active, s.cfg.Clock()); err != nil && ctx.Err() == nil {
		log.Printf("sweep Office dispatches: %v", err)
	}
}

func (s *Service) recordStatus(d *activeDispatch, status protocol.AgentDispatchStatus, code string) {
	if !d.persistent {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.cfg.AppStore.Dispatches().OfficeEvent(ctx, d.dispatchID, status, code, s.cfg.Clock()); err != nil {
		log.Printf("record Office dispatch %s: %v", d.dispatchID, err)
	}
}

func (s *Service) handleNodeFrame(ctx context.Context, nc *nodeConn, env WireEnvelope) {
	nowMs := s.cfg.Clock()
	switch env.Type {
	case FrameTypePing:
		_ = s.cfg.Store.TouchNodeLastSeen(ctx, nc.nodeID, nowMs)
		_ = s.sendFrame(nc, FrameTypePong, env.ID, map[string]any{"ts": nowMs})

	case FrameTypeNodeHello:
		var p NodeHelloPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			_ = s.cfg.Store.UpdateNodeHelloMeta(ctx, nc.nodeID, p, nowMs)
		}
		s.publishSSE(nc.spaceID, "office.node_status", map[string]any{
			"node_id":          nc.nodeID,
			"node_name":        p.NodeName,
			"space_id":         nc.spaceID,
			"node_kind":        p.NodeKind,
			"os":               p.OS,
			"arch":             p.Arch,
			"protocol_version": p.ProtocolVersion,
			"capabilities":     p.Capabilities,
			"online":           true,
		})

	case FrameTypeRosterSync:
		var p RosterSyncPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return
		}
		node, err := s.cfg.Store.GetNode(ctx, nc.nodeID)
		if err != nil {
			return
		}
		records := make([]CompanionRecord, 0, len(p.Companions))
		for _, item := range p.Companions {
			syncEnabled := true
			if item.SyncEnabled != nil {
				syncEnabled = *item.SyncEnabled
			}
			records = append(records, CompanionRecord{
				CompanionID:     strings.TrimSpace(item.CompanionID),
				NodeID:          nc.nodeID,
				SpaceID:         node.SpaceID,
				Name:            strings.TrimSpace(item.Name),
				Avatar:          strings.TrimSpace(item.Avatar),
				RoleSummary:     strings.TrimSpace(item.RoleSummary),
				Capabilities:    item.Capabilities,
				Online:          item.Online && syncEnabled && !node.Paused,
				Paused:          item.Paused,
				RecruitmentMode: item.RecruitmentMode,
				SyncEnabled:     syncEnabled,
				UpdatedAt:       nowMs,
			})
		}
		if err := s.cfg.Store.SyncCompanions(ctx, nc.nodeID, node.SpaceID, p.Full, records, nowMs); err != nil {
			return
		}
		_ = s.cfg.Store.TouchNodeLastSeen(ctx, nc.nodeID, nowMs)
		synced, _ := s.ListCompanions(ctx, node.SpaceID, nc.nodeID, true, false)
		s.publishSSE(node.SpaceID, "office.roster_sync", map[string]any{
			"node_id":    nc.nodeID,
			"space_id":   node.SpaceID,
			"companions": synced,
		})
		go s.DrainQueuedDispatches(context.Background(), nc.nodeID)
		if hooks := s.getWorkSessionHooks(); hooks.OnNodeOnline != nil {
			if chID, chErr := s.cfg.Store.LookupSpaceChannelID(ctx, node.SpaceID); chErr == nil && chID != "" {
				go hooks.OnNodeOnline(context.Background(), chID, node.SpaceID, nc.nodeID)
			}
		}

	case FrameTypeCompanionCreated, FrameTypeRecruitmentDecisionResult:
		s.resolveRPC(env)

	case FrameTypeChatThinking:
		var p ChatThinkingPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.dispMu.Lock()
		d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
		started := ok && !d.started
		if ok {
			d.started = true
			p.ConversationID = d.conversationID
			p.CompanionID = d.companionID
			p.TopicID = d.topicID
		}
		s.dispMu.Unlock()
		if !ok {
			return
		}
		if started {
			s.recordStatus(d, protocol.AgentDispatchStatusRunning, "")
		}
		s.publishSSETagged(nc.spaceID, p.ConversationID, p.DispatchID, "office.chat_thinking", p)

	case FrameTypeChatDelta:
		var p ChatDeltaPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.dispMu.Lock()
		d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
		started := ok && !d.started
		if ok {
			d.started = true
			d.accumulated.WriteString(p.Delta)
			p.ConversationID = d.conversationID
			p.CompanionID = d.companionID
			p.TopicID = d.topicID
		}
		s.dispMu.Unlock()
		if !ok {
			return
		}
		if started {
			s.recordStatus(d, protocol.AgentDispatchStatusRunning, "")
		}
		s.publishSSETagged(nc.spaceID, p.ConversationID, p.DispatchID, "office.chat_delta", p)

	case FrameTypeChatToolEvent:
		var p ChatToolEventPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.handleChatToolEvent(ctx, nc, p)

	case FrameTypeChatDiffApproval:
		var p ChatDiffApprovalPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.handleChatDiffApproval(ctx, nc, p)

	case FrameTypeDiffDecisionResult:
		var p DiffDecisionResultPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.handleDiffDecisionResult(ctx, nc, p)

	case FrameTypeChatWorkSession:
		var p ChatWorkSessionPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.dispMu.Lock()
		d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
		started := ok && !d.started
		if ok {
			d.started = true
			d.workSessions = upsertWorkSessionCard(d.workSessions, WorkSessionCardDto{
				SessionID: p.SessionID,
				Title:     p.Title,
				Status:    p.Status,
				Summary:   p.Summary,
				Payload:   p.Payload,
			})
			p.ConversationID = d.conversationID
			p.CompanionID = d.companionID
			p.TopicID = d.topicID
		}
		s.dispMu.Unlock()
		if !ok {
			return
		}
		if started {
			s.recordStatus(d, protocol.AgentDispatchStatusRunning, "")
		}
		s.publishSSETagged(nc.spaceID, p.ConversationID, p.DispatchID, "office.chat_work_session", p)

	case FrameTypeChatRecruitment:
		var p ChatRecruitmentPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.handleChatRecruitment(ctx, nc, p)

	case FrameTypeGroupAddCompanion:
		var p GroupAddCompanionPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		// Verify companion belongs to this authenticated node & space AND conversation_id belongs to
		// BOTH nc.spaceID and its owning channelID before mutating Denv group membership!
		if p.ConversationID == "" || p.CompanionID == "" || strings.HasPrefix(p.ConversationID, "dm_") {
			return
		}
		if _, err := s.cfg.Store.GetCompanion(ctx, nc.nodeID, p.CompanionID); err != nil {
			return
		}
		ownerChannelID, chErr := s.cfg.Store.LookupSpaceChannelID(ctx, nc.spaceID)
		if chErr != nil || ownerChannelID == "" {
			return
		}
		if err := s.validateConversationInSpace(ctx, ownerChannelID, nc.spaceID, p.ConversationID); err != nil {
			return
		}
		if p.DispatchID != "" {
			s.dispMu.Lock()
			d, ok := s.dispatches[p.DispatchID]
			valid := ok && d != nil && d.nodeID == nc.nodeID && d.spaceID == nc.spaceID && d.conversationID == p.ConversationID
			s.dispMu.Unlock()
			if !valid {
				return
			}
		}
		if adderCh := s.getGroupCompanionAdderWithChannel(); adderCh != nil {
			_ = adderCh(ctx, ownerChannelID, nc.spaceID, p.ConversationID, p.CompanionID)
		} else if adder := s.getGroupCompanionAdder(); adder != nil {
			_ = adder(ctx, nc.spaceID, p.ConversationID, p.CompanionID)
		}
		s.publishSSE(nc.spaceID, "office.group_add_companion", p)

	case FrameTypeChatComplete:
		var p ChatCompletePayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleChatComplete(ctx, nc, p)
		}

	case FrameTypeNodeManifestSync:
		var p protocol.NodeManifestSyncPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleNodeManifestSync(ctx, nc, p)
		}

	case FrameTypeSessionDelta:
		var p protocol.SessionDeltaPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleSessionDelta(ctx, nc, p)
		}

	case FrameTypeSessionProgress:
		var p protocol.SessionProgressPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleSessionProgress(ctx, nc, p)
		}

	case FrameTypeSessionArtifact:
		var p protocol.SessionArtifactPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleSessionArtifact(ctx, nc, p)
		}

	case FrameTypeSessionComplete:
		var p protocol.SessionCompletePayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleSessionComplete(ctx, nc, p)
		}

	case FrameTypeSessionError:
		var p protocol.SessionErrorPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleSessionError(ctx, nc, p)
		}

	case FrameTypeInteractionGateRequested:
		var p protocol.InteractionGateRequestedPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleInteractionGateRequested(ctx, nc, p)
		}

	case FrameTypeInteractionGateResult:
		var p protocol.InteractionGateResultPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleInteractionGateResult(ctx, nc, p)
		}

	case FrameTypeToolRemoteInvoke:
		s.handleToolRemoteInvoke(ctx, nc, env)

	case FrameTypeToolRemoteResult:
		s.handleToolRemoteResult(ctx, nc, env)

	case FrameTypeP2POffer:
		var p protocol.P2pOfferPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleP2POffer(ctx, nc, p)
		}

	case FrameTypeP2PAnswer:
		var p protocol.P2pAnswerPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleP2PAnswer(ctx, nc, p)
		}

	case FrameTypeP2PICE:
		var p protocol.P2pIcePayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleP2PICE(ctx, nc, p)
		}

	case FrameTypeChannelBridgeOpen:
		var p ChannelBridgeOpenPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleChannelBridgeOpen(ctx, nc, p)
		}

	case FrameTypeChannelBridgeMessage:
		var p ChannelBridgeMessagePayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleChannelBridgeMessage(ctx, nc, p)
		}

	case FrameTypeChannelBridgeTopicSync:
		var p ChannelBridgeTopicSyncPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleChannelBridgeTopicSync(ctx, nc, p)
		}

	case FrameTypeChannelBridgeClose:
		var p ChannelBridgeClosePayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleChannelBridgeClose(ctx, nc, p)
		}

	case FrameTypeCompanionLive2dSync:
		var p CompanionLive2dSyncPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			s.handleCompanionLive2dSync(ctx, nc, p)
		}

	case FrameTypeChatError:
		var p ChatErrorPayload
		if json.Unmarshal(env.Payload, &p) != nil {
			return
		}
		s.dispMu.Lock()
		d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
		if ok {
			p.ConversationID = d.conversationID
			p.CompanionID = d.companionID
			p.TopicID = d.topicID
			delete(s.dispatches, p.DispatchID)
		}
		s.dispMu.Unlock()
		if !ok {
			return
		}
		s.recordStatus(d, protocol.AgentDispatchStatusFailed, p.Code)
		s.publishSSETagged(nc.spaceID, p.ConversationID, p.DispatchID, "office.chat_error", p)
	}
}

func (s *Service) handleChatRecruitment(ctx context.Context, nc *nodeConn, p ChatRecruitmentPayload) {
	if p.DispatchID != "" {
		s.dispMu.Lock()
		d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
		if ok {
			d.recruitmentEvents = upsertRecruitmentCard(d.recruitmentEvents, p.Event)
			p.ConversationID = d.conversationID
			p.CompanionID = d.companionID
			p.TopicID = d.topicID
		}
		s.dispMu.Unlock()
		if !ok {
			return
		}
	} else {
		// Async recruitment event outside an active dispatch (Office P2-1 + Round 2 P1):
		// verify actor companion belongs to this node AND conversation_id belongs to (ownerChannelID, nc.spaceID)!
		actorCompID := strings.TrimSpace(p.CompanionID)
		if actorCompID == "" {
			actorCompID = strings.TrimSpace(p.Event.ActorCompanionID)
		}
		if actorCompID == "" || p.ConversationID == "" {
			return
		}
		if _, err := s.cfg.Store.GetCompanion(ctx, nc.nodeID, actorCompID); err != nil {
			return
		}
		ownerChannelID, chErr := s.cfg.Store.LookupSpaceChannelID(ctx, nc.spaceID)
		if chErr != nil || ownerChannelID == "" {
			return
		}
		if err := s.validateConversationInSpace(ctx, ownerChannelID, nc.spaceID, p.ConversationID); err != nil {
			return
		}
	}

	if p.Event.EventID != "" {
		s.recMu.Lock()
		prev := s.trackedRecruitments[p.Event.EventID]
		prev.EventID = p.Event.EventID
		prev.NodeID = nc.nodeID
		prev.SpaceID = nc.spaceID
		prev.ConversationID = p.ConversationID
		prev.TopicID = p.TopicID
		prev.CompanionID = p.CompanionID
		prev.Card = p.Event
		s.trackedRecruitments[p.Event.EventID] = prev
		s.recMu.Unlock()

		// For async updates (empty dispatch_id or post-completion status changes), also upsert into
		// the matching persisted message in Denv's real message store so status changes survive reloads!
		if p.DispatchID == "" && prev.MessageID != "" {
			s.upsertRecruitmentCardOnPersistedMessage(ctx, nc.spaceID, p.ConversationID, prev.MessageID, p.Event)
		}
	}

	s.publishSSETagged(nc.spaceID, p.ConversationID, p.DispatchID, "office.chat_recruitment", p)
}

func (s *Service) upsertRecruitmentCardOnPersistedMessage(ctx context.Context, spaceID, convID, msgID string, card RecruitmentCardDto) {
	if s.cfg.AppStore == nil || convID == "" || msgID == "" || strings.HasPrefix(convID, "dm_") {
		return
	}
	chID, err := s.cfg.Store.LookupSpaceChannelID(ctx, spaceID)
	if err != nil {
		chID = spaceID
	}
	msg, err := s.cfg.AppStore.GetMessageByID(ctx, chID, msgID)
	if err != nil {
		return
	}
	payload := map[string]json.RawMessage{}
	for k, v := range msg.PayloadJSON {
		payload[k] = v
	}
	var cards []RecruitmentCardDto
	if raw, ok := payload["recruitment_events"]; ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &cards)
	}
	cards = upsertRecruitmentCard(cards, card)
	if encoded, err := json.Marshal(cards); err == nil {
		payload["recruitment_events"] = encoded
	}
	updated, err := s.cfg.AppStore.UpdateMessageBody(ctx, chID, msgID, msg.BodyText, payload, s.cfg.Clock())
	if err == nil && s.cfg.Broadcaster != nil {
		cidCopy := chID
		dtoCopy := updated
		s.cfg.Broadcaster.BroadcastIMEvent(chID, convID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageUpdated,
			ChannelID:      &cidCopy,
			ConversationID: convID,
			Seq:            updated.Seq,
			Message:        &dtoCopy,
		})
	}
}

func (s *Service) handleChatComplete(ctx context.Context, nc *nodeConn, p ChatCompletePayload) {
	s.dispMu.Lock()
	disp, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
	if ok {
		delete(s.dispatches, p.DispatchID)
	}
	s.dispMu.Unlock()
	if !ok || disp == nil {
		// Drop unbound or spoofed chat.complete frame strictly (Denv P1-2).
		return
	}

	// The authenticated completion is already ours. A simultaneous node
	// disconnect must not cancel the write or leave the read loop stuck.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	finalText := strings.TrimSpace(p.Text)
	if finalText == "" {
		finalText = strings.TrimSpace(disp.accumulated.String())
	}

	spaceID := disp.spaceID
	channelID := disp.channelID
	if channelID == "" {
		channelID, _ = s.cfg.Store.LookupSpaceChannelID(ctx, spaceID)
		if channelID == "" {
			channelID = spaceID
		}
	}
	convID := disp.conversationID
	topicID := disp.topicID
	companionID := disp.companionID
	companionName := disp.companionName
	companionAvatar := disp.companionAvatar

	workSessions := append([]WorkSessionCardDto(nil), disp.workSessions...)
	for _, ws := range p.WorkSessions {
		workSessions = upsertWorkSessionCard(workSessions, ws)
	}
	recruitmentEvents := append([]RecruitmentCardDto(nil), disp.recruitmentEvents...)
	for _, ev := range p.RecruitmentEvents {
		recruitmentEvents = upsertRecruitmentCard(recruitmentEvents, ev)
	}
	nowMsComplete := s.cfg.Clock()
	toolTrace := append([]ToolTraceEntry(nil), disp.toolTrace...)
	for _, te := range p.ToolTrace {
		toolTrace, _ = upsertToolTraceEntry(toolTrace, sanitizeToolTraceEntry(te, nowMsComplete))
	}
	diffApprovals := append([]DiffApprovalDto(nil), disp.diffApprovals...)

	if companionName == "" {
		if comp, err := s.cfg.Store.GetCompanion(ctx, nc.nodeID, companionID); err == nil {
			companionName = comp.Name
			companionAvatar = comp.Avatar
		}
	}

	var persistedMsg *protocol.MessageDto
	var persistedMsgID string
	var newlyCreated bool
	needsMessage := finalText != "" || len(workSessions) > 0 || len(recruitmentEvents) > 0 || len(toolTrace) > 0 || len(diffApprovals) > 0
	if s.cfg.AppStore != nil && convID != "" && needsMessage {
		nowMs := nowMsComplete
		payloadMap := map[string]json.RawMessage{}
		if rawText, err := json.Marshal(finalText); err == nil {
			payloadMap["text"] = rawText
		}
		if rawMeta, err := json.Marshal(map[string]any{
			"source":           "office_bridge",
			"node_id":          nc.nodeID,
			"companion_id":     companionID,
			"companion_name":   companionName,
			"companion_avatar": companionAvatar,
			"dispatch_id":      disp.dispatchID,
		}); err == nil {
			payloadMap["office_companion"] = rawMeta
		}
		if len(workSessions) > 0 {
			if rawWS, err := json.Marshal(workSessions); err == nil {
				payloadMap["work_sessions"] = rawWS
			}
		}
		if len(recruitmentEvents) > 0 {
			if rawRec, err := json.Marshal(recruitmentEvents); err == nil {
				payloadMap["recruitment_events"] = rawRec
			}
		}
		if len(toolTrace) > 0 {
			if rawTrace, err := json.Marshal(toolTrace); err == nil {
				payloadMap["tool_trace"] = rawTrace
			}
		}
		if len(diffApprovals) > 0 {
			if rawDiffs, err := json.Marshal(diffApprovals); err == nil {
				payloadMap["diff_approvals"] = rawDiffs
			}
		}

		clientMsgID := "ob_" + disp.dispatchID
		if strings.HasPrefix(convID, "dm_") {
			dmMsg, dedup, err := s.cfg.AppStore.InsertDmMessageIdempotent(ctx, store.DMMessageRecord{
				ID:          protocol.NewID(protocol.IdPrefixMessage),
				DMID:        convID,
				SenderID:    companionID,
				ClientMsgID: clientMsgID,
				Kind:        protocol.DmMessageKindText,
				BodyJSON:    payloadMap,
				CreatedAt:   nowMs,
			})
			if err == nil {
				persistedMsgID = dmMsg.ID
				if !dedup && s.cfg.DMBroadcaster != nil {
					if dmConv, dErr := s.cfg.AppStore.GetDmConversation(ctx, convID); dErr == nil {
						memberIDs := make([]string, 0, len(dmConv.Members))
						for _, m := range dmConv.Members {
							memberIDs = append(memberIDs, m.UserID)
						}
						s.cfg.DMBroadcaster.BroadcastDMMessage(convID, memberIDs, dmMsg)
					}
				}
			}
		} else {
			var threadRoot *string
			if topicID != "" {
				t := topicID
				threadRoot = &t
			}
			msgDto, dedup, err := s.cfg.AppStore.InsertMessageIdempotent(ctx, store.MessageRecord{
				ID:             protocol.NewID(protocol.IdPrefixMessage),
				ChannelID:      channelID,
				ConversationID: convID,
				SenderKind:     protocol.MessageSenderKindAgent,
				SenderID:       companionID,
				ClientMsgID:    clientMsgID,
				ThreadRootID:   threadRoot,
				Kind:           protocol.MessageKindText,
				BodyText:       finalText,
				PayloadJSON:    payloadMap,
				CreatedAt:      nowMs,
			}, nil)
			if err == nil {
				persistedMsgID = msgDto.ID
				newlyCreated = !dedup
				dtoCopy := msgDto
				persistedMsg = &dtoCopy
				if !dedup && s.cfg.Broadcaster != nil {
					cidCopy := channelID
					s.cfg.Broadcaster.BroadcastIMEvent(channelID, convID, protocol.ImEventPayload{
						EventKind:      protocol.ImEventKindMessageCreated,
						ChannelID:      &cidCopy,
						ConversationID: convID,
						Seq:            msgDto.Seq,
						Message:        &dtoCopy,
					})
				}
			}
		}
	}

	if needsMessage && persistedMsgID == "" {
		const code = "reply_persistence_failed"
		s.recordStatus(disp, protocol.AgentDispatchStatusFailed, code)
		s.publishSSETagged(spaceID, convID, disp.dispatchID, "office.chat_error", ChatErrorPayload{
			DispatchID: disp.dispatchID, ConversationID: convID, TopicID: topicID, CompanionID: companionID,
			Code: code, Message: "The reply could not be saved to this conversation.",
		})
		return
	}

	// Track all recruitment events from this completed reply so later approve/reject/undo updates persist back.
	if len(recruitmentEvents) > 0 {
		s.recMu.Lock()
		for _, ev := range recruitmentEvents {
			if ev.EventID == "" {
				continue
			}
			s.trackedRecruitments[ev.EventID] = trackedRecruitmentEvent{
				EventID:        ev.EventID,
				NodeID:         nc.nodeID,
				SpaceID:        spaceID,
				ConversationID: convID,
				TopicID:        topicID,
				CompanionID:    companionID,
				MessageID:      persistedMsgID,
				Card:           ev,
			}
		}
		s.recMu.Unlock()
	}

	s.recordStatus(disp, protocol.AgentDispatchStatusCompleted, "")
	if newlyCreated && persistedMsg != nil {
		if hook := s.getMessagePersistedHook(); hook != nil {
			hook(ctx, *persistedMsg)
		}
	}
	s.publishSSETagged(spaceID, convID, disp.dispatchID, "office.chat_complete", map[string]any{
		"dispatch_id":        disp.dispatchID,
		"node_id":            nc.nodeID,
		"conversation_id":    convID,
		"topic_id":           topicID,
		"companion_id":       companionID,
		"companion_name":     companionName,
		"companion_avatar":   companionAvatar,
		"text":               finalText,
		"message_id":         persistedMsgID,
		"message":            persistedMsg,
		"deep_link":          s.BuildDeepLink(spaceID, convID, persistedMsgID),
		"work_sessions":      workSessions,
		"recruitment_events": recruitmentEvents,
		"tool_trace":         toolTrace,
		"diff_approvals":     diffApprovals,
	})
}

func (s *Service) failDispatchesForNode(nodeID, code, message string) {
	s.dispMu.Lock()
	var affected []*activeDispatch
	for id, d := range s.dispatches {
		if d.nodeID == nodeID {
			affected = append(affected, d)
			delete(s.dispatches, id)
		}
	}
	s.dispMu.Unlock()

	for _, d := range affected {
		s.recordStatus(d, protocol.AgentDispatchStatusFailed, code)
		s.publishSSETagged(d.spaceID, d.conversationID, d.dispatchID, "office.chat_error", ChatErrorPayload{
			DispatchID:     d.dispatchID,
			ConversationID: d.conversationID,
			TopicID:        d.topicID,
			CompanionID:    d.companionID,
			Code:           code,
			Message:        message,
		})
	}
}

// --- RPC Helpers ---

func (s *Service) sendRPC(ctx context.Context, nc *nodeConn, frameType string, payload any) (WireEnvelope, error) {
	reqID := "rpc_" + randomHex(12)
	ch := make(chan WireEnvelope, 1)

	s.rpcMu.Lock()
	s.pendingRPC[reqID] = ch
	s.rpcMu.Unlock()

	defer func() {
		s.rpcMu.Lock()
		delete(s.pendingRPC, reqID)
		s.rpcMu.Unlock()
	}()

	if err := s.sendFrame(nc, frameType, reqID, payload); err != nil {
		return WireEnvelope{}, err
	}

	timeout := s.cfg.RPCTimeout
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case env := <-ch:
		return env, nil
	case <-ctx.Done():
		return WireEnvelope{}, ctx.Err()
	case <-nc.ctx.Done():
		return WireEnvelope{}, ErrNodeOffline
	case <-timer.C:
		return WireEnvelope{}, ErrRPCTimeout
	}
}

func (s *Service) resolveRPC(env WireEnvelope) {
	if env.ID == "" {
		return
	}
	s.rpcMu.Lock()
	ch, ok := s.pendingRPC[env.ID]
	s.rpcMu.Unlock()
	if ok {
		select {
		case ch <- env:
		default:
		}
	}
}

// --- Remote Delegated Companion Creation ---

func (s *Service) CreateCompanionRemote(ctx context.Context, nodeID, requestedByUserID string, req RemoteCreateCompanionRequest) (SyncedCompanionDto, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return SyncedCompanionDto{}, NewBridgeError(http.StatusBadRequest, "validation_error", "companion name is required")
	}
	node, err := s.cfg.Store.GetNode(ctx, nodeID)
	if err != nil {
		return SyncedCompanionDto{}, err
	}
	if node.RevokedAt > 0 {
		return SyncedCompanionDto{}, ErrNodeRevoked
	}
	if node.TokenExpiresAt > 0 && s.cfg.Clock() > node.TokenExpiresAt {
		return SyncedCompanionDto{}, ErrTokenExpired
	}
	if node.Paused {
		return SyncedCompanionDto{}, ErrNodePaused
	}
	nc, ok := s.getNodeConn(nodeID)
	if !ok || !s.isNodeOnline(nodeID) {
		return SyncedCompanionDto{}, ErrNodeOffline
	}

	env, err := s.sendRPC(ctx, nc, FrameTypeCompanionCreate, CompanionCreatePayload{
		SpaceID:           node.SpaceID,
		RequestedByUserID: requestedByUserID,
		Name:              name,
		RoleSummary:       strings.TrimSpace(req.RoleSummary),
		Persona:           strings.TrimSpace(req.Persona),
		Avatar:            strings.TrimSpace(req.Avatar),
		Model:             strings.TrimSpace(req.Model),
		RecruitmentMode:   strings.TrimSpace(req.RecruitmentMode),
	})
	if err != nil {
		return SyncedCompanionDto{}, err
	}

	var reply CompanionCreatedPayload
	if err := json.Unmarshal(env.Payload, &reply); err != nil {
		return SyncedCompanionDto{}, NewBridgeError(http.StatusBadGateway, "office_invalid_response", "invalid companion.created response from Office node")
	}
	if !reply.OK || reply.Companion == nil {
		code := reply.Code
		if code == "" {
			code = "office_create_failed"
		}
		msg := reply.Message
		if msg == "" {
			msg = "TinadecOffice node failed to create companion"
		}
		return SyncedCompanionDto{}, NewBridgeError(http.StatusBadGateway, code, msg)
	}

	nowMs := s.cfg.Clock()
	c := reply.Companion
	syncEnabled := true
	if c.SyncEnabled != nil {
		syncEnabled = *c.SyncEnabled
	}
	rec := CompanionRecord{
		CompanionID:     c.CompanionID,
		NodeID:          node.NodeID,
		SpaceID:         node.SpaceID,
		Name:            c.Name,
		Avatar:          c.Avatar,
		RoleSummary:     c.RoleSummary,
		Capabilities:    c.Capabilities,
		Online:          syncEnabled && !node.Paused,
		Paused:          c.Paused,
		RecruitmentMode: c.RecruitmentMode,
		SyncEnabled:     syncEnabled,
		UpdatedAt:       nowMs,
	}
	if err := s.cfg.Store.SyncCompanions(ctx, node.NodeID, node.SpaceID, false, []CompanionRecord{rec}, nowMs); err != nil {
		return SyncedCompanionDto{}, err
	}

	dto := companionRecordToDto(rec, node, true)
	synced, _ := s.ListCompanions(ctx, node.SpaceID, node.NodeID, true, false)
	s.publishSSE(node.SpaceID, "office.roster_sync", map[string]any{
		"node_id":    node.NodeID,
		"space_id":   node.SpaceID,
		"companions": synced,
	})
	return dto, nil
}

// --- Message Routing (Callable by denv-server-social and HTTP handler) ---

// RouteMessageToCompanion validates conversation ownership & caller access, resolves the synced AI
// companion, freezes the dispatch 5-tuple, and sends chat.dispatch to the owning TinadecOffice node.
// NEVER mocks or fakes a reply.
func (s *Service) RouteMessageToCompanion(ctx context.Context, input DispatchInput) (DispatchResult, error) {
	if strings.TrimSpace(input.Text) == "" {
		return DispatchResult{}, NewBridgeError(http.StatusBadRequest, "validation_error", "message text is required")
	}
	if strings.TrimSpace(input.CompanionID) == "" {
		return DispatchResult{}, NewBridgeError(http.StatusBadRequest, "validation_error", "companion_id is required")
	}
	convID := strings.TrimSpace(input.ConversationID)
	if convID == "" {
		return DispatchResult{}, NewBridgeError(http.StatusBadRequest, "validation_error", "conversation_id is required")
	}

	// If caller supplied a ChannelID, verify SpaceID belongs to ChannelID (Denv P1-1).
	if strings.TrimSpace(input.ChannelID) != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, input.ChannelID, input.SpaceID); err != nil {
			return DispatchResult{}, err
		}
	}

	// Resolve companion enforcing explicit (node_id, companion_id, space_id) addressing.
	// Never silently fall back to LIMIT 1 when multiple nodes own the same companion_id or name.
	var comp CompanionRecord
	var err error
	reqNodeID := strings.TrimSpace(input.NodeID)
	if reqNodeID != "" {
		comp, err = s.cfg.Store.GetCompanionByNodeSpaceAndID(ctx, reqNodeID, input.SpaceID, input.CompanionID)
		if errors.Is(err, ErrCompanionNotFound) {
			comp, err = s.cfg.Store.FindCompanionByNodeSpaceAndName(ctx, reqNodeID, input.SpaceID, input.CompanionID)
		}
	} else {
		comp, err = s.cfg.Store.GetCompanionBySpaceAndID(ctx, input.SpaceID, input.CompanionID)
		if errors.Is(err, ErrCompanionNotFound) {
			comp, err = s.cfg.Store.FindCompanionByName(ctx, input.SpaceID, input.CompanionID)
		}
	}
	if errors.Is(err, ErrAmbiguousCompanion) && reqNodeID == "" {
		// Safe multi-node failover: ONLY resolve ambiguity automatically when exactly ONE
		// sibling node hosting this companion is currently online and unpaused. If 2+ are
		// online simultaneously, preserve strict ErrAmbiguousCompanion.
		if sibs, sErr := s.cfg.Store.ListSiblingCompanions(ctx, input.SpaceID, input.CompanionID, ""); sErr == nil && len(sibs) > 0 {
			nowMs := s.cfg.Clock()
			var onlineMatches []CompanionRecord
			for _, sib := range sibs {
				if !s.isNodeOnline(sib.NodeID) {
					continue
				}
				if n, nErr := s.cfg.Store.GetNode(ctx, sib.NodeID); nErr == nil && !n.Paused && n.RevokedAt == 0 && (n.TokenExpiresAt == 0 || nowMs <= n.TokenExpiresAt) {
					if _, ok := s.getNodeConn(n.NodeID); ok {
						onlineMatches = append(onlineMatches, sib)
					}
				}
			}
			if len(onlineMatches) == 1 {
				comp = onlineMatches[0]
				err = nil
			}
		}
	}
	if err != nil {
		if errors.Is(err, ErrAmbiguousCompanion) {
			return DispatchResult{}, ErrAmbiguousCompanion
		}
		if nodes, nErr := s.cfg.Store.ListNodes(ctx, input.SpaceID); nErr == nil && len(nodes) == 0 {
			return DispatchResult{}, ErrNodeUnbound
		}
		return DispatchResult{}, err
	}
	if !comp.SyncEnabled {
		return DispatchResult{}, ErrCompanionNotSynced
	}
	if comp.Paused {
		return DispatchResult{}, ErrCompanionPaused
	}

	node, err := s.cfg.Store.GetNode(ctx, comp.NodeID)
	if err != nil {
		return DispatchResult{}, ErrNodeUnbound
	}
	if strings.TrimSpace(input.ChannelID) != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, input.ChannelID, node.SpaceID); err != nil {
			return DispatchResult{}, ErrForbidden
		}
	}

	// Resolve owning channel for this space & verify conversation belongs to BOTH ownerChannelID
	// AND comp.SpaceID (blocking cross-space dispatch inside the same channel — Codex Round 2 P1-2)
	// and caller has access.
	ownerChannelID := strings.TrimSpace(input.ChannelID)
	if ownerChannelID == "" {
		ownerChannelID, _ = s.cfg.Store.LookupSpaceChannelID(ctx, comp.SpaceID)
		if ownerChannelID == "" {
			ownerChannelID = comp.SpaceID
		}
	}
	if strings.TrimSpace(input.SpaceID) != "" && comp.SpaceID != strings.TrimSpace(input.SpaceID) {
		return DispatchResult{}, ErrSpaceAccessDenied
	}
	if strings.HasPrefix(convID, "dm_") {
		// Fail closed (Codex Round 4 P1-1): DM dispatch MUST verify membership via AppStore;
		// never allow DM dispatch when AppStore is nil or SenderUserID is missing.
		if s.cfg.AppStore == nil || strings.TrimSpace(input.SenderUserID) == "" {
			return DispatchResult{}, ErrConversationAccess
		}
		isMem, mErr := s.cfg.AppStore.IsDmMember(ctx, convID, input.SenderUserID)
		if mErr != nil || !isMem {
			return DispatchResult{}, ErrConversationAccess
		}
	} else {
		// Fail closed (Codex Round 3 P1-4): non-DM dispatch MUST always verify conversation
		// ownership & space membership; never silently skip when AppStore is nil.
		if s.cfg.AppStore == nil {
			s.hookMu.RLock()
			hasChecker := s.conversationSpaceChecker != nil
			s.hookMu.RUnlock()
			if !hasChecker {
				return DispatchResult{}, ErrConversationAccess
			}
		} else {
			if _, cErr := s.cfg.AppStore.GetConversation(ctx, ownerChannelID, convID, input.SenderUserID); cErr != nil {
				return DispatchResult{}, ErrConversationAccess
			}
		}
		if err := s.validateConversationInSpace(ctx, ownerChannelID, comp.SpaceID, convID); err != nil {
			return DispatchResult{}, err
		}
	}

	if node.RevokedAt > 0 {
		return DispatchResult{}, ErrNodeRevoked
	}
	if node.TokenExpiresAt > 0 && s.cfg.Clock() > node.TokenExpiresAt {
		return DispatchResult{}, ErrTokenExpired
	}
	if node.Paused {
		return DispatchResult{}, ErrNodePaused
	}

	nc, ok := s.getNodeConn(node.NodeID)
	if !ok || !s.isNodeOnline(node.NodeID) {
		// Multi-node failover: when caller did not pin a specific node_id, try another online
		// Office node in the same space that has the same companion synced and enabled.
		if reqNodeID == "" {
			if altNode, altComp, found := s.findFailoverNodeCompanion(ctx, comp.SpaceID, comp.CompanionID, node.NodeID); found {
				node = altNode
				comp = altComp
				nc, ok = s.getNodeConn(node.NodeID)
			}
		}
	}
	if !ok || !s.isNodeOnline(node.NodeID) {
		// Durable 24h offline queue when requested (REST /dispatch, external IM connectors).
		// IM @mention dispatches carry ExecutionID and are already retried by im.Service's
		// persistent dispatch table. Callers expecting strict ErrNodeOffline keep QueueIfOffline=false.
		if input.QueueIfOffline && input.ExecutionID == "" {
			nowMs := s.cfg.Clock()
			dispatchID := "dsp_" + randomHex(12)
			convKind := strings.TrimSpace(input.ConversationKind)
			if convKind == "" {
				if strings.HasPrefix(convID, "dm_") {
					convKind = "dm"
				} else {
					convKind = "channel"
				}
			}
			rec := QueuedDispatchRecord{
				DispatchID:       dispatchID,
				SpaceID:          comp.SpaceID,
				ChannelID:        ownerChannelID,
				NodeID:           node.NodeID,
				CompanionID:      comp.CompanionID,
				ConversationID:   convID,
				ConversationKind: convKind,
				TopicID:          input.TopicID,
				SenderUserID:     input.SenderUserID,
				SenderName:       input.SenderName,
				MessageID:        input.MessageID,
				Text:             input.Text,
				History:          input.History,
				Status:           "queued",
				CreatedAt:        nowMs,
				UpdatedAt:        nowMs,
				ExpiresAt:        nowMs + DefaultQueuedDispatchTTLMs,
			}
			if qErr := s.cfg.Store.EnqueueDispatch(ctx, rec); qErr == nil {
				s.publishSSETagged(comp.SpaceID, convID, dispatchID, "office.dispatch_queued", map[string]any{
					"dispatch_id":     dispatchID,
					"node_id":         node.NodeID,
					"companion_id":    comp.CompanionID,
					"conversation_id": convID,
					"expires_at":      rec.ExpiresAt,
				})
				return DispatchResult{
					DispatchID:  dispatchID,
					NodeID:      node.NodeID,
					CompanionID: comp.CompanionID,
					Status:      "queued",
				}, nil
			}
		}
		return DispatchResult{}, ErrNodeOffline
	}

	dispatchID := input.ExecutionID
	if dispatchID == "" {
		dispatchID = "dsp_" + randomHex(12)
	}
	convKind := strings.TrimSpace(input.ConversationKind)
	if convKind == "" {
		if strings.HasPrefix(convID, "dm_") {
			convKind = "dm"
		} else {
			convKind = "channel"
		}
	}

	nowMs := s.cfg.Clock()
	if input.ExecutionID != "" {
		if err := s.cfg.AppStore.Dispatches().ReserveOffice(ctx, dispatchID, nowMs); err != nil {
			return DispatchResult{}, err
		}
	}
	s.dispMu.Lock()
	if _, active := s.dispatches[dispatchID]; active {
		s.dispMu.Unlock()
		return DispatchResult{DispatchID: dispatchID, NodeID: node.NodeID, CompanionID: comp.CompanionID, Status: "dispatched"}, nil
	}
	s.dispatches[dispatchID] = &activeDispatch{
		persistent:       input.ExecutionID != "",
		dispatchID:       dispatchID,
		nodeID:           node.NodeID,
		spaceID:          comp.SpaceID,
		channelID:        ownerChannelID,
		conversationID:   convID,
		conversationKind: convKind,
		topicID:          input.TopicID,
		companionID:      comp.CompanionID,
		companionName:    comp.Name,
		companionAvatar:  comp.Avatar,
		senderUserID:     input.SenderUserID,
		createdAt:        nowMs,
	}
	s.dispMu.Unlock()

	err = s.sendFrame(nc, FrameTypeChatDispatch, dispatchID, ChatDispatchPayload{
		DispatchID:       dispatchID,
		SpaceID:          comp.SpaceID,
		ConversationID:   convID,
		ConversationKind: convKind,
		TopicID:          input.TopicID,
		CompanionID:      comp.CompanionID,
		SenderUserID:     input.SenderUserID,
		SenderName:       input.SenderName,
		MessageID:        input.MessageID,
		Text:             input.Text,
		History:          input.History,
	})
	if err != nil {
		s.dispMu.Lock()
		d := s.dispatches[dispatchID]
		delete(s.dispatches, dispatchID)
		s.dispMu.Unlock()
		if d != nil {
			s.recordStatus(d, protocol.AgentDispatchStatusFailed, "office_interrupted")
		}
		return DispatchResult{}, ErrNodeOffline
	}

	return DispatchResult{
		DispatchID:  dispatchID,
		NodeID:      node.NodeID,
		CompanionID: comp.CompanionID,
		Status:      "dispatched",
	}, nil
}

// --- Recruitment Decision RPC (Strict Channel, Node, Event & Companion Ownership — Denv P1-3) ---

func (s *Service) SendRecruitmentDecision(ctx context.Context, req RecruitmentDecisionRequest) (RecruitmentCardDto, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "approve" && action != "reject" && action != "undo" {
		return RecruitmentCardDto{}, NewBridgeError(http.StatusBadRequest, "validation_error", "action must be approve, reject, or undo")
	}
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" && req.CompanionID != "" {
		comp, cErr := s.cfg.Store.GetCompanion(ctx, "", req.CompanionID)
		if errors.Is(cErr, ErrAmbiguousCompanion) {
			return RecruitmentCardDto{}, ErrAmbiguousCompanion
		}
		if cErr == nil {
			nodeID = comp.NodeID
		}
	}
	if nodeID == "" {
		return RecruitmentCardDto{}, NewBridgeError(http.StatusBadRequest, "validation_error", "node_id is required")
	}

	node, err := s.VerifyNodeBelongsToChannel(ctx, req.ChannelID, nodeID)
	if err != nil {
		return RecruitmentCardDto{}, err
	}

	// Verify companion_id belongs to this node if supplied.
	if strings.TrimSpace(req.CompanionID) != "" {
		if _, cErr := s.cfg.Store.GetCompanion(ctx, node.NodeID, req.CompanionID); cErr != nil {
			return RecruitmentCardDto{}, ErrForbidden
		}
	}

	// Verify tracked recruitment event belongs to this node & space (prevents cross-node/cross-channel spoofing).
	s.recMu.RLock()
	tracked, hasTracked := s.trackedRecruitments[req.EventID]
	s.recMu.RUnlock()
	if hasTracked {
		if tracked.NodeID != node.NodeID || tracked.SpaceID != node.SpaceID {
			return RecruitmentCardDto{}, ErrForbidden
		}
		if strings.TrimSpace(req.ConversationID) != "" && tracked.ConversationID != "" && tracked.ConversationID != strings.TrimSpace(req.ConversationID) {
			return RecruitmentCardDto{}, ErrForbidden
		}
	}

	if node.RevokedAt > 0 {
		return RecruitmentCardDto{}, ErrNodeRevoked
	}
	if node.TokenExpiresAt > 0 && s.cfg.Clock() > node.TokenExpiresAt {
		return RecruitmentCardDto{}, ErrTokenExpired
	}
	if node.Paused {
		return RecruitmentCardDto{}, ErrNodePaused
	}
	nc, ok := s.getNodeConn(nodeID)
	if !ok || !s.isNodeOnline(nodeID) {
		return RecruitmentCardDto{}, ErrNodeOffline
	}

	env, err := s.sendRPC(ctx, nc, FrameTypeRecruitmentDecision, RecruitmentDecisionPayload{
		EventID:        req.EventID,
		Action:         action,
		ActorUserID:    req.ActorUserID,
		ConversationID: req.ConversationID,
		TopicID:        req.TopicID,
	})
	if err != nil {
		return RecruitmentCardDto{}, err
	}

	var reply RecruitmentDecisionResultPayload
	if err := json.Unmarshal(env.Payload, &reply); err != nil {
		return RecruitmentCardDto{}, NewBridgeError(http.StatusBadGateway, "office_invalid_response", "invalid recruitment.decision_result from Office node")
	}
	if !reply.OK || reply.Event == nil {
		code := reply.Code
		if code == "" {
			code = "recruitment_decision_failed"
		}
		msg := reply.Message
		if msg == "" {
			msg = "TinadecOffice node rejected recruitment decision"
		}
		status := http.StatusBadGateway
		if code == "forbidden" || code == "recruitment_event_not_in_binding" {
			status = http.StatusForbidden
		} else if code == "recruitment_event_not_found" {
			status = http.StatusNotFound
		}
		return RecruitmentCardDto{}, NewBridgeError(status, code, msg)
	}

	if hasTracked && tracked.MessageID != "" {
		s.upsertRecruitmentCardOnPersistedMessage(ctx, node.SpaceID, tracked.ConversationID, tracked.MessageID, *reply.Event)
	}

	s.publishSSE(node.SpaceID, "office.chat_recruitment", ChatRecruitmentPayload{
		ConversationID: req.ConversationID,
		TopicID:        req.TopicID,
		CompanionID:    reply.Event.ActorCompanionID,
		Event:          *reply.Event,
	})
	return *reply.Event, nil
}

// --- Read & Admin Controls ---

func (s *Service) ListNodes(ctx context.Context, spaceID string, includeCompanions bool) ([]OfficeNodeDto, error) {
	var spaceIDs []string
	if spaceID != "" {
		spaceIDs = []string{spaceID}
	}
	return s.listNodesBySpaces(ctx, spaceIDs, includeCompanions)
}

func (s *Service) ListNodesForChannel(ctx context.Context, channelID, requestedSpaceID string, includeCompanions bool) ([]OfficeNodeDto, error) {
	if strings.TrimSpace(requestedSpaceID) != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, requestedSpaceID); err != nil {
			return nil, err
		}
		return s.listNodesBySpaces(ctx, []string{strings.TrimSpace(requestedSpaceID)}, includeCompanions)
	}
	spaceIDs, err := s.cfg.Store.ResolveChannelSpaceIDs(ctx, channelID)
	if err != nil {
		return nil, err
	}
	return s.listNodesBySpaces(ctx, spaceIDs, includeCompanions)
}

func (s *Service) listNodesBySpaces(ctx context.Context, spaceIDs []string, includeCompanions bool) ([]OfficeNodeDto, error) {
	var nodes []NodeRecord
	var err error
	if len(spaceIDs) > 0 {
		nodes, err = s.cfg.Store.ListNodesInSpaces(ctx, spaceIDs)
	} else {
		nodes, err = s.cfg.Store.ListNodes(ctx, "")
	}
	if err != nil {
		return nil, err
	}
	out := make([]OfficeNodeDto, 0, len(nodes))
	for _, n := range nodes {
		online := s.isNodeOnline(n.NodeID)
		comps, _ := s.cfg.Store.ListCompanions(ctx, n.SpaceID, n.NodeID, false)
		out = append(out, nodeRecordToDto(n, online, comps, includeCompanions))
	}
	return out, nil
}

func (s *Service) ListCompanions(ctx context.Context, spaceID, nodeID string, includeOffline, includeDisabled bool) ([]SyncedCompanionDto, error) {
	var spaceIDs []string
	if spaceID != "" {
		spaceIDs = []string{spaceID}
	}
	return s.listCompanionsBySpaces(ctx, spaceIDs, nodeID, includeOffline, includeDisabled)
}

func (s *Service) ListCompanionsForChannel(ctx context.Context, channelID, requestedSpaceID, nodeID string, includeOffline, includeDisabled bool) ([]SyncedCompanionDto, error) {
	var spaceIDs []string
	if strings.TrimSpace(requestedSpaceID) != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, requestedSpaceID); err != nil {
			return nil, err
		}
		spaceIDs = []string{strings.TrimSpace(requestedSpaceID)}
	} else {
		var err error
		spaceIDs, err = s.cfg.Store.ResolveChannelSpaceIDs(ctx, channelID)
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(nodeID) != "" {
		if _, err := s.VerifyNodeBelongsToChannel(ctx, channelID, nodeID); err != nil {
			return nil, err
		}
	}
	return s.listCompanionsBySpaces(ctx, spaceIDs, nodeID, includeOffline, includeDisabled)
}

func (s *Service) listCompanionsBySpaces(ctx context.Context, spaceIDs []string, nodeID string, includeOffline, includeDisabled bool) ([]SyncedCompanionDto, error) {
	recs, err := s.cfg.Store.ListCompanionsInSpaces(ctx, spaceIDs, nodeID, includeDisabled)
	if err != nil {
		return nil, err
	}
	nodeCache := make(map[string]NodeRecord)
	out := make([]SyncedCompanionDto, 0, len(recs))
	for _, c := range recs {
		n, ok := nodeCache[c.NodeID]
		if !ok {
			if fetched, gErr := s.cfg.Store.GetNode(ctx, c.NodeID); gErr == nil {
				n = fetched
				nodeCache[c.NodeID] = fetched
			}
		}
		nodeOnline := s.isNodeOnline(c.NodeID)
		dto := companionRecordToDto(c, n, nodeOnline)
		if !includeOffline && !dto.Online {
			continue
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *Service) disconnectActiveNodeWithFrame(ctx context.Context, nodeID, frameType string, payload any, closeCode websocket.StatusCode, closeReason, dispatchErrCode, dispatchErrMsg string) {
	// Acquire s.connsMu unconditionally (after the caller has already committed its store
	// mutation) so any concurrent ServeNodeWS registration is strictly ordered either before
	// (evicted and closed right here) or after (sees the mutated/deleted store under s.connsMu
	// and rejects itself without inserting into s.conns).
	s.connsMu.Lock()
	nc, ok := s.conns[nodeID]
	if ok {
		delete(s.conns, nodeID)
	}
	s.connsMu.Unlock()
	if ok && nc != nil {
		if frameType != "" {
			if payloadBytes, mErr := json.Marshal(payload); mErr == nil {
				if raw, eErr := json.Marshal(WireEnvelope{Type: frameType, TS: s.cfg.Clock(), Payload: payloadBytes}); eErr == nil {
					wCtx, wCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
					_ = nc.ws.Write(wCtx, websocket.MessageText, raw)
					wCancel()
				}
			}
		}
		s.failWorkSessionsForConn(nc)
		nc.close(closeCode, closeReason)
	}
	_ = s.cfg.Store.SetNodeCompanionsOffline(ctx, nodeID, s.cfg.Clock())
	if dispatchErrCode != "" {
		s.failDispatchesForNode(nodeID, dispatchErrCode, dispatchErrMsg)
	}
}

func (s *Service) SetNodePaused(ctx context.Context, nodeID string, paused bool) (OfficeNodeDto, error) {
	nowMs := s.cfg.Clock()
	if err := s.cfg.Store.SetNodePaused(ctx, nodeID, paused, nowMs); err != nil {
		return OfficeNodeDto{}, err
	}
	node, err := s.cfg.Store.GetNode(ctx, nodeID)
	if err != nil {
		return OfficeNodeDto{}, err
	}
	if paused {
		// Immediately disconnect active WS on pause so paused nodes cannot keep sending/receiving frames
		// and ServeNodeWS strictly rejects reconnect attempts until unpaused.
		s.disconnectActiveNodeWithFrame(
			ctx,
			nodeID,
			FrameTypeNodePaused,
			map[string]any{"paused": true},
			websocket.StatusPolicyViolation,
			"paused by admin",
			"office_node_paused",
			"AI routing on this TinadecOffice node was paused by an administrator.",
		)
	} else if nc, ok := s.getNodeConn(nodeID); ok {
		_ = s.sendFrame(nc, FrameTypeNodePaused, "", map[string]any{
			"paused": false,
		})
	}
	online := s.isNodeOnline(nodeID)
	comps, _ := s.cfg.Store.ListCompanions(ctx, node.SpaceID, node.NodeID, false)
	dto := nodeRecordToDto(node, online, comps, true)
	s.publishSSE(node.SpaceID, "office.node_status", map[string]any{
		"node_id":   node.NodeID,
		"node_name": node.NodeName,
		"space_id":  node.SpaceID,
		"online":    online,
		"paused":    paused,
	})
	return dto, nil
}

// RevokeNode revokes a node's credentials (setting revoked_at and incrementing token_generation),
// immediately disconnects its active WebSocket, marks companions offline, and blocks reconnects.
func (s *Service) RevokeNode(ctx context.Context, nodeID string) (OfficeNodeDto, error) {
	nowMs := s.cfg.Clock()
	node, err := s.cfg.Store.RevokeNode(ctx, nodeID, nowMs)
	if err != nil {
		return OfficeNodeDto{}, err
	}
	s.disconnectActiveNodeWithFrame(
		ctx,
		nodeID,
		FrameTypeNodeRevoked,
		map[string]any{"reason": "revoked_by_admin", "revoked_at": nowMs},
		websocket.StatusPolicyViolation,
		"token revoked by admin",
		"office_node_revoked",
		"Office node token was revoked by an administrator.",
	)
	comps, _ := s.cfg.Store.ListCompanions(ctx, node.SpaceID, node.NodeID, false)
	dto := nodeRecordToDto(node, false, comps, true)
	s.publishSSE(node.SpaceID, "office.node_status", map[string]any{
		"node_id":          node.NodeID,
		"node_name":        node.NodeName,
		"space_id":         node.SpaceID,
		"online":           false,
		"revoked":          true,
		"revoked_at":       node.RevokedAt,
		"token_generation": node.TokenGeneration,
	})
	return dto, nil
}

func (s *Service) SetCompanionPaused(ctx context.Context, nodeID, companionID string, paused bool) (SyncedCompanionDto, error) {
	nowMs := s.cfg.Clock()
	rec, err := s.cfg.Store.SetCompanionPaused(ctx, nodeID, companionID, paused, nowMs)
	if err != nil {
		return SyncedCompanionDto{}, err
	}
	node, _ := s.cfg.Store.GetNode(ctx, nodeID)
	online := s.isNodeOnline(nodeID)
	dto := companionRecordToDto(rec, node, online)
	synced, _ := s.ListCompanions(ctx, rec.SpaceID, nodeID, true, false)
	s.publishSSE(rec.SpaceID, "office.roster_sync", map[string]any{
		"node_id":    nodeID,
		"space_id":   rec.SpaceID,
		"companions": synced,
	})
	return dto, nil
}

func (s *Service) UnbindNode(ctx context.Context, nodeID string) error {
	node, err := s.cfg.Store.GetNode(ctx, nodeID)
	if err != nil {
		return err
	}
	// Delete from the authoritative store FIRST, before disconnecting active WebSockets under
	// s.connsMu, so no concurrent ServeNodeWS handshake can pass GetNode and leave a zombie
	// connection registered in s.conns after UnbindNode returns.
	if err := s.cfg.Store.DeleteNode(ctx, nodeID); err != nil {
		return err
	}
	s.disconnectActiveNodeWithFrame(
		ctx,
		nodeID,
		FrameTypeNodeUnbind,
		map[string]any{"reason": "unbound_by_admin"},
		websocket.StatusNormalClosure,
		"unbound by admin",
		"office_node_unbound",
		"Office node was unbound by an administrator.",
	)
	s.publishSSE(node.SpaceID, "office.node_status", map[string]any{
		"node_id":  nodeID,
		"space_id": node.SpaceID,
		"online":   false,
		"unbound":  true,
	})
	s.publishSSE(node.SpaceID, "office.roster_sync", map[string]any{
		"node_id":    nodeID,
		"space_id":   node.SpaceID,
		"companions": []SyncedCompanionDto{},
	})
	return nil
}

// --- SSE PubSub (Strictly Scoped to Verified Channel Spaces + Bounded Replay & Backpressure) ---

func (s *Service) SubscribeEvents(spaceID string) (<-chan SSEEvent, func()) {
	if strings.TrimSpace(spaceID) == "" {
		return s.SubscribeEventsForSpaces(nil)
	}
	return s.SubscribeEventsForSpaces([]string{strings.TrimSpace(spaceID)})
}

func (s *Service) SubscribeEventsForSpaces(spaceIDs []string) (<-chan SSEEvent, func()) {
	return s.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{
		SpaceIDs: spaceIDs,
	})
}

func (s *Service) publishSSE(spaceID, eventName string, data any) {
	s.publishSSETagged(spaceID, "", "", eventName, data)
}

// --- Helpers ---

func nodeRecordToDto(n NodeRecord, online bool, comps []CompanionRecord, includeCompanions bool) OfficeNodeDto {
	caps := n.Capabilities
	if caps == nil {
		caps = []string{}
	}
	dto := OfficeNodeDto{
		NodeID:               n.NodeID,
		NodeName:             n.NodeName,
		HostLabel:            n.HostLabel,
		GatewayURL:           n.GatewayURL,
		SpaceID:              n.SpaceID,
		OwnerUserID:          n.OwnerUserID,
		NodeKind:             n.NodeKind,
		Ring:                 n.Ring,
		ProbeJSON:            json.RawMessage(n.ProbeJSON),
		ProviderProxyEnabled: n.ProviderProxyEnabled,
		ToolsHand:            n.ToolsHand,
		OS:                   n.OS,
		Arch:                 n.Arch,
		ProtocolVersion:      n.ProtocolVersion,
		Capabilities:         caps,
		TokenCreatedAt:       n.TokenCreatedAt,
		TokenExpiresAt:       n.TokenExpiresAt,
		RevokedAt:            n.RevokedAt,
		TokenGeneration:      n.TokenGeneration,
		Online:               online && !n.Paused && n.RevokedAt == 0,
		Paused:               n.Paused,
		Version:              n.Version,
		LastSeenAt:           n.LastSeenAt,
		CreatedAt:            n.CreatedAt,
		SyncedCompanionCount: len(comps),
	}
	if includeCompanions {
		list := make([]SyncedCompanionDto, 0, len(comps))
		for _, c := range comps {
			list = append(list, companionRecordToDto(c, n, dto.Online))
		}
		dto.Companions = list
	}
	return dto
}

func companionRecordToDto(c CompanionRecord, n NodeRecord, nodeOnline bool) SyncedCompanionDto {
	caps := c.Capabilities
	if caps == nil {
		caps = []string{}
	}
	recMode := c.RecruitmentMode
	if recMode == "" {
		recMode = "auto_notify"
	}
	return SyncedCompanionDto{
		CompanionID:     c.CompanionID,
		NodeID:          c.NodeID,
		NodeName:        n.NodeName,
		HostLabel:       n.HostLabel,
		SpaceID:         c.SpaceID,
		Name:            c.Name,
		Avatar:          c.Avatar,
		RoleSummary:     c.RoleSummary,
		Capabilities:    caps,
		Online:          nodeOnline && c.Online && c.SyncEnabled && !n.Paused && n.RevokedAt == 0 && !c.Paused,
		Paused:          c.Paused,
		RecruitmentMode: recMode,
		SyncEnabled:     c.SyncEnabled,
		UpdatedAt:       c.UpdatedAt,
	}
}

func upsertRecruitmentCard(list []RecruitmentCardDto, item RecruitmentCardDto) []RecruitmentCardDto {
	for i := range list {
		if list[i].EventID == item.EventID && item.EventID != "" {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

func upsertWorkSessionCard(list []WorkSessionCardDto, item WorkSessionCardDto) []WorkSessionCardDto {
	for i := range list {
		if list[i].SessionID == item.SessionID && item.SessionID != "" {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// generateHighEntropyPairingCode generates a 20-character Base32 code (100 bits of cryptographic
// entropy >= 80-bit minimum), formatted as TND-XXXXX-XXXXX-XXXXX-XXXXX.
func generateHighEntropyPairingCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // 32 symbols = 5 bits/char -> 20 chars = 100 bits
	raw := make([]byte, 20)
	_, _ = rand.Read(raw)
	var b strings.Builder
	b.Grow(27)
	b.WriteString("TND-")
	for i := 0; i < 20; i++ {
		if i > 0 && i%5 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(alphabet[int(raw[i])%len(alphabet)])
	}
	return b.String()
}

func normalizePairingCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "")
	return s
}

func normalizeClientIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return host
	}
	return s
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func verifyTokenHash(token, expectedHex string) bool {
	actual := hashToken(token)
	return subtle.ConstantTimeCompare([]byte(actual), []byte(expectedHex)) == 1
}

func extractNodeWSTokenFromRequest(r *http.Request) string {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(hdr) >= 7 && strings.EqualFold(hdr[:7], "Bearer ") {
		if tok := strings.TrimSpace(hdr[7:]); tok != "" {
			return tok
		}
	}
	return ""
}

func buildWSURL(httpBase string) string {
	if httpBase == "" {
		return "/ws/v1/office-bridge"
	}
	u := strings.TrimRight(httpBase, "/")
	switch {
	case strings.HasPrefix(u, "https://"):
		u = "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		u = "ws://" + strings.TrimPrefix(u, "http://")
	}
	return fmt.Sprintf("%s/ws/v1/office-bridge", u)
}
