package spicetifycli

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestReplaceExe(t *testing.T) {
	dir := t.TempDir()
	exe, nw := filepath.Join(dir, "spicetify.exe"), filepath.Join(dir, "new")
	write(t, exe, "OLD")
	write(t, nw, "NEW")
	if err := ReplaceExe(nw, exe); err != nil {
		t.Fatal(err)
	}
	if read(t, exe) != "NEW" || read(t, exe+".old") != "OLD" {
		t.Fatalf("exe %q old %q", read(t, exe), read(t, exe+".old"))
	}
	if _, err := os.Stat(nw); err == nil {
		t.Fatal("new file still at its temp name")
	}
}

func TestReplaceExeReplacesOlderOld(t *testing.T) {
	dir := t.TempDir()
	exe, nw := filepath.Join(dir, "spicetify.exe"), filepath.Join(dir, "new")
	write(t, exe, "V2")
	write(t, exe+".old", "V1")
	write(t, nw, "V3")
	if err := ReplaceExe(nw, exe); err != nil {
		t.Fatal(err)
	}
	if read(t, exe) != "V3" || read(t, exe+".old") != "V2" {
		t.Fatalf("exe %q old %q", read(t, exe), read(t, exe+".old"))
	}
}

func TestReplaceExeWithNoExistingExe(t *testing.T) {
	dir := t.TempDir()
	exe, nw := filepath.Join(dir, "spicetify.exe"), filepath.Join(dir, "new")
	write(t, nw, "NEW")
	if err := ReplaceExe(nw, exe); err != nil {
		t.Fatal(err)
	}
	if read(t, exe) != "NEW" {
		t.Fatal("not in place")
	}
	if _, err := os.Stat(exe + ".old"); err == nil {
		t.Fatal("a .old appeared from nothing")
	}
}

func TestReplaceExePutsOldBackOnFailure(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "spicetify.exe")
	write(t, exe, "OLD")
	// The new file does not exist, so the second rename fails.
	if err := ReplaceExe(filepath.Join(dir, "missing"), exe); err == nil {
		t.Fatal("expected an error")
	}
	if read(t, exe) != "OLD" {
		t.Fatalf("old exe not restored: %q", read(t, exe))
	}
	if _, err := os.Stat(exe + ".old"); err == nil {
		t.Fatal("a .old was left after the rollback")
	}
}

func TestRepairExe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "spicetify.exe")
	write(t, exe+".old", "OLD")
	RepairExe(exe)
	if read(t, exe) != "OLD" {
		t.Fatal("not repaired")
	}
	if _, err := os.Stat(exe + ".old"); err == nil {
		t.Fatal(".old still there")
	}
	// an exe that is present is never touched
	write(t, exe, "CUR")
	write(t, exe+".old", "OLD2")
	RepairExe(exe)
	if read(t, exe) != "CUR" || read(t, exe+".old") != "OLD2" {
		t.Fatal("a present exe was disturbed")
	}
	// nothing to repair is silent
	RepairExe(filepath.Join(dir, "nothing.exe"))
}
