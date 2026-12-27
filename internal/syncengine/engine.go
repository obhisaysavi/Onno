package syncengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
)

// Default intervals for the sync daemon (spec/03 §2).
const (
	DefaultDebounceInterval   = 500 * time.Millisecond
	DefaultDeltaPollInterval  = 60 * time.Second
	DefaultFullRescanInterval = 10 * time.Minute
	DefaultRetryBaseDelay     = 2 * time.Second
	DefaultRetryMaxDelay      = 60 * time.Second
	DefaultRetryWarnAfter     = 5 * time.Minute
)

// EngineState represents the high-level runtime state of the sync engine.
type EngineState string

// Supported EngineState values aligned with UI/CLI status states.
const (
	StateSynced           EngineState = "synced"
	StateSyncing          EngineState = "syncing"
	StateOffline          EngineState = "offline"
	StatePausedMassDelete EngineState = "paused_mass_delete"
	StateError            EngineState = "error"
)

// EngineConfig configures a shared Sync Engine instance.
type EngineConfig struct {
	HubURL                 string
	BearerToken            string
	TokenID                string
	DeviceName             string
	PinSHA256              string
	SyncDir                string
	StateDBPath            string
	StagingDir             string
	ClientMode             string
	MaxConcurrentTransfers int
	OptInOverrides         []string
	DebounceInterval       time.Duration
	DeltaPollInterval      time.Duration
	FullRescanInterval     time.Duration
	RetryBaseDelay         time.Duration
	RetryMaxDelay          time.Duration
	RetryWarnAfter         time.Duration
	Logger                 *slog.Logger
	HTTPClient             *http.Client
	Now                    func() time.Time
	// OpenFileForRead optionally overrides os.Open when reading local files for upload (used for locked-file testing).
	OpenFileForRead func(path string) (*os.File, error)
}

// EngineStatus is a snapshot of the sync engine's current status for UI and `onno status`.
type EngineStatus struct {
	State           EngineState      `json:"state"`
	HubURL          string           `json:"hub_url"`
	DeviceName      string           `json:"device_name,omitempty"`
	SyncDir         string           `json:"sync_dir"`
	InstanceID      string           `json:"instance_id,omitempty"`
	LastChangeID    int64            `json:"last_change_id"`
	LastSyncAt      *time.Time       `json:"last_sync_at,omitempty"`
	SyncedFileCount int              `json:"synced_file_count"`
	IgnoredCount    int              `json:"ignored_count"`
	SyncFolders     []string         `json:"sync_folders"`
	PendingRetries  []PendingRetry   `json:"pending_retries,omitempty"`
	MassDeleteAlert *MassDeleteAlert `json:"mass_delete_alert,omitempty"`
	LastError       string           `json:"last_error,omitempty"`
}

// Engine is the shared client sync engine backing both `onno sync` and future `onno mount`.
type Engine struct {
	cfg        EngineConfig
	client     *HubClient
	state      *StateDB
	logger     *slog.Logger
	now        func() time.Time
	stagingDir string

	syncMu sync.Mutex

	statusMu    sync.RWMutex
	curState    EngineState
	lastSyncAt  *time.Time
	lastError   string
	ignoredList []IgnoredEntry
}

