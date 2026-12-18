package officebridge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type ChannelBridgeOpenPayload struct {
	BridgeID            string `json:"bridge_id"`
	LocalConversationID string `json:"local_conversation_id"`
	SpaceID             string `json:"space_id"`
	DenvChannelID       string `json:"denv_channel_id"`
	DenvChannelName     string `json:"denv_channel_name"`
	HistoryMode         string `json:"history_mode"`
	RecentSummaryText   string `json:"recent_summary_text,omitempty"`
}

type ChannelBridgeMessagePayload struct {
	BridgeID            string `json:"bridge_id"`
	SpaceID             string `json:"space_id"`
	DenvChannelID       string `json:"denv_channel_id"`
	LocalConversationID string `json:"local_conversation_id"`
	TopicID             string `json:"topic_id,omitempty"`
	Body                string `json:"body"`
	AuthorName          string `json:"author_name"`
	ClientMessageID     string `json:"client_message_id,omitempty"`
}

type ChannelBridgeTopicSyncPayload struct {
	BridgeID      string `json:"bridge_id"`
	DenvChannelID string `json:"denv_channel_id"`
	TopicID       string `json:"topic_id"`
	Title         string `json:"title"`
	Archived      bool   `json:"archived"`
}

type ChannelBridgeClosePayload struct {
	BridgeID            string `json:"bridge_id"`
	LocalConversationID string `json:"local_conversation_id"`
	SpaceID             string `json:"space_id"`
	DenvChannelID       string `json:"denv_channel_id"`
}

type CompanionLive2dSyncPayload struct {
	SpaceID          string `json:"space_id"`
	CompanionID      string `json:"companion_id"`
	ModelID          string `json:"model_id"`
	SyncModelBundle  bool   `json:"sync_model_bundle"`
	GatewayAssetBase string `json:"gateway_asset_base,omitempty"`
	ThumbnailDataURL string `json:"thumbnail_data_url,omitempty"`
}

type ChannelBridgeDto struct {
	BridgeID            string `json:"bridge_id"`
	SpaceID             string `json:"space_id"`
	NodeID              string `json:"node_id"`
	LocalConversationID string `json:"local_conversation_id"`
	DenvChannelID       string `json:"denv_channel_id"`
	DenvChannelName     string `json:"denv_channel_name"`
	HistoryMode         string `json:"history_mode"`
	Status              string `json:"status"`
	CreatedAt           int64  `json:"created_at"`
	UpdatedAt           int64  `json:"updated_at"`
}

type ChannelBridgeMessageDto struct {
	ID              string `json:"id"`
	BridgeID        string `json:"bridge_id"`
	SpaceID         string `json:"space_id"`
	DenvChannelID   string `json:"denv_channel_id"`
	TopicID         string `json:"topic_id,omitempty"`
	Source          string `json:"source"`
	AuthorName      string `json:"author_name"`
	Body            string `json:"body"`
	ClientMessageID string `json:"client_message_id,omitempty"`
	CreatedAt       int64  `json:"created_at"`
}

type CompanionLive2dBundleDto struct {
	SpaceID          string `json:"space_id"`
	NodeID           string `json:"node_id"`
	CompanionID      string `json:"companion_id"`
	ModelID          string `json:"model_id"`
	SyncModelBundle  bool   `json:"sync_model_bundle"`
	GatewayAssetBase string `json:"gateway_asset_base,omitempty"`
	ThumbnailDataURL string `json:"thumbnail_data_url,omitempty"`
	UpdatedAt        int64  `json:"updated_at"`
}

