package rtc

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

// Error represents a structured RFC 9457 domain error produced by the rtc package.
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

// Is allows errors.Is matching against sentinel rtc Errors by Code.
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
	var re *Error
	if errors.As(err, &re) {
		return re, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if re, ok := AsError(err); ok && re.HTTPStatus > 0 {
		return re.HTTPStatus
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
	ErrValidation           = newError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrUnauthorized         = newError(http.StatusUnauthorized, "unauthorized", "authentication required", nil)
	ErrForbidden            = newError(http.StatusForbidden, "forbidden", "permission denied", nil)
	ErrTurnNotEntitled      = newError(http.StatusForbidden, "turn_not_entitled", "channel plan is not entitled to TURN relay", nil)
	ErrUnsupportedMode      = newError(http.StatusForbidden, "rtc_sfu_unsupported", "SFU is disabled in this host mode", nil)
	ErrRoomNotFound         = newError(http.StatusNotFound, "rtc_room_not_found", "RTC room not found", nil)
	ErrConversationNotFound = newError(http.StatusNotFound, "conversation_not_found", "conversation not found", nil)
	ErrNotActivated          = newError(http.StatusConflict, "not_activated", "selfhost instance has not been activated", nil)
	ErrConflict              = newError(http.StatusConflict, "conflict", "resource conflict", nil)
	ErrTurnNotConfigured     = newError(http.StatusServiceUnavailable, "turn_not_configured", "TURN relay server is not configured", nil)
	ErrMeetingNotFound       = newError(http.StatusNotFound, "rtc_meeting_not_found", "meeting not found", nil)
	ErrNoteNotFound          = newError(http.StatusNotFound, "rtc_meeting_note_not_found", "meeting note not found", nil)
	ErrSTTNotConfigured      = newError(http.StatusServiceUnavailable, "stt_not_configured", "speech-to-text endpoint is not configured", nil)
	ErrProviderNotConfigured = newError(http.StatusServiceUnavailable, "rtc_provider_not_configured", "selected RTC provider is not configured", nil)
	ErrSSRFBlocked           = newError(http.StatusBadRequest, "ssrf_blocked", "URL is blocked by SSRF security policy", nil)
)
