package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/wowify/wowify/companion/internal/applog"
	"github.com/wowify/wowify/companion/internal/capture"
	"github.com/wowify/wowify/companion/internal/config"
	"github.com/wowify/wowify/companion/internal/engine"
	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/media/smtc"
	"github.com/wowify/wowify/companion/internal/tray"
	"github.com/wowify/wowify/companion/internal/version"
	"github.com/wowify/wowify/companion/internal/wow"
)

func main() { os.Exit(run()) }

func run() int {
	showVersion := flag.Bool("version", false, "print the version and exit")
	trace := flag.Bool("trace", false, "log one line per answer (for measuring; off by default so the log stays small)")
	flag.Parse()
	if *showVersion {
		fmt.Printf("wowify-companion %s\n", version.String())
		return 0
	}

	// 1. one instance per user session
	mutex, held, err := acquireInstance()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wowify-companion: single-instance guard: %v\n", err)
	} else if !held {
		signalRunningInstance() // the running one opens its window
		return 0
	} else {
		defer releaseInstance(mutex)
		// Later launches signal here; the handler is filled in with the window.
		stop := watchOpenRequests(func() {})
		defer stop()
	}

	// 2. strip coordinates must be physical pixels
	dpiErr := capture.EnablePerMonitorDPI()

	// 3. log
	cfgPath := config.DefaultPath()
	logger, logPath, closeLog := openLog(cfgPath)
	defer closeLog()
	logger("wowify-companion %s starting", version.String())
	if dpiErr != nil {
		logger("main: %v", dpiErr)
	}
	tray.Log = logger

	// 4. config
	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger("main: %v; using defaults", err)
		cfg = config.Config{}
	}

	// 5. capturer
	capt, err := capture.New(cfg.CaptureMethod)
	if err != nil {
		logger("main: %v; using the default method", err)
		capt, err = capture.New("")
		if err != nil {
			logger("main: capture unavailable: %v", err)
			return 1
		}
	}
	defer func() {
		if c, ok := capt.(interface{ Close() error }); ok {
			_ = c.Close()
		}
	}()

	// 6. engine
	var traceLog func(string, ...any)
	if *trace {
		traceLog = logger
	}
	eng := engine.New(engine.Deps{
		Trace:   traceLog,
		Windows: wow.Windows,
		Capture: capt,
		Player:  func() (media.Player, error) { return smtc.New(cfg.PreferredApp) },
		LinkDir: func() (string, error) { return wow.ResolveAddonDir(cfg, wow.RegistryInstall, wow.UninstallInstall) },
		Now:     time.Now,
		Log:     logger,
	})

	// 7. runner
	quit := make(chan struct{})
	stopped := make(chan struct{})
	go runner(eng, logger, quit, stopped)

	// 8. tray, on this goroutine's behalf, until Quit
	items := []tray.Item{
		{Label: "Open log", OnClick: func() {
			if logPath == "" {
				return // no log file to open
			}
			if err := openFile(logPath); err != nil {
				logger("main: open log: %v", err)
			}
		}},
		{Label: "Quit", OnClick: func() {
			logger("main: Quit chosen from the tray menu")
			tray.Quit()
		}},
	}
	trayErr := tray.Run(iconICO, func() string { return statusText(eng.Status()) }, items)
	close(quit)
	<-stopped
	if trayErr != nil {
		logger("main: tray: %v", trayErr)
		return 1
	}
	logger("wowify-companion stopped")
	return 0
}

// openLog opens the log next to the config, under %APPDATA%\WoWify, and
// returns a printf-style logger, the log's path and a close function. The log
// is never written anywhere else: when the config path cannot be resolved
// (cfgPath is empty) or the file cannot be opened, the logger is a no-op, the
// path is empty, and the program carries on without a log.
func openLog(cfgPath string) (logf func(string, ...any), path string, closeLog func()) {
	noop := func(string, ...any) {}
	if cfgPath == "" {
		fmt.Fprintln(os.Stderr, "wowify-companion: no application data folder; running without a log")
		return noop, "", func() {}
	}
	l, err := applog.Open(filepath.Dir(cfgPath), 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wowify-companion: cannot open log: %v; running without one\n", err)
		return noop, "", func() {}
	}
	return l.Printf, l.Path(), l.Close
}

// runner ticks the engine until quit is closed. A panic in Tick is logged with
// a stack and the loop resumes after a one second pause.
func runner(eng *engine.Engine, logf func(string, ...any), quit <-chan struct{}, stopped chan<- struct{}) {
	defer close(stopped)
	for {
		wait := tick(eng, logf)
		t := time.NewTimer(wait)
		select {
		case <-quit:
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func tick(eng *engine.Engine, logf func(string, ...any)) (wait time.Duration) {
	defer func() {
		if r := recover(); r != nil {
			logf("main: engine panic: %v\n%s", r, debug.Stack())
			wait = time.Second
		}
	}()
	eng.Tick()
	return eng.Interval()
}
