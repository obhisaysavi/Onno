package drive

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestThreeWayMergeNonOverlappingAndPreservesCRLFAndBOM(t *testing.T) {
	// UTF-8 BOM + CRLF line endings.
	base := append(append([]byte(nil), utf8BOM...), []byte("line1\r\nline2\r\nline3\r\nline4\r\n")...)
	head := append(append([]byte(nil), utf8BOM...), []byte("LINE1_HEAD\r\nline2\r\nline3\r\nline4\r\n")...)
	incoming := append(append([]byte(nil), utf8BOM...), []byte("line1\r\nline2\r\nline3\r\nLINE4_INCOMING\r\n")...)

	merged, ok := ThreeWayMerge(base, head, incoming)
	if !ok {
		t.Fatalf("expected clean 3-way merge")
	}
	expected := append(append([]byte(nil), utf8BOM...), []byte("LINE1_HEAD\r\nline2\r\nline3\r\nLINE4_INCOMING\r\n")...)
	if !bytes.Equal(merged, expected) {
		t.Fatalf("merged mismatch:\ngot:  %q\nwant: %q", string(merged), string(expected))
	}
}

func TestThreeWayMergePreservesLF(t *testing.T) {
	base := []byte("alpha\nbeta\ngamma\ndelta\n")
	head := []byte("alpha-edit\nbeta\ngamma\ndelta\n")
	incoming := []byte("alpha\nbeta\ngamma\ndelta-edit\n")

	merged, ok := ThreeWayMerge(base, head, incoming)
	if !ok {
		t.Fatalf("expected clean merge")
	}
	want := []byte("alpha-edit\nbeta\ngamma\ndelta-edit\n")
	if !bytes.Equal(merged, want) {
		t.Fatalf("got %q, want %q", string(merged), string(want))
	}
}

func TestThreeWayMergeOverlappingConflicts(t *testing.T) {
	base := []byte("line1\nline2\nline3\n")
	head := []byte("line1\nhead-change\nline3\n")
	incoming := []byte("line1\nincoming-change\nline3\n")

	if _, ok := ThreeWayMerge(base, head, incoming); ok {
		t.Fatalf("expected overlapping edit to fail merge and return ok=false")
	}
}

func TestThreeWayMergeEligibilityChecks(t *testing.T) {
	// Excluded extensions per spec/03 §5.
	excluded := []string{".json", ".yaml", ".yml", ".toml", ".xml", ".csv", ".lock", ".ipynb", ".svg"}
	for _, ext := range excluded {
		if !IsMergeExcludedExt("/dir/file" + ext) {
			t.Fatalf("expected %s to be excluded from 3-way merge", ext)
		}
		if !IsMergeExcludedExt("/dir/FILE" + strings.ToUpper(ext)) {
			t.Fatalf("expected uppercase %s to be excluded from 3-way merge", ext)
		}
	}
	if IsMergeExcludedExt("/dir/notes.md") || IsMergeExcludedExt("/dir/main.go") {
		t.Fatalf("expected .md and .go to be eligible for 3-way merge")
	}

	// Binary / NUL bytes.
	if _, ok := ThreeWayMerge([]byte("a\x00b"), []byte("a\x00c"), []byte("a\x00d")); ok {
		t.Fatalf("expected NUL bytes to be rejected")
	}
	// Invalid UTF-8.
	if _, ok := ThreeWayMerge([]byte{0xff, 0xfe}, []byte("a"), []byte("b")); ok {
		t.Fatalf("expected invalid UTF-8 to be rejected")
	}
	// > 5 MiB.
	big := bytes.Repeat([]byte("a\n"), (MaxMergeFileBytes/2)+10)
	if IsValidMergeText(big) {
		t.Fatalf("expected > 5 MiB payload to be ineligible")
	}
}

func TestUnifiedDiffSummaryCapsAt64KiB(t *testing.T) {
	head := bytes.Repeat([]byte("old-line-content-0123456789-é\n"), 3000)
	incoming := bytes.Repeat([]byte("new-line-content-abcdefghij-é\n"), 3000)

	diff, truncated := UnifiedDiffSummary("current (rev 2)", "incoming", head, incoming, MaxConflictDiffBytes)
	if !truncated {
		t.Fatalf("expected large diff to be truncated")
	}
	if len(diff) > MaxConflictDiffBytes {
		t.Fatalf("expected diff len <= %d, got %d", MaxConflictDiffBytes, len(diff))
	}
	if !utf8.ValidString(diff) {
		t.Fatalf("expected truncated diff to remain valid UTF-8")
	}
}
