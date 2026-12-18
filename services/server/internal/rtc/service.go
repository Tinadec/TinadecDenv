package rtc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// Service manages RTC rooms, TURN REST credentials, and the SelfHost pion/webrtc SFU.
type Service struct {
	cfg       Config
	store     store.Store
	gate      license.LicenseGate
	eval      *perm.Evaluator
	mode       protocol.HostMode
	enableSFU  bool
	clock      func() int64
	runtimeCfg *RuntimeConfigManager

	apiMu        sync.RWMutex
	api          *webrtc.API
	apiNATKey    string
	udpMuxHandle ice.UDPMux
	ownedUDPMux  net.PacketConn

	senderMu sync.RWMutex
	sender   SignalSender

	roomsMu   sync.RWMutex
	rooms     map[string]*roomState
	convRooms map[convKey]string
	closed    atomic.Bool
}

// NewService constructs an RTC Service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil {
		return nil, errors.New("rtc: Store is required")
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.Evaluator == nil {
		cfg.Evaluator = perm.NewEvaluator(cfg.Store, cfg.Store, cfg.Store)
	}
	mode := cfg.Mode
	if !mode.Valid() {
		mode = cfg.Store.Mode()
	}
	enableSFU := mode == protocol.HostModeSelfhost
	if cfg.EnableSFU != nil {
		enableSFU = *cfg.EnableSFU
	}
	if !cfg.DisableDefaultSTUN && len(cfg.STUNServers) == 0 {
		cfg.STUNServers = []string{"stun:stun.l.google.com:19302"}
	}
	if cfg.TURNCredentialTTL <= 0 {
		cfg.TURNCredentialTTL = time.Hour
	}

	var api *webrtc.API
	var ownedConn net.PacketConn
	var udpMuxHandle ice.UDPMux
	if enableSFU {
		var err error
		api, ownedConn, udpMuxHandle, err = buildWebRTCAPI(cfg)
		if err != nil {
			return nil, err
		}
	}

	rtCfgMgr := cfg.RuntimeConfig
	if rtCfgMgr == nil {
		stunDefaults := []string{}
		if len(cfg.STUNServers) > 0 {
			stunDefaults = append([]string(nil), cfg.STUNServers...)
		}
		rtCfgMgr = NewRuntimeConfigManager(RuntimeConfigManagerOptions{
			Store: cfg.Store,
			Defaults: RuntimeConfig{
				Provider:             ProviderBuiltinPion,
				STUNServers:          stunDefaults,
				TURNURLs:             append([]string(nil), cfg.TURNURLs...),
				TURNSharedSecret:     cfg.TURNSharedSecret,
				TURNCredentialTTLSec: int(cfg.TURNCredentialTTL.Seconds()),
				NAT1To1IPs:           append([]string(nil), cfg.NAT1To1IPs...),
			},
			Clock:                 cfg.Clock,
			AllowLoopbackForTests: cfg.AllowLoopbackForTests,
		})
	}

	svc := &Service{
		cfg:          cfg,
		store:        cfg.Store,
		gate:         cfg.LicenseGate,
		eval:         cfg.Evaluator,
		mode:         mode,
		enableSFU:    enableSFU,
		clock:        cfg.Clock,
		runtimeCfg:   rtCfgMgr,
		api:          api,
		apiNATKey:    strings.Join(cfg.NAT1To1IPs, ","),
		udpMuxHandle: udpMuxHandle,
		ownedUDPMux:  ownedConn,
		sender:       cfg.SignalSender,
		rooms:        make(map[string]*roomState),
		convRooms:    make(map[convKey]string),
	}
	registerRTCServiceForStore(cfg.Store, svc)
	return svc, nil
}

// RuntimeConfig returns the hot-reloadable RuntimeConfigManager backing this Service.
func (s *Service) RuntimeConfig() *RuntimeConfigManager {
	return s.runtimeCfg
}

func (s *Service) resolveDisplayName(ctx context.Context, channelID, userID string) string {
	if m, err := s.store.GetChannelMember(ctx, channelID, userID); err == nil {
		if dn := strings.TrimSpace(m.DisplayName); dn != "" {
			return dn
		}
		if h := strings.TrimSpace(m.Handle); h != "" {
			return h
		}
	}
	if u, err := s.store.GetUserByID(ctx, userID); err == nil {
		if dn := strings.TrimSpace(u.DisplayName); dn != "" {
			return dn
		}
		if h := strings.TrimSpace(u.Handle); h != "" {
			return h
		}
	}
	return userID
}

