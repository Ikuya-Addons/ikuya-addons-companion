//go:build windows

package main

import (
	"errors"
	"runtime"

	"golang.org/x/sys/windows"
)

var errNotSpotifyPage = errors.New("that page cannot be opened from here")

// openSpotifyPage opens one of the Spotify pages the account section uses
// (see spotifyPage) in the default browser, and returns once the shell has
// taken it. Nothing else is ever opened through it.
func openSpotifyPage(u string) error {
	if !spotifyPage(u) {
		return errNotSpotifyPage
	}
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED) == nil {
			defer windows.CoUninitialize()
		}
		errc <- windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(u), nil, nil, windows.SW_SHOWNORMAL)
	}()
	return <-errc
}
