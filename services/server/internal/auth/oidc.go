package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const defaultOIDCStateTTL = 10 * time.Minute

// OIDCProviderConfig configures a single external OIDC/PKCE Identity Provider slot (e.g. Monaca).
type OIDCProviderConfig struct {
	Name         string
	DisplayName  string
	Issuer       string
	AuthorizeURL string
	TokenURL     string
	JWKSURL      string
	DiscoveryURL string
	ClientID     string
	ClientSecret string
	RedirectURI  string
	Scopes       []string
	TokenFormat  string // "auto" (default), "form", or "json"
	StaticJWKs   []JWK
}

type oidcDiscoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

// LoadOIDCConfigsFromEnv builds OIDCProviderConfig entries from standard environment variables
// (MONACA_ISSUER_URL, MONACA_CLIENT_ID, etc.).
func LoadOIDCConfigsFromEnv() []OIDCProviderConfig {
	issuer := strings.TrimSpace(os.Getenv("MONACA_ISSUER_URL"))
	clientID := strings.TrimSpace(os.Getenv("MONACA_CLIENT_ID"))
	authURL := strings.TrimSpace(os.Getenv("MONACA_AUTHORIZE_URL"))
	tokenURL := strings.TrimSpace(os.Getenv("MONACA_TOKEN_URL"))
	jwksURL := strings.TrimSpace(os.Getenv("MONACA_JWKS_URL"))
	if issuer == "" && authURL == "" {
		return nil
	}
	if clientID == "" {
		clientID = "tinadec-denv"
	}
	tokenFormat := strings.TrimSpace(os.Getenv("DENV_OIDC_TOKEN_FORMAT"))
	if tokenFormat == "" {
		tokenFormat = "auto"
	}
	return []OIDCProviderConfig{
		{
			Name:         "monaca",
			DisplayName:  "Monaca SSO",
			Issuer:       issuer,
			AuthorizeURL: authURL,
			TokenURL:     tokenURL,
			JWKSURL:      jwksURL,
			ClientID:     clientID,
			ClientSecret: strings.TrimSpace(os.Getenv("MONACA_CLIENT_SECRET")),
			TokenFormat:  tokenFormat,
		},
	}
}

type oidcNonceEntry struct {
	nonce     string
	expiresAt int64
}

// ExternalOIDCProvider implements OIDC Authorization Code + PKCE (S256) authentication,
// JWKS verification (EdDSA/ES256/RS256), and idempotent user_sso_identities linking.
type ExternalOIDCProvider struct {
	authStore  store.AuthStore
	issuer     *BuiltInAuthProvider
	httpClient *http.Client
	clock      Clock
	stateTTL   time.Duration

	mu        sync.RWMutex
	providers map[string]OIDCProviderConfig
	jwksCache map[string][]JWK
	nonces    map[string]oidcNonceEntry
}

