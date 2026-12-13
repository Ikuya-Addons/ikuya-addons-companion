//go:build windows

package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

// acquireInstance takes the single-instance mutex. The handle must be kept for
// the life of the process; held is false when another instance owns it.
func acquireInstance() (h windows.Handle, held bool, err error) {
	name, err := windows.UTF16PtrFromString(`Local\WoWifyCompanion`)
	if err != nil {
		return 0, false, err
	}
	h, err = windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return h, true, nil
}

func releaseInstance(h windows.Handle) { _ = windows.CloseHandle(h) }

// openFile opens path with its default handler. Only ever called with the
// companion's own log file.
func openFile(path string) error {
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(path), nil, nil, windows.SW_SHOWNORMAL)
}
