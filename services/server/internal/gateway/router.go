package gateway

import (
	"context"
	"strings"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
)

type ctrlFocusPayload struct {
	ConversationID string `json:"conversation_id"`
	Focused        bool   `json:"focused"`
}

func (h *Hub) routeFrame(ctx context.Context, c *connState, frame protocol.Frame, requestedChannelID string) {
	// PING / PONG heartbeat on CTRL (preserved exact ReqID & raw Payload)
	if frame.FrameType == protocol.WireFrameKindPing {
		c.sendBinaryFrame(protocol.WireChannelCtrl, protocol.WireFrameKindPong, frame.ReqID, protocol.WireFlagNone, frame.Payload)
		return
	}

	if !c.isAuthenticated() {
		if frame.ChannelID != protocol.WireChannelCtrl || frame.FrameType != protocol.WireFrameKindJSONEvent {
			c.sendErrorAck(frame.ChannelID, frame.ReqID, ErrUnauthorized)
			c.closeWithStatus(CloseCodeUnauthorized, "unauthenticated")
			return
		}
		env, err := protocol.DecodeEnvelope(frame.Payload)
		if err != nil || env.Op != protocol.WireOpCtrlHello {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrUnauthorized)
			c.closeWithStatus(CloseCodeUnauthorized, "ctrl.hello required")
			return
		}
		h.handleCtrlHello(ctx, c, frame, env, requestedChannelID)
		return
	}

	// Binary chunk on stream channel (volatile, unpersisted)
	if frame.FrameType == protocol.WireFrameKindBinaryChunk {
		if frame.ChannelID != protocol.WireChannelStream {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "BINARY_CHUNK only supported on stream channel", nil))
			}
			return
		}
		h.handleStreamBinaryChunk(ctx, c, frame)
		return
	}

	if frame.FrameType == protocol.WireFrameKindACK || frame.FrameType == protocol.WireFrameKindPong {
		if frame.FrameType == protocol.WireFrameKindACK && frame.ChannelID == protocol.WireChannelExec && !frame.HasFlag(protocol.WireFlagError) && h.isAuthorizedWorkerConn(ctx, c) {
			env, err := protocol.DecodeEnvelope(frame.Payload)
			var receipt protocol.ExecApprovalDecidedPayload
			if err == nil && env.Op == protocol.WireOpExecApprovalDecided && protocol.DecodeEnvelopeData(env, &receipt) == nil {
				_, channelID, _, deviceID, _, _ := c.snapshotAuth()
				approval, err := h.cfg.Store.GetApprovalRequest(ctx, channelID, receipt.ApprovalID)
				if err == nil && approval.ExecutionID == receipt.ExecutionID && approval.Decision != nil && *approval.Decision == receipt.Decision {
					exec, err := h.cfg.Store.GetTaskExecution(ctx, channelID, approval.ExecutionID)
					if err == nil && exec.WorkerDeviceID == deviceID {
						_ = h.cfg.Store.MarkApprovalDeliveredToWorker(ctx, approval.ID, h.cfg.Clock())
					}
				}
			}
		}
		return
	}

	if frame.FrameType != protocol.WireFrameKindJSONEvent {
		c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "unsupported frame type", nil))
		return
	}

	env, err := protocol.DecodeEnvelope(frame.Payload)
	if err != nil {
		c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "invalid JSON envelope", err))
		return
	}

	switch frame.ChannelID {
	case protocol.WireChannelCtrl:
		h.routeCtrl(ctx, c, frame, env, requestedChannelID)
	case protocol.WireChannelIM:
		h.routeIM(ctx, c, frame, env)
	case protocol.WireChannelExec:
		h.routeExec(ctx, c, frame, env)
	case protocol.WireChannelStream:
		h.routeStream(ctx, c, frame, env)
	case protocol.WireChannelSignal:
		h.routeSignal(ctx, c, frame, env)
	default:
		c.sendErrorAck(frame.ChannelID, frame.ReqID, newGatewayError(400, "validation_error", "unknown channel id", nil))
	}
}

func (h *Hub) routeCtrl(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope, requestedChannelID string) {
	switch env.Op {
	case protocol.WireOpCtrlHello:
		h.handleCtrlHello(ctx, c, frame, env, requestedChannelID)
	case "ctrl.focus":
		var req ctrlFocusPayload
		if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, newGatewayError(400, "validation_error", "invalid ctrl.focus payload", err))
			}
			return
		}
		_, channelID, userID, _, _, _ := c.snapshotAuth()
		if !req.Focused || strings.TrimSpace(req.ConversationID) == "" {
			c.setFocusedConvID("")
		} else {
			convID := strings.TrimSpace(req.ConversationID)
			if channelID != "" {
				conv, err := h.cfg.Store.GetConversation(ctx, channelID, convID, userID)
				if err != nil {
					if frame.HasFlag(protocol.WireFlagExpectACK) {
						c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrForbidden)
					}
					return
				}
				canRead, err := h.eval.CanReadConversation(ctx, channelID, userID, conv)
				if err != nil || !canRead {
					c.setFocusedConvID("")
					if frame.HasFlag(protocol.WireFlagExpectACK) {
						c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, ErrForbidden)
					}
					return
				}
			}
			c.setFocusedConvID(convID)
		}
		if ph := h.getPresenceHook(); ph != nil {
			ph.OnPresenceChanged(ctx, channelID, userID, true, c.getFocusedConvID())
		}
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendAck(protocol.WireChannelCtrl, frame.ReqID, "ctrl.focus", map[string]any{
				"conversation_id": c.getFocusedConvID(),
				"focused":         c.getFocusedConvID() != "",
			})
		}
	default:
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelCtrl, frame.ReqID, newGatewayError(400, "validation_error", "unknown ctrl op: "+env.Op, nil))
		}
	}
}

