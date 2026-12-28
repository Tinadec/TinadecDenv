package im

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/blobstore"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

var mentionHandleRegex = regexp.MustCompile(`@([a-zA-Z0-9_.-]{2,32})`)
var clientMsgIDRegex = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

// ServiceConfig configures Channel IM Service.
type ServiceConfig struct {
	Store        store.Store
	Gate         license.LicenseGate
	DataDir      string
	BlobStore    *blobstore.Manager
	Hooks        DomainHooks
	Broadcaster  Broadcaster
	AgentTrigger AgentTrigger
	Clock        func() int64
	// Optional policy resolver for denv-official multi-channel mode (when Gate is nil).
	ChannelPolicyResolver func(ctx context.Context, channelID string) (protocol.EffectivePolicy, error)
}

// Service implements Channel Setup/Metadata, Invites/Join, Conversations/Messages/Threads,
// Full-text Search, Chunked SHA-256 Attachments, and LoopGuard integration.
type Service struct {
	store        store.Store
	gate         license.LicenseGate
	eval         *perm.Evaluator
	policySvc    *perm.Service
	loopGuard    *LoopGuard
	dataDir      string
	wiringMu     sync.RWMutex
	blobStore    *blobstore.Manager
	unfurler     *Unfurler
	hooks        DomainHooks
	msgObservers []func(context.Context, protocol.MessageDto)
	companions   CompanionRouter
	dispatchWake chan struct{}
	broadcaster  Broadcaster
	readAckSync  ReadAckSyncBroadcaster
	agentTrigger AgentTrigger
	clock        func() int64
	policyFn     func(ctx context.Context, channelID string) (protocol.EffectivePolicy, error)

	autoAgentsMu sync.RWMutex
	autoAgents   map[string][]string

	uploadsMu   sync.RWMutex
	uploadScope map[string]uploadScopeMeta
	uploadLocks map[string]*sync.Mutex
}

type uploadScopeMeta struct {
	ScopeKind protocol.AttachmentScopeKind
	ScopeID   string
}

func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.Store == nil {
		return nil, errors.New("im: Service requires non-nil Store")
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	hooks := cfg.Hooks
	if hooks == nil {
		hooks = NoopDomainHooks{}
	}
	dataDir := strings.TrimSpace(cfg.DataDir)
	if dataDir == "" {
		dataDir = filepath.Join(".", "data")
	}
	return &Service{
		store:        cfg.Store,
		gate:         cfg.Gate,
		eval:         perm.NewEvaluator(cfg.Store, cfg.Store, cfg.Store),
		loopGuard:    NewLoopGuard(cfg.Store, cfg.Store),
		dataDir:      dataDir,
		blobStore:    cfg.BlobStore,
		unfurler:     NewUnfurler(UnfurlConfig{CacheDir: filepath.Join(dataDir, "unfurl-cache"), Clock: cfg.Clock}),
		hooks:        hooks,
		broadcaster:  cfg.Broadcaster,
		agentTrigger: cfg.AgentTrigger,
		clock:        cfg.Clock,
		policyFn:     cfg.ChannelPolicyResolver,
		autoAgents:   make(map[string][]string),
		uploadScope:  make(map[string]uploadScopeMeta),
		uploadLocks:  make(map[string]*sync.Mutex),
	}, nil
}

func (s *Service) SetHooks(h DomainHooks) {
	if h == nil {
		h = NoopDomainHooks{}
	}
	s.wiringMu.Lock()
	s.hooks = h
	s.wiringMu.Unlock()
}

// NotifyMessageCreated forwards externally persisted IM messages (e.g. OfficeBridge companion
// replies or bridged messages) to registered DomainHooks (notify, connectors) and observers.
func (s *Service) NotifyMessageCreated(ctx context.Context, msg protocol.MessageDto) {
	if hooks := s.getHooks(); hooks != nil {
		hooks.OnMessageCreated(ctx, msg)
	}
	s.wiringMu.RLock()
	observers := append([]func(context.Context, protocol.MessageDto){}, s.msgObservers...)
	s.wiringMu.RUnlock()
	if len(observers) > 0 {
		msgCopy := msg
		for _, obs := range observers {
			fn := obs
			go fn(context.WithoutCancel(ctx), msgCopy)
		}
	}
}

// WakeDispatches wakes the background dispatch worker immediately (e.g. when an Office node reconnects).
func (s *Service) WakeDispatches() {
	s.wiringMu.RLock()
	wake := s.dispatchWake
	s.wiringMu.RUnlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Service) AddMessageObserver(fn func(context.Context, protocol.MessageDto)) {
	if fn == nil {
		return
	}
	s.wiringMu.Lock()
	s.msgObservers = append(s.msgObservers, fn)
	s.wiringMu.Unlock()
}

func (s *Service) SetCompanionRouter(router CompanionRouter) {
	s.wiringMu.Lock()
	s.companions = router
	s.wiringMu.Unlock()
}

func (s *Service) SetBroadcaster(b Broadcaster) {
	s.wiringMu.Lock()
	s.broadcaster = b
	s.wiringMu.Unlock()
}

func (s *Service) SetAgentTrigger(t AgentTrigger) {
	s.wiringMu.Lock()
	s.agentTrigger = t
	s.wiringMu.Unlock()
}

func (s *Service) SetBlobStore(m *blobstore.Manager) {
	s.wiringMu.Lock()
	s.blobStore = m
	s.wiringMu.Unlock()
}

func (s *Service) SetReadAckSyncBroadcaster(b ReadAckSyncBroadcaster) {
	s.wiringMu.Lock()
	s.readAckSync = b
	s.wiringMu.Unlock()
}

func (s *Service) SetUnfurler(u *Unfurler) {
	if u == nil {
		return
	}
	s.wiringMu.Lock()
	s.unfurler = u
	s.wiringMu.Unlock()
}

func (s *Service) Unfurler() *Unfurler {
	s.wiringMu.RLock()
	u := s.unfurler
	s.wiringMu.RUnlock()
	return u
}

func (s *Service) IsLinkUnfurlEnabled(ctx context.Context) (bool, int64) {
	raw, err := s.store.GetInstanceKV(ctx, kvKeyLinkUnfurlEnabled)
	if err != nil {
		return true, 0
	}
	var doc struct {
		Enabled   bool  `json:"enabled"`
		UpdatedAt int64 `json:"updated_at"`
	}
	if json.Unmarshal([]byte(raw), &doc) == nil {
		return doc.Enabled, doc.UpdatedAt
	}
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "false" || lower == "0" || lower == "off" {
		return false, 0
	}
	return true, 0
}

func (s *Service) SetLinkUnfurlEnabled(ctx context.Context, enabled bool) (bool, int64, error) {
	nowMs := s.clock()
	raw, _ := json.Marshal(map[string]any{
		"enabled":    enabled,
		"updated_at": nowMs,
	})
	if err := s.store.SetInstanceKV(ctx, kvKeyLinkUnfurlEnabled, string(raw), nowMs); err != nil {
		return false, 0, err
	}
	return enabled, nowMs, nil
}

func (s *Service) UnfurlLink(ctx context.Context, rawURL string) (LinkPreviewDto, error) {
	if enabled, _ := s.IsLinkUnfurlEnabled(ctx); !enabled {
		return LinkPreviewDto{}, ErrUnfurlDisabled
	}
	u := s.Unfurler()
	if u == nil {
		return LinkPreviewDto{}, ErrUnfurlDisabled
	}
	return u.Unfurl(ctx, rawURL)
}

func (s *Service) getReadAckSyncBroadcaster() ReadAckSyncBroadcaster {
	s.wiringMu.RLock()
	b := s.readAckSync
	s.wiringMu.RUnlock()
	return b
}

func (s *Service) getBlobStore() *blobstore.Manager {
	s.wiringMu.RLock()
	m := s.blobStore
	s.wiringMu.RUnlock()
	return m
}

func (s *Service) getHooks() DomainHooks {
	s.wiringMu.RLock()
	h := s.hooks
	s.wiringMu.RUnlock()
	return h
}

func (s *Service) getBroadcaster() Broadcaster {
	s.wiringMu.RLock()
	b := s.broadcaster
	s.wiringMu.RUnlock()
	return b
}

func (s *Service) getAgentTrigger() AgentTrigger {
	s.wiringMu.RLock()
	t := s.agentTrigger
	s.wiringMu.RUnlock()
	return t
}

func (s *Service) lockUpload(uploadID string) func() {
	s.uploadsMu.Lock()
	mu, ok := s.uploadLocks[uploadID]
	if !ok {
		mu = &sync.Mutex{}
		s.uploadLocks[uploadID] = mu
	}
	s.uploadsMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func (s *Service) LoopGuard() *LoopGuard {
	return s.loopGuard
}

func (s *Service) Evaluator() *perm.Evaluator {
	return s.eval
}

func (s *Service) allowWrite(ctx context.Context) error {
	if s.gate == nil {
		return nil
	}
	if err := s.gate.AllowWrite(ctx); err != nil {
		return mapLicenseOrPermErr(err)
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
				return "", ErrNotActivated
			}
			return "", err
		}
		return ch.ID, nil
	}
	return "", ErrChannelNotFound
}

func (s *Service) effectivePolicyForChannel(ctx context.Context, channelID string) (protocol.EffectivePolicy, error) {
	if s.gate != nil {
		pol, err := s.gate.EffectivePolicy(ctx)
		if err != nil {
			return protocol.EffectivePolicy{}, mapLicenseOrPermErr(err)
		}
		return pol, nil
	}
	if s.policyFn != nil {
		return s.policyFn(ctx, channelID)
	}
	if s.store.Mode() == protocol.HostModeOfficialCloud {
		reg, err := s.store.GetRegisteredChannel(ctx, channelID)
		if err == nil {
			curMembers, _ := s.store.CountChannelMembers(ctx, channelID)
			curWorkers, _ := s.store.CountWorkerDevices(ctx, channelID)
			return protocol.EffectivePolicy{
				ChannelID:        channelID,
				State:            protocol.LicenseStateActive,
				Source:           protocol.LicenseSourceOfficialQuotaToken,
				PlanTier:         reg.PlanTier,
				SingletonLock:    false,
				MaxMembers:       reg.MaxMembers,
				MaxWorkerDevices: reg.MaxWorkerDevices,
				CurrentMembers:   curMembers,
				CurrentWorkers:   curWorkers,
				RelayEnabled:     reg.RelayEnabled,
				AllowLocalAuth:   reg.AllowLocalAuth,
				ExpiresAt:        reg.LicenseExpiresAt,
			}, nil
		}
	}
	curMembers, _ := s.store.CountChannelMembers(ctx, channelID)
	curWorkers, _ := s.store.CountWorkerDevices(ctx, channelID)
	return protocol.EffectivePolicy{
		ChannelID:        channelID,
		State:            protocol.LicenseStateActive,
		Source:           protocol.LicenseSourceFreeDefault,
		PlanTier:         protocol.PlanTierFree,
		SingletonLock:    s.store.Mode() == protocol.HostModeSelfhost,
		MaxMembers:       license.DefaultFreeMaxMembers,
		MaxWorkerDevices: license.DefaultFreeMaxWorkerDevices,
		CurrentMembers:   curMembers,
		CurrentWorkers:   curWorkers,
	}, nil
}

