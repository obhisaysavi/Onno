package mountgate

import (
	"testing"
)

func TestFTS5Trigram50MiB(t *testing.T) {
	const targetBytes int64 = 50 * 1024 * 1024 // 50 MiB

	rep, err := RunFTS5Experiment(t.TempDir(), targetBytes)
	if err != nil {
		t.Fatalf("RunFTS5Experiment failed: %v", err)
	}

	t.Logf("SQLite version: %s (ENABLE_FTS5=%v)", rep.SQLiteVersion, rep.FTS5Enabled)
	t.Logf("Corpus: %d docs, raw=%d bytes (%.2f MiB)", rep.DocumentCount, rep.RawTextBytes, float64(rep.RawTextBytes)/(1024*1024))
	t.Logf("Disk: db=%d bytes (%.2f MiB), wal=%d bytes, total=%d bytes (%.2f MiB)",
		rep.DBFileBytes, float64(rep.DBFileBytes)/(1024*1024),
		rep.WALFileBytes,
		rep.TotalDiskBytes, float64(rep.TotalDiskBytes)/(1024*1024))
	t.Logf("Index ratio: %.3fx (threshold <= 4.000x), index time: %v", rep.IndexRatio, rep.IndexDuration)

	if !rep.FTS5Enabled {
		t.Fatalf("expected ENABLE_FTS5 in modernc.org/sqlite compile_options")
	}
	if rep.RawTextBytes < targetBytes {
		t.Fatalf("raw text bytes %d < target %d", rep.RawTextBytes, targetBytes)
	}
	for _, q := range rep.Queries {
		t.Logf("Query %-30s | hits=%d | latency=%.2fms | sample=%s | pass=%v",
			q.Name, q.Hits, q.DurationMs, q.SamplePath, q.Passed)
		if !q.Passed {
			t.Errorf("query %q (%s) failed: hits=%d expected>=%d", q.Name, q.Query, q.Hits, q.Expected)
		}
	}
	if !rep.PassedRatio {
		t.Fatalf("FTS5 trigram index ratio %.3fx exceeded 4.0x threshold", rep.IndexRatio)
	}
}
