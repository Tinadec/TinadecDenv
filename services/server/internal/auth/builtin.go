package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	DefaultAccessTTL  = 15 * time.Minute
	DefaultRefreshTTL = 30 * 24 * time.Hour
	DefaultTicketTTL  = 5 * time.Minute
)

// SessionLifecycleHook receives session creation, rotation, revocation, and replay events
// so the server's user_sessions registry, invalidation cache, and realtime gateways stay in sync.
type SessionLifecycleHook interface {
	OnSessionCreated(ctx context.Context, sess store.AuthSessionRecord, sessionVersion int)
	OnSessionRotated(ctx context.Context, oldSessionID string, newSess store.AuthSessionRecord, sessionVersion int)
	OnSessionRevoked(ctx context.Context, sessionID, tokenFamilyID string)
	OnRefreshTokenReused(ctx context.Context, refreshTokenHash string)
}

// SessionValidatorFunc verifies live session state (exists, unexpired, unrevoked, matching session_version).
type SessionValidatorFunc func(ctx context.Context, sessionID string, sessionVersion int) error

// BuiltInConfig configures BuiltInAuthProvider for Official Hub or Enterprise SelfHost.
type BuiltInConfig struct {
	Issuer          string
	ChannelID       string
	EnrollInChannel bool
	AccessTTL       time.Duration
	RefreshTTL      time.Duration
	TicketTTL       time.Duration
	OfficialJWKS    []JWK
	OfficialIssuer  string
	Clock           Clock
}

// BuiltInAuthProvider implements AuthProvider using store.AuthStore (and optional
// store.ChannelStore for Enterprise allow_local_auth=true channel enrollment).
type BuiltInAuthProvider struct {
	authStore    store.AuthStore
	channelStore store.ChannelStore
	kv           store.InstanceStateStore
	key          *SigningKey
	cfg          BuiltInConfig
	gate         LocalAuthGate

	hookMu           sync.RWMutex
	sessionValidator SessionValidatorFunc
	lifecycleHook    SessionLifecycleHook
}

func NewBuiltInAuthProvider(
	authStore store.AuthStore,
	channelStore store.ChannelStore,
	kv store.InstanceStateStore,
	key *SigningKey,
	cfg BuiltInConfig,
	gate LocalAuthGate,
) (*BuiltInAuthProvider, error) {
	if authStore == nil {
		return nil, errors.New("auth: authStore is required")
	}
	if cfg.Issuer == "" {
		cfg.Issuer = "https://official.tinadec.dev"
	}
	if cfg.AccessTTL <= 0 {
		cfg.AccessTTL = DefaultAccessTTL
	}
	if cfg.RefreshTTL <= 0 {
		cfg.RefreshTTL = DefaultRefreshTTL
	}
	if cfg.TicketTTL <= 0 {
		cfg.TicketTTL = DefaultTicketTTL
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if key == nil {
		var err error
		key, err = LoadOrCreateSigningKey(context.Background(), kv, "auth_signing_key", "", cfg.Clock().UnixMilli())
		if err != nil {
			return nil, err
		}
	}
	return &BuiltInAuthProvider{
		authStore:    authStore,
		channelStore: channelStore,
		kv:           kv,
		key:          key,
		cfg:          cfg,
		gate:         gate,
	}, nil
}

func (p *BuiltInAuthProvider) now() time.Time {
	return p.cfg.Clock()
}

func (p *BuiltInAuthProvider) checkLocalGate(ctx context.Context) error {
	if p.gate != nil && !p.gate.AllowLocalAuth(ctx) {
		return ErrLocalAuthDisabled
	}
	return nil
}

func isSSOUserOrSession(userRec store.UserRecord, sess store.AuthSessionRecord) bool {
	return strings.HasPrefix(sess.TokenFamilyID, "fam_sso_") || userRec.PasswordHash == ""
}

func (p *BuiltInAuthProvider) resolveChannelScope(ctx context.Context) (channelID string, maxMembers int32) {
	channelID = p.cfg.ChannelID
	if ep, ok := p.gate.(EnterprisePolicyGate); ok {
		if cid := ep.BoundChannelID(ctx); cid != "" {
			channelID = cid
		}
		maxMembers = ep.MaxMembers(ctx)
	}
	return channelID, maxMembers
}

// SigningKey returns the active Ed25519 signing key.
func (p *BuiltInAuthProvider) SigningKey() *SigningKey {
	return p.key
}

// SetSessionValidator wires an external live session validator (e.g., user_sessions + invalidation cache).
func (p *BuiltInAuthProvider) SetSessionValidator(fn SessionValidatorFunc) {
	p.hookMu.Lock()
	p.sessionValidator = fn
	p.hookMu.Unlock()
}

// SetSessionLifecycleHook wires lifecycle notifications for user_sessions sync and WS/SSE eviction.
func (p *BuiltInAuthProvider) SetSessionLifecycleHook(h SessionLifecycleHook) {
	p.hookMu.Lock()
	p.lifecycleHook = h
	p.hookMu.Unlock()
}

func (p *BuiltInAuthProvider) getSessionValidator() SessionValidatorFunc {
	p.hookMu.RLock()
	fn := p.sessionValidator
	p.hookMu.RUnlock()
	return fn
}

func (p *BuiltInAuthProvider) getLifecycleHook() SessionLifecycleHook {
	p.hookMu.RLock()
	h := p.lifecycleHook
	p.hookMu.RUnlock()
	return h
}

// ValidateSession enforces live session checks (exists, unexpired, not revoked, matching session_version).
func (p *BuiltInAuthProvider) ValidateSession(ctx context.Context, sessionID string, sessionVersion int) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ErrUnauthorized
	}
	if fn := p.getSessionValidator(); fn != nil {
		if err := fn(ctx, sessionID, sessionVersion); err != nil {
			return ErrUnauthorized
		}
	}
	sess, err := p.authStore.GetAuthSessionByID(ctx, sessionID)
	if err != nil {
		return ErrUnauthorized
	}
	if sess.RevokedAt != nil || sess.ExpiresAt < p.now().UnixMilli() {
		return ErrUnauthorized
	}
	return nil
}

