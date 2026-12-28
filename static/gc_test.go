package static

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A held version (waiting for a commit approval) keeps its directory while
// its tarball is within retention; other non-current directories go.
func TestGCKeepsHeldVersionDirectory(t *testing.T) {
	dir := t.TempDir()
	vdir := filepath.Join(dir, "static", "site", "versions")
	for _, v := range []string{"v1", "v2", "v3"} {
		if err := os.MkdirAll(filepath.Join(vdir, v), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vdir, v+".tar.gz"), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(vdir, "v2"), filepath.Join(dir, "static", "site", "current")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	versions := []VersionInfo{
		{DepID: 1, DeployedAt: now.Add(-3 * time.Hour)},
		{DepID: 2, DeployedAt: now.Add(-2 * time.Hour)},
		{DepID: 3, DeployedAt: now.Add(-1 * time.Hour), Held: true},
	}
	if _, err := GC(dir, "site", versions, 3, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(vdir, "v3")); err != nil {
		t.Errorf("held v3 directory should survive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vdir, "v1")); !os.IsNotExist(err) {
		t.Errorf("non-current, non-held v1 directory should be pruned")
	}

	// Once its tarball falls out of retention, the held directory goes too.
	if _, err := GC(dir, "site", []VersionInfo{
		{DepID: 3, DeployedAt: now.Add(-1 * time.Hour), Held: true},
		{DepID: 4, DeployedAt: now},
		{DepID: 2, DeployedAt: now.Add(-2 * time.Hour)},
	}, 1, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(vdir, "v3")); !os.IsNotExist(err) {
		t.Errorf("held v3 beyond retention should be pruned")
	}
}
