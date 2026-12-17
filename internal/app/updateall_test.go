package app

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/engine"
)

// allApp is an app that has found a release all three parts are behind, with
// the game closed. The calls of the check are forgotten.
func allApp(t *testing.T, f *fake) *App {
	t.Helper()
	a := availableApp(t, f, config.Config{})
	f.reset()
	return a
}

func TestUpdateAllRunsAddonsThenFullPlayerThenCompanion(t *testing.T) {
	f := autoFake()
	a := allApp(t, f)
	if got := a.Snapshot().Update.AllParts; !reflect.DeepEqual(got, []string{"addon", "full", "companion"}) {
		t.Fatalf("AllParts = %v", got)
	}
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	want := "FetchAsset,Install,RemoveAll,FetchAsset,InstallFull,RemoveAll,Writable,Fetch,Swap,RemoveAll,Quit"
	if got := f.order(); got != want {
		t.Errorf("order = %s\nwant    %s", got, want)
	}
	if !reflect.DeepEqual(f.swapArgs, []string{"-updated"}) {
		t.Errorf("swap args = %q", f.swapArgs)
	}
}

func TestUpdateAllStopsAtTheFirstFailure(t *testing.T) {
	t.Run("addon", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.assetErr = errors.New("offline")
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		for _, name := range []string{"InstallFull", "Fetch", "Swap", "Quit"} {
			if n := f.count(name); n != 0 {
				t.Errorf("%s was called %d times: %s", name, n, f.order())
			}
		}
		s := a.Snapshot()
		if s.Toast == nil || s.Toast.Text != "Update all stopped. The WoWify addon did not update." {
			t.Errorf("toast = %+v", s.Toast)
		}
		if s.Parts.Addon.Job != "failed" {
			t.Errorf("addon row = %+v", s.Parts.Addon)
		}
		if s.Parts.Full.Action != "update" || s.Parts.Companion.Action != "update" || s.Parts.Full.Job != "" || s.Parts.Companion.Job != "" {
			t.Errorf("the rows after it changed: %+v / %+v", s.Parts.Full, s.Parts.Companion)
		}
	})
	t.Run("full player", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.fullInstallErr = errors.New("denied")
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		if f.count("Install") != 1 || f.count("Fetch") != 0 || f.count("Swap") != 0 || f.quits != 0 {
			t.Errorf("order = %s", f.order())
		}
		s := a.Snapshot()
		if s.Toast == nil || s.Toast.Text != "Update all stopped. The Full Player addon did not update." {
			t.Errorf("toast = %+v", s.Toast)
		}
		if s.Parts.Addon.Version != "2.0.0" || s.Parts.Addon.Job != "" || s.Parts.Full.Job != "failed" || s.Parts.Companion.Action != "update" {
			t.Errorf("rows = %+v", s.Parts)
		}
	})
	t.Run("companion", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.swapErr = errors.New("denied")
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		s := a.Snapshot()
		if s.Toast == nil || s.Toast.Text != "Update all stopped. The companion did not update." || f.quits != 0 {
			t.Errorf("toast = %+v quits %d", s.Toast, f.quits)
		}
	})
}

func TestUpdateAllStopsWhenAnAddonStillOffersAnAction(t *testing.T) {
	f := autoFake()
	a := allApp(t, f)
	f.mu.Lock()
	f.installNoEffect = true // the install works, but the version read back is still behind
	f.mu.Unlock()
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.count("Install") != 1 {
		t.Fatalf("setup: order = %s", f.order())
	}
	for _, name := range []string{"InstallFull", "Fetch", "Swap", "Quit"} {
		if n := f.count(name); n != 0 {
			t.Errorf("%s was called %d times after the stop: %s", name, n, f.order())
		}
	}
	s := a.Snapshot()
	if s.Toast == nil || s.Toast.Text != "Update all stopped. The WoWify addon did not update." {
		t.Errorf("toast = %+v", s.Toast)
	}
	if s.Parts.Full.Job != "" || s.Parts.Companion.Action != "update" || s.Parts.Companion.Job != "" {
		t.Errorf("the rows after it changed: %+v / %+v", s.Parts.Full, s.Parts.Companion)
	}
}

