package rtc

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/store"
)

const (
	kvKeyRTCMasterKey     = "rtc_master_key_v1"
	kvKeyRTCRuntimeConfig = "rtc_runtime_config_v1"

	defaultSTUNServer         = "stun:stun.l.google.com:19302"
	defaultTURNCredTTLSec     = 3600
	defaultLiveKitTokenTTLSec = 7200
	defaultExtSFUTokenTTLSec  = 7200
	defaultLLMModel           = "gpt-4o-mini"
	defaultLLMTimeoutSec      = 45
	defaultSTTModel           = "whisper-1"
	defaultSTTTimeoutSec      = 45
	defaultSTTMaxAudioMB      = 25
)

// ProviderKind selects the active RTC media backend.
type ProviderKind string

const (
	ProviderBuiltinPion ProviderKind = "builtin_pion"
	ProviderLiveKit     ProviderKind = "livekit"
	ProviderExternalSFU ProviderKind = "external_sfu"
)

func (p ProviderKind) Valid() bool {
	switch p {
	case ProviderBuiltinPion, ProviderLiveKit, ProviderExternalSFU:
		return true
	default:
		return false
	}
}

// DERPServerConfig describes an optional Tailscale/Headscale-style DERP relay node.
type DERPServerConfig struct {
	RegionID   int    `json:"region_id"`
	RegionCode string `json:"region_code"`
	RegionName string `json:"region_name"`
	HostName   string `json:"host_name"`
	Port       int    `json:"port,omitempty"`
	STUNPort   int    `json:"stun_port,omitempty"`
	URL        string `json:"url,omitempty"`
}

// AINotesConfig holds runtime-configurable AI Meeting Notes LLM, Office Bridge, and STT parameters.
type AINotesConfig struct {
	Enabled             bool   `json:"enabled"`
	LLMBaseURL          string `json:"llm_base_url,omitempty"`
	LLMAPIKey           string `json:"llm_api_key,omitempty"`
	LLMModel            string `json:"llm_model,omitempty"`
	LLMTimeoutSeconds   int    `json:"llm_timeout_seconds"`
	OfficeBridgeEnabled bool   `json:"office_bridge_enabled"`
	OfficeCompanionID   string `json:"office_companion_id,omitempty"`
	STTBaseURL          string `json:"stt_base_url,omitempty"`
	STTAPIKey           string `json:"stt_api_key,omitempty"`
	STTModel            string `json:"stt_model,omitempty"`
	STTTimeoutSeconds   int    `json:"stt_timeout_seconds"`
	STTMaxAudioMB       int    `json:"stt_max_audio_mb"`
}

// RuntimeConfig is the decrypted in-memory representation of the dynamic RTC + Relay + AI Notes configuration.
type RuntimeConfig struct {
	Provider ProviderKind `json:"provider"`

	// Builtin Pion / Relay (STUN + coturn + NAT + DERP)
	STUNServers          []string           `json:"stun_servers"`
	TURNURLs             []string           `json:"turn_urls"`
	TURNSharedSecret     string             `json:"turn_shared_secret,omitempty"`
	TURNCredentialTTLSec int                `json:"turn_credential_ttl_seconds"`
	NAT1To1IPs           []string           `json:"nat_1to1_ips"`
	DERPServers          []DERPServerConfig `json:"derp_servers"`

	// Heavy Pluggable: LiveKit
	LiveKitURL         string `json:"livekit_url,omitempty"`
	LiveKitAPIKey      string `json:"livekit_api_key,omitempty"`
	LiveKitAPISecret   string `json:"livekit_api_secret,omitempty"`
	LiveKitTokenTTLSec int    `json:"livekit_token_ttl_seconds"`

	// Heavy Pluggable: External SFU
	ExternalSFUURL           string `json:"external_sfu_url,omitempty"`
	ExternalSFUAPIKey        string `json:"external_sfu_api_key,omitempty"`
	ExternalSFUSigningSecret string `json:"external_sfu_signing_secret,omitempty"`
	ExternalSFUTokenTTLSec   int    `json:"external_sfu_token_ttl_seconds"`

	// AI Meeting Notes
	AINotes AINotesConfig `json:"ai_notes"`

	UpdatedAt int64 `json:"updated_at"`
}

// AdminAINotesConfigResponse is the secret-redacted AI Notes view returned by /api/v1/admin/rtc.
type AdminAINotesConfigResponse struct {
	Enabled             bool   `json:"enabled"`
	LLMBaseURL          string `json:"llm_base_url"`
	LLMAPIKey           string `json:"llm_api_key"`
	HasLLMAPIKey        bool   `json:"has_llm_api_key"`
	LLMAPIKeyMasked     string `json:"llm_api_key_masked"`
	LLMModel            string `json:"llm_model"`
	LLMTimeoutSeconds   int    `json:"llm_timeout_seconds"`
	OfficeBridgeEnabled bool   `json:"office_bridge_enabled"`
	OfficeCompanionID   string `json:"office_companion_id"`
	STTBaseURL          string `json:"stt_base_url"`
	STTAPIKey           string `json:"stt_api_key"`
	HasSTTAPIKey        bool   `json:"has_stt_api_key"`
	STTAPIKeyMasked     string `json:"stt_api_key_masked"`
	STTModel            string `json:"stt_model"`
	STTTimeoutSeconds   int    `json:"stt_timeout_seconds"`
	STTMaxAudioMB       int    `json:"stt_max_audio_mb"`
}

// AdminRTCConfigResponse is the secret-redacted response for GET/PUT /api/v1/admin/rtc.
type AdminRTCConfigResponse struct {
	Provider                      ProviderKind               `json:"provider"`
	STUNServers                   []string                   `json:"stun_servers"`
	TURNURLs                      []string                   `json:"turn_urls"`
	TURNSharedSecret              string                     `json:"turn_shared_secret"`
	HasTURNSharedSecret           bool                       `json:"has_turn_shared_secret"`
	TURNSharedSecretMasked        string                     `json:"turn_shared_secret_masked"`
	TURNCredentialTTLSec          int                        `json:"turn_credential_ttl_seconds"`
	NAT1To1IPs                    []string                   `json:"nat_1to1_ips"`
	DERPServers                   []DERPServerConfig         `json:"derp_servers"`
	LiveKitURL                    string                     `json:"livekit_url"`
	LiveKitAPIKey                 string                     `json:"livekit_api_key"`
	LiveKitAPISecret              string                     `json:"livekit_api_secret"`
	HasLiveKitAPISecret           bool                       `json:"has_livekit_api_secret"`
	LiveKitAPISecretMasked        string                     `json:"livekit_api_secret_masked"`
	LiveKitTokenTTLSec            int                        `json:"livekit_token_ttl_seconds"`
	ExternalSFUURL                string                     `json:"external_sfu_url"`
	ExternalSFUAPIKey             string                     `json:"external_sfu_api_key"`
	ExternalSFUSigningSecret      string                     `json:"external_sfu_signing_secret"`
	HasExternalSFUSigningSecret   bool                       `json:"has_external_sfu_signing_secret"`
	ExternalSFUSigningSecretMask  string                     `json:"external_sfu_signing_secret_masked"`
	ExternalSFUTokenTTLSec        int                        `json:"external_sfu_token_ttl_seconds"`
	AINotes                       AdminAINotesConfigResponse `json:"ai_notes"`
	UpdatedAt                     int64                      `json:"updated_at"`
}

