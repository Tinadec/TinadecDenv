package perm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/protocol"
)

// PermError represents a structured RFC 9457 error produced by the perm package.
type PermError struct {
	HTTPStatus int
	Code       string
	Message    string
	Err        error
}

func (e *PermError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *PermError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *PermError) Is(target error) bool {
	t, ok := target.(*PermError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *PermError) ToProblemDetails(requestID string) protocol.ProblemDetails {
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

func newPermError(status int, code, msg string, cause error) *PermError {
	return &PermError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

func AsPermError(err error) (*PermError, bool) {
	var pe *PermError
	if errors.As(err, &pe) {
		return pe, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if pe, ok := AsPermError(err); ok && pe.HTTPStatus > 0 {
		return pe.HTTPStatus
	}
	return http.StatusInternalServerError
}

var (
	ErrForbidden           = newPermError(http.StatusForbidden, "forbidden", "permission denied", nil)
	ErrValidation          = newPermError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrNotFound            = newPermError(http.StatusNotFound, "not_found", "resource not found", nil)
	ErrAgentNotFound       = newPermError(http.StatusNotFound, "agent_not_found", "agent profile not found", nil)
	ErrConflict            = newPermError(http.StatusConflict, "conflict", "resource conflict", nil)
	ErrAgentDisabled       = newPermError(http.StatusConflict, "agent_disabled", "agent is disabled", nil)
	ErrWorkerQuotaExceeded = newPermError(http.StatusForbidden, "worker_quota_exceeded", "worker device quota exceeded", nil)
	ErrReadonlyExpired     = newPermError(http.StatusForbidden, "readonly_expired", "instance grace period expired; writes disabled", nil)
)
