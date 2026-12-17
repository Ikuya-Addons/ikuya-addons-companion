// Package wow locates the game window and the addon folder. It never opens a
// handle to the game process.
//
// Window.Strip is in physical screen pixels and is only correct when the
// process is per-monitor DPI aware: the program's main must call
// SetProcessDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2,
// i.e. -4) once before Windows(). This package deliberately does not.
package wow

import (
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
)

var (
	// ErrNoInstall means no candidate yielded a _forever_ game folder.
	ErrNoInstall = errors.New("wow: no World of Warcraft: Forever install found")
	// ErrNoAddon means an install was found but Interface\AddOns\WoWify is missing.
	ErrNoAddon = errors.New("wow: install found but the WoWify addon folder is missing")
	// ErrNotAnInstall means the folder has no _forever_ game folder.
	ErrNotAnInstall = errors.New("this folder does not contain World of Warcraft: Forever")
)

const (
	gameDir = "_forever_"
	// stripCellPx is a cell's edge in physical pixels. internal/capture has the
	// same number as CellSize; it cannot be shared because capture imports this
	// package.
	stripCellPx = 2
	stripCols   = link.StripCells * stripCellPx
	stripRows   = stripCellPx
)

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// gameRoot returns the _forever_ folder for a candidate root, if it exists.
func gameRoot(root string) (string, bool) {
	if root == "" {
		return "", false
	}
	root = filepath.Clean(root)
	if strings.EqualFold(filepath.Base(root), gameDir) {
		return root, isDir(root)
	}
	g := filepath.Join(root, gameDir)
	return g, isDir(g)
}

// isWowDisplayName reports whether an "Apps & features" entry is a World of
// Warcraft flavour ("World of Warcraft", "World of Warcraft Classic Era", ...).
func isWowDisplayName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "world of warcraft")
}

// hasForever reports whether an install folder holds the Forever client.
func hasForever(root string) bool {
	_, ok := gameRoot(root)
	return ok
}

// pickInstall chooses among recorded install folders: the first that holds
// the Forever client, else the first one (so the caller can still say the
// game is installed but the addon is not).
func pickInstall(cands []string, has func(string) bool) (string, bool) {
	for _, c := range cands {
		if has(c) {
			return c, true
		}
	}
	if len(cands) > 0 {
		return cands[0], true
	}
	return "", false
}

// ValidateInstall returns nil when root is a World of Warcraft install folder
// (or the _forever_ folder itself) and ErrNotAnInstall otherwise.
func ValidateInstall(root string) error {
	if !hasForever(root) {
		return ErrNotAnInstall
	}
	return nil
}

// DetectInstall returns cfg.WowDir when it is a valid install, else the first
// valid folder from lookups.
func DetectInstall(cfg config.Config, lookups ...func() (string, bool)) (string, bool) {
	if cfg.WowDir != "" && ValidateInstall(cfg.WowDir) == nil {
		return cfg.WowDir, true
	}
	for _, l := range lookups {
		if l == nil {
			continue
		}
		if p, ok := l(); ok && ValidateInstall(p) == nil {
			return p, true
		}
	}
	return "", false
}

// AddonDirFor returns the WoWify addon folder under root. It validates root and
// does not require the addon folder to exist.
func AddonDirFor(root string) (string, error) {
	g, ok := gameRoot(root)
	if !ok {
		return "", ErrNotAnInstall
	}
	return filepath.Join(g, "Interface", "AddOns", "WoWify"), nil
}

// FullPlayerDirFor returns the folder of the optional WoWify_FullPlayer addon
// under root. It validates root and does not require the folder to exist.
func FullPlayerDirFor(root string) (string, error) {
	g, ok := gameRoot(root)
	if !ok {
		return "", ErrNotAnInstall
	}
	return filepath.Join(g, "Interface", "AddOns", "WoWify_FullPlayer"), nil
}

// ResolveAddonDir returns the linkdata path under the first candidate install
// (config, then each lookup) that has Interface\AddOns\WoWify. It creates nothing.
func ResolveAddonDir(cfg config.Config, lookups ...func() (string, bool)) (string, error) {
	var cands []string
	if cfg.WowDir != "" {
		cands = append(cands, cfg.WowDir)
	}
	for _, l := range lookups {
		if l == nil {
			continue
		}
		if p, ok := l(); ok && p != "" {
			cands = append(cands, p)
		}
	}
	found := false
	for _, c := range cands {
		g, ok := gameRoot(c)
		if !ok {
			continue
		}
		found = true
		addon := filepath.Join(g, "Interface", "AddOns", "WoWify")
		if isDir(addon) {
			return filepath.Join(addon, "linkdata"), nil
		}
	}
	if found {
		return "", ErrNoAddon
	}
	return "", ErrNoInstall
}

// stripInClient returns the strip rectangle in client coordinates: the
// bottom-left 48x2 physical pixels. ok is false if the client is too small.
func stripInClient(clientW, clientH int) (image.Rectangle, bool) {
	if clientW < stripCols || clientH < stripRows {
		return image.Rectangle{}, false
	}
	return image.Rect(0, clientH-stripRows, stripCols, clientH), true
}

// screenStrip returns the strip in screen coordinates for a client area of the
// given size whose top-left is at origin in screen coordinates.
func screenStrip(clientW, clientH int, origin image.Point) (image.Rectangle, bool) {
	r, ok := stripInClient(clientW, clientH)
	if !ok {
		return image.Rectangle{}, false
	}
	return r.Add(origin), true
}

// Window is a visible top-level game window.
type Window struct {
	HWND uintptr
	// Strip is the screen rectangle of the 48x2 strip; zero when Minimized.
	Strip image.Rectangle
	// Minimized is set when the client rectangle is empty or smaller than the
	// strip, which is what a minimised window reports. It is the only signal
	// used: no placement or iconic query is made.
	Minimized bool
}

// makeWindow builds a Window from a client area of the given size whose
// top-left is at origin in screen coordinates.
func makeWindow(hwnd uintptr, clientW, clientH int, origin image.Point) Window {
	s, ok := screenStrip(clientW, clientH, origin)
	if !ok {
		return Window{HWND: hwnd, Minimized: true}
	}
	return Window{HWND: hwnd, Strip: s}
}
