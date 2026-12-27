package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// RetentionStats summarizes what a retention pass removed.
type RetentionStats struct {
	PrunedRevisions      int64
	PrunedTrashEntries   int64
	PrunedChanges        int64
	ExpiredUploadSession int64
}

// ChunkMeta describes a content-addressed chunk recorded in the store.
type ChunkMeta struct {
	ChunkHash string `json:"chunk_hash"`
	SizeBytes int64  `json:"size_bytes"`
}

// RevisionWithChunks pairs a revision's expected SHA-256 with its ordered chunk list (for restore verification).
type RevisionWithChunks struct {
	RevisionID string
	EntryID    string
	RevNum     int
	SHA256     string
	SizeBytes  int64
	Chunks     []RevisionChunk
}

// RunRetention deletes expired non-current revisions, expired trash entries, expired changes rows
// (> retentionDays), and expired abandoned upload sessions. A file's current live revision is NEVER pruned.
func (s *Store) RunRetention(ctx context.Context, retentionDays int) (RetentionStats, error) {
	if retentionDays <= 0 {
		retentionDays = 90
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return RetentionStats{}, fmt.Errorf("store: begin retention: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := s.now().UTC()
	nowStr := formatTime(now)
	cutoffStr := formatTime(now.Add(-time.Duration(retentionDays) * 24 * time.Hour))

	var stats RetentionStats

	// 1. Prune expired non-current revisions (never prune any live entry's current_revision_id).
	res, err := tx.ExecContext(ctx, `
		DELETE FROM revisions
		WHERE created_at < ?
		  AND id NOT IN (
			SELECT current_revision_id FROM entries
			WHERE current_revision_id IS NOT NULL AND deleted_at IS NULL
		  )`, cutoffStr)
	if err != nil {
		return RetentionStats{}, fmt.Errorf("store: prune revisions: %w", err)
	}
	stats.PrunedRevisions, _ = res.RowsAffected()

	// 2. Prune expired trash entries (and remove their FTS rows + rowid map).
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM entries_fts
		WHERE rowid IN (
			SELECT fts_rowid FROM fts_rowid_map
			WHERE entry_id IN (SELECT id FROM entries WHERE deleted_at IS NOT NULL AND deleted_at < ?)
		)`, cutoffStr); err != nil {
		return RetentionStats{}, fmt.Errorf("store: prune trash fts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM fts_rowid_map
		WHERE entry_id IN (SELECT id FROM entries WHERE deleted_at IS NOT NULL AND deleted_at < ?)`, cutoffStr); err != nil {
		return RetentionStats{}, fmt.Errorf("store: prune trash fts map: %w", err)
	}
	res, err = tx.ExecContext(ctx, `DELETE FROM entries WHERE deleted_at IS NOT NULL AND deleted_at < ?`, cutoffStr)
	if err != nil {
		return RetentionStats{}, fmt.Errorf("store: prune trash entries: %w", err)
	}
	stats.PrunedTrashEntries, _ = res.RowsAffected()

	// 3. Prune expired changes rows and advance gc_state.changes_pruned_through_id.
	var maxPrunedChangeID int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(change_id), 0) FROM changes WHERE created_at < ?`, cutoffStr).Scan(&maxPrunedChangeID); err != nil {
		return RetentionStats{}, fmt.Errorf("store: max pruned change_id: %w", err)
	}
	if maxPrunedChangeID > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE gc_state
			SET changes_pruned_through_id = MAX(changes_pruned_through_id, ?)
			WHERE id = 1`, maxPrunedChangeID); err != nil {
			return RetentionStats{}, fmt.Errorf("store: update pruned change watermark: %w", err)
		}
		res, err = tx.ExecContext(ctx, `DELETE FROM changes WHERE created_at < ?`, cutoffStr)
		if err != nil {
			return RetentionStats{}, fmt.Errorf("store: prune changes: %w", err)
		}
		stats.PrunedChanges, _ = res.RowsAffected()
	}

	// 4. Delete expired abandoned upload sessions (> 24h TTL).
	res, err = tx.ExecContext(ctx, `
		DELETE FROM upload_sessions
		WHERE committed_rev_id = '' AND expires_at <= ?`, nowStr)
	if err != nil {
		return RetentionStats{}, fmt.Errorf("store: expire upload sessions: %w", err)
	}
	stats.ExpiredUploadSession, _ = res.RowsAffected()

	if err := tx.Commit(); err != nil {
		return RetentionStats{}, err
	}
	return stats, nil
}

