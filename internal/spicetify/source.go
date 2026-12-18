package spicetify

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
)

// ackTimeout is how long Do waits for the extension's answer. A variable so
// tests can shorten it.
var ackTimeout = 2 * time.Second

var (
	errNotConnected = errors.New("spicetify: extension not connected")
	errDisconnected = errors.New("spicetify: extension disconnected")
	errClosed       = errors.New("spicetify: server closed")
)

// ackResult completes a waiting command: the ack's outcome, or for a tracks
// command the page that came back instead of an ack.
type ackResult struct {
	err    error
	tracks *tracksData
	image  []byte    // for a cover command, the picture that came back
	search []libItem // for a search or artist command, the rows that came back
	// ordered: the search rows are already in Spotify's best-match order.
	ordered bool
	lyrics  *lyricsData // for a lyrics command, the lines that came back
}

// session is one authenticated connection to a backend: an extension's
// websocket, or whatever Attach was given.
type session struct {
	conn                       MessageConn
	backend                    asker // answers the commands; set when the session is attached
	extVersion, spotifyVersion string

	mu      sync.Mutex
	pending map[uint64]chan ackResult
	dead    bool
}

func newSession(conn MessageConn, h hello) *session {
	return &session{
		conn:           conn,
		extVersion:     h.extVersion,
		spotifyVersion: h.spotifyVersion,
		pending:        map[uint64]chan ackResult{},
	}
}

func (s *session) register(id uint64) (chan ackResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead {
		return nil, errDisconnected
	}
	ch := make(chan ackResult, 1)
	s.pending[id] = ch
	return ch, nil
}

func (s *session) forget(id uint64) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

// resolve completes the command id, if it is still waiting.
func (s *session) resolve(id uint64, ok bool, reason string) {
	s.mu.Lock()
	ch := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ch == nil {
		return
	}
	if ok {
		ch <- ackResult{}
		return
	}
	if reason == "" {
		reason = "refused"
	}
	// Three refusals are the extension saying the game's view was stale, Spotify
	// declined the edit or the call is missing, not failures: they stay out of
	// the default log. Anything else, "lost" (a song taken out of the queue
	// that could not be put back) included, is a real failure.
	switch reason {
	case "queue changed":
		ch <- ackResult{err: fmt.Errorf("spicetify: extension refused the command: %w", media.ErrQueueChanged)}
		return
	case "unchanged":
		ch <- ackResult{err: fmt.Errorf("spicetify: extension refused the command: %w: the queue did not change", media.ErrQueueChanged)}
		return
	case "no lyrics":
		ch <- ackResult{err: fmt.Errorf("spicetify: extension refused the command: %w", media.ErrNoLyrics)}
		return
	case "unknown song":
		ch <- ackResult{err: fmt.Errorf("spicetify: extension refused the command: %w", ErrUnknownSong)}
		return
	case "unavailable":
		ch <- ackResult{err: fmt.Errorf("spicetify: extension refused the command: %w: unavailable", media.ErrUnsupported)}
		return
	}
	ch <- ackResult{err: fmt.Errorf("spicetify: extension refused the command: %s", reason)}
}

// resolveTracks completes the command id with a page of songs, if it is still
// waiting.
func (s *session) resolveTracks(id uint64, d tracksData) {
	s.mu.Lock()
	ch := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ch != nil {
		ch <- ackResult{tracks: &d}
	}
}

// resolveSearch completes the command id with the rows of a result set, if it
// is still waiting.
func (s *session) resolveSearch(id uint64, items []libItem, ordered bool) {
	s.mu.Lock()
	ch := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ch != nil {
		ch <- ackResult{search: items, ordered: ordered}
	}
}

// resolveCover completes the command id with a picture, if it is still waiting.
// A nil image is an answer too: the extension replied, but with nothing usable.
func (s *session) resolveCover(id uint64, image []byte) {
	s.mu.Lock()
	ch := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ch == nil {
		return
	}
	if image == nil {
		ch <- ackResult{err: errors.New("spicetify: no usable cover image")}
		return
	}
	ch <- ackResult{image: image}
}

