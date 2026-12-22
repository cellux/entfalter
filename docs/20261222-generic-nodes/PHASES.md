# Implementation phases

## Purpose and rules

This file turns `PLAN.md` (the milestone specification) into an ordered set of
implementable, independently testable phases.

- Each phase should represent a cohesive, independently testable unit of work.
- Once a phase is finished, it does not change.
- Progress is recorded separately in the append-only `DIARY.md`.
- Design decisions that stay in force across phases live in `DECISIONS.md`.

## Phase 1 — `Reporter` interface in `internal/engine`

- Add `Reporter` with `NodeResponse(node, resp, raw)`, `NewJSONLReporter`,
  `DefaultReporter`, and the `defaultOutput` test seam (D1).
- Change `Run`/`Execute` to take a `Reporter`; fall back to `DefaultReporter`
  for nil; route every validated node response through it before the fail-fast
  check; abort on a reporter error; keep the bootstrap ack internal.
- Wire `main.go` to `engine.DefaultReporter()`.

Verified by `internal/engine/engine_test.go` (JSONL and stub reporters) and the
local executor round trip.

## Phase 2 — Generic `graph.Node` and `protocol.NodeRequest`

- Replace `graph.Command`/`StringCommand`/`ListCommand` with
  `Node{ID, Name, Op, Args []vm.Value}` and `Add(op, args...)` (D3).
- Add `protocol.NodeRequest(requestID, node)` with the explicit let-go type
  switch, non-finite-float and non-string-key rejection, non-nil empty slices,
  and lazy-realization recovery (D7).
- Have `engine.Execute` build the request before `Session.Send`.

Verified by `internal/graph/graph_test.go` and
`internal/protocol/protocol_test.go`.

## Phase 3 — `ent.scripts.<NAME>` namespaces

- Derive and strictly validate `ent.scripts.<NAME>` from the filename, with
  filename-bearing errors before namespace creation (D2).
- Create the namespace fresh per load, remove it on every return path, and save
  and restore `rt.CurrentNS`.

Verified by the filename, namespace-name, isolation, leak, and concurrency
tests in `internal/load/load_test.go`.

## Phase 4 — Embedded `core.lg`, `ent.core`, and `add-node*`

- Create `ent.core` eagerly in `init()`, saving/restoring `rt.CurrentNS` (D6).
- Register the private `add-node*` primitive against the mutex-guarded active
  graph (D5).
- Implement `exec` (arity 1, string/sequential validation) in embedded
  `core.lg`; refer `ent.core` into every script namespace; remove the Go-side
  `command`/`materialize`/`isSequential`/`toSeq`/`valueType` helpers (D4).

Verified by the command, collection, invalid-argument, and shadowing tests.

## Phase 5 — Test migration

- `graph_test.go`, `protocol_test.go`, `engine_test.go`, `local_test.go`, and
  `python_test.go` move to generic nodes, `NodeRequest`, and `Reporter`.
- `load_test.go` asserts `Op`/`Args` instead of `Command`, plus the new
  namespace, `add-node*`, and shadowing behaviors.

## Phase 6 — Full verification

- `go test -count=1 ./...`, `go test -race ./...`, `go vet ./...`,
  `gofmt -l .`, `make build`.
- `./ent examples/exec.ent` still emits the identical two JSONL records and
  exits 0.
- Invalid filenames, invalid `exec` arguments, duplicate names, and attempts to
  call `add-node*` all exit 1 with stderr-only output.