// --- Setup & Channel Metadata ---

func (s *Service) GetSetupStatus(ctx context.Context) (protocol.SetupStatusResponse, error) {
	if s.gate == nil {
		return protocol.SetupStatusResponse{
			Initialized: true,
			HostMode:    s.store.Mode(),
		}, nil
	}
	resp, err := s.gate.SetupStatus(ctx)
	if err != nil {
		return protocol.SetupStatusResponse{}, mapLicenseOrPermErr(err)
	}
	return resp, nil
}

func (s *Service) ActivateChannel(ctx context.Context, ownerUserID string, req protocol.SetupActivateRequest) (protocol.SetupActivateResponse, error) {
	if s.gate == nil {
		return protocol.SetupActivateResponse{}, ErrSingletonLocked
	}
	resp, err := s.gate.SetupActivate(ctx, ownerUserID, req)
	if err != nil {
		return protocol.SetupActivateResponse{}, mapLicenseOrPermErr(err)
	}
	return resp, nil
}

func (s *Service) ActivateChannelFromJSON(ctx context.Context, ownerUserID string, rawReqJSON []byte) (protocol.SetupActivateResponse, error) {
	if s.gate == nil {
		return protocol.SetupActivateResponse{}, ErrSingletonLocked
	}
	if gateImpl, ok := s.gate.(*license.Gate); ok {
		resp, err := gateImpl.SetupActivateFromJSON(ctx, ownerUserID, rawReqJSON)
		if err != nil {
			return protocol.SetupActivateResponse{}, mapLicenseOrPermErr(err)
		}
		return resp, nil
	}
	var req protocol.SetupActivateRequest
	if err := json.Unmarshal(rawReqJSON, &req); err != nil {
		return protocol.SetupActivateResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid setup activate JSON", err)
	}
	return s.ActivateChannel(ctx, ownerUserID, req)
}

func (s *Service) ImportLicenseBytes(ctx context.Context, rawJSON []byte) (protocol.ImportLicenseResponse, error) {
	if s.gate == nil {
		return protocol.ImportLicenseResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "offline license import is only supported on selfhost", nil)
	}
	resp, err := s.gate.ImportOfflineLicenseBytes(ctx, rawJSON)
	if err != nil {
		return protocol.ImportLicenseResponse{}, mapLicenseOrPermErr(err)
	}
	return resp, nil
}

func (s *Service) HeartbeatSync(ctx context.Context) (protocol.EffectivePolicy, error) {
	if s.gate == nil {
		return protocol.EffectivePolicy{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "heartbeat sync is only supported on selfhost", nil)
	}
	pol, err := s.gate.HeartbeatSync(ctx)
	if err != nil {
		return protocol.EffectivePolicy{}, mapLicenseOrPermErr(err)
	}
	return pol, nil
}

func (s *Service) CreateChannelRejectedOnSelfhost(ctx context.Context) error {
	if s.store.Mode() == protocol.HostModeSelfhost {
		return ErrSingletonLocked
	}
	return nil
}

func (s *Service) GetChannel(ctx context.Context, channelID string) (protocol.ChannelGetResponse, error) {
	if s.store.Mode() == protocol.HostModeSelfhost {
		ch, err := s.store.GetSingletonChannel(ctx)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.ChannelGetResponse{}, ErrNotActivated
			}
			return protocol.ChannelGetResponse{}, err
		}
		if channelID != "" && ch.ID != channelID {
			return protocol.ChannelGetResponse{}, ErrChannelNotFound
		}
		pol, err := s.effectivePolicyForChannel(ctx, ch.ID)
		if err != nil {
			return protocol.ChannelGetResponse{}, err
		}
		return protocol.ChannelGetResponse{
			Channel: ch.ToDto(),
			Policy:  pol,
		}, nil
	}

	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ChannelGetResponse{}, err
	}
	ch, err := s.store.GetChannel(ctx, cid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ChannelGetResponse{}, ErrChannelNotFound
		}
		return protocol.ChannelGetResponse{}, err
	}
	pol, err := s.effectivePolicyForChannel(ctx, cid)
	if err != nil {
		return protocol.ChannelGetResponse{}, err
	}
	return protocol.ChannelGetResponse{
		Channel: ch.ToDto(),
		Policy:  pol,
	}, nil
}

func (s *Service) PatchChannel(ctx context.Context, channelID, actorID string, req protocol.ChannelPatchRequest) (protocol.ChannelPatchResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ChannelPatchResponse{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ChannelPatchResponse{}, err
	}
	canManage, err := s.eval.CanManageChannel(ctx, cid, actorID)
	if err != nil {
		return protocol.ChannelPatchResponse{}, err
	}
	if !canManage {
		return protocol.ChannelPatchResponse{}, ErrForbidden
	}
	var patch store.ChannelPatch
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			return protocol.ChannelPatchResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel name cannot be empty", nil)
		}
		patch.Name = &name
	}
	if req.Description != nil {
		desc := *req.Description
		patch.Description = &desc
	}
	if req.AvatarURL != nil {
		ava := strings.TrimSpace(*req.AvatarURL)
		patch.AvatarURL = &ava
	}
	if req.DefaultChatStyle != nil {
		if !req.DefaultChatStyle.Valid() {
			return protocol.ChannelPatchResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid default_chat_style", nil)
		}
		patch.DefaultChatStyle = req.DefaultChatStyle
	}
	updated, err := s.store.UpdateChannel(ctx, cid, patch, s.clock())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ChannelPatchResponse{}, ErrChannelNotFound
		}
		return protocol.ChannelPatchResponse{}, err
	}
	return protocol.ChannelPatchResponse{Channel: updated.ToDto()}, nil
}

// --- Invites & Join ---

func (s *Service) CreateInvite(ctx context.Context, channelID, actorID string, req protocol.CreateInviteRequest) (protocol.InviteResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.InviteResponse{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.InviteResponse{}, err
	}
	canManage, err := s.eval.CanManageChannel(ctx, cid, actorID)
	if err != nil {
		return protocol.InviteResponse{}, err
	}
	if !canManage {
		return protocol.InviteResponse{}, ErrForbidden
	}
	if !req.BaseRole.Valid() {
		return protocol.InviteResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid invite base_role", nil)
	}
	if req.MaxUses != nil && *req.MaxUses <= 0 {
		return protocol.InviteResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "max_uses must be positive", nil)
	}
	if req.ExpiresInSec != nil && *req.ExpiresInSec <= 0 {
		return protocol.InviteResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "expires_in_sec must be positive", nil)
	}

	nowMs := s.clock()
	var expiresAt *int64
	if req.ExpiresInSec != nil {
		exp := nowMs + (*req.ExpiresInSec * 1000)
		expiresAt = &exp
	}
	code, err := randomPrefixedHex("inv_", 8)
	if err != nil {
		return protocol.InviteResponse{}, err
	}

	rec := store.ChannelInviteRecord{
		ID:                     protocol.NewID(protocol.IdPrefixInvite),
		ChannelID:              cid,
		Code:                   code,
		BaseRole:               req.BaseRole,
		MaxUses:                req.MaxUses,
		UsesCount:              0,
		ExpiresAt:              expiresAt,
		VisibleConversationIDs: store.NormalizeStringsSet(req.VisibleConversationIds),
		VisibleWorkItemIDs:     store.NormalizeStringsSet(req.VisibleWorkItemIds),
		CreatedBy:              actorID,
		CreatedAt:              nowMs,
	}
	saved, err := s.store.CreateInvite(ctx, rec)
	if errors.Is(err, store.ErrConversationMemberDenied) {
		return protocol.InviteResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invite requires active groups or announcements in this channel", nil)
	}
	if err != nil {
		return protocol.InviteResponse{}, err
	}
	return protocol.InviteResponse{
		InviteID:   saved.ID,
		InviteCode: saved.Code,
		InviteURL:  "/invite/" + saved.Code,
		BaseRole:   saved.BaseRole,
		ExpiresAt:  saved.ExpiresAt,
	}, nil
}

func (s *Service) JoinChannel(ctx context.Context, channelID string, principal auth.Principal, req protocol.JoinChannelRequest) (protocol.JoinChannelResponse, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.JoinChannelResponse{}, err
	}
	if strings.TrimSpace(principal.UserID) == "" {
		return protocol.JoinChannelResponse{}, ErrUnauthorized
	}
	inviteCode := strings.TrimSpace(req.InviteCode)
	if inviteCode == "" {
		return protocol.JoinChannelResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invite_code is required", nil)
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.JoinChannelResponse{}, err
	}

	pol, err := s.effectivePolicyForChannel(ctx, cid)
	if err != nil {
		return protocol.JoinChannelResponse{}, err
	}
	maxMembers := pol.MaxMembers

	handle := strings.TrimSpace(principal.Handle)
	if req.Handle != nil && strings.TrimSpace(*req.Handle) != "" {
		handle = strings.TrimSpace(*req.Handle)
	}
	if handle == "" {
		handle = principal.UserID
	}
	displayName := strings.TrimSpace(principal.DisplayName)
	if req.DisplayName != nil && strings.TrimSpace(*req.DisplayName) != "" {
		displayName = strings.TrimSpace(*req.DisplayName)
	}
	if displayName == "" {
		displayName = handle
	}
	avatarURL := strings.TrimSpace(principal.AvatarURL)
	if req.AvatarURL != nil {
		avatarURL = strings.TrimSpace(*req.AvatarURL)
	}

	nowMs := s.clock()
	member, ch, err := s.store.JoinChannelWithQuotaCheck(ctx, cid, inviteCode, store.ChannelMemberRecord{
		ChannelID:   cid,
		UserID:      principal.UserID,
		Handle:      handle,
		DisplayName: displayName,
		AvatarURL:   avatarURL,
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, maxMembers, nowMs)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrConversationMemberDenied):
			return protocol.JoinChannelResponse{}, ErrInvalidInvite
		case errors.Is(err, store.ErrInviteExpired):
			return protocol.JoinChannelResponse{}, ErrInviteExpired
		case errors.Is(err, store.ErrMemberQuotaExceeded):
			return protocol.JoinChannelResponse{}, ErrMemberQuotaExceeded
		default:
			return protocol.JoinChannelResponse{}, err
		}
	}
	return protocol.JoinChannelResponse{
		Member:  member.ToDto(),
		Channel: ch.ToDto(),
	}, nil
}

