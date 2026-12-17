package app

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

// waitForCall waits until the fake has seen name, so a test can look at an app
// whose job is parked on a gate.
func waitForCall(t *testing.T, f *fake, name string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for f.count(name) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%s was never called", name)
		}
		time.Sleep(time.Millisecond)
	}
}

// bothArchives makes the release carry the two archives of the old shape.
func (f *fake) bothArchives() {
	f.withFullAsset()
	f.withAddonAsset()
}

func TestCompanionUpdateFetchesOnlyTheProgram(t *testing.T) {
	f := newFake()
	f.bothArchives()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{})
	f.reset()
	if err := a.Do("updatePart", raw("companion")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := f.order(); got != "Writable,Fetch,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
	if !f.fetchSkipAddon {
		t.Error("the addon archive was asked for")
	}
	if !reflect.DeepEqual(f.swapArgs, []string{"-updated"}) {
		t.Errorf("swap args = %q", f.swapArgs)
	}
	if f.count("Install") != 0 || f.count("FetchAsset") != 0 {
		t.Errorf("an addon was touched: %s", f.order())
	}
}

func TestCompanionUpdateLeavesTheAddonAlone(t *testing.T) {
	f := newFake()
	f.bothArchives()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{})
	_ = a.Do("startUpdate", nil)
	a.wait()
	if f.quits != 1 {
		t.Fatalf("the update did not finish: %s", f.order())
	}
	if len(f.installs) != 0 {
		t.Errorf("installs %v", f.installs)
	}
}

func TestAddonUpdateFetchesOnlyItsArchive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		newFiles bool
		hint     string
	}{
		{"files replaced", false, hintReload},
		{"files added", true, hintRestart},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			f.addonState = addon.State{Installed: true, Version: "1.0.0"}
			f.installRes = addon.InstallResult{Version: "2.0.0", NewFiles: tc.newFiles}
			a := availableApp(t, f, config.Config{})
			f.reset()
			before := a.Snapshot().Parts
			if err := a.Do("updatePart", raw("addon")); err != nil {
				t.Fatal(err)
			}
			a.wait()
			if got := f.order(); got != "FetchAsset,Install,RemoveAll" {
				t.Errorf("order = %s", got)
			}
			if !reflect.DeepEqual(f.assetNames, []string{"WoWify-2.0.0.zip"}) {
				t.Errorf("archives = %q", f.assetNames)
			}
			if len(f.installs) != 1 || !strings.HasSuffix(f.installs[0], "|"+filepath.Join(f.root, "WoWify")) {
				t.Errorf("installs = %v", f.installs)
			}
			after := a.Snapshot()
			if after.Parts.Addon.Note != tc.hint || after.Parts.Addon.Job != "" || after.Parts.Addon.Version != "2.0.0" {
				t.Errorf("addon row = %+v", after.Parts.Addon)
			}
			if after.Addon.Hint != tc.hint || after.Toast == nil || after.Toast.Text != tc.hint {
				t.Errorf("hint %q toast %+v", after.Addon.Hint, after.Toast)
			}
			if !reflect.DeepEqual(before.Companion, after.Parts.Companion) {
				t.Errorf("another row changed:\n%+v\n%+v", before, after.Parts)
			}
			// The Full Player folder is the one beside WoWify, and it was given too.
			if len(f.installFullDirs) != 1 || f.installFullDirs[0] != filepath.Join(f.root, "WoWify_FullPlayer") {
				t.Errorf("Full Player folders = %v", f.installFullDirs)
			}
		})
	}
}

func TestAddonUpdateShowsInstallingWhileInstallRuns(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.installGate = make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(f.installGate) }) }
	t.Cleanup(release)
	a := availableApp(t, f, config.Config{})
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	waitForCall(t, f, "Install")
	if j := a.Snapshot().Parts.Addon.Job; j != "installing" {
		t.Errorf("job = %q while the install waits", j)
	}
	release()
	a.wait()
	if j := a.Snapshot().Parts.Addon.Job; j != "" {
		t.Errorf("job = %q after the install", j)
	}
}

