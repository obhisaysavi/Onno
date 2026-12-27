package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
)

func createMemberWithBearer(t *testing.T, h http.Handler, adminCookies []*http.Cookie, adminCSRF, username string, grants []map[string]string) string {
	t.Helper()
	invRes := doJSON(t, h, http.MethodPost, "/api/v1/invites", map[string]any{
		"username_hint": username,
		"grants":        grants,
	}, map[string]string{csrfHeaderName: adminCSRF}, adminCookies, "127.0.0.1:1000")
	if invRes.Code != http.StatusCreated {
		t.Fatalf("create invite %s status=%d body=%s", username, invRes.Code, invRes.Body.String())
	}
	var invBody struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(invRes.Body.Bytes(), &invBody)

	accRes := doJSON(t, h, http.MethodPost, "/api/v1/invites/accept", map[string]any{
		"token":    invBody.Token,
		"username": username,
		"password": "MemberPassphrase!2026",
	}, nil, nil, "127.0.0.1:1000")
	if accRes.Code != http.StatusCreated {
		t.Fatalf("accept invite %s status=%d body=%s", username, accRes.Code, accRes.Body.String())
	}
	var accBody struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(accRes.Body.Bytes(), &accBody)
	memberCookies := accRes.Result().Cookies()

	tokRes := doJSON(t, h, http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":      username + "-api",
		"token_type": "api",
		"grants":     grants,
	}, map[string]string{csrfHeaderName: accBody.CSRFToken}, memberCookies, "127.0.0.1:1000")
	if tokRes.Code != http.StatusCreated {
		t.Fatalf("create token %s status=%d body=%s", username, tokRes.Code, tokRes.Body.String())
	}
	var tokBody struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.Unmarshal(tokRes.Body.Bytes(), &tokBody)
	return tokBody.BearerToken
}

