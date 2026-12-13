//go:build windows

package main

import (
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Builds the dialog and reads its options back without showing it, which
// exercises the class and interface ids and the slots used to configure it.
func TestFolderDialogIsConfiguredWithoutShowing(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		t.Skipf("COM: %v", err)
	}
	defer windows.CoUninitialize()

	for _, start := range []string{"", t.TempDir(), `C:\no\such\folder`} {
		d, err := newFolderDialog(start)
		if err != nil {
			t.Skipf("no folder dialog here: %v", err)
		}
		out := newOut()
		if int32(call(d.dlg, slotGetOptions, uintptr(unsafe.Pointer(&out.opts)))) < 0 {
			t.Fatal("GetOptions failed")
		}
		if out.opts&fosPickFolders == 0 || out.opts&fosForceFileSystem == 0 {
			t.Fatalf("options %#x lack the folder picking flags", out.opts)
		}
		d.close()
	}
}