func TestAddonUpdateWorksWhileTheCompanionFolderIsNotWritable(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.writableErr = update.ErrNotWritable
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{})
	_ = a.Do("updatePart", raw("addon"))
	a.wait()
	if f.count("Install") != 1 || f.count("Writable") != 0 {
		t.Errorf("order = %s", f.order())
	}
	if s := a.Snapshot().Parts; s.Companion.Job != "" || s.Addon.Job != "" {
		t.Errorf("rows = %+v", s)
	}
}

func TestAddonInstallLooksTheReleaseUpWhenNoneIsKnown(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := f.order(); got != "Latest,FetchAsset,Install,RemoveAll" {
		t.Errorf("order = %s", got)
	}
	if v := a.Snapshot().Parts.Addon.Version; v != "2.0.0" {
		t.Errorf("version = %q", v)
	}
}

func TestAddonJobRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(*fake)
		wants string
	}{
		{"no game folder", func(f *fake) { f.rootOK = false }, hintChooseGame},
		{"development install", func(f *fake) { f.addonState = addon.State{Installed: true, Dev: true} }, hintDev},
		{"already at the release", func(f *fake) {
			f.addonState = addon.State{Installed: true, Version: "2.0.0"}
			f.fullState = f.addonState
		}, "There is nothing to install"},
		{"release without an addon", func(f *fake) { f.latest.Assets = nil }, hintNoAddonAsset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			tc.set(f)
			a := checkedApp(t, f, config.Config{}, nil)
			f.reset()
			err := a.Do("updatePart", raw("addon"))
			if err == nil || err.Error() != tc.wants {
				t.Errorf("err = %v, want %q", err, tc.wants)
			}
			a.wait()
			if got := f.order(); got != "" {
				t.Errorf("a dependency was called: %s", got)
			}
			if j := a.Snapshot().Parts.Addon.Job; j != "" {
				t.Errorf("job = %q", j)
			}
		})
	}
}

// The folder is read again when the job starts: an addon that something else
// brought up to date, or replaced with a development copy, since the last look
// is left alone.
func TestAddonJobLooksAtTheFolderAgainBeforeInstalling(t *testing.T) {
	for _, tc := range []struct {
		name string
		now  addon.State
		note string
	}{
		{"brought up to date elsewhere", addon.State{Installed: true, Version: "2.0.0"}, ""},
		{"newer than the release", addon.State{Installed: true, Version: "2.1.0"}, ""},
		{"became a development install", addon.State{Installed: true, Dev: true}, hintDev},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			f.addonState = addon.State{Installed: true, Version: "1.0.0"}
			a := checkedApp(t, f, config.Config{}, nil)
			f.mu.Lock()
			f.addonState, f.fullState = tc.now, tc.now
			f.mu.Unlock()
			f.reset()
			if err := a.Do("updatePart", raw("addon")); err != nil {
				t.Fatal(err)
			}
			a.wait()
			for _, name := range []string{"FetchAsset", "Install"} {
				if n := f.count(name); n != 0 {
					t.Errorf("%s was called %d times: %s", name, n, f.order())
				}
			}
			row := a.Snapshot().Parts.Addon
			if tc.note == "" && row.Job != "" {
				t.Errorf("job = %q, want none", row.Job)
			}
			if tc.note != "" && row.Note != tc.note {
				t.Errorf("note = %q, want %q", row.Note, tc.note)
			}
		})
	}
}

