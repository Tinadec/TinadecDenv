package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// WorkThreadArchiverFunc optionally archives or unarchives a linked WorkThread when
// a WorkItem passes human acceptance review (HiFox review loop -> clean thread archive).
type WorkThreadArchiverFunc func(ctx context.Context, channelID, threadID string, archived bool) error

func (s *Service) SetWorkThreadArchiver(fn WorkThreadArchiverFunc) {
	s.wiringMu.Lock()
	s.threadArchiver = fn
	s.wiringMu.Unlock()
}

func (s *Service) getWorkThreadArchiver() WorkThreadArchiverFunc {
	s.wiringMu.RLock()
	fn := s.threadArchiver
	s.wiringMu.RUnlock()
	return fn
}

func validateHTTPURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return err
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return errors.New("url must use http or https scheme")
	}
	if strings.TrimSpace(u.Host) == "" {
		return errors.New("url host is required")
	}
	return nil
}

// validateParentNoCycle verifies that assigning parentID to itemID does not reference
// a missing work item, self, or create an ancestor cycle in the Epic/Story/Task/Subtask tree.
func (s *Service) validateParentNoCycle(ctx context.Context, channelID, itemID, parentID string) error {
	parentID = strings.TrimSpace(parentID)
	itemID = strings.TrimSpace(itemID)
	if parentID == "" {
		return nil
	}
	if parentID == itemID {
		return ErrDependencyCycle
	}
	if _, err := s.store.GetWorkItem(ctx, channelID, parentID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "parent work item not found", err)
		}
		return err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	if h == nil {
		return nil
	}

	visited := map[string]struct{}{itemID: {}}
	cur := parentID
	for depth := 0; depth < 64 && cur != ""; depth++ {
		if _, seen := visited[cur]; seen {
			return ErrDependencyCycle
		}
		visited[cur] = struct{}{}
		var nextParent string
		err := h.db.QueryRowContext(
			ctx,
			h.q(`SELECT COALESCE(parent_id, '') FROM work_items WHERE channel_id = ? AND id = ?`),
			channelID, cur,
		).Scan(&nextParent)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		cur = strings.TrimSpace(nextParent)
	}
	return nil
}

// recordDeliveryAssetsIfAny automatically mirrors PR URLs and Live Preview URLs
// into the Project Assets registry (QwenWork deliverable separation from chat streams).
func (s *Service) recordDeliveryAssetsIfAny(ctx context.Context, channelID, actorID string, item protocol.WorkItemDto) {
	if item.ProjectID == nil || strings.TrimSpace(*item.ProjectID) == "" {
		return
	}
	projID := strings.TrimSpace(*item.ProjectID)
	if item.PRURL != nil && strings.TrimSpace(*item.PRURL) != "" {
		_ = s.upsertProjectAssetByURI(ctx, channelID, projID, actorID, protocol.ProjectAssetKindPR,
			fmt.Sprintf("PR · %s", item.Title), "Linked pull request", strings.TrimSpace(*item.PRURL), item.ID, derefString(item.LinkedThreadID))
	}
	if item.PreviewURL != nil && strings.TrimSpace(*item.PreviewURL) != "" {
		_ = s.upsertProjectAssetByURI(ctx, channelID, projID, actorID, protocol.ProjectAssetKindPreview,
			fmt.Sprintf("Preview · %s", item.Title), "Live preview deployment", strings.TrimSpace(*item.PreviewURL), item.ID, derefString(item.LinkedThreadID))
	}
}

func (s *Service) upsertProjectAssetByURI(ctx context.Context, channelID, projectID, actorID string, kind protocol.ProjectAssetKind, title, summary, uri, workItemID, threadID string) error {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	if h == nil || strings.TrimSpace(uri) == "" {
		return nil
	}
	var existingID string
	err := h.db.QueryRowContext(ctx, h.q(`
		SELECT id FROM project_assets
		WHERE channel_id = ? AND project_id = ? AND kind = ? AND uri_or_blob_id = ? LIMIT 1`),
		channelID, projectID, string(kind), uri,
	).Scan(&existingID)
	if err == nil && existingID != "" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	nowMs := s.clock()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_assets (
			id, project_id, channel_id, kind, title, summary, uri_or_blob_id, work_item_id, thread_id, created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		protocol.NewID(protocol.IdPrefixProjectAsset), projectID, channelID, string(kind),
		strings.TrimSpace(title), strings.TrimSpace(summary), uri, strings.TrimSpace(workItemID), strings.TrimSpace(threadID),
		strings.TrimSpace(actorID), nowMs,
	)
	return err
}

// runWorkflowTransitionHooks executes Doc 07 workflow transition hooks:
//   - status -> done: fires pending `dependency_resolved` wakeups watching this WorkItem.
//   - ci_status -> passed|failed: fires pending `ci_finished` wakeups on this WorkItem.
//   - status -> in_progress: if project's workflow_config_json enables `auto_dispatch_on_in_progress`,
//     automatically enqueues a dispatch item on the project dispatch queue.
func (s *Service) runWorkflowTransitionHooks(ctx context.Context, channelID, actorID string, prevStatus protocol.WorkItemStatus, prevCI protocol.WorkItemCiStatus, item protocol.WorkItemDto) {
	if prevStatus != protocol.WorkItemStatusDone && item.Status == protocol.WorkItemStatusDone {
		_, _ = s.fireDependencyWakeups(ctx, channelID, item.ID)
	}
	if item.CIStatus != nil && *item.CIStatus != prevCI && (*item.CIStatus == protocol.WorkItemCiStatusPassed || *item.CIStatus == protocol.WorkItemCiStatusFailed) {
		_, _ = s.fireCIWakeups(ctx, channelID, item.ID, *item.CIStatus)
	}
	if prevStatus != protocol.WorkItemStatusInProgress && item.Status == protocol.WorkItemStatusInProgress && item.ProjectID != nil && strings.TrimSpace(*item.ProjectID) != "" {
		if proj, err := s.getProjectRaw(ctx, channelID, *item.ProjectID); err == nil {
			if rawFlag, ok := proj.WorkflowConfigJSON["auto_dispatch_on_in_progress"]; ok {
				var enabled bool
				if err := json.Unmarshal(rawFlag, &enabled); err == nil && enabled {
					_, _ = s.enqueueDispatchInternal(ctx, channelID, EnqueueDispatchRequest{
						ProjectID:  proj.ID,
						WorkItemID: item.ID,
						ThreadID:   derefString(item.LinkedThreadID),
						ModeSlug:   proj.DefaultModeSlug,
					}, dispatchInput{actorID: actorID})
				}
			}
		}
	}
}

