package protocol

import "strings"

// NormalizeClientKind maps canonical and legacy client_kind identifiers
// ("pwa_wasm" -> "web", "desktop_aot" -> "mygo_desktop") into the unified
// ClientKind enum. Returns ("", false) when the value is unrecognized.
func NormalizeClientKind(raw ClientKind) (ClientKind, bool) {
	switch strings.ToLower(strings.TrimSpace(string(raw))) {
	case string(ClientKindWeb), "pwa_wasm":
		return ClientKindWeb, true
	case string(ClientKindMygoDesktop), "desktop_aot":
		return ClientKindMygoDesktop, true
	case string(ClientKindMygoMobile):
		return ClientKindMygoMobile, true
	default:
		return "", false
	}
}
