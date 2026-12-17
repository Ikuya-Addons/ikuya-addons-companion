package addon

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// makeJunction creates a junction at link pointing at target, or fails the test.
func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("cannot create junction: %v %s", err, out)
	}
}

// pairDirs returns <tmp>/AddOns and the two addon folders in it (not created).
func pairDirs(t *testing.T) (root, mainDir, fullDir string) {
	t.Helper()
	root, mainDir = newAddonsDir(t)
	return root, mainDir, filepath.Join(root, FullPlayer.Root)
}

// pairFiles is the content of a release archive with both folders.
func pairFiles(mainVer, fullVer string) map[string]string {
	return map[string]string{
		"WoWify/WoWify.toc":                       toc(mainVer),
		"WoWify/Core/Main.lua":                    "main " + mainVer,
		"WoWify_FullPlayer/WoWify_FullPlayer.toc": toc(fullVer),
		"WoWify_FullPlayer/Window.lua":            "window " + fullVer,
	}
}

// installedPair puts an old install of both folders on disk, with runtime
// folders in WoWify.
func installedPair(t *testing.T, mainDir, fullDir string) {
	t.Helper()
	writeFile(t, filepath.Join(mainDir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(mainDir, "Old.lua"), "old main")
	writeFile(t, filepath.Join(mainDir, "Core", "Main.lua"), "old core")
	writeFile(t, filepath.Join(mainDir, "linkdata", "s.ttf"), "sentinel")
	writeFile(t, filepath.Join(mainDir, "art", "a001.tga"), "cover")
	writeFile(t, filepath.Join(fullDir, "WoWify_FullPlayer.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(fullDir, "Gone.lua"), "old full")
}

func sameSnapshot(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s: before %v, after %v", what, before, after)
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("%s: %s = %q, want %q", what, k, after[k], v)
		}
	}
}

func noStaging(t *testing.T, what string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if exists(d+".new") || exists(d+".old") {
			t.Fatalf("%s: staging left behind next to %s", what, d)
		}
	}
}

func TestInstallAddonsFreshInstallsBothFolders(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	files := pairFiles("2.0.0", "2.0.0")
	files["WoWify/linkdata/x.bin"] = "from the archive"
	res, err := InstallAddons(mainDir, fullDir, writeZip(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "2.0.0" || !res.NewFiles || res.FullPlayerSkipped {
		t.Fatalf("result = %+v", res)
	}
	if readFile(t, filepath.Join(mainDir, "Core", "Main.lua")) != "main 2.0.0" ||
		readFile(t, filepath.Join(fullDir, "Window.lua")) != "window 2.0.0" {
		t.Fatal("files missing")
	}
	if exists(filepath.Join(mainDir, "linkdata")) {
		t.Fatal("archive linkdata was written")
	}
	noStaging(t, "fresh", mainDir, fullDir)
}

func TestInstallAddonsReplacesBothAndKeepsRuntimeFolders(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	res, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("1.1.0", "1.1.0")))
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "1.1.0" || !res.NewFiles {
		t.Fatalf("result = %+v", res)
	}
	if exists(filepath.Join(mainDir, "Old.lua")) || exists(filepath.Join(fullDir, "Gone.lua")) {
		t.Fatal("stale file remains")
	}
	if readFile(t, filepath.Join(mainDir, "linkdata", "s.ttf")) != "sentinel" ||
		readFile(t, filepath.Join(mainDir, "art", "a001.tga")) != "cover" {
		t.Fatal("runtime folder changed")
	}
	if Main.Inspect(mainDir).Version != "1.1.0" || FullPlayer.Inspect(fullDir).Version != "1.1.0" {
		t.Fatal("versions not both replaced")
	}
	noStaging(t, "replace", mainDir, fullDir)
}

func TestInstallAddonsOnlyWoWifyInstalledInstallsTheFullPlayerToo(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	writeFile(t, filepath.Join(mainDir, "WoWify.toc"), toc("1.0.0"))
	res, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("1.1.0", "1.1.0")))
	if err != nil {
		t.Fatal(err)
	}
	if !res.NewFiles || !FullPlayer.Inspect(fullDir).Installed {
		t.Fatalf("result = %+v", res)
	}
}

func TestInstallAddonsReplacesAFullPlayerFolderMadeByHand(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	writeFile(t, filepath.Join(fullDir, "notes.txt"), "a copy somebody made")
	if _, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("1.1.0", "1.1.0"))); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(fullDir, "notes.txt")) || FullPlayer.Inspect(fullDir).Version != "1.1.0" {
		t.Fatalf("folder was not replaced: %v", snapshot(t, fullDir))
	}
}