// --- Conversations ---

func (s *Service) ListConversations(ctx context.Context, channelID, actorID string) (protocol.ConversationsListResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ConversationsListResponse{}, err
	}
	member, err := s.store.GetChannelMember(ctx, cid, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ConversationsListResponse{}, ErrForbidden
		}
		return protocol.ConversationsListResponse{}, err
	}
	all, err := s.store.ListConversations(ctx, cid, actorID)
	if err != nil {
		return protocol.ConversationsListResponse{}, err
	}
	visible, err := s.eval.FilterVisibleConversationsForMember(ctx, cid, member, all)
	if err != nil {
		return protocol.ConversationsListResponse{}, err
	}
	return protocol.ConversationsListResponse{Items: nonNilSlice(visible)}, nil
}

func (s *Service) CreateConversation(ctx context.Context, channelID, actorID string, req protocol.CreateConversationRequest) (protocol.ConversationDto, error) {
	return s.CreateConversationWithMetadata(ctx, channelID, actorID, req, store.ConversationMetadata{})
}

func (s *Service) CreateConversationWithMetadata(ctx context.Context, channelID, actorID string, req protocol.CreateConversationRequest, meta store.ConversationMetadata) (protocol.ConversationDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ConversationDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	canCreate, err := s.eval.CanCreateConversation(ctx, cid, actorID)
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	if !canCreate {
		return protocol.ConversationDto{}, ErrForbidden
	}
	if !req.Kind.Valid() {
		return protocol.ConversationDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid conversation kind", nil)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return protocol.ConversationDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "conversation title is required", nil)
	}
	direct := req.Kind == protocol.ConversationKindMemberDM || req.Kind == protocol.ConversationKindAgentDM
	vis := protocol.ConversationVisibilityMembers
	if direct {
		vis = protocol.ConversationVisibilityPrivate
	}
	if req.Visibility != nil {
		if !req.Visibility.Valid() {
			return protocol.ConversationDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid visibility", nil)
		}
		vis = *req.Visibility
	}

	autoAgentIDs := store.NormalizeStringsSet(req.AutonomousAgentIds)
	for _, agentID := range autoAgentIDs {
		if _, err := s.store.GetAgentProfile(ctx, cid, agentID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.ConversationDto{}, ErrAgentNotFound
			}
			return protocol.ConversationDto{}, err
		}
	}

	nowMs := s.clock()
	convID := protocol.NewID(protocol.IdPrefixConversation)
	avatarURL := ""
	if req.AvatarURL != nil {
		avatarURL = strings.TrimSpace(*req.AvatarURL)
	}

	// The actor always keeps ownership, even if selected through multiple aliases.
	owner := protocol.PrincipalRef{Kind: protocol.PrincipalKindUser, ID: actorID}
	seen := map[protocol.PrincipalRef]bool{owner: true}
	members := make([]store.ConversationMemberRecord, 1, len(req.MemberRefs)+1)
	members[0] = store.ConversationMemberRecord{
		ConversationID: convID, MemberKind: owner.Kind, MemberID: actorID, Role: "owner", JoinedAt: nowMs,
	}
	for _, ref := range req.MemberRefs {
		ref.ID = strings.TrimSpace(ref.ID)
		if (!ref.Kind.Valid() && ref.Kind != store.ConversationCompanion) || ref.ID == "" {
			return protocol.ConversationDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid member_ref", nil)
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		role := "member"
		if ref.Kind == store.ConversationCompanion {
			role = "companion"
		}
		members = append(members, store.ConversationMemberRecord{
			ConversationID: convID, MemberKind: ref.Kind, MemberID: ref.ID, Role: role, JoinedAt: nowMs,
		})
	}

	if direct {
		if vis != protocol.ConversationVisibilityPrivate || len(members) != 2 {
			return protocol.ConversationDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "direct messages require one private recipient", nil)
		}
		recipient := members[1].MemberKind
		if (req.Kind == protocol.ConversationKindMemberDM && recipient != protocol.PrincipalKindUser) ||
			(req.Kind == protocol.ConversationKindAgentDM && recipient != protocol.PrincipalKindAgent && recipient != store.ConversationCompanion) {
			return protocol.ConversationDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "incorrect direct message recipient type", nil)
		}
	}

	dto, err := s.store.CreateConversation(ctx, store.ConversationRecord{
		ConversationMetadata: meta,
		SeedChannelMembers:   vis == protocol.ConversationVisibilityMembers,
		ID:                   convID,
		ChannelID:            cid,
		Kind:                 req.Kind,
		Title:                title,
		AvatarURL:            avatarURL,
		Visibility:           vis,
		AutonomousAgentIDs:   autoAgentIDs,
		CreatedBy:            actorID,
		CreatedAt:            nowMs,
		UpdatedAt:            nowMs,
	}, members)
	if errors.Is(err, store.ErrConversationMemberDenied) {
		return protocol.ConversationDto{}, ErrForbidden
	}
	if err != nil {
		return protocol.ConversationDto{}, err
	}

	// G1 cache population
	s.setCachedAutonomousAgentIDs(convID, autoAgentIDs)
	return dto, nil
}

func (s *Service) GetConversation(ctx context.Context, channelID, convID, userID string) (protocol.ConversationDto, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	conv, err := s.store.GetConversation(ctx, cid, convID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ConversationDto{}, ErrConversationNotFound
		}
		return protocol.ConversationDto{}, err
	}
	return conv, nil
}

func (s *Service) CanReadConversation(ctx context.Context, channelID, userID string, conv protocol.ConversationDto) (bool, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return false, err
	}
	return s.eval.CanReadConversation(ctx, cid, userID, conv)
}

func (s *Service) GetMessageByID(ctx context.Context, channelID, msgID string) (protocol.MessageDto, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.MessageDto{}, err
	}
	msg, err := s.store.GetMessageByID(ctx, cid, msgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrMessageNotFound
		}
		return protocol.MessageDto{}, err
	}
	if msg.RecalledAt == nil {
		msg.Dispatches, err = s.store.Dispatches().List(ctx, cid, msg.ID)
	}
	return msg, err
}

func (s *Service) setCachedAutonomousAgentIDs(convID string, agentIDs []string) {
	cp := make([]string, len(agentIDs))
	copy(cp, agentIDs)
	s.autoAgentsMu.Lock()
	s.autoAgents[convID] = cp
	s.autoAgentsMu.Unlock()
}

// getAutonomousAgentIDs implements G1: reads in-memory cache first, falling back to
// DB() / Pool() query on cache miss (e.g., after server restart).
func (s *Service) getAutonomousAgentIDs(ctx context.Context, convID string) ([]string, error) {
	s.autoAgentsMu.RLock()
	cached, ok := s.autoAgents[convID]
	s.autoAgentsMu.RUnlock()
	if ok {
		out := make([]string, len(cached))
		copy(out, cached)
		return out, nil
	}

	var rawJSON string
	var queried bool
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		queried = true
		err := sq.DB().QueryRowContext(ctx, `SELECT autonomous_agent_ids_json FROM conversations WHERE id = ?`, convID).Scan(&rawJSON)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		queried = true
		err := pg.Pool().QueryRow(ctx, `SELECT autonomous_agent_ids_json FROM conversations WHERE id = $1`, convID).Scan(&rawJSON)
		if err != nil && !strings.Contains(err.Error(), "no rows") {
			return nil, err
		}
	}

	var ids []string
	if queried && strings.TrimSpace(rawJSON) != "" {
		if err := json.Unmarshal([]byte(rawJSON), &ids); err != nil {
			ids = nil
		}
	}
	ids = store.NormalizeStringsSet(ids)
	s.setCachedAutonomousAgentIDs(convID, ids)
	return ids, nil
}

// --- Messages, Edit, Recall, Reactions, ReadAck, Thread ---

func (s *Service) ListMessages(ctx context.Context, channelID, actorID, convID string, afterSeq, beforeSeq *int64, limit int) (protocol.MessagesPageResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	if afterSeq != nil && *afterSeq < 0 {
		return protocol.MessagesPageResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "after_seq must be >= 0", nil)
	}
	if beforeSeq != nil && *beforeSeq < 0 {
		return protocol.MessagesPageResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "before_seq must be >= 0", nil)
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	conv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessagesPageResponse{}, ErrConversationNotFound
		}
		return protocol.MessagesPageResponse{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	if !canRead {
		return protocol.MessagesPageResponse{}, ErrForbidden
	}
	if err := s.enforceIMReadPolicy(ctx, cid, actorID, conv); err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	page, err := s.store.ListMessages(ctx, cid, convID, afterSeq, beforeSeq, limit)
	if err == nil {
		err = s.attachMessageDetails(ctx, cid, page.Items)
	}
	return page, err
}

func (s *Service) ListMessagesAroundSeq(ctx context.Context, channelID, actorID, convID string, aroundSeq int64, limit int) (protocol.MessagesPageResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	if aroundSeq <= 0 {
		return protocol.MessagesPageResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "around_seq must be > 0", nil)
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}
	conv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessagesPageResponse{}, ErrConversationNotFound
		}
		return protocol.MessagesPageResponse{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	if !canRead {
		return protocol.MessagesPageResponse{}, ErrForbidden
	}
	if err := s.enforceIMReadPolicy(ctx, cid, actorID, conv); err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	page, err := s.store.ListMessagesAroundSeq(ctx, cid, convID, aroundSeq, limit)
	if err == nil {
		err = s.attachMessageDetails(ctx, cid, page.Items)
	}
	return page, err
}

// SendMessageInput represents REST POST /conversations/{id}/messages and WS im.send payloads.
type SendMessageInput struct {
	ClientMsgID        string                       `json:"client_msg_id"`
	ThreadRootID       *string                      `json:"thread_root_id,omitempty"`
	ReplyToID          *string                      `json:"reply_to_id,omitempty"`
	Kind               protocol.MessageKind         `json:"kind,omitempty"`
	BodyText           string                       `json:"body_text"`
	PayloadJSON        map[string]json.RawMessage   `json:"payload_json,omitempty"`
	Mentions           []protocol.MessageMentionDto `json:"mentions,omitempty"`
	Attachments        []string                     `json:"attachments,omitempty"`
	RequireClientMsgID bool                         `json:"-"`
	interactive        bool
}

// SystemMessageParams allows work.Service to post work_card / approval_card / agent_report messages.
type SystemMessageParams struct {
	ChannelID    string
	Conversation string
	SenderKind   protocol.MessageSenderKind
	SenderID     string
	ClientMsgID  string
	ThreadRootID *string
	ReplyToID    *string
	Kind         protocol.MessageKind
	BodyText     string
	PayloadJSON  map[string]json.RawMessage
}

