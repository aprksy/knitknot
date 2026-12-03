package cmd

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/aprksy/knitknot/pkg/graph"
	"github.com/aprksy/knitknot/pkg/ports/storage"
	"github.com/aprksy/knitknot/pkg/ports/types"
)

// store: sync — ADR 0001 merge: additive upsert of every node/edge from
// --from into --to using the CTI STIXImporter pattern (stable-ID lookup +
// source-wins property merge), --prune for destructive propagation.
// Sync holds one engine at a time, never both locks simultaneously
// (single-writer rule); mutations group under one transaction ID.
func newSyncCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "sync",
		Short: "Sync graph data between storage backends",
		RunE: func(cmd *cobra.Command, args []string) error {
			fromURI, _ := cmd.Flags().GetString("from")
			if fromURI == "" {
				return fmt.Errorf("missing required --from flag (want --from <store-uri>)")
			}
			toURI, _ := cmd.Flags().GetString("to")
			if toURI == "" {
				return fmt.Errorf("missing required --to flag (want --to <store-uri>)")
			}
			prune, _ := cmd.Flags().GetBool("prune")
			return runSync(fromURI, toURI, prune)
		},
	}
	c.Flags().String("from", "", "Source store URI (e.g. gob:file.gob, bolt:graph.db)")
	c.Flags().String("to", "", "Destination store URI (e.g. gob:other.gob, bolt:other.db)")
	c.Flags().Bool("prune", false, "Delete nodes/edges in --to absent from --from")
	c.SilenceUsage = true
	return c
}

// store: sync — endpoint schemes with a loader below; anything else names
// honestly in the pair error (checked before Resolve so the message, not the
// unknown-scheme error, wins).
func syncSupportedScheme(scheme string) bool { return scheme == "gob" || scheme == "bolt" }

// store: sync — bolt stores do not persist verb definitions, so a sync
// whose source is bolt carries nodes and edges but no verbs.
func syncVerbWarning(fromScheme string) string {
	if fromScheme == "bolt" {
		return "warning: the bolt source does not persist verb definitions; this sync carries no verbs — re-register them on the destination if needed"
	}
	return ""
}

// store: sync — open one endpoint. Gob rides LoadGraph/SaveGraph (verb
// registries included); bolt opens the DB directly (verbs don't persist on
// bolt yet, so from-bolt merges none) and returns a Close func — bbolt
// holds an flock, so endpoints must close before anyone reopens the file.
// Bolt is already durable: no save step on the write side.
func openSyncEndpoint(scheme, path string) (*graph.GraphEngine, func(), error) {
	if scheme == "bolt" {
		se, err := boltBackend{}.Open(path)
		if err != nil {
			return nil, nil, err
		}
		closeFn := func() {
			if c, ok := se.(interface{ Close() error }); ok {
				_ = c.Close()
			}
		}
		eng := graph.NewGraphEngine(se)
		if err := wireExtensionVerbs(eng); err != nil {
			closeFn()
			return nil, nil, err
		}
		return eng, closeFn, nil
	}
	// gobBackend.Open(path) is LoadGraph(path).Storage(), so load via
	// LoadGraph to also retain the verb registries Open drops.
	eng, err := LoadGraph(path)
	if err != nil {
		return nil, nil, err
	}
	return eng, func() {}, nil
}

// store: sync — bare paths default to gob: (matching -f behavior); URIs keep
// their scheme so unregistered schemes still name correctly in errors.
func parseSyncURI(uri string) (scheme, path string) {
	if i := strings.Index(uri, ":"); i > 0 {
		return uri[:i], uri[i+1:]
	}
	return "gob", uri
}

