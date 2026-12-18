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

// OfficialRelayProvider implements Tier L3 official managed TURN / Relay fallback.
type OfficialRelayProvider struct {
	mu          sync.RWMutex
	nowFn       func() time.Time
	state       ProviderState
	message     string
	relayURL    string
	seatToken   string
	turnURLs    []string
	endpoint    EndpointInfo
	updatedAtMs int64
	closed      bool
}

// NewOfficialRelayProvider constructs a Tier L3 managed relay fallback provider.
func NewOfficialRelayProvider(nowFn func() time.Time) *OfficialRelayProvider {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &OfficialRelayProvider{
		nowFn:       nowFn,
		state:       StateUnconfigured,
		relayURL:    "https://relay.tinadec.dev",
		turnURLs:    []string{"turns:turn.relay.tinadec.dev:5349?transport=tcp", "turn:turn.relay.tinadec.dev:3478?transport=udp"},
		updatedAtMs: nowFn().UnixMilli(),
	}
}

func (p *OfficialRelayProvider) ID() string   { return ProviderIDOfficialRelay }
func (p *OfficialRelayProvider) Name() string { return "Official Managed Relay / TURN Fallback" }

func (p *OfficialRelayProvider) Capabilities() TransportCapabilities {
	return TransportCapabilities{
		Tier:                 TierL3,
		TransportKind:        TransportRelay,
		SupportsPublicHTTPS:  true,
		SupportsNATTraversal: true,
		SupportsTURN:         true,
		RequiresAccount:      true,
		PriorityWithinTier:   10,
	}
}

func (p *OfficialRelayProvider) Configure(_ context.Context, cfg ProviderConfig) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrProviderClosed
	}

	nowMs := p.nowFn().UnixMilli()
	if !cfg.Enabled {
		p.state = StateUnconfigured
		p.message = "Official Relay disabled"
		p.endpoint = EndpointInfo{}
		p.updatedAtMs = nowMs
		return nil
	}

	relayURL := cfg.Setting("relay_url")
	if relayURL == "" {
		relayURL = p.relayURL
	}
	parsed, err := url.Parse(relayURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "wss") || parsed.Host == "" {
		return fmt.Errorf("%w: relay_url must be a valid https:// or wss:// URL", ErrInvalidConfig)
	}

	seatToken := cfg.Setting("seat_token")
	if seatToken == "" {
		return fmt.Errorf("%w: seat_token is required for official relay", ErrInvalidConfig)
	}

	turnURLs := p.turnURLs
	if rawTurn := cfg.Setting("turn_urls"); rawTurn != "" {
		if parsedTurn := splitCSV(rawTurn); len(parsedTurn) > 0 {
			turnURLs = parsedTurn
		}
	}

	p.relayURL = strings.TrimRight(parsed.String(), "/")
	p.seatToken = seatToken
	p.turnURLs = turnURLs
	p.state = StateReady
	p.message = "Official Relay fallback ready"
	p.endpoint = EndpointInfo{
		ProviderID:     p.ID(),
		TransportKind:  TransportRelay,
		Tier:           TierL3,
		URL:            p.relayURL,
		Host:           parsed.Hostname(),
		Port:           443,
		Public:         true,
		TLS:            true,
		EstimatedRTTMs: 85,
		Metadata: map[string]string{
			"turn_urls": strings.Join(turnURLs, ","),
		},
	}
	p.updatedAtMs = nowMs
	return nil
}

// IssueTurnCredentials mints short-lived HMAC TURN credentials scoped to the configured relay seat.
func (p *OfficialRelayProvider) IssueTurnCredentials(_ context.Context, ttlSeconds int) (TurnCredentials, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return TurnCredentials{}, ErrProviderClosed
	}
	if p.state != StateReady || p.seatToken == "" {
		return TurnCredentials{}, ErrTurnNotConfigured
	}
	if ttlSeconds <= 0 {
		ttlSeconds = 1800
	}
	if ttlSeconds > 43200 {
		ttlSeconds = 43200
	}
	exp := p.nowFn().Add(time.Duration(ttlSeconds) * time.Second)
	username := fmt.Sprintf("%d:tinadec-relay", exp.Unix())
	mac := hmac.New(sha256.New, []byte(p.seatToken))
	mac.Write([]byte(username))
	cred := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	urls := make([]string, len(p.turnURLs))
	copy(urls, p.turnURLs)
	return TurnCredentials{
		ProviderID:  p.ID(),
		URLs:        urls,
		Username:    username,
		Credential:  cred,
		TTLSeconds:  ttlSeconds,
		ExpiresAtMs: exp.UnixMilli(),
	}, nil
}

func (p *OfficialRelayProvider) Status(_ context.Context) ProviderStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return ProviderStatus{
		ProviderID:  p.ID(),
		Name:        p.Name(),
		Tier:        TierL3,
		State:       p.state,
		Healthy:     p.state == StateReady,
		Message:     p.message,
		EndpointURL: p.endpoint.URL,
		Details: map[string]string{
			"relay_url": p.relayURL,
			"turn_urls": strings.Join(p.turnURLs, ","),
		},
		UpdatedAtMs: p.updatedAtMs,
	}
}

func (p *OfficialRelayProvider) Endpoint(_ context.Context) (EndpointInfo, error) {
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

func (p *OfficialRelayProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.state = StateClosed
	p.message = "closed"
	p.updatedAtMs = p.nowFn().UnixMilli()
	return nil
}
