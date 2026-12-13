//go:build windows

package main

import (
	"errors"
	"sync"

	"golang.org/x/sys/windows"
)

// Account safety: everything here is the program's own named kernel objects
// (a mutex and an event in the user's session). Nothing opens, inspects or
// messages another process or window.

const openEventName = `Local\WoWifyCompanionOpen`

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

// signalRunningInstance asks the running instance to open its window. It
// reports whether that instance's event existed.
func signalRunningInstance() bool {
	name, err := windows.UTF16PtrFromString(openEventName)
	if err != nil {
		return false
	}
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	return windows.SetEvent(h) == nil
}

// safely runs f and swallows a panic: the handler is the window, which must
// never take the program down.
func safely(f func()) {
	defer func() { _ = recover() }()
	f()
}

// watchOpenRequests creates the open-request event and calls onOpen on its
// own goroutine each time another launch signals it. stop ends the goroutine and
// closes the handles; it is safe to call more than once.
func watchOpenRequests(onOpen func()) (stop func()) {
	name, err := windows.UTF16PtrFromString(openEventName)
	if err != nil {
		return func() {}
	}
	ev, err := windows.CreateEvent(nil, 0, 0, name) // auto-reset
	if ev == 0 {
		return func() {}
	}
	_ = err // ERROR_ALREADY_EXISTS still returns a usable handle
	stopEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(ev)
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		handles := []windows.Handle{stopEv, ev}
		for {
			r, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
			if err != nil || r != windows.WAIT_OBJECT_0+1 {
				return // stop requested, or the wait failed
			}
			go safely(onOpen)
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = windows.SetEvent(stopEv)
			<-done
			_ = windows.CloseHandle(ev)
			_ = windows.CloseHandle(stopEv)
		})
	}
}
