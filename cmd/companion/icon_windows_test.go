package main

import (
	"syscall"
	"testing"
	"unsafe"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/tray"
)

// Windows must accept the picture the tray would pick at each common size.
func TestWindowsAcceptsTheTrayIcon(t *testing.T) {
	create := syscall.NewLazyDLL("user32.dll").NewProc("CreateIconFromResourceEx")
	destroy := syscall.NewLazyDLL("user32.dll").NewProc("DestroyIcon")
	for _, size := range []int{16, 20, 24, 32} {
		img, err := tray.PickICOEntry(iconICO, size)
		if err != nil {
			t.Fatalf("%d px: %v", size, err)
		}
		h, _, e := create.Call(uintptr(unsafe.Pointer(&img[0])), uintptr(len(img)), 1, 0x00030000, uintptr(size), uintptr(size), 0)
		if h == 0 {
			t.Fatalf("%d px: Windows refused the picture: %v", size, e)
		}
		_, _, _ = destroy.Call(h)
	}
}
