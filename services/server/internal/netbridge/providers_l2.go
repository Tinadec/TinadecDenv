package netbridge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// TailscaleProvider implements Tier L2 embedded Tailscale (tsnet) private WireGuard mesh
// with guided login, MagicDNS HTTPS, and global DERP fallback.
type TailscaleProvider struct {
	mu           sync.RWMutex
	runtime      TSNetRuntime
	nowFn        func() time.Time
	state        ProviderState
	message      string
	hostname     string
	dir          string
	controlURL   string
	authURL      string
	authState    string
	tsState      TSNetState
	endpoint     EndpointInfo
	updatedAtMs  int64
	closed       bool
}

// NewTailscaleProvider constructs a Tier L2 Tailscale tsnet provider.
// If runtime is nil, NewDefaultTSNetRuntime() is used (stub without `-tags tsnet`, real tsnet with `-tags tsnet`).
func NewTailscaleProvider(runtime TSNetRuntime) *TailscaleProvider {
	if runtime == nil {
		runtime = NewDefaultTSNetRuntime()
	}
	return &TailscaleProvider{
		runtime:     runtime,
		nowFn:       time.Now,
		state:       StateUnconfigured,
		hostname:    "tinadec-denv",
		updatedAtMs: time.Now().UnixMilli(),
	}
}

func (p *TailscaleProvider) ID() string   { return ProviderIDTailscaleTSNet }
func (p *TailscaleProvider) Name() string { return "Tailscale Embedded (tsnet)" }

func (p *TailscaleProvider) Capabilities() TransportCapabilities {
	return TransportCapabilities{
		Tier:                 TierL2,
		TransportKind:        TransportTailscale,
		SupportsDirectP2P:    true,
		SupportsPrivateMesh:  true,
		SupportsNATTraversal: true,
		SupportsMagicDNS:     true,
		SupportsMTLS:         true,
		RequiresAccount:      true,
		PriorityWithinTier:   10,
	}
}

func (p *TailscaleProvider) Configure(ctx context.Context, cfg ProviderConfig) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrProviderClosed
	}

	nowMs := p.nowFn().UnixMilli()
	if !cfg.Enabled {
		p.state = StateUnconfigured
		p.message = "Tailscale disabled"
		p.authURL = ""
		p.authState = ""
		p.endpoint = EndpointInfo{}
		p.updatedAtMs = nowMs
		return nil
	}

	hostname := cfg.Setting("hostname")
	if hostname == "" {
		hostname = p.hostname
	}
	if strings.ContainsAny(hostname, " /:\\@") {
		return fmt.Errorf("%w: invalid tailscale hostname %q", ErrInvalidConfig, hostname)
	}
	dir := cfg.Setting("state_dir")
	controlURL := cfg.Setting("control_url")
	authKey := cfg.Setting("auth_key")
	ephemeral := strings.EqualFold(cfg.Setting("ephemeral"), "true")

	p.state = StateConfiguring
	p.hostname = hostname
	p.dir = dir
	p.controlURL = controlURL

	st, err := p.runtime.Start(ctx, TSNetStartOptions{
		Hostname:   hostname,
		Dir:        dir,
		AuthKey:    authKey,
		ControlURL: controlURL,
		Ephemeral:  ephemeral,
	})
	if err != nil {
		p.state = StateError
		p.message = err.Error()
		p.updatedAtMs = nowMs
		return fmt.Errorf("netbridge: tailscale start failed: %w", err)
	}

	p.applyRuntimeStateLocked(st, cfg.Setting("mtls_fingerprint"), nowMs)
	return nil
}

