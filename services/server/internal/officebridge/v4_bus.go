package officebridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/netbridge"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// Trust-First permission mode constants (Doc 01).
const (
	PermissionModeAutoApprove = "auto_approve"
	PermissionModeLowFriction = "default_low_friction"
	PermissionModeOptInStrict = "opt_in_strict"
	DefaultGateTTLMs          = int64(15 * 60 * 1000)
	MaxGateTTLMs              = int64(24 * 60 * 60 * 1000)
)

// ResolveTrustFirstPermissionMode implements Doc 01 Trust-First defaults:
//   - Guests ALWAYS receive ErrGuestAccessDenied (non-overridable zero-visibility).
//   - Authenticated owners & trusted channel members default to low-friction auto_approve
//     unless they explicitly opt into strict approval ("opt_in_strict" / "strict" / "ask").
func ResolveTrustFirstPermissionMode(requested string, isGuest bool) (string, error) {
	if isGuest {
		return "", ErrGuestAccessDenied
	}
	req := strings.ToLower(strings.TrimSpace(requested))
	switch req {
	case "", PermissionModeAutoApprove, PermissionModeLowFriction, "full_access", "full-access":
		return PermissionModeAutoApprove, nil
	case PermissionModeOptInStrict, "strict", "ask", "approve_each":
		return PermissionModeOptInStrict, nil
	default:
		return PermissionModeAutoApprove, nil
	}
}

// ValidatePayloadWorkspacePaths enforces non-overridable path traversal checks on any
// path-bearing fields inside an interaction gate or remote tool argument payload.
func ValidatePayloadWorkspacePaths(payload map[string]json.RawMessage) error {
	if len(payload) == 0 {
		return nil
	}
	pathKeys := []string{"file_path", "path", "target_path", "workspace_path", "relative_path", "dest_path", "source_path"}
	for _, k := range pathKeys {
		raw, ok := payload[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var val string
		if err := json.Unmarshal(raw, &val); err != nil {
			continue
		}
		if strings.TrimSpace(val) == "" {
			continue
		}
		if _, err := NormalizeSafeWorkspacePath(val); err != nil {
			return err
		}
	}
	return nil
}

type activeWorkSession struct {
	leaseExpiresAt  int64
	conn            *nodeConn
	dispatchID      string
	threadID        string
	spaceID         string
	channelID       string
	conversationID  string
	nodeID          string
	officeSessionID string
	accumulated     strings.Builder
	artifacts       []protocol.SessionArtifactPayload
}

// WorkSessionHooks connects Unified Node Bus session/node events to the Work Center closure loops (Doc 08).
type WorkSessionHooks struct {
	OnNodeOnline      func(ctx context.Context, channelID, spaceID, nodeID string)
	OnSessionArtifact func(ctx context.Context, channelID, spaceID, threadID, dispatchID string, artifact protocol.SessionArtifactPayload)
	OnSessionFailed   func(ctx context.Context, channelID, threadID, dispatchID, reason string)
	OnSessionComplete func(ctx context.Context, channelID, spaceID, threadID, dispatchID, summary string, artifacts []protocol.SessionArtifactPayload)
}

func (s *Service) SetWorkSessionHooks(h WorkSessionHooks) {
	s.workSessMu.Lock()
	s.workHooks = h
	s.workSessMu.Unlock()
}

func (s *Service) getWorkSessionHooks() WorkSessionHooks {
	s.workSessMu.Lock()
	h := s.workHooks
	s.workSessMu.Unlock()
	return h
}

// SetP2PBroker wires or replaces the netbridge P2pSignalingBroker used for p2p.offer/answer/ice.
func (s *Service) SetP2PBroker(broker *netbridge.P2pSignalingBroker) {
	s.hookMu.Lock()
	s.p2pBroker = broker
	s.hookMu.Unlock()
}

func (s *Service) getP2PBroker() *netbridge.P2pSignalingBroker {
	s.hookMu.RLock()
	b := s.p2pBroker
	s.hookMu.RUnlock()
	return b
}

// --- 1. node.manifest_sync & Space Catalog ---

func (s *Service) handleNodeManifestSync(ctx context.Context, nc *nodeConn, p protocol.NodeManifestSyncPayload) {
	nowMs := s.cfg.Clock()
	node, err := s.cfg.Store.GetNode(ctx, nc.nodeID)
	if err != nil {
		return
	}

	ring := string(p.Ring)
	if !p.Ring.Valid() {
		ring = string(protocol.NodeRingOffice)
	}
	probeJSON := "{}"
	if p.Probe != nil {
		if b, mErr := json.Marshal(p.Probe); mErr == nil {
			probeJSON = string(b)
		}
	}
	toolsHand := p.ToolsHand
	if toolsHand == nil {
		toolsHand = []string{}
	}

	_ = s.cfg.Store.UpdateNodeManifestMeta(ctx, nc.nodeID, ring, probeJSON, p.ProviderProxy, toolsHand, nowMs)
	_ = s.cfg.Store.SyncNodeWorkspaces(ctx, nc.nodeID, node.SpaceID, p.Full, p.Workspaces, nowMs)
	_ = s.cfg.Store.SyncNodeModes(ctx, nc.nodeID, node.SpaceID, p.Full, p.Modes, nowMs)
	_ = s.cfg.Store.SyncNodeExternalAgents(ctx, nc.nodeID, node.SpaceID, p.Full, p.ExternalAgents, nowMs)

	// Backward-compatible companion sync alongside unified manifest_sync.
	if p.Companions != nil || p.Full {
		compRecords := make([]CompanionRecord, 0, len(p.Companions))
		for _, item := range p.Companions {
			avatar := ""
			if item.Avatar != nil {
				avatar = strings.TrimSpace(*item.Avatar)
			}
			roleSummary := ""
			if item.RoleSummary != nil {
				roleSummary = strings.TrimSpace(*item.RoleSummary)
			}
			recMode := "auto_notify"
			if item.RecruitmentMode != nil && strings.TrimSpace(*item.RecruitmentMode) != "" {
				recMode = strings.TrimSpace(*item.RecruitmentMode)
			}
			compRecords = append(compRecords, CompanionRecord{
				CompanionID:     strings.TrimSpace(item.CompanionID),
				NodeID:          nc.nodeID,
				SpaceID:         node.SpaceID,
				Name:            strings.TrimSpace(item.Name),
				Avatar:          avatar,
				RoleSummary:     roleSummary,
				Capabilities:    item.Capabilities,
				Online:          item.Online && item.SyncEnabled && !node.Paused,
				Paused:          item.Paused,
				RecruitmentMode: recMode,
				SyncEnabled:     item.SyncEnabled,
				UpdatedAt:       nowMs,
			})
		}
		_ = s.cfg.Store.SyncCompanions(ctx, nc.nodeID, node.SpaceID, p.Full, compRecords, nowMs)
	}

	s.publishSSE(node.SpaceID, "office.manifest_sync", map[string]any{
		"node_id":         nc.nodeID,
		"space_id":        node.SpaceID,
		"ring":            ring,
		"provider_proxy":  p.ProviderProxy,
		"tools_hand":      toolsHand,
		"workspaces":      len(p.Workspaces),
		"modes":           len(p.Modes),
		"external_agents": len(p.ExternalAgents),
		"companions":      len(p.Companions),
	})

	go s.DrainQueuedDispatches(context.Background(), nc.nodeID)
	if hooks := s.getWorkSessionHooks(); hooks.OnNodeOnline != nil {
		if chID, err := s.cfg.Store.LookupSpaceChannelID(ctx, node.SpaceID); err == nil && chID != "" {
			hooks.OnNodeOnline(ctx, chID, node.SpaceID, nc.nodeID)
		}
	}
}

// GetSpaceCatalog returns all nodes, companions, workspaces, modes, and external agents for a space.
// Guests are strictly denied (zero-visibility invariant).
func (s *Service) GetSpaceCatalog(ctx context.Context, channelID, spaceID string, isGuest bool) (protocol.SpaceCatalogResponse, error) {
	if isGuest {
		return protocol.SpaceCatalogResponse{}, ErrGuestAccessDenied
	}
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		spaceID = strings.TrimSpace(channelID)
	}
	if spaceID == "" {
		return protocol.SpaceCatalogResponse{}, ErrValidation
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID); err != nil {
			return protocol.SpaceCatalogResponse{}, err
		}
	}

	nodes, err := s.cfg.Store.ListNodes(ctx, spaceID)
	if err != nil {
		return protocol.SpaceCatalogResponse{}, err
	}
	nodeOnline := make(map[string]bool, len(nodes))
	catalogNodes := make([]protocol.NodeCatalogNodeDto, 0, len(nodes))
	for _, n := range nodes {
		online := s.isNodeOnline(n.NodeID) && !n.Paused && n.RevokedAt == 0
		nodeOnline[n.NodeID] = online
		var probe *protocol.NodeProbeDto
		if strings.TrimSpace(n.ProbeJSON) != "" && strings.TrimSpace(n.ProbeJSON) != "{}" {
			var parsed protocol.NodeProbeDto
			if json.Unmarshal([]byte(n.ProbeJSON), &parsed) == nil {
				probe = &parsed
			}
		}
		var ver *string
		if n.Version != "" {
			v := n.Version
			ver = &v
		}
		ring := protocol.NodeRing(n.Ring)
		if !ring.Valid() {
			ring = protocol.NodeRingOffice
		}
		th := n.ToolsHand
		if th == nil {
			th = []string{}
		}
		catalogNodes = append(catalogNodes, protocol.NodeCatalogNodeDto{
			NodeID:               n.NodeID,
			NodeName:             n.NodeName,
			SpaceID:              n.SpaceID,
			Ring:                 ring,
			Online:               online,
			Paused:               n.Paused,
			ProviderProxyEnabled: n.ProviderProxyEnabled,
			Probe:                probe,
			ToolsHand:            th,
			Version:              ver,
			LastSeenAt:           n.LastSeenAt,
		})
	}

	comps, err := s.cfg.Store.ListCompanions(ctx, spaceID, "", false)
	if err != nil {
		return protocol.SpaceCatalogResponse{}, err
	}
	catalogComps := make([]protocol.NodeCompanionSummaryDto, 0, len(comps))
	for _, c := range comps {
		sp := c.SpaceID
		var av, rs, rm *string
		if c.Avatar != "" {
			v := c.Avatar
			av = &v
		}
		if c.RoleSummary != "" {
			v := c.RoleSummary
			rs = &v
		}
		if c.RecruitmentMode != "" {
			v := c.RecruitmentMode
			rm = &v
		}
		caps := c.Capabilities
		if caps == nil {
			caps = []string{}
		}
		catalogComps = append(catalogComps, protocol.NodeCompanionSummaryDto{
			CompanionID:     c.CompanionID,
			NodeID:          c.NodeID,
			SpaceID:         &sp,
			Name:            c.Name,
			Avatar:          av,
			RoleSummary:     rs,
			Capabilities:    caps,
			Online:          nodeOnline[c.NodeID] && c.Online && c.SyncEnabled && !c.Paused,
			Paused:          c.Paused,
			RecruitmentMode: rm,
			SyncEnabled:     c.SyncEnabled,
			UpdatedAt:       c.UpdatedAt,
		})
	}

	workspaces, err := s.cfg.Store.ListNodeWorkspaces(ctx, spaceID, "")
	if err != nil {
		return protocol.SpaceCatalogResponse{}, err
	}
	modes, err := s.cfg.Store.ListNodeModes(ctx, spaceID, "")
	if err != nil {
		return protocol.SpaceCatalogResponse{}, err
	}
	extAgents, err := s.cfg.Store.ListNodeExternalAgents(ctx, spaceID, "")
	if err != nil {
		return protocol.SpaceCatalogResponse{}, err
	}

	return protocol.SpaceCatalogResponse{
		SpaceID:        spaceID,
		Nodes:          catalogNodes,
		Companions:     catalogComps,
		Workspaces:     workspaces,
		Modes:          modes,
		ExternalAgents: extAgents,
	}, nil
}

