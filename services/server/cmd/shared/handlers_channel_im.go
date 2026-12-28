package shared

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func registerChannelAndIMRoutes(mux *http.ServeMux, s *Server) {
	// Setup & License
	mux.HandleFunc("GET /api/v1/setup/status", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		resp, err := s.imSvc.GetSetupStatus(ctx)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		regPolicy := s.getRegistrationPolicy(ctx)
		var channelName, description, spaceID string
		var memberCount int32
		if resp.Initialized {
			if ch, cErr := s.store.GetSingletonChannel(ctx); cErr == nil {
				channelName = ch.Name
				description = ch.Description
				spaceID = ch.ID
				if cnt, mErr := s.store.CountChannelMembers(ctx, ch.ID); mErr == nil {
					memberCount = cnt
				}
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"initialized":            resp.Initialized,
			"host_mode":              resp.HostMode,
			"channel_id":             resp.ChannelID,
			"channel_name":           channelName,
			"workspace_name":         channelName,
			"description":            description,
			"member_count":           memberCount,
			"space_id":               spaceID,
			"instance_pubkey_hex":    resp.InstancePubkeyHex,
			"policy":                 resp.Policy,
			"registration_policy":    regPolicy,
			"require_approval":       regPolicy == "approval_required",
			"server_url":             requestServerURL(r, s.issuerURL),
			"official_url":           s.resolvedOfficialURL(ctx),
			"official_auth_required": s.officialAuthRequired(ctx),
			"allow_local_auth":       s.allowLocalAuth(ctx),
			"official_auth_mode":     "",
			"auth_methods":           []string{"official"},
			"github_auth_enabled":    false,
			"avatar_locked":             s.officialAuthRequired(ctx),
			"avatar_upload_enabled":     true,
			"avatar_max_bytes":          maxAvatarUploadBytes,
			"attachment_max_bytes":      s.effectiveDefaultAttachmentMaxBytes(ctx),
			"attachment_retention_days": s.effectiveDefaultAttachmentRetentionDays(ctx),
		})
	})

	// Public channel preview (no auth required) for cross-origin join / discovery / invite flows.
	mux.HandleFunc("GET /api/v1/channel/preview", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		regPolicy := s.getRegistrationPolicy(ctx)
		out := map[string]any{
			"host_mode":           s.mode,
			"initialized":         false,
			"channel_id":          "",
			"channel_name":        "",
			"description":         "",
			"member_count":        int32(0),
			"registration_policy": regPolicy,
			"require_approval":    regPolicy == "approval_required",
			"space_id":            "",
			"server_url":          requestServerURL(r, s.issuerURL),
		}
		if s.mode == protocol.HostModeSelfhost {
			if ch, err := s.store.GetSingletonChannel(ctx); err == nil {
				out["initialized"] = true
				out["channel_id"] = ch.ID
				out["channel_name"] = ch.Name
				out["description"] = ch.Description
				out["space_id"] = ch.ID
				if cnt, mErr := s.store.CountChannelMembers(ctx, ch.ID); mErr == nil {
					out["member_count"] = cnt
				}
			}
		} else {
			out["initialized"] = true
			reqCID := strings.TrimSpace(firstNonEmpty(
				getAliasChannelID(ctx),
				requestHeaderChannelID(r),
				r.URL.Query().Get("channel_id"),
			))
			if reqCID != "" {
				if ch, err := s.store.GetChannel(ctx, reqCID); err == nil {
					out["channel_id"] = ch.ID
					out["channel_name"] = ch.Name
					out["description"] = ch.Description
					out["space_id"] = ch.ID
					if cnt, mErr := s.store.CountChannelMembers(ctx, ch.ID); mErr == nil {
						out["member_count"] = cnt
					}
				} else if reg, rErr := s.store.GetRegisteredChannel(ctx, reqCID); rErr == nil {
					out["channel_id"] = reg.ID
					out["channel_name"] = reg.Name
					out["description"] = reg.Description
					out["space_id"] = reg.ID
					out["member_count"] = reg.ReportedMembers
				}
			} else {
				out["channel_name"] = "Tinadec Official Cloud"
			}
		}
		WriteJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /api/v1/setup/init", func(w http.ResponseWriter, r *http.Request) {
		s.handleSetupInit(w, r)
	})

	mux.HandleFunc("POST /api/v1/setup/activate", func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeSelfhost {
			WriteProblem(w, http.StatusNotFound, "not_found", "setup/activate is only available on denv-selfhost", GetRequestID(r.Context()), nil)
			return
		}
		raw, err := readRawBody(r, 2<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "request body is required", nil, nil))
			return
		}

		var ownerUserID string
		if tok, ok := extractBearerToken(r); ok {
			var peek struct {
				ChannelID string `json:"channel_id"`
			}
			_ = json.Unmarshal(raw, &peek)
			if p, aErr := s.authProv.AuthenticateAccessToken(r.Context(), tok); aErr == nil {
				ownerUserID = p.UserID
			} else if peek.ChannelID != "" {
				if p, tErr := s.authProv.AuthenticateChannelTicket(r.Context(), tok, peek.ChannelID); tErr == nil {
					ownerUserID = p.UserID
				}
			}
		}

		resp, err := s.imSvc.ActivateChannelFromJSON(r.Context(), ownerUserID, raw)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /api/v1/channels", func(w http.ResponseWriter, r *http.Request) {
		if s.mode == protocol.HostModeSelfhost {
			WriteProblemDetails(w, r, s.imSvc.CreateChannelRejectedOnSelfhost(r.Context()))
			return
		}
		s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
			var req struct {
				ID               *string             `json:"id,omitempty"`
				Name             string              `json:"name"`
				Description      *string             `json:"description,omitempty"`
				DefaultChatStyle *protocol.ChatStyle `json:"default_chat_style,omitempty"`
			}
			if err := decodeJSONBody(r, &req, 1<<20); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			name := strings.TrimSpace(req.Name)
			if name == "" {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "channel name is required", nil, nil))
				return
			}
			style := protocol.ChatStyleBubble
			if req.DefaultChatStyle != nil {
				if !req.DefaultChatStyle.Valid() {
					WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid default_chat_style", nil, nil))
					return
				}
				style = *req.DefaultChatStyle
			}
			desc := ""
			if req.Description != nil {
				desc = *req.Description
			}
			chnID := protocol.NewID(protocol.IdPrefixChannel)
			if req.ID != nil && strings.TrimSpace(*req.ID) != "" {
				chnID = strings.TrimSpace(*req.ID)
				if !strings.HasPrefix(chnID, protocol.IdPrefixChannel) {
					WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "channel id must start with chn_", nil, nil))
					return
				}
				if reg, regErr := s.store.GetRegisteredChannel(r.Context(), chnID); regErr == nil {
					if reg.OwnerUserID != p.UserID || reg.HostMode == protocol.HostModeSelfhost {
						WriteProblemDetails(w, r, NewHTTPError(http.StatusForbidden, "forbidden", "channel id belongs to another owner or selfhost registration", nil, nil))
						return
					}
				} else if !errors.Is(regErr, store.ErrNotFound) {
					WriteProblemDetails(w, r, regErr)
					return
				}
			}
			nowMs := s.clock()
			handle := p.Handle
			if handle == "" {
				handle = p.UserID
			}
			displayName := p.DisplayName
			if displayName == "" {
				displayName = handle
			}
			ch, err := s.store.CreateChannelSingleton(r.Context(), store.CreateSingletonChannelParams{
				Channel: store.ChannelRecord{
					ID:               chnID,
					SingletonLock:    1,
					Name:             name,
					Description:      desc,
					DefaultChatStyle: style,
					OwnerUserID:      p.UserID,
					CreatedAt:        nowMs,
					UpdatedAt:        nowMs,
				},
				OwnerMember: store.ChannelMemberRecord{
					ChannelID:   chnID,
					UserID:      p.UserID,
					Handle:      handle,
					DisplayName: displayName,
					AvatarURL:   p.AvatarURL,
					BaseRole:    protocol.BaseRoleOwner,
					JoinedAt:    nowMs,
					UpdatedAt:   nowMs,
				},
				DefaultConversationID: protocol.NewID(protocol.IdPrefixConversation),
				DefaultConversation:   "General",
			})
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			pol, _ := s.effectivePolicy(r.Context(), ch.ID)
			WriteJSON(w, http.StatusCreated, protocol.SetupActivateResponse{
				Channel: ch.ToDto(),
				Policy:  pol,
			})
		})(w, r)
	})

	mux.HandleFunc("POST /api/v1/channel/license", func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeSelfhost {
			WriteProblem(w, http.StatusNotFound, "not_found", "channel/license is only available on denv-selfhost", GetRequestID(r.Context()), nil)
			return
		}
		raw, err := readRawBody(r, 2<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			WriteProblemDetails(w, r, license.ErrMalformedLicenseEnvelope)
			return
		}

		var wrapper struct {
			OfflineLicense json.RawMessage `json:"offline_license"`
			Payload        json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &wrapper); err != nil {
			WriteProblemDetails(w, r, license.ErrMalformedLicenseEnvelope)
			return
		}

		var licBytes []byte
		if trimmed := bytes.TrimSpace(wrapper.OfflineLicense); len(trimmed) > 0 && string(trimmed) != "null" {
			licBytes = trimmed
		} else if len(bytes.TrimSpace(wrapper.Payload)) > 0 {
			licBytes = bytes.TrimSpace(raw)
		} else {
			WriteProblemDetails(w, r, license.ErrMalformedLicenseEnvelope)
			return
		}

		resp, err := s.imSvc.ImportLicenseBytes(r.Context(), licBytes)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /api/v1/license/heartbeat-sync", func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeSelfhost {
			WriteProblem(w, http.StatusNotFound, "not_found", "heartbeat-sync is only available on denv-selfhost", GetRequestID(r.Context()), nil)
			return
		}
		pol, err := s.imSvc.HeartbeatSync(r.Context())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"synced": true,
			"policy": pol,
		})
	})

	mux.HandleFunc("GET /api/v1/channel", func(w http.ResponseWriter, r *http.Request) {
		if s.mode == protocol.HostModeSelfhost {
			aliasCID := getAliasChannelID(r.Context())
			headerCID := requestHeaderChannelID(r)
			if aliasCID != "" && headerCID != "" && aliasCID != headerCID {
				WriteProblem(w, http.StatusForbidden, "channel_access_denied", "channel header mismatch", GetRequestID(r.Context()), nil)
				return
			}
			requestedCID := aliasCID
			if requestedCID == "" {
				requestedCID = headerCID
			}
			if _, hasTok := extractBearerToken(r); hasTok {
				cctx, err := s.authMW.resolveChannelAuth(r, false)
				if err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
				requestedCID = cctx.ChannelID
			}
			resp, err := s.imSvc.GetChannel(r.Context(), requestedCID)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, resp)
			return
		}

		s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			resp, err := s.imSvc.GetChannel(r.Context(), cctx.ChannelID)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusOK, resp)
		})(w, r)
	})

	mux.HandleFunc("PATCH /api/v1/channel", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.ChannelPatchRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.AvatarURL != nil && strings.TrimSpace(*req.AvatarURL) != "" {
			cleanAvatar, vErr := validateProfileAvatarURL(*req.AvatarURL)
			if vErr != nil {
				WriteProblemDetails(w, r, vErr)
				return
			}
			req.AvatarURL = &cleanAvatar
		}
		resp, err := s.imSvc.PatchChannel(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.hub != nil {
			s.hub.BroadcastConversationSignal(cctx.ChannelID, "", "channel.updated", map[string]any{
				"channel": resp.Channel,
			})
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "channel.updated",
			ResourceType: "channel",
			ResourceID:   cctx.ChannelID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"target_channel_id": cctx.ChannelID,
			},
		})
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/channel/transfer-ownership", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if cctx.Member == nil || cctx.Member.BaseRole != protocol.BaseRoleOwner {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only the channel owner can transfer ownership", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			NewOwnerUserID string `json:"new_owner_user_id"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		targetID := strings.TrimSpace(req.NewOwnerUserID)
		if err := s.transferChannelOwnershipTx(r.Context(), r, cctx, targetID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"transferred":       true,
			"channel_id":        cctx.ChannelID,
			"previous_owner_id": cctx.Principal.UserID,
			"new_owner_user_id": targetID,
		})
	}))

	mux.HandleFunc("POST /api/v1/channel/invites", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateInviteRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.imSvc.CreateInvite(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	mux.HandleFunc("POST /api/v1/channel/join", s.authMW.authenticateChannelForJoin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if s.gate != nil {
			if err := s.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		var req protocol.JoinChannelRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.imSvc.JoinChannel(r.Context(), cctx.ChannelID, cctx.Principal, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	// Conversations, Messages, Threads, Search
	mux.HandleFunc("GET /api/v1/conversations", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.imSvc.ListConversations(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		spaceFilter := strings.TrimSpace(r.URL.Query().Get("space_id"))
		enriched := s.enrichConversationItems(r.Context(), cctx.ChannelID, resp.Items, spaceFilter)
		if hidden := s.hiddenConversationSet(r.Context(), cctx.ChannelID, cctx.Principal.UserID); len(hidden) > 0 {
			filtered := make([]ConversationListItemDTO, 0, len(enriched))
			for _, it := range enriched {
				if hidden[it.ID] {
					continue
				}
				filtered = append(filtered, it)
			}
			enriched = filtered
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": enriched})
	}))

	mux.HandleFunc("POST /api/v1/conversations", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var body struct {
			protocol.CreateConversationRequest
			SpaceID     string `json:"space_id,omitempty"`
			Topic       string `json:"topic,omitempty"`
			Description string `json:"description,omitempty"`
			conversationMemberInput
			AllowedCompanionIDs []string `json:"allowed_companion_ids,omitempty"`
			CompanionPolicy     string   `json:"companion_policy,omitempty"`
		}
		if err := decodeJSONBody(r, &body, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req := body.CreateConversationRequest
		if req.Kind == "" {
			req.Kind = protocol.ConversationKindGroup
		}
		refs, err := body.references(req.MemberRefs)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.MemberRefs = refs
		spaceID := strings.TrimSpace(body.SpaceID)
		if spaceID == "" {
			spaceID = cctx.ChannelID
		} else if err := s.validateSpaceOwnership(r.Context(), cctx.ChannelID, spaceID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		policy := strings.TrimSpace(body.CompanionPolicy)
		switch policy {
		case "":
			policy = "all"
		case "all", "allowlist", "none":
		default:
			WriteProblemDetails(w, r, im.ErrValidation)
			return
		}
		allowed := body.AllowedCompanionIDs
		if len(allowed) == 0 {
			allowed = body.CompanionIDs
		}
		for i := range allowed {
			allowed[i] = strings.TrimSpace(allowed[i])
		}
		if req.Kind == protocol.ConversationKindMemberDM {
			if err := s.enforceDMPolicyAndBlocks(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req.MemberRefs); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		dto, err := s.imSvc.CreateConversationWithMetadata(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req, store.ConversationMetadata{
			SpaceID: spaceID, Topic: strings.TrimSpace(body.Topic), Description: strings.TrimSpace(body.Description),
			AllowedCompanionIDs: allowed, CompanionPolicy: policy,
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		detail, err := s.getConversationDetail(r.Context(), cctx.ChannelID, dto.ID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.hub != nil {
			s.hub.BroadcastConversationSignal(cctx.ChannelID, dto.ID, "conversation.created", map[string]any{
				"conversation": detail.shared(),
			})
		}
		WriteJSON(w, http.StatusCreated, detail)
	}))

	mux.HandleFunc("GET /api/v1/conversations/{id}/messages", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		afterSeq, err := parseOptionalInt64Query(r, "after_seq")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		beforeSeq, err := parseOptionalInt64Query(r, "before_seq")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		aroundSeq, err := parseOptionalInt64Query(r, "around_seq")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if aroundSeq != nil && (afterSeq != nil || beforeSeq != nil) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "around_seq is mutually exclusive with after_seq and before_seq", nil, nil))
			return
		}
		limit := parseIntQuery(r, "limit", 50)
		var resp protocol.MessagesPageResponse
		if aroundSeq != nil {
			resp, err = s.imSvc.ListMessagesAroundSeq(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), *aroundSeq, limit)
		} else {
			resp, err = s.imSvc.ListMessages(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), afterSeq, beforeSeq, limit)
		}
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp.Items = s.filterMessagesByP2Policy(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), resp.Items)
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/conversations/{id}/messages", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		raw, err := readRawBody(r, 4<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var body struct {
			im.SendMessageInput
			Body *string `json:"body,omitempty"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid message JSON", nil, err))
			return
		}
		input := body.SendMessageInput
		if input.BodyText == "" && body.Body != nil {
			input.BodyText = *body.Body
		}
		dto, dedup, err := s.imSvc.SendClientMessage(r.Context(), cctx.ChannelID, r.PathValue("id"), cctx.Principal.UserID, input)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		status := http.StatusCreated
		if dedup {
			status = http.StatusOK
		}
		WriteJSON(w, status, dto)
	}))

	dispatches := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		result, err := s.imSvc.MessageDispatches(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), r.PathValue("dispatchId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, result)
	}
	mux.HandleFunc("GET /api/v1/messages/{id}/dispatches", s.authMW.authenticateChannel(dispatches))
	mux.HandleFunc("POST /api/v1/messages/{id}/dispatches/{dispatchId}/retry", s.authMW.requireWriteGate(dispatches))

	mux.HandleFunc("POST /api/v1/conversations/{id}/read-ack", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			ReadSeq        int64  `json:"read_seq"`
			SourceDeviceID string `json:"source_device_id,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		srcDevice := strings.TrimSpace(req.SourceDeviceID)
		if srcDevice == "" {
			srcDevice = strings.TrimSpace(cctx.Principal.DeviceID)
		}
		if srcDevice == "" {
			srcDevice = strings.TrimSpace(r.Header.Get("X-Device-Id"))
		}
		clamped, err := s.imSvc.UpdateReadAckWithSource(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), srcDevice, cctx.Principal.SessionID, req.ReadSeq)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"conversation_id": r.PathValue("id"),
			"read_seq":        clamped,
			"receipt_shared":  s.userWantsReadReceipts(r.Context(), cctx.Principal.UserID),
		})
	}))

	mux.HandleFunc("PUT /api/v1/conversations/{id}/notification-pref", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			Preference string `json:"preference"`
			Pref       string `json:"pref"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		prefVal := strings.TrimSpace(req.Preference)
		if prefVal == "" {
			prefVal = strings.TrimSpace(req.Pref)
		}
		saved, err := s.imSvc.SetNotificationPref(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), prefVal)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.hub != nil {
			s.hub.SendToUserInChannel(cctx.ChannelID, cctx.Principal.UserID, cctx.Principal.SessionID, protocol.WireChannelSignal, "conversation.preference", map[string]any{
				"channel_id": cctx.ChannelID, "conversation_id": r.PathValue("id"), "user_id": cctx.Principal.UserID, "preference": saved,
			})
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"conversation_id": r.PathValue("id"),
			"preference":      saved,
			"muted":           saved == "muted",
		})
	}))

	mux.HandleFunc("PUT /api/v1/conversations/{id}/pin", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			Pinned *bool `json:"pinned"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.Pinned == nil {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "pinned is required", GetRequestID(r.Context()), nil)
			return
		}
		saved, err := s.imSvc.SetConversationPinned(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), *req.Pinned)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.hub != nil {
			s.hub.SendToUserInChannel(cctx.ChannelID, cctx.Principal.UserID, cctx.Principal.SessionID, protocol.WireChannelSignal, "conversation.preference", map[string]any{
				"channel_id": cctx.ChannelID, "conversation_id": r.PathValue("id"), "user_id": cctx.Principal.UserID, "pinned": saved,
			})
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"conversation_id": r.PathValue("id"),
			"pinned":          saved,
		})
	}))

	mux.HandleFunc("GET /api/v1/inbox", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		q := r.URL.Query()
		unreadOnly := q.Get("unread_only") == "1" || strings.EqualFold(q.Get("unread_only"), "true")
		limit := parseIntQuery(r, "limit", 30)
		resp, err := s.imSvc.ListInbox(r.Context(), cctx.ChannelID, cctx.Principal.UserID, im.InboxQuery{
			Filter:     q.Get("filter"),
			UnreadOnly: unreadOnly,
			Cursor:     q.Get("cursor"),
			Limit:      limit,
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/inbox/read", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			ItemIDs  []string `json:"item_ids,omitempty"`
			MarkAll  bool     `json:"mark_all,omitempty"`
			Category string   `json:"category,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 256<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		marked, unread, err := s.imSvc.MarkInboxRead(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req.ItemIDs, req.MarkAll, req.Category)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"marked_count": marked,
			"unread_count": unread,
		})
	}))

	mux.HandleFunc("GET /api/v1/conversations/{id}/threads/{rootMsgId}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		afterSeq, err := parseOptionalInt64Query(r, "after_seq")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		limit := parseIntQuery(r, "limit", 50)
		resp, err := s.imSvc.GetThread(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), r.PathValue("rootMsgId"), afterSeq, limit)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	editMsgHandler := s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		msgID := r.PathValue("msgId")
		if msgID == "" {
			msgID = r.PathValue("id")
		}
		var req struct {
			BodyText    string                     `json:"body_text"`
			Body        *string                    `json:"body,omitempty"`
			PayloadJSON map[string]json.RawMessage `json:"payload_json,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 2<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		bodyText := req.BodyText
		if bodyText == "" && req.Body != nil {
			bodyText = *req.Body
		}
		dto, err := s.imSvc.EditMessage(r.Context(), cctx.ChannelID, cctx.Principal.UserID, msgID, bodyText, req.PayloadJSON)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	})
	mux.HandleFunc("PATCH /api/v1/messages/{id}", editMsgHandler)
	mux.HandleFunc("PATCH /api/v1/conversations/{id}/messages/{msgId}", editMsgHandler)

	recallMsgHandler := s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		msgID := r.PathValue("msgId")
		if msgID == "" {
			msgID = r.PathValue("id")
		}
		dto, err := s.imSvc.RecallMessage(r.Context(), cctx.ChannelID, cctx.Principal.UserID, msgID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	})
	mux.HandleFunc("POST /api/v1/messages/{id}/recall", recallMsgHandler)
	mux.HandleFunc("DELETE /api/v1/conversations/{id}/messages/{msgId}", recallMsgHandler)

	mux.HandleFunc("POST /api/v1/messages/{id}/reactions", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			Emoji string `json:"emoji"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.imSvc.ToggleReaction(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), req.Emoji)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("POST /api/v1/messages/{id}/pin", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.imSvc.SetMessagePin(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), true)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/messages/{id}/pin", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.imSvc.SetMessagePin(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), false)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("GET /api/v1/search", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		q := r.URL.Query()
		var scopePtr *protocol.SearchScope
		if rawScope := strings.TrimSpace(q.Get("scope")); rawScope != "" {
			sc := protocol.SearchScope(rawScope)
			scopePtr = &sc
		}
		limit := parseIntQuery(r, "limit", 50)
		resp, err := s.imSvc.SearchWithConversation(r.Context(), cctx.ChannelID, cctx.Principal.UserID, q.Get("q"), q.Get("conversation_id"), scopePtr, q.Get("cursor"), limit)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		for i := range resp.Files {
			resp.Files[i] = s.enrichAttachmentDTO(resp.Files[i])
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Attachments (JSON content_b64, multipart/form-data, and octet-stream / chunked)
	mux.HandleFunc("POST /api/v1/attachments/upload", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		maxUploadBytes := int64(64 << 20)
		limitLabel := "64 MiB"
		if s.mode == protocol.HostModeOfficialCloud {
			pol, pErr := s.effectivePolicy(r.Context(), cctx.ChannelID)
			if pErr == nil && (pol.PlanTier == "" || pol.PlanTier == protocol.PlanTierFree) {
				maxUploadBytes = im.FreeRelayMaxAttachmentBytes
				limitLabel = "10 MiB"
			}
		}

		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		switch {
		case strings.HasPrefix(ct, "application/json"):
			var req struct {
				FileName   string                       `json:"file_name"`
				MimeType   string                       `json:"mime_type"`
				ScopeKind  protocol.AttachmentScopeKind `json:"scope_kind"`
				ScopeID    string                       `json:"scope_id"`
				ContentB64 string                       `json:"content_b64"`
				Sha256Hex  *string                      `json:"sha256_hex,omitempty"`
			}
			jsonCap := maxUploadBytes*4/3 + 1024*1024
			if err := decodeJSONBody(r, &req, jsonCap); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			data, err := base64.StdEncoding.DecodeString(req.ContentB64)
			if err != nil {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid base64 content_b64", nil, err))
				return
			}
			if int64(len(data)) > maxUploadBytes {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "attachment exceeds "+limitLabel+" limit", nil, nil))
				return
			}
			att, err := s.imSvc.UploadAttachment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req.ScopeKind, req.ScopeID, req.FileName, req.MimeType, data, req.Sha256Hex)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusCreated, s.enrichAttachmentDTO(att))

		case strings.HasPrefix(ct, "multipart/form-data"):
			r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes+1024*1024)
			if err := r.ParseMultipartForm(maxUploadBytes); err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "attachment exceeds "+limitLabel+" limit", nil, err))
					return
				}
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid multipart form", nil, err))
				return
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "file field is required", nil, err))
				return
			}
			defer f.Close()
			data, err := io.ReadAll(io.LimitReader(f, maxUploadBytes+1))
			if err != nil {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read uploaded file", nil, err))
				return
			}
			if int64(len(data)) > maxUploadBytes {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "attachment exceeds "+limitLabel+" limit", nil, nil))
				return
			}
			fileName := strings.TrimSpace(r.FormValue("file_name"))
			if fileName == "" && hdr != nil {
				fileName = hdr.Filename
			}
			mimeType := strings.TrimSpace(r.FormValue("mime_type"))
			if mimeType == "" && hdr != nil {
				mimeType = hdr.Header.Get("Content-Type")
			}
			scopeKind := protocol.AttachmentScopeKind(strings.TrimSpace(r.FormValue("scope_kind")))
			scopeID := strings.TrimSpace(r.FormValue("scope_id"))
			var shaPtr *string
			if sv := strings.TrimSpace(r.FormValue("sha256_hex")); sv != "" {
				shaPtr = &sv
			}
			att, err := s.imSvc.UploadAttachment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, scopeKind, scopeID, fileName, mimeType, data, shaPtr)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusCreated, s.enrichAttachmentDTO(att))

		default:
			// application/octet-stream or chunked upload
			q := r.URL.Query()
			action := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Upload-Action")))
			if action == "" {
				action = strings.ToLower(strings.TrimSpace(q.Get("action")))
			}
			uploadID := strings.TrimSpace(r.Header.Get("X-Upload-Id"))
			if uploadID == "" {
				uploadID = strings.TrimSpace(q.Get("upload_id"))
			}

			scopeKind := protocol.AttachmentScopeKind(strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Scope-Kind"), q.Get("scope_kind"))))
			scopeID := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Scope-ID"), q.Get("scope_id")))
			fileName := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-File-Name"), q.Get("file_name")))
			mimeType := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Mime-Type"), q.Get("mime_type")))
			var shaPtr *string
			if sv := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Sha256-Hex"), q.Get("sha256_hex"))); sv != "" {
				shaPtr = &sv
			}

			if action != "" && action != "init" && action != "complete" && action != "chunk" {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "unsupported X-Upload-Action", nil, nil))
				return
			}
			if (action == "complete" || action == "chunk") && uploadID == "" {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "X-Upload-Id is required", nil, nil))
				return
			}

			if action == "init" {
				totalStr := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Total-Size"), q.Get("total_size")))
				totalSize, pErr := strconv.ParseInt(totalStr, 10, 64)
				if pErr != nil {
					WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "valid total_size is required for chunked init", nil, pErr))
					return
				}
				rec, err := s.imSvc.InitChunkedUpload(r.Context(), cctx.ChannelID, cctx.Principal.UserID, scopeKind, scopeID, fileName, mimeType, totalSize, shaPtr)
				if err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
				WriteJSON(w, http.StatusCreated, map[string]any{
					"upload_id":      rec.UploadID,
					"received_bytes": rec.ReceivedBytes,
					"total_size":     rec.TotalSize,
				})
				return
			}

			if uploadID != "" && action == "complete" {
				att, err := s.imSvc.CompleteChunkedUpload(r.Context(), cctx.ChannelID, cctx.Principal.UserID, uploadID, scopeKind, scopeID)
				if err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
				WriteJSON(w, http.StatusCreated, s.enrichAttachmentDTO(att))
				return
			}

			if uploadID != "" {
				offset, okOffset := parseChunkOffset(r)
				if !okOffset {
					WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "X-Chunk-Offset or Content-Range header is required", nil, nil))
					return
				}
				chunk, err := readRawBody(r, 64<<20)
				if err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
				rec, err := s.imSvc.UploadChunk(r.Context(), cctx.ChannelID, cctx.Principal.UserID, uploadID, offset, chunk)
				if err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
				if rec.ReceivedBytes == rec.TotalSize && strings.EqualFold(r.Header.Get("X-Auto-Complete"), "true") {
					att, err := s.imSvc.CompleteChunkedUpload(r.Context(), cctx.ChannelID, cctx.Principal.UserID, uploadID, scopeKind, scopeID)
					if err != nil {
						WriteProblemDetails(w, r, err)
						return
					}
					WriteJSON(w, http.StatusCreated, s.enrichAttachmentDTO(att))
					return
				}
				WriteJSON(w, http.StatusOK, map[string]any{
					"upload_id":      rec.UploadID,
					"received_bytes": rec.ReceivedBytes,
					"total_size":     rec.TotalSize,
				})
				return
			}

			// Single-shot raw octet-stream upload
			data, err := readRawBody(r, 64<<20)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			att, err := s.imSvc.UploadAttachment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, scopeKind, scopeID, fileName, mimeType, data, shaPtr)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			WriteJSON(w, http.StatusCreated, s.enrichAttachmentDTO(att))
		}
	}))

	mux.HandleFunc("GET /api/v1/attachments/{id}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		att, err := s.imSvc.AuthorizeAttachmentRead(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		forceDownload := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")
		s.serveAttachmentContent(w, r, att, forceDownload)
	}))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func parseChunkOffset(r *http.Request) (int64, bool) {
	if raw := strings.TrimSpace(r.Header.Get("X-Chunk-Offset")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		return v, err == nil && v >= 0
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		return v, err == nil && v >= 0
	}
	if cr := strings.TrimSpace(r.Header.Get("Content-Range")); cr != "" {
		// Format: bytes <start>-<end>/<total>
		cr = strings.TrimPrefix(strings.ToLower(cr), "bytes ")
		if dash := strings.IndexByte(cr, '-'); dash > 0 {
			v, err := strconv.ParseInt(strings.TrimSpace(cr[:dash]), 10, 64)
			return v, err == nil && v >= 0
		}
	}
	return 0, false
}

