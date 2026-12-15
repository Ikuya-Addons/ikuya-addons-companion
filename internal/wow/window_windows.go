//go:build windows

package wow

import (
	"image"
	"slices"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Account safety: only EnumWindows, GetWindowTextW, IsWindowVisible,
// GetClientRect and ClientToScreen are used. No process id or handle is ever
// requested, and nothing is sent to the window.

const windowTitle = "World of Warcraft"

// windowTitle16 is windowTitle as the system returns titles, so the match in
// enumProc, which runs for every window on the desktop many times a second,
// builds no string.
var windowTitle16 = utf16.Encode([]rune(windowTitle))

var (
	user32              = windows.NewLazySystemDLL("user32.dll")
	procEnumWindows     = user32.NewProc("EnumWindows")
	procGetWindowTextW  = user32.NewProc("GetWindowTextW")
	procIsWindowVisible = user32.NewProc("IsWindowVisible")
	procGetClientRect   = user32.NewProc("GetClientRect")
	procClientToScreen  = user32.NewProc("ClientToScreen")
)

type rect struct{ Left, Top, Right, Bottom int32 }
type point struct{ X, Y int32 }

// RegistryInstall returns the install path Blizzard records for WoW.
func RegistryInstall() (string, bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\WOW6432Node\Blizzard Entertainment\World of Warcraft`, registry.QUERY_VALUE)
	if err != nil {
		return "", false
	}
	defer k.Close()
	v, _, err := k.GetStringValue("InstallPath")
	if err != nil || v == "" {
		return "", false
	}
	return v, true
}

// uninstallRoots are where Windows keeps "Apps & features" entries. Battle.net
// writes one per installed WoW flavour, each with the shared install folder.
var uninstallRoots = []struct {
	root registry.Key
	path string
}{
	{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`},
	{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
	{registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
}

// UninstallInstall returns the install folder recorded in an "Apps & features"
// entry for World of Warcraft. Many machines have no Blizzard InstallPath key
// at all (RegistryInstall), but every Battle.net install has one of these.
// Read-only: keys are opened for enumeration and value queries only.
func UninstallInstall() (string, bool) {
	var found []string
	for _, r := range uninstallRoots {
		k, err := registry.OpenKey(r.root, r.path, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		names, _ := k.ReadSubKeyNames(-1)
		k.Close()
		for _, name := range names {
			sub, err := registry.OpenKey(r.root, r.path+`\`+name, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			display, _, _ := sub.GetStringValue("DisplayName")
			loc, _, _ := sub.GetStringValue("InstallLocation")
			sub.Close()
			if isWowDisplayName(display) && loc != "" {
				found = append(found, loc)
			}
		}
	}
	return pickInstall(found, hasForever)
}

var (
	enumMu      sync.Mutex // held for a whole EnumWindows call; guards enumResults
	enumResults []Window
	enumOnce    sync.Once
	enumCB      uintptr

	// Scratch the callback fills for each window, so it allocates nothing per
	// window. Only enumProc uses them, and only while enumMu is held.
	enumBuf   [64]uint16
	enumRect  rect
	enumPoint point
)

// enumProc is the single EnumWindows callback. It always returns 1 (continue)
// and recovers from any panic, since a panic cannot unwind through Win32.
func enumProc(hwnd uintptr, _ uintptr) (ret uintptr) {
	defer func() { _ = recover(); ret = 1 }()
	if v, _, _ := syscall.SyscallN(procIsWindowVisible.Addr(), hwnd); v == 0 {
		return 1
	}
	buf, rc, pt := &enumBuf, &enumRect, &enumPoint
	n, _, _ := syscall.SyscallN(procGetWindowTextW.Addr(), hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if int(n) != len(windowTitle16) || !slices.Equal(buf[:n], windowTitle16) {
		return 1
	}
	if ok, _, _ := syscall.SyscallN(procGetClientRect.Addr(), hwnd, uintptr(unsafe.Pointer(rc))); ok == 0 {
		return 1
	}
	// ClientToScreen adds the window's origin to what the point already holds,
	// and the point is reused: it must start at the client area's own origin.
	*pt = point{}
	if ok, _, _ := syscall.SyscallN(procClientToScreen.Addr(), hwnd, uintptr(unsafe.Pointer(pt))); ok == 0 {
		return 1
	}
	// An empty client rect (a minimised window) is kept, marked Minimized.
	enumResults = append(enumResults, makeWindow(hwnd, int(rc.Right-rc.Left), int(rc.Bottom-rc.Top), image.Pt(int(pt.X), int(pt.Y))))
	return 1
}

// Windows returns every visible top-level window titled exactly "World of
// Warcraft". One whose client area is unusable (minimised) has Minimized set and
// no strip; the others carry their strip in screen coordinates. Safe for
// concurrent use; the callback is created once because Go never frees them.
func Windows() []Window {
	enumOnce.Do(func() { enumCB = syscall.NewCallback(enumProc) })
	enumMu.Lock()
	defer enumMu.Unlock()
	enumResults = nil
	procEnumWindows.Call(enumCB, 0)
	out := enumResults
	enumResults = nil
	return out
}
