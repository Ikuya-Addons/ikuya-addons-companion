package spotifydirect

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wowify/wowify/companion/internal/spicetify"
)

// The states of a Link, as State reports them.
const (
	StateOff         = "off"         // nothing started, or the Link was closed
	StateUnsupported = "unsupported" // there is no Spotify desktop app to start
	StateNeedsReopen = "needsReopen" // the Spotify this Link started is gone
	StateStarting    = "starting"    // Spotify is starting or its extension has not yet answered
	StateConnected   = "connected"   // the extension in Spotify is talking
	StateFailed      = "failed"      // the last attempt did not work; the reason says why
)

// gracefulClose is how long a running Spotify gets to close its windows.
const gracefulClose = 8 * time.Second

// The sentences State gives as the reason of a failure.
const (
	MsgStoreBuild  = "This is the Microsoft Store version of Spotify. Install Spotify from spotify.com to use this."
	MsgNotFound    = "Spotify was not found on this PC. Install it from spotify.com."
	MsgNotStarted  = "Spotify could not be started."
	MsgNoAnswer    = "Spotify started but did not answer. Try again."
	MsgNoExtension = "Spotify started but WoWify could not connect to it. Try again."
	MsgNotClosed   = "Spotify could not be closed. Close it yourself, then try again."
)

// defaultConnectFor is how long the extension has to connect once Spotify is
// attached.
const defaultConnectFor = time.Minute

var errUnsupported = errors.New("spotifydirect: no Spotify desktop app")

// LinkOptions are what a Link is made of.
type LinkOptions struct {
	Launcher Launcher
	// Exe returns the Spotify desktop app, as SpotifyExe does.
	Exe func() (string, bool)
	// Source receives what the extension in Spotify reports. It is the Link's
	// own: the Spicetify link has another.
	Source *spicetify.Source
	// Scripts are run in Spotify's page, as Scripts returns them.
	Scripts []string
	// Logf gets the rare events; nil for none.
	Logf func(string, ...any)
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Link starts the Spotify desktop app over private pipes and runs the
// extension in it, feeding the Source. Closing the pipes closes Spotify, so
// anything that ends the Link ends Spotify. It is safe for concurrent use.
type Link struct {
	o LinkOptions

	// Replaced by tests.
	attach       func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error)
	serve        func(src *spicetify.Source, conn spicetify.MessageConn, logf func(string, ...any)) error
	connected    func() bool
	storeBuild   func() bool
	connectLimit time.Duration
	pollEvery    time.Duration
	strayGrace   time.Duration
	exitWait     time.Duration

	opening atomic.Bool
	ctl     sync.Mutex // held by Open for its whole run, and by Close

	mu         sync.Mutex // guards the fields below
	state      string
	reason     string
	cur        *run
	cancelOpen context.CancelFunc
}

// run is one start of Spotify.
type run struct {
	pipe      *Pipe
	conn      spicetify.MessageConn
	exited    chan struct{} // closed when the process has exited
	serveDone chan struct{} // closed when the message loop has returned
	stop      chan struct{} // closed when the run is torn down
	ended     atomic.Bool   // the run is over: Spotify is gone or was torn down
	endedAt   atomic.Int64  // unix nanoseconds
	once      sync.Once
}

// NewLink returns a Link in the state off. Nothing is started until Open.
func NewLink(o LinkOptions) *Link {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	l := &Link{
		o: o,
		attach: func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
			c, err := Attach(ctx, p, scripts)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		serve:        spicetify.ServeTrusted,
		storeBuild:   StoreBuild,
		connectLimit: defaultConnectFor,
		pollEvery:    500 * time.Millisecond,
		strayGrace:   5 * time.Second,
		exitWait:     10 * time.Second,
		state:        StateOff,
	}
	l.connected = func() bool { return l.o.Source != nil && l.o.Source.Connected() }
	return l
}

// State is cheap and does no I/O. The reason is a fixed sentence, set for
// failed and unsupported and empty otherwise.
func (l *Link) State() (state, reason string) {
	l.mu.Lock()
	state, reason, cur := l.state, l.reason, l.cur
	l.mu.Unlock()
	if state == StateStarting && cur != nil && l.connected() {
		return StateConnected, ""
	}
	return state, reason
}

// Stray reports whether a Spotify is running that this Link did not start: it
// has not started one, or the one it started has gone and another is running.
// It looks at the processes, so it does I/O.
func (l *Link) Stray() bool {
	if l.opening.Load() {
		return false
	}
	exe, ok := l.o.Exe()
	if !ok {
		return false
	}
	l.mu.Lock()
	cur := l.cur
	l.mu.Unlock()
	if cur != nil {
		if !cur.ended.Load() {
			return false
		}
		// The processes of a Spotify that was just closed do not all go at the
		// same moment.
		if l.o.Now().Sub(time.Unix(0, cur.endedAt.Load())) < l.strayGrace {
			return false
		}
	}
	ids, err := l.o.Launcher.Running(exe)
	return err == nil && len(ids) > 0
}

func (l *Link) set(state, reason string) {
	l.mu.Lock()
	l.state, l.reason = state, reason
	l.mu.Unlock()
}

// fail records a failed attempt and its one fixed reason word for the log.
func (l *Link) fail(word, sentence string) {
	l.set(StateFailed, sentence)
	l.o.Logf("spotify: direct connection failed: %s", word)
}

