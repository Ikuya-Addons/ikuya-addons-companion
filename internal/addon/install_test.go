package addon

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func writeZip(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(files[n])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "addon.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func toc(version string) string { return "## Interface: 16001\n## Version: " + version + "\n" }

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// newAddonsDir returns <tmp>/AddOns and <tmp>/AddOns/WoWify (not created).
func newAddonsDir(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "AddOns")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(root, "WoWify")
}

func TestInstallFresh(t *testing.T) {
	_, dir := newAddonsDir(t)
	z := writeZip(t, map[string]string{
		"WoWify/WoWify.toc":     toc("1.2.3"),
		"WoWify/Core/Main.lua":  "main",
		"WoWify/linkdata/x.bin": "zip-linkdata",
	})
	res, err := Install(z, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "1.2.3" || !res.NewFiles {
		t.Fatalf("result = %+v", res)
	}
	if readFile(t, filepath.Join(dir, "Core", "Main.lua")) != "main" {
		t.Fatal("file missing")
	}
	if exists(filepath.Join(dir, "linkdata")) {
		t.Fatal("zip linkdata must not be written")
	}
	if exists(dir+".new") || exists(dir+".old") {
		t.Fatal("staging left behind")
	}
}

func TestInstallFreshParentMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nope", "AddOns", "WoWify")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.0.0")})
	if _, err := Install(z, dir); err == nil {
		t.Fatal("expected error")
	}
	if exists(filepath.Dir(dir)) {
		t.Fatal("must not create the AddOns tree")
	}
}

func TestInstallOverExistingKeepsLinkdata(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "linkdata", "slot1.ttf"), "sentinel")
	z := writeZip(t, map[string]string{
		"WoWify/WoWify.toc":     toc("1.1.0"),
		"WoWify/linkdata/x.ttf": "from-zip",
	})
	res, err := Install(z, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "1.1.0" {
		t.Fatalf("version %q", res.Version)
	}
	if readFile(t, filepath.Join(dir, "linkdata", "slot1.ttf")) != "sentinel" {
		t.Fatal("linkdata changed")
	}
	if exists(filepath.Join(dir, "linkdata", "x.ttf")) {
		t.Fatal("zip linkdata written")
	}
	if exists(dir+".new") || exists(dir+".old") {
		t.Fatal("staging left behind")
	}
}

func TestInstallReportsNewFilesOnlyWhenAdded(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "Core", "Main.lua"), "old")
	z := writeZip(t, map[string]string{
		"WoWify/WoWify.toc":    toc("1.0.1"),
		"WoWify/core/main.LUA": "new", // case differs only
	})
	res, err := Install(z, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.NewFiles {
		t.Fatal("NewFiles should be false")
	}
	z = writeZip(t, map[string]string{
		"WoWify/WoWify.toc":    toc("1.0.2"),
		"WoWify/core/main.LUA": "new",
		"WoWify/Extra.lua":     "x",
	})
	res, err = Install(z, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.NewFiles {
		t.Fatal("NewFiles should be true")
	}
}

func TestInstallRemovesFilesGoneFromNewVersion(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "Old.lua"), "old")
	writeFile(t, filepath.Join(dir, "OldDir", "a.lua"), "old")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "Old.lua")) || exists(filepath.Join(dir, "OldDir")) {
		t.Fatal("stale files remain")
	}
}

func TestInstallRejectsZipSlip(t *testing.T) {
	bad := []string{
		"WoWify/../evil.lua",
		"../evil.lua",
		"/abs/evil.lua",
		"C:/evil.lua",
		"C:evil.lua",
		"WoWify/C:/evil.lua",
		"\\evil.lua",
		"WoWify\\..\\evil.lua",
		"WoWify/sub/../../evil.lua",
	}
	for _, name := range bad {
		_, dir := newAddonsDir(t)
		z := writeZip(t, map[string]string{
			"WoWify/WoWify.toc": toc("1.0.0"),
			name:                "evil",
		})
		_, err := Install(z, dir)
		if !errors.Is(err, ErrBadArchive) {
			t.Errorf("%q: err = %v", name, err)
		}
		if exists(dir) || exists(dir+".new") || exists(filepath.Join(filepath.Dir(dir), "evil.lua")) {
			t.Errorf("%q: something was written", name)
		}
	}
}

