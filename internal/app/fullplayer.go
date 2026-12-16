package app

import (
	"errors"

	"github.com/wowify/wowify/companion/internal/addon"
)

// The Full Player is the optional second addon, folder WoWify_FullPlayer. Its
// folder is read whenever the build has the Full Player and a game folder is
// known; it is downloaded, installed or removed only by its own job, on the
// player's click (see partjobs.go).

const (
	hintFullDev          = "Development install. WoWify will not change the Full Player"
	hintFullNoAsset      = "This release has no Full Player yet"
	hintFullFetch        = "The Full Player could not be downloaded. See the log for the reason"
	hintFullFailed       = "The Full Player could not be installed. See the log for the reason"
	hintFullStaging      = "A leftover folder next to the Full Player is in the way. Delete it, then try again"
	hintFullBadArchive   = "The Full Player download was not in the expected form"
	hintFullRemoveFailed = "The Full Player folder could not be removed. Close the game, then press Remove again"
	hintFullNotOurs      = "The Full Player folder was not made by WoWify, so it was left alone"
	hintFullKeptDev      = "The Full Player is a development install, so it was left in place"
	hintFullUnavailable  = "The Full Player is not available in this build"
)

// fullAvailable reports whether the build wired every dependency of the Full
// Player.
func (a *App) fullAvailable() bool {
	d := &a.d
	return d.FullPlayerDir != nil && d.InspectFull != nil && d.InstallFull != nil &&
		d.RemoveFull != nil && d.FetchAsset != nil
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

// disableFullPlayer removes the Full Player's folder and records that in the
// settings file, which older companions still read. A folder that could not be
// removed is still there, so the record stays as it was and the row says why. A development link or a folder that is not
// WoWify's own is left, and the row says so.
func (a *App) disableFullPlayer() {
	hint, sentence, err := a.removeFullFolder()
	a.refreshWith(false)
	if sentence != "" {
		a.failRemoval(sentence, err)
		return
	}
	a.saveFullPlayer(false)
	a.finishPart(partFull, hint)
}

// removeFullFolder removes the folder. It returns the note of a removal that
// ended well, or the sentence and the error of one that did not.
func (a *App) removeFullFolder() (hint, sentence string, err error) {
	if !a.fullAvailable() {
		// Nothing to remove with: this build never installed one.
		return hintFullUnavailable, "", nil
	}
	a.mu.Lock()
	root, ok := a.root, a.rootOK
	a.mu.Unlock()
	if !ok {
		return "", "", nil
	}
	dir, err := a.d.FullPlayerDir(root)
	if err != nil {
		return "", hintFullRemoveFailed, err
	}
	existed := a.d.InspectFull(dir).Installed
	switch err := a.d.RemoveFull(dir); {
	case err == nil:
		a.d.Log("full player removed")
		if existed {
			return hintReload, "", nil
		}
		return "", "", nil
	case errors.Is(err, addon.ErrDevInstall):
		return hintFullKeptDev, "", nil
	case errors.Is(err, addon.ErrNotOurs):
		return hintFullNotOurs, "", nil
	case errors.Is(err, addon.ErrStagingInTheWay):
		return "", hintFullStaging, err
	default:
		return "", hintFullRemoveFailed, err
	}
}

// installFull installs the archive into dir and records the outcome on the
// Full Player's row. It reports whether the install worked.
func (a *App) installFull(dir, zip string) bool {
	res, err := a.d.InstallFull(zip, dir)
	if err != nil {
		a.failPart(partFull, fullInstallHint(err), err)
		return false
	}
	a.d.Log("full player %s installed", res.Version)
	a.saveFullPlayer(true)
	a.refreshWith(false)
	a.finishInstall(partFull, reloadHint(res.NewFiles))
	return true
}
