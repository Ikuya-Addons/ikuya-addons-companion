package art

import (
	"image"
	"image/color"
	"testing"
)

func sheetSolid(c color.RGBA) []byte {
	m := image.NewRGBA(image.Rect(0, 0, Size, Size))
	for i := 0; i < len(m.Pix); i += 4 {
		m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = c.R, c.G, c.B, 0xff
	}
	return EncodeTGA(m)
}

// pixel returns the red, green and blue of a sheet's pixel.
func pixel(sheet []byte, x, y int) [3]byte {
	i := 18 + (y*SheetSide*CellSize+x)*4
	return [3]byte{sheet[i+2], sheet[i+1], sheet[i]}
}

func TestSheetPutsEachCoverInItsCell(t *testing.T) {
	covers := make([][]byte, SheetCells)
	covers[0] = sheetSolid(color.RGBA{R: 200})
	covers[5] = sheetSolid(color.RGBA{G: 150})
	covers[15] = sheetSolid(color.RGBA{B: 90})
	covers[2] = []byte{1, 2, 3} // malformed: left black
	s := Sheet(covers)
	side := SheetSide * CellSize
	if len(s) != 18+side*side*4 || int(s[12])|int(s[13])<<8 != side || s[17] != 0x28 {
		t.Fatalf("sheet header or size wrong: %d bytes", len(s))
	}
	for _, c := range []struct {
		name string
		x, y int
		want [3]byte
	}{
		{"cell 0", 1, 1, [3]byte{200, 0, 0}},
		{"cell 0 far corner", CellSize - 1, CellSize - 1, [3]byte{200, 0, 0}},
		{"cell 1 is empty", CellSize, 0, [3]byte{}},
		{"cell 2 was malformed", 2*CellSize + 3, 3, [3]byte{}},
		{"cell 5", CellSize + 2, CellSize + 2, [3]byte{0, 150, 0}},
		{"cell 15", side - 1, side - 1, [3]byte{0, 0, 90}},
	} {
		if got := pixel(s, c.x, c.y); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if s[18+3] != 0xff {
		t.Error("the sheet must be opaque")
	}
}

func TestSheetIsTheSameForTheSameCovers(t *testing.T) {
	a := [][]byte{sheetSolid(color.RGBA{R: 1}), nil, sheetSolid(color.RGBA{G: 2})}
	first, second := Sheet(a), Sheet(a)
	if string(first) != string(second) {
		t.Fatal("two sheets of the same covers differ")
	}
}

func TestPlaceTakesASheet(t *testing.T) {
	s, _ := visible(t, 5)
	sheet := Sheet([][]byte{sheetSolid(color.RGBA{R: 9})})
	file := s.Place(sheet)
	if file == 0 || s.Place(sheet) != file {
		t.Fatalf("a sheet should get a file and keep it: %d", file)
	}
}
