package inmem

import (
	"reflect"
	"time"

	"github.com/aprksy/knitknot/pkg/ports/types"
)

// Deep-copy helpers (issue #94). Every value that crosses the storage
// boundary in either direction is cloned: reads return copies the
// caller may mutate freely, and writes store copies so later caller
// mutation of the props map cannot reach stored state. This matches
// the bolt backend, which decodes a fresh value on every read.

func cloneNode(n *types.Node) *types.Node {
	if n == nil {
		return nil
	}
	cp := *n
	cp.Props = cloneProps(n.Props)
	cp.Subgraphs = cloneSubgraphs(n.Subgraphs)
	cp.History = cloneSnapshots(n.History)
	cp.DeletedAt = cloneTime(n.DeletedAt)
	return &cp
}

func cloneEdge(e *types.Edge) *types.Edge {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Props = cloneProps(e.Props)
	cp.Subgraphs = cloneSubgraphs(e.Subgraphs)
	cp.History = cloneSnapshots(e.History)
	cp.DeletedAt = cloneTime(e.DeletedAt)
	return &cp
}

func cloneNodes(in []*types.Node) []*types.Node {
	out := make([]*types.Node, len(in))
	for i, n := range in {
		out[i] = cloneNode(n)
	}
	return out
}

func cloneEdges(in []*types.Edge) []*types.Edge {
	out := make([]*types.Edge, len(in))
	for i, e := range in {
		out[i] = cloneEdge(e)
	}
	return out
}

func cloneSubgraphs(in map[string]*types.Subgraph) map[string]*types.Subgraph {
	if in == nil {
		return nil
	}
	out := make(map[string]*types.Subgraph, len(in))
	for k, v := range in {
		if v == nil {
			out[k] = nil
			continue
		}
		cp := *v
		out[k] = &cp
	}
	return out
}

func cloneSnapshots(in []types.Snapshot) []types.Snapshot {
	if in == nil {
		return nil
	}
	out := make([]types.Snapshot, len(in))
	for i, snap := range in {
		out[i] = snap
		out[i].Props = cloneProps(snap.Props)
	}
	return out
}

func cloneEvents(in []types.Event) []types.Event {
	if in == nil {
		return nil
	}
	out := make([]types.Event, len(in))
	for i, ev := range in {
		out[i] = ev
		out[i].Props = cloneProps(ev.Props)
	}
	return out
}

func cloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

// cloneProps deep-copies a props map, recursing into nested
// JSON-shaped values (maps and slices), which is what STIX import and
// the DSL produce. Other map/slice types are cloned via reflection;
// scalars and opaque values are returned as-is.
func cloneProps(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return cloneProps(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = cloneValue(e)
		}
		return out
	case []string:
		return append([]string(nil), t...)
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, e := range t {
			out[k] = e
		}
		return out
	case nil:
		return nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			val := iter.Value()
			cloned := cloneValue(val.Interface())
			cv := reflect.ValueOf(cloned)
			if !cv.IsValid() {
				cv = reflect.Zero(rv.Type().Elem())
			} else if !cv.Type().AssignableTo(rv.Type().Elem()) {
				if cv.Type().ConvertibleTo(rv.Type().Elem()) {
					cv = cv.Convert(rv.Type().Elem())
				} else {
					cv = val
				}
			}
			out.SetMapIndex(iter.Key(), cv)
		}
		return out.Interface()
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return v
		}
		out := reflect.MakeSlice(reflect.SliceOf(rv.Type().Elem()), rv.Len(), rv.Len())
		for i := 0; i < rv.Len(); i++ {
			cloned := cloneValue(rv.Index(i).Interface())
			cv := reflect.ValueOf(cloned)
			if cv.IsValid() && cv.Type().AssignableTo(rv.Type().Elem()) {
				out.Index(i).Set(cv)
			} else {
				out.Index(i).Set(rv.Index(i))
			}
		}
		if rv.Kind() == reflect.Array {
			arr := reflect.New(rv.Type()).Elem()
			reflect.Copy(arr, out)
			return arr.Interface()
		}
		return out.Interface()
	}
	return v
}
