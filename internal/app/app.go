// Package app is the logic between the settings window and the rest of the
// companion. It produces one JSON-ready Snapshot and accepts named actions.
// It has no UI and makes no OS calls of its own: every dependency is injected
// through Deps, and nothing here imports a Win32, tray, capture or UI package.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

// Autostart reads and changes the start-with-Windows setting.
type Autostart interface {
	Enabled() (bool, error)
	Set(on bool) error
}

// Deps are the App's collaborators; tests fake all of them. Log, Notify,
// WindowOpen, Now, Status, Restart, Quit, OpenLog and RemoveAll may be nil.
type Deps struct {
	Store   *config.Store
	Version string
	// AddonVersion is the version of the addons this build ships; it is older
	// than Version when the newest releases changed only the companion.
	AddonVersion string
	Status       func() engine.Status
	// Detect returns the game folder to use for a configuration.
	Detect   func(config.Config) (root string, ok bool)
	Validate func(root string) error
	AddonDir func(root string) (string, error)
	Inspect  func(addonDir string) addon.State
	// Install puts the WoWify addon into mainDir and the Full Player into fullDir
	// from the archives, as one part. See addon.InstallAddons.
	Install func(mainDir, fullDir string, zipPaths ...string) (addon.InstallResult, error)
	Latest  func(ctx context.Context) (update.Release, error)
	// LatestAddon looks up the release that carries the addon archives. It
	// answers update.ErrSameSource, without a request, when they are published
	// with the companion; nil means the same.
	LatestAddon func(ctx context.Context) (update.Release, error)
	Fetch       func(ctx context.Context, r update.Release, dir string, p update.Progress) (exe, zip string, err error)
	Swap        func(newExe string, args []string) error
	Writable    func() error
	Autostart   Autostart
	PickFolder  func(start string) (string, bool)
	OpenLog     func() error
	Restart     func() // the engine picks up folder, music app and capture method
	// PicturesChanged is called after the keep-pictures setting was stored.
	// Nil does nothing.
	PicturesChanged func()
	Quit            func() // after a successful swap
	// Notify sends a Windows notification; page is the window page a click on
	// it opens.
	Notify     func(title, text, page string)
	WindowOpen func() bool
	Now        func() time.Time
	TempDir    func() (string, error)
	// RemoveAll deletes a directory made by TempDir. Nil leaves it alone.
	RemoveAll func(dir string) error
	Log       func(string, ...any)
	// Spotify is the optional Spicetify link. Nil means the feature is absent.
	Spotify SpotifyLink
	// Account is the optional Spotify account connection. Nil means absent.
	Account SpotifyAccount
	// Direct is the optional direct Spotify connection. Nil means absent.
	Direct DirectLink
	// CLI is the optional means to install, update, re-apply and remove the
	// Spicetify program. Nil means the feature is absent.
	CLI SpicetifyCLI
	// PlayingKnown reports whether any music source is playing and whether that
	// answer is positive evidence: known is false when the state cannot be told
	// or the sources disagree. It may block, so it is only called on workers.
	// Nil means never known, so nothing automatic runs.
	PlayingKnown func() (playing, known bool)
	// SpotifyAppRunning reports whether the Windows media session says the
	// Spotify app is running. It must be cheap. Nil means no.
	SpotifyAppRunning func() bool
	// Playing reports whether any music source is playing. It may block, so it
	// is only called on workers. Nil means unknown, which counts as not
	// playing.
	Playing func() bool
	// OpenURL opens a page in the default browser. It is only ever given
	// the one fixed address the account section links to. Nil for none.
	OpenURL func(url string) error
	// Trim is called when a download has finished and its memory could be
	// returned to the system. It must not block. Nil for none.
	Trim func()
	// The Full Player comes with the addon. FullPlayerDir returns its folder for a
	// game folder and InspectFull reads it, so the addon's row can tell when the
	// two are of different versions.
	FullPlayerDir func(root string) (string, error)
	InspectFull   func(dir string) addon.State
	// FetchAsset downloads the one release archive called name into dir, checked
	// against the release's signed checksums.
	FetchAsset func(ctx context.Context, r update.Release, name, dir string, p update.Progress) (string, error)
}

