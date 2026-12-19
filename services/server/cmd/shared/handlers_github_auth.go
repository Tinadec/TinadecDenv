package shared

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	githubAuthStateTTL   = 5 * time.Minute
	githubProviderName   = "github"
	githubIssuerURL      = "https://github.com"
	defaultGitHubAuthURL = "https://github.com/login/oauth/authorize"
	defaultGitHubTokURL  = "https://github.com/login/oauth/access_token"
	defaultGitHubAPIURL  = "https://api.github.com"
)

// GitHubAuthConfig configures GitHub App / OAuth App login on denv-official.
type GitHubAuthConfig struct {
	ClientID     string
	ClientSecret string
	CallbackURL  string
	AuthorizeURL string
	TokenURL     string
	APIBaseURL   string
}

func (c GitHubAuthConfig) Enabled() bool {
	return strings.TrimSpace(c.ClientID) != "" && strings.TrimSpace(c.ClientSecret) != ""
}

func (c GitHubAuthConfig) authorizeEndpoint() string {
	if v := strings.TrimSpace(c.AuthorizeURL); v != "" {
		return v
	}
	return defaultGitHubAuthURL
}

func (c GitHubAuthConfig) tokenEndpoint() string {
	if v := strings.TrimSpace(c.TokenURL); v != "" {
		return v
	}
	return defaultGitHubTokURL
}

func (c GitHubAuthConfig) apiBase() string {
	if v := strings.TrimRight(strings.TrimSpace(c.APIBaseURL), "/"); v != "" {
		return v
	}
	return defaultGitHubAPIURL
}

type githubOAuthStateRecord struct {
	State             string
	Intent            string
	ReturnTo          string
	ChannelID         string
	InstancePubkeyHex string
	InviteCode        string
	ExpiresAt         int64
}

type githubOAuthStateStore struct {
	mu    sync.Mutex
	items map[string]githubOAuthStateRecord
}

func newGitHubOAuthStateStore() *githubOAuthStateStore {
	return &githubOAuthStateStore{
		items: make(map[string]githubOAuthStateRecord),
	}
}

func (st *githubOAuthStateStore) Create(rec githubOAuthStateRecord, nowMs int64) (githubOAuthStateRecord, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return githubOAuthStateRecord{}, err
	}
	rec.State = "ghs_" + hex.EncodeToString(buf)
	rec.ExpiresAt = nowMs + githubAuthStateTTL.Milliseconds()

	st.mu.Lock()
	defer st.mu.Unlock()
	for k, v := range st.items {
		if nowMs > v.ExpiresAt {
			delete(st.items, k)
		}
	}
	st.items[rec.State] = rec
	return rec, nil
}

