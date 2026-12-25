package work

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// ServiceConfig configures Work Center and A2A Execution orchestration.
type ServiceConfig struct {
	Store         store.Store
	Gate          license.LicenseGate
	IM            IMBridge
	Hooks         DomainHooks
	Broadcaster   ExecBroadcaster
	RuntimeNodes  RuntimeNodeSource
	EncryptionKey []byte
	Clock         func() int64
}

// Service implements unified work items (Kanban/Gantt/Table), milestones, dependency DAG
// cycle protection, the 3 Chat-to-Task paths, first-class Projects/DispatchQueue/Autopilot/Runtime,
// and A2A task execution lease/approval state machines.
type Service struct {
	store          store.Store
	gate           license.LicenseGate
	eval           *perm.Evaluator
	wiringMu       sync.RWMutex
	im             IMBridge
	hooks          DomainHooks
	broadcaster    ExecBroadcaster
	runtimeNodes   RuntimeNodeSource
	nodeDispatcher NodeSessionDispatcher
	repoValidator  RepoValidatorFunc
	threadArchiver WorkThreadArchiverFunc
	trackerReg     *IssueTrackerRegistry
	clock          func() int64

	approvalsMu   sync.RWMutex
	execApprovals map[string][]string

	projDBMu    sync.Mutex
	projDB      *workDBHandle
	schemaOnce  sync.Once
	schemaErr   error
	projKeyMu   sync.Mutex
	projKey     []byte
	encKeyInput []byte
}

func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.Store == nil {
		return nil, errors.New("work: Service requires non-nil Store")
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	hooks := cfg.Hooks
	if hooks == nil {
		hooks = NoopDomainHooks{}
	}
	svc := &Service{
		store:         cfg.Store,
		gate:          cfg.Gate,
		eval:          perm.NewEvaluator(cfg.Store, cfg.Store, cfg.Store),
		im:            cfg.IM,
		hooks:         hooks,
		broadcaster:   cfg.Broadcaster,
		runtimeNodes:  cfg.RuntimeNodes,
		clock:         cfg.Clock,
		trackerReg:    DefaultIssueTrackerRegistry(),
		execApprovals: make(map[string][]string),
		encKeyInput:   append([]byte(nil), cfg.EncryptionKey...),
	}
	_ = svc.EnsureProjectSchema(context.Background())
	return svc, nil
}

func (s *Service) SetHooks(h DomainHooks) {
	if h == nil {
		h = NoopDomainHooks{}
	}
	s.wiringMu.Lock()
	s.hooks = h
	s.wiringMu.Unlock()
}

func (s *Service) SetBroadcaster(b ExecBroadcaster) {
	s.wiringMu.Lock()
	s.broadcaster = b
	s.wiringMu.Unlock()
}

func (s *Service) SetIMBridge(bridge IMBridge) {
	s.wiringMu.Lock()
	s.im = bridge
	s.wiringMu.Unlock()
}

func (s *Service) SetNodeSessionDispatcher(d NodeSessionDispatcher) {
	s.wiringMu.Lock()
	s.nodeDispatcher = d
	s.wiringMu.Unlock()
}

func (s *Service) getNodeSessionDispatcher() NodeSessionDispatcher {
	s.wiringMu.RLock()
	d := s.nodeDispatcher
	s.wiringMu.RUnlock()
	return d
}

func (s *Service) getHooks() DomainHooks {
	s.wiringMu.RLock()
	h := s.hooks
	s.wiringMu.RUnlock()
	return h
}

func (s *Service) getBroadcaster() ExecBroadcaster {
	s.wiringMu.RLock()
	b := s.broadcaster
	s.wiringMu.RUnlock()
	return b
}

func (s *Service) getIMBridge() IMBridge {
	s.wiringMu.RLock()
	b := s.im
	s.wiringMu.RUnlock()
	return b
}

