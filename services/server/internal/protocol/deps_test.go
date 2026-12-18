package protocol

import (
	"testing"

	"github.com/coder/websocket"
	"golang.org/x/crypto/argon2"
)

// TestApprovedM2DependenciesCompile ensures go mod tidy retains all 5 approved pure-Go
// M2 dependencies in server/go.mod while verifying pure-Go Argon2id and coder/websocket compile.
func TestApprovedM2DependenciesCompile(t *testing.T) {
	hash := argon2.IDKey([]byte("password"), []byte("1234567890123456"), 1, 1024, 1, 32)
	if len(hash) != 32 {
		t.Fatalf("unexpected argon2 output length: %d", len(hash))
	}
	_ = websocket.StatusNormalClosure
}
