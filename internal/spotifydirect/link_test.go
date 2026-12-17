package spotifydirect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

// order records what the Link did, across the fakes.
type order struct {
	mu sync.Mutex
	s  []string
}

func (o *order) add(x string) {
	o.mu.Lock()
	o.s = append(o.s, x)
	o.mu.Unlock()
}

func (o *order) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.s...)
}

type fakeLauncher struct {
	ord      *order
	mu       sync.Mutex
	running  []uint32
	runErr   error
	closeErr error
	startErr error
	exit     chan struct{} // closed to make the started process exit
	kill     func()        // closes exit once, whoever asks first
	peerW    *io.PipeWriter
	starts   int
	// closeGate, when set, makes Close block until it is closed, or, through
	// CloseContext, until the context ends.
	closeGate chan struct{}
	told      atomic.Bool // CloseContext was told to stop
	exitNow   bool        // the started process exits before Start returns
	onStart   func()      // runs inside Start
	// lingerGate, when set, keeps the process from being reported gone until it is
	// closed, as a Spotify that takes a while to go.
	lingerGate chan struct{}
}

func (f *fakeLauncher) Running(string) ([]uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint32(nil), f.running...), f.runErr
}

// CloseContext is what a launcher that can be told to stop looks like.
func (f *fakeLauncher) CloseContext(ctx context.Context, exe string, d time.Duration) error {
	f.mu.Lock()
	gate := f.closeGate
	f.mu.Unlock()
	if gate != nil {
		f.ord.add("close")
		select {
		case <-gate:
		case <-ctx.Done():
			f.told.Store(true)
			return ctx.Err()
		}
		f.mu.Lock()
		f.running = nil
		f.mu.Unlock()
		return f.closeErr
	}
	return f.Close(exe, d)
}

func (f *fakeLauncher) Close(string, time.Duration) error {
	f.ord.add("close")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closeErr == nil {
		f.running = nil
	}
	return f.closeErr
}

func (f *fakeLauncher) StartPlain(string) error { return nil }

func (f *fakeLauncher) Start(string) (io.ReadCloser, io.WriteCloser, func() error, error) {
	f.ord.add("start")
	if f.startErr != nil {
		return nil, nil, nil, f.startErr
	}
	f.mu.Lock()
	f.starts++
	f.exit = make(chan struct{})
	exit := f.exit
	var once sync.Once
	f.kill = func() { once.Do(func() { close(exit) }) }
	f.mu.Unlock()
	appToUs, peerW := io.Pipe()
	peerR, usToApp := io.Pipe()
	f.peerW = peerW
	if f.onStart != nil {
		f.onStart()
	}
	if f.exitNow {
		f.kill()
		_ = peerW.Close()
	}
	go func() {
		// The app reads nothing; it exits when we close our end or when told.
		_, _ = io.Copy(io.Discard, peerR)
		<-exit
	}()
	linger := f.lingerGate
	wait := func() error {
		select {
		case <-exit:
		case <-time.After(time.Hour):
		}
		if linger != nil {
			<-linger
		}
		return nil
	}
	// Closing our write end is how the real app notices; model that as the exit.
	return appToUs, &exitOnClose{WriteCloser: usToApp, kill: f.kill, peerW: peerW}, wait, nil
}

// exitOnClose makes the fake process exit shortly after the companion closes its
// write end, as Spotify does.
type exitOnClose struct {
	io.WriteCloser
	kill  func()
	peerW *io.PipeWriter
	once  sync.Once
}

func (e *exitOnClose) Close() error {
	e.once.Do(func() {
		e.kill()
		_ = e.peerW.Close()
	})
	return e.WriteCloser.Close()
}

func (f *fakeLauncher) crash() {
	f.mu.Lock()
	kill := f.kill
	f.mu.Unlock()
	kill()
	_ = f.peerW.Close()
}

type fakeConn struct {
	closed chan struct{}
	once   sync.Once
	// noPage makes the connection report that it has no Spotify page.
	noPage atomic.Bool
}