func TestInstallRejectsWrongLayout(t *testing.T) {
	cases := map[string]map[string]string{
		"no toc":       {"WoWify/Main.lua": "x"},
		"toc at root":  {"WoWify.toc": toc("1.0.0")},
		"other folder": {"Other/WoWify.toc": toc("1.0.0")},
		"two folders":  {"WoWify/WoWify.toc": toc("1.0.0"), "Other/a.lua": "x"},
		"wrong case":   {"wowify/WoWify.toc": toc("1.0.0")},
		"loose file":   {"WoWify/WoWify.toc": toc("1.0.0"), "readme.txt": "x"},
		"empty":        {},
	}
	for name, files := range cases {
		_, dir := newAddonsDir(t)
		z := writeZip(t, files)
		if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
			t.Errorf("%s: err = %v", name, err)
		}
		if exists(dir) {
			t.Errorf("%s: dir created", name)
		}
	}
}

func TestInstallRejectsNotAZip(t *testing.T) {
	for _, pkg := range allPackages {
		t.Run(pkg.Root, func(t *testing.T) {
			_, dir := packageDir(t, pkg)
			p := filepath.Join(t.TempDir(), "x.zip")
			writeFile(t, p, "not a zip")
			if _, err := pkg.Install(p, dir); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("err = %v", err)
			}
			if exists(dir) || exists(dir+".new") {
				t.Fatal("something was written")
			}
		})
	}
}

func TestInstallRejectsOversizedArchive(t *testing.T) {
	for _, pkg := range allPackages {
		t.Run(pkg.Root, func(t *testing.T) {
			_, dir := packageDir(t, pkg)
			files := map[string]string{pkg.Root + "/" + pkg.TOC: toc("1.0.0")}
			for i := range maxEntries + 1 {
				files[pkg.Root+"/f"+strings.Repeat("a", 1)+string(rune('a'+i%26))+strconv.Itoa(i)+".lua"] = "x"
			}
			z := writeZip(t, files)
			if _, err := pkg.Install(z, dir); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("too many entries: err = %v", err)
			}

			big := strings.Repeat("a", 1<<20)
			files = map[string]string{pkg.Root + "/" + pkg.TOC: toc("1.0.0")}
			for i := range 65 {
				files[pkg.Root+"/big"+strconv.Itoa(i)] = big
			}
			z = writeZip(t, files)
			if _, err := pkg.Install(z, dir); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("too large: err = %v", err)
			}
			if exists(dir) || exists(dir+".new") {
				t.Fatal("something was written")
			}
		})
	}
}

func TestInstallRefusesDevInstall(t *testing.T) {
	_, dir := newAddonsDir(t)
	target := filepath.Join(t.TempDir(), "checkout")
	writeFile(t, filepath.Join(target, "WoWify.toc"), toc("0.0.0-dev"))
	makeJunction(t, dir, target)
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.0.0")})
	_, err := Install(z, dir)
	if !errors.Is(err, ErrDevInstall) {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, filepath.Join(target, "WoWify.toc")) != toc("0.0.0-dev") {
		t.Fatal("checkout modified")
	}
}

// snapshot returns relative path -> content for every file under dir.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out[rel] = readFile(t, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInstallFailureRestoresOldFiles(t *testing.T) {
	zipFiles := map[string]string{
		"WoWify/WoWify.toc": toc("2.0.0"),
		"WoWify/New.lua":    "new",
		"WoWify/Core/a.lua": "newa",
	}
	// Count renames in a successful run, then fail on each one in turn.
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })

	calls := 0
	moveEntry = func(a, b string) error { calls++; return os.Rename(a, b) }
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "Old.lua"), "old")
	writeFile(t, filepath.Join(dir, "Core", "a.lua"), "olda")
	writeFile(t, filepath.Join(dir, "linkdata", "s.ttf"), "sentinel")
	if _, err := Install(writeZip(t, zipFiles), dir); err != nil {
		t.Fatal(err)
	}
	total := calls
	if total < 6 {
		t.Fatalf("only %d moves", total)
	}

	for n := 1; n <= total; n++ {
		_, dir := newAddonsDir(t)
		writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
		writeFile(t, filepath.Join(dir, "Old.lua"), "old")
		writeFile(t, filepath.Join(dir, "Core", "a.lua"), "olda")
		writeFile(t, filepath.Join(dir, "linkdata", "s.ttf"), "sentinel")
		before := snapshot(t, dir)

		calls = 0
		failed := false
		moveEntry = func(a, b string) error {
			calls++
			if calls == n && !failed {
				failed = true
				return errors.New("sharing violation")
			}
			return os.Rename(a, b)
		}
		_, err := Install(writeZip(t, zipFiles), dir)
		if err == nil {
			t.Fatalf("fail at move %d: expected error", n)
		}
		after := snapshot(t, dir)
		if len(before) != len(after) {
			t.Fatalf("fail at move %d: before %v after %v", n, before, after)
		}
		for k, v := range before {
			if after[k] != v {
				t.Fatalf("fail at move %d: %s = %q, want %q", n, k, after[k], v)
			}
		}
		if exists(dir+".new") || exists(dir+".old") {
			t.Fatalf("fail at move %d: staging left behind", n)
		}
	}
}

