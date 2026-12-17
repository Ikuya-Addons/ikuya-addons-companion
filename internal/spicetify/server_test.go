package spicetify

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

type testServer struct {
	t   *testing.T
	srv *Server
	hh  *harness
	clk *fakeClock

	mu      sync.Mutex
	hash    string
	saveErr error
	saved   []string
	logs    []string
}

func (ts *testServer) tokenHash() string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.hash
}

func (ts *testServer) logged() []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]string(nil), ts.logs...)
}

func startTest(t *testing.T) *testServer {
	t.Helper()
	return startTestWith(t, nil)
}

// startTestWith is startTest with the server reading now instead of the fake
// clock, when now is not nil.
func startTestWith(t *testing.T, now func() time.Time) *testServer {
	t.Helper()
	ts := &testServer{t: t, clk: newFakeClock()}
	if now == nil {
		now = ts.clk.Now
	}
	srv, err := Start(Options{
		Ports:     []int{0},
		TokenHash: ts.tokenHash,
		SaveTokenHash: func(h string) error {
			ts.mu.Lock()
			defer ts.mu.Unlock()
			if ts.saveErr != nil {
				return ts.saveErr
			}
			ts.hash = h
			ts.saved = append(ts.saved, h)
			return nil
		},
		Log: func(f string, a ...any) {
			ts.mu.Lock()
			ts.logs = append(ts.logs, fmt.Sprintf(f, a...))
			ts.mu.Unlock()
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	ts.srv = srv
	ts.hh = &harness{t: t, addr: net.JoinHostPort("127.0.0.1", fmt.Sprint(srv.Status().Port))}
	return ts
}

func (ts *testServer) dial() *client {
	ts.t.Helper()
	c, r := ts.hh.rawDial("GET", ts.hh.headers(), nil)
	if r.status != 101 {
		ts.t.Fatalf("handshake status %d, want 101", r.status)
	}
	return c
}

func (c *client) sendJSON(v any) {
	c.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		c.t.Fatal(err)
	}
	c.sendText(string(b))
}

func (c *client) sendText(s string) {
	c.t.Helper()
	c.send(frame(0x81, true, []byte(s)))
}

func (c *client) recvJSON() map[string]any {
	c.t.Helper()
	b0, p, err := c.read()
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	if b0 != 0x81 {
		c.t.Fatalf("frame %#x % x, want a text frame", b0, p)
	}
	var m map[string]any
	if err := json.Unmarshal(p, &m); err != nil {
		c.t.Fatalf("reply %q: %v", p, err)
	}
	return m
}

func helloWith(extra map[string]any) map[string]any {
	m := map[string]any{"type": "hello", "proto": 1, "extVersion": "0.1.0", "spotifyVersion": "1.3.13"}
	maps.Copy(m, extra)
	return m
}

// pair connects, pairs by code and returns the client and the token.
func (ts *testServer) pair() (*client, string) {
	ts.t.Helper()
	c := ts.dial()
	c.sendJSON(helloWith(map[string]any{"code": ts.srv.pair.Code()}))
	w := c.recvJSON()
	token, _ := w["token"].(string)
	if w["type"] != "welcome" || token == "" {
		ts.t.Fatalf("pairing reply %v", w)
	}
	waitUntil(ts.t, func() bool { return ts.srv.Status().Connected }, "connected")
	return c, token
}

func (ts *testServer) connectToken(token string) *client {
	ts.t.Helper()
	c := ts.dial()
	c.sendJSON(helloWith(map[string]any{"token": token}))
	return c
}

func waitUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func shortenHello(t *testing.T, d time.Duration) {
	old := helloTimeout
	helloTimeout = d
	t.Cleanup(func() { helloTimeout = old })
}

func shortenAck(t *testing.T, d time.Duration) {
	old := ackTimeout
	ackTimeout = d
	t.Cleanup(func() { ackTimeout = old })
}

func goodState(extra map[string]any) map[string]any {
	m := map[string]any{
		"type": "state", "playing": true, "title": "Song", "artist": "Band", "album": "LP",
		"uri": "spotify:track:x", "durationMs": 200000, "positionMs": 1000,
		"shuffle": true, "repeat": 1, "liked": true,
		"can": map[string]any{"seek": true, "like": true, "shuffle": true, "repeat": true, "queue": true},
	}
	maps.Copy(m, extra)
	return m
}

func TestPairByCode(t *testing.T) {
	ts := startTest(t)
	st := ts.srv.Status()
	if st.Paired || st.Connected || len(st.Code) != 6 || st.Port == 0 {
		t.Fatalf("fresh status %+v", st)
	}
	c, token := ts.pair()
	if len(token) != 64 {
		t.Fatalf("token %q", token)
	}
	if ts.tokenHash() != HashToken(token) {
		t.Fatal("the stored hash is not the hash of the token")
	}
	st = ts.srv.Status()
	if !st.Paired || !st.Connected || st.Code != "" || st.ExtVersion != "0.1.0" || st.SpotifyVersion != "1.3.13" {
		t.Fatalf("status after pairing %+v", st)
	}
	c.sendJSON(goodState(nil))
	waitUntil(t, func() bool { return ts.srv.Player().State(ts.clk.Now()).Title == "Song" }, "state")
	joined := strings.Join(ts.logged(), "\n")
	if !strings.Contains(joined, "listening on 127.0.0.1:") || !strings.Contains(joined, "paired") {
		t.Fatalf("log %q", joined)
	}
}

func TestTokenReconnect(t *testing.T) {
	ts := startTest(t)
	c1, token := ts.pair()
	c1.nc.Close()
	waitUntil(t, func() bool { return !ts.srv.Status().Connected }, "disconnect")
	c2 := ts.connectToken(token)
	w := c2.recvJSON()
	if w["type"] != "welcome" || w["proto"] != float64(1) {
		t.Fatalf("welcome %v", w)
	}
	if _, has := w["token"]; has {
		t.Fatal("a token reconnect was given a token")
	}
	waitUntil(t, func() bool { return ts.srv.Status().Connected }, "reconnect")
	ts.mu.Lock()
	n := len(ts.saved)
	ts.mu.Unlock()
	if n != 1 {
		t.Fatalf("hash saved %d times", n)
	}
}

func TestWrongTokenAndBadHello(t *testing.T) {
	ts := startTest(t)
	_, token := ts.pair()
	cases := map[string]string{
		"wrong token":     `{"type":"hello","proto":1,"token":"` + strings.Repeat("a", 64) + `"}`,
		"no credentials":  `{"type":"hello","proto":1}`,
		"not hello":       `{"type":"state","playing":true}`,
		"malformed":       `{{{`,
		"array":           `[1,2]`,
		"hello wrong typ": `{"type":"hello","proto":1,"token":5}`,
	}
	for name, msg := range cases {
		t.Run(name, func(t *testing.T) {
			c := ts.dial()
			c.sendText(msg)
			if m := c.recvJSON(); m["type"] != "error" || m["reason"] == "" {
				t.Fatalf("reply %v", m)
			}
			c.expectClose(1000)
		})
	}
	// None of that disturbed the paired connection's slot.
	c := ts.connectToken(token)
	if c.recvJSON()["type"] != "welcome" {
		t.Fatal("real token refused")
	}
}

func TestUnpairedTokenRefused(t *testing.T) {
	ts := startTest(t)
	c := ts.connectToken(strings.Repeat("b", 64))
	if c.recvJSON()["type"] != "error" {
		t.Fatal("token accepted while nothing is paired")
	}
	c.expectClose(1000)
}

func TestServerRefusals(t *testing.T) {
	ts := startTest(t)
	for name, mutate := range map[string]func(map[string]string){
		"no origin":    func(h map[string]string) { delete(h, "Origin") },
		"other origin": func(h map[string]string) { h["Origin"] = "https://example.com" },
		"null origin":  func(h map[string]string) { h["Origin"] = "null" },
		"http origin":  func(h map[string]string) { h["Origin"] = "http://xpui.app.spotify.com" },
		"wrong host":   func(h map[string]string) { h["Host"] = "127.0.0.1:1" },
		"localhost":    func(h map[string]string) { h["Host"] = strings.Replace(h["Host"], "127.0.0.1", "localhost", 1) },
		"no port":      func(h map[string]string) { h["Host"] = "127.0.0.1" },
	} {
		t.Run(name, func(t *testing.T) {
			h := ts.hh.headers()
			mutate(h)
			if _, r := ts.hh.rawDial("GET", h, nil); r.status != 403 {
				t.Fatalf("status %d, want 403", r.status)
			}
		})
	}
	if _, r := ts.hh.rawDial("GET", map[string]string{"Host": ts.hh.addr, "Origin": testOrigin}, nil); r.status != 400 {
		t.Fatalf("plain GET status %d, want 400", r.status)
	}
	if _, r := ts.hh.rawDial("POST", ts.hh.headers(), nil); r.status != 405 {
		t.Fatalf("POST status %d, want 405", r.status)
	}
	if st := ts.srv.Status(); st.Connected || st.Paired {
		t.Fatalf("refused requests changed the status: %+v", st)
	}
	var refusals int
	for _, l := range ts.logged() {
		if strings.Contains(l, "refused") {
			refusals++
		}
	}
	// One line per reason (origin or host, not an upgrade), never one per request.
	if refusals != 2 {
		t.Fatalf("%d refusal log lines, want 2: %q", refusals, ts.logged())
	}
	// And again an hour on.
	ts.clk.Advance(61 * time.Minute)
	h := ts.hh.headers()
	delete(h, "Origin")
	ts.hh.rawDial("GET", h, nil)
	waitUntil(t, func() bool {
		n := 0
		for _, l := range ts.logged() {
			if strings.Contains(l, "refused") {
				n++
			}
		}
		return n == 3
	}, "a refusal logged after an hour")
}

func TestSilentClientClosed(t *testing.T) {
	shortenHello(t, 150*time.Millisecond)
	ts := startTest(t)
	c := ts.dial()
	start := time.Now()
	c.expectClose(1000)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("closed after %v", d)
	}
	waitUntil(t, func() bool { ts.srv.mu.Lock(); defer ts.srv.mu.Unlock(); return ts.srv.unauth == 0 }, "the slot to be freed")
}

func TestFifthUnauthenticatedConnection(t *testing.T) {
	ts := startTest(t)
	var held []*client
	for range 4 {
		held = append(held, ts.dial())
	}
	if _, r := ts.hh.rawDial("GET", ts.hh.headers(), nil); r.status == 101 {
		t.Fatal("fifth waiting connection accepted")
	}
	held[0].nc.Close()
	waitUntil(t, ts.srv.reserveUnauthProbe, "a slot to free up")
	// Pairing works with three others still waiting.
	ts.pair()
}

// reserveUnauthProbe reports whether a slot is free, without taking it.
func (s *Server) reserveUnauthProbe() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unauth < maxUnauthenticated
}

