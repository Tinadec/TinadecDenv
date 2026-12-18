package netbridge

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubCustomProvider struct {
	id   string
	caps TransportCapabilities
}

func (s *stubCustomProvider) ID() string                        { return s.id }
func (s *stubCustomProvider) Name() string                      { return "Custom FRP Enterprise Tunnel" }
func (s *stubCustomProvider) Capabilities() TransportCapabilities { return s.caps }
func (s *stubCustomProvider) Configure(_ context.Context, _ ProviderConfig) error {
	return nil
}
func (s *stubCustomProvider) Status(_ context.Context) ProviderStatus {
	return ProviderStatus{
		ProviderID: s.id,
		Name:       s.Name(),
		Tier:       s.caps.Tier,
		State:      StateReady,
		Healthy:    true,
	}
}
func (s *stubCustomProvider) Endpoint(_ context.Context) (EndpointInfo, error) {
	return EndpointInfo{
		ProviderID:     s.id,
		TransportKind:  s.caps.TransportKind,
		Tier:           s.caps.Tier,
		URL:            "https://frp.corp.example",
		Host:           "frp.corp.example",
		Port:           443,
		Public:         true,
		TLS:            true,
		EstimatedRTTMs: 12,
	}, nil
}
func (s *stubCustomProvider) Close() error { return nil }

type fakeSTUNProber struct {
	res STUNProbeResult
	err error
}

func (f fakeSTUNProber) ProbeSTUN(_ context.Context, _ []string) (STUNProbeResult, error) {
	return f.res, f.err
}

func TestRegistryLifecycleAndPluginExtensibility(t *testing.T) {
	reg := DefaultRegistry()

	list := reg.List()
	if len(list) != 5 {
		t.Fatalf("expected 5 default providers, got %d", len(list))
	}
	// Verify deterministic tier ordering: L1 (lan_mdns, ice_stun), L2 (tailscale, cloudflare), L3 (official_relay)
	wantOrder := []string{
		ProviderIDLANMDNS,
		ProviderIDICESTUN,
		ProviderIDTailscaleTSNet,
		ProviderIDCloudflareTunnel,
		ProviderIDOfficialRelay,
	}
	for i, want := range wantOrder {
		if list[i].ID() != want {
			t.Fatalf("order[%d] = %s, want %s", i, list[i].ID(), want)
		}
	}

	// Duplicate registration rejected
	if err := reg.Register(NewLANMDNSProvider(nil)); !errors.Is(err, ErrProviderDuplicate) {
		t.Fatalf("expected ErrProviderDuplicate, got %v", err)
	}

	// Register a future custom provider (e.g. corporate FRP) with zero core changes
	custom := &stubCustomProvider{
		id: "corp_frp",
		caps: TransportCapabilities{
			Tier:                TierL2,
			TransportKind:       TransportTunnel,
			SupportsPublicHTTPS: true,
			PriorityWithinTier:  5,
		},
	}
	if err := reg.Register(custom); err != nil {
		t.Fatalf("register custom provider: %v", err)
	}
	ladder := NewConnectivityLadder(reg)
	res, err := ladder.ResolveBest(context.Background(), ResolveRequest{Purpose: PurposePublicWebhook})
	if err != nil {
		t.Fatalf("resolve public webhook with custom provider: %v", err)
	}
	if res.Selected.ProviderID != "corp_frp" {
		t.Fatalf("expected corp_frp to be selected via capabilities without switch hardcoding, got %s", res.Selected.ProviderID)
	}

	if err := reg.CloseAll(); err != nil {
		t.Fatalf("CloseAll failed: %v", err)
	}
	if p, err := reg.Get(ProviderIDLANMDNS); err != nil || p.Status(context.Background()).State != StateClosed {
		t.Fatalf("expected provider state closed after CloseAll")
	}
}

func newGuidedTestRegistry() *Registry {
	reg := DefaultRegistry()
	_ = reg.Replace(NewTailscaleProvider(NewGuidedTSNetRuntime()))
	return reg
}

