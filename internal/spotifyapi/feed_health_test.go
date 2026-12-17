package spotifyapi

import (
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

func TestUnhealthyAfterThreeFailuresHealthyAfterTwoGoodReads(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	select {
	case <-r.feed.Changes():
	default:
		t.Fatal("no change ticked when the feed became healthy")
	}
	r.set("GET /me/player", 500, "")
	r.untilRead()
	r.untilRead()
	if !r.feed.Healthy() || !r.src.Connected() {
		t.Fatal("unhealthy after two failures")
	}
	r.untilRead()
	if r.feed.Healthy() || r.src.Connected() {
		t.Fatal("still healthy after three failures")
	}
	select {
	case <-r.feed.Changes():
	default:
		t.Fatal("no change ticked when the feed became unhealthy")
	}
	r.play(item(tid1, "S", "A"))
	r.untilRead()
	if r.feed.Healthy() {
		t.Fatal("healthy after one good read")
	}
	r.untilRead()
	if !r.feed.Healthy() || !r.src.Connected() {
		t.Fatal("not healthy after two good reads")
	}
	if st := r.src.State(r.clk.now()); st.Title != "S" {
		t.Fatalf("State after reattaching = %+v", st)
	}
}

func TestUnhealthyAfterTenSeconds(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.set("GET /me/player", 500, "")
	r.untilRead() // the first failure
	if r.cur.d > 3*time.Second {
		t.Fatalf("retry after %v", r.cur.d)
	}
	r.clk.advance(11 * time.Second)
	r.cur.ch <- r.clk.now()
	r.next()
	if r.feed.Healthy() {
		t.Fatal("still healthy ten seconds after the first failure")
	}
}

func TestRateLimitStopsPollingUntilRetryAfter(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.setRoute("GET /me/player", route{status: 429, header: map[string]string{"Retry-After": "40"}})
	r.untilRead() // the read that is refused
	n := len(r.api.requests())
	if r.feed.Healthy() == false {
		t.Fatal("one refused read made the feed unhealthy")
	}
	if r.cur.d <= 0 || r.cur.d > failWindow {
		t.Fatalf("waits %v, want at most the 10 s after which the feed counts as unhealthy", r.cur.d)
	}
	r.fire()
	if r.feed.Healthy() {
		t.Fatal("healthy after ten seconds of refusals")
	}
	if want := r.client.Blocked().Sub(r.clk.now()); r.cur.d != want || want <= 0 {
		t.Fatalf("waits %v for the rest of the pause, want %v", r.cur.d, want)
	}
	if len(r.api.requests()) != n {
		t.Fatal("a request was made during the pause")
	}
	r.play(item(tid1, "S", "A"))
	r.fire()
	if len(r.api.requests()) == n {
		t.Fatal("no request after the pause")
	}
	r.fire()
	if !r.feed.Healthy() {
		t.Fatal("not healthy after reads came back")
	}
	for _, l := range r.logs.lines {
		if strings.Count(l, "asked for a pause") > 1 {
			t.Fatal("the pause was logged more than once per line")
		}
	}
}

func TestSignInNeededStopsPollingAndFlags(t *testing.T) {
	r := newRig(t, rigOpts{signedOut: true, follow: FollowAny})
	r.start()
	r.quiet()
	if !r.feed.NeedsSignIn() {
		t.Fatal("sign-in not flagged")
	}
	select {
	case <-r.feed.Changes():
	default:
		t.Fatal("no change ticked")
	}
	if r.src.Connected() || r.feed.Healthy() {
		t.Fatal("attached without a login")
	}
	if r.cur.d < time.Minute {
		t.Fatalf("keeps polling every %v", r.cur.d)
	}
	r.fire()
	r.fire()
	if n := len(r.api.requests()); n != 0 {
		t.Fatalf("%d requests without a login", n)
	}
	if r.feed.Premium() {
		t.Error("Premium flagged for a missing login")
	}
}

func TestPremiumNeededIsFlaggedSeparately(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.setRoute("PUT /me/player/pause", route{status: 403, body: `{"error":{"status":403,"message":"x","reason":"PREMIUM_REQUIRED"}}`})
	if err := r.src.Do(protocol.Command{ID: protocol.CmdPause}); err != nil {
		t.Fatalf("Do = %v", err)
	}
	eventually(t, "the sign-in flag", r.feed.NeedsSignIn)
	r.quiet()
	if !r.feed.Premium() || r.src.Connected() {
		t.Fatalf("premium %v, connected %v", r.feed.Premium(), r.src.Connected())
	}
}

func TestNudgeReadsAtOnce(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	n := r.count("GET", "/me/player")
	r.feed.Nudge()
	r.quiet()
	if got := r.count("GET", "/me/player"); got != n+1 {
		t.Fatalf("reads after a nudge: %d, want %d", got, n+1)
	}
	if r.cur.d != 700*time.Millisecond {
		t.Fatalf("the track did not change; the next read is in %v, want 700ms", r.cur.d)
	}
	r.fire()
	if got := r.count("GET", "/me/player"); got != n+2 {
		t.Fatalf("reads after the recheck: %d", got)
	}
	if r.cur.d <= 700*time.Millisecond {
		t.Fatalf("back to the normal cadence expected, got %v", r.cur.d)
	}

	// A track that changed needs no second look.
	r.play(item(tid2, "T", "B"))
	r.feed.Nudge()
	r.quiet()
	if r.cur.d <= 700*time.Millisecond {
		t.Fatalf("after a change the wait is %v", r.cur.d)
	}
	if st := r.src.State(r.clk.now()); st.Title != "T" {
		t.Fatalf("State = %+v", st)
	}
}

func TestAPausedSourceIsNotUnhealthyByTheClockAlone(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowPC})
	r.set("GET /me/player", 200, r.playback(pcDevice(true, true), false, item(tid1, "S", "A"), "track"))
	r.start()
	r.healthy()
	for range 12 { // reads every 30 s; minutes pass
		r.fire()
		if !r.feed.Healthy() || !r.src.Connected() {
			t.Fatal("unhealthy with no failed read")
		}
	}
}

