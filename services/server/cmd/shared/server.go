package shared

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/adminui"
	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/blobstore"
	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/scm"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/webui"
	"tinadec.dev/denv/server/internal/work"
)

// ServerConfig configures shared HTTP/WS server assembly for denv-official and denv-selfhost.
type ServerConfig struct {
	ServiceName       string
	Mode              protocol.HostMode
	Store             store.Store
	Gate              license.LicenseGate // required for selfhost, nil for official
	IssuerURL         string
	SigningKey        *auth.SigningKey
	LicensePrivateKey ed25519.PrivateKey // optional for official license minting
	LicenseKeyID      string
	OIDCConfigs       []auth.OIDCProviderConfig
	OfficialURL         string
	OfficialIssuer      string
	OfficialJWKS        []auth.JWK
	EnforceOfficialAuth bool
	OfficialAuthMode    string
	GitHubAuth          GitHubAuthConfig
	DataDir             string
	ServeWebUI           bool
	ServeAdminUI         bool
	ServeOpsUI           bool
	OpsAdminIdentifiers  []string
	OpsBootstrapHandle   string
	OpsBootstrapEmail    string
	OpsBootstrapPassword string
	OriginPatterns       []string
	Clock             func() int64
	Extensions        Extensions
}

// Server holds the wired HTTP handler, WebSocket Hub, domain services, and background task starters.
type Server struct {
	serviceName string
	mode        protocol.HostMode
	store       store.Store
	gate        license.LicenseGate
	authProv    auth.AuthProvider
	builtInAuth *auth.BuiltInAuthProvider
	oidcMu      sync.RWMutex
	oidcProv    *auth.ExternalOIDCProvider
	staticOIDC  []auth.OIDCProviderConfig
	blobStore   *blobstore.Manager
	imSvc       *im.Service
	hubSvc      *im.HubService
	permSvc     *perm.Service
	workSvc     *work.Service
	hub         *gateway.Hub
	authMW      *authMiddlewareSet
	jwksMgr     *OfficialJWKSManager
	mux         *http.ServeMux
	handler     http.Handler
	clock          func() int64
	dataDir             string
	issuerURL           string
	officialURL         string
	enforceOfficialAuth bool
	officialAuthMode    string
	githubAuth          GitHubAuthConfig
	githubStates        *githubOAuthStateStore
	officialHandoff     *officialHandoffStore
	opsAdminIdentifiers map[string]struct{}
	serveOpsUI          bool
	startedAt           int64
	opsSchemaMu         sync.Mutex
	opsSchemaReady      bool
	licensePrivKey      ed25519.PrivateKey
	licenseKeyID   string
	originPatterns       []string
	mediaTokenSecret     []byte
	allowLoopbackRemotes bool
	onStart              []func(context.Context)
	onClose     []func() error
	closeOnce   sync.Once
	closeErr    error
}

func (s *Server) pgPool() *pgxpool.Pool {
	if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok {
		return pg.Pool()
	}
	return nil
}