func TestUpdateAllPanicInOneStepFailsOnlyThatStep(t *testing.T) {
	t.Run("addon", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.assetPanic = true
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		s := a.Snapshot()
		if s.Parts.Addon.Job != "failed" {
			t.Errorf("addon row = %+v", s.Parts.Addon)
		}
		if s.Parts.Full.Job != "" || s.Parts.Full.Action != "update" || s.Parts.Companion.Job != "" || s.Parts.Companion.Action != "update" {
			t.Errorf("the rows after it changed: %+v / %+v", s.Parts.Full, s.Parts.Companion)
		}
		if n := f.count("FetchAsset"); n != 1 {
			t.Errorf("a later step ran: %s", f.order())
		}
		for _, name := range []string{"Install", "InstallFull", "Fetch", "Swap", "Quit"} {
			if f.count(name) != 0 {
				t.Errorf("%s was called: %s", name, f.order())
			}
		}
		f.mu.Lock()
		f.assetPanic = false
		f.mu.Unlock()
		// The gate is open again: the addon's own retry is accepted, and runs.
		if err := a.Do("updatePart", raw("addon")); err != nil {
			t.Errorf("the retry after the panic: %v", err)
		}
		a.wait()
		if f.count("Install") != 1 {
			t.Errorf("the retry did not install: %s", f.order())
		}
	})
	t.Run("companion", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.fetchPanic = true
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		s := a.Snapshot()
		if s.Update.State != "failed" || f.quits != 0 {
			t.Errorf("update = %+v quits %d", s.Update, f.quits)
		}
		if s.Parts.Addon.Job != "" || s.Parts.Addon.Version != "2.0.0" || s.Parts.Full.Job != "" || s.Parts.Full.Version != "2.0.0" {
			t.Errorf("the finished steps changed: %+v / %+v", s.Parts.Addon, s.Parts.Full)
		}
		// The gate is open again: the next click is not refused as busy.
		f.mu.Lock()
		f.fetchPanic = false
		f.mu.Unlock()
		if err := a.Do("updatePart", raw("companion")); err != nil {
			t.Errorf("the retry after the panic: %v", err)
		}
		a.wait()
		if f.quits != 1 {
			t.Errorf("the retry did not finish: %s", f.order())
		}
	})
}

func TestUpdateAllAsksOnlyWhenTheCompanionIsIncludedAndSomethingWouldBeInterrupted(t *testing.T) {
	t.Run("linked, companion included", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.status = engine.Status{Phase: engine.Linked}
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		u := a.Snapshot().Update
		if !u.NeedsConfirm || u.ConfirmFor != "all" || strings.Contains(u.ConfirmText, msgSpotifyWillClose) {
			t.Fatalf("update = %+v", u)
		}
		if got := f.order(); got != "" {
			t.Fatalf("a dependency was called before the answer: %s", got)
		}
		if err := a.Do("confirmUpdate", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		want := "FetchAsset,Install,RemoveAll,FetchAsset,InstallFull,RemoveAll,Writable,Fetch,Swap,RemoveAll,Quit"
		if got := f.order(); got != want {
			t.Errorf("order = %s", got)
		}
		if u := a.Snapshot().Update; u.NeedsConfirm || u.ConfirmFor != "" {
			t.Errorf("the question stayed: %+v", u)
		}
	})
	t.Run("showing a page withdraws the question", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.status = engine.Status{Phase: engine.Linked}
		f.mu.Unlock()
		_ = a.Do("updateAll", nil)
		if err := a.Do("showPage", raw("updates")); err != nil {
			t.Fatal(err)
		}
		if u := a.Snapshot().Update; u.NeedsConfirm || u.ConfirmFor != "" {
			t.Errorf("update = %+v", u)
		}
		// With the question gone a confirm has nothing to answer: it is refused
		// and nothing starts, although the companion's own update is due.
		if err := a.Do("confirmUpdate", nil); err == nil {
			t.Error("a confirm without a question was accepted")
		}
		a.wait()
		for _, name := range []string{"FetchAsset", "Fetch", "Swap", "Quit"} {
			if n := f.count(name); n != 0 {
				t.Errorf("the withdrawn question still ran the update: %s was called %d times: %s", name, n, f.order())
			}
		}
	})
	t.Run("linked, only the addons are behind", func(t *testing.T) {
		f := autoFake()
		f.latest.Version = "1.0.0" // the companion is current; the addons are not
		a := checkedApp(t, f, config.Config{}, nil)
		f.reset()
		f.mu.Lock()
		f.status = engine.Status{Phase: engine.Linked}
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		if u := a.Snapshot().Update; u.NeedsConfirm {
			t.Errorf("asked about an addon update: %+v", u)
		}
		if got := f.order(); got != "FetchAsset,Install,RemoveAll,FetchAsset,InstallFull,RemoveAll" {
			t.Errorf("order = %s", got)
		}
	})
	t.Run("a Spotify the companion started", func(t *testing.T) {
		r := newDirectApp(t, config.Config{SpotifyDirect: true}, "connected")
		r.f.bothArchives()
		r.f.addonState = addon.State{Installed: true, Version: "1.0.0"}
		r.f.fullState = addon.State{Installed: true, Version: "1.0.0"}
		r.f.status = engine.Status{Phase: engine.Asleep}
		r.tick() // finds the release
		r.f.reset()
		if err := r.a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		r.a.wait()
		u := r.a.Snapshot().Update
		if !u.NeedsConfirm || u.ConfirmFor != "all" || !strings.Contains(u.ConfirmText, msgSpotifyWillClose) {
			t.Fatalf("update = %+v", u)
		}
		if got := r.f.order(); got != "" {
			t.Errorf("a dependency was called before the answer: %s", got)
		}
	})
}

