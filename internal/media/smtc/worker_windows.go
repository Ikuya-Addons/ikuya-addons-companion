//go:build windows

package smtc

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/saltosystems/winrt-go/windows/foundation"
	"github.com/saltosystems/winrt-go/windows/media"
	"github.com/saltosystems/winrt-go/windows/media/control"

	mediapkg "github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
)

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
	for i := range size {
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
		snap.end = max(TicksToDuration(end.Duration)-st, 0)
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
	var fetched, prepared time.Duration
	var size int
	err := safely(func() error {
		raw, err := fetchCover(w.cur)
		if w.p.tm != nil {
			fetched, size = time.Since(w.coverReadAt), len(raw)
		}
		if err != nil {
			return err
		}
		// The picture is only worked on when it is not the one already held.
		if !w.coverHeld || !bytes.Equal(raw, w.coverRaw) {
			w.coverHeld, w.coverRaw, w.coverOut = true, raw, raw
			if w.p.prepare != nil && raw != nil {
				var tp time.Time
				if w.p.tm != nil {
					tp = time.Now()
				}
				w.coverOut = w.p.prepare(raw)
				if w.p.tm != nil {
					prepared = time.Since(tp)
				}
			}
		}
		return nil
	})
	if w.p.tm != nil {
		w.p.tm.Begin("now").Word("step", "read").Bool("newTrack", newTrack).Ms("fetchMs", fetched).Ms("prepMs", prepared).
			Ms("changeMs", time.Since(w.trackAt)).Int("bytes", int64(size)).Bool("ok", err == nil).End()
	}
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
		wait := min(time.Until(req.deadline), asyncTimeout)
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
