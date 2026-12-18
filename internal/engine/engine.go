// Package engine is the companion's loop: it watches the game windows, reads
// the addon's strip, and answers requests through link.Writer. It is a single
// goroutine state machine driven only by Tick; it never sleeps, spawns
// goroutines, touches the game process, or does file I/O except through
// link.Writer and the cover store. Captured pixels are used for nothing but
// link.DecodeStripMessage.
package engine

import (
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/art"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/capture"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/wow"
)

const (
	// CaptureInterval is the tick period while a game window exists.
	CaptureInterval = 50 * time.Millisecond
	// ListenInterval is the tick period while a game window is open, no addon
	// is linked, and it has been that way for ListenFast. The addon shows
	// its hello for a second or more at a time, so a hello is still seen
	// within one period of the addon starting.
	ListenInterval = 250 * time.Millisecond
	// ListenFast is how long after a game window appears, or a link ends,
	// listening goes on at CaptureInterval, so a link that follows a game
	// start or a UI reload is made as quickly as ever.
	ListenFast = 20 * time.Second
	// MinimizedInterval is the tick period while every game window is minimised.
	MinimizedInterval = 500 * time.Millisecond
	// IdleInterval is the tick period with no game window or no addon folder.
	IdleInterval = 3 * time.Second
	// CommandSettle is how long a request is held after a command, waiting for
	// the player to report the outcome.
	CommandSettle = 300 * time.Millisecond
	// CommandSettleShort is CommandSettle for a state request that asked to be
	// answered at once, which the game reads 0.2 s after showing it. It is shown
	// at least 0.3 s after the command, so the hold has ended by then.
	CommandSettleShort = 200 * time.Millisecond
	// SeekSettle is how long the player gets to report a seek before the engine
	// assumes the app ignored it and sends the true position in full.
	SeekSettle = 2 * time.Second
	// SweepKeep is how many messages stay on disk after each answer.
	SweepKeep = 20
	// LinkLost is how long a linked window may show no decodable frame.
	LinkLost = 20 * time.Second

	// helloRepeat is how often OnHello is repeated for an unchanged hello.
	helloRepeat = 5 * time.Second
	// retryEvery spaces player-open and setup retries.
	retryEvery = 10 * time.Second
	// logEvery spaces repeated log lines of one kind (logLimited): a failure
	// that lasts, such as a strip that cannot be read, is a handful of lines an
	// hour, whatever its text.
	logEvery = 10 * time.Minute
	// slowDo is the Player.Do duration worth a log line.
	slowDo = 250 * time.Millisecond
	// AnswerRetry spaces write attempts for an answer that keeps failing.
	AnswerRetry = 500 * time.Millisecond
	// LateAnswer is how long after a request was first captured an answer may
	// finish being written. The addon reads a slot once, 0.5 s after showing the
	// request, so a later answer is probably never read.
	LateAnswer = 400 * time.Millisecond
	// LateAnswerShort is LateAnswer for a request that asked to be answered at
	// once, which the game reads 0.2 s after showing it: capture lag 0.07 s, the
	// write 0.02 s and one tick 0.06 s make 0.15 s, inside that pause.
	LateAnswerShort = 150 * time.Millisecond
	// HoldPage is how long a request that may be held waits for a page of a
	// list, a search, a song's id or its lyrics still loading, or for the covers
	// asked with a page of rows (an older game), before it is answered as it
	// stands. The hold ends on the first tick at or after HoldPage, and a tick
	// is CaptureInterval apart while linked. Worst case: capture lag 0.07 s, the
	// hold 0.30 s, up to one tick 0.05 s and the write 0.02 s make 0.44 s,
	// inside the game's 0.5 s pause with 0.06 s to spare. It is not shorter
	// because pages commonly arrive 0.24 to 0.32 s after the ask, and a page
	// that arrives just after a shorter hold costs the game a second round
	// trip. This is the wait the previous release had, so the margin is the
	// old one. The covers requests keep ListWait.
	HoldPage = 300 * time.Millisecond
	// ListWait is how long a request for a page of songs is held, unanswered,
	// while the page is still being fetched, before "loading" is sent. The
	// request stays pending and is looked at again every tick, so nothing
	// sleeps; the answer is still written inside LateAnswer.
	ListWait = 300 * time.Millisecond
	// RowSheetWait is how long a picture of a library or search row may wait in
	// the open sheet for others still being fetched before the sheet is written
	// without them. A request for row pictures is held for ListWait (300 ms) and
	// the hold ends on the first tick at or after it, so the sheet must be
	// written at least one tick (CaptureInterval, 50 ms) before that: 300 - 50 =
	// 250 ms. The answer then carries the pictures that were fetched, and one
	// slow picture goes into the next sheet instead of holding them back.
	RowSheetWait = 250 * time.Millisecond
)

