package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mkdir(t *testing.T, p string, files ...string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(p, f), []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestChooseDir(t *testing.T) {
	failing := errors.New("the folder is in use")
	cases := []struct {
		name       string
		newExists  bool
		oldExists  bool
		failFirst  int // renames that fail before one works; -1 means always
		wantNew    bool
		wantOld    bool // the old folder still holds its file afterwards
		wantRenAt  int  // rename calls
		wantSleeps int
		wantNote   string
	}{
		{name: "new exists and old does not", newExists: true, wantNew: true},
		{name: "only old exists and the rename works", oldExists: true, wantNew: true, wantRenAt: 1,
			wantNote: "settings folder moved"},
		{name: "the rename fails once, then works", oldExists: true, failFirst: 1, wantNew: true, wantRenAt: 2, wantSleeps: 1,
			wantNote: "settings folder moved"},
		{name: "the rename keeps failing", oldExists: true, failFirst: -1, wantOld: true, wantRenAt: 5, wantSleeps: 4,
			wantNote: "settings folder could not be moved"},
		{name: "neither exists", wantNew: true},
		{name: "both exist: new wins, old untouched", newExists: true, oldExists: true, wantNew: true, wantOld: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			oldDir, newDir := filepath.Join(base, "WoWify"), filepath.Join(base, "IkuyaAddonCompanion")
			if c.newExists {
				mkdir(t, newDir, "config.json")
			}
			if c.oldExists {
				mkdir(t, oldDir, "config.json")
			}
			calls, sleeps := 0, 0
			rename := func(from, to string) error {
				calls++
				if from != oldDir || to != newDir {
					t.Errorf("rename(%q, %q)", from, to)
				}
				if c.failFirst == -1 || calls <= c.failFirst {
					return &os.LinkError{Op: "rename", Old: from, New: to, Err: failing}
				}
				return os.Rename(from, to)
			}
			sleep := func(d time.Duration) {
				sleeps++
				if d <= 0 || d > time.Second {
					t.Errorf("sleep %v", d)
				}
			}
			dir, note := ChooseDir(base, rename, 5, 500*time.Millisecond, sleep)

			want := newDir
			if c.wantOld {
				want = oldDir
				if c.newExists {
					want = newDir // both exist: the new one is used
				}
			}
			if c.failFirst == -1 {
				want = oldDir
			}
			if dir != want {
				t.Errorf("dir = %q, want %q", dir, want)
			}
			if calls != c.wantRenAt || sleeps != c.wantSleeps {
				t.Errorf("rename calls = %d (want %d), sleeps = %d (want %d)", calls, c.wantRenAt, sleeps, c.wantSleeps)
			}
			if c.wantNote == "" && note != "" || !strings.HasPrefix(note, c.wantNote) {
				t.Errorf("note = %q, want prefix %q", note, c.wantNote)
			}
			if strings.ContainsAny(note, `\/`) || strings.Contains(note, base) || strings.Contains(note, "\n") {
				t.Errorf("note must be one line without a path: %q", note)
			}
			// Nothing is ever deleted or copied.
			_, errOld := os.Stat(filepath.Join(oldDir, "config.json"))
			if c.oldExists && (errOld == nil) != c.wantOld {
				t.Errorf("old folder still holds its file = %v, want %v", errOld == nil, c.wantOld)
			}
			if c.oldExists && !c.newExists && c.wantNew {
				if b, err := os.ReadFile(filepath.Join(newDir, "config.json")); err != nil || string(b) != "config.json" {
					t.Errorf("settings did not move with the folder: %q %v", b, err)
				}
			}
			if c.oldExists && c.newExists {
				if _, err := os.Stat(filepath.Join(newDir, "config.json")); err != nil {
					t.Error("the new folder lost its file")
				}
			}
		})
	}
}

// Attempts of zero or less count as one: the rename is tried once and the
// failure is reported, with no panic.
func TestChooseDirWithNoAttemptsTriesOnce(t *testing.T) {
	for _, attempts := range []int{0, -3} {
		base := t.TempDir()
		mkdir(t, filepath.Join(base, "WoWify"), "config.json")
		calls := 0
		dir, note := ChooseDir(base, func(string, string) error { calls++; return errors.New("busy") }, attempts, 0, func(time.Duration) {})
		if calls != 1 || dir != filepath.Join(base, "WoWify") || !strings.HasPrefix(note, "settings folder could not be moved") {
			t.Errorf("attempts %d: calls = %d, dir = %q, note = %q", attempts, calls, dir, note)
		}
	}
}

func TestChooseDirEmptyBase(t *testing.T) {
	if dir, note := ChooseDir("", func(string, string) error { t.Fatal("rename"); return nil }, 5, 0, func(time.Duration) {}); dir != "" || note != "" {
		t.Errorf("dir=%q note=%q", dir, note)
	}
}

func TestDefaultPathIsInTheNewFolder(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	resolved.Store(nil)
	p := DefaultPath()
	if filepath.Base(filepath.Dir(p)) != "IkuyaAddonCompanion" || filepath.Base(p) != "config.json" {
		t.Fatalf("path = %q", p)
	}
}

func TestMigrateDirSetsTheFolderEverythingElseUses(t *testing.T) {
	base := t.TempDir()
	t.Setenv("APPDATA", base)
	t.Cleanup(func() { resolved.Store(nil) })
	mkdir(t, filepath.Join(base, "WoWify"), "config.json")
	if note := MigrateDir(); !strings.HasPrefix(note, "settings folder moved") {
		t.Fatalf("note = %q", note)
	}
	if got, want := DefaultPath(), filepath.Join(base, "IkuyaAddonCompanion", "config.json"); got != want {
		t.Errorf("DefaultPath = %q, want %q", got, want)
	}
	if _, err := os.Stat(DefaultPath()); err != nil {
		t.Errorf("the moved settings are not there: %v", err)
	}
}

func TestMigrateDirKeepsTheOldFolderWhenTheMoveFails(t *testing.T) {
	base := t.TempDir()
	t.Setenv("APPDATA", base)
	t.Cleanup(func() { resolved.Store(nil) })
	mkdir(t, filepath.Join(base, "WoWify"), "config.json")
	renameFolder = func(string, string) error { return errors.New("busy") }
	sleepFor = func(time.Duration) {}
	t.Cleanup(func() { renameFolder, sleepFor = os.Rename, time.Sleep })
	MigrateDir()
	if got, want := DefaultPath(), filepath.Join(base, "WoWify", "config.json"); got != want {
		t.Errorf("DefaultPath = %q, want the old folder %q", got, want)
	}
}
