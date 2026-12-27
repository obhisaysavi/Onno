package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ClientMode constants for upload_sessions.
const (
	ClientModeAPI   = "api"
	ClientModeSync  = "sync"
	ClientModeMount = "mount"
)

// Entry represents a file or directory in the drive namespace.
type Entry struct {
	ID                 string     `json:"id"`
	ParentID           string     `json:"parent_id,omitempty"`
	PathNFC            string     `json:"path_nfc"`
	PathCI             string     `json:"-"`
	IsDir              bool       `json:"is_dir"`
	CurrentRevisionID  string     `json:"current_revision_id,omitempty"`
	DeletedAt          *time.Time `json:"deleted_at,omitempty"`
	Executable         bool       `json:"executable"`
	IsConflict         bool       `json:"is_conflict"`
	ConflictResolvedAt *time.Time `json:"conflict_resolved_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// Revision represents an immutable file revision.
type Revision struct {
	ID               string    `json:"id"`
	EntryID          string    `json:"entry_id"`
	RevNum           int       `json:"rev_num"`
	ParentRevID      string    `json:"parent_rev_id,omitempty"`
	MergeParentRevID string    `json:"merge_parent_rev_id,omitempty"`
	SizeBytes        int64     `json:"size_bytes"`
	SHA256           string    `json:"sha256"`
	MimeType         string    `json:"mime_type"`
	AuthorType       string    `json:"author_type"`
	AuthorName       string    `json:"author_name"`
	DeviceName       string    `json:"device_name,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// EntryWithRevision pairs an Entry with its current Revision (nil for directories)
// and optionally the monotonic ChangeEvent produced by a mutation.
type EntryWithRevision struct {
	Entry    Entry
	Revision *Revision
	Change   *ChangeEvent
}

// RevisionChunk maps a revision's ordered chunk index to a content-addressed chunk.
type RevisionChunk struct {
	RevisionID string `json:"revision_id"`
	ChunkIndex int    `json:"chunk_index"`
	ChunkHash  string `json:"chunk_hash"`
	ChunkSize  int64  `json:"chunk_size"`
}

// UploadedChunk records a verified chunk uploaded to an upload session.
type UploadedChunk struct {
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}

// UploadSession represents a resumable chunked upload session.
type UploadSession struct {
	ID                string                `json:"id"`
	UserID            string                `json:"user_id"`
	TokenID           string                `json:"token_id,omitempty"`
	EntryID           string                `json:"entry_id,omitempty"`
	TargetPath        string                `json:"target_path"`
	TotalSize         int64                 `json:"total_size"`
	ClientMode        string                `json:"client_mode"`
	ExpectedRevision  *int                  `json:"expected_revision,omitempty"`
	CreateOnly        bool                  `json:"create_only"`
	ForceConflictCopy bool                  `json:"force_conflict_copy"`
	Executable        *bool                 `json:"executable,omitempty"`
	IdempotencyKey    string                `json:"idempotency_key,omitempty"`
	ChunkHashes       []string              `json:"chunk_hashes,omitempty"`
	UploadedChunks    map[int]UploadedChunk `json:"uploaded_chunks,omitempty"`
	ExpiresAt         time.Time             `json:"expires_at"`
	CommittedRevID    string                `json:"committed_rev_id,omitempty"`
	CommittedEntryID  string                `json:"committed_entry_id,omitempty"`
	CreatedAt         time.Time             `json:"created_at"`
}

// ChangeEvent represents a row in the monotonic changes table.
type ChangeEvent struct {
	ChangeID  int64     `json:"change_id"`
	EntryID   string    `json:"entry_id"`
	EventType string    `json:"event_type"`
	PathNFC   string    `json:"path_nfc"`
	RevNum    int       `json:"rev_num"`
	CreatedAt time.Time `json:"created_at"`
}

// RevisionConflictError is returned when an expected_revision check or create_only check fails.
type RevisionConflictError struct {
	CurrentEntry    *Entry
	CurrentRevision *Revision
	Reason          string
}

func (e *RevisionConflictError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return "revision conflict"
}

// Unwrap allows errors.Is(err, store.ErrConflict).
func (e *RevisionConflictError) Unwrap() error { return ErrConflict }

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func scanEntry(row interface{ Scan(...any) error }) (*Entry, error) {
	var e Entry
	var parentID, curRevID, deletedAt, conflictResolvedAt sql.NullString
	var isDir, executable, isConflict int
	var createdStr, updatedStr string
	if err := row.Scan(
		&e.ID, &parentID, &e.PathNFC, &e.PathCI, &isDir, &curRevID,
		&deletedAt, &executable, &isConflict, &conflictResolvedAt, &createdStr, &updatedStr,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	e.ParentID = parentID.String
	e.CurrentRevisionID = curRevID.String
	e.IsDir = isDir != 0
	e.Executable = executable != 0
	e.IsConflict = isConflict != 0
	var err error
	if e.DeletedAt, err = parseNullTime(deletedAt); err != nil {
		return nil, err
	}
	if e.ConflictResolvedAt, err = parseNullTime(conflictResolvedAt); err != nil {
		return nil, err
	}
	if e.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	if e.UpdatedAt, err = parseTime(updatedStr); err != nil {
		return nil, err
	}
	return &e, nil
}

func scanRevision(row interface{ Scan(...any) error }) (*Revision, error) {
	var r Revision
	var parentRevID, mergeParentRevID sql.NullString
	var createdStr string
	if err := row.Scan(
		&r.ID, &r.EntryID, &r.RevNum, &parentRevID, &mergeParentRevID,
		&r.SizeBytes, &r.SHA256, &r.MimeType, &r.AuthorType, &r.AuthorName, &r.DeviceName, &createdStr,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.ParentRevID = parentRevID.String
	r.MergeParentRevID = mergeParentRevID.String
	var err error
	if r.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	return &r, nil
}

func queryEntryByPathCI(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, pathCI string) (*Entry, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
		       deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at
		FROM entries WHERE path_ci = ? AND deleted_at IS NULL`, pathCI)
	return scanEntry(row)
}

func queryEntryByID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (*Entry, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
		       deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at
		FROM entries WHERE id = ?`, id)
	return scanEntry(row)
}

func queryRevisionByID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (*Revision, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
		       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at
		FROM revisions WHERE id = ?`, id)
	return scanRevision(row)
}

// GetLiveEntryByPathCI returns the non-deleted entry at pathCI.
func (s *Store) GetLiveEntryByPathCI(ctx context.Context, pathCI string) (*Entry, error) {
	return queryEntryByPathCI(ctx, s.reader, pathCI)
}

// GetEntryByID returns an entry by ID (including soft-deleted entries).
func (s *Store) GetEntryByID(ctx context.Context, id string) (*Entry, error) {
	return queryEntryByID(ctx, s.reader, id)
}

// GetEntryWithRevisionByPathCI returns a live entry and its current revision (if a file).
func (s *Store) GetEntryWithRevisionByPathCI(ctx context.Context, pathCI string) (*EntryWithRevision, error) {
	e, err := s.GetLiveEntryByPathCI(ctx, pathCI)
	if err != nil {
		return nil, err
	}
	res := &EntryWithRevision{Entry: *e}
	if e.CurrentRevisionID != "" {
		rev, err := s.GetRevisionByID(ctx, e.CurrentRevisionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		res.Revision = rev
	}
	return res, nil
}

// GetEntryWithRevisionByID returns an entry by ID and its current revision (if a file).
func (s *Store) GetEntryWithRevisionByID(ctx context.Context, id string) (*EntryWithRevision, error) {
	e, err := s.GetEntryByID(ctx, id)
	if err != nil {
		return nil, err
	}
	res := &EntryWithRevision{Entry: *e}
	if e.CurrentRevisionID != "" {
		rev, err := s.GetRevisionByID(ctx, e.CurrentRevisionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		res.Revision = rev
	}
	return res, nil
}

// GetRevisionByID fetches a revision by its ID.
func (s *Store) GetRevisionByID(ctx context.Context, id string) (*Revision, error) {
	return queryRevisionByID(ctx, s.reader, id)
}

// GetRevisionByEntryAndNum fetches a specific revision number for an entry.
func (s *Store) GetRevisionByEntryAndNum(ctx context.Context, entryID string, revNum int) (*Revision, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
		       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at
		FROM revisions WHERE entry_id = ? AND rev_num = ?`, entryID, revNum)
	return scanRevision(row)
}

// GetRevisionChunks returns the ordered chunks belonging to a revision.
func (s *Store) GetRevisionChunks(ctx context.Context, revisionID string) ([]RevisionChunk, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT revision_id, chunk_index, chunk_hash, chunk_size
		FROM revision_chunks WHERE revision_id = ? ORDER BY chunk_index ASC`, revisionID)
	if err != nil {
		return nil, fmt.Errorf("store: get revision chunks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	chunks := []RevisionChunk{}
	for rows.Next() {
		var c RevisionChunk
		if err := rows.Scan(&c.RevisionID, &c.ChunkIndex, &c.ChunkHash, &c.ChunkSize); err != nil {
			return nil, err
		}
		chunks = append(chunks, c)
	}
	return chunks, rows.Err()
}

// ListDirectLiveChildren returns direct live children of parentID (empty string for root "/"),
// ordered by path_ci ascending after cursorPathCI.
func (s *Store) ListDirectLiveChildren(ctx context.Context, parentID, cursorPathCI string, limit int) ([]EntryWithRevision, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows *sql.Rows
	var err error
	if parentID == "" {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
			       deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at
			FROM entries
			WHERE parent_id IS NULL AND deleted_at IS NULL AND path_ci > ?
			ORDER BY path_ci ASC
			LIMIT ?`, cursorPathCI, limit)
	} else {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
			       deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at
			FROM entries
			WHERE parent_id = ? AND deleted_at IS NULL AND path_ci > ?
			ORDER BY path_ci ASC
			LIMIT ?`, parentID, cursorPathCI, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list children: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []EntryWithRevision{}
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, EntryWithRevision{Entry: *e})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Entry.CurrentRevisionID != "" {
			rev, err := s.GetRevisionByID(ctx, out[i].Entry.CurrentRevisionID)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, err
			}
			out[i].Revision = rev
		}
	}
	return out, nil
}

// ensureParentFoldersTx creates any missing ancestor directories for pathNFC inside tx.
// Returns the immediate parent directory's ID (or "" if parent is root "/").
func (s *Store) ensureParentFoldersTx(ctx context.Context, tx *sql.Tx, pathNFC string, now time.Time) (string, error) {
	trimmed := strings.TrimPrefix(pathNFC, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) <= 1 {
		return "", nil
	}
	var parentID string
	curNFC := ""
	nowStr := formatTime(now)
	for i := 0; i < len(parts)-1; i++ {
		curNFC += "/" + parts[i]
		curCI := strings.ToLower(curNFC)
		existing, err := queryEntryByPathCI(ctx, tx, curCI)
		if err == nil {
			if !existing.IsDir {
				return "", &RevisionConflictError{
					CurrentEntry: existing,
					Reason:       fmt.Sprintf("path %q is a file, not a directory", curNFC),
				}
			}
			parentID = existing.ID
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return "", err
		}

		// Check if a soft-deleted directory exists at curCI (Folder deleted vs. child added/edited).
		var trashedDirID string
		qErr := tx.QueryRowContext(ctx, `
			SELECT id FROM entries
			WHERE path_ci = ? AND is_dir = 1 AND deleted_at IS NOT NULL
			ORDER BY deleted_at DESC LIMIT 1`, curCI).Scan(&trashedDirID)
		if qErr == nil && trashedDirID != "" {
			var parentVal any
			if parentID != "" {
				parentVal = parentID
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE entries SET parent_id = ?, path_nfc = ?, deleted_at = NULL, updated_at = ?
				WHERE id = ?`, parentVal, curNFC, nowStr, trashedDirID); err != nil {
				return "", fmt.Errorf("store: resurrect parent folder %q: %w", curNFC, err)
			}
			if err := upsertFTSTx(ctx, tx, trashedDirID, curNFC, ""); err != nil {
				return "", err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
				VALUES (?, 'folder_restored', ?, 0, ?)`,
				trashedDirID, curNFC, nowStr); err != nil {
				return "", fmt.Errorf("store: record folder_restored change: %w", err)
			}
			parentID = trashedDirID
			continue
		}

		dirID := uuid.NewString()
		var parentVal any
		if parentID != "" {
			parentVal = parentID
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
			                     deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, 1, NULL, NULL, 0, 0, NULL, ?, ?)`,
			dirID, parentVal, curNFC, curCI, nowStr, nowStr)
		if err != nil {
			if isUniqueConstraintErr(err) {
				return "", ErrConflict
			}
			return "", fmt.Errorf("store: create parent folder %q: %w", curNFC, err)
		}
		if err := upsertFTSTx(ctx, tx, dirID, curNFC, ""); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
			VALUES (?, 'folder_created', ?, 0, ?)`,
			dirID, curNFC, nowStr); err != nil {
			return "", fmt.Errorf("store: record folder_created change: %w", err)
		}
		parentID = dirID
	}
	return parentID, nil
}

// CreateFolder creates a directory at pathNFC (creating missing parent folders recursively).
// If the directory already exists, it returns the existing directory entry with created=false.
// If a live file occupies the path or any ancestor path, it returns ErrConflict.
func (s *Store) CreateFolder(ctx context.Context, pathNFC, pathCI string) (*Entry, bool, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("store: begin create folder: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if existing, err := queryEntryByPathCI(ctx, tx, pathCI); err == nil {
		if !existing.IsDir {
			return nil, false, &RevisionConflictError{
				CurrentEntry: existing,
				Reason:       fmt.Sprintf("file already exists at %q", pathNFC),
			}
		}
		return existing, false, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}

	now := s.now().UTC()
	parentID, err := s.ensureParentFoldersTx(ctx, tx, pathNFC, now)
	if err != nil {
		return nil, false, err
	}

	dirID := uuid.NewString()
	nowStr := formatTime(now)
	var parentVal any
	if parentID != "" {
		parentVal = parentID
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
		                     deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, 1, NULL, NULL, 0, 0, NULL, ?, ?)`,
		dirID, parentVal, pathNFC, pathCI, nowStr, nowStr)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, false, ErrConflict
		}
		return nil, false, fmt.Errorf("store: insert folder: %w", err)
	}
	if err := upsertFTSTx(ctx, tx, dirID, pathNFC, ""); err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, 'folder_created', ?, 0, ?)`,
		dirID, pathNFC, nowStr); err != nil {
		return nil, false, fmt.Errorf("store: record folder change: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}

	return &Entry{
		ID:        dirID,
		ParentID:  parentID,
		PathNFC:   pathNFC,
		PathCI:    pathCI,
		IsDir:     true,
		CreatedAt: now,
		UpdatedAt: now,
	}, true, nil
}

// UpsertChunk records a chunk in the chunks table and clears any gc_marked_at flag.
func (s *Store) UpsertChunk(ctx context.Context, chunkHash string, sizeBytes int64) error {
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO chunks (chunk_hash, size_bytes, created_at, gc_marked_at)
		VALUES (?, ?, ?, NULL)
		ON CONFLICT(chunk_hash) DO UPDATE SET gc_marked_at = NULL`,
		chunkHash, sizeBytes, formatTime(s.now()))
	if err != nil {
		return fmt.Errorf("store: upsert chunk: %w", err)
	}
	return nil
}

