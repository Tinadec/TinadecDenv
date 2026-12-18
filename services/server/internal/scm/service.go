package scm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// WriteGate enforces SelfHost 7-day offline grace write protection.
// Implemented directly by license.LicenseGate (nil on Official).
type WriteGate interface {
	AllowWrite(ctx context.Context) error
}

// WorkBroadcaster pushes exec.work_updated events to WebSocket clients.
// Implemented directly by *gateway.Hub.
type WorkBroadcaster interface {
	BroadcastWorkUpdated(channelID string, payload protocol.ExecWorkUpdatedPayload)
}

// IMBadgeBridge posts and updates work_card chat badges without importing work or gateway.
// Implemented directly by *im.Service.
type IMBadgeBridge interface {
	PostSystemOrAgentMessage(ctx context.Context, params im.SystemMessageParams) (protocol.MessageDto, error)
	EditMessage(ctx context.Context, channelID, actorID, msgID, bodyText string, payloadJSON map[string]json.RawMessage) (protocol.MessageDto, error)
}

// InboundEventSummary is delivered to optional Autopilot / Work listeners when webhooks arrive.
type InboundEventSummary struct {
	ChannelID      string
	ConnectionID   string
	Provider       protocol.ScmProvider
	RepoFullName   string
	Kind           string // issue | pull_request | pr_comment | ci_status
	Action         string
	ExternalNumber int64
	WorkItemID     string
	Title          string
	CommentBody    string
	Labels         []string
	HeadBranch     string
	CIStatus       string
	ExternalURL    string
}

// InboundEventHook receives normalized inbound SCM events (used by Autopilot rules).
type InboundEventHook func(ctx context.Context, evt InboundEventSummary)

// Config configures the SCM bidirectional sync service.
type Config struct {
	Store                  store.Store
	Gate                   WriteGate       // nil on Official, non-nil on SelfHost
	IM                     IMBadgeBridge   // wired via Config or SetIMBridge
	Broadcaster            WorkBroadcaster // wired via Config or SetBroadcaster
	Evaluator              *perm.Evaluator // optional; constructed from Store if nil
	Registry               *Registry       // optional; defaults to DefaultRegistry() (github, cnb, gitee, gitlab)
	EventHook              InboundEventHook
	DataDir                string
	PublicURL              string
	EncryptionKey          []byte
	HTTPClient             *http.Client
	RegisterRemoteWebhook  bool          // attempt remote webhook registration in CreateConnection
	RequireRemoteWebhook   bool          // fail CreateConnection if remote webhook registration fails
	WebhookTimestampWindow time.Duration // Gitee timestamp anti-replay window; defaults to 1h (<0 disables)
	Clock                  func() int64
}

// Service implements SCM connections, webhook verification/ingestion, and work.DomainHooks outbound sync.
type Service struct {
	cfg        Config
	store      store.Store
	gate       WriteGate
	eval       *perm.Evaluator
	clock      func() int64
	aesKey     []byte
	httpClient *http.Client
	registry   *Registry

	hookMu    sync.RWMutex
	eventHook InboundEventHook

	imMu sync.RWMutex
	im   IMBadgeBridge

	bcastMu     sync.RWMutex
	broadcaster WorkBroadcaster

	syncMu     sync.Mutex
	lastSynced map[string]syncedSnapshot

	extLock   *keyedMutex
	badgeLock *keyedMutex
}

