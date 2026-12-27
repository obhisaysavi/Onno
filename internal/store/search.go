package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// SearchHit pairs a matching live entry (and current revision) with an optional snippet.
type SearchHit struct {
	Entry    Entry
	Revision *Revision
	Snippet  string
}

func upsertFTSTx(ctx context.Context, tx *sql.Tx, entryID, pathNFC, content string) error {
	var oldRowID int64
	err := tx.QueryRowContext(ctx, `SELECT fts_rowid FROM fts_rowid_map WHERE entry_id = ?`, entryID).Scan(&oldRowID)
	if err == nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entries_fts WHERE rowid = ?`, oldRowID); err != nil {
			return fmt.Errorf("store: delete old fts row: %w", err)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: lookup fts rowid: %w", err)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO entries_fts (entry_id, path_nfc, content) VALUES (?, ?, ?)`,
		entryID, pathNFC, content)
	if err != nil {
		return fmt.Errorf("store: insert fts row: %w", err)
	}
	newRowID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store: fts last insert id: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO fts_rowid_map (entry_id, fts_rowid) VALUES (?, ?)`, entryID, newRowID); err != nil {
		return fmt.Errorf("store: upsert fts rowid map: %w", err)
	}
	return nil
}

func updateFTSPathTx(ctx context.Context, tx *sql.Tx, entryID, newPathNFC string) error {
	var existingContent string
	var oldRowID int64
	err := tx.QueryRowContext(ctx, `SELECT fts_rowid FROM fts_rowid_map WHERE entry_id = ?`, entryID).Scan(&oldRowID)
	if err == nil {
		err = tx.QueryRowContext(ctx, `SELECT content FROM entries_fts WHERE rowid = ?`, oldRowID).Scan(&existingContent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: read existing fts content: %w", err)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: lookup fts rowid: %w", err)
	}
	return upsertFTSTx(ctx, tx, entryID, newPathNFC, existingContent)
}

func deleteFTSTx(ctx context.Context, tx *sql.Tx, entryID string) error {
	var oldRowID int64
	err := tx.QueryRowContext(ctx, `SELECT fts_rowid FROM fts_rowid_map WHERE entry_id = ?`, entryID).Scan(&oldRowID)
	if err == nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entries_fts WHERE rowid = ?`, oldRowID); err != nil {
			return fmt.Errorf("store: delete fts row: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM fts_rowid_map WHERE entry_id = ?`, entryID); err != nil {
			return fmt.Errorf("store: delete fts rowid map: %w", err)
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: lookup fts rowid: %w", err)
	}
	return nil
}

