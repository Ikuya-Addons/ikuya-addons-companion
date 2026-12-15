package spicetifycli

import (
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
	t.Run("managed", func(t *testing.T) {
		local := t.TempDir()
		exe := filepath.Join(local, "spicetify", "spicetify.exe")
		touch(t, exe)
		other := t.TempDir()
		touch(t, filepath.Join(other, "spicetify.exe"))
		got := locateIn(local, other)
		want := Install{Kind: Managed, Exe: exe, Dir: filepath.Join(local, "spicetify")}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("external", func(t *testing.T) {
		local := t.TempDir()
		bin := filepath.Join(t.TempDir(), "bin")
		path := filepath.Join(bin, "spicetify.exe")
		touch(t, path)
		got := locateIn(local, filepath.Join(t.TempDir(), "nothing")+string(os.PathListSeparator)+bin)
		want := Install{Kind: External, Exe: path, Dir: bin}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("a shim earlier on the path is not Spicetify", func(t *testing.T) {
		local := t.TempDir()
		shims, bin := t.TempDir(), t.TempDir()
		for _, n := range []string{"spicetify.cmd", "spicetify.bat", "spicetify.com", "spicetify.exe.txt", "spicetify"} {
			touch(t, filepath.Join(shims, n))
		}
		touch(t, filepath.Join(bin, "spicetify.exe"))
		got := locateIn(local, shims+string(os.PathListSeparator)+bin)
		if got.Kind != External || got.Exe != filepath.Join(bin, "spicetify.exe") {
			t.Fatalf("got %+v", got)
		}
		if got := locateIn(local, shims); got.Kind != None {
			t.Fatalf("a shim alone was taken for Spicetify: %+v", got)
		}
	})
	t.Run("relative folders and folders named spicetify.exe are skipped", func(t *testing.T) {
		local := t.TempDir()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "spicetify.exe"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := locateIn(local, "."+string(os.PathListSeparator)+"bin"+string(os.PathListSeparator)+dir); got.Kind != None {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("none", func(t *testing.T) {
		if got := locateIn(t.TempDir(), ""); got != (Install{Kind: None}) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("folder named spicetify.exe is not an install", func(t *testing.T) {
		local := t.TempDir()
		if err := os.MkdirAll(filepath.Join(local, "spicetify", "spicetify.exe"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := locateIn(local, ""); got.Kind != None {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("empty local app data", func(t *testing.T) {
		if got := locateIn("", ""); got.Kind != None {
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
