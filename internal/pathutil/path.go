package pathutil

import (
	"os"
	"path/filepath"
	"strings"
)

// Within reports whether target is lexically root or a path below it.
func Within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// WithinResolved checks the existing parent path after resolving symlinks.
// The final target is deliberately not resolved: callers may safely replace or
// remove a symlink itself, but must never traverse a symlinked parent outside root.
func WithinResolved(root, target string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	if !Within(rootAbs, targetAbs) {
		return false
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return false
	}
	if targetAbs == rootAbs {
		return true
	}

	parent := filepath.Dir(targetAbs)
	var missing []string
	for {
		if _, err := os.Lstat(parent); err == nil {
			resolved, err := filepath.EvalSymlinks(parent)
			if err != nil {
				return false
			}
			candidate := resolved
			for i := len(missing) - 1; i >= 0; i-- {
				candidate = filepath.Join(candidate, missing[i])
			}
			candidate = filepath.Join(candidate, filepath.Base(targetAbs))
			return Within(rootReal, candidate)
		} else if !os.IsNotExist(err) {
			return false
		}

		next := filepath.Dir(parent)
		if next == parent {
			return false
		}
		missing = append(missing, filepath.Base(parent))
		parent = next
	}
}
