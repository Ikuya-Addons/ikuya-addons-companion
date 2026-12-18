package engine

import (
	"bytes"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/wow"
)

// ---- fakes ----

type fakeCapture struct {
	frames map[uintptr][]color.RGBA
	errs   map[uintptr]error
	calls  map[uintptr]int
	onCap  func() // called at the start of every Capture
}

func newFakeCapture() *fakeCapture {
	return &fakeCapture{frames: map[uintptr][]color.RGBA{}, errs: map[uintptr]error{}, calls: map[uintptr]int{}}
}

func (f *fakeCapture) Capture(w wow.Window) ([]color.RGBA, error) {
	f.calls[w.HWND]++
	if f.onCap != nil {
		f.onCap()
	}
	if err := f.errs[w.HWND]; err != nil {
		return nil, err
	}
	px, ok := f.frames[w.HWND]
	if !ok {
		return blackStrip[:], nil // black strip: idle
	}
	return px, nil
}

// blackStrip is what an idle strip reads as; shared, so the fake allocates
// nothing and the benchmarks measure the engine.
var blackStrip [link.StripCells]color.RGBA

func (f *fakeCapture) total() int {
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

type fakePlayer struct {
	state  protocol.State
	cmds   []protocol.Command
	doErr  error
	ch     chan struct{}
	closed int
	onDo   func()

	cover    []byte
	coverGen uint64
	queue    []protocol.QueueTrack
	queueRev uint8
	list     protocol.List
	listReqs []protocol.ListRequest
	covers   protocol.CoverAnswer
	coverReq []protocol.ListRequest
	appID    string
}

// fakeCovers stands in for art.Store: slot is the answer for any cover.
type fakeCovers struct {
	slot      byte
	reload    bool
	poolErr   error
	created   int
	err       error
	hellos    []uint32
	sawPool   []bool
	slotCalls int
	gone      bool // the cover pool's index file is missing
	ensures   int  // EnsurePool calls
	lastCover []byte
	lastGen   uint64
	placed    [][]byte
	placeMap  map[string]byte // file per picture for Place; a missing picture gets 0
	songs     songTable       // the song cells the fake keeps, see songcovers_test.go
}

func (c *fakeCovers) EnsurePool() (int, error) {
	c.ensures++
	if c.gone {
		c.reload = true // like art.Store: a pool made again is new to the running game
	}
	c.gone = false
	return c.created, c.poolErr
}
func (c *fakeCovers) PoolPresent() bool { return !c.gone }
func (c *fakeCovers) OnHello(nonce uint32, sawPool bool) {
	c.hellos, c.sawPool = append(c.hellos, nonce), append(c.sawPool, sawPool)
}
func (c *fakeCovers) NeedsReload() bool { return c.reload }
func (c *fakeCovers) Err() error        { err := c.err; c.err = nil; return err }
func (c *fakeCovers) Place(cover []byte) byte {
	c.placed = append(c.placed, cover)
	return c.placeMap[string(cover)]
}
func (c *fakeCovers) Slot(cover []byte, gen uint64) byte {
	c.slotCalls++
	c.lastCover, c.lastGen = cover, gen
	if cover == nil {
		return 0
	}
	return c.slot
}

func newFakePlayer() *fakePlayer { return &fakePlayer{ch: make(chan struct{}, 1)} }

func (p *fakePlayer) Queue() ([]protocol.QueueTrack, uint8) { return p.queue, p.queueRev }
func (p *fakePlayer) List(req protocol.ListRequest) protocol.List {
	p.listReqs = append(p.listReqs, req)
	l := p.list
	l.Kind, l.Item, l.Offset = req.Kind, req.Item, req.Offset
	return l
}
func (p *fakePlayer) Covers(req protocol.ListRequest) protocol.CoverAnswer {
	p.coverReq = append(p.coverReq, req)
	a := p.covers
	a.Offset = req.Offset
	return a
}
func (p *fakePlayer) AppID() string           { return p.appID }
func (p *fakePlayer) Cover() ([]byte, uint64) { return p.cover, p.coverGen }

func (p *fakePlayer) State(time.Time) protocol.State { return p.state }
func (p *fakePlayer) Changes() <-chan struct{}       { return p.ch }
func (p *fakePlayer) Do(c protocol.Command) error {
	p.cmds = append(p.cmds, c)
	if p.onDo != nil {
		p.onDo()
	}
	return p.doErr
}
func (p *fakePlayer) Close() error { p.closed++; return nil }
func (p *fakePlayer) tick() {
	select {
	case p.ch <- struct{}{}:
	default:
	}
}

// ---- strip frames ----

func stripPx(msgType, seq byte, payload []byte) []color.RGBA {
	f := protocol.Encode(msgType, seq, payload)[0]
	pad := make([]byte, link.StripBytes)
	copy(pad, f)
	px := make([]color.RGBA, link.StripCells)
	for c := range px {
		px[c] = color.RGBA{R: pad[c*3], G: pad[c*3+1], B: pad[c*3+2], A: 255}
	}
	return px
}

func u32(v uint32) []byte { return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)} }

func helloPx(nonce, token uint32) []color.RGBA {
	return stripPx(protocol.MsgHello, 0, append(u32(nonce), u32(token)...))
}
func requestPx(slot uint32) []color.RGBA { return stripPx(protocol.MsgRequest, 1, u32(slot)) }

// requestNoHoldPx is a state request that asks to be answered at once.
func requestNoHoldPx(slot uint32) []color.RGBA {
	return stripPx(protocol.MsgRequest, 1, append(u32(slot), protocol.RequestNoHold))
}
func commandPx(seq byte, c protocol.Command) []color.RGBA {
	return stripPx(protocol.MsgCommand, seq, protocol.EncodeCommand(c))
}

// ---- rig ----

const win1 = uintptr(0x101)
const win2 = uintptr(0x202)

type rig struct {
	t      testing.TB
	e      *Engine
	cap    *fakeCapture
	player *fakePlayer
	covers *fakeCovers
	dir    string
	now    time.Time
	wins   []wow.Window
	dirErr error
	plErr  error
	opens  int
	mu     sync.Mutex
	logs   []string
}

// testPool is the slot count of the engines under test: far fewer than the
// production pool, so a rig is ready in milliseconds. Tests use slots 1..~10.
const testPool = 64

// newRig has a small pool already on disk, so the engine finds nothing to create.
func newRig(t *testing.T) *rig { return makeRig(t, false) }

// newRigEmpty has no pool yet and the production writer, so the engine's
// EnsurePool creates the whole real pool. It is the one test of the default
// wiring (nil Deps.NewWriter).
func newRigEmpty(t *testing.T) *rig {
	if testing.Short() {
		t.Skip("creates the whole production pool")
	}
	return makeRig(t, true)
}

// newRigFresh is a first run on a small pool: nothing is on disk yet, and the
// cover store is the real one in the art folder beside the link folder.
func newRigFresh(t *testing.T) *rig {
	r := makeRig(t, true)
	r.e.d.NewWriter = func(d string) *link.Writer { return link.NewWriter(d, 0, link.WithPool(testPool)) }
	return r
}

func makeRig(t testing.TB, empty bool) *rig {
	t.Helper()
	if tt, ok := t.(*testing.T); ok {
		tt.Parallel()
	}
	root := t.TempDir()
	dir := filepath.Join(root, "WoWify", "linkdata")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	var newWriter func(string) *link.Writer
	var newCovers func(string) Covers
	covers := &fakeCovers{}
	if !empty {
		newCovers = func(string) Covers { return covers }
		newWriter = func(d string) *link.Writer {
			return link.NewWriter(d, 0, link.WithPool(testPool))
		}
		if _, err := newWriter(dir).EnsurePool(); err != nil {
			t.Fatal(err)
		}
	}
	r := &rig{t: t, cap: newFakeCapture(), player: newFakePlayer(), covers: covers, dir: dir,
		now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), wins: []wow.Window{{HWND: win1}}}
	r.player.state = protocol.State{Playing: true, Title: "Song", Artist: "Band", DurationMs: 200000, PositionMs: 5000, CanNext: true}
	r.e = New(Deps{
		Windows: func() []wow.Window { return r.wins },
		Capture: r.cap,
		Player: func() (media.Player, error) {
			r.opens++
			if r.plErr != nil {
				return nil, r.plErr
			}
			return r.player, nil
		},
		NewWriter: newWriter,
		NewCovers: newCovers,
		LinkDir:   func() (string, error) { return r.dir, r.dirErr },
		Now:       func() time.Time { return r.now },
		Log: func(f string, a ...any) {
			r.mu.Lock()
			r.logs = append(r.logs, fmt.Sprintf(f, a...))
			r.mu.Unlock()
		},
	})
	// Tests read the per-answer trace through the same log.
	r.e.d.Trace = r.e.d.Log
	return r
}

func TestAnswerLinesAreNotLoggedWithoutTrace(t *testing.T) {
	r := newRig(t)
	r.e.d.Trace = nil
	r.see(win1, helloPx(nonceA, 0))
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatal("slot 1 was not answered")
	}
	if r.logged("kind=") != 0 {
		t.Fatalf("answer line logged without a trace sink: %q", r.logs)
	}
}

// see sets what window w shows, then runs one tick.
func (r *rig) see(w uintptr, px []color.RGBA) {
	r.cap.frames[w] = px
	r.e.Tick()
}

func (r *rig) advance(d time.Duration) { r.now = r.now.Add(d) }

func (r *rig) logged(sub string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, l := range r.logs {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func (r *rig) slotBytes(n uint32) []byte {
	b, err := os.ReadFile(filepath.Join(r.dir, link.SlotName(n)))
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func (r *rig) written(n uint32) bool { return len(r.slotBytes(n)) > 0 }

func (r *rig) clear(n uint32) {
	if err := os.Truncate(filepath.Join(r.dir, link.SlotName(n)), 0); err != nil {
		r.t.Fatal(err)
	}
}

func fullFont(slot, nonce uint32, seq byte, st protocol.State) []byte {
	frame := protocol.Encode(protocol.MsgState, seq, protocol.EncodeState(st))[0]
	return link.BuildFont(protocol.SlotBody(protocol.SlotKindFrame, uint16(slot), nonce, frame))
}

func noChangeFont(slot, nonce uint32) []byte {
	return link.BuildFont(protocol.SlotBody(protocol.SlotKindNoChange, uint16(slot), nonce, nil))
}

// link brings the rig to Linked on win1 with the given nonce.
func (r *rig) link(nonce uint32) {
	r.t.Helper()
	r.see(win1, helloPx(nonce, 0))
	if r.e.Status().Phase != Linked {
		r.t.Fatalf("phase %v, want Linked", r.e.Status().Phase)
	}
}

const nonceA = 0xAAAA0001
const nonceB = 0xBBBB0002

// ---- tests ----

func TestEngineAsleepWithoutWindow(t *testing.T) {
	r := newRig(t)
	r.wins = nil
	for range 3 {
		r.e.Tick()
	}
	if r.cap.total() != 0 {
		t.Fatalf("capture called %d times with no window", r.cap.total())
	}
	if r.e.Status().Phase != Asleep || r.e.Interval() != IdleInterval {
		t.Fatalf("status %+v interval %v", r.e.Status(), r.e.Interval())
	}
	if r.opens != 0 {
		t.Fatal("player opened with no game")
	}
}

func TestEngineHelloThenRequestAnswered(t *testing.T) {
	r := newRig(t)
	if r.e.Status().Phase != Asleep {
		t.Fatalf("initial phase %v", r.e.Status().Phase)
	}
	r.see(win1, helloPx(nonceA, 0))
	st := r.e.Status()
	if st.Phase != Linked || st.Title != "Song" || st.Artist != "Band" {
		t.Fatalf("status %+v", st)
	}
	if r.e.Interval() != CaptureInterval {
		t.Fatalf("interval %v", r.e.Interval())
	}
	r.see(win1, requestPx(1))
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, r.player.state)) {
		t.Fatal("slot 1 is not a kind-1 full state under the nonce")
	}
	if r.logged("slot=1 kind=full ms=") != 1 {
		t.Fatalf("answer log missing: %q", r.logs)
	}
}

func TestEngineAnswersEachSlotOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatal("not answered")
	}
	r.clear(1)
	for range 20 {
		r.advance(50 * time.Millisecond)
		r.see(win1, requestPx(1))
	}
	if r.written(1) {
		t.Fatal("slot 1 was written again")
	}
	if n := r.logged("slot=1 "); n != 1 {
		t.Fatalf("%d answers logged", n)
	}
}

