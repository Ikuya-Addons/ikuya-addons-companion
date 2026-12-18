// linkcheck is the in-game test harness for the WoWify data link: a stand-in
// companion that plays three fake tracks through the real link.Writer.
//
// What it does NOT do is read the addon's strip. Screen capture belongs to the
// companion-shell plan, so the nonce and the first slot are passed by hand
// (-nonce, -slot, both printed by the addon) and requests cannot be seen, which
// means this harness cannot learn which slot the addon wants answered. So it
// does not answer requests at all: it runs on a FIXED CADENCE. Put in cadence
// mode with "/wowify linkcheck", the addon reads one slot every CadenceSeconds
// (2 s), counting up from the slot it printed. At cadence index j (1 from the
// moment the operator presses Enter, 2 s per index) the addon reads slot
// N + j - 1, where N is -slot. Every 500 ms the harness rewrites the slots
// N+j-1, N+j and N+j+1 with the FULL stub state, so the two counters need only
// agree to within a couple of ticks and no clock is compared.
// THIS IS A HARNESS CADENCE, NOT THE PRODUCTION SCHEME: a real companion reads
// each request from the strip and answers the slot it names. Handle() is that
// path, kept here so its dedupe, session and answering logic is tested now.
//
// On start it creates any missing slot files (EnsurePool), cleans leftovers and
// writes a fresh session token. If EnsurePool created files the game must
// /reload (or restart) before those slots exist for it.
//
// Console keys while it runs: Enter starts the cadence (first time only), p +
// Enter toggles pause, n + Enter skips to the next track, q + Enter quits.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// The harness cadence. Must match addon/WoWify/Link/Session.lua.
const (
	cadence = 2 * time.Second
	// rewrite is how often the three-slot window is refreshed.
	rewrite = 500 * time.Millisecond
	// window is how many consecutive slots are kept written ahead of the addon.
	window = 3
)

// Command ids the stub understands. Real ids belong to the control plan.
const (
	cmdPlayPause byte = 0x01
	cmdNext      byte = 0x02
	cmdPrev      byte = 0x03
)

type track struct {
	title, artist, album string
	duration             time.Duration
}

// The durations are short on purpose: a track change should be seen within a
// minute of starting the check.
var tracks = []track{
	{"Elwynn Morning", "The Stormwind Session Players", "Linkcheck Vol. 1", 40 * time.Second},
	{"Ironforge Drift", "Deep Anvil", "Linkcheck Vol. 1", 45 * time.Second},
	{"Darnassus at Dusk", "Moonwell Static", "Linkcheck Vol. 2", 50 * time.Second},
}

// stub is the fake player. Position only advances while playing, which is what
// makes the pause check meaningful: a paused stub reports a frozen position.
type stub struct {
	idx    int
	pos    time.Duration
	paused bool
	last   time.Time
}

func newStub(now time.Time) *stub { return &stub{last: now} }

// advance moves the clock to now, rolling to the next track at the end of one.
func (s *stub) advance(now time.Time) {
	dt := now.Sub(s.last)
	s.last = now
	if s.paused || dt <= 0 {
		return
	}
	s.pos += dt
	for s.pos >= tracks[s.idx].duration {
		s.pos -= tracks[s.idx].duration
		s.idx = (s.idx + 1) % len(tracks)
	}
}

func (s *stub) next() { s.idx, s.pos = (s.idx+1)%len(tracks), 0 }
func (s *stub) prev() { s.idx, s.pos = (s.idx+len(tracks)-1)%len(tracks), 0 }

func (s *stub) state() protocol.State {
	t := tracks[s.idx]
	return protocol.State{
		Playing: !s.paused, Title: t.title, Artist: t.artist, Album: t.album,
		DurationMs: uint32(t.duration / time.Millisecond), PositionMs: uint32(s.pos / time.Millisecond),
		Volume: 50, CanSeek: true, CanNext: true, CanPrev: true, Source: "linkcheck",
	}
}