// CreateRoomWithProvider creates or returns the active RTC room and mints a pluggable
// provider connection descriptor (builtin_pion, livekit HS256 JWT, or external_sfu JWT).
func (s *Service) CreateRoomWithProvider(ctx context.Context, channelID, userID string, req protocol.CreateRtcRoomRequest) (RoomJoinResponse, error) {
	return s.CreateRoomWithOptions(ctx, channelID, userID, req, "")
}

// CreateRoomWithOptions creates or returns the active RTC room, synchronizes discoverable call
// room state + call_card message + rtc.room_state broadcast (when NotesService is attached),
// and mints a pluggable provider connection descriptor.
func (s *Service) CreateRoomWithOptions(ctx context.Context, channelID, userID string, req protocol.CreateRtcRoomRequest, rawMode string) (RoomJoinResponse, error) {
	callMode := normalizeCallMode(rawMode, req.MediaKind)
	if !req.MediaKind.Valid() && strings.TrimSpace(rawMode) != "" {
		req.MediaKind = mediaKindForCallMode(callMode)
	}
	base, err := s.CreateRoom(ctx, channelID, userID, req)
	if err != nil {
		return RoomJoinResponse{}, err
	}
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rtCfg := s.loadRuntimeConfig(ctx)
	prov := ResolveProvider(rtCfg, s.clock)
	tokRes, err := prov.IssueRoomToken(ctx, RoomTokenRequest{
		ChannelID:      cid,
		ConversationID: base.ConversationID,
		RoomID:         base.RoomID,
		UserID:         uid,
		DisplayName:    s.resolveDisplayName(ctx, cid, uid),
	})
	if err != nil {
		return RoomJoinResponse{}, err
	}

	resp := RoomJoinResponse{
		RtcRoomResponse: base,
		Provider:        tokRes.Provider,
		Endpoint:        tokRes.Endpoint,
		Token:           tokRes.Token,
		ExpiresAt:       tokRes.ExpiresAt,
		DERPServers:     nonNilDERPs(rtCfg.DERPServers),
		Mode:            callMode,
	}

	if ns := lookupNotesServiceForStore(s.store); ns != nil {
		if callState, cErr := ns.EnsureCallRoomStarted(ctx, cid, uid, base.RoomID, base.ConversationID, callMode); cErr == nil {
			csCopy := callState
			resp.Mode = callState.Mode
			resp.MeetingID = callState.MeetingID
			resp.CallMessageID = callState.CallMessageID
			resp.Room = &csCopy
			if len(callState.Participants) > 0 {
				ids := make([]string, 0, len(callState.Participants))
				for _, p := range callState.Participants {
					ids = append(ids, p.UserID)
				}
				resp.Participants = ids
			}
		}
	}

	return resp, nil
}

// EvictRoom closes and removes an in-memory SFU room (called when a call ends via REST leave).
func (s *Service) EvictRoom(roomID string) {
	rid := strings.TrimSpace(roomID)
	if rid == "" {
		return
	}
	s.roomsMu.Lock()
	room, ok := s.rooms[rid]
	if ok {
		delete(s.rooms, rid)
		ck := convKey{ChannelID: room.channelID, ConversationID: room.conversationID}
		if mapped, exists := s.convRooms[ck]; exists && mapped == rid {
			delete(s.convRooms, ck)
		}
	}
	s.roomsMu.Unlock()
	if !ok || room == nil {
		return
	}
	room.mu.Lock()
	room.closed = true
	peers := make([]*peerSession, 0, len(room.peers))
	for _, p := range room.peers {
		peers = append(peers, p)
	}
	room.peers = make(map[peerKey]*peerSession)
	room.tracks = make(map[string]*publishedTrack)
	room.mu.Unlock()
	for _, p := range peers {
		s.cleanupRemovedPeer(p, nil, nil)
	}
}

