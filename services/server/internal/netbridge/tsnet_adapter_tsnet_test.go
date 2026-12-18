//go:build tsnet

package netbridge

import (
	"context"
	"errors"
	"testing"
)

func TestRealTSNetRuntimeWiringAndLifecycle(t *testing.T) {
	rt := NewDefaultTSNetRuntime()
	if _, ok := rt.(*realTSNetRuntime); !ok {
		t.Fatalf("expected *realTSNetRuntime under -tags tsnet, got %T", rt)
	}

	// Poll before Start must return ErrAuthNotStarted.
	if _, err := rt.Poll(context.Background()); !errors.Is(err, ErrAuthNotStarted) {
		t.Fatalf("expected ErrAuthNotStarted before Start, got %v", err)
	}

	// CompleteInteractiveLogin is a safe no-op for real tsnet (browser out-of-band flow).
	if err := rt.CompleteInteractiveLogin("alice@example.com", "alice.ts.net", "100.64.0.1"); err != nil {
		t.Fatalf("unexpected error from CompleteInteractiveLogin: %v", err)
	}

	// Close is idempotent and transitions runtime to closed.
	if err := rt.Close(); err != nil {
		t.Fatalf("Close before Start failed: %v", err)
	}
	if _, err := rt.Poll(context.Background()); !errors.Is(err, ErrProviderClosed) {
		t.Fatalf("expected ErrProviderClosed after Close, got %v", err)
	}

	// Default TailscaleProvider wires realTSNetRuntime and respects lifecycle cleanly.
	p := NewTailscaleProvider(nil)
	if _, ok := p.runtime.(*realTSNetRuntime); !ok {
		t.Fatalf("expected TailscaleProvider(nil) to use *realTSNetRuntime under -tags tsnet, got %T", p.runtime)
	}
	if st := p.Status(context.Background()); st.State != StateUnconfigured {
		t.Fatalf("expected initial state unconfigured, got %s", st.State)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("provider Close failed: %v", err)
	}
	if st := p.Status(context.Background()); st.State != StateClosed {
		t.Fatalf("expected state closed after Close, got %s", st.State)
	}
}
