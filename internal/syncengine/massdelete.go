package syncengine

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// MassDeleteThresholdCount is trigger (1): > 50 local deletions in a single sync cycle.
const MassDeleteThresholdCount = 50

// MassDeleteMinPercentCount is trigger (2): >= 10 deletions AND > 25% of synced folder files.
const MassDeleteMinPercentCount = 10

// MassDeleteDecision is the output of evaluating the 4 mass-delete safety rules (spec/03 §7).
type MassDeleteDecision struct {
	Triggered    bool
	Reason       string
	PendingPaths []string
}

// EvaluateMassDelete evaluates all 4 mass-delete guard triggers in a single sync cycle:
//  1. Pending local deletions exceed 50 files, OR
//  2. Pending local deletions are >= 10 files AND > 25% of a synced folder's file count, OR
//  3. The local sync root is missing or unreadable (whatever the file count), OR
//  4. Every file in a synced folder containing >= 2 files would be deleted at once (whatever the count).
func EvaluateMassDelete(rootMissingOrUnreadable bool, syncedFiles []SyncedEntry, deletedPaths []string, syncFolders []string) MassDeleteDecision {
	sortedDeletes := make([]string, len(deletedPaths))
	copy(sortedDeletes, deletedPaths)
	sort.Strings(sortedDeletes)

	// Trigger 3: sync root missing or unreadable (any count, even 0 or 1).
	if rootMissingOrUnreadable {
		return MassDeleteDecision{
			Triggered:    true,
			Reason:       "Local sync root is missing or unreadable; pausing deletions until confirmed.",
			PendingPaths: sortedDeletes,
		}
	}

	if len(sortedDeletes) == 0 {
		return MassDeleteDecision{}
	}

	// Trigger 1: > 50 pending local deletions in a single sync cycle.
	if len(sortedDeletes) > MassDeleteThresholdCount {
		return MassDeleteDecision{
			Triggered:    true,
			Reason:       fmt.Sprintf("Pending local deletions (%d files) exceed safety threshold of %d files.", len(sortedDeletes), MassDeleteThresholdCount),
			PendingPaths: sortedDeletes,
		}
	}

	// Count synced non-directory files and deleted files per synced folder root (and per immediate parent directory).
	// Determine scope roots to check: configured syncFolders (or ["/"] if empty), plus immediate parent directories
	// of synced files so deleting every file in a synced subfolder also triggers rule 4 reliably.
	roots := normalizeSyncFolders(syncFolders)
	deleteSet := make(map[string]struct{}, len(sortedDeletes))
	for _, p := range sortedDeletes {
		deleteSet[p] = struct{}{}
	}

	syncedByScope := make(map[string]int)
	deletedByScope := make(map[string]int)

	for _, e := range syncedFiles {
		if e.IsDir {
			continue
		}
		_, isDel := deleteSet[e.PathNFC]
		for _, root := range roots {
			if pathWithinPrefix(e.PathNFC, root) {
				syncedByScope[root]++
				if isDel {
					deletedByScope[root]++
				}
			}
		}
		parent := path.Dir(e.PathNFC)
		if parent == "." || parent == "" {
			parent = "/"
		}
		if !containsString(roots, parent) {
			syncedByScope[parent]++
			if isDel {
				deletedByScope[parent]++
			}
		}
	}

	scopes := make([]string, 0, len(syncedByScope))
	for sc := range syncedByScope {
		scopes = append(scopes, sc)
	}
	sort.Strings(scopes)

	// Trigger 2: >= 10 deletes AND > 25% of synced folder's file count.
	for _, sc := range scopes {
		total := syncedByScope[sc]
		del := deletedByScope[sc]
		if del >= MassDeleteMinPercentCount && total > 0 && del*4 > total {
			pct := (del * 100) / total
			return MassDeleteDecision{
				Triggered:    true,
				Reason:       fmt.Sprintf("Pending local deletions in %q (%d of %d files, %d%%) exceed 25%% threshold.", sc, del, total, pct),
				PendingPaths: sortedDeletes,
			}
		}
	}

	// Trigger 4: every file in a synced folder containing >= 2 files deleted at once.
	for _, sc := range scopes {
		total := syncedByScope[sc]
		del := deletedByScope[sc]
		if total >= 2 && del >= total {
			return MassDeleteDecision{
				Triggered:    true,
				Reason:       fmt.Sprintf("Every file (%d of %d) in synced folder %q would be deleted at once.", del, total, sc),
				PendingPaths: sortedDeletes,
			}
		}
	}

	return MassDeleteDecision{}
}

func normalizeSyncFolders(folders []string) []string {
	if len(folders) == 0 {
		return []string{"/"}
	}
	seen := make(map[string]struct{}, len(folders))
	out := make([]string, 0, len(folders))
	for _, f := range folders {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.HasPrefix(f, "/") {
			f = "/" + f
		}
		if f != "/" {
			f = strings.TrimSuffix(f, "/")
		}
		if _, ok := seen[f]; !ok {
			seen[f] = struct{}{}
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return []string{"/"}
	}
	sort.Strings(out)
	return out
}

func pathWithinPrefix(pathNFC, prefix string) bool {
	if prefix == "/" || prefix == "" {
		return true
	}
	return pathNFC == prefix || strings.HasPrefix(pathNFC, prefix+"/")
}

func pathAllowedByFolders(pathNFC string, folders []string) bool {
	if len(folders) == 0 {
		return true
	}
	for _, f := range folders {
		if pathWithinPrefix(pathNFC, f) {
			return true
		}
	}
	return false
}

// isAncestorOfAnyFolder reports whether dirPath is a parent directory needed to reach an allowlisted folder.
func isAncestorOfAnyFolder(dirPath string, folders []string) bool {
	if dirPath == "/" {
		return true
	}
	for _, f := range folders {
		if strings.HasPrefix(f, dirPath+"/") {
			return true
		}
	}
	return false
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
