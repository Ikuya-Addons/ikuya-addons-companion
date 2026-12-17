//go:build windows

package capture

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/wow"
)

// Account safety: this file only copies pixels (screen BitBlt, or PrintWindow
// of the game window's client area), reads the window's client rectangle, and
// asks the desktop which window is on top at the strip's two ends.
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
	procWindowFromPoint               = user32.NewProc("WindowFromPoint")
	procGetAncestor                   = user32.NewProc("GetAncestor")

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
	gaRoot              = 2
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
// The screen method reads the screen only while the game is the top window at
// both ends of the strip. While another window covers it, the screen would
// show that window's pixels, so the strip is read with PrintWindow instead, at
// most once per coveredInterval, and the client-sized bitmap is freed again
// when the strip is back on screen.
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

	covered coveredCache

	// Reused by every capture, which the one goroutine that calls it never
	// overlaps: the DIB header and pixel buffer GetDIBits fills, the image
	// they are converted into, and the cells handed back.
	bmi   bitmapInfo
	buf   [StripWidth * StripHeight * 4]byte
	img   *image.RGBA
	cells [link.StripCells]color.RGBA
}

// coveredInterval is the least time between two PrintWindow reads of a covered
// strip. PrintWindow renders the whole client area, so it costs far more than
// the screen read; the addon holds every frame for a second, so ten reads a
// second still see each one.
const coveredInterval = 100 * time.Millisecond

// coveredCache remembers the last covered read, so that a capture asked for
// sooner than coveredInterval after it is answered without another PrintWindow.
type coveredCache struct {
	hwnd  uintptr
	at    time.Time
	cells []color.RGBA
}

// get copies the remembered cells into dst if they are for hwnd and younger
// than coveredInterval.
func (cc *coveredCache) get(dst []color.RGBA, hwnd uintptr, now time.Time) ([]color.RGBA, bool) {
	if cc.cells == nil || cc.hwnd != hwnd || now.Sub(cc.at) >= coveredInterval {
		return nil, false
	}
	return dst[:copy(dst, cc.cells)], true
}

func (cc *coveredCache) put(hwnd uintptr, now time.Time, cells []color.RGBA) {
	cc.hwnd, cc.at = hwnd, now
	cc.cells = append(cc.cells[:0], cells...)
}

func (cc *coveredCache) clear() { *cc = coveredCache{} }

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
	c.bmi = bitmapInfo{Header: bitmapInfoHeader{Width: StripWidth, Height: StripHeight, Planes: 1, BitCount: 32}}
	c.bmi.Header.Size = uint32(unsafe.Sizeof(c.bmi.Header))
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
// fails. Black pixels from a successful capture are returned as-is. The cells
// are the capturer's own and are overwritten by the next Capture: a caller
// that keeps them copies them.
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
	switch c.method {
	case MethodScreen:
		if !stripOnScreen(w) {
			return c.captureCovered(w.HWND)
		}
		if c.winDC != 0 {
			c.freeWindowBitmap()
			c.covered.clear()
		}
		return c.finish(c.blitScreen(w.Strip))
	case MethodPrintWindow:
		return c.finish(c.blitPrintWindow(w.HWND))
	default:
		return nil, fmt.Errorf("capture: unknown method %q", c.method)
	}
}

// finish turns the strip bitmap into cells, unless the blit before it failed.
func (c *gdiCapturer) finish(blitErr error) ([]color.RGBA, error) {
	if blitErr != nil {
		return nil, blitErr
	}
	if err := c.readStrip(); err != nil {
		return nil, err
	}
	return cellsInto(c.cells[:], c.img)
}

// captureCovered reads a strip that is not on screen, with PrintWindow, no more
// often than coveredInterval; in between it repeats the last read. The engine
// acts on a frame once, so a repeated frame does nothing.
func (c *gdiCapturer) captureCovered(hwnd uintptr) ([]color.RGBA, error) {
	now := time.Now()
	if cells, ok := c.covered.get(c.cells[:], hwnd, now); ok {
		return cells, nil
	}
	cells, err := c.finish(c.blitPrintWindow(hwnd))
	if err != nil {
		c.covered.clear()
		return nil, err
	}
	c.covered.put(hwnd, now, cells)
	return cells, nil
}

// stripOnScreen reports whether the game window is the top window at both ends
// of its strip, which is when the screen shows the strip itself.
func stripOnScreen(w wow.Window) bool {
	if w.HWND == 0 {
		return true // no window to ask about: read the rectangle as given
	}
	return topWindowAt(w.Strip.Min.X, w.Strip.Min.Y) == w.HWND &&
		topWindowAt(w.Strip.Max.X-1, w.Strip.Max.Y-1) == w.HWND
}

// topWindowAt returns the top-level window shown at a screen point, or 0.
func topWindowAt(x, y int) uintptr {
	// WindowFromPoint takes a POINT by value: two 32-bit fields in one
	// 64-bit argument.
	pt := uintptr(uint32(int32(x))) | uintptr(uint32(int32(y)))<<32
	h, _, _ := syscall.SyscallN(procWindowFromPoint.Addr(), pt)
	if h == 0 {
		return 0
	}
	root, _, _ := syscall.SyscallN(procGetAncestor.Addr(), h, gaRoot)
	return root
}

// blitScreen copies only the strip rectangle from the screen DC.
func (c *gdiCapturer) blitScreen(strip image.Rectangle) error {
	hdc, _, _ := syscall.SyscallN(procGetDC.Addr(), 0)
	if hdc == 0 {
		return errors.New("capture: GetDC(0) failed")
	}
	// SyscallN rather than Call throughout the per-capture path: Call's
	// variadic slice is allocated on the heap, SyscallN's is not.
	r, _, _ := syscall.SyscallN(procBitBlt.Addr(), c.stripDC, 0, 0, StripWidth, StripHeight,
		hdc, uintptr(int32(strip.Min.X)), uintptr(int32(strip.Min.Y)), srcCopy)
	syscall.SyscallN(procReleaseDC.Addr(), 0, hdc)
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
	r, _, _ := syscall.SyscallN(procBitBlt.Addr(), c.stripDC, 0, 0, StripWidth, StripHeight,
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
	if r, _, _ := syscall.SyscallN(procSelectObject.Addr(), c.stripDC, c.stripOld); r == 0 {
		return errors.New("capture: SelectObject(deselect) failed")
	}
	lines, _, _ := syscall.SyscallN(procGetDIBits.Addr(), c.stripDC, c.stripBmp, 0, StripHeight,
		uintptr(unsafe.Pointer(&c.buf[0])), uintptr(unsafe.Pointer(&c.bmi)), 0)
	if r, _, _ := syscall.SyscallN(procSelectObject.Addr(), c.stripDC, c.stripBmp); r == 0 {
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
