package app

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/update"
)

// checkedApp builds an App, lets mutate change the dependencies, and runs one
// release check, so a release is known unless the fake's lookup fails.
func checkedApp(t *testing.T, f *fake, cfg config.Config, mutate func(*Deps)) *App {
	t.Helper()
	d := f.deps(t, cfg)
	if mutate != nil {
		mutate(&d)
	}
	a := New(d)
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	return a
}

func TestPartsAddonRow(t *testing.T) {
	tests := []struct {
		name        string
		rootOK      bool
		state       addon.State
		noArchive   bool
		noRelease   bool
		wantStatus  string
		wantAction  string
		wantNote    string
		wantLatest  string
		wantVersion string
	}{
		{name: "no game folder", rootOK: false, wantStatus: "unavailable", wantNote: "Choose the game folder first", wantLatest: "2.0.0"},
		{name: "development install", rootOK: true, state: addon.State{Installed: true, Version: "1.0.0-dev", Dev: true}, wantStatus: "dev", wantNote: "Development install. Ikuya Addons Companion will not change it", wantLatest: "2.0.0", wantVersion: "1.0.0-dev"},
		{name: "not installed", rootOK: true, wantStatus: "missing", wantAction: "install", wantLatest: "2.0.0"},
		{name: "installed older", rootOK: true, state: addon.State{Installed: true, Version: "1.5.0"}, wantStatus: "available", wantAction: "update", wantLatest: "2.0.0", wantVersion: "1.5.0"},
		{name: "installed equal", rootOK: true, state: addon.State{Installed: true, Version: "2.0.0"}, wantStatus: "upToDate", wantLatest: "2.0.0", wantVersion: "2.0.0"},
		{name: "installed newer", rootOK: true, state: addon.State{Installed: true, Version: "3.0.0"}, wantStatus: "upToDate", wantLatest: "2.0.0", wantVersion: "3.0.0"},
		{name: "installed unreadable version", rootOK: true, state: addon.State{Installed: true, Version: "abc"}, wantStatus: "unknown", wantLatest: "2.0.0", wantVersion: "abc"},
		{name: "not installed, release without an addon archive", rootOK: true, noArchive: true, wantStatus: "unavailable", wantNote: "This release has no addon", wantLatest: "2.0.0"},
		{name: "installed, release without an addon archive", rootOK: true, state: addon.State{Installed: true, Version: "1.0.0"}, noArchive: true, wantStatus: "unavailable", wantNote: "This release has no addon", wantLatest: "2.0.0", wantVersion: "1.0.0"},
		{name: "not installed, no release known", rootOK: true, noRelease: true, wantStatus: "missing", wantAction: "install"},
		{name: "installed, no release known", rootOK: true, state: addon.State{Installed: true, Version: "1.0.0"}, noRelease: true, wantStatus: "unknown", wantVersion: "1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.rootOK = tt.rootOK
			f.addonState = tt.state
			if !tt.noArchive {
				f.withAddonAsset()
			}
			if tt.noRelease {
				f.latestErr = errors.New("offline")
			}
			a := checkedApp(t, f, config.Config{}, nil)
			got := a.Snapshot().Parts.Addon
			if got.ID != "addon" || got.Status != tt.wantStatus || got.Action != tt.wantAction || got.Note != tt.wantNote || got.Latest != tt.wantLatest || got.Version != tt.wantVersion {
				t.Errorf("addon row = %+v", got)
			}
			if got.Disabled != "" {
				t.Errorf("addon row is greyed: %q", got.Disabled)
			}
		})
	}
}

