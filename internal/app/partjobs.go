package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

// The companion and the addon are updated by two separate jobs. Each runs behind
// the one busy gate, touches only its own part and leaves its outcome on its own
// row. The addon's job installs the WoWify addon and the Full Player together.

// Sentences a failed addon job shows: plain words, never a path. The error with
// the detail goes to the log.
const (
	hintLookupFailed    = "The newest release could not be looked up. Try again later."
	hintAddonFetch      = "The addon could not be downloaded. See the log for the reason."
	hintAddonFailed     = "The addon could not be installed. See the log for the reason."
	hintAddonStaging    = "A leftover folder next to the addon is in the way. Delete it, then try again."
	hintAddonBadArchive = "The addon download was not in the expected form."
	hintNothingToDo     = "There is nothing to install"
)

// errNoUpdates is what releaseFor returns in a build that has no release source.
var errNoUpdates = errors.New(hintNoUpdates)

// startPart is a player's click on a part's button. The companion asks its own
// question first when going on would close something.
func (a *App) startPart(p part, confirmed bool) error {
	switch p {
	case partCompanion:
		return a.startUpdate(confirmed)
	case partAddon:
		return a.beginPart(p, true)
	}
	return fmt.Errorf("unknown part %q", p)
}

// beginPart starts the addon's job when its row offers one. user says the
// player asked: only then does an earlier failure stop counting.
func (a *App) beginPart(p part, user bool) error {
	if p != partAddon {
		return fmt.Errorf("unknown part %q", p)
	}
	return a.begin(func() error {
		return a.markPartStartLocked(p, user)
	}, func(ctx context.Context) { a.runAddon(ctx) })
}

// partAllowedLocked is the reason an addon part's job may not start now, as a
// sentence, or nil when its row offers an action that is not greyed. a.mu is
// held.
func (a *App) partAllowedLocked(p part) error {
	plan := a.planLocked(p)
	switch {
	case plan.disabled != "":
		return errors.New(plan.disabled)
	case plan.action == "" && plan.note != "":
		return errors.New(plan.note)
	case plan.action == "":
		return errors.New(hintNothingToDo)
	}
	return nil
}

// markPartStartLocked refuses an addon part's job that is not allowed, and
// otherwise shows its row as downloading. user says the player asked: only then
// does an earlier failure stop counting. a.mu is held.
func (a *App) markPartStartLocked(p part, user bool) error {
	if err := a.partAllowedLocked(p); err != nil {
		return err
	}
	j := a.jobLocked(p)
	failedFor := j.failedFor
	if user {
		failedFor = ""
	}
	*j = partJob{state: jobDownloading, failedFor: failedFor}
	a.installHint = ""
	return nil
}

// lookupAddonRelease asks for the release that carries the addons. It answers
// update.ErrSameSource, without any request, when that is the companion's own.
func (a *App) lookupAddonRelease(ctx context.Context) (update.Release, error) {
	if a.d.LatestAddon == nil {
		return update.Release{}, update.ErrSameSource
	}
	return a.d.LatestAddon(ctx)
}

// setAddonReleaseLocked records the outcome of lookupAddonRelease. A lookup that
// failed keeps the release known before it; the row says it could not be looked
// up only when none is known. a.mu is held.
func (a *App) setAddonReleaseLocked(rel update.Release, err error) {
	switch {
	case errors.Is(err, update.ErrSameSource):
		a.upd.split, a.upd.addonRel, a.upd.addonErr = false, nil, false
	case err == nil:
		a.upd.split, a.upd.addonRel, a.upd.addonErr = true, &rel, false
	case errors.Is(err, update.ErrNoRelease) || errors.Is(err, update.ErrNotConfigured):
		a.upd.split, a.upd.addonRel, a.upd.addonErr = true, nil, false
	default:
		a.upd.split, a.upd.addonErr = true, true
	}
}

