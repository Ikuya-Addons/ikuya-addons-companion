// Package spicetifycli finds, runs, downloads and unpacks the Spicetify
// command-line program. It never starts a shell: the program is started by
// full path with constant arguments.
package spicetifycli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Kind says where a Spicetify command-line program was found.
type Kind int

const (
	// None means no Spicetify program was found.
	None Kind = iota
	// Managed means the exe is in the official folder, where the companion can
	// update it.
	Managed
	// External means the exe was found on PATH only; the companion leaves it
	// alone.
	External
)

// Install is a located Spicetify command-line program.
type Install struct {
	Kind Kind
	Exe  string // full path of spicetify.exe; empty for None
	Dir  string // folder holding Exe; empty for None
}

const exeName = "spicetify.exe"

// OfficialDir is where Spicetify's own installer puts the program:
// %LOCALAPPDATA%\spicetify.
func OfficialDir() (string, bool) {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return "", false
	}
	return filepath.Join(local, "spicetify"), true
}

// Locate finds Spicetify: the official folder first, then PATH.
func Locate() Install {
	return locateIn(os.Getenv("LOCALAPPDATA"), os.Getenv("PATH"))
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func locateIn(localAppData, pathEnv string) Install {
	if localAppData != "" {
		dir := filepath.Join(localAppData, "spicetify")
		if exe := filepath.Join(dir, exeName); isFile(exe) {
			return Install{Kind: Managed, Exe: exe, Dir: dir}
		}
	}
	if p := findOnPath(pathEnv); p != "" {
		return Install{Kind: External, Exe: p, Dir: filepath.Dir(p)}
	}
	return Install{}
}

// findOnPath looks for a regular file named exactly spicetify.exe in the
// absolute folders of a PATH-style list. Nothing else is taken for Spicetify:
// not a .cmd or .bat shim, which would be run through a shell, and not a
// relative folder, which would depend on the working directory.
func findOnPath(pathEnv string) string {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir = strings.Trim(dir, `"`); dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		if p := filepath.Join(dir, exeName); isFile(p) {
			return p
		}
	}
	return ""
}

var versionPattern = regexp.MustCompile(`\d+\.\d+\.\d+`)

// Version asks the program for its version (`-v`) and returns the first
// X.Y.Z in the output.
func Version(ctx context.Context, r Runner, exe string) (string, error) {
	out, _, err := r.Run(ctx, exe, "-v")
	if err != nil {
		return "", err
	}
	if v := versionPattern.FindString(Clean(out)); v != "" {
		return v, nil
	}
	return "", errors.New("could not read the Spicetify version")
}

// localAbs reports whether p is an absolute, cleaned path on a local drive
// (not a network share or a device path).
func localAbs(p string) bool {
	return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p &&
		!strings.HasPrefix(p, `\`) && !strings.HasPrefix(p, "//")
}

// UserData returns Spicetify's user data folder: SPICETIFY_CONFIG if set,
// else what `path userdata` names if that is an existing folder, else
// %APPDATA%\spicetify.
func UserData(ctx context.Context, r Runner, exe string) string {
	if v := os.Getenv("SPICETIFY_CONFIG"); localAbs(v) {
		return v
	}
	return userDataFrom(ctx, r, exe, os.Getenv("APPDATA"))
}

// userDataFrom is UserData without the environment: what `path userdata`
// names if that is an existing local folder, else <appData>\spicetify.
func userDataFrom(ctx context.Context, r Runner, exe, appData string) string {
	if out, _, err := r.Run(ctx, exe, "path", "userdata"); err == nil {
		for line := range strings.SplitSeq(Clean(out), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if localAbs(line) {
				if fi, serr := os.Stat(line); serr == nil && fi.IsDir() {
					return line
				}
			}
			break
		}
	}
	return filepath.Join(appData, "spicetify")
}

// SpotifyInstalled reports whether a desktop Spotify is installed: the
// installer build at %APPDATA%\Spotify\Spotify.exe or the Store build's
// package folder.
func SpotifyInstalled() bool {
	if roaming := os.Getenv("APPDATA"); roaming != "" && isFile(filepath.Join(roaming, "Spotify", "Spotify.exe")) {
		return true
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		m, _ := filepath.Glob(filepath.Join(local, "Packages", "SpotifyAB.SpotifyMusic_*"))
		return len(m) > 0
	}
	return false
}
