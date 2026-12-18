package shared

import (
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

// ServerVersion is the compile-time build version for denv-selfhost and denv-official.
// Override at build time with:
//
//	go build -ldflags="-s -w -X tinadec.dev/denv/server/cmd/shared.ServerVersion=1.2.3"
var ServerVersion = "0.1.0-dev"

// ResolvedServerVersion returns a non-empty normalized server_version string.
func ResolvedServerVersion() string {
	if v := strings.TrimSpace(ServerVersion); v != "" {
		return v
	}
	return "0.1.0-dev"
}

// ProtocolVersion returns the static wire/API protocol version matching contracts WireProtocolVersion.
func ProtocolVersion() int32 {
	return int32(protocol.WireProtocolVersion)
}
