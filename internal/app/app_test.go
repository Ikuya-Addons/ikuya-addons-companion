package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

// fake is the shared set of fake dependencies. Fields are set by a test before
// it acts and read after app.wait(); calls is recorded under mu.
type fake struct {
	mu    sync.Mutex
	calls []string

	status      engine.Status
	root        string
	rootOK      bool
	validateErr error
	addonState  addon.State
	installRes  addon.InstallResult
	installErr  error
	installGate chan struct{} // when set, Install waits for it to close
	latest      update.Release
	latestErr   error
	tempErr     error
	latestPanic bool
	latestGate  chan struct{} // when set, Latest waits for it to close
	fetchErr    error
	fetchGate   chan struct{} // when set, Fetch waits for it to close
	fetchPanic  bool
	fetchProg   [][2]int64
	writableErr error
	swapErr     error
	autostart   bool
	autoSetErr  error
	picked      string
	pickedOK    bool
	windowOpen  bool
	now         time.Time

	restarts        int
	picturesChanged int
	quits           int
	notifies        []string
	// notifyPages is the page each notification opens, in step with notifies.
	notifyPages    []string
	removed        []string
	swapArgs       []string
	fetchSkipAddon bool // the last Fetch was asked to leave out the addon archive
	installs       []string
	// installFullDirs is the Full Player folder each Install was given.
	installFullDirs []string

	// fullState is what the Full Player's folder reads as.
	fullState  addon.State
	assetErr   error             // FetchAsset fails
	assetErrAt int               // when set, only the call with this number (from 1) fails
	assetGate  chan struct{}     // when set, FetchAsset waits for it to close
	assetPanic bool              // FetchAsset panics
	assetNames []string          // the archives FetchAsset was asked for, in order
	assetRels  []string          // the version of the release each of them came from
	contexts   []context.Context // the context of each Fetch and FetchAsset call, in order
	progressed chan struct{}     // when set, Fetch signals it once its progress is reported

	// installNoEffect makes Install succeed without changing what Inspect reads,
	// as when something else puts the old files back.
	installNoEffect bool
	// installVersion, when set, is the version an install leaves behind.
	installVersion string
	// installLeavesFull makes Install leave the Full Player's folder as it was,
	// as a one-folder archive does.
	installLeavesFull bool
}

// withFullAsset makes the cached release carry a Full Player archive of its own,
// as a release in the old shape does.
func (f *fake) withFullAsset() {
	if f.latest.Assets == nil {
		f.latest.Assets = map[string]string{}
	}
	f.latest.Assets["WoWify_FullPlayer-"+f.latest.AddonVersion+".zip"] = "https://example.test/fp.zip"
}

func (f *fake) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

// installedVersion is what an install of the addon leaves in the folder: the
// version of the release that carries the addons. A test whose addons come from
// another release sets installVersion.
func (f *fake) installedVersion() string {
	if f.installVersion != "" {
		return f.installVersion
	}
	return f.latest.AddonVersion
}

// withAddonAsset makes the cached release carry the WoWify addon archive.
func (f *fake) withAddonAsset() {
	if f.latest.Assets == nil {
		f.latest.Assets = map[string]string{}
	}
	f.latest.Assets["WoWify-"+f.latest.AddonVersion+".zip"] = "https://example.test/addon.zip"
}

// noteContext records the context a download ran under. f.mu is held.
func (f *fake) noteContext(ctx context.Context) {
	f.contexts = append(f.contexts, ctx)
}

func (f *fake) rec(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fake) count(s string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == s {
			n++
		}
	}
	return n
}

func (f *fake) order() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

type fakeAutostart struct{ f *fake }

func (a fakeAutostart) Enabled() (bool, error) { return a.f.autostart, nil }
func (a fakeAutostart) Set(on bool) error {
	a.f.rec("Autostart")
	if a.f.autoSetErr != nil {
		return a.f.autoSetErr
	}
	a.f.autostart = on
	return nil
}

func newFake() *fake {
	return &fake{
		root:   `C:\Games\WoW`,
		rootOK: true,
		now:    time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC),
		latest: update.Release{Version: "2.0.0", AddonVersion: "2.0.0", Notes: "notes", PageURL: "https://example.test/r"},
	}
}

