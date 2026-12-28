package sdk

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
)

// OfficialChannelSummary mirrors items returned by GET /api/v1/official/my-channels.
type OfficialChannelSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	HostMode    string `json:"host_mode,omitempty"`
	ServerURL   string `json:"server_url,omitempty"`
	SpaceID     string `json:"space_id,omitempty"`
	MemberCount int    `json:"member_count,omitempty"`
}

// OfficialAuthExchangeResponse mirrors POST /api/v1/official/handoff/exchange
// and POST /api/v1/auth/official/exchange.
type OfficialAuthExchangeResponse struct {
	Status       string               `json:"status,omitempty"`
	AccessToken  string               `json:"access_token,omitempty"`
	RefreshToken string               `json:"refresh_token,omitempty"`
	ExpiresIn    int64                `json:"expires_in,omitempty"`
	User         *protocol.UserDto    `json:"user,omitempty"`
	Channel      *protocol.ChannelDto `json:"channel,omitempty"`
	SpaceID      string               `json:"space_id,omitempty"`
	OfficialURL  string               `json:"official_url,omitempty"`
}

// OfficialHandoffCreateResponse mirrors POST /api/v1/official/handoff/create.
type OfficialHandoffCreateResponse struct {
	Code      string `json:"code"`
	Intent    string `json:"intent"`
	ExpiresAt int64  `json:"expires_at"`
	ReturnURL string `json:"return_url"`
}

// JoinedSelfHostChannel describes a self-hosted channel authorized exclusively
// through the Tinadec Official Hub unified identity handoff.
type JoinedSelfHostChannel struct {
	ServerURL    string
	ChannelID    string
	ChannelName  string
	AvatarURL    string
	SpaceID      string
	AccessToken  string
	RefreshToken string
	Pending      bool
}

// LoopbackAuthSession hosts a temporary local 127.0.0.1 HTTP listener to receive
// the official GitHub OAuth redirect (`?official_code=ohc_...&official_intent=desktop_login`).
type LoopbackAuthSession struct {
	StartURL    string
	CallbackURL string

	ln     net.Listener
	srv    *http.Server
	codeCh chan string
	errCh  chan error
	closed chan struct{}
	once   sync.Once
}

const loopbackSuccessHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<title>TinadecDenv 登录成功</title>
<style>
  body { margin: 0; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #09090b; color: #fafafa; display: flex; align-items: center; justify-content: center; min-height: 100vh; }
  .card { max-width: 420px; padding: 32px; border-radius: 16px; border: 1px solid rgba(255,255,255,0.1); background: #111113; text-align: center; }
  h1 { margin: 0 0 10px; font-size: 20px; font-weight: 700; }
  p { margin: 0; font-size: 14px; line-height: 1.6; color: #a1a1aa; }
</style>
</head>
<body>
  <div class="card">
    <h1>GitHub 授权已完成</h1>
    <p>TinadecDenv 客户端正在验证官方凭证，你现在可以关闭此浏览器标签并返回客户端。</p>
  </div>
</body>
</html>`

// StartDesktopGitHubLogin starts a one-shot loopback callback server and builds
// the official GitHub OAuth start URL (`GET /api/v1/auth/github/start?intent=desktop_login&return_to=...`).
func StartDesktopGitHubLogin(officialBaseURL string) (*LoopbackAuthSession, error) {
	norm, err := NormalizeServerURL(officialBaseURL)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start local auth callback listener: %w", err)
	}
	// A subsequent attempt can reuse the same ephemeral port. Only accept the
	// return URL issued for this browser login.
	callbackPath := "/auth/callback/" + rand.Text()
	callbackURL := "http://" + ln.Addr().String() + callbackPath
	startURL := fmt.Sprintf(
		"%s/api/v1/auth/github/start?intent=desktop_login&return_to=%s",
		norm,
		url.QueryEscape(callbackURL),
	)

	sess := &LoopbackAuthSession{
		StartURL:    startURL,
		CallbackURL: callbackURL,
		ln:          ln,
		codeCh:      make(chan string, 1),
		errCh:       make(chan error, 1),
		closed:      make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+callbackPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Host != ln.Addr().String() || (q.Get("official_intent") != "" && q.Get("official_intent") != "desktop_login") {
			http.Error(w, "Invalid desktop callback", http.StatusBadRequest)
			return
		}
		if errMsg := strings.TrimSpace(q.Get("error")); errMsg != "" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Authentication failed: " + errMsg))
			select {
			case sess.errCh <- errors.New(errMsg):
			default:
			}
			return
		}
		code := strings.TrimSpace(q.Get("official_code"))
		if code == "" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Missing official_code parameter"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(loopbackSuccessHTML))
		select {
		case sess.codeCh <- code:
		default:
		}
	})

	sess.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if serveErr := sess.srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			select {
			case sess.errCh <- serveErr:
			default:
			}
		}
	}()

	return sess, nil
}

// WaitForCode blocks until the browser redirects back with `official_code=ohc_...`
// or ctx is cancelled.
func (s *LoopbackAuthSession) WaitForCode(ctx context.Context) (string, error) {
	defer s.Close()
	select {
	case code := <-s.codeCh:
		return code, nil
	case err := <-s.errCh:
		return "", err
	case <-s.closed:
		return "", context.Canceled
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Close shuts down the temporary loopback callback server.
func (s *LoopbackAuthSession) Close() {
	s.once.Do(func() {
		close(s.closed)
		if s.srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = s.srv.Shutdown(ctx)
			cancel()
		}
		if s.ln != nil {
			_ = s.ln.Close()
		}
	})
}

// ExchangeDesktopLoginCode exchanges a one-time `ohc_...` code from Official GitHub OAuth
// for official JWT access/refresh tokens (`POST /api/v1/official/handoff/exchange`).
func (c *Client) ExchangeDesktopLoginCode(ctx context.Context, code string) (*OfficialAuthExchangeResponse, error) {
	attempt, devID := c.beginLogin()

	var res OfficialAuthExchangeResponse
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/official/handoff/exchange", false, map[string]any{
		"code":        strings.TrimSpace(code),
		"intent":      "desktop_login",
		"device_id":   devID,
		"device_name": "TinadecDenv Native Client",
		"client_kind": "mygo_desktop",
	}, &res)
	if err != nil {
		return nil, err
	}
	if err := c.finishLogin(ctx, attempt, res.AccessToken, res.RefreshToken); err != nil {
		return nil, err
	}
	return &res, nil
}

// ListOfficialMyChannels fetches the signed-in user's Official Cloud workspaces
// (`GET /api/v1/official/my-channels`).
func (c *Client) ListOfficialMyChannels(ctx context.Context) ([]OfficialChannelSummary, error) {
	type registryItem struct {
		OfficialChannelSummary
		ReportedMembers int `json:"reported_members"`
	}
	var res struct {
		Channels []registryItem `json:"channels"`
		Members  []registryItem `json:"member_channels"`
	}
	scope := c.authSnapshot()
	scope.channelID = ""
	if err := c.doJSONWith(ctx, http.MethodGet, "/api/v1/official/my-channels", &scope, nil, &res); err != nil {
		return nil, err
	}
	if res.Channels == nil && res.Members == nil {
		return nil, errors.New("missing official channel directory")
	}
	// The registry also lists self-hosts owned by this account. They must
	// complete a separate handoff and must never receive the Hub bearer.
	seen := make(map[string]bool, len(res.Channels)+len(res.Members))
	cloud := make([]OfficialChannelSummary, 0, len(res.Channels)+len(res.Members))
	for _, group := range [][]registryItem{res.Channels, res.Members} {
		for _, item := range group {
			ch := item.OfficialChannelSummary
			if ch.ID == "" || seen[ch.ID] || (ch.HostMode != "" && ch.HostMode != "official" && ch.HostMode != string(protocol.HostModeOfficialCloud)) {
				continue
			}
			seen[ch.ID] = true
			ch.ServerURL = c.BaseURL()
			if ch.MemberCount == 0 {
				ch.MemberCount = item.ReportedMembers
			}
			cloud = append(cloud, ch)
		}
	}
	return cloud, nil
}

// Compare normalized server roots without conflating different reverse-proxy
// path prefixes served from the same origin.
func sameServer(a, b string) bool {
	if a == b {
		return true
	}
	x, err := url.Parse(a)
	if err != nil {
		return false
	}
	y, err := url.Parse(b)
	if err != nil || x.Scheme != y.Scheme || !strings.EqualFold(x.Hostname(), y.Hostname()) || x.EscapedPath() != y.EscapedPath() {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return port(x) == port(y)
}

// JoinSelfHostViaOfficial authorizes entry into a self-hosted TinadecDenv instance
// strictly through the Tinadec Official Hub unified identity handoff:
//  1. Probe target self-hosted instance metadata
//  2. Request a signed one-time official handoff code from the Official Hub using Official JWT
//  3. Exchange that official code on the self-hosted server for a scoped channel session
func (c *Client) JoinSelfHostViaOfficial(
	ctx context.Context,
	officialClient *Client,
	rawSelfHostURL string,
	inviteCode string,
) (*JoinedSelfHostChannel, error) {
	if officialClient == nil {
		return nil, errors.New("请先登录 Tinadec 官方账号后再接入自部署频道")
	}
	hub := officialClient.authSnapshot()
	hub.channelID = ""
	if hub.tokens.access == "" || hub.session.ctx.Err() != nil {
		return nil, errors.New("请先登录 Tinadec 官方账号后再接入自部署频道")
	}
	normURL, err := NormalizeServerURL(rawSelfHostURL)
	if err != nil {
		return nil, err
	}

	if sameServer(normURL, officialClient.BaseURL()) {
		return nil, errors.New("请使用已初始化的自部署频道地址")
	}
	selfClient := NewClient(normURL)
	probe := selfClient.ProbeServer(ctx, normURL)
	if !probe.OK || probe.Status == nil {
		msg := probe.Error
		if msg == "" {
			msg = "无法连接目标自部署实例"
		}
		return nil, errors.New(msg)
	}

	cid := strings.TrimSpace(probe.Status.ChannelID)
	if !probe.Status.Initialized || probe.Status.HostMode != string(protocol.HostModeSelfhost) || cid == "" {
		return nil, errors.New("请使用已初始化的自部署频道地址")
	}
	if probe.Status.OfficialURL != "" {
		issuer, err := NormalizeServerURL(probe.Status.OfficialURL)
		if err != nil || !sameServer(issuer, officialClient.BaseURL()) {
			return nil, errors.New("自部署频道绑定的官方中心与当前账号不一致")
		}
	}
	// The invite is redeemed at the self-host only. The Hub's invite_code
	// field just appends it to a browser redirect that native clients don't use.
	handoffReq := map[string]any{
		"intent":     "channel_login",
		"return_to":  normURL,
		"channel_id": cid,
	}

	var handoff OfficialHandoffCreateResponse
	if err := officialClient.doJSONWith(ctx, http.MethodPost, "/api/v1/official/handoff/create", &hub, handoffReq, &handoff); err != nil {
		return nil, fmt.Errorf("官方渠道授权失败: %w", err)
	}
	if strings.TrimSpace(handoff.Code) == "" || handoff.Intent != "channel_login" {
		return nil, errors.New("官方中心未签发有效授权码")
	}
	if err := hub.session.ctx.Err(); err != nil {
		return nil, err
	}

	exReq := map[string]any{
		"code":        handoff.Code,
		"device_id":   hub.deviceID,
		"device_name": "TinadecDenv Native Client",
		"client_kind": "mygo_desktop",
	}
	if strings.TrimSpace(inviteCode) != "" {
		exReq["invite_code"] = strings.TrimSpace(inviteCode)
	}

	var ex OfficialAuthExchangeResponse
	if err := selfClient.doJSON(ctx, http.MethodPost, "/api/v1/auth/official/exchange", false, exReq, &ex); err != nil {
		return nil, fmt.Errorf("自部署实例校验官方凭证失败: %w", err)
	}

	if err := hub.session.ctx.Err(); err != nil {
		return nil, err
	}
	if ex.Channel != nil && ex.Channel.ID != cid {
		return nil, errors.New("自部署频道与授权目标不一致")
	}
	pending := ex.Status == "pending_approval"
	ex.AccessToken, ex.RefreshToken = strings.TrimSpace(ex.AccessToken), strings.TrimSpace(ex.RefreshToken)
	if pending {
		ex.AccessToken, ex.RefreshToken = "", ""
	} else if ex.AccessToken == "" || ex.RefreshToken == "" {
		return nil, errors.New("自部署实例未返回完整的登录凭证")
	}
	name := probe.Status.ChannelName
	if name == "" {
		name = probe.Status.WorkspaceName
	}
	if ex.Channel != nil && ex.Channel.Name != "" {
		name = ex.Channel.Name
	}
	if name == "" {
		name = normURL
	}
	spaceID := ex.SpaceID
	if spaceID == "" {
		spaceID = probe.Status.SpaceID
	}

	avatarURL := ""
	if ex.Channel != nil && ex.Channel.AvatarURL != nil {
		avatarURL = strings.TrimSpace(*ex.Channel.AvatarURL)
	}

	return &JoinedSelfHostChannel{
		ServerURL:    normURL,
		ChannelID:    cid,
		ChannelName:  name,
		AvatarURL:    avatarURL,
		SpaceID:      spaceID,
		AccessToken:  ex.AccessToken,
		RefreshToken: ex.RefreshToken,
		Pending:      pending,
	}, nil
}
