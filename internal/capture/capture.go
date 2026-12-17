// Package capture turns the WoW window's strip region into cell colours. This
// file is the pure half (the interface and the cell sampling); how pixels are
// actually grabbed is platform code.
package capture

import (
	"errors"
	"fmt"
	"image"
	"image/color"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/wow"
)

// Strip geometry: StripCells squares of CellSize x CellSize pixels in one row.
const (
	CellSize    = 2
	StripWidth  = link.StripCells * CellSize
	StripHeight = CellSize
)

// A 2x2 cell has no centre pixel. The sample is the
// pixel at offset CellSize/2 in both axes, i.e. the bottom-right one.
const (
	sampleX = CellSize / 2
	sampleY = CellSize / 2
)

// Capture method names accepted by New (and by config.Config.CaptureMethod).
const (
	// MethodScreen BitBlts the strip rectangle from the screen DC, which is
	// the cheapest read. While another window covers the strip it reads the
	// game window with PrintWindow instead, at a lower rate.
	MethodScreen = "screen"
	// MethodPrintWindow asks the window to render itself into a bitmap, so it
	// works while the window is covered, but may return black for some
	// rendering modes.
	MethodPrintWindow = "printwindow"
)

// Capturer grabs the strip of a game window and returns exactly
// link.StripCells colours, left to right.
type Capturer interface {
	Capture(w wow.Window) ([]color.RGBA, error)
}

// Cells samples one pixel from each 2x2 cell of a StripWidth x StripHeight
// image, left to right. The image's bounds may start anywhere.
func Cells(img *image.RGBA) ([]color.RGBA, error) {
	if img == nil {
		return nil, errors.New("capture: nil image")
	}
	b := img.Bounds()
	if b.Dx() != StripWidth || b.Dy() != StripHeight {
		return nil, fmt.Errorf("capture: image is %dx%d, want %dx%d", b.Dx(), b.Dy(), StripWidth, StripHeight)
	}
	out := make([]color.RGBA, link.StripCells)
	return cellsInto(out, img)
}

// cellsInto is Cells writing into out, which must hold link.StripCells.
func cellsInto(out []color.RGBA, img *image.RGBA) ([]color.RGBA, error) {
	b := img.Bounds()
	if b.Dx() != StripWidth || b.Dy() != StripHeight {
		return nil, fmt.Errorf("capture: image is %dx%d, want %dx%d", b.Dx(), b.Dy(), StripWidth, StripHeight)
	}
	for i := range out {
		out[i] = img.RGBAAt(b.Min.X+i*CellSize+sampleX, b.Min.Y+sampleY)
	}
	return out, nil
}
