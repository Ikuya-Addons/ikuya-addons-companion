//go:build windows

package tray

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// Account safety: this file only creates and talks to the program's own hidden
// window, its notification icon and its popup menu. It never enumerates,
// opens or messages any other window or process.

// Item is a menu entry. OnClick runs on the tray thread and must not block.
type Item struct {
	Label   string
	OnClick func()
}

// Log receives diagnostics (icon fallback, failed adds) when it is set.
var Log func(format string, args ...any)

func logf(format string, args ...any) {
	if Log != nil {
		Log(format, args...)
	}
}

const (
	wmDestroy  = 0x0002
	wmClose    = 0x0010
	wmTimer    = 0x0113
	wmNull     = 0x0000
	wmLButtonU = 0x0202
	wmRButtonU = 0x0205
	wmContextM = 0x007B
	wmCallback = 0x0400 + 1 // WM_USER+1
	wmNotify   = 0x8000 + 1 // WM_APP+1: a queued balloon is waiting

	ninBalloonUserClick = 0x0400 + 5 // NIN_BALLOONUSERCLICK

	nifInfo  = 0x10
	niifInfo = 0x1

	// Limits of szInfoTitle and szInfo, less the terminating NUL.
	balloonTitleMax = 63
	balloonTextMax  = 255
	maxPending      = 8

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4

	mfString    = 0x0
	mfGrayed    = 0x1
	mfDisabled  = 0x2
	mfSeparator = 0x800

	tpmRightButton = 0x2
	tpmReturnCmd   = 0x100
	tpmBottomAlign = 0x20

	smCxSmIcon = 49
	idiApp     = 32512
	timerID    = 1
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW      = user32.NewProc("RegisterClassExW")
	procUnregisterClassW      = user32.NewProc("UnregisterClassW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDefWindowProcW        = user32.NewProc("DefWindowProcW")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostMessageW          = user32.NewProc("PostMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procSetTimer              = user32.NewProc("SetTimer")
	procKillTimer             = user32.NewProc("KillTimer")
	procCreatePopupMenu       = user32.NewProc("CreatePopupMenu")
	procAppendMenuW           = user32.NewProc("AppendMenuW")
	procTrackPopupMenu        = user32.NewProc("TrackPopupMenu")
	procDestroyMenu           = user32.NewProc("DestroyMenu")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procGetCursorPos          = user32.NewProc("GetCursorPos")
	procRegisterWindowMessage = user32.NewProc("RegisterWindowMessageW")
	procLoadIconW             = user32.NewProc("LoadIconW")
	procCreateIconFromRes     = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon           = user32.NewProc("DestroyIcon")
	procGetSystemMetrics      = user32.NewProc("GetSystemMetrics")
	procShellNotifyIconW      = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW      = kernel32.NewProc("GetModuleHandleW")
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

type guid struct {
	D1 uint32
	D2 uint16
	D3 uint16
	D4 [8]byte
}

type notifyIconData struct {
	Size            uint32
	Hwnd            uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            uintptr
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GUIDItem        guid
	BalloonIcon     uintptr
}

// state is the one tray; only one Run may be active at a time.
var (
	mu          sync.Mutex
	curHwnd     uintptr
	quitEarly   bool
	wndProcOnce sync.Once
	wndProcPtr  uintptr
	cur         *tray
)

type tray struct {
	hwnd       uintptr
	icon       uintptr
	ownIcon    bool
	status     func() string
	menuStatus func() string
	items      []Item
	lastTip    string
	added      bool
	taskbarMsg uint32
	onActivate func()
	onReady    func()
	pending    []balloon // guarded by mu
}

type balloon struct{ title, text string }

// Options are the optional behaviours of RunWith.
type Options struct {
	// OnActivate runs (on its own goroutine) for a left click on the icon and
	// for a click on a notification. When nil, a left click shows the menu.
	OnActivate func()
	// OnReady runs once, on its own goroutine, after the icon has been added
	// to the notification area. Notify does nothing before that point.
	OnReady func()
	// MenuStatus is the first line of the menu. A menu line has no length
	// limit, so it can say in full what the tooltip had to shorten. When
	// nil, the menu shows the same text as the tooltip.
	MenuStatus func() string
}

// Notify shows a balloon from the tray icon. It is safe from any goroutine and
// does nothing before Run has created its window or after Run has returned.
// A click on the balloon calls OnActivate. A notification with no title and no
// text is ignored.
func Notify(title, text string) {
	if title == "" && text == "" {
		return
	}
	mu.Lock()
	t, h := cur, curHwnd
	if t == nil || h == 0 {
		mu.Unlock()
		return
	}
	if len(t.pending) >= maxPending {
		t.pending = t.pending[1:]
	}
	t.pending = append(t.pending, balloon{title, text})
	mu.Unlock()
	procPostMessageW.Call(h, wmNotify, 0, 0)
}

// Quit asks the running Run to return. It is safe from any goroutine, and
// before Run has created its window (the quit is then honoured at start).
func Quit() {
	mu.Lock()
	h := curHwnd
	if h == 0 {
		quitEarly = true
	}
	mu.Unlock()
	if h != 0 {
		procPostMessageW.Call(h, wmClose, 0, 0)
	}
}

// Run shows the icon and serves its menu until Quit is called, then removes
// the icon and returns nil. It blocks, running the message loop on its own
// OS thread.
func Run(icon []byte, status func() string, items []Item) error {
	return RunWith(icon, status, items, Options{})
}

// RunWith is Run with options.
func RunWith(icon []byte, status func() string, items []Item, o Options) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		done <- run(icon, status, items, o)
	}()
	return <-done
}

