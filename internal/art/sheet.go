package art

// A sheet is one pool file that holds several small covers in a grid, for
// lists of rows: a file can show only one picture per game load, so one cover
// a file would run out after a couple of hundred rows.
const (
	// SheetSide is the number of cells along each edge of a sheet.
	SheetSide = 4
	// SheetCells is how many covers one sheet holds. Cell n is in row
	// n/SheetSide, column n%SheetSide, counted from the top left.
	SheetCells = SheetSide * SheetSide
	// CellSize is the side of one cell, in pixels: half a cover's.
	CellSize = Size / 2
	// CellBytes is the length of what PrepareCell returns.
	CellBytes = CellSize * CellSize * 4
	// SheetBytes is the length of what Sheet returns.
	SheetBytes = 18 + SheetSide*CellSize*SheetSide*CellSize*4
)

// PrepareCell turns a cover as a media app publishes it into a cell of a
// sheet: the centre square, CellSize x CellSize, as blue, green, red, opaque
// alpha bytes, rows top to bottom. It is the cover Prepare makes with every
// 2x2 block of pixels averaged (fractions dropped), which is the shape a list
// row ever shows, at a quarter of the memory. It returns nil for a picture it
// cannot read.
func PrepareCell(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	m, err := Decode(raw)
	if err != nil {
		return nil
	}
	sq := Square(m)
	cell := make([]byte, CellBytes)
	for y := range CellSize {
		for x := range CellSize {
			var r, g, b int
			for _, o := range [4]int{0, 4, sq.Stride, sq.Stride + 4} {
				i := 2*y*sq.Stride + 2*x*4 + o
				r, g, b = r+int(sq.Pix[i]), g+int(sq.Pix[i+1]), b+int(sq.Pix[i+2])
			}
			j := (y*CellSize + x) * 4
			cell[j], cell[j+1], cell[j+2], cell[j+3] = byte(b/4), byte(g/4), byte(r/4), 0xff
		}
	}
	return cell
}

// Sheet packs up to SheetCells cells (as PrepareCell returns them) into one
// picture, cell n in cell n. A nil or malformed cell leaves its place black.
// The result is a TGA like a cover's, SheetSide*CellSize on a side. It is a
// copy of rows, cheap enough to make again whenever it is asked for.
func Sheet(cells [][]byte) []byte {
	side := SheetSide * CellSize
	out := make([]byte, 18+side*side*4)
	out[2] = 2 // the header EncodeTGA writes
	out[12], out[13] = byte(side), byte(side>>8)
	out[14], out[15] = byte(side), byte(side>>8)
	out[16] = 32
	out[17] = 0x28
	px := out[18:]
	for i := 3; i < len(px); i += 4 {
		px[i] = 0xff
	}
	for n, c := range cells {
		if n >= SheetCells || len(c) != CellBytes {
			continue
		}
		x0, y0 := (n%SheetSide)*CellSize, (n/SheetSide)*CellSize
		for y := range CellSize {
			copy(px[((y0+y)*side+x0)*4:], c[y*CellSize*4:(y+1)*CellSize*4])
		}
	}
	return out
}