func TestEngineNoChangeWhenStateUnchanged(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, requestPx(1))
	r.advance(time.Second)
	r.player.state.PositionMs += 1000 // plays along: extrapolation holds
	r.see(win1, requestPx(2))
	if !bytes.Equal(r.slotBytes(2), noChangeFont(2, nonceA)) {
		t.Fatal("slot 2 is not a no-change answer")
	}
	if r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("log: %q", r.logs)
	}
	r.advance(time.Second)
	r.player.state.Title = "Other"
	r.see(win1, requestPx(3))
	if !bytes.Equal(r.slotBytes(3), fullFont(3, nonceA, 1, r.player.state)) {
		t.Fatal("slot 3 is not a full state")
	}
}

func TestEngineCommandExecutedOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	c := protocol.Command{ID: protocol.CmdSeek, Arg: 12345}
	for range 10 {
		r.see(win1, commandPx(7, c))
	}
	if len(r.player.cmds) != 1 || r.player.cmds[0] != c {
		t.Fatalf("commands: %+v", r.player.cmds)
	}
	r.see(win1, commandPx(8, protocol.Command{ID: protocol.CmdNext}))
	if len(r.player.cmds) != 2 {
		t.Fatalf("commands: %+v", r.player.cmds)
	}
}

func TestEngineHoldsRequestUntilPlayerReports(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(1))
	if r.written(1) {
		t.Fatal("answered before the player reported")
	}
	r.player.state.Title = "Next Song"
	r.player.tick()
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(1))
	want := r.player.state
	want.PositionMs -= 50 // as of when the request was first seen, 50 ms before the answer
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, want)) {
		t.Fatal("not answered with the new state")
	}
}

func TestEngineAnswersAfterCommandTimeout(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	r.see(win1, requestPx(1))
	if r.written(1) {
		t.Fatal("answered inside the settle time")
	}
	r.advance(CommandSettle + time.Millisecond)
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatal("not answered after the settle time")
	}
}

func TestEnginePendingAnsweredAfterSettleEvenWhenStripIdle(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	r.advance(10 * time.Millisecond)
	r.see(win1, requestPx(1))
	if r.written(1) {
		t.Fatal("answered early")
	}
	r.see(win1, make([]color.RGBA, link.StripCells)) // strip went idle
	r.advance(CommandSettle)
	r.see(win1, make([]color.RGBA, link.StripCells))
	if !r.written(1) {
		t.Fatal("pending request not answered after settle")
	}
	// the latency counts from the first capture, 10 ms + 300 ms earlier
	if r.logged("slot=1 kind=full ms=300") != 1 {
		t.Fatalf("log: %q", r.logs)
	}
}

func TestEnginePendingAnsweredWhenPlayerTicksEvenWhenStripIdle(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	r.see(win1, requestPx(1))
	r.see(win1, make([]color.RGBA, link.StripCells))
	if r.written(1) {
		t.Fatal("answered early")
	}
	r.player.tick()
	r.see(win1, make([]color.RGBA, link.StripCells))
	if !r.written(1) {
		t.Fatal("not answered after the player ticked")
	}
}

func TestEngineAdoptsNewNonce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, requestPx(1))
	r.see(win1, requestPx(2))
	r.clear(1)
	r.clear(2)
	// the addon reloads: strip shows the new hello, then requests restart at 1
	r.see(win1, helloPx(nonceB, 0))
	r.see(win1, requestPx(1))
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceB, 0, r.player.state)) {
		t.Fatal("slot 1 not answered under the new nonce as a full state")
	}
	// the window goes away and returns: no hello since, so a request is ignored
	r.wins = nil
	r.e.Tick()
	r.wins = []wow.Window{{HWND: win1}}
	r.clear(1)
	r.see(win1, requestPx(1))
	if r.written(1) {
		t.Fatal("request answered with no hello since the change")
	}
}

func TestEngineRequestBeforeHelloIgnored(t *testing.T) {
	r := newRig(t)
	r.see(win1, requestPx(1))
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	if r.written(1) || len(r.player.cmds) != 0 {
		t.Fatal("acted before any hello")
	}
}

func TestEngineSurvivesUndecodableFrames(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	bad := requestPx(1)
	bad[3].R ^= 0x55 // breaks the CRC
	r.see(win1, bad)
	r.see(win1, make([]color.RGBA, 5)) // wrong cell count
	r.cap.errs[win1] = fmt.Errorf("boom")
	r.e.Tick()
	r.e.Tick()
	delete(r.cap.errs, win1)
	r.see(win1, stripPx(0x7e, 0, []byte{1, 2})) // unknown type
	if r.written(1) || r.e.Status().Phase != Linked {
		t.Fatal("garbage changed state")
	}
	if n := r.logged("boom"); n != 1 {
		t.Fatalf("capture error logged %d times", n)
	}
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatal("did not recover")
	}
}

func TestEngineAnswersEmptyStateWithoutPlayer(t *testing.T) {
	r := newRig(t)
	r.plErr = fmt.Errorf("no media")
	r.link(nonceA)
	r.see(win1, requestPx(1))
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, protocol.State{})) {
		t.Fatal("not the empty state")
	}
	if r.e.Status().Title != "" {
		t.Fatal("title with no player")
	}
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	if r.logged("dropped") != 1 {
		t.Fatalf("command drop not logged: %q", r.logs)
	}
	// the open is retried at most every 10 s
	n := r.opens
	r.advance(5 * time.Second)
	r.e.Tick()
	if r.opens != n {
		t.Fatal("retried too early")
	}
	r.advance(6 * time.Second)
	r.plErr = nil
	r.e.Tick()
	if r.opens != n+1 {
		t.Fatalf("not retried: %d opens", r.opens)
	}
}

func TestEngineGameGoneThenBack(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	sentinel, err := os.ReadFile(filepath.Join(r.dir, link.SessionFileName))
	if err != nil || len(sentinel) == 0 {
		t.Fatalf("no session token written: %v", err)
	}
	r.wins = nil
	r.e.Tick()
	if r.player.closed != 1 || r.e.Status().Phase != Asleep || r.e.Interval() != IdleInterval {
		t.Fatalf("closed=%d status=%+v", r.player.closed, r.e.Status())
	}
	r.wins = []wow.Window{{HWND: win2}}
	r.see(win2, helloPx(nonceB, 0))
	if r.e.Status().Phase != Linked {
		t.Fatal("did not relink")
	}
	after, _ := os.ReadFile(filepath.Join(r.dir, link.SessionFileName))
	if !bytes.Equal(sentinel, after) {
		t.Fatal("session token rewritten on return")
	}
	if r.opens != 2 {
		t.Fatalf("player opened %d times", r.opens)
	}
	r.see(win2, requestPx(1))
	if !r.written(1) {
		t.Fatal("not answering after return")
	}
}

func TestEngineNoAddonFolder(t *testing.T) {
	r := newRig(t)
	pool := r.dir
	r.dir = filepath.Join(t.TempDir(), "WoWify", "linkdata") // must stay untouched
	r.dirErr = wow.ErrNoAddon
	r.see(win1, helloPx(nonceA, 0))
	if r.opens != 0 {
		t.Fatal("player opened with no addon")
	}
	if r.e.Status().Phase != NoAddon || r.e.Interval() != IdleInterval {
		t.Fatalf("status %+v", r.e.Status())
	}
	if _, err := os.Stat(r.dir); err == nil {
		t.Fatal("link directory created")
	}
	if r.cap.total() != 0 {
		t.Fatal("captured with no addon")
	}
	r.dirErr = nil
	r.dir = pool
	r.advance(IdleInterval)
	r.see(win1, helloPx(nonceA, 0))
	if r.e.Status().Phase != Linked {
		t.Fatalf("did not recover: %+v", r.e.Status())
	}
	// the folder disappears after the player was opened: the player is closed
	r.dirErr = wow.ErrNoAddon
	r.advance(IdleInterval)
	r.e.Tick()
	if r.e.Status().Phase != NoAddon || r.player.closed != 1 {
		t.Fatalf("status %+v, player closed %d times", r.e.Status(), r.player.closed)
	}
}

func TestEnginePoolCreatedReportsReloadNeeded(t *testing.T) {
	r := newRigEmpty(t)
	r.see(win1, helloPx(nonceA, 0)) // first run: pool did not exist, addon load is old
	if !r.e.Status().ReloadNeeded || r.e.Status().Phase != Linked {
		t.Fatalf("status %+v", r.e.Status())
	}
	for range 5 {
		r.advance(50 * time.Millisecond)
		r.see(win1, helloPx(nonceA, 0))
	}
	if !r.e.Status().ReloadNeeded {
		t.Fatal("a token-0 hello cleared ReloadNeeded")
	}
	if r.logged("reload needed") != 1 || !strings.Contains(strings.Join(r.logs, "\n"), "16385") {
		t.Fatalf("logs: %q", r.logs)
	}
	r.see(win1, helloPx(nonceB, r.token())) // after /reload: the addon read the session file
	if r.e.Status().ReloadNeeded {
		t.Fatal("ReloadNeeded survived a hello with a token")
	}
	if r.logged("reload needed") != 1 {
		t.Fatal("logged more than once")
	}
}

func TestEngineExistingPoolNeverReloadNeeded(t *testing.T) {
	r := newRig(t)
	r.see(win1, make([]color.RGBA, link.StripCells))
	r.see(win1, helloPx(nonceA, 0))
	r.see(win1, helloPx(nonceA, 7))
	if r.e.Status().ReloadNeeded || r.logged("reload needed") != 0 {
		t.Fatalf("reload reported for an existing pool: %+v %q", r.e.Status(), r.logs)
	}
}

