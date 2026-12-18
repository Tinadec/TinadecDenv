package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/protocol"
)

// AuthError represents a structured RFC 9457 error produced by the auth package.
type AuthError struct {
	HTTPStatus int
	Code       string
	Message    string
	Err        error
}

func (e *AuthError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *AuthError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is allows errors.Is matching against sentinel AuthErrors by Code.
func (e *AuthError) Is(target error) bool {
	t, ok := target.(*AuthError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *AuthError) ToProblemDetails(requestID string) protocol.ProblemDetails {
	typ := "https://tinadec.dev/errors/" + e.Code
	title := e.Code
	status := int32(e.HTTPStatus)
	detail := e.Message
	return protocol.ProblemDetails{
		Code:      e.Code,
		Message:   e.Message,
		Details:   map[string]json.RawMessage{},
		RequestID: requestID,
		Type:      &typ,
		Title:     &title,
		Status:    &status,
		Detail:    &detail,
	}
}

func newAuthError(status int, code, msg string, cause error) *AuthError {
	return &AuthError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

func AsAuthError(err error) (*AuthError, bool) {
	var ae *AuthError
	if errors.As(err, &ae) {
		return ae, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if ae, ok := AsAuthError(err); ok && ae.HTTPStatus > 0 {
		return ae.HTTPStatus
	}
	return http.StatusInternalServerError
}

var (
	ErrValidation              = newAuthError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrInvalidCredentials      = newAuthError(http.StatusUnauthorized, "invalid_credentials", "invalid credentials", nil)
	ErrUnauthorized            = newAuthError(http.StatusUnauthorized, "unauthorized", "authentication required", nil)
	ErrInvalidRefreshToken     = newAuthError(http.StatusUnauthorized, "invalid_refresh_token", "invalid or expired refresh token", nil)
	ErrRefreshTokenReused      = newAuthError(http.StatusUnauthorized, "refresh_token_reused", "refresh token reuse detected; session family revoked", nil)
	ErrInvalidState            = newAuthError(http.StatusUnauthorized, "invalid_state", "invalid or expired OIDC state", nil)
	ErrInvalidPKCEVerifier     = newAuthError(http.StatusUnauthorized, "invalid_pkce_verifier", "PKCE code_verifier mismatch", nil)
	ErrOIDCTokenExchangeFailed = newAuthError(http.StatusUnauthorized, "oidc_token_exchange_failed", "OIDC token exchange failed", nil)
	ErrInvalidIDToken          = newAuthError(http.StatusUnauthorized, "invalid_id_token", "invalid OIDC id_token", nil)
	ErrInvalidTicketAudience   = newAuthError(http.StatusUnauthorized, "invalid_ticket_audience", "channel ticket audience mismatch", nil)
	ErrLocalAuthDisabled       = newAuthError(http.StatusForbidden, "local_auth_disabled", "local authentication is disabled on this instance", nil)
	ErrMemberQuotaExceeded     = newAuthError(http.StatusForbidden, "member_quota_exceeded", "channel member quota exceeded", nil)
	ErrSSOProviderNotFound     = newAuthError(http.StatusNotFound, "sso_provider_not_found", "SSO provider not found", nil)
	ErrDuplicateUser           = newAuthError(http.StatusConflict, "conflict", "user handle or email already exists", nil)
)
