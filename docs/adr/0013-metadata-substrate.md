# ADR 0013 — Metadata substrate: stable identity, versioned edges, entity contract

- **Status:** proposed
- **Date:** 2026-12-02
- **Deciders:** aprksy (owner)
- **Lane:** `docs/adr-0013-metadata-substrate` (off `dev`)

## Context

The owner proposed "a mini/cut version of Open Metadata with a graphdb", with
the constraint that **feature incompatibilities resolve in the outer layer, not
in knitknot — except where knitknot is genuinely crippled.**

This ADR separates those two cases and scopes the knitknot change to the cripple
only.

### OpenMetadata's central decision is the opposite of ours

OpenMetadata's own architecture documentation states it plainly:

> **No graph database**: Entity relationships are managed natively in
> PostgreSQL/MySQL, eliminating the need for Neo4j or similar graph databases.

Its `entity_relationship` table is a relational edge list — `(fromId, toId,
fromEntity, toEntity, relation)` — and lineage analysis borrows NetworkX at
query time (`lineage/sql_lineage.py`, `get_lineage_by_graph`, max depth 20).
Entities are JSON documents in per-type tables (`table_entity`,
`database_entity`, …) with a `fqnHash` lookup column. Production floor: 4 vCPU
/ 16 GiB MySQL, 2 vCPU / 8 GiB Elasticsearch, 4 vCPU / 16 GiB Airflow.

So "OpenMetadata with a graphdb" is not a cut-down OpenMetadata. It is the same
entity/relationship model with the storage layer replaced by a real graph
engine — which is knitknot's thesis. The differentiator is the storage layer,
not the feature list.

## What knitknot already supports — so the outer layer owns it

Measured on `dev` at `cc81e0b`:

- `AddNode(label string, props map[string]any) (string, error)` — **any label,
  any props**. No label whitelist, no property schema, no verb constraint. An
  outer blueprint layer needs no cooperation from knitknot.
- `AddEdge(from, to, kind string, props map[string]any) error` — **any verb**.
  `lineage:column` and `lineage:table` are just strings; no reserved set
  required.
- `Where(field, op, value)` — resolves nodes by **property**. An outer layer
  can look up by FQN with no new query API.
- Append-only `History []Snapshot` with `CreatedRev`/`DeletedAt` (ADR 0002) —
  entity versioning is already generic.
- `Reach(rel, dir, maxDepth)` — bounded BFS, `DefaultReachDepth = 8`,
  `MaxReachDepth = 32` (`pkg/ports/query/types.go`). Lineage traversal exists.
- Exporters: csv, json, parquet, postgres, dot, stix.

**Conclusion:** blueprints (Part B), lineage edges (Part C), entity contracts
and merge-on-write are all expressible today from the outer layer. None of them
belongs in this ADR as a knitknot change. They belong in the consumer.

## The one genuine cripple

**Node identity is server-generated and never caller-controlled.**

```
pkg/storage/inmem/inmem.go:52   id := generateID()
pkg/storage/inmem/inmem.go:744  return fmt.Sprintf("n%d", idSeq.Add(1))
```

`types.Node` carries exactly one identity field, `ID string`, and it is an
insertion ordinal that is **reassigned on copy** (`sync` renumbers — HR became
`n3`). Meanwhile `CONNECT` requires literal IDs:

```
pkg/graph/execute.go:80   ge.AddEdge(e.From, e.To, e.Rel, props)
```

So the outer layer can find a node by FQN (`Where('n.fqn','=',…)`) but cannot
**write** an edge to it without first learning its ordinal — and that ordinal
changes when the graph is rebuilt or merged from another store. There is no
`AddNodeWithID`, no caller-settable key, and no uniqueness constraint on any
property (`unique|duplicate|constraint` matches nothing in the storage layer).

That is the cripple: **the store cannot address a node by anything stable.** A
cross-store edge is inexpressible — today it prints `Error: source node not
found`, writes 0 edges, and the error is swallowed at the storage boundary.

Everything else the metadata use case needs is a consumer-side concern.

## Decision

**One change to knitknot.** The rest is the outer layer's, and is listed here
only to record that it was considered and deliberately not scoped in.

### Part A (knitknot) — caller-addressable stable identity

Add an optional stable key. The insertion ID remains the storage key and is
never removed.

```
types.Node.FQN  string  // optional, omitempty; stable across stores
```

- `FQN` is a dotted path of **names, not ordinals**:
  `service.database.schema.table`. A name survives re-import; `n3` does not.
- Optional. A graph with no FQNs behaves exactly as today, so axiomflow and the
  CTI importer are unaffected. This is the same additive reasoning as ADR 0012
  Part A.
- `AddNode` gains a sibling that accepts an FQN; the existing signature is
  untouched. Duplicate FQN is an error — the store's first uniqueness
  constraint, and the one the outer layer cannot supply.
