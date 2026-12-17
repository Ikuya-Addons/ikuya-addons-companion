package link

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/color"
	"os"
	"strings"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

type stripGolden struct {
	Strip []struct {
		Name  string   `json:"name"`
		Bytes string   `json:"bytes"`
		Cells [][3]int `json:"cells"`
	} `json:"strip"`
	Frames []struct {
		Name    string   `json:"name"`
		MsgType byte     `json:"msgType"`
		Payload string   `json:"payload"`
		Frames  []string `json:"frames"`
	} `json:"frames"`
	Nonces []struct {
		Value uint32 `json:"value"`
		Hex   string `json:"hex"`
	} `json:"nonces"`
}

func loadStripGolden(t *testing.T) stripGolden {
	t.Helper()
	raw, err := os.ReadFile("../protocol/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g stripGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func hx(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pixelsFromBytes lays bytes out as the addon does: byte i is channel i%3 of
// cell i/3, zero-padded to the whole strip.
func pixelsFromBytes(b []byte) []color.RGBA {
	px := make([]color.RGBA, StripCells)
	pad := make([]byte, StripBytes)
	copy(pad, b)
	for c := range px {
		px[c] = color.RGBA{R: pad[c*3], G: pad[c*3+1], B: pad[c*3+2], A: 255}
	}
	return px
}

func TestStripBytesMatchGolden(t *testing.T) {
	for _, c := range loadStripGolden(t).Strip {
		t.Run(c.Name, func(t *testing.T) {
			// Build pixels from the golden CELLS, and check they flatten to the
			// golden BYTES: pins the mapping from the cell side.
			px := make([]color.RGBA, StripCells)
			for i, cell := range c.Cells {
				px[i] = color.RGBA{R: uint8(cell[0]), G: uint8(cell[1]), B: uint8(cell[2]), A: 255}
			}
			got := stripBytes(px)
			want := hx(t, c.Bytes)
			if string(got[:len(want)]) != string(want) {
				t.Fatalf("bytes = %x, golden %x", got[:len(want)], want)
			}
			for _, b := range got[len(want):] {
				if b != 0 {
					t.Fatal("remainder not zero")
				}
			}
		})
	}
}

func TestDecodeStripGoldenFrames(t *testing.T) {
	n := 0
	for _, c := range loadStripGolden(t).Frames {
		if len(c.Frames) != 1 || len(hx(t, c.Frames[0])) > StripBytes {
			continue // multi-chunk or too big for one strip frame
		}
		n++
		t.Run(c.Name, func(t *testing.T) {
			mt, payload, err := decodeStrip(pixelsFromBytes(hx(t, c.Frames[0])))
			if err != nil {
				t.Fatal(err)
			}
			if mt != c.MsgType || hex.EncodeToString(payload) != c.Payload {
				t.Fatalf("got type %d payload %x", mt, payload)
			}
		})
	}
	if n < 3 {
		t.Fatalf("only %d golden frames fit a strip", n)
	}
}

func TestDecodeStripHelloNonce(t *testing.T) {
	for _, nc := range loadStripGolden(t).Nonces {
		token := ^nc.Value // any distinct value: the hello carries both
		p := []byte{byte(nc.Value >> 24), byte(nc.Value >> 16), byte(nc.Value >> 8), byte(nc.Value),
			byte(token >> 24), byte(token >> 16), byte(token >> 8), byte(token)}
		f := protocol.Encode(protocol.MsgHello, 0, p)[0]
		mt, payload, err := decodeStrip(pixelsFromBytes(f))
		if err != nil || mt != protocol.MsgHello {
			t.Fatalf("%v %d", err, mt)
		}
		got, gotToken, err := ParseHello(payload)
		if err != nil {
			t.Fatal(err)
		}
		if gotToken != token {
			t.Fatalf("token %d, want %d", gotToken, token)
		}
		if got != nc.Value || NonceString(got) != nc.Hex {
			t.Fatalf("nonce %d (%s), want %d (%s)", got, NonceString(got), nc.Value, nc.Hex)
		}
	}
	for _, bad := range [][]byte{{1, 2, 3}, {1, 2, 3, 4}, make([]byte, 9)} {
		if _, _, err := ParseHello(bad); err == nil {
			t.Fatalf("%d-byte hello accepted", len(bad))
		}
	}
}

func TestDecodeStripIdle(t *testing.T) {
	_, _, err := decodeStrip(pixelsFromBytes(nil))
	if !errors.Is(err, ErrIdle) {
		t.Fatalf("err = %v, want ErrIdle", err)
	}
	// black with one level of capture noise is still idle
	px := pixelsFromBytes(nil)
	px[3].G, px[10].B = 1, 1
	if _, _, err := decodeStrip(px); !errors.Is(err, ErrIdle) {
		t.Fatalf("noisy black: %v", err)
	}
}

func TestDecodeStripOffByOneIsCRCError(t *testing.T) {
	// The encoder uses all 256 levels per channel, so there is no redundancy
	// to correct noise with: an off-by-one must be DETECTED, never accepted.
	px := pixelsFromBytes(hx(t, "574601010001012af8"))
	px[3].R++ // a padding cell, but not in the frame: must still be fine
	if _, _, err := decodeStrip(px); err != nil {
		t.Fatalf("noise in padding rejected: %v", err)
	}
	px = pixelsFromBytes(hx(t, "574601010001012af8"))
	px[0].B++ // byte 2 is the message type
	_, _, err := decodeStrip(px)
	if err == nil || errors.Is(err, ErrIdle) {
		t.Fatalf("corrupted frame accepted or called idle: %v", err)
	}
}

func TestDecodeStripWrongCRC(t *testing.T) {
	_, _, err := decodeStrip(pixelsFromBytes(hx(t, "574601010001012af9")))
	if err == nil || !strings.Contains(err.Error(), "crc") {
		t.Fatalf("err = %v", err)
	}
}

func TestDecodeStripRejects(t *testing.T) {
	if _, _, err := decodeStrip(make([]color.RGBA, 5)); err == nil || errors.Is(err, ErrIdle) {
		t.Fatalf("wrong cell count: %v", err)
	}
	// non-zero garbage with bad magic
	if _, _, err := decodeStrip(pixelsFromBytes([]byte{9, 9, 9, 9, 9, 9, 9, 9})); err == nil || !strings.Contains(err.Error(), "magic") {
		t.Fatalf("bad magic: %v", err)
	}
	// length claims more than the strip holds
	b := hx(t, "574601010001ff")
	if _, _, err := decodeStrip(pixelsFromBytes(b)); err == nil || !strings.Contains(err.Error(), "length") {
		t.Fatalf("overlong: %v", err)
	}
	// multi-chunk frames are not carried by the strip
	mc := []byte{0x57, 0x46, 2, 3, 0, 2, 0}
	mc = append(mc, protocol.CRC8(mc))
	if _, _, err := decodeStrip(pixelsFromBytes(mc)); err == nil || !strings.Contains(err.Error(), "chunk") {
		t.Fatalf("multi-chunk: %v", err)
	}
}

// decodeStrip is DecodeStripMessage without the seq.
func decodeStrip(pixels []color.RGBA) (msgType byte, payload []byte, err error) {
	m, err := DecodeStripMessage(pixels)
	return m.Type, m.Payload, err
}

// An idle strip is nearly every frame, so decoding it allocates nothing.
func TestDecodeStripIdleAllocatesNothing(t *testing.T) {
	px := make([]color.RGBA, StripCells)
	px[3] = color.RGBA{R: idleNoise, G: 1}
	if n := testing.AllocsPerRun(100, func() {
		if _, err := DecodeStripMessage(px); !errors.Is(err, ErrIdle) {
			t.Fatalf("got %v", err)
		}
	}); n != 0 {
		t.Fatalf("%v allocations for an idle strip", n)
	}
}