// --- 1. HiFox Acceptance Review Loop ---

// SubmitWorkItemAcceptance records a human review verdict (approved | changes_requested):
//   - approved: sets acceptance_status=approved, status=done, optionally archives linked thread,
//     and fires dependency_resolved wakeups.
//   - changes_requested: sets acceptance_status=changes_requested, status=in_progress, appends
//     structured review feedback to description_md, and (unless auto_rerun_on_reject=false)
//     re-enqueues a follow-up dispatch on the SAME linked_thread_id/project context.
func (s *Service) SubmitWorkItemAcceptance(ctx context.Context, channelID, actorID, itemID string, req protocol.WorkItemAcceptanceRequest) (protocol.WorkItemAcceptanceResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkItemAcceptanceResponse{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.WorkItemAcceptanceResponse{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkItemAcceptanceResponse{}, err
	}
	if !canWrite {
		return protocol.WorkItemAcceptanceResponse{}, ErrForbidden
	}
	if !req.Decision.Valid() {
		return protocol.WorkItemAcceptanceResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid acceptance decision", nil)
	}

	cur, err := s.store.GetWorkItem(ctx, cid, itemID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkItemAcceptanceResponse{}, ErrWorkItemNotFound
		}
		return protocol.WorkItemAcceptanceResponse{}, err
	}
	s.hydrateWorkItemDelivery(ctx, cid, &cur)
	prevStatus := cur.Status

	comment := ""
	if req.CommentMD != nil {
		comment = strings.TrimSpace(*req.CommentMD)
	}

	patch := store.WorkItemPatch{}
	switch req.Decision {
	case protocol.WorkItemAcceptanceStatusApproved:
		st := protocol.WorkItemStatusDone
		patch.Status = &st
		var pct int32 = 100
		patch.ProgressPct = &pct
	case protocol.WorkItemAcceptanceStatusChangesRequested:
		st := protocol.WorkItemStatusInProgress
		patch.Status = &st
	case protocol.WorkItemAcceptanceStatusPending:
		st := protocol.WorkItemStatusInReview
		patch.Status = &st
	}

	if comment != "" {
		label := "Acceptance Note"
		if req.Decision == protocol.WorkItemAcceptanceStatusApproved {
			label = "Acceptance Approved"
		} else if req.Decision == protocol.WorkItemAcceptanceStatusChangesRequested {
			label = "Changes Requested"
		}
		block := fmt.Sprintf("\n\n### %s (%s)\n%s", label, actorID, comment)
		nextDesc := strings.TrimRight(cur.DescriptionMD, "\n") + block
		patch.DescriptionMD = &nextDesc
	}

	updated, err := s.store.PatchWorkItem(ctx, cid, itemID, patch, s.clock())
	if err != nil {
		return protocol.WorkItemAcceptanceResponse{}, err
	}
	accStatus := req.Decision
	if err := s.persistWorkItemDeliveryFields(ctx, cid, updated.ID, WorkItemDeliveryPatch{
		AcceptanceStatus: &accStatus,
	}); err != nil {
		return protocol.WorkItemAcceptanceResponse{}, err
	}
	s.hydrateWorkItemDelivery(ctx, cid, &updated)

	var resp protocol.WorkItemAcceptanceResponse
	resp.Item = updated
	if comment != "" {
		c := comment
		resp.RecordedCommentMD = &c
		s.recordAcceptanceLivingMemory(ctx, cid, actorID, updated, req.Decision, comment)
	}

	if req.Decision == protocol.WorkItemAcceptanceStatusApproved {
		if prevStatus != protocol.WorkItemStatusDone {
			_, _ = s.fireDependencyWakeups(ctx, cid, updated.ID)
		}
		shouldArchive := req.AutoArchiveThread != nil && *req.AutoArchiveThread
		if shouldArchive && updated.LinkedThreadID != nil && strings.TrimSpace(*updated.LinkedThreadID) != "" {
			tid := strings.TrimSpace(*updated.LinkedThreadID)
			if archiver := s.getWorkThreadArchiver(); archiver != nil {
				if err := archiver(ctx, cid, tid, true); err == nil {
					resp.ArchivedThreadID = &tid
				}
			}
		}
	}

	if req.Decision == protocol.WorkItemAcceptanceStatusChangesRequested {
		autoRerun := true
		if req.AutoRerunOnReject != nil {
			autoRerun = *req.AutoRerunOnReject
		}
		if autoRerun && updated.ProjectID != nil && strings.TrimSpace(*updated.ProjectID) != "" {
			rec, err := s.prepareDispatch(ctx, cid, EnqueueDispatchRequest{
				ProjectID: *updated.ProjectID, WorkItemID: updated.ID, ThreadID: derefString(updated.LinkedThreadID),
			}, dispatchInput{actorID: actorID, prompt: derefString(req.CommentMD)})
			if err == nil {
				rec.GitBranch = derefString(updated.GitBranch)
				h := s.projectDB()
				if err := h.insertDispatch(ctx, h.db, rec); err == nil {
					resp.RerunDispatchID = &rec.DispatchID
					_, _ = s.PumpDispatchQueue(ctx, cid)
				}
			}
		}
	}

	if b := s.getBroadcaster(); b != nil {
		upCopy := updated
		wid := updated.ID
		b.BroadcastWorkUpdated(cid, protocol.ExecWorkUpdatedPayload{
			ChannelID:  cid,
			ChangeKind: protocol.ExecWorkChangeKindItemUpdated,
			WorkItem:   &upCopy,
			WorkItemID: &wid,
		})
	}
	return resp, nil
}

// --- 2. Multica Per-Issue Wakeups ---

