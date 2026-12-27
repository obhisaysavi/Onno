//go:build darwin

package keychain

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const darwinServiceName = "io.onno.credentials"

type darwinKeychain struct{}

func defaultOSKeychain() Store {
	return darwinKeychain{}
}

func (darwinKeychain) Set(key, secret string) error {
	if key == "" {
		return errors.New("keychain: empty key")
	}
	if _, err := exec.LookPath("security"); err != nil {
		return ErrUnavailable
	}
	// Pass secret via stdin (-i / add-generic-password -w) - avoid exposing in args?
	// On macOS, `security -i` reads commands from stdin so the secret never appears in `ps` output.
	cmd := exec.Command("security", "-i")
	line := fmt.Sprintf("add-generic-password -U -s %q -a %q -w %q\n", darwinServiceName, key, secret)
	cmd.Stdin = strings.NewReader(line)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("keychain: security add-generic-password: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (darwinKeychain) Get(key string) (string, error) {
	if key == "" {
		return "", ErrNotFound
	}
	if _, err := exec.LookPath("security"); err != nil {
		return "", ErrUnavailable
	}
	cmd := exec.Command("security", "find-generic-password", "-s", darwinServiceName, "-a", key, "-w") //nolint:gosec // key is deterministic internal identifier.
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if strings.Contains(strings.ToLower(stderr.String()), "could not be found") {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("keychain: security find-generic-password: %w", err)
	}
	return strings.TrimRight(stdout.String(), "\r\n"), nil
}

func (darwinKeychain) Delete(key string) error {
	if key == "" {
		return nil
	}
	if _, err := exec.LookPath("security"); err != nil {
		return ErrUnavailable
	}
	cmd := exec.Command("security", "delete-generic-password", "-s", darwinServiceName, "-a", key) //nolint:gosec // key is deterministic internal identifier.
	if out, err := cmd.CombinedOutput(); err != nil {
		if strings.Contains(strings.ToLower(string(out)), "could not be found") {
			return nil
		}
		return fmt.Errorf("keychain: security delete-generic-password: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