func TestInstallFreshFailureRemovesWhatWasAdded(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	calls := 0
	moveEntry = func(a, b string) error {
		calls++
		if calls == 2 {
			return errors.New("boom")
		}
		return os.Rename(a, b)
	}
	_, dir := newAddonsDir(t)
	z := writeZip(t, map[string]string{
		"WoWify/WoWify.toc": toc("1.0.0"),
		"WoWify/A.lua":      "a",
		"WoWify/B.lua":      "b",
	})
	if _, err := Install(z, dir); err == nil {
		t.Fatal("expected error")
	}
	if exists(dir) || exists(dir+".new") || exists(dir+".old") {
		t.Fatal("leftovers after failed fresh install")
	}
}

func TestInstallCleansLeftovers(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	markDir(t, dir+".new")
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".new", "junk.lua"), "junk")
	writeFile(t, filepath.Join(dir+".old", "junk2.lua"), "junk")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if exists(dir+".new") || exists(dir+".old") {
		t.Fatal("leftovers remain")
	}
	if exists(filepath.Join(dir, "junk.lua")) {
		t.Fatal("junk leaked into addon")
	}
}

func markDir(t *testing.T, dir string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, stagingMarker), "")
}

func TestInstallLeavesAForeignStagingFolderAlone(t *testing.T) {
	for _, suffix := range []string{".old", ".new"} {
		_, dir := newAddonsDir(t)
		writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
		writeFile(t, filepath.Join(dir+suffix, "mine.lua"), "precious")
		before := snapshot(t, dir)
		z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
		_, err := Install(z, dir)
		if !errors.Is(err, ErrStagingInTheWay) {
			t.Fatalf("%s: err = %v", suffix, err)
		}
		if !strings.Contains(err.Error(), dir+suffix) {
			t.Fatalf("%s: error does not name the folder: %v", suffix, err)
		}
		if readFile(t, filepath.Join(dir+suffix, "mine.lua")) != "precious" {
			t.Fatalf("%s: foreign folder changed", suffix)
		}
		after := snapshot(t, dir)
		if len(after) != len(before) || after["WoWify.toc"] != toc("1.0.0") {
			t.Fatalf("%s: addon changed: %v", suffix, after)
		}
	}
}

func TestInstallForeignStagingBlocksBeforeAnythingIsCleaned(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	markDir(t, dir+".new")
	writeFile(t, filepath.Join(dir+".new", "junk.lua"), "junk")
	writeFile(t, filepath.Join(dir+".old", "mine.lua"), "precious")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
	if _, err := Install(z, dir); !errors.Is(err, ErrStagingInTheWay) {
		t.Fatalf("err = %v", err)
	}
	if !exists(filepath.Join(dir+".new", "junk.lua")) {
		t.Fatal("our own leftover was cleared although the install was refused")
	}
}

