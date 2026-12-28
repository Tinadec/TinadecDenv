package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

type driverFactory func() ConnectorDriver

type runtimeEntry struct {
	driver   ConnectorDriver
	platform protocol.ConnectorPlatform
	credsFP  string
	started  bool
}

func credsFingerprint(creds map[string]string) string {
	if len(creds) == 0 {
		return "{}"
	}
	b, err := json.Marshal(creds)
	if err != nil {
		return ""
	}
	return string(b)
}

// Service manages omni-channel connector bindings, webhook/WS/poller ingestion,
// identity mapping, and anti-loop outbound forwarding.
type Service struct {
	cfg        Config
	store      store.Store
	gate       WriteGate
	eval       *perm.Evaluator
	clock      func() int64
	aesKey     []byte
	httpClient *http.Client

	factories map[protocol.ConnectorPlatform]driverFactory

	imMu sync.RWMutex
	im   IMBridge

	bcastMu sync.RWMutex
	bcast   WorkBroadcaster

	updaterMu   sync.RWMutex
	workUpdater WorkUpdater

	creatorMu   sync.RWMutex
	workCreator WorkCreator

	compMu     sync.RWMutex
	compRouter CompanionDispatcher

	rtMu     sync.Mutex
	bgCtx    context.Context
	bgCancel context.CancelFunc
	runtimes map[string]*runtimeEntry
}

