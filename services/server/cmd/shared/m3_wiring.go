package shared

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/connectors"
	"tinadec.dev/denv/server/internal/notify"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/rtc"
	"tinadec.dev/denv/server/internal/scm"
	"tinadec.dev/denv/server/internal/work"
)

// M3Config customizes optional M3 extension wiring parameters (env vars are read as fallbacks).
type M3Config struct {
	STUNServers        []string
	DisableDefaultSTUN bool
	TURNURLs           []string
	TURNSharedSecret   string
	TURNCredentialTTL  time.Duration
	UDPPortMin         uint16
	UDPPortMax         uint16
	ICEUDPMuxPort      int
	ICEUDPMuxListenIP  string
	NAT1To1IPs         []string
	IncludeLoopback    bool
	LoopbackOnly       bool

	NotifyReplyDomain   string
	NotifyVAPIDSubject  string
	MentionEmailDelay   time.Duration
	ApprovalEmailDelay  time.Duration
	PushHTTPClient      *http.Client
	SMTPInsecureSkipTLS bool
	IMAPDialInsecure    bool

	SCMHTTPClient        *http.Client
	ConnectorsHTTPClient *http.Client
	QQAPIBaseURL         string
	QQTokenURL           string
	WeComAPIBaseURL      string
	LarkAPIBaseURL       string
	SlackAPIBaseURL      string
	TelegramAPIBaseURL   string
	TelegramPollInterval time.Duration
}

// M3Option mutates M3Config.
type M3Option func(*M3Config)

// WithM3Config applies a full M3Config override.
func WithM3Config(cfg M3Config) M3Option {
	return func(dst *M3Config) {
		*dst = cfg
	}
}

type m3Runtime struct {
	mu        sync.Mutex
	rtcSvc    *rtc.Service
	notifySvc *notify.Service
	scmSvc    *scm.Service
	connSvc   *connectors.Service
	initErr   error
}

type compositeIMHooks struct {
	notify *notify.Service
	conn   *connectors.Service
}

func (h compositeIMHooks) OnMessageCreated(ctx context.Context, msg protocol.MessageDto) {
	if h.notify != nil {
		h.notify.OnMessageCreated(ctx, msg)
	}
	if h.conn != nil {
		h.conn.OnMessageCreated(ctx, msg)
	}
}

type compositeWorkHooks struct {
	notify *notify.Service
	scm    *scm.Service
	conn   *connectors.Service
}

func (h compositeWorkHooks) OnApprovalRequested(ctx context.Context, approval protocol.ApprovalRequestDto) {
	if h.notify != nil {
		h.notify.OnApprovalRequested(ctx, approval)
	}
	if h.scm != nil {
		h.scm.OnApprovalRequested(ctx, approval)
	}
	if h.conn != nil {
		h.conn.OnApprovalRequested(ctx, approval)
	}
}

func (h compositeWorkHooks) OnWorkItemChanged(ctx context.Context, item protocol.WorkItemDto, createSCMIssue bool, scmConnectionID *string) {
	if h.notify != nil {
		h.notify.OnWorkItemChanged(ctx, item, createSCMIssue, scmConnectionID)
	}
	if h.scm != nil {
		h.scm.OnWorkItemChanged(ctx, item, createSCMIssue, scmConnectionID)
	}
	if h.conn != nil {
		h.conn.OnWorkItemChanged(ctx, item, createSCMIssue, scmConnectionID)
	}
}

type officeBridgeConnectorAdapter struct {
	ob *officebridge.Service
}

func (a officeBridgeConnectorAdapter) DispatchFromExternalIM(ctx context.Context, req connectors.CompanionDispatchRequest) (connectors.CompanionDispatchOutcome, error) {
	if a.ob == nil {
		return connectors.CompanionDispatchOutcome{}, officebridge.ErrNodeUnbound
	}
	res, err := a.ob.RouteMessageToCompanion(ctx, officebridge.DispatchInput{
		ChannelID:      req.ChannelID,
		SpaceID:        req.SpaceID,
		ConversationID: req.ConversationID,
		CompanionID:    req.CompanionQuery,
		SenderUserID:   req.SenderUserID,
		SenderName:     req.SenderName,
		MessageID:      req.MessageID,
		Text:           req.Text,
		QueueIfOffline: true,
	})
	if err != nil {
		return connectors.CompanionDispatchOutcome{}, err
	}
	return connectors.CompanionDispatchOutcome{
		DispatchID: res.DispatchID,
		Status:     res.Status,
		NodeID:     res.NodeID,
	}, nil
}

