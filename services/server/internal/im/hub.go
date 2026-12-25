package im

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const MaxSmallGroupDMMembers = 20

// HubConfig configures the Official HubService (Friends, 1v1/Small-Group DMs, Channel Registry, Public Directory).
type HubConfig struct {
	Store             store.Store
	LicensePrivateKey ed25519.PrivateKey
	LicenseKeyID      string
	IssuerURL         string
	Clock             func() int64
	DMBroadcaster     DMBroadcaster
}

// HubService implements denv-official control-plane social & registry endpoints.
type HubService struct {
	store         store.Store
	cfg           HubConfig
	wiringMu      sync.RWMutex
	dmBroadcaster DMBroadcaster
}

func NewHubService(cfg HubConfig) (*HubService, error) {
	if cfg.Store == nil {
		return nil, errors.New("im: HubService requires non-nil store")
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.IssuerURL == "" {
		cfg.IssuerURL = "https://official.tinadec.dev"
	}
	if cfg.LicenseKeyID == "" {
		cfg.LicenseKeyID = "official_license_1"
	}
	return &HubService{
		store:         cfg.Store,
		cfg:           cfg,
		dmBroadcaster: cfg.DMBroadcaster,
	}, nil
}

func (h *HubService) SetDMBroadcaster(b DMBroadcaster) {
	h.wiringMu.Lock()
	h.dmBroadcaster = b
	h.wiringMu.Unlock()
}

func (h *HubService) getDMBroadcaster() DMBroadcaster {
	h.wiringMu.RLock()
	b := h.dmBroadcaster
	h.wiringMu.RUnlock()
	return b
}

func (h *HubService) ensureOfficialMode() error {
	if h.store.Mode() != protocol.HostModeOfficialCloud {
		return newIMError(ErrNotFound.HTTPStatus, ErrNotFound.Code, "official hub endpoint is unavailable in selfhost mode", store.ErrUnsupportedMode)
	}
	return nil
}

func mapHubStoreErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, store.ErrUnsupportedMode):
		return newIMError(ErrNotFound.HTTPStatus, ErrNotFound.Code, "official hub endpoint is unavailable in selfhost mode", err)
	case errors.Is(err, store.ErrCannotFriendSelf):
		return ErrCannotFriendSelf
	case errors.Is(err, store.ErrUserBlocked):
		return ErrUserBlocked
	case errors.Is(err, store.ErrDuplicate):
		return ErrConflict
	case errors.Is(err, store.ErrConflict):
		return ErrConflict
	case errors.Is(err, store.ErrPayloadTooLarge):
		return ErrPayloadTooLarge
	case errors.Is(err, store.ErrNotFound):
		return ErrNotFound
	default:
		return err
	}
}

// --- Friends ---

func (h *HubService) ListFriends(ctx context.Context, actorUserID string) (protocol.FriendsListResponse, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.FriendsListResponse{}, ErrUnauthorized
	}
	data, err := h.store.ListFriends(ctx, actorUserID)
	if err != nil {
		return protocol.FriendsListResponse{}, mapHubStoreErr(err)
	}
	return protocol.FriendsListResponse{
		Friends:          nonNilSlice(data.Friends),
		IncomingRequests: nonNilSlice(data.IncomingRequests),
		OutgoingRequests: nonNilSlice(data.OutgoingRequests),
		Blocked:          nonNilSlice(data.Blocked),
	}, nil
}

func (h *HubService) CreateFriendRequest(ctx context.Context, actorUserID string, req protocol.FriendRequestCreateRequest) (protocol.FriendRequestDto, bool, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.FriendRequestDto{}, false, ErrUnauthorized
	}
	targetIdent := strings.TrimSpace(req.TargetIdentifier)
	if targetIdent == "" {
		return protocol.FriendRequestDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "target_identifier is required", nil)
	}

	var targetUser store.UserRecord
	var err error
	if strings.HasPrefix(targetIdent, protocol.IdPrefixUser) {
		targetUser, err = h.store.GetUserByID(ctx, targetIdent)
		if errors.Is(err, store.ErrNotFound) {
			targetUser, err = h.store.GetUserByIdentifier(ctx, targetIdent)
		}
	} else {
		targetUser, err = h.store.GetUserByIdentifier(ctx, targetIdent)
	}
	if err != nil {
		return protocol.FriendRequestDto{}, false, mapHubStoreErr(err)
	}

	if targetUser.ID == actorUserID {
		return protocol.FriendRequestDto{}, false, ErrCannotFriendSelf
	}

	dto, dedup, err := h.store.CreateOrDedupFriendRequest(
		ctx,
		actorUserID,
		targetUser.ID,
		protocol.NewID(protocol.IdPrefixRequest),
		h.cfg.Clock(),
	)
	if err != nil {
		return protocol.FriendRequestDto{}, false, mapHubStoreErr(err)
	}
	return dto, dedup, nil
}

