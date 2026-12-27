package syncengine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
)

// DefaultMaxConcurrentTransfers is the default per-device transfer concurrency cap (spec/03 §2).
const DefaultMaxConcurrentTransfers = 8

// ErrResyncRequired signals that the hub instance_id rotated or the client's change cursor expired (410 Gone / SSE resync_required).
var ErrResyncRequired = errors.New("hub requires full resync")

// APIError represents an HTTP error returned by the hub API.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
	Details    map[string]any
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
}

func parseAPIError(status int, body []byte) error {
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details,omitempty"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Error.Code != "" {
		return &APIError{
			StatusCode: status,
			Code:       env.Error.Code,
			Message:    env.Error.Message,
			Details:    env.Error.Details,
		}
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &APIError{
		StatusCode: status,
		Message:    msg,
	}
}

// HealthInfo summarizes GET /api/v1/health.
type HealthInfo struct {
	Status              string `json:"status"`
	Version             string `json:"version"`
	InstanceID          string `json:"instance_id"`
	TLSMode             string `json:"tls_mode"`
	InsecureHTTPWarning bool   `json:"insecure_http_warning"`
}

// SSEEvent represents a parsed event from GET /api/v1/events.
type SSEEvent struct {
	Type       string
	ID         int64
	InstanceID string
	Change     *store.ChangeEvent
}

// UploadOptions configures a chunked file upload to the hub.
type UploadOptions struct {
	EntryID           string
	ExpectedRevision  *int
	CreateOnly        bool
	ForceConflictCopy bool
	Executable        *bool
	ClientMode        string
	OpenFile          func(path string) (*os.File, error)
}

// HubClient is the authenticated HTTP & SSE client for communicating with an Onno hub.
// It enforces the per-device concurrent transfer limit and never logs bearer tokens.
type HubClient struct {
	baseURL       string
	bearerToken   string
	tokenID       string
	http          *http.Client
	transferSem   chan struct{}
	reservePolicy blobs.ReservePolicy
}

// NewHubClient creates a HubClient with optional TLS public-key pinning and concurrency cap.
func NewHubClient(baseURL, bearerToken, tokenID, pinSHA256 string, maxConcurrent int, customHTTP *http.Client) (*HubClient, error) {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		return nil, errors.New("hub URL is required")
	}
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultMaxConcurrentTransfers
	}
	hc := customHTTP
	if hc == nil {
		var err error
		hc, err = NewPinnedHTTPClient(pinSHA256)
		if err != nil {
			return nil, err
		}
	}
	return &HubClient{
		baseURL:       u,
		bearerToken:   strings.TrimSpace(bearerToken),
		tokenID:       strings.TrimSpace(tokenID),
		http:          hc,
		transferSem:   make(chan struct{}, maxConcurrent),
		reservePolicy: blobs.DefaultReservePolicy(),
	}, nil
}

// MaxConcurrent returns the configured concurrent transfer cap.
func (c *HubClient) MaxConcurrent() int {
	return cap(c.transferSem)
}

func (c *HubClient) acquireTransfer(ctx context.Context) error {
	select {
	case c.transferSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *HubClient) releaseTransfer() {
	<-c.transferSem
}

func (c *HubClient) doJSON(ctx context.Context, method, apiPath string, payload any, dst any) error {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+apiPath, body)
	if err != nil {
		return err
	}
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusGone {
		return fmt.Errorf("%w: %v", ErrResyncRequired, parseAPIError(resp.StatusCode, respBytes))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp.StatusCode, respBytes)
	}
	if dst != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, dst); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, apiPath, err)
		}
	}
	return nil
}