func NewExternalOIDCProvider(
	authStore store.AuthStore,
	issuer *BuiltInAuthProvider,
	configs []OIDCProviderConfig,
	httpClient *http.Client,
	clock Clock,
) (*ExternalOIDCProvider, error) {
	if authStore == nil {
		return nil, errors.New("auth: authStore is required")
	}
	if issuer == nil {
		return nil, errors.New("auth: BuiltInAuthProvider issuer is required")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	if clock == nil {
		clock = time.Now
	}
	provMap := make(map[string]OIDCProviderConfig, len(configs))
	for _, cfg := range configs {
		name := strings.TrimSpace(cfg.Name)
		if name == "" {
			continue
		}
		if cfg.DisplayName == "" {
			cfg.DisplayName = name
		}
		if len(cfg.Scopes) == 0 {
			cfg.Scopes = []string{"openid", "profile", "email"}
		}
		if cfg.TokenFormat == "" {
			cfg.TokenFormat = "auto"
		}
		provMap[name] = cfg
	}
	return &ExternalOIDCProvider{
		authStore:  authStore,
		issuer:     issuer,
		httpClient: httpClient,
		clock:      clock,
		stateTTL:   defaultOIDCStateTTL,
		providers:  provMap,
		jwksCache:  make(map[string][]JWK),
		nonces:     make(map[string]oidcNonceEntry),
	}, nil
}

func (p *ExternalOIDCProvider) ListProviders(_ context.Context) protocol.SsoProvidersResponse {
	p.mu.RLock()
	defer p.mu.RUnlock()
	items := make([]protocol.SsoProviderDto, 0, len(p.providers))
	for _, cfg := range p.providers {
		authURL := cfg.AuthorizeURL
		if authURL == "" && cfg.Issuer != "" {
			authURL = strings.TrimRight(cfg.Issuer, "/") + "/authorize"
		}
		items = append(items, protocol.SsoProviderDto{
			Provider:     cfg.Name,
			DisplayName:  cfg.DisplayName,
			AuthorizeURL: authURL,
		})
	}
	return protocol.SsoProvidersResponse{Providers: items}
}

func (p *ExternalOIDCProvider) getProvider(ctx context.Context, name string) (OIDCProviderConfig, error) {
	p.mu.RLock()
	cfg, ok := p.providers[name]
	p.mu.RUnlock()
	if !ok {
		return OIDCProviderConfig{}, newAuthError(ErrSSOProviderNotFound.HTTPStatus, ErrSSOProviderNotFound.Code, "unknown SSO provider: "+name, nil)
	}
	if cfg.AuthorizeURL == "" || cfg.TokenURL == "" || (cfg.JWKSURL == "" && len(cfg.StaticJWKs) == 0) {
		discURL := cfg.DiscoveryURL
		if discURL == "" && cfg.Issuer != "" {
			discURL = strings.TrimRight(cfg.Issuer, "/") + "/.well-known/openid-configuration"
		}
		if discURL != "" {
			if doc, err := p.fetchDiscovery(ctx, discURL); err == nil {
				if cfg.Issuer == "" {
					cfg.Issuer = doc.Issuer
				}
				if cfg.AuthorizeURL == "" {
					cfg.AuthorizeURL = doc.AuthorizationEndpoint
				}
				if cfg.TokenURL == "" {
					cfg.TokenURL = doc.TokenEndpoint
				}
				if cfg.JWKSURL == "" {
					cfg.JWKSURL = doc.JWKSURI
				}
				p.mu.Lock()
				p.providers[name] = cfg
				p.mu.Unlock()
			}
		}
	}
	return cfg, nil
}

func (p *ExternalOIDCProvider) fetchDiscovery(ctx context.Context, discURL string) (oidcDiscoveryDoc, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discURL, nil)
	if err != nil {
		return oidcDiscoveryDoc{}, err
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return oidcDiscoveryDoc{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return oidcDiscoveryDoc{}, fmt.Errorf("discovery HTTP %d", resp.StatusCode)
	}
	var doc oidcDiscoveryDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return oidcDiscoveryDoc{}, err
	}
	return doc, nil
}

func (p *ExternalOIDCProvider) Authorize(
	ctx context.Context,
	providerName, state, codeChallenge, codeChallengeMethod, redirectURI string,
) (protocol.SsoAuthorizeResponse, error) {
	return p.AuthorizeWithNonce(ctx, providerName, state, codeChallenge, codeChallengeMethod, redirectURI, "")
}

func (p *ExternalOIDCProvider) AuthorizeWithNonce(
	ctx context.Context,
	providerName, state, codeChallenge, codeChallengeMethod, redirectURI, nonce string,
) (protocol.SsoAuthorizeResponse, error) {
	cfg, err := p.getProvider(ctx, providerName)
	if err != nil {
		return protocol.SsoAuthorizeResponse{}, err
	}
	if strings.TrimSpace(state) == "" || strings.TrimSpace(codeChallenge) == "" {
		return protocol.SsoAuthorizeResponse{}, newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "state and code_challenge are required", nil)
	}
	if codeChallengeMethod != "S256" {
		return protocol.SsoAuthorizeResponse{}, newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "code_challenge_method must be S256", nil)
	}
	if redirectURI == "" {
		redirectURI = cfg.RedirectURI
	}

	nowMs := p.clock().UnixMilli()
	expiresAt := nowMs + p.stateTTL.Milliseconds()
	rec := store.OIDCStateRecord{
		State:               state,
		Provider:            providerName,
		CodeChallenge:       codeChallenge,
		CodeChallengeMethod: "S256",
		RedirectURI:         redirectURI,
		CreatedAt:           nowMs,
		ExpiresAt:           expiresAt,
	}
	if err := p.authStore.SaveOIDCState(ctx, rec); err != nil {
		return protocol.SsoAuthorizeResponse{}, err
	}

	nonce = strings.TrimSpace(nonce)
	if nonce != "" {
		p.mu.Lock()
		for k, entry := range p.nonces {
			if entry.expiresAt < nowMs {
				delete(p.nonces, k)
			}
		}
		p.nonces[providerName+":"+state] = oidcNonceEntry{nonce: nonce, expiresAt: expiresAt}
		p.mu.Unlock()
	}

	parsed, err := url.Parse(cfg.AuthorizeURL)
	if err != nil {
		return protocol.SsoAuthorizeResponse{}, err
	}
	q := parsed.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cfg.ClientID)
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("scope", strings.Join(cfg.Scopes, " "))
	if redirectURI != "" {
		q.Set("redirect_uri", redirectURI)
	}
	if nonce != "" {
		q.Set("nonce", nonce)
	}
	parsed.RawQuery = q.Encode()

	return protocol.SsoAuthorizeResponse{
		AuthorizeURL: parsed.String(),
		State:        state,
	}, nil
}