func (s *Service) allowWrite(ctx context.Context) error {
	if s.gate == nil {
		return nil
	}
	if err := s.gate.AllowWrite(ctx); err != nil {
		return mapUpstreamErr(err)
	}
	return nil
}

func (s *Service) resolveChannelID(ctx context.Context, channelID string) (string, error) {
	cid := strings.TrimSpace(channelID)
	if cid != "" {
		return cid, nil
	}
	if s.store.Mode() == protocol.HostModeSelfhost {
		ch, err := s.store.GetSingletonChannel(ctx)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", newWorkError(409, "not_activated", "selfhost instance has not been activated", err)
			}
			return "", err
		}
		return ch.ID, nil
	}
	return "", newWorkError(404, "channel_not_found", "channel not found", nil)
}

// DecodeCreateWorkItemRequest strictly decodes CreateWorkItemRequest, rejecting unknown fields
// such as legacy start_date / due_date aliases.
func DecodeCreateWorkItemRequest(raw []byte) (protocol.CreateWorkItemRequest, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return protocol.CreateWorkItemRequest{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "request body is required", nil)
	}
	var req protocol.CreateWorkItemRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return protocol.CreateWorkItemRequest{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid CreateWorkItemRequest fields", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return protocol.CreateWorkItemRequest{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "trailing JSON data in CreateWorkItemRequest", nil)
	}
	return req, nil
}

// DecodePatchWorkItemRequest strictly decodes PatchWorkItemRequest, rejecting unknown fields
// such as legacy start_date / due_date aliases.
func DecodePatchWorkItemRequest(raw []byte) (protocol.PatchWorkItemRequest, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return protocol.PatchWorkItemRequest{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "request body is required", nil)
	}
	var req protocol.PatchWorkItemRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return protocol.PatchWorkItemRequest{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid PatchWorkItemRequest fields", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return protocol.PatchWorkItemRequest{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "trailing JSON data in PatchWorkItemRequest", nil)
	}
	return req, nil
}

// QueryViewsParams captures query parameters for GET /api/v1/work/views/query.
type QueryViewsParams struct {
	Status      *protocol.WorkItemStatus
	AssigneeID  *string
	MilestoneID *string
	ProjectID   *string
	FromTS      *int64
	ToTS        *int64
	Label       *string
}

