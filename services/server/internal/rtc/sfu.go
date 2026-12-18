package rtc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type convKey struct {
	ChannelID      string
	ConversationID string
}

type peerKey struct {
	UserID   string
	DeviceID string
}

func normalizePeerKey(userID, deviceID string) peerKey {
	uid := strings.TrimSpace(userID)
	did := strings.TrimSpace(deviceID)
	if did == "" {
		did = uid
	}
	return peerKey{UserID: uid, DeviceID: did}
}

type roomState struct {
	id             string
	channelID      string
	conversationID string
	mediaKind      protocol.RtcMediaKind
	iceServers     []protocol.IceServerDto

	mu     sync.RWMutex
	closed bool
	peers  map[peerKey]*peerSession
	tracks map[string]*publishedTrack
}

func (r *roomState) participantIDsLocked() []string {
	seen := make(map[string]struct{}, len(r.peers))
	out := make([]string, 0, len(r.peers))
	for k := range r.peers {
		if _, ok := seen[k.UserID]; ok {
			continue
		}
		seen[k.UserID] = struct{}{}
		out = append(out, k.UserID)
	}
	return out
}

type publishedTrack struct {
	key        string
	owner      peerKey
	ownerPC    *webrtc.PeerConnection
	kind       webrtc.RTPCodecType
	remoteSSRC uint32
	localTrack *webrtc.TrackLocalStaticRTP
	stopOnce   sync.Once
}

type peerSession struct {
	key           peerKey
	room          *roomState
	sessionRefVal atomic.Value
	pc            *webrtc.PeerConnection
	currentPC     atomic.Pointer[webrtc.PeerConnection]

	signalingMu        sync.Mutex
	pendingCandidates  []webrtc.ICECandidateInit
	subscribedTracks   map[string]*webrtc.RTPSender
	renegotiatePending bool
	makingOffer        bool
	pendingOfferSDP    string
	pendingOfferRef    string
	closed             atomic.Bool
}

func (p *peerSession) setSessionRef(ref string) {
	p.sessionRefVal.Store(ref)
}

func (p *peerSession) getSessionRef() string {
	v, _ := p.sessionRefVal.Load().(string)
	return v
}

func (p *peerSession) isCurrentPC(pc *webrtc.PeerConnection) bool {
	return pc != nil && p.currentPC.Load() == pc
}

func LoopbackSettingEngine() webrtc.SettingEngine {
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip != nil && ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return settings
}

func buildWebRTCAPI(cfg Config) (*webrtc.API, net.PacketConn, ice.UDPMux, error) {
	se := webrtc.SettingEngine{}

	if cfg.LoopbackOnly {
		se = LoopbackSettingEngine()
	} else {
		se.SetIncludeLoopbackCandidate(cfg.IncludeLoopbackCandidate)
		if len(cfg.NAT1To1IPs) > 0 {
			se.SetNAT1To1IPs(cfg.NAT1To1IPs, webrtc.ICECandidateTypeHost)
		}
	}
	if cfg.ICEDisconnectedTimeout > 0 || cfg.ICEFailedTimeout > 0 {
		disc := cfg.ICEDisconnectedTimeout
		if disc <= 0 {
			disc = 5 * time.Second
		}
		fail := cfg.ICEFailedTimeout
		if fail <= 0 {
			fail = 10 * time.Second
		}
		se.SetICETimeouts(disc, fail, 2*time.Second)
	}

	var ownedConn net.PacketConn
	var muxHandle ice.UDPMux
	if cfg.ICEUDPMux != nil {
		muxHandle = cfg.ICEUDPMux
		se.SetICEUDPMux(cfg.ICEUDPMux)
	} else if cfg.ICEUDPMuxPort > 0 {
		listenIP := strings.TrimSpace(cfg.ICEUDPMuxListenIP)
		if cfg.LoopbackOnly {
			listenIP = "127.0.0.1"
		} else if listenIP == "" {
			listenIP = "0.0.0.0"
		}
		ip := net.ParseIP(listenIP)
		if ip == nil {
			return nil, nil, nil, fmt.Errorf("rtc: invalid ICEUDPMuxListenIP %q", listenIP)
		}
		conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip, Port: cfg.ICEUDPMuxPort})
		if err != nil {
			return nil, nil, nil, fmt.Errorf("rtc: listen ICE UDP mux port %d: %w", cfg.ICEUDPMuxPort, err)
		}
		ownedConn = conn
		muxHandle = webrtc.NewICEUDPMux(nil, conn)
		se.SetICEUDPMux(muxHandle)
	} else if cfg.UDPPortMin > 0 || cfg.UDPPortMax > 0 {
		if err := se.SetEphemeralUDPPortRange(cfg.UDPPortMin, cfg.UDPPortMax); err != nil {
			return nil, nil, nil, fmt.Errorf("rtc: invalid UDP port range [%d, %d]: %w", cfg.UDPPortMin, cfg.UDPPortMax, err)
		}
	}

	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		if ownedConn != nil {
			_ = ownedConn.Close()
		}
		return nil, nil, nil, fmt.Errorf("rtc: register default codecs: %w", err)
	}

	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		if ownedConn != nil {
			_ = ownedConn.Close()
		}
		return nil, nil, nil, fmt.Errorf("rtc: register default interceptors: %w", err)
	}

	api := webrtc.NewAPI(
		webrtc.WithSettingEngine(se),
		webrtc.WithMediaEngine(me),
		webrtc.WithInterceptorRegistry(ir),
	)
	return api, ownedConn, muxHandle, nil
}

