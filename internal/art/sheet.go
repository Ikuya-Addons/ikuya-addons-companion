package art

import "image"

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
	// SheetBytes is the length of what Sheet returns.
	SheetBytes = 18 + SheetSide*CellSize*SheetSide*CellSize*4
)

// Sheet packs up to SheetCells prepared covers (as Prepare returns them) into
// one picture, cover n in cell n. A nil or malformed cover leaves its cell
// black. The result is a TGA like a cover's, SheetSide*CellSize on a side.
func Sheet(covers [][]byte) []byte {
	side := SheetSide * CellSize
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := 3; i < len(out.Pix); i += 4 {
		out.Pix[i] = 0xff
	}
	for n, c := range covers {
		if n >= SheetCells || len(c) != FileBytes {
			continue
		}
		px := c[18:] // rows top to bottom, each pixel blue, green, red, alpha
		x0, y0 := (n%SheetSide)*CellSize, (n/SheetSide)*CellSize
		for y := range CellSize {
			for x := range CellSize {
				// Each cell pixel is the mean of the four cover pixels it covers.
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
