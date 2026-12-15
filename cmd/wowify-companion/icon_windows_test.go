package main

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"

	"github.com/wowify/wowify/companion/internal/tray"
)

func TestIconIsTheRepositorysLogo(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "logos", "wowify.ico"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(src, iconICO) {
		t.Fatal("icon.ico differs from logos/wowify.ico; copy it over and run: go run genicon.go")
	}
}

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
