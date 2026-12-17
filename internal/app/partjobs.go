package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/update"
)

// The three parts are updated by three separate jobs. Each runs behind the one
// busy gate, touches only its own part and leaves its outcome on its own row.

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
	case partAddon, partFull:
		return a.beginPart(p, true)
	}
	return fmt.Errorf("unknown part %q", p)
}

// beginPart starts the job of an addon part when its row offers one. user says
// the player asked: only then does an earlier failure stop counting.
func (a *App) beginPart(p part, user bool) error {
	if p != partAddon && p != partFull {
		return fmt.Errorf("unknown part %q", p)
	}
	return a.begin(func() error {
		return a.markPartStartLocked(p, user)
	}, func(ctx context.Context) {
		if p == partAddon {
			a.runAddon(ctx)
		} else {
			a.runFull(ctx)
		}
	})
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
	if p == partAddon {
		a.installHint = ""
	}
	return nil
}

// removeFullPlayer takes the Full Player away. The row shows the work as
// installing: it has no state of its own for removing. A click on Remove ends
// whatever an earlier failed install held back.
func (a *App) removeFullPlayer() error {
	return a.begin(func() error {
		a.fullJob = partJob{state: jobInstalling, removing: true}
		return nil
	}, func(context.Context) { a.disableFullPlayer() })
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
	if p == partAddon && sentence == hintNoUpdates {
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

// failRemoval records a Full Player removal that did not work. It is not a
// failed update, so it holds nothing back for the release.
func (a *App) failRemoval(sentence string, err error) {
	a.mu.Lock()
	a.failPartLocked(partFull, sentence)
	a.fullJob.failedFor = ""
	a.mu.Unlock()
	a.d.Log("full player removal failed: %v", err)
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
	if rel := a.addonRelLocked(); rel != nil && a.planLocked(p).action != "" {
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
	if p == partAddon && hint != "" {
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

// installHints are the plain-words reasons an addon install failed, one per
// kind of failure. A part with no notOurs sentence reports that failure as any
// other.
type installHints struct {
	dev, notOurs, staging, badArchive, failed string
}

// forError is the sentence for the failure err.
func (h installHints) forError(err error) string {
	switch {
	case errors.Is(err, addon.ErrDevInstall):
		return h.dev
	case errors.Is(err, addon.ErrNotOurs) && h.notOurs != "":
		return h.notOurs
	case errors.Is(err, addon.ErrStagingInTheWay):
		return h.staging
	case errors.Is(err, addon.ErrBadArchive):
		return h.badArchive
	}
	return h.failed
}

var (
	addonHints = installHints{dev: hintDev, staging: hintAddonStaging, badArchive: hintAddonBadArchive, failed: hintAddonFailed}
	fullHints  = installHints{dev: hintFullDev, notOurs: hintFullNotOurs, staging: hintFullStaging, badArchive: hintFullBadArchive, failed: hintFullFailed}
)

// downloadAndInstall is the part of an addon job both addons share: a temporary
// folder, the download of the archive called name, and then install, which puts
// the files in place and records the outcome on the row. fetchHint and tmpHint
// are what the row says when the download or the folder fails. It reports
// whether the install worked.
func (a *App) downloadAndInstall(ctx context.Context, p part, rel update.Release, name, fetchHint, tmpHint string, install func(zip string) bool) bool {
	tmp, err := a.d.TempDir()
	if err != nil {
		a.failPart(p, tmpHint, err)
		return false
	}
	defer func() { _ = a.d.RemoveAll(tmp) }()
	zip, err := a.d.FetchAsset(ctx, rel, name, tmp, a.partProgress(p))
	a.trim()
	if err != nil {
		a.failPart(p, fetchHint, err)
		return false
	}
	a.setJobState(p, jobInstalling)
	return install(zip)
}

// installAddon installs the archive into dir and records the outcome on the
// addon's row. It reports whether the install worked.
func (a *App) installAddon(dir, zip string) bool {
	res, err := a.d.Install(zip, dir)
	if err != nil {
		a.failPart(partAddon, addonHints.forError(err), err)
		return false
	}
	a.d.Log("addon %s installed", res.Version)
	a.refresh()
	a.finishInstall(partAddon, reloadHint(res.NewFiles))
	return true
}

// runAddon downloads the WoWify addon archive of the release and installs it.
// It reports whether the install worked.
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
	dir, dev := a.addonDir, a.ast.Dev
	wanted := a.planLocked(partAddon).action != ""
	a.mu.Unlock()
	switch {
	case dir == "":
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
	return a.downloadAndInstall(ctx, partAddon, rel, name, hintAddonFetch, hintAddonFailed, func(zip string) bool {
		return a.installAddon(dir, zip)
	})
}

// woWifyBehind is the reason the Full Player may not be installed against the
// WoWify addon that is in place, or "" when the two match. The Full Player runs
// against the addon of its own release, so any other version blocks it, and the
// sentence points at the side that has to move.
func woWifyBehind(wow addon.State, releaseAddon string) string {
	if releaseAddon == "" || (wow.Installed && wow.Version == releaseAddon) {
		return ""
	}
	if wow.Installed {
		if cmp, ok := addon.Compare(wow.Version, releaseAddon); ok && cmp > 0 {
			return hintWoWifyNewer
		}
	}
	return hintWoWifyFirst
}

// runFull downloads the Full Player archive of the release and installs it,
// but only against the WoWify addon of that same release. It reports whether
// the install worked.
func (a *App) runFull(ctx context.Context) bool {
	a.d.Log("full player update started")
	rel, err := a.releaseFor(ctx)
	if err != nil {
		a.failLookup(partFull, err)
		return false
	}
	a.refreshWith(false)
	a.mu.Lock()
	fdir, fst, wow := a.fullDir, a.fullSt, a.ast
	a.mu.Unlock()
	switch {
	case fdir == "":
		a.failPart(partFull, hintChooseGame, errors.New("no game folder"))
		return false
	case wow.Dev || fst.Dev:
		a.failPart(partFull, hintFullDev, errors.New("a development install is in place"))
		return false
	}
	if reason := woWifyBehind(wow, rel.AddonVersion); reason != "" {
		a.failPart(partFull, reason, errors.New("the WoWify addon does not match the release"))
		return false
	}
	name, _, has := rel.FullPlayerAsset()
	if !has {
		a.failPart(partFull, hintFullNoAsset, errors.New("the release has no Full Player archive"))
		return false
	}
	return a.downloadAndInstall(ctx, partFull, rel, name, hintFullFetch, hintFullFailed, func(zip string) bool {
		return a.installFull(fdir, zip)
	})
}

// saveFullPlayer records in the settings file whether the Full Player was
// installed or removed. The folder, not this value, decides what the row shows,
// so a failed save is only logged.
func (a *App) saveFullPlayer(on bool) {
	if _, err := a.d.Store.Update(func(c *config.Config) { c.FullPlayer = on }); err != nil {
		a.d.Log("full player setting not saved: %v", err)
	}
}