// BuildServer wires Auth, LicenseGate, Perm, IM, Work, Gateway Hub, REST Mux, M3 Extensions, and WebUI.
func BuildServer(ctx context.Context, cfg ServerConfig) (*Server, error) {
	if cfg.Store == nil {
		return nil, NewHTTPError(http.StatusInternalServerError, "internal_error", "Store is required", nil, nil)
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if cfg.ServiceName == "" {
		if cfg.Mode == protocol.HostModeOfficialCloud {
			cfg.ServiceName = "denv-official"
		} else {
			cfg.ServiceName = "denv-selfhost"
		}
	}

	var localGate auth.LocalAuthGate
	if cfg.Mode == protocol.HostModeSelfhost && cfg.Gate != nil {
		localGate = cfg.Gate
	}

	var jwksMgr *OfficialJWKSManager
	if cfg.Mode == protocol.HostModeSelfhost {
		staticKeys := cfg.OfficialJWKS
		if len(staticKeys) == 0 {
			if envKeys, err := ParseOfficialJWKSFromEnv(); err == nil && len(envKeys) > 0 {
				staticKeys = envKeys
			}
		}
		jwksMgr = NewOfficialJWKSManager(cfg.OfficialURL, cfg.OfficialIssuer, staticKeys, nil)
		if cfg.OfficialURL != "" && len(staticKeys) == 0 {
			_, _ = jwksMgr.Refresh(ctx, true)
		}
	}

	builtInAuth, err := auth.NewBuiltInAuthProvider(
		cfg.Store,
		cfg.Store,
		cfg.Store,
		cfg.SigningKey,
		auth.BuiltInConfig{
			Issuer:          cfg.IssuerURL,
			EnrollInChannel: cfg.Mode == protocol.HostModeSelfhost,
			OfficialJWKS:    cfg.OfficialJWKS,
			OfficialIssuer:  cfg.OfficialIssuer,
			Clock: func() time.Time {
				return time.UnixMilli(cfg.Clock())
			},
		},
		localGate,
	)
	if err != nil {
		return nil, err
	}

	var authProv auth.AuthProvider = builtInAuth
	if jwksMgr != nil {
		authProv = &RefreshingAuthProvider{
			Inner:          builtInAuth,
			JWKSManager:    jwksMgr,
			OfficialIssuer: cfg.OfficialIssuer,
			Clock:          cfg.Clock,
		}
	}

	oidcCfgs := cfg.OIDCConfigs
	if len(oidcCfgs) == 0 {
		oidcCfgs = auth.LoadOIDCConfigsFromEnv()
	}
	oidcProv, err := auth.NewExternalOIDCProvider(
		cfg.Store,
		builtInAuth,
		oidcCfgs,
		nil,
		func() time.Time { return time.UnixMilli(cfg.Clock()) },
	)
	if err != nil {
		return nil, err
	}

	var writeGate perm.LicenseWriteGate
	if cfg.Gate != nil {
		writeGate = cfg.Gate
	}

	permSvc := perm.NewService(cfg.Store, cfg.Store, cfg.Store, writeGate, cfg.Clock)

	blobMgr, err := blobstore.NewManager(ctx, blobstore.ManagerConfig{
		Store:   cfg.Store,
		DataDir: cfg.DataDir,
		Clock:   cfg.Clock,
	})
	if err != nil {
		return nil, err
	}

	mediaTokSecret, err := resolveMediaTokenSecret(ctx, cfg.Store, cfg.Clock)
	if err != nil {
		return nil, err
	}

	imSvc, err := im.NewService(im.ServiceConfig{
		Store:     cfg.Store,
		Gate:      cfg.Gate,
		DataDir:   cfg.DataDir,
		BlobStore: blobMgr,
		Hooks:     cfg.Extensions.IMHooks,
		Clock:     cfg.Clock,
	})
	if err != nil {
		return nil, err
	}

	workSvc, err := work.NewService(work.ServiceConfig{
		Store: cfg.Store,
		Gate:  cfg.Gate,
		IM:    imSvc,
		Hooks: cfg.Extensions.WorkHooks,
		Clock: cfg.Clock,
	})
	if err != nil {
		return nil, err
	}

	hubSvc, err := im.NewHubService(im.HubConfig{
		Store:             cfg.Store,
		LicensePrivateKey: cfg.LicensePrivateKey,
		LicenseKeyID:      cfg.LicenseKeyID,
		IssuerURL:         cfg.IssuerURL,
		Clock:             cfg.Clock,
	})
	if err != nil {
		return nil, err
	}

	hub, err := gateway.NewHub(gateway.Config{
		Store:          cfg.Store,
		AuthProvider:   authProv,
		LicenseGate:    cfg.Gate,
		IM:             imSvc,
		DM:             hubSvc,
		Exec:           workSvc,
		RtcHandler:     cfg.Extensions.RtcSignalHandler,
		PresenceHook:   cfg.Extensions.PresenceHook,
		OriginPatterns: cfg.OriginPatterns,
		Clock:          cfg.Clock,
	})
	if err != nil {
		return nil, err
	}

	imSvc.SetBroadcaster(hub)
	imSvc.SetReadAckSyncBroadcaster(readAckSyncAdapter{hub: hub})
	imSvc.SetAgentTrigger(workSvc)
	workSvc.SetBroadcaster(hub)
	workSvc.SetRepoValidator(func(provider protocol.ScmProvider, baseURL, repoFullName string) (string, string, error) {
		return scm.ValidateRepoWithRegistry(nil, provider, baseURL, repoFullName)
	})
	if hubSvc != nil {
		hubSvc.SetDMBroadcaster(hub)
	}

	authMW := &authMiddlewareSet{
		mode:     cfg.Mode,
		store:    cfg.Store,
		authProv: authProv,
		gate:     cfg.Gate,
	}

	licKid := strings.TrimSpace(cfg.LicenseKeyID)
	if licKid == "" {
		licKid = "official_license_1"
	}

	opsAdmins := make(map[string]struct{}, len(cfg.OpsAdminIdentifiers))
	for _, raw := range cfg.OpsAdminIdentifiers {
		norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		if norm != "" {
			opsAdmins[norm] = struct{}{}
		}
	}

	srv := &Server{
		serviceName:    cfg.ServiceName,
		mode:           cfg.Mode,
		store:          cfg.Store,
		gate:           cfg.Gate,
		authProv:         authProv,
		builtInAuth:      builtInAuth,
		oidcProv:         oidcProv,
		staticOIDC:       append(([]auth.OIDCProviderConfig)(nil), oidcCfgs...),
		blobStore:        blobMgr,
		imSvc:            imSvc,
		hubSvc:         hubSvc,
		permSvc:        permSvc,
		workSvc:        workSvc,
		hub:            hub,
		authMW:         authMW,
		jwksMgr:        jwksMgr,
		mux:            http.NewServeMux(),
		clock:          cfg.Clock,
		dataDir:             cfg.DataDir,
		issuerURL:           cfg.IssuerURL,
		officialURL:         strings.TrimRight(strings.TrimSpace(cfg.OfficialURL), "/"),
		enforceOfficialAuth: cfg.EnforceOfficialAuth,
		officialAuthMode:    strings.TrimSpace(cfg.OfficialAuthMode),
		githubAuth:          cfg.GitHubAuth,
		githubStates:        newGitHubOAuthStateStore(),
		officialHandoff:     newOfficialHandoffStore(),
		opsAdminIdentifiers: opsAdmins,
		serveOpsUI:          cfg.ServeOpsUI,
		startedAt:           cfg.Clock(),
		licensePrivKey:      cfg.LicensePrivateKey,
		licenseKeyID:   licKid,
		originPatterns:   append(([]string)(nil), cfg.OriginPatterns...),
		mediaTokenSecret: mediaTokSecret,
		onStart:          append(([]func(context.Context))(nil), cfg.Extensions.OnStart...),
		onClose:        append(([]func() error)(nil), cfg.Extensions.OnClose...),
	}

	srv.initSecurityGovernance(ctx)

	if err := srv.reloadOIDCProvider(ctx); err != nil {
		_ = srv.Close()
		return nil, err
	}

	nbBundle := initNetBridge(srv)

	if obSvc, err := initOfficeBridge(ctx, srv); err != nil {
		_ = srv.Close()
		return nil, err
	} else if obSvc != nil {
		if nbBundle != nil && nbBundle.broker != nil {
			obSvc.SetP2PBroker(nbBundle.broker)
		}
		obSvc.SetConversationSpaceChecker(srv.ValidateConversationInSpace)
		obSvc.SetGroupCompanionAdderWithChannel(srv.AddCompanionToConversation)
		obSvc.SetSessionValidator(srv.ValidateOfficeSession)
		workSvc.SetRuntimeNodeSource(officeRuntimeAdapter{ob: obSvc})
		workSvc.SetNodeSessionDispatcher(officeNodeDispatcherAdapter{ob: obSvc})
		obSvc.SetWorkSessionHooks(officebridge.WorkSessionHooks{
			OnNodeOnline: func(oCtx context.Context, channelID, _, _ string) {
				_, _ = workSvc.PumpDispatchQueue(oCtx, channelID)
			},
			OnSessionArtifact: func(aCtx context.Context, channelID, _, threadID, dispatchID string, art protocol.SessionArtifactPayload) {
				workSvc.OnNodeSessionArtifact(aCtx, channelID, threadID, dispatchID, art)
			},
			OnSessionComplete: func(cCtx context.Context, channelID, _, threadID, dispatchID, summary string, artifacts []protocol.SessionArtifactPayload) {
				workSvc.OnNodeSessionComplete(cCtx, channelID, threadID, dispatchID, summary, artifacts)
			},
		})
		srv.onStart = append(srv.onStart, func(runCtx context.Context) {
			workSvc.StartBackgroundScheduler(runCtx, 15*time.Second)
		})
		workSvc.SetWorkThreadArchiver(func(aCtx context.Context, channelID, threadID string, archived bool) error {
			threads, tErr := obSvc.ListActiveWorkThreadsForChannel(aCtx, channelID, "")
			if tErr != nil {
				return tErr
			}
			for _, th := range threads {
				if th.ThreadID == threadID {
					_, err := obSvc.ArchiveWorkThread(aCtx, channelID, th.ParentConversationID, threadID, th.CreatedByUserID, false, archived)
					return err
				}
			}
			return nil
		})
		imSvc.SetCompanionRouter(srv)
		srv.registerSessionEvictionHook(
			func(sessionID string) { _ = obSvc.EvictSSESession(sessionID) },
			func(userID string) { _ = obSvc.EvictSSEUser(userID) },
		)
	}

	if _, err := initCanvas(ctx, srv); err != nil {
		_ = srv.Close()
		return nil, err
	}

	if _, err := initRtcNotes(ctx, srv); err != nil {
		_ = srv.Close()
		return nil, err
	}

	srv.mountRoutes(cfg.ServeWebUI, cfg.ServeAdminUI, cfg.ServeOpsUI, cfg.Extensions.Registrars)
	for _, fn := range cfg.Extensions.Validate {
		if fn != nil {
			if err := fn(); err != nil {
				_ = srv.Close()
				return nil, err
			}
		}
	}
	return srv, nil
}

func (s *Server) mountRoutes(serveWebUI bool, serveAdminUI bool, serveOpsUI bool, registrars []RouteRegistrar) {
	mux := s.mux

	registerAuthRoutes(mux, s)
	registerGitHubAuthRoutes(mux, s)
	registerOfficialSSORoutes(mux, s)
	registerOpsRoutes(mux, s)
	registerHubRoutes(mux, s)
	registerChannelAndIMRoutes(mux, s)
	registerPermRoutes(mux, s)
	registerOrgRoutes(mux, s)
	registerWorkRoutes(mux, s)
	registerProjectRoutes(mux, s)
	registerCanvasRoutes(mux, s)
	registerNetBridgeRoutes(mux, s)
	registerAdminRoutes(mux, s)
	registerAuditRoutes(mux, s)
	registerAdminBackupRoutes(mux, s)
	registerStorageAndMediaRoutes(mux, s)
	registerIntegrationsAdminRoutes(mux, s)
	registerSocialAdminRoutes(mux, s)
	registerOfficeBridgeRoutes(mux, s)
	registerRtcNotesRoutes(mux, s)

	mux.HandleFunc("POST /api/v1/ws/ticket", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cc ChannelContext) {
		ticket, err := s.hub.IssueWSTicketWithSession(
			r.Context(),
			cc.ChannelID,
			cc.Principal.UserID,
			cc.Principal.DeviceID,
			cc.Principal.SessionID,
			cc.Principal.SessionVersion,
			gateway.DefaultWSTicketTTL,
		)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"ticket":             ticket,
			"expires_in_seconds": int(gateway.DefaultWSTicketTTL / time.Second),
		})
	}))

	mux.HandleFunc("GET /ws/v1", func(w http.ResponseWriter, r *http.Request) {
		s.hub.ServeWS(w, r)
	})

	mount := &RouteMount{
		Mux: mux,
		Handle: func(pattern string, h http.Handler) {
			mux.Handle(pattern, h)
		},
		HandleAuthed: func(pattern string, h http.Handler) {
			mux.Handle(pattern, s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
				h.ServeHTTP(w, r)
			}))
		},
		HandleAuthedWrite: func(pattern string, h http.Handler) {
			mux.Handle(pattern, s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
				h.ServeHTTP(w, r)
			}))
		},
		Helpers: AuthHelpers{
			AuthenticateChannel: s.authMW.authenticateChannel,
			RequireAdmin:        s.authMW.requireAdmin,
			RequireWriteGate:    s.authMW.requireWriteGate,
			WriteJSON:           WriteJSON,
			WriteError:          WriteProblemDetails,
		},
	}

	deps := ServerDeps{
		Mode:         s.mode,
		Store:        s.store,
		AuthProvider: s.authProv,
		LicenseGate:  s.gate,
		IM:           s.imSvc,
		Perm:         s.permSvc,
		Work:         s.workSvc,
		Hub:          s.hub,
		Evaluator:    s.permSvc.Evaluator(),
		DataDir:      s.dataDir,
		IssuerURL:    s.issuerURL,
		Clock:        s.clock,
	}

	for _, reg := range registrars {
		if reg != nil {
			reg(mount, deps)
		}
	}

	// Isolated Self-Host Admin Console mount (/admin and /admin/*) — enabled on denv-selfhost ONLY.
	if serveAdminUI {
		adminHandler := adminui.Handler()
		mux.Handle("/admin", adminHandler)
		mux.Handle("/admin/", adminHandler)
	}

	// Fallback handler: 501 not_implemented for unregistered M3 prefixes, 404 not_found for unknown /api/*, /ws/*, /.well-known/*, /admin/*, /ops/*,
	// and embedded WebUI for everything else when ServeWebUI is enabled.
	var webHandler http.Handler
	if serveWebUI {
		webHandler = webui.Handler()
	}

	consoleUIEnabled := webHandler != nil && s.mode == protocol.HostModeOfficialCloud
	if consoleUIEnabled {
		consoleHandler := http.StripPrefix("/console", webHandler)
		mux.HandleFunc("GET /console", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/console/", http.StatusFound)
		})
		mux.Handle("/console/", consoleHandler)
	}

	opsUIEnabled := serveOpsUI && webHandler != nil && s.mode == protocol.HostModeOfficialCloud
	if opsUIEnabled {
		opsHandler := http.StripPrefix("/ops", webHandler)
		mux.HandleFunc("GET /ops", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/ops/", http.StatusFound)
		})
		mux.Handle("/ops/", opsHandler)
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if isUnregisteredM3Path(p) {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "M3 extension module not registered", GetRequestID(r.Context()), nil)
			return
		}
		if strings.HasPrefix(p, "/api/") || p == "/api" ||
			strings.HasPrefix(p, "/ws/") || p == "/ws" ||
			strings.HasPrefix(p, "/.well-known/") || p == "/.well-known" ||
			strings.HasPrefix(p, "/admin/") || p == "/admin" ||
			(!consoleUIEnabled && (strings.HasPrefix(p, "/console/") || p == "/console")) ||
			(!opsUIEnabled && (strings.HasPrefix(p, "/ops/") || p == "/ops")) {
			WriteProblem(w, http.StatusNotFound, "not_found", "endpoint not found", GetRequestID(r.Context()), nil)
			return
		}
		if webHandler != nil {
			webHandler.ServeHTTP(w, r)
			return
		}
		WriteProblem(w, http.StatusNotFound, "not_found", "resource not found", GetRequestID(r.Context()), nil)
	})

	// Outermost middleware stack:
	// RequestIDMiddleware -> CORSMiddleware -> PathTraversalGuard (BEFORE ServeMux!) -> rateLimitMiddleware -> ChannelAliasMiddleware -> ServeMux
	s.handler = RequestIDMiddleware(CORSMiddleware(webui.PathTraversalGuard(s.rateLimitMiddleware(ChannelAliasMiddleware(mux)))))
}

