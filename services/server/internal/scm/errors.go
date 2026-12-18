package scm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

// Error represents a structured RFC 9457 domain error produced by the scm package.
type Error struct {
	HTTPStatus int
	Code       string
	Message    string
	Details    map[string]any
	Err        error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *Error) ToProblemDetails(requestID string) protocol.ProblemDetails {
	typ := "https://tinadec.dev/errors/" + e.Code
	title := e.Code
	status := int32(e.HTTPStatus)
	detail := e.Message
	detMap := map[string]json.RawMessage{}
	for k, v := range e.Details {
		if raw, err := json.Marshal(v); err == nil {
			detMap[k] = raw
		}
	}
	return protocol.ProblemDetails{
		Code:      e.Code,
		Message:   e.Message,
		Details:   detMap,
		RequestID: requestID,
		Type:      &typ,
		Title:     &title,
		Status:    &status,
		Detail:    &detail,
	}
}

func newError(status int, code, msg string, cause error) *Error {
	return &Error{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

func AsError(err error) (*Error, bool) {
	var se *Error
	if errors.As(err, &se) {
		return se, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if se, ok := AsError(err); ok && se.HTTPStatus > 0 {
		return se.HTTPStatus
	}
	if le, ok := license.AsLicenseError(err); ok && le.HTTPStatus > 0 {
		return le.HTTPStatus
	}
	if pe, ok := perm.AsPermError(err); ok && pe.HTTPStatus > 0 {
		return pe.HTTPStatus
	}
	return http.StatusInternalServerError
}

var (
	ErrValidation              = newError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrUnauthorized            = newError(http.StatusUnauthorized, "unauthorized", "authentication required", nil)
	ErrInvalidWebhookSignature = newError(http.StatusUnauthorized, "invalid_webhook_signature", "invalid SCM webhook signature or token", nil)
	ErrForbidden               = newError(http.StatusForbidden, "forbidden", "permission denied", nil)
	ErrReadonlyExpired         = newError(http.StatusForbidden, "readonly_expired", "instance grace period expired; writes disabled", nil)
	ErrNotFound                = newError(http.StatusNotFound, "not_found", "resource not found", nil)
	ErrConnectionNotFound      = newError(http.StatusNotFound, "scm_connection_not_found", "SCM connection not found", nil)
	ErrNotActivated            = newError(http.StatusConflict, "not_activated", "channel not initialized", nil)
	ErrConflict                = newError(http.StatusConflict, "conflict", "resource conflict", nil)
	ErrUpstreamFailed          = newError(http.StatusBadGateway, "scm_upstream_failed", "upstream SCM API request failed", nil)
)
