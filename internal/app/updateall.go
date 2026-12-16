package app

import (
	"context"
	"errors"
	"slices"

	"github.com/wowify/wowify/companion/internal/engine"
)

// errNothingToUpdate is what Update all answers when no part is due.
var errNothingToUpdate = errors.New("There is nothing to update")

// allPlanLocked is the parts Update all would run, in run order. Nothing is
// listed while no release is known: a row then shows what is installed and
// offers nothing to update. The Full Player is only ever updated, never
// installed, by this; it counts when its button is not greyed, or when it is
// greyed only because the WoWify addon is behind and that addon is in the run.
// The companion counts when its own update is due. a.mu is held.
func (a *App) allPlanLocked() []part {
	if a.upd.rel == nil {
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
			if a.planLocked(p).action != "" {
				parts = append(parts, p)
			}
		case partFull:
			plan := a.planLocked(p)
			if plan.action == "" || !a.fullSt.Installed {
				continue
			}
			if plan.disabled == "" || (plan.disabled == hintWoWifyFirst && slices.Contains(parts, partAddon)) {
				parts = append(parts, p)
			}
		}
	}
	return parts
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
			return errNothingToUpdate
		}
		if slices.Contains(parts, partCompanion) && a.cli.job {
			return errors.New(msgCLIBusy)
		}
		a.clearConfirmLocked()
		return nil
	}, func(ctx context.Context) { a.runAll(ctx, parts) })
}

// runAll runs the jobs of parts one after another and stops at the first that
// does not work. The parts after it are left as they were.
func (a *App) runAll(ctx context.Context, parts []part) {
	for _, p := range parts {
		if !a.runStep(ctx, p) {
			a.mu.Lock()
			a.setToastLocked(Toast{Text: "Update all stopped. The " + partName(p) + " did not update."}, "", true)
			a.mu.Unlock()
			return
		}
	}
}

// runStep starts one part's job inside the run, checking again that its row
// still offers it, and reports whether it worked.
func (a *App) runStep(ctx context.Context, p part) bool {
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
	switch p {
	case partAddon:
		return a.runAddon(ctx) && a.partUpToDate(p)
	case partFull:
		return a.runFull(ctx) && a.partUpToDate(p)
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

// partName is what a part is called in a sentence.
func partName(p part) string {
	switch p {
	case partAddon:
		return "WoWify addon"
	case partFull:
		return "Full Player addon"
	}
	return "companion"
}
