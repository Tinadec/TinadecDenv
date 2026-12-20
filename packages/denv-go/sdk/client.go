package sdk

import (
	"bytes"
	"context"
	"encoding/base64"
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

// DeviceID returns the stable device identifier used for auth, read-acks, and ctrl.hello.
func (c *Client) DeviceID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.deviceID
}

// SetDeviceID overrides the device identifier for this client instance.
func (c *Client) SetDeviceID(id string) {
	if trimmed := strings.TrimSpace(id); trimmed != "" {
		c.mu.Lock()
		c.deviceID = trimmed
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
	var res WSTicketResponse
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/ws/ticket", true, nil, &res); err != nil {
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
	c.mu.RLock()
	base := c.baseURL
	token := c.accessToken
	cid := c.channelID
	c.mu.RUnlock()

	if base == "" {
		return nil, errors.New("server URL is not configured")
	}
	if len(data) == 0 {
		return nil, errors.New("channel avatar image data is empty")
	}
	ct := strings.TrimSpace(mimeType)
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/channel/avatar", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", ct)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cid != "" {
		req.Header.Set("X-Channel-Id", cid)
	}

	resp, err := c.httpClient.Do(req)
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
	ConversationID    string `json:"conversation_id,omitempty"`
	ConversationTitle string `json:"conversation_title,omitempty"`
	MessageID         string `json:"message_id,omitempty"`
	MessageSeq        int64  `json:"message_seq,omitempty"`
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
	return protocol.MessageDto{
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
	if dm.LastMessage != nil {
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
	c.mu.RLock()
	base := c.baseURL
	token := c.accessToken
	cid := c.channelID
	c.mu.RUnlock()

	if base == "" {
		return nil, errors.New("server URL is not configured")
	}
	if len(data) == 0 {
		return nil, errors.New("conversation avatar image data is empty")
	}
	ct := strings.TrimSpace(mimeType)
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	reqURL := fmt.Sprintf("%s/api/v1/conversations/%s/avatar", base, url.PathEscape(conversationID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", ct)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cid != "" {
		req.Header.Set("X-Channel-Id", cid)
	}
	resp, err := c.httpClient.Do(req)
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
	path := fmt.Sprintf("/api/v1/conversations/%s", url.PathEscape(conversationID))
	var res protocol.ConversationDto
	if err := c.doJSON(ctx, http.MethodPatch, path, true, patch, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ListInbox fetches actionable mentions, replies, and approvals from GET /api/v1/inbox.
func (c *Client) ListInbox(ctx context.Context, filter string, unreadOnly bool, limit int) (*InboxResponse, error) {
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
	var res InboxResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/inbox?"+q.Encode(), true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// MarkInboxRead marks specific inbox items (or all items) as read via POST /api/v1/inbox/read.
func (c *Client) MarkInboxRead(ctx context.Context, itemIDs []string, markAll bool) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/inbox/read", true, map[string]any{
		"item_ids": itemIDs,
		"mark_all": markAll,
	}, nil)
}

// CreateConversation creates a new channel group or room conversation.
func (c *Client) CreateConversation(ctx context.Context, title string, kind protocol.ConversationKind, memberUserIDs []string) (*protocol.ConversationDto, error) {
	if kind == "" {
		kind = protocol.ConversationKindGroup
	}
	body := map[string]any{
		"title":      strings.TrimSpace(title),
		"kind":       kind,
		"visibility": protocol.ConversationVisibilityMembers,
	}
	if len(memberUserIDs) > 0 {
		body["member_user_ids"] = memberUserIDs
	}
	var res protocol.ConversationDto
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/conversations", true, body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ListMessages fetches recent messages for a channel conversation (cnv_*) or global DM (dm_*).
func (c *Client) ListMessages(ctx context.Context, conversationID string, limit int) ([]protocol.MessageDto, error) {
	return c.ListMessagesAfterSeq(ctx, conversationID, 0, limit)
}

// ListMessagesAfterSeq fetches messages incrementally after afterSeq (or latest when afterSeq <= 0).
func (c *Client) ListMessagesAfterSeq(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]protocol.MessageDto, error) {
	if limit <= 0 {
		limit = 50
	}
	isDM := IsGlobalDMID(conversationID)
	prefix := "/api/v1/conversations/"
	if isDM {
		prefix = "/api/v1/dms/"
	}
	path := fmt.Sprintf("%s%s/messages?limit=%d", prefix, url.PathEscape(conversationID), limit)
	if afterSeq > 0 {
		path += fmt.Sprintf("&after_seq=%d", afterSeq)
	}
	if isDM {
		var raw struct {
			Items []json.RawMessage `json:"items"`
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
		return out, nil
	}
	var res struct {
		Items []protocol.MessageDto `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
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
		clientMsgID = fmt.Sprintf("mygo_%d", time.Now().UnixNano())
	}

	var path string
	body := map[string]any{
		"body_text":     opts.BodyText,
		"client_msg_id": clientMsgID,
	}
	if isDM {
		path = fmt.Sprintf("/api/v1/dms/%s/messages", url.PathEscape(conversationID))
		body["body"] = opts.BodyText
	} else {
		path = fmt.Sprintf("/api/v1/conversations/%s/messages", url.PathEscape(conversationID))
		body["kind"] = "text"
	}
	if strings.TrimSpace(opts.ReplyToID) != "" {
		body["reply_to_id"] = strings.TrimSpace(opts.ReplyToID)
	}
	if strings.TrimSpace(opts.ThreadRootID) != "" {
		body["thread_root_id"] = strings.TrimSpace(opts.ThreadRootID)
	}
	if len(opts.PayloadJSON) > 0 {
		body["payload_json"] = opts.PayloadJSON
	}

	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodPost, path, true, body, &raw); err != nil {
		return nil, err
	}

	// Real DM endpoint returns DmMessageDto (dm_id + body_json.text).
	if isDM {
		var dm protocol.DmMessageDto
		if err := json.Unmarshal(raw, &dm); err == nil && dm.ID != "" && (dm.DMID != "" || len(dm.BodyJSON) > 0) {
			converted := dmMessageToMessageDto(dm, conversationID)
			return &converted, nil
		}
	}

	// Real channel endpoint returns top-level MessageDto directly; support wrapped {message: ...} as fallback.
	var direct protocol.MessageDto
	if err := json.Unmarshal(raw, &direct); err == nil && direct.ID != "" {
		if direct.ConversationID == "" {
			direct.ConversationID = conversationID
		}
		return &direct, nil
	}
	var wrapped struct {
		Message protocol.MessageDto `json:"message"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Message.ID != "" {
		return &wrapped.Message, nil
	}
	return nil, errors.New("server returned unexpected message payload without id")
}

// MarkReadAck updates the server-side read cursor for a conversation or global DM.
func (c *Client) MarkReadAck(ctx context.Context, conversationID string, readSeq int64) error {
	if strings.TrimSpace(conversationID) == "" || readSeq <= 0 {
		return nil
	}
	prefix := "/api/v1/conversations/"
	if IsGlobalDMID(conversationID) {
		prefix = "/api/v1/dms/"
	}
	path := fmt.Sprintf("%s%s/read-ack", prefix, url.PathEscape(conversationID))
	return c.doJSON(ctx, http.MethodPost, path, true, map[string]any{
		"read_seq":         readSeq,
		"source_device_id": c.DeviceID(),
	}, nil)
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
func (c *Client) ToggleReaction(ctx context.Context, messageID, emoji string) (*protocol.MessageDto, error) {
	path := fmt.Sprintf("/api/v1/messages/%s/reactions", url.PathEscape(messageID))
	var res protocol.MessageDto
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
	if limit <= 0 {
		limit = 30
	}
	q := url.Values{}
	q.Set("q", strings.TrimSpace(query))
	q.Set("limit", fmt.Sprintf("%d", limit))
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
	if limit <= 0 {
		limit = 50
	}
	path := fmt.Sprintf("/api/v1/conversations/%s/threads/%s?limit=%d", url.PathEscape(conversationID), url.PathEscape(rootMessageID), limit)
	var res protocol.ThreadResponse
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// UploadAttachment uploads a file attachment via POST /api/v1/attachments/upload.
func (c *Client) UploadAttachment(ctx context.Context, scopeKind protocol.AttachmentScopeKind, scopeID, fileName, mimeType string, data []byte) (*protocol.AttachmentDto, error) {
	if scopeKind == "" {
		scopeKind = protocol.AttachmentScopeKindConversation
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = http.DetectContentType(data)
	}
	var res protocol.AttachmentDto
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/attachments/upload", true, map[string]any{
		"file_name":   fileName,
		"mime_type":   mimeType,
		"scope_kind":  scopeKind,
		"scope_id":    scopeID,
		"content_b64": base64.StdEncoding.EncodeToString(data),
	}, &res)
	if err != nil {
		return nil, err
	}
	return &res, nil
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
	body := map[string]any{
		"kind":            "direct",
		"member_user_ids": []string{targetUserID},
		"target_user_id":  targetUserID,
	}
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
