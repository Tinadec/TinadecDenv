package gateway

import (
	"context"
	"errors"
	"slices"
	"strings"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func (h *Hub) handleCtrlHello(
	ctx context.Context,
	c *connState,
	frame protocol.Frame,
	env protocol.WireEnvelope,
	requestedChannelID string,
) {
	if c.isAuthenticated() {
		c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, newGatewayError(409, "conflict", "ctrl.hello already completed", nil))
		return
	}

	var req protocol.CtrlHelloPayload
	if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
		c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, newGatewayError(400, "validation_error", "invalid ctrl.hello payload", err))
		c.closeWithStatus(CloseCodeBadFrame, "invalid ctrl.hello")
		return
	}
	if normKind, ok := protocol.NormalizeClientKind(req.ClientKind); ok {
		req.ClientKind = normKind
	}
	if strings.TrimSpace(req.Token) == "" || strings.TrimSpace(req.DeviceID) == "" ||
		!req.ClientKind.Valid() || !req.DeviceRole.Valid() {
		c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, newGatewayError(400, "validation_error", "token, device_id, client_kind, and device_role are required", nil))
		c.closeWithStatus(CloseCodeUnauthorized, "invalid hello parameters")
		return
	}
	for _, sub := range req.Subscriptions {
		if sub.AfterSeq < 0 {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, newGatewayError(400, "validation_error", "after_seq must be >= 0", nil))
			c.closeWithStatus(CloseCodeBadFrame, "invalid after_seq")
			return
		}
	}

	channelID := strings.TrimSpace(requestedChannelID)
	if h.cfg.Store != nil && h.cfg.Store.Mode() != protocol.HostModeSelfhost {
		switch strings.ToLower(channelID) {
		case "official_home", "home", "chn_default":
			channelID = ""
		}
	}
	if h.cfg.LicenseGate != nil {
		bound := h.cfg.LicenseGate.BoundChannelID(ctx)
		if channelID != "" && bound != "" && channelID != bound {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrUnauthorized)
			c.closeWithStatus(CloseCodeUnauthorized, "channel mismatch")
			return
		}
		if channelID == "" {
			channelID = bound
		}
	}

	if h.cfg.AuthProvider == nil {
		c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, newGatewayError(500, "internal_error", "auth provider not configured", nil))
		c.closeWithStatus(CloseCodeUnauthorized, "auth unavailable")
		return
	}

	var principal auth.Principal
	var authErr error
	if channelID != "" {
		principal, authErr = h.cfg.AuthProvider.AuthenticateChannelTicket(ctx, req.Token, channelID)
		if authErr != nil {
			// AuthenticateAccessToken enforces LocalAuthGate for local password sessions (fam_)
			// while allowing federated Tinadec Official / OIDC SSO sessions (fam_sso_).
			if p, err := h.cfg.AuthProvider.AuthenticateAccessToken(ctx, req.Token); err == nil {
				// On Official Cloud, a valid Official Hub session token can connect to any Official
				// Cloud channel the user belongs to (membership is strictly enforced below by
				// GetChannelMember). On Self-Host, enforce strict channel scoping.
				isOfficialCloud := h.cfg.Store != nil && h.cfg.Store.Mode() == protocol.HostModeOfficialCloud
				if isOfficialCloud || p.ChannelID == "" || p.ChannelID == channelID {
					principal = p
					authErr = nil
				}
			}
		}
	} else {
		if h.cfg.Store.Mode() == protocol.HostModeSelfhost {
			authErr = ErrUnauthorized
		} else {
			principal, authErr = h.cfg.AuthProvider.AuthenticateAccessToken(ctx, req.Token)
		}
	}
	if authErr != nil {
		c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrUnauthorized)
		c.closeWithStatus(CloseCodeUnauthorized, "unauthorized")
		return
	}
	isOfficialCloud := h.cfg.Store != nil && h.cfg.Store.Mode() == protocol.HostModeOfficialCloud
	if !isOfficialCloud && channelID != "" && principal.ChannelID != "" && principal.ChannelID != channelID {
		c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrUnauthorized)
		c.closeWithStatus(CloseCodeUnauthorized, "channel mismatch")
		return
	}
	ticketInfo := c.getTicketInfo()
	if ticketInfo != nil {
		if ticketInfo.UserID != "" && principal.UserID != ticketInfo.UserID {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrUnauthorized)
			c.closeWithStatus(CloseCodeUnauthorized, "ticket user mismatch")
			return
		}
		if ticketInfo.SessionID != "" && principal.SessionID != "" && principal.SessionID != ticketInfo.SessionID {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrUnauthorized)
			c.closeWithStatus(CloseCodeUnauthorized, "ticket session mismatch")
			return
		}
	}
	resolvedSessionID := principal.SessionID
	resolvedSessionVersion := principal.SessionVersion
	if resolvedSessionID == "" && ticketInfo != nil {
		resolvedSessionID = ticketInfo.SessionID
		if resolvedSessionVersion <= 0 {
			resolvedSessionVersion = ticketInfo.SessionVersion
		}
	}
	if resolvedSessionID != "" {
		if err := h.validateLiveSession(ctx, resolvedSessionID, resolvedSessionVersion); err != nil {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrUnauthorized)
			c.closeWithStatus(CloseCodeUnauthorized, "session revoked")
			return
		}
	}

	nowMs := h.cfg.Clock()
	effectiveRole := protocol.BaseRoleMember
	effectiveDeviceRole := req.DeviceRole
	var downgradeReason *string
	var policy protocol.EffectivePolicy
	userSummary := protocol.UserSummaryDto{
		ID:          principal.UserID,
		Handle:      principal.Handle,
		DisplayName: principal.DisplayName,
		AvatarURL:   principal.AvatarURL,
	}

	if channelID != "" {
		member, err := h.cfg.Store.GetChannelMember(ctx, channelID, principal.UserID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrForbidden)
				c.closeWithStatus(CloseCodeUnauthorized, "not a channel member")
				return
			}
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, err)
			c.closeWithStatus(CloseCodeUnauthorized, "membership check failed")
			return
		}
		effectiveRole = member.BaseRole
		if member.Handle != "" {
			userSummary.Handle = member.Handle
		}
		if member.DisplayName != "" {
			userSummary.DisplayName = member.DisplayName
		}
		if member.AvatarURL != "" {
			userSummary.AvatarURL = member.AvatarURL
		}

		policy = h.resolveChannelPolicy(ctx, channelID)

		devs, err := h.cfg.Store.ListWorkerDevices(ctx, channelID)
		if err != nil {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, err)
			c.closeWithStatus(CloseCodeUnauthorized, "device lookup failed")
			return
		}
		var matchedDev *protocol.WorkerDeviceDto
		for i := range devs {
			if devs[i].ID == req.DeviceID {
				matchedDev = &devs[i]
				break
			}
		}
		// Prevent cross-user registered device_id impersonation regardless of requested role.
		if matchedDev != nil && matchedDev.OwnerUserID != member.UserID {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrForbidden)
			c.closeWithStatus(CloseCodeUnauthorized, "device belongs to another user")
			return
		}

		if req.DeviceRole == protocol.DeviceRoleWorker {
			if member.BaseRole == protocol.BaseRoleGuest {
				c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrForbidden)
				c.closeWithStatus(CloseCodeUnauthorized, "guests cannot register as workers")
				return
			}
			if matchedDev != nil {
				effectiveDeviceRole = protocol.DeviceRoleWorker
				_ = h.cfg.Store.UpdateWorkerDevicePresence(ctx, channelID, req.DeviceID, true, nowMs)
			} else {
				maxWorkers := policy.MaxWorkerDevices
				if maxWorkers > 0 && int32(len(devs)) >= maxWorkers {
					effectiveDeviceRole = protocol.DeviceRoleViewer
					reason := "worker_quota_exceeded"
					downgradeReason = &reason
				}
			}
		}
	} else {
		policy = protocol.EffectivePolicy{
			State:            protocol.LicenseStateActive,
			Source:           protocol.LicenseSourceFreeDefault,
			PlanTier:         protocol.PlanTierFree,
			MaxMembers:       license.DefaultFreeMaxMembers,
			MaxWorkerDevices: license.DefaultFreeMaxWorkerDevices,
		}
		if u, err := h.cfg.Store.GetUserByID(ctx, principal.UserID); err == nil {
			userSummary = u.ToSummary()
		}
	}

	if userSummary.DisplayName == "" {
		userSummary.DisplayName = userSummary.Handle
	}
	if userSummary.DisplayName == "" {
		userSummary.DisplayName = principal.UserID
	}
	if userSummary.Handle == "" {
		userSummary.Handle = principal.UserID
	}

	tokenDeviceID := principal.DeviceID
	if tokenDeviceID == "" && ticketInfo != nil {
		tokenDeviceID = ticketInfo.DeviceID
	}
	boundDeviceID := strings.TrimSpace(req.DeviceID)
	if boundDeviceID == "" {
		boundDeviceID = tokenDeviceID
	}

	c.mu.Lock()
	if c.closing.Load() || ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	c.authenticated = true
	c.userID, c.userSummary, c.channelID, c.deviceID = principal.UserID, userSummary, channelID, boundDeviceID
	c.tokenDeviceID, c.sessionID, c.sessionVersion = tokenDeviceID, resolvedSessionID, resolvedSessionVersion
	c.effectiveDeviceRole, c.baseRole, c.presenceStatus = effectiveDeviceRole, effectiveRole, protocol.PresenceStatusOnline
	c.mu.Unlock()
	c.replayMu.Lock()
	c.priming = true
	c.replayMu.Unlock()
	h.registerAuthenticatedConn(c)
	// Return authorized subscription gaps; clients fetch bounded pages after hello_ok.
	gaps := make([]protocol.ConversationGapDto, 0, len(req.Subscriptions))
	if channelID != "" {
		for _, sub := range req.Subscriptions {
			conv, err := h.cfg.Store.GetConversation(ctx, channelID, sub.ConversationID, principal.UserID)
			canRead := false
			if err == nil {
				canRead, _ = h.eval.CanReadConversation(ctx, channelID, principal.UserID, conv)
			}
			if !canRead {
				gaps = append(gaps, protocol.ConversationGapDto{
					ConversationID: sub.ConversationID,
					ServerLastSeq:  0,
					HasGap:         false,
				})
				continue
			}

			hasGap := conv.LastSeq > sub.AfterSeq
			gaps = append(gaps, protocol.ConversationGapDto{
				ConversationID: conv.ID,
				ServerLastSeq:  conv.LastSeq,
				HasGap:         hasGap,
			})
			// The client fetches this range after receiving hello_ok. Buffering all
			// missed frames here would make authentication memory/time proportional
			// to the entire offline history.
		}
	}

	// Collect pending exec replay (hybrid in-memory execOutbox + durable DB worker outbox)
	execReplayFrames := h.collectExecReplay(
		ctx,
		channelID,
		principal.UserID,
		req.DeviceID,
		effectiveRole,
		effectiveDeviceRole,
		req.ExecCursor,
	)

	var chPtr *string
	if channelID != "" {
		chPtr = &channelID
	}
	helloOk := protocol.CtrlHelloOkPayload{
		User:                userSummary,
		ChannelID:           chPtr,
		EffectiveRole:       effectiveRole,
		EffectiveDeviceRole: effectiveDeviceRole,
		DowngradeReason:     downgradeReason,
		QuotaState:          policy,
		ServerTime:          nowMs,
		Gaps:                gaps,
		PendingExecEvents:   int32(len(execReplayFrames)),
	}
	ack, err := protocol.EncodeJSONFrame(protocol.WireChannelCtrl, protocol.WireFrameKindACK, frame.ReqID, protocol.WireFlagNone, protocol.WireOpCtrlHelloOk, helloOk, true)
	if err != nil || !c.enqueueReplay(ack) {
		return
	}
	for _, raw := range execReplayFrames {
		if !c.enqueueReplay(raw) {
			return
		}
	}
	c.replayMu.Lock()
	for _, raw := range c.liveDuringReplay {
		if !c.enqueueReplay(raw) {
			break
		}
	}
	c.priming, c.liveDuringReplay = false, nil
	c.replayMu.Unlock()

	if channelID != "" {
		h.broadcastPresence(channelID, protocol.SignalPresencePayload{
			SubjectKind: protocol.PresenceSubjectKindUser,
			SubjectID:   principal.UserID,
			Status:      protocol.PresenceStatusOnline,
			UpdatedAt:   &nowMs,
		})
		if ph := h.getPresenceHook(); ph != nil {
			ph.OnPresenceChanged(ctx, channelID, principal.UserID, true, "")
		}
	}
}