func (p *BuiltInAuthProvider) JWKS(ctx context.Context) (protocol.JwksResponse, error) {
	if err := p.checkLocalGate(ctx); err != nil {
		return protocol.JwksResponse{}, err
	}
	return protocol.JwksResponse{
		Keys: []protocol.JwkDto{p.key.JWK()},
	}, nil
}

func (p *BuiltInAuthProvider) Register(ctx context.Context, req protocol.RegisterRequest) (protocol.AuthResponse, error) {
	return p.RegisterWithDevice(ctx, req, "dev_web", "web", protocol.ClientKindWeb)
}

func (p *BuiltInAuthProvider) RegisterWithDevice(
	ctx context.Context,
	req protocol.RegisterRequest,
	deviceID, deviceName string,
	clientKind protocol.ClientKind,
) (protocol.AuthResponse, error) {
	if err := p.checkLocalGate(ctx); err != nil {
		return protocol.AuthResponse{}, err
	}
	handle := strings.TrimSpace(req.Handle)
	if err := ValidateHandle(handle); err != nil {
		return protocol.AuthResponse{}, err
	}
	email, err := NormalizeAndValidateEmail(req.Email)
	if err != nil {
		return protocol.AuthResponse{}, err
	}
	if err := ValidatePassword(req.Password); err != nil {
		return protocol.AuthResponse{}, err
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = handle
	}
	if deviceID == "" {
		deviceID = "dev_web"
	}
	if deviceName == "" {
		deviceName = "web"
	}
	if normKind, ok := protocol.NormalizeClientKind(clientKind); ok {
		clientKind = normKind
	} else {
		clientKind = protocol.ClientKindWeb
	}

	channelID, maxMembers := p.resolveChannelScope(ctx)
	limit := maxMembers
	if limit <= 0 {
		limit = 10
	}
	if p.cfg.EnrollInChannel && channelID != "" && p.channelStore != nil {
		cnt, cntErr := p.channelStore.CountChannelMembers(ctx, channelID)
		if cntErr != nil {
			return protocol.AuthResponse{}, cntErr
		}
		if cnt >= limit {
			return protocol.AuthResponse{}, ErrMemberQuotaExceeded
		}
	}

	pwHash, err := HashPassword(req.Password)
	if err != nil {
		return protocol.AuthResponse{}, err
	}

	nowMs := p.now().UnixMilli()
	userRec := store.UserRecord{
		ID:            protocol.NewID(protocol.IdPrefixUser),
		Handle:        handle,
		Email:         email,
		EmailVerified: false,
		PasswordHash:  pwHash,
		DisplayName:   displayName,
		AvatarURL:     "",
		StatusText:    "",
		State:         protocol.UserStateActive,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}

	created, err := p.authStore.CreateUser(ctx, userRec)
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			return protocol.AuthResponse{}, ErrDuplicateUser
		}
		return protocol.AuthResponse{}, err
	}

	if p.cfg.EnrollInChannel && channelID != "" && p.channelStore != nil {
		limit := maxMembers
		if limit <= 0 {
			limit = 10
		}
		_, _, joinErr := p.channelStore.JoinChannelWithQuotaCheck(ctx, channelID, "", store.ChannelMemberRecord{
			ChannelID:   channelID,
			UserID:      created.ID,
			Handle:      created.Handle,
			DisplayName: created.DisplayName,
			AvatarURL:   created.AvatarURL,
			BaseRole:    protocol.BaseRoleMember,
			RoleTagIDs:  []string{},
			JoinedAt:    nowMs,
			UpdatedAt:   nowMs,
		}, limit, nowMs)
		if joinErr != nil {
			if errors.Is(joinErr, store.ErrMemberQuotaExceeded) {
				return protocol.AuthResponse{}, ErrMemberQuotaExceeded
			}
			return protocol.AuthResponse{}, joinErr
		}
	}

	return p.issueSessionAndTokens(ctx, created, deviceID, deviceName, clientKind, channelID)
}

