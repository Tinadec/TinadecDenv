package netbridge

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// P2P wire frame type constants aligned with 02-unified-node-bus-contract.zh-CN.md.
const (
	FrameTypeP2POffer  = "p2p.offer"
	FrameTypeP2PAnswer = "p2p.answer"
	FrameTypeP2PICE    = "p2p.ice"
)

// Default and hard-cap ticket TTLs to prevent long-lived credential abuse.
const (
	DefaultTicketTTL = 60 * time.Second
	MaxTicketTTL     = 5 * time.Minute
)

// DirectEndpointCandidate describes a reachable data-plane endpoint advertised by a node.
type DirectEndpointCandidate struct {
	TransportHint   TransportKind `json:"transport_hint"` // lan | tailscale | ice | relay
	Address         string        `json:"address"`
	MTLSFingerprint string        `json:"mtls_fingerprint,omitempty"`
	EstimatedRTTMs  int           `json:"estimated_rtt_ms,omitempty"`
	Healthy         bool          `json:"healthy"`
}

// P2PSignalFrame matches the unified node bus WS payload for p2p.offer / p2p.answer / p2p.ice.
type P2PSignalFrame struct {
	Type            string                    `json:"type"`
	SessionID       string                    `json:"session_id"`
	SpaceID         string                    `json:"space_id,omitempty"`
	SourceNodeID    string                    `json:"source_node_id,omitempty"`
	TargetNodeID    string                    `json:"target_node_id"`
	TransportHint   TransportKind             `json:"transport_hint"` // lan | tailscale | ice | relay
	Ticket          string                    `json:"ticket"`
	SDPOrEndpoint   string                    `json:"sdp_or_endpoint"`
	SDPMid          string                    `json:"sdp_mid,omitempty"`
	SDPMLineIndex   *int32                    `json:"sdp_mline_index,omitempty"`
	MTLSFingerprint string                    `json:"mtls_fingerprint,omitempty"`
	Candidates      []DirectEndpointCandidate `json:"candidates,omitempty"`
	Purpose         string                    `json:"purpose,omitempty"` // tool_invoke | blob_transfer | stream
	CreatedAtMs     int64                     `json:"created_at_unix_ms,omitempty"`
}

// TicketClaims are the cryptographically signed claims embedded in a short-lived P2P ticket.
type TicketClaims struct {
	TicketID              string        `json:"tid"`
	SessionID             string        `json:"sid"`
	SpaceID               string        `json:"spc"`
	SourceNodeID          string        `json:"src"`
	TargetNodeID          string        `json:"dst"`
	TransportHint         TransportKind `json:"trn"`
	Purpose               string        `json:"purp"`
	ClientCertFingerprint string        `json:"ccfp,omitempty"`
	ServerCertFingerprint string        `json:"scfp,omitempty"`
	IssuedAtMs            int64         `json:"iat"`
	ExpiresAtMs           int64         `json:"exp"`
}

// TicketRequest configures short-lived ticket issuance for a direct P2P data-plane connection.
type TicketRequest struct {
	SessionID             string
	SpaceID               string
	SourceNodeID          string
	TargetNodeID          string
	TransportHint         TransportKind
	Purpose               string
	ClientCertFingerprint string
	ServerCertFingerprint string
	TTL                   time.Duration
}

// TicketVerifyScope specifies the expected session/node/space bindings when consuming a ticket.
type TicketVerifyScope struct {
	SessionID             string
	SpaceID               string
	SourceNodeID          string
	TargetNodeID          string
	ClientCertFingerprint string
	ServerCertFingerprint string
}

// NegotiationResult captures the ranked data-plane route decision and short-lived ticket.
type NegotiationResult struct {
	SessionID        string                    `json:"session_id"`
	Selected         DirectEndpointCandidate   `json:"selected"`
	RankedCandidates []DirectEndpointCandidate `json:"ranked_candidates"`
	Ticket           string                    `json:"ticket"`
	Claims           TicketClaims              `json:"claims"`
	OfferFrame       P2PSignalFrame            `json:"offer_frame"`
}

