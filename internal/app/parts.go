package app

import (
	"github.com/wowify/wowify/companion/internal/addon"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/update"
)

// The companion has three parts that can be updated on their own: the companion
// itself, the WoWify addon and the Full Player addon. This file works out, from
// what refresh read and what the last release check found, what each part's
// row shows. It reads cached state only and calls no dependency.

// part names one of the three updatable parts.
type part string

const (
	partCompanion part = "companion"
	partAddon     part = "addon"
	partFull      part = "full"
)

// runOrder is the order a run that updates several parts takes them in: the
// addon first, because the Full Player needs it, and the companion last,
// because replacing it ends the run.
var runOrder = []part{partAddon, partFull, partCompanion}

// jobState is where an addon part's own job is.
type jobState string

const (
	jobIdle        jobState = ""
	jobDownloading jobState = "downloading"
	jobInstalling  jobState = "installing"
	jobFailed      jobState = "failed"
)

// partJob is what an addon part's job leaves for its row. It is guarded by
// App.mu. The companion's row reads App.upd instead.
type partJob struct {
	state       jobState
	done, total int64
	err, hint   string
	failedFor   string
	removing    bool // the Full Player's removal, which is not an update
	// loads is the game's count of UI loads when the files were put in place, and
	// goneSeen says the game was seen not running since. They end the notes that
	// say to type /reload or to restart the game.
	loads    int
	goneSeen bool
}

// jobLocked returns the job of an addon part, or nil for the companion.
func (a *App) jobLocked(p part) *partJob {
	switch p {
	case partAddon:
		return &a.addonJob
	case partFull:
		return &a.fullJob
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
	hintWoWifyFirst  = "Update the WoWify addon first"
	hintWoWifyNewer  = "The WoWify addon is newer than this release"
	hintNoAddonAsset = "This release has no addon"
	hintBusy         = "Another update is running"
)

// Job values on a row beyond the states of partJob.
const jobNotWritable = "notWritable"

// PartView is one row of the updates page.
type PartView struct {
	ID        string `json:"id"` // companion, addon or full
	Installed bool   `json:"installed"`
	Version   string `json:"version"` // installed version, "" when none or unreadable
	Latest    string `json:"latest"`  // what the newest release carries for this part, "" before any check
	Status    string `json:"status"`
	Action    string `json:"action"`    // "", install or update
	Disabled  string `json:"disabled"`  // reason Action is greyed, "" when not greyed
	CanRemove bool   `json:"canRemove"` // Full Player only
	// RemoveDisabled is the reason Remove is greyed, "" when it is not; Full
	// Player only.
	RemoveDisabled string `json:"removeDisabled"`
	AutoUpdate     bool   `json:"autoUpdate"` // this part's switch
	Job            string `json:"job"`        // "", downloading, installing, failed, notWritable
	Done           int64  `json:"done"`
	Total          int64  `json:"total"`
	Note           string `json:"note"` // plain words: reload hint, refusal, failure sentence
}

// Parts is the three rows.
type Parts struct {
	Companion PartView `json:"companion"`
	Addon     PartView `json:"addon"`
	Full      PartView `json:"full"`
}

// judgeLocked works out a part's status and what its row offers. a.mu is held.
func (a *App) judgeLocked(p part) (status string, plan partPlan) {
	switch p {
	case partCompanion:
		return a.judgeCompanionLocked()
	case partAddon:
		return a.judgeAddonLocked()
	case partFull:
		return a.judgeFullLocked()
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
	if rel != nil {
		if _, _, ok := rel.AddonAsset(); !ok {
			return partUnavailable, partPlan{note: hintNoAddonAsset}
		}
	}
	if !a.ast.Installed {
		return partMissing, partPlan{action: actionInstall}
	}
	if rel == nil {
		return partUnknown, partPlan{}
	}
	return compareInstalled(rel.AddonVersion, a.ast.Version)
}

func (a *App) judgeFullLocked() (string, partPlan) {
	switch {
	case !a.fullAvailable():
		return partUnavailable, partPlan{note: hintFullUnavailable}
	case a.fullDir == "":
		return partUnavailable, partPlan{note: hintChooseGame}
	case a.ast.Dev || a.fullSt.Dev:
		return partDev, partPlan{note: hintFullDev}
	}
	rel := a.addonRelLocked()
	if rel != nil {
		if _, _, ok := rel.FullPlayerAsset(); !ok {
			return partUnavailable, partPlan{note: hintFullNoAsset}
		}
	}
	status, plan := partMissing, partPlan{action: actionInstall}
	if a.fullSt.Installed {
		status, plan = partUnknown, partPlan{}
		if rel != nil {
			status, plan = compareInstalled(rel.AddonVersion, a.fullSt.Version)
		}
	}
	// The Full Player runs against the WoWify addon of the same release.
	if plan.action != "" && rel != nil {
		plan.disabled = woWifyBehind(a.ast, rel.AddonVersion)
	}
	return status, plan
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
	case partFull:
		v.Installed = a.fullDir != "" && a.fullSt.Installed
		if v.Installed {
			v.Version = a.fullSt.Version
		}
		v.CanRemove = v.Installed && status != partDev
		if v.CanRemove && a.busy {
			// A job or a check is running; the removal is a job too.
			v.RemoveDisabled = hintBusy
		}
		v.AutoUpdate = cfg.AutoUpdateFullPlayer
	}
	if arel := a.addonRelLocked(); arel != nil {
		v.Latest = arel.AddonVersion
	} else if a.upd.split && a.upd.addonErr && v.Note == "" {
		v.Note = hintLookupFailed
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

// partsLocked is the three rows of a snapshot. a.mu is held.
func (a *App) partsLocked(cfg config.Config) Parts {
	return Parts{
		Companion: a.partViewLocked(partCompanion, cfg),
		Addon:     a.partViewLocked(partAddon, cfg),
		Full:      a.partViewLocked(partFull, cfg),
	}
}
