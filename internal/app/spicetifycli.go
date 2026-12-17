package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetifycli"
)

// SpicetifyCLI is the optional means to find, install, update, re-apply and
// remove the Spicetify command-line program. The App only steers it; its owner
// implements it. Every method may block for a long time (they run the program),
// so the App calls them on workers only.
type SpicetifyCLI interface {
	// Locate finds Spicetify. kind is "", "managed" or "external"; version is ""
	// when it could not be read. It reads the disk and runs `-v`.
	Locate() (kind string, version string)
	// SpotifyInstalled reports whether a desktop Spotify is installed.
	SpotifyInstalled() bool
	// Registered reports whether Spicetify lists the WoWify extension.
	Registered() bool
	// UserDataKept reports whether removing the folders would leave Spicetify's
	// user data folder in place. It runs no program.
	UserDataKept() bool
	// Latest returns the newest Spicetify release's version.
	Latest(ctx context.Context) (version string, err error)
	// Install downloads Spicetify, registers the extension and applies. fresh is
	// true when the official folder held no program before.
	Install(ctx context.Context, marketplace bool, progress func(step string)) (version string, fresh bool, err error)
	// Update downloads the newest Spicetify over a managed install and applies.
	Update(ctx context.Context, progress func(step string)) (string, error)
	// Apply runs `backup apply` (and, if that fails, once `restore backup apply`).
	Apply(ctx context.Context, progress func(step string)) error
	// Register adds the WoWify extension to a Spicetify that is already there
	// (managed or external) and applies.
	Register(ctx context.Context, progress func(step string)) error
	// UnregisterExtension takes the WoWify extension out of Spicetify's
	// configuration, applies and deletes the extension's file; Spicetify stays.
	UnregisterExtension(ctx context.Context, progress func(step string)) error
	// Fingerprint is a short text that changes when Spicetify's program, its
	// configuration, the WoWify extension file or the Spotify install change. It
	// only looks at the disk (it runs no program), so it may be asked often.
	Fingerprint() string
	// Marketplace installs the Marketplace app and applies.
	Marketplace(ctx context.Context, progress func(step string)) error
	// Remove takes WoWify out of Spicetify; with deleteFolders it also deletes
	// the folders. left names the folders it chose not to delete.
	Remove(ctx context.Context, deleteFolders bool, progress func(step string)) (left []string, err error)
}

// The states of the Spicetify line.
const (
	cliNoSpotify       = "noSpotify"
	cliWorking         = "working"
	cliFailed          = "failed"
	cliNotInstalled    = "notInstalled"
	cliNeedsApply      = "needsApply"
	cliUpdateAvailable = "updateAvailable"
	cliInstalled       = "installed"

	cliManaged  = "managed"
	cliExternal = "external"

	msgCLIBusy       = "Spicetify is busy."
	msgCLIClosing    = brand.Name + " is closing."
	msgCLIUpdating   = brand.Name + " is updating itself."
	msgCLINoSpotify  = "Install the Spotify desktop app first."
	msgCLITimeout    = "Spicetify did not finish in time."
	msgCLIOther      = "Something went wrong."
	msgCLINewerHint  = " Spotify may be newer than this Spicetify supports. Try updating Spicetify."
	msgNothingToRetr = "There is nothing to try again."
	// msgCLIInstalledElsewhere ends the result of a removal that left Spicetify's
	// own program, which this app never uninstalls.
	msgCLIInstalledElsewhere = "Spicetify itself was installed another way. Remove it with the tool you installed it with."

	// cliLostFor is how long the extension may stay away from a running Spotify
	// before the Spicetify is taken to be gone.
	cliLostFor = 90 * time.Second
	// cliLatestEvery is the shortest time between two looks at Spicetify's
	// newest release.
	cliLatestEvery = time.Hour
	// cliPageReadEvery is the shortest time between two runs of Spicetify to read
	// its version and registration because a page that shows them was opened.
	cliPageReadEvery = time.Minute
	// cliQuietAfter is how long the direct connection leaves Spotify alone after
	// a Spicetify job, which restarts Spotify itself.
	cliQuietAfter = 60 * time.Second
)

