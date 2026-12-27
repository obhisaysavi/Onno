//go:build linux

package keychain

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const linuxServiceName = "onno"

type linuxKeychain struct{}

func defaultOSKeychain() Store {
	return linuxKeychain{}
}

func (linuxKeychain) Set(key, secret string) error {
	if key == "" {
		return errors.New("keychain: empty key")
	}
	if _, err := exec.LookPath("secret-tool"); err != nil {
		return ErrUnavailable
	}
	cmd := exec.Command("secret-tool", "store", "--label=Onno Credential", "service", linuxServiceName, "account", key) //nolint:gosec // key is deterministic internal identifier.
	cmd.Stdin = strings.NewReader(secret)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("keychain: secret-tool store: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (linuxKeychain) Get(key string) (string, error) {
	if key == "" {
		return "", ErrNotFound
	}
	if _, err := exec.LookPath("secret-tool"); err != nil {
		return "", ErrUnavailable
	}
	cmd := exec.Command("secret-tool", "lookup", "service", linuxServiceName, "account", key) //nolint:gosec // key is deterministic internal identifier.
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", ErrNotFound
	}
	val := strings.TrimRight(stdout.String(), "\r\n")
	if val == "" {
		return "", ErrNotFound
	}
	return val, nil
}

func (linuxKeychain) Delete(key string) error {
	if key == "" {
		return nil
	}
	if _, err := exec.LookPath("secret-tool"); err != nil {
		return ErrUnavailable
	}
	cmd := exec.Command("secret-tool", "clear", "service", linuxServiceName, "account", key) //nolint:gosec // key is deterministic internal identifier.
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("keychain: secret-tool clear: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
