package update

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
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

func swapSetup(t *testing.T) (dir, exe, newExe string) {
	t.Helper()
	dir = t.TempDir()
	exe = filepath.Join(dir, "wowify-companion.exe")
	newExe = filepath.Join(dir, "wowify-companion.exe.new")
	writeFile(t, exe, "old-bytes")
	writeFile(t, newExe, "new-bytes")
	return
}

func TestSwapReplacesAndStarts(t *testing.T) {
	_, exe, newExe := swapSetup(t)
	var gotExe string
	var gotArgs []string
	s := Swapper{Exe: exe, Start: func(e string, a []string) error {
		gotExe, gotArgs = e, a
		if readFile(t, e) != "new-bytes" {
			t.Error("Start ran before the new exe was in place")
		}
		return nil
	}}
	args := []string{"-x", "y"}
	if err := s.Swap(newExe, args); err != nil {
		t.Fatal(err)
	}
	if readFile(t, exe) != "new-bytes" {
		t.Error("exe does not hold the new bytes")
	}
	if readFile(t, exe+".old") != "old-bytes" {
		t.Error(".old does not hold the old bytes")
	}
	if gotExe != exe || !reflect.DeepEqual(gotArgs, args) {
		t.Errorf("Start got %q %v", gotExe, gotArgs)
	}
	if exists(newExe) {
		t.Error("newExe should have been moved")
	}
}

func TestSwapRollsBackWhenStartFails(t *testing.T) {
	_, exe, newExe := swapSetup(t)
	boom := errors.New("cannot start")
	s := Swapper{Exe: exe, Start: func(string, []string) error { return boom }}
	err := s.Swap(newExe, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the start error", err)
	}
	if readFile(t, exe) != "old-bytes" {
		t.Error("old exe not restored")
	}
	if exists(exe + ".old") {
		t.Error(".old should be gone after rollback")
	}
}

func TestSwapRollsBackWhenMoveFails(t *testing.T) {
	dir, exe, _ := swapSetup(t)
	started := false
	s := Swapper{Exe: exe, Start: func(string, []string) error { started = true; return nil }}
	if err := s.Swap(filepath.Join(dir, "missing.exe"), nil); err == nil {
		t.Fatal("expected an error")
	}
	if started {
		t.Error("Start must not run")
	}
	if readFile(t, exe) != "old-bytes" {
		t.Error("old exe changed")
	}
	if exists(exe + ".old") {
		t.Error("nothing should have been renamed")
	}
}

func TestSwapRejectsEmptyOrDirectoryNewExe(t *testing.T) {
	dir, exe, _ := swapSetup(t)
	empty := filepath.Join(dir, "empty.exe")
	writeFile(t, empty, "")
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	s := Swapper{Exe: exe, Start: func(string, []string) error { t.Error("started"); return nil }}
	for _, p := range []string{empty, sub} {
		if err := s.Swap(p, nil); err == nil {
			t.Errorf("Swap(%q) should fail", p)
		}
	}
	if readFile(t, exe) != "old-bytes" || exists(exe+".old") {
		t.Error("disk changed")
	}
}

func TestSwapReplacesStaleOld(t *testing.T) {
	_, exe, newExe := swapSetup(t)
	writeFile(t, exe+".old", "stale")
	s := Swapper{Exe: exe, Start: func(string, []string) error { return nil }}
	if err := s.Swap(newExe, nil); err != nil {
		t.Fatal(err)
	}
	if readFile(t, exe+".old") != "old-bytes" {
		t.Error(".old should hold the previous exe, not the stale file")
	}
	if readFile(t, exe) != "new-bytes" {
		t.Error("exe not replaced")
	}
}

func TestWritable(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "wowify-companion.exe")
	if err := (Swapper{Exe: exe}).Writable(); err != nil {
		t.Fatalf("writable dir: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("probe left %d files behind", len(entries))
	}
	// A read-only attribute on a Windows directory does not block creating
	// files, so a folder that does not exist stands in for "not writable".
	bad := filepath.Join(dir, "nope", "wowify-companion.exe")
	err := (Swapper{Exe: bad}).Writable()
	if !errors.Is(err, ErrNotWritable) {
		t.Fatalf("err = %v, want ErrNotWritable", err)
	}
}

func TestCleanupOld(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "a.exe")
	writeFile(t, exe, "live")
	writeFile(t, exe+".old", "old")
	other := filepath.Join(dir, "b.exe.old")
	writeFile(t, other, "other")
	CleanupOld(exe)
	if exists(exe + ".old") {
		t.Error(".old should be removed")
	}
	if !exists(exe) || !exists(other) {
		t.Error("only exe.old may be removed")
	}
	CleanupOld(exe) // missing: silent

	d := filepath.Join(dir, "c.exe")
	if err := os.MkdirAll(filepath.Join(d+".old", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	CleanupOld(d)
	if !exists(filepath.Join(d+".old", "inner")) {
		t.Error("a directory named .old must be left alone")
	}
}

func TestWritableKeepsCause(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-dir", "wowify.exe")
	err := Swapper{Exe: missing}.Writable()
	if !errors.Is(err, ErrNotWritable) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotWritable wrapping fs.ErrNotExist", err)
	}
}

// The program file keeps whatever name the player has it under: an update
// replaces the running file at its own path and never moves it to a new name.
func TestSwapTargetsTheRunningFileWhateverItIsCalled(t *testing.T) {
	for _, name := range []string{"wowify-companion.exe", "IkuyaAddonCompanion.exe", "my companion (copy).exe"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, name)
			newExe := filepath.Join(dir, "download.tmp")
			writeFile(t, exe, "old-bytes")
			writeFile(t, newExe, "new-bytes")
			var started string
			s := Swapper{Exe: exe, Start: func(e string, _ []string) error { started = e; return nil }}
			if err := s.Swap(newExe, nil); err != nil {
				t.Fatal(err)
			}
			if started != exe || readFile(t, exe) != "new-bytes" || readFile(t, exe+".old") != "old-bytes" {
				t.Errorf("started %q; exe %q, old %q", started, readFile(t, exe), readFile(t, exe+".old"))
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 {
				t.Errorf("the folder holds %d files, want the exe and its .old copy", len(entries))
			}
		})
	}
}

func TestSwapperDefaultsToTheRunningProgramsOwnPath(t *testing.T) {
	want, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err = filepath.EvalSymlinks(want)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := (Swapper{}).exe(); err != nil || got != want {
		t.Errorf("exe() = %q, %v; want %q", got, err, want)
	}
}