func (p *BuiltInAuthProvider) Login(ctx context.Context, req protocol.LoginRequest) (protocol.AuthResponse, error) {
	if err := p.checkLocalGate(ctx); err != nil {
		return protocol.AuthResponse{}, err
	}
	identifier := strings.TrimSpace(req.Identifier)
	if identifier == "" || req.Password == nil || *req.Password == "" {
		return protocol.AuthResponse{}, ErrInvalidCredentials
	}
	if req.DeviceID == "" {
		return protocol.AuthResponse{}, newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "device_id is required", nil)
	}
	if normKind, ok := protocol.NormalizeClientKind(req.ClientKind); ok {
		req.ClientKind = normKind
	} else {
		return protocol.AuthResponse{}, newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid client_kind", nil)
	}

	userRec, err := p.authStore.GetUserByIdentifier(ctx, identifier)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// Perform constant-time dummy verification work to mitigate timing side-channels.
			_, _ = VerifyPassword(*req.Password, "$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
			return protocol.AuthResponse{}, ErrInvalidCredentials
		}
		return protocol.AuthResponse{}, err
	}

	ok, verErr := VerifyPassword(*req.Password, userRec.PasswordHash)
	if verErr != nil || !ok {
		return protocol.AuthResponse{}, ErrInvalidCredentials
	}
	if userRec.State == protocol.UserStateSuspended {
		return protocol.AuthResponse{}, ErrInvalidCredentials
	}

	channelID, maxMembers := p.resolveChannelScope(ctx)
	if p.cfg.EnrollInChannel && channelID != "" && p.channelStore != nil {
		if _, memErr := p.channelStore.GetChannelMember(ctx, channelID, userRec.ID); memErr != nil {
			if !errors.Is(memErr, store.ErrNotFound) {
				return protocol.AuthResponse{}, memErr
			}
			limit := maxMembers
			if limit <= 0 {
				limit = 10
			}
			nowMs := p.now().UnixMilli()
			if _, _, joinErr := p.channelStore.JoinChannelWithQuotaCheck(ctx, channelID, "", store.ChannelMemberRecord{
				ChannelID:   channelID,
				UserID:      userRec.ID,
				Handle:      userRec.Handle,
				DisplayName: userRec.DisplayName,
				AvatarURL:   userRec.AvatarURL,
				BaseRole:    protocol.BaseRoleMember,
				RoleTagIDs:  []string{},
				JoinedAt:    nowMs,
				UpdatedAt:   nowMs,
			}, limit, nowMs); joinErr != nil {
				if errors.Is(joinErr, store.ErrMemberQuotaExceeded) {
					return protocol.AuthResponse{}, ErrMemberQuotaExceeded
				}
				return protocol.AuthResponse{}, joinErr
			}
		}
	}

	deviceName := req.DeviceName
	if deviceName == "" {
		deviceName = req.DeviceID
	}
	return p.issueSessionAndTokens(ctx, userRec, req.DeviceID, deviceName, req.ClientKind, channelID)
}