func activeUploadSessionChunkSetTx(ctx context.Context, tx *sql.Tx, nowStr string) (map[string]struct{}, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT chunk_hashes_json, uploaded_chunks_json
		FROM upload_sessions
		WHERE committed_rev_id = '' AND expires_at > ?`, nowStr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	referenced := make(map[string]struct{})
	for rows.Next() {
		var hashesJSON, uploadedJSON string
		if err := rows.Scan(&hashesJSON, &uploadedJSON); err != nil {
			return nil, err
		}
		var hashes []string
		if err := json.Unmarshal([]byte(hashesJSON), &hashes); err == nil {
			for _, h := range hashes {
				if h != "" {
					referenced[h] = struct{}{}
				}
			}
		}
		uploaded := map[string]UploadedChunk{}
		if err := json.Unmarshal([]byte(uploadedJSON), &uploaded); err == nil {
			for _, uc := range uploaded {
				if uc.Hash != "" {
					referenced[uc.Hash] = struct{}{}
				}
			}
		}
	}
	return referenced, rows.Err()
}

// MarkUnreferencedChunks marks chunks not referenced by any revision_chunks row or active upload session.
func (s *Store) MarkUnreferencedChunks(ctx context.Context) (int, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin mark chunks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowStr := formatTime(s.now().UTC())
	activeChunks, err := activeUploadSessionChunkSetTx(ctx, tx, nowStr)
	if err != nil {
		return 0, err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT c.chunk_hash
		FROM chunks c
		WHERE c.gc_marked_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM revision_chunks rc WHERE rc.chunk_hash = c.chunk_hash)`)
	if err != nil {
		return 0, fmt.Errorf("store: query unreferenced chunks: %w", err)
	}
	var candidates []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if _, inUpload := activeChunks[h]; !inUpload {
			candidates = append(candidates, h)
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	marked := 0
	for _, h := range candidates {
		if _, err := tx.ExecContext(ctx, `UPDATE chunks SET gc_marked_at = ? WHERE chunk_hash = ?`, nowStr, h); err != nil {
			return 0, err
		}
		marked++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return marked, nil
}

// SweepMarkedChunks deletes chunks marked at least gracePeriod ago (default 24h).
// For each candidate chunk, it rechecks INSIDE the SQLite write transaction that no revision_chunks
// or active upload_sessions row references the chunk before deleting the DB row and calling deleteBlob.
func (s *Store) SweepMarkedChunks(ctx context.Context, gracePeriod time.Duration, deleteBlob func(chunkHash string) error) (int, error) {
	if gracePeriod < 0 {
		gracePeriod = 24 * time.Hour
	}
	now := s.now().UTC()
	graceCutoffStr := formatTime(now.Add(-gracePeriod))

	rows, err := s.reader.QueryContext(ctx, `
		SELECT chunk_hash FROM chunks
		WHERE gc_marked_at IS NOT NULL AND gc_marked_at <= ?`, graceCutoffStr)
	if err != nil {
		return 0, fmt.Errorf("store: list sweep candidates: %w", err)
	}
	var candidates []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			_ = rows.Close()
			return 0, err
		}
		candidates = append(candidates, h)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	swept := 0
	for _, h := range candidates {
		deleted, err := s.sweepSingleChunkTx(ctx, h, graceCutoffStr)
		if err != nil {
			return swept, err
		}
		if deleted {
			if deleteBlob != nil {
				if err := deleteBlob(h); err != nil {
					return swept, fmt.Errorf("store: unlink swept blob %s: %w", h, err)
				}
			}
			swept++
		}
	}
	return swept, nil
}

func (s *Store) sweepSingleChunkTx(ctx context.Context, chunkHash, graceCutoffStr string) (bool, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	// Recheck inside the write transaction: still marked past grace period?
	var markedAt sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT gc_marked_at FROM chunks WHERE chunk_hash = ?`, chunkHash).Scan(&markedAt)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !markedAt.Valid || markedAt.String == "" || markedAt.String > graceCutoffStr {
		return false, nil
	}

	// Recheck revision_chunks reference inside the write transaction.
	var revCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM revision_chunks WHERE chunk_hash = ?`, chunkHash).Scan(&revCount); err != nil {
		return false, err
	}
	if revCount > 0 {
		_, _ = tx.ExecContext(ctx, `UPDATE chunks SET gc_marked_at = NULL WHERE chunk_hash = ?`, chunkHash)
		return false, tx.Commit()
	}

	// Recheck active upload_sessions reference inside the write transaction.
	nowStr := formatTime(s.now().UTC())
	activeChunks, err := activeUploadSessionChunkSetTx(ctx, tx, nowStr)
	if err != nil {
		return false, err
	}
	if _, inUpload := activeChunks[chunkHash]; inUpload {
		_, _ = tx.ExecContext(ctx, `UPDATE chunks SET gc_marked_at = NULL WHERE chunk_hash = ?`, chunkHash)
		return false, tx.Commit()
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM chunks WHERE chunk_hash = ?`, chunkHash); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ListAllReferencedChunks returns every distinct chunk referenced by any revision in the database.
func (s *Store) ListAllReferencedChunks(ctx context.Context) ([]ChunkMeta, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT DISTINCT c.chunk_hash, c.size_bytes
		FROM chunks c
		JOIN revision_chunks rc ON rc.chunk_hash = c.chunk_hash
		ORDER BY c.chunk_hash ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list referenced chunks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []ChunkMeta{}
	for rows.Next() {
		var cm ChunkMeta
		if err := rows.Scan(&cm.ChunkHash, &cm.SizeBytes); err != nil {
			return nil, err
		}
		out = append(out, cm)
	}
	return out, rows.Err()
}

// ListAllRevisionsWithChunks returns all revisions and their ordered chunk lists for integrity verification.
func (s *Store) ListAllRevisionsWithChunks(ctx context.Context) ([]RevisionWithChunks, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, entry_id, rev_num, sha256, size_bytes
		FROM revisions
		ORDER BY entry_id ASC, rev_num ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list revisions for verify: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []RevisionWithChunks{}
	for rows.Next() {
		var r RevisionWithChunks
		if err := rows.Scan(&r.RevisionID, &r.EntryID, &r.RevNum, &r.SHA256, &r.SizeBytes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		chunks, err := s.GetRevisionChunks(ctx, out[i].RevisionID)
		if err != nil {
			return nil, err
		}
		out[i].Chunks = chunks
	}
	return out, nil
}