func (s *Service) QueryViews(ctx context.Context, channelID, actorID string, params QueryViewsParams) (protocol.WorkViewsQueryResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.WorkViewsQueryResponse{}, err
	}
	if _, err := s.store.GetChannelMember(ctx, cid, actorID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkViewsQueryResponse{}, ErrForbidden
		}
		return protocol.WorkViewsQueryResponse{}, err
	}
	if params.Status != nil && !params.Status.Valid() {
		return protocol.WorkViewsQueryResponse{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid status filter", nil)
	}

	guestScope, err := s.eval.GuestRestrictions(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkViewsQueryResponse{}, err
	}

	res, err := s.store.QueryWorkViews(ctx, cid, store.WorkViewsFilter{
		Status:              params.Status,
		AssigneeID:          params.AssigneeID,
		MilestoneID:         params.MilestoneID,
		FromTS:              params.FromTS,
		ToTS:                params.ToTS,
		Label:               params.Label,
		RestrictWorkItems:   guestScope.RestrictWork,
		AllowedWorkItemIDs:  guestScope.AllowedWorkIDs,
		RestrictMilestones:  guestScope.RestrictMilestone,
		AllowedMilestoneIDs: guestScope.AllowedMlsIDs,
	})
	if err != nil {
		return protocol.WorkViewsQueryResponse{}, err
	}
	items := nonNilSlice(res.Items)
	s.hydrateWorkItemsDeliveryBatch(ctx, cid, items)
	if params.ProjectID != nil && strings.TrimSpace(*params.ProjectID) != "" {
		wantProj := strings.TrimSpace(*params.ProjectID)
		filtered := make([]protocol.WorkItemDto, 0, len(items))
		for _, it := range items {
			if it.ProjectID != nil && *it.ProjectID == wantProj {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	return protocol.WorkViewsQueryResponse{
		Items:        items,
		Milestones:   nonNilSlice(res.Milestones),
		Dependencies: nonNilSlice(res.Dependencies),
		SCMLinks:     nonNilSlice(res.SCMLinks),
	}, nil
}

func (s *Service) validateAgentAssignee(ctx context.Context, channelID, actorID, agentID string) (protocol.AgentProfileDto, error) {
	if strings.TrimSpace(agentID) == "" {
		return protocol.AgentProfileDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "assignee_id is required when assignee_kind is agent", nil)
	}
	ag, err := s.store.GetAgentProfile(ctx, channelID, agentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentProfileDto{}, ErrAgentNotFound
		}
		return protocol.AgentProfileDto{}, err
	}
	if ag.State == protocol.AgentStateDisabled {
		return protocol.AgentProfileDto{}, ErrAgentDisabled
	}
	canUse, err := s.eval.CanUseAgent(ctx, channelID, actorID, ag.ID)
	if err != nil {
		return protocol.AgentProfileDto{}, mapUpstreamErr(err)
	}
	if !canUse {
		return protocol.AgentProfileDto{}, ErrForbidden
	}

	devices, err := s.store.ListWorkerDevices(ctx, channelID)
	if err != nil {
		return protocol.AgentProfileDto{}, err
	}
	deviceFound := false
	for _, d := range devices {
		if d.ID == ag.WorkerDeviceID && d.OwnerUserID == ag.OwnerUserID {
			deviceFound = true
			break
		}
	}
	if !deviceFound {
		return protocol.AgentProfileDto{}, ErrDeviceNotRegistered
	}
	return ag, nil
}

func (s *Service) CreateWorkItem(ctx context.Context, channelID, actorID string, req protocol.CreateWorkItemRequest) (protocol.WorkItemDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkItemDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	if !canWrite {
		return protocol.WorkItemDto{}, ErrForbidden
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "title is required", nil)
	}

	status := protocol.WorkItemStatusTodo
	if req.Status != nil {
		if !req.Status.Valid() {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid work item status", nil)
		}
		status = *req.Status
	}
	priority := protocol.WorkItemPriorityMedium
	if req.Priority != nil {
		if !req.Priority.Valid() {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid work item priority", nil)
		}
		priority = *req.Priority
	}
	var progressPct int32
	if req.ProgressPct != nil {
		if *req.ProgressPct < 0 || *req.ProgressPct > 100 {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "progress_pct must be between 0 and 100", nil)
		}
		progressPct = *req.ProgressPct
	}
	if req.StartAt != nil && req.DueAt != nil && *req.StartAt > *req.DueAt {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "start_at must be <= due_at", nil)
	}
	var boardOrder int32
	if req.BoardOrder != nil {
		boardOrder = *req.BoardOrder
	}
	descMD := ""
	if req.DescriptionMD != nil {
		descMD = *req.DescriptionMD
	}

	// Validate Path 2 (Message-to-Task) provenance
	srcMsgIDs := store.NormalizeStringsSet(req.SourceMessageIds)
	var srcConvID *string
	var sourceThreadRoot *string
	if req.SourceConversationID != nil && strings.TrimSpace(*req.SourceConversationID) != "" {
		v := strings.TrimSpace(*req.SourceConversationID)
		srcConvID = &v
	}
	if len(srcMsgIDs) > 0 && srcConvID == nil {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "source_conversation_id is required when source_message_ids are provided", nil)
	}
	if srcConvID != nil {
		conv, err := s.store.GetConversation(ctx, cid, *srcConvID, actorID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.WorkItemDto{}, ErrConversationNotFound
			}
			return protocol.WorkItemDto{}, err
		}
		// Linking a conversation also posts a system work card there.
		canPost, err := s.eval.CanWriteConversation(ctx, cid, actorID, conv)
		if err != nil {
			return protocol.WorkItemDto{}, err
		}
		if !canPost {
			return protocol.WorkItemDto{}, ErrForbidden
		}
		for i, mid := range srcMsgIDs {
			m, err := s.store.GetMessageByID(ctx, cid, mid)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "source_message_id not found: "+mid, err)
				}
				return protocol.WorkItemDto{}, err
			}
			if m.ConversationID != *srcConvID {
				return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "source_message_id does not belong to source_conversation_id", nil)
			}
			if i == 0 {
				sourceThreadRoot = m.ThreadRootID
			}
		}
	}

	// Validate milestone existence if set
	if req.MilestoneID != nil && strings.TrimSpace(*req.MilestoneID) != "" {
		ms, err := s.store.ListWorkMilestones(ctx, cid)
		if err != nil {
			return protocol.WorkItemDto{}, err
		}
		found := false
		for _, m := range ms {
			if m.ID == *req.MilestoneID {
				found = true
				break
			}
		}
		if !found {
			return protocol.WorkItemDto{}, ErrNotFound
		}
	}

	// Validate assignee if set
	var assignedAgent *protocol.AgentProfileDto
	if req.AssigneeKind != nil {
		if !req.AssigneeKind.Valid() {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid assignee_kind", nil)
		}
		if *req.AssigneeKind == protocol.PrincipalKindAgent {
			if req.AssigneeID == nil {
				return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "assignee_id is required", nil)
			}
			ag, err := s.validateAgentAssignee(ctx, cid, actorID, *req.AssigneeID)
			if err != nil {
				return protocol.WorkItemDto{}, err
			}
			assignedAgent = &ag
		}
	}

	if req.CIStatus != nil && !req.CIStatus.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid ci_status", nil)
	}
	if req.AcceptanceStatus != nil && !req.AcceptanceStatus.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid acceptance_status", nil)
	}
	if req.IssueKind != nil && !req.IssueKind.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid issue_kind", nil)
	}
	if req.InvokeScope != nil && !req.InvokeScope.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid invoke_scope", nil)
	}
	if req.PreviewURL != nil && strings.TrimSpace(*req.PreviewURL) != "" {
		if err := validateHTTPURL(*req.PreviewURL); err != nil {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "preview_url must be a valid http/https URL", err)
		}
	}
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		if _, err := s.store.GetWorkItem(ctx, cid, strings.TrimSpace(*req.ParentID)); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "parent work item not found", err)
			}
			return protocol.WorkItemDto{}, err
		}
	}

	nowMs := s.clock()
	var srcMsgFirst *string
	if len(srcMsgIDs) > 0 {
		first := srcMsgIDs[0]
		srcMsgFirst = &first
	}
	dto, err := s.store.CreateWorkItemSequential(ctx, store.WorkItemRecord{
		ID:                   protocol.NewID(protocol.IdPrefixWorkItem),
		ChannelID:            cid,
		Title:                title,
		DescriptionMD:        descMD,
		Status:               status,
		Priority:             priority,
		AssigneeKind:         req.AssigneeKind,
		AssigneeID:           req.AssigneeID,
		ReviewerUserID:       req.ReviewerUserID,
		MilestoneID:          req.MilestoneID,
		StartAt:              req.StartAt,
		DueAt:                req.DueAt,
		ProgressPct:          progressPct,
		BoardOrder:           boardOrder,
		SourceConversationID: srcConvID,
		SourceMessageID:      srcMsgFirst,
		SourceMessageIDs:     srcMsgIDs,
		Labels:               store.NormalizeStringsSet(req.Labels),
		CreatedBy:            actorID,
		CreatedAt:            nowMs,
		UpdatedAt:            nowMs,
	})
	if err != nil {
		return protocol.WorkItemDto{}, err
	}

	if err := s.persistWorkItemDeliveryFields(ctx, cid, dto.ID, WorkItemDeliveryPatch{
		ProjectID:        req.ProjectID,
		IssueKind:        req.IssueKind,
		ParentID:         req.ParentID,
		LinkedThreadID:   req.LinkedThreadID,
		GitBranch:        req.GitBranch,
		PRURL:            req.PRURL,
		PreviewURL:       req.PreviewURL,
		CIStatus:         req.CIStatus,
		AcceptanceStatus: req.AcceptanceStatus,
		InvokeScope:      req.InvokeScope,
	}); err != nil {
		return protocol.WorkItemDto{}, err
	}
	s.hydrateWorkItemDelivery(ctx, cid, &dto)
	s.recordDeliveryAssetsIfAny(ctx, cid, actorID, dto)

	if b := s.getBroadcaster(); b != nil {
		dtoCopy := dto
		wid := dto.ID
		b.BroadcastWorkUpdated(cid, protocol.ExecWorkUpdatedPayload{
			ChannelID:  cid,
			ChangeKind: protocol.ExecWorkChangeKindItemCreated,
			WorkItem:   &dtoCopy,
			WorkItemID: &wid,
		})
	}
	if hooks := s.getHooks(); hooks != nil {
		createSCM := req.CreateSCMIssue != nil && *req.CreateSCMIssue
		hooks.OnWorkItemChanged(ctx, dto, createSCM, req.SCMConnectionID)
	}

	// Path 2: Post work_card message back to source conversation
	if imBridge := s.getIMBridge(); srcConvID != nil && imBridge != nil {
		payloadMap := map[string]json.RawMessage{}
		if rawID, err := json.Marshal(dto.ID); err == nil {
			payloadMap["work_item_id"] = rawID
		}
		if rawTitle, err := json.Marshal(dto.Title); err == nil {
			payloadMap["title"] = rawTitle
		}
		if rawStatus, err := json.Marshal(dto.Status); err == nil {
			payloadMap["status"] = rawStatus
		}
		if sourceThreadRoot == nil || *sourceThreadRoot == "" {
			sourceThreadRoot = srcMsgFirst
		}
		_, _ = imBridge.PostSystemOrAgentMessage(ctx, SystemMessageParamsForWorkCard(cid, *srcConvID, actorID, dto.Title, sourceThreadRoot, srcMsgFirst, payloadMap))
	}

	// Auto-dispatch execution when assigned to an active Agent
	if assignedAgent != nil {
		convID := s.pickExecutionConversationID(ctx, cid, actorID, srcConvID)
		if convID != "" {
			prompt := dto.Title
			if strings.TrimSpace(dto.DescriptionMD) != "" {
				prompt = dto.Title + "\n\n" + dto.DescriptionMD
			}
			_, _ = s.CreateAndAssignExecution(ctx, cid, CreateExecutionParams{
				WorkItemID:       &dto.ID,
				ConversationID:   convID,
				TriggerMessageID: srcMsgFirst,
				Agent:            *assignedAgent,
				RequesterUserID:  actorID,
				Prompt:           prompt,
			})
		}
	}

	return dto, nil
}

