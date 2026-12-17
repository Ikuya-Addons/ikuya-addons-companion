// Package config reads the companion's user configuration.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// Config is the user-editable companion configuration. Unknown JSON keys are ignored on Load and preserved on Save.
type Config struct {
	WowDir       string `json:"wowDir"`
	PreferredApp string `json:"preferredApp"`
	// CaptureMethod selects the strip capture method ("screen" or
	// "printwindow"); empty means the default. Validated by capture.New.
	CaptureMethod string `json:"captureMethod"`
	// AutoUpdate lets the companion check for and install its own updates. It
	// covers the companion only; the two addons have their own switches.
	AutoUpdate bool `json:"autoUpdate"`
	// AutoUpdateAddon lets the companion replace the WoWify addon with a newer
	// release by itself. Off by default.
	AutoUpdateAddon bool `json:"autoUpdateAddon"`
	// AutoUpdateFullPlayer lets the companion replace the Full Player addon with
	// a newer release by itself. Off by default.
	AutoUpdateFullPlayer bool `json:"autoUpdateFullPlayer"`
	// Appearance is "system", "night" or "day"; empty means "system".
	// See NormalAppearance.
	Appearance string `json:"appearance"`
	// SetupDone records that the first-run setup has been completed.
	SetupDone bool `json:"setupDone"`
	// NotifiedVersion is the release the user was last told about by a
	// notification, so a restart does not announce it again.
	NotifiedVersion string `json:"notifiedVersion"`
	// Spicetify turns on the optional link to Spotify through its Spicetify
	// extension. Off by default.
	Spicetify bool `json:"spicetify"`
	// SpicetifyTokenHash is the SHA-256 hex of the paired extension's token,
	// empty when nothing is paired.
	SpicetifyTokenHash string `json:"spicetifyTokenHash"`
	// OnlineLyrics lets the companion look a song's lyrics up on lrclib.net,
	// which is sent the song's title, artist, album and length. Off by default.
	OnlineLyrics bool `json:"onlineLyrics"`
	// NoPictureCache stops the companion keeping playlist, album and song
	// pictures on disk between runs. Off by default: pictures are kept.
	NoPictureCache bool `json:"noPictureCache,omitempty"`
	// FullPlayer is still written for older companions; nothing is decided from
	// it any more. Off by default.
	FullPlayer bool `json:"fullPlayer"`
	// SpotifyClientID is the Client ID of the Spotify app the player made for
	// the account connection. It is public, not a secret; the login itself
	// lives in the Windows Credential Manager, never here.
	SpotifyClientID string `json:"spotifyClientId"`
	// SpotifyFollow is which playback the account connection follows: "pc" (or
	// empty) for the Spotify app on this PC, "any" for any device or app. See
	// NormalFollow.
	SpotifyFollow string `json:"spotifyFollow"`
	// SpotifyDirect turns on the direct Spotify connection: the companion starts
	// the Spotify app itself and runs the extension in it. Off by default.
	SpotifyDirect bool `json:"spotifyDirect"`
	// SpotifyDirectNoAutoReopen is the opposite of the setting the player sees,
	// so that a config without the key means "reopen automatically". See
	// DirectAutoReopen.
	SpotifyDirectNoAutoReopen bool `json:"spotifyDirectNoAutoReopen"`
	// NotificationsOff is the opposite of the setting the player sees, so that a
	// config without the key means "send Windows notifications". See
	// Notifications.
	NotificationsOff bool `json:"notificationsOff"`
	// SpicetifyAutoUpdate lets the companion update or re-apply Spicetify by
	// itself while nothing is playing. Off by default.
	SpicetifyAutoUpdate bool `json:"spicetifyAutoUpdate"`
	// SpicetifyByWoWify records that the companion installed Spicetify into a
	// folder that held none, which is what allows Remove to delete the folders.
	SpicetifyByWoWify bool `json:"spicetifyByWoWify"`
	// SpicetifySeenConnected records that the Spicetify extension connected at
	// some time since the companion last applied or removed Spicetify.
	SpicetifySeenConnected bool `json:"spicetifySeenConnected"`
	// SpicetifyNotifiedVersion is the Spicetify release the player was last told
	// about by a notification.
	SpicetifyNotifiedVersion string `json:"spicetifyNotifiedVersion"`
	// SpotifyMode is how the companion reaches Spotify: "native", "spicetify" or
	// "account". Empty means it was never chosen; see Mode and MigrateMode.
	SpotifyMode string `json:"spotifyMode"`
}

// The ways the companion can reach Spotify. Only the picked one runs.
const (
	ModeNative    = "native"
	ModeSpicetify = "spicetify"
	ModeAccount   = "account"
)

// NormalMode maps s to one of the three modes. Matching is case-insensitive and
// ignores surrounding space; anything else, including empty, becomes "native".
func NormalMode(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case ModeSpicetify:
		return ModeSpicetify
	case ModeAccount:
		return ModeAccount
	default:
		return ModeNative
	}
}

// Mode is the Spotify mode in force.
func (c Config) Mode() string { return NormalMode(c.SpotifyMode) }

