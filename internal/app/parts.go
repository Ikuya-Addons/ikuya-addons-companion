package app

import (
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

// The companion has two parts that can be updated on their own: the companion
// itself and the WoWify addon, which brings the Full Player (its large window)
// with it. This file works out, from what refresh read and what the last release
// check found, what each part's row shows. It reads cached state only and calls
// no dependency.

// part names one of the two updatable parts.
type part string

const (
	partCompanion part = "companion"
	partAddon     part = "addon"
)

// runOrder is the order a run that updates several parts takes them in: the
// addon first, and the companion last, because replacing it ends the run.
var runOrder = []part{partAddon, partCompanion}

// jobState is where an addon part's own job is.
type jobState string

const (
	jobIdle        jobState = ""
	jobDownloading jobState = "downloading"
	jobInstalling  jobState = "installing"
	jobFailed      jobState = "failed"
)

// partJob is what the addon's job leaves for its row. It is guarded by
// App.mu. The companion's row reads App.upd instead.
type partJob struct {
	state       jobState
	done, total int64
	err, hint   string
	failedFor   string
	// loads is the game's count of UI loads when the files were put in place, and
	// goneSeen says the game was seen not running since. They end the notes that
	// say to type /reload or to restart the game.
	loads    int
	goneSeen bool
}

// jobLocked returns the job of the addon part, or nil for the companion.
func (a *App) jobLocked(p part) *partJob {
	if p == partAddon {
		return &a.addonJob
	}
	return nil
}

// What a row offers.
const (
	actionInstall = "install"
	actionUpdate  = "update"
)

// partPlan is what a row offers: the action, the reason it is greyed (empty when
// it is not) and the sentence that explains a missing action.
type partPlan struct {
	action, disabled, note string
}

// Row statuses the page reads.
const (
	partUpToDate    = "upToDate"
	partAvailable   = "available"
	partMissing     = "missing"
	partDev         = "dev"
	partUnknown     = "unknown"
	partUnavailable = "unavailable"
)

const (
	hintNoAddonAsset   = "This release has no addon"
	hintNoAddonRelease = "There is no addon release yet"
	hintBusy           = "Another update is running"
	// hintFullDev is the row's note while the Full Player's folder is a
	// development copy: updates leave it alone and only WoWify is installed.
	hintFullDev = "The large window is a development install, so updates leave it in place"
	// hintFullSkipped ends the hint after an install that left a development
	// Full Player alone.
	hintFullSkipped = "The large window was left as it is, because it is a development install"
	// The notes of the row when the update is offered only for the Full Player.
	hintFullMissing      = "The large window is missing, so this puts it in place"
	hintFullOtherVersion = "The large window is of another version than the addon, so this puts it in step"
)

// Job values on a row beyond the states of partJob.
const jobNotWritable = "notWritable"

// PartView is one row of the updates page.
type PartView struct {
	ID         string `json:"id"` // companion or addon
	Installed  bool   `json:"installed"`
	Version    string `json:"version"` // installed version, "" when none or unreadable
	Latest     string `json:"latest"`  // what the newest release carries for this part, "" before any check
	Status     string `json:"status"`
	Action     string `json:"action"`     // "", install or update
	Disabled   string `json:"disabled"`   // reason Action is greyed, "" when not greyed
	AutoUpdate bool   `json:"autoUpdate"` // this part's switch
	Job        string `json:"job"`        // "", downloading, installing, failed, notWritable
	Done       int64  `json:"done"`
	Total      int64  `json:"total"`
	Note       string `json:"note"` // plain words: reload hint, refusal, failure sentence
}

// Parts is the two rows.
type Parts struct {
	Companion PartView `json:"companion"`
	Addon     PartView `json:"addon"`
}

// judgeLocked works out a part's status and what its row offers. a.mu is held.
func (a *App) judgeLocked(p part) (status string, plan partPlan) {
	switch p {
	case partCompanion:
		return a.judgeCompanionLocked()
	case partAddon:
		return a.judgeAddonLocked()
	}
	return partUnknown, partPlan{}
}

// planLocked is what a part's row offers. a.mu is held.
func (a *App) planLocked(p part) partPlan {
	_, plan := a.judgeLocked(p)
	return plan
}

func (a *App) judgeCompanionLocked() (string, partPlan) {
	rel := a.upd.rel
	if rel == nil {
		return partUnknown, partPlan{}
	}
	if !rel.Newer(a.d.Version) {
		return partUpToDate, partPlan{}
	}
	switch a.upd.state {
	case updAvailable, updFailed, updNotWritable:
		return partAvailable, partPlan{action: actionUpdate}
	}
	return partAvailable, partPlan{}
}

// addonRelLocked is the release the addon rows judge against: the companion's
// own release when the addons ride on it, otherwise the one looked up in the
// addon repository (nil until one is known). a.mu is held.
func (a *App) addonRelLocked() *update.Release {
	if a.upd.split {
		return a.upd.addonRel
	}
	return a.upd.rel
}

func (a *App) judgeAddonLocked() (string, partPlan) {
	switch {
	case a.addonDir == "":
		return partUnavailable, partPlan{note: hintChooseGame}
	case a.ast.Dev:
		return partDev, partPlan{note: hintDev}
	}
	rel := a.addonRelLocked()
	switch {
	case a.upd.split && rel == nil && a.upd.addonErr:
		// The addons' own release could not be reached: nothing is offered.
		return partUnavailable, partPlan{note: hintLookupFailed}
	case a.upd.split && rel == nil:
		return partUnavailable, partPlan{note: hintNoAddonRelease}
	case rel != nil:
		if _, _, ok := rel.AddonAsset(); !ok {
			return partUnavailable, partPlan{note: hintNoAddonAsset}
		}
	}
	status, plan := partMissing, partPlan{action: actionInstall}
	if a.ast.Installed {
		status, plan = partUnknown, partPlan{}
		if rel != nil {
			status, plan = compareInstalled(rel.AddonVersion, a.ast.Version)
			// The Full Player comes with the addon: one that is missing, or of another
			// version than WoWify (half an update, or a copy made by hand), is put in
			// place by installing the release again, as long as the release is the
			// WoWify in place and is not known to carry none.
			if plan.action == "" && a.fullWantedLocked(rel) {
				status, plan = partAvailable, partPlan{action: actionUpdate, note: hintFullOtherVersion}
				if !a.fullSt.Installed {
					plan.note = hintFullMissing
				}
			}
		}
	}
	if a.fullSt.Installed && a.fullSt.Dev {
		plan.note = hintFullDev
	}
	return status, plan
}

// fullOutOfStepLocked reports whether the Full Player folder is missing or, when
// it is not a development copy, of another version than the installed WoWify.
// a.mu is held.
func (a *App) fullOutOfStepLocked() bool {
	if !a.fullSt.Installed {
		return true
	}
	return !a.fullSt.Dev && a.fullSt.Version != a.ast.Version
}

// fullWantedLocked reports whether installing rel again would put the Full Player
// in step with WoWify: it is out of step, rel is the version of the WoWify in
// place, and no install of rel has left the Full Player as it was. a.mu is held.
func (a *App) fullWantedLocked(rel *update.Release) bool {
	if !a.fullOutOfStepLocked() || a.upd.noFullFor == rel.AddonVersion {
		return false
	}
	cmp, ok := addon.Compare(rel.AddonVersion, a.ast.Version)
	return ok && cmp == 0
}

// compareInstalled judges an installed addon against the version a release
// carries. A version that cannot be compared offers nothing.
func compareInstalled(latest, installed string) (string, partPlan) {
	cmp, ok := addon.Compare(latest, installed)
	switch {
	case !ok:
		return partUnknown, partPlan{}
	case cmp > 0:
		return partAvailable, partPlan{action: actionUpdate}
	}
	return partUpToDate, partPlan{}
}

// runningLocked reports whether a part's own job is downloading or installing.
// a.mu is held.
func (a *App) runningLocked(p part) bool {
	if j := a.jobLocked(p); j != nil {
		return j.state == jobDownloading || j.state == jobInstalling
	}
	return a.upd.state == updDownloading || a.upd.state == updInstalling
}

// otherRunningLocked reports whether a job of any part but p is running.
// a.mu is held.
func (a *App) otherRunningLocked(p part) bool {
	for _, q := range runOrder {
		if q != p && a.runningLocked(q) {
			return true
		}
	}
	return false
}

// partViewLocked is one row of a snapshot. a.mu is held.
func (a *App) partViewLocked(p part, cfg config.Config) PartView {
	status, plan := a.judgeLocked(p)
	// Only one job runs at a time: a button on another row waits for it.
	if plan.action != "" && a.otherRunningLocked(p) {
		plan.disabled = hintBusy
	}
	v := PartView{
		ID:       string(p),
		Status:   status,
		Action:   plan.action,
		Disabled: plan.disabled,
		Note:     plan.note,
	}
	rel := a.upd.rel
	switch p {
	case partCompanion:
		v.Installed, v.Version = true, a.d.Version
		v.AutoUpdate = cfg.AutoUpdate
		if rel != nil {
			v.Latest = rel.Version
		}
		v.Done, v.Total = a.upd.done, a.upd.total
		switch a.upd.state {
		case updDownloading:
			v.Job = string(jobDownloading)
		case updInstalling:
			v.Job = string(jobInstalling)
		case updFailed:
			v.Job, v.Note = string(jobFailed), a.upd.err
		case updNotWritable:
			v.Job, v.Note = jobNotWritable, a.upd.err
		}
		return v
	case partAddon:
		v.Installed = a.addonDir != "" && a.ast.Installed
		if v.Installed {
			v.Version = a.ast.Version
		}
		v.AutoUpdate = cfg.AutoUpdateAddon
	}
	if arel := a.addonRelLocked(); arel != nil {
		v.Latest = arel.AddonVersion
	}
	if j := a.jobLocked(p); j != nil {
		v.Job = string(j.state)
		v.Done, v.Total = j.done, j.total
		switch {
		case j.state == jobFailed:
			v.Note = j.err
		case j.hint != "":
			v.Note = j.hint
		}
	}
	return v
}

// partsLocked is the two rows of a snapshot. a.mu is held.
func (a *App) partsLocked(cfg config.Config) Parts {
	return Parts{
		Companion: a.partViewLocked(partCompanion, cfg),
		Addon:     a.partViewLocked(partAddon, cfg),
	}
}