type readAckSyncAdapter struct {
	hub *gateway.Hub
}

func (a readAckSyncAdapter) BroadcastReadAckSync(channelID, userID, excludeSessionID string, payload im.ReadAckSyncEvent) {
	if a.hub == nil {
		return
	}
	_ = a.hub.BroadcastReadAckSync(channelID, userID, excludeSessionID, gateway.ReadAckSyncPayload{
		ConversationID:  payload.ConversationID,
		LastReadSeq:     payload.LastReadSeq,
		SourceDeviceID:  payload.SourceDeviceID,
		SourceSessionID: payload.SourceSessionID,
		EventID:         payload.EventID,
		UpdatedAt:       payload.UpdatedAt,
	})
}

func isUnregisteredM3Path(p string) bool {
	prefixes := []string{
		"/api/v1/rtc/",
		"/api/v1/notify/",
		"/api/v1/settings/email",
		"/api/v1/scm/",
		"/api/v1/webhooks/",
		"/api/v1/connectors",
	}
	for _, pref := range prefixes {
		if strings.HasPrefix(p, pref) {
			return true
		}
	}
	return false
}

func (s *Server) effectivePolicy(ctx context.Context, channelID string) (protocol.EffectivePolicy, error) {
	if s.gate != nil {
		return s.gate.EffectivePolicy(ctx)
	}
	if s.mode == protocol.HostModeOfficialCloud && channelID != "" {
		if reg, err := s.store.GetRegisteredChannel(ctx, channelID); err == nil {
			return protocol.EffectivePolicy{
				ChannelID:        channelID,
				State:            protocol.LicenseStateActive,
				Source:           protocol.LicenseSourceOfficialQuotaToken,
				PlanTier:         reg.PlanTier,
				MaxMembers:       reg.MaxMembers,
				MaxWorkerDevices: reg.MaxWorkerDevices,
				RelayEnabled:     reg.RelayEnabled,
				AllowLocalAuth:   reg.AllowLocalAuth,
				ExpiresAt:        reg.LicenseExpiresAt,
			}, nil
		}
	}
	return protocol.EffectivePolicy{
		ChannelID:        channelID,
		State:            protocol.LicenseStateActive,
		Source:           protocol.LicenseSourceFreeDefault,
		PlanTier:         protocol.PlanTierFree,
		MaxMembers:       license.DefaultFreeMaxMembers,
		MaxWorkerDevices: license.DefaultFreeMaxWorkerDevices,
	}, nil
}