// Health fetches GET /api/v1/health.
func (c *HubClient) Health(ctx context.Context) (*HealthInfo, error) {
	var info HealthInfo
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/health", nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ListEntries returns all entries in dirPath (automatically paginating).
func (c *HubClient) ListEntries(ctx context.Context, dirPath string) ([]drive.EntryMeta, error) {
	if dirPath == "" {
		dirPath = "/"
	}
	var all []drive.EntryMeta
	cursor := ""
	for {
		q := url.Values{}
		q.Set("path", dirPath)
		q.Set("limit", "100")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page drive.ListEntriesResult
		if err := c.doJSON(ctx, http.MethodGet, "/api/v1/entries?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Entries...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return all, nil
}

// WalkRemote walks all remote entries permitted by allowFolders (empty means "/").
func (c *HubClient) WalkRemote(ctx context.Context, allowFolders []string) ([]drive.EntryMeta, error) {
	roots := normalizeSyncFolders(allowFolders)
	seen := make(map[string]drive.EntryMeta)
	queue := make([]string, 0, len(roots))

	for _, r := range roots {
		if r != "/" {
			meta, err := c.GetMeta(ctx, r, "")
			if err != nil {
				var apiErr *APIError
				if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusForbidden) {
					continue
				}
				return nil, err
			}
			seen[meta.PathNFC] = *meta
			if !meta.IsDir {
				continue
			}
		}
		queue = append(queue, r)
	}

	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]

		entries, err := c.ListEntries(ctx, dir)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusForbidden) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			if _, ok := seen[e.PathNFC]; ok {
				continue
			}
			seen[e.PathNFC] = e
			if e.IsDir {
				queue = append(queue, e.PathNFC)
			}
		}
	}

	out := make([]drive.EntryMeta, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	return out, nil
}

