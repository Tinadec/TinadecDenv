package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

// DispatchEvidence captures structured HiFox-style delivery artifacts attached to a Dispatch Queue item.
type DispatchEvidence struct {
	Summary      string `json:"summary,omitempty"`
	DiffStat     string `json:"diff_stat,omitempty"`
	TestExitCode *int   `json:"test_exit_code,omitempty"`
	PRURL        string `json:"pr_url,omitempty"`
	CIStatus     string `json:"ci_status,omitempty"`
}

// DispatchRecord represents one item in the explicit Project Dispatch Queue lifecycle:
// queued -> claimed -> worktree_ready -> running -> in_review -> done | blocked | failed.
type DispatchRecord struct {
	DispatchID     string                           `json:"dispatch_id"`
	ChannelID      string                           `json:"channel_id"`
	ProjectID      string                           `json:"project_id"`
	WorkItemID     string                           `json:"work_item_id,omitempty"`
	ThreadID       string                           `json:"thread_id,omitempty"`
	NodeID         string                           `json:"node_id,omitempty"`
	ModeSlug       string                           `json:"mode_slug"`
	SquadID        string                           `json:"squad_id,omitempty"`
	WorktreePath   string                           `json:"worktree_path,omitempty"`
	GitBranch      string                           `json:"git_branch,omitempty"`
	PRURL          string                           `json:"pr_url,omitempty"`
	CIStatus       string                           `json:"ci_status,omitempty"`
	Status         protocol.DispatchLifecycleStatus `json:"status"`
	Attempts       int                              `json:"attempts"`
	MaxAttempts    int                              `json:"max_attempts"`
	LeaseOwner     string                           `json:"lease_owner,omitempty"`
	LeaseExpiresAt int64                            `json:"lease_expires_at,omitempty"`
	LastError      string                           `json:"last_error,omitempty"`
	Evidence       DispatchEvidence                 `json:"evidence,omitempty"`
	CreatedAt      int64                            `json:"created_at"`
	UpdatedAt      int64                            `json:"updated_at"`
}

type EnqueueDispatchRequest struct {
	ProjectID   string `json:"project_id"`
	WorkItemID  string `json:"work_item_id,omitempty"`
	ThreadID    string `json:"thread_id,omitempty"`
	NodeID      string `json:"node_id,omitempty"`
	ModeSlug    string `json:"mode_slug,omitempty"`
	SquadID     string `json:"squad_id,omitempty"`
	MaxAttempts int    `json:"max_attempts,omitempty"`
}

type TransitionDispatchRequest struct {
	TargetStatus protocol.DispatchLifecycleStatus `json:"status"`
	NodeID       string                           `json:"node_id,omitempty"`
	ThreadID     string                           `json:"thread_id,omitempty"`
	WorktreePath string                           `json:"worktree_path,omitempty"`
	GitBranch    string                           `json:"git_branch,omitempty"`
	PRURL        string                           `json:"pr_url,omitempty"`
	CIStatus     string                           `json:"ci_status,omitempty"`
	LeaseOwner   string                           `json:"lease_owner,omitempty"`
	LeaseTTLMs   int64                            `json:"lease_ttl_ms,omitempty"`
	ErrorMessage string                           `json:"error_message,omitempty"`
	Evidence     *DispatchEvidence                `json:"evidence,omitempty"`
}