// Toast is the one short message the window may show at a time. Action, when
// set, is a named action the page runs when the label is clicked.
type Toast struct {
	Text   string `json:"text"`
	Action string `json:"action"`
	Label  string `json:"label"`
}

// Snapshot is everything the page renders.
type Snapshot struct {
	Version   string `json:"version"`
	Page      string `json:"page"` // "setup" until SetupDone, then the last page asked for
	SetupDone bool   `json:"setupDone"`
	Headline  string `json:"headline"`
	Sub       string `json:"sub"`
	Flowing   bool   `json:"flowing"` // linked with a title: the background drifts
	Game      struct {
		Folder string `json:"folder"`
		Found  bool   `json:"found"`
		Error  string `json:"error"`
	} `json:"game"`
	Addon struct {
		State   string `json:"state"` // missing|ok|older|newer|dev|unknown
		Version string `json:"version"`
		Hint    string `json:"hint"`
	} `json:"addon"`
	// Notice is set when the installed addon and the one this companion was
	// built with are out of step; "" otherwise.
	Notice   string `json:"notice"`
	Linked   bool   `json:"linked"`
	LinkHint string `json:"linkHint"`
	Settings struct {
		MusicApp   string `json:"musicApp"`
		Autostart  bool   `json:"autostart"`
		Appearance string `json:"appearance"`
		Capture    string `json:"capture"`
		// OnlineLyrics lets the companion look lyrics up on lrclib.net.
		OnlineLyrics bool `json:"onlineLyrics"`
		// KeepPictures is whether pictures are kept on disk between runs.
		KeepPictures bool `json:"keepPictures"`
		// Notifications is whether Windows notifications are sent.
		Notifications bool `json:"notifications"`
		// SpicetifyAutoUpdate lets Spicetify be updated while nothing plays.
		SpicetifyAutoUpdate bool `json:"spicetifyAutoUpdate"`
	} `json:"settings"`
	// Parts is what each of the three updatable parts shows.
	Parts  Parts `json:"parts"`
	Update struct {
		State        UpdateState `json:"state"`
		Version      string      `json:"version"`
		Notes        string      `json:"notes"`
		Done         int64       `json:"done"`
		Total        int64       `json:"total"`
		Error        string      `json:"error"`
		PageURL      string      `json:"pageUrl"`
		NeedsConfirm bool        `json:"needsConfirm"`
		// ConfirmFor is what the question is about while NeedsConfirm: "companion"
		// for the companion's own update, "all" for Update all. Otherwise "".
		ConfirmFor string `json:"confirmFor"`
		// AllParts are the parts Update all would run, in run order. It holds two
		// or more, or is empty: the page shows the button when it is not.
		AllParts []string `json:"allParts"`
		// ConfirmText is the whole question the page shows while NeedsConfirm:
		// what going on interrupts, then "Update anyway?".
		ConfirmText string `json:"confirmText"`
		// RestartNote says when the companion restarts, while the companion's own
		// update is offered or running; "" otherwise.
		RestartNote string `json:"restartNote"`
	} `json:"update"`
	Spotify SpotifyView `json:"spotify"`
	Direct  DirectView  `json:"direct"`
	Account AccountView `json:"account"`
	Toast   *Toast      `json:"toast"`
	// SpotifyMark is true while the Spotify tab has something to say: in
	// Spicetify mode, Spicetify needs applying again, or has an update that the
	// player has to start.
	SpotifyMark bool `json:"spotifyMark"`
}

const (
	notesLimit      = 4000
	refreshOpen     = 5 * time.Second
	refreshIdle     = time.Minute
	workDeadline    = 10 * time.Minute
	hintChooseGame  = "Choose the game folder first"
	hintDev         = "Development install. " + brand.Name + " will not change it"
	hintOlder       = "The WoWify addon is older than this companion. Some things may not work until it is updated."
	hintNewer       = "The WoWify addon is newer than this companion. Update the companion."
	hintReload      = "Type /reload in game"
	hintRestart     = "Restart the game to load the new files"
	hintNoUpdates   = "Updates are not set up in this build"
	subSetup        = "Three steps. The last one happens by itself when the game is open."
	errAlreadyBusy  = "Already working"
	musicSpotify    = "spotify"
	captureScreen   = "screen"
	capturePrintWin = "printwindow"
)