func (s *Service) ListWorkItemWakeups(ctx context.Context, channelID, actorID, itemID string) (protocol.WorkItemWakeupsListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.WorkItemWakeupsListResponse{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.WorkItemWakeupsListResponse{}, err
	}
	if _, err := s.store.GetWorkItem(ctx, cid, itemID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkItemWakeupsListResponse{}, ErrWorkItemNotFound
		}
		return protocol.WorkItemWakeupsListResponse{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.WorkItemWakeupsListResponse{Items: []protocol.WorkItemWakeupDto{}}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, project_id, work_item_id, trigger_kind, trigger_at, watch_work_item_id,
		       prompt_md, target_node_id, target_mode_slug, status, fired_dispatch_id, created_by_user_id, created_at, fired_at
		FROM work_item_wakeups
		WHERE channel_id = ? AND work_item_id = ?
		ORDER BY created_at DESC`),
		cid, itemID,
	)
	if err != nil {
		return protocol.WorkItemWakeupsListResponse{}, err
	}
	defer rows.Close()
	out := make([]protocol.WorkItemWakeupDto, 0)
	for rows.Next() {
		dto, err := scanWorkItemWakeup(rows)
		if err != nil {
			return protocol.WorkItemWakeupsListResponse{}, err
		}
		out = append(out, dto)
	}
	return protocol.WorkItemWakeupsListResponse{Items: out}, rows.Err()
}

func (s *Service) CreateWorkItemWakeup(ctx context.Context, channelID, actorID, itemID string, req protocol.CreateWorkItemWakeupRequest) (protocol.WorkItemWakeupDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	if !canWrite {
		return protocol.WorkItemWakeupDto{}, ErrForbidden
	}
	if !req.TriggerKind.Valid() {
		return protocol.WorkItemWakeupDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid wakeup trigger_kind", nil)
	}
	prompt := strings.TrimSpace(req.PromptMD)
	if prompt == "" {
		return protocol.WorkItemWakeupDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "prompt_md is required", nil)
	}
	item, err := s.store.GetWorkItem(ctx, cid, itemID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkItemWakeupDto{}, ErrWorkItemNotFound
		}
		return protocol.WorkItemWakeupDto{}, err
	}
	s.hydrateWorkItemDelivery(ctx, cid, &item)

	var triggerAt int64
	if req.TriggerKind == protocol.WakeupTriggerKindScheduledAt {
		if req.TriggerAt == nil || *req.TriggerAt <= 0 {
			return protocol.WorkItemWakeupDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "trigger_at is required for scheduled_at wakeup", nil)
		}
		triggerAt = *req.TriggerAt
	} else if req.TriggerAt != nil {
		triggerAt = *req.TriggerAt
	}

	var watchID string
	if req.TriggerKind == protocol.WakeupTriggerKindDependencyResolved {
		if req.WatchWorkItemID == nil || strings.TrimSpace(*req.WatchWorkItemID) == "" {
			return protocol.WorkItemWakeupDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "watch_work_item_id is required for dependency_resolved wakeup", nil)
		}
		watchID = strings.TrimSpace(*req.WatchWorkItemID)
		if _, err := s.store.GetWorkItem(ctx, cid, watchID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.WorkItemWakeupDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "watch_work_item_id not found", err)
			}
			return protocol.WorkItemWakeupDto{}, err
		}
	} else if req.WatchWorkItemID != nil {
		watchID = strings.TrimSpace(*req.WatchWorkItemID)
	}

	modeSlug := "team"
	if req.TargetModeSlug != nil && strings.TrimSpace(*req.TargetModeSlug) != "" {
		modeSlug = strings.TrimSpace(*req.TargetModeSlug)
	}
	nodeID := ""
	if req.TargetNodeID != nil {
		nodeID = strings.TrimSpace(*req.TargetNodeID)
	}
	projID := derefString(item.ProjectID)

	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.WorkItemWakeupDto{}, errors.New("work: database unavailable")
	}
	nowMs := s.clock()
	id := protocol.NewID(protocol.IdPrefixWorkItemWakeup)
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO work_item_wakeups (
			id, channel_id, project_id, work_item_id, trigger_kind, trigger_at, watch_work_item_id,
			prompt_md, target_node_id, target_mode_slug, status, fired_dispatch_id, created_by_user_id, created_at, fired_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, 0)`),
		id, cid, projID, item.ID, string(req.TriggerKind), triggerAt, watchID,
		prompt, nodeID, modeSlug, string(protocol.WakeupStatusPending), actorID, nowMs,
	)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	return s.getWorkItemWakeupRaw(ctx, cid, item.ID, id)
}

func (s *Service) CancelWorkItemWakeup(ctx context.Context, channelID, actorID, itemID, wakeupID string) (protocol.WorkItemWakeupDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	if !canWrite {
		return protocol.WorkItemWakeupDto{}, ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.WorkItemWakeupDto{}, ErrNotFound
	}
	cur, err := s.getWorkItemWakeupRaw(ctx, cid, itemID, wakeupID)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	if cur.Status != protocol.WakeupStatusPending {
		return cur, nil
	}
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE work_item_wakeups SET status = ? WHERE channel_id = ? AND work_item_id = ? AND id = ?`),
		string(protocol.WakeupStatusCancelled), cid, itemID, wakeupID,
	)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	cur.Status = protocol.WakeupStatusCancelled
	return cur, nil
}

// EvaluateScheduledWakeups fires all due `scheduled_at` wakeups whose trigger_at <= nowMs.
func (s *Service) EvaluateScheduledWakeups(ctx context.Context, channelID string, nowMs int64) ([]protocol.WorkItemWakeupDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return nil, nil
	}
	if nowMs <= 0 {
		nowMs = s.clock()
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, project_id, work_item_id, trigger_kind, trigger_at, watch_work_item_id,
		       prompt_md, target_node_id, target_mode_slug, status, fired_dispatch_id, created_by_user_id, created_at, fired_at
		FROM work_item_wakeups
		WHERE channel_id = ? AND trigger_kind = 'scheduled_at' AND status = 'pending' AND trigger_at > 0 AND trigger_at <= ?
		ORDER BY trigger_at ASC`),
		channelID, nowMs,
	)
	if err != nil {
		return nil, err
	}
	var due []protocol.WorkItemWakeupDto
	for rows.Next() {
		if w, err := scanWorkItemWakeup(rows); err == nil {
			due = append(due, w)
		}
	}
	rows.Close()
	return s.fireWakeupList(ctx, channelID, due, nowMs)
}

