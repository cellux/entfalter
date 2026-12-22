# Phases

This file turns `PLAN.md` into an ordered sequence of independently testable implementation phases. Each phase should have a clear scope, verification criteria, and completion point; completed phases are not rewritten.

## Phase 1: Sentinels and the shared validator

Scope:
- Add `ErrDeferredBoundaryValue` and `ValidateBoundaryValue(v vm.Value, path string) error` in `internal/core/boundary.go`.
- Implement the explicit let-go v1.13.0 type switch per `DECISIONS.md` D2/D3, including map keys and values, and reject `*vm.LazySeq`/`*vm.Delay` without realizing.
- Re-export the sentinel from `internal/engine` alongside `ErrNodeFailed`.
- Add `internal/core/boundary_test.go` covering direct, nested (vector/list/map/set/map-key), path-rich, opaque-metadata, and opaque-holder cases.

Verification:
- `go test ./internal/core/` passes the new validator tests.
- No traversal realizes a lazy value (tests assert the thunk has not run).

## Phase 2: Enforce at commit and RunNode

Scope:
- Validate args and effective data in `commitNode`, `addNode`, and `parallelNode` before appending; failed validation must not mutate the graph.
- Validate `node.args` and the effective runtime/load data at `RunNode` entry, before wrapping the node for the VM.
- `recordNodeReturn` propagates `SetNodeData` errors.

Verification:
- New tests: atomic graph commit leaves `Len()==0`; Go-created node with a lazy arg is rejected by `RunNode`.

## Phase 3: `SetNodeData` error contract

Scope:
- Change `core.ExecContext.SetNodeData` to return `error`.
- Update `markingContext` (wrap non-nil errors with `*rpcError`), the engine `execContext` (validate before mutating), and the core test fake.
- Attach `errors.Is(err, ErrDeferredBoundaryValue)` guarantees through the wrappers.

Verification:
- New tests: failed `SetNodeData` leaves prior state unchanged; marking wrapper marks the sentinel; error propagates through a Go-registered op.

## Phase 4: Remove GLS and expire callback scopes

Scope:
- Delete the `github.com/jtolds/gls` import, context manager, and generated key from `runtime.go`.
- Keep the per-invocation atomic scope; default `deferredCallback` to the scoped context and return `ErrDeferredBoundaryValue` (wrapped) once the scope is cleared.
- Simplify `invokeNode` to invoke directly under the child context.
- Update lazy dynamic-binding tests: keep in-node lazy coverage and concurrent valid work; move cross-node lazy cases to expect `ErrDeferredBoundaryValue` at the earliest boundary; add the escaped-callback regression test.

Verification:
- `go test -race ./internal/core/ ./internal/engine/` passes.
- `grep` finds no GLS symbols; `go mod tidy` drops the requirement and checksums.

## Phase 5: Dependency and full verification

Scope:
- `go mod tidy` (or explicit edit) removes `github.com/jtolds/gls` from `go.mod`/`go.sum`.
- `gofmt`/`go vet`, full `go test ./...`.

Verification:
- `go build ./...`, `go vet ./...`, full test suite green; no `jtolds/gls` references remain.