// Phase is where the engine is in its lifecycle.
type Phase int

const (
	Asleep    Phase = iota // no game window
	NoAddon                // game seen, addon folder (or link files) unavailable
	Listening              // reading strips, no hello adopted yet
	Linked                 // a window said hello; requests are answered
	// Stopped is not a state of a running engine: the host reports it when it
	// has no engine at all (a rebuild failed, or one is being replaced).
	Stopped
)

func (p Phase) String() string {
	names := [...]string{"Asleep", "NoAddon", "Listening", "Linked", "Stopped"}
	if p < 0 || int(p) >= len(names) {
		return fmt.Sprintf("Phase(%d)", int(p))
	}
	return names[p]
}

// Status is what the tray shows.
type Status struct {
	Phase Phase
	// Title is the current track title ("" when none).
	Title string
	// Artist is the current track's artist ("" when none or unknown).
	Artist string
	// ReloadNeeded is set when link or cover files were just created: the game
	// cannot see them until the user types /reload. Cleared by a hello from a
	// game that loaded after they existed.
	ReloadNeeded bool
	// Loads counts the game's UI loads seen since the engine started: each hello
	// with a nonce not seen before moves it on, so the first link, a /reload and
	// a game start all count. The same nonce again after a lost link does not.
	Loads int
}

// Covers is the cover store the engine uses; art.Store implements it.
type Covers interface {
	EnsurePool() (created int, err error)
	// PoolPresent is one file lookup: false when the pool's index is gone, which
	// means the addon folder was replaced.
	PoolPresent() bool
	OnHello(nonce uint32, sawPool bool)
	NeedsReload() bool
	// Slot takes the cover as the player hands it out: see art.Prepare.
	Slot(cover []byte, gen uint64) byte
	// Place takes a prepared cover for a library row: see art.Store.Place.
	Place(cover []byte) byte
	// Held reports whether the store has the picture of an identity, placed or
	// queued; Lookup returns where a placed one is. QueueCell, FlushOpenSheet
	// and RegisterCell are the song-cell packer: see art.Store.
	Held(key string) bool
	// Refuses is true when a picture of the identity, not held, would get no
	// place for the rest of the load, so none is worth fetching.
	Refuses(key string) bool
	Lookup(key string) (art.CellRef, bool)
	QueueCell(key string, cell []byte) art.CellState
	// QueueRowCell is QueueCell for the picture of a library or search row,
	// and RefusesRow is Refuses for one; OpenCells is how many pictures wait in
	// the open sheet.
	QueueRowCell(key string, cell []byte) art.CellState
	RefusesRow(key string) bool
	OpenCells() int
	FlushOpenSheet() bool
	// SheetStuck is true while a full open sheet waits on a failed write: a
	// refusal then is not final.
	SheetStuck() bool
	RegisterCell(key string, file, cell byte)
	Err() error
}

