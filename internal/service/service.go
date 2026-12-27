// Package service generates and manages OS auto-start service definitions for Onno
// (Linux systemd, macOS LaunchAgent, and Windows Scheduled Task).
package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Role identifies which Onno background component a service runs.
type Role string

const (
	// RoleHub runs the Onno hub server.
	RoleHub Role = "hub"
	// RoleSync runs the local folder sync daemon.
	RoleSync Role = "sync"
	// RoleMount runs the virtual drive mount daemon.
	RoleMount Role = "mount"
)

// AllRoles lists every supported Onno service role in deterministic order.
var AllRoles = []Role{RoleHub, RoleSync, RoleMount}

// ErrInvalidRole is returned when an unknown service role is supplied.
var ErrInvalidRole = errors.New("service: invalid role (expected hub, sync, or mount)")

// ErrUnsupportedOS is returned when an unsupported operating system is targeted.
var ErrUnsupportedOS = errors.New("service: unsupported operating system")

// Runner executes OS service control commands (systemctl, launchctl, schtasks).
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // OS service manager commands use validated fixed executables.
	return cmd.CombinedOutput()
}

type noopRunner struct{}

func (noopRunner) Run(_ context.Context, _ string, _ ...string) ([]byte, error) {
	return nil, nil
}

// ManagerOptions configures an OS service Manager.
type ManagerOptions struct {
	// OS overrides runtime.GOOS for cross-OS generation and testing (linux, darwin, windows).
	OS string
	// ServiceRoot overrides the directory where service unit/plist/XML files are stored.
	// When ServiceRoot is set and Runner is nil, OS activation commands are skipped so
	// disposable/test runs never mutate real host OS services.
	ServiceRoot string
	// SystemWide selects /etc/systemd/system on Linux when ServiceRoot is empty.
	SystemWide bool
	// Runner overrides the command runner used to register/start/stop/remove services.
	Runner Runner
}

// Manager installs, inspects, restarts, and removes Onno OS services.
type Manager struct {
	goos        string
	serviceRoot string
	systemWide  bool
	runner      Runner
}

// Spec describes the Onno service to generate and register.
type Spec struct {
	Role        Role
	BinaryPath  string
	Args        []string
	WorkDir     string
	Env         map[string]string
	Description string
	LogDir      string
}

// Status reports the installation and runtime state of an Onno service.
type Status struct {
	Role      Role   `json:"role"`
	OS        string `json:"os"`
	Installed bool   `json:"installed"`
	Path      string `json:"path"`
	Detail    string `json:"detail,omitempty"`
}

// NewManager creates a Manager with the provided options.
func NewManager(opts ManagerOptions) (*Manager, error) {
	targetOS := strings.ToLower(strings.TrimSpace(opts.OS))
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	switch targetOS {
	case "linux", "darwin", "windows":
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedOS, targetOS)
	}

	r := opts.Runner
	if r == nil {
		if strings.TrimSpace(opts.ServiceRoot) != "" {
			r = noopRunner{}
		} else {
			r = execRunner{}
		}
	}

	return &Manager{
		goos:        targetOS,
		serviceRoot: strings.TrimSpace(opts.ServiceRoot),
		systemWide:  opts.SystemWide,
		runner:      r,
	}, nil
}

// ValidateRole checks that role is one of hub, sync, or mount.
func ValidateRole(role Role) error {
	switch role {
	case RoleHub, RoleSync, RoleMount:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidRole, role)
	}
}

// ServiceName returns the OS-native service identifier for role.
func (m *Manager) ServiceName(role Role) string {
	switch m.goos {
	case "darwin":
		return "io.onno." + string(role)
	case "windows":
		return "Onno-" + string(role)
	default:
		return "onno-" + string(role) + ".service"
	}
}

// ServicePath returns the absolute path to the service definition file for role.
func (m *Manager) ServicePath(role Role) (string, error) {
	if err := ValidateRole(role); err != nil {
		return "", err
	}

	root := m.serviceRoot
	if root == "" {
		var err error
		root, err = m.defaultServiceRoot()
		if err != nil {
			return "", err
		}
	}

	switch m.goos {
	case "linux":
		return filepath.Join(root, "onno-"+string(role)+".service"), nil
	case "darwin":
		return filepath.Join(root, "io.onno."+string(role)+".plist"), nil
	case "windows":
		return filepath.Join(root, "onno-"+string(role)+".xml"), nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedOS, m.goos)
	}
}

