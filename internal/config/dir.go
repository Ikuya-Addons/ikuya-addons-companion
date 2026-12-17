package config

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// The settings folder is %APPDATA%\IkuyaAddonCompanion. Releases before the
// rename kept it at %APPDATA%\WoWify; MigrateDir moves that one over, once, at
// start. Dir is the one answer to "where is the folder": the config, the log,
// the picture cache and the window's data all ask it.

const (
	moveAttempts = 5                      // a few tries over about two seconds
	moveDelay    = 500 * time.Millisecond // between two tries
)

// resolved is the folder MigrateDir chose; nil until it has run.
var resolved atomic.Pointer[string]

// renameFolder and sleepFor are os.Rename and time.Sleep; tests replace them.
var (
	renameFolder = os.Rename
	sleepFor     = time.Sleep
)

// appDataBase is %APPDATA%, or the user config directory, or "".
func appDataBase() string {
	if dir := os.Getenv("APPDATA"); dir != "" {
		return dir
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return d
}

// Dir returns the settings folder, or "" when no per-user folder is available.
// Before MigrateDir has run it is the new folder.
func Dir() string {
	if p := resolved.Load(); p != nil {
		return *p
	}
	base := appDataBase()
	if base == "" {
		return ""
	}
	return filepath.Join(base, brand.Short)
}

// MigrateDir decides the settings folder for this run, once, and returns the
// one log line worth writing about it ("" when there is nothing to say). Call
// it after the single-instance guard is held and before anything opens a file
// in the folder.
func MigrateDir() (note string) {
	dir, note := ChooseDir(appDataBase(), renameFolder, moveAttempts, moveDelay, sleepFor)
	if dir != "" {
		resolved.Store(&dir)
	}
	return note
}

// ChooseDir picks the settings folder under base:
//   - the new folder exists: it is used, the old one is left alone;
//   - else the old folder exists: it is renamed to the new name, trying up to
//     attempts times with delay between them (the previous copy may still be
//     closing and holding a file open); if that never works the old folder is
//     used for this run and note says so;
//   - else neither exists and the new folder is used (created when first written).
//
// Nothing is copied or deleted. note carries no path, so the log gains no
// user name.
func ChooseDir(base string, rename func(from, to string) error, attempts int, delay time.Duration,
	sleep func(time.Duration)) (dir, note string) {
	if base == "" {
		return "", ""
	}
	newDir := filepath.Join(base, brand.Short)
	oldDir := filepath.Join(base, brand.LegacyName)
	if _, err := os.Stat(newDir); err == nil {
		return newDir, ""
	}
	if fi, err := os.Stat(oldDir); err != nil || !fi.IsDir() {
		return newDir, ""
	}
	var last error
	for i := range max(attempts, 1) {
		if i > 0 {
			sleep(delay)
		}
		if last = rename(oldDir, newDir); last == nil {
			return newDir, "settings folder moved from " + brand.LegacyName + " to " + brand.Short
		}
	}
	return oldDir, "settings folder could not be moved yet (" + reason(last) + "); using the old one for this run"
}

// reason is err without the paths a failed rename carries.
func reason(err error) string {
	if le, ok := errors.AsType[*os.LinkError](err); ok {
		return le.Err.Error()
	}
	return err.Error()
}