func (h *HubService) UpdateFriendRequest(ctx context.Context, actorUserID, reqID string, req protocol.FriendRequestUpdateRequest) (protocol.FriendRequestDto, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.FriendRequestDto{}, ErrUnauthorized
	}
	if strings.TrimSpace(reqID) == "" || !req.Action.Valid() {
		return protocol.FriendRequestDto{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "valid friend request id and action are required", nil)
	}
	dto, err := h.store.UpdateFriendRequest(ctx, reqID, actorUserID, req.Action, h.cfg.Clock())
	if err != nil {
		return protocol.FriendRequestDto{}, mapHubStoreErr(err)
	}
	return dto, nil
}

// --- 1v1 & Small-Group DMs ---

func (h *HubService) ListDMs(ctx context.Context, actorUserID string) (protocol.DmListResponse, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.DmListResponse{}, ErrUnauthorized
	}
	items, err := h.store.ListDmConversations(ctx, actorUserID)
	if err != nil {
		return protocol.DmListResponse{}, mapHubStoreErr(err)
	}
	return protocol.DmListResponse{Items: nonNilSlice(items)}, nil
}

func (h *HubService) CreateDM(ctx context.Context, actorUserID string, req protocol.CreateDmRequest) (protocol.DmConversationDto, bool, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.DmConversationDto{}, false, ErrUnauthorized
	}
	kind := protocol.DmKindDirect
	if req.Kind != nil {
		kind = *req.Kind
	}
	if !kind.Valid() {
		return protocol.DmConversationDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid dm kind", nil)
	}

	rawMembers := make([]string, 0, 1+len(req.MemberUserIds))
	rawMembers = append(rawMembers, actorUserID)
	for _, id := range req.MemberUserIds {
		trimmed := strings.TrimSpace(id)
		if trimmed != "" {
			rawMembers = append(rawMembers, trimmed)
		}
	}
	members := store.NormalizeStringsSet(rawMembers)

	switch kind {
	case protocol.DmKindDirect:
		if len(members) != 2 {
			return protocol.DmConversationDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "direct DM requires exactly 2 unique members", nil)
		}
	case protocol.DmKindSmallGroup:
		if len(members) < 2 || len(members) > MaxSmallGroupDMMembers {
			return protocol.DmConversationDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "small_group DM requires between 2 and 20 unique members", nil)
		}
	}

	for _, uid := range members {
		if _, err := h.store.GetUserByID(ctx, uid); err != nil {
			return protocol.DmConversationDto{}, false, mapHubStoreErr(err)
		}
	}

	dto, dedup, err := h.store.CreateDmConversationIdempotent(
		ctx,
		kind,
		members,
		protocol.NewID(protocol.IdPrefixDMConversation),
		h.cfg.Clock(),
	)
	if err != nil {
		return protocol.DmConversationDto{}, false, mapHubStoreErr(err)
	}
	return dto, dedup, nil
}

