package storage

import "github.com/aprksy/knitknot/pkg/ports/types"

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