func (f *fake) deps(t *testing.T, cfg config.Config) Deps {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"), cfg)
	return Deps{
		Store:   store,
		Version: "1.0.0", AddonVersion: "1.0.0",
		Status: func() engine.Status { f.mu.Lock(); defer f.mu.Unlock(); return f.status },
		Detect: func(config.Config) (string, bool) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.root, f.rootOK
		},
		Validate: func(string) error { return f.validateErr },
		AddonDir: func(root string) (string, error) { return filepath.Join(root, "WoWify"), nil },
		Inspect: func(string) addon.State {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.addonState
		},
		Install: func(dir, fdir string, zips ...string) (addon.InstallResult, error) {
			f.rec("Install")
			if f.installGate != nil {
				<-f.installGate
			}
			f.mu.Lock()
			f.installs = append(f.installs, strings.Join(zips, "+")+"|"+dir)
			f.installFullDirs = append(f.installFullDirs, fdir)
			if f.installErr == nil && !f.installNoEffect {
				f.addonState = addon.State{Installed: true, Version: f.installedVersion()}
				if !f.installLeavesFull && !f.fullState.Dev {
					f.fullState = addon.State{Installed: true, Version: f.installedVersion()}
				}
			}
			f.mu.Unlock()
			return f.installRes, f.installErr
		},
		Latest: func(context.Context) (update.Release, error) {
			f.rec("Latest")
			if f.latestPanic {
				panic("boom")
			}
			if f.latestGate != nil {
				<-f.latestGate
			}
			return f.latest, f.latestErr
		},
		Fetch: func(ctx context.Context, rel update.Release, dir string, p update.Progress) (string, string, error) {
			f.rec("Fetch")
			f.mu.Lock()
			f.noteContext(ctx)
			f.fetchSkipAddon = rel.SkipAddon
			boom := f.fetchPanic
			f.mu.Unlock()
			if boom {
				panic("boom")
			}
			for _, pr := range f.fetchProg {
				p(pr[0], pr[1])
			}
			if f.progressed != nil {
				select {
				case f.progressed <- struct{}{}:
				default:
				}
			}
			if f.fetchGate != nil {
				<-f.fetchGate
			}
			return filepath.Join(dir, "new.exe"), filepath.Join(dir, "a.zip"), f.fetchErr
		},
		Swap: func(exe string, args []string) error {
			f.rec("Swap")
			f.mu.Lock()
			f.swapArgs = args
			f.mu.Unlock()
			return f.swapErr
		},
		Writable:        func() error { f.rec("Writable"); return f.writableErr },
		Autostart:       fakeAutostart{f},
		PickFolder:      func(string) (string, bool) { return f.picked, f.pickedOK },
		OpenLog:         func() error { f.rec("OpenLog"); return nil },
		Restart:         func() { f.mu.Lock(); f.restarts++; f.mu.Unlock() },
		PicturesChanged: func() { f.mu.Lock(); f.picturesChanged++; f.mu.Unlock() },
		Quit:            func() { f.rec("Quit"); f.mu.Lock(); f.quits++; f.mu.Unlock() },
		Notify: func(title, text, page string) {
			f.mu.Lock()
			f.notifies = append(f.notifies, title+"|"+text)
			f.notifyPages = append(f.notifyPages, page)
			f.mu.Unlock()
		},
		WindowOpen: func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.windowOpen },
		Now:        func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
		TempDir:    func() (string, error) { return `T:\tmp`, f.tempErr },
		RemoveAll: func(d string) error {
			f.rec("RemoveAll")
			f.mu.Lock()
			f.removed = append(f.removed, d)
			f.mu.Unlock()
			return nil
		},
		FullPlayerDir: func(root string) (string, error) {
			return filepath.Join(root, "WoWify_FullPlayer"), nil
		},
		InspectFull: func(string) addon.State {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.fullState
		},
		FetchAsset: func(ctx context.Context, rel update.Release, name, dir string, _ update.Progress) (string, error) {
			f.rec("FetchAsset")
			f.mu.Lock()
			f.noteContext(ctx)
			f.assetNames = append(f.assetNames, name)
			f.assetRels = append(f.assetRels, rel.Version)
			boom := f.assetPanic
			failing := f.assetErr
			if f.assetErrAt != 0 && len(f.assetNames) != f.assetErrAt {
				failing = nil
			}
			f.mu.Unlock()
			if boom {
				panic("boom")
			}
			if f.assetGate != nil {
				<-f.assetGate
			}
			return filepath.Join(dir, name), failing
		},
	}
}