func (p *BuiltInAuthProvider) Refresh(ctx context.Context, req protocol.RefreshRequest) (protocol.AuthResponse, error) {
	if strings.TrimSpace(req.RefreshToken) == "" {
		return protocol.AuthResponse{}, ErrInvalidRefreshToken
	}

	nowTime := p.now()
	nowMs := nowTime.UnixMilli()
	placeholderRT, err := NewOpaqueRefreshToken()
	if err != nil {
		return protocol.AuthResponse{}, err
	}
	placeholderSessID := protocol.NewID(protocol.IdPrefixSession)
	reqDeviceID := strings.TrimSpace(req.DeviceID)
	initDeviceID := reqDeviceID
	if initDeviceID == "" {
		initDeviceID = "dev_unknown"
	}

	placeholderSess := store.AuthSessionRecord{
		ID:               placeholderSessID,
		RefreshTokenHash: HashRefreshToken(placeholderRT),
		DeviceID:         initDeviceID,
		DeviceName:       initDeviceID,
		ClientKind:       protocol.ClientKindMygoDesktop,
		ExpiresAt:        nowMs + p.cfg.RefreshTTL.Milliseconds(),
		CreatedAt:        nowMs,
	}

	// RotateAuthSession returns oldSess (with the authoritative UserID, TokenFamilyID, and device metadata).
	oldHash := HashRefreshToken(req.RefreshToken)
	oldSess, err := p.authStore.RotateAuthSession(ctx, oldHash, placeholderSess, nowMs)
	if err != nil {
		if errors.Is(err, store.ErrRefreshTokenReused) {
			if hook := p.getLifecycleHook(); hook != nil {
				hook.OnRefreshTokenReused(ctx, oldHash)
			}
			return protocol.AuthResponse{}, ErrRefreshTokenReused
		}
		if errors.Is(err, store.ErrInvalidRefreshToken) || errors.Is(err, store.ErrNotFound) {
			return protocol.AuthResponse{}, ErrInvalidRefreshToken
		}
		return protocol.AuthResponse{}, err
	}

	userRec, err := p.authStore.GetUserByID(ctx, oldSess.UserID)
	if err != nil {
		_ = p.authStore.RevokeAuthSession(ctx, placeholderSessID, "", nowMs)
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AuthResponse{}, ErrInvalidRefreshToken
		}
		return protocol.AuthResponse{}, err
	}
	if userRec.State == protocol.UserStateSuspended {
		_ = p.authStore.RevokeAuthSession(ctx, placeholderSessID, "", nowMs)
		return protocol.AuthResponse{}, ErrUnauthorized
	}
	if gateErr := p.checkLocalGate(ctx); gateErr != nil && !isSSOUserOrSession(userRec, oldSess) {
		_ = p.authStore.RevokeAuthSession(ctx, placeholderSessID, "", nowMs)
		return protocol.AuthResponse{}, gateErr
	}

	resolvedDeviceID := reqDeviceID
	if resolvedDeviceID == "" {
		resolvedDeviceID = oldSess.DeviceID
	}
	if resolvedDeviceID == "" {
		resolvedDeviceID = "dev_unknown"
	}
	resolvedDeviceName := oldSess.DeviceName
	if reqDeviceID != "" && oldSess.DeviceID != "" && reqDeviceID != oldSess.DeviceID {
		resolvedDeviceName = reqDeviceID
	}
	if resolvedDeviceName == "" {
		resolvedDeviceName = resolvedDeviceID
	}
	resolvedClientKind, ok := protocol.NormalizeClientKind(oldSess.ClientKind)
	if !ok {
		resolvedClientKind = protocol.ClientKindMygoDesktop
	}

	finalSessID := placeholderSessID
	finalRT := placeholderRT
	finalSessRecord := placeholderSess
	finalSessRecord.UserID = oldSess.UserID
	finalSessRecord.TokenFamilyID = oldSess.TokenFamilyID
	finalSessRecord.DeviceID = resolvedDeviceID
	finalSessRecord.DeviceName = resolvedDeviceName
	finalSessRecord.ClientKind = resolvedClientKind
	if placeholderSess.DeviceID != resolvedDeviceID ||
		placeholderSess.DeviceName != resolvedDeviceName ||
		placeholderSess.ClientKind != resolvedClientKind {
		finalRT, err = NewOpaqueRefreshToken()
		if err != nil {
			return protocol.AuthResponse{}, err
		}
		finalSessID = protocol.NewID(protocol.IdPrefixSession)
		finalSess := store.AuthSessionRecord{
			ID:               finalSessID,
			UserID:           oldSess.UserID,
			TokenFamilyID:    oldSess.TokenFamilyID,
			RefreshTokenHash: HashRefreshToken(finalRT),
			DeviceID:         resolvedDeviceID,
			DeviceName:       resolvedDeviceName,
			ClientKind:       resolvedClientKind,
			ExpiresAt:        nowMs + p.cfg.RefreshTTL.Milliseconds(),
			CreatedAt:        nowMs,
		}
		if _, rErr := p.authStore.RotateAuthSession(ctx, placeholderSess.RefreshTokenHash, finalSess, nowMs); rErr != nil {
			if errors.Is(rErr, store.ErrRefreshTokenReused) {
				if hook := p.getLifecycleHook(); hook != nil {
					hook.OnRefreshTokenReused(ctx, placeholderSess.RefreshTokenHash)
				}
				return protocol.AuthResponse{}, ErrRefreshTokenReused
			}
			return protocol.AuthResponse{}, rErr
		}
		finalSessRecord = finalSess
	}

	const sessionVersion = 1
	if hook := p.getLifecycleHook(); hook != nil {
		hook.OnSessionRotated(ctx, oldSess.ID, finalSessRecord, sessionVersion)
	}

	channelID, _ := p.resolveChannelScope(ctx)
	accessJWT, err := p.mintAccessJWT(userRec, finalSessID, resolvedDeviceID, channelID, sessionVersion, nowTime)
	if err != nil {
		return protocol.AuthResponse{}, err
	}

	return protocol.AuthResponse{
		AccessToken:  accessJWT,
		RefreshToken: finalRT,
		ExpiresIn:    int64(p.cfg.AccessTTL.Seconds()),
		User:         userRec.ToDto(),
	}, nil
}

