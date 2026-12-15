package spicetify

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/media"
	"github.com/wowify/wowify/companion/internal/protocol"
	"github.com/wowify/wowify/companion/internal/spicetify/contracttest"
)

// memConn is a MessageConn held in memory. The test plays the page.
type memConn struct {
	toCompanion chan string
	toPage      chan string
	done        chan struct{}
	once        sync.Once

	mu        sync.Mutex
	failWrite bool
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
	// It is taken back when it says hello again.
	tr.hello(t)
	tr.conn.say(t, goodState(map[string]any{"title": "Back"}))
	eventually(t, "state", func() bool { return tr.title() == "Back" })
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