func (h *Hub) routeIM(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	_, channelID, userID, _, _, _ := c.snapshotAuth()
	switch env.Op {
	case protocol.WireOpIMSend:
		var req protocol.ImSendPayload
		if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
			c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, newGatewayError(400, "validation_error", "invalid im.send payload", err))
			return
		}
		scope := protocol.WireMessageScopeChannel
		if req.Scope != nil {
			scope = *req.Scope
		}
		if !scope.Valid() {
			c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, newGatewayError(400, "validation_error", "invalid message scope", nil))
			return
		}
		if scope == protocol.WireMessageScopeDM {
			dmDisp := h.getDM()
			if dmDisp == nil {
				c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, ErrNotImplemented)
				return
			}
			bodyText := req.Body
			dmKind := protocol.DmMessageKindText
			if req.Kind == protocol.MessageKindP2PFileReceipt {
				dmKind = protocol.DmMessageKindP2PFileReceipt
			} else if req.Kind == protocol.MessageKindCallRecord {
				dmKind = protocol.DmMessageKindCallRecord
			} else if req.Kind == protocol.MessageKindSystem {
				dmKind = protocol.DmMessageKindSystem
			}
			dmMsg, dedup, err := dmDisp.SendDMMessage(ctx, userID, req.ConversationID, im.SendDMMessageRequest{
				ClientMsgID: req.ClientMsgID,
				Kind:        dmKind,
				BodyJSON:    req.PayloadJSON,
				Body:        &bodyText,
			})
			if err != nil {
				c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, err)
				return
			}
			var dedupPtr *bool
			if dedup {
				d := true
				dedupPtr = &d
			}
			c.sendAck(protocol.WireChannelIM, frame.ReqID, protocol.WireOpIMSend, protocol.ImSendAckPayload{
				MessageID:      dmMsg.ID,
				ConversationID: dmMsg.DMID,
				Seq:            dmMsg.Seq,
				CreatedAt:      dmMsg.CreatedAt,
				Deduplicated:   dedupPtr,
			})
			return
		}

		imDisp := h.getIM()
		if imDisp == nil {
			c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, ErrNotImplemented)
			return
		}
		msg, dedup, err := imDisp.SendClientMessage(ctx, channelID, req.ConversationID, userID, im.SendMessageInput{
			ClientMsgID:  req.ClientMsgID,
			ThreadRootID: req.ThreadRootID,
			ReplyToID:    req.ReplyToID,
			Kind:         req.Kind,
			BodyText:     req.Body,
			PayloadJSON:  req.PayloadJSON,
			Mentions:     req.Mentions,
			Attachments:  req.Attachments,
		})
		if err != nil {
			c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, err)
			return
		}
		var dedupPtr *bool
		if dedup {
			d := true
			dedupPtr = &d
		}
		c.sendAck(protocol.WireChannelIM, frame.ReqID, protocol.WireOpIMSend, protocol.ImSendAckPayload{
			MessageID:      msg.ID,
			Dispatches:     msg.Dispatches,
			ConversationID: msg.ConversationID,
			Seq:            msg.Seq,
			CreatedAt:      msg.CreatedAt,
			Deduplicated:   dedupPtr,
		})

	case protocol.WireOpIMReadACK:
		var req protocol.ImReadAckPayload
		if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, newGatewayError(400, "validation_error", "invalid im.read_ack payload", err))
			}
			return
		}
		scope := protocol.WireMessageScopeChannel
		if req.Scope != nil {
			scope = *req.Scope
		}
		if scope == protocol.WireMessageScopeDM {
			dmDisp := h.getDM()
			if dmDisp == nil {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, ErrNotImplemented)
				}
				return
			}
			if err := dmDisp.UpdateDMReadAck(ctx, userID, req.ConversationID, req.ReadSeq); err != nil {
				if frame.HasFlag(protocol.WireFlagExpectACK) {
					c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, err)
				}
				return
			}
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendAck(protocol.WireChannelIM, frame.ReqID, protocol.WireOpIMReadACK, req)
			}
			return
		}

		imDisp := h.getIM()
		if imDisp == nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, ErrNotImplemented)
			}
			return
		}
		clamped, err := imDisp.UpdateReadAck(ctx, channelID, userID, req.ConversationID, req.ReadSeq)
		if err != nil {
			if frame.HasFlag(protocol.WireFlagExpectACK) {
				c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, err)
			}
			return
		}
		nowMs := h.cfg.Clock()
		uidCopy := userID
		ackPayload := protocol.ImReadAckPayload{
			ConversationID: req.ConversationID,
			Scope:          &scope,
			ReadSeq:        clamped,
			UserID:         &uidCopy,
			UpdatedAt:      &nowMs,
		}
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendAck(protocol.WireChannelIM, frame.ReqID, protocol.WireOpIMReadACK, ackPayload)
		}
	default:
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelIM, frame.ReqID, newGatewayError(400, "validation_error", "unsupported im op: "+env.Op, nil))
		}
	}
}

