package work

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const DefaultLeaseDurationMs = int64(protocol.WireProtocolDefaultLeaseSec) * 1000

// CreateExecutionParams describes a new A2A task execution assignment.
type CreateExecutionParams struct {
	ExecutionID       string
	WorkItemID        *string
	ConversationID    string
	TriggerMessageID  *string
	ParentExecutionID *string
	Agent             protocol.AgentProfileDto
	RequesterUserID   string
	Prompt            string
	RequestedTool     *string
	WorkspaceHint     *string
}

func SystemMessageParamsForWorkCard(
	channelID, convID, senderID, title string,
	threadRoot, replyTo *string,
	payload map[string]json.RawMessage,
) im.SystemMessageParams {
	return im.SystemMessageParams{
		ChannelID:    channelID,
		Conversation: convID,
		SenderKind:   protocol.MessageSenderKindSystem,
		SenderID:     senderID,
		ClientMsgID:  protocol.NewID("wcard_"),
		ThreadRootID: threadRoot,
		ReplyToID:    replyTo,
		Kind:         protocol.MessageKindWorkCard,
		BodyText:     fmtSummaryBody(title),
		PayloadJSON:  payload,
	}
}

// DispatchMentionedAgent implements im.AgentTrigger for Chat-to-Task Path 1 (@Agent mention).
func (s *Service) DispatchMentionedAgent(ctx context.Context, params im.MentionDispatchParams) error {
	_, err := s.CreateAndAssignExecution(ctx, params.ChannelID, CreateExecutionParams{
		ExecutionID:       params.ExecutionID,
		ConversationID:    params.ConversationID,
		TriggerMessageID:  &params.TriggerMessage.ID,
		ParentExecutionID: params.ParentExecutionID,
		Agent:             params.Agent,
		RequesterUserID:   params.RequesterUserID,
		Prompt:            params.TriggerMessage.BodyText,
		RequestedTool:     params.RequestedTool,
		WorkspaceHint:     params.WorkspaceHint,
	})
	return err
}

// DispatchAutonomousObserve implements im.AgentTrigger for Chat-to-Task Path 3 (autonomous_observe).
// Posts an agent_report summary card tagged with is_autonomous_output = true so LoopGuard Rule 2
// suppresses secondary autonomous wake loops.
func (s *Service) DispatchAutonomousObserve(ctx context.Context, params im.ObserveDispatchParams) error {
	imBridge := s.getIMBridge()
	if imBridge == nil {
		return nil
	}
	if params.Agent.State != protocol.AgentStateActive {
		return nil
	}
	suggestedTitle := strings.TrimSpace(params.AnchorMessage.BodyText)
	if len([]rune(suggestedTitle)) > 80 {
		suggestedTitle = string([]rune(suggestedTitle)[:80])
	}
	if suggestedTitle == "" {
		suggestedTitle = "Follow up on conversation message"
	}

	payload := map[string]json.RawMessage{}
	if b, err := json.Marshal(true); err == nil {
		payload["is_autonomous_output"] = b
	}
	if b, err := json.Marshal(params.AnchorMessage.ID); err == nil {
		payload["source_message_id"] = b
	}
	if b, err := json.Marshal(suggestedTitle); err == nil {
		payload["suggested_task_title"] = b
	}
	if b, err := json.Marshal(params.Agent.ID); err == nil {
		payload["agent_id"] = b
	}

	_, err := imBridge.PostSystemOrAgentMessage(ctx, im.SystemMessageParams{
		ChannelID:    params.ChannelID,
		Conversation: params.ConversationID,
		SenderKind:   protocol.MessageSenderKindAgent,
		SenderID:     params.Agent.ID,
		ClientMsgID:  fmt.Sprintf("auto_%s_%s", params.Agent.ID, params.AnchorMessage.ID),
		ThreadRootID: &params.AnchorMessage.ID,
		ReplyToID:    &params.AnchorMessage.ID,
		Kind:         protocol.MessageKindAgentReport,
		BodyText:     fmt.Sprintf("[%s] Suggested action: %s", params.Agent.DisplayName, suggestedTitle),
		PayloadJSON:  payload,
	})
	return err
}