func TestHTTPAdversarialDedupOracleAndCrossUserSessionAccess(t *testing.T) {
	_, srv, _, adminCookies, adminCSRF := setupAdminWithBearer(t, ServerConfig{AllowInsecureHTTP: true})
	h := srv.Handler()

	aliceBearer := createMemberWithBearer(t, h, adminCookies, adminCSRF, "alice", []map[string]string{
		{"path_prefix": "/alice", "mode": "write"},
	})
	bobBearer := createMemberWithBearer(t, h, adminCookies, adminCSRF, "bob", []map[string]string{
		{"path_prefix": "/bob", "mode": "write"},
	})

	aliceHdr := map[string]string{"Authorization": "Bearer " + aliceBearer}
	bobHdr := map[string]string{"Authorization": "Bearer " + bobBearer}

	secret := []byte("alice-super-secret-http-payload")
	secretHash := sha256HexBytes(secret)

	// Alice initializes an upload session.
	initA := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":         "/alice/secret.txt",
		"total_size":   len(secret),
		"chunk_hashes": []string{secretHash},
	}, aliceHdr, nil, "127.0.0.1:1000")
	if initA.Code != http.StatusCreated {
		t.Fatalf("Alice init status=%d body=%s", initA.Code, initA.Body.String())
	}
	var sessA drive.InitUploadResult
	_ = json.Unmarshal(initA.Body.Bytes(), &sessA)

	// Bob tries to PUT chunk into Alice's upload session -> MUST return 403!
	putReq := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/uploads/"+sessA.UploadID+"/chunks/0", bytes.NewReader(secret))
	putReq.Header.Set("Authorization", "Bearer "+bobBearer)
	putReq.Header.Set("X-Chunk-SHA256", secretHash)
	putRec := httptest.NewRecorder()
	h.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusForbidden {
		t.Fatalf("Bob PUT on Alice's upload session status=%d, want 403", putRec.Code)
	}

	// Bob tries to POST commit on Alice's upload session -> MUST return 403!
	commitB := doJSON(t, h, http.MethodPost, "/api/v1/uploads/"+sessA.UploadID+"/commit", nil, bobHdr, nil, "127.0.0.1:1000")
	if commitB.Code != http.StatusForbidden {
		t.Fatalf("Bob POST commit on Alice's upload session status=%d, want 403", commitB.Code)
	}

	// Alice uploads chunk and commits.
	putA := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/uploads/"+sessA.UploadID+"/chunks/0", bytes.NewReader(secret))
	putA.Header.Set("Authorization", "Bearer "+aliceBearer)
	putA.Header.Set("X-Chunk-SHA256", secretHash)
	putARec := httptest.NewRecorder()
	h.ServeHTTP(putARec, putA)
	if putARec.Code != http.StatusOK {
		t.Fatalf("Alice PUT chunk status=%d body=%s", putARec.Code, putARec.Body.String())
	}
	commitA := doJSON(t, h, http.MethodPost, "/api/v1/uploads/"+sessA.UploadID+"/commit", nil, aliceHdr, nil, "127.0.0.1:1000")
	if commitA.Code != http.StatusOK {
		t.Fatalf("Alice commit status=%d body=%s", commitA.Code, commitA.Body.String())
	}

	// Bob probes dedup oracle with Alice's chunk hash -> missing_chunks MUST contain 0.
	initB := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":         "/bob/probe.txt",
		"total_size":   len(secret),
		"chunk_hashes": []string{secretHash},
	}, bobHdr, nil, "127.0.0.1:1000")
	if initB.Code != http.StatusCreated {
		t.Fatalf("Bob init status=%d body=%s", initB.Code, initB.Body.String())
	}
	var sessB drive.InitUploadResult
	_ = json.Unmarshal(initB.Body.Bytes(), &sessB)
	if len(sessB.MissingChunks) != 1 || sessB.MissingChunks[0] != 0 {
		t.Fatalf("DEDUP ORACLE LEAK: Bob got missing_chunks=%v", sessB.MissingChunks)
	}

	// Bob probes chunk-by-hash endpoints -> MUST return 404.
	for _, ep := range []string{"/api/v1/blobs/" + secretHash, "/api/v1/chunks/" + secretHash} {
		probe := doJSON(t, h, http.MethodGet, ep, nil, bobHdr, nil, "127.0.0.1:1000")
		if probe.Code != http.StatusNotFound {
			t.Fatalf("GET %s status=%d, want 404", ep, probe.Code)
		}
	}
}

