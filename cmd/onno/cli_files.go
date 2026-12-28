package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/syncengine"
)

type cliClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newCLIClient(rawURL, rawToken string) (*cliClient, error) {
	return newCLIClientWithConfig(rawURL, rawToken, "")
}

func newCLIClientWithConfig(rawURL, rawToken, configPath string) (*cliClient, error) {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		u = strings.TrimSpace(os.Getenv("ONNO_URL"))
	}
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		tok = strings.TrimSpace(os.Getenv("ONNO_TOKEN"))
	}
	pin := ""
	if u == "" || tok == "" {
		cfgPath := strings.TrimSpace(configPath)
		if cfgPath == "" {
			cfgPath = syncengine.DefaultConfigPath()
		}
		if cfg, err := syncengine.LoadConfig(cfgPath, nil); err == nil {
			if u == "" {
				u = strings.TrimSpace(cfg.HubURL)
			}
			if tok == "" {
				tok = strings.TrimSpace(cfg.BearerToken)
			}
			pin = cfg.PinSHA256
		}
	}
	if u == "" {
		return nil, fmt.Errorf("hub URL required (run `onno setup`, or set ONNO_URL / --url)")
	}
	u = strings.TrimRight(u, "/")
	if tok == "" {
		return nil, fmt.Errorf("bearer token required (run `onno setup`, or set ONNO_TOKEN / --token)")
	}
	httpClient := &http.Client{Timeout: 0} // streaming transfers have no hard overall timeout
	if pin != "" {
		if pinned, err := syncengine.NewPinnedHTTPClient(pin); err == nil {
			pinned.Timeout = 0
			httpClient = pinned
		}
	}
	return &cliClient{
		baseURL: u,
		token:   tok,
		http:    httpClient,
	}, nil
}

type apiErrorEnvelope struct {
	Error struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details,omitempty"`
	} `json:"error"`
}

func formatAPIError(status int, body []byte) error {
	var env apiErrorEnvelope
	if err := json.Unmarshal(body, &env); err == nil && env.Error.Code != "" {
		return fmt.Errorf("HTTP %d (%s): %s", status, env.Error.Code, env.Error.Message)
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return fmt.Errorf("HTTP %d: %s", status, msg)
}

func (c *cliClient) doJSON(method, apiPath string, payload any, dst any) error {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.baseURL+apiPath, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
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
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return formatAPIError(resp.StatusCode, respBytes)
	}
	if dst != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, dst); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func runLS(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno ls: %v\n", err)
		return 1
	}

	target := "/"
	if fs.NArg() > 0 {
		target = fs.Arg(0)
	}

	var all []drive.EntryMeta
	cursor := ""
	for {
		q := url.Values{}
		q.Set("path", target)
		q.Set("limit", "100")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page drive.ListEntriesResult
		if err := client.doJSON(http.MethodGet, "/api/v1/entries?"+q.Encode(), nil, &page); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno ls: %v\n", err)
			return 1
		}
		all = append(all, page.Entries...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(all)
		return 0
	}

	for _, e := range all {
		kind := "file"
		if e.IsDir {
			kind = "dir "
		}
		_, _ = fmt.Fprintf(stdout, "%s  %10d  r%-4d  %s  %s\n",
			kind, e.Size, e.Revision, e.UpdatedAt.UTC().Format(time.RFC3339), e.PathNFC)
	}
	return 0
}

func runGet(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	revision := fs.Int("revision", 0, "specific revision number to fetch")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno get [--url <url>] [--token <tok>] [--config <path>] [--revision <n>] <remote-path> [local-path|-]")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: %v\n", err)
		return 1
	}

	remotePath := fs.Arg(0)
	localPath := path.Base(remotePath)
	if fs.NArg() >= 2 {
		localPath = fs.Arg(1)
	}

	q := url.Values{}
	q.Set("path", remotePath)
	if *revision > 0 {
		q.Set("revision", strconv.Itoa(*revision))
	}

	req, err := http.NewRequest(http.MethodGet, client.baseURL+"/api/v1/files/content?"+q.Encode(), nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: %v\n", err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+client.token)

	resp, err := client.http.Do(req)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_, _ = fmt.Fprintf(stderr, "onno get: %v\n", formatAPIError(resp.StatusCode, body))
		return 1
	}

	expectedETag := strings.Trim(resp.Header.Get("ETag"), `"`)
	h := sha256.New()

	if localPath == "-" {
		if _, err := io.Copy(io.MultiWriter(stdout, h), resp.Body); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno get: stream stdout: %v\n", err)
			return 1
		}
		if expectedETag != "" && hex.EncodeToString(h.Sum(nil)) != expectedETag {
			_, _ = fmt.Fprintln(stderr, "onno get: downloaded SHA-256 mismatch")
			return 1
		}
		return 0
	}

	if err := os.MkdirAll(filepath.Dir(localPath), 0o750); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: mkdir: %v\n", err)
		return 1
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(localPath), ".onno-get-*")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: create temp: %v\n", err)
		return 1
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(io.MultiWriter(tmpFile, h), resp.Body); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: write file: %v\n", err)
		return 1
	}
	if err := tmpFile.Close(); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: close temp: %v\n", err)
		return 1
	}
	if expectedETag != "" && hex.EncodeToString(h.Sum(nil)) != expectedETag {
		_, _ = fmt.Fprintln(stderr, "onno get: downloaded SHA-256 mismatch")
		return 1
	}
	if err := os.Rename(tmpPath, localPath); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno get: rename: %v\n", err)
		return 1
	}
	cleanup = false
	return 0
}