// NewService constructs an SCM Service and resolves AES-256-GCM sealing keys.
func NewService(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Store == nil {
		return nil, errors.New("scm: Store is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.Evaluator == nil {
		cfg.Evaluator = perm.NewEvaluator(cfg.Store, cfg.Store, cfg.Store)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.WebhookTimestampWindow == 0 {
		cfg.WebhookTimestampWindow = 1 * time.Hour
	}
	reg := cfg.Registry
	if reg == nil {
		reg = DefaultRegistry()
	}

	aesKey, err := resolveAESKey(ctx, cfg)
	if err != nil {
		return nil, err
	}

	return &Service{
		cfg:         cfg,
		store:       cfg.Store,
		gate:        cfg.Gate,
		eval:        cfg.Evaluator,
		clock:       cfg.Clock,
		aesKey:      aesKey,
		httpClient:  cfg.HTTPClient,
		registry:    reg,
		eventHook:   cfg.EventHook,
		im:          cfg.IM,
		broadcaster: cfg.Broadcaster,
		lastSynced:  make(map[string]syncedSnapshot),
		extLock:     newKeyedMutex(),
		badgeLock:   newKeyedMutex(),
	}, nil
}

// Registry returns the compile-time ScmProvider Registry backing this Service.
func (s *Service) Registry() *Registry { return s.registry }

// SetEventHook wires an optional Autopilot/event observer for inbound SCM webhooks.
func (s *Service) SetEventHook(fn InboundEventHook) {
	s.hookMu.Lock()
	s.eventHook = fn
	s.hookMu.Unlock()
}

func (s *Service) notifyAutopilotHook(ctx context.Context, conn scmConnectionRecord, evt inboundSCMEvent, workItemID string) {
	s.hookMu.RLock()
	fn := s.eventHook
	s.hookMu.RUnlock()
	if fn == nil {
		return
	}
	fn(ctx, InboundEventSummary{
		ChannelID:      conn.ChannelID,
		ConnectionID:   conn.ID,
		Provider:       conn.Provider,
		RepoFullName:   conn.RepoFullName,
		Kind:           string(evt.Kind),
		Action:         evt.Action,
		ExternalNumber: evt.ExternalNumber,
		WorkItemID:     workItemID,
		Title:          evt.Title,
		CommentBody:    evt.CommentBody,
		Labels:         evt.Labels,
		HeadBranch:     evt.HeadBranch,
		CIStatus:       evt.CIStatus,
		ExternalURL:    evt.ExternalURL,
	})
}

// SetIMBridge wires or replaces the IMBadgeBridge after construction.
func (s *Service) SetIMBridge(imBridge IMBadgeBridge) {
	s.imMu.Lock()
	s.im = imBridge
	s.imMu.Unlock()
}

// SetBroadcaster wires or replaces the WorkBroadcaster after construction.
func (s *Service) SetBroadcaster(b WorkBroadcaster) {
	s.bcastMu.Lock()
	s.broadcaster = b
	s.bcastMu.Unlock()
}

func (s *Service) getIMBridge() IMBadgeBridge {
	s.imMu.RLock()
	defer s.imMu.RUnlock()
	return s.im
}

func (s *Service) getBroadcaster() WorkBroadcaster {
	s.bcastMu.RLock()
	defer s.bcastMu.RUnlock()
	return s.broadcaster
}

func (s *Service) allowWrite(ctx context.Context) error {
	if s.gate == nil {
		return nil
	}
	err := s.gate.AllowWrite(ctx)
	if err == nil {
		return nil
	}
	if errors.Is(err, license.ErrReadonlyExpired) {
		return ErrReadonlyExpired
	}
	if le, ok := license.AsLicenseError(err); ok {
		return newError(le.HTTPStatus, le.Code, le.Message, err)
	}
	return err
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
				return "", ErrNotActivated
			}
			return "", err
		}
		return ch.ID, nil
	}
	return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id is required", nil)
}

func buildWebhookURL(publicURL string, provider protocol.ScmProvider, connID string) string {
	base := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	path := "/api/v1/webhooks/scm/" + string(provider) + "/" + connID
	if base == "" {
		return path
	}
	return base + path
}

