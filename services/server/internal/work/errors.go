package work

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

// WorkError represents a structured RFC 9457 error produced by the work package.
type WorkError struct {
	HTTPStatus int
	Code       string
	Message    string
	Err        error
}

func (e *WorkError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *WorkError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is allows errors.Is matching against sentinel WorkErrors by Code.
func (e *WorkError) Is(target error) bool {
	t, ok := target.(*WorkError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *WorkError) ToProblemDetails(requestID string) protocol.ProblemDetails {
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

func newWorkError(status int, code, msg string, cause error) *WorkError {
	return &WorkError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

func AsWorkError(err error) (*WorkError, bool) {
	var we *WorkError
	if errors.As(err, &we) {
		return we, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if we, ok := AsWorkError(err); ok && we.HTTPStatus > 0 {
		return we.HTTPStatus
	}
	if ie, ok := im.AsIMError(err); ok && ie.HTTPStatus > 0 {
		return ie.HTTPStatus
	}
	if le, ok := license.AsLicenseError(err); ok && le.HTTPStatus > 0 {
		return le.HTTPStatus
	}
	if pe, ok := perm.AsPermError(err); ok && pe.HTTPStatus > 0 {
		return pe.HTTPStatus
	}
	return http.StatusInternalServerError
}

func mapUpstreamErr(err error) error {
	if err == nil {
		return nil
	}
	if le, ok := license.AsLicenseError(err); ok {
		return newWorkError(le.HTTPStatus, le.Code, le.Message, err)
	}
	if pe, ok := perm.AsPermError(err); ok {
		return newWorkError(pe.HTTPStatus, pe.Code, pe.Message, err)
	}
	if ie, ok := im.AsIMError(err); ok {
		return newWorkError(ie.HTTPStatus, ie.Code, ie.Message, err)
	}
	return err
}

var (
	ErrValidation             = newWorkError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrForbidden              = newWorkError(http.StatusForbidden, "forbidden", "permission denied", nil)
	ErrReadonlyExpired        = newWorkError(http.StatusForbidden, "readonly_expired", "instance grace period expired; writes disabled", nil)
	ErrNotFound               = newWorkError(http.StatusNotFound, "not_found", "resource not found", nil)
	ErrWorkItemNotFound       = newWorkError(http.StatusNotFound, "work_item_not_found", "work item not found", nil)
	ErrConversationNotFound   = newWorkError(http.StatusNotFound, "conversation_not_found", "conversation not found", nil)
	ErrAgentNotFound          = newWorkError(http.StatusNotFound, "agent_not_found", "agent profile not found", nil)
	ErrConflict               = newWorkError(http.StatusConflict, "conflict", "resource conflict", nil)
	ErrAgentDisabled          = newWorkError(http.StatusConflict, "agent_disabled", "agent is disabled", nil)
	ErrDeviceNotRegistered    = newWorkError(http.StatusConflict, "device_not_registered", "worker device is not registered", nil)
	ErrDependencyCycle        = newWorkError(http.StatusConflict, "dependency_cycle_detected", "work item dependency cycle detected", nil)
	ErrApprovalAlreadyDecided = newWorkError(http.StatusConflict, "approval_already_decided", "approval request has already been decided", nil)
	ErrApprovalPending        = newWorkError(http.StatusConflict, "approval_pending", "execution cannot complete while approval is pending", nil)
	ErrApprovalRejected       = newWorkError(http.StatusConflict, "approval_rejected", "execution cannot complete after approval rejection", nil)
	ErrInvalidLease           = newWorkError(http.StatusForbidden, "invalid_lease", "execution lease_id or lease_token mismatch", nil)
	ErrLeaseExpired           = newWorkError(http.StatusConflict, "lease_expired", "execution lease has expired", nil)
)