func (m *Manager) defaultServiceRoot() (string, error) {
	if m.goos == "linux" && m.systemWide {
		return "/etc/systemd/system", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("service: resolve user home dir: %w", err)
	}
	switch m.goos {
	case "linux":
		return filepath.Join(home, ".config", "systemd", "user"), nil
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents"), nil
	case "windows":
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			return filepath.Join(localAppData, "onno", "services"), nil
		}
		return filepath.Join(home, "AppData", "Local", "onno", "services"), nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedOS, m.goos)
	}
}

// Render generates the OS-native service definition file contents for spec.
func (m *Manager) Render(spec Spec) (string, error) {
	if err := ValidateRole(spec.Role); err != nil {
		return "", err
	}
	bin := strings.TrimSpace(spec.BinaryPath)
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("service: resolve executable path: %w", err)
		}
		bin = exe
	}
	spec.BinaryPath = bin
	if strings.TrimSpace(spec.Description) == "" {
		spec.Description = defaultDescription(spec.Role)
	}

	switch m.goos {
	case "linux":
		return renderSystemdUnit(spec, m.systemWide), nil
	case "darwin":
		return renderLaunchAgentPlist(spec)
	case "windows":
		return renderWindowsTaskXML(spec)
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedOS, m.goos)
	}
}

// Install writes the OS service definition file and registers it with the OS service manager.
func (m *Manager) Install(ctx context.Context, spec Spec) (string, error) {
	content, err := m.Render(spec)
	if err != nil {
		return "", err
	}
	path, err := m.ServicePath(spec.Role)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", fmt.Errorf("service: create service directory: %w", err)
	}
	if err := writeFileAtomic(path, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("service: write definition %q: %w", path, err)
	}

	if err := m.activate(ctx, spec.Role, path); err != nil {
		return path, err
	}
	return path, nil
}

// Uninstall stops, unregisters, and removes the OS service definition for role.
// It returns true if a service definition existed and was removed.
func (m *Manager) Uninstall(ctx context.Context, role Role) (bool, error) {
	path, err := m.ServicePath(role)
	if err != nil {
		return false, err
	}
	existed := false
	if _, err := os.Stat(path); err == nil {
		existed = true
	}

	// Best-effort deactivate before removing definition file.
	_ = m.deactivate(ctx, role, path)

	if existed {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return false, fmt.Errorf("service: remove definition %q: %w", path, err)
		}
	}
	if m.goos == "linux" {
		_ = m.runSystemctl(ctx, "daemon-reload")
	}
	return existed, nil
}

// Stop stops the service if it is running.
func (m *Manager) Stop(ctx context.Context, role Role) error {
	if err := ValidateRole(role); err != nil {
		return err
	}
	switch m.goos {
	case "linux":
		return m.runSystemctl(ctx, "stop", m.ServiceName(role))
	case "darwin":
		path, err := m.ServicePath(role)
		if err != nil {
			return err
		}
		_, err = m.runner.Run(ctx, "launchctl", "unload", path)
		return err
	case "windows":
		_, err := m.runner.Run(ctx, "schtasks", "/End", "/TN", m.ServiceName(role))
		return err
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedOS, m.goos)
	}
}

// Restart restarts an installed service (used after `onno upgrade`).
func (m *Manager) Restart(ctx context.Context, role Role) error {
	if err := ValidateRole(role); err != nil {
		return err
	}
	switch m.goos {
	case "linux":
		return m.runSystemctl(ctx, "restart", m.ServiceName(role))
	case "darwin":
		path, err := m.ServicePath(role)
		if err != nil {
			return err
		}
		_, _ = m.runner.Run(ctx, "launchctl", "unload", path)
		_, err = m.runner.Run(ctx, "launchctl", "load", "-w", path)
		return err
	case "windows":
		_, _ = m.runner.Run(ctx, "schtasks", "/End", "/TN", m.ServiceName(role))
		_, err := m.runner.Run(ctx, "schtasks", "/Run", "/TN", m.ServiceName(role))
		return err
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedOS, m.goos)
	}
}

// Status checks whether the service definition for role is installed.
func (m *Manager) Status(_ context.Context, role Role) (Status, error) {
	path, err := m.ServicePath(role)
	if err != nil {
		return Status{}, err
	}
	st := Status{
		Role: role,
		OS:   m.goos,
		Path: path,
	}
	if _, err := os.Stat(path); err == nil {
		st.Installed = true
		st.Detail = "installed"
	} else if os.IsNotExist(err) {
		st.Detail = "not installed"
	} else {
		return Status{}, err
	}
	return st, nil
}