func TestEngineHelloThrottled(t *testing.T) {
	r := newRig(t)
	r.see(win1, helloPx(nonceA, 0x1234))
	// OnHello with a token that matches the engine's own token rotates it
	tokenFile := func() []byte {
		b, _ := os.ReadFile(filepath.Join(r.dir, link.SessionFileName))
		return b
	}
	// no token from the hello matches (0x1234 is not the real token): nothing to rewrite.
	before := tokenFile()
	for range 50 {
		r.advance(50 * time.Millisecond)
		r.see(win1, helloPx(nonceA, 0x1234))
	}
	if !bytes.Equal(before, tokenFile()) {
		t.Fatal("sentinel changed")
	}
	hellos := func() int { return r.logged("engine: hello nonce=") }
	if hellos() != 1 {
		t.Fatalf("OnHello called %d times in 2.5 s", hellos())
	}
	r.advance(5 * time.Second)
	r.see(win1, helloPx(nonceA, 0x1234))
	if hellos() != 2 {
		t.Fatalf("OnHello calls = %d after 5 s more", hellos())
	}
	r.see(win1, helloPx(nonceA, 0x9999)) // a different token is a new pair
	if hellos() != 3 {
		t.Fatalf("OnHello calls = %d for a new token", hellos())
	}
}

func TestEngineWriteErrorLeavesSlotUnanswered(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	slot := filepath.Join(r.dir, link.SlotName(1))
	if err := os.Remove(slot); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(slot, 0o755); err != nil { // a rename over a directory fails
		t.Fatal(err)
	}
	r.see(win1, requestPx(1))
	if r.logged("slot=1 kind=") != 0 || r.logged("answer") == 0 {
		t.Fatalf("logs: %q", r.logs)
	}
	if err := os.Remove(slot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(slot, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.advance(AnswerRetry)
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatalf("repeat of the request was not retried: %q", r.logs)
	}
}

func TestEngineLinkedWindowDisappears(t *testing.T) {
	r := newRig(t)
	r.wins = []wow.Window{{HWND: win1}, {HWND: win2}}
	r.cap.frames[win1] = make([]color.RGBA, link.StripCells)
	r.see(win2, helloPx(nonceA, 0))
	if r.e.Status().Phase != Linked {
		t.Fatal("not linked")
	}
	r.cap.calls = map[uintptr]int{}
	r.e.Tick()
	if r.cap.calls[win1] != 0 || r.cap.calls[win2] != 1 {
		t.Fatalf("captured %v, want only the linked window", r.cap.calls)
	}
	// the linked window goes; the other one hellos
	r.wins = []wow.Window{{HWND: win1}}
	r.see(win1, helloPx(nonceB, 0))
	if r.e.Status().Phase != Linked || r.cap.calls[win1] == 0 {
		t.Fatalf("status %+v", r.e.Status())
	}
	r.see(win1, requestPx(1))
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceB, 0, r.player.state)) {
		t.Fatal("not answered under the new nonce")
	}
}

func TestEngineMultiWindowAdoptsFirstHello(t *testing.T) {
	r := newRig(t)
	r.wins = []wow.Window{{HWND: win1}, {HWND: win2}}
	r.cap.frames[win1] = helloPx(nonceA, 0)
	r.cap.frames[win2] = helloPx(nonceB, 0)
	r.e.Tick()
	r.cap.calls = map[uintptr]int{}
	r.cap.frames[win1] = requestPx(1)
	r.cap.frames[win2] = requestPx(2)
	r.e.Tick()
	if r.cap.calls[win2] != 0 || !r.written(1) || r.written(2) {
		t.Fatal("did not stick to the first window")
	}
}

func TestEngineLinkLost(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.cap.frames[win1] = make([]color.RGBA, link.StripCells)
	r.advance(LinkLost - time.Second)
	r.e.Tick()
	if r.e.Status().Phase != Linked {
		t.Fatal("dropped early")
	}
	r.advance(2 * time.Second)
	r.e.Tick()
	if r.e.Status().Phase != Listening {
		t.Fatalf("phase %v after 20 s of silence", r.e.Status().Phase)
	}
	r.see(win1, helloPx(nonceA, 0))
	if r.e.Status().Phase != Linked {
		t.Fatal("did not relink")
	}
}

func (r *rig) minimize() { r.wins = []wow.Window{{HWND: win1, Minimized: true}} }
func (r *rig) restore()  { r.wins = []wow.Window{{HWND: win1}} }

func TestEngineMinimizedLinkedKeepsEverything(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	calls := r.cap.total()
	r.minimize()
	for range 10 { // 5 s at the minimised rate
		r.advance(MinimizedInterval)
		r.e.Tick()
	}
	if r.player.closed != 0 || r.opens != 1 {
		t.Fatalf("player closed %d times, opened %d", r.player.closed, r.opens)
	}
	if r.cap.total() != calls {
		t.Fatalf("captured a minimised window %d times", r.cap.total()-calls)
	}
	if r.e.Status().Phase != Linked || r.e.Interval() != MinimizedInterval {
		t.Fatalf("status %+v interval %v", r.e.Status(), r.e.Interval())
	}
	r.restore()
	hellos := r.logged("linked to window")
	r.see(win1, requestPx(2))
	if r.logged("slot=2 ") != 1 || r.logged("linked to window") != hellos {
		t.Fatalf("not answered after restore without a new hello: %q", r.logs)
	}
	if r.e.Interval() != CaptureInterval {
		t.Fatalf("interval %v after restore", r.e.Interval())
	}
}

func TestEngineMinimizedLongListensThenRelinks(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	r.minimize()
	r.advance(LinkLost + 5*time.Second)
	r.e.Tick()
	if st := r.e.Status(); st.Phase != Listening {
		t.Fatalf("phase %v after 25 s minimised, want Listening", st.Phase)
	}
	if r.player.closed != 0 {
		t.Fatal("player closed while the game is still running")
	}
	r.restore()
	r.see(win1, helloPx(nonceA, 0))
	r.see(win1, requestPx(2))
	if r.logged("slot=2 ") != 1 || r.e.Status().Phase != Linked {
		t.Fatalf("not relinked and answered: %q", r.logs)
	}
}

func TestEngineOnlyMinimizedFromTheStart(t *testing.T) {
	r := newRig(t)
	r.minimize()
	for range 5 {
		r.e.Tick()
	}
	if r.cap.total() != 0 {
		t.Fatalf("captured %d times", r.cap.total())
	}
	if st := r.e.Status(); st.Phase != Listening || r.e.Interval() != MinimizedInterval {
		t.Fatalf("status %+v interval %v", st, r.e.Interval())
	}
	if r.opens != 1 {
		t.Fatalf("player opened %d times: a minimised game is a running game", r.opens)
	}
	if _, err := os.Stat(filepath.Join(r.dir, link.SessionFileName)); err != nil {
		t.Fatalf("setup did not run: %v", err)
	}
}

func TestEngineStatusIsSafeConcurrently(t *testing.T) {
	r := newRig(t)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
				_ = r.e.Status()
				_ = r.e.Interval()
			}
		}
	})
	r.link(nonceA)
	for i := uint32(1); i < 30; i++ {
		r.advance(50 * time.Millisecond)
		r.see(win1, requestPx(i))
	}
	close(done)
	wg.Wait()
}

func TestEngineCommandParseErrorLoggedOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	for range 5 {
		r.see(win1, stripPx(protocol.MsgCommand, 3, []byte{0x7f}))
	}
	if len(r.player.cmds) != 0 || r.logged("command") != 1 {
		t.Fatalf("cmds %v logs %q", r.player.cmds, r.logs)
	}
}

func TestEngineWriteFailureBacksOff(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	slot := filepath.Join(r.dir, link.SlotName(1))
	if err := os.Remove(slot); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	for range 99 { // ticks at 0 .. 4.9 s; the last write attempt is at 4.5 s
		r.see(win1, requestPx(1))
		r.advance(50 * time.Millisecond)
	}
	fails := r.logged("failed")
	if fails != 1 { // one text, inside the 10 s throttle
		t.Fatalf("%d failure log lines for 5 s of ticks", fails)
	}
	if err := os.Remove(slot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(slot, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// The slot works again, but the retry is not due until 5.0 s: a loop that
	// tried on every 50 ms tick would have answered here.
	r.see(win1, requestPx(1))
	if r.written(1) {
		t.Fatal("retried before AnswerRetry elapsed")
	}
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(1))
	if !r.written(1) || r.logged("slot=1 kind=") != 1 {
		t.Fatalf("not answered once after the write recovered: %q", r.logs)
	}
}

// answered links, answers slot 1 (a full state: the sender now remembers it)
// and returns, so a later "full" cannot be the first-answer-is-always-full rule.
func (r *rig) answeredOnce() {
	r.t.Helper()
	r.link(nonceA)
	r.see(win1, requestPx(1))
	if r.logged("slot=1 kind=full") != 1 {
		r.t.Fatalf("precondition: slot 1 not answered in full: %q", r.logs)
	}
	r.advance(50 * time.Millisecond)
}

func TestEngineUnsupportedCommandLoggedOnlyUnderTrace(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	r.player.doErr = fmt.Errorf("%w: test", media.ErrUnsupported)
	r.e.d.Trace = nil
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdPlay}))
	r.advance(50 * time.Millisecond)
	if r.logged("unsupported by this source") != 0 {
		t.Fatalf("refusal logged without trace: %q", r.logs)
	}
	r.e.d.Trace = r.e.d.Log
	r.see(win1, commandPx(2, protocol.Command{ID: protocol.CmdPlay}))
	r.advance(50 * time.Millisecond)
	if r.logged("unsupported by this source") != 1 {
		t.Fatalf("refusal not traced: %q", r.logs)
	}
}

func TestEngineAnswersAfterRefusedCommand(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	r.player.doErr = fmt.Errorf("app refused")
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdPlay}))
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=full") != 1 {
		t.Fatalf("the answer after a refused command is not a full state: %q", r.logs)
	}
	if r.logged("app refused") != 1 {
		t.Fatalf("refusal not logged: %q", r.logs)
	}
	r.advance(time.Second)
	r.see(win1, requestPx(3))
	if r.logged("slot=3 kind=nochange") != 1 {
		t.Fatalf("only one forced full answer: %q", r.logs)
	}
}

func TestEngineAnswersFullAfterCommandWithNoPlayer(t *testing.T) {
	r := newRig(t)
	r.plErr = fmt.Errorf("no media")
	r.answeredOnce()
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdPlay}))
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=full") != 1 {
		t.Fatalf("the answer after a command with no player is not full: %q", r.logs)
	}
}

func TestEngineAnswersFullWhenCommandChangedNothing(t *testing.T) {
	// The request is already pending when the command settles unanswered.
	r := newRig(t)
	r.answeredOnce()
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdPlay}))
	r.see(win1, requestPx(2))
	r.advance(CommandSettle + time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=full") != 1 {
		t.Fatalf("settle expired with no player tick, answer not full: %q", r.logs)
	}
}

func TestEngineCommandBeforeRequestStillForcesFullAnswer(t *testing.T) {
	// The command arrives with no request pending; the request comes later.
	r := newRig(t)
	r.answeredOnce()
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdPlay}))
	r.advance(CommandSettle + time.Second)
	r.see(win1, make([]color.RGBA, link.StripCells))
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=full") != 1 {
		t.Fatalf("a command that changed nothing was forgotten: %q", r.logs)
	}
}