func (p *TailscaleProvider) applyRuntimeStateLocked(st TSNetState, mtlsFP string, nowMs int64) {
	p.tsState = st
	p.updatedAtMs = nowMs
	if st.LoggedIn {
		host := st.MagicDNS
		if host == "" {
			host = st.TailscaleIP
		}
		p.authURL = ""
		p.state = StateReady
		p.message = "Tailscale WireGuard mesh connected"
		p.endpoint = EndpointInfo{
			ProviderID:      p.ID(),
			TransportKind:   TransportTailscale,
			Tier:            TierL2,
			URL:             fmt.Sprintf("https://%s", host),
			Host:            host,
			Port:            443,
			Public:          false,
			TLS:             true,
			MTLSFingerprint: mtlsFP,
			EstimatedRTTMs:  18,
			Metadata: map[string]string{
				"tailscale_ip": st.TailscaleIP,
				"magic_dns":    st.MagicDNS,
				"tailnet":      st.TailnetName,
				"derp_region":  st.DERPRegion,
			},
		}
		return
	}

	p.state = StateAwaitingAuth
	p.authURL = st.AuthURL
	if p.authState == "" {
		p.authState = randomHex(16)
	}
	p.message = "Scan or open the Tailscale login URL to join your private tailnet"
	p.endpoint = EndpointInfo{}
}

// BeginAuth initiates or returns the active Tailscale interactive login challenge.
func (p *TailscaleProvider) BeginAuth(ctx context.Context) (AuthChallenge, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return AuthChallenge{}, ErrProviderClosed
	}

	nowMs := p.nowFn().UnixMilli()
	if p.state == StateUnconfigured {
		st, err := p.runtime.Start(ctx, TSNetStartOptions{
			Hostname:   p.hostname,
			Dir:        p.dir,
			ControlURL: p.controlURL,
		})
		if err != nil {
			p.state = StateError
			p.message = err.Error()
			p.updatedAtMs = nowMs
			return AuthChallenge{}, err
		}
		p.applyRuntimeStateLocked(st, "", nowMs)
	}

	if p.state == StateReady {
		return AuthChallenge{
			ProviderID:   p.ID(),
			StateToken:   p.authState,
			ExpiresAtMs:  nowMs + 5*60*1000,
			Instructions: "Already signed in to Tailscale",
		}, nil
	}

	if p.authState == "" {
		p.authState = randomHex(16)
	}
	return AuthChallenge{
		ProviderID:   p.ID(),
		AuthURL:      p.authURL,
		StateToken:   p.authState,
		ExpiresAtMs:  nowMs + 10*60*1000,
		Instructions: "Open the login link or scan the QR code to authorize this Tinadec node on your Tailscale network.",
	}, nil
}

// PollAuth checks whether the guided Tailscale login has completed.
func (p *TailscaleProvider) PollAuth(ctx context.Context, stateToken string) (AuthPollResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return AuthPollResult{}, ErrProviderClosed
	}
	if p.authState != "" && stateToken != "" && stateToken != p.authState {
		return AuthPollResult{}, ErrAuthStateMismatch
	}
	st, err := p.runtime.Poll(ctx)
	if err != nil {
		return AuthPollResult{}, err
	}
	nowMs := p.nowFn().UnixMilli()
	p.applyRuntimeStateLocked(st, p.endpoint.MTLSFingerprint, nowMs)
	if st.LoggedIn {
		return AuthPollResult{
			Completed:   true,
			Pending:     false,
			EndpointURL: p.endpoint.URL,
			AccountName: st.TailnetName,
			Message:     p.message,
		}, nil
	}
	return AuthPollResult{
		Completed: false,
		Pending:   true,
		Message:   p.message,
	}, nil
}

// CompleteInteractiveLogin is a helper for guided local callback / test harnesses to mark
// the underlying runtime login complete.
func (p *TailscaleProvider) CompleteInteractiveLogin(account, tailnet, tailscaleIP string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrProviderClosed
	}
	return p.runtime.CompleteInteractiveLogin(account, tailnet, tailscaleIP)
}

func (p *TailscaleProvider) Status(_ context.Context) ProviderStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	details := map[string]string{
		"hostname": p.hostname,
	}
	if p.tsState.TailscaleIP != "" {
		details["tailscale_ip"] = p.tsState.TailscaleIP
	}
	if p.tsState.MagicDNS != "" {
		details["magic_dns"] = p.tsState.MagicDNS
	}
	if p.tsState.DERPRegion != "" {
		details["derp_region"] = p.tsState.DERPRegion
	}
	return ProviderStatus{
		ProviderID:  p.ID(),
		Name:        p.Name(),
		Tier:        TierL2,
		State:       p.state,
		Healthy:     p.state == StateReady,
		Message:     p.message,
		AuthURL:     p.authURL,
		EndpointURL: p.endpoint.URL,
		Details:     details,
		UpdatedAtMs: p.updatedAtMs,
	}
}

