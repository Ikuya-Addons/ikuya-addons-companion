package link

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"testing"
)

// parsedFont is just enough of a TrueType reader to check what BuildFont wrote.
type parsedFont struct {
	tables map[string][]byte
	file   []byte
}

func parseFont(t *testing.T, b []byte) parsedFont {
	t.Helper()
	if len(b) < 12 {
		t.Fatal("font too short")
	}
	n := int(binary.BigEndian.Uint16(b[4:]))
	p := parsedFont{tables: map[string][]byte{}, file: b}
	for i := 0; i < n; i++ {
		e := b[12+16*i:]
		off, ln := binary.BigEndian.Uint32(e[8:]), binary.BigEndian.Uint32(e[12:])
		p.tables[string(e[:4])] = b[off : off+ln]
	}
	return p
}

// advance returns the advance width of glyph g.
func (p parsedFont) advance(g int) uint16 { return binary.BigEndian.Uint16(p.tables["hmtx"][4*g:]) }

// glyphFor resolves a code point through the format 4 cmap; 0 means unmapped.
func (p parsedFont) glyphFor(t *testing.T, cp uint16) int {
	t.Helper()
	cm := p.tables["cmap"]
	sub := cm[binary.BigEndian.Uint32(cm[8:]):]
	if binary.BigEndian.Uint16(sub) != 4 {
		t.Fatal("cmap subtable is not format 4")
	}
	segX2 := int(binary.BigEndian.Uint16(sub[6:]))
	ends, starts := sub[14:], sub[16+segX2:]
	deltas, ranges := sub[16+2*segX2:], sub[16+3*segX2:]
	for i := 0; i < segX2/2; i++ {
		end := binary.BigEndian.Uint16(ends[2*i:])
		if cp > end {
			continue
		}
		if cp < binary.BigEndian.Uint16(starts[2*i:]) {
			return 0
		}
		if binary.BigEndian.Uint16(ranges[2*i:]) != 0 {
			t.Fatal("idRangeOffset used; this reader does not support it")
		}
		return int(uint16(cp + binary.BigEndian.Uint16(deltas[2*i:])))
	}
	return 0
}

// fontData reads the data bytes back: data glyph i is U+E000+i, and its advance
// is (16+b)*16. It stops at the first unmapped code point.
func fontData(t *testing.T, font []byte) []byte {
	t.Helper()
	p := parseFont(t, font)
	out := []byte{}
	for i := 0; ; i++ {
		g := p.glyphFor(t, uint16(FontDataBase+i))
		if g == 0 {
			return out
		}
		a := p.advance(g)
		if a%16 != 0 || a < 256 || a > 4336 {
			t.Fatalf("data glyph %d advance %d is not a byte", i, a)
		}
		out = append(out, byte(a/16-16))
	}
}

func TestBuildFontChecksumAndAlignment(t *testing.T) {
	for _, n := range []int{0, 1, 7, 8, 271, 6400} {
		data := make([]byte, n)
		for i := range data {
			data[i] = byte(i * 7)
		}
		f := BuildFont(data)
		if len(f)%4 != 0 {
			t.Errorf("%d bytes of data: file length %d not 4-aligned", n, len(f))
		}
		// With head.checkSumAdjustment set, the whole-file sum is 0xB1B0AFBA.
		var sum uint32
		for i := 0; i+4 <= len(f); i += 4 {
			sum += binary.BigEndian.Uint32(f[i:])
		}
		if sum != 0xB1B0AFBA {
			t.Errorf("%d bytes of data: whole-file checksum %#x", n, sum)
		}
		// The whole-file sum cannot catch a wrong directory entry (the
		// adjustment absorbs it), so check every table against its own.
		tables := int(binary.BigEndian.Uint16(f[4:]))
		for i := 0; i < tables; i++ {
			e := f[12+16*i:]
			tag := string(e[:4])
			want := binary.BigEndian.Uint32(e[4:])
			off, length := binary.BigEndian.Uint32(e[8:]), binary.BigEndian.Uint32(e[12:])
			if off%4 != 0 || int(off+length) > len(f) {
				t.Fatalf("%d bytes of data: table %s at %d+%d is misplaced", n, tag, off, length)
			}
			body := append([]byte(nil), f[off:off+length]...)
			if tag == "head" {
				copy(body[8:12], []byte{0, 0, 0, 0}) // summed with the adjustment zeroed
			}
			for len(body)%4 != 0 {
				body = append(body, 0)
			}
			var got uint32
			for j := 0; j < len(body); j += 4 {
				got += binary.BigEndian.Uint32(body[j:])
			}
			if got != want {
				t.Errorf("%d bytes of data: table %s checksum %#x, directory says %#x", n, tag, got, want)
			}
		}
	}
}