// AdminRTCUpdateRequest is the payload accepted by PUT /api/v1/admin/rtc.
// Any omitted or blank secret field preserves the existing stored secret unless named in ClearSecrets.
type AdminRTCUpdateRequest struct {
	Provider                 *ProviderKind       `json:"provider,omitempty"`
	STUNServers              *[]string           `json:"stun_servers,omitempty"`
	TURNURLs                 *[]string           `json:"turn_urls,omitempty"`
	TURNSharedSecret         *string             `json:"turn_shared_secret,omitempty"`
	TURNCredentialTTLSec     *int                `json:"turn_credential_ttl_seconds,omitempty"`
	NAT1To1IPs               *[]string           `json:"nat_1to1_ips,omitempty"`
	DERPServers              *[]DERPServerConfig `json:"derp_servers,omitempty"`
	LiveKitURL               *string             `json:"livekit_url,omitempty"`
	LiveKitAPIKey            *string             `json:"livekit_api_key,omitempty"`
	LiveKitAPISecret         *string             `json:"livekit_api_secret,omitempty"`
	LiveKitTokenTTLSec       *int                `json:"livekit_token_ttl_seconds,omitempty"`
	ExternalSFUURL           *string             `json:"external_sfu_url,omitempty"`
	ExternalSFUAPIKey        *string             `json:"external_sfu_api_key,omitempty"`
	ExternalSFUSigningSecret *string             `json:"external_sfu_signing_secret,omitempty"`
	ExternalSFUTokenTTLSec   *int                `json:"external_sfu_token_ttl_seconds,omitempty"`
	AINotes                  *AdminAINotesPatch  `json:"ai_notes,omitempty"`
	ClearSecrets             []string            `json:"clear_secrets,omitempty"`
}

type AdminAINotesPatch struct {
	Enabled             *bool   `json:"enabled,omitempty"`
	LLMBaseURL          *string `json:"llm_base_url,omitempty"`
	LLMAPIKey           *string `json:"llm_api_key,omitempty"`
	LLMModel            *string `json:"llm_model,omitempty"`
	LLMTimeoutSeconds   *int    `json:"llm_timeout_seconds,omitempty"`
	OfficeBridgeEnabled *bool   `json:"office_bridge_enabled,omitempty"`
	OfficeCompanionID   *string `json:"office_companion_id,omitempty"`
	STTBaseURL          *string `json:"stt_base_url,omitempty"`
	STTAPIKey           *string `json:"stt_api_key,omitempty"`
	STTModel            *string `json:"stt_model,omitempty"`
	STTTimeoutSeconds   *int    `json:"stt_timeout_seconds,omitempty"`
	STTMaxAudioMB       *int    `json:"stt_max_audio_mb,omitempty"`
}

type AdminRTCTestRequest struct {
	Target string                 `json:"target,omitempty"` // all | provider | livekit | external_sfu | turn | llm | stt
	Config *AdminRTCUpdateRequest `json:"config,omitempty"`
}

type AdminRTCTestCheck struct {
	Target    string `json:"target"`
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Message   string `json:"message"`
	Error     string `json:"error,omitempty"`
}

type AdminRTCTestResponse struct {
	OK       bool                `json:"ok"`
	Provider ProviderKind        `json:"provider"`
	Checks   []AdminRTCTestCheck `json:"checks"`
}

type PublicAINotesInfo struct {
	Enabled             bool   `json:"enabled"`
	LLMConfigured       bool   `json:"llm_configured"`
	STTConfigured       bool   `json:"stt_configured"`
	OfficeBridgeEnabled bool   `json:"office_bridge_enabled"`
	ActiveTier          string `json:"active_tier"` // llm | office_bridge | offline_extractor
}

// PublicRTCConfigResponse is returned by GET /api/v1/rtc/config (safe non-secret member view).
type PublicRTCConfigResponse struct {
	Provider       ProviderKind       `json:"provider"`
	Endpoint       string             `json:"endpoint,omitempty"`
	STUNServers    []string           `json:"stun_servers"`
	TurnConfigured bool               `json:"turn_configured"`
	DERPServers    []DERPServerConfig `json:"derp_servers"`
	AINotes        PublicAINotesInfo  `json:"ai_notes"`
}

// persistedRuntimeConfig is the encrypted-at-rest envelope written into instance_kv.
type persistedRuntimeConfig struct {
	Provider                    ProviderKind       `json:"provider"`
	STUNServers                 []string           `json:"stun_servers,omitempty"`
	TURNURLs                    []string           `json:"turn_urls,omitempty"`
	TURNSharedSecretEnc         string             `json:"turn_shared_secret_enc,omitempty"`
	TURNCredentialTTLSec        int                `json:"turn_credential_ttl_seconds,omitempty"`
	NAT1To1IPs                  []string           `json:"nat_1to1_ips,omitempty"`
	DERPServers                 []DERPServerConfig `json:"derp_servers,omitempty"`
	LiveKitURL                  string             `json:"livekit_url,omitempty"`
	LiveKitAPIKey               string             `json:"livekit_api_key,omitempty"`
	LiveKitAPISecretEnc         string             `json:"livekit_api_secret_enc,omitempty"`
	LiveKitTokenTTLSec          int                `json:"livekit_token_ttl_seconds,omitempty"`
	ExternalSFUURL              string             `json:"external_sfu_url,omitempty"`
	ExternalSFUAPIKey           string             `json:"external_sfu_api_key,omitempty"`
	ExternalSFUSigningSecretEnc string             `json:"external_sfu_signing_secret_enc,omitempty"`
	ExternalSFUTokenTTLSec      int                `json:"external_sfu_token_ttl_seconds,omitempty"`
	AINotes                     persistedAINotes   `json:"ai_notes"`
	UpdatedAt                   int64              `json:"updated_at"`
}

type persistedAINotes struct {
	Enabled             bool   `json:"enabled"`
	LLMBaseURL          string `json:"llm_base_url,omitempty"`
	LLMAPIKeyEnc        string `json:"llm_api_key_enc,omitempty"`
	LLMModel            string `json:"llm_model,omitempty"`
	LLMTimeoutSeconds   int    `json:"llm_timeout_seconds,omitempty"`
	OfficeBridgeEnabled bool   `json:"office_bridge_enabled"`
	OfficeCompanionID   string `json:"office_companion_id,omitempty"`
	STTBaseURL          string `json:"stt_base_url,omitempty"`
	STTAPIKeyEnc        string `json:"stt_api_key_enc,omitempty"`
	STTModel            string `json:"stt_model,omitempty"`
	STTTimeoutSeconds   int    `json:"stt_timeout_seconds,omitempty"`
	STTMaxAudioMB       int    `json:"stt_max_audio_mb,omitempty"`
}

// RuntimeConfigManager manages encrypted runtime RTC configuration in instance_kv
// with zero-restart hot reload and SSRF-safe connectivity checks.
type RuntimeConfigManager struct {
	store                 store.InstanceStateStore
	defaults              RuntimeConfig
	clock                 func() int64
	allowLoopbackForTests bool
	httpClient            *http.Client

	keyMu  sync.Mutex
	aesKey []byte

	cacheMu  sync.RWMutex
	cacheRaw string
	cacheCfg RuntimeConfig
	hasCache bool
}

// RuntimeConfigManagerOptions configures a RuntimeConfigManager.
type RuntimeConfigManagerOptions struct {
	Store                 store.InstanceStateStore
	Defaults              RuntimeConfig
	Clock                 func() int64
	EncryptionKey         []byte // optional 32-byte key override
	AllowLoopbackForTests bool   // test-only override for httptest loopback mocks; NEVER set from HTTP
	HTTPClient            *http.Client
}

func NewRuntimeConfigManager(opts RuntimeConfigManagerOptions) *RuntimeConfigManager {
	clk := opts.Clock
	if clk == nil {
		clk = func() int64 { return time.Now().UnixMilli() }
	}
	mgr := &RuntimeConfigManager{
		store:                 opts.Store,
		defaults:              normalizeRuntimeConfigDefaults(opts.Defaults),
		clock:                 clk,
		allowLoopbackForTests: opts.AllowLoopbackForTests,
		httpClient:            opts.HTTPClient,
	}
	if len(opts.EncryptionKey) == 32 {
		sum := sha256.Sum256(append(append([]byte(nil), opts.EncryptionKey...), []byte(":rtc:aes256gcm:v1")...))
		mgr.aesKey = sum[:]
	}
	return mgr
}