func (p *BuiltInAuthProvider) Logout(ctx context.Context, principal *Principal, req protocol.LogoutRequest) (protocol.LogoutResponse, error) {
	var sessionID, rtHash string
	if req.SessionID != nil && *req.SessionID != "" {
		if principal == nil || principal.UserID == "" {
			return protocol.LogoutResponse{}, ErrUnauthorized
		}
		sess, err := p.authStore.GetAuthSessionByID(ctx, *req.SessionID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.LogoutResponse{}, ErrUnauthorized
			}
			return protocol.LogoutResponse{}, err
		}
		if sess.UserID != principal.UserID {
			return protocol.LogoutResponse{}, ErrUnauthorized
		}
		if gateErr := p.checkLocalGate(ctx); gateErr != nil {
			userRec, uErr := p.authStore.GetUserByID(ctx, sess.UserID)
			if uErr != nil || !isSSOUserOrSession(userRec, sess) {
				return protocol.LogoutResponse{}, gateErr
			}
		}
		sessionID = *req.SessionID
	} else if req.RefreshToken != nil && *req.RefreshToken != "" {
		if principal == nil || principal.UserID == "" || principal.SessionID == "" {
			if gateErr := p.checkLocalGate(ctx); gateErr != nil {
				return protocol.LogoutResponse{}, gateErr
			}
			return protocol.LogoutResponse{}, ErrUnauthorized
		}
		sess, err := p.authStore.GetAuthSessionByID(ctx, principal.SessionID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.LogoutResponse{}, ErrUnauthorized
			}
			return protocol.LogoutResponse{}, err
		}
		if sess.UserID != principal.UserID {
			return protocol.LogoutResponse{}, ErrUnauthorized
		}
		if gateErr := p.checkLocalGate(ctx); gateErr != nil {
			userRec, uErr := p.authStore.GetUserByID(ctx, sess.UserID)
			if uErr != nil || !isSSOUserOrSession(userRec, sess) {
				return protocol.LogoutResponse{}, gateErr
			}
		}
		rtHash = HashRefreshToken(*req.RefreshToken)
		if subtle.ConstantTimeCompare([]byte(sess.RefreshTokenHash), []byte(rtHash)) != 1 {
			return protocol.LogoutResponse{}, ErrUnauthorized
		}
		sessionID = principal.SessionID
	} else if principal != nil && principal.SessionID != "" {
		sess, err := p.authStore.GetAuthSessionByID(ctx, principal.SessionID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.LogoutResponse{}, ErrUnauthorized
			}
			return protocol.LogoutResponse{}, err
		}
		if principal.UserID != "" && sess.UserID != principal.UserID {
			return protocol.LogoutResponse{}, ErrUnauthorized
		}
		if gateErr := p.checkLocalGate(ctx); gateErr != nil {
			userRec, uErr := p.authStore.GetUserByID(ctx, sess.UserID)
			if uErr != nil || !isSSOUserOrSession(userRec, sess) {
				return protocol.LogoutResponse{}, gateErr
			}
		}
		sessionID = principal.SessionID
	} else {
		return protocol.LogoutResponse{}, ErrUnauthorized
	}

	nowMs := p.now().UnixMilli()
	if err := p.authStore.RevokeAuthSession(ctx, sessionID, rtHash, nowMs); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.LogoutResponse{}, ErrUnauthorized
		}
		return protocol.LogoutResponse{}, err
	}
	if hook := p.getLifecycleHook(); hook != nil {
		hook.OnSessionRevoked(ctx, sessionID, "")
	}
	return protocol.LogoutResponse{Revoked: true}, nil
}