func (s *Service) fireDependencyWakeups(ctx context.Context, channelID, completedWorkItemID string) ([]protocol.WorkItemWakeupDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return nil, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, project_id, work_item_id, trigger_kind, trigger_at, watch_work_item_id,
		       prompt_md, target_node_id, target_mode_slug, status, fired_dispatch_id, created_by_user_id, created_at, fired_at
		FROM work_item_wakeups
		WHERE channel_id = ? AND trigger_kind = 'dependency_resolved' AND watch_work_item_id = ? AND status = 'pending'`),
		channelID, completedWorkItemID,
	)
	if err != nil {
		return nil, err
	}
	var pending []protocol.WorkItemWakeupDto
	for rows.Next() {
		if w, err := scanWorkItemWakeup(rows); err == nil {
			pending = append(pending, w)
		}
	}
	rows.Close()
	return s.fireWakeupList(ctx, channelID, pending, s.clock())
}

func (s *Service) fireCIWakeups(ctx context.Context, channelID, workItemID string, _ protocol.WorkItemCiStatus) ([]protocol.WorkItemWakeupDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return nil, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, project_id, work_item_id, trigger_kind, trigger_at, watch_work_item_id,
		       prompt_md, target_node_id, target_mode_slug, status, fired_dispatch_id, created_by_user_id, created_at, fired_at
		FROM work_item_wakeups
		WHERE channel_id = ? AND trigger_kind = 'ci_finished' AND work_item_id = ? AND status = 'pending'`),
		channelID, workItemID,
	)
	if err != nil {
		return nil, err
	}
	var pending []protocol.WorkItemWakeupDto
	for rows.Next() {
		if w, err := scanWorkItemWakeup(rows); err == nil {
			pending = append(pending, w)
		}
	}
	rows.Close()
	return s.fireWakeupList(ctx, channelID, pending, s.clock())
}

func (s *Service) fireWakeupList(ctx context.Context, channelID string, wakeups []protocol.WorkItemWakeupDto, nowMs int64) ([]protocol.WorkItemWakeupDto, error) {
	if len(wakeups) == 0 {
		return nil, nil
	}
	h := s.projectDB()
	if h == nil {
		return nil, nil
	}
	fired := make([]protocol.WorkItemWakeupDto, 0, len(wakeups))
	for _, w := range wakeups {
		var rec DispatchRecord
		if projectID := derefString(w.ProjectID); projectID != "" {
			item, err := s.store.GetWorkItem(ctx, channelID, w.WorkItemID)
			if err != nil {
				return fired, err
			}
			s.hydrateWorkItemDelivery(ctx, channelID, &item)
			rec, err = s.prepareDispatch(ctx, channelID, EnqueueDispatchRequest{
				ProjectID: projectID, WorkItemID: w.WorkItemID, ThreadID: derefString(item.LinkedThreadID),
				NodeID: derefString(w.TargetNodeID), ModeSlug: w.TargetModeSlug,
			}, dispatchInput{actorID: w.CreatedByUserID, prompt: w.PromptMD})
			if err != nil {
				return fired, err
			}
		}
		won, err := h.fireWakeup(ctx, channelID, w.ID, nowMs, rec)
		if err != nil {
			return fired, err
		}
		if !won {
			continue
		}
		w.Status, w.FiredAt = protocol.WakeupStatusFired, &nowMs
		if rec.DispatchID != "" {
			w.FiredDispatchID = &rec.DispatchID
		}
		fired = append(fired, w)
	}
	if len(fired) > 0 {
		_, _ = s.PumpDispatchQueue(ctx, channelID)
	}
	return fired, nil
}

// Only the transaction that consumed the pending wakeup can enqueue it.
func (h *workDBHandle) fireWakeup(ctx context.Context, channelID, wakeupID string, nowMs int64, rec DispatchRecord) (bool, error) {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, h.q(`UPDATE work_item_wakeups
		SET status = ?, fired_dispatch_id = ?, fired_at = ?
		WHERE channel_id = ? AND id = ? AND status = 'pending'`),
		string(protocol.WakeupStatusFired), rec.DispatchID, nowMs, channelID, wakeupID)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return false, err
	}
	if rec.DispatchID != "" {
		if err := h.insertDispatch(ctx, tx, rec); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s *Service) getWorkItemWakeupRaw(ctx context.Context, channelID, itemID, wakeupID string) (protocol.WorkItemWakeupDto, error) {
	h := s.projectDB()
	if h == nil {
		return protocol.WorkItemWakeupDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, channel_id, project_id, work_item_id, trigger_kind, trigger_at, watch_work_item_id,
		       prompt_md, target_node_id, target_mode_slug, status, fired_dispatch_id, created_by_user_id, created_at, fired_at
		FROM work_item_wakeups
		WHERE channel_id = ? AND work_item_id = ? AND id = ?`),
		channelID, itemID, wakeupID,
	)
	dto, err := scanWorkItemWakeup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.WorkItemWakeupDto{}, ErrNotFound
	}
	return dto, err
}

func scanWorkItemWakeup(sc sqlRowScanner) (protocol.WorkItemWakeupDto, error) {
	var dto protocol.WorkItemWakeupDto
	var projID, trigKind, watchID, nodeID, st, firedDispatchID string
	var trigAt, firedAt int64
	err := sc.Scan(
		&dto.ID, &dto.ChannelID, &projID, &dto.WorkItemID, &trigKind, &trigAt, &watchID,
		&dto.PromptMD, &nodeID, &dto.TargetModeSlug, &st, &firedDispatchID, &dto.CreatedByUserID, &dto.CreatedAt, &firedAt,
	)
	if err != nil {
		return protocol.WorkItemWakeupDto{}, err
	}
	dto.TriggerKind = protocol.WakeupTriggerKind(trigKind)
	dto.Status = protocol.WakeupStatus(st)
	if strings.TrimSpace(projID) != "" {
		v := strings.TrimSpace(projID)
		dto.ProjectID = &v
	}
	if trigAt > 0 {
		v := trigAt
		dto.TriggerAt = &v
	}
	if strings.TrimSpace(watchID) != "" {
		v := strings.TrimSpace(watchID)
		dto.WatchWorkItemID = &v
	}
	if strings.TrimSpace(nodeID) != "" {
		v := strings.TrimSpace(nodeID)
		dto.TargetNodeID = &v
	}
	if strings.TrimSpace(firedDispatchID) != "" {
		v := strings.TrimSpace(firedDispatchID)
		dto.FiredDispatchID = &v
	}
	if firedAt > 0 {
		v := firedAt
		dto.FiredAt = &v
	}
	return dto, nil
}

// --- 3. Qoder Repo Wiki & Teamily Living Memory Knowledge Cards ---

func (s *Service) ListProjectKnowledgeCards(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectKnowledgeCardsListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectKnowledgeCardsListResponse{}, err
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectKnowledgeCardsListResponse{}, err
	}
	cards, err := s.listProjectKnowledgeCardsRaw(ctx, cid, projectID, false)
	if err != nil {
		return protocol.ProjectKnowledgeCardsListResponse{}, err
	}
	return protocol.ProjectKnowledgeCardsListResponse{Items: cards}, nil
}

func (s *Service) listProjectKnowledgeCardsRaw(ctx context.Context, channelID, projectID string, onlyAutoInject bool) ([]protocol.ProjectKnowledgeCardDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return []protocol.ProjectKnowledgeCardDto{}, nil
	}
	query := `
		SELECT id, project_id, channel_id, kind, title, content_md, source_ref, auto_inject, created_by, created_at, updated_at
		FROM project_knowledge_cards
		WHERE channel_id = ? AND project_id = ?`
	if onlyAutoInject {
		query += ` AND auto_inject = 1`
	}
	query += ` ORDER BY updated_at DESC, created_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(query), channelID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]protocol.ProjectKnowledgeCardDto, 0)
	for rows.Next() {
		dto, err := scanKnowledgeCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, rows.Err()
}