func TestInstallWritesTheMarkerToItsStagingFolderOnly(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	var newMarked, oldMarked []bool
	moveEntry = func(a, b string) error {
		newMarked = append(newMarked, exists(filepath.Join(dir+".new", stagingMarker)))
		oldMarked = append(oldMarked, exists(filepath.Join(dir+".old", stagingMarker)))
		return os.Rename(a, b)
	}
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0"), "WoWify/A.lua": "a"})
	res, err := Install(z, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(newMarked) == 0 || !newMarked[0] || !oldMarked[0] {
		t.Fatalf("staging folders were not marked: %v %v", newMarked, oldMarked)
	}
	if exists(filepath.Join(dir, stagingMarker)) {
		t.Fatal("marker leaked into the addon")
	}
	if !res.NewFiles {
		t.Fatal("A.lua is new")
	}

	// Same files again: the marker must not be what makes it look new.
	res, err = Install(z, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.NewFiles {
		t.Fatal("marker counted as a new file")
	}
}

func TestInstallRestoresFilesFromAnInterruptedUpdate(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".old", "Kept.lua"), "kept")
	writeFile(t, filepath.Join(dir+".old", "Core", "a.lua"), "core")
	// Stop the update once the leftover is handled, so the restored files show.
	moveEntry = func(a, b string) error {
		if strings.HasPrefix(a, dir+".new") {
			return errors.New("sharing violation")
		}
		return os.Rename(a, b)
	}
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
	if _, err := Install(z, dir); err == nil {
		t.Fatal("expected error")
	}
	if readFile(t, filepath.Join(dir, "Kept.lua")) != "kept" || readFile(t, filepath.Join(dir, "Core", "a.lua")) != "core" {
		t.Fatal("leftover files were not restored")
	}
	if exists(dir + ".old") {
		t.Fatal(".old left behind")
	}
}

func TestInstallRestoreOfLeftoverPutsBackMissingEntries(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".old", "Kept.lua"), "kept")
	writeFile(t, filepath.Join(dir+".old", "WoWify.toc"), toc("0.9.0"))
	err := restoreLeftover(dir, dir+".old")
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(dir, "Kept.lua")) != "kept" {
		t.Fatal("missing entry not restored")
	}
	if readFile(t, filepath.Join(dir, "WoWify.toc")) != toc("1.0.0") {
		t.Fatal("existing entry overwritten")
	}
	if exists(filepath.Join(dir, stagingMarker)) {
		t.Fatal("marker restored into the addon")
	}
}

func TestInstallKeepsLeftoverWhenRestoreFails(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	moveEntry = func(a, b string) error { return errors.New("sharing violation") }
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".old", "Kept.lua"), "kept")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
	if _, err := Install(z, dir); err == nil {
		t.Fatal("expected error")
	}
	if readFile(t, filepath.Join(dir+".old", "Kept.lua")) != "kept" {
		t.Fatal(".old was not kept")
	}
	if readFile(t, filepath.Join(dir, "WoWify.toc")) != toc("1.0.0") {
		t.Fatal("addon changed")
	}
}

func TestInstallFailedRollbackNamesTheOldFolder(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "Old.lua"), "old")
	writeFile(t, filepath.Join(dir, "linkdata", "s.ttf"), "sentinel")
	oldDir, newDir := dir+".old", dir+".new"
	moveEntry = func(a, b string) error {
		// Moving the new files in fails, and so does putting the old ones back.
		if strings.HasPrefix(a, newDir) || strings.HasPrefix(a, oldDir) {
			return errors.New("sharing violation")
		}
		return os.Rename(a, b)
	}
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("2.0.0")})
	_, err := Install(z, dir)
	if err == nil || !strings.Contains(err.Error(), oldDir) {
		t.Fatalf("error does not name %s: %v", oldDir, err)
	}
	if readFile(t, filepath.Join(oldDir, "Old.lua")) != "old" ||
		readFile(t, filepath.Join(oldDir, "WoWify.toc")) != toc("1.0.0") {
		t.Fatal("old files are not in .old")
	}
	if readFile(t, filepath.Join(dir, "linkdata", "s.ttf")) != "sentinel" {
		t.Fatal("linkdata changed")
	}

	// A later run puts them back.
	moveEntry = orig
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(dir, "WoWify.toc")) != toc("2.0.0") {
		t.Fatal("second install did not apply")
	}
}

