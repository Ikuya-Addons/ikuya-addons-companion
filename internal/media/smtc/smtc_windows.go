//go:build windows

package smtc

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	mediapkg "github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
)

const (
	// managerTimeout bounds the one-off session-manager request at startup.
	managerTimeout = 5 * time.Second
	// asyncTimeout bounds every other Try...Async wait.
	asyncTimeout = 2 * time.Second
	// doTimeout is how long Do waits for the worker, end to end.
	doTimeout = 2 * time.Second
	// safetyReload exists to self-heal a missed or failed event subscription
	// (it also retries failed subscribing). Position needs no polling,
	// because State(now) extrapolates it.
	safetyReload = 30 * time.Second
	closeWait    = 3 * time.Second
)

var errClosed = errors.New("smtc: player closed")

type request struct {
	act      action
	deadline time.Time
	reply    chan error // capacity 1
}

type player struct {
	preferred string
	prepare   func([]byte) []byte // nil: covers are handed on as the app published them
	tm        *timing.Recorder    // the -timing aid; nil for none

	mu       sync.Mutex
	snap     snapshot
	cover    []byte // never modified once published
	coverGen uint64

	changes chan struct{} // capacity 1
	refresh chan struct{} // capacity 1; event handlers only do a non-blocking send
	// sessionsChanged carries the reason for a refresh: set by the manager's
	// sessions-changed handler (an atomic store, no blocking, no WinRT).
	sessionsChanged atomic.Bool
	reqs            chan request
	quit            chan struct{}
	done            chan struct{}
	once            sync.Once
}

// New starts the media-session worker. preferred is a case-insensitive part
// of the app id to show (empty means Spotify); see media.Select. prepareCover,
// when not nil, is applied to each new cover on the worker before Cover hands
// it out; it returns nil for a picture it cannot use.
func New(preferred string, prepareCover func([]byte) []byte) (mediapkg.Player, error) {
	return NewTimed(preferred, prepareCover, nil)
}

// NewTimed is New with the -timing recorder tm (nil for none), which gets one
// line per cover read.
func NewTimed(preferred string, prepareCover func([]byte) []byte, tm *timing.Recorder) (mediapkg.Player, error) {
	p := &player{
		preferred: preferred,
		prepare:   prepareCover,
		tm:        tm,
		changes:   make(chan struct{}, 1),
		refresh:   make(chan struct{}, 1),
		reqs:      make(chan request),
		quit:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	ready := make(chan error, 1)
	go p.run(ready)
	select {
	case err := <-ready:
		if err != nil {
			<-p.done
			return nil, err
		}
	case <-time.After(managerTimeout + 5*time.Second):
		_ = p.Close()
		return nil, errors.New("smtc: start-up timed out")
	}
	return p, nil
}

func (p *player) State(now time.Time) protocol.State {
	p.mu.Lock()
	s := p.snap
	p.mu.Unlock()
	if !s.present {
		return protocol.State{}
	}
	return protocol.State{
		Playing:    s.playing,
		Title:      s.title,
		Artist:     s.artist,
		Album:      s.album,
		DurationMs: durationMs(s.end),
		PositionMs: Position(s.pos, FiletimeTicksToTime(s.updatedTicks), now, s.playing, s.end),
		Shuffle:    s.shuffle,
		Repeat:     s.repeat,
		CanSeek:    s.canSeek,
		CanNext:    s.canNext,
		CanPrev:    s.canPrev,
		CanShuffle: s.canShuffle,
		CanRepeat:  s.canRep,
		Source:     s.source,
	}
}

// Cover returns the selected session's cover, an image file as the app
// published it (nil when there is none), and a number that grows each time the
// picture changes. It never blocks on the OS media session.
func (p *player) Cover() ([]byte, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cover, p.coverGen
}

// Queue has no source here: the system media session carries no queue.
func (p *player) Queue() ([]protocol.QueueTrack, uint8) { return nil, 0 }

// List has no source here: the system media session has no library.
func (p *player) List(req protocol.ListRequest) protocol.List {
	return protocol.List{Kind: req.Kind, Status: protocol.ListNone, Item: req.Item, Offset: req.Offset}
}

// Covers has no source here either: the system media session has no library.
func (p *player) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	return protocol.CoverAnswer{Status: protocol.ListNone, Offset: req.Offset}
}

// AppID is the selected session's app id, published with the snapshot.
func (p *player) AppID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.snap.present {
		return ""
	}
	return p.snap.source
}

func durationMs(d time.Duration) uint32 {
	if d <= 0 {
		return 0
	}
	return Position(d, time.Time{}, time.Time{}, false, 0)
}

func (p *player) Changes() <-chan struct{} { return p.changes }

// Do runs one transport command on the worker goroutine and waits at most
// doTimeout. A command that is refused, unsupported or late returns an error;
// a command whose deadline has passed by the time the worker reaches it is
// dropped, never run late.
func (p *player) Do(c protocol.Command) error {
	act, err := planCommand(c)
	if err != nil {
		return err
	}
	select {
	case <-p.quit:
		return errClosed
	default:
	}
	deadline := time.Now().Add(doTimeout)
	req := request{act: act, deadline: deadline, reply: make(chan error, 1)}
	timer := time.NewTimer(doTimeout)
	defer timer.Stop()
	select {
	case p.reqs <- req:
	case <-p.done:
		return errClosed
	case <-timer.C:
		return errors.New("smtc: command timed out (worker busy)")
	}
	select {
	case err := <-req.reply:
		return err
	case <-p.done:
		return errClosed
	case <-timer.C:
		return errors.New("smtc: command timed out")
	}
}

// Close stops the worker, unsubscribes and releases everything. Safe to call
// twice.
func (p *player) Close() error {
	p.once.Do(func() { close(p.quit) })
	select {
	case <-p.done:
	case <-time.After(closeWait):
		return errors.New("smtc: worker did not stop in time")
	}
	return nil
}

func (p *player) run(ready chan<- error) {
	defer close(p.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	w := &worker{p: p}
	err := safely(w.start)
	ready <- err
	if err != nil {
		w.shutdown()
		return
	}
	defer w.shutdown()

	ticker := time.NewTicker(safetyReload)
	defer ticker.Stop()
	w.recheck = time.NewTimer(time.Hour)
	w.recheck.Stop()
	defer w.recheck.Stop()
	w.step(func() error { return w.reload(false, true) })
	for {
		select {
		case <-p.quit:
			return
		case <-p.refresh:
			changed := p.sessionsChanged.Swap(false)
			// An app may announce a late picture with an event that looks like
			// any other. So for a while after a track change events re-read
			// the cover too, at a bounded rate.
			if now := time.Now(); now.Sub(w.trackAt) < coverEventWindow && now.Sub(w.coverReadAt) >= coverRereadGap {
				w.rereadCover = true
			}
			// Retrying subscriptions only on a sessions change or the safety
			// reload keeps session-level events cheap.
			w.step(func() error { return w.reload(changed, changed) })
		case <-ticker.C:
			changed := p.sessionsChanged.Swap(false)
			w.rereadCover = true
			w.step(func() error { return w.reload(changed, true) })
		case <-w.recheck.C:
			w.rereadCover = true
			step := w.recheckStep + 1
			w.recheckStep = step
			w.step(func() error { return w.reload(false, false) })
			// A reload that met a new track has armed the timer afresh.
			if w.recheckStep == step && step < len(coverRechecks) {
				w.recheck.Reset(coverRechecks[step])
			}
		case req := <-p.reqs:
			req.reply <- w.execute(req)
		}
	}
}
