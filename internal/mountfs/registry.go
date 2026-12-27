package mountfs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// MountRecord describes an active mount persisted in mounts.json so `onno unmount <mountpoint>`
// can locate and cleanly stop/unmount it.
type MountRecord struct {
	Mountpoint string    `json:"mountpoint"`
	PID        int       `json:"pid"`
	HubURL     string    `json:"hub_url,omitempty"`
	StateDir   string    `json:"state_dir"`
	Driver     string    `json:"driver"`
	StartedAt  time.Time `json:"started_at"`
}

var registryMu sync.Mutex

func registryFilePath(stateDir string) string {
	if strings.TrimSpace(stateDir) == "" {
		stateDir = DefaultMountStateDir()
	}
	return filepath.Join(stateDir, "mounts.json")
}

func normalizeMountpointKey(mountpoint string) string {
	cleaned := filepath.Clean(strings.TrimSpace(mountpoint))
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

// ListMounts returns all active mount records persisted in stateDir/mounts.json.
func ListMounts(stateDir string) ([]MountRecord, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	return readMountRegistryLocked(registryFilePath(stateDir))
}

func readMountRegistryLocked(path string) ([]MountRecord, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // path is inside controlled mount state dir.
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("mountfs: read mount registry: %w", err)
	}
	var records []MountRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("mountfs: parse mount registry: %w", err)
	}
	return records, nil
}

func writeMountRegistryLocked(path string, records []MountRecord) error {
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return fmt.Errorf("mountfs: marshal mount registry: %w", err)
	}
	return writeFileAtomic(path, raw)
}

// RegisterMount adds or updates rec in stateDir/mounts.json.
func RegisterMount(stateDir string, rec MountRecord) error {
	registryMu.Lock()
	defer registryMu.Unlock()
	regPath := registryFilePath(stateDir)
	records, err := readMountRegistryLocked(regPath)
	if err != nil {
		return err
	}
	key := normalizeMountpointKey(rec.Mountpoint)
	updated := false
	for i := range records {
		if normalizeMountpointKey(records[i].Mountpoint) == key {
			records[i] = rec
			updated = true
			break
		}
	}
	if !updated {
		records = append(records, rec)
	}
	return writeMountRegistryLocked(regPath, records)
}

// UnregisterMount removes mountpoint from stateDir/mounts.json and returns the removed record (if found).
func UnregisterMount(stateDir, mountpoint string) (*MountRecord, bool, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	regPath := registryFilePath(stateDir)
	records, err := readMountRegistryLocked(regPath)
	if err != nil {
		return nil, false, err
	}
	key := normalizeMountpointKey(mountpoint)
	var removed *MountRecord
	next := make([]MountRecord, 0, len(records))
	for _, r := range records {
		if normalizeMountpointKey(r.Mountpoint) == key {
			cp := r
			removed = &cp
			continue
		}
		next = append(next, r)
	}
	if removed == nil {
		return nil, false, nil
	}
	if err := writeMountRegistryLocked(regPath, next); err != nil {
		return nil, false, err
	}
	return removed, true, nil
}
