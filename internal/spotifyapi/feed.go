package spotifyapi

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

// FeedOptions configures a Feed.
type FeedOptions struct {
	Client *Client
	Source *spicetify.Source
	Follow func() Follow
	Linked func() bool // the game is linked; false stops all requests
	// Idle, when not nil and true, says that something else answers for the
	// player (the Spotify extension is connected): the feed then reads the state
	// only now and then, and nothing else on a timer. Nil means never idle.
	Idle     func() bool
	Hostname string
	Now      func() time.Time
	Logf     func(string, ...any)
}

// Cadence of the feed.
const (
	anyInterval     = 2 * time.Second  // state reads in FollowAny
	playingExtras   = 5 * time.Second  // extras (and PC-mode state) while playing
	pausedExtras    = 30 * time.Second // the same while paused
	warmupInterval  = time.Second      // reads until the feed is healthy
	retryInterval   = 2 * time.Second  // the wait after the first failed read
	maxRetry        = 60 * time.Second // the longest wait between failed reads
	afterCommand    = 300 * time.Millisecond
	confirmCommand  = 1200 * time.Millisecond // the second read after a command
	maxConfirms     = 16
	nudgeRecheck    = 700 * time.Millisecond
	libraryInterval = 5 * time.Minute
	libraryRetry    = time.Minute
	unlinkedPoll    = time.Second
	idleWait        = time.Hour
	idleInterval    = 30 * time.Second // state reads while idle
	idleCheck       = 2 * time.Second  // how often Idle is looked at while idle
	failWindow      = 10 * time.Second
	failLimit       = 3
	goodNeeded      = 2
)

// Feed feeds a spicetify.Source from the Web API. It polls the player, pushes
// state, queue and library into the Source, and answers the Source's
// requests as its Backend.
type Feed struct {
	o      FeedOptions
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}
	after  func(time.Duration) (<-chan time.Time, func())
	once   sync.Once

	changes chan struct{}

	cmdMu      sync.Mutex // guards the next three; never held across a request
	cmdQ       []*command // commands waiting for the worker, oldest first
	cmdRunning bool       // the worker is sending one
	cmdClosed  bool
	cmdWake    chan struct{} // capacity 1
	cmdDone    chan struct{} // closed when the worker has stopped

	mu           sync.Mutex // never held across a request
	healthy      bool
	signIn       bool
	premium      bool
	fatalNew     bool
	stateDue     time.Time
	confirms     []time.Time // reads still owed to commands, beyond stateDue
	resumeReq    bool
	onPC         bool   // the last state read showed this PC as the playing device
	pcID         string // that device's id
	likedGen     uint64 // bumped when the track changes and when a like is sent
	likedURI     string // the address of the Liked Songs row
	extrasDue    time.Time
	libDue       time.Time
	recheck      bool
	recheckKey   string
	trackKey     string // the playing item's address
	trackID      string // the playing track's id, "" when it has none
	likedFor     string
	liked        bool
	likedStale   bool
	likedAt      time.Time         // when liked was last asked of Spotify
	libImages    map[string]string // address -> picture, of the library rows
	findImages   map[string]string // address -> picture, of the last search and the artist pages since
	findOrder    []string          // the addresses in findImages, oldest first
	songImages   map[string]string // song address -> its album picture, of the songs listed last (at most maxKnownSongs)
	songOrder    []string          // the addresses in songImages, oldest first
	recentTracks []Track           // the last good read of the recently played songs
	hasRecent    bool
	recentShown  []Track        // the songs of the Recent page the game was last given
	hasShown     bool           //
	likedSeen    map[int]string // row -> track id of the Liked Songs rows the game was given, "" for one that cannot be played
	cover        []byte
	coverGen     uint64
	coverForKey  string

	// Only the polling goroutine touches the rest.
	idle, wasIdle bool // Idle() as of this round and the one before
	wasLinked     bool
	fails, goods  int
	firstFail     time.Time // when the run of failed reads began
	lastGood      time.Time
	blockCounted  time.Time
	detach        func()
	lastState     spicetify.PlayState
	hasState      bool
	hasContent    bool
	lastQueue     []spicetify.QueueRow
	hasQueue      bool
	lib           []spicetify.Row
	hasLib        bool
	libPartial    bool // lib lacks a part that could not be read
	libFailed     bool // the failure of the library read has been logged
	loggedSignIn  bool
	profileID     string
}