func (h *Hub) resolveChannelPolicy(ctx context.Context, channelID string) protocol.EffectivePolicy {
	if h.cfg.LicenseGate != nil {
		if pol, err := h.cfg.LicenseGate.EffectivePolicy(ctx); err == nil {
			return pol
		}
	}
	curMembers, _ := h.cfg.Store.CountChannelMembers(ctx, channelID)
	curWorkers, _ := h.cfg.Store.CountWorkerDevices(ctx, channelID)
	if h.cfg.Store.Mode() == protocol.HostModeOfficialCloud {
		if reg, err := h.cfg.Store.GetRegisteredChannel(ctx, channelID); err == nil {
			return protocol.EffectivePolicy{
				ChannelID:        channelID,
				State:            protocol.LicenseStateActive,
				Source:           protocol.LicenseSourceOfficialQuotaToken,
				PlanTier:         reg.PlanTier,
				SingletonLock:    false,
				MaxMembers:       reg.MaxMembers,
				MaxWorkerDevices: reg.MaxWorkerDevices,
				CurrentMembers:   curMembers,
				CurrentWorkers:   curWorkers,
				RelayEnabled:     reg.RelayEnabled,
				AllowLocalAuth:   reg.AllowLocalAuth,
				ExpiresAt:        reg.LicenseExpiresAt,
			}
		}
	}
	return protocol.EffectivePolicy{
		ChannelID:        channelID,
		State:            protocol.LicenseStateActive,
		Source:           protocol.LicenseSourceFreeDefault,
		PlanTier:         protocol.PlanTierFree,
		SingletonLock:    h.cfg.Store.Mode() == protocol.HostModeSelfhost,
		MaxMembers:       license.DefaultFreeMaxMembers,
		MaxWorkerDevices: license.DefaultFreeMaxWorkerDevices,
		CurrentMembers:   curMembers,
		CurrentWorkers:   curWorkers,
	}
}