func TestEngineCommandThatChangedSomethingDoesNotForce(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdPlay}))
	r.player.tick() // the app reported a change
	r.advance(100 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("a command the player confirmed forced a full answer: %q", r.logs)
	}
}

func TestEngineSeekIsNotForcedFull(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdSeek, Arg: 90000}))
	r.advance(CommandSettle + time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("a seek with no tick yet forced a full answer: %q", r.logs)
	}
}

func seekCmd(seq byte) []color.RGBA {
	return commandPx(seq, protocol.Command{ID: protocol.CmdSeek, Arg: 90000})
}

func TestEngineIgnoredSeekIsCorrectedAfterSeekSettle(t *testing.T) {
	r := newRig(t)
	r.player.state.Playing = false // a playing state drifts on its own after a few seconds
	r.answeredOnce()
	r.see(win1, seekCmd(1))
	r.advance(400 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("the request after a seek was forced full too early: %q", r.logs)
	}
	r.advance(2100 * time.Millisecond) // 2.5 s after the seek
	r.see(win1, requestPx(3))
	if r.logged("slot=3 kind=full") != 1 {
		t.Fatalf("an ignored seek was not corrected: %q", r.logs)
	}
	r.advance(time.Second)
	r.see(win1, requestPx(4))
	if r.logged("slot=4 kind=nochange") != 1 {
		t.Fatalf("the correction was repeated: %q", r.logs)
	}
}

func TestEngineSeekConfirmedByTickIsNotCorrected(t *testing.T) {
	r := newRig(t)
	r.player.state.Playing = false // a playing state drifts on its own after a few seconds
	r.answeredOnce()
	r.see(win1, seekCmd(1))
	r.advance(time.Second)
	r.player.tick()
	r.see(win1, make([]color.RGBA, link.StripCells))
	r.advance(1500 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("a seek the player confirmed was forced full: %q", r.logs)
	}
}

func TestEngineNewCommandReplacesSeekRule(t *testing.T) {
	r := newRig(t)
	r.player.state.Playing = false // a playing state drifts on its own after a few seconds
	r.answeredOnce()
	r.see(win1, seekCmd(1))
	r.advance(500 * time.Millisecond)
	r.player.doErr = fmt.Errorf("app refused")
	r.see(win1, commandPx(2, protocol.Command{ID: protocol.CmdPlay}))
	r.player.doErr = nil
	r.advance(100 * time.Millisecond)
	r.see(win1, requestPx(2)) // the refusal already forgot: full
	if r.logged("slot=2 kind=full") != 1 {
		t.Fatalf("refused command did not force full: %q", r.logs)
	}
	r.advance(3 * time.Second) // the old seek rule must be gone
	r.see(win1, requestPx(3))
	if r.logged("slot=3 kind=nochange") != 1 {
		t.Fatalf("the replaced seek rule still fired: %q", r.logs)
	}
}

func TestEngineSeekRuleClearedByNonceChange(t *testing.T) {
	r := newRig(t)
	r.player.state.Playing = false // a playing state drifts on its own after a few seconds
	r.answeredOnce()
	r.see(win1, seekCmd(1))
	r.advance(100 * time.Millisecond)
	r.see(win1, helloPx(nonceB, 0))
	r.advance(3 * time.Second)
	r.see(win1, requestPx(1))
	// the new nonce has a new sender, so this is full anyway; the next must not be
	r.advance(3 * time.Second)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("a seek rule survived a nonce change: %q", r.logs)
	}
}

func TestEngineLateAnswerIsForgotten(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.cap.onCap = func() { r.advance(450 * time.Millisecond); r.cap.onCap = nil }
	r.see(win1, requestPx(1))
	if r.logged("slot=1 kind=full ms=450") != 1 {
		t.Fatalf("precondition: a 450 ms answer: %q", r.logs)
	}
	if r.logged("late") != 1 {
		t.Fatalf("the late answer was not logged: %q", r.logs)
	}
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=full") != 1 {
		t.Fatalf("the answer after a late one must be full: %q", r.logs)
	}
	r.see(win1, requestPx(3))
	if r.logged("slot=3 kind=nochange") != 1 {
		t.Fatalf("and the one after that no change: %q", r.logs)
	}
}

func TestEngineTimelyAnswerIsNotForgotten(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.cap.onCap = func() { r.advance(100 * time.Millisecond); r.cap.onCap = nil }
	r.see(win1, requestPx(1))
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=nochange") != 1 || r.logged("late") != 0 {
		t.Fatalf("a 100 ms answer was treated as late: %q", r.logs)
	}
}

// The addon shows a command frame and leaves it there when its player is
// hidden: the capture keeps seeing it.
func TestEngineHeldCommandFrameRunsOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	c := protocol.Command{ID: protocol.CmdNext}
	for range 700 { // 35 s at 20 Hz
		r.see(win1, commandPx(7, c))
		r.advance(CaptureInterval)
	}
	if len(r.player.cmds) != 1 {
		t.Fatalf("Do ran %d times for one held frame", len(r.player.cmds))
	}
}

// The addon's real cadence for an unconfirmed command: shown for 1 s, 1 s of
// something else, six showings.
func TestEngineSixShowingsRunOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	c := protocol.Command{ID: protocol.CmdNext}
	idle := make([]color.RGBA, link.StripCells)
	for range 6 {
		for range 20 {
			r.see(win1, commandPx(7, c))
			r.advance(CaptureInterval)
		}
		for range 20 {
			r.see(win1, idle)
			r.advance(CaptureInterval)
		}
	}
	if len(r.player.cmds) != 1 {
		t.Fatalf("Do ran %d times over six showings", len(r.player.cmds))
	}
}

func TestEngineSameNonceHelloKeepsState(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, requestPx(1))
	r.see(win1, requestPx(2))
	sender := r.e.sender
	r.clear(1)
	r.clear(2)
	r.advance(time.Second)
	r.see(win1, helloPx(nonceA, 0))
	if r.e.sender != sender {
		t.Fatal("a same-nonce hello replaced the sender")
	}
	r.see(win1, requestPx(2))
	r.see(win1, requestPx(1))
	if r.written(1) || r.written(2) {
		t.Fatal("a same-nonce hello made the engine answer old slots again")
	}
	r.see(win1, requestPx(3))
	if r.logged("slot=3 kind=nochange") != 1 {
		t.Fatalf("sender state lost across the hello: %q", r.logs)
	}
}

func TestEngineLinkLostThenSameNonceHelloThenNextSlotAnswered(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, requestPx(1))
	idle := make([]color.RGBA, link.StripCells)
	for range 500 { // 25 s of an idle strip: the player was hidden
		r.advance(CaptureInterval)
		r.see(win1, idle)
	}
	if r.e.Status().Phase != Listening {
		t.Fatalf("phase %v, want unlinked", r.e.Status().Phase)
	}
	r.see(win1, requestPx(2))
	if r.written(2) {
		t.Fatal("a request from an unlinked window was answered")
	}
	r.see(win1, helloPx(nonceA, 0))
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=") != 1 {
		t.Fatalf("slot N+1 not answered after the re-hello: %q", r.logs)
	}
	if r.logged("slot=1 kind=") != 1 {
		t.Fatalf("slot 1 answered again: %q", r.logs)
	}
}

func TestEngineLogsSlowDo(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.player.onDo = func() { r.advance(400 * time.Millisecond) }
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdPause}))
	if r.logged("took 400ms") != 1 {
		t.Fatalf("logs: %q", r.logs)
	}
}

func TestEngineCommandABA(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	a := protocol.Command{ID: protocol.CmdNext}
	b := protocol.Command{ID: protocol.CmdPrev}
	for _, px := range [][]color.RGBA{commandPx(1, a), commandPx(2, b), commandPx(1, a)} {
		r.see(win1, px)
	}
	if len(r.player.cmds) != 2 || r.player.cmds[0] != a || r.player.cmds[1] != b {
		t.Fatalf("commands: %+v", r.player.cmds)
	}
}

func TestEngineCommandSeqWrap(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	for range 4 {
		r.see(win1, commandPx(255, protocol.Command{ID: protocol.CmdNext}))
	}
	for range 4 {
		r.see(win1, commandPx(0, protocol.Command{ID: protocol.CmdPrev}))
	}
	if len(r.player.cmds) != 2 {
		t.Fatalf("commands: %+v", r.player.cmds)
	}
}

func TestEngineIgnoresChangeTickBufferedBeforeCommand(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	// a position update lands after the tick's own drain, just before Do
	r.cap.onCap = func() { r.player.tick(); r.cap.onCap = nil }
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(1))
	if r.written(1) {
		t.Fatal("a stale Changes tick released the hold")
	}
	r.player.tick()
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatal("a tick after the command did not release the hold")
	}
}

func TestEngineLogThrottleMapStaysBounded(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	for i := range 500 {
		r.cap.errs[win1] = fmt.Errorf("distinct failure %d", i)
		r.advance(time.Second)
		r.e.Tick()
	}
	if n := len(r.e.logAt); n > 15 {
		t.Fatalf("throttle map holds %d entries", n)
	}
}

// A held answer carries the position as of when the request was first seen:
// the addon dates it by when it showed the request.
func TestHeldAnswerCarriesThePositionAsOfTheRequest(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	r.advance(10 * time.Millisecond)
	r.see(win1, requestPx(1)) // first seen here; held for the command to settle
	r.advance(CommandSettle)
	r.see(win1, requestPx(1))
	if !r.written(1) {
		t.Fatal("not answered after the settle time")
	}
	want := r.player.state
	want.PositionMs -= uint32(CommandSettle.Milliseconds())
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, want)) {
		t.Fatal("the held answer does not carry the position as of the request")
	}
}

func TestAsOf(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	playing := protocol.State{Playing: true, PositionMs: 5000}
	if got := asOf(playing, now, now.Add(-300*time.Millisecond)).PositionMs; got != 4700 {
		t.Fatalf("playing: %d", got)
	}
	if got := asOf(playing, now, now.Add(-9*time.Second)).PositionMs; got != 0 {
		t.Fatalf("clamped: %d", got)
	}
	if got := asOf(playing, now, now).PositionMs; got != 5000 {
		t.Fatalf("same instant: %d", got)
	}
	if got := asOf(playing, now, now.Add(time.Second)).PositionMs; got != 5000 {
		t.Fatalf("then after now: %d", got)
	}
	paused := protocol.State{PositionMs: 5000}
	if got := asOf(paused, now, now.Add(-300*time.Millisecond)).PositionMs; got != 5000 {
		t.Fatalf("paused: %d", got)
	}
}

// ---- covers ----

