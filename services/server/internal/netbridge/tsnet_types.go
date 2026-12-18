package netbridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
)

// TSNetStartOptions configures the embedded Tailscale (tsnet) runtime adapter.
type TSNetStartOptions struct {
	Hostname   string
	Dir        string
	AuthKey    string
	ControlURL string
	Ephemeral  bool
	ListenPort int
}

// TSNetState summarizes the current status of the embedded tsnet node.
type TSNetState struct {
	LoggedIn    bool
	AuthURL     string
	MagicDNS    string
	TailscaleIP string
	TailnetName string
	DERPRegion  string
}

// TSNetRuntime abstracts tailscale.com/tsnet so default builds can run offline
// while `-tags tsnet` wires the real BSD-3 tailscale.com/tsnet server.
type TSNetRuntime interface {
	Start(ctx context.Context, opts TSNetStartOptions) (TSNetState, error)
	Poll(ctx context.Context) (TSNetState, error)
	CompleteInteractiveLogin(account, tailnet, tailscaleIP string) error
	Close() error
}

// NewGuidedTSNetRuntime returns the zero-dependency offline guided runtime adapter
// used as the default without `-tags tsnet` and by deterministic offline unit tests.
func NewGuidedTSNetRuntime() TSNetRuntime {
	return &guidedTSNetRuntime{}
}

type guidedTSNetRuntime struct {
	mu      sync.Mutex
	started bool
	closed  bool
	opts    TSNetStartOptions
	state   TSNetState
}

func (r *guidedTSNetRuntime) Start(_ context.Context, opts TSNetStartOptions) (TSNetState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return TSNetState{}, ErrProviderClosed
	}
	hostname := strings.TrimSpace(opts.Hostname)
	if hostname == "" {
		hostname = "tinadec-denv"
	}
	r.opts = opts
	r.started = true

	// If an explicit pre-auth key is supplied, transition immediately to ready.
	if strings.TrimSpace(opts.AuthKey) != "" {
		tailnet := "tailnet.ts.net"
		r.state = TSNetState{
			LoggedIn:    true,
			MagicDNS:    fmt.Sprintf("%s.%s", hostname, tailnet),
			TailscaleIP: "100.64.0.10",
			TailnetName: tailnet,
			DERPRegion:  "hkg",
		}
		return r.state, nil
	}

	token := randomHex(12)
	controlBase := strings.TrimRight(strings.TrimSpace(opts.ControlURL), "/")
	if controlBase == "" {
		controlBase = "https://login.tailscale.com"
	}
	r.state = TSNetState{
		LoggedIn: false,
		AuthURL:  fmt.Sprintf("%s/a/%s", controlBase, token),
	}
	return r.state, nil
}

func (r *guidedTSNetRuntime) Poll(_ context.Context) (TSNetState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return TSNetState{}, ErrProviderClosed
	}
	if !r.started {
		return TSNetState{}, ErrAuthNotStarted
	}
	return r.state, nil
}

func (r *guidedTSNetRuntime) CompleteInteractiveLogin(account, tailnet, tailscaleIP string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrProviderClosed
	}
	if !r.started {
		return ErrAuthNotStarted
	}
	hostname := strings.TrimSpace(r.opts.Hostname)
	if hostname == "" {
		hostname = "tinadec-denv"
	}
	tailnet = strings.TrimSpace(tailnet)
	if tailnet == "" {
		tailnet = "tailnet.ts.net"
	}
	tailscaleIP = strings.TrimSpace(tailscaleIP)
	if tailscaleIP == "" {
		tailscaleIP = "100.64.0.11"
	}
	_ = account
	r.state = TSNetState{
		LoggedIn:    true,
		AuthURL:     "",
		MagicDNS:    fmt.Sprintf("%s.%s", hostname, tailnet),
		TailscaleIP: tailscaleIP,
		TailnetName: tailnet,
		DERPRegion:  "hkg",
	}
	return nil
}

func (r *guidedTSNetRuntime) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.started = false
	return nil
}

func randomHex(byteLen int) string {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "000000000000"
	}
	return hex.EncodeToString(b)
}
