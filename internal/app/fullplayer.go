package app

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/update"
)

// The Full Player is the optional second addon, folder WoWify_FullPlayer. The
// player turns it on with one switch. Its folder is read whenever the build has
// the Full Player and a game folder is known, but while the switch is off
// nothing is downloaded, installed or removed.

const (
	hintFullDev          = "Development install. WoWify will not change the Full Player"
	hintFullNoAsset      = "This release has no Full Player yet"
	hintFullStale        = "This release has no Full Player. The one installed may be out of date"
	hintFullFetch        = "The Full Player could not be downloaded. See the log for the reason"
	hintFullFailed       = "The Full Player could not be installed. See the log for the reason"
	hintFullStaging      = "A leftover folder next to the Full Player is in the way. Delete it, then try again"
	hintFullBadArchive   = "The Full Player download was not in the expected form"
	hintFullWoWify       = "WoWify could not be updated, so the Full Player was not installed. See the log for the reason"
	hintFullLookup       = "The newest release could not be looked up. Try again later"
	hintFullRemoveFailed = "The Full Player folder could not be removed. Close the game, then turn the switch off again"
	hintFullSaveFailed   = "The choice could not be saved. Try again"
	// hintFullWoWifyUpdated leads the hint of a failed Full Player install that
	// followed a WoWify install which worked.
	hintFullWoWifyUpdated = "WoWify was updated. "
	hintFullNotOurs       = "The Full Player folder was not made by WoWify, so it was left alone"
	hintFullKeptDev       = "The Full Player is a development install, so it was left in place"
	hintFullUnavailable   = "The Full Player is not available in this build"
)

// Full Player states the page reads.
const (
	fullOff     = "off"
	fullMissing = "missing"
	fullOK      = "ok"
	fullDev     = "dev"
	fullBusy    = "busy"
	fullError   = "error"
)

// FullPlayerView is what the page shows about the Full Player. State is one of
// off, missing, ok, dev, busy or error; Hint is plain words, never an error
// text.
type FullPlayerView struct {
	State   string `json:"state"`
	Version string `json:"version"`
	Hint    string `json:"hint"`
}

// fullPlayerState is what the Full Player's jobs leave for the page. It is
// guarded by App.mu.
type fullPlayerState struct {
	running bool   // the switch's own job is running
	want    bool   // the value the running job was asked for
	failed  bool   // the last attempt failed; hint says why
	hint    string // the note beside the state
}

// fullAvailable reports whether the build wired every dependency of the Full
// Player.
func (a *App) fullAvailable() bool {
	d := &a.d
	return d.FullPlayerDir != nil && d.InspectFull != nil && d.InstallFull != nil &&
		d.RemoveFull != nil && d.FetchAsset != nil
}

// fullPlayerViewLocked is the Full Player part of a snapshot.
func (a *App) fullPlayerViewLocked(cfg config.Config) FullPlayerView {
	switch {
	case a.fp.running:
		return FullPlayerView{State: fullBusy}
	case a.fp.failed:
		return FullPlayerView{State: fullError, Hint: a.fp.hint}
	case !cfg.FullPlayer:
		return FullPlayerView{State: fullOff, Hint: a.fp.hint}
	case a.fullDir == "":
		return FullPlayerView{State: fullMissing, Hint: hintChooseGame}
	case a.ast.Dev || a.fullSt.Dev:
		return FullPlayerView{State: fullDev, Version: a.fullSt.Version, Hint: hintFullDev}
	case a.fullSt.Installed:
		return FullPlayerView{State: fullOK, Version: a.fullSt.Version, Hint: a.fp.hint}
	}
	return FullPlayerView{State: fullMissing, Hint: a.fp.hint}
}

// setFullPlayerNote records the hint beside the state; failed marks it an error.
func (a *App) setFullPlayerNote(hint string, failed bool) {
	a.mu.Lock()
	a.fp.hint, a.fp.failed = hint, failed
	a.mu.Unlock()
}

// failFull records a failed attempt in plain words and logs the reason.
func (a *App) failFull(hint, what string, err error) {
	a.setFullPlayerNote(hint, true)
	a.d.Log("full player %s failed: %v", what, err)
}

