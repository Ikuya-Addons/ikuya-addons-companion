package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestEncodeStateCoArtistsGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		CoArtists struct {
			Text     string `json:"text"`
			MaxBytes int    `json:"maxBytes"`
			State    []int  `json:"state"`
		} `json:"coArtists"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if g.CoArtists.Text == "" {
		t.Fatal("golden.json has no coArtists section")
	}
	if MaxCoArtistBytes != g.CoArtists.MaxBytes {
		t.Fatalf("MaxCoArtistBytes %d, golden %d", MaxCoArtistBytes, g.CoArtists.MaxBytes)
	}
	s := stateGoldenState(t)
	plain := EncodeState(s)
	s.CoArtists = g.CoArtists.Text
	got := EncodeState(s)
	if want := toBytes(g.CoArtists.State); !bytes.Equal(got, want) {
		t.Fatalf("got % d\nwant % d", got, want)
	}
	if !bytes.HasPrefix(got, plain) || got[len(plain)] != 0x1C {
		t.Fatal("the co-artists must be the tag 0x1C and a string after the plain state")
	}

	s.CoArtists = strings.Repeat("é", 100)
	long := EncodeState(s)[len(plain):]
	if n := int(long[1])<<8 | int(long[2]); n > MaxCoArtistBytes || n != len(long)-3 || !strings.HasSuffix(string(long[3:]), ellipsis) {
		t.Fatalf("a long value must be clipped to %d bytes: %d", MaxCoArtistBytes, n)
	}

	s.CoArtists = ""
	if got := EncodeState(s); !bytes.Equal(got, plain) {
		t.Fatalf("empty must write nothing: % d", got)
	}
}
