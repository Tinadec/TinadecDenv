package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// NodeDispatchRequest is the normalized dispatch payload sent from the Work Center closure engine
// to an online TinadecOffice / TinadecTerminal node over the Unified Node Bus.
type NodeDispatchRequest struct {
	ChannelID        string
	ConversationID   string
	ProjectID        string
	WorkItemID       string
	ThreadID         string
	Title            string
	NodeID           string
	ExecutorKind     protocol.SessionExecutorKind
	ModeSlug         string
	ExternalAgentID  string
	ActorCompanionID string
	ActorUserID      string
	PromptMD         string
}

// NodeDispatchResult captures the live WorkThread & bus dispatch ID returned by OfficeBridge.
type NodeDispatchResult struct {
	ThreadID   string
	DispatchID string
	NodeID     string
}

// NodeSessionDispatcher bridges work.Service to officebridge.Service without package import cycles.
type NodeSessionDispatcher interface {
	DispatchWorkSession(ctx context.Context, req NodeDispatchRequest) (NodeDispatchResult, error)
}

// =============================================================================
// LOOP 1: Real Dispatch Queue Pump + Smart Context Pruning + Background Ticker
// =============================================================================

// StartBackgroundScheduler runs periodic maintenance across active channels:
// lease expiry sweeps, due scheduled_at wakeups, live dispatch queue pumping, and
// proactive Project Assistant alert evaluation.
func (s *Service) StartBackgroundScheduler(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.RunSchedulerTick(ctx)
			}
		}
	}()
}

// RunSchedulerTick executes one deterministic maintenance cycle across all active channels.
func (s *Service) RunSchedulerTick(ctx context.Context) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return
	}
	channels := s.listActiveWorkChannels(ctx)
	nowMs := s.clock()
	for _, chID := range channels {
		_, _ = s.SweepExpiredDispatches(ctx, chID)
		_, _ = s.EvaluateScheduledWakeups(ctx, chID, nowMs)
		_, _ = s.PumpDispatchQueue(ctx, chID)
		_ = s.EvaluateProjectAssistantAlerts(ctx, chID)
	}
}

func (s *Service) listActiveWorkChannels(ctx context.Context) []string {
	h := s.projectDB()
	if h == nil {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0)
	queries := []string{
		`SELECT DISTINCT channel_id FROM projects`,
		`SELECT DISTINCT channel_id FROM work_dispatch_queue WHERE status IN ('queued','claimed','worktree_ready','running')`,
		`SELECT DISTINCT channel_id FROM work_item_wakeups WHERE status = 'pending'`,
	}
	for _, q := range queries {
		rows, err := h.db.QueryContext(ctx, h.q(q))
		if err != nil {
			continue
		}
		for rows.Next() {
			var cid string
			if err := rows.Scan(&cid); err == nil {
				cid = strings.TrimSpace(cid)
				if cid != "" {
					if _, ok := seen[cid]; !ok {
						seen[cid] = struct{}{}
						out = append(out, cid)
					}
				}
			}
		}
		rows.Close()
	}
	return out
}

// SelectOnlineNodeForDispatch resolves the target online node honoring Companion multi-device
// topology (`unified_soul` with preferred nodes + online pool fallback vs `per_device_clone` strict pin).
func (s *Service) SelectOnlineNodeForDispatch(ctx context.Context, channelID, spaceID, requestedNodeID, companionID string) string {
	rt := s.getRuntimeNodeSource()
	if rt == nil {
		return strings.TrimSpace(requestedNodeID)
	}
	nodes, err := rt.ListRuntimeNodes(ctx, channelID, spaceID)
	if err != nil || len(nodes) == 0 {
		return ""
	}
	onlineByID := make(map[string]RuntimeNodeSummary, len(nodes))
	onlineOrder := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if n.Online && !n.Paused {
			onlineByID[n.NodeID] = n
			onlineOrder = append(onlineOrder, n.NodeID)
		}
	}
	if len(onlineOrder) == 0 {
		return ""
	}

	reqNode := strings.TrimSpace(requestedNodeID)
	if reqNode != "" {
		if _, ok := onlineByID[reqNode]; ok {
			return reqNode
		}
	}

	// Consult Companion policy if a companion is involved.
	if cid := strings.TrimSpace(companionID); cid != "" {
		if pol, err := s.getCompanionPolicyRaw(ctx, channelID, cid); err == nil {
			for _, pref := range pol.PreferredNodeIds {
				if _, ok := onlineByID[pref]; ok {
					return pref
				}
			}
			// per_device_clone strictly stays pinned to its preferred node unless fallback explicitly enabled.
			if pol.TopologyMode == protocol.CompanionTopologyModePerDeviceClone && !pol.FallbackToOnlinePool {
				return ""
			}
			if !pol.FallbackToOnlinePool {
				return ""
			}
		}
	}

	// Default: unified soul / online pool fallback picks first online healthy node.
	return onlineOrder[0]
}

// PumpDispatchQueue claims `queued` records in work_dispatch_queue, builds a token-budgeted
// Context Pack, routes to an online node over Unified Node Bus (`session.dispatch`), and syncs
// the resulting thread_id back onto the WorkItem. If no eligible node is online, records stay queued.
func (s *Service) PumpDispatchQueue(ctx context.Context, channelID string) ([]DispatchRecord, error) {
	dispatcher := s.getNodeSessionDispatcher()
	if dispatcher == nil {
		return nil, nil
	}
	statusQueued := protocol.DispatchLifecycleStatusQueued
	queued, err := s.listDispatchesRaw(ctx, channelID, "", &statusQueued)
	if err != nil || len(queued) == 0 {
		return nil, err
	}

	dispatched := make([]DispatchRecord, 0, len(queued))
	for _, rec := range queued {
		proj, err := s.getProjectRaw(ctx, channelID, rec.ProjectID)
		if err != nil {
			continue
		}
		targetNode := s.SelectOnlineNodeForDispatch(ctx, channelID, proj.SpaceID, rec.NodeID, "")
		if targetNode == "" {
			continue
		}

		// Build pruned Context Pack prompt for the WorkItem (or fallback summary).
		title := fmt.Sprintf("Project %s Dispatch", proj.Name)
		prompt := fmt.Sprintf("Execute queued dispatch %s for project %s.", rec.DispatchID, proj.Name)
		convID := "cnv_general"
		actorUserID := "usr_system"
		if rec.WorkItemID != "" {
			if item, iErr := s.store.GetWorkItem(ctx, channelID, rec.WorkItemID); iErr == nil {
				s.hydrateWorkItemDelivery(ctx, channelID, &item)
				title = item.Title
				actorUserID = item.CreatedBy
				if item.SourceConversationID != nil && strings.TrimSpace(*item.SourceConversationID) != "" {
					convID = strings.TrimSpace(*item.SourceConversationID)
				}
				prompt = s.buildPrunedContextPromptRaw(ctx, channelID, item, 6000)
			}
		}
		if cfg, cErr := s.getProjectAssistantConfigRaw(ctx, channelID, proj.ID); cErr == nil && cfg.TargetConversationID != nil && *cfg.TargetConversationID != "" {
			if convID == "cnv_general" {
				convID = *cfg.TargetConversationID
			}
		}

		// Claim -> worktree_ready -> dispatch live over Unified Node Bus -> running.
		if _, err := s.TransitionDispatch(ctx, channelID, rec.DispatchID, TransitionDispatchRequest{
			TargetStatus: protocol.DispatchLifecycleStatusClaimed,
			NodeID:       targetNode,
			LeaseOwner:   targetNode,
		}); err != nil {
			continue
		}
		if _, err := s.TransitionDispatch(ctx, channelID, rec.DispatchID, TransitionDispatchRequest{
			TargetStatus: protocol.DispatchLifecycleStatusWorktreeReady,
			NodeID:       targetNode,
		}); err != nil {
			continue
		}

		res, dErr := dispatcher.DispatchWorkSession(ctx, NodeDispatchRequest{
			ChannelID:      channelID,
			ConversationID: convID,
			ProjectID:      proj.ID,
			WorkItemID:     rec.WorkItemID,
			ThreadID:       rec.ThreadID,
			Title:          title,
			NodeID:         targetNode,
			ExecutorKind:   protocol.SessionExecutorKindTinadecMode,
			ModeSlug:       rec.ModeSlug,
			ActorUserID:    actorUserID,
			PromptMD:       prompt,
		})
		if dErr != nil {
			// Node went offline mid-flight -> gracefully requeue for next pump.
			_, _ = s.TransitionDispatch(ctx, channelID, rec.DispatchID, TransitionDispatchRequest{
				TargetStatus: protocol.DispatchLifecycleStatusBlocked,
				ErrorMessage: dErr.Error(),
			})
			continue
		}

		runningRec, err := s.TransitionDispatch(ctx, channelID, rec.DispatchID, TransitionDispatchRequest{
			TargetStatus: protocol.DispatchLifecycleStatusRunning,
			NodeID:       res.NodeID,
			ThreadID:     res.ThreadID,
		})
		if err == nil {
			dispatched = append(dispatched, runningRec)
		}
	}
	return dispatched, nil
}

