package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wowify/wowify/companion/internal/addon"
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
// failed, and the next check waits an hour.
func (a *App) stoppedLocked(now time.Time) {
	a.nextCheck = now.Add(retryAfter)
	text := "Something went wrong."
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
	a.upd.needsConfirm = false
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
	if linked {
		a.installHint = ""
	} else if !directAttached(directState) {
		// The question only makes sense while something would be closed.
		a.upd.needsConfirm = false
	}
	doCheck := !a.busy && !now.Before(a.nextCheck)
	doAuto := cfg.AutoUpdate && !a.busy && a.upd.state == updAvailable && st.Phase == engine.Asleep
	doDirect, waitPlaying := a.directTickLocked(now, cfg, directState)
	// Installing closes Spotify, so the automatic update waits until nothing is
	// playing. The answer may take a moment, so a worker asks.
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
	case doAuto:
		_ = a.beginUpdate(false)
	case doCheck:
		_ = a.startCheck(false)
	}
	a.cliTick(cfg, now)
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
	now := a.d.Now()
	open := a.d.WindowOpen()

	var notifyVersion string
	told := a.d.Store.Get().NotifiedVersion
	a.mu.Lock()
	a.nextCheck = now.Add(checkEvery)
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
		a.upd.needsConfirm = false
		a.upd.err = errText(err)
		if manual {
			a.setToastLocked(Toast{Text: a.upd.err}, "", true)
		}
	default:
		a.upd.rel = &rel
		a.upd.needsConfirm = false
		if !rel.Newer(a.d.Version) {
			a.upd.state = updIdle
			break
		}
		a.upd.state = updAvailable
		switch {
		case open:
			if rel.Version != a.dismissed {
				a.setToastLocked(Toast{
					Text:   fmt.Sprintf("WoWify %s is ready to install", rel.Version),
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
		a.notify(fmt.Sprintf("WoWify %s is available", notifyVersion), "Open WoWify to update.", pageUpdates)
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
		return errors.New("there is no update to install")
	}
	if !confirmed && (st.Phase == engine.Linked || closesSpotify) {
		a.upd.needsConfirm = true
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
		if !a.canUpdateLocked(retry) {
			return errors.New("there is no update to install")
		}
		// Installing Spicetify, updating it and applying it all run for minutes and
		// change the Spotify app; the companion does not replace itself meanwhile.
		if a.cli.job {
			return errors.New(msgCLIBusy)
		}
		a.upd.state = updDownloading
		a.upd.done, a.upd.total, a.upd.err = 0, 0, ""
		a.upd.needsConfirm = false
		return nil
	}, a.runUpdate)
}

func (a *App) failUpdate(state UpdateState, err error, suffix string, cleanup func()) {
	cleanup()
	text := errText(err) + suffix
	a.mu.Lock()
	a.upd.state, a.upd.err = state, text
	a.setToastLocked(Toast{Text: text}, "", true)
	a.mu.Unlock()
	a.d.Log("update failed: %v", err)
}

func (a *App) runUpdate(ctx context.Context) {
	a.mu.Lock()
	rel := *a.upd.rel
	skipAddon := a.ast.Dev || a.addonDir == ""
	addonDir := a.addonDir
	// A companion-only release ships the addons the player already has: no
	// download, no install and no restart hint for them.
	addonCurrent := rel.AddonVersion != "" && a.ast.Installed && a.ast.Version == rel.AddonVersion
	fullCurrent := rel.AddonVersion != "" && a.fullSt.Installed && a.fullSt.Version == rel.AddonVersion
	rel.SkipAddon = skipAddon || addonCurrent
	a.mu.Unlock()
	a.d.Log("update to %s started", rel.Version)

	cleanup := func() {}
	if err := a.d.Writable(); err != nil {
		state := updFailed
		if errors.Is(err, update.ErrNotWritable) {
			state = updNotWritable
		}
		a.failUpdate(state, err, "", cleanup)
		return
	}
	dir, err := a.d.TempDir()
	if err != nil {
		a.failUpdate(updFailed, err, "", cleanup)
		return
	}
	cleanup = func() { _ = a.d.RemoveAll(dir) }
	defer func() {
		if r := recover(); r != nil {
			cleanup()
			panic(r) // begin records it
		}
	}()

	exe, zip, err := a.d.Fetch(ctx, rel, dir, a.progress)
	a.trim()
	if err != nil {
		a.failUpdate(updFailed, err, "", cleanup)
		return
	}
	// The optional Full Player is fetched too, and a failure there never holds
	// the companion's own update back.
	fullZip := ""
	if !skipAddon && !fullCurrent {
		fullZip = a.fetchFull(ctx, rel, dir)
	}
	a.mu.Lock()
	a.upd.state = updInstalling
	a.mu.Unlock()
	installed, newFiles := false, false
	if !skipAddon && addonCurrent && fullZip != "" {
		newFiles = a.installFullIfFetched(fullZip)
	}
	if !skipAddon && !addonCurrent {
		res, err := a.d.Install(zip, addonDir)
		if err != nil && !errors.Is(err, addon.ErrDevInstall) {
			a.failUpdate(updFailed, err, "", cleanup)
			return
		}
		installed = err == nil
		newFiles = installed && res.NewFiles
		if installed && a.installFullIfFetched(fullZip) {
			newFiles = true
		}
	}
	// The new process tells the user what to do next.
	args := []string{"-updated"}
	if installed {
		args = append(args, "-addon-updated")
	}
	if newFiles {
		args = append(args, "-restart-game")
	}
	if err := a.d.Swap(exe, args); err != nil {
		suffix := ""
		if installed {
			a.refresh()
			suffix = " The addon was already updated."
		}
		a.failUpdate(updFailed, err, suffix, cleanup)
		return
	}
	a.d.Log("update to %s installed", rel.Version)
	cleanup() // Swap moved the new program out of the folder
	a.d.Quit()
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

func (a *App) installAddon() error {
	a.mu.Lock()
	dir, dev := a.addonDir, a.ast.Dev
	a.mu.Unlock()
	if dir == "" {
		return errors.New(hintChooseGame)
	}
	if dev {
		return errors.New(hintDev)
	}
	return a.begin(func() error {
		a.installHint = ""
		return nil
	}, a.runInstallAddon)
}

func (a *App) runInstallAddon(ctx context.Context) {
	fail := func(err error) {
		a.mu.Lock()
		a.setToastLocked(Toast{Text: errText(err)}, "", true)
		a.mu.Unlock()
		a.d.Log("addon install failed: %v", err)
	}

	a.mu.Lock()
	var rel update.Release
	have := a.upd.rel != nil
	if have {
		rel = *a.upd.rel
	}
	dir := a.addonDir
	a.mu.Unlock()

	if !have {
		var err error
		rel, err = a.d.Latest(ctx)
		if errors.Is(err, update.ErrNotConfigured) {
			a.mu.Lock()
			a.upd.state = updUnconfigured
			a.installHint = hintNoUpdates
			a.setToastLocked(Toast{Text: hintNoUpdates}, "", true)
			a.mu.Unlock()
			return
		}
		if err != nil {
			fail(err)
			return
		}
		a.mu.Lock()
		a.upd.rel = &rel
		a.mu.Unlock()
	}

	tmp, err := a.d.TempDir()
	if err != nil {
		fail(err)
		return
	}
	defer func() { _ = a.d.RemoveAll(tmp) }()
	_, zip, err := a.d.Fetch(ctx, rel, tmp, func(int64, int64) {})
	a.trim()
	if err != nil {
		fail(err)
		return
	}
	res, err := a.d.Install(zip, dir)
	if err != nil {
		fail(err)
		return
	}
	a.d.Log("addon %s installed", res.Version)
	// The Full Player rides along when it is on; its failure is its own.
	fullNew := a.installFullIfFetched(a.fetchFull(ctx, rel, tmp))
	a.refresh()
	hint := hintReload
	if res.NewFiles || fullNew {
		hint = hintRestart
	}
	a.mu.Lock()
	a.installHint = hint
	a.setToastLocked(Toast{Text: hint}, "", true)
	a.mu.Unlock()
}