func (h *Hub) collectExecReplay(
	ctx context.Context,
	channelID, userID, deviceID string,
	baseRole protocol.BaseRole,
	devRole protocol.DeviceRole,
	execCursor int64,
) (frames [][]byte) {
	if channelID == "" {
		return nil
	}

	h.outboxMu.RLock()
	entries := append([]execOutboxEntry(nil), h.execOutbox[channelID]...)
	h.outboxMu.RUnlock()

	for _, entry := range entries {
		if entry.seq <= execCursor {
			continue
		}
		if !h.shouldDeliverOutboxEntry(ctx, channelID, userID, deviceID, baseRole, devRole, entry) {
			continue
		}
		frames = append(frames, entry.raw)
	}

	if execDisp := h.getExec(); devRole == protocol.DeviceRoleWorker && execDisp != nil {
		assigns, decisions, err := execDisp.PendingWorkerOutbox(ctx, channelID, deviceID)
		if err == nil {
			for _, a := range assigns {
				if raw, eErr := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagExpectACK, protocol.WireOpExecTaskAssign, a, true); eErr == nil {
					frames = append(frames, raw)
				}
			}
			for _, d := range decisions {
				if raw, eErr := protocol.EncodeJSONFrame(protocol.WireChannelExec, protocol.WireFrameKindJSONEvent, 0, protocol.WireFlagExpectACK, protocol.WireOpExecApprovalDecided, d, true); eErr == nil {
					frames = append(frames, raw)
				}
			}
		}
	}

	return frames
}

