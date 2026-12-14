package bolt

import (
	"bytes"
	"fmt"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/aprksy/knitknot/pkg/ports/storage"
	"github.com/aprksy/knitknot/pkg/ports/types"
)

// batchTx is the storage.BatchTx handle bound to one open bbolt write
// transaction (issue #93). Unlike the previous ambient batchTx field
// on Storage, the transaction is reachable only through this handle,
// so no other goroutine can silently join it. Calls are serialised
// with mu because a bbolt Tx is not goroutine-safe.
type batchTx struct {
	s    *Storage
	tx   *bolt.Tx
	mu   sync.Mutex
	done bool
}

var _ storage.BatchTx = (*batchTx)(nil)

// guard serialises handle use and rejects use after Batch returned.
// Write methods surface the error; read methods (no error return)
// report not-found/empty via the zero values their callers check.
func (b *batchTx) guard() error {
	if b.done {
		return storage.ErrBatchDone
	}
	return nil
}

func (b *batchTx) AddNode(label string, props map[string]any) (string, error) {
	return b.AddNodeWithMeta(label, props, "", "")
}

func (b *batchTx) AddNodeWithMeta(label string, props map[string]any, source, transaction string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return "", err
	}
	return b.s.addNodeWithMetaTx(b.tx, label, props, source, transaction, "")
}

func (b *batchTx) AddNodeFQN(label, fqn string, props map[string]any) (string, error) {
	return b.AddNodeFQNWithMeta(label, fqn, props, "", "")
}

func (b *batchTx) AddNodeFQNWithMeta(label, fqn string, props map[string]any, source, transaction string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return "", err
	}
	return b.s.addNodeFQNWithMetaTx(b.tx, label, fqn, props, source, transaction)
}

func (b *batchTx) AddEdge(from, to, kind string, props map[string]any) error {
	return b.AddEdgeWithMeta(from, to, kind, props, "", "")
}

func (b *batchTx) AddEdgeWithMeta(from, to, kind string, props map[string]any, source, transaction string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return err
	}
	// Resolve inside the transaction so nodes created earlier in the
	// same batch are addressable by ID and FQN.
	fromID, fromOk := resolveNodeTx(b.tx, from)
	toID, toOk := resolveNodeTx(b.tx, to)
	if !fromOk {
		return fmt.Errorf("source node %q not found (looked up by id, then by fqn)", from)
	}
	if !toOk {
		return fmt.Errorf("target node %q not found (looked up by id, then by fqn)", to)
	}
	return b.s.addEdgeWithMetaTx(b.tx, fromID, toID, kind, props, source, transaction)
}

func (b *batchTx) UpdateNode(id string, props map[string]any) error {
	return b.UpdateNodeWithMeta(id, props, "", "")
}

func (b *batchTx) UpdateNodeWithMeta(id string, props map[string]any, source, transaction string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return err
	}
	return b.s.updateNodeWithMetaTx(b.tx, id, props, source, transaction)
}

func (b *batchTx) UpdateEdge(id string, props map[string]any) error {
	return b.UpdateEdgeWithMeta(id, props, "", "")
}

func (b *batchTx) UpdateEdgeWithMeta(id string, props map[string]any, source, transaction string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return err
	}
	return b.s.updateEdgeWithMetaTx(b.tx, id, props, source, transaction)
}

func (b *batchTx) DeleteNode(id string) error {
	return b.DeleteNodeWithMeta(id, "", "")
}

func (b *batchTx) DeleteNodeWithMeta(id, source, transaction string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return err
	}
	return b.s.deleteNodeWithMetaTx(b.tx, id, source, transaction)
}

func (b *batchTx) DeleteEdge(from, to, kind string) error {
	return b.DeleteEdgeWithMeta(from, to, kind, "", "")
}

func (b *batchTx) DeleteEdgeWithMeta(from, to, kind, source, transaction string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return err
	}
	id := fmt.Sprintf("%s->%s@%s", from, to, kind)
	return b.s.deleteEdgeWithMetaTx(b.tx, id, source, transaction)
}

