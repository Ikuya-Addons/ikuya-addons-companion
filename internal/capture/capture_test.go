package capture

import (
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/wowify/wowify/companion/internal/link"
)

// goldenCells returns the strip cells of every golden frame that fits one strip.
func goldenCells(t *testing.T) map[string][]color.RGBA {
	t.Helper()
	raw, err := os.ReadFile("../protocol/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Frames []struct {
			Name   string   `json:"name"`
			Frames []string `json:"frames"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	out := map[string][]color.RGBA{}
	for _, f := range g.Frames {
		if len(f.Frames) != 1 {
			continue
		}
		b, err := hex.DecodeString(f.Frames[0])
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > link.StripBytes {
			continue
		}
		pad := make([]byte, link.StripBytes)
		copy(pad, b)
		px := make([]color.RGBA, link.StripCells)
		for c := range px {
			px[c] = color.RGBA{R: pad[c*3], G: pad[c*3+1], B: pad[c*3+2], A: 255}
		}
		out[f.Name] = px
	}
	if len(out) < 3 {
		t.Fatalf("only %d golden frames fit a strip", len(out))
	}
	return out
}

// paint draws cells into img at origin; every pixel of a cell gets its colour,
// except when garbage is set: then only the sampled pixel is right.
func paint(img *image.RGBA, origin image.Point, cells []color.RGBA, garbage bool) {
	for i, c := range cells {
		for dy := 0; dy < CellSize; dy++ {
			for dx := 0; dx < CellSize; dx++ {
				v := c
				if garbage && (dx != sampleX || dy != sampleY) {
					v = color.RGBA{R: 0xDE, G: 0xAD, B: 0xBE, A: 255}
				}
				img.SetRGBA(origin.X+i*CellSize+dx, origin.Y+dy, v)
			}
		}
	}
}

func TestGeometry(t *testing.T) {
	if StripWidth != 48 || StripHeight != 2 || CellSize != 2 {
		t.Fatalf("geometry %d x %d cell %d", StripWidth, StripHeight, CellSize)
	}
}

func TestCellsDecodeGolden(t *testing.T) {
	for name, want := range goldenCells(t) {
		t.Run(name, func(t *testing.T) {
			wantMsg, err := link.DecodeStripMessage(want)
			if err != nil {
				t.Fatal(err)
			}
			img := image.NewRGBA(image.Rect(0, 0, StripWidth, StripHeight))
			paint(img, image.Pt(0, 0), want, false)
			got, err := Cells(img)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("cells differ")
			}
			msg, err := link.DecodeStripMessage(got)
			if err != nil || !reflect.DeepEqual(msg, wantMsg) {
				t.Fatalf("msg %+v err %v, want %+v", msg, err, wantMsg)
			}
		})
	}
}

func TestCellsNonZeroMin(t *testing.T) {
	for name, want := range goldenCells(t) {
		t.Run(name, func(t *testing.T) {
			big := image.NewRGBA(image.Rect(0, 0, 200, 100))
			paint(big, image.Pt(37, 11), want, false)
			sub := big.SubImage(image.Rect(37, 11, 37+StripWidth, 11+StripHeight)).(*image.RGBA)
			got, err := Cells(sub)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("cells differ")
			}
		})
	}
}

func TestCellsWrongSize(t *testing.T) {
	for _, r := range []image.Rectangle{
		image.Rect(0, 0, 47, 2), image.Rect(0, 0, 48, 1), image.Rect(0, 0, 49, 2), image.Rect(0, 0, 0, 0),
	} {
		got, err := Cells(image.NewRGBA(r))
		if err == nil || got != nil {
			t.Errorf("%v: got %v, %v; want error", r, got, err)
		}
	}
	if _, err := Cells(nil); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Errorf("nil image: err %v", err)
	}
}

func TestCellsSamplesOnlyOnePixel(t *testing.T) {
	for name, want := range goldenCells(t) {
		t.Run(name, func(t *testing.T) {
			img := image.NewRGBA(image.Rect(0, 0, StripWidth, StripHeight))
			paint(img, image.Pt(0, 0), want, true)
			got, err := Cells(img)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("sampled the wrong pixel")
			}
		})
	}
}