func TestPartsFullPlayerRow(t *testing.T) {
	tests := []struct {
		name          string
		rootOK        bool
		state         addon.State
		noArchive     bool
		noFullPlayer  bool
		wantInstalled bool
		wantStatus    string
		wantAction    string
		wantNote      string
		wantRemove    bool
	}{
		{name: "not installed", rootOK: true, wantStatus: "missing", wantAction: "install"},
		{name: "installed older", rootOK: true, state: addon.State{Installed: true, Version: "1.0.0"}, wantInstalled: true, wantStatus: "available", wantAction: "update", wantRemove: true},
		{name: "installed current", rootOK: true, state: addon.State{Installed: true, Version: "2.0.0"}, wantInstalled: true, wantStatus: "upToDate", wantRemove: true},
		{name: "installed unreadable version", rootOK: true, state: addon.State{Installed: true, Version: "abc"}, wantInstalled: true, wantStatus: "unknown", wantRemove: true},
		{name: "installed, newer than the release", rootOK: true, state: addon.State{Installed: true, Version: "3.0.0"}, wantInstalled: true, wantStatus: "upToDate", wantRemove: true},
		{name: "development install", rootOK: true, state: addon.State{Installed: true, Version: "2.0.0", Dev: true}, wantInstalled: true, wantStatus: "dev", wantNote: "Development install. Ikuya Addons Companion will not change the Full Player"},
		{name: "not available in this build", rootOK: true, noFullPlayer: true, wantStatus: "unavailable", wantNote: "The Full Player is not available in this build"},
		{name: "no game folder", rootOK: false, wantStatus: "unavailable", wantNote: "Choose the game folder first"},
		{name: "release without a Full Player archive", rootOK: true, noArchive: true, wantStatus: "unavailable", wantNote: "This release has no Full Player yet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.rootOK = tt.rootOK
			f.addonState = addon.State{Installed: true, Version: "2.0.0"}
			f.fullState = tt.state
			if !tt.noArchive {
				f.withFullAsset()
			}
			f.withAddonAsset()
			a := checkedApp(t, f, config.Config{}, func(d *Deps) {
				if tt.noFullPlayer {
					d.FullPlayerDir = nil
				}
			})
			got := a.Snapshot().Parts.Full
			if got.ID != "full" || got.Status != tt.wantStatus || got.Action != tt.wantAction || got.Note != tt.wantNote || got.Installed != tt.wantInstalled || got.CanRemove != tt.wantRemove {
				t.Errorf("full row = %+v", got)
			}
			if tt.wantInstalled && got.Version != tt.state.Version {
				t.Errorf("version = %q", got.Version)
			}
		})
	}
}

func TestPartsFullPlayerVersionRule(t *testing.T) {
	tests := []struct {
		name         string
		wowify       addon.State
		noRelease    bool
		wantDisabled string
	}{
		{name: "WoWify older than the release", wowify: addon.State{Installed: true, Version: "1.0.0"}, wantDisabled: "Update the WoWify addon first"},
		{name: "WoWify newer than the release", wowify: addon.State{Installed: true, Version: "3.0.0"}, wantDisabled: "The WoWify addon is newer than this release"},
		{name: "WoWify missing", wantDisabled: "Update the WoWify addon first"},
		{name: "WoWify unreadable version", wowify: addon.State{Installed: true, Version: "abc"}, wantDisabled: "Update the WoWify addon first"},
		{name: "WoWify at the release version", wowify: addon.State{Installed: true, Version: "2.0.0"}},
		{name: "no release known", wowify: addon.State{Installed: true, Version: "1.0.0"}, noRelease: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.addonState = tt.wowify
			f.withFullAsset()
			f.withAddonAsset()
			if tt.noRelease {
				f.latestErr = errors.New("offline")
			}
			a := checkedApp(t, f, config.Config{}, nil)
			got := a.Snapshot().Parts.Full
			if got.Action != "install" || got.Disabled != tt.wantDisabled {
				t.Errorf("full row = %+v", got)
			}
		})
	}
}