func (s *Service) CreateAndAssignExecution(ctx context.Context, channelID string, params CreateExecutionParams) (protocol.TaskExecutionDto, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.TaskExecutionDto{}, err
	}

	// Re-fetch latest agent state (G7)
	ag, err := s.store.GetAgentProfile(ctx, cid, params.Agent.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.TaskExecutionDto{}, ErrAgentNotFound
		}
		return protocol.TaskExecutionDto{}, err
	}
	if ag.State == protocol.AgentStateDisabled {
		return protocol.TaskExecutionDto{}, ErrAgentDisabled
	}
	canUse, err := s.eval.CanUseAgent(ctx, cid, params.RequesterUserID, ag.ID)
	if err != nil {
		return protocol.TaskExecutionDto{}, mapUpstreamErr(err)
	}
	if !canUse {
		return protocol.TaskExecutionDto{}, ErrForbidden
	}

	if params.RequestedTool != nil && strings.TrimSpace(*params.RequestedTool) != "" {
		toolRes, err := s.eval.CheckAgentToolGrant(ctx, cid, params.RequesterUserID, ag.ID, *params.RequestedTool)
		if err != nil {
			return protocol.TaskExecutionDto{}, mapUpstreamErr(err)
		}
		if toolRes.RequiresApproval {
			return protocol.TaskExecutionDto{}, newWorkError(403, "approval_required", "owner approval is required before dispatch", nil)
		}
		if !toolRes.Allowed {
			if toolRes.Reason == "agent_disabled" {
				return protocol.TaskExecutionDto{}, ErrAgentDisabled
			}
			return protocol.TaskExecutionDto{}, ErrForbidden
		}
	}

	if imBridge := s.getIMBridge(); imBridge != nil && params.ParentExecutionID != nil {
		if err := imBridge.CheckDelegation(ctx, cid, ag, params.ParentExecutionID); err != nil {
			return protocol.TaskExecutionDto{}, mapUpstreamErr(err)
		}
	}

	devices, err := s.store.ListWorkerDevices(ctx, cid)
	if err != nil {
		return protocol.TaskExecutionDto{}, err
	}
	deviceFound := false
	for _, d := range devices {
		if d.ID == ag.WorkerDeviceID && d.OwnerUserID == ag.OwnerUserID {
			deviceFound = true
			break
		}
	}
	if !deviceFound {
		return protocol.TaskExecutionDto{}, ErrDeviceNotRegistered
	}

	leaseToken, err := randomHexBytes(16) // 32 hex chars
	if err != nil {
		return protocol.TaskExecutionDto{}, err
	}
	nowMs := s.clock()
	execID := params.ExecutionID
	if execID == "" {
		execID = protocol.NewID(protocol.IdPrefixTaskExecution)
	}
	leaseID := protocol.NewID(protocol.IdPrefixLease)
	expiresAt := nowMs + DefaultLeaseDurationMs

	approvalTarget := ag.ApprovalTarget
	if !approvalTarget.Valid() {
		approvalTarget = protocol.ApprovalTargetOwner
	}

	dto, err := s.store.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID:                execID,
		ChannelID:         cid,
		WorkItemID:        params.WorkItemID,
		ConversationID:    params.ConversationID,
		TriggerMessageID:  params.TriggerMessageID,
		ParentExecutionID: params.ParentExecutionID,
		AgentID:           ag.ID,
		WorkerDeviceID:    ag.WorkerDeviceID,
		RequesterUserID:   params.RequesterUserID,
		ApprovalTarget:    approvalTarget,
		LeaseID:           leaseID,
		LeaseToken:        leaseToken,
		Phase:             protocol.ExecutionPhasePlanning,
		Status:            protocol.ExecutionStatusQueued,
		Prompt:            params.Prompt,
		WorkspaceHint:     params.WorkspaceHint,
		LeaseExpiresAt:    expiresAt,
		CreatedAt:         nowMs,
		UpdatedAt:         nowMs,
	})
	if err != nil {
		return protocol.TaskExecutionDto{}, err
	}

	if b := s.getBroadcaster(); b != nil {
		assignPayload := protocol.ExecTaskAssignPayload{
			ExecutionID:      dto.ID,
			ChannelID:        cid,
			WorkItemID:       dto.WorkItemID,
			ConversationID:   dto.ConversationID,
			TriggerMessageID: dto.TriggerMessageID,
			AgentID:          ag.ID,
			CoreAgentSlug:    ag.CoreAgentSlug,
			WorkerDeviceID:   ag.WorkerDeviceID,
			RequesterUserID:  params.RequesterUserID,
			ApprovalTarget:   approvalTarget,
			Prompt:           params.Prompt,
			WorkspaceHint:    params.WorkspaceHint,
			LeaseID:          leaseID,
			LeaseToken:       leaseToken,
			ExpiresInSec:     int32(protocol.WireProtocolDefaultLeaseSec),
		}
		b.SendTaskAssignToWorker(cid, ag.WorkerDeviceID, ag.OwnerUserID, assignPayload)
	}

	return dto, nil
}