func (p *ExternalOIDCProvider) Callback(
	ctx context.Context,
	providerName string,
	req protocol.SsoCallbackRequest,
) (protocol.AuthResponse, error) {
	cfg, err := p.getProvider(ctx, providerName)
	if err != nil {
		return protocol.AuthResponse{}, err
	}
	if strings.TrimSpace(req.Code) == "" || strings.TrimSpace(req.State) == "" || strings.TrimSpace(req.CodeVerifier) == "" {
		return protocol.AuthResponse{}, newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "code, state, and code_verifier are required", nil)
	}
	if normKind, ok := protocol.NormalizeClientKind(req.ClientKind); ok {
		req.ClientKind = normKind
	} else {
		req.ClientKind = protocol.ClientKindWeb
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID == "" {
		deviceID = "dev_sso"
	}
	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = deviceID
	}

	nowTime := p.clock()
	nowMs := nowTime.UnixMilli()

	// 1. Atomically consume single-use CSRF state
	stateRec, err := p.authStore.ConsumeOIDCState(ctx, req.State, providerName, nowMs)
	if err != nil {
		if errors.Is(err, store.ErrInvalidState) || errors.Is(err, store.ErrNotFound) {
			return protocol.AuthResponse{}, ErrInvalidState
		}
		return protocol.AuthResponse{}, err
	}

	p.mu.Lock()
	nonceKey := providerName + ":" + req.State
	var expectedNonce string
	if entry, ok := p.nonces[nonceKey]; ok {
		expectedNonce = entry.nonce
		delete(p.nonces, nonceKey)
	}
	p.mu.Unlock()

	// 2. Verify PKCE S256 locally and redirect_uri binding
	sum := sha256.Sum256([]byte(req.CodeVerifier))
	computedChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(computedChallenge), []byte(stateRec.CodeChallenge)) != 1 {
		return protocol.AuthResponse{}, ErrInvalidPKCEVerifier
	}

	if stateRec.RedirectURI != "" && req.RedirectURI != stateRec.RedirectURI {
		return protocol.AuthResponse{}, newAuthError(ErrInvalidState.HTTPStatus, ErrInvalidState.Code, "OIDC redirect_uri mismatch", nil)
	}
	redirectURI := req.RedirectURI
	if redirectURI == "" {
		redirectURI = stateRec.RedirectURI
	}

	// 3. Exchange authorization code at IdP token endpoint
	idToken, err := p.exchangeCode(ctx, cfg, req.Code, redirectURI, req.CodeVerifier)
	if err != nil {
		return protocol.AuthResponse{}, err
	}

	// 4. Verify id_token against IdP JWKS & nonce
	claims, rawClaims, err := p.verifyIDToken(ctx, cfg, idToken, nowTime.Unix())
	if err != nil {
		return protocol.AuthResponse{}, err
	}
	var idTokenNonce string
	if rawNonce, ok := rawClaims["nonce"]; ok && string(rawNonce) != "null" {
		_ = json.Unmarshal(rawNonce, &idTokenNonce)
	}
	if expectedNonce != "" {
		if idTokenNonce == "" || subtle.ConstantTimeCompare([]byte(idTokenNonce), []byte(expectedNonce)) != 1 {
			return protocol.AuthResponse{}, newAuthError(ErrInvalidIDToken.HTTPStatus, ErrInvalidIDToken.Code, "id_token nonce mismatch", nil)
		}
	} else if idTokenNonce != "" {
		return protocol.AuthResponse{}, newAuthError(ErrInvalidIDToken.HTTPStatus, ErrInvalidIDToken.Code, "unexpected id_token nonce", nil)
	}

	// 5. Upsert user_sso_identities idempotently
	userRec, err := p.upsertUserFromClaims(ctx, providerName, claims.Iss, claims, rawClaims, nowMs)
	if err != nil {
		return protocol.AuthResponse{}, err
	}
	if userRec.State == protocol.UserStateSuspended {
		return protocol.AuthResponse{}, ErrUnauthorized
	}

	channelID, _ := p.issuer.resolveChannelScope(ctx)
	return p.issuer.issueSSOSessionAndTokens(ctx, userRec, deviceID, deviceName, req.ClientKind, channelID)
}