func (s *Service) PostSystemOrAgentMessage(ctx context.Context, params SystemMessageParams) (protocol.MessageDto, error) {
	dto, _, err := s.SendMessage(ctx, params.ChannelID, params.Conversation, params.SenderID, params.SenderKind, SendMessageInput{
		ClientMsgID:  params.ClientMsgID,
		ThreadRootID: params.ThreadRootID,
		ReplyToID:    params.ReplyToID,
		Kind:         params.Kind,
		BodyText:     params.BodyText,
		PayloadJSON:  params.PayloadJSON,
	})
	return dto, err
}

func (s *Service) CheckDelegation(ctx context.Context, channelID string, agent protocol.AgentProfileDto, parentExecutionID *string) error {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return err
	}
	return s.loopGuard.CheckDelegation(ctx, cid, agent, parentExecutionID)
}

// SendClientMessage handles interactive HTTP and WebSocket sends. Internal publishers
// can also post as a user, but should not trigger client-only actions.
func (s *Service) SendClientMessage(ctx context.Context, channelID, convID, actorID string, input SendMessageInput) (protocol.MessageDto, bool, error) {
	input.RequireClientMsgID = true
	input.interactive = true
	return s.SendMessage(ctx, channelID, convID, actorID, protocol.MessageSenderKindUser, input)
}

func (s *Service) SendMessage(
	ctx context.Context,
	channelID, convID, actorID string,
	senderKind protocol.MessageSenderKind,
	input SendMessageInput,
) (protocol.MessageDto, bool, error) {
	if senderKind == "" {
		senderKind = protocol.MessageSenderKindUser
	}
	if !senderKind.Valid() {
		return protocol.MessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid sender_kind", nil)
	}
	if senderKind == protocol.MessageSenderKindUser {
		if err := s.allowWrite(ctx); err != nil {
			return protocol.MessageDto{}, false, err
		}
	}

	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.MessageDto{}, false, err
	}
	conv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, false, ErrConversationNotFound
		}
		return protocol.MessageDto{}, false, err
	}

	if senderKind == protocol.MessageSenderKindUser {
		canWrite, err := s.eval.CanWriteConversation(ctx, cid, actorID, conv)
		if err != nil {
			return protocol.MessageDto{}, false, err
		}
		if !canWrite {
			return protocol.MessageDto{}, false, ErrForbidden
		}
		if err := s.enforceIMSendPolicy(ctx, cid, actorID, conv, input.BodyText); err != nil {
			return protocol.MessageDto{}, false, err
		}
	}

	clientMsgID := strings.TrimSpace(input.ClientMsgID)
	if clientMsgID == "" {
		if input.RequireClientMsgID {
			return protocol.MessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "client_msg_id is required", nil)
		}
		clientMsgID = protocol.NewID("cmsg_")
	} else if !clientMsgIDRegex.MatchString(clientMsgID) {
		return protocol.MessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "client_msg_id must be 1..128 alphanumeric/._:- characters", nil)
	}

	msgKind := input.Kind
	if msgKind == "" {
		msgKind = protocol.MessageKindText
	}
	if !msgKind.Valid() {
		return protocol.MessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid message kind", nil)
	}
	if input.interactive {
		id, err := s.store.Dispatches().ExistingMessage(ctx, cid, convID, actorID, clientMsgID)
		if err != nil {
			return protocol.MessageDto{}, false, err
		}
		if id != "" {
			existing, err := s.store.GetMessageByID(ctx, cid, id)
			if err != nil {
				return protocol.MessageDto{}, false, err
			}
			return s.replayMessage(ctx, existing, msgKind, input)
		}
	}

	if input.ThreadRootID != nil && strings.TrimSpace(*input.ThreadRootID) != "" {
		rootMsg, err := s.store.GetMessageByID(ctx, cid, strings.TrimSpace(*input.ThreadRootID))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.MessageDto{}, false, ErrMessageNotFound
			}
			return protocol.MessageDto{}, false, err
		}
		if rootMsg.ConversationID != convID {
			return protocol.MessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "thread_root_id belongs to a different conversation", nil)
		}
	}
	if input.ReplyToID != nil && strings.TrimSpace(*input.ReplyToID) != "" {
		repMsg, err := s.store.GetMessageByID(ctx, cid, strings.TrimSpace(*input.ReplyToID))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.MessageDto{}, false, ErrMessageNotFound
			}
			return protocol.MessageDto{}, false, err
		}
		if repMsg.ConversationID != convID {
			return protocol.MessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "reply_to_id belongs to a different conversation", nil)
		}
	}

	payloadJSON := cloneRawMap(input.PayloadJSON)
	// Reactions are maintained by the authenticated toggle endpoint.
	delete(payloadJSON, "reactions")
	if len(input.Attachments) > 0 {
		for _, attID := range input.Attachments {
			att, err := s.store.GetAttachmentByID(ctx, cid, attID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return protocol.MessageDto{}, false, ErrAttachmentNotFound
				}
				return protocol.MessageDto{}, false, err
			}
			canReadAtt, err := s.eval.CanReadAttachment(ctx, cid, actorID, att)
			if err != nil {
				return protocol.MessageDto{}, false, err
			}
			if !canReadAtt {
				return protocol.MessageDto{}, false, ErrForbidden
			}
			if att.ScopeKind == protocol.AttachmentScopeKindConversation && att.ScopeID != convID {
				return protocol.MessageDto{}, false, ErrForbidden
			}
		}
		attRaw, err := json.Marshal(store.NormalizeStringsSet(input.Attachments))
		if err != nil {
			return protocol.MessageDto{}, false, err
		}
		payloadJSON["attachments"] = attRaw
	}

	// Pre-insert validation for @Agent mentions, permissions, tool grants & LoopGuard Rule 1.
	var mentionedUserIDs []string
	var mentionedAgents []protocol.AgentProfileDto
	seenAgentID := make(map[string]struct{})

	parentExecID := extractOptionalStringField(payloadJSON, "parent_execution_id")
	requestedTool := extractOptionalStringField(payloadJSON, "requested_tool")
	workspaceHint := extractOptionalStringField(payloadJSON, "workspace_hint")
	var registeredDevices map[string]string

	validateAgentMention := func(ag protocol.AgentProfileDto) error {
		if ag.State == protocol.AgentStateDisabled {
			return ErrAgentDisabled
		}
		canUse, err := s.eval.CanUseAgent(ctx, cid, actorID, ag.ID)
		if err != nil {
			return mapLicenseOrPermErr(err)
		}
		if !canUse {
			return ErrForbidden
		}
		if err := s.loopGuard.CheckDelegation(ctx, cid, ag, parentExecID); err != nil {
			return err
		}
		if requestedTool != nil {
			res, err := s.eval.CheckAgentToolGrant(ctx, cid, actorID, ag.ID, *requestedTool)
			if err != nil {
				return mapLicenseOrPermErr(err)
			}
			if res.RequiresApproval {
				return newIMError(403, "approval_required", "owner approval is required before dispatch", nil)
			}
			if !res.Allowed {
				if res.Reason == "agent_disabled" {
					return ErrAgentDisabled
				}
				return ErrForbidden
			}
		}
		if registeredDevices == nil {
			devs, err := s.store.ListWorkerDevices(ctx, cid)
			if err != nil {
				return err
			}
			registeredDevices = make(map[string]string, len(devs))
			for _, d := range devs {
				registeredDevices[d.ID] = d.OwnerUserID
			}
		}
		if ownerUID, ok := registeredDevices[ag.WorkerDeviceID]; !ok || ownerUID != ag.OwnerUserID {
			return ErrDeviceNotRegistered
		}
		if _, exists := seenAgentID[ag.ID]; !exists {
			seenAgentID[ag.ID] = struct{}{}
			mentionedAgents = append(mentionedAgents, ag)
		}
		return nil
	}

	var dispatches []store.Dispatch
	if input.interactive {
		dispatches, err = s.resolveClientTargets(ctx, conv, input, validateAgentMention)
		if err != nil {
			return protocol.MessageDto{}, false, err
		}
	}
	for _, m := range input.Mentions {
		switch m.Kind {
		case protocol.PrincipalKindUser:
			if m.ID != "" {
				mentionedUserIDs = append(mentionedUserIDs, m.ID)
			}
		case protocol.PrincipalKindAgent:
			if input.interactive {
				continue
			}
			ag, err := s.store.GetAgentProfile(ctx, cid, m.ID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return protocol.MessageDto{}, false, ErrAgentNotFound
				}
				return protocol.MessageDto{}, false, err
			}
			if err := validateAgentMention(ag); err != nil {
				return protocol.MessageDto{}, false, err
			}
		}
	}

	// Also resolve @agent_handle mentions in body_text (Path 1 convenience) if not already listed.
	if !input.interactive && senderKind == protocol.MessageSenderKindUser && strings.Contains(input.BodyText, "@") {
		matches := mentionHandleRegex.FindAllStringSubmatch(input.BodyText, -1)
		for _, match := range matches {
			if len(match) < 2 {
				continue
			}
			ag, err := s.store.GetAgentProfileByHandle(ctx, cid, match[1])
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				return protocol.MessageDto{}, false, err
			}
			if err := validateAgentMention(ag); err != nil {
				return protocol.MessageDto{}, false, err
			}
		}
	}

	if len(input.Mentions) > 0 {
		mRaw, err := json.Marshal(input.Mentions)
		if err != nil {
			return protocol.MessageDto{}, false, err
		}
		payloadJSON["mentions"] = mRaw
	}

	for _, ag := range mentionedAgents {
		dispatches = append(dispatches, store.Dispatch{
			AgentDispatchDto:  protocol.AgentDispatchDto{Runtime: store.RuntimeWorker, TargetID: ag.ID, TargetName: ag.DisplayName},
			ParentExecutionID: parentExecID, RequestedTool: requestedTool, WorkspaceHint: workspaceHint,
		})
	}
	nowMs := s.clock()
	messageID := protocol.NewID(protocol.IdPrefixMessage)
	for i := range dispatches {
		d := &dispatches[i]
		d.ID = protocol.NewID("adp_")
		d.ExecutionID = store.NewExecutionID(d.Runtime)
		d.MessageID = messageID
		d.Status = protocol.AgentDispatchStatusPending
		d.UpdatedAt = nowMs
	}
	dto, dedup, err := s.store.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID:             messageID,
		Dispatches:     dispatches,
		ChannelID:      cid,
		ConversationID: convID,
		SenderKind:     senderKind,
		SenderID:       actorID,
		ClientMsgID:    clientMsgID,
		ThreadRootID:   input.ThreadRootID,
		ReplyToID:      input.ReplyToID,
		Kind:           msgKind,
		BodyText:       input.BodyText,
		PayloadJSON:    payloadJSON,
		CreatedAt:      nowMs,
	}, mentionedUserIDs)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, false, ErrConversationNotFound
		}
		return protocol.MessageDto{}, false, err
	}

	if dedup {
		return s.replayMessage(ctx, dto, msgKind, input)
	}

	for _, d := range dispatches {
		dto.Dispatches = append(dto.Dispatches, d.AgentDispatchDto)
	}
	if bcast := s.getBroadcaster(); bcast != nil {
		cidCopy := cid
		msgCopy := dto
		bcast.BroadcastIMEvent(cid, convID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageCreated,
			ChannelID:      &cidCopy,
			ConversationID: convID,
			Seq:            dto.Seq,
			Message:        &msgCopy,
		})
	}
	if hooks := s.getHooks(); hooks != nil {
		// Pass the unmodified message so outbound connectors preserve @mentions.
		// Per-user mute / notification_pref filtering is enforced inside notify.Service.
		hooks.OnMessageCreated(ctx, dto)
	}
	s.wiringMu.RLock()
	observers := append([]func(context.Context, protocol.MessageDto){}, s.msgObservers...)
	s.wiringMu.RUnlock()
	if len(observers) > 0 {
		msgCopy := dto
		for _, obs := range observers {
			fn := obs
			go fn(context.WithoutCancel(ctx), msgCopy)
		}
	}

	if len(dispatches) != 0 {
		s.scheduleDispatches(ctx, dto.Dispatches)
	}
	trig := s.getAgentTrigger()
	var explicitAgentIDs []string
	for _, ag := range mentionedAgents {
		explicitAgentIDs = append(explicitAgentIDs, ag.ID)
	}

	// Path 3: Autonomous Observe (suppressed if non-human or is_autonomous_output == true)
	if senderKind == protocol.MessageSenderKindUser {
		autoIDs, err := s.getAutonomousAgentIDs(ctx, convID)
		if err == nil && len(autoIDs) > 0 {
			autoAgents, err := s.loopGuard.EvaluateAutonomousObserve(ctx, cid, convID, dto, autoIDs, explicitAgentIDs)
			if err == nil && trig != nil {
				for _, ag := range autoAgents {
					_ = trig.DispatchAutonomousObserve(ctx, ObserveDispatchParams{
						ChannelID:      cid,
						ConversationID: convID,
						AnchorMessage:  dto,
						Agent:          ag,
					})
				}
			}
		}
	}
	return dto, false, nil
}