// Open closes any running Spotify, starts it, attaches to its page and serves
// its extension in the background. It returns when Spotify has been attached
// (the extension has not necessarily connected yet: State says). A call while
// another is running returns at once with no error. It blocks, so it belongs
// on a worker.
func (l *Link) Open(ctx context.Context) error {
	if !l.opening.CompareAndSwap(false, true) {
		return nil
	}
	defer l.opening.Store(false)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	l.mu.Lock()
	l.cancelOpen = cancel
	l.mu.Unlock()
	l.ctl.Lock()
	defer l.ctl.Unlock()

	l.teardown(true)
	exe, ok := l.o.Exe()
	if !ok {
		reason := MsgNotFound
		if l.storeBuild() {
			reason = MsgStoreBuild
		}
		l.set(StateUnsupported, reason)
		l.o.Logf("spotify: direct connection failed: unsupported")
		return errUnsupported
	}
	l.set(StateStarting, "")
	l.o.Logf("spotify: starting Spotify for the direct connection")

	ids, err := l.o.Launcher.Running(exe)
	if err != nil {
		l.fail("start", MsgNotStarted)
		return err
	}
	if len(ids) > 0 {
		if err := l.o.Launcher.Close(exe, gracefulClose); err != nil {
			l.fail("close", MsgNotClosed)
			return err
		}
	}
	if ctx.Err() != nil {
		l.set(StateOff, "")
		return ctx.Err()
	}
	r, w, wait, err := l.o.Launcher.Start(exe)
	if err != nil {
		l.fail("start", MsgNotStarted)
		return err
	}
	run := &run{
		pipe:      NewPipe(r, w),
		exited:    make(chan struct{}),
		serveDone: make(chan struct{}),
		stop:      make(chan struct{}),
	}
	go func() {
		_ = wait()
		close(run.exited)
		l.runEnded(run)
	}()
	conn, err := l.attach(ctx, run.pipe, l.o.Scripts)
	if err != nil {
		l.teardownRun(run)
		if ctx.Err() != nil {
			l.set(StateOff, "")
			return ctx.Err()
		}
		l.fail("attach", MsgNoAnswer)
		return err
	}
	run.conn = conn
	l.mu.Lock()
	l.cur = run
	l.mu.Unlock()
	l.o.Logf("spotify: direct connection attached")
	go func() {
		defer close(run.serveDone)
		_ = l.serve(l.o.Source, conn, l.o.Logf)
		l.runEnded(run)
	}()
	go l.watchConnect(run, l.o.Now().Add(l.connectLimit))
	return nil
}

// runEnded handles the end of a run's Spotify or message loop, whichever is
// first: the pipes are closed and, unless the run was torn down on purpose or
// another state took over, the Link says it needs reopening.
func (l *Link) runEnded(r *run) {
	first := r.ended.CompareAndSwap(false, true)
	if first {
		r.endedAt.Store(l.o.Now().UnixNano())
	}
	r.release()
	if !first {
		return
	}
	l.mu.Lock()
	changed := l.cur == r && l.state == StateStarting
	if changed {
		l.state, l.reason = StateNeedsReopen, ""
	}
	l.mu.Unlock()
	if changed {
		l.o.Logf("spotify: direct connection ended")
	}
}

// release closes the pipes of the run; Spotify exits a few seconds after.
func (r *run) release() {
	r.once.Do(func() {
		close(r.stop)
		if r.conn != nil {
			_ = r.conn.Close()
		}
		_ = r.pipe.Close()
	})
}

// watchConnect fails the run when the extension has not connected by the
// deadline.
func (l *Link) watchConnect(r *run, deadline time.Time) {
	t := time.NewTicker(l.pollEvery)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		if l.connected() {
			return
		}
		if !l.o.Now().Before(deadline) {
			l.mu.Lock()
			timedOut := l.cur == r && l.state == StateStarting
			if timedOut {
				l.state, l.reason = StateFailed, MsgNoExtension
			}
			l.mu.Unlock()
			if timedOut {
				l.o.Logf("spotify: direct connection failed: connect")
			}
			return
		}
	}
}

// teardownRun ends a run that was never recorded as current.
func (l *Link) teardownRun(r *run) {
	r.ended.Store(true)
	r.release()
	l.waitExit(r)
}

// waitExit waits a little for the process of r to go after its pipes closed.
func (l *Link) waitExit(r *run) {
	t := time.NewTimer(l.exitWait)
	defer t.Stop()
	select {
	case <-r.exited:
	case <-t.C:
	}
}

// teardown ends the current run, if any, and waits for its message loop and,
// when waitForExit is set, for Spotify to go.
func (l *Link) teardown(waitForExit bool) {
	l.mu.Lock()
	r := l.cur
	l.cur = nil
	l.mu.Unlock()
	if r == nil {
		return
	}
	r.ended.Store(true)
	r.release()
	<-r.serveDone
	if waitForExit {
		l.waitExit(r)
	}
}

// Close closes the pipes, which closes Spotify, and leaves the Link off. It
// ends an Open that is running. It does not wait for Spotify to exit, which
// it does by itself a few seconds after; it still belongs on a worker.
func (l *Link) Close() error {
	l.mu.Lock()
	cancel := l.cancelOpen
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	l.ctl.Lock()
	defer l.ctl.Unlock()
	had := false
	l.mu.Lock()
	had = l.cur != nil
	l.mu.Unlock()
	l.teardown(false)
	l.set(StateOff, "")
	if had {
		l.o.Logf("spotify: direct connection ended")
	}
	return nil
}
