package manager

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyNodeFallbackRemovesPartialDestinationOnCopyFailure(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "staged")
	dst := filepath.Join(root, "installed")
	if err := os.WriteFile(src, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	copyFailure := errors.New("simulated mid-copy failure")

	err := copyNodeFallback(src, dst, func(_, destination string) error {
		if err := os.WriteFile(destination, []byte("partial"), 0o600); err != nil {
			return err
		}
		return copyFailure
	}, os.RemoveAll)
	if !errors.Is(err, copyFailure) {
		t.Fatalf("copyNodeFallback error = %v, want wrapped copy failure", err)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("partial destination survived failed copy: %v", err)
	}
	if data, err := os.ReadFile(src); err != nil || string(data) != "source" {
		t.Fatalf("staged source changed after failed copy: data=%q err=%v", data, err)
	}
}

func TestCopyNodeFallbackPreservesDestinationWhenSourceCleanupFails(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "staged")
	dst := filepath.Join(root, "installed")
	if err := os.WriteFile(src, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupFailure := errors.New("simulated source cleanup failure")

	err := copyNodeFallback(src, dst, func(source, destination string) error {
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		return os.WriteFile(destination, data, 0o600)
	}, func(string) error { return cleanupFailure })
	if !errors.Is(err, cleanupFailure) {
		t.Fatalf("copyNodeFallback error = %v, want source cleanup failure", err)
	}
	for path, want := range map[string]string{src: "source", dst: "source"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("expected preserved data at %s: data=%q err=%v", path, data, err)
		}
	}
}
