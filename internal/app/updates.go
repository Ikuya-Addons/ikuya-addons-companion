package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wowify/wowify/companion/internal/brand"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/engine"
	"github.com/wowify/wowify/companion/internal/update"
)

const (
	checkEvery = 24 * time.Hour
	retryAfter = time.Hour
)

// begin runs fn on a goroutine as the one long job. pre runs under the lock
// once the job is known to be allowed; an error from it refuses the job.
func (a *App) begin(pre func() error, fn func(ctx context.Context)) error {
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return errors.New(errAlreadyBusy)
	}
	if pre != nil {
		if err := pre(); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	a.busy = true
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), workDeadline)
		defer cancel()
		defer func() {
			r := recover()
			var now time.Time
			if r != nil {
				a.d.Log("background work stopped: %v", r)
				now = a.d.Now()
			}
			a.mu.Lock()
			if r != nil {
				a.stoppedLocked(now)
			}
			a.busy = false
			a.mu.Unlock()
		}()
		fn(ctx)
	}()
	return nil
}

// stoppedLocked puts the update state right after a job panicked: a lookup
// ends as idle (or available when a newer release is known), a download as
// failed, and the next check waits an hour. A job of an addon fails only its
// own row.
func (a *App) stoppedLocked(now time.Time) {
	text := "Something went wrong."
	for _, p := range []part{partAddon, partFull} {
		if j := a.jobLocked(p); j.state == jobDownloading || j.state == jobInstalling {
			a.failPartLocked(p, text)
			if j.removing {
				j.failedFor = "" // a removal is not an update that failed
			}
			return
		}
	}
	// The next release check is only put back when the check or the companion's
	// own job was what stopped.
	a.nextCheck = now.Add(retryAfter)
	switch a.upd.state {
	case updChecking:
		a.upd.state = updIdle
		if a.upd.rel != nil && a.upd.rel.Newer(a.d.Version) {
			a.upd.state = updAvailable
		}
	case updDownloading, updInstalling:
		a.upd.state = updFailed
		a.setToastLocked(Toast{Text: text}, "", true)
	default:
		a.setToastLocked(Toast{Text: text}, "", true)
	}
	a.clearConfirmLocked()
	a.upd.err = text
}

// spawn runs fn on a tracked goroutine that is not a long job.
func (a *App) spawn(fn func()) {
	a.wg.Go(func() {
		fn()
	})
}

// Tick is cheap and never blocks: it only starts goroutines. The caller runs
// it about once a second.
func (a *App) Tick() {
	st := a.d.Status()
	cfg := a.d.Store.Get()
	now := a.d.Now()
	linked := st.Phase == engine.Linked
	directState := a.directLinkState(cfg)

	a.mu.Lock()
	every := refreshIdle
	if a.d.WindowOpen() {
		every = refreshOpen
	}
	doRefresh := !a.refreshing && (now.Sub(a.refreshedAt) >= every || a.cli.forceRead && cfg.SpicetifyOn())
	if doRefresh {
		a.refreshing = true
	}
	doSetup := linked && !cfg.SetupDone && !a.savingSetup
	if doSetup {
		a.savingSetup = true
	}
	a.reloadHintsLocked(st)
	if linked {
		a.installHint = ""
	} else if !directAttached(directState) {
		// The question only makes sense while something would be closed.
		a.clearConfirmLocked()
	}
	doCheck := !a.busy && !now.Before(a.nextCheck)
	due := a.autoPartLocked(cfg, st)
	doAuto := due == partCompanion
	doDirect, waitPlaying := a.directTickLocked(now, cfg, directState)
	// Installing closes Spotify, so the companion's automatic update waits until
	// nothing is playing. The answer may take a moment, so a worker asks. The
	// addons do not touch Spotify and do not wait.
	askPlaying := doAuto && waitPlaying && !a.autoPlayCheck
	if doAuto && waitPlaying {
		doAuto = false
		if askPlaying {
			a.autoPlayCheck = true
		}
	}
	a.mu.Unlock()

	if doDirect {
		a.directJob(a.checkDirect)
	}
	if askPlaying {
		a.spawn(func() {
			defer func() {
				a.mu.Lock()
				a.autoPlayCheck = false
				a.mu.Unlock()
			}()
			if !a.d.Playing() && a.d.Status().Phase == engine.Asleep {
				_ = a.beginUpdate(false)
			}
		})
	}

	if doRefresh {
		a.spawn(func() {
			defer func() {
				a.mu.Lock()
				a.refreshing = false
				a.mu.Unlock()
			}()
			a.refresh()
		})
	}
	if doSetup {
		a.spawn(func() {
			// Fails quietly: the next tick tries again.
			_, _ = a.d.Store.Update(func(c *config.Config) { c.SetupDone = true })
			a.mu.Lock()
			a.savingSetup = false
			a.mu.Unlock()
		})
	}
	switch {
	case due == partAddon || due == partFull:
		_ = a.beginPart(due, false)
	case doAuto:
		_ = a.beginUpdate(false)
	case doCheck:
		_ = a.startCheck(false)
	}
	a.cliTick(cfg, now)
}

