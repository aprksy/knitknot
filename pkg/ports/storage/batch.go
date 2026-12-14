package storage

import (
	"errors"

	"github.com/aprksy/knitknot/pkg/ports/types"
)

// ErrBatchInProgress is returned when a write is attempted through the
// Storage handle while a Batch is open, or when Batch is called while
// another batch (or a single write) is in flight. Inside a batch, all
// reads and writes must go through the BatchTx handle (issue #93).
var ErrBatchInProgress = errors.New("batch already in progress: use the BatchTx handle")

// ErrBatchDone is returned by BatchTx write methods called after the
// Batch function has returned and its transaction is closed.
var ErrBatchDone = errors.New("batch transaction already closed")

// BatchTx is the handle passed to a Batch function. It exposes the
// full storage surface bound to the open transaction: writes join the
// transaction (commit/rollback together), reads see uncommitted
// state. It is safe for concurrent use (calls are serialised), but
// must not be used after Batch returns.
type BatchTx interface {
	StorageEngine

	AddNodeFQN(label, fqn string, props map[string]any) (string, error)
	AddNodeFQNWithMeta(label, fqn string, props map[string]any, source, transaction string) (string, error)
	AddNodeWithMeta(label string, props map[string]any, source, transaction string) (string, error)
	AddEdgeWithMeta(from, to, kind string, props map[string]any, source, transaction string) error
	UpdateNodeWithMeta(id string, props map[string]any, source, transaction string) error
	UpdateEdgeWithMeta(id string, props map[string]any, source, transaction string) error
	DeleteNodeWithMeta(id, source, transaction string) error
	DeleteEdgeWithMeta(from, to, kind, source, transaction string) error
	AddToSubgraph(nodeID, sgName, sgDesc string) error
	RemoveFromSubgraph(nodeID, sgName string) error

	GetNodeByFQN(fqn string) (*types.Node, bool)
	ResolveNode(ref string) (string, bool)
}

// Batcher is implemented by backends that can run a function inside a
// single write transaction. Backends that don't implement it are used
// statement-by-statement by importers.
type Batcher interface {
	Batch(fn func(tx BatchTx) error) error
}