// fullInstallHint is the plain-words reason an install failed.
func fullInstallHint(err error) string {
	switch {
	case errors.Is(err, addon.ErrDevInstall):
		return hintFullDev
	case errors.Is(err, addon.ErrNotOurs):
		return hintFullNotOurs
	case errors.Is(err, addon.ErrStagingInTheWay):
		return hintFullStaging
	case errors.Is(err, addon.ErrBadArchive):
		return hintFullBadArchive
	}
	return hintFullFailed
}

// setFullPlayer is the switch. The job saves the setting itself, so a request
// that is refused because another job runs changes nothing. Meanwhile the
// snapshot shows the value that was asked for.
func (a *App) setFullPlayer(arg json.RawMessage) error {
	var on bool
	if err := json.Unmarshal(arg, &on); err != nil {
		return errors.New("setFullPlayer needs true or false")
	}
	if on && !a.fullAvailable() {
		return errors.New(hintFullUnavailable)
	}
	return a.begin(func() error {
		a.fp = fullPlayerState{running: true, want: on}
		return nil
	}, func(ctx context.Context) { a.runSetFullPlayer(ctx, on) })
}

func (a *App) runSetFullPlayer(ctx context.Context, on bool) {
	defer func() {
		a.mu.Lock()
		a.fp.running = false
		a.mu.Unlock()
	}()
	switch {
	case on:
		if !a.saveFullPlayer(true) {
			return
		}
		a.enableFullPlayer(ctx)
	case !a.fullAvailable():
		// Nothing to remove with: this build never installed one.
		if a.saveFullPlayer(false) {
			a.setFullPlayerNote(hintFullUnavailable, false)
			a.refreshWith(false)
		}
	default:
		a.disableFullPlayer()
	}
}

// saveFullPlayer stores the setting. A failed save is recorded in plain words.
func (a *App) saveFullPlayer(on bool) bool {
	if _, err := a.d.Store.Update(func(c *config.Config) { c.FullPlayer = on }); err != nil {
		a.failFull(hintFullSaveFailed, "setting", err)
		return false
	}
	return true
}

// disableFullPlayer removes the Full Player's folder, then saves the switch as
// off. A folder that could not be removed is still there, so the setting stays
// on and the hint says why. A development link or a folder that is not WoWify's
// own is left, and the hint says so.
func (a *App) disableFullPlayer() {
	defer a.refreshWith(false)
	a.mu.Lock()
	root, ok := a.root, a.rootOK
	a.mu.Unlock()
	if !ok {
		if a.saveFullPlayer(false) {
			a.setFullPlayerNote("", false)
		}
		return
	}
	dir, err := a.d.FullPlayerDir(root)
	if err != nil {
		a.failFull(hintFullRemoveFailed, "removal", err)
		return
	}
	existed := a.d.InspectFull(dir).Installed
	hint := ""
	switch err := a.d.RemoveFull(dir); {
	case err == nil:
		a.d.Log("full player removed")
		if existed {
			hint = hintReload
		}
	case errors.Is(err, addon.ErrDevInstall):
		hint = hintFullKeptDev
	case errors.Is(err, addon.ErrNotOurs):
		hint = hintFullNotOurs
	case errors.Is(err, addon.ErrStagingInTheWay):
		a.failFull(hintFullStaging, "removal", err)
		return
	default:
		a.failFull(hintFullRemoveFailed, "removal", err)
		return
	}
	if a.saveFullPlayer(false) {
		a.setFullPlayerNote(hint, false)
	}
}

