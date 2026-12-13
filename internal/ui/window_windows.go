//go:build windows

package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"

	"github.com/wowify/wowify/companion/internal/config"
)

// The window runs on one dedicated, locked OS thread with its own message
// loop and its own COM apartment; the tray keeps its own thread. Everything
// that touches the WebView happens on that thread. Messages from the page are
// answered on a worker goroutine so that a slow action (a folder dialog) never
// freezes the window, and replies are posted back to the window thread.

// ErrRuntimeMissing is returned by Open when the WebView2 runtime is not
// installed.
var ErrRuntimeMissing = errors.New("the Microsoft Edge WebView2 runtime is not installed")

const (
	// Client area in logical pixels at 96 DPI.
	clientW, clientH = 400, 560

	className = "WoWifyWindow"
	title     = "WoWify"

	closeWait     = 5 * time.Second  // how long Open waits for a closing window to end
	createTimeout = 25 * time.Second // the binding waits forever if the runtime never answers
	showFallback  = 3000             // ms: show the window even if the page never reports in

	wmSize       = 0x0005
	wmClose      = 0x0010
	wmDestroy    = 0x0002
	wmTimer      = 0x0113
	wmDpiChanged = 0x02E0
	wmApp        = 0x8000
	wmOut        = wmApp + 1 // replies are waiting for the page
	wmFocus      = wmApp + 2 // Open was called again: bring the window forward
	wmWatchdog   = wmApp + 3 // creation took too long
	wmTheme      = wmApp + 4 // the page reports night (1) or day (0)

	wsCaption     = 0x00C00000
	wsSysMenu     = 0x00080000
	wsMinimizeBox = 0x00020000
	wsStyle       = wsCaption | wsSysMenu | wsMinimizeBox // fixed size: no thick frame, no maximise box

	swShowNormal = 1
	swShow       = 5
	swRestore    = 9

	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010

	spiGetWorkArea = 0x0030
	idiApplication = 32512
	idcArrow       = 32512
	cwUseDefault   = 0x80000000

	dwmUseImmersiveDarkMode    = 20
	dwmUseImmersiveDarkModeOld = 19
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")

	pRegisterClassExW   = user32.NewProc("RegisterClassExW")
	pCreateWindowExW    = user32.NewProc("CreateWindowExW")
	pDefWindowProcW     = user32.NewProc("DefWindowProcW")
	pGetMessageW        = user32.NewProc("GetMessageW")
	pTranslateMessage   = user32.NewProc("TranslateMessage")
	pDispatchMessageW   = user32.NewProc("DispatchMessageW")
	pPostMessageW       = user32.NewProc("PostMessageW")
	pPostQuitMessage    = user32.NewProc("PostQuitMessage")
	pDestroyWindow      = user32.NewProc("DestroyWindow")
	pShowWindow         = user32.NewProc("ShowWindow")
	pIsIconic           = user32.NewProc("IsIconic")
	pSetForegroundWin   = user32.NewProc("SetForegroundWindow")
	pSetWindowPos       = user32.NewProc("SetWindowPos")
	pGetClientRect      = user32.NewProc("GetClientRect")
	pAdjustWindowRectEx = user32.NewProc("AdjustWindowRectEx")
	pAdjustRectForDpi   = user32.NewProc("AdjustWindowRectExForDpi")
	pGetDpiForWindow    = user32.NewProc("GetDpiForWindow")
	pSystemParamsInfoW  = user32.NewProc("SystemParametersInfoW")
	pLoadCursorW        = user32.NewProc("LoadCursorW")
	pLoadIconW          = user32.NewProc("LoadIconW")
	pSetTimer           = user32.NewProc("SetTimer")
	pKillTimer          = user32.NewProc("KillTimer")
	pGetModuleHandleW   = kernel32.NewProc("GetModuleHandleW")
	pDwmSetWindowAttr   = dwmapi.NewProc("DwmSetWindowAttribute")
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

type rect struct{ Left, Top, Right, Bottom int32 }

// RuntimeInstalled reports whether the WebView2 runtime is present. It reads
// the registry only; no window or process is created.
func RuntimeInstalled() bool {
	v, err := webviewloader.GetAvailableCoreWebView2BrowserVersionString("")
	return err == nil && v != ""
}

// window is one open window and everything that lives and dies with it.
type window struct {
	model Model

	hwnd     atomic.Uintptr
	closing  atomic.Bool
	closeReq atomic.Bool
	done     chan struct{} // closed when the window thread has finished

	jobs chan job    // work for the model, in order
	out  chan []byte // replies to post to the page
	quit chan struct{}

	signalOnce sync.Once
	ready      chan error // receives nil once shown, or the reason it could not be

	mu   sync.Mutex
	page string // page to switch to when the window comes forward

	// The fields below belong to the window thread.
	wc       *edge.Chromium
	ctrl     *edge.ICoreWebView2Controller
	view     *edge.ICoreWebView2
	creating bool
	shown    bool
	night    bool
	failure  error
	ctrlShut bool
}

var (
	host struct {
		mu sync.Mutex
		w  *window
	}
	isOpen  atomic.Bool
	current atomic.Pointer[window]

	classOnce sync.Once
	classErr  error
	cur       *window // read by the window procedure; touched on the window thread only
	wndProc   uintptr
	quietLog  sync.Once
)

// IsOpen reports whether the window is showing.
func IsOpen() bool { return isOpen.Load() }

// Close closes the window if it is open. It is safe from any goroutine.
func Close() {
	if w := current.Load(); w != nil {
		w.postClose()
	}
}

func (w *window) postClose() {
	w.closeReq.Store(true)
	if h := w.hwnd.Load(); h != 0 {
		pPostMessageW.Call(h, wmClose, 0, 0)
	}
}

// Open shows the window, or brings it forward when it is already open. page,
// when not empty, asks the model to switch to that page ("setup", "settings"
// or "updates"). It returns once the window is on screen, or with the reason it
// could not be. It never exits the process and never hangs.
func Open(m Model, page string) error {
	if m == nil {
		return errors.New("window: no model")
	}
	host.mu.Lock()
	defer host.mu.Unlock()

	if w := host.w; w != nil {
		select {
		case <-w.done:
		default:
			if w.closing.Load() || w.closeReq.Load() {
				// A window that is closing (or has been asked to) must not be
				// reported as open: wait for it to end, then open a fresh one.
				select {
				case <-w.done:
				case <-time.After(closeWait):
					return errors.New("the previous window is still closing")
				}
			} else {
				w.mu.Lock()
				w.page = page
				w.mu.Unlock()
				pPostMessageW.Call(w.hwnd.Load(), wmFocus, 0, 0)
				return nil
			}
		}
		host.w = nil
	}

	if !RuntimeInstalled() {
		return ErrRuntimeMissing
	}
	dir, err := dataDir()
	if err != nil {
		return err
	}
	quietLog.Do(silenceBindingLog)

	w := &window{
		done:  make(chan struct{}),
		jobs:  make(chan job, 64),
		out:   make(chan []byte, 64),
		quit:  make(chan struct{}),
		ready: make(chan error, 1),
		page:  page,
	}
	w.model = withHost(m, openExternal, w.onTheme)
	host.w = w
	current.Store(w)
	go w.work()
	go w.run(dir)

	select {
	case err := <-w.ready:
		if err != nil {
			<-w.done
			host.w = nil
			return err
		}
		return nil
	case <-time.After(createTimeout + 10*time.Second):
		w.postClose()
		return errors.New("the window did not open in time")
	}
}

// silenceBindingLog turns the standard logger off for the whole process, once.
// The WebView binding reports through it, the companion's own log holds rare
// events only, and nothing else in this program uses the standard logger.
// Errors still come back from Open.
func silenceBindingLog() { log.SetOutput(io.Discard) }

// dataDir is the WebView's user-data folder, under the companion's own
// per-user folder.
func dataDir() (string, error) {
	cfg := config.DefaultPath()
	if cfg == "" {
		return "", errors.New("no per-user folder is available for the window's data")
	}
	dir := filepath.Join(filepath.Dir(cfg), "WebView2")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// signal reports the outcome of Open, once.
func (w *window) signal(err error) {
	w.signalOnce.Do(func() { w.ready <- err })
}

// fail records the first failure.
func (w *window) fail(err error) {
	if w.failure == nil {
		w.failure = err
	}
}

// webviewError carries an error the binding reported. The binding exits the
// whole process after reporting one; panicking out of its callback instead
// unwinds to the window thread's recover, which tears the window down.
type webviewError struct{ err error }

func (e webviewError) Error() string { return e.err.Error() }

func (w *window) run(dir string) {
	runtime.LockOSThread() // never unlocked: the thread ends with this goroutine
	defer close(w.done)
	defer func() {
		isOpen.Store(false)
		current.CompareAndSwap(w, nil)
	}()

	// One COM apartment brackets both creation and teardown: the controller is
	// closed and released on the thread that made it, inside the apartment.
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		w.closing.Store(true)
		w.fail(fmt.Errorf("window: %w", err))
		w.signal(w.failure)
		close(w.quit)
		return
	}
	defer windows.CoUninitialize() // runs before the deferred bookkeeping above

	err := w.protected(func() error { return w.create(dir) })
	if err != nil && w.failure == nil {
		w.failure = err
	}
	if terr := w.protected(func() error { w.teardown(); return nil }); terr != nil && w.failure == nil {
		w.failure = terr
	}
	switch {
	case w.failure != nil:
		w.signal(w.failure)
	case !w.shown:
		w.signal(errors.New("the window closed before it was shown"))
	}
	close(w.quit)
}

// protected runs fn and turns a panic (from the binding's error path or from a
// bug) into an error, so one bad window never takes the process with it.
func (w *window) protected(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if we, ok := r.(webviewError); ok {
				err = we.err
			} else {
				err = fmt.Errorf("window: %v", r)
			}
		}
	}()
	return fn()
}

