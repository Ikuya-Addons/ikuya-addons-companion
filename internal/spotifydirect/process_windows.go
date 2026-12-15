package spotifydirect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmClose         = 0x0010
	terminateWait   = 3 * time.Second
	goneLimit       = 5 * time.Second
	processPollStep = 50 * time.Millisecond
)

var procPostMessage = windows.NewLazySystemDLL("user32.dll").NewProc("PostMessageW")

type systemLauncher struct{}

// SystemLauncher returns the Launcher that works on real processes.
func SystemLauncher() Launcher { return systemLauncher{} }

func (systemLauncher) Running(exe string) ([]uint32, error) { return runningPIDs(exe) }

// runningPIDs lists the live processes whose full image path equals exe.
func runningPIDs(exe string) ([]uint32, error) {
	want := filepath.Clean(exe)
	base := filepath.Base(want)
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("process snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var pids []uint32
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		// The file name is a cheap filter; the full path is what decides.
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), base) {
			continue
		}
		if p, ok := imagePath(entry.ProcessID); ok && samePath(p, want) {
			pids = append(pids, entry.ProcessID)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("process list: %w", err)
	}
	return pids, nil
}

// pathOfHandle reports the full image path of the process behind a handle.
type pathOfHandle func(h windows.Handle) (string, error)

func queryImagePath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:size]), nil
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// handleIs reports whether the process behind the already opened handle h has
// the image path want. Checking on the handle that is then used closes the gap
// in which a process id could have been reused. A failed query counts as a
// mismatch.
func handleIs(h windows.Handle, want string, pathOf pathOfHandle) bool {
	p, err := pathOf(h)
	return err == nil && samePath(p, want)
}

// imagePath returns the full image path of a live process. A process that has
// exited but whose object is still held open by someone is not live.
func imagePath(pid uint32) (string, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(h)
	if ev, err := windows.WaitForSingleObject(h, 0); err != nil || ev != uint32(windows.WAIT_TIMEOUT) {
		return "", false
	}
	p, err := queryImagePath(h)
	return p, err == nil
}

var (
	enumMu   sync.Mutex
	enumPIDs map[uint32]bool
	enumExe  string
	// enumCallback must be created once: callbacks are never freed.
	enumCallback = windows.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err == nil && enumPIDs[pid] {
			postCloseChecked(hwnd, pid, enumExe, queryImagePath)
		}
		return 1 // keep enumerating
	})
)

// postCloseChecked posts WM_CLOSE to a window after confirming, on a handle
// held open until the post is done, that its owner still is the process we
// mean. The handle carries the query right only.
func postCloseChecked(hwnd windows.HWND, pid uint32, exe string, pathOf pathOfHandle) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	if handleIs(h, exe, pathOf) {
		procPostMessage.Call(uintptr(hwnd), wmClose, 0, 0)
	}
}

// postClose posts WM_CLOSE to every top-level window of the given processes
// (of image path exe).
func postClose(exe string, pids []uint32) {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumExe = exe
	enumPIDs = make(map[uint32]bool, len(pids))
	for _, pid := range pids {
		enumPIDs[pid] = true
	}
	_ = windows.EnumWindows(enumCallback, nil)
	enumPIDs, enumExe = nil, ""
}

// terminate ends one process of image path exe and waits briefly for it to be
// gone. The path is checked on the very handle that terminates; a process that
// is not exe is left alone.
func terminate(pid uint32, exe string) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil // already gone
		}
		return err
	}
	defer windows.CloseHandle(h)
	if !handleIs(h, exe, queryImagePath) {
		return nil
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return err
	}
	_, _ = windows.WaitForSingleObject(h, uint32(terminateWait/time.Millisecond))
	return nil
}

// waitGoneCtx polls until no process of exe is left, the limit passes, or ctx
// ends (with its error).
func waitGoneCtx(ctx context.Context, exe string, limit time.Duration) (bool, error) {
	deadline := time.Now().Add(limit)
	for {
		pids, err := runningPIDs(exe)
		if err != nil {
			return false, err
		}
		if len(pids) == 0 {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		select {
		case <-time.After(processPollStep):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

func (s systemLauncher) Close(exe string, graceful time.Duration) error {
	return s.CloseContext(context.Background(), exe, graceful)
}

// CloseContext is Close that stops early, with ctx's error, when ctx ends. It
// never leaves a process half-terminated: it checks ctx between processes.
func (systemLauncher) CloseContext(ctx context.Context, exe string, graceful time.Duration) error {
	pids, err := runningPIDs(exe)
	if err != nil || len(pids) == 0 {
		return err
	}
	// UNVERIFIED: whether WM_CLOSE makes Spotify exit or only hides it to the
	// tray. Termination below is the guaranteed path.
	postClose(exe, pids)
	if gone, err := waitGoneCtx(ctx, exe, graceful); gone || err != nil {
		return err
	}
	// Look again just before terminating, so that only processes that are
	// still running with this image path are touched.
	pids, err = runningPIDs(exe)
	if err != nil {
		return err
	}
	var first error
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := terminate(pid, exe); err != nil && first == nil {
			first = err
		}
	}
	gone, err := waitGoneCtx(ctx, exe, goneLimit)
	if err != nil {
		return err
	}
	if !gone {
		if first != nil {
			return fmt.Errorf("spotify still running after terminate: %w", first)
		}
		return errors.New("spotify still running after terminate")
	}
	return nil
}

func (systemLauncher) Start(exe string) (io.ReadCloser, io.WriteCloser, func() error, error) {
	// toChild: we write, the app reads. fromChild: the app writes, we read.
	childIn, toChild, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	fromChild, childOut, err := os.Pipe()
	if err != nil {
		childIn.Close()
		toChild.Close()
		return nil, nil, nil, err
	}
	closeAll := func() {
		childIn.Close()
		toChild.Close()
		fromChild.Close()
		childOut.Close()
	}
	// Only the child's two ends are inheritable; ours are made certain not to be.
	for _, f := range []*os.File{toChild, fromChild} {
		if err := windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			closeAll()
			return nil, nil, nil, err
		}
	}
	for _, f := range []*os.File{childIn, childOut} {
		if err := windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			closeAll()
			return nil, nil, nil, err
		}
	}
	cmd := exec.CommandContext(context.Background(), exe, pipeArgs(childIn.Fd(), childOut.Fd())...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(childIn.Fd()), syscall.Handle(childOut.Fd())},
	}
	if err := cmd.Start(); err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	// The child holds its own copies now. Ours must go, or the child would
	// never see the end of its input and we would never see the end of its
	// output.
	childIn.Close()
	childOut.Close()
	return fromChild, toChild, cmd.Wait, nil
}

// StartPlain runs exe with no arguments and no inherited handles, and lets go
// of the process: nothing waits for it.
func (systemLauncher) StartPlain(exe string) error {
	cmd := exec.CommandContext(context.Background(), exe)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