func newApp(t *testing.T, f *fake, cfg config.Config) (*App, *config.Store) {
	t.Helper()
	d := f.deps(t, cfg)
	return New(d), d.Store
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func TestSetFolderRejectsInvalidAndKeepsConfig(t *testing.T) {
	f := newFake()
	f.validateErr = errors.New("that is not a World of Warcraft folder")
	a, store := newApp(t, f, config.Config{WowDir: `D:\Old`})
	if err := a.Do("setFolder", raw(`E:\Nope`)); err != nil {
		t.Fatal(err)
	}
	s := a.Snapshot()
	if s.Game.Error != "That is not a World of Warcraft folder." {
		t.Errorf("Game.Error = %q", s.Game.Error)
	}
	if got := store.Get().WowDir; got != `D:\Old` {
		t.Errorf("config changed to %q", got)
	}
	if f.restarts != 0 {
		t.Error("Restart called for an invalid folder")
	}
}

func TestSetFolderValidSavesAndRestarts(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	if err := a.Do("setFolder", raw(`E:\WoW`)); err != nil {
		t.Fatal(err)
	}
	if store.Get().WowDir != `E:\WoW` || f.restarts != 1 {
		t.Errorf("dir %q restarts %d", store.Get().WowDir, f.restarts)
	}
	if a.Snapshot().Game.Error != "" {
		t.Error("error not cleared")
	}
}

func TestGameFolderShowsDetectedSuggestion(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	s := a.Snapshot()
	if s.Game.Folder != f.root || !s.Game.Found {
		t.Errorf("game = %+v", s.Game)
	}
}

func TestPickFolder(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	if err := a.Do("pickFolder", nil); err != nil || store.Get().WowDir != "" {
		t.Fatalf("cancelled pick changed state: %v %q", err, store.Get().WowDir)
	}
	f.picked, f.pickedOK = `F:\WoW`, true
	if err := a.Do("pickFolder", nil); err != nil || store.Get().WowDir != `F:\WoW` || f.restarts != 1 {
		t.Fatalf("pick: %v %q %d", err, store.Get().WowDir, f.restarts)
	}
}

func TestSetupDoneOnFirstLink(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	if s := a.Snapshot(); s.SetupDone || s.Page != "setup" {
		t.Fatalf("before link: %+v", s)
	}
	f.status = engine.Status{Phase: engine.Linked}
	a.Tick()
	a.wait()
	if !store.Get().SetupDone {
		t.Error("SetupDone not saved")
	}
	f.status = engine.Status{Phase: engine.Asleep}
	s := a.Snapshot()
	if !s.SetupDone || s.Page != "settings" {
		t.Errorf("after link: setupDone %v page %q", s.SetupDone, s.Page)
	}
}

func TestInstallMyselfFinishesSetup(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	if s := a.Snapshot(); s.SetupDone || s.Page != "setup" {
		t.Fatalf("before: %+v", s)
	}
	if err := a.Do("installAddonMyself", nil); err != nil {
		t.Fatal(err)
	}
	if !store.Get().SetupDone {
		t.Error("SetupDone not saved")
	}
	if s := a.Snapshot(); !s.SetupDone || s.Page != "settings" {
		t.Errorf("after: setupDone %v page %q", s.SetupDone, s.Page)
	}
	if got := f.order(); got != "" {
		t.Errorf("something was fetched or installed: %s", got)
	}
	if err := a.Do("installAddonMyself", nil); err != nil {
		t.Errorf("a second call failed: %v", err)
	}
}

func TestInstallMyselfNeedsAGameFolder(t *testing.T) {
	f := newFake()
	f.rootOK = false
	a, store := newApp(t, f, config.Config{})
	err := a.Do("installAddonMyself", nil)
	if err == nil || err.Error() != hintChooseGame {
		t.Errorf("err = %v", err)
	}
	if store.Get().SetupDone || a.Snapshot().SetupDone {
		t.Error("setup was finished without a game folder")
	}
}

func TestInstallMyselfThenTheGameLinksChangesNothing(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	if err := a.Do("installAddonMyself", nil); err != nil {
		t.Fatal(err)
	}
	f.status = engine.Status{Phase: engine.Linked}
	a.Tick()
	a.wait()
	if !store.Get().SetupDone || !a.Snapshot().SetupDone {
		t.Error("setup is not done")
	}
	// The daily look for a newer release is not a job of setup; nothing is
	// downloaded or installed.
	for _, name := range []string{"FetchAsset", "Install", "Fetch", "Swap"} {
		if n := f.count(name); n != 0 {
			t.Errorf("%s was called %d times: %s", name, n, f.order())
		}
	}
}

func TestInstallMyselfWithdrawsTheQuestionAndKeepsTheSetupPageReachable(t *testing.T) {
	f := autoFake()
	a := allApp(t, f)
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Linked}
	f.mu.Unlock()
	_ = a.Do("updateAll", nil)
	if !a.Snapshot().Update.NeedsConfirm {
		t.Fatal("setup: no question")
	}
	if err := a.Do("installAddonMyself", nil); err != nil {
		t.Fatal(err)
	}
	if a.Snapshot().Update.NeedsConfirm {
		t.Error("the question stayed open")
	}
	_ = a.Do("showPage", raw("setup"))
	if a.Snapshot().Page != "setup" {
		t.Error("the setup page can no longer be shown")
	}
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Asleep}
	f.addonState = addon.State{}
	f.mu.Unlock()
	if err := a.Do("installAddon", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.count("Install") != 1 || f.count("Fetch") != 0 {
		t.Errorf("order = %s", f.order())
	}
}

