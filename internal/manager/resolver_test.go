package manager

import (
	"strings"
	"testing"

	"github.com/Yassine-Jemi01/yspm/internal/model"
)

func packageForResolver(name, version string) model.Package {
	return model.Package{
		Name:         name,
		Version:      version,
		Description:  name,
		OS:           "linux",
		Architecture: "x86_64",
		License:      "MIT",
		Kind:         "binary",
		ABI:          "test-abi-1",
		URL:          "https://packages.example.test/" + name + ".tar.gz",
		SHA256:       strings.Repeat("a", 64),
	}
}

func TestResolveIncludesDependenciesInDeterministicOrder(t *testing.T) {
	m := New(true, "x86_64")
	app := packageForResolver("app", "1.0.0")
	app.Dependencies = []model.Dependency{"lib>=1.0"}
	lib := packageForResolver("lib", "1.2.0")
	idx := model.Index{
		Release: "1",
		Channel: "stable",
		ABI:     "test-abi-1",
		Packages: []model.Package{lib, app},
	}
	db := model.Database{
		Release:  "1",
		ABI:      "test-abi-1",
		Packages: map[string]model.InstalledPackage{},
	}

	plan, err := m.resolve(idx, db, []string{"app"}, false)
	if err != nil {
		t.Fatalf("resolve app with dependency: %v", err)
	}
	if len(plan.Packages) != 2 {
		t.Fatalf("resolved %d packages, want 2: %#v", len(plan.Packages), plan.Packages)
	}
	if plan.Packages[0].Name != "app" || plan.Packages[1].Name != "lib" {
		t.Fatalf("plan order = [%s, %s], want [app, lib]", plan.Packages[0].Name, plan.Packages[1].Name)
	}
	if len(plan.Requested) != 1 || plan.Requested[0] != "app" {
		t.Fatalf("requested roots = %#v, want [app]", plan.Requested)
	}
}

func TestResolveRejectsUnsatisfiedDependencyVersion(t *testing.T) {
	m := New(true, "x86_64")
	app := packageForResolver("app", "1.0.0")
	app.Dependencies = []model.Dependency{"lib>=1.0"}
	lib := packageForResolver("lib", "0.9.0")
	idx := model.Index{
		Release: "1",
		Channel: "stable",
		ABI:     "test-abi-1",
		Packages: []model.Package{app, lib},
	}
	db := model.Database{
		Release:  "1",
		ABI:      "test-abi-1",
		Packages: map[string]model.InstalledPackage{},
	}

	if _, err := m.resolve(idx, db, []string{"app"}, false); err == nil {
		t.Fatal("expected dependency version conflict to fail resolution")
	}
}


func TestResolveRejectsConflictingConstraintsThroughProvideAlias(t *testing.T) {
	m := New(true, "x86_64")
	app := packageForResolver("app", "1.0.0")
	app.Dependencies = []model.Dependency{"virtual>=2.0", "provider<2.0"}

	oldProvider := packageForResolver("provider", "1.5.0")
	oldProvider.Provides = []string{"virtual"}
	newProvider := packageForResolver("provider", "2.5.0")
	newProvider.Provides = []string{"virtual"}

	idx := model.Index{
		Release: "1",
		Channel: "stable",
		ABI:     "test-abi-1",
		Packages: []model.Package{app, oldProvider, newProvider},
	}
	db := model.Database{
		Release:  "1",
		ABI:      "test-abi-1",
		Packages: map[string]model.InstalledPackage{},
	}

	if _, err := m.resolve(idx, db, []string{"app"}, false); err == nil {
		t.Fatal("expected resolver to reject incompatible constraints on a package selected through its name and Provide alias")
	}
}


func TestResolveCombinesConstraintsAcrossProvideAlias(t *testing.T) {
	m := New(true, "x86_64")
	app := packageForResolver("app", "1.0.0")
	// The direct package constraint is visited first. The alias lookup would
	// otherwise choose 2.5.0, even though 1.5.0 satisfies both requirements.
	app.Dependencies = []model.Dependency{"provider<2.0", "virtual>=1.0"}

	oldProvider := packageForResolver("provider", "1.5.0")
	oldProvider.Provides = []string{"virtual"}
	newProvider := packageForResolver("provider", "2.5.0")
	newProvider.Provides = []string{"virtual"}

	idx := model.Index{
		Release: "1",
		Channel: "stable",
		ABI:     "test-abi-1",
		Packages: []model.Package{app, oldProvider, newProvider},
	}
	db := model.Database{
		Release:  "1",
		ABI:      "test-abi-1",
		Packages: map[string]model.InstalledPackage{},
	}

	plan, err := m.resolve(idx, db, []string{"app"}, false)
	if err != nil {
		t.Fatalf("resolve compatible constraints through provider alias: %v", err)
	}
	if len(plan.Packages) != 2 || plan.Packages[1].Name != "provider" || plan.Packages[1].Version != "1.5.0" {
		t.Fatalf("resolved packages = %#v, want app and provider 1.5.0", plan.Packages)
	}
}