func TestInstallAddonsAcceptsTheOldShapeAsOnePart(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	mainZip := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0"), "WoWify/New.lua": "new"})
	fullZip := writeZip(t, map[string]string{"WoWify_FullPlayer/WoWify_FullPlayer.toc": toc("1.1.0")})
	res, err := InstallAddons(mainDir, fullDir, mainZip, fullZip)
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "1.1.0" || FullPlayer.Inspect(fullDir).Version != "1.1.0" || !exists(filepath.Join(mainDir, "New.lua")) {
		t.Fatalf("not both installed: %+v", res)
	}
	noStaging(t, "old shape", mainDir, fullDir)
}

func TestInstallAddonsOldShapeWithDifferingVersionsIsRefused(t *testing.T) {
	root, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	before := snapshot(t, root)
	mainZip := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
	fullZip := writeZip(t, map[string]string{"WoWify_FullPlayer/WoWify_FullPlayer.toc": toc("1.0.9")})
	if _, err := InstallAddons(mainDir, fullDir, mainZip, fullZip); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
	sameSnapshot(t, "differing versions", before, snapshot(t, root))
}

func TestInstallAddonsOneFolderArchiveLeavesAnInstalledFullPlayerAlone(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	beforeFull := snapshot(t, fullDir)
	res, err := InstallAddons(mainDir, fullDir, writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "1.1.0" || res.FullPlayerSkipped {
		t.Fatalf("result = %+v", res)
	}
	sameSnapshot(t, "full player", beforeFull, snapshot(t, fullDir))
	noStaging(t, "one folder", mainDir, fullDir)
}

func TestInstallAddonsOneFolderArchiveNeverCreatesAFullPlayer(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	if _, err := InstallAddons(mainDir, fullDir, writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})); err != nil {
		t.Fatal(err)
	}
	if exists(fullDir) {
		t.Fatal("a Full Player folder was created from an archive without one")
	}
}

func TestInstallAddonsRefusesBadArchivesAndTouchesNothing(t *testing.T) {
	good := pairFiles("1.1.0", "1.1.0")
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		for k, v := range extra {
			if v == "<delete>" {
				delete(m, k)
				continue
			}
			m[k] = v
		}
		return m
	}
	cases := map[string]map[string]string{
		"third folder":            with(map[string]string{"Other/a.lua": "x"}),
		"stray top-level file":    with(map[string]string{"readme.txt": "x"}),
		"full player toc missing": with(map[string]string{"WoWify_FullPlayer/WoWify_FullPlayer.toc": "<delete>"}),
		"main toc missing":        with(map[string]string{"WoWify/WoWify.toc": "<delete>"}),
		"main folder missing":     {"WoWify_FullPlayer/WoWify_FullPlayer.toc": toc("1.1.0")},
		"versions differ":         with(map[string]string{"WoWify_FullPlayer/WoWify_FullPlayer.toc": toc("1.1.1")}),
		"full version missing":    with(map[string]string{"WoWify_FullPlayer/WoWify_FullPlayer.toc": "## Interface: 16001\n"}),
		"dotdot in main":          with(map[string]string{"WoWify/../evil.lua": "x"}),
		"dotdot in full":          with(map[string]string{"WoWify_FullPlayer/sub/../../evil.lua": "x"}),
		"backslash in full":       with(map[string]string{"WoWify_FullPlayer\\..\\evil.lua": "x"}),
		"absolute":                with(map[string]string{"/abs/evil.lua": "x"}),
		"drive in full":           with(map[string]string{"WoWify_FullPlayer/C:/evil.lua": "x"}),
		"reserved name in full":   with(map[string]string{"WoWify_FullPlayer/NUL": "x"}),
		"wrong case folder":       with(map[string]string{"wowify_fullplayer/a.lua": "x"}),
		"marker in full":          with(map[string]string{"WoWify_FullPlayer/" + stagingMarker: ""}),
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			root, mainDir, fullDir := pairDirs(t)
			installedPair(t, mainDir, fullDir)
			before := snapshot(t, root)
			if _, err := InstallAddons(mainDir, fullDir, writeZip(t, files)); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("err = %v", err)
			}
			sameSnapshot(t, name, before, snapshot(t, root))
			noStaging(t, name, mainDir, fullDir)
			if exists(filepath.Join(root, "evil.lua")) {
				t.Fatal("something escaped the folder")
			}
		})
	}
}