var errNotLinked = errors.New("spotify: the game is not linked")

// StartFeed starts polling. Close stops it.
func StartFeed(o FeedOptions) *Feed {
	return startFeed(o, func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTimer(d)
		return t.C, func() { t.Stop() }
	})
}

func startFeed(o FeedOptions, after func(time.Duration) (<-chan time.Time, func())) *Feed {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Follow == nil {
		o.Follow = func() Follow { return FollowPC }
	}
	if o.Linked == nil {
		o.Linked = func() bool { return true }
	}
	f := &Feed{
		o:       o,
		done:    make(chan struct{}),
		wake:    make(chan struct{}, 1),
		changes: make(chan struct{}, 1),
		after:   after,
		cmdWake: make(chan struct{}, 1),
		cmdDone: make(chan struct{}),
	}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	go f.loop()
	go f.commandWorker()
	return f
}

func (f *Feed) logf(format string, args ...any) {
	if f.o.Logf != nil {
		f.o.Logf(format, args...)
	}
}

// Nudge reads the state now, and again after 700 ms if the track did not
// change: a local change was seen.
func (f *Feed) Nudge() {
	f.mu.Lock()
	f.stateDue = f.o.Now() // earlier than anything a read in flight will plan
	f.recheck, f.recheckKey = true, f.trackKey
	f.mu.Unlock()
	f.poke()
}

// Healthy reports whether the player can be trusted: off after three failed
// reads in a row, or two when the first is ten seconds old, on again after two
// good ones.
func (f *Feed) Healthy() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.healthy
}

// NeedsSignIn reports that the login is gone or refused, or that the account
// is not Premium; polling has stopped.
func (f *Feed) NeedsSignIn() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.signIn
}

// Premium reports that Spotify refused a command because the account is not
// Premium. NeedsSignIn is true then too.
func (f *Feed) Premium() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.premium
}

// Changes ticks when Healthy flips or a sign-in is needed.
func (f *Feed) Changes() <-chan struct{} { return f.changes }

// Cover returns the playing track's picture, prepared like the system cover,
// and a number that grows when the track (and so the picture) changes. It is
// only kept in FollowAny.
func (f *Feed) Cover() ([]byte, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cover, f.coverGen
}

// Resume ends the wait for a sign-in: it clears NeedsSignIn and Premium and
// makes the next round run at once. The owner calls it after a new login.
func (f *Feed) Resume() {
	f.mu.Lock()
	f.signIn, f.premium, f.fatalNew = false, false, false
	f.resumeReq = true
	f.mu.Unlock()
	f.poke()
}

// applyResume starts afresh after Resume.
func (f *Feed) applyResume() {
	f.mu.Lock()
	r := f.resumeReq
	f.resumeReq = false
	f.mu.Unlock()
	if !r {
		return
	}
	f.loggedSignIn = false
	f.wasLinked = false // the due times are reset to now
	f.fails, f.goods = 0, 0
	f.tick()
}

// scheduleState plans the next state read d from now, unless a command or a
// nudge asked for an earlier one while the read ran. A read a command is
// still owed comes before a later one.
func (f *Feed) scheduleState(now time.Time, d time.Duration) {
	due := now.Add(d)
	f.mu.Lock()
	if f.stateDue.Before(due) {
		due = f.stateDue
	}
	for _, c := range f.confirms {
		if c.After(now) && c.Before(due) {
			due = c
		}
	}
	f.stateDue = due
	f.mu.Unlock()
}

