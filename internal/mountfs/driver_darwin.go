//go:build darwin

package mountfs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	nfs "github.com/willscott/go-nfs"
	nfshelper "github.com/willscott/go-nfs/helpers"
)

type darwinDriver struct{}

func defaultOSDriver() OSDriver {
	return darwinDriver{}
}

func (darwinDriver) Probe() DriverProbeResult {
	setupHint := "Ensure macOS loopback networking and /sbin/mount_nfs are available, or use `onno sync`"

	if _, err := os.Stat("/sbin/mount_nfs"); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "Loopback NFSv3 (no kext)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("/sbin/mount_nfs not found: %v", err),
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "Loopback NFSv3 (no kext)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("loopback bind 127.0.0.1:0 failed: %v", err),
		}
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "Loopback NFSv3 (no kext)",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("loopback NFS bind verified on %s (/sbin/mount_nfs present, no kext)", addr),
	}
}

func (d darwinDriver) Mount(ctx context.Context, vd *VirtualDrive, mountpoint string) (ActiveDriverMount, error) {
	probe := d.Probe()
	if !probe.Available {
		return nil, driverUnavailableError(probe)
	}
	if vd == nil {
		return nil, errors.New("mountfs: VirtualDrive is required")
	}
	if err := os.MkdirAll(mountpoint, 0o750); err != nil {
		return nil, fmt.Errorf("mountfs: create mountpoint %s: %w", mountpoint, err)
	}
	handleDir := filepath.Join(vd.stateDir, "open-handles")
	if err := os.MkdirAll(handleDir, 0o700); err != nil {
		return nil, fmt.Errorf("mountfs: create open-handles dir: %w", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("mountfs: listen loopback NFS: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("mountfs: unexpected loopback listener address")
	}

	bfs := newOnnoBillyFS(ctx, vd, handleDir)
	handler := nfshelper.NewCachingHandler(nfshelper.NewNullAuthHandler(bfs), 1024)

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = nfs.Serve(ln, handler)
	}()

	// Mount loopback NFSv3 without kernel extensions.
	mountOpts := fmt.Sprintf("nolocks,vers=3,tcp,rsize=131072,wsize=131072,port=%d,mountport=%d", tcpAddr.Port, tcpAddr.Port)
	cmd := exec.CommandContext(ctx, "/sbin/mount_nfs", "-o", mountOpts, "127.0.0.1:/", mountpoint) //nolint:gosec // local loopback NFSv3 mount.
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("mountfs: /sbin/mount_nfs failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	m := &darwinActiveMount{
		listener:   ln,
		mountpoint: mountpoint,
		doneCh:     serveDone,
	}

	go func() {
		select {
		case <-ctx.Done():
			_ = m.Unmount()
		case <-serveDone:
		}
	}()

	return m, nil
}

func (darwinDriver) Unmount(mountpoint string) error {
	if _, err := os.Stat("/sbin/umount"); err == nil {
		if out, err := exec.Command("/sbin/umount", mountpoint).CombinedOutput(); err != nil { //nolint:gosec // mountpoint is user-supplied CLI path.
			return fmt.Errorf("umount %s: %v (%s)", mountpoint, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

type darwinActiveMount struct {
	listener   net.Listener
	mountpoint string
	doneCh     chan struct{}
	once       sync.Once
}

func (m *darwinActiveMount) Unmount() error {
	var unmountErr error
	m.once.Do(func() {
		if _, err := os.Stat("/sbin/umount"); err == nil {
			if out, err := exec.Command("/sbin/umount", m.mountpoint).CombinedOutput(); err != nil { //nolint:gosec // mountpoint is user-supplied CLI path.
				unmountErr = fmt.Errorf("umount %s: %v (%s)", m.mountpoint, err, strings.TrimSpace(string(out)))
			}
		}
		if m.listener != nil {
			_ = m.listener.Close()
		}
		select {
		case <-m.doneCh:
		case <-time.After(5 * time.Second):
		}
	})
	return unmountErr
}

func (m *darwinActiveMount) Wait() error {
	<-m.doneCh
	return nil
}
