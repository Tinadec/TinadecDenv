package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	defaultTypingTTLMs int32 = 5000
	maxTypingTTLMs     int32 = 30000
)

type typingKey struct {
	ChannelID      string
	ConversationID string
	UserID         string
}

type presenceKey struct {
	ChannelID   string
	SubjectKind protocol.PresenceSubjectKind
	SubjectID   string
}

type signalBroker struct {
	mu       sync.RWMutex
	typing   map[typingKey]int64
	presence map[presenceKey]protocol.SignalPresencePayload
}

func newSignalBroker() *signalBroker {
	return &signalBroker{
		typing:   make(map[typingKey]int64),
		presence: make(map[presenceKey]protocol.SignalPresencePayload),
	}
}

func (b *signalBroker) activeTypingCount(channelID, convID string, nowMs int64) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	count := 0
	for k, exp := range b.typing {
		if exp <= nowMs {
			delete(b.typing, k)
			continue
		}
		if k.ChannelID == channelID && k.ConversationID == convID {
			count++
		}
	}
	return count
}

func (b *signalBroker) setTyping(channelID, convID, userID string, isTyping bool, expiresAt int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := typingKey{ChannelID: channelID, ConversationID: convID, UserID: userID}
	if !isTyping {
		delete(b.typing, k)
		return
	}
	b.typing[k] = expiresAt
}

func (b *signalBroker) clearUser(channelID, userID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.typing {
		if k.ChannelID == channelID && k.UserID == userID {
			delete(b.typing, k)
		}
	}
	delete(b.presence, presenceKey{
		ChannelID:   channelID,
		SubjectKind: protocol.PresenceSubjectKindUser,
		SubjectID:   userID,
	})
}

func (b *signalBroker) setPresence(channelID string, p protocol.SignalPresencePayload) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.presence[presenceKey{
		ChannelID:   channelID,
		SubjectKind: p.SubjectKind,
		SubjectID:   p.SubjectID,
	}] = p
}

func (h *Hub) handleSignalTyping(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	var req protocol.SignalTypingPayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "invalid signal.typing payload", err))
		}
		return
	}
	if strings.TrimSpace(req.ConversationID) == "" {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "conversation_id is required", nil))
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
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "invalid scope", nil))
		}
		return
	}

	var recipients []*connState
	if scope == protocol.WireMessageScopeDM {
		ok, err := h.cfg.Store.IsDmMember(ctx, req.ConversationID, userID)
		if err != nil || !ok {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
		dmConv, err := h.cfg.Store.GetDmConversation(ctx, req.ConversationID)
		if err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrNotFound)
			}
			return
		}
		memberSet := make(map[string]struct{}, len(dmConv.Members))
		for _, m := range dmConv.Members {
			memberSet[m.UserID] = struct{}{}
		}
		for _, peer := range h.snapshotChannelConns("") {
			if peer == c {
				continue
			}
			_, _, pid, _, _, _ := peer.snapshotAuth()
			if _, ok := memberSet[pid]; ok {
				recipients = append(recipients, peer)
			}
		}
	} else {
		conv, err := h.cfg.Store.GetConversation(ctx, channelID, req.ConversationID, userID)
		if err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrNotFound)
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

	ttlMs := defaultTypingTTLMs
	if req.TTLMs != nil && *req.TTLMs > 0 {
		ttlMs = *req.TTLMs
		if ttlMs > maxTypingTTLMs {
			ttlMs = maxTypingTTLMs
		}
	}
	nowMs := h.cfg.Clock()
	h.signals.setTyping(channelID, req.ConversationID, userID, req.IsTyping, nowMs+int64(ttlMs))

	// Server stamps authenticated user_id (anti-spoofing)
	uidCopy := userID
	out := protocol.SignalTypingPayload{
		ConversationID: req.ConversationID,
		Scope:          &scope,
		UserID:         &uidCopy,
		IsTyping:       req.IsTyping,
		TTLMs:          &ttlMs,
	}
	if raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpSignalTyping, out, true); err == nil {
		for _, peer := range recipients {
			peer.enqueue(raw)
		}
	}
	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(protocol.WireChannelSignal, frame.ReqID, protocol.WireOpSignalTyping, out)
	}
}

