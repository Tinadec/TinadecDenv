package officebridge

import (
	"context"
	"net/url"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

const DefaultQueuedDispatchTTLMs = int64(24 * time.Hour / time.Millisecond)

// MessagePersistedHook is fired after OfficeBridge persists a companion reply message
// so downstream services (notify, connectors) can mirror it out to external IMs.
type MessagePersistedHook func(ctx context.Context, msg protocol.MessageDto)

// ApprovalEventHook is fired when an Office node raises an inline diff approval or
// interaction gate so external IM connectors can push interactive approval cards.
type ApprovalEventHook func(ctx context.Context, evt ApprovalNotification)

// ApprovalNotification is a normalized approval event emitted for external IM delivery.
type ApprovalNotification struct {
	Kind           string `json:"kind"` // diff_approval | interaction_gate
	ID             string `json:"id"`
	SpaceID        string `json:"space_id"`
	ChannelID      string `json:"channel_id"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	DispatchID     string `json:"dispatch_id,omitempty"`
	NodeID         string `json:"node_id"`
	CompanionID    string `json:"companion_id,omitempty"`
	Title          string `json:"title"`
	Summary        string `json:"summary,omitempty"`
	RiskLevel      string `json:"risk_level,omitempty"`
	DeepLink       string `json:"deep_link"`
	ExpiresAt      int64  `json:"expires_at"`
}

func (s *Service) SetMessagePersistedHook(fn MessagePersistedHook) {
	s.hookMu.Lock()
	s.msgPersistedHook = fn
	s.hookMu.Unlock()
}

func (s *Service) getMessagePersistedHook() MessagePersistedHook {
	s.hookMu.RLock()
	fn := s.msgPersistedHook
	s.hookMu.RUnlock()
	return fn
}

func (s *Service) SetApprovalEventHook(fn ApprovalEventHook) {
	s.hookMu.Lock()
	s.approvalEventHook = fn
	s.hookMu.Unlock()
}

func (s *Service) getApprovalEventHook() ApprovalEventHook {
	s.hookMu.RLock()
	fn := s.approvalEventHook
	s.hookMu.RUnlock()
	return fn
}

// BuildDeepLink constructs a canonical Denv Web/PWA link pointing at a space conversation/message.
func (s *Service) BuildDeepLink(spaceID, convID, focusID string) string {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	if base == "" {
		base = "https://denv.lincube.top"
	}
	u := base + "/s/" + url.PathEscape(strings.TrimSpace(spaceID))
	if c := strings.TrimSpace(convID); c != "" {
		u += "/c/" + url.PathEscape(c)
	}
	if f := strings.TrimSpace(focusID); f != "" {
		u += "?focus=" + url.QueryEscape(f)
	}
	return u
}

// findFailoverNodeCompanion finds another online, unpaused, unrevoked Office node in the same space
// that has the same companion synced and enabled.
func (s *Service) findFailoverNodeCompanion(ctx context.Context, spaceID, companionID, excludeNodeID string) (NodeRecord, CompanionRecord, bool) {
	siblings, err := s.cfg.Store.ListSiblingCompanions(ctx, spaceID, companionID, excludeNodeID)
	if err != nil || len(siblings) == 0 {
		return NodeRecord{}, CompanionRecord{}, false
	}
	nowMs := s.cfg.Clock()
	for _, sib := range siblings {
		if !s.isNodeOnline(sib.NodeID) {
			continue
		}
		n, nErr := s.cfg.Store.GetNode(ctx, sib.NodeID)
		if nErr != nil || n.Paused || n.RevokedAt > 0 {
			continue
		}
		if n.TokenExpiresAt > 0 && nowMs > n.TokenExpiresAt {
			continue
		}
		if _, ok := s.getNodeConn(n.NodeID); !ok {
			continue
		}
		return n, sib, true
	}
	return NodeRecord{}, CompanionRecord{}, false
}

// DrainQueuedDispatches delivers persisted offline dispatches in FIFO order when a node comes online.
func (s *Service) DrainQueuedDispatches(ctx context.Context, nodeID string) int {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return 0
	}
	nc, ok := s.getNodeConn(nodeID)
	if !ok || !s.isNodeOnline(nodeID) {
		return 0
	}
	node, err := s.cfg.Store.GetNode(ctx, nodeID)
	if err != nil || node.Paused || node.RevokedAt > 0 {
		return 0
	}
	nowMs := s.cfg.Clock()
	if node.TokenExpiresAt > 0 && nowMs > node.TokenExpiresAt {
		return 0
	}

	items, err := s.cfg.Store.ListQueuedDispatchesForNode(ctx, nodeID, 100)
	if err != nil || len(items) == 0 {
		return 0
	}

	drained := 0
	for _, rec := range items {
		if rec.ExpiresAt > 0 && nowMs > rec.ExpiresAt {
			_ = s.cfg.Store.UpdateQueuedDispatchStatus(ctx, rec.DispatchID, "expired", "queue_ttl_expired", rec.Attempts, nowMs)
			s.publishSSETagged(rec.SpaceID, rec.ConversationID, rec.DispatchID, "office.dispatch_expired", map[string]any{
				"dispatch_id":     rec.DispatchID,
				"node_id":         rec.NodeID,
				"companion_id":    rec.CompanionID,
				"conversation_id": rec.ConversationID,
			})
			continue
		}
		comp, cErr := s.cfg.Store.GetCompanion(ctx, nodeID, rec.CompanionID)
		if cErr != nil || comp.Paused || !comp.SyncEnabled {
			_ = s.cfg.Store.UpdateQueuedDispatchStatus(ctx, rec.DispatchID, "failed", "companion_unavailable", rec.Attempts+1, nowMs)
			continue
		}

		s.dispMu.Lock()
		if _, active := s.dispatches[rec.DispatchID]; !active {
			s.dispatches[rec.DispatchID] = &activeDispatch{
				persistent:       false,
				dispatchID:       rec.DispatchID,
				nodeID:           node.NodeID,
				spaceID:          rec.SpaceID,
				channelID:        rec.ChannelID,
				conversationID:   rec.ConversationID,
				conversationKind: rec.ConversationKind,
				topicID:          rec.TopicID,
				companionID:      comp.CompanionID,
				companionName:    comp.Name,
				companionAvatar:  comp.Avatar,
				senderUserID:     rec.SenderUserID,
				createdAt:        nowMs,
			}
		}
		s.dispMu.Unlock()

		sendErr := s.sendFrame(nc, FrameTypeChatDispatch, rec.DispatchID, ChatDispatchPayload{
			DispatchID:       rec.DispatchID,
			SpaceID:          rec.SpaceID,
			ConversationID:   rec.ConversationID,
			ConversationKind: rec.ConversationKind,
			TopicID:          rec.TopicID,
			CompanionID:      comp.CompanionID,
			SenderUserID:     rec.SenderUserID,
			SenderName:       rec.SenderName,
			MessageID:        rec.MessageID,
			Text:             rec.Text,
			History:          rec.History,
		})
		if sendErr != nil {
			s.dispMu.Lock()
			delete(s.dispatches, rec.DispatchID)
			s.dispMu.Unlock()
			_ = s.cfg.Store.UpdateQueuedDispatchStatus(ctx, rec.DispatchID, "queued", sendErr.Error(), rec.Attempts+1, nowMs)
			break
		}
		_ = s.cfg.Store.UpdateQueuedDispatchStatus(ctx, rec.DispatchID, "dispatched", "", rec.Attempts+1, nowMs)
		drained++
		s.publishSSETagged(rec.SpaceID, rec.ConversationID, rec.DispatchID, "office.dispatch_drained", map[string]any{
			"dispatch_id":     rec.DispatchID,
			"node_id":         node.NodeID,
			"companion_id":    comp.CompanionID,
			"conversation_id": rec.ConversationID,
		})
	}
	return drained
}

// ListQueuedDispatches returns pending queued dispatches for a space (used by REST/diagnostics).
func (s *Service) ListQueuedDispatches(ctx context.Context, spaceID string, limit int) ([]QueuedDispatchRecord, error) {
	return s.cfg.Store.ListQueuedDispatchesForSpace(ctx, spaceID, limit)
}