func TestConnectivityLadder3TierFallbackAndPurposeRouting(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry()

	lan := NewLANMDNSProvider(nil)
	ice := NewICESTUNProvider(fakeSTUNProber{
		res: STUNProbeResult{
			ReflexiveHost:  "203.0.113.10",
			ReflexivePort:  51234,
			NATType:        "full_cone",
			HolePunchable:  true,
			EstimatedRTTMs: 32,
		},
	})
	ts := NewTailscaleProvider(NewGuidedTSNetRuntime())
	cf := NewCloudflareTunnelProvider(nil)
	relay := NewOfficialRelayProvider(nil)

	reg.MustRegister(lan)
	reg.MustRegister(ice)
	reg.MustRegister(ts)
	reg.MustRegister(cf)
	reg.MustRegister(relay)

	ladder := NewConnectivityLadder(reg)

	// Nothing configured yet -> ErrNoAvailableTransport
	if _, err := ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposeDataPlane}); !errors.Is(err, ErrNoAvailableTransport) {
		t.Fatalf("expected ErrNoAvailableTransport when unconfigured, got %v", err)
	}

	// Enable L3 Official Relay only -> DataPlane degrades to L3
	if err := relay.Configure(ctx, ProviderConfig{
		Enabled:  true,
		Settings: map[string]string{"seat_token": "seat_secret_123"},
	}); err != nil {
		t.Fatalf("configure relay: %v", err)
	}
	res, err := ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposeDataPlane})
	if err != nil {
		t.Fatalf("resolve L3 fallback: %v", err)
	}
	if res.Selected.ProviderID != ProviderIDOfficialRelay || !res.Degraded {
		t.Fatalf("expected degraded L3 relay, got %+v", res)
	}

	// Enable L2 Cloudflare Tunnel (+ optional CF Calls TURN) -> PublicWebhook prefers L2 CF over L3 Relay,
	// while DataPlane still prefers L3 Relay or direct paths over public tunnel!
	if err := cf.Configure(ctx, ProviderConfig{
		Enabled: true,
		Settings: map[string]string{
			"tunnel_token":         "cf_tok_abc",
			"public_url":           "https://denv.example.com",
			"calls_turn_key_id":    "cf_key_1",
			"calls_turn_api_token": "cf_api_secret_1",
		},
	}); err != nil {
		t.Fatalf("configure cloudflare: %v", err)
	}
	pubRes, err := ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposePublicWebhook})
	if err != nil {
		t.Fatalf("resolve public webhook: %v", err)
	}
	if pubRes.Selected.ProviderID != ProviderIDCloudflareTunnel || pubRes.Selected.URL != "https://denv.example.com" {
		t.Fatalf("expected Cloudflare Tunnel for PublicWebhook, got %+v", pubRes.Selected)
	}
	// TURN credentials should prefer L2 Cloudflare Calls TURN over L3 Relay
	turnCreds, err := ladder.ResolveTurnCredentials(ctx, 1800)
	if err != nil {
		t.Fatalf("resolve TURN credentials: %v", err)
	}
	if turnCreds.ProviderID != ProviderIDCloudflareTunnel || len(turnCreds.URLs) == 0 || turnCreds.Credential == "" {
		t.Fatalf("expected Cloudflare Calls TURN credentials, got %+v", turnCreds)
	}

	// Enable L1 ICE -> DataPlane upgrades from L3 to L1 ICE (not degraded)
	if err := ice.Configure(ctx, ProviderConfig{Enabled: true}); err != nil {
		t.Fatalf("configure ice: %v", err)
	}
	dpRes, err := ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposeDataPlane})
	if err != nil {
		t.Fatalf("resolve data plane with ICE: %v", err)
	}
	if dpRes.Selected.ProviderID != ProviderIDICESTUN || dpRes.Degraded {
		t.Fatalf("expected L1 ICE for data plane, got %+v", dpRes)
	}

	// Enable L2 Tailscale with pre-auth key -> DataPlane prefers Tailscale over ICE (lan > tailscale > ice > relay)
	if err := ts.Configure(ctx, ProviderConfig{
		Enabled:  true,
		Settings: map[string]string{"hostname": "studio-mac", "auth_key": "tskey-auth-demo"},
	}); err != nil {
		t.Fatalf("configure tailscale: %v", err)
	}
	dpRes, err = ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposeDataPlane})
	if err != nil {
		t.Fatalf("resolve data plane with Tailscale: %v", err)
	}
	if dpRes.Selected.ProviderID != ProviderIDTailscaleTSNet {
		t.Fatalf("expected Tailscale to outrank ICE on data plane, got %s", dpRes.Selected.ProviderID)
	}

	// Enable L1 LAN/mDNS -> DataPlane prefers LAN over Tailscale (lan > tailscale > ice > relay)
	if err := lan.Configure(ctx, ProviderConfig{
		Enabled:  true,
		Settings: map[string]string{"listen_addr": "192.168.1.50:48740", "mtls_fingerprint": "sha256:lanfp"},
	}); err != nil {
		t.Fatalf("configure lan: %v", err)
	}
	dpRes, err = ladder.ResolveBest(ctx, ResolveRequest{Purpose: PurposeDataPlane})
	if err != nil {
		t.Fatalf("resolve data plane with LAN: %v", err)
	}
	if dpRes.Selected.ProviderID != ProviderIDLANMDNS {
		t.Fatalf("expected LAN to outrank Tailscale on data plane, got %s", dpRes.Selected.ProviderID)
	}
	// Verify fallback order: tailscale -> ice -> relay -> tunnel
	if len(dpRes.Fallbacks) != 4 {
		t.Fatalf("expected 4 fallbacks, got %d", len(dpRes.Fallbacks))
	}
	gotHints := []TransportKind{
		dpRes.Selected.TransportKind,
		dpRes.Fallbacks[0].TransportKind,
		dpRes.Fallbacks[1].TransportKind,
		dpRes.Fallbacks[2].TransportKind,
		dpRes.Fallbacks[3].TransportKind,
	}
	wantHints := []TransportKind{TransportLAN, TransportTailscale, TransportICE, TransportRelay, TransportTunnel}
	for i := range wantHints {
		if gotHints[i] != wantHints[i] {
			t.Fatalf("fallback rank[%d] = %s, want %s (full=%v)", i, gotHints[i], wantHints[i], gotHints)
		}
	}

	// Symmetric NAT makes STUN/ICE degraded rather than ready
	symICE := NewICESTUNProvider(fakeSTUNProber{
		res: STUNProbeResult{NATType: "symmetric", HolePunchable: false},
	})
	if err := symICE.Configure(ctx, ProviderConfig{Enabled: true}); err != nil {
		t.Fatalf("configure symmetric ICE: %v", err)
	}
	if symICE.Status(ctx).State != StateDegraded || symICE.Status(ctx).Healthy {
		t.Fatalf("expected symmetric NAT ICE to be degraded & unhealthy, got %+v", symICE.Status(ctx))
	}
}