// RenewLease enforces G3 validation order:
// ownership -> lease_id/lease_token -> terminal state (409 conflict) -> lease expiry (lease_expired).
func (s *Service) RenewLease(ctx context.Context, channelID, actorDeviceID string, payload protocol.ExecLeaseRenewPayload) (protocol.TaskExecutionDto, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.TaskExecutionDto{}, err
	}
	if strings.TrimSpace(payload.ExecutionID) == "" || strings.TrimSpace(payload.LeaseID) == "" || strings.TrimSpace(payload.LeaseToken) == "" {
		return protocol.TaskExecutionDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "execution_id, lease_id, and lease_token are required", nil)
	}
	if !payload.Phase.Valid() {
		return protocol.TaskExecutionDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid execution phase", nil)
	}
	if payload.ProgressPct != nil && (*payload.ProgressPct < 0 || *payload.ProgressPct > 100) {
		return protocol.TaskExecutionDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "progress_pct must be between 0 and 100", nil)
	}

	execRec, err := s.store.GetTaskExecution(ctx, cid, payload.ExecutionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.TaskExecutionDto{}, ErrNotFound
		}
		return protocol.TaskExecutionDto{}, err
	}
	if execRec.WorkerDeviceID != actorDeviceID {
		return protocol.TaskExecutionDto{}, ErrForbidden
	}
	if execRec.LeaseID != payload.LeaseID || execRec.LeaseToken != payload.LeaseToken {
		return protocol.TaskExecutionDto{}, ErrInvalidLease
	}
	if isTerminalExecutionStatus(execRec.Status) {
		return protocol.TaskExecutionDto{}, ErrConflict
	}

	nowMs := s.clock()
	if execRec.Status != protocol.ExecutionStatusQueued && execRec.LeaseExpiresAt > 0 && nowMs > execRec.LeaseExpiresAt {
		return protocol.TaskExecutionDto{}, ErrLeaseExpired
	}

	updated, err := s.store.RenewExecutionLease(
		ctx,
		execRec.ID,
		payload.LeaseToken,
		payload.Phase,
		payload.CoreSessionID,
		payload.CoreRunID,
		payload.ProgressPct,
		nowMs+DefaultLeaseDurationMs,
		nowMs,
	)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInvalidState):
			return protocol.TaskExecutionDto{}, ErrConflict
		case errors.Is(err, store.ErrLeaseMismatch):
			return protocol.TaskExecutionDto{}, ErrLeaseExpired
		case errors.Is(err, store.ErrNotFound):
			return protocol.TaskExecutionDto{}, ErrNotFound
		default:
			return protocol.TaskExecutionDto{}, err
		}
	}
	return updated.ToDto(), nil
}

