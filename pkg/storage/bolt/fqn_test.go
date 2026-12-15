package bolt

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/aprksy/knitknot/pkg/ports/storage"
)

// ADR 0013 Part A — stable identity on the durable backend.

func newTestStore(t *testing.T) *Storage {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestFQNRoundTrip(t *testing.T) {
	s := newTestStore(t)
	id, err := s.AddNodeFQN("Table", "hr.employee.id", map[string]any{"name": "emp"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	n, ok := s.GetNodeByFQN("hr.employee.id")
	if !ok {
		t.Fatal("GetNodeByFQN: not found")
	}
	if n.ID != id || n.FQN != "hr.employee.id" {
		t.Fatalf("node = %+v", n)
	}
}

func TestFQNDuplicateErrors(t *testing.T) {
	s := newTestStore(t)
	first, err := s.AddNodeFQN("Table", "hr.employee.id", nil)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := s.AddNodeFQN("Table", "hr.employee.id", nil); err == nil {
		t.Fatal("duplicate accepted")
	} else if !containsStr(err.Error(), first) {
		t.Fatalf("error %q does not name holder %q", err, first)
	}
}

func TestEdgeByFQN(t *testing.T) {
	s := newTestStore(t)
	from, _ := s.AddNodeFQN("Table", "hr.employee.id", nil)
	to, _ := s.AddNodeFQN("Column", "hr.employee.id.email", nil)
	if err := s.AddEdge("hr.employee.id", "hr.employee.id.email", "has", nil); err != nil {
		t.Fatalf("AddEdge by fqn: %v", err)
	}
	edges := s.GetEdgesFrom(from)
	if len(edges) != 1 || edges[0].To != to {
		t.Fatalf("edges = %+v", edges)
	}
}

func TestResolveNodePrefersLiteralID(t *testing.T) {
	s := newTestStore(t)
	id, _ := s.AddNode("A", nil)
	if _, err := s.AddNodeFQN("B", id, nil); err != nil {
		t.Fatalf("add fqn: %v", err)
	}
	got, ok := s.ResolveNode(id)
	if !ok || got != id {
		t.Fatalf("ResolveNode(%q) = %q, %v", id, got, ok)
	}
}

func TestDeleteFreesFQN(t *testing.T) {
	s := newTestStore(t)
	id, _ := s.AddNodeFQN("Table", "hr.employee.id", nil)
	if err := s.DeleteNode(id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok := s.GetNodeByFQN("hr.employee.id"); ok {
		t.Fatal("tombstoned node still holds its fqn")
	}
	if _, err := s.AddNodeFQN("Table", "hr.employee.id", nil); err != nil {
		t.Fatalf("reuse: %v", err)
	}
}

// FQN survives a close/reopen (the durable index is rebuilt from buckets).
func TestFQNSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := s.AddNodeFQN("Table", "hr.employee.id", nil); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if _, ok := s2.GetNodeByFQN("hr.employee.id"); !ok {
		t.Fatal("fqn lost across reopen")
	}
}

func TestAddNodeWithoutFQN(t *testing.T) {
	s := newTestStore(t)
	id, err := s.AddNode("Person", nil)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	n, ok := s.GetNode(id)
	if !ok || n.FQN != "" {
		t.Fatalf("node = %+v ok=%v", n, ok)
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// Issue #104: duplicate FQN on the durable backend wraps the sentinel.
func TestFQNDuplicateWrapsSentinel(t *testing.T) {
	s := newTestStore(t)
	first, err := s.AddNodeFQN("Table", "hr.employee.id", nil)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	_, err = s.AddNodeFQN("Table", "hr.employee.id", nil)
	if !errors.Is(err, storage.ErrDuplicateFQN) {
		t.Fatalf("duplicate err = %v, want ErrDuplicateFQN", err)
	}
	if !containsStr(err.Error(), first) {
		t.Fatalf("error %q does not name holder %q", err, first)
	}
	// Tombstoning frees the name; re-adding is not a duplicate.
	if err := s.DeleteNode(first); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.AddNodeFQN("Table", "hr.employee.id", nil); err != nil {
		t.Fatalf("reuse after delete: %v", err)
	}
}