func TestInstallRejectsReservedAndTrailingDotNames(t *testing.T) {
	bad := []string{
		"WoWify/sub/NUL",
		"WoWify/aux.lua",
		"WoWify/com1.txt",
		"WoWify/Lpt9",
		"WoWify/con/a.lua",
		"WoWify/linkdata./a.ttf",
		"WoWify/a.lua.",
		"WoWify/a ",
	}
	for _, name := range bad {
		_, dir := newAddonsDir(t)
		z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.0.0"), name: "x"})
		if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
			t.Errorf("%q: err = %v", name, err)
		}
		if exists(dir) || exists(dir+".new") {
			t.Errorf("%q: something was written", name)
		}
	}
	// Names that merely look similar are fine.
	_, dir := newAddonsDir(t)
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.0.0"), "WoWify/console.lua": "x", "WoWify/com10.lua": "x"})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRejectsArchiveOverTheSizeCapAndKeepsOldInstall(t *testing.T) {
	for _, pkg := range allPackages {
		t.Run(pkg.Root, func(t *testing.T) {
			orig := maxTotalBytes
			t.Cleanup(func() { maxTotalBytes = orig })
			maxTotalBytes = 100
			_, dir := packageDir(t, pkg)
			writeFile(t, filepath.Join(dir, pkg.TOC), toc("1.0.0"))
			writeFile(t, filepath.Join(dir, "Old.lua"), "old")
			before := snapshot(t, dir)
			z := writeZip(t, map[string]string{
				pkg.Root + "/" + pkg.TOC: toc("2.0.0"),
				pkg.Root + "/Big.lua":    strings.Repeat("a", 200),
			})
			if _, err := pkg.Install(z, dir); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("err = %v", err)
			}
			after := snapshot(t, dir)
			if len(after) != len(before) || after["Old.lua"] != "old" || after[pkg.TOC] != toc("1.0.0") {
				t.Fatalf("old install changed: %v", after)
			}
			if exists(dir+".new") || exists(dir+".old") {
				t.Fatal("staging left behind")
			}

			// The real decompressed size is enforced as well, whatever the headers say.
			zr, err := zip.OpenReader(z)
			if err != nil {
				t.Fatal(err)
			}
			defer zr.Close()
			var files []archiveFile
			for _, f := range zr.File {
				files = append(files, archiveFile{zf: f, rel: strings.TrimPrefix(f.Name, pkg.Root+"/")})
			}
			stage := filepath.Join(t.TempDir(), "stage")
			if err := unpack(stage, files, nil); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("unpack err = %v", err)
			}
		})
	}
}

func TestInstallSkipsLinkdataInAnyCase(t *testing.T) {
	_, dir := newAddonsDir(t)
	z := writeZip(t, map[string]string{
		"WoWify/WoWify.toc":     toc("1.0.0"),
		"WoWify/LinkData/x.ttf": "from-zip",
	})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "LinkData")) || exists(filepath.Join(dir, "linkdata")) {
		t.Fatal("zip linkdata written")
	}
}

func TestInstallRejectsSymlinkEntries(t *testing.T) {
	for _, pkg := range allPackages {
		t.Run(pkg.Root, func(t *testing.T) {
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			for _, e := range []struct {
				name string
				mode os.FileMode
				body string
			}{
				{pkg.Root + "/" + pkg.TOC, 0o644, toc("1.0.0")},
				{pkg.Root + "/link.lua", os.ModeSymlink | 0o777, "../../outside"},
			} {
				h := &zip.FileHeader{Name: e.name}
				h.SetMode(e.mode)
				w, err := zw.CreateHeader(h)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write([]byte(e.body)); err != nil {
					t.Fatal(err)
				}
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			z := filepath.Join(t.TempDir(), "link.zip")
			if err := os.WriteFile(z, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			_, dir := packageDir(t, pkg)
			if _, err := pkg.Install(z, dir); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("err = %v", err)
			}
			if exists(dir) || exists(dir+".new") {
				t.Fatal("something was written")
			}
		})
	}
}

func TestInstallRejectsAFileNamedLikeTheRoot(t *testing.T) {
	_, dir := newAddonsDir(t)
	z := writeZip(t, map[string]string{"WoWify": "file", "WoWify/WoWify.toc": toc("1.0.0")})
	if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
	z = writeZip(t, map[string]string{"WoWify": "file"})
	if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("lone file: err = %v", err)
	}
}