// ChunkExists reports whether chunkHash is recorded in the chunks table.
func (s *Store) ChunkExists(ctx context.Context, chunkHash string) (bool, error) {
	var count int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM chunks WHERE chunk_hash = ?`, chunkHash).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// LivePathsReferencingChunk returns distinct path_nfc values of all non-deleted live file entries
// whose current revision references chunkHash. Used for access-controlled deduplication.
func (s *Store) LivePathsReferencingChunk(ctx context.Context, chunkHash string) ([]string, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT DISTINCT e.path_nfc
		FROM entries e
		JOIN revision_chunks rc ON rc.revision_id = e.current_revision_id
		WHERE e.deleted_at IS NULL AND rc.chunk_hash = ?`, chunkHash)
	if err != nil {
		return nil, fmt.Errorf("store: live paths referencing chunk: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}

func scanUploadSession(row interface{ Scan(...any) error }) (*UploadSession, error) {
	var u UploadSession
	var expectedRev, execInt sql.NullInt64
	var createOnly, forceConflict int
	var hashesJSON, uploadedJSON, expiresStr, createdStr string
	if err := row.Scan(
		&u.ID, &u.UserID, &u.TokenID, &u.EntryID, &u.TargetPath, &u.TotalSize,
		&u.ClientMode, &expectedRev, &createOnly, &forceConflict, &execInt,
		&u.IdempotencyKey, &hashesJSON, &uploadedJSON, &expiresStr,
		&u.CommittedRevID, &u.CommittedEntryID, &createdStr,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if expectedRev.Valid {
		v := int(expectedRev.Int64)
		u.ExpectedRevision = &v
	}
	u.CreateOnly = createOnly != 0
	u.ForceConflictCopy = forceConflict != 0
	if execInt.Valid {
		b := execInt.Int64 != 0
		u.Executable = &b
	}
	if err := json.Unmarshal([]byte(hashesJSON), &u.ChunkHashes); err != nil {
		return nil, fmt.Errorf("store: decode chunk_hashes: %w", err)
	}
	rawMap := map[string]UploadedChunk{}
	if err := json.Unmarshal([]byte(uploadedJSON), &rawMap); err != nil {
		return nil, fmt.Errorf("store: decode uploaded_chunks: %w", err)
	}
	u.UploadedChunks = make(map[int]UploadedChunk, len(rawMap))
	for k, v := range rawMap {
		idx, err := strconv.Atoi(k)
		if err != nil {
			return nil, err
		}
		u.UploadedChunks[idx] = v
	}
	var err error
	if u.ExpiresAt, err = parseTime(expiresStr); err != nil {
		return nil, err
	}
	if u.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	return &u, nil
}

func marshalUploadedChunks(m map[int]UploadedChunk) (string, error) {
	strMap := make(map[string]UploadedChunk, len(m))
	for k, v := range m {
		strMap[strconv.Itoa(k)] = v
	}
	raw, err := json.Marshal(strMap)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// CreateUploadSession inserts a new upload session.
func (s *Store) CreateUploadSession(ctx context.Context, u UploadSession) error {
	hashes := u.ChunkHashes
	if hashes == nil {
		hashes = []string{}
	}
	hashesRaw, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	uploadedRaw, err := marshalUploadedChunks(u.UploadedChunks)
	if err != nil {
		return err
	}
	var expectedRevVal any
	if u.ExpectedRevision != nil {
		expectedRevVal = *u.ExpectedRevision
	}
	var execVal any
	if u.Executable != nil {
		execVal = boolToInt(*u.Executable)
	}
	_, err = s.writer.ExecContext(ctx, `
		INSERT INTO upload_sessions (
			id, user_id, token_id, entry_id, target_path, total_size, client_mode,
			expected_revision, create_only, force_conflict_copy, executable,
			idempotency_key, chunk_hashes_json, uploaded_chunks_json, expires_at,
			committed_rev_id, committed_entry_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?)`,
		u.ID, u.UserID, u.TokenID, u.EntryID, u.TargetPath, u.TotalSize, u.ClientMode,
		expectedRevVal, boolToInt(u.CreateOnly), boolToInt(u.ForceConflictCopy), execVal,
		u.IdempotencyKey, string(hashesRaw), uploadedRaw, formatTime(u.ExpiresAt), formatTime(u.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: create upload session: %w", err)
	}
	return nil
}

// GetUploadSession fetches an upload session by ID.
func (s *Store) GetUploadSession(ctx context.Context, id string) (*UploadSession, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, user_id, token_id, entry_id, target_path, total_size, client_mode,
		       expected_revision, create_only, force_conflict_copy, executable,
		       idempotency_key, chunk_hashes_json, uploaded_chunks_json, expires_at,
		       committed_rev_id, committed_entry_id, created_at
		FROM upload_sessions WHERE id = ?`, id)
	return scanUploadSession(row)
}

// GetUploadSessionByIdempotencyKey fetches an upload session scoped to (userID, tokenID, targetPathCI, key).
func (s *Store) GetUploadSessionByIdempotencyKey(ctx context.Context, userID, tokenID, targetPathCI, key string) (*UploadSession, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, user_id, token_id, entry_id, target_path, total_size, client_mode,
		       expected_revision, create_only, force_conflict_copy, executable,
		       idempotency_key, chunk_hashes_json, uploaded_chunks_json, expires_at,
		       committed_rev_id, committed_entry_id, created_at
		FROM upload_sessions
		WHERE user_id = ? AND token_id = ? AND LOWER(target_path) = ? AND idempotency_key = ?
		ORDER BY created_at DESC LIMIT 1`, userID, tokenID, targetPathCI, key)
	return scanUploadSession(row)
}

// RecordUploadSessionChunk atomically upserts the chunk metadata and records the chunk on the session.
func (s *Store) RecordUploadSessionChunk(ctx context.Context, sessionID string, chunkIndex int, chunkHash string, chunkSize int64) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin record upload chunk: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowStr := formatTime(s.now())
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chunks (chunk_hash, size_bytes, created_at, gc_marked_at)
		VALUES (?, ?, ?, NULL)
		ON CONFLICT(chunk_hash) DO UPDATE SET gc_marked_at = NULL`,
		chunkHash, chunkSize, nowStr); err != nil {
		return fmt.Errorf("store: upsert chunk in session: %w", err)
	}

	var uploadedJSON, committedRevID string
	err = tx.QueryRowContext(ctx,
		`SELECT uploaded_chunks_json, committed_rev_id FROM upload_sessions WHERE id = ?`, sessionID).
		Scan(&uploadedJSON, &committedRevID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if committedRevID != "" {
		return ErrConflict
	}

	rawMap := map[string]UploadedChunk{}
	if err := json.Unmarshal([]byte(uploadedJSON), &rawMap); err != nil {
		return err
	}
	rawMap[strconv.Itoa(chunkIndex)] = UploadedChunk{Hash: chunkHash, Size: chunkSize}
	updatedRaw, err := json.Marshal(rawMap)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE upload_sessions SET uploaded_chunks_json = ? WHERE id = ?`, string(updatedRaw), sessionID); err != nil {
		return err
	}
	return tx.Commit()
}

// PreMergeRevision carries the incoming pre-merge revision data when committing a hub-side 3-way merge,
// ensuring both pre-merge revisions remain stored and restorable in version history.
type PreMergeRevision struct {
	BaseRevID       string
	WholeFileSHA256 string
	TotalSize       int64
	Chunks          []RevisionChunk
}

// CommitUploadParams carries verified metadata for atomically committing an upload session.
type CommitUploadParams struct {
	SessionID         string
	EntryID           string // optional logical entry_id for Delete vs Edit and Rename vs Edit
	TargetPathNFC     string
	TargetPathCI      string
	WholeFileSHA256   string
	TotalSize         int64
	MimeType          string
	AuthorType        string
	AuthorName        string
	DeviceName        string
	Chunks            []RevisionChunk
	ExpectedRevision  *int
	CreateOnly        bool
	ForceConflictCopy bool
	IsConflictCopy    bool // explicitly commit as conflict copy (e.g. failed/ineligible sync/mount 3-way merge)
	MergePreMerge     *PreMergeRevision
	Executable        *bool
	// ConflictCopyPathFn generates a unique conflict copy (pathNFC, pathCI) given an exists checker.
	ConflictCopyPathFn func(exists func(pathCI string) bool) (string, string)
}

// CommitUploadTransaction atomically commits a verified upload session, creating or updating the entry,
// inserting the revision and revision_chunks, recording a monotonic change row, and marking the session committed.
func (s *Store) CommitUploadTransaction(ctx context.Context, params CommitUploadParams) (*EntryWithRevision, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin commit upload: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Idempotency check inside the write transaction.
	var committedRevID, committedEntryID string
	err = tx.QueryRowContext(ctx,
		`SELECT committed_rev_id, committed_entry_id FROM upload_sessions WHERE id = ?`, params.SessionID).
		Scan(&committedRevID, &committedEntryID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if committedRevID != "" && committedEntryID != "" {
		entry, err := queryEntryByID(ctx, tx, committedEntryID)
		if err != nil {
			return nil, err
		}
		rev, err := queryRevisionByID(ctx, tx, committedRevID)
		if err != nil {
			return nil, err
		}
		return &EntryWithRevision{Entry: *entry, Revision: rev}, nil
	}

	now := s.now().UTC()
	nowStr := formatTime(now)

	// Ensure every referenced chunk exists and is cleared of any GC mark inside this transaction.
	for _, c := range params.Chunks {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chunks (chunk_hash, size_bytes, created_at, gc_marked_at)
			VALUES (?, ?, ?, NULL)
			ON CONFLICT(chunk_hash) DO UPDATE SET gc_marked_at = NULL`,
			c.ChunkHash, c.ChunkSize, nowStr); err != nil {
			return nil, fmt.Errorf("store: ensure chunk %s: %w", c.ChunkHash, err)
		}
	}
	if params.MergePreMerge != nil {
		for _, c := range params.MergePreMerge.Chunks {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO chunks (chunk_hash, size_bytes, created_at, gc_marked_at)
				VALUES (?, ?, ?, NULL)
				ON CONFLICT(chunk_hash) DO UPDATE SET gc_marked_at = NULL`,
				c.ChunkHash, c.ChunkSize, nowStr); err != nil {
				return nil, fmt.Errorf("store: ensure pre-merge chunk %s: %w", c.ChunkHash, err)
			}
		}
	}

	targetNFC := params.TargetPathNFC
	targetCI := params.TargetPathCI
	var existing *Entry
	resurrecting := false

	if params.EntryID != "" {
		byID, idErr := queryEntryByID(ctx, tx, params.EntryID)
		if idErr == nil {
			if byID.DeletedAt != nil {
				// Delete vs. Edit: edit wins -> resurrect entry at its path if unoccupied.
				if occupant, occErr := queryEntryByPathCI(ctx, tx, byID.PathCI); occErr == nil && occupant.ID != byID.ID {
					// Another live file now occupies the original path; commit as conflict copy.
					params.IsConflictCopy = true
					targetNFC = byID.PathNFC
					targetCI = byID.PathCI
				} else {
					existing = byID
					targetNFC = byID.PathNFC
					targetCI = byID.PathCI
					resurrecting = true
				}
			} else {
				// Rename vs. Edit: apply edit at entry's current (renamed) path.
				existing = byID
				targetNFC = byID.PathNFC
				targetCI = byID.PathCI
			}
		} else if !errors.Is(idErr, ErrNotFound) {
			return nil, idErr
		}
	}

	if existing == nil && !params.IsConflictCopy {
		existing, err = queryEntryByPathCI(ctx, tx, targetCI)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}

	var existingRev *Revision
	if existing != nil && existing.CurrentRevisionID != "" {
		existingRev, err = queryRevisionByID(ctx, tx, existing.CurrentRevisionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}

	if existing != nil && existing.IsDir {
		return nil, &RevisionConflictError{
			CurrentEntry: existing,
			Reason:       fmt.Sprintf("directory exists at %q", targetNFC),
		}
	}

	if params.CreateOnly && existing != nil {
		return nil, &RevisionConflictError{
			CurrentEntry:    existing,
			CurrentRevision: existingRev,
			Reason:          fmt.Sprintf("entry already exists at %q", targetNFC),
		}
	}

	createAsConflictCopy := false
	if params.IsConflictCopy && params.ConflictCopyPathFn != nil {
		createAsConflictCopy = true
		targetNFC, targetCI = params.ConflictCopyPathFn(func(candidateCI string) bool {
			_, qErr := queryEntryByPathCI(ctx, tx, candidateCI)
			return qErr == nil
		})
		existing = nil
		existingRev = nil
		resurrecting = false
	} else if params.ExpectedRevision != nil && params.MergePreMerge == nil {
		currentRevNum := 0
		if existingRev != nil {
			currentRevNum = existingRev.RevNum
		}
		if currentRevNum != *params.ExpectedRevision {
			if params.ForceConflictCopy && params.ConflictCopyPathFn != nil {
				createAsConflictCopy = true
				targetNFC, targetCI = params.ConflictCopyPathFn(func(candidateCI string) bool {
					_, qErr := queryEntryByPathCI(ctx, tx, candidateCI)
					return qErr == nil
				})
				existing = nil
				existingRev = nil
				resurrecting = false
			} else {
				return nil, &RevisionConflictError{
					CurrentEntry:    existing,
					CurrentRevision: existingRev,
					Reason:          fmt.Sprintf("expected revision %d, but current revision is %d", *params.ExpectedRevision, currentRevNum),
				}
			}
		}
	}

	parentID, err := s.ensureParentFoldersTx(ctx, tx, targetNFC, now)
	if err != nil {
		return nil, err
	}

	revID := uuid.NewString()
	var entry Entry
	var revNum int
	var parentRevID string
	var mergeParentRevID string
	eventType := "file_created"

	if existing == nil {
		entryID := uuid.NewString()
		revNum = 1
		execFlag := false
		if params.Executable != nil {
			execFlag = *params.Executable
		}
		if createAsConflictCopy {
			eventType = "conflict_created"
		}
		var parentVal any
		if parentID != "" {
			parentVal = parentID
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
			                     deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, 0, ?, NULL, ?, ?, NULL, ?, ?)`,
			entryID, parentVal, targetNFC, targetCI, revID, boolToInt(execFlag), boolToInt(createAsConflictCopy), nowStr, nowStr)
		if err != nil {
			if isUniqueConstraintErr(err) {
				return nil, ErrConflict
			}
			return nil, fmt.Errorf("store: insert entry: %w", err)
		}
		entry = Entry{
			ID:                entryID,
			ParentID:          parentID,
			PathNFC:           targetNFC,
			PathCI:            targetCI,
			IsDir:             false,
			CurrentRevisionID: revID,
			Executable:        execFlag,
			IsConflict:        createAsConflictCopy,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
	} else {
		eventType = "file_updated"
		entry = *existing
		var maxRev int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rev_num), 0) FROM revisions WHERE entry_id = ?`, entry.ID).Scan(&maxRev); err != nil {
			return nil, err
		}
		if existingRev != nil {
			parentRevID = existingRev.ID
		}
		if params.MergePreMerge != nil {
			// Insert incoming pre-merge revision first so BOTH pre-merge revisions remain restorable in history.
			preMergeRevID := uuid.NewString()
			preMergeRevNum := maxRev + 1
			var baseParentVal any
			if params.MergePreMerge.BaseRevID != "" {
				baseParentVal = params.MergePreMerge.BaseRevID
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO revisions (id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
				                       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at)
				VALUES (?, ?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?)`,
				preMergeRevID, entry.ID, preMergeRevNum, baseParentVal, params.MergePreMerge.TotalSize,
				params.MergePreMerge.WholeFileSHA256, params.MimeType, params.AuthorType, params.AuthorName, params.DeviceName, nowStr); err != nil {
				return nil, fmt.Errorf("store: insert pre-merge revision: %w", err)
			}
			for _, c := range params.MergePreMerge.Chunks {
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO revision_chunks (revision_id, chunk_index, chunk_hash, chunk_size)
					VALUES (?, ?, ?, ?)`, preMergeRevID, c.ChunkIndex, c.ChunkHash, c.ChunkSize); err != nil {
					return nil, fmt.Errorf("store: insert pre-merge revision chunk %d: %w", c.ChunkIndex, err)
				}
			}
			mergeParentRevID = preMergeRevID
			revNum = preMergeRevNum + 1
		} else {
			revNum = maxRev + 1
		}

		execFlag := existing.Executable
		if params.Executable != nil {
			execFlag = *params.Executable
		}
		var parentVal any
		if parentID != "" {
			parentVal = parentID
		}
		entry.ParentID = parentID
		entry.CurrentRevisionID = revID
		entry.Executable = execFlag
		entry.DeletedAt = nil
		entry.UpdatedAt = now
		if resurrecting {
			eventType = "file_restored"
			_, err = tx.ExecContext(ctx, `
				UPDATE entries SET parent_id = ?, current_revision_id = ?, deleted_at = NULL, executable = ?, updated_at = ?
				WHERE id = ?`,
				parentVal, revID, boolToInt(execFlag), nowStr, entry.ID)
		} else {
			_, err = tx.ExecContext(ctx, `
				UPDATE entries SET current_revision_id = ?, executable = ?, updated_at = ?
				WHERE id = ?`,
				revID, boolToInt(execFlag), nowStr, entry.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("store: update entry: %w", err)
		}
	}

	var parentRevVal, mergeParentRevVal any
	if parentRevID != "" {
		parentRevVal = parentRevID
	}
	if mergeParentRevID != "" {
		mergeParentRevVal = mergeParentRevID
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO revisions (id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
		                       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		revID, entry.ID, revNum, parentRevVal, mergeParentRevVal, params.TotalSize, params.WholeFileSHA256,
		params.MimeType, params.AuthorType, params.AuthorName, params.DeviceName, nowStr)
	if err != nil {
		return nil, fmt.Errorf("store: insert revision: %w", err)
	}

	for _, c := range params.Chunks {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO revision_chunks (revision_id, chunk_index, chunk_hash, chunk_size)
			VALUES (?, ?, ?, ?)`,
			revID, c.ChunkIndex, c.ChunkHash, c.ChunkSize); err != nil {
			return nil, fmt.Errorf("store: insert revision chunk %d: %w", c.ChunkIndex, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE upload_sessions SET committed_rev_id = ?, committed_entry_id = ? WHERE id = ?`,
		revID, entry.ID, params.SessionID); err != nil {
		return nil, fmt.Errorf("store: mark upload committed: %w", err)
	}

	// Synchronously index filename/path in FTS5 (content is indexed asynchronously by DriveService).
	if err := upsertFTSTx(ctx, tx, entry.ID, entry.PathNFC, ""); err != nil {
		return nil, err
	}

	changeRes, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		entry.ID, eventType, entry.PathNFC, revNum, nowStr)
	if err != nil {
		return nil, fmt.Errorf("store: insert commit change: %w", err)
	}
	changeID, _ := changeRes.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit upload tx: %w", err)
	}

	rev := &Revision{
		ID:               revID,
		EntryID:          entry.ID,
		RevNum:           revNum,
		ParentRevID:      parentRevID,
		MergeParentRevID: mergeParentRevID,
		SizeBytes:        params.TotalSize,
		SHA256:           params.WholeFileSHA256,
		MimeType:         params.MimeType,
		AuthorType:       params.AuthorType,
		AuthorName:       params.AuthorName,
		DeviceName:       params.DeviceName,
		CreatedAt:        now,
	}
	return &EntryWithRevision{
		Entry:    entry,
		Revision: rev,
		Change: &ChangeEvent{
			ChangeID:  changeID,
			EntryID:   entry.ID,
			EventType: eventType,
			PathNFC:   entry.PathNFC,
			RevNum:    revNum,
			CreatedAt: now,
		},
	}, nil
}