func runPut(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("put", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	createOnly := fs.Bool("create-only", false, "fail with 409 if target path already exists")
	expectedRev := fs.Int("expected-revision", -1, "require target file to be at this revision")
	forceConflict := fs.Bool("force-conflict-copy", false, "create a conflict copy on revision mismatch")
	executable := fs.Bool("executable", false, "mark file as executable")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno put [flags] <local-path> <remote-path>")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno put: %v\n", err)
		return 1
	}

	localPath := fs.Arg(0)
	remotePath := fs.Arg(1)

	f, err := os.Open(localPath) //nolint:gosec // localPath is an explicit CLI argument from the user.
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno put: open %q: %v\n", localPath, err)
		return 1
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno put: stat %q: %v\n", localPath, err)
		return 1
	}
	if info.IsDir() {
		_, _ = fmt.Fprintf(stderr, "onno put: %q is a directory\n", localPath)
		return 1
	}
	totalSize := info.Size()

	// Pre-hash 4 MiB chunks streaming from disk without buffering entire file.
	numChunks := 0
	if totalSize > 0 {
		numChunks = int((totalSize + blobs.MaxChunkSize - 1) / blobs.MaxChunkSize)
	}
	chunkHashes := make([]string, 0, numChunks)
	for i := 0; i < numChunks; i++ {
		h := sha256.New()
		if _, err := io.Copy(h, io.LimitReader(f, blobs.MaxChunkSize)); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno put: hash chunk %d: %v\n", i, err)
			return 1
		}
		chunkHashes = append(chunkHashes, hex.EncodeToString(h.Sum(nil)))
	}

	initReq := drive.InitUploadRequest{
		Path:              remotePath,
		TotalSize:         totalSize,
		CreateOnly:        *createOnly,
		ForceConflictCopy: *forceConflict,
		ClientMode:        "api",
		ChunkHashes:       chunkHashes,
		IdempotencyKey:    uuid.NewString(),
	}
	if *expectedRev >= 0 {
		v := *expectedRev
		initReq.ExpectedRevision = &v
	}
	if *executable {
		b := true
		initReq.Executable = &b
	}

	var initRes drive.InitUploadResult
	if err := client.doJSON(http.MethodPost, "/api/v1/uploads", initReq, &initRes); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno put: init upload: %v\n", err)
		return 1
	}

	for _, idx := range initRes.MissingChunks {
		offset := int64(idx) * blobs.MaxChunkSize
		chunkSize := int64(blobs.MaxChunkSize)
		if rem := totalSize - offset; rem < chunkSize {
			chunkSize = rem
		}
		sr := io.NewSectionReader(f, offset, chunkSize)
		chunkURL := fmt.Sprintf("%s/api/v1/uploads/%s/chunks/%d", client.baseURL, initRes.UploadID, idx)
		req, err := http.NewRequest(http.MethodPut, chunkURL, sr)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno put: build chunk %d request: %v\n", idx, err)
			return 1
		}
		req.ContentLength = chunkSize
		req.Header.Set("Authorization", "Bearer "+client.token)
		req.Header.Set("X-Chunk-SHA256", chunkHashes[idx])
		req.Header.Set("Content-Type", "application/octet-stream")

		resp, err := client.http.Do(req)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno put: upload chunk %d: %v\n", idx, err)
			return 1
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_, _ = fmt.Fprintf(stderr, "onno put: chunk %d: %v\n", idx, formatAPIError(resp.StatusCode, respBody))
			return 1
		}
	}

	var meta drive.EntryMeta
	commitBody := map[string]string{"idempotency_key": initReq.IdempotencyKey}
	if err := client.doJSON(http.MethodPost, fmt.Sprintf("/api/v1/uploads/%s/commit", initRes.UploadID), commitBody, &meta); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno put: commit: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "%s (rev %d, %d bytes, sha256 %s)\n", meta.PathNFC, meta.Revision, meta.Size, meta.SHA256)
	return 0
}

func runMV(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mv", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	expectedRev := fs.Int("expected-revision", -1, "require source file to be at this revision")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno mv [flags] <source-path> <dest-path>")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno mv: %v\n", err)
		return 1
	}

	req := drive.MoveRequest{
		SourcePath: fs.Arg(0),
		DestPath:   fs.Arg(1),
	}
	if *expectedRev >= 0 {
		v := *expectedRev
		req.ExpectedRevision = &v
	}

	var meta drive.EntryMeta
	if err := client.doJSON(http.MethodPost, "/api/v1/files/move", req, &meta); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno mv: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "moved to %s\n", meta.PathNFC)
	return 0
}

func runRM(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or saved config)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or saved config)")
	configPath := fs.String("config", "", "path to client config file (defaults to ~/.onno/client.json)")
	expectedRev := fs.Int("expected-revision", -1, "require target file to be at this revision")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno rm [flags] <remote-path>")
		return 2
	}

	client, err := newCLIClientWithConfig(*rawURL, *rawToken, *configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno rm: %v\n", err)
		return 1
	}

	req := drive.DeleteRequest{
		Path: fs.Arg(0),
	}
	if *expectedRev >= 0 {
		v := *expectedRev
		req.ExpectedRevision = &v
	}

	if err := client.doJSON(http.MethodDelete, "/api/v1/files", req, nil); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno rm: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "deleted %s\n", req.Path)
	return 0
}
