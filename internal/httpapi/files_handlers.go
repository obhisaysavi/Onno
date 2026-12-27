package httpapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
)

var safeInlineMimeTypes = map[string]struct{}{
	"image/png":       {},
	"image/jpeg":      {},
	"image/webp":      {},
	"image/gif":       {},
	"image/avif":      {},
	"video/mp4":       {},
	"video/webm":      {},
	"audio/mpeg":      {},
	"audio/mp4":       {},
	"audio/ogg":       {},
	"audio/wav":       {},
	"audio/webm":      {},
	"application/pdf": {},
	"text/plain":      {},
	"text/markdown":   {},
}

func isSafeInlineMime(mimeType string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	_, ok := safeInlineMimeTypes[base]
	return ok
}

func (s *Server) handleListEntries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rawPath := q.Get("path")
	cursor := q.Get("cursor")
	limit := 50
	if l := q.Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil {
			limit = n
		} else {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid limit parameter", nil)
			return
		}
	}

	res, err := s.drive.ListEntries(r.Context(), principalFrom(r), rawPath, cursor, limit, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetFileMeta(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	meta, err := s.drive.GetMeta(r.Context(), principalFrom(r), q.Get("path"), q.Get("entry_id"), s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) handlePatchFileMeta(w http.ResponseWriter, r *http.Request) {
	var req drive.PatchMetaRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body", nil)
		return
	}
	meta, err := s.drive.PatchMeta(r.Context(), principalFrom(r), req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) handleGetFileContent(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	revNum := 0
	if revStr := q.Get("revision"); revStr != "" {
		n, err := strconv.Atoi(revStr)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid revision parameter", nil)
			return
		}
		revNum = n
	}

	opened, err := s.drive.OpenContent(r.Context(), principalFrom(r), q.Get("path"), q.Get("entry_id"), revNum, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	defer func() { _ = opened.Stream.Close() }()

	w.Header().Set("X-Content-Type-Options", "nosniff")
	if opened.Meta.SHA256 != "" {
		w.Header().Set("ETag", `"`+opened.Meta.SHA256+`"`)
	}

	mimeType := opened.Meta.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mimeType)

	forceDownload := q.Get("download") == "1" || strings.EqualFold(q.Get("download"), "true")
	if forceDownload || !isSafeInlineMime(mimeType) {
		disp := mime.FormatMediaType("attachment", map[string]string{"filename": opened.Meta.Name})
		if disp == "" {
			disp = "attachment"
		}
		w.Header().Set("Content-Disposition", disp)
	}

	http.ServeContent(w, r, opened.Meta.Name, opened.Meta.UpdatedAt, opened.Stream)
}

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body", nil)
		return
	}
	meta, created, err := s.drive.CreateFolder(r.Context(), principalFrom(r), req.Path, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, meta)
}

func (s *Server) handleMoveFile(w http.ResponseWriter, r *http.Request) {
	var req drive.MoveRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body", nil)
		return
	}
	meta, err := s.drive.Move(r.Context(), principalFrom(r), req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	var req drive.DeleteRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body", nil)
			return
		}
	}
	q := r.URL.Query()
	if req.Path == "" {
		req.Path = q.Get("path")
	}
	if req.EntryID == "" {
		req.EntryID = q.Get("entry_id")
	}
	if req.ExpectedRevision == nil && q.Get("expected_revision") != "" {
		n, err := strconv.Atoi(q.Get("expected_revision"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid expected_revision", nil)
			return
		}
		req.ExpectedRevision = &n
	}
	if !req.ForceConflictCopy && strings.EqualFold(q.Get("force_conflict_copy"), "true") {
		req.ForceConflictCopy = true
	}
	if !req.IfEmpty && strings.EqualFold(q.Get("if_empty"), "true") {
		req.IfEmpty = true
	}

	meta, err := s.drive.Delete(r.Context(), principalFrom(r), req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"entry":   meta,
	})
}

func (s *Server) handleInitUpload(w http.ResponseWriter, r *http.Request) {
	var req drive.InitUploadRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body", nil)
		return
	}
	res, err := s.drive.InitUpload(r.Context(), principalFrom(r), req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handlePutUploadChunk(w http.ResponseWriter, r *http.Request) {
	uploadID := r.PathValue("id")
	idxStr := r.PathValue("index")
	chunkIdx, err := strconv.Atoi(idxStr)
	if err != nil || chunkIdx < 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid chunk index", nil)
		return
	}
	expectedHash := r.Header.Get("X-Chunk-SHA256")
	if strings.TrimSpace(expectedHash) == "" {
		writeError(w, http.StatusBadRequest, "missing_chunk_hash", "X-Chunk-SHA256 header is required", nil)
		return
	}

	body := io.LimitReader(r.Body, blobs.MaxChunkSize+1)
	if err := s.drive.PutUploadChunk(r.Context(), principalFrom(r), uploadID, chunkIdx, expectedHash, body, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"upload_id":   uploadID,
		"chunk_index": chunkIdx,
		"sha256":      strings.ToLower(strings.TrimSpace(expectedHash)),
		"stored":      true,
	})
}

func (s *Server) handleCommitUpload(w http.ResponseWriter, r *http.Request) {
	uploadID := r.PathValue("id")
	var req struct {
		IdempotencyKey string `json:"idempotency_key,omitempty"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body", nil)
			return
		}
	}
	meta, err := s.drive.CommitUpload(r.Context(), principalFrom(r), uploadID, req.IdempotencyKey, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}