func TestHTTPAdversarialMalformedUploadsInvalidNamesAndBoundaries(t *testing.T) {
	_, srv, bearer, adminCookies, adminCSRF := setupAdminWithBearer(t, ServerConfig{AllowInsecureHTTP: true})
	h := srv.Handler()
	authHdr := map[string]string{"Authorization": "Bearer " + bearer}

	// 1. Invalid OS filenames rejected with 400 on uploads and folder creation.
	badPaths := []string{
		"/CON", "/CON.txt", "/NUL", "/LPT1", "/foo.", "/foo ",
		"/a:b", "/a*b", "/ctrl\x01name", "/a/../b",
	}
	for _, p := range badPaths {
		res := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
			"path":       p,
			"total_size": 1,
		}, authHdr, nil, "127.0.0.1:1000")
		if res.Code != http.StatusBadRequest {
			t.Errorf("InitUpload %q status=%d, want 400", p, res.Code)
		}
		fRes := doJSON(t, h, http.MethodPost, "/api/v1/folders", map[string]any{
			"path": p,
		}, authHdr, nil, "127.0.0.1:1000")
		if fRes.Code != http.StatusBadRequest {
			t.Errorf("CreateFolder %q status=%d, want 400", p, fRes.Code)
		}
	}

	// 2. Wrong X-Chunk-SHA256, missing header, > 4 MiB chunk, missing chunk on commit -> 400.
	data := []byte("hello-world")
	initRes := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":       "/badchunks/test.txt",
		"total_size": len(data),
	}, authHdr, nil, "127.0.0.1:1000")
	if initRes.Code != http.StatusCreated {
		t.Fatalf("init status=%d", initRes.Code)
	}
	var sess drive.InitUploadResult
	_ = json.Unmarshal(initRes.Body.Bytes(), &sess)

	// Missing X-Chunk-SHA256 -> 400.
	reqNoHdr := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/uploads/"+sess.UploadID+"/chunks/0", bytes.NewReader(data))
	reqNoHdr.Header.Set("Authorization", "Bearer "+bearer)
	recNoHdr := httptest.NewRecorder()
	h.ServeHTTP(recNoHdr, reqNoHdr)
	if recNoHdr.Code != http.StatusBadRequest {
		t.Fatalf("missing X-Chunk-SHA256 status=%d, want 400", recNoHdr.Code)
	}

	// Wrong X-Chunk-SHA256 -> 400.
	reqWrong := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/uploads/"+sess.UploadID+"/chunks/0", bytes.NewReader(data))
	reqWrong.Header.Set("Authorization", "Bearer "+bearer)
	reqWrong.Header.Set("X-Chunk-SHA256", sha256HexBytes([]byte("other")))
	recWrong := httptest.NewRecorder()
	h.ServeHTTP(recWrong, reqWrong)
	if recWrong.Code != http.StatusBadRequest {
		t.Fatalf("wrong X-Chunk-SHA256 status=%d, want 400", recWrong.Code)
	}

	// Chunk > 4 MiB -> 400.
	oversized := make([]byte, blobs.MaxChunkSize+1)
	reqBig := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/uploads/"+sess.UploadID+"/chunks/0", bytes.NewReader(oversized))
	reqBig.Header.Set("Authorization", "Bearer "+bearer)
	reqBig.Header.Set("X-Chunk-SHA256", sha256HexBytes(oversized))
	recBig := httptest.NewRecorder()
	h.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusBadRequest {
		t.Fatalf(">4MiB chunk status=%d, want 400", recBig.Code)
	}

	// Commit with missing chunk -> 400.
	commitMissing := doJSON(t, h, http.MethodPost, "/api/v1/uploads/"+sess.UploadID+"/commit", nil, authHdr, nil, "127.0.0.1:1000")
	if commitMissing.Code != http.StatusBadRequest {
		t.Fatalf("commit with missing chunk status=%d, want 400", commitMissing.Code)
	}

	// 3. client_mode=sync/mount rejected with 403 for API token.
	for _, mode := range []string{"sync", "mount"} {
		res := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
			"path":        "/mode-" + mode + ".txt",
			"total_size":  5,
			"client_mode": mode,
		}, authHdr, nil, "127.0.0.1:1000")
		if res.Code != http.StatusForbidden {
			t.Fatalf("API token client_mode=%s status=%d, want 403", mode, res.Code)
		}
	}

	// 4. force_conflict_copy=true rejected with 400 on Move and Delete (body & query).
	uploadFileViaHTTP(t, h, bearer, "/mvdel/a.txt", []byte("abc"))
	mvForce := doJSON(t, h, http.MethodPost, "/api/v1/files/move", map[string]any{
		"source_path":         "/mvdel/a.txt",
		"dest_path":           "/mvdel/b.txt",
		"force_conflict_copy": true,
	}, authHdr, nil, "127.0.0.1:1000")
	if mvForce.Code != http.StatusBadRequest {
		t.Fatalf("move with force_conflict_copy status=%d, want 400", mvForce.Code)
	}
	delForceBody := doJSON(t, h, http.MethodDelete, "/api/v1/files", map[string]any{
		"path":                "/mvdel/a.txt",
		"force_conflict_copy": true,
	}, authHdr, nil, "127.0.0.1:1000")
	if delForceBody.Code != http.StatusBadRequest {
		t.Fatalf("delete body force_conflict_copy status=%d, want 400", delForceBody.Code)
	}
	delForceQuery := doJSON(t, h, http.MethodDelete, "/api/v1/files?path=/mvdel/a.txt&force_conflict_copy=true", nil, authHdr, nil, "127.0.0.1:1000")
	if delForceQuery.Code != http.StatusBadRequest {
		t.Fatalf("delete query force_conflict_copy status=%d, want 400", delForceQuery.Code)
	}

	// 5. Move permission boundaries over HTTP: write src + read dst -> 403; read src + write dst -> 403.
	uploadFileViaHTTP(t, h, bearer, "/ro-dir/f.txt", []byte("1"))
	uploadFileViaHTTP(t, h, bearer, "/rw-dir/f.txt", []byte("2"))
	memberBearer := createMemberWithBearer(t, h, adminCookies, adminCSRF, "scoped", []map[string]string{
		{"path_prefix": "/ro-dir", "mode": "read"},
		{"path_prefix": "/rw-dir", "mode": "write"},
	})
	memberHdr := map[string]string{"Authorization": "Bearer " + memberBearer}

	mv1 := doJSON(t, h, http.MethodPost, "/api/v1/files/move", map[string]any{
		"source_path": "/rw-dir/f.txt",
		"dest_path":   "/ro-dir/f2.txt",
	}, memberHdr, nil, "127.0.0.1:1000")
	if mv1.Code != http.StatusForbidden {
		t.Fatalf("move write->read status=%d, want 403", mv1.Code)
	}
	mv2 := doJSON(t, h, http.MethodPost, "/api/v1/files/move", map[string]any{
		"source_path": "/ro-dir/f.txt",
		"dest_path":   "/rw-dir/f2.txt",
	}, memberHdr, nil, "127.0.0.1:1000")
	if mv2.Code != http.StatusForbidden {
		t.Fatalf("move read->write status=%d, want 403", mv2.Code)
	}
}