// NewService constructs the connectors Service and registers all 5 platform drivers.
func NewService(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Store == nil {
		return nil, errors.New("connectors: Store is required")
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
	if cfg.QQAPIBaseURL == "" {
		cfg.QQAPIBaseURL = "https://api.sgroup.qq.com"
	}
	if cfg.QQTokenURL == "" {
		cfg.QQTokenURL = "https://bots.qq.com/app/getAppAccessToken"
	}
	if cfg.WeComAPIBaseURL == "" {
		cfg.WeComAPIBaseURL = "https://qyapi.weixin.qq.com"
	}
	if cfg.LarkAPIBaseURL == "" {
		cfg.LarkAPIBaseURL = "https://open.feishu.cn"
	}
	if cfg.DingTalkAPIBaseURL == "" {
		cfg.DingTalkAPIBaseURL = "https://api.dingtalk.com"
	}
	if cfg.DiscordAPIBaseURL == "" {
		cfg.DiscordAPIBaseURL = "https://discord.com/api/v10"
	}
	if cfg.PublicBaseURL == "" {
		cfg.PublicBaseURL = "https://denv.lincube.top"
	}
	if cfg.SlackAPIBaseURL == "" {
		cfg.SlackAPIBaseURL = "https://slack.com/api"
	}
	if cfg.TelegramAPIBaseURL == "" {
		cfg.TelegramAPIBaseURL = "https://api.telegram.org"
	}
	if cfg.SlackReplayWindow <= 0 {
		cfg.SlackReplayWindow = 300 * time.Second
	}
	if cfg.TelegramPollInterval <= 0 {
		cfg.TelegramPollInterval = 2 * time.Second
	}

	aesKey, err := resolveAESKey(ctx, cfg)
	if err != nil {
		return nil, err
	}

	s := &Service{
		cfg:         cfg,
		store:       cfg.Store,
		gate:        cfg.Gate,
		eval:        cfg.Evaluator,
		clock:       cfg.Clock,
		aesKey:      aesKey,
		httpClient:  cfg.HTTPClient,
		im:          cfg.IM,
		bcast:       cfg.WorkBroadcaster,
		workUpdater: cfg.WorkUpdater,
		workCreator: cfg.WorkCreator,
		compRouter:  cfg.CompanionDispatcher,
		runtimes:    make(map[string]*runtimeEntry),
	}
	s.factories = map[protocol.ConnectorPlatform]driverFactory{
		protocol.ConnectorPlatformQq:       func() ConnectorDriver { return newQQDriver() },
		protocol.ConnectorPlatformWecom:    func() ConnectorDriver { return newWeComDriver() },
		protocol.ConnectorPlatformWechat:   func() ConnectorDriver { return newWeChatDriver() },
		protocol.ConnectorPlatformLark:     func() ConnectorDriver { return newLarkDriver() },
		protocol.ConnectorPlatformDingtalk: func() ConnectorDriver { return newDingTalkDriver() },
		protocol.ConnectorPlatformDiscord:  func() ConnectorDriver { return newDiscordDriver() },
		protocol.ConnectorPlatformSlack:    func() ConnectorDriver { return newSlackDriver() },
		protocol.ConnectorPlatformTelegram: func() ConnectorDriver { return newTelegramDriver() },
	}
	return s, nil
}

// SetIMBridge wires or replaces the IMBridge after construction.
func (s *Service) SetIMBridge(imBridge IMBridge) {
	s.imMu.Lock()
	s.im = imBridge
	s.imMu.Unlock()
}

// SetWorkBroadcaster wires or replaces the WorkBroadcaster after construction.
func (s *Service) SetWorkBroadcaster(b WorkBroadcaster) {
	s.bcastMu.Lock()
	s.bcast = b
	s.bcastMu.Unlock()
}

// SetWorkUpdater wires or replaces the WorkUpdater after construction.
func (s *Service) SetWorkUpdater(u WorkUpdater) {
	s.updaterMu.Lock()
	s.workUpdater = u
	s.updaterMu.Unlock()
}

// SetWorkCreator wires or replaces the WorkCreator after construction.
func (s *Service) SetWorkCreator(c WorkCreator) {
	s.creatorMu.Lock()
	s.workCreator = c
	s.creatorMu.Unlock()
}

// SetCompanionDispatcher wires or replaces the CompanionDispatcher (OfficeBridge adapter).
func (s *Service) SetCompanionDispatcher(d CompanionDispatcher) {
	s.compMu.Lock()
	s.compRouter = d
	s.compMu.Unlock()
}

func (s *Service) getWorkCreator() WorkCreator {
	s.creatorMu.RLock()
	defer s.creatorMu.RUnlock()
	return s.workCreator
}

func (s *Service) getCompanionDispatcher() CompanionDispatcher {
	s.compMu.RLock()
	defer s.compMu.RUnlock()
	return s.compRouter
}

func (s *Service) buildDeepLink(spaceID, convID, focusID string) string {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	if base == "" {
		base = "https://denv.lincube.top"
	}
	link := base + "/s/" + spaceID
	if convID != "" {
		link += "/c/" + convID
	}
	if focusID != "" {
		link += "?focus=" + focusID
	}
	return link
}

func (s *Service) getIM() IMBridge {
	s.imMu.RLock()
	defer s.imMu.RUnlock()
	return s.im
}

func (s *Service) getBroadcaster() WorkBroadcaster {
	s.bcastMu.RLock()
	defer s.bcastMu.RUnlock()
	return s.bcast
}

func (s *Service) getWorkUpdater() WorkUpdater {
	s.updaterMu.RLock()
	defer s.updaterMu.RUnlock()
	return s.workUpdater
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

func (s *Service) driverForBinding(bindingID string, platform protocol.ConnectorPlatform, creds map[string]string) (ConnectorDriver, error) {
	fp := credsFingerprint(creds)
	s.rtMu.Lock()
	if entry, ok := s.runtimes[bindingID]; ok {
		if entry.platform == platform && entry.credsFP == fp {
			s.rtMu.Unlock()
			return entry.driver, nil
		}
		delete(s.runtimes, bindingID)
		s.rtMu.Unlock()
		_ = entry.driver.Stop(context.Background())
	} else {
		s.rtMu.Unlock()
	}

	factory, ok := s.factories[platform]
	if !ok {
		return nil, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported connector platform", nil)
	}
	drv := factory()
	s.rtMu.Lock()
	if entry, ok := s.runtimes[bindingID]; ok {
		if entry.platform == platform && entry.credsFP == fp {
			s.rtMu.Unlock()
			return entry.driver, nil
		}
		delete(s.runtimes, bindingID)
		s.rtMu.Unlock()
		_ = entry.driver.Stop(context.Background())
		s.rtMu.Lock()
	}
	s.runtimes[bindingID] = &runtimeEntry{
		driver:   drv,
		platform: platform,
		credsFP:  fp,
	}
	s.rtMu.Unlock()
	return drv, nil
}

func (s *Service) buildDriverContext(b bindingRecord, creds map[string]string) DriverContext {
	return DriverContext{
		Binding:     b.toDto(),
		Credentials: creds,
		HTTPClient:  s.httpClient,
		Config:      s.cfg,
		Clock:       s.clock,
		OnInbound: func(ctx context.Context, bindingID string, evt InboundEvent) error {
			binding, err := s.getBindingByID(ctx, bindingID)
			if err != nil {
				return err
			}
			if !binding.Enabled {
				return ErrConnectorDisabled
			}
			if binding.SyncMode == protocol.ConnectorSyncModeOutboundOnly {
				return ErrConnectorInboundDisabled
			}
			_, _, err = s.ingestInbound(ctx, binding, evt)
			return err
		},
		OnCard: func(ctx context.Context, bindingID string, card CardActionEvent) error {
			binding, err := s.getBindingByID(ctx, bindingID)
			if err != nil {
				return err
			}
			if !binding.Enabled {
				return ErrConnectorDisabled
			}
			if binding.SyncMode == protocol.ConnectorSyncModeOutboundOnly {
				return ErrConnectorInboundDisabled
			}
			_, err = s.applyCardAction(ctx, binding, card)
			return err
		},
	}
}

// Start launches background runtimes (WS long-connections, Socket Mode, Telegram polling) for enabled bindings.
func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	bindings, err := s.listAllEnabledBindings(ctx)
	if err != nil {
		return err
	}

	s.rtMu.Lock()
	if s.bgCancel != nil {
		s.rtMu.Unlock()
		return nil
	}
	bgCtx, cancel := context.WithCancel(ctx)
	s.bgCtx = bgCtx
	s.bgCancel = cancel
	s.rtMu.Unlock()

	for _, b := range bindings {
		_ = s.startBindingRuntime(bgCtx, b)
	}
	return nil
}

// Stop shuts down all active connector driver runtimes.
func (s *Service) Stop() {
	s.rtMu.Lock()
	cancel := s.bgCancel
	s.bgCancel = nil
	s.bgCtx = nil
	active := make([]ConnectorDriver, 0, len(s.runtimes))
	for id, entry := range s.runtimes {
		active = append(active, entry.driver)
		delete(s.runtimes, id)
	}
	s.rtMu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, drv := range active {
		_ = drv.Stop(context.Background())
	}
}

func (s *Service) startBindingRuntime(ctx context.Context, b bindingRecord) error {
	factory, ok := s.factories[b.Platform]
	if !ok {
		return nil
	}
	creds, err := s.decryptCredsMap(b.ChannelID, b.CredentialsEnc)
	if err != nil {
		return err
	}
	fp := credsFingerprint(creds)

	s.rtMu.Lock()
	if existing, exists := s.runtimes[b.ID]; exists {
		if existing.platform == b.Platform && existing.credsFP == fp {
			if existing.started {
				s.rtMu.Unlock()
				return nil
			}
			s.rtMu.Unlock()
			dctx := s.buildDriverContext(b, creds)
			if err := existing.driver.Start(ctx, dctx); err != nil {
				return err
			}
			s.rtMu.Lock()
			if cur, ok := s.runtimes[b.ID]; ok && cur == existing {
				cur.started = true
			}
			s.rtMu.Unlock()
			return nil
		}
		delete(s.runtimes, b.ID)
		s.rtMu.Unlock()
		_ = existing.driver.Stop(context.Background())
	} else {
		s.rtMu.Unlock()
	}

	drv := factory()
	dctx := s.buildDriverContext(b, creds)
	if err := drv.Start(ctx, dctx); err != nil {
		return err
	}
	s.rtMu.Lock()
	if old, exists := s.runtimes[b.ID]; exists {
		if old.platform == b.Platform && old.credsFP == fp {
			s.rtMu.Unlock()
			_ = drv.Stop(context.Background())
			return nil
		}
		delete(s.runtimes, b.ID)
		s.rtMu.Unlock()
		_ = old.driver.Stop(context.Background())
		s.rtMu.Lock()
	}
	s.runtimes[b.ID] = &runtimeEntry{
		driver:   drv,
		platform: b.Platform,
		credsFP:  fp,
		started:  true,
	}
	s.rtMu.Unlock()
	return nil
}

func (s *Service) stopBindingRuntime(bindingID string) {
	s.rtMu.Lock()
	old, exists := s.runtimes[bindingID]
	if exists {
		delete(s.runtimes, bindingID)
	}
	s.rtMu.Unlock()
	if exists {
		_ = old.driver.Stop(context.Background())
	}
}

func (s *Service) decryptCredsMap(channelID, enc string) (map[string]string, error) {
	plain, err := s.decryptCredentials(channelID, enc)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if strings.TrimSpace(plain) == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(plain), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListConnectors returns all connector bindings in a channel with credentials strictly redacted.
func (s *Service) ListConnectors(ctx context.Context, channelID, actorID string) (protocol.ConnectorsListResponse, error) {
	uid := strings.TrimSpace(actorID)
	if uid == "" {
		return protocol.ConnectorsListResponse{}, ErrUnauthorized
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ConnectorsListResponse{}, err
	}
	if _, err := s.store.GetChannelMember(ctx, cid, uid); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ConnectorsListResponse{}, ErrForbidden
		}
		return protocol.ConnectorsListResponse{}, err
	}
	items, err := s.listBindingsByChannel(ctx, cid)
	if err != nil {
		return protocol.ConnectorsListResponse{}, err
	}
	return protocol.ConnectorsListResponse{Items: items}, nil
}

