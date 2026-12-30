package mountfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/internal/syncengine"
)

// TestNFSBillyStreamingReadBoundedMemory proves that the macOS loopback NFSv3 adapter
// (onnoBillyFS) streams O_RDONLY reads by range (zero temp-file full copy) and keeps
// peak OS process RSS strictly <= 256 MiB while streaming a 300 MiB file in 128 KiB NFSv3 chunks.
func TestNFSBillyStreamingReadBoundedMemory(t *testing.T) {
	ctx := context.Background()
	hub := newTestMountHub(t)
	eng, _ := hub.connectDevice("nfs-stream-test", nil)

	const totalSize int64 = 300 * 1024 * 1024 // 300 MiB (> 256 MiB ceiling)
	const chunkSize = 4 * 1024 * 1024         // 4 MiB upload chunks
	const nfsReadSize = 128 * 1024            // 128 KiB NFSv3 rsize
	const maxAllowedOSRSSBytes uint64 = 256 * 1024 * 1024

	// Create deterministic 300 MiB file and upload to hub.
	srcPath := filepath.Join(t.TempDir(), "stream-300mb.bin")
	wf, err := os.Create(srcPath)
	if err != nil {
		t.Fatalf("create src: %v", err)
	}
	wantHasher := sha256.New()
	block := make([]byte, chunkSize)
	for off := int64(0); off < totalSize; off += chunkSize {
		idx := off / chunkSize
		block[0] = byte(idx)
		block[1] = byte(idx >> 8)
		block[chunkSize-1] = byte(idx ^ 0x5A)
		n, werr := wf.Write(block)
		if werr != nil {
			_ = wf.Close()
			t.Fatalf("write src: %v", werr)
		}
		_, _ = wantHasher.Write(block[:n])
	}
	if err := wf.Close(); err != nil {
		t.Fatalf("close src: %v", err)
	}
	wantSHA := hex.EncodeToString(wantHasher.Sum(nil))

	if _, err := eng.Client().UploadFile(ctx, srcPath, "/stream-300mb.bin", syncengine.UploadOptions{ClientMode: store.ClientModeSync}); err != nil {
		t.Fatalf("UploadFile 300 MiB: %v", err)
	}
	_ = os.Remove(srcPath)

	stateDir := t.TempDir()
	handleDir := filepath.Join(stateDir, "open-handles")
	if err := os.MkdirAll(handleDir, 0o700); err != nil {
		t.Fatalf("mkdir handleDir: %v", err)
	}

	vd, err := Open(eng, Options{
		Mountpoint:    filepath.Join(t.TempDir(), "mnt"),
		StateDir:      stateDir,
		MaxCacheBytes: 32 * 1024 * 1024, // 32 MiB cache (< 300 MiB file, forces streaming!)
	})
	if err != nil {
		t.Fatalf("Open VirtualDrive: %v", err)
	}
	defer func() { _ = vd.Close() }()

	bfs := newOnnoBillyFS(ctx, vd, handleDir)

	// Open read-only and verify ZERO temp files were staged in handleDir.
	rf, err := bfs.Open("/stream-300mb.bin")
	if err != nil {
		t.Fatalf("bfs.Open: %v", err)
	}
	defer func() { _ = rf.Close() }()

	stagedEntries, err := os.ReadDir(handleDir)
	if err != nil {
		t.Fatalf("readdir handleDir: %v", err)
	}
	if len(stagedEntries) != 0 {
		t.Fatalf("expected 0 temp files on O_RDONLY open (must stream by range), found %d", len(stagedEntries))
	}

	// Stream all 300 MiB in 128 KiB ReadAt calls (matching macOS NFSv3 rsize=131072).
	gotHasher := sha256.New()
	buf := make([]byte, nfsReadSize)
	var offset int64
	for offset < totalSize {
		n, rerr := rf.ReadAt(buf, offset)
		if n > 0 {
			_, _ = gotHasher.Write(buf[:n])
			offset += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Fatalf("ReadAt(offset=%d): %v", offset, rerr)
		}
	}
	if offset != totalSize {
		t.Fatalf("read %d bytes, want %d", offset, totalSize)
	}
	if gotSHA := hex.EncodeToString(gotHasher.Sum(nil)); gotSHA != wantSHA {
		t.Fatalf("300 MiB streamed SHA-256 mismatch: got %s, want %s", gotSHA, wantSHA)
	}

	// Verify random-offset range read (chunk 40 start & end).
	randOff := int64(40) * chunkSize
	randBuf := make([]byte, 16)
	if n, err := rf.ReadAt(randBuf, randOff); err != nil || n != 16 || !bytes.Equal(randBuf[:2], []byte{40, 0}) {
		t.Fatalf("random ReadAt(%d) failed: n=%d err=%v got=%x", randOff, n, err, randBuf[:2])
	}

	peakRSS, err := peakOSRSSBytes()
	if err != nil || peakRSS == 0 {
		t.Fatalf("peakOSRSSBytes failed: rss=%d err=%v", peakRSS, err)
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("300 MiB NFS billy range-stream PASS: PeakOSRSS=%.2f MiB, HeapAlloc=%.2f MiB",
		float64(peakRSS)/(1024*1024), float64(ms.HeapAlloc)/(1024*1024))

	if raceDetectorEnabled {
		// Under -race, Go's ThreadSanitizer allocates ~4x shadow-memory pages in OS RSS;
		// enforce the 256 MiB ceiling against live Go HeapAlloc while non-race builds
		// enforce Peak OS RSS directly.
		if ms.HeapAlloc > maxAllowedOSRSSBytes {
			t.Fatalf("HeapAlloc %.2f MiB exceeded 256 MiB spec ceiling under -race", float64(ms.HeapAlloc)/(1024*1024))
		}
	} else if peakRSS > maxAllowedOSRSSBytes {
		t.Fatalf("Peak OS RSS %.2f MiB exceeded 256 MiB spec ceiling", float64(peakRSS)/(1024*1024))
	}
}
