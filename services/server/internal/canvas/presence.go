package canvas

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// CollaboratorPalette matches SpatialPresenceHub.cs exactly.
var CollaboratorPalette = []string{
	"#2563EB",
	"#059669",
	"#D97706",
	"#DC2626",
	"#7C3AED",
	"#DB2777",
	"#0891B2",
	"#4F46E5",
}

const (
	defaultDragLockTTLMs   = int64(15_000)
	defaultStalePeerTTLMs  = int64(120_000)
	defaultPeerSendBufSize = 64
)

// PickColor deterministically maps a client ID to CollaboratorPalette via FNV-1a 32-bit hash,
// matching SpatialPresenceHub.PickColor.
func PickColor(key string) string {
	if key == "" {
		return CollaboratorPalette[0]
	}
	var hash uint32 = 2166136261
	for _, r := range key {
		hash ^= uint32(r)
		hash *= 16777619
	}
	return CollaboratorPalette[hash%uint32(len(CollaboratorPalette))]
}

// HumanDragLock records an active human drag/edit lock on an object so AI writes
// can never silently overwrite or steal an element a human is manipulating.
type HumanDragLock struct {
	BoardID     string `json:"board_id"`
	ObjectID    string `json:"object_id"`
	ClientID    string `json:"client_id"`
	DisplayName string `json:"display_name"`
	ExpiresAtMs int64  `json:"expires_at_unix_ms"`
}

// PeerConnection represents one connected real-time subscriber (human or AI) on a board.
type PeerConnection struct {
	BoardID      string
	ConnectionID string
	Send         chan []byte

	mu           sync.Mutex
	closed       bool
	collaborator Collaborator
}

func (p *PeerConnection) trySend(frame []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	select {
	case p.Send <- frame:
		return true
	default:
		// Slow consumer: drop oldest frame to keep presence/ops responsive without blocking hub.
		select {
		case <-p.Send:
		default:
		}
		select {
		case p.Send <- frame:
			return true
		default:
			return false
		}
	}
}

func (p *PeerConnection) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	close(p.Send)
}

func (p *PeerConnection) snapshot() Collaborator {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneCollaborator(p.collaborator)
}

// PresenceHub manages real-time multiplayer presence (human + AI cursors, viewport, selection,
// active drag/lock leases, and JSON broadcast fan-out) keyed strictly by board_id.
type PresenceHub struct {
	mu           sync.RWMutex
	nowFn        func() time.Time
	dragLockTTL  int64
	peersByBoard map[string]map[string]*PeerConnection // board_id -> conn_id -> peer
	locksByBoard map[string]map[string]HumanDragLock   // board_id -> object_id -> lock
}

// NewPresenceHub constructs a PresenceHub keyed by board_id.
func NewPresenceHub(nowFn func() time.Time) *PresenceHub {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &PresenceHub{
		nowFn:        nowFn,
		dragLockTTL:  defaultDragLockTTLMs,
		peersByBoard: make(map[string]map[string]*PeerConnection),
		locksByBoard: make(map[string]map[string]HumanDragLock),
	}
}

// RegisterPeer connects a human or AI collaborator to boardID and returns its PeerConnection.
func (h *PresenceHub) RegisterPeer(boardID, clientID, displayName, role, color string, agentInstanceID *string) *PeerConnection {
	boardID = strings.TrimSpace(boardID)
	connID := newCanvasID("conn_")
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		clientID = "peer-" + connID[len(connID)-8:]
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		if NormalizeActorKind(role) == ActorAI {
			displayName = "AI Collaborator"
		} else {
			displayName = "Collaborator"
		}
	}
	role = NormalizeActorKind(role)
	color = strings.TrimSpace(color)
	if color == "" {
		color = PickColor(clientID)
	}
	nowMs := h.nowFn().UnixMilli()

	var agentIDCopy *string
	if agentInstanceID != nil && strings.TrimSpace(*agentInstanceID) != "" {
		v := strings.TrimSpace(*agentInstanceID)
		agentIDCopy = &v
	}

	peer := &PeerConnection{
		BoardID:      boardID,
		ConnectionID: connID,
		Send:         make(chan []byte, defaultPeerSendBufSize),
		collaborator: Collaborator{
			ClientID:        clientID,
			DisplayName:     displayName,
			Color:           color,
			Role:            role,
			AgentInstanceID: agentIDCopy,
			Status:          "online",
			Selection:       []string{},
			ActiveTool:      "select",
			UpdatedAtUnixMs: nowMs,
		},
	}

	h.mu.Lock()
	boardPeers, ok := h.peersByBoard[boardID]
	if !ok {
		boardPeers = make(map[string]*PeerConnection)
		h.peersByBoard[boardID] = boardPeers
	}
	boardPeers[connID] = peer
	h.mu.Unlock()
	return peer
}

