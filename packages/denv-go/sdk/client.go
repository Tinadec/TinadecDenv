package sdk

import (
	"bytes"
	"context"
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
	User        protocol.UserDto     `json:"user"`
	ChannelID   string               `json:"channel_id"`
	BaseRole    string               `json:"base_role"`
	RoleTagIDs  []string             `json:"role_tag_ids,omitempty"`
	Status      string               `json:"status,omitempty"`
	Channel     *protocol.ChannelDto `json:"channel,omitempty"`
	IsOpsAdmin  bool                 `json:"is_ops_admin,omitempty"`
}

// DirectoryMember mirrors an entry returned by GET /api/v1/directory/members.
type DirectoryMember struct {
	UserID      string   `json:"user_id"`
	ChannelID   string   `json:"channel_id"`
	Handle      string   `json:"handle"`
	Email       string   `json:"email,omitempty"`
	DisplayName string   `json:"display_name"`
	AvatarURL   string   `json:"avatar_url,omitempty"`
	StatusText  string   `json:"status_text,omitempty"`
	BaseRole    string   `json:"base_role"`
	Online      bool     `json:"online,omitempty"`
	Starred     bool     `json:"starred,omitempty"`
	IsFriend    bool     `json:"is_friend,omitempty"`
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
	if err != nil || u.Host == "" {
		return "", errors.New("invalid server URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// Client is a pure-Go, zero-CGO TinadecDenv REST API client shared by
// desktop and mobile MyGo clients.
type Client struct {
	mu           sync.RWMutex
	baseURL      string
	accessToken  string
	refreshToken string
	channelID    string
	deviceID     string
	httpClient   *http.Client
}

// NewClient constructs a Client pointing at baseURL.
func NewClient(baseURL string) *Client {
	norm, err := NormalizeServerURL(baseURL)
	if err != nil {
		norm = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
	return &Client{
		baseURL:  norm,
		deviceID: fmt.Sprintf("mygo-%d", time.Now().UnixNano()),
		httpClient: &http.Client{
			Timeout: 18 * time.Second,
		},
	}
}

// SetBaseURL updates the target server URL.
func (c *Client) SetBaseURL(raw string) error {
	norm, err := NormalizeServerURL(raw)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.baseURL = norm
	c.mu.Unlock()
	return nil
}

// BaseURL returns the currently configured server base URL.
func (c *Client) BaseURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.baseURL
}

// SetAuth configures Bearer credentials and optional active X-Channel-Id scope.
func (c *Client) SetAuth(accessToken, refreshToken, channelID string) {
	c.mu.Lock()
	c.accessToken = strings.TrimSpace(accessToken)
	c.refreshToken = strings.TrimSpace(refreshToken)
	c.channelID = strings.TrimSpace(channelID)
	c.mu.Unlock()
}

// SetChannelID updates the active X-Channel-Id header for multi-tenant Official Cloud workspaces.
func (c *Client) SetChannelID(channelID string) {
	c.mu.Lock()
	c.channelID = strings.TrimSpace(channelID)
	c.mu.Unlock()
}

// AccessToken returns the current Bearer token.
func (c *Client) AccessToken() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.accessToken
}

// RefreshToken returns the current refresh token.
func (c *Client) RefreshToken() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.refreshToken
}

// ChannelID returns the active channel scope ID.
func (c *Client) ChannelID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.channelID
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
	c.mu.RLock()
	base := c.baseURL
	token := c.accessToken
	cid := c.channelID
	c.mu.RUnlock()

	if base == "" {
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

	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth && token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cid != "" && !strings.HasPrefix(path, "/api/v1/channels/chn_") {
		req.Header.Set("X-Channel-Id", cid)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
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
			StatusCode: resp.StatusCode,
			Code:       errPayload.Code,
			Message:    msg,
		}
	}

	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Login authenticates with handle/email + password and saves the returned JWT tokens.
func (c *Client) Login(ctx context.Context, identifier, password string) (*protocol.AuthResponse, error) {
	c.mu.RLock()
	devID := c.deviceID
	c.mu.RUnlock()

	payload := map[string]any{
		"identifier":  strings.TrimSpace(identifier),
		"password":    password,
		"device_id":   devID,
		"device_name": "TinadecDenv MyGo Native",
		"client_kind": "desktop_aot",
	}
	var res protocol.AuthResponse
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/auth/login", false, payload, &res); err != nil {
		return nil, err
	}
	c.SetAuth(res.AccessToken, res.RefreshToken, c.ChannelID())
	return &res, nil
}

// RefreshAuth exchanges the refresh token for a fresh access token.
func (c *Client) RefreshAuth(ctx context.Context) (*protocol.AuthResponse, error) {
	c.mu.RLock()
	rt := c.refreshToken
	devID := c.deviceID
	c.mu.RUnlock()
	if rt == "" {
		return nil, errors.New("no refresh token")
	}
	var res protocol.AuthResponse
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/auth/refresh", false, map[string]any{
		"refresh_token": rt,
		"device_id":     devID,
	}, &res)
	if err != nil {
		return nil, err
	}
	c.SetAuth(res.AccessToken, res.RefreshToken, c.ChannelID())
	return &res, nil
}

// GetMe fetches the authenticated user profile and active channel scope.
func (c *Client) GetMe(ctx context.Context) (*AuthMeResponse, error) {
	var res AuthMeResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/auth/me", true, nil, &res); err != nil {
		return nil, err
	}
	if res.ChannelID != "" && c.ChannelID() == "" {
		c.SetChannelID(res.ChannelID)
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

// ListConversations returns all conversations visible to the signed-in user.
func (c *Client) ListConversations(ctx context.Context) ([]protocol.ConversationDto, error) {
	var res struct {
		Items []protocol.ConversationDto `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/conversations", true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// ListMessages fetches recent messages for a conversation.
func (c *Client) ListMessages(ctx context.Context, conversationID string, limit int) ([]protocol.MessageDto, error) {
	if limit <= 0 {
		limit = 50
	}
	path := fmt.Sprintf("/api/v1/conversations/%s/messages?limit=%d", url.PathEscape(conversationID), limit)
	var res struct {
		Items []protocol.MessageDto `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// SendMessage posts a text message to conversationID.
func (c *Client) SendMessage(ctx context.Context, conversationID, bodyText string) (*protocol.MessageDto, error) {
	path := fmt.Sprintf("/api/v1/conversations/%s/messages", url.PathEscape(conversationID))
	body := map[string]any{
		"kind":           "text",
		"body_text":      bodyText,
		"client_msg_id":  fmt.Sprintf("mygo_%d", time.Now().UnixNano()),
	}
	var res struct {
		Message protocol.MessageDto `json:"message"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, true, body, &res); err != nil {
		return nil, err
	}
	if res.Message.ID != "" {
		return &res.Message, nil
	}
	// Some endpoints return MessageDto directly at top level.
	var direct protocol.MessageDto
	direct.ConversationID = conversationID
	direct.BodyText = bodyText
	return &direct, nil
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
func (c *Client) CreateDirectDM(ctx context.Context, targetUserID string) (*protocol.ConversationDto, error) {
	body := map[string]any{
		"kind":            "direct",
		"member_user_ids": []string{targetUserID},
		"target_user_id":  targetUserID,
	}
	var res protocol.ConversationDto
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/dms", true, body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// QueryWorkViews fetches kanban work items for the active channel.
func (c *Client) QueryWorkViews(ctx context.Context) (*protocol.WorkViewsQueryResponse, error) {
	var res protocol.WorkViewsQueryResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/work/views", true, nil, &res); err != nil {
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
