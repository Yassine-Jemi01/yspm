package manager

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Yassine-Jemi01/yspm/internal/model"
	"github.com/Yassine-Jemi01/yspm/internal/store"
)

func TestRemovalHookFailureRollsBackEarlierFileChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New(true, "")
	target := filepath.Join(t.TempDir(), "removed", "package-file")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("installed package file"), 0o600); err != nil {
		t.Fatal(err)
	}

	tx, err := manager.startTransaction("remove", []string{"demo"}, "")
	if err != nil {
		t.Fatalf("start transaction: %v", err)
	}
	rb := &transactionRollback{entries: []rollbackEntry{{target: target}}}
	pkg := model.InstalledPackage{
		Name: "demo",
		Hooks: map[string]string{"preremove": "exit 1"},
	}

	err = manager.runRemovalHook(tx, rb, pkg, "preremove")
	if err == nil {
		t.Fatal("expected failing preremove hook")
	}
	if _, statErr := os.Lstat(target); !os.IsNotExist(statErr) {
		t.Fatalf("earlier file change was not rolled back: %v", statErr)
	}
	recorded, err := store.GetTransactionFor(true, tx.ID)
	if err != nil {
		t.Fatalf("read failed transaction: %v", err)
	}
	if recorded.Status != "failed" {
		t.Fatalf("transaction status = %q, want failed", recorded.Status)
	}
}