func (st *githubOAuthStateStore) Consume(state string, nowMs int64) (githubOAuthStateRecord, bool) {
	state = strings.TrimSpace(state)
	if state == "" {
		return githubOAuthStateRecord{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.items[state]
	if !ok {
		return githubOAuthStateRecord{}, false
	}
	delete(st.items, state)
	if nowMs > rec.ExpiresAt {
		return githubOAuthStateRecord{}, false
	}
	return rec, true
}

func (s *Server) resolvedOfficialAuthMode() string {
	if s.mode != protocol.HostModeOfficialCloud {
		return ""
	}
	mode := strings.ToLower(strings.TrimSpace(s.officialAuthMode))
	switch mode {
	case "github_only", "hybrid", "password":
		return mode
	default:
		if s.githubAuth.Enabled() {
			return "github_only"
		}
		return "password"
	}
}

func (s *Server) isOfficialGitHubOnly() bool {
	return s.mode == protocol.HostModeOfficialCloud && s.resolvedOfficialAuthMode() == "github_only"
}

func (s *Server) officialAuthMethods() []string {
	if s.mode != protocol.HostModeOfficialCloud {
		return []string{"official"}
	}
	switch s.resolvedOfficialAuthMode() {
	case "github_only":
		return []string{"github"}
	case "hybrid":
		if s.githubAuth.Enabled() {
			return []string{"github", "password"}
		}
		return []string{"password"}
	default:
		return []string{"password"}
	}
}

func (s *Server) githubCallbackURL(r *http.Request) string {
	if v := strings.TrimSpace(s.githubAuth.CallbackURL); v != "" {
		return v
	}
	base := strings.TrimRight(strings.TrimSpace(requestServerURL(r, s.issuerURL)), "/")
	return base + "/api/v1/auth/github/callback"
}

type githubUserProfile struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	AvatarURL string `json:"avatar_url"`
	HTMLURL   string `json:"html_url"`
	Bio       string `json:"bio"`
	Company   string `json:"company"`
}

func registerGitHubAuthRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/v1/auth/github/start", func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeOfficialCloud {
			WriteProblem(w, http.StatusNotFound, "not_found", "GitHub OAuth is only available on denv-official", GetRequestID(r.Context()), nil)
			return
		}
		if !s.githubAuth.Enabled() {
			WriteProblem(w, http.StatusServiceUnavailable, "github_auth_not_configured", "GitHub OAuth credentials (DENV_GITHUB_CLIENT_ID / DENV_GITHUB_CLIENT_SECRET) are not configured on denv-official", GetRequestID(r.Context()), nil)
			return
		}

		q := r.URL.Query()
		intent := strings.TrimSpace(q.Get("intent"))
		if intent == "" {
			intent = officialIntentWebLogin
		}
		if !isValidOfficialHandoffIntent(intent) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid intent parameter", nil, nil))
			return
		}

		returnToRaw := strings.TrimSpace(q.Get("return_to"))
		if returnToRaw == "" {
			returnToRaw = requestServerURL(r, s.issuerURL)
		}
		returnURL, err := validateHandoffReturnURL(returnToRaw)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		stRec, err := s.githubStates.Create(githubOAuthStateRecord{
			Intent:            intent,
			ReturnTo:          returnURL.String(),
			ChannelID:         strings.TrimSpace(q.Get("channel_id")),
			InstancePubkeyHex: strings.TrimSpace(q.Get("instance_pubkey")),
			InviteCode:        strings.TrimSpace(q.Get("invite")),
		}, s.clock())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		authU, err := url.Parse(s.githubAuth.authorizeEndpoint())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		params := authU.Query()
		params.Set("client_id", strings.TrimSpace(s.githubAuth.ClientID))
		params.Set("redirect_uri", s.githubCallbackURL(r))
		params.Set("state", stRec.State)
		params.Set("scope", "read:user user:email")
		authU.RawQuery = params.Encode()

		http.Redirect(w, r, authU.String(), http.StatusFound)
	})

	mux.HandleFunc("GET /api/v1/auth/github/callback", func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeOfficialCloud {
			WriteProblem(w, http.StatusNotFound, "not_found", "GitHub OAuth is only available on denv-official", GetRequestID(r.Context()), nil)
			return
		}
		if !s.githubAuth.Enabled() {
			WriteProblem(w, http.StatusServiceUnavailable, "github_auth_not_configured", "GitHub OAuth is not configured on denv-official", GetRequestID(r.Context()), nil)
			return
		}

		q := r.URL.Query()
		if ghErr := strings.TrimSpace(q.Get("error")); ghErr != "" {
			desc := strings.TrimSpace(q.Get("error_description"))
			if desc == "" {
				desc = ghErr
			}
			WriteProblem(w, http.StatusUnauthorized, "github_oauth_denied", desc, GetRequestID(r.Context()), nil)
			return
		}

		code := strings.TrimSpace(q.Get("code"))
		state := strings.TrimSpace(q.Get("state"))
		if code == "" || state == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "code and state query parameters are required", nil, nil))
			return
		}

		stRec, ok := s.githubStates.Consume(state, s.clock())
		if !ok {
			WriteProblem(w, http.StatusUnauthorized, "invalid_oauth_state", "GitHub OAuth state is invalid or expired", GetRequestID(r.Context()), nil)
			return
		}

		// 1. Exchange GitHub authorization code for a short-lived GitHub access token (server-side only; never returned or persisted).
		ghToken, err := s.exchangeGitHubCode(r.Context(), code, s.githubCallbackURL(r))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		// 2. Fetch GitHub user profile (permanent numeric id + raw avatar_url + verified primary email).
		profile, rawClaims, err := s.fetchGitHubUserProfile(r.Context(), ghToken)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		// 3. Upsert global Tinadec usr_* keyed by permanent GitHub numeric id.
		userRec, err := s.upsertGitHubOfficialUser(r.Context(), profile, rawClaims)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if userRec.State == protocol.UserStateSuspended {
			WriteProblem(w, http.StatusForbidden, "user_suspended", "Tinadec official account is suspended", GetRequestID(r.Context()), nil)
			return
		}

		// 4. Issue one-time ohc_* handoff code and redirect back to target client (Web / SelfHost / Office Desktop).
		handoffRec, err := s.officialHandoff.Create(officialHandoffRecord{
			Intent:            stRec.Intent,
			UserID:            userRec.ID,
			ReturnTo:          stRec.ReturnTo,
			ChannelID:         stRec.ChannelID,
			InstancePubkeyHex: stRec.InstancePubkeyHex,
		}, s.clock())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		returnURL, err := validateHandoffReturnURL(stRec.ReturnTo)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		rq := returnURL.Query()
		rq.Set("official_code", handoffRec.Code)
		rq.Set("official_intent", handoffRec.Intent)
		if stRec.InviteCode != "" {
			rq.Set("invite", stRec.InviteCode)
		}
		returnURL.RawQuery = rq.Encode()

		http.Redirect(w, r, returnURL.String(), http.StatusFound)
	})
}

