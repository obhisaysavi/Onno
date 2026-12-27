package mountfs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	wbOpWrite  = "write"
	wbOpDelete = "delete"
	wbOpRename = "rename"
)

// WritebackItem represents a single durably queued offline mutation awaiting flush to the hub.
type WritebackItem struct {
	ID           string    `json:"id"`
	Op           string    `json:"op"`
	Path         string    `json:"path"`
	NewPath      string    `json:"new_path,omitempty"`
	EntryID      string    `json:"entry_id,omitempty"`
	BaseRevision *int      `json:"base_revision,omitempty"`
	PayloadFile  string    `json:"payload_file,omitempty"`
	SizeBytes    int64     `json:"size_bytes,omitempty"`
	SHA256       string    `json:"sha256,omitempty"`
	QueuedAt     time.Time `json:"queued_at"`
}

// writebackQueue persists pending offline writes/deletes/renames in writeback_queue.json
// with staged payload files inside <stateDir>/writeback/.
type writebackQueue struct {
	mu        sync.Mutex
	stateDir  string
	stagedDir string
	queuePath string
	items     []WritebackItem
	inFlight  map[string]bool
}

func newWritebackQueue(stateDir string) (*writebackQueue, error) {
	stagedDir := filepath.Join(stateDir, "writeback")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		return nil, fmt.Errorf("mountfs: create writeback dir: %w", err)
	}
	q := &writebackQueue{
		stateDir:  stateDir,
		stagedDir: stagedDir,
		queuePath: filepath.Join(stateDir, "writeback_queue.json"),
		inFlight:  make(map[string]bool),
	}
	if err := q.load(); err != nil {
		return nil, err
	}
	return q, nil
}

func (q *writebackQueue) load() error {
	raw, err := os.ReadFile(q.queuePath) //nolint:gosec // queuePath is inside configured mount state directory.
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("mountfs: read writeback queue: %w", err)
	}
	var items []WritebackItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("mountfs: parse writeback queue: %w", err)
	}
	q.items = items
	return nil
}

func (q *writebackQueue) saveLocked() error {
	raw, err := json.MarshalIndent(q.items, "", "  ")
	if err != nil {
		return fmt.Errorf("mountfs: marshal writeback queue: %w", err)
	}
	return writeFileAtomic(q.queuePath, raw)
}

func (q *writebackQueue) stagedPath(fileName string) string {
	return filepath.Join(q.stagedDir, filepath.Base(fileName))
}

// EnqueueWrite adds or coalesces a staged offline write for pathNFC.
// When coalescing an earlier offline write to the same path, it preserves the original BaseRevision
// and EntryID so the hub can still perform an accurate 3-way merge on reconnect.
func (q *writebackQueue) EnqueueWrite(pathNFC, entryID string, baseRev *int, stagedFile string, sizeBytes int64, sha string) (WritebackItem, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	baseName := filepath.Base(stagedFile)
	// Coalesce with an existing pending write for the same path ONLY if it is not currently in-flight.
	for i := len(q.items) - 1; i >= 0; i-- {
		it := q.items[i]
		if it.Path == pathNFC && it.Op == wbOpWrite {
			if q.inFlight[it.ID] {
				break
			}
			oldPayload := it.PayloadFile
			if it.BaseRevision != nil {
				baseRev = it.BaseRevision
			}
			if it.EntryID != "" {
				entryID = it.EntryID
			}
			updated := WritebackItem{
				ID:           it.ID,
				Op:           wbOpWrite,
				Path:         pathNFC,
				EntryID:      entryID,
				BaseRevision: copyIntPtr(baseRev),
				PayloadFile:  baseName,
				SizeBytes:    sizeBytes,
				SHA256:       sha,
				QueuedAt:     time.Now().UTC(),
			}
			q.items[i] = updated
			if err := q.saveLocked(); err != nil {
				return WritebackItem{}, err
			}
			if oldPayload != "" && oldPayload != baseName {
				_ = os.Remove(q.stagedPath(oldPayload))
			}
			return updated, nil
		}
		if it.Path == pathNFC || it.NewPath == pathNFC {
			break
		}
	}

	item := WritebackItem{
		ID:           uuid.NewString(),
		Op:           wbOpWrite,
		Path:         pathNFC,
		EntryID:      entryID,
		BaseRevision: copyIntPtr(baseRev),
		PayloadFile:  baseName,
		SizeBytes:    sizeBytes,
		SHA256:       sha,
		QueuedAt:     time.Now().UTC(),
	}
	q.items = append(q.items, item)
	if err := q.saveLocked(); err != nil {
		return WritebackItem{}, err
	}
	return item, nil
}

// EnqueueDelete appends a pending offline delete.
func (q *writebackQueue) EnqueueDelete(pathNFC, entryID string, baseRev *int) (WritebackItem, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	item := WritebackItem{
		ID:           uuid.NewString(),
		Op:           wbOpDelete,
		Path:         pathNFC,
		EntryID:      entryID,
		BaseRevision: copyIntPtr(baseRev),
		QueuedAt:     time.Now().UTC(),
	}
	q.items = append(q.items, item)
	if err := q.saveLocked(); err != nil {
		return WritebackItem{}, err
	}
	return item, nil
}

