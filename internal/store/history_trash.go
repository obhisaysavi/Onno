package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// ListRevisions returns paginated revisions for entryID ordered newest-first (rev_num DESC).
// cursorRevNum is the exclusive upper bound (0 starts from latest).
func (s *Store) ListRevisions(ctx context.Context, entryID string, cursorRevNum, limit int) ([]Revision, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	var rows *sql.Rows
	var err error
	if cursorRevNum > 0 {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
			       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at
			FROM revisions
			WHERE entry_id = ? AND rev_num < ?
			ORDER BY rev_num DESC
			LIMIT ?`, entryID, cursorRevNum, limit+1)
	} else {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
			       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at
			FROM revisions
			WHERE entry_id = ?
			ORDER BY rev_num DESC
			LIMIT ?`, entryID, limit+1)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("store: list revisions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	revs := make([]Revision, 0, limit)
	nextCursor := 0
	for rows.Next() {
		r, err := scanRevision(rows)
		if err != nil {
			return nil, 0, err
		}
		if len(revs) == limit {
			nextCursor = revs[len(revs)-1].RevNum
			break
		}
		revs = append(revs, *r)
	}
	return revs, nextCursor, rows.Err()
}

// ListTrash returns paginated soft-deleted entries within allowedPrefixesCI (applied in SQL BEFORE LIMIT),
// ordered by deleted_at DESC, id DESC.
func (s *Store) ListTrash(ctx context.Context, allowedPrefixesCI []string, offset, limit int) ([]EntryWithRevision, bool, error) {
	if len(allowedPrefixesCI) == 0 {
		return []EntryWithRevision{}, false, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	permSQL, permArgs := buildPrefixPredicate("path_ci", allowedPrefixesCI)
	//nolint:gosec // permSQL uses static SQL predicates and bound ? placeholders only.
	sqlStr := fmt.Sprintf(`
		SELECT id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
		       deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at
		FROM entries
		WHERE deleted_at IS NOT NULL AND %s
		ORDER BY deleted_at DESC, id DESC
		LIMIT ? OFFSET ?`, permSQL)
	args := append(permArgs, limit+1, offset)

	rows, err := s.reader.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, false, fmt.Errorf("store: list trash: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]EntryWithRevision, 0, limit)
	hasMore := false
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, false, err
		}
		if len(out) == limit {
			hasMore = true
			break
		}
		out = append(out, EntryWithRevision{Entry: *e})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	for i := range out {
		if out[i].Entry.CurrentRevisionID != "" {
			rev, err := s.GetRevisionByID(ctx, out[i].Entry.CurrentRevisionID)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, false, err
			}
			out[i].Revision = rev
		}
	}
	return out, hasMore, nil
}

// RestoreParams configures restoring a historical revision or a trashed entry.
type RestoreParams struct {
	EntryID          string
	TargetRevision   int // 0 means restore latest revision (for trashed entries)
	ExpectedRevision *int
	TargetPathNFC    string // optional override path when restoring from trash
	TargetPathCI     string
	AuthorType       string
	AuthorName       string
	DeviceName       string
}

// RestoreEntryRevision restores a historical revision of a live file (creating a new revision non-destructively)
// OR restores a soft-deleted entry from trash (returning RevisionConflictError if a live entry occupies the target path).
func (s *Store) RestoreEntryRevision(ctx context.Context, params RestoreParams) (*EntryWithRevision, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin restore: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	entry, err := queryEntryByID(ctx, tx, params.EntryID)
	if err != nil {
		return nil, err
	}

	var curRev *Revision
	if entry.CurrentRevisionID != "" {
		curRev, err = queryRevisionByID(ctx, tx, entry.CurrentRevisionID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}

	now := s.now().UTC()
	nowStr := formatTime(now)

	isTrashed := entry.DeletedAt != nil
	destNFC := entry.PathNFC
	destCI := entry.PathCI
	if params.TargetPathNFC != "" {
		destNFC = params.TargetPathNFC
		destCI = params.TargetPathCI
	}

	if isTrashed {
		// Check whether a live entry already occupies the destination path.
		if occupant, err := queryEntryByPathCI(ctx, tx, destCI); err == nil {
			var occRev *Revision
			if occupant.CurrentRevisionID != "" {
				occRev, _ = queryRevisionByID(ctx, tx, occupant.CurrentRevisionID)
			}
			return nil, &RevisionConflictError{
				CurrentEntry:    occupant,
				CurrentRevision: occRev,
				Reason:          fmt.Sprintf("live entry already occupies %q; provide target_path to restore elsewhere", destNFC),
			}
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	} else {
		// Live file restore: enforce expected_revision.
		if params.ExpectedRevision != nil {
			curNum := 0
			if curRev != nil {
				curNum = curRev.RevNum
			}
			if curNum != *params.ExpectedRevision {
				return nil, &RevisionConflictError{
					CurrentEntry:    entry,
					CurrentRevision: curRev,
					Reason:          fmt.Sprintf("expected revision %d, but current revision is %d", *params.ExpectedRevision, curNum),
				}
			}
		}
	}

	// If restoring a trashed directory, simply clear deleted_at and ensure parent folders.
	if entry.IsDir {
		parentID, err := s.ensureParentFoldersTx(ctx, tx, destNFC, now)
		if err != nil {
			return nil, err
		}
		var parentVal any
		if parentID != "" {
			parentVal = parentID
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE entries SET parent_id = ?, path_nfc = ?, path_ci = ?, deleted_at = NULL, updated_at = ?
			WHERE id = ?`, parentVal, destNFC, destCI, nowStr, entry.ID); err != nil {
			return nil, err
		}
		if err := upsertFTSTx(ctx, tx, entry.ID, destNFC, ""); err != nil {
			return nil, err
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
			VALUES (?, 'folder_restored', ?, 0, ?)`, entry.ID, destNFC, nowStr)
		if err != nil {
			return nil, err
		}
		changeID, _ := res.LastInsertId()
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		entry.ParentID = parentID
		entry.PathNFC = destNFC
		entry.PathCI = destCI
		entry.DeletedAt = nil
		entry.UpdatedAt = now
		return &EntryWithRevision{
			Entry: *entry,
			Change: &ChangeEvent{
				ChangeID:  changeID,
				EntryID:   entry.ID,
				EventType: "folder_restored",
				PathNFC:   destNFC,
				RevNum:    0,
				CreatedAt: now,
			},
		}, nil
	}

	// File restore: locate the target revision to restore from.
	var targetRev *Revision
	if params.TargetRevision > 0 {
		row := tx.QueryRowContext(ctx, `
			SELECT id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
			       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at
			FROM revisions WHERE entry_id = ? AND rev_num = ?`, entry.ID, params.TargetRevision)
		targetRev, err = scanRevision(row)
		if err != nil {
			return nil, err
		}
	} else {
		if curRev == nil {
			return nil, ErrNotFound
		}
		targetRev = curRev
	}

	// Copy revision chunks from targetRev.
	chunkRows, err := tx.QueryContext(ctx, `
		SELECT chunk_index, chunk_hash, chunk_size
		FROM revision_chunks WHERE revision_id = ? ORDER BY chunk_index ASC`, targetRev.ID)
	if err != nil {
		return nil, err
	}
	var chunks []RevisionChunk
	for chunkRows.Next() {
		var c RevisionChunk
		if err := chunkRows.Scan(&c.ChunkIndex, &c.ChunkHash, &c.ChunkSize); err != nil {
			_ = chunkRows.Close()
			return nil, err
		}
		chunks = append(chunks, c)
	}
	_ = chunkRows.Close()
	if err := chunkRows.Err(); err != nil {
		return nil, err
	}

	// Compute next rev_num (max existing rev_num + 1).
	var maxRev int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rev_num), 0) FROM revisions WHERE entry_id = ?`, entry.ID).Scan(&maxRev); err != nil {
		return nil, err
	}
	newRevNum := maxRev + 1
	newRevID := uuid.NewString()

	parentID, err := s.ensureParentFoldersTx(ctx, tx, destNFC, now)
	if err != nil {
		return nil, err
	}
	var parentVal any
	if parentID != "" {
		parentVal = parentID
	}

	var parentRevVal any
	if curRev != nil {
		parentRevVal = curRev.ID
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO revisions (id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
		                       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at)
		VALUES (?, ?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?)`,
		newRevID, entry.ID, newRevNum, parentRevVal, targetRev.SizeBytes, targetRev.SHA256,
		targetRev.MimeType, params.AuthorType, params.AuthorName, params.DeviceName, nowStr); err != nil {
		return nil, fmt.Errorf("store: insert restored revision: %w", err)
	}

	for _, c := range chunks {
		if _, err := tx.ExecContext(ctx, `UPDATE chunks SET gc_marked_at = NULL WHERE chunk_hash = ?`, c.ChunkHash); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO revision_chunks (revision_id, chunk_index, chunk_hash, chunk_size)
			VALUES (?, ?, ?, ?)`, newRevID, c.ChunkIndex, c.ChunkHash, c.ChunkSize); err != nil {
			return nil, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE entries
		SET parent_id = ?, path_nfc = ?, path_ci = ?, current_revision_id = ?, deleted_at = NULL, updated_at = ?
		WHERE id = ?`, parentVal, destNFC, destCI, newRevID, nowStr, entry.ID); err != nil {
		if isUniqueConstraintErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}

	if err := upsertFTSTx(ctx, tx, entry.ID, destNFC, ""); err != nil {
		return nil, err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, 'file_restored', ?, ?, ?)`, entry.ID, destNFC, newRevNum, nowStr)
	if err != nil {
		return nil, err
	}
	changeID, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	entry.ParentID = parentID
	entry.PathNFC = destNFC
	entry.PathCI = destCI
	entry.CurrentRevisionID = newRevID
	entry.DeletedAt = nil
	entry.UpdatedAt = now
	newRev := &Revision{
		ID:          newRevID,
		EntryID:     entry.ID,
		RevNum:      newRevNum,
		ParentRevID: targetRev.ID,
		SizeBytes:   targetRev.SizeBytes,
		SHA256:      targetRev.SHA256,
		MimeType:    targetRev.MimeType,
		AuthorType:  params.AuthorType,
		AuthorName:  params.AuthorName,
		DeviceName:  params.DeviceName,
		CreatedAt:   now,
	}
	return &EntryWithRevision{
		Entry:    *entry,
		Revision: newRev,
		Change: &ChangeEvent{
			ChangeID:  changeID,
			EntryID:   entry.ID,
			EventType: "file_restored",
			PathNFC:   destNFC,
			RevNum:    newRevNum,
			CreatedAt: now,
		},
	}, nil
}

// PermanentDeleteTrashEntry permanently removes a single trashed entry (and its revisions/revision_chunks).
func (s *Store) PermanentDeleteTrashEntry(ctx context.Context, entryID string) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	entry, err := queryEntryByID(ctx, tx, entryID)
	if err != nil {
		return err
	}
	if entry.DeletedAt == nil {
		return fmt.Errorf("%w: entry is not in trash", ErrConflict)
	}
	if err := deleteFTSTx(ctx, tx, entry.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM entries WHERE id = ?`, entry.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// EmptyTrash permanently deletes all soft-deleted entries from trash and returns the number removed.
func (s *Store) EmptyTrash(ctx context.Context) (int64, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM entries_fts
		WHERE rowid IN (
			SELECT fts_rowid FROM fts_rowid_map
			WHERE entry_id IN (SELECT id FROM entries WHERE deleted_at IS NOT NULL)
		)`); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM fts_rowid_map
		WHERE entry_id IN (SELECT id FROM entries WHERE deleted_at IS NOT NULL)`); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM entries WHERE deleted_at IS NOT NULL`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// ListConflicts returns paginated unresolved conflict entries within allowedPrefixesCI (applied in SQL BEFORE LIMIT).
func (s *Store) ListConflicts(ctx context.Context, pathPrefixCI string, allowedPrefixesCI []string, cursorPathCI string, limit int) ([]EntryWithRevision, string, error) {
	if len(allowedPrefixesCI) == 0 {
		return []EntryWithRevision{}, "", nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	permSQL, permArgs := buildPrefixPredicate("path_ci", allowedPrefixesCI)
	whereParts := []string{
		"deleted_at IS NULL",
		"is_conflict = 1",
		"path_ci > ?",
		permSQL,
	}
	args := make([]any, 0, len(permArgs)+4)
	args = append(args, cursorPathCI)
	args = append(args, permArgs...)

	if pathPrefixCI != "" && pathPrefixCI != "/" {
		whereParts = append(whereParts, "(path_ci = ? OR path_ci LIKE ? ESCAPE '\\')")
		args = append(args, pathPrefixCI, escapeLike(pathPrefixCI+"/")+"%")
	}

	//nolint:gosec // whereParts contains only static SQL predicates and bound ? placeholders.
	sqlStr := fmt.Sprintf(`
		SELECT id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
		       deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at
		FROM entries
		WHERE %s
		ORDER BY path_ci ASC
		LIMIT ?`, strings.Join(whereParts, " AND "))
	args = append(args, limit+1)

	rows, err := s.reader.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, "", fmt.Errorf("store: list conflicts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]EntryWithRevision, 0, limit)
	nextCursor := ""
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, "", err
		}
		if len(out) == limit {
			nextCursor = out[len(out)-1].Entry.PathNFC
			break
		}
		out = append(out, EntryWithRevision{Entry: *e})
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	for i := range out {
		if out[i].Entry.CurrentRevisionID != "" {
			rev, err := s.GetRevisionByID(ctx, out[i].Entry.CurrentRevisionID)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, "", err
			}
			out[i].Revision = rev
		}
	}
	return out, nextCursor, nil
}

// ResolveConflict marks an unresolved conflict entry as resolved (is_conflict = 0, conflict_resolved_at = now).
func (s *Store) ResolveConflict(ctx context.Context, entryID string) (*EntryWithRevision, error) {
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

	now := s.now().UTC()
	nowStr := formatTime(now)
	if _, err := tx.ExecContext(ctx, `
		UPDATE entries SET is_conflict = 0, conflict_resolved_at = ?, updated_at = ?
		WHERE id = ?`, nowStr, nowStr, entry.ID); err != nil {
		return nil, err
	}
	revNum := 0
	if rev != nil {
		revNum = rev.RevNum
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, 'conflict_resolved', ?, ?, ?)`, entry.ID, entry.PathNFC, revNum, nowStr)
	if err != nil {
		return nil, err
	}
	changeID, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	entry.IsConflict = false
	entry.ConflictResolvedAt = &now
	entry.UpdatedAt = now
	return &EntryWithRevision{
		Entry:    *entry,
		Revision: rev,
		Change: &ChangeEvent{
			ChangeID:  changeID,
			EntryID:   entry.ID,
			EventType: "conflict_resolved",
			PathNFC:   entry.PathNFC,
			RevNum:    revNum,
			CreatedAt: now,
		},
	}, nil
}

