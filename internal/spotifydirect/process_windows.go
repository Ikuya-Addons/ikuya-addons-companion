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
		if p, ok := imagePath(entry.ProcessID); ok && strings.EqualFold(filepath.Clean(p), want) {
			pids = append(pids, entry.ProcessID)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("process list: %w", err)
	}
	return pids, nil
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
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", false
	}
	return windows.UTF16ToString(buf[:size]), true
}

var (
	enumMu   sync.Mutex
	enumPIDs map[uint32]bool
	// enumCallback must be created once: callbacks are never freed.
	enumCallback = windows.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err == nil && enumPIDs[pid] {
			procPostMessage.Call(uintptr(hwnd), wmClose, 0, 0)
		}
		return 1 // keep enumerating
	})
)

// postClose posts WM_CLOSE to every top-level window of the given processes.
func postClose(pids []uint32) {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumPIDs = make(map[uint32]bool, len(pids))
	for _, pid := range pids {
		enumPIDs[pid] = true
	}
	_ = windows.EnumWindows(enumCallback, nil)
	enumPIDs = nil
}

// terminate ends one process and waits briefly for it to be gone.
func terminate(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil // already gone
		}
		return err
	}
	defer windows.CloseHandle(h)
	if err := windows.TerminateProcess(h, 1); err != nil {
		return err
	}
	_, _ = windows.WaitForSingleObject(h, uint32(terminateWait/time.Millisecond))
	return nil
}

// waitGone polls until no process of exe is left or the limit passes.
func waitGone(exe string, limit time.Duration) (bool, error) {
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
		time.Sleep(processPollStep)
	}
}

func (systemLauncher) Close(exe string, graceful time.Duration) error {
	pids, err := runningPIDs(exe)
	if err != nil || len(pids) == 0 {
		return err
	}
	// UNVERIFIED: whether WM_CLOSE makes Spotify exit or only hides it to the
	// tray. Termination below is the guaranteed path.
	postClose(pids)
	if gone, err := waitGone(exe, graceful); gone || err != nil {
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
		if err := terminate(pid); err != nil && first == nil {
			first = err
		}
	}
	gone, err := waitGone(exe, goneLimit)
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
