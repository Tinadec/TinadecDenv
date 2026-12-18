package scm

import (
	"net/http"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

// verifyWebhookSignature delegates verification to the registered ScmProvider
// (zero hardcoded switch provider in service business logic).
func verifyWebhookSignature(reg *Registry, provider protocol.ScmProvider, secret string, hdr http.Header, rawBody []byte, nowMs int64, window time.Duration) error {
	if reg == nil {
		reg = DefaultRegistry()
	}
	p, ok := reg.Get(provider)
	if !ok {
		return ErrInvalidWebhookSignature
	}
	return p.VerifyWebhook(secret, hdr, rawBody, nowMs, window)
}
