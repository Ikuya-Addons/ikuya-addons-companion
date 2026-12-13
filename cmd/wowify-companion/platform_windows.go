//go:build windows

package main

import "golang.org/x/sys/windows"

// openFile opens path with its default handler. Only ever called with the
// companion's own log file.
func openFile(path string) error {
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(path), nil, nil, windows.SW_SHOWNORMAL)
}