func (c *fakeConn) SawPage() bool { return !c.noPage.Load() }

func newFakeConn() *fakeConn { return &fakeConn{closed: make(chan struct{})} }

func (c *fakeConn) ReadTextIdle(time.Duration) (string, error) {
	<-c.closed
	return "", ErrClosed
}
func (c *fakeConn) WriteText(string) error { return nil }
func (c *fakeConn) Close() error           { c.once.Do(func() { close(c.closed) }); return nil }

type linkRig struct {
	l         *Link
	ord       *order
	f         *fakeLauncher
	connected atomic.Bool
	attachErr error
	logs      []string
	logMu     sync.Mutex
	exeOK     bool
	store     bool
	now       atomic.Int64
	connMu    sync.Mutex
	conns     []*fakeConn
}

func (r *linkRig) lastConn() *fakeConn {
	r.connMu.Lock()
	defer r.connMu.Unlock()
	if len(r.conns) == 0 {
		return nil
	}
	return r.conns[len(r.conns)-1]
}

func newRig(t *testing.T) *linkRig {
	t.Helper()
	r := &linkRig{ord: &order{}, exeOK: true}
	r.f = &fakeLauncher{ord: r.ord, exit: make(chan struct{})}
	r.now.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	r.l = NewLink(LinkOptions{
		Launcher: r.f,
		Exe:      func() (string, bool) { return "C:\\Spotify\\Spotify.exe", r.exeOK },
		Source:   spicetify.NewSource(time.Now, nil),
		Scripts:  []string{"a", "b"},
		Logf: func(f string, a ...any) {
			r.logMu.Lock()
			r.logs = append(r.logs, fmt.Sprintf(f, a...))
			r.logMu.Unlock()
		},
		Now: func() time.Time { return time.Unix(0, r.now.Load()) },
	})
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		r.ord.add("attach")
		if r.attachErr != nil {
			return nil, r.attachErr
		}
		c := newFakeConn()
		r.connMu.Lock()
		r.conns = append(r.conns, c)
		r.connMu.Unlock()
		return c, nil
	}
	r.l.serve = func(_ *spicetify.Source, c spicetify.MessageConn, _ func(string, ...any)) error {
		r.ord.add("serve")
		_, err := c.ReadTextIdle(0)
		return err
	}
	r.l.Enable()
	r.l.connected = r.connected.Load
	r.l.storeBuild = func() bool { return r.store }
	r.l.pollEvery = 2 * time.Millisecond
	r.l.exitWait = time.Second
	t.Cleanup(func() { _ = r.l.Close() })
	return r
}

func (r *linkRig) advance(d time.Duration) { r.now.Add(int64(d)) }

// watchPolls counts the looks the connect watcher takes; set it before Open.
func (r *linkRig) watchPolls() *atomic.Int64 {
	var n atomic.Int64
	r.l.onPoll = func() { n.Add(1) }
	return &n
}

// afterPolls waits until the watcher has looked at least twice more, so a look
// that began before the clock moved has been followed by one that began after.
func afterPolls(t *testing.T, n *atomic.Int64) {
	t.Helper()
	want := n.Load() + 2
	waitFor(t, "the watcher to look again", func() bool { return n.Load() >= want })
}

func (r *linkRig) logged() []string {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return append([]string(nil), r.logs...)
}

func (r *linkRig) hasLog(s string) bool { return slices.Contains(r.logged(), s) }

func stateIs(t *testing.T, l *Link, want string) {
	t.Helper()
	waitFor(t, "state "+want, func() bool { s, _ := l.State(); return s == want })
}

func TestOpenOrderCloseStartAttachServe(t *testing.T) {
	r := newRig(t)
	r.f.running = []uint32{7}
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatalf("Open: %v", err)
	}
	waitFor(t, "serve", func() bool { return len(r.ord.list()) == 4 })
	want := []string{"close", "start", "attach", "serve"}
	if got := r.ord.list(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if !r.hasLog("spotify: starting Spotify for the direct connection") || !r.hasLog("spotify: direct connection attached") {
		t.Fatalf("log = %v", r.logged())
	}
}