func (s *Server) exchangeGitHubCode(ctx context.Context, code, redirectURI string) (string, error) {
	form := url.Values{}
	form.Set("client_id", strings.TrimSpace(s.githubAuth.ClientID))
	form.Set("client_secret", strings.TrimSpace(s.githubAuth.ClientSecret))
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.githubAuth.tokenEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TinadecDenv-Official")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", NewHTTPError(http.StatusBadGateway, "github_token_exchange_failed", "failed to reach GitHub OAuth token endpoint", nil, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", NewHTTPError(http.StatusUnauthorized, "github_token_exchange_failed", fmt.Sprintf("GitHub token endpoint returned HTTP %d", resp.StatusCode), nil, nil)
	}

	var parsed struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", NewHTTPError(http.StatusBadGateway, "github_token_invalid", "invalid JSON from GitHub token endpoint", nil, err)
	}
	if parsed.Error != "" {
		msg := strings.TrimSpace(parsed.ErrorDesc)
		if msg == "" {
			msg = parsed.Error
		}
		return "", NewHTTPError(http.StatusUnauthorized, "github_token_exchange_failed", msg, nil, nil)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return "", NewHTTPError(http.StatusUnauthorized, "github_token_missing", "GitHub did not return an access_token", nil, nil)
	}
	return strings.TrimSpace(parsed.AccessToken), nil
}

func (s *Server) fetchGitHubUserProfile(ctx context.Context, ghToken string) (githubUserProfile, map[string]json.RawMessage, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	apiBase := s.githubAuth.apiBase()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/user", nil)
	if err != nil {
		return githubUserProfile{}, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+ghToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "TinadecDenv-Official")

	resp, err := client.Do(req)
	if err != nil {
		return githubUserProfile{}, nil, NewHTTPError(http.StatusBadGateway, "github_user_fetch_failed", "failed to fetch GitHub user profile", nil, err)
	}
	defer resp.Body.Close()

	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return githubUserProfile{}, nil, NewHTTPError(http.StatusUnauthorized, "github_user_fetch_failed", fmt.Sprintf("GitHub /user returned HTTP %d", resp.StatusCode), nil, nil)
	}

	var profile githubUserProfile
	if err := json.Unmarshal(rawBody, &profile); err != nil {
		return githubUserProfile{}, nil, NewHTTPError(http.StatusBadGateway, "github_user_invalid", "invalid GitHub /user JSON", nil, err)
	}
	if profile.ID <= 0 {
		return githubUserProfile{}, nil, NewHTTPError(http.StatusUnauthorized, "github_user_invalid", "GitHub profile missing numeric id", nil, nil)
	}

	rawClaims := map[string]json.RawMessage{}
	_ = json.Unmarshal(rawBody, &rawClaims)

	// If public profile email is empty, query /user/emails for verified primary email.
	if strings.TrimSpace(profile.Email) == "" {
		if email := s.fetchGitHubPrimaryEmail(ctx, client, apiBase, ghToken); email != "" {
			profile.Email = email
		}
	}
	if strings.TrimSpace(profile.Email) == "" {
		loginSlug := sanitizeGitHubHandle(profile.Login, profile.ID)
		profile.Email = fmt.Sprintf("%d+%s@users.noreply.github.com", profile.ID, loginSlug)
	}
	return profile, rawClaims, nil
}

