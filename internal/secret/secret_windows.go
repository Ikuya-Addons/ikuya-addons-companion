//go:build windows

package secret

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

const (
	credTypeGeneric         = 1    // CRED_TYPE_GENERIC
	credPersistLocalMachine = 2    // CRED_PERSIST_LOCAL_MACHINE
	errorNotFound           = 1168 // ERROR_NOT_FOUND
	targetPrefix            = "WoWify/"
)

var (
	advapi32       = syscall.NewLazyDLL("advapi32.dll")
	procCredWrite  = advapi32.NewProc("CredWriteW")
	procCredRead   = advapi32.NewProc("CredReadW")
	procCredDelete = advapi32.NewProc("CredDeleteW")
	procCredFree   = advapi32.NewProc("CredFree")
)

// credential mirrors the Win32 CREDENTIALW structure.
type credential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        syscall.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

type system struct{}

// System returns the Store backed by the Windows Credential Manager. Each
// secret is a generic credential whose target is "WoWify/" plus the name.
func System() Store { return system{} }

func target(name string) (*uint16, error) {
	return syscall.UTF16PtrFromString(targetPrefix + name)
}

func (system) Get(name string) (string, error) {
	t, err := target(name)
	if err != nil {
		return "", fmt.Errorf("secret: target: %w", err)
	}
	var p *credential
	r, _, callErr := procCredRead.Call(
		uintptr(unsafe.Pointer(t)), credTypeGeneric, 0, uintptr(unsafe.Pointer(&p)))
	if r == 0 {
		return "", mapErr("read", callErr)
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(p))) //nolint:errcheck // nothing to do if freeing fails

	if p.CredentialBlobSize == 0 || p.CredentialBlob == nil {
		return "", nil
	}
	// string() copies the bytes, so the value outlives CredFree.
	return string(unsafe.Slice(p.CredentialBlob, p.CredentialBlobSize)), nil
}

func (system) Set(name, value string) error {
	t, err := target(name)
	if err != nil {
		return fmt.Errorf("secret: target: %w", err)
	}
	if len(value) > MaxBytes {
		return ErrTooLong
	}
	blob := []byte(value)
	c := credential{
		Type:               credTypeGeneric,
		TargetName:         t,
		CredentialBlobSize: uint32(len(blob)),
		Persist:            credPersistLocalMachine,
	}
	if len(blob) > 0 {
		c.CredentialBlob = &blob[0]
	}
	r, _, callErr := procCredWrite.Call(uintptr(unsafe.Pointer(&c)), 0)
	if r == 0 {
		return mapErr("write", callErr)
	}
	return nil
}

func (system) Delete(name string) error {
	t, err := target(name)
	if err != nil {
		return fmt.Errorf("secret: target: %w", err)
	}
	r, _, callErr := procCredDelete.Call(uintptr(unsafe.Pointer(t)), credTypeGeneric, 0)
	if r == 0 {
		if err := mapErr("delete", callErr); !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// mapErr turns the error from a Cred* call into ErrNotFound or a wrapped error.
func mapErr(op string, err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) && errno == errorNotFound {
		return ErrNotFound
	}
	return fmt.Errorf("secret: %s: %w", op, err)
}
