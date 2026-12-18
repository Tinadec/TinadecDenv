package im

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

// IMError represents a structured RFC 9457 error produced by the im package.
type IMError struct {
	HTTPStatus int
	Code       string
	Message    string
	Err        error
}

func (e *IMError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *IMError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is allows errors.Is matching against sentinel IMErrors by Code.
func (e *IMError) Is(target error) bool {
	t, ok := target.(*IMError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *IMError) ToProblemDetails(requestID string) protocol.ProblemDetails {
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

func newIMError(status int, code, msg string, cause error) *IMError {
	return &IMError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

func AsIMError(err error) (*IMError, bool) {
	var ie *IMError
	if errors.As(err, &ie) {
		return ie, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if ie, ok := AsIMError(err); ok && ie.HTTPStatus > 0 {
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

func mapLicenseOrPermErr(err error) error {
	if err == nil {
		return nil
	}
	if le, ok := license.AsLicenseError(err); ok {
		return newIMError(le.HTTPStatus, le.Code, le.Message, err)
	}
	if pe, ok := perm.AsPermError(err); ok {
		return newIMError(pe.HTTPStatus, pe.Code, pe.Message, err)
	}
	return err
}

var (
	ErrValidation           = newIMError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrCannotFriendSelf     = newIMError(http.StatusBadRequest, "cannot_friend_self", "cannot send friend request to yourself", nil)
	ErrUnauthorized         = newIMError(http.StatusUnauthorized, "unauthorized", "authentication required", nil)
	ErrInvalidChannelSecret = newIMError(http.StatusUnauthorized, "invalid_channel_secret", "invalid channel secret", nil)
	ErrForbidden            = newIMError(http.StatusForbidden, "forbidden", "permission denied", nil)
	ErrUserBlocked          = newIMError(http.StatusForbidden, "user_blocked", "interaction blocked by user", nil)
	ErrFreeTierNoStorage    = newIMError(http.StatusForbidden, "free_tier_no_storage", "official free tier does not include cloud file storage", nil)
	ErrReadonlyExpired      = newIMError(http.StatusForbidden, "readonly_expired", "instance grace period expired; writes disabled", nil)
	ErrMemberQuotaExceeded  = newIMError(http.StatusForbidden, "member_quota_exceeded", "channel member quota exceeded", nil)
	ErrLicenseNotEntitled   = newIMError(http.StatusForbidden, "license_not_entitled", "channel plan is not entitled to an offline license", nil)
	ErrNotFound             = newIMError(http.StatusNotFound, "not_found", "resource not found", nil)
	ErrChannelNotFound      = newIMError(http.StatusNotFound, "channel_not_found", "channel not found", nil)
	ErrConversationNotFound = newIMError(http.StatusNotFound, "conversation_not_found", "conversation not found", nil)
	ErrMessageNotFound      = newIMError(http.StatusNotFound, "message_not_found", "message not found", nil)
	ErrAttachmentNotFound   = newIMError(http.StatusNotFound, "attachment_not_found", "attachment not found", nil)
	ErrInvalidInvite        = newIMError(http.StatusNotFound, "invalid_invite", "invite code is invalid", nil)
	ErrAgentNotFound        = newIMError(http.StatusNotFound, "agent_not_found", "agent profile not found", nil)
	ErrWorkItemNotFound     = newIMError(http.StatusNotFound, "work_item_not_found", "work item not found", nil)
	ErrConflict             = newIMError(http.StatusConflict, "conflict", "resource conflict", nil)
	ErrSingletonLocked      = newIMError(http.StatusConflict, "singleton_channel_locked", "selfhost instance already bound to a single channel", nil)
	ErrNotActivated         = newIMError(http.StatusConflict, "not_activated", "selfhost instance has not been activated", nil)
	ErrAgentDisabled        = newIMError(http.StatusConflict, "agent_disabled", "agent is disabled", nil)
	ErrDeviceNotRegistered  = newIMError(http.StatusConflict, "device_not_registered", "worker device is not registered", nil)
	ErrLoopGuardCycle       = newIMError(http.StatusConflict, "loop_guard_cycle_detected", "delegation loop detected in execution ancestry", nil)
	ErrLoopGuardMaxDepth    = newIMError(http.StatusConflict, "loop_guard_max_depth", "delegation chain exceeds maximum allowed depth", nil)
	ErrInviteExpired        = newIMError(http.StatusGone, "invite_expired", "invite has expired or reached maximum uses", nil)
	ErrPayloadTooLarge      = newIMError(http.StatusRequestEntityTooLarge, "payload_too_large", "payload exceeds maximum allowed size", nil)
)
