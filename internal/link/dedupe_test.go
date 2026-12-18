package link

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func TestDedupeRepeatRejected(t *testing.T) {
	var d Deduper
	if !d.Accept(1, 5, t0) {
		t.Fatal("first command must be accepted")
	}
	for i := 1; i <= 3; i++ {
		if d.Accept(1, 5, t0.Add(time.Duration(i)*2*time.Second)) {
			t.Fatal("repeat accepted")
		}
	}
	if !d.Accept(1, 6, t0) {
		t.Fatal("next seq must be accepted")
	}
}

func TestDedupeABA(t *testing.T) {
	var d Deduper
	a := d.Accept(1, 1, t0)
	b := d.Accept(1, 2, t0.Add(time.Second))
	a2 := d.Accept(1, 1, t0.Add(2*time.Second))
	if !a || !b || a2 {
		t.Fatalf("A,B,A = %v,%v,%v; want true,true,false", a, b, a2)
	}
}

// A frame that stays on the strip (the player was hidden, so the addon stopped
// pumping) is sighted over and over: it must never run twice.
func TestDedupeHeldFrameAcceptedOnce(t *testing.T) {
	var d Deduper
	accepted := 0
	for s := 0; s <= 30; s += 2 {
		if d.Accept(1, 7, t0.Add(time.Duration(s)*time.Second)) {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("a frame sighted every 2 s for 30 s was accepted %d times, want 1", accepted)
	}
}

// The addon's real cadence: the command is shown for 1 s, then something else
// for 1 s, six times. The sixth showing starts 10 s after the first.
func TestDedupeSixShowingsAcceptedOnce(t *testing.T) {
	var d Deduper
	accepted := 0
	for k := range 6 {
		start := t0.Add(time.Duration(2*k) * time.Second)
		for ms := 0; ms < 1000; ms += 50 {
			if d.Accept(1, 9, start.Add(time.Duration(ms)*time.Millisecond)) {
				accepted++
			}
		}
	}
	if accepted != 1 {
		t.Fatalf("six showings accepted %d times, want 1", accepted)
	}
}

func TestDedupeForgetsWhenNotSeen(t *testing.T) {
	var d Deduper
	d.Accept(1, 7, t0)
	if !d.Accept(1, 7, t0.Add(11*time.Second)) {
		t.Fatal("seq not seen for 11 s must be accepted again")
	}
}

func TestDedupeWindowBoundary(t *testing.T) {
	var d Deduper
	d.Accept(1, 7, t0)
	if d.Accept(1, 7, t0.Add(DedupeWindow)) {
		t.Fatal("exactly one window since the last sighting must still be rejected")
	}
	// That rejected sighting refreshed the entry: the window runs from it.
	if d.Accept(1, 7, t0.Add(2*DedupeWindow)) {
		t.Fatal("a rejected sighting must refresh the entry")
	}
	if !d.Accept(1, 7, t0.Add(3*DedupeWindow+time.Nanosecond)) {
		t.Fatal("just over one window since the last sighting must be accepted")
	}
}

func TestDedupeNewNonceClears(t *testing.T) {
	var d Deduper
	d.Accept(1, 1, t0)
	if !d.Accept(2, 1, t0) {
		t.Fatal("same seq under a new nonce is a new session's command")
	}
	if !d.Accept(1, 1, t0) {
		t.Fatal("old nonce's entries must have been cleared")
	}
}

func TestDedupeSeqWrap(t *testing.T) {
	var d Deduper
	if !d.Accept(1, 255, t0) {
		t.Fatal("255 rejected")
	}
	if !d.Accept(1, 0, t0) {
		t.Fatal("wrapped seq must be accepted")
	}
}

func TestParseRequest(t *testing.T) {
	slot, noHold, err := ParseRequest([]byte{0x01, 0x02, 0x03, 0x04})
	if err != nil || slot != 0x01020304 || noHold {
		t.Fatalf("got %x, %v, %v", slot, noHold, err)
	}
	if _, _, err := ParseRequest([]byte{1, 2, 3}); err == nil {
		t.Fatal("short request accepted")
	}
}

func TestParseRequestFlags(t *testing.T) {
	raw, err := os.ReadFile("../protocol/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		RequestFlags struct {
			Slot      uint32   `json:"slot"`
			NoFlags   string   `json:"noFlags"`
			ZeroFlags string   `json:"zeroFlags"`
			NoHold    string   `json:"noHold"`
			Rejects   []string `json:"rejects"`
		} `json:"requestFlags"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	f := g.RequestFlags
	for name, c := range map[string]struct {
		hex  string
		want bool
	}{"none": {f.NoFlags, false}, "zero": {f.ZeroFlags, false}, "noHold": {f.NoHold, true}} {
		payload, err := hex.DecodeString(c.hex)
		if err != nil || c.hex == "" {
			t.Fatalf("%s: golden hex %q: %v", name, c.hex, err)
		}
		slot, noHold, err := ParseRequest(payload)
		if err != nil || slot != f.Slot || noHold != c.want {
			t.Errorf("%s: got %d, %v, %v; want %d, %v", name, slot, noHold, err, f.Slot, c.want)
		}
	}
	if len(f.Rejects) == 0 {
		t.Fatal("golden.json has no request rejects")
	}
	for _, h := range f.Rejects {
		payload, _ := hex.DecodeString(h)
		if _, _, err := ParseRequest(payload); err == nil {
			t.Errorf("%q parsed, want an error", h)
		}
	}
}
