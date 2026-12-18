package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

// NotifyError represents a structured RFC 9457 domain error produced by the notify package.
type NotifyError struct {
	HTTPStatus int
	Code       string
	Message    string
	Details    map[string]any
	Err        error
}

func (e *NotifyError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *NotifyError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *NotifyError) Is(target error) bool {
	t, ok := target.(*NotifyError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *NotifyError) ToProblemDetails(requestID string) protocol.ProblemDetails {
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

func newError(status int, code, msg string, cause error) *NotifyError {
	return &NotifyError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

func AsNotifyError(err error) (*NotifyError, bool) {
	var ne *NotifyError
	if errors.As(err, &ne) {
		return ne, true
	}
	return nil, false
}

func HTTPStatusOf(err error) int {
	if ne, ok := AsNotifyError(err); ok && ne.HTTPStatus > 0 {
		return ne.HTTPStatus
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
	ErrInvalidReplyToken       = newError(http.StatusBadRequest, "invalid_reply_token", "invalid or expired email reply token", nil)
	ErrUnauthorized            = newError(http.StatusUnauthorized, "unauthorized", "authentication required", nil)
	ErrInvalidWebhookSignature = newError(http.StatusUnauthorized, "invalid_webhook_signature", "invalid inbound email webhook signature or secret", nil)
	ErrForbidden               = newError(http.StatusForbidden, "forbidden", "permission denied", nil)
	ErrReadonlyExpired         = newError(http.StatusForbidden, "readonly_expired", "instance grace period expired; writes disabled", nil)
	ErrEmailApprovalBlocked    = newError(http.StatusForbidden, "email_approval_blocked", "high-risk approval gate decisions cannot be made via email; please open the Denv web or desktop client to approve or reject", nil)
	ErrInboundDisabled         = newError(http.StatusForbidden, "inbound_email_disabled", "inbound email webhook is disabled for this channel", nil)
	ErrSenderNotMember         = newError(http.StatusForbidden, "sender_not_channel_member", "email sender is not a member of the target channel", nil)
	ErrNotFound                = newError(http.StatusNotFound, "not_found", "resource not found", nil)
	ErrSMTPDeliveryFailed      = newError(http.StatusBadGateway, "smtp_delivery_failed", "SMTP email delivery failed", nil)
)
