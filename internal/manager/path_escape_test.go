package manager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yassine-Jemi01/yspm/internal/config"
	"github.com/Yassine-Jemi01/yspm/internal/model"
)

func symlinkEscapeFixture(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "usr")); err != nil {
		t.Fatal(err)
	}
	return root, outside
}

func TestCommitPackageRejectsSymlinkedParentOutsideRoot(t *testing.T) {
	root, outside := symlinkEscapeFixture(t)
	stage := t.TempDir()
	manager := &Manager{Paths: config.Paths{Root: root}}
	pkg := stagedPackage{
		Pkg:      model.Package{Name: "escape"},
		Stage:    stage,
		Manifest: []model.FileEntry{{Path: "usr/bin/payload", Type: "file"}},
	}
	err := manager.commitPackage(pkg, model.Database{}, &transactionRollback{})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("commitPackage error = %v, want symlink escape rejection", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "bin")); !os.IsNotExist(err) {
		t.Fatalf("package created a directory outside root: %v", err)
	}
}

func TestRemovePackageFilesRejectsSymlinkedParentOutsideRoot(t *testing.T) {
	root, outside := symlinkEscapeFixture(t)
	manager := &Manager{Paths: config.Paths{Root: root}}
	pkg := model.InstalledPackage{
		Name:     "escape",
		Manifest: []model.FileEntry{{Path: "usr/bin/payload", Type: "file"}},
	}
	err := RemovePackageFiles(manager, pkg, &transactionRollback{})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("RemovePackageFiles error = %v, want symlink escape rejection", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside directory unexpectedly changed: %v", err)
	}
}
