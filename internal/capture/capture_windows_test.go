//go:build windows

package capture

import (
	"image"
	"io"
	"testing"

	"github.com/wowify/wowify/companion/internal/link"
	"github.com/wowify/wowify/companion/internal/wow"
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
	for i := 0; i < 2; i++ {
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
