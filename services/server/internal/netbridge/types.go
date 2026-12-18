package netbridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ConnectivityTier represents the 3-tier connectivity ladder defined in the Tinadec architecture:
//   - TierL1: Built-in zero-account LAN/mDNS direct connect + STUN/ICE hole punching
//   - TierL2: Official guided BYO network (Tailscale tsnet + Cloudflare Tunnel + optional CF Calls TURN)
//   - TierL3: Official managed TURN/Relay seat fallback
type ConnectivityTier int

const (
	TierL1 ConnectivityTier = 1
	TierL2 ConnectivityTier = 2
	TierL3 ConnectivityTier = 3
)

func (t ConnectivityTier) String() string {
	switch t {
	case TierL1:
		return "L1"
	case TierL2:
		return "L2"
	case TierL3:
		return "L3"
	default:
		return fmt.Sprintf("L%d", int(t))
	}
}

// TransportKind categorizes the concrete data-plane / control-plane transport path.
// Data-plane ranking strictly follows: lan > tailscale > ice > relay.
type TransportKind string

const (
	TransportLAN       TransportKind = "lan"
	TransportTailscale TransportKind = "tailscale"
	TransportICE       TransportKind = "ice"
	TransportTunnel    TransportKind = "tunnel"
	TransportRelay     TransportKind = "relay"
)

// DataPlaneRank returns the deterministic preference rank for data-plane routing.
// Lower numbers are strictly preferred: lan(1) > tailscale(2) > ice(3) > relay(4) > tunnel(5).
func (k TransportKind) DataPlaneRank() int {
	switch k {
	case TransportLAN:
		return 1
	case TransportTailscale:
		return 2
	case TransportICE:
		return 3
	case TransportRelay:
		return 4
	case TransportTunnel:
		return 5
	default:
		return 100
	}
}

// ValidTransportHint checks whether a hint string is a recognized data-plane transport hint.
func ValidTransportHint(hint TransportKind) bool {
	switch hint {
	case TransportLAN, TransportTailscale, TransportICE, TransportRelay, TransportTunnel:
		return true
	default:
		return false
	}
}

// NormalizeTransportKind normalizes a transport kind string.
func NormalizeTransportKind(raw string) TransportKind {
	return TransportKind(strings.ToLower(strings.TrimSpace(raw)))
}

// Built-in provider IDs. Business logic must interact with providers through
// NetTransportProvider and capability interfaces rather than switching on IDs.
const (
	ProviderIDLANMDNS          = "lan_mdns"
	ProviderIDICESTUN          = "ice_stun"
	ProviderIDTailscaleTSNet   = "tailscale_tsnet"
	ProviderIDCloudflareTunnel = "cloudflare_tunnel"
	ProviderIDOfficialRelay    = "official_relay"
)

// ProviderState describes the lifecycle state of a NetTransportProvider.
type ProviderState string

const (
	StateUnconfigured ProviderState = "unconfigured"
	StateConfiguring  ProviderState = "configuring"
	StateAwaitingAuth ProviderState = "awaiting_auth"
	StateReady        ProviderState = "ready"
	StateDegraded     ProviderState = "degraded"
	StateError        ProviderState = "error"
	StateClosed       ProviderState = "closed"
)

// TransportCapabilities advertises what a NetTransportProvider can do so the
// ConnectivityLadder and SetupWizard can select providers without hardcoded switches.
type TransportCapabilities struct {
	Tier                 ConnectivityTier `json:"tier"`
	TransportKind        TransportKind    `json:"transport_kind"`
	SupportsDirectP2P    bool             `json:"supports_direct_p2p"`
	SupportsPublicHTTPS  bool             `json:"supports_public_https"`
	SupportsPrivateMesh  bool             `json:"supports_private_mesh"`
	SupportsNATTraversal bool             `json:"supports_nat_traversal"`
	SupportsTURN         bool             `json:"supports_turn"`
	SupportsMagicDNS     bool             `json:"supports_magic_dns"`
	SupportsMTLS         bool             `json:"supports_mtls"`
	RequiresAccount      bool             `json:"requires_account"`
	ZeroConfig           bool             `json:"zero_config"`
	PriorityWithinTier   int              `json:"priority_within_tier"`
}

// ProviderConfig holds generic key/value + typed settings for Configure.
type ProviderConfig struct {
	Enabled  bool              `json:"enabled"`
	Settings map[string]string `json:"settings,omitempty"`
}

// Setting returns a trimmed setting value if present.
func (c ProviderConfig) Setting(key string) string {
	if c.Settings == nil {
		return ""
	}
	return strings.TrimSpace(c.Settings[key])
}

