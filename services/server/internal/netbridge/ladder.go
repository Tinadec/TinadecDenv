package netbridge

import (
	"context"
	"sort"
)

// RoutePurpose guides how ConnectivityLadder ranks and filters providers.
type RoutePurpose string

const (
	// PurposeDataPlane routes bulk files & high-frequency tool calls:
	// strictly prefers direct paths (lan > tailscale > ice > relay > tunnel).
	PurposeDataPlane RoutePurpose = "data_plane"
	// PurposeControlPlane routes control signaling / IM / approvals.
	PurposeControlPlane RoutePurpose = "control_plane"
	// PurposePublicWebhook routes GitHub/CNB/Feishu/WeChat webhooks & mobile PWA:
	// requires a public HTTPS endpoint (Cloudflare Tunnel > Official Relay).
	PurposePublicWebhook RoutePurpose = "public_webhook"
	// PurposePrivateMesh routes private cross-device traffic without public exposure.
	PurposePrivateMesh RoutePurpose = "private_mesh"
)

// ResolveRequest defines preferences when resolving the best transport path.
type ResolveRequest struct {
	Purpose            RoutePurpose
	RequirePublicHTTPS bool
	RequireDirectP2P   bool
	MaxTier            ConnectivityTier // 0 means no cap (L1..L3)
	ExcludeProviders   map[string]bool
}

// LadderResolution is the result of evaluating the 3-tier connectivity ladder.
type LadderResolution struct {
	Purpose   RoutePurpose   `json:"purpose"`
	Selected  EndpointInfo   `json:"selected"`
	Fallbacks []EndpointInfo `json:"fallbacks,omitempty"`
	Degraded  bool           `json:"degraded"`
	Reason    string         `json:"reason,omitempty"`
}

// LadderSnapshot summarizes all registered providers grouped by tier and health.
type LadderSnapshot struct {
	Providers       []ProviderStatus `json:"providers"`
	BestDataPlane   *EndpointInfo    `json:"best_data_plane,omitempty"`
	BestPublicHTTPS *EndpointInfo    `json:"best_public_https,omitempty"`
	HasTurnProvider bool             `json:"has_turn_provider"`
}

// ConnectivityLadder evaluates registered NetTransportProviders across
// L1 (LAN/mDNS + STUN/ICE) -> L2 (Tailscale tsnet + Cloudflare Tunnel) -> L3 (Official Relay)
// without hardcoding provider IDs.
type ConnectivityLadder struct {
	registry *Registry
}

// NewConnectivityLadder creates a 3-tier ConnectivityLadder backed by registry.
func NewConnectivityLadder(registry *Registry) *ConnectivityLadder {
	if registry == nil {
		registry = DefaultRegistry()
	}
	return &ConnectivityLadder{registry: registry}
}

// Registry returns the underlying provider registry.
func (l *ConnectivityLadder) Registry() *Registry {
	return l.registry
}

// ResolveBest selects the optimal healthy endpoint and ordered fallback chain for req.
func (l *ConnectivityLadder) ResolveBest(ctx context.Context, req ResolveRequest) (LadderResolution, error) {
	purpose := req.Purpose
	if purpose == "" {
		purpose = PurposeDataPlane
	}
	requirePublic := req.RequirePublicHTTPS || purpose == PurposePublicWebhook

	type scoredCandidate struct {
		endpoint EndpointInfo
		caps     TransportCapabilities
		score    int
	}

	providers := l.registry.List()
	candidates := make([]scoredCandidate, 0, len(providers))

	for _, p := range providers {
		if req.ExcludeProviders != nil && req.ExcludeProviders[p.ID()] {
			continue
		}
		caps := p.Capabilities()
		if req.MaxTier > 0 && caps.Tier > req.MaxTier {
			continue
		}
		if requirePublic && !caps.SupportsPublicHTTPS {
			continue
		}
		if req.RequireDirectP2P && !caps.SupportsDirectP2P {
			continue
		}
		if purpose == PurposePrivateMesh && !caps.SupportsPrivateMesh && !caps.SupportsDirectP2P {
			continue
		}

		st := p.Status(ctx)
		if !st.Healthy {
			continue
		}
		ep, err := p.Endpoint(ctx)
		if err != nil {
			continue
		}
		candidates = append(candidates, scoredCandidate{
			endpoint: ep,
			caps:     caps,
			score:    scoreForPurpose(purpose, caps),
		})
	}

	if len(candidates) == 0 {
		return LadderResolution{}, ErrNoAvailableTransport
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score < candidates[j].score
		}
		if candidates[i].endpoint.EstimatedRTTMs != candidates[j].endpoint.EstimatedRTTMs {
			return candidates[i].endpoint.EstimatedRTTMs < candidates[j].endpoint.EstimatedRTTMs
		}
		if candidates[i].caps.Tier != candidates[j].caps.Tier {
			return candidates[i].caps.Tier < candidates[j].caps.Tier
		}
		return candidates[i].endpoint.ProviderID < candidates[j].endpoint.ProviderID
	})

	selected := candidates[0].endpoint
	fallbacks := make([]EndpointInfo, 0, len(candidates)-1)
	for _, c := range candidates[1:] {
		fallbacks = append(fallbacks, c.endpoint)
	}

	degraded := false
	reason := ""
	if purpose == PurposeDataPlane && selected.Tier == TierL3 {
		degraded = true
		reason = "fell back to L3 relay because no L1/L2 direct or mesh transport is ready"
	}

	return LadderResolution{
		Purpose:   purpose,
		Selected:  selected,
		Fallbacks: fallbacks,
		Degraded:  degraded,
		Reason:    reason,
	}, nil
}

