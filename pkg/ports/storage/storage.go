package storage

import (
	"errors"

	"github.com/aprksy/knitknot/pkg/ports/types"
)

// ErrEdgeExists is returned by AddEdge when a live edge with the same
// (from, to, kind) triple already exists (ADR 0014). Edge identity is
// the triple, so there are no parallel edges; callers that want to
// change an existing edge use UpdateEdge, and importers that re-import
// check existence first (upsert). Re-adding a tombstoned edge is not
// an error: it resurrects the edge, appending to its history.
var ErrEdgeExists = errors.New("edge already exists")

// ErrDuplicateFQN is returned by AddNodeFQN when a live node already
// holds the FQN (issue #104). FQN uniqueness among live nodes is the
// stable-identity contract (ADR 0013), so consumers must be able to
// classify "identity already exists" with errors.Is instead of
// string-matching. The wrapped message still names the FQN and the
// holding node for debugging; a tombstoned node's FQN is free and
// re-adding it is not an error.
var ErrDuplicateFQN = errors.New("duplicate fqn")

// StorageEngine handles persistence of nodes/edges.
//
// Copy contract (issue #94): values crossing this boundary are copies.
// Reads return deep copies — Props (including nested maps/slices),
// History snapshots, and Subgraphs — that the caller may mutate
// freely without affecting stored state or racing other goroutines.
// Writes store deep copies of the props they are given, so later
// caller mutation cannot reach stored state either. Both backends
// honour this: bolt by decoding fresh values per read, inmem by
// cloning.
type StorageEngine interface {
	AddNode(label string, props map[string]any) (string, error)
	// AddEdge creates the (from, to, kind) edge. A live duplicate
	// returns ErrEdgeExists and changes nothing; a tombstoned edge
	// is resurrected with its history preserved (ADR 0014).
	AddEdge(from, to, kind string, props map[string]any) error
	GetNode(id string) (*types.Node, bool)
	GetEdge(id string) (*types.Edge, bool)
	GetAllNodes() []*types.Node
	GetNodesByLabel(label string) []*types.Node // perf: index
	GetAllEdges() []*types.Edge
	GetEdgesFrom(from string) []*types.Edge
	GetEdgesTo(to string) []*types.Edge
	GetEdgesByKind(kind string) []*types.Edge
	GetNodesIn(subgraph string) []*types.Node
	GetEdgesIn(subgraph string) []*types.Edge

	UpdateNode(id string, props map[string]any) error
	UpdateEdge(id string, props map[string]any) error
	DeleteNode(id string) error
	DeleteEdge(from, to, kind string) error
}