func (h *HubService) ListDMMessages(ctx context.Context, actorUserID, dmID string, afterSeq, beforeSeq *int64, limit int) (protocol.DmMessagesPageResponse, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.DmMessagesPageResponse{}, ErrUnauthorized
	}
	if afterSeq != nil && *afterSeq < 0 {
		return protocol.DmMessagesPageResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "after_seq must be >= 0", nil)
	}
	if beforeSeq != nil && *beforeSeq < 0 {
		return protocol.DmMessagesPageResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "before_seq must be >= 0", nil)
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	if _, err := h.store.GetDmConversation(ctx, dmID); err != nil {
		return protocol.DmMessagesPageResponse{}, mapHubStoreErr(err)
	}
	isMember, err := h.store.IsDmMember(ctx, dmID, actorUserID)
	if err != nil {
		return protocol.DmMessagesPageResponse{}, mapHubStoreErr(err)
	}
	if !isMember {
		return protocol.DmMessagesPageResponse{}, ErrForbidden
	}

	page, err := h.store.ListDmMessages(ctx, dmID, afterSeq, beforeSeq, limit)
	if err != nil {
		return protocol.DmMessagesPageResponse{}, mapHubStoreErr(err)
	}
	return page, nil
}

// SendDMMessageRequest models POST /api/v1/dms/{id}/messages and WS im.send with scope="dm".
type SendDMMessageRequest struct {
	ClientMsgID string                     `json:"client_msg_id"`
	Kind        protocol.DmMessageKind     `json:"kind"`
	BodyJSON    map[string]json.RawMessage `json:"body_json"`
	Body        *string                    `json:"body,omitempty"`
}

func (h *HubService) SendDMMessage(ctx context.Context, actorUserID, dmID string, req SendDMMessageRequest) (protocol.DmMessageDto, bool, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.DmMessageDto{}, false, ErrUnauthorized
	}
	if strings.TrimSpace(req.ClientMsgID) == "" {
		req.ClientMsgID = protocol.NewID("cmsg_")
	}
	if req.Kind == "" {
		req.Kind = protocol.DmMessageKindText
	}
	if !req.Kind.Valid() {
		return protocol.DmMessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid dm message kind", nil)
	}

	conv, err := h.store.GetDmConversation(ctx, dmID)
	if err != nil {
		return protocol.DmMessageDto{}, false, mapHubStoreErr(err)
	}
	isMember, err := h.store.IsDmMember(ctx, dmID, actorUserID)
	if err != nil {
		return protocol.DmMessageDto{}, false, mapHubStoreErr(err)
	}
	if !isMember {
		return protocol.DmMessageDto{}, false, ErrForbidden
	}

	bodyMap := req.BodyJSON
	if len(bodyMap) == 0 && req.Body != nil {
		rawText, err := json.Marshal(*req.Body)
		if err != nil {
			return protocol.DmMessageDto{}, false, err
		}
		bodyMap = map[string]json.RawMessage{
			"text": rawText,
		}
	}
	bodyStr, err := store.MarshalJSONString(bodyMap, "{}")
	if err != nil {
		return protocol.DmMessageDto{}, false, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid body_json", err)
	}
	if len(bodyStr) > store.DMMessageBodyMaxBytes {
		return protocol.DmMessageDto{}, false, ErrPayloadTooLarge
	}

	dto, dedup, err := h.store.InsertDmMessageIdempotent(ctx, store.DMMessageRecord{
		ID:          protocol.NewID(protocol.IdPrefixDMMessage),
		DMID:        dmID,
		SenderID:    actorUserID,
		ClientMsgID: strings.TrimSpace(req.ClientMsgID),
		Kind:        req.Kind,
		BodyJSON:    bodyMap,
		CreatedAt:   h.cfg.Clock(),
	})
	if err != nil {
		return protocol.DmMessageDto{}, false, mapHubStoreErr(err)
	}

	if dmBcast := h.getDMBroadcaster(); !dedup && dmBcast != nil {
		memberIDs := make([]string, 0, len(conv.Members))
		for _, m := range conv.Members {
			memberIDs = append(memberIDs, m.UserID)
		}
		dmBcast.BroadcastDMMessage(dmID, memberIDs, dto)
	}
	return dto, dedup, nil
}