// enableFullPlayer installs the Full Player, and WoWify first when its version
// differs from the release's. The companion's own program is not replaced.
func (a *App) enableFullPlayer(ctx context.Context) {
	a.refreshWith(false)
	a.mu.Lock()
	fdir, fst, wow, wdir := a.fullDir, a.fullSt, a.ast, a.addonDir
	rel, have := update.Release{}, a.upd.rel != nil
	if have {
		rel = *a.upd.rel
	}
	a.mu.Unlock()
	switch {
	case fdir == "" || wdir == "":
		a.setFullPlayerNote(hintChooseGame, false)
		return
	case wow.Dev || fst.Dev:
		a.setFullPlayerNote(hintFullDev, false)
		return
	}
	if !have {
		var err error
		if rel, err = a.d.Latest(ctx); err != nil {
			hint := hintFullLookup
			if errors.Is(err, update.ErrNotConfigured) {
				hint = hintNoUpdates
			}
			a.failFull(hint, "release lookup", err)
			return
		}
	}
	name, _, has := rel.FullPlayerAsset()
	if !has {
		a.setFullPlayerNote(hintFullNoAsset, true)
		return
	}
	tmp, err := a.d.TempDir()
	if err != nil {
		a.failFull(hintFullFailed, "download", err)
		return
	}
	defer func() { _ = a.d.RemoveAll(tmp) }()
	var prior *addon.InstallResult
	needWoWify := !wow.Installed || wow.Version != rel.AddonVersion
	var wzip string
	if needWoWify {
		if _, wzip, err = a.d.Fetch(ctx, rel, tmp, func(int64, int64) {}); err != nil {
			a.trim()
			a.failFull(hintFullFetch, "download", err)
			return
		}
	}
	fzip, err := a.d.FetchAsset(ctx, rel, name, tmp, func(int64, int64) {})
	a.trim()
	if err != nil {
		a.failFull(hintFullFetch, "download", err)
		return
	}
	if needWoWify {
		res, err := a.d.Install(wzip, wdir)
		if err != nil {
			hint := hintFullWoWify
			if errors.Is(err, addon.ErrDevInstall) {
				hint = hintFullDev
			}
			a.failFull(hint, "install of WoWify", err)
			return
		}
		a.d.Log("addon %s installed", res.Version)
		prior = &res
	}
	a.installFull(fdir, fzip, prior)
	a.refreshWith(false)
}

// fullTarget is the Full Player's folder when the update paths should look
// after it: the switch is on, the build has it, there is a game folder and no
// development link is in the way. Nothing is called when it is off.
func (a *App) fullTarget() (dir string, ok bool) {
	if !a.fullAvailable() || !a.d.Store.Get().FullPlayer {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fullDir == "" || a.ast.Dev || a.fullSt.Dev {
		return "", false
	}
	return a.fullDir, true
}

// fetchFull downloads the Full Player archive of rel into tmp for the update
// paths. It returns "" when there is nothing to install: the switch is off, a
// link is in the way, the release has no Full Player (not an error here) or the
// download failed (recorded, never fatal).
func (a *App) fetchFull(ctx context.Context, rel update.Release, tmp string) string {
	if _, ok := a.fullTarget(); !ok {
		return ""
	}
	name, _, has := rel.FullPlayerAsset()
	if !has {
		a.mu.Lock()
		a.fp.failed = false
		a.fp.hint = hintFullNoAsset
		if a.fullSt.Installed {
			a.fp.hint = hintFullStale
		}
		a.mu.Unlock()
		return ""
	}
	zip, err := a.d.FetchAsset(ctx, rel, name, tmp, func(int64, int64) {})
	a.trim()
	if err != nil {
		a.failFull(hintFullFetch, "download", err)
		return ""
	}
	return zip
}

// installFullIfFetched installs a Full Player archive fetched by fetchFull.
// It reports whether the install added files, which need a game restart.
func (a *App) installFullIfFetched(zip string) (newFiles bool) {
	if zip == "" {
		return false
	}
	dir, ok := a.fullTarget()
	if !ok {
		return false
	}
	return a.installFull(dir, zip, nil)
}

// installFull installs the archive and records the outcome. It reports whether
// the install added files. prior is the result of a WoWify install that ran
// just before in the same job, or nil: its new files also call for a restart,
// and a failure then says WoWify was updated.
func (a *App) installFull(dir, zip string, prior *addon.InstallResult) (newFiles bool) {
	res, err := a.d.InstallFull(zip, dir)
	if err != nil {
		hint := fullInstallHint(err)
		if prior != nil {
			hint = hintFullWoWifyUpdated + hint
		}
		a.failFull(hint, "install", err)
		return false
	}
	a.d.Log("full player %s installed", res.Version)
	hint := hintReload
	if res.NewFiles || (prior != nil && prior.NewFiles) {
		hint = hintRestart
	}
	a.setFullPlayerNote(hint, false)
	return res.NewFiles
}