func runSync(fromURI, toURI string, prune bool) error {
	fromScheme, fromPath := parseSyncURI(fromURI)
	toScheme, toPath := parseSyncURI(toURI)
	if !syncSupportedScheme(fromScheme) || !syncSupportedScheme(toScheme) {
		return fmt.Errorf("sync not implemented for %s -> %s yet", fromScheme, toScheme)
	}
	ensureDefaultStore()
	sel := storage.Default()
	// store: sync — resolve through the selector (validates registration).
	if _, err := sel.Resolve(fromScheme + ":" + fromPath); err != nil {
		return err
	}
	if _, err := sel.Resolve(toScheme + ":" + toPath); err != nil {
		return err
	}
	fromEngine, fromClose, err := openSyncEndpoint(fromScheme, fromPath)
	if err != nil {
		return err
	}
	defer fromClose()
	toEngine, toClose, err := openSyncEndpoint(toScheme, toPath)
	if err != nil {
		return err
	}
	defer toClose()
	fromSE, toSE := fromEngine.Storage(), toEngine.Storage()
	if w := syncVerbWarning(fromScheme); w != "" {
		fmt.Fprintln(os.Stderr, w)
	}

	// Pass 1: snapshot source, validate every edge endpoint against the
	// source's full node set before any mutation (mirrors STIXImporter).
	srcNodes := fromSE.GetAllNodes()
	srcEdges := fromSE.GetAllEdges()
	srcIDs := make(map[string]struct{}, len(srcNodes))
	for _, n := range srcNodes {
		srcIDs[n.ID] = struct{}{}
	}
	for _, e := range srcEdges {
		if _, ok := srcIDs[e.From]; !ok {
			return fmt.Errorf("sync: edge %q references unknown source node %q; aborting before any mutation", e.ID, e.From)
		}
		if _, ok := srcIDs[e.To]; !ok {
			return fmt.Errorf("sync: edge %q references unknown source node %q; aborting before any mutation", e.ID, e.To)
		}
	}

	// store: sync — one transaction groups all mutations (CTI importer style).
	tx := fmt.Sprintf("sync-%s", time.Now().UTC().Format(time.RFC3339Nano))

	// Pass 2: upsert nodes by stable ID (node.ID is the storage-assigned
	// canonical key); new nodes get fresh IDs tracked in idMap so edges
	// remap onto them. Source props win on conflict.
	// ID upsert presumes a shared ID space (true gob→gob, false across
	// backends). A dest that starts empty shares nothing with the source,
	// so every source row is new: skip the lookup, else freshly minted
	// dest IDs false-hit not-yet-synced source IDs and merge wrong entities.
	destFresh := len(toSE.GetAllNodes()) == 0 && len(toSE.GetAllEdges()) == 0
	idMap := make(map[string]string, len(srcNodes))
	for _, sn := range srcNodes {
		if !destFresh {
			if existing, ok := toSE.GetNode(sn.ID); ok {
				if merged := syncMergeProps(existing.Props, sn.Props); !reflect.DeepEqual(existing.Props, merged) {
					if err := updateNodeSync(toSE, existing.ID, merged, tx); err != nil {
						return fmt.Errorf("sync: update node %q: %w", sn.ID, err)
					}
				}
				idMap[sn.ID] = existing.ID
				continue
			}
		}
		newID, err := addNodeSync(toSE, sn.FQN, sn.Label, sn.Props, tx)
		if err != nil {
			return fmt.Errorf("sync: add node %q: %w", sn.ID, err)
		}
		idMap[sn.ID] = newID
	}
	// Upsert edges by (from, to, kind) triple — the edge's stable identity
	// (edge.ID derives from it) — same GetEdgesFrom scan as STIXImporter.
	for _, se := range srcEdges {
		from, to := idMap[se.From], idMap[se.To]
		var found *types.Edge
		for _, e := range toSE.GetEdgesFrom(from) {
			if e.To == to && e.Kind == se.Kind {
				found = e
				break
			}
		}
		if found != nil {
			if merged := syncMergeProps(found.Props, se.Props); !reflect.DeepEqual(found.Props, merged) {
				if err := updateEdgeSync(toSE, found.ID, merged, tx); err != nil {
					return fmt.Errorf("sync: update edge %q: %w", se.ID, err)
				}
			}
			continue
		}
		if err := addEdgeSync(toSE, from, to, se.Kind, se.Props, tx); err != nil {
			return fmt.Errorf("sync: add edge %q: %w", se.ID, err)
		}
	}
	// Verbs merge by name; existing --to verbs survive unless overridden.
	for name, def := range fromEngine.Verbs().All() {
		toEngine.RegisterVerb(name, def)
	}
	if prune {
		wantEdges := make(map[string]struct{}, len(srcEdges))
		for _, se := range srcEdges {
			wantEdges[idMap[se.From]+"\x00"+idMap[se.To]+"\x00"+se.Kind] = struct{}{}
		}
		for _, e := range toSE.GetAllEdges() {
			if _, ok := wantEdges[e.From+"\x00"+e.To+"\x00"+e.Kind]; !ok {
				if err := deleteEdgeSync(toSE, e.From, e.To, e.Kind, tx); err != nil {
					return fmt.Errorf("sync: prune edge %q: %w", e.ID, err)
				}
			}
		}
		keep := make(map[string]struct{}, len(idMap))
		for _, id := range idMap {
			keep[id] = struct{}{}
		}
		for _, n := range toSE.GetAllNodes() {
			if _, ok := keep[n.ID]; !ok {
				if err := deleteNodeSync(toSE, n.ID, tx); err != nil {
					return fmt.Errorf("sync: prune node %q: %w", n.ID, err)
				}
			}
		}
	}
	if toScheme == "gob" {
		return SaveGraph(toEngine, toPath)
	}
	return nil // bolt destination is durable on write
}

