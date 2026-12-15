package spicetifycli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocateIn(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }

	t.Run("managed", func(t *testing.T) {
		local := t.TempDir()
		exe := filepath.Join(local, "spicetify", "spicetify.exe")
		touch(t, exe)
		got := locateIn(local, func(string) (string, error) { return `C:\elsewhere\spicetify.exe`, nil })
		want := Install{Kind: Managed, Exe: exe, Dir: filepath.Join(local, "spicetify")}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("external", func(t *testing.T) {
		local := t.TempDir()
		path := filepath.Join(t.TempDir(), "bin", "spicetify.exe")
		touch(t, path)
		got := locateIn(local, func(string) (string, error) { return path, nil })
		want := Install{Kind: External, Exe: path, Dir: filepath.Dir(path)}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("none", func(t *testing.T) {
		if got := locateIn(t.TempDir(), missing); got != (Install{Kind: None}) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("folder named spicetify.exe is not an install", func(t *testing.T) {
		local := t.TempDir()
		if err := os.MkdirAll(filepath.Join(local, "spicetify", "spicetify.exe"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := locateIn(local, missing); got.Kind != None {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("empty local app data", func(t *testing.T) {
		if got := locateIn("", missing); got.Kind != None {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestOfficialDir(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\x\AppData\Local`)
	dir, ok := OfficialDir()
	if !ok || dir != filepath.Join(`C:\Users\x\AppData\Local`, "spicetify") {
		t.Fatalf("got %q %v", dir, ok)
	}
	t.Setenv("LOCALAPPDATA", "")
	if _, ok := OfficialDir(); ok {
		t.Fatal("expected not ok without LOCALAPPDATA")
	}
}

func TestSpotifyInstalled(t *testing.T) {
	t.Run("installer build", func(t *testing.T) {
		roaming := t.TempDir()
		t.Setenv("APPDATA", roaming)
		t.Setenv("LOCALAPPDATA", t.TempDir())
		if SpotifyInstalled() {
			t.Fatal("nothing installed yet")
		}
		touch(t, filepath.Join(roaming, "Spotify", "Spotify.exe"))
		if !SpotifyInstalled() {
			t.Fatal("expected installed")
		}
	})
	t.Run("store build", func(t *testing.T) {
		local := t.TempDir()
		t.Setenv("APPDATA", t.TempDir())
		t.Setenv("LOCALAPPDATA", local)
		if err := os.MkdirAll(filepath.Join(local, "Packages", "SpotifyAB.SpotifyMusic_zpdnekdrzrea0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if !SpotifyInstalled() {
			t.Fatal("expected installed")
		}
	})
}