// IsValidDispatchTransition enforces the explicit Dispatch Queue finite state machine (Doc 06).
func IsValidDispatchTransition(from, to protocol.DispatchLifecycleStatus) bool {
	if !from.Valid() || !to.Valid() {
		return false
	}
	if from == to {
		return true
	}
	switch from {
	case protocol.DispatchLifecycleStatusQueued:
		return to == protocol.DispatchLifecycleStatusClaimed ||
			to == protocol.DispatchLifecycleStatusBlocked ||
			to == protocol.DispatchLifecycleStatusFailed
	case protocol.DispatchLifecycleStatusClaimed:
		return to == protocol.DispatchLifecycleStatusWorktreeReady ||
			to == protocol.DispatchLifecycleStatusQueued ||
			to == protocol.DispatchLifecycleStatusBlocked ||
			to == protocol.DispatchLifecycleStatusFailed
	case protocol.DispatchLifecycleStatusWorktreeReady:
		return to == protocol.DispatchLifecycleStatusRunning ||
			to == protocol.DispatchLifecycleStatusBlocked ||
			to == protocol.DispatchLifecycleStatusFailed
	case protocol.DispatchLifecycleStatusRunning:
		return to == protocol.DispatchLifecycleStatusInReview ||
			to == protocol.DispatchLifecycleStatusDone ||
			to == protocol.DispatchLifecycleStatusBlocked ||
			to == protocol.DispatchLifecycleStatusFailed
	case protocol.DispatchLifecycleStatusInReview:
		return to == protocol.DispatchLifecycleStatusDone ||
			to == protocol.DispatchLifecycleStatusRunning ||
			to == protocol.DispatchLifecycleStatusBlocked ||
			to == protocol.DispatchLifecycleStatusFailed
	case protocol.DispatchLifecycleStatusBlocked, protocol.DispatchLifecycleStatusFailed:
		return to == protocol.DispatchLifecycleStatusQueued ||
			to == protocol.DispatchLifecycleStatusFailed
	case protocol.DispatchLifecycleStatusDone:
		return false
	default:
		return false
	}
}

func (s *Service) EnqueueDispatch(ctx context.Context, channelID, actorID string, req EnqueueDispatchRequest) (DispatchRecord, error) {
	if err := s.allowWrite(ctx); err != nil {
		return DispatchRecord{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return DispatchRecord{}, err
	}
	return s.enqueueDispatchInternal(ctx, cid, req)
}

func (s *Service) enqueueDispatchInternal(ctx context.Context, channelID string, req EnqueueDispatchRequest) (DispatchRecord, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return DispatchRecord{}, err
	}
	proj, err := s.getProjectRaw(ctx, channelID, req.ProjectID)
	if err != nil {
		return DispatchRecord{}, err
	}
	modeSlug := strings.TrimSpace(req.ModeSlug)
	if modeSlug == "" {
		modeSlug = proj.DefaultModeSlug
		if modeSlug == "" {
			modeSlug = "team"
		}
	}
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" && proj.DefaultNodeID != nil {
		nodeID = strings.TrimSpace(*proj.DefaultNodeID)
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	nowMs := s.clock()
	rec := DispatchRecord{
		DispatchID:  protocol.NewID("dsp_"),
		ChannelID:   channelID,
		ProjectID:   proj.ID,
		WorkItemID:  strings.TrimSpace(req.WorkItemID),
		ThreadID:    strings.TrimSpace(req.ThreadID),
		NodeID:      nodeID,
		ModeSlug:    modeSlug,
		SquadID:     strings.TrimSpace(req.SquadID),
		Status:      protocol.DispatchLifecycleStatusQueued,
		Attempts:    0,
		MaxAttempts: maxAttempts,
		CreatedAt:   nowMs,
		UpdatedAt:   nowMs,
	}
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO work_dispatch_queue (
			dispatch_id, channel_id, project_id, work_item_id, thread_id, node_id, mode_slug, squad_id,
			worktree_path, git_branch, pr_url, ci_status, status, attempts, max_attempts,
			lease_owner, lease_expires_at, last_error, evidence_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', '', '', '', ?, 0, ?, '', 0, '', '{}', ?, ?)`),
		rec.DispatchID, rec.ChannelID, rec.ProjectID, rec.WorkItemID, rec.ThreadID, rec.NodeID, rec.ModeSlug, rec.SquadID,
		string(rec.Status), rec.MaxAttempts, rec.CreatedAt, rec.UpdatedAt,
	)
	if err != nil {
		return DispatchRecord{}, err
	}
	return rec, nil
}