// UpsertConnector validates admin privileges, conversation ownership, platform credentials,
// seals credentials with AES-256-GCM, and persists the connector binding.
func (s *Service) UpsertConnector(ctx context.Context, channelID, actorID string, platform protocol.ConnectorPlatform, req protocol.UpsertConnectorRequest) (protocol.ConnectorBindingDto, error) {
	uid := strings.TrimSpace(actorID)
	if uid == "" {
		return protocol.ConnectorBindingDto{}, ErrUnauthorized
	}
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ConnectorBindingDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ConnectorBindingDto{}, err
	}
	canManage, err := s.eval.CanManageChannel(ctx, cid, uid)
	if err != nil {
		return protocol.ConnectorBindingDto{}, err
	}
	if !canManage {
		return protocol.ConnectorBindingDto{}, ErrForbidden
	}

	factory, ok := s.factories[platform]
	if !ok {
		return protocol.ConnectorBindingDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported connector platform", nil)
	}
	convID := strings.TrimSpace(req.ConversationID)
	if convID == "" {
		return protocol.ConnectorBindingDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "conversation_id is required", nil)
	}

	extChanID := strings.TrimSpace(req.ExternalChannelID)
	if extChanID == "" {
		return protocol.ConnectorBindingDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "external_channel_id is required", nil)
	}
	syncMode := protocol.ConnectorSyncModeBidirectional
	if req.SyncMode != nil {
		if !req.SyncMode.Valid() {
			return protocol.ConnectorBindingDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid sync_mode", nil)
		}
		syncMode = *req.SyncMode
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	drv := factory()
	if err := drv.ValidateCredentials(req.Credentials); err != nil {
		return protocol.ConnectorBindingDto{}, err
	}

	credsJSON, err := json.Marshal(req.Credentials)
	if err != nil {
		return protocol.ConnectorBindingDto{}, err
	}
	credsEnc, err := s.encryptCredentials(cid, string(credsJSON))
	if err != nil {
		return protocol.ConnectorBindingDto{}, err
	}

	rec, err := s.upsertBinding(ctx, bindingRecord{
		ID:                protocol.NewID(protocol.IdPrefixConnectorBinding),
		ChannelID:         cid,
		Platform:          platform,
		ConversationID:    convID,
		ExternalChannelID: extChanID,
		CredentialsEnc:    credsEnc,
		SyncMode:          syncMode,
		Enabled:           enabled,
		CreatedAt:         s.clock(),
	})
	if err != nil {
		return protocol.ConnectorBindingDto{}, err
	}

	s.rtMu.Lock()
	bgCtx := s.bgCtx
	existing, hasRuntime := s.runtimes[rec.ID]
	s.rtMu.Unlock()
	if !rec.Enabled {
		s.stopBindingRuntime(rec.ID)
	} else if bgCtx != nil {
		_ = s.startBindingRuntime(bgCtx, rec)
	} else if hasRuntime {
		fp := credsFingerprint(req.Credentials)
		if existing.platform != rec.Platform || existing.credsFP != fp {
			s.stopBindingRuntime(rec.ID)
		}
	}

	return rec.toDto(), nil
}