// UnregisterPeer disconnects a peer, releases any human drag locks held by that peer's client
// (when no other active connection for that client remains), and broadcasts presence_update.
func (h *PresenceHub) UnregisterPeer(boardID, connectionID string) {
	boardID = strings.TrimSpace(boardID)
	var removed *PeerConnection

	h.mu.Lock()
	if boardPeers, ok := h.peersByBoard[boardID]; ok {
		if peer, exists := boardPeers[connectionID]; exists {
			removed = peer
			delete(boardPeers, connectionID)
			if len(boardPeers) == 0 {
				delete(h.peersByBoard, boardID)
			}
		}
	}
	h.mu.Unlock()

	if removed == nil {
		return
	}

	snap := removed.snapshot()
	removed.close()
	removedClientID := snap.ClientID

	// Check if another active peer still represents removedClientID before clearing drag locks.
	remainingPeers := h.GetCollaborators(boardID)
	stillConnected := false
	for _, c := range remainingPeers {
		if c.ClientID == removedClientID {
			stillConnected = true
			break
		}
	}
	if !stillConnected {
		h.mu.Lock()
		if locks, lok := h.locksByBoard[boardID]; lok {
			for objID, lk := range locks {
				if lk.ClientID == removedClientID {
					delete(locks, objID)
				}
			}
			if len(locks) == 0 {
				delete(h.locksByBoard, boardID)
			}
		}
		h.mu.Unlock()
	}

	if removedClientID != "" && h.HasOpenPeers(boardID) {
		h.Broadcast(boardID, map[string]any{
			"type":              "presence_update",
			"board_id":          boardID,
			"removed_client_id": removedClientID,
			"collaborators":     remainingPeers,
		}, connectionID)
	}
}