// RemoveUserPeersFromRoom tears down all SFU peer connections belonging to userID in roomID
// without re-entering NotesService.SyncPeerLeft (used when LeaveCallRoom already updated DB).
func (s *Service) RemoveUserPeersFromRoom(roomID, userID string) {
	rid := strings.TrimSpace(roomID)
	uid := strings.TrimSpace(userID)
	if rid == "" || uid == "" {
		return
	}
	s.roomsMu.RLock()
	room := s.rooms[rid]
	s.roomsMu.RUnlock()
	if room == nil {
		return
	}
	room.mu.RLock()
	keys := make([]peerKey, 0)
	for pk := range room.peers {
		if pk.UserID == uid {
			keys = append(keys, pk)
		}
	}
	room.mu.RUnlock()
	for _, pk := range keys {
		s.removePeerWithSync(rid, pk, nil, nil, "", true, false)
	}
}

// SetSignalSender wires or replaces the outbound SignalSender (e.g. *gateway.Hub).
func (s *Service) SetSignalSender(sender SignalSender) {
	s.senderMu.Lock()
	s.sender = sender
	s.senderMu.Unlock()
}

// Close tears down all active SFU peer connections, rooms, and any owned UDP mux socket.
func (s *Service) Close() error {
	s.closed.Store(true)
	unregisterRTCServiceForStore(s.store, s)
	s.roomsMu.Lock()
	rooms := make([]*roomState, 0, len(s.rooms))
	for _, r := range s.rooms {
		rooms = append(rooms, r)
	}
	s.rooms = make(map[string]*roomState)
	s.convRooms = make(map[convKey]string)
	s.roomsMu.Unlock()

	for _, r := range rooms {
		r.mu.Lock()
		r.closed = true
		peers := make([]*peerSession, 0, len(r.peers))
		for _, p := range r.peers {
			peers = append(peers, p)
		}
		r.peers = make(map[peerKey]*peerSession)
		r.tracks = make(map[string]*publishedTrack)
		r.mu.Unlock()

		for _, p := range peers {
			s.cleanupRemovedPeer(p, nil, nil)
		}
	}

	if s.ownedUDPMux != nil {
		return s.ownedUDPMux.Close()
	}
	return nil
}

// CreateRoom creates or returns the active RTC room for a conversation after checking
// conversation visibility (including zero-visibility guest isolation).
func (s *Service) CreateRoom(ctx context.Context, channelID, userID string, req protocol.CreateRtcRoomRequest) (protocol.RtcRoomResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	convID := strings.TrimSpace(req.ConversationID)
	if cid == "" || convID == "" {
		return protocol.RtcRoomResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id and conversation_id are required", nil)
	}
	if uid == "" {
		return protocol.RtcRoomResponse{}, ErrUnauthorized
	}
	if !req.MediaKind.Valid() {
		return protocol.RtcRoomResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid media_kind", nil)
	}

	conv, err := s.store.GetConversation(ctx, cid, convID, uid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.RtcRoomResponse{}, ErrConversationNotFound
		}
		return protocol.RtcRoomResponse{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, uid, conv)
	if err != nil {
		return protocol.RtcRoomResponse{}, err
	}
	if !canRead {
		return protocol.RtcRoomResponse{}, ErrForbidden
	}

	iceServers := s.buildICEServers(ctx, cid, uid, true)
	ck := convKey{ChannelID: cid, ConversationID: conv.ID}

	s.roomsMu.Lock()
	if s.closed.Load() {
		s.roomsMu.Unlock()
		return protocol.RtcRoomResponse{}, ErrRoomNotFound
	}
	if existingID, ok := s.convRooms[ck]; ok {
		if existing, exists := s.rooms[existingID]; exists {
			existing.mu.Lock()
			if !existing.closed {
				if req.MediaKind == protocol.RtcMediaKindAudioScreen {
					existing.mediaKind = protocol.RtcMediaKindAudioScreen
				}
				existing.iceServers = iceServers
				participants := existing.participantIDsLocked()
				rid := existing.id
				cvID := existing.conversationID
				existing.mu.Unlock()
				s.roomsMu.Unlock()
				return protocol.RtcRoomResponse{
					RoomID:         rid,
					ConversationID: cvID,
					ICEServers:     iceServers,
					Participants:   participants,
				}, nil
			}
			existing.mu.Unlock()
			delete(s.rooms, existingID)
		}
		delete(s.convRooms, ck)
	}

	roomID := protocol.NewID(protocol.IdPrefixRTCRoom)
	room := &roomState{
		id:             roomID,
		channelID:      cid,
		conversationID: conv.ID,
		mediaKind:      req.MediaKind,
		iceServers:     iceServers,
		peers:          make(map[peerKey]*peerSession),
		tracks:         make(map[string]*publishedTrack),
	}
	s.rooms[roomID] = room
	s.convRooms[ck] = roomID
	s.roomsMu.Unlock()

	return protocol.RtcRoomResponse{
		RoomID:         roomID,
		ConversationID: conv.ID,
		ICEServers:     iceServers,
		Participants:   []string{},
	}, nil
}

