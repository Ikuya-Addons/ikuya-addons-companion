package spicetifycli

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type zent struct {
	name string
	body string
	mode fs.FileMode // 0 means a regular file (or a directory when the name ends in "/")
}

func buildZip(t *testing.T, ents ...zent) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range ents {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		switch {
		case e.mode != 0:
			h.SetMode(e.mode)
		case strings.HasSuffix(e.name, "/"):
			h.SetMode(fs.ModeDir | 0o755)
		default:
			h.SetMode(0o644)
		}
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
	p := filepath.Join(t.TempDir(), "in.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != dir {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUnzipHappyPath(t *testing.T) {
	zp := buildZip(t,
		zent{name: "CustomApps/"},
		zent{name: "CustomApps/marketplace/index.js", body: "js"},
		zent{name: "Extensions/a.js", body: "ext"},
		zent{name: "css-map.json", body: "{}"},
		zent{name: "spicetify.exe", body: "EXE"},
	)
	dest := t.TempDir()
	if err := Unzip(zp, dest, ""); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dest, "CustomApps", "marketplace", "index.js")) != "js" ||
		read(t, filepath.Join(dest, "css-map.json")) != "{}" ||
		read(t, filepath.Join(dest, "spicetify.exe")) != "EXE" {
		t.Fatalf("contents wrong: %v", listDir(t, dest))
	}
	for _, f := range listDir(t, dest) {
		if strings.Contains(f, ".tmp") || strings.HasSuffix(f, ".old") {
			t.Errorf("stray file %q", f)
		}
	}
}

func TestUnzipStrip(t *testing.T) {
	zp := buildZip(t,
		zent{name: "marketplace-dist/"},
		zent{name: "marketplace-dist/index.js", body: "a"},
		zent{name: "marketplace-dist/sub/style.css", body: "b"},
	)
	dest := t.TempDir()
	if err := Unzip(zp, dest, "marketplace-dist"); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dest, "index.js")) != "a" || read(t, filepath.Join(dest, "sub", "style.css")) != "b" {
		t.Fatalf("got %v", listDir(t, dest))
	}
	if _, err := os.Stat(filepath.Join(dest, "marketplace-dist")); err == nil {
		t.Fatal("the stripped folder was created")
	}
}

func TestUnzipStripRefusesEntryOutsideFolder(t *testing.T) {
	zp := buildZip(t, zent{name: "marketplace-dist/a", body: "a"}, zent{name: "other/b", body: "b"})
	dest := t.TempDir()
	if err := Unzip(zp, dest, "marketplace-dist"); err == nil {
		t.Fatal("expected an error")
	}
	if got := listDir(t, dest); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestUnzipReplacesRootExeAndKeepsOld(t *testing.T) {
	dest := t.TempDir()
	exe := filepath.Join(dest, "spicetify.exe")
	os.WriteFile(exe, []byte("OLD"), 0o755)
	zp := buildZip(t, zent{name: "spicetify.exe", body: "NEW"}, zent{name: "Themes/t.ini", body: "t"})
	if err := Unzip(zp, dest, ""); err != nil {
		t.Fatal(err)
	}
	if read(t, exe) != "NEW" || read(t, exe+".old") != "OLD" {
		t.Fatalf("exe %q old %q", read(t, exe), read(t, exe+".old"))
	}
}

func TestUnzipOverwritesExistingFiles(t *testing.T) {
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "css-map.json"), []byte("old"), 0o644)
	zp := buildZip(t, zent{name: "css-map.json", body: "new"})
	if err := Unzip(zp, dest, ""); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dest, "css-map.json")) != "new" {
		t.Fatal("not overwritten")
	}
}