// UpdatePresence applies a presence patch (cursor, viewport, selection, dragging locks) and broadcasts.
func (h *PresenceHub) UpdatePresence(boardID, connectionID string, patch PresencePatch) (*Collaborator, bool) {
	boardID = strings.TrimSpace(boardID)

	h.mu.RLock()
	boardPeers := h.peersByBoard[boardID]
	var peer *PeerConnection
	if boardPeers != nil {
		peer = boardPeers[connectionID]
	}
	h.mu.RUnlock()
	if peer == nil {
		return nil, false
	}

	nowMs := h.nowFn().UnixMilli()

	peer.mu.Lock()
	if peer.closed {
		peer.mu.Unlock()
		return nil, false
	}
	c := &peer.collaborator
	if strings.TrimSpace(patch.ClientID) != "" {
		c.ClientID = strings.TrimSpace(patch.ClientID)
		if strings.TrimSpace(patch.Color) == "" {
			c.Color = PickColor(c.ClientID)
		}
	}
	if strings.TrimSpace(patch.DisplayName) != "" {
		c.DisplayName = strings.TrimSpace(patch.DisplayName)
	}
	if strings.TrimSpace(patch.Color) != "" {
		c.Color = strings.TrimSpace(patch.Color)
	}
	if strings.TrimSpace(patch.Status) != "" {
		c.Status = strings.TrimSpace(patch.Status)
	}
	if patch.ClearCursor {
		c.CursorX = nil
		c.CursorY = nil
	} else {
		if patch.CursorX != nil && isFinite(*patch.CursorX) {
			v := *patch.CursorX
			c.CursorX = &v
		}
		if patch.CursorY != nil && isFinite(*patch.CursorY) {
			v := *patch.CursorY
			c.CursorY = &v
		}
	}
	if patch.HasSelection || patch.Selection != nil {
		sel := make([]string, 0, len(patch.Selection))
		for _, id := range patch.Selection {
			trimmed := strings.TrimSpace(id)
			if trimmed != "" {
				sel = append(sel, trimmed)
				if len(sel) >= 256 {
					break
				}
			}
		}
		c.Selection = sel
	}
	if patch.HasDraggingObjectIDs || patch.DraggingObjectIDs != nil {
		drags := make([]string, 0, len(patch.DraggingObjectIDs))
		for _, id := range patch.DraggingObjectIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed != "" {
				drags = append(drags, trimmed)
				if len(drags) >= 64 {
					break
				}
			}
		}
		c.DraggingObjectIDs = drags
	}
	if patch.Viewport != nil && isFinite(patch.Viewport.X) && isFinite(patch.Viewport.Y) && isFinite(patch.Viewport.Zoom) {
		vp := *patch.Viewport
		c.Viewport = &vp
	}
	if strings.TrimSpace(patch.ActiveTool) != "" {
		c.ActiveTool = strings.TrimSpace(patch.ActiveTool)
	}
	if patch.HasFollowingClientID {
		if patch.FollowingClientID == nil || strings.TrimSpace(*patch.FollowingClientID) == "" {
			c.FollowingClientID = nil
		} else {
			v := strings.TrimSpace(*patch.FollowingClientID)
			c.FollowingClientID = &v
		}
	}
	c.UpdatedAtUnixMs = nowMs
	updated := cloneCollaborator(*c)
	peer.mu.Unlock()

	// Synchronize human drag/edit locks when a human peer updates DraggingObjectIDs.
	if updated.Role == ActorHuman && (patch.HasDraggingObjectIDs || patch.DraggingObjectIDs != nil) {
		h.SetHumanDragLocks(boardID, updated.ClientID, updated.DisplayName, updated.DraggingObjectIDs, time.Duration(h.dragLockTTL)*time.Millisecond)
	}

	collaborators := h.GetCollaborators(boardID)
	h.Broadcast(boardID, map[string]any{
		"type":          "presence_update",
		"board_id":      boardID,
		"collaborator":  updated,
		"collaborators": collaborators,
	}, connectionID)

	return &updated, true
}

// SetHumanDragLocks replaces the active human drag/edit locks held by clientID on boardID.
// Passing an empty objectIDs slice releases all locks held by that human client.
func (h *PresenceHub) SetHumanDragLocks(boardID, clientID, displayName string, objectIDs []string, ttl time.Duration) {
	boardID = strings.TrimSpace(boardID)
	clientID = strings.TrimSpace(clientID)
	if boardID == "" || clientID == "" {
		return
	}
	if ttl <= 0 {
		ttl = time.Duration(h.dragLockTTL) * time.Millisecond
	}
	nowMs := h.nowFn().UnixMilli()
	expMs := nowMs + ttl.Milliseconds()

	h.mu.Lock()
	defer h.mu.Unlock()

	locks, ok := h.locksByBoard[boardID]
	if !ok {
		if len(objectIDs) == 0 {
			return
		}
		locks = make(map[string]HumanDragLock)
		h.locksByBoard[boardID] = locks
	}

	// Remove expired locks and previous locks held by clientID
	for oid, lk := range locks {
		if lk.ExpiresAtMs <= nowMs || lk.ClientID == clientID {
			delete(locks, oid)
		}
	}

	for _, oid := range objectIDs {
		oid = strings.TrimSpace(oid)
		if oid == "" {
			continue
		}
		locks[oid] = HumanDragLock{
			BoardID:     boardID,
			ObjectID:    oid,
			ClientID:    clientID,
			DisplayName: displayName,
			ExpiresAtMs: expMs,
		}
	}
	if len(locks) == 0 {
		delete(h.locksByBoard, boardID)
	}
}

