package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yassine-Jemi01/yspm/internal/model"
	"github.com/Yassine-Jemi01/yspm/internal/repo"
	"github.com/Yassine-Jemi01/yspm/internal/store"
)

func writeReleaseFixtureFile(t *testing.T, root, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func releaseFixtureHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func newReleaseUpgradeFixture(t *testing.T, postinstall string) (*Manager, string, string, []byte) {
	t.Helper()
	workspace := t.TempDir()
	home := filepath.Join(workspace, "root")
	state := filepath.Join(workspace, "state")
	cache := filepath.Join(workspace, "cache")
	releaseDir := filepath.Join(workspace, "releases", "46")
	for _, dir := range []string{home, state, cache, releaseDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("YSPM_DATA_DIR", state)
	t.Setenv("YSPM_CACHE_DIR", cache)
	t.Setenv("YSPM_RELEASE_REPOSITORY_TEMPLATE", "file://"+filepath.ToSlash(filepath.Join(workspace, "releases"))+"/{release}/index.json")
	t.Setenv("YSPM_REQUIRE_SIGNATURES", "")

	oldConfig := []byte("default config v1\n")
	userConfig := []byte("user-edited config\n")
	writeReleaseFixtureFile(t, home, "usr/share/release-smoke/version.txt", []byte("version 1\n"))
	writeReleaseFixtureFile(t, home, "etc/release-smoke.conf", userConfig)

	packageRoot := t.TempDir()
	writeReleaseFixtureFile(t, packageRoot, "usr/share/release-smoke/version.txt", []byte("version 2\n"))
	writeReleaseFixtureFile(t, packageRoot, "etc/release-smoke.conf", []byte("default config v2\n"))
	scriptsDir := t.TempDir()
	if postinstall != "" {
		if err := os.WriteFile(filepath.Join(scriptsDir, "postinstall"), []byte(postinstall), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(releaseDir, "release-smoke-2.0.0-x86_64.yspkg")
	pkg := model.Package{
		Name: "release-smoke", Version: "2.0.0", Revision: 1,
		Description: "YSPM release-upgrade integration fixture",
		OS:          "linux", Architecture: "x86_64", License: "MIT",
		ABI:         "yspm-abi-2", Kind: "system", Format: "yspkg",
		ConfigFiles: []string{"etc/release-smoke.conf"},
	}
	if err := repo.BuildPackage(packageRoot, archive, pkg, scriptsDir); err != nil {
		t.Fatalf("build release package: %v", err)
	}
	baseURL := "file://" + filepath.ToSlash(releaseDir)
	if _, err := repo.BuildRepository(releaseDir, filepath.Join(releaseDir, "index.json"), baseURL, "46", "yspm-abi-2"); err != nil {
		t.Fatalf("build target release repository: %v", err)
	}

	installed := model.InstalledPackage{
		Name: "release-smoke", Version: "1.0.0", Revision: 1,
		Kind: "system", Format: "yspkg", Architecture: "x86_64",
		ABI: "yspm-abi-1", Explicit: true,
		Files: []string{"usr/share/release-smoke/version.txt", "etc/release-smoke.conf"},
		Manifest: []model.FileEntry{
			{Path: "usr/share/release-smoke/version.txt", Type: "file"},
			{Path: "etc/release-smoke.conf", Type: "file"},
		},
		ConfigHashes: map[string]string{"etc/release-smoke.conf": releaseFixtureHash(oldConfig)},
	}
	db := model.Database{
		Release: "45", ABI: "yspm-abi-1",
		Packages: map[string]model.InstalledPackage{"release-smoke": installed},
	}
	if err := store.SaveDBFor(true, db); err != nil {
		t.Fatalf("save installed release database: %v", err)
	}
	manager := New(true, "x86_64")
	return manager, home, releaseDir, userConfig
}

func TestUpgradeReleaseMigratesPackagesAndPreservesUserConfigAndRepository(t *testing.T) {
	manager, root, releaseDir, userConfig := newReleaseUpgradeFixture(t, "")
	if err := manager.UpgradeRelease("46", true, false); err != nil {
		t.Fatalf("upgrade release: %v", err)
	}

	db, err := store.LoadDBFor(true)
	if err != nil {
		t.Fatalf("load upgraded database: %v", err)
	}
	installed := db.Packages["release-smoke"]
	if db.Release != "46" || db.ABI != "yspm-abi-2" {
		t.Fatalf("database release/ABI = %q/%q, want 46/yspm-abi-2", db.Release, db.ABI)
	}
	if installed.Version != "2.0.0" || !installed.Explicit {
		t.Fatalf("installed package = version %q, explicit %v; want 2.0.0, true", installed.Version, installed.Explicit)
	}
	version, err := os.ReadFile(filepath.Join(root, "usr/share/release-smoke/version.txt"))
	if err != nil || string(version) != "version 2\n" {
		t.Fatalf("upgraded package file = %q, err %v", version, err)
	}
	config, err := os.ReadFile(filepath.Join(root, "etc/release-smoke.conf"))
	if err != nil || string(config) != string(userConfig) {
		t.Fatalf("user config was not preserved: %q, err %v", config, err)
	}
	dist, err := os.ReadFile(filepath.Join(root, "etc/release-smoke.conf.yspm-dist"))
	if err != nil || string(dist) != "default config v2\n" {
		t.Fatalf("versioned config proposal = %q, err %v", dist, err)
	}

	wantRepository := "file://" + filepath.ToSlash(filepath.Join(releaseDir, "index.json"))
	if manager.repository != wantRepository {
		t.Fatalf("manager repository = %q, want %q", manager.repository, wantRepository)
	}
	restarted := New(true, "x86_64")
	if restarted.repository != wantRepository {
		t.Fatalf("restarted manager repository = %q, want %q", restarted.repository, wantRepository)
	}
	if len(db.Transactions) == 0 || db.Transactions[len(db.Transactions)-1].Status != "success" ||
		db.Transactions[len(db.Transactions)-1].Action != "release-upgrade" {
		t.Fatalf("release-upgrade transaction was not recorded as successful: %+v", db.Transactions)
	}
}

func TestUpgradeReleaseRollsBackFilesAndDatabaseWhenHookFails(t *testing.T) {
	manager, root, _, userConfig := newReleaseUpgradeFixture(t, "exit 9")
	oldRepository := manager.repository
	if err := manager.UpgradeRelease("46", true, false); err == nil {
		t.Fatal("expected release upgrade to fail when postinstall hook exits non-zero")
	}

	db, err := store.LoadDBFor(true)
	if err != nil {
		t.Fatalf("load database after failed upgrade: %v", err)
	}
	installed := db.Packages["release-smoke"]
	if db.Release != "45" || db.ABI != "yspm-abi-1" || installed.Version != "1.0.0" || !installed.Explicit {
		t.Fatalf("failed release upgrade changed installed database: release=%q ABI=%q package=%+v", db.Release, db.ABI, installed)
	}
	version, err := os.ReadFile(filepath.Join(root, "usr/share/release-smoke/version.txt"))
	if err != nil || string(version) != "version 1\n" {
		t.Fatalf("package file was not restored after rollback: %q, err %v", version, err)
	}
	config, err := os.ReadFile(filepath.Join(root, "etc/release-smoke.conf"))
	if err != nil || string(config) != string(userConfig) {
		t.Fatalf("user config changed after rollback: %q, err %v", config, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "etc/release-smoke.conf.yspm-dist")); !os.IsNotExist(err) {
		t.Fatalf("staged config proposal survived rollback: %v", err)
	}
	if manager.repository != oldRepository {
		t.Fatalf("failed upgrade left manager on target repository %q, want %q", manager.repository, oldRepository)
	}
	if len(db.Transactions) == 0 || db.Transactions[len(db.Transactions)-1].Status != "failed" ||
		db.Transactions[len(db.Transactions)-1].Action != "release-upgrade" {
		t.Fatalf("failed release-upgrade transaction was not recorded: %+v", db.Transactions)
	}
}