// Deps are the engine's collaborators; tests fake all of them.
type Deps struct {
	Windows func() []wow.Window
	Capture capture.Capturer
	Player  func() (media.Player, error) // opened when the game is seen, closed when it is gone
	LinkDir func() (string, error)       // wow.ResolveAddonDir
	Now     func() time.Time
	Log     func(format string, args ...any)
	// Trace receives the one-line-per-answer timing record. Nil (production
	// default) drops it: a line every few seconds for as long as music plays is
	// a measurement aid, not something a user's log should fill up with.
	Trace func(format string, args ...any)
	// Timing receives the measuring lines of the -timing flag. Nil (production
	// default) records nothing.
	Timing *timing.Recorder
	// NewWriter makes the link.Writer for a link directory. Nil means
	// link.NewWriter(dir, 0), the production pool. Tests supply one with a small
	// pool.
	NewWriter func(dir string) *link.Writer
	// NewCovers makes the cover store for a link directory. Nil means the art
	// folder beside it. Tests supply a fake.
	NewCovers func(linkDir string) Covers
}

// pendingRequest is a request waiting for an answer.
type pendingRequest struct {
	slot    uint32
	queue   bool                  // asks for the queue rather than the state
	list    *protocol.ListRequest // asks for a page of the library
	first   time.Time             // first capture of this request
	retryAt time.Time             // not before this after a failed write
	flushed bool                  // the open song sheet was already written for this request
	noHold  bool                  // the game asked to be answered at once; see honoursNoHold
}

// Engine is the loop. Only Tick, and the helpers it calls, touch anything but
// the status snapshot, which Status and Interval read under mu.
type Engine struct {
	d Deps

	mu   sync.Mutex // guards status, fast, min and slow only
	st   Status
	fast bool
	min  bool // every game window is minimised
	slow bool // listening for longer than ListenFast: see ListenInterval

	listenAt time.Time // since when the phase has been Listening; zero when it is not

	// setup, per link directory
	dir        string // directory EnsurePool/Clean/StartSession ran for
	w          *link.Writer
	dirOK      bool
	dirAt      time.Time // when LinkDir was last asked
	setupRetry time.Time
	reload     bool
	covers     Covers // nil when the cover files could not be made: no covers, the link still runs
	// coversWithLink: the cover files were made before the session file, in
	// this run. A hello that carries the session token then comes from a game
	// load that began after both existed.
	coversWithLink bool
	// repairing: the addon folder was replaced and its files are being made
	// again. The repair has its own log line, so the setup attempt that does it
	// adds none of the first-start ones. The mark ends with that attempt.
	repairing bool

	// player
	player      media.Player
	playerRetry time.Time

	// link
	linked    bool
	hwnd      uintptr
	lastFrame time.Time
	haveNonce bool
	// loads counts the UI loads seen; loadNonce is the nonce of the last one. They
	// outlive an unlink, so a link lost and found by the same load is not a new one.
	loads     int
	loadNonce uint32
	nonce     uint32
	sender    *link.Sender
	dedupe    link.Deduper

	// hello throttle
	helloSeen  bool
	helloNonce uint32
	helloToken uint32
	helloAt    time.Time

	// requests: slot numbers only grow within a nonce, so one number is the
	// whole "already answered" memory. Anything <= highest is ignored.
	highest uint32
	pending *pendingRequest
	// repeatFull is set when a full state answered a no-hold request and the
	// sender was told to send it once more; that second full state is not
	// repeated again.
	repeatFull bool
	// openedAt is when the store's open sheet first held a picture, zero while
	// none does; see RowSheetWait. Song and row answers both write it, only
	// row answers read it.
	openedAt time.Time

	// commands
	lastCmdAt time.Time
	cmdWait   bool // a command was accepted and the player has not ticked since
	lastCmd   byte // id of the last accepted command, for the settle check
	badCmd    string
	seekWait  bool      // the last accepted command was a seek and no tick has followed
	seekAt    time.Time // when that seek was accepted

	// parts is the time the running tick spent in scan, cover and serve; it is
	// kept only while Deps.Timing is set.
	parts [3]time.Duration
	// nowSeenAt is when the playing track was last seen to change, and nowKey
	// the track it was; nowGen is the cover generation last placed. Kept only
	// while Deps.Timing is set. nowKey is a hash, never logged.
	nowSeenAt time.Time
	nowKey    uint64
	nowGen    uint64

	logAt map[string]time.Time
	// logLast is the last message logChanged wrote for each key.
	logLast map[string]string
}

