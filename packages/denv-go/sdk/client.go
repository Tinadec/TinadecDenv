package sdk

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
)

const (
	DefaultOfficialHubURL = "https://denv.lincube.top"
	DefaultLocalDebugURL  = "http://127.0.0.1:8090"
)

// PresetServer describes a built-in quick-connect backend entry.
type PresetServer struct {
	ID    string
	Label string
	Desc  string
	URL   string
}

// DefaultPresets returns the built-in TinadecDenv server presets.
func DefaultPresets() []PresetServer {
	return []PresetServer{
		{
			ID:    "official",
			Label: "Tinadec 官方云中心",
			Desc:  "免自备服务器，登录即开通云工作区",
			URL:   DefaultOfficialHubURL,
		},
		{
			ID:    "local",
			Label: "本地开发调试",
			Desc:  "连接本机 denv-selfhost 8090 端口",
			URL:   DefaultLocalDebugURL,
		},
	}
}

// SetupStatus mirrors GET /api/v1/setup/status.
type SetupStatus struct {
	Initialized        bool     `json:"initialized"`
	HostMode           string   `json:"host_mode,omitempty"`
	ChannelID          string   `json:"channel_id,omitempty"`
	ChannelName        string   `json:"channel_name,omitempty"`
	WorkspaceName      string   `json:"workspace_name,omitempty"`
	Description        string   `json:"description,omitempty"`
	MemberCount        int      `json:"member_count,omitempty"`
	SpaceID            string   `json:"space_id,omitempty"`
	ServerURL          string   `json:"server_url,omitempty"`
	AllowLocalAuth     bool     `json:"allow_local_auth,omitempty"`
	GitHubAuthEnabled  bool     `json:"github_auth_enabled,omitempty"`
	OfficialAuthMode   string   `json:"official_auth_mode,omitempty"`
	OfficialURL        string   `json:"official_url,omitempty"`
	AuthMethods        []string `json:"auth_methods,omitempty"`
	RegistrationPolicy string   `json:"registration_policy,omitempty"`
}

// ProbeResult captures a connectivity test against a TinadecDenv server.
type ProbeResult struct {
	OK            bool
	NormalizedURL string
	Latency       time.Duration
	Status        *SetupStatus
	Error         string
}

// AuthMeResponse mirrors GET /api/v1/auth/me.
type AuthMeResponse struct {
	User       protocol.UserDto     `json:"user"`
	ChannelID  string               `json:"channel_id"`
	BaseRole   string               `json:"base_role"`
	RoleTagIDs []string             `json:"role_tag_ids,omitempty"`
	Status     string               `json:"status,omitempty"`
	Channel    *protocol.ChannelDto `json:"channel,omitempty"`
	IsOpsAdmin bool                 `json:"is_ops_admin,omitempty"`
}

// DirectoryMember mirrors an entry returned by GET /api/v1/directory/members.
type DirectoryMember struct {
	UserID      string `json:"user_id"`
	ChannelID   string `json:"channel_id"`
	Handle      string `json:"handle"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	StatusText  string `json:"status_text,omitempty"`
	Status      string `json:"status,omitempty"`
	BaseRole    string `json:"base_role"`
	Online      bool   `json:"online,omitempty"`
	Starred     bool   `json:"starred,omitempty"`
	IsFriend    bool   `json:"is_friend,omitempty"`
}

// SpaceSummary mirrors GET /api/v1/spaces items.
type SpaceSummary struct {
	ID          string `json:"id"`
	ChannelID   string `json:"channel_id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// APIError is returned when the server answers with a non-2xx HTTP status.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

// NormalizeServerURL validates and trims a user-supplied server URL.
func NormalizeServerURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("server URL is empty")
	}
	if !strings.HasPrefix(strings.ToLower(trimmed), "http://") &&
		!strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		return "", errors.New("server URL must start with http:// or https://")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return "", errors.New("invalid server URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// Client is a pure-Go, zero-CGO TinadecDenv REST API client shared by
// desktop and mobile MyGo clients.
type Client struct {
	mu           *sync.RWMutex // shared by the owner and all its channel views
	session      *clientSession
	scoped       bool
	loginAttempt uint64
	channelRev   uint64
	baseURL      string
	channelID    string
	httpClient   *http.Client
}

type clientSession struct {
	ctx       context.Context
	cancel    context.CancelFunc
	deviceID  string
	onRefresh func()
	tokens    *tokenRotation
	wireCtx   context.Context
	stopWires context.CancelFunc
}

// All requests sent with this pair share one refresh result, including failures
// and 401s that arrive after the exchange finished. Tokens never change in place.
type tokenRotation struct {
	access, refresh string
	done            chan struct{}
	result          *protocol.AuthResponse
	err             error
}

type requestAuth struct {
	session    *clientSession
	tokens     *tokenRotation
	channelID  string
	deviceID   string
	channelRev uint64
}

func (c *Client) authSnapshot() requestAuth {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return requestAuth{c.session, c.session.tokens, c.channelID, c.session.deviceID, c.channelRev}
}

// A channel view can be retargeted or detached without cancelling the parent
// session. Don't accept a late response solely because that login is alive.
func (c *Client) current(scope requestAuth) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session == scope.session && c.channelRev == scope.channelRev &&
		c.session.deviceID == scope.deviceID && c.session.ctx.Err() == nil
}

// ForChannel shares this login's rotation, not its channel or a subsequent login.
func (c *Client) ForChannel(channelID string) *Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return &Client{
		mu: c.mu, session: c.session, scoped: true, baseURL: c.baseURL,
		channelID: strings.TrimSpace(channelID), httpClient: c.httpClient,
	}
}

// OnRefresh binds persistence to the login, including rotations initiated by channel views.
func (c *Client) OnRefresh(persist func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.session.onRefresh = persist
}