func TestP2pSignalingBrokerRankingTicketsAndMTLS(t *testing.T) {
	now := time.Unix(1770000000, 0)
	nowMu := sync.Mutex{}
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	broker := NewP2pSignalingBroker([]byte("super-secret-signing-key-32bytes!"), nowFn)

	candidates := []DirectEndpointCandidate{
		{TransportHint: TransportRelay, Address: "wss://relay.tinadec.dev/p2p", EstimatedRTTMs: 70, Healthy: true},
		{TransportHint: TransportICE, Address: "ice://203.0.113.5:50000", EstimatedRTTMs: 30, Healthy: true},
		{TransportHint: TransportLAN, Address: "mtls://10.0.0.99:48740", EstimatedRTTMs: 1, Healthy: false}, // unhealthy excluded
		{TransportHint: TransportTailscale, Address: "mtls://100.64.0.22:48740", EstimatedRTTMs: 16, Healthy: true},
		{TransportHint: TransportLAN, Address: "mtls://192.168.1.20:48740", EstimatedRTTMs: 2, Healthy: true, MTLSFingerprint: "sha256:client-cert-1"},
		{TransportHint: TransportLAN, Address: "mtls://192.168.1.21:48740", EstimatedRTTMs: 5, Healthy: true},
	}

	neg, err := broker.NegotiateDataPlane(
		"spc_01", "node_desktop", "node_linux_hand", "tool_invoke",
		"sha256:client-cert-1", "sha256:server-cert-2",
		candidates,
		10*time.Minute, // exceeds MaxTicketTTL; must be capped at 5m
	)
	if err != nil {
		t.Fatalf("NegotiateDataPlane failed: %v", err)
	}
	if neg.Selected.TransportHint != TransportLAN || neg.Selected.Address != "mtls://192.168.1.20:48740" {
		t.Fatalf("expected lowest-RTT healthy LAN candidate, got %+v", neg.Selected)
	}
	if neg.Claims.ExpiresAtMs-neg.Claims.IssuedAtMs != MaxTicketTTL.Milliseconds() {
		t.Fatalf("expected ticket TTL capped at %v, got %dms", MaxTicketTTL, neg.Claims.ExpiresAtMs-neg.Claims.IssuedAtMs)
	}
	if neg.OfferFrame.Type != FrameTypeP2POffer || neg.OfferFrame.Ticket != neg.Ticket {
		t.Fatalf("unexpected offer frame: %+v", neg.OfferFrame)
	}

	// Verify ranking order across healthy candidates: lan(2ms) -> lan(5ms) -> tailscale -> ice -> relay
	wantAddrs := []string{
		"mtls://192.168.1.20:48740",
		"mtls://192.168.1.21:48740",
		"mtls://100.64.0.22:48740",
		"ice://203.0.113.5:50000",
		"wss://relay.tinadec.dev/p2p",
	}
	if len(neg.RankedCandidates) != len(wantAddrs) {
		t.Fatalf("expected %d ranked candidates, got %d", len(wantAddrs), len(neg.RankedCandidates))
	}
	for i, addr := range wantAddrs {
		if neg.RankedCandidates[i].Address != addr {
			t.Fatalf("ranked[%d] = %s, want %s", i, neg.RankedCandidates[i].Address, addr)
		}
	}

	// Tampered ticket must fail
	if _, err := broker.VerifyAndConsumeTicket(neg.Ticket+"x", TicketVerifyScope{}); !errors.Is(err, ErrInvalidTicket) {
		t.Fatalf("expected ErrInvalidTicket for tampered ticket, got %v", err)
	}

	// Wrong mTLS fingerprint must fail
	if _, err := broker.VerifyAndConsumeTicket(neg.Ticket, TicketVerifyScope{
		SessionID:             neg.SessionID,
		SpaceID:               "spc_01",
		SourceNodeID:          "node_desktop",
		TargetNodeID:          "node_linux_hand",
		ClientCertFingerprint: "sha256:wrong-client",
		ServerCertFingerprint: "sha256:server-cert-2",
	}); !errors.Is(err, ErrTicketScopeMismatch) {
		t.Fatalf("expected ErrTicketScopeMismatch for mTLS mismatch, got %v", err)
	}

	// Valid scope & mTLS fingerprints succeed once
	validScope := TicketVerifyScope{
		SessionID:             neg.SessionID,
		SpaceID:               "spc_01",
		SourceNodeID:          "node_desktop",
		TargetNodeID:          "node_linux_hand",
		ClientCertFingerprint: "sha256:client-cert-1",
		ServerCertFingerprint: "sha256:server-cert-2",
	}
	claims, err := broker.VerifyAndConsumeTicket(neg.Ticket, validScope)
	if err != nil {
		t.Fatalf("expected valid ticket consumption, got %v", err)
	}
	if claims.SessionID != neg.SessionID {
		t.Fatalf("unexpected claims session id: %s", claims.SessionID)
	}

	// Replay attempt must fail
	if _, err := broker.VerifyAndConsumeTicket(neg.Ticket, validScope); !errors.Is(err, ErrTicketReplayed) {
		t.Fatalf("expected ErrTicketReplayed on second use, got %v", err)
	}

	// Answer + ICE candidate flow
	sess, err := broker.AcceptAnswer(P2PSignalFrame{
		Type:            FrameTypeP2PAnswer,
		SessionID:       neg.SessionID,
		SpaceID:         "spc_01",
		SourceNodeID:    "node_linux_hand",
		TargetNodeID:    "node_desktop",
		TransportHint:   TransportLAN,
		SDPOrEndpoint:   "mtls://192.168.1.30:48740",
		MTLSFingerprint: "sha256:server-cert-2",
	})
	if err != nil || sess.State != "answered" {
		t.Fatalf("AcceptAnswer failed: sess=%+v err=%v", sess, err)
	}
	sess, err = broker.AddICECandidate(P2PSignalFrame{
		Type:          FrameTypeP2PICE,
		SessionID:     neg.SessionID,
		SpaceID:       "spc_01",
		SDPOrEndpoint: "candidate:1 1 udp 2122260223 192.168.1.30 48741 typ host",
	})
	if err != nil || len(sess.ICECandidates) != 1 {
		t.Fatalf("AddICECandidate failed: sess=%+v err=%v", sess, err)
	}

	// Expiry enforcement + prune
	tok2, _, err := broker.IssueTicket(TicketRequest{
		SessionID:     "p2p_short",
		SpaceID:       "spc_01",
		SourceNodeID:  "node_a",
		TargetNodeID:  "node_b",
		TransportHint: TransportTailscale,
		TTL:           5 * time.Second,
	})
	if err != nil {
		t.Fatalf("IssueTicket failed: %v", err)
	}
	advance(6 * time.Minute)
	if _, err := broker.VerifyAndConsumeTicket(tok2, TicketVerifyScope{}); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("expected ErrTicketExpired, got %v", err)
	}
	prunedSess, prunedTix := broker.PruneExpired()
	if prunedSess != 1 || prunedTix != 1 {
		t.Fatalf("expected 1 pruned session and 1 pruned ticket, got sess=%d tix=%d", prunedSess, prunedTix)
	}
}

