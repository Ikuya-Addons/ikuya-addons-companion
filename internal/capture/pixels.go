package capture

import (
	"fmt"
	"image"
)

// bgraToRGBA converts a raw 32-bit Windows DIB buffer (B, G, R, X per pixel,
// rows tightly packed) of width x height pixels into dst, which must be an
// image whose bounds are exactly width x height. topDown reports whether the
// first row in buf is the top row (negative biHeight); a classic bottom-up
// DIB stores the bottom row first. Alpha is forced to 255 because GDI leaves
// the fourth byte undefined.
func bgraToRGBA(buf []byte, width, height int, topDown bool, dst *image.RGBA) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("capture: bad dib size %dx%d", width, height)
	}
	if len(buf) != width*height*4 {
		return fmt.Errorf("capture: dib buffer is %d bytes, want %d", len(buf), width*height*4)
	}
	if dst == nil {
		return fmt.Errorf("capture: nil destination image")
	}
	b := dst.Bounds()
	if b.Dx() != width || b.Dy() != height {
		return fmt.Errorf("capture: destination is %dx%d, want %dx%d", b.Dx(), b.Dy(), width, height)
	}
	for row := 0; row < height; row++ {
		srcRow := row
		if !topDown {
			srcRow = height - 1 - row
		}
		src := buf[srcRow*width*4 : (srcRow+1)*width*4]
		d := dst.Pix[row*dst.Stride : row*dst.Stride+width*4]
		for x := 0; x < width; x++ {
			d[x*4+0] = src[x*4+2]
			d[x*4+1] = src[x*4+1]
			d[x*4+2] = src[x*4+0]
			d[x*4+3] = 255
		}
	}
	return nil
}

// clientStrip returns the strip rectangle inside a client-sized bitmap: the
// bottom-left StripWidth x StripHeight pixels. ok is false if the client area
// is smaller than the strip.
func clientStrip(clientW, clientH int) (image.Rectangle, bool) {
	if clientW < StripWidth || clientH < StripHeight {
		return image.Rectangle{}, false
	}
	return image.Rect(0, clientH-StripHeight, StripWidth, clientH), true
}
