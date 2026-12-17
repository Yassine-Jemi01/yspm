package pathutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWithin(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "usr", "bin", "tool")
	sibling := filepath.Join(parent, "root-escape", "tool")
	outside := filepath.Join(parent, "outside")

	tests := []struct {
		name   string
		target string
		want   bool
	}{
		{name: "root itself", target: root, want: true},
		{name: "nested target", target: nested, want: true},
		{name: "sibling sharing prefix", target: sibling, want: false},
		{name: "outside target", target: outside, want: false},
		{name: "parent directory", target: parent, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Within(root, tt.target); got != tt.want {
				t.Fatalf("Within(%q, %q) = %t, want %t", root, tt.target, got, tt.want)
			}
		})
	}
}

func TestWithinResolvedRejectsSymlinkedParentEscape(t *testing.T) {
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

	target := filepath.Join(root, "usr", "bin", "tool")
	if WithinResolved(root, target) {
		t.Fatalf("accepted target through symlinked parent outside root: %s", target)
	}
}

func TestWithinResolvedAllowsInternalSymlinkAndMissingChildren(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "usr"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(root, "alias", "bin", "tool")
	if !WithinResolved(root, target) {
		t.Fatalf("rejected in-root symlink with missing descendants: %s", target)
	}
}

func TestWithinResolvedDoesNotFollowFinalSymlink(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "tool")); err != nil {
		t.Fatal(err)
	}

	if !WithinResolved(root, filepath.Join(root, "tool")) {
		t.Fatal("final symlink should be treated as an entry that can be replaced or removed")
	}
}
