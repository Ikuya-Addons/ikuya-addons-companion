//go:build windows

package main

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Account safety: this is the program's own folder dialog (the shell's common
// item dialog). It has no owner window, never looks up another window and
// touches no other process.
//
// The class and interface identifiers and the vtable order below are taken
// from the Windows SDK header shobjidl_core.h (CLSID_FileOpenDialog,
// IID_IFileOpenDialog, IID_IShellItem, FOS_PICKFOLDERS, FOS_FORCEFILESYSTEM,
// SIGDN_FILESYSPATH; IFileDialog derives from IModalWindow, whose only method
// is Show).

var (
	ole32   = windows.NewLazySystemDLL("ole32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	procCoCreateInstance            = ole32.NewProc("CoCreateInstance")
	procSHCreateItemFromParsingName = shell32.NewProc("SHCreateItemFromParsingName")

	clsidFileOpenDialog = windows.GUID{Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE, Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	iidFileOpenDialog   = windows.GUID{Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768, Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60}}
	iidShellItem        = windows.GUID{Data1: 0x43826D1E, Data2: 0xE718, Data3: 0x42EE, Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE}}
)

// Vtable slots: IUnknown is 0..2, IModalWindow adds Show at 3, and IFileDialog
// follows in declaration order.
const (
	slotRelease = 2

	slotShow       = 3
	slotSetOptions = 9
	slotGetOptions = 10
	slotSetFolder  = 12
	slotGetResult  = 20

	slotGetDisplayName = 5 // IShellItem: after IUnknown, BindToHandler (3), GetParent (4)

	fosPickFolders     = 0x20
	fosForceFileSystem = 0x40

	sigdnFileSysPath = 0x80058000
)

type outParams struct {
	obj  unsafe.Pointer
	text *uint16
	opts uint32
}

// newOut returns a block for COM out-parameters. It is never inlined, so the
// block is allocated on the heap and the addresses handed to COM as plain
// integers cannot move with a goroutine stack.
//
//go:noinline
func newOut() *outParams { return &outParams{} }

// call invokes method slot on a COM object.
func call(obj unsafe.Pointer, slot int, args ...uintptr) uintptr {
	vt := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Add(vt, slot*int(unsafe.Sizeof(uintptr(0)))))
	all := make([]uintptr, 0, len(args)+1)
	all = append(all, uintptr(obj))
	all = append(all, args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	return r
}

func release(obj unsafe.Pointer) {
	if obj != nil {
		call(obj, slotRelease)
	}
}

// folderDialog is a configured, not yet shown, folder picker.
type folderDialog struct{ dlg unsafe.Pointer }

func (d *folderDialog) close() { release(d.dlg); d.dlg = nil }

// newFolderDialog creates the dialog in folder-picking mode, starting in start
// when that is an existing folder. It must run on a COM-initialised thread.
func newFolderDialog(start string) (*folderDialog, error) {
	out := newOut()
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)), 0, windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidFileOpenDialog)), uintptr(unsafe.Pointer(&out.obj)))
	if int32(hr) < 0 || out.obj == nil {
		return nil, errors.New("the folder dialog is not available")
	}
	d := &folderDialog{dlg: out.obj}

	if int32(call(d.dlg, slotGetOptions, uintptr(unsafe.Pointer(&out.opts)))) < 0 {
		d.close()
		return nil, errors.New("the folder dialog did not accept its options")
	}
	if int32(call(d.dlg, slotSetOptions, uintptr(out.opts|fosPickFolders|fosForceFileSystem))) < 0 {
		d.close()
		return nil, errors.New("the folder dialog did not accept its options")
	}
	if fi, err := os.Stat(start); start != "" && err == nil && fi.IsDir() {
		if p, err := windows.UTF16PtrFromString(start); err == nil {
			item := newOut()
			hr, _, _ := procSHCreateItemFromParsingName.Call(
				uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&iidShellItem)), uintptr(unsafe.Pointer(&item.obj)))
			if int32(hr) >= 0 && item.obj != nil {
				call(d.dlg, slotSetFolder, uintptr(item.obj)) // a failure just means the default start
				release(item.obj)
			}
			runtime.KeepAlive(p)
		}
	}
	return d, nil
}

// show runs the dialog and returns the chosen folder.
func (d *folderDialog) show() (string, bool) {
	if int32(call(d.dlg, slotShow, 0)) < 0 { // cancelled, or any failure
		return "", false
	}
	out := newOut()
	if int32(call(d.dlg, slotGetResult, uintptr(unsafe.Pointer(&out.obj)))) < 0 || out.obj == nil {
		return "", false
	}
	defer release(out.obj)
	name := newOut()
	if int32(call(out.obj, slotGetDisplayName, sigdnFileSysPath, uintptr(unsafe.Pointer(&name.text)))) < 0 || name.text == nil {
		return "", false
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(name.text))
	p := windows.UTF16PtrToString(name.text)
	return p, p != ""
}

// pickFolder shows the folder dialog and returns the chosen folder, or
// ("", false) on cancel or any error. It runs on its own locked OS thread with
// its own COM apartment and blocks until the dialog is closed.
func pickFolder(start string) (string, bool) {
	type result struct {
		path string
		ok   bool
	}
	ch := make(chan result, 1)
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
		var r result
		defer func() {
			_ = recover()
			ch <- r
		}()
		if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && !errors.Is(err, syscall.Errno(1)) { // S_FALSE: already initialised, still balanced
			return
		}
		defer windows.CoUninitialize()
		d, err := newFolderDialog(start)
		if err != nil {
			return
		}
		defer d.close()
		r.path, r.ok = d.show()
	}()
	r := <-ch
	return r.path, r.ok
}
