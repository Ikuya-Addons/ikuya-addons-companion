// Package config reads the companion's user configuration.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Config is the user-editable companion configuration. Unknown JSON keys are ignored.
type Config struct {
	WowDir       string `json:"wowDir"`
	PreferredApp string `json:"preferredApp"`
	// CaptureMethod selects the strip capture method ("screen" or
	// "printwindow"); empty means the default. Validated by capture.New.
	CaptureMethod string `json:"captureMethod"`
}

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
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return c, nil
}
