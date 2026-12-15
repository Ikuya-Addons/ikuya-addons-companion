package spotifyapi

import (
	"strings"
	"testing"
	"time"
)

func TestAnIdleFeedReadsTheStateOnceEvery30SecondsAndNothingElse(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.idle.Store(true)
	r.start()
	start := r.clk.now()
	for r.clk.now().Sub(start) < 5*time.Minute {
		if r.cur.d > 2*time.Second {
			t.Fatalf("an idle feed waits %v; it must look at Idle at least every 2s", r.cur.d)
		}
		r.fire()
	}
	elapsed := r.clk.now().Sub(start)
	reads := r.count("GET", "/me/player")
	if limit := int(elapsed/(30*time.Second)) + 1; reads > limit {
		t.Fatalf("%d reads in %v while idle, at most %d expected", reads, elapsed, limit)
	}
	if reads < 2 {
		t.Fatalf("%d reads in %v: an idle feed still keeps an eye on the player", reads, elapsed)
	}
	for _, q := range r.api.requests() {
		// A new song's cover and liked flag are part of reading the state.
		if q.Path != "/me/player" && q.Path != "/me/library/contains" && !strings.HasPrefix(q.Path, "/img/") {
			t.Fatalf("an idle feed asked for %s %s", q.Method, q.Path)
		}
	}
}

func TestAFeedThatStopsBeingIdleReadsWithinOneShortTick(t *testing.T) {
	r := newRig(t, rigOpts{follow: FollowAny})
	r.play(item(tid1, "S", "A"))
	r.idle.Store(true)
	r.start()
	r.fire() // the first read is behind; the next is 30 s away
	n := r.count("GET", "/me/player")
	if r.cur.d > 2*time.Second {
		t.Fatalf("next look in %v", r.cur.d)
	}
	r.idle.Store(false)
	r.fire() // one short tick
	if got := r.count("GET", "/me/player"); got <= n {
		t.Fatalf("no read after Idle turned false (%d reads)", got)
	}
	if r.count("GET", "/me/player/queue") == 0 {
		t.Error("the queue was not read at once when the feed woke")
	}
	r.healthy()
}