func (s *Service) GetWorkItem(ctx context.Context, channelID, actorID, itemID string) (protocol.WorkItemDto, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	item, err := s.store.GetWorkItem(ctx, cid, itemID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkItemDto{}, ErrWorkItemNotFound
		}
		return protocol.WorkItemDto{}, err
	}
	canRead, err := s.eval.CanReadWorkItem(ctx, cid, actorID, itemID)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	if !canRead {
		return protocol.WorkItemDto{}, ErrForbidden
	}
	s.hydrateWorkItemDelivery(ctx, cid, &item)
	return item, nil
}

func (s *Service) PatchWorkItem(ctx context.Context, channelID, actorID, itemID string, req protocol.PatchWorkItemRequest) (protocol.WorkItemDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkItemDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	cur, err := s.store.GetWorkItem(ctx, cid, itemID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkItemDto{}, ErrWorkItemNotFound
		}
		return protocol.WorkItemDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	if !canWrite {
		return protocol.WorkItemDto{}, ErrForbidden
	}

	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "title cannot be empty", nil)
	}
	if req.Status != nil && !req.Status.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid status", nil)
	}
	if req.Priority != nil && !req.Priority.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid priority", nil)
	}
	if req.ProgressPct != nil && (*req.ProgressPct < 0 || *req.ProgressPct > 100) {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "progress_pct must be between 0 and 100", nil)
	}
	if req.CIStatus != nil && !req.CIStatus.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid ci_status", nil)
	}
	if req.AcceptanceStatus != nil && !req.AcceptanceStatus.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid acceptance_status", nil)
	}
	if req.IssueKind != nil && !req.IssueKind.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid issue_kind", nil)
	}
	if req.InvokeScope != nil && !req.InvokeScope.Valid() {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid invoke_scope", nil)
	}
	if req.PreviewURL != nil && strings.TrimSpace(*req.PreviewURL) != "" {
		if err := validateHTTPURL(*req.PreviewURL); err != nil {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "preview_url must be a valid http/https URL", err)
		}
	}
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		if err := s.validateParentNoCycle(ctx, cid, itemID, strings.TrimSpace(*req.ParentID)); err != nil {
			return protocol.WorkItemDto{}, err
		}
	}

	effStart := cur.StartAt
	if req.StartAt != nil {
		effStart = req.StartAt
	}
	effDue := cur.DueAt
	if req.DueAt != nil {
		effDue = req.DueAt
	}
	if effStart != nil && effDue != nil && *effStart > *effDue {
		return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "start_at must be <= due_at", nil)
	}

	effKind := cur.AssigneeKind
	if req.AssigneeKind != nil {
		if !req.AssigneeKind.Valid() {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid assignee_kind", nil)
		}
		effKind = req.AssigneeKind
	}
	effAssignee := cur.AssigneeID
	if req.AssigneeID != nil {
		effAssignee = req.AssigneeID
	}

	var newlyAssignedAgent *protocol.AgentProfileDto
	if effKind != nil && *effKind == protocol.PrincipalKindAgent && (req.AssigneeKind != nil || req.AssigneeID != nil) {
		if effAssignee == nil {
			return protocol.WorkItemDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "assignee_id is required", nil)
		}
		ag, err := s.validateAgentAssignee(ctx, cid, actorID, *effAssignee)
		if err != nil {
			return protocol.WorkItemDto{}, err
		}
		changed := cur.AssigneeKind == nil || *cur.AssigneeKind != protocol.PrincipalKindAgent || cur.AssigneeID == nil || *cur.AssigneeID != *effAssignee
		if changed {
			newlyAssignedAgent = &ag
		}
	}

	patch := store.WorkItemPatch{
		DescriptionMD:  req.DescriptionMD,
		Status:         req.Status,
		Priority:       req.Priority,
		AssigneeKind:   req.AssigneeKind,
		AssigneeID:     req.AssigneeID,
		ReviewerUserID: req.ReviewerUserID,
		MilestoneID:    req.MilestoneID,
		StartAt:        req.StartAt,
		DueAt:          req.DueAt,
		ProgressPct:    req.ProgressPct,
		BoardOrder:     req.BoardOrder,
	}
	if req.Title != nil {
		t := strings.TrimSpace(*req.Title)
		patch.Title = &t
	}
	if req.Labels != nil {
		labels := store.NormalizeStringsSet(req.Labels)
		patch.Labels = &labels
	}

	updated, err := s.store.PatchWorkItem(ctx, cid, itemID, patch, s.clock())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkItemDto{}, ErrWorkItemNotFound
		}
		return protocol.WorkItemDto{}, err
	}
	prevStatus := cur.Status
	s.hydrateWorkItemDelivery(ctx, cid, &cur)
	var prevCI protocol.WorkItemCiStatus
	if cur.CIStatus != nil {
		prevCI = *cur.CIStatus
	}

	if err := s.persistWorkItemDeliveryFields(ctx, cid, updated.ID, WorkItemDeliveryPatch{
		ProjectID:        req.ProjectID,
		IssueKind:        req.IssueKind,
		ParentID:         req.ParentID,
		LinkedThreadID:   req.LinkedThreadID,
		GitBranch:        req.GitBranch,
		PRURL:            req.PRURL,
		PreviewURL:       req.PreviewURL,
		CIStatus:         req.CIStatus,
		AcceptanceStatus: req.AcceptanceStatus,
		InvokeScope:      req.InvokeScope,
	}); err != nil {
		return protocol.WorkItemDto{}, err
	}
	s.hydrateWorkItemDelivery(ctx, cid, &updated)
	s.recordDeliveryAssetsIfAny(ctx, cid, actorID, updated)
	s.runWorkflowTransitionHooks(ctx, cid, actorID, prevStatus, prevCI, updated)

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
	if hooks := s.getHooks(); hooks != nil {
		hooks.OnWorkItemChanged(ctx, updated, false, nil)
	}

	if newlyAssignedAgent != nil {
		convID := s.pickExecutionConversationID(ctx, cid, actorID, updated.SourceConversationID)
		if convID != "" {
			prompt := updated.Title
			if strings.TrimSpace(updated.DescriptionMD) != "" {
				prompt = updated.Title + "\n\n" + updated.DescriptionMD
			}
			var trigMsgID *string
			if len(updated.SourceMessageIds) > 0 {
				m := updated.SourceMessageIds[0]
				trigMsgID = &m
			}
			_, _ = s.CreateAndAssignExecution(ctx, cid, CreateExecutionParams{
				WorkItemID:       &updated.ID,
				ConversationID:   convID,
				TriggerMessageID: trigMsgID,
				Agent:            *newlyAssignedAgent,
				RequesterUserID:  actorID,
				Prompt:           prompt,
			})
		}
	}

	return updated, nil
}