// CLIView is what the page shows about Spicetify itself. State is one of
// noSpotify, working, failed, notInstalled, needsApply, updateAvailable and
// installed, decided in the order working, failed, then the rest. It is empty
// when this build has no way to run Spicetify or the disk has not been read
// yet.
type CLIView struct {
	State    string   `json:"state"`
	Version  string   `json:"version"`
	Latest   string   `json:"latest"`
	External bool     `json:"external"`
	Step     string   `json:"step"`  // while working: what is happening
	Error    string   `json:"error"` // while failed: the sentence for the step
	Lines    []string `json:"lines"` // the job's last printed lines, cleaned
	// CanRemoveFolders is true when Remove would delete Spicetify's folders:
	// the companion made the install.
	CanRemoveFolders bool `json:"canRemoveFolders"`
	// KeepsUserData is true when that removal would still leave the folder with
	// the themes and extensions, because it is not one the companion may delete.
	KeepsUserData bool `json:"keepsUserData"`
	// Marketplace is true once Marketplace was installed from here during this run.
	Marketplace bool `json:"marketplace"`
	// Registered is true when Spicetify lists the WoWify extension.
	Registered bool `json:"registered"`
}

type cliJobKind int

const (
	cliJobInstall cliJobKind = iota
	cliJobUpdate
	cliJobApply
	cliJobMarketplace
	cliJobRemove
	cliJobRegister
	cliJobUnregister
)

// cliSpec is one job and its arguments.
type cliSpec struct {
	kind        cliJobKind
	marketplace bool
}

func (k cliJobKind) name() string {
	return [...]string{"install", "update", "apply", "marketplace", "remove", "register", "unregister"}[k]
}

// cliFail is a failed job as the page shows it.
type cliFail struct {
	text  string
	lines []string
}

// cliState is the part of the App that belongs to Spicetify itself; mu guards it.
type cliState struct {
	known       bool   // the disk has been read
	forceRead   bool   // read again at the next refresh
	fp          string // the last fingerprint read
	pageRead    bool   // a page that shows Spicetify was opened: read again, at most once a minute
	readAt      time.Time
	kind        string
	version     string
	spotifyApp  bool // a desktop Spotify exists
	registered  bool
	dataKept    bool // removing the folders would leave the user data folder
	spotRunning bool // the Windows media session says Spotify runs
	latest      string
	latestAt    time.Time // not looked up before this
	latestBusy  bool

	lostAt     time.Time // since when the extension has been away from a running Spotify
	seenSaving bool
	wasNeeds   bool

	job         bool
	step        string
	last        cliSpec
	fail        *cliFail
	left        []string
	leftOther   bool // the removal left Spicetify itself, which was installed another way
	marketplace bool

	asking      bool   // an automatic job is asking whether music plays
	blocked     string // an automatic job that failed and is not repeated
	notifiedFor string // release an "available" notification was sent for
	cancel      context.CancelFunc
	closed      bool              // Close was called: no job starts
	failStep    spicetifycli.Step // the step the failed job failed at
	quietUntil  time.Time         // the direct connection leaves Spotify alone until then
	rereading   bool              // a job has ended and the disk is being read again; the view stays working
	ctx         context.Context
}

