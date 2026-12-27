package service

import (
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recordedCall struct {
	Name string
	Args []string
}

type recordingRunner struct {
	calls []recordedCall
}

func (r *recordingRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	cp := make([]string, len(args))
	copy(cp, args)
	r.calls = append(r.calls, recordedCall{Name: name, Args: cp})
	return []byte("ok"), nil
}

func TestLinuxSystemdLifecycle(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	runner := &recordingRunner{}

	mgr, err := NewManager(ManagerOptions{
		OS:          "linux",
		ServiceRoot: tmp,
		Runner:      runner,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	path, err := mgr.Install(ctx, Spec{
		Role:       RoleHub,
		BinaryPath: "/usr/local/bin/onno",
		Args:       []string{"hub", "--listen", "127.0.0.1:8443", "--data-dir", "/var/lib/onno data"},
		WorkDir:    "/var/lib/onno",
		Env:        map[string]string{"ONNO_DATA_DIR": "/var/lib/onno"},
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if filepath.Base(path) != "onno-hub.service" {
		t.Fatalf("unexpected service filename: %s", path)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read unit: %v", err)
	}
	unit := string(raw)
	for _, want := range []string{
		"[Unit]",
		"After=network-online.target",
		`ExecStart=/usr/local/bin/onno hub --listen 127.0.0.1:8443 --data-dir "/var/lib/onno data"`,
		"WorkingDirectory=/var/lib/onno",
		"Environment=ONNO_DATA_DIR=/var/lib/onno",
		"Restart=on-failure",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit missing %q:\n%s", want, unit)
		}
	}

	if len(runner.calls) != 2 || runner.calls[0].Name != "systemctl" || runner.calls[1].Args[1] != "enable" {
		t.Fatalf("unexpected systemctl calls: %+v", runner.calls)
	}

	st, err := mgr.Status(ctx, RoleHub)
	if err != nil || !st.Installed {
		t.Fatalf("expected installed status, got %+v err=%v", st, err)
	}

	installed, err := mgr.ListInstalled(ctx)
	if err != nil || len(installed) != 1 || installed[0].Role != RoleHub {
		t.Fatalf("ListInstalled = %+v, err=%v", installed, err)
	}

	if err := mgr.Restart(ctx, RoleHub); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	removed, err := mgr.Uninstall(ctx, RoleHub)
	if err != nil || !removed {
		t.Fatalf("Uninstall = %v, %v", removed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected unit file removed, stat err=%v", err)
	}

	// Second uninstall is idempotent.
	removed, err = mgr.Uninstall(ctx, RoleHub)
	if err != nil || removed {
		t.Fatalf("second Uninstall = %v, %v; want false, nil", removed, err)
	}
}

func TestMacOSLaunchAgentPlist(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	runner := &recordingRunner{}

	mgr, err := NewManager(ManagerOptions{
		OS:          "darwin",
		ServiceRoot: tmp,
		Runner:      runner,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	path, err := mgr.Install(ctx, Spec{
		Role:       RoleSync,
		BinaryPath: "/Users/alice/.local/bin/onno",
		Args:       []string{"sync", "--config", "/Users/alice/.config/onno/config.json"},
		LogDir:     "/Users/alice/Library/Logs/onno",
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if filepath.Base(path) != "io.onno.sync.plist" {
		t.Fatalf("unexpected plist path: %s", path)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	var parsed any
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid plist XML: %v\n%s", err, string(raw))
	}
	text := string(raw)
	for _, want := range []string{
		"<string>io.onno.sync</string>",
		"<string>/Users/alice/.local/bin/onno</string>",
		"<string>sync</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
		"<key>StandardOutPath</key>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("plist missing %q:\n%s", want, text)
		}
	}

	if len(runner.calls) < 1 || runner.calls[len(runner.calls)-1].Name != "launchctl" {
		t.Fatalf("expected launchctl calls, got %+v", runner.calls)
	}

	removed, err := mgr.Uninstall(ctx, RoleSync)
	if err != nil || !removed {
		t.Fatalf("Uninstall = %v, %v", removed, err)
	}
}

func TestWindowsScheduledTaskXML(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	runner := &recordingRunner{}

	mgr, err := NewManager(ManagerOptions{
		OS:          "windows",
		ServiceRoot: tmp,
		Runner:      runner,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	path, err := mgr.Install(ctx, Spec{
		Role:       RoleMount,
		BinaryPath: `C:\Users\Alice\AppData\Local\Programs\onno\onno.exe`,
		Args:       []string{"mount", `O:`, "--config", `C:\Users\Alice\My Config\config.json`},
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if filepath.Base(path) != "onno-mount.xml" {
		t.Fatalf("unexpected xml path: %s", path)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read task XML: %v", err)
	}
	text := string(raw)
	// Strip UTF-16 declaration label for Go's UTF-8 xml.Unmarshal validation.
	utf8XML := strings.Replace(text, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)
	var parsed any
	if err := xml.Unmarshal([]byte(utf8XML), &parsed); err != nil {
		t.Fatalf("invalid task XML: %v\n%s", err, text)
	}
	for _, want := range []string{
		"<LogonTrigger>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		`<Command>C:\Users\Alice\AppData\Local\Programs\onno\onno.exe</Command>`,
		`mount O: --config &#34;C:\Users\Alice\My Config\config.json&#34;`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("task XML missing %q:\n%s", want, text)
		}
	}

	if len(runner.calls) != 1 || runner.calls[0].Name != "schtasks" || runner.calls[0].Args[0] != "/Create" {
		t.Fatalf("unexpected schtasks calls: %+v", runner.calls)
	}

	removed, err := mgr.Uninstall(ctx, RoleMount)
	if err != nil || !removed {
		t.Fatalf("Uninstall = %v, %v", removed, err)
	}
}

func TestValidationErrors(t *testing.T) {
	if _, err := NewManager(ManagerOptions{OS: "plan9"}); err == nil {
		t.Fatal("expected ErrUnsupportedOS for plan9")
	}
	mgr, err := NewManager(ManagerOptions{OS: "linux", ServiceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := mgr.Render(Spec{Role: Role("bogus"), BinaryPath: "/bin/onno"}); err == nil {
		t.Fatal("expected ErrInvalidRole for bogus role")
	}
}