type oidcTokenResponse struct {
	AccessToken string `json:"access_token"`
	IDToken     string `json:"id_token"`
	TokenType   string `json:"token_type"`
}

func (p *ExternalOIDCProvider) exchangeCode(
	ctx context.Context,
	cfg OIDCProviderConfig,
	code, redirectURI, codeVerifier string,
) (string, error) {
	if cfg.TokenURL == "" {
		return "", newAuthError(ErrOIDCTokenExchangeFailed.HTTPStatus, ErrOIDCTokenExchangeFailed.Code, "token endpoint not configured", nil)
	}

	sendForm := func() (int, []byte, error) {
		form := url.Values{}
		form.Set("grant_type", "authorization_code")
		form.Set("code", code)
		form.Set("client_id", cfg.ClientID)
		form.Set("code_verifier", codeVerifier)
		if redirectURI != "" {
			form.Set("redirect_uri", redirectURI)
		}
		if cfg.ClientSecret != "" {
			form.Set("client_secret", cfg.ClientSecret)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL, strings.NewReader(form.Encode()))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		resp, err := p.httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, body, nil
	}

	sendJSON := func() (int, []byte, error) {
		payload := map[string]string{
			"grant_type":    "authorization_code",
			"code":          code,
			"client_id":     cfg.ClientID,
			"code_verifier": codeVerifier,
		}
		if redirectURI != "" {
			payload["redirect_uri"] = redirectURI
		}
		if cfg.ClientSecret != "" {
			payload["client_secret"] = cfg.ClientSecret
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL, bytes.NewReader(raw))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := p.httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, body, nil
	}

	var status int
	var body []byte
	var err error
	switch strings.ToLower(cfg.TokenFormat) {
	case "json":
		status, body, err = sendJSON()
	case "form":
		status, body, err = sendForm()
	default: // "auto"
		status, body, err = sendForm()
		if err == nil && (status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusUnsupportedMediaType) {
			status, body, err = sendJSON()
		}
	}
	if err != nil {
		return "", newAuthError(ErrOIDCTokenExchangeFailed.HTTPStatus, ErrOIDCTokenExchangeFailed.Code, "OIDC token request failed", err)
	}
	if status < 200 || status >= 300 {
		return "", newAuthError(ErrOIDCTokenExchangeFailed.HTTPStatus, ErrOIDCTokenExchangeFailed.Code, fmt.Sprintf("OIDC token endpoint returned HTTP %d", status), nil)
	}

	var tokResp oidcTokenResponse
	if err := json.Unmarshal(body, &tokResp); err != nil || strings.TrimSpace(tokResp.IDToken) == "" {
		return "", newAuthError(ErrOIDCTokenExchangeFailed.HTTPStatus, ErrOIDCTokenExchangeFailed.Code, "OIDC token response missing id_token", err)
	}
	return tokResp.IDToken, nil
}

