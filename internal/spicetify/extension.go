package spicetify

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed extension/wowify.js
var extensionJS []byte

// extensionName is the one file this package ever writes into Spicetify's
// Extensions folder.
const extensionName = "wowify.js"

// ExtensionJS returns a copy of the extension the companion ships.
func ExtensionJS() []byte { return bytes.Clone(extensionJS) }

// ExtensionDir returns Spicetify's Extensions folder: under SPICETIFY_CONFIG
// when that is set, else under %APPDATA%\spicetify. It reports false when the
// folder does not exist, which is also what Spicetify not being installed
// looks like.
func ExtensionDir() (string, bool) {
	root := os.Getenv("SPICETIFY_CONFIG")
	if root == "" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			root = filepath.Join(appData, "spicetify")
		}
	}
	return extensionDirIn(root)
}

func extensionDirIn(root string) (string, bool) {
	if root == "" {
		return "", false
	}
	dir := filepath.Join(root, "Extensions")
	fi, err := os.Stat(dir)
	return dir, err == nil && fi.IsDir()
}

// Install writes the extension into the Extensions folder, replacing an older
// copy. It creates no folder.
func Install() error {
	dir, ok := ExtensionDir()
	return installIn(dir, ok)
}

// Remove deletes the extension; a missing file is not an error.
func Remove() error {
	dir, ok := ExtensionDir()
	return removeIn(dir, ok)
}

// Installed reports whether the extension file is there and whether it is the
// same as the embedded copy.
func Installed() (present, current bool) {
	dir, ok := ExtensionDir()
	return installedIn(dir, ok)
}

func installIn(dir string, ok bool) error {
	if !ok {
		return errors.New("Spicetify's Extensions folder was not found; install Spicetify first")
	}
	// Written beside the target and renamed over it, so Spotify never reads a
	// half-written file.
	tmp, err := os.CreateTemp(dir, extensionName+".*.tmp")
	if err != nil {
		return fmt.Errorf("spicetify: install extension: %w", err)
	}
	name := tmp.Name()
	_, err = tmp.Write(extensionJS)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, filepath.Join(dir, extensionName))
	}
	if err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("spicetify: install extension: %w", err)
	}
	return nil
}

func removeIn(dir string, ok bool) error {
	if !ok {
		return nil
	}
	if err := os.Remove(filepath.Join(dir, extensionName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("spicetify: remove extension: %w", err)
	}
	return nil
}

func installedIn(dir string, ok bool) (present, current bool) {
	if !ok {
		return false, false
	}
	data, err := os.ReadFile(filepath.Join(dir, extensionName))
	if err != nil {
		return false, false
	}
	return true, bytes.Equal(data, extensionJS)
}
