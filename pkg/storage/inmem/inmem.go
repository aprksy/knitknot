// internal/storage/inmem/inmem.go
package inmem

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/aprksy/knitknot/pkg/ports/storage"
	"github.com/aprksy/knitknot/pkg/ports/types"
)

var _ storage.StorageEngine = (*Storage)(nil)
var _ storage.VersionedStorage = (*Storage)(nil) // version: api — inmem implements VersionedStorage

type Storage struct {
	mu           sync.RWMutex
	nodes        map[string]*types.Node
	edges        map[string]*types.Edge
	nodesByLabel map[string]map[string]*types.Node // label -> id -> *Node // perf: index
	nodesByFQN   map[string]string                 // fqn -> id, live nodes only (issue #104)
	edgesByFrom  map[string]map[string]*types.Edge // from-id -> edge-id -> *Edge // perf: edge-index
	edgesByTo    map[string]map[string]*types.Edge // to-id -> edge-id -> *Edge // perf: edge-index
	edgesByKind  map[string]map[string]*types.Edge // kind -> edge-id -> *Edge // perf: edge-index
	// version: edge — single per-Storage log indexing every node+edge mutation.
	eventLog   []types.Event
	revCounter atomic.Uint64
	now        func() time.Time
}

func New() *Storage {
	return &Storage{
		nodes:        make(map[string]*types.Node),
		edges:        make(map[string]*types.Edge),
		nodesByLabel: make(map[string]map[string]*types.Node), // perf: index
		nodesByFQN:   make(map[string]string),
		edgesByFrom:  make(map[string]map[string]*types.Edge), // perf: edge-index
		edgesByTo:    make(map[string]map[string]*types.Edge), // perf: edge-index
		edgesByKind:  make(map[string]map[string]*types.Edge), // perf: edge-index
		now:          time.Now,
	}
}

func (s *Storage) AddNode(label string, props map[string]any) (string, error) {
	return s.AddNodeWithMeta(label, props, "", "")
}

// AddNodeFQN is AddNode with a stable name. fqn must be non-empty and
// unique among live nodes; a duplicate errors naming the holder.
func (s *Storage) AddNodeFQN(label, fqn string, props map[string]any) (string, error) {
	return s.AddNodeFQNWithMeta(label, fqn, props, "", "")
}

// AddNodeFQNWithMeta is AddNodeFQN carrying provenance (sync path).
// The duplicate check runs inside addNodeWithMeta under the write
// lock, atomic with the insert (issue #104); a live duplicate returns
// storage.ErrDuplicateFQN and changes nothing.
func (s *Storage) AddNodeFQNWithMeta(label, fqn string, props map[string]any, source, transaction string) (string, error) {
	if fqn == "" {
		return "", errors.New("fqn must not be empty")
	}
	return s.addNodeWithMeta(label, props, source, transaction, fqn)
}

