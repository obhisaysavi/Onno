package drive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/store"
)

// ErrBackupCorrupted is returned by Restore when a backup manifest, DB, chunk, or file hash fails verification.
var ErrBackupCorrupted = errors.New("backup integrity verification failed")

// BackupManifest records backup metadata and integrity digests for onno backup / onno restore.
type BackupManifest struct {
	FormatVersion int               `json:"format_version"`
	CreatedAt     time.Time         `json:"created_at"`
	InstanceID    string            `json:"instance_id"`
	DBFile        string            `json:"db_file"`
	DBSHA256      string            `json:"db_sha256"`
	ChunkCount    int               `json:"chunk_count"`
	Chunks        []store.ChunkMeta `json:"chunks"`
}

// Backup pauses GC for the duration of the backup, produces a consistent SQLite snapshot
// via VACUUM INTO, copies all referenced blob chunks (working identically for both local
// disk and S3-backed hubs), and writes a SHA-256 verified manifest.json to destDir.
func (s *Service) Backup(ctx context.Context, destDir string) (*BackupManifest, error) {
	if destDir == "" {
		return nil, fmt.Errorf("%w: destination directory is required", ErrInvalidRequest)
	}

	// Pause GC for the entire backup window.
	s.gcMu.Lock()
	defer s.gcMu.Unlock()

	if err := os.MkdirAll(filepath.Join(destDir, "blobs"), 0o700); err != nil {
		return nil, fmt.Errorf("backup: create dest dir: %w", err)
	}

	dbDest := filepath.Join(destDir, "onno.db")
	if err := s.store.BackupSnapshot(ctx, dbDest); err != nil {
		return nil, fmt.Errorf("backup: snapshot sqlite: %w", err)
	}

	// Read referenced chunks from the consistent snapshot DB so DB and blob set match exactly.
	snapStore, err := store.Open(ctx, dbDest)
	if err != nil {
		return nil, fmt.Errorf("backup: open snapshot db: %w", err)
	}
	meta, metaErr := snapStore.GetHubMeta(ctx)
	chunks, chunksErr := snapStore.ListAllReferencedChunks(ctx)
	_ = snapStore.Close()
	// Remove WAL/SHM created while opening snapshot so onno.db stays clean & matches DBSHA256.
	_ = os.Remove(dbDest + "-wal")
	_ = os.Remove(dbDest + "-shm")
	if metaErr != nil {
		return nil, fmt.Errorf("backup: read snapshot hub_meta: %w", metaErr)
	}
	if chunksErr != nil {
		return nil, fmt.Errorf("backup: list referenced chunks: %w", chunksErr)
	}

	dbHash, err := hashFileSHA256(dbDest)
	if err != nil {
		return nil, fmt.Errorf("backup: hash sqlite snapshot: %w", err)
	}

	for _, c := range chunks {
		rc, _, err := s.blobs.GetChunk(ctx, c.ChunkHash)
		if err != nil {
			return nil, fmt.Errorf("backup: read chunk %s: %w", c.ChunkHash, err)
		}
		chunkDest := backupChunkPath(destDir, c.ChunkHash)
		if err := os.MkdirAll(filepath.Dir(chunkDest), 0o700); err != nil {
			_ = rc.Close()
			return nil, fmt.Errorf("backup: mkdir chunk dir: %w", err)
		}
		err = writeVerifiedChunkFile(chunkDest, c.ChunkHash, rc)
		closeErr := rc.Close()
		if err != nil {
			return nil, fmt.Errorf("backup: copy chunk %s: %w", c.ChunkHash, err)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("backup: close chunk %s: %w", c.ChunkHash, closeErr)
		}
	}

	manifest := &BackupManifest{
		FormatVersion: 1,
		CreatedAt:     s.now().UTC(),
		InstanceID:    meta.InstanceID,
		DBFile:        "onno.db",
		DBSHA256:      dbHash,
		ChunkCount:    len(chunks),
		Chunks:        chunks,
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("backup: marshal manifest: %w", err)
	}
	manifestPath := filepath.Join(destDir, "manifest.json")
	if err := os.WriteFile(manifestPath, raw, 0o600); err != nil {
		return nil, fmt.Errorf("backup: write manifest: %w", err)
	}
	return manifest, nil
}

