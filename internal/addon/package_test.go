package addon

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

var allPackages = []Package{Main, FullPlayer}

// packageDir returns <tmp>/AddOns and <tmp>/AddOns/<p.Root> (not created).
func packageDir(t *testing.T, p Package) (string, string) {
	t.Helper()
	root, _ := newAddonsDir(t)
	return root, filepath.Join(root, p.Root)
}

func TestPackageInstallFreshAndInspect(t *testing.T) {
	for _, p := range allPackages {
		t.Run(p.Root, func(t *testing.T) {
			_, dir := packageDir(t, p)
			z := writeZip(t, map[string]string{
				p.Root + "/" + p.TOC:       toc("2.3.4"),
				p.Root + "/Core/Main.lua":  "main",
				p.Root + "/linkdata/x.bin": "skipped",
			})
			res, err := p.Install(z, dir)
			if err != nil {
				t.Fatal(err)
			}
			if res.Version != "2.3.4" || !res.NewFiles {
				t.Fatalf("result = %+v", res)
			}
			st := p.Inspect(dir)
			if !st.Installed || st.Version != "2.3.4" || st.Dev {
				t.Fatalf("state = %+v", st)
			}
			if exists(filepath.Join(dir, "linkdata")) {
				t.Fatal("zip linkdata must not be written")
			}
		})
	}
}

func TestPackageInstallRejectsTheOtherPackagesArchive(t *testing.T) {
	for _, p := range allPackages {
		for _, other := range allPackages {
			if p == other {
				continue
			}
			t.Run(p.Root+" given "+other.Root, func(t *testing.T) {
				_, dir := packageDir(t, p)
				z := writeZip(t, map[string]string{other.Root + "/" + other.TOC: toc("1.0.0")})
				if _, err := p.Install(z, dir); !errors.Is(err, ErrBadArchive) {
					t.Fatalf("err = %v", err)
				}
				if exists(dir) || exists(dir+".new") {
					t.Fatal("something was written")
				}
			})
		}
	}
}

func TestPackageInstallRejectsAMissingOrForeignManifest(t *testing.T) {
	// The Main manifest inside the FullPlayer folder is not the FullPlayer one,
	// and the other way round.
	for _, p := range allPackages {
		for _, other := range allPackages {
			if p == other {
				continue
			}
			t.Run(p.Root+" with "+other.TOC, func(t *testing.T) {
				_, dir := packageDir(t, p)
				z := writeZip(t, map[string]string{p.Root + "/" + other.TOC: toc("1.0.0")})
				if _, err := p.Install(z, dir); !errors.Is(err, ErrBadArchive) {
					t.Fatalf("err = %v", err)
				}
				if exists(dir) || exists(dir+".new") || exists(dir+".old") {
					t.Fatal("something was written")
				}
			})
		}
	}
}

func TestPackageInstallRefusesAFolderNamedForAnotherPackage(t *testing.T) {
	for _, p := range allPackages {
		for _, other := range allPackages {
			if p == other {
				continue
			}
			t.Run(p.Root+" into "+other.Root, func(t *testing.T) {
				root, dir := packageDir(t, other)
				writeFile(t, filepath.Join(dir, other.TOC), toc("1.0.0"))
				before := snapshot(t, root)
				z := writeZip(t, map[string]string{p.Root + "/" + p.TOC: toc("2.0.0")})
				if _, err := p.Install(z, dir); !errors.Is(err, ErrNotOurs) {
					t.Fatalf("err = %v", err)
				}
				after := snapshot(t, root)
				if len(after) != len(before) || after[filepath.Join(other.Root, other.TOC)] != toc("1.0.0") {
					t.Fatalf("folder changed: %v", after)
				}
				if exists(filepath.Join(root, p.Root)) || exists(dir+".new") || exists(dir+".old") {
					t.Fatal("something was written")
				}
			})
		}
	}
}

func TestPackageInstallRefusesAnOddlyNamedFolder(t *testing.T) {
	root, _ := newAddonsDir(t)
	for _, name := range []string{"Other", FullPlayer.Root + "2"} {
		dir := filepath.Join(root, name)
		z := writeZip(t, map[string]string{FullPlayer.Root + "/" + FullPlayer.TOC: toc("1.0.0")})
		if _, err := FullPlayer.Install(z, dir); !errors.Is(err, ErrNotOurs) {
			t.Errorf("%s: err = %v", name, err)
		}
		if exists(dir) {
			t.Errorf("%s: created", name)
		}
	}
}

