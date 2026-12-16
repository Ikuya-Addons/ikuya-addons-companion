package app

import (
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
	if row := a.Snapshot().Parts.Full; row.Installed || row.Job != "" {
		t.Errorf("full row = %+v", row)
	}
}

func TestFullPlayerWithPartialDependenciesIsUnavailable(t *testing.T) {
	f := newFake()
	f.fullForbid = true
	f.fullState = addon.State{Installed: true}
	d := f.deps(t, config.Config{FullPlayer: true})
	d.InspectFull, d.InstallFull, d.FetchAsset = nil, nil, nil // only RemoveFull and FullPlayerDir stay
	a := New(d)
	if err := a.Do("removeFullPlayer", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.count("RemoveFull") != 0 {
		t.Error("removal ran with a partial set")
	}
	if row := a.Snapshot().Parts.Full; row.Note != hintFullUnavailable {
		t.Errorf("full row = %+v", row)
	}
}
