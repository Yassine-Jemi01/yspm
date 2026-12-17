package manager

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Yassine-Jemi01/yspm/internal/config"
	"github.com/Yassine-Jemi01/yspm/internal/model"
	"github.com/Yassine-Jemi01/yspm/internal/store"
)

func stagedLifecycleFixture(t *testing.T, postinstall string) (*Manager, stagedPackage, *transactionRollback) {
	t.Helper()
	root := t.TempDir()
	stage := t.TempDir()
	source := filepath.Join(stage, "usr", "bin", "demo")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("new executable\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sp := stagedPackage{
		Pkg: model.Package{Name: "demo", Version: "1.0.0", Format: "yspkg"},
		Stage: stage,
		Manifest: []model.FileEntry{{Path: "usr/bin/demo", Type: "file"}},
		Scripts: map[string]string{
			"preinstall":  "printf pre >> \"$YSPM_ROOT/hook-order\"",
			"postinstall": postinstall,
		},
	}
	return &Manager{User: true, Paths: config.Paths{Root: root}}, sp, &transactionRollback{}
}

func TestApplyStagedPackageRunsHooksAndPreservesExplicitState(t *testing.T) {
	m, sp, rb := stagedLifecycleFixture(t, "printf post >> \"$YSPM_ROOT/hook-order\"")
	db := model.Database{Packages: map[string]model.InstalledPackage{}}

	installed, err := m.applyStagedPackage(sp, db, rb, true)
	if err != nil {
		t.Fatalf("apply staged package: %v", err)
	}
	if !installed.Explicit {
		t.Fatal("explicit install state was not preserved")
	}
	order, err := os.ReadFile(filepath.Join(m.Paths.Root, "hook-order"))
	if err != nil {
		t.Fatal(err)
	}
	if string(order) != "prepost" {
		t.Fatalf("hook order = %q, want prepost", order)
	}
	if _, err := os.Stat(filepath.Join(m.Paths.Root, "usr", "bin", "demo")); err != nil {
		t.Fatalf("package file was not committed: %v", err)
	}
}

func TestApplyStagedPackageFailureCanRollbackCommittedFiles(t *testing.T) {
	m, sp, rb := stagedLifecycleFixture(t, "exit 7")
	db := model.Database{Packages: map[string]model.InstalledPackage{}}

	if _, err := m.applyStagedPackage(sp, db, rb, false); err == nil {
		t.Fatal("expected postinstall failure")
	}
	if err := rb.rollback(); err != nil {
		t.Fatalf("rollback failed package lifecycle: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(m.Paths.Root, "usr", "bin", "demo")); !os.IsNotExist(err) {
		t.Fatalf("package file survived rollback: %v", err)
	}
}


func TestValidateReleaseTargetRejectsMismatchedRepositoryIndex(t *testing.T) {
	if err := validateReleaseTarget("46", "45"); err == nil {
		t.Fatal("expected mismatched target release to be rejected")
	}
	if err := validateReleaseTarget("46", "46"); err != nil {
		t.Fatalf("matching target release rejected: %v", err)
	}
	if err := validateReleaseTarget("", "46"); err == nil {
		t.Fatal("expected empty requested release to be rejected")
	}
}


func TestNewSelectsRepositoryForInstalledRelease(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("YSPM_REPOSITORY", "https://repo.example/releases/1/index.json")
	if err := store.SaveDBFor(true, model.Database{Release: "2"}); err != nil {
		t.Fatalf("save installed release database: %v", err)
	}

	m := New(true, "x86_64")
	want := "https://repo.example/releases/2/index.json"
	if m.repository != want {
		t.Fatalf("repository = %q, want %q", m.repository, want)
	}
}
