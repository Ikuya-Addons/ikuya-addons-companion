// Package art turns the playing track's cover into a texture the addon can
// show. The game reads a texture file the first time it is displayed and keeps
// it until the UI is reloaded, and it only sees files that existed when the UI
// loaded. So the covers go into a pool of files created ahead of time, each
// used for one picture per UI load, and the addon is told which file to show.
package art

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg" // the formats media apps publish
	_ "image/png"
)

// Size is the width and height of a cover file in pixels.
const Size = 128

// maxSourceSide bounds the picture a media app may hand over, so a hostile or
// broken header cannot make Decode allocate without limit.
const maxSourceSide = 2048

// Prepare turns a cover as a media app publishes it (a JPEG or PNG) into the
// bytes of a cover file: the centre square, Size x Size, as a TGA. It returns
// nil for a picture it cannot read. Decoding a large picture takes tens of
// milliseconds, so this is meant to run where the picture is read, not where
// the game is being watched.
func Prepare(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	m, err := Decode(raw)
	if err != nil {
		return nil
	}
	return EncodeTGA(Square(m))
}

// FileBytes is the length of what Prepare returns.
const FileBytes = 18 + Size*Size*4

// Decode reads a JPEG or PNG.
func Decode(data []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxSourceSide || cfg.Height > maxSourceSide {
		return nil, errors.New("art: image dimensions out of range")
	}
	m, _, err := image.Decode(bytes.NewReader(data))
	return m, err
}

// Square returns the centre square of m scaled to Size x Size, fully opaque.
// Shrinking averages the source pixels each output pixel covers; enlarging
// repeats the nearest one.
func Square(m image.Image) *image.RGBA {
	b := m.Bounds()
	side := min(b.Dx(), b.Dy())
	out := image.NewRGBA(image.Rect(0, 0, Size, Size))
	if side < 1 {
		draw.Draw(out, out.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
		return out
	}
	// The cropped square, on black so transparent pixels come out opaque.
	src := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	origin := image.Pt(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2)
	draw.Draw(src, src.Bounds(), m, origin, draw.Over)

	span := func(i int) (int, int) {
		lo := i * side / Size
		hi := (i + 1) * side / Size
		if hi <= lo {
			hi = lo + 1
		}
		return lo, hi
	}
	for y := 0; y < Size; y++ {
		y0, y1 := span(y)
		for x := 0; x < Size; x++ {
			x0, x1 := span(x)
			var r, g, bl uint32
			for sy := y0; sy < y1; sy++ {
				row := src.Pix[sy*src.Stride+x0*4 : sy*src.Stride+x1*4]
				for i := 0; i < len(row); i += 4 {
					r += uint32(row[i])
					g += uint32(row[i+1])
					bl += uint32(row[i+2])
				}
			}
			n := uint32((y1 - y0) * (x1 - x0))
			o := out.Pix[y*out.Stride+x*4:]
			o[0], o[1], o[2], o[3] = byte((r+n/2)/n), byte((g+n/2)/n), byte((bl+n/2)/n), 255
		}
	}
	return out
}

// EncodeTGA returns m as an uncompressed 32-bit TGA with a top-left origin,
// the layout the game was seen to load.
func EncodeTGA(m *image.RGBA) []byte {
	w, h := m.Bounds().Dx(), m.Bounds().Dy()
	out := make([]byte, 18, 18+w*h*4)
	out[2] = 2 // uncompressed true colour
	out[12], out[13] = byte(w), byte(w>>8)
	out[14], out[15] = byte(h), byte(h>>8)
	out[16] = 32
	out[17] = 0x28 // 8 alpha bits, rows top to bottom
	for y := 0; y < h; y++ {
		row := m.Pix[y*m.Stride : y*m.Stride+w*4]
		for i := 0; i < len(row); i += 4 {
			out = append(out, row[i+2], row[i+1], row[i], row[i+3])
		}
	}
	return out
}