func (p *ExternalOIDCProvider) verifyIDToken(
	ctx context.Context,
	cfg OIDCProviderConfig,
	idToken string,
	nowSec int64,
) (TokenClaims, map[string]json.RawMessage, error) {
	jwks, err := p.getJWKS(ctx, cfg, false)
	if err != nil {
		return TokenClaims{}, nil, newAuthError(ErrInvalidIDToken.HTTPStatus, ErrInvalidIDToken.Code, "failed to load IdP JWKS", err)
	}

	opts := VerifyJWTOpts{
		ExpectedIss: cfg.Issuer,
		ExpectedAud: cfg.ClientID,
		NowSec:      nowSec,
		RequireExp:  true,
	}
	claims, err := VerifyJWT(idToken, jwks, opts)
	if err != nil && cfg.JWKSURL != "" && strings.Contains(err.Error(), "key id") {
		if refreshed, rErr := p.getJWKS(ctx, cfg, true); rErr == nil {
			claims, err = VerifyJWT(idToken, refreshed, opts)
		}
	}
	if err != nil {
		return TokenClaims{}, nil, newAuthError(ErrInvalidIDToken.HTTPStatus, ErrInvalidIDToken.Code, err.Error(), err)
	}
	if strings.TrimSpace(claims.Sub) == "" {
		return TokenClaims{}, nil, newAuthError(ErrInvalidIDToken.HTTPStatus, ErrInvalidIDToken.Code, "id_token missing sub", nil)
	}

	rawClaims := make(map[string]json.RawMessage)
	parts := strings.Split(idToken, ".")
	if len(parts) == 3 {
		if decoded, decErr := base64.RawURLEncoding.DecodeString(parts[1]); decErr == nil {
			_ = json.Unmarshal(decoded, &rawClaims)
		}
	}
	return claims, rawClaims, nil
}

func (p *ExternalOIDCProvider) getJWKS(ctx context.Context, cfg OIDCProviderConfig, forceRefresh bool) ([]JWK, error) {
	if len(cfg.StaticJWKs) > 0 {
		return cfg.StaticJWKs, nil
	}
	if cfg.JWKSURL == "" {
		return nil, errors.New("auth: jwks_uri not configured")
	}
	if !forceRefresh {
		p.mu.RLock()
		cached := p.jwksCache[cfg.JWKSURL]
		p.mu.RUnlock()
		if len(cached) > 0 {
			return cached, nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.JWKSURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("JWKS HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Keys []JWK `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil, err
	}
	if len(doc.Keys) == 0 {
		return nil, errors.New("empty JWKS")
	}
	p.mu.Lock()
	p.jwksCache[cfg.JWKSURL] = doc.Keys
	p.mu.Unlock()
	return doc.Keys, nil
}

func (p *ExternalOIDCProvider) upsertUserFromClaims(
	ctx context.Context,
	providerName, issuer string,
	claims TokenClaims,
	rawClaims map[string]json.RawMessage,
	nowMs int64,
) (store.UserRecord, error) {
	preferred := ""
	if v, ok := rawClaims["preferred_username"]; ok {
		_ = json.Unmarshal(v, &preferred)
	}
	baseHandle := sanitizeHandle(preferred, claims.Handle, claims.Email, providerName+"_"+claims.Sub)
	displayName := strings.TrimSpace(claims.Name)
	if displayName == "" {
		displayName = baseHandle
	}
	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if !emailRegex.MatchString(email) {
		sum := sha256.Sum256([]byte(providerName + ":" + issuer + ":" + claims.Sub))
		email = fmt.Sprintf("sso_%x@sso.tinadec.invalid", sum[:8])
	}

	identity := store.SSOIdentityRecord{
		Provider:  providerName,
		Subject:   claims.Sub,
		Issuer:    issuer,
		RawClaims: rawClaims,
		LinkedAt:  nowMs,
	}

	handle := baseHandle
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			prefix := baseHandle
			if len(prefix) > 20 {
				prefix = prefix[:20]
			}
			handle = fmt.Sprintf("%s_%05d_%d", prefix, nowMs%100000, attempt)
		}
		userRec := store.UserRecord{
			ID:            protocol.NewID(protocol.IdPrefixUser),
			Handle:        handle,
			Email:         email,
			EmailVerified: email != "",
			PasswordHash:  "",
			DisplayName:   displayName,
			AvatarURL:     claims.AvatarURL,
			State:         protocol.UserStateActive,
			CreatedAt:     nowMs,
			UpdatedAt:     nowMs,
		}
		res, err := p.authStore.UpsertSSOIdentity(ctx, identity, userRec)
		if err == nil {
			return res, nil
		}
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			continue
		}
		return store.UserRecord{}, err
	}
	return store.UserRecord{}, ErrDuplicateUser
}

func sanitizeHandle(candidates ...string) string {
	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if idx := strings.IndexByte(c, '@'); idx > 0 {
			c = c[:idx]
		}
		var b strings.Builder
		for _, r := range c {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-' {
				b.WriteRune(r)
			} else {
				b.WriteByte('_')
			}
			if b.Len() >= 28 {
				break
			}
		}
		out := b.String()
		if len(out) >= 2 && handleRegex.MatchString(out) {
			return out
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(candidates, ":")))
	return fmt.Sprintf("sso_%x", sum[:6])
}
