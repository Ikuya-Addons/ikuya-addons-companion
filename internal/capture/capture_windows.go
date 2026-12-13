//go:build windows

package capture

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wowify/wowify/companion/internal/wow"
)

// Account safety: this file only copies pixels (screen BitBlt, or PrintWindow
// of the game window's client area) and reads the window's client rectangle.
// It never opens a handle to the game process, reads its memory, or sends the
// window any input or message. Captured pixels are only returned to the caller.

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetClientRect                 = user32.NewProc("GetClientRect")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procPrintWindow                   = user32.NewProc("PrintWindow")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
)

const (
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 is the handle value -4.
	dpiPerMonitorAwareV2 = ^uintptr(3)

	errorAccessDenied = 5

	pwClientOnly        = 1
	pwRenderFullContent = 2
	srcCopy             = 0x00CC0020
)

type rect struct{ Left, Top, Right, Bottom int32 }

type bitmapInfoHeader struct {
	Size          uint32
	Width, Height int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPels, YPels  int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

var (
	dpiOnce sync.Once
	dpiErr  error
)

// EnablePerMonitorDPI makes the process per-monitor-DPI-aware (v2) so that
// window and strip coordinates are physical pixels. The program's main must
// call it once at start, before any window is queried; Capture assumes it was
// called and is not meaningful without it (coordinates would be DPI-virtualised).
// It is idempotent. If the awareness was already set (manifest or an earlier
// call) Windows answers "access denied"; that is not an error.
func EnablePerMonitorDPI() error {
	dpiOnce.Do(func() {
		r, _, e := procSetProcessDpiAwarenessContext.Call(dpiPerMonitorAwareV2)
		if r != 0 {
			return
		}
		if errors.Is(e, syscall.Errno(errorAccessDenied)) {
			return
		}
		dpiErr = fmt.Errorf("capture: SetProcessDpiAwarenessContext: %w", e)
	})
	return dpiErr
}

// gdiCapturer implements Capturer for both methods. It holds a reusable
// StripWidth x StripHeight memory bitmap and, for printwindow, a reusable
// client-sized bitmap that is re-created only when the client size changes.
//
// The screen DC is acquired and released inside every call rather than held:
// a held DC could go stale after a display-mode change or a monitor
// hot-plug, and GetDC/ReleaseDC are cheap at 20 Hz. The memory DCs are
// created from the null DC (compatible with the screen) and never touch the
// screen DC after creation; BitBlt converts formats as needed.
//
// Capture is not safe for concurrent use; call it from one goroutine. Close
// may be called more than once.
type gdiCapturer struct {
	method string

	stripDC, stripBmp, stripOld uintptr
	closed                      bool

	winDC, winBmp, winOld uintptr
	winW, winH            int

	buf [StripWidth * StripHeight * 4]byte
	img *image.RGBA
}

// New returns a Capturer for the named method: MethodScreen (also chosen for
// "") or MethodPrintWindow. Any other name is an error. The result also
// implements io.Closer; callers should Close it to free its GDI objects.
func New(method string) (Capturer, error) {
	if method == "" {
		method = MethodScreen
	}
	if method != MethodScreen && method != MethodPrintWindow {
		return nil, fmt.Errorf("capture: unknown method %q (want %q or %q)", method, MethodScreen, MethodPrintWindow)
	}
	c := &gdiCapturer{method: method, img: image.NewRGBA(image.Rect(0, 0, StripWidth, StripHeight))}
	if err := c.initStrip(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (c *gdiCapturer) initStrip() error {
	c.stripDC, _, _ = procCreateCompatibleDC.Call(0)
	if c.stripDC == 0 {
		return errors.New("capture: CreateCompatibleDC failed")
	}
	bmp, err := screenBitmap(StripWidth, StripHeight)
	if err != nil {
		return err
	}
	c.stripBmp = bmp
	c.stripOld, _, _ = procSelectObject.Call(c.stripDC, c.stripBmp)
	if c.stripOld == 0 {
		return errors.New("capture: SelectObject(strip) failed")
	}
	return nil
}

// screenBitmap creates a bitmap compatible with the screen, holding the screen
// DC only for the duration of the call.
func screenBitmap(w, h int) (uintptr, error) {
	hdc, _, _ := procGetDC.Call(0)
	if hdc == 0 {
		return 0, errors.New("capture: GetDC(0) failed")
	}
	defer procReleaseDC.Call(0, hdc)
	bmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(w), uintptr(h))
	if bmp == 0 {
		return 0, errors.New("capture: CreateCompatibleBitmap failed")
	}
	return bmp, nil
}

// Close frees the GDI objects. Safe to call twice.
func (c *gdiCapturer) Close() error {
	c.closed = true
	c.freeWindowBitmap()
	c.freeStrip()
	return nil
}

func (c *gdiCapturer) freeStrip() {
	if c.stripDC != 0 {
		if c.stripOld != 0 {
			procSelectObject.Call(c.stripDC, c.stripOld)
		}
		procDeleteDC.Call(c.stripDC)
	}
	if c.stripBmp != 0 {
		procDeleteObject.Call(c.stripBmp)
	}
	c.stripDC, c.stripBmp, c.stripOld = 0, 0, 0
}

func (c *gdiCapturer) freeWindowBitmap() {
	if c.winDC != 0 {
		if c.winOld != 0 {
			procSelectObject.Call(c.winDC, c.winOld)
		}
		procDeleteDC.Call(c.winDC)
	}
	if c.winBmp != 0 {
		procDeleteObject.Call(c.winBmp)
	}
	c.winDC, c.winBmp, c.winOld, c.winW, c.winH = 0, 0, 0, 0, 0
}

// Capture implements Capturer. It returns an error and no pixels if any step
// fails. Black pixels from a successful capture are returned as-is.
func (c *gdiCapturer) Capture(w wow.Window) ([]color.RGBA, error) {
	if c.closed {
		return nil, errors.New("capture: closed")
	}
	if c.stripDC == 0 {
		// readStrip gave the strip surface up after a failed reselect: make a
		// new one rather than fail until the program is restarted.
		if err := c.initStrip(); err != nil {
			c.freeStrip()
			return nil, err
		}
	}
	if w.Strip.Dx() != StripWidth || w.Strip.Dy() != StripHeight {
		return nil, fmt.Errorf("capture: strip rectangle is %dx%d, want %dx%d", w.Strip.Dx(), w.Strip.Dy(), StripWidth, StripHeight)
	}
	var err error
	switch c.method {
	case MethodScreen:
		err = c.blitScreen(w.Strip)
	case MethodPrintWindow:
		err = c.blitPrintWindow(w.HWND)
	default:
		err = fmt.Errorf("capture: unknown method %q", c.method)
	}
	if err != nil {
		return nil, err
	}
	if err := c.readStrip(); err != nil {
		return nil, err
	}
	return Cells(c.img)
}

// blitScreen copies only the strip rectangle from the screen DC.
func (c *gdiCapturer) blitScreen(strip image.Rectangle) error {
	hdc, _, _ := procGetDC.Call(0)
	if hdc == 0 {
		return errors.New("capture: GetDC(0) failed")
	}
	defer procReleaseDC.Call(0, hdc)
	r, _, _ := procBitBlt.Call(c.stripDC, 0, 0, StripWidth, StripHeight,
		hdc, uintptr(int32(strip.Min.X)), uintptr(int32(strip.Min.Y)), srcCopy)
	if r == 0 {
		return errors.New("capture: BitBlt(screen) failed")
	}
	return nil
}

// blitPrintWindow renders the window's client area into the client-sized
// bitmap (PW_CLIENTONLY makes bitmap coordinates equal client coordinates),
// then copies the bottom-left strip rectangle into the strip bitmap.
func (c *gdiCapturer) blitPrintWindow(hwnd uintptr) error {
	if hwnd == 0 {
		return errors.New("capture: zero window handle")
	}
	var rc rect
	if ok, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); ok == 0 {
		return errors.New("capture: GetClientRect failed")
	}
	cw, ch := int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)
	src, ok := clientStrip(cw, ch)
	if !ok {
		return fmt.Errorf("capture: client area %dx%d is smaller than the strip", cw, ch)
	}
	if err := c.ensureWindowBitmap(cw, ch); err != nil {
		return err
	}
	if r, _, _ := procPrintWindow.Call(hwnd, c.winDC, pwRenderFullContent|pwClientOnly); r == 0 {
		return errors.New("capture: PrintWindow failed")
	}
	r, _, _ := procBitBlt.Call(c.stripDC, 0, 0, StripWidth, StripHeight,
		c.winDC, uintptr(int32(src.Min.X)), uintptr(int32(src.Min.Y)), srcCopy)
	if r == 0 {
		return errors.New("capture: BitBlt(strip) failed")
	}
	return nil
}