// store: sync — optional versioned write path carrying source/transaction;
// backends without it fall back to plain StorageEngine writes.
type syncMetaStore interface {
	AddNodeWithMeta(label string, props map[string]any, source, transaction string) (string, error)
	AddEdgeWithMeta(from, to, kind string, props map[string]any, source, transaction string) error
	UpdateNodeWithMeta(id string, props map[string]any, source, transaction string) error
	UpdateEdgeWithMeta(id string, props map[string]any, source, transaction string) error
	DeleteNodeWithMeta(id, source, transaction string) error
	DeleteEdgeWithMeta(from, to, kind, source, transaction string) error
}

// store: sync — provenance source recorded on every synced snapshot.
const syncSource = "sync"

func addNodeSync(s storage.StorageEngine, fqn, label string, props map[string]any, tx string) (string, error) {
	if fqn != "" {
		if fs, ok := s.(interface {
			AddNodeFQNWithMeta(label, fqn string, props map[string]any, source, transaction string) (string, error)
		}); ok {
			return fs.AddNodeFQNWithMeta(label, fqn, props, syncSource, tx)
		}
	}
	if ms, ok := s.(syncMetaStore); ok {
		return ms.AddNodeWithMeta(label, props, syncSource, tx)
	}
	return s.AddNode(label, props)
}

func addEdgeSync(s storage.StorageEngine, from, to, kind string, props map[string]any, tx string) error {
	if ms, ok := s.(syncMetaStore); ok {
		return ms.AddEdgeWithMeta(from, to, kind, props, syncSource, tx)
	}
	return s.AddEdge(from, to, kind, props)
}

func updateNodeSync(s storage.StorageEngine, id string, props map[string]any, tx string) error {
	if ms, ok := s.(syncMetaStore); ok {
		return ms.UpdateNodeWithMeta(id, props, syncSource, tx)
	}
	return s.UpdateNode(id, props)
}

func updateEdgeSync(s storage.StorageEngine, id string, props map[string]any, tx string) error {
	if ms, ok := s.(syncMetaStore); ok {
		return ms.UpdateEdgeWithMeta(id, props, syncSource, tx)
	}
	return s.UpdateEdge(id, props)
}

func deleteNodeSync(s storage.StorageEngine, id, tx string) error {
	if ms, ok := s.(syncMetaStore); ok {
		return ms.DeleteNodeWithMeta(id, syncSource, tx)
	}
	return s.DeleteNode(id)
}

func deleteEdgeSync(s storage.StorageEngine, from, to, kind, tx string) error {
	if ms, ok := s.(syncMetaStore); ok {
		return ms.DeleteEdgeWithMeta(from, to, kind, syncSource, tx)
	}
	return s.DeleteEdge(from, to, kind)
}

// store: sync — source-wins overlay, same rule as the CTI importer: incoming
// props override, existing keys survive, neither input mutated.
func syncMergeProps(old, new map[string]any) map[string]any {
	out := make(map[string]any, len(old)+len(new))
	for k, v := range old {
		out[k] = v
	}
	for k, v := range new {
		out[k] = v
	}
	return out
}

func init() {
	RootCmd.AddCommand(newSyncCmd())
}
