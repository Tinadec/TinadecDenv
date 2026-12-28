package officebridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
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

func (s *Service) handleChannelBridgeOpen(ctx context.Context, nc *nodeConn, p ChannelBridgeOpenPayload) {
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

	dto := ChannelBridgeDto{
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

	stored, err := s.cfg.Store.UpsertChannelBridge(ctx, dto)
	if err != nil {
		return
	}
	dto = stored

	if historyMode == "recent_summary" && strings.TrimSpace(p.RecentSummaryText) != "" {
		seedKey := bridgeID + ":seed"
		_, _ = s.cfg.Store.InsertChannelBridgeMessageIdempotent(ctx, ChannelBridgeMessageDto{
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

	s.publishSSETagged(nc.spaceID, dto.DenvChannelID, dto.BridgeID, "office.channel_bridge_opened", dto)
}

func (s *Service) handleChannelBridgeMessage(ctx context.Context, nc *nodeConn, p ChannelBridgeMessagePayload) {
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

	bridge, err := s.cfg.Store.GetChannelBridge(ctx, bridgeID)
	if err != nil || bridge.SpaceID != nc.spaceID {
		return
	}
	msgID := fmt.Sprintf("bm-%d-%s", now, randomHex(4))
	msg := ChannelBridgeMessageDto{
		ID:              msgID,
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
	inserted, err := s.cfg.Store.InsertChannelBridgeMessageIdempotent(ctx, msg)
	if err != nil || !inserted {
		return
	}

	// Mirror into real Denv IM conversation when the bridged target exists in AppStore,
	// so bridged messages are searchable, persistent, and visible to downstream hooks/connectors.
	s.mirrorBridgeMessageToIM(ctx, nc, bridge, msg)
	s.publishSSETagged(nc.spaceID, bridge.DenvChannelID, msg.ID, "office.channel_bridge_message", msg)
}

func (s *Service) mirrorBridgeMessageToIM(ctx context.Context, nc *nodeConn, bridge ChannelBridgeDto, msg ChannelBridgeMessageDto) {
	if s.cfg.AppStore == nil || bridge.DenvChannelID == "" || strings.HasPrefix(bridge.DenvChannelID, "denv-bridge-") {
		return
	}
	chID, err := s.cfg.Store.LookupSpaceChannelID(ctx, bridge.SpaceID)
	if err != nil || chID == "" {
		return
	}
	if err := s.validateConversationInSpace(ctx, chID, bridge.SpaceID, bridge.DenvChannelID); err != nil {
		return
	}
	payload := map[string]json.RawMessage{}
	if raw, err := json.Marshal(msg.Body); err == nil {
		payload["text"] = raw
	}
	if raw, err := json.Marshal(map[string]any{
		"source":            "office_channel_bridge",
		"bridge_id":         bridge.BridgeID,
		"node_id":           nc.nodeID,
		"author_name":       msg.AuthorName,
		"bridge_message_id": msg.ID,
	}); err == nil {
		payload["office_channel_bridge"] = raw
	}
	var threadRoot *string
	if msg.TopicID != "" {
		t := msg.TopicID
		threadRoot = &t
	}
	dedupSeed := msg.ClientMessageID
	if dedupSeed == "" {
		dedupSeed = msg.ID
	}
	sum := sha256.Sum256([]byte(bridge.BridgeID + "\x00" + dedupSeed))
	clientMsgID := "cbm_" + hex.EncodeToString(sum[:12])
	msgDto, dedup, err := s.cfg.AppStore.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID:             protocol.NewID(protocol.IdPrefixMessage),
		ChannelID:      chID,
		ConversationID: bridge.DenvChannelID,
		SenderKind:     protocol.MessageSenderKindAgent,
		SenderID:       "office_bridge_" + nc.nodeID,
		ClientMsgID:    clientMsgID,
		ThreadRootID:   threadRoot,
		Kind:           protocol.MessageKindText,
		BodyText:       msg.Body,
		PayloadJSON:    payload,
		CreatedAt:      msg.CreatedAt,
	}, nil)
	if err != nil || dedup {
		return
	}
	if s.cfg.Broadcaster != nil {
		cidCopy := chID
		dtoCopy := msgDto
		s.cfg.Broadcaster.BroadcastIMEvent(chID, bridge.DenvChannelID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageCreated,
			ChannelID:      &cidCopy,
			ConversationID: bridge.DenvChannelID,
			Seq:            msgDto.Seq,
			Message:        &dtoCopy,
		})
	}
	if hook := s.getMessagePersistedHook(); hook != nil {
		hook(ctx, msgDto)
	}
}

func (s *Service) handleChannelBridgeTopicSync(_ context.Context, nc *nodeConn, p ChannelBridgeTopicSyncPayload) {
	if strings.TrimSpace(p.BridgeID) == "" || strings.TrimSpace(p.TopicID) == "" {
		return
	}
	s.publishSSETagged(nc.spaceID, p.DenvChannelID, p.TopicID, "office.channel_bridge_topic_sync", p)
}

func (s *Service) handleChannelBridgeClose(ctx context.Context, nc *nodeConn, p ChannelBridgeClosePayload) {
	bridgeID := strings.TrimSpace(p.BridgeID)
	if bridgeID == "" {
		return
	}
	now := s.cfg.Clock()
	bridge, ok, err := s.cfg.Store.CloseChannelBridge(ctx, nc.spaceID, bridgeID, now)
	if err == nil && ok {
		s.publishSSETagged(nc.spaceID, bridge.DenvChannelID, bridgeID, "office.channel_bridge_closed", bridge)
	}
}

func (s *Service) handleCompanionLive2dSync(ctx context.Context, nc *nodeConn, p CompanionLive2dSyncPayload) {
	companionID := strings.TrimSpace(p.CompanionID)
	modelID := strings.TrimSpace(p.ModelID)
	if companionID == "" || modelID == "" {
		return
	}
	now := s.cfg.Clock()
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
	if err := s.cfg.Store.UpsertCompanionLive2dBundle(ctx, dto); err != nil {
		return
	}
	s.publishSSETagged(nc.spaceID, companionID, modelID, "office.companion_live2d_synced", dto)
}

func (s *Service) ListChannelBridges(spaceID string) []ChannelBridgeDto {
	out, err := s.cfg.Store.ListChannelBridges(context.Background(), spaceID)
	if err != nil {
		return []ChannelBridgeDto{}
	}
	return out
}

func (s *Service) ListChannelBridgeMessages(spaceID, bridgeID string) []ChannelBridgeMessageDto {
	out, err := s.cfg.Store.ListChannelBridgeMessages(context.Background(), spaceID, bridgeID)
	if err != nil {
		return nil
	}
	return out
}

func (s *Service) PostChannelBridgeMessageFromDenv(ctx context.Context, spaceID, bridgeID, authorName, body, topicID string) (ChannelBridgeMessageDto, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return ChannelBridgeMessageDto{}, ErrValidation
	}
	author := strings.TrimSpace(authorName)
	if author == "" {
		author = "Denv"
	}
	now := s.cfg.Clock()

	bridge, err := s.cfg.Store.GetChannelBridge(ctx, bridgeID)
	if err != nil || (spaceID != "" && bridge.SpaceID != spaceID) {
		return ChannelBridgeMessageDto{}, ErrConversationAccess
	}
	msg := ChannelBridgeMessageDto{
		ID:            fmt.Sprintf("bm-denv-%d-%s", now, randomHex(4)),
		BridgeID:      bridgeID,
		SpaceID:       bridge.SpaceID,
		DenvChannelID: bridge.DenvChannelID,
		TopicID:       strings.TrimSpace(topicID),
		Source:        "denv",
		AuthorName:    author,
		Body:          body,
		CreatedAt:     now,
	}
	if _, err := s.cfg.Store.InsertChannelBridgeMessageIdempotent(ctx, msg); err != nil {
		return ChannelBridgeMessageDto{}, err
	}

	// Forward live message down the WS tunnel to the owning Office node when online.
	s.connsMu.RLock()
	nc := s.conns[bridge.NodeID]
	s.connsMu.RUnlock()
	if nc != nil {
		if rawPayload, err := json.Marshal(ChannelBridgeMessagePayload{
			BridgeID:            bridgeID,
			SpaceID:             bridge.SpaceID,
			DenvChannelID:       bridge.DenvChannelID,
			LocalConversationID: bridge.LocalConversationID,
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

	s.publishSSETagged(bridge.SpaceID, bridge.DenvChannelID, msg.ID, "office.channel_bridge_message", msg)
	return msg, nil
}

func (s *Service) GetCompanionLive2dBundle(spaceID, companionID string) (CompanionLive2dBundleDto, bool) {
	dto, ok, err := s.cfg.Store.GetCompanionLive2dBundle(context.Background(), spaceID, companionID)
	if err != nil {
		return CompanionLive2dBundleDto{}, false
	}
	return dto, ok
}

func (s *Service) ListCompanionLive2dBundles(spaceID string) []CompanionLive2dBundleDto {
	out, err := s.cfg.Store.ListCompanionLive2dBundles(context.Background(), spaceID)
	if err != nil {
		return []CompanionLive2dBundleDto{}
	}
	return out
}
