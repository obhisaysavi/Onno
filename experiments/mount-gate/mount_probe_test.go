package mountgate

import (
	"errors"
	"syscall"
	"testing"
)

func TestMount100OpHarness(t *testing.T) {
	rep, err := Run100OpHarness(t.TempDir())
	if err != nil {
		t.Fatalf("Run100OpHarness failed: %v", err)
	}

	t.Logf("Host: %s/%s | ops=%d | hits=%d misses=%d | offlineErrs=%d | queued=%d flushed=%d | cleanUnmount=%v",
		rep.OS, rep.Arch, rep.TotalOps, rep.CacheHits, rep.CacheMisses,
		rep.OfflineReadErrors, rep.OfflineQueued, rep.WritebacksFlushed, rep.CleanUnmount)
	t.Logf("Driver probe: driver=%s available=%v cgo=%v detail=%s",
		rep.DriverProbe.Driver, rep.DriverProbe.Available, rep.DriverProbe.CGOEnabled, rep.DriverProbe.Detail)

	if rep.TotalOps != 100 {
		t.Fatalf("expected 100 sequential ops, got %d", rep.TotalOps)
	}
	if rep.OfflineReadErrors != 10 {
		t.Fatalf("expected 10 offline EIO read errors, got %d", rep.OfflineReadErrors)
	}
	if rep.OfflineQueued != 10 || rep.WritebacksFlushed != 10 {
		t.Fatalf("expected 10 queued and 10 flushed writebacks, got queued=%d flushed=%d", rep.OfflineQueued, rep.WritebacksFlushed)
	}
	if !rep.CleanUnmount {
		t.Fatalf("expected clean unmount")
	}
}

func TestMountDiskReserveENOSPC(t *testing.T) {
	hub := NewRemoteHub()
	hub.Seed("/drive/a.txt", []byte("hello"))

	// Tiny 32-byte writeback reserve cap to trigger ENOSPC deterministically.
	vm, err := NewVirtualMount(hub, t.TempDir(), 4096, 32)
	if err != nil {
		t.Fatalf("NewVirtualMount: %v", err)
	}
	if err := vm.Mount(); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if _, err := vm.ReadFile("/drive/a.txt"); err != nil {
		t.Fatalf("cache warm read: %v", err)
	}

	hub.SetOnline(false)
	err = vm.WriteFile("/drive/a.txt", make([]byte, 64))
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected ENOSPC when exceeding disk reserve, got %v", err)
	}
	if err := vm.Unmount(); err != nil {
		t.Fatalf("Unmount: %v", err)
	}
}