// CreateConnection creates and persists an SCM repository binding with AES-256-GCM encrypted access_token.
func (s *Service) CreateConnection(ctx context.Context, channelID, actorID string, req protocol.CreateScmConnectionRequest) (protocol.CreateScmConnectionResponse, error) {
	uid := strings.TrimSpace(actorID)
	if uid == "" {
		return protocol.CreateScmConnectionResponse{}, ErrUnauthorized
	}
	if err := s.allowWrite(ctx); err != nil {
		return protocol.CreateScmConnectionResponse{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.CreateScmConnectionResponse{}, err
	}
	canManage, err := s.eval.CanManageChannel(ctx, cid, uid)
	if err != nil {
		return protocol.CreateScmConnectionResponse{}, err
	}
	if !canManage {
		return protocol.CreateScmConnectionResponse{}, ErrForbidden
	}

	if !req.Provider.Valid() {
		return protocol.CreateScmConnectionResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid SCM provider", nil)
	}
	provImpl, err := s.providerFor(req.Provider)
	if err != nil {
		return protocol.CreateScmConnectionResponse{}, err
	}
	normBaseURL, repoFullName, err := provImpl.ValidateRepo(req.BaseURL, req.RepoFullName)
	if err != nil {
		return protocol.CreateScmConnectionResponse{}, err
	}
	token := strings.TrimSpace(req.AccessToken)
	if token == "" {
		return protocol.CreateScmConnectionResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "access_token is required", nil)
	}

	syncIssues := true
	if req.SyncIssues != nil {
		syncIssues = *req.SyncIssues
	}
	syncPRs := true
	if req.SyncPRs != nil {
		syncPRs = *req.SyncPRs
	}

	var webhookSecret string
	if req.WebhookSecret != nil && strings.TrimSpace(*req.WebhookSecret) != "" {
		webhookSecret = strings.TrimSpace(*req.WebhookSecret)
	} else {
		webhookSecret, err = generateWebhookSecret()
		if err != nil {
			return protocol.CreateScmConnectionResponse{}, err
		}
	}

	connID := protocol.NewID(protocol.IdPrefixSCMConnection)
	webhookURL := buildWebhookURL(s.cfg.PublicURL, req.Provider, connID)

	tokenEnc, err := s.encryptSecret(cid, token)
	if err != nil {
		return protocol.CreateScmConnectionResponse{}, err
	}

	rec := scmConnectionRecord{
		ID:             connID,
		ChannelID:      cid,
		Provider:       req.Provider,
		BaseURL:        normBaseURL,
		RepoFullName:   repoFullName,
		AccessTokenEnc: tokenEnc,
		WebhookSecret:  webhookSecret,
		SyncIssues:     syncIssues,
		SyncPRs:        syncPRs,
		CreatedAt:      s.clock(),
	}

	if s.cfg.RegisterRemoteWebhook || s.cfg.RequireRemoteWebhook {
		if regErr := s.registerRemoteWebhook(ctx, rec, token, webhookURL); regErr != nil && s.cfg.RequireRemoteWebhook {
			return protocol.CreateScmConnectionResponse{}, regErr
		}
	}

	if err := s.insertSCMConnection(ctx, rec); err != nil {
		return protocol.CreateScmConnectionResponse{}, err
	}

	return protocol.CreateScmConnectionResponse{
		Connection:    rec.toDto(),
		WebhookURL:    webhookURL,
		WebhookSecret: webhookSecret,
	}, nil
}

// HandleWebhook verifies raw-body signatures/tokens and processes inbound SCM webhook events.
func (s *Service) HandleWebhook(ctx context.Context, providerStr, bindingID string, hdr http.Header, rawBody []byte) (protocol.ScmWebhookResponse, error) {
	prov := protocol.ScmProvider(strings.ToLower(strings.TrimSpace(providerStr)))
	if !prov.Valid() {
		return protocol.ScmWebhookResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported SCM provider", nil)
	}
	bid := strings.TrimSpace(bindingID)
	if bid == "" {
		return protocol.ScmWebhookResponse{}, ErrConnectionNotFound
	}
	conn, err := s.getSCMConnectionByID(ctx, bid)
	if err != nil {
		return protocol.ScmWebhookResponse{}, err
	}
	if conn.Provider != prov {
		return protocol.ScmWebhookResponse{}, ErrConnectionNotFound
	}

	if err := verifyWebhookSignature(s.registry, prov, conn.WebhookSecret, hdr, rawBody, s.clock(), s.cfg.WebhookTimestampWindow); err != nil {
		return protocol.ScmWebhookResponse{}, err
	}

	if err := s.allowWrite(ctx); err != nil {
		return protocol.ScmWebhookResponse{}, err
	}

	evt, err := parseInboundEvent(s.registry, conn, hdr, rawBody)
	if err != nil {
		return protocol.ScmWebhookResponse{}, err
	}

	processed, err := s.processInboundEvent(ctx, conn, evt)
	if err != nil {
		return protocol.ScmWebhookResponse{}, err
	}

	return protocol.ScmWebhookResponse{
		Accepted:        true,
		ProcessedEvents: processed,
	}, nil
}

// OnApprovalRequested implements work.DomainHooks (no-op for SCM).
func (s *Service) OnApprovalRequested(context.Context, protocol.ApprovalRequestDto) {}

