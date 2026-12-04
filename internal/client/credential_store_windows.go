package client

import (
	"context"
	"errors"
	"runtime"
	"unsafe"

	"github.com/ckyong826/gocode/internal/provider/openai"
	"golang.org/x/sys/windows"
)

// CREDENTIALW; Windows Credential Manager stores generic credentials
// for the current account. Blob bytes are opaque, not a UTF-16 string.
type winCredential struct {
	flags, kind        uint32
	target, comment    *uint16
	lastWritten        windows.Filetime
	blobSize           uint32
	blob               *byte
	persist, attrCount uint32
	attrs              uintptr
	alias, username    *uint16
}

const genericCredential = 1
const localMachinePersistence = 2
const maxCredentialBytes = 2560

var (
	advapi     = windows.NewLazySystemDLL("advapi32.dll")
	credRead   = advapi.NewProc("CredReadW")
	credWrite  = advapi.NewProc("CredWriteW")
	credDelete = advapi.NewProc("CredDeleteW")
	credFree   = advapi.NewProc("CredFree")
)

type nativeCredentialStore struct{ home string }

func (s nativeCredentialStore) get(ctx context.Context, d openai.Dialect) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name, err := credentialTarget(s.home, d)
	if err != nil {
		return "", err
	}
	target, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return "", errStoreUnavailable
	}
	var c *winCredential
	ok, _, callErr := credRead.Call(uintptr(unsafe.Pointer(target)), genericCredential, 0, uintptr(unsafe.Pointer(&c)))
	runtime.KeepAlive(target)
	if ok == 0 {
		if errors.Is(callErr, windows.ERROR_NOT_FOUND) {
			return "", nil
		}
		return "", errStoreUnavailable
	}
	if c == nil {
		return "", errStoreUnavailable
	}
	defer credFree.Call(uintptr(unsafe.Pointer(c)))
	if c.blob == nil || c.blobSize == 0 || c.blobSize > maxCredentialBytes {
		return "", errStoreUnavailable
	}
	return string(unsafe.Slice(c.blob, int(c.blobSize))), nil
}

func (s nativeCredentialStore) put(ctx context.Context, d openai.Dialect, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := credentialTarget(s.home, d)
	if err != nil {
		return err
	}
	if err := validCredential(d, key); err != nil || len(key) > maxCredentialBytes {
		return errors.New("invalid credential or credential exceeds OS limit")
	}
	target, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return errStoreUnavailable
	}
	blob := []byte(key)
	defer clear(blob)
	username, err := windows.UTF16PtrFromString("gocode")
	if err != nil {
		return errStoreUnavailable
	}
	c := winCredential{kind: genericCredential, target: target, blobSize: uint32(len(blob)), blob: &blob[0], persist: localMachinePersistence, username: username}
	ok, _, _ := credWrite.Call(uintptr(unsafe.Pointer(&c)), 0)
	runtime.KeepAlive(blob)
	runtime.KeepAlive(target)
	runtime.KeepAlive(username)
	if ok == 0 {
		return errStoreUnavailable
	}
	return nil
}

func (s nativeCredentialStore) remove(ctx context.Context, d openai.Dialect) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := credentialTarget(s.home, d)
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return errStoreUnavailable
	}
	ok, _, callErr := credDelete.Call(uintptr(unsafe.Pointer(target)), genericCredential, 0)
	runtime.KeepAlive(target)
	if ok == 0 && !errors.Is(callErr, windows.ERROR_NOT_FOUND) {
		return errStoreUnavailable
	}
	return nil
}