// P2PSession tracks an in-flight control-plane negotiation for a data-plane direct link.
type P2PSession struct {
	SessionID       string                    `json:"session_id"`
	SpaceID         string                    `json:"space_id"`
	SourceNodeID    string                    `json:"source_node_id"`
	TargetNodeID    string                    `json:"target_node_id"`
	Purpose         string                    `json:"purpose"`
	SelectedHint    TransportKind             `json:"selected_hint"`
	OfferEndpoint   string                    `json:"offer_endpoint"`
	AnswerEndpoint  string                    `json:"answer_endpoint,omitempty"`
	SourceMTLSFP    string                    `json:"source_mtls_fingerprint,omitempty"`
	TargetMTLSFP    string                    `json:"target_mtls_fingerprint,omitempty"`
	ICECandidates   []string                  `json:"ice_candidates,omitempty"`
	State           string                    `json:"state"` // offered | answered | connected | closed
	CreatedAtMs     int64                     `json:"created_at_unix_ms"`
	ExpiresAtMs     int64                     `json:"expires_at_unix_ms"`
	RankedEndpoints []DirectEndpointCandidate `json:"ranked_endpoints,omitempty"`
}

// P2pSignalingBroker mediates control-plane signaling (`p2p.offer`, `p2p.answer`, `p2p.ice`),
// issues and verifies short-lived HMAC-signed mTLS-pinned tickets with replay protection,
// and strictly ranks data-plane endpoints as: lan > tailscale > ice > relay.
type P2pSignalingBroker struct {
	mu           sync.Mutex
	secret       []byte
	nowFn        func() time.Time
	sessions     map[string]*P2PSession
	usedTickets  map[string]int64 // ticketID -> expiresAtMs
	defaultTTL   time.Duration
}

// NewP2pSignalingBroker creates a P2pSignalingBroker with the given HMAC signing secret.
// If secret is empty, a cryptographically random 32-byte ephemeral secret is generated.
func NewP2pSignalingBroker(secret []byte, nowFn func() time.Time) *P2pSignalingBroker {
	if len(secret) == 0 {
		secret = make([]byte, 32)
		_, _ = rand.Read(secret)
	} else {
		cp := make([]byte, len(secret))
		copy(cp, secret)
		secret = cp
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &P2pSignalingBroker{
		secret:      secret,
		nowFn:       nowFn,
		sessions:    make(map[string]*P2PSession),
		usedTickets: make(map[string]int64),
		defaultTTL:  DefaultTicketTTL,
	}
}

// RankEndpoints returns a new slice containing only healthy, valid candidates sorted
// strictly by data-plane preference: lan > tailscale > ice > relay, then RTT ascending.
func RankEndpoints(candidates []DirectEndpointCandidate) []DirectEndpointCandidate {
	filtered := make([]DirectEndpointCandidate, 0, len(candidates))
	for _, c := range candidates {
		if !c.Healthy {
			continue
		}
		addr := strings.TrimSpace(c.Address)
		if addr == "" {
			continue
		}
		hint := NormalizeTransportKind(string(c.TransportHint))
		if !ValidTransportHint(hint) {
			continue
		}
		c.Address = addr
		c.TransportHint = hint
		filtered = append(filtered, c)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		ri := filtered[i].TransportHint.DataPlaneRank()
		rj := filtered[j].TransportHint.DataPlaneRank()
		if ri != rj {
			return ri < rj
		}
		// Prefer positive finite RTT values; 0 means unknown so sort after measured positive RTT.
		rtti := effectiveRTT(filtered[i].EstimatedRTTMs)
		rttj := effectiveRTT(filtered[j].EstimatedRTTMs)
		if rtti != rttj {
			return rtti < rttj
		}
		return filtered[i].Address < filtered[j].Address
	})
	return filtered
}

func effectiveRTT(rtt int) int {
	if rtt <= 0 {
		return 1_000_000
	}
	return rtt
}