// Close stops the polling and waits for it. It is safe to call twice.
func (f *Feed) Close() {
	f.once.Do(func() {
		f.stopCommands()
		f.cancel()
		<-f.done
		<-f.cmdDone
		if f.detach != nil {
			f.detach()
			f.detach = nil
		}
	})
	<-f.done
}

func (f *Feed) poke() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feed) tick() {
	select {
	case f.changes <- struct{}{}:
	default:
	}
}

func (f *Feed) loop() {
	defer close(f.done)
	for f.ctx.Err() == nil {
		d := f.round()
		c, stop := f.after(max(d, 0))
		select {
		case <-f.ctx.Done():
		case <-f.wake:
		case <-c:
		}
		stop()
	}
}

// round does what is due and returns how long to wait for the next thing.
func (f *Feed) round() time.Duration {
	f.applyResume()
	f.applyFatal()
	if f.NeedsSignIn() {
		return idleWait
	}
	now := f.o.Now()
	if !f.o.Linked() {
		f.unlink()
		return unlinkedPoll
	}
	if !f.wasLinked {
		f.wasLinked = true
		f.mu.Lock()
		f.stateDue, f.extrasDue, f.libDue = now, now, now
		f.mu.Unlock()
	}
	f.noteIdle(now)
	if until := f.o.Client.Blocked(); !until.IsZero() {
		if !until.Equal(f.blockCounted) {
			f.blockCounted = until
			f.logf("Spotify asked for a pause; no requests until it passes")
			f.readFailed(now)
		}
		f.staleCheck(now)
		d := until.Sub(now)
		if f.Healthy() && f.fails > 0 {
			d = min(d, f.firstFail.Add(failWindow).Sub(now))
		}
		return d
	}
	f.mu.Lock()
	stateDue, extrasDue, libDue := f.stateDue, f.extrasDue, f.libDue
	f.mu.Unlock()
	if !now.Before(stateDue) {
		f.readState(now)
	}
	f.applyFatal()
	if f.ctx.Err() != nil || f.NeedsSignIn() {
		return idleWait
	}
	if f.idle {
		// Only the state is read, and the wait is short so that the end of the
		// idleness is seen soon, without a request.
		f.mu.Lock()
		d := f.stateDue.Sub(now)
		f.mu.Unlock()
		return min(d, idleCheck)
	}
	if !now.Before(extrasDue) {
		f.readExtras(now)
	}
	if !now.Before(libDue) {
		f.readLibrary(now)
	}
	return f.untilNext()
}

// noteIdle looks at Idle. When the idleness has just ended everything is read
// at once.
func (f *Feed) noteIdle(now time.Time) {
	f.idle = f.o.Idle != nil && f.o.Idle()
	if f.wasIdle && !f.idle {
		f.mu.Lock()
		f.stateDue, f.extrasDue, f.libDue = now, now, now
		f.mu.Unlock()
	}
	f.wasIdle = f.idle
}

// untilNext is the time to the earliest of the due times.
func (f *Feed) untilNext() time.Duration {
	f.mu.Lock()
	next := minTime(f.stateDue, f.extrasDue, f.libDue)
	if until := f.o.Client.Blocked(); !until.IsZero() && next.Before(until) {
		next = until // nothing is asked of Spotify before then
	}
	if until := f.o.Client.Blocked(); !until.IsZero() && f.healthy && f.fails > 0 {
		next = minTime(next, f.firstFail.Add(failWindow))
	}
	f.mu.Unlock()
	return next.Sub(f.o.Now())
}

func minTime(first time.Time, rest ...time.Time) time.Time {
	for _, t := range rest {
		if t.Before(first) {
			first = t
		}
	}
	return first
}

