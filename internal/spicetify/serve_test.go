package spicetify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify/contracttest"
)

// memConn is a MessageConn held in memory. The test plays the page.
type memConn struct {
	toCompanion chan string
	toPage      chan string
	done        chan struct{}
	once        sync.Once

	mu        sync.Mutex
	failWrite bool
	failed    int // writes that were refused
}

func newMemConn() *memConn {
	return &memConn{toCompanion: make(chan string, 64), toPage: make(chan string, 64), done: make(chan struct{})}
}

func (c *memConn) ReadTextIdle(idle time.Duration) (string, error) {
	t := time.NewTimer(idle)
	defer t.Stop()
	select {
	case s := <-c.toCompanion:
		return s, nil
	case <-c.done:
		return "", io.ErrClosedPipe
	case <-t.C:
		return "", os.ErrDeadlineExceeded
	}
}

func (c *memConn) WriteText(s string) error {
	c.mu.Lock()
	fail := c.failWrite
	c.mu.Unlock()
	if fail {
		c.mu.Lock()
		c.failed++
		c.mu.Unlock()
		return errors.New("no page")
	}
	select {
	case c.toPage <- s:
		return nil
	case <-c.done:
		return io.ErrClosedPipe
	}
}

func (c *memConn) Close() error { c.once.Do(func() { close(c.done) }); return nil }

func (c *memConn) say(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	c.toCompanion <- string(b)
}

// next returns the next message for the page.
func (c *memConn) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case s := <-c.toPage:
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatalf("the companion wrote %q: %v", s, err)
		}
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("the companion wrote nothing")
		return nil
	}
}

type trusted struct {
	src  *Source
	conn *memConn
	err  chan error
}

func serveTrusted(t *testing.T) *trusted {
	t.Helper()
	tr := &trusted{src: NewSource(time.Now, nil), conn: newMemConn(), err: make(chan error, 1)}
	go func() { tr.err <- ServeTrusted(tr.src, tr.conn, nil) }()
	t.Cleanup(func() {
		_ = tr.conn.Close()
		select {
		case <-tr.err:
		case <-time.After(2 * time.Second):
			t.Error("ServeTrusted did not return after its connection closed")
		}
		tr.src.Close()
	})
	return tr
}

func (tr *trusted) hello(t *testing.T) {
	t.Helper()
	tr.conn.say(t, map[string]any{"type": "hello", "proto": protoVersion, "extVersion": "1", "spotifyVersion": "1.2.3"})
	if m := tr.conn.next(t); m["type"] != "welcome" || m["proto"] != float64(protoVersion) || m["token"] != nil {
		t.Fatalf("answer to hello = %v; want a welcome without a token", m)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

func (tr *trusted) title() string { return tr.src.State(time.Now()).Title }

func TestServeTrustedAppliesMessagesAfterHello(t *testing.T) {
	tr := serveTrusted(t)
	// Before hello nothing is applied.
	tr.conn.say(t, goodState(map[string]any{"title": "Too early"}))
	if m := tr.conn.next(t); m["type"] != "error" {
		t.Fatalf("answer to a message before hello = %v", m)
	}
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Now"}))
	eventually(t, "the state after hello is reported", func() bool { return tr.title() == "Now" })
	tr.conn.say(t, map[string]any{"type": "queue", "tracks": []any{map[string]any{"title": "Next up", "artist": "Band"}}})
	eventually(t, "the queue is reported", func() bool {
		q, _ := tr.src.Queue()
		return len(q) == 1 && q[0].Title == "Next up"
	})
}

func TestServeTrustedIgnoresWhatItCannotRead(t *testing.T) {
	tr := serveTrusted(t)
	tr.hello(t)
	for _, junk := range []string{"", "{", "[]", `{"type":7}`, `{"type":"nonsense"}`, `{"type":"state","title":{}}`, `{"type":"ack"}`} {
		tr.conn.toCompanion <- junk
	}
	tr.conn.say(t, goodState(map[string]any{"title": "Still here"}))
	eventually(t, "a good message after junk is applied", func() bool { return tr.title() == "Still here" })
}

func TestServeTrustedSendsCommandsAndResolvesTheirAnswers(t *testing.T) {
	tr := serveTrusted(t)
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Song"}))
	eventually(t, "state", func() bool { return tr.title() == "Song" })

	got := make(chan error, 1)
	go func() { got <- tr.src.Do(protocol.Command{ID: protocol.CmdNext}) }()
	cmd := tr.conn.next(t)
	if cmd["type"] != "cmd" || cmd["name"] != "next" {
		t.Fatalf("command written = %v; want next", cmd)
	}
	tr.conn.say(t, map[string]any{"type": "ack", "id": cmd["id"], "ok": true})
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("Do = %v; want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Do did not return after its ack")
	}
}

func TestServeTrustedEndsWithItsConnection(t *testing.T) {
	tr := serveTrusted(t)
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Song"}))
	eventually(t, "state", func() bool { return tr.title() == "Song" })

	got := make(chan error, 1)
	go func() { got <- tr.src.Do(protocol.Command{ID: protocol.CmdNext}) }()
	tr.conn.next(t)
	_ = tr.conn.Close()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("a command waiting when the connection ended succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a waiting command was not failed when the connection ended")
	}
	select {
	case err := <-tr.err:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("ServeTrusted = %v; want the connection's error", err)
		}
		tr.err <- err
	case <-time.After(2 * time.Second):
		t.Fatal("ServeTrusted did not return")
	}
	if got := tr.title(); got != "" {
		t.Fatalf("the source still reports %q after its connection ended", got)
	}
}

