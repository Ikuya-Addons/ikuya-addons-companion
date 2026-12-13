package link

import (
	"encoding/binary"
	"sort"
	"unicode/utf16"
)

// A minimal TrueType writer, stdlib only. A slot's data rides in the font's
// horizontal metrics: data glyph i sits at code point FontDataBase+i and its
// advance width IS the byte. Nothing is ever drawn. Ported from the in-game
// proven spike/fonthost writer (technique after the OpenType spec); the table
// layout is deliberately unchanged because the client accepted exactly these
// bytes.

const (
	fontUnitsPerEm = 1024
	// FontDataBase is the first data code point (Private Use Area).
	FontDataBase = 0xE000
	// MaxSlotData is how many data bytes one font can carry (PUA code points).
	MaxSlotData = 6400

	firstASCII = 0x20
	lastASCII  = 0x7E
	asciiCount = lastASCII - firstASCII + 1 // 95, glyph ids 1..95
	dataGlyph0 = 1 + asciiCount             // glyph id of data glyph 0

	// Calibration glyphs: '!' measures as byte 0, '"' as byte 255, so the addon
	// can map every width onto that span and UI scale cancels out.
	calLow  = '!'
	calHigh = '"'

	otherAdvance = 512

	// fontFamily is fixed so the file size depends only on len(data).
	fontFamily = "WoWifyLink"
)

// ByteAdvance is the advance, in font units, that encodes byte v. At 1024
// units per em and a 64 px font it is exactly 16+v pixels.
func ByteAdvance(v byte) uint16 { return uint16(16+int(v)) * 16 }

// BuildFont returns the TrueType font for a slot whose data bytes are data, or
// nil if data is longer than MaxSlotData.
func BuildFont(data []byte) []byte {
	if len(data) > MaxSlotData {
		return nil
	}
	adv := make([]uint16, len(data))
	for i, b := range data {
		adv[i] = ByteAdvance(b)
	}
	return build(adv)
}

type be struct{ b []byte }

func (w *be) u8(v ...byte) { w.b = append(w.b, v...) }
func (w *be) u16(v ...uint16) {
	for _, x := range v {
		w.b = binary.BigEndian.AppendUint16(w.b, x)
	}
}
func (w *be) i16(v ...int16) {
	for _, x := range v {
		w.u16(uint16(x))
	}
}
func (w *be) u32(v ...uint32) {
	for _, x := range v {
		w.b = binary.BigEndian.AppendUint32(w.b, x)
	}
}

