package sdk

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// PersistentState stores lightweight user preferences and session credentials
// across restarts of the native MyGo desktop/mobile client.
type PersistentState struct {
	ServerURL     string `json:"server_url"`
	AccessToken   string `json:"access_token,omitempty"`
	RefreshToken  string `json:"refresh_token,omitempty"`
	ChannelID     string `json:"channel_id,omitempty"`
	UserID        string `json:"user_id,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	Handle        string `json:"handle,omitempty"`
	ThemeMode     string `json:"theme_mode,omitempty"` // "light" | "dark"
	LastConvID    string `json:"last_conv_id,omitempty"`
}

// DefaultStatePath returns the OS-appropriate config file path for TinadecDenv.
func DefaultStatePath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "tinadec-denv", "mygo-client-state.json")
}

// LoadState reads PersistentState from disk (returning defaults if missing).
func LoadState(path string) PersistentState {
	if path == "" {
		path = DefaultStatePath()
	}
	st := PersistentState{
		ServerURL: DefaultOfficialHubURL,
		ThemeMode: "light",
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	if st.ServerURL == "" {
		st.ServerURL = DefaultOfficialHubURL
	}
	if st.ThemeMode != "dark" {
		st.ThemeMode = "light"
	}
	return st
}

// SaveState atomically persists PersistentState to disk with 0600 permissions.
func SaveState(path string, st PersistentState) error {
	if path == "" {
		path = DefaultStatePath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