// UpdateEntryExecutable updates the executable metadata flag on a live file entry.
func (s *Store) UpdateEntryExecutable(ctx context.Context, entryID string, expectedRev *int, executable bool) (*EntryWithRevision, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	entry, err := queryEntryByID(ctx, tx, entryID)
	if err != nil {
		return nil, err
	}
	if entry.DeletedAt != nil {
		return nil, ErrNotFound
	}
	var rev *Revision
	if entry.CurrentRevisionID != "" {
		rev, err = queryRevisionByID(ctx, tx, entry.CurrentRevisionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	if expectedRev != nil {
		cur := 0
		if rev != nil {
			cur = rev.RevNum
		}
		if cur != *expectedRev {
			return nil, &RevisionConflictError{
				CurrentEntry:    entry,
				CurrentRevision: rev,
				Reason:          fmt.Sprintf("expected revision %d, but current revision is %d", *expectedRev, cur),
			}
		}
	}

	now := s.now().UTC()
	nowStr := formatTime(now)
	if _, err := tx.ExecContext(ctx,
		`UPDATE entries SET executable = ?, updated_at = ? WHERE id = ?`,
		boolToInt(executable), nowStr, entry.ID); err != nil {
		return nil, err
	}
	revNum := 0
	if rev != nil {
		revNum = rev.RevNum
	}
	changeRes, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, 'meta_updated', ?, ?, ?)`,
		entry.ID, entry.PathNFC, revNum, nowStr)
	if err != nil {
		return nil, err
	}
	changeID, _ := changeRes.LastInsertId()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	entry.Executable = executable
	entry.UpdatedAt = now
	return &EntryWithRevision{
		Entry:    *entry,
		Revision: rev,
		Change: &ChangeEvent{
			ChangeID:  changeID,
			EntryID:   entry.ID,
			EventType: "meta_updated",
			PathNFC:   entry.PathNFC,
			RevNum:    revNum,
			CreatedAt: now,
		},
	}, nil
}

// MoveEntry atomically moves a live file or directory to destPathNFC/destPathCI.
// Moving a conflict entry also resolves its conflict flag per spec.
func (s *Store) MoveEntry(ctx context.Context, entryID string, expectedRev *int, destPathNFC, destPathCI string) (*EntryWithRevision, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	entry, err := queryEntryByID(ctx, tx, entryID)
	if err != nil {
		return nil, err
	}
	if entry.DeletedAt != nil {
		return nil, ErrNotFound
	}
	var rev *Revision
	if entry.CurrentRevisionID != "" {
		rev, err = queryRevisionByID(ctx, tx, entry.CurrentRevisionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	if expectedRev != nil {
		cur := 0
		if rev != nil {
			cur = rev.RevNum
		}
		if cur != *expectedRev {
			return nil, &RevisionConflictError{
				CurrentEntry:    entry,
				CurrentRevision: rev,
				Reason:          fmt.Sprintf("expected revision %d, but current revision is %d", *expectedRev, cur),
			}
		}
	}

	// Check destination collision (allow case-only rename of the same entry).
	if destExisting, err := queryEntryByPathCI(ctx, tx, destPathCI); err == nil && destExisting.ID != entry.ID {
		var destRev *Revision
		if destExisting.CurrentRevisionID != "" {
			destRev, _ = queryRevisionByID(ctx, tx, destExisting.CurrentRevisionID)
		}
		return nil, &RevisionConflictError{
			CurrentEntry:    destExisting,
			CurrentRevision: destRev,
			Reason:          fmt.Sprintf("destination %q already exists", destPathNFC),
		}
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	now := s.now().UTC()
	nowStr := formatTime(now)
	newParentID, err := s.ensureParentFoldersTx(ctx, tx, destPathNFC, now)
	if err != nil {
		return nil, err
	}

	oldNFC := entry.PathNFC
	oldCI := entry.PathCI

	var parentVal any
	if newParentID != "" {
		parentVal = newParentID
	}
	var resolvedVal any
	if entry.IsConflict {
		resolvedVal = nowStr
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE entries
		SET parent_id = ?, path_nfc = ?, path_ci = ?, is_conflict = 0,
		    conflict_resolved_at = COALESCE(?, conflict_resolved_at), updated_at = ?
		WHERE id = ?`,
		parentVal, destPathNFC, destPathCI, resolvedVal, nowStr, entry.ID)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}

	if err := updateFTSPathTx(ctx, tx, entry.ID, destPathNFC); err != nil {
		return nil, err
	}

	// If moving a directory, update all live descendants' paths.
	if entry.IsDir {
		prefixCI := oldCI + "/"
		rows, err := tx.QueryContext(ctx, `
			SELECT id, path_nfc FROM entries
			WHERE deleted_at IS NULL AND path_ci LIKE ? ESCAPE '\'`,
			escapeLike(prefixCI)+"%")
		if err != nil {
			return nil, err
		}
		type childPath struct {
			id      string
			pathNFC string
		}
		var children []childPath
		for rows.Next() {
			var c childPath
			if err := rows.Scan(&c.id, &c.pathNFC); err != nil {
				_ = rows.Close()
				return nil, err
			}
			children = append(children, c)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}

		for _, c := range children {
			suffix := c.pathNFC[len(oldNFC):]
			newChildNFC := destPathNFC + suffix
			newChildCI := strings.ToLower(newChildNFC)
			if _, err := tx.ExecContext(ctx,
				`UPDATE entries SET path_nfc = ?, path_ci = ?, updated_at = ? WHERE id = ?`,
				newChildNFC, newChildCI, nowStr, c.id); err != nil {
				return nil, err
			}
			if err := updateFTSPathTx(ctx, tx, c.id, newChildNFC); err != nil {
				return nil, err
			}
		}
	}

	revNum := 0
	if rev != nil {
		revNum = rev.RevNum
	}
	changeRes, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, 'moved', ?, ?, ?)`,
		entry.ID, destPathNFC, revNum, nowStr)
	if err != nil {
		return nil, err
	}
	changeID, _ := changeRes.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	entry.ParentID = newParentID
	entry.PathNFC = destPathNFC
	entry.PathCI = destPathCI
	entry.IsConflict = false
	entry.UpdatedAt = now
	return &EntryWithRevision{
		Entry:    *entry,
		Revision: rev,
		Change: &ChangeEvent{
			ChangeID:  changeID,
			EntryID:   entry.ID,
			EventType: "moved",
			PathNFC:   destPathNFC,
			RevNum:    revNum,
			CreatedAt: now,
		},
	}, nil
}

// SoftDeleteEntry marks a live entry (and any live descendants if it is a directory) as deleted.
func (s *Store) SoftDeleteEntry(ctx context.Context, entryID string, expectedRev *int) (*EntryWithRevision, error) {
	return s.SoftDeleteEntryIfEmpty(ctx, entryID, expectedRev, false)
}

// SoftDeleteEntryIfEmpty marks a live entry as deleted inside a single write transaction.
// When ifEmpty is true and the entry is a directory, it atomically verifies inside the same
// SQLite write transaction that the directory has zero live descendants, returning RevisionConflictError
// if any concurrent child exists.
func (s *Store) SoftDeleteEntryIfEmpty(ctx context.Context, entryID string, expectedRev *int, ifEmpty bool) (*EntryWithRevision, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	entry, err := queryEntryByID(ctx, tx, entryID)
	if err != nil {
		return nil, err
	}
	if entry.DeletedAt != nil {
		return nil, ErrNotFound
	}
	var rev *Revision
	if entry.CurrentRevisionID != "" {
		rev, err = queryRevisionByID(ctx, tx, entry.CurrentRevisionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	if expectedRev != nil {
		cur := 0
		if rev != nil {
			cur = rev.RevNum
		}
		if cur != *expectedRev {
			return nil, &RevisionConflictError{
				CurrentEntry:    entry,
				CurrentRevision: rev,
				Reason:          fmt.Sprintf("expected revision %d, but current revision is %d", *expectedRev, cur),
			}
		}
	}

	if entry.IsDir && ifEmpty {
		prefixCI := entry.PathCI + "/"
		likePattern := escapeLike(prefixCI) + "%"
		var liveChildCount int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM entries
			WHERE deleted_at IS NULL AND path_ci LIKE ? ESCAPE '\'`, likePattern).Scan(&liveChildCount); err != nil {
			return nil, err
		}
		if liveChildCount > 0 {
			return nil, &RevisionConflictError{
				CurrentEntry: entry,
				Reason:       fmt.Sprintf("directory %q is not empty (%d live descendant(s))", entry.PathNFC, liveChildCount),
			}
		}
	}

	now := s.now().UTC()
	nowStr := formatTime(now)
	if _, err := tx.ExecContext(ctx, `
		UPDATE entries SET deleted_at = ?, is_conflict = 0, updated_at = ? WHERE id = ?`,
		nowStr, nowStr, entry.ID); err != nil {
		return nil, err
	}

	if err := deleteFTSTx(ctx, tx, entry.ID); err != nil {
		return nil, err
	}

	if entry.IsDir {
		prefixCI := entry.PathCI + "/"
		likePattern := escapeLike(prefixCI) + "%"
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM entries_fts
			WHERE rowid IN (
				SELECT fts_rowid FROM fts_rowid_map
				WHERE entry_id IN (SELECT id FROM entries WHERE deleted_at IS NULL AND path_ci LIKE ? ESCAPE '\')
			)`, likePattern); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM fts_rowid_map
			WHERE entry_id IN (SELECT id FROM entries WHERE deleted_at IS NULL AND path_ci LIKE ? ESCAPE '\')`,
			likePattern); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE entries SET deleted_at = ?, is_conflict = 0, updated_at = ?
			WHERE deleted_at IS NULL AND path_ci LIKE ? ESCAPE '\'`,
			nowStr, nowStr, likePattern); err != nil {
			return nil, err
		}
	}

	revNum := 0
	if rev != nil {
		revNum = rev.RevNum
	}
	changeRes, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, 'deleted', ?, ?, ?)`,
		entry.ID, entry.PathNFC, revNum, nowStr)
	if err != nil {
		return nil, err
	}
	changeID, _ := changeRes.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	entry.DeletedAt = &now
	entry.IsConflict = false
	entry.UpdatedAt = now
	return &EntryWithRevision{
		Entry:    *entry,
		Revision: rev,
		Change: &ChangeEvent{
			ChangeID:  changeID,
			EntryID:   entry.ID,
			EventType: "deleted",
			PathNFC:   entry.PathNFC,
			RevNum:    revNum,
			CreatedAt: now,
		},
	}, nil
}

// ListChanges returns monotonic change rows strictly after sinceID.
func (s *Store) ListChanges(ctx context.Context, sinceID int64, limit int) ([]ChangeEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT change_id, entry_id, event_type, path_nfc, rev_num, created_at
		FROM changes WHERE change_id > ? ORDER BY change_id ASC LIMIT ?`, sinceID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []ChangeEvent{}
	for rows.Next() {
		var c ChangeEvent
		var createdStr string
		if err := rows.Scan(&c.ChangeID, &c.EntryID, &c.EventType, &c.PathNFC, &c.RevNum, &createdStr); err != nil {
			return nil, err
		}
		if c.CreatedAt, err = parseTime(createdStr); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