func TestBuildFontAdvancesMatchGolden(t *testing.T) {
	raw, err := os.ReadFile("../protocol/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Slots struct {
			Advances []struct {
				Byte  int    `json:"byte"`
				Units uint16 `json:"units"`
			} `json:"advances"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Slots.Advances) < 3 {
		t.Fatal("too few golden advances")
	}
	for _, c := range g.Slots.Advances {
		p := parseFont(t, BuildFont([]byte{byte(c.Byte)}))
		if got := p.advance(dataGlyph0); got != c.Units {
			t.Errorf("byte %d: advance %d, want %d", c.Byte, got, c.Units)
		}
		if ByteAdvance(byte(c.Byte)) != c.Units {
			t.Errorf("byte %d: ByteAdvance %d, want %d", c.Byte, ByteAdvance(byte(c.Byte)), c.Units)
		}
	}
}

func TestBuildFontCarriesEveryByteValue(t *testing.T) {
	data := make([]byte, 256)
	for i := range data {
		data[i] = byte(i)
	}
	got := fontData(t, BuildFont(data))
	if string(got) != string(data) {
		t.Fatalf("round trip differs:\n got %x\nwant %x", got, data)
	}
	// Arbitrary bytes, reverse order and repeated extremes, at the maximum length.
	big := make([]byte, MaxSlotData)
	for i := range big {
		big[i] = byte(255 - i*13)
	}
	if got := fontData(t, BuildFont(big)); string(got) != string(big) {
		t.Fatal("6400-byte round trip differs")
	}
}

func TestBuildFontCmapMapsNothingPastTheData(t *testing.T) {
	p := parseFont(t, BuildFont([]byte{9, 8, 7}))
	for i := 0; i < 3; i++ {
		if g := p.glyphFor(t, uint16(FontDataBase+i)); g != dataGlyph0+i {
			t.Errorf("U+E%03X -> glyph %d, want %d", i, g, dataGlyph0+i)
		}
	}
	for _, cp := range []uint16{FontDataBase + 3, FontDataBase + 4, FontDataBase - 1, 0x1F, 0x7F} {
		if g := p.glyphFor(t, cp); g != 0 {
			t.Errorf("U+%04X unexpectedly maps to glyph %d", cp, g)
		}
	}
	// No data: the data range disappears entirely.
	if g := parseFont(t, BuildFont(nil)).glyphFor(t, FontDataBase); g != 0 {
		t.Errorf("empty font maps U+E000 to glyph %d", g)
	}
}

func TestBuildFontCalibrationAndASCII(t *testing.T) {
	p := parseFont(t, BuildFont([]byte{1}))
	for c := uint16(0x20); c <= 0x7E; c++ {
		g := p.glyphFor(t, c)
		if g != int(c)-0x20+1 {
			t.Fatalf("U+%04X -> glyph %d", c, g)
		}
		want := uint16(512)
		switch c {
		case '!':
			want = 256
		case '"':
			want = 4336
		}
		if got := p.advance(g); got != want {
			t.Errorf("%q advance %d, want %d", rune(c), got, want)
		}
	}
	if got := p.advance(0); got != 512 {
		t.Errorf(".notdef advance %d", got)
	}
}

func TestBuildFontOutlinesEveryGlyphButSpace(t *testing.T) {
	p := parseFont(t, BuildFont([]byte{1, 2}))
	loca := p.tables["loca"]
	numGlyphs := dataGlyph0 + 2
	if len(loca) != 4*(numGlyphs+1) {
		t.Fatalf("loca has %d bytes: not the long format for %d glyphs", len(loca), numGlyphs)
	}
	for g := 0; g < numGlyphs; g++ {
		size := binary.BigEndian.Uint32(loca[4*(g+1):]) - binary.BigEndian.Uint32(loca[4*g:])
		switch {
		case g == 1 && size != 0:
			t.Error("space has an outline")
		case g != 1 && size != 36:
			t.Errorf("glyph %d outline is %d bytes, want the 36 byte rectangle", g, size)
		}
	}
}

func TestBuildFontSizeDependsOnlyOnLength(t *testing.T) {
	a := BuildFont([]byte{0, 0, 0, 0})
	b := BuildFont([]byte{255, 1, 2, 3})
	if len(a) != len(b) {
		t.Fatalf("sizes %d and %d differ for equal-length data", len(a), len(b))
	}
}

func TestBuildFontRefusesMoreThanMaxData(t *testing.T) {
	if BuildFont(make([]byte, MaxSlotData+1)) != nil {
		t.Fatal("expected nil beyond MaxSlotData")
	}
	if BuildFont(make([]byte, MaxSlotData)) == nil {
		t.Fatal("MaxSlotData itself must be accepted")
	}
}
