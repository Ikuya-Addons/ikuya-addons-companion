package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStoreUpdateRollsBackOnSaveError(t *testing.T) {
	dir := t.TempDir()
	// A regular file where the config directory should be makes Save fail.
	blocker := filepath.Join(dir, "blocker")
	write(t, blocker, []byte("x"))
	p := filepath.Join(blocker, "c.json")

	s := NewStore(p, Config{WowDir: "old"})
	got, err := s.Update(func(c *Config) { c.WowDir = "new" })
	if err == nil {
		t.Fatal("want save error")
	}
	if got.WowDir != "old" || s.Get().WowDir != "old" {
		t.Fatalf("value changed despite save error: got=%+v get=%+v", got, s.Get())
	}
}

func TestStoreUpdatePersistsAndReturnsNewValue(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	s := NewStore(p, Config{})
	got, err := s.Update(func(c *Config) {
		c.PreferredApp = "spotify"
		c.Appearance = "day"
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.PreferredApp != "spotify" || got.Appearance != "day" {
		t.Fatalf("returned %+v", got)
	}
	if s.Get() != got {
		t.Fatalf("Get = %+v, want %+v", s.Get(), got)
	}
	back, err := Load(p)
	if err != nil || back != got {
		t.Fatalf("on disk %+v err=%v", back, err)
	}
}

func TestStoreUpdateNormalisesAppearance(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	s := NewStore(p, Config{})
	got, err := s.Update(func(c *Config) { c.Appearance = "sepia" })
	if err != nil || got.Appearance != "system" {
		t.Fatalf("cfg=%+v err=%v", got, err)
	}
}

func TestStoreConcurrentUpdates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	s := NewStore(p, Config{})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Update(func(c *Config) { c.PreferredApp += "x" }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(s.Get().PreferredApp); n != 50 {
		t.Fatalf("len = %d, want 50", n)
	}
	b, err := os.ReadFile(p)
	if err != nil || strings.Count(string(b), "x") != 50 {
		t.Fatalf("on disk: %s err=%v", b, err)
	}
}

func TestStoreGetDoesNotBlockDuringSlowUpdate(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "c.json"), Config{WowDir: "old"})
	entered, release := make(chan struct{}), make(chan struct{})
	s.save = func(string, Config) error {
		close(entered)
		<-release
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Update(func(c *Config) { c.WowDir = "new" })
	}()
	<-entered
	got := make(chan Config, 1)
	go func() { got <- s.Get() }()
	select {
	case c := <-got:
		if c.WowDir != "old" {
			t.Errorf("Get during save = %q, want the unpublished value to stay hidden", c.WowDir)
		}
	case <-time.After(2 * time.Second):
		t.Error("Get blocked while Update was saving")
	}
	close(release)
	<-done
	if s.Get().WowDir != "new" {
		t.Errorf("after save = %q", s.Get().WowDir)
	}
}