// New returns an engine. Nil Now and Log are replaced by time.Now and a no-op.
func New(d Deps) *Engine {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	return &Engine{d: d, logAt: map[string]time.Time{}}
}

// Close releases the media player. Call it once no Tick is running or will
// run; the engine must not be used afterwards.
func (e *Engine) Close() {
	e.closePlayer()
}

// Status returns the current status. It is safe to call from any goroutine.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.st
}

// Interval is how long the runner should wait before the next Tick.
func (e *Engine) Interval() time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.fast && e.slow:
		return ListenInterval
	case e.fast:
		return CaptureInterval
	case e.min:
		return MinimizedInterval
	}
	return IdleInterval
}

func (e *Engine) publish(p Phase, fast, minimized bool) {
	title, artist := "", ""
	if e.player != nil && p >= Listening {
		ps := e.player.State(e.d.Now())
		title, artist = ps.Title, ps.Artist
		if e.d.Timing != nil {
			if k := trackHash(title, artist); k != e.nowKey {
				e.nowKey, e.nowSeenAt = k, time.Now()
			}
		}
	}
	now := e.d.Now()
	if p != Listening {
		e.listenAt = time.Time{}
	} else if e.listenAt.IsZero() {
		e.listenAt = now
	}
	e.mu.Lock()
	reload := e.reload || (e.covers != nil && e.covers.NeedsReload())
	e.st = Status{Phase: p, Title: title, Artist: artist, ReloadNeeded: reload, Loads: e.loads}
	e.fast, e.min = fast, minimized
	e.slow = p == Listening && now.Sub(e.listenAt) >= ListenFast
	e.mu.Unlock()
}

// trackHash is a 64-bit FNV-1a hash of the title and artist, used only to see
// that the track changed; nothing of the text is kept or written.
func trackHash(title, artist string) uint64 {
	h := uint64(14695981039346656037)
	for _, s := range [2]string{title, artist} {
		for i := 0; i < len(s); i++ {
			h = (h ^ uint64(s[i])) * 1099511628211
		}
		h = (h ^ 0xff) * 1099511628211
	}
	return h
}

// logLimited logs msg at most once per logEvery for the same key.
func (e *Engine) logLimited(now time.Time, key, format string, args ...any) {
	if t, ok := e.logAt[key]; ok && now.Sub(t) < logEvery {
		return
	}
	for k, t := range e.logAt { // forget what the throttle no longer needs
		if now.Sub(t) >= logEvery {
			delete(e.logAt, k)
		}
	}
	e.logAt[key] = now
	e.d.Log(format, args...)
}

// logChanged logs a failure that is retried for as long as it lasts: once, and
// again only when its text changes. clearLogged forgets it once the step
// works, so a later failure of the same kind is logged again.
func (e *Engine) logChanged(key, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if e.logLast[key] == msg {
		return
	}
	if e.logLast == nil {
		e.logLast = map[string]string{}
	}
	e.logLast[key] = msg
	e.d.Log("%s", msg)
}

func (e *Engine) clearLogged(key string) { delete(e.logLast, key) }

// Tick performs one step. The runner calls it every Interval().
func (e *Engine) Tick() {
	if e.d.Timing == nil {
		e.tick(false)
		return
	}
	start := time.Now()
	e.parts = [3]time.Duration{}
	e.tick(true)
	e.d.Timing.Tick(start, time.Since(start), e.parts)
}

func (e *Engine) tick(timed bool) {
	now := e.d.Now()
	ws := e.d.Windows()
	if len(ws) == 0 {
		e.gameGone()
		e.publish(Asleep, false, false)
		return
	}
	if !e.prepare(now) {
		e.publish(NoAddon, false, false)
		return
	}
	e.ensurePlayer(now)
	e.drainChanges()
	e.settleSeek(now)
	var t time.Time
	if timed {
		t = time.Now()
	}
	e.scan(ws, now)
	if timed {
		e.parts[0], t = time.Since(t), time.Now()
	}
	if e.linked {
		e.coverSlot(now) // written now, so the answer that names it is not held up
	}
	if timed {
		e.parts[1], t = time.Since(t), time.Now()
	}
	e.servePending(now)
	if timed {
		e.parts[2] = time.Since(t)
	}
	allMin := allMinimized(ws)
	if e.linked {
		e.publish(Linked, !allMin, allMin)
	} else {
		e.publish(Listening, !allMin, allMin)
	}
}