// ListInstalled returns all Onno roles that currently have an installed service definition.
func (m *Manager) ListInstalled(ctx context.Context) ([]Status, error) {
	var out []Status
	for _, role := range AllRoles {
		st, err := m.Status(ctx, role)
		if err != nil {
			return nil, err
		}
		if st.Installed {
			out = append(out, st)
		}
	}
	return out, nil
}

func (m *Manager) activate(ctx context.Context, role Role, path string) error {
	switch m.goos {
	case "linux":
		if err := m.runSystemctl(ctx, "daemon-reload"); err != nil {
			return fmt.Errorf("service: systemctl daemon-reload: %w", err)
		}
		if err := m.runSystemctl(ctx, "enable", "--now", m.ServiceName(role)); err != nil {
			return fmt.Errorf("service: systemctl enable --now: %w", err)
		}
		return nil
	case "darwin":
		_, _ = m.runner.Run(ctx, "launchctl", "unload", path)
		if out, err := m.runner.Run(ctx, "launchctl", "load", "-w", path); err != nil {
			return fmt.Errorf("service: launchctl load: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	case "windows":
		if out, err := m.runner.Run(ctx, "schtasks", "/Create", "/TN", m.ServiceName(role), "/XML", path, "/F"); err != nil {
			return fmt.Errorf("service: schtasks /Create: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedOS, m.goos)
	}
}

func (m *Manager) deactivate(ctx context.Context, role Role, path string) error {
	switch m.goos {
	case "linux":
		return m.runSystemctl(ctx, "disable", "--now", m.ServiceName(role))
	case "darwin":
		_, err := m.runner.Run(ctx, "launchctl", "unload", "-w", path)
		return err
	case "windows":
		_, _ = m.runner.Run(ctx, "schtasks", "/End", "/TN", m.ServiceName(role))
		_, err := m.runner.Run(ctx, "schtasks", "/Delete", "/TN", m.ServiceName(role), "/F")
		return err
	default:
		return fmt.Errorf("%w: %s", ErrUnsupportedOS, m.goos)
	}
}

func (m *Manager) runSystemctl(ctx context.Context, args ...string) error {
	fullArgs := make([]string, 0, len(args)+1)
	if !m.systemWide {
		fullArgs = append(fullArgs, "--user")
	}
	fullArgs = append(fullArgs, args...)
	out, err := m.runner.Run(ctx, "systemctl", fullArgs...)
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func defaultDescription(role Role) string {
	switch role {
	case RoleHub:
		return "Onno Shared Drive Hub Server"
	case RoleSync:
		return "Onno Local Folder Sync Daemon"
	case RoleMount:
		return "Onno Virtual Drive Mount Daemon"
	default:
		return "Onno Service"
	}
}

func renderSystemdUnit(spec Spec, systemWide bool) string {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", sanitizeSingleLine(spec.Description))
	b.WriteString("After=network-online.target\n")
	b.WriteString("Wants=network-online.target\n\n")

	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	parts := make([]string, 0, 1+len(spec.Args))
	parts = append(parts, quoteSystemdArg(spec.BinaryPath))
	for _, a := range spec.Args {
		parts = append(parts, quoteSystemdArg(a))
	}
	fmt.Fprintf(&b, "ExecStart=%s\n", strings.Join(parts, " "))
	if strings.TrimSpace(spec.WorkDir) != "" {
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", sanitizeSingleLine(spec.WorkDir))
	}
	if len(spec.Env) > 0 {
		keys := sortedKeys(spec.Env)
		for _, k := range keys {
			fmt.Fprintf(&b, "Environment=%s\n", quoteSystemdArg(k+"="+spec.Env[k]))
		}
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5\n\n")

	b.WriteString("[Install]\n")
	if systemWide {
		b.WriteString("WantedBy=multi-user.target\n")
	} else {
		b.WriteString("WantedBy=default.target\n")
	}
	return b.String()
}

func quoteSystemdArg(s string) string {
	s = sanitizeSingleLine(s)
	if !strings.ContainsAny(s, " \t\"'\\") && s != "" {
		return s
	}
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func renderLaunchAgentPlist(spec Spec) (string, error) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")
	b.WriteString("  <key>Label</key>\n")
	fmt.Fprintf(&b, "  <string>%s</string>\n", xmlEscape("io.onno."+string(spec.Role)))
	b.WriteString("  <key>ProgramArguments</key>\n")
	b.WriteString("  <array>\n")
	fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(spec.BinaryPath))
	for _, a := range spec.Args {
		fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(a))
	}
	b.WriteString("  </array>\n")
	if strings.TrimSpace(spec.WorkDir) != "" {
		b.WriteString("  <key>WorkingDirectory</key>\n")
		fmt.Fprintf(&b, "  <string>%s</string>\n", xmlEscape(spec.WorkDir))
	}
	if len(spec.Env) > 0 {
		b.WriteString("  <key>EnvironmentVariables</key>\n")
		b.WriteString("  <dict>\n")
		for _, k := range sortedKeys(spec.Env) {
			fmt.Fprintf(&b, "    <key>%s</key>\n", xmlEscape(k))
			fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(spec.Env[k]))
		}
		b.WriteString("  </dict>\n")
	}
	if strings.TrimSpace(spec.LogDir) != "" {
		outLog := filepath.Join(spec.LogDir, "onno-"+string(spec.Role)+".out.log")
		errLog := filepath.Join(spec.LogDir, "onno-"+string(spec.Role)+".err.log")
		b.WriteString("  <key>StandardOutPath</key>\n")
		fmt.Fprintf(&b, "  <string>%s</string>\n", xmlEscape(outLog))
		b.WriteString("  <key>StandardErrorPath</key>\n")
		fmt.Fprintf(&b, "  <string>%s</string>\n", xmlEscape(errLog))
	}
	b.WriteString("  <key>RunAtLoad</key>\n")
	b.WriteString("  <true/>\n")
	b.WriteString("  <key>KeepAlive</key>\n")
	b.WriteString("  <true/>\n")
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String(), nil
}

func renderWindowsTaskXML(spec Spec) (string, error) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-16"?>` + "\n")
	b.WriteString(`<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">` + "\n")
	b.WriteString("  <RegistrationInfo>\n")
	fmt.Fprintf(&b, "    <Description>%s</Description>\n", xmlEscape(spec.Description))
	b.WriteString("  </RegistrationInfo>\n")
	b.WriteString("  <Triggers>\n")
	b.WriteString("    <LogonTrigger>\n")
	b.WriteString("      <Enabled>true</Enabled>\n")
	b.WriteString("    </LogonTrigger>\n")
	b.WriteString("  </Triggers>\n")
	b.WriteString("  <Principals>\n")
	b.WriteString(`    <Principal id="Author">` + "\n")
	b.WriteString("      <LogonType>InteractiveToken</LogonType>\n")
	b.WriteString("      <RunLevel>LeastPrivilege</RunLevel>\n")
	b.WriteString("    </Principal>\n")
	b.WriteString("  </Principals>\n")
	b.WriteString("  <Settings>\n")
	b.WriteString("    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>\n")
	b.WriteString("    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>\n")
	b.WriteString("    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>\n")
	b.WriteString("    <AllowHardTerminate>true</AllowHardTerminate>\n")
	b.WriteString("    <StartWhenAvailable>true</StartWhenAvailable>\n")
	b.WriteString("    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>\n")
	b.WriteString("    <RestartOnFailure>\n")
	b.WriteString("      <Interval>PT1M</Interval>\n")
	b.WriteString("      <Count>3</Count>\n")
	b.WriteString("    </RestartOnFailure>\n")
	b.WriteString("    <Enabled>true</Enabled>\n")
	b.WriteString("    <Hidden>false</Hidden>\n")
	b.WriteString("    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>\n")
	b.WriteString("  </Settings>\n")
	b.WriteString(`  <Actions Context="Author">` + "\n")
	b.WriteString("    <Exec>\n")
	fmt.Fprintf(&b, "      <Command>%s</Command>\n", xmlEscape(spec.BinaryPath))
	if len(spec.Args) > 0 {
		quoted := make([]string, 0, len(spec.Args))
		for _, a := range spec.Args {
			quoted = append(quoted, quoteWindowsArg(a))
		}
		fmt.Fprintf(&b, "      <Arguments>%s</Arguments>\n", xmlEscape(strings.Join(quoted, " ")))
	}
	if strings.TrimSpace(spec.WorkDir) != "" {
		fmt.Fprintf(&b, "      <WorkingDirectory>%s</WorkingDirectory>\n", xmlEscape(spec.WorkDir))
	}
	b.WriteString("    </Exec>\n")
	b.WriteString("  </Actions>\n")
	b.WriteString("</Task>\n")
	return b.String(), nil
}

func quoteWindowsArg(s string) string {
	s = sanitizeSingleLine(s)
	if !strings.ContainsAny(s, " \t\"") && s != "" {
		return s
	}
	escaped := strings.ReplaceAll(s, `"`, `\"`)
	return `"` + escaped + `"`
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".onno-svc-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