- `CONNECT` resolves an endpoint by FQN when the literal ID is not found. The
  current behaviour — `Error: source node not found` while the process still
  exits 0 — becomes a hard error: an unresolvable reference is a caller bug,
  not a no-op. (Measured: `printf "CONNECT n99 --knows--> n1" | knitknot repl`
  prints the error and returns `TRUE_RC=0`.)
- **No hash field.** OpenMetadata needs `fqnHash` because its lookup is a
  B-tree over a million rows; a graph store resolves by property. Adding a
  second identity field without a measured need is the speculative-generality
  trap ADR 0012 Part B warns about.

### Not in knitknot (outer layer)

- **Entity blueprints / JSON Schema validation** — `AddNode` already takes any
  props; validate before calling.
- **Lineage edge kinds and merge-on-write import** — any verb is already
  accepted; merging is the importer's job.
- **Entity type registry, codegen, multi-language clients** — no.
- **Migration framework** — no.

## Consequences

- `types.Node` grows one optional field. `gob` decodes pre-FQN files with it
  empty, so no format version bump — existing stores still load.
- `AddNode` unchanged; a sibling is added. axiomflow's `replace` to
  `../knitknot` keeps compiling, and its green build still proves nothing about
  a tag (unchanged).
- A duplicate-FQN error is **breaking for any caller that adds two nodes with
  the same name and relies on both existing**. That is a caller bug, but it will
  surface as a new error rather than a silent duplicate — PR body, not footnote.
- The consumer (a metadata-catalog blueprint) becomes the place where
  OpenMetadata compatibility is decided, which is what the owner asked for.

## Resolved decisions

All four were settled by the owner with a one-word go-ahead; the defaults the
implementation already shipped are now the decision, not a guess.

- **Resolution order — literal ID first, then FQN (miss-then-FQN).** A literal
  ID that exists wins, so a caller that happens to use a name identical to some
  node's ID keeps the old meaning. Resolution is `ResolveNode(ref)` on both
  backends.
- **No escaping; `.` is the separator and may not appear inside a segment.**
  OpenMetadata does not escape either, and a name is a plain dotted string. A
  caller needing a literal dot inside a segment needs a different identity
  scheme; this is a deliberate limit, not an oversight.
- **Uniqueness on `FQN` alone, not `(label, FQN)`.** A name is globally unique
  among live nodes, which is what makes a bare `CONNECT a.b.c --rel--> d.e.f`
  unambiguous without repeating the label. Two labels sharing one name is a
  caller error the store refuses.
- **The duplicate error names the holder:** `duplicate fqn "x" (already held by
  node n1)`. Resolution failures say both paths were tried: `source node "x"
  not found (looked up by id, then by fqn)`. A caller can act on either without
  guessing which lookup missed.

## Verification (measured)

- `go build ./...` clean; `go vet ./...` clean; `gofmt -l pkg cmd extensions`
  empty; `go test ./... -count=1` — 15 packages `ok`, 0 failures.
- **The cripple, fixed and measured.** One REPL session:
  `ADDNODE Table FQN hr.employee.id` / `ADDNODE Column FQN hr.employee.id.email`
  / `CONNECT hr.employee.id --has--> hr.employee.id.email` prints
  `-- Connected hr.employee.id --has--> hr.employee.id.email`. Before the
  change the same `CONNECT` printed `Error: source node not found`.
- Duplicate name: `Error: duplicate fqn "hr.employee.id" (already held by node n1)`.
- Unknown name: `Error: source node "hr.nope" not found (looked up by id, then
  by fqn)` — the message now names both resolution paths.
- Literal ID still wins: `CONNECT n1 --has--> n2` unchanged.
- Golden file: a store written by the pre-change binary (built from a stashed
  tree) loads under the new one — `-- Loaded 2 nodes, 1 edges from old.gob` —
  and a name added afterwards survives a `SAVE`/`LOAD` roundtrip and resolves
  after reload. Confirms the gob claim: a missing field decodes to `""`.
- Bolt durability: a name written, closed, and reopened is still found
  (`TestFQNSurvivesReopen`), so the index is rebuilt from buckets.
- Tombstone frees the name: after `DELETE NODE` the name is reusable
  (`TestDeleteNodeFreesFQN`, both backends).
- HTTP `POST /v1/execute` with a dotted `CONNECT` returns
  `{"ok":true,...,"edge_id":"hr.employee.id->hr.employee.id.email@has"}`.
- Consumer re-run: `knitgen score --spec examples/technique.json --bundle
  var/attack-17.1-Technique.json --target x-mitre-tactic:Execution --seed 7
  --knitknot <new-binary>` prints `score: PASS` (ordered 4/4 100%).
- 19 new specs: 8 inmem, 7 bolt, 4 DSL.

Note: the REPL still exits 0 after a failed line — it reports the error and
continues by design. The change makes the failure *visible and correct*, not
fatal; a non-interactive caller should read `ok` from the HTTP response or the
printed `Error:` line.
