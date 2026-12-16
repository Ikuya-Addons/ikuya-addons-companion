package app

import (
	"encoding/json"
	"errors"

	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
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
	hintFullRemoveFailed = "The Full Player folder could not be removed. Close the game, then turn the switch off again"
	hintFullNotOurs      = "The Full Player folder was not made by WoWify, so it was left alone"
	hintFullKeptDev      = "The Full Player is a development install, so it was left in place"
	hintFullUnavailable  = "The Full Player is not available in this build"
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
// text. It is the row of Parts.Full in the shape the page used before it read
// the rows.
type FullPlayerView struct {
	State   string `json:"state"`
	Version string `json:"version"`
	Hint    string `json:"hint"`
}

// fullAvailable reports whether the build wired every dependency of the Full
// Player.
func (a *App) fullAvailable() bool {
	d := &a.d
	return d.FullPlayerDir != nil && d.InspectFull != nil && d.InstallFull != nil &&
		d.RemoveFull != nil && d.FetchAsset != nil
}

// fullPlayerViewLocked is the Full Player part of a snapshot, built from its row.
func (a *App) fullPlayerViewLocked(cfg config.Config) FullPlayerView {
	row := a.partViewLocked(partFull, cfg)
	switch {
	case row.Job == string(jobDownloading) || row.Job == string(jobInstalling):
		return FullPlayerView{State: fullBusy}
	case row.Job == string(jobFailed):
		return FullPlayerView{State: fullError, Hint: row.Note}
	case !cfg.FullPlayer:
		return FullPlayerView{State: fullOff, Hint: row.Note}
	case a.fullDir == "":
		return FullPlayerView{State: fullMissing, Hint: hintChooseGame}
	case a.ast.Dev || a.fullSt.Dev:
		return FullPlayerView{State: fullDev, Version: a.fullSt.Version, Hint: hintFullDev}
	case a.fullSt.Installed:
		return FullPlayerView{State: fullOK, Version: a.fullSt.Version, Hint: row.Note}
	}
	return FullPlayerView{State: fullMissing, Hint: row.Note}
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

// setFullPlayer is the switch the page still has: on installs the Full Player
// the way its button does, off removes it.
func (a *App) setFullPlayer(arg json.RawMessage) error {
	var on bool
	if err := json.Unmarshal(arg, &on); err != nil {
		return errors.New("setFullPlayer needs true or false")
	}
	if on {
		return a.beginPart(partFull, true)
	}
	return a.removeFullPlayer()
}

// disableFullPlayer removes the Full Player's folder and saves the old setting
// as off. A folder that could not be removed is still there, so the setting
// stays on and the row says why. A development link or a folder that is not
// WoWify's own is left, and the row says so.
func (a *App) disableFullPlayer() {
	hint, sentence, err := a.removeFullFolder()
	a.refreshWith(false)
	if sentence != "" {
		a.failPart(partFull, sentence, err)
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
	a.finishPart(partFull, reloadHint(res.NewFiles))
	return true
}
