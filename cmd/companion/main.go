package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/addon"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/app"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/applog"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/autostart"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/capture"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/engine"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/memtune"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/secret"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spotifyapi"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/tray"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/ui"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/version"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/wow"
)

const (
	instanceWait   = 20 * time.Second // after an update, for the old process to let go
	instanceStep   = 100 * time.Millisecond
	signalWait     = time.Second
	windowCloseMax = 3 * time.Second
	firstRunDelay  = 300 * time.Millisecond // lets the tray icon appear first
)

func main() {
	memtune.Apply() // first, before anything allocates much
	os.Exit(run())
}

func run() int {
	showVersion := flag.Bool("version", false, "print the version and exit")
	trace := flag.Bool("trace", false, "log one line per answer (for measuring; off by default so the log stays small)")
	timingOn := flag.Bool("timing", false, "write timing.log beside the log: one line per wait (for measuring; off by default)")
	updated := flag.Bool("updated", false, "set by the updater on the new program it starts")
	restartGame := flag.Bool("restart-game", false, "set with -updated when the update added addon files, which the game only sees after a restart")
	addonUpdated := flag.Bool("addon-updated", false, "set with -updated when the update also installed the addon")
	flag.Parse()
	if *showVersion {
		fmt.Println(brand.VersionLine(version.String()))
		return 0
	}

	// 1. one instance per user session. After an update the old process may
	// still be exiting, so wait for it to let go before calling this "running".
	wait := time.Duration(0)
	if *updated {
		wait = instanceWait
	}
	var mutex windows.Handle
	held, err := waitForInstance(func() (bool, error) {
		h, ok, err := acquireInstance()
		if ok {
			mutex = h
		}
		return ok, err
	}, wait, instanceStep, time.Sleep)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "%s: single-instance guard: %v\n", brand.Short, err)
	case !held:
		signalWithRetry(signalRunningInstance, signalWait, instanceStep, time.Sleep) // the running one opens its window
		return 0
	default:
		defer releaseInstance(mutex)
	}

	// 2. strip coordinates must be physical pixels
	dpiErr := capture.EnablePerMonitorDPI()

	// 2b. the settings folder and the autostart entry of an earlier release move
	// to this program's names, before anything opens a file there. The log is
	// not open yet, so what is worth saying waits for it.
	folderNote := config.MigrateDir()
	autostartOutcome, autostartErr := autostart.Migrate()

	// 3. log
	cfgPath := config.DefaultPath()
	logger, logPath, closeLog := openLog(cfgPath)
	defer closeLog()
	logger("%s starting", brand.VersionLine(version.String()))
	if folderNote != "" {
		logger("main: %s", folderNote)
	}
	logAutostartMigration(logger, autostartOutcome, autostartErr)
	if *updated {
		logger("updated to %s", version.String())
	}
	if exe, err := ownExe(); err == nil {
		update.CleanupOld(exe)
	}
	if dpiErr != nil {
		logger("main: %v", dpiErr)
	}
	tray.Log = logger

	// 4. config
	existed := config.Exists(cfgPath)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger("main: %v; using defaults", err)
		cfg = config.Config{}
	}
	store := config.NewStore(cfgPath, cfg)
	// Before the link, the account and the engine read the mode. Settings that
	// could not be read are left alone: saving now would replace them.
	if err == nil {
		migrateSpotifyMode(store, func(id string) bool {
			return spotifyapi.NewTokenSource(spotifyapi.Default(), id, secret.System(), time.Now).SignedIn()
		}, logger)
		migrateAutoUpdate(store, cfgPath, logger)
	}

	// 5. the link engine, rebuilt by Restart when the settings change
	var traceLog func(string, ...any)
	if *trace {
		traceLog = logger
	}
	// After a burst (covers prepared, a download, the window closed) the freed
	// memory goes back to the system; see memtune.
	trim := memtune.NewReleaser().Request
	ui.OnClosed = trim
	var tm *timing.Recorder // nil unless -timing: every method then does nothing
	if *timingOn && cfgPath != "" {
		var terr error
		if tm, terr = timing.Open(filepath.Dir(cfgPath)); terr != nil {
			logger("main: timing: %v; no timing file", terr)
			tm = nil
		}
		defer func() { _ = tm.Close() }()
	}
	spot := newSpotifyLink(store, logger)
	spot.trim = trim
	spot.tm = tm
	direct := newDirectLink(logger)
	direct.src.SetTiming(tm)
	if store.Get().NoPictureCache {
		_ = spicetify.ClearCovers(coverDir()) // left from before it was turned off
	}
	direct.src.KeepCovers(coverDir(), func() bool { return !store.Get().NoPictureCache })
	spot.direct = direct
	var host *linkHost
	hostname, _ := os.Hostname()
	acct := newSpotifyAccount(accountOptions{
		store:    store,
		secrets:  secret.System(),
		ep:       spotifyapi.Default(),
		logf:     logger,
		hostname: hostname,
		coverDir: coverDir(),
		linked: func() bool {
			st, ok := host.Status()
			return ok && st.Phase == engine.Linked
		},
		open:    openSpotifyPage,
		restart: func() { host.Restart() },
		// The account asks Spotify nothing unless Spotify Dev App is the picked mode.
	})
	host = newLinkHost(func() (*engine.Engine, func(), error) { return buildEngine(store, spot, acct, traceLog, tm, logger) }, logger)
	// Before the first engine, so its player already has the connection.
	acct.Start()

	// 6. the window and what drives it
	var (
		notifyPage atomic.Value // the page the last notification opens (a string)
		quit       func()
	)
	op := &opener{
		installed: ui.RuntimeInstalled,
		open:      ui.Open,
		box:       showRuntimeMissingBox,
		logf:      logger,
	}
	openLogFile := func() error {
		if logPath == "" {
			return errors.New("there is no log file to open")
		}
		return openFile(logPath)
	}
	cli := newSpicetifyCLI(cfgPath)
	swapper := update.Swapper{}
	client := &update.Client{}
	a := app.New(app.Deps{
		Store:        store,
		Version:      version.String(),
		AddonVersion: version.AddonVersion(),
		Status: func() engine.Status {
			st, ok := host.Status()
			if !ok {
				return engine.Status{Phase: engine.Stopped}
			}
			return st
		},
		Detect: func(c config.Config) (string, bool) {
			return wow.DetectInstall(c, wow.RegistryInstall, wow.UninstallInstall)
		},
		Validate: wow.ValidateInstall,
		// Turned off: the pictures kept so far are deleted at once.
		PicturesChanged: func() {
			if !store.Get().NoPictureCache {
				return
			}
			if err := spicetify.ClearCovers(coverDir()); err != nil {
				logger("the kept pictures could not be deleted: %v", err)
			}
		},
		AddonDir: wow.AddonDirFor,
		Inspect:  addon.Inspect,
		Install:  addon.InstallAddons,
		// The Full Player comes with the addon: its folder is read for its version
		// and written by the one install.
		FullPlayerDir: wow.FullPlayerDirFor,
		InspectFull:   addon.FullPlayer.Inspect,
		FetchAsset:    client.FetchAsset,
		Latest:        client.Latest,
		LatestAddon:   client.LatestAddon,
		Fetch:         client.Fetch,
		Swap:          swapper.Swap,
		Writable:      swapper.Writable,
		Autostart:     osAutostart{},
		PickFolder:    pickFolder,
		OpenLog:       openLogFile,
		Restart:       host.Restart,
		Quit:          func() { quit() },
		Notify: func(title, text, page string) {
			notifyPage.Store(page)
			tray.Notify(title, text)
		},
		WindowOpen: ui.IsOpen,
		Now:        time.Now,
		TempDir: func() (string, error) {
			if cfgPath == "" {
				return "", errors.New("no per-user folder is available")
			}
			dir := filepath.Dir(cfgPath)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return "", err
			}
			return os.MkdirTemp(dir, "update-")
		},
		RemoveAll:         os.RemoveAll,
		Log:               logger,
		Spotify:           spot,
		Account:           acct,
		Direct:            direct,
		Playing:           direct.Playing,
		CLI:               cli,
		PlayingKnown:      playingKnown(direct, spot),
		SpotifyAppRunning: direct.spotifyAppRunning,
		OpenURL:           openSpotifyPage,
		Trim:              trim,
	})
	acct.SetOnChange(a.Refresh)
	op.model = appModel{a}
	// After app.New, which starts the Spotify link when it was left on, so the
	// first engine already reads from it.
	host.Restart()

	tickStop := make(chan struct{})
	tickDone := make(chan struct{})
	go tickLoop(a, logger, tickStop, tickDone)
	if *trace {
		go memtune.LogEvery(time.Minute, logger, tickStop)
	}

	// The old program is often still exiting, so its file may be locked at
	// first: try again for a few seconds.
	if *updated {
		if exe, err := ownExe(); err == nil {
			go retryUntil(func() bool {
				update.CleanupOld(exe)
				_, err := os.Lstat(exe + ".old")
				return err != nil
			}, 10, time.Second, tickStop)
		}
	}

	// A later launch asks this one to open its window. The request event is
	// created only now that the window can open; a launch that comes earlier
	// retries for a moment.
	stopWatch := func() {}
	if held {
		stopWatch = watchOpenRequests(func() { op.Open("") })
	}

	// Shutdown, once: stop the ticker, close the window, stop the request
	// watcher, stop the engine. The tray icon goes after, when its loop ends.
	var shutdownOnce sync.Once
	shutdown := func() {
		shutdownOnce.Do(func() {
			op.Close()
			a.Close() // a Spicetify job stops waiting; Spicetify finishes by itself
			close(tickStop)
			<-tickDone
			ui.Close()
			for i := 0; i < int(windowCloseMax/instanceStep) && ui.IsOpen(); i++ {
				time.Sleep(instanceStep)
			}
			stopWatch()
			host.Stop()
			acct.Close()
			spot.Stop()
			direct.Shutdown() // closes Spotify; bounded
		})
	}
	quit = func() {
		shutdown()
		tray.Quit()
	}

	// 7. first run: open the window once the tray icon is up
	if shouldOpenOnStart(existed, cfg) {
		go func() {
			select {
			case <-time.After(firstRunDelay):
				op.Open("")
			case <-tickStop:
			}
		}()
	}

	// 8. tray, until Quit
	items := []tray.Item{
		{Label: "Open " + brand.Name, OnClick: func() { go op.Open("") }},
		{Label: "Open log", OnClick: func() {
			if logPath == "" {
				return // no log file to open
			}
			if err := openLogFile(); err != nil {
				logger("main: open log: %v", err)
			}
		}},
		{Label: "Quit", OnClick: func() {
			logger("main: Quit chosen from the tray menu")
			go quit()
		}},
	}
	// statusNow is what the tray reports: the engine's status, or the engine
	// being unavailable. The one place both tooltip and menu read it from.
	statusNow := func() (st engine.Status, unavailable bool) {
		switch st, ok := host.Status(); {
		case ok:
			return st, false
		case host.Unavailable():
			return engine.Status{}, true
		default:
			return engine.Status{}, false
		}
	}
	line := func() string {
		if st, unavailable := statusNow(); !unavailable {
			return statusText(st, a.AddonNotice())
		}
		return statusUnavailable
	}
	status := func() string {
		if st, unavailable := statusNow(); !unavailable {
			return tooltipLine(st, a.AddonNotice(), a.UpdateAvailable())
		}
		return tooltipText(statusUnavailable, a.UpdateAvailable())
	}
	menuStatus := func() string { return menuText(line(), a.UpdateAvailable()) }
	trayErr := tray.RunWith(iconICO, status, items, tray.Options{MenuStatus: menuStatus, OnReady: func() {
		if *updated {
			if store.Get().Notifications() {
				tray.Notify(updatedNotice(version.String(), *restartGame, *addonUpdated))
			}
		}
		a.StartDirect() // the window and the tray exist now
	}, OnActivate: func() {
		// A click on a notification opens the page it was about.
		page, _ := notifyPage.Swap("").(string)
		op.Open(page)
	}})
	shutdown()
	if trayErr != nil {
		logger("main: tray: %v", trayErr)
		return 1
	}
	logger("%s stopped", brand.Short)
	return 0
}