func TestHeadlineByPhase(t *testing.T) {
	tests := []struct {
		name       string
		st         engine.Status
		setupDone  bool
		head, sub  string
		linked, fl bool
	}{
		{"linked title", engine.Status{Phase: engine.Linked, Title: "Song"}, true, "Song", "Linked. Playing", true, true},
		{"linked artist and title", engine.Status{Phase: engine.Linked, Title: "Song", Artist: "Band"}, true, "Band - Song", "Linked. Playing", true, true},
		{"linked none", engine.Status{Phase: engine.Linked}, true, "Nothing playing", "Linked", true, false},
		{"listening", engine.Status{Phase: engine.Listening}, true, "Waiting for the addon", "Type /reload in game if this persists", false, false},
		{"no addon", engine.Status{Phase: engine.NoAddon}, true, "Waiting for the WoWify addon", "It is not in the game's AddOns folder yet", false, false},
		{"no addon before setup", engine.Status{Phase: engine.NoAddon}, false, "Set up WoWify", "Three steps. The last one happens by itself when the game is open.", false, false},
		{"no engine", engine.Status{Phase: engine.Stopped}, true, "The link is not running", "See the log for the reason", false, false},
		{"asleep", engine.Status{Phase: engine.Asleep}, true, "Waiting for World of Warcraft", "Start the game", false, false},
		{"before setup", engine.Status{Phase: engine.Listening}, false, "Set up WoWify", "Three steps. The last one happens by itself when the game is open.", false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.status = tc.st
			a, _ := newApp(t, f, config.Config{SetupDone: tc.setupDone})
			s := a.Snapshot()
			if s.Headline != tc.head || s.Sub != tc.sub || s.Linked != tc.linked || s.Flowing != tc.fl {
				t.Errorf("got %q / %q linked %v flowing %v", s.Headline, s.Sub, s.Linked, s.Flowing)
			}
		})
	}
}

func TestNoAddonShowsFolderError(t *testing.T) {
	f := newFake()
	f.status = engine.Status{Phase: engine.NoAddon}
	f.validateErr = errors.New("not an install")
	a, _ := newApp(t, f, config.Config{SetupDone: true})
	_ = a.Do("setFolder", raw("x"))
	if s := a.Snapshot(); s.Sub != "Not an install." {
		t.Errorf("sub = %q", s.Sub)
	}
}

func TestAddonStates(t *testing.T) {
	tests := []struct {
		name  string
		st    addon.State
		ver   string
		state string
		hint  string
	}{
		{"missing", addon.State{}, "1.0.0", "missing", ""},
		{"dev", addon.State{Installed: true, Dev: true, Version: "1.0.0"}, "1.0.0", "dev", "Development install. Ikuya Addons Companion will not change it"},
		{"ok", addon.State{Installed: true, Version: "1.0.0"}, "1.0.0", "ok", ""},
		{"older", addon.State{Installed: true, Version: "0.9.0"}, "1.0.0", "older", wantOlderNotice},
		{"newer", addon.State{Installed: true, Version: "1.1.0"}, "1.0.0", "newer", wantNewerNotice},
		{"unparsable", addon.State{Installed: true, Version: "x"}, "1.0.0", "unknown", ""},
		{"dev app", addon.State{Installed: true, Version: "0.1.0"}, "1.0.0-dev", "unknown", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.addonState = tc.st
			d := f.deps(t, config.Config{})
			d.Version, d.AddonVersion = tc.ver, tc.ver
			s := New(d).Snapshot()
			if s.Addon.State != tc.state || s.Addon.Hint != tc.hint {
				t.Errorf("addon = %+v", s.Addon)
			}
		})
	}
}

const (
	wantOlderNotice = "The WoWify addon is older than this companion. Some things may not work until it is updated."
	wantNewerNotice = "The WoWify addon is newer than this companion. Update the companion."
)

func noticeApp(t *testing.T, f *fake, builtAddon string) *App {
	t.Helper()
	d := f.deps(t, config.Config{})
	d.AddonVersion = builtAddon
	return New(d)
}

func TestNoticeWhenTheAddonIsOlder(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "0.9.0"}
	a := noticeApp(t, f, "1.0.0")
	s := a.Snapshot()
	if s.Notice != wantOlderNotice || s.Addon.Hint != wantOlderNotice || a.AddonNotice() != wantOlderNotice {
		t.Fatalf("notice %q hint %q method %q", s.Notice, s.Addon.Hint, a.AddonNotice())
	}
}