func (s *Service) CreateProjectKnowledgeCard(ctx context.Context, channelID, actorID, projectID string, req protocol.CreateProjectKnowledgeCardRequest) (protocol.ProjectKnowledgeCardDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	if !canWrite {
		return protocol.ProjectKnowledgeCardDto{}, ErrForbidden
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	if !req.Kind.Valid() {
		return protocol.ProjectKnowledgeCardDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid knowledge card kind", nil)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return protocol.ProjectKnowledgeCardDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "title is required", nil)
	}
	autoInject := 1
	if req.AutoInject != nil && !*req.AutoInject {
		autoInject = 0
	}
	sourceRef := ""
	if req.SourceRef != nil {
		sourceRef = strings.TrimSpace(*req.SourceRef)
	}
	nowMs := s.clock()
	id := protocol.NewID(protocol.IdPrefixProjectKnowledgeCard)
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_knowledge_cards (
			id, project_id, channel_id, kind, title, content_md, source_ref, auto_inject, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, projectID, cid, string(req.Kind), title, req.ContentMD, sourceRef, autoInject, actorID, nowMs, nowMs,
	)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	return s.getKnowledgeCardRaw(ctx, cid, projectID, id)
}

func (s *Service) PatchProjectKnowledgeCard(ctx context.Context, channelID, actorID, projectID, cardID string, req protocol.PatchProjectKnowledgeCardRequest) (protocol.ProjectKnowledgeCardDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	if !canWrite {
		return protocol.ProjectKnowledgeCardDto{}, ErrForbidden
	}
	cur, err := s.getKnowledgeCardRaw(ctx, cid, projectID, cardID)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	if req.Kind != nil {
		if !req.Kind.Valid() {
			return protocol.ProjectKnowledgeCardDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid knowledge card kind", nil)
		}
		cur.Kind = *req.Kind
	}
	if req.Title != nil {
		t := strings.TrimSpace(*req.Title)
		if t == "" {
			return protocol.ProjectKnowledgeCardDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "title cannot be empty", nil)
		}
		cur.Title = t
	}
	if req.ContentMD != nil {
		cur.ContentMD = *req.ContentMD
	}
	if req.SourceRef != nil {
		v := strings.TrimSpace(*req.SourceRef)
		if v == "" {
			cur.SourceRef = nil
		} else {
			cur.SourceRef = &v
		}
	}
	if req.AutoInject != nil {
		cur.AutoInject = *req.AutoInject
	}
	cur.UpdatedAt = s.clock()
	autoInt := 0
	if cur.AutoInject {
		autoInt = 1
	}
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE project_knowledge_cards
		SET kind = ?, title = ?, content_md = ?, source_ref = ?, auto_inject = ?, updated_at = ?
		WHERE channel_id = ? AND project_id = ? AND id = ?`),
		string(cur.Kind), cur.Title, cur.ContentMD, derefString(cur.SourceRef), autoInt, cur.UpdatedAt, cid, projectID, cardID,
	)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	return cur, nil
}

func (s *Service) DeleteProjectKnowledgeCard(ctx context.Context, channelID, actorID, projectID, cardID string) error {
	if err := s.allowWrite(ctx); err != nil {
		return err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return err
	}
	if !canWrite {
		return ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM project_knowledge_cards WHERE channel_id = ? AND project_id = ? AND id = ?`), cid, projectID, cardID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) getKnowledgeCardRaw(ctx context.Context, channelID, projectID, cardID string) (protocol.ProjectKnowledgeCardDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.ProjectKnowledgeCardDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, project_id, channel_id, kind, title, content_md, source_ref, auto_inject, created_by, created_at, updated_at
		FROM project_knowledge_cards
		WHERE channel_id = ? AND project_id = ? AND id = ?`),
		channelID, projectID, cardID,
	)
	dto, err := scanKnowledgeCard(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ProjectKnowledgeCardDto{}, ErrNotFound
	}
	return dto, err
}

func scanKnowledgeCard(sc sqlRowScanner) (protocol.ProjectKnowledgeCardDto, error) {
	var dto protocol.ProjectKnowledgeCardDto
	var kind, sourceRef string
	var autoInt int
	err := sc.Scan(
		&dto.ID, &dto.ProjectID, &dto.ChannelID, &kind, &dto.Title, &dto.ContentMD,
		&sourceRef, &autoInt, &dto.CreatedBy, &dto.CreatedAt, &dto.UpdatedAt,
	)
	if err != nil {
		return protocol.ProjectKnowledgeCardDto{}, err
	}
	dto.Kind = protocol.KnowledgeCardKind(kind)
	dto.AutoInject = autoInt != 0
	if strings.TrimSpace(sourceRef) != "" {
		v := strings.TrimSpace(sourceRef)
		dto.SourceRef = &v
	}
	return dto, nil
}

// BuildDispatchContextPack assembles the Qoder/Teamily context pack for dispatching an Issue:
// Issue details + child subtasks + auto-injected Knowledge Cards (Repo Wiki / Rules / Living Memory)
// + recent Project Assets + project Spec Review requirement.
func (s *Service) BuildDispatchContextPack(ctx context.Context, channelID, actorID, itemID string) (protocol.DispatchContextPackResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.DispatchContextPackResponse{}, err
	}
	item, err := s.store.GetWorkItem(ctx, cid, itemID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.DispatchContextPackResponse{}, ErrWorkItemNotFound
		}
		return protocol.DispatchContextPackResponse{}, err
	}
	s.hydrateWorkItemDelivery(ctx, cid, &item)

	cards := []protocol.ProjectKnowledgeCardDto{}
	assets := []protocol.ProjectAssetDto{}
	requireSpec := false
	var projName string
	if item.ProjectID != nil && strings.TrimSpace(*item.ProjectID) != "" {
		if proj, err := s.getProjectRaw(ctx, cid, *item.ProjectID); err == nil {
			projName = proj.Name
			requireSpec = proj.RequireSpecReview != nil && *proj.RequireSpecReview
		}
		if c, err := s.listProjectKnowledgeCardsRaw(ctx, cid, *item.ProjectID, true); err == nil {
			cards = c
		}
		if a, err := s.listProjectAssetsRaw(ctx, cid, *item.ProjectID, 12); err == nil {
			assets = a
		}
	}

	subtaskTitles := make([]string, 0)
	if h := s.projectDB(); h != nil {
		rows, err := h.db.QueryContext(ctx, h.q(`
			SELECT title FROM work_items WHERE channel_id = ? AND parent_id = ? ORDER BY created_at ASC`),
			cid, item.ID,
		)
		if err == nil {
			for rows.Next() {
				var t string
				if err := rows.Scan(&t); err == nil && strings.TrimSpace(t) != "" {
					subtaskTitles = append(subtaskTitles, strings.TrimSpace(t))
				}
			}
			rows.Close()
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Work Item: %s\n", item.Title)
	if projName != "" {
		fmt.Fprintf(&b, "- Project: %s\n", projName)
	}
	if item.IssueKind != nil {
		fmt.Fprintf(&b, "- Kind: %s\n", *item.IssueKind)
	}
	fmt.Fprintf(&b, "- Status: %s | Priority: %s\n", item.Status, item.Priority)
	if item.GitBranch != nil && *item.GitBranch != "" {
		fmt.Fprintf(&b, "- Branch: %s\n", *item.GitBranch)
	}
	if item.PreviewURL != nil && *item.PreviewURL != "" {
		fmt.Fprintf(&b, "- Preview URL: %s\n", *item.PreviewURL)
	}
	if requireSpec {
		b.WriteString("\n> **Spec Gate Required**: Submit an implementation plan/spec for confirmation before applying major edits.\n")
	}
	if strings.TrimSpace(item.DescriptionMD) != "" {
		b.WriteString("\n## Description\n")
		b.WriteString(strings.TrimSpace(item.DescriptionMD))
		b.WriteString("\n")
	}
	if len(subtaskTitles) > 0 {
		b.WriteString("\n## Subtasks\n")
		for _, t := range subtaskTitles {
			fmt.Fprintf(&b, "- %s\n", t)
		}
	}
	if len(cards) > 0 {
		b.WriteString("\n## Project Knowledge & Living Memory\n")
		for _, c := range cards {
			fmt.Fprintf(&b, "### [%s] %s\n%s\n\n", c.Kind, c.Title, strings.TrimSpace(c.ContentMD))
		}
	}
	if len(assets) > 0 {
		b.WriteString("\n## Recent Project Assets\n")
		for _, a := range assets {
			fmt.Fprintf(&b, "- [%s] %s (%s)\n", a.Kind, a.Title, a.URIOrBlobID)
		}
	}

	return protocol.DispatchContextPackResponse{
		ProjectID:         item.ProjectID,
		WorkItemID:        item.ID,
		RequireSpecReview: requireSpec,
		KnowledgeCards:    cards,
		RecentAssets:      assets,
		SubtaskTitles:     subtaskTitles,
		AssembledPromptMD: strings.TrimSpace(b.String()),
	}, nil
}

// --- 4. QwenWork Project Assets (Deliverable Separation) ---

func (s *Service) ListProjectAssets(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectAssetsListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAssetsListResponse{}, err
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectAssetsListResponse{}, err
	}
	items, err := s.listProjectAssetsRaw(ctx, cid, projectID, 200)
	if err != nil {
		return protocol.ProjectAssetsListResponse{}, err
	}
	return protocol.ProjectAssetsListResponse{Items: items}, nil
}

func (s *Service) listProjectAssetsRaw(ctx context.Context, channelID, projectID string, limit int) ([]protocol.ProjectAssetDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return []protocol.ProjectAssetDto{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, project_id, channel_id, kind, title, summary, uri_or_blob_id, work_item_id, thread_id, created_by, created_at
		FROM project_assets
		WHERE channel_id = ? AND project_id = ?
		ORDER BY created_at DESC LIMIT ?`),
		channelID, projectID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]protocol.ProjectAssetDto, 0)
	for rows.Next() {
		dto, err := scanProjectAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, rows.Err()
}

