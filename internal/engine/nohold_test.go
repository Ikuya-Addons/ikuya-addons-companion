package engine

import (
	"bytes"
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

// The longest answer the game still reads on its long pause: it is shown, the
// companion captures it up to one tick plus the capture itself later, holds
// it, and writes it. The sum must stay inside LateAnswer, which is inside the
// game's pause.
func TestHoldPageIsInsideTheLongPause(t *testing.T) {
	const captureLag, write = 60 * time.Millisecond, 20 * time.Millisecond
	if got := HoldPage + CaptureInterval + captureLag + write; got > LateAnswer {
		t.Fatalf("hold %v + tick %v + capture %v + write %v = %v exceeds %v", HoldPage, CaptureInterval, captureLag, write, got, LateAnswer)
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
// its pictures exactly as long as its unflagged twin, which is ListWait and not
// HoldPage.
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
				r.advance(HoldPage)
				r.e.Tick()
				if r.written(1) {
					t.Fatal("the hold ended at the page hold")
				}
				r.advance(ListWait - HoldPage)
				r.e.Tick()
				if !r.written(1) {
					t.Fatal("the hold did not end after its own wait")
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