func TestNoticeWhenTheAddonIsNewer(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "1.1.0"}
	a := noticeApp(t, f, "1.0.0")
	s := a.Snapshot()
	if s.Notice != wantNewerNotice || s.Addon.Hint != wantNewerNotice || a.AddonNotice() != wantNewerNotice {
		t.Fatalf("notice %q hint %q method %q", s.Notice, s.Addon.Hint, a.AddonNotice())
	}
}

// With the addons published apart from the companion the two carry unrelated
// version numbers, so the notice is never shown, in either direction.
func TestNoNoticeWhenTheAddonsHaveTheirOwnRepository(t *testing.T) {
	oldRepo, oldAddonRepo := update.Repo, update.AddonRepo
	t.Cleanup(func() { update.Repo, update.AddonRepo = oldRepo, oldAddonRepo })
	update.Repo, update.AddonRepo = "owner/companion", "owner/addons"
	for _, installed := range []string{"0.9.0", "1.1.0"} {
		f := newFake()
		f.addonState = addon.State{Installed: true, Version: installed}
		a := noticeApp(t, f, "1.0.0")
		s := a.Snapshot()
		if s.Notice != "" || s.Addon.Hint != "" || a.AddonNotice() != "" {
			t.Errorf("addon %s: notice %q hint %q method %q", installed, s.Notice, s.Addon.Hint, a.AddonNotice())
		}
	}
}

func TestNoticeStillShownWhenTheAddonsRideOnTheCompanionsRelease(t *testing.T) {
	oldRepo, oldAddonRepo := update.Repo, update.AddonRepo
	t.Cleanup(func() { update.Repo, update.AddonRepo = oldRepo, oldAddonRepo })
	update.Repo, update.AddonRepo = "owner/companion", "owner/companion"
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "0.9.0"}
	if got := noticeApp(t, f, "1.0.0").AddonNotice(); got != wantOlderNotice {
		t.Errorf("notice = %q", got)
	}
}

func TestNoNoticeForDevUnknownMissingOrMatching(t *testing.T) {
	tests := []struct {
		name  string
		st    addon.State
		built string
		noDir bool
	}{
		{"dev copy", addon.State{Installed: true, Dev: true, Version: "0.1.0"}, "1.0.0", false},
		{"unreadable version", addon.State{Installed: true, Version: "x"}, "1.0.0", false},
		{"development companion", addon.State{Installed: true, Version: "0.1.0"}, "1.0.0-dev", false},
		{"not installed", addon.State{}, "1.0.0", false},
		{"matching", addon.State{Installed: true, Version: "1.0.0"}, "1.0.0", false},
		{"no game folder", addon.State{Installed: true, Version: "0.9.0"}, "1.0.0", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.addonState = tc.st
			f.rootOK = !tc.noDir
			a := noticeApp(t, f, tc.built)
			if s := a.Snapshot(); s.Notice != "" || a.AddonNotice() != "" {
				t.Fatalf("notice %q method %q", s.Notice, a.AddonNotice())
			}
		})
	}
}

func TestCompanionOnlyReleaseDoesNotMakeTheAddonLookOld(t *testing.T) {
	f := newFake()
	f.latest = update.Release{Version: "2.0.0", AddonVersion: "1.0.0"}
	f.addonState = addon.State{Installed: true, Version: "1.0.0"}
	a := noticeApp(t, f, "1.0.0")
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if s := a.Snapshot(); s.Notice != "" {
		t.Fatalf("notice %q", s.Notice)
	}
}

func TestSnapshotJSONKeysThePageReads(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Version: "0.9.0"}
	b, err := json.Marshal(noticeApp(t, f, "1.0.0").Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"parts.companion.action", "parts.addon.status", "parts.addon.disabled", "update.allParts", "update.confirmFor", "notice"} {
		var cur any = m
		for k := range strings.SplitSeq(path, ".") {
			obj, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("%s: %q is not an object", path, k)
			}
			if cur, ok = obj[k]; !ok {
				t.Fatalf("%s missing from %s", k, b)
			}
		}
	}
}

func TestAddonMissingWithoutFolder(t *testing.T) {
	f := newFake()
	f.rootOK = false
	a, _ := newApp(t, f, config.Config{})
	s := a.Snapshot()
	if s.Addon.State != "missing" || s.Addon.Hint != "Choose the game folder first" || s.Game.Found {
		t.Errorf("snapshot = %+v %+v", s.Addon, s.Game)
	}
	if err := a.Do("installAddon", nil); err == nil {
		t.Error("installAddon without a folder succeeded")
	}
}

