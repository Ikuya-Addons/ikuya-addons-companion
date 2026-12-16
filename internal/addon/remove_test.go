package addon

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

func installedPackage(t *testing.T, p Package) string {
	t.Helper()
	_, dir := packageDir(t, p)
	writeFile(t, filepath.Join(dir, p.TOC), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "Core", "Main.lua"), "main")
	return dir
}

func TestPackageRemoveDeletesTheInstall(t *testing.T) {
	for _, p := range allPackages {
		t.Run(p.Root, func(t *testing.T) {
			dir := installedPackage(t, p)
			sibling := filepath.Join(filepath.Dir(dir), "Other")
			writeFile(t, filepath.Join(sibling, "Other.toc"), "x")
			if err := p.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if exists(dir) || exists(dir+".old") || exists(dir+".new") {
				t.Fatal("folder or staging left behind")
			}
			if readFile(t, filepath.Join(sibling, "Other.toc")) != "x" {
				t.Fatal("sibling touched")
			}
			if st := p.Inspect(dir); st.Installed {
				t.Fatalf("still installed: %+v", st)
			}
		})
	}
}

func TestPackageRemoveMatchesTheNameIgnoringCase(t *testing.T) {
	root, _ := newAddonsDir(t)
	dir := filepath.Join(root, strings.ToUpper(FullPlayer.Root))
	writeFile(t, filepath.Join(dir, FullPlayer.TOC), toc("1.0.0"))
	if err := FullPlayer.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if exists(dir) {
		t.Fatal("not removed")
	}
}

func TestPackageRemoveMissingFolderIsSuccess(t *testing.T) {
	for _, p := range allPackages {
		_, dir := packageDir(t, p)
		if err := p.Remove(dir); err != nil {
			t.Errorf("%s: %v", p.Root, err)
		}
	}
}

func TestPackageRemoveRefusesALink(t *testing.T) {
	_, dir := packageDir(t, FullPlayer)
	target := filepath.Join(t.TempDir(), "checkout")
	writeFile(t, filepath.Join(target, FullPlayer.TOC), toc("0.0.0-dev"))
	writeFile(t, filepath.Join(target, "Core", "Main.lua"), "dev")
	makeJunction(t, dir, target)
	before := snapshot(t, target)

	if err := FullPlayer.Remove(dir); !errors.Is(err, ErrDevInstall) {
		t.Fatalf("err = %v", err)
	}
	after := snapshot(t, target)
	if len(after) != len(before) || after[FullPlayer.TOC] != toc("0.0.0-dev") || after[filepath.Join("Core", "Main.lua")] != "dev" {
		t.Fatalf("link target changed: %v", after)
	}
	if exists(dir + ".old") {
		t.Fatal("staging made for a link")
	}
}

func TestPackageRemoveDoesNotFollowALinkInsideTheFolder(t *testing.T) {
	dir := installedPackage(t, FullPlayer)
	outside := filepath.Join(t.TempDir(), "outside")
	writeFile(t, filepath.Join(outside, "precious.txt"), "precious")
	makeJunction(t, filepath.Join(dir, "Inside"), outside)

	if err := FullPlayer.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if exists(dir) || exists(dir+".old") {
		t.Fatal("folder or staging left behind")
	}
	if readFile(t, filepath.Join(outside, "precious.txt")) != "precious" {
		t.Fatal("a link inside the folder was followed")
	}
}

func TestPackageRemoveRefusesAFolderWithoutTheManifest(t *testing.T) {
	for _, p := range allPackages {
		_, dir := packageDir(t, p)
		writeFile(t, filepath.Join(dir, "Mine.lua"), "precious")
		if p == FullPlayer {
			// The other package's manifest does not make it ours.
			writeFile(t, filepath.Join(dir, Main.TOC), toc("1.0.0"))
		}
		before := snapshot(t, dir)
		if err := p.Remove(dir); !errors.Is(err, ErrNotOurs) {
			t.Errorf("%s: err = %v", p.Root, err)
		}
		after := snapshot(t, dir)
		if len(after) != len(before) || after["Mine.lua"] != "precious" {
			t.Errorf("%s: folder changed: %v", p.Root, after)
		}
		if exists(dir + ".old") {
			t.Errorf("%s: staging made", p.Root)
		}
	}
}