func TestFiveWrongCodesRegenerate(t *testing.T) {
	ts := startTest(t)
	code := ts.srv.Status().Code
	for i := range 5 {
		if got := ts.srv.Status().Code; got != code {
			t.Fatalf("code replaced after %d wrong tries", i)
		}
		c := ts.dial()
		c.sendJSON(helloWith(map[string]any{"code": "AAAAAA"}))
		if m := c.recvJSON(); m["type"] != "error" {
			t.Fatalf("wrong code reply %v", m)
		}
		c.expectClose(1000)
		ts.clk.Advance(31 * time.Second)
	}
	if ts.srv.Status().Code == code {
		t.Fatal("code not replaced after five wrong tries")
	}
	if ts.srv.Status().Paired {
		t.Fatal("wrong codes paired")
	}
}

func TestBackoffEnforcedByServer(t *testing.T) {
	ts := startTest(t)
	code := ts.srv.Status().Code
	c := ts.dial()
	c.sendJSON(helloWith(map[string]any{"code": "AAAAAA"}))
	c.recvJSON()
	// The right code, straight away, is not even looked at.
	c = ts.dial()
	c.sendJSON(helloWith(map[string]any{"code": code}))
	m := c.recvJSON()
	if m["type"] != "error" || !strings.Contains(fmt.Sprint(m["reason"]), "retry") {
		t.Fatalf("early attempt reply %v", m)
	}
	if ts.srv.Status().Code != code || ts.srv.Status().Paired {
		t.Fatal("early attempt had an effect")
	}
	ts.clk.Advance(2 * time.Second)
	c = ts.dial()
	c.sendJSON(helloWith(map[string]any{"code": code}))
	if m := c.recvJSON(); m["type"] != "welcome" || m["token"] == nil {
		t.Fatalf("right code after the delay: %v", m)
	}
}

