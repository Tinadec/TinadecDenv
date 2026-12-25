package sdk

import (
	"encoding/json"
	"os"
	"path/filepath"

	"tinadec.dev/denv/go-sdk/internal/atomicfile"
)

// SavedChannelEntry records an Official Cloud workspace or an Official-authorized
// self-hosted channel attached to the signed-in Official account.
type SavedChannelEntry struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	AvatarURL    string `json:"avatar_url,omitempty"`
	HostMode     string `json:"host_mode"` // "official" | "selfhost"
	ServerURL    string `json:"server_url"`
	ChannelID    string `json:"channel_id,omitempty"`
	SpaceID      string `json:"space_id,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
}

// PersistentState stores user preferences, Official Hub credentials, and
// Official-authorized channels across restarts of the native MyGo client.
type PersistentState struct {
	OfficialURL          string              `json:"official_url"`
	OfficialAccessToken  string              `json:"official_access_token,omitempty"`
	OfficialRefreshToken string              `json:"official_refresh_token,omitempty"`
	ServerURL            string              `json:"server_url,omitempty"`
	AccessToken          string              `json:"access_token,omitempty"`
	RefreshToken         string              `json:"refresh_token,omitempty"`
	ChannelID            string              `json:"channel_id,omitempty"`
	UserID               string              `json:"user_id,omitempty"`
	DeviceID             string              `json:"device_id,omitempty"` // Shared by Hub login, self-host handoff and reconnect.
	DisplayName          string              `json:"display_name,omitempty"`
	Handle               string              `json:"handle,omitempty"`
	ThemeMode            string              `json:"theme_mode,omitempty"` // "light" | "dark"
	ActiveEntryID        string              `json:"active_entry_id,omitempty"`
	LastConvID           string              `json:"last_conv_id,omitempty"`
	Channels             []SavedChannelEntry `json:"channels,omitempty"`
}

// DefaultStatePath returns the OS-appropriate config file path for TinadecDenv.
func DefaultStatePath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "tinadec-denv", "mygo-client-state.json")
}

// LoadState reads PersistentState from disk (returning official defaults if missing).
func LoadState(path string) PersistentState {
	if path == "" {
		path = DefaultStatePath()
	}
	st := PersistentState{
		OfficialURL: DefaultOfficialHubURL,
		ServerURL:   DefaultOfficialHubURL,
		ThemeMode:   "light",
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	defaults := st
	if json.Unmarshal(raw, &st) != nil {
		return defaults
	}
	if st.OfficialURL == "" {
		st.OfficialURL = DefaultOfficialHubURL
	}
	if st.ServerURL == "" {
		st.ServerURL = st.OfficialURL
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
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data)
}
