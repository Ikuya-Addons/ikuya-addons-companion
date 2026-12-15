package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type searchGolden struct {
	Search struct {
		MaxSearchBytes     int   `json:"maxSearchBytes"`
		StateBoth          []int `json:"stateBoth"`
		StateCanSearchOnly []int `json:"stateCanSearchOnly"`
		StateRevOnly       []int `json:"stateRevOnly"`
		SearchRev          byte  `json:"searchRev"`
		Commands           []struct {
			Name string `json:"name"`
			ID   byte   `json:"id"`
			Op   byte   `json:"op"`
			Item uint16 `json:"item"`
			Text string `json:"text"`
			Hex  string `json:"hex"`
		} `json:"commands"`
		PlayCommands []struct {
			Name      string `json:"name"`
			ID        byte   `json:"id"`
			SearchRev byte   `json:"searchRev"`
			Item      uint16 `json:"item"`
			Track     uint16 `json:"track"`
			Action    byte   `json:"action"`
			Hex       string `json:"hex"`
		} `json:"playCommands"`
		CommandRejects []string `json:"commandRejects"`
		Requests       []struct {
			Slot   uint32 `json:"slot"`
			Kind   byte   `json:"kind"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Hex    string `json:"hex"`
		} `json:"requests"`
		RequestRejects []string `json:"requestRejects"`
		IndexAnswer    struct {
			Rev    byte             `json:"rev"`
			Item   uint16           `json:"item"`
			Offset uint16           `json:"offset"`
			Total  uint16           `json:"total"`
			Rows   []goldenIndexRow `json:"rows"`
			Bytes  []int            `json:"bytes"`
		} `json:"indexAnswer"`
		TracksAnswer struct {
			Rev    byte `json:"rev"`
			Item   int  `json:"item"`
			Offset int  `json:"offset"`
			Total  int  `json:"total"`
			Rows   []struct {
				Title      string `json:"title"`
				Artist     string `json:"artist"`
				DurationMs uint32 `json:"durationMs"`
			} `json:"rows"`
			Bytes []int `json:"bytes"`
		} `json:"tracksAnswer"`
		CoversAnswer struct {
			Rev    byte   `json:"rev"`
			Offset uint16 `json:"offset"`
			Total  uint16 `json:"total"`
			Covers []int  `json:"covers"`
			Bytes  []int  `json:"bytes"`
		} `json:"coversAnswer"`
		NoneAnswer struct {
			Kind  byte  `json:"kind"`
			Bytes []int `json:"bytes"`
		} `json:"noneAnswer"`
		LoadingAnswer struct {
			Kind  byte   `json:"kind"`
			Rev   byte   `json:"rev"`
			Item  uint16 `json:"item"`
			Bytes []int  `json:"bytes"`
		} `json:"loadingAnswer"`
	} `json:"search"`
}

func loadSearchGolden(t *testing.T) searchGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g searchGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Search.Commands) == 0 {
		t.Fatal("golden.json has no search section")
	}
	return g
}

func TestSearchConstants(t *testing.T) {
	g := loadSearchGolden(t).Search
	if CmdSearch != 0x0E || CmdSearchPlay != 0x0F {
		t.Fatal("search command ids changed")
	}
	if SearchOpQuery != 1 || SearchOpArtist != 2 || SearchOpBack != 3 || SearchActPlay != 1 || SearchActQueue != 2 {
		t.Fatal("search ops or actions changed")
	}
	if ListSearch != 4 || ListSearchTracks != 5 || ListSearchCovers != 6 || RowSong != 5 || RowArtist != 6 || RowSingle != 7 || RowCompilation != 8 || RowAppearsOn != 9 {
		t.Fatal("search list or row kinds changed")
	}
	if MaxSearchBytes != g.MaxSearchBytes {
		t.Fatalf("MaxSearchBytes %d, golden %d", MaxSearchBytes, g.MaxSearchBytes)
	}
}

// The uplink strip carries 72 bytes: a 7-byte header, the payload and a CRC
// byte, so 64 payload bytes. The longest search command has to be one frame.
func TestLongestSearchCommandFitsOneStripFrame(t *testing.T) {
	const stripPayload = 24*3 - HeaderBytes - 1
	text := strings.Repeat("a", MaxSearchBytes)
	got := EncodeCommand(Command{ID: CmdSearch, SearchOp: SearchOpQuery, Text: text})
	if len(got) != stripPayload {
		t.Fatalf("longest search command is %d bytes, the strip carries %d", len(got), stripPayload)
	}
}

func TestEncodeStateSearchGolden(t *testing.T) {
	g := loadSearchGolden(t).Search
	s := stateGoldenState(t)
	plain := EncodeState(s)
	s.CanSearch, s.SearchRev = true, g.SearchRev
	if got, want := EncodeState(s), toBytes(g.StateBoth); !bytes.Equal(got, want) {
		t.Fatalf("both got % d\nwant % d", got, want)
	}
	s.SearchRev = 0
	if got, want := EncodeState(s), toBytes(g.StateCanSearchOnly); !bytes.Equal(got, want) {
		t.Fatalf("canSearch alone got % d\nwant % d", got, want)
	}
	s.CanSearch, s.SearchRev = false, 255
	if got, want := EncodeState(s), toBytes(g.StateRevOnly); !bytes.Equal(got, want) {
		t.Fatalf("searchRev alone got % d\nwant % d", got, want)
	}
	// Nothing is written for false and 0, and the plain vector is a prefix of all.
	for _, v := range [][]int{g.StateBoth, g.StateCanSearchOnly, g.StateRevOnly} {
		if !bytes.HasPrefix(toBytes(v), plain) {
			t.Fatal("the plain state is not a prefix of a search state")
		}
	}
	s.SearchRev = 0
	if got := EncodeState(s); !bytes.Equal(got, plain) {
		t.Fatalf("false and 0 must write nothing: % d", got)
	}
}

func TestSearchCommandGolden(t *testing.T) {
	g := loadSearchGolden(t).Search
	for _, c := range g.Commands {
		want, err := hex.DecodeString(c.Hex)
		if err != nil {
			t.Fatal(err)
		}
		cmd := Command{ID: c.ID, SearchOp: c.Op, Item: c.Item, Text: c.Text}
		if got := EncodeCommand(cmd); !bytes.Equal(got, want) {
			t.Errorf("%s: encode got %x want %x", c.Name, got, want)
		}
		back, err := ParseCommand(want)
		if err != nil || back != cmd {
			t.Errorf("%s: parse got %+v, %v", c.Name, back, err)
		}
		if len(want) > 24*3-HeaderBytes-1 {
			t.Errorf("%s: %d bytes do not fit one strip frame", c.Name, len(want))
		}
	}
	for _, c := range g.PlayCommands {
		want, err := hex.DecodeString(c.Hex)
		if err != nil {
			t.Fatal(err)
		}
		cmd := Command{ID: c.ID, SearchRev: c.SearchRev, Item: c.Item, Track: c.Track, Action: c.Action}
		if got := EncodeCommand(cmd); !bytes.Equal(got, want) {
			t.Errorf("%s: encode got %x want %x", c.Name, got, want)
		}
		back, err := ParseCommand(want)
		if err != nil || back != cmd {
			t.Errorf("%s: parse got %+v, %v", c.Name, back, err)
		}
	}
	for _, h := range g.CommandRejects {
		raw, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := ParseCommand(raw); err == nil {
			t.Errorf("%q parsed as %+v, want an error", h, c)
		}
	}
}

func TestSearchPlayFromTopIsAccepted(t *testing.T) {
	c, err := ParseCommand(EncodeCommand(Command{ID: CmdSearchPlay, SearchRev: 3, Item: 1, Track: PlayFromTop, Action: SearchActQueue}))
	if err != nil || c.Track != PlayFromTop {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestSearchListRequestGolden(t *testing.T) {
	g := loadSearchGolden(t).Search
	want := []byte{ListSearch, ListSearchTracks, ListSearchCovers}
	if len(g.Requests) != len(want) {
		t.Fatalf("%d requests, want %d", len(g.Requests), len(want))
	}
	for i, r := range g.Requests {
		raw, _ := hex.DecodeString(r.Hex)
		slot, req, err := ParseListRequest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if slot != r.Slot || req != (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset}) || req.Kind != want[i] {
			t.Errorf("request %d: got slot %d %+v", i, slot, req)
		}
	}
	for _, h := range g.RequestRejects {
		raw, _ := hex.DecodeString(h)
		if _, _, err := ParseListRequest(raw); err == nil {
			t.Errorf("%q parsed, want an error", h)
		}
	}
}

func TestEncodeListSearchGolden(t *testing.T) {
	g := loadSearchGolden(t).Search
	a := g.IndexAnswer
	l := List{Kind: ListSearch, Status: ListOK, Rev: a.Rev, Item: a.Item, Offset: a.Offset, Total: a.Total}
	for _, r := range a.Rows {
		l.Index = append(l.Index, IndexRow(r))
	}
	if got, want := EncodeList(l), toBytes(a.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("search answer got % d\nwant % d", got, want)
	}
	// The same rows under the library kind differ in the kind byte only.
	l.Kind = ListIndex
	lib := EncodeList(l)
	if lib[0] != ListIndex || !bytes.Equal(lib[1:], toBytes(a.Bytes)[1:]) {
		t.Fatal("search rows must be encoded exactly like index rows")
	}
	// Clipping and the row limit are the index list's.
	l.Kind = ListSearch
	l.Index = nil
	for range MaxListRows + 5 {
		l.Index = append(l.Index, IndexRow{Kind: RowSong, Name: "n"})
	}
	if got := EncodeList(l); got[9] != MaxListRows {
		t.Fatalf("%d rows, want the limit %d", got[9], MaxListRows)
	}
}

func TestEncodeListSearchTracksGolden(t *testing.T) {
	a := loadSearchGolden(t).Search.TracksAnswer
	l := List{Kind: ListSearchTracks, Status: ListOK, Rev: a.Rev, Item: uint16(a.Item),
		Offset: uint16(a.Offset), Total: uint16(a.Total)}
	for _, r := range a.Rows {
		l.Tracks = append(l.Tracks, QueueTrack{Title: r.Title, Artist: r.Artist, DurationMs: r.DurationMs})
	}
	got := EncodeList(l)
	if want := toBytes(a.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	l.Kind = ListTracks
	if lib := EncodeList(l); !bytes.Equal(lib[1:], got[1:]) {
		t.Fatal("search tracks must be encoded exactly like tracks")
	}
}

func TestEncodeListSearchCoversGolden(t *testing.T) {
	a := loadSearchGolden(t).Search.CoversAnswer
	l := List{Kind: ListSearchCovers, Status: ListOK, Rev: a.Rev, Offset: a.Offset, Total: a.Total,
		Covers: toBytes(a.Covers)}
	got := EncodeList(l)
	if want := toBytes(a.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	l.Covers = make([]byte, MaxCoverRows+4)
	if got := EncodeList(l); got[9] != MaxCoverRows || len(got) != 10+MaxCoverRows {
		t.Fatalf("covers not capped at %d: % d", MaxCoverRows, got)
	}
}

func TestEncodeListSearchStatusesGolden(t *testing.T) {
	g := loadSearchGolden(t).Search
	got := EncodeList(List{Kind: g.NoneAnswer.Kind, Status: ListNone})
	if want := toBytes(g.NoneAnswer.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("none got % d\nwant % d", got, want)
	}
	n := g.LoadingAnswer
	// A non-OK status sends no rows, whatever the list holds.
	got = EncodeList(List{Kind: n.Kind, Status: ListLoading, Rev: n.Rev, Item: n.Item,
		Tracks: []QueueTrack{{Title: "x"}}})
	if want := toBytes(n.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("loading got % d\nwant % d", got, want)
	}
}
