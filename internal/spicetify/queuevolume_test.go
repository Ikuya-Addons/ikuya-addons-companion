package spicetify

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/media"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

const (
	uriQ0 = "spotify:track:aaaaaaaaaaaaaaaaaaaaaa"
	uriQ1 = "spotify:track:bbbbbbbbbbbbbbbbbbbbbb"
	uriQ2 = "spotify:local:Artist:Album:Title:215"
)

func editCaps(on bool) map[string]any {
	return map[string]any{"seek": true, "like": true, "queue": true, "volume": on, "queueEdit": on}
}

func queueMessage(rows ...string) map[string]any {
	var tracks []map[string]any
	for i, u := range rows {
		row := map[string]any{"title": string(rune('A' + i)), "artist": "X", "durationMs": 1000}
		if u != "" {
			row["uri"] = u
		}
		tracks = append(tracks, row)
	}
	return map[string]any{"type": "queue", "tracks": tracks}
}

func TestStateCarriesVolumeAndEditFlags(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"volume": 42, "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Volume == 42 }, "volume")
	if st := p.State(ts.clk.Now()); !st.CanVolume || !st.CanQueueEdit {
		t.Fatalf("flags %+v", st)
	}
	// An older extension has neither the field nor the capabilities.
	c.sendJSON(goodState(map[string]any{"title": "Old"}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Old" }, "old state")
	if st := p.State(ts.clk.Now()); st.Volume != 0 || st.CanVolume || st.CanQueueEdit {
		t.Fatalf("old extension: %+v", st)
	}
	// Out-of-range levels are clamped.
	c.sendJSON(goodState(map[string]any{"title": "Loud", "volume": 900, "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Loud" }, "loud state")
	if v := p.State(ts.clk.Now()).Volume; v != 100 {
		t.Fatalf("volume %d", v)
	}
}

func TestStateWithoutALevelDoesNotOfferTheVolume(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	// The capability without a level (an extension that has none yet): nothing to show.
	c.sendJSON(goodState(map[string]any{"title": "NoLevel", "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "NoLevel" }, "no level")
	if st := p.State(ts.clk.Now()); st.CanVolume || st.Volume != 0 {
		t.Fatalf("no level: %+v", st)
	}
	// A level of 0 is a level.
	c.sendJSON(goodState(map[string]any{"title": "Zero", "volume": 0, "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Zero" }, "zero")
	if st := p.State(ts.clk.Now()); !st.CanVolume || st.Volume != 0 {
		t.Fatalf("zero: %+v", st)
	}
	// The last known level stays when a later state has none.
	c.sendJSON(goodState(map[string]any{"title": "Known", "volume": 37, "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Known" }, "known")
	c.sendJSON(goodState(map[string]any{"title": "Later", "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Title == "Later" }, "later")
	if st := p.State(ts.clk.Now()); !st.CanVolume || st.Volume != 37 {
		t.Fatalf("kept level: %+v", st)
	}
}

func TestDoVolume(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"volume": 10, "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Volume == 10 }, "volume")
	errc := make(chan error, 1)
	go func() { errc <- p.Do(protocol.Command{ID: protocol.CmdVolume, Arg: 65}) }()
	m := recvCmd(t, c, "setVolume")
	if arg, _ := m["arg"].(map[string]any); len(arg) != 1 || arg["level"] != float64(65) {
		t.Fatalf("arg %v", m["arg"])
	}
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	// The acknowledged level shows at once, even before the extension reports it.
	if v := p.State(ts.clk.Now()).Volume; v != 65 {
		t.Fatalf("held volume %d", v)
	}
	if err := p.Do(protocol.Command{ID: protocol.CmdVolume, Arg: 101}); err == nil {
		t.Fatal("volume 101 accepted")
	}
}

func TestDoQueueEditMapsOpsAndAddresses(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"can": editCaps(true)}))
	c.sendJSON(queueMessage(uriQ0, uriQ1, uriQ2))
	var rev uint8
	waitUntil(t, func() bool { _, rev = p.Queue(); return rev != 0 }, "queue")
	for _, tc := range []struct {
		cmd  protocol.Command
		want map[string]any
	}{
		{protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpRemove, QueueRev: rev, Index: 1},
			map[string]any{"op": "remove", "index": float64(1), "to": float64(0), "uri": uriQ1}},
		{protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpJump, QueueRev: rev, Index: 2},
			map[string]any{"op": "jump", "index": float64(2), "to": float64(0), "uri": uriQ2}},
		{protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpMove, QueueRev: rev, Index: 2, To: 0},
			map[string]any{"op": "move", "index": float64(2), "to": float64(0), "uri": uriQ2}},
		{protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpClear, QueueRev: rev},
			map[string]any{"op": "clear"}},
	} {
		errc := make(chan error, 1)
		go func() { errc <- p.Do(tc.cmd) }()
		m := recvCmd(t, c, "queueEdit")
		arg, _ := m["arg"].(map[string]any)
		if len(arg) != len(tc.want) {
			t.Fatalf("%v: arg %v", tc.cmd, arg)
		}
		for k, v := range tc.want {
			if arg[k] != v {
				t.Fatalf("%v: arg %v, want %v", tc.cmd, arg, tc.want)
			}
		}
		c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
		if err := <-errc; err != nil {
			t.Fatalf("%v: %v", tc.cmd, err)
		}
	}
}

func TestDoQueueEditRefusalsSendNothing(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"can": editCaps(true)}))
	c.sendJSON(queueMessage(uriQ0, uriQ1, ""))
	var rev uint8
	waitUntil(t, func() bool { _, rev = p.Queue(); return rev != 0 }, "queue")
	edit := func(op byte, r byte, i, to byte) protocol.Command {
		return protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: op, QueueRev: r, Index: i, To: to}
	}
	for name, cmd := range map[string]protocol.Command{
		"stale revision":   edit(protocol.QueueOpRemove, rev+1, 0, 0),
		"stale clear":      edit(protocol.QueueOpClear, rev+1, 0, 0),
		"index beyond":     edit(protocol.QueueOpRemove, rev, 3, 0),
		"to beyond":        edit(protocol.QueueOpMove, rev, 0, 3),
		"row without addr": edit(protocol.QueueOpJump, rev, 2, 0),
	} {
		if err := p.Do(cmd); !errors.Is(err, media.ErrQueueChanged) {
			t.Fatalf("%s: err %v", name, err)
		}
	}
	// Nothing reached the extension: the next command it sees is this one.
	errc := make(chan error, 1)
	go func() { errc <- p.Do(protocol.Command{ID: protocol.CmdPause}) }()
	m := recvCmd(t, c, "pause")
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestDoQueueEditWithoutTheCapabilityIsUnsupported(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(nil))
	c.sendJSON(queueMessage(uriQ0))
	var rev uint8
	waitUntil(t, func() bool { _, rev = p.Queue(); return rev != 0 }, "queue")
	err := p.Do(protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpRemove, QueueRev: rev})
	if !errors.Is(err, media.ErrUnsupported) {
		t.Fatalf("err %v", err)
	}
}