// failAll fails every waiting command; none can be added afterwards.
func (s *session) failAll(err error) {
	s.mu.Lock()
	s.dead = true
	pending := s.pending
	s.pending = map[uint64]chan ackResult{}
	s.mu.Unlock()
	for _, ch := range pending {
		ch <- ackResult{err: err}
	}
}

// Source is the player fed by the extension, or by another backend. It has no
// connection of its own: the Server attaches and detaches sessions.
type Source struct {
	now     func() time.Time
	spawn   func(func()) bool // runs f on a goroutine the server waits for
	changes chan struct{}
	logf    func(string, ...any) // rare events; nil for none
	nextID  atomic.Uint64

	mu       sync.Mutex
	sess     *session
	hasState bool
	st       stateData
	posAt    time.Time // when st.positionMs was reported
	hasQueue bool      // a queue message arrived on this connection
	queue    []protocol.QueueTrack
	uris     []string // the address of each row of queue, "" for a row that sent none
	qrev     uint8    // kept across connections so a revision never repeats a different list
	// held is the last like, shuffle or repeat the extension acknowledged.
	// Spotify takes a moment to report such a change itself, so until
	// heldUntil the commanded value stands in for what the extension says.
	held      protocol.Command
	heldUntil time.Time
	// heldVol is the last volume the extension acknowledged, held the same way.
	heldVol      byte
	heldVolUntil time.Time

	lib    library     // the browsable library, see library.go
	search searchState // the result sets of the game's searches, see search.go
	covers coverCache  // playlist covers, see covers.go
	// The album pictures of songs, see songcovers.go. mu guards all of them.
	songCells     map[string][]byte // prepared cells by picture identity
	songOrder     []string          // the identities of songCells, oldest first
	songForgotten map[string]bool   // identities the player forgot once, whose pages were dropped to teach it again
	songFetching  map[string]bool   // identities being fetched for a song now, at most coverWorkers
	// imgFetching holds every picture identity a fetch of any route (a
	// library cover, a result's cover, a song) is bringing now; a second want
	// of one waits for that fetch instead of asking again. imgFailed holds
	// the identities whose fetch failed, and when: every row that waited for
	// one, whatever its route, leaves it alone for coverRetry.
	imgFetching map[string]bool
	imgFailed   map[string]time.Time
	songQueue   []songWant  // fetches wanted and not yet started
	disk        *diskCovers // prepared covers kept between runs; nil for none
	closer      func()      // stops the work of a Source made by NewSource; nil when a Server owns it
	trim        func()      // asked for when a burst of cover work ends; nil for none. Set before use

	// tm records the measuring lines of the -timing flag; nil for none. Set
	// before use. tmWait is when each sheet was first found incomplete, kept
	// only while tm is set; mu guards it.
	tm     *timing.Recorder
	tmWait map[sheetWaitKey]time.Time
}

// sheetWaitKey names one sheet of covers for the timing aid.
type sheetWaitKey struct {
	search bool
	rev    uint8
	block  int
}

// SetTiming makes the Source record its fetches and builds into r (nil for
// none). Call it before the first Attach.
func (s *Source) SetTiming(r *timing.Recorder) { s.tm = r }

// stamp is the time to measure from, the zero time when nothing is recorded.
func (s *Source) stamp() time.Time {
	if s.tm == nil {
		return time.Time{}
	}
	return time.Now()
}

// since is the time since a stamp, 0 for the zero stamp.
func since(t time.Time) time.Duration {
	if t.IsZero() {
		return 0
	}
	return time.Since(t)
}

