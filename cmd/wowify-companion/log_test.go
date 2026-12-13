package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenLogWritesNextToTheConfig(t *testing.T) {
	dir := t.TempDir()
	logf, path, closeLog := openLog(filepath.Join(dir, "config.json"))
	logf("hello %d", 1)
	closeLog()
	if path != filepath.Join(dir, "companion.log") {
		t.Fatalf("log path %q", path)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), "hello 1") {
		t.Fatalf("log content %q, %v", b, err)
	}
}

// With no config path there is no %APPDATA%: the log must not fall back to a
// temp folder, and the program must still run.
func TestOpenLogWithoutAppDataIsANoOp(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	logf, path, closeLog := openLog("")
	logf("ignored")
	closeLog()
	if path != "" {
		t.Fatalf("path %q, want none", path)
	}
	entries, _ := os.ReadDir(tmp)
	if len(entries) != 0 {
		t.Fatalf("the temp folder was written to: %v", entries)
	}
}

func TestOpenLogUnopenableIsANoOp(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// The log directory would have to be created under a regular file.
	logf, path, closeLog := openLog(filepath.Join(blocker, "WoWify", "config.json"))
	logf("ignored")
	closeLog()
	if path != "" {
		t.Fatalf("path %q, want none", path)
	}
}