// reloadHintsLocked ends the rows' notes about the game and the new files. "Type
// /reload in game" ends once the game has loaded its UI again since the install,
// whether by a /reload or by starting; a link that was only lost and found again
// is the same load. "Restart the game" ends once the game was seen not running
// and has linked again. Any other note stays. a.mu is held.
func (a *App) reloadHintsLocked(st engine.Status) {
	gone := st.Phase == engine.Asleep
	linked := st.Phase == engine.Linked
	for _, p := range []part{partAddon, partFull} {
		j := a.jobLocked(p)
		if gone {
			j.goneSeen = true
		}
		switch {
		case j.hint == hintReload && linked && st.Loads > j.loads:
			j.hint = ""
		case j.hint == hintRestart && linked && j.goneSeen:
			j.hint = ""
		}
	}
}

// autoPartLocked is the part whose automatic update is due now, or "" when none
// is. Only the first in runOrder is named: the next one waits for a later tick.
// A part is due when its own switch is on, no job runs, the game is closed and
// its row offers an action that is not greyed. A part whose job failed for the
// cached release is not due again until another release is cached or the player
// clicks its button. The Full Player is only ever updated, never installed.
// a.mu is held.
func (a *App) autoPartLocked(cfg config.Config, st engine.Status) part {
	if a.busy {
		return ""
	}
	for _, p := range runOrder {
		switch p {
		case partCompanion:
			if cfg.AutoUpdate && a.upd.state == updAvailable && st.Phase == engine.Asleep {
				return p
			}
		case partAddon, partFull:
			if a.addonDueLocked(p, cfg, st) {
				return p
			}
		}
	}
	return ""
}

// addonDueLocked reports whether an addon part's automatic update is due. a.mu
// is held.
func (a *App) addonDueLocked(p part, cfg config.Config, st engine.Status) bool {
	on := cfg.AutoUpdateAddon
	if p == partFull {
		on = cfg.AutoUpdateFullPlayer && a.fullSt.Installed
	}
	rel := a.addonRelLocked()
	if !on || rel == nil || st.Phase != engine.Asleep || a.jobLocked(p).failedFor == rel.Version {
		return false
	}
	plan := a.planLocked(p)
	return plan.action != "" && plan.disabled == ""
}

// trim says a download is over, so its memory can be returned to the system.
func (a *App) trim() {
	if a.d.Trim != nil {
		a.d.Trim()
	}
}

func (a *App) startCheck(manual bool) error {
	return a.begin(func() error {
		// A known newer release stays visible while the check runs.
		if a.upd.rel == nil || !a.upd.rel.Newer(a.d.Version) {
			a.upd.state = updChecking
		}
		a.upd.err = ""
		return nil
	}, func(ctx context.Context) { a.runCheck(ctx, manual) })
}

func (a *App) runCheck(ctx context.Context, manual bool) {
	rel, err := a.d.Latest(ctx)
	// The addons' own release is asked right after, and one failing does not
	// hide the other. In the same place there is no second request.
	arel, aerr := a.lookupAddonRelease(ctx)
	now := a.d.Now()
	open := a.d.WindowOpen()

	var notifyVersion string
	told := a.d.Store.Get().NotifiedVersion
	a.mu.Lock()
	a.nextCheck = now.Add(checkEvery)
	a.setAddonReleaseLocked(arel, aerr)
	if aerr != nil && !errors.Is(aerr, update.ErrSameSource) && !errors.Is(aerr, update.ErrNoRelease) {
		a.nextCheck = now.Add(retryAfter)
	}
	switch {
	case errors.Is(err, update.ErrNotConfigured):
		a.upd.state, a.upd.rel, a.upd.err = updUnconfigured, nil, ""
	case errors.Is(err, update.ErrNoRelease):
		a.upd.state, a.upd.rel, a.upd.err = updIdle, nil, ""
	case err != nil:
		a.nextCheck = now.Add(retryAfter)
		a.upd.state = updIdle
		if a.upd.rel != nil && a.upd.rel.Newer(a.d.Version) {
			a.upd.state = updAvailable
		}
		a.clearConfirmLocked()
		a.upd.err = errText(err)
		if manual {
			a.setToastLocked(Toast{Text: a.upd.err}, "", true)
		}
	default:
		a.upd.rel = &rel
		a.clearConfirmLocked()
		if !rel.Newer(a.d.Version) {
			a.upd.state = updIdle
			break
		}
		a.upd.state = updAvailable
		switch {
		case open:
			if rel.Version != a.dismissed {
				a.setToastLocked(Toast{
					Text:   fmt.Sprintf("%s %s is ready to install", brand.Name, rel.Version),
					Action: "showPage:updates",
					Label:  "See what changed",
				}, rel.Version, a.toast != nil && a.toast.Action == "") // a toast without an action is only a passing message
			}
		case a.notified != rel.Version && told != rel.Version:
			a.notified = rel.Version
			notifyVersion = rel.Version
		}
	}
	a.mu.Unlock()
	a.cliCheckLatest(false) // the release check of Spicetify rides on this one
	if notifyVersion != "" {
		a.notify(fmt.Sprintf("%s %s is available", brand.Name, notifyVersion), "Open "+brand.Name+" to update.", pageUpdates)
		// Fails quietly: the worst case is one more notification next start.
		_, _ = a.d.Store.Update(func(c *config.Config) { c.NotifiedVersion = notifyVersion })
	}
}