// coverEvent records one picture got: from the page or the disk cache, for
// the library's rows, a search's rows or a song.
func (s *Source) coverEvent(forWord, src string, fetch, decode time.Duration, ok bool, size int) {
	s.tm.Begin("cover").Word("src", src).Word("for", forWord).Ms("fetchMs", fetch).Ms("decodeMs", decode).
		Bool("ok", ok).Int("bytes", int64(size)).End()
}

// coverSteps records, for measuring only, how long the page said each step of
// one cover took: headers, body, decode, draw, encode, text, and whether its
// window was hidden. It does nothing unless timing is on.
func (s *Source) coverSteps(text string) {
	if s.tm == nil {
		return
	}
	var m struct {
		Steps []float64 `json:"steps"`
	}
	if json.Unmarshal([]byte(text), &m) != nil || len(m.Steps) != 7 {
		return
	}
	ms := func(i int) time.Duration {
		return time.Duration(min(max(m.Steps[i], 0), 60000)) * time.Millisecond
	}
	s.tm.Begin("coverpage").Ms("headMs", ms(0)).Ms("bodyMs", ms(1)).Ms("decodeMs", ms(2)).Ms("drawMs", ms(3)).
		Ms("encodeMs", ms(4)).Ms("textMs", ms(5)).Bool("hidden", m.Steps[6] == 1).End()
}

// sheetPending notes that the sheet k was found incomplete, the first time.
// Callers hold mu.
func (s *Source) sheetPending(k sheetWaitKey) {
	if s.tm == nil {
		return
	}
	if _, ok := s.tmWait[k]; ok {
		return
	}
	if s.tmWait == nil || len(s.tmWait) > 256 {
		s.tmWait = map[sheetWaitKey]time.Time{}
	}
	s.tmWait[k] = time.Now()
}

// sheetBuilt records the sheet k built from cells covers: how long it waited
// for its covers since first found incomplete, and how long building took.
// Callers hold mu.
func (s *Source) sheetBuilt(k sheetWaitKey, cells int, build time.Duration, size int) {
	if s.tm == nil {
		return
	}
	var wait time.Duration
	if at, ok := s.tmWait[k]; ok {
		wait = time.Since(at)
		delete(s.tmWait, k)
	}
	forWord := "rows"
	if k.search {
		forWord = "search"
	}
	s.tm.Begin("sheet").Word("for", forWord).Word("stage", "build").Int("cells", int64(cells)).
		Ms("waitMs", wait).Ms("buildMs", build).Int("bytes", int64(size)).End()
}

// trimMemory tells the owner a burst of cover work has ended, so freed memory
// can go back to the system. It takes no lock and returns at once.
func (s *Source) trimMemory() {
	if s.trim != nil {
		s.trim()
	}
}

// commandHold is how long an acknowledged like, shuffle or repeat overrides
// the extension's own report of that field.
var commandHold = 2 * time.Second

// overlay puts the held command's value into d while the hold lasts. Callers
// hold mu.
func (s *Source) overlay(d *stateData) {
	if s.now().Before(s.heldVolUntil) {
		d.volume, d.hasVolume = s.heldVol, true
	}
	if !s.now().Before(s.heldUntil) {
		return
	}
	switch s.held.ID {
	case protocol.CmdLike:
		d.liked = s.held.Arg != 0
	case protocol.CmdShuffle:
		d.shuffle = s.held.Arg != 0
	case protocol.CmdRepeat:
		d.repeat = byte(s.held.Arg)
	}
}

// commanded records an acknowledged command so its effect shows at once.
func (s *Source) commanded(c protocol.Command) {
	switch c.ID {
	case protocol.CmdLike, protocol.CmdShuffle, protocol.CmdRepeat:
	case protocol.CmdVolume:
		s.mu.Lock()
		s.heldVol, s.heldVolUntil = byte(min(c.Arg, protocol.MaxVolume)), s.now().Add(commandHold)
		if s.hasState {
			s.overlay(&s.st)
		}
		s.mu.Unlock()
		s.tick()
		return
	default:
		return
	}
	s.mu.Lock()
	s.held, s.heldUntil = c, s.now().Add(commandHold)
	if s.hasState {
		s.overlay(&s.st)
	}
	s.mu.Unlock()
	s.tick()
}

