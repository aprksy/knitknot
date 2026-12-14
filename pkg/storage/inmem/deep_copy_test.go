package inmem

import (
	"sync"
	"testing"
	"time"
)

// Issue #94: mutating a returned node/edge — including nested props,
// history snapshot props, and subgraphs — must not reach stored state.
func TestReadsReturnDeepCopies(t *testing.T) {
	s := New()
	props := map[string]any{
		"name":   "alice",
		"tags":   []any{"a", "b"},
		"nested": map[string]any{"x": 1},
	}
	a, err := s.AddNode("person", props)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.AddNodeFQN("person", "org.bob", nil)
	if err := s.AddEdge(a, b, "knows", map[string]any{"meta": map[string]any{"w": 1}}); err != nil {
		t.Fatal(err)
	}
	edgeID := a + "->" + b + "@knows"

	// Copy-on-write: mutating the caller's props after AddNode is inert.
	props["name"] = "mallory"
	props["nested"].(map[string]any)["x"] = 99
	props["tags"].([]any)[0] = "z"

	n, ok := s.GetNode(a)
	if !ok {
		t.Fatal("node missing")
	}
	if n.Props["name"] != "alice" || n.Props["nested"].(map[string]any)["x"] != 1 ||
		n.Props["tags"].([]any)[0] != "a" {
		t.Fatalf("stored props mutated via caller map: %v", n.Props)
	}

	// Mutate every reachable part of the read copy.
	n.Props["name"] = "mallory"
	n.Props["nested"].(map[string]any)["x"] = 99
	n.Props["tags"].([]any)[0] = "z"
	n.History[0].Props["name"] = "mallory"
	n.History = append(n.History, n.History[0])
	s.AddToSubgraph(n, "sg", "d") // membership lands on stored node…
	n.Subgraphs["sg"].Description = "tampered"
	delete(n.Subgraphs, "sg") // …but deleting from the copy does not remove it

	fresh, _ := s.GetNode(a)
	if fresh.Props["name"] != "alice" || fresh.Props["nested"].(map[string]any)["x"] != 1 ||
		fresh.Props["tags"].([]any)[0] != "a" {
		t.Fatalf("stored props mutated via read copy: %v", fresh.Props)
	}
	if len(fresh.History) != 1 || fresh.History[0].Props["name"] != "alice" {
		t.Fatalf("stored history mutated via read copy: %+v", fresh.History)
	}
	if sg, ok := fresh.Subgraphs["sg"]; !ok || sg.Description != "d" {
		t.Fatalf("stored subgraph mutated via read copy: %+v", fresh.Subgraphs)
	}

	// Same for edges, via several read paths.
	for _, e := range []*struct{ get func() (map[string]any, bool) }{
		{func() (map[string]any, bool) { e, ok := s.GetEdge(edgeID); return e.Props, ok }},
		{func() (map[string]any, bool) { es := s.GetEdgesFrom(a); return es[0].Props, len(es) == 1 }},
		{func() (map[string]any, bool) { es := s.GetAllEdges(); return es[0].Props, len(es) == 1 }},
	} {
		p, ok := e.get()
		if !ok {
			t.Fatal("edge missing on a read path")
		}
		p["meta"].(map[string]any)["w"] = 99
	}
	e, _ := s.GetEdge(edgeID)
	if e.Props["meta"].(map[string]any)["w"] != 1 {
		t.Fatalf("stored edge props mutated via read copy: %v", e.Props)
	}
	e.History[0].Props["meta"].(map[string]any)["w"] = 99
	hist := s.GetEdgeHistory(edgeID)
	hist[0].Props["meta"].(map[string]any)["w"] = 42
	if got := s.GetEdgeHistory(edgeID); got[0].Props["meta"].(map[string]any)["w"] != 1 {
		t.Fatalf("stored edge history mutated: %v", got[0].Props)
	}

	// FQN / label / subgraph / temporal reads are copies too.
	byFQN, ok := s.GetNodeByFQN("org.bob")
	if !ok {
		t.Fatal("fqn lookup failed")
	}
	byFQN.Label = "tampered"
	if again, _ := s.GetNodeByFQN("org.bob"); again.Label != "person" {
		t.Fatalf("stored label mutated via FQN read copy: %q", again.Label)
	}
	for _, n := range s.GetNodesByLabel("person") {
		n.Props = map[string]any{"name": "mallory"}
	}
	for _, n := range s.GetAllNodes() {
		n.Props = map[string]any{"name": "mallory"}
	}
	for _, n := range s.GetNodesIn("sg") {
		n.Props = map[string]any{"name": "mallory"}
	}
	if fresh, _ := s.GetNode(a); fresh.Props["name"] != "alice" {
		t.Fatalf("stored props mutated via list read: %v", fresh.Props)
	}
	at, ok := s.GetNodeAt(a, time.Now().Add(time.Hour))
	if !ok {
		t.Fatal("GetNodeAt failed")
	}
	at.Props["name"] = "mallory"
	at.History[0].Props["name"] = "mallory"
	if fresh, _ := s.GetNode(a); fresh.Props["name"] != "alice" ||
		fresh.History[0].Props["name"] != "alice" {
		t.Fatal("stored state mutated via GetNodeAt copy")
	}
}

// Issue #94: concurrent readers mutating their copies while a writer
// updates must not race (run with -race).
func TestConcurrentReadCopyMutationAndWrite(t *testing.T) {
	s := New()
	a, _ := s.AddNode("person", map[string]any{"nested": map[string]any{"x": 1}})
	b, _ := s.AddNode("person", nil)
	if err := s.AddEdge(a, b, "knows", map[string]any{"w": 1}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				n, _ := s.GetNode(a)
				n.Props["nested"].(map[string]any)["x"] = j
				n.History[0].Props["nested"].(map[string]any)["x"] = j
				for _, e := range s.GetEdgesFrom(a) {
					e.Props["w"] = j
				}
				_ = s.GetAllNodes()
				_ = s.GetEvents(0, 0)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 200; j++ {
			_ = s.UpdateNode(a, map[string]any{"nested": map[string]any{"x": j}})
			_ = s.UpdateEdge(a+"->"+b+"@knows", map[string]any{"w": j})
		}
	}()
	wg.Wait()
}