func (s *Service) getWebRTCAPI(ctx context.Context) *webrtc.API {
	if s.cfg.LoopbackOnly {
		s.apiMu.RLock()
		api := s.api
		s.apiMu.RUnlock()
		return api
	}
	rtCfg := s.loadRuntimeConfig(ctx)
	natKey := strings.Join(rtCfg.NAT1To1IPs, ",")
	s.apiMu.RLock()
	if s.api != nil && s.apiNATKey == natKey {
		api := s.api
		s.apiMu.RUnlock()
		return api
	}
	s.apiMu.RUnlock()

	s.apiMu.Lock()
	defer s.apiMu.Unlock()
	if s.api != nil && s.apiNATKey == natKey {
		return s.api
	}
	cloneCfg := s.cfg
	cloneCfg.NAT1To1IPs = append([]string(nil), rtCfg.NAT1To1IPs...)
	if s.udpMuxHandle != nil {
		cloneCfg.ICEUDPMux = s.udpMuxHandle
		cloneCfg.ICEUDPMuxPort = 0
	}
	if newAPI, _, _, err := buildWebRTCAPI(cloneCfg); err == nil {
		s.api = newAPI
		s.apiNATKey = natKey
	}
	return s.api
}

// HandleRtcSignal implements gateway.RtcSignalHandler for SFU / room signaling.
func (s *Service) HandleRtcSignal(ctx context.Context, channelID, userID, deviceID string, payload protocol.RtcSignalPayload) error {
	if !s.enableSFU {
		return ErrUnsupportedMode
	}
	if !payload.Kind.Valid() {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid rtc signal kind", nil)
	}
	if strings.TrimSpace(payload.SessionRef) == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "session_ref is required", nil)
	}
	if payload.RoomID == nil || strings.TrimSpace(*payload.RoomID) == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "room_id is required for SFU signaling", nil)
	}
	roomID := strings.TrimSpace(*payload.RoomID)

	s.roomsMu.RLock()
	room := s.rooms[roomID]
	s.roomsMu.RUnlock()
	if room == nil || room.channelID != channelID {
		return ErrRoomNotFound
	}

	conv, err := s.store.GetConversation(ctx, channelID, room.conversationID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrConversationNotFound
		}
		return err
	}
	canRead, err := s.eval.CanReadConversation(ctx, channelID, userID, conv)
	if err != nil {
		return err
	}
	if !canRead {
		return ErrForbidden
	}

	pk := normalizePeerKey(userID, deviceID)
	switch payload.Kind {
	case protocol.RtcSignalKindSFUJoin:
		return s.handleSFUJoin(room, pk, payload.SessionRef)
	case protocol.RtcSignalKindOffer:
		if payload.SDP == nil || strings.TrimSpace(*payload.SDP) == "" {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "sdp is required for offer", nil)
		}
		return s.handleSFUOffer(room, pk, payload.SessionRef, *payload.SDP)
	case protocol.RtcSignalKindAnswer:
		if payload.SDP == nil || strings.TrimSpace(*payload.SDP) == "" {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "sdp is required for answer", nil)
		}
		return s.handleSFUAnswer(room, pk, *payload.SDP)
	case protocol.RtcSignalKindICECandidate:
		if payload.Candidate == nil || strings.TrimSpace(payload.Candidate.Candidate) == "" {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "candidate is required for ice_candidate", nil)
		}
		return s.handleSFUICECandidate(room, pk, *payload.Candidate)
	case protocol.RtcSignalKindSFULeave, protocol.RtcSignalKindHangup:
		s.removePeer(room.id, pk, nil, nil, payload.SessionRef, true)
		return nil
	default:
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported SFU signal kind", nil)
	}
}

