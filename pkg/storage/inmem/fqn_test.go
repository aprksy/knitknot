package inmem

import (
	"testing"

	"github.com/aprksy/knitknot/pkg/ports/types"
)

// ADR 0013 Part A — stable identity.

func TestAddNodeFQNStoresName(t *testing.T) {
	s := New()
	id, err := s.AddNodeFQN("Table", "hr.employee.id", map[string]any{"name": "emp"})
	if err != nil {
		t.Fatalf("AddNodeFQN: %v", err)
	}
	n, ok := s.GetNodeByFQN("hr.employee.id")
	if !ok {
		t.Fatal("GetNodeByFQN: not found")
	}
	if n.ID != id {
		t.Fatalf("id = %q, want %q", n.ID, id)
	}
	if n.FQN != "hr.employee.id" {
		t.Fatalf("FQN = %q", n.FQN)
	}
}

func TestAddNodeFQNRejectsEmpty(t *testing.T) {
	s := New()
	if _, err := s.AddNodeFQN("Table", "", nil); err == nil {
		t.Fatal("empty fqn accepted")
	}
}

func TestAddNodeFQNDuplicateErrors(t *testing.T) {
	s := New()
	first, err := s.AddNodeFQN("Table", "hr.employee.id", nil)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	_, err = s.AddNodeFQN("Table", "hr.employee.id", nil)
	if err == nil {
		t.Fatal("duplicate fqn accepted")
	}
	// The holder must be named so the caller can find it.
	if got := err.Error(); !contains(got, first) {
		t.Fatalf("error %q does not name holder %q", got, first)
	}
}

// A node with no FQN is unaffected: the field stays empty and the node
// is addressable by ID only.
func TestAddNodeWithoutFQN(t *testing.T) {
	s := New()
	id, err := s.AddNode("Person", map[string]any{"name": "Ada"})
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	n, ok := s.GetNode(id)
	if !ok {
		t.Fatal("GetNode: not found")
	}
	if n.FQN != "" {
		t.Fatalf("FQN = %q, want empty", n.FQN)
	}
	if _, ok := s.GetNodeByFQN(""); ok {
		t.Fatal("GetNodeByFQN(\"\") reported a hit")
	}
}

// The cripple: an edge addressed by stable name resolves.
func TestAddEdgeByFQN(t *testing.T) {
	s := New()
	from, err := s.AddNodeFQN("Table", "hr.employee.id", nil)
	if err != nil {
		t.Fatalf("from: %v", err)
	}
	to, err := s.AddNodeFQN("Column", "hr.employee.id.email", nil)
	if err != nil {
		t.Fatalf("to: %v", err)
	}
	if err := s.AddEdge("hr.employee.id", "hr.employee.id.email", "has", nil); err != nil {
		t.Fatalf("AddEdge by fqn: %v", err)
	}
	edges := s.GetEdgesFrom(from)
	if len(edges) != 1 {
		t.Fatalf("edges from %s = %d, want 1", from, len(edges))
	}
	if edges[0].To != to {
		t.Fatalf("edge to = %q, want %q", edges[0].To, to)
	}
}

// A literal ID wins over an FQN with the same text (miss-then-FQN).
func TestResolveNodePrefersLiteralID(t *testing.T) {
	s := New()
	id, _ := s.AddNode("A", nil)
	// Give a second node an FQN equal to the first node's ID.
	if _, err := s.AddNodeFQN("B", id, nil); err != nil {
		t.Fatalf("add fqn: %v", err)
	}
	got, ok := s.ResolveNode(id)
	if !ok {
		t.Fatal("ResolveNode: not found")
	}
	if got != id {
		t.Fatalf("ResolveNode(%q) = %q, want the literal id", id, got)
	}
}

func TestAddEdgeUnknownRefErrors(t *testing.T) {
	s := New()
	if _, err := s.AddNodeFQN("Table", "hr.employee.id", nil); err != nil {
		t.Fatalf("add: %v", err)
	}
	err := s.AddEdge("hr.nope", "hr.employee.id", "has", nil)
	if err == nil {
		t.Fatal("unknown source accepted")
	}
}

// Tombstoning frees the name for reuse (ADR 0013: a tombstoned name is free).
func TestDeleteNodeFreesFQN(t *testing.T) {
	s := New()
	id, err := s.AddNodeFQN("Table", "hr.employee.id", nil)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := s.DeleteNode(id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok := s.GetNodeByFQN("hr.employee.id"); ok {
		t.Fatal("tombstoned node still holds its fqn")
	}
	if _, err := s.AddNodeFQN("Table", "hr.employee.id", nil); err != nil {
		t.Fatalf("reuse after delete: %v", err)
	}
}

// A pre-FQN store loads with FQN empty (golden-file compatibility).
func TestLoadLegacyStoreHasEmptyFQN(t *testing.T) {
	s := New()
	nodes := map[string]*types.Node{
		"n1": {ID: "n1", Label: "Person", Props: map[string]any{"name": "Ada"}},
	}
	s.nodes = nodes
	s.nodesByLabel = map[string]map[string]*types.Node{"Person": {"n1": nodes["n1"]}}
	got, ok := s.GetNode("n1")
	if !ok {
		t.Fatal("GetNode: not found")
	}
	if got.FQN != "" {
		t.Fatalf("FQN = %q, want empty for a legacy node", got.FQN)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