func (w *window) create(dir string) error {
	hinst, _, _ := pGetModuleHandleW.Call(0)
	classOnce.Do(func() { classErr = registerClass(hinst) })
	if classErr != nil {
		return classErr
	}

	cur = w
	w.creating = true
	cn, _ := syscall.UTF16PtrFromString(className)
	tt, _ := syscall.UTF16PtrFromString(title)
	h, _, callErr := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cn)), uintptr(unsafe.Pointer(tt)), wsStyle,
		cwUseDefault, cwUseDefault, clientW, clientH, 0, 0, hinst, 0)
	if h == 0 {
		return fmt.Errorf("window: CreateWindowEx: %v", callErr)
	}
	w.hwnd.Store(h)
	w.place(h)

	// The binding waits forever when the runtime never answers, so a watchdog
	// asks the window to stop waiting.
	dog := time.AfterFunc(createTimeout, func() { pPostMessageW.Call(h, wmWatchdog, 0, 0) })
	err := w.attach(h, dir)
	dog.Stop()
	w.creating = false
	if err != nil {
		return err
	}
	if w.failure != nil {
		return w.failure
	}
	if w.closeReq.Load() {
		return errors.New("the window was closed while it was opening")
	}

	w.mu.Lock()
	page := w.page
	w.mu.Unlock()
	w.switchPage(page)

	pSetTimer.Call(h, 1, showFallback, 0)
	w.wc.Navigate(origin + "/index.html")
	return w.pump()
}