func (p *BuiltInAuthProvider) AuthenticateAccessToken(ctx context.Context, token string) (Principal, error) {
	if strings.TrimSpace(token) == "" {
		return Principal{}, ErrUnauthorized
	}

	nowTime := p.now()
	channelID, _ := p.resolveChannelScope(ctx)
	claims, err := VerifyJWT(token, []JWK{p.key.ExtendedJWK()}, VerifyJWTOpts{
		ExpectedIss: p.cfg.Issuer,
		ExpectedAud: channelID,
		NowSec:      nowTime.Unix(),
		RequireExp:  true,
	})
	if err != nil {
		return Principal{}, err
	}
	if claims.SID == "" || claims.Sub == "" {
		return Principal{}, ErrUnauthorized
	}

	if fn := p.getSessionValidator(); fn != nil {
		if err := fn(ctx, claims.SID, claims.SessionVersion); err != nil {
			return Principal{}, ErrUnauthorized
		}
	}

	sess, err := p.authStore.GetAuthSessionByID(ctx, claims.SID)
	if err != nil {
		return Principal{}, ErrUnauthorized
	}
	if sess.RevokedAt != nil || sess.ExpiresAt < nowTime.UnixMilli() {
		return Principal{}, ErrUnauthorized
	}
	if claims.DeviceID != "" && sess.DeviceID != "" && claims.DeviceID != sess.DeviceID {
		return Principal{}, ErrUnauthorized
	}

	userRec, err := p.authStore.GetUserByID(ctx, claims.Sub)
	if err != nil {
		return Principal{}, ErrUnauthorized
	}
	if userRec.State == protocol.UserStateSuspended {
		return Principal{}, ErrUnauthorized
	}
	if gateErr := p.checkLocalGate(ctx); gateErr != nil && !isSSOUserOrSession(userRec, sess) {
		return Principal{}, gateErr
	}

	deviceID := claims.DeviceID
	if deviceID == "" {
		deviceID = sess.DeviceID
	}
	sessionVersion := claims.SessionVersion
	if sessionVersion <= 0 {
		sessionVersion = 1
	}

	return Principal{
		UserID:         claims.Sub,
		SessionID:      claims.SID,
		DeviceID:       deviceID,
		SessionVersion: sessionVersion,
		ChannelID:      claims.Aud,
		Handle:         claims.Handle,
		DisplayName:    claims.Name,
		AvatarURL:      claims.AvatarURL,
	}, nil
}