// New constructs and initializes an Engine with its local SQLite state DB and HubClient.
func New(cfg EngineConfig) (*Engine, error) {
	if strings.TrimSpace(cfg.HubURL) == "" {
		return nil, errors.New("syncengine: HubURL is required")
	}
	if cfg.SyncDir == "" {
		cfg.SyncDir = DefaultSyncDir()
	}
	if cfg.StateDBPath == "" {
		cfg.StateDBPath = filepath.Join(cfg.SyncDir, InternalSyncMetaDir, "state.db")
	}
	if cfg.StagingDir == "" {
		cfg.StagingDir = filepath.Join(cfg.SyncDir, InternalSyncMetaDir, "staging")
	}
	if cfg.ClientMode == "" {
		cfg.ClientMode = store.ClientModeSync
	}
	if cfg.MaxConcurrentTransfers <= 0 {
		cfg.MaxConcurrentTransfers = DefaultMaxConcurrentTransfers
	}
	if cfg.DebounceInterval <= 0 {
		cfg.DebounceInterval = DefaultDebounceInterval
	}
	if cfg.DeltaPollInterval <= 0 {
		cfg.DeltaPollInterval = DefaultDeltaPollInterval
	}
	if cfg.FullRescanInterval <= 0 {
		cfg.FullRescanInterval = DefaultFullRescanInterval
	}
	if cfg.RetryBaseDelay <= 0 {
		cfg.RetryBaseDelay = DefaultRetryBaseDelay
	}
	if cfg.RetryMaxDelay <= 0 {
		cfg.RetryMaxDelay = DefaultRetryMaxDelay
	}
	if cfg.RetryWarnAfter <= 0 {
		cfg.RetryWarnAfter = DefaultRetryWarnAfter
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	client, err := NewHubClient(cfg.HubURL, cfg.BearerToken, cfg.TokenID, cfg.PinSHA256, cfg.MaxConcurrentTransfers, cfg.HTTPClient)
	if err != nil {
		return nil, err
	}
	st, err := OpenStateDB(cfg.StateDBPath)
	if err != nil {
		return nil, err
	}

	e := &Engine{
		cfg:        cfg,
		client:     client,
		state:      st,
		logger:     cfg.Logger,
		now:        cfg.Now,
		stagingDir: cfg.StagingDir,
		curState:   StateSynced,
	}
	if existingIgnored, err := st.ListIgnored(context.Background()); err == nil {
		e.ignoredList = existingIgnored
	}
	return e, nil
}

// Close releases the local state database.
func (e *Engine) Close() error {
	return e.state.Close()
}

// Client returns the underlying HubClient (used by onno mount and CLI helpers).
func (e *Engine) Client() *HubClient { return e.client }

// StateDB returns the local state database.
func (e *Engine) StateDB() *StateDB { return e.state }

// ListIgnored returns every currently ignored or skipped local path and its plain-language reason.
func (e *Engine) ListIgnored() []IgnoredEntry {
	e.statusMu.RLock()
	defer e.statusMu.RUnlock()
	out := make([]IgnoredEntry, len(e.ignoredList))
	copy(out, e.ignoredList)
	return out
}

// Status returns a consistent snapshot of the engine's current sync state.
func (e *Engine) Status(ctx context.Context) EngineStatus {
	e.statusMu.RLock()
	st := EngineStatus{
		State:        e.curState,
		HubURL:       e.cfg.HubURL,
		DeviceName:   e.cfg.DeviceName,
		SyncDir:      e.cfg.SyncDir,
		LastSyncAt:   e.lastSyncAt,
		IgnoredCount: len(e.ignoredList),
		LastError:    e.lastError,
	}
	e.statusMu.RUnlock()

	if inst, cid, err := e.state.GetCursor(ctx); err == nil {
		st.InstanceID = inst
		st.LastChangeID = cid
	}
	if entries, err := e.state.ListEntries(ctx); err == nil {
		for _, en := range entries {
			if !en.IsDir {
				st.SyncedFileCount++
			}
		}
	}
	if folders, err := e.state.GetSyncFolders(ctx); err == nil {
		st.SyncFolders = folders
	}
	if retries, err := e.state.ListRetries(ctx); err == nil {
		st.PendingRetries = retries
	}
	if alert, err := e.state.GetMassDeleteAlert(ctx); err == nil && alert != nil {
		st.MassDeleteAlert = alert
		st.State = StatePausedMassDelete
	}
	return st
}

// SyncFolders fetches the current selective sync folder allowlist from the hub (or local cache if offline).
func (e *Engine) SyncFolders(ctx context.Context) ([]string, error) {
	folders, err := e.client.GetSyncFolders(ctx)
	if err != nil {
		local, lerr := e.state.GetSyncFolders(ctx)
		if lerr == nil {
			return local, err
		}
		return nil, err
	}
	_ = e.state.SetSyncFolders(ctx, folders)
	return folders, nil
}

// AddSyncFolder adds folder to the device's selective sync allowlist on the hub and locally.
func (e *Engine) AddSyncFolder(ctx context.Context, folder string) ([]string, error) {
	norm, _, err := drive.NormalizeAndValidatePath(folder)
	if err != nil {
		return nil, err
	}
	cur, err := e.client.GetSyncFolders(ctx)
	if err != nil {
		return nil, err
	}
	if !containsString(cur, norm) {
		cur = append(cur, norm)
	}
	sort.Strings(cur)
	updated, err := e.client.SetSyncFolders(ctx, cur)
	if err != nil {
		return nil, err
	}
	_ = e.state.SetSyncFolders(ctx, updated)
	_ = e.state.SetMeta(ctx, "needs_full_rescan", "1")
	return updated, nil
}

// RemoveSyncFolder removes folder from the device's selective sync allowlist without deleting remote files.
func (e *Engine) RemoveSyncFolder(ctx context.Context, folder string) ([]string, error) {
	norm, _, err := drive.NormalizeAndValidatePath(folder)
	if err != nil {
		return nil, err
	}
	cur, err := e.client.GetSyncFolders(ctx)
	if err != nil {
		return nil, err
	}
	next := make([]string, 0, len(cur))
	for _, f := range cur {
		if f != norm {
			next = append(next, f)
		}
	}
	updated, err := e.client.SetSyncFolders(ctx, next)
	if err != nil {
		return nil, err
	}
	_ = e.state.SetSyncFolders(ctx, updated)
	// Stop tracking unselected entries locally so they are never treated as deletions.
	_ = e.state.DeleteEntriesUnderPrefix(ctx, norm)
	return updated, nil
}

// ReadFile opens a streaming reader for remotePath at rev (0 = latest), for use by onno mount.
func (e *Engine) ReadFile(ctx context.Context, remotePath string, rev int) (io.ReadCloser, *drive.EntryMeta, error) {
	meta, err := e.client.GetMeta(ctx, remotePath, "")
	if err != nil {
		return nil, nil, err
	}
	stream, _, err := e.client.DownloadStream(ctx, remotePath, meta.EntryID, rev)
	if err != nil {
		return nil, nil, err
	}
	return stream, meta, nil
}

// QueueWrite uploads localPath to remotePath using the engine's client mode (used by onno mount writeback).
func (e *Engine) QueueWrite(ctx context.Context, localPath, remotePath string, expectedRev *int) (*drive.EntryMeta, error) {
	return e.client.UploadFile(ctx, localPath, remotePath, UploadOptions{
		ExpectedRevision: expectedRev,
		ClientMode:       e.cfg.ClientMode,
		OpenFile:         e.cfg.OpenFileForRead,
	})
}

// ListRemoteDir lists a remote directory on the hub (used by onno mount).
func (e *Engine) ListRemoteDir(ctx context.Context, remotePath string) ([]drive.EntryMeta, error) {
	return e.client.ListEntries(ctx, remotePath)
}

// ResolveMassDelete resolves a paused mass-delete alert.
// If approve is true, pending deletions are propagated to the hub.
// If approve is false (abort), deletions are cancelled and missing files are restored from the hub.
func (e *Engine) ResolveMassDelete(ctx context.Context, approve bool) error {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()

	alert, err := e.state.GetMassDeleteAlert(ctx)
	if err != nil {
		return err
	}
	if alert == nil {
		return nil
	}

	if approve {
		// Propagate deletes deepest-first.
		paths := append([]string(nil), alert.PendingPaths...)
		sort.Slice(paths, func(i, j int) bool { return len(paths[i]) > len(paths[j]) })
		for _, p := range paths {
			se, _ := e.state.GetEntry(ctx, p)
			req := drive.DeleteRequest{Path: p}
			if se != nil {
				req.EntryID = se.EntryID
				rev := se.Revision
				req.ExpectedRevision = &rev
			}
			if err := e.client.Delete(ctx, req); err != nil {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
					return fmt.Errorf("propagate approved delete %s: %w", p, err)
				}
			}
			_ = e.state.DeleteEntry(ctx, p)
		}
		if err := e.state.SetMassDeleteAlert(ctx, nil); err != nil {
			return err
		}
		e.setState(StateSynced, "")
		return nil
	}

	// Abort: clear alert, untrack missing entries so fullRemoteSyncLocked restores them, and pull from hub.
	if err := e.state.SetMassDeleteAlert(ctx, nil); err != nil {
		return err
	}
	for _, p := range alert.PendingPaths {
		_ = e.state.DeleteEntry(ctx, p)
	}
	if err := os.MkdirAll(e.cfg.SyncDir, 0o750); err != nil {
		return err
	}
	e.setState(StateSyncing, "")
	return e.fullRemoteSyncLocked(ctx)
}

// ForceFullRescan resets the remote change cursor and executes a full remote + local reconcile.
func (e *Engine) ForceFullRescan(ctx context.Context) error {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()

	e.setState(StateSyncing, "")
	if err := e.fullRemoteSyncLocked(ctx); err != nil {
		e.recordSyncError(err)
		return err
	}
	if err := e.scanAndPushLocalLocked(ctx); err != nil {
		e.recordSyncError(err)
		return err
	}
	e.markSynced()
	return nil
}

