package netbridge

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// SetupGoal expresses the user's connectivity objective rather than raw networking jargon.
type SetupGoal string

const (
	// GoalLocalOnly uses L1 zero-account LAN/mDNS + built-in STUN/ICE hole punching.
	GoalLocalOnly SetupGoal = "local_only"
	// GoalPrivateMultiDevice sets up Tailscale embedded tsnet for private multi-device WireGuard mesh.
	GoalPrivateMultiDevice SetupGoal = "private_multi_device"
	// GoalPublicPWAWebhook sets up Cloudflare Tunnel (+ optional CF Calls TURN) for public HTTPS PWA & webhooks.
	GoalPublicPWAWebhook SetupGoal = "public_pwa_webhook"
	// GoalDualMode combines Tailscale private mesh (fast data-plane) + Cloudflare Tunnel (public HTTPS/webhooks).
	GoalDualMode SetupGoal = "dual_mode"
)

// ValidSetupGoal reports whether g is a recognized goal.
func ValidSetupGoal(g SetupGoal) bool {
	switch g {
	case GoalLocalOnly, GoalPrivateMultiDevice, GoalPublicPWAWebhook, GoalDualMode:
		return true
	default:
		return false
	}
}

// WizardStage represents the current stage of the guided setup state machine.
type WizardStage string

const (
	WizardIdle         WizardStage = "idle"
	WizardGoalSelected WizardStage = "goal_selected"
	WizardConfiguring  WizardStage = "configuring"
	WizardAwaitingAuth WizardStage = "awaiting_auth"
	WizardVerifying    WizardStage = "verifying"
	WizardCompleted    WizardStage = "completed"
	WizardFailed       WizardStage = "failed"
)

// WizardStepPrompt describes what the UI/CLI should ask the user next.
type WizardStepPrompt struct {
	ProviderID    string          `json:"provider_id"`
	Title         string          `json:"title"`
	Description   string          `json:"description"`
	RequiredKeys  []string        `json:"required_keys,omitempty"`
	OptionalKeys  []string        `json:"optional_keys,omitempty"`
	AuthChallenge *AuthChallenge  `json:"auth_challenge,omitempty"`
	Completed     bool            `json:"completed"`
}

// WizardSnapshot captures the full state of SetupWizard for UI/CLI rendering.
type WizardSnapshot struct {
	Stage            WizardStage        `json:"stage"`
	Goal             SetupGoal          `json:"goal,omitempty"`
	TargetProviders  []string           `json:"target_providers,omitempty"`
	PendingPrompts   []WizardStepPrompt `json:"pending_prompts,omitempty"`
	PendingAuths     []AuthChallenge    `json:"pending_auths,omitempty"`
	VerifiedLadder   *LadderSnapshot    `json:"verified_ladder,omitempty"`
	LastError        string             `json:"last_error,omitempty"`
	UpdatedAtMs      int64              `json:"updated_at_unix_ms"`
}

// WizardConfigSubmission carries provider settings submitted during the configuring step.
type WizardConfigSubmission struct {
	ProviderConfigs map[string]ProviderConfig `json:"provider_configs"`
}

// SetupWizard implements the goal-oriented guided setup state machine for TinadecDenv connectivity:
//   - private_multi_device (Tailscale tsnet)
//   - public_pwa_webhook (Cloudflare Tunnel + optional CF Calls TURN)
//   - dual_mode (Tailscale data-plane + Cloudflare Tunnel control/webhooks)
//   - local_only (L1 LAN/mDNS + STUN/ICE)
type SetupWizard struct {
	mu              sync.Mutex
	ladder          *ConnectivityLadder
	nowFn           func() time.Time
	stage           WizardStage
	goal            SetupGoal
	targetProviders []string
	pendingAuths    map[string]AuthChallenge
	verifiedLadder  *LadderSnapshot
	lastError       string
	updatedAtMs     int64
}