// GetMeta fetches entry metadata by path or entryID.
func (c *HubClient) GetMeta(ctx context.Context, remotePath, entryID string) (*drive.EntryMeta, error) {
	q := url.Values{}
	if remotePath != "" {
		q.Set("path", remotePath)
	}
	if entryID != "" {
		q.Set("entry_id", entryID)
	}
	var meta drive.EntryMeta
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/files/meta?"+q.Encode(), nil, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// PatchMeta updates file metadata (e.g. executable bit).
func (c *HubClient) PatchMeta(ctx context.Context, req drive.PatchMetaRequest) (*drive.EntryMeta, error) {
	var meta drive.EntryMeta
	if err := c.doJSON(ctx, http.MethodPatch, "/api/v1/files/meta", req, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// CreateFolder creates a folder (and missing parent folders) on the hub.
func (c *HubClient) CreateFolder(ctx context.Context, remotePath string) (*drive.EntryMeta, error) {
	var meta drive.EntryMeta
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/folders", map[string]string{"path": remotePath}, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// Move moves/renames a file or folder on the hub.
func (c *HubClient) Move(ctx context.Context, req drive.MoveRequest) (*drive.EntryMeta, error) {
	var meta drive.EntryMeta
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/files/move", req, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// Delete soft-deletes a file or folder to trash on the hub.
func (c *HubClient) Delete(ctx context.Context, req drive.DeleteRequest) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/files", req, nil)
}

// GetChanges polls GET /api/v1/changes for incremental delta events.
func (c *HubClient) GetChanges(ctx context.Context, since int64, instanceID string, limit int) (*drive.ChangesResult, error) {
	q := url.Values{}
	q.Set("since", strconv.FormatInt(since, 10))
	if instanceID != "" {
		q.Set("instance_id", instanceID)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var res drive.ChangesResult
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/changes?"+q.Encode(), nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// GetSyncFolders fetches the device's selective sync folder allowlist from the hub.
func (c *HubClient) GetSyncFolders(ctx context.Context) ([]string, error) {
	if c.tokenID == "" {
		return nil, nil
	}
	var res struct {
		Folders []string `json:"folders"`
	}
	if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/devices/%s/sync-folders", url.PathEscape(c.tokenID)), nil, &res); err != nil {
		return nil, err
	}
	return res.Folders, nil
}

// SetSyncFolders updates the device's selective sync folder allowlist on the hub.
func (c *HubClient) SetSyncFolders(ctx context.Context, folders []string) ([]string, error) {
	if c.tokenID == "" {
		return nil, errors.New("device token_id is required to update sync folders")
	}
	var res struct {
		Folders []string `json:"folders"`
	}
	if err := c.doJSON(ctx, http.MethodPut, fmt.Sprintf("/api/v1/devices/%s/sync-folders", url.PathEscape(c.tokenID)), map[string]any{"folders": folders}, &res); err != nil {
		return nil, err
	}
	return res.Folders, nil
}

// ReportIgnored reports this device's current ignored/skipped local paths and client mode to the hub.
func (c *HubClient) ReportIgnored(ctx context.Context, clientMode string, items []IgnoredEntry) error {
	if c.tokenID == "" {
		return nil
	}
	return c.doJSON(ctx, http.MethodPut, fmt.Sprintf("/api/v1/devices/%s/ignored", url.PathEscape(c.tokenID)), map[string]any{
		"client_mode": clientMode,
		"ignored":     items,
	}, nil)
}

// DownloadStream opens a streaming reader for a remote file (used by onno mount / ReadFile).
func (c *HubClient) DownloadStream(ctx context.Context, remotePath, entryID string, revNum int) (io.ReadCloser, string, error) {
	return c.DownloadStreamRange(ctx, remotePath, entryID, revNum, 0)
}

// DownloadStreamRange opens a streaming reader for a remote file starting at byte offset (0 = start).
// Uses HTTP Range requests when offset > 0 so multi-gigabyte mounted reads stream in O(1) RAM.
func (c *HubClient) DownloadStreamRange(ctx context.Context, remotePath, entryID string, revNum int, offset int64) (io.ReadCloser, string, error) {
	q := url.Values{}
	if remotePath != "" {
		q.Set("path", remotePath)
	}
	if entryID != "" {
		q.Set("entry_id", entryID)
	}
	if revNum > 0 {
		q.Set("revision", strconv.Itoa(revNum))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/files/content?"+q.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		return nil, "", parseAPIError(resp.StatusCode, body)
	}
	etag := strings.Trim(resp.Header.Get("ETag"), `"`)
	return resp.Body, etag, nil
}

// DownloadToFile streams a remote file to a temp file inside stagingDir, verifies SHA-256,
// sets permissions, and atomically renames it into destPath.
// On any error or hash mismatch, destPath is never modified or partially overwritten.
func (c *HubClient) DownloadToFile(ctx context.Context, remotePath, entryID string, revNum int, stagingDir, destPath, expectedSHA256 string, executable bool) (string, int64, error) {
	if err := c.acquireTransfer(ctx); err != nil {
		return "", 0, err
	}
	defer c.releaseTransfer()

	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return "", 0, fmt.Errorf("create staging dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o750); err != nil {
		return "", 0, fmt.Errorf("create dest parent dir: %w", err)
	}
	if err := blobs.CheckDiskReserve(stagingDir, 0, c.reservePolicy, nil); err != nil {
		return "", 0, err
	}

	stream, etag, err := c.DownloadStream(ctx, remotePath, entryID, revNum)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = stream.Close() }()

	tmpFile, err := os.CreateTemp(stagingDir, ".onno-dl-*")
	if err != nil {
		return "", 0, fmt.Errorf("create temp download file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmpFile, h), stream)
	if err != nil {
		return "", 0, fmt.Errorf("download stream %s: %w", remotePath, err)
	}
	if err := tmpFile.Sync(); err != nil {
		return "", 0, fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", 0, fmt.Errorf("close temp file: %w", err)
	}

	gotSHA := hex.EncodeToString(h.Sum(nil))
	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if wantSHA == "" {
		wantSHA = strings.ToLower(strings.TrimSpace(etag))
	}
	if wantSHA != "" && gotSHA != wantSHA {
		return "", 0, fmt.Errorf("downloaded SHA-256 mismatch for %s: expected %s, got %s", remotePath, wantSHA, gotSHA)
	}

	if runtime.GOOS != "windows" {
		mode := os.FileMode(0o644)
		if executable {
			mode = 0o755
		}
		_ = os.Chmod(tmpPath, mode)
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		return "", 0, fmt.Errorf("atomic rename %s -> %s: %w", tmpPath, destPath, err)
	}
	cleanup = false
	return gotSHA, written, nil
}

// UploadFile uploads a local file to remotePath using the chunked resumable upload API.
// Chunks are streamed from disk (never buffering the whole file in RAM) and uploaded
// concurrently up to the HubClient transfer semaphore.
func (c *HubClient) UploadFile(ctx context.Context, localPath, remotePath string, opts UploadOptions) (*drive.EntryMeta, error) {
	openFn := opts.OpenFile
	if openFn == nil {
		openFn = os.Open
	}
	f, err := openFn(localPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory", localPath)
	}
	totalSize := info.Size()

	numChunks := 0
	if totalSize > 0 {
		numChunks = int((totalSize + blobs.MaxChunkSize - 1) / blobs.MaxChunkSize)
	}
	chunkHashes := make([]string, 0, numChunks)
	for i := 0; i < numChunks; i++ {
		h := sha256.New()
		if _, err := io.Copy(h, io.LimitReader(f, blobs.MaxChunkSize)); err != nil {
			return nil, fmt.Errorf("hash chunk %d: %w", i, err)
		}
		chunkHashes = append(chunkHashes, hex.EncodeToString(h.Sum(nil)))
	}

	clientMode := opts.ClientMode
	if clientMode == "" {
		clientMode = store.ClientModeSync
	}

	initReq := drive.InitUploadRequest{
		EntryID:           opts.EntryID,
		Path:              remotePath,
		TotalSize:         totalSize,
		Executable:        opts.Executable,
		ExpectedRevision:  opts.ExpectedRevision,
		CreateOnly:        opts.CreateOnly,
		ForceConflictCopy: opts.ForceConflictCopy,
		ClientMode:        clientMode,
		ChunkHashes:       chunkHashes,
		IdempotencyKey:    uuid.NewString(),
	}

	var initRes drive.InitUploadResult
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/uploads", initReq, &initRes); err != nil {
		return nil, err
	}

	if len(initRes.MissingChunks) > 0 {
		if err := c.uploadChunks(ctx, f, totalSize, initRes.UploadID, initRes.MissingChunks, chunkHashes); err != nil {
			return nil, err
		}
	}

	var meta drive.EntryMeta
	commitBody := map[string]string{"idempotency_key": initReq.IdempotencyKey}
	if err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/uploads/%s/commit", url.PathEscape(initRes.UploadID)), commitBody, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

func (c *HubClient) uploadChunks(ctx context.Context, f *os.File, totalSize int64, uploadID string, missing []int, chunkHashes []string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		firstErr error
		errOnce  sync.Once
	)

	for _, idx := range missing {
		if err := c.acquireTransfer(ctx); err != nil {
			errOnce.Do(func() { firstErr = err })
			break
		}
		wg.Add(1)
		go func(chunkIdx int) {
			defer wg.Done()
			defer c.releaseTransfer()

			offset := int64(chunkIdx) * blobs.MaxChunkSize
			chunkSize := int64(blobs.MaxChunkSize)
			if rem := totalSize - offset; rem < chunkSize {
				chunkSize = rem
			}
			sr := io.NewSectionReader(f, offset, chunkSize)
			chunkURL := fmt.Sprintf("%s/api/v1/uploads/%s/chunks/%d", c.baseURL, url.PathEscape(uploadID), chunkIdx)
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, chunkURL, sr)
			if err != nil {
				errOnce.Do(func() { firstErr = err; cancel() })
				return
			}
			req.ContentLength = chunkSize
			if c.bearerToken != "" {
				req.Header.Set("Authorization", "Bearer "+c.bearerToken)
			}
			req.Header.Set("X-Chunk-SHA256", chunkHashes[chunkIdx])
			req.Header.Set("Content-Type", "application/octet-stream")

			resp, err := c.http.Do(req)
			if err != nil {
				errOnce.Do(func() { firstErr = err; cancel() })
				return
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				errOnce.Do(func() {
					firstErr = parseAPIError(resp.StatusCode, body)
					cancel()
				})
			}
		}(idx)
	}
	wg.Wait()
	return firstErr
}

// StreamEvents connects to GET /api/v1/events and invokes onEvent for each SSE message.
// Returns ErrResyncRequired if the hub sends event: resync_required.
func (c *HubClient) StreamEvents(ctx context.Context, since int64, instanceID string, onEvent func(SSEEvent) error) error {
	q := url.Values{}
	q.Set("since", strconv.FormatInt(since, 10))
	if instanceID != "" {
		q.Set("instance_id", instanceID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/events?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusGone {
		return ErrResyncRequired
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return parseAPIError(resp.StatusCode, body)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)

	var (
		evType string
		evID   int64
		data   strings.Builder
	)

	dispatch := func() error {
		if evType == "" && data.Len() == 0 {
			return nil
		}
		raw := strings.TrimSpace(data.String())
		t := evType
		id := evID
		evType = ""
		evID = 0
		data.Reset()

		switch t {
		case "resync_required":
			return ErrResyncRequired
		case "connected":
			var payload struct {
				InstanceID string `json:"instance_id"`
			}
			_ = json.Unmarshal([]byte(raw), &payload)
			if onEvent != nil {
				return onEvent(SSEEvent{Type: "connected", InstanceID: payload.InstanceID})
			}
		case "change", "":
			if raw == "" {
				return nil
			}
			var ch store.ChangeEvent
			if err := json.Unmarshal([]byte(raw), &ch); err != nil {
				return nil
			}
			if onEvent != nil {
				return onEvent(SSEEvent{Type: "change", ID: id, Change: &ch})
			}
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			evType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "id:") {
			rawID := strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			if v, err := strconv.ParseInt(rawID, 10, 64); err == nil {
				evID = v
			}
		} else if strings.HasPrefix(line, "data:") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return dispatch()
}