// App holds the window's state. One mutex guards all of it; the mutex is never
// held while a dependency that does I/O runs.
type App struct {
	d  Deps
	wg sync.WaitGroup // every goroutine the App starts; see wait

	refreshMu sync.Mutex // serialises refresh so the newest read wins
	// Locks that may be held together are taken in this order: modeMu, directSwitch,
	// spotMu, mu. accMu is taken on its own, or with modeMu taken and released while it is held; nothing takes accMu while holding modeMu.
	modeMu sync.Mutex // guards the Spotify mode: a switch and every mode-gated action
	spotMu sync.Mutex // one Spotify action at a time; never held with mu
	accMu  sync.Mutex // one account action at a time; never held with mu

	mu sync.Mutex
	// Cache of slow reads, filled by refresh.
	root     string
	rootOK   bool
	addonDir string
	ast      addon.State
	// The Full Player's folder and what refresh found there; read whenever a game
	// folder is known.
	fullDir string
	fullSt  addon.State
	// The addon's job, shown on its row; the companion's row reads upd.
	addonJob    partJob
	autostart   bool
	refreshedAt time.Time
	refreshing  bool
	savingSetup bool
	// Spicetify's folder and extension file, read by refresh.
	spotFound, spotInstalled, spotCurrent bool
	// Spicetify itself: what refresh read and what its jobs are doing.
	cli cliState

	page         string
	folderErr    string
	installHint  string
	toast        *Toast
	toastVersion string // release version the current toast announces, if any
	dismissed    string // release version whose toast the user closed
	notified     string // release version a notification was sent for

	busy      bool
	upd       updateState
	nextCheck time.Time

	// The direct Spotify connection's automatic reopening.
	directOpening  int           // Open calls the App has running
	directChecking bool          // a look for a Spotify to reopen is running
	directCheckAt  time.Time     // not looked at before this
	directRetryAt  time.Time     // no automatic reopening before this, after a failure
	autoPlayCheck  bool          // the automatic update is asking whether music plays
	directSwitch   sync.Mutex    // the switch and the link are changed together
	directTail     chan struct{} // closed when the last queued direct job has finished
}

// UpdateState is where the app is with a newer release. The values are the
// strings the page reads.
type UpdateState string

const (
	updUnconfigured UpdateState = "unconfigured"
	updIdle         UpdateState = "idle"
	updChecking     UpdateState = "checking"
	updAvailable    UpdateState = "available"
	updDownloading  UpdateState = "downloading"
	updInstalling   UpdateState = "installing"
	updFailed       UpdateState = "failed"
	updNotWritable  UpdateState = "notWritable"
)

type updateState struct {
	state UpdateState
	rel   *update.Release
	// addonRel is the newest release of the repository that carries the addon
	// archives, kept only while split is true (that repository is not the
	// companion's own). Otherwise rel carries the addons too: see addonRelLocked.
	addonRel *update.Release
	split    bool
	// addonErr says the last lookup of addonRel failed, so a row can tell why it
	// knows no release.
	addonErr bool
	// noFullFor is the addon version of a release whose install left the Full
	// Player as it was: that release carries none, so it is not offered again
	// only to put the Full Player in place.
	noFullFor    string
	done, total  int64
	err          string
	needsConfirm bool
	// confirmAll says the open question is for Update all, not for the
	// companion's own update.
	confirmAll bool
}