func (p *BuiltInAuthProvider) MintChannelTicket(ctx context.Context, principal Principal, req protocol.ChannelTicketRequest) (protocol.ChannelTicketResponse, error) {
	if principal.UserID == "" {
		return protocol.ChannelTicketResponse{}, ErrUnauthorized
	}
	if !strings.HasPrefix(req.ChannelID, protocol.IdPrefixChannel) {
		return protocol.ChannelTicketResponse{}, newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id must start with chn_", nil)
	}

	nowTime := p.now()
	nowSec := nowTime.Unix()
	expSec := nowSec + int64(p.cfg.TicketTTL.Seconds())

	claims := TokenClaims{
		Iss:       p.cfg.Issuer,
		Sub:       principal.UserID,
		Aud:       req.ChannelID,
		Handle:    principal.Handle,
		Name:      principal.DisplayName,
		AvatarURL: principal.AvatarURL,
		IAT:       nowSec,
		Exp:       expSec,
		JTI:       protocol.NewID("jti_"),
	}
	ticketJWT, err := SignJWT(p.key, claims)
	if err != nil {
		return protocol.ChannelTicketResponse{}, err
	}
	return protocol.ChannelTicketResponse{
		TicketJWT: ticketJWT,
		ExpiresAt: expSec * 1000,
		ChannelID: req.ChannelID,
	}, nil
}

func (p *BuiltInAuthProvider) AuthenticateChannelTicket(ctx context.Context, token string, expectedChannelID string) (Principal, error) {
	if strings.TrimSpace(token) == "" {
		return Principal{}, ErrUnauthorized
	}
	if expectedChannelID == "" {
		return Principal{}, ErrInvalidTicketAudience
	}

	keys := p.cfg.OfficialJWKS
	expectedIss := p.cfg.OfficialIssuer
	if len(keys) == 0 {
		keys = []JWK{p.key.ExtendedJWK()}
		if expectedIss == "" {
			expectedIss = p.cfg.Issuer
		}
	}

	nowSec := p.now().Unix()
	claims, err := VerifyJWT(token, keys, VerifyJWTOpts{
		ExpectedIss: expectedIss,
		ExpectedAud: expectedChannelID,
		NowSec:      nowSec,
		RequireExp:  true,
	})
	if err != nil {
		return Principal{}, err
	}
	if claims.Sub == "" || claims.SID != "" {
		return Principal{}, ErrUnauthorized
	}

	return Principal{
		UserID:          claims.Sub,
		SessionID:       claims.SID,
		ChannelID:       claims.Aud,
		Handle:          claims.Handle,
		DisplayName:     claims.Name,
		AvatarURL:       claims.AvatarURL,
		IsChannelTicket: true,
	}, nil
}

// IssueSessionForUser issues a real AuthSession and signed JWT/refresh tokens for an existing user.
func (p *BuiltInAuthProvider) IssueSessionForUser(
	ctx context.Context,
	userRec store.UserRecord,
	deviceID, deviceName string,
	clientKind protocol.ClientKind,
	channelID string,
) (protocol.AuthResponse, error) {
	if deviceID == "" {
		deviceID = "dev_web"
	}
	if deviceName == "" {
		deviceName = deviceID
	}
	if normKind, ok := protocol.NormalizeClientKind(clientKind); ok {
		clientKind = normKind
	} else {
		clientKind = protocol.ClientKindWeb
	}
	return p.issueSessionAndTokens(ctx, userRec, deviceID, deviceName, clientKind, channelID)
}

