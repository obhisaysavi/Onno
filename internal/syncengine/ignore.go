package syncengine

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/onno-drive/onno/internal/drive"
)

// InternalSyncMetaDir is the hidden staging/metadata directory inside a sync root that is always ignored.
const InternalSyncMetaDir = ".onno-sync"

// IgnoredEntry describes a local path that was ignored or skipped by the sync engine,
// along with the matching rule and a plain-language reason (spec/01 FR-5, spec/03 §4).
type IgnoredEntry struct {
	Path   string `json:"path"`
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

type ignoreRule struct {
	pattern   string
	dirOnly   bool
	negated   bool
	isDefault bool
	source    string
}

// IgnoreMatcher evaluates default ignore rules, .onnoignore patterns, and per-folder opt-in overrides.
type IgnoreMatcher struct {
	rules []ignoreRule
}

// DefaultIgnorePatterns lists the built-in default ignored patterns (spec/03 §4).
var DefaultIgnorePatterns = []string{
	".DS_Store",
	"Thumbs.db",
	"*.tmp",
	"~$*",
	".git",
	"node_modules",
}

// LoadIgnoreMatcher loads default ignore patterns, optional .onnoignore at syncDir/.onnoignore,
// and optional per-folder opt-in overrides (e.g. "/myproj/.git" or "/myproj/node_modules").
func LoadIgnoreMatcher(syncDir string, optInOverrides []string) *IgnoreMatcher {
	m := &IgnoreMatcher{}
	for _, pat := range DefaultIgnorePatterns {
		m.rules = append(m.rules, ignoreRule{
			pattern:   pat,
			isDefault: true,
			source:    "default",
		})
	}

	if syncDir != "" {
		ignoreFile := filepath.Join(syncDir, ".onnoignore")
		if f, err := os.Open(ignoreFile); err == nil { //nolint:gosec // syncDir is the configured local sync root.
			defer func() { _ = f.Close() }()
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				if r, ok := parseIgnoreLine(scanner.Text(), ".onnoignore"); ok {
					m.rules = append(m.rules, r)
				}
			}
		}
	}

	for _, ov := range optInOverrides {
		ov = strings.TrimSpace(ov)
		if ov == "" {
			continue
		}
		if !strings.HasPrefix(ov, "/") {
			ov = "/" + ov
		}
		ov = strings.TrimSuffix(ov, "/")
		m.rules = append(m.rules, ignoreRule{
			pattern: ov,
			negated: true,
			source:  "opt-in",
		})
	}
	return m
}

func parseIgnoreLine(line, source string) (ignoreRule, bool) {
	s := strings.TrimSpace(line)
	if s == "" || strings.HasPrefix(s, "#") {
		return ignoreRule{}, false
	}
	r := ignoreRule{source: source}
	if strings.HasPrefix(s, "!") {
		r.negated = true
		s = strings.TrimSpace(s[1:])
		if s == "" {
			return ignoreRule{}, false
		}
	}
	if strings.HasSuffix(s, "/") {
		r.dirOnly = true
		s = strings.TrimSuffix(s, "/")
		if s == "" {
			return ignoreRule{}, false
		}
	}
	r.pattern = s
	return r, true
}

// Match evaluates whether pathNFC (starting with "/", e.g. "/docs/foo.tmp") is ignored.
// Returns (ignored, rule, plainLanguageReason).
func (m *IgnoreMatcher) Match(pathNFC string, isDir bool) (bool, string, string) {
	if pathNFC == "" || pathNFC == "/" {
		return false, "", ""
	}
	clean := pathNFC
	if !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	// Always ignore internal staging directory.
	if clean == "/"+InternalSyncMetaDir || strings.HasPrefix(clean, "/"+InternalSyncMetaDir+"/") {
		return true, InternalSyncMetaDir, "Internal Onno sync metadata directory"
	}

	ignored := false
	matchedRule := ""
	matchedSource := ""

	for _, r := range m.rules {
		if r.dirOnly && !isDir && !isInsideDirPattern(clean, r.pattern) {
			continue
		}
		if ruleMatchesPath(r.pattern, clean) {
			if r.negated {
				ignored = false
				matchedRule = ""
				matchedSource = ""
			} else {
				ignored = true
				matchedRule = r.pattern
				matchedSource = r.source
			}
		}
	}

	if !ignored {
		return false, "", ""
	}
	if matchedSource == "default" {
		return true, matchedRule, fmt.Sprintf("Ignored by default rule %q", matchedRule)
	}
	return true, matchedRule, fmt.Sprintf("Ignored by .onnoignore rule %q", matchedRule)
}

func isInsideDirPattern(pathNFC, pat string) bool {
	if strings.HasPrefix(pat, "/") {
		return strings.HasPrefix(pathNFC, pat+"/")
	}
	segs := strings.Split(strings.TrimPrefix(pathNFC, "/"), "/")
	if len(segs) <= 1 {
		return false
	}
	for _, seg := range segs[:len(segs)-1] {
		if ok, _ := path.Match(pat, seg); ok {
			return true
		}
	}
	return false
}

func ruleMatchesPath(pat, pathNFC string) bool {
	// Anchored pattern (starts with "/"): match exact path or any descendant under it.
	if strings.HasPrefix(pat, "/") {
		if pathNFC == pat || strings.HasPrefix(pathNFC, pat+"/") {
			return true
		}
		if ok, _ := path.Match(pat, pathNFC); ok {
			return true
		}
		// Also check prefixes for glob-anchored folder rules (e.g. "/projects/*/.git").
		parts := strings.Split(strings.TrimPrefix(pathNFC, "/"), "/")
		prefix := ""
		for _, p := range parts {
			prefix += "/" + p
			if ok, _ := path.Match(pat, prefix); ok {
				return true
			}
		}
		return false
	}

	// Pattern containing "/" (relative path match from sync root).
	if strings.Contains(pat, "/") {
		anchored := "/" + strings.TrimPrefix(pat, "/")
		return ruleMatchesPath(anchored, pathNFC)
	}

	// Unanchored pattern (e.g. ".git", "node_modules", "*.tmp", "~$*"):
	// matches any path segment along pathNFC so files inside .git/ or node_modules/ also match.
	segs := strings.Split(strings.TrimPrefix(pathNFC, "/"), "/")
	for _, seg := range segs {
		if ok, _ := path.Match(pat, seg); ok {
			return true
		}
	}
	return false
}

// ValidateLocalRelPath converts an OS-relative path (from filepath.Rel) into a normalized NFC hub path
// ("/foo/bar") and validates every segment against cross-OS naming rules (spec/03 §4).
// If invalid, returns (nfcPath, plainLanguageReason, false).
func ValidateLocalRelPath(relPath string) (string, string, bool) {
	slash := filepath.ToSlash(relPath)
	slash = strings.TrimPrefix(slash, "./")
	if slash == "" || slash == "." {
		return "/", "", true
	}
	raw := "/" + strings.TrimPrefix(slash, "/")
	nfc := norm.NFC.String(raw)

	normPath, _, err := drive.NormalizeAndValidatePath(nfc)
	if err != nil {
		reason := strings.TrimPrefix(err.Error(), drive.ErrInvalidPath.Error()+": ")
		return nfc, fmt.Sprintf("Skipped invalid cross-OS filename: %s", reason), false
	}
	return normPath, "", true
}