func TestInstallDevInstallLeavesStagingAlone(t *testing.T) {
	_, dir := newAddonsDir(t)
	target := filepath.Join(t.TempDir(), "checkout")
	writeFile(t, filepath.Join(target, "WoWify.toc"), toc("0.0.0-dev"))
	makeJunction(t, dir, target)
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".old", "Kept.lua"), "kept")
	writeFile(t, filepath.Join(dir+".new", "mine.lua"), "mine")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.0.0")})
	if _, err := Install(z, dir); !errors.Is(err, ErrDevInstall) {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, filepath.Join(dir+".old", "Kept.lua")) != "kept" || readFile(t, filepath.Join(dir+".new", "mine.lua")) != "mine" {
		t.Fatal("staging folders touched")
	}
	if exists(filepath.Join(target, "Kept.lua")) {
		t.Fatal("checkout modified")
	}
}

func TestInstallDropsAFinishedLeftoverWithoutRestoringIt(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("2.0.0"))
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".old", doneSentinel), "")
	writeFile(t, filepath.Join(dir+".old", "Gone.lua"), "from the previous version")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("2.1.0")})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "Gone.lua")) {
		t.Fatal("a finished swap's leftover was restored into the new install")
	}
	if exists(dir+".old") || exists(dir+".new") {
		t.Fatal("staging left behind")
	}
	if exists(filepath.Join(dir, doneSentinel)) || exists(filepath.Join(dir, stagingMarker)) {
		t.Fatal("bookkeeping file leaked into the addon")
	}
}

func TestInstallFinishedSwapWhoseCleanupFailedIsNotRestoredLater(t *testing.T) {
	orig := removeEntry
	t.Cleanup(func() { removeEntry = orig })
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "Old.lua"), "old")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("2.0.0")})
	removeEntry = func(string) error { return errors.New("sharing violation") }
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dir+".old", stagingMarker)) || !exists(filepath.Join(dir+".old", doneSentinel)) {
		t.Fatal("a stuck .old must keep its marker and carry the sentinel")
	}
	removeEntry = orig
	z = writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("3.0.0")})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "Old.lua")) {
		t.Fatal("old version's file was mixed into the new install")
	}
	if exists(dir + ".old") {
		t.Fatal(".old left behind")
	}
}

func TestInstallRejectsAnArchiveEntryNamedLikeTheSentinel(t *testing.T) {
	for _, name := range []string{"WoWify/" + doneSentinel, "WoWify/.WoWify-Done"} {
		_, dir := newAddonsDir(t)
		z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.0.0"), name: ""})
		if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
			t.Errorf("%q: err = %v", name, err)
		}
		if exists(dir) {
			t.Errorf("%q: dir created", name)
		}
	}
}

func TestRemoveStagingKeepsTheMarkerWhenAnEntryFails(t *testing.T) {
	orig := removeEntry
	t.Cleanup(func() { removeEntry = orig })
	stage := filepath.Join(t.TempDir(), "stage")
	markDir(t, stage)
	writeFile(t, filepath.Join(stage, doneSentinel), "")
	writeFile(t, filepath.Join(stage, "a.lua"), "a")
	writeFile(t, filepath.Join(stage, "b", "c.lua"), "c")
	removeEntry = func(p string) error {
		if filepath.Base(p) == "a.lua" {
			return errors.New("sharing violation")
		}
		return os.RemoveAll(p)
	}
	if err := removeStaging(stage); err == nil {
		t.Fatal("expected the first error")
	}
	if !exists(filepath.Join(stage, stagingMarker)) {
		t.Fatal("marker removed while an entry was still there")
	}
	removeEntry = orig
	if err := removeStaging(stage); err != nil {
		t.Fatal(err)
	}
	if exists(stage) {
		t.Fatal("folder not removed")
	}
	if err := removeStaging(stage); err != nil {
		t.Fatalf("removing a missing folder: %v", err)
	}
}

func TestInstallTreatsAnEmptyStagingFolderAsOurs(t *testing.T) {
	for _, suffix := range []string{".old", ".new"} {
		_, dir := newAddonsDir(t)
		writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
		if err := os.Mkdir(dir+suffix, 0o755); err != nil {
			t.Fatal(err)
		}
		z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
		if _, err := Install(z, dir); err != nil {
			t.Fatalf("%s: %v", suffix, err)
		}
		if exists(dir + suffix) {
			t.Fatalf("%s: left behind", suffix)
		}
	}
}

