package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// The "state" section of testdata/golden.json is the single source for the
// MsgState body. The Lua side (tests/session_spec.lua) reads the same section,
// so neither language carries its own hand-copied literal.
type stateGolden struct {
	State struct {
		Fields struct {
			Playing    bool   `json:"playing"`
			Title      string `json:"title"`
			Artist     string `json:"artist"`
			Album      string `json:"album"`
			DurationMs uint32 `json:"durationMs"`
			PositionMs uint32 `json:"positionMs"`
			Shuffle    bool   `json:"shuffle"`
			Repeat     byte   `json:"repeat"`
			Liked      bool   `json:"liked"`
			Volume     byte   `json:"volume"`
			CanSeek    bool   `json:"canSeek"`
			CanNext    bool   `json:"canNext"`
			CanPrev    bool   `json:"canPrev"`
			CanLike    bool   `json:"canLike"`
			ArtSlot    byte   `json:"artSlot"`
			Source     string `json:"source"`
			CanShuffle bool   `json:"canShuffle"`
			CanRepeat  bool   `json:"canRepeat"`
			QueueRev   uint8  `json:"queueRev"`
		} `json:"fields"`
		Bytes []int `json:"bytes"`
	} `json:"state"`
}

func TestEncodeStateGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g stateGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.State.Bytes) == 0 {
		t.Fatal("golden.json has no state section")
	}
	want := make([]byte, len(g.State.Bytes))
	for i, v := range g.State.Bytes {
		want[i] = byte(v)
	}
	f := g.State.Fields
	got := EncodeState(State{
		Playing: f.Playing, Title: f.Title, Artist: f.Artist, Album: f.Album,
		DurationMs: f.DurationMs, PositionMs: f.PositionMs, Shuffle: f.Shuffle, Repeat: f.Repeat,
		Liked: f.Liked, Volume: f.Volume, CanSeek: f.CanSeek, CanNext: f.CanNext,
		CanPrev: f.CanPrev, CanLike: f.CanLike, ArtSlot: f.ArtSlot, Source: f.Source,
		CanShuffle: f.CanShuffle, CanRepeat: f.CanRepeat, QueueRev: f.QueueRev,
	})
	if f.ArtSlot == 0 {
		t.Fatal("golden state vector must name an art slot")
	}
	if !f.CanShuffle || !f.CanRepeat {
		t.Fatal("golden state vector must set canShuffle and canRepeat")
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
}

func TestEncodeStateFitsOneChunk(t *testing.T) {
	got := EncodeState(State{Title: "Darnassus at Dusk", Artist: "Moonwell Static", Album: "Fixture Sessions, Vol. 2", Source: "linkcheck"})
	if len(got) > MaxChunkPayload {
		t.Fatalf("%d bytes does not fit one chunk", len(got))
	}
}

func TestEncodeStateClipsLongText(t *testing.T) {
	long := strings.Repeat("ż", 4000) // two bytes each
	got := EncodeState(State{Title: long, Artist: long, Album: long, Source: long})
	if len(got) > 4*(3+MaxTextBytes)+60 {
		t.Fatalf("%d bytes for four long strings", len(got))
	}
	// title: tag 0x02 at offset 3, then a 16-bit length
	if got[3] != 0x02 {
		t.Fatalf("layout changed: % x", got[:8])
	}
	n := int(got[4])<<8 | int(got[5])
	title := string(got[6 : 6+n])
	if n > MaxTextBytes || !utf8.ValidString(title) || !strings.HasSuffix(title, "…") {
		t.Fatalf("title is %d bytes, valid=%v: %q", n, utf8.ValidString(title), title[len(title)-6:])
	}
	if !strings.HasPrefix(long, strings.TrimSuffix(title, "…")) {
		t.Fatal("the kept part is not a prefix of the original")
	}
}

func TestEncodeStateKeepsTextAtTheLimit(t *testing.T) {
	exact := strings.Repeat("a", MaxTextBytes)
	got := EncodeState(State{Title: exact})
	if n := int(got[4])<<8 | int(got[5]); n != MaxTextBytes || string(got[6:6+n]) != exact {
		t.Fatalf("text at the limit was changed (%d bytes)", n)
	}
}
