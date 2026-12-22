# Implementation phases

## Purpose and rules

This file turns `PLAN.md` (the milestone specification) into an ordered set of
implementable, independently testable phases.

- Each phase should represent a cohesive, independently testable unit of work.
- Once a phase is finished, it does not change.
- Progress is recorded separately in the append-only `DIARY.md`.
- Design decisions that stay in force across phases live in `DECISIONS.md`.

## Phase 1 — `graph.Node.Op *vm.Var` and the shared `ent.node` wrapper

- Change `Node.Op` to `*vm.Var` and `Add(op *vm.Var, args...)` (D1).
- Move the opaque `ent.node` `vm.Value` wrapper into `internal/graph` as
  `WrapNode`/`UnwrapNode`, preserving every value semantic (D2).
- Update `internal/graph/graph_test.go` for var operators and round-trip
  coverage.

Verified by `go test ./internal/graph`.

## Phase 2 — `internal/core`, embedded `core.lg`, and `run-node`

- Create `internal/core` owning `ent.core`: eager `init()`, embedded
  `core.lg`, private `add-node*`/`node-op*`/`node-args*`/`rpc*` primitives,
  and the `run-node` multimethod with the `exec` arm (D3, D4).
- Add `WithActiveGraph`, `RPCContext`, the opaque `ent.ctx` wrapper,
  `RunNode` with mixed-chain error recovery, and
  `RegisterMethod`/`RemoveMethod` (D5, D6, D7).

Verified by the new `internal/core/core_test.go`.

## Phase 3 — Generic `protocol.NodeRequest`

- Change `NodeRequest` to `(requestID, node, op, args...)`, keeping the
  explicit let-go encoding switch and the exact `exec` wire format (D8).
- Update `internal/protocol/protocol_test.go`, including rejection of opaque
  `ent.node` arguments.

## Phase 4 — Engine dispatch through `core.RunNode`

- Add `execContext` implementing `core.RPCContext`, and route every node in
  `Execute` through `core.RunNode` (D9).
- Update `internal/engine/engine_test.go` to `core.ExecVar()`; add
  unregistered-op, custom Go-op, and concurrency tests.

## Phase 5 — Loader cleanup

- `internal/load` drops `core.lg`, `initEntCore`, `activeGraph`, `addNode`,
  `argType`, and the node value type; it checks `core.InitErr()`, refers
  `core.Namespace()`, runs `CompileMultiple` inside `core.WithActiveGraph`, and
  names nodes via `graph.UnwrapNode`.
- Update `internal/load/load_test.go` to `core.ExecVar()` and add the
  internal-primitive inaccessibility test.

## Phase 6 — Full verification

- `go test -count=1 ./...`, `go test -race ./...`, isolated
  `go test -count=1 -run TestNamespacesDoNotLeak ./internal/load`,
  `go vet ./...`, `gofmt -l .`, `make build`.
- `./ent examples/exec.ent` still emits the identical two JSONL records and
  exits 0.