func (s *Service) CreateProjectAsset(ctx context.Context, channelID, actorID, projectID string, req protocol.CreateProjectAssetRequest) (protocol.ProjectAssetDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectAssetDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAssetDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectAssetDto{}, err
	}
	if !canWrite {
		return protocol.ProjectAssetDto{}, ErrForbidden
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectAssetDto{}, err
	}
	if !req.Kind.Valid() {
		return protocol.ProjectAssetDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid project asset kind", nil)
	}
	title := strings.TrimSpace(req.Title)
	uri := strings.TrimSpace(req.URIOrBlobID)
	if title == "" || uri == "" {
		return protocol.ProjectAssetDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "title and uri_or_blob_id are required", nil)
	}
	summary := ""
	if req.Summary != nil {
		summary = strings.TrimSpace(*req.Summary)
	}
	workItemID := derefString(req.WorkItemID)
	threadID := derefString(req.ThreadID)
	nowMs := s.clock()
	id := protocol.NewID(protocol.IdPrefixProjectAsset)
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_assets (
			id, project_id, channel_id, kind, title, summary, uri_or_blob_id, work_item_id, thread_id, created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, projectID, cid, string(req.Kind), title, summary, uri, workItemID, threadID, actorID, nowMs,
	)
	if err != nil {
		return protocol.ProjectAssetDto{}, err
	}
	return s.getProjectAssetRaw(ctx, cid, projectID, id)
}