func (h *Hub) shouldDeliverOutboxEntry(
	ctx context.Context,
	channelID, userID, deviceID string,
	baseRole protocol.BaseRole,
	devRole protocol.DeviceRole,
	entry execOutboxEntry,
) bool {
	if entry.targetWorkerDeviceID != "" {
		return devRole == protocol.DeviceRoleWorker &&
			baseRole != protocol.BaseRoleGuest &&
			entry.targetWorkerDeviceID == deviceID &&
			(entry.targetOwnerUserID == "" || entry.targetOwnerUserID == userID)
	}
	if len(entry.targetApproverUserIDs) > 0 {
		return slices.Contains(entry.targetApproverUserIDs, userID)
	}
	if baseRole == protocol.BaseRoleGuest {
		if entry.workItemID != "" {
			ok, _ := h.eval.CanReadWorkItem(ctx, channelID, userID, entry.workItemID)
			return ok
		}
		if entry.milestoneID != "" {
			ok, _ := h.eval.CanReadMilestone(ctx, channelID, userID, entry.milestoneID)
			return ok
		}
		if entry.conversationID != "" {
			if conv, err := h.cfg.Store.GetConversation(ctx, channelID, entry.conversationID, userID); err == nil {
				ok, _ := h.eval.CanReadConversation(ctx, channelID, userID, conv)
				return ok
			}
		}
		return false
	}
	return true
}