func TestP2pSignalingBrokerConcurrentReplaySafety(t *testing.T) {
	broker := NewP2pSignalingBroker([]byte("concurrent-secret-key"), nil)
	tok, claims, err := broker.IssueTicket(TicketRequest{
		SessionID:     "p2p_race",
		SpaceID:       "spc_race",
		SourceNodeID:  "node_1",
		TargetNodeID:  "node_2",
		TransportHint: TransportLAN,
	})
	if err != nil {
		t.Fatalf("IssueTicket: %v", err)
	}
	scope := TicketVerifyScope{
		SessionID:    claims.SessionID,
		SpaceID:      claims.SpaceID,
		SourceNodeID: claims.SourceNodeID,
		TargetNodeID: claims.TargetNodeID,
	}

	const goroutines = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	replays := 0

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, verr := broker.VerifyAndConsumeTicket(tok, scope)
			mu.Lock()
			defer mu.Unlock()
			if verr == nil {
				successes++
			} else if errors.Is(verr, ErrTicketReplayed) {
				replays++
			} else {
				t.Errorf("unexpected error: %v", verr)
			}
		}()
	}
	wg.Wait()
	if successes != 1 || replays != goroutines-1 {
		t.Fatalf("expected exactly 1 success and %d replays, got successes=%d replays=%d", goroutines-1, successes, replays)
	}
}