func (s *Service) RequestApproval(ctx context.Context, channelID, actorDeviceID string, payload protocol.ExecApprovalRequestedPayload) (protocol.ExecApprovalRequestedPayload, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ExecApprovalRequestedPayload{}, err
	}
	if strings.TrimSpace(payload.ExecutionID) == "" ||
		strings.TrimSpace(payload.CorePermissionReqID) == "" ||
		strings.TrimSpace(payload.ToolName) == "" {
		return protocol.ExecApprovalRequestedPayload{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "execution_id, core_permission_req_id, and tool_name are required", nil)
	}
	risk := payload.RiskLevel
	if risk == "" {
		risk = protocol.ApprovalRiskLevelHigh
	}
	if !risk.Valid() {
		return protocol.ExecApprovalRequestedPayload{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid risk_level", nil)
	}

	execRec, err := s.store.GetTaskExecution(ctx, cid, payload.ExecutionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ExecApprovalRequestedPayload{}, ErrNotFound
		}
		return protocol.ExecApprovalRequestedPayload{}, err
	}
	if execRec.WorkerDeviceID != actorDeviceID {
		return protocol.ExecApprovalRequestedPayload{}, ErrForbidden
	}
	if isTerminalExecutionStatus(execRec.Status) {
		return protocol.ExecApprovalRequestedPayload{}, ErrConflict
	}

	ag, err := s.store.GetAgentProfile(ctx, cid, execRec.AgentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ExecApprovalRequestedPayload{}, ErrAgentNotFound
		}
		return protocol.ExecApprovalRequestedPayload{}, err
	}

	var eligible []string
	if execRec.ApprovalTarget == protocol.ApprovalTargetRequester {
		eligible = store.NormalizeStringsSet([]string{execRec.RequesterUserID, ag.OwnerUserID})
	} else {
		eligible = store.NormalizeStringsSet([]string{ag.OwnerUserID})
	}

	nowMs := s.clock()
	approvalID := protocol.NewID(protocol.IdPrefixApprovalRequest)
	if payload.ApprovalID != nil && strings.TrimSpace(*payload.ApprovalID) != "" {
		approvalID = strings.TrimSpace(*payload.ApprovalID)
	}

	// Post approval_card message into conversation
	var cardMsgID string
	if imBridge := s.getIMBridge(); imBridge != nil {
		cardPayload := map[string]json.RawMessage{}
		if b, err := json.Marshal(approvalID); err == nil {
			cardPayload["approval_id"] = b
		}
		if b, err := json.Marshal(execRec.ID); err == nil {
			cardPayload["execution_id"] = b
		}
		if b, err := json.Marshal(payload.CorePermissionReqID); err == nil {
			cardPayload["core_permission_req_id"] = b
		}
		if b, err := json.Marshal(payload.ToolName); err == nil {
			cardPayload["tool_name"] = b
		}
		if b, err := json.Marshal(risk); err == nil {
			cardPayload["risk_level"] = b
		}
		if b, err := json.Marshal(eligible); err == nil {
			cardPayload["eligible_approver_ids"] = b
		}
		if b, err := json.Marshal(store.NormalizeRawMap(payload.ParamsSummary)); err == nil {
			cardPayload["params_summary"] = b
		}
		msg, mErr := imBridge.PostSystemOrAgentMessage(ctx, im.SystemMessageParams{
			ChannelID:    cid,
			Conversation: execRec.ConversationID,
			SenderKind:   protocol.MessageSenderKindAgent,
			SenderID:     execRec.AgentID,
			ClientMsgID:  "acard_" + approvalID,
			ThreadRootID: execRec.TriggerMessageID,
			ReplyToID:    execRec.TriggerMessageID,
			Kind:         protocol.MessageKindApprovalCard,
			BodyText:     fmt.Sprintf("Approval required for %s (%s risk)", payload.ToolName, risk),
			PayloadJSON:  cardPayload,
		})
		if mErr != nil {
			return protocol.ExecApprovalRequestedPayload{}, mapUpstreamErr(mErr)
		}
		cardMsgID = msg.ID
	} else {
		cardMsgID = protocol.NewID(protocol.IdPrefixMessage)
	}

	dto, err := s.store.CreateApprovalRequest(ctx, store.ApprovalRequestRecord{
		ID:                  approvalID,
		ChannelID:           cid,
		ExecutionID:         execRec.ID,
		ConversationID:      execRec.ConversationID,
		WorkItemID:          execRec.WorkItemID,
		CardMessageID:       cardMsgID,
		CorePermissionReqID: payload.CorePermissionReqID,
		CoreApprovalID:      payload.CoreApprovalID,
		ToolName:            payload.ToolName,
		ParamsSummary:       store.NormalizeRawMap(payload.ParamsSummary),
		RiskLevel:           risk,
		EligibleApproverIDs: eligible,
		Status:              protocol.ApprovalStatusValuePending,
		CreatedAt:           nowMs,
	})
	if err != nil {
		return protocol.ExecApprovalRequestedPayload{}, err
	}

	s.approvalsMu.Lock()
	s.execApprovals[execRec.ID] = append(s.execApprovals[execRec.ID], approvalID)
	s.approvalsMu.Unlock()

	if hooks := s.getHooks(); hooks != nil {
		hooks.OnApprovalRequested(ctx, dto)
	}

	outPayload := protocol.ExecApprovalRequestedPayload{
		ApprovalID:          &approvalID,
		ExecutionID:         execRec.ID,
		ChannelID:           cid,
		ConversationID:      execRec.ConversationID,
		WorkItemID:          execRec.WorkItemID,
		CorePermissionReqID: payload.CorePermissionReqID,
		CoreApprovalID:      payload.CoreApprovalID,
		CoreSessionID:       payload.CoreSessionID,
		CoreRunID:           payload.CoreRunID,
		ToolName:            payload.ToolName,
		ParamsSummary:       store.NormalizeRawMap(payload.ParamsSummary),
		RiskLevel:           risk,
		EligibleApproverIds: eligible,
		CardMessageID:       &cardMsgID,
		CreatedAt:           nowMs,
	}
	if b := s.getBroadcaster(); b != nil {
		b.SendApprovalRequested(cid, eligible, outPayload)
	}
	return outPayload, nil
}

