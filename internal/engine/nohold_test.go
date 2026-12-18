package engine

import (
	"bytes"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/timing"
)

func loadingPage(kind byte) protocol.List {
	return protocol.List{Kind: kind, Status: protocol.ListLoading, Rev: 4}
}

func TestNoHoldListRequestAnsweredAtOnceWhileLoading(t *testing.T) {
	r := newRig(t)
	r.player.list = loadingPage(protocol.ListTracks)
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListTracks, Rev: 4, Item: 3, Offset: 40, NoHold: true}))
	if !r.written(1) {
		t.Fatal("a flagged request was held while the page was loading")
	}
	// The answer carries the base kind, so the game matches it as before.
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListTracks, Status: protocol.ListLoading, Rev: 4, Item: 3, Offset: 40})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the answer is not the loading answer of the base kind")
	}
}

func TestNoHoldListRequestSkipsTheRowsCoversHold(t *testing.T) {
	for _, kind := range []byte{protocol.ListIndex, protocol.ListSearch} {
		t.Run(listKindWord(kind), func(t *testing.T) {
			r := newRig(t)
			r.player.list = protocol.List{Kind: kind, Status: protocol.ListOK, Rev: 4, Total: 2, Index: indexRows(),
				IndexCovers: [][]byte{nil, nil}, CoversPending: 1}
			r.link(nonceA)
			r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: kind, Rev: 4, Item: protocol.SearchWithCovers, NoHold: true}))
			if !r.written(1) {
				t.Fatal("held for covers although the request asked for no hold")
			}
		})
	}
}

func TestUnflaggedListRequestStillHeldWhileLoading(t *testing.T) {
	req := protocol.ListRequest{Kind: protocol.ListTracks, Rev: 4, Item: 3, Offset: 40}
	t.Run("page arrives inside the hold", func(t *testing.T) {
		r := newRig(t)
		r.player.list = loadingPage(protocol.ListTracks)
		r.link(nonceA)
		r.see(win1, listRequestPx(1, req))
		if r.written(1) {
			t.Fatal("answered loading at once")
		}
		r.advance(100 * time.Millisecond)
		r.player.list = protocol.List{Kind: protocol.ListTracks, Status: protocol.ListOK, Rev: 4, Total: 1, Tracks: []protocol.QueueTrack{{Title: "T"}}}
		r.e.Tick()
		if !r.written(1) {
			t.Fatal("not answered when the page arrived")
		}
	})
	t.Run("page never arrives", func(t *testing.T) {
		r := newRig(t)
		r.player.list = loadingPage(protocol.ListTracks)
		r.link(nonceA)
		r.see(win1, listRequestPx(1, req))
		r.advance(HoldPage - time.Millisecond)
		r.e.Tick()
		if r.written(1) {
			t.Fatal("released before the hold ran out")
		}
		r.advance(time.Millisecond)
		r.e.Tick()
		if !r.written(1) {
			t.Fatal("still held at the end of the hold")
		}
	})
}

func TestUnflaggedRowsCoversHoldEndsAtHoldPage(t *testing.T) {
	r := newRig(t)
	r.player.list = protocol.List{Kind: protocol.ListSearch, Status: protocol.ListOK, Rev: 4, Total: 2, Index: indexRows(),
		IndexCovers: [][]byte{nil, nil}, CoversPending: 1}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListSearch, Rev: 4, Item: protocol.SearchWithCovers}))
	r.advance(HoldPage - time.Millisecond)
	r.e.Tick()
	if r.written(1) {
		t.Fatal("released before the hold ran out")
	}
	r.advance(time.Millisecond)
	r.e.Tick()
	if !r.written(1) {
		t.Fatal("still held at the end of the hold")
	}
}