// New returns an App and reads the slow state once.
func New(d Deps) *App {
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	if d.Notify == nil {
		d.Notify = func(string, string, string) {}
	}
	if d.WindowOpen == nil {
		d.WindowOpen = func() bool { return false }
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Status == nil {
		d.Status = func() engine.Status { return engine.Status{} }
	}
	if d.Restart == nil {
		d.Restart = func() {}
	}
	if d.Quit == nil {
		d.Quit = func() {}
	}
	if d.OpenLog == nil {
		d.OpenLog = func() error { return errors.New("the log cannot be opened") }
	}
	if d.RemoveAll == nil {
		d.RemoveAll = func(string) error { return nil }
	}
	a := &App{d: d}
	a.upd.state = updIdle
	a.startSpotify()
	// Spicetify's own state is read by the first tick, not here, because it
	// runs a program.
	a.refreshWith(false)
	a.cli.forceRead = a.d.CLI != nil && a.d.Store.Get().SpicetifyOn()
	return a
}

// wait blocks until every goroutine the App started has finished. For tests.
func (a *App) wait() { a.wg.Wait() }

// refresh re-reads the game folder, the addon folder and the autostart value.
// It does I/O, so it never runs under mu.
func (a *App) refresh() { a.refreshWith(true) }

// refreshWith is refresh; cli says whether Spicetify itself may be read too.
func (a *App) refreshWith(cli bool) {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	cfg := a.d.Store.Get()
	root, ok := a.d.Detect(cfg)
	var dir string
	var st addon.State
	if ok {
		if d, err := a.d.AddonDir(root); err == nil {
			dir = d
			st = a.d.Inspect(d)
		}
	}
	var fdir string
	var fst addon.State
	if ok && a.d.FullPlayerDir != nil && a.d.InspectFull != nil {
		if d, err := a.d.FullPlayerDir(root); err == nil {
			fdir = d
			fst = a.d.InspectFull(d)
		}
	}
	var on bool
	var onErr error
	if a.d.Autostart != nil {
		on, onErr = a.d.Autostart.Enabled()
	}
	// Spicetify's folder, its extension file and the program itself are looked at
	// only in Spicetify mode.
	spiceOn := cfg.SpicetifyOn()
	var found, present, current bool
	if l := a.d.Spotify; l != nil && spiceOn {
		found = l.Found()
		present, current = l.Installed()
	}
	now := a.d.Now()
	var rd cliRead
	var running bool
	if cli && a.d.CLI != nil && spiceOn {
		rd = a.readCLI(now)
		running = a.d.SpotifyAppRunning != nil && a.d.SpotifyAppRunning()
	}
	a.mu.Lock()
	if rd.read {
		c := &a.cli
		c.known, c.forceRead, c.pageRead, c.readAt, c.fp = true, false, false, now, rd.fp
		c.kind, c.version, c.spotifyApp, c.registered, c.dataKept = rd.kind, rd.version, rd.spotifyApp, rd.registered, rd.dataKept
	}
	if cli && a.d.CLI != nil && spiceOn {
		a.cli.spotRunning = running
	}
	a.spotFound, a.spotInstalled, a.spotCurrent = found, present, current
	a.root, a.rootOK, a.addonDir, a.ast = root, ok, dir, st
	a.fullDir, a.fullSt = fdir, fst
	if onErr == nil {
		a.autostart = on
	}
	a.refreshedAt = now
	a.mu.Unlock()
}

// Refresh re-reads the slow state. The Spotify connection calls it when its
// sign-in state changes.
func (a *App) Refresh() { a.refresh() }

// UpdateAvailable reports whether a newer release is known and not yet being
// installed.
func (a *App) UpdateAvailable() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.upd.state == updAvailable
}

