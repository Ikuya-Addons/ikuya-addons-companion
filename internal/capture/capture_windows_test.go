//go:build windows

package capture

import (
	"image"
	"image/color"
	"io"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/wow"
)

func TestNewMethods(t *testing.T) {
	if _, err := New("bogus"); err == nil {
		t.Fatal("bogus method: want error")
	}
	for _, m := range []string{"", MethodScreen} {
		c, err := New(m)
		if err != nil {
			t.Skipf("no interactive desktop: %v", err)
		}
		if g, ok := c.(*gdiCapturer); !ok || g.method != MethodScreen {
			t.Fatalf("New(%q) = %#v, want screen method", m, c)
		}
		c.(io.Closer).Close()
	}
}

func TestScreenSmoke(t *testing.T) {
	c, err := New(MethodScreen)
	if err != nil {
		t.Skipf("no interactive desktop: %v", err)
	}
	cl := c.(io.Closer)
	got, err := c.Capture(wow.Window{Strip: image.Rect(0, 0, StripWidth, StripHeight)})
	if err != nil {
		cl.Close()
		t.Skipf("screen not capturable here: %v", err)
	}
	if len(got) != link.StripCells {
		t.Fatalf("got %d colours, want %d", len(got), link.StripCells)
	}
	for i := range 2 {
		if err := cl.Close(); err != nil {
			t.Fatalf("Close #%d: %v", i+1, err)
		}
	}
	if _, err := c.Capture(wow.Window{Strip: image.Rect(0, 0, StripWidth, StripHeight)}); err == nil {
		t.Fatal("Capture after Close: want error")
	}
}

func TestCaptureRejectsBadInput(t *testing.T) {
	c, err := New(MethodPrintWindow)
	if err != nil {
		t.Skipf("no interactive desktop: %v", err)
	}
	defer c.(io.Closer).Close()
	if got, err := c.Capture(wow.Window{Strip: image.Rect(0, 0, 47, 2)}); err == nil || got != nil {
		t.Errorf("47x2 strip: %v, %v", got, err)
	}
	if got, err := c.Capture(wow.Window{HWND: 0, Strip: image.Rect(0, 0, 48, 2)}); err == nil || got != nil {
		t.Errorf("zero hwnd: %v, %v", got, err)
	}
}

func TestEnablePerMonitorDPIIdempotent(t *testing.T) {
	if err := EnablePerMonitorDPI(); err != nil {
		t.Fatal(err)
	}
	if err := EnablePerMonitorDPI(); err != nil {
		t.Fatal(err)
	}
}

func TestCoveredCache(t *testing.T) {
	var cc coveredCache
	dst := make([]color.RGBA, 4)
	t0 := time.Unix(1000, 0)
	if _, ok := cc.get(dst, 1, t0); ok {
		t.Fatal("empty cache answered")
	}
	cells := []color.RGBA{{R: 1}, {G: 2}}
	cc.put(1, t0, cells)
	cells[0].R = 9 // the cache keeps its own copy

	got, ok := cc.get(dst, 1, t0.Add(coveredInterval-time.Millisecond))
	if !ok || len(got) != 2 || got[0].R != 1 {
		t.Fatalf("fresh read: %v, %v", got, ok)
	}
	got[1].G = 9 // and copies into the caller's own slice
	if again, _ := cc.get(dst, 1, t0); again[1].G != 2 {
		t.Fatal("a caller's change reached the cache")
	}
	if _, ok := cc.get(dst, 2, t0); ok {
		t.Fatal("answered for another window")
	}
	if _, ok := cc.get(dst, 1, t0.Add(coveredInterval)); ok {
		t.Fatal("answered after the interval")
	}
	cc.clear()
	if _, ok := cc.get(dst, 1, t0); ok {
		t.Fatal("answered after clear")
	}
}

func TestStripOnScreenWithoutWindow(t *testing.T) {
	if !stripOnScreen(wow.Window{Strip: image.Rect(0, 0, StripWidth, StripHeight)}) {
		t.Fatal("a rectangle with no window must be read from the screen")
	}
}

// BenchmarkCaptureDecode is what the engine does every 50 ms while linked:
// grab the strip from the screen and decode it.
func BenchmarkCaptureDecode(b *testing.B) {
	c, err := New(MethodScreen)
	if err != nil {
		b.Skipf("no interactive desktop: %v", err)
	}
	defer c.(io.Closer).Close()
	w := wow.Window{Strip: image.Rect(0, 0, StripWidth, StripHeight)}
	if _, err := c.Capture(w); err != nil {
		b.Skipf("screen not capturable here: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		px, err := c.Capture(w)
		if err != nil {
			b.Fatal(err)
		}
		_, _ = link.DecodeStripMessage(px)
	}
}
