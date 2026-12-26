package mountgate

import (
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// QueryResult records the verification result of a single FTS5 trigram query.
type QueryResult struct {
	Name       string        `json:"name"`
	Query      string        `json:"query"`
	Expected   int           `json:"expected_min"`
	Hits       int           `json:"hits"`
	DurationMs float64       `json:"duration_ms"`
	Passed     bool          `json:"passed"`
	SamplePath string        `json:"sample_path"`
	Latency    time.Duration `json:"-"`
}

// FTS5Report captures all measured metrics from the 50 MiB FTS5 trigram benchmark.
type FTS5Report struct {
	SQLiteVersion  string        `json:"sqlite_version"`
	FTS5Enabled    bool          `json:"fts5_enabled"`
	DocumentCount  int           `json:"document_count"`
	RawTextBytes   int64         `json:"raw_text_bytes"`
	DBFileBytes    int64         `json:"db_file_bytes"`
	WALFileBytes   int64         `json:"wal_file_bytes"`
	TotalDiskBytes int64         `json:"total_disk_bytes"`
	IndexRatio     float64       `json:"index_ratio"`
	IndexDuration  time.Duration `json:"index_duration"`
	Queries        []QueryResult `json:"queries"`
	PassedRatio    bool          `json:"passed_ratio"`
	PassedQueries  bool          `json:"passed_queries"`
}

var proseWords = []string{
	"architecture", "synchronization", "distributed", "snapshot", "metadata",
	"verification", "streaming", "checkpoint", "deterministic", "resilience",
	"throughput", "latency", "conflict", "revision", "permission",
	"workspace", "encryption", "integrity", "deduplication", "replication",
	"filesystem", "directory", "document", "telemetry", "container",
	"scheduler", "retention", "garbage", "collection", "transaction",
	"benchmark", "protocol", "endpoint", "authentication", "authorization",
	"session", "token", "storage", "archive", "recovery",
	"rollback", "migration", "telemetry", "observability", "pipeline",
	"artifact", "manifest", "checksum", "signature", "compliance",
	"platform", "adapter", "virtual", "writeback", "eviction",
	"journal", "payload", "boundary", "isolation", "conformance",
}

var codeTokens = []string{
	"HandleChunkedUpload", "syncEngineConfig", "parse_onnoignore_rule",
	"token_folder_grants", "verifyChunkSHA256", "recomputeDiskReserve",
	"resolveConflictEntry", "applyThreeWayMerge", "streamBlobRange",
	"checkPrivilegeCeiling", "rotateInstanceID", "vacuumBackupSnapshot",
	"evictLRUCacheEntry", "enqueueOfflineWrite", "emitDeltaEvent",
	"normalizeUnicodeNFC", "validateCrossOSPath", "enforceRateLimit",
}

var nonEnglishSnippets = []string{
	"オンノ共有ドライブの設定と同期エンジンの検証ログ。",
	"オフライン編集の自動マージおよび履歴復元の確認。",
	"ऑन्नो साझा ड्राइव परीक्षण और फ़ाइल सिंक्रनाइज़ेशन रिपोर्ट।",
	"सुरक्षित टोकन अनुमति और संग्रहण सीमा जांच।",
	"Vérification du résumé naïve au café über die Straße mit Umlauten.",
	"Configuration de la synchronisation distribuée et contrôle d'intégrité.",
}

type corpusDoc struct {
	path string
	body string
}

// generateMixedCorpus produces a deterministic mixed corpus (English prose,
// Go/TypeScript source code, and non-English UTF-8 text) of at least targetBytes,
// embedding known sentinel phrases for exact-match verification.
func generateMixedCorpus(targetBytes int64) ([]corpusDoc, int64) {
	// Deterministic PRNG for reproducible synthetic benchmark corpus (not cryptographic).
	rng := rand.New(rand.NewSource(20261226)) //nolint:gosec
	var docs []corpusDoc
	var totalBytes int64

	// Sentinel documents with unique markers for exact-match tests.
	sentinels := []corpusDoc{
		{
			path: "/docs/architecture/sentinel_prose.md",
			body: "Onno distributed drive architecture supports deterministic chunked_upload_resumption across devices.\n" +
				"Every revision preserves author attribution and verifiable SHA-256 content addressing.\n",
		},
		{
			path: "/src/sync/sentinel_code.go",
			body: "package sync\n\n// foo_bar_baz_sentinel_42 verifies trigram code identifier indexing.\n" +
				"func foo_bar_baz_sentinel_42(ctx context.Context, chunkID string) error {\n" +
				"\treturn verifyChunkSHA256(chunkID)\n}\n",
		},
		{
			path: "/src/web/sentinel_ui.ts",
			body: "export interface SyncConflictBannerProps {\n" +
				"  readonly conflict_resolution_token_99: string;\n" +
				"  readonly actorType: 'person' | 'agent';\n}\n",
		},
		{
			path: "/notes/i18n/sentinel_utf8.txt",
			body: "日本語テスト: オンノ共有ドライブ検証マーカー_2026\n" +
				"हिन्दी परीक्षण: ऑन्नो साझा ड्राइव सत्यापन_2026\n" +
				"Français/Deutsch: café_résumé_naïve_Straße_2026\n",
		},
	}

	for _, s := range sentinels {
		docs = append(docs, s)
		totalBytes += int64(len(s.path) + len(s.body))
	}

	// Generate ~32 KiB mixed documents until we reach targetBytes.
	const docTargetSize = 32 * 1024
	docIdx := 0
	var b strings.Builder
	b.Grow(docTargetSize + 1024)

	for totalBytes < targetBytes {
		b.Reset()
		kind := docIdx % 3
		var docPath string

		switch kind {
		case 0:
			docPath = fmt.Sprintf("/docs/reports/section-%02d/report-%04d.md", docIdx%20, docIdx)
			fmt.Fprintf(&b, "# Operational Report %04d\n\n", docIdx)
			for b.Len() < docTargetSize {
				for w := 0; w < 14; w++ {
					if w > 0 {
						b.WriteByte(' ')
					}
					b.WriteString(proseWords[rng.Intn(len(proseWords))])
				}
				fmt.Fprintf(&b, " ref-%04d-%03d.\n", docIdx, rng.Intn(999))
			}
		case 1:
			docPath = fmt.Sprintf("/src/module-%02d/handler_%04d.go", docIdx%16, docIdx)
			fmt.Fprintf(&b, "package mod%02d\n\n", docIdx%16)
			for b.Len() < docTargetSize {
				fn := codeTokens[rng.Intn(len(codeTokens))]
				arg := codeTokens[rng.Intn(len(codeTokens))]
				fmt.Fprintf(&b, "func %s_%04d(%s string, rev int) bool {\n", fn, rng.Intn(9999), arg)
				fmt.Fprintf(&b, "\t// %s %s %s\n", proseWords[rng.Intn(len(proseWords))], proseWords[rng.Intn(len(proseWords))], fn)
				fmt.Fprintf(&b, "\treturn rev > %d && len(%s) > 0\n}\n\n", rng.Intn(100), arg)
			}
		default:
			docPath = fmt.Sprintf("/notes/multilingual/batch-%02d/note_%04d.txt", docIdx%12, docIdx)
			fmt.Fprintf(&b, "Batch %04d Multilingual Notes\n", docIdx)
			for b.Len() < docTargetSize {
				b.WriteString(nonEnglishSnippets[rng.Intn(len(nonEnglishSnippets))])
				fmt.Fprintf(&b, " [id:%04d-%03d] ", docIdx, rng.Intn(999))
				b.WriteString(proseWords[rng.Intn(len(proseWords))])
				b.WriteByte(' ')
				b.WriteString(codeTokens[rng.Intn(len(codeTokens))])
				b.WriteByte('\n')
			}
		}

		body := b.String()
		docs = append(docs, corpusDoc{path: docPath, body: body})
		totalBytes += int64(len(docPath) + len(body))
		docIdx++
	}

	return docs, totalBytes
}

// RunFTS5Experiment builds a disposable SQLite FTS5 trigram database over a
// mixed corpus of at least targetBytes, runs substring, code-identifier, and
// non-English UTF-8 queries, and measures the exact DB/raw-text size ratio.
func RunFTS5Experiment(dir string, targetBytes int64) (FTS5Report, error) {
	var rep FTS5Report

	dbPath := filepath.Join(dir, "fts5_trigram_bench.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return rep, fmt.Errorf("open sqlite: %w", err)
	}
	defer func() { _ = db.Close() }()

	db.SetMaxOpenConns(1)

	if err := db.QueryRow("SELECT sqlite_version()").Scan(&rep.SQLiteVersion); err != nil {
		return rep, fmt.Errorf("query sqlite_version: %w", err)
	}

	// Confirm FTS5 compile option.
	rows, err := db.Query("PRAGMA compile_options")
	if err != nil {
		return rep, fmt.Errorf("pragma compile_options: %w", err)
	}
	for rows.Next() {
		var opt string
		if scanErr := rows.Scan(&opt); scanErr == nil && strings.Contains(opt, "ENABLE_FTS5") {
			rep.FTS5Enabled = true
		}
	}
	_ = rows.Close()

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA temp_store=MEMORY;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			return rep, fmt.Errorf("exec %q: %w", p, err)
		}
	}

	if _, err := db.Exec(`CREATE VIRTUAL TABLE docs_fts USING fts5(path, body, tokenize='trigram')`); err != nil {
		return rep, fmt.Errorf("create fts5 trigram table: %w", err)
	}

	docs, rawBytes := generateMixedCorpus(targetBytes)
	rep.DocumentCount = len(docs)
	rep.RawTextBytes = rawBytes

	startIndex := time.Now()
	tx, err := db.Begin()
	if err != nil {
		return rep, fmt.Errorf("begin tx: %w", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO docs_fts(path, body) VALUES(?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return rep, fmt.Errorf("prepare insert: %w", err)
	}
	for _, d := range docs {
		if _, err := stmt.Exec(d.path, d.body); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return rep, fmt.Errorf("insert %s: %w", d.path, err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		return rep, fmt.Errorf("commit tx: %w", err)
	}

	// Merge FTS5 b-tree segments and checkpoint WAL so file size reflects final on-disk footprint.
	if _, err := db.Exec(`INSERT INTO docs_fts(docs_fts) VALUES('optimize')`); err != nil {
		return rep, fmt.Errorf("fts5 optimize: %w", err)
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return rep, fmt.Errorf("wal_checkpoint: %w", err)
	}
	rep.IndexDuration = time.Since(startIndex)

	// Measure exact on-disk bytes.
	if st, err := os.Stat(dbPath); err == nil {
		rep.DBFileBytes = st.Size()
	} else {
		return rep, fmt.Errorf("stat db: %w", err)
	}
	if st, err := os.Stat(dbPath + "-wal"); err == nil {
		rep.WALFileBytes = st.Size()
	}
	rep.TotalDiskBytes = rep.DBFileBytes + rep.WALFileBytes
	rep.IndexRatio = float64(rep.TotalDiskBytes) / float64(rep.RawTextBytes)
	rep.PassedRatio = rep.IndexRatio <= 4.0

	// Run exact verification queries: substring, code identifier, non-English UTF-8.
	testCases := []struct {
		name         string
		query        string
		expectedMin  int
		expectedPath string
	}{
		{
			name:         "substring_partial_word",
			query:        `"ked_upload_resump"`,
			expectedMin:  1,
			expectedPath: "/docs/architecture/sentinel_prose.md",
		},
		{
			name:         "code_identifier_go",
			query:        `"foo_bar_baz_sentinel_42"`,
			expectedMin:  1,
			expectedPath: "/src/sync/sentinel_code.go",
		},
		{
			name:         "code_identifier_ts_substring",
			query:        `"resolution_token_99"`,
			expectedMin:  1,
			expectedPath: "/src/web/sentinel_ui.ts",
		},
		{
			name:         "non_english_japanese",
			query:        `"共有ドライブ検証マーカー"`,
			expectedMin:  1,
			expectedPath: "/notes/i18n/sentinel_utf8.txt",
		},
		{
			name:         "non_english_hindi",
			query:        `"साझा ड्राइव सत्यापन"`,
			expectedMin:  1,
			expectedPath: "/notes/i18n/sentinel_utf8.txt",
		},
		{
			name:         "non_english_accents",
			query:        `"résumé_naïve_Straße"`,
			expectedMin:  1,
			expectedPath: "/notes/i18n/sentinel_utf8.txt",
		},
	}

	allPassed := true
	for _, tc := range testCases {
		qStart := time.Now()
		qRows, err := db.Query(`SELECT path FROM docs_fts WHERE docs_fts MATCH ? LIMIT 20`, tc.query)
		if err != nil {
			return rep, fmt.Errorf("query %s: %w", tc.name, err)
		}
		var hits int
		var matchedExpected bool
		var sample string
		for qRows.Next() {
			var p string
			if scanErr := qRows.Scan(&p); scanErr == nil {
				hits++
				if sample == "" {
					sample = p
				}
				if p == tc.expectedPath {
					matchedExpected = true
				}
			}
		}
		_ = qRows.Close()
		dur := time.Since(qStart)

		passed := hits >= tc.expectedMin && matchedExpected
		if !passed {
			allPassed = false
		}
		rep.Queries = append(rep.Queries, QueryResult{
			Name:       tc.name,
			Query:      tc.query,
			Expected:   tc.expectedMin,
			Hits:       hits,
			DurationMs: float64(dur.Microseconds()) / 1000.0,
			Passed:     passed,
			SamplePath: sample,
			Latency:    dur,
		})
	}
	rep.PassedQueries = allPassed

	return rep, nil
}
