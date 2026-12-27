package drive

import (
	"bytes"
	"context"
	"io"
	"sync"
	"unicode/utf8"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/store"
)

// MaxIndexContentBytes is the 10 MiB limit for async FTS5 file content indexing (spec/02 §6).
const MaxIndexContentBytes = 10 * 1024 * 1024

type indexJob struct {
	entryID    string
	revisionID string
	sizeBytes  int64
}

// SearchIndexer asynchronously indexes valid UTF-8, NUL-free text files <= 10 MiB into FTS5.
// Filenames are always indexed synchronously inside Store write transactions.
type SearchIndexer struct {
	store *store.Store
	blobs blobs.BlobStore

	jobs      chan indexJob
	stopCh    chan struct{}
	wg        sync.WaitGroup
	inflight  sync.WaitGroup
	closeOnce sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
}

// NewSearchIndexer creates and starts a background SearchIndexer worker.
func NewSearchIndexer(st *store.Store, bs blobs.BlobStore) *SearchIndexer {
	ctx, cancel := context.WithCancel(context.Background())
	idx := &SearchIndexer{
		store:  st,
		blobs:  bs,
		jobs:   make(chan indexJob, 1024),
		stopCh: make(chan struct{}),
		ctx:    ctx,
		cancel: cancel,
	}
	idx.wg.Add(1)
	go idx.loop()
	return idx
}

// Enqueue schedules async content indexing for a committed file revision.
// Files > 10 MiB are skipped immediately (their filename remains indexed).
func (idx *SearchIndexer) Enqueue(entryID, revisionID string, sizeBytes int64) {
	if idx == nil || entryID == "" || revisionID == "" {
		return
	}
	if sizeBytes <= 0 || sizeBytes > MaxIndexContentBytes {
		return
	}
	idx.inflight.Add(1)
	select {
	case idx.jobs <- indexJob{entryID: entryID, revisionID: revisionID, sizeBytes: sizeBytes}:
	default:
		// Queue saturated: drop async content job without blocking writes.
		idx.inflight.Done()
	}
}

// WaitIdle blocks until all currently enqueued indexing jobs have finished or ctx is done.
func (idx *SearchIndexer) WaitIdle(ctx context.Context) error {
	if idx == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		idx.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close stops the background worker cleanly.
// It signals stopCh first (rather than canceling idx.ctx mid-SQLite-query) so any
// single in-flight database query completes synchronously and returns its connection
// to database/sql before Store.Close() runs.
func (idx *SearchIndexer) Close() {
	if idx == nil {
		return
	}
	idx.closeOnce.Do(func() {
		close(idx.stopCh)
		idx.wg.Wait()
		idx.cancel()
	})
}

func (idx *SearchIndexer) loop() {
	defer idx.wg.Done()
	for {
		select {
		case <-idx.stopCh:
			return
		default:
		}
		select {
		case <-idx.stopCh:
			return
		case job := <-idx.jobs:
			idx.process(job)
			idx.inflight.Done()
		}
	}
}

func (idx *SearchIndexer) process(job indexJob) {
	ctx := idx.ctx
	chunks, err := idx.store.GetRevisionChunks(ctx, job.revisionID)
	if err != nil {
		return
	}

	var buf bytes.Buffer
	buf.Grow(int(job.sizeBytes))
	for _, c := range chunks {
		rc, _, err := idx.blobs.GetChunk(ctx, c.ChunkHash)
		if err != nil {
			return
		}
		_, copyErr := io.Copy(&buf, io.LimitReader(rc, MaxIndexContentBytes+1-int64(buf.Len())))
		_ = rc.Close()
		if copyErr != nil {
			return
		}
		if int64(buf.Len()) > MaxIndexContentBytes {
			return
		}
	}

	data := buf.Bytes()
	// Skip binary / NUL-containing / invalid UTF-8 files (filename remains indexed).
	if bytes.IndexByte(data, 0x00) >= 0 || !utf8.Valid(data) {
		return
	}

	_ = idx.store.UpsertFTSContent(ctx, job.entryID, string(data))
}