// Touch forgets the like, shuffle, repeat and volume a command stood in for and
// signals a change. A backend calls it when a command it acknowledged early
// failed, so the next state it pushes shows what the player really has, and the
// game is told to ask for it even if that state equals the last one pushed.
func (s *Source) Touch() {
	s.mu.Lock()
	s.held, s.heldUntil = protocol.Command{}, time.Time{}
	s.heldVol, s.heldVolUntil = 0, time.Time{}
	s.mu.Unlock()
	s.tick()
}

func newSource(now func() time.Time, spawn func(func()) bool) *Source {
	return &Source{now: now, spawn: spawn, changes: make(chan struct{}, 1)}
}

func (s *Source) tick() {
	select {
	case s.changes <- struct{}{}:
	default:
	}
}

// attach makes sess the current connection (nil for none) and returns the one
// it replaced.
func (s *Source) attach(sess *session) *session {
	if sess != nil && sess.backend == nil {
		sess.backend = &wsBackend{src: s, sess: sess}
	}
	s.mu.Lock()
	old := s.sess
	s.sess = sess
	s.hasState = false
	s.hasQueue = false
	s.lib.drop()
	s.search.drop()
	s.covers.eager, s.covers.asked = coverEager{}, coverAsk{}
	s.dropSheets()
	s.dropSongFetches()
	s.mu.Unlock()
	s.tick()
	return old
}

// detach drops sess if it is still the current one.
func (s *Source) detach(sess *session) {
	s.mu.Lock()
	if s.sess != sess {
		s.mu.Unlock()
		return
	}
	s.sess = nil
	s.hasState = false
	s.hasQueue = false
	s.lib.drop()
	s.search.drop()
	s.covers.eager, s.covers.asked = coverEager{}, coverAsk{}
	s.dropSheets()
	s.dropSongFetches()
	s.mu.Unlock()
	s.tick()
}

func (s *Source) current() *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sess
}

// applyState stores d when sess is still the current connection.
func (s *Source) applyState(sess *session, d stateData) {
	s.mu.Lock()
	if s.sess != sess {
		s.mu.Unlock()
		return
	}
	// A state without a level keeps the last one this connection reported, and
	// the volume is offered only while there is a level to show.
	if !d.hasVolume && s.hasState && s.st.hasVolume {
		d.hasVolume, d.volume = true, s.st.volume
	}
	s.overlay(&d)
	d.canVolume = d.canVolume && d.hasVolume
	s.st = d
	s.posAt = s.now()
	s.hasState = true
	s.mu.Unlock()
	s.tick()
}

// applyQueue stores tracks when sess is still the current connection and bumps
// the revision when the list differs from the last one (or none was seen).
func (s *Source) applyQueue(sess *session, tracks []protocol.QueueTrack, uris []string) {
	s.mu.Lock()
	if s.sess != sess {
		s.mu.Unlock()
		return
	}
	if s.qrev == 0 || !slices.Equal(s.queue, tracks) {
		s.qrev = s.qrev%255 + 1
	}
	s.queue = tracks
	s.uris = uris
	s.hasQueue = true
	s.mu.Unlock()
	s.tick()
}

// Connected reports whether an authenticated extension is attached.
func (s *Source) Connected() bool { return s.current() != nil }

// AppID names the app this source stands for.
func (s *Source) AppID() string { return "Spotify" }

// Cover is always empty: covers stay on the Windows media session.
func (s *Source) Cover() ([]byte, uint64) { return nil, 0 }

// Changes ticks after any accepted message and on connect and disconnect.
func (s *Source) Changes() <-chan struct{} { return s.changes }