// ProviderStatus reports the current health and auth state of a NetTransportProvider.
type ProviderStatus struct {
	ProviderID  string            `json:"provider_id"`
	Name        string            `json:"name"`
	Tier        ConnectivityTier  `json:"tier"`
	State       ProviderState     `json:"state"`
	Healthy     bool              `json:"healthy"`
	Message     string            `json:"message,omitempty"`
	AuthURL     string            `json:"auth_url,omitempty"`
	EndpointURL string            `json:"endpoint_url,omitempty"`
	Details     map[string]string `json:"details,omitempty"`
	UpdatedAtMs int64             `json:"updated_at_ms"`
}

// EndpointInfo describes a concrete reachable endpoint exposed by a provider.
type EndpointInfo struct {
	ProviderID      string            `json:"provider_id"`
	TransportKind   TransportKind     `json:"transport_kind"`
	Tier            ConnectivityTier  `json:"tier"`
	URL             string            `json:"url"`
	Host            string            `json:"host"`
	Port            int               `json:"port,omitempty"`
	Public          bool              `json:"public"`
	TLS             bool              `json:"tls"`
	MTLSFingerprint string            `json:"mtls_fingerprint,omitempty"`
	EstimatedRTTMs  int               `json:"estimated_rtt_ms,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
}

// NetTransportProvider is the plugin-ready core interface for all TinadecDenv
// network transport implementations (built-in L1/L2/L3 now; future enterprise VPN/FRP later).
// No dynamic external plugin loader is used; implementations are compiled in and registered in Registry.
type NetTransportProvider interface {
	ID() string
	Name() string
	Capabilities() TransportCapabilities
	Configure(ctx context.Context, cfg ProviderConfig) error
	Status(ctx context.Context) ProviderStatus
	Endpoint(ctx context.Context) (EndpointInfo, error)
	Close() error
}

// AuthChallenge represents an interactive login / OAuth / QR challenge for guided L2 providers.
type AuthChallenge struct {
	ProviderID  string `json:"provider_id"`
	AuthURL     string `json:"auth_url"`
	UserCode    string `json:"user_code,omitempty"`
	StateToken  string `json:"state_token"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	Instructions string `json:"instructions,omitempty"`
}

// AuthPollResult reports progress of an interactive provider authentication flow.
type AuthPollResult struct {
	Completed   bool   `json:"completed"`
	Pending     bool   `json:"pending"`
	EndpointURL string `json:"endpoint_url,omitempty"`
	AccountName string `json:"account_name,omitempty"`
	Message     string `json:"message,omitempty"`
}

// InteractiveAuthProvider is an optional capability interface implemented by
// providers that support guided one-click login (e.g., Tailscale tsnet, Cloudflare OAuth).
type InteractiveAuthProvider interface {
	BeginAuth(ctx context.Context) (AuthChallenge, error)
	PollAuth(ctx context.Context, stateToken string) (AuthPollResult, error)
}

// TurnCredentials holds short-lived TURN ICE server credentials (e.g., Cloudflare Calls TURN or official relay).
type TurnCredentials struct {
	ProviderID  string   `json:"provider_id"`
	URLs        []string `json:"urls"`
	Username    string   `json:"username"`
	Credential  string   `json:"credential"`
	TTLSeconds  int      `json:"ttl_seconds"`
	ExpiresAtMs int64    `json:"expires_at_ms"`
}

// TurnTokenProvider is an optional capability interface for providers capable of minting TURN credentials.
type TurnTokenProvider interface {
	IssueTurnCredentials(ctx context.Context, ttlSeconds int) (TurnCredentials, error)
}

// Sentinel domain errors for netbridge.
var (
	ErrProviderNil           = errors.New("netbridge: provider must not be nil")
	ErrProviderEmptyID       = errors.New("netbridge: provider ID must not be empty")
	ErrProviderDuplicate     = errors.New("netbridge: provider already registered")
	ErrProviderNotFound      = errors.New("netbridge: provider not found")
	ErrProviderNotReady      = errors.New("netbridge: provider is not ready")
	ErrProviderClosed        = errors.New("netbridge: provider is closed")
	ErrInvalidConfig         = errors.New("netbridge: invalid provider configuration")
	ErrNoAvailableTransport  = errors.New("netbridge: no healthy transport provider available")
	ErrAuthNotStarted        = errors.New("netbridge: authentication flow has not been started")
	ErrAuthStateMismatch     = errors.New("netbridge: authentication state token mismatch")
	ErrTurnNotConfigured     = errors.New("netbridge: TURN credentials are not configured on this provider")
	ErrInvalidTicket         = errors.New("netbridge: invalid P2P signaling ticket")
	ErrTicketExpired         = errors.New("netbridge: P2P signaling ticket has expired")
	ErrTicketReplayed        = errors.New("netbridge: P2P signaling ticket has already been consumed")
	ErrTicketScopeMismatch   = errors.New("netbridge: P2P ticket does not match session/node/space scope")
	ErrSessionNotFound       = errors.New("netbridge: P2P signaling session not found")
	ErrInvalidSignalingInput = errors.New("netbridge: invalid P2P signaling input")
	ErrInvalidWizardStep     = errors.New("netbridge: invalid setup wizard transition or input")
)
