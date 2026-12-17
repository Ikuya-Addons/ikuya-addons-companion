package spotifyapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/spicetify"
)

const (
	hostName = "mypc"
	plID     = "37i9dQZF1DXcBWIGoYBM5M"
	alID     = "1ATL5GLyefJaxhQzSPVrLX"
)

// fakeTimers stands in for the feed's timer: each wait is handed to the test,
// which advances the fake clock and fires it.
type fakeTimers struct{ waits chan wait }

type wait struct {
	d  time.Duration
	ch chan time.Time
}

func (f *fakeTimers) after(d time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time, 1)
	f.waits <- wait{d, ch}
	return ch, func() {}
}

type route struct {
	status int
	header map[string]string
	body   string
}

type recLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *recLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

type rig struct {
	t      *testing.T
	api    *fakeAPI
	client *Client
	clk    *clock
	src    *spicetify.Source
	feed   *Feed
	tm     *fakeTimers
	cur    wait
	linked atomic.Bool
	follow atomic.Int32
	idle   atomic.Bool
	logs   *recLog

	mu     sync.Mutex
	routes map[string]route
	gates  map[string]chan string // a request to the key waits for a body here, once
}

type rigOpts struct {
	signedOut bool
	follow    Follow
}

func newRig(t *testing.T, o rigOpts) *rig {
	t.Helper()
	r := &rig{t: t, tm: &fakeTimers{waits: make(chan wait, 4096)}, routes: map[string]route{}, logs: &recLog{}}
	r.linked.Store(true)
	r.follow.Store(int32(o.follow))
	r.api = newFakeAPI(t)
	r.api.reply = r.handle
	if o.signedOut {
		acc := newFakeAccounts(t)
		ts, _, clk := newSource(t, acc, "")
		ep := acc.endpoints()
		ep.API = r.api.srv.URL
		r.client, r.clk = NewClient(ep, ts, clk.now), clk
	} else {
		r.client, _, r.clk = newTestClient(t, r.api)
	}
	r.client.imageOK = func(u string) bool { return strings.HasPrefix(u, r.api.srv.URL+"/img/") }
	r.src = spicetify.NewSource(r.clk.now, r.logs.logf)
	t.Cleanup(func() { _ = r.src.Close() })
	t.Cleanup(func() {
		r.logs.mu.Lock()
		defer r.logs.mu.Unlock()
		for _, l := range r.logs.lines {
			if strings.Contains(l, "tok-1") || strings.Contains(l, "stored-refresh") {
				t.Errorf("a log line carries a secret: %q", l)
			}
		}
	})
	return r
}

func (r *rig) start() {
	r.t.Helper()
	r.begin()
	r.next()
}

// begin starts the feed without waiting for it to come to rest.
func (r *rig) begin() {
	r.t.Helper()
	r.feed = startFeed(FeedOptions{
		Client: r.client, Source: r.src, Hostname: hostName, Now: r.clk.now, Logf: r.logs.logf,
		Follow: func() Follow { return Follow(r.follow.Load()) },
		Linked: r.linked.Load,
		Idle:   r.idle.Load,
	}, r.tm.after)
	r.t.Cleanup(r.feed.Close)
}

func (r *rig) set(key string, status int, body string) {
	r.setRoute(key, route{status: status, body: body})
}

// hold makes the next request to key wait until a body is sent on the result.
func (r *rig) hold(key string) chan string {
	ch := make(chan string, 1)
	r.mu.Lock()
	if r.gates == nil {
		r.gates = map[string]chan string{}
	}
	r.gates[key] = ch
	r.mu.Unlock()
	return ch
}

func (r *rig) setRoute(key string, rt route) {
	r.mu.Lock()
	r.routes[key] = rt
	r.mu.Unlock()
}

func (r *rig) handle(_ int, req *http.Request) (int, map[string]string, string) {
	if strings.HasPrefix(req.URL.Path, "/img/") {
		return 200, nil, pngBytes()
	}
	key := req.Method + " " + req.URL.Path
	r.mu.Lock()
	rt, ok := r.routes[key]
	// A route set as "<key> <group>" answers the calls that ask for that release group.
	if g := req.URL.Query().Get("include_groups"); g != "" {
		if byGroup, has := r.routes[key+" "+g]; has {
			rt, ok = byGroup, true
		}
	}
	gate := r.gates[key]
	delete(r.gates, key)
	r.mu.Unlock()
	if gate != nil {
		return 200, nil, <-gate
	}
	if ok {
		return rt.status, rt.header, rt.body
	}
	switch key {
	case "GET /me/playlists", "GET /me/albums":
		return 200, nil, `{"items":[],"total":0,"next":null}`
	case "GET /me/player/queue":
		return 200, nil, `{"queue":[]}`
	case "GET /me/player/devices":
		return 200, nil, `{"devices":[]}`
	case "GET /me/library/contains":
		return 200, nil, `[false]`
	case "GET /search":
		return 200, nil, `{}`
	}
	return 204, nil, ""
}