func (s *Service) newPeerConnectionForSession(room *roomState, peer *peerSession, pk peerKey) (*webrtc.PeerConnection, error) {
	var config webrtc.Configuration
	if !s.cfg.LoopbackOnly {
		room.mu.RLock()
		config.ICEServers = toWebRTCICEServers(room.iceServers)
		room.mu.RUnlock()
	}
	pc, err := s.getWebRTCAPI(context.Background()).NewPeerConnection(config)
	if err != nil {
		return nil, fmt.Errorf("rtc: create peer connection: %w", err)
	}

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil || peer.closed.Load() || !peer.isCurrentPC(pc) {
			return
		}
		candJSON := c.ToJSON()
		var idx *int32
		if candJSON.SDPMLineIndex != nil {
			v := int32(*candJSON.SDPMLineIndex)
			idx = &v
		}
		roomID := room.id
		convID := room.conversationID
		s.sendSignal(room.channelID, pk.UserID, pk.DeviceID, protocol.RtcSignalPayload{
			Kind:           protocol.RtcSignalKindICECandidate,
			SessionRef:     peer.getSessionRef(),
			RoomID:         &roomID,
			ConversationID: &convID,
			Candidate: &protocol.RtcIceCandidateDto{
				Candidate:     candJSON.Candidate,
				SDPMid:        candJSON.SDPMid,
				SDPMlineIndex: idx,
			},
		})
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			if !peer.isCurrentPC(pc) {
				return
			}
			s.removePeer(room.id, pk, peer, pc, "", true)
		}
	})

	pc.OnTrack(func(remote *webrtc.TrackRemote, recv *webrtc.RTPReceiver) {
		if peer.closed.Load() || !peer.isCurrentPC(pc) {
			return
		}
		trackID := fmt.Sprintf("%s_%s_%s_%d", remote.ID(), pk.UserID, pk.DeviceID, remote.SSRC())
		streamID := fmt.Sprintf("%s_%s_%s", remote.StreamID(), pk.UserID, pk.DeviceID)
		localTrack, err := webrtc.NewTrackLocalStaticRTP(remote.Codec().RTPCodecCapability, trackID, streamID)
		if err != nil {
			return
		}
		tKey := fmt.Sprintf("%s:%s:%s:%d", pk.UserID, pk.DeviceID, remote.ID(), remote.SSRC())
		pub := &publishedTrack{
			key:        tKey,
			owner:      pk,
			ownerPC:    pc,
			kind:       remote.Kind(),
			remoteSSRC: uint32(remote.SSRC()),
			localTrack: localTrack,
		}

		room.mu.Lock()
		if room.closed || peer.closed.Load() || !peer.isCurrentPC(pc) {
			room.mu.Unlock()
			return
		}
		if cur, exists := room.peers[pk]; !exists || cur != peer {
			room.mu.Unlock()
			return
		}
		room.tracks[tKey] = pub
		otherPeers := make([]*peerSession, 0, len(room.peers))
		for k, other := range room.peers {
			if k != pk && !other.closed.Load() {
				otherPeers = append(otherPeers, other)
			}
		}
		room.mu.Unlock()

		// Forward RTP packets from publisher to SFU TrackLocalStaticRTP.
		go s.forwardTrackRTP(room, pub, remote)

		// Subscribe all other peers to this new track and renegotiate.
		for _, other := range otherPeers {
			if s.attachTrackToPeer(other, pub) {
				s.renegotiatePeer(other)
			}
		}
	})

	return pc, nil
}