func TestOpenWithNothingRunningDoesNotClose(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "serve", func() bool { return len(r.ord.list()) == 3 })
	if got := strings.Join(r.ord.list(), ","); got != "start,attach,serve" {
		t.Fatalf("order = %s", got)
	}
}

func TestStateStartingThenConnected(t *testing.T) {
	r := newRig(t)
	if s, _ := r.l.State(); s != StateOff {
		t.Fatalf("fresh state = %s", s)
	}
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s, _ := r.l.State(); s != StateStarting {
		t.Fatalf("after attach, extension silent: state = %s", s)
	}
	r.connected.Store(true)
	if s, why := r.l.State(); s != StateConnected || why != "" {
		t.Fatalf("state = %s %q", s, why)
	}
}

func TestPipeLossMeansNeedsReopen(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.connected.Store(true)
	stateIs(t, r.l, StateConnected)
	r.f.crash()
	stateIs(t, r.l, StateNeedsReopen)
	if !r.hasLog("spotify: direct connection ended") {
		t.Fatalf("log = %v", r.logged())
	}
	n := 0
	for _, l := range r.logged() {
		if l == "spotify: direct connection ended" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("ended logged %d times", n)
	}
}

func TestUnsupportedSentences(t *testing.T) {
	for _, tc := range []struct {
		store bool
		want  string
	}{{false, MsgNotFound}, {true, MsgStoreBuild}} {
		r := newRig(t)
		r.exeOK, r.store = false, tc.store
		if err := r.l.Open(context.Background()); err == nil {
			t.Fatal("Open succeeded without Spotify")
		}
		if s, why := r.l.State(); s != StateUnsupported || why != tc.want {
			t.Fatalf("state = %s %q", s, why)
		}
		if len(r.ord.list()) != 0 {
			t.Fatalf("something ran: %v", r.ord.list())
		}
	}
}

func TestOpenWhenSpotifyWillNotClose(t *testing.T) {
	r := newRig(t)
	r.f.running = []uint32{1}
	r.f.closeErr = errors.New("stuck")
	if err := r.l.Open(context.Background()); err == nil {
		t.Fatal("Open succeeded")
	}
	if s, why := r.l.State(); s != StateFailed || why != MsgNotClosed {
		t.Fatalf("state = %s %q", s, why)
	}
	if got := strings.Join(r.ord.list(), ","); got != "close" {
		t.Fatalf("order = %s: nothing may be started", got)
	}
	if !r.hasLog("spotify: direct connection failed: close") {
		t.Fatalf("log = %v", r.logged())
	}
}

func TestOpenStartFailure(t *testing.T) {
	r := newRig(t)
	r.f.startErr = errors.New(`C:\secret\path boom`)
	_ = r.l.Open(context.Background())
	s, why := r.l.State()
	if s != StateFailed || why != MsgNotStarted {
		t.Fatalf("state = %s %q", s, why)
	}
	for _, l := range r.logged() {
		if strings.Contains(l, "secret") {
			t.Fatalf("raw error in log: %s", l)
		}
	}
}

func TestOpenAttachFailureClosesThePipes(t *testing.T) {
	r := newRig(t)
	r.attachErr = ErrNoPage
	_ = r.l.Open(context.Background())
	if s, why := r.l.State(); s != StateFailed || why != MsgNoAnswer {
		t.Fatalf("state = %s %q", s, why)
	}
	select {
	case <-r.f.exit:
	case <-time.After(2 * time.Second):
		t.Fatal("the pipes were left open after a failed attach")
	}
}

func TestExtensionNeverConnectsFails(t *testing.T) {
	r := newRig(t)
	polls := r.watchPolls()
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s, _ := r.l.State(); s != StateStarting {
		t.Fatalf("state = %s", s)
	}
	r.advance(59 * time.Second)
	afterPolls(t, polls)
	if s, _ := r.l.State(); s != StateStarting {
		t.Fatalf("state at 59 s = %s", s)
	}
	r.advance(2 * time.Second)
	stateIs(t, r.l, StateFailed)
	if _, why := r.l.State(); why != MsgNoExtension {
		t.Fatalf("reason = %q", why)
	}
	if !r.hasLog("spotify: direct connection failed: connect") {
		t.Fatalf("log = %v", r.logged())
	}
}