// ownExe is the path of the running program with links resolved.
func ownExe() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// buildEngine makes the capturer and the engine from the current settings. The
// returned function releases what the engine used once its runner has ended.
// The music app and the game folder are read from the store when the engine
// asks for them, so a change takes effect without waiting for a rebuild.
func buildEngine(store *config.Store, spot *spotifyLink, acct *spotifyAccount, trace func(string, ...any), tm *timing.Recorder, logf func(string, ...any)) (*engine.Engine, func(), error) {
	cfg := store.Get()
	capt, err := capture.New(cfg.CaptureMethod)
	if err != nil {
		logf("main: %v; using the default method", err)
		capt, err = capture.New("")
		if err != nil {
			return nil, nil, fmt.Errorf("capture unavailable: %w", err)
		}
	}
	eng := engine.New(engine.Deps{
		Trace:   trace,
		Timing:  tm,
		Windows: wow.Windows,
		Capture: capt,
		Player: func() (media.Player, error) {
			return openLyricsPlayer(store, spot, acct, trace)
		},
		LinkDir: func() (string, error) {
			return wow.ResolveAddonDir(store.Get(), wow.RegistryInstall, wow.UninstallInstall)
		},
		Now: time.Now,
		Log: logf,
	})
	release := func() {
		eng.Close()
		if c, ok := capt.(interface{ Close() error }); ok {
			_ = c.Close()
		}
	}
	return eng, release, nil
}