func TestPackageRemoveRefusesAFolderThatIsAFile(t *testing.T) {
	_, dir := packageDir(t, FullPlayer)
	writeFile(t, dir, "not a folder")
	if err := FullPlayer.Remove(dir); !errors.Is(err, ErrNotOurs) {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, dir) != "not a folder" {
		t.Fatal("file changed")
	}
}

func TestPackageRemoveRefusesOtherNamesAndParents(t *testing.T) {
	tmp := t.TempDir()
	addons := filepath.Join(tmp, "AddOns")
	cases := map[string]string{
		"other name":       filepath.Join(addons, "Other"),
		"main in full":     filepath.Join(addons, Main.Root),
		"suffix":           filepath.Join(addons, FullPlayer.Root+"2"),
		"wrong parent":     filepath.Join(tmp, "Elsewhere", FullPlayer.Root),
		"no parent":        filepath.Join(tmp, FullPlayer.Root),
		"the AddOns dir":   addons,
		"empty":            "",
		"dot":              ".",
		"parent of parent": filepath.Join(addons, "Sub", FullPlayer.Root),
	}
	for name, dir := range cases {
		if dir != "" && dir != "." {
			writeFile(t, filepath.Join(dir, FullPlayer.TOC), toc("1.0.0"))
			writeFile(t, filepath.Join(dir, "Keep.lua"), "keep")
		}
		if err := FullPlayer.Remove(dir); !errors.Is(err, ErrNotOurs) {
			t.Errorf("%s: err = %v", name, err)
		}
		if dir != "" && dir != "." && readFile(t, filepath.Join(dir, "Keep.lua")) != "keep" {
			t.Errorf("%s: folder changed", name)
		}
	}
}

func TestPackageRemoveRefusesARelativePath(t *testing.T) {
	root, dir := packageDir(t, FullPlayer)
	writeFile(t, filepath.Join(dir, FullPlayer.TOC), toc("1.0.0"))
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, dir)
	if err != nil || filepath.IsAbs(rel) {
		t.Skipf("no relative path from %s to %s", wd, dir)
	}
	if err := FullPlayer.Remove(rel); !errors.Is(err, ErrNotOurs) {
		t.Fatalf("err = %v", err)
	}
	if !exists(filepath.Join(root, FullPlayer.Root, FullPlayer.TOC)) {
		t.Fatal("folder deleted")
	}
}

func TestPackageRemoveLeavesAForeignStagingFolderAlone(t *testing.T) {
	dir := installedPackage(t, FullPlayer)
	writeFile(t, filepath.Join(dir+".old", "mine.lua"), "precious")
	err := FullPlayer.Remove(dir)
	if !errors.Is(err, ErrStagingInTheWay) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), dir+".old") {
		t.Fatalf("error does not name the folder: %v", err)
	}
	if readFile(t, filepath.Join(dir+".old", "mine.lua")) != "precious" || !exists(filepath.Join(dir, FullPlayer.TOC)) {
		t.Fatal("something was deleted")
	}

	// A missing install is success, and the foreign folder is left alone.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := FullPlayer.Remove(dir); err != nil {
		t.Fatalf("missing install: err = %v", err)
	}
	if readFile(t, filepath.Join(dir+".old", "mine.lua")) != "precious" {
		t.Fatal("foreign folder deleted")
	}
}

func TestPackageRemoveMissingFolderClearsOurOwnLeftover(t *testing.T) {
	_, dir := packageDir(t, FullPlayer)
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".old", doneSentinel), "")
	writeFile(t, filepath.Join(dir+".old", "Old.lua"), "old")
	if err := FullPlayer.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if exists(dir) || exists(dir+".old") {
		t.Fatal("left behind")
	}
}

func TestPackageRemoveMarksTheFolderBeforeMovingItAndSignsOffAfter(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	dir := installedPackage(t, FullPlayer)
	moves := 0
	moveEntry = func(a, b string) error {
		moves++
		if !exists(filepath.Join(dir, stagingMarker)) {
			t.Error("the folder was moved before it carried the marker")
		}
		if exists(filepath.Join(dir, doneSentinel)) {
			t.Error("the sentinel was written before the move")
		}
		return os.Rename(a, b)
	}
	if err := FullPlayer.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if moves != 1 {
		t.Fatalf("moves = %d, want 1", moves)
	}
}

func TestPackageRemoveToleratesAMarkerAlreadyInTheFolder(t *testing.T) {
	dir := installedPackage(t, FullPlayer)
	markDir(t, dir)
	if err := FullPlayer.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if exists(dir) || exists(dir+".old") {
		t.Fatal("left behind")
	}
}

