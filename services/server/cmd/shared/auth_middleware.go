package shared

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type ctxKeyAliasChannelID struct{}

func withAliasChannelID(ctx context.Context, channelID string) context.Context {
	return context.WithValue(ctx, ctxKeyAliasChannelID{}, channelID)
}

func getAliasChannelID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxKeyAliasChannelID{}).(string)
	return v
}

// ChannelAliasMiddleware rewrites /api/v1/channels/{channelId}/{rest...} to /api/v1/{rest...}
// and attaches {channelId} to request context so multi-channel REST calls work identically
// on denv-official and LocalChannelProxy. Exact /api/v1/channels (without trailing /) is left untouched.
func ChannelAliasMiddleware(next http.Handler) http.Handler {
	const prefix = "/api/v1/channels/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, prefix) {
			rest := strings.TrimPrefix(r.URL.Path, prefix)
			if slash := strings.IndexByte(rest, '/'); slash > 0 {
				cid := strings.TrimSpace(rest[:slash])
				tail := rest[slash+1:]
				if cid != "" && tail != "" {
					if hdrCID := requestHeaderChannelID(r); hdrCID != "" && hdrCID != cid {
						WriteProblem(w, http.StatusForbidden, "channel_access_denied", "URL channelId does not match X-Channel-Id", GetRequestID(r.Context()), nil)
						return
					}
					r2 := r.Clone(withAliasChannelID(r.Context(), cid))
					r2.URL.Path = "/api/v1/" + tail
					r2.URL.RawPath = ""
					next.ServeHTTP(w, r2)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// OfficialJWKSManager loads static Official JWKs from env and/or lazily fetches & refreshes
// from DENV_OFFICIAL_URL/.well-known/jwks.json so SelfHost verifies Official ChannelTickets.
type OfficialJWKSManager struct {
	officialURL    string
	officialIssuer string
	httpClient     *http.Client

	mu          sync.RWMutex
	keys        []auth.JWK
	lastRefresh time.Time
}

func NewOfficialJWKSManager(officialURL, officialIssuer string, staticKeys []auth.JWK, client *http.Client) *OfficialJWKSManager {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	cp := make([]auth.JWK, len(staticKeys))
	copy(cp, staticKeys)
	return &OfficialJWKSManager{
		officialURL:    strings.TrimRight(strings.TrimSpace(officialURL), "/"),
		officialIssuer: strings.TrimSpace(officialIssuer),
		httpClient:     client,
		keys:           cp,
	}
}

// ParseOfficialJWKSFromEnv parses DENV_OFFICIAL_JWKS, DENV_OFFICIAL_JWKS_JSON, or DENV_OFFICIAL_JWKS_PATH.
func ParseOfficialJWKSFromEnv() ([]auth.JWK, error) {
	raw := strings.TrimSpace(os.Getenv("DENV_OFFICIAL_JWKS"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("DENV_OFFICIAL_JWKS_JSON"))
	}
	if raw == "" {
		if p := strings.TrimSpace(os.Getenv("DENV_OFFICIAL_JWKS_PATH")); p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			raw = strings.TrimSpace(string(b))
		}
	}
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "[") {
		var keys []auth.JWK
		if err := json.Unmarshal([]byte(raw), &keys); err != nil {
			return nil, err
		}
		return keys, nil
	}
	var doc struct {
		Keys []auth.JWK `json:"keys"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, err
	}
	return doc.Keys, nil
}

func (m *OfficialJWKSManager) Keys() []auth.JWK {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]auth.JWK, len(m.keys))
	copy(out, m.keys)
	return out
}

func (m *OfficialJWKSManager) Enabled() bool {
	m.mu.RLock()
	hasKeys := len(m.keys) > 0
	m.mu.RUnlock()
	return hasKeys || m.officialURL != ""
}

func (m *OfficialJWKSManager) Refresh(ctx context.Context, force bool) ([]auth.JWK, error) {
	if m.officialURL == "" {
		return m.Keys(), nil
	}
	m.mu.Lock()
	if !force && !m.lastRefresh.IsZero() && time.Since(m.lastRefresh) < 1500*time.Millisecond && len(m.keys) > 0 {
		out := make([]auth.JWK, len(m.keys))
		copy(out, m.keys)
		m.mu.Unlock()
		return out, nil
	}
	m.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, m.officialURL+"/.well-known/jwks.json", nil)
	if err != nil {
		return m.Keys(), err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TinadecDenv-Selfhost")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return m.Keys(), err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return m.Keys(), errors.New("official jwks returned non-2xx")
	}
	var jwksResp protocol.JwksResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&jwksResp); err != nil {
		return m.Keys(), err
	}
	converted := auth.JWKsFromDtos(jwksResp.Keys)
	if len(converted) > 0 {
		m.mu.Lock()
		m.keys = converted
		m.lastRefresh = time.Now()
		m.mu.Unlock()
	}
	return converted, nil
}

// RefreshingAuthProvider wraps BuiltInAuthProvider to lazily hydrate/refresh Official JWKS
// for ChannelTicket verification on denv-selfhost.
type RefreshingAuthProvider struct {
	Inner          *auth.BuiltInAuthProvider
	JWKSManager    *OfficialJWKSManager
	OfficialIssuer string
	Clock          func() int64
}

var _ auth.AuthProvider = (*RefreshingAuthProvider)(nil)

func (p *RefreshingAuthProvider) Register(ctx context.Context, req protocol.RegisterRequest) (protocol.AuthResponse, error) {
	return p.Inner.Register(ctx, req)
}
func (p *RefreshingAuthProvider) Login(ctx context.Context, req protocol.LoginRequest) (protocol.AuthResponse, error) {
	return p.Inner.Login(ctx, req)
}
func (p *RefreshingAuthProvider) Refresh(ctx context.Context, req protocol.RefreshRequest) (protocol.AuthResponse, error) {
	return p.Inner.Refresh(ctx, req)
}
func (p *RefreshingAuthProvider) Logout(ctx context.Context, principal *auth.Principal, req protocol.LogoutRequest) (protocol.LogoutResponse, error) {
	return p.Inner.Logout(ctx, principal, req)
}
func (p *RefreshingAuthProvider) AuthenticateAccessToken(ctx context.Context, token string) (auth.Principal, error) {
	return p.Inner.AuthenticateAccessToken(ctx, token)
}
func (p *RefreshingAuthProvider) MintChannelTicket(ctx context.Context, principal auth.Principal, req protocol.ChannelTicketRequest) (protocol.ChannelTicketResponse, error) {
	return p.Inner.MintChannelTicket(ctx, principal, req)
}
func (p *RefreshingAuthProvider) JWKS(ctx context.Context) (protocol.JwksResponse, error) {
	return p.Inner.JWKS(ctx)
}

func (p *RefreshingAuthProvider) ValidateSession(ctx context.Context, sessionID string, sessionVersion int) error {
	return p.Inner.ValidateSession(ctx, sessionID, sessionVersion)
}

func (p *RefreshingAuthProvider) AuthenticateChannelTicket(ctx context.Context, token string, expectedChannelID string) (auth.Principal, error) {
	if strings.TrimSpace(token) == "" {
		return auth.Principal{}, auth.ErrUnauthorized
	}
	if expectedChannelID == "" {
		return auth.Principal{}, auth.ErrInvalidTicketAudience
	}
	if p.JWKSManager == nil || !p.JWKSManager.Enabled() {
		return p.Inner.AuthenticateChannelTicket(ctx, token, expectedChannelID)
	}

	keys := p.JWKSManager.Keys()
	if len(keys) == 0 {
		refreshed, _ := p.JWKSManager.Refresh(ctx, true)
		keys = refreshed
	}

	nowSec := time.Now().Unix()
	if p.Clock != nil {
		nowSec = time.UnixMilli(p.Clock()).Unix()
	}

	verify := func(k []auth.JWK) (auth.TokenClaims, error) {
		return auth.VerifyJWT(token, k, auth.VerifyJWTOpts{
			ExpectedIss: p.OfficialIssuer,
			ExpectedAud: expectedChannelID,
			NowSec:      nowSec,
			RequireExp:  true,
		})
	}

	claims, err := verify(keys)
	if err != nil && !errors.Is(err, auth.ErrInvalidTicketAudience) {
		if refreshed, rErr := p.JWKSManager.Refresh(ctx, false); rErr == nil && len(refreshed) > 0 {
			claims, err = verify(refreshed)
		}
	}
	if err != nil {
		return auth.Principal{}, err
	}
	if claims.Sub == "" || claims.SID != "" {
		return auth.Principal{}, auth.ErrUnauthorized
	}
	return auth.Principal{
		UserID:          claims.Sub,
		SessionID:       claims.SID,
		ChannelID:       claims.Aud,
		Handle:          claims.Handle,
		DisplayName:     claims.Name,
		AvatarURL:       claims.AvatarURL,
		IsChannelTicket: true,
	}, nil
}

func extractBearerToken(r *http.Request) (string, bool) {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(hdr) < 7 || !strings.EqualFold(hdr[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(hdr[7:])
	if tok == "" {
		return "", false
	}
	return tok, true
}

// peekJWTAudience reads the unverified aud claim solely for pre-routing audience selection
// on Official multi-channel requests; signature/exp/aud are strictly verified afterwards.
func peekJWTAudience(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var obj struct {
		Aud json.RawMessage `json:"aud"`
	}
	if err := json.Unmarshal(payloadBytes, &obj); err != nil || len(obj.Aud) == 0 || string(obj.Aud) == "null" {
		return ""
	}
	var single string
	if json.Unmarshal(obj.Aud, &single) == nil {
		return single
	}
	var arr []string
	if json.Unmarshal(obj.Aud, &arr) == nil && len(arr) > 0 {
		return arr[0]
	}
	return ""
}

type authMiddlewareSet struct {
	mode     protocol.HostMode
	store    store.Store
	authProv auth.AuthProvider
	gate     license.LicenseGate
}

// ValidateSession verifies live session validity (exists, unexpired, unrevoked, matching session_version).
// Exposed for HTTP middleware, WS ticket issue/consume, and OfficeBridge SSE/WS handshakes.
func (a *authMiddlewareSet) ValidateSession(ctx context.Context, sessionID string, sessionVersion int) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return auth.ErrUnauthorized
	}
	type liveValidator interface {
		ValidateSession(ctx context.Context, sessionID string, sessionVersion int) error
	}
	if lv, ok := a.authProv.(liveValidator); ok {
		return lv.ValidateSession(ctx, sessionID, sessionVersion)
	}
	sess, err := a.store.GetAuthSessionByID(ctx, sessionID)
	if err != nil {
		return auth.ErrUnauthorized
	}
	if sess.RevokedAt != nil || sess.ExpiresAt < time.Now().UnixMilli() {
		return auth.ErrUnauthorized
	}
	return nil
}

func (a *authMiddlewareSet) authenticateHub(next func(http.ResponseWriter, *http.Request, auth.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := extractBearerToken(r)
		if !ok {
			WriteProblemDetails(w, r, auth.ErrUnauthorized)
			return
		}
		principal, err := a.authProv.AuthenticateAccessToken(r.Context(), tok)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		next(w, r, principal)
	}
}

func (a *authMiddlewareSet) resolveChannelAuth(r *http.Request, requireMembership bool) (ChannelContext, error) {
	tok, ok := extractBearerToken(r)
	if !ok {
		return ChannelContext{}, auth.ErrUnauthorized
	}

	aliasCID := getAliasChannelID(r.Context())
	headerCID := requestHeaderChannelID(r)
	if aliasCID != "" && headerCID != "" && aliasCID != headerCID {
		return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "channel header mismatch", nil, nil)
	}
	requestedCID := aliasCID
	if requestedCID == "" {
		requestedCID = headerCID
	}
	if requestedCID == "" {
		requestedCID = strings.TrimSpace(r.URL.Query().Get("channel_id"))
	}

	ctx := r.Context()
	var principal auth.Principal
	var channelID string

	if a.mode == protocol.HostModeSelfhost {
		if a.gate == nil {
			return ChannelContext{}, NewHTTPError(http.StatusInternalServerError, "internal_error", "license gate not configured", nil, nil)
		}
		boundCID := a.gate.BoundChannelID(ctx)
		if boundCID == "" {
			return ChannelContext{}, license.ErrNotActivated
		}
		if requestedCID != "" && requestedCID != boundCID {
			return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "channel access denied", nil, nil)
		}
		channelID = boundCID

		p, err := a.authProv.AuthenticateChannelTicket(ctx, tok, boundCID)
		if err != nil {
			if errors.Is(err, auth.ErrInvalidTicketAudience) {
				return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "channel ticket audience mismatch", nil, err)
			}
			// Delegate local-vs-federated gate enforcement to AuthenticateAccessToken:
			// local password sessions (fam_) remain blocked when AllowLocalAuth == false,
			// while Tinadec Official / OIDC SSO sessions (fam_sso_) are authorized.
			pLocal, localErr := a.authProv.AuthenticateAccessToken(ctx, tok)
			if localErr == nil {
				if pLocal.ChannelID != "" && pLocal.ChannelID != boundCID {
					return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "token channel mismatch", nil, nil)
				}
				p = pLocal
				err = nil
			}
		}
		if err != nil {
			return ChannelContext{}, err
		}
		principal = p
	} else {
		// Official multi-channel mode
		p, err := a.authProv.AuthenticateAccessToken(ctx, tok)
		if err == nil {
			channelID = requestedCID
			if channelID == "" {
				channelID = p.ChannelID
			}
			if channelID == "" {
				return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "channel_id is required (X-Channel-Id or /channels/{id}/...)", nil, nil)
			}
			if p.ChannelID != "" && p.ChannelID != channelID {
				return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "token audience does not match channel", nil, nil)
			}
			principal = p
		} else {
			tokenAud := peekJWTAudience(tok)
			if requestedCID != "" && tokenAud != "" && requestedCID != tokenAud {
				// Still verify signature so forged tokens fail 401 rather than 403
				if _, sigErr := a.authProv.AuthenticateChannelTicket(ctx, tok, tokenAud); sigErr != nil {
					return ChannelContext{}, sigErr
				}
				return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "token audience does not match X-Channel-Id", nil, nil)
			}
			expectedAud := requestedCID
			if expectedAud == "" {
				expectedAud = tokenAud
			}
			if expectedAud == "" {
				return ChannelContext{}, err
			}
			pTicket, tErr := a.authProv.AuthenticateChannelTicket(ctx, tok, expectedAud)
			if tErr != nil {
				if errors.Is(tErr, auth.ErrInvalidTicketAudience) {
					return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "token audience mismatch", nil, tErr)
				}
				return ChannelContext{}, tErr
			}
			channelID = expectedAud
			principal = pTicket
		}
	}

	var memberPtr *store.ChannelMemberRecord
	if requireMembership {
		m, err := a.store.GetChannelMember(ctx, channelID, principal.UserID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ChannelContext{}, NewHTTPError(http.StatusForbidden, "channel_access_denied", "user is not a member of this channel", nil, err)
			}
			return ChannelContext{}, err
		}
		memberPtr = &m
	}

	return ChannelContext{
		Principal: principal,
		ChannelID: channelID,
		Member:    memberPtr,
	}, nil
}

func (a *authMiddlewareSet) authenticateChannel(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cctx, err := a.resolveChannelAuth(r, true)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		next(w, r, cctx)
	}
}

func (a *authMiddlewareSet) authenticateChannelForJoin(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cctx, err := a.resolveChannelAuth(r, false)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		next(w, r, cctx)
	}
}

func (a *authMiddlewareSet) requireWriteGate(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc {
	return a.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if a.gate != nil {
			if err := a.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		next(w, r, cctx)
	})
}

func (a *authMiddlewareSet) requireAdmin(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc {
	return a.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if cctx.Member == nil || (cctx.Member.BaseRole != protocol.BaseRoleOwner && cctx.Member.BaseRole != protocol.BaseRoleAdmin) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "admin or owner role required", GetRequestID(r.Context()), nil)
			return
		}
		next(w, r, cctx)
	})
}

// --- Phase 2 v2 Pillar 7: Live Revocable Session Registry, Cache & Security Governance ---

const (
	sessionCacheTTLMs       int64 = 5_000
	sessionLastSeenUpdateMs int64 = 60_000
)

// UserSessionRecord represents an active or revoked login session in user_sessions.
type UserSessionRecord struct {
	ID                  string `json:"id"`
	UserID              string `json:"user_id,omitempty"`
	DeviceID            string `json:"device_id"`
	DeviceName          string `json:"device_name"`
	ClientKind          string `json:"client_kind"`
	TokenFamilyID       string `json:"-"`
	RefreshTokenHash    string `json:"-"`
	SessionVersion      int    `json:"session_version"`
	IPAddr              string `json:"ip_addr"`
	UserAgent           string `json:"user_agent"`
	CreatedAt           int64  `json:"created_at"`
	LastSeenAt          int64  `json:"last_seen_at"`
	ExpiresAt           int64  `json:"expires_at"`
	RevokedAt           int64  `json:"revoked_at,omitempty"`
	ReplacedBySessionID string `json:"-"`
	IsCurrent           bool   `json:"is_current"`
}

type cachedSessionState struct {
	userID         string
	deviceID       string
	sessionVersion int
	expiresAt      int64
	revokedAt      int64
	cachedUntil    int64
	lastTouchedAt  int64
}

type sessionRegistry struct {
	db        *sql.DB
	pg        *pgxpool.Pool
	authStore store.AuthStore
	clock     func() int64

	cacheMu sync.RWMutex
	cache   map[string]cachedSessionState

	memMu sync.RWMutex
	mem   map[string]UserSessionRecord

	evictMu      sync.RWMutex
	onEvictSess  []func(sessionID string)
	onEvictUser  []func(userID string)
}

func newSessionRegistry(ctx context.Context, db *sql.DB, pg *pgxpool.Pool, authStore store.AuthStore, clock func() int64) (*sessionRegistry, error) {
	if clock == nil {
		clock = func() int64 { return time.Now().UnixMilli() }
	}
	reg := &sessionRegistry{
		db:        db,
		pg:        pg,
		authStore: authStore,
		clock:     clock,
		cache:     make(map[string]cachedSessionState),
		mem:       make(map[string]UserSessionRecord),
	}
	if err := reg.ensureSchema(ctx); err != nil {
		return nil, err
	}
	return reg, nil
}

func (r *sessionRegistry) ensureSchema(ctx context.Context) error {
	if r.pg != nil {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS user_sessions (
				id TEXT PRIMARY KEY,
				user_id TEXT NOT NULL,
				device_id TEXT NOT NULL,
				device_name TEXT NOT NULL DEFAULT '',
				client_kind TEXT NOT NULL DEFAULT 'pwa_wasm',
				token_family_id TEXT NOT NULL DEFAULT '',
				refresh_token_hash TEXT NOT NULL DEFAULT '',
				session_version INTEGER NOT NULL DEFAULT 1,
				ip_addr TEXT NOT NULL DEFAULT '',
				user_agent TEXT NOT NULL DEFAULT '',
				created_at BIGINT NOT NULL,
				last_seen_at BIGINT NOT NULL,
				expires_at BIGINT NOT NULL,
				revoked_at BIGINT NOT NULL DEFAULT 0,
				replaced_by_session_id TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions (user_id, revoked_at, last_seen_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_user_sessions_family ON user_sessions (token_family_id)`,
			`CREATE INDEX IF NOT EXISTS idx_user_sessions_device ON user_sessions (user_id, device_id)`,
		}
		for _, stmt := range stmts {
			if _, err := r.pg.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("sessions: ensure pg schema: %w", err)
			}
		}
		return nil
	}
	if r.db != nil {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS user_sessions (
				id TEXT PRIMARY KEY,
				user_id TEXT NOT NULL,
				device_id TEXT NOT NULL,
				device_name TEXT NOT NULL DEFAULT '',
				client_kind TEXT NOT NULL DEFAULT 'pwa_wasm',
				token_family_id TEXT NOT NULL DEFAULT '',
				refresh_token_hash TEXT NOT NULL DEFAULT '',
				session_version INTEGER NOT NULL DEFAULT 1,
				ip_addr TEXT NOT NULL DEFAULT '',
				user_agent TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				last_seen_at INTEGER NOT NULL,
				expires_at INTEGER NOT NULL,
				revoked_at INTEGER NOT NULL DEFAULT 0,
				replaced_by_session_id TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions (user_id, revoked_at, last_seen_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_user_sessions_family ON user_sessions (token_family_id)`,
			`CREATE INDEX IF NOT EXISTS idx_user_sessions_device ON user_sessions (user_id, device_id)`,
		}
		for _, stmt := range stmts {
			if _, err := r.db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("sessions: ensure sqlite schema: %w", err)
			}
		}
	}
	return nil
}

func (r *sessionRegistry) registerEvictionHook(onSess func(string), onUser func(string)) {
	r.evictMu.Lock()
	if onSess != nil {
		r.onEvictSess = append(r.onEvictSess, onSess)
	}
	if onUser != nil {
		r.onEvictUser = append(r.onEvictUser, onUser)
	}
	r.evictMu.Unlock()
}

func (r *sessionRegistry) fireEvictSession(sessionID string) {
	if sessionID == "" {
		return
	}
	r.evictMu.RLock()
	hooks := append(([]func(string))(nil), r.onEvictSess...)
	r.evictMu.RUnlock()
	for _, fn := range hooks {
		fn(sessionID)
	}
}

func (r *sessionRegistry) fireEvictUser(userID string) {
	if userID == "" {
		return
	}
	r.evictMu.RLock()
	hooks := append(([]func(string))(nil), r.onEvictUser...)
	r.evictMu.RUnlock()
	for _, fn := range hooks {
		fn(userID)
	}
}

func (r *sessionRegistry) invalidateCache(sessionID string) {
	r.cacheMu.Lock()
	delete(r.cache, sessionID)
	r.cacheMu.Unlock()
}

func (r *sessionRegistry) invalidateAllCache() {
	r.cacheMu.Lock()
	clear(r.cache)
	r.cacheMu.Unlock()
}

func (r *sessionRegistry) putCache(rec UserSessionRecord, nowMs int64) {
	r.cacheMu.Lock()
	if len(r.cache) > 8192 {
		for k, v := range r.cache {
			if v.cachedUntil <= nowMs {
				delete(r.cache, k)
			}
		}
	}
	r.cache[rec.ID] = cachedSessionState{
		userID:         rec.UserID,
		deviceID:       rec.DeviceID,
		sessionVersion: rec.SessionVersion,
		expiresAt:      rec.ExpiresAt,
		revokedAt:      rec.RevokedAt,
		cachedUntil:    nowMs + sessionCacheTTLMs,
		lastTouchedAt:  rec.LastSeenAt,
	}
	r.cacheMu.Unlock()
}

// UpsertSession persists a created/rotated session into user_sessions.
func (r *sessionRegistry) UpsertSession(ctx context.Context, rec UserSessionRecord) error {
	if rec.SessionVersion <= 0 {
		rec.SessionVersion = 1
	}
	if rec.LastSeenAt == 0 {
		rec.LastSeenAt = rec.CreatedAt
	}
	if rec.ClientKind == "" {
		rec.ClientKind = string(protocol.ClientKindPwaWasm)
	}

	if r.pg != nil {
		_, err := r.pg.Exec(ctx, `
			INSERT INTO user_sessions (
				id, user_id, device_id, device_name, client_kind, token_family_id, refresh_token_hash,
				session_version, ip_addr, user_agent, created_at, last_seen_at, expires_at, revoked_at, replaced_by_session_id
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
			ON CONFLICT (id) DO UPDATE SET
				device_id = EXCLUDED.device_id,
				device_name = EXCLUDED.device_name,
				client_kind = EXCLUDED.client_kind,
				token_family_id = EXCLUDED.token_family_id,
				refresh_token_hash = EXCLUDED.refresh_token_hash,
				session_version = EXCLUDED.session_version,
				ip_addr = CASE WHEN EXCLUDED.ip_addr <> '' THEN EXCLUDED.ip_addr ELSE user_sessions.ip_addr END,
				user_agent = CASE WHEN EXCLUDED.user_agent <> '' THEN EXCLUDED.user_agent ELSE user_sessions.user_agent END,
				last_seen_at = GREATEST(user_sessions.last_seen_at, EXCLUDED.last_seen_at),
				expires_at = EXCLUDED.expires_at,
				revoked_at = GREATEST(user_sessions.revoked_at, EXCLUDED.revoked_at),
				replaced_by_session_id = CASE WHEN EXCLUDED.replaced_by_session_id <> '' THEN EXCLUDED.replaced_by_session_id ELSE user_sessions.replaced_by_session_id END`,
			rec.ID, rec.UserID, rec.DeviceID, rec.DeviceName, rec.ClientKind, rec.TokenFamilyID, rec.RefreshTokenHash,
			rec.SessionVersion, rec.IPAddr, rec.UserAgent, rec.CreatedAt, rec.LastSeenAt, rec.ExpiresAt, rec.RevokedAt, rec.ReplacedBySessionID,
		)
		if err != nil {
			return err
		}
	} else if r.db != nil {
		_, err := r.db.ExecContext(ctx, `
			INSERT INTO user_sessions (
				id, user_id, device_id, device_name, client_kind, token_family_id, refresh_token_hash,
				session_version, ip_addr, user_agent, created_at, last_seen_at, expires_at, revoked_at, replaced_by_session_id
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
				device_id = excluded.device_id,
				device_name = excluded.device_name,
				client_kind = excluded.client_kind,
				token_family_id = excluded.token_family_id,
				refresh_token_hash = excluded.refresh_token_hash,
				session_version = excluded.session_version,
				ip_addr = CASE WHEN excluded.ip_addr != '' THEN excluded.ip_addr ELSE user_sessions.ip_addr END,
				user_agent = CASE WHEN excluded.user_agent != '' THEN excluded.user_agent ELSE user_sessions.user_agent END,
				last_seen_at = MAX(user_sessions.last_seen_at, excluded.last_seen_at),
				expires_at = excluded.expires_at,
				revoked_at = MAX(user_sessions.revoked_at, excluded.revoked_at),
				replaced_by_session_id = CASE WHEN excluded.replaced_by_session_id != '' THEN excluded.replaced_by_session_id ELSE user_sessions.replaced_by_session_id END`,
			rec.ID, rec.UserID, rec.DeviceID, rec.DeviceName, rec.ClientKind, rec.TokenFamilyID, rec.RefreshTokenHash,
			rec.SessionVersion, rec.IPAddr, rec.UserAgent, rec.CreatedAt, rec.LastSeenAt, rec.ExpiresAt, rec.RevokedAt, rec.ReplacedBySessionID,
		)
		if err != nil {
			return err
		}
	} else {
		r.memMu.Lock()
		r.mem[rec.ID] = rec
		r.memMu.Unlock()
	}

	if rec.RevokedAt == 0 {
		r.putCache(rec, r.clock())
	} else {
		r.invalidateCache(rec.ID)
	}
	return nil
}

// UpdateClientMetadata sets ip_addr, user_agent, and last_seen_at for a session.
func (r *sessionRegistry) UpdateClientMetadata(ctx context.Context, sessionID, ipAddr, userAgent string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	if len(userAgent) > 256 {
		userAgent = userAgent[:256]
	}
	userAgent = strings.Map(func(ch rune) rune {
		if ch < 0x20 || ch == 0x7f {
			return ' '
		}
		return ch
	}, strings.TrimSpace(userAgent))
	nowMs := r.clock()

	if r.pg != nil {
		_, _ = r.pg.Exec(ctx, `
			UPDATE user_sessions
			SET ip_addr = CASE WHEN $2 <> '' THEN $2 ELSE ip_addr END,
			    user_agent = CASE WHEN $3 <> '' THEN $3 ELSE user_agent END,
			    last_seen_at = GREATEST(last_seen_at, $4)
			WHERE id = $1`, sessionID, ipAddr, userAgent, nowMs)
		return
	}
	if r.db != nil {
		_, _ = r.db.ExecContext(ctx, `
			UPDATE user_sessions
			SET ip_addr = CASE WHEN ? != '' THEN ? ELSE ip_addr END,
			    user_agent = CASE WHEN ? != '' THEN ? ELSE user_agent END,
			    last_seen_at = MAX(last_seen_at, ?)
			WHERE id = ?`, ipAddr, ipAddr, userAgent, userAgent, nowMs, sessionID)
		return
	}
	r.memMu.Lock()
	if rec, ok := r.mem[sessionID]; ok {
		if ipAddr != "" {
			rec.IPAddr = ipAddr
		}
		if userAgent != "" {
			rec.UserAgent = userAgent
		}
		if nowMs > rec.LastSeenAt {
			rec.LastSeenAt = nowMs
		}
		r.mem[sessionID] = rec
	}
	r.memMu.Unlock()
}

func (r *sessionRegistry) GetByID(ctx context.Context, sessionID string) (UserSessionRecord, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return UserSessionRecord{}, false, nil
	}
	if r.pg != nil {
		var rec UserSessionRecord
		err := r.pg.QueryRow(ctx, `
			SELECT id, user_id, device_id, device_name, client_kind, token_family_id, refresh_token_hash,
			       session_version, ip_addr, user_agent, created_at, last_seen_at, expires_at, revoked_at, replaced_by_session_id
			FROM user_sessions WHERE id = $1`, sessionID).Scan(
			&rec.ID, &rec.UserID, &rec.DeviceID, &rec.DeviceName, &rec.ClientKind, &rec.TokenFamilyID, &rec.RefreshTokenHash,
			&rec.SessionVersion, &rec.IPAddr, &rec.UserAgent, &rec.CreatedAt, &rec.LastSeenAt, &rec.ExpiresAt, &rec.RevokedAt, &rec.ReplacedBySessionID,
		)
		if err != nil {
			return UserSessionRecord{}, false, nil
		}
		return rec, true, nil
	}
	if r.db != nil {
		var rec UserSessionRecord
		err := r.db.QueryRowContext(ctx, `
			SELECT id, user_id, device_id, device_name, client_kind, token_family_id, refresh_token_hash,
			       session_version, ip_addr, user_agent, created_at, last_seen_at, expires_at, revoked_at, replaced_by_session_id
			FROM user_sessions WHERE id = ?`, sessionID).Scan(
			&rec.ID, &rec.UserID, &rec.DeviceID, &rec.DeviceName, &rec.ClientKind, &rec.TokenFamilyID, &rec.RefreshTokenHash,
			&rec.SessionVersion, &rec.IPAddr, &rec.UserAgent, &rec.CreatedAt, &rec.LastSeenAt, &rec.ExpiresAt, &rec.RevokedAt, &rec.ReplacedBySessionID,
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return UserSessionRecord{}, false, nil
			}
			return UserSessionRecord{}, false, err
		}
		return rec, true, nil
	}
	r.memMu.RLock()
	rec, ok := r.mem[sessionID]
	r.memMu.RUnlock()
	return rec, ok, nil
}

// ValidateSession enforces live session checks with a fast 5s in-memory cache that is
// instantaneously invalidated on revoke/logout/replay/version bump.
func (r *sessionRegistry) ValidateSession(ctx context.Context, sessionID string, expectedVersion int) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return auth.ErrUnauthorized
	}
	nowMs := r.clock()

	r.cacheMu.RLock()
	cached, ok := r.cache[sessionID]
	r.cacheMu.RUnlock()
	if ok && cached.cachedUntil > nowMs {
		if cached.revokedAt != 0 || cached.expiresAt <= nowMs {
			return auth.ErrUnauthorized
		}
		if expectedVersion > 0 && cached.sessionVersion != expectedVersion {
			return auth.ErrUnauthorized
		}
		if cached.sessionVersion > 1 && expectedVersion <= 0 {
			return auth.ErrUnauthorized
		}
		return nil
	}

	rec, found, err := r.GetByID(ctx, sessionID)
	if err != nil {
		return auth.ErrUnauthorized
	}
	if !found {
		// Fallback to authStore for pre-existing sessions created before user_sessions was populated.
		if r.authStore == nil {
			return auth.ErrUnauthorized
		}
		aSess, aErr := r.authStore.GetAuthSessionByID(ctx, sessionID)
		if aErr != nil || aSess.RevokedAt != nil || aSess.ExpiresAt <= nowMs {
			return auth.ErrUnauthorized
		}
		if expectedVersion > 1 {
			return auth.ErrUnauthorized
		}
		rec = UserSessionRecord{
			ID:               aSess.ID,
			UserID:           aSess.UserID,
			DeviceID:         aSess.DeviceID,
			DeviceName:       aSess.DeviceName,
			ClientKind:       string(aSess.ClientKind),
			TokenFamilyID:    aSess.TokenFamilyID,
			RefreshTokenHash: aSess.RefreshTokenHash,
			SessionVersion:   1,
			CreatedAt:        aSess.CreatedAt,
			LastSeenAt:       nowMs,
			ExpiresAt:        aSess.ExpiresAt,
			RevokedAt:        0,
		}
		_ = r.UpsertSession(ctx, rec)
		return nil
	}

	if rec.RevokedAt != 0 || rec.ExpiresAt <= nowMs {
		r.invalidateCache(sessionID)
		return auth.ErrUnauthorized
	}
	if expectedVersion > 0 && rec.SessionVersion != expectedVersion {
		return auth.ErrUnauthorized
	}
	if rec.SessionVersion > 1 && expectedVersion <= 0 {
		return auth.ErrUnauthorized
	}
	r.putCache(rec, nowMs)
	return nil
}

// ValidateUserSession verifies that sessionID is live, unrevoked, matches version, AND belongs to userID (if specified).
func (r *sessionRegistry) ValidateUserSession(ctx context.Context, userID, sessionID string, expectedVersion int) error {
	if err := r.ValidateSession(ctx, sessionID, expectedVersion); err != nil {
		return err
	}
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	rec, found, err := r.GetByID(ctx, sessionID)
	if err != nil || !found {
		return auth.ErrUnauthorized
	}
	if rec.UserID != userID {
		return auth.ErrUnauthorized
	}
	return nil
}

// ListActiveByUser returns all active unexpired, unrevoked sessions for userID ordered by last_seen_at DESC.
func (r *sessionRegistry) ListActiveByUser(ctx context.Context, userID, currentSessionID string) ([]UserSessionRecord, error) {
	nowMs := r.clock()
	out := make([]UserSessionRecord, 0)
	if r.pg != nil {
		rows, err := r.pg.Query(ctx, `
			SELECT id, user_id, device_id, device_name, client_kind, token_family_id, refresh_token_hash,
			       session_version, ip_addr, user_agent, created_at, last_seen_at, expires_at, revoked_at, replaced_by_session_id
			FROM user_sessions
			WHERE user_id = $1 AND revoked_at = 0 AND expires_at > $2
			ORDER BY last_seen_at DESC, created_at DESC`, userID, nowMs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var rec UserSessionRecord
			if err := rows.Scan(
				&rec.ID, &rec.UserID, &rec.DeviceID, &rec.DeviceName, &rec.ClientKind, &rec.TokenFamilyID, &rec.RefreshTokenHash,
				&rec.SessionVersion, &rec.IPAddr, &rec.UserAgent, &rec.CreatedAt, &rec.LastSeenAt, &rec.ExpiresAt, &rec.RevokedAt, &rec.ReplacedBySessionID,
			); err != nil {
				return nil, err
			}
			rec.IsCurrent = currentSessionID != "" && rec.ID == currentSessionID
			out = append(out, rec)
		}
		return out, rows.Err()
	}
	if r.db != nil {
		rows, err := r.db.QueryContext(ctx, `
			SELECT id, user_id, device_id, device_name, client_kind, token_family_id, refresh_token_hash,
			       session_version, ip_addr, user_agent, created_at, last_seen_at, expires_at, revoked_at, replaced_by_session_id
			FROM user_sessions
			WHERE user_id = ? AND revoked_at = 0 AND expires_at > ?
			ORDER BY last_seen_at DESC, created_at DESC`, userID, nowMs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var rec UserSessionRecord
			if err := rows.Scan(
				&rec.ID, &rec.UserID, &rec.DeviceID, &rec.DeviceName, &rec.ClientKind, &rec.TokenFamilyID, &rec.RefreshTokenHash,
				&rec.SessionVersion, &rec.IPAddr, &rec.UserAgent, &rec.CreatedAt, &rec.LastSeenAt, &rec.ExpiresAt, &rec.RevokedAt, &rec.ReplacedBySessionID,
			); err != nil {
				return nil, err
			}
			rec.IsCurrent = currentSessionID != "" && rec.ID == currentSessionID
			out = append(out, rec)
		}
		return out, rows.Err()
	}
	r.memMu.RLock()
	for _, rec := range r.mem {
		if rec.UserID == userID && rec.RevokedAt == 0 && rec.ExpiresAt > nowMs {
			rec.IsCurrent = currentSessionID != "" && rec.ID == currentSessionID
			out = append(out, rec)
		}
	}
	r.memMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeenAt != out[j].LastSeenAt {
			return out[i].LastSeenAt > out[j].LastSeenAt
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out, nil
}

// RevokeSession marks a session revoked in user_sessions + authStore and invalidates cache.
func (r *sessionRegistry) RevokeSession(ctx context.Context, sessionID, replacedBy string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	nowMs := r.clock()
	r.invalidateCache(sessionID)

	if r.pg != nil {
		_, err := r.pg.Exec(ctx, `
			UPDATE user_sessions
			SET revoked_at = CASE WHEN revoked_at = 0 THEN $2 ELSE revoked_at END,
			    replaced_by_session_id = CASE WHEN $3 <> '' THEN $3 ELSE replaced_by_session_id END
			WHERE id = $1`, sessionID, nowMs, replacedBy)
		if err != nil {
			return err
		}
	} else if r.db != nil {
		_, err := r.db.ExecContext(ctx, `
			UPDATE user_sessions
			SET revoked_at = CASE WHEN revoked_at = 0 THEN ? ELSE revoked_at END,
			    replaced_by_session_id = CASE WHEN ? != '' THEN ? ELSE replaced_by_session_id END
			WHERE id = ?`, nowMs, replacedBy, replacedBy, sessionID)
		if err != nil {
			return err
		}
	} else {
		r.memMu.Lock()
		if rec, ok := r.mem[sessionID]; ok {
			if rec.RevokedAt == 0 {
				rec.RevokedAt = nowMs
			}
			if replacedBy != "" {
				rec.ReplacedBySessionID = replacedBy
			}
			r.mem[sessionID] = rec
		}
		r.memMu.Unlock()
	}

	if r.authStore != nil {
		_ = r.authStore.RevokeAuthSession(ctx, sessionID, "", nowMs)
	}
	return nil
}

// RevokeFamilyByRefreshHash locates the token family for a replayed refresh token hash,
// revokes every session in that family, and returns the revoked session IDs.
func (r *sessionRegistry) RevokeFamilyByRefreshHash(ctx context.Context, refreshTokenHash string) []string {
	refreshTokenHash = strings.TrimSpace(refreshTokenHash)
	if refreshTokenHash == "" {
		return nil
	}
	nowMs := r.clock()
	var familyID string
	var revokedIDs []string

	if r.pg != nil {
		_ = r.pg.QueryRow(ctx, `SELECT token_family_id FROM user_sessions WHERE refresh_token_hash = $1 LIMIT 1`, refreshTokenHash).Scan(&familyID)
		if familyID != "" {
			rows, err := r.pg.Query(ctx, `SELECT id FROM user_sessions WHERE token_family_id = $1`, familyID)
			if err == nil {
				for rows.Next() {
					var id string
					if rows.Scan(&id) == nil {
						revokedIDs = append(revokedIDs, id)
					}
				}
				rows.Close()
			}
			_, _ = r.pg.Exec(ctx, `UPDATE user_sessions SET revoked_at = CASE WHEN revoked_at = 0 THEN $2 ELSE revoked_at END WHERE token_family_id = $1`, familyID, nowMs)
		}
	} else if r.db != nil {
		_ = r.db.QueryRowContext(ctx, `SELECT token_family_id FROM user_sessions WHERE refresh_token_hash = ? LIMIT 1`, refreshTokenHash).Scan(&familyID)
		if familyID != "" {
			rows, err := r.db.QueryContext(ctx, `SELECT id FROM user_sessions WHERE token_family_id = ?`, familyID)
			if err == nil {
				for rows.Next() {
					var id string
					if rows.Scan(&id) == nil {
						revokedIDs = append(revokedIDs, id)
					}
				}
				rows.Close()
			}
			_, _ = r.db.ExecContext(ctx, `UPDATE user_sessions SET revoked_at = CASE WHEN revoked_at = 0 THEN ? ELSE revoked_at END WHERE token_family_id = ?`, nowMs, familyID)
		}
	} else {
		r.memMu.Lock()
		for _, rec := range r.mem {
			if rec.RefreshTokenHash == refreshTokenHash {
				familyID = rec.TokenFamilyID
				break
			}
		}
		if familyID != "" {
			for id, rec := range r.mem {
				if rec.TokenFamilyID == familyID {
					if rec.RevokedAt == 0 {
						rec.RevokedAt = nowMs
						r.mem[id] = rec
					}
					revokedIDs = append(revokedIDs, id)
				}
			}
		}
		r.memMu.Unlock()
	}

	if len(revokedIDs) == 0 {
		r.invalidateAllCache()
		return nil
	}
	for _, sid := range revokedIDs {
		r.invalidateCache(sid)
		if r.authStore != nil {
			_ = r.authStore.RevokeAuthSession(ctx, sid, "", nowMs)
		}
	}
	return revokedIDs
}

// RevokeOtherSessions revokes every active session of userID EXCEPT keepSessionID, returning revoked session IDs.
func (r *sessionRegistry) RevokeOtherSessions(ctx context.Context, userID, keepSessionID string) ([]string, error) {
	active, err := r.ListActiveByUser(ctx, userID, keepSessionID)
	if err != nil {
		return nil, err
	}
	revokedIDs := make([]string, 0, len(active))
	for _, sess := range active {
		if sess.ID == keepSessionID {
			continue
		}
		if err := r.RevokeSession(ctx, sess.ID, ""); err != nil {
			return revokedIDs, err
		}
		revokedIDs = append(revokedIDs, sess.ID)
	}
	return revokedIDs, nil
}

// BumpSessionVersion increments session_version for sessionID and invalidates cached tokens with old versions.
func (r *sessionRegistry) BumpSessionVersion(ctx context.Context, sessionID string) (int, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0, auth.ErrUnauthorized
	}
	r.invalidateCache(sessionID)
	var newVer int
	if r.pg != nil {
		err := r.pg.QueryRow(ctx, `UPDATE user_sessions SET session_version = session_version + 1 WHERE id = $1 RETURNING session_version`, sessionID).Scan(&newVer)
		return newVer, err
	}
	if r.db != nil {
		res, err := r.db.ExecContext(ctx, `UPDATE user_sessions SET session_version = session_version + 1 WHERE id = ?`, sessionID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, store.ErrNotFound
		}
		err = r.db.QueryRowContext(ctx, `SELECT session_version FROM user_sessions WHERE id = ?`, sessionID).Scan(&newVer)
		return newVer, err
	}
	r.memMu.Lock()
	defer r.memMu.Unlock()
	rec, ok := r.mem[sessionID]
	if !ok {
		return 0, store.ErrNotFound
	}
	rec.SessionVersion++
	r.mem[sessionID] = rec
	return rec.SessionVersion, nil
}

// --- Server-scoped securityGovernanceState (attached via sync.Map so zero server.go struct collisions!) ---

type securityGovernanceState struct {
	initOnce         sync.Once
	auditRoutesOnce  sync.Once
	backupRoutesOnce sync.Once
	sessions         *sessionRegistry
	rateLimiter      *TieredRateLimiter
	audit            *SelfhostAuditLogger
}

var serverSecurityGov sync.Map // map[*Server]*securityGovernanceState

type serverSessionLifecycleBridge struct {
	srv *Server
	reg *sessionRegistry
}

func (b *serverSessionLifecycleBridge) OnSessionCreated(ctx context.Context, sess store.AuthSessionRecord, sessionVersion int) {
	if b.reg == nil {
		return
	}
	_ = b.reg.UpsertSession(ctx, UserSessionRecord{
		ID:               sess.ID,
		UserID:           sess.UserID,
		DeviceID:         sess.DeviceID,
		DeviceName:       sess.DeviceName,
		ClientKind:       string(sess.ClientKind),
		TokenFamilyID:    sess.TokenFamilyID,
		RefreshTokenHash: sess.RefreshTokenHash,
		SessionVersion:   sessionVersion,
		CreatedAt:        sess.CreatedAt,
		LastSeenAt:       sess.CreatedAt,
		ExpiresAt:        sess.ExpiresAt,
		RevokedAt:        0,
	})
}

func (b *serverSessionLifecycleBridge) OnSessionRotated(ctx context.Context, oldSessionID string, newSess store.AuthSessionRecord, sessionVersion int) {
	if b.reg == nil {
		return
	}
	_ = b.reg.RevokeSession(ctx, oldSessionID, newSess.ID)
	b.OnSessionCreated(ctx, newSess, sessionVersion)
}

func (b *serverSessionLifecycleBridge) OnSessionRevoked(ctx context.Context, sessionID, _ string) {
	if b.reg == nil || sessionID == "" {
		return
	}
	_ = b.reg.RevokeSession(ctx, sessionID, "")
	if b.srv != nil && b.srv.hub != nil {
		b.srv.hub.EvictSession(sessionID, "session_revoked")
	}
	b.reg.fireEvictSession(sessionID)
}

func (b *serverSessionLifecycleBridge) OnRefreshTokenReused(ctx context.Context, refreshTokenHash string) {
	if b.reg == nil {
		return
	}
	revokedIDs := b.reg.RevokeFamilyByRefreshHash(ctx, refreshTokenHash)
	for _, sid := range revokedIDs {
		if b.srv != nil && b.srv.hub != nil {
			b.srv.hub.EvictSession(sid, "refresh_token_reused")
		}
		b.reg.fireEvictSession(sid)
	}
	if b.srv != nil {
		b.srv.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			Action:       "auth.refresh_token.replay_detected",
			ResourceType: "session_family",
			ResourceID:   HashSensitiveForAudit(refreshTokenHash),
			Status:       "revoked",
			Metadata: map[string]any{
				"revoked_count":   len(revokedIDs),
				"key_fingerprint": HashSensitiveForAudit(refreshTokenHash),
			},
		})
	}
}

func (s *Server) ensureSecurityGovernance(ctx context.Context) *securityGovernanceState {
	if v, ok := serverSecurityGov.Load(s); ok {
		return v.(*securityGovernanceState)
	}
	gov := &securityGovernanceState{}
	actual, loaded := serverSecurityGov.LoadOrStore(s, gov)
	gov = actual.(*securityGovernanceState)
	if !loaded {
		s.onClose = append(s.onClose, func() error {
			serverSecurityGov.Delete(s)
			return nil
		})
	}
	gov.initOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		db := s.sqlDB()
		pg := s.pgPool()
		reg, err := newSessionRegistry(ctx, db, pg, s.store, s.clock)
		if err == nil {
			gov.sessions = reg
		}
		gov.rateLimiter = NewTieredRateLimiter(RateLimiterConfig{
			TrustedProxies: ParseTrustedProxiesFromEnv(),
			Clock: func() time.Time {
				if s.clock != nil {
					return time.UnixMilli(s.clock())
				}
				return time.Now()
			},
		})
		if logger, aErr := NewSelfhostAuditLogger(ctx, db, pg, s.store, s.clock); aErr == nil {
			gov.audit = logger
		}
		if s.builtInAuth != nil && gov.sessions != nil {
			s.builtInAuth.SetSessionValidator(gov.sessions.ValidateSession)
			s.builtInAuth.SetSessionLifecycleHook(&serverSessionLifecycleBridge{srv: s, reg: gov.sessions})
		}
		if s.hub != nil && gov.sessions != nil {
			s.hub.SetSessionValidator(gov.sessions.ValidateSession)
		}
	})
	return gov
}

// initSecurityGovernance explicitly initializes Pillar 7 security governance (idempotent).
func (s *Server) initSecurityGovernance(ctx context.Context) {
	s.ensureSecurityGovernance(ctx)
}

// registerSessionEvictionHook registers callbacks invoked immediately when a session or user is revoked
// (e.g., OfficeBridge EvictSSESession / EvictSSEUser).
func (s *Server) registerSessionEvictionHook(onSession func(sessionID string), onUser func(userID string)) {
	gov := s.ensureSecurityGovernance(context.Background())
	if gov.sessions != nil {
		gov.sessions.registerEvictionHook(onSession, onUser)
	}
}

// ValidateSession exposes live session validation for HTTP middleware, WS tickets, and OfficeBridge SSE/WS.
func (s *Server) ValidateSession(ctx context.Context, sessionID string, sessionVersion int) error {
	gov := s.ensureSecurityGovernance(ctx)
	if gov.sessions != nil {
		if err := gov.sessions.ValidateSession(ctx, sessionID, sessionVersion); err != nil {
			return err
		}
	}
	if s.authMW != nil {
		return s.authMW.ValidateSession(ctx, sessionID, sessionVersion)
	}
	return nil
}

// ValidateOfficeSession matches officebridge.Service.SetSessionValidator signature.
func (s *Server) ValidateOfficeSession(ctx context.Context, userID, sessionID string, sessionVersion int) error {
	gov := s.ensureSecurityGovernance(ctx)
	if gov.sessions != nil {
		return gov.sessions.ValidateUserSession(ctx, userID, sessionID, sessionVersion)
	}
	return s.ValidateSession(ctx, sessionID, sessionVersion)
}

// ClientIPString returns the normalized real client IP using DENV_TRUSTED_PROXIES.
func (s *Server) ClientIPString(r *http.Request) string {
	gov := s.ensureSecurityGovernance(context.Background())
	if gov.rateLimiter != nil {
		if ip := gov.rateLimiter.ClientIP(r); ip.IsValid() {
			return ip.String()
		}
	}
	if ip := ExtractClientIP(r, ParseTrustedProxiesFromEnv()); ip.IsValid() {
		return ip.String()
	}
	return ""
}

// rateLimitMiddleware returns the bypass-proof, OOM-safe tiered rate limiting middleware for Server.
func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	gov := s.ensureSecurityGovernance(context.Background())
	if gov.rateLimiter == nil {
		return next
	}
	resolveUserID := func(r *http.Request) string {
		tok, ok := extractBearerToken(r)
		if !ok || s.authProv == nil {
			return ""
		}
		if p, err := s.authProv.AuthenticateAccessToken(r.Context(), tok); err == nil {
			return p.UserID
		}
		if s.mode == protocol.HostModeSelfhost && s.gate != nil {
			if boundCID := s.gate.BoundChannelID(r.Context()); boundCID != "" {
				if pt, err := s.authProv.AuthenticateChannelTicket(r.Context(), tok, boundCID); err == nil {
					return pt.UserID
				}
			}
		}
		return ""
	}
	return gov.rateLimiter.Middleware(resolveUserID)(next)
}