// NewSetupWizard creates a guided setup wizard backed by ladder.
func NewSetupWizard(ladder *ConnectivityLadder) *SetupWizard {
	if ladder == nil {
		ladder = NewConnectivityLadder(DefaultRegistry())
	}
	return &SetupWizard{
		ladder:       ladder,
		nowFn:        time.Now,
		stage:        WizardIdle,
		pendingAuths: make(map[string]AuthChallenge),
		updatedAtMs:  time.Now().UnixMilli(),
	}
}

// SelectGoal transitions idle/failed/completed -> goal_selected and resolves which
// registered providers match the chosen goal by inspecting provider capabilities.
func (w *SetupWizard) SelectGoal(goal SetupGoal) (WizardSnapshot, error) {
	if !ValidSetupGoal(goal) {
		return WizardSnapshot{}, fmt.Errorf("%w: unsupported goal %q", ErrInvalidWizardStep, goal)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	targets := w.selectProvidersForGoalLocked(goal)
	if len(targets) == 0 {
		w.stage = WizardFailed
		w.lastError = fmt.Sprintf("no registered providers satisfy goal %q", goal)
		w.updatedAtMs = w.nowFn().UnixMilli()
		return w.snapshotLocked(), ErrNoAvailableTransport
	}

	w.goal = goal
	w.targetProviders = targets
	w.pendingAuths = make(map[string]AuthChallenge)
	w.verifiedLadder = nil
	w.lastError = ""
	w.stage = WizardGoalSelected
	w.updatedAtMs = w.nowFn().UnixMilli()
	return w.snapshotLocked(), nil
}

// SubmitConfig configures all target providers for the selected goal.
// If any provider requires interactive login (e.g., Tailscale scan URL or Cloudflare OAuth),
// the wizard transitions to WizardAwaitingAuth and returns actionable AuthChallenges.
// Otherwise it transitions directly to WizardVerifying.
func (w *SetupWizard) SubmitConfig(ctx context.Context, sub WizardConfigSubmission) (WizardSnapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stage != WizardGoalSelected && w.stage != WizardConfiguring && w.stage != WizardFailed && w.stage != WizardAwaitingAuth {
		return w.snapshotLocked(), fmt.Errorf("%w: cannot submit config from stage %s", ErrInvalidWizardStep, w.stage)
	}

	w.stage = WizardConfiguring
	w.lastError = ""
	w.pendingAuths = make(map[string]AuthChallenge)
	reg := w.ladder.Registry()

	for _, pid := range w.targetProviders {
		p, err := reg.Get(pid)
		if err != nil {
			w.stage = WizardFailed
			w.lastError = err.Error()
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}

		cfg, supplied := sub.ProviderConfigs[pid]
		if !supplied {
			cfg = ProviderConfig{Enabled: true}
		} else if !cfg.Enabled && len(cfg.Settings) > 0 {
			cfg.Enabled = true
		}

		if err := p.Configure(ctx, cfg); err != nil {
			w.stage = WizardFailed
			w.lastError = err.Error()
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}

		st := p.Status(ctx)
		if st.State == StateAwaitingAuth {
			if authProv, ok := p.(InteractiveAuthProvider); ok {
				ch, authErr := authProv.BeginAuth(ctx)
				if authErr != nil {
					w.stage = WizardFailed
					w.lastError = authErr.Error()
					w.updatedAtMs = w.nowFn().UnixMilli()
					return w.snapshotLocked(), authErr
				}
				w.pendingAuths[pid] = ch
			}
		}
	}

	w.updatedAtMs = w.nowFn().UnixMilli()
	if len(w.pendingAuths) > 0 {
		w.stage = WizardAwaitingAuth
	} else {
		w.stage = WizardVerifying
	}
	return w.snapshotLocked(), nil
}

// PollAuth polls all pending InteractiveAuthProviders. Once all complete, the wizard
// automatically advances to WizardVerifying.
func (w *SetupWizard) PollAuth(ctx context.Context) (WizardSnapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stage != WizardAwaitingAuth {
		return w.snapshotLocked(), fmt.Errorf("%w: cannot poll auth in stage %s", ErrInvalidWizardStep, w.stage)
	}

	reg := w.ladder.Registry()
	for pid, challenge := range w.pendingAuths {
		p, err := reg.Get(pid)
		if err != nil {
			w.stage = WizardFailed
			w.lastError = err.Error()
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}
		authProv, ok := p.(InteractiveAuthProvider)
		if !ok {
			delete(w.pendingAuths, pid)
			continue
		}
		res, err := authProv.PollAuth(ctx, challenge.StateToken)
		if err != nil {
			w.stage = WizardFailed
			w.lastError = err.Error()
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}
		if res.Completed {
			delete(w.pendingAuths, pid)
		}
	}

	w.updatedAtMs = w.nowFn().UnixMilli()
	if len(w.pendingAuths) == 0 {
		w.stage = WizardVerifying
	}
	return w.snapshotLocked(), nil
}

// Verify confirms that the ConnectivityLadder now satisfies the chosen SetupGoal
// and transitions the wizard to WizardCompleted.
func (w *SetupWizard) Verify(ctx context.Context) (WizardSnapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stage != WizardVerifying && w.stage != WizardCompleted {
		return w.snapshotLocked(), fmt.Errorf("%w: cannot verify from stage %s", ErrInvalidWizardStep, w.stage)
	}

	snap := w.ladder.Snapshot(ctx)
	switch w.goal {
	case GoalLocalOnly:
		if _, err := w.ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposeDataPlane, MaxTier: TierL1}); err != nil {
			w.stage = WizardFailed
			w.lastError = "no healthy L1 local transport ready"
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}
	case GoalPrivateMultiDevice:
		if _, err := w.ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposePrivateMesh}); err != nil {
			w.stage = WizardFailed
			w.lastError = "no healthy private mesh transport ready"
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}
	case GoalPublicPWAWebhook:
		if _, err := w.ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposePublicWebhook}); err != nil {
			w.stage = WizardFailed
			w.lastError = "no healthy public HTTPS transport ready"
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}
	case GoalDualMode:
		if _, err := w.ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposePrivateMesh}); err != nil {
			w.stage = WizardFailed
			w.lastError = "dual mode requires a healthy private mesh transport"
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}
		if _, err := w.ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposePublicWebhook}); err != nil {
			w.stage = WizardFailed
			w.lastError = "dual mode requires a healthy public HTTPS transport"
			w.updatedAtMs = w.nowFn().UnixMilli()
			return w.snapshotLocked(), err
		}
	}

	w.verifiedLadder = &snap
	w.stage = WizardCompleted
	w.lastError = ""
	w.updatedAtMs = w.nowFn().UnixMilli()
	return w.snapshotLocked(), nil
}

