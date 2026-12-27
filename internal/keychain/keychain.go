// Package keychain provides OS-native credential storage (Windows Credential Manager,
// macOS Keychain, Linux Secret Service) with clean error signaling so callers can fall
// back to 0600 local config files on headless hosts.
package keychain

import (
	"errors"
	"os"
	"strings"
)

// ErrUnavailable indicates no OS keychain backend is available on the current host (e.g. headless Linux).
var ErrUnavailable = errors.New("os keychain unavailable")

// ErrNotFound indicates the requested key does not exist in the OS keychain.
var ErrNotFound = errors.New("keychain entry not found")

// Store abstracts secret persistence in the host OS keychain.
type Store interface {
	Get(key string) (string, error)
	Set(key, secret string) error
	Delete(key string) error
}

type disabledStore struct{}

func (disabledStore) Get(string) (string, error) { return "", ErrUnavailable }
func (disabledStore) Set(string, string) error   { return ErrUnavailable }
func (disabledStore) Delete(string) error        { return nil }

// Default returns the native OS keychain Store for the current platform,
// or an unavailable store when ONNO_DISABLE_KEYCHAIN=1 is set (forcing 0600 file fallback).
func Default() Store {
	if v := strings.TrimSpace(os.Getenv("ONNO_DISABLE_KEYCHAIN")); v == "1" || strings.EqualFold(v, "true") {
		return disabledStore{}
	}
	return defaultOSKeychain()
}