// EnqueueRename appends a pending offline rename.
func (q *writebackQueue) EnqueueRename(oldPath, newPath, entryID string, baseRev *int) (WritebackItem, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	item := WritebackItem{
		ID:           uuid.NewString(),
		Op:           wbOpRename,
		Path:         oldPath,
		NewPath:      newPath,
		EntryID:      entryID,
		BaseRevision: copyIntPtr(baseRev),
		QueuedAt:     time.Now().UTC(),
	}
	q.items = append(q.items, item)
	if err := q.saveLocked(); err != nil {
		return WritebackItem{}, err
	}
	return item, nil
}

// LatestForPath returns the most recent pending writeback item affecting pathNFC, if any.
func (q *writebackQueue) LatestForPath(pathNFC string) (*WritebackItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := len(q.items) - 1; i >= 0; i-- {
		it := q.items[i]
		if it.Path == pathNFC || (it.Op == wbOpRename && it.NewPath == pathNFC) {
			cp := it
			cp.BaseRevision = copyIntPtr(it.BaseRevision)
			return &cp, true
		}
	}
	return nil, false
}

// Snapshot returns a copy of all pending items in FIFO order.
func (q *writebackQueue) Snapshot() []WritebackItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]WritebackItem, len(q.items))
	for i, it := range q.items {
		it.BaseRevision = copyIntPtr(it.BaseRevision)
		out[i] = it
	}
	return out
}

// PinnedPaths returns the set of paths currently referenced by pending writeback items.
func (q *writebackQueue) PinnedPaths() map[string]bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make(map[string]bool, len(q.items))
	for _, it := range q.items {
		if it.Path != "" {
			out[it.Path] = true
		}
		if it.NewPath != "" {
			out[it.NewPath] = true
		}
	}
	return out
}

// MarkInFlight marks item id as actively uploading so EnqueueWrite will not coalesce into it.
func (q *writebackQueue) MarkInFlight(id string) {
	q.mu.Lock()
	q.inFlight[id] = true
	q.mu.Unlock()
}

// ClearInFlight clears the in-flight marker for item id.
func (q *writebackQueue) ClearInFlight(id string) {
	q.mu.Lock()
	delete(q.inFlight, id)
	q.mu.Unlock()
}

// CompleteWrite removes a flushed write item only if its payloadFile still matches expectedPayload,
// preventing silent loss if a newer edit raced with the upload. It also advances BaseRevision/EntryID
// on any subsequent queued write for the same path when the hub committed cleanly at the canonical path.
func (q *writebackQueue) CompleteWrite(id, expectedPayload, pathNFC, committedEntryID string, committedRev int, updateFollowers bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	delete(q.inFlight, id)
	idx := -1
	for i, it := range q.items {
		if it.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}

	if q.items[idx].PayloadFile != expectedPayload {
		// Defensive: payload changed while in flight; keep newer edit queued with updated hub base.
		if updateFollowers {
			if committedEntryID != "" {
				q.items[idx].EntryID = committedEntryID
			}
			if committedRev > 0 {
				r := committedRev
				q.items[idx].BaseRevision = &r
			}
			return q.saveLocked()
		}
		return nil
	}

	q.items = append(q.items[:idx], q.items[idx+1:]...)

	// Advance EntryID/BaseRevision on the next queued write for the same path so it builds cleanly on this commit.
	if updateFollowers && committedRev > 0 {
		for i := idx; i < len(q.items); i++ {
			if q.items[i].Path == pathNFC && q.items[i].Op == wbOpWrite {
				if committedEntryID != "" {
					q.items[i].EntryID = committedEntryID
				}
				r := committedRev
				q.items[i].BaseRevision = &r
				break
			}
			if q.items[i].Path == pathNFC || q.items[i].NewPath == pathNFC {
				break
			}
		}
	}

	if err := q.saveLocked(); err != nil {
		return err
	}
	if expectedPayload != "" {
		_ = os.Remove(q.stagedPath(expectedPayload))
	}
	return nil
}

// RemoveByID removes a flushed item from the queue, deletes its staged payload, and persists.
func (q *writebackQueue) RemoveByID(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.inFlight, id)
	idx := -1
	var payloadFile string
	for i, it := range q.items {
		if it.ID == id {
			idx = i
			payloadFile = it.PayloadFile
			break
		}
	}
	if idx < 0 {
		return nil
	}
	q.items = append(q.items[:idx], q.items[idx+1:]...)
	if err := q.saveLocked(); err != nil {
		return err
	}
	if payloadFile != "" {
		_ = os.Remove(q.stagedPath(payloadFile))
	}
	return nil
}

// Len returns the number of pending writeback items.
func (q *writebackQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// Save persists the current queue state to disk.
func (q *writebackQueue) Save() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.saveLocked()
}

func copyIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
