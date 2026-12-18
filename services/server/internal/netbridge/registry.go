package netbridge

import (
	"errors"
	"sort"
	"strings"
	"sync"
)

// Registry is a thread-safe compile-time registry of NetTransportProvider implementations.
// No dynamic external plugin loading is performed; providers are registered explicitly.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]NetTransportProvider
}

// NewRegistry creates an empty NetTransportProvider registry.
func NewRegistry() *Registry {
	return &Registry{
		providers: make(map[string]NetTransportProvider),
	}
}

// DefaultRegistry creates a Registry pre-populated with all built-in 3-tier providers:
//   - L1: LAN/mDNS, STUN/ICE
//   - L2: Tailscale tsnet, Cloudflare Tunnel (with optional CF Calls TURN)
//   - L3: Official managed Relay
func DefaultRegistry() *Registry {
	r := NewRegistry()
	r.MustRegister(NewLANMDNSProvider(nil))
	r.MustRegister(NewICESTUNProvider(nil))
	r.MustRegister(NewTailscaleProvider(nil))
	r.MustRegister(NewCloudflareTunnelProvider(nil))
	r.MustRegister(NewOfficialRelayProvider(nil))
	return r
}

// Register adds a provider to the registry. Duplicate IDs return ErrProviderDuplicate.
func (r *Registry) Register(p NetTransportProvider) error {
	if p == nil {
		return ErrProviderNil
	}
	id := strings.TrimSpace(p.ID())
	if id == "" {
		return ErrProviderEmptyID
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[id]; exists {
		return ErrProviderDuplicate
	}
	r.providers[id] = p
	return nil
}

// MustRegister registers a provider and panics on error. Intended for startup wiring.
func (r *Registry) MustRegister(p NetTransportProvider) {
	if err := r.Register(p); err != nil {
		panic(err)
	}
}

// Replace registers or replaces a provider by ID (useful for test doubles or re-binding).
func (r *Registry) Replace(p NetTransportProvider) error {
	if p == nil {
		return ErrProviderNil
	}
	id := strings.TrimSpace(p.ID())
	if id == "" {
		return ErrProviderEmptyID
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.providers[id] = p
	return nil
}

// Unregister removes a provider from the registry without closing it.
func (r *Registry) Unregister(id string) bool {
	id = strings.TrimSpace(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.providers[id]; !ok {
		return false
	}
	delete(r.providers, id)
	return true
}

// Get retrieves a provider by ID.
func (r *Registry) Get(id string) (NetTransportProvider, error) {
	id = strings.TrimSpace(id)
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[id]
	if !ok {
		return nil, ErrProviderNotFound
	}
	return p, nil
}

// Has reports whether a provider ID is registered.
func (r *Registry) Has(id string) bool {
	id = strings.TrimSpace(id)
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.providers[id]
	return ok
}

// List returns all registered providers sorted deterministically by
// (Tier ASC, PriorityWithinTier ASC, ID ASC).
func (r *Registry) List() []NetTransportProvider {
	r.mu.RLock()
	out := make([]NetTransportProvider, 0, len(r.providers))
	for _, p := range r.providers {
		out = append(out, p)
	}
	r.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		ci := out[i].Capabilities()
		cj := out[j].Capabilities()
		if ci.Tier != cj.Tier {
			return ci.Tier < cj.Tier
		}
		if ci.PriorityWithinTier != cj.PriorityWithinTier {
			return ci.PriorityWithinTier < cj.PriorityWithinTier
		}
		return out[i].ID() < out[j].ID()
	})
	return out
}

// ListByTier returns all providers belonging to the specified ConnectivityTier.
func (r *Registry) ListByTier(tier ConnectivityTier) []NetTransportProvider {
	all := r.List()
	out := make([]NetTransportProvider, 0, len(all))
	for _, p := range all {
		if p.Capabilities().Tier == tier {
			out = append(out, p)
		}
	}
	return out
}

// FindByCapability filters registered providers using a caller-supplied predicate.
func (r *Registry) FindByCapability(match func(TransportCapabilities) bool) []NetTransportProvider {
	all := r.List()
	out := make([]NetTransportProvider, 0, len(all))
	for _, p := range all {
		if match == nil || match(p.Capabilities()) {
			out = append(out, p)
		}
	}
	return out
}

// CloseAll closes every registered provider and joins any returned errors.
func (r *Registry) CloseAll() error {
	providers := r.List()
	var errs []error
	for _, p := range providers {
		if err := p.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
