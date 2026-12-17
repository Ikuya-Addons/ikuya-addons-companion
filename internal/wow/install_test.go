package wow

import (
	"errors"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
)

func mk(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func addonRoot(t *testing.T, root string) {
	t.Helper()
	mk(t, root, "_forever_", "Interface", "AddOns", "WoWify")
}

func look(p string, ok bool) func() (string, bool) { return func() (string, bool) { return p, ok } }

func TestConfigWins(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	addonRoot(t, a)
	addonRoot(t, b)
	got, err := ResolveAddonDir(config.Config{WowDir: a}, look(b, true))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(a, "_forever_", "Interface", "AddOns", "WoWify", "linkdata")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestLookupUsedWhenConfigEmpty(t *testing.T) {
	b := t.TempDir()
	addonRoot(t, b)
	got, err := ResolveAddonDir(config.Config{}, look("", false), look(b, true))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != filepath.Join(b, "_forever_", "Interface", "AddOns", "WoWify") {
		t.Fatalf("got %q", got)
	}
}

func TestRootIsForeverFolder(t *testing.T) {
	a := t.TempDir()
	addonRoot(t, a)
	for _, root := range []string{
		filepath.Join(a, "_forever_"),
		filepath.Join(a, "_FOREVER_"),
		filepath.Join(a, "_forever_") + string(filepath.Separator),
	} {
		got, err := ResolveAddonDir(config.Config{WowDir: root})
		if err != nil {
			t.Fatalf("%q: %v", root, err)
		}
		if filepath.Base(got) != "linkdata" {
			t.Fatalf("%q: got %q", root, got)
		}
	}
}

func TestErrNoAddon(t *testing.T) {
	a := t.TempDir()
	mk(t, a, "_forever_", "Interface", "AddOns")
	_, err := ResolveAddonDir(config.Config{WowDir: a})
	if !errors.Is(err, ErrNoAddon) {
		t.Fatalf("err = %v", err)
	}
}

func TestErrNoInstall(t *testing.T) {
	_, err := ResolveAddonDir(config.Config{WowDir: t.TempDir()}, look("", false))
	if !errors.Is(err, ErrNoInstall) {
		t.Fatalf("err = %v", err)
	}
	_, err = ResolveAddonDir(config.Config{})
	if !errors.Is(err, ErrNoInstall) {
		t.Fatalf("no candidates: %v", err)
	}
}

func TestFirstCandidateWithAddonWins(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	mk(t, a, "_forever_", "Interface", "AddOns")
	addonRoot(t, b)
	got, err := ResolveAddonDir(config.Config{WowDir: a}, look(b, true))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != filepath.Join(b, "_forever_", "Interface", "AddOns", "WoWify") {
		t.Fatalf("got %q", got)
	}
}

func TestLinkdataNotCreated(t *testing.T) {
	a := t.TempDir()
	addonRoot(t, a)
	got, err := ResolveAddonDir(config.Config{WowDir: a})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("linkdata should not be created: %v", err)
	}
}

func TestJunctionedAddonCounts(t *testing.T) {
	a, src := t.TempDir(), t.TempDir()
	addons := mk(t, a, "_forever_", "Interface", "AddOns")
	link := filepath.Join(addons, "WoWify")
	if err := os.Symlink(src, link); err != nil {
		out, jerr := exec.Command("cmd", "/c", "mklink", "/J", link, src).CombinedOutput()
		if jerr != nil {
			t.Skipf("cannot create symlink (%v) or junction (%v: %s)", err, jerr, out)
		}
	}
	got, err := ResolveAddonDir(config.Config{WowDir: a})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != link {
		t.Fatalf("got %q", got)
	}
}

func TestStripRect(t *testing.T) {
	r, ok := stripInClient(1920, 1080)
	if !ok || r != image.Rect(0, 1078, 48, 1080) {
		t.Fatalf("r=%v ok=%v", r, ok)
	}
	if _, ok := stripInClient(47, 1080); ok {
		t.Fatal("too narrow should fail")
	}
	if _, ok := stripInClient(1920, 1); ok {
		t.Fatal("too short should fail")
	}
	if _, ok := stripInClient(0, 0); ok {
		t.Fatal("empty should fail")
	}
}

func TestRootIsFileSkipped(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAddonDir(config.Config{WowDir: f}); !errors.Is(err, ErrNoInstall) {
		t.Fatalf("err = %v", err)
	}
}

func TestNilLookupSkipped(t *testing.T) {
	b := t.TempDir()
	addonRoot(t, b)
	got, err := ResolveAddonDir(config.Config{}, nil, look(b, true))
	if err != nil || filepath.Base(got) != "linkdata" {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestTrailingSeparatorRoot(t *testing.T) {
	a := t.TempDir()
	addonRoot(t, a)
	got, err := ResolveAddonDir(config.Config{WowDir: a + string(filepath.Separator)})
	if err != nil || filepath.Base(got) != "linkdata" {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestDriveRootIsNotDriveRelative(t *testing.T) {
	g, ok := gameRoot(`C:\`)
	if ok {
		t.Skip("drive-root _forever_ exists on this machine")
	}
	if filepath.ToSlash(g) != "C:/_forever_" {
		t.Fatalf("g = %q", g)
	}
}

func TestStripInClientBounds(t *testing.T) {
	if r, ok := stripInClient(48, 2); !ok || r != image.Rect(0, 0, 48, 2) {
		t.Fatalf("48x2: %v %v", r, ok)
	}
	if _, ok := stripInClient(47, 2); ok {
		t.Fatal("47x2 should fail")
	}
	if _, ok := stripInClient(48, 1); ok {
		t.Fatal("48x1 should fail")
	}
}

func TestScreenStrip(t *testing.T) {
	r, ok := screenStrip(1920, 1080, image.Pt(100, 50))
	if !ok || r != image.Rect(100, 1128, 148, 1130) {
		t.Fatalf("r=%v ok=%v", r, ok)
	}
	r, ok = screenStrip(800, 600, image.Pt(-1920, 10))
	if !ok || r != image.Rect(-1920, 608, -1872, 610) {
		t.Fatalf("negative origin: %v %v", r, ok)
	}
	if _, ok := screenStrip(0, 0, image.Pt(5, 5)); ok {
		t.Fatal("empty client should fail")
	}
}

func TestMakeWindowUsable(t *testing.T) {
	w := makeWindow(0x42, 1920, 1080, image.Pt(100, 50))
	if w.HWND != 0x42 || w.Minimized || w.Strip != image.Rect(100, 50+1078, 100+48, 50+1080) {
		t.Fatalf("window %+v", w)
	}
}

func TestMakeWindowMinimized(t *testing.T) {
	for _, sz := range [][2]int{{0, 0}, {47, 1080}, {1920, 1}, {-3, -3}} {
		w := makeWindow(0x42, sz[0], sz[1], image.Pt(-32000, -32000))
		if w.HWND != 0x42 || !w.Minimized || w.Strip != (image.Rectangle{}) {
			t.Fatalf("client %v: window %+v", sz, w)
		}
	}
}

func TestIsWowDisplayName(t *testing.T) {
	for name, want := range map[string]bool{
		"World of Warcraft":             true,
		"World of Warcraft Classic Era": true,
		"world of warcraft forever":     true,
		"  World of Warcraft  ":         true,
		"Warcraft III":                  false,
		"World of Tanks":                false,
		"":                              false,
	} {
		if got := isWowDisplayName(name); got != want {
			t.Errorf("isWowDisplayName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestPickInstallPrefersTheOneWithForever(t *testing.T) {
	has := func(p string) bool { return p == "B" }
	if got, ok := pickInstall([]string{"A", "B", "C"}, has); !ok || got != "B" {
		t.Fatalf("got %q %v, want B true", got, ok)
	}
}

func TestPickInstallFallsBackToFirst(t *testing.T) {
	none := func(string) bool { return false }
	if got, ok := pickInstall([]string{"A", "B"}, none); !ok || got != "A" {
		t.Fatalf("got %q %v, want A true", got, ok)
	}
}

func TestPickInstallEmpty(t *testing.T) {
	if got, ok := pickInstall(nil, func(string) bool { return true }); ok || got != "" {
		t.Fatalf("got %q %v, want empty false", got, ok)
	}
}

func TestHasForever(t *testing.T) {
	root := t.TempDir()
	if hasForever(root) {
		t.Fatal("empty folder reported as having _forever_")
	}
	if err := os.Mkdir(filepath.Join(root, "_forever_"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !hasForever(root) {
		t.Fatal("_forever_ not found")
	}
}

func TestValidateInstall(t *testing.T) {
	valid := t.TempDir()
	mk(t, valid, "_forever_")
	if err := ValidateInstall(valid); err != nil {
		t.Fatalf("valid tree: %v", err)
	}

	if err := ValidateInstall(t.TempDir()); !errors.Is(err, ErrNotAnInstall) {
		t.Fatalf("missing _forever_: %v", err)
	}

	fileRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(fileRoot, "_forever_"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateInstall(fileRoot); !errors.Is(err, ErrNotAnInstall) {
		t.Fatalf("_forever_ is a file: %v", err)
	}

	if err := ValidateInstall(""); !errors.Is(err, ErrNotAnInstall) {
		t.Fatalf("empty string: %v", err)
	}
}

func TestErrNotAnInstallMessage(t *testing.T) {
	const want = "this folder does not contain World of Warcraft: Forever"
	if ErrNotAnInstall.Error() != want {
		t.Fatalf("message = %q", ErrNotAnInstall.Error())
	}
}

func TestDetectInstallPrefersValidConfig(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	mk(t, a, "_forever_")
	mk(t, b, "_forever_")
	got, ok := DetectInstall(config.Config{WowDir: a}, look(b, true))
	if !ok || got != a {
		t.Fatalf("got %q %v, want %q true", got, ok, a)
	}
}

func TestDetectInstallSkipsInvalidConfig(t *testing.T) {
	bad, b := t.TempDir(), t.TempDir()
	mk(t, b, "_forever_")
	got, ok := DetectInstall(config.Config{WowDir: bad}, look(b, true))
	if !ok || got != b {
		t.Fatalf("got %q %v, want %q true", got, ok, b)
	}
}

func TestDetectInstallFirstValidLookup(t *testing.T) {
	b, c := t.TempDir(), t.TempDir()
	mk(t, b, "_forever_")
	mk(t, c, "_forever_")
	got, ok := DetectInstall(config.Config{}, look("", false), look(b, true), look(c, true))
	if !ok || got != b {
		t.Fatalf("got %q %v, want %q true", got, ok, b)
	}
}

func TestDetectInstallNoneFound(t *testing.T) {
	got, ok := DetectInstall(config.Config{WowDir: t.TempDir()}, look("", false), look(t.TempDir(), true))
	if ok || got != "" {
		t.Fatalf("got %q %v, want empty false", got, ok)
	}
}

func TestAddonDirForValidRoot(t *testing.T) {
	root := t.TempDir()
	mk(t, root, "_forever_")
	got, err := AddonDirFor(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "_forever_", "Interface", "AddOns", "WoWify")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAddonDirForInvalidRoot(t *testing.T) {
	if _, err := AddonDirFor(t.TempDir()); !errors.Is(err, ErrNotAnInstall) {
		t.Fatalf("err = %v", err)
	}
}

func TestFullPlayerDirForValidRoot(t *testing.T) {
	root := t.TempDir()
	mk(t, root, "_forever_")
	got, err := FullPlayerDirFor(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "_forever_", "Interface", "AddOns", "WoWify_FullPlayer")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestFullPlayerDirForInvalidRoot(t *testing.T) {
	if _, err := FullPlayerDirFor(t.TempDir()); !errors.Is(err, ErrNotAnInstall) {
		t.Fatalf("err = %v", err)
	}
}
