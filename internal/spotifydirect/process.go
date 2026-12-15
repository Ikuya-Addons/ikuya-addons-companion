package spotifydirect

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SpotifyExe returns the desktop build of Spotify, %APPDATA%\Spotify\Spotify.exe,
// when it exists.
func SpotifyExe() (path string, ok bool) {
	appdata := os.Getenv("APPDATA")
	if appdata == "" {
		return "", false
	}
	p := filepath.Join(appdata, "Spotify", "Spotify.exe")
	if fi, err := os.Stat(p); err != nil || fi.IsDir() {
		return "", false
	}
	return p, true
}

// StoreBuild reports whether Spotify is installed from the Microsoft Store
// (whose app cannot be started with debugging switches) and not as the desktop
// build.
func StoreBuild() bool {
	if _, ok := SpotifyExe(); ok {
		return false
	}
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(local, "Packages"))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "SpotifyAB.SpotifyMusic_") {
			return true
		}
	}
	return false
}

// Launcher starts and stops the Spotify desktop app. Every process it looks at
// or ends is matched by its full image path.
type Launcher interface {
	// Running returns the ids of the processes whose full image path equals
	// exe (compared without regard to case).
	Running(exe string) ([]uint32, error)
	// Close asks the processes of exe to close their windows, waits up to
	// graceful, then terminates what remains and waits (at most five seconds)
	// until none is left.
	Close(exe string, graceful time.Duration) error
	// Start runs exe with its DevTools protocol on two private pipes and
	// returns the parent's ends: r reads what the app writes, w writes what
	// the app reads. wait returns when the process has exited; it must be
	// called exactly once, because it releases the process handle.
	Start(exe string) (r io.ReadCloser, w io.WriteCloser, wait func() error, err error)
	// StartPlain runs exe the ordinary way: no arguments, no pipes, attached to
	// nothing, and not waited for. It returns once the process has started.
	StartPlain(exe string) error
}

// pipeArgs are the command-line switches that give a Chromium-based app its
// DevTools protocol on inherited pipe handles instead of a port. read is the
// handle the app reads, write the one it writes.
func pipeArgs(read, write uintptr) []string {
	return []string{
		"--remote-debugging-pipe",
		fmt.Sprintf("--remote-debugging-io-pipes=%d,%d", read, write),
	}
}
