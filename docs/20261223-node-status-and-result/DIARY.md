# Implementation diary

## Purpose and rules

This file is an append-only log of completed work.

- Every entry must include a timestamp.
- Earlier entries must never be edited.
- Pending work is tracked in a single `HANDOFF` section at the end of the file,
  updated before every context flush.

## 2026-12-23T14:27Z — Phase 1: bind `*ctx*` for every node run

- Added `(def ^:private ^:dynamic *ctx* nil)` to `internal/core/core.lg`.
- Added `ctxVar()` and changed `invokeNode` to take the wrapped context, push it
  onto the per-call child `vm.ExecContext`, and pop it on return; `RunNode` now
  wraps the context once and uses it for both the binding and the first
  `run-node` argument.
- Added `TestRunNodeBindsCtxPerInvocation` (rendezvous, asserts each concurrent
  run sees a `*ctx*` wrapping its own context) and
  `TestNodeHelpersNestedExecutionRestoresContext` (a Go native calls `RunNode`
  mid-run and checks the outer binding is unchanged).

## 2026-12-23T14:27Z — Phase 2: `node-status` / `node-result`

- Added the private `node-field*` primitive: validates the helper name, the
  active context (before the node), the node, and the keyword; reads the
  effective snapshot via `effectiveNodeData`; returns `nil` for a missing key.
- Added public `node-status` and `node-result` wrappers in `core.lg` that pass
  `*ctx*`; left `resolve-node` and the graph/runtime-data model untouched.
- Extended `TestPublicAndPrivateVars` for the two public helpers, `*ctx*`, and
  `node-field*`; added inactive-context, invalid-argument, context-precedence,
  predecessor-read, and prepared-data-fallback tests in `internal/core`; updated
  the `internal/load` visibility rules.

## 2026-12-23T14:27Z — Phase 3: fixtures, end-to-end coverage, verification

- Rewrote the `:result`/`:status` conveniences in `tests/fast/exec.ent`,
  `tests/fast/python-node.ent`, and the four `tests/integration/qemu-*.ent`
  fixtures to `node-result`/`node-status`, keeping general `resolve-node`
  coverage where a whole snapshot is wanted.
- Added `internal/engine/node_helpers_test.go`: real local-session runs of a
  permissive test suite covering sequential and concurrent branches, repeated
  runs for per-run isolation, and a failing assertion that must fail the suite.
- Ran `gofmt -l .` (clean), `go vet ./...` (clean), `go test -count=1 ./...`
  (all pass), `go test -race ./...` (all pass), `make build`, and the fast Ent
  suite (`./ent tests/fast/main.ent`, exit 0). QEMU integration was not run in
  this environment.

## 2026-12-23T14:40Z — Phase 4: `node-result` convenience arities

- Extended `ent.core/node-result` to two- and three-argument arities: a vector
  second argument selects `get-in`, any other second argument selects `get`,
  and the optional third argument is the not-found value. `node-status` and the
  one-argument `node-result` are unchanged.
- Added `TestNodeResultArities` in `internal/core/defnode_test.go` covering the
  whole map, direct key, vector path, key default, path default, missing value,
  and the list-is-not-a-path rule; switched the predecessor/fallback reader
  tests to the direct-key arity.
- Extended the engine end-to-end suite with nested-result, vector-path, and
  default checks; rewrote the fast and QEMU fixtures to the direct-key form.

## HANDOFF

Implementation is complete for the reviewed plan. No pending work. Decisions
are recorded in `DECISIONS.md` and the phase status in `PHASES.md`. QEMU
integration (`make test-qemu`) still requires a host with qemu/ssh/network and
was not exercised here.