func TestHTTPAdversarialCrossChunkRangeAndConcurrentCommits(t *testing.T) {
	_, srv, bearer, _, _ := setupAdminWithBearer(t, ServerConfig{AllowInsecureHTTP: true})
	h := srv.Handler()
	authHdr := map[string]string{"Authorization": "Bearer " + bearer}

	// 1. Upload 2-chunk file (4 MiB + 64 KiB) with distinct marker bytes around the 4 MiB boundary.
	c0 := bytes.Repeat([]byte("X"), blobs.MaxChunkSize)
	copy(c0[blobs.MaxChunkSize-8:], []byte("ENDCHUNK"))
	c1 := bytes.Repeat([]byte("Y"), 64*1024)
	copy(c1[:8], []byte("NEXTCHNK"))

	h0, h1 := sha256HexBytes(c0), sha256HexBytes(c1)
	initRes := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":         "/range/multi.bin",
		"total_size":   len(c0) + len(c1),
		"chunk_hashes": []string{h0, h1},
	}, authHdr, nil, "127.0.0.1:1000")
	if initRes.Code != http.StatusCreated {
		t.Fatalf("init multi status=%d body=%s", initRes.Code, initRes.Body.String())
	}
	var sess drive.InitUploadResult
	_ = json.Unmarshal(initRes.Body.Bytes(), &sess)

	for idx, chunk := range [][]byte{c0, c1} {
		req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("http://127.0.0.1/api/v1/uploads/%s/chunks/%d", sess.UploadID, idx), bytes.NewReader(chunk))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("X-Chunk-SHA256", sha256HexBytes(chunk))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("put chunk %d status=%d body=%s", idx, rec.Code, rec.Body.String())
		}
	}
	commitRes := doJSON(t, h, http.MethodPost, "/api/v1/uploads/"+sess.UploadID+"/commit", nil, authHdr, nil, "127.0.0.1:1000")
	if commitRes.Code != http.StatusOK {
		t.Fatalf("commit multi status=%d body=%s", commitRes.Code, commitRes.Body.String())
	}

	// Cross-chunk HTTP Range: last 8 bytes of chunk 0 + first 8 bytes of chunk 1.
	start := blobs.MaxChunkSize - 8
	end := blobs.MaxChunkSize + 7
	rangeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/files/content?path=/range/multi.bin", nil)
	rangeReq.Header.Set("Authorization", "Bearer "+bearer)
	rangeReq.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	rangeRec := httptest.NewRecorder()
	h.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("cross-chunk Range status=%d, want 206", rangeRec.Code)
	}
	if rangeRec.Body.String() != "ENDCHUNKNEXTCHNK" {
		t.Fatalf("cross-chunk Range body=%q, want ENDCHUNKNEXTCHNK", rangeRec.Body.String())
	}

	// 2. 10 concurrent HTTP commits contending on expected_revision=1 -> 1x 200, 9x 409, 0x 500.
	uploadFileViaHTTP(t, h, bearer, "/http-contend/doc.txt", []byte("initial"))
	const workers = 10
	var okCount, conflictCount, otherCount atomic.Int32
	barrier := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf("concurrent-http-%d", id))
			ph := sha256HexBytes(payload)
			initR := doJSON(t, h, http.MethodPost, "/api/v1/uploads", map[string]any{
				"path":              "/http-contend/doc.txt",
				"total_size":        len(payload),
				"expected_revision": 1,
				"chunk_hashes":      []string{ph},
			}, authHdr, nil, "127.0.0.1:1000")
			if initR.Code != http.StatusCreated {
				otherCount.Add(1)
				return
			}
			var s drive.InitUploadResult
			_ = json.Unmarshal(initR.Body.Bytes(), &s)

			putR := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/uploads/"+s.UploadID+"/chunks/0", bytes.NewReader(payload))
			putR.Header.Set("Authorization", "Bearer "+bearer)
			putR.Header.Set("X-Chunk-SHA256", ph)
			putRec := httptest.NewRecorder()
			h.ServeHTTP(putRec, putR)
			if putRec.Code != http.StatusOK {
				otherCount.Add(1)
				return
			}

			<-barrier
			cR := doJSON(t, h, http.MethodPost, "/api/v1/uploads/"+s.UploadID+"/commit", nil, authHdr, nil, "127.0.0.1:1000")
			switch cR.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusConflict:
				conflictCount.Add(1)
			default:
				otherCount.Add(1)
			}
		}(i)
	}
	close(barrier)
	wg.Wait()
	if okCount.Load() != 1 || conflictCount.Load() != workers-1 || otherCount.Load() != 0 {
		t.Fatalf("HTTP concurrent commits: 200=%d 409=%d other=%d, want 1, %d, 0",
			okCount.Load(), conflictCount.Load(), otherCount.Load(), workers-1)
	}
}

