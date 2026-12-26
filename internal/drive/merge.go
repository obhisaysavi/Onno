package drive

import (
	"bytes"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

const (
	// MaxMergeFileBytes is the maximum file size (5 MiB) eligible for hub-side 3-way text auto-merge.
	MaxMergeFileBytes = 5 * 1024 * 1024
	// MaxConflictDiffBytes is the maximum byte length (64 KiB) of the unified diff summary in 409 Conflict responses.
	MaxConflictDiffBytes = 64 * 1024
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

var mergeExcludedExts = map[string]struct{}{
	".json":  {},
	".yaml":  {},
	".yml":   {},
	".toml":  {},
	".xml":   {},
	".csv":   {},
	".lock":  {},
	".ipynb": {},
	".svg":   {},
}

// IsMergeExcludedExt reports whether pathNFC has an extension excluded from hub-side 3-way auto-merge (spec/03 §5).
func IsMergeExcludedExt(pathNFC string) bool {
	ext := strings.ToLower(path.Ext(pathNFC))
	_, excluded := mergeExcludedExts[ext]
	return excluded
}

// IsValidMergeText reports whether data is valid UTF-8, NUL-free, and <= MaxMergeFileBytes.
func IsValidMergeText(data []byte) bool {
	if len(data) > MaxMergeFileBytes {
		return false
	}
	if bytes.IndexByte(data, 0x00) >= 0 {
		return false
	}
	return utf8.Valid(data)
}

type textFormat struct {
	hasBOM          bool
	useCRLF         bool
	trailingNewline bool
}

func detectFormat(data []byte) textFormat {
	var f textFormat
	if bytes.HasPrefix(data, utf8BOM) {
		f.hasBOM = true
		data = data[len(utf8BOM):]
	}
	if bytes.Contains(data, []byte("\r\n")) {
		f.useCRLF = true
	}
	if len(data) > 0 && data[len(data)-1] == '\n' {
		f.trailingNewline = true
	}
	return f
}

func splitNormalizedLines(data []byte) []string {
	data = bytes.TrimPrefix(data, utf8BOM)
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func joinWithFormat(lines []string, f textFormat) []byte {
	var buf bytes.Buffer
	if f.hasBOM {
		buf.Write(utf8BOM)
	}
	eol := "\n"
	if f.useCRLF {
		eol = "\r\n"
	}
	for i, line := range lines {
		if i > 0 {
			buf.WriteString(eol)
		}
		buf.WriteString(line)
	}
	if len(lines) > 0 && f.trailingNewline {
		buf.WriteString(eol)
	}
	return buf.Bytes()
}

type editHunk struct {
	baseStart int
	baseEnd   int
	replace   []string
}

type diffOpKind int

const (
	opEqual diffOpKind = iota
	opDelete
	opInsert
)

type diffOp struct {
	kind diffOpKind
	line string
}

// myersDiff computes a shortest edit script between a and b using Myers' O(ND) algorithm.
func myersDiff(a, b []string) []diffOp {
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return nil
	}
	maxD := n + m
	offset := maxD
	v := make([]int, 2*maxD+1)
	trace := make([][]int, 0, maxD+1)

	for d := 0; d <= maxD; d++ {
		snap := make([]int, len(v))
		copy(snap, v)
		trace = append(trace, snap)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[k-1+offset] < v[k+1+offset]) {
				x = v[k+1+offset]
			} else {
				x = v[k-1+offset] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[k+offset] = x
			if x >= n && y >= m {
				return backtrackMyers(a, b, trace, offset)
			}
		}
	}
	return nil
}

func backtrackMyers(a, b []string, trace [][]int, offset int) []diffOp {
	x, y := len(a), len(b)
	var rev []diffOp

	for d := len(trace) - 1; d > 0; d-- {
		v := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && v[k-1+offset] < v[k+1+offset]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := v[prevK+offset]
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			rev = append(rev, diffOp{kind: opEqual, line: a[x-1]})
			x--
			y--
		}
		if x == prevX {
			rev = append(rev, diffOp{kind: opInsert, line: b[y-1]})
			y--
		} else {
			rev = append(rev, diffOp{kind: opDelete, line: a[x-1]})
			x--
		}
	}
	for x > 0 && y > 0 {
		rev = append(rev, diffOp{kind: opEqual, line: a[x-1]})
		x--
		y--
	}
	// Reverse in place.
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

func extractHunks(base, target []string) []editHunk {
	ops := myersDiff(base, target)
	var hunks []editHunk
	baseIdx := 0
	i := 0
	for i < len(ops) {
		if ops[i].kind == opEqual {
			baseIdx++
			i++
			continue
		}
		start := baseIdx
		var repl []string
		for i < len(ops) && ops[i].kind != opEqual {
			if ops[i].kind == opDelete {
				baseIdx++
			} else {
				repl = append(repl, ops[i].line)
			}
			i++
		}
		hunks = append(hunks, editHunk{
			baseStart: start,
			baseEnd:   baseIdx,
			replace:   repl,
		})
	}
	return hunks
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hunksOverlap(a, b editHunk) bool {
	// Pure insertions at the exact same base offset overlap.
	if a.baseStart == a.baseEnd && b.baseStart == b.baseEnd {
		return a.baseStart == b.baseStart
	}
	// Pure insertion strictly inside or at boundary of a deletion/replacement overlaps.
	if a.baseStart == a.baseEnd {
		return a.baseStart >= b.baseStart && a.baseStart <= b.baseEnd
	}
	if b.baseStart == b.baseEnd {
		return b.baseStart >= a.baseStart && b.baseStart <= a.baseEnd
	}
	return a.baseStart < b.baseEnd && b.baseStart < a.baseEnd
}

// ThreeWayMerge performs a deterministic line-level 3-way text merge preserving original
// line endings (LF vs CRLF), trailing newline, and UTF-8 BOM byte-for-byte.
// Returns (mergedBytes, true) if all hunks are non-overlapping (or identical);
// returns (nil, false) if any hunk overlaps or inputs are ineligible.
func ThreeWayMerge(base, head, incoming []byte) ([]byte, bool) {
	if !IsValidMergeText(base) || !IsValidMergeText(head) || !IsValidMergeText(incoming) {
		return nil, false
	}

	// Preserve format from head (falling back to base if head has no line endings).
	fmtHead := detectFormat(head)
	fmtBase := detectFormat(base)
	outFmt := fmtHead
	if !bytes.Contains(bytes.TrimPrefix(head, utf8BOM), []byte("\n")) && fmtBase.useCRLF {
		outFmt.useCRLF = true
	}
	if !outFmt.hasBOM && fmtBase.hasBOM {
		outFmt.hasBOM = true
	}

	if bytes.Equal(head, incoming) {
		return append([]byte(nil), head...), true
	}
	if bytes.Equal(base, head) {
		return append([]byte(nil), incoming...), true
	}
	if bytes.Equal(base, incoming) {
		return append([]byte(nil), head...), true
	}

	baseLines := splitNormalizedLines(base)
	headLines := splitNormalizedLines(head)
	incLines := splitNormalizedLines(incoming)

	hHead := extractHunks(baseLines, headLines)
	hInc := extractHunks(baseLines, incLines)

	var out []string
	basePos := 0
	i, j := 0, 0

	for i < len(hHead) || j < len(hInc) {
		if i < len(hHead) && j < len(hInc) {
			a, b := hHead[i], hInc[j]
			if hunksOverlap(a, b) {
				// Convergent identical edit: emit once.
				if a.baseStart == b.baseStart && a.baseEnd == b.baseEnd && slicesEqual(a.replace, b.replace) {
					out = append(out, baseLines[basePos:a.baseStart]...)
					out = append(out, a.replace...)
					basePos = a.baseEnd
					i++
					j++
					continue
				}
				return nil, false
			}
			if a.baseStart < b.baseStart || (a.baseStart == b.baseStart && a.baseEnd < b.baseEnd) {
				out = append(out, baseLines[basePos:a.baseStart]...)
				out = append(out, a.replace...)
				basePos = a.baseEnd
				i++
			} else {
				out = append(out, baseLines[basePos:b.baseStart]...)
				out = append(out, b.replace...)
				basePos = b.baseEnd
				j++
			}
			continue
		}
		if i < len(hHead) {
			a := hHead[i]
			out = append(out, baseLines[basePos:a.baseStart]...)
			out = append(out, a.replace...)
			basePos = a.baseEnd
			i++
		} else {
			b := hInc[j]
			out = append(out, baseLines[basePos:b.baseStart]...)
			out = append(out, b.replace...)
			basePos = b.baseEnd
			j++
		}
	}

	if basePos < len(baseLines) {
		out = append(out, baseLines[basePos:]...)
	}

	// Preserve trailing newline if either head or incoming had one.
	fmtInc := detectFormat(incoming)
	if fmtHead.trailingNewline || fmtInc.trailingNewline {
		outFmt.trailingNewline = true
	}

	return joinWithFormat(out, outFmt), true
}

// UnifiedDiffSummary computes a standard unified diff between head and incoming capped at maxBytes.
// If the diff exceeds maxBytes, it is cleanly truncated on a UTF-8 rune boundary with truncated=true.
func UnifiedDiffSummary(headLabel, incomingLabel string, head, incoming []byte, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = MaxConflictDiffBytes
	}
	if !IsValidMergeText(head) || !IsValidMergeText(incoming) {
		return "", false
	}

	a := splitNormalizedLines(head)
	b := splitNormalizedLines(incoming)
	ops := myersDiff(a, b)

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", headLabel, incomingLabel)

	const ctxLines = 3
	// Group changed op ranges with surrounding context.
	type hunkRange struct{ start, end int }
	var ranges []hunkRange
	for i, op := range ops {
		if op.kind == opEqual {
			continue
		}
		s := i - ctxLines
		if s < 0 {
			s = 0
		}
		e := i + ctxLines + 1
		if e > len(ops) {
			e = len(ops)
		}
		if len(ranges) > 0 && s <= ranges[len(ranges)-1].end {
			ranges[len(ranges)-1].end = e
		} else {
			ranges = append(ranges, hunkRange{start: s, end: e})
		}
	}

	if len(ranges) == 0 {
		return "", false
	}

	// Precompute (aLine, bLine) 1-based positions at each op index.
	aPos := make([]int, len(ops)+1)
	bPos := make([]int, len(ops)+1)
	aCur, bCur := 1, 1
	for i, op := range ops {
		aPos[i] = aCur
		bPos[i] = bCur
		switch op.kind {
		case opEqual:
			aCur++
			bCur++
		case opDelete:
			aCur++
		case opInsert:
			bCur++
		}
	}
	aPos[len(ops)] = aCur
	bPos[len(ops)] = bCur

	for _, r := range ranges {
		aStart := aPos[r.start]
		bStart := bPos[r.start]
		aCount := aPos[r.end] - aStart
		bCount := bPos[r.end] - bStart
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", aStart, aCount, bStart, bCount)
		for idx := r.start; idx < r.end; idx++ {
			switch ops[idx].kind {
			case opEqual:
				out.WriteByte(' ')
			case opDelete:
				out.WriteByte('-')
			case opInsert:
				out.WriteByte('+')
			}
			out.WriteString(ops[idx].line)
			out.WriteByte('\n')
			if out.Len() > maxBytes {
				return truncateUTF8(out.String(), maxBytes), true
			}
		}
	}

	s := out.String()
	if len(s) > maxBytes {
		return truncateUTF8(s, maxBytes), true
	}
	return s, false
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