// buildPrunedContextPromptRaw assembles a relevance-pruned, character-budgeted Context Pack
// so long-running projects do not blow up token limits when injecting Repo Wiki & Living Memory.
func (s *Service) buildPrunedContextPromptRaw(ctx context.Context, channelID string, item protocol.WorkItemDto, maxChars int) string {
	if maxChars <= 0 {
		maxChars = 6000
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Work Item: %s (%s)\n", item.Title, item.ID)
	if item.IssueKind != nil {
		fmt.Fprintf(&b, "- Kind: %s | Status: %s | Priority: %s\n", *item.IssueKind, item.Status, item.Priority)
	}
	if item.GitBranch != nil && *item.GitBranch != "" {
		fmt.Fprintf(&b, "- Branch: %s\n", *item.GitBranch)
	}
	if item.PreviewURL != nil && *item.PreviewURL != "" {
		fmt.Fprintf(&b, "- Preview URL: %s\n", *item.PreviewURL)
	}
	if item.ProjectID != nil && *item.ProjectID != "" {
		if proj, err := s.getProjectRaw(ctx, channelID, *item.ProjectID); err == nil {
			if proj.RequireSpecReview != nil && *proj.RequireSpecReview {
				b.WriteString("\n> **Spec Gate Required**: Submit a concise plan/spec confirmation before major mutations.\n")
			}
		}
	}
	if strings.TrimSpace(item.DescriptionMD) != "" {
		b.WriteString("\n## Task Description & Review History\n")
		b.WriteString(strings.TrimSpace(item.DescriptionMD))
		b.WriteString("\n")
	}
	if item.ProjectID != nil && *item.ProjectID != "" {
		if cards, err := s.listProjectKnowledgeCardsRaw(ctx, channelID, *item.ProjectID, true); err == nil && len(cards) > 0 {
			b.WriteString("\n## Project Knowledge & Living Memory (Budget-Pruned)\n")
			for _, c := range cards {
				entry := fmt.Sprintf("### [%s] %s\n%s\n\n", c.Kind, c.Title, strings.TrimSpace(c.ContentMD))
				if b.Len()+len(entry) > maxChars {
					break
				}
				b.WriteString(entry)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// =============================================================================
// LOOP 2: Automatic Artifact / Preview Backfill, Living Memory & Repo Wiki Scan
// =============================================================================

// OnNodeSessionArtifact is invoked by OfficeBridge whenever a node emits `session.artifact`.
// It automatically records PR / Preview / Spec / Canvas / Report deliverables in Project Assets
// and backfills `pr_url` and `preview_url` directly onto the linked WorkItem.
func (s *Service) OnNodeSessionArtifact(ctx context.Context, channelID, threadID, dispatchID string, art protocol.SessionArtifactPayload) {
	rec, ok := s.findDispatchByThreadOrID(ctx, channelID, threadID, dispatchID)
	if !ok {
		return
	}
	uri := strings.TrimSpace(art.URIOrBlobID)
	if uri == "" {
		return
	}
	assetKind := protocol.ProjectAssetKindArtifact
	switch art.Kind {
	case protocol.SessionArtifactKindPR:
		assetKind = protocol.ProjectAssetKindPR
	case protocol.SessionArtifactKindCanvasRef:
		assetKind = protocol.ProjectAssetKindCanvas
	default:
		if strings.Contains(strings.ToLower(art.Title), "preview") || (art.Meta != nil && art.Meta["preview_url"] != nil) {
			assetKind = protocol.ProjectAssetKindPreview
		}
	}
	title := strings.TrimSpace(art.Title)
	if title == "" {
		title = fmt.Sprintf("Artifact (%s)", assetKind)
	}
	_ = s.upsertProjectAssetByURI(ctx, channelID, rec.ProjectID, "agent_node", assetKind, title, "Auto-synced from session.artifact", uri, rec.WorkItemID, threadID)

	if rec.WorkItemID != "" {
		patch := WorkItemDeliveryPatch{}
		changed := false
		if assetKind == protocol.ProjectAssetKindPR && validateHTTPURL(uri) == nil {
			u := uri
			patch.PRURL = &u
			changed = true
		}
		if assetKind == protocol.ProjectAssetKindPreview && validateHTTPURL(uri) == nil {
			u := uri
			patch.PreviewURL = &u
			changed = true
		}
		if art.Meta != nil {
			if rawPrev, exists := art.Meta["preview_url"]; exists {
				var pURL string
				if err := json.Unmarshal(rawPrev, &pURL); err == nil && strings.TrimSpace(pURL) != "" && validateHTTPURL(pURL) == nil {
					pTrim := strings.TrimSpace(pURL)
					patch.PreviewURL = &pTrim
					changed = true
					_ = s.upsertProjectAssetByURI(ctx, channelID, rec.ProjectID, "agent_node", protocol.ProjectAssetKindPreview,
						fmt.Sprintf("Live Preview · %s", title), "Auto-detected preview deployment", pTrim, rec.WorkItemID, threadID)
				}
			}
		}
		if changed {
			_ = s.persistWorkItemDeliveryFields(ctx, channelID, rec.WorkItemID, patch)
		}
	}
}

// OnNodeSessionComplete is invoked by OfficeBridge when a node completes a WorkThread run.
// It syncs final artifacts, transitions the linked Dispatch & WorkItem to `in_review`
// (`acceptance_status = pending`), and distills a Living Memory card into project_knowledge_cards.
func (s *Service) OnNodeSessionComplete(ctx context.Context, channelID, threadID, dispatchID, summary string, artifacts []protocol.SessionArtifactPayload) {
	for _, art := range artifacts {
		s.OnNodeSessionArtifact(ctx, channelID, threadID, dispatchID, art)
	}
	rec, ok := s.findDispatchByThreadOrID(ctx, channelID, threadID, dispatchID)
	if !ok {
		return
	}
	if rec.Status == protocol.DispatchLifecycleStatusRunning {
		_, _ = s.TransitionDispatch(ctx, channelID, rec.DispatchID, TransitionDispatchRequest{
			TargetStatus: protocol.DispatchLifecycleStatusInReview,
			Evidence: &DispatchEvidence{
				Summary: strings.TrimSpace(summary),
			},
		})
	}
	if rec.WorkItemID != "" {
		st := protocol.WorkItemStatusInReview
		_, _ = s.store.PatchWorkItem(ctx, channelID, rec.WorkItemID, store.WorkItemPatch{Status: &st}, s.clock())
		acc := protocol.WorkItemAcceptanceStatusPending
		_ = s.persistWorkItemDeliveryFields(ctx, channelID, rec.WorkItemID, WorkItemDeliveryPatch{
			AcceptanceStatus: &acc,
		})
	}
	// Auto-distill Living Memory card if summary is meaningful.
	trimmed := strings.TrimSpace(summary)
	if trimmed != "" && rec.ProjectID != "" {
		if len(trimmed) > 800 {
			trimmed = trimmed[:800] + "..."
		}
		title := fmt.Sprintf("Session Memory (%s)", rec.WorkItemID)
		if rec.WorkItemID == "" {
			title = fmt.Sprintf("Session Memory (%s)", threadID)
		}
		_ = s.insertLivingMemoryRaw(ctx, channelID, rec.ProjectID, "agent_node", title, trimmed, threadID)
	}
}

func (s *Service) recordAcceptanceLivingMemory(ctx context.Context, channelID, actorID string, item protocol.WorkItemDto, decision protocol.WorkItemAcceptanceStatus, comment string) {
	if item.ProjectID == nil || strings.TrimSpace(*item.ProjectID) == "" || strings.TrimSpace(comment) == "" {
		return
	}
	label := "Acceptance Preference"
	if decision == protocol.WorkItemAcceptanceStatusChangesRequested {
		label = "Review Feedback Lesson"
	}
	title := fmt.Sprintf("%s: %s", label, item.Title)
	body := fmt.Sprintf("Decision: `%s` by `%s`\n\n%s", decision, actorID, strings.TrimSpace(comment))
	_ = s.insertLivingMemoryRaw(ctx, channelID, *item.ProjectID, actorID, title, body, item.ID)
}

func (s *Service) insertLivingMemoryRaw(ctx context.Context, channelID, projectID, createdBy, title, contentMD, sourceRef string) error {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	if h == nil {
		return nil
	}
	nowMs := s.clock()
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_knowledge_cards (
			id, project_id, channel_id, kind, title, content_md, source_ref, auto_inject, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`),
		protocol.NewID(protocol.IdPrefixProjectKnowledgeCard), projectID, channelID,
		string(protocol.KnowledgeCardKindLivingMemory), strings.TrimSpace(title), strings.TrimSpace(contentMD),
		strings.TrimSpace(sourceRef), strings.TrimSpace(createdBy), nowMs, nowMs,
	)
	return err
}

func (s *Service) findDispatchByThreadOrID(ctx context.Context, channelID, threadID, dispatchID string) (DispatchRecord, bool) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return DispatchRecord{}, false
	}
	h := s.projectDB()
	if h == nil {
		return DispatchRecord{}, false
	}
	if strings.TrimSpace(threadID) != "" {
		row := h.db.QueryRowContext(ctx, h.q(`
			SELECT dispatch_id, channel_id, project_id, work_item_id, thread_id, node_id, mode_slug, squad_id,
			       worktree_path, git_branch, pr_url, ci_status, status, attempts, max_attempts,
			       lease_owner, lease_expires_at, last_error, evidence_json, created_at, updated_at
			FROM work_dispatch_queue
			WHERE channel_id = ? AND thread_id = ?
			ORDER BY CASE WHEN work_item_id <> '' THEN 0 ELSE 1 END, updated_at DESC LIMIT 1`),
			channelID, strings.TrimSpace(threadID),
		)
		if rec, err := scanDispatchRecord(row); err == nil {
			return rec, true
		}
	}
	if strings.TrimSpace(dispatchID) != "" {
		if rec, err := s.GetDispatch(ctx, channelID, dispatchID); err == nil {
			return rec, true
		}
	}
	return DispatchRecord{}, false
}

// BootstrapProjectRepoWiki dispatches an automated repository scan to an online node
// so Qoder-style Repo Wiki knowledge cards are generated from real source code instead of manual entry.
func (s *Service) BootstrapProjectRepoWiki(ctx context.Context, channelID, actorID, projectID string, req protocol.BootstrapRepoWikiRequest) (protocol.BootstrapRepoWikiResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.BootstrapRepoWikiResponse{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.BootstrapRepoWikiResponse{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.BootstrapRepoWikiResponse{}, err
	}
	if !canWrite {
		return protocol.BootstrapRepoWikiResponse{}, ErrForbidden
	}
	proj, err := s.getProjectRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.BootstrapRepoWikiResponse{}, err
	}
	focus := "entire repository"
	if len(req.FocusPaths) > 0 {
		focus = strings.Join(req.FocusPaths, ", ")
	}
	prompt := fmt.Sprintf(
		"Scan project **%s** (%s) and generate concise Repo Wiki knowledge cards covering: 1) Architecture & Directory Map, 2) Build/Test Commands, 3) Coding & Security Conventions.",
		proj.Name, focus,
	)
	nodeID := derefString(req.NodeID)
	rec, err := s.enqueueDispatchInternal(ctx, cid, EnqueueDispatchRequest{
		ProjectID: proj.ID,
		NodeID:    nodeID,
		ModeSlug:  "plan",
	})
	if err != nil {
		return protocol.BootstrapRepoWikiResponse{}, err
	}

	var resp protocol.BootstrapRepoWikiResponse
	resp.DispatchID = rec.DispatchID
	if dispatcher := s.getNodeSessionDispatcher(); dispatcher != nil {
		targetNode := s.SelectOnlineNodeForDispatch(ctx, cid, proj.SpaceID, nodeID, "")
		if targetNode != "" {
			convID := derefString(req.ConversationID)
			if convID == "" {
				convID = s.pickExecutionConversationID(ctx, cid, actorID, nil)
			}
			_, _ = s.TransitionDispatch(ctx, cid, rec.DispatchID, TransitionDispatchRequest{
				TargetStatus: protocol.DispatchLifecycleStatusClaimed,
				NodeID:       targetNode,
				LeaseOwner:   targetNode,
			})
			_, _ = s.TransitionDispatch(ctx, cid, rec.DispatchID, TransitionDispatchRequest{
				TargetStatus: protocol.DispatchLifecycleStatusWorktreeReady,
				NodeID:       targetNode,
			})
			if live, err := dispatcher.DispatchWorkSession(ctx, NodeDispatchRequest{
				ChannelID:      cid,
				ConversationID: convID,
				ProjectID:      proj.ID,
				Title:          fmt.Sprintf("Repo Wiki Scan: %s", proj.Name),
				NodeID:         targetNode,
				ExecutorKind:   protocol.SessionExecutorKindTinadecMode,
				ModeSlug:       "plan",
				ActorUserID:    actorID,
				PromptMD:       prompt,
			}); err == nil {
				_, _ = s.TransitionDispatch(ctx, cid, rec.DispatchID, TransitionDispatchRequest{
					TargetStatus: protocol.DispatchLifecycleStatusRunning,
					NodeID:       live.NodeID,
					ThreadID:     live.ThreadID,
				})
				t := live.ThreadID
				resp.ThreadID = &t
				resp.DispatchedLive = true
			}
		}
	}
	return resp, nil
}

// =============================================================================
// LOOP 3: Companion Policy Registry (Personal vs Shared, Multi-Device, Memory)
//         + Natural-Language Agent Self-Config Compiler (Compile Diff -> Apply)
// =============================================================================

func (s *Service) ListCompanionPolicies(ctx context.Context, channelID, actorID, projectID string) (protocol.CompanionPoliciesListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.CompanionPoliciesListResponse{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.CompanionPoliciesListResponse{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.CompanionPoliciesListResponse{Items: []protocol.CompanionProfilePolicyDto{}}, nil
	}
	query := `
		SELECT id, channel_id, companion_id, display_name, project_id, owner_user_id, ownership_kind,
		       topology_mode, memory_policy, shared_memory_tags_json, invoke_scope, authorized_user_ids_json,
		       default_mode_slug, allowed_modes_json, allowed_external_agents_json, preferred_node_ids_json,
		       fallback_to_online_pool, preset_kind, persona_summary, created_at, updated_at
		FROM companion_policies
		WHERE channel_id = ?`
	args := []any{cid}
	if pid := strings.TrimSpace(projectID); pid != "" {
		query += ` AND (project_id = ? OR project_id = '')`
		args = append(args, pid)
	}
	query += ` ORDER BY updated_at DESC, created_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(query), args...)
	if err != nil {
		return protocol.CompanionPoliciesListResponse{}, err
	}
	defer rows.Close()
	out := make([]protocol.CompanionProfilePolicyDto, 0)
	for rows.Next() {
		dto, err := scanCompanionPolicy(rows)
		if err != nil {
			return protocol.CompanionPoliciesListResponse{}, err
		}
		out = append(out, dto)
	}
	return protocol.CompanionPoliciesListResponse{Items: out}, rows.Err()
}

func (s *Service) UpsertCompanionPolicy(ctx context.Context, channelID, actorID, companionID string, req protocol.UpsertCompanionPolicyRequest) (protocol.CompanionProfilePolicyDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.CompanionProfilePolicyDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.CompanionProfilePolicyDto{}, err
	}
	compID := strings.TrimSpace(companionID)
	if compID == "" {
		return protocol.CompanionProfilePolicyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "companion_id is required", nil)
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.CompanionProfilePolicyDto{}, err
	}

	cur, existingErr := s.getCompanionPolicyRaw(ctx, cid, compID)
	isNew := errors.Is(existingErr, ErrNotFound)
	if existingErr != nil && !isNew {
		return protocol.CompanionProfilePolicyDto{}, existingErr
	}
	nowMs := s.clock()
	if isNew {
		cur = protocol.CompanionProfilePolicyDto{
			ID:                    protocol.NewID(protocol.IdPrefixCompanionPolicy),
			ChannelID:             cid,
			CompanionID:           compID,
			DisplayName:           compID,
			OwnerUserID:           actorID,
			OwnershipKind:         protocol.CompanionOwnershipKindPersonalMounted,
			TopologyMode:          protocol.CompanionTopologyModeUnifiedSoul,
			MemoryPolicy:          protocol.MemorySharePolicyProjectSharedRead,
			SharedMemoryTags:      []string{},
			InvokeScope:           protocol.AgentInvokeScopeOwnerOnly,
			AuthorizedUserIds:     []string{},
			DefaultModeSlug:       "team",
			AllowedModes:          []string{"solo", "plan", "team", "spec", "review", "correction", "artex"},
			AllowedExternalAgents: []string{},
			PreferredNodeIds:      []string{},
			FallbackToOnlinePool:  true,
			PersonaSummary:        "",
			CreatedAt:             nowMs,
			UpdatedAt:             nowMs,
		}
	}

	// Apply human-readable preset defaults first when preset_kind is specified.
	if req.PresetKind != nil {
		if !req.PresetKind.Valid() {
			return protocol.CompanionProfilePolicyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid preset_kind", nil)
		}
		pk := *req.PresetKind
		cur.PresetKind = &pk
		switch pk {
		case protocol.CompanionPresetKindPersonalCompanion:
			cur.OwnershipKind = protocol.CompanionOwnershipKindPersonalMounted
			cur.TopologyMode = protocol.CompanionTopologyModeUnifiedSoul
			cur.MemoryPolicy = protocol.MemorySharePolicyPrivateOnly
			cur.InvokeScope = protocol.AgentInvokeScopeOwnerOnly
			cur.FallbackToOnlinePool = true
		case protocol.CompanionPresetKindTeamCollabCompanion:
			cur.OwnershipKind = protocol.CompanionOwnershipKindPersonalMounted
			cur.TopologyMode = protocol.CompanionTopologyModeUnifiedSoul
			cur.MemoryPolicy = protocol.MemorySharePolicyProjectSharedRead
			cur.InvokeScope = protocol.AgentInvokeScopeAuthorizedTeammates
			cur.FallbackToOnlinePool = true
		case protocol.CompanionPresetKindProjectSharedAssistant:
			cur.OwnershipKind = protocol.CompanionOwnershipKindProjectShared
			cur.TopologyMode = protocol.CompanionTopologyModeUnifiedSoul
			cur.MemoryPolicy = protocol.MemorySharePolicyBidirectionalProjectSync
			cur.InvokeScope = protocol.AgentInvokeScopeProjectShared
			cur.FallbackToOnlinePool = true
		case protocol.CompanionPresetKindDeviceDedicatedClone:
			cur.OwnershipKind = protocol.CompanionOwnershipKindPersonalMounted
			cur.TopologyMode = protocol.CompanionTopologyModePerDeviceClone
			cur.MemoryPolicy = protocol.MemorySharePolicyPrivateOnly
			cur.InvokeScope = protocol.AgentInvokeScopeOwnerOnly
			cur.FallbackToOnlinePool = false
		}
	}

	// Explicit field overrides always take precedence over preset defaults.
	if req.DisplayName != nil && strings.TrimSpace(*req.DisplayName) != "" {
		cur.DisplayName = strings.TrimSpace(*req.DisplayName)
	}
	if req.ProjectID != nil {
		v := strings.TrimSpace(*req.ProjectID)
		if v == "" {
			cur.ProjectID = nil
		} else {
			cur.ProjectID = &v
		}
	}
	if req.OwnershipKind != nil {
		if !req.OwnershipKind.Valid() {
			return protocol.CompanionProfilePolicyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid ownership_kind", nil)
		}
		cur.OwnershipKind = *req.OwnershipKind
	}
	if req.TopologyMode != nil {
		if !req.TopologyMode.Valid() {
			return protocol.CompanionProfilePolicyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid topology_mode", nil)
		}
		cur.TopologyMode = *req.TopologyMode
	}
	if req.MemoryPolicy != nil {
		if !req.MemoryPolicy.Valid() {
			return protocol.CompanionProfilePolicyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid memory_policy", nil)
		}
		cur.MemoryPolicy = *req.MemoryPolicy
	}
	if req.SharedMemoryTags != nil {
		cur.SharedMemoryTags = nonNilSlice(store.NormalizeStringsSet(req.SharedMemoryTags))
	}
	if req.InvokeScope != nil {
		if !req.InvokeScope.Valid() {
			return protocol.CompanionProfilePolicyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid invoke_scope", nil)
		}
		cur.InvokeScope = *req.InvokeScope
	}
	if req.AuthorizedUserIds != nil {
		cur.AuthorizedUserIds = nonNilSlice(store.NormalizeStringsSet(req.AuthorizedUserIds))
	}
	if req.DefaultModeSlug != nil && strings.TrimSpace(*req.DefaultModeSlug) != "" {
		cur.DefaultModeSlug = strings.ToLower(strings.TrimSpace(*req.DefaultModeSlug))
	}
	if req.AllowedModes != nil {
		cur.AllowedModes = nonNilSlice(store.NormalizeStringsSet(req.AllowedModes))
	}
	if req.AllowedExternalAgents != nil {
		cur.AllowedExternalAgents = nonNilSlice(store.NormalizeStringsSet(req.AllowedExternalAgents))
	}
	if req.PreferredNodeIds != nil {
		cur.PreferredNodeIds = nonNilSlice(store.NormalizeStringsSet(req.PreferredNodeIds))
	}
	if req.FallbackToOnlinePool != nil {
		cur.FallbackToOnlinePool = *req.FallbackToOnlinePool
	}
	if req.PersonaSummary != nil {
		cur.PersonaSummary = strings.TrimSpace(*req.PersonaSummary)
	}
	cur.UpdatedAt = nowMs

	tagsJSON, _ := json.Marshal(cur.SharedMemoryTags)
	authJSON, _ := json.Marshal(cur.AuthorizedUserIds)
	modesJSON, _ := json.Marshal(cur.AllowedModes)
	extJSON, _ := json.Marshal(cur.AllowedExternalAgents)
	nodesJSON, _ := json.Marshal(cur.PreferredNodeIds)
	fbInt := 0
	if cur.FallbackToOnlinePool {
		fbInt = 1
	}
	presetStr := ""
	if cur.PresetKind != nil {
		presetStr = string(*cur.PresetKind)
	}

	h := s.projectDB()
	if isNew {
		_, err = h.db.ExecContext(ctx, h.q(`
			INSERT INTO companion_policies (
				id, channel_id, companion_id, display_name, project_id, owner_user_id, ownership_kind,
				topology_mode, memory_policy, shared_memory_tags_json, invoke_scope, authorized_user_ids_json,
				default_mode_slug, allowed_modes_json, allowed_external_agents_json, preferred_node_ids_json,
				fallback_to_online_pool, preset_kind, persona_summary, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			cur.ID, cur.ChannelID, cur.CompanionID, cur.DisplayName, derefString(cur.ProjectID), cur.OwnerUserID,
			string(cur.OwnershipKind), string(cur.TopologyMode), string(cur.MemoryPolicy), string(tagsJSON),
			string(cur.InvokeScope), string(authJSON), cur.DefaultModeSlug, string(modesJSON), string(extJSON),
			string(nodesJSON), fbInt, presetStr, cur.PersonaSummary, cur.CreatedAt, cur.UpdatedAt,
		)
	} else {
		_, err = h.db.ExecContext(ctx, h.q(`
			UPDATE companion_policies
			SET display_name = ?, project_id = ?, ownership_kind = ?, topology_mode = ?, memory_policy = ?,
			    shared_memory_tags_json = ?, invoke_scope = ?, authorized_user_ids_json = ?, default_mode_slug = ?,
			    allowed_modes_json = ?, allowed_external_agents_json = ?, preferred_node_ids_json = ?,
			    fallback_to_online_pool = ?, preset_kind = ?, persona_summary = ?, updated_at = ?
			WHERE channel_id = ? AND companion_id = ?`),
			cur.DisplayName, derefString(cur.ProjectID), string(cur.OwnershipKind), string(cur.TopologyMode),
			string(cur.MemoryPolicy), string(tagsJSON), string(cur.InvokeScope), string(authJSON),
			cur.DefaultModeSlug, string(modesJSON), string(extJSON), string(nodesJSON), fbInt,
			presetStr, cur.PersonaSummary, cur.UpdatedAt, cid, compID,
		)
	}
	if err != nil {
		return protocol.CompanionProfilePolicyDto{}, err
	}
	return cur, nil
}

func (s *Service) DeleteCompanionPolicy(ctx context.Context, channelID, actorID, companionID string) error {
	if err := s.allowWrite(ctx); err != nil {
		return err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM companion_policies WHERE channel_id = ? AND companion_id = ?`), cid, strings.TrimSpace(companionID))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) getCompanionPolicyRaw(ctx context.Context, channelID, companionID string) (protocol.CompanionProfilePolicyDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.CompanionProfilePolicyDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.CompanionProfilePolicyDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, channel_id, companion_id, display_name, project_id, owner_user_id, ownership_kind,
		       topology_mode, memory_policy, shared_memory_tags_json, invoke_scope, authorized_user_ids_json,
		       default_mode_slug, allowed_modes_json, allowed_external_agents_json, preferred_node_ids_json,
		       fallback_to_online_pool, preset_kind, persona_summary, created_at, updated_at
		FROM companion_policies
		WHERE channel_id = ? AND companion_id = ?`),
		channelID, strings.TrimSpace(companionID),
	)
	dto, err := scanCompanionPolicy(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.CompanionProfilePolicyDto{}, ErrNotFound
	}
	return dto, err
}

func scanCompanionPolicy(sc sqlRowScanner) (protocol.CompanionProfilePolicyDto, error) {
	var dto protocol.CompanionProfilePolicyDto
	var projID, ownKind, topMode, memPol, tagsJSON, invScope, authJSON, modesJSON, extJSON, nodesJSON, presetStr string
	var fbInt int
	err := sc.Scan(
		&dto.ID, &dto.ChannelID, &dto.CompanionID, &dto.DisplayName, &projID, &dto.OwnerUserID, &ownKind,
		&topMode, &memPol, &tagsJSON, &invScope, &authJSON, &dto.DefaultModeSlug, &modesJSON, &extJSON,
		&nodesJSON, &fbInt, &presetStr, &dto.PersonaSummary, &dto.CreatedAt, &dto.UpdatedAt,
	)
	if err != nil {
		return protocol.CompanionProfilePolicyDto{}, err
	}
	if strings.TrimSpace(projID) != "" {
		v := strings.TrimSpace(projID)
		dto.ProjectID = &v
	}
	dto.OwnershipKind = protocol.CompanionOwnershipKind(ownKind)
	dto.TopologyMode = protocol.CompanionTopologyMode(topMode)
	dto.MemoryPolicy = protocol.MemorySharePolicy(memPol)
	dto.InvokeScope = protocol.AgentInvokeScope(invScope)
	dto.FallbackToOnlinePool = fbInt != 0
	if strings.TrimSpace(presetStr) != "" {
		pk := protocol.CompanionPresetKind(strings.TrimSpace(presetStr))
		dto.PresetKind = &pk
	}
	dto.SharedMemoryTags = decodeStringSliceJSON(tagsJSON)
	dto.AuthorizedUserIds = decodeStringSliceJSON(authJSON)
	dto.AllowedModes = decodeStringSliceJSON(modesJSON)
	dto.AllowedExternalAgents = decodeStringSliceJSON(extJSON)
	dto.PreferredNodeIds = decodeStringSliceJSON(nodesJSON)
	return dto, nil
}

func decodeStringSliceJSON(raw string) []string {
	var out []string
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	if out == nil {
		return []string{}
	}
	return out
}

// CompileAgentConfig deterministically compiles a natural-language user instruction
// (Chinese or English) into a previewable ConfigDiffEntryDto[] plan covering Companion Policy,
// Project Governance, and Project Assistant alerting (Doc 08 Tier-2 Self-Configuration).
func (s *Service) CompileAgentConfig(ctx context.Context, channelID, actorID string, req protocol.CompileAgentConfigRequest) (protocol.CompileAgentConfigResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.CompileAgentConfigResponse{}, err
	}
	text := strings.TrimSpace(req.InstructionText)
	if text == "" {
		return protocol.CompileAgentConfigResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "instruction_text is required", nil)
	}
	lower := strings.ToLower(text)

	diffs := make([]protocol.ConfigDiffEntryDto, 0)
	var compPatch protocol.UpsertCompanionPolicyRequest
	hasCompPatch := false
	var projPatch protocol.PatchProjectRequest
	hasProjPatch := false
	var asstPatch protocol.PatchProjectAssistantConfigRequest
	hasAsstPatch := false

	compID := derefString(req.CompanionID)
	projID := derefString(req.ProjectID)
	if compID == "" && projID != "" {
		compID = "cmp_proj_" + projID
	} else if compID == "" {
		compID = "cmp_default"
	}

	var curComp *protocol.CompanionProfilePolicyDto
	if c, err := s.getCompanionPolicyRaw(ctx, cid, compID); err == nil {
		curComp = &c
	}
	curCompStr := func(getter func(*protocol.CompanionProfilePolicyDto) string, fallback string) string {
		if curComp == nil {
			return fallback
		}
		return getter(curComp)
	}

	// 1. Companion Ownership & Invoke Scope
	if containsAny(lower, "项目共享", "团队共享", "项目助理", "project_shared", "shared assistant", "全员可调") {
		own := protocol.CompanionOwnershipKindProjectShared
		inv := protocol.AgentInvokeScopeProjectShared
		compPatch.OwnershipKind = &own
		compPatch.InvokeScope = &inv
		hasCompPatch = true
		diffs = append(diffs,
			protocol.ConfigDiffEntryDto{Target: "companion", Field: "ownership_kind", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.OwnershipKind) }, "personal_mounted"), AfterValue: string(own), Reason: "Configured as project-shared companion"},
			protocol.ConfigDiffEntryDto{Target: "companion", Field: "invoke_scope", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.InvokeScope) }, "owner_only"), AfterValue: string(inv), Reason: "Project teammates can invoke directly"},
		)
	} else if containsAny(lower, "授权", "同事", "authorized_teammates", "teammates") {
		inv := protocol.AgentInvokeScopeAuthorizedTeammates
		compPatch.InvokeScope = &inv
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "invoke_scope", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.InvokeScope) }, "owner_only"), AfterValue: string(inv), Reason: "Allow authorized teammates to invoke"})
	} else if containsAny(lower, "仅我", "仅主人", "私人", "owner_only", "private companion") {
		own := protocol.CompanionOwnershipKindPersonalMounted
		inv := protocol.AgentInvokeScopeOwnerOnly
		compPatch.OwnershipKind = &own
		compPatch.InvokeScope = &inv
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "invoke_scope", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.InvokeScope) }, "owner_only"), AfterValue: string(inv), Reason: "Restricted to owner invocation"})
	}

	// 2. Multi-Device Topology
	if containsAny(lower, "独立分身", "按设备独立", "绑定单机", "per_device_clone", "dedicated machine", "单机专职") {
		topo := protocol.CompanionTopologyModePerDeviceClone
		fb := false
		compPatch.TopologyMode = &topo
		compPatch.FallbackToOnlinePool = &fb
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "topology_mode", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.TopologyMode) }, "unified_soul"), AfterValue: string(topo), Reason: "Dedicated per-device clone pinned to target host"})
	} else if containsAny(lower, "统一灵魂", "共用一个灵魂", "多设备漫游", "离线就切", "unified_soul", "roaming") {
		topo := protocol.CompanionTopologyModeUnifiedSoul
		fb := true
		compPatch.TopologyMode = &topo
		compPatch.FallbackToOnlinePool = &fb
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "topology_mode", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.TopologyMode) }, "unified_soul"), AfterValue: string(topo), Reason: "Unified soul with automatic online node failover"})
	}

	// 3. Memory Sharing Boundary
	if containsAny(lower, "双向同步", "双向共享", "bidirectional") {
		mp := protocol.MemorySharePolicyBidirectionalProjectSync
		compPatch.MemoryPolicy = &mp
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "memory_policy", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.MemoryPolicy) }, "project_shared_read"), AfterValue: string(mp), Reason: "Bidirectional sync between companion and project living memory"})
	} else if containsAny(lower, "不共享", "私密记忆", "private_only", "别碰私人") && !containsAny(lower, "共享给项目", "项目笔记", "project_shared") {
		mp := protocol.MemorySharePolicyPrivateOnly
		compPatch.MemoryPolicy = &mp
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "memory_policy", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.MemoryPolicy) }, "project_shared_read"), AfterValue: string(mp), Reason: "Keep memory strictly local/private"})
	} else if containsAny(lower, "共享给项目", "项目笔记", "只读项目记忆", "project_shared_read", "share memory") {
		mp := protocol.MemorySharePolicyProjectSharedRead
		compPatch.MemoryPolicy = &mp
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "memory_policy", BeforeValue: curCompStr(func(c *protocol.CompanionProfilePolicyDto) string { return string(c.MemoryPolicy) }, "private_only"), AfterValue: string(mp), Reason: "Share project-scoped context while isolating private notes"})
	}

	// 4. Modes & External CLIs (including ArtEx autonomous exploration!)
	detectedModes := make([]string, 0)
	for _, m := range []string{"solo", "plan", "team", "spec", "review", "correction", "artex"} {
		if strings.Contains(lower, m) {
			detectedModes = append(detectedModes, m)
		}
	}
	if len(detectedModes) > 0 {
		compPatch.AllowedModes = detectedModes
		def := detectedModes[0]
		compPatch.DefaultModeSlug = &def
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "allowed_modes", BeforeValue: strings.Join(curCompModes(curComp), ","), AfterValue: strings.Join(detectedModes, ","), Reason: "Enabled requested TinadecCore execution modes"})
	}
	detectedCLIs := make([]string, 0)
	if containsAny(lower, "claude code", "claude_code") {
		detectedCLIs = append(detectedCLIs, "claude_code")
	}
	if strings.Contains(lower, "codex") {
		detectedCLIs = append(detectedCLIs, "codex")
	}
	if strings.Contains(lower, "opencode") {
		detectedCLIs = append(detectedCLIs, "opencode")
	}
	if len(detectedCLIs) > 0 {
		compPatch.AllowedExternalAgents = detectedCLIs
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "companion", Field: "allowed_external_agents", BeforeValue: "(unchanged)", AfterValue: strings.Join(detectedCLIs, ","), Reason: "Allowed external CLI runtimes"})
	}

	// 5. Project Governance & Spec Gate
	if projID != "" {
		if containsAny(lower, "严谨模式", "structured", "严格治理") {
			g := protocol.ProjectGovernanceModeStructured
			projPatch.GovernanceMode = &g
			hasProjPatch = true
			diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "project", Field: "governance_mode", BeforeValue: "lightweight", AfterValue: string(g), Reason: "Switched project to Structured governance"})
		} else if containsAny(lower, "轻量模式", "lightweight") {
			g := protocol.ProjectGovernanceModeLightweight
			projPatch.GovernanceMode = &g
			hasProjPatch = true
			diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "project", Field: "governance_mode", BeforeValue: "structured", AfterValue: string(g), Reason: "Switched project to Lightweight governance"})
		}
		if containsAny(lower, "spec", "方案评审", "先评审方案", "require_spec_review") {
			t := true
			projPatch.RequireSpecReview = &t
			hasProjPatch = true
			diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "project", Field: "require_spec_review", BeforeValue: "false", AfterValue: "true", Reason: "Enabled Spec review gate before major implementation"})
		}
		if containsAny(lower, "ci 失败", "ci失败", "ci fail", "阻塞", "提醒", "汇报", "简报", "digest") {
			en := true
			ciAlert := true
			asstPatch.Enabled = &en
			asstPatch.AlertOnCIFailed = &ciAlert
			hasAsstPatch = true
			diffs = append(diffs, protocol.ConfigDiffEntryDto{Target: "assistant", Field: "alert_on_ci_failed", BeforeValue: "false", AfterValue: "true", Reason: "Enabled proactive Project Assistant alerts"})
		}
	}

	// Fallback helpful summary if no specific keyword triggered: default to team_collab_companion preview
	if len(diffs) == 0 {
		pk := protocol.CompanionPresetKindTeamCollabCompanion
		compPatch.PresetKind = &pk
		hasCompPatch = true
		diffs = append(diffs, protocol.ConfigDiffEntryDto{
			Target: "companion", Field: "preset_kind", BeforeValue: "(custom)", AfterValue: string(pk),
			Reason: "Applied Team Collaboration Companion preset based on instruction",
		})
	}

	var resp protocol.CompileAgentConfigResponse
	resp.PlanID = protocol.NewID(protocol.IdPrefixConfigPlan)
	resp.Diffs = diffs
	if compID != "" {
		c := compID
		resp.CompanionID = &c
	}
	if projID != "" {
		p := projID
		resp.ProjectID = &p
		if hasCompPatch && compPatch.ProjectID == nil {
			compPatch.ProjectID = &p
		}
	}
	if hasCompPatch {
		resp.CompiledCompanionPolicy = &compPatch
	}
	if hasProjPatch {
		resp.CompiledProjectPatch = &projPatch
	}
	if hasAsstPatch {
		resp.CompiledAssistantConfig = &asstPatch
	}
	var sb strings.Builder
	sb.WriteString("### Compiled Configuration Diff Preview\n")
	for _, d := range diffs {
		fmt.Fprintf(&sb, "- **%s.%s**: `%s` -> `%s` (%s)\n", d.Target, d.Field, d.BeforeValue, d.AfterValue, d.Reason)
	}
	resp.SummaryMD = strings.TrimSpace(sb.String())
	return resp, nil
}

// ApplyAgentConfig atomically applies a confirmed Tier-2 compiled configuration plan.
func (s *Service) ApplyAgentConfig(ctx context.Context, channelID, actorID string, req protocol.ApplyAgentConfigRequest) (protocol.ApplyAgentConfigResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ApplyAgentConfigResponse{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ApplyAgentConfigResponse{}, err
	}
	var resp protocol.ApplyAgentConfigResponse
	resp.Ok = true
	resp.AppliedTargets = []string{}

	if req.CompiledCompanionPolicy != nil {
		compID := derefString(req.CompanionID)
		if compID == "" {
			compID = "cmp_default"
		}
		pol, err := s.UpsertCompanionPolicy(ctx, cid, actorID, compID, *req.CompiledCompanionPolicy)
		if err != nil {
			return protocol.ApplyAgentConfigResponse{}, err
		}
		resp.CompanionPolicy = &pol
		resp.AppliedTargets = append(resp.AppliedTargets, "companion")
	}
	if req.CompiledProjectPatch != nil && req.ProjectID != nil && strings.TrimSpace(*req.ProjectID) != "" {
		proj, err := s.PatchProject(ctx, cid, actorID, *req.ProjectID, *req.CompiledProjectPatch)
		if err != nil {
			return protocol.ApplyAgentConfigResponse{}, err
		}
		resp.Project = &proj
		resp.AppliedTargets = append(resp.AppliedTargets, "project")
	}
	if req.CompiledAssistantConfig != nil && req.ProjectID != nil && strings.TrimSpace(*req.ProjectID) != "" {
		cfg, err := s.PatchProjectAssistantConfig(ctx, cid, actorID, *req.ProjectID, *req.CompiledAssistantConfig)
		if err != nil {
			return protocol.ApplyAgentConfigResponse{}, err
		}
		resp.AssistantConfig = &cfg
		resp.AppliedTargets = append(resp.AppliedTargets, "assistant")
	}
	return resp, nil
}

func curCompModes(c *protocol.CompanionProfilePolicyDto) []string {
	if c == nil || len(c.AllowedModes) == 0 {
		return []string{"team"}
	}
	return c.AllowedModes
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// =============================================================================
// LOOP 4: Live Squad Orchestration & Proactive Project Assistant Alerts
// =============================================================================

// TriggerProjectSquadDispatch routes a `@Squad` invocation to the Squad Leader with full
// squad roster + Context Pack, enqueues on the Dispatch Queue, and immediately live-dispatches
// over the Unified Node Bus when an eligible node is online.
func (s *Service) TriggerProjectSquadDispatch(ctx context.Context, channelID, actorID, projectID, squadID string, req protocol.TriggerSquadDispatchRequest) (protocol.TriggerSquadDispatchResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.TriggerSquadDispatchResponse{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.TriggerSquadDispatchResponse{}, err
	}
	proj, err := s.getProjectRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.TriggerSquadDispatchResponse{}, err
	}
	squad, err := s.getProjectSquadRaw(ctx, cid, proj.ID, squadID)
	if err != nil {
		return protocol.TriggerSquadDispatchResponse{}, err
	}
	prompt := strings.TrimSpace(req.PromptMD)
	if prompt == "" {
		return protocol.TriggerSquadDispatchResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "prompt_md is required", nil)
	}

	modeSlug := derefString(req.ModeSlug)
	if modeSlug == "" {
		modeSlug = proj.DefaultModeSlug
		if modeSlug == "" {
			modeSlug = "team"
		}
	}
	workItemID := derefString(req.WorkItemID)
	var existingThreadID string
	var ctxSection string
	if workItemID != "" {
		if item, iErr := s.store.GetWorkItem(ctx, cid, workItemID); iErr == nil {
			s.hydrateWorkItemDelivery(ctx, cid, &item)
			existingThreadID = derefString(item.LinkedThreadID)
			ctxSection = s.buildPrunedContextPromptRaw(ctx, cid, item, 4500)
		}
	}

	orchestrationPrompt := fmt.Sprintf(
		"# Squad Dispatch: %s (%s)\n- Leader: %s\n- Members: %s\n- Invoke Scope: %s\n\n## Goal\n%s",
		squad.Name, squad.RoleKind, squad.LeaderID, strings.Join(squad.MemberRefs, ", "), squad.InvokeScope, prompt,
	)
	if ctxSection != "" {
		orchestrationPrompt += "\n\n---\n" + ctxSection
	}

	rec, err := s.enqueueDispatchInternal(ctx, cid, EnqueueDispatchRequest{
		ProjectID:  proj.ID,
		WorkItemID: workItemID,
		ThreadID:   existingThreadID,
		NodeID:     derefString(req.NodeID),
		ModeSlug:   modeSlug,
		SquadID:    squad.ID,
	})
	if err != nil {
		return protocol.TriggerSquadDispatchResponse{}, err
	}

	resp := protocol.TriggerSquadDispatchResponse{
		DispatchID: rec.DispatchID,
		SquadID:    squad.ID,
		LeaderID:   squad.LeaderID,
		Status:     rec.Status,
	}

	if dispatcher := s.getNodeSessionDispatcher(); dispatcher != nil {
		targetNode := s.SelectOnlineNodeForDispatch(ctx, cid, proj.SpaceID, derefString(req.NodeID), squad.LeaderID)
		if targetNode != "" {
			convID := derefString(req.ConversationID)
			if convID == "" {
				convID = s.pickExecutionConversationID(ctx, cid, actorID, nil)
			}
			_, _ = s.TransitionDispatch(ctx, cid, rec.DispatchID, TransitionDispatchRequest{
				TargetStatus: protocol.DispatchLifecycleStatusClaimed,
				NodeID:       targetNode,
				LeaseOwner:   targetNode,
			})
			_, _ = s.TransitionDispatch(ctx, cid, rec.DispatchID, TransitionDispatchRequest{
				TargetStatus: protocol.DispatchLifecycleStatusWorktreeReady,
				NodeID:       targetNode,
			})
			live, lErr := dispatcher.DispatchWorkSession(ctx, NodeDispatchRequest{
				ChannelID:        cid,
				ConversationID:   convID,
				ProjectID:        proj.ID,
				WorkItemID:       workItemID,
				ThreadID:         existingThreadID,
				Title:            fmt.Sprintf("[%s] %s", squad.Name, truncateTitle(prompt, 48)),
				NodeID:           targetNode,
				ExecutorKind:     protocol.SessionExecutorKindTinadecMode,
				ModeSlug:         modeSlug,
				ActorCompanionID: squad.LeaderID,
				ActorUserID:      actorID,
				PromptMD:         orchestrationPrompt,
			})
			if lErr == nil {
				_, _ = s.TransitionDispatch(ctx, cid, rec.DispatchID, TransitionDispatchRequest{
					TargetStatus: protocol.DispatchLifecycleStatusRunning,
					NodeID:       live.NodeID,
					ThreadID:     live.ThreadID,
				})
				t := live.ThreadID
				n := live.NodeID
				resp.ThreadID = &t
				resp.NodeID = &n
				resp.Status = protocol.DispatchLifecycleStatusRunning
				resp.DispatchedLive = true
			}
		}
	}
	return resp, nil
}

func truncateTitle(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "..."
}

func (s *Service) GetProjectAssistantConfig(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectAssistantConfigDto, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	return s.getProjectAssistantConfigRaw(ctx, cid, projectID)
}

func (s *Service) getProjectAssistantConfigRaw(ctx context.Context, channelID, projectID string) (protocol.ProjectAssistantConfigDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return defaultAssistantConfig(channelID, projectID, s.clock()), nil
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT project_id, channel_id, enabled, assistant_companion_id, target_conversation_id,
		       alert_on_ci_failed, alert_on_blocked_minutes, alert_on_pending_acceptance,
		       daily_digest_cron, last_notified_at, updated_at
		FROM project_assistant_configs
		WHERE channel_id = ? AND project_id = ?`),
		channelID, projectID,
	)
	var dto protocol.ProjectAssistantConfigDto
	var enInt, ciInt int
	var compID, convID string
	err := row.Scan(
		&dto.ProjectID, &dto.ChannelID, &enInt, &compID, &convID,
		&ciInt, &dto.AlertOnBlockedMinutes, &dto.AlertOnPendingAcceptance,
		&dto.DailyDigestCron, &dto.LastNotifiedAt, &dto.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultAssistantConfig(channelID, projectID, s.clock()), nil
	}
	if err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	dto.Enabled = enInt != 0
	dto.AlertOnCIFailed = ciInt != 0
	if strings.TrimSpace(compID) != "" {
		v := strings.TrimSpace(compID)
		dto.AssistantCompanionID = &v
	}
	if strings.TrimSpace(convID) != "" {
		v := strings.TrimSpace(convID)
		dto.TargetConversationID = &v
	}
	return dto, nil
}

func defaultAssistantConfig(channelID, projectID string, nowMs int64) protocol.ProjectAssistantConfigDto {
	return protocol.ProjectAssistantConfigDto{
		ProjectID:                projectID,
		ChannelID:                channelID,
		Enabled:                  true,
		AlertOnCIFailed:          true,
		AlertOnBlockedMinutes:    120,
		AlertOnPendingAcceptance: 3,
		DailyDigestCron:          "",
		LastNotifiedAt:           0,
		UpdatedAt:                nowMs,
	}
}

func (s *Service) PatchProjectAssistantConfig(ctx context.Context, channelID, actorID, projectID string, req protocol.PatchProjectAssistantConfigRequest) (protocol.ProjectAssistantConfigDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	if !canWrite {
		return protocol.ProjectAssistantConfigDto{}, ErrForbidden
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	cur, err := s.getProjectAssistantConfigRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	if req.Enabled != nil {
		cur.Enabled = *req.Enabled
	}
	if req.AssistantCompanionID != nil {
		v := strings.TrimSpace(*req.AssistantCompanionID)
		if v == "" {
			cur.AssistantCompanionID = nil
		} else {
			cur.AssistantCompanionID = &v
		}
	}
	if req.TargetConversationID != nil {
		v := strings.TrimSpace(*req.TargetConversationID)
		if v == "" {
			cur.TargetConversationID = nil
		} else {
			cur.TargetConversationID = &v
		}
	}
	if req.AlertOnCIFailed != nil {
		cur.AlertOnCIFailed = *req.AlertOnCIFailed
	}
	if req.AlertOnBlockedMinutes != nil && *req.AlertOnBlockedMinutes >= 0 {
		cur.AlertOnBlockedMinutes = *req.AlertOnBlockedMinutes
	}
	if req.AlertOnPendingAcceptance != nil && *req.AlertOnPendingAcceptance >= 0 {
		cur.AlertOnPendingAcceptance = *req.AlertOnPendingAcceptance
	}
	if req.DailyDigestCron != nil {
		cur.DailyDigestCron = strings.TrimSpace(*req.DailyDigestCron)
	}
	cur.UpdatedAt = s.clock()
	if err := s.saveProjectAssistantConfigRaw(ctx, cur); err != nil {
		return protocol.ProjectAssistantConfigDto{}, err
	}
	return cur, nil
}

func (s *Service) saveProjectAssistantConfigRaw(ctx context.Context, cfg protocol.ProjectAssistantConfigDto) error {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	if h == nil {
		return nil
	}
	enInt, ciInt := 0, 0
	if cfg.Enabled {
		enInt = 1
	}
	if cfg.AlertOnCIFailed {
		ciInt = 1
	}
	res, err := h.db.ExecContext(ctx, h.q(`
		UPDATE project_assistant_configs
		SET enabled = ?, assistant_companion_id = ?, target_conversation_id = ?,
		    alert_on_ci_failed = ?, alert_on_blocked_minutes = ?, alert_on_pending_acceptance = ?,
		    daily_digest_cron = ?, last_notified_at = ?, updated_at = ?
		WHERE channel_id = ? AND project_id = ?`),
		enInt, derefString(cfg.AssistantCompanionID), derefString(cfg.TargetConversationID),
		ciInt, cfg.AlertOnBlockedMinutes, cfg.AlertOnPendingAcceptance,
		cfg.DailyDigestCron, cfg.LastNotifiedAt, cfg.UpdatedAt, cfg.ChannelID, cfg.ProjectID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_assistant_configs (
			project_id, channel_id, enabled, assistant_companion_id, target_conversation_id,
			alert_on_ci_failed, alert_on_blocked_minutes, alert_on_pending_acceptance,
			daily_digest_cron, last_notified_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		cfg.ProjectID, cfg.ChannelID, enInt, derefString(cfg.AssistantCompanionID), derefString(cfg.TargetConversationID),
		ciInt, cfg.AlertOnBlockedMinutes, cfg.AlertOnPendingAcceptance,
		cfg.DailyDigestCron, cfg.LastNotifiedAt, cfg.UpdatedAt,
	)
	return err
}

// PostProjectAssistantDigest posts the current Project Assistant Health Digest directly into
// the project's configured IM conversation (via IMBridge) so teammates see actionable status in chat.
func (s *Service) PostProjectAssistantDigest(ctx context.Context, channelID, actorID, projectID string) (protocol.PostAssistantDigestResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.PostAssistantDigestResponse{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.PostAssistantDigestResponse{}, err
	}
	digest, err := s.GetProjectAssistantDigest(ctx, cid, actorID, projectID)
	if err != nil {
		return protocol.PostAssistantDigestResponse{}, err
	}
	cfg, _ := s.getProjectAssistantConfigRaw(ctx, cid, projectID)
	convID := derefString(cfg.TargetConversationID)
	if convID == "" {
		convID = s.pickExecutionConversationID(ctx, cid, actorID, nil)
	}
	resp := protocol.PostAssistantDigestResponse{
		Posted:         false,
		ConversationID: convID,
		Digest:         digest,
	}
	if imBridge := s.getIMBridge(); imBridge != nil && convID != "" {
		body := digest.SummaryMD
		if len(digest.Highlights) > 0 {
			body += "\n\n**Highlights**\n- " + strings.Join(digest.Highlights, "\n- ")
		}
		senderID := actorID
		if cfg.AssistantCompanionID != nil && *cfg.AssistantCompanionID != "" {
			senderID = *cfg.AssistantCompanionID
		}
		msg, err := imBridge.PostSystemOrAgentMessage(ctx, im.SystemMessageParams{
			ChannelID:    cid,
			Conversation: convID,
			SenderKind:   protocol.MessageSenderKindAgent,
			SenderID:     senderID,
			ClientMsgID:  protocol.NewID("asst_"),
			Kind:         protocol.MessageKindAgentReport,
			BodyText:     body,
			PayloadJSON:  map[string]json.RawMessage{},
		})
		if err == nil {
			resp.Posted = true
			mid := msg.ID
			resp.MessageID = &mid
			cfg.LastNotifiedAt = s.clock()
			cfg.UpdatedAt = cfg.LastNotifiedAt
			_ = s.saveProjectAssistantConfigRaw(ctx, cfg)
		}
	}
	return resp, nil
}

// EvaluateProjectAssistantAlerts checks all projects in channelID for threshold breaches
// (CI failures, blocked items, pending acceptance backlog) and emits deduplicated proactive chat alerts.
func (s *Service) EvaluateProjectAssistantAlerts(ctx context.Context, channelID string) error {
	if s.getIMBridge() == nil {
		return nil
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	if h == nil {
		return nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT project_id FROM project_assistant_configs WHERE channel_id = ? AND enabled = 1`),
		channelID,
	)
	if err != nil {
		return err
	}
	var projIDs []string
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err == nil && strings.TrimSpace(pid) != "" {
			projIDs = append(projIDs, strings.TrimSpace(pid))
		}
	}
	rows.Close()

	nowMs := s.clock()
	const cooldownMs = int64(30 * 60 * 1000) // 30m anti-spam cooldown
	for _, pid := range projIDs {
		cfg, err := s.getProjectAssistantConfigRaw(ctx, channelID, pid)
		if err != nil || !cfg.Enabled || (cfg.LastNotifiedAt > 0 && nowMs-cfg.LastNotifiedAt < cooldownMs) {
			continue
		}
		convID := derefString(cfg.TargetConversationID)
		if convID == "" {
			continue
		}
		// Count project items directly via store/delivery columns without requiring an actor session.
		members, err := s.store.ListChannelMembers(ctx, channelID)
		if err != nil || len(members) == 0 {
			continue
		}
		actorID := members[0].UserID
		digest, err := s.GetProjectAssistantDigest(ctx, channelID, actorID, pid)
		if err != nil {
			continue
		}
		shouldAlert := (cfg.AlertOnCIFailed && digest.FailingCICount > 0) ||
			(cfg.AlertOnPendingAcceptance > 0 && digest.PendingAcceptanceCount >= cfg.AlertOnPendingAcceptance) ||
			digest.BlockedCount > 0
		if !shouldAlert {
			continue
		}
		_, _ = s.PostProjectAssistantDigest(ctx, channelID, actorID, pid)
	}
	return nil
}

// =============================================================================
// LOOP 5: Real External Issue Tracker Inbound Webhook Sync (Jira / Linear)
// =============================================================================

// HandleIssueTrackerWebhook routes inbound external issue tracker webhooks through the
// compile-time IssueTrackerRegistry (zero provider switches), idempotently creating or
// updating the corresponding Denv WorkItem and syncing its external link as a Project Asset.
func (s *Service) HandleIssueTrackerWebhook(ctx context.Context, channelID, actorID, provider, projectID string, headers map[string]string, body []byte) (protocol.IssueTrackerWebhookSyncResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.IssueTrackerWebhookSyncResponse{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.IssueTrackerWebhookSyncResponse{}, err
	}
	proj, err := s.getProjectRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.IssueTrackerWebhookSyncResponse{}, err
	}
	conn, ok := s.IssueTrackers().Get(provider)
	if !ok {
		return protocol.IssueTrackerWebhookSyncResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported issue tracker provider: "+provider, nil)
	}
	evt, err := conn.ParseWebhookEvent(headers, body)
	if err != nil {
		return protocol.IssueTrackerWebhookSyncResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid webhook payload", err)
	}
	extKey := strings.TrimSpace(evt.ExternalKey)
	if extKey == "" {
		extKey = strings.TrimSpace(evt.ExternalID)
	}
	if extKey == "" {
		return protocol.IssueTrackerWebhookSyncResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "missing external issue key", nil)
	}

	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.IssueTrackerWebhookSyncResponse{}, err
	}
	h := s.projectDB()
	var existingID string
	if h != nil {
		_ = h.db.QueryRowContext(ctx, h.q(`
			SELECT id FROM work_items
			WHERE channel_id = ? AND project_id = ? AND external_tracker_provider = ? AND external_tracker_key = ?
			LIMIT 1`),
			cid, proj.ID, conn.ID(), extKey,
		).Scan(&existingID)
	}

	var item protocol.WorkItemDto
	created := false
	if existingID != "" {
		st := evt.MappedStatus
		patchReq := protocol.PatchWorkItemRequest{Status: &st}
		if strings.TrimSpace(evt.Title) != "" {
			t := fmt.Sprintf("[%s] %s", extKey, strings.TrimSpace(evt.Title))
			patchReq.Title = &t
		}
		if strings.TrimSpace(evt.DescriptionMD) != "" {
			d := strings.TrimSpace(evt.DescriptionMD)
			patchReq.DescriptionMD = &d
		}
		item, err = s.PatchWorkItem(ctx, cid, actorID, existingID, patchReq)
		if err != nil {
			return protocol.IssueTrackerWebhookSyncResponse{}, err
		}
	} else {
		title := strings.TrimSpace(evt.Title)
		if title == "" {
			title = extKey
		}
		fullTitle := fmt.Sprintf("[%s] %s", extKey, title)
		st := evt.MappedStatus
		desc := strings.TrimSpace(evt.DescriptionMD)
		item, err = s.CreateWorkItem(ctx, cid, actorID, protocol.CreateWorkItemRequest{
			Title:         fullTitle,
			DescriptionMD: &desc,
			Status:        &st,
			ProjectID:     &proj.ID,
			Labels:        []string{conn.ID(), extKey},
		})
		if err != nil {
			return protocol.IssueTrackerWebhookSyncResponse{}, err
		}
		if h != nil {
			_, _ = h.db.ExecContext(ctx, h.q(`
				UPDATE work_items SET external_tracker_provider = ?, external_tracker_key = ?
				WHERE channel_id = ? AND id = ?`),
				conn.ID(), extKey, cid, item.ID,
			)
		}
		created = true
	}

	if strings.TrimSpace(evt.ExternalURL) != "" {
		_ = s.upsertProjectAssetByURI(ctx, cid, proj.ID, actorID, protocol.ProjectAssetKindDoc,
			fmt.Sprintf("%s %s", conn.Name(), extKey), "Synced external issue tracker link", strings.TrimSpace(evt.ExternalURL), item.ID, "")
	}

	return protocol.IssueTrackerWebhookSyncResponse{
		Provider:    conn.ID(),
		ExternalKey: extKey,
		WorkItem:    item,
		Created:     created,
	}, nil
}