func defaultRuntimeConfig() RuntimeConfig {
	return RuntimeConfig{
		Provider:               ProviderBuiltinPion,
		STUNServers:            []string{defaultSTUNServer},
		TURNURLs:               []string{},
		TURNCredentialTTLSec:   defaultTURNCredTTLSec,
		NAT1To1IPs:             []string{},
		DERPServers:            []DERPServerConfig{},
		LiveKitTokenTTLSec:     defaultLiveKitTokenTTLSec,
		ExternalSFUTokenTTLSec: defaultExtSFUTokenTTLSec,
		AINotes: AINotesConfig{
			Enabled:             true,
			LLMModel:            defaultLLMModel,
			LLMTimeoutSeconds:   defaultLLMTimeoutSec,
			OfficeBridgeEnabled: true,
			STTModel:            defaultSTTModel,
			STTTimeoutSeconds:   defaultSTTTimeoutSec,
			STTMaxAudioMB:       defaultSTTMaxAudioMB,
		},
	}
}

func normalizeRuntimeConfigDefaults(in RuntimeConfig) RuntimeConfig {
	out := defaultRuntimeConfig()
	if in.Provider.Valid() {
		out.Provider = in.Provider
	}
	if in.STUNServers != nil {
		out.STUNServers = cleanStringSlice(in.STUNServers)
	}
	if len(in.TURNURLs) > 0 {
		out.TURNURLs = cleanStringSlice(in.TURNURLs)
	}
	if strings.TrimSpace(in.TURNSharedSecret) != "" {
		out.TURNSharedSecret = strings.TrimSpace(in.TURNSharedSecret)
	}
	if in.TURNCredentialTTLSec > 0 {
		out.TURNCredentialTTLSec = in.TURNCredentialTTLSec
	}
	if len(in.NAT1To1IPs) > 0 {
		out.NAT1To1IPs = cleanStringSlice(in.NAT1To1IPs)
	}
	if len(in.DERPServers) > 0 {
		out.DERPServers = append([]DERPServerConfig(nil), in.DERPServers...)
	}
	if strings.TrimSpace(in.LiveKitURL) != "" {
		out.LiveKitURL = strings.TrimSpace(in.LiveKitURL)
	}
	if strings.TrimSpace(in.LiveKitAPIKey) != "" {
		out.LiveKitAPIKey = strings.TrimSpace(in.LiveKitAPIKey)
	}
	if strings.TrimSpace(in.LiveKitAPISecret) != "" {
		out.LiveKitAPISecret = strings.TrimSpace(in.LiveKitAPISecret)
	}
	if in.LiveKitTokenTTLSec > 0 {
		out.LiveKitTokenTTLSec = in.LiveKitTokenTTLSec
	}
	if strings.TrimSpace(in.ExternalSFUURL) != "" {
		out.ExternalSFUURL = strings.TrimSpace(in.ExternalSFUURL)
	}
	if strings.TrimSpace(in.ExternalSFUAPIKey) != "" {
		out.ExternalSFUAPIKey = strings.TrimSpace(in.ExternalSFUAPIKey)
	}
	if strings.TrimSpace(in.ExternalSFUSigningSecret) != "" {
		out.ExternalSFUSigningSecret = strings.TrimSpace(in.ExternalSFUSigningSecret)
	}
	if in.ExternalSFUTokenTTLSec > 0 {
		out.ExternalSFUTokenTTLSec = in.ExternalSFUTokenTTLSec
	}
	if strings.TrimSpace(in.AINotes.LLMBaseURL) != "" {
		out.AINotes.LLMBaseURL = strings.TrimSpace(in.AINotes.LLMBaseURL)
	}
	if strings.TrimSpace(in.AINotes.LLMAPIKey) != "" {
		out.AINotes.LLMAPIKey = strings.TrimSpace(in.AINotes.LLMAPIKey)
	}
	if strings.TrimSpace(in.AINotes.LLMModel) != "" {
		out.AINotes.LLMModel = strings.TrimSpace(in.AINotes.LLMModel)
	}
	if in.AINotes.LLMTimeoutSeconds > 0 {
		out.AINotes.LLMTimeoutSeconds = in.AINotes.LLMTimeoutSeconds
	}
	if strings.TrimSpace(in.AINotes.STTBaseURL) != "" {
		out.AINotes.STTBaseURL = strings.TrimSpace(in.AINotes.STTBaseURL)
	}
	if strings.TrimSpace(in.AINotes.STTAPIKey) != "" {
		out.AINotes.STTAPIKey = strings.TrimSpace(in.AINotes.STTAPIKey)
	}
	if strings.TrimSpace(in.AINotes.STTModel) != "" {
		out.AINotes.STTModel = strings.TrimSpace(in.AINotes.STTModel)
	}
	if in.AINotes.STTTimeoutSeconds > 0 {
		out.AINotes.STTTimeoutSeconds = in.AINotes.STTTimeoutSeconds
	}
	if in.AINotes.STTMaxAudioMB > 0 {
		out.AINotes.STTMaxAudioMB = in.AINotes.STTMaxAudioMB
	}
	return out
}

func cloneRuntimeConfig(c RuntimeConfig) RuntimeConfig {
	out := c
	if c.STUNServers != nil {
		out.STUNServers = append([]string(nil), c.STUNServers...)
	} else {
		out.STUNServers = []string{}
	}
	if c.TURNURLs != nil {
		out.TURNURLs = append([]string(nil), c.TURNURLs...)
	} else {
		out.TURNURLs = []string{}
	}
	if c.NAT1To1IPs != nil {
		out.NAT1To1IPs = append([]string(nil), c.NAT1To1IPs...)
	} else {
		out.NAT1To1IPs = []string{}
	}
	if c.DERPServers != nil {
		out.DERPServers = append([]DERPServerConfig(nil), c.DERPServers...)
	} else {
		out.DERPServers = []DERPServerConfig{}
	}
	return out
}

// Get hot-loads the active RuntimeConfig from instance_kv (caching by raw JSON value).
func (m *RuntimeConfigManager) Get(ctx context.Context) (RuntimeConfig, error) {
	if m == nil {
		return defaultRuntimeConfig(), nil
	}
	if m.store == nil {
		return cloneRuntimeConfig(m.defaults), nil
	}
	raw, err := m.store.GetInstanceKV(ctx, kvKeyRTCRuntimeConfig)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return cloneRuntimeConfig(m.defaults), nil
		}
		return RuntimeConfig{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return cloneRuntimeConfig(m.defaults), nil
	}

	m.cacheMu.RLock()
	if m.hasCache && m.cacheRaw == raw {
		cfg := cloneRuntimeConfig(m.cacheCfg)
		m.cacheMu.RUnlock()
		return cfg, nil
	}
	m.cacheMu.RUnlock()

	var p persistedRuntimeConfig
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return RuntimeConfig{}, fmt.Errorf("rtc: decode persisted runtime config: %w", err)
	}
	cfg, err := m.unsealConfig(ctx, p)
	if err != nil {
		return RuntimeConfig{}, err
	}

	m.cacheMu.Lock()
	m.cacheRaw = raw
	m.cacheCfg = cloneRuntimeConfig(cfg)
	m.hasCache = true
	m.cacheMu.Unlock()

	return cloneRuntimeConfig(cfg), nil
}

// Update merges patch into the current RuntimeConfig (preserving stored secrets when blank),
// validates all URLs/fields (including SSRF checks), encrypts secrets, and persists to instance_kv.
func (m *RuntimeConfigManager) Update(ctx context.Context, req AdminRTCUpdateRequest) (RuntimeConfig, error) {
	cur, err := m.Get(ctx)
	if err != nil {
		return RuntimeConfig{}, err
	}
	next, err := m.applyPatch(cur, req)
	if err != nil {
		return RuntimeConfig{}, err
	}
	next.UpdatedAt = m.clock()

	if err := m.validateConfig(ctx, next); err != nil {
		return RuntimeConfig{}, err
	}

	p, err := m.sealConfig(ctx, next)
	if err != nil {
		return RuntimeConfig{}, err
	}
	rawBytes, err := json.Marshal(p)
	if err != nil {
		return RuntimeConfig{}, err
	}
	raw := string(rawBytes)
	if m.store != nil {
		if err := m.store.SetInstanceKV(ctx, kvKeyRTCRuntimeConfig, raw, next.UpdatedAt); err != nil {
			return RuntimeConfig{}, err
		}
	}

	m.cacheMu.Lock()
	m.cacheRaw = raw
	m.cacheCfg = cloneRuntimeConfig(next)
	m.hasCache = true
	m.cacheMu.Unlock()

	return cloneRuntimeConfig(next), nil
}