func TestPartsCompanionRow(t *testing.T) {
	t.Run("release newer", func(t *testing.T) {
		f := newFake()
		a := checkedApp(t, f, config.Config{}, nil)
		got := a.Snapshot().Parts.Companion
		if got.ID != "companion" || !got.Installed || got.Version != "1.0.0" || got.Latest != "2.0.0" || got.Status != "available" || got.Action != "update" {
			t.Errorf("companion row = %+v", got)
		}
	})
	t.Run("release the same", func(t *testing.T) {
		f := newFake()
		f.latest.Version = "1.0.0"
		a := checkedApp(t, f, config.Config{}, nil)
		got := a.Snapshot().Parts.Companion
		if got.Status != "upToDate" || got.Action != "" || got.Latest != "1.0.0" {
			t.Errorf("companion row = %+v", got)
		}
	})
	t.Run("no release known", func(t *testing.T) {
		f := newFake()
		f.latestErr = errors.New("offline")
		a := checkedApp(t, f, config.Config{}, nil)
		got := a.Snapshot().Parts.Companion
		if got.Status != "unknown" || got.Action != "" || got.Latest != "" {
			t.Errorf("companion row = %+v", got)
		}
	})
	t.Run("folder not writable", func(t *testing.T) {
		f := newFake()
		f.writableErr = update.ErrNotWritable
		a := availableApp(t, f, config.Config{})
		if err := a.Do("startUpdate", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		got := a.Snapshot().Parts.Companion
		if got.Job != "notWritable" || got.Action != "update" || got.Note == "" {
			t.Errorf("companion row = %+v", got)
		}
	})
	t.Run("download in progress", func(t *testing.T) {
		f := newFake()
		f.fetchGate = make(chan struct{})
		f.fetchProg = [][2]int64{{5, 10}}
		f.progressed = make(chan struct{}, 1)
		a := availableApp(t, f, config.Config{})
		if err := a.Do("startUpdate", nil); err != nil {
			t.Fatal(err)
		}
		select {
		case <-f.progressed: // the worker has reported its progress
		case <-time.After(5 * time.Second):
			t.Fatal("the download never reported progress")
		}
		got := a.Snapshot().Parts.Companion
		close(f.fetchGate)
		a.wait()
		if got.Job != "downloading" || got.Total != 10 || got.Action != "" {
			t.Errorf("companion row = %+v", got)
		}
	})
}

func TestPartsNoReleaseKnownOffersOnlyInstallOfAMissingPart(t *testing.T) {
	tests := []struct {
		name       string
		wowify     addon.State
		wantAddon  string
		wantStatus string
	}{
		{name: "WoWify missing", wantAddon: "install", wantStatus: "missing"},
		{name: "WoWify installed", wowify: addon.State{Installed: true, Version: "1.0.0"}, wantStatus: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.latestErr = errors.New("offline")
			f.addonState = tt.wowify
			a := checkedApp(t, f, config.Config{}, nil)
			p := a.Snapshot().Parts
			if p.Addon.Action != tt.wantAddon || p.Addon.Status != tt.wantStatus {
				t.Errorf("addon row = %+v", p.Addon)
			}
			if p.Full.Action != "install" || p.Full.Disabled != "" {
				t.Errorf("full row = %+v", p.Full)
			}
			if p.Companion.Action != "" {
				t.Errorf("companion row = %+v", p.Companion)
			}
		})
	}
}