// releaseFor is the release the addon jobs work from: the cached one, or the
// newest one looked up now and then cached. It is the companion's own release
// when the addons are published with it.
func (a *App) releaseFor(ctx context.Context) (update.Release, error) {
	a.mu.Lock()
	if rel := a.addonRelLocked(); rel != nil {
		rel := *rel
		a.mu.Unlock()
		return rel, nil
	}
	a.mu.Unlock()
	if arel, aerr := a.lookupAddonRelease(ctx); !errors.Is(aerr, update.ErrSameSource) {
		a.mu.Lock()
		a.setAddonReleaseLocked(arel, aerr)
		a.mu.Unlock()
		if aerr != nil {
			return update.Release{}, fmt.Errorf("look up the newest release: %w", aerr)
		}
		return arel, nil
	}
	rel, err := a.d.Latest(ctx)
	if errors.Is(err, update.ErrNotConfigured) {
		a.mu.Lock()
		a.upd.state = updUnconfigured
		a.mu.Unlock()
		return update.Release{}, errNoUpdates
	}
	if err != nil {
		return update.Release{}, fmt.Errorf("look up the newest release: %w", err)
	}
	a.mu.Lock()
	a.upd.rel = &rel
	// The companion's own row works from the same release: it offers its update
	// now, not after the next check. The notification for a release is the
	// check's, which tells the player once per release.
	if a.upd.state == updIdle && rel.Newer(a.d.Version) {
		a.upd.state = updAvailable
	}
	a.mu.Unlock()
	return rel, nil
}

// failLookup fails a part whose release could not be found out.
func (a *App) failLookup(p part, err error) {
	sentence := hintLookupFailed
	if errors.Is(err, errNoUpdates) {
		sentence = hintNoUpdates
	}
	a.failPart(p, sentence, err)
	if sentence == hintNoUpdates {
		a.mu.Lock()
		a.installHint = sentence
		a.mu.Unlock()
	}
}

// failPartLocked marks a part's job failed. a.mu is held.
func (a *App) failPartLocked(p part, sentence string) {
	j := a.jobLocked(p)
	j.state, j.err, j.hint = jobFailed, sentence, ""
	if rel := a.addonRelLocked(); rel != nil {
		j.failedFor = rel.Version
	}
	a.setToastLocked(Toast{Text: sentence}, "", true)
}

// failPart records a failed job in plain words and logs the reason.
func (a *App) failPart(p part, sentence string, err error) {
	a.mu.Lock()
	a.failPartLocked(p, sentence)
	a.mu.Unlock()
	a.d.Log("%s update failed: %v", p, err)
}

// finishInstall records an install that worked. When the row still offers an
// action afterwards (the version read back is behind the release, or cannot be
// read), the part counts as failed for this release: Tick does not try again
// until a newer release or a click.
func (a *App) finishInstall(p part, hint string) {
	loads := a.d.Status().Loads
	a.mu.Lock()
	defer a.mu.Unlock()
	a.finishPartLocked(p, hint, loads)
	rel := a.addonRelLocked()
	if rel == nil {
		return
	}
	// WoWify is in place at the release's version but the Full Player is still out
	// of step: this release carries none, so the offer for it ends here.
	if a.ast.Installed && a.fullOutOfStepLocked() && a.fullWantedLocked(rel) {
		a.upd.noFullFor = rel.AddonVersion
	}
	if a.planLocked(p).action != "" {
		a.jobLocked(p).failedFor = rel.Version
	}
}

// finishPart records a job that worked: the row is idle again and carries hint.
func (a *App) finishPart(p part, hint string) {
	loads := a.d.Status().Loads
	a.mu.Lock()
	defer a.mu.Unlock()
	a.finishPartLocked(p, hint, loads)
}

// finishPartLocked is finishPart with a.mu held. loads is how many UI loads the
// game had had by then: a note about reloading ends when it has had another.
func (a *App) finishPartLocked(p part, hint string, loads int) {
	j := a.jobLocked(p)
	*j = partJob{hint: hint, loads: loads}
	if hint != "" {
		a.installHint = hint
		a.setToastLocked(Toast{Text: hint}, "", true)
	}
}

// setJobState moves a running job on to its next state.
func (a *App) setJobState(p part, s jobState) {
	a.mu.Lock()
	a.jobLocked(p).state = s
	a.mu.Unlock()
}