// HandleWebhook verifies platform signature/token, checks binding state, and ingests events or card callbacks.
func (s *Service) HandleWebhook(ctx context.Context, platformStr, bindingID string, r *http.Request, rawBody []byte) (WebhookResponse, InboundResult, error) {
	plat := protocol.ConnectorPlatform(strings.ToLower(strings.TrimSpace(platformStr)))
	if _, ok := s.factories[plat]; !ok {
		return WebhookResponse{}, InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported connector platform", nil)
	}
	bid := strings.TrimSpace(bindingID)
	if bid == "" {
		return WebhookResponse{}, InboundResult{}, ErrConnectorNotFound
	}
	binding, err := s.getBindingByID(ctx, bid)
	if err != nil {
		return WebhookResponse{}, InboundResult{}, err
	}
	if binding.Platform != plat {
		return WebhookResponse{}, InboundResult{}, ErrConnectorNotFound
	}
	if !binding.Enabled {
		return WebhookResponse{}, InboundResult{}, ErrConnectorDisabled
	}
	if binding.SyncMode == protocol.ConnectorSyncModeOutboundOnly {
		return WebhookResponse{}, InboundResult{}, ErrConnectorInboundDisabled
	}

	creds, err := s.decryptCredsMap(binding.ChannelID, binding.CredentialsEnc)
	if err != nil {
		return WebhookResponse{}, InboundResult{}, err
	}
	drv, err := s.driverForBinding(binding.ID, binding.Platform, creds)
	if err != nil {
		return WebhookResponse{}, InboundResult{}, err
	}
	dctx := s.buildDriverContext(binding, creds)

	res, err := drv.HandleInboundEvent(ctx, dctx, r, rawBody)
	if err != nil {
		return WebhookResponse{}, InboundResult{}, err
	}
	if res.RawResponse != nil {
		return WebhookResponse{OK: true}, res, nil
	}
	if res.PlainToken != "" {
		return WebhookResponse{
			OK:         true,
			PlainToken: res.PlainToken,
			Signature:  res.Signature,
		}, res, nil
	}
	if res.Challenge != "" {
		return WebhookResponse{
			OK:        true,
			Challenge: res.Challenge,
		}, res, nil
	}
	if res.CardAction != nil {
		card := *res.CardAction
		switch card.ActionKind {
		case CardActionApprovalApprove, CardActionApprovalReject, CardActionCompanionCancel:
			if err := s.applyGovernanceCardAction(ctx, binding, card); err != nil {
				return WebhookResponse{}, InboundResult{}, err
			}
			return WebhookResponse{
				OK:         true,
				ApprovalID: card.ApprovalID,
				ActionKind: string(card.ActionKind),
				Status:     "applied",
			}, res, nil
		default:
			wi, err := s.applyCardAction(ctx, binding, card)
			if err != nil {
				return WebhookResponse{}, InboundResult{}, err
			}
			return WebhookResponse{
				OK:                true,
				UpdatedWorkItemID: wi.ID,
				ActionKind:        string(CardActionWorkItemStatus),
				Status:            string(wi.Status),
			}, res, nil
		}
	}
	if res.Ignored || len(res.Events) == 0 {
		return WebhookResponse{
			OK:      true,
			Ignored: true,
			Reason:  res.Reason,
		}, res, nil
	}

	var lastMsgID string
	var allDedup = true
	for _, evt := range res.Events {
		msgID, dedup, err := s.ingestInbound(ctx, binding, evt)
		if err != nil {
			return WebhookResponse{}, InboundResult{}, err
		}
		if msgID == "" {
			continue
		}
		lastMsgID = msgID
		if !dedup {
			allDedup = false
		}
	}
	if lastMsgID == "" {
		return WebhookResponse{OK: true, Ignored: true, Reason: "unbound_external_channel"}, res, nil
	}
	return WebhookResponse{
		OK:           true,
		Deduplicated: allDedup,
		MessageID:    lastMsgID,
	}, res, nil
}