func (s *Service) handleSFUJoin(room *roomState, pk peerKey, sessionRef string) error {
	if s.closed.Load() {
		return ErrRoomNotFound
	}
	room.mu.RLock()
	roomClosed := room.closed
	room.mu.RUnlock()
	if roomClosed {
		return ErrRoomNotFound
	}

	peer := &peerSession{
		key:              pk,
		room:             room,
		subscribedTracks: make(map[string]*webrtc.RTPSender),
	}
	peer.setSessionRef(sessionRef)

	pc, err := s.newPeerConnectionForSession(room, peer, pk)
	if err != nil {
		return err
	}
	peer.pc = pc
	peer.currentPC.Store(pc)

	var prev *peerSession
	var prevOwnedTracks []*publishedTrack
	var existingTracks []*publishedTrack
	var otherPeers []*peerSession

	// Register peer in room, atomically displacing any prior session for the same (user, device),
	// and snapshot existing tracks from other peers.
	room.mu.Lock()
	if room.closed || s.closed.Load() {
		room.mu.Unlock()
		peer.closed.Store(true)
		_ = pc.Close()
		return ErrRoomNotFound
	}
	if existing, ok := room.peers[pk]; ok && existing != nil {
		prev = existing
		prev.closed.Store(true)
		for k, tr := range room.tracks {
			if tr.owner == pk {
				prevOwnedTracks = append(prevOwnedTracks, tr)
				delete(room.tracks, k)
			}
		}
	}
	room.peers[pk] = peer
	for _, tr := range room.tracks {
		if tr.owner != pk {
			existingTracks = append(existingTracks, tr)
		}
	}
	for k, other := range room.peers {
		if k != pk && !other.closed.Load() {
			otherPeers = append(otherPeers, other)
		}
	}
	room.mu.Unlock()

	if prev != nil {
		s.cleanupRemovedPeer(prev, prevOwnedTracks, otherPeers)
	}

	// Notify other peers of participant join.
	roomID := room.id
	convID := room.conversationID
	uid := pk.UserID
	did := pk.DeviceID
	for _, other := range otherPeers {
		s.sendSignal(room.channelID, other.key.UserID, other.key.DeviceID, protocol.RtcSignalPayload{
			Kind:           protocol.RtcSignalKindSFUJoin,
			SessionRef:     other.getSessionRef(),
			RoomID:         &roomID,
			ConversationID: &convID,
			FromUserID:     &uid,
			FromDeviceID:   &did,
		})
	}

	// If tracks already exist in the room, attach them and offer to the joining peer.
	attached := false
	for _, tr := range existingTracks {
		if s.attachTrackToPeer(peer, tr) {
			attached = true
		}
	}
	if attached {
		s.renegotiatePeer(peer)
	}
	if ns := lookupNotesServiceForStore(s.store); ns != nil {
		ns.SyncPeerJoined(context.Background(), room.channelID, room.id, room.conversationID, pk.UserID)
	}
	return nil
}