func (s *Service) DeleteProjectAsset(ctx context.Context, channelID, actorID, projectID, assetID string) error {
	if err := s.allowWrite(ctx); err != nil {
		return err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return err
	}
	if !canWrite {
		return ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM project_assets WHERE channel_id = ? AND project_id = ? AND id = ?`), cid, projectID, assetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) getProjectAssetRaw(ctx context.Context, channelID, projectID, assetID string) (protocol.ProjectAssetDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectAssetDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.ProjectAssetDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, project_id, channel_id, kind, title, summary, uri_or_blob_id, work_item_id, thread_id, created_by, created_at
		FROM project_assets
		WHERE channel_id = ? AND project_id = ? AND id = ?`),
		channelID, projectID, assetID,
	)
	dto, err := scanProjectAsset(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ProjectAssetDto{}, ErrNotFound
	}
	return dto, err
}

func scanProjectAsset(sc sqlRowScanner) (protocol.ProjectAssetDto, error) {
	var dto protocol.ProjectAssetDto
	var kind, wid, tid string
	err := sc.Scan(
		&dto.ID, &dto.ProjectID, &dto.ChannelID, &kind, &dto.Title, &dto.Summary,
		&dto.URIOrBlobID, &wid, &tid, &dto.CreatedBy, &dto.CreatedAt,
	)
	if err != nil {
		return protocol.ProjectAssetDto{}, err
	}
	dto.Kind = protocol.ProjectAssetKind(kind)
	if strings.TrimSpace(wid) != "" {
		v := strings.TrimSpace(wid)
		dto.WorkItemID = &v
	}
	if strings.TrimSpace(tid) != "" {
		v := strings.TrimSpace(tid)
		dto.ThreadID = &v
	}
	return dto, nil
}

// --- 5. Persisted Project Squads & Project Assistant Digest ---

func (s *Service) ListProjectSquads(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectSquadsListResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectSquadsListResponse{}, err
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectSquadsListResponse{}, err
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectSquadsListResponse{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.ProjectSquadsListResponse{Items: []protocol.ProjectSquadDto{}}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, project_id, channel_id, name, role_kind, leader_id, member_refs_json, invoke_scope, description_md, created_at, updated_at
		FROM project_squads
		WHERE channel_id = ? AND project_id = ?
		ORDER BY updated_at DESC, created_at DESC`),
		cid, projectID,
	)
	if err != nil {
		return protocol.ProjectSquadsListResponse{}, err
	}
	defer rows.Close()
	out := make([]protocol.ProjectSquadDto, 0)
	for rows.Next() {
		dto, err := scanProjectSquad(rows)
		if err != nil {
			return protocol.ProjectSquadsListResponse{}, err
		}
		out = append(out, dto)
	}
	return protocol.ProjectSquadsListResponse{Items: out}, rows.Err()
}

func (s *Service) CreateProjectSquad(ctx context.Context, channelID, actorID, projectID string, req protocol.CreateProjectSquadRequest) (protocol.ProjectSquadDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	if !canWrite {
		return protocol.ProjectSquadDto{}, ErrForbidden
	}
	if _, err := s.getProjectRaw(ctx, cid, projectID); err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	name := strings.TrimSpace(req.Name)
	leaderID := strings.TrimSpace(req.LeaderID)
	if name == "" || leaderID == "" {
		return protocol.ProjectSquadDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "name and leader_id are required", nil)
	}
	roleKind := protocol.SquadRoleKindDelivery
	if req.RoleKind != nil {
		if !req.RoleKind.Valid() {
			return protocol.ProjectSquadDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid squad role_kind", nil)
		}
		roleKind = *req.RoleKind
	}
	invokeScope := protocol.AgentInvokeScopeProjectShared
	if req.InvokeScope != nil {
		if !req.InvokeScope.Valid() {
			return protocol.ProjectSquadDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid invoke_scope", nil)
		}
		invokeScope = *req.InvokeScope
	}
	members := store.NormalizeStringsSet(req.MemberRefs)
	if members == nil {
		members = []string{}
	}
	memJSON, _ := json.Marshal(members)
	desc := ""
	if req.DescriptionMD != nil {
		desc = strings.TrimSpace(*req.DescriptionMD)
	}
	nowMs := s.clock()
	id := protocol.NewID(protocol.IdPrefixProjectSquad)
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO project_squads (
			id, project_id, channel_id, name, role_kind, leader_id, member_refs_json, invoke_scope, description_md, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, projectID, cid, name, string(roleKind), leaderID, string(memJSON), string(invokeScope), desc, nowMs, nowMs,
	)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	return s.getProjectSquadRaw(ctx, cid, projectID, id)
}

func (s *Service) PatchProjectSquad(ctx context.Context, channelID, actorID, projectID, squadID string, req protocol.PatchProjectSquadRequest) (protocol.ProjectSquadDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	if !canWrite {
		return protocol.ProjectSquadDto{}, ErrForbidden
	}
	cur, err := s.getProjectSquadRaw(ctx, cid, projectID, squadID)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return protocol.ProjectSquadDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "name cannot be empty", nil)
		}
		cur.Name = n
	}
	if req.RoleKind != nil {
		if !req.RoleKind.Valid() {
			return protocol.ProjectSquadDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid role_kind", nil)
		}
		cur.RoleKind = *req.RoleKind
	}
	if req.LeaderID != nil {
		l := strings.TrimSpace(*req.LeaderID)
		if l == "" {
			return protocol.ProjectSquadDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "leader_id cannot be empty", nil)
		}
		cur.LeaderID = l
	}
	if req.MemberRefs != nil {
		cur.MemberRefs = store.NormalizeStringsSet(req.MemberRefs)
		if cur.MemberRefs == nil {
			cur.MemberRefs = []string{}
		}
	}
	if req.InvokeScope != nil {
		if !req.InvokeScope.Valid() {
			return protocol.ProjectSquadDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid invoke_scope", nil)
		}
		cur.InvokeScope = *req.InvokeScope
	}
	if req.DescriptionMD != nil {
		cur.DescriptionMD = strings.TrimSpace(*req.DescriptionMD)
	}
	cur.UpdatedAt = s.clock()
	memJSON, _ := json.Marshal(cur.MemberRefs)
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE project_squads
		SET name = ?, role_kind = ?, leader_id = ?, member_refs_json = ?, invoke_scope = ?, description_md = ?, updated_at = ?
		WHERE channel_id = ? AND project_id = ? AND id = ?`),
		cur.Name, string(cur.RoleKind), cur.LeaderID, string(memJSON), string(cur.InvokeScope), cur.DescriptionMD, cur.UpdatedAt,
		cid, projectID, squadID,
	)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	return cur, nil
}

