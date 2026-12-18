package auth

import (
	"context"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

// Clock provides current wall-clock time.
type Clock func() time.Time

// LocalAuthGate determines whether local built-in authentication is permitted
// (always true on denv-official; gated by Enterprise license allow_local_auth on denv-selfhost).
type LocalAuthGate interface {
	AllowLocalAuth(ctx context.Context) bool
}

// LocalAuthGateFunc adapts a function to LocalAuthGate.
type LocalAuthGateFunc func(ctx context.Context) bool

func (f LocalAuthGateFunc) AllowLocalAuth(ctx context.Context) bool {
	if f == nil {
		return false
	}
	return f(ctx)
}

// EnterprisePolicyGate is optionally implemented by license.Gate so Enterprise
// self-hosted registration can dynamically read bound channel_id and max_members.
type EnterprisePolicyGate interface {
	LocalAuthGate
	BoundChannelID(ctx context.Context) string
	MaxMembers(ctx context.Context) int32
}

// Principal represents an authenticated caller extracted from an AccessToken or ChannelTicket.
type Principal struct {
	UserID          string
	SessionID       string
	DeviceID        string
	SessionVersion  int
	ChannelID       string
	Handle          string
	DisplayName     string
	AvatarURL       string
	IsChannelTicket bool
}

// TokenClaims represents standard JWT claims issued and verified by TinadecDenv.
type TokenClaims struct {
	Iss            string `json:"iss"`
	Sub            string `json:"sub"`
	Aud            string `json:"aud,omitempty"`
	SID            string `json:"sid,omitempty"`
	DeviceID       string `json:"device_id,omitempty"`
	SessionVersion int    `json:"session_version,omitempty"`
	Handle         string `json:"handle,omitempty"`
	Name           string `json:"name,omitempty"`
	AvatarURL      string `json:"avatar_url,omitempty"`
	Email          string `json:"email,omitempty"`
	IAT            int64  `json:"iat"`
	NBF            int64  `json:"nbf,omitempty"`
	Exp            int64  `json:"exp"`
	JTI            string `json:"jti,omitempty"`
}

// AuthProvider defines the unified authentication & token lifecycle domain contract.
type AuthProvider interface {
	Register(ctx context.Context, req protocol.RegisterRequest) (protocol.AuthResponse, error)
	Login(ctx context.Context, req protocol.LoginRequest) (protocol.AuthResponse, error)
	Refresh(ctx context.Context, req protocol.RefreshRequest) (protocol.AuthResponse, error)
	Logout(ctx context.Context, principal *Principal, req protocol.LogoutRequest) (protocol.LogoutResponse, error)
	AuthenticateAccessToken(ctx context.Context, token string) (Principal, error)
	AuthenticateChannelTicket(ctx context.Context, token string, expectedChannelID string) (Principal, error)
	MintChannelTicket(ctx context.Context, principal Principal, req protocol.ChannelTicketRequest) (protocol.ChannelTicketResponse, error)
	JWKS(ctx context.Context) (protocol.JwksResponse, error)
}