func (p *BuiltInAuthProvider) issueSessionAndTokens(
	ctx context.Context,
	userRec store.UserRecord,
	deviceID, deviceName string,
	clientKind protocol.ClientKind,
	channelID string,
) (protocol.AuthResponse, error) {
	return p.issueSessionAndTokensWithFamily(ctx, userRec, deviceID, deviceName, clientKind, channelID, "fam_")
}

func (p *BuiltInAuthProvider) issueSSOSessionAndTokens(
	ctx context.Context,
	userRec store.UserRecord,
	deviceID, deviceName string,
	clientKind protocol.ClientKind,
	channelID string,
) (protocol.AuthResponse, error) {
	return p.issueSessionAndTokensWithFamily(ctx, userRec, deviceID, deviceName, clientKind, channelID, "fam_sso_")
}

// IssueOfficialSSOSession mints a federated fam_sso_ session for a user verified via
// Tinadec Official unified authentication (allowed even when AllowLocalAuth is false).
func (p *BuiltInAuthProvider) IssueOfficialSSOSession(
	ctx context.Context,
	userRec store.UserRecord,
	deviceID, deviceName string,
	clientKind protocol.ClientKind,
	channelID string,
) (protocol.AuthResponse, error) {
	if strings.TrimSpace(deviceID) == "" {
		deviceID = "dev_web"
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = "Web Browser"
	}
	if normKind, ok := protocol.NormalizeClientKind(clientKind); ok {
		clientKind = normKind
	} else {
		clientKind = protocol.ClientKindWeb
	}
	return p.issueSSOSessionAndTokens(ctx, userRec, deviceID, deviceName, clientKind, channelID)
}

func (p *BuiltInAuthProvider) issueSessionAndTokensWithFamily(
	ctx context.Context,
	userRec store.UserRecord,
	deviceID, deviceName string,
	clientKind protocol.ClientKind,
	channelID string,
	familyPrefix string,
) (protocol.AuthResponse, error) {
	nowTime := p.now()
	nowMs := nowTime.UnixMilli()

	rt, err := NewOpaqueRefreshToken()
	if err != nil {
		return protocol.AuthResponse{}, err
	}
	sessID := protocol.NewID(protocol.IdPrefixSession)
	famID := protocol.NewID(familyPrefix)

	sess := store.AuthSessionRecord{
		ID:               sessID,
		UserID:           userRec.ID,
		TokenFamilyID:    famID,
		RefreshTokenHash: HashRefreshToken(rt),
		DeviceID:         deviceID,
		DeviceName:       deviceName,
		ClientKind:       clientKind,
		ExpiresAt:        nowMs + p.cfg.RefreshTTL.Milliseconds(),
		CreatedAt:        nowMs,
	}
	if err := p.authStore.CreateAuthSession(ctx, sess); err != nil {
		return protocol.AuthResponse{}, err
	}
	const sessionVersion = 1
	if hook := p.getLifecycleHook(); hook != nil {
		hook.OnSessionCreated(ctx, sess, sessionVersion)
	}

	accessJWT, err := p.mintAccessJWT(userRec, sessID, deviceID, channelID, sessionVersion, nowTime)
	if err != nil {
		return protocol.AuthResponse{}, err
	}

	return protocol.AuthResponse{
		AccessToken:  accessJWT,
		RefreshToken: rt,
		ExpiresIn:    int64(p.cfg.AccessTTL.Seconds()),
		User:         userRec.ToDto(),
	}, nil
}

func (p *BuiltInAuthProvider) mintAccessJWT(userRec store.UserRecord, sessionID, deviceID, channelID string, sessionVersion int, now time.Time) (string, error) {
	nowSec := now.Unix()
	if sessionVersion <= 0 {
		sessionVersion = 1
	}
	claims := TokenClaims{
		Iss:            p.cfg.Issuer,
		Sub:            userRec.ID,
		Aud:            channelID,
		SID:            sessionID,
		DeviceID:       deviceID,
		SessionVersion: sessionVersion,
		Handle:         userRec.Handle,
		Name:           userRec.DisplayName,
		AvatarURL:      userRec.AvatarURL,
		IAT:            nowSec,
		Exp:            nowSec + int64(p.cfg.AccessTTL.Seconds()),
		JTI:            protocol.NewID("jti_"),
	}
	return SignJWT(p.key, claims)
}