// SyncOnce executes a single deterministic remote-pull + local-push reconcile cycle.
func (e *Engine) SyncOnce(ctx context.Context) error {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()

	e.setState(StateSyncing, "")

	if err := e.pullRemoteLocked(ctx); err != nil {
		e.recordSyncError(err)
		return err
	}
	if err := e.scanAndPushLocalLocked(ctx); err != nil {
		e.recordSyncError(err)
		return err
	}
	e.markSynced()
	return nil
}

// RunSync runs the full desktop sync daemon loop until ctx is canceled:
// - Startup full reconcile
// - Real-time fsnotify watcher with 500ms stability debounce
// - Real-time SSE event stream (/api/v1/events) with automatic resync_required handling
// - 60s delta poll fallback (/api/v1/changes)
// - 10m full local rescan + locked-file retry scheduler
func (e *Engine) RunSync(ctx context.Context) error {
	if err := os.MkdirAll(e.cfg.SyncDir, 0o750); err != nil {
		return fmt.Errorf("syncengine: ensure sync dir: %w", err)
	}

	// Initial startup sync.
	if err := e.SyncOnce(ctx); err != nil {
		e.logger.Warn("initial sync failed; will retry", "err", err)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("syncengine: create fsnotify watcher: %w", err)
	}
	defer func() { _ = watcher.Close() }()

	if err := e.addWatchRecursive(watcher, e.cfg.SyncDir); err != nil {
		e.logger.Warn("watch root setup warning", "err", err)
	}

	triggerCh := make(chan struct{}, 1)
	rescanCh := make(chan struct{}, 1)
	notify := func(ch chan struct{}) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}

	// SSE listener goroutine.
	go e.runSSELoop(ctx, triggerCh, rescanCh)

	// fsnotify + 500ms stability debounce goroutine.
	go e.runWatchLoop(ctx, watcher, triggerCh)

	deltaTicker := time.NewTicker(e.cfg.DeltaPollInterval)
	defer deltaTicker.Stop()

	rescanTicker := time.NewTicker(e.cfg.FullRescanInterval)
	defer rescanTicker.Stop()

	retryTicker := time.NewTicker(e.cfg.RetryBaseDelay)
	defer retryTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-rescanCh:
			if err := e.ForceFullRescan(ctx); err != nil && !errors.Is(err, context.Canceled) {
				e.logger.Warn("forced full rescan failed", "err", err)
			}
			_ = e.addWatchRecursive(watcher, e.cfg.SyncDir)
		case <-triggerCh:
			if err := e.SyncOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
				e.logger.Warn("sync cycle failed", "err", err)
			}
			_ = e.addWatchRecursive(watcher, e.cfg.SyncDir)
		case <-deltaTicker.C:
			notify(triggerCh)
		case <-rescanTicker.C:
			notify(rescanCh)
		case <-retryTicker.C:
			if e.hasDueRetries(ctx) {
				notify(triggerCh)
			}
		}
	}
}

func (e *Engine) runSSELoop(ctx context.Context, triggerCh, rescanCh chan struct{}) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		inst, since, _ := e.state.GetCursor(ctx)
		err := e.client.StreamEvents(ctx, since, inst, func(ev SSEEvent) error {
			backoff = time.Second
			switch ev.Type {
			case "connected":
				if ev.InstanceID != "" && inst != "" && ev.InstanceID != inst {
					return ErrResyncRequired
				}
			case "change":
				select {
				case triggerCh <- struct{}{}:
				default:
				}
			}
			return nil
		})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrResyncRequired) {
			select {
			case rescanCh <- struct{}{}:
			default:
			}
		} else if err != nil {
			e.logger.Debug("SSE stream disconnected; falling back to delta poll and reconnecting", "err", err)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > 15*time.Second {
			backoff = 15 * time.Second
		}
	}
}

type stabilitySample struct {
	size        int64
	mtimeNS     int64
	exists      bool
	lastChanged time.Time
}

func (e *Engine) runWatchLoop(ctx context.Context, watcher *fsnotify.Watcher, triggerCh chan struct{}) {
	pending := make(map[string]stabilitySample)
	checkInterval := e.cfg.DebounceInterval / 2
	if checkInterval < 25*time.Millisecond {
		checkInterval = 25 * time.Millisecond
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	recordEvent := func(p string) {
		rel, err := filepath.Rel(e.cfg.SyncDir, p)
		if err != nil {
			return
		}
		slash := filepath.ToSlash(rel)
		if slash == InternalSyncMetaDir || strings.HasPrefix(slash, InternalSyncMetaDir+"/") {
			return
		}
		sample := samplePath(p, e.now())
		if info, err := os.Lstat(p); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			_ = e.addWatchRecursive(watcher, p)
		}
		pending[p] = sample
	}

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-watcher.Events:
			if !ok {
				return
			}
			recordEvent(ev.Name)
		case _, ok := <-watcher.Errors:
			if !ok {
				return
			}
		case <-ticker.C:
			if len(pending) == 0 {
				continue
			}
			now := e.now()
			ready := false
			for p, prev := range pending {
				cur := samplePath(p, now)
				if cur.exists != prev.exists || cur.size != prev.size || cur.mtimeNS != prev.mtimeNS {
					// Still actively changing: reset stability clock.
					pending[p] = cur
					continue
				}
				if now.Sub(prev.lastChanged) >= e.cfg.DebounceInterval {
					delete(pending, p)
					ready = true
				}
			}
			if ready {
				select {
				case triggerCh <- struct{}{}:
				default:
				}
			}
		}
	}
}

func samplePath(p string, now time.Time) stabilitySample {
	info, err := os.Lstat(p)
	if err != nil {
		return stabilitySample{exists: false, lastChanged: now}
	}
	return stabilitySample{
		exists:      true,
		size:        info.Size(),
		mtimeNS:     info.ModTime().UnixNano(),
		lastChanged: now,
	}
}

func (e *Engine) addWatchRecursive(watcher *fsnotify.Watcher, root string) error {
	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if p != root && d.Name() == InternalSyncMetaDir {
			return filepath.SkipDir
		}
		_ = watcher.Add(p)
		return nil
	})
}

func (e *Engine) hasDueRetries(ctx context.Context) bool {
	retries, err := e.state.ListRetries(ctx)
	if err != nil || len(retries) == 0 {
		return false
	}
	now := e.now().UTC()
	for _, r := range retries {
		if !now.Before(r.NextRetryAt) {
			return true
		}
	}
	return false
}

// --- Remote Pull Logic ---

func (e *Engine) refreshSyncFoldersLocked(ctx context.Context) ([]string, bool) {
	prev, _ := e.state.GetSyncFolders(ctx)
	folders, err := e.client.GetSyncFolders(ctx)
	if err != nil {
		return prev, false
	}
	_ = e.state.SetSyncFolders(ctx, folders)
	expanded := false
	if len(folders) == 0 && len(prev) > 0 {
		expanded = true
	} else {
		for _, f := range folders {
			if !pathAllowedByFolders(f, prev) {
				expanded = true
				break
			}
		}
	}
	return folders, expanded
}

