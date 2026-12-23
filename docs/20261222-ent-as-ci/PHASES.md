# Phases

## Purpose

This file turns `PLAN.md` into an ordered set of implementable, independently
testable phases. Completed phases are never changed.

Each phase ends with a green `go test ./...` (except where a later phase
explicitly replaces the affected tests) and, where relevant, a runnable
`make test-ent-fast` / `make test-ent-integration`.

## Phase 1 — Node framework status and result body

Introduce the reserved runtime `:status` field (`:ok`/`:failed`) and the
`:result` body on every node, defaulting `:status` to `:ok` on normal
completion.

- Add `NodeStatusFailed` (promotion error) and `ErrTestFailed` sentinels.
- Define the structured reporter contract: `NodeError`, `NodeOutcome`, and a
  `Reporter` with a single post-execution `NodeOutcome` event plus `WithTarget`.
  Remove the raw-response `NodeResponse`/`NodeResult` events.
- Engine reports one outcome per executed node: success includes the node's
  `:result`; ordinary failure promotes a domain `:status :failed` to
  `NodeStatusFailed`; transport/protocol/operator errors carry a `NodeError`.
- JSONL reporter projects Ent values to JSON-compatible values (keyword keys and
  keyword statuses become strings).
- Decode JSON object keys from executor responses as keywords.

## Phase 2 — Uniform graph composition

Replace `import` with uniform component coercion in every graph-taking
position.

- A component coerces to a component graph: node → single-node graph; graph →
  itself; vector → concatenation of coerced elements; string → `.ent` file
  loaded into a synthetic file-composition node; empty → empty.
- `graph` composes sequentially (single child collapses; empty is a no-op;
  `{:continue-on-error true}` aggregates ordinary node failures).
- `parallel` composes concurrently (single child collapses; empty is a no-op).
- New primitives build composition nodes exposing `:nodes` and `:children`;
  duplicate effective names are rejected.
- File-composition nodes carry the canonical path as metadata and default their
  node name to the basename without `.ent`; `named` can override it.
- `with-cleanup`, `run`, `named`, and `test-suite` use the same coercion.
- Remove the public `import` surface; update examples, loader tests, and docs.

## Phase 3 — `check` and `test-suite`

- `check` macro capturing message + expression into a runtime predicate node;
  sets `:status` and a diagnostic `:result`; does not abort under a suite.
- `test-suite` driver reusing parallel isolation, ordering, and cleanup;
  permissive status mode inherited by nested compositions and target runs;
  collects per-case checks; rejects vacuous cases; emits one aggregate; returns
  `ErrTestFailed`.
- `main` recognizes `ErrTestFailed`, exits 1, and prints no redundant error.

## Phase 4 — Suites, Makefile, and migration

- Add `tests/fast/{main,exec,python-node}.ent` and
  `tests/integration/{main,qemu-exec,qemu-python-node,qemu-idempotent,qemu-parallel}.ent`.
- Add `make test-ent-fast` and `make test-ent-integration`.
- Migrate the selected black-box coverage out of Go; retain implementation
  boundary, transport, fixture, and fault-injection tests.
- Document migrated/retained Go tests and why.