// Close stops a Spicetify job at its next safe point: a download or unpack
// ends cleanly, a command that changes Spotify is left to finish by itself.
func (a *App) Close() {
	a.mu.Lock()
	a.cli.closed = true
	cancel := a.cli.cancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// The page a notification opens when the player clicks it.
const (
	pageUpdates = "updates"
	pageSpotify = "spotify"
)

// notify is the one place a Windows notification is sent from. page is the
// window page a click on it opens. It sends nothing when the player turned
// notifications off, and says whether it sent one.
func (a *App) notify(title, text, page string) bool {
	if !a.d.Store.Get().Notifications() {
		return false
	}
	a.d.Notify(title, text, page)
	return true
}

// cliBaseLocked is the state of the Spicetify line without a running or failed
// job. mu is held.
func (a *App) cliBaseLocked(cfg config.Config, now time.Time) string {
	c := &a.cli
	switch {
	case !c.known:
		return ""
	case c.kind == "":
		if !c.spotifyApp {
			return cliNoSpotify
		}
		return cliNotInstalled
	case a.needsApplyLocked(cfg, now):
		return cliNeedsApply
	case c.latest != "" && spicetifycli.Newer(c.latest, c.version):
		return cliUpdateAvailable
	}
	return cliInstalled
}

// needsApplyLocked reports whether Spotify has most likely wiped Spicetify: the
// mode is Spicetify, the extension is installed and registered, Spotify runs, the
// extension was connected once since the last apply and has now been away for
// a while.
func (a *App) needsApplyLocked(cfg config.Config, now time.Time) bool {
	c := &a.cli
	return cfg.SpicetifyOn() && a.spotInstalled && c.registered && c.spotRunning &&
		cfg.SpicetifySeenConnected && !c.lostAt.IsZero() && now.Sub(c.lostAt) >= cliLostFor
}

func (a *App) cliStateLocked(cfg config.Config, now time.Time) string {
	switch {
	case a.d.CLI == nil:
		return ""
	case a.cli.job:
		return cliWorking
	case a.cli.fail != nil:
		return cliFailed
	}
	return a.cliBaseLocked(cfg, now)
}

// cliViewLocked builds the view and the mark on the Spotify tab. mu is held.
func (a *App) cliViewLocked(cfg config.Config, now time.Time) (CLIView, bool) {
	c := &a.cli
	v := CLIView{Lines: []string{}}
	v.State = a.cliStateLocked(cfg, now)
	if v.State == "" {
		return v, false
	}
	v.Version, v.Latest = c.version, c.latest
	v.External = c.kind == cliExternal
	v.CanRemoveFolders = cfg.SpicetifyByWoWify && c.kind == cliManaged
	v.KeepsUserData = v.CanRemoveFolders && c.dataKept
	v.Marketplace = c.marketplace
	v.Registered = c.registered
	switch v.State {
	case cliWorking:
		v.Step = c.step
	case cliFailed:
		v.Error = c.fail.text
		v.Lines = append(v.Lines, c.fail.lines...)
	default:
		for _, p := range c.left {
			v.Lines = append(v.Lines, "Left in place: "+p)
		}
		if c.leftOther {
			v.Lines = append(v.Lines, msgCLIInstalledElsewhere)
		}
	}
	base := a.cliBaseLocked(cfg, now)
	mark := base == cliNeedsApply ||
		(base == cliUpdateAvailable && !cfg.SpicetifyAutoUpdate && c.kind == cliManaged)
	return v, mark
}

// cliRead is what one read of Spicetify found.
type cliRead struct {
	read          bool
	fp            string
	kind, version string
	spotifyApp    bool
	registered    bool
	dataKept      bool
}

// readCLI reads what only the disk and Spicetify know. It runs inside refresh,
// never in the snapshot path, and not while a job runs. The program is run
// (`-v`, `config extensions`) only at the start, after one of the companion's
// own jobs, when the cheap look at the disk (Fingerprint) shows a change, and
// when a page that shows Spicetify was opened, at most once a minute.
func (a *App) readCLI(now time.Time) cliRead {
	c := a.d.CLI
	if c == nil {
		return cliRead{}
	}
	fp := c.Fingerprint()
	a.mu.Lock()
	k := &a.cli
	read := k.rereading || !k.job && (k.forceRead || !k.known || fp != k.fp ||
		k.pageRead && now.Sub(k.readAt) >= cliPageReadEvery)
	a.mu.Unlock()
	if !read {
		return cliRead{}
	}
	r := cliRead{read: true, fp: fp}
	r.kind, r.version = c.Locate()
	r.spotifyApp = c.SpotifyInstalled()
	if r.kind != "" {
		r.registered = c.Registered()
		r.dataKept = c.UserDataKept()
	}
	return r
}

// cliCheckLatest looks up Spicetify's newest release on a worker, at most once
// an hour, only in Spicetify mode, and only when a Spicetify is installed or the
// Spotify tab is shown.
func (a *App) cliCheckLatest(toolsShown bool) {
	if a.d.CLI == nil || !a.d.Store.Get().SpicetifyOn() {
		return
	}
	now := a.d.Now()
	a.mu.Lock()
	c := &a.cli
	if c.latestBusy || now.Before(c.latestAt) || !c.known || (c.kind == "" && !toolsShown) {
		a.mu.Unlock()
		return
	}
	c.latestBusy = true
	c.latestAt = now.Add(cliLatestEvery)
	a.mu.Unlock()
	a.spawn(func() {
		v, err := a.d.CLI.Latest(a.cliContext())
		a.mu.Lock()
		a.cli.latestBusy = false
		if err == nil && v != "" {
			a.cli.latest = v
		}
		a.mu.Unlock()
	})
}

// cliContext is the context of the jobs; Close ends it.
func (a *App) cliContext() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cli.ctx == nil {
		a.cli.ctx, a.cli.cancel = context.WithCancel(context.Background())
		if a.cli.closed {
			a.cli.cancel() // a job that starts after Close is told to stop at once
		}
	}
	return a.cli.ctx
}

