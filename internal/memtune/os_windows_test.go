//go:build windows

package memtune

import (
	"runtime"
	"runtime/debug"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processMemory struct {
	cb                         uint32
	pageFaults                 uint32
	peakWorkingSet, workingSet uintptr
	quotaPeakPagedPool         uintptr
	quotaPagedPool             uintptr
	quotaPeakNonPagedPool      uintptr
	quotaNonPagedPool          uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
}

// osView is what the operating system counts against this process, in bytes:
// the working set and the private bytes.
func osView(t *testing.T) (workingSet, private uint64) {
	t.Helper()
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")
	var m processMemory
	m.cb = uint32(unsafe.Sizeof(m))
	if r, _, err := proc.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&m)), uintptr(m.cb)); r == 0 {
		t.Skipf("process memory is not readable: %v", err)
	}
	return uint64(m.workingSet), uint64(m.privateUsage)
}

// After a burst the heap's freed pages stay with the process until the
// runtime's slow background scavenger returns them. Returning them at once is
// what the Releaser does; this shows it lowers what the system sees.
func TestFreeOSMemoryLowersWhatTheSystemSees(t *testing.T) {
	old := debug.SetGCPercent(GCPercent)
	defer debug.SetGCPercent(old)

	wsBurst, privBurst := func() (uint64, uint64) {
		burst := make([][]byte, 0, 64)
		for range 64 { // 64 MiB, every page touched
			b := make([]byte, 1<<20)
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1
			}
			burst = append(burst, b)
		}
		defer runtime.KeepAlive(burst)
		return osView(t)
	}()
	runtime.GC()
	wsGC, privGC := osView(t)
	debug.FreeOSMemory()
	wsFree, privFree := osView(t)
	const mib = 1 << 20
	t.Logf("working set / private MiB: at the burst %d / %d; after a collection %d / %d; after FreeOSMemory %d / %d",
		wsBurst/mib, privBurst/mib, wsGC/mib, privGC/mib, wsFree/mib, privFree/mib)
	if wsFree+32*mib > wsGC {
		t.Errorf("the working set went from %d to %d MiB: less than 32 MiB returned", wsGC/mib, wsFree/mib)
	}
}
