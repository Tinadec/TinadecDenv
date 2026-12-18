package license

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/protocol"
)

// LicenseError represents a structured RFC 9457 error produced by the license package.
type LicenseError struct {
	HTTPStatus int
	Code       string
	Message    string
	Err        error
}

func (e *LicenseError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *LicenseError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *LicenseError) Is(target error) bool {
	t, ok := target.(*LicenseError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *LicenseError) ToProblemDetails(requestID string) protocol.ProblemDetails {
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

func newLicenseError(status int, code, msg string, cause error) *LicenseError {
	return &LicenseError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

func AsLicenseError(err error) (*LicenseError, bool) {
	var le *LicenseError
	if errors.As(err, &le) {
		return le, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if le, ok := AsLicenseError(err); ok && le.HTTPStatus > 0 {
		return le.HTTPStatus
	}
	return http.StatusInternalServerError
}

var (
	ErrReadonlyExpired          = newLicenseError(http.StatusForbidden, "readonly_expired", "instance grace period expired; instance is in read-only mode", nil)
	ErrSingletonChannelLocked   = newLicenseError(http.StatusConflict, "singleton_channel_locked", "selfhost instance already bound to a single channel", nil)
	ErrNotActivated             = newLicenseError(http.StatusConflict, "not_activated", "selfhost instance has not been activated", nil)
	ErrMemberQuotaExceeded      = newLicenseError(http.StatusForbidden, "member_quota_exceeded", "channel member quota exceeded", nil)
	ErrWorkerQuotaExceeded      = newLicenseError(http.StatusForbidden, "worker_quota_exceeded", "worker device quota exceeded", nil)
	ErrLicenseNotEntitled       = newLicenseError(http.StatusForbidden, "license_not_entitled", "channel plan is not entitled to an offline license", nil)
	ErrLicenseBindingMismatch   = newLicenseError(http.StatusForbidden, "license_binding_mismatch", "license channel_id or instance_pubkey_hex does not match this instance", nil)
	ErrLicenseExpired           = newLicenseError(http.StatusForbidden, "license_expired", "offline license has expired", nil)
	ErrInvalidLicenseSignature  = newLicenseError(http.StatusBadRequest, "invalid_license_signature", "invalid Ed25519 license signature", nil)
	ErrMalformedLicenseEnvelope = newLicenseError(http.StatusBadRequest, "malformed_license_envelope", "malformed .denv-license envelope or payload", nil)
	ErrOfficialSyncUnavailable  = newLicenseError(http.StatusBadRequest, "official_sync_unavailable", "official URL or channel secret is not configured", nil)
	ErrOfficialHeartbeatFailed  = newLicenseError(http.StatusBadGateway, "official_heartbeat_failed", "official license heartbeat failed", nil)
	ErrInvalidChannelSecret     = newLicenseError(http.StatusUnauthorized, "invalid_channel_secret", "invalid channel secret", nil)
	ErrValidation               = newLicenseError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrPubkeyOverrideForbidden  = newLicenseError(http.StatusForbidden, "license_pubkey_override_forbidden", "overriding the pinned official Ed25519 license public key is forbidden in production builds", nil)
	ErrClockRollbackDetected    = newLicenseError(http.StatusForbidden, "clock_rollback_detected", "system clock rollback exceeds 24-hour tolerance; grace period extension refused", nil)
)