// browserArgs are passed to the WebView2 runtime when it starts.
var browserArgs = []string{
	"--disable-background-networking",
	"--disable-component-update",
	"--disable-sync",
	"--no-first-run",
	"--disable-features=msSmartScreenProtection",
}

// attach creates the WebView inside the window and locks it down.
func (w *window) attach(h uintptr, dir string) error {
	wc := edge.NewChromium()
	wc.DataPath = dir
	// The page is served from memory and needs no network, so the runtime's
	// own background traffic is switched off as far as its switches allow.
	wc.AdditionalBrowserArgs = browserArgs
	wc.SetErrorCallback(func(err error) { w.onBindingError(err) })
	wc.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
	wc.WebResourceRequestedCallback = func(req *edge.ICoreWebView2WebResourceRequest, args *edge.ICoreWebView2WebResourceRequestedEventArgs) {
		uri, err := req.GetUri()
		if err != nil {
			return
		}
		status, reason, headers, body := serve(uri)
		// CreateWebResourceResponse drops its content argument in this binding
		// version, so the body is set separately.
		resp, err := wc.Environment().CreateWebResourceResponse(nil, status, reason, headers)
		if err != nil {
			return
		}
		resp.PutByteContent(body)
		args.PutResponse(resp)
		resp.Release()
	}
	wc.MessageCallback = func(message string, _ *edge.ICoreWebView2, args *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		src, err := args.GetSource()
		if err != nil || !originOK(src) {
			return
		}
		w.submit([]byte(message))
	}
	w.wc = wc

	var embedErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				embedErr = w.asError(r)
			}
		}()
		wc.Embed(h) // pumps this thread's messages until the controller exists
	}()
	if embedErr != nil {
		return embedErr
	}
	if w.failure != nil {
		return w.failure
	}
	if wc.GetController() == nil {
		return errors.New("window: the WebView was not created")
	}

	w.ctrl = wc.GetController()
	view, err := w.ctrl.GetCoreWebView2()
	if err != nil || view == nil {
		return fmt.Errorf("window: no WebView: %v", err)
	}
	w.view = view

	w.lockDown()
	// The page's own filter plus a catch-all, so anything outside the virtual
	// origin is answered with a refusal and never reaches the network.
	wc.AddWebResourceRequestedFilter("*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL)
	hooks.install(view)

	if c2 := w.ctrl.GetICoreWebView2Controller2(); c2 != nil {
		// The page picks its theme after it loads, so nothing says which one to
		// expect here; the night colour is the default.
		c2.PutDefaultBackgroundColor(edge.COREWEBVIEW2_COLOR{A: 255, R: 0x14, G: 0x18, B: 0x29})
	}
	w.applyScale(dpiOf(h))
	w.resize()
	return nil
}