// DecideApproval enforces G5 idempotency & conflict semantics and queues decision for worker outbox.
func (s *Service) DecideApproval(ctx context.Context, channelID, actorID string, payload protocol.ExecApprovalDecidedPayload) (protocol.ExecApprovalDecidedPayload, bool, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ExecApprovalDecidedPayload{}, false, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ExecApprovalDecidedPayload{}, false, err
	}
	if strings.TrimSpace(payload.ApprovalID) == "" || !payload.Decision.Valid() || strings.TrimSpace(payload.IdempotencyKey) == "" {
		return protocol.ExecApprovalDecidedPayload{}, false, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "approval_id, decision, and idempotency_key are required", nil)
	}
	if payload.Scope != nil && !payload.Scope.Valid() {
		return protocol.ExecApprovalDecidedPayload{}, false, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid approval scope", nil)
	}

	apr, err := s.store.GetApprovalRequest(ctx, cid, payload.ApprovalID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ExecApprovalDecidedPayload{}, false, ErrNotFound
		}
		return protocol.ExecApprovalDecidedPayload{}, false, err
	}
	if !s.eval.CanApproveExecution(actorID, apr.EligibleApproverIDs, nil) {
		return protocol.ExecApprovalDecidedPayload{}, false, ErrForbidden
	}
	if eid := strings.TrimSpace(payload.ExecutionID); eid != "" && eid != apr.ExecutionID {
		return protocol.ExecApprovalDecidedPayload{}, false, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "execution_id does not match approval request", nil)
	}

	execRec, err := s.store.GetTaskExecution(ctx, cid, apr.ExecutionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ExecApprovalDecidedPayload{}, false, ErrNotFound
		}
		return protocol.ExecApprovalDecidedPayload{}, false, err
	}
	if isTerminalExecutionStatus(execRec.Status) {
		return protocol.ExecApprovalDecidedPayload{}, false, ErrConflict
	}

	nowMs := s.clock()
	decidedRec, dedup, err := s.store.DecideApprovalIdempotent(
		ctx,
		cid,
		payload.ApprovalID,
		payload.Decision,
		payload.Scope,
		payload.Reason,
		strings.TrimSpace(payload.IdempotencyKey),
		actorID,
		nowMs,
	)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return protocol.ExecApprovalDecidedPayload{}, false, ErrApprovalAlreadyDecided
		}
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ExecApprovalDecidedPayload{}, false, ErrNotFound
		}
		return protocol.ExecApprovalDecidedPayload{}, false, err
	}

	// G5 adaptation: if idempotency key matched an existing decision, verify decision & scope match;
	// if they differ, return 409 approval_already_decided.
	if dedup {
		if decidedRec.Decision == nil || *decidedRec.Decision != payload.Decision || !equalScopePtr(decidedRec.DecisionScope, payload.Scope) {
			return protocol.ExecApprovalDecidedPayload{}, false, ErrApprovalAlreadyDecided
		}
	}

	out := protocol.ExecApprovalDecidedPayload{
		ApprovalID:          decidedRec.ID,
		ExecutionID:         decidedRec.ExecutionID,
		CorePermissionReqID: decidedRec.CorePermissionReqID,
		Decision:            *decidedRec.Decision,
		Scope:               decidedRec.DecisionScope,
		Reason:              decidedRec.DecisionReason,
		IdempotencyKey:      derefString(decidedRec.DecisionIdempotencyKey),
		DecidedByUserID:     decidedRec.DecidedByUserID,
		DecidedAt:           decidedRec.DecidedAt,
	}

	if b := s.getBroadcaster(); !dedup && b != nil {
		ownerUserID := execRec.RequesterUserID
		if ag, gErr := s.store.GetAgentProfile(ctx, cid, execRec.AgentID); gErr == nil {
			ownerUserID = ag.OwnerUserID
		}
		b.SendApprovalDecidedToWorker(cid, execRec.WorkerDeviceID, ownerUserID, out)
	}

	return out, dedup, nil
}