// Back moves the wizard one logical step backward.
func (w *SetupWizard) Back() WizardSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.stage {
	case WizardAwaitingAuth, WizardVerifying, WizardFailed:
		w.stage = WizardGoalSelected
		w.pendingAuths = make(map[string]AuthChallenge)
		w.lastError = ""
	case WizardGoalSelected:
		w.stage = WizardIdle
		w.goal = ""
		w.targetProviders = nil
	}
	w.updatedAtMs = w.nowFn().UnixMilli()
	return w.snapshotLocked()
}

// Reset returns the wizard to WizardIdle.
func (w *SetupWizard) Reset() WizardSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stage = WizardIdle
	w.goal = ""
	w.targetProviders = nil
	w.pendingAuths = make(map[string]AuthChallenge)
	w.verifiedLadder = nil
	w.lastError = ""
	w.updatedAtMs = w.nowFn().UnixMilli()
	return w.snapshotLocked()
}

// State returns a snapshot of the current wizard state.
func (w *SetupWizard) State() WizardSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.snapshotLocked()
}

func (w *SetupWizard) selectProvidersForGoalLocked(goal SetupGoal) []string {
	reg := w.ladder.Registry()
	seen := make(map[string]bool)
	var out []string
	addMatching := func(fn func(TransportCapabilities) bool) {
		for _, p := range reg.FindByCapability(fn) {
			if !seen[p.ID()] {
				seen[p.ID()] = true
				out = append(out, p.ID())
			}
		}
	}

	switch goal {
	case GoalLocalOnly:
		addMatching(func(c TransportCapabilities) bool { return c.Tier == TierL1 })
	case GoalPrivateMultiDevice:
		// Always keep L1 direct paths plus L2 private mesh (Tailscale).
		addMatching(func(c TransportCapabilities) bool { return c.Tier == TierL1 })
		addMatching(func(c TransportCapabilities) bool { return c.Tier == TierL2 && c.SupportsPrivateMesh })
	case GoalPublicPWAWebhook:
		// Keep L1 direct paths plus L2 public HTTPS tunnel (Cloudflare).
		addMatching(func(c TransportCapabilities) bool { return c.Tier == TierL1 })
		addMatching(func(c TransportCapabilities) bool { return c.Tier == TierL2 && c.SupportsPublicHTTPS })
	case GoalDualMode:
		// L1 direct + L2 private mesh (Tailscale data-plane) + L2 public HTTPS (Cloudflare control/webhook).
		addMatching(func(c TransportCapabilities) bool { return c.Tier == TierL1 })
		addMatching(func(c TransportCapabilities) bool { return c.Tier == TierL2 && (c.SupportsPrivateMesh || c.SupportsPublicHTTPS) })
	}
	return out
}