func TestExtensionConnectingInTimeStaysConnected(t *testing.T) {
	r := newRig(t)
	polls := r.watchPolls()
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.advance(30 * time.Second)
	r.connected.Store(true)
	// One look after the connect ends the watching, so the clock can move on.
	want := polls.Load() + 1
	waitFor(t, "the watcher to see the connect", func() bool { return polls.Load() >= want })
	r.advance(2 * time.Minute)
	if s, _ := r.l.State(); s != StateConnected {
		t.Fatalf("state = %s", s)
	}
}

func TestSecondOpenWhileOpeningReturnsAtOnce(t *testing.T) {
	r := newRig(t)
	gate := make(chan struct{})
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		<-gate
		return newFakeConn(), nil
	}
	done := make(chan error, 1)
	go func() { done <- r.l.Open(context.Background()) }()
	waitFor(t, "first Open to start", func() bool { return len(r.ord.list()) == 1 })
	start := time.Now()
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatalf("second Open: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("second Open waited")
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r.f.starts != 1 {
		t.Fatalf("Spotify started %d times", r.f.starts)
	}
}

func TestReopenReplacesTheRun(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := r.f.exit
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	default:
		t.Fatal("the first Spotify was not closed")
	}
	if r.f.starts != 2 {
		t.Fatalf("starts = %d", r.f.starts)
	}
	if s, _ := r.l.State(); s != StateStarting {
		t.Fatalf("state = %s", s)
	}
}

func TestCloseClosesSpotifyAndEndsOpen(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	exit := r.f.exit
	if err := r.l.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exit:
	default:
		t.Fatal("Close left the pipes open")
	}
	if s, _ := r.l.State(); s != StateOff {
		t.Fatalf("state = %s", s)
	}
	if err := r.l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestCloseCancelsAnOpenInProgress(t *testing.T) {
	r := newRig(t)
	attaching := make(chan struct{})
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		close(attaching)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- r.l.Open(context.Background()) }()
	<-attaching
	if err := r.l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("Open succeeded after Close")
	}
	if s, _ := r.l.State(); s != StateOff {
		t.Fatalf("state = %s", s)
	}
}

func TestStray(t *testing.T) {
	r := newRig(t)
	// Nothing started, nothing running.
	if r.l.Stray() {
		t.Fatal("stray with nothing running")
	}
	// A Spotify the Link did not start.
	r.f.running = []uint32{4}
	if !r.l.Stray() {
		t.Fatal("a Spotify the Link did not start is stray")
	}
	// Ours is live: the processes belong to it.
	r.f.running = nil
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.f.running = []uint32{4, 5, 6}
	if r.l.Stray() {
		t.Fatal("the Link's own Spotify is not stray")
	}
	// Ours is gone and another one runs: stray, but only after the grace.
	r.f.crash()
	stateIs(t, r.l, StateNeedsReopen)
	if r.l.Stray() {
		t.Fatal("stray straight after the Link's Spotify ended: its processes are still going")
	}
	r.advance(6 * time.Second)
	if !r.l.Stray() {
		t.Fatal("another Spotify after ours is stray")
	}
	// The player closed Spotify: nothing is running, nothing to reopen.
	r.f.running = nil
	if r.l.Stray() {
		t.Fatal("stray with nothing running")
	}
}

func TestStrayNeverWhileOpeningOrWithoutExe(t *testing.T) {
	r := newRig(t)
	r.f.running = []uint32{4}
	r.exeOK = false
	if r.l.Stray() {
		t.Fatal("stray without a Spotify app")
	}
	r.exeOK = true
	r.l.opening.Store(true)
	if r.l.Stray() {
		t.Fatal("stray while opening")
	}
	r.l.opening.Store(false)
}

