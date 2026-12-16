package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
)

// withFullAsset makes the cached release carry a Full Player archive.
func (f *fake) withFullAsset() {
	f.latest.Assets = map[string]string{
		"WoWify_FullPlayer-" + f.latest.Version + ".zip": "https://example.test/fp.zip",
	}
}

func (f *fake) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

func fullDirOf(f *fake) string { return filepath.Join(f.root, "WoWify_FullPlayer") }

func TestFullPlayerOffByDefaultFetchesInstallsAndRemovesNothing(t *testing.T) {
	f := newFake()
	f.fullForbid = true
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{})
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := f.order(); strings.Contains(got, "FetchAsset") || strings.Contains(got, "InstallFull") || strings.Contains(got, "RemoveFull") {
		t.Errorf("order = %s", got)
	}
	s := a.Snapshot()
	if s.Settings.FullPlayer || s.FullPlayer.State != "off" {
		t.Errorf("settings %v full player %+v", s.Settings.FullPlayer, s.FullPlayer)
	}
}

func TestFullPlayerOffRemovesIt(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullState = addon.State{Installed: true, Version: "2.0.0"}
	a, store := newApp(t, f, config.Config{FullPlayer: true})
	if err := a.Do("setFullPlayer", raw(false)); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if store.Get().FullPlayer {
		t.Error("the setting was not saved")
	}
	if f.count("RemoveFull") != 1 || len(f.fullRemoved) != 1 || f.fullRemoved[0] != fullDirOf(f) {
		t.Errorf("removed = %v", f.fullRemoved)
	}
	if got := f.order(); got != "RemoveFull" {
		t.Errorf("order = %s", got)
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "off" || s.FullPlayer.Hint != hintReload || s.Settings.FullPlayer {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOffOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantOn    bool // the saved setting afterwards
		wantState string
		wantHint  string
	}{
		{"removed", nil, false, "off", hintReload},
		{"not ours", addon.ErrNotOurs, false, "off", hintFullNotOurs},
		{"development link", addon.ErrDevInstall, false, "off", hintFullKeptDev},
		{"files in use", errors.New(`remove C:\secret: in use`), true, "error", hintFullRemoveFailed},
		{"staging in the way", addon.ErrStagingInTheWay, true, "error", hintFullStaging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.fullState = addon.State{Installed: true, Version: "2.0.0"}
			f.fullRemoveErr = tc.err
			path := filepath.Join(t.TempDir(), "config.json")
			d := f.deps(t, config.Config{FullPlayer: true})
			d.Store = config.NewStore(path, config.Config{FullPlayer: true})
			a, store := New(d), d.Store
			if err := a.Do("setFullPlayer", raw(false)); err != nil {
				t.Fatal(err)
			}
			a.wait()
			if f.count("RemoveFull") != 1 {
				t.Errorf("order = %s", f.order())
			}
			if _, err := os.Stat(path); (err == nil) != !tc.wantOn {
				t.Errorf("settings file written = %v, want %v", err == nil, !tc.wantOn)
			}
			if got := store.Get().FullPlayer; got != tc.wantOn {
				t.Errorf("saved setting = %v, want %v", got, tc.wantOn)
			}
			s := a.Snapshot()
			if s.Settings.FullPlayer != tc.wantOn || s.FullPlayer.State != tc.wantState || s.FullPlayer.Hint != tc.wantHint {
				t.Errorf("settings %v full player = %+v", s.Settings.FullPlayer, s.FullPlayer)
			}
			if strings.Contains(s.FullPlayer.Hint, `C:\`) {
				t.Error("the hint shows a path")
			}
		})
	}
}

func TestFullPlayerSnapshotShowsTheSavedValueAfterAFailedJob(t *testing.T) {
	f := newFake()
	f.fullState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullRemoveErr = errors.New("in use")
	a, _ := newApp(t, f, config.Config{FullPlayer: true})
	_ = a.Do("setFullPlayer", raw(false))
	a.wait()
	if s := a.Snapshot(); !s.Settings.FullPlayer || s.FullPlayer.State != "error" {
		t.Errorf("settings %v full player %+v", s.Settings.FullPlayer, s.FullPlayer)
	}
}

func TestFullPlayerWithoutDependenciesIsUnavailable(t *testing.T) {
	f := newFake()
	d := f.deps(t, config.Config{})
	d.FullPlayerDir, d.InspectFull, d.InstallFull, d.RemoveFull, d.FetchAsset = nil, nil, nil, nil, nil
	a := New(d)
	if err := a.Do("setFullPlayer", raw(true)); err == nil {
		t.Error("accepted")
	}
	if d.Store.Get().FullPlayer {
		t.Error("the setting was saved")
	}
	// Switching off needs nothing to remove with.
	if err := a.Do("setFullPlayer", raw(false)); err != nil {
		t.Errorf("off: %v", err)
	}
	a.wait()
	if s := a.Snapshot(); s.FullPlayer.State != "off" {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerWithPartialDependenciesIsUnavailable(t *testing.T) {
	f := newFake()
	f.fullForbid = true
	f.fullState = addon.State{Installed: true}
	d := f.deps(t, config.Config{FullPlayer: true})
	d.InspectFull, d.InstallFull, d.FetchAsset = nil, nil, nil // only RemoveFull and FullPlayerDir stay
	a := New(d)
	if err := a.Do("setFullPlayer", raw(false)); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.count("RemoveFull") != 0 {
		t.Error("removal ran with a partial set")
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "off" || s.FullPlayer.Hint != hintFullUnavailable || s.Settings.FullPlayer {
		t.Errorf("full player = %+v settings %v", s.FullPlayer, s.Settings.FullPlayer)
	}
	if err := a.Do("setFullPlayer", raw(true)); err == nil {
		t.Error("on was accepted")
	}
}

func TestSetFullPlayerNeedsABool(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	if err := a.Do("setFullPlayer", raw("yes")); err == nil {
		t.Error("accepted")
	}
}