func (w *window) asError(r any) error {
	if we, ok := r.(webviewError); ok {
		return we.err
	}
	return fmt.Errorf("window: %v", r)
}

func (w *window) onBindingError(err error) {
	if err == nil {
		return
	}
	w.fail(err)
	w.signal(err)
	panic(webviewError{err})
}

// lockDown turns off everything a plain page does not need. Each setting is
// best effort: older runtimes lack some.
func (w *window) lockDown() {
	s, err := w.wc.GetSettings()
	if err != nil || s == nil {
		return
	}
	s.PutAreDefaultContextMenusEnabled(false)
	s.PutAreDevToolsEnabled(false)
	s.PutIsZoomControlEnabled(false)
	s.PutIsStatusBarEnabled(false)
	s.PutIsBuiltInErrorPageEnabled(false)
	s.PutAreBrowserAcceleratorKeysEnabled(false)
	s.PutAreDefaultScriptDialogsEnabled(false)
	s.PutIsPinchZoomEnabled(false)
	s.PutIsSwipeNavigationEnabled(false)
	if s4 := s.GetICoreWebView2Settings4(); s4 != nil {
		s4.PutIsPasswordAutosaveEnabled(false)
		s4.PutIsGeneralAutofillEnabled(false)
	}
}

func registerClass(hinst uintptr) error {
	wndProc = syscall.NewCallback(windowProc)
	cursor, _, _ := pLoadCursorW.Call(0, idcArrow)
	icon, _, _ := pLoadIconW.Call(hinst, 1) // resource id 1 when the program carries an icon
	if icon == 0 {
		icon, _, _ = pLoadIconW.Call(0, idiApplication)
	}
	cn, _ := syscall.UTF16PtrFromString(className)
	c := wndClassEx{
		Size: uint32(unsafe.Sizeof(wndClassEx{})), WndProc: wndProc, Instance: hinst,
		Icon: icon, IconSm: icon, Cursor: cursor, ClassName: cn,
	}
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&c))); r == 0 {
		return fmt.Errorf("window: RegisterClassEx: %v", err)
	}
	return nil
}

func dpiOf(h uintptr) uint32 {
	if pGetDpiForWindow.Find() == nil {
		if d, _, _ := pGetDpiForWindow.Call(h); d != 0 {
			return uint32(d)
		}
	}
	return 96
}

func scale(v int32, dpi uint32) int32 { return int32((int64(v)*int64(dpi) + 48) / 96) }

