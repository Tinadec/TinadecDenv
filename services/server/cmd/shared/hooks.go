package shared

import (
	"context"
	"net/http"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/work"
)

// ChannelContext represents the resolved authenticated caller and target channel for channel-scoped handlers.
type ChannelContext struct {
	Principal auth.Principal
	ChannelID string
	Member    *store.ChannelMemberRecord
}

// RouteMount exposes M2 HTTP mux registration + shared auth/channel/policy middleware to M3 modules.
type RouteMount struct {
	// Mux is the underlying ServeMux (prefer Handle/HandleAuthed/HandleAuthedWrite).
	Mux *http.ServeMux
	// Handle registers an unauthenticated/custom-auth route (e.g. SCM/Connector/Email webhooks with HMAC).
	Handle func(pattern string, h http.Handler)
	// HandleAuthed registers a route wrapped with Bearer/Ticket Auth + Channel resolution.
	HandleAuthed func(pattern string, h http.Handler)
	// HandleAuthedWrite registers a route wrapped with Auth + Channel resolution + LicenseGate !READONLY_EXPIRED check.
	HandleAuthedWrite func(pattern string, h http.Handler)
	// Helpers provides ergonomic typed handler wrappers and JSON/ProblemDetails writers.
	Helpers AuthHelpers
}

// AuthHelpers provides typed middleware wrappers and response helpers for M3 RouteRegistrars.
type AuthHelpers struct {
	AuthenticateChannel func(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc
	RequireAdmin        func(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc
	RequireWriteGate    func(next func(http.ResponseWriter, *http.Request, ChannelContext)) http.HandlerFunc
	WriteJSON           func(w http.ResponseWriter, status int, v any)
	WriteError          func(w http.ResponseWriter, r *http.Request, err error)
}

// RouteRegistrar is implemented by M3 packages (rtc, notify, scm, connectors) to mount their routes
// onto the M2 HTTP server without modifying M2 internal packages.
type RouteRegistrar func(mount *RouteMount, deps ServerDeps)

// ServerDeps exposes initialized M2 domain services to M3 RouteRegistrars.
type ServerDeps struct {
	Mode         protocol.HostMode
	Store        store.Store
	AuthProvider auth.AuthProvider
	LicenseGate  license.LicenseGate // nil on Official
	IM           *im.Service
	Perm         *perm.Service
	Work         *work.Service
	Hub          *gateway.Hub
	OfficeBridge *officebridge.Service
	Evaluator    *perm.Evaluator
	DataDir      string
	IssuerURL    string
	Clock        func() int64
}

// Extensions allows M3 modules to attach HTTP route registrars, domain lifecycle hooks,
// WebSocket RTC signal handlers, presence hooks, and startup/shutdown callbacks cleanly at server startup.
type Extensions struct {
	Registrars       []RouteRegistrar
	IMHooks          im.DomainHooks
	WorkHooks        work.DomainHooks
	RtcSignalHandler gateway.RtcSignalHandler
	PresenceHook     gateway.PresenceHook
	OnStart          []func(context.Context)
	OnClose          []func() error
	Validate         []func() error
}
