package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type listGolden struct {
	List struct {
		Request struct {
			Slot   uint32 `json:"slot"`
			Kind   byte   `json:"kind"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Hex    string `json:"hex"`
		} `json:"request"`
		RequestRejects []string `json:"requestRejects"`
		Index          struct {
			Rev     byte             `json:"rev"`
			Total   int              `json:"total"`
			Rows    []goldenIndexRow `json:"rows"`
			Clipped []goldenIndexRow `json:"clipped"`
			Bytes   []int            `json:"bytes"`
		} `json:"index"`
		Tracks struct {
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
		} `json:"tracks"`
		Statuses []struct {
			Name   string `json:"name"`
			Kind   byte   `json:"kind"`
			Status byte   `json:"status"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Total  uint16 `json:"total"`
			Bytes  []int  `json:"bytes"`
		} `json:"statuses"`
		PlayList []struct {
			Name  string `json:"name"`
			Rev   byte   `json:"rev"`
			Item  uint16 `json:"item"`
			Track uint16 `json:"track"`
			Hex   string `json:"hex"`
		} `json:"playList"`
		PlayListRejects []string `json:"playListRejects"`
		StateLibrary    struct {
			LibraryRev byte  `json:"libraryRev"`
			Bytes      []int `json:"bytes"`
		} `json:"stateLibrary"`
	} `json:"list"`
}

type goldenIndexRow struct {
	Kind  byte   `json:"kind"`
	Name  string `json:"name"`
	Sub   string `json:"sub"`
	Count uint16 `json:"count"`
	Art   byte   `json:"art"`
}

func loadListGolden(t *testing.T) listGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g listGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.List.Index.Bytes) == 0 || len(g.List.Statuses) == 0 {
		t.Fatal("golden.json has no list section")
	}
	return g
}

func toBytes(v []int) []byte {
	b := make([]byte, len(v))
	for i, x := range v {
		b[i] = byte(x)
	}
	return b
}

func TestListConstants(t *testing.T) {
	if MsgListRequest != 0x07 || MsgList != 0x08 || CmdPlayList != 0x09 {
		t.Fatalf("ids: %d %d %d", MsgListRequest, MsgList, CmdPlayList)
	}
	if ListOK != 0 || ListLoading != 1 || ListStale != 2 || ListFailed != 3 || ListNone != 4 {
		t.Fatal("list statuses changed")
	}
	if RowRecent != 1 || RowLiked != 2 || RowPlaylist != 3 || RowAlbum != 4 {
		t.Fatal("row kinds changed")
	}
}

func TestParseListRequestGolden(t *testing.T) {
	r := loadListGolden(t).List.Request
	raw, err := hex.DecodeString(r.Hex)
	if err != nil {
		t.Fatal(err)
	}
	slot, req, err := ParseListRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if slot != r.Slot || req != (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset}) {
		t.Fatalf("got slot %d %+v", slot, req)
	}
}

func TestParseListRequestRejects(t *testing.T) {
	for _, h := range loadListGolden(t).List.RequestRejects {
		raw, _ := hex.DecodeString(h)
		if _, _, err := ParseListRequest(raw); err == nil {
			t.Errorf("%q parsed, want an error", h)
		}
	}
}

