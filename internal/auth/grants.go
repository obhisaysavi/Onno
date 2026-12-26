package auth

import (
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/onno-drive/onno/internal/store"
)

// ErrInvalidPath is returned when a folder prefix or target path is malformed or contains traversal segments.
var ErrInvalidPath = errors.New("invalid path")

// NormalizePathPrefix validates UTF-8, applies Unicode NFC normalization, and canonicalizes a folder path prefix
// (always leading "/", no trailing "/" except root).
func NormalizePathPrefix(raw string) (string, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, '\x00') {
		return "", ErrInvalidPath
	}
	s := strings.TrimSpace(norm.NFC.String(raw))
	if s == "" {
		return "", ErrInvalidPath
	}
	// Reject backslashes and explicit parent-directory traversal segments.
	if strings.ContainsRune(s, '\\') {
		return "", ErrInvalidPath
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", ErrInvalidPath
		}
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	cleaned := path.Clean(s)
	if !strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "/..") || cleaned == "/.." {
		return "", ErrInvalidPath
	}
	return cleaned, nil
}

// ValidateGrants normalizes and validates a slice of FolderGrant entries.
func ValidateGrants(grants []store.FolderGrant) ([]store.FolderGrant, error) {
	seen := make(map[string]int, len(grants))
	out := make([]store.FolderGrant, 0, len(grants))
	for _, g := range grants {
		prefix, err := NormalizePathPrefix(g.PathPrefix)
		if err != nil {
			return nil, err
		}
		mode := strings.ToLower(strings.TrimSpace(g.Mode))
		if mode != store.ModeRead && mode != store.ModeWrite {
			return nil, errors.New("grant mode must be 'read' or 'write'")
		}
		key := strings.ToLower(prefix)
		if idx, ok := seen[key]; ok {
			// If duplicate prefix, upgrade to write if either is write.
			if mode == store.ModeWrite {
				out[idx].Mode = store.ModeWrite
			}
			continue
		}
		seen[key] = len(out)
		out = append(out, store.FolderGrant{PathPrefix: prefix, Mode: mode})
	}
	return out, nil
}

// PathMatchesPrefix checks whether targetPath is equal to or strictly inside prefix on segment boundaries.
func PathMatchesPrefix(targetPath, prefix string) bool {
	if prefix == "/" {
		return true
	}
	t := strings.ToLower(targetPath)
	p := strings.ToLower(prefix)
	if t == p {
		return true
	}
	return strings.HasPrefix(t, p+"/")
}

// ModeSatisfies reports whether granted mode satisfies required mode.
func ModeSatisfies(granted, required string) bool {
	if required == store.ModeRead {
		return granted == store.ModeRead || granted == store.ModeWrite
	}
	if required == store.ModeWrite {
		return granted == store.ModeWrite
	}
	return false
}

// GrantsAllow reports whether any grant in grants allows (targetPath, requiredMode).
func GrantsAllow(grants []store.FolderGrant, targetPath, requiredMode string) bool {
	for _, g := range grants {
		if PathMatchesPrefix(targetPath, g.PathPrefix) && ModeSatisfies(g.Mode, requiredMode) {
			return true
		}
	}
	return false
}
