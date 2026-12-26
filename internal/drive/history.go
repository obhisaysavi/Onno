package drive

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
)

// ErrResyncRequired is returned when a client's instance_id mismatches or since cursor is older than retained changes.
var ErrResyncRequired = store.ErrResyncRequired

// RevisionMeta represents a single revision in file history.
type RevisionMeta struct {
	ID               string    `json:"id"`
	EntryID          string    `json:"entry_id"`
	Revision         int       `json:"revision"`
	ParentRevID      string    `json:"parent_rev_id,omitempty"`
	MergeParentRevID string    `json:"merge_parent_rev_id,omitempty"`
	Size             int64     `json:"size"`
	SHA256           string    `json:"sha256"`
	MimeType         string    `json:"mime_type"`
	AuthorType       string    `json:"author_type"`
	AuthorName       string    `json:"author_name"`
	DeviceName       string    `json:"device_name,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// HistoryResult is a paginated list of revisions for an entry.
type HistoryResult struct {
	EntryID    string         `json:"entry_id"`
	PathNFC    string         `json:"path_nfc"`
	Revisions  []RevisionMeta `json:"revisions"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// RestoreFileRequest restores a historical revision or a trashed file.
type RestoreFileRequest struct {
	EntryID           string `json:"entry_id,omitempty"`
	Path              string `json:"path,omitempty"`
	TargetRevision    int    `json:"target_revision,omitempty"`
	ExpectedRevision  *int   `json:"expected_revision,omitempty"`
	TargetPath        string `json:"target_path,omitempty"`
	ForceConflictCopy bool   `json:"force_conflict_copy,omitempty"`
}

// TrashEntry represents a soft-deleted entry in trash.
type TrashEntry struct {
	EntryMeta
	DeletedAt time.Time `json:"deleted_at"`
}

// TrashListResult is a paginated list of trashed entries.
type TrashListResult struct {
	Entries    []TrashEntry `json:"entries"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

// ConflictListResult is a paginated list of unresolved conflict entries.
type ConflictListResult struct {
	Entries    []EntryMeta `json:"entries"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// SearchResultItem represents a single FTS5 search hit.
type SearchResultItem struct {
	EntryMeta
	Snippet string `json:"snippet,omitempty"`
}

// SearchResult is a paginated FTS5 search response.
type SearchResult struct {
	Query      string             `json:"query"`
	Results    []SearchResultItem `json:"results"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

// ChangesResult is the response from GET /api/v1/changes.
type ChangesResult struct {
	InstanceID     string              `json:"instance_id"`
	LatestChangeID int64               `json:"latest_change_id"`
	Changes        []store.ChangeEvent `json:"changes"`
	HasMore        bool                `json:"has_more"`
}

// GCResult summarizes a complete retention + mark + sweep garbage collection run.
type GCResult struct {
	Retention    store.RetentionStats
	MarkedChunks int
	SweptChunks  int
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultListLimit
	}
	if limit > maxListLimit {
		return maxListLimit
	}
	return limit
}

// GetHistory returns paginated revision history for a live or trashed entry.
func (s *Service) GetHistory(ctx context.Context, p *auth.Principal, rawPath, entryID, cursor string, limit int, ip string) (*HistoryResult, error) {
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

	var cursorRev int
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
		}
		cursorRev = n
	}
	limit = clampLimit(limit)

	revs, nextCur, err := s.store.ListRevisions(ctx, ewr.Entry.ID, cursorRev, limit)
	if err != nil {
		return nil, err
	}
	items := make([]RevisionMeta, 0, len(revs))
	for _, r := range revs {
		items = append(items, RevisionMeta{
			ID:               r.ID,
			EntryID:          r.EntryID,
			Revision:         r.RevNum,
			ParentRevID:      r.ParentRevID,
			MergeParentRevID: r.MergeParentRevID,
			Size:             r.SizeBytes,
			SHA256:           r.SHA256,
			MimeType:         r.MimeType,
			AuthorType:       r.AuthorType,
			AuthorName:       r.AuthorName,
			DeviceName:       r.DeviceName,
			CreatedAt:        r.CreatedAt,
		})
	}
	res := &HistoryResult{
		EntryID:   ewr.Entry.ID,
		PathNFC:   ewr.Entry.PathNFC,
		Revisions: items,
	}
	if nextCur > 0 {
		res.NextCursor = strconv.Itoa(nextCur)
	}
	return res, nil
}

// RestoreFile restores a historical revision of a live file or restores a trashed file.
// Rejects force_conflict_copy per spec/03 §6.
func (s *Service) RestoreFile(ctx context.Context, p *auth.Principal, req RestoreFileRequest, ip string) (*EntryMeta, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	if req.ForceConflictCopy {
		return nil, fmt.Errorf("%w: force_conflict_copy is not permitted on restore", ErrInvalidRequest)
	}

	ewr, err := s.resolveEntry(ctx, req.Path, req.EntryID)
	if err != nil {
		return nil, err
	}
	if err := s.auth.AuthorizePath(ctx, p, ewr.Entry.PathNFC, store.ModeWrite, ip); err != nil {
		return nil, err
	}

	var targetNFC, targetCI string
	if strings.TrimSpace(req.TargetPath) != "" {
		targetNFC, targetCI, err = NormalizeAndValidatePath(req.TargetPath)
		if err != nil {
			return nil, err
		}
		if targetNFC == "/" {
			return nil, fmt.Errorf("%w: cannot restore to root directory", ErrInvalidPath)
		}
		if err := s.auth.AuthorizePath(ctx, p, targetNFC, store.ModeWrite, ip); err != nil {
			return nil, err
		}
	}

	if ewr.Entry.DeletedAt == nil && req.TargetRevision <= 0 {
		return nil, fmt.Errorf("%w: target_revision is required when restoring a live file", ErrInvalidRequest)
	}

	actorType, actorName, deviceName := actorInfo(p)
	restored, err := s.store.RestoreEntryRevision(ctx, store.RestoreParams{
		EntryID:          ewr.Entry.ID,
		TargetRevision:   req.TargetRevision,
		ExpectedRevision: req.ExpectedRevision,
		TargetPathNFC:    targetNFC,
		TargetPathCI:     targetCI,
		AuthorType:       actorType,
		AuthorName:       actorName,
		DeviceName:       deviceName,
	})
	if err != nil {
		return nil, translateStoreErr(err)
	}

	if restored.Change != nil {
		s.events.Publish(*restored.Change)
	}
	if restored.Revision != nil {
		s.indexer.Enqueue(restored.Entry.ID, restored.Revision.ID, restored.Revision.SizeBytes)
	}

	m := toEntryMeta(restored)
	return &m, nil
}

// ListTrash returns paginated trashed entries within the caller's read scope (filtered in SQL BEFORE LIMIT).
func (s *Service) ListTrash(ctx context.Context, p *auth.Principal, cursor string, limit int, _ string) (*TrashListResult, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	prefixes, err := s.auth.EffectiveReadPrefixes(ctx, p)
	if err != nil {
		return nil, err
	}
	offset := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
		}
		offset = n
	}
	limit = clampLimit(limit)

	items, hasMore, err := s.store.ListTrash(ctx, prefixes, offset, limit)
	if err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0, len(items))
	for i := range items {
		te := TrashEntry{EntryMeta: toEntryMeta(&items[i])}
		if items[i].Entry.DeletedAt != nil {
			te.DeletedAt = *items[i].Entry.DeletedAt
		}
		out = append(out, te)
	}
	res := &TrashListResult{Entries: out}
	if hasMore {
		res.NextCursor = strconv.Itoa(offset + len(out))
	}
	return res, nil
}

// PermanentDeleteTrash permanently deletes a single trashed entry.
// Strictly restricted to admin human web sessions (rejected with ErrForbidden for ALL bearer tokens).
func (s *Service) PermanentDeleteTrash(ctx context.Context, p *auth.Principal, entryID, _ string) error {
	if p == nil {
		return auth.ErrUnauthorized
	}
	if !p.IsAdminSession() {
		return ErrForbidden
	}
	if strings.TrimSpace(entryID) == "" {
		return fmt.Errorf("%w: entry_id is required", ErrInvalidRequest)
	}
	return translateStoreErr(s.store.PermanentDeleteTrashEntry(ctx, strings.TrimSpace(entryID)))
}

// EmptyTrash permanently deletes all trashed entries.
// Strictly restricted to admin human web sessions (rejected with ErrForbidden for ALL bearer tokens).
func (s *Service) EmptyTrash(ctx context.Context, p *auth.Principal, _ string) (int64, error) {
	if p == nil {
		return 0, auth.ErrUnauthorized
	}
	if !p.IsAdminSession() {
		return 0, ErrForbidden
	}
	return s.store.EmptyTrash(ctx)
}

// ListConflicts returns paginated unresolved conflict entries within the caller's read scope.
func (s *Service) ListConflicts(ctx context.Context, p *auth.Principal, rawPathPrefix, cursor string, limit int, _ string) (*ConflictListResult, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	prefixes, err := s.auth.EffectiveReadPrefixes(ctx, p)
	if err != nil {
		return nil, err
	}
	var pathPrefixCI string
	if strings.TrimSpace(rawPathPrefix) != "" {
		_, ci, err := NormalizeAndValidatePath(rawPathPrefix)
		if err != nil {
			return nil, err
		}
		pathPrefixCI = ci
	}
	limit = clampLimit(limit)

	items, nextCursor, err := s.store.ListConflicts(ctx, pathPrefixCI, prefixes, strings.ToLower(cursor), limit)
	if err != nil {
		return nil, err
	}
	out := make([]EntryMeta, 0, len(items))
	for i := range items {
		out = append(out, toEntryMeta(&items[i]))
	}
	return &ConflictListResult{
		Entries:    out,
		NextCursor: nextCursor,
	}, nil
}

// ResolveConflict marks an unresolved conflict entry as resolved by entry_id or path.
func (s *Service) ResolveConflict(ctx context.Context, p *auth.Principal, entryID, rawPath, ip string) (*EntryMeta, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	ewr, err := s.resolveEntry(ctx, rawPath, entryID)
	if err != nil {
		return nil, err
	}
	if ewr.Entry.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if err := s.auth.AuthorizePath(ctx, p, ewr.Entry.PathNFC, store.ModeWrite, ip); err != nil {
		return nil, err
	}
	resolved, err := s.store.ResolveConflict(ctx, ewr.Entry.ID)
	if err != nil {
		return nil, translateStoreErr(err)
	}
	if resolved.Change != nil {
		s.events.Publish(*resolved.Change)
	}
	m := toEntryMeta(resolved)
	return &m, nil
}

// Search executes a permission-aware FTS5 trigram search over filenames and indexed UTF-8 content.
// Folder permission predicates are applied in SQL BEFORE LIMIT/OFFSET so restricted files never leak.
func (s *Service) Search(ctx context.Context, p *auth.Principal, query, rawPathPrefix, cursor string, limit int, _ string) (*SearchResult, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("%w: query parameter q is required", ErrInvalidRequest)
	}
	prefixes, err := s.auth.EffectiveReadPrefixes(ctx, p)
	if err != nil {
		return nil, err
	}

	var pathPrefixCI string
	if strings.TrimSpace(rawPathPrefix) != "" {
		_, ci, err := NormalizeAndValidatePath(rawPathPrefix)
		if err != nil {
			return nil, err
		}
		pathPrefixCI = ci
	}

	offset := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
		}
		offset = n
	}
	limit = clampLimit(limit)

	hits, hasMore, err := s.store.SearchEntries(ctx, query, pathPrefixCI, prefixes, offset, limit)
	if err != nil {
		return nil, err
	}

	results := make([]SearchResultItem, 0, len(hits))
	for i := range hits {
		ewr := store.EntryWithRevision{Entry: hits[i].Entry, Revision: hits[i].Revision}
		results = append(results, SearchResultItem{
			EntryMeta: toEntryMeta(&ewr),
			Snippet:   hits[i].Snippet,
		})
	}
	res := &SearchResult{
		Query:   query,
		Results: results,
	}
	if hasMore {
		res.NextCursor = strconv.Itoa(offset + len(results))
	}
	return res, nil
}

// GetChanges returns permission-filtered monotonic change events strictly after sinceID.
// Returns ErrResyncRequired if instanceID mismatches or sinceID is older than retained changes.
func (s *Service) GetChanges(ctx context.Context, p *auth.Principal, sinceID int64, instanceID string, limit int, _ string) (*ChangesResult, error) {
	if p == nil {
		return nil, auth.ErrUnauthorized
	}
	if sinceID < 0 {
		return nil, fmt.Errorf("%w: since must be >= 0", ErrInvalidRequest)
	}
	curInstanceID, latestChangeID, err := s.store.CheckChangesCursor(ctx, sinceID, instanceID)
	if err != nil {
		return nil, err
	}

	limit = clampLimit(limit)
	cursor := sinceID
	filtered := make([]store.ChangeEvent, 0, limit)
	hasMore := false

	for {
		batch, err := s.store.ListChanges(ctx, cursor, limit+1)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, ev := range batch {
			cursor = ev.ChangeID
			if !s.auth.CanAccessPath(ctx, p, ev.PathNFC, store.ModeRead) {
				continue
			}
			if len(filtered) == limit {
				hasMore = true
				return &ChangesResult{
					InstanceID:     curInstanceID,
					LatestChangeID: latestChangeID,
					Changes:        filtered,
					HasMore:        hasMore,
				}, nil
			}
			filtered = append(filtered, ev)
		}
		if len(batch) < limit+1 {
			break
		}
	}

	return &ChangesResult{
		InstanceID:     curInstanceID,
		LatestChangeID: latestChangeID,
		Changes:        filtered,
		HasMore:        hasMore,
	}, nil
}

// SubscribeEvents validates (sinceID, instanceID), returns any backfilled permission-filtered
// events > sinceID, and opens a live EventSubscription. Returns ErrResyncRequired if resync is needed.
func (s *Service) SubscribeEvents(ctx context.Context, p *auth.Principal, sinceID int64, instanceID string) (string, []store.ChangeEvent, *EventSubscription, error) {
	if p == nil {
		return "", nil, nil, auth.ErrUnauthorized
	}
	if sinceID < 0 {
		return "", nil, nil, fmt.Errorf("%w: since must be >= 0", ErrInvalidRequest)
	}
	curInstanceID, _, err := s.store.CheckChangesCursor(ctx, sinceID, instanceID)
	if err != nil {
		return curInstanceID, nil, nil, err
	}

	// Register live subscription BEFORE backfilling so no events are missed between backfill and live stream.
	sub := s.events.Subscribe(ctx, p)

	var backfill []store.ChangeEvent
	if sinceID > 0 {
		cursor := sinceID
		for {
			batch, err := s.store.ListChanges(ctx, cursor, 100)
			if err != nil {
				sub.Close()
				return curInstanceID, nil, nil, err
			}
			if len(batch) == 0 {
				break
			}
			for _, ev := range batch {
				cursor = ev.ChangeID
				if s.auth.CanAccessPath(ctx, p, ev.PathNFC, store.ModeRead) {
					backfill = append(backfill, ev)
				}
			}
			if len(batch) < 100 {
				break
			}
		}
	}

	return curInstanceID, backfill, sub, nil
}

// RunGC runs retention pruning, unreferenced chunk marking, and 24h-grace chunk sweeping.
// Acquires gcMu.RLock so Backup() can safely pause GC for its duration.
func (s *Service) RunGC(ctx context.Context, gracePeriod time.Duration) (*GCResult, error) {
	s.gcMu.RLock()
	defer s.gcMu.RUnlock()

	retentionDays := 90
	if meta, err := s.store.GetHubMeta(ctx); err == nil && meta.Settings.RetentionDays > 0 {
		retentionDays = meta.Settings.RetentionDays
	}

	retStats, err := s.store.RunRetention(ctx, retentionDays)
	if err != nil {
		return nil, err
	}
	marked, err := s.store.MarkUnreferencedChunks(ctx)
	if err != nil {
		return nil, err
	}
	swept, err := s.store.SweepMarkedChunks(ctx, gracePeriod, func(chunkHash string) error {
		err := s.blobs.DeleteChunk(ctx, chunkHash)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &GCResult{
		Retention:    retStats,
		MarkedChunks: marked,
		SweptChunks:  swept,
	}, nil
}