func (s *Service) GetDispatch(ctx context.Context, channelID, dispatchID string) (DispatchRecord, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return DispatchRecord{}, err
	}
	h := s.projectDB()
	if h == nil {
		return DispatchRecord{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT dispatch_id, channel_id, project_id, work_item_id, thread_id, node_id, mode_slug, squad_id,
		       worktree_path, git_branch, pr_url, ci_status, status, attempts, max_attempts,
		       lease_owner, lease_expires_at, last_error, evidence_json, created_at, updated_at
		FROM work_dispatch_queue WHERE channel_id = ? AND dispatch_id = ?`),
		channelID, strings.TrimSpace(dispatchID),
	)
	rec, err := scanDispatchRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DispatchRecord{}, ErrNotFound
	}
	return rec, err
}

func (s *Service) ListDispatches(ctx context.Context, channelID, actorID, projectID string, statusFilter *protocol.DispatchLifecycleStatus) ([]DispatchRecord, error) {
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return nil, err
	}
	return s.listDispatchesRaw(ctx, cid, projectID, statusFilter)
}

func (s *Service) listDispatchesRaw(ctx context.Context, channelID, projectID string, statusFilter *protocol.DispatchLifecycleStatus) ([]DispatchRecord, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return []DispatchRecord{}, nil
	}
	var conds []string
	var args []any
	conds = append(conds, "channel_id = ?")
	args = append(args, channelID)
	if pid := strings.TrimSpace(projectID); pid != "" {
		conds = append(conds, "project_id = ?")
		args = append(args, pid)
	}
	if statusFilter != nil && strings.TrimSpace(string(*statusFilter)) != "" {
		conds = append(conds, "status = ?")
		args = append(args, string(*statusFilter))
	}
	q := `SELECT dispatch_id, channel_id, project_id, work_item_id, thread_id, node_id, mode_slug, squad_id,
		       worktree_path, git_branch, pr_url, ci_status, status, attempts, max_attempts,
		       lease_owner, lease_expires_at, last_error, evidence_json, created_at, updated_at
		FROM work_dispatch_queue WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY updated_at DESC, created_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DispatchRecord, 0)
	for rows.Next() {
		rec, err := scanDispatchRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// TransitionDispatch advances a dispatch item through the explicit lifecycle state machine
// (`queued -> claimed -> worktree_ready -> running -> in_review -> done | blocked | failed`)
// and synchronizes delivery evidence back onto the linked WorkItem.
func (s *Service) TransitionDispatch(ctx context.Context, channelID, dispatchID string, req TransitionDispatchRequest) (DispatchRecord, error) {
	if !req.TargetStatus.Valid() {
		return DispatchRecord{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid target dispatch status", nil)
	}
	cur, err := s.GetDispatch(ctx, channelID, dispatchID)
	if err != nil {
		return DispatchRecord{}, err
	}
	if !IsValidDispatchTransition(cur.Status, req.TargetStatus) {
		return DispatchRecord{}, ErrConflict
	}

	nowMs := s.clock()
	if req.TargetStatus == protocol.DispatchLifecycleStatusClaimed && cur.Status == protocol.DispatchLifecycleStatusQueued {
		cur.Attempts++
		ttl := req.LeaseTTLMs
		if ttl <= 0 {
			ttl = DefaultLeaseDurationMs
		}
		cur.LeaseExpiresAt = nowMs + ttl
	}
	if req.LeaseTTLMs > 0 && (req.TargetStatus == protocol.DispatchLifecycleStatusWorktreeReady || req.TargetStatus == protocol.DispatchLifecycleStatusRunning) {
		cur.LeaseExpiresAt = nowMs + req.LeaseTTLMs
	}
	if strings.TrimSpace(req.LeaseOwner) != "" {
		cur.LeaseOwner = strings.TrimSpace(req.LeaseOwner)
	}
	if strings.TrimSpace(req.NodeID) != "" {
		cur.NodeID = strings.TrimSpace(req.NodeID)
	}
	if strings.TrimSpace(req.ThreadID) != "" {
		cur.ThreadID = strings.TrimSpace(req.ThreadID)
	}
	if strings.TrimSpace(req.WorktreePath) != "" {
		// Non-overridable path traversal check on worktree path
		if strings.Contains(req.WorktreePath, "..") {
			return DispatchRecord{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid worktree_path", nil)
		}
		cur.WorktreePath = strings.TrimSpace(req.WorktreePath)
	}
	if strings.TrimSpace(req.GitBranch) != "" {
		cur.GitBranch = strings.TrimSpace(req.GitBranch)
	}
	if strings.TrimSpace(req.PRURL) != "" {
		cur.PRURL = strings.TrimSpace(req.PRURL)
	}
	if strings.TrimSpace(req.CIStatus) != "" {
		cur.CIStatus = strings.TrimSpace(req.CIStatus)
	}
	if strings.TrimSpace(req.ErrorMessage) != "" {
		cur.LastError = strings.TrimSpace(req.ErrorMessage)
	} else if req.TargetStatus == protocol.DispatchLifecycleStatusQueued || req.TargetStatus == protocol.DispatchLifecycleStatusDone {
		cur.LastError = ""
	}
	if req.Evidence != nil {
		cur.Evidence = *req.Evidence
		if cur.PRURL == "" && req.Evidence.PRURL != "" {
			cur.PRURL = req.Evidence.PRURL
		}
		if cur.CIStatus == "" && req.Evidence.CIStatus != "" {
			cur.CIStatus = req.Evidence.CIStatus
		}
	}
	cur.Status = req.TargetStatus
	cur.UpdatedAt = nowMs

	evBytes, _ := json.Marshal(cur.Evidence)
	h := s.projectDB()
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE work_dispatch_queue
		SET thread_id = ?, node_id = ?, worktree_path = ?, git_branch = ?, pr_url = ?, ci_status = ?,
		    status = ?, attempts = ?, lease_owner = ?, lease_expires_at = ?, last_error = ?, evidence_json = ?, updated_at = ?
		WHERE channel_id = ? AND dispatch_id = ?`),
		cur.ThreadID, cur.NodeID, cur.WorktreePath, cur.GitBranch, cur.PRURL, cur.CIStatus,
		string(cur.Status), cur.Attempts, cur.LeaseOwner, cur.LeaseExpiresAt, cur.LastError, string(evBytes), cur.UpdatedAt,
		channelID, cur.DispatchID,
	)
	if err != nil {
		return DispatchRecord{}, err
	}

	// Sync structured delivery fields back onto the linked WorkItem.
	if cur.WorkItemID != "" {
		patch := WorkItemDeliveryPatch{}
		if cur.ThreadID != "" {
			t := cur.ThreadID
			patch.LinkedThreadID = &t
		}
		if cur.GitBranch != "" {
			b := cur.GitBranch
			patch.GitBranch = &b
		}
		if cur.PRURL != "" {
			u := cur.PRURL
			patch.PRURL = &u
		}
		if cur.CIStatus != "" {
			ci := protocol.WorkItemCiStatus(cur.CIStatus)
			if ci.Valid() {
				patch.CIStatus = &ci
			}
		}
		if cur.Status == protocol.DispatchLifecycleStatusInReview {
			acc := protocol.WorkItemAcceptanceStatusPending
			patch.AcceptanceStatus = &acc
		} else if cur.Status == protocol.DispatchLifecycleStatusDone {
			acc := protocol.WorkItemAcceptanceStatusApproved
			patch.AcceptanceStatus = &acc
		}
		_ = s.persistWorkItemDeliveryFields(ctx, channelID, cur.WorkItemID, patch)
	}
	return cur, nil
}

// RetryDispatch explicitly re-queues a blocked or failed dispatch item.
func (s *Service) RetryDispatch(ctx context.Context, channelID, actorID, dispatchID string) (DispatchRecord, error) {
	if err := s.allowWrite(ctx); err != nil {
		return DispatchRecord{}, err
	}
	cid, _, err := s.requireNonGuestMember(ctx, channelID, actorID)
	if err != nil {
		return DispatchRecord{}, err
	}
	return s.TransitionDispatch(ctx, cid, dispatchID, TransitionDispatchRequest{
		TargetStatus: protocol.DispatchLifecycleStatusQueued,
	})
}

// SweepExpiredDispatches checks claimed/worktree_ready/running items whose lease expired:
// retries (requeues) when attempts < max_attempts, otherwise explicitly marks `blocked` (never silent).
func (s *Service) SweepExpiredDispatches(ctx context.Context, channelID string) ([]DispatchRecord, error) {
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return nil, err
	}
	h := s.projectDB()
	if h == nil {
		return nil, nil
	}
	nowMs := s.clock()
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT dispatch_id, channel_id, project_id, work_item_id, thread_id, node_id, mode_slug, squad_id,
		       worktree_path, git_branch, pr_url, ci_status, status, attempts, max_attempts,
		       lease_owner, lease_expires_at, last_error, evidence_json, created_at, updated_at
		FROM work_dispatch_queue
		WHERE channel_id = ? AND status IN ('claimed', 'worktree_ready', 'running') AND lease_expires_at > 0 AND lease_expires_at <= ?`),
		channelID, nowMs,
	)
	if err != nil {
		return nil, err
	}
	var expired []DispatchRecord
	for rows.Next() {
		if rec, err := scanDispatchRecord(rows); err == nil {
			expired = append(expired, rec)
		}
	}
	rows.Close()

	var transitioned []DispatchRecord
	for _, rec := range expired {
		nextStatus := protocol.DispatchLifecycleStatusBlocked
		errMsg := "node lease expired after max attempts"
		if rec.Attempts < rec.MaxAttempts {
			nextStatus = protocol.DispatchLifecycleStatusQueued
			errMsg = "node lease expired; requeued automatically"
		}
		_, err := h.db.ExecContext(ctx, h.q(`
			UPDATE work_dispatch_queue
			SET status = ?, lease_owner = '', lease_expires_at = 0, last_error = ?, updated_at = ?
			WHERE channel_id = ? AND dispatch_id = ?`),
			string(nextStatus), errMsg, nowMs, channelID, rec.DispatchID,
		)
		if err == nil {
			rec.Status = nextStatus
			rec.LeaseOwner = ""
			rec.LeaseExpiresAt = 0
			rec.LastError = errMsg
			rec.UpdatedAt = nowMs
			transitioned = append(transitioned, rec)
		}
	}
	return transitioned, nil
}

func scanDispatchRecord(sc sqlRowScanner) (DispatchRecord, error) {
	var r DispatchRecord
	var st, evJSON string
	err := sc.Scan(
		&r.DispatchID, &r.ChannelID, &r.ProjectID, &r.WorkItemID, &r.ThreadID, &r.NodeID,
		&r.ModeSlug, &r.SquadID, &r.WorktreePath, &r.GitBranch, &r.PRURL, &r.CIStatus,
		&st, &r.Attempts, &r.MaxAttempts, &r.LeaseOwner, &r.LeaseExpiresAt, &r.LastError,
		&evJSON, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return DispatchRecord{}, err
	}
	r.Status = protocol.DispatchLifecycleStatus(st)
	if strings.TrimSpace(evJSON) != "" && strings.TrimSpace(evJSON) != "{}" {
		_ = json.Unmarshal([]byte(evJSON), &r.Evidence)
	}
	return r, nil
}