func TestPartsSwitchesComeFromTheSettings(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want [3]bool // companion, addon, full
	}{
		{name: "none", cfg: config.Config{}},
		{name: "companion", cfg: config.Config{AutoUpdate: true}, want: [3]bool{true, false, false}},
		{name: "addon", cfg: config.Config{AutoUpdateAddon: true}, want: [3]bool{false, true, false}},
		{name: "full player", cfg: config.Config{AutoUpdateFullPlayer: true}, want: [3]bool{false, false, true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := newApp(t, newFake(), tt.cfg)
			p := a.Snapshot().Parts
			if got := [3]bool{p.Companion.AutoUpdate, p.Addon.AutoUpdate, p.Full.AutoUpdate}; got != tt.want {
				t.Errorf("switches = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPartsJobsShowOnTheirOwnRow(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	a.mu.Lock()
	a.addonJob = partJob{state: jobDownloading, done: 5, total: 10}
	a.fullJob = partJob{state: jobFailed, err: "The download failed.", hint: "ignored while failed"}
	a.mu.Unlock()
	p := a.Snapshot().Parts
	if p.Addon.Job != "downloading" || p.Addon.Done != 5 || p.Addon.Total != 10 {
		t.Errorf("addon row = %+v", p.Addon)
	}
	if p.Full.Job != "failed" || p.Full.Note != "The download failed." {
		t.Errorf("full row = %+v", p.Full)
	}
	if p.Companion.Job != "" {
		t.Errorf("companion row = %+v", p.Companion)
	}
	a.mu.Lock()
	a.addonJob = partJob{hint: "Type /reload in game"}
	a.mu.Unlock()
	if got := a.Snapshot().Parts.Addon; got.Job != "" || got.Note != "Type /reload in game" {
		t.Errorf("addon row = %+v", got)
	}
}

func TestRefreshReadsTheFullPlayerFolderWithoutAnySwitch(t *testing.T) {
	f := newFake()
	f.fullState = addon.State{Installed: true, Version: "2.0.0"}
	a, _ := newApp(t, f, config.Config{})
	got := a.Snapshot().Parts.Full
	if !got.Installed || got.Version != "2.0.0" {
		t.Errorf("full row = %+v", got)
	}
}

// With every switch on and every part behind, the automatic updates come one
// per tick: the addon, then the Full Player, then the companion. Reordering the
// run changes what each tick does.
func TestAutomaticUpdatesTakeTheAddonThenTheFullPlayerThenTheCompanion(t *testing.T) {
	f := autoFake()
	a := availableApp(t, f, config.Config{AutoUpdate: true, AutoUpdateAddon: true, AutoUpdateFullPlayer: true})
	f.reset()
	for i, want := range []string{
		"FetchAsset,Install,RemoveAll",
		"FetchAsset,InstallFull,RemoveAll",
		"Writable,Fetch,Swap,RemoveAll,Quit",
	} {
		autoTicks(a, 1)
		if got := f.order(); got != want {
			t.Fatalf("tick %d did %s, want %s", i+1, got, want)
		}
		f.reset()
	}
}

// While one part's job runs, every other row that has a button carries the
// reason it is greyed, written by the app so the page only shows it.
func TestPartsOtherRowsAreGreyedWhileOneJobRuns(t *testing.T) {
	const busy = "Another update is running"
	tests := []struct {
		name    string
		working string // companion, addon or full; "" for no job
		set     func(a *App)
	}{
		{name: "no job"},
		{name: "a failed job is not running", working: "", set: func(a *App) { a.addonJob = partJob{state: jobFailed, err: "The download failed."} }},
		{name: "companion downloading", working: "companion", set: func(a *App) { a.upd.state = updDownloading }},
		{name: "companion installing", working: "companion", set: func(a *App) { a.upd.state = updInstalling }},
		{name: "addon downloading", working: "addon", set: func(a *App) { a.addonJob = partJob{state: jobDownloading} }},
		{name: "addon installing", working: "addon", set: func(a *App) { a.addonJob = partJob{state: jobInstalling} }},
		{name: "full player downloading", working: "full", set: func(a *App) { a.fullJob = partJob{state: jobDownloading} }},
		{name: "full player being removed", working: "full", set: func(a *App) { a.fullJob = partJob{state: jobInstalling, removing: true} }},
	}
	rows := func(p Parts) map[string]PartView {
		return map[string]PartView{"companion": p.Companion, "addon": p.Addon, "full": p.Full}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.bothArchives()
			f.addonState = addon.State{Installed: true, Version: "1.0.0"}
			f.fullState = addon.State{Installed: true, Version: "1.0.0"}
			a := checkedApp(t, f, config.Config{}, nil)
			before := rows(a.Snapshot().Parts)
			if tt.set != nil {
				a.mu.Lock()
				tt.set(a)
				a.mu.Unlock()
			}
			for id, got := range rows(a.Snapshot().Parts) {
				was := before[id]
				switch {
				case tt.working == "" || id == tt.working:
					if got.Disabled != was.Disabled {
						t.Errorf("%s row: disabled = %q, want %q", id, got.Disabled, was.Disabled)
					}
				case was.Action == "":
					t.Errorf("setup: %s row has no button", id)
				case got.Disabled != busy:
					t.Errorf("%s row: disabled = %q, want %q", id, got.Disabled, busy)
				}
			}
		})
	}
	t.Run("a row without a button carries no reason", func(t *testing.T) {
		f := newFake()
		f.bothArchives()
		f.latest.Version = "1.0.0" // the companion is current
		f.addonState = addon.State{Installed: true, Version: "1.0.0"}
		f.fullState = addon.State{Installed: true, Version: "1.0.0"}
		a := checkedApp(t, f, config.Config{}, nil)
		a.mu.Lock()
		a.addonJob = partJob{state: jobDownloading}
		a.mu.Unlock()
		if got := a.Snapshot().Parts.Companion; got.Action != "" || got.Disabled != "" {
			t.Errorf("companion row = %+v", got)
		}
	})
}

func TestPartsFullPlayerWaitsForTheWoWifyAddon(t *testing.T) {
	f := newFake()
	f.bothArchives()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	a := checkedApp(t, f, config.Config{}, nil)
	if got := a.Snapshot().Parts.Full; got.Action != "update" || got.Disabled != "Update the WoWify addon first" {
		t.Errorf("full row = %+v", got)
	}
}

// Remove waits while anything else runs, a job or a release check, and the row
// says why in the app's own words.
func TestFullPlayerRemoveIsGreyedWhileAJobOrACheckRuns(t *testing.T) {
	removeOf := func(a *App) string { return a.Snapshot().Parts.Full.RemoveDisabled }
	t.Run("idle", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		if row := a.Snapshot().Parts.Full; !row.CanRemove || row.RemoveDisabled != "" {
			t.Errorf("row = %+v", row)
		}
	})
	t.Run("a job runs", func(t *testing.T) {
		f := autoFake()
		f.assetGate = make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(f.assetGate) }) }
		t.Cleanup(release)
		a := allApp(t, f)
		if err := a.Do("updatePart", raw("addon")); err != nil {
			t.Fatal(err)
		}
		waitForCall(t, f, "FetchAsset")
		if got := removeOf(a); got != hintBusy {
			t.Errorf("removeDisabled = %q", got)
		}
		if err := a.Do("removeFullPlayer", nil); err == nil {
			t.Error("the removal was accepted while a job runs")
		}
		release()
		a.wait()
	})
	t.Run("a check runs", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.latestGate = make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(f.latestGate) }) }
		t.Cleanup(release)
		if err := a.Do("checkUpdate", nil); err != nil {
			t.Fatal(err)
		}
		waitForCall(t, f, "Latest")
		if got := removeOf(a); got != hintBusy {
			t.Errorf("removeDisabled = %q", got)
		}
		release()
		a.wait()
	})
	t.Run("nothing to remove", func(t *testing.T) {
		f := autoFake()
		f.fullState = addon.State{}
		a := allApp(t, f)
		if row := a.Snapshot().Parts.Full; row.CanRemove || row.RemoveDisabled != "" {
			t.Errorf("row = %+v", row)
		}
	})
}

