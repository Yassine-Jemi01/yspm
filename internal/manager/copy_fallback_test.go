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
	})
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