type harness struct {
	mu        sync.Mutex
	dir       string
	keep      int
	nonce     uint32
	slotBase  uint32 // N: the slot the addon reads at cadence index 1
	w         *link.Writer
	sender    *link.Sender
	stub      *stub
	dedupe    link.Deduper
	commands  int // commands acted on (repeats excluded)
	answered  int // slot writes (cadence rewrites and answered requests)
	fulls     int // request answers that carried a full state
	noChange  int // request answers that were a no-change slot
	started   bool
	first     uint32    // cadence index at startAt
	startAt   time.Time // when index first began
	nextAt    time.Time // when the window is next rewritten
	onMessage func(string)
	onAnswer  func(slot uint32, full bool) // one verbose line per request answer
}

func newHarness(dir string, nonce, slotBase uint32, keep int, now time.Time) *harness {
	w := link.NewWriter(dir, nonce)
	return &harness{dir: dir, keep: keep, nonce: nonce, slotBase: slotBase, w: w, sender: link.NewSender(w),
		stub: newStub(now), onMessage: func(string) {}, onAnswer: func(uint32, bool) {}}
}

// answer answers slot: the full stub state, or a no-change slot when the
// addon's own extrapolation is still right. It then sweeps old messages.
func (h *harness) answer(slot uint32, now time.Time) error {
	full, err := h.sender.Answer(slot, h.stub.state(), now)
	if err != nil {
		return err
	}
	h.answered++
	if full {
		h.fulls++
	} else {
		h.noChange++
	}
	h.onAnswer(slot, full)
	return h.w.Sweep(h.keep)
}

// Start begins the cadence at index first (1 for a fresh session); the window
// is written on the next Tick.
func (h *harness) Start(now time.Time, first uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.started, h.first, h.startAt, h.nextAt = true, first, now, now
	h.stub.last = now
}

// index is the cadence index in force at now.
func (h *harness) index(now time.Time) uint32 {
	return h.first + uint32(now.Sub(h.startAt)/cadence)
}

// Tick advances the stub and, when due (every 500 ms), rewrites the window of
// slots the addon is about to read with the current full state. It is called
// several times a second.
func (h *harness) Tick(now time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.started {
		return nil
	}
	h.stub.advance(now)
	if now.Before(h.nextAt) {
		return nil
	}
	h.nextAt = now.Add(rewrite)
	// At index j the addon reads N + j - 1; keep it and the next two written.
	base := h.slotBase + h.index(now) - 1
	payload := protocol.EncodeState(h.stub.state())
	var first error
	for i := range uint32(window) {
		if base+i > protocol.PoolSize {
			break
		}
		if err := h.w.Send(base+i, protocol.MsgState, payload); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		h.answered++
	}
	if err := h.w.Sweep(h.keep); err != nil && first == nil {
		first = err
	}
	return first
}

// Handle processes one message read from the addon's strip.
func (h *harness) Handle(m link.StripMessage, now time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stub.advance(now)
	switch m.Type {
	case protocol.MsgHello:
		n, token, err := link.ParseHello(m.Payload)
		if err != nil {
			return err
		}
		if n != h.nonce {
			// The addon reloaded and drew a new nonce. Slots written under the old
			// one are harmless (the prefix names the nonce), so only the writer's
			// nonce and the dedupe state change; the session token carries over.
			h.nonce = n
			h.w.SetNonce(n)
			h.sender = link.NewSender(h.w)
			h.dedupe = link.Deduper{}
		}
		return h.w.OnHello(token)
	case protocol.MsgRequest:
		slot, _, err := link.ParseRequest(m.Payload)
		if err != nil {
			return err
		}
		return h.answer(slot, now)
	case protocol.MsgCommand:
		if len(m.Payload) < 1 {
			return fmt.Errorf("empty command")
		}
		if !h.dedupe.Accept(h.nonce, m.Seq, now) {
			return nil // a repeat of a command already acted on
		}
		h.commands++
		switch m.Payload[0] {
		case cmdPlayPause:
			h.stub.paused = !h.stub.paused
		case cmdNext:
			h.stub.next()
		case cmdPrev:
			h.stub.prev()
		}
	}
	return nil
}

func (h *harness) togglePause(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stub.advance(now)
	h.stub.paused = !h.stub.paused
	h.onMessage(fmt.Sprintf("paused=%v at %v", h.stub.paused, h.stub.pos.Round(time.Millisecond)))
}

func (h *harness) skip(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stub.advance(now)
	h.stub.next()
	h.onMessage("skipped to " + tracks[h.stub.idx].title)
}

