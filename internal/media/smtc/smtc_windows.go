//go:build windows

package smtc

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/saltosystems/winrt-go/windows/foundation"
	"github.com/saltosystems/winrt-go/windows/media"
	"github.com/saltosystems/winrt-go/windows/media/control"

	mediapkg "github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/protocol"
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
	p := &player{
		preferred: preferred,
		prepare:   prepareCover,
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
		p.Close()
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

// worker is owned by the one locked goroutine; none of its fields are shared.
type worker struct {
	p        *player
	inited   bool
	mgr      *winManager
	mgrSub   subscription
	cur      *winSession
	curID    string
	curSubs  []subscription
	lastSnap snapshot

	cover       coverState
	rereadCover bool        // read the cover on the next reload even for the same track
	coverReadAt time.Time   // when the cover was last read
	trackAt     time.Time   // when the track last changed
	coverHeld   bool        // coverRaw and coverOut are from a read
	coverRaw    []byte      // the picture last read, as the app published it
	coverOut    []byte      // what prepare made of coverRaw
	recheck     *time.Timer // fires when the cover is due another read
	recheckStep int         // index into coverRechecks of the armed read

	// Last subscription failures, kept so they are not silent; each is
	// retried on the next reload.
	mgrSubErr error
	curSubErr error
}

// pokeSessions is the manager's sessions-changed handler.
func (w *worker) pokeSessions() {
	w.p.sessionsChanged.Store(true)
	w.poke()
}

func (w *worker) poke() {
	select {
	case w.p.refresh <- struct{}{}:
	default:
	}
}

func (w *worker) start() error {
	if err := roInitialize(); err != nil {
		return fmt.Errorf("smtc: RoInitialize: %w", err)
	}
	w.inited = true
	m, err := requestManager(managerTimeout)
	if err != nil {
		return fmt.Errorf("smtc: session manager: %w", err)
	}
	w.mgr = m
	w.ensureMgrSub()
	return nil
}

// ensureMgrSub (re)tries the manager subscription when it is missing.
func (w *worker) ensureMgrSub() {
	if w.mgrSub.handler != nil || w.mgr == nil {
		return
	}
	w.mgrSub, w.mgrSubErr = subscribeManager(w.mgr, w.pokeSessions)
}

// ensureCurSub (re)tries the session subscriptions when any is missing.
func (w *worker) ensureCurSub() {
	if w.cur == nil || (w.curSubErr == nil && len(w.curSubs) > 0) {
		return
	}
	for _, s := range w.curSubs {
		s.close()
	}
	w.curSubs, w.curSubErr = subscribeSession(w.cur, w.poke)
}

func (w *worker) shutdown() {
	w.dropSession()
	w.mgrSub.close()
	w.mgrSub = subscription{}
	if w.mgr != nil {
		w.mgr.Release()
		w.mgr = nil
	}
	if w.inited {
		roUninitialize()
		w.inited = false
	}
}

func (w *worker) dropSession() {
	for _, s := range w.curSubs {
		s.close()
	}
	w.curSubs = nil
	if w.cur != nil {
		w.cur.Release()
		w.cur = nil
	}
	w.curID = ""
	w.curSubErr = nil
}

// step runs fn with panic protection; a failure leaves the cache as it was.
func (w *worker) step(fn func() error) {
	_ = safely(fn)
}

type candidate struct {
	sess *winSession
	info mediapkg.SessionInfo
}

// errDeadSession means the essential getters of the current session failed.
var errDeadSession = errors.New("smtc: session is dead")

// reload re-enumerates the sessions, re-selects, re-reads the selected one and
// publishes the result. sessionsChanged forces a re-adopt even for the same
// app id; retrySubs allows retrying failed subscriptions.
func (w *worker) reload(sessionsChanged, retrySubs bool) error {
	if retrySubs {
		w.ensureMgrSub()
	}
	cands, err := w.listSessions()
	defer func() {
		for _, c := range cands {
			if c.sess != nil {
				c.sess.Release()
			}
		}
	}()
	if err != nil {
		return err
	}
	infos := make([]mediapkg.SessionInfo, len(cands))
	for i, c := range cands {
		infos[i] = c.info
	}
	idx := mediapkg.Select(infos, w.p.preferred)
	chosenID := ""
	if idx >= 0 {
		chosenID = cands[idx].info.AppID
	}
	d := decideSession(w.cur != nil, w.curID, idx >= 0, chosenID, sessionsChanged, false)
	var snap snapshot
	if d == decideKeep {
		if retrySubs {
			w.ensureCurSub()
		}
		var rerr error
		if snap, rerr = w.read(w.cur, w.curID); rerr != nil {
			// The kept session is dead (app restarted under the same id, ...).
			d = decideSession(w.cur != nil, w.curID, idx >= 0, chosenID, sessionsChanged, true)
		}
	}
	switch d {
	case decideDrop:
		w.dropSession()
		w.publish(snapshot{})
		return nil
	case decideSwitch:
		// dropSession unsubscribes and releases the old session exactly once.
		w.dropSession()
		w.cur = cands[idx].sess
		w.curID = chosenID
		cands[idx].sess = nil // adopted: the deferred release must skip it
		w.ensureCurSub()
		var rerr error
		if snap, rerr = w.read(w.cur, w.curID); rerr != nil {
			// The fresh session is unreadable too: do not leave the old
			// snapshot claiming "playing". The differ keeps repeats silent.
			w.publish(snapshot{})
			return rerr
		}
	}
	// The track first, then its cover: reading the picture takes a moment and
	// the title must not wait for it.
	w.publish(snap)
	w.updateCover(snap)
	return nil
}

func (w *worker) listSessions() ([]candidate, error) {
	vv, err := w.mgr.GetSessions()
	if err != nil {
		return nil, fmt.Errorf("GetSessions: %w", err)
	}
	defer vv.Release()
	size, err := vv.GetSize()
	if err != nil {
		return nil, fmt.Errorf("GetSessions size: %w", err)
	}
	var out []candidate
	for i := uint32(0); i < size; i++ {
		raw, err := vv.GetAt(i)
		if err != nil || raw == nil {
			continue
		}
		s := (*winSession)(raw)
		id, _ := s.GetSourceAppUserModelId()
		info := mediapkg.SessionInfo{AppID: id}
		if pi, err := s.GetPlaybackInfo(); err == nil && pi != nil {
			if st, err := pi.GetPlaybackStatus(); err == nil {
				info.Playing = st == control.GlobalSystemMediaTransportControlsSessionPlaybackStatusPlaying
			}
			pi.Release()
		}
		if tl, err := s.GetTimelineProperties(); err == nil && tl != nil {
			if lu, err := tl.GetLastUpdatedTime(); err == nil {
				info.LastPlayed = FiletimeTicksToTime(lu.UniversalTime)
			}
			tl.Release()
		}
		out = append(out, candidate{sess: s, info: info})
	}
	return out, nil
}

// read builds a snapshot of one session. A failed sub-read keeps the previous
// value of those fields when the previous snapshot was the same app.
func (w *worker) read(s *winSession, appID string) (snapshot, error) {
	snap := snapshot{present: true, source: appID}
	prev := w.lastSnap
	if prev.present && prev.source == appID {
		snap = prev
	}

	if op, err := s.TryGetMediaPropertiesAsync(); err == nil {
		if ptr, err := awaitAsync(op, asyncTimeout); err == nil && ptr != nil {
			props := (*control.GlobalSystemMediaTransportControlsSessionMediaProperties)(ptr)
			snap.title, _ = props.GetTitle()
			snap.artist, _ = props.GetArtist()
			snap.album, _ = props.GetAlbumTitle()
			props.Release()
		}
		op.Release()
	}

	// The timeline and playback info getters are the essential ones: a dead
	// session fails them with an error. A nil result without an error is a
	// live app that reports nothing there: zeros, not seekable.
	tl, tlErr := s.GetTimelineProperties()
	if tlErr == nil && tl == nil {
		snap.pos, snap.end, snap.updatedTicks, snap.startTicks = 0, 0, 0, 0
	}
	if tlErr == nil && tl != nil {
		pos, _ := tl.GetPosition()
		start, _ := tl.GetStartTime()
		end, _ := tl.GetEndTime()
		lu, _ := tl.GetLastUpdatedTime()
		st := TicksToDuration(start.Duration)
		snap.pos = TicksToDuration(pos.Duration) - st
		snap.end = TicksToDuration(end.Duration) - st
		if snap.end < 0 {
			snap.end = 0
		}
		snap.updatedTicks = lu.UniversalTime
		snap.startTicks = start.Duration
		tl.Release()
	}

	pi, piErr := s.GetPlaybackInfo()
	if piErr == nil && pi == nil {
		snap.playing, snap.shuffle, snap.repeat = false, false, 0
		snap.canSeek, snap.canNext, snap.canPrev, snap.canShuffle, snap.canRep = false, false, false, false, false
	}
	if piErr == nil && pi != nil {
		if st, err := pi.GetPlaybackStatus(); err == nil {
			snap.playing = st == control.GlobalSystemMediaTransportControlsSessionPlaybackStatusPlaying
		}
		snap.shuffle, snap.repeat = false, 0
		if ref, err := pi.GetIsShuffleActive(); err == nil && ref != nil {
			if v, err := referenceInt32(ref); err == nil {
				snap.shuffle = v&0xFF != 0
			}
		}
		if ref, err := pi.GetAutoRepeatMode(); err == nil && ref != nil {
			if v, err := referenceInt32(ref); err == nil {
				snap.repeat = protocolRepeat(v)
			}
		}
		if c, err := pi.GetControls(); err == nil && c != nil {
			snap.canSeek, _ = c.GetIsPlaybackPositionEnabled()
			snap.canNext, _ = c.GetIsNextEnabled()
			snap.canPrev, _ = c.GetIsPreviousEnabled()
			snap.canShuffle, _ = c.GetIsShuffleEnabled()
			snap.canRep, _ = c.GetIsRepeatEnabled()
			c.Release()
		}
		pi.Release()
	}
	if sessionDead(piErr, tlErr) {
		return snapshot{}, errDeadSession
	}
	return snap, nil
}

// updateCover reads the cover of the track in snap, already published, when
// the track changed since the last read or a re-read is due, and publishes
// again if the picture changed. A new track arms the re-reads.
func (w *worker) updateCover(snap snapshot) {
	if !snap.present || w.cur == nil {
		return
	}
	key := trackKey(snap)
	newTrack := key != w.cover.key
	if !newTrack && !w.rereadCover {
		return
	}
	w.rereadCover = false
	w.coverReadAt = time.Now()
	if newTrack {
		w.trackAt = w.coverReadAt
	}
	err := safely(func() error {
		raw, err := fetchCover(w.cur)
		if err != nil {
			return err
		}
		// The picture is only worked on when it is not the one already held.
		if !w.coverHeld || !bytes.Equal(raw, w.coverRaw) {
			w.coverHeld, w.coverRaw, w.coverOut = true, raw, raw
			if w.p.prepare != nil && raw != nil {
				w.coverOut = w.p.prepare(raw)
			}
		}
		return nil
	})
	if err != nil {
		w.cover.apply(key, nil, false)
	} else {
		w.cover.apply(key, w.coverOut, true)
	}
	if newTrack && w.recheck != nil {
		w.recheckStep = 0
		w.recheck.Reset(coverRechecks[0])
	}
	w.publish(snap)
}

func (w *worker) publish(s snapshot) {
	w.lastSnap = s
	if !s.present {
		w.cover.apply("", nil, true)
	}
	w.p.mu.Lock()
	changed := snapshotsDiffer(w.p.snap, s) || w.p.coverGen != w.cover.gen
	w.p.snap = s
	w.p.cover, w.p.coverGen = w.cover.data, w.cover.gen
	w.p.mu.Unlock()
	if changed {
		select {
		case w.p.changes <- struct{}{}:
		default:
		}
	}
}

// execute runs one command on the worker goroutine.
func (w *worker) execute(req request) (err error) {
	if !time.Now().Before(req.deadline) {
		return errors.New("smtc: command expired before it ran")
	}
	err = safely(func() error {
		if w.cur == nil {
			return errors.New("smtc: no media session")
		}
		wait := time.Until(req.deadline)
		if wait > asyncTimeout {
			wait = asyncTimeout
		}
		var (
			op   *foundation.IAsyncOperation
			cerr error
		)
		s := w.cur
		switch req.act.Kind {
		case actPlay:
			op, cerr = s.TryPlayAsync()
		case actPause:
			op, cerr = s.TryPauseAsync()
		case actNext:
			op, cerr = s.TrySkipNextAsync()
		case actPrev:
			op, cerr = s.TrySkipPreviousAsync()
		case actSeek:
			op, cerr = s.TryChangePlaybackPositionAsync(seekTicks(req.act.Ticks, w.lastSnap.startTicks))
		case actShuffle:
			op, cerr = s.TryChangeShuffleActiveAsync(req.act.Shuffle)
		case actRepeat:
			op, cerr = s.TryChangeAutoRepeatModeAsync(media.MediaPlaybackAutoRepeatMode(req.act.Repeat))
		default:
			return fmt.Errorf("smtc: unhandled action %d", req.act.Kind)
		}
		ok, aerr := awaitBool(op, cerr, wait)
		if aerr != nil {
			return aerr
		}
		if !ok {
			return errors.New("smtc: the app refused the command")
		}
		return nil
	})
	if err == nil {
		w.poke()
	}
	return err
}