// IssueTicket mints a short-lived HMAC-SHA256 signed ticket bound to the session/node/space/mTLS scope.
func (b *P2pSignalingBroker) IssueTicket(req TicketRequest) (string, TicketClaims, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	spaceID := strings.TrimSpace(req.SpaceID)
	src := strings.TrimSpace(req.SourceNodeID)
	dst := strings.TrimSpace(req.TargetNodeID)
	if sessionID == "" || spaceID == "" || src == "" || dst == "" {
		return "", TicketClaims{}, fmt.Errorf("%w: session_id, space_id, source_node_id, target_node_id are required", ErrInvalidSignalingInput)
	}
	if src == dst {
		return "", TicketClaims{}, fmt.Errorf("%w: source_node_id and target_node_id must differ", ErrInvalidSignalingInput)
	}
	hint := NormalizeTransportKind(string(req.TransportHint))
	if !ValidTransportHint(hint) {
		return "", TicketClaims{}, fmt.Errorf("%w: unsupported transport_hint %q", ErrInvalidSignalingInput, req.TransportHint)
	}

	ttl := req.TTL
	if ttl <= 0 {
		ttl = b.defaultTTL
	}
	if ttl > MaxTicketTTL {
		ttl = MaxTicketTTL
	}

	now := b.nowFn()
	claims := TicketClaims{
		TicketID:              newSecureToken(12),
		SessionID:             sessionID,
		SpaceID:               spaceID,
		SourceNodeID:          src,
		TargetNodeID:          dst,
		TransportHint:         hint,
		Purpose:               strings.TrimSpace(req.Purpose),
		ClientCertFingerprint: strings.TrimSpace(req.ClientCertFingerprint),
		ServerCertFingerprint: strings.TrimSpace(req.ServerCertFingerprint),
		IssuedAtMs:            now.UnixMilli(),
		ExpiresAtMs:           now.Add(ttl).UnixMilli(),
	}

	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", TicketClaims{}, err
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sig := b.sign(encodedPayload)
	token := encodedPayload + "." + sig
	return token, claims, nil
}

// VerifyAndConsumeTicket validates signature, expiry, scope, mTLS fingerprint pinning,
// and single-use replay protection.
func (b *P2pSignalingBroker) VerifyAndConsumeTicket(token string, scope TicketVerifyScope) (TicketClaims, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return TicketClaims{}, ErrInvalidTicket
	}
	expectedSig := b.sign(parts[0])
	if !hmac.Equal([]byte(parts[1]), []byte(expectedSig)) {
		return TicketClaims{}, ErrInvalidTicket
	}

	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return TicketClaims{}, ErrInvalidTicket
	}
	var claims TicketClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return TicketClaims{}, ErrInvalidTicket
	}

	nowMs := b.nowFn().UnixMilli()
	if claims.ExpiresAtMs <= nowMs {
		return TicketClaims{}, ErrTicketExpired
	}

	if scope.SessionID != "" && claims.SessionID != scope.SessionID {
		return TicketClaims{}, ErrTicketScopeMismatch
	}
	if scope.SpaceID != "" && claims.SpaceID != scope.SpaceID {
		return TicketClaims{}, ErrTicketScopeMismatch
	}
	if scope.SourceNodeID != "" && claims.SourceNodeID != scope.SourceNodeID {
		return TicketClaims{}, ErrTicketScopeMismatch
	}
	if scope.TargetNodeID != "" && claims.TargetNodeID != scope.TargetNodeID {
		return TicketClaims{}, ErrTicketScopeMismatch
	}
	if claims.ClientCertFingerprint != "" && scope.ClientCertFingerprint != claims.ClientCertFingerprint {
		return TicketClaims{}, ErrTicketScopeMismatch
	}
	if claims.ServerCertFingerprint != "" && scope.ServerCertFingerprint != claims.ServerCertFingerprint {
		return TicketClaims{}, ErrTicketScopeMismatch
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneUsedTicketsLocked(nowMs)
	if _, alreadyUsed := b.usedTickets[claims.TicketID]; alreadyUsed {
		return TicketClaims{}, ErrTicketReplayed
	}
	b.usedTickets[claims.TicketID] = claims.ExpiresAtMs
	return claims, nil
}