// FinishTask enforces G4 terminal conflict & approval_pending / approval_rejected guards.
func (s *Service) FinishTask(ctx context.Context, channelID, actorDeviceID string, payload protocol.ExecTaskFinishedPayload) (protocol.ExecTaskFinishedPayload, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ExecTaskFinishedPayload{}, err
	}
	if strings.TrimSpace(payload.ExecutionID) == "" || !payload.Status.Valid() {
		return protocol.ExecTaskFinishedPayload{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "execution_id and valid terminal status are required", nil)
	}

	execRec, err := s.store.GetTaskExecution(ctx, cid, payload.ExecutionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ExecTaskFinishedPayload{}, ErrNotFound
		}
		return protocol.ExecTaskFinishedPayload{}, err
	}
	if execRec.WorkerDeviceID != actorDeviceID {
		return protocol.ExecTaskFinishedPayload{}, ErrForbidden
	}
	if isTerminalExecutionStatus(execRec.Status) {
		return protocol.ExecTaskFinishedPayload{}, ErrConflict
	}

	// G4 adaptation: block status="completed" if any approval for this execution is rejected or pending/expired.
	if payload.Status == protocol.ExecutionTerminalStatusCompleted {
		statuses, err := s.getExecutionApprovalStatuses(ctx, cid, execRec.ID)
		if err != nil {
			return protocol.ExecTaskFinishedPayload{}, err
		}
		hasPending := false
		for _, st := range statuses {
			if st == protocol.ApprovalStatusValueRejected {
				return protocol.ExecTaskFinishedPayload{}, ErrApprovalRejected
			}
			if st == protocol.ApprovalStatusValuePending || st == protocol.ApprovalStatusValueExpired {
				hasPending = true
			}
		}
		if hasPending {
			return protocol.ExecTaskFinishedPayload{}, ErrApprovalPending
		}
	}

	nowMs := s.clock()
	finished, err := s.store.FinishTaskExecution(
		ctx,
		execRec.ID,
		payload.Status,
		payload.CoreSessionID,
		payload.CoreRunID,
		payload.ResultSummaryMD,
		payload.ErrorCode,
		payload.ErrorMessage,
		nowMs,
	)
	if err != nil {
		return protocol.ExecTaskFinishedPayload{}, err
	}

	b := s.getBroadcaster()
	if b != nil {
		b.CloseExecutionStreams(execRec.ID)
	}

	if imBridge := s.getIMBridge(); imBridge != nil {
		reportPayload := map[string]json.RawMessage{}
		if b, err := json.Marshal(execRec.ID); err == nil {
			reportPayload["execution_id"] = b
		}
		if b, err := json.Marshal(payload.Status); err == nil {
			reportPayload["status"] = b
		}
		if execRec.WorkItemID != nil {
			if b, err := json.Marshal(*execRec.WorkItemID); err == nil {
				reportPayload["work_item_id"] = b
			}
		}
		if len(payload.Artifacts) > 0 {
			if b, err := json.Marshal(payload.Artifacts); err == nil {
				reportPayload["artifacts"] = b
			}
		}
		summary := strings.TrimSpace(payload.ResultSummaryMD)
		if summary == "" {
			summary = fmt.Sprintf("Execution %s finished with status: %s", execRec.ID, payload.Status)
		}
		_, _ = imBridge.PostSystemOrAgentMessage(ctx, im.SystemMessageParams{
			ChannelID:    cid,
			Conversation: execRec.ConversationID,
			SenderKind:   protocol.MessageSenderKindAgent,
			SenderID:     execRec.AgentID,
			ClientMsgID:  "report_" + execRec.ID,
			ThreadRootID: execRec.TriggerMessageID,
			ReplyToID:    execRec.TriggerMessageID,
			Kind:         protocol.MessageKindAgentReport,
			BodyText:     summary,
			PayloadJSON:  reportPayload,
		})
	}

	if execRec.WorkItemID != nil && payload.Status == protocol.ExecutionTerminalStatusCompleted {
		inReview := protocol.WorkItemStatusInReview
		pct100 := int32(100)
		updatedWork, wErr := s.store.PatchWorkItem(ctx, cid, *execRec.WorkItemID, store.WorkItemPatch{
			Status:      &inReview,
			ProgressPct: &pct100,
		}, nowMs)
		if wErr == nil && b != nil {
			wCopy := updatedWork
			wid := updatedWork.ID
			b.BroadcastWorkUpdated(cid, protocol.ExecWorkUpdatedPayload{
				ChannelID:  cid,
				ChangeKind: protocol.ExecWorkChangeKindItemUpdated,
				WorkItem:   &wCopy,
				WorkItemID: &wid,
			})
		}
	}

	out := protocol.ExecTaskFinishedPayload{
		ExecutionID:     finished.ID,
		ChannelID:       cid,
		WorkItemID:      finished.WorkItemID,
		ConversationID:  finished.ConversationID,
		Status:          payload.Status,
		CoreSessionID:   finished.CoreSessionID,
		CoreRunID:       finished.CoreRunID,
		ResultSummaryMD: derefString(finished.ResultSummaryMD),
		Artifacts:       payload.Artifacts,
		ErrorCode:       finished.ErrorCode,
		ErrorMessage:    finished.ErrorMessage,
		FinishedAt:      finished.UpdatedAt,
	}
	if b != nil {
		b.BroadcastTaskFinished(cid, out)
	}
	return out, nil
}