func TestEngineStateNamesTheCoverSlot(t *testing.T) {
	r := newRig(t)
	r.covers.slot = 4
	r.player.cover, r.player.coverGen = []byte("jpeg"), 1
	r.link(nonceA)
	r.see(win1, requestPx(1))
	want := r.player.state
	want.ArtSlot = 4
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, want)) {
		t.Fatal("the first state does not name slot 4")
	}
	if string(r.covers.lastCover) != "jpeg" || r.covers.lastGen != 1 {
		t.Fatalf("store asked about %q gen %d", r.covers.lastCover, r.covers.lastGen)
	}

	// Nothing changed: no payload.
	r.advance(time.Second)
	r.see(win1, requestPx(2))
	if !bytes.Equal(r.slotBytes(2), noChangeFont(2, nonceA)) {
		t.Fatal("an unchanged cover sent a full state")
	}

	// The picture arrives after the title: same track, new slot, full state.
	r.covers.slot = 5
	r.player.coverGen = 2
	r.advance(time.Second)
	r.see(win1, requestPx(3))
	want = asOf(r.player.state, r.now, r.now)
	want.ArtSlot = 5
	if !bytes.Equal(r.slotBytes(3), fullFont(3, nonceA, 1, want)) {
		t.Fatal("a new cover did not send a full state naming slot 5")
	}

	// The app stops publishing a cover.
	r.player.cover, r.player.coverGen = nil, 3
	r.advance(time.Second)
	r.see(win1, requestPx(4))
	want.ArtSlot = 0
	if !bytes.Equal(r.slotBytes(4), fullFont(4, nonceA, 2, want)) {
		t.Fatal("losing the cover did not send a full state with slot 0")
	}
}

func TestEngineCoverIsPreparedBeforeTheRequest(t *testing.T) {
	r := newRig(t)
	r.player.cover, r.player.coverGen = []byte("jpeg"), 1
	r.link(nonceA)
	if r.covers.slotCalls == 0 {
		t.Fatal("the cover was not looked at until a request arrived")
	}
}

func TestEngineNoSessionSendsNoSlot(t *testing.T) {
	r := newRig(t)
	r.covers.slot = 4
	r.player.state = protocol.State{}
	r.player.cover, r.player.coverGen = []byte("stale"), 1
	r.link(nonceA)
	r.see(win1, requestPx(1))
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, protocol.State{})) {
		t.Fatal("a slot was named with no media session")
	}
}

func TestEngineHelloReachesTheCoverStore(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, helloPx(nonceB, 0))
	if len(r.covers.hellos) < 2 || r.covers.hellos[0] != nonceA || r.covers.hellos[len(r.covers.hellos)-1] != nonceB {
		t.Fatalf("hellos %x", r.covers.hellos)
	}
}

func TestEngineCoverStoreCanAskForAReload(t *testing.T) {
	r := newRig(t)
	r.covers.reload = true
	r.link(nonceA)
	if !r.e.Status().ReloadNeeded {
		t.Fatal("ReloadNeeded not reported for the cover files")
	}
	r.covers.reload = false
	r.see(win1, helloPx(nonceB, 0))
	if r.e.Status().ReloadNeeded {
		t.Fatal("ReloadNeeded stuck")
	}
}

func TestEngineCoverPoolFailureKeepsTheLink(t *testing.T) {
	r := newRig(t)
	r.covers.poolErr = errors.New("disk full")
	r.covers.slot = 4
	r.player.cover, r.player.coverGen = []byte("jpeg"), 1
	r.link(nonceA)
	r.see(win1, requestPx(1))
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, r.player.state)) {
		t.Fatal("not answered with slot 0")
	}
	if r.logged("cover files: disk full") != 1 {
		t.Fatalf("logs %q", r.logs)
	}
}

func TestEngineCoverWriteErrorsAreLoggedSparingly(t *testing.T) {
	r := newRig(t)
	r.player.cover, r.player.coverGen = []byte("jpeg"), 1
	r.link(nonceA)
	for range 40 {
		r.covers.err = errors.New("access denied")
		r.advance(50 * time.Millisecond)
		r.see(win1, requestPx(1))
	}
	if n := r.logged("cover: access denied"); n != 1 {
		t.Fatalf("logged %d times in 2 s", n)
	}
}

func TestEngineDefaultCoverStoreIsTheArtFolderBesideTheLink(t *testing.T) {
	r := newRigFresh(t)
	r.link(nonceA)
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.dir), "art", "a255.tga")); err != nil {
		t.Fatal(err)
	}
	if !r.e.Status().ReloadNeeded || r.logged("cover files") != 1 {
		t.Fatalf("status %+v logs %q", r.e.Status(), r.logs)
	}
}

// The companion ran first and made every file; the game then loaded with them
// in place and says so by reporting the session token. No reload is needed.
func TestEngineNewFilesSeenByALaterGameLoadNeedNoReload(t *testing.T) {
	r := newRigFresh(t)
	r.see(win1, make([]color.RGBA, link.StripCells)) // the files are made
	r.see(win1, helloPx(nonceA, r.token()))
	if r.e.Status().Phase != Linked || r.e.Status().ReloadNeeded {
		t.Fatalf("status %+v", r.e.Status())
	}
}

// With link files from an earlier run, the session token says nothing about
// cover files made now: the store is left to work it out from the nonces.
func TestEngineTokenIsNoProofForCoverFilesMadeLater(t *testing.T) {
	r := newRig(t)
	r.see(win1, helloPx(nonceA, 0x5151))
	if len(r.covers.sawPool) == 0 || r.covers.sawPool[0] {
		t.Fatalf("sawPool %v", r.covers.sawPool)
	}
}

func TestEngineCloseReleasesThePlayer(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.e.Close()
	r.e.Close() // twice is harmless
	if r.player.closed != 1 {
		t.Fatalf("player closed %d times", r.player.closed)
	}
}

func TestPhaseStringOutOfRange(t *testing.T) {
	if got := Phase(99).String(); got != "Phase(99)" {
		t.Fatalf("got %q", got)
	}
	if Linked.String() != "Linked" {
		t.Fatal("Linked")
	}
}

// ---- queue ----

func queueRequestPx(slot uint32) []color.RGBA {
	return stripPx(protocol.MsgQueueRequest, 1, u32(slot))
}

func longQueue(n int) []protocol.QueueTrack {
	q := make([]protocol.QueueTrack, n)
	for i := range q {
		q[i] = protocol.QueueTrack{Title: strings.Repeat("T", 40), Artist: strings.Repeat("A", 30), DurationMs: uint32(180000 + i)}
	}
	return q
}

// queueFonts is what the slot files of a queue answer must hold.
func queueFonts(slot, nonce uint32, seq byte, rev uint8, tracks []protocol.QueueTrack) [][]byte {
	frames := protocol.Encode(protocol.MsgQueue, seq, protocol.EncodeQueue(rev, tracks))
	out := make([][]byte, len(frames))
	for k, f := range frames {
		out[k] = link.BuildFont(protocol.SlotBody(protocol.SlotKindFrame, uint16(slot+uint32(k)), nonce, f))
	}
	return out
}

// block makes slot unwritable until unblock.
func (r *rig) block(n uint32) {
	p := filepath.Join(r.dir, link.SlotName(n))
	if err := os.Remove(p); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) unblock(n uint32) {
	p := filepath.Join(r.dir, link.SlotName(n))
	if err := os.Remove(p); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func TestEngineAnswersQueueRequest(t *testing.T) {
	r := newRig(t)
	r.player.queue, r.player.queueRev = longQueue(2), 3
	r.link(nonceA)
	r.see(win1, queueRequestPx(1))
	if !bytes.Equal(r.slotBytes(1), queueFonts(1, nonceA, 0, 3, r.player.queue)[0]) {
		t.Fatal("slot 1 does not hold the encoded queue")
	}
	if r.logged("slot=1 kind=queue") != 1 {
		t.Fatalf("log: %q", r.logs)
	}
}

func TestEngineQueueAnswerSpansSlotsAndAdvancesHighest(t *testing.T) {
	r := newRig(t)
	r.player.queue, r.player.queueRev = longQueue(10), 4
	r.link(nonceA)
	want := queueFonts(2, nonceA, 0, 4, r.player.queue)
	if len(want) < 3 {
		t.Fatalf("test queue fits in %d chunks", len(want))
	}
	r.see(win1, queueRequestPx(2))
	for k, w := range want {
		if !bytes.Equal(r.slotBytes(2+uint32(k)), w) {
			t.Fatalf("chunk %d is not in slot %d", k, 2+k)
		}
	}
	last := 2 + uint32(len(want)) - 1
	if r.e.highest != last {
		t.Fatalf("highest %d, want %d", r.e.highest, last)
	}
	// A request for a slot inside the span must not overwrite a chunk.
	r.see(win1, requestPx(3))
	if !bytes.Equal(r.slotBytes(3), want[1]) || r.logged("slot=3") != 0 {
		t.Fatalf("a slot inside the queue answer was reused: %q", r.logs)
	}
	r.see(win1, requestPx(last+1))
	if r.logged("kind=full") != 1 {
		t.Fatalf("the slot after the span was not answered: %q", r.logs)
	}
}

func TestEngineStateCarriesQueueRevAndRevChangeForcesFull(t *testing.T) {
	r := newRig(t)
	r.player.queueRev = 2
	r.link(nonceA)
	r.see(win1, requestPx(1))
	want := r.player.state
	want.QueueRev = 2
	if !bytes.Equal(r.slotBytes(1), fullFont(1, nonceA, 0, want)) {
		t.Fatal("the first state does not carry the queue revision")
	}
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(2))
	if r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("an unchanged revision was resent: %q", r.logs)
	}
	r.player.queueRev = 3
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(3))
	want.QueueRev = 3
	if r.logged("slot=3 kind=full") != 1 || !bytes.Equal(r.slotBytes(3), fullFont(3, nonceA, 1, want)) {
		t.Fatalf("a new revision was not sent in full: %q", r.logs)
	}
}

func TestEngineQueueAnswerLeavesSenderMemory(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	r.player.queue, r.player.queueRev = longQueue(1), 0
	r.see(win1, queueRequestPx(2))
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(3))
	if r.logged("slot=3 kind=nochange") != 1 {
		t.Fatalf("a queue answer disturbed the state sender: %q", r.logs)
	}
}

func TestEngineNoQueueSourceAnswersEmpty(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, queueRequestPx(1))
	if !bytes.Equal(r.slotBytes(1), queueFonts(1, nonceA, 0, 0, nil)[0]) {
		t.Fatal("expected rev 0, count 0")
	}
}

func TestEngineQueueRequestIgnoresSlotAlreadyUsed(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, queueRequestPx(1))
	r.clear(1)
	r.see(win1, queueRequestPx(1))
	if r.written(1) {
		t.Fatal("an answered slot was answered again")
	}
}

func TestEngineRequestKindsReplaceEachOtherBySlot(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.block(2)
	r.see(win1, requestPx(2)) // pending state request that cannot be written
	r.see(win1, queueRequestPx(3))
	if r.logged("slot=3 kind=queue") != 1 {
		t.Fatalf("the queue request did not replace the state request: %q", r.logs)
	}
	r.unblock(2)
	r.advance(AnswerRetry)
	r.see(win1, make([]color.RGBA, link.StripCells))
	if r.written(2) {
		t.Fatal("the replaced state request was still answered")
	}
	r.block(4)
	r.see(win1, queueRequestPx(4)) // pending queue request that cannot be written
	r.see(win1, requestPx(5))
	if r.logged("slot=5 kind=full") != 1 {
		t.Fatalf("the state request did not replace the queue request: %q", r.logs)
	}
}

