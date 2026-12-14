# Status

> **Living document.** A point-in-time snapshot of what users can rely on
> with the current build of knitknot. Updated as the codebase changes.
> Last updated: 2026-12-14 (the v0.6.0 tree: six P0 hardening fixes,
> issues #89–#94, PRs #95–#100, on top of v0.5.0).

This document is intentionally candid. It describes behavior as it is, not
as we wish it were. If a statement here disagrees with reality, reality wins
and this file is wrong — file an issue or send a PR.

---

## What works

> [updated 2026-12-14] v0.6.0 hardening: serve loopback warning incl.
> empty-host binds, atomic gob save, FQN edge resolution in the executor,
> duplicate-edge errors (ADR 0014), inmem deep-copy reads, explicit
> `BatchTx` handle for bolt. Earlier: extensions framework, CTI Stage 1+2,
> `--store`, versioning, `--source`, DOT hardening.

These capabilities are tested by the suite (see [Test coverage](#test-coverage)
below) and have been used against the shipped `data.gob` sample:

- **Fluent DSL**: `Find('Label')`, `Has(rel, value)`, `Where(field, op, value)`,
  `WhereEdge(field, op, value)`, `Limit(n)`, `In(subgraph)`, plus bounded
  multi-hop `Follow`/`Reach` (ADR 0004).
- **REPL**: `ADDNODE`, `CONNECT A --rel--> B`, `UPDATE NODE|EDGE`,
  `DELETE NODE|EDGE`, `EXPLAIN`, `DEFINE <verb> TO <Label> VIA <prop>`,
  `LIST VERBS`, `SAVE`, `LOAD`. `exit` and `quit` both save any loaded file
  before closing (and Ctrl+D does too).
  [updated 2026-10-22] Write commands parse through the DSL grammar
  (ADR 0009): spaced property values need quoting now — `name='John
  Doe'`, not `name=John Doe`; negative numbers, quoted ids and inline
  edge props (`--rel k=v-->`) work as documented in
  [dsl-syntax.md](docs/dsl-syntax.md). Programmatic consumers get the
  same paths via `dsl.ParseProgram` + `GraphEngine.Execute`.
- **Persistence**: `Save`/`Load` to `.gob` binary format. The current format
  version is `knitknot/v0.4` (v0.3 added node `History`/`DeletedAt`/
  `CreatedRev` plus the top-level event log; v0.4 extended the same shape
  to edges); see [Persistence migration](#persistence-migration).
  [updated 2026-12-14] Gob `Save` is atomic: encode to a temp file in the
  same directory, fsync, rename over the target, fsync the directory. A
  crash mid-save leaves the previous database intact, and a failed save
  changes nothing (#90).
- **Export**: `--format dot|svg|json|stix|parquet|csv|postgres` (`svg`
  requires `graphviz`'s `dot` binary; `parquet`/`csv` require `-o`).
  JSON output is a `{nodes, edges, verbs}` document with `encoding/json`'s
  default indentation.
- **DOT exporter hardening**: node IDs are DOT-quoted identifiers (spaces,
  dots, quotes, leading digits, non-ASCII safe); labels use DOT-style
  escaping (backslash, quote, newline); node and edge output is sorted by ID
  for stable diffs; duplicate emissions dedup on mapped node names plus the
  storage-assigned edge ID.
- **Verb registry**: custom relationship semantics via `DEFINE ... TO ...
  VIA ...`; `Has(rel, value)` follows those semantics.
- **Subgraph scoping**: `In('name')` DSL method and `--subgraph name` flag
  both filter query candidates via `GetNodesIn(name)`. A query against a
  subgraph with no nodes of the requested label returns an empty result.
- **Indexing**: label, edge from/to/kind buckets in both backends, so
  `Find('Label')` and edge scans by endpoint/kind do not walk the full
  maps. FQN lookup is indexed in bolt; in inmem it is still a linear scan
  over live nodes. There is no property index (see Scaling).
- **Extensions framework** (`extensions/extension.go`): compiled-in
  `Extension` / `Importer` / `Exporter` / `Registry` contract with
  `NewRegistry()`. Duplicate, empty, and nil registrations are rejected;
  post-`Freeze()` writes are rejected. `knitknot import --format <name>`
  dispatches through the registry; the CTI extension wires in via the
  `registerExtensions` hook.
- **CTI extension Stage 1+2**: STIX 2.1 bundle import (SDOs, SCOs as generic
  nodes, relationships, sightings, markings, language content, `x-*` custom
  objects; order-independent two-pass; idempotent re-import; fail-before-
  mutate) plus STIX 2.1 bundle export (graph → bundle; only nodes/edges
  carrying a valid STIX ID export, the rest is skipped and counted, never
  fabricated). Details live in
  [Threat Intelligence](docs/domains/threat-intelligence/STATUS.md).
- **Pluggable storage backends** (ADR 0001): `--store <scheme>:<path>`
  selects the backend — `gob:` (inmem + gob persistence) and `bolt:`
  (bbolt, durable per-write transactions, lazy history). `-f, --file` is
  preserved as a synonym for `--store gob:<path>`; `--store` wins when
  both are given. `knitknot sync --from <uri> --to <uri>` is implemented
  (additive upsert between gob/bolt stores), not a stub.
- **HTTP serve**: `knitknot serve` exposes `POST /v1/execute` (one DSL
  statement per request). It binds loopback by default and warns on any
  non-loopback bind — including `--addr :8080`, since an empty host means
  all interfaces (#89). There is no auth; the warning is the mitigation.
  Writes through a gob-backed serve are not saved on exit; use
  `--store bolt:` for a durable server.
- **FQN addressing** (ADR 0013): nodes may carry a stable dotted `FQN`;
  CONNECT/UPDATE/DELETE EDGE resolve FQN endpoints in the executor, and
  CONNECT returns the real edge ID (#92).
- **Append-only versioning** (ADR 0002): every node and edge carries
  `History []Snapshot` (len ≥ 1), `DeletedAt`, and `CreatedRev`; every
  mutation appends a snapshot and an entry on a single per-`Storage` event
  log (`Rev`, `EventTime`, `LogicalTime`, `Op`, `Source`, `Transaction`).
  Current-state reads (`GetNode`, `Props`) see the latest snapshot
  unchanged; temporal reads (`GetNodeAt`/`GetEdgeAt`, `GetNodeHistory`/
  `GetEdgeHistory`, `GetEvents`, `GetEventsByTransaction`,
  `EventsTouching`) expose the past. Re-importing an updated object appends
  a snapshot instead of destroying the old claim.
- **Tombstone deletes**: `DeleteNode`/`DeleteEdge` mark rather than remove.
  Deleted elements stay findable via `GetNode`/`GetEdge` with
  `DeletedAt != nil`; live-only enumeration (`GetAllNodes`,
  `GetNodesByLabel`, `GetAllEdges`, edge scans, subgraph reads) skips them.
  Deleting a node tombstones its incident edges in the same transaction.
  Updating or re-deleting a tombstone errors.
- **Duplicate-edge semantics** (ADR 0014, #91): `AddEdge` for an existing
  live (from, to, kind) triple returns `storage.ErrEdgeExists` in both
  backends and changes nothing — no silent overwrite, no destroyed
  history, no fabricated event. Re-adding a tombstoned edge resurrects
  it (tombstone cleared, snapshot + create event appended, `CreatedRev`
  preserved). There are no parallel edges: one edge per triple.
- **Feed provenance**: `knitknot import --source <feed-id>` records
  `source_feed` on every imported node and edge and flows it into the
  versioning `Snapshot.Source` / event-log `Source`.
- **Concurrency model**: `inmem.Storage` is safe for concurrent readers
  and a single writer; reads return deep copies and writes copy on the
  way in, so callers never alias stored state (#94) — the same copy
  contract bolt gives by decoding fresh values. Bolt batches run through
  an explicit `storage.BatchTx` handle (`Batch(func(tx) error)`); the
  ambient batch transaction is gone, nested/concurrent batches are
  rejected with `storage.ErrBatchInProgress`, and a handle used after
  `Batch` returns gives `storage.ErrBatchDone` (#93). See
  [Concurrency](#concurrency).

---

## What users should not expect

### Scaling

> [updated 2026-12-14] Label/edge/FQN(bolt) indexes exist; property
> filtering and HTTP ingest are the walls now.

- Label, edge-endpoint/kind, and (bolt) FQN lookups are indexed. What is
  not indexed: properties. `Where(...)` filters scan the label candidates,
  all filtering happens after expansion in the non-subgraph path, results
  are fully materialised, `Limit` applies at the end, and there is no
  ORDER BY — result order is not deterministic.
- No benchmark suite ships. The 100K-nodes goal in `docs/ROADMAP.md` is
  unverified. One measured data point (#77): 100k statements through the
  HTTP serve path took 5m29s (~3.29 ms/statement, one request per
  statement). Batched ingest is designed (ADR 0011, accepted) but not
  implemented; bulk loading over HTTP is capped by that (#70, #77).

### Concurrency

- Safe pattern: many readers + one writer goroutine per `Storage`.
  Returned nodes/edges are deep copies, so readers cannot mutate stored
  state or race a writer through a returned pointer (#94).
- Not safe: multi-writer inmem (no row-level locking), and there is no
  multi-statement transaction in either backend — atomicity is per
  operation (bolt: per-write tx, or one `BatchTx` batch; inmem: per-method
  lock). Long-running concurrent reads during a writer can still observe
  inconsistent snapshots (an edge deleted between `GetEdgesFrom` and
  `GetNode(e.To)` is skipped — no panic, but not a consistent view).
- The concurrency test (`pkg/storage/inmem/concurrency_test.go`) hammers
  the same hot path; it does not exercise realistic mixed-reader/writer
  workloads.

### Persistence migration

> [updated 2026-09-23] v0.3 (node versioning) and v0.4 (edge versioning)
> are now the migration story; v0.4 is current.

- The schema bumped from `knitknot/v0.1` to `knitknot/v0.2` (the `Node`
  and `Edge` `Subgraphs` fields changed from `[]string` to
  `map[string]*Subgraph`), then to `knitknot/v0.3` (nodes gained
  `History`/`DeletedAt`/`CreatedRev`, plus the top-level event log and rev
  counter), then to `knitknot/v0.4` (edges gained the same shape).
  `knitknot/v0.4` is current.
- `.gob` files saved with older versions will fail to load with an
  `interface conversion` error wrapped with the expected version string.
  There is **no automatic migration**; re-seed via
  `knitknot generate-sample -f data.gob` or write a small migration script.
  (Legacy files pre-versioning conceptually load with one synthetic
  `Rev=1`, `Source="legacy"` snapshot per element — see ADR 0002 — but no
  loader implements that synthesis today; old files simply fail to load.)

### Test coverage gaps

> [updated 2026-12-14] Measured on the v0.6.0 tree with
> `go test -cover ./... -count=1`; all packages pass. CI does not yet run
> `-race`, the fuzz target, or a coverage floor — that is issue #74, and
> it is the most relevant CI gap for a mutex-guarded engine.

| Package                     | Coverage | Gap                                                |
| --------------------------- | -------- | -------------------------------------------------- |
| `cmd`                       | 40.4%    | CLI surface; serve/repl paths lightly exercised    |
| `pkg/graph`                 | 58.2%    | Executor/builder paths; lowest of the core packages |
| `pkg/exporter/parquet`      | 74.1%    |                                                    |
| `pkg/storage/bolt`          | 76.3%    |                                                    |
| `extensions/memory`         | 77.3%    |                                                    |
| `extensions/cti`            | 79.2%    | STIX import/export against fixtures                |
| `extensions`                | 80.4%    | Registry contract: duplicate/empty/nil/frozen rejects |
| `pkg/dsl`                   | 81.6%    | Fuzz target exists; not run in CI (#74)            |
| `pkg/query`                 | 82.8%    | Limit semantics, edge-filter ordering              |
| `pkg/storage/inmem`         | 84.3%    |                                                    |
| `extensions/dfir`           | 88.5%    |                                                    |
| `pkg/exporter/csv`          | 90.3%    |                                                    |
| `pkg/exporter/dot`          | 92.2%    | Quoting/escaping, sorted output, dedup             |
| `pkg/exporter/postgres`     | 94.6%    |                                                    |
| `pkg/ports/storage`         | 100%     | Contract + sentinel errors                         |
| `pkg/ports/query`, `pkg/ports/types`, `pkg/storage/file` | — | No test files (types/interfaces/format) |

Coverage figures are statement counts from `go test -cover ./...`,
not branch coverage. Numbers drift with every change; re-measure
before quoting them.

### Foot-guns the docs don't flag

> [updated 2026-12-14] Added: serve durability, read API without errors.

- **`.Has(...)` only follows outgoing edges.** There is no inverse
  direction. If you ask "what purchases did 'Marketplace' have" expecting
  the inverse of `customer → channel`, you get nothing. Either think
  about which direction the data flows, or pre-register verbs for the
  reverse direction and `Has` those.
- **`WhereEdge` only attaches to the *last* `Has` edge.** A chain
  `Has('a', ...).WhereEdge('foo', '=', 1).Has('b', ...)` filters edge
  `b`, not edge `a`. There is no way to filter intermediate edges in a
  multi-step traversal.
- **Empty subgraphs return no results.** `--subgraph foo` against a
  fresh install returns the empty result — correct, but indistinguishable
  from "the graph has no matches" to a user who hasn't added anything to
  `foo`.
- **`serve` has no auth and gob-backed writes are not saved.** The
  loopback default plus non-loopback warning (#89) is the whole security
  model. And `runServe` never saves a gob store on exit — only
  `--store bolt:` is durable across restarts.
- **Reads cannot report corruption.** `StorageEngine.GetNode(id)
  (*Node, bool)` has no error return, so a corrupt bolt record looks
  exactly like a missing node. Sentinel errors exist for writes
  (`ErrEdgeExists`, `ErrBatchInProgress`, `ErrBatchDone`); the read side
  is a pre-v1 API debt.
- **Numeric vs string properties matter at write time.** Seed data
  stores `age` as the string `"51"`. With the M1 fix, `Where('n.age',
  '=', 51)` now matches the string-stored value, but only because
  `compare` coerces. If you write a numeric 51 elsewhere, the comparison
  still works because coercion is symmetric — but a JSON round-trip
  re-marshals the value and your downstream pipeline may not. The DSL
  treats both the same; external tools might not.

### Dead API surface (kept for stability)

The following are un-called from the rest of the codebase. They are
**not** deprecated — removing them would be a breaking change for
embedders — but they have no current consumer:

- `StorageEngine.GetEdgesTo`, `GetEdgesByKind`
- `QueryPlan.Outputs`, `QueryPlan.OffsetVal` (set in some places, never read)
- `GraphEngine.WithQueryEngine`, `GraphEngine.WithVerbs`,
  `Builder.In` (used by the H3 fix — actually *live*, ignore this line;
  `WithQueryEngine` and `WithVerbs` are still dead)

If you are embedding the library and can confirm none of your code uses
them, file an issue and we can deprecate them in a release.

---

## For embedders

> [updated 2026-12-14] Copy contract and BatchTx are part of the public
> surface now; read API still has no error return.

- The public API in `pkg/ports/storage/storage.go` and `pkg/graph/engine.go`
  is small; in 0.x it still changes between minor releases when a contract
  is wrong (v0.6.0 changed `Batch`'s signature, duplicate-edge semantics,
  and inmem copy semantics — see the release notes). Pin a tag.
- Reads return deep copies in both backends; mutating a returned
  node/edge never mutates storage. Bolt batches go through the explicit
  `storage.BatchTx` handle; there is no ambient transaction.
- Treat `*inmem.Storage` as **per-process**. It is not a shared database
  and has no durability beyond atomic `.gob` save/load. For a durable
  embedded store use the bolt backend.
- Concurrency: the only tested safe pattern is one writer + many readers.
  Treat it as a per-account mutex or a single-writer goroutine.
- The DSL grammar is documented in `docs/dsl.md`. Anything outside the
  documented methods (`Find`, `Has`, `Where`, `WhereEdge`, `Limit`, `In`)
  requires going around the DSL and using `Builder` directly.
- Public type definitions live in `pkg/ports/types` (`Node`, `Edge`,
  `Subgraph`, `Verb`). Don't redeclare them in your code.
- To add a domain, implement the extension framework
  (`extensions/extension.go`: `Extension` + `Importer`/`Exporter` +
  `Registry`), not a fork of `cmd` or storage. See
  [docs/domains/README.md](docs/domains/README.md) for the boundary rules
  (kernel stays domain-neutral; extensions depend on graph ports, never on
  `cmd` or a concrete storage package).
- Versioning is opt-in at the storage layer: `VersionedStorage` in
  `pkg/ports/storage/versioned.go` extends `StorageEngine` with temporal
  reads and the event log. Both shipped backends implement it; a backend
  without it still satisfies `StorageEngine` and everything else keeps
  working. The graph engine passes the `StorageEngine` through unchanged.

---

## Domain extensions

> [updated 2026-12-14] Three compiled-in domain extensions: CTI, DFIR,
> memory.

Business-domain behavior has its own living status docs:

- [Threat Intelligence](docs/domains/threat-intelligence/STATUS.md) —
  STIX 2.1 import (Stage 1) and STIX 2.1 export (Stage 2) are implemented;
  re-imports preserve append-only version history (ADR 0002) instead of
  destroying the old claim. Markings are stored but not enforced — that
  remains the CTI doc's concern, not this file's; see its "Markings
  stored, not enforced" section before showing anything to a compliance
  officer.
- **DFIR** (`extensions/dfir`): case/evidence/observable vocabulary,
  extraction, correlation, and coverage over the graph.
- **Memory** (`extensions/memory`): bundle types and an importer for
  memory-contract data, using the bolt `BatchTx` handle for pass-2
  writes.

See [docs/domains/README.md](docs/domains/README.md) for the boundary
rules new domains must follow.

---

## Documentation gaps

These still ship with `TODO` placeholders:

- `docs/ARCHITECTURE.md` has `TODO: *draw component interaction diagram*`
  and `TODO: *need edit*`.
- The DSL railroad diagram in `docs/dsl-syntax.md` is not yet drawn;
  the file points at the BNF section instead.

The README still describes a smaller product than the code (persistence
as gob-only; no bolt/serve/versioning/FQN) and ROADMAP maps features to
versions that have already shipped. Both are known-stale; this file is
the candid one. Coverage numbers live in the table above, measured
2026-12-14 — re-measure with `go test -cover ./...` before quoting.

---

## How to update this file

> [updated 2026-09-23] This file is now living and substantial: tag changed
> sections, keep the candid tone, don't restructure.

When you change a capability, add a feature, or close a limitation:
update the relevant section here in the same PR. Don't let it drift.
If you change a foot-gun's behavior, **delete** the foot-gun entry and
move it to the changelog; do not leave a stale warning.
Mark each changed section with a brief `[updated YYYY-MM-DD]` tag at its
top so the next editor can see what moved and when. Keep the existing
sections, order, and candid tone — refresh content in place rather than
restructuring; new capabilities belong as bullets under "What works" with
their test packages named in "Test coverage", and closed limitations get
edited where they stand, not appended elsewhere.