func (s *Service) applyCardAction(ctx context.Context, binding bindingRecord, card CardActionEvent) (protocol.WorkItemDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.WorkItemDto{}, err
	}
	wid := strings.TrimSpace(card.WorkItemID)
	if wid == "" || !card.Status.Valid() {
		return protocol.WorkItemDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "valid work_item_id and status are required", nil)
	}
	if card.ExternalChannelID != binding.ExternalChannelID || card.ExternalUserID == "" {
		return protocol.WorkItemDto{}, ErrConnectorExternalForbidden
	}
	userID, linked, err := s.GetUserLink(ctx, binding.ChannelID, binding.Platform, card.ExternalUserID)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	if !linked {
		return protocol.WorkItemDto{}, ErrConnectorExternalForbidden
	}
	updater := s.getWorkUpdater()
	if updater == nil {
		return protocol.WorkItemDto{}, errors.New("connectors: work service unavailable")
	}
	return updater.PatchWorkItem(ctx, binding.ChannelID, userID, wid, protocol.PatchWorkItemRequest{Status: &card.Status})
}

func (s *Service) applyGovernanceCardAction(ctx context.Context, binding bindingRecord, card CardActionEvent) error {
	if err := s.allowWrite(ctx); err != nil {
		return err
	}
	if card.ExternalChannelID != "" && card.ExternalChannelID != binding.ExternalChannelID {
		return ErrConnectorExternalForbidden
	}
	if strings.TrimSpace(card.ExternalUserID) == "" {
		return ErrConnectorExternalForbidden
	}
	userID, linked, err := s.GetUserLink(ctx, binding.ChannelID, binding.Platform, card.ExternalUserID)
	if err != nil || !linked {
		return ErrConnectorExternalForbidden
	}
	dispatcher := s.getCompanionDispatcher()
	if dispatcher == nil {
		return errors.New("connectors: companion dispatcher unavailable")
	}
	spaceID := firstNonEmpty(card.SpaceID, binding.ChannelID)
	switch card.ActionKind {
	case CardActionCompanionCancel:
		if strings.TrimSpace(card.DispatchID) == "" {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "dispatch_id is required", nil)
		}
		return dispatcher.CancelFromExternalIM(ctx, binding.ChannelID, spaceID, card.DispatchID, userID, card.Reason)
	case CardActionApprovalApprove:
		return dispatcher.DecideApprovalFromExternalIM(ctx, binding.ChannelID, spaceID, card.ApprovalKind, card.ApprovalID, "approve", userID, card.Reason)
	case CardActionApprovalReject:
		return dispatcher.DecideApprovalFromExternalIM(ctx, binding.ChannelID, spaceID, card.ApprovalKind, card.ApprovalID, "reject", userID, card.Reason)
	default:
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported card action kind", nil)
	}
}

func matchesGroup(binding bindingRecord, evt InboundEvent) bool {
	return binding.Platform == protocol.ConnectorPlatformWecom || (evt.ExternalChannelID != "" && evt.ExternalChannelID == binding.ExternalChannelID)
}

func (s *Service) ingestInbound(ctx context.Context, binding bindingRecord, evt InboundEvent) (string, bool, error) {
	if !matchesGroup(binding, evt) {
		return "", false, nil
	}
	if err := s.allowWrite(ctx); err != nil {
		return "", false, err
	}
	extMsgID := strings.TrimSpace(evt.ExternalMsgID)
	if extMsgID == "" {
		return "", false, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "external_msg_id is required", nil)
	}

	if existing, err := s.getMessageLink(ctx, binding.ID, extMsgID); err == nil {
		return existing.DenvMessageID, true, nil
	} else if !errors.Is(err, ErrNotFound) {
		return "", false, err
	}

	imBridge := s.getIM()
	if imBridge == nil {
		return "", false, errors.New("connectors: IMBridge not configured")
	}

	extUserID := strings.TrimSpace(evt.ExternalUserID)
	if extUserID == "" {
		extUserID = "unknown"
	}
	dispName := strings.TrimSpace(evt.ExternalDisplayName)
	if dispName == "" {
		dispName = extUserID
	}

	var senderKind protocol.MessageSenderKind
	var senderID string

	if boundUID, ok, err := s.GetUserLink(ctx, binding.ChannelID, binding.Platform, extUserID); err == nil && ok {
		if _, mErr := s.store.GetChannelMember(ctx, binding.ChannelID, boundUID); mErr == nil {
			senderKind = protocol.MessageSenderKindUser
			senderID = boundUID
		}
	}
	if senderKind == "" {
		senderKind = protocol.MessageSenderKindConnectorExternal
		senderID = "ext_" + string(binding.Platform) + "_" + extUserID
	}

	badge := platformBadge(binding.Platform)
	payloadJSON := map[string]json.RawMessage{}
	putJSON := func(k string, v any) {
		if raw, err := json.Marshal(v); err == nil {
			payloadJSON[k] = raw
		}
	}
	putJSON("platform", string(binding.Platform))
	putJSON("connector_id", binding.ID)
	putJSON("external_channel_id", binding.ExternalChannelID)
	putJSON("external_msg_id", extMsgID)
	putJSON("external_user_id", extUserID)
	putJSON("external_display_name", dispName)
	putJSON("platform_badge", badge)
	putJSON("display_badge", badge+" "+dispName)

	sum := sha256.Sum256([]byte(binding.ID + "\x00" + extMsgID))
	clientMsgID := "con_" + hex.EncodeToString(sum[:12])

	input := im.SendMessageInput{
		ClientMsgID: clientMsgID,
		Kind:        protocol.MessageKindText,
		BodyText:    evt.BodyText,
		PayloadJSON: payloadJSON,
		Mentions:    nil, // strictly forbid agent/user mentions for external/connector messages
		Attachments: nil, // strictly forbid attachment claims
	}

	msgDto, dedup, err := imBridge.SendMessage(ctx, binding.ChannelID, binding.ConversationID, senderID, senderKind, input)
	if err != nil {
		return "", false, err
	}
	if err := s.insertMessageLinkIdempotent(ctx, binding.ID, extMsgID, msgDto.ID, nil, s.clock()); err != nil {
		return "", false, err
	}
	// Controlled external IM -> Office Companion / Work routing:
	// ONLY for identity-linked Denv members (senderKind == User), never for unlinked external users.
	if !dedup && senderKind == protocol.MessageSenderKindUser {
		go s.routeLinkedMemberCommand(context.WithoutCancel(ctx), binding, senderID, dispName, msgDto)
	}
	return msgDto.ID, dedup, nil
}