// DirectOn reports whether the direct connection is in use: the mode is Native
// and the player has connected it. SpotifyDirect is left alone when another mode
// is picked, so coming back needs no second read of the terms.
func (c Config) DirectOn() bool { return c.Mode() == ModeNative && c.SpotifyDirect }

// SpicetifyOn reports whether the Spicetify mode is picked.
func (c Config) SpicetifyOn() bool { return c.Mode() == ModeSpicetify }

// AccountOn reports whether the Spotify Dev App mode is picked.
func (c Config) AccountOn() bool { return c.Mode() == ModeAccount }

// MigrateMode is the mode for a settings file written before the mode existed:
// the direct connection if it was on, else Spicetify if it was on, else the
// account if a login is stored, else native. signedIn says a login is stored.
func MigrateMode(c Config, signedIn bool) string {
	switch {
	case c.SpotifyDirect:
		return ModeNative
	case c.Spicetify:
		return ModeSpicetify
	case signedIn:
		return ModeAccount
	default:
		return ModeNative
	}
}

// MigrateAutoUpdate gives a settings file from before updating was chosen per
// part its two new switches, once: when AutoUpdate is on and the file at path has
// neither autoUpdateAddon nor autoUpdateFullPlayer as a key, both parts come on
// and the second result is true. Any key present means the player has chosen.
// A missing file changes nothing. A file that cannot be read, or is not a JSON
// object, changes nothing either, and the error says why: what the player chose
// is not known, so the switches stay off. A leading BOM is ignored.
func MigrateAutoUpdate(path string, c Config) (Config, bool, error) {
	if !c.AutoUpdate || path == "" {
		return c, false, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return c, false, nil
		}
		return c, false, fmt.Errorf("read the settings to carry the update switch over: %w", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}), &keys); err != nil {
		return c, false, fmt.Errorf("read the settings to carry the update switch over: %w", err)
	}
	_, hasAddon := keys["autoUpdateAddon"]
	_, hasPlayer := keys["autoUpdateFullPlayer"]
	if hasAddon || hasPlayer {
		return c, false, nil
	}
	c.AutoUpdateAddon, c.AutoUpdateFullPlayer = true, true
	return c, true, nil
}

// Notifications reports whether the companion may send Windows notifications.
// On unless the player turned it off.
func (c Config) Notifications() bool { return !c.NotificationsOff }

// DirectAutoReopen reports whether the companion may restart Spotify by itself
// when a Spotify it did not start is running and nothing is playing. On unless
// the player turned it off.
func (c Config) DirectAutoReopen() bool { return !c.SpotifyDirectNoAutoReopen }

// NormalFollow maps s to "pc" or "any". Matching is case-insensitive and
// ignores surrounding space; anything else, including empty, becomes "pc".
func NormalFollow(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), "any") {
		return "any"
	}
	return "pc"
}

// NormalAppearance maps s to one of "system", "night" or "day". Matching is
// case-insensitive and ignores surrounding space; anything else, including
// empty, becomes "system".
func NormalAppearance(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "night":
		return "night"
	case "day":
		return "day"
	default:
		return "system"
	}
}

// renameFile is os.Rename; tests replace it to make the final step of Save fail.
var renameFile = os.Rename

// DefaultPath returns %APPDATA%\WoWify\config.json, or "" when no per-user
// config directory is available. Callers treat "" as "no config file".
func DefaultPath() string {
	dir := os.Getenv("APPDATA")
	if dir == "" {
		d, err := os.UserConfigDir()
		if err != nil || d == "" {
			return ""
		}
		dir = d
	}
	return filepath.Join(dir, "WoWify", "config.json")
}

// Load reads path. A missing file or an empty path yields the zero Config and
// no error. A leading UTF-8 BOM is ignored.
func Load(path string) (Config, error) {
	if path == "" {
		return Config{}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Config{}, nil
		}
		return Config{}, err
	}
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		keepBad(path)
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	c.Appearance = NormalAppearance(c.Appearance)
	return c, nil
}

// keepBad copies an unreadable config file to path+".bad", replacing an older
// copy, so the next Save does not destroy the only record of the user's
// settings. It is best effort: failures are ignored.
func keepBad(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	_ = os.WriteFile(path+".bad", b, 0o600)
}

// Exists reports whether path names an existing file.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Save writes c to path atomically. The file is first written to a temporary
// file in the same directory, then renamed over path, so a failure leaves the
// previous file intact. The directory is created if needed. Keys in an existing
// file that are not Config fields are kept.
func Save(path string, c Config) error {
	if path == "" {
		return errors.New("config: no path to save to")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	merged := map[string]json.RawMessage{}
	if old, err := os.ReadFile(path); err == nil {
		old = bytes.TrimPrefix(old, []byte{0xEF, 0xBB, 0xBF})
		// An unreadable or non-object file is replaced rather than blocking the save.
		_ = json.Unmarshal(old, &merged)
		if merged == nil {
			merged = map[string]json.RawMessage{}
		}
	}
	fields, err := json.Marshal(c)
	if err != nil {
		return err
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(fields, &known); err != nil {
		return err
	}
	maps.Copy(merged, known)
	out, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')

	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename has succeeded

	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return renameFile(tmpName, path)
}
