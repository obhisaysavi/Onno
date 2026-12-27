//go:build !windows && !darwin && !linux

package keychain

type unsupportedKeychain struct{}

func defaultOSKeychain() Store { return unsupportedKeychain{} }

func (unsupportedKeychain) Get(string) (string, error) { return "", ErrUnavailable }
func (unsupportedKeychain) Set(string, string) error   { return ErrUnavailable }
func (unsupportedKeychain) Delete(string) error        { return ErrUnavailable }