// --- 2. Collapsible & Archivable Work Threads + session.dispatch/steer/cancel/archive ---

func (s *Service) resolveConversationSpaceID(ctx context.Context, channelID, convID string) (string, error) {
	channelID = strings.TrimSpace(channelID)
	convID = strings.TrimSpace(convID)
	if channelID == "" || convID == "" {
		return "", ErrConversationAccess
	}
	// Resolve space_id from conversations table if present; fallback to channelID (default space).
	var convChannelID, convSpaceID string
	err := s.cfg.Store.db.QueryRowContext(ctx, s.cfg.Store.q(`SELECT channel_id, COALESCE(space_id, '') FROM conversations WHERE id = ?`), convID).Scan(&convChannelID, &convSpaceID)
	if err != nil && isMissingColumnError(err) {
		err = s.cfg.Store.db.QueryRowContext(ctx, s.cfg.Store.q(`SELECT channel_id FROM conversations WHERE id = ?`), convID).Scan(&convChannelID)
		convSpaceID = ""
	}
	if err != nil {
		if isMissingTableError(err) {
			return channelID, nil
		}
		return "", ErrConversationAccess
	}
	if convChannelID != channelID {
		return "", ErrConversationAccess
	}
	if strings.TrimSpace(convSpaceID) != "" {
		return strings.TrimSpace(convSpaceID), nil
	}
	return channelID, nil
}

func (s *Service) ListWorkThreads(ctx context.Context, channelID, convID string, archivedFilter *bool, isGuest bool) (protocol.WorkThreadsListResponse, error) {
	if isGuest {
		return protocol.WorkThreadsListResponse{}, ErrGuestAccessDenied
	}
	spaceID, err := s.resolveConversationSpaceID(ctx, channelID, convID)
	if err != nil {
		return protocol.WorkThreadsListResponse{}, err
	}
	if err := s.validateConversationInSpace(ctx, channelID, spaceID, convID); err != nil {
		return protocol.WorkThreadsListResponse{}, err
	}
	recs, err := s.cfg.Store.ListWorkThreads(ctx, convID, archivedFilter)
	if err != nil {
		return protocol.WorkThreadsListResponse{}, err
	}
	items := make([]protocol.WorkThreadDto, 0, len(recs))
	for _, r := range recs {
		items = append(items, r.ToDto())
	}
	return protocol.WorkThreadsListResponse{Items: items}, nil
}

// Only the user who paired this node can use its owner preset. The sender
// cannot select a role through a work item or a forwarded tool payload.
func dispatchCallerRole(node NodeRecord, actorUserID string) *string {
	role := "member"
	if node.OwnerUserID != "" && node.OwnerUserID == strings.TrimSpace(actorUserID) {
		role = "owner"
	}
	return &role
}

func (s *Service) CreateWorkThreadAndDispatch(ctx context.Context, channelID, convID, actorUserID string, isGuest bool, req protocol.CreateWorkThreadRequest) (protocol.CreateWorkThreadResponse, error) {
	if isGuest {
		return protocol.CreateWorkThreadResponse{}, ErrGuestAccessDenied
	}
	return s.DispatchWorkThreadSession(ctx, channelID, convID, actorUserID, "", req, nil)
}

// A run uses one normalized executor configuration for storage, delivery and SSE.
// A new selector replaces the old pair; an omitted selector resumes it unchanged.
func (rec *WorkThreadRecord) configureRun(req protocol.CreateWorkThreadRequest) error {
	kind := protocol.SessionExecutorKind(rec.ExecutorKind)
	if kind == "" {
		kind = protocol.SessionExecutorKindTinadecMode
	}
	if req.ExecutorKind != nil {
		kind = *req.ExecutorKind
	}
	if !kind.Valid() {
		return NewBridgeError(http.StatusBadRequest, "validation_error", "invalid executor_kind")
	}
	rec.ExecutorKind = string(kind)
	if req.ActorCompanionID != nil {
		rec.ActorCompanionID = derefStrPtr(req.ActorCompanionID)
	}
	if kind == protocol.SessionExecutorKindExternalCli {
		rec.ModeVersionID, rec.ModeSlug = "", ""
		if req.ExternalAgentID != nil {
			rec.ExternalAgentID = derefStrPtr(req.ExternalAgentID)
		}
		if rec.ExternalAgentID == "" {
			return NewBridgeError(http.StatusBadRequest, "validation_error", "external_agent_id is required when executor_kind is external_cli")
		}
	} else {
		rec.ExternalAgentID = ""
		version, slug := derefStrPtr(req.ModeVersionID), derefStrPtr(req.ModeSlug)
		if version != "" || slug != "" {
			rec.ModeVersionID, rec.ModeSlug = version, slug
		}
	}
	return nil
}

