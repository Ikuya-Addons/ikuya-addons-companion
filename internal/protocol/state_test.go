package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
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
		CanShuffle: f.CanShuffle, CanRepeat: f.CanRepeat,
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