func (m *RuntimeConfigManager) applyPatch(cur RuntimeConfig, req AdminRTCUpdateRequest) (RuntimeConfig, error) {
	next := cloneRuntimeConfig(cur)

	clearSet := make(map[string]bool, len(req.ClearSecrets))
	for _, k := range req.ClearSecrets {
		clearSet[strings.ToLower(strings.TrimSpace(k))] = true
	}

	if req.Provider != nil {
		p := ProviderKind(strings.TrimSpace(string(*req.Provider)))
		if !p.Valid() {
			return RuntimeConfig{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "provider must be builtin_pion, livekit, or external_sfu", nil)
		}
		next.Provider = p
	}
	if req.STUNServers != nil {
		next.STUNServers = cleanStringSlice(*req.STUNServers)
	}
	if req.TURNURLs != nil {
		next.TURNURLs = cleanStringSlice(*req.TURNURLs)
	}
	if clearSet["turn_shared_secret"] {
		next.TURNSharedSecret = ""
	} else if req.TURNSharedSecret != nil && strings.TrimSpace(*req.TURNSharedSecret) != "" {
		next.TURNSharedSecret = strings.TrimSpace(*req.TURNSharedSecret)
	}
	if req.TURNCredentialTTLSec != nil {
		if *req.TURNCredentialTTLSec < 60 || *req.TURNCredentialTTLSec > 86400*7 {
			return RuntimeConfig{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "turn_credential_ttl_seconds must be between 60 and 604800", nil)
		}
		next.TURNCredentialTTLSec = *req.TURNCredentialTTLSec
	}
	if req.NAT1To1IPs != nil {
		next.NAT1To1IPs = cleanStringSlice(*req.NAT1To1IPs)
	}
	if req.DERPServers != nil {
		derps := make([]DERPServerConfig, 0, len(*req.DERPServers))
		for _, d := range *req.DERPServers {
			d.RegionCode = strings.TrimSpace(d.RegionCode)
			d.RegionName = strings.TrimSpace(d.RegionName)
			d.HostName = strings.TrimSpace(d.HostName)
			d.URL = strings.TrimSpace(d.URL)
			if d.HostName == "" && d.URL == "" {
				continue
			}
			derps = append(derps, d)
		}
		next.DERPServers = derps
	}

	if req.LiveKitURL != nil {
		next.LiveKitURL = strings.TrimSpace(*req.LiveKitURL)
	}
	if req.LiveKitAPIKey != nil {
		next.LiveKitAPIKey = strings.TrimSpace(*req.LiveKitAPIKey)
	}
	if clearSet["livekit_api_secret"] {
		next.LiveKitAPISecret = ""
	} else if req.LiveKitAPISecret != nil && strings.TrimSpace(*req.LiveKitAPISecret) != "" {
		next.LiveKitAPISecret = strings.TrimSpace(*req.LiveKitAPISecret)
	}
	if req.LiveKitTokenTTLSec != nil {
		if *req.LiveKitTokenTTLSec < 60 || *req.LiveKitTokenTTLSec > 86400*7 {
			return RuntimeConfig{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "livekit_token_ttl_seconds must be between 60 and 604800", nil)
		}
		next.LiveKitTokenTTLSec = *req.LiveKitTokenTTLSec
	}

	if req.ExternalSFUURL != nil {
		next.ExternalSFUURL = strings.TrimSpace(*req.ExternalSFUURL)
	}
	if req.ExternalSFUAPIKey != nil {
		next.ExternalSFUAPIKey = strings.TrimSpace(*req.ExternalSFUAPIKey)
	}
	if clearSet["external_sfu_signing_secret"] {
		next.ExternalSFUSigningSecret = ""
	} else if req.ExternalSFUSigningSecret != nil && strings.TrimSpace(*req.ExternalSFUSigningSecret) != "" {
		next.ExternalSFUSigningSecret = strings.TrimSpace(*req.ExternalSFUSigningSecret)
	}
	if req.ExternalSFUTokenTTLSec != nil {
		if *req.ExternalSFUTokenTTLSec < 60 || *req.ExternalSFUTokenTTLSec > 86400*7 {
			return RuntimeConfig{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "external_sfu_token_ttl_seconds must be between 60 and 604800", nil)
		}
		next.ExternalSFUTokenTTLSec = *req.ExternalSFUTokenTTLSec
	}

	if req.AINotes != nil {
		p := req.AINotes
		if p.Enabled != nil {
			next.AINotes.Enabled = *p.Enabled
		}
		if p.LLMBaseURL != nil {
			next.AINotes.LLMBaseURL = strings.TrimSpace(*p.LLMBaseURL)
		}
		if clearSet["llm_api_key"] || clearSet["ai_notes.llm_api_key"] {
			next.AINotes.LLMAPIKey = ""
		} else if p.LLMAPIKey != nil && strings.TrimSpace(*p.LLMAPIKey) != "" {
			next.AINotes.LLMAPIKey = strings.TrimSpace(*p.LLMAPIKey)
		}
		if p.LLMModel != nil {
			next.AINotes.LLMModel = strings.TrimSpace(*p.LLMModel)
		}
		if p.LLMTimeoutSeconds != nil {
			if *p.LLMTimeoutSeconds < 3 || *p.LLMTimeoutSeconds > 300 {
				return RuntimeConfig{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "llm_timeout_seconds must be between 3 and 300", nil)
			}
			next.AINotes.LLMTimeoutSeconds = *p.LLMTimeoutSeconds
		}
		if p.OfficeBridgeEnabled != nil {
			next.AINotes.OfficeBridgeEnabled = *p.OfficeBridgeEnabled
		}
		if p.OfficeCompanionID != nil {
			next.AINotes.OfficeCompanionID = strings.TrimSpace(*p.OfficeCompanionID)
		}
		if p.STTBaseURL != nil {
			next.AINotes.STTBaseURL = strings.TrimSpace(*p.STTBaseURL)
		}
		if clearSet["stt_api_key"] || clearSet["ai_notes.stt_api_key"] {
			next.AINotes.STTAPIKey = ""
		} else if p.STTAPIKey != nil && strings.TrimSpace(*p.STTAPIKey) != "" {
			next.AINotes.STTAPIKey = strings.TrimSpace(*p.STTAPIKey)
		}
		if p.STTModel != nil {
			next.AINotes.STTModel = strings.TrimSpace(*p.STTModel)
		}
		if p.STTTimeoutSeconds != nil {
			if *p.STTTimeoutSeconds < 3 || *p.STTTimeoutSeconds > 300 {
				return RuntimeConfig{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "stt_timeout_seconds must be between 3 and 300", nil)
			}
			next.AINotes.STTTimeoutSeconds = *p.STTTimeoutSeconds
		}
		if p.STTMaxAudioMB != nil {
			if *p.STTMaxAudioMB < 1 || *p.STTMaxAudioMB > 25 {
				return RuntimeConfig{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "stt_max_audio_mb must be between 1 and 25", nil)
			}
			next.AINotes.STTMaxAudioMB = *p.STTMaxAudioMB
		}
	} else {
		if clearSet["llm_api_key"] || clearSet["ai_notes.llm_api_key"] {
			next.AINotes.LLMAPIKey = ""
		}
		if clearSet["stt_api_key"] || clearSet["ai_notes.stt_api_key"] {
			next.AINotes.STTAPIKey = ""
		}
	}

	if next.TURNCredentialTTLSec <= 0 {
		next.TURNCredentialTTLSec = defaultTURNCredTTLSec
	}
	if next.LiveKitTokenTTLSec <= 0 {
		next.LiveKitTokenTTLSec = defaultLiveKitTokenTTLSec
	}
	if next.ExternalSFUTokenTTLSec <= 0 {
		next.ExternalSFUTokenTTLSec = defaultExtSFUTokenTTLSec
	}
	if next.AINotes.LLMTimeoutSeconds <= 0 {
		next.AINotes.LLMTimeoutSeconds = defaultLLMTimeoutSec
	}
	if next.AINotes.STTTimeoutSeconds <= 0 {
		next.AINotes.STTTimeoutSeconds = defaultSTTTimeoutSec
	}
	if next.AINotes.STTMaxAudioMB <= 0 {
		next.AINotes.STTMaxAudioMB = defaultSTTMaxAudioMB
	}
	if next.AINotes.LLMModel == "" {
		next.AINotes.LLMModel = defaultLLMModel
	}
	if next.AINotes.STTModel == "" {
		next.AINotes.STTModel = defaultSTTModel
	}
	return next, nil
}