// ActiveHumanLock returns the active human drag/edit lock for (boardID, objectID) if any.
func (h *PresenceHub) ActiveHumanLock(boardID, objectID string) (HumanDragLock, bool) {
	boardID = strings.TrimSpace(boardID)
	objectID = strings.TrimSpace(objectID)
	if boardID == "" || objectID == "" {
		return HumanDragLock{}, false
	}
	nowMs := h.nowFn().UnixMilli()

	h.mu.RLock()
	locks := h.locksByBoard[boardID]
	if locks == nil {
		h.mu.RUnlock()
		return HumanDragLock{}, false
	}
	lk, ok := locks[objectID]
	h.mu.RUnlock()

	if !ok || lk.ExpiresAtMs <= nowMs {
		return HumanDragLock{}, false
	}
	return lk, true
}

// GetCollaborators returns all active human and AI collaborators on boardID, sorted by
// role (human first, then ai) and ClientID ascending.
func (h *PresenceHub) GetCollaborators(boardID string) []Collaborator {
	boardID = strings.TrimSpace(boardID)
	nowMs := h.nowFn().UnixMilli()

	h.mu.RLock()
	boardPeers := h.peersByBoard[boardID]
	if len(boardPeers) == 0 {
		h.mu.RUnlock()
		return []Collaborator{}
	}
	peers := make([]*PeerConnection, 0, len(boardPeers))
	for _, p := range boardPeers {
		peers = append(peers, p)
	}
	h.mu.RUnlock()

	byClient := make(map[string]Collaborator, len(peers))
	for _, peer := range peers {
		dto := peer.snapshot()
		if nowMs-dto.UpdatedAtUnixMs > defaultStalePeerTTLMs {
			continue
		}
		if existing, ok := byClient[dto.ClientID]; !ok || dto.UpdatedAtUnixMs >= existing.UpdatedAtUnixMs {
			byClient[dto.ClientID] = dto
		}
	}

	out := make([]Collaborator, 0, len(byClient))
	for _, c := range byClient {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role == ActorHuman
		}
		return out[i].ClientID < out[j].ClientID
	})
	return out
}

// HasOpenPeers reports whether boardID has any connected peers.
func (h *PresenceHub) HasOpenPeers(boardID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.peersByBoard[strings.TrimSpace(boardID)]) > 0
}

// Broadcast serializes frame as JSON and pushes it to every connected peer on boardID
// except excludeConnectionID.
func (h *PresenceHub) Broadcast(boardID string, frame any, excludeConnectionID string) {
	boardID = strings.TrimSpace(boardID)
	h.mu.RLock()
	boardPeers := h.peersByBoard[boardID]
	if len(boardPeers) == 0 {
		h.mu.RUnlock()
		return
	}
	targets := make([]*PeerConnection, 0, len(boardPeers))
	for connID, p := range boardPeers {
		if excludeConnectionID != "" && connID == excludeConnectionID {
			continue
		}
		targets = append(targets, p)
	}
	h.mu.RUnlock()

	if len(targets) == 0 {
		return
	}
	payload, err := json.Marshal(frame)
	if err != nil {
		return
	}
	for _, peer := range targets {
		peer.trySend(payload)
	}
}

func cloneCollaborator(src Collaborator) Collaborator {
	out := src
	if src.AgentInstanceID != nil {
		v := *src.AgentInstanceID
		out.AgentInstanceID = &v
	}
	if src.CursorX != nil {
		v := *src.CursorX
		out.CursorX = &v
	}
	if src.CursorY != nil {
		v := *src.CursorY
		out.CursorY = &v
	}
	if src.Viewport != nil {
		v := *src.Viewport
		out.Viewport = &v
	}
	if src.FollowingClientID != nil {
		v := *src.FollowingClientID
		out.FollowingClientID = &v
	}
	out.Selection = make([]string, len(src.Selection))
	copy(out.Selection, src.Selection)
	if src.DraggingObjectIDs != nil {
		out.DraggingObjectIDs = make([]string, len(src.DraggingObjectIDs))
		copy(out.DraggingObjectIDs, src.DraggingObjectIDs)
	}
	return out
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func newCanvasID(prefix string) string {
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	return prefix + hex.EncodeToString(buf)
}
