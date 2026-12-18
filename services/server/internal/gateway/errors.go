package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/work"
)

const (
	CloseCodeAuthTimeout  websocket.StatusCode = 4001
	CloseCodeBadFrame     websocket.StatusCode = 4002
	CloseCodeUnauthorized websocket.StatusCode = 4003
)

// GatewayError represents a structured RFC 9457 error produced by the gateway package.
type GatewayError struct {
	HTTPStatus int
	Code       string
	Message    string
	Err        error
}

func (e *GatewayError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s (%d): %s: %v", e.Code, e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

func (e *GatewayError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *GatewayError) Is(target error) bool {
	t, ok := target.(*GatewayError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

func (e *GatewayError) ToProblemDetails(requestID string) protocol.ProblemDetails {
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

func newGatewayError(status int, code, msg string, cause error) *GatewayError {
	return &GatewayError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		Err:        cause,
	}
}

type problemError interface {
	ToProblemDetails(requestID string) protocol.ProblemDetails
}

func toProblemDetails(err error, requestID string) protocol.ProblemDetails {
	if err == nil {
		return protocol.ProblemDetails{}
	}
	var ge *GatewayError
	if errors.As(err, &ge) {
		return ge.ToProblemDetails(requestID)
	}
	if we, ok := work.AsWorkError(err); ok {
		return we.ToProblemDetails(requestID)
	}
	if ie, ok := im.AsIMError(err); ok {
		return ie.ToProblemDetails(requestID)
	}
	if ae, ok := auth.AsAuthError(err); ok {
		return ae.ToProblemDetails(requestID)
	}
	if le, ok := license.AsLicenseError(err); ok {
		return le.ToProblemDetails(requestID)
	}
	if pe, ok := perm.AsPermError(err); ok {
		return pe.ToProblemDetails(requestID)
	}
	var pErr problemError
	if errors.As(err, &pErr) {
		pd := pErr.ToProblemDetails(requestID)
		if pd.Details == nil {
			pd.Details = map[string]json.RawMessage{}
		}
		if pd.RequestID == "" {
			pd.RequestID = requestID
		}
		return pd
	}
	return newGatewayError(http.StatusInternalServerError, "internal_error", err.Error(), err).ToProblemDetails(requestID)
}

var (
	ErrValidation     = newGatewayError(http.StatusBadRequest, "validation_error", "validation failed", nil)
	ErrUnauthorized   = newGatewayError(http.StatusUnauthorized, "unauthorized", "authentication required", nil)
	ErrForbidden      = newGatewayError(http.StatusForbidden, "forbidden", "permission denied", nil)
	ErrNotFound       = newGatewayError(http.StatusNotFound, "not_found", "resource not found", nil)
	ErrConflict       = newGatewayError(http.StatusConflict, "conflict", "resource conflict", nil)
	ErrNotImplemented = newGatewayError(http.StatusNotImplemented, "not_implemented", "handler not configured", nil)
)
