//go:build windows

package smtc

import (
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"

	ole "github.com/go-ole/go-ole"
	"github.com/saltosystems/winrt-go/windows/media/control"
)

// The session's thumbnail is a WinRT random-access stream, for which the WinRT
// bindings in use have no reader. CreateStreamOverRandomAccessStream
// (shcore.dll, a Windows component) wraps it as a classic COM IStream, whose
// vtable is declared here by hand.
var procCreateStreamOverRandomAccessStream = syscall.NewLazyDLL("shcore.dll").NewProc("CreateStreamOverRandomAccessStream")

const iidIStream = "0000000c-0000-0000-c000-000000000046"

// comIStreamVtbl is IUnknown, ISequentialStream (Read, Write) and IStream.
type comIStreamVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
	read           uintptr
	write          uintptr
	seek           uintptr
	setSize        uintptr
	copyTo         uintptr
	commit         uintptr
	revert         uintptr
	lockRegion     uintptr
	unlockRegion   uintptr
	stat           uintptr
	clone          uintptr
}

type comIStream struct {
	vtbl *comIStreamVtbl
}

func streamOver(randomAccessStream unsafe.Pointer) (*comIStream, error) {
	var out unsafe.Pointer
	iid := ole.NewGUID(iidIStream)
	hr, _, _ := procCreateStreamOverRandomAccessStream.Call(
		uintptr(randomAccessStream),
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&out)),
	)
	if int32(hr) < 0 {
		return nil, fmt.Errorf("CreateStreamOverRandomAccessStream: HRESULT 0x%08X", uint32(hr))
	}
	if out == nil {
		return nil, errors.New("CreateStreamOverRandomAccessStream returned no stream")
	}
	return (*comIStream)(out), nil
}

func (s *comIStream) release() {
	syscall.SyscallN(s.vtbl.release, uintptr(unsafe.Pointer(s)))
}

// read is one IStream::Read call. S_FALSE (a short read at the end) is not an
// error.
func (s *comIStream) read(buf []byte) (int, error) {
	var n uint32
	hr, _, _ := syscall.SyscallN(
		s.vtbl.read,
		uintptr(unsafe.Pointer(s)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(uint32(len(buf))),
		uintptr(unsafe.Pointer(&n)),
	)
	if int32(hr) < 0 {
		return int(n), fmt.Errorf("IStream::Read: HRESULT 0x%08X", uint32(hr))
	}
	if int(n) > len(buf) {
		return 0, errors.New("IStream::Read reported more than it was given room for")
	}
	return int(n), nil
}

// fetchCover returns the bytes of the session's thumbnail, an image file as
// the app published it. It returns nil with no error when the app publishes
// none. It runs on the worker goroutine; its three waits are each bounded by
// coverTimeout, as far as a single stream read can be.
func fetchCover(s *winSession) ([]byte, error) {
	op, err := s.TryGetMediaPropertiesAsync()
	if err != nil {
		return nil, err
	}
	defer op.Release()
	ptr, err := awaitAsync(op, coverTimeout)
	if err != nil {
		return nil, err
	}
	if ptr == nil {
		return nil, nil
	}
	props := (*control.GlobalSystemMediaTransportControlsSessionMediaProperties)(ptr)
	defer props.Release()
	return readCover(props)
}

func readCover(props *control.GlobalSystemMediaTransportControlsSessionMediaProperties) ([]byte, error) {
	ref, err := props.GetThumbnail()
	if err != nil {
		return nil, err
	}
	if ref == nil {
		return nil, nil
	}
	defer ref.Release()
	op, err := ref.OpenReadAsync()
	if err != nil {
		return nil, err
	}
	defer op.Release()
	ptr, err := awaitAsync(op, coverTimeout)
	if err != nil {
		return nil, err
	}
	if ptr == nil {
		return nil, nil
	}
	defer (*ole.IUnknown)(ptr).Release()
	stream, err := streamOver(ptr)
	if err != nil {
		return nil, err
	}
	defer stream.release()

	data := make([]byte, 0, 256<<10) // covers are mostly smaller: one allocation
	chunk := make([]byte, 64<<10)
	deadline := time.Now().Add(coverTimeout)
	for {
		if time.Now().After(deadline) {
			return nil, errors.New("smtc: reading the cover took too long")
		}
		n, err := stream.read(chunk)
		data = append(data, chunk[:n]...)
		if err != nil {
			return nil, err
		}
		if len(data) > maxCoverBytes {
			return nil, errors.New("smtc: the cover is too large")
		}
		if n == 0 {
			return data, nil
		}
	}
}