func TestInstallAddonRefusesDev(t *testing.T) {
	f := newFake()
	f.addonState = addon.State{Installed: true, Dev: true, Version: "1.0.0"}
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("installAddon", nil); err == nil {
		t.Fatal("expected a refusal")
	}
	a.wait()
	if f.count("Install") != 0 || f.count("Fetch") != 0 {
		t.Error("dev install was touched")
	}
}

func TestInstallAddonHintByNewFiles(t *testing.T) {
	for _, tc := range []struct {
		newFiles bool
		hint     string
	}{{false, "Type /reload in game"}, {true, "Restart the game to load the new files"}} {
		f := newFake()
		f.withAddonAsset()
		f.installRes = addon.InstallResult{Version: "2.0.0", NewFiles: tc.newFiles}
		a, _ := newApp(t, f, config.Config{})
		if err := a.Do("installAddon", nil); err != nil {
			t.Fatal(err)
		}
		a.wait()
		s := a.Snapshot()
		if s.Addon.Hint != tc.hint || s.Toast == nil || s.Toast.Text != tc.hint || s.Toast.Action != "" {
			t.Errorf("newFiles %v: hint %q toast %+v", tc.newFiles, s.Addon.Hint, s.Toast)
		}
		if f.order() != "Latest,FetchAsset,Install,RemoveAll" {
			t.Errorf("order = %s", f.order())
		}
		if len(f.removed) != 1 || f.installs[0] != filepath.Join(`T:\tmp`, "WoWify-2.0.0.zip")+"|"+filepath.Join(f.root, "WoWify") {
			t.Errorf("removed %v installs %v", f.removed, f.installs)
		}
	}
}