func timed(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s took more than 2 s", what)
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestCloseWhileClosingARunningSpotify(t *testing.T) {
	r := newRig(t)
	r.f.running = []uint32{1}
	r.f.closeGate = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- r.l.Open(context.Background()) }()
	waitFor(t, "the close stage", func() bool { return len(r.ord.list()) == 1 })
	timed(t, "Close", func() { _ = r.l.Close() })
	if err := <-done; err == nil {
		t.Fatal("Open succeeded")
	}
	if !r.f.told.Load() {
		t.Fatal("the launcher was not told to stop")
	}
	if s, _ := r.l.State(); s != StateOff {
		t.Fatalf("state = %s", s)
	}
	if got := strings.Join(r.ord.list(), ","); got != "close" {
		t.Fatalf("order = %s: nothing may be started", got)
	}
}

func TestCloseWhileStarting(t *testing.T) {
	r := newRig(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	r.f.onStart = func() {
		close(entered)
		<-release // Start is blocked until the test lets it go
	}
	opened := make(chan error, 1)
	go func() { opened <- r.l.Open(context.Background()) }()
	<-entered
	closed := make(chan struct{})
	go func() { _ = r.l.Close(); close(closed) }()
	// Whether Close has cancelled the Open yet or not, it ends with the Link
	// off and the pipes released, so the order of the two does not matter.
	close(release)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return")
	}
	select {
	case <-opened:
	case <-time.After(2 * time.Second):
		t.Fatal("Open did not return")
	}
	if s, _ := r.l.State(); s != StateOff {
		t.Fatalf("state = %s", s)
	}
	if !isClosed(r.f.exit) {
		t.Fatal("the pipes were left open")
	}
}

func TestCloseWhileAttachingReleasesThePipe(t *testing.T) {
	r := newRig(t)
	attaching := make(chan struct{})
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		close(attaching)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- r.l.Open(context.Background()) }()
	<-attaching
	timed(t, "Close", func() { _ = r.l.Close() })
	if err := <-done; err == nil {
		t.Fatal("Open succeeded")
	}
	if s, _ := r.l.State(); s != StateOff || !isClosed(r.f.exit) {
		t.Fatalf("state = %s, released = %v", s, isClosed(r.f.exit))
	}
}

func TestCloseWhileWaitingForTheExtension(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	timed(t, "Close", func() { _ = r.l.Close() })
	if s, _ := r.l.State(); s != StateOff || !isClosed(r.f.exit) || !isClosed(r.lastConn().closed) {
		t.Fatalf("state = %s", s)
	}
}

func TestOpenAfterShutdownStartsNothing(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.l.Shutdown(); err != nil {
		t.Fatal(err)
	}
	r.l.Enable() // has no effect
	if err := r.l.Open(context.Background()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("Open after Shutdown: %v", err)
	}
	if r.f.starts != 1 {
		t.Fatalf("Spotify started %d times", r.f.starts)
	}
	if s, _ := r.l.State(); s != StateOff {
		t.Fatalf("state = %s", s)
	}
}

func TestAnOpenRequestedBeforeTurnOffStartsNothing(t *testing.T) {
	r := newRig(t)
	r.l.Disable() // the switch went off; an Open queued earlier now runs
	if err := r.l.Open(context.Background()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("Open: %v", err)
	}
	if len(r.ord.list()) != 0 {
		t.Fatalf("something ran: %v", r.ord.list())
	}
}

func TestOnThenOffThenOnWorks(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.l.Disable()
	_ = r.l.Close()
	if s, _ := r.l.State(); s != StateOff {
		t.Fatalf("state = %s", s)
	}
	r.l.Enable()
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatalf("Open after on again: %v", err)
	}
	if r.f.starts != 2 {
		t.Fatalf("starts = %d", r.f.starts)
	}
	if s, _ := r.l.State(); s != StateStarting {
		t.Fatalf("state = %s", s)
	}
}