func (s *Service) pickExecutionConversationID(ctx context.Context, channelID, actorID string, preferred *string) string {
	if preferred != nil && strings.TrimSpace(*preferred) != "" {
		return strings.TrimSpace(*preferred)
	}
	if conv, err := s.store.GetConversation(ctx, channelID, "cnv_general", actorID); err == nil {
		return conv.ID
	}
	convs, err := s.store.ListConversations(ctx, channelID, actorID)
	if err == nil && len(convs) > 0 {
		return convs[0].ID
	}
	return "cnv_general"
}

// --- Gantt Dependencies ---

func (s *Service) CreateDependency(ctx context.Context, channelID, actorID string, req protocol.CreateWorkDependencyRequest) (protocol.WorkItemDependencyDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkItemDependencyDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.WorkItemDependencyDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkItemDependencyDto{}, err
	}
	if !canWrite {
		return protocol.WorkItemDependencyDto{}, ErrForbidden
	}
	pred := strings.TrimSpace(req.PredecessorID)
	succ := strings.TrimSpace(req.SuccessorID)
	if pred == "" || succ == "" {
		return protocol.WorkItemDependencyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "predecessor_id and successor_id are required", nil)
	}
	relType := protocol.DependencyRelationTypeFinishToStart
	if req.RelationType != nil {
		if !req.RelationType.Valid() {
			return protocol.WorkItemDependencyDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid relation_type", nil)
		}
		relType = *req.RelationType
	}

	dto, err := s.store.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID:            protocol.NewID(protocol.IdPrefixWorkDependency),
		ChannelID:     cid,
		PredecessorID: pred,
		SuccessorID:   succ,
		RelationType:  relType,
		CreatedAt:     s.clock(),
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrDependencyCycle):
			return protocol.WorkItemDependencyDto{}, ErrDependencyCycle
		case errors.Is(err, store.ErrDuplicate):
			return protocol.WorkItemDependencyDto{}, ErrConflict
		case errors.Is(err, store.ErrNotFound):
			return protocol.WorkItemDependencyDto{}, ErrWorkItemNotFound
		default:
			return protocol.WorkItemDependencyDto{}, err
		}
	}

	if b := s.getBroadcaster(); b != nil {
		dtoCopy := dto
		did := dto.ID
		b.BroadcastWorkUpdated(cid, protocol.ExecWorkUpdatedPayload{
			ChannelID:    cid,
			ChangeKind:   protocol.ExecWorkChangeKindDependencyCreated,
			Dependency:   &dtoCopy,
			DependencyID: &did,
		})
	}
	return dto, nil
}