func (s *Service) getExecutionApprovalStatuses(ctx context.Context, channelID, execID string) ([]protocol.ApprovalStatusValue, error) {
	// Prefer direct DB query via DB()/Pool() escape hatch so restarts stay accurate;
	// fallback to in-memory execApprovals map if custom Store mock is used.
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		rows, err := sq.DB().QueryContext(ctx, `SELECT status FROM approval_requests WHERE execution_id = ?`, execID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []protocol.ApprovalStatusValue
		for rows.Next() {
			var st string
			if err := rows.Scan(&st); err != nil {
				return nil, err
			}
			out = append(out, protocol.ApprovalStatusValue(st))
		}
		return out, rows.Err()
	}
	if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		rows, err := pg.Pool().Query(ctx, `SELECT status FROM approval_requests WHERE execution_id = $1`, execID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []protocol.ApprovalStatusValue
		for rows.Next() {
			var st string
			if err := rows.Scan(&st); err != nil {
				return nil, err
			}
			out = append(out, protocol.ApprovalStatusValue(st))
		}
		return out, rows.Err()
	}

	s.approvalsMu.RLock()
	ids := append([]string(nil), s.execApprovals[execID]...)
	s.approvalsMu.RUnlock()

	out := make([]protocol.ApprovalStatusValue, 0, len(ids))
	for _, aid := range ids {
		apr, err := s.store.GetApprovalRequest(ctx, channelID, aid)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return nil, err
		}
		out = append(out, apr.Status)
	}
	return out, nil
}

// SweepExpiredLeases transitions expired running leases via ExecStore.SweepExpiredLeases (G6),
// closes active volatile streams, and broadcasts exec.task_finished (status="failed", error_code="lease_expired").
func (s *Service) SweepExpiredLeases(ctx context.Context) ([]store.TaskExecutionRecord, error) {
	nowMs := s.clock()
	expired, err := s.store.SweepExpiredLeases(ctx, nowMs)
	if err != nil {
		return nil, err
	}
	b := s.getBroadcaster()
	for _, rec := range expired {
		if b != nil {
			b.CloseExecutionStreams(rec.ID)
			b.BroadcastTaskFinished(rec.ChannelID, protocol.ExecTaskFinishedPayload{
				ExecutionID:     rec.ID,
				ChannelID:       rec.ChannelID,
				WorkItemID:      rec.WorkItemID,
				ConversationID:  rec.ConversationID,
				Status:          protocol.ExecutionTerminalStatusFailed,
				CoreSessionID:   rec.CoreSessionID,
				CoreRunID:       rec.CoreRunID,
				ResultSummaryMD: "Execution lease expired",
				ErrorCode:       rec.ErrorCode,
				ErrorMessage:    rec.ErrorMessage,
				FinishedAt:      rec.UpdatedAt,
			})
		}
	}
	return expired, nil
}

// StartLeaseSweeper runs SweepExpiredLeases periodically until ctx is cancelled.
func (s *Service) StartLeaseSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.SweepExpiredLeases(ctx)
			}
		}
	}()
}