func TestSpotifyExitingAtAnyPointOfOpenNeverLeavesStarting(t *testing.T) {
	t.Run("before the page answers", func(t *testing.T) {
		r := newRig(t)
		r.f.exitNow = true
		r.attachErr = ErrNoPage
		_ = r.l.Open(context.Background())
		if s, why := r.l.State(); s != StateFailed || why != MsgNoAnswer {
			t.Fatalf("state = %s %q", s, why)
		}
		if !isClosed(r.f.exit) {
			t.Fatal("pipes left open")
		}
	})
	t.Run("exited although the page answered", func(t *testing.T) {
		r := newRig(t)
		r.f.exitNow = true
		_ = r.l.Open(context.Background()) // either order of the exit and the answer is possible
		stateIs(t, r.l, StateNeedsReopen)
		waitFor(t, "the connection to close", func() bool { c := r.lastConn(); return c != nil && isClosed(c.closed) })
	})
	t.Run("while attaching", func(t *testing.T) {
		r := newRig(t)
		r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
			r.f.crash()
			// Return only once the exit has been seen.
			waitFor(t, "the exit to be seen", func() bool {
				r.l.mu.Lock()
				defer r.l.mu.Unlock()
				return r.l.cur != nil && r.l.cur.ended.Load()
			})
			c := newFakeConn()
			r.connMu.Lock()
			r.conns = append(r.conns, c)
			r.connMu.Unlock()
			return c, nil
		}
		_ = r.l.Open(context.Background())
		stateIs(t, r.l, StateNeedsReopen)
		waitFor(t, "the connection to close", func() bool { c := r.lastConn(); return c != nil && isClosed(c.closed) })
		if got := countLogs(r, "spotify: direct connection ended"); got != 1 {
			t.Fatalf("ended logged %d times", got)
		}
	})
}

func countLogs(r *linkRig, line string) int {
	n := 0
	for _, l := range r.logged() {
		if l == line {
			n++
		}
	}
	return n
}

func TestALateConnectStillShows(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.advance(61 * time.Second)
	stateIs(t, r.l, StateFailed)
	r.connected.Store(true)
	if s, why := r.l.State(); s != StateConnected || why != "" {
		t.Fatalf("after a late connect: %s %q", s, why)
	}
	r.f.crash()
	stateIs(t, r.l, StateNeedsReopen)
}

func TestEndedIsLoggedOncePerRun(t *testing.T) {
	r := newRig(t)
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.f.crash()
	stateIs(t, r.l, StateNeedsReopen)
	_ = r.l.Close()
	if got := countLogs(r, "spotify: direct connection ended"); got != 1 {
		t.Fatalf("ended logged %d times", got)
	}
}

func TestListingProcessesFailsWithItsOwnWord(t *testing.T) {
	r := newRig(t)
	r.f.runErr = errors.New("denied")
	_ = r.l.Open(context.Background())
	if s, why := r.l.State(); s != StateFailed || why != MsgNotStarted {
		t.Fatalf("state = %s %q", s, why)
	}
	if !r.hasLog("spotify: direct connection failed: list") {
		t.Fatalf("log = %v", r.logged())
	}
}

func TestAnAttachThatNeverAnswersEndsTheRun(t *testing.T) {
	r := newRig(t)
	r.l.attachLimit = 30 * time.Millisecond
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		<-ctx.Done() // a peer that never answers the first call
		return nil, ctx.Err()
	}
	if err := r.l.Open(context.Background()); err == nil {
		t.Fatal("Open succeeded")
	}
	if s, why := r.l.State(); s != StateFailed || why != MsgNoAnswer {
		t.Fatalf("state = %s %q", s, why)
	}
	if !isClosed(r.f.exit) {
		t.Fatal("the pipes were left open")
	}
	// Reopen works again.
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		return newFakeConn(), nil
	}
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatalf("Open after the failure: %v", err)
	}
}