func TestUpdateAllListNeedsTwoRowsToBeOfferedButOneRunsByAction(t *testing.T) {
	// Only the companion is behind.
	f := autoFake()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullState = addon.State{Installed: true, Version: "2.0.0"}
	a := allApp(t, f)
	if got := a.Snapshot().Update.AllParts; len(got) != 0 {
		t.Fatalf("AllParts = %v with one part behind", got)
	}
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatalf("one part was refused: %v", err)
	}
	a.wait()
	if got := f.order(); got != "Writable,Fetch,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}

	// The addon and the companion.
	f = autoFake()
	f.fullState = addon.State{Installed: true, Version: "2.0.0"}
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a = allApp(t, f)
	if got := a.Snapshot().Update.AllParts; !reflect.DeepEqual(got, []string{"addon", "companion"}) {
		t.Errorf("AllParts = %v", got)
	}
}

func TestUpdateAllIncludesAGreyedFullPlayerOnlyWhenTheAddonIsInTheRun(t *testing.T) {
	list := func(a *App) []part {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.allPlanLocked()
	}
	t.Run("the addon is in the run", func(t *testing.T) {
		a := allApp(t, autoFake())
		if got := list(a); !reflect.DeepEqual(got, []part{partAddon, partFull, partCompanion}) {
			t.Errorf("list = %v", got)
		}
	})
	t.Run("a development copy of the addon", func(t *testing.T) {
		f := autoFake()
		f.addonState = addon.State{Installed: true, Version: "1.0.0-dev", Dev: true}
		a := allApp(t, f)
		if got := list(a); !reflect.DeepEqual(got, []part{partCompanion}) {
			t.Errorf("list = %v", got)
		}
	})
	t.Run("an addon whose version cannot be read", func(t *testing.T) {
		f := autoFake()
		f.addonState = addon.State{Installed: true, Version: "abc"}
		a := allApp(t, f)
		if got := list(a); !reflect.DeepEqual(got, []part{partCompanion}) {
			t.Errorf("list = %v", got)
		}
	})
	t.Run("a missing Full Player is not installed by it", func(t *testing.T) {
		f := autoFake()
		f.fullState = addon.State{}
		a := allApp(t, f)
		if got := list(a); !reflect.DeepEqual(got, []part{partAddon, partCompanion}) {
			t.Errorf("list = %v", got)
		}
	})
}

func TestUpdateAllWithoutAReleaseIsRefusedAndOffersNothing(t *testing.T) {
	f := autoFake()
	f.addonState = addon.State{}
	f.latestErr = errors.New("offline")
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	f.reset()
	if got := a.Snapshot().Update.AllParts; len(got) != 0 {
		t.Errorf("AllParts = %v", got)
	}
	if err := a.Do("updateAll", nil); err == nil || err.Error() != "There is nothing to update" {
		t.Errorf("err = %v", err)
	}
	a.wait()
	if got := f.order(); got != "" {
		t.Errorf("a dependency was called: %s", got)
	}
}

func TestSingleCompanionQuestionStillWorks(t *testing.T) {
	f := autoFake()
	a := allApp(t, f)
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Linked}
	f.mu.Unlock()
	if err := a.Do("startUpdate", nil); err != nil {
		t.Fatal(err)
	}
	u := a.Snapshot().Update
	if !u.NeedsConfirm || u.ConfirmFor != "companion" {
		t.Fatalf("update = %+v", u)
	}
	if err := a.Do("confirmUpdate", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := f.order(); got != "Writable,Fetch,Swap,RemoveAll,Quit" {
		t.Errorf("order = %s", got)
	}
}