func (s *Service) DeleteProjectSquad(ctx context.Context, channelID, actorID, projectID, squadID string) error {
	if err := s.allowWrite(ctx); err != nil {
		return err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return err
	}
	if !canWrite {
		return ErrForbidden
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM project_squads WHERE channel_id = ? AND project_id = ? AND id = ?`), cid, projectID, squadID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) getProjectSquadRaw(ctx context.Context, channelID, projectID, squadID string) (protocol.ProjectSquadDto, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	h := s.projectDB()
	if h == nil {
		return protocol.ProjectSquadDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, project_id, channel_id, name, role_kind, leader_id, member_refs_json, invoke_scope, description_md, created_at, updated_at
		FROM project_squads
		WHERE channel_id = ? AND project_id = ? AND id = ?`),
		channelID, projectID, squadID,
	)
	dto, err := scanProjectSquad(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ProjectSquadDto{}, ErrNotFound
	}
	return dto, err
}

func scanProjectSquad(sc sqlRowScanner) (protocol.ProjectSquadDto, error) {
	var dto protocol.ProjectSquadDto
	var roleKind, memJSON, scope string
	err := sc.Scan(
		&dto.ID, &dto.ProjectID, &dto.ChannelID, &dto.Name, &roleKind,
		&dto.LeaderID, &memJSON, &scope, &dto.DescriptionMD, &dto.CreatedAt, &dto.UpdatedAt,
	)
	if err != nil {
		return protocol.ProjectSquadDto{}, err
	}
	dto.RoleKind = protocol.SquadRoleKind(roleKind)
	dto.InvokeScope = protocol.AgentInvokeScope(scope)
	var members []string
	if strings.TrimSpace(memJSON) != "" {
		_ = json.Unmarshal([]byte(memJSON), &members)
	}
	if members == nil {
		members = []string{}
	}
	dto.MemberRefs = members
	return dto, nil
}

// GetProjectAssistantDigest synthesizes a Teamily-style Project Assistant health summary:
// active work, pending acceptance reviews, blocked tasks, failing CI checks, and highlights.
func (s *Service) GetProjectAssistantDigest(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectAssistantDigestResponse, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectAssistantDigestResponse{}, err
	}
	proj, err := s.getProjectRaw(ctx, cid, projectID)
	if err != nil {
		return protocol.ProjectAssistantDigestResponse{}, err
	}
	views, err := s.QueryViews(ctx, cid, actorID, QueryViewsParams{ProjectID: &proj.ID})
	if err != nil {
		return protocol.ProjectAssistantDigestResponse{}, err
	}

	blockedStatus := protocol.DispatchLifecycleStatusBlocked
	blockedDispatches, _ := s.listDispatchesRaw(ctx, cid, proj.ID, &blockedStatus)
	blockedItems := make(map[string]struct{}, len(blockedDispatches))
	for _, d := range blockedDispatches {
		if d.WorkItemID != "" {
			blockedItems[d.WorkItemID] = struct{}{}
		}
	}

	var inProgress, inReview, blocked, pendingAcceptance, failingCI int32
	highlights := make([]string, 0)
	for _, it := range views.Items {
		switch it.Status {
		case protocol.WorkItemStatusInProgress:
			inProgress++
		case protocol.WorkItemStatusInReview:
			inReview++
		}
		isBlocked := false
		if _, ok := blockedItems[it.ID]; ok {
			isBlocked = true
		} else {
			for _, lbl := range it.Labels {
				if strings.EqualFold(strings.TrimSpace(lbl), "blocked") {
					isBlocked = true
					break
				}
			}
		}
		if isBlocked {
			blocked++
			highlights = append(highlights, fmt.Sprintf("Blocked: %s", it.Title))
		}
		if it.AcceptanceStatus != nil && *it.AcceptanceStatus == protocol.WorkItemAcceptanceStatusPending {
			pendingAcceptance++
			highlights = append(highlights, fmt.Sprintf("Awaiting Acceptance: %s", it.Title))
		}
		if it.CIStatus != nil && *it.CIStatus == protocol.WorkItemCiStatusFailed {
			failingCI++
			highlights = append(highlights, fmt.Sprintf("CI Failing: %s", it.Title))
		}
	}
	if len(highlights) > 10 {
		highlights = highlights[:10]
	}

	govMode := protocol.ProjectGovernanceModeLightweight
	if proj.GovernanceMode != nil && proj.GovernanceMode.Valid() {
		govMode = *proj.GovernanceMode
	}
	summary := fmt.Sprintf(
		"### %s (%s) Health Digest\n- Total Issues: %d | In Progress: %d | In Review: %d | Blocked: %d\n- Pending Acceptance: %d | Failing CI: %d",
		proj.Name, govMode, len(views.Items), inProgress, inReview, blocked, pendingAcceptance, failingCI,
	)
	if proj.RequireSpecReview != nil && *proj.RequireSpecReview {
		summary += "\n- Spec Review Gate: Enabled"
	}

	return protocol.ProjectAssistantDigestResponse{
		ProjectID:              proj.ID,
		GeneratedAt:            s.clock(),
		SummaryMD:              summary,
		TotalItems:             int32(len(views.Items)),
		InProgressCount:        inProgress,
		InReviewCount:          inReview,
		BlockedCount:           blocked,
		PendingAcceptanceCount: pendingAcceptance,
		FailingCICount:         failingCI,
		Highlights:             highlights,
	}, nil
}