// NewClient constructs a Client pointing at baseURL.
func NewClient(baseURL string) *Client {
	norm, err := NormalizeServerURL(baseURL)
	if err != nil {
		norm = ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		mu:      &sync.RWMutex{},
		baseURL: norm,
		session: &clientSession{
			ctx: ctx, cancel: cancel, tokens: &tokenRotation{},
			deviceID: fmt.Sprintf("mygo-%d", time.Now().UnixNano()),
		},
		httpClient: &http.Client{
			Timeout: 18 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				// Handoff codes and refresh tokens also travel in request bodies.
				if len(via) >= 10 || req.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(req.URL.Host, via[0].URL.Host) || req.URL.User != nil {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
	}
}

// BaseURL returns the currently configured server base URL.
func (c *Client) BaseURL() string {
	return c.baseURL
}

// SetAuth configures Bearer credentials and optional active X-Channel-Id scope.
func (c *Client) SetAuth(accessToken, refreshToken, channelID string) {
	c.mu.Lock()
	c.replaceAuthLocked(strings.TrimSpace(accessToken), strings.TrimSpace(refreshToken))
	c.channelID = strings.TrimSpace(channelID)
	c.mu.Unlock()
}

func (c *Client) replaceAuthLocked(access, refresh string) {
	ctx, cancel := context.WithCancel(context.Background())
	next := &clientSession{
		ctx: ctx, cancel: cancel, deviceID: c.session.deviceID,
		tokens: &tokenRotation{access: access, refresh: refresh},
	}
	if !c.scoped {
		c.session.cancel()
		next.onRefresh = c.session.onRefresh
	}
	// Explicitly authenticating a view makes it an independent owner.
	c.scoped = false
	c.session = next
	c.loginAttempt++
}

func (c *Client) beginLogin() (uint64, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loginAttempt++
	return c.loginAttempt, c.session.deviceID
}

func (c *Client) finishLogin(ctx context.Context, attempt uint64, access, refresh string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if attempt != c.loginAttempt || c.session.ctx.Err() != nil {
		return context.Canceled
	}
	if strings.TrimSpace(access) == "" || strings.TrimSpace(refresh) == "" {
		return errors.New("incomplete login response")
	}
	c.replaceAuthLocked(strings.TrimSpace(access), strings.TrimSpace(refresh))
	return nil
}

// SetChannelID updates the active X-Channel-Id header for multi-tenant Official Cloud workspaces.
func (c *Client) SetChannelID(channelID string) {
	channelID = strings.TrimSpace(channelID)
	c.mu.Lock()
	if c.channelID != channelID {
		c.channelID = channelID
		c.channelRev++
	}
	c.mu.Unlock()
}

// AuthTokens returns one matching credential pair for persistence.
func (c *Client) AuthTokens() (accessToken, refreshToken string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.session.ctx.Err() != nil {
		return "", ""
	}
	return c.session.tokens.access, c.session.tokens.refresh
}

// AccessToken returns the current Bearer token.
func (c *Client) AccessToken() string {
	access, _ := c.AuthTokens()
	return access
}

// RefreshToken returns the current refresh token.
func (c *Client) RefreshToken() string {
	_, refresh := c.AuthTokens()
	return refresh
}

// ChannelID returns the active channel scope ID.
func (c *Client) ChannelID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.channelID
}

// DeviceID returns the stable device identifier used for auth, read-acks, and ctrl.hello.
func (c *Client) DeviceID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session.deviceID
}

// SetDeviceID overrides the device identifier for this client instance.
func (c *Client) SetDeviceID(id string) {
	if trimmed := strings.TrimSpace(id); trimmed != "" {
		c.mu.Lock()
		c.session.deviceID = trimmed
		c.mu.Unlock()
	}
}

