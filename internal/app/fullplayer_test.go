package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestFullPlayerOnWithMatchingVersionsInstallsOnlyIt(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.fullRes = addon.InstallResult{NewFiles: true}
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	a, store := newApp(t, f, config.Config{})
	if err := a.Do("setFullPlayer", raw(true)); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if !store.Get().FullPlayer {
		t.Error("the setting was not saved")
	}
	if got := f.order(); got != "Latest,FetchAsset,InstallFull,RemoveAll" {
		t.Errorf("order = %s", got)
	}
	if len(f.fullInstalls) != 1 || !strings.HasSuffix(f.fullInstalls[0], "|"+fullDirOf(f)) {
		t.Errorf("installs = %v", f.fullInstalls)
	}
	if len(f.installs) != 0 {
		t.Errorf("WoWify was installed: %v", f.installs)
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "ok" || s.FullPlayer.Version != "2.0.0" || s.FullPlayer.Hint != hintRestart || !s.Settings.FullPlayer {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnReloadHintWhenNoNewFiles(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if h := a.Snapshot().FullPlayer.Hint; h != hintReload {
		t.Errorf("hint = %q", h)
	}
}

func TestFullPlayerOnWithDifferingVersionsInstallsWoWifyFirst(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state addon.State
	}{
		{"older", addon.State{Installed: true, Version: "1.0.0"}},
		{"not installed", addon.State{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withFullAsset()
			f.addonState = tc.state
			a, _ := newApp(t, f, config.Config{})
			if err := a.Do("setFullPlayer", raw(true)); err != nil {
				t.Fatal(err)
			}
			a.wait()
			if got := f.order(); got != "Latest,Fetch,FetchAsset,Install,InstallFull,RemoveAll" {
				t.Errorf("order = %s", got)
			}
			if len(f.installs) != 1 || f.installs[0] != filepath.Join(`T:\tmp`, "a.zip")+"|"+filepath.Join(f.root, "WoWify") {
				t.Errorf("installs = %v", f.installs)
			}
			if f.count("Swap") != 0 || f.quits != 0 {
				t.Error("the companion was swapped")
			}
		})
	}
}

func TestFullPlayerOnUsesTheCachedRelease(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	a := availableApp(t, f, config.Config{})
	f.reset()
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if got := f.order(); got != "FetchAsset,InstallFull,RemoveAll" {
		t.Errorf("order = %s", got)
	}
}

func TestFullPlayerOnWithoutAssetReportsError(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a, store := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if got := f.order(); got != "Latest" {
		t.Errorf("order = %s", got)
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || s.FullPlayer.Hint != hintFullNoAsset {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
	if !store.Get().FullPlayer || !s.Settings.FullPlayer {
		t.Error("the setting should stay on so the next update brings it")
	}
}

func TestFullPlayerOnWithDevelopmentLinkFetchesNothing(t *testing.T) {
	for _, tc := range []struct {
		name          string
		wowify, fullp addon.State
	}{
		{"WoWify is a link", addon.State{Installed: true, Dev: true, Version: "2.0.0"}, addon.State{}},
		{"Full Player is a link", addon.State{Installed: true, Version: "2.0.0"}, addon.State{Installed: true, Dev: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withFullAsset()
			f.addonState, f.fullState = tc.wowify, tc.fullp
			a, store := newApp(t, f, config.Config{})
			_ = a.Do("setFullPlayer", raw(true))
			a.wait()
			if got := f.order(); got != "" {
				t.Errorf("order = %s", got)
			}
			s := a.Snapshot()
			if s.FullPlayer.State != "dev" || s.FullPlayer.Hint != hintFullDev || !store.Get().FullPlayer {
				t.Errorf("full player = %+v", s.FullPlayer)
			}
		})
	}
}

func TestFullPlayerOnWithoutGameFolderWritesNothing(t *testing.T) {
	f := newFake()
	f.rootOK = false
	a, store := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if got := f.order(); got != "" {
		t.Errorf("order = %s", got)
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "missing" || s.FullPlayer.Hint != hintChooseGame || !store.Get().FullPlayer {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnFailuresAreReportedInPlainWords(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fake)
		hint string
	}{
		{"download", func(f *fake) { f.fullAssetErr = errors.New(`get C:\secret\x: refused`) }, hintFullFetch},
		{"install", func(f *fake) { f.fullInstallErr = errors.New(`rename C:\secret\x: denied`) }, hintFullFailed},
		{"staging", func(f *fake) { f.fullInstallErr = addon.ErrStagingInTheWay }, hintFullStaging},
		{"archive", func(f *fake) { f.fullInstallErr = addon.ErrBadArchive }, hintFullBadArchive},
		{"link", func(f *fake) { f.fullInstallErr = addon.ErrDevInstall }, hintFullDev},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withFullAsset()
			f.addonState = addon.State{Installed: true, Version: "2.0.0"}
			tc.set(f)
			a, _ := newApp(t, f, config.Config{})
			_ = a.Do("setFullPlayer", raw(true))
			a.wait()
			s := a.Snapshot()
			if s.FullPlayer.State != "error" || s.FullPlayer.Hint != tc.hint {
				t.Errorf("full player = %+v", s.FullPlayer)
			}
			if strings.Contains(s.FullPlayer.Hint, `C:\`) {
				t.Error("the hint shows a path")
			}
		})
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

func TestFullPlayerSnapshotShowsTheWantedValueWhileTheJobRuns(t *testing.T) {
	f := newFake()
	f.fullState = addon.State{Installed: true, Version: "2.0.0"}
	gate, inside := make(chan struct{}), make(chan struct{})
	d := f.deps(t, config.Config{FullPlayer: true})
	remove := d.RemoveFull
	d.RemoveFull = func(dir string) error {
		close(inside)
		<-gate
		return remove(dir)
	}
	a, store := New(d), d.Store
	if err := a.Do("setFullPlayer", raw(false)); err != nil {
		t.Fatal(err)
	}
	<-inside
	s := a.Snapshot()
	if s.Settings.FullPlayer || s.FullPlayer.State != "busy" {
		t.Errorf("while running: settings %v full player %+v", s.Settings.FullPlayer, s.FullPlayer)
	}
	if !store.Get().FullPlayer {
		t.Error("the setting was saved before the folder was removed")
	}
	close(gate)
	a.wait()
	if s := a.Snapshot(); s.Settings.FullPlayer || s.FullPlayer.State != "off" {
		t.Errorf("after: settings %v full player %+v", s.Settings.FullPlayer, s.FullPlayer)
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

func TestFullPlayerSettingSaveFailureIsReported(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := f.deps(t, config.Config{})
	d.Store = config.NewStore(filepath.Join(blocker, "config.json"), config.Config{})
	a := New(d)
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || s.FullPlayer.Hint != hintFullSaveFailed || s.Settings.FullPlayer {
		t.Errorf("settings %v full player %+v", s.Settings.FullPlayer, s.FullPlayer)
	}
	if f.count("FetchAsset") != 0 {
		t.Error("an install ran although the choice was not saved")
	}
}

func TestFullPlayerSecondRequestWhileRunningIsRefused(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.assetGate = make(chan struct{})
	a, store := newApp(t, f, config.Config{})
	if err := a.Do("setFullPlayer", raw(true)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.count("FetchAsset") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the job never started")
		}
		time.Sleep(time.Millisecond)
	}
	if s := a.Snapshot(); s.FullPlayer.State != "busy" {
		t.Errorf("state = %q", s.FullPlayer.State)
	}
	err := a.Do("setFullPlayer", raw(false))
	if err == nil || err.Error() != errAlreadyBusy {
		t.Errorf("err = %v", err)
	}
	if !store.Get().FullPlayer {
		t.Error("a refused request changed the setting")
	}
	close(f.assetGate)
	a.wait()
	if f.count("RemoveFull") != 0 || a.Snapshot().FullPlayer.State != "ok" {
		t.Errorf("order = %s", f.order())
	}
}

func TestFullPlayerRefusedWhileAnotherJobRuns(t *testing.T) {
	f := newFake()
	f.fullForbid = true
	f.fetchGate = make(chan struct{})
	a := availableApp(t, f, config.Config{})
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	err := a.Do("setFullPlayer", raw(true))
	if err == nil || err.Error() != errAlreadyBusy {
		t.Errorf("err = %v", err)
	}
	if a.d.Store.Get().FullPlayer {
		t.Error("a refused request saved the setting")
	}
	close(f.fetchGate)
	a.wait()
	if a.d.Store.Get().FullPlayer {
		t.Error("the setting changed")
	}
}

func TestFullPlayerUpdateInstallsBothBeforeSwap(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.fullRes = addon.InstallResult{NewFiles: true}
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{FullPlayer: true})
	f.reset()
	_ = a.Do("startUpdate", nil)
	a.wait()
	if got := f.order(); got != "Writable,Fetch,FetchAsset,Install,InstallFull,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
	if got := strings.Join(f.swapArgs, " "); got != "-updated -addon-updated -restart-game" {
		t.Errorf("swap args %q", got)
	}
	if len(f.fullInstalls) != 1 || !strings.HasSuffix(f.fullInstalls[0], "|"+fullDirOf(f)) {
		t.Errorf("installs = %v", f.fullInstalls)
	}
}

func TestFullPlayerUpdateFailureDoesNotStopTheUpdate(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fake)
		want string
	}{
		{"install", func(f *fake) { f.fullInstallErr = errors.New(`rename C:\x: denied`) }, "Writable,Fetch,FetchAsset,Install,InstallFull,Swap,RemoveAll,Quit"},
		{"download", func(f *fake) { f.fullAssetErr = errors.New(`get: refused`) }, "Writable,Fetch,FetchAsset,Install,Swap,RemoveAll,Quit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withFullAsset()
			f.addonState = addon.State{Installed: true, Version: "1.0.0"}
			a := availableApp(t, f, config.Config{FullPlayer: true})
			tc.set(f)
			f.reset()
			_ = a.Do("startUpdate", nil)
			a.wait()
			if got := f.order(); got != tc.want {
				t.Errorf("order = %s", got)
			}
			if f.quits != 1 {
				t.Error("the update did not finish")
			}
			s := a.Snapshot()
			if s.FullPlayer.State != "error" || s.FullPlayer.Hint == "" || strings.Contains(s.FullPlayer.Hint, `C:\`) {
				t.Errorf("full player = %+v", s.FullPlayer)
			}
		})
	}
}

func TestFullPlayerUpdateWithoutAssetKeepsTheOldOne(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{FullPlayer: true})
	f.reset()
	_ = a.Do("startUpdate", nil)
	a.wait()
	if got := f.order(); got != "Writable,Fetch,Install,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "ok" || s.FullPlayer.Hint != hintFullStale {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerUpdateSkipsItForDevelopmentWoWify(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Dev: true}
	a := availableApp(t, f, config.Config{FullPlayer: true})
	f.reset()
	_ = a.Do("startUpdate", nil)
	a.wait()
	if got := f.order(); got != "Writable,Fetch,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
}

func TestFullPlayerInstallAddonAddsIt(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a, _ := newApp(t, f, config.Config{FullPlayer: true})
	if err := a.Do("installAddon", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := f.order(); got != "Latest,Fetch,Install,FetchAsset,InstallFull,RemoveAll" {
		t.Errorf("order = %s", got)
	}
	if s := a.Snapshot(); s.FullPlayer.State != "ok" {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerInstallAddonOffTouchesNothing(t *testing.T) {
	f := newFake()
	f.fullForbid = true
	f.withFullAsset()
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("installAddon", nil)
	a.wait()
	if got := f.order(); got != "Latest,Fetch,Install,RemoveAll" {
		t.Errorf("order = %s", got)
	}
}

func TestFullPlayerInstallAddonFailureKeepsTheAddonInstall(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.fullInstallErr = errors.New("denied")
	a, _ := newApp(t, f, config.Config{FullPlayer: true})
	_ = a.Do("installAddon", nil)
	a.wait()
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || s.Addon.Hint == "" {
		t.Errorf("full player = %+v addon hint %q", s.FullPlayer, s.Addon.Hint)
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

func TestFullPlayerInstallRefusedFolderIsClear(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullInstallErr = addon.ErrNotOurs
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || s.FullPlayer.Hint != hintFullNotOurs {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnAfterWoWifyWithNewFilesSaysRestart(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.installRes = addon.InstallResult{NewFiles: true}
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	s := a.Snapshot()
	if s.FullPlayer.State != "ok" || s.FullPlayer.Hint != hintRestart {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnLookupFailure(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.latestErr = errors.New(`get https://x: C:\secret refused`)
	a, store := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if got := f.order(); got != "Latest" {
		t.Errorf("order = %s", got)
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || s.FullPlayer.Hint != hintFullLookup || !store.Get().FullPlayer {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnTempFolderFailure(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.tempErr = errors.New(`mkdir C:\secret: denied`)
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if got := f.order(); got != "Latest" {
		t.Errorf("order = %s", got)
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || s.FullPlayer.Hint != hintFullFailed || strings.Contains(s.FullPlayer.Hint, `C:\`) {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnWoWifyInstallFailure(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.installErr = errors.New(`rename C:\x: denied`)
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if f.count("InstallFull") != 0 {
		t.Error("the Full Player was installed after WoWify failed")
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || s.FullPlayer.Hint != hintFullWoWify || !strings.Contains(s.FullPlayer.Hint, "WoWify") {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnFailureAfterWoWifyUpdatedSaysSo(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullInstallErr = errors.New(`rename C:\x: denied`)
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("setFullPlayer", raw(true))
	a.wait()
	if f.count("Install") != 1 {
		t.Fatalf("order = %s", f.order())
	}
	s := a.Snapshot()
	if s.FullPlayer.State != "error" || !strings.HasPrefix(s.FullPlayer.Hint, hintFullWoWifyUpdated) || strings.Contains(s.FullPlayer.Hint, `C:\`) {
		t.Errorf("full player = %+v", s.FullPlayer)
	}
}

func TestFullPlayerOnWithoutDependenciesStillUpdates(t *testing.T) {
	f := newFake()
	f.withFullAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	d := f.deps(t, config.Config{FullPlayer: true})
	d.FullPlayerDir, d.InspectFull, d.InstallFull, d.RemoveFull, d.FetchAsset = nil, nil, nil, nil, nil
	a := New(d)
	_ = a.Do("checkUpdate", nil)
	a.wait()
	_ = a.Do("startUpdate", nil)
	a.wait()
	if got := f.order(); got != "Latest,Writable,Fetch,Install,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
}

func TestSetFullPlayerNeedsABool(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	if err := a.Do("setFullPlayer", raw("yes")); err == nil {
		t.Error("accepted")
	}
}