func (h *Hub) handleSignalPresence(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	var req protocol.SignalPresencePayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "invalid signal.presence payload", err))
		}
		return
	}
	if !req.SubjectKind.Valid() || !req.Status.Valid() || strings.TrimSpace(req.SubjectID) == "" {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "valid subject_kind, subject_id, and status are required", nil))
		}
		return
	}

	_, channelID, userID, deviceID, _, _ := c.snapshotAuth()
	switch req.SubjectKind {
	case protocol.PresenceSubjectKindUser:
		if req.SubjectID != userID {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
		c.setPresence(req.Status, req.StatusText)
	case protocol.PresenceSubjectKindDevice:
		if req.SubjectID != deviceID {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
	case protocol.PresenceSubjectKindAgent:
		ag, err := h.cfg.Store.GetAgentProfile(ctx, channelID, req.SubjectID)
		if err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
		if ag.OwnerUserID != userID && ag.WorkerDeviceID != deviceID {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
			}
			return
		}
	}

	nowMs := h.cfg.Clock()
	out := protocol.SignalPresencePayload{
		SubjectKind: req.SubjectKind,
		SubjectID:   req.SubjectID,
		Status:      req.Status,
		StatusText:  req.StatusText,
		UpdatedAt:   &nowMs,
	}
	h.broadcastPresence(channelID, out)

	if ph := h.getPresenceHook(); req.SubjectKind == protocol.PresenceSubjectKindUser && ph != nil {
		ph.OnPresenceChanged(ctx, channelID, userID, req.Status != protocol.PresenceStatusOffline, c.getFocusedConvID())
	}
	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(protocol.WireChannelSignal, frame.ReqID, protocol.WireOpSignalPresence, out)
	}
}

func (h *Hub) broadcastPresence(channelID string, payload protocol.SignalPresencePayload) {
	h.signals.setPresence(channelID, payload)
	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpSignalPresence, payload, true)
	if err != nil {
		return
	}
	for _, peer := range h.snapshotChannelConns(channelID) {
		_, _, _, _, _, baseRole := peer.snapshotAuth()
		if baseRole == protocol.BaseRoleGuest {
			continue
		}
		peer.enqueue(raw)
	}
}