// Close stops the background work of a Source made by NewSource and waits for
// it, which can take as long as the longest Ask timeout; for a Source a Server
// owns it is a no-op, as the server owns the connection.
func (s *Source) Close() error {
	if s.closer != nil {
		s.closer()
	}
	return nil
}

// queueActive reports whether a queue is currently on offer. Callers hold mu.
func (s *Source) queueActive() bool {
	return s.sess != nil && s.hasQueue && s.hasState && s.st.canQueue
}

// Queue returns the upcoming tracks and their revision, nil and 0 when the
// extension has none to offer.
func (s *Source) Queue() ([]protocol.QueueTrack, uint8) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.queueActive() {
		return nil, 0
	}
	return slices.Clone(s.queue), s.qrev
}

// State returns the last reported state with the position carried forward to
// now while playing; the zero State when no extension is connected.
func (s *Source) State(now time.Time) protocol.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess == nil || !s.hasState {
		return protocol.State{}
	}
	d := s.st
	pos := d.positionMs
	if d.playing && now.After(s.posAt) {
		pos += now.Sub(s.posAt).Milliseconds()
	}
	if d.durationMs > 0 && pos > d.durationMs {
		pos = d.durationMs
	}
	pos = min(max(pos, 0), maxMs)
	st := protocol.State{
		Playing:    d.playing,
		Title:      d.title,
		Artist:     d.artist,
		Album:      d.album,
		DurationMs: uint32(d.durationMs),
		PositionMs: uint32(pos),
		Shuffle:    d.shuffle,
		Repeat:     d.repeat,
		Liked:      d.liked,
		CanSeek:    d.canSeek,
		CanNext:    true,
		CanPrev:    true,
		CanLike:    d.canLike,
		Source:     "Spotify",
		CanShuffle: d.canShuffle,
		CanRepeat:  d.canRepeat,

		TrackID:      d.trackID,
		CanPlayTrack: d.canPlayTrack,

		CanVolume:    d.canVolume,
		CanQueueEdit: d.canQueueEdit,
		CanSearch:    d.canSearch,
		CoArtists:    d.coArtists,
	}
	if d.canVolume {
		st.Volume = d.volume
	}
	if s.queueActive() {
		st.QueueRev = s.qrev
	}
	if s.lib.has {
		st.LibraryRev = s.lib.rev
	}
	if s.search.cur != nil {
		st.SearchRev = s.search.cur.rev
	}
	return st
}

// queueEditWire turns a CmdQueueEdit into the extension's message. It refuses
// with media.ErrQueueChanged unless c names the revision of the queue the game
// last received and rows that revision has; the extension then compares the
// row's address with its own current queue before touching anything.
func (s *Source) queueEditWire(c protocol.Command) (arg any, sess *session, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess == nil {
		return nil, nil, errNotConnected
	}
	if !s.st.canQueueEdit {
		return nil, nil, fmt.Errorf("%w: the extension cannot edit the queue", media.ErrUnsupported)
	}
	if !s.queueActive() || c.QueueRev != s.qrev {
		return nil, nil, fmt.Errorf("%w: revision %d is not the current one", media.ErrQueueChanged, c.QueueRev)
	}
	if c.QueueOp == protocol.QueueOpClear {
		return map[string]any{"op": "clear"}, s.sess, nil
	}
	var op string
	switch c.QueueOp {
	case protocol.QueueOpRemove:
		op = "remove"
	case protocol.QueueOpJump:
		op = "jump"
	case protocol.QueueOpMove:
		op = "move"
	default:
		return nil, nil, fmt.Errorf("spicetify: unknown queue op %d", c.QueueOp)
	}
	n := min(len(s.queue), len(s.uris), protocol.MaxQueueTracks)
	if int(c.Index) >= n || (c.QueueOp == protocol.QueueOpMove && int(c.To) >= n) {
		return nil, nil, fmt.Errorf("%w: position beyond the %d rows of revision %d", media.ErrQueueChanged, n, c.QueueRev)
	}
	uri := s.uris[c.Index]
	if uri == "" {
		return nil, nil, fmt.Errorf("%w: row %d has no address", media.ErrQueueChanged, c.Index)
	}
	return map[string]any{"op": op, "index": int64(c.Index), "to": int64(c.To), "uri": uri}, s.sess, nil
}

