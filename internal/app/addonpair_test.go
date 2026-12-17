package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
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

func TestOldShapeSecondDownloadCancelledInstallsNothing(t *testing.T) {
	f := oldShapeFake()
	a := availableApp(t, f, config.Config{})
	f.reset()
	f.mu.Lock()
	f.assetErr = context.Canceled
	f.assetErrAt = 2
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got, want := f.order(), "FetchAsset,FetchAsset,RemoveAll"; got != want {
		t.Errorf("order = %s, want %s: nothing may be installed and the folder holding both files is removed", got, want)
	}
	if len(f.removed) != 1 {
		t.Errorf("removed = %v", f.removed)
	}
	if row := a.Snapshot().Parts.Addon; row.Version != "1.0.0" {
		t.Errorf("addon row = %+v", row)
	}
}

// An install that left a development Full Player alone says so after the reload
// hint.
func TestInstallThatSkippedADevelopmentFullPlayerSaysSo(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.installRes = addon.InstallResult{Version: "2.0.0", FullPlayerSkipped: true}
	a := availableApp(t, f, config.Config{})
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	want := hintReload + ". " + hintFullSkipped
	if s := a.Snapshot(); s.Addon.Hint != want || s.Toast == nil || s.Toast.Text != want {
		t.Errorf("hint %q toast %+v, want %q", s.Addon.Hint, s.Toast, want)
	}
}

// The combined hint ends like the plain one when the game has loaded the files.
func TestReloadHintWithTheSkippedNoteEndsAfterAReload(t *testing.T) {
	for _, h := range []string{hintReload + ". " + hintFullSkipped, hintRestart + ". " + hintFullSkipped} {
		a := availableApp(t, newFake(), config.Config{})
		a.mu.Lock()
		a.jobLocked(partAddon).hint = h
		a.jobLocked(partAddon).loads = 1
		a.mu.Unlock()
		a.mu.Lock()
		a.reloadHintsLocked(engine.Status{Phase: engine.Asleep})
		a.reloadHintsLocked(engine.Status{Phase: engine.Linked, Loads: 2})
		got := a.jobLocked(partAddon).hint
		a.mu.Unlock()
		if got != "" {
			t.Errorf("hint %q stayed: %q", h, got)
		}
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

// The Full Player comes with the addon: a player with an up-to-date WoWify and no
// Full Player is offered it, in either shape of release.
func TestAMissingFullPlayerIsOfferedAndInstalledWithTheAddon(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  bool
	}{{"one archive", false}, {"two archives", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			if tc.old {
				f.withFullAsset()
			}
			f.addonState = addon.State{Installed: true, Version: "2.0.0"}
			f.fullState = addon.State{}
			a := availableApp(t, f, config.Config{})
			if row := a.Snapshot().Parts.Addon; row.Action != "update" {
				t.Fatalf("addon row = %+v", row)
			}
			f.reset()
			if err := a.Do("updatePart", raw("addon")); err != nil {
				t.Fatal(err)
			}
			a.wait()
			if f.count("Install") != 1 {
				t.Fatalf("order = %s", f.order())
			}
			if row := a.Snapshot().Parts.Addon; row.Action != "" || row.Job != "" {
				t.Errorf("addon row after = %+v", row)
			}
		})
	}
}

// A Deps built without the Full Player's two functions reads its folder as absent
// instead of panicking.
func TestAppWithoutTheFullPlayerFunctionsDoesNotPanic(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	a := checkedApp(t, f, config.Config{}, func(d *Deps) {
		d.FullPlayerDir, d.InspectFull = nil, nil
	})
	a.refresh()
	_ = a.Snapshot()
}

func TestAMissingFullPlayerIsInstalledByTheAutomaticSwitch(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullState = addon.State{}
	a := checkedApp(t, f, config.Config{AutoUpdateAddon: true}, nil)
	f.reset()
	autoTicks(a, 4)
	if f.count("Install") != 1 {
		t.Errorf("order = %s", f.order())
	}
}

func TestADevelopmentFullPlayerIsNotReplacedByTheOffer(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullState = addon.State{Installed: true, Version: "", Dev: true}
	a := availableApp(t, f, config.Config{})
	if row := a.Snapshot().Parts.Addon; row.Action != "" {
		t.Errorf("addon row = %+v", row)
	}
}

// When the release turns out to carry no Full Player (the install leaves the
// folder as it was), nothing more is offered for that release and the job is not
// counted as failed.
func TestAReleaseWithoutAFullPlayerStopsBeingOfferedForIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		full addon.State
	}{
		{"missing", addon.State{}},
		{"another version", addon.State{Installed: true, Version: "1.0.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			f.addonState = addon.State{Installed: true, Version: "2.0.0"}
			f.fullState = tc.full
			f.installLeavesFull = true
			a := availableApp(t, f, config.Config{})
			if row := a.Snapshot().Parts.Addon; row.Action != "update" {
				t.Fatalf("addon row = %+v", row)
			}
			if err := a.Do("updatePart", raw("addon")); err != nil {
				t.Fatal(err)
			}
			a.wait()
			row := a.Snapshot().Parts.Addon
			if row.Action != "" || row.Job == "failed" {
				t.Errorf("addon row after = %+v", row)
			}
			f.reset()
			a.Tick()
			if f.count("Install") != 0 {
				t.Errorf("tried again: %s", f.order())
			}
		})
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