func (e *Engine) pullRemoteLocked(ctx context.Context) error {
	allowFolders, expanded := e.refreshSyncFoldersLocked(ctx)
	needsRescan, _ := e.state.GetMeta(ctx, "needs_full_rescan")
	inst, since, err := e.state.GetCursor(ctx)
	if err != nil {
		return err
	}

	// First sync ever or selective sync allowlist expanded: perform full remote walk.
	if inst == "" || expanded || needsRescan == "1" {
		if err := e.fullRemoteSyncLocked(ctx); err != nil {
			return err
		}
		_ = e.state.DeleteMeta(ctx, "needs_full_rescan")
		return nil
	}

	for {
		res, err := e.client.GetChanges(ctx, since, inst, 100)
		if err != nil {
			if errors.Is(err, ErrResyncRequired) {
				e.logger.Info("hub requested full resync (instance_id rotated or cursor expired)")
				return e.fullRemoteSyncLocked(ctx)
			}
			return err
		}
		if res.InstanceID != "" && res.InstanceID != inst {
			e.logger.Info("hub instance_id changed; performing full resync", "old", inst, "new", res.InstanceID)
			return e.fullRemoteSyncLocked(ctx)
		}

		for _, ch := range res.Changes {
			if err := e.applyRemoteChangeLocked(ctx, ch, allowFolders); err != nil {
				return err
			}
			if ch.ChangeID > since {
				since = ch.ChangeID
			}
		}
		if res.LatestChangeID > since {
			since = res.LatestChangeID
		}
		if err := e.state.SetCursor(ctx, res.InstanceID, since); err != nil {
			return err
		}
		if !res.HasMore {
			break
		}
	}
	return nil
}

func (e *Engine) fullRemoteSyncLocked(ctx context.Context) error {
	allowFolders, _ := e.refreshSyncFoldersLocked(ctx)

	// Query changes with since=0 and empty instance_id to get current (instance_id, latest_change_id).
	changesRes, err := e.client.GetChanges(ctx, 0, "", 1)
	if err != nil {
		return err
	}
	curInst := changesRes.InstanceID
	latestChangeID := changesRes.LatestChangeID

	remoteEntries, err := e.client.WalkRemote(ctx, allowFolders)
	if err != nil {
		return err
	}

	// Sort directories before files so parent dirs exist first.
	sort.Slice(remoteEntries, func(i, j int) bool {
		if remoteEntries[i].IsDir != remoteEntries[j].IsDir {
			return remoteEntries[i].IsDir
		}
		return remoteEntries[i].PathNFC < remoteEntries[j].PathNFC
	})

	remoteByPath := make(map[string]drive.EntryMeta, len(remoteEntries))
	for _, rm := range remoteEntries {
		remoteByPath[rm.PathNFC] = rm
		if err := e.materializeRemoteEntryLocked(ctx, rm, allowFolders); err != nil {
			return err
		}
	}

	// Any previously tracked entry that no longer exists remotely (and is within allowFolders):
	// remove locally ONLY if not locally modified (Edit wins over Delete).
	tracked, err := e.state.ListEntries(ctx)
	if err != nil {
		return err
	}
	// Process deepest paths first so files are removed before parent dirs.
	sort.Slice(tracked, func(i, j int) bool { return len(tracked[i].PathNFC) > len(tracked[j].PathNFC) })
	for _, se := range tracked {
		if !pathAllowedByFolders(se.PathNFC, allowFolders) {
			// Unselected via selective sync: untrack without touching hub.
			_ = e.state.DeleteEntry(ctx, se.PathNFC)
			continue
		}
		if _, stillRemote := remoteByPath[se.PathNFC]; stillRemote {
			continue
		}
		if err := e.applyRemoteDeleteLocked(ctx, se); err != nil {
			return err
		}
	}

	return e.state.SetCursor(ctx, curInst, latestChangeID)
}

func (e *Engine) applyRemoteChangeLocked(ctx context.Context, ch store.ChangeEvent, allowFolders []string) error {
	if !pathAllowedByFolders(ch.PathNFC, allowFolders) {
		return nil
	}

	if ch.EventType == "deleted" || ch.EventType == "delete" {
		se, _ := e.state.GetEntryByID(ctx, ch.EntryID)
		if se == nil {
			se, _ = e.state.GetEntry(ctx, ch.PathNFC)
		}
		if se != nil {
			return e.applyRemoteDeleteLocked(ctx, *se)
		}
		return nil
	}

	meta, err := e.client.GetMeta(ctx, ch.PathNFC, ch.EntryID)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			if se, _ := e.state.GetEntryByID(ctx, ch.EntryID); se != nil {
				return e.applyRemoteDeleteLocked(ctx, *se)
			}
			return nil
		}
		return err
	}

	// Handle remote rename: if we tracked this entry_id at a different path, move/clean old path.
	if prev, _ := e.state.GetEntryByID(ctx, meta.EntryID); prev != nil && prev.PathNFC != meta.PathNFC {
		oldPath := prev.PathNFC
		oldLocal := e.localPath(oldPath)
		newLocal := e.localPath(meta.PathNFC)
		if !prev.IsDir {
			localSHA, _, hashErr := e.hashLocalFile(oldLocal)
			if hashErr != nil {
				if !os.IsNotExist(hashErr) {
					// Locked local file: retry later without dropping or corrupting state.
					e.recordRetryLocked(ctx, oldPath, hashErr)
					return nil
				}
				// Already gone locally; just untrack oldPath and materialize new path.
			} else if localSHA == prev.SHA256 {
				// Unmodified local file at old path: remove safely before materializing new path.
				if rmErr := os.Remove(oldLocal); rmErr != nil && !os.IsNotExist(rmErr) {
					e.recordRetryLocked(ctx, oldPath, rmErr)
					return nil
				}
			} else {
				// Rename vs. Edit: oldLocal has unsynced local edits!
				if _, destStatErr := os.Lstat(newLocal); os.IsNotExist(destStatErr) {
					if err := os.MkdirAll(filepath.Dir(newLocal), 0o750); err != nil {
						return err
					}
					if err := os.Rename(oldLocal, newLocal); err != nil {
						if isLikelyLockError(err) {
							e.recordRetryLocked(ctx, oldPath, err)
							return nil
						}
						return err
					}
					_ = e.state.DeleteEntry(ctx, oldPath)
					prev.PathNFC = meta.PathNFC
					prev.PathCI = strings.ToLower(meta.PathNFC)
					_ = e.state.UpsertEntry(ctx, *prev)
					return nil
				}
				// newLocal already exists locally! Never overwrite it with os.Rename.
				// Upload oldLocal's edit directly by EntryID so hub merges or creates a conflict copy,
				// then remove oldLocal and leave newLocal untouched for scanAndPushLocalLocked.
				rev := prev.Revision
				execBit := prev.Executable
				uploaded, upErr := e.client.UploadFile(ctx, oldLocal, meta.PathNFC, UploadOptions{
					EntryID:          prev.EntryID,
					ExpectedRevision: &rev,
					Executable:       &execBit,
					ClientMode:       e.cfg.ClientMode,
					OpenFile:         e.cfg.OpenFileForRead,
				})
				if upErr != nil {
					if isLikelyLockError(upErr) {
						e.recordRetryLocked(ctx, oldPath, upErr)
						return nil
					}
					return upErr
				}
				if uploaded.PathNFC != meta.PathNFC {
					// Conflict copy created on hub: download it to its own path so user sees it locally too.
					if err := e.downloadAndRecordLocked(ctx, *uploaded); err != nil {
						return err
					}
				}
				// Only remove oldLocal if it wasn't modified again mid-upload.
				if curSHA, _, err := e.hashLocalFile(oldLocal); err == nil && curSHA == localSHA {
					_ = os.Remove(oldLocal)
				}
				_ = e.state.DeleteEntry(ctx, oldPath)
				return nil
			}
		} else {
			_ = os.Remove(oldLocal)
		}
		_ = e.state.DeleteEntry(ctx, oldPath)
	}

	return e.materializeRemoteEntryLocked(ctx, *meta, allowFolders)
}