// commandWire maps a protocol command to the extension's name and argument.
func commandWire(c protocol.Command) (name string, arg any, err error) {
	switch c.ID {
	case protocol.CmdPlay:
		return "play", nil, nil
	case protocol.CmdPause:
		return "pause", nil, nil
	case protocol.CmdNext:
		return "next", nil, nil
	case protocol.CmdPrev:
		return "prev", nil, nil
	case protocol.CmdSeek:
		return "seek", int64(c.Arg), nil
	case protocol.CmdShuffle:
		if c.Arg > 1 {
			return "", nil, fmt.Errorf("spicetify: shuffle argument %d out of range", c.Arg)
		}
		return "shuffle", c.Arg == 1, nil
	case protocol.CmdRepeat:
		if c.Arg > 2 {
			return "", nil, fmt.Errorf("spicetify: repeat argument %d out of range", c.Arg)
		}
		return "repeat", int64(c.Arg), nil
	case protocol.CmdLike:
		if c.Arg > 1 {
			return "", nil, fmt.Errorf("spicetify: like argument %d out of range", c.Arg)
		}
		return "like", c.Arg == 1, nil
	case protocol.CmdVolume:
		if c.Arg > protocol.MaxVolume {
			return "", nil, fmt.Errorf("spicetify: volume %d out of range", c.Arg)
		}
		return "setVolume", map[string]any{"level": int64(c.Arg)}, nil
	case protocol.CmdPlayTrack:
		if !protocol.ValidTrackID(c.TrackID) {
			return "", nil, errors.New("spicetify: bad track id")
		}
		return "playTrack", map[string]any{"uri": trackURIPrefix + c.TrackID, "positionMs": int64(c.PositionMs)}, nil
	case protocol.CmdQueueTrack:
		if !protocol.ValidTrackID(c.TrackID) {
			return "", nil, errors.New("spicetify: bad track id")
		}
		return "queueTrack", map[string]any{"uri": trackURIPrefix + c.TrackID}, nil
	}
	return "", nil, fmt.Errorf("spicetify: unknown command 0x%02x", c.ID)
}

// Do sends c to the extension and waits for its ack, at most ackTimeout end
// to end. A write that would block longer than that closes the connection.
func (s *Source) Do(c protocol.Command) error {
	var name string
	var arg any
	var sess *session
	var err error
	switch c.ID {
	case protocol.CmdPlayList:
		name, arg, sess, err = s.playListWire(c)
	case protocol.CmdQueueEdit:
		name = "queueEdit"
		arg, sess, err = s.queueEditWire(c)
	case protocol.CmdSearch:
		// Answered at once: the extension is asked in the background.
		return s.doSearch(c)
	case protocol.CmdSearchPlay:
		name, arg, sess, err = s.searchPlayWire(c)
	default:
		name, arg, err = commandWire(c)
		sess = s.current()
		if err == nil && sess == nil {
			err = errNotConnected
		}
	}
	if err != nil {
		return err
	}
	r, err := s.exchange(sess, name, arg, ackTimeout)
	if err != nil {
		return err
	}
	// An answer that comes after the backend was detached or replaced is not
	// acted on.
	if r.err == nil && s.current() == sess {
		s.commanded(c)
	}
	return r.err
}

// pageTimeout is how long a page of songs may take. Longer than ackTimeout:
// nothing waits on it, and the extension allows Spotify 8 s to answer.
var pageTimeout = 9 * time.Second

var (
	_ media.Player       = (*Source)(nil)
	_ media.LyricsSource = (*Source)(nil)
)
