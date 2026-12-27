package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

// TestScaleEnvelope100kFiles verifies the spec/02-architecture.md §8 & spec/07-testing.md §5 target:
// - 100,000 files in a single hub
// - 50 concurrent devices/agents generating >= 20 ops/s total mixed workload
// - p95 API/search latency < 500 ms, 0 SQLITE_BUSY errors, 0 OOM / unexpected errors.
// Guarded by ONNO_RUN_SCALE=1 so normal `go test` runs fast.
func TestScaleEnvelope100kFiles(t *testing.T) {
	if os.Getenv("ONNO_RUN_SCALE") != "1" {
		t.Skip("set ONNO_RUN_SCALE=1 to run the 100,000-file scale envelope benchmark")
	}

	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	authSvc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, needed, err := authSvc.InitSetupCode(ctx)
	if err != nil || !needed {
		_ = st.Close()
		t.Fatalf("init setup code: needed=%v err=%v", needed, err)
	}
	admin, _, err := authSvc.SetupAdmin(ctx, setupCode, "admin", "scale-benchmark-password-123", "127.0.0.1")
	if err != nil {
		_ = st.Close()
		t.Fatalf("setup admin: %v", err)
	}
	adminPrin := &auth.Principal{User: *admin, IsSession: true}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-scale",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dir,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new server: %v", err)
	}
	hs := httptest.NewServer(srv.Handler())
	defer func() {
		hs.Close()
		srv.Drive().Close()
		_ = st.Close()
	}()

	// Seed 100,000 files across 100 directories (1,000 files per dir) in batched SQLite transactions.
	const (
		numDirs      = 100
		filesPerDir  = 1000
		totalFiles   = numDirs * filesPerDir
		batchSize    = 5000
	)
	seedStart := time.Now()
	seedChunkContent := []byte("onno scale benchmark payload content for 100k file envelope verification\n")
	chunkSum := sha256.Sum256(seedChunkContent)
	chunkHash := hex.EncodeToString(chunkSum[:])

	// Store the shared blob once on disk so any content read succeeds cleanly.
	blobDir := filepath.Join(dir, "blobs", chunkHash[:2])
	if err := os.MkdirAll(blobDir, 0o700); err != nil {
		t.Fatalf("mkdir blobDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, chunkHash), seedChunkContent, 0o600); err != nil {
		t.Fatalf("write seed blob: %v", err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	writer := st.Writer()

	// Insert chunk row and 100 directory entries.
	dirIDs := make([]string, numDirs)
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin seed dirs tx: %v", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO chunks (chunk_hash, size_bytes, created_at) VALUES (?, ?, ?)`,
		chunkHash, len(seedChunkContent), nowStr); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert seed chunk: %v", err)
	}
	for d := 0; d < numDirs; d++ {
		dirID := uuid.NewString()
		dirIDs[d] = dirID
		p := fmt.Sprintf("/dir-%03d", d)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, created_at, updated_at)
			 VALUES (?, NULL, ?, ?, 1, ?, ?)`,
			dirID, p, strings.ToLower(p), nowStr, nowStr); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert dir %s: %v", p, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed dirs: %v", err)
	}

	// Batch insert 100,000 files + revisions + revision_chunks + FTS5 index rows.
	for start := 0; start < totalFiles; start += batchSize {
		end := start + batchSize
		if end > totalFiles {
			end = totalFiles
		}
		btx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin batch %d: %v", start, err)
		}
		stmtEntry, err := btx.PrepareContext(ctx,
			`INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, current_revision_id, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 0, ?, ?, ?)`)
		if err != nil {
			_ = btx.Rollback()
			t.Fatalf("prepare entry: %v", err)
		}
		stmtRev, err := btx.PrepareContext(ctx,
			`INSERT INTO revisions (id, entry_id, rev_num, size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at)
			 VALUES (?, ?, 1, ?, ?, 'text/plain', 'person', 'admin', 'seeder', ?)`)
		if err != nil {
			_ = btx.Rollback()
			t.Fatalf("prepare rev: %v", err)
		}
		stmtRC, err := btx.PrepareContext(ctx,
			`INSERT INTO revision_chunks (revision_id, chunk_index, chunk_hash, chunk_size) VALUES (?, 0, ?, ?)`)
		if err != nil {
			_ = btx.Rollback()
			t.Fatalf("prepare rc: %v", err)
		}
		stmtFTS, err := btx.PrepareContext(ctx,
			`INSERT INTO entries_fts (entry_id, path_nfc, content) VALUES (?, ?, ?)`)
		if err != nil {
			_ = btx.Rollback()
			t.Fatalf("prepare fts: %v", err)
		}
		stmtFTSMap, err := btx.PrepareContext(ctx,
			`INSERT INTO fts_rowid_map (entry_id, fts_rowid) VALUES (?, ?)`)
		if err != nil {
			_ = btx.Rollback()
			t.Fatalf("prepare fts map: %v", err)
		}

		for i := start; i < end; i++ {
			d := i / filesPerDir
			f := i % filesPerDir
			entryID := uuid.NewString()
			revID := uuid.NewString()
			p := fmt.Sprintf("/dir-%03d/file-%04d.txt", d, f)
			ftsContent := ""
			if f == 42 {
				ftsContent = fmt.Sprintf("needle-%03d searchable document in dir-%03d", d, d)
			}
			if _, err := stmtEntry.ExecContext(ctx, entryID, dirIDs[d], p, strings.ToLower(p), revID, nowStr, nowStr); err != nil {
				_ = btx.Rollback()
				t.Fatalf("exec entry %d: %v", i, err)
			}
			if _, err := stmtRev.ExecContext(ctx, revID, entryID, len(seedChunkContent), chunkHash, nowStr); err != nil {
				_ = btx.Rollback()
				t.Fatalf("exec rev %d: %v", i, err)
			}
			if _, err := stmtRC.ExecContext(ctx, revID, chunkHash, len(seedChunkContent)); err != nil {
				_ = btx.Rollback()
				t.Fatalf("exec rc %d: %v", i, err)
			}
			ftsRes, err := stmtFTS.ExecContext(ctx, entryID, p, ftsContent)
			if err != nil {
				_ = btx.Rollback()
				t.Fatalf("exec fts %d: %v", i, err)
			}
			ftsRowID, err := ftsRes.LastInsertId()
			if err != nil {
				_ = btx.Rollback()
				t.Fatalf("fts rowid %d: %v", i, err)
			}
			if _, err := stmtFTSMap.ExecContext(ctx, entryID, ftsRowID); err != nil {
				_ = btx.Rollback()
				t.Fatalf("exec fts map %d: %v", i, err)
			}
		}
		_ = stmtEntry.Close()
		_ = stmtRev.Close()
		_ = stmtRC.Close()
		_ = stmtFTS.Close()
		_ = stmtFTSMap.Close()
		if err := btx.Commit(); err != nil {
			t.Fatalf("commit batch %d: %v", start, err)
		}
	}
	seedElapsed := time.Since(seedStart)

	var seededCount int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM entries WHERE is_dir = 0 AND deleted_at IS NULL`).Scan(&seededCount); err != nil {
		t.Fatalf("count seeded files: %v", err)
	}
	if seededCount != totalFiles {
		t.Fatalf("seeded file count = %d, want %d", seededCount, totalFiles)
	}
	t.Logf("Seeded %d files (+%d dirs + FTS5) in %v", seededCount, numDirs, seedElapsed)

	// Mint 50 concurrent client tokens (40 device + 10 agent).
	const numClients = 50
	tokens := make([]string, numClients)
	for i := 0; i < numClients; i++ {
		tokType := store.TokenTypeDevice
		actorType := store.ActorTypePerson
		actorName := fmt.Sprintf("user-%02d", i)
		deviceName := fmt.Sprintf("device-%02d", i)
		if i >= 40 {
			tokType = store.TokenTypeAgent
			actorType = store.ActorTypeAgent
			actorName = fmt.Sprintf("agent-%02d", i)
			deviceName = ""
		}
		_, raw, err := authSvc.CreateToken(ctx, adminPrin, auth.CreateTokenRequest{
			Label:      fmt.Sprintf("scale-client-%02d", i),
			TokenType:  tokType,
			ActorType:  actorType,
			ActorName:  actorName,
			DeviceName: deviceName,
			Grants:     []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
		}, "127.0.0.1")
		if err != nil {
			t.Fatalf("create token %d: %v", i, err)
		}
		tokens[i] = raw
	}

	httpClient := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 100,
			IdleConnTimeout:     30 * time.Second,
		},
	}

	const runDuration = 15 * time.Second
	var (
		latMu         sync.Mutex
		latencies     []time.Duration
		totalOps      atomic.Int64
		sqliteBusyErr atomic.Int64
		unexpectedErr atomic.Int64
		firstErrMu    sync.Mutex
		firstErrMsg   string
	)
	recordErr := func(msg string) {
		if strings.Contains(strings.ToUpper(msg), "SQLITE_BUSY") || strings.Contains(strings.ToLower(msg), "database is locked") {
			sqliteBusyErr.Add(1)
		}
		unexpectedErr.Add(1)
		firstErrMu.Lock()
		if firstErrMsg == "" {
			firstErrMsg = msg
		}
		firstErrMu.Unlock()
	}

	runStart := time.Now()
	deadline := runStart.Add(runDuration)
	var wg sync.WaitGroup

	for w := 0; w < numClients; w++ {
		wg.Add(1)
		go func(workerID int, tok string) {
			defer wg.Done()
			// Stagger workers evenly over 1s so traffic is smooth.
			time.Sleep(time.Duration(workerID*20) * time.Millisecond)

			iter := 0
			for time.Now().Before(deadline) {
				opStart := time.Now()
				opKind := (workerID + iter) % 20
				var req *http.Request
				var err error

				switch {
				case opKind < 7: // 35% directory list
					dirIdx := (workerID*7 + iter) % numDirs
					u := fmt.Sprintf("%s/api/v1/entries?path=%s&limit=50", hs.URL, url.QueryEscape(fmt.Sprintf("/dir-%03d", dirIdx)))
					req, err = http.NewRequest(http.MethodGet, u, nil)
				case opKind < 12: // 25% file meta
					dirIdx := (workerID*3 + iter) % numDirs
					fileIdx := (workerID*13 + iter*17) % filesPerDir
					u := fmt.Sprintf("%s/api/v1/files/meta?path=%s", hs.URL, url.QueryEscape(fmt.Sprintf("/dir-%03d/file-%04d.txt", dirIdx, fileIdx)))
					req, err = http.NewRequest(http.MethodGet, u, nil)
				case opKind < 17: // 25% FTS5 search
					dirIdx := (workerID*5 + iter) % numDirs
					u := fmt.Sprintf("%s/api/v1/search?q=%s&limit=20", hs.URL, url.QueryEscape(fmt.Sprintf("needle-%03d", dirIdx)))
					req, err = http.NewRequest(http.MethodGet, u, nil)
				default: // 15% small write (init + put chunk + commit)
					writePayload := []byte(fmt.Sprintf("scale-write worker=%02d iter=%d\n", workerID, iter))
					sum := sha256.Sum256(writePayload)
					h := hex.EncodeToString(sum[:])
					initBody, _ := json.Marshal(drive.InitUploadRequest{
						Path:        fmt.Sprintf("/writes/w-%02d-%04d.txt", workerID, iter),
						TotalSize:   int64(len(writePayload)),
						ChunkHashes: []string{h},
					})
					initReq, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/uploads", bytes.NewReader(initBody))
					initReq.Header.Set("Authorization", "Bearer "+tok)
					initReq.Header.Set("Content-Type", "application/json")
					initResp, ierr := httpClient.Do(initReq)
					if ierr != nil {
						recordErr(fmt.Sprintf("init upload err: %v", ierr))
						iter++
						continue
					}
					ib, _ := io.ReadAll(initResp.Body)
					_ = initResp.Body.Close()
					if initResp.StatusCode != http.StatusCreated {
						recordErr(fmt.Sprintf("init upload HTTP %d: %s", initResp.StatusCode, string(ib)))
						iter++
						continue
					}
					var initRes drive.InitUploadResult
					if err := json.Unmarshal(ib, &initRes); err != nil {
						recordErr(fmt.Sprintf("unmarshal init: %v", err))
						iter++
						continue
					}
					if len(initRes.MissingChunks) > 0 {
						putReq, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/v1/uploads/%s/chunks/0", hs.URL, initRes.UploadID), bytes.NewReader(writePayload))
						putReq.Header.Set("Authorization", "Bearer "+tok)
						putReq.Header.Set("X-Chunk-SHA256", h)
						putResp, perr := httpClient.Do(putReq)
						if perr != nil {
							recordErr(fmt.Sprintf("put chunk err: %v", perr))
							iter++
							continue
						}
						pb, _ := io.ReadAll(putResp.Body)
						_ = putResp.Body.Close()
						if putResp.StatusCode != http.StatusOK {
							recordErr(fmt.Sprintf("put chunk HTTP %d: %s", putResp.StatusCode, string(pb)))
							iter++
							continue
						}
					}
					commitReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/uploads/%s/commit", hs.URL, initRes.UploadID), bytes.NewReader([]byte(`{}`)))
					commitReq.Header.Set("Authorization", "Bearer "+tok)
					commitReq.Header.Set("Content-Type", "application/json")
					commitResp, cerr := httpClient.Do(commitReq)
					if cerr != nil {
						recordErr(fmt.Sprintf("commit err: %v", cerr))
						iter++
						continue
					}
					cb, _ := io.ReadAll(commitResp.Body)
					_ = commitResp.Body.Close()
					if commitResp.StatusCode != http.StatusOK {
						recordErr(fmt.Sprintf("commit HTTP %d: %s", commitResp.StatusCode, string(cb)))
						iter++
						continue
					}

					dur := time.Since(opStart)
					latMu.Lock()
					latencies = append(latencies, dur)
					latMu.Unlock()
					totalOps.Add(1)
					iter++
					// Pace ~1.0s per worker => ~50 ops/s across 50 concurrent workers (>= 20 ops/s target).
					if sleepFor := 900*time.Millisecond - dur; sleepFor > 0 {
						time.Sleep(sleepFor)
					}
					continue
				}

				if err != nil {
					recordErr(fmt.Sprintf("build req: %v", err))
					iter++
					continue
				}
				req.Header.Set("Authorization", "Bearer "+tok)
				resp, err := httpClient.Do(req)
				if err != nil {
					recordErr(fmt.Sprintf("do req: %v", err))
					iter++
					continue
				}
				rb, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					recordErr(fmt.Sprintf("%s HTTP %d: %s", req.URL.Path, resp.StatusCode, string(rb)))
					iter++
					continue
				}

				dur := time.Since(opStart)
				latMu.Lock()
				latencies = append(latencies, dur)
				latMu.Unlock()
				totalOps.Add(1)
				iter++

				if sleepFor := 900*time.Millisecond - dur; sleepFor > 0 {
					time.Sleep(sleepFor)
				}
			}
		}(w, tokens[w])
	}

	wg.Wait()
	elapsed := time.Since(runStart)

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	if len(latencies) == 0 {
		t.Fatalf("no operations completed")
	}
	p50 := latencies[len(latencies)*50/100]
	p95 := latencies[len(latencies)*95/100]
	p99 := latencies[len(latencies)*99/100]
	opsPerSec := float64(totalOps.Load()) / elapsed.Seconds()

	t.Logf("Scale Envelope Results (100,000 files, 50 concurrent clients, %v):", elapsed.Round(time.Millisecond))
	t.Logf("  Total ops:        %d (%.1f ops/s; target >= 20 ops/s)", totalOps.Load(), opsPerSec)
	t.Logf("  Latency p50/p95/p99: %v / %v / %v (target p95 < 500ms)", p50.Round(time.Microsecond), p95.Round(time.Microsecond), p99.Round(time.Microsecond))
	t.Logf("  SQLITE_BUSY errs: %d (target 0)", sqliteBusyErr.Load())
	t.Logf("  Unexpected errs:  %d (target 0)", unexpectedErr.Load())

	if opsPerSec < 20.0 {
		t.Fatalf("throughput %.1f ops/s < 20.0 ops/s target", opsPerSec)
	}
	if p95 >= 500*time.Millisecond {
		t.Fatalf("p95 latency %v >= 500ms target", p95)
	}
	if sqliteBusyErr.Load() != 0 {
		t.Fatalf("encountered %d SQLITE_BUSY errors (first: %s)", sqliteBusyErr.Load(), firstErrMsg)
	}
	if unexpectedErr.Load() != 0 {
		t.Fatalf("encountered %d unexpected errors (first: %s)", unexpectedErr.Load(), firstErrMsg)
	}
}