func utf16z(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func loadIcon(ico []byte) (h uintptr, own bool) {
	cx, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	if cx == 0 {
		cx = 16
	}
	img, err := PickICOEntry(ico, int(cx))
	if err == nil {
		r, _, e := procCreateIconFromRes.Call(uintptr(unsafe.Pointer(&img[0])), uintptr(len(img)), 1, 0x00030000, cx, cx, 0)
		if r != 0 {
			return r, true
		}
		err = fmt.Errorf("CreateIconFromResourceEx: %w", e)
	}
	logf("tray: icon unavailable (%v); using the stock application icon", err)
	r, _, _ := procLoadIconW.Call(0, idiApp)
	return r, false
}

func run(icon []byte, status func() string, items []Item, o Options) error {
	t := &tray{status: status, items: items, menuStatus: o.MenuStatus, onActivate: o.OnActivate, onReady: o.OnReady}
	wndProcOnce.Do(func() { wndProcPtr = syscall.NewCallback(wndProc) })

	hinst, _, _ := procGetModuleHandleW.Call(0)
	className := utf16z("WoWifyCompanionTray")
	wc := wndClassEx{Instance: hinst, WndProc: wndProcPtr, ClassName: className}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if r, _, e := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("tray: RegisterClassExW: %w", e)
	}
	defer procUnregisterClassW.Call(uintptr(unsafe.Pointer(className)), hinst)

	mu.Lock()
	cur = t
	mu.Unlock()
	hwnd, _, e := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(utf16z(brand.Name))),
		0, 0, 0, 0, 0, 0, 0, hinst, 0)
	if hwnd == 0 {
		mu.Lock()
		cur = nil
		mu.Unlock()
		return fmt.Errorf("tray: CreateWindowExW: %w", e)
	}
	t.hwnd = hwnd
	t.icon, t.ownIcon = loadIcon(icon)
	tm, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(utf16z("TaskbarCreated"))))
	t.taskbarMsg = uint32(tm)

	mu.Lock()
	curHwnd = hwnd
	early := quitEarly
	mu.Unlock()

	t.notify(nimAdd)
	procSetTimer.Call(hwnd, timerID, 1000, 0)
	if early {
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 { // WM_QUIT, or an error
			if int32(r) < 0 {
				logf("tray: GetMessageW failed; leaving the message loop")
			}
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	mu.Lock()
	curHwnd, cur, quitEarly = 0, nil, false
	mu.Unlock()
	if t.ownIcon && t.icon != 0 {
		procDestroyIcon.Call(t.icon)
	}
	return nil
}

// notify sends NIM_ADD / NIM_MODIFY / NIM_DELETE for the current tooltip.
func (t *tray) notify(op uintptr) bool {
	nid := notifyIconData{Hwnd: t.hwnd, ID: 1, Flags: nifMessage | nifIcon | nifTip, CallbackMessage: wmCallback, Icon: t.icon}
	nid.Size = uint32(unsafe.Sizeof(nid))
	tip := TruncateTooltip(t.currentStatus())
	u := utf16.Encode([]rune(tip))
	copy(nid.Tip[:len(nid.Tip)-1], u)
	r, _, _ := procShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(&nid)))
	if op != nimDelete {
		if r != 0 {
			t.lastTip = tip
		}
		if op == nimAdd {
			t.added = r != 0
			if r == 0 {
				logf("tray: Shell_NotifyIcon(NIM_ADD) failed; will retry")
			} else if f := t.onReady; f != nil {
				t.onReady = nil
				go func() {
					defer func() {
						if r := recover(); r != nil {
							logf("tray: ready handler panic: %v", r)
						}
					}()
					f()
				}()
			}
		}
	}
	return r != 0
}