func TestHTTPAdversarialS3CorruptionDetection(t *testing.T) {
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
		}
	}))
	defer s3Srv.Close()

	s3Store, err := blobs.NewS3Store(blobs.S3Config{
		Endpoint:        s3Srv.URL,
		Bucket:          "onno-corrupt",
		AccessKeyID:     "k",
		SecretAccessKey: "s",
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

	payload := []byte("clean-s3-bytes-before-corruption")
	meta := uploadFileViaHTTP(t, h, bearer, "/s3/corrupt.txt", payload)

	// Evict from local LRU cache and corrupt object in S3.
	s3Store.Cache().Delete(meta.SHA256)
	mu.Lock()
	for k := range objects {
		bad := append([]byte(nil), objects[k]...)
		bad[0] ^= 0xFF
		objects[k] = bad
	}
	mu.Unlock()

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/files/content?path=/s3/corrupt.txt", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	// Must NOT return the corrupted bytes!
	if rec.Code == http.StatusOK && bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("unexpectedly got original payload after S3 corruption")
	}
	if rec.Body.Len() == len(payload) && !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("BUG: HTTP served corrupted S3 bytes with status=%d body=%q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "lean-s3-bytes") {
		t.Fatalf("BUG: HTTP leaked corrupted S3 payload: status=%d body=%q", rec.Code, rec.Body.String())
	}
}