func (b *batchTx) AddToSubgraph(nodeID, sgName, sgDesc string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return err
	}
	return b.s.addToSubgraphTx(b.tx, nodeID, sgName, sgDesc)
}

func (b *batchTx) RemoveFromSubgraph(nodeID, sgName string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.guard(); err != nil {
		return err
	}
	return b.s.removeFromSubgraphTx(b.tx, nodeID, sgName)
}

// --- reads: see the batch's uncommitted state ---

func (b *batchTx) GetNode(id string) (*types.Node, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil, false
	}
	return getNode(b.tx, id)
}

func (b *batchTx) GetEdge(id string) (*types.Edge, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil, false
	}
	return getEdge(b.tx, id)
}

func (b *batchTx) GetAllNodes() []*types.Node {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return getAllNodesTx(b.tx)
}

func (b *batchTx) GetAllEdges() []*types.Edge {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return getAllEdgesTx(b.tx)
}

func (b *batchTx) GetNodesByLabel(label string) []*types.Node {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return getNodesByLabelTx(b.tx, label)
}

func (b *batchTx) GetEdgesFrom(from string) []*types.Edge {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return scanEdges(b.tx, bkEdgesByFrom, from)
}

func (b *batchTx) GetEdgesTo(to string) []*types.Edge {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return scanEdges(b.tx, bkEdgesByTo, to)
}

func (b *batchTx) GetEdgesByKind(kind string) []*types.Edge {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return scanEdges(b.tx, bkEdgesByKind, kind)
}

func (b *batchTx) GetNodesIn(subgraph string) []*types.Node {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return getNodesInTx(b.tx, subgraph)
}

func (b *batchTx) GetEdgesIn(subgraph string) []*types.Edge {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil
	}
	return getEdgesInTx(b.tx, subgraph)
}

func (b *batchTx) GetNodeByFQN(fqn string) (*types.Node, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return nil, false
	}
	return getNodeByFQNTx(b.tx, fqn)
}

func (b *batchTx) ResolveNode(ref string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return "", false
	}
	return resolveNodeTx(b.tx, ref)
}

// --- tx-level read helpers, shared by Storage (committed snapshot via
// view) and batchTx (uncommitted state) ---

func getNodeByFQNTx(tx *bolt.Tx, fqn string) (*types.Node, bool) {
	if fqn == "" {
		return nil, false
	}
	id, ok := getIDByFQN(tx, fqn)
	if !ok {
		return nil, false
	}
	if n, ok := getNode(tx, id); ok && n.DeletedAt == nil {
		return n, true
	}
	return nil, false
}

func resolveNodeTx(tx *bolt.Tx, ref string) (string, bool) {
	if ref == "" {
		return "", false
	}
	if n, ok := getNode(tx, ref); ok && n.DeletedAt == nil {
		return ref, true
	}
	if id, ok := getIDByFQN(tx, ref); ok {
		if n, ok := getNode(tx, id); ok && n.DeletedAt == nil {
			return id, true
		}
	}
	return "", false
}

func getAllNodesTx(tx *bolt.Tx) []*types.Node {
	var out []*types.Node
	c := tx.Bucket(bkNodes).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		n, err := decodeNode(v)
		if err != nil || n.DeletedAt != nil {
			continue
		}
		out = append(out, n)
	}
	return out
}

func getAllEdgesTx(tx *bolt.Tx) []*types.Edge {
	var out []*types.Edge
	c := tx.Bucket(bkEdges).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		e, err := decodeEdge(v)
		if err != nil || e.DeletedAt != nil {
			continue
		}
		out = append(out, e)
	}
	return out
}

func getNodesByLabelTx(tx *bolt.Tx, label string) []*types.Node {
	out := []*types.Node{}
	p := prefixKey(label)
	c := tx.Bucket(bkNodesByLabel).Cursor()
	for k, _ := c.Seek(p); k != nil && bytes.HasPrefix(k, p); k, _ = c.Next() {
		n, ok := getNode(tx, string(k[len(p):]))
		if !ok || n.DeletedAt != nil {
			continue
		}
		out = append(out, n)
	}
	return out
}

