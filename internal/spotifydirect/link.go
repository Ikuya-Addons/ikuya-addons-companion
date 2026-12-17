package spotifydirect

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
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
	// MsgSignIn is shown with the state starting while Spotify has no page the
	// extension can run in yet, because the player has to sign in first.
	MsgSignIn = "Sign in to Spotify to finish connecting."
)

// defaultAttachFor bounds the attach: finding the page takes up to 30 s, and
// the rest of it a little more. A Spotify that does not answer ends the run.
const defaultAttachFor = 45 * time.Second

// defaultConnectFor is how long the extension has to connect once Spotify is
// attached.
const defaultConnectFor = time.Minute

var (
	errUnsupported = errors.New("spotifydirect: no Spotify desktop app")
	// ErrDisabled is returned by Open when the Link is turned off or shut down.
	ErrDisabled = errors.New("spotifydirect: the direct connection is off")
	errExited   = errors.New("spotifydirect: Spotify exited while starting")
)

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

// The page connection can be asked whether its page still answers, which is
// what keeps a hidden Spotify window from being dropped as quiet.
var _ spicetify.Prober = (*Conn)(nil)

// Link starts the Spotify desktop app over private pipes and runs the
// extension in it, feeding the Source. Closing the pipes closes Spotify, so
// anything that ends the Link ends Spotify. It is safe for concurrent use.
//
// A Link starts disabled: Open does nothing until Enable. Disable and Shutdown
// stop an Open that is running and keep any later Open, such as one queued
// before the switch went off, from starting Spotify. Shutdown cannot be undone.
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
	attachLimit  time.Duration // for the whole attach, however many calls it makes
	onPoll       func()        // called after each look at the extension; for tests

	opening atomic.Bool
	ctl     sync.Mutex // held by Open for its whole run, and by Close

	mu          sync.Mutex // guards the fields below
	enabled     bool
	shut        bool
	state       string
	reason      string
	lateConnect bool // the state is failed only for want of the extension; a late connect still counts
	cur         *run
	gone        chan struct{} // closed when the Spotify of the last ended run has exited
	cancelOpen  context.CancelFunc
}

// run is one start of Spotify.
type run struct {
	pipe      *Pipe
	exited    chan struct{} // closed when the process has exited
	stop      chan struct{} // closed when the run is torn down
	serving   sync.WaitGroup
	ended     atomic.Bool  // the run is over: Spotify is gone or was torn down
	endedAt   atomic.Int64 // unix nanoseconds
	attached  atomic.Bool  // the page was attached (set under the Link's lock)
	endLogged atomic.Bool

	cmu      sync.Mutex // guards conn and released
	conn     spicetify.MessageConn
	released bool
}

// setConn records the connection, or closes it when the run was released first.
func (r *run) setConn(c spicetify.MessageConn) {
	r.cmu.Lock()
	if r.released {
		r.cmu.Unlock()
		_ = c.Close()
		return
	}
	r.conn = c
	r.cmu.Unlock()
}

// pageHolder is implemented by a connection that can say whether a Spotify page
// has been seen.
type pageHolder interface{ SawPage() bool }

// waitingForPage reports whether the run is attached to the browser but no
// Spotify page has shown up: the player has to sign in first. A page whose
// setup failed does not count as waiting.
func (r *run) waitingForPage() bool {
	r.cmu.Lock()
	c := r.conn
	r.cmu.Unlock()
	h, ok := c.(pageHolder)
	return ok && !h.SawPage()
}

// release closes the connection and the pipes of the run; Spotify exits a few
// seconds after. It is safe to call more than once.
func (r *run) release() {
	r.cmu.Lock()
	first := !r.released
	r.released = true
	c := r.conn
	r.cmu.Unlock()
	if !first {
		return
	}
	close(r.stop)
	if c != nil {
		_ = c.Close()
	}
	_ = r.pipe.Close()
}

// contextCloser is implemented by a Launcher whose Close can be asked to stop.
type contextCloser interface {
	CloseContext(ctx context.Context, exe string, graceful time.Duration) error
}

// NewLink returns a Link in the state off. Nothing is started until Enable
// and Open.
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
		attachLimit:  defaultAttachFor,
		state:        StateOff,
	}
	l.connected = func() bool { return l.o.Source != nil && l.o.Source.Connected() }
	return l
}

// Enable lets Open start Spotify. It does nothing after Shutdown.
func (l *Link) Enable() {
	l.mu.Lock()
	if !l.shut {
		l.enabled = true
	}
	l.mu.Unlock()
}