func TestEncodeListIndexGolden(t *testing.T) {
	g := loadListGolden(t).List.Index
	var l List
	l.Kind, l.Rev, l.Total = ListIndex, g.Rev, ClampU16(g.Total)
	for _, r := range g.Rows {
		l.Index = append(l.Index, IndexRow(r))
	}
	if got, want := EncodeList(l), toBytes(g.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	if !strings.HasSuffix(g.Clipped[0].Name, "…") || len(g.Clipped[0].Name) > ListNameBytes {
		t.Fatalf("golden clipped name %q", g.Clipped[0].Name)
	}
}

func TestEncodeListTracksGolden(t *testing.T) {
	g := loadListGolden(t).List.Tracks
	l := List{Kind: ListTracks, Rev: g.Rev, Item: ClampU16(g.Item), Offset: ClampU16(g.Offset), Total: ClampU16(g.Total)}
	for _, r := range g.Rows {
		l.Tracks = append(l.Tracks, QueueTrack{Title: r.Title, Artist: r.Artist, DurationMs: r.DurationMs})
	}
	if got, want := EncodeList(l), toBytes(g.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
}

func TestEncodeListStatusesGolden(t *testing.T) {
	for _, c := range loadListGolden(t).List.Statuses {
		// Rows given with a non-OK status must not be sent.
		l := List{Kind: c.Kind, Status: c.Status, Rev: c.Rev, Item: c.Item, Offset: c.Offset, Total: c.Total,
			Index:  []IndexRow{{Kind: RowLiked, Name: "x"}},
			Tracks: []QueueTrack{{Title: "x"}}}
		if got, want := EncodeList(l), toBytes(c.Bytes); !bytes.Equal(got, want) {
			t.Errorf("%s: got % d want % d", c.Name, got, want)
		}
	}
}

func TestEncodeListCutsToMax(t *testing.T) {
	var rows []IndexRow
	var tracks []QueueTrack
	for range MaxListRows + 5 {
		rows = append(rows, IndexRow{Kind: RowPlaylist, Name: "n"})
		tracks = append(tracks, QueueTrack{Title: "t"})
	}
	if got := EncodeList(List{Kind: ListIndex, Index: rows}); got[9] != MaxListRows {
		t.Fatalf("index count %d", got[9])
	}
	if got := EncodeList(List{Kind: ListTracks, Tracks: tracks}); got[9] != MaxListRows {
		t.Fatalf("tracks count %d", got[9])
	}
}

func TestClampU16(t *testing.T) {
	for in, want := range map[int]uint16{-5: 0, 0: 0, 70: 70, 65535: 65535, 65536: 65535, 1 << 40: 65535} {
		if got := ClampU16(in); got != want {
			t.Errorf("ClampU16(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestPlayListCommandGolden(t *testing.T) {
	g := loadListGolden(t).List
	for _, c := range g.PlayList {
		want, _ := hex.DecodeString(c.Hex)
		cmd := Command{ID: CmdPlayList, Rev: c.Rev, Item: c.Item, Track: c.Track}
		if got := EncodeCommand(cmd); !bytes.Equal(got, want) {
			t.Errorf("%s: encode got %x want %x", c.Name, got, want)
		}
		back, err := ParseCommand(want)
		if err != nil || back != cmd {
			t.Errorf("%s: parse got %+v, %v", c.Name, back, err)
		}
	}
	for _, h := range g.PlayListRejects {
		raw, _ := hex.DecodeString(h)
		if c, err := ParseCommand(raw); err == nil {
			t.Errorf("%q parsed as %+v, want an error", h, c)
		}
	}
}

func TestEncodeStateLibraryRevGolden(t *testing.T) {
	g := loadListGolden(t).List.StateLibrary
	base := stateGoldenState(t)
	base.LibraryRev = g.LibraryRev
	if got, want := EncodeState(base), toBytes(g.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	base.LibraryRev = 0
	if got := EncodeState(base); !bytes.Equal(got, toBytes(g.Bytes[:len(g.Bytes)-2])) {
		t.Fatalf("libraryRev 0 must not be written: % d", got)
	}
}

// stateGoldenState rebuilds the State of golden "state".
func stateGoldenState(t *testing.T) State {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g stateGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	f := g.State.Fields
	return State{
		Playing: f.Playing, Title: f.Title, Artist: f.Artist, Album: f.Album,
		DurationMs: f.DurationMs, PositionMs: f.PositionMs, Shuffle: f.Shuffle, Repeat: f.Repeat,
		Liked: f.Liked, Volume: f.Volume, CanSeek: f.CanSeek, CanNext: f.CanNext,
		CanPrev: f.CanPrev, CanLike: f.CanLike, ArtSlot: f.ArtSlot, Source: f.Source,
		CanShuffle: f.CanShuffle, CanRepeat: f.CanRepeat, QueueRev: f.QueueRev,
	}
}

type coversGolden struct {
	List struct {
		CoversRequest struct {
			Slot   uint32 `json:"slot"`
			Kind   byte   `json:"kind"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Hex    string `json:"hex"`
		} `json:"coversRequest"`
		Covers struct {
			Rev         byte  `json:"rev"`
			Offset      int   `json:"offset"`
			Total       int   `json:"total"`
			Covers      []int `json:"covers"`
			Bytes       []int `json:"bytes"`
			CappedBytes []int `json:"cappedBytes"`
		} `json:"covers"`
	} `json:"list"`
}

func loadCoversGolden(t *testing.T) coversGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g coversGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.List.Covers.Bytes) == 0 {
		t.Fatal("golden.json has no covers section")
	}
	return g
}

func TestListCoversConstants(t *testing.T) {
	if ListCovers != 2 || MaxCoverRows != 30 {
		t.Fatalf("covers constants: %d %d", ListCovers, MaxCoverRows)
	}
}

func TestParseListRequestCoversGolden(t *testing.T) {
	r := loadCoversGolden(t).List.CoversRequest
	raw, _ := hex.DecodeString(r.Hex)
	slot, req, err := ParseListRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if slot != r.Slot || req != (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset}) {
		t.Fatalf("got slot %d %+v", slot, req)
	}
}

func TestEncodeListCoversGolden(t *testing.T) {
	g := loadCoversGolden(t).List.Covers
	l := List{Kind: ListCovers, Rev: g.Rev, Offset: ClampU16(g.Offset), Total: ClampU16(g.Total), Covers: toBytes(g.Covers)}
	if got, want := EncodeList(l), toBytes(g.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	var many []byte
	for i := 1; i <= 40; i++ {
		many = append(many, byte(i))
	}
	got := EncodeList(List{Kind: ListCovers, Rev: g.Rev, Covers: many})
	if want := toBytes(g.CappedBytes); !bytes.Equal(got, want) {
		t.Fatalf("capped: got % d\nwant % d", got, want)
	}
	// A status other than OK sends no covers.
	if got := EncodeList(List{Kind: ListCovers, Status: ListStale, Covers: many}); got[9] != 0 || len(got) != 10 {
		t.Fatalf("stale covers sent rows: % d", got)
	}
}

// A list at its row limit with every text at its clip limit is longer than one
// frame; it must split into chunks and reassemble byte for byte.
func TestEncodeListFullPageIsMultiFrame(t *testing.T) {
	long := strings.Repeat("Ż", 100) // clipped to the byte limits
	var rows []IndexRow
	var tracks []QueueTrack
	for i := range MaxListRows + 3 {
		rows = append(rows, IndexRow{Kind: RowAlbum, Name: long, Sub: long, Count: 0xFFFF, Art: byte(i + 1)})
		tracks = append(tracks, QueueTrack{Title: long, Artist: long, DurationMs: 0xFFFFFFFF})
	}
	for _, l := range []List{
		{Kind: ListIndex, Total: 300, Index: rows},
		{Kind: ListTracks, Total: 300, Tracks: tracks},
	} {
		body := EncodeList(l)
		if got := int(body[9]); got != MaxListRows {
			t.Fatalf("kind %d: %d rows, want %d", l.Kind, got, MaxListRows)
		}
		frames := Encode(MsgList, 9, body)
		if len(frames) < 2 || len(frames) > MaxChunks {
			t.Fatalf("kind %d: %d frames for %d bytes", l.Kind, len(frames), len(body))
		}
		for i, f := range frames {
			if len(f) > FrameBytes {
				t.Fatalf("frame %d is %d bytes", i, len(f))
			}
		}
		typ, seq, back, err := Decode(frames)
		if err != nil || typ != MsgList || seq != 9 || !bytes.Equal(back, body) {
			t.Fatalf("kind %d: round trip: %v", l.Kind, err)
		}
	}
}

type songCoversGolden struct {
	SongCovers struct {
		Request        goldenListRequest `json:"request"`
		SearchRequest  goldenListRequest `json:"searchRequest"`
		RequestRejects []string          `json:"requestRejects"`
		Answer         goldenSongAnswer  `json:"answer"`
		AnswerNone     goldenSongAnswer  `json:"answerNone"`
		AnswerStale    goldenSongAnswer  `json:"answerStale"`
		TooMany        struct {
			Bytes []int `json:"bytes"`
		} `json:"tooMany"`
	} `json:"songCovers"`
}

type goldenListRequest struct {
	Slot   uint32 `json:"slot"`
	Kind   byte   `json:"kind"`
	Rev    byte   `json:"rev"`
	Item   uint16 `json:"item"`
	Offset uint16 `json:"offset"`
	Hex    string `json:"hex"`
}

type goldenSongAnswer struct {
	Kind   byte     `json:"kind"`
	Status byte     `json:"status"`
	Rev    byte     `json:"rev"`
	Item   uint16   `json:"item"`
	Offset uint16   `json:"offset"`
	Total  uint16   `json:"total"`
	Rows   [][2]int `json:"rows"`
	Bytes  []int    `json:"bytes"`
}

func (a goldenSongAnswer) list() List {
	l := List{Kind: a.Kind, Status: a.Status, Rev: a.Rev, Item: a.Item, Offset: a.Offset, Total: a.Total}
	for _, r := range a.Rows {
		l.SongCovers = append(l.SongCovers, SongCover{File: byte(r[0]), Cell: byte(r[1])})
	}
	return l
}

func loadSongCoversGolden(t *testing.T) songCoversGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g songCoversGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.SongCovers.Answer.Bytes) == 0 {
		t.Fatal("golden.json has no songCovers section")
	}
	return g
}

func TestSongCoversGolden(t *testing.T) {
	if ListSongCovers != 9 || ListSearchSongCovers != 10 || MaxSongCoverRows != 30 || CellWhole != 255 {
		t.Fatalf("song covers constants: %d %d %d %d", ListSongCovers, ListSearchSongCovers, MaxSongCoverRows, CellWhole)
	}
	g := loadSongCoversGolden(t).SongCovers
	for _, r := range []goldenListRequest{g.Request, g.SearchRequest} {
		raw, _ := hex.DecodeString(r.Hex)
		slot, req, err := ParseListRequest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if slot != r.Slot || req != (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset}) {
			t.Fatalf("got slot %d %+v", slot, req)
		}
	}
	for name, a := range map[string]goldenSongAnswer{"answer": g.Answer, "answerNone": g.AnswerNone, "answerStale": g.AnswerStale} {
		if got, want := EncodeList(a.list()), toBytes(a.Bytes); !bytes.Equal(got, want) {
			t.Errorf("%s: got % d\nwant % d", name, got, want)
		}
	}
	// A status other than OK sends no rows even when some are given.
	loading := g.Answer.list()
	loading.Status = ListLoading
	if got := EncodeList(loading); got[9] != 0 || len(got) != 10 {
		t.Fatalf("loading answer sent rows: % d", got)
	}
	// The 31st row is dropped.
	wire := toBytes(g.TooMany.Bytes)
	l := List{Kind: ListSongCovers, Rev: wire[2], Item: 3}
	for i := 10; i+1 < len(wire); i += 2 {
		l.SongCovers = append(l.SongCovers, SongCover{File: wire[i], Cell: wire[i+1]})
	}
	if len(l.SongCovers) != MaxSongCoverRows+1 {
		t.Fatalf("golden holds %d rows", len(l.SongCovers))
	}
	got := EncodeList(l)
	if got[9] != MaxSongCoverRows || len(got) != 10+2*MaxSongCoverRows || !bytes.Equal(got[10:], wire[10:10+2*MaxSongCoverRows]) {
		t.Fatalf("cap: % d", got)
	}
}

func TestSongCoverAnswerShapes(t *testing.T) {
	a := SongCoverAnswer{Status: ListOK, Rev: 1, Item: 2, Offset: 3, Pending: 4,
		Rows: []SongPicture{{Key: "k", Cell: []byte{1}}, {}}}
	c := CoverAnswer{Keys: []string{"a", ""}}
	l := List{IndexKeys: []string{"x"}}
	if len(a.Rows) != 2 || len(c.Keys) != 2 || len(l.IndexKeys) != 1 {
		t.Fatal("shapes")
	}
}

func TestParseListRequestKindRange(t *testing.T) {
	for kind, ok := range map[byte]bool{ListSearchTrackID: true, ListSongCovers: true, ListSearchSongCovers: true, 11: false, 255: false} {
		raw := []byte{0, 0, 0, 1, kind, 7, 0, 3, 0, 30}
		if _, req, err := ParseListRequest(raw); (err == nil) != ok || (ok && req.Kind != kind) {
			t.Errorf("kind %d: err %v, want ok %v", kind, err, ok)
		}
	}
	for _, h := range loadSongCoversGolden(t).SongCovers.RequestRejects {
		raw, _ := hex.DecodeString(h)
		if _, _, err := ParseListRequest(raw); err == nil {
			t.Errorf("%q parsed, want an error", h)
		}
	}
}

type rowPlacesGolden struct {
	RowPlaces struct {
		Request           goldenListRequest `json:"request"`
		SearchRequest     goldenListRequest `json:"searchRequest"`
		IndexRequest      goldenListRequest `json:"indexRequest"`
		SearchRowsRequest goldenListRequest `json:"searchRowsRequest"`
		Answer            goldenSongAnswer  `json:"answer"`
		SearchAnswer      goldenSongAnswer  `json:"searchAnswer"`
		AnswerNone        goldenSongAnswer  `json:"answerNone"`
		AnswerStale       goldenSongAnswer  `json:"answerStale"`
		OldForm           struct {
			Kind   byte   `json:"kind"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Total  uint16 `json:"total"`
			Rows   []int  `json:"rows"`
			Bytes  []int  `json:"bytes"`
		} `json:"oldForm"`
		TooMany struct {
			Bytes []int `json:"bytes"`
		} `json:"tooMany"`
	} `json:"rowPlaces"`
}

func loadRowPlacesGolden(t *testing.T) rowPlacesGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g rowPlacesGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.RowPlaces.Answer.Bytes) == 0 {
		t.Fatal("golden.json has no rowPlaces section")
	}
	return g
}

func TestRowPlacesGoldenRequests(t *testing.T) {
	if RowPlaces != 1 || NoRowArt != 2 || SearchWithCovers != 1 {
		t.Fatalf("flags: %d %d %d", RowPlaces, NoRowArt, SearchWithCovers)
	}
	g := loadRowPlacesGolden(t).RowPlaces
	for name, r := range map[string]goldenListRequest{
		"request": g.Request, "searchRequest": g.SearchRequest,
		"indexRequest": g.IndexRequest, "searchRowsRequest": g.SearchRowsRequest,
	} {
		raw, err := hex.DecodeString(r.Hex)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		slot, req, err := ParseListRequest(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if slot != r.Slot || req != (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset}) {
			t.Errorf("%s: got slot %d %+v", name, slot, req)
		}
	}
	if g.Request.Item != RowPlaces || g.SearchRequest.Item != RowPlaces ||
		g.IndexRequest.Item != NoRowArt || g.SearchRowsRequest.Item != NoRowArt {
		t.Fatal("golden requests do not carry the flags")
	}
}

func TestRowPlacesGoldenAnswers(t *testing.T) {
	g := loadRowPlacesGolden(t).RowPlaces
	for name, a := range map[string]goldenSongAnswer{
		"answer": g.Answer, "searchAnswer": g.SearchAnswer,
		"answerNone": g.AnswerNone, "answerStale": g.AnswerStale,
	} {
		if a.Item != RowPlaces {
			t.Fatalf("%s: golden item %d", name, a.Item)
		}
		if got, want := EncodeList(a.list()), toBytes(a.Bytes); !bytes.Equal(got, want) {
			t.Errorf("%s: got % d\nwant % d", name, got, want)
		}
	}
	if g.Answer.Kind != ListCovers || g.SearchAnswer.Kind != ListSearchCovers {
		t.Fatalf("golden kinds %d %d", g.Answer.Kind, g.SearchAnswer.Kind)
	}
}

func TestEncodeListCoversWithItemZeroIsOneBytePerRow(t *testing.T) {
	o := loadRowPlacesGolden(t).RowPlaces.OldForm
	l := List{Kind: o.Kind, Rev: o.Rev, Item: o.Item, Offset: o.Offset, Total: o.Total}
	for _, f := range o.Rows {
		l.Covers = append(l.Covers, byte(f))
	}
	if got, want := EncodeList(l), toBytes(o.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	// Any item other than RowPlaces is still the old form.
	l.Item = 3
	if got := EncodeList(l); len(got) != 10+len(o.Rows) {
		t.Fatalf("item %d: got % d", l.Item, got)
	}
}

func TestEncodeListRowPlacesSendsAtMostThirtyRows(t *testing.T) {
	wire := toBytes(loadRowPlacesGolden(t).RowPlaces.TooMany.Bytes)
	for _, kind := range []byte{ListCovers, ListSearchCovers} {
		l := List{Kind: kind, Rev: wire[2], Item: RowPlaces}
		for i := 10; i+1 < len(wire); i += 2 {
			l.SongCovers = append(l.SongCovers, SongCover{File: wire[i], Cell: wire[i+1]})
		}
		if len(l.SongCovers) != MaxCoverRows+1 {
			t.Fatalf("golden holds %d rows", len(l.SongCovers))
		}
		got := EncodeList(l)
		if got[9] != MaxCoverRows || len(got) != 10+2*MaxCoverRows || !bytes.Equal(got[10:], wire[10:10+2*MaxCoverRows]) {
			t.Fatalf("kind %d cap: % d", kind, got)
		}
	}
}

type noHoldGolden struct {
	ListRequestNoHold struct {
		Slot    uint32   `json:"slot"`
		Kind    byte     `json:"kind"`
		Rev     byte     `json:"rev"`
		Item    uint16   `json:"item"`
		Offset  uint16   `json:"offset"`
		Hex     string   `json:"hex"`
		Rejects []string `json:"rejects"`
	} `json:"listRequestNoHold"`
}

func TestParseListRequestNoHold(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g noHoldGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	r := g.ListRequestNoHold
	payload, err := hex.DecodeString(r.Hex)
	if err != nil || r.Hex == "" {
		t.Fatalf("golden hex %q: %v", r.Hex, err)
	}
	slot, req, err := ParseListRequest(payload)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset, NoHold: true}); slot != r.Slot || req != want {
		t.Fatalf("got slot %d %+v, want %+v", slot, req, want)
	}
	for kind := ListIndex; kind <= ListSearchSongCovers; kind++ {
		for _, flag := range []bool{false, true} {
			k := kind
			if flag {
				k |= ListNoHold
			}
			_, got, err := ParseListRequest([]byte{0, 0, 0, 1, k, 7, 0, 3, 0, 30})
			if err != nil || got.Kind != kind || got.NoHold != flag {
				t.Errorf("kind byte %#x: %+v, %v; want kind %d noHold %v", k, got, err, kind, flag)
			}
		}
	}
	for _, h := range r.Rejects {
		raw, _ := hex.DecodeString(h)
		if _, _, err := ParseListRequest(raw); err == nil {
			t.Errorf("%q parsed, want an error", h)
		}
	}
	if _, _, err := ParseListRequest([]byte{0, 0, 0, 1, ListNoHold | 11, 7, 0, 3, 0, 30}); err == nil {
		t.Error("flagged kind 11 accepted")
	}
}