func TestInstallAddonsRefusesAFolderInTwoArchives(t *testing.T) {
	root, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	before := snapshot(t, root)
	a := writeZip(t, pairFiles("1.1.0", "1.1.0"))
	b := writeZip(t, map[string]string{"WoWify_FullPlayer/WoWify_FullPlayer.toc": toc("1.1.0")})
	if _, err := InstallAddons(mainDir, fullDir, a, b); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
	sameSnapshot(t, "two archives", before, snapshot(t, root))
}

func TestInstallAddonsRefusesSymlinkEntriesInTheFullPlayer(t *testing.T) {
	root, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	before := snapshot(t, root)
	z := writeSymlinkZip(t, "WoWify_FullPlayer/link.lua", pairFiles("1.1.0", "1.1.0"))
	if _, err := InstallAddons(mainDir, fullDir, z); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
	sameSnapshot(t, "symlink", before, snapshot(t, root))
}

func TestInstallAddonsRefusesOversizedContentInEitherFolder(t *testing.T) {
	old := maxTotalBytes
	maxTotalBytes = 100
	t.Cleanup(func() { maxTotalBytes = old })
	for _, folder := range []string{"WoWify", "WoWify_FullPlayer"} {
		root, mainDir, fullDir := pairDirs(t)
		installedPair(t, mainDir, fullDir)
		before := snapshot(t, root)
		files := pairFiles("1.1.0", "1.1.0")
		files[folder+"/big.bin"] = strings.Repeat("x", 500)
		if _, err := InstallAddons(mainDir, fullDir, writeZip(t, files)); !errors.Is(err, ErrBadArchive) {
			t.Fatalf("%s: err = %v", folder, err)
		}
		sameSnapshot(t, folder, before, snapshot(t, root))
	}
}

func TestInstallAddonsRefusesFolderNamesThatAreNotOurs(t *testing.T) {
	root, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	before := snapshot(t, root)
	z := writeZip(t, pairFiles("1.1.0", "1.1.0"))
	if _, err := InstallAddons(mainDir, filepath.Join(root, "Other"), z); !errors.Is(err, ErrNotOurs) {
		t.Fatalf("full dir: err = %v", err)
	}
	if _, err := InstallAddons(filepath.Join(root, "Other"), fullDir, z); !errors.Is(err, ErrNotOurs) {
		t.Fatalf("main dir: err = %v", err)
	}
	sameSnapshot(t, "names", before, snapshot(t, root))
}

// writeSymlinkZip writes an archive of files plus one symlink entry called name.
func writeSymlinkZip(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, body := range files {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	h := &zip.FileHeader{Name: name}
	h.SetMode(os.ModeSymlink | 0o777)
	w, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("../../outside")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	z := filepath.Join(t.TempDir(), "link.zip")
	if err := os.WriteFile(z, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return z
}

// pairSetups are the starting states a refused move must leave untouched.
var pairSetups = map[string]func(t *testing.T, mainDir, fullDir string){
	"both installed": installedPair,
	"neither":        func(*testing.T, string, string) {},
	"only WoWify": func(t *testing.T, mainDir, _ string) {
		writeFile(t, filepath.Join(mainDir, "WoWify.toc"), toc("1.0.0"))
		writeFile(t, filepath.Join(mainDir, "Old.lua"), "old")
	},
}

func TestInstallAddonsAnyRefusedMoveLeavesBothFoldersAsTheyWere(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	for name, setup := range pairSetups {
		calls := 0
		moveEntry = func(a, b string) error { calls++; return os.Rename(a, b) }
		_, mainDir, fullDir := pairDirs(t)
		setup(t, mainDir, fullDir)
		if _, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("2.0.0", "2.0.0"))); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		total := calls

		for n := 1; n <= total; n++ {
			root, mainDir, fullDir := pairDirs(t)
			setup(t, mainDir, fullDir)
			before := snapshot(t, root)
			calls, failed := 0, false
			moveEntry = func(a, b string) error {
				calls++
				if calls == n && !failed {
					failed = true
					return errors.New("sharing violation")
				}
				return os.Rename(a, b)
			}
			if _, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("2.0.0", "2.0.0"))); err == nil {
				t.Fatalf("%s: refusing move %d of %d gave no error", name, n, total)
			}
			after := snapshot(t, root)
			sameSnapshot(t, name+" refusing move "+strconv.Itoa(n), before, after)
			noStaging(t, name, mainDir, fullDir)
		}
	}
}