func (s *Service) DeleteDependency(ctx context.Context, channelID, actorID, depID string) (protocol.DeleteResult, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if !canWrite {
		return protocol.DeleteResult{}, ErrForbidden
	}
	if err := s.store.DeleteWorkDependency(ctx, cid, depID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.DeleteResult{}, ErrNotFound
		}
		return protocol.DeleteResult{}, err
	}
	if b := s.getBroadcaster(); b != nil {
		did := depID
		b.BroadcastWorkUpdated(cid, protocol.ExecWorkUpdatedPayload{
			ChannelID:    cid,
			ChangeKind:   protocol.ExecWorkChangeKindDependencyDeleted,
			DependencyID: &did,
		})
	}
	return protocol.DeleteResult{Deleted: true, ID: depID}, nil
}

// --- Milestones ---

func (s *Service) ListMilestones(ctx context.Context, channelID, actorID string) (protocol.WorkMilestonesListResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.WorkMilestonesListResponse{}, err
	}
	if _, err := s.store.GetChannelMember(ctx, cid, actorID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkMilestonesListResponse{}, ErrForbidden
		}
		return protocol.WorkMilestonesListResponse{}, err
	}
	all, err := s.store.ListWorkMilestones(ctx, cid)
	if err != nil {
		return protocol.WorkMilestonesListResponse{}, err
	}
	visible, err := s.eval.FilterVisibleMilestones(ctx, cid, actorID, all)
	if err != nil {
		return protocol.WorkMilestonesListResponse{}, err
	}
	return protocol.WorkMilestonesListResponse{Items: nonNilSlice(visible)}, nil
}

