//go:build windows

package ui

// Hand-written WebView2 COM plumbing: vtable slots, the raw method call, the
// static event handlers that refuse navigation and new windows, and the
// reader for event-args URIs.

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

// ptrOf turns an address the system handed to a window procedure into a
// pointer.
func ptrOf(u uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&u)) }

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

// comOut is a block for COM out-parameters. callSlot takes addresses as plain
// integers, and the conversion to uintptr happens before the call, so an
// address of a stack variable could go stale if the goroutine stack moved in
// between. The block is allocated on the heap, which never moves, and callers
// keep it alive with runtime.KeepAlive until the call has returned.
type comOut struct {
	token int64   // event registration token
	str   *uint16 // string the callee allocates with CoTaskMemAlloc
}

// newComOut is never inlined, so the block always escapes to the heap.
//
//go:noinline
func newComOut() *comOut { return &comOut{} }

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
	// The handlers are package-level, so their addresses are stable. The token
	// is a COM out-parameter and lives in a heap block (see newComOut).
	out := newComOut()
	v := unsafe.Pointer(view)
	callSlot(v, slotAddNavigationStarting, uintptr(unsafe.Pointer(&e.navigate)), uintptr(unsafe.Pointer(&out.token)))
	callSlot(v, slotAddNewWindowRequested, uintptr(unsafe.Pointer(&e.newWindow)), uintptr(unsafe.Pointer(&out.token)))
	runtime.KeepAlive(out)
}

// readURI reads the Uri property of an event-args object.
func readURI(args unsafe.Pointer, slot int) string {
	out := newComOut()
	r := callSlot(args, slot, uintptr(unsafe.Pointer(&out.str)))
	runtime.KeepAlive(out)
	if r != 0 || out.str == nil {
		return ""
	}
	s := windows.UTF16PtrToString(out.str)
	windows.CoTaskMemFree(unsafe.Pointer(out.str))
	return s
}