func TestResolveDropsDependenciesOfSupersededProviderVersion(t *testing.T) {
	m := New(true, "x86_64")
	app := packageForResolver("app", "1.0.0")
	// The alias first selects provider 2.5.0. The direct constraint then
	// forces provider 1.5.0, so only the latter's dependency is reachable.
	app.Dependencies = []model.Dependency{"virtual>=1.0", "provider<2.0"}

	oldProvider := packageForResolver("provider", "1.5.0")
	oldProvider.Provides = []string{"virtual"}
	oldProvider.Dependencies = []model.Dependency{"old-runtime>=1.0"}
	newProvider := packageForResolver("provider", "2.5.0")
	newProvider.Provides = []string{"virtual"}
	newProvider.Dependencies = []model.Dependency{"new-runtime>=1.0"}

	oldRuntime := packageForResolver("old-runtime", "1.0.0")
	newRuntime := packageForResolver("new-runtime", "1.0.0")
	idx := model.Index{
		Release: "1",
		Channel: "stable",
		ABI:     "test-abi-1",
		Packages: []model.Package{app, oldProvider, newProvider, oldRuntime, newRuntime},
	}
	db := model.Database{
		Release:  "1",
		ABI:      "test-abi-1",
		Packages: map[string]model.InstalledPackage{},
	}

	plan, err := m.resolve(idx, db, []string{"app"}, false)
	if err != nil {
		t.Fatalf("resolve app: %v", err)
	}
	got := make(map[string]string, len(plan.Packages))
	for _, p := range plan.Packages {
		got[p.Name] = p.Version
	}
	if got["provider"] != "1.5.0" || got["old-runtime"] != "1.0.0" {
		t.Fatalf("final plan = %#v, want provider 1.5.0 and old-runtime", got)
	}
	if _, ok := got["new-runtime"]; ok {
		t.Fatalf("stale dependency of superseded provider leaked into plan: %#v", got)
	}
	if len(got) != 3 {
		t.Fatalf("final plan contains unrelated packages: %#v", got)
	}
}


func TestResolveUpgradeReinstallsPackageWhenABIChanges(t *testing.T) {
	m := New(true, "x86_64")
	candidate := packageForResolver("demo", "1.0.0")
	candidate.ABI = "test-abi-2"
	idx := model.Index{
		Release: "2",
		Channel: "stable",
		ABI:     "test-abi-2",
		Packages: []model.Package{candidate},
	}
	db := model.Database{
		Release: "1",
		ABI:     "test-abi-1",
		Packages: map[string]model.InstalledPackage{
			"demo": {
				Name: "demo", Version: "1.0.0", Revision: candidate.Revision,
				ABI: "test-abi-1", Architecture: candidate.Architecture,
				Format: candidate.Format, Checksum: candidate.SHA256, Explicit: true,
			},
		},
	}

	plan, err := m.resolve(idx, db, nil, true)
	if err != nil {
		t.Fatalf("resolve ABI-only release upgrade: %v", err)
	}
	if len(plan.Packages) != 1 || plan.Packages[0].Name != "demo" {
		t.Fatalf("upgrade plan = %#v, want demo to be reinstalled for the new ABI", plan.Packages)
	}
}


func TestResolveDropsSupersededProviderConstraintsBeforeRebuildingGraph(t *testing.T) {
	m := New(true, "x86_64")
	app := packageForResolver("app", "1.0.0")
	// The alias can initially select provider 2.5.0, but the direct name
	// constraint requires provider 1.5.0. Their runtime requirements are
	// mutually exclusive, so only the final provider's constraint may remain.
	app.Dependencies = []model.Dependency{"virtual>=1.0", "provider<2.0"}

	oldProvider := packageForResolver("provider", "1.5.0")
	oldProvider.Provides = []string{"virtual"}
	oldProvider.Dependencies = []model.Dependency{"runtime<2.0"}
	newProvider := packageForResolver("provider", "2.5.0")
	newProvider.Provides = []string{"virtual"}
	newProvider.Dependencies = []model.Dependency{"runtime>=2.0"}

	oldRuntime := packageForResolver("runtime", "1.5.0")
	newRuntime := packageForResolver("runtime", "2.5.0")
	idx := model.Index{
		Release: "1",
		Channel: "stable",
		ABI:     "test-abi-1",
		Packages: []model.Package{app, oldProvider, newProvider, oldRuntime, newRuntime},
	}
	db := model.Database{
		Release:  "1",
		ABI:      "test-abi-1",
		Packages: map[string]model.InstalledPackage{},
	}

	plan, err := m.resolve(idx, db, []string{"app"}, false)
	if err != nil {
		t.Fatalf("resolve with superseded provider constraints: %v", err)
	}
	got := make(map[string]string, len(plan.Packages))
	for _, p := range plan.Packages {
		got[p.Name] = p.Version
	}
	if got["provider"] != "1.5.0" || got["runtime"] != "1.5.0" || len(got) != 3 {
		t.Fatalf("resolved plan = %#v, want app, provider 1.5.0, runtime 1.5.0", got)
	}
}


func TestResolveDoesNotIgnoreConflictWithRequestedButAlreadyInstalledPackage(t *testing.T) {
	m := New(true, "x86_64")
	app := packageForResolver("app", "1.0.0")
	app.Conflicts = []string{"provider"}
	provider := packageForResolver("provider", "1.0.0")
	idx := model.Index{
		Release: "1",
		Channel: "stable",
		ABI:     "test-abi-1",
		Packages: []model.Package{app, provider},
	}
	db := model.Database{
		Release: "1",
		ABI:     "test-abi-1",
		Packages: map[string]model.InstalledPackage{
			"provider": {
				Name: "provider", Version: "1.0.0", Revision: provider.Revision,
				ABI: provider.ABI, Architecture: provider.Architecture,
				Format: provider.Format, Checksum: provider.SHA256,
			},
		},
	}

	if _, err := m.resolve(idx, db, []string{"app", "provider"}, false); err == nil {
		t.Fatal("expected conflict with already-installed requested package to be rejected")
	}
}