// allMinimized reports whether every window is minimised. A minimised game is
// still a running game; it just shows no strip to capture.
func allMinimized(ws []wow.Window) bool {
	for _, w := range ws {
		if !w.Minimized {
			return false
		}
	}
	return len(ws) > 0
}

// gameGone releases everything tied to a running game. The writer, and with it
// the session token, stays: StartSession runs once per link directory.
func (e *Engine) gameGone() {
	e.closePlayer()
	e.unlink()
	e.haveNonce = false
	e.dirOK = false
	e.dirAt = time.Time{}
}

// settleSeek corrects an ignored seek: if the player reported nothing for
// SeekSettle after it, the addon's optimistic position may be wrong and the
// drift check cannot see it (it compares with what was last sent), so the next
// answer is made a full state. A real seek arrives as a tick and cancels this.
func (e *Engine) settleSeek(now time.Time) {
	if !e.seekWait || now.Sub(e.seekAt) < SeekSettle {
		return
	}
	e.seekWait = false
	if e.linked && e.sender != nil {
		e.sender.Forget()
	}
}

func (e *Engine) closePlayer() {
	if e.player == nil {
		return
	}
	if err := e.player.Close(); err != nil {
		e.d.Log("engine: closing player: %v", err)
	}
	e.player = nil
}

// prepare resolves the link directory and runs first-time setup for it. It
// reports whether the engine may capture.
func (e *Engine) prepare(now time.Time) bool {
	if !e.dirOK || now.Sub(e.dirAt) >= IdleInterval {
		dir, err := e.d.LinkDir()
		e.dirAt = now
		if err != nil {
			e.dirOK = false
			e.unlink()
			e.closePlayer()
			e.logChanged("linkdir", "engine: link directory unavailable: %v", err)
			return false
		}
		e.clearLogged("linkdir")
		e.dirOK = true
		replaced := dir == e.dir && e.w != nil && !e.folderIntact()
		if replaced {
			// An addon manager swapped the folder: our files went with it.
			// Prepare it as on a first start, which also raises the reload hint.
			e.d.Log("engine: the addon folder was replaced; preparing it again")
			e.repairing = true
		}
		if dir != e.dir || replaced {
			e.dir, e.w, e.covers, e.coversWithLink = "", nil, nil, false
			e.unlink()
			e.haveNonce = false
			e.setup(now, dir)
		}
	}
	if e.w == nil && !now.Before(e.setupRetry) {
		if dir, err := e.d.LinkDir(); err == nil {
			e.setup(now, dir)
		}
	}
	return e.w != nil
}

// folderIntact reports whether the files the engine made are still there: the
// session file and, when covers are on, the cover pool's index. Two file
// lookups, never a listing.
func (e *Engine) folderIntact() bool {
	return e.w.HasSession() && (e.covers == nil || e.covers.PoolPresent())
}