func (s *Service) EditMessage(
	ctx context.Context,
	channelID, actorID, msgID, bodyText string,
	payloadJSON map[string]json.RawMessage,
) (protocol.MessageDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.MessageDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.MessageDto{}, err
	}
	existing, err := s.store.GetMessageByID(ctx, cid, msgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrMessageNotFound
		}
		return protocol.MessageDto{}, err
	}
	if existing.SenderID != actorID {
		return protocol.MessageDto{}, ErrForbidden
	}
	if existing.RecalledAt != nil {
		return protocol.MessageDto{}, ErrConflict
	}
	if len(payloadJSON) == 0 {
		payloadJSON = existing.PayloadJSON
	}
	updated, err := s.store.UpdateMessageBody(ctx, cid, msgID, bodyText, payloadJSON, s.clock())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrMessageNotFound
		}
		return protocol.MessageDto{}, err
	}
	updated.Dispatches, _ = s.store.Dispatches().List(ctx, cid, msgID)
	if bcast := s.getBroadcaster(); bcast != nil {
		cidCopy := cid
		msgCopy := updated
		bcast.BroadcastIMEvent(cid, updated.ConversationID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageUpdated,
			ChannelID:      &cidCopy,
			ConversationID: updated.ConversationID,
			Seq:            updated.Seq,
			Message:        &msgCopy,
		})
	}
	return updated, nil
}

func (s *Service) RecallMessage(ctx context.Context, channelID, actorID, msgID string) (protocol.MessageDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.MessageDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.MessageDto{}, err
	}
	existing, err := s.store.GetMessageByID(ctx, cid, msgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrMessageNotFound
		}
		return protocol.MessageDto{}, err
	}
	if existing.SenderID != actorID {
		canManage, err := s.eval.CanManageChannel(ctx, cid, actorID)
		if err != nil {
			return protocol.MessageDto{}, err
		}
		if !canManage {
			return protocol.MessageDto{}, ErrForbidden
		}
	}
	recalled, err := s.store.RecallMessage(ctx, cid, msgID, s.clock())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrMessageNotFound
		}
		return protocol.MessageDto{}, err
	}
	if bcast := s.getBroadcaster(); bcast != nil {
		cidCopy := cid
		msgCopy := recalled
		bcast.BroadcastIMEvent(cid, recalled.ConversationID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageRecalled,
			ChannelID:      &cidCopy,
			ConversationID: recalled.ConversationID,
			Seq:            recalled.Seq,
			Message:        &msgCopy,
		})
	}
	return recalled, nil
}

func (s *Service) ToggleReaction(ctx context.Context, channelID, actorID, msgID, emoji string) (protocol.ReactionToggleDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.ReactionToggleDto{}, err
	}
	em := strings.TrimSpace(emoji)
	if em == "" {
		return protocol.ReactionToggleDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "emoji is required", nil)
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ReactionToggleDto{}, err
	}
	msg, err := s.store.GetMessageByID(ctx, cid, msgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ReactionToggleDto{}, ErrMessageNotFound
		}
		return protocol.ReactionToggleDto{}, err
	}
	conv, err := s.store.GetConversation(ctx, cid, msg.ConversationID, actorID)
	if err != nil {
		return protocol.ReactionToggleDto{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return protocol.ReactionToggleDto{}, err
	}
	if !canRead {
		return protocol.ReactionToggleDto{}, ErrForbidden
	}

	if msg.RecalledAt != nil {
		return protocol.ReactionToggleDto{}, ErrConflict
	}
	res, err := s.store.ToggleMessageReaction(ctx, cid, msgID, actorID, em, s.clock())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ReactionToggleDto{}, ErrMessageNotFound
		}
		return protocol.ReactionToggleDto{}, err
	}
	if bcast := s.getBroadcaster(); bcast != nil {
		cidCopy := cid
		resCopy := res
		bcast.BroadcastIMEvent(cid, msg.ConversationID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindReactionToggled,
			ChannelID:      &cidCopy,
			ConversationID: msg.ConversationID,
			Seq:            msg.Seq,
			Reaction:       &resCopy,
		})
	}
	return res, nil
}

// SetMessagePin persists pinned/pinned_at/pinned_by into payload_json and broadcasts message.updated.
func (s *Service) SetMessagePin(ctx context.Context, channelID, actorID, msgID string, pinned bool) (protocol.MessageDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.MessageDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.MessageDto{}, err
	}
	member, err := s.store.GetChannelMember(ctx, cid, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrForbidden
		}
		return protocol.MessageDto{}, err
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		return protocol.MessageDto{}, ErrForbidden
	}

	existing, err := s.store.GetMessageByID(ctx, cid, msgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrMessageNotFound
		}
		return protocol.MessageDto{}, err
	}
	if existing.RecalledAt != nil {
		return protocol.MessageDto{}, ErrConflict
	}

	conv, err := s.store.GetConversation(ctx, cid, existing.ConversationID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrConversationNotFound
		}
		return protocol.MessageDto{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return protocol.MessageDto{}, err
	}
	if !canRead {
		return protocol.MessageDto{}, ErrForbidden
	}
	if err := s.enforceIMReadPolicy(ctx, cid, actorID, conv); err != nil {
		return protocol.MessageDto{}, err
	}
	if conv.Kind == protocol.ConversationKindAnnouncement {
		canWrite, wErr := s.eval.CanWriteConversation(ctx, cid, actorID, conv)
		if wErr != nil {
			return protocol.MessageDto{}, wErr
		}
		if !canWrite {
			return protocol.MessageDto{}, ErrForbidden
		}
	}
	if err := s.enforceIMSendPolicy(ctx, cid, actorID, conv, ""); err != nil {
		return protocol.MessageDto{}, err
	}

	nextPayload := cloneRawMap(existing.PayloadJSON)
	if pinned {
		nextPayload["pinned"] = json.RawMessage("true")
		pinnedAtRaw, _ := json.Marshal(s.clock())
		pinnedByRaw, _ := json.Marshal(actorID)
		nextPayload["pinned_at"] = pinnedAtRaw
		nextPayload["pinned_by"] = pinnedByRaw
	} else {
		nextPayload["pinned"] = json.RawMessage("false")
		delete(nextPayload, "pinned_at")
		delete(nextPayload, "pinned_by")
	}

	updated, err := s.store.UpdateMessagePayload(ctx, cid, msgID, nextPayload)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.MessageDto{}, ErrMessageNotFound
		}
		return protocol.MessageDto{}, err
	}

	if bcast := s.getBroadcaster(); bcast != nil {
		cidCopy := cid
		msgCopy := updated
		bcast.BroadcastIMEvent(cid, updated.ConversationID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageUpdated,
			ChannelID:      &cidCopy,
			ConversationID: updated.ConversationID,
			Seq:            updated.Seq,
			Message:        &msgCopy,
		})
	}
	return updated, nil
}

func (s *Service) UpdateReadAck(ctx context.Context, channelID, actorID, convID string, readSeq int64) (int64, error) {
	return s.UpdateReadAckWithSource(ctx, channelID, actorID, convID, "", "", readSeq)
}

func (s *Service) UpdateReadAckWithSource(ctx context.Context, channelID, actorID, convID, sourceDeviceID, sourceSessionID string, readSeq int64) (int64, error) {
	if readSeq < 0 {
		return 0, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "read_seq must be >= 0", nil)
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return 0, err
	}
	conv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return 0, ErrConversationNotFound
		}
		return 0, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return 0, err
	}
	if !canRead {
		return 0, ErrForbidden
	}
	targetSeq := min(readSeq, conv.LastSeq)
	if err := s.store.UpdateReadAck(ctx, convID, protocol.PrincipalKindUser, actorID, targetSeq); err != nil {
		if errors.Is(err, store.ErrConversationMemberDenied) {
			return 0, ErrForbidden
		}
		return 0, err
	}
	updatedConv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	clamped := targetSeq
	if err == nil {
		clamped = updatedConv.ReadSeq
		if clamped < targetSeq && conv.ReadSeq >= targetSeq {
			clamped = conv.ReadSeq
		}
	}
	if clamped < conv.ReadSeq {
		clamped = conv.ReadSeq
	}
	now := s.clock()
	if bcast := s.getBroadcaster(); bcast != nil {
		scope := protocol.WireMessageScopeChannel
		uid := actorID
		bcast.BroadcastReadAck(cid, actorID, protocol.ImReadAckPayload{
			ConversationID: convID,
			Scope:          &scope,
			ReadSeq:        clamped,
			UserID:         &uid,
			UpdatedAt:      &now,
		})
	}
	if syncBcast := s.getReadAckSyncBroadcaster(); syncBcast != nil {
		syncBcast.BroadcastReadAckSync(cid, actorID, sourceSessionID, ReadAckSyncEvent{
			ConversationID:  convID,
			LastReadSeq:     clamped,
			SourceDeviceID:  sourceDeviceID,
			SourceSessionID: sourceSessionID,
			EventID:         protocol.NewID("rack_"),
			UpdatedAt:       now,
		})
	}
	return clamped, nil
}

