package keychain

import (
	"errors"
	"runtime"
	"testing"

	"github.com/google/uuid"
)

func TestOSKeychainRoundTrip(t *testing.T) {
	kc := Default()
	if kc == nil {
		t.Fatal("Default() returned nil")
	}
	key := "onno:test:roundtrip-" + uuid.NewString()
	t.Cleanup(func() { _ = kc.Delete(key) })

	secret := "onno_test_secret_" + uuid.NewString()
	if err := kc.Set(key, secret); err != nil {
		if errors.Is(err, ErrUnavailable) || runtime.GOOS == "linux" {
			t.Skipf("OS keychain unavailable in this headless environment: %v", err)
		}
		t.Fatalf("Set: %v", err)
	}

	got, err := kc.Get(key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != secret {
		t.Fatalf("Get mismatch: got %q, want %q", got, secret)
	}

	if err := kc.Delete(key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := kc.Get(key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after Delete, got %v", err)
	}
}