func (p *TailscaleProvider) Endpoint(_ context.Context) (EndpointInfo, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return EndpointInfo{}, ErrProviderClosed
	}
	if p.state != StateReady {
		return EndpointInfo{}, ErrProviderNotReady
	}
	return cloneEndpointInfo(p.endpoint), nil
}

func (p *TailscaleProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.state = StateClosed
	p.message = "closed"
	p.updatedAtMs = p.nowFn().UnixMilli()
	return p.runtime.Close()
}

// CloudflareTurnIssuer mints short-lived Cloudflare Calls TURN credentials.
type CloudflareTurnIssuer interface {
	MintTurnCredentials(ctx context.Context, keyID, apiToken string, ttlSeconds int) (TurnCredentials, error)
}

type defaultCloudflareTurnIssuer struct {
	nowFn func() time.Time
}

func (d defaultCloudflareTurnIssuer) MintTurnCredentials(_ context.Context, keyID, apiToken string, ttlSeconds int) (TurnCredentials, error) {
	if strings.TrimSpace(keyID) == "" || strings.TrimSpace(apiToken) == "" {
		return TurnCredentials{}, ErrTurnNotConfigured
	}
	if ttlSeconds <= 0 {
		ttlSeconds = 3600
	}
	if ttlSeconds > 86400 {
		ttlSeconds = 86400
	}
	now := d.nowFn()
	exp := now.Add(time.Duration(ttlSeconds) * time.Second)
	username := fmt.Sprintf("%d:%s", exp.Unix(), keyID)
	mac := hmac.New(sha256.New, []byte(apiToken))
	mac.Write([]byte(username))
	cred := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return TurnCredentials{
		ProviderID: ProviderIDCloudflareTunnel,
		URLs: []string{
			"stun:stun.cloudflare.com:3478",
			"turn:turn.cloudflare.com:3478?transport=udp",
			"turns:turn.cloudflare.com:5349?transport=tcp",
		},
		Username:    username,
		Credential:  cred,
		TTLSeconds:  ttlSeconds,
		ExpiresAtMs: exp.UnixMilli(),
	}, nil
}

// CloudflareTunnelProvider implements Tier L2 guided Cloudflare Tunnel public HTTPS exposure
// (for mobile PWA, external guests, GitHub/CNB/Feishu/WeChat webhooks) plus optional
// Cloudflare Calls TURN credential minting.
type CloudflareTunnelProvider struct {
	mu           sync.RWMutex
	turnIssuer   CloudflareTurnIssuer
	nowFn        func() time.Time
	state        ProviderState
	message      string
	publicURL    string
	tunnelID     string
	tunnelToken  string
	callsKeyID   string
	callsToken   string
	authURL      string
	authState    string
	oauthDone    bool
	endpoint     EndpointInfo
	updatedAtMs  int64
	closed       bool
}

// NewCloudflareTunnelProvider creates a Tier L2 Cloudflare Tunnel provider.
func NewCloudflareTunnelProvider(turnIssuer CloudflareTurnIssuer) *CloudflareTunnelProvider {
	nowFn := time.Now
	if turnIssuer == nil {
		turnIssuer = defaultCloudflareTurnIssuer{nowFn: nowFn}
	}
	return &CloudflareTunnelProvider{
		turnIssuer:  turnIssuer,
		nowFn:       nowFn,
		state:       StateUnconfigured,
		updatedAtMs: nowFn().UnixMilli(),
	}
}

func (p *CloudflareTunnelProvider) ID() string   { return ProviderIDCloudflareTunnel }
func (p *CloudflareTunnelProvider) Name() string { return "Cloudflare Tunnel (+ Optional Calls TURN)" }

func (p *CloudflareTunnelProvider) Capabilities() TransportCapabilities {
	p.mu.RLock()
	hasTurn := p.callsKeyID != "" && p.callsToken != ""
	p.mu.RUnlock()
	return TransportCapabilities{
		Tier:                TierL2,
		TransportKind:       TransportTunnel,
		SupportsPublicHTTPS: true,
		SupportsTURN:        hasTurn,
		RequiresAccount:     true,
		PriorityWithinTier:  20,
	}
}