func (s *Service) routeLinkedMemberCommand(ctx context.Context, binding bindingRecord, userID, displayName string, msg protocol.MessageDto) {
	text := strings.TrimSpace(msg.BodyText)
	if text == "" {
		return
	}
	creds, err := s.decryptCredsMap(binding.ChannelID, binding.CredentialsEnc)
	if err == nil && strings.EqualFold(strings.TrimSpace(creds["allow_companion_commands"]), "false") {
		return
	}
	if strings.HasPrefix(text, "/task ") {
		title := strings.TrimSpace(strings.TrimPrefix(text, "/task "))
		if title == "" {
			return
		}
		if creator := s.getWorkCreator(); creator != nil {
			wi, cErr := creator.CreateWorkItem(ctx, binding.ChannelID, userID, protocol.CreateWorkItemRequest{
				Title: title,
			})
			if cErr == nil {
				s.OnWorkItemChanged(ctx, wi, false, nil)
			}
		}
		return
	}
	if strings.HasPrefix(text, "/stop ") {
		dispatchID := strings.TrimSpace(strings.TrimPrefix(text, "/stop "))
		if dispatchID != "" {
			if dispatcher := s.getCompanionDispatcher(); dispatcher != nil {
				_ = dispatcher.CancelFromExternalIM(ctx, binding.ChannelID, binding.ChannelID, dispatchID, userID, "cancelled from external IM")
			}
		}
		return
	}
	if strings.HasPrefix(text, "@") {
		fields := strings.SplitN(strings.TrimPrefix(text, "@"), " ", 2)
		compQuery := strings.TrimSpace(fields[0])
		if compQuery == "" {
			return
		}
		if dispatcher := s.getCompanionDispatcher(); dispatcher != nil {
			_, _ = dispatcher.DispatchFromExternalIM(ctx, CompanionDispatchRequest{
				ChannelID:      binding.ChannelID,
				SpaceID:        binding.ChannelID,
				ConversationID: binding.ConversationID,
				CompanionQuery: compQuery,
				SenderUserID:   userID,
				SenderName:     displayName,
				MessageID:      msg.ID,
				Text:           text,
			})
		}
	}
}

// OnWorkItemChanged mirrors Denv Kanban/work-item updates to subscribed external IM bindings.
func (s *Service) OnWorkItemChanged(ctx context.Context, item protocol.WorkItemDto, _ bool, _ *string) {
	bindings, err := s.listBindingsRecordsByChannel(ctx, item.ChannelID)
	if err != nil || len(bindings) == 0 {
		return
	}
	deepLink := s.buildDeepLink(item.ChannelID, "", item.ID)
	outMsg := OutboundMessage{
		MessageID: "wi_" + item.ID,
		Kind:      protocol.MessageKindWorkCard,
		SenderID:  "denv_work",
		SenderName: "TinadecDenv",
		Title:     "Task: " + item.Title,
		BodyText:  "Status: " + string(item.Status) + " | Priority: " + string(item.Priority),
		DeepLink:  deepLink,
		Actions: []OutboundAction{
			{Label: "Mark In Progress", Style: "default", ActionKind: CardActionWorkItemStatus, WorkItemID: item.ID, Status: string(protocol.WorkItemStatusInProgress)},
			{Label: "Mark Done", Style: "primary", ActionKind: CardActionWorkItemStatus, WorkItemID: item.ID, Status: string(protocol.WorkItemStatusDone)},
		},
	}
	s.broadcastCardToBindings(ctx, bindings, outMsg, &item.ID)
}

// OnApprovalRequested mirrors Denv Work approval requests to subscribed external IM bindings.
func (s *Service) OnApprovalRequested(ctx context.Context, approval protocol.ApprovalRequestDto) {
	bindings, err := s.listBindingsRecordsByChannel(ctx, approval.ChannelID)
	if err != nil || len(bindings) == 0 {
		return
	}
	deepLink := s.buildDeepLink(approval.ChannelID, approval.ConversationID, approval.ID)
	outMsg := OutboundMessage{
		MessageID:  "apr_" + approval.ID,
		Kind:       protocol.MessageKindWorkCard,
		SenderID:   "denv_approval",
		SenderName: "TinadecDenv Approval",
		Title:      "Approval Required: " + approval.ToolName,
		BodyText:   "Tool: " + approval.ToolName + " | Risk: " + string(approval.RiskLevel),
		DeepLink:   deepLink,
		Actions: []OutboundAction{
			{Label: "Approve", Style: "primary", ActionKind: CardActionApprovalApprove, ApprovalKind: "work_approval", ApprovalID: approval.ID, SpaceID: approval.ChannelID},
			{Label: "Reject", Style: "danger", ActionKind: CardActionApprovalReject, ApprovalKind: "work_approval", ApprovalID: approval.ID, SpaceID: approval.ChannelID},
		},
	}
	s.broadcastCardToBindings(ctx, bindings, outMsg, nil)
}