// appModel adapts app.App to ui.Model.
type appModel struct{ a *app.App }

func (m appModel) Snapshot() any { return m.a.Snapshot() }
func (m appModel) Do(action string, arg json.RawMessage) error {
	return m.a.Do(action, arg)
}

// osAutostart is app.Autostart over the Run registry value.
type osAutostart struct{}

func (osAutostart) Enabled() (bool, error) { return autostart.Enabled() }
func (osAutostart) Set(on bool) error      { return autostart.Set(on) }

// tickLoop gives the app its once-a-second tick until quit is closed.
func tickLoop(a *app.App, logf func(string, ...any), quit <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var reported atomic.Bool
	for {
		select {
		case <-quit:
			return
		case <-t.C:
			func() {
				defer func() {
					if r := recover(); r != nil && reported.CompareAndSwap(false, true) {
						logf("main: app tick panic: %v\n%s", r, debug.Stack())
					}
				}()
				a.Tick()
			}()
		}
	}
}

// openLog opens the log next to the config, in the settings folder (config.Dir), and
// returns a printf-style logger, the log's path and a close function. The log
// is never written anywhere else: when the config path cannot be resolved
// (cfgPath is empty) or the file cannot be opened, the logger is a no-op, the
// path is empty, and the program carries on without a log.
func openLog(cfgPath string) (logf func(string, ...any), path string, closeLog func()) {
	noop := func(string, ...any) {}
	if cfgPath == "" {
		fmt.Fprintln(os.Stderr, brand.Short+": no application data folder; running without a log")
		return noop, "", func() {}
	}
	l, err := applog.Open(filepath.Dir(cfgPath), 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: cannot open log: %v; running without one\n", brand.Short, err)
		return noop, "", func() {}
	}
	return l.Printf, l.Path(), l.Close
}

// runner ticks the engine until quit is closed. A panic in Tick resumes the
// loop after a one second pause; the first one is logged with a stack, since
// a panic that repeats on every tick would fill the log with the same one.
func runner(eng *engine.Engine, logf func(string, ...any), quit <-chan struct{}, stopped chan<- struct{}) {
	defer close(stopped)
	var reported atomic.Bool
	for {
		wait := tick(eng, logf, &reported)
		t := time.NewTimer(wait)
		select {
		case <-quit:
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func tick(eng *engine.Engine, logf func(string, ...any), reported *atomic.Bool) (wait time.Duration) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		wait = time.Second
		if reported.CompareAndSwap(false, true) {
			logf("main: engine panic: %v\n%s", r, debug.Stack())
		}
	}()
	eng.Tick()
	return eng.Interval()
}