// cliTick runs once a second from Tick: it watches the extension, sends the
// notifications and starts an automatic job when one is due and nothing plays.
func (a *App) cliTick(cfg config.Config, now time.Time) {
	// Outside Spicetify mode nothing about Spicetify is watched, noticed or run.
	if a.d.CLI == nil || !cfg.SpicetifyOn() {
		return
	}
	connected, linkUp := false, false
	if l := a.d.Spotify; l != nil && l.Running() {
		linkUp = true
		connected = l.Status().Connected
	}
	open := a.d.WindowOpen()

	a.mu.Lock()
	c := &a.cli
	if !c.known {
		a.mu.Unlock()
		return
	}
	// The clock runs only while the extension could connect: the link is on and
	// listening and Spotify runs.
	if connected || !linkUp || !c.spotRunning {
		c.lostAt = time.Time{}
	} else if c.lostAt.IsZero() {
		c.lostAt = now
	}
	saveSeen := connected && !cfg.SpicetifySeenConnected && !c.seenSaving
	if saveSeen {
		c.seenSaving = true
	}
	base := a.cliBaseLocked(cfg, now)
	entered := base == cliNeedsApply && !c.wasNeeds
	c.wasNeeds = base == cliNeedsApply
	if (base != cliNeedsApply || connected) && c.blocked == "apply" {
		c.blocked = "" // a failed repair is not repeated until the extension is back or the state ended
	}

	var tell func()
	switch {
	// With automatic update on, entering needsApply sends no notice of its own:
	// the notice the automatic repair sends when it acts is the one for this
	// occurrence.
	case entered && !cfg.SpicetifyAutoUpdate && !open:
		tell = func() { a.notify("Spicetify needs applying again", "Open "+brand.Name+" to fix it.", pageSpotify) }
	case base == cliUpdateAvailable && c.kind == cliManaged && !cfg.SpicetifyAutoUpdate && !open &&
		c.latest != c.notifiedFor && c.latest != cfg.SpicetifyNotifiedVersion:
		latest := c.latest
		tell = func() {
			// Nothing is remembered when notifications are off, so turning them on
			// later still tells the player once.
			if !a.notify(fmt.Sprintf("Spicetify %s is available", latest), "Open "+brand.Name+" to update it.", pageSpotify) {
				return
			}
			a.mu.Lock()
			a.cli.notifiedFor = latest
			a.mu.Unlock()
			// Fails quietly: the worst case is one more notification next start.
			_, _ = a.d.Store.Update(func(c *config.Config) { c.SpicetifyNotifiedVersion = latest })
		}
	}

	var auto *cliSpec
	if cfg.SpicetifyAutoUpdate && !c.job && !c.asking && a.d.PlayingKnown != nil {
		switch {
		case base == cliUpdateAvailable && c.kind == cliManaged && c.blocked != "update:"+c.latest:
			auto = &cliSpec{kind: cliJobUpdate}
		case base == cliNeedsApply && c.blocked != "apply":
			auto = &cliSpec{kind: cliJobApply}
		}
		if auto != nil {
			c.asking = true
		}
	}
	a.mu.Unlock()

	if saveSeen {
		a.spawn(func() {
			_, _ = a.d.Store.Update(func(c *config.Config) { c.SpicetifySeenConnected = true })
			a.mu.Lock()
			a.cli.seenSaving = false
			a.mu.Unlock()
		})
	}
	if tell != nil {
		tell()
	}
	if auto != nil {
		spec := *auto
		a.spawn(func() {
			// Positive evidence only: unknown or contradictory means wait.
			playing, known := a.d.PlayingKnown()
			a.mu.Lock()
			a.cli.asking = false
			a.mu.Unlock()
			if known && !playing {
				_ = a.startCLIJob(spec, true)
			}
		})
	}
}

