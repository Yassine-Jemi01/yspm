package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yassine-Jemi01/yspm/internal/config"
	"github.com/Yassine-Jemi01/yspm/internal/model"
)

func configCommitFixture(t *testing.T, withPreviousDist bool) (*Manager, stagedPackage, model.Database, string, string) {
	t.Helper()
	root := t.TempDir()
	stage := t.TempDir()
	const rel = "etc/yspm.conf"
	target := filepath.Join(root, filepath.FromSlash(rel))
	source := filepath.Join(stage, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("user configuration\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("new package default\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dist := target + ".yspm-dist"
	previousDist := "previous distributed config\n"
	if withPreviousDist {
		if err := os.WriteFile(dist, []byte(previousDist), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	originalHash := sha256.Sum256([]byte("old package default\n"))
	db := model.Database{Packages: map[string]model.InstalledPackage{
		"old-demo": {
			Name: "old-demo",
			ConfigHashes: map[string]string{
				rel: hex.EncodeToString(originalHash[:]),
			},
		},
	}}
	manager := &Manager{Paths: config.Paths{Root: root}}
	pkg := stagedPackage{
		Pkg: model.Package{Name: "demo", ConfigFiles: []string{rel}},
		Stage: stage,
		Manifest: []model.FileEntry{{Path: rel, Type: "file"}},
	}
	return manager, pkg, db, target, dist
}

func TestConfigDistIsRestoredWhenTransactionRollsBack(t *testing.T) {
	manager, pkg, db, target, dist := configCommitFixture(t, true)
	rb := &transactionRollback{}
	if err := manager.commitPackage(pkg, db, rb); err != nil {
		t.Fatalf("commit package config: %v", err)
	}
	got, err := os.ReadFile(dist)
	if err != nil {
		t.Fatalf("read staged distributed config: %v", err)
	}
	if string(got) != "new package default\n" {
		t.Fatalf("distributed config = %q, want new package default", got)
	}
	if err := rb.rollback(); err != nil {
		t.Fatalf("rollback config update: %v", err)
	}
	got, err = os.ReadFile(dist)
	if err != nil {
		t.Fatalf("previous distributed config was not restored: %v", err)
	}
	if string(got) != "previous distributed config\n" {
		t.Fatalf("restored distributed config = %q, want previous content", got)
	}
	got, err = os.ReadFile(target)
	if err != nil {
		t.Fatalf("user configuration disappeared: %v", err)
	}
	if string(got) != "user configuration\n" {
		t.Fatalf("user configuration = %q, want user content", got)
	}
}

func TestNewConfigDistIsRemovedWhenTransactionRollsBack(t *testing.T) {
	manager, pkg, db, _, dist := configCommitFixture(t, false)
	rb := &transactionRollback{}
	if err := manager.commitPackage(pkg, db, rb); err != nil {
		t.Fatalf("commit package config: %v", err)
	}
	if _, err := os.Stat(dist); err != nil {
		t.Fatalf("new distributed config missing: %v", err)
	}
	if err := rb.rollback(); err != nil {
		t.Fatalf("rollback config update: %v", err)
	}
	if _, err := os.Lstat(dist); !os.IsNotExist(err) {
		t.Fatalf("new distributed config survived rollback: %v", err)
	}
}
