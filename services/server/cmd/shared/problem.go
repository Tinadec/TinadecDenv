package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type ctxKeyRequestID struct{}

// RequestIDMiddleware assigns or propagates X-Request-Id and stores it in context.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if reqID == "" || len(reqID) > 128 || strings.ContainsAny(reqID, "\r\n\x00") {
			reqID = protocol.NewID("req_")
		}
		w.Header().Set("X-Request-Id", reqID)
		ctx := context.WithValue(r.Context(), ctxKeyRequestID{}, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// GetRequestID retrieves the request ID from context or returns a freshly generated ID.
func GetRequestID(ctx context.Context) string {
	if ctx != nil {
		if id, ok := ctx.Value(ctxKeyRequestID{}).(string); ok && id != "" {
			return id
		}
	}
	return protocol.NewID("req_")
}

// HTTPError is a structured RFC 9457 error returned by HTTP layer middleware/handlers.
type HTTPError struct {
	HTTPStatus int
	Code       string
	Message    string
	Details    map[string]any
	Err        error
}

func NewHTTPError(status int, code, message string, details map[string]any, cause error) *HTTPError {
	return &HTTPError{
		HTTPStatus: status,
		Code:       code,
		Message:    message,
		Details:    details,
		Err:        cause,
	}
}

func (e *HTTPError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Code + ": " + e.Message + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *HTTPError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *HTTPError) ToProblemDetails(requestID string) protocol.ProblemDetails {
	typ := "https://tinadec.dev/errors/" + e.Code
	title := e.Code
	st := int32(e.HTTPStatus)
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
		Status:    &st,
		Detail:    &detail,
	}
}

type problemError interface {
	ToProblemDetails(requestID string) protocol.ProblemDetails
}

// WriteJSON serializes v as JSON without HTML escaping.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		WriteProblem(w, http.StatusInternalServerError, "internal_error", "failed to encode response", protocol.NewID("req_"), nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// WriteProblem writes an RFC 9457 ProblemDetails JSON response.
func WriteProblem(w http.ResponseWriter, status int, code, message, reqID string, details map[string]any) {
	if reqID == "" {
		reqID = protocol.NewID("req_")
	}
	w.Header().Set("X-Request-Id", reqID)
	pd := NewHTTPError(status, code, message, details, nil).ToProblemDetails(reqID)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(pd)
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// WriteProblemDetails inspects domain errors (auth, license, im, perm, work, gateway, HTTPError, store.Err*)
// and writes the corresponding RFC 9457 application/problem+json response.
func WriteProblemDetails(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	reqID := GetRequestID(r.Context())
	if hdrID := strings.TrimSpace(w.Header().Get("X-Request-Id")); hdrID != "" {
		reqID = hdrID
	} else {
		w.Header().Set("X-Request-Id", reqID)
	}

	var pe problemError
	if errors.As(err, &pe) {
		pd := pe.ToProblemDetails(reqID)
		status := http.StatusInternalServerError
		if pd.Status != nil && *pd.Status > 0 {
			status = int(*pd.Status)
		}
		if pd.Details == nil {
			pd.Details = map[string]json.RawMessage{}
		}
		pd.RequestID = reqID
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(pd)
		w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write(buf.Bytes())
		return
	}

	switch {
	case errors.Is(err, store.ErrNotFound):
		WriteProblem(w, http.StatusNotFound, "not_found", "resource not found", reqID, nil)
	case errors.Is(err, store.ErrDuplicate), errors.Is(err, store.ErrConflict):
		WriteProblem(w, http.StatusConflict, "conflict", "resource conflict", reqID, nil)
	case errors.Is(err, store.ErrSingletonLocked):
		WriteProblem(w, http.StatusConflict, "singleton_channel_locked", "selfhost instance is locked to a single channel", reqID, nil)
	case errors.Is(err, store.ErrMemberQuotaExceeded):
		WriteProblem(w, http.StatusForbidden, "member_quota_exceeded", "channel member quota exceeded", reqID, nil)
	case errors.Is(err, store.ErrWorkerQuotaExceeded):
		WriteProblem(w, http.StatusForbidden, "worker_quota_exceeded", "worker device quota exceeded", reqID, nil)
	case errors.Is(err, store.ErrDependencyCycle):
		WriteProblem(w, http.StatusConflict, "dependency_cycle_detected", "work item dependency cycle detected", reqID, nil)
	case errors.Is(err, store.ErrRefreshTokenReused):
		WriteProblem(w, http.StatusUnauthorized, "refresh_token_reused", "refresh token reuse detected", reqID, nil)
	case errors.Is(err, store.ErrInvalidRefreshToken):
		WriteProblem(w, http.StatusUnauthorized, "invalid_refresh_token", "invalid or expired refresh token", reqID, nil)
	case errors.Is(err, store.ErrPayloadTooLarge):
		WriteProblem(w, http.StatusRequestEntityTooLarge, "payload_too_large", "payload too large", reqID, nil)
	case errors.Is(err, store.ErrInviteExpired):
		WriteProblem(w, http.StatusGone, "invite_expired", "invite expired or exhausted", reqID, nil)
	case errors.Is(err, store.ErrUserBlocked):
		WriteProblem(w, http.StatusForbidden, "user_blocked", "user is blocked", reqID, nil)
	case errors.Is(err, store.ErrCannotFriendSelf):
		WriteProblem(w, http.StatusBadRequest, "cannot_friend_self", "cannot send friend request to yourself", reqID, nil)
	case errors.Is(err, store.ErrInvalidState):
		WriteProblem(w, http.StatusUnauthorized, "invalid_state", "invalid or expired state", reqID, nil)
	case errors.Is(err, store.ErrLeaseMismatch):
		WriteProblem(w, http.StatusConflict, "lease_mismatch", "lease token mismatch or expired", reqID, nil)
	case errors.Is(err, store.ErrUnsupportedMode):
		WriteProblem(w, http.StatusNotFound, "not_found", "operation unsupported in current host mode", reqID, nil)
	default:
		WriteProblem(w, http.StatusInternalServerError, "internal_error", "internal server error", reqID, nil)
	}
}