// Snapshot returns the current state. It reads cached values only (plus
// Status, Store.Get and WindowOpen, which are cheap), so it never waits on I/O.
func (a *App) Snapshot() Snapshot {
	st := a.d.Status()
	cfg := a.d.Store.Get()
	var acc AccountStatus
	if a.d.Account != nil {
		acc = a.d.Account.Status()
	}
	var spotSt spicetify.Status
	var spotRunning bool
	if l := a.d.Spotify; l != nil && cfg.SpicetifyOn() {
		spotRunning = l.Running()
		spotSt = l.Status()
	}
	direct := directView(cfg, a.d.Direct)
	a.mu.Lock()
	defer a.mu.Unlock()

	var s Snapshot
	linked := st.Phase == engine.Linked
	s.Version = a.d.Version
	s.SetupDone = cfg.SetupDone || linked
	s.Linked = linked
	s.Flowing = linked && st.Title != ""
	s.Page = a.pageLocked(s.SetupDone)
	s.Headline, s.Sub = headline(st, s.SetupDone, a.folderErr)

	switch {
	case cfg.WowDir != "":
		s.Game.Folder = cfg.WowDir
		s.Game.Found = a.rootOK && a.root == cfg.WowDir
	default:
		s.Game.Folder = a.root
		s.Game.Found = a.rootOK
	}
	s.Game.Error = a.folderErr

	s.Addon.State, s.Addon.Version, s.Addon.Hint = a.addonViewLocked()
	s.Notice = noticeFor(s.Addon.State, s.Addon.Hint)
	if a.installHint != "" {
		s.Addon.Hint = a.installHint
	}
	if st.ReloadNeeded {
		s.LinkHint = hintReload
	}

	s.Settings.MusicApp = musicSpotify
	if strings.EqualFold(strings.TrimSpace(cfg.PreferredApp), media.AnyApp) {
		s.Settings.MusicApp = media.AnyApp
	}
	s.Settings.Autostart = a.autostart
	s.Settings.OnlineLyrics = cfg.OnlineLyrics
	s.Settings.KeepPictures = !cfg.NoPictureCache
	s.Settings.Notifications = cfg.Notifications()
	s.Settings.SpicetifyAutoUpdate = cfg.SpicetifyAutoUpdate
	s.Parts = a.partsLocked(cfg)
	s.Settings.Appearance = config.NormalAppearance(cfg.Appearance)
	s.Settings.Capture = captureScreen
	if cfg.CaptureMethod == capturePrintWin {
		s.Settings.Capture = capturePrintWin
	}

	u := &s.Update
	u.State = a.upd.state
	u.Done, u.Total = a.upd.done, a.upd.total
	u.Error = a.upd.err
	if r := a.upd.rel; r != nil && u.State != updUnconfigured && u.State != updIdle && u.State != updChecking {
		u.Version = r.Version
		u.Notes = truncate(r.Notes, notesLimit)
	}
	if r := a.upd.rel; r != nil && u.State != updUnconfigured {
		u.PageURL = r.PageURL
	}
	closesSpotify := a.closesSpotify(cfg)
	u.NeedsConfirm = a.upd.needsConfirm && (linked || closesSpotify)
	all := a.allPlanLocked()
	if u.NeedsConfirm {
		u.ConfirmFor = string(partCompanion)
		if a.upd.confirmAll {
			u.ConfirmFor = "all"
		}
		spotifyNote := ""
		if closesSpotify {
			spotifyNote = msgSpotifyWillClose
		}
		u.ConfirmText = confirmText(u.ConfirmFor, linked, spotifyNote, slices.ContainsFunc(all, isAddonPart))
	}
	switch {
	case a.runningLocked(partCompanion):
		u.RestartNote = msgRestartRunning
	case a.planLocked(partCompanion).action == actionUpdate:
		u.RestartNote = msgRestartOffered
	}
	u.AllParts = []string{}
	if len(all) >= 2 {
		for _, p := range all {
			u.AllParts = append(u.AllParts, string(p))
		}
	}

	s.Spotify = a.spotifyView(cfg, spotSt, spotRunning)
	s.Spotify.CLI, s.SpotifyMark = a.cliViewLocked(cfg, a.d.Now())
	s.SpotifyMark = s.SpotifyMark && cfg.SpicetifyOn()
	s.Direct = direct
	s.Account = accountView(acc, cfg)

	if a.toast != nil {
		t := *a.toast
		s.Toast = &t
	}
	return s
}

const (
	msgRestartOffered  = "The companion restarts when it is updated."
	msgRestartRunning  = "The companion restarts when this is done."
	msgLinkedCompanion = `The game is linked. Updating the companion restarts it, so the player shows "not connected" for a few seconds.`
	// Update all asks about the companion's restart. When an addon is in the run
	// the page afterwards says whether /reload or a restart of the game is needed;
	// that is only known once the files are in place.
	msgLinkedAllCompanionOnly = `The game is linked. Updating all restarts the companion, so the player shows "not connected" for a few seconds.`
	msgLinkedAll              = msgLinkedAllCompanionOnly + ` Afterwards the Updates page says whether to type /reload or restart the game.`
)

