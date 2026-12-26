package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/onno-drive/onno/internal/drive"
)

func parseLimitParam(r *http.Request) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 50, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func (s *Server) handleFileHistory(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseLimitParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid limit parameter", nil)
		return
	}
	q := r.URL.Query()
	res, err := s.drive.GetHistory(r.Context(), principalFrom(r), q.Get("path"), q.Get("entry_id"), q.Get("cursor"), limit, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFileRestore(w http.ResponseWriter, r *http.Request) {
	var req drive.RestoreFileRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body", nil)
		return
	}
	meta, err := s.drive.RestoreFile(r.Context(), principalFrom(r), req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseLimitParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid limit parameter", nil)
		return
	}
	q := r.URL.Query()
	res, err := s.drive.ListTrash(r.Context(), principalFrom(r), q.Get("cursor"), limit, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePermanentDeleteTrash(w http.ResponseWriter, r *http.Request) {
	entryID := r.PathValue("entry_id")
	if err := s.drive.PermanentDeleteTrash(r.Context(), principalFrom(r), entryID, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":  true,
		"entry_id": entryID,
	})
}

func (s *Server) handleEmptyTrash(w http.ResponseWriter, r *http.Request) {
	deletedCount, err := s.drive.EmptyTrash(r.Context(), principalFrom(r), s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"emptied":       true,
		"deleted_count": deletedCount,
	})
}

func (s *Server) handleListConflicts(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseLimitParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid limit parameter", nil)
		return
	}
	q := r.URL.Query()
	res, err := s.drive.ListConflicts(r.Context(), principalFrom(r), q.Get("path"), q.Get("cursor"), limit, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleResolveConflict(w http.ResponseWriter, r *http.Request) {
	entryID := r.PathValue("entry_id")
	meta, err := s.drive.ResolveConflict(r.Context(), principalFrom(r), entryID, "", s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseLimitParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid limit parameter", nil)
		return
	}
	q := r.URL.Query()
	res, err := s.drive.Search(r.Context(), principalFrom(r), q.Get("q"), q.Get("path"), q.Get("cursor"), limit, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListChanges(w http.ResponseWriter, r *http.Request) {
	limit, ok := parseLimitParam(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid limit parameter", nil)
		return
	}
	q := r.URL.Query()
	var sinceID int64
	if raw := strings.TrimSpace(q.Get("since")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "since must be a non-negative integer", nil)
			return
		}
		sinceID = v
	}
	instanceID := strings.TrimSpace(q.Get("instance_id"))

	res, err := s.drive.GetChanges(r.Context(), principalFrom(r), sinceID, instanceID, limit, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var sinceID int64
	if raw := strings.TrimSpace(q.Get("since")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "since must be a non-negative integer", nil)
			return
		}
		sinceID = v
	} else if lastID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastID != "" {
		if v, err := strconv.ParseInt(lastID, 10, 64); err == nil && v >= 0 {
			sinceID = v
		}
	}
	instanceID := strings.TrimSpace(q.Get("instance_id"))

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "SSE streaming unsupported", nil)
		return
	}

	curInstanceID, backfill, sub, err := s.drive.SubscribeEvents(r.Context(), principalFrom(r), sinceID, instanceID)
	if err != nil {
		if errors.Is(err, drive.ErrResyncRequired) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
			payload, _ := json.Marshal(map[string]any{
				"reason":      "resync_required",
				"instance_id": curInstanceID,
			})
			_, _ = fmt.Fprintf(w, "event: resync_required\ndata: %s\n\n", payload)
			flusher.Flush()
			return
		}
		writeDomainError(w, err)
		return
	}
	defer sub.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	// Send initial connected comment/event so clients confirm the stream is live immediately.
	readyPayload, _ := json.Marshal(map[string]any{"instance_id": curInstanceID})
	_, _ = fmt.Fprintf(w, "event: connected\ndata: %s\n\n", readyPayload)
	flusher.Flush()

	lastSentID := sinceID
	for _, ev := range backfill {
		data, _ := json.Marshal(ev)
		_, _ = fmt.Fprintf(w, "id: %d\nevent: change\ndata: %s\n\n", ev.ChangeID, data)
		if ev.ChangeID > lastSentID {
			lastSentID = ev.ChangeID
		}
	}
	if len(backfill) > 0 {
		flusher.Flush()
	}

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-sub.Done:
			// Token revoked/expired, user disabled, or client disconnected: close stream immediately.
			return
		case <-r.Context().Done():
			return
		case ev := <-sub.Events:
			if ev.ChangeID > 0 && ev.ChangeID <= lastSentID {
				continue
			}
			data, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "id: %d\nevent: change\ndata: %s\n\n", ev.ChangeID, data)
			if ev.ChangeID > lastSentID {
				lastSentID = ev.ChangeID
			}
			flusher.Flush()
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}