func TestUpdateAllIsOneJob(t *testing.T) {
	f := autoFake()
	f.assetGate = make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(f.assetGate) }) }
	t.Cleanup(release)
	a := allApp(t, f)
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatal(err)
	}
	waitForCall(t, f, "FetchAsset")
	for _, act := range []struct {
		name string
		arg  []byte
	}{{"updatePart", raw("addon")}, {"updatePart", raw("companion")}, {"updateAll", nil}, {"confirmUpdate", nil}} {
		if err := a.Do(act.name, act.arg); err == nil || err.Error() != errAlreadyBusy {
			t.Errorf("%s: err = %v", act.name, err)
		}
	}
	release()
	a.wait()
	if f.quits != 1 {
		t.Errorf("the run did not finish: %s", f.order())
	}
}

func TestUpdateQuestionIsWrittenByTheApp(t *testing.T) {
	const linkedCompanion = `The game is linked. Updating the companion restarts it, so the player shows "not connected" for a few seconds. Update anyway?`
	const linkedAll = `The game is linked. Updating all restarts the companion, so the player shows "not connected" for a few seconds. Afterwards the Updates page says whether to type /reload or restart the game. Update anyway?`
	const linkedAllCompanion = `The game is linked. Updating all restarts the companion, so the player shows "not connected" for a few seconds. Update anyway?`
	t.Run("linked, the companion alone", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.status = engine.Status{Phase: engine.Linked}
		f.mu.Unlock()
		if err := a.Do("startUpdate", nil); err != nil {
			t.Fatal(err)
		}
		if u := a.Snapshot().Update; u.ConfirmText != linkedCompanion {
			t.Errorf("text = %q", u.ConfirmText)
		}
	})
	t.Run("linked, all", func(t *testing.T) {
		f := autoFake()
		a := allApp(t, f)
		f.mu.Lock()
		f.status = engine.Status{Phase: engine.Linked}
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		if u := a.Snapshot().Update; u.ConfirmText != linkedAll {
			t.Errorf("text = %q", u.ConfirmText)
		}
	})
	t.Run("linked, all, the companion alone in the run", func(t *testing.T) {
		f := autoFake()
		f.addonState = addon.State{Installed: true, Version: "2.0.0"}
		f.fullState = addon.State{Installed: true, Version: "2.0.0"}
		a := allApp(t, f)
		f.mu.Lock()
		f.status = engine.Status{Phase: engine.Linked}
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		if u := a.Snapshot().Update; u.ConfirmText != linkedAllCompanion {
			t.Errorf("text = %q", u.ConfirmText)
		}
	})
	t.Run("linked, all, one addon and the companion", func(t *testing.T) {
		f := autoFake()
		f.fullState = addon.State{Installed: true, Version: "2.0.0"}
		a := allApp(t, f)
		f.mu.Lock()
		f.status = engine.Status{Phase: engine.Linked}
		f.mu.Unlock()
		if err := a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		if u := a.Snapshot().Update; u.ConfirmText != linkedAll {
			t.Errorf("text = %q", u.ConfirmText)
		}
	})
	t.Run("not linked, a Spotify the companion started", func(t *testing.T) {
		r := newDirectApp(t, config.Config{SpotifyDirect: true}, "connected")
		r.f.bothArchives()
		r.f.addonState = addon.State{Installed: true, Version: "1.0.0"}
		r.f.fullState = addon.State{Installed: true, Version: "1.0.0"}
		r.f.status = engine.Status{Phase: engine.Asleep}
		r.tick()
		if err := r.a.Do("updateAll", nil); err != nil {
			t.Fatal(err)
		}
		if u := r.a.Snapshot().Update; u.ConfirmText != "Spotify will close. Update anyway?" {
			t.Errorf("text = %q", u.ConfirmText)
		}
	})
	t.Run("no question, no text", func(t *testing.T) {
		a := allApp(t, autoFake())
		if u := a.Snapshot().Update; u.ConfirmText != "" {
			t.Errorf("text = %q", u.ConfirmText)
		}
	})
}