// confirmText is the question asked before an update that closes the game link
// or Spotify: what it interrupts, then the question. confirmFor is
// Update.ConfirmFor; addons says an addon is in the run Update all asks about.
func confirmText(confirmFor string, linked bool, spotifyNote string, addons bool) string {
	var parts []string
	if linked || spotifyNote == "" {
		switch {
		case confirmFor == "all" && addons:
			parts = append(parts, msgLinkedAll)
		case confirmFor == "all":
			parts = append(parts, msgLinkedAllCompanionOnly)
		default:
			parts = append(parts, msgLinkedCompanion)
		}
	}
	if spotifyNote != "" {
		parts = append(parts, spotifyNote)
	}
	return strings.Join(append(parts, "Update anyway?"), " ")
}

func (a *App) pageLocked(setupDone bool) string {
	if !setupDone && a.page != "setup" {
		return "setup"
	}
	if a.page == "" {
		return "settings"
	}
	return a.page
}

func headline(st engine.Status, setupDone bool, folderErr string) (head, sub string) {
	switch {
	case st.Phase == engine.Linked && st.Title != "":
		if st.Artist != "" {
			return st.Artist + " - " + st.Title, "Linked. Playing"
		}
		return st.Title, "Linked. Playing"
	case st.Phase == engine.Linked:
		return "Nothing playing", "Linked"
	case !setupDone:
		return "Set up WoWify", subSetup
	case st.Phase == engine.Stopped:
		return "The link is not running", "See the log for the reason"
	}
	switch st.Phase {
	case engine.Listening:
		return "Waiting for the addon", "Type /reload in game if this persists"
	case engine.NoAddon:
		if folderErr != "" {
			return "Set up WoWify", folderErr
		}
		return "Waiting for the WoWify addon", "It is not in the game's AddOns folder yet"
	default:
		return "Waiting for World of Warcraft", "Start the game"
	}
}

func (a *App) addonViewLocked() (state, version, hint string) {
	if a.addonDir == "" {
		return "missing", "", hintChooseGame
	}
	if !a.ast.Installed {
		return "missing", "", ""
	}
	version = a.ast.Version
	if a.ast.Dev {
		return "dev", version, hintDev
	}
	if update.SeparateAddons() {
		// The addons have releases and version numbers of their own: comparing them
		// with the companion's says nothing.
		return "unknown", version, ""
	}
	switch addon.MatchVersions(a.d.AddonVersion, version) {
	case addon.MatchSame:
		return "ok", version, ""
	case addon.AddonOlder:
		return "older", version, hintOlder
	case addon.AddonNewer:
		return "newer", version, hintNewer
	default:
		return "unknown", version, ""
	}
}

// AddonNotice is the sentence for the window and the tray when the installed
// addon is older or newer than the one this companion was built with, and ""
// otherwise (a development copy, an unreadable version, none installed).
func (a *App) AddonNotice() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.noticeLocked()
}

func (a *App) noticeLocked() string {
	state, _, hint := a.addonViewLocked()
	return noticeFor(state, hint)
}

// noticeFor is the notice of an addon view: its hint when the addon is out of
// step with this companion, "" otherwise.
func noticeFor(state, hint string) string {
	switch state {
	case "older", "newer":
		return hint
	}
	return ""
}

