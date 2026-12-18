package rtc

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func (s *Service) isRelayEnabled(ctx context.Context, channelID string) (bool, error) {
	if s.gate != nil {
		pol, err := s.gate.EffectivePolicy(ctx)
		if err != nil {
			if errors.Is(err, license.ErrNotActivated) {
				return false, ErrNotActivated
			}
			return false, err
		}
		return pol.RelayEnabled, nil
	}

	reg, err := s.store.GetRegisteredChannel(ctx, channelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return reg.RelayEnabled, nil
}

func (s *Service) loadRuntimeConfig(ctx context.Context) RuntimeConfig {
	if s.runtimeCfg != nil {
		if cfg, err := s.runtimeCfg.Get(ctx); err == nil {
			return cfg
		}
	}
	return s.staticRuntimeDefaults()
}

func (s *Service) staticRuntimeDefaults() RuntimeConfig {
	stun := []string{}
	if len(s.cfg.STUNServers) > 0 {
		stun = append([]string(nil), s.cfg.STUNServers...)
	}
	ttlSec := int(s.cfg.TURNCredentialTTL.Seconds())
	if ttlSec <= 0 {
		ttlSec = defaultTURNCredTTLSec
	}
	return RuntimeConfig{
		Provider:             ProviderBuiltinPion,
		STUNServers:          stun,
		TURNURLs:             append([]string(nil), s.cfg.TURNURLs...),
		TURNSharedSecret:     s.cfg.TURNSharedSecret,
		TURNCredentialTTLSec: ttlSec,
		NAT1To1IPs:           append([]string(nil), s.cfg.NAT1To1IPs...),
		DERPServers:          []DERPServerConfig{},
	}
}

func generateTurnServerForConfig(nowMs int64, turnURLs []string, secret string, ttlSec int, userID string) (protocol.IceServerDto, int64) {
	nowSec := nowMs / 1000
	if ttlSec <= 0 {
		ttlSec = defaultTURNCredTTLSec
	}
	expirySec := nowSec + int64(ttlSec)
	username := fmt.Sprintf("%d:%s", expirySec, userID)
	mac := hmac.New(sha1.New, []byte(secret))
	_, _ = mac.Write([]byte(username))
	credential := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	urls := append([]string(nil), turnURLs...)
	return protocol.IceServerDto{
		Urls:       urls,
		Username:   &username,
		Credential: &credential,
	}, expirySec * 1000
}

func (s *Service) buildICEServers(ctx context.Context, channelID, userID string, includeTurnBestEffort bool) []protocol.IceServerDto {
	rtCfg := s.loadRuntimeConfig(ctx)
	return s.buildICEServersFromRuntime(ctx, rtCfg, channelID, userID, includeTurnBestEffort)
}

func (s *Service) buildICEServersFromRuntime(ctx context.Context, rtCfg RuntimeConfig, channelID, userID string, includeTurnBestEffort bool) []protocol.IceServerDto {
	servers := make([]protocol.IceServerDto, 0, 2)
	if len(rtCfg.STUNServers) > 0 {
		servers = append(servers, protocol.IceServerDto{
			Urls: append([]string(nil), rtCfg.STUNServers...),
		})
	}
	if includeTurnBestEffort && len(rtCfg.TURNURLs) > 0 && strings.TrimSpace(rtCfg.TURNSharedSecret) != "" {
		if enabled, err := s.isRelayEnabled(ctx, channelID); err == nil && enabled {
			turnSrv, _ := generateTurnServerForConfig(s.clock(), rtCfg.TURNURLs, rtCfg.TURNSharedSecret, rtCfg.TURNCredentialTTLSec, userID)
			servers = append(servers, turnSrv)
		}
	}
	return servers
}

// GetTurnCredentials resolves channel TURN entitlement and mints time-limited
// HMAC-SHA1 TURN REST credentials (coturn use-auth-secret format) using hot-reloaded config.
func (s *Service) GetTurnCredentials(ctx context.Context, channelID, userID string) (protocol.TurnCredentialsResponse, error) {
	ext, err := s.GetTurnCredentialsExtended(ctx, channelID, userID)
	if err != nil {
		return protocol.TurnCredentialsResponse{}, err
	}
	return ext.TurnCredentialsResponse, nil
}

// GetTurnCredentialsExtended resolves channel TURN entitlement and returns dynamic
// ICE/STUN/TURN credentials plus hot-reloaded provider, DERP, and NAT metadata.
func (s *Service) GetTurnCredentialsExtended(ctx context.Context, channelID, userID string) (TurnCredentialsExtendedResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	if cid == "" {
		return TurnCredentialsExtendedResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id is required", nil)
	}
	if uid == "" {
		return TurnCredentialsExtendedResponse{}, ErrUnauthorized
	}

	relayEnabled, err := s.isRelayEnabled(ctx, cid)
	if err != nil {
		return TurnCredentialsExtendedResponse{}, err
	}
	if !relayEnabled {
		return TurnCredentialsExtendedResponse{}, ErrTurnNotEntitled
	}

	rtCfg := s.loadRuntimeConfig(ctx)
	if len(rtCfg.TURNURLs) == 0 || strings.TrimSpace(rtCfg.TURNSharedSecret) == "" {
		return TurnCredentialsExtendedResponse{}, ErrTurnNotConfigured
	}

	servers := make([]protocol.IceServerDto, 0, 2)
	if len(rtCfg.STUNServers) > 0 {
		servers = append(servers, protocol.IceServerDto{
			Urls: append([]string(nil), rtCfg.STUNServers...),
		})
	}
	turnSrv, expiresAtMs := generateTurnServerForConfig(s.clock(), rtCfg.TURNURLs, rtCfg.TURNSharedSecret, rtCfg.TURNCredentialTTLSec, uid)
	servers = append(servers, turnSrv)

	return TurnCredentialsExtendedResponse{
		TurnCredentialsResponse: protocol.TurnCredentialsResponse{
			ICEServers: servers,
			ExpiresAt:  expiresAtMs,
		},
		Provider:    rtCfg.Provider,
		DERPServers: nonNilDERPs(rtCfg.DERPServers),
		NAT1To1IPs:  nonNilStrings(rtCfg.NAT1To1IPs),
	}, nil
}