// place sizes the window so its client area is 400 by 560 logical pixels at
// the monitor's DPI, and centres it on the primary monitor's work area.
func (w *window) place(h uintptr) {
	dpi := dpiOf(h)
	r := rect{0, 0, scale(clientW, dpi), scale(clientH, dpi)}
	if pAdjustRectForDpi.Find() == nil {
		pAdjustRectForDpi.Call(uintptr(unsafe.Pointer(&r)), wsStyle, 0, 0, uintptr(dpi))
	} else {
		pAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), wsStyle, 0, 0)
	}
	ww, wh := r.Right-r.Left, r.Bottom-r.Top
	var wa rect
	x, y := int32(0), int32(0)
	if ok, _, _ := pSystemParamsInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&wa)), 0); ok != 0 {
		x = wa.Left + (wa.Right-wa.Left-ww)/2
		y = wa.Top + (wa.Bottom-wa.Top-wh)/2
		x, y = max(x, wa.Left), max(y, wa.Top)
	}
	pSetWindowPos.Call(h, 0, uintptr(x), uintptr(y), uintptr(ww), uintptr(wh), swpNoZOrder|swpNoActivate)
}

func (w *window) applyScale(dpi uint32) {
	if w.ctrl == nil {
		return
	}
	if c3 := w.ctrl.GetICoreWebView2Controller3(); c3 != nil {
		// The binding's own setter passes the address instead of the value, so
		// the call is made directly. The double travels in the first four
		// argument registers, which the syscall stub fills for both classes.
		callSlot(unsafe.Pointer(c3), slotPutRasterizationScale, uintptr(math.Float64bits(float64(dpi)/96)))
	}
}

// resize fits the WebView to the client area.
func (w *window) resize() {
	if w.ctrl == nil {
		return
	}
	var r rect
	h := w.hwnd.Load()
	if ok, _, _ := pGetClientRect.Call(h, uintptr(unsafe.Pointer(&r))); ok == 0 {
		return
	}
	w.ctrl.PutBounds(edge.Rect{Left: r.Left, Top: r.Top, Right: r.Right, Bottom: r.Bottom})
}

// pump runs the message loop until the window is gone.
func (w *window) pump() error {
	var m msg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return nil
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// teardown closes the WebView controller, destroys the window and lets go of
// everything, so nothing of the WebView stays alive in this process. Measured
// over repeated open and close cycles in one process: the WebView's child
// processes are gone within a second of closing, and none remain at 3, 10 or 30
// seconds, so the binding's own references need no extra release here.
func (w *window) teardown() {
	w.closing.Store(true)
	isOpen.Store(false)
	if w.wc != nil {
		w.wc.ShuttingDown()
	}
	h := w.hwnd.Load()
	if h != 0 {
		pKillTimer.Call(h, 1)
	}
	w.closeController()
	if h != 0 {
		pDestroyWindow.Call(h) // fails harmlessly when it is already gone
		w.hwnd.Store(0)
	}
	if w.view != nil {
		w.view.Release()
		w.view = nil
	}
	if w.ctrl != nil {
		w.ctrl.Release()
		w.ctrl = nil
	}
	cur = nil
}

func (w *window) closeController() {
	if w.ctrl != nil && !w.ctrlShut {
		w.ctrlShut = true
		callSlot(unsafe.Pointer(w.ctrl), slotControllerClose)
	}
}

// show puts the window on screen, once the page has drawn.
func (w *window) show() {
	if w.shown {
		return
	}
	w.shown = true
	h := w.hwnd.Load()
	pKillTimer.Call(h, 1)
	w.applyTitleBar()
	pShowWindow.Call(h, swShow)
	if w.ctrl != nil {
		// The WebView was created inside a hidden window and stays invisible
		// until it is told otherwise; without this the window is blank.
		_ = w.ctrl.PutIsVisible(true)
		w.resize()
	}
	pSetForegroundWin.Call(h)
	isOpen.Store(true)
	w.signal(nil)
}

func (w *window) applyTitleBar() {
	if pDwmSetWindowAttr.Find() != nil {
		return
	}
	v := int32(0)
	if w.night {
		v = 1
	}
	h := w.hwnd.Load()
	for _, attr := range []uintptr{dwmUseImmersiveDarkMode, dwmUseImmersiveDarkModeOld} {
		if r, _, _ := pDwmSetWindowAttr.Call(h, attr, uintptr(unsafe.Pointer(&v)), 4); r == 0 {
			return
		}
	}
}

// onTheme is called from the worker when the page reports its theme.
func (w *window) onTheme(theme string) {
	n := uintptr(0)
	if theme == "night" {
		n = 1
	}
	if h := w.hwnd.Load(); h != 0 {
		pPostMessageW.Call(h, wmTheme, n, 0)
	}
}

// ---- messages between the page and the model ----

// submit queues one request from the page.
func (w *window) submit(raw []byte) {
	if len(raw) > maxRequest {
		w.reply([]byte(badRequest))
		return
	}
	var id struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(raw, &id) != nil || !isNumber(id.ID) {
		id.ID = nil
	}
	w.enqueue(job{id: id.ID, run: func() []byte { return Handle(w.model, raw) }})
}

// job is one piece of work for the model. id is the request id to answer with
// when the job panics; it is empty for jobs the page is not waiting on.
type job struct {
	id  json.RawMessage
	run func() []byte
}

func (w *window) enqueue(j job) {
	select {
	case w.jobs <- j:
	default:
		id := "0"
		if len(j.id) > 0 {
			id = string(j.id)
		}
		w.reply([]byte(`{"id":` + id + `,"ok":false,"error":"busy"}`))
	}
}

// switchPage asks the model for a page and pushes the result to the page.
func (w *window) switchPage(page string) {
	if page == "" {
		return
	}
	arg, _ := json.Marshal(page)
	w.enqueue(job{run: func() []byte {
		w.model.Do("showPage", arg) // an unknown page name is the model's to refuse
		return push(w.model)
	}})
}

// work runs the model's side of the bridge, one request at a time.
func (w *window) work() {
	for {
		select {
		case j := <-w.jobs:
			if b := j.safely(); b != nil {
				w.reply(b)
			}
		case <-w.quit:
			return
		}
	}
}

// safely runs the job. A panic in the model must not take the process down: it
// becomes an error reply when the page is waiting for one, and nothing when not.
func (j job) safely() (out []byte) {
	defer func() {
		if recover() != nil {
			out = nil
			if len(j.id) > 0 {
				out = []byte(`{"id":` + string(j.id) + `,"ok":false,"error":"Something went wrong."}`)
			}
		}
	}()
	return j.run()
}

// reply hands a message to the window thread, which posts it to the page.
func (w *window) reply(b []byte) {
	if w.closing.Load() {
		return
	}
	select {
	case w.out <- b:
		if h := w.hwnd.Load(); h != 0 {
			pPostMessageW.Call(h, wmOut, 0, 0)
		}
	default:
	}
}

func (w *window) flush() {
	for {
		select {
		case b := <-w.out:
			if w.view != nil && !w.closing.Load() {
				// A pending result only means the post is queued.
				if err := w.view.PostWebMessageAsString(string(b)); err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
					w.fail(err)
				}
			}
		default:
			return
		}
	}
}