func (m *RuntimeConfigManager) validateConfig(ctx context.Context, cfg RuntimeConfig) error {
	if !cfg.Provider.Valid() {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid RTC provider", nil)
	}
	for _, s := range cfg.STUNServers {
		ls := strings.ToLower(s)
		if !strings.HasPrefix(ls, "stun:") && !strings.HasPrefix(ls, "stuns:") {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, fmt.Sprintf("invalid STUN URL %q (must start with stun: or stuns:)", s), nil)
		}
	}
	for _, u := range cfg.TURNURLs {
		lu := strings.ToLower(u)
		if !strings.HasPrefix(lu, "turn:") && !strings.HasPrefix(lu, "turns:") {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, fmt.Sprintf("invalid TURN URL %q (must start with turn: or turns:)", u), nil)
		}
	}
	for _, ipStr := range cfg.NAT1To1IPs {
		if net.ParseIP(ipStr) == nil {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, fmt.Sprintf("invalid nat_1to1_ip %q", ipStr), nil)
		}
	}
	for _, d := range cfg.DERPServers {
		if d.URL != "" {
			if err := ValidateExternalURL(ctx, d.URL, []string{"http", "https"}, m.allowLoopbackForTests); err != nil {
				return err
			}
		}
	}
	if cfg.LiveKitURL != "" {
		if err := ValidateExternalURL(ctx, cfg.LiveKitURL, []string{"http", "https", "ws", "wss"}, m.allowLoopbackForTests); err != nil {
			return err
		}
	}
	if cfg.ExternalSFUURL != "" {
		if err := ValidateExternalURL(ctx, cfg.ExternalSFUURL, []string{"http", "https", "ws", "wss"}, m.allowLoopbackForTests); err != nil {
			return err
		}
	}
	if cfg.AINotes.LLMBaseURL != "" {
		if err := ValidateExternalURL(ctx, cfg.AINotes.LLMBaseURL, []string{"http", "https"}, m.allowLoopbackForTests); err != nil {
			return err
		}
	}
	if cfg.AINotes.STTBaseURL != "" {
		if err := ValidateExternalURL(ctx, cfg.AINotes.STTBaseURL, []string{"http", "https"}, m.allowLoopbackForTests); err != nil {
			return err
		}
	}
	if cfg.Provider == ProviderLiveKit {
		if cfg.LiveKitURL == "" || cfg.LiveKitAPIKey == "" || cfg.LiveKitAPISecret == "" {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "livekit provider requires livekit_url, livekit_api_key, and livekit_api_secret", nil)
		}
	}
	if cfg.Provider == ProviderExternalSFU {
		if cfg.ExternalSFUURL == "" || cfg.ExternalSFUSigningSecret == "" {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "external_sfu provider requires external_sfu_url and external_sfu_signing_secret", nil)
		}
	}
	return nil
}

// Redact converts a decrypted RuntimeConfig into the secret-safe AdminRTCConfigResponse.
func (cfg RuntimeConfig) Redact() AdminRTCConfigResponse {
	return AdminRTCConfigResponse{
		Provider:                     cfg.Provider,
		STUNServers:                  nonNilStrings(cfg.STUNServers),
		TURNURLs:                     nonNilStrings(cfg.TURNURLs),
		TURNSharedSecret:             "",
		HasTURNSharedSecret:          cfg.TURNSharedSecret != "",
		TURNSharedSecretMasked:       maskSecret(cfg.TURNSharedSecret),
		TURNCredentialTTLSec:         cfg.TURNCredentialTTLSec,
		NAT1To1IPs:                   nonNilStrings(cfg.NAT1To1IPs),
		DERPServers:                  nonNilDERPs(cfg.DERPServers),
		LiveKitURL:                   cfg.LiveKitURL,
		LiveKitAPIKey:                cfg.LiveKitAPIKey,
		LiveKitAPISecret:             "",
		HasLiveKitAPISecret:          cfg.LiveKitAPISecret != "",
		LiveKitAPISecretMasked:       maskSecret(cfg.LiveKitAPISecret),
		LiveKitTokenTTLSec:           cfg.LiveKitTokenTTLSec,
		ExternalSFUURL:               cfg.ExternalSFUURL,
		ExternalSFUAPIKey:            cfg.ExternalSFUAPIKey,
		ExternalSFUSigningSecret:     "",
		HasExternalSFUSigningSecret:  cfg.ExternalSFUSigningSecret != "",
		ExternalSFUSigningSecretMask: maskSecret(cfg.ExternalSFUSigningSecret),
		ExternalSFUTokenTTLSec:       cfg.ExternalSFUTokenTTLSec,
		AINotes: AdminAINotesConfigResponse{
			Enabled:             cfg.AINotes.Enabled,
			LLMBaseURL:          cfg.AINotes.LLMBaseURL,
			LLMAPIKey:           "",
			HasLLMAPIKey:        cfg.AINotes.LLMAPIKey != "",
			LLMAPIKeyMasked:     maskSecret(cfg.AINotes.LLMAPIKey),
			LLMModel:            cfg.AINotes.LLMModel,
			LLMTimeoutSeconds:   cfg.AINotes.LLMTimeoutSeconds,
			OfficeBridgeEnabled: cfg.AINotes.OfficeBridgeEnabled,
			OfficeCompanionID:   cfg.AINotes.OfficeCompanionID,
			STTBaseURL:          cfg.AINotes.STTBaseURL,
			STTAPIKey:           "",
			HasSTTAPIKey:        cfg.AINotes.STTAPIKey != "",
			STTAPIKeyMasked:     maskSecret(cfg.AINotes.STTAPIKey),
			STTModel:            cfg.AINotes.STTModel,
			STTTimeoutSeconds:   cfg.AINotes.STTTimeoutSeconds,
			STTMaxAudioMB:       cfg.AINotes.STTMaxAudioMB,
		},
		UpdatedAt: cfg.UpdatedAt,
	}
}

// PublicView produces the non-secret client configuration summary.
func (cfg RuntimeConfig) PublicView(officeOnline bool) PublicRTCConfigResponse {
	endpoint := ""
	switch cfg.Provider {
	case ProviderLiveKit:
		endpoint = cfg.LiveKitURL
	case ProviderExternalSFU:
		endpoint = cfg.ExternalSFUURL
	}
	llmConfigured := strings.TrimSpace(cfg.AINotes.LLMBaseURL) != ""
	sttConfigured := strings.TrimSpace(cfg.AINotes.STTBaseURL) != ""
	tier := "offline_extractor"
	if llmConfigured {
		tier = "llm"
	} else if cfg.AINotes.OfficeBridgeEnabled && officeOnline {
		tier = "office_bridge"
	}
	return PublicRTCConfigResponse{
		Provider:       cfg.Provider,
		Endpoint:       endpoint,
		STUNServers:    nonNilStrings(cfg.STUNServers),
		TurnConfigured: len(cfg.TURNURLs) > 0 && strings.TrimSpace(cfg.TURNSharedSecret) != "",
		DERPServers:    nonNilDERPs(cfg.DERPServers),
		AINotes: PublicAINotesInfo{
			Enabled:             cfg.AINotes.Enabled,
			LLMConfigured:       llmConfigured,
			STTConfigured:       sttConfigured,
			OfficeBridgeEnabled: cfg.AINotes.OfficeBridgeEnabled,
			ActiveTier:          tier,
		},
	}
}

