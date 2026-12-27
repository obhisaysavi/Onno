package drive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/store"
)

const (
	uploadSessionTTL    = 24 * time.Hour
	emptyFileSHA256     = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	defaultListLimit    = 50
	maxListLimit        = 100
)

// Domain errors returned by DriveService.
var (
	ErrNotFound            = errors.New("not found")
	ErrConflict            = errors.New("conflict")
	ErrFileTooLarge        = errors.New("file exceeds maximum allowed size")
	ErrInsufficientStorage = blobs.ErrInsufficientStorage
	ErrUploadExpired       = errors.New("upload session expired")
	ErrChunkMismatch       = errors.New("chunk hash or size mismatch")
	ErrMissingChunks       = errors.New("upload session is missing required chunks")
	ErrInvalidRequest      = errors.New("invalid request")
	ErrForbidden           = auth.ErrForbidden
)

// ConflictError wraps a 409 Conflict with current revision details and optional unified diff summary.
type ConflictError struct {
	Reason          string
	CurrentRevision int
	CurrentSHA256   string
	Author          string
	UpdatedAt       *time.Time
	Diff            string
	DiffTruncated   bool
}

func (e *ConflictError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return "conflict"
}

// Unwrap allows errors.Is(err, drive.ErrConflict).
func (e *ConflictError) Unwrap() error { return ErrConflict }