func TestInstallAddonsFailedPutBackNamesEachFolderState(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	_, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	moveEntry = func(src, dst string) error {
		// WoWify cannot be swapped, and nothing can be put back into the Full Player.
		if strings.HasPrefix(src, mainDir+string(filepath.Separator)) && strings.HasPrefix(dst, mainDir+".old") {
			return errors.New("sharing violation")
		}
		if strings.HasPrefix(src, fullDir+".old") && strings.HasPrefix(dst, fullDir+string(filepath.Separator)) {
			return errors.New("access denied")
		}
		return os.Rename(src, dst)
	}
	_, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("2.0.0", "2.0.0")))
	if err == nil {
		t.Fatal("expected an error")
	}
	msg := err.Error()
	for _, want := range []string{"sharing violation", "WoWify_FullPlayer", fullDir + ".old"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not say %q", msg, want)
		}
	}
	// The Full Player's previous files are kept for the player, and WoWify is whole.
	if readFile(t, filepath.Join(fullDir+".old", "Gone.lua")) != "old full" {
		t.Fatal("the previous Full Player files were not kept")
	}
	if readFile(t, filepath.Join(mainDir, "Old.lua")) != "old main" {
		t.Fatal("WoWify changed")
	}
}

func TestInstallAddonsFullPlayerDevCopyIsNeverWrittenAndWoWifyIsInstalled(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	if err := os.RemoveAll(fullDir); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(t.TempDir(), "checkout")
	writeFile(t, filepath.Join(checkout, "WoWify_FullPlayer.toc"), toc("0.0.0-dev"))
	makeJunction(t, fullDir, checkout)
	before := snapshot(t, checkout)

	res, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("2.0.0", "2.0.0")))
	if err != nil {
		t.Fatal(err)
	}
	if !res.FullPlayerSkipped || res.Version != "2.0.0" {
		t.Fatalf("result = %+v", res)
	}
	sameSnapshot(t, "checkout", before, snapshot(t, checkout))
	if readFile(t, filepath.Join(mainDir, "Core", "Main.lua")) != "main 2.0.0" {
		t.Fatal("WoWify not installed")
	}
	noStaging(t, "dev full player", mainDir, fullDir)
}

func TestInstallAddonsWoWifyDevCopyInstallsNothing(t *testing.T) {
	_, mainDir, fullDir := pairDirs(t)
	installedPair(t, mainDir, fullDir)
	beforeFull := snapshot(t, fullDir)
	if err := os.RemoveAll(mainDir); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(t.TempDir(), "checkout")
	writeFile(t, filepath.Join(checkout, "WoWify.toc"), toc("0.0.0-dev"))
	makeJunction(t, mainDir, checkout)
	before := snapshot(t, checkout)

	if _, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("2.0.0", "2.0.0"))); !errors.Is(err, ErrDevInstall) {
		t.Fatalf("err = %v", err)
	}
	sameSnapshot(t, "checkout", before, snapshot(t, checkout))
	sameSnapshot(t, "full player", beforeFull, snapshot(t, fullDir))
	noStaging(t, "dev main", fullDir)
}

func TestInstallAddonsForeignOldFolderBlocksBeforeAnythingIsTouched(t *testing.T) {
	for _, blocked := range []string{"WoWify", "WoWify_FullPlayer"} {
		for _, suffix := range []string{".old", ".new"} {
			t.Run(blocked+suffix, func(t *testing.T) {
				root, mainDir, fullDir := pairDirs(t)
				installedPair(t, mainDir, fullDir)
				writeFile(t, filepath.Join(root, blocked+suffix, "users-own-file.txt"), "keep me")
				before := snapshot(t, root)
				_, err := InstallAddons(mainDir, fullDir, writeZip(t, pairFiles("2.0.0", "2.0.0")))
				if !errors.Is(err, ErrStagingInTheWay) {
					t.Fatalf("err = %v", err)
				}
				sameSnapshot(t, "foreign folder", before, snapshot(t, root))
				// The other folder has no staging made for it either.
				other := "WoWify"
				if blocked == "WoWify" {
					other = "WoWify_FullPlayer"
				}
				if exists(filepath.Join(root, other+".new")) || exists(filepath.Join(root, other+".old")) {
					t.Fatalf("%s was staged before the check", other)
				}
			})
		}
	}
}