func TestEngineQueueAnswerRetriesAfterFailedWrite(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.block(1)
	r.see(win1, queueRequestPx(1))
	if r.logged("failed") != 1 {
		t.Fatalf("log: %q", r.logs)
	}
	r.unblock(1)
	r.see(win1, queueRequestPx(1))
	if r.written(1) {
		t.Fatal("retried before AnswerRetry elapsed")
	}
	r.advance(AnswerRetry)
	r.see(win1, queueRequestPx(1))
	if !r.written(1) || r.logged("slot=1 kind=queue") != 1 {
		t.Fatalf("not answered after the write recovered: %q", r.logs)
	}
}

func TestEngineQueueAnswerDoesNotWaitForCommand(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, commandPx(1, protocol.Command{ID: protocol.CmdNext}))
	r.see(win1, queueRequestPx(1))
	if !r.written(1) {
		t.Fatal("a queue answer waited for the command to settle")
	}
}

func TestEngineLikeReachesPlayerAndSettlesLikeShuffle(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	like := protocol.Command{ID: protocol.CmdLike, Arg: 1}
	r.see(win1, commandPx(1, like))
	if len(r.player.cmds) != 1 || r.player.cmds[0] != like {
		t.Fatalf("player got %v", r.player.cmds)
	}
	r.see(win1, requestPx(1))
	if r.written(1) {
		t.Fatal("answered before the command settled")
	}
	r.player.tick()
	r.see(win1, make([]color.RGBA, link.StripCells))
	if !r.written(1) {
		t.Fatal("not answered once the player reported")
	}
}

func listRequestPx(slot uint32, req protocol.ListRequest) []color.RGBA {
	kind := req.Kind
	if req.NoHold {
		kind |= protocol.ListNoHold
	}
	p := append(u32(slot), kind, req.Rev, byte(req.Item>>8), byte(req.Item), byte(req.Offset>>8), byte(req.Offset))
	return stripPx(protocol.MsgListRequest, 1, p)
}

// listFonts is what the slot files of a list answer must hold.
func listFonts(slot, nonce uint32, seq byte, l protocol.List) [][]byte {
	frames := protocol.Encode(protocol.MsgList, seq, protocol.EncodeList(l))
	out := make([][]byte, len(frames))
	for k, f := range frames {
		out[k] = link.BuildFont(protocol.SlotBody(protocol.SlotKindFrame, uint16(slot+uint32(k)), nonce, f))
	}
	return out
}

func TestEngineAnswersListRequestAtOnce(t *testing.T) {
	r := newRig(t)
	var tracks []protocol.QueueTrack
	for range 10 {
		tracks = append(tracks, protocol.QueueTrack{Title: strings.Repeat("T", 40), Artist: strings.Repeat("A", 30), DurationMs: 1000})
	}
	r.player.list = protocol.List{Kind: protocol.ListTracks, Status: protocol.ListOK, Rev: 4, Total: 596, Tracks: tracks}
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 4, Item: 2, Offset: 20}
	r.see(win1, listRequestPx(1, req))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListTracks, Status: protocol.ListOK, Rev: 4, Item: 2, Offset: 20, Total: 596, Tracks: tracks})
	if len(want) < 2 {
		t.Fatalf("test list fits in %d chunks", len(want))
	}
	for k, w := range want {
		if !bytes.Equal(r.slotBytes(1+uint32(k)), w) {
			t.Fatalf("chunk %d is not in slot %d", k, 1+k)
		}
	}
	if len(r.player.listReqs) != 1 || r.player.listReqs[0] != req {
		t.Fatalf("player asked %+v", r.player.listReqs)
	}
	if last := uint32(len(want)); r.e.highest != last || r.e.pending != nil {
		t.Fatalf("highest %d pending %v, want %d and none", r.e.highest, r.e.pending, last)
	}
	if r.logged("slot=1 kind=list") != 1 {
		t.Fatalf("log: %q", r.logs)
	}
	// A slot inside the answer is not reused; the one after it is answered.
	r.see(win1, requestPx(2))
	if !bytes.Equal(r.slotBytes(2), want[1]) {
		t.Fatal("a slot inside the list answer was reused")
	}
	r.see(win1, requestPx(uint32(len(want))+1))
	if r.logged("kind=full") != 1 {
		t.Fatalf("the slot after the span was not answered: %q", r.logs)
	}
}

func TestEngineListAnswerLeavesSenderMemoryAndIgnoresUsedSlot(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	req := protocol.ListRequest{Kind: protocol.ListIndex}
	r.see(win1, listRequestPx(2, req))
	r.advance(50 * time.Millisecond)
	r.see(win1, requestPx(3))
	if r.logged("slot=3 kind=nochange") != 1 {
		t.Fatalf("a list answer disturbed the state sender: %q", r.logs)
	}
	r.clear(2)
	r.see(win1, listRequestPx(2, req))
	if r.written(2) {
		t.Fatal("an answered slot was answered again")
	}
}

func TestEngineNoPlayerAnswersListNone(t *testing.T) {
	r := newRig(t)
	r.e.d.Player = nil
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListIndex, Rev: 3, Offset: 5}
	r.see(win1, listRequestPx(1, req))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListIndex, Status: protocol.ListNone, Offset: 5})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("expected a none answer echoing the request")
	}
}

func TestEngineAnswersACoversRequestWithPoolFiles(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"one": 7, "two": 9}
	r.player.covers = protocol.CoverAnswer{Status: protocol.ListOK, Rev: 4, Pending: 3,
		Covers: [][]byte{[]byte("one"), nil, []byte("two"), []byte("unplaceable")}}
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListCovers, Rev: 4, Offset: 40}
	r.see(win1, listRequestPx(1, req))
	// Covers are still being fetched: the answer is held for them, then sent.
	if r.written(1) {
		t.Fatal("answered before the wait for pending covers was over")
	}
	r.advance(ListWait)
	r.e.Tick()
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListCovers, Status: protocol.ListOK, Rev: 4,
		Offset: 40, Total: 3, Covers: []byte{7, 0, 9, 0}})
	if len(want) != 1 || !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the covers answer is not in slot 1")
	}
	if len(r.player.coverReq) == 0 || slices.ContainsFunc(r.player.coverReq, func(q protocol.ListRequest) bool { return q != req }) || len(r.player.listReqs) != 0 {
		t.Fatalf("player asked %+v (lists %+v)", r.player.coverReq, r.player.listReqs)
	}
	if r.logged("slot=1 kind=list") != 1 {
		t.Fatalf("log: %q", r.logs)
	}
	if r.e.highest != 1 || r.e.pending != nil {
		t.Fatalf("highest %d pending %v", r.e.highest, r.e.pending)
	}
}

func TestEngineCoversAreZeroWhenTheStoreIsOff(t *testing.T) {
	r := newRig(t)
	r.covers.poolErr = errors.New("disk full") // covers are off for this link
	r.player.covers = protocol.CoverAnswer{Status: protocol.ListOK, Rev: 4, Pending: 1,
		Covers: [][]byte{[]byte("one"), []byte("two")}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListCovers, Rev: 4}))
	r.advance(ListWait)
	r.e.Tick()
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListCovers, Status: protocol.ListOK, Rev: 4,
		Total: 1, Covers: []byte{0, 0}})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("expected two zero bytes with the pending count")
	}
	if len(r.covers.placed) != 0 {
		t.Fatal("a cover was placed with covers off")
	}
}

func TestEngineCoversStale(t *testing.T) {
	r := newRig(t)
	r.player.covers = protocol.CoverAnswer{Status: protocol.ListStale, Rev: 5}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListCovers, Rev: 4, Offset: 2}))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListCovers, Status: protocol.ListStale, Rev: 5, Offset: 2})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("expected a stale answer with no rows")
	}
}

func TestEngineCoversWithoutAPlayerAnswerNone(t *testing.T) {
	r := newRig(t)
	r.e.d.Player = nil
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListCovers, Rev: 4, Offset: 2}))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListCovers, Status: protocol.ListNone, Offset: 2})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("expected a none answer without a player")
	}
}

func TestEngineAnswersASearchCoversRequestWithPoolFilesAndItsOwnKind(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"one": 7}
	r.player.covers = protocol.CoverAnswer{Status: protocol.ListOK, Rev: 4, Pending: 1, Covers: [][]byte{[]byte("one"), nil}}
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: 4}
	r.see(win1, listRequestPx(1, req))
	r.advance(ListWait)
	r.e.Tick()
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListSearchCovers, Status: protocol.ListOK, Rev: 4,
		Total: 1, Covers: []byte{7, 0}})
	if len(want) != 1 || !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the search covers answer is not in slot 1")
	}
	if len(r.player.coverReq) == 0 || slices.ContainsFunc(r.player.coverReq, func(q protocol.ListRequest) bool { return q != req }) || len(r.player.listReqs) != 0 {
		t.Fatalf("player asked %+v (lists %+v)", r.player.coverReq, r.player.listReqs)
	}
}

func TestEngineSearchRowsCarryArt(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 5}
	rows := []protocol.IndexRow{{Kind: protocol.RowSong, Name: "A", Sub: "B", Count: 60}, {Kind: protocol.RowArtist, Name: "C"}}
	r.player.list = protocol.List{Kind: protocol.ListSearch, Status: protocol.ListOK, Rev: 4, Total: 2, Index: rows,
		IndexCovers: [][]byte{[]byte("sheet"), nil}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListSearch, Rev: 4}))
	withArt := append([]protocol.IndexRow(nil), rows...)
	withArt[0].Art = 5
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListSearch, Status: protocol.ListOK, Rev: 4, Total: 2, Index: withArt})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the search rows do not carry their art")
	}
}

func TestEngineSearchRowsWaitBrieflyForCoversAskedWithThem(t *testing.T) {
	r := newRig(t)
	r.covers.placeMap = map[string]byte{"sheet": 5}
	rows := []protocol.IndexRow{{Kind: protocol.RowSong, Name: "A", Sub: "B", Count: 60}}
	r.player.list = protocol.List{Kind: protocol.ListSearch, Status: protocol.ListOK, Rev: 4, Total: 1, Index: rows,
		IndexCovers: [][]byte{nil}, CoversPending: 1}
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListSearch, Rev: 4, Item: protocol.SearchWithCovers}
	r.see(win1, listRequestPx(1, req))
	if r.written(1) || r.e.pending == nil {
		t.Fatal("answered while the covers asked with the rows were still coming")
	}
	// The covers arrive within the wait: the rows go out with them.
	r.advance(100 * time.Millisecond)
	r.player.list.IndexCovers, r.player.list.CoversPending = [][]byte{[]byte("sheet")}, 0
	r.e.Tick()
	withArt := []protocol.IndexRow{rows[0]}
	withArt[0].Art = 5
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListSearch, Status: protocol.ListOK, Rev: 4,
		Item: protocol.SearchWithCovers, Total: 1, Index: withArt})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the rows did not go out with the covers that arrived in time")
	}
	// Covers that do not arrive do not hold the rows past the wait.
	r.player.list.IndexCovers, r.player.list.CoversPending = [][]byte{nil}, 1
	r.advance(time.Second)
	r.see(win1, listRequestPx(2, req))
	r.advance(ListWait)
	r.e.Tick()
	if !r.written(2) {
		t.Fatal("the rows were held past the wait")
	}
}