// unlink stops everything while the game is not linked.
func (f *Feed) unlink() {
	if !f.wasLinked {
		return
	}
	f.wasLinked = false
	f.fails, f.goods = 0, 0
	f.mu.Lock()
	f.confirms = nil
	f.mu.Unlock()
	f.setHealthy(false)
}

// staleCheck turns the feed unhealthy when Spotify's pause has kept reads
// from being made for too long since the first failed one.
func (f *Feed) staleCheck(now time.Time) {
	if f.fails > 0 && now.Sub(f.firstFail) >= failWindow {
		f.setHealthy(false)
	}
}

// readFailed counts a failed read. Three in a row, or two of which the first
// is at least ten seconds old, make the feed unhealthy; one alone, however
// long after the last good read, does not.
func (f *Feed) readFailed(now time.Time) {
	if f.fails == 0 {
		f.firstFail = now
	}
	f.fails++
	f.goods = 0
	if f.fails >= failLimit || (f.fails >= 2 && now.Sub(f.firstFail) >= failWindow) {
		f.setHealthy(false)
	}
}

func (f *Feed) readOK(now time.Time) {
	f.fails = 0
	f.goods++
	f.lastGood = now
	if f.goods >= goodNeeded {
		f.setHealthy(true)
	}
}

// setHealthy flips Healthy and, with it, whether the Source is fed.
func (f *Feed) setHealthy(v bool) {
	f.mu.Lock()
	changed := f.healthy != v
	f.healthy = v
	f.mu.Unlock()
	if !changed {
		return
	}
	if v {
		f.logf("Spotify connected")
		f.detach = f.o.Source.Attach(f)
		f.pushAll()
	} else {
		f.logf("Spotify disconnected")
		if f.detach != nil {
			f.detach()
			f.detach = nil
		}
	}
	f.tick()
}

// markFatal records an error that ends polling: the login is gone, or the
// account is not Premium. It reports whether err was one.
func (f *Feed) markFatal(err error) bool {
	premium := errors.Is(err, ErrPremium)
	if !premium && !errors.Is(err, ErrSignInNeeded) {
		return false
	}
	f.mu.Lock()
	if !f.signIn {
		f.signIn, f.fatalNew = true, true
	}
	f.premium = f.premium || premium
	f.mu.Unlock()
	f.poke()
	return true
}

// applyFatal detaches from the Source after markFatal.
func (f *Feed) applyFatal() {
	f.mu.Lock()
	fresh := f.fatalNew
	f.fatalNew = false
	f.mu.Unlock()
	if !fresh {
		return
	}
	if !f.loggedSignIn {
		f.loggedSignIn = true
		f.logf("Spotify sign-in needed")
	}
	f.setHealthy(false)
	f.tick()
}

// stateInterval is the wait to the next state read.
func (f *Feed) stateInterval(playing bool) time.Duration {
	switch {
	case f.fails > 0:
		return f.retryDelay()
	case f.idle:
		return idleInterval
	case !f.Healthy():
		return warmupInterval
	case f.o.Follow() == FollowAny:
		return anyInterval
	}
	return extrasInterval(playing)
}

// retryDelay is the wait to the next read after failed ones: two seconds after
// the first, doubling with each one that follows, at most a minute. A read that
// works starts it over.
func (f *Feed) retryDelay() time.Duration {
	d := retryInterval
	for range max(f.fails, 1) - 1 {
		d *= 2
		if d >= maxRetry {
			return maxRetry
		}
	}
	return d
}

func extrasInterval(playing bool) time.Duration {
	if playing {
		return playingExtras
	}
	return pausedExtras
}

// pushAll gives a freshly attached Source everything known.
func (f *Feed) pushAll() {
	if f.hasState {
		f.o.Source.PushState(f, f.lastState)
	}
	if f.hasQueue {
		f.o.Source.PushQueue(f, f.lastQueue)
	}
	if f.hasLib {
		f.o.Source.PushLibrary(f, f.lib)
	}
}