// The line under the lead says the companion restarts only when the companion
// is what is offered or what is running.
func TestUpdateRestartNoteFollowsTheCompanionRow(t *testing.T) {
	const later, now = "The companion restarts when it is updated.", "The companion restarts when this is done."
	t.Run("companion offered", func(t *testing.T) {
		a := allApp(t, autoFake())
		if got := a.Snapshot().Update.RestartNote; got != later {
			t.Errorf("note = %q", got)
		}
	})
	t.Run("companion offered while an addon job runs", func(t *testing.T) {
		a := allApp(t, autoFake())
		a.mu.Lock()
		a.addonJob = partJob{state: jobDownloading}
		a.mu.Unlock()
		if got := a.Snapshot().Update.RestartNote; got != later {
			t.Errorf("note = %q", got)
		}
	})
	t.Run("companion running", func(t *testing.T) {
		a := allApp(t, autoFake())
		a.mu.Lock()
		a.upd.state = updInstalling
		a.mu.Unlock()
		if got := a.Snapshot().Update.RestartNote; got != now {
			t.Errorf("note = %q", got)
		}
	})
	t.Run("only an addon is behind", func(t *testing.T) {
		f := autoFake()
		f.latest.Version = "1.0.0"
		a := checkedApp(t, f, config.Config{}, nil)
		a.mu.Lock()
		a.addonJob = partJob{state: jobDownloading}
		a.mu.Unlock()
		if got := a.Snapshot().Update.RestartNote; got != "" {
			t.Errorf("note = %q", got)
		}
	})
}

func TestUpdatePageLinkIsGivenWheneverAReleaseIsKnown(t *testing.T) {
	f := newFake()
	f.latest.Version = "1.0.0" // nothing newer: the state is idle
	a := checkedApp(t, f, config.Config{}, nil)
	u := a.Snapshot().Update
	if u.State != "idle" || u.PageURL != "https://example.test/r" {
		t.Errorf("update = %+v", u)
	}
	f = newFake()
	f.latestErr = errors.New("offline")
	if u := checkedApp(t, f, config.Config{}, nil).Snapshot().Update; u.PageURL != "" {
		t.Errorf("a link without a release: %+v", u)
	}
}

// Each step of Update all runs under a context of its own, with its own
// deadline, so a slow download early in the run does not use up what a later
// step has. A step's context is over when the step is.
func TestUpdateAllGivesEachStepItsOwnDeadline(t *testing.T) {
	f := autoFake()
	a := allApp(t, f)
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if len(f.contexts) != 3 {
		t.Fatalf("contexts = %d, want one per step", len(f.contexts))
	}
	for i, ctx := range f.contexts {
		if _, ok := ctx.Deadline(); !ok {
			t.Errorf("step %d has no deadline", i)
		}
		if ctx.Err() == nil {
			t.Errorf("step %d: its context outlived the step", i)
		}
		for j := range i {
			if f.contexts[j] == ctx {
				t.Errorf("steps %d and %d share a context", j, i)
			}
		}
	}
}

// A Yes that arrives when nothing is left to update is refused, and the open
// question closes with it.
func TestUpdateAllQuestionClosesWhenNothingIsLeftToUpdate(t *testing.T) {
	f := autoFake()
	a := allApp(t, f)
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Linked}
	f.mu.Unlock()
	if err := a.Do("updateAll", nil); err != nil {
		t.Fatal(err)
	}
	if u := a.Snapshot().Update; !u.NeedsConfirm || u.ConfirmFor != "all" {
		t.Fatalf("setup: update = %+v", u)
	}
	// Everything was brought up to date another way while the question was open.
	f.mu.Lock()
	f.addonState = addon.State{Installed: true, Version: "2.0.0"}
	f.fullState = addon.State{Installed: true, Version: "2.0.0"}
	f.mu.Unlock()
	a.mu.Lock()
	a.upd.state = updIdle
	a.mu.Unlock()
	a.refresh()
	err := a.Do("confirmUpdate", nil)
	if !errors.Is(err, errNothingToUpdate) {
		t.Fatalf("err = %v", err)
	}
	a.wait()
	if u := a.Snapshot().Update; u.NeedsConfirm || u.ConfirmFor != "" {
		t.Errorf("the question stayed open: %+v", u)
	}
	if got := f.order(); got != "" {
		t.Errorf("a dependency was called: %s", got)
	}
}

// Whichever step panics, no row is left showing work in progress.
func TestUpdateAllPanicLeavesNoRowWorking(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fake)
	}{
		{"addon", func(f *fake) { f.assetPanic = true }},
		{"companion", func(f *fake) { f.fetchPanic = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := autoFake()
			a := allApp(t, f)
			tc.set(f)
			if err := a.Do("updateAll", nil); err != nil {
				t.Fatal(err)
			}
			a.wait()
			s := a.Snapshot()
			for _, row := range []PartView{s.Parts.Companion, s.Parts.Addon, s.Parts.Full} {
				if row.Job == "downloading" || row.Job == "installing" {
					t.Errorf("row %s still working: %+v", row.ID, row)
				}
			}
			if s.Update.State == "downloading" || s.Update.State == "installing" {
				t.Errorf("update state = %s", s.Update.State)
			}
		})
	}
}