func TestUnzipRefusals(t *testing.T) {
	good := zent{name: "ok.txt", body: "fine"}
	cases := map[string][]zent{
		"absolute":          {good, {name: "/abs.txt", body: "x"}},
		"drive":             {good, {name: "C:/win.txt", body: "x"}},
		"drive relative":    {good, {name: "C:evil.txt", body: "x"}},
		"parent":            {good, {name: "../evil.txt", body: "x"}},
		"nested parent":     {good, {name: "a/../../evil.txt", body: "x"}},
		"dotdot inside":     {good, {name: "a/../b.txt", body: "x"}},
		"backslash":         {good, {name: `a\b.txt`, body: "x"}},
		"backslash parent":  {good, {name: `..\evil.txt`, body: "x"}},
		"unc":               {good, {name: `//server/share/x`, body: "x"}},
		"stream name":       {good, {name: "a.txt:hidden", body: "x"}},
		"empty segment":     {good, {name: "a//b.txt", body: "x"}},
		"dot segment":       {good, {name: "./b.txt", body: "x"}},
		"trailing dot":      {good, {name: "a./b.txt", body: "x"}},
		"trailing space":    {good, {name: "a /b.txt", body: "x"}},
		"file trailing dot": {good, {name: "b.txt.", body: "x"}},
		"CON":               {good, {name: "CON", body: "x"}},
		"con lower":         {good, {name: "con", body: "x"}},
		"nul with ext":      {good, {name: "a/nul.txt", body: "x"}},
		"Aux two ext":       {good, {name: "Aux.tar.gz", body: "x"}},
		"PRN dir":           {good, {name: "prn/b.txt", body: "x"}},
		"COM1":              {good, {name: "COM1", body: "x"}},
		"com9 ext":          {good, {name: "x/com9.js", body: "x"}},
		"LPT1":              {good, {name: "LPT1.txt", body: "x"}},
		"lpt9":              {good, {name: "lpt9", body: "x"}},
		"control char":      {good, {name: "a\x01b.txt", body: "x"}},
		"symlink":           {good, {name: "link", body: "target", mode: fs.ModeSymlink | 0o777}},
		"device":            {good, {name: "dev", body: "", mode: fs.ModeDevice | 0o644}},
		"named pipe":        {good, {name: "pipe", body: "", mode: fs.ModeNamedPipe | 0o644}},
		"duplicate":         {good, {name: "d.txt", body: "1"}, {name: "d.txt", body: "2"}},
		"duplicate by case": {good, {name: "d.txt", body: "1"}, {name: "D.TXT", body: "2"}},
		"file then dir":     {good, {name: "x", body: "1"}, {name: "x/y.txt", body: "2"}},
		"dir then file":     {good, {name: "x/y.txt", body: "2"}, {name: "x", body: "1"}},
	}
	for name, ents := range cases {
		t.Run(name, func(t *testing.T) {
			zp := buildZip(t, ents...)
			dest := t.TempDir()
			if err := Unzip(zp, dest, ""); err == nil {
				t.Fatal("expected an error")
			}
			if got := listDir(t, dest); len(got) != 0 {
				t.Fatalf("left behind: %v", got)
			}
			parent := filepath.Dir(dest)
			if _, err := os.Stat(filepath.Join(parent, "evil.txt")); err == nil {
				t.Fatal("escaped the destination")
			}
		})
	}
}

func TestUnzipEntryLimit(t *testing.T) {
	old := maxEntries
	maxEntries = 5
	defer func() { maxEntries = old }()
	var ents []zent
	for i := range 6 {
		ents = append(ents, zent{name: fmt.Sprintf("f%d", i), body: "x"})
	}
	dest := t.TempDir()
	if err := Unzip(buildZip(t, ents...), dest, ""); err == nil {
		t.Fatal("expected an error")
	}
	if got := listDir(t, dest); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
	// exactly at the limit is fine
	if err := Unzip(buildZip(t, ents[:5]...), t.TempDir(), ""); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
}

func TestUnzipSizeLimit(t *testing.T) {
	old := maxUnpacked
	maxUnpacked = 1000
	defer func() { maxUnpacked = old }()
	dest := t.TempDir()
	zp := buildZip(t, zent{name: "a", body: strings.Repeat("a", 600)}, zent{name: "b", body: strings.Repeat("b", 600)})
	if err := Unzip(zp, dest, ""); err == nil {
		t.Fatal("expected an error")
	}
	if got := listDir(t, dest); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestUnzipDeclaredSizeLie(t *testing.T) {
	// The running total is enforced on the bytes actually written, whatever
	// the headers claim, and the files already written are taken away again.
	old := maxUnpacked
	maxUnpacked = 1000
	defer func() { maxUnpacked = old }()
	dest := t.TempDir()
	zp := buildZip(t, zent{name: "a", body: strings.Repeat("a", 600)}, zent{name: "b", body: strings.Repeat("b", 600)})
	if err := unzipChecked(zp, dest, "", false); err == nil {
		t.Fatal("expected an error")
	}
	if got := listDir(t, dest); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestUnzipNotAZip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.zip")
	os.WriteFile(p, []byte("not a zip"), 0o644)
	if err := Unzip(p, t.TempDir(), ""); err == nil {
		t.Fatal("expected an error")
	}
	if err := Unzip(filepath.Join(t.TempDir(), "missing.zip"), t.TempDir(), ""); err == nil {
		t.Fatal("expected an error")
	}
}

func TestUnzipAllowsNamesThatOnlyLookReserved(t *testing.T) {
	zp := buildZip(t, zent{name: "console.js", body: "1"}, zent{name: "com10.txt", body: "2"},
		zent{name: "lpt0", body: "3"}, zent{name: "aux1/x.txt", body: "4"}, zent{name: "my.con", body: "5"})
	if err := Unzip(zp, t.TempDir(), ""); err != nil {
		t.Fatal(err)
	}
}