func (h *Hub) routeExec(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	execDisp := h.getExec()
	if execDisp == nil {
		c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, ErrNotImplemented)
		return
	}
	_, channelID, userID, deviceID, _, _ := c.snapshotAuth()

	switch env.Op {
	case protocol.WireOpExecLeaseRenew:
		if !h.isAuthorizedWorkerConn(ctx, c) {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, ErrForbidden)
			return
		}
		var req protocol.ExecLeaseRenewPayload
		if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, newGatewayError(400, "validation_error", "invalid exec.lease_renew payload", err))
			return
		}
		dto, err := execDisp.RenewLease(ctx, channelID, deviceID, req)
		if err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, err)
			return
		}
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendAck(protocol.WireChannelExec, frame.ReqID, protocol.WireOpExecLeaseRenew, dto)
		}

	case protocol.WireOpExecApprovalRequested:
		if !h.isAuthorizedWorkerConn(ctx, c) {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, ErrForbidden)
			return
		}
		var req protocol.ExecApprovalRequestedPayload
		if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, newGatewayError(400, "validation_error", "invalid exec.approval_requested payload", err))
			return
		}
		out, err := execDisp.RequestApproval(ctx, channelID, deviceID, req)
		if err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, err)
			return
		}
		c.sendAck(protocol.WireChannelExec, frame.ReqID, protocol.WireOpExecApprovalRequested, out)

	case protocol.WireOpExecApprovalDecided:
		var req protocol.ExecApprovalDecidedPayload
		if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, newGatewayError(400, "validation_error", "invalid exec.approval_decided payload", err))
			return
		}
		out, _, err := execDisp.DecideApproval(ctx, channelID, userID, req)
		if err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, err)
			return
		}
		c.sendAck(protocol.WireChannelExec, frame.ReqID, protocol.WireOpExecApprovalDecided, out)

	case protocol.WireOpExecTaskFinished:
		if !h.isAuthorizedWorkerConn(ctx, c) {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, ErrForbidden)
			return
		}
		var req protocol.ExecTaskFinishedPayload
		if err := protocol.DecodeEnvelopeData(env, &req); err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, newGatewayError(400, "validation_error", "invalid exec.task_finished payload", err))
			return
		}
		out, err := execDisp.FinishTask(ctx, channelID, deviceID, req)
		if err != nil {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, err)
			return
		}
		c.sendAck(protocol.WireChannelExec, frame.ReqID, protocol.WireOpExecTaskFinished, out)

	default:
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelExec, frame.ReqID, newGatewayError(400, "validation_error", "unsupported exec op: "+env.Op, nil))
		}
	}
}

func (h *Hub) routeStream(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	switch env.Op {
	case protocol.WireOpStreamSubscribe:
		h.handleStreamSubscribe(ctx, c, frame, env)
	case protocol.WireOpStreamUnsubscribe:
		h.handleStreamUnsubscribe(c, frame, env)
	case protocol.WireOpStreamDelta:
		h.handleStreamDelta(ctx, c, frame, env)
	default:
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelStream, frame.ReqID, newGatewayError(400, "validation_error", "unsupported stream op: "+env.Op, nil))
		}
	}
}

func (h *Hub) routeSignal(ctx context.Context, c *connState, frame protocol.Frame, env protocol.WireEnvelope) {
	switch env.Op {
	case protocol.WireOpSignalTyping:
		h.handleSignalTyping(ctx, c, frame, env)
	case protocol.WireOpSignalPresence:
		h.handleSignalPresence(ctx, c, frame, env)
	case protocol.WireOpRTCSignal:
		h.handleRtcSignal(ctx, c, frame, env)
	default:
		if frame.HasFlag(protocol.WireFlagExpectACK) {
			c.sendErrorAck(protocol.WireChannelSignal, frame.ReqID, newGatewayError(400, "validation_error", "unsupported signal op: "+env.Op, nil))
		}
	}
}

func (h *Hub) isAuthorizedWorkerConn(ctx context.Context, c *connState) bool {
	authd, channelID, userID, deviceID, devRole, baseRole := c.snapshotAuth()
	if !authd || devRole != protocol.DeviceRoleWorker || baseRole == protocol.BaseRoleGuest || channelID == "" || deviceID == "" {
		return false
	}
	devs, err := h.cfg.Store.ListWorkerDevices(ctx, channelID)
	if err != nil {
		return false
	}
	for _, d := range devs {
		if d.ID == deviceID && d.OwnerUserID == userID {
			return true
		}
	}
	return false
}
