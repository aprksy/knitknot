package bolt

import (
	"errors"
	"testing"

	"github.com/aprksy/knitknot/pkg/ports/storage"
)

// ADR 0014: a live duplicate AddEdge errors and changes nothing.
func TestAddEdgeDuplicateErrorsAndPreservesHistory(t *testing.T) {
	s := openTest(t)
	a, _ := s.AddNode("person", nil)
	b, _ := s.AddNode("person", nil)
	if err := s.AddEdge(a, b, "knows", map[string]any{"w": 1}); err != nil {
		t.Fatal(err)
	}
	id := a + "->" + b + "@knows"
	if err := s.UpdateEdge(id, map[string]any{"w": 2}); err != nil {
		t.Fatal(err)
	}
	eventsBefore := len(s.GetEvents(0, 0))

	err := s.AddEdge(a, b, "knows", map[string]any{"w": 99})
	if !errors.Is(err, storage.ErrEdgeExists) {
		t.Fatalf("duplicate AddEdge err = %v, want ErrEdgeExists", err)
	}
	e, ok := s.GetEdge(id)
	if !ok {
		t.Fatal("edge gone after duplicate AddEdge")
	}
	if e.Props["w"] != 2 {
		t.Fatalf("props overwritten by duplicate: %v", e.Props)
	}
	if hist := s.GetEdgeHistory(id); len(hist) != 2 {
		t.Fatalf("history len = %d, want 2 (create+update preserved)", len(hist))
	}
	if got := len(s.GetEvents(0, 0)); got != eventsBefore {
		t.Fatalf("events = %d, want %d (no fabricated create event)", got, eventsBefore)
	}
}

// ADR 0014: re-adding a tombstoned edge resurrects it, history intact.
func TestAddEdgeResurrectsTombstone(t *testing.T) {
	s := openTest(t)
	a, _ := s.AddNode("person", nil)
	b, _ := s.AddNode("person", nil)
	if err := s.AddEdge(a, b, "knows", map[string]any{"w": 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEdge(a, b, "knows"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddEdge(a, b, "knows", map[string]any{"w": 3}); err != nil {
		t.Fatalf("resurrect: %v", err)
	}
	id := a + "->" + b + "@knows"
	e, ok := s.GetEdge(id)
	if !ok || e.DeletedAt != nil {
		t.Fatalf("edge not live after resurrect: %+v", e)
	}
	if e.Props["w"] != 3 {
		t.Fatalf("props = %v, want w=3", e.Props)
	}
	hist := s.GetEdgeHistory(id)
	if len(hist) != 3 {
		t.Fatalf("history len = %d, want 3 (create+delete+resurrect)", len(hist))
	}
	if !hist[1].Deleted || hist[2].Deleted {
		t.Fatalf("history deleted flags wrong: %+v", hist)
	}
	if got := len(s.GetEdgesFrom(a)); got != 1 {
		t.Fatalf("live edges from a = %d, want 1", got)
	}
}
