package spotifydirect

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSpotifyExe(t *testing.T) {
	appdata := t.TempDir()
	t.Setenv("APPDATA", appdata)
	if p, ok := SpotifyExe(); ok {
		t.Fatalf("SpotifyExe = %q, true without an install", p)
	}
	dir := filepath.Join(appdata, "Spotify")
	if err := os.MkdirAll(filepath.Join(dir, "Spotify.exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, ok := SpotifyExe(); ok {
		t.Fatalf("a folder named Spotify.exe counted: %q", p)
	}
	if err := os.Remove(filepath.Join(dir, "Spotify.exe")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Spotify.exe"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, ok := SpotifyExe()
	if !ok || p != filepath.Join(dir, "Spotify.exe") {
		t.Fatalf("SpotifyExe = %q, %v", p, ok)
	}
}

func TestSpotifyExeNoAppData(t *testing.T) {
	t.Setenv("APPDATA", "")
	if p, ok := SpotifyExe(); ok {
		t.Fatalf("SpotifyExe = %q, true", p)
	}
}

func TestStoreBuild(t *testing.T) {
	appdata, local := t.TempDir(), t.TempDir()
	t.Setenv("APPDATA", appdata)
	t.Setenv("LOCALAPPDATA", local)
	if StoreBuild() {
		t.Fatal("StoreBuild without the package folder")
	}
	packages := filepath.Join(local, "Packages")
	if err := os.MkdirAll(filepath.Join(packages, "SomethingElse_abc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if StoreBuild() {
		t.Fatal("StoreBuild for an unrelated package")
	}
	if err := os.MkdirAll(filepath.Join(packages, "SpotifyAB.SpotifyMusic_zpdnekdrzrea0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !StoreBuild() {
		t.Fatal("StoreBuild false with the package folder")
	}
	// The desktop build wins when both exist.
	if err := os.MkdirAll(filepath.Join(appdata, "Spotify"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appdata, "Spotify", "Spotify.exe"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if StoreBuild() {
		t.Fatal("StoreBuild true although Spotify.exe exists")
	}
}

func TestPipeArgs(t *testing.T) {
	got := pipeArgs(12, 34)
	want := []string{"--remote-debugging-pipe", "--remote-debugging-io-pipes=12,34"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("pipeArgs = %v, want %v", got, want)
	}
}