// Do runs a named action. Long work starts on a goroutine and Do returns at
// once; a second long request while one runs is refused.
func (a *App) Do(action string, arg json.RawMessage) error {
	switch action {
	case "setFolder":
		var p string
		if err := json.Unmarshal(arg, &p); err != nil {
			return errors.New("setFolder needs a folder path")
		}
		return a.setFolder(p)
	case "pickFolder":
		return a.pickFolder()
	case "installAddon":
		return a.startPart(partAddon, false)
	case "installAddonMyself":
		return a.installAddonMyself()
	case "updatePart":
		var name string
		if err := json.Unmarshal(arg, &name); err != nil {
			return errors.New("updatePart needs a part name")
		}
		switch p := part(name); p {
		case partCompanion, partAddon:
			return a.startPart(p, false)
		}
		return fmt.Errorf("unknown part %q", name)
	case "setMusicApp":
		var v string
		if err := json.Unmarshal(arg, &v); err != nil {
			return errors.New("setMusicApp needs a value")
		}
		switch v {
		case musicSpotify:
			return a.saveAndRestart(func(c *config.Config) { c.PreferredApp = "" })
		case media.AnyApp:
			return a.saveAndRestart(func(c *config.Config) { c.PreferredApp = media.AnyApp })
		}
		return fmt.Errorf("unknown music app %q", v)
	case "setCapture":
		var v string
		if err := json.Unmarshal(arg, &v); err != nil {
			return errors.New("setCapture needs a value")
		}
		if v != captureScreen && v != capturePrintWin {
			return fmt.Errorf("unknown capture method %q", v)
		}
		return a.saveAndRestart(func(c *config.Config) { c.CaptureMethod = v })
	case "setAppearance":
		var v string
		if err := json.Unmarshal(arg, &v); err != nil {
			return errors.New("setAppearance needs a value")
		}
		v = strings.ToLower(strings.TrimSpace(v))
		if v != "system" && v != "night" && v != "day" {
			return fmt.Errorf("unknown appearance %q", v)
		}
		_, err := a.d.Store.Update(func(c *config.Config) { c.Appearance = config.NormalAppearance(v) })
		return err
	case "setAutostart":
		var on bool
		if err := json.Unmarshal(arg, &on); err != nil {
			return errors.New("setAutostart needs true or false")
		}
		return a.setAutostart(on)
	case "setPartAutoUpdate":
		var req struct {
			Part string `json:"part"`
			On   *bool  `json:"on"`
		}
		if err := json.Unmarshal(arg, &req); err != nil || req.On == nil {
			return errors.New("setPartAutoUpdate needs a part and true or false")
		}
		on := *req.On
		var set func(*config.Config)
		switch part(req.Part) {
		case partCompanion:
			set = func(c *config.Config) { c.AutoUpdate = on }
		case partAddon:
			set = func(c *config.Config) { c.AutoUpdateAddon = on }
		default:
			return fmt.Errorf("unknown part %q", req.Part)
		}
		_, err := a.d.Store.Update(set)
		return err
	case "setOnlineLyrics":
		var on bool
		if err := json.Unmarshal(arg, &on); err != nil {
			return errors.New("setOnlineLyrics needs true or false")
		}
		// No restart: the lyrics layer reads the setting when it needs it.
		_, err := a.d.Store.Update(func(c *config.Config) { c.OnlineLyrics = on })
		return err
	case "setKeepPictures":
		var on bool
		if err := json.Unmarshal(arg, &on); err != nil {
			return errors.New("setKeepPictures needs true or false")
		}
		// No restart: the picture folder is asked about the setting at each use.
		if _, err := a.d.Store.Update(func(c *config.Config) { c.NoPictureCache = !on }); err != nil {
			return err
		}
		if a.d.PicturesChanged != nil {
			a.d.PicturesChanged()
		}
		return nil
	case "setSpotifyMode":
		return a.setSpotifyMode(arg)
	case "installExtension", "removeExtension", "forgetExtension":
		return a.doSpotify(action, arg)
	case "cliInstall", "cliUpdate", "cliApply", "cliMarketplace", "cliRemove", "cliRegister", "cliUnregister", "cliRetry":
		return a.doCLI(action, arg)
	case "setNotifications":
		return a.setNotifications(arg)
	case "setSpicetifyAutoUpdate":
		return a.setSpicetifyAutoUpdate(arg)
	case "setSpotifyDirect", "directReopen", "setSpotifyDirectAutoReopen":
		return a.doDirect(action, arg)
	case "accountBegin", "accountCancel", "accountDisconnect", "accountFollow", "accountOpenDeveloperSite":
		return a.doAccount(action, arg)
	case "checkUpdate":
		return a.startCheck(true)
	case "startUpdate":
		return a.startUpdate(false)
	case "updateAll":
		return a.startAll(false)
	case "confirmUpdate":
		a.mu.Lock()
		all, open := a.upd.confirmAll, a.upd.needsConfirm
		busy := a.busy
		a.mu.Unlock()
		if busy {
			return errors.New(errAlreadyBusy)
		}
		if !open {
			return errors.New("There is nothing to confirm")
		}
		if all {
			return a.startAll(true)
		}
		return a.startUpdate(true)
	case "dismissToast":
		a.mu.Lock()
		if a.toast != nil && a.toastVersion != "" {
			a.dismissed = a.toastVersion
		}
		a.toast, a.toastVersion = nil, ""
		a.mu.Unlock()
		return nil
	case "showPage":
		var p string
		if err := json.Unmarshal(arg, &p); err != nil {
			return errors.New("showPage needs a page name")
		}
		if p != "settings" && p != pageSpotify && p != pageUpdates && p != "setup" {
			return fmt.Errorf("unknown page %q", p)
		}
		a.mu.Lock()
		a.page = p
		a.clearConfirmLocked()
		a.mu.Unlock()
		if p == pageSpotify && a.d.CLI != nil && a.d.Store.Get().SpicetifyOn() {
			// The page that shows what Spicetify has, in Spicetify mode: look at it
			// again, but not more than once a minute, and ask for its newest release.
			a.mu.Lock()
			a.cli.pageRead = true
			a.mu.Unlock()
			a.spawn(a.refresh)
			a.cliCheckLatest(true)
		}
		return nil
	case "openLog":
		return a.d.OpenLog()
	}
	return fmt.Errorf("unknown action %q", action)
}

