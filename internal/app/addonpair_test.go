package app

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
)

// oldShapeFake is an addon behind a release in the old shape: two archives,
// one per addon.
func oldShapeFake() *fake {
	f := newFake()
	f.withAddonAsset()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	return f
}

func TestOldShapeReleaseIsOnePartWithOneInstallOfBothArchives(t *testing.T) {
	f := oldShapeFake()
	a := availableApp(t, f, config.Config{})
	f.reset()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got, want := f.order(), "FetchAsset,FetchAsset,Install,RemoveAll"; got != want {
		t.Errorf("order = %s, want %s", got, want)
	}
	if !reflect.DeepEqual(f.assetNames, []string{"WoWify-2.0.0.zip", "WoWify_FullPlayer-2.0.0.zip"}) {
		t.Errorf("archives = %q", f.assetNames)
	}
	if len(f.installs) != 1 || !strings.Contains(f.installs[0], "+") {
		t.Errorf("installs = %v: the two archives belong in one call", f.installs)
	}
	if got := a.Snapshot().Parts.Addon; got.Version != "2.0.0" || got.Job != "" {
		t.Errorf("addon row = %+v", got)
	}
}

func TestOldShapeSecondDownloadFailingInstallsNothing(t *testing.T) {
	f := oldShapeFake()
	a := availableApp(t, f, config.Config{})
	f.reset()
	f.mu.Lock()
	f.assetErr = errors.New("offline")
	f.assetErrAt = 2
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.count("Install") != 0 {
		t.Errorf("an install ran after a failed download: %s", f.order())
	}
	if len(f.removed) != 1 {
		t.Errorf("the temp folder was not removed: %v", f.removed)
	}
	s := a.Snapshot()
	if s.Parts.Addon.Job != "failed" || s.Parts.Addon.Version != "1.0.0" {
		t.Errorf("addon row = %+v", s.Parts.Addon)
	}
}

func TestOnlyOneAddonRowAndNoWayToRemoveTheFullPlayer(t *testing.T) {
	a := availableApp(t, oldShapeFake(), config.Config{})
	if got := a.Snapshot().Update.AllParts; !reflect.DeepEqual(got, []string{"addon", "companion"}) {
		t.Errorf("AllParts = %v", got)
	}
	for _, act := range []string{"removeFullPlayer"} {
		if err := a.Do(act, nil); err == nil {
			t.Errorf("%s was accepted", act)
		}
	}
}

func TestADevelopmentFullPlayerIsNotedAndLeftInPlace(t *testing.T) {
	f := oldShapeFake()
	f.fullState = addon.State{Installed: true, Version: "1.0.0-dev", Dev: true}
	a := availableApp(t, f, config.Config{})
	row := a.Snapshot().Parts.Addon
	if row.Action != "update" || !strings.Contains(row.Note, hintFullDev) {
		t.Errorf("addon row = %+v", row)
	}
}

func TestAMissingFullPlayerAloneOffersNothing(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullState = addon.State{}
	a := availableApp(t, f, config.Config{})
	if row := a.Snapshot().Parts.Addon; row.Action != "" {
		t.Errorf("addon row = %+v", row)
	}
}

func TestARetryAfterARefusedInstallWorks(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{})
	f.mu.Lock()
	f.installErr = errors.New("a folder is in use")
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if a.Snapshot().Parts.Addon.Job != "failed" {
		t.Fatalf("addon row = %+v", a.Snapshot().Parts.Addon)
	}
	f.mu.Lock()
	f.installErr = nil
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := a.Snapshot().Parts.Addon; got.Job != "" || got.Version != "2.0.0" {
		t.Errorf("addon row after the retry = %+v", got)
	}
}
