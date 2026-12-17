package app

import (
	"context"
	"errors"
	"slices"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
)

// errNothingToUpdate is what Update all answers when no part is due.
var errNothingToUpdate = errors.New("There is nothing to update")

// allPlanLocked is the parts Update all would run, in run order. Nothing is
// listed while no release is known: a row then shows what is installed and
// offers nothing to update. The addon (which carries the Full Player) counts
// when its row offers an action; the companion counts when its own update is
// due. a.mu is held.
func (a *App) allPlanLocked() []part {
	arel := a.addonRelLocked()
	if a.upd.rel == nil && arel == nil {
		return nil
	}
	var parts []part
	for _, p := range runOrder {
		switch p {
		case partCompanion:
			if a.canUpdateLocked(false) {
				parts = append(parts, p)
			}
		case partAddon:
			if arel != nil && a.planLocked(p).action != "" {
				parts = append(parts, p)
			}
		}
	}
	return parts
}

// clearAllQuestionLocked withdraws the Update all question when it is the one
// that is open: an answer to it has nothing to run. a.mu is held.
func (a *App) clearAllQuestionLocked() {
	if a.upd.confirmAll {
		a.clearConfirmLocked()
	}
}

// startAll is a click on Update all. When the run includes the companion and
// going on would close the game link or Spotify, it asks first and runs
// nothing until confirmed.
func (a *App) startAll(confirmed bool) error {
	st := a.d.Status()
	closesSpotify := a.closesSpotify(a.d.Store.Get())
	a.mu.Lock()
	parts := a.allPlanLocked()
	if len(parts) == 0 {
		a.clearAllQuestionLocked()
		a.mu.Unlock()
		return errNothingToUpdate
	}
	if !confirmed && slices.Contains(parts, partCompanion) && (st.Phase == engine.Linked || closesSpotify) {
		if a.busy {
			a.mu.Unlock()
			return errors.New(errAlreadyBusy)
		}
		a.upd.needsConfirm, a.upd.confirmAll = true, true
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	return a.begin(func() error {
		// The state may have moved since the list was made.
		parts = a.allPlanLocked()
		if len(parts) == 0 {
			a.clearAllQuestionLocked()
			return errNothingToUpdate
		}
		if slices.Contains(parts, partCompanion) && a.cli.job {
			return errors.New(msgCLIBusy)
		}
		a.clearConfirmLocked()
		return nil
	}, func(context.Context) { a.runAll(parts) })
}

// runAll runs the jobs of parts one after another and stops at the first that
// does not work. The parts after it are left as they were. Each step has the
// whole time a single job has, not what the steps before it left over: the
// context begin hands the run is not used for that reason.
func (a *App) runAll(parts []part) {
	for _, p := range parts {
		if !a.runStep(p) {
			a.mu.Lock()
			a.setToastLocked(Toast{Text: "Update all stopped. The " + partName(p) + " did not update."}, "", true)
			a.mu.Unlock()
			return
		}
	}
}

// runStep starts one part's job inside the run, checking again that its row
// still offers it, and reports whether it worked.
func (a *App) runStep(p part) bool {
	ctx, cancel := context.WithTimeout(context.Background(), workDeadline)
	defer cancel()
	a.mu.Lock()
	var err error
	if p == partCompanion {
		err = a.markCompanionStartLocked(false)
	} else {
		err = a.markPartStartLocked(p, true)
	}
	a.mu.Unlock()
	if err != nil {
		if p == partCompanion {
			a.failUpdate(updFailed, err, func() {})
		} else {
			a.failPart(p, err.Error(), err)
		}
		return false
	}
	if p == partAddon {
		return a.runAddon(ctx) && a.partUpToDate(p)
	}
	return a.runCompanion(ctx)
}

// partUpToDate reports whether an addon part's row no longer offers an action.
// An install that worked but left the version read back behind did not update
// the part, so the run stops there.
func (a *App) partUpToDate(p part) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.planLocked(p).action == ""
}

// isAddonPart reports whether p is the addon.
func isAddonPart(p part) bool { return p == partAddon }

// partName is what a part is called in a sentence.
func partName(p part) string {
	if p == partAddon {
		return "WoWify addon"
	}
	return "companion"
}