func (a officeBridgeConnectorAdapter) CancelFromExternalIM(ctx context.Context, channelID, spaceID, dispatchID, actorUserID, reason string) error {
	if a.ob == nil {
		return officebridge.ErrNodeUnbound
	}
	_, err := a.ob.CancelDispatch(ctx, channelID, spaceID, dispatchID, actorUserID, false, reason)
	return err
}

func (a officeBridgeConnectorAdapter) DecideApprovalFromExternalIM(ctx context.Context, channelID, spaceID, approvalKind, approvalID, decision, actorUserID, reason string) error {
	if a.ob == nil {
		return officebridge.ErrNodeUnbound
	}
	if approvalKind == "interaction_gate" {
		gates, err := a.ob.ListInteractionGates(ctx, channelID, spaceID, "", "", 100, false)
		if err != nil {
			return err
		}
		var nonce string
		for _, g := range gates {
			if g.GateID == approvalID {
				nonce = g.Nonce
				break
			}
		}
		dec := protocol.InteractionGateDecisionRejected
		if decision == "approve" {
			dec = protocol.InteractionGateDecisionApproved
		}
		_, err = a.ob.DecideInteractionGate(ctx, channelID, approvalID, actorUserID, false, protocol.DecideInteractionGateRequest{
			Nonce:          nonce,
			Decision:       dec,
			IdempotencyKey: "extim_" + approvalID + "_" + decision,
		})
		return err
	}
	// Default: inline diff approval
	apr, err := a.ob.GetDiffApproval(ctx, channelID, spaceID, approvalID)
	if err != nil {
		return err
	}
	_, err = a.ob.DecideDiffApproval(ctx, officebridge.DiffDecisionRequest{
		ChannelID:          channelID,
		SpaceID:            spaceID,
		ApprovalID:         approvalID,
		Action:             decision,
		ExpectedBaseSHA256: apr.BaseSHA256,
		ExpectedDiffSHA256: apr.DiffSHA256,
		Nonce:              apr.Nonce,
		Reason:             reason,
		ActorUserID:        actorUserID,
		IdempotencyKey:     "extim_" + approvalID + "_" + decision,
	})
	return err
}

// IsZeroExtensions reports whether exts has no custom registrars, hooks, or lifecycle callbacks configured.
func IsZeroExtensions(exts Extensions) bool {
	return len(exts.Registrars) == 0 &&
		exts.IMHooks == nil &&
		exts.WorkHooks == nil &&
		exts.RtcSignalHandler == nil &&
		exts.PresenceHook == nil &&
		len(exts.OnStart) == 0 &&
		len(exts.OnClose) == 0 &&
		len(exts.Validate) == 0
}

// DefaultM3Extensions builds the full M3 Extension bundle (rtc, notify, scm, connectors)
// using environment variables and server dependencies.
func DefaultM3Extensions() Extensions {
	return NewM3Extensions()
}