func (s *Service) CreateMilestone(ctx context.Context, channelID, actorID string, req protocol.CreateWorkMilestoneRequest) (protocol.WorkMilestoneDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkMilestoneDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.WorkMilestoneDto{}, err
	}
	canWrite, err := s.eval.CanWriteWork(ctx, cid, actorID)
	if err != nil {
		return protocol.WorkMilestoneDto{}, err
	}
	if !canWrite {
		return protocol.WorkMilestoneDto{}, ErrForbidden
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || req.TargetDate <= 0 {
		return protocol.WorkMilestoneDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "title and positive target_date are required", nil)
	}
	state := protocol.MilestoneStateOpen
	if req.State != nil {
		if !req.State.Valid() {
			return protocol.WorkMilestoneDto{}, newWorkError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid milestone state", nil)
		}
		state = *req.State
	}

	dto, err := s.store.CreateWorkMilestone(ctx, store.WorkMilestoneRecord{
		ID:         protocol.NewID(protocol.IdPrefixMilestone),
		ChannelID:  cid,
		Title:      title,
		TargetDate: req.TargetDate,
		State:      state,
		CreatedAt:  s.clock(),
	})
	if err != nil {
		return protocol.WorkMilestoneDto{}, err
	}
	if b := s.getBroadcaster(); b != nil {
		mCopy := dto
		b.BroadcastWorkUpdated(cid, protocol.ExecWorkUpdatedPayload{
			ChannelID:  cid,
			ChangeKind: protocol.ExecWorkChangeKindMilestoneCreated,
			Milestone:  &mCopy,
		})
	}
	return dto, nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func fmtSummaryBody(title string) string {
	return fmt.Sprintf("Work item created: %s", title)
}