// The longest wait of a request that keeps the long pause must end inside the
// game's 0.5 s pause with a margin, and inside the time after which the
// companion counts an answer late. Two figures are not defined in the code and
// are named here: how long after the game shows a request the companion first
// captures it, and how long writing the answer takes.
func TestHoldPageIsInsideTheLongPause(t *testing.T) {
	const (
		pause      = 500 * time.Millisecond
		margin     = 50 * time.Millisecond
		captureLag = 70 * time.Millisecond
		write      = 20 * time.Millisecond
	)
	// From the moment the game showed the request.
	if got := captureLag + HoldPage + CaptureInterval + write; got > pause-margin {
		t.Fatalf("lag %v + hold %v + tick %v + write %v = %v exceeds %v", captureLag, HoldPage, CaptureInterval, write, got, pause-margin)
	}
	// From the first capture, which is what the late check measures.
	if got := HoldPage + CaptureInterval + write; got > LateAnswer {
		t.Fatalf("hold %v + tick %v + write %v = %v exceeds %v", HoldPage, CaptureInterval, write, got, LateAnswer)
	}
	r := newRig(t)
	r.player.list = loadingPage(protocol.ListSearchTracks)
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListSearchTracks, Rev: 4, Item: 1}))
	start := r.now
	for !r.written(1) {
		r.advance(CaptureInterval)
		r.e.Tick()
		if r.now.Sub(start) > HoldPage+CaptureInterval {
			t.Fatalf("still unanswered %v after the request", r.now.Sub(start))
		}
	}
	if got := r.now.Sub(start); got < HoldPage {
		t.Fatalf("answered %v after the request, before the hold of %v ran out", got, HoldPage)
	}
}

func TestNoHoldStateRequestIgnoresSettleAfterTwoHundredMs(t *testing.T) {
	cmd := commandPx(1, protocol.Command{ID: protocol.CmdNext})
	t.Run("flagged", func(t *testing.T) {
		r := newRig(t)
		r.link(nonceA)
		r.see(win1, cmd)
		r.advance(100 * time.Millisecond)
		r.see(win1, requestNoHoldPx(1))
		if r.written(1) {
			t.Fatal("answered inside the short settle time")
		}
		r.advance(110 * time.Millisecond)
		r.e.Tick()
		if !r.written(1) {
			t.Fatal("not answered 210 ms after the command")
		}
	})
	t.Run("unflagged", func(t *testing.T) {
		r := newRig(t)
		r.link(nonceA)
		r.see(win1, cmd)
		r.advance(210 * time.Millisecond)
		r.see(win1, requestPx(1))
		if r.written(1) {
			t.Fatal("answered inside the settle time")
		}
		r.advance(90 * time.Millisecond)
		r.e.Tick()
		if !r.written(1) {
			t.Fatal("not answered 300 ms after the command")
		}
	})
}

func TestNoHoldStateRequestLateForgets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		px     func(uint32) []color.RGBA
		second string
	}{
		{"flagged", requestNoHoldPx, "kind=full"},
		{"unflagged", requestPx, "kind=nochange"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.link(nonceA)
			r.cap.onCap = func() { r.advance(LateAnswerShort + 10*time.Millisecond); r.cap.onCap = nil }
			r.see(win1, tc.px(1))
			if !r.written(1) {
				t.Fatal("no first answer")
			}
			r.advance(CaptureInterval)
			r.see(win1, tc.px(2))
			if r.logged("slot=2 "+tc.second) != 1 {
				t.Fatalf("the second answer is not %s: %q", tc.second, r.logs)
			}
		})
	}
}

// A covers request never gets the short holds: flagged or not, it waits for
// its pictures exactly as long as its unflagged twin, which is ListWait.
func TestCoversRequestsKeepTheirHold(t *testing.T) {
	cases := []struct {
		name string
		req  protocol.ListRequest
	}{
		{"covers", protocol.ListRequest{Kind: protocol.ListCovers, Rev: 4}},
		{"search covers", protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: 4}},
		{"covers by place", protocol.ListRequest{Kind: protocol.ListCovers, Rev: 4, Item: protocol.RowPlaces}},
		{"search covers by place", protocol.ListRequest{Kind: protocol.ListSearchCovers, Rev: 4, Item: protocol.RowPlaces}},
		{"song covers", protocol.ListRequest{Kind: protocol.ListSongCovers, Rev: 4, Item: 1}},
		{"search song covers", protocol.ListRequest{Kind: protocol.ListSearchSongCovers, Rev: 4, Item: 1}},
	}
	for _, tc := range cases {
		for _, noHold := range []bool{false, true} {
			name := tc.name + " unflagged"
			if noHold {
				name = tc.name + " flagged"
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				// Every kind has one picture still being fetched.
				r.player.covers.Status, r.player.covers.Rev, r.player.covers.Pending = protocol.ListOK, 4, 1
				r.e.d.Player = func() (media.Player, error) {
					return &picPlayer{fakePlayer: r.player, row: rowScripted(protocol.ListOK, 1, "-a"), song: scripted(protocol.ListOK, 1, "-a")}, nil
				}
				r.link(nonceA)
				req := tc.req
				req.NoHold = noHold
				r.see(win1, listRequestPx(1, req))
				if r.written(1) {
					t.Fatal("answered at once")
				}
				r.advance(ListWait - time.Millisecond)
				r.e.Tick()
				if r.written(1) {
					t.Fatal("released before its wait ran out")
				}
				r.advance(time.Millisecond)
				r.e.Tick()
				if !r.written(1) {
					t.Fatal("not released when its wait ran out")
				}
			})
		}
	}
}