func TestEngineSearchSongsWaitBrieflyWhileLoading(t *testing.T) {
	r := newRig(t)
	r.player.list = protocol.List{Kind: protocol.ListSearchTracks, Status: protocol.ListLoading, Rev: 4}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListSearchTracks, Rev: 4, Item: 1}))
	if r.written(1) || r.e.pending == nil {
		t.Fatal("answered loading at once")
	}
}

func TestEngineLyricsWaitBrieflyWhileLoadingAndThenSendTheLines(t *testing.T) {
	r := newRig(t)
	r.player.list = protocol.List{Kind: protocol.ListLyrics, Status: protocol.ListLoading, Rev: 4}
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListLyrics, Rev: 4}
	r.see(win1, listRequestPx(1, req))
	if r.written(1) || r.e.pending == nil {
		t.Fatal("answered loading at once")
	}
	r.advance(100 * time.Millisecond)
	ans := protocol.List{Kind: protocol.ListLyrics, Status: protocol.ListOK, Rev: 4, Total: 2,
		Lines: []protocol.LyricLine{{TimeMs: 1500, Text: "Hello"}, {TimeMs: 3000, Text: "Zażółć ♪"}}}
	r.player.list = ans
	r.e.Tick()
	want := listFonts(1, nonceA, 0, ans)
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the lines that arrived in time were not sent")
	}
}

func maxIndexRows(n int) ([]protocol.IndexRow, [][]byte) {
	var rows []protocol.IndexRow
	var covers [][]byte
	for i := range n {
		rows = append(rows, protocol.IndexRow{Kind: protocol.RowAlbum, Name: strings.Repeat("Ż", 40), Sub: strings.Repeat("Ż", 24), Count: 0xFFFF})
		covers = append(covers, nil)
		if i%2 == 0 {
			covers[i] = []byte{byte(i)}
		}
	}
	return rows, covers
}

func TestEngineIndexAnswerCarriesArtAcrossManyChunks(t *testing.T) {
	r := newRig(t)
	rows, covers := maxIndexRows(protocol.MaxListRows)
	r.covers.placeMap = map[string]byte{}
	for i := 0; i < len(covers); i += 2 {
		r.covers.placeMap[string(covers[i])] = byte(i + 1)
	}
	r.player.list = protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 300, Index: rows, IndexCovers: covers}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListIndex, Rev: 4}))
	want := append([]protocol.IndexRow(nil), rows...)
	for i := range want {
		if i%2 == 0 {
			want[i].Art = byte(i + 1)
		}
	}
	exp := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 300, Index: want})
	if len(exp) < 10 {
		t.Fatalf("a full index answer is %d chunks", len(exp))
	}
	for k, w := range exp {
		if !bytes.Equal(r.slotBytes(1+uint32(k)), w) {
			t.Fatalf("chunk %d is not in slot %d", k, 1+k)
		}
	}
	if r.e.highest != uint32(len(exp)) || r.e.pending != nil {
		t.Fatalf("highest %d pending %v, want %d", r.e.highest, r.e.pending, len(exp))
	}
	t.Logf("full index answer: %d slots", len(exp))
}

func TestEngineIndexArtIsZeroWithCoversOffOrNotPrepared(t *testing.T) {
	r := newRig(t)
	r.covers.poolErr = errors.New("disk full")
	rows, covers := maxIndexRows(4)
	r.player.list = protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 4, Index: rows, IndexCovers: covers}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListIndex, Rev: 4}))
	exp := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 4, Index: rows})
	for k, w := range exp {
		if !bytes.Equal(r.slotBytes(1+uint32(k)), w) {
			t.Fatalf("chunk %d differs", k)
		}
	}
	if len(r.covers.placed) != 0 {
		t.Fatal("a cover was placed with covers off")
	}
}

// Enabled, but the store cannot place the pictures (it answers 0): art stays 0.
func TestEngineIndexArtIsZeroWhenThePoolCannotPlaceTheCover(t *testing.T) {
	r := newRig(t)
	rows, covers := maxIndexRows(4)
	r.player.list = protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 4, Index: rows, IndexCovers: covers}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListIndex, Rev: 4}))
	exp := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListIndex, Status: protocol.ListOK, Rev: 4, Total: 4, Index: rows})
	if len(r.covers.placed) == 0 || !bytes.Equal(r.slotBytes(1), exp[0]) {
		t.Fatal("unplaceable covers must give art 0")
	}
}

func TestEngineTracksRequestWaitsBrieflyForALoadingPage(t *testing.T) {
	r := newRig(t)
	r.player.list = protocol.List{Kind: protocol.ListTracks, Status: protocol.ListLoading, Rev: 4}
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 4, Item: 1}
	r.see(win1, listRequestPx(1, req))
	if r.written(1) || r.e.pending == nil {
		t.Fatal("answered loading at once")
	}
	// The page arrives within the wait: it is the answer.
	r.advance(100 * time.Millisecond)
	r.player.list = protocol.List{Kind: protocol.ListTracks, Status: protocol.ListOK, Rev: 4, Total: 1,
		Tracks: []protocol.QueueTrack{{Title: "t", Artist: "a"}}}
	r.e.Tick()
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListTracks, Status: protocol.ListOK, Rev: 4, Item: 1, Total: 1,
		Tracks: r.player.list.Tracks})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the page that arrived in time was not sent")
	}
	// A page that does not arrive is answered loading once the wait is over.
	r.player.list = protocol.List{Kind: protocol.ListTracks, Status: protocol.ListLoading, Rev: 4}
	r.advance(time.Second)
	r.see(win1, listRequestPx(2, req))
	r.advance(HoldPage - 50*time.Millisecond)
	r.e.Tick()
	if r.written(2) {
		t.Fatal("answered before the wait was over")
	}
	r.advance(100 * time.Millisecond)
	r.e.Tick()
	loading := listFonts(2, nonceA, 1, protocol.List{Kind: protocol.ListTracks, Status: protocol.ListLoading, Rev: 4, Item: 1})
	if !bytes.Equal(r.slotBytes(2), loading[0]) {
		t.Fatal("expected a loading answer after the wait")
	}
}

func TestEngineTrackIDRequestWaitsBrieflyForALoadingPage(t *testing.T) {
	r := newRig(t)
	r.player.list = protocol.List{Kind: protocol.ListTrackID, Status: protocol.ListLoading, Rev: 4}
	r.link(nonceA)
	req := protocol.ListRequest{Kind: protocol.ListTrackID, Rev: 4, Item: 1, Offset: 7}
	r.see(win1, listRequestPx(1, req))
	if r.written(1) || r.e.pending == nil {
		t.Fatal("answered loading at once")
	}
	r.advance(100 * time.Millisecond)
	r.player.list = protocol.List{Kind: protocol.ListTrackID, Status: protocol.ListOK, Rev: 4, Total: 9, TrackID: "4uLU6hMCjMI75M1A2tKUQC"}
	r.e.Tick()
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListTrackID, Status: protocol.ListOK, Rev: 4, Item: 1, Offset: 7, Total: 9, TrackID: "4uLU6hMCjMI75M1A2tKUQC"})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the id that arrived in time was not sent")
	}
}

func TestEngineStaleQueueEditLoggedOnlyUnderTrace(t *testing.T) {
	r := newRig(t)
	r.answeredOnce()
	r.player.doErr = fmt.Errorf("%w: revision 3 is not the current one", media.ErrQueueChanged)
	r.e.d.Trace = nil
	edit := protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpRemove, QueueRev: 3}
	r.see(win1, commandPx(1, edit))
	r.advance(50 * time.Millisecond)
	if r.logged("queue changed") != 0 {
		t.Fatalf("refusal logged without trace: %q", r.logs)
	}
	r.e.d.Trace = r.e.d.Log
	r.see(win1, commandPx(2, edit))
	r.advance(50 * time.Millisecond)
	if r.logged("queue changed") != 1 {
		t.Fatalf("refusal not traced: %q", r.logs)
	}
}

// Listening at the capture rate for a while after a game window appears (or a
// link ends) keeps linking as quick as it was; after ListenFast with nothing
// on the strip it slows down, and a link or a lost link starts the time again.
func TestListeningSlowsDownAfterAWhile(t *testing.T) {
	r := newRig(t)
	r.e.Tick()
	if st := r.e.Status(); st.Phase != Listening || r.e.Interval() != CaptureInterval {
		t.Fatalf("a new window: %+v every %v", st, r.e.Interval())
	}
	r.advance(ListenFast - time.Millisecond)
	r.e.Tick()
	if r.e.Interval() != CaptureInterval {
		t.Fatalf("just before ListenFast: every %v", r.e.Interval())
	}
	r.advance(time.Millisecond)
	r.e.Tick()
	if r.e.Interval() != ListenInterval {
		t.Fatalf("after ListenFast: every %v", r.e.Interval())
	}
	r.see(win1, helloPx(nonceA, 0))
	if r.e.Status().Phase != Linked || r.e.Interval() != CaptureInterval {
		t.Fatalf("linked: %+v every %v", r.e.Status(), r.e.Interval())
	}
	// The link is lost: listening starts again at the fast rate.
	delete(r.cap.frames, win1)
	r.advance(LinkLost)
	r.e.Tick()
	if st := r.e.Status(); st.Phase != Listening || r.e.Interval() != CaptureInterval {
		t.Fatalf("after the link was lost: %+v every %v", st, r.e.Interval())
	}
	r.advance(ListenFast)
	r.e.Tick()
	if r.e.Interval() != ListenInterval {
		t.Fatalf("listening again for ListenFast: every %v", r.e.Interval())
	}
	// A game that went away and came back starts the time again.
	r.wins = nil
	r.e.Tick()
	r.wins = []wow.Window{{HWND: win1}}
	r.e.Tick()
	if r.e.Interval() != CaptureInterval {
		t.Fatalf("a new window again: every %v", r.e.Interval())
	}
}

// ---- the addon folder replaced under a running companion ----

// idle moves one idle interval on and ticks once with a strip that shows no
// message, so nothing links again by itself.
func (r *rig) idle() {
	r.advance(IdleInterval)
	r.see(win1, make([]color.RGBA, link.StripCells))
}

// token is the session token the engine's writer holds now: what a game that
// loads from here on reads and reports.
func (r *rig) token() uint32 { return r.e.w.Token() }

func (r *rig) sessionPath() string { return filepath.Join(r.dir, link.SessionFileName) }

