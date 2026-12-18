package rtc

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

// RoomTokenRequest carries the caller identity and target room for provider token minting.
type RoomTokenRequest struct {
	ChannelID      string
	ConversationID string
	RoomID         string
	UserID         string
	DisplayName    string
}

// RoomTokenResult holds the resolved provider connection metadata and optional signed access token.
type RoomTokenResult struct {
	Provider  ProviderKind `json:"provider"`
	Endpoint  string       `json:"endpoint,omitempty"`
	Token     string       `json:"token,omitempty"`
	ExpiresAt int64        `json:"expires_at,omitempty"`
}

// RoomJoinResponse extends protocol.RtcRoomResponse backwards-compatibly with pluggable provider
// and discoverable call room metadata.
type RoomJoinResponse struct {
	protocol.RtcRoomResponse
	Provider      ProviderKind       `json:"provider"`
	Endpoint      string             `json:"endpoint,omitempty"`
	Token         string             `json:"token,omitempty"`
	ExpiresAt     int64              `json:"expires_at,omitempty"`
	DERPServers   []DERPServerConfig `json:"derp_servers,omitempty"`
	Mode          CallMode           `json:"mode,omitempty"`
	MeetingID     string             `json:"meeting_id,omitempty"`
	CallMessageID string             `json:"call_message_id,omitempty"`
	Room          *CallRoomStateDto  `json:"room,omitempty"`
}

// RoomTokenResponse is returned by POST /api/v1/rtc/rooms/{roomId}/token.
type RoomTokenResponse struct {
	RoomID         string                  `json:"room_id"`
	ConversationID string                  `json:"conversation_id"`
	Provider       ProviderKind            `json:"provider"`
	Endpoint       string                  `json:"endpoint,omitempty"`
	Token          string                  `json:"token,omitempty"`
	ExpiresAt      int64                   `json:"expires_at,omitempty"`
	ICEServers     []protocol.IceServerDto `json:"ice_servers"`
	DERPServers    []DERPServerConfig      `json:"derp_servers,omitempty"`
}

// TurnCredentialsExtendedResponse extends protocol.TurnCredentialsResponse backwards-compatibly
// with dynamic provider, DERP, and NAT metadata.
type TurnCredentialsExtendedResponse struct {
	protocol.TurnCredentialsResponse
	Provider    ProviderKind       `json:"provider"`
	DERPServers []DERPServerConfig `json:"derp_servers,omitempty"`
	NAT1To1IPs  []string           `json:"nat_1to1_ips,omitempty"`
}

// RTCProvider abstracts pluggable RTC media backends (builtin_pion, livekit, external_sfu).
type RTCProvider interface {
	Kind() ProviderKind
	IssueRoomToken(ctx context.Context, req RoomTokenRequest) (RoomTokenResult, error)
}

// ResolveProvider builds the active RTCProvider from a hot-reloaded RuntimeConfig.
func ResolveProvider(cfg RuntimeConfig, clock func() int64) RTCProvider {
	if clock == nil {
		clock = func() int64 { return time.Now().UnixMilli() }
	}
	switch cfg.Provider {
	case ProviderLiveKit:
		return &liveKitProvider{cfg: cfg, clock: clock}
	case ProviderExternalSFU:
		return &externalSFUProvider{cfg: cfg, clock: clock}
	default:
		return &builtinPionProvider{cfg: cfg}
	}
}

type builtinPionProvider struct {
	cfg RuntimeConfig
}

func (p *builtinPionProvider) Kind() ProviderKind { return ProviderBuiltinPion }

func (p *builtinPionProvider) IssueRoomToken(_ context.Context, _ RoomTokenRequest) (RoomTokenResult, error) {
	return RoomTokenResult{
		Provider: ProviderBuiltinPion,
	}, nil
}

type liveKitProvider struct {
	cfg   RuntimeConfig
	clock func() int64
}

func (p *liveKitProvider) Kind() ProviderKind { return ProviderLiveKit }

func (p *liveKitProvider) IssueRoomToken(_ context.Context, req RoomTokenRequest) (RoomTokenResult, error) {
	if strings.TrimSpace(p.cfg.LiveKitURL) == "" || strings.TrimSpace(p.cfg.LiveKitAPIKey) == "" || strings.TrimSpace(p.cfg.LiveKitAPISecret) == "" {
		return RoomTokenResult{}, newError(ErrProviderNotConfigured.HTTPStatus, ErrProviderNotConfigured.Code, "livekit provider is not configured", nil)
	}
	ttl := int64(p.cfg.LiveKitTokenTTLSec)
	if ttl <= 0 {
		ttl = defaultLiveKitTokenTTLSec
	}
	nowSec := p.clock() / 1000
	tok, expMs, err := MintLiveKitJWT(p.cfg.LiveKitAPIKey, p.cfg.LiveKitAPISecret, req.RoomID, req.UserID, req.DisplayName, nowSec, ttl)
	if err != nil {
		return RoomTokenResult{}, err
	}
	return RoomTokenResult{
		Provider:  ProviderLiveKit,
		Endpoint:  p.cfg.LiveKitURL,
		Token:     tok,
		ExpiresAt: expMs,
	}, nil
}

