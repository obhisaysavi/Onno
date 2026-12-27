package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
)

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func setupAdminWithBearer(t *testing.T, cfg ServerConfig) (*store.Store, *Server, string, []*http.Cookie, string) {
	t.Helper()
	st, _, srv, _, setupCode := setupTestServer(t, cfg)
	h := srv.Handler()

	res := doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   "AdminPassphrase!2026",
	}, nil, nil, "127.0.0.1:1000")
	if res.Code != http.StatusCreated {
		t.Fatalf("setup status = %d: %s", res.Code, res.Body.String())
	}
	var setupBody struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &setupBody)
	cookies := res.Result().Cookies()

	tokRes := doJSON(t, h, http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":      "cli-test",
		"token_type": "api",
		"grants":     []map[string]string{{"path_prefix": "/", "mode": "write"}},
	}, map[string]string{csrfHeaderName: setupBody.CSRFToken}, cookies, "127.0.0.1:1000")
	if tokRes.Code != http.StatusCreated {
		t.Fatalf("create token status = %d: %s", tokRes.Code, tokRes.Body.String())
	}
	var tokBody struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.Unmarshal(tokRes.Body.Bytes(), &tokBody)
	return st, srv, tokBody.BearerToken, cookies, setupBody.CSRFToken
}

func uploadFileViaHTTP(t *testing.T, h http.Handler, bearer, remotePath string, data []byte) drive.EntryMeta {
	t.Helper()
	hdrs := map[string]string{"Authorization": "Bearer " + bearer}
	chunkHash := sha256HexBytes(data)

	initRes := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":         remotePath,
		"total_size":   len(data),
		"chunk_hashes": []string{chunkHash},
	}, hdrs, nil, "127.0.0.1:1000")
	if initRes.Code != http.StatusCreated {
		t.Fatalf("init upload %s status=%d body=%s", remotePath, initRes.Code, initRes.Body.String())
	}
	var initBody drive.InitUploadResult
	_ = json.Unmarshal(initRes.Body.Bytes(), &initBody)

	for _, idx := range initBody.MissingChunks {
		req := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/uploads/"+initBody.UploadID+"/chunks/0", bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("X-Chunk-SHA256", chunkHash)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("put chunk %d status=%d body=%s", idx, rec.Code, rec.Body.String())
		}
	}

	commitRes := doJSON(t, h, http.MethodPost, "/api/v1/uploads/"+initBody.UploadID+"/commit", nil, hdrs, nil, "127.0.0.1:1000")
	if commitRes.Code != http.StatusOK {
		t.Fatalf("commit %s status=%d body=%s", remotePath, commitRes.Code, commitRes.Body.String())
	}
	var meta drive.EntryMeta
	_ = json.Unmarshal(commitRes.Body.Bytes(), &meta)
	return meta
}

