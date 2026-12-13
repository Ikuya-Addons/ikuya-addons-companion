package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

type queueGolden struct {
	Queue struct {
		Rev uint8 `json:"rev"`
		Raw []struct {
			Title      string `json:"title"`
			Artist     string `json:"artist"`
			DurationMs uint32 `json:"durationMs"`
		} `json:"tracks"`
		Clipped []struct {
			Title string `json:"title"`
		} `json:"clipped"`
		Bytes []int `json:"bytes"`
	} `json:"queue"`
}

func TestEncodeQueueGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g queueGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	q := g.Queue
	if len(q.Bytes) == 0 || len(q.Raw) != 2 || len(q.Clipped) == 0 {
		t.Fatal("golden.json has no usable queue section")
	}
	want := make([]byte, len(q.Bytes))
	for i, v := range q.Bytes {
		want[i] = byte(v)
	}
	var tracks []QueueTrack
	for _, r := range q.Raw {
		tracks = append(tracks, QueueTrack{Title: r.Title, Artist: r.Artist, DurationMs: r.DurationMs})
	}
	if got := EncodeQueue(q.Rev, tracks); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	// The clipped title is what the vector's first track becomes.
	if !bytes.Contains(want, []byte(q.Clipped[0].Title)) {
		t.Fatal("clipped title is not in the vector's bytes")
	}
}

func TestMessageIDs(t *testing.T) {
	if MsgQueueRequest != 0x05 || MsgQueue != 0x06 || CmdLike != 0x08 {
		t.Fatalf("ids: %d %d %d", MsgQueueRequest, MsgQueue, CmdLike)
	}
}

func TestEncodeQueueClipsOnARuneBoundary(t *testing.T) {
	long := strings.Repeat("ż", 100)
	got := EncodeQueue(1, []QueueTrack{{Title: long, Artist: long}})
	tn := int(got[2])<<8 | int(got[3])
	title := string(got[4 : 4+tn])
	if tn > QueueTitleBytes || !utf8.ValidString(title) || !strings.HasSuffix(title, "…") {
		t.Fatalf("title is %d bytes, valid=%v", tn, utf8.ValidString(title))
	}
	an := int(got[4+tn])<<8 | int(got[5+tn])
	artist := string(got[6+tn : 6+tn+an])
	if an > QueueArtistBytes || !utf8.ValidString(artist) || !strings.HasSuffix(artist, "…") {
		t.Fatalf("artist is %d bytes, valid=%v", an, utf8.ValidString(artist))
	}
}

func TestEncodeQueueKeepsTextAtTheLimit(t *testing.T) {
	title := strings.Repeat("a", QueueTitleBytes)
	artist := strings.Repeat("b", QueueArtistBytes)
	got := EncodeQueue(0, []QueueTrack{{Title: title, Artist: artist}})
	if string(got[4:4+QueueTitleBytes]) != title {
		t.Fatal("a title at the limit was changed")
	}
}

func TestEncodeQueueCutsToTen(t *testing.T) {
	var tracks []QueueTrack
	for range 11 {
		tracks = append(tracks, QueueTrack{Title: "t", Artist: "a", DurationMs: 1})
	}
	got := EncodeQueue(9, tracks)
	if got[0] != 9 || got[1] != MaxQueueTracks {
		t.Fatalf("rev %d count %d", got[0], got[1])
	}
	if want := 2 + MaxQueueTracks*(2+1+2+1+4); len(got) != want {
		t.Fatalf("%d bytes, want %d", len(got), want)
	}
}

func TestEncodeQueueEmpty(t *testing.T) {
	if got := EncodeQueue(4, nil); !bytes.Equal(got, []byte{4, 0}) {
		t.Fatalf("got % d", got)
	}
}

func TestParseCommandLike(t *testing.T) {
	for arg, want := range map[byte]uint32{0: 0, 1: 1} {
		c, err := ParseCommand([]byte{CmdLike, arg})
		if err != nil || c != (Command{ID: CmdLike, Arg: want}) {
			t.Errorf("like %d: %+v, %v", arg, c, err)
		}
	}
	for _, bad := range [][]byte{{CmdLike}, {CmdLike, 2}, {CmdLike, 1, 0}} {
		if c, err := ParseCommand(bad); err == nil {
			t.Errorf("% x parsed as %+v", bad, c)
		}
	}
}