// NewM3Extensions builds the full M3 Extension bundle with optional overrides.
func NewM3Extensions(opts ...M3Option) Extensions {
	var cfg M3Config
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	rt := &m3Runtime{}

	registrar := func(mount *RouteMount, deps ServerDeps) {
		initCtx := context.Background()

		rtcCfg, err := buildRTCConfig(cfg, deps)
		if err != nil {
			rt.mu.Lock()
			rt.initErr = err
			rt.mu.Unlock()
			return
		}
		rtcSvc, err := rtc.NewService(rtcCfg)
		if err != nil {
			rt.mu.Lock()
			rt.initErr = err
			rt.mu.Unlock()
			return
		}

		var notifyGate notify.WriteGate
		var scmGate scm.WriteGate
		var connGate connectors.WriteGate
		if deps.LicenseGate != nil {
			notifyGate = deps.LicenseGate
			scmGate = deps.LicenseGate
			connGate = deps.LicenseGate
		}

		notifyCfg := notify.Config{
			Store:               deps.Store,
			Gate:                notifyGate,
			IM:                  deps.IM,
			Focus:               deps.Hub,
			Evaluator:           deps.Evaluator,
			DataDir:             deps.DataDir,
			PublicURL:           deps.IssuerURL,
			ReplyDomain:         firstNonEmptyTrimmed(cfg.NotifyReplyDomain, os.Getenv("DENV_NOTIFY_REPLY_DOMAIN")),
			VAPIDSubscriber:     firstNonEmptyTrimmed(cfg.NotifyVAPIDSubject, os.Getenv("DENV_NOTIFY_VAPID_SUBJECT")),
			PushHTTPClient:      cfg.PushHTTPClient,
			MentionEmailDelay:   cfg.MentionEmailDelay,
			ApprovalEmailDelay:  cfg.ApprovalEmailDelay,
			SMTPInsecureSkipTLS: cfg.SMTPInsecureSkipTLS,
			IMAPDialInsecure:    cfg.IMAPDialInsecure,
			Clock:               deps.Clock,
		}
		notifySvc, err := notify.NewService(initCtx, notifyCfg)
		if err != nil {
			_ = rtcSvc.Close()
			rt.mu.Lock()
			rt.initErr = err
			rt.mu.Unlock()
			return
		}

		scmSvc, err := scm.NewService(initCtx, scm.Config{
			Store:       deps.Store,
			Gate:        scmGate,
			IM:          deps.IM,
			Broadcaster: deps.Hub,
			Evaluator:   deps.Evaluator,
			DataDir:     deps.DataDir,
			PublicURL:   deps.IssuerURL,
			HTTPClient:  cfg.SCMHTTPClient,
			Clock:       deps.Clock,
		})
		if err != nil {
			notifySvc.Stop()
			_ = rtcSvc.Close()
			rt.mu.Lock()
			rt.initErr = err
			rt.mu.Unlock()
			return
		}

		connSvc, err := connectors.NewService(initCtx, connectors.Config{
			Store:                deps.Store,
			Gate:                 connGate,
			IM:                   deps.IM,
			WorkBroadcaster:      deps.Hub,
			WorkUpdater:          deps.Work,
			WorkCreator:          deps.Work,
			Evaluator:            deps.Evaluator,
			DataDir:              deps.DataDir,
			PublicBaseURL:        deps.IssuerURL,
			HTTPClient:           cfg.ConnectorsHTTPClient,
			Clock:                deps.Clock,
			QQAPIBaseURL:         cfg.QQAPIBaseURL,
			QQTokenURL:           cfg.QQTokenURL,
			WeComAPIBaseURL:      cfg.WeComAPIBaseURL,
			LarkAPIBaseURL:       cfg.LarkAPIBaseURL,
			SlackAPIBaseURL:      cfg.SlackAPIBaseURL,
			TelegramAPIBaseURL:   cfg.TelegramAPIBaseURL,
			TelegramPollInterval: cfg.TelegramPollInterval,
		})
		if err != nil {
			notifySvc.Stop()
			_ = rtcSvc.Close()
			rt.mu.Lock()
			rt.initErr = err
			rt.mu.Unlock()
			return
		}
		if deps.OfficeBridge != nil {
			connSvc.SetCompanionDispatcher(officeBridgeConnectorAdapter{ob: deps.OfficeBridge})
			deps.OfficeBridge.SetApprovalEventHook(func(evCtx context.Context, evt officebridge.ApprovalNotification) {
				connSvc.OnOfficeApprovalRequested(evCtx, connectors.OfficeApprovalNotification{
					Kind:           evt.Kind,
					ID:             evt.ID,
					SpaceID:        evt.SpaceID,
					ChannelID:      evt.ChannelID,
					ConversationID: evt.ConversationID,
					TopicID:        evt.TopicID,
					DispatchID:     evt.DispatchID,
					NodeID:         evt.NodeID,
					CompanionID:    evt.CompanionID,
					Title:          evt.Title,
					Summary:        evt.Summary,
					RiskLevel:      evt.RiskLevel,
					DeepLink:       evt.DeepLink,
					ExpiresAt:      evt.ExpiresAt,
				})
			})
		}

		rt.mu.Lock()
		rt.rtcSvc = rtcSvc
		rt.notifySvc = notifySvc
		rt.scmSvc = scmSvc
		rt.connSvc = connSvc
		rt.mu.Unlock()

		// Wire WS & domain hooks.
		if deps.Hub != nil {
			deps.Hub.SetRtcSignalHandler(rtcSvc)
			deps.Hub.SetPresenceHook(notifySvc)
		}
		if deps.IM != nil {
			deps.IM.SetHooks(compositeIMHooks{notify: notifySvc, conn: connSvc})
		}
		if deps.Work != nil {
			deps.Work.SetHooks(compositeWorkHooks{notify: notifySvc, scm: scmSvc, conn: connSvc})
			scmSvc.SetEventHook(func(evCtx context.Context, evt scm.InboundEventSummary) {
				var triggerKind protocol.AutopilotTriggerKind
				switch evt.Kind {
				case "issue":
					triggerKind = protocol.AutopilotTriggerKindSCMIssue
				case "pr_comment":
					triggerKind = protocol.AutopilotTriggerKindSCMPRComment
				case "ci_status":
					if evt.CIStatus == "failure" {
						triggerKind = protocol.AutopilotTriggerKindSCMCIFailed
					}
				}
				if triggerKind != "" {
					_, _ = deps.Work.EvaluateAutopilotRules(evCtx, work.AutopilotEvent{
						Kind:         triggerKind,
						ChannelID:    evt.ChannelID,
						RepoFullName: evt.RepoFullName,
						WorkItemID:   evt.WorkItemID,
						Action:       evt.Action,
						Labels:       evt.Labels,
						CommentBody:  evt.CommentBody,
						Branch:       evt.HeadBranch,
					})
				}
			})
		}

		adminWrite := func(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc {
			return mount.Helpers.RequireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
				if deps.LicenseGate != nil {
					if err := deps.LicenseGate.AllowWrite(r.Context()); err != nil {
						mount.Helpers.WriteError(w, r, err)
						return
					}
				}
				next(w, r, cctx)
			})
		}

		// RTC routes
		mount.Handle("POST /api/v1/rtc/rooms", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			rtcSvc.ServeCreateRoom(w, r, cctx.ChannelID, cctx.Principal.UserID)
		}))
		mount.Handle("GET /api/v1/rtc/turn-credentials", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			rtcSvc.ServeTurnCredentials(w, r, cctx.ChannelID, cctx.Principal.UserID)
		}))

		// Notify routes
		mount.Handle("GET /api/v1/notify/webpush/public-key", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
			notifySvc.ServeGetWebPushPublicKey(w, r)
		}))
		mount.Handle("POST /api/v1/notify/webpush/subscribe", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			notifySvc.ServeSubscribeWebPush(w, r, cctx.ChannelID, cctx.Principal.UserID)
		}))
		mount.Handle("GET /api/v1/admin/email-settings", mount.Helpers.RequireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			notifySvc.ServeGetEmailSettingsSummary(w, r, cctx.ChannelID)
		}))
		mount.Handle("PUT /api/v1/settings/email", adminWrite(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			notifySvc.ServeUpsertEmailSettings(w, r, cctx.ChannelID, cctx.Principal.UserID)
		}))
		mount.Handle("POST /api/v1/webhooks/email/inbound", http.HandlerFunc(notifySvc.ServeInboundEmailWebhook))

		// SCM routes
		mount.Handle("POST /api/v1/scm/connections", adminWrite(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			scmSvc.ServeCreateConnection(w, r, cctx.ChannelID, cctx.Principal.UserID)
		}))
		mount.Handle("POST /api/v1/webhooks/scm/{provider}/{bindingId}", http.HandlerFunc(scmSvc.ServeWebhook))

		// Connector routes
		_ = connSvc.EnsureAppSchema(initCtx)
		mount.Handle("GET /api/v1/connectors", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			connSvc.ServeListConnectors(w, r, cctx.ChannelID, cctx.Principal.UserID)
		}))
		mount.Handle("POST /api/v1/connectors/{platform}", adminWrite(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			connSvc.ServeUpsertConnector(w, r, cctx.ChannelID, cctx.Principal.UserID, r.PathValue("platform"))
		}))
		mount.Handle("GET /api/v1/connectors/apps/catalog", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
			mount.Helpers.WriteJSON(w, http.StatusOK, map[string]any{"items": connSvc.ListAppCatalog()})
		}))
		mount.Handle("GET /api/v1/connectors/apps/installations", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			items, err := connSvc.ListAppInstallations(r.Context(), cctx.ChannelID)
			if err != nil {
				mount.Helpers.WriteError(w, r, err)
				return
			}
			mount.Helpers.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
		}))
		mount.Handle("DELETE /api/v1/connectors/apps/installations/{id}", adminWrite(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			if err := connSvc.DeleteAppInstallation(r.Context(), cctx.ChannelID, r.PathValue("id")); err != nil {
				mount.Helpers.WriteError(w, r, err)
				return
			}
			mount.Helpers.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		}))
		mount.Handle("GET /api/v1/connectors/apps/{platform}/install", adminWrite(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			res, err := connSvc.BeginAppInstall(
				r.Context(),
				r.PathValue("platform"),
				cctx.ChannelID,
				strings.TrimSpace(r.URL.Query().Get("space_id")),
				strings.TrimSpace(r.URL.Query().Get("conversation_id")),
				cctx.Principal.UserID,
				derivePublicBaseURL(r),
			)
			if err != nil {
				mount.Helpers.WriteError(w, r, err)
				return
			}
			mount.Helpers.WriteJSON(w, http.StatusOK, res)
		}))
		mount.Handle("GET /api/v1/connectors/apps/{platform}/callback", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inst, err := connSvc.HandleAppCallback(r.Context(), r.PathValue("platform"), r.URL.Query())
			if err != nil {
				mount.Helpers.WriteError(w, r, err)
				return
			}
			mount.Helpers.WriteJSON(w, http.StatusOK, map[string]any{"installation": inst})
		}))
		mount.Handle("GET /api/v1/connectors/apps/subscriptions", mount.Helpers.AuthenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			items, err := connSvc.ListChannelSubscriptions(r.Context(), cctx.ChannelID)
			if err != nil {
				mount.Helpers.WriteError(w, r, err)
				return
			}
			mount.Helpers.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
		}))
		mount.Handle("PUT /api/v1/connectors/apps/subscriptions", adminWrite(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			var req connectors.ChannelSubscriptionDto
			if err := decodeJSONBody(r, &req, 1<<20); err != nil {
				mount.Helpers.WriteError(w, r, err)
				return
			}
			req.ChannelID = cctx.ChannelID
			saved, err := connSvc.UpsertChannelSubscription(r.Context(), req)
			if err != nil {
				mount.Helpers.WriteError(w, r, err)
				return
			}
			mount.Helpers.WriteJSON(w, http.StatusOK, map[string]any{"subscription": saved})
		}))
		mount.Handle("GET /api/v1/webhooks/connectors/{platform}/{bindingId}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connSvc.ServeInboundWebhook(w, r, r.PathValue("platform"), r.PathValue("bindingId"))
		}))
		mount.Handle("POST /api/v1/webhooks/connectors/{platform}/{bindingId}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connSvc.ServeInboundWebhook(w, r, r.PathValue("platform"), r.PathValue("bindingId"))
		}))
	}

	onStart := func(ctx context.Context) {
		rt.mu.Lock()
		nSvc := rt.notifySvc
		cSvc := rt.connSvc
		rt.mu.Unlock()
		if nSvc != nil {
			nSvc.Start(ctx)
		}
		if cSvc != nil {
			_ = cSvc.Start(ctx)
		}
	}

	onClose := func() error {
		rt.mu.Lock()
		cSvc := rt.connSvc
		nSvc := rt.notifySvc
		rSvc := rt.rtcSvc
		rt.mu.Unlock()

		if cSvc != nil {
			cSvc.Stop()
		}
		if nSvc != nil {
			nSvc.Stop()
		}
		if rSvc != nil {
			return rSvc.Close()
		}
		return nil
	}

	validate := func() error {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.initErr
	}

	return Extensions{
		Registrars: []RouteRegistrar{registrar},
		OnStart:    []func(context.Context){onStart},
		OnClose:    []func() error{onClose},
		Validate:   []func() error{validate},
	}
}