// DuplicateEntryForRenameConflict creates a new entry at destPathNFC (using conflictPathFn ONLY if
// destPathCI is already occupied), copying the source entry's current revision and chunks, and flagging
// the new entry is_conflict = 1 (Rename vs. Rename in spec/03 §6).
func (s *Store) DuplicateEntryForRenameConflict(ctx context.Context, sourceEntryID, destPathNFC, destPathCI, authorType, authorName, deviceName string, conflictPathFn func(exists func(string) bool) (string, string)) (*EntryWithRevision, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	src, err := queryEntryByID(ctx, tx, sourceEntryID)
	if err != nil {
		return nil, err
	}
	if src.DeletedAt != nil || src.IsDir {
		return nil, ErrConflict
	}
	srcRev, err := queryRevisionByID(ctx, tx, src.CurrentRevisionID)
	if err != nil {
		return nil, err
	}

	chunkRows, err := tx.QueryContext(ctx, `
		SELECT chunk_index, chunk_hash, chunk_size
		FROM revision_chunks WHERE revision_id = ? ORDER BY chunk_index ASC`, srcRev.ID)
	if err != nil {
		return nil, err
	}
	var chunks []RevisionChunk
	for chunkRows.Next() {
		var c RevisionChunk
		if err := chunkRows.Scan(&c.ChunkIndex, &c.ChunkHash, &c.ChunkSize); err != nil {
			_ = chunkRows.Close()
			return nil, err
		}
		chunks = append(chunks, c)
	}
	_ = chunkRows.Close()
	if err := chunkRows.Err(); err != nil {
		return nil, err
	}

	targetNFC := destPathNFC
	targetCI := destPathCI
	if _, err := queryEntryByPathCI(ctx, tx, targetCI); err == nil {
		if conflictPathFn != nil {
			targetNFC, targetCI = conflictPathFn(func(candCI string) bool {
				_, qErr := queryEntryByPathCI(ctx, tx, candCI)
				return qErr == nil
			})
		} else {
			return nil, ErrConflict
		}
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	now := s.now().UTC()
	nowStr := formatTime(now)
	parentID, err := s.ensureParentFoldersTx(ctx, tx, targetNFC, now)
	if err != nil {
		return nil, err
	}

	newEntryID := uuid.NewString()
	newRevID := uuid.NewString()
	var parentVal any
	if parentID != "" {
		parentVal = parentID
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, current_revision_id,
		                     deleted_at, executable, is_conflict, conflict_resolved_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, ?, NULL, ?, 1, NULL, ?, ?)`,
		newEntryID, parentVal, targetNFC, targetCI, newRevID, boolToInt(src.Executable), nowStr, nowStr); err != nil {
		if isUniqueConstraintErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO revisions (id, entry_id, rev_num, parent_rev_id, merge_parent_rev_id,
		                       size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at)
		VALUES (?, ?, 1, ?, NULL, ?, ?, ?, ?, ?, ?, ?)`,
		newRevID, newEntryID, srcRev.ID, srcRev.SizeBytes, srcRev.SHA256,
		srcRev.MimeType, authorType, authorName, deviceName, nowStr); err != nil {
		return nil, err
	}

	for _, c := range chunks {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO revision_chunks (revision_id, chunk_index, chunk_hash, chunk_size)
			VALUES (?, ?, ?, ?)`, newRevID, c.ChunkIndex, c.ChunkHash, c.ChunkSize); err != nil {
			return nil, err
		}
	}

	if err := upsertFTSTx(ctx, tx, newEntryID, targetNFC, ""); err != nil {
		return nil, err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO changes (entry_id, event_type, path_nfc, rev_num, created_at)
		VALUES (?, 'conflict_created', ?, 1, ?)`, newEntryID, targetNFC, nowStr)
	if err != nil {
		return nil, err
	}
	changeID, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	newEntry := Entry{
		ID:                newEntryID,
		ParentID:          parentID,
		PathNFC:           targetNFC,
		PathCI:            targetCI,
		IsDir:             false,
		CurrentRevisionID: newRevID,
		Executable:        src.Executable,
		IsConflict:        true,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	newRev := &Revision{
		ID:          newRevID,
		EntryID:     newEntryID,
		RevNum:      1,
		ParentRevID: srcRev.ID,
		SizeBytes:   srcRev.SizeBytes,
		SHA256:      srcRev.SHA256,
		MimeType:    srcRev.MimeType,
		AuthorType:  authorType,
		AuthorName:  authorName,
		DeviceName:  deviceName,
		CreatedAt:   now,
	}
	return &EntryWithRevision{
		Entry:    newEntry,
		Revision: newRev,
		Change: &ChangeEvent{
			ChangeID:  changeID,
			EntryID:   newEntryID,
			EventType: "conflict_created",
			PathNFC:   targetNFC,
			RevNum:    1,
			CreatedAt: now,
		},
	}, nil
}

// CheckChangesCursor validates (sinceID, instanceID) against the hub's current instance_id and
// retained changes watermark. Returns ErrResyncRequired if instance_id mismatches or sinceID
// is older than pruned changes.
func (s *Store) CheckChangesCursor(ctx context.Context, sinceID int64, instanceID string) (currentInstanceID string, latestChangeID int64, err error) {
	meta, err := s.GetHubMeta(ctx)
	if err != nil {
		return "", 0, err
	}
	if instanceID != "" && instanceID != meta.InstanceID {
		return meta.InstanceID, 0, ErrResyncRequired
	}

	var prunedThrough int64
	if err := s.reader.QueryRowContext(ctx, `SELECT COALESCE(changes_pruned_through_id, 0) FROM gc_state WHERE id = 1`).Scan(&prunedThrough); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return meta.InstanceID, 0, err
	}
	if sinceID < prunedThrough {
		return meta.InstanceID, 0, ErrResyncRequired
	}

	if err := s.reader.QueryRowContext(ctx, `SELECT COALESCE(MAX(change_id), 0) FROM changes`).Scan(&latestChangeID); err != nil {
		return meta.InstanceID, 0, err
	}
	if prunedThrough > latestChangeID {
		latestChangeID = prunedThrough
	}
	return meta.InstanceID, latestChangeID, nil
}