// GetRoom returns the current snapshot of an active RTC room if the caller can read its conversation.
func (s *Service) GetRoom(ctx context.Context, channelID, userID, roomID string) (protocol.RtcRoomResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rid := strings.TrimSpace(roomID)
	if cid == "" || rid == "" {
		return protocol.RtcRoomResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "room_id is required", nil)
	}
	if uid == "" {
		return protocol.RtcRoomResponse{}, ErrUnauthorized
	}

	s.roomsMu.RLock()
	room := s.rooms[rid]
	s.roomsMu.RUnlock()
	if room == nil || room.channelID != cid {
		return protocol.RtcRoomResponse{}, ErrRoomNotFound
	}

	conv, err := s.store.GetConversation(ctx, cid, room.conversationID, uid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.RtcRoomResponse{}, ErrConversationNotFound
		}
		return protocol.RtcRoomResponse{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, uid, conv)
	if err != nil {
		return protocol.RtcRoomResponse{}, err
	}
	if !canRead {
		return protocol.RtcRoomResponse{}, ErrForbidden
	}

	room.mu.RLock()
	if room.closed {
		room.mu.RUnlock()
		return protocol.RtcRoomResponse{}, ErrRoomNotFound
	}
	participants := room.participantIDsLocked()
	iceServers := append([]protocol.IceServerDto(nil), room.iceServers...)
	cvID := room.conversationID
	room.mu.RUnlock()

	return protocol.RtcRoomResponse{
		RoomID:         rid,
		ConversationID: cvID,
		ICEServers:     iceServers,
		Participants:   participants,
	}, nil
}

// ServeCreateRoom handles POST /api/v1/rtc/rooms once cmd/shared has authenticated the ChannelContext.
func (s *Service) ServeCreateRoom(w http.ResponseWriter, r *http.Request, channelID, userID string) {
	if r.Method != http.MethodPost {
		writeRTCError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	var req struct {
		protocol.CreateRtcRoomRequest
		Mode string `json:"mode,omitempty"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		writeRTCError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON body", err))
		return
	}
	resp, err := s.CreateRoomWithOptions(r.Context(), channelID, userID, req.CreateRtcRoomRequest, req.Mode)
	if err != nil {
		writeRTCError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

// ServeTurnCredentials handles GET /api/v1/rtc/turn-credentials once cmd/shared has authenticated the ChannelContext.
func (s *Service) ServeTurnCredentials(w http.ResponseWriter, r *http.Request, channelID, userID string) {
	if r.Method != http.MethodGet {
		writeRTCError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	resp, err := s.GetTurnCredentialsExtended(r.Context(), channelID, userID)
	if err != nil {
		writeRTCError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

func writeJSONResponse(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, `{"code":"internal_error","message":"failed to encode JSON"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func writeRTCError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := strings.TrimSpace(w.Header().Get("X-Request-Id"))
	if reqID == "" {
		reqID = strings.TrimSpace(r.Header.Get("X-Request-Id"))
	}
	if reqID == "" {
		reqID = protocol.NewID("req_")
	}
	w.Header().Set("X-Request-Id", reqID)

	type problemErr interface {
		ToProblemDetails(requestID string) protocol.ProblemDetails
	}
	var pe problemErr
	var pd protocol.ProblemDetails
	status := http.StatusInternalServerError
	if errors.As(err, &pe) {
		pd = pe.ToProblemDetails(reqID)
		if pd.Status != nil && *pd.Status > 0 {
			status = int(*pd.Status)
		}
	} else {
		re := newError(http.StatusInternalServerError, "internal_error", "internal server error", err)
		pd = re.ToProblemDetails(reqID)
		status = http.StatusInternalServerError
	}
	if pd.Details == nil {
		pd.Details = map[string]json.RawMessage{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(pd)
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