// TestConfig validates SSRF safety and tests connectivity for the requested target(s).
func (m *RuntimeConfigManager) TestConfig(ctx context.Context, req AdminRTCTestRequest) (AdminRTCTestResponse, error) {
	cur, err := m.Get(ctx)
	if err != nil {
		return AdminRTCTestResponse{}, err
	}
	candidate := cur
	if req.Config != nil {
		candidate, err = m.applyPatch(cur, *req.Config)
		if err != nil {
			return AdminRTCTestResponse{}, err
		}
	}

	target := strings.ToLower(strings.TrimSpace(req.Target))
	if target == "" {
		target = "all"
	}

	var checks []AdminRTCTestCheck
	runTarget := func(name string) bool {
		if target == "all" {
			return true
		}
		if target == "provider" {
			return name == string(candidate.Provider)
		}
		return target == name
	}

	if runTarget("builtin_pion") && (target == "builtin_pion" || (target == "provider" && candidate.Provider == ProviderBuiltinPion) || (target == "all" && candidate.Provider == ProviderBuiltinPion)) {
		checks = append(checks, AdminRTCTestCheck{
			Target:  "builtin_pion",
			OK:      true,
			Message: fmt.Sprintf("Builtin Pion SFU ready (STUN=%d, TURN=%d, DERP=%d)", len(candidate.STUNServers), len(candidate.TURNURLs), len(candidate.DERPServers)),
		})
	}
	if runTarget("livekit") && (target == "livekit" || target == "provider" || candidate.Provider == ProviderLiveKit || candidate.LiveKitURL != "") {
		checks = append(checks, m.testLiveKit(ctx, candidate))
	}
	if runTarget("external_sfu") && (target == "external_sfu" || target == "provider" || candidate.Provider == ProviderExternalSFU || candidate.ExternalSFUURL != "") {
		checks = append(checks, m.testExternalSFU(ctx, candidate))
	}
	if runTarget("turn") && (target == "turn" || len(candidate.TURNURLs) > 0) {
		checks = append(checks, m.testTURN(candidate))
	}
	if runTarget("llm") && (target == "llm" || candidate.AINotes.LLMBaseURL != "") {
		checks = append(checks, m.testOpenAIEndpoint(ctx, "llm", candidate.AINotes.LLMBaseURL, candidate.AINotes.LLMAPIKey, candidate.AINotes.LLMTimeoutSeconds))
	}
	if runTarget("stt") && (target == "stt" || candidate.AINotes.STTBaseURL != "") {
		checks = append(checks, m.testOpenAIEndpoint(ctx, "stt", candidate.AINotes.STTBaseURL, candidate.AINotes.STTAPIKey, candidate.AINotes.STTTimeoutSeconds))
	}

	if len(checks) == 0 {
		checks = append(checks, AdminRTCTestCheck{
			Target:  string(candidate.Provider),
			OK:      true,
			Message: "Configuration valid",
		})
	}

	allOK := true
	for _, c := range checks {
		if !c.OK {
			allOK = false
			break
		}
	}
	return AdminRTCTestResponse{
		OK:       allOK,
		Provider: candidate.Provider,
		Checks:   checks,
	}, nil
}

