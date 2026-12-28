package static

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// VersionInfo provides the deployment date for a static version so GC can
// order versions newest-first. Supplied by the caller (from the store).
type VersionInfo struct {
	DepID      int64
	DeployedAt time.Time
	Held       bool // waiting for a commit approval
}

// GCResult summarizes what static GC did for a project.
type GCResult struct {
	Project string   `json:"project"`
	Removed []string `json:"removed,omitempty"`
	Kept    []string `json:"kept,omitempty"`
	Failed  []string `json:"failed,omitempty"`
}

// GC removes old tarballs and extracted directories for a static project.
//
// Tarballs follow the keep policy (same semantics as Docker image GC).
// Extracted directories are pruned aggressively — only the current version's
// directory is kept.
//
// The currently serving version (from the "current" symlink) is never deleted.
func GC(dataDir, project string, versions []VersionInfo, keep int, dryRun bool) (GCResult, error) {
	res := GCResult{Project: project}
	if keep <= 0 {
		return res, nil
	}

	base := projectDir(dataDir, project)
	versionsDir := filepath.Join(base, "versions")

	currentDep := currentVersionID(dataDir, project)

	// Sort versions newest first by deployed_at.
	sorted := make([]VersionInfo, len(versions))
	copy(sorted, versions)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].DeployedAt.After(sorted[j].DeployedAt)
	})

	// Select tarballs for removal (same logic as Docker selectForRemoval).
	removeTarballs := make(map[int64]bool)
	for i, v := range sorted {
		tar := fmt.Sprintf("v%d.tar.gz", v.DepID)

		if v.DepID == currentDep {
			res.Kept = append(res.Kept, tar)
			continue
		}

		if i >= keep {
			removeTarballs[v.DepID] = true
			tarPath := filepath.Join(versionsDir, tar)
			if dryRun {
				if fileExists(tarPath) {
					res.Removed = append(res.Removed, tar)
				}
			} else if fileExists(tarPath) {
				if err := os.Remove(tarPath); err != nil {
					res.Failed = append(res.Failed, fmt.Sprintf("%s: %v", tar, err))
				} else {
					res.Removed = append(res.Removed, tar)
				}
			}
		} else {
			res.Kept = append(res.Kept, tar)
		}
	}

	// Held versions (waiting for a commit approval) keep their directory as
	// long as their tarball survives the retention above, so an approval can
	// still publish them.
	keepHeld := make(map[int64]bool)
	for _, v := range versions {
		if v.Held && !removeTarballs[v.DepID] {
			keepHeld[v.DepID] = true
		}
	}

	// Prune extracted directories: remove all except current and held.
	entries, _ := os.ReadDir(versionsDir)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") {
			continue
		}
		n, err := strconv.ParseInt(e.Name()[1:], 10, 64)
		if err != nil {
			continue
		}
		if n == currentDep || keepHeld[n] {
			continue
		}
		dirPath := filepath.Join(versionsDir, e.Name())
		dirLabel := e.Name() + "/"
		if dryRun {
			res.Removed = append(res.Removed, dirLabel)
		} else {
			if err := os.RemoveAll(dirPath); err != nil {
				res.Failed = append(res.Failed, fmt.Sprintf("%s: %v", dirLabel, err))
			} else {
				res.Removed = append(res.Removed, dirLabel)
			}
		}
	}

	return res, nil
}

// currentVersionID reads the "current" symlink and returns the deployment ID,
// or 0 if no current version exists.
func currentVersionID(dataDir, project string) int64 {
	link := filepath.Join(projectDir(dataDir, project), "current")
	target, err := os.Readlink(link)
	if err != nil {
		return 0
	}
	base := filepath.Base(target)
	if !strings.HasPrefix(base, "v") {
		return 0
	}
	id, err := strconv.ParseInt(base[1:], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