func (e *Engine) applyRemoteDeleteLocked(ctx context.Context, se SyncedEntry) error {
	lp := e.localPath(se.PathNFC)
	if se.IsDir {
		_ = os.Remove(lp)
		return e.state.DeleteEntry(ctx, se.PathNFC)
	}
	// Check if local file has unsynced edits: Delete vs. Edit -> Edit wins!
	localSHA, _, err := e.hashLocalFile(lp)
	if err != nil {
		if os.IsNotExist(err) {
			return e.state.DeleteEntry(ctx, se.PathNFC)
		}
		// Locked/unreadable local file: preserve state tracking and retry later.
		e.recordRetryLocked(ctx, se.PathNFC, err)
		return nil
	}
	if localSHA != se.SHA256 {
		// Preserve local edit; next local scan will resurrect it on hub.
		return nil
	}
	if err := os.Remove(lp); err != nil && !os.IsNotExist(err) {
		e.recordRetryLocked(ctx, se.PathNFC, err)
		return nil
	}
	return e.state.DeleteEntry(ctx, se.PathNFC)
}

func (e *Engine) materializeRemoteEntryLocked(ctx context.Context, meta drive.EntryMeta, allowFolders []string) error {
	if !pathAllowedByFolders(meta.PathNFC, allowFolders) {
		return nil
	}
	lp := e.localPath(meta.PathNFC)

	if meta.IsDir {
		if err := os.MkdirAll(lp, 0o750); err != nil {
			return fmt.Errorf("create local dir %s: %w", meta.PathNFC, err)
		}
		info, _ := os.Stat(lp)
		var mtime int64
		if info != nil {
			mtime = info.ModTime().UnixNano()
		}
		return e.state.UpsertEntry(ctx, SyncedEntry{
			PathNFC:     meta.PathNFC,
			EntryID:     meta.EntryID,
			PathCI:      strings.ToLower(meta.PathNFC),
			Revision:    meta.Revision,
			MtimeUnixNS: mtime,
			IsDir:       true,
			IsConflict:  meta.IsConflict,
		})
	}

	tracked, _ := e.state.GetEntry(ctx, meta.PathNFC)
	info, statErr := os.Lstat(lp)
	if os.IsNotExist(statErr) && tracked != nil && tracked.Revision >= meta.Revision && tracked.SHA256 == meta.SHA256 {
		// We already synced this exact revision (or uploaded it ourselves), and the local file was deleted.
		// Leave it missing so scanAndPushLocalLocked evaluates the local deletion (and mass-delete guard).
		return nil
	}
	if statErr == nil && !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		// Fast check: already at exact revision and matching size+mtime.
		if tracked != nil && tracked.Revision == meta.Revision && tracked.SHA256 == meta.SHA256 &&
			info.Size() == tracked.Size && info.ModTime().UnixNano() == tracked.MtimeUnixNS {
			if runtime.GOOS != "windows" && ((info.Mode()&0o111 != 0) != meta.Executable) {
				mode := os.FileMode(0o644)
				if meta.Executable {
					mode = 0o755
				}
				_ = os.Chmod(lp, mode)
				tracked.Executable = meta.Executable
				_ = e.state.UpsertEntry(ctx, *tracked)
			}
			return nil
		}

		localSHA, _, hashErr := e.hashLocalFile(lp)
		if hashErr != nil {
			// Locked local file: schedule retry, never discard.
			e.recordRetryLocked(ctx, meta.PathNFC, hashErr)
			return nil
		}
		if localSHA == meta.SHA256 {
			// Content already matches remote! Just update local metadata & state DB.
			if runtime.GOOS != "windows" {
				mode := os.FileMode(0o644)
				if meta.Executable {
					mode = 0o755
				}
				_ = os.Chmod(lp, mode)
			}
			info2, _ := os.Stat(lp)
			mtime := info.ModTime().UnixNano()
			if info2 != nil {
				mtime = info2.ModTime().UnixNano()
			}
			return e.state.UpsertEntry(ctx, SyncedEntry{
				PathNFC:     meta.PathNFC,
				EntryID:     meta.EntryID,
				PathCI:      strings.ToLower(meta.PathNFC),
				Revision:    meta.Revision,
				SHA256:      meta.SHA256,
				Size:        meta.Size,
				MtimeUnixNS: mtime,
				Executable:  meta.Executable,
				IsConflict:  meta.IsConflict,
			})
		}

		// Local file differs from remote!
		// If local file was also modified relative to tracked base (or untracked local creation),
		// DO NOT overwrite it — defer to scanAndPushLocalLocked so hub performs 3-way auto-merge or conflict copy!
		if tracked == nil || localSHA != tracked.SHA256 {
			return nil
		}
	}

	return e.downloadAndRecordLocked(ctx, meta)
}