// startCLIJob checks that the job is allowed, marks it running and starts it on
// a worker. An automatic job is also refused when the need that started it is
// gone or the setting was turned off meanwhile.
func (a *App) startCLIJob(spec cliSpec, auto bool) error {
	deleteFolders, latest, err := a.markCLIJob(spec, auto)
	if err != nil {
		return err
	}
	if auto {
		title, text := "Updating Spicetify", "Spotify will restart."
		if spec.kind == cliJobApply {
			title = "Applying Spicetify again"
		}
		a.notify(title, text, pageSpotify)
	}
	a.spawn(func() { a.runCLIJob(spec, auto, deleteFolders, latest) })
	return nil
}

// markCLIJob does the checks of startCLIJob and marks the job as running. The
// mode is checked and the job marked under the mode mutex, so a switch away from
// Spicetify either sees the job or happens before it; nothing slow runs under it.
func (a *App) markCLIJob(spec cliSpec, auto bool) (deleteFolders bool, latest string, err error) {
	a.modeMu.Lock()
	defer a.modeMu.Unlock()
	cfg := a.d.Store.Get()
	if !cfg.SpicetifyOn() {
		return false, "", errPickSpicetify
	}
	now := a.d.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	c := &a.cli
	if c.closed {
		return false, "", errors.New(msgCLIClosing)
	}
	if c.job {
		return false, "", errors.New(msgCLIBusy)
	}
	if a.upd.state == updDownloading || a.upd.state == updInstalling {
		return false, "", errors.New(msgCLIUpdating)
	}
	base := a.cliBaseLocked(cfg, now)
	if err := a.cliAllowedLocked(spec, base); err != nil {
		return false, "", err
	}
	if auto {
		need := cliUpdateAvailable
		if spec.kind == cliJobApply {
			need = cliNeedsApply
		}
		if !cfg.SpicetifyAutoUpdate || base != need {
			return false, "", errors.New("the automatic update is not needed")
		}
	}
	deleteFolders = cfg.SpicetifyByWoWify && c.kind == cliManaged
	latest = c.latest
	c.job, c.fail, c.left, c.leftOther = true, nil, nil, false
	if !auto {
		// The player pressing Update or Apply lifts the rule that a failed one is
		// not repeated by itself.
		switch spec.kind {
		case cliJobUpdate:
			c.blocked = ""
		case cliJobApply, cliJobRegister, cliJobUnregister:
			c.blocked = ""
		}
	}
	c.last = spec
	c.step = spec.working("")
	return deleteFolders, latest, nil
}

// cliAllowedLocked says whether spec makes sense in state base.
func (a *App) cliAllowedLocked(spec cliSpec, base string) error {
	switch spec.kind {
	case cliJobInstall:
		switch base {
		case cliNoSpotify:
			return errors.New(msgCLINoSpotify)
		case cliNotInstalled:
			return nil
		}
		return errors.New("Spicetify is already installed.")
	case cliJobUpdate:
		if base != cliUpdateAvailable || a.cli.kind != cliManaged {
			return errors.New("there is no Spicetify update to install")
		}
		return nil
	}
	if a.cli.kind == "" {
		return errors.New("Spicetify is not installed.")
	}
	return nil
}