func TestSaveFailureMeansNoPairing(t *testing.T) {
	ts := startTest(t)
	ts.saveErr = errors.New("disk full")
	c := ts.dial()
	c.sendJSON(helloWith(map[string]any{"code": ts.srv.Status().Code}))
	if m := c.recvJSON(); m["type"] != "error" || m["token"] != nil {
		t.Fatalf("reply %v", m)
	}
	c.expectClose(1000)
	if st := ts.srv.Status(); st.Connected || st.Paired {
		t.Fatalf("status %+v", st)
	}
}

func TestProtocolMismatch(t *testing.T) {
	ts := startTest(t)
	for proto, side := range map[any]string{2: "companion", 0: "extension", nil: "extension", 1.5: "extension"} {
		c := ts.dial()
		c.sendJSON(helloWith(map[string]any{"proto": proto, "code": ts.srv.Status().Code}))
		w := c.recvJSON()
		if w["type"] != "welcome" || w["proto"] != float64(1) || w["token"] != nil {
			t.Fatalf("proto %v: reply %v", proto, w)
		}
		c.expectClose(1000)
		if got := ts.srv.Status().ProtoMismatch; got != side {
			t.Fatalf("proto %v: ProtoMismatch = %q, want %q", proto, got, side)
		}
		if ts.srv.Status().Connected || ts.srv.Status().Paired {
			t.Fatal("a mismatched hello connected")
		}
	}
	ts.pair()
	if got := ts.srv.Status().ProtoMismatch; got != "" {
		t.Fatalf("ProtoMismatch = %q after a good connection", got)
	}
}