func (e *Engine) downloadAndRecordLocked(ctx context.Context, meta drive.EntryMeta) error {
	lp := e.localPath(meta.PathNFC)
	gotSHA, written, err := e.client.DownloadToFile(ctx, meta.PathNFC, meta.EntryID, meta.Revision, e.stagingDir, lp, meta.SHA256, meta.Executable)
	if err != nil {
		// If target file is locked on disk, record backoff retry and never discard.
		if isLikelyLockError(err) {
			e.recordRetryLocked(ctx, meta.PathNFC, err)
			return nil
		}
		return err
	}
	info, _ := os.Stat(lp)
	var mtime int64
	if info != nil {
		mtime = info.ModTime().UnixNano()
	}
	_ = e.state.DeleteRetry(ctx, meta.PathNFC)
	return e.state.UpsertEntry(ctx, SyncedEntry{
		PathNFC:     meta.PathNFC,
		EntryID:     meta.EntryID,
		PathCI:      strings.ToLower(meta.PathNFC),
		Revision:    meta.Revision,
		SHA256:      gotSHA,
		Size:        written,
		MtimeUnixNS: mtime,
		Executable:  meta.Executable,
		IsConflict:  meta.IsConflict,
	})
}

// --- Local Scan & Push Logic ---

type localItem struct {
	fullPath   string
	pathNFC    string
	pathCI     string
	isDir      bool
	size       int64
	mtimeNS    int64
	executable bool
}