func (s *Server) fetchGitHubPrimaryEmail(ctx context.Context, client *http.Client, apiBase, ghToken string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/user/emails", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+ghToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "TinadecDenv-Official")

	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&emails); err != nil {
		return ""
	}
	for _, e := range emails {
		if e.Primary && e.Verified && strings.TrimSpace(e.Email) != "" {
			return strings.ToLower(strings.TrimSpace(e.Email))
		}
	}
	for _, e := range emails {
		if e.Verified && strings.TrimSpace(e.Email) != "" {
			return strings.ToLower(strings.TrimSpace(e.Email))
		}
	}
	return ""
}

func sanitizeGitHubHandle(login string, ghID int64) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(login)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) < 3 {
		return fmt.Sprintf("gh_%d", ghID)
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

func (s *Server) upsertGitHubOfficialUser(ctx context.Context, profile githubUserProfile, rawClaims map[string]json.RawMessage) (store.UserRecord, error) {
	nowMs := s.clock()
	subject := strconv.FormatInt(profile.ID, 10)
	handle := sanitizeGitHubHandle(profile.Login, profile.ID)
	displayName := strings.TrimSpace(profile.Name)
	if displayName == "" {
		displayName = strings.TrimSpace(profile.Login)
	}
	if displayName == "" {
		displayName = handle
	}
	avatarURL := strings.TrimSpace(profile.AvatarURL)
	email := strings.ToLower(strings.TrimSpace(profile.Email))

	identity := store.SSOIdentityRecord{
		Provider:  githubProviderName,
		Subject:   subject,
		Issuer:    githubIssuerURL,
		RawClaims: rawClaims,
		LinkedAt:  nowMs,
	}
	newUser := store.UserRecord{
		ID:            protocol.NewID(protocol.IdPrefixUser),
		Handle:        handle,
		Email:         email,
		EmailVerified: true,
		PasswordHash:  "", // GitHub-backed Tinadec official account (no local password).
		DisplayName:   displayName,
		AvatarURL:     avatarURL,
		State:         protocol.UserStateActive,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}

	userRec, err := s.store.UpsertSSOIdentity(ctx, identity, newUser)
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			// Handle/email collision with another account: disambiguate handle using GitHub numeric ID.
			newUser.Handle = fmt.Sprintf("%s_%d", handle, profile.ID)
			if len(newUser.Handle) > 36 {
				newUser.Handle = fmt.Sprintf("gh_%d", profile.ID)
			}
			newUser.Email = fmt.Sprintf("%d+%s@users.noreply.github.com", profile.ID, handle)
			userRec, err = s.store.UpsertSSOIdentity(ctx, identity, newUser)
		}
		if err != nil {
			return store.UserRecord{}, err
		}
	}

	// Keep raw GitHub avatar_url and display_name synchronized on every login.
	patch := store.UserProfilePatch{}
	changed := false
	if avatarURL != "" && userRec.AvatarURL != avatarURL {
		patch.AvatarURL = &avatarURL
		changed = true
	}
	if displayName != "" && userRec.DisplayName == "" {
		patch.DisplayName = &displayName
		changed = true
	}
	if changed {
		if updated, uErr := s.store.UpdateUserProfile(ctx, userRec.ID, patch, nowMs); uErr == nil {
			userRec = updated
		}
	}
	return userRec, nil
}