// ensureWindowBitmap (re)creates the client-sized bitmap when the size changed.
// On failure nothing is left half-built.
func (c *gdiCapturer) ensureWindowBitmap(w, h int) error {
	if c.winDC != 0 && c.winW == w && c.winH == h {
		return nil
	}
	c.freeWindowBitmap()
	dc, _, _ := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		return errors.New("capture: CreateCompatibleDC failed")
	}
	bmp, err := screenBitmap(w, h)
	if err != nil {
		procDeleteDC.Call(dc)
		return err
	}
	old, _, _ := procSelectObject.Call(dc, bmp)
	if old == 0 {
		procDeleteObject.Call(bmp)
		procDeleteDC.Call(dc)
		return errors.New("capture: SelectObject(window) failed")
	}
	c.winDC, c.winBmp, c.winOld, c.winW, c.winH = dc, bmp, old, w, h
	return nil
}

// readStrip copies the strip bitmap into c.img. GetDIBits requires that the
// bitmap is not selected into a DC, so it is deselected for the call and
// reselected afterwards (also when GetDIBits fails). The DIB is requested
// bottom-up (positive height), the GDI default, and converted explicitly.
func (c *gdiCapturer) readStrip() error {
	if r, _, _ := procSelectObject.Call(c.stripDC, c.stripOld); r == 0 {
		return errors.New("capture: SelectObject(deselect) failed")
	}
	bmi := bitmapInfo{Header: bitmapInfoHeader{Width: StripWidth, Height: StripHeight, Planes: 1, BitCount: 32}}
	bmi.Header.Size = uint32(unsafe.Sizeof(bmi.Header))
	lines, _, _ := procGetDIBits.Call(c.stripDC, c.stripBmp, 0, StripHeight,
		uintptr(unsafe.Pointer(&c.buf[0])), uintptr(unsafe.Pointer(&bmi)), 0)
	if r, _, _ := procSelectObject.Call(c.stripDC, c.stripBmp); r == 0 {
		// The strip DC no longer holds our bitmap; make later calls fail
		// loudly instead of blitting into the wrong surface.
		procDeleteObject.Call(c.stripBmp)
		procDeleteDC.Call(c.stripDC)
		c.stripDC, c.stripBmp, c.stripOld = 0, 0, 0
		return errors.New("capture: SelectObject(reselect) failed")
	}
	if lines != StripHeight {
		return errors.New("capture: GetDIBits failed")
	}
	return bgraToRGBA(c.buf[:], StripWidth, StripHeight, false, c.img)
}