type externalSFUProvider struct {
	cfg   RuntimeConfig
	clock func() int64
}

func (p *externalSFUProvider) Kind() ProviderKind { return ProviderExternalSFU }

func (p *externalSFUProvider) IssueRoomToken(_ context.Context, req RoomTokenRequest) (RoomTokenResult, error) {
	if strings.TrimSpace(p.cfg.ExternalSFUURL) == "" || strings.TrimSpace(p.cfg.ExternalSFUSigningSecret) == "" {
		return RoomTokenResult{}, newError(ErrProviderNotConfigured.HTTPStatus, ErrProviderNotConfigured.Code, "external_sfu provider is not configured", nil)
	}
	ttl := int64(p.cfg.ExternalSFUTokenTTLSec)
	if ttl <= 0 {
		ttl = defaultExtSFUTokenTTLSec
	}
	nowSec := p.clock() / 1000
	tok, expMs, err := MintExternalSFUJWT(
		p.cfg.ExternalSFUAPIKey,
		p.cfg.ExternalSFUSigningSecret,
		req.RoomID,
		req.ChannelID,
		req.ConversationID,
		req.UserID,
		req.DisplayName,
		nowSec,
		ttl,
	)
	if err != nil {
		return RoomTokenResult{}, err
	}
	return RoomTokenResult{
		Provider:  ProviderExternalSFU,
		Endpoint:  p.cfg.ExternalSFUURL,
		Token:     tok,
		ExpiresAt: expMs,
	}, nil
}

// --- Pure Go stdlib HS256 LiveKit & External SFU JWT ---

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

// LiveKitVideoGrant matches the official LiveKit AccessToken `video` claim specification.
type LiveKitVideoGrant struct {
	Room           string `json:"room"`
	RoomJoin       bool   `json:"roomJoin"`
	CanPublish     bool   `json:"canPublish"`
	CanSubscribe   bool   `json:"canSubscribe"`
	CanPublishData bool   `json:"canPublishData"`
}

// LiveKitClaims matches the standard LiveKit HS256 AccessToken JWT payload.
type LiveKitClaims struct {
	Iss   string            `json:"iss"`
	Sub   string            `json:"sub"`
	Jti   string            `json:"jti"`
	Name  string            `json:"name,omitempty"`
	Nbf   int64             `json:"nbf"`
	Exp   int64             `json:"exp"`
	Video LiveKitVideoGrant `json:"video"`
}

// ExternalSFUPermissions describes media capabilities granted to an external SFU token.
type ExternalSFUPermissions struct {
	Publish   bool `json:"publish"`
	Subscribe bool `json:"subscribe"`
	Data      bool `json:"data"`
}

// ExternalSFUClaims is the HS256 JWT payload issued for custom external SFU endpoints.
type ExternalSFUClaims struct {
	Iss            string                 `json:"iss"`
	Sub            string                 `json:"sub"`
	Name           string                 `json:"name,omitempty"`
	Room           string                 `json:"room"`
	ChannelID      string                 `json:"channel_id"`
	ConversationID string                 `json:"conversation_id"`
	Nbf            int64                  `json:"nbf"`
	Exp            int64                  `json:"exp"`
	Permissions    ExternalSFUPermissions `json:"permissions"`
}

func signHS256JWT(claims any, secret string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("rtc: JWT signing secret is empty")
	}
	hdrBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	encHdr := base64.RawURLEncoding.EncodeToString(hdrBytes)
	encPayload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := encHdr + "." + encPayload

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

func verifyHS256JWT(token, secret string, outClaims any) error {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return errors.New("rtc: malformed JWT")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return errors.New("rtc: invalid JWT header encoding")
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return errors.New("rtc: invalid JWT header JSON")
	}
	if hdr.Alg != "HS256" {
		return errors.New("rtc: unsupported JWT alg")
	}

	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(signingInput))
	expectedSig := mac.Sum(nil)

	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return errors.New("rtc: invalid JWT signature encoding")
	}
	if !hmac.Equal(expectedSig, gotSig) {
		return errors.New("rtc: invalid JWT signature")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("rtc: invalid JWT payload encoding")
	}
	if err := json.Unmarshal(payloadBytes, outClaims); err != nil {
		return errors.New("rtc: invalid JWT payload JSON")
	}
	return nil
}