// transferChannelOwnershipTx atomically transfers ownership of a channel (and its default space)
// to an active non-guest member, demoting the previous owner to admin, broadcasting channel.updated,
// and appending an audit log entry.
func (s *Server) transferChannelOwnershipTx(ctx context.Context, r *http.Request, cctx ChannelContext, targetID string) error {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" || targetID == cctx.Principal.UserID {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "a different target member user id is required", nil, nil)
	}
	targetMember, err := s.store.GetChannelMember(ctx, cctx.ChannelID, targetID)
	if err != nil {
		return NewHTTPError(http.StatusNotFound, "not_found", "target member not found in this channel", nil, err)
	}
	if targetMember.BaseRole == protocol.BaseRoleGuest {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "cannot transfer ownership to a guest", nil, nil)
	}
	sdb := s.socialDB()
	if sdb == nil {
		return NewHTTPError(http.StatusNotImplemented, "not_implemented", "ownership transfer requires SQL store", nil, nil)
	}
	var targetState string
	if err := sdb.QueryRowContext(ctx, `SELECT COALESCE(state, 'active') FROM `+sdb.UsersTable()+` WHERE id = ?`, targetID).Scan(&targetState); err == nil {
		if strings.EqualFold(strings.TrimSpace(targetState), "suspended") {
			return NewHTTPError(http.StatusBadRequest, "validation_error", "cannot transfer ownership to a suspended member", nil, nil)
		}
	}
	nowMs := s.clock()
	if err := s.withSocialTx(ctx, func(tx socialQuerier) error {
		if _, e := tx.ExecContext(ctx, `UPDATE channel_members SET base_role = 'owner', updated_at = ? WHERE channel_id = ? AND user_id = ?`, nowMs, cctx.ChannelID, targetID); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `UPDATE channel_members SET base_role = 'admin', updated_at = ? WHERE channel_id = ? AND user_id = ?`, nowMs, cctx.ChannelID, cctx.Principal.UserID); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `UPDATE channels SET owner_user_id = ?, updated_at = ? WHERE id = ?`, targetID, nowMs, cctx.ChannelID); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `UPDATE spaces SET owner_user_id = ?, updated_at = ? WHERE id = ? AND channel_id = ?`, targetID, nowMs, cctx.ChannelID, cctx.ChannelID); e != nil {
			return e
		}
		return nil
	}); err != nil {
		return err
	}
	if s.hub != nil {
		if chResp, chErr := s.imSvc.GetChannel(ctx, cctx.ChannelID); chErr == nil {
			s.hub.BroadcastConversationSignal(cctx.ChannelID, "", "channel.updated", map[string]any{
				"channel": chResp.Channel,
			})
		}
	}
	s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
		ChannelID:    cctx.ChannelID,
		ActorUserID:  cctx.Principal.UserID,
		ActorHandle:  cctx.Principal.Handle,
		ActorIP:      s.ClientIPString(r),
		Action:       "channel.ownership_transferred",
		ResourceType: "channel",
		ResourceID:   cctx.ChannelID,
		Status:       "ok",
		RequestID:    GetRequestID(ctx),
		Metadata: map[string]any{
			"target_channel_id": cctx.ChannelID,
			"previous_owner_id": cctx.Principal.UserID,
			"new_owner_id":      targetID,
		},
	})
	return nil
}