// ---- the window procedure ----

func windowProc(h, m, wp, lp uintptr) uintptr {
	w := cur
	if w != nil {
		switch m {
		case wmSize:
			w.resize()
			return 0
		case wmDpiChanged:
			if r := (*rect)(ptrOf(lp)); r != nil {
				pSetWindowPos.Call(h, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), swpNoZOrder|swpNoActivate)
			}
			w.applyScale(uint32(wp & 0xFFFF))
			w.resize()
			return 0
		case wmClose:
			if w.creating {
				w.closeReq.Store(true) // honoured once the WebView exists; closing now would make the binding exit
				return 0
			}
			w.closing.Store(true)
			isOpen.Store(false)
			w.closeController()
			pDestroyWindow.Call(h)
			return 0
		case wmDestroy:
			pPostQuitMessage.Call(0)
			return 0
		case wmOut:
			w.flush()
			return 0
		case wmTheme:
			w.night = wp != 0
			if w.shown {
				w.applyTitleBar()
			} else {
				w.show()
			}
			return 0
		case wmTimer:
			if wp == 1 {
				w.show()
			}
			return 0
		case wmFocus:
			if r, _, _ := pIsIconic.Call(h); r != 0 {
				pShowWindow.Call(h, swRestore)
			}
			pSetForegroundWin.Call(h)
			w.mu.Lock()
			page := w.page
			w.mu.Unlock()
			w.switchPage(page)
			return 0
		case wmWatchdog:
			if w.creating {
				w.fail(errors.New("the WebView did not start in time"))
				w.signal(w.failure)
				pPostQuitMessage.Call(0) // ends the binding's wait
			}
			return 0
		}
	}
	r, _, _ := pDefWindowProcW.Call(h, m, wp, lp)
	return r
}

