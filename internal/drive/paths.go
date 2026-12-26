package drive

import (
	"errors"
	"fmt"
	"mime"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// ErrInvalidPath is returned when a file or folder path violates Unicode, traversal, or cross-OS naming rules.
var ErrInvalidPath = errors.New("invalid path")

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {},
	"COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {},
	"LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// NormalizeAndValidatePath validates UTF-8, normalizes to Unicode NFC, enforces cross-OS
// filename restrictions, and returns (pathNFC, pathCI, nil).
// Root "/" is returned as ("/", "/", nil). Non-root paths always start with "/" and have no trailing "/".
func NormalizeAndValidatePath(raw string) (string, string, error) {
	if raw == "" {
		return "", "", fmt.Errorf("%w: path is empty", ErrInvalidPath)
	}
	if !utf8.ValidString(raw) {
		return "", "", fmt.Errorf("%w: invalid UTF-8", ErrInvalidPath)
	}
	if strings.ContainsRune(raw, '\x00') {
		return "", "", fmt.Errorf("%w: NUL byte not allowed", ErrInvalidPath)
	}
	if strings.ContainsRune(raw, '\\') {
		return "", "", fmt.Errorf("%w: backslash not allowed", ErrInvalidPath)
	}

	nfc := norm.NFC.String(raw)
	if nfc == "/" {
		return "/", "/", nil
	}

	// Ensure leading slash and strip a single trailing slash for folder paths like "/docs/".
	if !strings.HasPrefix(nfc, "/") {
		nfc = "/" + nfc
	}
	trimmed := strings.TrimSuffix(nfc, "/")
	if trimmed == "" {
		return "/", "/", nil
	}

	segments := strings.Split(trimmed[1:], "/")
	for _, seg := range segments {
		if err := ValidateSegment(seg); err != nil {
			return "", "", err
		}
	}

	pathNFC := "/" + strings.Join(segments, "/")
	return pathNFC, strings.ToLower(pathNFC), nil
}

// ValidateSegment checks a single path segment against cross-OS naming rules (spec/03 §4).
func ValidateSegment(seg string) error {
	if seg == "" {
		return fmt.Errorf("%w: empty path segment", ErrInvalidPath)
	}
	if seg == "." || seg == ".." {
		return fmt.Errorf("%w: relative segment %q not allowed", ErrInvalidPath, seg)
	}
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return fmt.Errorf("%w: segment %q cannot end with a dot or space", ErrInvalidPath, seg)
	}
	for _, r := range seg {
		if r >= 0x00 && r <= 0x1F {
			return fmt.Errorf("%w: ASCII control character not allowed in %q", ErrInvalidPath, seg)
		}
		switch r {
		case ':', '*', '?', '"', '<', '>', '|', '\\':
			return fmt.Errorf("%w: forbidden character %q in %q", ErrInvalidPath, r, seg)
		}
	}

	// Check Windows reserved device names (with or without extension, e.g. CON, CON.txt, nul.tar.gz).
	base := seg
	if dot := strings.IndexByte(seg, '.'); dot >= 0 {
		base = seg[:dot]
	}
	if _, reserved := windowsReservedNames[strings.ToUpper(base)]; reserved {
		return fmt.Errorf("%w: reserved Windows device name %q", ErrInvalidPath, seg)
	}
	return nil
}

// ParentPath returns the parent directory of a normalized path ("/" for "/a", "" for "/").
func ParentPath(pathNFC string) string {
	if pathNFC == "/" || pathNFC == "" {
		return ""
	}
	p := path.Dir(pathNFC)
	if p == "." || p == "" {
		return "/"
	}
	return p
}

// BaseName returns the final segment of a normalized path.
func BaseName(pathNFC string) string {
	if pathNFC == "/" {
		return "/"
	}
	return path.Base(pathNFC)
}

// SanitizeActor sanitizes an actor name to [a-zA-Z0-9_-] for OS-safe conflict copy filenames.
func SanitizeActor(actor string) string {
	var b strings.Builder
	for _, r := range actor {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "user"
	}
	if len(res) > 32 {
		res = res[:32]
	}
	return res
}

// FormatConflictCopyPath builds `<stem>.conflict-<actor>-<YYYYMMDD-HHMMSS><ext>` in the same folder,
// appending `-2`, `-3`, ... before `<ext>` if a live entry already occupies the candidate path.
func FormatConflictCopyPath(pathNFC, actor string, ts time.Time, exists func(pathCI string) bool) (string, string) {
	dir := ParentPath(pathNFC)
	base := BaseName(pathNFC)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = base
		ext = ""
	}
	safeActor := SanitizeActor(actor)
	stamp := ts.UTC().Format("20060102-150405")

	for n := 1; ; n++ {
		var name string
		if n == 1 {
			name = fmt.Sprintf("%s.conflict-%s-%s%s", stem, safeActor, stamp, ext)
		} else {
			name = fmt.Sprintf("%s.conflict-%s-%s-%d%s", stem, safeActor, stamp, n, ext)
		}
		var full string
		if dir == "/" {
			full = "/" + name
		} else {
			full = dir + "/" + name
		}
		ci := strings.ToLower(full)
		if exists == nil || !exists(ci) {
			return full, ci
		}
	}
}

// DetectMimeType determines a clean MIME type for a filename based on extension.
func DetectMimeType(pathNFC string) string {
	ext := strings.ToLower(path.Ext(pathNFC))
	switch ext {
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".txt", ".log", ".csv", ".yaml", ".yml", ".toml", ".ini", ".go", ".ts", ".tsx", ".py", ".rs", ".sh", ".sql":
		return "text/plain; charset=utf-8"
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json"
	case ".pdf":
		return "application/pdf"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".avif":
		return "image/avif"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mp3":
		return "audio/mpeg"
	case ".ogg":
		return "audio/ogg"
	case ".wav":
		return "audio/wav"
	}
	if ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
	}
	return "application/octet-stream"
}