func (e *Engine) scanAndPushLocalLocked(ctx context.Context) error {
	allowFolders, _ := e.state.GetSyncFolders(ctx)
	trackedList, err := e.state.ListEntries(ctx)
	if err != nil {
		return err
	}
	trackedByPath := make(map[string]SyncedEntry, len(trackedList))
	for _, se := range trackedList {
		trackedByPath[se.PathNFC] = se
	}

	// Check if sync root is missing or unreadable (Mass-delete Trigger 3).
	rootMissing := false
	if st, err := os.Stat(e.cfg.SyncDir); err != nil || !st.IsDir() {
		rootMissing = true
	} else if _, err := os.ReadDir(e.cfg.SyncDir); err != nil {
		rootMissing = true
	}

	if rootMissing {
		allTrackedFiles := make([]string, 0, len(trackedList))
		for _, se := range trackedList {
			if !se.IsDir {
				allTrackedFiles = append(allTrackedFiles, se.PathNFC)
			}
		}
		dec := EvaluateMassDelete(true, trackedList, allTrackedFiles, allowFolders)
		if dec.Triggered {
			alert := &MassDeleteAlert{
				TriggeredAt:  e.now().UTC(),
				Reason:       dec.Reason,
				PendingPaths: dec.PendingPaths,
			}
			_ = e.state.SetMassDeleteAlert(ctx, alert)
			e.setState(StatePausedMassDelete, dec.Reason)
			e.logger.Warn("mass-delete guard triggered", "reason", dec.Reason)
		}
		return nil
	}

	matcher := LoadIgnoreMatcher(e.cfg.SyncDir, e.cfg.OptInOverrides)
	var ignored []IgnoredEntry
	localItems := make([]localItem, 0)
	localByPath := make(map[string]localItem)

	err = filepath.WalkDir(e.cfg.SyncDir, func(fullPath string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if fullPath == e.cfg.SyncDir {
			return nil
		}
		rel, err := filepath.Rel(e.cfg.SyncDir, fullPath)
		if err != nil {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if slash == InternalSyncMetaDir || strings.HasPrefix(slash, InternalSyncMetaDir+"/") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		// Always Lstat to detect symlinks without following them!
		linfo, err := os.Lstat(fullPath)
		if err != nil {
			return nil
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			p := "/" + strings.TrimPrefix(slash, "/")
			ignored = append(ignored, IgnoredEntry{
				Path:   p,
				Rule:   "symlink",
				Reason: "Symlinks are ignored and never followed outside the sync folder",
			})
			e.logger.Warn("ignoring symlink in sync folder", "path", p)
			return nil
		}

		isDir := linfo.IsDir()
		pathNFC, invalidReason, valid := ValidateLocalRelPath(rel)
		if !valid {
			ignored = append(ignored, IgnoredEntry{
				Path:   pathNFC,
				Rule:   "invalid-name",
				Reason: invalidReason,
			})
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}

		if isIgnored, rule, reason := matcher.Match(pathNFC, isDir); isIgnored {
			ignored = append(ignored, IgnoredEntry{
				Path:   pathNFC,
				Rule:   rule,
				Reason: reason,
			})
			// Only descend into an ignored dir if an explicit opt-in override targets a child inside it.
			if isDir && !e.hasOptInDescendant(pathNFC) {
				return filepath.SkipDir
			}
			return nil
		}

		// Selective sync filter: skip unselected folders (and never create placeholders).
		if len(allowFolders) > 0 && !pathAllowedByFolders(pathNFC, allowFolders) {
			if isDir && isAncestorOfAnyFolder(pathNFC, allowFolders) {
				return nil
			}
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}

		item := localItem{
			fullPath:   fullPath,
			pathNFC:    pathNFC,
			pathCI:     strings.ToLower(pathNFC),
			isDir:      isDir,
			size:       linfo.Size(),
			mtimeNS:    linfo.ModTime().UnixNano(),
			executable: runtime.GOOS != "windows" && (linfo.Mode()&0o111 != 0),
		}
		localItems = append(localItems, item)
		localByPath[pathNFC] = item
		return nil
	})
	if err != nil {
		return err
	}

	// Persist ignored list snapshot locally and report to hub (best-effort) for Web UI Ignored view.
	sort.Slice(ignored, func(i, j int) bool { return ignored[i].Path < ignored[j].Path })
	e.setIgnored(ignored)
	_ = e.state.SetIgnored(ctx, ignored, e.now())
	_ = e.client.ReportIgnored(ctx, e.cfg.ClientMode, ignored)

	// Detect Linux case-collision duplicates (two local files with same pathCI, different pathNFC).
	canonicalByCI, collisionSet := detectCaseCollisions(localItems, trackedByPath)
	_ = canonicalByCI

	// Detect local deletions: tracked entries inside allowFolders that no longer exist locally and aren't ignored.
	ignoredSet := make(map[string]struct{}, len(ignored))
	for _, ig := range ignored {
		ignoredSet[ig.Path] = struct{}{}
	}
	var deletedFiles []string
	var deletedDirs []string
	for _, se := range trackedList {
		if len(allowFolders) > 0 && !pathAllowedByFolders(se.PathNFC, allowFolders) {
			continue
		}
		if _, isIg := ignoredSet[se.PathNFC]; isIg {
			continue
		}
		if _, exists := localByPath[se.PathNFC]; !exists {
			if se.IsDir {
				deletedDirs = append(deletedDirs, se.PathNFC)
			} else {
				deletedFiles = append(deletedFiles, se.PathNFC)
			}
		}
	}

	// Evaluate Mass-Delete Guard before propagating any deletions.
	existingAlert, _ := e.state.GetMassDeleteAlert(ctx)
	if existingAlert != nil {
		e.setState(StatePausedMassDelete, existingAlert.Reason)
	} else if len(deletedFiles) > 0 {
		dec := EvaluateMassDelete(false, trackedList, deletedFiles, allowFolders)
		if dec.Triggered {
			alert := &MassDeleteAlert{
				TriggeredAt:  e.now().UTC(),
				Reason:       dec.Reason,
				PendingPaths: dec.PendingPaths,
			}
			_ = e.state.SetMassDeleteAlert(ctx, alert)
			e.setState(StatePausedMassDelete, dec.Reason)
			e.logger.Warn("mass-delete guard paused deletion propagation", "reason", dec.Reason, "count", len(dec.PendingPaths))
		} else {
			// Safe to propagate deletions.
			for _, p := range deletedFiles {
				se := trackedByPath[p]
				rev := se.Revision
				err := e.client.Delete(ctx, drive.DeleteRequest{
					EntryID:          se.EntryID,
					Path:             p,
					ExpectedRevision: &rev,
				})
				if err != nil {
					var apiErr *APIError
					if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
						_ = e.state.DeleteEntry(ctx, p)
						continue
					}
					if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
						// Delete vs. Edit on hub: hub has newer revision; pull it instead!
						if meta, merr := e.client.GetMeta(ctx, p, se.EntryID); merr == nil {
							_ = e.downloadAndRecordLocked(ctx, *meta)
						}
						continue
					}
					return err
				}
				_ = e.state.DeleteEntry(ctx, p)
			}
			// Propagate empty deleted directories deepest-first without wiping concurrent remote children.
			if err := e.propagateDeletedDirsLocked(ctx, deletedDirs, trackedByPath); err != nil {
				return err
			}
		}
	} else if len(deletedDirs) > 0 {
		if err := e.propagateDeletedDirsLocked(ctx, deletedDirs, trackedByPath); err != nil {
			return err
		}
	}

	// Push new/modified local directories and files (dirs first).
	sort.Slice(localItems, func(i, j int) bool {
		if localItems[i].isDir != localItems[j].isDir {
			return localItems[i].isDir
		}
		return localItems[i].pathNFC < localItems[j].pathNFC
	})

	for _, item := range localItems {
		if item.isDir {
			if _, ok := trackedByPath[item.pathNFC]; ok {
				continue
			}
			meta, err := e.client.CreateFolder(ctx, item.pathNFC)
			if err != nil {
				return fmt.Errorf("create remote folder %s: %w", item.pathNFC, err)
			}
			_ = e.state.UpsertEntry(ctx, SyncedEntry{
				PathNFC:     meta.PathNFC,
				EntryID:     meta.EntryID,
				PathCI:      strings.ToLower(meta.PathNFC),
				Revision:    meta.Revision,
				MtimeUnixNS: item.mtimeNS,
				IsDir:       true,
			})
			continue
		}

		// Skip if retry backoff is not yet due.
		if retry, _ := e.state.GetRetry(ctx, item.pathNFC); retry != nil && e.now().UTC().Before(retry.NextRetryAt) {
			continue
		}

		tracked, isTracked := trackedByPath[item.pathNFC]
		isCollision := collisionSet[item.pathNFC]

		// Fast path: unchanged size, mtime, and executable bit.
		if isTracked && !isCollision && item.size == tracked.Size && item.mtimeNS == tracked.MtimeUnixNS {
			if runtime.GOOS == "windows" || item.executable == tracked.Executable {
				continue
			}
		}

		localSHA, _, err := e.hashLocalFile(item.fullPath)
		if err != nil {
			// Locked/open file: exponential backoff retry, never discard!
			e.recordRetryLocked(ctx, item.pathNFC, err)
			continue
		}

		// Content unchanged: check if only +x bit changed on Unix.
		if isTracked && !isCollision && localSHA == tracked.SHA256 {
			if runtime.GOOS != "windows" && item.executable != tracked.Executable {
				execFlag := item.executable
				rev := tracked.Revision
				meta, err := e.client.PatchMeta(ctx, drive.PatchMetaRequest{
					EntryID:          tracked.EntryID,
					Path:             item.pathNFC,
					ExpectedRevision: &rev,
					Executable:       &execFlag,
				})
				if err != nil {
					return err
				}
				tracked.Revision = meta.Revision
				tracked.Executable = meta.Executable
			}
			tracked.MtimeUnixNS = item.mtimeNS
			_ = e.state.UpsertEntry(ctx, tracked)
			_ = e.state.DeleteRetry(ctx, item.pathNFC)
			continue
		}

		// Determine executable bit to preserve across OSes (on Windows, preserve tracked metadata).
		execBit := item.executable
		if runtime.GOOS == "windows" && isTracked {
			execBit = tracked.Executable
		}

		uploadOpts := UploadOptions{
			Executable: &execBit,
			ClientMode: e.cfg.ClientMode,
			OpenFile:   e.cfg.OpenFileForRead,
		}
		if isCollision {
			uploadOpts.ForceConflictCopy = true
		} else if isTracked {
			uploadOpts.EntryID = tracked.EntryID
			rev := tracked.Revision
			uploadOpts.ExpectedRevision = &rev
		} else {
			// Untracked local file: if remote already has a file at this path, passing ExpectedRevision=0
			// in sync mode causes hub to create a conflict copy rather than silently overwriting!
			zero := 0
			uploadOpts.ExpectedRevision = &zero
		}

		meta, err := e.client.UploadFile(ctx, item.fullPath, item.pathNFC, uploadOpts)
		if err != nil {
			if isLikelyLockError(err) {
				e.recordRetryLocked(ctx, item.pathNFC, err)
				continue
			}
			return fmt.Errorf("upload %s: %w", item.pathNFC, err)
		}

		_ = e.state.DeleteRetry(ctx, item.pathNFC)

		if meta.PathNFC != item.pathNFC {
			// Hub created a conflict copy!
			// Download the conflict copy to its new path AND download the canonical hub head to item.pathNFC
			// ONLY if item.fullPath was not edited again while upload was in flight.
			if err := e.downloadAndRecordLocked(ctx, *meta); err != nil {
				return err
			}
			curSHA, _, curErr := e.hashLocalFile(item.fullPath)
			stillMatchesUploaded := curErr == nil && curSHA == localSHA
			if isCollision {
				if stillMatchesUploaded {
					// Remove the local case-colliding duplicate now that it's safely uploaded as a conflict copy.
					_ = os.Remove(item.fullPath)
				}
			} else if stillMatchesUploaded {
				if headMeta, herr := e.client.GetMeta(ctx, item.pathNFC, ""); herr == nil {
					if err := e.downloadAndRecordLocked(ctx, *headMeta); err != nil {
						return err
					}
				}
			}
			continue
		}

		if meta.SHA256 != localSHA {
			// Hub performed a 3-way auto-merge! Download the merged result atomically
			// ONLY if item.fullPath was not edited again while upload was in flight.
			if curSHA, _, curErr := e.hashLocalFile(item.fullPath); curErr == nil && curSHA == localSHA {
				if err := e.downloadAndRecordLocked(ctx, *meta); err != nil {
					return err
				}
			}
			continue
		}

		// Normal upload succeeded: record in state DB.
		_ = e.state.UpsertEntry(ctx, SyncedEntry{
			PathNFC:     meta.PathNFC,
			EntryID:     meta.EntryID,
			PathCI:      strings.ToLower(meta.PathNFC),
			Revision:    meta.Revision,
			SHA256:      meta.SHA256,
			Size:        meta.Size,
			MtimeUnixNS: item.mtimeNS,
			Executable:  meta.Executable,
			IsConflict:  meta.IsConflict,
		})
	}

	return nil
}