func (h *HubService) UpdateDMReadAck(ctx context.Context, actorUserID, dmID string, readSeq int64) (int64, error) {
	if strings.TrimSpace(actorUserID) == "" {
		return 0, ErrUnauthorized
	}
	if readSeq < 0 {
		return 0, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "read_seq must be >= 0", nil)
	}
	conv, err := h.store.GetDmConversation(ctx, dmID)
	if err != nil {
		return 0, mapHubStoreErr(err)
	}
	member := false
	for _, m := range conv.Members {
		if m.UserID == actorUserID {
			member = true
			break
		}
	}
	if !member {
		return 0, ErrForbidden
	}
	saved, err := h.store.UpdateDmReadAck(ctx, dmID, actorUserID, readSeq)
	if err != nil {
		return 0, mapHubStoreErr(err)
	}
	if dmBcast := h.getDMBroadcaster(); dmBcast != nil {
		memberIDs := make([]string, 0, len(conv.Members))
		for _, m := range conv.Members {
			memberIDs = append(memberIDs, m.UserID)
		}
		dmBcast.BroadcastDMReadAck(dmID, actorUserID, memberIDs, saved)
	}
	return saved, nil
}

// --- Channel Registry & Public Directory ---

func (h *HubService) RegisterChannel(ctx context.Context, actorUserID string, req protocol.RegisterChannelRequest) (protocol.RegisterChannelResponse, error) {
	if err := h.ensureOfficialMode(); err != nil {
		return protocol.RegisterChannelResponse{}, err
	}
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.RegisterChannelResponse{}, ErrUnauthorized
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || !req.HostMode.Valid() {
		return protocol.RegisterChannelResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel name and valid host_mode are required", nil)
	}

	channelSecret, err := randomPrefixedHex("csec_", 24)
	if err != nil {
		return protocol.RegisterChannelResponse{}, err
	}
	secretSum := sha256.Sum256([]byte(channelSecret))
	secretHash := hex.EncodeToString(secretSum[:])

	nowMs := h.cfg.Clock()
	desc := ""
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	endpointURL := ""
	if req.EndpointURL != nil {
		endpointURL = strings.TrimSpace(*req.EndpointURL)
	}
	isPublic := false
	if req.IsPublicListed != nil {
		isPublic = *req.IsPublicListed
	}

	rec := store.RegisteredChannelRecord{
		ID:                protocol.NewID(protocol.IdPrefixChannel),
		OwnerUserID:       actorUserID,
		HostMode:          req.HostMode,
		Name:              name,
		Description:       desc,
		EndpointURL:       endpointURL,
		IsPublicListed:    isPublic,
		ChannelSecretHash: secretHash,
		PlanTier:          protocol.PlanTierFree,
		MaxMembers:        license.DefaultFreeMaxMembers,
		MaxWorkerDevices:  license.DefaultFreeMaxWorkerDevices,
		RelayEnabled:      false,
		AllowLocalAuth:    false,
		GraceDays:         license.DefaultGraceDays,
		CreatedAt:         nowMs,
		UpdatedAt:         nowMs,
	}

	saved, err := h.store.RegisterChannel(ctx, rec)
	if err != nil {
		return protocol.RegisterChannelResponse{}, mapHubStoreErr(err)
	}

	var quotaJWT string
	if len(h.cfg.LicensePrivateKey) == ed25519.PrivateKeySize {
		quotaJWT, _, err = license.IssueQuotaToken(saved, nowMs, h.cfg.IssuerURL, h.cfg.LicensePrivateKey, h.cfg.LicenseKeyID)
		if err != nil {
			return protocol.RegisterChannelResponse{}, mapLicenseOrPermErr(err)
		}
	}

	return protocol.RegisterChannelResponse{
		Channel:       saved.ToDto(),
		ChannelSecret: channelSecret,
		QuotaTokenJWT: quotaJWT,
	}, nil
}