// working is the sentence for a running job; step is the step the job reports
// ("" before the first one).
func (s cliSpec) working(step string) string {
	head := [...]string{"Installing Spicetify", "Updating Spicetify", "Applying Spicetify",
		"Installing Marketplace", "Removing Spicetify", "Adding the WoWify extension", "Removing the WoWify extension"}[s.kind]
	var what string
	switch spicetifycli.Step(step) {
	case spicetifycli.StepDownload:
		what = "downloading"
	case spicetifycli.StepUnpack:
		what = "unpacking"
	case spicetifycli.StepSetup:
		what = "setting up"
	case spicetifycli.StepMarketplace:
		what = "installing Marketplace"
	case spicetifycli.StepApply:
		what = "applying to Spotify"
	case spicetifycli.StepRestore:
		what = "putting Spotify back"
	case spicetifycli.StepDelete:
		what = "removing files"
	default:
		return head
	}
	return head + ": " + what
}

// failureSentence is the fixed sentence for the step that failed.
func failureSentence(kind cliJobKind, step spicetifycli.Step) string {
	if kind == cliJobUnregister && step == spicetifycli.StepDelete {
		return "The WoWify extension could not be removed."
	}
	switch step {
	case spicetifycli.StepDownload:
		return "Spicetify could not be downloaded."
	case spicetifycli.StepUnpack:
		return "Spicetify could not be unpacked."
	case spicetifycli.StepSetup:
		return "Spicetify could not be set up."
	case spicetifycli.StepMarketplace:
		return "Marketplace could not be installed."
	case spicetifycli.StepApply:
		return "Spicetify could not be applied to Spotify."
	case spicetifycli.StepRestore:
		return "Spotify could not be put back as it was."
	case spicetifycli.StepDelete:
		return "Spicetify could not be removed."
	}
	return msgCLIOther
}

func (a *App) runCLIJob(spec cliSpec, auto, deleteFolders bool, latest string) {
	name := spec.kind.name()
	a.d.Log("spicetify: %s started", name)
	var (
		err     error
		left    []string
		fresh   bool
		version string
	)
	defer func() {
		if r := recover(); r != nil {
			a.d.Log("spicetify: %s stopped: %v", name, r)
			a.finishCLIJob(spec, auto, cliResult{err: errors.New("panic")})
		}
	}()
	progress := func(step string) {
		a.mu.Lock()
		a.cli.step = spec.working(step)
		a.mu.Unlock()
	}
	ctx, c := a.cliContext(), a.d.CLI
	switch spec.kind {
	case cliJobInstall:
		version, fresh, err = c.Install(ctx, spec.marketplace, progress)
	case cliJobUpdate:
		version, err = c.Update(ctx, progress)
	case cliJobRegister:
		err = c.Register(ctx, progress)
	case cliJobUnregister:
		err = c.UnregisterExtension(ctx, progress)
	case cliJobApply:
		err = c.Apply(ctx, progress)
	case cliJobMarketplace:
		err = c.Marketplace(ctx, progress)
	default:
		left, err = c.Remove(ctx, deleteFolders, progress)
	}
	a.finishCLIJob(spec, auto, cliResult{err: err, left: left, fresh: fresh, version: version, latest: latest, other: !deleteFolders})
}

type cliResult struct {
	err     error
	left    []string
	fresh   bool
	version string
	latest  string
	other   bool // Spicetify itself was left: it was not installed by this app
}

