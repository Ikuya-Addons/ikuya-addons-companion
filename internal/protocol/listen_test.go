package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

type listenGolden struct {
	Listen struct {
		TrackID      string `json:"trackId"`
		CanPlayTrack bool   `json:"canPlayTrack"`
		StateBytes   []int  `json:"stateBytes"`
		Commands     []struct {
			Name       string `json:"name"`
			ID         byte   `json:"id"`
			TrackID    string `json:"trackId"`
			PositionMs uint32 `json:"positionMs"`
			Hex        string `json:"hex"`
		} `json:"commands"`
		CommandRejects  []string `json:"commandRejects"`
		InvalidTrackIDs []string `json:"invalidTrackIds"`
		Request         struct {
			Slot   uint32 `json:"slot"`
			Kind   byte   `json:"kind"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Hex    string `json:"hex"`
		} `json:"request"`
		Answer struct {
			Rev     byte   `json:"rev"`
			Item    uint16 `json:"item"`
			Offset  uint16 `json:"offset"`
			Total   uint16 `json:"total"`
			TrackID string `json:"trackId"`
			Bytes   []int  `json:"bytes"`
		} `json:"answer"`
		AnswerNone struct {
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Total  uint16 `json:"total"`
			Bytes  []int  `json:"bytes"`
		} `json:"answerNone"`
		AnswerLoading struct {
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Total  uint16 `json:"total"`
			Bytes  []int  `json:"bytes"`
		} `json:"answerLoading"`
		SearchRequest struct {
			Slot   uint32 `json:"slot"`
			Kind   byte   `json:"kind"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Hex    string `json:"hex"`
		} `json:"searchRequest"`
		SearchAnswer struct {
			Rev     byte   `json:"rev"`
			Item    uint16 `json:"item"`
			Offset  uint16 `json:"offset"`
			Total   uint16 `json:"total"`
			TrackID string `json:"trackId"`
			Bytes   []int  `json:"bytes"`
		} `json:"searchAnswer"`
		SearchAnswerNone struct {
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Total  uint16 `json:"total"`
			Bytes  []int  `json:"bytes"`
		} `json:"searchAnswerNone"`
	} `json:"listen"`
}

func loadListenGolden(t *testing.T) listenGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g listenGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if g.Listen.TrackID == "" || len(g.Listen.Commands) == 0 {
		t.Fatal("golden.json has no listen section")
	}
	return g
}

func TestListenConstants(t *testing.T) {
	if CmdPlayTrack != 0x0A || CmdQueueTrack != 0x0B || ListTrackID != 3 || MaxTrackIDBytes != 22 {
		t.Fatal("listen-along ids changed")
	}
}

func TestEncodeStateTrackIDGolden(t *testing.T) {
	g := loadListenGolden(t).Listen
	s := stateGoldenState(t)
	s.TrackID, s.CanPlayTrack = g.TrackID, g.CanPlayTrack
	want := toBytes(g.StateBytes)
	if got := EncodeState(s); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	// Both tags are written only when set.
	plain := EncodeState(stateGoldenState(t))
	if len(plain) != len(want)-(3+len(g.TrackID))-2 {
		t.Fatalf("empty trackId and false canPlayTrack must write nothing: %d vs %d bytes", len(plain), len(want))
	}
	s.CanPlayTrack = false
	if got := EncodeState(s); len(got) != len(want)-2 {
		t.Fatalf("canPlayTrack false must not be written: % d", got)
	}
}

func TestListenCommandGolden(t *testing.T) {
	for _, c := range loadListenGolden(t).Listen.Commands {
		want, err := hex.DecodeString(c.Hex)
		if err != nil {
			t.Fatal(err)
		}
		cmd := Command{ID: c.ID, TrackID: c.TrackID, PositionMs: c.PositionMs}
		if got := EncodeCommand(cmd); !bytes.Equal(got, want) {
			t.Errorf("%s: encode got %x want %x", c.Name, got, want)
		}
		back, err := ParseCommand(want)
		if err != nil || back != cmd {
			t.Errorf("%s: parse got %+v, %v", c.Name, back, err)
		}
	}
	for _, h := range loadListenGolden(t).Listen.CommandRejects {
		raw, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := ParseCommand(raw); err == nil {
			t.Errorf("%q parsed as %+v, want an error", h, c)
		}
	}
}

func TestValidTrackID(t *testing.T) {
	g := loadListenGolden(t).Listen
	if !ValidTrackID(g.TrackID) {
		t.Errorf("%q rejected", g.TrackID)
	}
	for _, s := range g.InvalidTrackIDs {
		if ValidTrackID(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestListTrackIDRequestGolden(t *testing.T) {
	r := loadListenGolden(t).Listen.Request
	raw, _ := hex.DecodeString(r.Hex)
	slot, req, err := ParseListRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if slot != r.Slot || req != (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset}) || req.Kind != ListTrackID {
		t.Fatalf("got slot %d %+v", slot, req)
	}
}

func TestEncodeListTrackIDGolden(t *testing.T) {
	g := loadListenGolden(t).Listen
	got := EncodeList(List{Kind: ListTrackID, Status: ListOK, Rev: g.Answer.Rev, Item: g.Answer.Item,
		Offset: g.Answer.Offset, Total: g.Answer.Total, TrackID: g.Answer.TrackID})
	if want := toBytes(g.Answer.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("answer got % d\nwant % d", got, want)
	}
	n := g.AnswerNone
	got = EncodeList(List{Kind: ListTrackID, Status: ListOK, Rev: n.Rev, Item: n.Item, Offset: n.Offset, Total: n.Total})
	if want := toBytes(n.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("empty answer got % d\nwant % d", got, want)
	}
	l := g.AnswerLoading
	got = EncodeList(List{Kind: ListTrackID, Status: ListLoading, Rev: l.Rev, Item: l.Item, Offset: l.Offset,
		Total: l.Total, TrackID: g.Answer.TrackID})
	if want := toBytes(l.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("loading answer got % d\nwant % d", got, want)
	}
}

func TestListSearchTrackIDGolden(t *testing.T) {
	g := loadListenGolden(t).Listen
	if ListSearchTrackID != 8 {
		t.Fatalf("kind %d", ListSearchTrackID)
	}
	r := g.SearchRequest
	raw, _ := hex.DecodeString(r.Hex)
	slot, req, err := ParseListRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if slot != r.Slot || req != (ListRequest{Kind: r.Kind, Rev: r.Rev, Item: r.Item, Offset: r.Offset}) || req.Kind != ListSearchTrackID {
		t.Fatalf("got slot %d %+v", slot, req)
	}
	raw[4] = ListSearchSongCovers + 1
	if _, _, err := ParseListRequest(raw); err == nil {
		t.Fatal("kind 11 accepted")
	}
	a := g.SearchAnswer
	got := EncodeList(List{Kind: ListSearchTrackID, Status: ListOK, Rev: a.Rev, Item: a.Item,
		Offset: a.Offset, Total: a.Total, TrackID: a.TrackID})
	if want := toBytes(a.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("answer got % d\nwant % d", got, want)
	}
	n := g.SearchAnswerNone
	got = EncodeList(List{Kind: ListSearchTrackID, Status: ListOK, Rev: n.Rev, Item: n.Item, Offset: n.Offset, Total: n.Total})
	if want := toBytes(n.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("empty answer got % d\nwant % d", got, want)
	}
}