func buildRTCConfig(cfg M3Config, deps ServerDeps) (rtc.Config, error) {
	turnURLs := append([]string(nil), cfg.TURNURLs...)
	if len(turnURLs) == 0 {
		turnURLs = splitCommaList(os.Getenv("DENV_TURN_URLS"))
	}
	turnSecret := firstNonEmptyTrimmed(cfg.TURNSharedSecret, os.Getenv("DENV_TURN_SHARED_SECRET"))
	stunServers := append([]string(nil), cfg.STUNServers...)
	if len(stunServers) == 0 {
		stunServers = splitCommaList(os.Getenv("DENV_STUN_SERVERS"))
	}
	nat1To1 := append([]string(nil), cfg.NAT1To1IPs...)
	if len(nat1To1) == 0 {
		nat1To1 = splitCommaList(os.Getenv("DENV_RTC_NAT_1TO1_IPS"))
	}

	udpMuxPort := cfg.ICEUDPMuxPort
	if udpMuxPort == 0 {
		if raw := strings.TrimSpace(os.Getenv("DENV_RTC_UDP_MUX_PORT")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil {
				return rtc.Config{}, fmt.Errorf("invalid DENV_RTC_UDP_MUX_PORT %q: %w", raw, err)
			}
			udpMuxPort = v
		}
	}

	udpPortMin := cfg.UDPPortMin
	if udpPortMin == 0 {
		if raw := strings.TrimSpace(os.Getenv("DENV_RTC_UDP_PORT_MIN")); raw != "" {
			v, err := strconv.ParseUint(raw, 10, 16)
			if err != nil {
				return rtc.Config{}, fmt.Errorf("invalid DENV_RTC_UDP_PORT_MIN %q: %w", raw, err)
			}
			udpPortMin = uint16(v)
		}
	}

	udpPortMax := cfg.UDPPortMax
	if udpPortMax == 0 {
		if raw := strings.TrimSpace(os.Getenv("DENV_RTC_UDP_PORT_MAX")); raw != "" {
			v, err := strconv.ParseUint(raw, 10, 16)
			if err != nil {
				return rtc.Config{}, fmt.Errorf("invalid DENV_RTC_UDP_PORT_MAX %q: %w", raw, err)
			}
			udpPortMax = uint16(v)
		}
	}

	return rtc.Config{
		Store:                    deps.Store,
		LicenseGate:              deps.LicenseGate,
		Evaluator:                deps.Evaluator,
		SignalSender:             deps.Hub,
		Mode:                     deps.Mode,
		STUNServers:              stunServers,
		DisableDefaultSTUN:       cfg.DisableDefaultSTUN,
		TURNURLs:                 turnURLs,
		TURNSharedSecret:         turnSecret,
		TURNCredentialTTL:        cfg.TURNCredentialTTL,
		UDPPortMin:               udpPortMin,
		UDPPortMax:               udpPortMax,
		ICEUDPMuxPort:            udpMuxPort,
		ICEUDPMuxListenIP:        cfg.ICEUDPMuxListenIP,
		NAT1To1IPs:               nat1To1,
		IncludeLoopbackCandidate: cfg.IncludeLoopback,
		LoopbackOnly:             cfg.LoopbackOnly || os.Getenv("DENV_RTC_LOOPBACK_ONLY") == "1",
		Clock:                    deps.Clock,
	}, nil
}

func splitCommaList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
