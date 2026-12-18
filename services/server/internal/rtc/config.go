package rtc

import (
	"time"

	"github.com/pion/ice/v4"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// SignalSender delivers server-originated SFU rtc.signal frames (offer, answer,
// ice_candidate, hangup, sfu_join, sfu_leave) to a connected client.
// Implemented by *gateway.Hub without creating an import cycle.
type SignalSender interface {
	SendRtcSignal(channelID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) error
}

// Config configures the RTC service (room manager, TURN credentials, and SelfHost SFU).
type Config struct {
	Store        store.Store
	LicenseGate  license.LicenseGate // nil on Official, non-nil on SelfHost
	Evaluator    *perm.Evaluator     // optional; constructed from Store if nil
	SignalSender SignalSender        // optional at init; wired via SetSignalSender
	Mode         protocol.HostMode   // defaults to Store.Mode()
	EnableSFU    *bool               // defaults to Mode == protocol.HostModeSelfhost

	// ICE / TURN settings
	STUNServers        []string      // defaults to ["stun:stun.l.google.com:19302"] unless DisableDefaultSTUN
	DisableDefaultSTUN bool          // disables default public STUN servers (useful in offline/unit tests)
	TURNURLs           []string      // e.g. ["turn:turn.example.com:3478?transport=udp"]
	TURNSharedSecret   string        // coturn static-auth-secret for HMAC-SHA1 ephemeral credentials
	TURNCredentialTTL  time.Duration // defaults to 1 * time.Hour

	// SelfHost SFU networking
	UDPPortMin               uint16     // optional ephemeral UDP port lower bound (used when ICEUDPMux == nil && ICEUDPMuxPort == 0)
	UDPPortMax               uint16     // optional ephemeral UDP port upper bound
	ICEUDPMuxPort            int        // > 0 binds a single UDP PacketConn + webrtc.NewICEUDPMux
	ICEUDPMuxListenIP        string     // defaults to "0.0.0.0"
	ICEUDPMux                ice.UDPMux // optional pre-built mux (takes precedence over ICEUDPMuxPort)
	NAT1To1IPs               []string   // optional 1:1 NAT external IPs for host candidates
	IncludeLoopbackCandidate bool       // enables 127.0.0.1 loopback ICE candidates (for local integration tests)
	LoopbackOnly             bool
	ICEDisconnectedTimeout   time.Duration
	ICEFailedTimeout         time.Duration

	Clock func() int64 // UTC epoch ms; defaults to time.Now().UnixMilli

	// Optional shared runtime config manager (auto-constructed from Store if nil)
	RuntimeConfig *RuntimeConfigManager
	// AllowLoopbackForTests permits loopback HTTP targets in unit tests only; NEVER set in production.
	AllowLoopbackForTests bool
}