func (s *Service) handleSFUOffer(room *roomState, pk peerKey, sessionRef, sdp string) error {
	room.mu.RLock()
	if room.closed {
		room.mu.RUnlock()
		return ErrRoomNotFound
	}
	peer := room.peers[pk]
	room.mu.RUnlock()
	if peer == nil || peer.closed.Load() {
		return newError(ErrConflict.HTTPStatus, ErrConflict.Code, "peer must sfu_join before sending offer", nil)
	}

	var answerSDP string
	var needRenegotiate bool
	var oldPCToClose *webrtc.PeerConnection

	peer.signalingMu.Lock()
	if peer.closed.Load() {
		peer.signalingMu.Unlock()
		return ErrRoomNotFound
	}
	if sessionRef != "" {
		peer.setSessionRef(sessionRef)
	}
	// Glare resolution when SFU is in SignalingStateHaveLocalOffer:
	// pion/webrtc/v4 does not support SDPTypeRollback on PeerConnection.
	// - If no initial negotiation has completed yet (CurrentRemoteDescription() == nil),
	//   SFU yields politely by replacing the un-negotiated PeerConnection cleanly,
	//   answering the peer's offer, and then immediately renegotiating existing room tracks.
	// - If an active session already exists (CurrentRemoteDescription() != nil),
	//   SFU preserves the active DTLS/ICE session, queues the incoming offer, and
	//   processes it immediately once handleSFUAnswer returns to SignalingStateStable.
	if peer.pc.SignalingState() == webrtc.SignalingStateHaveLocalOffer {
		if peer.pc.CurrentRemoteDescription() != nil {
			peer.pendingOfferSDP = sdp
			peer.pendingOfferRef = sessionRef
			peer.signalingMu.Unlock()
			return nil
		}
		newPC, err := s.newPeerConnectionForSession(room, peer, pk)
		if err != nil {
			peer.signalingMu.Unlock()
			return err
		}
		oldPCToClose = peer.pc
		peer.pc = newPC
		peer.currentPC.Store(newPC)
		peer.subscribedTracks = make(map[string]*webrtc.RTPSender)
		peer.renegotiatePending = false
		peer.makingOffer = false
		peer.pendingOfferSDP = ""
		peer.pendingOfferRef = ""
	}

	if err := peer.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  sdp,
	}); err != nil {
		peer.signalingMu.Unlock()
		if oldPCToClose != nil {
			_ = oldPCToClose.Close()
		}
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid SDP offer", err)
	}

	s.flushPendingCandidatesLocked(peer)

	answer, err := peer.pc.CreateAnswer(nil)
	if err != nil {
		peer.signalingMu.Unlock()
		if oldPCToClose != nil {
			_ = oldPCToClose.Close()
		}
		return fmt.Errorf("rtc: create answer: %w", err)
	}
	if err := peer.pc.SetLocalDescription(answer); err != nil {
		peer.signalingMu.Unlock()
		if oldPCToClose != nil {
			_ = oldPCToClose.Close()
		}
		return fmt.Errorf("rtc: set local answer: %w", err)
	}
	answerSDP = answer.SDP
	ref := peer.getSessionRef()
	needRenegotiate = peer.renegotiatePending
	peer.renegotiatePending = false
	peer.signalingMu.Unlock()

	if oldPCToClose != nil {
		_ = oldPCToClose.Close()
	}

	roomID := room.id
	convID := room.conversationID
	s.sendSignal(room.channelID, pk.UserID, pk.DeviceID, protocol.RtcSignalPayload{
		Kind:           protocol.RtcSignalKindAnswer,
		SessionRef:     ref,
		RoomID:         &roomID,
		ConversationID: &convID,
		SDP:            &answerSDP,
	})

	// Ensure peer is subscribed to all room tracks published before/during its join.
	attached := s.syncPeerSubscriptions(room, peer)
	if attached || needRenegotiate {
		s.renegotiatePeer(peer)
	}
	return nil
}

func (s *Service) handleSFUAnswer(room *roomState, pk peerKey, sdp string) error {
	room.mu.RLock()
	if room.closed {
		room.mu.RUnlock()
		return ErrRoomNotFound
	}
	peer := room.peers[pk]
	room.mu.RUnlock()
	if peer == nil || peer.closed.Load() {
		return newError(ErrConflict.HTTPStatus, ErrConflict.Code, "peer is not joined in room", nil)
	}

	var needRenegotiate bool
	var pendingOfferAnswerSDP string
	var pendingOfferAnswerRef string

	peer.signalingMu.Lock()
	if peer.closed.Load() {
		peer.signalingMu.Unlock()
		return nil
	}
	if err := peer.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  sdp,
	}); err != nil {
		peer.signalingMu.Unlock()
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid SDP answer", err)
	}
	s.flushPendingCandidatesLocked(peer)

	if peer.pendingOfferSDP != "" && peer.pc.SignalingState() == webrtc.SignalingStateStable {
		queuedSDP := peer.pendingOfferSDP
		queuedRef := peer.pendingOfferRef
		peer.pendingOfferSDP = ""
		peer.pendingOfferRef = ""
		if queuedRef != "" {
			peer.setSessionRef(queuedRef)
		}
		if err := peer.pc.SetRemoteDescription(webrtc.SessionDescription{
			Type: webrtc.SDPTypeOffer,
			SDP:  queuedSDP,
		}); err == nil {
			s.flushPendingCandidatesLocked(peer)
			if ans, err := peer.pc.CreateAnswer(nil); err == nil {
				if err := peer.pc.SetLocalDescription(ans); err == nil {
					pendingOfferAnswerSDP = ans.SDP
					pendingOfferAnswerRef = peer.getSessionRef()
				}
			}
		}
	}

	needRenegotiate = peer.renegotiatePending
	peer.renegotiatePending = false
	peer.signalingMu.Unlock()

	if pendingOfferAnswerSDP != "" {
		roomID := room.id
		convID := room.conversationID
		s.sendSignal(room.channelID, pk.UserID, pk.DeviceID, protocol.RtcSignalPayload{
			Kind:           protocol.RtcSignalKindAnswer,
			SessionRef:     pendingOfferAnswerRef,
			RoomID:         &roomID,
			ConversationID: &convID,
			SDP:            &pendingOfferAnswerSDP,
		})
	}

	if s.syncPeerSubscriptions(room, peer) || needRenegotiate {
		s.renegotiatePeer(peer)
	}
	return nil
}