func getNodesInTx(tx *bolt.Tx, subgraph string) []*types.Node {
	var out []*types.Node
	c := tx.Bucket(bkNodes).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		n, err := decodeNode(v)
		if err != nil || n.DeletedAt != nil {
			continue
		}
		if _, ok := n.Subgraphs[subgraph]; ok {
			out = append(out, n)
		}
	}
	return out
}

func getEdgesInTx(tx *bolt.Tx, subgraph string) []*types.Edge {
	var out []*types.Edge
	c := tx.Bucket(bkEdges).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		e, err := decodeEdge(v)
		if err != nil || e.DeletedAt != nil {
			continue
		}
		fromNode, ok1 := getNode(tx, e.From)
		toNode, ok2 := getNode(tx, e.To)
		if !ok1 || !ok2 {
			continue
		}
		sg, fromIn := fromNode.Subgraphs[subgraph]
		_, toIn := toNode.Subgraphs[subgraph]
		if !(fromIn && toIn) {
			continue
		}
		if _, ok := e.Subgraphs[subgraph]; ok {
			out = append(out, e)
		} else {
			cp := *e // auto-inherit, mirroring inmem
			cp.Subgraphs = make(map[string]*types.Subgraph, len(e.Subgraphs)+1)
			for sk, sv := range e.Subgraphs {
				cp.Subgraphs[sk] = sv
			}
			cp.Subgraphs[subgraph] = sg
			out = append(out, &cp)
		}
	}
	return out
}

func getNodeAtTx(tx *bolt.Tx, id string, t time.Time) (*types.Node, bool) {
	if t.IsZero() {
		return nil, false
	}
	n, ok := getNode(tx, id)
	if !ok {
		return nil, false
	}
	snaps := historyBefore(tx, id, 0)
	best := -1
	for i, snap := range snaps {
		if !snap.EventTime.After(t) {
			best = i
		}
	}
	if best < 0 || snaps[best].Deleted {
		return nil, false
	}
	cp := *n
	cp.Props = copyMap(snaps[best].Props)
	cp.DeletedAt = nil
	cp.History = append([]types.Snapshot(nil), snaps[:best+1]...)
	return &cp, true
}

func getEdgeAtTx(tx *bolt.Tx, id string, t time.Time) (*types.Edge, bool) {
	if t.IsZero() {
		return nil, false
	}
	e, ok := getEdge(tx, id)
	if !ok {
		return nil, false
	}
	snaps := historyBefore(tx, id, 0)
	best := -1
	for i, snap := range snaps {
		if !snap.EventTime.After(t) {
			best = i
		}
	}
	if best < 0 || snaps[best].Deleted {
		return nil, false
	}
	cp := *e
	cp.Props = copyMap(snaps[best].Props)
	cp.DeletedAt = nil
	cp.History = append([]types.Snapshot(nil), snaps[:best+1]...)
	return &cp, true
}

func getEventsTx(tx *bolt.Tx, fromRev, toRev int64) []types.Event {
	var out []types.Event
	hi := toRev
	if hi == 0 {
		hi = int64(getCounter(tx.Bucket(bkMeta), metaRevCounter))
	}
	c := tx.Bucket(bkEvents).Cursor()
	for k, v := c.Seek(revKey(fromRev)); k != nil && revFromKey(k) <= hi; k, v = c.Next() {
		ev, err := decodeEvent(v)
		if err != nil {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func scanEventsTx(tx *bolt.Tx, match func(*types.Event) bool) []types.Event {
	var out []types.Event
	c := tx.Bucket(bkEvents).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		ev, err := decodeEvent(v)
		if err != nil {
			continue
		}
		if match(&ev) {
			out = append(out, ev)
		}
	}
	return out
}