// ProbeServer tests connectivity to any candidate TinadecDenv backend URL.
func (c *Client) ProbeServer(ctx context.Context, rawURL string) ProbeResult {
	norm, err := NormalizeServerURL(rawURL)
	if err != nil {
		return ProbeResult{OK: false, Error: err.Error()}
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, norm+"/api/v1/setup/status", nil)
	if err != nil {
		return ProbeResult{OK: false, NormalizedURL: norm, Error: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	latency := time.Since(start)
	if err != nil {
		return ProbeResult{OK: false, NormalizedURL: norm, Latency: latency, Error: err.Error()}
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ProbeResult{
			OK:            false,
			NormalizedURL: norm,
			Latency:       latency,
			Error:         fmt.Sprintf("HTTP %d from /api/v1/setup/status", resp.StatusCode),
		}
	}
	var st SetupStatus
	if err := json.Unmarshal(body, &st); err != nil {
		return ProbeResult{
			OK:            false,
			NormalizedURL: norm,
			Latency:       latency,
			Error:         "Target did not return valid TinadecDenv JSON",
		}
	}
	return ProbeResult{
		OK:            true,
		NormalizedURL: norm,
		Latency:       latency,
		Status:        &st,
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, auth bool, body any, out any) error {
	if !auth {
		return c.doJSONWith(ctx, method, path, nil, body, out)
	}
	scope := c.authSnapshot()
	return c.doJSONWith(ctx, method, path, &scope, body, out)
}

func (c *Client) doJSONWith(ctx context.Context, method, path string, scope *requestAuth, body any, out any) error {
	if c.baseURL == "" {
		return errors.New("server URL is not configured")
	}

	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(buf)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if scope != nil && strings.HasPrefix(path, "/api/v1/channels/chn_") {
		scope.channelID = ""
	}
	resp, err := c.doRequest(req, scope)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if scope != nil && !c.current(*scope) {
		return context.Canceled
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp.StatusCode, raw)
	}

	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Login authenticates with handle/email + password and saves the returned JWT tokens.
func (c *Client) Login(ctx context.Context, identifier, password string) (*protocol.AuthResponse, error) {
	attempt, devID := c.beginLogin()

	payload := map[string]any{
		"identifier":  strings.TrimSpace(identifier),
		"password":    password,
		"device_id":   devID,
		"device_name": "TinadecDenv MyGo Native",
		"client_kind": "mygo_desktop",
	}
	var res protocol.AuthResponse
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/auth/login", false, payload, &res); err != nil {
		return nil, err
	}
	if err := c.finishLogin(ctx, attempt, res.AccessToken, res.RefreshToken); err != nil {
		return nil, err
	}
	return &res, nil
}

// Retry a 401 once, retaining the request's original channel and replayable body.
func (c *Client) doRequest(req *http.Request, scope *requestAuth) (*http.Response, error) {
	if scope == nil {
		return c.httpClient.Do(req)
	}
	if scope.channelID != "" {
		req.Header.Set("X-Channel-Id", scope.channelID)
	}
	for attempt := 0; ; attempt++ {
		if !c.current(*scope) {
			return nil, context.Canceled
		}
		if scope.tokens.access != "" {
			req.Header.Set("Authorization", "Bearer "+scope.tokens.access)
		}
		response, err := c.httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		if !c.current(*scope) {
			response.Body.Close()
			return nil, context.Canceled
		}
		if attempt != 0 || response.StatusCode != http.StatusUnauthorized || scope.tokens.access == "" || scope.tokens.refresh == "" ||
			(req.Body != nil && req.GetBody == nil) {
			return response, nil
		}
		response.Body.Close()
		if err := c.refresh(req.Context(), *scope); err != nil {
			return nil, err
		}
		c.mu.RLock()
		scope.tokens = scope.session.tokens
		c.mu.RUnlock()
		req = req.Clone(req.Context())
		if req.GetBody != nil {
			req.Body, err = req.GetBody()
			if err != nil {
				return nil, err
			}
		}
	}
}

// RefreshAuth exchanges the refresh token for a fresh access token.
func (c *Client) RefreshAuth(ctx context.Context) (*protocol.AuthResponse, error) {
	scope := c.authSnapshot()
	if err := c.refresh(ctx, scope); err != nil {
		return nil, err
	}
	res := *scope.tokens.result
	return &res, nil
}

func (c *Client) refresh(ctx context.Context, scope requestAuth) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s, pair := scope.session, scope.tokens
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if pair.refresh == "" {
		return errors.New("no refresh token")
	}
	c.mu.Lock()
	if pair.done == nil {
		pair.done = make(chan struct{})
		// The server consumes the refresh token once. A cancelled workspace
		// must not discard the new pair for the other views of this login.
		go c.rotate(scope)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return context.Canceled
	case <-pair.done:
		if !c.current(scope) {
			return context.Canceled
		}
		return pair.err
	}
}

func (c *Client) rotate(scope requestAuth) {
	s, pair := scope.session, scope.tokens
	defer close(pair.done)
	var res protocol.AuthResponse
	err := c.doJSON(s.ctx, http.MethodPost, "/api/v1/auth/refresh", false, protocol.RefreshRequest{
		RefreshToken: pair.refresh, DeviceID: scope.deviceID,
	}, &res)
	if err == nil && (strings.TrimSpace(res.AccessToken) == "" || strings.TrimSpace(res.RefreshToken) == "") {
		err = errors.New("incomplete refresh response")
	}
	c.mu.Lock()
	if s.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	if err != nil {
		pair.err = err
		// Only requests started after this failure may try again.
		s.tokens = &tokenRotation{access: pair.access, refresh: pair.refresh}
		c.mu.Unlock()
		return
	}
	pair.result = &res
	s.tokens = &tokenRotation{access: res.AccessToken, refresh: res.RefreshToken}
	// Tickets and authenticated sockets carry the old server session ID.
	if s.stopWires != nil {
		s.stopWires()
		s.wireCtx, s.stopWires = nil, nil
	}
	onRefresh := s.onRefresh
	c.mu.Unlock()
	if onRefresh != nil && s.ctx.Err() == nil {
		onRefresh()
	}
}

// GetMe fetches the authenticated user profile and active channel scope.
func (c *Client) GetMe(ctx context.Context) (*AuthMeResponse, error) {
	var res AuthMeResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/auth/me", true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ListSpaces fetches spaces visible in the current channel.
func (c *Client) ListSpaces(ctx context.Context) ([]SpaceSummary, error) {
	var res struct {
		Items []SpaceSummary `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/spaces", true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// ListConversations returns the signed-in user’s active, non-archived conversations.
func (c *Client) ListConversations(ctx context.Context) ([]protocol.ConversationDto, error) {
	var res struct {
		Items []struct {
			protocol.ConversationDto
			Archived bool `json:"archived"`
		} `json:"items"`
	}
	scope := c.authSnapshot()
	if err := c.doJSONWith(ctx, http.MethodGet, "/api/v1/conversations", &scope, nil, &res); err != nil {
		return nil, err
	}
	if res.Items == nil {
		return nil, errors.New("missing conversation list")
	}
	items := make([]protocol.ConversationDto, 0, len(res.Items))
	for _, item := range res.Items {
		if !item.Archived && item.ID != "" && (item.ChannelID == "" || scope.channelID == "" || item.ChannelID == scope.channelID) {
			items = append(items, item.ConversationDto)
		}
	}
	return items, nil
}

// WSTicketResponse mirrors POST /api/v1/ws/ticket.
type WSTicketResponse struct {
	Ticket           string `json:"ticket"`
	ExpiresInSeconds int    `json:"expires_in_seconds"`
}

// ChannelAvatarUploadResponse mirrors POST /api/v1/channel/avatar.
type ChannelAvatarUploadResponse struct {
	AvatarURL string               `json:"avatar_url"`
	Channel   *protocol.ChannelDto `json:"channel,omitempty"`
}

// SendMessageOptions carries optional IM reply/thread/metadata fields.
type SendMessageOptions struct {
	BodyText     string
	ReplyToID    string
	ThreadRootID string
	ClientMsgID  string
	PayloadJSON  map[string]any
}

// CreateWSTicket requests a single-use WebSocket upgrade ticket for /ws/v1.
func (c *Client) CreateWSTicket(ctx context.Context) (*WSTicketResponse, error) {
	scope := c.authSnapshot()
	return c.createWSTicket(ctx, &scope)
}

func (c *Client) createWSTicket(ctx context.Context, scope *requestAuth) (*WSTicketResponse, error) {
	var res WSTicketResponse
	if err := c.doJSONWith(ctx, http.MethodPost, "/api/v1/ws/ticket", scope, nil, &res); err != nil {
		return nil, err
	}
	if strings.TrimSpace(res.Ticket) == "" {
		return nil, errors.New("ws ticket response returned empty ticket")
	}
	return &res, nil
}

// GetChannel fetches the active channel metadata (including avatar_url) and policy.
func (c *Client) GetChannel(ctx context.Context) (*protocol.ChannelGetResponse, error) {
	var res protocol.ChannelGetResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/channel", true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// PatchChannel updates the active channel's name, description, avatar_url, or default chat style.
func (c *Client) PatchChannel(ctx context.Context, patch protocol.ChannelPatchRequest) (*protocol.ChannelGetResponse, error) {
	var res protocol.ChannelGetResponse
	if err := c.doJSON(ctx, http.MethodPatch, "/api/v1/channel", true, patch, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// UploadChannelAvatar uploads a channel icon image via POST /api/v1/channel/avatar (owner/admin only).
func (c *Client) UploadChannelAvatar(ctx context.Context, data []byte, mimeType string) (*ChannelAvatarUploadResponse, error) {
	scope := c.authSnapshot()
	if c.baseURL == "" {
		return nil, errors.New("server URL is not configured")
	}
	if len(data) == 0 {
		return nil, errors.New("channel avatar image data is empty")
	}
	ct := strings.TrimSpace(mimeType)
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/channel/avatar", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", ct)

	resp, err := c.doRequest(req, &scope)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp.StatusCode, raw)
	}
	var out ChannelAvatarUploadResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func parseAPIError(status int, raw []byte) error {
	var errPayload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
		Code    string `json:"code"`
	}
	_ = json.Unmarshal(raw, &errPayload)
	msg := errPayload.Message
	if msg == "" {
		msg = errPayload.Detail
	}
	if msg == "" {
		msg = errPayload.Error
	}
	if msg == "" {
		msg = strings.TrimSpace(string(raw))
	}
	return &APIError{
		StatusCode: status,
		Code:       errPayload.Code,
		Message:    msg,
	}
}

// ConversationPatch carries mutable fields for PATCH /api/v1/conversations/{id}.
type ConversationPatch struct {
	Title       *string `json:"title,omitempty"`
	Topic       *string `json:"topic,omitempty"`
	Description *string `json:"description,omitempty"`
	AvatarURL   *string `json:"avatar_url,omitempty"`
	Archived    *bool   `json:"archived,omitempty"`
}

// IsGlobalDMID reports whether conversationID refers to a global Hub DM (dmc_* or legacy dm_*).
func IsGlobalDMID(conversationID string) bool {
	return strings.HasPrefix(conversationID, protocol.IdPrefixDMConversation) ||
		strings.HasPrefix(conversationID, "dm_")
}

// InboxItem mirrors GET /api/v1/inbox items.
type InboxItem struct {
	ItemID            string `json:"item_id"`
	SourceType        string `json:"source_type"`
	SourceID          string `json:"source_id"`
	Category          string `json:"category"`
	ChannelID         string `json:"channel_id"`
	SpaceID           string `json:"space_id,omitempty"`
	ThreadID          string `json:"thread_id,omitempty"`
	GateKind          string `json:"gate_kind,omitempty"`
	ConversationID    string `json:"conversation_id,omitempty"`
	ConversationTitle string `json:"conversation_title,omitempty"`
	MessageID         string `json:"message_id,omitempty"`
	MessageSeq        int64  `json:"message_seq,omitempty"`
	WorkItemID        string `json:"work_item_id,omitempty"`
	ApprovalID        string `json:"approval_id,omitempty"`
	Title             string `json:"title"`
	Preview           string `json:"preview"`
	ActorID           string `json:"actor_id,omitempty"`
	ActorName         string `json:"actor_name,omitempty"`
	Read              bool   `json:"read"`
	CreatedAt         int64  `json:"created_at"`
}

// InboxResponse mirrors GET /api/v1/inbox.
type InboxResponse struct {
	Items            []InboxItem    `json:"items"`
	UnreadCount      int            `json:"unread_count"`
	CountsByCategory map[string]int `json:"counts_by_category,omitempty"`
	NextCursor       string         `json:"next_cursor,omitempty"`
}

func extractDMBodyText(bodyJSON map[string]json.RawMessage) string {
	for _, key := range []string{"text", "body"} {
		if raw, ok := bodyJSON[key]; ok && len(raw) > 0 {
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				return s
			}
		}
	}
	return ""
}

func dmMessageToMessageDto(dm protocol.DmMessageDto, fallbackConvID string) protocol.MessageDto {
	convID := dm.DMID
	if convID == "" {
		convID = fallbackConvID
	}
	var reply string
	var replyID *string
	if json.Unmarshal(dm.BodyJSON["reply_to_id"], &reply) == nil && reply != "" {
		replyID = &reply
	}
	return protocol.MessageDto{
		ReplyToID:      replyID,
		ID:             dm.ID,
		ConversationID: convID,
		Seq:            dm.Seq,
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       dm.SenderID,
		ClientMsgID:    dm.ClientMsgID,
		Kind:           protocol.MessageKind(dm.Kind),
		BodyText:       extractDMBodyText(dm.BodyJSON),
		PayloadJSON:    dm.BodyJSON,
		CreatedAt:      dm.CreatedAt,
		EditedAt:       dm.EditedAt,
		RecalledAt:     dm.RecalledAt,
	}
}

func dmConversationToConversationDto(dm protocol.DmConversationDto, selfUserID string) protocol.ConversationDto {
	title := ""
	var readSeq int64
	for _, mem := range dm.Members {
		if selfUserID != "" && mem.UserID == selfUserID {
			readSeq = mem.ReadSeq
			continue
		}
		if title == "" {
			if mem.User != nil && strings.TrimSpace(mem.User.DisplayName) != "" {
				title = mem.User.DisplayName
			} else if mem.User != nil && strings.TrimSpace(mem.User.Handle) != "" {
				title = "@" + mem.User.Handle
			} else if mem.UserID != "" {
				title = mem.UserID
			}
		}
	}
	if title == "" {
		title = "私信会话"
	}
	var preview *string
	var sentAt *int64
	if dm.LastMessage != nil {
		sentAt = &dm.LastMessage.CreatedAt
		if t := extractDMBodyText(dm.LastMessage.BodyJSON); t != "" {
			preview = &t
		}
	}
	return protocol.ConversationDto{
		ID:              dm.ID,
		Kind:            protocol.ConversationKindMemberDM,
		Visibility:      protocol.ConversationVisibilityPrivate,
		Title:           title,
		LastSeq:         dm.LastSeq,
		ReadSeq:         readSeq,
		LastPreviewText: preview,
		LastMessageAt:   sentAt,
		CreatedAt:       dm.CreatedAt,
		UpdatedAt:       dm.UpdatedAt,
	}
}

// ListGlobalDMs fetches global direct message conversations (dm_*) from GET /api/v1/dms
// and converts them into ConversationDto entries suitable for unified IM lists.
func (c *Client) ListGlobalDMs(ctx context.Context, selfUserID ...string) ([]protocol.ConversationDto, error) {
	selfID := ""
	if len(selfUserID) > 0 {
		selfID = strings.TrimSpace(selfUserID[0])
	}
	var res protocol.DmListResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/dms", true, nil, &res); err != nil {
		return nil, err
	}
	out := make([]protocol.ConversationDto, 0, len(res.Items))
	for _, dm := range res.Items {
		out = append(out, dmConversationToConversationDto(dm, selfID))
	}
	return out, nil
}

// ConversationAvatarUploadResponse mirrors POST /api/v1/conversations/{id}/avatar.
type ConversationAvatarUploadResponse struct {
	AvatarURL    string                    `json:"avatar_url"`
	Conversation *protocol.ConversationDto `json:"conversation,omitempty"`
}

// UploadConversationAvatar uploads a group chat icon via POST /api/v1/conversations/{id}/avatar.
func (c *Client) UploadConversationAvatar(ctx context.Context, conversationID string, data []byte, mimeType string) (*ConversationAvatarUploadResponse, error) {
	scope := c.authSnapshot()
	if conversationID == "" || IsGlobalDMID(conversationID) {
		return nil, errors.New("expected a channel group")
	}
	if c.baseURL == "" {
		return nil, errors.New("server URL is not configured")
	}
	if len(data) == 0 {
		return nil, errors.New("conversation avatar image data is empty")
	}
	ct := strings.TrimSpace(mimeType)
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	reqURL := fmt.Sprintf("%s/api/v1/conversations/%s/avatar", c.baseURL, url.PathEscape(conversationID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", ct)
	resp, err := c.doRequest(req, &scope)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp.StatusCode, raw)
	}
	var out ConversationAvatarUploadResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if !c.current(scope) {
		return nil, context.Canceled
	}
	conv := out.Conversation
	if out.AvatarURL == "" || conv == nil || conv.ID != conversationID || conv.ChannelID != scope.channelID ||
		(conv.Kind != protocol.ConversationKindGroup && conv.Kind != protocol.ConversationKindAnnouncement) ||
		conv.AvatarURL == nil || *conv.AvatarURL != out.AvatarURL {
		return nil, errors.New("invalid conversation avatar receipt")
	}
	return &out, nil
}

// DecideApproval submits an approval or rejection decision for an Agent execution gate.
func (c *Client) DecideApproval(ctx context.Context, approvalID string, decision protocol.ApprovalDecisionValue, reason string) error {
	path := fmt.Sprintf("/api/v1/exec/approvals/%s/decision", url.PathEscape(approvalID))
	body := map[string]any{
		"approval_id":     approvalID,
		"decision":        decision,
		"idempotency_key": fmt.Sprintf("idem_%d", time.Now().UnixNano()),
	}
	if strings.TrimSpace(reason) != "" {
		body["reason"] = strings.TrimSpace(reason)
	}
	return c.doJSON(ctx, http.MethodPost, path, true, body, nil)
}

// PatchConversation updates a conversation's title, topic/announcement, avatar, or archived state.
func (c *Client) PatchConversation(ctx context.Context, conversationID string, patch ConversationPatch) (*protocol.ConversationDto, error) {
	if conversationID == "" || IsGlobalDMID(conversationID) {
		return nil, errors.New("expected a channel group")
	}
	path := fmt.Sprintf("/api/v1/conversations/%s", url.PathEscape(conversationID))
	var res struct {
		protocol.ConversationDto
		Topic       *string `json:"topic"`
		Description *string `json:"description"`
		Archived    *bool   `json:"archived"`
	}
	scope := c.authSnapshot()
	if err := c.doJSONWith(ctx, http.MethodPatch, path, &scope, patch, &res); err != nil {
		return nil, err
	}
	var avatar string
	if res.AvatarURL != nil {
		avatar = *res.AvatarURL
	}
	if res.ID != conversationID || res.ChannelID != scope.channelID ||
		(res.Kind != protocol.ConversationKindGroup && res.Kind != protocol.ConversationKindAnnouncement) ||
		(patch.Title != nil && res.Title != strings.TrimSpace(*patch.Title)) ||
		(patch.Topic != nil && (res.Topic == nil || *res.Topic != strings.TrimSpace(*patch.Topic))) ||
		(patch.Description != nil && (res.Description == nil || *res.Description != strings.TrimSpace(*patch.Description))) ||
		(patch.AvatarURL != nil && avatar != strings.TrimSpace(*patch.AvatarURL)) ||
		(patch.Archived != nil && (res.Archived == nil || *patch.Archived != *res.Archived)) {
		return nil, errors.New("invalid conversation update receipt")
	}
	return &res.ConversationDto, nil
}

// ListInbox fetches actionable mentions, replies, and approvals from GET /api/v1/inbox.
func (c *Client) ListInbox(ctx context.Context, filter string, unreadOnly bool, limit int, cursor string) (*InboxResponse, error) {
	if limit <= 0 {
		limit = 30
	}
	q := url.Values{}
	q.Set("limit", fmt.Sprintf("%d", limit))
	if strings.TrimSpace(filter) != "" {
		q.Set("filter", strings.TrimSpace(filter))
	}
	if unreadOnly {
		q.Set("unread_only", "1")
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var res InboxResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/inbox?"+q.Encode(), true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// MarkInboxRead marks specific inbox items (or all items) as read via POST /api/v1/inbox/read.
func (c *Client) MarkInboxRead(ctx context.Context, itemIDs []string, markAll bool) (int, error) {
	return c.markInbox(ctx, itemIDs, markAll, "")
}

// MarkInboxCategoryRead includes notifications beyond the loaded page.
func (c *Client) MarkInboxCategoryRead(ctx context.Context, category string) (int, error) {
	if strings.TrimSpace(category) == "" {
		return 0, errors.New("missing inbox category")
	}
	return c.markInbox(ctx, nil, true, category)
}

func (c *Client) markInbox(ctx context.Context, itemIDs []string, markAll bool, category string) (int, error) {
	var res struct {
		UnreadCount int `json:"unread_count"`
	}
	body := map[string]any{"mark_all": markAll}
	if category != "" {
		body["category"] = category
	}
	if len(itemIDs) != 0 {
		body["item_ids"] = itemIDs
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/inbox/read", true, body, &res)
	return res.UnreadCount, err
}

// CreateConversation submits the audience and initial membership in one request.
func (c *Client) CreateConversation(ctx context.Context, req protocol.CreateConversationRequest) (*protocol.ConversationDto, error) {
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || req.Visibility == nil || !req.Visibility.Valid() || !req.Kind.Valid() {
		return nil, errors.New("conversation title, kind and visibility are required")
	}
	scope := c.authSnapshot()
	var res struct {
		protocol.ConversationDto
		Members []ConversationMember `json:"members"`
	}
	if err := c.doJSONWith(ctx, http.MethodPost, "/api/v1/conversations", &scope, req, &res); err != nil {
		return nil, err
	}
	if res.ID == "" || IsGlobalDMID(res.ID) || res.Title != req.Title || res.Kind != req.Kind || res.Visibility != *req.Visibility || (scope.channelID != "" && res.ChannelID != scope.channelID) {
		return nil, errors.New("invalid conversation creation receipt")
	}
	if !membersConfirmed(res.Members, req.MemberRefs) {
		return nil, errors.New("server did not confirm all selected members")
	}
	return &res.ConversationDto, nil
}

// SetConversationPinned changes the caller's conversation ordering, not a message pin.
func (c *Client) SetConversationPinned(ctx context.Context, id string, pinned bool) error {
	if id == "" || IsGlobalDMID(id) {
		return errors.New("pinning requires a channel conversation")
	}
	var saved struct {
		ID     string `json:"conversation_id"`
		Pinned *bool  `json:"pinned"`
	}
	if err := c.doJSON(ctx, http.MethodPut, "/api/v1/conversations/"+url.PathEscape(id)+"/pin", true, map[string]bool{"pinned": pinned}, &saved); err != nil {
		return err
	}
	if saved.ID != id || saved.Pinned == nil || *saved.Pinned != pinned {
		return errors.New("invalid conversation pin receipt")
	}
	return nil
}

// SetConversationNotificationPref changes the caller's inbox delivery for one conversation.
func (c *Client) SetConversationNotificationPref(ctx context.Context, id, pref string) error {
	if id == "" || IsGlobalDMID(id) || (pref != "all" && pref != "mentions" && pref != "muted") {
		return errors.New("invalid channel notification preference")
	}
	var saved struct {
		ID         string `json:"conversation_id"`
		Preference string `json:"preference"`
		Muted      *bool  `json:"muted"`
	}
	if err := c.doJSON(ctx, http.MethodPut, "/api/v1/conversations/"+url.PathEscape(id)+"/notification-pref", true, map[string]string{"preference": pref}, &saved); err != nil {
		return err
	}
	if saved.ID != id || saved.Preference != pref || saved.Muted == nil || *saved.Muted != (pref == "muted") {
		return errors.New("invalid conversation notification receipt")
	}
	return nil
}

// ListMessages fetches recent messages for a channel conversation (cnv_*) or global DM (dm_*).
func (c *Client) ListMessages(ctx context.Context, conversationID string, limit int) ([]protocol.MessageDto, error) {
	return c.ListMessagesAfterSeq(ctx, conversationID, 0, limit)
}

// ListMessagesAfterSeq fetches messages incrementally after afterSeq (or latest when afterSeq <= 0).
func (c *Client) ListMessagesAfterSeq(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]protocol.MessageDto, error) {
	page, err := c.MessagePage(ctx, conversationID, 0, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

// MessagePage returns messages in sequence order. Cursors are exclusive;
// omit both to read the live tail. Group chats and DMs share this view.
func (c *Client) MessagePage(ctx context.Context, conversationID string, beforeSeq, afterSeq int64, limit int) (*protocol.MessagesPageResponse, error) {
	if afterSeq > 0 {
		if beforeSeq > 0 {
			return nil, errors.New("choose either before_seq or after_seq")
		}
		return c.MessagePageAfter(ctx, conversationID, afterSeq, limit)
	}
	return c.messagePage(ctx, conversationID, beforeSeq, nil, limit)
}

// MessagePageAfter reads forward, including from the first message when afterSeq is zero.
func (c *Client) MessagePageAfter(ctx context.Context, conversationID string, afterSeq int64, limit int) (*protocol.MessagesPageResponse, error) {
	return c.messagePage(ctx, conversationID, 0, &afterSeq, limit)
}

func (c *Client) messagePage(ctx context.Context, conversationID string, beforeSeq int64, afterSeq *int64, limit int) (*protocol.MessagesPageResponse, error) {
	if limit <= 0 {
		limit = 50
	}
	isDM := IsGlobalDMID(conversationID)
	prefix := "/api/v1/conversations/"
	if isDM {
		prefix = "/api/v1/dms/"
	}
	path := fmt.Sprintf("%s%s/messages?limit=%d", prefix, url.PathEscape(conversationID), limit)
	if beforeSeq > 0 {
		path += fmt.Sprintf("&before_seq=%d", beforeSeq)
	} else if afterSeq != nil {
		path += fmt.Sprintf("&after_seq=%d", *afterSeq)
	}
	var page protocol.MessagesPageResponse
	if isDM {
		var raw struct {
			Items         []json.RawMessage `json:"items"`
			HasMore       bool              `json:"has_more"`
			NextBeforeSeq *int64            `json:"next_before_seq"`
			NextAfterSeq  *int64            `json:"next_after_seq"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &raw); err != nil {
			return nil, err
		}
		out := make([]protocol.MessageDto, 0, len(raw.Items))
		for _, item := range raw.Items {
			var dm protocol.DmMessageDto
			if json.Unmarshal(item, &dm) == nil && dm.ID != "" && (dm.DMID != "" || len(dm.BodyJSON) > 0) {
				out = append(out, dmMessageToMessageDto(dm, conversationID))
				continue
			}
			var msg protocol.MessageDto
			if json.Unmarshal(item, &msg) == nil && msg.ID != "" {
				if msg.ConversationID == "" {
					msg.ConversationID = conversationID
				}
				out = append(out, msg)
			}
		}
		page.Items, page.HasMore = out, raw.HasMore
		page.NextBeforeSeq, page.NextAfterSeq = raw.NextBeforeSeq, raw.NextAfterSeq
	} else if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// MessagesAround returns a bounded context for a search or inbox result without
// advancing the read cursor or replacing the live conversation window.
func (c *Client) MessagesAround(ctx context.Context, conversationID string, seq int64) (*protocol.MessagesPageResponse, error) {
	path := fmt.Sprintf("/api/v1/conversations/%s/messages?around_seq=%d&limit=41", url.PathEscape(conversationID), seq)
	var page protocol.MessagesPageResponse
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// SendMessage posts a text message to conversationID (supporting both cnv_* and dm_*).
func (c *Client) SendMessage(ctx context.Context, conversationID, bodyText string) (*protocol.MessageDto, error) {
	return c.SendMessageWithOptions(ctx, conversationID, SendMessageOptions{BodyText: bodyText})
}

// SendMessageWithOptions posts a text message with optional quote/reply, thread root, and metadata.
func (c *Client) SendMessageWithOptions(ctx context.Context, conversationID string, opts SendMessageOptions) (*protocol.MessageDto, error) {
	isDM := IsGlobalDMID(conversationID)
	clientMsgID := strings.TrimSpace(opts.ClientMsgID)
	if clientMsgID == "" {
		clientMsgID = "mygo_" + rand.Text()
	}

	var path string
	body := map[string]any{"client_msg_id": clientMsgID, "kind": "text"}
	if isDM {
		path = fmt.Sprintf("/api/v1/dms/%s/messages", url.PathEscape(conversationID))
		if opts.ThreadRootID != "" || len(opts.PayloadJSON) != 0 {
			return nil, errors.New("私信不支持话题或附件")
		}
		if opts.ReplyToID == "" {
			body["body"] = opts.BodyText
		} else {
			body["body_json"] = map[string]string{"text": opts.BodyText, "reply_to_id": opts.ReplyToID}
		}
	} else {
		path = fmt.Sprintf("/api/v1/conversations/%s/messages", url.PathEscape(conversationID))
		body["body_text"] = opts.BodyText
		if id := strings.TrimSpace(opts.ReplyToID); id != "" {
			body["reply_to_id"] = id
		}
		if id := strings.TrimSpace(opts.ThreadRootID); id != "" {
			body["thread_root_id"] = id
		}
		if len(opts.PayloadJSON) > 0 {
			body["payload_json"] = opts.PayloadJSON
		}
	}

	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodPost, path, true, body, &raw); err != nil {
		return nil, err
	}

	// A direct HTTP receipt may omit the request's identity. Never use a
	// conflicting receipt to acknowledge a different conversation or send.
	var msg protocol.MessageDto
	if isDM {
		var dm protocol.DmMessageDto
		if json.Unmarshal(raw, &dm) == nil && dm.ID != "" && (dm.DMID != "" || len(dm.BodyJSON) > 0) {
			msg = dmMessageToMessageDto(dm, conversationID)
		}
	}
	if msg.ID == "" {
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		if msg.ID == "" {
			var wrapped struct {
				Message protocol.MessageDto `json:"message"`
			}
			if err := json.Unmarshal(raw, &wrapped); err != nil || wrapped.Message.ID == "" {
				return nil, errors.New("server returned unexpected message payload without id")
			}
			msg = wrapped.Message
		}
	}
	root, reply := strings.TrimSpace(opts.ThreadRootID), strings.TrimSpace(opts.ReplyToID)
	if strings.HasPrefix(msg.ID, "local_") || (msg.ConversationID != "" && msg.ConversationID != conversationID) ||
		(msg.ClientMsgID != "" && msg.ClientMsgID != clientMsgID) ||
		(msg.ThreadRootID != nil && *msg.ThreadRootID != root) || (msg.ReplyToID != nil && *msg.ReplyToID != reply) {
		return nil, errors.New("server returned a receipt for a different message")
	}
	msg.ConversationID, msg.ClientMsgID = conversationID, clientMsgID
	if root != "" && msg.ThreadRootID == nil {
		msg.ThreadRootID = &root
	}
	if reply != "" && msg.ReplyToID == nil {
		msg.ReplyToID = &reply
	}
	return &msg, nil
}

// MarkReadAck returns the cursor committed by the server, not the requested sequence.
func (c *Client) MarkReadAck(ctx context.Context, conversationID string, readSeq int64) (int64, error) {
	if strings.TrimSpace(conversationID) == "" || readSeq <= 0 {
		return 0, nil
	}
	scope := c.authSnapshot()
	payload := struct {
		Seq    int64  `json:"read_seq"`
		Device string `json:"source_device_id,omitempty"`
	}{Seq: readSeq}
	collection := "conversations"
	if IsGlobalDMID(conversationID) {
		collection = "dms"
	} else {
		payload.Device = scope.deviceID
	}
	path := "/api/v1/" + collection + "/" + url.PathEscape(conversationID) + "/read-ack"
	var ack struct {
		ConversationID string `json:"conversation_id"`
		DMID           string `json:"dm_id"`
		ReadSeq        *int64 `json:"read_seq"`
	}
	if err := c.doJSONWith(ctx, http.MethodPost, path, &scope, payload, &ack); err != nil {
		return 0, err
	}
	if ack.ReadSeq == nil || *ack.ReadSeq < 0 || (ack.ConversationID != "" && ack.ConversationID != conversationID) || (ack.DMID != "" && ack.DMID != conversationID) {
		return 0, errors.New("invalid read acknowledgement")
	}
	return *ack.ReadSeq, nil
}

// EditMessage edits an existing message's text content.
func (c *Client) EditMessage(ctx context.Context, conversationID, messageID, bodyText string) (*protocol.MessageDto, error) {
	path := fmt.Sprintf("/api/v1/conversations/%s/messages/%s", url.PathEscape(conversationID), url.PathEscape(messageID))
	var res protocol.MessageDto
	if err := c.doJSON(ctx, http.MethodPatch, path, true, map[string]any{
		"body_text": bodyText,
	}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// RecallMessage recalls (soft-deletes) a message.
func (c *Client) RecallMessage(ctx context.Context, conversationID, messageID string) (*protocol.MessageDto, error) {
	path := fmt.Sprintf("/api/v1/conversations/%s/messages/%s", url.PathEscape(conversationID), url.PathEscape(messageID))
	var res protocol.MessageDto
	if err := c.doJSON(ctx, http.MethodDelete, path, true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ToggleReaction adds or removes an emoji reaction on a message.
func (c *Client) ToggleReaction(ctx context.Context, messageID, emoji string) (*protocol.ReactionToggleDto, error) {
	path := fmt.Sprintf("/api/v1/messages/%s/reactions", url.PathEscape(messageID))
	var res protocol.ReactionToggleDto
	if err := c.doJSON(ctx, http.MethodPost, path, true, map[string]any{
		"emoji": strings.TrimSpace(emoji),
	}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// PinMessage pins a message in its conversation.
func (c *Client) PinMessage(ctx context.Context, messageID string) (*protocol.MessageDto, error) {
	path := fmt.Sprintf("/api/v1/messages/%s/pin", url.PathEscape(messageID))
	var res protocol.MessageDto
	if err := c.doJSON(ctx, http.MethodPost, path, true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// UnpinMessage unpins a previously pinned message.
func (c *Client) UnpinMessage(ctx context.Context, messageID string) (*protocol.MessageDto, error) {
	path := fmt.Sprintf("/api/v1/messages/%s/pin", url.PathEscape(messageID))
	var res protocol.MessageDto
	if err := c.doJSON(ctx, http.MethodDelete, path, true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// SearchMessages performs full-text search across messages, files, and work items.
func (c *Client) SearchMessages(ctx context.Context, query, conversationID string, limit int) (*protocol.SearchResponse, error) {
	return c.search(ctx, query, conversationID, "", "", limit)
}

// SearchMessagePage requests only message matches, so unrelated files and work
// items cannot advance the opaque continuation cursor.
func (c *Client) SearchMessagePage(ctx context.Context, query, conversationID, cursor string, limit int) (*protocol.SearchResponse, error) {
	return c.search(ctx, query, conversationID, protocol.SearchScopeMessages, cursor, limit)
}

func (c *Client) search(ctx context.Context, query, conversationID string, scope protocol.SearchScope, cursor string, limit int) (*protocol.SearchResponse, error) {
	if limit <= 0 {
		limit = 30
	}
	q := url.Values{}
	q.Set("q", strings.TrimSpace(query))
	q.Set("limit", fmt.Sprintf("%d", limit))
	if scope != "" {
		q.Set("scope", string(scope))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if strings.TrimSpace(conversationID) != "" {
		q.Set("conversation_id", strings.TrimSpace(conversationID))
	}
	var res protocol.SearchResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/search?"+q.Encode(), true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// GetThread fetches a message thread (root + replies).
func (c *Client) GetThread(ctx context.Context, conversationID, rootMessageID string, limit int) (*protocol.ThreadResponse, error) {
	return c.GetThreadAfterSeq(ctx, conversationID, rootMessageID, 0, limit)
}

// GetThreadAfterSeq continues from the last reply returned by the server, not
// a newer reply that may have arrived by push or a search deep link.
func (c *Client) GetThreadAfterSeq(ctx context.Context, conversationID, rootMessageID string, afterSeq int64, limit int) (*protocol.ThreadResponse, error) {
	if limit <= 0 {
		limit = 50
	}
	path := fmt.Sprintf("/api/v1/conversations/%s/threads/%s?limit=%d", url.PathEscape(conversationID), url.PathEscape(rootMessageID), limit)
	if afterSeq > 0 {
		path += fmt.Sprintf("&after_seq=%d", afterSeq)
	}
	var res protocol.ThreadResponse
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// UploadAttachment streams a file and replays it from offset zero on an authenticated retry.
func (c *Client) UploadAttachment(ctx context.Context, convID, name, mime string, file io.ReaderAt, size int64) (*protocol.AttachmentDto, error) {
	if size <= 0 || size > 64<<20 {
		return nil, errors.New("请选择非空且不超过 64 MiB 的文件")
	}
	convID = strings.TrimSpace(convID)
	if convID == "" || IsGlobalDMID(convID) || file == nil {
		return nil, errors.New("请选择频道会话和有效文件")
	}
	scope := c.authSnapshot()
	q := url.Values{"scope_kind": {string(protocol.AttachmentScopeKindConversation)}, "scope_id": {convID}, "file_name": {name}, "mime_type": {mime}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/attachments/upload?"+q.Encode(), io.NewSectionReader(file, 0, size))
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(file, 0, size)), nil }
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.doRequest(req, &scope)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, parseAPIError(resp.StatusCode, raw)
	}
	// Older servers return just the ID. Seed omitted fields from the request;
	// explicit null clears a pointer and explicit zero overwrites its value.
	att := protocol.AttachmentDto{ChannelID: scope.channelID, ScopeKind: protocol.AttachmentScopeKindConversation, ScopeID: convID, SizeBytes: size}
	receipt := struct {
		*protocol.AttachmentDto
		UploaderID json.RawMessage               `json:"uploader_id"`
		ChannelID  *string                       `json:"channel_id"`
		ScopeKind  *protocol.AttachmentScopeKind `json:"scope_kind"`
		ScopeID    *string                       `json:"scope_id"`
		SizeBytes  *int64                        `json:"size_bytes"`
	}{AttachmentDto: &att, ChannelID: &att.ChannelID, ScopeKind: &att.ScopeKind, ScopeID: &att.ScopeID, SizeBytes: &att.SizeBytes}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !c.current(scope) {
		return nil, context.Canceled
	}
	att.ID = strings.TrimSpace(att.ID)
	if att.ID == "" {
		return nil, errors.New("服务器未返回附件标识")
	}
	if receipt.ChannelID == nil || (scope.channelID != "" && att.ChannelID != scope.channelID) {
		return nil, errors.New("服务器返回的附件属于另一个频道")
	}
	if receipt.ScopeKind == nil || att.ScopeKind != protocol.AttachmentScopeKindConversation || receipt.ScopeID == nil || att.ScopeID != convID {
		return nil, errors.New("服务器返回的附件不属于当前会话")
	}
	if receipt.SizeBytes == nil || att.SizeBytes != size {
		return nil, errors.New("服务器返回的附件大小与上传文件不一致")
	}
	if receipt.UploaderID != nil {
		if err := json.Unmarshal(receipt.UploaderID, &att.UploaderID); err != nil || strings.TrimSpace(att.UploaderID) == "" {
			return nil, errors.New("服务器返回的附件上传者无效")
		}
	}
	return &att, nil
}

// AttachmentDownloadURL requests a fresh, resource-specific browser link. The
// link is always built on this client's own server origin: a media/download URL
// offered by the server is never adopted as the destination.
func (c *Client) AttachmentDownloadURL(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("附件标识为空，无法获取下载链接")
	}
	var result struct {
		AttachmentID *string `json:"attachment_id"`
		Token        string  `json:"media_token"`
	}
	result.AttachmentID = new(id)
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/attachments/"+url.PathEscape(id)+"/media-token", true, nil, &result); err != nil {
		return "", err
	}
	if result.AttachmentID == nil || *result.AttachmentID != id {
		return "", errors.New("服务器返回的下载凭证属于另一个附件")
	}
	token := strings.TrimSpace(result.Token)
	if token == "" {
		return "", errors.New("服务器未返回下载凭证")
	}
	return c.BaseURL() + "/api/v1/media/attachments/" + url.PathEscape(id) + "?download=1&mt=" + url.QueryEscape(token), nil
}

// ListDirectoryMembers fetches human contacts in the current channel.
func (c *Client) ListDirectoryMembers(ctx context.Context, query string) ([]DirectoryMember, error) {
	path := "/api/v1/directory/members"
	if q := strings.TrimSpace(query); q != "" {
		path += "?q=" + url.QueryEscape(q)
	}
	var res struct {
		Items []DirectoryMember `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// ListAgents fetches AI companions/agents registered in the current channel.
func (c *Client) ListAgents(ctx context.Context) ([]protocol.AgentProfileDto, error) {
	var res protocol.AgentProfilesListResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/agents", true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// CreateDirectDM creates or returns an existing direct message conversation with targetUserID.
func (c *Client) CreateDirectDM(ctx context.Context, targetUserID string, selfUserID ...string) (*protocol.ConversationDto, error) {
	selfID := ""
	if len(selfUserID) > 0 {
		selfID = strings.TrimSpace(selfUserID[0])
	}
	kind := protocol.DmKindDirect
	body := protocol.CreateDmRequest{Kind: &kind, MemberUserIds: []string{strings.TrimSpace(targetUserID)}}
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/dms", true, body, &raw); err != nil {
		return nil, err
	}
	var dm protocol.DmConversationDto
	if json.Unmarshal(raw, &dm) == nil && dm.ID != "" && len(dm.Members) > 0 {
		conv := dmConversationToConversationDto(dm, selfID)
		return &conv, nil
	}
	var res protocol.ConversationDto
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// QueryWorkViews fetches kanban work items for the active channel.
func (c *Client) QueryWorkViews(ctx context.Context) (*protocol.WorkViewsQueryResponse, error) {
	var res protocol.WorkViewsQueryResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/work/views/query", true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// CreateWorkItem creates a new work item on the channel Agent board.
func (c *Client) CreateWorkItem(ctx context.Context, title, sourceConversationID string) (*protocol.WorkItemDto, error) {
	body := map[string]any{
		"title":    strings.TrimSpace(title),
		"status":   protocol.WorkItemStatusTodo,
		"priority": protocol.WorkItemPriorityMedium,
	}
	if strings.TrimSpace(sourceConversationID) != "" {
		body["source_conversation_id"] = sourceConversationID
	}
	var res protocol.WorkItemDto
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/work/items", true, body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// PatchWorkItemStatus updates a work item's column status.
func (c *Client) PatchWorkItemStatus(ctx context.Context, id string, status protocol.WorkItemStatus) (*protocol.WorkItemDto, error) {
	path := fmt.Sprintf("/api/v1/work/items/%s", url.PathEscape(id))
	var res protocol.WorkItemDto
	if err := c.doJSON(ctx, http.MethodPatch, path, true, map[string]any{"status": status}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ListWorkThreads fetches active/archived Agent work threads for a conversation.
func (c *Client) ListWorkThreads(ctx context.Context, conversationID string) ([]protocol.WorkThreadDto, error) {
	path := fmt.Sprintf("/api/v1/conversations/%s/work-threads", url.PathEscape(conversationID))
	var res protocol.WorkThreadsListResponse
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}