// showBalloons shows every queued balloon. It runs on the icon's own thread.
func (t *tray) showBalloons() {
	mu.Lock()
	list := t.pending
	t.pending = nil
	mu.Unlock()
	if !t.added {
		return
	}
	for _, b := range list {
		nid := notifyIconData{Hwnd: t.hwnd, ID: 1, Flags: nifInfo, InfoFlags: niifInfo}
		nid.Size = uint32(unsafe.Sizeof(nid))
		copy(nid.InfoTitle[:len(nid.InfoTitle)-1], utf16.Encode([]rune(truncateUTF16(b.title, balloonTitleMax))))
		copy(nid.Info[:len(nid.Info)-1], utf16.Encode([]rune(truncateUTF16(b.text, balloonTextMax))))
		procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	}
}

// activate calls OnActivate on a new goroutine so a slow handler cannot stall
// the message loop.
func (t *tray) activate() {
	f := t.onActivate
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logf("tray: activate handler panic: %v", r)
			}
		}()
		f()
	}()
}

func (t *tray) currentStatus() string {
	defer func() { _ = recover() }()
	if t.status == nil {
		return ""
	}
	return t.status()
}

func (t *tray) menuText() string {
	defer func() { _ = recover() }()
	if t.menuStatus == nil {
		return t.currentStatus()
	}
	return t.menuStatus()
}

func (t *tray) onTimer() {
	if !t.added {
		t.notify(nimAdd)
		return
	}
	if TruncateTooltip(t.currentStatus()) != t.lastTip {
		t.notify(nimModify)
	}
}

func (t *tray) showMenu() {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	procAppendMenuW.Call(menu, mfString|mfGrayed|mfDisabled, 0, uintptr(unsafe.Pointer(utf16z(t.menuText()))))
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	for i, it := range t.items {
		procAppendMenuW.Call(menu, mfString, uintptr(i+1), uintptr(unsafe.Pointer(utf16z(it.Label))))
	}
	var pt struct{ X, Y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// Required so the menu closes when the user clicks elsewhere.
	procSetForegroundWindow.Call(t.hwnd)
	id, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmBottomAlign,
		uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	procPostMessageW.Call(t.hwnd, wmNull, 0, 0)
	if id >= 1 && int(id) <= len(t.items) {
		if f := t.items[id-1].OnClick; f != nil {
			func() {
				defer func() {
					if r := recover(); r != nil {
						logf("tray: menu handler panic: %v", r)
					}
				}()
				f()
			}()
		}
	}
}

func wndProc(hwnd, m, wparam, lparam uintptr) uintptr {
	mu.Lock()
	t := cur
	mu.Unlock()
	if t != nil && hwnd == t.hwnd {
		switch uint32(m) {
		case wmCallback:
			switch uint32(lparam & 0xFFFF) {
			case wmLButtonU:
				if t.onActivate != nil {
					t.activate()
				} else {
					t.showMenu()
				}
			case wmRButtonU, wmContextM:
				t.showMenu()
			case ninBalloonUserClick:
				if t.onActivate != nil {
					t.activate()
				}
			}
			return 0
		case wmNotify:
			t.showBalloons()
			return 0
		case wmTimer:
			if wparam == timerID {
				t.onTimer()
			}
			return 0
		case wmClose:
			logf("tray: close requested")
			procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			procKillTimer.Call(hwnd, timerID)
			t.notify(nimDelete)
			procPostQuitMessage.Call(0)
			return 0
		}
		if t.taskbarMsg != 0 && uint32(m) == t.taskbarMsg {
			t.added = false
			t.notify(nimAdd) // Explorer restarted: the icon is gone
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, m, wparam, lparam)
	return r
}