// SetNotificationPref persists per-user conversation notification preference ("all" | "mentions" | "muted").
func (s *Service) SetNotificationPref(ctx context.Context, channelID, actorID, convID, pref string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(pref))
	switch norm {
	case "all", "mentions", "muted":
	default:
		return "", newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "preference must be one of: all, mentions, muted", nil)
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return "", err
	}
	conv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", ErrConversationNotFound
		}
		return "", err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return "", err
	}
	if !canRead {
		return "", ErrForbidden
	}
	if err := s.store.SetConversationNotificationPref(ctx, convID, protocol.PrincipalKindUser, actorID, norm, s.clock()); err != nil {
		if errors.Is(err, store.ErrConversationMemberDenied) {
			return "", ErrForbidden
		}
		return "", err
	}
	return norm, nil
}

// SetConversationPinned persists per-user conversation pin state in conversation_members.
func (s *Service) SetConversationPinned(ctx context.Context, channelID, actorID, convID string, pinned bool) (bool, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return false, err
	}
	conv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, ErrConversationNotFound
		}
		return false, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return false, err
	}
	if !canRead {
		return false, ErrForbidden
	}
	if err := s.store.SetConversationPinned(ctx, convID, protocol.PrincipalKindUser, actorID, pinned, s.clock()); err != nil {
		if errors.Is(err, store.ErrConversationMemberDenied) {
			return false, ErrForbidden
		}
		return false, err
	}
	return pinned, nil
}

func (s *Service) GetThread(ctx context.Context, channelID, actorID, convID, rootMsgID string, afterSeq *int64, limit int) (protocol.ThreadResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.ThreadResponse{}, err
	}
	if afterSeq != nil && *afterSeq < 0 {
		return protocol.ThreadResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "after_seq must be >= 0", nil)
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	conv, err := s.store.GetConversation(ctx, cid, convID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ThreadResponse{}, ErrConversationNotFound
		}
		return protocol.ThreadResponse{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, actorID, conv)
	if err != nil {
		return protocol.ThreadResponse{}, err
	}
	if !canRead {
		return protocol.ThreadResponse{}, ErrForbidden
	}

	thread, err := s.store.GetThread(ctx, cid, convID, rootMsgID, afterSeq, limit)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ThreadResponse{}, ErrMessageNotFound
		}
		return protocol.ThreadResponse{}, err
	}
	filteredWork, err := s.eval.FilterVisibleWorkItems(ctx, cid, actorID, thread.LinkedWorkItems)
	if err != nil {
		return protocol.ThreadResponse{}, err
	}
	thread.LinkedWorkItems = nonNilSlice(filteredWork)
	thread.Replies = nonNilSlice(thread.Replies)
	messages := append([]protocol.MessageDto{thread.RootMessage}, thread.Replies...)
	err = s.attachMessageDetails(ctx, cid, messages)
	thread.RootMessage, thread.Replies = messages[0], messages[1:]
	return thread, err
}

func emptySearchResponse() protocol.SearchResponse {
	return protocol.SearchResponse{
		Messages:   []protocol.MessageDto{},
		WorkItems:  []protocol.WorkItemDto{},
		Files:      []protocol.AttachmentDto{},
		Highlights: []protocol.SearchMessageHighlightDto{},
	}
}

// --- Full-Text Search (Permission & Guest Whitelist & Private-Conv Filtered) ---

func (s *Service) Search(ctx context.Context, channelID, actorID, q string, scope *protocol.SearchScope, cursor string, limit int) (protocol.SearchResponse, error) {
	return s.SearchWithConversation(ctx, channelID, actorID, q, "", scope, cursor, limit)
}

func (s *Service) SearchWithConversation(ctx context.Context, channelID, actorID, q, conversationID string, scope *protocol.SearchScope, cursor string, limit int) (protocol.SearchResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.SearchResponse{}, err
	}
	member, err := s.store.GetChannelMember(ctx, cid, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SearchResponse{}, ErrForbidden
		}
		return protocol.SearchResponse{}, err
	}
	trimmed := strings.TrimSpace(q)
	if trimmed == "" {
		return protocol.SearchResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "search query q is required", nil)
	}
	if scope != nil && !scope.Valid() {
		return protocol.SearchResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid search scope", nil)
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 100 {
		limit = 100
	}
	offset := 0
	if strings.TrimSpace(cursor) != "" {
		parsed, err := strconv.Atoi(strings.TrimSpace(cursor))
		if err != nil || parsed < 0 {
			return protocol.SearchResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid search cursor", nil)
		}
		offset = parsed
	}

	guestScope, err := s.eval.GuestRestrictionsForMember(ctx, cid, member)
	if err != nil {
		return protocol.SearchResponse{}, err
	}

	sq := store.SearchQuery{
		ChannelID: cid,
		Query:     trimmed,
		Limit:     limit + 1,
		Offset:    offset,
	}

	convFilter := strings.TrimSpace(conversationID)
	if guestScope.IsGuest {
		sq.RestrictConversations = true
		sq.AllowedConversationIDs = guestScope.AllowedConvIDs
		sq.RestrictWorkItems = true
		sq.AllowedWorkItemIDs = guestScope.AllowedWorkIDs
	} else {
		// Restrict search to conversations the caller can read without repeating
		// membership lookups for every conversation.
		var visibleIDs []string
		if convFilter != "" {
			conv, err := s.store.GetConversation(ctx, cid, convFilter, actorID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return emptySearchResponse(), nil
				}
				return protocol.SearchResponse{}, err
			}
			canRead, err := s.eval.CanReadConversationForMember(ctx, cid, member, conv)
			if err != nil {
				return protocol.SearchResponse{}, err
			}
			if !canRead {
				return emptySearchResponse(), nil
			}
			visibleIDs = []string{conv.ID}
		} else {
			allConvs, err := s.store.ListConversations(ctx, cid, actorID)
			if err != nil {
				return protocol.SearchResponse{}, err
			}
			visConvs, err := s.eval.FilterVisibleConversationsForMember(ctx, cid, member, allConvs)
			if err != nil {
				return protocol.SearchResponse{}, err
			}
			visibleIDs = make([]string, 0, len(visConvs))
			for _, c := range visConvs {
				visibleIDs = append(visibleIDs, c.ID)
			}
		}
		sq.RestrictConversations = true
		sq.AllowedConversationIDs = visibleIDs
	}

	if convFilter != "" {
		allowed := false
		for _, id := range sq.AllowedConversationIDs {
			if id == convFilter {
				allowed = true
				break
			}
		}
		if !allowed {
			return emptySearchResponse(), nil
		}
		sq.AllowedConversationIDs = []string{convFilter}
		// When scoped to a specific conversation, do not return unrelated work items.
		if scope == nil {
			sc := protocol.SearchScopeMessages
			scope = &sc
		}
	}

	var resp protocol.SearchResponse
	wantAll := scope == nil
	if wantAll || *scope == protocol.SearchScopeMessages {
		msgs, err := s.store.SearchMessages(ctx, sq)
		if err != nil {
			return protocol.SearchResponse{}, err
		}
		resp.Messages = nonNilSlice(msgs)
	}
	if wantAll || *scope == protocol.SearchScopeWork {
		items, err := s.store.SearchWorkItems(ctx, sq)
		if err != nil {
			return protocol.SearchResponse{}, err
		}
		resp.WorkItems = nonNilSlice(items)
	}
	if wantAll || *scope == protocol.SearchScopeFiles {
		files, err := s.store.SearchAttachments(ctx, sq)
		if err != nil {
			return protocol.SearchResponse{}, err
		}
		resp.Files = nonNilSlice(files)
	}
	if len(resp.Messages) > limit || len(resp.WorkItems) > limit || len(resp.Files) > limit {
		next := strconv.Itoa(offset + limit)
		resp.NextCursor = &next
		resp.Messages = resp.Messages[:min(limit, len(resp.Messages))]
		resp.WorkItems = resp.WorkItems[:min(limit, len(resp.WorkItems))]
		resp.Files = resp.Files[:min(limit, len(resp.Files))]
	}
	if len(resp.Messages) > 0 {
		highlights := make([]protocol.SearchMessageHighlightDto, 0, len(resp.Messages))
		for _, m := range resp.Messages {
			snippet, start, end := buildSearchHighlightSnippet(m.BodyText, trimmed, 140)
			highlights = append(highlights, protocol.SearchMessageHighlightDto{
				MessageID:      m.ID,
				ConversationID: m.ConversationID,
				Seq:            m.Seq,
				SenderID:       m.SenderID,
				CreatedAt:      m.CreatedAt,
				Snippet:        snippet,
				MatchStart:     int32(start),
				MatchEnd:       int32(end),
			})
		}
		resp.Highlights = highlights
	} else {
		resp.Highlights = []protocol.SearchMessageHighlightDto{}
	}
	return resp, nil
}

func buildSearchHighlightSnippet(body, query string, maxRunes int) (string, int, int) {
	if maxRunes <= 20 {
		maxRunes = 140
	}
	cleanBody := strings.Join(strings.Fields(body), " ")
	runes := []rune(cleanBody)
	if len(runes) == 0 {
		return "", 0, 0
	}
	lowerRunes := []rune(strings.ToLower(cleanBody))
	qLower := strings.ToLower(strings.TrimSpace(query))
	qRunes := []rune(qLower)

	matchIdx := -1
	matchLen := 0
	if len(qRunes) > 0 {
		matchIdx = findRunesSubslice(lowerRunes, qRunes)
		if matchIdx >= 0 {
			matchLen = len(qRunes)
		} else {
			for _, tok := range strings.Fields(qLower) {
				tr := []rune(tok)
				if len(tr) == 0 {
					continue
				}
				if idx := findRunesSubslice(lowerRunes, tr); idx >= 0 {
					matchIdx = idx
					matchLen = len(tr)
					break
				}
			}
		}
	}

	if matchIdx < 0 {
		if len(runes) <= maxRunes {
			return string(runes), 0, 0
		}
		return string(runes[:maxRunes]) + "...", 0, 0
	}

	winStart := 0
	prefixEllipsis := false
	suffixEllipsis := false
	if len(runes) > maxRunes {
		half := maxRunes / 3
		winStart = matchIdx - half
		if winStart < 0 {
			winStart = 0
		}
		if winStart+maxRunes > len(runes) {
			winStart = len(runes) - maxRunes
			if winStart < 0 {
				winStart = 0
			}
		}
		prefixEllipsis = winStart > 0
		suffixEllipsis = winStart+maxRunes < len(runes)
	}
	winEnd := len(runes)
	if winStart+maxRunes < winEnd {
		winEnd = winStart + maxRunes
	}

	var b strings.Builder
	offsetShift := 0
	if prefixEllipsis {
		b.WriteString("...")
		offsetShift = 3
	}
	b.WriteString(string(runes[winStart:winEnd]))
	if suffixEllipsis {
		b.WriteString("...")
	}
	relStart := (matchIdx - winStart) + offsetShift
	relEnd := relStart + matchLen
	return b.String(), relStart, relEnd
}

