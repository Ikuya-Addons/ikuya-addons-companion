package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wowify/wowify/companion/internal/config"
)

func TestMigrateAutoUpdateSavesBothKeysOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"autoUpdate":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	st := config.NewStore(p, c)
	var logged []string
	logf := func(f string, _ ...any) { logged = append(logged, f) }

	migrateAutoUpdate(st, p, logf)
	if got := st.Get(); !got.AutoUpdateAddon || !got.AutoUpdateFullPlayer {
		t.Fatalf("store after migration: %+v", got)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"autoUpdateAddon": true`) || !strings.Contains(string(b), `"autoUpdateFullPlayer": true`) {
		t.Fatalf("file = %s", b)
	}

	// The player turns one part off; a second run leaves that choice alone.
	if _, err := st.Update(func(c *config.Config) { c.AutoUpdateFullPlayer = false }); err != nil {
		t.Fatal(err)
	}
	migrateAutoUpdate(st, p, logf)
	if got := st.Get(); !got.AutoUpdateAddon || got.AutoUpdateFullPlayer {
		t.Fatalf("second run changed the store: %+v", got)
	}
	if len(logged) != 0 {
		t.Fatalf("logged %v", logged)
	}
}

func TestMigrateAutoUpdateLogsAFailedSaveAndChangesNothing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, []byte(`{"autoUpdate":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A store whose path cannot be written: its folder is a file.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st := config.NewStore(filepath.Join(blocker, "config.json"), config.Config{AutoUpdate: true})
	logs := 0
	migrateAutoUpdate(st, p, func(string, ...any) { logs++ })
	if logs != 1 {
		t.Fatalf("logged %d lines, want 1", logs)
	}
	if got := st.Get(); got.AutoUpdateAddon || got.AutoUpdateFullPlayer {
		t.Fatalf("store changed after a failed save: %+v", got)
	}
}

func TestMigrateAutoUpdateLogsAnUnreadableFileOnceAndChangesNothing(t *testing.T) {
	dir := t.TempDir()
	st := config.NewStore(filepath.Join(dir, "config.json"), config.Config{AutoUpdate: true})
	logs := 0
	migrateAutoUpdate(st, dir, func(string, ...any) { logs++ }) // a folder, not a file
	if logs != 1 {
		t.Fatalf("logged %d lines, want 1", logs)
	}
	if got := st.Get(); got.AutoUpdateAddon || got.AutoUpdateFullPlayer {
		t.Fatalf("store changed: %+v", got)
	}
}