// partProgress records the download progress of a part's job.
func (a *App) partProgress(p part) update.Progress {
	return func(done, total int64) {
		if total > 0 && done > total {
			done = total
		}
		a.mu.Lock()
		j := a.jobLocked(p)
		j.done, j.total = done, total
		a.mu.Unlock()
	}
}

// reloadHint says what the player does next after files were put in place.
func reloadHint(newFiles bool) string {
	if newFiles {
		return hintRestart
	}
	return hintReload
}

// installFailure is the plain-words reason an addon install failed, one per kind
// of failure.
func installFailure(err error) string {
	switch {
	case errors.Is(err, addon.ErrDevInstall):
		return hintDev
	case errors.Is(err, addon.ErrStagingInTheWay):
		return hintAddonStaging
	case errors.Is(err, addon.ErrBadArchive):
		return hintAddonBadArchive
	}
	return hintAddonFailed
}

// downloadAddon downloads the archives called names, in order, into one
// temporary folder, which holds nothing after the job whichever way it ends.
// The archives of one release are checked against its signed checksums one by
// one; when any fails or is cancelled nothing is installed. install puts the
// files in place and records the outcome on the row, and the job reports
// whether it worked.
func (a *App) downloadAddon(ctx context.Context, rel update.Release, names []string, install func(zips []string) bool) bool {
	tmp, err := a.d.TempDir()
	if err != nil {
		a.failPart(partAddon, hintAddonFailed, err)
		return false
	}
	defer func() { _ = a.d.RemoveAll(tmp) }()
	zips := make([]string, 0, len(names))
	for _, name := range names {
		zip, err := a.d.FetchAsset(ctx, rel, name, tmp, a.partProgress(partAddon))
		if err != nil {
			a.trim()
			a.failPart(partAddon, hintAddonFetch, err)
			return false
		}
		zips = append(zips, zip)
	}
	a.trim()
	a.setJobState(partAddon, jobInstalling)
	return install(zips)
}

// installAddon installs the archives into the WoWify folder dir and the Full
// Player folder fdir, as one part, and records the outcome on the addon's row.
// It reports whether the install worked.
func (a *App) installAddon(dir, fdir string, zips []string) bool {
	res, err := a.d.Install(dir, fdir, zips...)
	if err != nil {
		a.failPart(partAddon, installFailure(err), err)
		return false
	}
	a.d.Log("addon %s installed", res.Version)
	a.refresh()
	hint := reloadHint(res.NewFiles)
	if res.FullPlayerSkipped {
		hint += ". " + hintFullSkipped
	}
	a.finishInstall(partAddon, hint)
	return true
}

// runAddon downloads the addon archive of the release and installs it with the
// Full Player. A release in the old shape carries the Full Player as an archive
// of its own, which is downloaded too and installed in the same step; a release
// with only the one archive installs WoWify (and what that archive holds) and
// leaves an installed Full Player as it is. It reports whether the install worked.
func (a *App) runAddon(ctx context.Context) bool {
	a.d.Log("addon update started")
	rel, err := a.releaseFor(ctx)
	if err != nil {
		a.failLookup(partAddon, err)
		return false
	}
	name, _, ok := rel.AddonAsset()
	if !ok {
		a.failPart(partAddon, hintNoAddonAsset, errors.New("the release has no addon archive"))
		return false
	}
	// The folder is read again here: what is remembered can be a minute old,
	// and something else may have changed the addon since.
	a.refreshWith(false)
	a.mu.Lock()
	dir, fdir, dev := a.addonDir, a.fullDir, a.ast.Dev
	wanted := a.planLocked(partAddon).action != ""
	a.mu.Unlock()
	switch {
	case dir == "" || fdir == "":
		a.failPart(partAddon, hintChooseGame, errors.New("no game folder"))
		return false
	case dev:
		a.failPart(partAddon, hintDev, errors.New("a development install is in place"))
		return false
	case !wanted:
		a.d.Log("addon update not needed: the installed addon is not behind the release")
		a.finishPart(partAddon, "")
		return true
	}
	names := []string{name}
	if full, _, ok := rel.FullPlayerAsset(); ok {
		names = append(names, full)
	}
	return a.downloadAddon(ctx, rel, names, func(zips []string) bool {
		return a.installAddon(dir, fdir, zips)
	})
}