// ResolveTurnCredentials finds the highest-priority ready TurnTokenProvider (preferring L2 CF Calls TURN over L3 Relay).
func (l *ConnectivityLadder) ResolveTurnCredentials(ctx context.Context, ttlSeconds int) (TurnCredentials, error) {
	providers := l.registry.List()
	for _, p := range providers {
		tp, ok := p.(TurnTokenProvider)
		if !ok {
			continue
		}
		caps := p.Capabilities()
		if !caps.SupportsTURN {
			continue
		}
		creds, err := tp.IssueTurnCredentials(ctx, ttlSeconds)
		if err == nil {
			return creds, nil
		}
	}
	return TurnCredentials{}, ErrTurnNotConfigured
}

// Snapshot inspects every provider in the registry and returns a complete connectivity summary.
func (l *ConnectivityLadder) Snapshot(ctx context.Context) LadderSnapshot {
	providers := l.registry.List()
	statuses := make([]ProviderStatus, 0, len(providers))
	hasTurn := false
	for _, p := range providers {
		st := p.Status(ctx)
		statuses = append(statuses, st)
		if _, ok := p.(TurnTokenProvider); ok && p.Capabilities().SupportsTURN {
			hasTurn = true
		}
	}

	snap := LadderSnapshot{
		Providers:       statuses,
		HasTurnProvider: hasTurn,
	}
	if dp, err := l.ResolveBest(ctx, ResolveRequest{Purpose: PurposeDataPlane}); err == nil {
		ep := dp.Selected
		snap.BestDataPlane = &ep
	}
	if pub, err := l.ResolveBest(ctx, ResolveRequest{Purpose: PurposePublicWebhook}); err == nil {
		ep := pub.Selected
		snap.BestPublicHTTPS = &ep
	}
	return snap
}

func scoreForPurpose(purpose RoutePurpose, caps TransportCapabilities) int {
	switch purpose {
	case PurposePublicWebhook:
		// Public HTTPS endpoints: L2 tunnel preferred over L3 relay.
		if caps.SupportsPublicHTTPS {
			return int(caps.Tier)*100 + caps.PriorityWithinTier
		}
		return 1000
	case PurposeControlPlane:
		// Control plane favors reliable HTTPS / private mesh / LAN before relay.
		switch caps.TransportKind {
		case TransportTunnel:
			return 10
		case TransportTailscale:
			return 20
		case TransportLAN:
			return 30
		case TransportICE:
			return 40
		case TransportRelay:
			return 50
		default:
			return 100
		}
	case PurposePrivateMesh:
		// Private mesh strictly prefers direct LAN -> Tailscale -> ICE -> Relay.
		return caps.TransportKind.DataPlaneRank()*100 + caps.PriorityWithinTier
	case PurposeDataPlane:
		fallthrough
	default:
		// Data plane strictly ranks lan > tailscale > ice > relay > tunnel.
		return caps.TransportKind.DataPlaneRank()*100 + caps.PriorityWithinTier
	}
}