func findRunesSubslice(haystack, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		matched := true
		for j := 0; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// --- Attachments (Chunked Upload, SHA-256 Dedup, Free-Tier Rejection, Range Download) ---

const (
	// FreeRelayMaxAttachmentBytes caps Official Cloud Free-tier temporary relay uploads (images & light files) to 10 MiB.
	FreeRelayMaxAttachmentBytes int64 = 10 << 20
	// FreeRelayRetentionDays is the retention window before temporary Free-tier relay blobs are swept.
	FreeRelayRetentionDays = 7
	// FreeRelayStoragePrefix separates 7-day temporary relay media from permanent attachments & avatars.
	FreeRelayStoragePrefix = "relay-media/"
)

// checkAttachmentUploadPolicy allows Official Cloud Free-tier channels to upload images & light files
// up to 10 MiB as 7-day temporary relay media, while paid & selfhost channels keep full persistent storage.
func (s *Service) checkAttachmentUploadPolicy(ctx context.Context, channelID string, sizeBytes int64) (bool, error) {
	if s.store.Mode() == protocol.HostModeOfficialCloud {
		pol, err := s.effectivePolicyForChannel(ctx, channelID)
		if err != nil {
			return false, err
		}
		if pol.PlanTier == "" || pol.PlanTier == protocol.PlanTierFree {
			if sizeBytes > FreeRelayMaxAttachmentBytes {
				return true, newIMError(
					413,
					"payload_too_large",
					"free tier relay attachment exceeds 10 MiB limit",
					nil,
				)
			}
			return true, nil
		}
	}
	return false, nil
}

func validateAttachmentFileName(fileName string) (string, error) {
	if strings.ContainsRune(fileName, 0) {
		return "", newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid file_name", nil)
	}
	trimmed := strings.TrimSpace(fileName)
	if trimmed == "" || trimmed == "." || trimmed == ".." ||
		strings.Contains(trimmed, "/") || strings.Contains(trimmed, `\`) ||
		strings.Contains(trimmed, "..") && filepath.Base(trimmed) == ".." {
		return "", newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid file_name (path traversal rejected)", nil)
	}
	if filepath.Base(trimmed) != trimmed {
		return "", newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid file_name", nil)
	}
	return trimmed, nil
}

func (s *Service) authorizeAttachmentUploadScope(ctx context.Context, channelID, actorID string, scopeKind protocol.AttachmentScopeKind, scopeID string) error {
	if !scopeKind.Valid() || strings.TrimSpace(scopeID) == "" {
		return newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "valid scope_kind and scope_id are required", nil)
	}
	member, err := s.store.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrForbidden
		}
		return err
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		return ErrForbidden
	}
	switch scopeKind {
	case protocol.AttachmentScopeKindConversation:
		conv, err := s.store.GetConversation(ctx, channelID, scopeID, actorID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrConversationNotFound
			}
			return err
		}
		canWrite, err := s.eval.CanWriteConversation(ctx, channelID, actorID, conv)
		if err != nil {
			return err
		}
		if !canWrite {
			return ErrForbidden
		}
	case protocol.AttachmentScopeKindWorkItem:
		if _, err := s.store.GetWorkItem(ctx, channelID, scopeID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrWorkItemNotFound
			}
			return err
		}
		canWrite, err := s.eval.CanWriteWork(ctx, channelID, actorID)
		if err != nil {
			return err
		}
		if !canWrite {
			return ErrForbidden
		}
	}
	return nil
}

func (s *Service) UploadAttachment(
	ctx context.Context,
	channelID, actorID string,
	scopeKind protocol.AttachmentScopeKind,
	scopeID, fileName, mimeType string,
	content []byte,
	expectedSHA256 *string,
) (protocol.AttachmentDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.AttachmentDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.AttachmentDto{}, err
	}
	isFreeRelay, err := s.checkAttachmentUploadPolicy(ctx, cid, int64(len(content)))
	if err != nil {
		return protocol.AttachmentDto{}, err
	}
	cleanName, err := validateAttachmentFileName(fileName)
	if err != nil {
		return protocol.AttachmentDto{}, err
	}
	if len(content) == 0 {
		return protocol.AttachmentDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "attachment content cannot be empty", nil)
	}
	if err := s.authorizeAttachmentUploadScope(ctx, cid, actorID, scopeKind, scopeID); err != nil {
		return protocol.AttachmentDto{}, err
	}
	if err := s.enforceIMAttachmentPolicy(ctx, cid, actorID, scopeKind, scopeID); err != nil {
		return protocol.AttachmentDto{}, err
	}

	sum := sha256.Sum256(content)
	shaHex := hex.EncodeToString(sum[:])
	if expectedSHA256 != nil && strings.TrimSpace(*expectedSHA256) != "" {
		if !strings.EqualFold(strings.TrimSpace(*expectedSHA256), shaHex) {
			return protocol.AttachmentDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "sha256_hex mismatch", nil)
		}
	}

	if strings.TrimSpace(mimeType) == "" {
		mimeType = "application/octet-stream"
	} else {
		mimeType = strings.TrimSpace(mimeType)
	}

	var storageBackend, storageKey, externalURL string
	if bs := s.getBlobStore(); bs != nil {
		prefix := "attachments/"
		if isFreeRelay {
			prefix = FreeRelayStoragePrefix
		}
		key := prefix + shaHex[:2] + "/" + shaHex
		meta, err := bs.Put(ctx, key, mimeType, content)
		if err != nil {
			return protocol.AttachmentDto{}, err
		}
		storageBackend = string(meta.Backend)
		storageKey = meta.Key
		externalURL = meta.ExternalURL
	} else {
		sk, err := s.writeBlobDedup(shaHex, content)
		if err != nil {
			return protocol.AttachmentDto{}, err
		}
		storageBackend = string(blobstore.BackendLocal)
		storageKey = sk
	}

	return s.store.CreateAttachment(ctx, store.AttachmentRecord{
		ID:             protocol.NewID(protocol.IdPrefixAttachment),
		ChannelID:      cid,
		UploaderID:     actorID,
		FileName:       cleanName,
		MimeType:       mimeType,
		SizeBytes:      int64(len(content)),
		SHA256Hex:      shaHex,
		StorageBackend: storageBackend,
		StorageKey:     storageKey,
		ExternalURL:    externalURL,
		ScopeKind:      scopeKind,
		ScopeID:        scopeID,
		CreatedAt:      s.clock(),
	})
}

func (s *Service) InitChunkedUpload(
	ctx context.Context,
	channelID, actorID string,
	scopeKind protocol.AttachmentScopeKind,
	scopeID, fileName, mimeType string,
	totalSize int64,
	expectedSHA256 *string,
) (store.AttachmentUploadRecord, error) {
	if err := s.allowWrite(ctx); err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	if _, err := s.checkAttachmentUploadPolicy(ctx, cid, totalSize); err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	cleanName, err := validateAttachmentFileName(fileName)
	if err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	if totalSize <= 0 {
		return store.AttachmentUploadRecord{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "total_size must be > 0", nil)
	}
	if err := s.authorizeAttachmentUploadScope(ctx, cid, actorID, scopeKind, scopeID); err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "application/octet-stream"
	}

	uploadID := protocol.NewID("upl_")
	tmpDir := filepath.Join(s.dataDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	tempPath := filepath.Join(tmpDir, uploadID+".part")
	f, err := os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	_ = f.Close()

	rec := store.AttachmentUploadRecord{
		UploadID:      uploadID,
		ChannelID:     cid,
		UploaderID:    actorID,
		FileName:      cleanName,
		MimeType:      strings.TrimSpace(mimeType),
		TotalSize:     totalSize,
		SHA256Hex:     expectedSHA256,
		ReceivedBytes: 0,
		TempPath:      tempPath,
		CreatedAt:     s.clock(),
	}
	if err := s.store.CreateAttachmentUpload(ctx, rec); err != nil {
		_ = os.Remove(tempPath)
		return store.AttachmentUploadRecord{}, err
	}

	s.uploadsMu.Lock()
	s.uploadScope[uploadID] = uploadScopeMeta{ScopeKind: scopeKind, ScopeID: scopeID}
	s.uploadsMu.Unlock()
	return rec, nil
}

func (s *Service) UploadChunk(ctx context.Context, channelID, actorID, uploadID string, offset int64, chunk []byte) (store.AttachmentUploadRecord, error) {
	if err := s.allowWrite(ctx); err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	if _, err := s.checkAttachmentUploadPolicy(ctx, cid, int64(len(chunk))); err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	unlock := s.lockUpload(uploadID)
	defer unlock()
	up, err := s.store.GetAttachmentUpload(ctx, cid, uploadID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AttachmentUploadRecord{}, ErrNotFound
		}
		return store.AttachmentUploadRecord{}, err
	}
	if up.UploaderID != actorID {
		return store.AttachmentUploadRecord{}, ErrForbidden
	}
	if offset != up.ReceivedBytes {
		return store.AttachmentUploadRecord{}, newIMError(ErrConflict.HTTPStatus, ErrConflict.Code, "chunk offset does not match received_bytes", nil)
	}
	if up.ReceivedBytes+int64(len(chunk)) > up.TotalSize {
		return store.AttachmentUploadRecord{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "chunk exceeds total_size", nil)
	}

	f, err := os.OpenFile(up.TempPath, os.O_WRONLY, 0o600)
	if err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		_ = f.Close()
		return store.AttachmentUploadRecord{}, err
	}
	if _, err := f.Write(chunk); err != nil {
		_ = f.Close()
		return store.AttachmentUploadRecord{}, err
	}
	if err := f.Close(); err != nil {
		return store.AttachmentUploadRecord{}, err
	}

	newReceived := up.ReceivedBytes + int64(len(chunk))
	if err := s.store.UpdateAttachmentUpload(ctx, uploadID, newReceived, nil); err != nil {
		return store.AttachmentUploadRecord{}, err
	}
	up.ReceivedBytes = newReceived
	return up, nil
}

func (s *Service) CompleteChunkedUpload(
	ctx context.Context,
	channelID, actorID, uploadID string,
	scopeKind protocol.AttachmentScopeKind,
	scopeID string,
) (protocol.AttachmentDto, error) {
	if err := s.allowWrite(ctx); err != nil {
		return protocol.AttachmentDto{}, err
	}
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return protocol.AttachmentDto{}, err
	}
	unlock := s.lockUpload(uploadID)
	defer unlock()
	up, err := s.store.GetAttachmentUpload(ctx, cid, uploadID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AttachmentDto{}, ErrNotFound
		}
		return protocol.AttachmentDto{}, err
	}
	if up.UploaderID != actorID {
		return protocol.AttachmentDto{}, ErrForbidden
	}
	if up.ReceivedBytes != up.TotalSize {
		return protocol.AttachmentDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "upload incomplete", nil)
	}

	if scopeKind == "" || scopeID == "" {
		s.uploadsMu.RLock()
		meta, ok := s.uploadScope[uploadID]
		s.uploadsMu.RUnlock()
		if ok {
			scopeKind = meta.ScopeKind
			scopeID = meta.ScopeID
		}
	}
	if err := s.authorizeAttachmentUploadScope(ctx, cid, actorID, scopeKind, scopeID); err != nil {
		return protocol.AttachmentDto{}, err
	}
	if err := s.enforceIMAttachmentPolicy(ctx, cid, actorID, scopeKind, scopeID); err != nil {
		return protocol.AttachmentDto{}, err
	}

	f, err := os.Open(up.TempPath)
	if err != nil {
		return protocol.AttachmentDto{}, err
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		_ = f.Close()
		return protocol.AttachmentDto{}, err
	}
	_ = f.Close()

	shaHex := hex.EncodeToString(hasher.Sum(nil))
	if up.SHA256Hex != nil && strings.TrimSpace(*up.SHA256Hex) != "" {
		if !strings.EqualFold(strings.TrimSpace(*up.SHA256Hex), shaHex) {
			return protocol.AttachmentDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "sha256_hex mismatch", nil)
		}
	}

	isFreeRelay, err := s.checkAttachmentUploadPolicy(ctx, cid, up.TotalSize)
	if err != nil {
		return protocol.AttachmentDto{}, err
	}
	var storageBackend, storageKey, externalURL string
	if bs := s.getBlobStore(); bs != nil {
		raw, rErr := os.ReadFile(up.TempPath)
		if rErr != nil {
			return protocol.AttachmentDto{}, rErr
		}
		prefix := "attachments/"
		if isFreeRelay {
			prefix = FreeRelayStoragePrefix
		}
		key := prefix + shaHex[:2] + "/" + shaHex
		meta, pErr := bs.Put(ctx, key, up.MimeType, raw)
		if pErr != nil {
			return protocol.AttachmentDto{}, pErr
		}
		_ = os.Remove(up.TempPath)
		storageBackend = string(meta.Backend)
		storageKey = meta.Key
		externalURL = meta.ExternalURL
	} else {
		blobDir := filepath.Join(s.dataDir, "blobs", shaHex[:2])
		if err := os.MkdirAll(blobDir, 0o755); err != nil {
			return protocol.AttachmentDto{}, err
		}
		blobPath := filepath.Join(blobDir, shaHex)
		storageBackend = string(blobstore.BackendLocal)
		storageKey = filepath.ToSlash(filepath.Join("blobs", shaHex[:2], shaHex))
		if _, statErr := os.Stat(blobPath); errors.Is(statErr, os.ErrNotExist) {
			if err := os.Rename(up.TempPath, blobPath); err != nil {
				raw, rErr := os.ReadFile(up.TempPath)
				if rErr != nil {
					return protocol.AttachmentDto{}, err
				}
				if _, wErr := s.writeBlobDedup(shaHex, raw); wErr != nil {
					return protocol.AttachmentDto{}, wErr
				}
				_ = os.Remove(up.TempPath)
			}
		} else {
			_ = os.Remove(up.TempPath)
		}
	}

	_ = s.store.DeleteAttachmentUpload(ctx, uploadID)
	s.uploadsMu.Lock()
	delete(s.uploadScope, uploadID)
	delete(s.uploadLocks, uploadID)
	s.uploadsMu.Unlock()

	return s.store.CreateAttachment(ctx, store.AttachmentRecord{
		ID:             protocol.NewID(protocol.IdPrefixAttachment),
		ChannelID:      cid,
		UploaderID:     actorID,
		FileName:       up.FileName,
		MimeType:       up.MimeType,
		SizeBytes:      up.TotalSize,
		SHA256Hex:      shaHex,
		StorageBackend: storageBackend,
		StorageKey:     storageKey,
		ExternalURL:    externalURL,
		ScopeKind:      scopeKind,
		ScopeID:        scopeID,
		CreatedAt:      s.clock(),
	})
}

// AuthorizeAttachmentRead checks channel & conversation/work_item read ACLs for attID.
func (s *Service) AuthorizeAttachmentRead(ctx context.Context, channelID, actorID, attID string) (store.AttachmentRecord, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return store.AttachmentRecord{}, err
	}
	att, err := s.store.GetAttachmentByID(ctx, cid, attID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AttachmentRecord{}, ErrAttachmentNotFound
		}
		return store.AttachmentRecord{}, err
	}
	canRead, err := s.eval.CanReadAttachment(ctx, cid, actorID, att)
	if err != nil {
		return store.AttachmentRecord{}, err
	}
	if !canRead {
		return store.AttachmentRecord{}, ErrForbidden
	}
	return att, nil
}

// OpenAttachmentBlob opens the attachment content stream dispatching by the record's own storage_backend.
func (s *Service) OpenAttachmentBlob(ctx context.Context, att store.AttachmentRecord) (io.ReadCloser, blobstore.ObjectMeta, error) {
	backend := blobstore.BackendKind(att.StorageBackend)
	if backend == "" {
		backend = blobstore.BackendLocal
	}
	if bs := s.getBlobStore(); bs != nil {
		rc, meta, err := bs.OpenByBackend(ctx, backend, att.StorageKey, att.ExternalURL)
		if err != nil {
			if errors.Is(err, blobstore.ErrNotFound) {
				return nil, blobstore.ObjectMeta{}, ErrAttachmentNotFound
			}
			if errors.Is(err, blobstore.ErrInvalidKey) {
				return nil, blobstore.ObjectMeta{}, ErrForbidden
			}
			return nil, blobstore.ObjectMeta{}, err
		}
		return rc, meta, nil
	}
	// Fallback local disk read when BlobStore manager is not wired (legacy tests).
	absBase, err := filepath.Abs(filepath.Join(s.dataDir, "blobs"))
	if err != nil {
		return nil, blobstore.ObjectMeta{}, err
	}
	cleanKey := filepath.FromSlash(filepath.Clean(att.StorageKey))
	absTarget, err := filepath.Abs(filepath.Join(s.dataDir, cleanKey))
	if err != nil || !strings.HasPrefix(absTarget, absBase+string(filepath.Separator)) {
		return nil, blobstore.ObjectMeta{}, ErrForbidden
	}
	f, err := os.Open(absTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, blobstore.ObjectMeta{}, ErrAttachmentNotFound
		}
		return nil, blobstore.ObjectMeta{}, err
	}
	return f, blobstore.ObjectMeta{
		Backend:   blobstore.BackendLocal,
		Key:       att.StorageKey,
		SizeBytes: att.SizeBytes,
	}, nil
}

// ResolveAttachmentRead resolves proxy vs 302 redirect using the record's own storage_backend.
func (s *Service) ResolveAttachmentRead(ctx context.Context, att store.AttachmentRecord, opts blobstore.ReadOptions) (blobstore.ReadResolution, error) {
	backend := blobstore.BackendKind(att.StorageBackend)
	if backend == "" {
		backend = blobstore.BackendLocal
	}
	if opts.ExternalURL == "" {
		opts.ExternalURL = att.ExternalURL
	}
	if opts.DownloadFilename == "" {
		opts.DownloadFilename = att.FileName
	}
	if bs := s.getBlobStore(); bs != nil {
		return bs.ResolveReadByBackend(ctx, backend, att.StorageKey, opts)
	}
	if att.ExternalURL != "" {
		return blobstore.ReadResolution{Kind: blobstore.ReadResolutionRedirectPublic, URL: att.ExternalURL}, nil
	}
	return blobstore.ReadResolution{Kind: blobstore.ReadResolutionProxy}, nil
}

func (s *Service) DownloadAttachment(ctx context.Context, channelID, actorID, attID string) (store.AttachmentRecord, *os.File, error) {
	att, err := s.AuthorizeAttachmentRead(ctx, channelID, actorID, attID)
	if err != nil {
		return store.AttachmentRecord{}, nil, err
	}
	rc, _, err := s.OpenAttachmentBlob(ctx, att)
	if err != nil {
		return store.AttachmentRecord{}, nil, err
	}
	if f, ok := rc.(*os.File); ok {
		return att, f, nil
	}
	_ = rc.Close()
	return store.AttachmentRecord{}, nil, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "attachment is stored on remote backend; use OpenAttachmentBlob or media endpoint", nil)
}

func (s *Service) writeBlobDedup(shaHex string, content []byte) (string, error) {
	blobDir := filepath.Join(s.dataDir, "blobs", shaHex[:2])
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return "", err
	}
	blobPath := filepath.Join(blobDir, shaHex)
	storageKey := filepath.ToSlash(filepath.Join("blobs", shaHex[:2], shaHex))
	if _, err := os.Stat(blobPath); err == nil {
		return storageKey, nil
	}

	tmp, err := os.CreateTemp(blobDir, shaHex+".tmp-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, blobPath); err != nil {
		if _, statErr := os.Stat(blobPath); statErr == nil {
			return storageKey, nil
		}
		return "", err
	}
	cleanup = false
	return storageKey, nil
}

func cloneRawMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		cp := make([]byte, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

func extractOptionalStringField(m map[string]json.RawMessage, key string) *string {
	raw, ok := m[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

func messageSendDigestMatches(
	existing protocol.MessageDto,
	kind protocol.MessageKind,
	bodyText string,
	threadRootID, replyToID *string,
	attachments []string,
) bool {
	if existing.Kind != kind || existing.BodyText != bodyText {
		return false
	}
	ptrEq := func(a, b *string) bool {
		as, bs := "", ""
		if a != nil {
			as = strings.TrimSpace(*a)
		}
		if b != nil {
			bs = strings.TrimSpace(*b)
		}
		return as == bs
	}
	if !ptrEq(existing.ThreadRootID, threadRootID) || !ptrEq(existing.ReplyToID, replyToID) {
		return false
	}
	var existingAtts []string
	if raw, ok := existing.PayloadJSON["attachments"]; ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &existingAtts)
	}
	normExist := store.NormalizeStringsSet(existingAtts)
	normIn := store.NormalizeStringsSet(attachments)
	if len(normExist) != len(normIn) {
		return false
	}
	for i := range normExist {
		if normExist[i] != normIn[i] {
			return false
		}
	}
	return true
}