func pngBytes() string {
	m := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			m.Set(x, y, color.RGBA{R: 200, G: byte(x * 30), B: 50, A: 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, m)
	return b.String()
}

// next waits for the feed to arrive at its next wait.
func (r *rig) next() {
	r.t.Helper()
	select {
	case w := <-r.tm.waits:
		r.cur = w
	case <-time.After(5 * time.Second):
		r.t.Fatal("the feed did not come to rest")
	}
}

// quiet takes waits until none comes for a moment, for a wake-up whose number
// of rounds is not fixed.
func (r *rig) quiet() {
	r.t.Helper()
	for {
		select {
		case w := <-r.tm.waits:
			r.cur = w
		case <-time.After(30 * time.Millisecond):
			return
		}
	}
}

// fire lets the pending wait pass in fake time, and waits for the next.
func (r *rig) fire() {
	r.t.Helper()
	r.clk.advance(r.cur.d)
	r.cur.ch <- r.clk.now()
	r.next()
}

// untilRead fires waits until the feed has read the playback once more.
func (r *rig) untilRead() {
	r.t.Helper()
	n := r.count("GET", "/me/player")
	for range 20 {
		r.fire()
		if r.count("GET", "/me/player") > n {
			return
		}
	}
	r.t.Fatal("the feed did not read the playback")
}

// gap is the fake time between two consecutive reads of the playback.
func (r *rig) gap() time.Duration {
	r.t.Helper()
	r.untilRead()
	t0 := r.clk.now()
	r.untilRead()
	return r.clk.now().Sub(t0)
}

func (r *rig) count(method, path string) int {
	n := 0
	for _, q := range r.api.requests() {
		if q.Method == method && q.Path == path {
			n++
		}
	}
	return n
}

func (r *rig) last(method, path string) seen {
	r.t.Helper()
	rs := r.api.requests()
	for _, q := range slices.Backward(rs) {
		if q.Method == method && q.Path == path {
			return q
		}
	}
	r.t.Fatalf("no %s %s request", method, path)
	return seen{}
}

// healthy fires waits until the feed is healthy.
func (r *rig) healthy() {
	r.t.Helper()
	for range 5 {
		if r.feed.Healthy() {
			return
		}
		r.fire()
	}
	if !r.feed.Healthy() {
		r.t.Fatal("the feed did not become healthy")
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func pcDevice(active bool, volume bool) string {
	return fmt.Sprintf(`{"id":"dev-pc","is_active":%v,"name":"MyPC","type":"Computer","volume_percent":40,"supports_volume":%v}`, active, volume)
}

func item(id, title string, artists ...string) map[string]any {
	as := []map[string]string{}
	for _, a := range artists {
		as = append(as, map[string]string{"name": a})
	}
	return map[string]any{
		"id": id, "name": title, "uri": "spotify:track:" + id, "duration_ms": 200000, "is_local": false,
		"artists": as,
		"album": map[string]any{"name": "Album", "images": []map[string]any{
			{"url": "IMGBASE/img/" + id + "-big.png", "width": 640, "height": 640},
			{"url": "IMGBASE/img/" + id + "-small.png", "width": 64, "height": 64},
		}},
	}
}

// playback is the body of a playback state.
func (r *rig) playback(device string, playing bool, it map[string]any, typ string) string {
	pb := map[string]any{
		"device": json.RawMessage(device), "shuffle_state": true, "repeat_state": "context",
		"progress_ms": 12000, "is_playing": playing, "currently_playing_type": typ, "item": it,
	}
	b, err := json.Marshal(pb)
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "IMGBASE", r.api.srv.URL)
}

func (r *rig) play(it map[string]any) {
	r.set("GET /me/player", 200, r.playback(pcDevice(true, true), true, it, "track"))
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// logged counts the log lines that contain part.
func (r *rig) logged(part string) int {
	r.logs.mu.Lock()
	defer r.logs.mu.Unlock()
	n := 0
	for _, l := range r.logs.lines {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}
