package capture

import (
	"image"
	"image/color"
	"testing"
)

func TestBGRAToRGBABottomUp(t *testing.T) {
	// Two rows, 48 wide. Bottom-up: the first row in memory is the BOTTOM row.
	const w, h = StripWidth, StripHeight
	buf := make([]byte, w*h*4)
	for x := 0; x < w; x++ {
		// memory row 0 (= image bottom): B=x, G=0x10, R=0x20, X=0 (undefined)
		buf[(0*w+x)*4+0], buf[(0*w+x)*4+1], buf[(0*w+x)*4+2], buf[(0*w+x)*4+3] = byte(x), 0x10, 0x20, 0
		// memory row 1 (= image top): B=0x30, G=x, R=0x40, X=7
		buf[(1*w+x)*4+0], buf[(1*w+x)*4+1], buf[(1*w+x)*4+2], buf[(1*w+x)*4+3] = 0x30, byte(x), 0x40, 7
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if err := bgraToRGBA(buf, w, h, false, img); err != nil {
		t.Fatal(err)
	}
	for x := 0; x < w; x++ {
		if got, want := img.RGBAAt(x, 0), (color.RGBA{R: 0x40, G: byte(x), B: 0x30, A: 255}); got != want {
			t.Fatalf("top x=%d: %v want %v", x, got, want)
		}
		if got, want := img.RGBAAt(x, 1), (color.RGBA{R: 0x20, G: 0x10, B: byte(x), A: 255}); got != want {
			t.Fatalf("bottom x=%d: %v want %v", x, got, want)
		}
	}
}

func TestBGRAToRGBATopDown(t *testing.T) {
	buf := []byte{
		1, 2, 3, 0, 4, 5, 6, 0, // row 0: pixel (B,G,R)
		7, 8, 9, 0, 10, 11, 12, 0, // row 1
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	if err := bgraToRGBA(buf, 2, 2, true, img); err != nil {
		t.Fatal(err)
	}
	want := []color.RGBA{{3, 2, 1, 255}, {6, 5, 4, 255}, {9, 8, 7, 255}, {12, 11, 10, 255}}
	for i, w := range want {
		if got := img.RGBAAt(i%2, i/2); got != w {
			t.Errorf("pixel %d: %v want %v", i, got, w)
		}
	}
}

func TestBGRAToRGBASubImageStride(t *testing.T) {
	big := image.NewRGBA(image.Rect(0, 0, 10, 10))
	sub := big.SubImage(image.Rect(3, 4, 5, 6)).(*image.RGBA)
	buf := make([]byte, 2*2*4)
	for i := range buf {
		buf[i] = byte(i + 1)
	}
	if err := bgraToRGBA(buf, 2, 2, true, sub); err != nil {
		t.Fatal(err)
	}
	if got, want := sub.RGBAAt(4, 5), (color.RGBA{R: 15, G: 14, B: 13, A: 255}); got != want {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestBGRAToRGBAErrors(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	cases := map[string]struct {
		buf  []byte
		w, h int
		dst  *image.RGBA
	}{
		"short buffer": {make([]byte, 15), 2, 2, img},
		"long buffer":  {make([]byte, 17), 2, 2, img},
		"zero width":   {nil, 0, 2, img},
		"nil dst":      {make([]byte, 16), 2, 2, nil},
		"wrong dst":    {make([]byte, 16), 2, 2, image.NewRGBA(image.Rect(0, 0, 3, 2))},
	}
	for name, c := range cases {
		if err := bgraToRGBA(c.buf, c.w, c.h, true, c.dst); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestClientStrip(t *testing.T) {
	cases := []struct {
		w, h int
		want image.Rectangle
		ok   bool
	}{
		{48, 2, image.Rect(0, 0, 48, 2), true},
		{47, 2, image.Rectangle{}, false},
		{48, 1, image.Rectangle{}, false},
		{1920, 1080, image.Rect(0, 1078, 48, 1080), true},
		{0, 0, image.Rectangle{}, false},
	}
	for _, c := range cases {
		got, ok := clientStrip(c.w, c.h)
		if ok != c.ok || got != c.want {
			t.Errorf("%dx%d: %v,%v want %v,%v", c.w, c.h, got, ok, c.want, c.ok)
		}
	}
}