// NegotiateDataPlane ranks advertised candidates (`lan > tailscale > ice > relay`),
// mints a short-lived ticket bound to the best route and optional mTLS cert fingerprints,
// records the signaling session, and emits the `p2p.offer` frame.
func (b *P2pSignalingBroker) NegotiateDataPlane(
	spaceID, sourceNodeID, targetNodeID, purpose string,
	sourceMTLSFP, targetMTLSFP string,
	candidates []DirectEndpointCandidate,
	ttl time.Duration,
) (NegotiationResult, error) {
	ranked := RankEndpoints(candidates)
	if len(ranked) == 0 {
		return NegotiationResult{}, ErrNoAvailableTransport
	}
	selected := ranked[0]
	sessionID := "p2p_" + newSecureToken(12)

	if sourceMTLSFP == "" {
		sourceMTLSFP = selected.MTLSFingerprint
	}

	ticket, claims, err := b.IssueTicket(TicketRequest{
		SessionID:             sessionID,
		SpaceID:               spaceID,
		SourceNodeID:          sourceNodeID,
		TargetNodeID:          targetNodeID,
		TransportHint:         selected.TransportHint,
		Purpose:               purpose,
		ClientCertFingerprint: sourceMTLSFP,
		ServerCertFingerprint: targetMTLSFP,
		TTL:                   ttl,
	})
	if err != nil {
		return NegotiationResult{}, err
	}

	nowMs := b.nowFn().UnixMilli()
	frame := P2PSignalFrame{
		Type:            FrameTypeP2POffer,
		SessionID:       sessionID,
		SpaceID:         claims.SpaceID,
		SourceNodeID:    claims.SourceNodeID,
		TargetNodeID:    claims.TargetNodeID,
		TransportHint:   selected.TransportHint,
		Ticket:          ticket,
		SDPOrEndpoint:   selected.Address,
		MTLSFingerprint: sourceMTLSFP,
		Candidates:      ranked,
		Purpose:         claims.Purpose,
		CreatedAtMs:     nowMs,
	}

	b.mu.Lock()
	b.sessions[sessionID] = &P2PSession{
		SessionID:       sessionID,
		SpaceID:         claims.SpaceID,
		SourceNodeID:    claims.SourceNodeID,
		TargetNodeID:    claims.TargetNodeID,
		Purpose:         claims.Purpose,
		SelectedHint:    selected.TransportHint,
		OfferEndpoint:   selected.Address,
		SourceMTLSFP:    sourceMTLSFP,
		TargetMTLSFP:    targetMTLSFP,
		State:           "offered",
		CreatedAtMs:     nowMs,
		ExpiresAtMs:     claims.ExpiresAtMs,
		RankedEndpoints: ranked,
	}
	b.mu.Unlock()

	return NegotiationResult{
		SessionID:        sessionID,
		Selected:         selected,
		RankedCandidates: ranked,
		Ticket:           ticket,
		Claims:           claims,
		OfferFrame:       frame,
	}, nil
}