func (r *rig) removeSession() {
	r.t.Helper()
	if err := os.Remove(r.sessionPath()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestEngineRecreatesTheSessionFileWhenTheFolderWasReplaced(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	if r.e.Status().ReloadNeeded {
		t.Fatal("reload needed before anything was replaced")
	}
	r.removeSession()
	r.idle()
	if !r.exists(r.sessionPath()) {
		t.Fatal("the session file was not made again")
	}
	st := r.e.Status()
	if !st.ReloadNeeded {
		t.Fatalf("status %+v: no reload hint", st)
	}
	if st.Phase != Listening {
		t.Fatalf("phase %v, want Listening: the link was not dropped", st.Phase)
	}
	if n := r.logged("addon folder was replaced"); n != 1 {
		t.Fatalf("logged %d times: %q", n, r.logs)
	}
	r.see(win1, helloPx(nonceB, r.token())) // after /reload: the addon read the new session file
	if r.e.Status().ReloadNeeded {
		t.Fatal("ReloadNeeded survived a hello with a token")
	}
	if n := r.logged("addon folder was replaced"); n != 1 {
		t.Fatalf("logged %d times after the hello", n)
	}
}

func TestEngineRecreatesTheWholePoolWhenTheLinkFolderWasRemoved(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	if err := os.RemoveAll(r.dir); err != nil {
		t.Fatal(err)
	}
	r.idle()
	for n := uint32(1); n <= testPool; n++ {
		if p := filepath.Join(r.dir, link.SlotName(n)); !r.exists(p) {
			t.Fatalf("slot file %d is missing", n)
		}
	}
	if !r.exists(r.sessionPath()) {
		t.Fatal("the session file is missing")
	}
	if !r.e.Status().ReloadNeeded {
		t.Fatalf("status %+v: no reload hint", r.e.Status())
	}
}

func TestEngineRecreatesTheCoverPoolWhenItsIndexIsGone(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	before := r.covers.ensures
	r.covers.gone = true
	r.idle()
	if got := r.covers.ensures; got != before+1 {
		t.Fatalf("cover pool ensured %d times, want %d", got, before+1)
	}
	if !r.e.Status().ReloadNeeded {
		t.Fatalf("status %+v: no reload hint", r.e.Status())
	}
	if n := r.logged("addon folder was replaced"); n != 1 {
		t.Fatalf("logged %d times", n)
	}
}

func TestEngineLooksOnlyOncePerIdleInterval(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.removeSession()
	for range 5 {
		r.advance(IdleInterval / 6)
		r.see(win1, make([]color.RGBA, link.StripCells))
		if r.exists(r.sessionPath()) {
			t.Fatal("repaired before the idle interval passed")
		}
	}
	r.advance(IdleInterval / 2)
	r.see(win1, make([]color.RGBA, link.StripCells))
	if !r.exists(r.sessionPath()) {
		t.Fatal("not repaired once the interval passed")
	}
}

func TestEngineTouchesNothingWhileTheGameIsClosed(t *testing.T) {
	r := newRig(t)
	r.see(win1, make([]color.RGBA, link.StripCells)) // set up once
	ensures := r.covers.ensures
	r.wins = nil
	r.e.Tick()
	r.removeSession()
	if err := os.RemoveAll(r.dir); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	lines := len(r.logs)
	r.mu.Unlock()
	for range 20 {
		r.advance(IdleInterval)
		r.e.Tick()
	}
	if r.exists(r.dir) {
		t.Fatal("the folder was made while no game window exists")
	}
	if r.covers.ensures != ensures {
		t.Fatal("the cover pool was touched while no game window exists")
	}
	r.mu.Lock()
	now := len(r.logs)
	r.mu.Unlock()
	if now != lines {
		t.Fatalf("new log lines while the game is closed: %q", r.logs[lines:])
	}
	r.wins = []wow.Window{{HWND: win1}}
	r.see(win1, make([]color.RGBA, link.StripCells))
	if !r.exists(r.sessionPath()) || !r.e.Status().ReloadNeeded {
		t.Fatalf("no repair once the window is back: %+v", r.e.Status())
	}
	if n := r.logged("addon folder was replaced"); n != 1 {
		t.Fatalf("logged %d times", n)
	}
}

func TestEngineRepairsWhileTheGameIsMinimisedAndWhileLinked(t *testing.T) {
	t.Run("minimised", func(t *testing.T) {
		r := newRig(t)
		r.see(win1, make([]color.RGBA, link.StripCells))
		r.wins = []wow.Window{{HWND: win1, Minimized: true}}
		r.removeSession()
		r.idle()
		if !r.exists(r.sessionPath()) || !r.e.Status().ReloadNeeded {
			t.Fatalf("not repaired while minimised: %+v", r.e.Status())
		}
	})
	t.Run("linked", func(t *testing.T) {
		r := newRig(t)
		r.link(nonceA)
		r.removeSession()
		r.idle()
		if !r.exists(r.sessionPath()) || !r.e.Status().ReloadNeeded {
			t.Fatalf("not repaired while linked: %+v", r.e.Status())
		}
	})
}

func TestEngineIntactFolderIsNeverRebuilt(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	ensures := r.covers.ensures
	for i := range 50 {
		r.advance(IdleInterval)
		r.see(win1, helloPx(nonceA, 0))
		if r.e.Status().Phase != Linked {
			t.Fatalf("interval %d: phase %v, the link was dropped", i, r.e.Status().Phase)
		}
	}
	if r.covers.ensures != ensures {
		t.Fatalf("the cover pool was rebuilt %d times", r.covers.ensures-ensures)
	}
	if r.logged("addon folder was replaced") != 0 || r.e.Status().ReloadNeeded {
		t.Fatalf("repair reported for an intact folder: %+v %q", r.e.Status(), r.logs)
	}
}

// The game that was running when the folder was replaced goes on showing its
// old hello, with the token it read long ago. It has not seen the new files, so
// only a hello that carries the token the writer holds now ends the hint.
func TestEngineRepairHintStaysUntilTheGameReportsTheCurrentToken(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	old := r.token()
	r.see(win1, helloPx(nonceA, old)) // the running game read this token
	r.removeSession()
	r.idle()
	if !r.e.Status().ReloadNeeded {
		t.Fatalf("status %+v: no reload hint", r.e.Status())
	}
	if r.token() == old {
		t.Fatal("the repair kept the old token")
	}
	r.see(win1, helloPx(nonceA, old)) // still the old load
	if !r.e.Status().ReloadNeeded {
		t.Fatal("the old game's hello cleared the reload hint")
	}
	if last := r.covers.sawPool[len(r.covers.sawPool)-1]; last {
		t.Fatal("the old game's hello told the cover store it saw the new pool")
	}
	r.see(win1, helloPx(nonceB, r.token())) // after /reload
	if r.e.Status().ReloadNeeded {
		t.Fatal("the reload hint stayed after the game reloaded")
	}
	if last := r.covers.sawPool[len(r.covers.sawPool)-1]; !last {
		t.Fatal("the cover store was not told the reloaded game saw the pool")
	}
}

// A repair that cannot write the folder logs its failure once and tries again
// no more often than the ordinary setup retry.
func TestEngineFailedRepairRetriesSlowlyAndLogsOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	attempts := 0
	r.e.d.NewWriter = func(d string) *link.Writer {
		attempts++
		// The parent of this folder does not exist, so EnsurePool refuses.
		return link.NewWriter(filepath.Join(d, "missing", "linkdata"), 0, link.WithPool(testPool))
	}
	r.removeSession()
	start := r.now
	for r.now.Sub(start) < 5*retryEvery {
		r.idle()
	}
	if want := 5 + 1; attempts > want {
		t.Fatalf("%d setup attempts in five retry intervals, want at most %d", attempts, want)
	}
	if attempts < 2 {
		t.Fatalf("%d setup attempts: the repair was never retried", attempts)
	}
	if n := r.logged("link files:"); n != 1 {
		t.Fatalf("the failure was logged %d times: %q", n, r.logs)
	}
	if n := r.logged("addon folder was replaced"); n != 1 {
		t.Fatalf("the repair was announced %d times", n)
	}
	if r.logged("reload needed") != 0 {
		t.Fatalf("a failed repair claimed it made files: %q", r.logs)
	}
}

// One repair is one line, not the first-start lines as well.
func TestEngineRepairLogsOneLine(t *testing.T) {
	r := newRigFresh(t)
	r.see(win1, make([]color.RGBA, link.StripCells))
	r.link(nonceA)
	r.mu.Lock()
	before := len(r.logs)
	r.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(filepath.Dir(r.dir), "art")); err != nil {
		t.Fatal(err)
	}
	r.removeSession()
	r.idle()
	if !r.e.Status().ReloadNeeded {
		t.Fatalf("status %+v: no reload hint", r.e.Status())
	}
	r.mu.Lock()
	added := append([]string(nil), r.logs[before:]...)
	r.mu.Unlock()
	if len(added) != 1 || !strings.Contains(added[0], "addon folder was replaced") {
		t.Fatalf("a repair logged %q, want one line", added)
	}
}

// The mark that a repair is under way ends with the attempt, whether or not
// the folder could be written: a later first setup, here another link folder,
// then logs its own first-start lines.
func TestEngineFailedRepairEndsTheRepairMark(t *testing.T) {
	r := newRigFresh(t)
	r.see(win1, make([]color.RGBA, link.StripCells))
	r.link(nonceA)
	r.see(win1, helloPx(nonceA, r.token())) // the game has read the current files: no hint
	if r.e.Status().ReloadNeeded {
		t.Fatalf("setup: hint before anything was replaced: %+v", r.e.Status())
	}
	good := r.e.d.NewWriter
	r.e.d.NewWriter = func(d string) *link.Writer {
		// The parent of this folder does not exist, so EnsurePool refuses.
		return link.NewWriter(filepath.Join(d, "missing", "linkdata"), 0, link.WithPool(testPool))
	}
	r.removeSession()
	r.idle()
	if n := r.logged("addon folder was replaced"); n != 1 {
		t.Fatalf("setup: the repair was announced %d times", n)
	}
	if r.e.repairing {
		t.Fatal("the repair mark outlived the failed attempt")
	}
	if st := r.e.Status(); st.ReloadNeeded {
		t.Fatalf("a repair that wrote nothing raised the reload hint: %+v", st)
	}
	if r.exists(r.sessionPath()) {
		t.Fatal("a failed repair left a session file")
	}
	// The game is set up somewhere else, which now works: a first setup says so.
	other := filepath.Join(t.TempDir(), "WoWify", "linkdata")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	r.e.d.NewWriter = good
	r.e.setup(r.now, other)
	if n := r.logged("reload needed: created"); n != 1 {
		t.Fatalf("the first setup elsewhere logged %d first-start lines: %q", n, r.logs)
	}
}

// Status counts the game's UI loads: the first link, a /reload and a game
// start each bring a new nonce. The same nonce again, after a link that was
// lost and found, is the same load.
func TestEngineStatusCountsGameLoads(t *testing.T) {
	r := newRig(t)
	if n := r.e.Status().Loads; n != 0 {
		t.Fatalf("loads = %d before any hello", n)
	}
	r.link(nonceA)
	if n := r.e.Status().Loads; n != 1 {
		t.Fatalf("loads = %d after the first link", n)
	}
	r.see(win1, helloPx(nonceA, 0))
	if n := r.e.Status().Loads; n != 1 {
		t.Fatalf("loads = %d after the same hello again", n)
	}
	// The link is lost and found again by the same load.
	r.advance(LinkLost)
	r.see(win1, make([]color.RGBA, link.StripCells))
	if r.e.Status().Phase == Linked {
		t.Fatal("setup: the link was not lost")
	}
	r.see(win1, helloPx(nonceA, 0))
	if st := r.e.Status(); st.Phase != Linked || st.Loads != 1 {
		t.Fatalf("after the link came back: %+v", st)
	}
	// A /reload: still linked, a new nonce.
	r.see(win1, helloPx(nonceB, 0))
	if st := r.e.Status(); st.Phase != Linked || st.Loads != 2 {
		t.Fatalf("after a reload: %+v", st)
	}
}