// Disable stops an Open that is running and makes later calls of Open return at
// once, until Enable. It does not close a Spotify that is already attached:
// Close does. It returns at once.
func (l *Link) Disable() {
	l.mu.Lock()
	l.enabled = false
	cancel := l.cancelOpen
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// State is cheap and does no I/O. The reason is a fixed sentence, set for
// failed and unsupported and empty otherwise.
func (l *Link) State() (state, reason string) {
	l.mu.Lock()
	state, reason, cur, late := l.state, l.reason, l.cur, l.lateConnect
	l.mu.Unlock()
	if (state == StateStarting || (state == StateFailed && late)) && cur != nil && !cur.ended.Load() && l.connected() {
		return StateConnected, ""
	}
	if state == StateStarting && cur != nil && cur.waitingForPage() {
		return state, MsgSignIn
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
	l.state, l.reason, l.lateConnect = state, reason, false
	l.mu.Unlock()
}

// fail records a failed attempt and its one fixed reason word for the log.
func (l *Link) fail(word, sentence string) {
	l.set(StateFailed, sentence)
	l.o.Logf("spotify: direct connection failed: %s", word)
}

// logEnded logs the end of an attached run, once.
func (l *Link) logEnded(r *run) {
	if r.attached.Load() && r.endLogged.CompareAndSwap(false, true) {
		l.o.Logf("spotify: direct connection ended")
	}
}

// Open closes any running Spotify, starts it, attaches to its page and serves
// its extension in the background. It returns when Spotify has been attached
// (the extension has not necessarily connected yet: State says). A call while
// another is running returns at once with no error; a call while the Link is
// disabled returns ErrDisabled. Disable and Close end it early. It blocks, so
// it belongs on a worker.
func (l *Link) Open(ctx context.Context) error {
	if !l.opening.CompareAndSwap(false, true) {
		return nil
	}
	defer l.opening.Store(false)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	l.mu.Lock()
	if !l.enabled {
		l.mu.Unlock()
		return ErrDisabled
	}
	l.cancelOpen = cancel
	l.mu.Unlock()
	l.ctl.Lock()
	defer l.ctl.Unlock()

	// stopped ends an attempt that was cancelled: the Link is off.
	stopped := func() error {
		l.set(StateOff, "")
		return ctx.Err()
	}
	if ctx.Err() != nil {
		return stopped()
	}
	l.teardown(ctx, true)
	exe, ok := l.o.Exe()
	if !ok {
		reason, why := MsgNotFound, "no Spotify desktop app found"
		if l.storeBuild() {
			reason, why = MsgStoreBuild, "Spotify is the Microsoft Store version"
		}
		l.set(StateUnsupported, reason)
		l.o.Logf("spotify: direct connection failed: unsupported (%s)", why)
		return errUnsupported
	}
	l.set(StateStarting, "")
	l.o.Logf("spotify: starting Spotify for the direct connection")

	ids, err := l.o.Launcher.Running(exe)
	if err != nil {
		l.fail("list", MsgNotStarted)
		return err
	}
	if len(ids) > 0 {
		if err := l.closeSpotify(ctx, exe); err != nil {
			if ctx.Err() != nil {
				return stopped()
			}
			l.fail("close", MsgNotClosed)
			return err
		}
	}
	if ctx.Err() != nil {
		return stopped()
	}
	r, w, wait, err := l.o.Launcher.Start(exe)
	if err != nil {
		l.fail("start", MsgNotStarted)
		return err
	}
	run := &run{
		pipe:   NewPipe(r, w),
		exited: make(chan struct{}),
		stop:   make(chan struct{}),
	}
	// The run is published before anything can end it.
	l.mu.Lock()
	l.cur = run
	l.mu.Unlock()
	go func() {
		_ = wait()
		close(run.exited)
		l.runEnded(run)
	}()
	actx, acancel := context.WithTimeout(ctx, l.attachLimit)
	conn, err := l.attach(actx, run.pipe, l.o.Scripts)
	acancel()
	if err != nil {
		l.dropRun(ctx, run)
		if ctx.Err() != nil {
			return stopped()
		}
		l.fail("attach", MsgNoAnswer)
		return err
	}
	run.setConn(conn)
	l.mu.Lock()
	if ctx.Err() != nil || !l.enabled {
		l.mu.Unlock()
		l.dropRun(ctx, run)
		return stopped()
	}
	run.attached.Store(true)
	exited := run.ended.Load()
	if exited {
		l.state, l.reason = StateNeedsReopen, ""
	}
	l.mu.Unlock()
	l.o.Logf("spotify: direct connection attached")
	if exited {
		run.release()
		l.logEnded(run)
		return errExited
	}
	run.serving.Go(func() {
		_ = l.serve(l.o.Source, conn, l.o.Logf)
		l.runEnded(run)
	})
	go l.watchConnect(run, l.o.Now().Add(l.connectLimit))
	return nil
}

// closeSpotify closes the running Spotify, ending early when ctx ends. A
// Launcher without CloseContext is left to finish in the background.
func (l *Link) closeSpotify(ctx context.Context, exe string) error {
	if cc, ok := l.o.Launcher.(contextCloser); ok {
		return cc.CloseContext(ctx, exe, gracefulClose)
	}
	done := make(chan error, 1)
	go func() { done <- l.o.Launcher.Close(exe, gracefulClose) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// dropRun ends a run that did not become a working connection.
func (l *Link) dropRun(ctx context.Context, r *run) {
	r.ended.CompareAndSwap(false, true)
	r.release()
	l.mu.Lock()
	if l.cur == r {
		l.cur = nil
	}
	l.gone = r.exited // WaitGone waits for this Spotify even when ctx has ended
	l.mu.Unlock()
	l.waitExit(ctx, r)
}

// runEnded handles the end of a run's Spotify or message loop, whichever is
// first: the pipes are closed and, once the page was attached and unless the
// run was torn down on purpose, the Link says it needs reopening. A run that
// ends before it was attached is dealt with by Open.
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
	changed := l.cur == r && r.attached.Load() && (l.state == StateStarting || (l.state == StateFailed && l.lateConnect))
	if changed {
		l.state, l.reason, l.lateConnect = StateNeedsReopen, "", false
	}
	l.mu.Unlock()
	if changed {
		l.logEnded(r)
	}
}

// watchConnect fails the run when the extension has not connected by the
// deadline. The run is not given up: a connect that comes later still shows.
func (l *Link) watchConnect(r *run, deadline time.Time) {
	t := time.NewTicker(l.pollEvery)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		if r.waitingForPage() {
			// Signing in can take as long as the player likes; the time to
			// connect counts from when the page appears.
			deadline = l.o.Now().Add(l.connectLimit)
		}
		done := l.pollConnect(r, deadline)
		if l.onPoll != nil {
			l.onPoll()
		}
		if done {
			return
		}
	}
}

// pollConnect looks once; it reports whether the watching is over.
func (l *Link) pollConnect(r *run, deadline time.Time) bool {
	if l.connected() {
		return true
	}
	if l.o.Now().Before(deadline) {
		return false
	}
	l.mu.Lock()
	timedOut := l.cur == r && l.state == StateStarting
	if timedOut {
		l.state, l.reason, l.lateConnect = StateFailed, MsgNoExtension, true
	}
	l.mu.Unlock()
	if timedOut {
		l.o.Logf("spotify: direct connection failed: connect")
	}
	return true
}

// waitExit waits a little for the process of r to go after its pipes closed.
func (l *Link) waitExit(ctx context.Context, r *run) {
	t := time.NewTimer(l.exitWait)
	defer t.Stop()
	select {
	case <-r.exited:
	case <-t.C:
	case <-ctx.Done():
	}
}

// teardown ends the current run, if any, and waits for its message loop and,
// when waitForExit is set, for Spotify to go (or ctx to end). The caller holds
// ctl.
func (l *Link) teardown(ctx context.Context, waitForExit bool) {
	l.mu.Lock()
	r := l.cur
	l.cur = nil
	if r != nil {
		l.gone = r.exited
	}
	l.mu.Unlock()
	if r == nil {
		return
	}
	if r.ended.CompareAndSwap(false, true) {
		r.endedAt.Store(l.o.Now().UnixNano())
	}
	r.release()
	r.serving.Wait()
	l.logEnded(r)
	if waitForExit {
		l.waitExit(ctx, r)
	}
}

// Close closes the pipes, which closes Spotify, ends an Open that is running
// and leaves the Link off. It does not change whether Open is allowed (see
// Disable) and does not wait for Spotify to exit, which it does by itself a few
// seconds after; it returns promptly.
func (l *Link) Close() error {
	l.mu.Lock()
	cancel := l.cancelOpen
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	l.ctl.Lock()
	defer l.ctl.Unlock()
	l.teardown(context.Background(), false)
	l.set(StateOff, "")
	return nil
}

// WaitGone waits, for at most d, until the Spotify this Link started last has
// exited. It returns at once when there is none. It looks at nothing but the
// process the Link itself started, whose exit it already watches.
func (l *Link) WaitGone(d time.Duration) {
	l.mu.Lock()
	g := l.gone
	l.mu.Unlock()
	if g == nil {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-g:
	case <-t.C:
	}
}

// Shutdown is Disable and Close for good: Enable has no effect afterwards, so nothing can
// start Spotify again.
func (l *Link) Shutdown() error {
	l.mu.Lock()
	l.shut = true
	l.mu.Unlock()
	l.Disable()
	return l.Close()
}