// finishCLIJob records how a job ended and what that changes. The view stays
// working until the disk has been read again and the result applied to it, so
// it never shows the old version or state and no tick acts on it.
func (a *App) finishCLIJob(spec cliSpec, auto bool, r cliResult) {
	name := spec.kind.name()
	var final func(c *cliState)
	if r.err != nil {
		var step spicetifycli.Step
		text := msgCLIOther
		var lines []string
		if je, ok := errors.AsType[*spicetifycli.JobError](r.err); ok {
			step, lines = je.Step, je.Lines
			text = failureSentence(spec.kind, je.Step)
		}
		if errors.Is(r.err, context.DeadlineExceeded) {
			text = msgCLITimeout
		}
		stopped := errors.Is(r.err, context.Canceled)
		a.d.Log("spicetify: %s failed at %s", name, stepName(step))
		final = func(c *cliState) {
			if !stopped {
				if step == spicetifycli.StepApply && c.latest != "" && spicetifycli.Newer(c.latest, c.version) {
					text += msgCLINewerHint
				}
				c.fail = &cliFail{text: text, lines: lines}
				c.failStep = step
			}
			// Whoever started it, a failed update of this version or a failed apply
			// is not repeated by the automatic update.
			switch spec.kind {
			case cliJobApply:
				c.blocked = "apply"
			case cliJobUpdate:
				c.blocked = "update:" + r.latest
			}
		}
		if auto && !stopped {
			title := "Spicetify could not be updated"
			if spec.kind == cliJobApply {
				title = "Spicetify could not be applied"
			}
			a.notify(title, "Open "+brand.Name+" to see why.", pageSpotify)
		}
	} else {
		a.d.Log("spicetify: %s finished", name)
		// The extension has to connect again after Spotify was changed.
		clearSeen := func(c *config.Config) { c.SpicetifySeenConnected = false }
		switch spec.kind {
		case cliJobInstall:
			_, _ = a.d.Store.Update(func(c *config.Config) {
				clearSeen(c)
				if r.fresh {
					c.SpicetifyByWoWify = true
				}
			})
		case cliJobRemove:
			_, _ = a.d.Store.Update(func(c *config.Config) {
				clearSeen(c)
				c.SpicetifyByWoWify = false
				c.SpicetifyNotifiedVersion = ""
			})
		default:
			_, _ = a.d.Store.Update(clearSeen)
		}
		final = func(c *cliState) {
			switch spec.kind {
			case cliJobInstall:
				c.marketplace = spec.marketplace
			case cliJobMarketplace:
				c.marketplace = true
			case cliJobRemove:
				c.marketplace = false
				c.left = r.left
				c.leftOther = r.other
			}
			if spec.kind == cliJobUpdate || spec.kind == cliJobInstall || spec.kind == cliJobRemove {
				c.latest = r.version // the newest release was just installed, or nothing is
			}
			if spec.kind == cliJobUpdate || spec.kind == cliJobApply || spec.kind == cliJobRegister || spec.kind == cliJobUnregister {
				c.blocked = ""
			}
			c.lostAt = time.Time{}
		}
	}
	a.mu.Lock()
	a.cli.rereading = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		final(&a.cli)
		a.cli.job, a.cli.rereading, a.cli.step = false, false, ""
		// Spicetify restarted Spotify itself: the direct connection leaves it alone.
		a.cli.quietUntil = a.d.Now().Add(cliQuietAfter)
		made := r.fresh && spec.kind == cliJobInstall && a.cli.kind == cliManaged
		a.mu.Unlock()
		if made && r.err != nil {
			// An install that unpacked Spicetify into a folder that had none and then
			// failed still made that folder: Remove may delete it.
			_, _ = a.d.Store.Update(func(c *config.Config) { c.SpicetifyByWoWify = true })
		}
	}()
	a.refresh() // reads Spicetify again, because rereading is set
}

func stepName(s spicetifycli.Step) string {
	if s == "" {
		return "an unknown step"
	}
	return string(s)
}