func TestAnswerEchoesBaseKind(t *testing.T) {
	r := newRig(t)
	r.player.list = protocol.List{Kind: protocol.ListSearchTracks, Status: protocol.ListOK, Rev: 4, Total: 1, Tracks: []protocol.QueueTrack{{Title: "T"}}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListSearchTracks, Rev: 4, Item: 2, NoHold: true}))
	want := listFonts(1, nonceA, 0, protocol.List{Kind: protocol.ListSearchTracks, Status: protocol.ListOK, Rev: 4, Item: 2,
		Total: 1, Tracks: []protocol.QueueTrack{{Title: "T"}}})
	if !bytes.Equal(r.slotBytes(1), want[0]) {
		t.Fatal("the answer does not carry the unflagged kind")
	}
	if len(r.player.listReqs) != 1 || r.player.listReqs[0].Kind != protocol.ListSearchTracks {
		t.Fatalf("player asked %+v", r.player.listReqs)
	}
}

func TestTimingLinesCarryTheNoHoldFlag(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	rec, err := timing.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.e.d.Timing = rec
	r.player.list = protocol.List{Kind: protocol.ListTracks, Status: protocol.ListOK, Rev: 4, Total: 1, Tracks: []protocol.QueueTrack{{Title: "T"}}}
	r.link(nonceA)
	r.see(win1, listRequestPx(1, protocol.ListRequest{Kind: protocol.ListTracks, Rev: 4, Offset: 5, NoHold: true}))
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, timing.FileName))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{" req kind=tracks slot=1 off=5 item=0 noHold=true\n", " noHold=true\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in %q", want, text)
		}
	}
	if !strings.Contains(text, " ans kind=tracks slot=1 ") {
		t.Fatalf("no ans line in %q", text)
	}
}

// A flagged state request is read early, so a read that misses its answer
// leaves the game on the old state without either side knowing. A full state
// is therefore sent once more to the next flagged request; one with nothing
// changed after that is "no change". Each change costs one extra full state.
func TestNoHoldFullStateIsRepeatedOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	slot := uint32(0)
	ask := func(want string) {
		t.Helper()
		slot++
		r.advance(CaptureInterval)
		r.see(win1, requestNoHoldPx(slot))
		if r.logged(fmt.Sprintf("slot=%d kind=%s", slot, want)) != 1 {
			t.Fatalf("slot %d is not %s: %q", slot, want, r.logs)
		}
	}
	ask("full") // the first state of the link
	ask("full") // once more, in case the first was not read
	ask("nochange")
	ask("nochange")
	r.player.state.Title = "Another song"
	ask("full")
	ask("full")
	ask("nochange")
	if r.logged("late") != 0 {
		t.Fatalf("an answer was late: %q", r.logs)
	}
}

func TestUnflaggedFullStateIsNotRepeated(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.see(win1, requestPx(1))
	r.advance(CaptureInterval)
	r.see(win1, requestPx(2))
	if r.logged("slot=1 kind=full") != 1 || r.logged("slot=2 kind=nochange") != 1 {
		t.Fatalf("an unflagged request was answered differently from before: %q", r.logs)
	}
}

// A late flagged answer already makes the next one full; the repeat rule does
// not forget a second time, and the late line is logged once.
func TestNoHoldLateFullStateIsForgottenOnce(t *testing.T) {
	r := newRig(t)
	r.link(nonceA)
	r.cap.onCap = func() { r.advance(LateAnswerShort + 10*time.Millisecond); r.cap.onCap = nil }
	r.see(win1, requestNoHoldPx(1))
	for slot, want := range []string{"full", "full", "nochange"} {
		r.advance(CaptureInterval)
		n := uint32(slot + 2)
		r.see(win1, requestNoHoldPx(n))
		if r.logged(fmt.Sprintf("slot=%d kind=%s", n, want)) != 1 {
			t.Fatalf("slot %d is not %s: %q", n, want, r.logs)
		}
	}
	if r.logged("late") != 1 {
		t.Fatalf("the late line was logged %d times", r.logged("late"))
	}
}
