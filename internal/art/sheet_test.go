package art

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

// solidCell is a cell of one colour, as PrepareCell would make it.
func solidCell(c color.RGBA) []byte {
	cell := make([]byte, CellBytes)
	for i := 0; i < len(cell); i += 4 {
		cell[i], cell[i+1], cell[i+2], cell[i+3] = c.B, c.G, c.R, 0xff
	}
	return cell
}

// pixel returns the red, green and blue of a sheet's pixel.
func pixel(sheet []byte, x, y int) [3]byte {
	i := 18 + (y*SheetSide*CellSize+x)*4
	return [3]byte{sheet[i+2], sheet[i+1], sheet[i]}
}

func TestSheetPutsEachCellInItsPlace(t *testing.T) {
	cells := make([][]byte, SheetCells)
	cells[0] = solidCell(color.RGBA{R: 200})
	cells[5] = solidCell(color.RGBA{G: 150})
	cells[15] = solidCell(color.RGBA{B: 90})
	cells[2] = []byte{1, 2, 3} // malformed: left black
	s := Sheet(cells)
	side := SheetSide * CellSize
	if len(s) != SheetBytes || int(s[12])|int(s[13])<<8 != side || s[17] != 0x28 {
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

func TestSheetIsTheSameForTheSameCells(t *testing.T) {
	a := [][]byte{solidCell(color.RGBA{R: 1}), nil, solidCell(color.RGBA{G: 2})}
	first, second := Sheet(a), Sheet(a)
	if string(first) != string(second) {
		t.Fatal("two sheets of the same cells differ")
	}
}

// referenceSheet is how a sheet was made before cells were kept: from covers
// prepared at Size, each cell pixel the mean of the four it covers.
func referenceSheet(covers [][]byte) []byte {
	side := SheetSide * CellSize
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := 3; i < len(out.Pix); i += 4 {
		out.Pix[i] = 0xff
	}
	for n, c := range covers {
		if n >= SheetCells || len(c) != FileBytes {
			continue
		}
		px := c[18:]
		x0, y0 := (n%SheetSide)*CellSize, (n/SheetSide)*CellSize
		for y := range CellSize {
			for x := range CellSize {
				var b, g, r int
				for _, o := range [4]int{0, 4, Size * 4, Size*4 + 4} {
					i := (2*y*Size+2*x)*4 + o
					b, g, r = b+int(px[i]), g+int(px[i+1]), r+int(px[i+2])
				}
				j := out.PixOffset(x0+x, y0+y)
				out.Pix[j], out.Pix[j+1], out.Pix[j+2] = byte(r/4), byte(g/4), byte(b/4)
			}
		}
	}
	return EncodeTGA(out)
}

// The sheet of cells is byte for byte the sheet of full-size covers: keeping
// cells loses nothing the game ever shows.
func TestSheetOfCellsIsTheSheetOfCovers(t *testing.T) {
	var raws [][]byte
	for i := range 20 { // wide, tall and square sources, noisy and smooth
		w, h := 300+i*13, 180+i*29
		m := image.NewRGBA(image.Rect(0, 0, w, h))
		for p := 0; p < len(m.Pix); p += 4 {
			x, y := (p/4)%w, (p/4)/w
			m.Pix[p], m.Pix[p+1], m.Pix[p+2], m.Pix[p+3] = byte(x*i+y), byte(y*3^x), byte((x*y)>>3+i), 255
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, m, nil); err != nil {
			t.Fatal(err)
		}
		raws = append(raws, b.Bytes())
	}
	var covers, cells [][]byte
	for _, raw := range raws[:SheetCells] {
		covers = append(covers, Prepare(raw))
		cells = append(cells, PrepareCell(raw))
	}
	if got := Sheet(cells); !bytes.Equal(got, referenceSheet(covers)) {
		t.Fatal("the sheet built from cells differs from the sheet built from covers")
	}
	if len(cells[0]) != CellBytes || CellBytes != 16<<10 {
		t.Fatalf("a cell is %d bytes", len(cells[0]))
	}
	if PrepareCell(nil) != nil || PrepareCell([]byte("not a picture")) != nil {
		t.Fatal("PrepareCell accepted something that is not a picture")
	}
}

func TestPlaceTakesASheet(t *testing.T) {
	s, _ := visible(t, 5)
	sheet := Sheet([][]byte{solidCell(color.RGBA{R: 9})})
	file := s.Place(sheet)
	if file == 0 || s.Place(sheet) != file {
		t.Fatalf("a sheet should get a file and keep it: %d", file)
	}
}

func BenchmarkSheet(b *testing.B) {
	cells := make([][]byte, SheetCells)
	for i := range cells {
		cells[i] = solidCell(color.RGBA{R: byte(i * 9), G: 40, B: 90})
	}
	b.ReportAllocs()
	for b.Loop() {
		Sheet(cells)
	}
}