func (w *SetupWizard) snapshotLocked() WizardSnapshot {
	snap := WizardSnapshot{
		Stage:       w.stage,
		Goal:        w.goal,
		LastError:   w.lastError,
		UpdatedAtMs: w.updatedAtMs,
	}
	if len(w.targetProviders) > 0 {
		snap.TargetProviders = make([]string, len(w.targetProviders))
		copy(snap.TargetProviders, w.targetProviders)

		reg := w.ladder.Registry()
		prompts := make([]WizardStepPrompt, 0, len(w.targetProviders))
		for _, pid := range w.targetProviders {
			p, err := reg.Get(pid)
			if err != nil {
				continue
			}
			caps := p.Capabilities()
			prompt := WizardStepPrompt{
				ProviderID:  pid,
				Title:       p.Name(),
				Description: describeProviderForWizard(caps),
			}
			if ch, ok := w.pendingAuths[pid]; ok {
				chCopy := ch
				prompt.AuthChallenge = &chCopy
			}
			if caps.Tier == TierL2 && caps.SupportsPrivateMesh {
				prompt.OptionalKeys = []string{"hostname", "auth_key", "control_url"}
			} else if caps.Tier == TierL2 && caps.SupportsPublicHTTPS {
				prompt.OptionalKeys = []string{"tunnel_token", "public_url", "calls_turn_key_id", "calls_turn_api_token"}
			}
			st := p.Status(context.Background())
			prompt.Completed = st.Healthy
			prompts = append(prompts, prompt)
		}
		snap.PendingPrompts = prompts
	}
	if len(w.pendingAuths) > 0 {
		for _, pid := range w.targetProviders {
			if ch, ok := w.pendingAuths[pid]; ok {
				snap.PendingAuths = append(snap.PendingAuths, ch)
			}
		}
	}
	if w.verifiedLadder != nil {
		cp := *w.verifiedLadder
		snap.VerifiedLadder = &cp
	}
	return snap
}

func describeProviderForWizard(caps TransportCapabilities) string {
	switch {
	case caps.Tier == TierL1 && caps.TransportKind == TransportLAN:
		return "Zero-config local LAN / mDNS direct connection for gigabit data-plane transfers."
	case caps.Tier == TierL1 && caps.TransportKind == TransportICE:
		return "Built-in STUN / ICE hole punching for zero-account peer-to-peer connectivity."
	case caps.Tier == TierL2 && caps.SupportsPrivateMesh:
		return "Private WireGuard mesh across your personal devices with MagicDNS HTTPS and DERP fallback."
	case caps.Tier == TierL2 && caps.SupportsPublicHTTPS:
		return "Persistent public HTTPS entry for mobile PWA, external guests, and GitHub/CNB webhooks (+ optional Calls TURN)."
	default:
		return strings.TrimSpace(fmt.Sprintf("%s transport (%s)", caps.Tier.String(), caps.TransportKind))
	}
}
