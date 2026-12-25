//go:build windows

package credstore

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	credTypeGeneric         = 1
	credPersistLocalMachine = 2
	errElementNotFound      = syscall.Errno(1168)
)

type winCredential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        windows.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

var (
	advapi32       = windows.NewLazySystemDLL("advapi32.dll")
	procCredReadW  = advapi32.NewProc("CredReadW")
	procCredWriteW = advapi32.NewProc("CredWriteW")
	procCredDelete = advapi32.NewProc("CredDeleteW")
	procCredFree   = advapi32.NewProc("CredFree")
)

// WindowsStore stores OAuth tokens in Windows Credential Manager (DPAPI-protected per user/machine).
type WindowsStore struct{}

func NewDefaultStore(fileFallback string) Store {
	if fileFallback != "" {
		return NewFileStore(fileFallback)
	}
	return &WindowsStore{}
}

func (w *WindowsStore) BackendName() string {
	return "windows-credential-manager"
}

func (w *WindowsStore) Load(target string) ([]byte, error) {
	tPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return nil, err
	}
	var credPtr *winCredential
	r1, _, callErr := procCredReadW.Call(
		uintptr(unsafe.Pointer(tPtr)),
		uintptr(credTypeGeneric),
		0,
		uintptr(unsafe.Pointer(&credPtr)),
	)
	if r1 == 0 {
		if errors.Is(callErr, errElementNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("CredReadW failed: %w", callErr)
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(credPtr)))

	if credPtr == nil || credPtr.CredentialBlobSize == 0 || credPtr.CredentialBlob == nil {
		return nil, ErrNotFound
	}
	src := unsafe.Slice(credPtr.CredentialBlob, credPtr.CredentialBlobSize)
	out := make([]byte, len(src))
	copy(out, src)
	return out, nil
}

func (w *WindowsStore) Save(target string, secret []byte) error {
	if len(secret) == 0 {
		return errors.New("cannot save empty credential")
	}
	if len(secret) > 2560 {
		return fmt.Errorf("credential blob too large for Windows Credential Manager (%d > 2560 bytes); use GOOGLE_TOKEN_FILE instead", len(secret))
	}
	tPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	uPtr, err := windows.UTF16PtrFromString("media-vault")
	if err != nil {
		return err
	}
	cred := winCredential{
		Type:               credTypeGeneric,
		TargetName:         tPtr,
		UserName:           uPtr,
		CredentialBlobSize: uint32(len(secret)),
		CredentialBlob:     &secret[0],
		Persist:            credPersistLocalMachine,
	}
	r1, _, callErr := procCredWriteW.Call(uintptr(unsafe.Pointer(&cred)), 0)
	if r1 == 0 {
		return fmt.Errorf("CredWriteW failed: %w", callErr)
	}
	return nil
}

func (w *WindowsStore) Delete(target string) error {
	tPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	r1, _, callErr := procCredDelete.Call(
		uintptr(unsafe.Pointer(tPtr)),
		uintptr(credTypeGeneric),
		0,
	)
	if r1 == 0 && !errors.Is(callErr, errElementNotFound) {
		return fmt.Errorf("CredDeleteW failed: %w", callErr)
	}
	return nil
}
