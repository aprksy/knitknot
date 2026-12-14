package inmem_test

// Issue #90: Save must be atomic — a failed save leaves the previous
// file byte-for-byte intact and no temp file behind.

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/aprksy/knitknot/pkg/storage/inmem"
)

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestSaveFailurePreservesPreviousFile(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, "graph.gob")

	good := inmem.New()
	if _, err := good.AddNode("Person", map[string]any{"name": "Ada"}); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	if err := good.Save(filename, nil); err != nil {
		t.Fatalf("initial Save: %v", err)
	}
	before, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	// A channel prop cannot be gob-encoded: the save must fail after
	// the temp file is created, which is exactly the old data-loss path.
	bad := inmem.New()
	if _, err := bad.AddNode("Broken", map[string]any{"ch": make(chan int)}); err != nil {
		t.Fatalf("AddNode(bad): %v", err)
	}
	if err := bad.Save(filename, nil); err == nil {
		t.Fatal("Save with unencodable prop must fail")
	}

	after, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("ReadFile after failed Save: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("failed Save modified the previous file")
	}
	if names := dirEntries(t, dir); len(names) != 1 || names[0] != "graph.gob" {
		t.Fatalf("temp file left behind: %v", names)
	}

	// The preserved file still loads.
	restored := inmem.New()
	if err := restored.Load(filename, nil); err != nil {
		t.Fatalf("Load preserved file: %v", err)
	}
	if got := len(restored.GetAllNodes()); got != 1 {
		t.Fatalf("restored %d nodes, want 1", got)
	}
}

func TestSaveCreatesNestedDirAndLeavesNoTemp(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "a", "b", "graph.gob")
	s := inmem.New()
	if _, err := s.AddNode("Person", map[string]any{"name": "Ada"}); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	if err := s.Save(filename, nil); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if names := dirEntries(t, filepath.Dir(filename)); len(names) != 1 || names[0] != "graph.gob" {
		t.Fatalf("unexpected files after Save: %v", names)
	}
	info, err := os.Stat(filename)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0644 {
		t.Fatalf("new file perm = %o, want 644", info.Mode().Perm())
	}
}

func TestSavePropagatesMkdirError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// The parent path component is a regular file: MkdirAll must fail
	// and Save must report it instead of pressing on.
	s := inmem.New()
	if err := s.Save(filepath.Join(blocker, "graph.gob"), nil); err == nil {
		t.Fatal("Save under a regular file must fail")
	}
}