// propagateDeletedDirsLocked deletes locally-removed directories deepest-first using the hub's
// atomic transactional if_empty check. If another device or agent concurrently created/edited a child
// inside the folder, the hub rejects the delete with 409 Conflict inside a single SQLite write
// transaction, keeping the folder alive and scheduling a full rescan so no child is ever wiped.
func (e *Engine) propagateDeletedDirsLocked(ctx context.Context, deletedDirs []string, trackedByPath map[string]SyncedEntry) error {
	sort.Slice(deletedDirs, func(i, j int) bool { return len(deletedDirs[i]) > len(deletedDirs[j]) })
	for _, p := range deletedDirs {
		se := trackedByPath[p]
		err := e.client.Delete(ctx, drive.DeleteRequest{
			EntryID: se.EntryID,
			Path:    p,
			IfEmpty: true,
		})
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
				// Hub atomically rejected delete because directory is not empty:
				// keep folder alive and pull concurrent remote children on next rescan.
				_ = e.state.SetMeta(ctx, "needs_full_rescan", "1")
				continue
			}
			if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
				return err
			}
		}
		_ = e.state.DeleteEntry(ctx, p)
	}
	return nil
}

// detectCaseCollisions identifies local files that share the same case-insensitive path (Linux case collision).
// Returns (canonicalByCI, collisionPathsSet).
func detectCaseCollisions(items []localItem, trackedByPath map[string]SyncedEntry) (map[string]string, map[string]bool) {
	byCI := make(map[string][]localItem)
	for _, it := range items {
		if it.isDir {
			continue
		}
		byCI[it.pathCI] = append(byCI[it.pathCI], it)
	}
	canonical := make(map[string]string, len(byCI))
	collisions := make(map[string]bool)
	for ci, group := range byCI {
		if len(group) == 1 {
			canonical[ci] = group[0].pathNFC
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			_, iTracked := trackedByPath[group[i].pathNFC]
			_, jTracked := trackedByPath[group[j].pathNFC]
			if iTracked != jTracked {
				return iTracked
			}
			return group[i].pathNFC < group[j].pathNFC
		})
		canonical[ci] = group[0].pathNFC
		for _, dup := range group[1:] {
			collisions[dup.pathNFC] = true
		}
	}
	return canonical, collisions
}

func (e *Engine) hasOptInDescendant(dirPathNFC string) bool {
	prefix := dirPathNFC + "/"
	for _, ov := range e.cfg.OptInOverrides {
		ov = strings.TrimSpace(ov)
		if !strings.HasPrefix(ov, "/") {
			ov = "/" + ov
		}
		if strings.HasPrefix(ov, prefix) {
			return true
		}
	}
	return false
}

func (e *Engine) recordRetryLocked(ctx context.Context, pathNFC string, err error) {
	now := e.now().UTC()
	prev, _ := e.state.GetRetry(ctx, pathNFC)

	attempts := 1
	firstFailed := now
	if prev != nil {
		attempts = prev.Attempts + 1
		firstFailed = prev.FirstFailedAt
	}

	// Exponential backoff: 2s, 4s, 8s, 16s, 32s, capped at 60s.
	delay := e.cfg.RetryBaseDelay
	for i := 1; i < attempts && delay < e.cfg.RetryMaxDelay; i++ {
		delay *= 2
		if delay > e.cfg.RetryMaxDelay {
			delay = e.cfg.RetryMaxDelay
		}
	}

	warned := now.Sub(firstFailed) >= e.cfg.RetryWarnAfter
	if warned && (prev == nil || !prev.Warned) {
		e.logger.Warn("local file locked/unreadable for >= 5 minutes; still retrying and never discarding",
			"path", pathNFC, "attempts", attempts, "err", err)
	}

	_ = e.state.UpsertRetry(ctx, PendingRetry{
		PathNFC:       pathNFC,
		Reason:        err.Error(),
		Attempts:      attempts,
		FirstFailedAt: firstFailed,
		NextRetryAt:   now.Add(delay),
		Warned:        warned,
	})
}

func (e *Engine) hashLocalFile(fullPath string) (string, int64, error) {
	openFn := e.cfg.OpenFileForRead
	if openFn == nil {
		openFn = os.Open
	}
	f, err := openFn(fullPath)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func (e *Engine) localPath(pathNFC string) string {
	rel := strings.TrimPrefix(pathNFC, "/")
	return filepath.Join(e.cfg.SyncDir, filepath.FromSlash(rel))
}

func (e *Engine) setState(st EngineState, lastErr string) {
	e.statusMu.Lock()
	defer e.statusMu.Unlock()
	e.curState = st
	e.lastError = lastErr
}

func (e *Engine) markSynced() {
	now := e.now().UTC()
	e.statusMu.Lock()
	defer e.statusMu.Unlock()
	if e.curState != StatePausedMassDelete {
		e.curState = StateSynced
		e.lastError = ""
	}
	e.lastSyncAt = &now
}

func (e *Engine) recordSyncError(err error) {
	e.statusMu.Lock()
	defer e.statusMu.Unlock()
	if errors.Is(err, context.Canceled) {
		return
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		e.curState = StateError
	} else {
		e.curState = StateOffline
	}
	e.lastError = err.Error()
}

func (e *Engine) setIgnored(items []IgnoredEntry) {
	e.statusMu.Lock()
	defer e.statusMu.Unlock()
	e.ignoredList = items
}

func isLikelyLockError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "used by another process") ||
		strings.Contains(msg, "sharing violation") ||
		strings.Contains(msg, "lock violation") ||
		strings.Contains(msg, "text file busy") ||
		strings.Contains(msg, "resource temporarily unavailable") ||
		strings.Contains(msg, "locked")
}
