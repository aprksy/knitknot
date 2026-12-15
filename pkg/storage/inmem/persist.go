package inmem

import (
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aprksy/knitknot/pkg/graph"
	"github.com/aprksy/knitknot/pkg/ports/types"
	"github.com/aprksy/knitknot/pkg/storage/file"
)

func init() {
	gob.Register(map[string]*types.Subgraph{}) // fix: H6
	// persist: props hold JSON-shaped values (STIX import flattens bundles
	// via map[string]any), so register the concrete types gob needs.
	gob.Register([]interface{}{})
	gob.Register(map[string]interface{}{})
}

// Save writes the current graph state to disk atomically: the gob is
// encoded to a temp file in the same directory, fsynced, then renamed
// over filename. A crash or encode failure mid-save therefore leaves
// the previous file intact instead of a truncated one (issue #90).
func (s *Storage) Save(filename string, engine *graph.GraphEngine) (err error) {
	dir := filepath.Dir(filename)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	// Preserve the existing file's permissions across the rename;
	// a brand-new file gets 0644 (CreateTemp alone would leave 0600).
	perm := os.FileMode(0644)
	if info, serr := os.Stat(filename); serr == nil {
		perm = info.Mode().Perm()
	}

	f, err := os.CreateTemp(dir, "."+filepath.Base(filename)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	// On any failure the temp file is removed and filename is untouched;
	// after a successful rename tmpName no longer exists.
	defer func() {
		_ = f.Close()
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		return err
	}

	saved := &file.SavedGraph{
		Version: file.CurrentVersion,
		Nodes:   make(map[string]*types.Node),
		Edges:   make(map[string]*types.Edge),
		Verbs:   make(map[string]types.Verb),
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	// Copy nodes and edges
	for id, n := range s.nodes {
		saved.Nodes[id] = n
	}
	for id, e := range s.edges {
		saved.Edges[id] = e
	}
	// version: persist — event log + rev counter ride along top-level.
	saved.RevCounter = s.revCounter.Load()
	saved.EventLog = append([]types.Event(nil), s.eventLog...)

	if engine != nil {
		saved.Verbs = engine.Verbs().All()
	}

	if err := gob.NewEncoder(f).Encode(saved); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filename); err != nil {
		return err
	}
	return syncDir(dir)
}

// syncDir fsyncs a directory so a rename inside it survives a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// Load populates the storage from a file
func (s *Storage) Load(filename string, engine *graph.GraphEngine) (err error) {
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	var saved file.SavedGraph
	decoder := gob.NewDecoder(f)
	if err := decoder.Decode(&saved); err != nil {
		return fmt.Errorf("failed to decode %s (expected version %s): %w", filename, file.CurrentVersion, err) // fix: H6
	}

	// version: migrate — v0.3 and earlier load with synthesized history; anything else must match.
	switch saved.Version {
	case file.CurrentVersion, "knitknot/v0.3", "knitknot/v0.2":
	default:
		return fmt.Errorf("unsupported version: %s (expected %s)", saved.Version, file.CurrentVersion)
	}

	if s.now == nil {
		s.now = time.Now
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Clear existing
	s.nodes = make(map[string]*types.Node)
	s.edges = make(map[string]*types.Edge)
	s.nodesByLabel = make(map[string]map[string]*types.Node) // perf: index
	s.nodesByFQN = make(map[string]string)                   // issue #104: rebuilt below
	s.edgesByFrom = make(map[string]map[string]*types.Edge)  // perf: edge-index
	s.edgesByTo = make(map[string]map[string]*types.Edge)    // perf: edge-index
	s.edgesByKind = make(map[string]map[string]*types.Edge)  // perf: edge-index

	// Restore
	for id, n := range saved.Nodes {
		if len(n.History) == 0 {
			// version: migrate — legacy nodes get one honest synthetic
			// snapshot: Rev=1, unknown times, Source="legacy".
			n.History = []types.Snapshot{{
				Rev:         1,
				LogicalTime: time.Time{},
				EventTime:   time.Time{},
				Props:       cloneProps(n.Props),
				Source:      "legacy",
			}}
			n.CreatedRev = 1
		}
		s.nodes[id] = n
		if s.nodesByLabel[n.Label] == nil { // perf: index
			s.nodesByLabel[n.Label] = make(map[string]*types.Node) // perf: index
		} // perf: index
		s.nodesByLabel[n.Label][id] = n // perf: index
		if n.FQN != "" && n.DeletedAt == nil {
			s.nodesByFQN[n.FQN] = id // issue #104: live-only FQN index
		}
	}
	for id, e := range saved.Edges {
		if len(e.History) == 0 {
			// version: edge — legacy edges get one honest synthetic
			// snapshot: Rev=1, unknown times, Source="legacy".
			e.History = []types.Snapshot{{
				Rev:         1,
				LogicalTime: time.Time{},
				EventTime:   time.Time{},
				Props:       cloneProps(e.Props),
				Source:      "legacy",
			}}
			e.CreatedRev = 1
		}
		s.edges[id] = e
		indexEdge(s, e) // perf: edge-index — rebuild all three indexes in one pass
	}

	// version: persist — restore the log; rev counter resumes past the
	// highest rev seen so no revision is ever reused.
	s.eventLog = append([]types.Event(nil), saved.EventLog...)
	maxRev := saved.RevCounter
	for _, n := range s.nodes {
		for _, snap := range n.History {
			if uint64(snap.Rev) > maxRev {
				maxRev = uint64(snap.Rev)
			}
		}
	}
	// version: edge — edge snapshots also advance the counter.
	for _, e := range s.edges {
		for _, snap := range e.History {
			if uint64(snap.Rev) > maxRev {
				maxRev = uint64(snap.Rev)
			}
		}
	}
	for _, e := range s.eventLog {
		if uint64(e.Rev) > maxRev {
			maxRev = uint64(e.Rev)
		}
	}
	s.revCounter.Store(maxRev)

	// persist: resync the process-global node ID counter past any
	// restored n<digits> IDs. Without this, the first AddNode after a
	// Load in a fresh process reissues n1 and collides with restored
	// nodes ("node already exists").
	var maxSeen uint64
	for id := range s.nodes {
		var n uint64
		if _, err := fmt.Sscanf(id, "n%d", &n); err == nil && n > maxSeen {
			maxSeen = n
		}
	}
	for {
		cur := idSeq.Load()
		if cur >= maxSeen || idSeq.CompareAndSwap(cur, maxSeen) {
			break
		}
	}

	// After restoring nodes/edges
	if engine != nil {
		for name, verb := range saved.Verbs {
			engine.RegisterVerb(name, verb) // assuming engine is passed in
		}
	}

	return nil
}