// GetNodeByFQN returns the live node carrying fqn.
func (s *Storage) GetNodeByFQN(fqn string) (*types.Node, bool) {
	if fqn == "" {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.nodesByFQN[fqn]
	if !ok {
		return nil, false
	}
	n, ok := s.nodes[id]
	if !ok || n.DeletedAt != nil {
		return nil, false
	}
	return cloneNode(n), true
}

// ResolveNode maps a literal ID or an FQN to a current node ID. A
// literal ID that exists wins (miss-then-FQN, ADR 0013).
func (s *Storage) ResolveNode(ref string) (string, bool) {
	if ref == "" {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if n, ok := s.nodes[ref]; ok && n.DeletedAt == nil {
		return ref, true
	}
	if id, ok := s.nodesByFQN[ref]; ok {
		if n, ok := s.nodes[id]; ok && n.DeletedAt == nil {
			return id, true
		}
	}
	return "", false
}

// version: write-path — AddNodeWithMeta records the initial snapshot + create event.
func (s *Storage) AddNodeWithMeta(label string, props map[string]any, source, transaction string) (string, error) {
	return s.addNodeWithMeta(label, props, source, transaction, "")
}

func (s *Storage) addNodeWithMeta(label string, props map[string]any, source, transaction, fqn string) (string, error) {
	id := generateID()
	now := s.clock()
	tx := ensureTx(transaction)

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.nodes[id]; exists {
		return "", errors.New("node already exists")
	}
	// Issue #104: the FQN duplicate check is atomic with the insert —
	// both run under the write lock against the live-only index, so
	// concurrent adds of the same FQN cannot both pass. A duplicate
	// changes nothing and burns no rev, mirroring ErrEdgeExists.
	if fqn != "" {
		if holder, ok := s.nodesByFQN[fqn]; ok {
			return "", fmt.Errorf("%w %q (already held by node %s)", storage.ErrDuplicateFQN, fqn, holder)
		}
	}
	rev := int64(s.revCounter.Add(1))
	node := &types.Node{
		ID:         id,
		Label:      label,
		FQN:        fqn,
		Props:      cloneProps(props),
		Subgraphs:  map[string]*types.Subgraph{},
		CreatedRev: rev,
		History: []types.Snapshot{{
			Rev:         rev,
			EventTime:   now,
			LogicalTime: now,
			Props:       cloneProps(props),
			Source:      source,
			Transaction: tx,
		}},
	}
	s.nodes[id] = node
	if fqn != "" {
		if s.nodesByFQN == nil {
			s.nodesByFQN = make(map[string]string)
		}
		s.nodesByFQN[fqn] = id
	}
	if s.nodesByLabel[label] == nil { // perf: index
		s.nodesByLabel[label] = make(map[string]*types.Node) // perf: index
	} // perf: index
	s.nodesByLabel[label][id] = node // perf: index
	s.eventLog = append(s.eventLog, types.Event{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Op:          "create",
		ElementType: "node",
		ElementID:   id,
		Source:      source,
		Transaction: tx,
	})
	return id, nil
}

// AddToSubgraph records subgraph membership on the stored node. n is
// typically a read copy (issue #94: reads return deep copies), so the
// stored node is resolved by n.ID; the caller's copy is mirrored so it
// reflects the change. A detached n (unknown ID) is mutated in place,
// preserving the pre-copy behaviour for that case.
func (s *Storage) AddToSubgraph(n *types.Node, sgName, sgDesc string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	subgraph := &types.Subgraph{
		Name:        sgName,
		Description: sgDesc,
	}
	if stored, ok := s.nodes[n.ID]; ok && stored != n {
		if stored.Subgraphs == nil {
			stored.Subgraphs = map[string]*types.Subgraph{}
		}
		cp := *subgraph
		stored.Subgraphs[sgName] = &cp
	}
	if n.Subgraphs == nil {
		n.Subgraphs = map[string]*types.Subgraph{}
	}
	n.Subgraphs[sgName] = subgraph
}

func (s *Storage) RemoveFromSubgraph(n *types.Node, sgName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stored, ok := s.nodes[n.ID]; ok && stored != n {
		delete(stored.Subgraphs, sgName)
	}
	delete(n.Subgraphs, sgName)
}

func (s *Storage) AddEdge(from, to, kind string, props map[string]any) error {
	return s.AddEdgeWithMeta(from, to, kind, props, "", "")
}

// version: edge — AddEdgeWithMeta records the initial snapshot + create event.
func (s *Storage) AddEdgeWithMeta(from, to, kind string, props map[string]any, source, transaction string) error {
	fromID, fromOk := s.ResolveNode(from)
	toID, toOk := s.ResolveNode(to)
	if !fromOk {
		return fmt.Errorf("source node %q not found (looked up by id, then by fqn)", from)
	}
	if !toOk {
		return fmt.Errorf("target node %q not found (looked up by id, then by fqn)", to)
	}
	from, to = fromID, toID
	id := fmt.Sprintf("%s->%s@%s", from, to, kind)

	s.mu.Lock()
	defer s.mu.Unlock()

	// ADR 0014: a live duplicate is an error and changes nothing — no
	// overwrite, no snapshot, no event, no rev burned. A tombstoned
	// edge resurrects in place so its history stays append-only.
	edge, exists := s.edges[id]
	if exists && edge.DeletedAt == nil {
		return fmt.Errorf("%w: %s", storage.ErrEdgeExists, id)
	}
	now := s.clock()
	rev := int64(s.revCounter.Add(1))
	tx := ensureTx(transaction)
	snap := types.Snapshot{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Props:       cloneProps(props),
		Source:      source,
		Transaction: tx,
	}
	if exists {
		edge.Props = cloneProps(props)
		edge.DeletedAt = nil
		edge.History = append(edge.History, snap)
	} else {
		edge = &types.Edge{
			ID:         id,
			From:       from,
			To:         to,
			Kind:       kind,
			Props:      cloneProps(props),
			Subgraphs:  map[string]*types.Subgraph{},
			CreatedRev: rev,
			History:    []types.Snapshot{snap},
		}
		s.edges[id] = edge
		indexEdge(s, edge) // perf: edge-index
	}
	s.eventLog = append(s.eventLog, types.Event{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Op:          "create",
		ElementType: "edge",
		ElementID:   id,
		From:        from,
		To:          to,
		Kind:        kind,
		Source:      source,
		Transaction: tx,
	})
	return nil
}

func (s *Storage) GetNode(id string) (*types.Node, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, ok := s.nodes[id]
	if !ok {
		return nil, false
	}
	return cloneNode(n), true
}

func (s *Storage) GetEdge(id string) (*types.Edge, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.edges[id]
	if !ok {
		return nil, false
	}
	return cloneEdge(e), true
}

func (s *Storage) GetAllNodes() []*types.Node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := make([]*types.Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		if n.DeletedAt != nil { // version: live-only enumeration
			continue
		}
		list = append(list, cloneNode(n))
	}
	return list
}

func (s *Storage) GetNodesByLabel(label string) []*types.Node { // perf: index
	s.mu.RLock()                        // perf: index
	defer s.mu.RUnlock()                // perf: index
	bucket, ok := s.nodesByLabel[label] // perf: index
	if !ok {                            // perf: index
		return []*types.Node{} // perf: index
	} // perf: index
	list := make([]*types.Node, 0, len(bucket)) // perf: index
	for _, n := range bucket {                  // perf: index
		if n.DeletedAt != nil { // version: live-only enumeration
			continue
		}
		list = append(list, cloneNode(n)) // perf: index
	} // perf: index
	return list // perf: index
} // perf: index

func (s *Storage) GetAllEdges() []*types.Edge {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := make([]*types.Edge, 0, len(s.edges))
	for _, e := range s.edges {
		if e.DeletedAt != nil { // version: edge — live-only enumeration
			continue
		}
		list = append(list, cloneEdge(e))
	}
	return list
}

func (s *Storage) GetEdgesFrom(from string) []*types.Edge { // perf: edge-index
	s.mu.RLock()                               // perf: edge-index
	defer s.mu.RUnlock()                       // perf: edge-index
	if bucket, ok := s.edgesByFrom[from]; ok { // perf: edge-index
		return liveBucket(bucket) // perf: edge-index
	} // perf: edge-index
	return []*types.Edge{} // perf: edge-index
} // perf: edge-index

func (s *Storage) GetEdgesTo(to string) []*types.Edge { // perf: edge-index
	s.mu.RLock()                           // perf: edge-index
	defer s.mu.RUnlock()                   // perf: edge-index
	if bucket, ok := s.edgesByTo[to]; ok { // perf: edge-index
		return liveBucket(bucket) // perf: edge-index
	} // perf: edge-index
	return []*types.Edge{} // perf: edge-index
} // perf: edge-index

func (s *Storage) GetEdgesByKind(kind string) []*types.Edge { // perf: edge-index
	s.mu.RLock()                               // perf: edge-index
	defer s.mu.RUnlock()                       // perf: edge-index
	if bucket, ok := s.edgesByKind[kind]; ok { // perf: edge-index
		return liveBucket(bucket) // perf: edge-index
	} // perf: edge-index
	return []*types.Edge{} // perf: edge-index
} // perf: edge-index

// liveBucket copies live edges from one index bucket. Tombstoned edges stay
// in the index (still findable via GetEdge) but are hidden here, mirroring
// the GetNodesByLabel live-only convention. Caller must hold at least RLock.
// perf: edge-index
func liveBucket(bucket map[string]*types.Edge) []*types.Edge {
	list := make([]*types.Edge, 0, len(bucket))
	for _, e := range bucket {
		if e.DeletedAt != nil { // version: edge — live-only enumeration
			continue
		}
		list = append(list, cloneEdge(e))
	}
	return list
}

// indexEdge inserts e into all three edge indexes; caller must hold the
// write lock. From/To/Kind never change after creation so entries are
// stable for the edge's lifetime, including after tombstoning.
// perf: edge-index
func indexEdge(s *Storage, e *types.Edge) {
	if s.edgesByFrom[e.From] == nil {
		s.edgesByFrom[e.From] = make(map[string]*types.Edge)
	}
	s.edgesByFrom[e.From][e.ID] = e
	if s.edgesByTo[e.To] == nil {
		s.edgesByTo[e.To] = make(map[string]*types.Edge)
	}
	s.edgesByTo[e.To][e.ID] = e
	if s.edgesByKind[e.Kind] == nil {
		s.edgesByKind[e.Kind] = make(map[string]*types.Edge)
	}
	s.edgesByKind[e.Kind][e.ID] = e
}

func (s *Storage) UpdateNode(id string, props map[string]any) error {
	return s.UpdateNodeWithMeta(id, props, "", "")
}

// version: write-path — UpdateNode appends a snapshot; Props keeps REPLACE semantics.
func (s *Storage) UpdateNodeWithMeta(id string, props map[string]any, source, transaction string) error {
	now := s.clock()
	tx := ensureTx(transaction)

	s.mu.Lock()
	defer s.mu.Unlock()

	node, ok := s.nodes[id]
	if !ok {
		return fmt.Errorf("node not found")
	}
	if node.DeletedAt != nil {
		return fmt.Errorf("node deleted")
	}

	rev := int64(s.revCounter.Add(1))
	node.Props = cloneProps(props)
	node.History = append(node.History, types.Snapshot{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Props:       cloneProps(props),
		Source:      source,
		Transaction: tx,
	})
	s.eventLog = append(s.eventLog, types.Event{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Op:          "update",
		ElementType: "node",
		ElementID:   id,
		Source:      source,
		Transaction: tx,
	})
	return nil
}

func (s *Storage) UpdateEdge(id string, props map[string]any) error {
	return s.UpdateEdgeWithMeta(id, props, "", "")
}

// version: edge — UpdateEdge appends a snapshot; Props keeps REPLACE semantics.
func (s *Storage) UpdateEdgeWithMeta(id string, props map[string]any, source, transaction string) error {
	now := s.clock()
	tx := ensureTx(transaction)

	s.mu.Lock()
	defer s.mu.Unlock()

	edge, ok := s.edges[id]
	if !ok {
		return fmt.Errorf("edge not found")
	}
	if edge.DeletedAt != nil {
		return fmt.Errorf("edge deleted")
	}

	rev := int64(s.revCounter.Add(1))
	edge.Props = cloneProps(props)
	edge.History = append(edge.History, types.Snapshot{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Props:       cloneProps(props),
		Source:      source,
		Transaction: tx,
	})
	s.eventLog = append(s.eventLog, types.Event{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Op:          "update",
		ElementType: "edge",
		ElementID:   id,
		From:        edge.From,
		To:          edge.To,
		Kind:        edge.Kind,
		Source:      source,
		Transaction: tx,
	})
	return nil
}

func (s *Storage) findEdges(match func(*types.Edge) bool) []*types.Edge {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var result []*types.Edge
	for _, e := range s.edges {
		if e.DeletedAt != nil { // version: edge — tombstones hidden centrally
			continue
		}
		if match(e) {
			result = append(result, cloneEdge(e))
		}
	}
	return result
}

func (s *Storage) GetNodesIn(subgraph string) []*types.Node {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []*types.Node
	for _, n := range s.nodes {
		if n.DeletedAt != nil { // version: live-only enumeration
			continue
		}
		if _, exists := n.Subgraphs[subgraph]; exists {
			result = append(result, cloneNode(n))
		}
	}
	return result
}

func (s *Storage) GetEdgesIn(subgraph string) []*types.Edge {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []*types.Edge
	for _, e := range s.edges {
		if e.DeletedAt != nil { // version: edge — live-only enumeration
			continue
		}
		// Edge belongs to subgraph if both ends do AND edge hasn't been removed
		fromNode, ok1 := s.nodes[e.From]
		toNode, ok2 := s.nodes[e.To]
		if !ok1 || !ok2 {
			continue
		}
		sgInstance, fromNodeExists := fromNode.Subgraphs[subgraph]
		_, toNodeExists := toNode.Subgraphs[subgraph]

		if fromNodeExists && toNodeExists {
			// Optionally: ensure edge itself includes subgraph
			if _, exists := e.Subgraphs[subgraph]; exists {
				result = append(result, cloneEdge(e))
			} else {
				// Auto-inherit on a deep copy (issue #94).
				cp := cloneEdge(e)
				if cp.Subgraphs == nil {
					cp.Subgraphs = map[string]*types.Subgraph{}
				}
				sgCopy := *sgInstance
				cp.Subgraphs[subgraph] = &sgCopy
				result = append(result, cp)
			}
		}
	}
	return result
}

func (s *Storage) DeleteNode(id string) error {
	return s.DeleteNodeWithMeta(id, "", "")
}

// version: edge — DeleteNode is a tombstone, not a removal.
// The node stays findable via GetNode with DeletedAt set; incident
// edges are tombstoned too (version: cascade-tombstone), never hard-deleted.
func (s *Storage) DeleteNodeWithMeta(id, source, transaction string) error {
	now := s.clock()
	tx := ensureTx(transaction)

	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[id] // perf: index
	if !ok {             // perf: index
		return fmt.Errorf("node not found")
	}
	if n.DeletedAt != nil {
		return fmt.Errorf("node already deleted")
	}
	rev := int64(s.revCounter.Add(1))
	n.History = append(n.History, types.Snapshot{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Props:       cloneProps(n.Props),
		Source:      source,
		Transaction: tx,
		Deleted:     true,
	})
	n.DeletedAt = &now
	if n.FQN != "" && s.nodesByFQN[n.FQN] == id {
		delete(s.nodesByFQN, n.FQN) // issue #104: keep the live-only index exact
	}
	n.FQN = "" // version: fqn — a tombstoned name is free for reuse
	s.eventLog = append(s.eventLog, types.Event{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Op:          "delete",
		ElementType: "node",
		ElementID:   id,
		Source:      source,
		Transaction: tx,
	})
	// version: cascade-tombstone — incident edges are tombstoned, never hard-deleted.
	// They stay findable via GetEdge with DeletedAt set; live-only
	// enumeration (findEdges/GetAllEdges/GetEdgesIn) already skips them.
	// Edge events share the parent's Source/Transaction so the whole
	// operation groups under one txid.
	// perf: edge-index — incident edges come from the from/to indexes,
	// O(incident) instead of an O(N) scan. A self-loop id->id sits in both
	// buckets, so dedupe by edge ID.
	seen := make(map[string]struct{}, len(s.edgesByFrom[id])+len(s.edgesByTo[id]))        // perf: edge-index
	for _, bucket := range []map[string]*types.Edge{s.edgesByFrom[id], s.edgesByTo[id]} { // perf: edge-index
		for eid, e := range bucket { // perf: edge-index
			if _, dup := seen[eid]; dup { // perf: edge-index
				continue // perf: edge-index
			} // perf: edge-index
			seen[eid] = struct{}{}  // perf: edge-index
			if e.DeletedAt != nil { // version: cascade-tombstone — skip already-tombstoned edges
				continue
			}
			rev := int64(s.revCounter.Add(1)) // version: cascade-tombstone — one rev per cascaded edge
			e.History = append(e.History, types.Snapshot{
				Rev:         rev,
				EventTime:   now,
				LogicalTime: now,
				Props:       cloneProps(e.Props),
				Source:      source,
				Transaction: tx,
				Deleted:     true,
			})
			t := now // version: cascade-tombstone — per-edge DeletedAt copy
			e.DeletedAt = &t
			s.eventLog = append(s.eventLog, types.Event{
				Rev:         rev,
				EventTime:   now,
				LogicalTime: now,
				Op:          "delete",
				ElementType: "edge",
				ElementID:   e.ID,
				From:        e.From,
				To:          e.To,
				Kind:        e.Kind,
				Source:      source,
				Transaction: tx,
			})
		}
	}
	return nil
}

func (s *Storage) DeleteEdge(from, to, kind string) error {
	return s.DeleteEdgeWithMeta(from, to, kind, "", "")
}

// version: edge — DeleteEdge is a tombstone, not a removal.
// The edge stays findable via GetEdge with DeletedAt set.
// perf: edge-index — tombstoning leaves the indexes untouched: the edge
// stays in all three buckets and live-only getters filter it via DeletedAt,
// exactly like nodesByLabel keeps tombstoned nodes.
func (s *Storage) DeleteEdgeWithMeta(from, to, kind, source, transaction string) error {
	now := s.clock()
	tx := ensureTx(transaction)

	s.mu.Lock()
	defer s.mu.Unlock()
	id := fmt.Sprintf("%s->%s@%s", from, to, kind)
	e, ok := s.edges[id]
	if !ok {
		return fmt.Errorf("edge not found")
	}
	if e.DeletedAt != nil {
		return fmt.Errorf("edge already deleted")
	}
	rev := int64(s.revCounter.Add(1))
	e.History = append(e.History, types.Snapshot{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Props:       cloneProps(e.Props),
		Source:      source,
		Transaction: tx,
		Deleted:     true,
	})
	e.DeletedAt = &now
	s.eventLog = append(s.eventLog, types.Event{
		Rev:         rev,
		EventTime:   now,
		LogicalTime: now,
		Op:          "delete",
		ElementType: "edge",
		ElementID:   id,
		From:        e.From,
		To:          e.To,
		Kind:        e.Kind,
		Source:      source,
		Transaction: tx,
	})
	return nil
}

// version: read-path — temporal + event-log queries (ADR 0002).

// GetNodeAt returns the node as of time t: latest snapshot with
// EventTime <= t. Tombstone at t, zero t, or unknown id → not-found.
func (s *Storage) GetNodeAt(id string, t time.Time) (*types.Node, bool) {
	if t.IsZero() {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, ok := s.nodes[id]
	if !ok {
		return nil, false
	}
	best := -1
	for i, snap := range n.History {
		if !snap.EventTime.After(t) {
			best = i
		}
	}
	if best < 0 || n.History[best].Deleted {
		return nil, false
	}
	cp := cloneNode(n)
	cp.Props = cloneProps(n.History[best].Props)
	cp.DeletedAt = nil
	cp.History = cloneSnapshots(n.History[:best+1])
	return cp, true
}

// GetNodeHistory returns the node's full history, newest-last.
func (s *Storage) GetNodeHistory(id string) []types.Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, ok := s.nodes[id]
	if !ok {
		return nil
	}
	return cloneSnapshots(n.History)
}

// version: edge — temporal reads for edges, mirroring GetNodeAt/GetNodeHistory.

// GetEdgeAt returns the edge as of time t: latest snapshot with
// EventTime <= t. Tombstone at t, zero t, or unknown id → not-found.
func (s *Storage) GetEdgeAt(id string, t time.Time) (*types.Edge, bool) {
	if t.IsZero() {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.edges[id]
	if !ok {
		return nil, false
	}
	best := -1
	for i, snap := range e.History {
		if !snap.EventTime.After(t) {
			best = i
		}
	}
	if best < 0 || e.History[best].Deleted {
		return nil, false
	}
	cp := cloneEdge(e)
	cp.Props = cloneProps(e.History[best].Props)
	cp.DeletedAt = nil
	cp.History = cloneSnapshots(e.History[:best+1])
	return cp, true
}

// GetEdgeHistory returns the edge's full history, newest-last.
func (s *Storage) GetEdgeHistory(id string) []types.Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.edges[id]
	if !ok {
		return nil
	}
	return cloneSnapshots(e.History)
}

// GetEvents returns events in [fromRev, toRev] inclusive, Rev ascending.
// toRev == 0 means "to current rev".
func (s *Storage) GetEvents(fromRev, toRev int64) []types.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	hi := toRev
	if hi == 0 {
		hi = int64(s.revCounter.Load())
	}
	var out []types.Event
	for _, e := range s.eventLog {
		if e.Rev >= fromRev && e.Rev <= hi {
			out = append(out, e)
		}
	}
	return cloneEvents(out)
}

// GetEventsByTransaction returns events sharing a transaction ID, Rev order.
func (s *Storage) GetEventsByTransaction(txID string) []types.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []types.Event
	for _, e := range s.eventLog {
		if e.Transaction == txID {
			out = append(out, e)
		}
	}
	return cloneEvents(out)
}

// EventsTouching returns events for one element ID, Rev order.
func (s *Storage) EventsTouching(elementID string) []types.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []types.Event
	for _, e := range s.eventLog {
		if e.ElementID == elementID {
			out = append(out, e)
		}
	}
	return cloneEvents(out)
}

// Helpers
// version: clock — injectable in production via now field; defaults to time.Now.
func (s *Storage) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// version: tx — per-call transaction auto-generates a UUID (ADR open decision #3).
func ensureTx(tx string) string {
	if tx != "" {
		return tx
	}
	return uuid.NewString()
}

var idSeq atomic.Uint64

func generateID() string {
	return fmt.Sprintf("n%d", idSeq.Add(1))
}