// StartBackgroundWorkers launches the A2A lease sweeper, SelfHost heartbeat loop, and extension workers.
func (s *Server) StartBackgroundWorkers(ctx context.Context) {
	s.imSvc.StartDispatchWorker(ctx)
	s.workSvc.StartLeaseSweeper(ctx, 10*time.Second)
	if s.gate != nil {
		s.gate.StartHeartbeatLoop(ctx)
	}
	for _, fn := range s.onStart {
		if fn != nil {
			fn(ctx)
		}
	}
}

// Close idempotently stops registered M3 extension services and background loops.
// It does not close the underlying Store so callers that manage store.Close separately remain unaffected.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		var errs []error
		for _, fn := range s.onClose {
			if fn != nil {
				if err := fn(); err != nil {
					errs = append(errs, err)
				}
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

func (s *Server) Handler() http.Handler           { return s.handler }
func (s *Server) Mux() *http.ServeMux             { return s.mux }
func (s *Server) Hub() *gateway.Hub               { return s.hub }
func (s *Server) AuthProvider() auth.AuthProvider { return s.authProv }
func (s *Server) IM() *im.Service                 { return s.imSvc }
func (s *Server) HubService() *im.HubService      { return s.hubSvc }
func (s *Server) Perm() *perm.Service             { return s.permSvc }
func (s *Server) Work() *work.Service             { return s.workSvc }
func (s *Server) Gate() license.LicenseGate       { return s.gate }
func (s *Server) BlobStore() *blobstore.Manager   { return s.blobStore }
func (s *Server) OriginPatterns() []string        { return append(([]string)(nil), s.originPatterns...) }
