package addon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeTOC(t *testing.T, dir string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "WoWify.toc"), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInspectMissing(t *testing.T) {
	got := Inspect(filepath.Join(t.TempDir(), "WoWify"))
	if got.Installed || got.Version != "" || got.Dev {
		t.Fatalf("missing folder: %+v", got)
	}
}

func TestInspectEmptyPath(t *testing.T) {
	if got := Inspect(""); got.Installed || got.Version != "" || got.Dev {
		t.Fatalf("empty path: %+v", got)
	}
}

func TestInspectFolderWithoutTOC(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "WoWify")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Inspect(dir); got.Installed {
		t.Fatalf("folder without toc reported installed: %+v", got)
	}
}

func TestInspectReadsVersion(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "WoWify")
	toc := "\xEF\xBB\xBF## Interface: 16001\r\n## Title: WoWify\r\n## Version: 0.2.0 \r\n\r\nInit.lua\r\n"
	writeTOC(t, dir, []byte(toc))
	got := Inspect(dir)
	if !got.Installed || got.Version != "0.2.0" || got.Dev {
		t.Fatalf("got %+v", got)
	}
}

func TestTocVersionKeyIsMatchedLoosely(t *testing.T) {
	for _, toc := range []string{"##Version: 1.2.3\n", "##  version:1.2.3\n", "## VERSION :  1.2.3  \n"} {
		if got := tocVersion([]byte(toc)); got != "1.2.3" {
			t.Errorf("%q: got %q", toc, got)
		}
	}
	if got := tocVersion([]byte("## X-Version: 9.9.9\n## Notes: Version: 8\n")); got != "" {
		t.Errorf("a different key matched: %q", got)
	}
}

func TestInspectNoVersionLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "WoWify")
	writeTOC(t, dir, []byte("## Interface: 16001\n## Title: WoWify\n"))
	got := Inspect(dir)
	if !got.Installed || got.Version != "" {
		t.Fatalf("got %+v", got)
	}
}

func TestInspectJunctionIsDev(t *testing.T) {
	src := filepath.Join(t.TempDir(), "checkout")
	writeTOC(t, src, []byte("## Version: 0.3.0-dev\n"))
	link := filepath.Join(t.TempDir(), "WoWify")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, src).CombinedOutput(); err != nil {
		t.Skipf("cannot create junction: %v: %s", err, out)
	}
	got := Inspect(link)
	if !got.Installed || !got.Dev || got.Version != "0.3.0-dev" {
		t.Fatalf("junction: %+v", got)
	}
}

func TestInspectPlainFolderIsNotDev(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "WoWify")
	writeTOC(t, dir, []byte("## Version: 1.0.0\n"))
	if got := Inspect(dir); got.Dev {
		t.Fatalf("plain folder reported dev: %+v", got)
	}
}