func pad4(b []byte) []byte {
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func checksum(b []byte) uint32 {
	b = pad4(append([]byte(nil), b...))
	var sum uint32
	for i := 0; i < len(b); i += 4 {
		sum += binary.BigEndian.Uint32(b[i:])
	}
	return sum
}

// One on-curve rectangle, 64 x 512 units. 36 bytes, already 4-aligned.
func rectGlyph() []byte {
	var w be
	w.i16(1)               // numberOfContours
	w.i16(0, 0, 64, 512)   // xMin yMin xMax yMax
	w.u16(3)               // endPtsOfContours
	w.u16(0)               // instructionLength: no hinting bytecode
	w.u8(1, 1, 1, 1)       // flags: on curve, 16-bit deltas
	w.i16(0, 0, 64, 0)     // x deltas
	w.i16(0, 512, 0, -512) // y deltas
	return pad4(w.b)
}

func build(advances []uint16) []byte {
	family := fontFamily
	numGlyphs := dataGlyph0 + len(advances)

	// hmtx + advances
	adv := make([]uint16, numGlyphs)
	adv[0] = otherAdvance
	for c := firstASCII; c <= lastASCII; c++ {
		a := uint16(otherAdvance)
		switch c {
		case calLow:
			a = ByteAdvance(0)
		case calHigh:
			a = ByteAdvance(255)
		}
		adv[1+c-firstASCII] = a
	}
	copy(adv[dataGlyph0:], advances)
	var hmtx be
	var advMax uint16
	for _, a := range adv {
		hmtx.u16(a)
		hmtx.i16(0)
		if a > advMax {
			advMax = a
		}
	}

	// glyf + loca (long format). Space is empty: two equal consecutive loca
	// entries. Every other glyph, data glyphs included, gets the rectangle.
	rect := rectGlyph()
	var glyf, loca be
	for g := 0; g < numGlyphs; g++ {
		loca.u32(uint32(len(glyf.b)))
		if g == 1 { // space: no outline
			continue
		}
		glyf.u8(rect...)
	}
	loca.u32(uint32(len(glyf.b)))

	// cmap: one format 4 subtable, three segments.
	type seg struct{ start, end, delta uint16 }
	segs := []seg{{firstASCII, lastASCII, uint16((1 - firstASCII) & 0xFFFF)}}
	if n := len(advances); n > 0 {
		segs = append(segs, seg{FontDataBase, uint16(FontDataBase + n - 1), uint16((dataGlyph0 - FontDataBase) & 0xFFFF)})
	}
	segs = append(segs, seg{0xFFFF, 0xFFFF, 1})
	segCount := uint16(len(segs))
	var sr, es uint16 = 2, 0
	for sr*2 <= segCount*2 {
		sr *= 2
		es++
	}
	var sub be
	sub.u16(4, 16+8*segCount, 0, segCount*2, sr, es, segCount*2-sr)
	for _, x := range segs {
		sub.u16(x.end)
	}
	sub.u16(0)
	for _, x := range segs {
		sub.u16(x.start)
	}
	for _, x := range segs {
		sub.u16(x.delta)
	}
	for range segs {
		sub.u16(0)
	}
	var cmap be
	cmap.u16(0, 1, 3, 1)
	cmap.u32(12)
	cmap.u8(sub.b...)

	// head
	var head be
	head.u32(0x00010000, 0x00010000, 0, 0x5F0F3CF5)
	head.u16(0x0003, fontUnitsPerEm)
	head.u32(0, 0xE8000000, 0, 0xE8000000) // created, modified (seconds since 1904)
	head.i16(0, 0, 64, 512)
	head.u16(0, 8)
	head.i16(2, 1, 0) // direction hint, long loca, glyph format

	var hhea be
	hhea.u32(0x00010000)
	hhea.i16(800, -224, 0)
	hhea.u16(advMax)
	hhea.i16(0, 0, int16(64), 1, 0, 0, 0, 0, 0, 0, 0)
	hhea.u16(uint16(numGlyphs))

	var maxp be
	maxp.u32(0x00010000)
	maxp.u16(uint16(numGlyphs), 4, 1, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0)

	var os2 be
	os2.u16(3)
	os2.i16(otherAdvance)
	os2.u16(400, 5, 0)
	os2.i16(512, 512, 0, 100, 512, 512, 0, 400, 50, 250)
	os2.i16(0)
	os2.u8(make([]byte, 10)...)
	os2.u32(1, 0, 0, 0)
	os2.u8('W', 'W', 'F', 'Y')
	os2.u16(0x0040, firstASCII, 0xFFFF)
	os2.i16(800, -224, 0)
	os2.u16(800, 224)
	os2.u32(1, 0)
	os2.i16(400, 512)
	os2.u16(0, firstASCII, 1)

	var post be
	post.u32(0x00030000, 0)
	post.i16(-100, 50)
	post.u32(0, 0, 0, 0, 0)

	// name: ids 1,2,3,4,6, Windows Unicode BMP, en-US.
	names := []struct {
		id uint16
		s  string
	}{{1, family}, {2, "Regular"}, {3, family}, {4, family}, {6, family}}
	var name, strs be
	name.u16(0, uint16(len(names)), uint16(6+12*len(names)))
	for _, n := range names {
		u := utf16.Encode([]rune(n.s))
		name.u16(3, 1, 0x0409, n.id, uint16(2*len(u)), uint16(len(strs.b)))
		strs.u16(u...)
	}
	name.u8(strs.b...)

	tables := map[string][]byte{
		"OS/2": os2.b, "cmap": cmap.b, "glyf": glyf.b, "head": head.b, "hhea": hhea.b,
		"hmtx": hmtx.b, "loca": loca.b, "maxp": maxp.b, "name": name.b, "post": post.b,
	}
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)

	n := uint16(len(tags))
	sr, es = 16, 0
	for sr*2 <= n*16 {
		sr *= 2
		es++
	}
	var out be
	out.u32(0x00010000)
	out.u16(n, sr, es, n*16-sr)
	offset := uint32(12 + 16*len(tags))
	var body []byte
	headOffset := 0
	for _, t := range tags {
		data := tables[t]
		out.u8(t[0], t[1], t[2], t[3])
		out.u32(checksum(data), offset, uint32(len(data)))
		if t == "head" {
			headOffset = int(offset)
		}
		p := pad4(append([]byte(nil), data...))
		body = append(body, p...)
		offset += uint32(len(p))
	}
	file := append(out.b, body...)
	binary.BigEndian.PutUint32(file[headOffset+8:], 0xB1B0AFBA-checksum(file))
	return file
}