// AcceptAnswer records a target node's `p2p.answer` frame for an active negotiation session.
func (b *P2pSignalingBroker) AcceptAnswer(answer P2PSignalFrame) (P2PSession, error) {
	sessionID := strings.TrimSpace(answer.SessionID)
	if sessionID == "" || strings.TrimSpace(answer.SDPOrEndpoint) == "" {
		return P2PSession{}, fmt.Errorf("%w: session_id and sdp_or_endpoint are required", ErrInvalidSignalingInput)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	sess, ok := b.sessions[sessionID]
	if !ok {
		return P2PSession{}, ErrSessionNotFound
	}
	nowMs := b.nowFn().UnixMilli()
	if sess.ExpiresAtMs <= nowMs {
		delete(b.sessions, sessionID)
		return P2PSession{}, ErrTicketExpired
	}
	if answer.SpaceID != "" && answer.SpaceID != sess.SpaceID {
		return P2PSession{}, ErrTicketScopeMismatch
	}
	if answer.SourceNodeID != "" && answer.SourceNodeID != sess.TargetNodeID {
		return P2PSession{}, ErrTicketScopeMismatch
	}
	if answer.TargetNodeID != "" && answer.TargetNodeID != sess.SourceNodeID {
		return P2PSession{}, ErrTicketScopeMismatch
	}

	sess.AnswerEndpoint = strings.TrimSpace(answer.SDPOrEndpoint)
	if answer.MTLSFingerprint != "" {
		sess.TargetMTLSFP = strings.TrimSpace(answer.MTLSFingerprint)
	}
	if ValidTransportHint(NormalizeTransportKind(string(answer.TransportHint))) {
		sess.SelectedHint = NormalizeTransportKind(string(answer.TransportHint))
	}
	sess.State = "answered"
	return cloneP2PSession(sess), nil
}

// AddICECandidate appends a `p2p.ice` candidate to an active signaling session.
func (b *P2pSignalingBroker) AddICECandidate(frame P2PSignalFrame) (P2PSession, error) {
	sessionID := strings.TrimSpace(frame.SessionID)
	cand := strings.TrimSpace(frame.SDPOrEndpoint)
	if sessionID == "" || cand == "" {
		return P2PSession{}, fmt.Errorf("%w: session_id and candidate sdp_or_endpoint are required", ErrInvalidSignalingInput)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	sess, ok := b.sessions[sessionID]
	if !ok {
		return P2PSession{}, ErrSessionNotFound
	}
	if sess.ExpiresAtMs <= b.nowFn().UnixMilli() {
		delete(b.sessions, sessionID)
		return P2PSession{}, ErrTicketExpired
	}
	if frame.SpaceID != "" && frame.SpaceID != sess.SpaceID {
		return P2PSession{}, ErrTicketScopeMismatch
	}
	sess.ICECandidates = append(sess.ICECandidates, cand)
	return cloneP2PSession(sess), nil
}

// GetSession returns a copy of an active P2P signaling session.
func (b *P2pSignalingBroker) GetSession(sessionID string) (P2PSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sess, ok := b.sessions[strings.TrimSpace(sessionID)]
	if !ok {
		return P2PSession{}, ErrSessionNotFound
	}
	if sess.ExpiresAtMs <= b.nowFn().UnixMilli() {
		delete(b.sessions, sess.SessionID)
		return P2PSession{}, ErrTicketExpired
	}
	return cloneP2PSession(sess), nil
}

// PruneExpired evicts expired sessions and consumed ticket tombstones.
func (b *P2pSignalingBroker) PruneExpired() (prunedSessions int, prunedTickets int) {
	nowMs := b.nowFn().UnixMilli()
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, sess := range b.sessions {
		if sess.ExpiresAtMs <= nowMs {
			delete(b.sessions, id)
			prunedSessions++
		}
	}
	prunedTickets = b.pruneUsedTicketsLocked(nowMs)
	return prunedSessions, prunedTickets
}

func (b *P2pSignalingBroker) pruneUsedTicketsLocked(nowMs int64) int {
	pruned := 0
	for tid, exp := range b.usedTickets {
		if exp <= nowMs {
			delete(b.usedTickets, tid)
			pruned++
		}
	}
	return pruned
}

func (b *P2pSignalingBroker) sign(payload string) string {
	mac := hmac.New(sha256.New, b.secret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func newSecureToken(byteLen int) string {
	buf := make([]byte, byteLen)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func cloneP2PSession(s *P2PSession) P2PSession {
	cp := *s
	if s.ICECandidates != nil {
		cp.ICECandidates = make([]string, len(s.ICECandidates))
		copy(cp.ICECandidates, s.ICECandidates)
	}
	if s.RankedEndpoints != nil {
		cp.RankedEndpoints = make([]DirectEndpointCandidate, len(s.RankedEndpoints))
		copy(cp.RankedEndpoints, s.RankedEndpoints)
	}
	return cp
}