// OnWorkItemChanged implements work.DomainHooks for outbound Work Center -> SCM sync.
func (s *Service) OnWorkItemChanged(ctx context.Context, item protocol.WorkItemDto, createSCMIssue bool, scmConnectionID *string) {
	if isInboundSyncContext(ctx) {
		return
	}
	if err := s.allowWrite(ctx); err != nil {
		return
	}

	if createSCMIssue {
		var conn scmConnectionRecord
		var err error
		if scmConnectionID != nil && strings.TrimSpace(*scmConnectionID) != "" {
			conn, err = s.getSCMConnection(ctx, item.ChannelID, strings.TrimSpace(*scmConnectionID))
		} else {
			conns, lErr := s.listSCMConnections(ctx, item.ChannelID)
			if lErr != nil || len(conns) == 0 {
				return
			}
			for _, c := range conns {
				if c.SyncIssues {
					conn = c
					break
				}
			}
			if conn.ID == "" {
				conn = conns[0]
			}
		}
		if err != nil || conn.ID == "" || !conn.SyncIssues {
			return
		}
		token, err := s.decryptSecret(item.ChannelID, conn.AccessTokenEnc)
		if err != nil || token == "" {
			return
		}
		res, err := s.createRemoteIssue(ctx, conn, token, item)
		if err != nil {
			return
		}
		link, err := s.upsertSCMWorkLink(ctx, scmWorkLinkRecord{
			ID:              protocol.NewID(protocol.IdPrefixSCMWorkLink),
			ChannelID:       item.ChannelID,
			WorkItemID:      item.ID,
			SCMConnectionID: conn.ID,
			Provider:        conn.Provider,
			LinkKind:        protocol.ScmLinkKindIssue,
			ExternalNumber:  res.Number,
			ExternalURL:     res.URL,
			ExternalState:   res.State,
			UpdatedAt:       s.clock(),
		})
		if err != nil {
			return
		}
		s.recordSyncSnapshot(link.ID, item.Title, item.DescriptionMD, link.ExternalState)
		s.afterInboundWorkSync(ctx, item.ChannelID, item)
		return
	}

	links, err := s.listSCMWorkLinksByWorkItem(ctx, item.ChannelID, item.ID)
	if err != nil || len(links) == 0 {
		return
	}
	targetState := "open"
	if item.Status == protocol.WorkItemStatusDone || item.Status == protocol.WorkItemStatusCancelled {
		targetState = "closed"
	}

	for _, link := range links {
		if link.LinkKind == protocol.ScmLinkKindPullRequest && link.ExternalState == "merged" {
			continue
		}
		if s.shouldSuppressOutbound(link.ID, item.Title, item.DescriptionMD, targetState) {
			continue
		}
		conn, cErr := s.getSCMConnection(ctx, item.ChannelID, link.SCMConnectionID)
		if cErr != nil {
			continue
		}
		if link.LinkKind == protocol.ScmLinkKindIssue && !conn.SyncIssues {
			continue
		}
		if link.LinkKind == protocol.ScmLinkKindPullRequest && !conn.SyncPRs {
			continue
		}
		token, dErr := s.decryptSecret(item.ChannelID, conn.AccessTokenEnc)
		if dErr != nil || token == "" {
			continue
		}
		if uErr := s.updateRemoteIssueOrPR(ctx, conn, token, link, item.Title, item.DescriptionMD, targetState); uErr != nil {
			continue
		}
		_ = s.updateSCMWorkLinkState(ctx, link.ID, targetState, s.clock())
		s.recordSyncSnapshot(link.ID, item.Title, item.DescriptionMD, targetState)
	}
}

// SyncIssues fetches remote issues for connID via the registered ScmProvider.
func (s *Service) SyncIssues(ctx context.Context, channelID, connID string, opts SyncOptions) ([]RemoteIssue, error) {
	conn, err := s.getSCMConnection(ctx, channelID, connID)
	if err != nil {
		return nil, err
	}
	prov, err := s.providerFor(conn.Provider)
	if err != nil {
		return nil, err
	}
	token, err := s.decryptSecret(channelID, conn.AccessTokenEnc)
	if err != nil {
		return nil, err
	}
	return prov.SyncIssues(ctx, s, conn.toRepoConfig(), token, opts)
}

// ListPullRequests fetches remote PRs/MRs for connID via the registered ScmProvider.
func (s *Service) ListPullRequests(ctx context.Context, channelID, connID string, opts SyncOptions) ([]RemotePullRequest, error) {
	conn, err := s.getSCMConnection(ctx, channelID, connID)
	if err != nil {
		return nil, err
	}
	prov, err := s.providerFor(conn.Provider)
	if err != nil {
		return nil, err
	}
	token, err := s.decryptSecret(channelID, conn.AccessTokenEnc)
	if err != nil {
		return nil, err
	}
	return prov.ListPullRequests(ctx, s, conn.toRepoConfig(), token, opts)
}

