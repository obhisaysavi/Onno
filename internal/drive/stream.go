package drive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/store"
)

// ContentStream implements io.ReadSeeker and io.Closer across ordered 4 MiB chunks
// without buffering entire files in memory.
type ContentStream struct {
	ctx       context.Context
	blobs     blobs.BlobStore
	chunks    []store.RevisionChunk
	starts    []int64
	totalSize int64

	offset      int64
	curIdx      int
	curReader   io.ReadCloser
	curChunkOff int64
}

// NewContentStream creates a streaming reader over ordered revision chunks.
func NewContentStream(ctx context.Context, bs blobs.BlobStore, chunks []store.RevisionChunk, totalSize int64) *ContentStream {
	starts := make([]int64, len(chunks))
	var acc int64
	for i, c := range chunks {
		starts[i] = acc
		acc += c.ChunkSize
	}
	return &ContentStream{
		ctx:       ctx,
		blobs:     bs,
		chunks:    chunks,
		starts:    starts,
		totalSize: totalSize,
		curIdx:    -1,
	}
}

func (s *ContentStream) closeCurrent() {
	if s.curReader != nil {
		_ = s.curReader.Close()
		s.curReader = nil
	}
	s.curIdx = -1
	s.curChunkOff = 0
}

// Close releases any open chunk reader.
func (s *ContentStream) Close() error {
	s.closeCurrent()
	return nil
}

// Seek implements io.Seeker so http.ServeContent can serve HTTP Range requests natively.
func (s *ContentStream) Seek(offset int64, whence int) (int64, error) {
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = s.offset + offset
	case io.SeekEnd:
		target = s.totalSize + offset
	default:
		return 0, fmt.Errorf("drive: invalid seek whence %d", whence)
	}
	if target < 0 {
		return 0, fmt.Errorf("drive: negative seek position %d", target)
	}
	if target != s.offset {
		s.offset = target
		// Keep current reader only if we are still inside the same chunk and moving forward slightly;
		// otherwise close and re-open lazily on Read.
		s.closeCurrent()
	}
	return s.offset, nil
}

// Read implements io.Reader, streaming sequentially across chunks and propagating SHA-256 verification errors.
func (s *ContentStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if s.offset >= s.totalSize || len(s.chunks) == 0 {
		return 0, io.EOF
	}

	idx := s.chunkIndexAt(s.offset)
	if idx < 0 || idx >= len(s.chunks) {
		return 0, io.EOF
	}

	if s.curIdx != idx || s.curReader == nil {
		s.closeCurrent()
		rc, _, err := s.blobs.GetChunk(s.ctx, s.chunks[idx].ChunkHash)
		if err != nil {
			return 0, err
		}
		skip := s.offset - s.starts[idx]
		if skip > 0 {
			if _, err := io.CopyN(io.Discard, rc, skip); err != nil {
				_ = rc.Close()
				return 0, err
			}
		}
		s.curIdx = idx
		s.curReader = rc
		s.curChunkOff = skip
	}

	n, err := s.curReader.Read(p)
	if n > 0 {
		s.offset += int64(n)
		s.curChunkOff += int64(n)
	}
	if errors.Is(err, io.EOF) {
		s.closeCurrent()
		if n > 0 {
			return n, nil
		}
		if s.offset >= s.totalSize {
			return 0, io.EOF
		}
		// Advance to next chunk on zero-byte EOF boundary.
		return s.Read(p)
	}
	return n, err
}

func (s *ContentStream) chunkIndexAt(off int64) int {
	if len(s.starts) == 0 {
		return -1
	}
	// Find largest i such that starts[i] <= off.
	i := sort.Search(len(s.starts), func(j int) bool {
		return s.starts[j] > off
	})
	return i - 1
}