// doCLI runs the Spicetify actions. The jobs run on a worker; the call returns
// at once.
func (a *App) doCLI(action string, arg json.RawMessage) error {
	if a.d.CLI == nil {
		return errNoCLI
	}
	if !a.d.Store.Get().SpicetifyOn() {
		return errPickSpicetify
	}
	switch action {
	case "cliInstall":
		var p struct {
			Marketplace bool `json:"marketplace"`
		}
		if len(arg) > 0 && string(arg) != "null" {
			if err := json.Unmarshal(arg, &p); err != nil {
				return errors.New("cliInstall needs {\"marketplace\": true or false}")
			}
		}
		return a.startCLIJob(cliSpec{kind: cliJobInstall, marketplace: p.Marketplace}, false)
	case "cliUpdate":
		return a.startCLIJob(cliSpec{kind: cliJobUpdate}, false)
	case "cliApply":
		return a.startCLIJob(cliSpec{kind: cliJobApply}, false)
	case "cliMarketplace":
		return a.startCLIJob(cliSpec{kind: cliJobMarketplace}, false)
	case "cliRemove":
		return a.startCLIJob(cliSpec{kind: cliJobRemove}, false)
	case "cliRegister":
		return a.startCLIJob(cliSpec{kind: cliJobRegister}, false)
	case "cliUnregister":
		return a.startCLIJob(cliSpec{kind: cliJobUnregister}, false)
	default: // cliRetry
		spec, done, err := a.retrySpec()
		if err != nil || done {
			return err
		}
		return a.startCLIJob(spec, false)
	}
}

// retrySpec decides what "Try again" does when it is pressed, from what is on
// disk now and not by repeating the failed action: a failed job may have got
// as far as unpacking Spicetify, so the same job would be refused. done is true
// when there is nothing left to do and the failure was only cleared.
func (a *App) retrySpec() (spec cliSpec, done bool, err error) {
	cfg := a.d.Store.Get()
	now := a.d.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	c := &a.cli
	if c.fail == nil || c.job {
		return spec, false, errors.New(msgNothingToRetr)
	}
	install := cliSpec{kind: cliJobInstall, marketplace: c.last.marketplace && c.last.kind == cliJobInstall}
	base := a.cliBaseLocked(cfg, now)
	switch {
	case c.last.kind == cliJobRemove:
		if c.kind == "" {
			c.fail, c.forceRead = nil, true // it was removed after all
			return spec, true, nil
		}
		return cliSpec{kind: cliJobRemove}, false, nil
	case c.last.kind == cliJobUnregister:
		// Only an unregister is repeated, and only while there is still something
		// of the extension to take out; otherwise it was done after all.
		if c.kind != "" && (c.registered || a.spotInstalled) {
			return cliSpec{kind: cliJobUnregister}, false, nil
		}
		c.fail, c.forceRead = nil, true
		return spec, true, nil
	case c.kind == "":
		// Spicetify is gone. Only a failed install is started again; nothing
		// else may turn into an install the player did not ask for.
		if c.last.kind == cliJobInstall {
			return install, false, nil
		}
		c.fail, c.forceRead = nil, true
		return spec, true, nil
	case !c.registered && (c.last.kind == cliJobInstall || c.last.kind == cliJobRegister):
		return cliSpec{kind: cliJobRegister}, false, nil
	case c.last.kind == cliJobMarketplace || (c.last.kind == cliJobInstall && c.last.marketplace && c.failStep == spicetifycli.StepMarketplace):
		return cliSpec{kind: cliJobMarketplace}, false, nil
	case c.last.kind == cliJobUpdate && c.failStep != spicetifycli.StepApply && base == cliUpdateAvailable && c.kind == cliManaged:
		return cliSpec{kind: cliJobUpdate}, false, nil
	}
	return cliSpec{kind: cliJobApply}, false, nil
}

var errNoCLI = errors.New("Spicetify cannot be installed from this build")

func (a *App) setNotifications(arg json.RawMessage) error {
	var on bool
	if err := json.Unmarshal(arg, &on); err != nil {
		return errors.New("setNotifications needs true or false")
	}
	_, err := a.d.Store.Update(func(c *config.Config) { c.NotificationsOff = !on })
	return err
}

func (a *App) setSpicetifyAutoUpdate(arg json.RawMessage) error {
	a.modeMu.Lock()
	defer a.modeMu.Unlock()
	if !a.d.Store.Get().SpicetifyOn() {
		return errPickSpicetify
	}
	var on bool
	if err := json.Unmarshal(arg, &on); err != nil {
		return errors.New("setSpicetifyAutoUpdate needs true or false")
	}
	_, err := a.d.Store.Update(func(c *config.Config) { c.SpicetifyAutoUpdate = on })
	return err
}