// GetCIStatus fetches remote CI status for connID/ref via the registered ScmProvider.
func (s *Service) GetCIStatus(ctx context.Context, channelID, connID, ref string) (RemoteCIStatus, error) {
	conn, err := s.getSCMConnection(ctx, channelID, connID)
	if err != nil {
		return RemoteCIStatus{}, err
	}
	prov, err := s.providerFor(conn.Provider)
	if err != nil {
		return RemoteCIStatus{}, err
	}
	token, err := s.decryptSecret(channelID, conn.AccessTokenEnc)
	if err != nil {
		return RemoteCIStatus{}, err
	}
	return prov.GetCIStatus(ctx, s, conn.toRepoConfig(), token, ref)
}

// CreateCloudWorkspace discovers optional CloudWorkspaceProvider capability at compile-time interface level.
func (s *Service) CreateCloudWorkspace(ctx context.Context, channelID, connID string, req CloudWorkspaceRequest) (CloudWorkspaceInfo, error) {
	conn, err := s.getSCMConnection(ctx, channelID, connID)
	if err != nil {
		return CloudWorkspaceInfo{}, err
	}
	prov, err := s.providerFor(conn.Provider)
	if err != nil {
		return CloudWorkspaceInfo{}, err
	}
	capProv, ok := prov.(CloudWorkspaceProvider)
	if !ok {
		return CloudWorkspaceInfo{}, newError(http.StatusNotImplemented, "capability_unsupported", "provider does not support cloud workspaces", nil)
	}
	token, err := s.decryptSecret(channelID, conn.AccessTokenEnc)
	if err != nil {
		return CloudWorkspaceInfo{}, err
	}
	return capProv.CreateCloudWorkspace(ctx, s, conn.toRepoConfig(), token, req)
}

// TriggerPipeline discovers optional PipelineTriggerProvider capability at compile-time interface level.
func (s *Service) TriggerPipeline(ctx context.Context, channelID, connID string, req PipelineTriggerRequest) (PipelineRunInfo, error) {
	conn, err := s.getSCMConnection(ctx, channelID, connID)
	if err != nil {
		return PipelineRunInfo{}, err
	}
	prov, err := s.providerFor(conn.Provider)
	if err != nil {
		return PipelineRunInfo{}, err
	}
	capProv, ok := prov.(PipelineTriggerProvider)
	if !ok {
		return PipelineRunInfo{}, newError(http.StatusNotImplemented, "capability_unsupported", "provider does not support pipeline triggering", nil)
	}
	token, err := s.decryptSecret(channelID, conn.AccessTokenEnc)
	if err != nil {
		return PipelineRunInfo{}, err
	}
	return capProv.TriggerPipeline(ctx, s, conn.toRepoConfig(), token, req)
}

// ServeCreateConnection handles POST /api/v1/scm/connections after RequireAdmin + RequireWriteGate.
func (s *Service) ServeCreateConnection(w http.ResponseWriter, r *http.Request, channelID, actorID string) {
	if r.Method != http.MethodPost {
		writeSCMError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	var req protocol.CreateScmConnectionRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeSCMError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON body", err))
		return
	}
	resp, err := s.CreateConnection(r.Context(), channelID, actorID, req)
	if err != nil {
		writeSCMError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, resp)
}

// ServeWebhook handles POST /api/v1/webhooks/scm/{provider}/{bindingId}.
func (s *Service) ServeWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSCMError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	provider := r.PathValue("provider")
	bindingID := r.PathValue("bindingId")
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeSCMError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "failed to read webhook body", err))
		return
	}
	resp, err := s.HandleWebhook(r.Context(), provider, bindingID, r.Header, rawBody)
	if err != nil {
		writeSCMError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

func writeJSONResponse(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, `{"code":"internal_error","message":"failed to encode JSON"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func writeSCMError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := strings.TrimSpace(w.Header().Get("X-Request-Id"))
	if reqID == "" {
		reqID = strings.TrimSpace(r.Header.Get("X-Request-Id"))
	}
	if reqID == "" {
		reqID = protocol.NewID("req_")
	}
	w.Header().Set("X-Request-Id", reqID)

	type problemErr interface {
		ToProblemDetails(requestID string) protocol.ProblemDetails
	}
	var pe problemErr
	var pd protocol.ProblemDetails
	status := http.StatusInternalServerError
	if errors.As(err, &pe) {
		pd = pe.ToProblemDetails(reqID)
		if pd.Status != nil && *pd.Status > 0 {
			status = int(*pd.Status)
		}
	} else {
		se := newError(http.StatusInternalServerError, "internal_error", "internal server error", err)
		pd = se.ToProblemDetails(reqID)
		status = http.StatusInternalServerError
	}
	if pd.Details == nil {
		pd.Details = map[string]json.RawMessage{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(pd)
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