// ptrOf turns an address the system handed to a window procedure into a
// pointer.
func ptrOf(u uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&u)) }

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

// ---- COM event handlers the binding does not offer ----

// vtable slots of the interfaces used below (declaration order in the SDK).
const (
	slotAddNavigationStarting = 7
	slotAddNewWindowRequested = 44
	slotPutRasterizationScale = 29
	slotControllerClose       = 24
	slotNavArgsGetURI         = 3
	slotNavArgsPutCancel      = 8
	slotNewWinArgsPutHandled  = 6
	slotNewWinArgsGetURI      = 3
	hresultENoInterface       = 0x80004002
	handlerKindNavigation     = 1
	handlerKindNewWindow      = 2
)

// callSlot calls a method of a COM object by its vtable slot.
func callSlot(obj unsafe.Pointer, slot int, args ...uintptr) uintptr {
	vtbl := *(**[64]uintptr)(obj)
	r, _, _ := syscall.SyscallN(vtbl[slot], append([]uintptr{uintptr(obj)}, args...)...)
	return r
}

// handler is a COM event handler object: a vtable pointer first, as COM
// requires. One static object per kind serves every window, so nothing is
// allocated or leaked per open.
type handler struct {
	vtbl *[4]uintptr
	kind int
}

type eventHooks struct {
	once      sync.Once
	vtbl      [4]uintptr
	navigate  handler
	newWindow handler
}

var hooks eventHooks

var (
	iidUnknown    = windows.GUID{Data1: 0x00000000, Data2: 0, Data3: 0, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidNavigation = windows.GUID{Data1: 0x9adbe429, Data2: 0xf36d, Data3: 0x432b, Data4: [8]byte{0x9d, 0xdc, 0xf8, 0x88, 0x1f, 0xbd, 0x76, 0xe3}}
	iidNewWindow  = windows.GUID{Data1: 0xd4c185fe, Data2: 0xc81c, Data3: 0x4989, Data4: [8]byte{0x97, 0xaf, 0x2d, 0x3f, 0xa7, 0xab, 0x56, 0x51}}
)

func (e *eventHooks) install(view *edge.ICoreWebView2) {
	e.once.Do(func() {
		e.vtbl = [4]uintptr{
			syscall.NewCallback(func(this, riid, out uintptr) uintptr {
				g := (*windows.GUID)(ptrOf(riid))
				if g == nil || out == 0 || (*g != iidUnknown && *g != iidNavigation && *g != iidNewWindow) {
					return hresultENoInterface
				}
				*(*uintptr)(ptrOf(out)) = this
				return 0
			}),
			syscall.NewCallback(func(this uintptr) uintptr { return 1 }), // static object: never freed
			syscall.NewCallback(func(this uintptr) uintptr { return 1 }),
			syscall.NewCallback(func(this, sender, args uintptr) uintptr {
				h := (*handler)(ptrOf(this))
				a := ptrOf(args)
				switch h.kind {
				case handlerKindNavigation:
					if !navigationAllowed(readURI(a, slotNavArgsGetURI)) {
						callSlot(a, slotNavArgsPutCancel, 1)
					}
				case handlerKindNewWindow:
					callSlot(a, slotNewWinArgsPutHandled, 1) // no second window, ever
				}
				return 0
			}),
		}
		e.navigate = handler{vtbl: &e.vtbl, kind: handlerKindNavigation}
		e.newWindow = handler{vtbl: &e.vtbl, kind: handlerKindNewWindow}
	})
	var token int64
	v := unsafe.Pointer(view)
	callSlot(v, slotAddNavigationStarting, uintptr(unsafe.Pointer(&e.navigate)), uintptr(unsafe.Pointer(&token)))
	callSlot(v, slotAddNewWindowRequested, uintptr(unsafe.Pointer(&e.newWindow)), uintptr(unsafe.Pointer(&token)))
}

// readURI reads the Uri property of an event-args object.
func readURI(args unsafe.Pointer, slot int) string {
	var p *uint16
	if callSlot(args, slot, uintptr(unsafe.Pointer(&p))) != 0 || p == nil {
		return ""
	}
	s := windows.UTF16PtrToString(p)
	windows.CoTaskMemFree(unsafe.Pointer(p))
	return s
}