func TestARealAttachToASilentPeerEndsTheRun(t *testing.T) {
	r := newRig(t)
	r.l.attachLimit = 30 * time.Millisecond
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		c, err := Attach(ctx, p, scripts) // the fake process never reads or answers
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	if err := r.l.Open(context.Background()); err == nil {
		t.Fatal("Open succeeded")
	}
	if s, why := r.l.State(); s != StateFailed || why != MsgNoAnswer {
		t.Fatalf("state = %s %q", s, why)
	}
}

func TestWaitingForTheSignInKeepsTheRunAndDoesNotFailAtTheLimit(t *testing.T) {
	r := newRig(t)
	polls := r.watchPolls()
	conn := newFakeConn()
	conn.noPage.Store(true)
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		return conn, nil
	}
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s, why := r.l.State(); s != StateStarting || why != MsgSignIn {
		t.Fatalf("state = %s %q", s, why)
	}
	r.f.running = []uint32{4} // the run's own Spotify
	if r.l.Stray() {
		t.Fatal("automatic reopening would act on the Spotify the Link started")
	}
	// Longer than the limit: still waiting, not failed.
	r.advance(5 * time.Minute)
	afterPolls(t, polls)
	if s, why := r.l.State(); s != StateStarting || why != MsgSignIn {
		t.Fatalf("after the limit: state = %s %q", s, why)
	}
	// The player signed in and Spotify's page appeared.
	conn.noPage.Store(false)
	if s, why := r.l.State(); s != StateStarting || why != "" {
		t.Fatalf("with the page: state = %s %q", s, why)
	}
	r.connected.Store(true)
	if s, _ := r.l.State(); s != StateConnected {
		t.Fatalf("state = %s", s)
	}
}

func TestTheLimitCountsFromWhenTheSignInPageIsGone(t *testing.T) {
	r := newRig(t)
	polls := r.watchPolls()
	conn := newFakeConn()
	conn.noPage.Store(true)
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		return conn, nil
	}
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.advance(5 * time.Minute)
	afterPolls(t, polls)
	conn.noPage.Store(false) // a Spotify page was seen, whatever became of its setup
	afterPolls(t, polls)
	if s, why := r.l.State(); s != StateStarting || why != "" {
		t.Fatalf("after the page appeared: %s %q; the sign-in sentence must be gone", s, why)
	}
	r.advance(2 * time.Minute)
	stateIs(t, r.l, StateFailed)
}

func TestWaitGoneReturnsAtOnceWithNothingStartedAndAfterTheStartedSpotifyExited(t *testing.T) {
	r := newRig(t)
	began := time.Now()
	r.l.WaitGone(time.Minute)
	if time.Since(began) > time.Second {
		t.Fatal("waited with nothing started")
	}
	if err := r.l.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "serve", func() bool { return len(r.ord.list()) == 3 })
	_ = r.l.Close()
	r.l.WaitGone(10 * time.Second)
	r.l.mu.Lock()
	g := r.l.gone
	r.l.mu.Unlock()
	select {
	case <-g:
	default:
		t.Fatal("WaitGone returned before the Spotify it started had exited")
	}
}

func TestWaitGoneWaitsForASpotifyWhoseOpenWasCancelledMidStart(t *testing.T) {
	r := newRig(t)
	r.f.lingerGate = make(chan struct{})
	r.l.attach = func(ctx context.Context, p *Pipe, scripts []string) (spicetify.MessageConn, error) {
		r.ord.add("attach")
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- r.l.Open(context.Background()) }()
	waitFor(t, "attach", func() bool { return strings.Contains(strings.Join(r.ord.list(), ","), "attach") })
	r.l.Disable()
	<-done
	// The Spotify the Open started is still going: the wait runs its full time.
	began := time.Now()
	r.l.WaitGone(300 * time.Millisecond)
	if took := time.Since(began); took < 250*time.Millisecond {
		t.Fatalf("WaitGone returned after %v with the Spotify still running", took)
	}
	// And it ends as soon as that Spotify has gone.
	go func() { time.Sleep(50 * time.Millisecond); close(r.f.lingerGate) }()
	began = time.Now()
	r.l.WaitGone(10 * time.Second)
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("WaitGone took %v after the Spotify had gone", took)
	}
}
