package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type lyricsGolden struct {
	Lyrics struct {
		LyricsRev byte  `json:"lyricsRev"`
		LineBytes int   `json:"lineBytes"`
		MaxRows   int   `json:"maxRows"`
		MaxLines  int   `json:"maxLines"`
		StateRev  []int `json:"stateRev"`
		Request   struct {
			Slot   uint32 `json:"slot"`
			Kind   byte   `json:"kind"`
			Rev    byte   `json:"rev"`
			Item   uint16 `json:"item"`
			Offset uint16 `json:"offset"`
			Hex    string `json:"hex"`
		} `json:"request"`
		Answer struct {
			Rev    byte  `json:"rev"`
			Item   int   `json:"item"`
			Offset int   `json:"offset"`
			Total  int   `json:"total"`
			Bytes  []int `json:"bytes"`
			Lines  []struct {
				TimeMs uint32 `json:"timeMs"`
				Text   string `json:"text"`
			} `json:"lines"`
		} `json:"answer"`
		NoLyricsAnswer struct {
			Rev   byte  `json:"rev"`
			Bytes []int `json:"bytes"`
		} `json:"noLyricsAnswer"`
		LoadingAnswer struct {
			Rev   byte  `json:"rev"`
			Bytes []int `json:"bytes"`
		} `json:"loadingAnswer"`
		StaleAnswer struct {
			Rev   byte  `json:"rev"`
			Bytes []int `json:"bytes"`
		} `json:"staleAnswer"`
		NoneAnswer struct {
			Bytes []int `json:"bytes"`
		} `json:"noneAnswer"`
		FailedAnswer struct {
			Rev    byte   `json:"rev"`
			Offset uint16 `json:"offset"`
			Bytes  []int  `json:"bytes"`
		} `json:"failedAnswer"`
	} `json:"lyrics"`
}

func loadLyricsGolden(t *testing.T) lyricsGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g lyricsGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Lyrics.Answer.Lines) == 0 {
		t.Fatal("golden.json has no lyrics section")
	}
	return g
}

func TestLyricsConstants(t *testing.T) {
	g := loadLyricsGolden(t).Lyrics
	if ListLyrics != 7 {
		t.Fatal("the lyrics list kind changed")
	}
	if MaxLyricRows != g.MaxRows || LyricLineBytes != g.LineBytes || MaxLyricLines != g.MaxLines {
		t.Fatalf("constants %d %d %d, golden %d %d %d", MaxLyricRows, LyricLineBytes, MaxLyricLines, g.MaxRows, g.LineBytes, g.MaxLines)
	}
}

func TestEncodeStateLyricsRevGolden(t *testing.T) {
	g := loadLyricsGolden(t).Lyrics
	s := stateGoldenState(t)
	plain := EncodeState(s)
	s.LyricsRev = g.LyricsRev
	got := EncodeState(s)
	if want := toBytes(g.StateRev); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	if !bytes.HasPrefix(got, plain) || !bytes.Equal(got[len(plain):], []byte{0x1B, g.LyricsRev}) {
		t.Fatal("the lyrics revision must be the tag 0x1B and one byte after the plain state")
	}
	s.LyricsRev = 0
	if got := EncodeState(s); !bytes.Equal(got, plain) {
		t.Fatalf("0 must write nothing: % d", got)
	}
}

func TestLyricsRequestGolden(t *testing.T) {
	g := loadLyricsGolden(t).Lyrics.Request
	raw, err := hex.DecodeString(g.Hex)
	if err != nil {
		t.Fatal(err)
	}
	slot, req, err := ParseListRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := ListRequest{Kind: g.Kind, Rev: g.Rev, Item: g.Item, Offset: g.Offset}
	if slot != g.Slot || req != want || req.Kind != ListLyrics {
		t.Fatalf("got %d %+v, want %d %+v", slot, req, g.Slot, want)
	}
}

func TestEncodeListLyricsGolden(t *testing.T) {
	g := loadLyricsGolden(t).Lyrics
	a := g.Answer
	l := List{Kind: ListLyrics, Status: ListOK, Rev: a.Rev, Item: uint16(a.Item), Offset: uint16(a.Offset), Total: uint16(a.Total)}
	for _, r := range a.Lines {
		l.Lines = append(l.Lines, LyricLine{TimeMs: r.TimeMs, Text: r.Text})
	}
	if got, want := EncodeList(l), toBytes(a.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	// Total 0 is a final "no lyrics", and rows are sent only with ListOK.
	if got, want := EncodeList(List{Kind: ListLyrics, Rev: g.NoLyricsAnswer.Rev}), toBytes(g.NoLyricsAnswer.Bytes); !bytes.Equal(got, want) {
		t.Fatalf("no lyrics got % d\nwant % d", got, want)
	}
	lines := []LyricLine{{Text: "a"}}
	for _, c := range []struct {
		name string
		l    List
		want []int
	}{
		{"loading", List{Kind: ListLyrics, Status: ListLoading, Rev: g.LoadingAnswer.Rev, Lines: lines}, g.LoadingAnswer.Bytes},
		{"stale", List{Kind: ListLyrics, Status: ListStale, Rev: g.StaleAnswer.Rev, Lines: lines}, g.StaleAnswer.Bytes},
		{"none", List{Kind: ListLyrics, Status: ListNone, Lines: lines}, g.NoneAnswer.Bytes},
		{"failed", List{Kind: ListLyrics, Status: ListFailed, Rev: g.FailedAnswer.Rev, Offset: g.FailedAnswer.Offset, Lines: lines}, g.FailedAnswer.Bytes},
	} {
		if got := EncodeList(c.l); !bytes.Equal(got, toBytes(c.want)) {
			t.Errorf("%s: got % d\nwant % d", c.name, got, toBytes(c.want))
		}
	}
}

func TestEncodeListLyricsLimits(t *testing.T) {
	var lines []LyricLine
	for range MaxLyricRows + 5 {
		lines = append(lines, LyricLine{TimeMs: 1, Text: "x"})
	}
	got := EncodeList(List{Kind: ListLyrics, Status: ListOK, Total: 40, Lines: lines})
	if got[9] != MaxLyricRows {
		t.Fatalf("count %d, want %d", got[9], MaxLyricRows)
	}
	long := strings.Repeat("宇", 80) // 240 bytes
	got = EncodeList(List{Kind: ListLyrics, Status: ListOK, Total: 1, Lines: []LyricLine{{Text: long}}})
	n := int(got[14])<<8 | int(got[15])
	if n > LyricLineBytes || len(got) != 16+n {
		t.Fatalf("text is %d bytes in a %d byte answer", n, len(got))
	}
	text := string(got[16:])
	if !strings.HasSuffix(text, "…") || !strings.HasPrefix(text, "宇宇") {
		t.Fatalf("text %q", text)
	}
}

func TestParseListRequestKindBound(t *testing.T) {
	raw, _ := hex.DecodeString("123456780b0701020014")
	if _, _, err := ParseListRequest(raw); err == nil {
		t.Fatal("kind 11 parsed")
	}
}