// TestStream10GiBRSS verifies the spec/02-architecture.md §8 & spec/07-testing.md §5 target:
// Stream-upload and stream-download a real 10 GiB file (2,560 x 4 MiB unique chunks) while
// asserting process RSS stays <= 256 MiB throughout.
// Guarded by ONNO_RUN_10GIB=1. Cleans up temp files immediately upon completion.
func TestStream10GiBRSS(t *testing.T) {
	if os.Getenv("ONNO_RUN_10GIB") != "1" {
		t.Skip("set ONNO_RUN_10GIB=1 to run the real 10 GiB streaming RSS benchmark")
	}

	const (
		chunkSize  = blobs.MaxChunkSize // 4 MiB
		numChunks  = 2560               // 2,560 * 4 MiB = 10 GiB
		totalBytes = int64(chunkSize) * numChunks
		maxRSS     = 256 * 1024 * 1024 // 256 MiB
	)

	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	authSvc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, needed, err := authSvc.InitSetupCode(ctx)
	if err != nil || !needed {
		_ = st.Close()
		t.Fatalf("init setup code: needed=%v err=%v", needed, err)
	}
	admin, _, err := authSvc.SetupAdmin(ctx, setupCode, "admin", "stream-10gib-password-123", "127.0.0.1")
	if err != nil {
		_ = st.Close()
		t.Fatalf("setup admin: %v", err)
	}
	adminPrin := &auth.Principal{User: *admin, IsSession: true}
	_, rawToken, err := authSvc.CreateToken(ctx, adminPrin, auth.CreateTokenRequest{
		Label:      "stream-10gib-device",
		TokenType:  store.TokenTypeDevice,
		ActorType:  store.ActorTypePerson,
		ActorName:  "admin",
		DeviceName: "streamer",
		Grants:     []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		_ = st.Close()
		t.Fatalf("create token: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-10gib",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dir,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new server: %v", err)
	}
	hs := httptest.NewServer(srv.Handler())
	defer func() {
		hs.Close()
		srv.Drive().Close()
		_ = st.Close()
		_ = os.RemoveAll(dir)
	}()

	// Sample process RSS and Go HeapAlloc every 250ms throughout the 10 GiB upload & download.
	var (
		peakRSS   atomic.Uint64
		peakHeap  atomic.Uint64
		stopWatch = make(chan struct{})
		watchDone = make(chan struct{})
	)
	sampleMem := func() {
		if rss := processRSSBytes(); rss > 0 {
			for {
				cur := peakRSS.Load()
				if rss <= cur || peakRSS.CompareAndSwap(cur, rss) {
					break
				}
			}
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		for {
			cur := peakHeap.Load()
			if ms.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, ms.HeapAlloc) {
				break
			}
		}
	}
	sampleMem()
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				sampleMem()
			case <-stopWatch:
				return
			}
		}
	}()

	// Deterministic 4 MiB chunk generator reusing a single 4 MiB buffer.
	chunkBuf := make([]byte, chunkSize)
	for i := 8; i < len(chunkBuf); i++ {
		chunkBuf[i] = byte((i * 31) & 0xff)
	}
	fillChunk := func(idx uint64) []byte {
		binary.LittleEndian.PutUint64(chunkBuf[:8], idx)
		return chunkBuf
	}

	// Precompute chunk hashes + expected whole-file SHA-256 without buffering the file.
	hashStart := time.Now()
	chunkHashes := make([]string, numChunks)
	wholeHasher := sha256.New()
	for i := 0; i < numChunks; i++ {
		buf := fillChunk(uint64(i))
		sum := sha256.Sum256(buf)
		chunkHashes[i] = hex.EncodeToString(sum[:])
		_, _ = wholeHasher.Write(buf)
	}
	expectedWholeSHA := hex.EncodeToString(wholeHasher.Sum(nil))
	t.Logf("Precomputed %d unique 4 MiB chunk hashes (10 GiB) in %v", numChunks, time.Since(hashStart).Round(time.Millisecond))

	httpClient := &http.Client{
		Timeout: 0, // streaming
		Transport: &http.Transport{
			MaxIdleConns:        4,
			MaxIdleConnsPerHost: 4,
		},
	}

	// 1. Init chunked upload session for 10 GiB.
	uploadStart := time.Now()
	initBody, err := json.Marshal(drive.InitUploadRequest{
		Path:        "/large/ten-gib.bin",
		TotalSize:   totalBytes,
		ChunkHashes: chunkHashes,
	})
	if err != nil {
		t.Fatalf("marshal init: %v", err)
	}
	initReq, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/uploads", bytes.NewReader(initBody))
	initReq.Header.Set("Authorization", "Bearer "+rawToken)
	initReq.Header.Set("Content-Type", "application/json")
	initResp, err := httpClient.Do(initReq)
	if err != nil {
		t.Fatalf("init upload: %v", err)
	}
	initRaw, _ := io.ReadAll(initResp.Body)
	_ = initResp.Body.Close()
	if initResp.StatusCode != http.StatusCreated {
		t.Fatalf("init upload HTTP %d: %s", initResp.StatusCode, string(initRaw))
	}
	var initRes drive.InitUploadResult
	if err := json.Unmarshal(initRaw, &initRes); err != nil {
		t.Fatalf("unmarshal init: %v", err)
	}

	// 2. Stream all 2,560 unique 4 MiB chunks sequentially reusing chunkBuf.
	for _, idx := range initRes.MissingChunks {
		buf := fillChunk(uint64(idx))
		req, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/v1/uploads/%s/chunks/%d", hs.URL, initRes.UploadID, idx), bytes.NewReader(buf))
		req.Header.Set("Authorization", "Bearer "+rawToken)
		req.Header.Set("X-Chunk-SHA256", chunkHashes[idx])
		req.ContentLength = int64(len(buf))
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("put chunk %d: %v", idx, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("put chunk %d HTTP %d", idx, resp.StatusCode)
		}
	}

	// 3. Commit upload.
	commitReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/uploads/%s/commit", hs.URL, initRes.UploadID), bytes.NewReader([]byte(`{}`)))
	commitReq.Header.Set("Authorization", "Bearer "+rawToken)
	commitReq.Header.Set("Content-Type", "application/json")
	commitResp, err := httpClient.Do(commitReq)
	if err != nil {
		t.Fatalf("commit upload: %v", err)
	}
	commitRaw, _ := io.ReadAll(commitResp.Body)
	_ = commitResp.Body.Close()
	if commitResp.StatusCode != http.StatusOK {
		t.Fatalf("commit upload HTTP %d: %s", commitResp.StatusCode, string(commitRaw))
	}
	var committed drive.EntryMeta
	if err := json.Unmarshal(commitRaw, &committed); err != nil {
		t.Fatalf("unmarshal commit: %v", err)
	}
	if committed.Size != totalBytes || committed.SHA256 != expectedWholeSHA {
		t.Fatalf("committed meta mismatch: size=%d (want %d) sha=%s (want %s)", committed.Size, totalBytes, committed.SHA256, expectedWholeSHA)
	}
	uploadElapsed := time.Since(uploadStart)

	// 4. Stream-download all 10 GiB and verify exact byte count + SHA-256.
	downloadStart := time.Now()
	dlReq, _ := http.NewRequest(http.MethodGet, hs.URL+"/api/v1/files/content?path="+url.QueryEscape("/large/ten-gib.bin"), nil)
	dlReq.Header.Set("Authorization", "Bearer "+rawToken)
	dlResp, err := httpClient.Do(dlReq)
	if err != nil {
		t.Fatalf("download 10 GiB: %v", err)
	}
	if dlResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(dlResp.Body)
		_ = dlResp.Body.Close()
		t.Fatalf("download HTTP %d: %s", dlResp.StatusCode, string(b))
	}
	dlHasher := sha256.New()
	copyBuf := make([]byte, 1024*1024) // 1 MiB copy buffer
	written, err := io.CopyBuffer(dlHasher, dlResp.Body, copyBuf)
	_ = dlResp.Body.Close()
	if err != nil {
		t.Fatalf("stream read 10 GiB: %v", err)
	}
	downloadElapsed := time.Since(downloadStart)
	gotSHA := hex.EncodeToString(dlHasher.Sum(nil))
	if written != totalBytes {
		t.Fatalf("downloaded %d bytes, want %d", written, totalBytes)
	}
	if gotSHA != expectedWholeSHA {
		t.Fatalf("downloaded SHA-256 %s != expected %s", gotSHA, expectedWholeSHA)
	}

	sampleMem()
	close(stopWatch)
	<-watchDone

	rssMiB := float64(peakRSS.Load()) / (1024 * 1024)
	heapMiB := float64(peakHeap.Load()) / (1024 * 1024)
	t.Logf("10 GiB Streaming Results (hub + client in-process):")
	t.Logf("  Upload 10 GiB:   %v (%.1f MiB/s)", uploadElapsed.Round(time.Millisecond), (10240.0 / uploadElapsed.Seconds()))
	t.Logf("  Download 10 GiB: %v (%.1f MiB/s)", downloadElapsed.Round(time.Millisecond), (10240.0 / downloadElapsed.Seconds()))
	t.Logf("  Peak OS RSS:     %.2f MiB (target <= 256.00 MiB)", rssMiB)
	t.Logf("  Peak HeapAlloc:  %.2f MiB", heapMiB)

	if peakRSS.Load() > maxRSS {
		t.Fatalf("peak OS RSS %.2f MiB exceeded 256 MiB target", rssMiB)
	}
}