// UpsertFTSContent updates the FTS5 index row for an existing live entry with its extracted text content.
// If the entry has been deleted in the meantime, it removes the FTS row instead.
func (s *Store) UpsertFTSContent(ctx context.Context, entryID, content string) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin upsert fts content: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	entry, err := queryEntryByID(ctx, tx, entryID)
	if errors.Is(err, ErrNotFound) || (err == nil && entry.DeletedAt != nil) {
		if err := deleteFTSTx(ctx, tx, entryID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if err := upsertFTSTx(ctx, tx, entry.ID, entry.PathNFC, content); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertFTSFilename synchronously indexes a live entry's filename/path (leaving content empty or preserved).
func (s *Store) UpsertFTSFilename(ctx context.Context, entryID, pathNFC string) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin upsert fts filename: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := updateFTSPathTx(ctx, tx, entryID, pathNFC); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteFTS removes an entry from the FTS5 index.
func (s *Store) DeleteFTS(ctx context.Context, entryID string) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete fts: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteFTSTx(ctx, tx, entryID); err != nil {
		return err
	}
	return tx.Commit()
}

func buildPrefixPredicate(col string, prefixesCI []string) (string, []any) {
	if len(prefixesCI) == 0 {
		return "1 = 0", nil
	}
	for _, p := range prefixesCI {
		if p == "/" {
			return "1 = 1", nil
		}
	}
	parts := make([]string, 0, len(prefixesCI))
	args := make([]any, 0, len(prefixesCI)*2)
	for _, p := range prefixesCI {
		parts = append(parts, fmt.Sprintf("(%s = ? OR %s LIKE ? ESCAPE '\\')", col, col))
		args = append(args, p, escapeLike(p+"/")+"%")
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// SearchEntries performs a permission-aware FTS5 trigram search over filenames and indexed UTF-8 content.
// Folder permission predicates (allowedPrefixesCI) are applied in SQL WHERE BEFORE LIMIT/OFFSET so
// restricted files never leak via result counts or short pages.
func (s *Store) SearchEntries(ctx context.Context, query, pathPrefixCI string, allowedPrefixesCI []string, offset, limit int) ([]SearchHit, bool, error) {
	query = strings.TrimSpace(query)
	if query == "" || len(allowedPrefixesCI) == 0 {
		return []SearchHit{}, false, nil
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

	permSQL, permArgs := buildPrefixPredicate("e.path_ci", allowedPrefixesCI)
	var whereParts []string
	var args []any

	useFTS := utf8.RuneCountInString(query) >= 3
	var selectSnippet string
	var orderBy string

	if useFTS {
		ftsQuery := `"` + strings.ReplaceAll(query, `"`, `""`) + `"`
		whereParts = append(whereParts, "entries_fts MATCH ?")
		args = append(args, ftsQuery)
		selectSnippet = "snippet(entries_fts, 2, '[', ']', '...', 16)"
		orderBy = "bm25(entries_fts, 0.0, 2.0, 1.0), e.path_ci ASC"
	} else {
		likePattern := "%" + escapeLike(strings.ToLower(query)) + "%"
		whereParts = append(whereParts, "(e.path_ci LIKE ? ESCAPE '\\' OR LOWER(entries_fts.content) LIKE ? ESCAPE '\\')")
		args = append(args, likePattern, likePattern)
		selectSnippet = "''"
		orderBy = "e.path_ci ASC"
	}

	whereParts = append(whereParts, "e.deleted_at IS NULL")
	whereParts = append(whereParts, permSQL)
	args = append(args, permArgs...)

	if pathPrefixCI != "" && pathPrefixCI != "/" {
		whereParts = append(whereParts, "(e.path_ci = ? OR e.path_ci LIKE ? ESCAPE '\\')")
		args = append(args, pathPrefixCI, escapeLike(pathPrefixCI+"/")+"%")
	}

	//nolint:gosec // selectSnippet, whereParts, and orderBy use static SQL fragments and bound ? placeholders only.
	sqlStr := fmt.Sprintf(`
		SELECT e.id, e.parent_id, e.path_nfc, e.path_ci, e.is_dir, e.current_revision_id,
		       e.deleted_at, e.executable, e.is_conflict, e.conflict_resolved_at, e.created_at, e.updated_at,
		       %s
		FROM entries_fts
		JOIN entries e ON e.id = entries_fts.entry_id
		WHERE %s
		ORDER BY %s
		LIMIT ? OFFSET ?`, selectSnippet, strings.Join(whereParts, " AND "), orderBy)
	args = append(args, limit+1, offset)

	rows, err := s.reader.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, false, fmt.Errorf("store: search entries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	hits := make([]SearchHit, 0, limit)
	hasMore := false
	for rows.Next() {
		var e Entry
		var parentID, curRevID, deletedAt, conflictResolvedAt sql.NullString
		var isDir, executable, isConflict int
		var createdStr, updatedStr string
		var snip sql.NullString
		if err := rows.Scan(
			&e.ID, &parentID, &e.PathNFC, &e.PathCI, &isDir, &curRevID,
			&deletedAt, &executable, &isConflict, &conflictResolvedAt, &createdStr, &updatedStr,
			&snip,
		); err != nil {
			return nil, false, err
		}
		if len(hits) == limit {
			hasMore = true
			break
		}
		e.ParentID = parentID.String
		e.CurrentRevisionID = curRevID.String
		e.IsDir = isDir != 0
		e.Executable = executable != 0
		e.IsConflict = isConflict != 0
		if e.DeletedAt, err = parseNullTime(deletedAt); err != nil {
			return nil, false, err
		}
		if e.ConflictResolvedAt, err = parseNullTime(conflictResolvedAt); err != nil {
			return nil, false, err
		}
		if e.CreatedAt, err = parseTime(createdStr); err != nil {
			return nil, false, err
		}
		if e.UpdatedAt, err = parseTime(updatedStr); err != nil {
			return nil, false, err
		}
		hits = append(hits, SearchHit{
			Entry:   e,
			Snippet: snip.String,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	for i := range hits {
		if hits[i].Entry.CurrentRevisionID != "" {
			rev, err := s.GetRevisionByID(ctx, hits[i].Entry.CurrentRevisionID)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, false, err
			}
			hits[i].Revision = rev
		}
	}
	return hits, hasMore, nil
}