// EntryMeta is the API/domain representation of a file or folder with its current revision metadata.
type EntryMeta struct {
	EntryID    string    `json:"entry_id"`
	PathNFC    string    `json:"path_nfc"`
	Name       string    `json:"name"`
	IsDir      bool      `json:"is_dir"`
	Revision   int       `json:"revision"`
	Size       int64     `json:"size"`
	SHA256     string    `json:"sha256,omitempty"`
	MimeType   string    `json:"mime_type,omitempty"`
	Executable bool      `json:"executable"`
	IsConflict bool      `json:"is_conflict"`
	AuthorType string    `json:"author_type,omitempty"`
	AuthorName string    `json:"author_name,omitempty"`
	DeviceName string    `json:"device_name,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ListEntriesResult is a paginated directory listing.
type ListEntriesResult struct {
	Path       string      `json:"path"`
	Entries    []EntryMeta `json:"entries"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// InitUploadRequest configures a new chunked resumable upload session.
type InitUploadRequest struct {
	EntryID           string   `json:"entry_id,omitempty"`
	Path              string   `json:"path"`
	TotalSize         int64    `json:"total_size"`
	Executable        *bool    `json:"executable,omitempty"`
	ExpectedRevision  *int     `json:"expected_revision,omitempty"`
	CreateOnly        bool     `json:"create_only,omitempty"`
	ForceConflictCopy bool     `json:"force_conflict_copy,omitempty"`
	ClientMode        string   `json:"client_mode,omitempty"`
	ChunkHashes       []string `json:"chunk_hashes,omitempty"`
	IdempotencyKey    string   `json:"idempotency_key,omitempty"`
}

// InitUploadResult is returned by InitUpload.
type InitUploadResult struct {
	UploadID      string    `json:"upload_id"`
	ChunkSize     int64     `json:"chunk_size"`
	MissingChunks []int     `json:"missing_chunks"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// PatchMetaRequest updates mutable file metadata (such as executable bit).
type PatchMetaRequest struct {
	EntryID          string `json:"entry_id,omitempty"`
	Path             string `json:"path,omitempty"`
	ExpectedRevision *int   `json:"expected_revision,omitempty"`
	Executable       *bool  `json:"executable,omitempty"`
}

// MoveRequest moves/renames a file or folder.
type MoveRequest struct {
	EntryID           string `json:"entry_id,omitempty"`
	SourcePath        string `json:"source_path,omitempty"`
	DestPath          string `json:"dest_path"`
	ExpectedRevision  *int   `json:"expected_revision,omitempty"`
	ForceConflictCopy bool   `json:"force_conflict_copy,omitempty"`
}

// DeleteRequest soft-deletes a file or folder to trash.
type DeleteRequest struct {
	EntryID           string `json:"entry_id,omitempty"`
	Path              string `json:"path,omitempty"`
	ExpectedRevision  *int   `json:"expected_revision,omitempty"`
	ForceConflictCopy bool   `json:"force_conflict_copy,omitempty"`
	IfEmpty           bool   `json:"if_empty,omitempty"`
}

// OpenedContent pairs a streaming reader with file metadata.
type OpenedContent struct {
	Meta   EntryMeta
	Stream *ContentStream
}

// Options configures DriveService.
type Options struct {
	Clock func() time.Time
}

// Service implements core file/folder CRUD, chunked resumable uploads, 3-way auto-merge,
// conflict resolution, FTS5 search, SSE events, GC, and backup/restore.
type Service struct {
	store   *store.Store
	blobs   blobs.BlobStore
	auth    *auth.Service
	now     func() time.Time
	events  *EventHub
	indexer *SearchIndexer
	gcMu    sync.RWMutex
}

// NewService creates a new DriveService.
func NewService(st *store.Store, bs blobs.BlobStore, authSvc *auth.Service, opts Options) *Service {
	nowFn := opts.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		store:   st,
		blobs:   bs,
		auth:    authSvc,
		now:     nowFn,
		events:  NewEventHub(authSvc, nowFn),
		indexer: NewSearchIndexer(st, bs),
	}
}

// Events returns the real-time SSE EventHub.
func (s *Service) Events() *EventHub { return s.events }

// Indexer returns the async FTS5 content indexer.
func (s *Service) Indexer() *SearchIndexer { return s.indexer }

// Close cleanly stops background workers (such as the async FTS5 content indexer).
func (s *Service) Close() {
	if s.indexer != nil {
		s.indexer.Close()
	}
}

func toEntryMeta(ewr *store.EntryWithRevision) EntryMeta {
	m := EntryMeta{
		EntryID:    ewr.Entry.ID,
		PathNFC:    ewr.Entry.PathNFC,
		Name:       BaseName(ewr.Entry.PathNFC),
		IsDir:      ewr.Entry.IsDir,
		Executable: ewr.Entry.Executable,
		IsConflict: ewr.Entry.IsConflict,
		CreatedAt:  ewr.Entry.CreatedAt,
		UpdatedAt:  ewr.Entry.UpdatedAt,
	}
	if ewr.Revision != nil {
		m.Revision = ewr.Revision.RevNum
		m.Size = ewr.Revision.SizeBytes
		m.SHA256 = ewr.Revision.SHA256
		m.MimeType = ewr.Revision.MimeType
		m.AuthorType = ewr.Revision.AuthorType
		m.AuthorName = ewr.Revision.AuthorName
		m.DeviceName = ewr.Revision.DeviceName
	}
	return m
}

func translateStoreErr(err error) error {
	if err == nil {
		return nil
	}
	var revConflict *store.RevisionConflictError
	if errors.As(err, &revConflict) {
		ce := &ConflictError{Reason: revConflict.Reason}
		if revConflict.CurrentEntry != nil {
			t := revConflict.CurrentEntry.UpdatedAt
			ce.UpdatedAt = &t
		}
		if revConflict.CurrentRevision != nil {
			ce.CurrentRevision = revConflict.CurrentRevision.RevNum
			ce.CurrentSHA256 = revConflict.CurrentRevision.SHA256
			ce.Author = revConflict.CurrentRevision.AuthorName
			t := revConflict.CurrentRevision.CreatedAt
			ce.UpdatedAt = &t
		}
		return ce
	}
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if errors.Is(err, store.ErrConflict) {
		return ErrConflict
	}
	return err
}

func expectedChunkCount(totalSize int64) int {
	if totalSize <= 0 {
		return 0
	}
	return int((totalSize + blobs.MaxChunkSize - 1) / blobs.MaxChunkSize)
}

func expectedChunkSizeForIndex(totalSize int64, idx int) int64 {
	count := expectedChunkCount(totalSize)
	if idx < 0 || idx >= count {
		return 0
	}
	if idx < count-1 {
		return blobs.MaxChunkSize
	}
	rem := totalSize % blobs.MaxChunkSize
	if rem == 0 {
		return blobs.MaxChunkSize
	}
	return rem
}

func actorInfo(p *auth.Principal) (actorType, actorName, deviceName string) {
	if p == nil {
		return store.ActorTypePerson, "unknown", ""
	}
	if p.Token != nil {
		return p.Token.ActorType, p.Token.ActorName, p.Token.DeviceName
	}
	return store.ActorTypePerson, p.User.Username, ""
}

// canSkipChunk enforces access-controlled deduplication (spec/02 §4, spec/05 §5):
// A caller may skip uploading an existing chunk ONLY if the chunk exists AND the caller
// currently holds read permission on at least one non-deleted live file revision containing it.
func (s *Service) canSkipChunk(ctx context.Context, p *auth.Principal, chunkHash string) bool {
	existsDB, err := s.store.ChunkExists(ctx, chunkHash)
	if err != nil || !existsDB {
		return false
	}
	existsBlob, err := s.blobs.HasChunk(ctx, chunkHash)
	if err != nil || !existsBlob {
		return false
	}
	livePaths, err := s.store.LivePathsReferencingChunk(ctx, chunkHash)
	if err != nil || len(livePaths) == 0 {
		return false
	}
	for _, lp := range livePaths {
		if s.auth.CanAccessPath(ctx, p, lp, store.ModeRead) {
			return true
		}
	}
	return false
}

// InitUpload creates a resumable 24-hour upload session, failing early on invalid path,
// unauthorized client_mode, create_only collision, max file size cap, or low disk space.
func (s *Service) InitUpload(ctx context.Context, p *auth.Principal, req InitUploadRequest, ip string) (*InitUploadResult, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	pathNFC, pathCI, err := NormalizeAndValidatePath(req.Path)
	if err != nil {
		return nil, err
	}
	if pathNFC == "/" {
		return nil, fmt.Errorf("%w: cannot upload to root directory", ErrInvalidPath)
	}
	if err := s.auth.AuthorizePath(ctx, p, pathNFC, store.ModeWrite, ip); err != nil {
		return nil, err
	}

	mode := strings.ToLower(strings.TrimSpace(req.ClientMode))
	if mode == "" {
		mode = store.ClientModeAPI
	}
	switch mode {
	case store.ClientModeAPI:
		// Allowed for web sessions and all token types.
	case store.ClientModeSync, store.ClientModeMount:
		// Hub restricts sync/mount client_mode strictly to device tokens.
		if p.Token == nil || p.Token.TokenType != store.TokenTypeDevice {
			return nil, fmt.Errorf("%w: client_mode %q requires a device token", ErrForbidden, mode)
		}
	default:
		return nil, fmt.Errorf("%w: invalid client_mode %q", ErrInvalidRequest, req.ClientMode)
	}

	if req.TotalSize < 0 {
		return nil, fmt.Errorf("%w: total_size must be >= 0", ErrInvalidRequest)
	}

	// Enforce admin max file size cap if configured.
	if meta, err := s.store.GetHubMeta(ctx); err == nil {
		if meta.Settings.MaxFileSizeBytes > 0 && req.TotalSize > meta.Settings.MaxFileSizeBytes {
			return nil, fmt.Errorf("%w: %d > %d", ErrFileTooLarge, req.TotalSize, meta.Settings.MaxFileSizeBytes)
		}
	}

	// Enforce disk safety reserve guard early (507 Insufficient Storage).
	if err := s.blobs.CheckSpace(ctx, req.TotalSize); err != nil {
		return nil, err
	}

	tokenID := ""
	if p.Token != nil {
		tokenID = p.Token.ID
	}

	// Check existing idempotent session scoped to (user_id, token_id, target_path_ci, idempotency_key).
	now := s.now().UTC()
	if req.IdempotencyKey != "" {
		if existing, err := s.store.GetUploadSessionByIdempotencyKey(ctx, p.User.ID, tokenID, pathCI, req.IdempotencyKey); err == nil {
			if now.Before(existing.ExpiresAt) {
				numChunks := expectedChunkCount(existing.TotalSize)
				missing := make([]int, 0, numChunks)
				for i := 0; i < numChunks; i++ {
					if _, ok := existing.UploadedChunks[i]; !ok {
						missing = append(missing, i)
					}
				}
				return &InitUploadResult{
					UploadID:      existing.ID,
					ChunkSize:     blobs.MaxChunkSize,
					MissingChunks: missing,
					ExpiresAt:     existing.ExpiresAt,
				}, nil
			}
		}
	}

	// Early create_only collision check.
	if req.CreateOnly {
		if existing, err := s.store.GetEntryWithRevisionByPathCI(ctx, pathCI); err == nil {
			ce := &ConflictError{
				Reason:    fmt.Sprintf("entry already exists at %q", pathNFC),
				UpdatedAt: &existing.Entry.UpdatedAt,
			}
			if existing.Revision != nil {
				ce.CurrentRevision = existing.Revision.RevNum
				ce.CurrentSHA256 = existing.Revision.SHA256
				ce.Author = existing.Revision.AuthorName
			}
			return nil, ce
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}

	numChunks := expectedChunkCount(req.TotalSize)
	normHashes := make([]string, 0, len(req.ChunkHashes))
	if len(req.ChunkHashes) > 0 {
		if len(req.ChunkHashes) != numChunks {
			return nil, fmt.Errorf("%w: expected %d chunk_hashes, got %d", ErrInvalidRequest, numChunks, len(req.ChunkHashes))
		}
		for _, h := range req.ChunkHashes {
			nh, err := blobs.NormalizeHash(h)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
			}
			normHashes = append(normHashes, nh)
		}
	}

	uploaded := make(map[int]store.UploadedChunk)
	missing := make([]int, 0, numChunks)
	for i := 0; i < numChunks; i++ {
		if len(normHashes) == numChunks && s.canSkipChunk(ctx, p, normHashes[i]) {
			uploaded[i] = store.UploadedChunk{
				Hash: normHashes[i],
				Size: expectedChunkSizeForIndex(req.TotalSize, i),
			}
			continue
		}
		missing = append(missing, i)
	}

	sess := store.UploadSession{
		ID:                uuid.NewString(),
		UserID:            p.User.ID,
		TokenID:           tokenID,
		EntryID:           req.EntryID,
		TargetPath:        pathNFC,
		TotalSize:         req.TotalSize,
		ClientMode:        mode,
		ExpectedRevision:  req.ExpectedRevision,
		CreateOnly:        req.CreateOnly,
		ForceConflictCopy: req.ForceConflictCopy,
		Executable:        req.Executable,
		IdempotencyKey:    req.IdempotencyKey,
		ChunkHashes:       normHashes,
		UploadedChunks:    uploaded,
		ExpiresAt:         now.Add(uploadSessionTTL),
		CreatedAt:         now,
	}
	if err := s.store.CreateUploadSession(ctx, sess); err != nil {
		return nil, err
	}

	return &InitUploadResult{
		UploadID:      sess.ID,
		ChunkSize:     blobs.MaxChunkSize,
		MissingChunks: missing,
		ExpiresAt:     sess.ExpiresAt,
	}, nil
}

// PutUploadChunk streams a single <= 4 MiB chunk into the blob store after verifying X-Chunk-SHA256.
func (s *Service) PutUploadChunk(ctx context.Context, p *auth.Principal, uploadID string, chunkIndex int, expectedSHA256 string, body io.Reader, ip string) error {
	if p == nil {
		return auth.ErrUnauthorized
	}
	sess, err := s.store.GetUploadSession(ctx, uploadID)
	if err != nil {
		return translateStoreErr(err)
	}
	if err := s.verifySessionOwner(p, sess); err != nil {
		return err
	}
	if sess.CommittedRevID != "" {
		return fmt.Errorf("%w: upload session already committed", ErrConflict)
	}
	if !s.now().UTC().Before(sess.ExpiresAt) {
		return ErrUploadExpired
	}
	if err := s.auth.AuthorizePath(ctx, p, sess.TargetPath, store.ModeWrite, ip); err != nil {
		return err
	}

	numChunks := expectedChunkCount(sess.TotalSize)
	if chunkIndex < 0 || chunkIndex >= numChunks {
		return fmt.Errorf("%w: chunk index %d out of range [0, %d)", ErrInvalidRequest, chunkIndex, numChunks)
	}

	normHash, err := blobs.NormalizeHash(expectedSHA256)
	if err != nil {
		return fmt.Errorf("%w: invalid X-Chunk-SHA256", ErrChunkMismatch)
	}
	if len(sess.ChunkHashes) == numChunks && sess.ChunkHashes[chunkIndex] != normHash {
		return fmt.Errorf("%w: chunk hash does not match session manifest", ErrChunkMismatch)
	}

	expSize := expectedChunkSizeForIndex(sess.TotalSize, chunkIndex)
	written, err := s.blobs.PutChunk(ctx, normHash, body, expSize)
	if err != nil {
		if errors.Is(err, blobs.ErrChecksumMismatch) || errors.Is(err, blobs.ErrChunkTooLarge) || errors.Is(err, blobs.ErrInvalidHash) {
			return fmt.Errorf("%w: %v", ErrChunkMismatch, err)
		}
		return err
	}

	return translateStoreErr(s.store.RecordUploadSessionChunk(ctx, uploadID, chunkIndex, normHash, written))
}

// CommitUpload idempotently verifies all chunks, computes whole-file SHA-256 by streaming chunks,
// and commits the new revision atomically.
func (s *Service) CommitUpload(ctx context.Context, p *auth.Principal, uploadID, idempotencyKey, ip string) (*EntryMeta, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	sess, err := s.store.GetUploadSession(ctx, uploadID)
	if err != nil {
		return nil, translateStoreErr(err)
	}
	if err := s.verifySessionOwner(p, sess); err != nil {
		return nil, err
	}

	// Idempotent replay: if already committed, return the committed entry/revision.
	if sess.CommittedRevID != "" && sess.CommittedEntryID != "" {
		if idempotencyKey != "" && sess.IdempotencyKey != "" && idempotencyKey != sess.IdempotencyKey {
			return nil, fmt.Errorf("%w: idempotency_key mismatch", ErrConflict)
		}
		ewr, err := s.store.GetEntryWithRevisionByID(ctx, sess.CommittedEntryID)
		if err != nil {
			return nil, translateStoreErr(err)
		}
		rev, err := s.store.GetRevisionByID(ctx, sess.CommittedRevID)
		if err == nil {
			ewr.Revision = rev
		}
		m := toEntryMeta(ewr)
		return &m, nil
	}

	if !s.now().UTC().Before(sess.ExpiresAt) {
		return nil, ErrUploadExpired
	}
	if err := s.auth.AuthorizePath(ctx, p, sess.TargetPath, store.ModeWrite, ip); err != nil {
		return nil, err
	}

	numChunks := expectedChunkCount(sess.TotalSize)
	revChunks := make([]store.RevisionChunk, 0, numChunks)
	var sumSize int64
	for i := 0; i < numChunks; i++ {
		uc, ok := sess.UploadedChunks[i]
		if !ok {
			return nil, fmt.Errorf("%w: missing chunk %d", ErrMissingChunks, i)
		}
		revChunks = append(revChunks, store.RevisionChunk{
			ChunkIndex: i,
			ChunkHash:  uc.Hash,
			ChunkSize:  uc.Size,
		})
		sumSize += uc.Size
	}
	if sumSize != sess.TotalSize {
		return nil, fmt.Errorf("%w: uploaded chunk bytes %d != total_size %d", ErrChunkMismatch, sumSize, sess.TotalSize)
	}

	// Stream chunks in order to verify every blob and compute whole-file SHA-256 without buffering in RAM.
	wholeSHA := emptyFileSHA256
	if numChunks > 0 {
		h := sha256.New()
		for _, rc := range revChunks {
			reader, _, err := s.blobs.GetChunk(ctx, rc.ChunkHash)
			if err != nil {
				return nil, fmt.Errorf("drive: verify chunk %d (%s): %w", rc.ChunkIndex, rc.ChunkHash, err)
			}
			_, copyErr := io.Copy(h, reader)
			closeErr := reader.Close()
			if copyErr != nil {
				return nil, fmt.Errorf("drive: read chunk %d: %w", rc.ChunkIndex, copyErr)
			}
			if closeErr != nil {
				return nil, fmt.Errorf("drive: close chunk %d: %w", rc.ChunkIndex, closeErr)
			}
		}
		wholeSHA = hex.EncodeToString(h.Sum(nil))
	}

	pathNFC, pathCI, err := NormalizeAndValidatePath(sess.TargetPath)
	if err != nil {
		return nil, err
	}
	actorType, actorName, deviceName := actorInfo(p)
	now := s.now().UTC()

	// Check if entry_id resolves to an existing entry (Rename vs. Edit or Delete vs. Edit).
	var existing *store.EntryWithRevision
	if sess.EntryID != "" {
		if byID, idErr := s.store.GetEntryWithRevisionByID(ctx, sess.EntryID); idErr == nil {
			existing = byID
			// If renamed, ensure caller also has write permission on the entry's current path.
			if byID.Entry.PathCI != pathCI {
				if err := s.auth.AuthorizePath(ctx, p, byID.Entry.PathNFC, store.ModeWrite, ip); err != nil {
					return nil, err
				}
				pathNFC = byID.Entry.PathNFC
				pathCI = byID.Entry.PathCI
			}
		} else if !errors.Is(idErr, store.ErrNotFound) {
			return nil, idErr
		}
	}
	if existing == nil {
		if byPath, pErr := s.store.GetEntryWithRevisionByPathCI(ctx, pathCI); pErr == nil {
			existing = byPath
		} else if !errors.Is(pErr, store.ErrNotFound) {
			return nil, pErr
		}
	}

	commitParams := store.CommitUploadParams{
		SessionID:         sess.ID,
		EntryID:           sess.EntryID,
		TargetPathNFC:     pathNFC,
		TargetPathCI:      pathCI,
		WholeFileSHA256:   wholeSHA,
		TotalSize:         sess.TotalSize,
		MimeType:          DetectMimeType(pathNFC),
		AuthorType:        actorType,
		AuthorName:        actorName,
		DeviceName:        deviceName,
		Chunks:            revChunks,
		ExpectedRevision:  sess.ExpectedRevision,
		CreateOnly:        sess.CreateOnly,
		ForceConflictCopy: sess.ForceConflictCopy,
		Executable:        sess.Executable,
		ConflictCopyPathFn: func(exists func(string) bool) (string, string) {
			return FormatConflictCopyPath(pathNFC, actorName, now, exists)
		},
	}

	// Detect stale expected_revision on a live file before committing.
	isStale := false
	if sess.ExpectedRevision != nil && existing != nil && existing.Entry.DeletedAt == nil && !existing.Entry.IsDir {
		curRevNum := 0
		if existing.Revision != nil {
			curRevNum = existing.Revision.RevNum
		}
		if curRevNum != *sess.ExpectedRevision {
			isStale = true
		}
	}

	if isStale {
		if sess.ClientMode == store.ClientModeSync || sess.ClientMode == store.ClientModeMount {
			// Hub-side 3-way text auto-merge (sync/mount ONLY, spec/03 §5).
			mergedBytes, baseRevID, mergedOK := s.tryThreeWayMerge(ctx, existing, *sess.ExpectedRevision, revChunks, sess.TotalSize)
			if mergedOK {
				mergedChunks, mergedSHA, err := s.storeBytesAsChunks(ctx, mergedBytes)
				if err != nil {
					return nil, err
				}
				commitParams.MergePreMerge = &store.PreMergeRevision{
					BaseRevID:       baseRevID,
					WholeFileSHA256: wholeSHA,
					TotalSize:       sess.TotalSize,
					Chunks:          revChunks,
				}
				commitParams.Chunks = mergedChunks
				commitParams.WholeFileSHA256 = mergedSHA
				commitParams.TotalSize = int64(len(mergedBytes))
			} else {
				// Overlapping hunks or ineligible for auto-merge -> keep head at canonical path
				// and commit incoming version as flagged conflict copy.
				commitParams.IsConflictCopy = true
			}
		} else if !sess.ForceConflictCopy {
			// HTTP API / Web Editor / MCP: always return 409 Conflict immediately with <= 64 KiB diff.
			ce := &ConflictError{
				Reason: fmt.Sprintf("expected revision %d, but current revision is %d", *sess.ExpectedRevision, existing.Revision.RevNum),
			}
			if existing.Revision != nil {
				ce.CurrentRevision = existing.Revision.RevNum
				ce.CurrentSHA256 = existing.Revision.SHA256
				ce.Author = existing.Revision.AuthorName
				t := existing.Revision.CreatedAt
				ce.UpdatedAt = &t
				diffStr, truncated := s.computeConflictDiff(ctx, existing.Revision, revChunks, sess.TotalSize)
				ce.Diff = diffStr
				ce.DiffTruncated = truncated
			}
			return nil, ce
		}
	}

	ewr, err := s.store.CommitUploadTransaction(ctx, commitParams)
	if err != nil {
		var revConflict *store.RevisionConflictError
		if errors.As(err, &revConflict) && revConflict.CurrentRevision != nil && !sess.ForceConflictCopy &&
			sess.ClientMode != store.ClientModeSync && sess.ClientMode != store.ClientModeMount {
			translated := translateStoreErr(err)
			if ce, ok := translated.(*ConflictError); ok {
				diffStr, truncated := s.computeConflictDiff(ctx, revConflict.CurrentRevision, revChunks, sess.TotalSize)
				ce.Diff = diffStr
				ce.DiffTruncated = truncated
				return nil, ce
			}
		}
		return nil, translateStoreErr(err)
	}

	if ewr.Change != nil {
		s.events.Publish(*ewr.Change)
	}
	if ewr.Revision != nil {
		s.indexer.Enqueue(ewr.Entry.ID, ewr.Revision.ID, ewr.Revision.SizeBytes)
	}

	m := toEntryMeta(ewr)
	return &m, nil
}

func (s *Service) readChunksBounded(ctx context.Context, chunks []store.RevisionChunk, maxBytes int64) ([]byte, error) {
	var buf bytes.Buffer
	for _, c := range chunks {
		if int64(buf.Len())+c.ChunkSize > maxBytes {
			return nil, ErrFileTooLarge
		}
		rc, _, err := s.blobs.GetChunk(ctx, c.ChunkHash)
		if err != nil {
			return nil, err
		}
		_, copyErr := io.Copy(&buf, io.LimitReader(rc, maxBytes+1-int64(buf.Len())))
		closeErr := rc.Close()
		if copyErr != nil {
			return nil, copyErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if int64(buf.Len()) > maxBytes {
			return nil, ErrFileTooLarge
		}
	}
	return buf.Bytes(), nil
}

func (s *Service) tryThreeWayMerge(ctx context.Context, existing *store.EntryWithRevision, baseRevNum int, incomingChunks []store.RevisionChunk, incomingSize int64) ([]byte, string, bool) {
	if existing == nil || existing.Revision == nil {
		return nil, "", false
	}
	if IsMergeExcludedExt(existing.Entry.PathNFC) {
		return nil, "", false
	}
	if incomingSize > MaxMergeFileBytes || existing.Revision.SizeBytes > MaxMergeFileBytes {
		return nil, "", false
	}
	if baseRevNum <= 0 {
		return nil, "", false
	}
	baseRev, err := s.store.GetRevisionByEntryAndNum(ctx, existing.Entry.ID, baseRevNum)
	if err != nil || baseRev.SizeBytes > MaxMergeFileBytes {
		return nil, "", false
	}
	baseChunks, err := s.store.GetRevisionChunks(ctx, baseRev.ID)
	if err != nil {
		return nil, "", false
	}
	headChunks, err := s.store.GetRevisionChunks(ctx, existing.Revision.ID)
	if err != nil {
		return nil, "", false
	}

	baseBytes, err := s.readChunksBounded(ctx, baseChunks, MaxMergeFileBytes)
	if err != nil {
		return nil, "", false
	}
	headBytes, err := s.readChunksBounded(ctx, headChunks, MaxMergeFileBytes)
	if err != nil {
		return nil, "", false
	}
	incomingBytes, err := s.readChunksBounded(ctx, incomingChunks, MaxMergeFileBytes)
	if err != nil {
		return nil, "", false
	}

	merged, ok := ThreeWayMerge(baseBytes, headBytes, incomingBytes)
	if !ok {
		return nil, "", false
	}
	return merged, baseRev.ID, true
}

func (s *Service) storeBytesAsChunks(ctx context.Context, data []byte) ([]store.RevisionChunk, string, error) {
	wholeSum := sha256.Sum256(data)
	wholeSHA := hex.EncodeToString(wholeSum[:])
	if len(data) == 0 {
		return nil, emptyFileSHA256, nil
	}
	var chunks []store.RevisionChunk
	for idx, off := 0, 0; off < len(data); idx, off = idx+1, off+blobs.MaxChunkSize {
		end := off + blobs.MaxChunkSize
		if end > len(data) {
			end = len(data)
		}
		part := data[off:end]
		cSum := sha256.Sum256(part)
		cHash := hex.EncodeToString(cSum[:])
		if _, err := s.blobs.PutChunk(ctx, cHash, bytes.NewReader(part), int64(len(part))); err != nil {
			return nil, "", err
		}
		chunks = append(chunks, store.RevisionChunk{
			ChunkIndex: idx,
			ChunkHash:  cHash,
			ChunkSize:  int64(len(part)),
		})
	}
	return chunks, wholeSHA, nil
}

func (s *Service) computeConflictDiff(ctx context.Context, headRev *store.Revision, incomingChunks []store.RevisionChunk, incomingSize int64) (string, bool) {
	if headRev == nil || headRev.SizeBytes > MaxMergeFileBytes || incomingSize > MaxMergeFileBytes {
		return "", false
	}
	headChunks, err := s.store.GetRevisionChunks(ctx, headRev.ID)
	if err != nil {
		return "", false
	}
	headBytes, err := s.readChunksBounded(ctx, headChunks, MaxMergeFileBytes)
	if err != nil {
		return "", false
	}
	incomingBytes, err := s.readChunksBounded(ctx, incomingChunks, MaxMergeFileBytes)
	if err != nil {
		return "", false
	}
	return UnifiedDiffSummary(fmt.Sprintf("current (rev %d)", headRev.RevNum), "incoming", headBytes, incomingBytes, MaxConflictDiffBytes)
}

func (s *Service) verifySessionOwner(p *auth.Principal, sess *store.UploadSession) error {
	if sess.UserID != p.User.ID {
		return ErrForbidden
	}
	if sess.TokenID != "" && (p.Token == nil || p.Token.ID != sess.TokenID) {
		return ErrForbidden
	}
	return nil
}

// ListEntries returns a paginated, permission-filtered listing of direct children of rawPath.
func (s *Service) ListEntries(ctx context.Context, p *auth.Principal, rawPath, cursor string, limit int, ip string) (*ListEntriesResult, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	if rawPath == "" {
		rawPath = "/"
	}
	pathNFC, pathCI, err := NormalizeAndValidatePath(rawPath)
	if err != nil {
		return nil, err
	}
	if err := s.auth.AuthorizePath(ctx, p, pathNFC, store.ModeRead, ip); err != nil {
		return nil, err
	}

	var parentID string
	if pathNFC != "/" {
		dirEntry, err := s.store.GetLiveEntryByPathCI(ctx, pathCI)
		if err != nil {
			return nil, translateStoreErr(err)
		}
		if !dirEntry.IsDir {
			return nil, fmt.Errorf("%w: %q is not a directory", ErrInvalidRequest, pathNFC)
		}
		parentID = dirEntry.ID
	}

	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	// Filter permissions before applying limit so pages are never short due to hidden entries.
	cursorCI := strings.ToLower(cursor)
	results := make([]EntryMeta, 0, limit)
	var nextCursor string
	batchSize := limit + 1
	if batchSize < 50 {
		batchSize = 50
	}

	for {
		batch, err := s.store.ListDirectLiveChildren(ctx, parentID, cursorCI, batchSize)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, item := range batch {
			cursorCI = item.Entry.PathCI
			if !s.auth.CanAccessPath(ctx, p, item.Entry.PathNFC, store.ModeRead) {
				continue
			}
			if len(results) == limit {
				// We found at least one more visible item -> set next_cursor to last returned item.
				nextCursor = results[len(results)-1].PathNFC
				return &ListEntriesResult{
					Path:       pathNFC,
					Entries:    results,
					NextCursor: nextCursor,
				}, nil
			}
			results = append(results, toEntryMeta(&item))
		}
		if len(batch) < batchSize {
			break
		}
	}

	return &ListEntriesResult{
		Path:       pathNFC,
		Entries:    results,
		NextCursor: nextCursor,
	}, nil
}

// GetMeta fetches metadata for a file or folder by entry_id or path.
func (s *Service) GetMeta(ctx context.Context, p *auth.Principal, rawPath, entryID, ip string) (*EntryMeta, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	ewr, err := s.resolveEntry(ctx, rawPath, entryID)
	if err != nil {
		return nil, err
	}
	if err := s.auth.AuthorizePath(ctx, p, ewr.Entry.PathNFC, store.ModeRead, ip); err != nil {
		return nil, err
	}
	m := toEntryMeta(ewr)
	return &m, nil
}

// PatchMeta updates mutable metadata (currently executable bit) on a live file entry.
func (s *Service) PatchMeta(ctx context.Context, p *auth.Principal, req PatchMetaRequest, ip string) (*EntryMeta, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	if req.Executable == nil {
		return nil, fmt.Errorf("%w: no mutable fields provided", ErrInvalidRequest)
	}
	ewr, err := s.resolveEntry(ctx, req.Path, req.EntryID)
	if err != nil {
		return nil, err
	}
	if ewr.Entry.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if ewr.Entry.IsDir {
		return nil, fmt.Errorf("%w: cannot set executable bit on a directory", ErrInvalidRequest)
	}
	if err := s.auth.AuthorizePath(ctx, p, ewr.Entry.PathNFC, store.ModeWrite, ip); err != nil {
		return nil, err
	}
	updated, err := s.store.UpdateEntryExecutable(ctx, ewr.Entry.ID, req.ExpectedRevision, *req.Executable)
	if err != nil {
		return nil, translateStoreErr(err)
	}
	if updated.Change != nil {
		s.events.Publish(*updated.Change)
	}
	m := toEntryMeta(updated)
	return &m, nil
}

// OpenContent opens a streaming io.ReadSeeker over a file's chunks for download / HTTP Range serving.
func (s *Service) OpenContent(ctx context.Context, p *auth.Principal, rawPath, entryID string, revNum int, ip string) (*OpenedContent, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	ewr, err := s.resolveEntry(ctx, rawPath, entryID)
	if err != nil {
		return nil, err
	}
	if err := s.auth.AuthorizePath(ctx, p, ewr.Entry.PathNFC, store.ModeRead, ip); err != nil {
		return nil, err
	}
	if ewr.Entry.IsDir {
		return nil, fmt.Errorf("%w: cannot read content of a directory", ErrInvalidRequest)
	}

	var rev *store.Revision
	if revNum > 0 {
		rev, err = s.store.GetRevisionByEntryAndNum(ctx, ewr.Entry.ID, revNum)
		if err != nil {
			return nil, translateStoreErr(err)
		}
	} else {
		rev = ewr.Revision
		if rev == nil {
			return nil, ErrNotFound
		}
	}

	chunks, err := s.store.GetRevisionChunks(ctx, rev.ID)
	if err != nil {
		return nil, err
	}

	meta := toEntryMeta(&store.EntryWithRevision{Entry: ewr.Entry, Revision: rev})
	stream := NewContentStream(ctx, s.blobs, chunks, rev.SizeBytes)
	return &OpenedContent{
		Meta:   meta,
		Stream: stream,
	}, nil
}

// CreateFolder creates a folder (and missing parent folders recursively).
func (s *Service) CreateFolder(ctx context.Context, p *auth.Principal, rawPath, ip string) (*EntryMeta, bool, error) {
	if p == nil {
		return nil, false, auth.ErrUnauthorized
	}
	pathNFC, pathCI, err := NormalizeAndValidatePath(rawPath)
	if err != nil {
		return nil, false, err
	}
	if pathNFC == "/" {
		return nil, false, fmt.Errorf("%w: root directory already exists", ErrInvalidPath)
	}
	if err := s.auth.AuthorizePath(ctx, p, pathNFC, store.ModeWrite, ip); err != nil {
		return nil, false, err
	}
	entry, created, err := s.store.CreateFolder(ctx, pathNFC, pathCI)
	if err != nil {
		return nil, false, translateStoreErr(err)
	}
	if created {
		s.events.Publish(store.ChangeEvent{
			EntryID:   entry.ID,
			EventType: "folder_created",
			PathNFC:   entry.PathNFC,
			RevNum:    0,
			CreatedAt: entry.CreatedAt,
		})
	}
	m := toEntryMeta(&store.EntryWithRevision{Entry: *entry})
	return &m, created, nil
}

// Move renames/moves a file or folder. Requires write permission on BOTH source and destination.
// Rejects force_conflict_copy per spec/03 §6.
func (s *Service) Move(ctx context.Context, p *auth.Principal, req MoveRequest, ip string) (*EntryMeta, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	if req.ForceConflictCopy {
		return nil, fmt.Errorf("%w: force_conflict_copy is not permitted on move", ErrInvalidRequest)
	}
	destNFC, destCI, err := NormalizeAndValidatePath(req.DestPath)
	if err != nil {
		return nil, err
	}
	if destNFC == "/" {
		return nil, fmt.Errorf("%w: cannot move to root directory", ErrInvalidPath)
	}

	ewr, err := s.resolveEntry(ctx, req.SourcePath, req.EntryID)
	if err != nil {
		return nil, err
	}
	if ewr.Entry.DeletedAt != nil {
		return nil, ErrNotFound
	}

	// Prevent moving a folder into itself or one of its own descendants.
	if ewr.Entry.IsDir && (destCI == ewr.Entry.PathCI || strings.HasPrefix(destCI, ewr.Entry.PathCI+"/")) {
		return nil, fmt.Errorf("%w: cannot move directory into itself", ErrInvalidRequest)
	}

	// Spec requirement: write permission on BOTH source and destination.
	if err := s.auth.AuthorizePath(ctx, p, ewr.Entry.PathNFC, store.ModeWrite, ip); err != nil {
		return nil, err
	}
	if err := s.auth.AuthorizePath(ctx, p, destNFC, store.ModeWrite, ip); err != nil {
		return nil, err
	}

	// Rename vs. Rename (spec/03 §6): if caller passed both entry_id and source_path, and the entry
	// has ALREADY been moved to a different path by another concurrent client, keep both:
	// earlier commit keeps its target path, and this second commit stays at destNFC (adding .conflict-...
	// only if destNFC is already occupied) flagged is_conflict = true.
	if strings.TrimSpace(req.EntryID) != "" && strings.TrimSpace(req.SourcePath) != "" && !ewr.Entry.IsDir {
		if _, srcCI, normErr := NormalizeAndValidatePath(req.SourcePath); normErr == nil && srcCI != ewr.Entry.PathCI {
			if req.ExpectedRevision != nil && ewr.Revision != nil && ewr.Revision.RevNum != *req.ExpectedRevision {
				return nil, &ConflictError{
					Reason:          fmt.Sprintf("expected revision %d, but current revision is %d", *req.ExpectedRevision, ewr.Revision.RevNum),
					CurrentRevision: ewr.Revision.RevNum,
					CurrentSHA256:   ewr.Revision.SHA256,
					Author:          ewr.Revision.AuthorName,
					UpdatedAt:       &ewr.Revision.CreatedAt,
				}
			}
			actorType, actorName, deviceName := actorInfo(p)
			now := s.now().UTC()
			dup, err := s.store.DuplicateEntryForRenameConflict(ctx, ewr.Entry.ID, destNFC, destCI, actorType, actorName, deviceName,
				func(exists func(string) bool) (string, string) {
					return FormatConflictCopyPath(destNFC, actorName, now, exists)
				})
			if err != nil {
				return nil, translateStoreErr(err)
			}
			if dup.Change != nil {
				s.events.Publish(*dup.Change)
			}
			if dup.Revision != nil {
				s.indexer.Enqueue(dup.Entry.ID, dup.Revision.ID, dup.Revision.SizeBytes)
			}
			m := toEntryMeta(dup)
			return &m, nil
		}
	}

	moved, err := s.store.MoveEntry(ctx, ewr.Entry.ID, req.ExpectedRevision, destNFC, destCI)
	if err != nil {
		return nil, translateStoreErr(err)
	}
	if moved.Change != nil {
		s.events.Publish(*moved.Change)
	}
	m := toEntryMeta(moved)
	return &m, nil
}

// Delete soft-deletes a file or folder to trash. Rejects force_conflict_copy per spec/03 §6.
func (s *Service) Delete(ctx context.Context, p *auth.Principal, req DeleteRequest, ip string) (*EntryMeta, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	if req.ForceConflictCopy {
		return nil, fmt.Errorf("%w: force_conflict_copy is not permitted on delete", ErrInvalidRequest)
	}
	ewr, err := s.resolveEntry(ctx, req.Path, req.EntryID)
	if err != nil {
		return nil, err
	}
	if ewr.Entry.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if err := s.auth.AuthorizePath(ctx, p, ewr.Entry.PathNFC, store.ModeWrite, ip); err != nil {
		return nil, err
	}
	deleted, err := s.store.SoftDeleteEntryIfEmpty(ctx, ewr.Entry.ID, req.ExpectedRevision, req.IfEmpty)
	if err != nil {
		return nil, translateStoreErr(err)
	}
	if deleted.Change != nil {
		s.events.Publish(*deleted.Change)
	}
	m := toEntryMeta(deleted)
	return &m, nil
}

func (s *Service) resolveEntry(ctx context.Context, rawPath, entryID string) (*store.EntryWithRevision, error) {
	if strings.TrimSpace(entryID) != "" {
		ewr, err := s.store.GetEntryWithRevisionByID(ctx, strings.TrimSpace(entryID))
		if err != nil {
			return nil, translateStoreErr(err)
		}
		return ewr, nil
	}
	if strings.TrimSpace(rawPath) == "" {
		return nil, fmt.Errorf("%w: path or entry_id is required", ErrInvalidRequest)
	}
	pathNFC, pathCI, err := NormalizeAndValidatePath(rawPath)
	if err != nil {
		return nil, err
	}
	if pathNFC == "/" {
		return nil, fmt.Errorf("%w: cannot target root directory", ErrInvalidPath)
	}
	ewr, err := s.store.GetEntryWithRevisionByPathCI(ctx, pathCI)
	if err != nil {
		return nil, translateStoreErr(err)
	}
	return ewr, nil
}