// OnOfficeApprovalRequested mirrors Office inline diff approvals & interaction gates to external IM.
func (s *Service) OnOfficeApprovalRequested(ctx context.Context, evt OfficeApprovalNotification) {
	var bindings []bindingRecord
	var err error
	if evt.ConversationID != "" && evt.ChannelID != "" {
		bindings, err = s.listActiveBindingsForConversation(ctx, evt.ChannelID, evt.ConversationID)
	}
	if (err != nil || len(bindings) == 0) && evt.ChannelID != "" {
		bindings, err = s.listBindingsRecordsByChannel(ctx, evt.ChannelID)
	}
	if err != nil || len(bindings) == 0 {
		return
	}
	link := evt.DeepLink
	if link == "" {
		link = s.buildDeepLink(firstNonEmpty(evt.SpaceID, evt.ChannelID), evt.ConversationID, evt.ID)
	}
	outMsg := OutboundMessage{
		MessageID:  "obapr_" + evt.ID,
		Kind:       protocol.MessageKindWorkCard,
		SenderID:   "office_companion",
		SenderName: "TinadecOffice",
		Title:      evt.Title,
		BodyText:   firstNonEmpty(evt.Summary, evt.Title),
		DeepLink:   link,
		Actions: []OutboundAction{
			{Label: "Approve", Style: "primary", ActionKind: CardActionApprovalApprove, ApprovalKind: evt.Kind, ApprovalID: evt.ID, SpaceID: evt.SpaceID},
			{Label: "Reject", Style: "danger", ActionKind: CardActionApprovalReject, ApprovalKind: evt.Kind, ApprovalID: evt.ID, SpaceID: evt.SpaceID},
		},
	}
	s.broadcastCardToBindings(ctx, bindings, outMsg, nil)
}

func (s *Service) broadcastCardToBindings(ctx context.Context, bindings []bindingRecord, outMsg OutboundMessage, workItemID *string) {
	for _, b := range bindings {
		if !b.Enabled || b.SyncMode == protocol.ConnectorSyncModeInboundOnly {
			continue
		}
		creds, dErr := s.decryptCredsMap(b.ChannelID, b.CredentialsEnc)
		if dErr != nil {
			continue
		}
		drv, drvErr := s.driverForBinding(b.ID, b.Platform, creds)
		if drvErr != nil {
			continue
		}
		dctx := s.buildDriverContext(b, creds)
		extMsgID, sErr := drv.SendToExternal(ctx, dctx, outMsg)
		if sErr != nil || strings.TrimSpace(extMsgID) == "" {
			continue
		}
		_ = s.insertMessageLinkIdempotent(ctx, b.ID, extMsgID, outMsg.MessageID, workItemID, s.clock())
	}
}

func (s *Service) listBindingsRecordsByChannel(ctx context.Context, channelID string) ([]bindingRecord, error) {
	all, err := s.listAllEnabledBindings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]bindingRecord, 0)
	for _, b := range all {
		if b.ChannelID == channelID {
			out = append(out, b)
		}
	}
	return out, nil
}

// OnMessageCreated implements im.DomainHooks for outbound Denv -> External forwarding with strict echo suppression.
func (s *Service) OnMessageCreated(ctx context.Context, msg protocol.MessageDto) {
	if msg.RecalledAt != nil {
		return
	}
	if msg.SenderKind == protocol.MessageSenderKindConnectorExternal {
		return
	}
	switch msg.Kind {
	case protocol.MessageKindText, protocol.MessageKindAgentReport, protocol.MessageKindWorkCard:
	default:
		return
	}

	var originConnectorID string
	if raw, ok := msg.PayloadJSON["connector_id"]; ok {
		_ = json.Unmarshal(raw, &originConnectorID)
	}

	bindings, err := s.listActiveBindingsForConversation(ctx, msg.ChannelID, msg.ConversationID)
	if err != nil || len(bindings) == 0 {
		return
	}

	var workItemID *string
	if rawWI, ok := msg.PayloadJSON["work_item_id"]; ok {
		var wid string
		if json.Unmarshal(rawWI, &wid) == nil && wid != "" {
			workItemID = &wid
		}
	}

	senderName := msg.SenderID
	if msg.SenderKind == protocol.MessageSenderKindUser {
		if m, mErr := s.store.GetChannelMember(ctx, msg.ChannelID, msg.SenderID); mErr == nil && m.DisplayName != "" {
			senderName = m.DisplayName
		}
	}

	outMsg := OutboundMessage{
		MessageID:   msg.ID,
		Kind:        msg.Kind,
		SenderID:    msg.SenderID,
		SenderName:  senderName,
		BodyText:    msg.BodyText,
		DeepLink:    s.buildDeepLink(msg.ChannelID, msg.ConversationID, msg.ID),
		PayloadJSON: msg.PayloadJSON,
	}
	if msg.ThreadRootID != nil {
		outMsg.ThreadRootMsgID = *msg.ThreadRootID
	}
	if rawMeta, ok := msg.PayloadJSON["office_companion"]; ok && len(rawMeta) > 0 {
		var meta struct {
			CompanionName string `json:"companion_name"`
		}
		if json.Unmarshal(rawMeta, &meta) == nil && strings.TrimSpace(meta.CompanionName) != "" {
			outMsg.SenderName = meta.CompanionName
		}
	}

	for _, b := range bindings {
		if !b.Enabled || b.SyncMode == protocol.ConnectorSyncModeInboundOnly {
			continue
		}
		if originConnectorID != "" && b.ID == originConnectorID {
			continue
		}
		if linked, lErr := s.hasLinkByDenvMessage(ctx, b.ID, msg.ID); lErr != nil || linked {
			continue
		}
		creds, dErr := s.decryptCredsMap(b.ChannelID, b.CredentialsEnc)
		if dErr != nil {
			continue
		}
		drv, drvErr := s.driverForBinding(b.ID, b.Platform, creds)
		if drvErr != nil {
			continue
		}
		dctx := s.buildDriverContext(b, creds)
		extMsgID, sErr := drv.SendToExternal(ctx, dctx, outMsg)
		if sErr != nil {
			continue
		}
		if strings.TrimSpace(extMsgID) == "" {
			continue
		}
		_ = s.insertMessageLinkIdempotent(ctx, b.ID, extMsgID, msg.ID, workItemID, s.clock())
	}
}