// setToastLocked shows t. Without force an existing toast stays.
func (a *App) setToastLocked(t Toast, version string, force bool) {
	if a.toast != nil && !force {
		return
	}
	a.toast = &t
	a.toastVersion = version
}

func (a *App) startUpdate(confirmed bool) error {
	st := a.d.Status()
	closesSpotify := a.closesSpotify(a.d.Store.Get())
	a.mu.Lock()
	if !a.canUpdateLocked(true) {
		a.mu.Unlock()
		return errors.New("There is no update to install")
	}
	if !confirmed && (st.Phase == engine.Linked || closesSpotify) {
		a.upd.needsConfirm, a.upd.confirmAll = true, false
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	return a.beginUpdate(true)
}

// canUpdateLocked reports whether a release is cached and in a state to
// install. After a failure only a user's request may try again (retry).
func (a *App) canUpdateLocked(retry bool) bool {
	if a.upd.rel == nil {
		return false
	}
	switch a.upd.state {
	case updAvailable:
		return true
	case updFailed, updNotWritable:
		return retry
	}
	return false
}

func (a *App) beginUpdate(retry bool) error {
	return a.begin(func() error {
		return a.markCompanionStartLocked(retry)
	}, func(ctx context.Context) { a.runCompanion(ctx) })
}

// markCompanionStartLocked refuses the companion's update when it is not due,
// and otherwise shows its row as downloading. a.mu is held.
func (a *App) markCompanionStartLocked(retry bool) error {
	if !a.canUpdateLocked(retry) {
		return errors.New("There is no update to install")
	}
	// Installing Spicetify, updating it and applying it all run for minutes and
	// change the Spotify app; the companion does not replace itself meanwhile.
	if a.cli.job {
		return errors.New(msgCLIBusy)
	}
	a.upd.state = updDownloading
	a.upd.done, a.upd.total, a.upd.err = 0, 0, ""
	a.clearConfirmLocked()
	return nil
}

// clearConfirmLocked withdraws the open question, whichever update it was for.
// a.mu is held.
func (a *App) clearConfirmLocked() {
	a.upd.needsConfirm, a.upd.confirmAll = false, false
}

func (a *App) failUpdate(state UpdateState, err error, cleanup func()) {
	cleanup()
	text := errText(err)
	a.mu.Lock()
	a.upd.state, a.upd.err = state, text
	a.setToastLocked(Toast{Text: text}, "", true)
	a.mu.Unlock()
	a.d.Log("update failed: %v", err)
}

// runCompanion replaces the companion's own program and quits. It reports
// whether the swap worked, which means the process is about to end. Neither
// addon is downloaded or installed: each has its own job.
func (a *App) runCompanion(ctx context.Context) bool {
	a.mu.Lock()
	if a.upd.rel == nil {
		a.mu.Unlock()
		a.failUpdate(updFailed, errors.New("no release is known"), func() {})
		return false
	}
	rel := *a.upd.rel
	a.mu.Unlock()
	rel.SkipAddon = true
	a.d.Log("update to %s started", rel.Version)

	cleanup := func() {}
	if err := a.d.Writable(); err != nil {
		state := updFailed
		if errors.Is(err, update.ErrNotWritable) {
			state = updNotWritable
		}
		a.failUpdate(state, err, cleanup)
		return false
	}
	dir, err := a.d.TempDir()
	if err != nil {
		a.failUpdate(updFailed, err, cleanup)
		return false
	}
	cleanup = func() { _ = a.d.RemoveAll(dir) }
	defer func() {
		if r := recover(); r != nil {
			cleanup()
			panic(r) // begin records it
		}
	}()

	exe, _, err := a.d.Fetch(ctx, rel, dir, a.progress)
	a.trim()
	if err != nil {
		a.failUpdate(updFailed, err, cleanup)
		return false
	}
	a.mu.Lock()
	a.upd.state = updInstalling
	a.mu.Unlock()
	// The new process tells the player what to do next.
	if err := a.d.Swap(exe, []string{"-updated"}); err != nil {
		a.failUpdate(updFailed, err, cleanup)
		return false
	}
	a.d.Log("update to %s installed", rel.Version)
	cleanup() // Swap moved the new program out of the folder
	a.d.Quit()
	return true
}

// progress records download progress; done never exceeds a known total.
func (a *App) progress(done, total int64) {
	if total > 0 && done > total {
		done = total
	}
	a.mu.Lock()
	a.upd.done, a.upd.total = done, total
	a.mu.Unlock()
}