func TestReplacementSameToken(t *testing.T) {
	ts := startTest(t)
	c1, token := ts.pair()
	c1.sendJSON(goodState(map[string]any{"title": "First"}))
	waitUntil(t, func() bool { return ts.srv.Player().State(ts.clk.Now()).Title == "First" }, "first state")

	c2 := ts.connectToken(token)
	if c2.recvJSON()["type"] != "welcome" {
		t.Fatal("second connection not welcomed")
	}
	c1.expectClose(1000)
	c2.sendJSON(goodState(map[string]any{"title": "Second"}))
	waitUntil(t, func() bool { return ts.srv.Player().State(ts.clk.Now()).Title == "Second" }, "second state")
	if !ts.srv.Status().Connected {
		t.Fatal("the replaced connection's end took the new one down")
	}
}

func TestCodeRefusedWhilePaired(t *testing.T) {
	ts := startTest(t)
	_, token := ts.pair()
	hash := ts.tokenHash()
	c2 := ts.dial()
	c2.sendJSON(helloWith(map[string]any{"code": ts.srv.pair.Code()}))
	if w := c2.recvJSON(); w["type"] != "error" {
		t.Fatalf("a code was accepted while paired: %v", w)
	}
	if ts.tokenHash() != hash || hash != HashToken(token) {
		t.Fatal("the stored pairing changed")
	}
	if !ts.srv.Status().Connected {
		t.Fatal("the paired extension was dropped")
	}
}