func (m *RuntimeConfigManager) testLiveKit(ctx context.Context, cfg RuntimeConfig) AdminRTCTestCheck {
	start := time.Now()
	if cfg.LiveKitURL == "" {
		return AdminRTCTestCheck{Target: "livekit", OK: false, Error: "livekit_url is required"}
	}
	if cfg.LiveKitAPIKey == "" || cfg.LiveKitAPISecret == "" {
		return AdminRTCTestCheck{Target: "livekit", OK: false, Error: "livekit_api_key and livekit_api_secret are required"}
	}
	if err := ValidateExternalURL(ctx, cfg.LiveKitURL, []string{"http", "https", "ws", "wss"}, m.allowLoopbackForTests); err != nil {
		return AdminRTCTestCheck{Target: "livekit", OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	// Verify JWT signing works cleanly
	if _, _, err := MintLiveKitJWT(cfg.LiveKitAPIKey, cfg.LiveKitAPISecret, "healthcheck", "admin_probe", "Admin Probe", m.clock()/1000, 60); err != nil {
		return AdminRTCTestCheck{Target: "livekit", OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	httpURL := wsToHTTPURL(cfg.LiveKitURL)
	status, err := m.probeHTTP(ctx, httpURL, "", 8*time.Second)
	if err != nil {
		return AdminRTCTestCheck{Target: "livekit", OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	return AdminRTCTestCheck{
		Target:    "livekit",
		OK:        status > 0 && status < 500,
		LatencyMs: time.Since(start).Milliseconds(),
		Message:   fmt.Sprintf("LiveKit endpoint reachable (HTTP %d) & HS256 JWT signing verified", status),
	}
}

func (m *RuntimeConfigManager) testExternalSFU(ctx context.Context, cfg RuntimeConfig) AdminRTCTestCheck {
	start := time.Now()
	if cfg.ExternalSFUURL == "" {
		return AdminRTCTestCheck{Target: "external_sfu", OK: false, Error: "external_sfu_url is required"}
	}
	if cfg.ExternalSFUSigningSecret == "" {
		return AdminRTCTestCheck{Target: "external_sfu", OK: false, Error: "external_sfu_signing_secret is required"}
	}
	if err := ValidateExternalURL(ctx, cfg.ExternalSFUURL, []string{"http", "https", "ws", "wss"}, m.allowLoopbackForTests); err != nil {
		return AdminRTCTestCheck{Target: "external_sfu", OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	if _, _, err := MintExternalSFUJWT(cfg.ExternalSFUAPIKey, cfg.ExternalSFUSigningSecret, "healthcheck", "chn_probe", "cnv_probe", "admin_probe", "Admin Probe", m.clock()/1000, 60); err != nil {
		return AdminRTCTestCheck{Target: "external_sfu", OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	httpURL := wsToHTTPURL(cfg.ExternalSFUURL)
	status, err := m.probeHTTP(ctx, httpURL, "", 8*time.Second)
	if err != nil {
		return AdminRTCTestCheck{Target: "external_sfu", OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	return AdminRTCTestCheck{
		Target:    "external_sfu",
		OK:        status > 0 && status < 500,
		LatencyMs: time.Since(start).Milliseconds(),
		Message:   fmt.Sprintf("External SFU endpoint reachable (HTTP %d) & token signing verified", status),
	}
}

func (m *RuntimeConfigManager) testTURN(cfg RuntimeConfig) AdminRTCTestCheck {
	start := time.Now()
	if len(cfg.TURNURLs) == 0 {
		return AdminRTCTestCheck{Target: "turn", OK: false, Error: "no turn_urls configured"}
	}
	if strings.TrimSpace(cfg.TURNSharedSecret) == "" {
		return AdminRTCTestCheck{Target: "turn", OK: false, Error: "turn_shared_secret is required for ephemeral credentials"}
	}
	for _, u := range cfg.TURNURLs {
		lu := strings.ToLower(u)
		if !strings.HasPrefix(lu, "turn:") && !strings.HasPrefix(lu, "turns:") {
			return AdminRTCTestCheck{Target: "turn", OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: fmt.Sprintf("invalid TURN URL %q", u)}
		}
	}
	return AdminRTCTestCheck{
		Target:    "turn",
		OK:        true,
		LatencyMs: time.Since(start).Milliseconds(),
		Message:   fmt.Sprintf("TURN credentials configured (%d URL(s), TTL=%ds)", len(cfg.TURNURLs), cfg.TURNCredentialTTLSec),
	}
}

func (m *RuntimeConfigManager) testOpenAIEndpoint(ctx context.Context, target, baseURL, apiKey string, timeoutSec int) AdminRTCTestCheck {
	start := time.Now()
	if strings.TrimSpace(baseURL) == "" {
		return AdminRTCTestCheck{Target: target, OK: false, Error: target + "_base_url is not configured"}
	}
	if err := ValidateExternalURL(ctx, baseURL, []string{"http", "https"}, m.allowLoopbackForTests); err != nil {
		return AdminRTCTestCheck{Target: target, OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	probeURL := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(probeURL, "/models") && !strings.HasSuffix(probeURL, "/chat/completions") && !strings.HasSuffix(probeURL, "/audio/transcriptions") {
		probeURL += "/models"
	}
	timeout := time.Duration(timeoutSec) * time.Second
	if timeout <= 0 || timeout > 15*time.Second {
		timeout = 10 * time.Second
	}
	status, err := m.probeHTTP(ctx, probeURL, apiKey, timeout)
	if err != nil {
		return AdminRTCTestCheck{Target: target, OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return AdminRTCTestCheck{
			Target:    target,
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Error:     fmt.Sprintf("authentication rejected by endpoint (HTTP %d)", status),
		}
	}
	return AdminRTCTestCheck{
		Target:    target,
		OK:        status >= 200 && status < 500,
		LatencyMs: time.Since(start).Milliseconds(),
		Message:   fmt.Sprintf("Endpoint reachable (HTTP %d)", status),
	}
}

func (m *RuntimeConfigManager) probeHTTP(ctx context.Context, rawURL, bearerToken string, timeout time.Duration) (int, error) {
	client := m.newHTTPClient(timeout)
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(bearerToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearerToken))
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

func (m *RuntimeConfigManager) newHTTPClient(timeout time.Duration) *http.Client {
	if m.httpClient != nil {
		clone := *m.httpClient
		if timeout > 0 {
			clone.Timeout = timeout
		}
		return &clone
	}
	return NewSSRFProtectedHTTPClient(timeout, m.allowLoopbackForTests)
}

func wsToHTTPURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	switch strings.ToLower(u.Scheme) {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	}
	return u.String()
}

// --- Secret encryption (AES-256-GCM using instance_kv master key) ---

func (m *RuntimeConfigManager) resolveAESKey(ctx context.Context) ([]byte, error) {
	m.keyMu.Lock()
	defer m.keyMu.Unlock()
	if len(m.aesKey) == 32 {
		return m.aesKey, nil
	}

	var master []byte
	var err error
	if envKey := strings.TrimSpace(os.Getenv("DENV_RTC_MASTER_KEY")); envKey != "" {
		master, err = decodeRTCKeyMaterial(envKey)
		if err != nil {
			return nil, fmt.Errorf("rtc: invalid DENV_RTC_MASTER_KEY: %w", err)
		}
	} else if m.store != nil {
		raw, kvErr := m.store.GetInstanceKV(ctx, kvKeyRTCMasterKey)
		if kvErr == nil && strings.TrimSpace(raw) != "" {
			master, err = decodeRTCKeyMaterial(raw)
			if err != nil {
				return nil, fmt.Errorf("rtc: corrupt persisted master key: %w", err)
			}
		} else if kvErr != nil && !errors.Is(kvErr, store.ErrNotFound) {
			return nil, kvErr
		} else {
			master = make([]byte, 32)
			if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
				return nil, rErr
			}
			if sErr := m.store.SetInstanceKV(ctx, kvKeyRTCMasterKey, hex.EncodeToString(master), m.clock()); sErr != nil {
				return nil, sErr
			}
		}
	} else {
		master = make([]byte, 32)
		if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
			return nil, rErr
		}
	}

	sum := sha256.Sum256(append(append([]byte(nil), master...), []byte(":rtc:aes256gcm:v1")...))
	m.aesKey = sum[:]
	return m.aesKey, nil
}

func decodeRTCKeyMaterial(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("expected 32-byte hex or base64 key")
}

func (m *RuntimeConfigManager) encryptField(ctx context.Context, field, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	key, err := m.resolveAESKey(ctx)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte("rtc:"+field))
	return "v1:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (m *RuntimeConfigManager) decryptField(ctx context.Context, field, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !strings.HasPrefix(ciphertext, "v1:") {
		return "", errors.New("rtc: unsupported secret envelope version")
	}
	key, err := m.resolveAESKey(ctx)
	if err != nil {
		return "", err
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, "v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("rtc: truncated secret ciphertext")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], []byte("rtc:"+field))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (m *RuntimeConfigManager) sealConfig(ctx context.Context, cfg RuntimeConfig) (persistedRuntimeConfig, error) {
	turnEnc, err := m.encryptField(ctx, "turn_shared_secret", cfg.TURNSharedSecret)
	if err != nil {
		return persistedRuntimeConfig{}, err
	}
	lkEnc, err := m.encryptField(ctx, "livekit_api_secret", cfg.LiveKitAPISecret)
	if err != nil {
		return persistedRuntimeConfig{}, err
	}
	sfuEnc, err := m.encryptField(ctx, "external_sfu_signing_secret", cfg.ExternalSFUSigningSecret)
	if err != nil {
		return persistedRuntimeConfig{}, err
	}
	llmEnc, err := m.encryptField(ctx, "llm_api_key", cfg.AINotes.LLMAPIKey)
	if err != nil {
		return persistedRuntimeConfig{}, err
	}
	sttEnc, err := m.encryptField(ctx, "stt_api_key", cfg.AINotes.STTAPIKey)
	if err != nil {
		return persistedRuntimeConfig{}, err
	}
	return persistedRuntimeConfig{
		Provider:                    cfg.Provider,
		STUNServers:                 cfg.STUNServers,
		TURNURLs:                    cfg.TURNURLs,
		TURNSharedSecretEnc:         turnEnc,
		TURNCredentialTTLSec:        cfg.TURNCredentialTTLSec,
		NAT1To1IPs:                  cfg.NAT1To1IPs,
		DERPServers:                 cfg.DERPServers,
		LiveKitURL:                  cfg.LiveKitURL,
		LiveKitAPIKey:               cfg.LiveKitAPIKey,
		LiveKitAPISecretEnc:         lkEnc,
		LiveKitTokenTTLSec:          cfg.LiveKitTokenTTLSec,
		ExternalSFUURL:              cfg.ExternalSFUURL,
		ExternalSFUAPIKey:           cfg.ExternalSFUAPIKey,
		ExternalSFUSigningSecretEnc: sfuEnc,
		ExternalSFUTokenTTLSec:      cfg.ExternalSFUTokenTTLSec,
		AINotes: persistedAINotes{
			Enabled:             cfg.AINotes.Enabled,
			LLMBaseURL:          cfg.AINotes.LLMBaseURL,
			LLMAPIKeyEnc:        llmEnc,
			LLMModel:            cfg.AINotes.LLMModel,
			LLMTimeoutSeconds:   cfg.AINotes.LLMTimeoutSeconds,
			OfficeBridgeEnabled: cfg.AINotes.OfficeBridgeEnabled,
			OfficeCompanionID:   cfg.AINotes.OfficeCompanionID,
			STTBaseURL:          cfg.AINotes.STTBaseURL,
			STTAPIKeyEnc:        sttEnc,
			STTModel:            cfg.AINotes.STTModel,
			STTTimeoutSeconds:   cfg.AINotes.STTTimeoutSeconds,
			STTMaxAudioMB:       cfg.AINotes.STTMaxAudioMB,
		},
		UpdatedAt: cfg.UpdatedAt,
	}, nil
}

func (m *RuntimeConfigManager) unsealConfig(ctx context.Context, p persistedRuntimeConfig) (RuntimeConfig, error) {
	turnSec, err := m.decryptField(ctx, "turn_shared_secret", p.TURNSharedSecretEnc)
	if err != nil {
		return RuntimeConfig{}, err
	}
	lkSec, err := m.decryptField(ctx, "livekit_api_secret", p.LiveKitAPISecretEnc)
	if err != nil {
		return RuntimeConfig{}, err
	}
	sfuSec, err := m.decryptField(ctx, "external_sfu_signing_secret", p.ExternalSFUSigningSecretEnc)
	if err != nil {
		return RuntimeConfig{}, err
	}
	llmKey, err := m.decryptField(ctx, "llm_api_key", p.AINotes.LLMAPIKeyEnc)
	if err != nil {
		return RuntimeConfig{}, err
	}
	sttKey, err := m.decryptField(ctx, "stt_api_key", p.AINotes.STTAPIKeyEnc)
	if err != nil {
		return RuntimeConfig{}, err
	}

	out := defaultRuntimeConfig()
	if p.Provider.Valid() {
		out.Provider = p.Provider
	}
	if p.STUNServers != nil {
		out.STUNServers = cleanStringSlice(p.STUNServers)
	}
	out.TURNURLs = cleanStringSlice(p.TURNURLs)
	out.TURNSharedSecret = turnSec
	if p.TURNCredentialTTLSec > 0 {
		out.TURNCredentialTTLSec = p.TURNCredentialTTLSec
	}
	out.NAT1To1IPs = cleanStringSlice(p.NAT1To1IPs)
	if p.DERPServers != nil {
		out.DERPServers = append([]DERPServerConfig(nil), p.DERPServers...)
	}
	out.LiveKitURL = p.LiveKitURL
	out.LiveKitAPIKey = p.LiveKitAPIKey
	out.LiveKitAPISecret = lkSec
	if p.LiveKitTokenTTLSec > 0 {
		out.LiveKitTokenTTLSec = p.LiveKitTokenTTLSec
	}
	out.ExternalSFUURL = p.ExternalSFUURL
	out.ExternalSFUAPIKey = p.ExternalSFUAPIKey
	out.ExternalSFUSigningSecret = sfuSec
	if p.ExternalSFUTokenTTLSec > 0 {
		out.ExternalSFUTokenTTLSec = p.ExternalSFUTokenTTLSec
	}
	out.AINotes = AINotesConfig{
		Enabled:             p.AINotes.Enabled,
		LLMBaseURL:          p.AINotes.LLMBaseURL,
		LLMAPIKey:           llmKey,
		LLMModel:            firstNonEmpty(p.AINotes.LLMModel, defaultLLMModel),
		LLMTimeoutSeconds:   positiveOrDefault(p.AINotes.LLMTimeoutSeconds, defaultLLMTimeoutSec),
		OfficeBridgeEnabled: p.AINotes.OfficeBridgeEnabled,
		OfficeCompanionID:   p.AINotes.OfficeCompanionID,
		STTBaseURL:          p.AINotes.STTBaseURL,
		STTAPIKey:           sttKey,
		STTModel:            firstNonEmpty(p.AINotes.STTModel, defaultSTTModel),
		STTTimeoutSeconds:   positiveOrDefault(p.AINotes.STTTimeoutSeconds, defaultSTTTimeoutSec),
		STTMaxAudioMB:       positiveOrDefault(p.AINotes.STTMaxAudioMB, defaultSTTMaxAudioMB),
	}
	out.UpdatedAt = p.UpdatedAt
	return out, nil
}

// --- Strict SSRF Protection ---

var blockedCIDRs = func() []netip.Prefix {
	cidrs := []string{
		"0.0.0.0/8",          // "this" network
		"10.0.0.0/8",         // RFC1918
		"100.64.0.0/10",      // CGNAT (RFC6598)
		"127.0.0.0/8",        // Loopback
		"169.254.0.0/16",     // Link-local / Cloud Metadata
		"172.16.0.0/12",      // RFC1918
		"192.0.0.0/24",       // IETF protocol assignments
		"192.0.2.0/24",       // TEST-NET-1
		"192.168.0.0/16",     // RFC1918
		"198.18.0.0/15",      // Benchmarking
		"198.51.100.0/24",    // TEST-NET-2
		"203.0.113.0/24",     // TEST-NET-3
		"224.0.0.0/4",        // Multicast
		"240.0.0.0/4",        // Reserved / Broadcast
		"::/128",             // Unspecified
		"::1/128",            // Loopback
		"100::/64",           // Discard
		"2001:db8::/32",      // Documentation
		"fc00::/7",           // Unique local (ULA)
		"fe80::/10",          // Link-local
		"ff00::/8",           // Multicast
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}()

func isAllowedRemoteIP(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if allowLoopback && addr.IsLoopback() {
		return true
	}
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	for _, pfx := range blockedCIDRs {
		if pfx.Contains(addr) {
			return false
		}
	}
	return true
}

// ValidateExternalURL enforces strict SSRF checks on configured LiveKit, External SFU, LLM, and STT URLs.
func ValidateExternalURL(ctx context.Context, rawURL string, allowedSchemes []string, allowLoopback bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "URL must not be empty", nil)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid URL syntax", err)
	}
	if u.User != nil {
		return newError(ErrSSRFBlocked.HTTPStatus, ErrSSRFBlocked.Code, "URL must not contain embedded userinfo credentials", nil)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	schemeOK := false
	for _, s := range allowedSchemes {
		if scheme == strings.ToLower(s) {
			schemeOK = true
			break
		}
	}
	if !schemeOK {
		return newError(ErrSSRFBlocked.HTTPStatus, ErrSSRFBlocked.Code, fmt.Sprintf("URL scheme %q is not allowed", u.Scheme), nil)
	}

	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "URL hostname is required", nil)
	}

	// Block obvious loopback / cloud metadata / mDNS hostnames before DNS resolution.
	if !allowLoopback {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
			host == "metadata" || host == "metadata.google.internal" ||
			host == "instance-data" || strings.HasSuffix(host, ".internal") ||
			strings.HasSuffix(host, ".local") {
			return newError(ErrSSRFBlocked.HTTPStatus, ErrSSRFBlocked.Code, fmt.Sprintf("URL host %q is blocked by SSRF policy", host), nil)
		}
	}

	if ip := net.ParseIP(host); ip != nil {
		if !isAllowedRemoteIP(ip, allowLoopback) {
			return newError(ErrSSRFBlocked.HTTPStatus, ErrSSRFBlocked.Code, fmt.Sprintf("IP address %q is blocked by SSRF policy", host), nil)
		}
		return nil
	}

	// Resolve hostnames if possible and reject any private/loopback/link-local resolution.
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err == nil && len(ips) > 0 {
		for _, ipAddr := range ips {
			if !isAllowedRemoteIP(ipAddr.IP, allowLoopback) {
				return newError(ErrSSRFBlocked.HTTPStatus, ErrSSRFBlocked.Code, fmt.Sprintf("host %q resolved to blocked IP %s", host, ipAddr.IP.String()), nil)
			}
		}
	}
	return nil
}

// NewSSRFProtectedHTTPClient builds an *http.Client that validates every resolved IP inside DialContext
// (preventing DNS rebinding) and validates redirect targets against SSRF.
func NewSSRFProtectedHTTPClient(timeout time.Duration, allowLoopback bool) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy: nil, // never honor unverified proxy env vars for SSRF-checked external calls
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if ip := net.ParseIP(host); ip != nil {
				if !isAllowedRemoteIP(ip, allowLoopback) {
					return nil, newError(ErrSSRFBlocked.HTTPStatus, ErrSSRFBlocked.Code, fmt.Sprintf("dial blocked by SSRF policy: %s", ip.String()), nil)
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("rtc: no IP addresses resolved for %s", host)
			}
			var lastErr error
			for _, ipAddr := range ips {
				if !isAllowedRemoteIP(ipAddr.IP, allowLoopback) {
					return nil, newError(ErrSSRFBlocked.HTTPStatus, ErrSSRFBlocked.Code, fmt.Sprintf("resolved IP %s for %s is blocked by SSRF policy", ipAddr.IP.String(), host), nil)
				}
			}
			for _, ipAddr := range ips {
				conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if dErr == nil {
					return conn, nil
				}
				lastErr = dErr
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("rtc: stopped after 3 redirects")
			}
			return ValidateExternalURL(req.Context(), req.URL.String(), []string{"http", "https"}, allowLoopback)
		},
	}
}

// --- Helpers ---

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "••••"
	}
	if len(s) <= 8 {
		return s[:1] + "••••" + s[len(s)-2:]
	}
	return s[:3] + "••••••" + s[len(s)-4:]
}

func cleanStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return append([]string(nil), in...)
}

func nonNilDERPs(in []DERPServerConfig) []DERPServerConfig {
	if in == nil {
		return []DERPServerConfig{}
	}
	return append([]DERPServerConfig(nil), in...)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func positiveOrDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}
