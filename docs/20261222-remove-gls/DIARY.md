# Diary

This file is an append-only, timestamped log of completed implementation work. Pending work is maintained in a single `HANDOFF` section at the end and must be updated before every context flush; earlier diary entries are never edited.

## 2026-12-22 — Remove GLS by enforcing execution-boundary values

Implemented all five phases from `PHASES.md`.

- Added `internal/core/boundary.go`: `ErrDeferredBoundaryValue` plus
  `ValidateBoundaryValue`, the explicit let-go v1.13.0 container type switch
  (vectors, lists/seq views, maps, sets, sorted collections, queues), map
  key/value paths, and the `node.args`/`node.data` helpers.
- Enforced the boundary at commit (`addNode`, `commitNode`, `parallelNode`), at
  `RunNode` entry (including custom `ExecContext` runtime data), and before
  `SetNodeData` mutation.
- Changed `ExecContext.SetNodeData` to return `error`; `markingContext` marks
  non-nil errors with `*rpcError`; the engine implementation validates before
  touching `nodeState`.
- Removed `github.com/jtolds/gls` from `internal/core/runtime.go`, `go.mod`, and
  `go.sum`. `deferredCallback` now uses the per-invocation atomic scope and
  returns `ErrDeferredBoundaryValue` once the scope expires; `invokeNode` invokes
  directly under the child context.
- Extended the existing VM error recovery to surface `ErrDeferredBoundaryValue`
  (`core.RecoverMarkedError`), and used it at the `internal/load` compile
  boundary.
- Updated the lazy dynamic-binding, parallel, and load tests: in-node lazy work
  stays covered, cross-node lazy values now expect `ErrDeferredBoundaryValue`,
  and new tests cover direct/nested rejection, atomicity, metadata/opaque
  holders, defensive `RunNode` validation, and escaped callbacks.

Verification:
- `go vet ./...`, `gofmt -l`, `go test ./...`, and `go test -race ./...` are all
  clean.
- No `jtolds/gls` symbols or checksums remain.

## HANDOFF

No pending work. All phases complete and verified.