func TestServeTrustedStartsOverOnANewHello(t *testing.T) {
	tr := serveTrusted(t)
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Before the reload"}))
	eventually(t, "state", func() bool { return tr.title() == "Before the reload" })
	// Spotify reloaded its page: the extension starts again on the same line.
	tr.hello(t)
	eventually(t, "the old page's state is dropped", func() bool { return tr.title() == "" })
	tr.conn.say(t, goodState(map[string]any{"title": "After the reload"}))
	eventually(t, "state", func() bool { return tr.title() == "After the reload" })
}

func TestServeTrustedRefusesAnotherProtocolVersion(t *testing.T) {
	tr := serveTrusted(t)
	tr.conn.say(t, map[string]any{"type": "hello", "proto": protoVersion + 1})
	if m := tr.conn.next(t); m["type"] != "welcome" || m["proto"] != float64(protoVersion) {
		t.Fatalf("answer = %v; want a welcome naming the companion's version", m)
	}
	tr.conn.say(t, goodState(map[string]any{"title": "Wrong version"}))
	if m := tr.conn.next(t); m["type"] != "error" {
		t.Fatalf("answer to a message without a session = %v", m)
	}
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Right version"}))
	eventually(t, "state", func() bool { return tr.title() == "Right version" })
}

func TestServeTrustedWaitsForAHelloItCouldAnswer(t *testing.T) {
	tr := serveTrusted(t)
	tr.conn.mu.Lock()
	tr.conn.failWrite = true
	tr.conn.mu.Unlock()
	tr.conn.say(t, map[string]any{"type": "hello", "proto": protoVersion})
	tr.conn.say(t, goodState(map[string]any{"title": "Unwelcomed"}))
	// Both were handled once the welcome and the start-over answer were refused.
	eventually(t, "both messages to be handled", func() bool {
		tr.conn.mu.Lock()
		defer tr.conn.mu.Unlock()
		return tr.conn.failed >= 2
	})
	tr.conn.mu.Lock()
	tr.conn.failWrite = false
	tr.conn.mu.Unlock()
	tr.hello(t)
	if got := tr.title(); got != "" {
		t.Fatalf("a state sent before any welcome was applied: %q", got)
	}
}

func TestServeTrustedDropsAQuietExtension(t *testing.T) {
	old := idleTimeout
	idleTimeout = 50 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	tr := serveTrusted(t)
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Song"}))
	eventually(t, "state", func() bool { return tr.title() == "Song" })
	eventually(t, "a quiet extension is dropped", func() bool { return tr.title() == "" })
	// The page does not know it was dropped: its next message is answered with
	// the error that makes it start over, and only then does it say hello.
	tr.conn.say(t, goodState(map[string]any{"title": "Unprompted"}))
	if m := tr.conn.next(t); m["type"] != "error" || m["reason"] != "start over" {
		t.Fatalf("answer to a message without a session = %v; want the start-over error", m)
	}
	if got := tr.title(); got != "" {
		t.Fatalf("a message without a session was applied: %q", got)
	}
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Back"}))
	eventually(t, "state", func() bool { return tr.title() == "Back" })
}

// probedConn is a memConn whose page can be asked whether it still answers.
type probedConn struct {
	*memConn
	dead   atomic.Bool
	probes atomic.Int32
}

func (c *probedConn) Probe() error {
	c.probes.Add(1)
	if c.dead.Load() {
		return errors.New("the page does not answer")
	}
	return nil
}

// A hidden Spotify window runs its timers about once a minute, so its page
// sends nothing for longer than the idle limit while it is perfectly well. A
// connection that can ask the page keeps the session for as long as the page
// answers, and drops it when the page stops answering.
func TestServeTrustedKeepsAQuietExtensionWhosePageStillAnswers(t *testing.T) {
	old := idleTimeout
	idleTimeout = 30 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	conn := &probedConn{memConn: newMemConn()}
	src := NewSource(time.Now, nil)
	done := make(chan error, 1)
	go func() { done <- ServeTrusted(src, conn, nil) }()
	t.Cleanup(func() {
		_ = conn.Close()
		<-done
		src.Close()
	})
	title := func() string { return src.State(time.Now()).Title }
	conn.say(t, map[string]any{"type": "hello", "proto": protoVersion, "extVersion": "1", "spotifyVersion": "1.2.3"})
	if m := conn.next(t); m["type"] != "welcome" {
		t.Fatalf("answer to hello = %v", m)
	}
	conn.say(t, goodState(map[string]any{"title": "Song"}))
	eventually(t, "state", func() bool { return title() == "Song" })
	eventually(t, "the page is asked while it is quiet", func() bool { return conn.probes.Load() >= 4 })
	if got := title(); got != "Song" {
		t.Fatalf("a quiet extension whose page answers was dropped: title %q", got)
	}
	conn.dead.Store(true)
	eventually(t, "a page that stops answering is dropped", func() bool { return title() == "" })
}