// PendingWorkerOutbox returns undelivered task_assign and approval_decided payloads for worker reconnect replay.
func (s *Service) PendingWorkerOutbox(ctx context.Context, channelID, workerDeviceID string) ([]protocol.ExecTaskAssignPayload, []protocol.ExecApprovalDecidedPayload, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return nil, nil, err
	}
	pendingExecs, err := s.store.ListPendingExecutionsForWorker(ctx, cid, workerDeviceID)
	if err != nil {
		return nil, nil, err
	}
	var assigns []protocol.ExecTaskAssignPayload
	for _, execRec := range pendingExecs {
		if execRec.Status != protocol.ExecutionStatusQueued && execRec.DeliveredToWorkerAt != nil {
			continue
		}
		coreSlug := ""
		if ag, gErr := s.store.GetAgentProfile(ctx, cid, execRec.AgentID); gErr == nil {
			coreSlug = ag.CoreAgentSlug
		}
		assigns = append(assigns, protocol.ExecTaskAssignPayload{
			ExecutionID:      execRec.ID,
			ChannelID:        cid,
			WorkItemID:       execRec.WorkItemID,
			ConversationID:   execRec.ConversationID,
			TriggerMessageID: execRec.TriggerMessageID,
			AgentID:          execRec.AgentID,
			CoreAgentSlug:    coreSlug,
			WorkerDeviceID:   execRec.WorkerDeviceID,
			RequesterUserID:  execRec.RequesterUserID,
			ApprovalTarget:   execRec.ApprovalTarget,
			Prompt:           execRec.Prompt,
			WorkspaceHint:    execRec.WorkspaceHint,
			LeaseID:          execRec.LeaseID,
			LeaseToken:       execRec.LeaseToken,
			ExpiresInSec:     int32(protocol.WireProtocolDefaultLeaseSec),
		})
	}

	undeliveredAprs, err := s.store.ListUndeliveredApprovalsForWorker(ctx, cid, workerDeviceID)
	if err != nil {
		return nil, nil, err
	}
	var decisions []protocol.ExecApprovalDecidedPayload
	for _, apr := range undeliveredAprs {
		if apr.Decision == nil {
			continue
		}
		decisions = append(decisions, protocol.ExecApprovalDecidedPayload{
			ApprovalID:          apr.ID,
			ExecutionID:         apr.ExecutionID,
			CorePermissionReqID: apr.CorePermissionReqID,
			Decision:            *apr.Decision,
			Scope:               apr.DecisionScope,
			Reason:              apr.DecisionReason,
			IdempotencyKey:      derefString(apr.DecisionIdempotencyKey),
			DecidedByUserID:     apr.DecidedByUserID,
			DecidedAt:           apr.DecidedAt,
		})
	}
	return assigns, decisions, nil
}

func (s *Service) AckExecutionDelivered(ctx context.Context, execID string) error {
	nowMs := s.clock()
	newExpiresAt := nowMs + DefaultLeaseDurationMs
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		res, err := sq.DB().ExecContext(ctx, `
			UPDATE task_executions
			SET delivered_to_worker_at = ?,
			    status = 'running',
			    lease_expires_at = ?,
			    updated_at = ?
			WHERE id = ? AND status = 'queued' AND delivered_to_worker_at IS NULL`,
			nowMs, newExpiresAt, nowMs, execID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
	} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		tag, err := pg.Pool().Exec(ctx, `
			UPDATE task_executions
			SET delivered_to_worker_at = $1,
			    status = 'running',
			    lease_expires_at = $2,
			    updated_at = $1
			WHERE id = $3 AND status = 'queued' AND delivered_to_worker_at IS NULL`,
			nowMs, newExpiresAt, execID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			return nil
		}
	}
	return s.store.MarkExecutionDeliveredToWorker(ctx, execID, nowMs)
}

func (s *Service) AckApprovalDelivered(ctx context.Context, approvalID string) error {
	return s.store.MarkApprovalDeliveredToWorker(ctx, approvalID, s.clock())
}

func isTerminalExecutionStatus(st protocol.ExecutionStatus) bool {
	return st == protocol.ExecutionStatusCompleted ||
		st == protocol.ExecutionStatusFailed ||
		st == protocol.ExecutionStatusCancelled
}

func equalScopePtr(a, b *protocol.ApprovalScopeValue) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func randomHexBytes(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