func (s *Service) handleChannelBridgeOpen(_ context.Context, nc *nodeConn, p ChannelBridgeOpenPayload) {
	bridgeID := strings.TrimSpace(p.BridgeID)
	if bridgeID == "" {
		return
	}
	now := s.cfg.Clock()
	chID := strings.TrimSpace(p.DenvChannelID)
	if chID == "" {
		chID = "denv-bridge-" + bridgeID
	}
	chName := strings.TrimSpace(p.DenvChannelName)
	if chName == "" {
		chName = "partner-group"
	}
	historyMode := strings.TrimSpace(p.HistoryMode)
	if historyMode != "recent_summary" {
		historyMode = "from_now"
	}

	dto := &ChannelBridgeDto{
		BridgeID:            bridgeID,
		SpaceID:             nc.spaceID,
		NodeID:              nc.nodeID,
		LocalConversationID: strings.TrimSpace(p.LocalConversationID),
		DenvChannelID:       chID,
		DenvChannelName:     chName,
		HistoryMode:         historyMode,
		Status:              "live",
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	s.bridgeMu.Lock()
	if existing, ok := s.channelBridges[bridgeID]; ok {
		dto.CreatedAt = existing.CreatedAt
	}
	s.channelBridges[bridgeID] = dto
	if historyMode == "recent_summary" && strings.TrimSpace(p.RecentSummaryText) != "" {
		seedKey := bridgeID + ":seed"
		if _, seen := s.seenBridgeClientMsgIDs[seedKey]; !seen {
			s.seenBridgeClientMsgIDs[seedKey] = struct{}{}
			s.channelBridgeMessages[bridgeID] = append(s.channelBridgeMessages[bridgeID], ChannelBridgeMessageDto{
				ID:              fmt.Sprintf("bm-seed-%d", now),
				BridgeID:        bridgeID,
				SpaceID:         nc.spaceID,
				DenvChannelID:   chID,
				Source:          "office_summary",
				AuthorName:      "Office Summary",
				Body:            strings.TrimSpace(p.RecentSummaryText),
				ClientMessageID: seedKey,
				CreatedAt:       now,
			})
		}
	}
	s.bridgeMu.Unlock()

	if rawPayload, err := json.Marshal(map[string]any{
		"bridge_id":       dto.BridgeID,
		"denv_channel_id": dto.DenvChannelID,
		"space_id":        dto.SpaceID,
		"status":          dto.Status,
	}); err == nil {
		if frame, err2 := json.Marshal(WireEnvelope{
			Type:    FrameTypeChannelBridgeOpened,
			ID:      dto.BridgeID,
			TS:      now,
			Payload: rawPayload,
		}); err2 == nil {
			nc.enqueue(frame)
		}
	}

	s.publishSSETagged(nc.spaceID, dto.DenvChannelID, dto.BridgeID, "office.channel_bridge_opened", *dto)
}

func (s *Service) handleChannelBridgeMessage(_ context.Context, nc *nodeConn, p ChannelBridgeMessagePayload) {
	bridgeID := strings.TrimSpace(p.BridgeID)
	body := strings.TrimSpace(p.Body)
	if bridgeID == "" || body == "" {
		return
	}
	now := s.cfg.Clock()
	clientID := strings.TrimSpace(p.ClientMessageID)
	author := strings.TrimSpace(p.AuthorName)
	if author == "" {
		author = "Office"
	}

	s.bridgeMu.Lock()
	bridge, ok := s.channelBridges[bridgeID]
	if !ok || bridge.SpaceID != nc.spaceID {
		s.bridgeMu.Unlock()
		return
	}
	if clientID != "" {
		dedupKey := bridgeID + ":" + clientID
		if _, seen := s.seenBridgeClientMsgIDs[dedupKey]; seen {
			s.bridgeMu.Unlock()
			return
		}
		s.seenBridgeClientMsgIDs[dedupKey] = struct{}{}
	}
	msg := ChannelBridgeMessageDto{
		ID:              fmt.Sprintf("bm-%d-%d", now, len(s.channelBridgeMessages[bridgeID])+1),
		BridgeID:        bridgeID,
		SpaceID:         nc.spaceID,
		DenvChannelID:   bridge.DenvChannelID,
		TopicID:         strings.TrimSpace(p.TopicID),
		Source:          "office",
		AuthorName:      author,
		Body:            body,
		ClientMessageID: clientID,
		CreatedAt:       now,
	}
	s.channelBridgeMessages[bridgeID] = append(s.channelBridgeMessages[bridgeID], msg)
	bridge.UpdatedAt = now
	s.bridgeMu.Unlock()

	s.publishSSETagged(nc.spaceID, bridge.DenvChannelID, msg.ID, "office.channel_bridge_message", msg)
}

func (s *Service) handleChannelBridgeTopicSync(_ context.Context, nc *nodeConn, p ChannelBridgeTopicSyncPayload) {
	if strings.TrimSpace(p.BridgeID) == "" || strings.TrimSpace(p.TopicID) == "" {
		return
	}
	s.publishSSETagged(nc.spaceID, p.DenvChannelID, p.TopicID, "office.channel_bridge_topic_sync", p)
}

func (s *Service) handleChannelBridgeClose(_ context.Context, nc *nodeConn, p ChannelBridgeClosePayload) {
	bridgeID := strings.TrimSpace(p.BridgeID)
	if bridgeID == "" {
		return
	}
	now := s.cfg.Clock()
	s.bridgeMu.Lock()
	bridge, ok := s.channelBridges[bridgeID]
	if ok && bridge.SpaceID == nc.spaceID {
		bridge.Status = "closed"
		bridge.UpdatedAt = now
	}
	s.bridgeMu.Unlock()
	if ok && bridge.SpaceID == nc.spaceID {
		s.publishSSETagged(nc.spaceID, bridge.DenvChannelID, bridgeID, "office.channel_bridge_closed", *bridge)
	}
}

func (s *Service) handleCompanionLive2dSync(_ context.Context, nc *nodeConn, p CompanionLive2dSyncPayload) {
	companionID := strings.TrimSpace(p.CompanionID)
	modelID := strings.TrimSpace(p.ModelID)
	if companionID == "" || modelID == "" {
		return
	}
	now := s.cfg.Clock()
	key := nc.spaceID + ":" + companionID
	dto := CompanionLive2dBundleDto{
		SpaceID:          nc.spaceID,
		NodeID:           nc.nodeID,
		CompanionID:      companionID,
		ModelID:          modelID,
		SyncModelBundle:  p.SyncModelBundle,
		GatewayAssetBase: strings.TrimSpace(p.GatewayAssetBase),
		ThumbnailDataURL: strings.TrimSpace(p.ThumbnailDataURL),
		UpdatedAt:        now,
	}
	s.bridgeMu.Lock()
	s.companionLive2dBundles[key] = dto
	s.bridgeMu.Unlock()

	s.publishSSETagged(nc.spaceID, companionID, modelID, "office.companion_live2d_synced", dto)
}

func (s *Service) ListChannelBridges(spaceID string) []ChannelBridgeDto {
	s.bridgeMu.RLock()
	defer s.bridgeMu.RUnlock()
	out := make([]ChannelBridgeDto, 0)
	for _, b := range s.channelBridges {
		if spaceID == "" || b.SpaceID == spaceID {
			out = append(out, *b)
		}
	}
	return out
}

func (s *Service) ListChannelBridgeMessages(spaceID, bridgeID string) []ChannelBridgeMessageDto {
	s.bridgeMu.RLock()
	defer s.bridgeMu.RUnlock()
	b, ok := s.channelBridges[bridgeID]
	if !ok || (spaceID != "" && b.SpaceID != spaceID) {
		return nil
	}
	src := s.channelBridgeMessages[bridgeID]
	out := make([]ChannelBridgeMessageDto, len(src))
	copy(out, src)
	return out
}

func (s *Service) PostChannelBridgeMessageFromDenv(_ context.Context, spaceID, bridgeID, authorName, body, topicID string) (ChannelBridgeMessageDto, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return ChannelBridgeMessageDto{}, ErrValidation
	}
	author := strings.TrimSpace(authorName)
	if author == "" {
		author = "Denv"
	}
	now := s.cfg.Clock()

	s.bridgeMu.Lock()
	bridge, ok := s.channelBridges[bridgeID]
	if !ok || (spaceID != "" && bridge.SpaceID != spaceID) {
		s.bridgeMu.Unlock()
		return ChannelBridgeMessageDto{}, ErrConversationAccess
	}
	msg := ChannelBridgeMessageDto{
		ID:            fmt.Sprintf("bm-denv-%d-%d", now, len(s.channelBridgeMessages[bridgeID])+1),
		BridgeID:      bridgeID,
		SpaceID:       bridge.SpaceID,
		DenvChannelID: bridge.DenvChannelID,
		TopicID:       strings.TrimSpace(topicID),
		Source:        "denv",
		AuthorName:    author,
		Body:          body,
		CreatedAt:     now,
	}
	s.channelBridgeMessages[bridgeID] = append(s.channelBridgeMessages[bridgeID], msg)
	bridge.UpdatedAt = now
	targetNodeID := bridge.NodeID
	localConvID := bridge.LocalConversationID
	denvChannelID := bridge.DenvChannelID
	s.bridgeMu.Unlock()

	// Forward live message down the WS tunnel to the owning Office node when online.
	s.connsMu.RLock()
	nc := s.conns[targetNodeID]
	s.connsMu.RUnlock()
	if nc != nil {
		if rawPayload, err := json.Marshal(ChannelBridgeMessagePayload{
			BridgeID:            bridgeID,
			SpaceID:             bridge.SpaceID,
			DenvChannelID:       denvChannelID,
			LocalConversationID: localConvID,
			TopicID:             msg.TopicID,
			Body:                msg.Body,
			AuthorName:          msg.AuthorName,
			ClientMessageID:     msg.ID,
		}); err == nil {
			if frame, err2 := json.Marshal(WireEnvelope{
				Type:    FrameTypeChannelBridgeMessage,
				ID:      msg.ID,
				TS:      now,
				Payload: rawPayload,
			}); err2 == nil {
				nc.enqueue(frame)
			}
		}
	}

	s.publishSSETagged(bridge.SpaceID, denvChannelID, msg.ID, "office.channel_bridge_message", msg)
	return msg, nil
}

func (s *Service) GetCompanionLive2dBundle(spaceID, companionID string) (CompanionLive2dBundleDto, bool) {
	s.bridgeMu.RLock()
	defer s.bridgeMu.RUnlock()
	dto, ok := s.companionLive2dBundles[spaceID+":"+companionID]
	return dto, ok
}

func (s *Service) ListCompanionLive2dBundles(spaceID string) []CompanionLive2dBundleDto {
	s.bridgeMu.RLock()
	defer s.bridgeMu.RUnlock()
	out := make([]CompanionLive2dBundleDto, 0)
	for _, dto := range s.companionLive2dBundles {
		if spaceID == "" || dto.SpaceID == spaceID {
			out = append(out, dto)
		}
	}
	return out
}