func TestInstallAddonUsesCachedRelease(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	a, _ := newApp(t, f, config.Config{})
	a.Tick()
	a.wait()
	if err := a.Do("installAddon", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if f.count("Latest") != 1 {
		t.Errorf("Latest called %d times", f.count("Latest"))
	}
}

func TestInstallAddonFailureToast(t *testing.T) {
	f := newFake()
	f.withAddonAsset()
	f.installErr = errors.New("disk is full")
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("installAddon", nil)
	a.wait()
	if s := a.Snapshot(); s.Toast == nil || s.Toast.Text != hintAddonFailed {
		t.Errorf("toast = %+v", s.Toast)
	}
	if len(f.removed) != 1 {
		t.Error("temp dir not removed after a failure")
	}
}

func TestUnconfiguredUpdates(t *testing.T) {
	f := newFake()
	f.latestErr = update.ErrNotConfigured
	a, _ := newApp(t, f, config.Config{})
	a.Tick()
	a.wait()
	if s := a.Snapshot(); s.Update.State != "unconfigured" || s.Update.Error != "" {
		t.Errorf("update = %+v", s.Update)
	}
	if err := a.Do("installAddon", nil); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if s := a.Snapshot(); s.Addon.Hint != "Updates are not set up in this build" || f.count("FetchAsset") != 0 {
		t.Errorf("hint %q fetches %d", s.Addon.Hint, f.count("FetchAsset"))
	}
}

func TestNoReleaseIsIdleWithoutError(t *testing.T) {
	f := newFake()
	f.latestErr = update.ErrNoRelease
	a, _ := newApp(t, f, config.Config{})
	_ = a.Do("checkUpdate", nil)
	a.wait()
	if s := a.Snapshot(); s.Update.State != "idle" || s.Update.Error != "" || s.Toast != nil {
		t.Errorf("update = %+v toast %+v", s.Update, s.Toast)
	}
}

func TestRemovedActionsAreUnknown(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	for _, act := range []string{"setAutoUpdate", "setFullPlayer"} {
		err := a.Do(act, raw(true))
		if err == nil || !strings.Contains(err.Error(), "unknown action") {
			t.Errorf("%s: err = %v, want unknown action", act, err)
		}
	}
}

func TestSnapshotHasNoSingleSwitch(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	b, err := json.Marshal(a.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["fullPlayer"]; ok {
		t.Error("snapshot has a top-level fullPlayer key")
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(top["settings"], &settings); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"autoUpdate", "fullPlayer"} {
		if _, ok := settings[key]; ok {
			t.Errorf("snapshot has settings.%s", key)
		}
	}
}

func TestSettingsActions(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	for _, c := range []struct {
		act string
		arg any
	}{{"setMusicApp", "any"}, {"setCapture", "printwindow"}, {"setAppearance", "night"}, {"setAutostart", true}} {
		if err := a.Do(c.act, raw(c.arg)); err != nil {
			t.Fatalf("%s: %v", c.act, err)
		}
	}
	s := a.Snapshot()
	if s.Settings.MusicApp != "any" || s.Settings.Capture != "printwindow" || s.Settings.Appearance != "night" || !s.Settings.Autostart {
		t.Errorf("settings = %+v", s.Settings)
	}
	if f.restarts != 2 {
		t.Errorf("restarts = %d, want 2 (music app and capture only)", f.restarts)
	}
	if err := a.Do("setMusicApp", raw("spotify")); err != nil || store.Get().PreferredApp != "" {
		t.Errorf("spotify: %v %q", err, store.Get().PreferredApp)
	}
	for _, bad := range []struct {
		act string
		arg any
	}{{"setMusicApp", "tidal"}, {"setCapture", "gdi"}, {"setAppearance", "blue"}, {"showPage", "nowhere"}, {"setAutostart", "yes"}} {
		if err := a.Do(bad.act, raw(bad.arg)); err == nil {
			t.Errorf("%s %v accepted", bad.act, bad.arg)
		}
	}
	if store.Get().CaptureMethod != "printwindow" || store.Get().Appearance != "night" {
		t.Error("a rejected value changed the config")
	}
}

func TestOnlineLyricsSetting(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	if a.Snapshot().Settings.OnlineLyrics || store.Get().OnlineLyrics {
		t.Fatal("online lyrics is on by default")
	}
	if err := a.Do("setOnlineLyrics", raw(true)); err != nil {
		t.Fatal(err)
	}
	if !a.Snapshot().Settings.OnlineLyrics || !store.Get().OnlineLyrics {
		t.Fatal("the setting was not stored")
	}
	if f.restarts != 0 {
		t.Errorf("restarts = %d, want none: the setting takes effect at once", f.restarts)
	}
	if err := a.Do("setOnlineLyrics", raw("yes")); err == nil {
		t.Fatal("a non-boolean was accepted")
	}
	if !store.Get().OnlineLyrics {
		t.Fatal("a rejected value changed the config")
	}
	if err := a.Do("setOnlineLyrics", raw(false)); err != nil || a.Snapshot().Settings.OnlineLyrics {
		t.Fatalf("turning it off: %v", err)
	}
}

func TestKeepPicturesSetting(t *testing.T) {
	f := newFake()
	a, store := newApp(t, f, config.Config{})
	if !a.Snapshot().Settings.KeepPictures || store.Get().NoPictureCache {
		t.Fatal("keeping pictures is off by default")
	}
	if err := a.Do("setKeepPictures", raw(false)); err != nil {
		t.Fatal(err)
	}
	if a.Snapshot().Settings.KeepPictures || !store.Get().NoPictureCache {
		t.Fatal("the setting was not stored")
	}
	if f.picturesChanged != 1 {
		t.Fatalf("told %d times that the setting changed, want once", f.picturesChanged)
	}
	if f.restarts != 0 {
		t.Errorf("restarts = %d, want none: the setting takes effect at once", f.restarts)
	}
	if err := a.Do("setKeepPictures", raw("yes")); err == nil {
		t.Fatal("a non-boolean was accepted")
	}
	if !store.Get().NoPictureCache || f.picturesChanged != 1 {
		t.Fatal("a rejected value changed something")
	}
	if err := a.Do("setKeepPictures", raw(true)); err != nil || !a.Snapshot().Settings.KeepPictures {
		t.Fatalf("turning it on: %v", err)
	}
}

func TestAutostartFailureShowsRealState(t *testing.T) {
	f := newFake()
	f.autoSetErr = errors.New("registry is locked")
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("setAutostart", raw(true)); err == nil {
		t.Fatal("error not returned")
	}
	if a.Snapshot().Settings.Autostart {
		t.Error("snapshot shows a state that was not applied")
	}
}

func TestPageSelection(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{SetupDone: true})
	if a.Snapshot().Page != "settings" {
		t.Error("default page")
	}
	_ = a.Do("showPage", raw("updates"))
	if a.Snapshot().Page != "updates" {
		t.Error("updates page")
	}
	_ = a.Do("showPage", raw("setup"))
	if a.Snapshot().Page != "setup" {
		t.Error("setup page always allowed")
	}
}

func TestUnknownAction(t *testing.T) {
	a, _ := newApp(t, newFake(), config.Config{})
	if err := a.Do("explode", nil); err == nil {
		t.Fatal("unknown action accepted")
	}
}

func TestOpenLog(t *testing.T) {
	f := newFake()
	a, _ := newApp(t, f, config.Config{})
	if err := a.Do("openLog", nil); err != nil || f.count("OpenLog") != 1 {
		t.Fatal("openLog not forwarded")
	}
}

func TestSnapshotIsValidJSON(t *testing.T) {
	f := newFake()
	f.status = engine.Status{Phase: engine.Linked, Title: "Sång \"quoted\""}
	a, _ := newApp(t, f, config.Config{})
	b, err := json.Marshal(a.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "page", "setupDone", "headline", "sub", "flowing", "game", "addon", "linked", "linkHint", "settings", "update", "toast"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing key %q", k)
		}
	}
	if m["toast"] != nil {
		t.Error("toast should be null")
	}
}

