package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type goldenFile struct {
	Constants struct {
		BitsPerGeneration int    `json:"bitsPerGeneration"`
		FrameBytes        int    `json:"frameBytes"`
		ChunkPayloadBytes int    `json:"chunkPayloadBytes"`
		Magic             string `json:"magic"`
		CRC8Check         int    `json:"crc8_123456789"`
		HeaderBytes       int    `json:"headerBytes"`
		HeaderBits        int    `json:"headerBits"`
		StripCells        int    `json:"stripCells"`
	} `json:"constants"`
	Rejects []struct {
		Name   string   `json:"name"`
		Reason string   `json:"reason"`
		Frames []string `json:"frames"`
	} `json:"rejects"`
	Frames []struct {
		Name    string   `json:"name"`
		MsgType byte     `json:"msgType"`
		Seq     uint8    `json:"seq"`
		Payload string   `json:"payload"`
		Frames  []string `json:"frames"`
	} `json:"frames"`
	Strip []struct {
		Name  string   `json:"name"`
		Bytes string   `json:"bytes"`
		Cells [][3]int `json:"cells"`
	} `json:"strip"`
}

func loadGolden(t *testing.T) goldenFile {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGoldenVectors(t *testing.T) {
	g := loadGolden(t)
	if len(g.Frames) < 6 {
		t.Fatalf("want at least 6 frame cases, have %d", len(g.Frames))
	}
	for _, c := range g.Frames {
		t.Run(c.Name, func(t *testing.T) {
			payload := mustHex(t, c.Payload)
			got := Encode(c.MsgType, c.Seq, payload)
			if len(got) != len(c.Frames) {
				t.Fatalf("Encode gave %d frames, golden has %d", len(got), len(c.Frames))
			}
			for i, f := range got {
				if want := mustHex(t, c.Frames[i]); !bytes.Equal(f, want) {
					t.Fatalf("frame %d = %x, golden %x", i, []byte(f), want)
				}
			}
			mt, seq, back, err := Decode(got)
			if err != nil {
				t.Fatal(err)
			}
			if mt != c.MsgType || seq != c.Seq || !bytes.Equal(back, payload) {
				t.Fatalf("round trip = %d %d %x, want %d %d %x", mt, seq, back, c.MsgType, c.Seq, payload)
			}
		})
	}
}

func TestGoldenConstants(t *testing.T) {
	g := loadGolden(t)
	if g.Constants.BitsPerGeneration != BitsPerGeneration || g.Constants.FrameBytes != FrameBytes ||
		g.Constants.ChunkPayloadBytes != MaxChunkPayload ||
		g.Constants.HeaderBytes != HeaderBytes || g.Constants.HeaderBits != HeaderBits || g.Constants.StripCells != 24 {
		t.Fatalf("golden constants disagree with Go: %+v", g.Constants)
	}
	if !bytes.Equal(mustHex(t, g.Constants.Magic), []byte{Magic0, Magic1}) {
		t.Fatal("magic differs")
	}
	if int(CRC8([]byte("123456789"))) != g.Constants.CRC8Check || g.Constants.CRC8Check != 0xF4 {
		t.Fatal("CRC8 check value differs")
	}
}

// The strip section is consumed by later tasks; here we only prove it is
// self-consistent so a typo cannot reach them.
func TestGoldenStripSelfConsistent(t *testing.T) {
	g := loadGolden(t)
	if len(g.Strip) < 4 {
		t.Fatalf("want at least 4 strip cases, have %d", len(g.Strip))
	}
	for _, c := range g.Strip {
		b := mustHex(t, c.Bytes)
		if len(b) != 3*len(c.Cells) {
			t.Fatalf("%s: %d bytes vs %d cells", c.Name, len(b), len(c.Cells))
		}
		for i, cell := range c.Cells {
			for ch := 0; ch < 3; ch++ {
				if int(b[3*i+ch]) != cell[ch] {
					t.Fatalf("%s: cell %d channel %d mismatch", c.Name, i, ch)
				}
			}
		}
	}
}

func TestGoldenRejects(t *testing.T) {
	g := loadGolden(t)
	if len(g.Rejects) < 9 {
		t.Fatalf("want at least 9 reject cases, have %d", len(g.Rejects))
	}
	for _, c := range g.Rejects {
		var frames []Frame
		for _, h := range c.Frames {
			frames = append(frames, mustHex(t, h))
		}
		_, _, _, err := Decode(frames)
		if err == nil {
			t.Errorf("%s: want error", c.Name)
		} else if c.Reason == "" || !strings.Contains(err.Error(), c.Reason) {
			t.Errorf("%s: error %q does not name %q", c.Name, err, c.Reason)
		}
	}
}

func TestDecodeHeader(t *testing.T) {
	f := Encode(MsgState, 9, []byte("abc"))[0]
	h, err := DecodeHeader(f[:HeaderBytes])
	if err != nil || h.MsgType != MsgState || h.Seq != 9 || h.Index != 0 || h.Count != 1 || h.Length != 3 {
		t.Fatalf("header = %+v, %v", h, err)
	}
	if _, err := DecodeHeader(f[:HeaderBytes-1]); err == nil {
		t.Fatal("short header must fail")
	}
}

func TestDecodeRejects(t *testing.T) {
	good := Encode(MsgState, 9, make([]byte, 3*MaxChunkPayload))
	clone := func() []Frame {
		out := make([]Frame, len(good))
		for i, f := range good {
			out[i] = append(Frame(nil), f...)
		}
		return out
	}
	cases := map[string]func() []Frame{
		"no frames":    func() []Frame { return nil },
		"missing":      func() []Frame { return clone()[:2] },
		"out of order": func() []Frame { c := clone(); c[0], c[1] = c[1], c[0]; return c },
		"bad crc":      func() []Frame { c := clone(); c[1][HeaderBytes] ^= 0x01; return c },
		"bad magic":    func() []Frame { c := clone(); c[0][0] = 0; return c },
		"too short":    func() []Frame { c := clone(); c[0] = c[0][:HeaderBytes]; return c },
		"too long":     func() []Frame { c := clone(); c[0] = append(c[0], 0); return c },
		"mixed seq": func() []Frame {
			c := clone()
			c[2] = Encode(MsgState, 10, make([]byte, 3*MaxChunkPayload))[2]
			return c
		},
		"extra frame": func() []Frame { c := clone(); return append(c, c[0]) },
	}
	for name, mk := range cases {
		if _, _, _, err := Decode(mk()); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestEncodeTooLarge(t *testing.T) {
	if Encode(MsgState, 0, make([]byte, MaxChunks*MaxChunkPayload+1)) != nil {
		t.Fatal("oversize payload must yield nil")
	}
}