func TestSetupWizardGoalsAndStateMachine(t *testing.T) {
	ctx := context.Background()

	t.Run("private_multi_device_tailscale_guided_login", func(t *testing.T) {
		reg := newGuidedTestRegistry()
		ladder := NewConnectivityLadder(reg)
		wiz := NewSetupWizard(ladder)

		snap, err := wiz.SelectGoal(GoalPrivateMultiDevice)
		if err != nil || snap.Stage != WizardGoalSelected {
			t.Fatalf("SelectGoal failed: snap=%+v err=%v", snap, err)
		}

		// Submit config without auth_key -> enters awaiting_auth with Tailscale login URL
		snap, err = wiz.SubmitConfig(ctx, WizardConfigSubmission{
			ProviderConfigs: map[string]ProviderConfig{
				ProviderIDTailscaleTSNet: {
					Enabled:  true,
					Settings: map[string]string{"hostname": "my-denv"},
				},
			},
		})
		if err != nil {
			t.Fatalf("SubmitConfig failed: %v", err)
		}
		if snap.Stage != WizardAwaitingAuth || len(snap.PendingAuths) != 1 {
			t.Fatalf("expected WizardAwaitingAuth with 1 challenge, got %+v", snap)
		}
		if !strings.HasPrefix(snap.PendingAuths[0].AuthURL, "https://login.tailscale.com/a/") {
			t.Fatalf("unexpected Tailscale AuthURL: %s", snap.PendingAuths[0].AuthURL)
		}

		// Poll before login completes -> still awaiting_auth
		snap, err = wiz.PollAuth(ctx)
		if err != nil || snap.Stage != WizardAwaitingAuth {
			t.Fatalf("expected still awaiting_auth before login, got stage=%s err=%v", snap.Stage, err)
		}

		// User completes Tailscale login in browser
		p, _ := reg.Get(ProviderIDTailscaleTSNet)
		ts := p.(*TailscaleProvider)
		if err := ts.CompleteInteractiveLogin("alice@example.com", "alice.ts.net", "100.64.10.2"); err != nil {
			t.Fatalf("CompleteInteractiveLogin: %v", err)
		}

		// Poll -> advances to verifying
		snap, err = wiz.PollAuth(ctx)
		if err != nil || snap.Stage != WizardVerifying {
			t.Fatalf("expected WizardVerifying after login, got stage=%s err=%v", snap.Stage, err)
		}

		// Verify -> completed
		snap, err = wiz.Verify(ctx)
		if err != nil || snap.Stage != WizardCompleted {
			t.Fatalf("expected WizardCompleted, got stage=%s err=%v", snap.Stage, err)
		}
		if snap.VerifiedLadder == nil || snap.VerifiedLadder.BestDataPlane == nil {
			t.Fatalf("expected verified ladder snapshot")
		}
	})

	t.Run("public_pwa_webhook_cloudflare_with_calls_turn", func(t *testing.T) {
		reg := DefaultRegistry()
		ladder := NewConnectivityLadder(reg)
		wiz := NewSetupWizard(ladder)

		if _, err := wiz.SelectGoal(GoalPublicPWAWebhook); err != nil {
			t.Fatalf("SelectGoal: %v", err)
		}
		snap, err := wiz.SubmitConfig(ctx, WizardConfigSubmission{
			ProviderConfigs: map[string]ProviderConfig{
				ProviderIDCloudflareTunnel: {
					Enabled: true,
					Settings: map[string]string{
						"tunnel_token":         "cf-token-xyz",
						"public_url":           "https://team.denv.example.com",
						"calls_turn_key_id":    "turn-key-1",
						"calls_turn_api_token": "turn-secret-1",
					},
				},
			},
		})
		if err != nil || snap.Stage != WizardVerifying {
			t.Fatalf("expected WizardVerifying with token config, got stage=%s err=%v", snap.Stage, err)
		}

		snap, err = wiz.Verify(ctx)
		if err != nil || snap.Stage != WizardCompleted {
			t.Fatalf("Verify failed: stage=%s err=%v", snap.Stage, err)
		}
		if snap.VerifiedLadder == nil || snap.VerifiedLadder.BestPublicHTTPS == nil || !snap.VerifiedLadder.HasTurnProvider {
			t.Fatalf("expected public HTTPS and TURN provider in verified ladder: %+v", snap.VerifiedLadder)
		}
	})

	t.Run("dual_mode_tailscale_and_cloudflare_split", func(t *testing.T) {
		reg := newGuidedTestRegistry()
		ladder := NewConnectivityLadder(reg)
		wiz := NewSetupWizard(ladder)

		if _, err := wiz.SelectGoal(GoalDualMode); err != nil {
			t.Fatalf("SelectGoal dual mode: %v", err)
		}
		snap, err := wiz.SubmitConfig(ctx, WizardConfigSubmission{
			ProviderConfigs: map[string]ProviderConfig{
				ProviderIDTailscaleTSNet: {
					Enabled:  true,
					Settings: map[string]string{"hostname": "dual-node", "auth_key": "tskey-dual"},
				},
				ProviderIDCloudflareTunnel: {
					Enabled: true,
					Settings: map[string]string{
						"tunnel_token": "cf-dual-tok",
						"public_url":   "https://dual.denv.example.com",
					},
				},
			},
		})
		if err != nil || snap.Stage != WizardVerifying {
			t.Fatalf("expected WizardVerifying in dual mode, got stage=%s err=%v", snap.Stage, err)
		}

		snap, err = wiz.Verify(ctx)
		if err != nil || snap.Stage != WizardCompleted {
			t.Fatalf("Verify dual mode failed: stage=%s err=%v", snap.Stage, err)
		}
		if snap.VerifiedLadder.BestPublicHTTPS == nil || snap.VerifiedLadder.BestPublicHTTPS.TransportKind != TransportTunnel {
			t.Fatalf("expected Cloudflare Tunnel for public HTTPS in dual mode, got %+v", snap.VerifiedLadder.BestPublicHTTPS)
		}
		if snap.VerifiedLadder.BestDataPlane == nil || snap.VerifiedLadder.BestDataPlane.TransportKind != TransportLAN {
			t.Fatalf("expected LAN direct for data plane in dual mode, got %+v", snap.VerifiedLadder.BestDataPlane)
		}

		// Back and Reset transitions
		snap = wiz.Back()
		if snap.Stage != WizardCompleted {
			// Completed does not silently regress on Back(); Reset clears it.
			t.Fatalf("unexpected stage after Back from Completed: %s", snap.Stage)
		}
		snap = wiz.Reset()
		if snap.Stage != WizardIdle || snap.Goal != "" {
			t.Fatalf("expected WizardIdle after Reset, got %+v", snap)
		}
	})

	t.Run("local_only_and_invalid_transitions", func(t *testing.T) {
		wiz := NewSetupWizard(NewConnectivityLadder(DefaultRegistry()))
		if _, err := wiz.SelectGoal("unknown_goal"); !errors.Is(err, ErrInvalidWizardStep) {
			t.Fatalf("expected ErrInvalidWizardStep for unknown goal, got %v", err)
		}
		if _, err := wiz.Verify(ctx); !errors.Is(err, ErrInvalidWizardStep) {
			t.Fatalf("expected ErrInvalidWizardStep for Verify in idle, got %v", err)
		}
		if _, err := wiz.SelectGoal(GoalLocalOnly); err != nil {
			t.Fatalf("SelectGoal local_only: %v", err)
		}
		if snap := wiz.Back(); snap.Stage != WizardIdle {
			t.Fatalf("expected WizardIdle after Back from GoalSelected, got %s", snap.Stage)
		}
		if _, err := wiz.SelectGoal(GoalLocalOnly); err != nil {
			t.Fatalf("SelectGoal local_only retry: %v", err)
		}
		snap, err := wiz.SubmitConfig(ctx, WizardConfigSubmission{})
		if err != nil || snap.Stage != WizardVerifying {
			t.Fatalf("SubmitConfig local_only: stage=%s err=%v", snap.Stage, err)
		}
		snap, err = wiz.Verify(ctx)
		if err != nil || snap.Stage != WizardCompleted {
			t.Fatalf("Verify local_only: stage=%s err=%v", snap.Stage, err)
		}
	})
}