func (h *Hub) handleRtcSignal(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	var req protocol.RtcSignalPayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "invalid rtc.signal payload", err))
		}
		return
	}
	if !req.Kind.Valid() || strings.TrimSpace(req.SessionRef) == "" {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "valid kind and session_ref are required", nil))
		}
		return
	}

	_, channelID, userID, deviceID, _, baseRole := c.snapshotAuth()
	fromUID := userID
	fromDID := deviceID
	req.FromUserID = &fromUID
	req.FromDeviceID = &fromDID

	// SFU / Room signaling delegation to M3 RtcSignalHandler
	if req.Kind == protocol.RtcSignalKindSFUJoin || req.Kind == protocol.RtcSignalKindSFULeave || (req.RoomID != nil && strings.TrimSpace(*req.RoomID) != "") {
		rtcHandler := h.getRtcHandler()
		if rtcHandler == nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrNotImplemented)
			}
			return
		}
		if err := rtcHandler.HandleRtcSignal(ctx, channelID, userID, deviceID, req); err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, err)
			}
			return
		}
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendAck(protocol.WireChannelSignal, frame.ReqID, protocol.WireOpRTCSignal, map[string]any{"forwarded": true})
		}
		return
	}

	// 1v1 P2P RTC signaling: enforce guest isolation and target visibility (f08-T2-004 NEW-A5).
	var scopedConv *protocol.ConversationDto
	convID := ""
	if req.ConversationID != nil {
		convID = strings.TrimSpace(*req.ConversationID)
	}
	if convID != "" {
		if channelID != "" {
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
		} else {
			isMember, err := h.cfg.Store.IsDmMember(ctx, convID, userID)
			if err != nil || !isMember {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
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
	if channelID != "" {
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
			if errors.Is(err, store.ErrNotFound) {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, err)
			}
			return
		}
		if targetMember.BaseRole == protocol.BaseRoleGuest {
			if scopedConv == nil {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
			canTargetRead, err := h.eval.CanReadConversation(ctx, channelID, resolvedTargetUser, *scopedConv)
			if err != nil || !canTargetRead {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
		} else if scopedConv != nil {
			canTargetRead, err := h.eval.CanReadConversation(ctx, channelID, resolvedTargetUser, *scopedConv)
			if err != nil || !canTargetRead {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
		}
	} else {
		// Official Hub (channelID == ""): enforce DM membership, block list, and friend/DM relationship.
		if resolvedTargetUser == "" && targetDeviceID != "" {
			for _, peer := range h.snapshotChannelConns("") {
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
		if convID != "" {
			isTargetMember, err := h.cfg.Store.IsDmMember(ctx, convID, resolvedTargetUser)
			if err != nil || !isTargetMember {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
				}
				return
			}
		}
		if h.cfg.Store.Mode() == protocol.HostModeOfficialCloud && resolvedTargetUser != userID {
			myFriends, err := h.cfg.Store.ListFriends(ctx, userID)
			if err != nil {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, err)
				}
				return
			}
			for _, b := range myFriends.Blocked {
				if b.ID == resolvedTargetUser {
					if frame.HasFlag(protocol.WireFlagExpectACK) {
						c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
					}
					return
				}
			}
			targetFriends, err := h.cfg.Store.ListFriends(ctx, resolvedTargetUser)
			if err != nil {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, err)
				}
				return
			}
			for _, b := range targetFriends.Blocked {
				if b.ID == userID {
					if frame.HasFlag(protocol.WireFlagExpectACK) {
						c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
					}
					return
				}
			}
			if convID == "" {
				allowed := false
				for _, f := range myFriends.Friends {
					if f.User.ID == resolvedTargetUser {
						allowed = true
						break
					}
				}
				if !allowed {
					dms, err := h.cfg.Store.ListDmConversations(ctx, userID)
					if err != nil {
						if frame.HasFlag(protocol.WireFlagExpectACK) {
							c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, err)
						}
						return
					}
					for _, dm := range dms {
						for _, m := range dm.Members {
							if m.UserID == resolvedTargetUser {
								allowed = true
								break
							}
						}
						if allowed {
							break
						}
					}
				}
				if !allowed {
					if frame.HasFlag(protocol.WireFlagExpectACK) {
						c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, ErrForbidden)
					}
					return
				}
			}
		}
	}

	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpRTCSignal, req, true)
	if err != nil {
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, err)
		}
		return
	}

	delivered := 0
	for _, peer := range h.snapshotChannelConns(channelID) {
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
		if channelID == "" && resolvedTargetUser != "" && pid != resolvedTargetUser {
			continue
		}
		if peer.enqueue(raw) {
			delivered++
		}
	}

	if frame.HasFlag(protocol.WireFlagExpectACK) {
		c.sendAck(protocol.WireChannelSignal, frame.ReqID, protocol.WireOpRTCSignal, map[string]any{"delivered": delivered})
	}
}

func (h *Hub) resolveDeviceOwnerUserID(ctx context.Context, channelID, deviceID string) string {
	for _, peer := range h.snapshotChannelConns(channelID) {
		_, _, pid, pdid, _, _ := peer.snapshotAuth()
		if pdid == deviceID {
			return pid
		}
	}
	devs, err := h.cfg.Store.ListWorkerDevices(ctx, channelID)
	if err == nil {
		for _, d := range devs {
			if d.ID == deviceID {
				return d.OwnerUserID
			}
		}
	}
	return ""
}

// SendRtcSignal pushes an outbound rtc.signal JSON event frame to matching connected peers
// in channelID (or Official Hub connections when channelID == "") without modifying FromUserID/FromDeviceID.
func (h *Hub) SendRtcSignal(channelID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) error {
	targetUserID = strings.TrimSpace(targetUserID)
	targetDeviceID = strings.TrimSpace(targetDeviceID)
	if targetUserID == "" && targetDeviceID == "" {
		return newGatewayError(http.StatusBadRequest, "validation_error", "to_user_id or to_device_id is required", nil)
	}

	raw, err := protocol.EncodeJSONFrame(protocol.WireChannelSignal, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagNone, protocol.WireOpRTCSignal, payload, true)
	if err != nil {
		return err
	}

	delivered := 0
	for _, peer := range h.snapshotChannelConns(channelID) {
		_, _, pid, pdid, _, _ := peer.snapshotAuth()
		if targetUserID != "" && pid != targetUserID {
			continue
		}
		if targetDeviceID != "" && pdid != targetDeviceID {
			continue
		}
		if peer.enqueue(raw) {
			delivered++
		}
	}
	if delivered == 0 {
		return ErrNotFound
	}
	return nil
}