func (s *Service) handleSFUICECandidate(room *roomState, pk peerKey, dto protocol.RtcIceCandidateDto) error {
	room.mu.RLock()
	if room.closed {
		room.mu.RUnlock()
		return ErrRoomNotFound
	}
	peer := room.peers[pk]
	room.mu.RUnlock()
	if peer == nil || peer.closed.Load() {
		return newError(ErrConflict.HTTPStatus, ErrConflict.Code, "peer is not joined in room", nil)
	}

	cand := webrtc.ICECandidateInit{
		Candidate: dto.Candidate,
		SDPMid:    dto.SDPMid,
	}
	if dto.SDPMlineIndex != nil {
		v := *dto.SDPMlineIndex
		if v < 0 || v > 65535 {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid sdp_mline_index", nil)
		}
		u := uint16(v)
		cand.SDPMLineIndex = &u
	}

	peer.signalingMu.Lock()
	defer peer.signalingMu.Unlock()
	if peer.closed.Load() {
		return nil
	}
	if peer.pc.RemoteDescription() == nil {
		peer.pendingCandidates = append(peer.pendingCandidates, cand)
		return nil
	}
	if err := peer.pc.AddICECandidate(cand); err != nil {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid ICE candidate", err)
	}
	return nil
}

func (s *Service) flushPendingCandidatesLocked(peer *peerSession) {
	if len(peer.pendingCandidates) == 0 || peer.pc.RemoteDescription() == nil {
		return
	}
	pending := peer.pendingCandidates
	peer.pendingCandidates = nil
	for _, c := range pending {
		_ = peer.pc.AddICECandidate(c)
	}
}

func (s *Service) syncPeerSubscriptions(room *roomState, peer *peerSession) bool {
	if peer.closed.Load() {
		return false
	}
	room.mu.RLock()
	tracks := make([]*publishedTrack, 0, len(room.tracks))
	for _, tr := range room.tracks {
		if tr.owner != peer.key {
			tracks = append(tracks, tr)
		}
	}
	room.mu.RUnlock()

	attachedAny := false
	for _, tr := range tracks {
		if s.attachTrackToPeer(peer, tr) {
			attachedAny = true
		}
	}
	return attachedAny
}

func (s *Service) attachTrackToPeer(peer *peerSession, pub *publishedTrack) bool {
	peer.signalingMu.Lock()
	if peer.closed.Load() {
		peer.signalingMu.Unlock()
		return false
	}
	if _, exists := peer.subscribedTracks[pub.key]; exists {
		peer.signalingMu.Unlock()
		return false
	}
	sender, err := peer.pc.AddTrack(pub.localTrack)
	if err != nil {
		peer.signalingMu.Unlock()
		return false
	}
	peer.subscribedTracks[pub.key] = sender
	peer.signalingMu.Unlock()

	// Drain subscriber RTCP and forward PLI/FIR upstream to the publisher.
	go func() {
		for {
			pkts, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			for _, pkt := range pkts {
				switch pkt.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					if pub.ownerPC != nil {
						_ = pub.ownerPC.WriteRTCP([]rtcp.Packet{
							&rtcp.PictureLossIndication{MediaSSRC: pub.remoteSSRC},
						})
					}
				}
			}
		}
	}()

	// Request an immediate keyframe for video/screen tracks when a subscriber attaches.
	if pub.kind == webrtc.RTPCodecTypeVideo && pub.ownerPC != nil {
		_ = pub.ownerPC.WriteRTCP([]rtcp.Packet{
			&rtcp.PictureLossIndication{MediaSSRC: pub.remoteSSRC},
		})
	}
	return true
}

