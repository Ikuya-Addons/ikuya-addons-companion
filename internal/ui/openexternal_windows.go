//go:build windows

package ui

// openExternal: opening a checked link in the default browser.

import (
	"runtime"
	"syscall"

	"golang.org/x/sys/windows"
)

// openExternal opens a link in the default browser. Only the ones the bridge
// has already checked reach here.
func openExternal(u string) error {
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED) == nil {
			defer windows.CoUninitialize()
		}
		verb, _ := syscall.UTF16PtrFromString("open")
		file, err := syscall.UTF16PtrFromString(u)
		if err != nil {
			errc <- err
			return
		}
		errc <- windows.ShellExecute(0, verb, file, nil, nil, swShowNormal)
	}()
	return <-errc
}