func TestAcknowledgedLikeShowsAtOnceAndHolds(t *testing.T) {
	ts := startTest(t)
	p := ts.srv.Player()
	c, _ := ts.pair()
	c.sendJSON(goodState(map[string]any{"liked": false}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Song" }, "state")
	for len(p.Changes()) > 0 {
		<-p.Changes()
	}

	errc := make(chan error, 1)
	go func() { errc <- p.Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}) }()
	m := c.recvJSON()
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if !p.State(ts.clk.Now()).Liked {
		t.Fatal("an acknowledged like did not show at once")
	}
	select {
	case <-p.Changes():
	case <-time.After(time.Second):
		t.Fatal("no change tick after the acknowledged like")
	}

	// Spotify has not caught up yet: its report must not undo the like.
	c.sendJSON(goodState(map[string]any{"liked": false, "title": "Still"}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Still" }, "second state")
	if !p.State(ts.clk.Now()).Liked {
		t.Fatal("a report inside the hold undid the like")
	}

	// After the hold the extension's word stands again.
	ts.clk.Advance(commandHold + time.Second)
	c.sendJSON(goodState(map[string]any{"liked": false, "title": "Later"}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Later" }, "third state")
	if p.State(ts.clk.Now()).Liked {
		t.Fatal("the hold never ended")
	}
}

func TestForget(t *testing.T) {
	ts := startTest(t)
	c, token := ts.pair()
	before := ts.srv.pair.Code()
	if err := ts.srv.Forget(); err != nil {
		t.Fatal(err)
	}
	c.expectClose(1000)
	st := ts.srv.Status()
	if st.Paired || st.Connected || st.Code == "" || st.Code == before || ts.tokenHash() != "" {
		t.Fatalf("status after Forget %+v hash %q", st, ts.tokenHash())
	}
	if ts.srv.Player().Connected() {
		t.Fatal("player still connected")
	}
	c2 := ts.connectToken(token)
	if c2.recvJSON()["type"] != "error" {
		t.Fatal("forgotten token accepted")
	}
}

func TestForgetSaveFailureKeepsConnection(t *testing.T) {
	ts := startTest(t)
	ts.pair()
	ts.saveErr = errors.New("disk full")
	if err := ts.srv.Forget(); err == nil {
		t.Fatal("Forget hid a save failure")
	}
	if !ts.srv.Status().Connected || !ts.srv.Status().Paired {
		t.Fatal("a failed Forget changed the pairing")
	}
}

func TestStateExtrapolationAndFlags(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	if got := p.State(ts.clk.Now()); got != (protocol.State{}) {
		t.Fatalf("state before any message: %+v", got)
	}
	c.sendJSON(goodState(nil))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Song" }, "state")
	now := ts.clk.Now()
	got := p.State(now.Add(5 * time.Second))
	want := protocol.State{
		Playing: true, Title: "Song", Artist: "Band", Album: "LP", DurationMs: 200000, PositionMs: 6000,
		Shuffle: true, Repeat: 1, Liked: true, CanSeek: true, CanNext: true, CanPrev: true, CanLike: true,
		Source: "Spotify", CanShuffle: true, CanRepeat: true,
	}
	if got != want {
		t.Fatalf("state\n got %+v\nwant %+v", got, want)
	}
	if got := p.State(now.Add(time.Hour)).PositionMs; got != 200000 {
		t.Fatalf("position past the end = %d", got)
	}
	if got := p.State(now.Add(-time.Hour)).PositionMs; got != 1000 {
		t.Fatalf("position before the message = %d", got)
	}
	c.sendJSON(goodState(map[string]any{"coArtists": "Guest\x00 One, " + strings.Repeat("é", 60)}))
	waitUntil(t, func() bool { return p.State(now).CoArtists != "" }, "co-artists")
	if co := p.State(now).CoArtists; !strings.HasPrefix(co, "Guest One, é") || len(co) > protocol.MaxCoArtistBytes {
		t.Fatalf("co-artists %q (%d bytes)", co, len(co))
	}
	c.sendJSON(goodState(map[string]any{"playing": false, "can": map[string]any{}}))
	waitUntil(t, func() bool { return !p.State(now).Playing }, "pause")
	got = p.State(now.Add(5 * time.Second))
	if got.PositionMs != 1000 || got.CanSeek || got.CanLike || got.CanShuffle || got.CanRepeat || !got.CanNext || !got.CanPrev {
		t.Fatalf("paused state %+v", got)
	}
	if img, gen := p.Cover(); img != nil || gen != 0 {
		t.Fatal("cover is not empty")
	}
	if p.AppID() != "Spotify" || p.Close() != nil {
		t.Fatal("AppID or Close")
	}
	c.nc.Close()
	waitUntil(t, func() bool { return p.State(now) == protocol.State{} }, "zero state after disconnect")
}

func TestNonsenseFromExtension(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	huge := strings.Repeat("é", 30000) // 60000 bytes: inside the message limit
	for _, msg := range []string{
		`{{ not json`,
		`[]`,
		`"state"`,
		`{"type":"state","title":"LEAK","positionMs":NaN}`,
		`{"type":"state","title":"LEAK","positionMs":1e999}`,
		`{"type":"state","title":"LEAK","durationMs":"12"}`,
		`{"type":"state","title":["LEAK"]}`,
		`{"type":"nonsense","title":"LEAK"}`,
		`{"type":"queue","tracks":"LEAK"}`,
		`{"type":"ack","id":"x"}`,
		`{"title":"LEAK"}`,
		`{"type":"hello","proto":1,"token":"x"}`,
	} {
		c.sendText(msg)
	}
	c.sendJSON(goodState(map[string]any{
		"title": "a\x00b\x1b[31mc\x7fd\ne\tf", "artist": huge, "album": strings.Repeat("x", 200) + "\x00",
		"durationMs": -5, "positionMs": 1e30, "repeat": 7, "unknownField": []int{1},
	}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title != "" }, "state")
	got := p.State(ts.clk.Now())
	if got.Title != "ab[31mcdef" {
		t.Fatalf("title %q", got.Title)
	}
	for _, s := range []string{got.Artist, got.Album} {
		if len(s) > protocol.MaxTextBytes || !utf8.ValidString(s) || !strings.HasSuffix(s, "…") {
			t.Fatalf("long text not clipped cleanly: %d bytes, valid=%v", len(s), utf8.ValidString(s))
		}
	}
	if got.DurationMs != 0 || got.PositionMs != uint32(maxMs) || got.Repeat != 0 {
		t.Fatalf("clamping: %+v", got)
	}
	if !ts.srv.Status().Connected {
		t.Fatal("nonsense dropped the connection")
	}
}

func TestQueueFromExtension(t *testing.T) {
	ts := startTest(t)
	c, token := ts.pair()
	p := ts.srv.Player()
	if tr, rev := p.Queue(); tr != nil || rev != 0 {
		t.Fatalf("queue before any message: %v %d", tr, rev)
	}
	c.sendJSON(goodState(nil))
	tracks := func(n int, title string) map[string]any {
		var l []map[string]any
		for i := range n {
			l = append(l, map[string]any{"title": fmt.Sprintf("%s %d\x00", title, i), "artist": "Art\x01ist", "durationMs": 1000 * i})
		}
		return map[string]any{"type": "queue", "rev": 77, "tracks": l}
	}
	c.sendJSON(tracks(500, "T"))
	waitUntil(t, func() bool { _, r := p.Queue(); return r == 1 }, "queue")
	list, rev := p.Queue()
	if len(list) != 20 || rev != 1 || list[0].Title != "T 0" || list[0].Artist != "Artist" || list[19].DurationMs != 19000 {
		t.Fatalf("queue %d tracks rev %d first %+v", len(list), rev, list[0])
	}
	if p.State(ts.clk.Now()).QueueRev != 1 {
		t.Fatal("state does not carry the queue revision")
	}
	list[0].Title = "changed by the caller"
	if again, _ := p.Queue(); again[0].Title != "T 0" {
		t.Fatal("Queue hands out its own storage")
	}
	// The same list again: no new revision. A different one: the next.
	c.sendJSON(tracks(500, "T"))
	c.sendJSON(tracks(3, "U"))
	waitUntil(t, func() bool { _, r := p.Queue(); return r == 2 }, "second revision")
	if l, _ := p.Queue(); len(l) != 3 {
		t.Fatalf("%d tracks", len(l))
	}
	// No queue on offer.
	c.sendJSON(goodState(map[string]any{"can": map[string]any{"queue": false}}))
	waitUntil(t, func() bool { l, r := p.Queue(); return l == nil && r == 0 }, "queue withdrawn")
	if p.State(ts.clk.Now()).QueueRev != 0 {
		t.Fatal("QueueRev while the queue is withdrawn")
	}
	// A new connection must send its own queue; the revision does not restart.
	c.nc.Close()
	waitUntil(t, func() bool { return !ts.srv.Status().Connected }, "disconnect")
	c2 := ts.connectToken(token)
	if c2.recvJSON()["type"] != "welcome" {
		t.Fatal("reconnect not welcomed")
	}
	c2.sendJSON(goodState(nil))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Song" }, "state")
	if l, r := p.Queue(); l != nil || r != 0 {
		t.Fatalf("queue from before the reconnect: %v %d", l, r)
	}
	c2.sendJSON(tracks(3, "U"))
	waitUntil(t, func() bool { _, r := p.Queue(); return r != 0 }, "queue again")
	if _, r := p.Queue(); r != 2 {
		t.Fatalf("same list after a reconnect got revision %d, want 2", r)
	}
}

func TestQueueRevisionWraps(t *testing.T) {
	src := newSource(time.Now, func(f func()) bool { go f(); return true })
	sess := newSession(nil, hello{})
	src.attach(sess)
	src.applyState(sess, stateData{canQueue: true})
	for i := 1; i <= 600; i++ {
		src.applyQueue(sess, []protocol.QueueTrack{{Title: fmt.Sprint(i)}}, nil)
		want := uint8((i-1)%255 + 1)
		if _, rev := src.Queue(); rev != want {
			t.Fatalf("update %d: rev %d, want %d", i, rev, want)
		}
	}
}

func TestChangesTicks(t *testing.T) {
	ts := startTest(t)
	p := ts.srv.Player()
	tick := func(what string) {
		t.Helper()
		select {
		case <-p.Changes():
		case <-time.After(3 * time.Second):
			t.Fatalf("no change tick for %s", what)
		}
	}
	c, _ := ts.pair()
	tick("connect")
	c.sendJSON(goodState(nil))
	tick("state")
	c.nc.Close()
	tick("disconnect")
}

func TestDo(t *testing.T) {
	ts := startTest(t)
	p := ts.srv.Player()
	if err := p.Do(protocol.Command{ID: protocol.CmdPlay}); err == nil {
		t.Fatal("Do without a connection succeeded")
	}
	c, _ := ts.pair()
	var lastID float64
	for _, tc := range []struct {
		cmd  protocol.Command
		name string
		arg  any
	}{
		{protocol.Command{ID: protocol.CmdPlay}, "play", nil},
		{protocol.Command{ID: protocol.CmdPause}, "pause", nil},
		{protocol.Command{ID: protocol.CmdNext}, "next", nil},
		{protocol.Command{ID: protocol.CmdPrev}, "prev", nil},
		{protocol.Command{ID: protocol.CmdSeek, Arg: 90500}, "seek", float64(90500)},
		{protocol.Command{ID: protocol.CmdShuffle, Arg: 1}, "shuffle", true},
		{protocol.Command{ID: protocol.CmdShuffle, Arg: 0}, "shuffle", false},
		{protocol.Command{ID: protocol.CmdRepeat, Arg: 2}, "repeat", float64(2)},
		{protocol.Command{ID: protocol.CmdLike, Arg: 1}, "like", true},
		{protocol.Command{ID: protocol.CmdLike, Arg: 0}, "like", false},
	} {
		errc := make(chan error, 1)
		go func() { errc <- p.Do(tc.cmd) }()
		m := c.recvJSON()
		if m["type"] != "cmd" || m["name"] != tc.name || m["arg"] != tc.arg {
			t.Fatalf("%s: sent %v", tc.name, m)
		}
		id := m["id"].(float64)
		if id <= lastID {
			t.Fatalf("id %v after %v", id, lastID)
		}
		lastID = id
		c.sendJSON(map[string]any{"type": "ack", "id": 99999})
		select {
		case err := <-errc:
			t.Fatalf("%s: returned on an unrelated ack: %v", tc.name, err)
		case <-time.After(20 * time.Millisecond):
		}
		c.sendJSON(map[string]any{"type": "ack", "id": id, "ok": true})
		if err := <-errc; err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	for _, bad := range []protocol.Command{
		{ID: protocol.CmdRepeat, Arg: 3}, {ID: protocol.CmdShuffle, Arg: 2}, {ID: protocol.CmdLike, Arg: 2}, {ID: 0x77},
	} {
		if err := p.Do(bad); err == nil {
			t.Fatalf("Do(%+v) succeeded", bad)
		}
	}
}

func TestDoRefused(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	errc := make(chan error, 1)
	go func() { errc <- ts.srv.Player().Do(protocol.Command{ID: protocol.CmdLike, Arg: 1}) }()
	m := c.recvJSON()
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": false, "error": "not\x00 allowed"})
	err := <-errc
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("err = %v", err)
	}
}

func TestDoTimeout(t *testing.T) {
	shortenAck(t, 100*time.Millisecond)
	ts := startTest(t)
	c, _ := ts.pair()
	start := time.Now()
	err := ts.srv.Player().Do(protocol.Command{ID: protocol.CmdNext})
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
	c.recvJSON()
	// The connection stays up for the next command.
	if !ts.srv.Status().Connected {
		t.Fatal("a missing ack dropped the connection")
	}
	// A late ack for the timed-out command is harmless.
	c.sendJSON(map[string]any{"type": "ack", "id": 1, "ok": true})
}

func TestDoFailsWhenConnectionDrops(t *testing.T) {
	shortenAck(t, 10*time.Second)
	ts := startTest(t)
	c, _ := ts.pair()
	errc := make(chan error, 1)
	start := time.Now()
	go func() { errc <- ts.srv.Player().Do(protocol.Command{ID: protocol.CmdPause}) }()
	c.recvJSON()
	c.nc.Close()
	select {
	case err := <-errc:
		if err == nil || time.Since(start) > 3*time.Second {
			t.Fatalf("err = %v after %v", err, time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Do still waiting after the connection dropped")
	}
}

func TestDoFailsWhenReplaced(t *testing.T) {
	shortenAck(t, 10*time.Second)
	ts := startTest(t)
	c, token := ts.pair()
	errc := make(chan error, 1)
	go func() { errc <- ts.srv.Player().Do(protocol.Command{ID: protocol.CmdPause}) }()
	c.recvJSON()
	c2 := ts.connectToken(token)
	c2.recvJSON()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("command succeeded across a replaced connection")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Do still waiting after the connection was replaced")
	}
}

func TestPortsBusy(t *testing.T) {
	var ports []int
	for range 2 {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	var logs []string
	save := func(string) error { return nil }
	if s, err := Start(Options{Ports: ports, SaveTokenHash: save, Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}); err == nil {
		s.Close()
		t.Fatal("Start succeeded with every port busy")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "could not listen") {
		t.Fatalf("log %q", logs)
	}
	s, err := Start(Options{Ports: append(ports, 0), SaveTokenHash: save})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if p := s.Status().Port; p == ports[0] || p == ports[1] || p == 0 {
		t.Fatalf("port %d", p)
	}
	if _, err := Start(Options{SaveTokenHash: save}); err == nil {
		t.Fatal("Start with no ports succeeded")
	}
	if _, err := Start(Options{Ports: ports}); err == nil {
		t.Fatal("Start without SaveTokenHash succeeded")
	}
}

// stableGoroutines waits until the goroutine count stops moving.
func stableGoroutines() int {
	n := runtime.NumGoroutine()
	for same := 0; same < 5; {
		time.Sleep(20 * time.Millisecond)
		if m := runtime.NumGoroutine(); m == n {
			same++
		} else {
			n, same = m, 0
		}
	}
	return n
}

func settledGoroutines(want int) int {
	n := runtime.NumGoroutine()
	for end := time.Now().Add(3 * time.Second); n > want && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
		n = runtime.NumGoroutine()
	}
	return n
}

func TestCloseStopsEverything(t *testing.T) {
	before := stableGoroutines() // whatever earlier tests left
	ts := startTest(t)
	port := ts.srv.Status().Port
	c, _ := ts.pair()
	c.sendJSON(goodState(nil))
	waitUntil(t, func() bool { return ts.srv.Player().State(ts.clk.Now()).Title == "Song" }, "state")
	silent := ts.dial()
	// A command in flight while closing.
	errc := make(chan error, 1)
	go func() { errc <- ts.srv.Player().Do(protocol.Command{ID: protocol.CmdNext}) }()
	c.recvJSON()

	if err := ts.srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ts.srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err == nil {
		t.Fatal("command succeeded across Close")
	}
	silent.expectClose(1000)
	c.nc.Close()
	silent.nc.Close()

	// The port is free again.
	l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
	if err != nil {
		t.Fatalf("port still held: %v", err)
	}
	l.Close()
	if _, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), time.Second); err == nil {
		t.Fatal("something still listens")
	}
	if p := ts.srv.Player(); p.Connected() {
		t.Fatal("player connected after Close")
	}
	if err := ts.srv.Player().Do(protocol.Command{ID: protocol.CmdPlay}); err == nil {
		t.Fatal("Do after Close succeeded")
	}
	if after := settledGoroutines(before); after > before {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines: %d before, %d after\n%s", before, after, buf[:runtime.Stack(buf, true)])
	}
}

// A connected extension that has nothing to say (Spotify slows a hidden
// window's timers) is kept as long as its pongs come back, and dropped once
// they stop.
func TestSilentPeerIsKeptWhileItAnswersPings(t *testing.T) {
	wasIdle, wasPing := idleTimeout, pingEvery
	idleTimeout, pingEvery = 300*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { idleTimeout, pingEvery = wasIdle, wasPing })

	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	waitUntil(t, p.Connected, "connected")
	pings := 0
	for end := time.Now().Add(time.Second); time.Now().Before(end); {
		b0, payload, err := c.read()
		if err != nil {
			t.Fatalf("dropped after %d pings: %v", pings, err)
		}
		if b0 == 0x80|opPing {
			pings++
			c.send(frame(0x80|opPong, true, payload))
		}
	}
	if pings < 5 || !p.Connected() {
		t.Fatalf("after a silent second: %d pings, connected %v", pings, p.Connected())
	}
	// No more pongs: the silence limit ends it.
	waitUntil(t, func() bool { return !p.Connected() }, "dropped once the pongs stop")
}