func main() {
	nonceFlag := flag.String("nonce", "", "the 8 hex digit nonce the addon printed (required)")
	slotFlag := flag.Uint("slot", 0, "the first slot the addon will read, as the addon printed it (required)")
	dir := flag.String("dir", "", "the addon's WoWify/linkdata directory (required)")
	keep := flag.Int("keep", 20, "messages to keep on disk before sweeping")
	verbose := flag.Bool("verbose", false, "print one line per request answer: the slot and whether it was a full state or no-change")
	index := flag.Uint("index", 0, "restart mid-session: begin at this cadence index (reads slot N + index - 1) and start at once")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "usage: linkcheck -nonce XXXXXXXX -slot N -dir <.../WoWify/linkdata> [flags]\n"+
			"At cadence index j (2 s each, from the Enter key) the addon reads slot N + j - 1;\n"+
			"the harness keeps slots N+j-1 .. N+j+1 rewritten every 500 ms.\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if *dir == "" {
		log.Fatal("linkcheck: -dir is required: the addon's WoWify/linkdata folder inside the game's Interface/AddOns")
	}
	if len(*nonceFlag) != 8 {
		log.Fatal("linkcheck: -nonce must be exactly 8 hex digits, as printed by the addon at login")
	}
	n, err := strconv.ParseUint(strings.ToLower(*nonceFlag), 16, 32)
	if err != nil {
		log.Fatalf("linkcheck: bad -nonce: %v", err)
	}
	if *slotFlag < 1 || *slotFlag > protocol.PoolSize {
		log.Fatalf("linkcheck: -slot must be the addon's first slot, 1..%d", protocol.PoolSize)
	}

	// The harness writes 16,385 files; refuse anywhere but the addon's own
	// link folder so a mistyped -dir cannot scatter them.
	clean := filepath.Clean(*dir)
	if !strings.EqualFold(filepath.Base(clean), "linkdata") || !strings.EqualFold(filepath.Base(filepath.Dir(clean)), "WoWify") {
		log.Fatalf("linkcheck: -dir must be the addon's own WoWify/linkdata folder, got %s", clean)
	}
	h := newHarness(clean, uint32(n), uint32(*slotFlag), *keep, time.Now())
	h.onMessage = func(s string) { log.Print(s) }
	if *verbose {
		h.onAnswer = func(s uint32, full bool) {
			kind := "no-change"
			if full {
				kind = "full"
			}
			log.Printf("answer slot=%d %s", s, kind)
		}
	}
	created, err := h.w.EnsurePool()
	if err != nil {
		log.Fatalf("linkcheck: pool: %v", err)
	}
	if created > 0 {
		// The game only knows files that existed when its UI loaded, and a
		// /reload gives the addon a new nonce, so this run cannot go on.
		log.Printf("linkcheck: created %d link files in %s", created, *dir)
		log.Print("The game cannot see files made while it is running. Type /reload in the game, then /wowify linkcheck, and run the command it prints.")
		return
	}
	if err := h.w.Clean(); err != nil {
		log.Printf("linkcheck: clean: %v", err)
	}
	token, err := h.w.StartSession()
	if err != nil {
		log.Fatalf("linkcheck: session: %v", err)
	}
	log.Printf("linkcheck: nonce %s, first slot %d, session token %08x, writing to %s", link.NonceString(uint32(n)), *slotFlag, token, *dir)
	log.Print("keys: Enter = start, p = pause/resume, n = next track, q = quit (then Enter)")

	quit := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			switch strings.TrimSpace(sc.Text()) {
			case "":
				h.mu.Lock()
				already := h.started
				h.mu.Unlock()
				if !already {
					h.Start(time.Now(), 1)
					log.Print("cadence started at index 1")
				}
			case "p":
				h.togglePause(time.Now())
			case "n":
				h.skip(time.Now())
			case "q":
				close(quit)
				return
			}
		}
	}()

	if *index > 0 {
		h.Start(time.Now(), uint32(*index))
		log.Printf("cadence started at index %d", *index)
	} else {
		log.Print("in game type /wowify linkcheck, and press Enter here at the same moment")
	}

	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-quit:
			return
		case now := <-tick.C:
			if err := h.Tick(now); err != nil {
				log.Printf("tick: %v", err)
			}
		}
	}
}