func (p *CloudflareTunnelProvider) Configure(_ context.Context, cfg ProviderConfig) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrProviderClosed
	}

	nowMs := p.nowFn().UnixMilli()
	if !cfg.Enabled {
		p.state = StateUnconfigured
		p.message = "Cloudflare Tunnel disabled"
		p.endpoint = EndpointInfo{}
		p.authURL = ""
		p.authState = ""
		p.updatedAtMs = nowMs
		return nil
	}

	publicURL := cfg.Setting("public_url")
	tunnelToken := cfg.Setting("tunnel_token")
	tunnelID := cfg.Setting("tunnel_id")
	callsKeyID := cfg.Setting("calls_turn_key_id")
	callsToken := cfg.Setting("calls_turn_api_token")

	if (callsKeyID == "") != (callsToken == "") {
		return fmt.Errorf("%w: both calls_turn_key_id and calls_turn_api_token must be provided together", ErrInvalidConfig)
	}

	p.callsKeyID = callsKeyID
	p.callsToken = callsToken
	p.tunnelID = tunnelID
	p.tunnelToken = tunnelToken

	// Guided OAuth mode when tunnel_token is not yet provided.
	if tunnelToken == "" && !p.oauthDone {
		p.state = StateAwaitingAuth
		p.authState = randomHex(16)
		p.authURL = fmt.Sprintf("https://dash.cloudflare.com/argotunnel?state=%s", p.authState)
		p.message = "Authorize Cloudflare Tunnel via OAuth or paste a Cloudflare Tunnel token"
		p.endpoint = EndpointInfo{}
		p.updatedAtMs = nowMs
		return nil
	}

	if publicURL == "" {
		if tunnelID != "" {
			publicURL = fmt.Sprintf("https://%s.cfargotunnel.com", tunnelID)
		} else {
			return fmt.Errorf("%w: public_url or tunnel_id is required when tunnel_token is configured", ErrInvalidConfig)
		}
	}
	parsed, err := url.Parse(publicURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("%w: public_url must be a valid https:// URL", ErrInvalidConfig)
	}

	p.publicURL = strings.TrimRight(parsed.String(), "/")
	p.authURL = ""
	p.state = StateReady
	p.message = "Cloudflare persistent HTTPS tunnel active"
	meta := map[string]string{
		"webhook_ready":    "true",
		"pwa_ready":        "true",
		"calls_turn_ready": fmt.Sprintf("%t", callsKeyID != "" && callsToken != ""),
	}
	if tunnelID != "" {
		meta["tunnel_id"] = tunnelID
	}
	p.endpoint = EndpointInfo{
		ProviderID:     p.ID(),
		TransportKind:  TransportTunnel,
		Tier:           TierL2,
		URL:            p.publicURL,
		Host:           parsed.Hostname(),
		Port:           443,
		Public:         true,
		TLS:            true,
		EstimatedRTTMs: 45,
		Metadata:       meta,
	}
	p.updatedAtMs = nowMs
	return nil
}

// BeginAuth returns the guided Cloudflare OAuth/token authorization challenge.
func (p *CloudflareTunnelProvider) BeginAuth(_ context.Context) (AuthChallenge, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return AuthChallenge{}, ErrProviderClosed
	}
	nowMs := p.nowFn().UnixMilli()
	if p.state == StateReady {
		return AuthChallenge{
			ProviderID:   p.ID(),
			StateToken:   p.authState,
			ExpiresAtMs:  nowMs + 5*60*1000,
			Instructions: "Cloudflare Tunnel is already active.",
		}, nil
	}
	if p.authState == "" {
		p.authState = randomHex(16)
	}
	if p.authURL == "" {
		p.authURL = fmt.Sprintf("https://dash.cloudflare.com/argotunnel?state=%s", p.authState)
	}
	p.state = StateAwaitingAuth
	p.updatedAtMs = nowMs
	return AuthChallenge{
		ProviderID:   p.ID(),
		AuthURL:      p.authURL,
		StateToken:   p.authState,
		ExpiresAtMs:  nowMs + 10*60*1000,
		Instructions: "Sign in to Cloudflare Zero Trust to authorize a persistent HTTPS tunnel for mobile PWA and webhooks.",
	}, nil
}

