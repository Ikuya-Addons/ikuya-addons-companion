//go:build windows

package smtc

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	ole "github.com/go-ole/go-ole"
	winrt "github.com/saltosystems/winrt-go"
	"github.com/saltosystems/winrt-go/windows/foundation"
	"github.com/saltosystems/winrt-go/windows/media/control"
	"golang.org/x/sys/windows"
)

// Everything here runs on the one goroutine that owns the apartment (see
// worker in smtc_windows.go). No WinRT object leaves that goroutine.

type (
	winSession = control.GlobalSystemMediaTransportControlsSession
	winManager = control.GlobalSystemMediaTransportControlsSessionManager
)

var procRoUninitialize = windows.NewLazySystemDLL("combase.dll").NewProc("RoUninitialize")

// roInitMultiThreaded is RO_INIT_MULTITHREADED: the companion has no message
// loop on this thread, so callbacks need the free-threaded apartment.
const roInitMultiThreaded = 1

// roInitialize enters the apartment. S_FALSE (already initialised on this
// thread) is success; the caller still balances it with roUninitialize.
func roInitialize() error {
	err := ole.RoInitialize(roInitMultiThreaded)
	var oe *ole.OleError
	if errors.As(err, &oe) && oe.Code() == 1 {
		return nil
	}
	return err
}

func roUninitialize() { procRoUninitialize.Call() }

// safely runs fn and converts a panic (go-ole panics on QueryInterface
// failure) into an error.
func safely(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("smtc: recovered from panic: %v", r)
		}
	}()
	return fn()
}

// awaitAsync polls an IAsyncOperation until it completes, fails, or timeout
// passes, and returns GetResults(). It blocks the calling goroutine for at
// most timeout (plus one COM call).
func awaitAsync(op *foundation.IAsyncOperation, timeout time.Duration) (unsafe.Pointer, error) {
	if op == nil {
		return nil, errors.New("nil async operation")
	}
	infoItf, err := op.QueryInterface(ole.NewGUID(foundation.GUIDIAsyncInfo))
	if err != nil {
		return nil, fmt.Errorf("QueryInterface(IAsyncInfo): %w", err)
	}
	info := (*foundation.IAsyncInfo)(unsafe.Pointer(infoItf))
	defer info.Release()

	deadline := time.Now().Add(timeout)
	for {
		status, err := info.GetStatus()
		if err != nil {
			return nil, fmt.Errorf("GetStatus: %w", err)
		}
		switch status {
		case foundation.AsyncStatusCompleted:
			return op.GetResults()
		case foundation.AsyncStatusError:
			code, _ := info.GetErrorCode()
			return nil, fmt.Errorf("async operation failed, HRESULT 0x%08X", uint32(code.Value))
		case foundation.AsyncStatusCanceled:
			return nil, errors.New("async operation canceled")
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("async operation timed out after %s", timeout)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitBool waits for an IAsyncOperation<Boolean>. A false result is
// "refused". It releases op.
func awaitBool(op *foundation.IAsyncOperation, err error, timeout time.Duration) (bool, error) {
	if err != nil {
		return false, err
	}
	defer op.Release()
	p, err := awaitAsync(op, timeout)
	if err != nil {
		return false, err
	}
	// GetResults writes the one-byte Boolean into a zeroed pointer-sized slot.
	return uintptr(p)&0xFF != 0, nil
}

// referenceInt32 unboxes an IReference<T> for a T of at most 4 bytes (a bool or
// an enum) and releases ref. IReference.GetValue is typed unsafe.Pointer; the
// native call writes only T's bytes into the zeroed slot.
// UNVERIFIED against the ABI spec; a -caps probe run read shuffle and
// repeat back correctly this way.
func referenceInt32(ref *foundation.IReference) (int32, error) {
	defer ref.Release()
	v, err := ref.GetValue()
	if err != nil {
		return 0, err
	}
	return int32(uintptr(v)), nil
}

func requestManager(timeout time.Duration) (*winManager, error) {
	op, err := control.GlobalSystemMediaTransportControlsSessionManagerRequestAsync()
	if err != nil {
		return nil, err
	}
	defer op.Release()
	ptr, err := awaitAsync(op, timeout)
	if err != nil {
		return nil, err
	}
	if ptr == nil {
		return nil, errors.New("session manager request returned nil")
	}
	return (*winManager)(ptr), nil
}

// subscription is one registered event handler.
type subscription struct {
	remove  func() error
	handler *foundation.TypedEventHandler
}

func (s subscription) close() {
	if s.remove != nil {
		_ = safely(s.remove)
	}
	if s.handler != nil {
		s.handler.Release()
	}
}

// newHandler builds a TypedEventHandler<sender, args>. fn runs on a WinRT
// thread and must not block.
func newHandler(senderSig, argsSig string, fn func()) (*foundation.TypedEventHandler, error) {
	guid := ole.NewGUID(winrt.ParameterizedInstanceGUID(foundation.GUIDTypedEventHandler, senderSig, argsSig))
	if guid == nil {
		return nil, errors.New("could not compute the event handler GUID")
	}
	return foundation.NewTypedEventHandler(guid, func(*foundation.TypedEventHandler, unsafe.Pointer, unsafe.Pointer) {
		fn()
	}), nil
}

// subscribeManager listens for sessions being added or removed.
func subscribeManager(m *winManager, fn func()) (subscription, error) {
	h, err := newHandler(control.SignatureGlobalSystemMediaTransportControlsSessionManager, control.SignatureSessionsChangedEventArgs, fn)
	if err != nil {
		return subscription{}, err
	}
	tok, err := m.AddSessionsChanged(h)
	if err != nil {
		h.Release()
		return subscription{}, err
	}
	return subscription{remove: func() error { return m.RemoveSessionsChanged(tok) }, handler: h}, nil
}

// subscribeSession listens for media-properties, playback-info and timeline
// changes of one session. Partial success is kept; the error reports the first
// failure.
func subscribeSession(s *winSession, fn func()) ([]subscription, error) {
	var subs []subscription
	var first error
	add := func(argsSig string, reg func(*foundation.TypedEventHandler) (foundation.EventRegistrationToken, error), unreg func(foundation.EventRegistrationToken) error) {
		h, err := newHandler(control.SignatureGlobalSystemMediaTransportControlsSession, argsSig, fn)
		if err == nil {
			var tok foundation.EventRegistrationToken
			if tok, err = reg(h); err == nil {
				subs = append(subs, subscription{remove: func() error { return unreg(tok) }, handler: h})
				return
			}
			h.Release()
		}
		if first == nil {
			first = err
		}
	}
	add(control.SignatureMediaPropertiesChangedEventArgs, s.AddMediaPropertiesChanged, s.RemoveMediaPropertiesChanged)
	add(control.SignaturePlaybackInfoChangedEventArgs, s.AddPlaybackInfoChanged, s.RemovePlaybackInfoChanged)
	add(control.SignatureTimelinePropertiesChangedEventArgs, s.AddTimelinePropertiesChanged, s.RemoveTimelinePropertiesChanged)
	return subs, first
}
