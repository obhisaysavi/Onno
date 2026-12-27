package mountfs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DefaultFlushInterval is the default background interval for flushing queued offline writebacks.
const DefaultFlushInterval = 15 * time.Second

// ErrMountVerificationFailed is returned if a mount driver reports success without exposing a working filesystem.
var ErrMountVerificationFailed = errors.New("mountfs: mountpoint is not serving a working filesystem")

// MountedDrive represents an active mounted VirtualDrive registered in mounts.json.
type MountedDrive struct {
	Drive      *VirtualDrive
	Mountpoint string
	StateDir   string

	driver    OSDriver
	active    ActiveDriverMount
	cancel    context.CancelFunc
	doneCh    chan struct{}
	closeOnce sync.Once
}

// Mount opens a VirtualDrive, verifies and starts the OS mount driver, registers the mount
// in mounts.json, and runs a background writeback flush loop until ctx is canceled or Unmount is called.
func Mount(ctx context.Context, opts Options) (*MountedDrive, error) {
	mountpoint := strings.TrimSpace(opts.Mountpoint)
	if mountpoint == "" {
		return nil, errors.New("mountfs: mountpoint is required")
	}
	opts.Mountpoint = cleanMountpoint(mountpoint)
	if strings.TrimSpace(opts.StateDir) == "" {
		opts.StateDir = DefaultMountStateDir()
	}
	drv := opts.Driver
	if drv == nil {
		drv = defaultOSDriver()
	}

	probe := drv.Probe()
	if !probe.Available {
		return nil, driverUnavailableError(probe)
	}

	vd, err := Open(opts.Engine, opts)
	if err != nil {
		return nil, err
	}

	mountCtx, cancel := context.WithCancel(ctx)
	active, err := drv.Mount(mountCtx, vd, opts.Mountpoint)
	if err != nil {
		cancel()
		_ = vd.Close()
		return nil, err
	}

	// Verify the OS mountpoint is actually live and serving a readable filesystem.
	// Never report mount success if the driver returned without attaching a working filesystem.
	if err := verifyLiveMountpoint(opts.Mountpoint); err != nil {
		cancel()
		_ = active.Unmount()
		_ = vd.Close()
		return nil, fmt.Errorf("%w (%s): %v", ErrMountVerificationFailed, opts.Mountpoint, err)
	}

	hubURL := ""
	if opts.Engine != nil {
		hubURL = opts.Engine.Status(ctx).HubURL
	}
	rec := MountRecord{
		Mountpoint: opts.Mountpoint,
		PID:        os.Getpid(),
		HubURL:     hubURL,
		StateDir:   opts.StateDir,
		Driver:     probe.Driver,
		StartedAt:  time.Now().UTC(),
	}
	if err := RegisterMount(opts.StateDir, rec); err != nil {
		cancel()
		_ = active.Unmount()
		_ = vd.Close()
		return nil, err
	}

	interval := opts.FlushInterval
	if interval <= 0 {
		interval = DefaultFlushInterval
	}

	m := &MountedDrive{
		Drive:      vd,
		Mountpoint: opts.Mountpoint,
		StateDir:   opts.StateDir,
		driver:     drv,
		active:     active,
		cancel:     cancel,
		doneCh:     make(chan struct{}),
	}

	go func() {
		defer close(m.doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-mountCtx.Done():
				return
			case <-ticker.C:
				if vd.Status().PendingWritebacks > 0 {
					if _, err := vd.FlushWriteback(mountCtx); err != nil {
						vd.logger.Debug("background writeback flush deferred", "err", err)
					}
				}
			}
		}
	}()

	return m, nil
}

// Wait blocks until the active mount is unmounted or its context is canceled.
func (m *MountedDrive) Wait() error {
	if m.active != nil {
		return m.active.Wait()
	}
	<-m.doneCh
	return nil
}

// Unmount cleanly stops the background loop, unmounts the OS driver, unregisters mounts.json,
// and closes the underlying VirtualDrive.
func (m *MountedDrive) Unmount() error {
	var firstErr error
	m.closeOnce.Do(func() {
		m.cancel()
		<-m.doneCh

		if m.active != nil {
			if err := m.active.Unmount(); err != nil {
				firstErr = errors.Join(firstErr, err)
			}
		}
		if _, _, err := UnregisterMount(m.StateDir, m.Mountpoint); err != nil {
			firstErr = errors.Join(firstErr, err)
		}
		if m.Drive != nil {
			if err := m.Drive.Close(); err != nil {
				firstErr = errors.Join(firstErr, err)
			}
		}
	})
	return firstErr
}

// Unmount stops and unregisters an active mount recorded in stateDir/mounts.json.
func Unmount(mountpoint, stateDir string) error {
	mp := strings.TrimSpace(mountpoint)
	if mp == "" {
		return errors.New("mountfs: mountpoint is required")
	}
	mp = cleanMountpoint(mp)
	if strings.TrimSpace(stateDir) == "" {
		stateDir = DefaultMountStateDir()
	}

	rec, found, err := UnregisterMount(stateDir, mp)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrNotMounted, mp)
	}

	// Signal the owning mount process if it is a different live PID.
	if rec.PID > 0 && rec.PID != os.Getpid() {
		if proc, err := os.FindProcess(rec.PID); err == nil {
			if err := proc.Signal(os.Interrupt); err != nil {
				_ = proc.Kill()
			}
		}
	}

	if err := defaultOSDriver().Unmount(mp); err != nil {
		return err
	}
	return nil
}

// cleanMountpoint normalizes mountpoint without corrupting Windows bare drive letters ("O:" -> "O:.").
func cleanMountpoint(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) == 2 && s[1] == ':' {
		return strings.ToUpper(s)
	}
	if len(s) == 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return strings.ToUpper(s[:2])
	}
	return filepath.Clean(s)
}

func verifyLiveMountpoint(mountpoint string) error {
	target := mountpoint
	// On Windows, a bare drive letter like "Z:" must be probed as "Z:\".
	if len(target) == 2 && target[1] == ':' {
		target += `\`
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", target)
	}
	_, err = os.ReadDir(target)
	return err
}

// contextDriverMount is a minimal ActiveDriverMount bound to a cancellable context (tests only).
type contextDriverMount struct {
	mountpoint string
	cancel     context.CancelFunc
	done       <-chan struct{}
}

func newContextDriverMount(ctx context.Context, mountpoint string) ActiveDriverMount {
	c, cancel := context.WithCancel(ctx)
	return &contextDriverMount{
		mountpoint: mountpoint,
		cancel:     cancel,
		done:       c.Done(),
	}
}

func (m *contextDriverMount) Unmount() error {
	m.cancel()
	return nil
}

func (m *contextDriverMount) Wait() error {
	<-m.done
	return nil
}
