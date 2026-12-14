# ADR 0014 — Duplicate edge semantics: error on live duplicate, resurrect tombstone

- **Status:** accepted
- **Date:** 2026-12-14
- **Deciders:** aprksy (owner)
- **Issue:** #91

## Context

Edge identity is the deterministic `(from, to, kind)` triple — there are
no parallel edges. Until now `AddEdge` did not check existence: re-adding
the same triple silently overwrote props and, in the inmem backend,
destroyed the edge's entire history; in bolt the old snapshots remained,
so history showed a delete/create that never happened. An event `create`
was appended either way. For an engine whose differentiator is
append-only provenance (ADR 0002), silently destroying or fabricating
history is the worst of the available semantics.

## Decision

1. **Live duplicate → error.** `AddEdge`/`AddEdgeWithMeta` on a triple
   whose edge is live returns `storage.ErrEdgeExists` (wrapped with the
   edge ID) and changes nothing: no overwrite, no snapshot, no event,
   no revision burned. Identical in both backends.
2. **Tombstoned edge → resurrect.** Re-adding a deleted edge clears the
   tombstone, replaces props, and appends a create snapshot/event, so
   history stays append-only (create → delete → create). The original
   `CreatedRev` and subgraph membership are preserved. Without this,
   CONNECT-after-DELETE (and sync prune-then-re-add) would be
   permanently impossible for a triple.
3. **Callers that upsert keep doing so explicitly.** The STIX, memory,
   and sync importers already check existence before adding
   (`findEdge` / `GetEdgesFrom` scan) and route re-imports through
   `UpdateEdge`; their idempotency is unchanged and covered by their
   existing re-import tests. The DSL executor surfaces the error to the
   user on a duplicate CONNECT.

## Consequences

- Breaking for any caller that relied on overwrite-by-re-add: it now
  gets an error and must use `UpdateEdge` (or check existence first,
  like the importers).
- History and the event log can no longer be silently rewritten by a
  duplicate write; provenance claims hold for edges as they do for
  nodes.
