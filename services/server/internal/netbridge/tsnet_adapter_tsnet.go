//go:build tsnet

package netbridge

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"tailscale.com/tsnet"
)

// NewDefaultTSNetRuntime returns the real BSD-3 tailscale.com/tsnet runtime when built with `-tags tsnet`.
func NewDefaultTSNetRuntime() TSNetRuntime {
	return &realTSNetRuntime{}
}

type realTSNetRuntime struct {
	mu     sync.Mutex
	closed bool
	srv    *tsnet.Server
}

func (r *realTSNetRuntime) Start(ctx context.Context, opts TSNetStartOptions) (TSNetState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return TSNetState{}, ErrProviderClosed
	}
	if r.srv != nil {
		_ = r.srv.Close()
		r.srv = nil
	}
	hostname := strings.TrimSpace(opts.Hostname)
	if hostname == "" {
		hostname = "tinadec-denv"
	}
	srv := &tsnet.Server{
		Hostname:   hostname,
		Dir:        opts.Dir,
		AuthKey:    opts.AuthKey,
		ControlURL: opts.ControlURL,
		Ephemeral:  opts.Ephemeral,
		Logf:       func(string, ...any) {},
	}
	if err := srv.Start(); err != nil {
		_ = srv.Close()
		return TSNetState{}, fmt.Errorf("netbridge: tsnet start failed: %w", err)
	}
	r.srv = srv
	return r.pollLocked(ctx)
}

func (r *realTSNetRuntime) Poll(ctx context.Context) (TSNetState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return TSNetState{}, ErrProviderClosed
	}
	if r.srv == nil {
		return TSNetState{}, ErrAuthNotStarted
	}
	return r.pollLocked(ctx)
}

func (r *realTSNetRuntime) pollLocked(ctx context.Context) (TSNetState, error) {
	lc, err := r.srv.LocalClient()
	if err != nil {
		return TSNetState{}, err
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return TSNetState{}, err
	}
	out := TSNetState{
		AuthURL: st.AuthURL,
	}
	if st.Self != nil {
		out.MagicDNS = strings.TrimSuffix(st.Self.DNSName, ".")
		if len(st.Self.TailscaleIPs) > 0 {
			out.TailscaleIP = st.Self.TailscaleIPs[0].String()
		}
		if st.Self.Relay != "" {
			out.DERPRegion = st.Self.Relay
		}
	}
	if st.CurrentTailnet != nil {
		out.TailnetName = st.CurrentTailnet.MagicDNSSuffix
	}
	out.LoggedIn = st.BackendState == "Running" && out.TailscaleIP != ""
	return out, nil
}

func (r *realTSNetRuntime) CompleteInteractiveLogin(_, _, _ string) error {
	// Real tsnet completes login out-of-band via the browser AuthURL.
	return nil
}

func (r *realTSNetRuntime) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.srv == nil {
		return nil
	}
	err := r.srv.Close()
	r.srv = nil
	return err
}