func TestPartsFullPlayerBlockedByADevelopmentWoWify(t *testing.T) {
	f := newFake()
	f.bothArchives()
	f.addonState = addon.State{Installed: true, Version: "2.0.0", Dev: true}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	a := checkedApp(t, f, config.Config{}, nil)
	got := a.Snapshot().Parts.Full
	if got.Status != "dev" || got.Action != "" || got.Note != hintFullDev || got.CanRemove {
		t.Errorf("full row = %+v", got)
	}
}

func TestPartsFullPlayerInstalledWithNoReleaseKnown(t *testing.T) {
	f := newFake()
	f.latestErr = errors.New("offline")
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	a := checkedApp(t, f, config.Config{}, nil)
	got := a.Snapshot().Parts.Full
	if got.Status != "unknown" || got.Action != "" || !got.CanRemove || got.Version != "1.0.0" {
		t.Errorf("full row = %+v", got)
	}
}

// A failed update of the companion leaves its sentence on the companion's row.
func TestPartsFailedCompanionUpdateKeepsItsNote(t *testing.T) {
	f := newFake()
	f.fetchErr = errors.New("the download did not finish")
	a := availableApp(t, f, config.Config{})
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	got := a.Snapshot().Parts.Companion
	if got.Job != "failed" || got.Note != "The download did not finish." || got.Action != "update" {
		t.Errorf("companion row = %+v", got)
	}
}