func TestResumeAfterSignInNeeded(t *testing.T) {
	r := newRig(t, rigOpts{signedOut: true, follow: FollowAny})
	r.start()
	r.quiet()
	if !r.feed.NeedsSignIn() || r.src.Connected() {
		t.Fatal("sign-in not needed")
	}
	r.fire()
	if n := len(r.api.requests()); n != 0 {
		t.Fatalf("%d requests while sign-in is needed", n)
	}
	// A new login arrives.
	if err := r.client.ts.Adopt(Tokens{Access: "tok-1", Refresh: "stored-refresh", Expires: r.clk.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r.feed.Resume()
	r.quiet()
	if r.feed.NeedsSignIn() || r.feed.Premium() {
		t.Fatal("flags not cleared")
	}
	if r.count("GET", "/me/player") != 1 {
		t.Fatalf("polling did not run at once: %d reads", r.count("GET", "/me/player"))
	}
	r.healthy()
	if !r.src.Connected() {
		t.Fatal("the Source did not reconnect")
	}
}

func TestACommandDuringAReadIsFollowedByARead(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	body := r.playback(pcDevice(true, true), true, item(tid1, "S", "A"), "track")
	r.set("GET /me/player", 200, body)
	gate := r.hold("GET /me/player")
	r.begin()
	eventually(t, "the read to be under way", func() bool { return r.count("GET", "/me/player") == 1 })
	if _, err := r.feed.Ask("pause", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	r.settle()
	gate <- body // the answer may predate the command
	r.next()
	r.quiet()
	if r.cur.d != 300*time.Millisecond {
		t.Fatalf("next read in %v, want the 300 ms the command asked for", r.cur.d)
	}
	r.fire()
	if got := r.count("GET", "/me/player"); got != 2 {
		t.Fatalf("%d reads", got)
	}
}

func TestANudgeDuringAReadReadsAgainAtOnce(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	body := r.playback(pcDevice(true, true), true, item(tid1, "S", "A"), "track")
	r.set("GET /me/player", 200, body)
	gate := r.hold("GET /me/player")
	r.begin()
	eventually(t, "the read to be under way", func() bool { return r.count("GET", "/me/player") == 1 })
	r.feed.Nudge()
	gate <- body
	r.next()
	r.quiet()
	if got := r.count("GET", "/me/player"); got < 2 {
		t.Fatalf("%d reads without the clock moving", got)
	}
}

func TestAStaleLikedAnswerDoesNotOverwriteALike(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	gate := r.hold("GET /me/library/contains")
	r.begin()
	eventually(t, "the liked question", func() bool { return r.count("GET", "/me/library/contains") == 1 })
	rep, err := r.feed.Ask("like", true, time.Second)
	if err != nil || rep.Err != nil {
		t.Fatalf("like: %v, %v", rep.Err, err)
	}
	r.settle()
	gate <- `[false]` // asked before the like, answered after it
	r.next()
	r.quiet()
	if !r.feed.lastState.Liked {
		t.Fatal("an older answer overwrote the like")
	}
}

// pausedPC gives a PC-mode rig whose player is paused here, so reads come
// every 30 s, and brings the feed to health.
func pausedPC(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, rigOpts{follow: FollowPC})
	r.set("GET /me/player", 200, r.playback(pcDevice(true, true), false, item(tid1, "S", "A"), "track"))
	r.start()
	r.healthy()
	return r
}

func TestOneFailureAfterAThirtySecondGapStaysHealthy(t *testing.T) {
	r := pausedPC(t)
	r.set("GET /me/player", 500, "")
	r.untilRead()
	if !r.feed.Healthy() || !r.src.Connected() {
		t.Fatal("one failed read after a long gap made the feed unhealthy")
	}
	if r.cur.d != retryInterval {
		t.Fatalf("the next read is in %v, want %v", r.cur.d, retryInterval)
	}
	r.set("GET /me/player", 200, r.playback(pcDevice(true, true), false, item(tid1, "S", "A"), "track"))
	r.untilRead()
	if !r.feed.Healthy() {
		t.Fatal("unhealthy after the read came back")
	}
}

func TestTwoFailuresTenSecondsApartAreUnhealthy(t *testing.T) {
	r := pausedPC(t)
	r.set("GET /me/player", 500, "")
	r.untilRead()
	if !r.feed.Healthy() {
		t.Fatal("unhealthy after one failure")
	}
	r.clk.advance(failWindow)
	r.cur.ch <- r.clk.now()
	r.next()
	if r.feed.Healthy() || r.src.Connected() {
		t.Fatal("still healthy with two failures ten seconds apart")
	}
}

func TestTwoQuickFailuresStayHealthyThreeDoNot(t *testing.T) {
	r := pausedPC(t)
	r.set("GET /me/player", 500, "")
	r.untilRead()
	r.untilRead()
	if !r.feed.Healthy() {
		t.Fatal("unhealthy after two quick failures")
	}
	r.untilRead()
	if r.feed.Healthy() {
		t.Fatal("healthy after three quick failures")
	}
}

// readGaps returns the fake time between each read of the playback and the
// next, for n gaps, starting from the next read.
func (r *rig) readGaps(n int) []time.Duration {
	r.t.Helper()
	r.untilRead()
	prev := r.clk.now()
	var gaps []time.Duration
	for range n {
		r.untilRead()
		gaps = append(gaps, r.clk.now().Sub(prev))
		prev = r.clk.now()
	}
	return gaps
}

func TestFailedReadsBackOffAndAGoodOneStartsOver(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.set("GET /me/player", 500, "{}")
	// The gap after the k-th failed read in a row.
	want := []time.Duration{2, 4, 8, 16, 32, 60, 60}
	for i, got := range r.readGaps(len(want)) {
		if got != want[i]*time.Second {
			t.Fatalf("the wait after failed read %d is %v, want %v", i+1, got, want[i]*time.Second)
		}
	}
	r.play(item(tid1, "S", "A"))
	r.untilRead() // this one works
	r.set("GET /me/player", 500, "{}")
	if got := r.readGaps(1)[0]; got != 2*time.Second {
		t.Fatalf("the first failure after a good read waits %v, want 2s", got)
	}
}

func TestANudgeStillReadsAtOnceAfterFailures(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.start()
	r.healthy()
	r.set("GET /me/player", 500, "{}")
	if gaps := r.readGaps(4); gaps[3] != 16*time.Second {
		t.Fatalf("gaps %v: not backing off", gaps)
	}
	n := r.count("GET", "/me/player")
	r.feed.Nudge()
	r.quiet()
	if got := r.count("GET", "/me/player"); got <= n {
		t.Fatalf("a nudge did not read at once (%d reads)", got)
	}
}