func TestInstallRefusesALeftoverHoldingLinkdata(t *testing.T) {
	for _, done := range []bool{false, true} {
		_, dir := newAddonsDir(t)
		writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
		markDir(t, dir+".old")
		if done {
			writeFile(t, filepath.Join(dir+".old", doneSentinel), "")
		}
		writeFile(t, filepath.Join(dir+".old", "LinkData", "slot1.ttf"), "precious")
		writeFile(t, filepath.Join(dir+".old", "Kept.lua"), "kept")
		beforeOld := snapshot(t, dir+".old")
		beforeAddon := snapshot(t, dir)
		z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
		if _, err := Install(z, dir); !errors.Is(err, ErrStagingInTheWay) {
			t.Fatalf("done=%v: err = %v", done, err)
		}
		afterOld := snapshot(t, dir+".old")
		if len(afterOld) != len(beforeOld) || afterOld[filepath.Join("LinkData", "slot1.ttf")] != "precious" {
			t.Fatalf("done=%v: .old changed: %v", done, afterOld)
		}
		afterAddon := snapshot(t, dir)
		if len(afterAddon) != len(beforeAddon) || afterAddon["WoWify.toc"] != toc("1.0.0") {
			t.Fatalf("done=%v: addon changed: %v", done, afterAddon)
		}
	}
}

func TestInstallMarksBeforeMovingAndSignsOffOnlyAtTheEnd(t *testing.T) {
	orig := moveEntry
	t.Cleanup(func() { moveEntry = orig })
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "Old.lua"), "old")
	moves := 0
	moveEntry = func(a, b string) error {
		moves++
		if !exists(filepath.Join(dir+".new", stagingMarker)) || !exists(filepath.Join(dir+".old", stagingMarker)) {
			t.Errorf("move %d happened before both folders were marked", moves)
		}
		if exists(filepath.Join(dir+".old", doneSentinel)) {
			t.Errorf("move %d: sentinel written before the swap finished", moves)
		}
		return os.Rename(a, b)
	}
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0"), "WoWify/A.lua": "a"})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	if moves == 0 {
		t.Fatal("no moves observed")
	}
}

func TestInstallLeavesTheCoverFolderAlone(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	writeFile(t, filepath.Join(dir, "art", "a001.tga"), "cover")
	writeFile(t, filepath.Join(dir, "art", "index"), "index")
	z := writeZip(t, map[string]string{
		"WoWify/WoWify.toc":   toc("1.1.0"),
		"WoWify/Art/a001.tga": "from-zip",
		"WoWify/art/new.tga":  "from-zip",
	})
	res, err := Install(z, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "1.1.0" {
		t.Fatalf("version %q", res.Version)
	}
	if readFile(t, filepath.Join(dir, "art", "a001.tga")) != "cover" || readFile(t, filepath.Join(dir, "art", "index")) != "index" {
		t.Fatal("cover folder changed")
	}
	if exists(filepath.Join(dir, "art", "new.tga")) {
		t.Fatal("zip cover entry written")
	}
	if exists(dir+".new") || exists(dir+".old") {
		t.Fatal("staging left behind")
	}
}

func TestInstallRefusesALeftoverHoldingCovers(t *testing.T) {
	_, dir := newAddonsDir(t)
	writeFile(t, filepath.Join(dir, "WoWify.toc"), toc("1.0.0"))
	markDir(t, dir+".old")
	writeFile(t, filepath.Join(dir+".old", "ART", "a001.tga"), "precious")
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.1.0")})
	if _, err := Install(z, dir); !errors.Is(err, ErrStagingInTheWay) {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, filepath.Join(dir+".old", "ART", "a001.tga")) != "precious" {
		t.Fatal("leftover changed")
	}
}

func TestInstallBadArchiveKeepsCause(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.zip")
	if err := os.WriteFile(p, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, dir := newAddonsDir(t)
	_, err := Install(p, dir)
	if !errors.Is(err, ErrBadArchive) || !errors.Is(err, zip.ErrFormat) {
		t.Fatalf("err = %v, want ErrBadArchive wrapping zip.ErrFormat", err)
	}
}