func TestErrText(t *testing.T) {
	for in, want := range map[string]string{"boom": "Boom.", "Already.": "Already.", "what?": "What?", "élan": "Élan."} {
		if got := errText(errors.New(in)); got != want {
			t.Errorf("errText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSnapshotNeverCallsSlowDeps(t *testing.T) {
	f := newFake()
	d := f.deps(t, config.Config{})
	a := New(d)
	var n int
	d2 := d
	d2.Detect = func(config.Config) (string, bool) { n++; return "", false }
	d2.Inspect = func(string) addon.State { n++; return addon.State{} }
	a.d = d2
	a.Snapshot()
	if n != 0 {
		t.Errorf("Snapshot called a slow dependency %d times", n)
	}
}

func TestMusicAppReportsStoredValue(t *testing.T) {
	for stored, want := range map[string]string{
		"":             "spotify",
		"spotify":      "spotify",
		"Spotify.exe":  "spotify",
		"any":          "any",
		" ANY ":        "any",
		"Company.Play": "spotify", // contains "any" but is not the any mode
		// A hand-edited app name still selects that app in the media layer,
		// but the page only offers two choices and shows the first for it.
		"tidal": "spotify",
	} {
		a, _ := newApp(t, newFake(), config.Config{PreferredApp: stored})
		if got := a.Snapshot().Settings.MusicApp; got != want {
			t.Errorf("stored %q: reports %q, want %q", stored, got, want)
		}
	}
}

func TestSetMusicAppStoresEmptyForSpotify(t *testing.T) {
	a, store := newApp(t, newFake(), config.Config{PreferredApp: "any"})
	if err := a.Do("setMusicApp", raw("spotify")); err != nil || store.Get().PreferredApp != "" {
		t.Fatalf("%v %q", err, store.Get().PreferredApp)
	}
	if err := a.Do("setMusicApp", raw("any")); err != nil || store.Get().PreferredApp != media.AnyApp {
		t.Fatalf("%v %q", err, store.Get().PreferredApp)
	}
}

func TestShowPageClearsNeedsConfirm(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{SetupDone: true})
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Linked}
	f.mu.Unlock()
	_ = a.Do("startUpdate", nil)
	if !a.Snapshot().Update.NeedsConfirm {
		t.Fatal("setup: no confirmation asked")
	}
	_ = a.Do("showPage", raw("settings"))
	if a.Snapshot().Update.NeedsConfirm {
		t.Error("confirmation survived a page change")
	}
}

func TestNeedsConfirmClearsWhenNoLongerLinked(t *testing.T) {
	f := newFake()
	a := availableApp(t, f, config.Config{SetupDone: true})
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Linked}
	f.mu.Unlock()
	_ = a.Do("startUpdate", nil)
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Asleep}
	f.mu.Unlock()
	if a.Snapshot().Update.NeedsConfirm {
		t.Error("confirmation shown after the link ended")
	}
	a.Tick()
	a.wait()
	f.mu.Lock()
	f.status = engine.Status{Phase: engine.Linked}
	f.mu.Unlock()
	if a.Snapshot().Update.NeedsConfirm {
		t.Error("confirmation came back with the link")
	}
}

// The page's fixtures copy a few sentences the app writes, so a fixture looks
// like the real thing. Each copy must stay equal to the app's own sentence.
func TestFixtureSentencesEqualTheApps(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "ui", "assets", "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for name, want := range map[string]string{
		"anotherRuns":      hintBusy,
		"restartLater":     msgRestartOffered,
		"restartNow":       msgRestartRunning,
		"askLinked":        msgLinkedCompanion,
		"askLinkedAll":     msgLinkedAll,
		"askLinkedAllOnly": msgLinkedAllCompanionOnly,
		"spotifyCloses":    msgSpotifyWillClose,
	} {
		if !strings.Contains(js, "var "+name+" = '"+want+"';") {
			t.Errorf("the fixture sentence %s is not %q", name, want)
		}
	}
	// Sentences the fixtures write inline.
	for _, want := range []string{hintChooseGame, hintDev, hintReload, hintOlder, hintNewer} {
		if !strings.Contains(js, "'"+want+"'") {
			t.Errorf("no fixture holds %q", want)
		}
	}
}