// RestoreResult describes the outcome of RestoreBackup.
type RestoreResult struct {
	OldInstanceID string
	NewInstanceID string
	RestoredChunks int
	VerifiedRevs   int
}

// RestoreBackup verifies a backup directory's manifest, SQLite DB SHA-256, every chunk SHA-256,
// and every revision's whole-file SHA-256, then restores the SQLite DB to targetDataDir/onno.db,
// writes all chunks into targetBlobs (local disk or S3), and rotates hub instance_id so clients
// trigger resync_required. Fails cleanly without mutating targetDataDir if any verification fails.
func RestoreBackup(ctx context.Context, srcDir, targetDataDir string, targetBlobs blobs.BlobStore) (*RestoreResult, error) {
	if srcDir == "" || targetDataDir == "" {
		return nil, fmt.Errorf("%w: srcDir and targetDataDir are required", ErrInvalidRequest)
	}
	if targetBlobs == nil {
		return nil, fmt.Errorf("%w: targetBlobs is required", ErrInvalidRequest)
	}

	manifestBytes, err := os.ReadFile(filepath.Join(srcDir, "manifest.json")) //nolint:gosec // explicit user backup path
	if err != nil {
		return nil, fmt.Errorf("%w: read manifest: %v", ErrBackupCorrupted, err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return nil, fmt.Errorf("%w: parse manifest: %v", ErrBackupCorrupted, err)
	}
	if manifest.DBFile == "" {
		manifest.DBFile = "onno.db"
	}

	srcDBPath := filepath.Join(srcDir, manifest.DBFile)
	gotDBHash, err := hashFileSHA256(srcDBPath)
	if err != nil {
		return nil, fmt.Errorf("%w: hash backup db: %v", ErrBackupCorrupted, err)
	}
	if gotDBHash != manifest.DBSHA256 {
		return nil, fmt.Errorf("%w: sqlite db sha256 mismatch (expected %s, got %s)", ErrBackupCorrupted, manifest.DBSHA256, gotDBHash)
	}

	// Copy backup DB to a temp verification location so opening it never modifies srcDir.
	tmpDir, err := os.MkdirTemp("", "onno-restore-verify-*")
	if err != nil {
		return nil, fmt.Errorf("restore: create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	verifyDBPath := filepath.Join(tmpDir, "verify.db")
	if err := copyFile(srcDBPath, verifyDBPath); err != nil {
		return nil, fmt.Errorf("restore: stage verify db: %w", err)
	}

	verifyStore, err := store.Open(ctx, verifyDBPath)
	if err != nil {
		return nil, fmt.Errorf("%w: open backup db: %v", ErrBackupCorrupted, err)
	}
	revs, revErr := verifyStore.ListAllRevisionsWithChunks(ctx)
	refChunks, chunkErr := verifyStore.ListAllReferencedChunks(ctx)
	_ = verifyStore.Close()
	if revErr != nil {
		return nil, fmt.Errorf("%w: list revisions: %v", ErrBackupCorrupted, revErr)
	}
	if chunkErr != nil {
		return nil, fmt.Errorf("%w: list referenced chunks: %v", ErrBackupCorrupted, chunkErr)
	}

	// 1. Verify every referenced chunk file's SHA-256 and size.
	for _, c := range refChunks {
		cPath := backupChunkPath(srcDir, c.ChunkHash)
		info, err := os.Stat(cPath)
		if err != nil {
			return nil, fmt.Errorf("%w: missing chunk %s: %v", ErrBackupCorrupted, c.ChunkHash, err)
		}
		if info.Size() != c.SizeBytes {
			return nil, fmt.Errorf("%w: chunk %s size mismatch (expected %d, got %d)", ErrBackupCorrupted, c.ChunkHash, c.SizeBytes, info.Size())
		}
		gotHash, err := hashFileSHA256(cPath)
		if err != nil {
			return nil, fmt.Errorf("%w: hash chunk %s: %v", ErrBackupCorrupted, c.ChunkHash, err)
		}
		if gotHash != c.ChunkHash {
			return nil, fmt.Errorf("%w: chunk %s sha256 mismatch (got %s)", ErrBackupCorrupted, c.ChunkHash, gotHash)
		}
	}

	// 2. Verify every revision's whole-file SHA-256 by streaming its ordered chunks.
	for _, r := range revs {
		h := sha256.New()
		var sumSize int64
		for _, rc := range r.Chunks {
			cPath := backupChunkPath(srcDir, rc.ChunkHash)
			f, err := os.Open(cPath) //nolint:gosec // verified backup chunk path
			if err != nil {
				return nil, fmt.Errorf("%w: open chunk %s for rev %s: %v", ErrBackupCorrupted, rc.ChunkHash, r.RevisionID, err)
			}
			n, copyErr := io.Copy(h, f)
			_ = f.Close()
			if copyErr != nil {
				return nil, fmt.Errorf("%w: read chunk %s for rev %s: %v", ErrBackupCorrupted, rc.ChunkHash, r.RevisionID, copyErr)
			}
			sumSize += n
		}
		if sumSize != r.SizeBytes {
			return nil, fmt.Errorf("%w: revision %s size mismatch (expected %d, got %d)", ErrBackupCorrupted, r.RevisionID, r.SizeBytes, sumSize)
		}
		gotFileHash := hex.EncodeToString(h.Sum(nil))
		if gotFileHash != r.SHA256 {
			return nil, fmt.Errorf("%w: revision %s whole-file sha256 mismatch (expected %s, got %s)", ErrBackupCorrupted, r.RevisionID, r.SHA256, gotFileHash)
		}
	}

	// 3. All integrity checks passed -> restore chunks into targetBlobs and DB into targetDataDir.
	for _, c := range refChunks {
		cPath := backupChunkPath(srcDir, c.ChunkHash)
		f, err := os.Open(cPath) //nolint:gosec // verified backup chunk path
		if err != nil {
			return nil, fmt.Errorf("restore: open chunk %s: %w", c.ChunkHash, err)
		}
		_, putErr := targetBlobs.PutChunk(ctx, c.ChunkHash, f, c.SizeBytes)
		_ = f.Close()
		if putErr != nil {
			return nil, fmt.Errorf("restore: put chunk %s: %w", c.ChunkHash, putErr)
		}
	}

	if err := os.MkdirAll(targetDataDir, 0o700); err != nil {
		return nil, fmt.Errorf("restore: mkdir targetDataDir: %w", err)
	}
	targetDBPath := filepath.Join(targetDataDir, "onno.db")
	_ = os.Remove(targetDBPath + "-wal")
	_ = os.Remove(targetDBPath + "-shm")
	if err := copyFile(srcDBPath, targetDBPath); err != nil {
		return nil, fmt.Errorf("restore: copy sqlite db: %w", err)
	}

	// 4. Rotate instance_id so all connected clients detect restoration and perform a full rescan.
	restoredStore, err := store.Open(ctx, targetDBPath)
	if err != nil {
		return nil, fmt.Errorf("restore: open restored db: %w", err)
	}
	defer func() { _ = restoredStore.Close() }()

	newInstanceID, err := restoredStore.RotateInstanceID(ctx)
	if err != nil {
		return nil, fmt.Errorf("restore: rotate instance_id: %w", err)
	}

	return &RestoreResult{
		OldInstanceID:  manifest.InstanceID,
		NewInstanceID:  newInstanceID,
		RestoredChunks: len(refChunks),
		VerifiedRevs:   len(revs),
	}, nil
}

func backupChunkPath(rootDir, chunkHash string) string {
	return filepath.Join(rootDir, "blobs", chunkHash[:2], chunkHash)
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // internal backup/restore path
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeVerifiedChunkFile(destPath, expectedHash string, r io.Reader) error {
	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".chunk-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), r); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != expectedHash {
		return fmt.Errorf("%w: chunk %s hash mismatch (got %s)", ErrBackupCorrupted, expectedHash, got)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // internal copy helper
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".copy-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
