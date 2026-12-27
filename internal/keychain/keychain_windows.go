//go:build windows

package keychain

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

const (
	credTypeGeneric         = 1
	credPersistLocalMachine = 2
	errNotFoundWin32        = syscall.Errno(1168) // ERROR_NOT_FOUND
)

var (
	advapi32    = syscall.NewLazyDLL("advapi32.dll")
	procCredW   = advapi32.NewProc("CredWriteW")
	procCredR   = advapi32.NewProc("CredReadW")
	procCredD   = advapi32.NewProc("CredDeleteW")
	procCredF   = advapi32.NewProc("CredFree")
)

type winCredential struct {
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

type windowsKeychain struct{}

func defaultOSKeychain() Store {
	return windowsKeychain{}
}

func (windowsKeychain) Set(key, secret string) error {
	if key == "" {
		return errors.New("keychain: empty key")
	}
	targetPtr, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return fmt.Errorf("keychain: encode key: %w", err)
	}
	userPtr, err := syscall.UTF16PtrFromString("onno")
	if err != nil {
		return fmt.Errorf("keychain: encode username: %w", err)
	}
	blob := []byte(secret)
	var blobPtr *byte
	if len(blob) > 0 {
		blobPtr = &blob[0]
	}
	cred := winCredential{
		Type:               credTypeGeneric,
		TargetName:         targetPtr,
		CredentialBlobSize: uint32(len(blob)), //nolint:gosec // bearer tokens are short (< 4 KiB).
		CredentialBlob:     blobPtr,
		Persist:            credPersistLocalMachine,
		UserName:           userPtr,
	}
	r1, _, callErr := procCredW.Call(uintptr(unsafe.Pointer(&cred)), 0) //nolint:gosec // Win32 CredWriteW ABI struct pointer.
	if r1 == 0 {
		return fmt.Errorf("keychain: CredWriteW: %w", callErr)
	}
	return nil
}

func (windowsKeychain) Get(key string) (string, error) {
	if key == "" {
		return "", ErrNotFound
	}
	targetPtr, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return "", fmt.Errorf("keychain: encode key: %w", err)
	}
	var credPtr *winCredential
	r1, _, callErr := procCredR.Call(
		uintptr(unsafe.Pointer(targetPtr)), //nolint:gosec // Win32 CredReadW UTF-16 target pointer.
		credTypeGeneric,
		0,
		uintptr(unsafe.Pointer(&credPtr)), //nolint:gosec // Win32 CredReadW out-pointer.
	)
	if r1 == 0 {
		if errors.Is(callErr, errNotFoundWin32) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("keychain: CredReadW: %w", callErr)
	}
	defer func() {
		_, _, _ = procCredF.Call(uintptr(unsafe.Pointer(credPtr))) //nolint:gosec // Win32 CredFree pointer returned by CredReadW.
	}()

	if credPtr == nil || credPtr.CredentialBlobSize == 0 || credPtr.CredentialBlob == nil {
		return "", nil
	}
	data := unsafe.Slice(credPtr.CredentialBlob, credPtr.CredentialBlobSize) //nolint:gosec // Win32 CredReadW blob slice bounded by CredentialBlobSize.
	return string(data), nil
}

func (windowsKeychain) Delete(key string) error {
	if key == "" {
		return nil
	}
	targetPtr, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return fmt.Errorf("keychain: encode key: %w", err)
	}
	r1, _, callErr := procCredD.Call(
		uintptr(unsafe.Pointer(targetPtr)), //nolint:gosec // Win32 CredDeleteW UTF-16 target pointer.
		credTypeGeneric,
		0,
	)
	if r1 == 0 && !errors.Is(callErr, errNotFoundWin32) {
		return fmt.Errorf("keychain: CredDeleteW: %w", callErr)
	}
	return nil
}