func TestExtensionRefusalsStayOutOfTheDefaultLog(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"can": editCaps(true)}))
	c.sendJSON(queueMessage(uriQ0))
	var rev uint8
	waitUntil(t, func() bool { _, rev = p.Queue(); return rev != 0 }, "queue")
	for reason, sentinel := range map[string]error{"queue changed": media.ErrQueueChanged, "unchanged": media.ErrQueueChanged, "unavailable": media.ErrUnsupported} {
		errc := make(chan error, 1)
		go func() {
			errc <- p.Do(protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpRemove, QueueRev: rev})
		}()
		m := recvCmd(t, c, "queueEdit")
		c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": false, "error": reason})
		if err := <-errc; !errors.Is(err, sentinel) {
			t.Fatalf("%s: err %v", reason, err)
		}
	}
}

func TestLostSongIsARealFailure(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"can": editCaps(true)}))
	c.sendJSON(queueMessage(uriQ0, uriQ1))
	var rev uint8
	waitUntil(t, func() bool { _, rev = p.Queue(); return rev != 0 }, "queue")
	errc := make(chan error, 1)
	go func() {
		errc <- p.Do(protocol.Command{ID: protocol.CmdQueueEdit, QueueOp: protocol.QueueOpMove, Index: 0, To: 1, QueueRev: rev})
	}()
	m := recvCmd(t, c, "queueEdit")
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": false, "error": "lost"})
	err := <-errc
	if err == nil || errors.Is(err, media.ErrQueueChanged) || errors.Is(err, media.ErrUnsupported) || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("err %v", err)
	}
}

func TestParseQueueKeepsOnlyUsableAddresses(t *testing.T) {
	long := "spotify:track:" + strings.Repeat("a", 400)
	_, uris, err := parseQueue(`{"tracks":[{"title":"A","uri":"` + uriQ0 + `"},{"title":"B"},{"title":"C","uri":"https://x"},` +
		`{"title":"D","uri":"spotify:track:a b"},{"title":"E","uri":"` + long + `"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{uriQ0, "", "", "", ""}
	if len(uris) != len(want) {
		t.Fatalf("uris %q", uris)
	}
	for i := range want {
		if uris[i] != want[i] {
			t.Fatalf("uris %q", uris)
		}
	}
}

func TestVolumeHoldEnds(t *testing.T) {
	ts := startTest(t)
	c, _ := ts.pair()
	p := ts.srv.Player()
	c.sendJSON(goodState(map[string]any{"volume": 10, "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Volume == 10 }, "volume")
	errc := make(chan error, 1)
	go func() { errc <- p.Do(protocol.Command{ID: protocol.CmdVolume, Arg: 80}) }()
	m := recvCmd(t, c, "setVolume")
	c.sendJSON(map[string]any{"type": "ack", "id": m["id"], "ok": true})
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	ts.clk.Advance(commandHold + time.Second)
	c.sendJSON(goodState(map[string]any{"volume": 30, "can": editCaps(true)}))
	waitUntil(t, func() bool { return p.State(ts.clk.Now()).Volume == 30 }, "settled volume")
}