func (s *Service) renegotiatePeer(peer *peerSession) {
	if peer.closed.Load() {
		return
	}

	var offerSDP string
	var ref string

	peer.signalingMu.Lock()
	if peer.closed.Load() {
		peer.signalingMu.Unlock()
		return
	}
	if peer.pc.SignalingState() != webrtc.SignalingStateStable || peer.makingOffer {
		peer.renegotiatePending = true
		peer.signalingMu.Unlock()
		return
	}
	peer.makingOffer = true
	offer, err := peer.pc.CreateOffer(nil)
	if err != nil {
		peer.makingOffer = false
		peer.signalingMu.Unlock()
		return
	}
	if err := peer.pc.SetLocalDescription(offer); err != nil {
		peer.makingOffer = false
		peer.signalingMu.Unlock()
		return
	}
	peer.makingOffer = false
	offerSDP = offer.SDP
	ref = peer.getSessionRef()
	peer.signalingMu.Unlock()

	if peer.closed.Load() {
		return
	}

	roomID := peer.room.id
	convID := peer.room.conversationID
	s.sendSignal(peer.room.channelID, peer.key.UserID, peer.key.DeviceID, protocol.RtcSignalPayload{
		Kind:           protocol.RtcSignalKindOffer,
		SessionRef:     ref,
		RoomID:         &roomID,
		ConversationID: &convID,
		SDP:            &offerSDP,
	})
}

func (s *Service) forwardTrackRTP(room *roomState, pub *publishedTrack, remote *webrtc.TrackRemote) {
	defer func() {
		s.cleanupPublishedTrack(room, pub)
	}()

	if pub.kind == webrtc.RTPCodecTypeVideo && pub.ownerPC != nil {
		_ = pub.ownerPC.WriteRTCP([]rtcp.Packet{
			&rtcp.PictureLossIndication{MediaSSRC: pub.remoteSSRC},
		})
	}

	for {
		pkt, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		if err := pub.localTrack.WriteRTP(pkt); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			return
		}
	}
}

func (s *Service) cleanupPublishedTrack(room *roomState, pub *publishedTrack) {
	pub.stopOnce.Do(func() {
		room.mu.Lock()
		if cur, ok := room.tracks[pub.key]; ok && cur == pub {
			delete(room.tracks, pub.key)
		}
		peers := make([]*peerSession, 0, len(room.peers))
		for _, p := range room.peers {
			if !p.closed.Load() {
				peers = append(peers, p)
			}
		}
		room.mu.Unlock()

		for _, p := range peers {
			p.signalingMu.Lock()
			sender, ok := p.subscribedTracks[pub.key]
			if ok {
				delete(p.subscribedTracks, pub.key)
				if !p.closed.Load() {
					_ = p.pc.RemoveTrack(sender)
				}
			}
			p.signalingMu.Unlock()
			if ok && !p.closed.Load() {
				s.renegotiatePeer(p)
			}
		}
	})
}

func (s *Service) cleanupRemovedPeer(peer *peerSession, ownedTracks []*publishedTrack, remainingPeers []*peerSession) {
	peer.closed.Store(true)
	peer.signalingMu.Lock()
	pc := peer.pc
	peer.subscribedTracks = nil
	peer.pendingCandidates = nil
	peer.pendingOfferSDP = ""
	peer.pendingOfferRef = ""
	peer.signalingMu.Unlock()

	if pc != nil {
		_ = pc.Close()
	}

	for _, tr := range ownedTracks {
		for _, other := range remainingPeers {
			other.signalingMu.Lock()
			sender, ok := other.subscribedTracks[tr.key]
			if ok {
				delete(other.subscribedTracks, tr.key)
				if !other.closed.Load() {
					_ = other.pc.RemoveTrack(sender)
				}
			}
			other.signalingMu.Unlock()
			if ok && !other.closed.Load() {
				s.renegotiatePeer(other)
			}
		}
	}
}