// installAddonMyself finishes setup for a player who gets the addon elsewhere.
// It downloads and installs nothing; it needs a known game folder so that the
// companion has somewhere to wait for the addon.
func (a *App) installAddonMyself() error {
	a.mu.Lock()
	ok := a.rootOK
	a.mu.Unlock()
	if !ok {
		return errors.New(hintChooseGame)
	}
	if _, err := a.d.Store.Update(func(c *config.Config) { c.SetupDone = true }); err != nil {
		return err
	}
	a.mu.Lock()
	a.page = "settings"
	a.clearConfirmLocked()
	a.mu.Unlock()
	return nil
}

func (a *App) saveAndRestart(fn func(*config.Config)) error {
	if _, err := a.d.Store.Update(fn); err != nil {
		return err
	}
	a.d.Restart()
	return nil
}

func (a *App) setFolder(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("no folder given")
	}
	if err := a.d.Validate(path); err != nil {
		a.mu.Lock()
		a.folderErr = errText(err)
		a.mu.Unlock()
		return nil
	}
	if _, err := a.d.Store.Update(func(c *config.Config) { c.WowDir = path }); err != nil {
		a.mu.Lock()
		a.folderErr = errText(err)
		a.mu.Unlock()
		return err
	}
	a.mu.Lock()
	a.folderErr = ""
	a.installHint = ""
	a.mu.Unlock()
	a.d.Restart()
	a.refresh()
	return nil
}

func (a *App) pickFolder() error {
	start := a.d.Store.Get().WowDir
	if start == "" {
		a.mu.Lock()
		start = a.root
		a.mu.Unlock()
	}
	p, ok := a.d.PickFolder(start)
	if !ok {
		return nil
	}
	return a.setFolder(p)
}

func (a *App) setAutostart(on bool) error {
	if a.d.Autostart == nil {
		return errors.New("start with Windows is not available")
	}
	err := a.d.Autostart.Set(on)
	a.refresh()
	return err
}

// errText is an error's text with a capital first letter and a final period.
func errText(err error) string {
	s := strings.TrimSpace(err.Error())
	if s == "" {
		return "Something went wrong."
	}
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if last := s[len(s)-1]; last != '.' && last != '!' && last != '?' {
		s += "."
	}
	return s
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