func TestAddonJobFailureStaysOnItsRow(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.assetErr = errors.New(`get C:\secret\x`)
	a := availableApp(t, f, config.Config{})
	_ = a.Do("updatePart", raw("addon"))
	a.wait()
	s := a.Snapshot()
	row := s.Parts.Addon
	if row.Job != "failed" || strings.Contains(row.Note, `C:\`) || !strings.HasSuffix(row.Note, ".") {
		t.Errorf("addon row = %+v", row)
	}
	if s.Toast == nil || s.Toast.Text != row.Note {
		t.Errorf("toast = %+v", s.Toast)
	}
	if s.Parts.Companion.Action != "update" || s.Parts.Companion.Job != "" {
		t.Errorf("companion row = %+v", s.Parts.Companion)
	}
	if row.Action != "update" {
		t.Errorf("the failed row offers %q, want a retry", row.Action)
	}
	a.mu.Lock()
	failedFor := a.addonJob.failedFor
	a.mu.Unlock()
	if failedFor != "2.0.0" {
		t.Errorf("failedFor = %q", failedFor)
	}
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatalf("the companion update was refused: %v", err)
	}
	a.wait()
	if f.quits != 1 {
		t.Errorf("the companion update did not run: %s", f.order())
	}

	f.assetErr = nil
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatalf("no retry: %v", err)
	}
	a.wait()
	s = a.Snapshot()
	if s.Parts.Addon.Job != "" || s.Parts.Addon.Note != hintReload {
		t.Errorf("addon row after the retry = %+v", s.Parts.Addon)
	}
	a.mu.Lock()
	failedFor = a.addonJob.failedFor
	a.mu.Unlock()
	if failedFor != "" {
		t.Errorf("failedFor = %q after a success", failedFor)
	}
}

func TestAddonJobFailuresAreInPlainWords(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fake)
		hint string
	}{
		{"download", func(f *fake) { f.assetErr = errors.New(`get C:\secret\x: refused`) }, hintAddonFetch},
		{"install", func(f *fake) { f.installErr = errors.New(`rename C:\secret\x: denied`) }, hintAddonFailed},
		{"staging", func(f *fake) { f.installErr = addon.ErrStagingInTheWay }, hintAddonStaging},
		{"archive", func(f *fake) { f.installErr = addon.ErrBadArchive }, hintAddonBadArchive},
		{"development link", func(f *fake) { f.installErr = addon.ErrDevInstall }, hintDev},
		{"temp folder", func(f *fake) { f.tempErr = errors.New(`mkdir C:\secret: denied`) }, hintAddonFailed},
		{"lookup", func(f *fake) { f.latestErr = errors.New(`get https://x: C:\secret refused`) }, hintLookupFailed},
		{"no updates in this build", func(f *fake) { f.latestErr = update.ErrNotConfigured }, hintNoUpdates},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			tc.set(f)
			a, _ := newApp(t, f, config.Config{})
			if err := a.Do("updatePart", raw("addon")); err != nil {
				t.Fatal(err)
			}
			a.wait()
			row := a.Snapshot().Parts.Addon
			if row.Job != "failed" || row.Note != tc.hint || strings.Contains(row.Note, `C:\`) {
				t.Errorf("addon row = %+v", row)
			}
			if f.count("Swap") != 0 || f.count("Fetch") != 0 {
				t.Errorf("order = %s", f.order())
			}
		})
	}
}

func TestPartJobsShareOneGate(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.assetGate = make(chan struct{})
	a := availableApp(t, f, config.Config{})
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	waitForCall(t, f, "FetchAsset")
	if j := a.Snapshot().Parts.Addon.Job; j != "downloading" {
		t.Errorf("job = %q while the download waits", j)
	}
	for _, act := range []struct {
		name string
		arg  []byte
	}{
		{"updatePart", raw("companion")},
		{"updatePart", raw("addon")},
		{"startUpdate", nil},
		{"checkUpdate", nil},
		{"updateAll", nil},
	} {
		if err := a.Do(act.name, act.arg); err == nil || err.Error() != errAlreadyBusy {
			t.Errorf("%s %s: err = %v", act.name, act.arg, err)
		}
	}
	close(f.assetGate)
	a.wait()
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Errorf("refused after the job finished: %v", err)
	}
	a.wait()
}

func TestAJobThatPanicsFailsOnlyItsRow(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a := availableApp(t, f, config.Config{})
	before := a.Snapshot().Parts
	f.mu.Lock()
	f.assetPanic = true
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	after := a.Snapshot().Parts
	if row := after.Addon; row.Job != "failed" || row.Note != "Something went wrong." {
		t.Errorf("addon row = %+v", row)
	}
	if !reflect.DeepEqual(before.Companion, after.Companion) {
		t.Errorf("companion row changed: %+v", after.Companion)
	}
	if len(f.removed) != 1 {
		t.Errorf("temp folder left: %v", f.removed)
	}
	f.mu.Lock()
	f.assetPanic = false
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatalf("a later job was refused: %v", err)
	}
	a.wait()
	if row := a.Snapshot().Parts.Addon; row.Job != "" {
		t.Errorf("addon row after a retry = %+v", row)
	}
}

func TestUpdatePartNeedsAKnownPart(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	if err := a.Do("updatePart", raw("everything")); err == nil || err.Error() != `unknown part "everything"` {
		t.Errorf("unknown name: %v", err)
	}
	if err := a.Do("updatePart", raw(3)); err == nil {
		t.Error("a number was accepted")
	}
}

// A release that an addon job finds by itself is the release the companion row
// works from too: its button appears at once, the state moves to available, and
// the one notification per release is left to the ordinary check.
func TestAReleaseFoundByAnAddonJobOffersTheCompanionUpdate(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	a, _ := newApp(t, f, config.Config{})
	if row := a.Snapshot().Parts.Companion; row.Action != "" {
		t.Fatalf("setup: companion row = %+v", row)
	}
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	s := a.Snapshot()
	if s.Update.State != "available" || s.Parts.Companion.Action != "update" || s.Parts.Companion.Status != "available" {
		t.Errorf("update %+v, companion row %+v", s.Update, s.Parts.Companion)
	}
	if len(f.notifies) != 0 {
		t.Errorf("the job notified: %q", f.notifies)
	}
	// The check that runs afterwards tells the player once.
	if err := a.Do("checkUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if len(f.notifies) != 1 {
		t.Errorf("notifications = %q, want one", f.notifies)
	}
}

func TestAReleaseFoundByAnAddonJobThatIsNotNewerLeavesTheCompanionAlone(t *testing.T) {
	f := newFake()
	f.latest.Version = "1.0.0"
	f.withAddonAsset()
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if s := a.Snapshot(); s.Update.State != "idle" || s.Parts.Companion.Action != "" {
		t.Errorf("update %+v, companion row %+v", s.Update, s.Parts.Companion)
	}
}

// The note that says to type /reload goes once the game has loaded its UI again
// after the install: a /reload and a game start both count, a link that was only
// lost and found again does not.
func TestReloadHintOnARowClearsWhenTheGameLoadsAgain(t *testing.T) {
	setStatus := func(f *fake, phase engine.Phase, loads int) {
		f.mu.Lock()
		f.status = engine.Status{Phase: phase, Loads: loads}
		f.mu.Unlock()
	}
	noteOf := func(a *App) string { return a.Snapshot().Parts.Addon.Note }
	install := func(t *testing.T, a *App) {
		t.Helper()
		if err := a.Do("updatePart", raw("addon")); err != nil {
			t.Fatal(err)
		}
		a.wait()
		if noteOf(a) != hintReload {
			t.Fatalf("setup: note = %q", noteOf(a))
		}
	}
	t.Run("installed while the game was closed, then the first link", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		install(t, a)
		autoTicks(a, 2)
		if noteOf(a) != hintReload {
			t.Fatalf("note = %q before the game linked", noteOf(a))
		}
		setStatus(f, engine.Listening, 0)
		autoTicks(a, 1)
		setStatus(f, engine.Linked, 1)
		autoTicks(a, 1)
		if noteOf(a) != "" {
			t.Errorf("note = %q after the game linked", noteOf(a))
		}
	})
	t.Run("installed while linked, then a reload", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		setStatus(f, engine.Linked, 1)
		autoTicks(a, 1)
		install(t, a)
		autoTicks(a, 3)
		if noteOf(a) != hintReload {
			t.Fatalf("note = %q while the old load is still linked", noteOf(a))
		}
		setStatus(f, engine.Linked, 2) // /reload: still linked, a new load
		autoTicks(a, 1)
		if noteOf(a) != "" {
			t.Errorf("note = %q after the reload", noteOf(a))
		}
	})
	t.Run("a link lost and found by the same load", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		setStatus(f, engine.Linked, 1)
		autoTicks(a, 1)
		install(t, a)
		setStatus(f, engine.Listening, 1) // the window was covered for a while
		autoTicks(a, 1)
		setStatus(f, engine.Linked, 1)
		autoTicks(a, 2)
		if noteOf(a) != hintReload {
			t.Errorf("note = %q: nothing was reloaded", noteOf(a))
		}
	})
	t.Run("a reload that happened before the install does not count", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		setStatus(f, engine.Linked, 1)
		autoTicks(a, 1)
		setStatus(f, engine.Linked, 2) // reloaded while the download ran
		install(t, a)
		autoTicks(a, 2)
		if noteOf(a) != hintReload {
			t.Errorf("note = %q", noteOf(a))
		}
	})
	t.Run("a note that is not about reloading stays", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		a.mu.Lock()
		a.addonJob = partJob{hint: hintDev}
		a.mu.Unlock()
		setStatus(f, engine.Linked, 5)
		autoTicks(a, 1)
		if got := a.Snapshot().Parts.Addon.Note; got != hintDev {
			t.Errorf("note = %q", got)
		}
	})
}

// New files need the game restarted: a /reload does not clear that note. It goes
// once the game was seen not running after the install and has linked again.
func TestRestartHintOnARowClearsOnlyAfterTheGameWasGone(t *testing.T) {
	setStatus := func(f *fake, phase engine.Phase, loads int) {
		f.mu.Lock()
		f.status = engine.Status{Phase: phase, Loads: loads}
		f.mu.Unlock()
	}
	noteOf := func(a *App) string { return a.Snapshot().Parts.Addon.Note }
	f := autoFake()
	f.installRes = addon.InstallResult{Version: "2.0.0", NewFiles: true}
	a := allApp(t, f)
	setStatus(f, engine.Linked, 1)
	autoTicks(a, 1)
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if noteOf(a) != hintRestart {
		t.Fatalf("setup: note = %q", noteOf(a))
	}
	setStatus(f, engine.Linked, 2) // only a /reload
	autoTicks(a, 2)
	if noteOf(a) != hintRestart {
		t.Fatalf("note = %q after a reload alone", noteOf(a))
	}
	setStatus(f, engine.Asleep, 2) // the game is closed
	autoTicks(a, 1)
	if noteOf(a) != hintRestart {
		t.Fatalf("note = %q while the game is closed", noteOf(a))
	}
	setStatus(f, engine.Linked, 3) // and started again
	autoTicks(a, 1)
	if noteOf(a) != "" {
		t.Errorf("note = %q after the game restarted", noteOf(a))
	}
}

// A job that panics fails its own row. The release check that is due is not
// pushed back: nothing about the lookup went wrong.
func TestAPanickingPartJobDoesNotDelayTheNextCheck(t *testing.T) {
	f := autoFake()
	a := allApp(t, f)
	a.mu.Lock()
	before := a.nextCheck
	a.mu.Unlock()
	f.mu.Lock()
	f.assetPanic = true
	f.mu.Unlock()
	if err := a.Do("updatePart", raw("addon")); err != nil {
		t.Fatal(err)
	}
	a.wait()
	a.mu.Lock()
	after := a.nextCheck
	a.mu.Unlock()
	if !after.Equal(before) {
		t.Errorf("the next check moved from %v to %v", before, after)
	}
	if row := a.Snapshot().Parts; row.Addon.Job == "downloading" {
		t.Errorf("rows = %+v", row)
	}
}

// The jobs look at the folders and the release once more when they run, so the
// answer can differ from the one the click was given. Each refusal inside a job
// fails its own row, in plain words, before anything is downloaded.
func TestAddonJobRefusesInsideTheJob(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(*fake, *App)
		known bool // a release is known before the job runs
		hint  string
	}{
		{"no game folder", func(f *fake, _ *App) { f.rootOK = false }, true, hintChooseGame},
		{"development install", func(f *fake, _ *App) { f.addonState = addon.State{Installed: true, Dev: true} }, true, hintDev},
		{"release without an addon", func(_ *fake, a *App) {
			a.mu.Lock()
			a.upd.rel.Assets = nil
			a.mu.Unlock()
		}, true, hintNoAddonAsset},
		{"release cannot be looked up", func(f *fake, _ *App) { f.latestErr = errors.New("offline") }, false, hintLookupFailed},
		{"no updates in this build", func(f *fake, _ *App) { f.latestErr = update.ErrNotConfigured }, false, hintNoUpdates},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.withAddonAsset()
			f.addonState = addon.State{Installed: true, Version: "1.0.0"}
			var a *App
			if tc.known {
				a = availableApp(t, f, config.Config{})
			} else {
				a, _ = newApp(t, f, config.Config{})
			}
			f.reset()
			tc.set(f, a)
			if a.runAddon(context.Background()) {
				t.Error("the job reported success")
			}
			row := a.Snapshot().Parts.Addon
			if row.Job != "failed" || row.Note != tc.hint {
				t.Errorf("addon row = %+v, want a failure saying %q", row, tc.hint)
			}
			for _, name := range []string{"FetchAsset", "Install", "Fetch", "Swap"} {
				if f.count(name) != 0 {
					t.Errorf("%s was called: %s", name, f.order())
				}
			}
		})
	}
}

func TestCompanionJobRefusesInsideTheJob(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fake, *App)
		job  string
		note string
	}{
		{"no release is known", func(_ *fake, a *App) {
			a.mu.Lock()
			a.upd.rel = nil
			a.mu.Unlock()
		}, "failed", "No release is known."},
		{"its folder cannot be written", func(f *fake, _ *App) { f.writableErr = update.ErrNotWritable }, "notWritable", errText(update.ErrNotWritable)},
		{"the check of its folder fails", func(f *fake, _ *App) { f.writableErr = errors.New("no such drive") }, "failed", "No such drive."},
		{"no temporary folder", func(f *fake, _ *App) { f.tempErr = errors.New("disk full") }, "failed", "Disk full."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			a := availableApp(t, f, config.Config{})
			f.reset()
			tc.set(f, a)
			if a.runCompanion(context.Background()) {
				t.Error("the job reported success")
			}
			row := a.Snapshot().Parts.Companion
			if row.Job != tc.job || row.Note != tc.note {
				t.Errorf("companion row = %+v, want job %q note %q", row, tc.job, tc.note)
			}
			for _, name := range []string{"Fetch", "Swap", "Quit"} {
				if f.count(name) != 0 {
					t.Errorf("%s was called: %s", name, f.order())
				}
			}
			if f.count("Install") != 0 {
				t.Errorf("an addon was touched: %s", f.order())
			}
		})
	}
}

// A release whose addon version is empty (no archive named like an addon, or
// several) has no addon: the addon row says so, and no job downloads anything,
// whatever is installed.
func TestAReleaseWithoutAnAddonVersionOffersNoAddonWork(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	f.fullState = addon.State{Installed: true, Version: "1.0.0"}
	f.latest.AddonVersion = ""
	f.latest.Assets = map[string]string{"WoWify-2.0.0.zip": "https://example.test/a.zip", "WoWify_FullPlayer-2.0.0.zip": "https://example.test/f.zip"}
	a := checkedApp(t, f, config.Config{}, nil)
	f.reset()
	s := a.Snapshot()
	if s.Parts.Addon.Status != "unavailable" || s.Parts.Addon.Action != "" || s.Parts.Addon.Note != hintNoAddonAsset {
		t.Errorf("addon row = %+v", s.Parts.Addon)
	}
	if got := s.Update.AllParts; len(got) != 0 {
		t.Errorf("AllParts = %v", got)
	}
	if err := a.Do("updatePart", raw("addon")); err == nil {
		t.Error("the click was accepted")
	}
	if err := a.Do("updatePart", raw("full")); err == nil {
		t.Error("the Full Player has no row of its own to click")
	}
	a.wait()
	if got := f.order(); got != "" {
		t.Errorf("a dependency was called: %s", got)
	}
}