// TestTrustedSourceMeetsTheContract runs the shared cases against a Source fed
// over a connection the companion made itself.
func TestTrustedSourceMeetsTheContract(t *testing.T) {
	contracttest.Run(t, func(t *testing.T) (media.Player, func(contracttest.Track)) {
		tr := serveTrusted(t)
		tr.hello(t)
		// The extension answers every command with an ack.
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case s := <-tr.conn.toPage:
					var m map[string]any
					if json.Unmarshal([]byte(s), &m) != nil || m["type"] != "cmd" {
						continue
					}
					b, _ := json.Marshal(map[string]any{"type": "ack", "id": m["id"], "ok": true})
					tr.conn.toCompanion <- string(b)
				}
			}
		}()
		t.Cleanup(func() { close(stop); <-done })

		play := func(track contracttest.Track) {
			t.Helper()
			msg := goodState(map[string]any{
				"playing": track.Playing, "title": track.Title, "artist": track.Artist,
				"durationMs": track.DurationMs, "positionMs": track.PositionMs,
				"shuffle": false, "repeat": 0, "liked": false,
				"can": map[string]any{"seek": true, "like": true, "shuffle": true, "repeat": true, "queue": true, "playTrack": true},
			})
			delete(msg, "uri")
			if track.ID != "" {
				msg["track"] = trackURIPrefix + track.ID
			}
			tr.conn.say(t, msg)
			eventually(t, "the played track is reported", func() bool { return track.Reported(tr.src.State(time.Now())) })
		}
		return tr.src, play
	})
}

// stepClock is the clock of ServeTrusted's start-over limit.
type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stepClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestServeTrustedAnswersStrayMessagesWithStartOverAtMostEveryFiveSeconds(t *testing.T) {
	clock := &stepClock{t: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	old := trustedNow
	trustedNow = clock.now
	t.Cleanup(func() { trustedNow = old })
	tr := serveTrusted(t)
	stray := func() { tr.conn.say(t, goodState(map[string]any{"title": "Stray"})) }
	stray()
	if m := tr.conn.next(t); m["type"] != "error" || m["reason"] != "start over" {
		t.Fatalf("first answer = %v", m)
	}
	// Two more within the limit get no answer: the next thing written is the
	// welcome to a hello sent after them (messages are handled in order).
	clock.advance(4 * time.Second)
	stray()
	stray()
	tr.hello(t)
	// A session now exists; a quiet one that comes back after the limit is told again.
	clock.advance(time.Second)
	tr.conn.say(t, map[string]any{"type": "hello", "proto": protoVersion + 1}) // refused: no session
	if m := tr.conn.next(t); m["type"] != "welcome" {
		t.Fatalf("answer = %v", m)
	}
	stray()
	if m := tr.conn.next(t); m["type"] != "error" {
		t.Fatalf("after five seconds: %v", m)
	}
}

func TestServeTrustedSurvivesAPanicInAMessageHandler(t *testing.T) {
	old := handleMessage
	handleMessage = func(src *Source, sess *session, text string) {
		if strings.Contains(text, "boom") {
			panic("handler failed")
		}
		dispatch(src, sess, text)
	}
	t.Cleanup(func() { handleMessage = old })
	var mu sync.Mutex
	var lines []string
	tr := &trusted{src: NewSource(time.Now, nil), conn: newMemConn(), err: make(chan error, 1)}
	go func() {
		tr.err <- ServeTrusted(tr.src, tr.conn, func(f string, a ...any) {
			mu.Lock()
			lines = append(lines, fmt.Sprintf(f, a...))
			mu.Unlock()
		})
	}()
	t.Cleanup(func() { _ = tr.conn.Close(); <-tr.err; tr.src.Close() })
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "boom"}))
	// The session is dropped, the loop still reads: the page starts over.
	tr.conn.say(t, goodState(map[string]any{"title": "after"}))
	if m := tr.conn.next(t); m["type"] != "error" {
		t.Fatalf("after the panic: %v", m)
	}
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Recovered"}))
	eventually(t, "state after the panic", func() bool { return tr.title() == "Recovered" })
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, l := range lines {
		if strings.Contains(l, "could not be handled") {
			n++
		}
		if strings.Contains(l, "boom") {
			t.Fatalf("the message reached the log: %q", l)
		}
	}
	if n != 1 {
		t.Fatalf("log = %v", lines)
	}
}
