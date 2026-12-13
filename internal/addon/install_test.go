package addon

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	sort.Strings(names)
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
	_, dir := newAddonsDir(t)
	p := filepath.Join(t.TempDir(), "x.zip")
	writeFile(t, p, "not a zip")
	if _, err := Install(p, dir); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallRejectsOversizedArchive(t *testing.T) {
	_, dir := newAddonsDir(t)
	files := map[string]string{"WoWify/WoWify.toc": toc("1.0.0")}
	for i := 0; i < maxEntries+1; i++ {
		files["WoWify/f"+strings.Repeat("a", 1)+string(rune('a'+i%26))+itoa(i)+".lua"] = "x"
	}
	z := writeZip(t, files)
	if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("too many entries: err = %v", err)
	}

	big := strings.Repeat("a", 1<<20)
	files = map[string]string{"WoWify/WoWify.toc": toc("1.0.0")}
	for i := 0; i < 65; i++ {
		files["WoWify/big"+itoa(i)] = big
	}
	z = writeZip(t, files)
	if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("too large: err = %v", err)
	}
	if exists(dir) || exists(dir+".new") {
		t.Fatal("something was written")
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

func TestInstallRefusesDevInstall(t *testing.T) {
	root, dir := newAddonsDir(t)
	target := filepath.Join(t.TempDir(), "checkout")
	writeFile(t, filepath.Join(target, "WoWify.toc"), toc("0.0.0-dev"))
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", dir, target).CombinedOutput(); err != nil {
		t.Skipf("cannot create junction: %v %s", err, out)
	}
	_ = root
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