func (h *HubService) Heartbeat(ctx context.Context, channelID, headerSecret string, req protocol.ChannelHeartbeatRequest) (protocol.ChannelHeartbeatResponse, error) {
	if err := h.ensureOfficialMode(); err != nil {
		return protocol.ChannelHeartbeatResponse{}, err
	}
	secret := strings.TrimSpace(headerSecret)
	if req.ChannelSecret != nil && strings.TrimSpace(*req.ChannelSecret) != "" {
		secret = strings.TrimSpace(*req.ChannelSecret)
	}
	if secret == "" {
		return protocol.ChannelHeartbeatResponse{}, ErrInvalidChannelSecret
	}

	rec, err := h.store.GetRegisteredChannel(ctx, channelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ChannelHeartbeatResponse{}, ErrChannelNotFound
		}
		return protocol.ChannelHeartbeatResponse{}, mapHubStoreErr(err)
	}

	sum := sha256.Sum256([]byte(secret))
	sumHex := hex.EncodeToString(sum[:])
	if len(sumHex) != len(rec.ChannelSecretHash) || subtle.ConstantTimeCompare([]byte(sumHex), []byte(rec.ChannelSecretHash)) != 1 {
		return protocol.ChannelHeartbeatResponse{}, ErrInvalidChannelSecret
	}

	nowMs := h.cfg.Clock()
	if rec.InstancePubkeyHex != "" && !strings.EqualFold(rec.InstancePubkeyHex, strings.TrimSpace(req.InstancePubkeyHex)) {
		return protocol.ChannelHeartbeatResponse{}, mapLicenseOrPermErr(license.ErrLicenseBindingMismatch)
	}
	updated, err := h.store.UpdateChannelHeartbeat(ctx, channelID, strings.TrimSpace(req.InstancePubkeyHex), req.ReportedMembers, req.ReportedWorkers, nowMs)
	if err != nil {
		return protocol.ChannelHeartbeatResponse{}, mapHubStoreErr(err)
	}

	if len(h.cfg.LicensePrivateKey) != ed25519.PrivateKeySize {
		return protocol.ChannelHeartbeatResponse{}, errors.New("im: LicensePrivateKey is not configured on Official HubService")
	}
	quotaJWT, policy, err := license.IssueQuotaToken(updated, nowMs, h.cfg.IssuerURL, h.cfg.LicensePrivateKey, h.cfg.LicenseKeyID)
	if err != nil {
		return protocol.ChannelHeartbeatResponse{}, mapLicenseOrPermErr(err)
	}
	return protocol.ChannelHeartbeatResponse{
		QuotaTokenJWT: quotaJWT,
		Policy:        policy,
	}, nil
}

func (h *HubService) IssueLicenseFile(ctx context.Context, actorUserID, channelID, instancePubkeyHex string) (protocol.LicensePolicy, error) {
	if err := h.ensureOfficialMode(); err != nil {
		return protocol.LicensePolicy{}, err
	}
	if strings.TrimSpace(actorUserID) == "" {
		return protocol.LicensePolicy{}, ErrUnauthorized
	}

	rec, err := h.store.GetRegisteredChannel(ctx, channelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.LicensePolicy{}, ErrChannelNotFound
		}
		return protocol.LicensePolicy{}, mapHubStoreErr(err)
	}
	if rec.OwnerUserID != actorUserID {
		return protocol.LicensePolicy{}, ErrForbidden
	}
	if len(h.cfg.LicensePrivateKey) != ed25519.PrivateKeySize {
		return protocol.LicensePolicy{}, errors.New("im: LicensePrivateKey is not configured on Official HubService")
	}

	pol, err := license.IssueOfflineLicenseFile(rec, instancePubkeyHex, h.cfg.Clock(), h.cfg.LicensePrivateKey, h.cfg.LicenseKeyID)
	if err != nil {
		return protocol.LicensePolicy{}, mapLicenseOrPermErr(err)
	}
	return pol, nil
}

func (h *HubService) SearchPublicDirectory(ctx context.Context, q string, kind protocol.DirectoryKind, cursor string, limit int) (protocol.PublicDirectoryResponse, error) {
	if err := h.ensureOfficialMode(); err != nil {
		return protocol.PublicDirectoryResponse{}, err
	}
	if kind == "" {
		kind = protocol.DirectoryKindAll
	}
	if !kind.Valid() {
		return protocol.PublicDirectoryResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid directory kind", nil)
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 100 {
		limit = 100
	}

	res, err := h.store.SearchPublicDirectory(ctx, q, kind, cursor, limit)
	if err != nil {
		return protocol.PublicDirectoryResponse{}, mapHubStoreErr(err)
	}
	return protocol.PublicDirectoryResponse{
		Channels:   nonNilSlice(res.Channels),
		Agents:     nonNilSlice(res.Agents),
		NextCursor: res.NextCursor,
	}, nil
}

func randomPrefixedHex(prefix string, numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