// MintLiveKitJWT issues a standard LiveKit HS256 AccessToken JWT using only Go stdlib.
func MintLiveKitJWT(apiKey, apiSecret, roomID, userID, displayName string, nowSec, ttlSec int64) (string, int64, error) {
	if strings.TrimSpace(apiKey) == "" || strings.TrimSpace(apiSecret) == "" {
		return "", 0, newError(ErrProviderNotConfigured.HTTPStatus, ErrProviderNotConfigured.Code, "livekit api key and secret are required", nil)
	}
	if strings.TrimSpace(roomID) == "" || strings.TrimSpace(userID) == "" {
		return "", 0, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "room_id and user_id are required", nil)
	}
	if ttlSec <= 0 {
		ttlSec = defaultLiveKitTokenTTLSec
	}
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = userID
	}
	expSec := nowSec + ttlSec
	claims := LiveKitClaims{
		Iss:  strings.TrimSpace(apiKey),
		Sub:  strings.TrimSpace(userID),
		Jti:  strings.TrimSpace(userID),
		Name: name,
		Nbf:  nowSec,
		Exp:  expSec,
		Video: LiveKitVideoGrant{
			Room:           strings.TrimSpace(roomID),
			RoomJoin:       true,
			CanPublish:     true,
			CanSubscribe:   true,
			CanPublishData: true,
		},
	}
	tok, err := signHS256JWT(claims, strings.TrimSpace(apiSecret))
	if err != nil {
		return "", 0, err
	}
	return tok, expSec * 1000, nil
}

// VerifyLiveKitJWT verifies a LiveKit HS256 JWT signature and time window (nbf/exp).
func VerifyLiveKitJWT(token, apiSecret string, nowSec int64) (LiveKitClaims, error) {
	var claims LiveKitClaims
	if err := verifyHS256JWT(token, strings.TrimSpace(apiSecret), &claims); err != nil {
		return LiveKitClaims{}, err
	}
	if nowSec > 0 {
		if claims.Nbf > 0 && nowSec < claims.Nbf-5 {
			return LiveKitClaims{}, errors.New("rtc: JWT not yet valid")
		}
		if claims.Exp > 0 && nowSec >= claims.Exp {
			return LiveKitClaims{}, errors.New("rtc: JWT expired")
		}
	}
	return claims, nil
}

// MintExternalSFUJWT signs a room access JWT for custom external SFU backends.
func MintExternalSFUJWT(apiKey, signingSecret, roomID, channelID, convID, userID, displayName string, nowSec, ttlSec int64) (string, int64, error) {
	if strings.TrimSpace(signingSecret) == "" {
		return "", 0, newError(ErrProviderNotConfigured.HTTPStatus, ErrProviderNotConfigured.Code, "external_sfu signing secret is required", nil)
	}
	if strings.TrimSpace(roomID) == "" || strings.TrimSpace(userID) == "" {
		return "", 0, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "room_id and user_id are required", nil)
	}
	if ttlSec <= 0 {
		ttlSec = defaultExtSFUTokenTTLSec
	}
	iss := strings.TrimSpace(apiKey)
	if iss == "" {
		iss = "denv"
	}
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = userID
	}
	expSec := nowSec + ttlSec
	claims := ExternalSFUClaims{
		Iss:            iss,
		Sub:            strings.TrimSpace(userID),
		Name:           name,
		Room:           strings.TrimSpace(roomID),
		ChannelID:      strings.TrimSpace(channelID),
		ConversationID: strings.TrimSpace(convID),
		Nbf:            nowSec,
		Exp:            expSec,
		Permissions: ExternalSFUPermissions{
			Publish:   true,
			Subscribe: true,
			Data:      true,
		},
	}
	tok, err := signHS256JWT(claims, strings.TrimSpace(signingSecret))
	if err != nil {
		return "", 0, err
	}
	return tok, expSec * 1000, nil
}

// VerifyExternalSFUJWT verifies an External SFU HS256 JWT signature and time window.
func VerifyExternalSFUJWT(token, signingSecret string, nowSec int64) (ExternalSFUClaims, error) {
	var claims ExternalSFUClaims
	if err := verifyHS256JWT(token, strings.TrimSpace(signingSecret), &claims); err != nil {
		return ExternalSFUClaims{}, err
	}
	if nowSec > 0 {
		if claims.Nbf > 0 && nowSec < claims.Nbf-5 {
			return ExternalSFUClaims{}, errors.New("rtc: JWT not yet valid")
		}
		if claims.Exp > 0 && nowSec >= claims.Exp {
			return ExternalSFUClaims{}, errors.New("rtc: JWT expired")
		}
	}
	return claims, nil
}