func (s *Service) removePeer(roomID string, pk peerKey, expected *peerSession, pc *webrtc.PeerConnection, sessionRef string, notifyPeers bool) {
	s.removePeerWithSync(roomID, pk, expected, pc, sessionRef, notifyPeers, true)
}

func (s *Service) removePeerWithSync(roomID string, pk peerKey, expected *peerSession, pc *webrtc.PeerConnection, sessionRef string, notifyPeers bool, syncNotes bool) {
	s.roomsMu.RLock()
	room := s.rooms[roomID]
	s.roomsMu.RUnlock()
	if room == nil {
		return
	}

	var peer *peerSession
	var ownedTracks []*publishedTrack
	var remainingPeers []*peerSession
	var roomEmpty bool
	var userStillInRoom bool

	room.mu.Lock()
	peer = room.peers[pk]
	if peer == nil || (expected != nil && (peer != expected || !peer.isCurrentPC(pc))) || (sessionRef != "" && sessionRef != peer.getSessionRef()) {
		room.mu.Unlock()
		return
	}
	delete(room.peers, pk)
	for k, tr := range room.tracks {
		if tr.owner == pk {
			ownedTracks = append(ownedTracks, tr)
			delete(room.tracks, k)
		}
	}
	for _, p := range room.peers {
		if !p.closed.Load() {
			remainingPeers = append(remainingPeers, p)
			if p.key.UserID == pk.UserID {
				userStillInRoom = true
			}
		}
	}
	roomEmpty = len(room.peers) == 0
	room.mu.Unlock()

	s.cleanupRemovedPeer(peer, ownedTracks, remainingPeers)

	if notifyPeers && len(remainingPeers) > 0 {
		uid := pk.UserID
		did := pk.DeviceID
		cid := room.conversationID
		rid := room.id
		for _, other := range remainingPeers {
			s.sendSignal(room.channelID, other.key.UserID, other.key.DeviceID, protocol.RtcSignalPayload{
				Kind:           protocol.RtcSignalKindSFULeave,
				SessionRef:     other.getSessionRef(),
				RoomID:         &rid,
				ConversationID: &cid,
				FromUserID:     &uid,
				FromDeviceID:   &did,
			})
		}
	}

	if roomEmpty {
		s.roomsMu.Lock()
		if cur, ok := s.rooms[room.id]; ok && cur == room {
			room.mu.Lock()
			stillEmpty := len(room.peers) == 0 && !room.closed
			if stillEmpty {
				room.closed = true
				delete(s.rooms, room.id)
				ck := convKey{ChannelID: room.channelID, ConversationID: room.conversationID}
				if mapped, exists := s.convRooms[ck]; exists && mapped == room.id {
					delete(s.convRooms, ck)
				}
			}
			room.mu.Unlock()
		}
		s.roomsMu.Unlock()
	}

	if syncNotes && !userStillInRoom {
		if ns := lookupNotesServiceForStore(s.store); ns != nil {
			ns.SyncPeerLeft(context.Background(), room.channelID, room.id, pk.UserID)
		}
	}
}

func (s *Service) sendSignal(channelID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) {
	s.senderMu.RLock()
	sender := s.sender
	s.senderMu.RUnlock()
	if sender == nil {
		return
	}
	_ = sender.SendRtcSignal(channelID, targetUserID, targetDeviceID, payload)
}

func toWebRTCICEServers(in []protocol.IceServerDto) []webrtc.ICEServer {
	if len(in) == 0 {
		return nil
	}
	out := make([]webrtc.ICEServer, 0, len(in))
	for _, srv := range in {
		if len(srv.Urls) == 0 {
			continue
		}
		item := webrtc.ICEServer{
			URLs: append([]string(nil), srv.Urls...),
		}
		if srv.Username != nil {
			item.Username = *srv.Username
		}
		if srv.Credential != nil {
			item.Credential = *srv.Credential
		}
		out = append(out, item)
	}
	return out
}