// DispatchWorkThreadSession creates or resumes a thread. Queued runs bind their
// dispatch ID before the worker can answer, including a synchronous completion.
func (s *Service) DispatchWorkThreadSession(ctx context.Context, channelID, convID, actorUserID, existingThreadID string, req protocol.CreateWorkThreadRequest, beforeSend func(threadID, dispatchID string) error) (protocol.CreateWorkThreadResponse, error) {
	var empty protocol.CreateWorkThreadResponse
	text := strings.TrimSpace(req.Text)
	perm, err := ResolveTrustFirstPermissionMode(derefStrPtr(req.PermissionMode), false)
	if err != nil {
		return empty, err
	}
	tid := strings.TrimSpace(existingThreadID)
	convID = strings.TrimSpace(convID)
	nodeID, projectID := strings.TrimSpace(req.NodeID), strings.TrimSpace(req.ProjectID)
	var rec WorkThreadRecord
	if tid != "" {
		rec, err = s.cfg.Store.GetWorkThread(ctx, tid)
		if err != nil {
			return empty, err
		}
		if convID != "" && convID != rec.ParentConversationID {
			return empty, ErrWorkThreadNotFound
		}
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, rec.SpaceID); err != nil {
			return empty, err
		}
		if (nodeID != "" && nodeID != rec.NodeID) || (projectID != "" && projectID != rec.ProjectID) {
			return empty, ErrValidation
		}
		nodeID, projectID, convID = rec.NodeID, rec.ProjectID, rec.ParentConversationID
	}
	if nodeID == "" || projectID == "" || text == "" {
		return empty, NewBridgeError(http.StatusBadRequest, "validation_error", "node_id, project_id, and text are required")
	}
	if strings.Contains(projectID, "..") || strings.ContainsAny(projectID, `/\`) {
		return empty, ErrInvalidFilePath
	}
	if err := rec.configureRun(req); err != nil {
		return empty, err
	}
	node, err := s.cfg.Store.GetNode(ctx, nodeID)
	if err != nil {
		return empty, err
	}
	if tid == "" {
		spaceID, err := s.resolveConversationSpaceID(ctx, channelID, convID)
		if err != nil {
			return empty, err
		}
		if err := s.validateConversationInSpace(ctx, channelID, spaceID, convID); err != nil {
			return empty, err
		}
		if node.SpaceID != spaceID && s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, node.SpaceID) != nil {
			return empty, ErrForbidden
		}
		rec.ThreadID = protocol.NewID(protocol.IdPrefixWorkThread)
		rec.NodeID, rec.ProjectID, rec.SpaceID = nodeID, projectID, node.SpaceID
		rec.ParentConversationID, rec.RootMessageID = convID, derefStrPtr(req.RootMessageID)
		rec.CreatedByUserID = strings.TrimSpace(actorUserID)
		rec.Title = derefStrPtr(req.Title)
		if rec.Title == "" {
			rec.Title, _ = SanitizePlainTextBounded(text, 80, 1)
			if rec.Title == "" {
				rec.Title = "Work Session"
			}
		}
	} else if node.SpaceID != rec.SpaceID {
		return empty, ErrForbidden
	}
	if node.RevokedAt > 0 {
		return empty, ErrNodeRevoked
	}
	if node.Paused {
		return empty, ErrNodePaused
	}
	nc, online := s.getNodeConn(nodeID)
	if !online || nc == nil {
		return empty, ErrNodeOffline
	}
	if tid != "" && !rec.Archived {
		if err := s.reconcileWorkRun(ctx, &rec); err != nil {
			return empty, err
		}
	}
	previousUpdate := rec.UpdatedAt
	rec.Status, rec.UpdatedAt = string(protocol.WorkThreadStatusRunning), s.cfg.Clock()
	dispatchID := "wdisp_" + randomHex(12)
	rec.runID, rec.runLeaseExpiresAt = dispatchID, rec.UpdatedAt+workRunLeaseMs
	event := "office.work_thread_started"
	if tid == "" {
		event = "office.work_thread_created"
		rec.CreatedAt = rec.UpdatedAt
		err = s.cfg.Store.CreateWorkThread(ctx, rec)
	} else {
		err = s.cfg.Store.beginWorkThreadRun(ctx, rec, previousUpdate)
	}
	if err != nil {
		return empty, err
	}
	dto := rec.ToDto()
	binding := nodeID + ":" + projectID + ":" + rec.ThreadID
	payload := protocol.SessionDispatchPayload{
		DispatchID: dispatchID, BindingKey: &binding, ThreadID: rec.ThreadID,
		ConversationID: convID, ProjectID: projectID, OfficeSessionID: dto.OfficeSessionID,
		ExecutorKind: *dto.ExecutorKind, ModeVersionID: dto.ModeVersionID, ModeSlug: dto.ModeSlug,
		ExternalAgentID: dto.ExternalAgentID, ActorCompanionID: dto.ActorCompanionID,
		CallerRole: dispatchCallerRole(node, actorUserID), PermissionMode: perm,
		Text: text, Attachments: req.Attachments,
	}
	if beforeSend != nil {
		err = beforeSend(rec.ThreadID, dispatchID)
	}
	if err == nil {
		s.workSessMu.Lock()
		ws := &activeWorkSession{
			conn: nc, dispatchID: dispatchID, threadID: rec.ThreadID, spaceID: node.SpaceID,
			channelID: channelID, conversationID: convID, nodeID: nodeID, officeSessionID: rec.OfficeSessionID,
			leaseExpiresAt: rec.runLeaseExpiresAt,
		}
		// The connection or our reservation may have changed during beforeSend.
		if err = s.renewWorkSessionLocked(ctx, ws, s.cfg.Clock()); err == nil {
			err = s.sendFrame(nc, FrameTypeSessionDispatch, dispatchID, payload)
			if err == nil {
				s.workSessions[dispatchID] = ws
			}
		}
		s.workSessMu.Unlock()
	}
	if err != nil {
		if persistErr := s.cfg.Store.finishWorkRun(context.WithoutCancel(ctx), rec.ThreadID, dispatchID, protocol.WorkThreadStatusFailed, "", s.cfg.Clock(), false); persistErr != nil {
			return empty, fmt.Errorf("dispatch: %w; persist failure: %w", err, persistErr)
		}
		return empty, err
	}
	s.publishSSETagged(node.SpaceID, convID, dispatchID, event, map[string]any{"thread": dto, "dispatch_id": dispatchID})
	return protocol.CreateWorkThreadResponse{Thread: dto, DispatchID: dispatchID}, nil
}

func (s *Service) ArchiveWorkThread(
	ctx context.Context,
	channelID, convID, threadID, actorUserID string,
	isGuest bool,
	archived bool,
) (protocol.ArchiveWorkThreadResponse, error) {
	if isGuest {
		return protocol.ArchiveWorkThreadResponse{}, ErrGuestAccessDenied
	}
	thread, err := s.cfg.Store.GetWorkThread(ctx, threadID)
	if err != nil {
		return protocol.ArchiveWorkThreadResponse{}, err
	}
	if convID != "" && thread.ParentConversationID != strings.TrimSpace(convID) {
		return protocol.ArchiveWorkThreadResponse{}, ErrWorkThreadNotFound
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, thread.SpaceID); err != nil {
			return protocol.ArchiveWorkThreadResponse{}, err
		}
	}
	nowMs := s.cfg.Clock()
	updated, err := s.cfg.Store.SetWorkThreadArchived(ctx, threadID, archived, nowMs)
	if err != nil {
		return protocol.ArchiveWorkThreadResponse{}, err
	}
	if nc, online := s.getNodeConn(updated.NodeID); online {
		_ = s.sendFrame(nc, FrameTypeSessionArchive, updated.ThreadID, protocol.SessionArchivePayload{
			ThreadID:        updated.ThreadID,
			OfficeSessionID: updated.OfficeSessionID,
			Archived:        archived,
		})
	}
	dto := updated.ToDto()
	s.publishSSETagged(updated.SpaceID, updated.ParentConversationID, "", "office.work_thread_archived", map[string]any{
		"thread":   dto,
		"archived": archived,
		"actor_id": actorUserID,
	})
	return protocol.ArchiveWorkThreadResponse{Thread: dto}, nil
}

func (s *Service) SteerWorkThread(ctx context.Context, channelID, convID, threadID, actorUserID string, isGuest bool, guidance string) error {
	if isGuest {
		return ErrGuestAccessDenied
	}
	guidance = strings.TrimSpace(guidance)
	if guidance == "" {
		return NewBridgeError(http.StatusBadRequest, "validation_error", "guidance is required")
	}
	thread, err := s.cfg.Store.GetWorkThread(ctx, threadID)
	if err != nil {
		return err
	}
	if convID != "" && thread.ParentConversationID != strings.TrimSpace(convID) {
		return ErrWorkThreadNotFound
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, thread.SpaceID); err != nil {
			return err
		}
	}
	nc, online := s.getNodeConn(thread.NodeID)
	if !online {
		return ErrNodeOffline
	}
	dispatchID := thread.runID
	s.workSessMu.Lock()
	_, ok := s.lookupBoundWorkSessionLocked(ctx, nc, dispatchID, thread.ThreadID)
	s.workSessMu.Unlock()
	if !ok {
		return ErrDispatchNotFound
	}
	return s.sendFrame(nc, FrameTypeSessionSteer, dispatchID, protocol.SessionSteerPayload{
		DispatchID:      dispatchID,
		ThreadID:        thread.ThreadID,
		OfficeSessionID: thread.OfficeSessionID,
		Guidance:        guidance,
	})
}

func (s *Service) CancelWorkThread(ctx context.Context, channelID, convID, threadID, actorUserID string, isAdmin, isGuest bool, reason string) error {
	if isGuest {
		return ErrGuestAccessDenied
	}
	thread, err := s.cfg.Store.GetWorkThread(ctx, threadID)
	if err != nil {
		return err
	}
	if convID != "" && thread.ParentConversationID != strings.TrimSpace(convID) {
		return ErrWorkThreadNotFound
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, thread.SpaceID); err != nil {
			return err
		}
	}
	if !isAdmin && thread.CreatedByUserID != "" && thread.CreatedByUserID != actorUserID {
		return ErrForbidden
	}
	// Completion and cancellation compete for the same dispatch. Only its owner may
	// publish a terminal event; a late cancel must not turn a failure into success.
	s.workSessMu.Lock()
	dispatchID := thread.runID
	ws := s.workSessions[dispatchID]
	if ws == nil || ws.threadID != thread.ThreadID {
		s.workSessMu.Unlock()
		return ErrDispatchNotFound
	}
	if err := s.cfg.Store.finishWorkRun(ctx, thread.ThreadID, dispatchID, protocol.WorkThreadStatusCompleted, ws.officeSessionID, s.cfg.Clock(), false); err != nil {
		s.workSessMu.Unlock()
		return err
	}
	delete(s.workSessions, dispatchID)
	s.workSessMu.Unlock()
	s.notifyRunStopped(ctx, ws, "cancelled")
	if nc, online := s.getNodeConn(thread.NodeID); online && nc == ws.conn {
		var reasonPtr *string
		if trimmed := strings.TrimSpace(reason); trimmed != "" {
			reasonPtr = &trimmed
		}
		_ = s.sendFrame(nc, FrameTypeSessionCancel, dispatchID, protocol.SessionCancelPayload{
			DispatchID:      dispatchID,
			ThreadID:        thread.ThreadID,
			OfficeSessionID: thread.OfficeSessionID,
			Reason:          reasonPtr,
		})
	}
	s.publishSSETagged(thread.SpaceID, thread.ParentConversationID, dispatchID, "office.session_cancelled", map[string]any{
		"thread_id":   thread.ThreadID,
		"dispatch_id": dispatchID,
		"reason":      reason,
	})
	return nil
}

// IsWorkSessionActive checks the shared lease, not just this server's sockets.
// An empty dispatchID asks whether any run currently owns the thread.
func (s *Service) IsWorkSessionActive(ctx context.Context, threadID, dispatchID string) (bool, error) {
	rec, err := s.cfg.Store.GetWorkThread(ctx, threadID)
	if errors.Is(err, ErrWorkThreadNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if dispatchID != "" && rec.runID != "" && rec.runID != dispatchID {
		return false, nil
	}
	err = s.reconcileWorkRun(ctx, &rec)
	if errors.Is(err, ErrDispatchNotFound) {
		// Another instance won the renewal/expiry race. Observe that result
		// instead of treating a different run as this queue attempt's owner.
		rec, err = s.cfg.Store.GetWorkThread(ctx, threadID)
	}
	if err != nil {
		return false, err
	}
	return (rec.Status == "running" || rec.Status == "awaiting_gate") &&
		(dispatchID == "" || rec.runID == "" || rec.runID == dispatchID), nil
}

func (s *Service) reconcileWorkRun(ctx context.Context, rec *WorkThreadRecord) error {
	now := s.cfg.Clock()
	if (rec.Status != "running" && rec.Status != "awaiting_gate") || rec.runLeaseExpiresAt > now ||
		(rec.runLeaseExpiresAt == 0 && rec.UpdatedAt > now-workRunLeaseMs) {
		return nil
	}
	s.workSessMu.Lock()
	ws := s.workSessions[rec.runID]
	if ws != nil {
		err := s.renewWorkSessionLocked(ctx, ws, now)
		s.workSessMu.Unlock()
		return err
	}
	s.workSessMu.Unlock()
	if err := s.cfg.Store.finishWorkRun(ctx, rec.ThreadID, rec.runID, protocol.WorkThreadStatusFailed, "", now, true); err != nil {
		return err
	}
	rec.Status, rec.UpdatedAt = string(protocol.WorkThreadStatusFailed), now
	return nil
}

// Only the server holding the original connection may extend the lease. Keep
// quiet generations and approval waits alive without changing UI timestamps.
func (s *Service) renewWorkSessionLocked(ctx context.Context, ws *activeWorkSession, now int64) error {
	if nc, _ := s.getNodeConn(ws.nodeID); nc != ws.conn {
		return ErrNodeOffline
	}
	if ws.leaseExpiresAt > now+workRunLeaseMs/2 {
		return nil
	}
	if err := s.cfg.Store.renewWorkRun(ctx, ws.threadID, ws.dispatchID, now+workRunLeaseMs); err != nil {
		if errors.Is(err, ErrDispatchNotFound) {
			delete(s.workSessions, ws.dispatchID)
		}
		return err
	}
	ws.leaseExpiresAt = now + workRunLeaseMs
	return nil
}

func (s *Service) sweepWorkSessions(ctx context.Context) error {
	now := s.cfg.Clock()
	s.workSessMu.Lock()
	for _, ws := range s.workSessions {
		err := s.renewWorkSessionLocked(ctx, ws, now)
		if err != nil && !errors.Is(err, ErrDispatchNotFound) && !errors.Is(err, ErrNodeOffline) {
			s.workSessMu.Unlock()
			return err
		}
	}
	s.workSessMu.Unlock()
	return s.cfg.Store.expireWorkRuns(ctx, now)
}

func (s *Service) notifyRunStopped(ctx context.Context, ws *activeWorkSession, reason string) {
	if failed := s.getWorkSessionHooks().OnSessionFailed; failed != nil {
		failed(context.WithoutCancel(ctx), ws.channelID, ws.threadID, ws.dispatchID, reason)
	}
}

// The replacement connection may have started new runs before the old one finishes closing.
func (s *Service) failWorkSessionsForConn(nc *nodeConn) {
	var lost []*activeWorkSession
	s.workSessMu.Lock()
	for id, ws := range s.workSessions {
		if ws.conn == nc {
			lost = append(lost, ws)
			delete(s.workSessions, id)
		}
	}
	s.workSessMu.Unlock()
	for _, ws := range lost {
		if err := s.cfg.Store.finishWorkRun(context.Background(), ws.threadID, ws.dispatchID, protocol.WorkThreadStatusFailed, ws.officeSessionID, s.cfg.Clock(), false); err != nil {
			continue
		}
		s.notifyRunStopped(context.Background(), ws, "office node disconnected")
		s.publishSSETagged(ws.spaceID, ws.conversationID, ws.dispatchID, "office.session_error", protocol.SessionErrorPayload{
			DispatchID: ws.dispatchID, ThreadID: ws.threadID, Code: "office_node_offline", Message: "TinadecOffice disconnected before the run finished.",
		})
	}
}

func (s *Service) lookupBoundWorkSessionLocked(ctx context.Context, nc *nodeConn, dispatchID, threadID string) (*activeWorkSession, bool) {
	if dispatchID != "" {
		ws, ok := s.workSessions[dispatchID]
		if !ok || ws == nil || ws.conn != nc || ws.nodeID != nc.nodeID || ws.spaceID != nc.spaceID {
			return nil, false
		}
		if threadID != "" && ws.threadID != threadID {
			return nil, false
		}
		return ws, s.renewWorkSessionLocked(ctx, ws, s.cfg.Clock()) == nil
	}
	return nil, false
}

// --- Inbound Session Streaming Handlers (`session.delta/progress/artifact/complete/error`) ---

func (s *Service) handleSessionDelta(ctx context.Context, nc *nodeConn, p protocol.SessionDeltaPayload) {
	s.workSessMu.Lock()
	ws, ok := s.lookupBoundWorkSessionLocked(ctx, nc, p.DispatchID, p.ThreadID)
	if ok {
		ws.accumulated.WriteString(p.Delta)
		if p.OfficeSessionID != "" && ws.officeSessionID == "" {
			ws.officeSessionID = p.OfficeSessionID
		}
		p.ThreadID = ws.threadID
	}
	s.workSessMu.Unlock()
	if !ok {
		return
	}
	if p.OfficeSessionID != "" {
		if err := s.cfg.Store.updateLiveThreadStatus(ctx, ws.threadID, ws.dispatchID, "", p.OfficeSessionID, s.cfg.Clock()); err != nil {
			return
		}
	}
	s.publishSSETagged(ws.spaceID, ws.conversationID, p.DispatchID, "office.session_delta", p)
}

func (s *Service) handleSessionProgress(ctx context.Context, nc *nodeConn, p protocol.SessionProgressPayload) {
	if !p.Kind.Valid() {
		return
	}
	s.workSessMu.Lock()
	ws, ok := s.lookupBoundWorkSessionLocked(ctx, nc, p.DispatchID, p.ThreadID)
	if ok {
		p.ThreadID = ws.threadID
	}
	s.workSessMu.Unlock()
	if !ok {
		return
	}
	s.publishSSETagged(ws.spaceID, ws.conversationID, p.DispatchID, "office.session_progress", p)
}

func (s *Service) handleSessionArtifact(ctx context.Context, nc *nodeConn, p protocol.SessionArtifactPayload) {
	if !p.Kind.Valid() {
		return
	}
	s.workSessMu.Lock()
	ws, ok := s.lookupBoundWorkSessionLocked(ctx, nc, p.DispatchID, p.ThreadID)
	if ok {
		p.ThreadID = ws.threadID
		ws.artifacts = append(ws.artifacts, p)
	}
	s.workSessMu.Unlock()
	if !ok {
		return
	}
	s.publishSSETagged(ws.spaceID, ws.conversationID, p.DispatchID, "office.session_artifact", p)
	if hooks := s.getWorkSessionHooks(); hooks.OnSessionArtifact != nil {
		chID := ws.channelID
		if chID == "" {
			chID, _ = s.cfg.Store.LookupSpaceChannelID(ctx, ws.spaceID)
		}
		if chID != "" {
			hooks.OnSessionArtifact(ctx, chID, ws.spaceID, ws.threadID, p.DispatchID, p)
		}
	}
}

func (s *Service) handleSessionComplete(ctx context.Context, nc *nodeConn, p protocol.SessionCompletePayload) {
	s.workSessMu.Lock()
	ws, ok := s.lookupBoundWorkSessionLocked(ctx, nc, p.DispatchID, p.ThreadID)
	if ok {
		delete(s.workSessions, p.DispatchID)
	}
	s.workSessMu.Unlock()
	if !ok || ws == nil {
		return
	}

	nowMs := s.cfg.Clock()
	officeSessID := strings.TrimSpace(p.OfficeSessionID)
	if officeSessID == "" {
		officeSessID = ws.officeSessionID
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.cfg.Store.finishWorkRun(ctx, ws.threadID, ws.dispatchID, protocol.WorkThreadStatusCompleted, officeSessID, nowMs, false); err != nil {
		return
	}

	summary := strings.TrimSpace(p.Summary)
	if summary == "" {
		summary = strings.TrimSpace(ws.accumulated.String())
	}
	artifacts := append([]protocol.SessionArtifactPayload(nil), ws.artifacts...)
	artifacts = append(artifacts, p.Artifacts...)

	// Persist completion summary into parent conversation when AppStore is wired.
	if s.cfg.AppStore != nil && ws.conversationID != "" && !strings.HasPrefix(ws.conversationID, "dm_") && summary != "" {
		payloadMap := map[string]json.RawMessage{}
		if b, err := json.Marshal(ws.threadID); err == nil {
			payloadMap["work_thread_id"] = b
		}
		if b, err := json.Marshal(officeSessID); err == nil {
			payloadMap["office_session_id"] = b
		}
		if len(artifacts) > 0 {
			if b, err := json.Marshal(artifacts); err == nil {
				payloadMap["artifacts"] = b
			}
		}
		chID := ws.channelID
		if chID == "" {
			chID, _ = s.cfg.Store.LookupSpaceChannelID(ctx, ws.spaceID)
		}
		msgDto, dedup, err := s.cfg.AppStore.InsertMessageIdempotent(ctx, store.MessageRecord{
			ID:             protocol.NewID(protocol.IdPrefixMessage),
			ChannelID:      chID,
			ConversationID: ws.conversationID,
			SenderKind:     protocol.MessageSenderKindAgent,
			SenderID:       nc.nodeID,
			ClientMsgID:    "wth_" + p.DispatchID,
			Kind:           protocol.MessageKindAgentReport,
			BodyText:       summary,
			PayloadJSON:    payloadMap,
			CreatedAt:      nowMs,
		}, nil)
		if err == nil && !dedup && s.cfg.Broadcaster != nil {
			cidCopy := chID
			dtoCopy := msgDto
			s.cfg.Broadcaster.BroadcastIMEvent(chID, ws.conversationID, protocol.ImEventPayload{
				EventKind:      protocol.ImEventKindMessageCreated,
				ChannelID:      &cidCopy,
				ConversationID: ws.conversationID,
				Seq:            msgDto.Seq,
				Message:        &dtoCopy,
			})
		}
	}

	if hooks := s.getWorkSessionHooks(); hooks.OnSessionComplete != nil {
		chID := ws.channelID
		if chID == "" {
			chID, _ = s.cfg.Store.LookupSpaceChannelID(ctx, ws.spaceID)
		}
		if chID != "" {
			hooks.OnSessionComplete(ctx, chID, ws.spaceID, ws.threadID, p.DispatchID, summary, artifacts)
		}
	}

	s.publishSSETagged(ws.spaceID, ws.conversationID, p.DispatchID, "office.session_complete", map[string]any{
		"dispatch_id":       p.DispatchID,
		"thread_id":         ws.threadID,
		"office_session_id": officeSessID,
		"summary":           summary,
		"artifacts":         artifacts,
		"session_ref":       p.SessionRef,
	})
}

func (s *Service) handleSessionError(ctx context.Context, nc *nodeConn, p protocol.SessionErrorPayload) {
	s.workSessMu.Lock()
	ws, ok := s.lookupBoundWorkSessionLocked(ctx, nc, p.DispatchID, p.ThreadID)
	if ok {
		delete(s.workSessions, p.DispatchID)
	}
	s.workSessMu.Unlock()
	if !ok || ws == nil {
		return
	}
	officeSessID := ws.officeSessionID
	if p.OfficeSessionID != nil && strings.TrimSpace(*p.OfficeSessionID) != "" {
		officeSessID = strings.TrimSpace(*p.OfficeSessionID)
	}
	if err := s.cfg.Store.finishWorkRun(context.WithoutCancel(ctx), ws.threadID, ws.dispatchID, protocol.WorkThreadStatusFailed, officeSessID, s.cfg.Clock(), false); err != nil {
		return
	}
	s.notifyRunStopped(ctx, ws, p.Message)
	p.ThreadID = ws.threadID
	s.publishSSETagged(ws.spaceID, ws.conversationID, p.DispatchID, "office.session_error", p)
}

// --- 3. Unified Interaction Gates (All 7 Kinds, Anti-TOCTOU) ---

func (s *Service) handleInteractionGateRequested(ctx context.Context, nc *nodeConn, p protocol.InteractionGateRequestedPayload) {
	if !p.GateKind.Valid() {
		return
	}
	// Non-overridable path traversal validation on gate payloads.
	if err := ValidatePayloadWorkspacePaths(p.Payload); err != nil {
		return
	}

	nowMs := s.cfg.Clock()
	var spaceID, convID, threadID, officeSessID string

	// Bind authoritatively to either an active v4 work session OR legacy companion activeDispatch.
	s.workSessMu.Lock()
	if ws, ok := s.lookupBoundWorkSessionLocked(ctx, nc, p.DispatchID, derefStrPtr(p.ThreadID)); ok {
		spaceID = ws.spaceID
		convID = ws.conversationID
		threadID = ws.threadID
		officeSessID = ws.officeSessionID
	}
	s.workSessMu.Unlock()

	if spaceID == "" {
		s.dispMu.Lock()
		if d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, derefStrPtr(p.ConversationID), ""); ok {
			spaceID = d.spaceID
			convID = d.conversationID
		}
		s.dispMu.Unlock()
	}

	// Only dispatchless gates may bind via a persisted thread. Never revive an old run.
	if spaceID == "" && p.DispatchID == "" && p.ThreadID != nil && strings.TrimSpace(*p.ThreadID) != "" {
		if wt, err := s.cfg.Store.GetWorkThread(ctx, strings.TrimSpace(*p.ThreadID)); err == nil && wt.NodeID == nc.nodeID && wt.SpaceID == nc.spaceID {
			spaceID = wt.SpaceID
			convID = wt.ParentConversationID
			threadID = wt.ThreadID
			officeSessID = wt.OfficeSessionID
		}
	}

	if spaceID == "" || convID == "" {
		return
	}
	if p.OfficeSessionID != nil && strings.TrimSpace(*p.OfficeSessionID) != "" {
		officeSessID = strings.TrimSpace(*p.OfficeSessionID)
	}

	gateID := strings.TrimSpace(p.GateID)
	if gateID == "" {
		gateID = protocol.NewID(protocol.IdPrefixInteractionGate)
	}
	nonce := strings.TrimSpace(p.Nonce)
	if nonce == "" {
		nonce = "gn_" + randomHex(16)
	}
	expiresAt := p.ExpiresAt
	if expiresAt <= 0 {
		expiresAt = nowMs + DefaultGateTTLMs
	} else if expiresAt > nowMs+MaxGateTTLMs {
		expiresAt = nowMs + MaxGateTTLMs
	}
	title, _ := SanitizePlainTextBounded(strings.TrimSpace(p.Title), 256, 2)
	if title == "" {
		title = string(p.GateKind)
	}
	summary, _ := SanitizePlainTextBounded(derefStrPtr(p.Summary), 1024, 8)
	payloadBytes, _ := json.Marshal(p.Payload)
	if len(payloadBytes) == 0 || string(payloadBytes) == "null" {
		payloadBytes = []byte("{}")
	}

	rec := InteractionGateRecord{
		GateID:          gateID,
		SpaceID:         spaceID,
		ConversationID:  convID,
		ThreadID:        threadID,
		DispatchID:      strings.TrimSpace(p.DispatchID),
		NodeID:          nc.nodeID,
		OfficeSessionID: officeSessID,
		GateKind:        string(p.GateKind),
		Title:           title,
		Summary:         summary,
		PayloadJSON:     string(payloadBytes),
		Nonce:           nonce,
		ExpiresAt:       expiresAt,
		Decision:        string(protocol.InteractionGateDecisionPending),
		CreatedAt:       nowMs,
	}
	inserted, err := s.cfg.Store.InsertInteractionGate(ctx, rec)
	if err != nil {
		return
	}
	dto := rec.ToDto()
	if !inserted {
		if existing, gErr := s.cfg.Store.GetInteractionGate(ctx, gateID); gErr == nil {
			dto = existing.ToDto()
		}
	}
	if dto.Decision == protocol.InteractionGateDecisionPending {
		if hook := s.getApprovalEventHook(); hook != nil {
			chID, _ := s.cfg.Store.LookupSpaceChannelID(ctx, spaceID)
			summaryStr := ""
			if dto.Summary != nil {
				summaryStr = *dto.Summary
			}
			hook(ctx, ApprovalNotification{
				Kind:           "interaction_gate",
				ID:             dto.GateID,
				SpaceID:        spaceID,
				ChannelID:      chID,
				ConversationID: convID,
				TopicID:        threadID,
				DispatchID:     strings.TrimSpace(p.DispatchID),
				NodeID:         nc.nodeID,
				Title:          dto.Title,
				Summary:        summaryStr,
				DeepLink:       s.BuildDeepLink(spaceID, convID, dto.GateID),
				ExpiresAt:      dto.ExpiresAt,
			})
		}
	}
	s.publishSSETagged(spaceID, convID, p.DispatchID, "office.interaction_gate_requested", dto)
}

func (s *Service) ListInteractionGates(ctx context.Context, channelID, spaceID, decision, convID string, limit int, isGuest bool) ([]protocol.InteractionGateDto, error) {
	if isGuest {
		return nil, ErrGuestAccessDenied
	}
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		spaceID = strings.TrimSpace(channelID)
	}
	if channelID != "" && spaceID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID); err != nil {
			return nil, err
		}
	}
	recs, err := s.cfg.Store.ListInteractionGates(ctx, spaceID, decision, convID, limit)
	if err != nil {
		return nil, err
	}
	nowMs := s.cfg.Clock()
	out := make([]protocol.InteractionGateDto, 0, len(recs))
	for _, r := range recs {
		dto := r.ToDto()
		if dto.Decision == protocol.InteractionGateDecisionPending && dto.ExpiresAt > 0 && dto.ExpiresAt <= nowMs {
			dto.Decision = protocol.InteractionGateDecisionExpired
		}
		out = append(out, dto)
	}
	return out, nil
}

// DecideInteractionGate performs anti-TOCTOU nonce + expiry + idempotency verification
// and atomically resolves the gate, dispatching `interaction.gate_decided` at most once.
func (s *Service) DecideInteractionGate(
	ctx context.Context,
	channelID, gateID, actorUserID string,
	isGuest bool,
	req protocol.DecideInteractionGateRequest,
) (protocol.DecideInteractionGateResponse, error) {
	if isGuest {
		return protocol.DecideInteractionGateResponse{}, ErrGuestAccessDenied
	}
	gateID = strings.TrimSpace(gateID)
	if gateID == "" {
		return protocol.DecideInteractionGateResponse{}, ErrGateNotFound
	}
	switch req.Decision {
	case protocol.InteractionGateDecisionApproved, protocol.InteractionGateDecisionRejected, protocol.InteractionGateDecisionAnswered:
	default:
		return protocol.DecideInteractionGateResponse{}, NewBridgeError(http.StatusBadRequest, "validation_error", "decision must be approved, rejected, or answered")
	}
	idempKey := strings.TrimSpace(req.IdempotencyKey)
	if idempKey == "" {
		return protocol.DecideInteractionGateResponse{}, NewBridgeError(http.StatusBadRequest, "validation_error", "idempotency_key is required")
	}
	nonce := strings.TrimSpace(req.Nonce)
	if nonce == "" {
		return protocol.DecideInteractionGateResponse{}, NewBridgeError(http.StatusBadRequest, "validation_error", "nonce is required")
	}

	existing, err := s.cfg.Store.GetInteractionGate(ctx, gateID)
	if err != nil {
		return protocol.DecideInteractionGateResponse{}, err
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, existing.SpaceID); err != nil {
			return protocol.DecideInteractionGateResponse{}, err
		}
	}
	if subtle.ConstantTimeCompare([]byte(nonce), []byte(existing.Nonce)) != 1 {
		return protocol.DecideInteractionGateResponse{}, ErrGateNonceMismatch
	}

	// A reconnected node may have the same ID but no knowledge of this gate.
	// Reconcile an abandoned run even before the next sweep, and only send an
	// approval on the socket that requested it. Replays need no live socket.
	var gateConn *nodeConn
	if existing.Decision == "pending" && existing.ExpiresAt > s.cfg.Clock() && existing.ThreadID != "" && existing.DispatchID != "" {
		active, err := s.IsWorkSessionActive(ctx, existing.ThreadID, existing.DispatchID)
		if err != nil {
			return protocol.DecideInteractionGateResponse{}, err
		}
		if !active {
			return protocol.DecideInteractionGateResponse{}, ErrGateExpired
		}
		s.workSessMu.Lock()
		if ws := s.workSessions[existing.DispatchID]; ws != nil && ws.threadID == existing.ThreadID {
			gateConn = ws.conn
		}
		s.workSessMu.Unlock()
		if nc, _ := s.getNodeConn(existing.NodeID); gateConn == nil || gateConn != nc {
			return protocol.DecideInteractionGateResponse{}, ErrNodeOffline
		}
	}

	decPayloadBytes, _ := json.Marshal(req.DecisionPayload)
	if len(decPayloadBytes) == 0 || string(decPayloadBytes) == "null" {
		decPayloadBytes = []byte("{}")
	}

	nowMs := s.cfg.Clock()
	updated, applied, expired, err := s.cfg.Store.DecideInteractionGateAtomic(
		ctx,
		gateID,
		string(req.Decision),
		string(decPayloadBytes),
		strings.TrimSpace(actorUserID),
		idempKey,
		nowMs,
	)
	if err != nil {
		return protocol.DecideInteractionGateResponse{}, err
	}
	if expired {
		return protocol.DecideInteractionGateResponse{}, ErrGateExpired
	}
	if !applied {
		// Idempotent replay with same idempotency key + same decision succeeds without re-notifying node.
		if updated.DecisionIdempotencyKey == idempKey && updated.Decision == string(req.Decision) {
			return protocol.DecideInteractionGateResponse{
				Ok:             true,
				AlreadyDecided: true,
				NotifiedNode:   false,
				Gate:           updated.ToDto(),
			}, nil
		}
		return protocol.DecideInteractionGateResponse{}, ErrGateAlreadyDecided
	}

	if updated.ThreadID != "" {
		if err := s.cfg.Store.updateLiveThreadStatus(ctx, updated.ThreadID, updated.DispatchID, protocol.WorkThreadStatusRunning, updated.OfficeSessionID, nowMs); err != nil {
			if errors.Is(err, ErrDispatchNotFound) {
				return protocol.DecideInteractionGateResponse{}, ErrGateExpired
			}
			return protocol.DecideInteractionGateResponse{}, err
		}
	}
	notified := false
	if nc, online := s.getNodeConn(updated.NodeID); online && (gateConn == nil || gateConn == nc) {
		if sendErr := s.sendFrame(nc, FrameTypeInteractionGateDecided, updated.GateID, protocol.InteractionGateDecidedPayload{
			GateID:          updated.GateID,
			Nonce:           updated.Nonce,
			Decision:        protocol.InteractionGateDecision(updated.Decision),
			DecisionPayload: req.DecisionPayload,
			DecidedByUserID: updated.DecidedByUserID,
			IdempotencyKey:  updated.DecisionIdempotencyKey,
			DecidedAt:       updated.DecidedAt,
		}); sendErr == nil {
			notified = true
		}
	}

	dto := updated.ToDto()
	s.publishSSETagged(updated.SpaceID, updated.ConversationID, updated.DispatchID, "office.interaction_gate_decided", dto)
	return protocol.DecideInteractionGateResponse{
		Ok:             true,
		AlreadyDecided: false,
		NotifiedNode:   notified,
		Gate:           dto,
	}, nil
}

func (s *Service) handleInteractionGateResult(ctx context.Context, nc *nodeConn, p protocol.InteractionGateResultPayload) {
	gateID := strings.TrimSpace(p.GateID)
	if gateID == "" {
		return
	}
	gate, err := s.cfg.Store.GetInteractionGate(ctx, gateID)
	if err != nil || gate.NodeID != nc.nodeID || gate.SpaceID != nc.spaceID {
		return
	}
	s.publishSSETagged(gate.SpaceID, gate.ConversationID, gate.DispatchID, "office.interaction_gate_result", p)
}

// --- 4. Remote Tool Invocation (`tool.remote_invoke` / `tool.remote_result`) ---

// InvokeRemoteTool sends `tool.remote_invoke` to targetNodeID (Ring 0/1/2) and awaits `tool.remote_result`.
func (s *Service) InvokeRemoteTool(
	ctx context.Context,
	channelID, spaceID, targetNodeID string,
	isGuest bool,
	payload protocol.ToolRemoteInvokePayload,
) (protocol.ToolRemoteResultPayload, error) {
	if isGuest {
		return protocol.ToolRemoteResultPayload{}, ErrGuestAccessDenied
	}
	if strings.TrimSpace(payload.LeaseToken) == "" || strings.TrimSpace(payload.ToolID) == "" {
		return protocol.ToolRemoteResultPayload{}, NewBridgeError(http.StatusBadRequest, "validation_error", "lease_token and tool_id are required")
	}
	if err := ValidatePayloadWorkspacePaths(payload.Args); err != nil {
		return protocol.ToolRemoteResultPayload{}, err
	}
	node, err := s.VerifyNodeBelongsToChannel(ctx, channelID, targetNodeID)
	if err != nil {
		return protocol.ToolRemoteResultPayload{}, err
	}
	if spaceID != "" && node.SpaceID != spaceID {
		return protocol.ToolRemoteResultPayload{}, ErrSpaceAccessDenied
	}
	if node.Paused {
		return protocol.ToolRemoteResultPayload{}, ErrNodePaused
	}
	if node.RevokedAt > 0 {
		return protocol.ToolRemoteResultPayload{}, ErrNodeRevoked
	}
	nc, online := s.getNodeConn(node.NodeID)
	if !online {
		return protocol.ToolRemoteResultPayload{}, ErrNodeOffline
	}
	if strings.TrimSpace(payload.CallID) == "" {
		payload.CallID = "rtcall_" + randomHex(12)
	}
	ch := make(chan WireEnvelope, 1)
	s.rpcMu.Lock()
	s.pendingRPC[payload.CallID] = ch
	s.rpcMu.Unlock()
	defer func() {
		s.rpcMu.Lock()
		delete(s.pendingRPC, payload.CallID)
		s.rpcMu.Unlock()
	}()
	// An authorized call without a verified user identity is never an owner call.
	payload.CallerRole = dispatchCallerRole(node, "")
	if err := s.sendFrame(nc, FrameTypeToolRemoteInvoke, payload.CallID, payload); err != nil {
		return protocol.ToolRemoteResultPayload{}, err
	}
	timer := time.NewTimer(s.cfg.RPCTimeout)
	defer timer.Stop()
	var respEnv WireEnvelope
	select {
	case respEnv = <-ch:
	case <-ctx.Done():
		return protocol.ToolRemoteResultPayload{}, ctx.Err()
	case <-nc.ctx.Done():
		return protocol.ToolRemoteResultPayload{}, ErrNodeOffline
	case <-timer.C:
		return protocol.ToolRemoteResultPayload{}, ErrRPCTimeout
	}
	var res protocol.ToolRemoteResultPayload
	if err := json.Unmarshal(respEnv.Payload, &res); err != nil {
		return protocol.ToolRemoteResultPayload{}, ErrRemoteToolFailed
	}
	return res, nil
}

func (s *Service) handleToolRemoteInvoke(ctx context.Context, nc *nodeConn, env WireEnvelope) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(env.Payload, &raw) != nil {
		return
	}
	var payload protocol.ToolRemoteInvokePayload
	if json.Unmarshal(env.Payload, &payload) != nil {
		return
	}
	if strings.TrimSpace(payload.CallID) == "" || strings.TrimSpace(payload.LeaseToken) == "" || strings.TrimSpace(payload.ToolID) == "" {
		return
	}
	if err := ValidatePayloadWorkspacePaths(payload.Args); err != nil {
		code := err.Error()
		_ = s.sendFrame(nc, FrameTypeToolRemoteResult, payload.CallID, protocol.ToolRemoteResultPayload{
			CallID:       payload.CallID,
			Ok:           false,
			ErrorCode:    &code,
			ErrorMessage: &code,
		})
		return
	}
	// Resolve target node from optional `target_node_id` envelope hint or workspace owner in same space.
	var targetNodeID string
	if rawTarget, ok := raw["target_node_id"]; ok {
		_ = json.Unmarshal(rawTarget, &targetNodeID)
		targetNodeID = strings.TrimSpace(targetNodeID)
	}
	if targetNodeID == "" && strings.TrimSpace(payload.TargetWorkspaceID) != "" {
		if workspaces, err := s.cfg.Store.ListNodeWorkspaces(ctx, nc.spaceID, ""); err == nil {
			for _, ws := range workspaces {
				if ws.ProjectID == payload.TargetWorkspaceID && ws.NodeID != nc.nodeID {
					targetNodeID = ws.NodeID
					break
				}
			}
		}
	}
	if targetNodeID == "" {
		code := "target_node_not_found"
		_ = s.sendFrame(nc, FrameTypeToolRemoteResult, payload.CallID, protocol.ToolRemoteResultPayload{
			CallID:       payload.CallID,
			Ok:           false,
			ErrorCode:    &code,
			ErrorMessage: &code,
		})
		return
	}
	targetNode, err := s.cfg.Store.GetNode(ctx, targetNodeID)
	if err != nil || targetNode.SpaceID != nc.spaceID || targetNode.Paused || targetNode.RevokedAt > 0 {
		code := "target_node_forbidden"
		_ = s.sendFrame(nc, FrameTypeToolRemoteResult, payload.CallID, protocol.ToolRemoteResultPayload{
			CallID:       payload.CallID,
			Ok:           false,
			ErrorCode:    &code,
			ErrorMessage: &code,
		})
		return
	}
	targetConn, online := s.getNodeConn(targetNodeID)
	if !online {
		code := "office_node_offline"
		_ = s.sendFrame(nc, FrameTypeToolRemoteResult, payload.CallID, protocol.ToolRemoteResultPayload{
			CallID:       payload.CallID,
			Ok:           false,
			ErrorCode:    &code,
			ErrorMessage: &code,
		})
		return
	}

	s.remoteToolMu.Lock()
	s.remoteToolCallers[payload.CallID] = nc.nodeID
	s.remoteToolMu.Unlock()

	payload.CallerRole = dispatchCallerRole(targetNode, "")
	_ = s.sendFrame(targetConn, FrameTypeToolRemoteInvoke, payload.CallID, payload)
}

func (s *Service) handleToolRemoteResult(ctx context.Context, nc *nodeConn, env WireEnvelope) {
	var res protocol.ToolRemoteResultPayload
	if json.Unmarshal(env.Payload, &res) != nil {
		return
	}
	callID := strings.TrimSpace(res.CallID)
	if callID == "" {
		callID = strings.TrimSpace(env.ID)
	}
	// Check if a peer node initiated this call; otherwise resolve server-side pending RPC.
	s.remoteToolMu.Lock()
	callerNodeID, relayed := s.remoteToolCallers[callID]
	if relayed {
		delete(s.remoteToolCallers, callID)
	}
	s.remoteToolMu.Unlock()

	if relayed && callerNodeID != "" {
		if callerConn, online := s.getNodeConn(callerNodeID); online && callerConn.spaceID == nc.spaceID {
			_ = s.sendFrame(callerConn, FrameTypeToolRemoteResult, callID, res)
		}
		return
	}
	env.ID = callID
	s.resolveRPC(env)
}

// --- 5. P2P Signaling (`p2p.offer` / `p2p.answer` / `p2p.ice` via netbridge.P2pSignalingBroker) ---

func (s *Service) resolveP2PTargetConn(ctx context.Context, nc *nodeConn, targetNodeID string) (*nodeConn, bool) {
	targetNodeID = strings.TrimSpace(targetNodeID)
	if targetNodeID == "" || targetNodeID == nc.nodeID {
		return nil, false
	}
	targetNode, err := s.cfg.Store.GetNode(ctx, targetNodeID)
	if err != nil || targetNode.SpaceID != nc.spaceID || targetNode.Paused || targetNode.RevokedAt > 0 {
		return nil, false
	}
	return s.getNodeConn(targetNodeID)
}

func (s *Service) handleP2POffer(ctx context.Context, nc *nodeConn, p protocol.P2pOfferPayload) {
	targetConn, ok := s.resolveP2PTargetConn(ctx, nc, p.TargetNodeID)
	if !ok {
		return
	}
	broker := s.getP2PBroker()
	if broker != nil {
		hint := netbridge.NormalizeTransportKind(string(p.TransportHint))
		if !netbridge.ValidTransportHint(hint) {
			hint = netbridge.TransportICE
		}
		if strings.TrimSpace(p.Ticket) == "" && strings.TrimSpace(p.SDPOrEndpoint) != "" {
			res, err := broker.NegotiateDataPlane(
				nc.spaceID,
				nc.nodeID,
				p.TargetNodeID,
				"data_plane",
				"",
				"",
				[]netbridge.DirectEndpointCandidate{
					{
						TransportHint: hint,
						Address:       p.SDPOrEndpoint,
						Healthy:       true,
					},
				},
				time.Minute,
			)
			if err == nil {
				if strings.TrimSpace(p.SessionID) == "" {
					p.SessionID = res.SessionID
				}
				p.Ticket = res.Ticket
				p.TransportHint = protocol.P2pTransportHint(res.Selected.TransportHint)
			}
		} else if strings.TrimSpace(p.Ticket) == "" && strings.TrimSpace(p.SessionID) != "" {
			if tok, _, err := broker.IssueTicket(netbridge.TicketRequest{
				SessionID:     p.SessionID,
				SpaceID:       nc.spaceID,
				SourceNodeID:  nc.nodeID,
				TargetNodeID:  p.TargetNodeID,
				TransportHint: hint,
				Purpose:       "data_plane",
			}); err == nil {
				p.Ticket = tok
			}
		}
	}

	// Forward offer to target node; preserve source_node_id in SSE telemetry as well.
	_ = s.sendFrame(targetConn, FrameTypeP2POffer, p.SessionID, p)
	s.publishSSE(nc.spaceID, "office.p2p_offer", map[string]any{
		"session_id":     p.SessionID,
		"source_node_id": nc.nodeID,
		"target_node_id": p.TargetNodeID,
		"transport_hint": p.TransportHint,
	})
}

func (s *Service) handleP2PAnswer(ctx context.Context, nc *nodeConn, p protocol.P2pAnswerPayload) {
	targetConn, ok := s.resolveP2PTargetConn(ctx, nc, p.TargetNodeID)
	if !ok {
		return
	}
	if broker := s.getP2PBroker(); broker != nil && strings.TrimSpace(p.SessionID) != "" {
		_, _ = broker.AcceptAnswer(netbridge.P2PSignalFrame{
			Type:          netbridge.FrameTypeP2PAnswer,
			SessionID:     p.SessionID,
			SpaceID:       nc.spaceID,
			SourceNodeID:  nc.nodeID,
			TargetNodeID:  p.TargetNodeID,
			TransportHint: netbridge.NormalizeTransportKind(string(p.TransportHint)),
			Ticket:        p.Ticket,
			SDPOrEndpoint: p.SDPOrEndpoint,
		})
	}
	_ = s.sendFrame(targetConn, FrameTypeP2PAnswer, p.SessionID, p)
}

func (s *Service) handleP2PICE(ctx context.Context, nc *nodeConn, p protocol.P2pIcePayload) {
	targetConn, ok := s.resolveP2PTargetConn(ctx, nc, p.TargetNodeID)
	if !ok {
		return
	}
	if broker := s.getP2PBroker(); broker != nil && strings.TrimSpace(p.SessionID) != "" {
		_, _ = broker.AddICECandidate(netbridge.P2PSignalFrame{
			Type:          netbridge.FrameTypeP2PICE,
			SessionID:     p.SessionID,
			SpaceID:       nc.spaceID,
			SourceNodeID:  nc.nodeID,
			TargetNodeID:  p.TargetNodeID,
			TransportHint: netbridge.NormalizeTransportKind(string(p.TransportHint)),
			Ticket:        p.Ticket,
			SDPOrEndpoint: p.SDPOrEndpoint,
			SDPMid:        derefStrPtr(p.SDPMid),
			SDPMLineIndex: p.SDPMlineIndex,
		})
	}
	_ = s.sendFrame(targetConn, FrameTypeP2PICE, p.SessionID, p)
}

// --- Runtime Panel Aggregation Support ---

func (s *Service) ListActiveWorkThreadsForChannel(ctx context.Context, channelID, spaceID string) ([]protocol.WorkThreadDto, error) {
	var spaceIDs []string
	if strings.TrimSpace(spaceID) != "" {
		if channelID != "" {
			if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID); err != nil {
				return nil, err
			}
		}
		spaceIDs = []string{strings.TrimSpace(spaceID)}
	} else {
		var err error
		spaceIDs, err = s.cfg.Store.ResolveChannelSpaceIDs(ctx, channelID)
		if err != nil {
			return nil, err
		}
	}
	recs, err := s.cfg.Store.ListWorkThreadsBySpace(ctx, spaceIDs, false)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.WorkThreadDto, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.ToDto())
	}
	return out, nil
}

func derefStrPtr(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}