func TestPackageRemoveDoesNotReadAFolderSwappedForALink(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	dir := installedPackage(t, FullPlayer)
	target := filepath.Join(t.TempDir(), "checkout")
	writeFile(t, filepath.Join(target, FullPlayer.TOC), toc("0.0.0-dev"))
	writeFile(t, filepath.Join(target, "Core", "Main.lua"), "dev")
	before := snapshot(t, target)
	// The folder turns into a link between the checks and the move.
	moveEntry = func(a, b string) error {
		if err := os.RemoveAll(a); err != nil {
			return err
		}
		makeJunction(t, b, target)
		return nil
	}
	if err := FullPlayer.Remove(dir); !errors.Is(err, ErrDevInstall) {
		t.Fatalf("err = %v", err)
	}
	after := snapshot(t, target)
	if len(after) != len(before) || after[FullPlayer.TOC] != toc("0.0.0-dev") || after[filepath.Join("Core", "Main.lua")] != "dev" {
		t.Fatalf("link target changed: %v", after)
	}
}

func TestPackageRemoveInterruptedIsFinishedByRemoveOrInstall(t *testing.T) {
	for _, finish := range []string{"remove", "install"} {
		t.Run(finish, func(t *testing.T) {
			orig := removeEntry
			t.Cleanup(func() { removeEntry = orig })
			dir := installedPackage(t, FullPlayer)
			writeFile(t, filepath.Join(dir, "Old.lua"), "old")
			removeEntry = func(p string) error {
				if filepath.Base(p) == "Old.lua" {
					return errors.New("sharing violation")
				}
				return os.RemoveAll(p)
			}
			if err := FullPlayer.Remove(dir); err == nil {
				t.Fatal("expected the removal to fail")
			}
			if exists(dir) {
				t.Fatal("the install must already be out of the way")
			}
			if !exists(filepath.Join(dir+".old", stagingMarker)) || !exists(filepath.Join(dir+".old", doneSentinel)) {
				t.Fatal("the stuck folder must keep its marker and carry the sentinel")
			}
			removeEntry = orig

			switch finish {
			case "remove":
				if err := FullPlayer.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if exists(dir) || exists(dir+".old") {
					t.Fatal("left behind")
				}
			case "install":
				z := writeZip(t, map[string]string{FullPlayer.Root + "/" + FullPlayer.TOC: toc("2.0.0")})
				if _, err := FullPlayer.Install(z, dir); err != nil {
					t.Fatal(err)
				}
				if exists(dir + ".old") {
					t.Fatal(".old left behind")
				}
				if exists(filepath.Join(dir, "Old.lua")) || exists(filepath.Join(dir, "Core")) {
					t.Fatal("the removed install's files came back")
				}
			}
		})
	}
}

func TestPackageRemoveFailedMoveKeepsTheInstall(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	moveEntry = func(string, string) error { return errors.New("sharing violation") }
	dir := installedPackage(t, FullPlayer)
	before := snapshot(t, dir)
	if err := FullPlayer.Remove(dir); err == nil {
		t.Fatal("expected error")
	}
	after := snapshot(t, dir)
	if len(after) != len(before) || after[filepath.Join("Core", "Main.lua")] != "main" || after[FullPlayer.TOC] != toc("1.0.0") {
		t.Fatalf("install changed: %v", after)
	}
	if exists(filepath.Join(dir, stagingMarker)) || exists(filepath.Join(dir, doneSentinel)) {
		t.Fatal("bookkeeping file left in the install")
	}
	if exists(dir + ".old") {
		t.Fatal("staging left behind")
	}
}

func TestPackageRemoveLeavesAFolderWithRuntimeDataWhole(t *testing.T) {
	for _, name := range runtimeDirs {
		t.Run(name, func(t *testing.T) {
			dir := installedPackage(t, Main)
			writeFile(t, filepath.Join(dir, name, "slot"), "data")
			before := snapshot(t, dir)
			if err := Main.Remove(dir); !errors.Is(err, ErrStagingInTheWay) {
				t.Fatalf("err = %v, want ErrStagingInTheWay", err)
			}
			if exists(dir + ".old") {
				t.Fatal("a staging folder was made")
			}
			if after := snapshot(t, dir); !reflect.DeepEqual(before, after) {
				t.Fatalf("folder changed: %v -> %v", before, after)
			}
		})
	}
}