func TestHTTPFilesCRUDRangeNosniffAndSafeContentDisposition(t *testing.T) {
	_, srv, bearer, cookies, csrf := setupAdminWithBearer(t, ServerConfig{AllowInsecureHTTP: true})
	h := srv.Handler()
	authHdr := map[string]string{"Authorization": "Bearer " + bearer}

	// 1. Create nested folder.
	res := doJSON(t, h, http.MethodPost, "/api/v1/folders", map[string]string{"path": "/docs/reports"}, authHdr, nil, "127.0.0.1:1000")
	if res.Code != http.StatusCreated {
		t.Fatalf("create folder status=%d body=%s", res.Code, res.Body.String())
	}

	// 2. Upload text, HTML, and SVG files.
	txtData := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	txtMeta := uploadFileViaHTTP(t, h, bearer, "/docs/reports/notes.txt", txtData)
	if txtMeta.Revision != 1 || txtMeta.Size != int64(len(txtData)) {
		t.Fatalf("unexpected txtMeta: %+v", txtMeta)
	}

	htmlData := []byte("<html><script>alert(1)</script></html>")
	uploadFileViaHTTP(t, h, bearer, "/docs/reports/evil.html", htmlData)

	svgData := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`)
	uploadFileViaHTTP(t, h, bearer, "/docs/reports/evil.svg", svgData)

	// 3. HTTP Range request on notes.txt -> 206 Partial Content + nosniff + inline (no attachment).
	rangeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/files/content?path=/docs/reports/notes.txt", nil)
	rangeReq.Header.Set("Authorization", "Bearer "+bearer)
	rangeReq.Header.Set("Range", "bytes=10-19")
	rangeRec := httptest.NewRecorder()
	h.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range status=%d, want 206", rangeRec.Code)
	}
	if rangeRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if rangeRec.Body.String() != "abcdefghij" {
		t.Fatalf("Range body=%q, want abcdefghij", rangeRec.Body.String())
	}
	if strings.Contains(rangeRec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("text/plain should not force attachment unless download=1")
	}

	// 4. HTML and SVG MUST force Content-Disposition: attachment AND X-Content-Type-Options: nosniff!
	for _, p := range []string{"/docs/reports/evil.html", "/docs/reports/evil.svg"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/files/content?path="+p, nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d", p, rec.Code)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s missing nosniff", p)
		}
		cd := rec.Header().Get("Content-Disposition")
		if !strings.HasPrefix(cd, "attachment") {
			t.Fatalf("%s Content-Disposition=%q, MUST start with attachment", p, cd)
		}
	}

	// 5. PATCH /api/v1/files/meta sets executable bit; stale expected_revision returns 409.
	rev1 := 1
	patchRes := doJSON(t, h, http.MethodPatch, "/api/v1/files/meta", map[string]any{
		"path":              "/docs/reports/notes.txt",
		"expected_revision": rev1,
		"executable":        true,
	}, authHdr, nil, "127.0.0.1:1000")
	if patchRes.Code != http.StatusOK {
		t.Fatalf("patch meta status=%d body=%s", patchRes.Code, patchRes.Body.String())
	}
	var patched drive.EntryMeta
	_ = json.Unmarshal(patchRes.Body.Bytes(), &patched)
	if !patched.Executable {
		t.Fatalf("expected executable=true after PATCH")
	}

	stalePatch := doJSON(t, h, http.MethodPatch, "/api/v1/files/meta", map[string]any{
		"path":              "/docs/reports/notes.txt",
		"expected_revision": 99,
		"executable":        false,
	}, authHdr, nil, "127.0.0.1:1000")
	if stalePatch.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale PATCH, got %d", stalePatch.Code)
	}

	// 6. List entries paginated.
	listRes := doJSON(t, h, http.MethodGet, "/api/v1/entries?path=/docs/reports&limit=2", nil, authHdr, nil, "127.0.0.1:1000")
	if listRes.Code != http.StatusOK {
		t.Fatalf("list entries status=%d body=%s", listRes.Code, listRes.Body.String())
	}
	var page1 drive.ListEntriesResult
	_ = json.Unmarshal(listRes.Body.Bytes(), &page1)
	if len(page1.Entries) != 2 || page1.NextCursor == "" {
		t.Fatalf("expected 2 entries and next_cursor, got len=%d cursor=%q", len(page1.Entries), page1.NextCursor)
	}

	// 7. CSRF required on cookie-authenticated mutations.
	noCSRF := doJSON(t, h, http.MethodPost, "/api/v1/folders", map[string]string{"path": "/csrf-fail"}, nil, cookies, "127.0.0.1:1000")
	if noCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF header, got %d", noCSRF.Code)
	}
	withCSRF := doJSON(t, h, http.MethodPost, "/api/v1/folders", map[string]string{"path": "/csrf-ok"}, map[string]string{csrfHeaderName: csrf}, cookies, "127.0.0.1:1000")
	if withCSRF.Code != http.StatusCreated {
		t.Fatalf("expected 201 with CSRF header, got %d", withCSRF.Code)
	}

	// 8. Move & Delete.
	mvRes := doJSON(t, h, http.MethodPost, "/api/v1/files/move", map[string]any{
		"source_path": "/docs/reports/notes.txt",
		"dest_path":   "/docs/notes-moved.txt",
	}, authHdr, nil, "127.0.0.1:1000")
	if mvRes.Code != http.StatusOK {
		t.Fatalf("move status=%d body=%s", mvRes.Code, mvRes.Body.String())
	}

	delRes := doJSON(t, h, http.MethodDelete, "/api/v1/files?path=/docs/notes-moved.txt", nil, authHdr, nil, "127.0.0.1:1000")
	if delRes.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", delRes.Code, delRes.Body.String())
	}

	// 9. Verify no chunk-by-hash read endpoint exists.
	chunkProbe := doJSON(t, h, http.MethodGet, "/api/v1/blobs/"+txtMeta.SHA256, nil, authHdr, nil, "127.0.0.1:1000")
	if chunkProbe.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on /api/v1/blobs/<hash>, got %d", chunkProbe.Code)
	}
}

func TestHTTPInsufficientStorage507AndMaxFileSize413(t *testing.T) {
	dir := t.TempDir()
	lowDiskStore, err := blobs.NewLocalStore(dir, blobs.LocalOptions{
		DiskSpaceFn: func(string) (blobs.DiskStats, error) {
			return blobs.DiskStats{TotalBytes: 100 << 30, FreeBytes: 512 << 20}, nil // 512 MiB < 5 GiB reserve
		},
	})
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	st, srv, bearer, _, _ := setupAdminWithBearer(t, ServerConfig{
		AllowInsecureHTTP: true,
		BlobStore:         lowDiskStore,
	})
	h := srv.Handler()
	authHdr := map[string]string{"Authorization": "Bearer " + bearer}

	// 507 Insufficient Storage on InitUpload when free space < reserve.
	res := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":       "/lowdisk.txt",
		"total_size": 1024,
	}, authHdr, nil, "127.0.0.1:1000")
	if res.Code != http.StatusInsufficientStorage {
		t.Fatalf("expected 507 Insufficient Storage, got %d: %s", res.Code, res.Body.String())
	}

	// Set admin max_file_size_bytes = 100 -> 413 Request Entity Too Large.
	settings := store.DefaultHubSettings()
	settings.MaxFileSizeBytes = 100
	if err := st.UpdateSettings(context.Background(), settings); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	res413 := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":       "/too-big.txt",
		"total_size": 101,
	}, authHdr, nil, "127.0.0.1:1000")
	if res413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 Request Entity Too Large, got %d: %s", res413.Code, res413.Body.String())
	}
}

func TestHTTPFullUploadDownloadAgainstS3Backend(t *testing.T) {
	// Spin up an in-process S3-compatible mock server.
	var mu sync.Mutex
	objects := map[string][]byte{}
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objects[r.URL.Path] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			if _, ok := objects[r.URL.Path]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := objects[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		case http.MethodDelete:
			delete(objects, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer s3Srv.Close()

	s3Store, err := blobs.NewS3Store(blobs.S3Config{
		Endpoint:        s3Srv.URL,
		Bucket:          "onno-e2e",
		AccessKeyID:     "testkey",
		SecretAccessKey: "testsecret",
		PathStyle:       true,
		CacheDir:        t.TempDir(),
		CacheMaxBytes:   16 << 20,
		DiskSpaceFn: func(string) (blobs.DiskStats, error) {
			return blobs.DiskStats{TotalBytes: 100 << 30, FreeBytes: 50 << 30}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}

	_, srv, bearer, _, _ := setupAdminWithBearer(t, ServerConfig{
		AllowInsecureHTTP: true,
		BlobStore:         s3Store,
	})
	h := srv.Handler()

	payload := []byte("stored-in-s3-and-proxied-by-onno-hub")
	meta := uploadFileViaHTTP(t, h, bearer, "/s3/hello.txt", payload)
	if meta.SHA256 != sha256HexBytes(payload) {
		t.Fatalf("unexpected sha256: %s", meta.SHA256)
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/files/content?path=/s3/hello.txt", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("S3 download failed: status=%d body=%q", rec.Code, rec.Body.String())
	}
}