// ServeListConnectors handles GET /api/v1/connectors after AuthenticateChannel.
func (s *Service) ServeListConnectors(w http.ResponseWriter, r *http.Request, channelID, actorID string) {
	if r.Method != http.MethodGet {
		writeConnectorError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	resp, err := s.ListConnectors(r.Context(), channelID, actorID)
	if err != nil {
		writeConnectorError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

// ServeUpsertConnector handles POST /api/v1/connectors/{platform} after RequireAdmin + RequireWriteGate.
func (s *Service) ServeUpsertConnector(w http.ResponseWriter, r *http.Request, channelID, actorID, platform string) {
	if r.Method != http.MethodPost {
		writeConnectorError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	var req protocol.UpsertConnectorRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeConnectorError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON body", err))
		return
	}
	plat := protocol.ConnectorPlatform(strings.ToLower(strings.TrimSpace(platform)))
	resp, err := s.UpsertConnector(r.Context(), channelID, actorID, plat, req)
	if err != nil {
		writeConnectorError(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

// ServeInboundWebhook handles GET/POST /api/v1/webhooks/connectors/{platform}/{bindingId}.
func (s *Service) ServeInboundWebhook(w http.ResponseWriter, r *http.Request, platform, bindingID string) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		plat := protocol.ConnectorPlatform(strings.ToLower(strings.TrimSpace(platform)))
		if _, ok := s.factories[plat]; !ok {
			writeConnectorError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported connector platform", nil))
			return
		}
		bid := strings.TrimSpace(bindingID)
		if bid == "" {
			writeConnectorError(w, r, ErrConnectorNotFound)
			return
		}
		binding, err := s.getBindingByID(r.Context(), bid)
		if err != nil {
			writeConnectorError(w, r, err)
			return
		}
		if binding.Platform != plat {
			writeConnectorError(w, r, ErrConnectorNotFound)
			return
		}
		s.ServeReverseWS(w, r, bid)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeConnectorError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil))
		return
	}
	var rawBody []byte
	if r.Method == http.MethodPost && r.Body != nil {
		var err error
		rawBody, err = io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeConnectorError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "failed to read webhook body", err))
			return
		}
	}
	resp, res, err := s.HandleWebhook(r.Context(), platform, bindingID, r, rawBody)
	if err != nil {
		writeConnectorError(w, r, err)
		return
	}
	if res.RawResponse != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(res.RawResponse)
		return
	}
	writeJSONResponse(w, http.StatusOK, resp)
}

// ServeReverseWS handles OneBot v11 Reverse WebSocket upgrade requests.
func (s *Service) ServeReverseWS(w http.ResponseWriter, r *http.Request, bindingID string) {
	bid := strings.TrimSpace(bindingID)
	if bid == "" {
		writeConnectorError(w, r, ErrConnectorNotFound)
		return
	}
	binding, err := s.getBindingByID(r.Context(), bid)
	if err != nil {
		writeConnectorError(w, r, err)
		return
	}
	if !binding.Enabled {
		writeConnectorError(w, r, ErrConnectorDisabled)
		return
	}
	if binding.SyncMode == protocol.ConnectorSyncModeOutboundOnly {
		writeConnectorError(w, r, ErrConnectorInboundDisabled)
		return
	}
	creds, err := s.decryptCredsMap(binding.ChannelID, binding.CredentialsEnc)
	if err != nil {
		writeConnectorError(w, r, err)
		return
	}
	drv, err := s.driverForBinding(binding.ID, binding.Platform, creds)
	if err != nil {
		writeConnectorError(w, r, err)
		return
	}
	rws, ok := drv.(ReverseWSDriver)
	if !ok {
		writeConnectorError(w, r, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "platform does not support reverse WebSocket", nil))
		return
	}
	dctx := s.buildDriverContext(binding, creds)
	if err := rws.HandleReverseWS(w, r, dctx); err != nil {
		writeConnectorError(w, r, err)
	}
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

func writeConnectorError(w http.ResponseWriter, r *http.Request, err error) {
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
		ce := newError(http.StatusInternalServerError, "internal_error", "internal server error", err)
		pd = ce.ToProblemDetails(reqID)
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