func TestPackageInstallRejectsHostileArchives(t *testing.T) {
	for _, p := range allPackages {
		t.Run(p.Root, func(t *testing.T) {
			r := p.Root
			cases := map[string]map[string]string{
				"no toc":        {r + "/Main.lua": "x"},
				"toc at root":   {p.TOC: toc("1.0.0")},
				"other folder":  {"Other/" + p.TOC: toc("1.0.0")},
				"two folders":   {r + "/" + p.TOC: toc("1.0.0"), "Other/a.lua": "x"},
				"wrong case":    {strings.ToLower(r) + "/" + p.TOC: toc("1.0.0")},
				"loose file":    {r + "/" + p.TOC: toc("1.0.0"), "readme.txt": "x"},
				"empty":         {},
				"file as root":  {r: "file", r + "/" + p.TOC: toc("1.0.0")},
				"dotdot":        {r + "/" + p.TOC: toc("1.0.0"), r + "/../evil.lua": "x"},
				"dotdot nested": {r + "/" + p.TOC: toc("1.0.0"), r + "/sub/../../evil.lua": "x"},
				"absolute":      {r + "/" + p.TOC: toc("1.0.0"), "/abs/evil.lua": "x"},
				"drive":         {r + "/" + p.TOC: toc("1.0.0"), r + "/C:/evil.lua": "x"},
				"backslash":     {r + "/" + p.TOC: toc("1.0.0"), r + "\\..\\evil.lua": "x"},
				"reserved name": {r + "/" + p.TOC: toc("1.0.0"), r + "/sub/NUL": "x"},
				"trailing dot":  {r + "/" + p.TOC: toc("1.0.0"), r + "/a.lua.": "x"},
				"marker":        {r + "/" + p.TOC: toc("1.0.0"), r + "/" + stagingMarker: ""},
				"sentinel":      {r + "/" + p.TOC: toc("1.0.0"), r + "/" + doneSentinel: ""},
			}
			for name, files := range cases {
				_, dir := packageDir(t, p)
				z := writeZip(t, files)
				if _, err := p.Install(z, dir); !errors.Is(err, ErrBadArchive) {
					t.Errorf("%s: err = %v", name, err)
				}
				if exists(dir) || exists(dir+".new") || exists(filepath.Join(filepath.Dir(dir), "evil.lua")) {
					t.Errorf("%s: something was written", name)
				}
			}
		})
	}
}

func TestPackageInstallKeepsRuntimeFoldersAndSwaps(t *testing.T) {
	for _, p := range allPackages {
		t.Run(p.Root, func(t *testing.T) {
			_, dir := packageDir(t, p)
			writeFile(t, filepath.Join(dir, p.TOC), toc("1.0.0"))
			writeFile(t, filepath.Join(dir, "Old.lua"), "old")
			writeFile(t, filepath.Join(dir, "linkdata", "s.ttf"), "sentinel")
			writeFile(t, filepath.Join(dir, "art", "a001.tga"), "cover")
			z := writeZip(t, map[string]string{p.Root + "/" + p.TOC: toc("1.1.0"), p.Root + "/New.lua": "new"})
			res, err := p.Install(z, dir)
			if err != nil {
				t.Fatal(err)
			}
			if res.Version != "1.1.0" || !res.NewFiles {
				t.Fatalf("result = %+v", res)
			}
			if exists(filepath.Join(dir, "Old.lua")) {
				t.Fatal("stale file remains")
			}
			if readFile(t, filepath.Join(dir, "linkdata", "s.ttf")) != "sentinel" ||
				readFile(t, filepath.Join(dir, "art", "a001.tga")) != "cover" {
				t.Fatal("runtime folder changed")
			}
			if exists(dir+".new") || exists(dir+".old") {
				t.Fatal("staging left behind")
			}
		})
	}
}

func TestPackageInspectReadsItsOwnManifest(t *testing.T) {
	root, _ := newAddonsDir(t)
	mainDir := filepath.Join(root, Main.Root)
	fullDir := filepath.Join(root, FullPlayer.Root)
	writeFile(t, filepath.Join(mainDir, Main.TOC), toc("1.0.0"))
	writeFile(t, filepath.Join(fullDir, FullPlayer.TOC), toc("2.0.0"))

	if st := FullPlayer.Inspect(fullDir); !st.Installed || st.Version != "2.0.0" {
		t.Fatalf("FullPlayer.Inspect = %+v", st)
	}
	if st := Main.Inspect(mainDir); !st.Installed || st.Version != "1.0.0" {
		t.Fatalf("Main.Inspect = %+v", st)
	}
	// Each package ignores the other's manifest.
	if st := FullPlayer.Inspect(mainDir); st.Installed {
		t.Fatalf("FullPlayer saw the Main manifest: %+v", st)
	}
	if st := Main.Inspect(fullDir); st.Installed {
		t.Fatalf("Main saw the FullPlayer manifest: %+v", st)
	}
	// The package-level function is Main.Inspect.
	if Inspect(mainDir) != Main.Inspect(mainDir) {
		t.Fatal("Inspect is not Main.Inspect")
	}
}

func TestPackageLevelInstallIsMainInstall(t *testing.T) {
	_, dir := packageDir(t, Main)
	z := writeZip(t, map[string]string{"WoWify/WoWify.toc": toc("1.0.0")})
	if _, err := Install(z, dir); err != nil {
		t.Fatal(err)
	}
	z = writeZip(t, map[string]string{"WoWify_FullPlayer/WoWify_FullPlayer.toc": toc("1.0.0")})
	if _, err := Install(z, dir); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
}