// setup makes the cover files beside dir, then runs EnsurePool, Clean and
// StartSession once for dir.
func (e *Engine) setup(now time.Time, dir string) {
	if now.Before(e.setupRetry) {
		return
	}
	// A repair ends with this attempt, whether or not it worked.
	defer func() { e.repairing = false }()
	var w *link.Writer
	if e.d.NewWriter != nil {
		w = e.d.NewWriter(dir)
	} else {
		w = link.NewWriter(dir, 0)
	}
	// The cover files come first: a game load that can read the session file
	// made below has then seen them too.
	// HasSession counts a lookup error other than "not there" (access denied, a
	// sharing violation) as a session, so such an error reads as an old link, not
	// a new one. That is safe here: newLink only decides whether the cover store
	// may trust that the game has seen the cover files made just below, and an old
	// link makes it fall back to inferring that from the hello's nonce instead.
	newLink := !w.HasSession()
	e.setupCovers(dir)
	e.coversWithLink = newLink && e.covers != nil
	created, err := w.EnsurePool()
	if err != nil {
		e.setupRetry = now.Add(retryEvery)
		e.logChanged("pool", "engine: link files: %v", err)
		return
	}
	e.clearLogged("pool")
	if created > 0 {
		e.reload = true
		if !e.repairing {
			e.d.Log("engine: reload needed: created %d link files in %s; type /reload in game", created, dir)
		}
	}
	if err := w.Clean(); err != nil {
		e.logChanged("clean", "engine: clean: %v", err)
	} else {
		e.clearLogged("clean")
	}
	if _, err := w.StartSession(); err != nil {
		e.setupRetry = now.Add(retryEvery)
		e.logChanged("session", "engine: session: %v", err)
		return
	}
	e.clearLogged("session")
	e.dir, e.w = dir, w
}

// setupCovers makes the cover store for the link directory dir. A failure
// costs the covers, not the link.
func (e *Engine) setupCovers(dir string) {
	var c Covers
	if e.d.NewCovers != nil {
		c = e.d.NewCovers(dir)
	} else {
		c = art.Open(filepath.Join(filepath.Dir(dir), art.DirName))
	}
	created, err := c.EnsurePool()
	if err != nil {
		e.covers = nil
		e.logChanged("covers", "engine: cover files: %v; covers are off", err)
		return
	}
	e.clearLogged("covers")
	if created > 0 && !e.repairing {
		e.d.Log("engine: created %d cover files; type /reload in game to see covers", created)
	}
	e.covers = c
}

// coverSlot is the art slot holding the current track's cover, 0 for none.
// The cover is written to its file the first time it is seen.
func (e *Engine) coverSlot(now time.Time) byte {
	if e.player == nil || e.covers == nil {
		return 0
	}
	img, gen := e.player.Cover()
	var t0 time.Time
	if e.d.Timing != nil && gen != e.nowGen {
		t0 = time.Now()
	}
	slot := e.covers.Slot(img, gen)
	if !t0.IsZero() {
		e.noteNowCover(t0, gen, len(img), slot)
	}
	if err := e.covers.Err(); err != nil {
		e.logLimited(now, "cover", "engine: cover: %v", err)
	}
	return slot
}

// noteNowCover records the playing track's cover being placed in its file: how
// long since the track change was seen, and how long the placing took.
func (e *Engine) noteNowCover(t0 time.Time, gen uint64, size int, slot byte) {
	e.nowGen = gen
	ln := e.d.Timing.Begin("now").Word("step", "write").Ms("writeMs", time.Since(t0)).Int("bytes", int64(size)).Bool("placed", slot != 0)
	if !e.nowSeenAt.IsZero() {
		ln = ln.Ms("sinceChangeMs", time.Since(e.nowSeenAt))
	}
	ln.End()
}

func (e *Engine) ensurePlayer(now time.Time) {
	if e.player != nil || e.d.Player == nil || now.Before(e.playerRetry) {
		return
	}
	p, err := e.d.Player()
	if err != nil || p == nil {
		e.playerRetry = now.Add(retryEvery)
		if err != nil {
			e.logChanged("player", "engine: no media player: %v", err)
		}
		return
	}
	e.clearLogged("player")
	e.player = p
}

// drainChanges notes that the player reported a change since the last tick.
func (e *Engine) drainChanges() {
	if e.player == nil {
		return
	}
	select {
	case <-e.player.Changes():
		e.cmdWait = false
		e.seekWait = false
	default:
	}
}

// state is the player's current state, zero (not playing, nothing possible)
// with no player.
func (e *Engine) state(now time.Time) protocol.State {
	if e.player == nil {
		return protocol.State{}
	}
	st := e.player.State(now)
	if st != (protocol.State{}) {
		st.ArtSlot = e.coverSlot(now)
		// A new revision changes the state, so the sender sends it in full and
		// the addon learns the queue is worth asking for.
		_, st.QueueRev = e.player.Queue()
	}
	return st
}