// CompleteOAuth marks the guided Cloudflare OAuth authorization complete and activates the public endpoint.
func (p *CloudflareTunnelProvider) CompleteOAuth(stateToken, tunnelID, publicURL string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrProviderClosed
	}
	if p.authState != "" && stateToken != "" && stateToken != p.authState {
		return ErrAuthStateMismatch
	}
	parsed, err := url.Parse(strings.TrimSpace(publicURL))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("%w: public_url must be a valid https:// URL", ErrInvalidConfig)
	}
	nowMs := p.nowFn().UnixMilli()
	p.oauthDone = true
	p.tunnelID = strings.TrimSpace(tunnelID)
	p.publicURL = strings.TrimRight(parsed.String(), "/")
	p.authURL = ""
	p.state = StateReady
	p.message = "Cloudflare persistent HTTPS tunnel active"
	p.endpoint = EndpointInfo{
		ProviderID:     p.ID(),
		TransportKind:  TransportTunnel,
		Tier:           TierL2,
		URL:            p.publicURL,
		Host:           parsed.Hostname(),
		Port:           443,
		Public:         true,
		TLS:            true,
		EstimatedRTTMs: 45,
		Metadata: map[string]string{
			"tunnel_id":        p.tunnelID,
			"webhook_ready":    "true",
			"pwa_ready":        "true",
			"calls_turn_ready": fmt.Sprintf("%t", p.callsKeyID != "" && p.callsToken != ""),
		},
	}
	p.updatedAtMs = nowMs
	return nil
}

// PollAuth checks whether Cloudflare guided OAuth has completed.
func (p *CloudflareTunnelProvider) PollAuth(_ context.Context, stateToken string) (AuthPollResult, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return AuthPollResult{}, ErrProviderClosed
	}
	if p.authState != "" && stateToken != "" && stateToken != p.authState {
		return AuthPollResult{}, ErrAuthStateMismatch
	}
	if p.state == StateReady {
		return AuthPollResult{
			Completed:   true,
			Pending:     false,
			EndpointURL: p.endpoint.URL,
			Message:     p.message,
		}, nil
	}
	return AuthPollResult{
		Completed: false,
		Pending:   true,
		Message:   p.message,
	}, nil
}

// IssueTurnCredentials mints short-lived Cloudflare Calls TURN credentials if configured.
func (p *CloudflareTunnelProvider) IssueTurnCredentials(ctx context.Context, ttlSeconds int) (TurnCredentials, error) {
	p.mu.RLock()
	closed := p.closed
	keyID := p.callsKeyID
	apiToken := p.callsToken
	issuer := p.turnIssuer
	p.mu.RUnlock()

	if closed {
		return TurnCredentials{}, ErrProviderClosed
	}
	if keyID == "" || apiToken == "" {
		return TurnCredentials{}, ErrTurnNotConfigured
	}
	return issuer.MintTurnCredentials(ctx, keyID, apiToken, ttlSeconds)
}

func (p *CloudflareTunnelProvider) Status(_ context.Context) ProviderStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	details := map[string]string{
		"calls_turn_configured": fmt.Sprintf("%t", p.callsKeyID != "" && p.callsToken != ""),
	}
	if p.tunnelID != "" {
		details["tunnel_id"] = p.tunnelID
	}
	return ProviderStatus{
		ProviderID:  p.ID(),
		Name:        p.Name(),
		Tier:        TierL2,
		State:       p.state,
		Healthy:     p.state == StateReady,
		Message:     p.message,
		AuthURL:     p.authURL,
		EndpointURL: p.endpoint.URL,
		Details:     details,
		UpdatedAtMs: p.updatedAtMs,
	}
}

func (p *CloudflareTunnelProvider) Endpoint(_ context.Context) (EndpointInfo, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return EndpointInfo{}, ErrProviderClosed
	}
	if p.state != StateReady {
		return EndpointInfo{}, ErrProviderNotReady
	}
	return cloneEndpointInfo(p.endpoint), nil
}

func (p *CloudflareTunnelProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.state = StateClosed
	p.message = "closed"
	p.updatedAtMs = p.nowFn().UnixMilli()
	return nil
}
